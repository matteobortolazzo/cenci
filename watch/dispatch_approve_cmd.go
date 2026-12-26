package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/dispatch"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/pipeline"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ticketstate"
)

// dispatchApproveUsage is the one-line hint printed for every malformed
// `cenci dispatch approve` invocation (no id, a non-numeric id, an extra
// positional, an unknown flag) — exit 2, per docs/cli-conventions.md.
const dispatchApproveUsage = "cenci dispatch approve: usage: cenci dispatch approve <id> [--repo PATH]"

// approveShortHashLen is how many hex characters of the plan's SHA-256 are
// printed: enough to compare against the state file or a later skip line, short
// enough to read.
const approveShortHashLen = 12

// runDispatchApprove is the `cenci dispatch approve <id> [--repo PATH]` verb
// (#1464): it releases a plan held for human review by recording a human
// authorization bound to the plan file's current bytes. runDispatch routes the
// `approve` token here with the arguments after it.
//
// The release channel is deliberately local: the record lands in
// .cenci/pipeline/<id>.json on this machine, and the command refuses an
// unattended session, so no GitHub comment, label or answered question can
// release a plan. After a release, or when the plan is already authorized, it
// reads the ticket's labels once, only to print a note (noteInputNeeded);
// nothing read from GitHub affects the record.
func runDispatchApprove(args []string) {
	if code := dispatchApprove(args, os.Stdout, os.Stderr); code != 0 {
		os.Exit(code)
	}
}

// dispatchApprove is runDispatchApprove's testable core: it returns the exit
// code (0 released or not held, 1 refusal or runtime failure, 2 usage error)
// instead of exiting.
func dispatchApprove(args []string, stdout, stderr io.Writer) int {
	usage := func() int {
		_, _ = fmt.Fprintln(stderr, dispatchApproveUsage)
		return 2
	}
	if len(args) == 0 || strings.HasPrefix(args[0], "-") || !pipelineIDPattern.MatchString(args[0]) {
		return usage()
	}
	id := args[0]

	fs := flag.NewFlagSet("dispatch approve", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	repo := fs.String("repo", "", "override the resolved repo root (default: the git repo containing the current directory)")
	if err := fs.Parse(args[1:]); err != nil || len(fs.Args()) > 0 {
		return usage()
	}

	res, err := pipeline.ApproveHeldPlan(pipeline.ApproveOpts{ID: id, RepoRoot: *repo})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "cenci dispatch approve: %v\n", err)
		return 1
	}
	// The plan is <repo root>/.plans/<file>, so this is the root the engine
	// resolved.
	repoRoot := filepath.Dir(filepath.Dir(res.PlanPath))
	if !res.Released {
		_, _ = fmt.Fprintf(stdout, "#%s is not awaiting human review (%s)\n", id, res.Kind)
		noteInputNeeded(id, repoRoot, stdout, stderr)
		return 0
	}
	// Why the plan was held (#1695), read while the decision is made, so before
	// the approval line. Only a readable held record that this release replaced
	// has one; a hold written before #1695 reads "reason unrecorded".
	if res.HeldReplaced {
		_, _ = fmt.Fprintf(stdout, "hold reason: %s\n", pipeline.HoldFull(res.HoldReason))
	}
	_, _ = fmt.Fprintf(stdout, "approved #%s: %s (sha256 %s)\n", id, res.PlanPath, res.Fingerprint[:approveShortHashLen])
	if res.ReplacedKind != "" {
		_, _ = fmt.Fprintf(stdout, "replaced authorization record: %s\n", res.ReplacedKind)
	}
	noteInputNeeded(id, repoRoot, stdout, stderr)
	return 0
}

// Bounds of the one label read, mirroring the timeout and WaitDelay
// conventions of internal/dispatch's gh calls.
// The timeout is a var so a test can cut a hung read short.
var approveGhTimeout = 30 * time.Second

const approveGhWaitDelay = 5 * time.Second

// noteInputNeeded warns when an authorization alone, new or already recorded,
// will not restart the ticket (#2081): dispatch leaves a ticket at `Input Needed`
// whose plan it would launch, so only an attended re-run moves it on. A label
// read that fails says so rather than staying silent. It never changes the
// release or the exit code.
func noteInputNeeded(id, repoRoot string, stdout, stderr io.Writer) {
	needsInput, err := ticketNeedsInput(id, repoRoot)
	switch {
	case err != nil:
		_, _ = fmt.Fprintf(stderr, "cenci dispatch approve: label check failed: %v\n", err)
		_, _ = fmt.Fprintf(stdout, "note: could not check the labels of #%s; if it carries Input Needed, re-run /cenci:implement %s attended\n", id, id)
	case needsInput:
		_, _ = fmt.Fprintf(stdout, "note: #%s carries the Input Needed label, so dispatch will not relaunch it; re-run /cenci:implement %s attended\n", id, id)
	}
}

// approveRepoSlug names the repository whose issue dispatch acts on for the
// checkout at repoRoot: the deepest enrolled `dispatch.repos[]` entry holding it,
// which is what dispatch passes as --repo, else the checkout's GitHub origin.
func approveRepoSlug(ctx context.Context, repoRoot string) (string, error) {
	cfg, err := dispatch.LoadConfig("")
	if err != nil {
		return "", err
	}
	root, err := filepath.EvalSymlinks(repoRoot)
	if err != nil {
		return "", err
	}
	slug, deepest := "", ""
	for _, rc := range cfg.Repos {
		checkout, err := filepath.EvalSymlinks(rc.Dir)
		if rc.Dir == "" || err != nil || !pathWithin(root, checkout) || len(checkout) <= len(deepest) {
			continue
		}
		slug, deepest = rc.Repo, checkout
	}
	if slug != "" {
		return slug, nil
	}
	identity, onGitHub, err := ticketstate.ResolveLaunch(ctx, repoRoot)
	if err != nil {
		return "", err
	}
	if !onGitHub {
		return "", errors.New("the origin remote is not a GitHub repository")
	}
	return identity.Repo.Owner + "/" + identity.Repo.Name, nil
}

// ticketNeedsInput reads ticket id's labels with one bounded `gh issue view`.
// The repository is always named, so GH_REPO or another remote cannot point gh
// at a different issue of the same number. An answer with no labels field is an
// error, never "no labels".
func ticketNeedsInput(id, repoRoot string) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), approveGhTimeout)
	defer cancel()
	slug, err := approveRepoSlug(ctx, repoRoot)
	if err != nil {
		return false, fmt.Errorf("resolving the repository: %w", err)
	}
	cmd := exec.CommandContext(ctx, "gh", "issue", "view", id, "--repo", slug, "--json", "labels")
	cmd.Dir = repoRoot
	cmd.WaitDelay = approveGhWaitDelay
	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	if err := cmd.Run(); err != nil {
		detail := strings.Join(strings.Fields(errOut.String()), " ")
		return false, fmt.Errorf("gh issue view: %w: %.500s", err, detail)
	}
	var issue struct {
		Labels *[]struct {
			Name string `json:"name"`
		} `json:"labels"`
	}
	if err := json.Unmarshal(out.Bytes(), &issue); err != nil {
		return false, fmt.Errorf("gh issue view returned undecodable labels: %w", err)
	}
	if issue.Labels == nil {
		return false, errors.New("gh issue view returned no labels field")
	}
	for _, l := range *issue.Labels {
		if l.Name == "Input Needed" {
			return true, nil
		}
	}
	return false, nil
}
