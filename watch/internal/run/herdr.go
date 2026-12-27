package run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ticketstate"
)

var herdrLocalAddress = regexp.MustCompile(`^t[0-9a-z]+$`)

// herdrLaunchTimeout bounds one `herdr-core run` call and herdrLaunchWaitDelay
// bounds how long Wait can block after it exited or was killed. Variables only so
// the unknown-status tests can shorten them.
var (
	herdrLaunchTimeout   = 30 * time.Second
	herdrLaunchWaitDelay = time.Second
)

// All launcher arguments, including the executable path, are positional data.
// The pin is a separate argument because an unpinned caller must also clear any
// stale attended posture inherited from the long-running Core.
const herdrLaunchScript = herdrLaunchEnvSetup + `shift 2; exec "$@"`

// herdrLaunchEnvSetup clears the inherited pane, question-policy and repository
// variables and exports the first two positional arguments; both launch scripts
// start with it. It applies the rule of herdr.WithoutRepoPin to a Core that
// already holds a pin: an inherited GH_REPO holding the same value as the
// inherited CENCI_RUN_REPO is cleared too, so the two are compared before either
// is unset. Any other GH_REPO is the host's own and is left alone.
const herdrLaunchEnvSetup = `if [ -n "$` + RunRepoEnvName + `" ] && [ "$` + GHRepoEnvName + `" = "$` + RunRepoEnvName + `" ]; then unset ` + GHRepoEnvName + `; fi; ` +
	`unset TMUX TMUX_PANE CENCI_TMUX_SOCKET CENCI_ATTENDED CENCI_ATTENDED_ORIGIN ` + StopQuestionsEnv + ` ` + RunRepoEnvName + `; ` +
	`if [ -n "$1" ]; then export CENCI_ATTENDED="$1" CENCI_ATTENDED_ORIGIN=pinned; fi; ` +
	`if [ -n "$2" ]; then export CODEX_HOME="$2"; fi; `

// herdrRemoteLaunchScript is herdrLaunchScript plus a third positional argument,
// the launch ID of a reserved run (#1659, #1800), exported as
// sandbox.RunLaunchIDEnvName so `cenci open` tags the pane or terminal with it.
// Only a reserved launch uses it; every other launch keeps the script above
// and its exact argv. The ID is positional data like every other argument, and
// the clear-inherited-environment design is unchanged.
const herdrRemoteLaunchScript = herdrLaunchEnvSetup +
	`export ` + sandbox.RunLaunchIDEnvName + `="$3"; shift 3; exec "$@"`

type herdrLabels struct {
	space, repo, agent string
	tabName            string
}

// herdrBoardLabels supplies display hints for numbered launches. A free-text
// task can have a numbered-looking slug, so check the ticket used for naming.
// The repository digest lets another machine match a GitHub ticket without
// putting the origin URL, owner/name or checkout path in a terminal label.
func herdrBoardLabels(dir, ticket, agent, workflow string, request remoteRequest) herdrLabels {
	var labels herdrLabels
	fields := strings.Fields(ticket)
	if len(fields) == 0 {
		return labels
	}
	if _, ok := leadingTicketNumber(strings.TrimPrefix(fields[0], "#")); !ok {
		return labels
	}
	labels.tabName = windowName(ticket, workflow, "")
	if agent == "claude" || agent == "codex" {
		labels.agent = agent
	}
	repo, github := request.identity.Repo, request.github
	if request.tracking() {
		repo = request.tracked.Repo
	}
	if !request.originRead {
		// Metadata alone must never refuse a launch or expose a Git diagnostic.
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		id, ok, err := ticketstate.ResolveLaunch(ctx, dir)
		if err != nil {
			return labels
		}
		repo, github = id.Repo, ok
	}
	if github && repo.Owner != "" && repo.Name != "" {
		labels.repo = herdr.RepoKey(repo.Owner + "/" + repo.Name)
	}
	return labels
}

// herdrArgs builds the herdr-core argv. launchID is "" for every launch but a
// reserved one (Remote Control or not, #1800), which also names the terminal
// (--name) so a reserver that died before Confirm can still find it
// (refinerun.Store probes the name). labels.space is "" or the validated
// Herdr app space of the calling terminal (#1778): it adds one `--label
// herdr.space=<id>` right after the cenci label, which makes the app show the new
// terminal as a tab of that space. It is one argv element; no herdr.tab label is
// ever added, so the app creates the tab.
func herdrArgs(dir, name, pin, hostProfile, launchID string, labels herdrLabels, argv []string) []string {
	args := []string{"--json", "run", "--bg", "--no-parent", "--cwd", dir, "--label", "cenci=" + name}
	if labels.space != "" {
		args = append(args, "--label", herdrSpaceLabel+labels.space)
	}
	if labels.repo != "" {
		args = append(args, "--label", "cenci.repo="+labels.repo)
	}
	if labels.agent != "" {
		args = append(args, "--label", "cenci.agent="+labels.agent)
	}
	if launchID == "" {
		args = append(args, "--", "/bin/sh", "-c", herdrLaunchScript, "cenci-run", pin, hostProfile)
	} else {
		args = append(args, "--name", name, "--", "/bin/sh", "-c", herdrRemoteLaunchScript, "cenci-run", pin, hostProfile, launchID)
	}
	return append(args, argv...)
}

// herdrSpaceLabel is the Herdr label key (with its `=`) that puts a Core terminal
// in an app space.
const herdrSpaceLabel = "herdr.space="

// callerSpace is the Herdr app space of the terminal `cenci run` was started in,
// or "" for any outcome that is not a proven, valid space: no $HC_TERMINAL_ID, one
// that is not a terminal address, a failed or timed-out read, a terminal without
// the label or a label herdr.ValidSpace rejects. It is a best-effort, read-only
// lookup (herdr.SpaceOf is bounded): a failure never blocks the launch and prints
// nothing, so the launch is then exactly the one without a space.
func callerSpace(opts Opts) string {
	address := os.Getenv("HC_TERMINAL_ID")
	if !herdr.ValidAddress(address) {
		return ""
	}
	lookup := opts.HerdrSpace
	if lookup == nil {
		lookup = func(address string) (string, bool) { return herdr.SpaceOf(context.Background(), address) }
	}
	id, ok := lookup(address)
	if !ok || id == "" {
		return ""
	}
	return id
}

// maybeSpawned is a failed untracked launch whose terminal may exist (#2125): it
// keeps err's text and matches ErrWindowSpawned, so `cenci run` exits 3, the only
// signal a caller of an untracked launch gets. A tracked launch needs none,
// because its run evidence decides.
type maybeSpawned struct{ err error }

func (e maybeSpawned) Error() string        { return e.err.Error() }
func (e maybeSpawned) Unwrap() error        { return e.err }
func (e maybeSpawned) Is(target error) bool { return target == ErrWindowSpawned }

// heldStderrCap bounds what heldStderr keeps back; Core's refusal text is a line.
const heldStderrCap = 16 << 10

// heldStderr holds what herdr-core writes to stderr until flush hands it to dst.
// Once more than heldStderrCap has arrived it hands over what it holds and streams
// the rest as it comes. Dropping the text is the caller's choice (never calling
// flush). A nil *heldStderr flushes nothing, so a launch that holds nothing needs
// no checks. Not safe for concurrent use: exec's copy goroutine is the only writer
// until Output returns.
type heldStderr struct {
	dst       io.Writer
	buf       bytes.Buffer
	streaming bool
}

func (h *heldStderr) Write(p []byte) (int, error) {
	if !h.streaming && h.buf.Len()+len(p) > heldStderrCap {
		h.streaming = true
		h.flush()
	}
	if h.streaming {
		return h.dst.Write(p)
	}
	return h.buf.Write(p)
}

func (h *heldStderr) flush() {
	if h == nil || h.buf.Len() == 0 {
		return
	}
	_, _ = h.dst.Write(h.buf.Bytes())
	h.buf.Reset()
}

// probeName probes name on the Core at endpoint, or on the ambient Core when the
// endpoint did not resolve.
func probeName(endpoint, name string) herdr.Result {
	if endpoint == "" {
		return herdr.Probe(context.Background(), name)
	}
	return herdr.ProbeAt(context.Background(), endpoint, name)
}

// Herdr Core owns the new PTY and its environment. Specify the cwd and clear
// stale pane information on the program it runs, even if its server started
// under tmux. Only the CLI's printed command is shell-quoted.
//
// request carries the Remote Control session name (#1645), the run to reserve and
// dry-run source (#1703). argv already carries the name, and name is the run's
// repo-scoped terminal name when it is tracked. The soft off line was printed by run.
//
// A real tracked run (#1659 Remote Control, #1800 every other trackable launch) is
// reserved before terminal creation, and either released or confirmed after it. When
// a worker or a run already holds the issue, *result holds that state and nothing is
// launched. The address is printed only once the run is confirmed.
//
// A launch started in a Herdr app terminal carries that terminal's herdr.space
// label (callerSpace, #1778), in a reserved launch as in a plain one, so the app
// opens it as a new tab of the same space.
//
// A tracked launch resolves the Core endpoint once (#2124): the record stores it,
// and herdr-core and the duplicate-name probe run with HC_SOCKET pinned to it. An
// endpoint that does not resolve is stored empty, nothing is pinned and one
// warning line says so. An untracked launch writes no record, is never pinned
// and prints no such line.
//
// The `herdr-core run` child never gets this process's repository pin, tracked
// or not, because the call can start a Core (#2135).
//
// A reserved launch that Core refuses while a live terminal already holds the
// terminal name (Core keeps --name unique among live terminals) fails with one
// line naming the cause and the fix instead of Core's own stderr (#1669).
//
// An untracked launch whose terminal may exist (herdr-core ended by a signal, ran
// past the timeout or left its pipes open, returned an unreadable receipt, or the
// address could not be written) returns a maybeSpawned error (#2125). A herdr-core
// that never started, or that ended with its own non-zero status, does not: that
// status is read as a refusal, although a Core server killed mid-launch can also
// cause it (docs/herdr-run-identity.md, "Herdr Core behavior").
func launchHerdr(opts Opts, name string, argv []string, hostProfile, provenance string, request remoteRequest, ticket, agent string, out io.Writer, ensureDaemon func(), result *RemoteResult) error {
	remoteControl := request.identity.Name
	dir, err := launchRepoDir(opts.Dir)
	if err != nil {
		return fmt.Errorf("resolving Herdr working directory: %w", err)
	}
	pin := os.Getenv("CENCI_ATTENDED")
	if opts.Unattended || (pin != "" && pin != "1") {
		pin = "0"
	}
	// A Remote Control implement launch is an attended conversation on the phone and
	// in the terminal (#1704): the pin is 1 (Run already refused an inherited value
	// other than 1 or unset). Every other launch, a Remote Control refine included,
	// keeps the pin computed above: the inherited 1, or empty when none was set.
	if remoteControl != "" && opts.Workflow == refinerun.WorkflowImplement {
		pin = "1"
	}
	// The script cleared any inherited question policy and repository pin; only an
	// unattended pane-mode launch (#2053) and a launch that was given a repository
	// (#2124) set them again, on the agent argv.
	var env []string
	if opts.Unattended && opts.StopQuestionsPane {
		env = append(env, StopQuestionsEnv+"="+StopQuestionsPaneValue)
	}
	if opts.Repo != "" {
		env = append(env, RunRepoEnvName+"="+opts.Repo, GHRepoEnvName+"="+opts.Repo)
	}
	if len(env) > 0 {
		// env reads a word holding '=' as an assignment, so a launcher path with one
		// is run through the shell instead.
		if strings.Contains(argv[0], "=") {
			argv = append([]string{"/bin/sh", "-c", `exec "$0" "$@"`}, argv...)
		}
		argv = slices.Concat([]string{"env"}, env, argv)
	}
	// Compute labels once for the dry run, plain launch or reserved launch.
	labels := herdrBoardLabels(dir, ticket, agent, opts.Workflow, request)
	labels.space = callerSpace(opts)
	args := herdrArgs(dir, name, pin, hostProfile, "", labels, argv)
	if opts.DryRun {
		text := fmt.Sprintf("backend: herdr\nterminal: %s\ncommand: herdr-core %s\ntemplate: %s\n", name, shellJoin(args), provenance)
		if remoteControl != "" {
			text += remoteControlLine(remoteControl) + "\n"
		}
		if source := request.dryRunSource(opts); source != "" {
			text += remoteControlSourceLine(source) + "\n"
		}
		_, err := io.WriteString(out, text)
		return err
	}
	path, err := exec.LookPath("herdr-core")
	if err != nil {
		return fmt.Errorf("locating Herdr Core launcher: %w", err)
	}
	var rr *remoteRun
	var endpoint string
	if request.tracking() {
		// Reserve refuses a path that is not clean, since it could never be read back.
		if endpoint = herdr.Endpoint(); endpoint != "" {
			endpoint = filepath.Clean(endpoint)
		}
		if rr, err = newRemoteRun(opts, request.tracked, refinerun.BackendHerdr, endpoint, "", name); err != nil {
			return err
		}
		res, launch, err := rr.admit()
		if err != nil {
			return err
		}
		if !launch {
			*result = res
			return nil
		}
		args = herdrArgs(dir, name, pin, hostProfile, rr.launchID, labels, argv)
		if endpoint == "" {
			_, _ = fmt.Fprintln(opts.warnWriter(), "warning: the Herdr Core endpoint did not resolve; this run is read through each reader's own Core")
		}
	}
	ensureDaemon()
	// run --bg only waits for Core to create the terminal. The agent remains
	// attached to Core's PTY after the CLI exits.
	ctx, cancel := context.WithTimeout(context.Background(), herdrLaunchTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.WaitDelay = herdrLaunchWaitDelay
	cmd.Env = herdr.WithoutRepoPin(os.Environ())
	if endpoint != "" {
		cmd.Env = append(cmd.Env, "HC_SOCKET="+endpoint)
	}
	cmd.Stderr = opts.warnWriter()
	// A reserved launch holds Core's stderr until it knows whether the
	// refusal is a proven duplicate name (#1669), which prints one line of its own.
	var held *heldStderr
	if rr != nil {
		held = &heldStderr{dst: cmd.Stderr}
		cmd.Stderr = held
	}
	data, err := cmd.Output()
	// mayHaveSpawned marks a failure that may have left a terminal, for an
	// untracked launch only (maybeSpawned).
	mayHaveSpawned := func(err error) error {
		if rr == nil {
			return maybeSpawned{err}
		}
		return err
	}
	if err != nil {
		var exitErr *exec.ExitError
		refused := errors.As(err, &exitErr) && !killedBySignal(err)
		notStarted := cmd.Process == nil
		if ctx.Err() != nil || errors.Is(err, exec.ErrWaitDelay) || (rr != nil && !refused && !notStarted) {
			// A terminal may exist: the reservation stays. This covers a launcher a
			// signal ended and any other failure after it started: neither can prove
			// that herdr-core had not created the terminal yet.
			held.flush()
			unknown := fmt.Errorf("unknown Herdr Core launch status: %w; inspect herdr-core ls before retrying", err)
			if notStarted {
				return unknown
			}
			return mayHaveSpawned(unknown)
		}
		launchErr := fmt.Errorf("launching Herdr terminal %q: %w", name, err)
		if rr != nil {
			// herdr-core ran to a non-zero exit and refused, or it could not start at
			// all: no terminal was created. Only a refusal while a live terminal
			// holds the name is worth a better message, and only a probe proves it:
			// Core's error text is not a stable contract.
			if refused && probeName(endpoint, name) == herdr.Present {
				return rr.release(fmt.Errorf("the Herdr terminal name %q is already used by a live Herdr Core terminal; close that terminal, or rerun with --backend tmux", name))
			}
			held.flush()
			return rr.release(launchErr)
		}
		if !refused && !notStarted {
			return mayHaveSpawned(launchErr)
		}
		return launchErr
	}
	held.flush()
	var receipt struct {
		Address string `json:"address"`
	}
	if json.Unmarshal(data, &receipt) != nil || !herdrLocalAddress.MatchString(receipt.Address) {
		return mayHaveSpawned(errors.New("invalid Herdr Core launch receipt; inspect herdr-core ls before retrying"))
	}
	confirmRefused := false
	if rr != nil {
		placement := refinerun.Placement{Address: receipt.Address}
		if confirmRefused, err = rr.confirm(placement); err != nil {
			return fmt.Errorf("the Herdr terminal %q was created but %w: %w; inspect herdr-core ls before retrying", name, err, ErrWindowSpawned)
		}
		if confirmRefused {
			// The reservation was no longer held: the terminal exists but no record
			// tracks it. Report unknown and print no address; the note below still
			// prints because the terminal exists.
			*result = rr.notOwned()
		} else {
			*result = rr.launched(placement)
		}
	}
	if !confirmRefused {
		// The receipt and reservation use Core's unique terminal identity.
		// Naming the app's tab is cosmetic and must never invite a second run.
		if labels.space != "" && labels.tabName != "" {
			if err := herdr.NameLaunchTab(ctx, receipt.Address, labels.space, name, labels.tabName); err != nil {
				_, _ = fmt.Fprintf(opts.warnWriter(), "Herdr terminal %s launched, but its tab could not be named\n", receipt.Address)
			}
		}
		if _, err = fmt.Fprintln(out, receipt.Address); err != nil {
			return mayHaveSpawned(err)
		}
	}
	if remoteControl != "" {
		_, err = fmt.Fprintln(opts.warnWriter(), remoteControlLine(remoteControl))
	}
	return err
}
