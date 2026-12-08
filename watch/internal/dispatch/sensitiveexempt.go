package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// SensitiveExemptStatus is the closed set of outcomes ResolveSensitiveExemptions
// reports (#1621). Only SensitiveExemptOK can carry exemptions; every other
// status means no exemption applies and the full built-in sensitive-path set
// stays in force.
type SensitiveExemptStatus string

const (
	// SensitiveExemptOK: the key is present, well formed and was read at the
	// confirmed default-branch tip (an empty array is OK with no exemptions).
	SensitiveExemptOK SensitiveExemptStatus = "ok"
	// SensitiveExemptAbsent: the confirmed tip has no .cenci/config.json, or the
	// file has no `security.sensitivePathExemptions` key.
	SensitiveExemptAbsent SensitiveExemptStatus = "absent"
	// SensitiveExemptMalformed: the file or the key is not the documented shape.
	SensitiveExemptMalformed SensitiveExemptStatus = "malformed"
	// SensitiveExemptUnconfirmed: the default-branch tip could not be confirmed
	// against the remote (unreachable, timed out, branch not advertised, or the
	// confirmed commit is still missing after one fetch).
	SensitiveExemptUnconfirmed SensitiveExemptStatus = "unconfirmed"
	// SensitiveExemptUnreadable: the repository identity, the default-branch
	// name or the committed file could not be read at all.
	SensitiveExemptUnreadable SensitiveExemptStatus = "unreadable"
)

// SensitiveExemptions is ResolveSensitiveExemptions' JSON result. Exemptions is
// never nil. Ref is the confirmed default-branch commit the key was read at,
// empty when no commit was confirmed and readable. Detail names the failure
// class (git error text only) and is empty on ok and absent; it never carries
// .cenci/config.json content or a network call's stderr, which can echo a
// remote URL.
type SensitiveExemptions struct {
	Status     SensitiveExemptStatus `json:"status"`
	Exemptions []string              `json:"exemptions"`
	Ignored    int                   `json:"ignored"`
	Ref        string                `json:"ref"`
	Detail     string                `json:"detail"`
}

// sensitiveExemptTimeout bounds every git call the resolver makes, so a hung
// remote can never stall the planning phase that calls it. It is a variable so
// a test can shorten it.
var sensitiveExemptTimeout = gitTimeout

// sensitiveExemptFetch brings the confirmed default branch's objects in when
// the confirmed commit is missing locally. A variable so a test can observe
// and fail it.
var sensitiveExemptFetch = fetchSensitiveExemptBranch

// sensitiveExemptGit is execGitSeparate with its own overridable timeout and
// the timeout cause joined into the error (watch/docs/go-gotchas.md): a git
// process killed at the deadline returns a bare "signal: killed" that callers
// could not tell from any other failure. Same gitEnv hardening, same
// gitWaitDelay-bounded Wait, stdout and stderr kept apart.
//
// Every call passes the global --no-replace-objects (before any -c option and
// the subcommand): a refs/replace/* entry in the repository could otherwise
// substitute the confirmed commit's content, and the read is only trustworthy
// if the object read is the object the remote confirmed.
func sensitiveExemptGit(dir string, args ...string) (stdout, stderr string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), sensitiveExemptTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir, "--no-replace-objects"}, args...)...)
	cmd.Env = gitEnv()
	cmd.WaitDelay = gitWaitDelay
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err = cmd.Run()
	if err != nil && (ctx.Err() == context.DeadlineExceeded || errors.Is(err, exec.ErrWaitDelay)) {
		err = errors.Join(err, context.DeadlineExceeded)
	}
	return strings.TrimSpace(outBuf.String()), strings.TrimSpace(errBuf.String()), err
}

// fetchSensitiveExemptBranch is the resolver's one bounded fetch: only the
// default branch, no tags, repo hooks disabled like every unattended fetch. The
// read that follows is by commit ID, so whether the default refspec also
// updates refs/remotes/origin/<branch> is irrelevant to the result.
func fetchSensitiveExemptBranch(dir, branch string) error {
	_, _, err := sensitiveExemptGit(dir, "-c", "core.hooksPath=/dev/null", "fetch", "--no-tags", "origin", remoteHeadRef(branch))
	return err
}

// networkFailureDetail renders a failed network git call for Detail: the
// timeout, or the exec error text. git's stderr is deliberately not included,
// because it can echo the remote's URL.
func networkFailureDetail(what string, err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return what + " timed out"
	}
	return fmt.Sprintf("%s failed: %s", what, collapseLines(err.Error()))
}

// ResolveSensitiveExemptions reads `security.sensitivePathExemptions` from the
// committed .cenci/config.json at the default-branch tip that `git ls-remote`
// confirms during this call (#1621), the same trust anchor dispatch's
// planning.autonomy gate uses (#903): an uncommitted edit, a local unpushed
// commit or a moved tracking ref can never exempt its own changes. Any failed
// or inconclusive read is a non-ok status with no exemptions.
//
// dir must be a repository root with an `origin` remote whose URL names
// owner/name; anything else is SensitiveExemptUnreadable.
func ResolveSensitiveExemptions(dir string) SensitiveExemptions {
	identity, err := DetectRepoIdentity(dir)
	if err != nil {
		return sensitiveExemptResult(SensitiveExemptUnreadable, "", "repository identity unavailable: "+collapseLines(err.Error()))
	}
	return resolveSensitiveExemptionsAt(identity.Dir, identity.Repo)
}

// sensitiveExemptResult builds a result with the never-nil empty list.
func sensitiveExemptResult(status SensitiveExemptStatus, ref, detail string) SensitiveExemptions {
	return SensitiveExemptions{Status: status, Exemptions: make([]string, 0), Ref: ref, Detail: detail}
}

// resolveSensitiveExemptionsAt is ResolveSensitiveExemptions after the identity
// check: dir is the repository root and repo its "owner/name", the key the
// default-branch metadata read (defaultBranchFn) is asked about.
func resolveSensitiveExemptionsAt(dir, repo string) SensitiveExemptions {
	branch, err := defaultBranchFn(repo)
	if err != nil {
		return sensitiveExemptResult(SensitiveExemptUnreadable, "", "default branch metadata read failed: "+collapseLines(err.Error()))
	}
	if reason := invalidDefaultBranchReason(dir, branch); reason != "" {
		return sensitiveExemptResult(SensitiveExemptUnreadable, "", reason)
	}

	oid, reason := lsRemoteSensitiveExemptOID(dir, branch)
	if oid == "" {
		return sensitiveExemptResult(SensitiveExemptUnconfirmed, "", reason)
	}

	// The confirmed commit may not be local yet (the remote moved on since the
	// last fetch). One bounded fetch, then it either is local or the result is
	// unconfirmed.
	if !hasSensitiveExemptCommit(dir, oid) {
		if err := sensitiveExemptFetch(dir, branch); err != nil {
			return sensitiveExemptResult(SensitiveExemptUnconfirmed, "", networkFailureDetail("git fetch", err))
		}
		if !hasSensitiveExemptCommit(dir, oid) {
			return sensitiveExemptResult(SensitiveExemptUnconfirmed, "", "confirmed commit is still missing after git fetch")
		}
	}

	lsOut, lsErrOut, lsErr := sensitiveExemptGit(dir, "ls-tree", "--full-tree", "--name-only", oid, "--", repoConfigPath)
	if lsErr != nil {
		return sensitiveExemptResult(SensitiveExemptUnreadable, oid, gitFailureDetail("git ls-tree failed", lsErr, lsErrOut))
	}
	if lsOut == "" {
		return sensitiveExemptResult(SensitiveExemptAbsent, oid, "")
	}
	content, showErrOut, showErr := sensitiveExemptGit(dir, "show", oid+":"+repoConfigPath)
	if showErr != nil {
		return sensitiveExemptResult(SensitiveExemptUnreadable, oid, gitFailureDetail("git show failed", showErr, showErrOut))
	}
	return parseSensitiveExemptions(content, oid)
}

// lsRemoteSensitiveExemptOID returns the commit `git ls-remote --exit-code
// origin refs/heads/<branch>` reports as the remote's current tip, or "" and a
// one-line reason (never git's stderr).
func lsRemoteSensitiveExemptOID(dir, branch string) (oid, reason string) {
	headRef := remoteHeadRef(branch)
	out, _, err := sensitiveExemptGit(dir, "ls-remote", "--exit-code", "origin", headRef)
	if err != nil {
		// --exit-code makes "no matching ref" exit 2, distinct from a command
		// failure (exit 128, a timeout kill, a missing binary).
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 2 && !errors.Is(err, context.DeadlineExceeded) {
			return "", "remote " + branch + " not advertised by origin"
		}
		return "", networkFailureDetail("git ls-remote", err)
	}
	oid, ok := parseLsRemoteOID(out, headRef)
	if !ok {
		return "", "git ls-remote output for " + headRef + " was malformed"
	}
	return oid, ""
}

// hasSensitiveExemptCommit reports whether oid names a commit present locally.
// Any failure counts as missing: the caller's answer to a missing commit is one
// fetch, and a second miss is unconfirmed.
func hasSensitiveExemptCommit(dir, oid string) bool {
	_, _, err := sensitiveExemptGit(dir, "cat-file", "-e", oid+"^{commit}")
	return err == nil
}

// parseSensitiveExemptions decodes the committed config's exemption list.
//
// Like probeRepoAutonomyDetailed, it decodes into map[string]json.RawMessage
// and looks up the literal lowercase keys, never a tagged struct, because
// encoding/json's case-insensitive field fallback would recognize a wrong-case
// key that every other reader of this schema ignores. Explicit nulls are
// malformed, not absent: unmarshalling null into a slice or map is a silent
// no-op that would read as "verified empty".
//
// An entry made only of `*` characters (or empty) exempts every path, so it is
// dropped and counted in Ignored. One non-string element makes the whole key
// malformed: no partial list is ever returned.
func parseSensitiveExemptions(content, ref string) SensitiveExemptions {
	malformed := func(what string) SensitiveExemptions {
		return sensitiveExemptResult(SensitiveExemptMalformed, ref, what)
	}
	top, ok := decodeJSONObject([]byte(content))
	if !ok {
		return malformed(repoConfigPath + " is not a JSON object")
	}
	securityRaw, ok := top["security"]
	if !ok {
		return sensitiveExemptResult(SensitiveExemptAbsent, ref, "")
	}
	security, ok := decodeJSONObject(securityRaw)
	if !ok {
		return malformed("security is not a JSON object")
	}
	exemptionsRaw, ok := security["sensitivePathExemptions"]
	if !ok {
		return sensitiveExemptResult(SensitiveExemptAbsent, ref, "")
	}
	var elements []json.RawMessage
	if bytes.Equal(bytes.TrimSpace(exemptionsRaw), []byte("null")) || json.Unmarshal(exemptionsRaw, &elements) != nil {
		return malformed("security.sensitivePathExemptions is not an array")
	}
	result := sensitiveExemptResult(SensitiveExemptOK, ref, "")
	for _, el := range elements {
		var glob string
		if json.Unmarshal(el, &glob) != nil || bytes.Equal(bytes.TrimSpace(el), []byte("null")) {
			return malformed("security.sensitivePathExemptions has a non-string element")
		}
		if strings.Trim(glob, "*") == "" {
			result.Ignored++
			continue
		}
		result.Exemptions = append(result.Exemptions, glob)
	}
	return result
}

// decodeJSONObject decodes raw as a JSON object. A literal null (which
// json.Unmarshal accepts into a map without error) is not an object.
func decodeJSONObject(raw []byte) (map[string]json.RawMessage, bool) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return nil, false
	}
	return obj, true
}
