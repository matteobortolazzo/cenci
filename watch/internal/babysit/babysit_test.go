package babysit

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
)

// TestMain pins the fleetConfigPath seam to "" (disabled) for every test in
// the package (watch/docs/test-isolation.md's "audit ALL existing tests"
// rule): without this, a dev machine with automerge.enabled: true in
// ~/.config/cenci/config.json would make every pre-existing tick test issue
// an unscripted 5th gh call and fail. Tests that need automerge enabled
// override the seam themselves (see automerge_test.go's
// withFleetAutomergeEnabled) and restore it via t.Cleanup, which puts the
// seam back to this "" pin, not whatever the real environment had set.
//
// It also pins the #1457 worker-inventory seams: tmuxPaneInventory reports a
// session with no repair worker, and gitCommonDir fails, so no test runs a real
// tmux or git unless it installs its own stub or fake binary.
//
// #1469: every babysit repair launch now goes through the shared admission
// ledger, so TestMain also keeps the whole admission path off the real host
// (watch/docs/test-isolation.md). XDG_STATE_HOME points at a temp directory, so
// the default ledger (capacity.Dir) is a throwaway one, and the daemon snapshot,
// orphan count, tmux inventory and limits seams answer "an empty host with the
// default cap of 3". An entry a test leaves in that ledger is released by the
// next tick, whose inventory is complete and shows no window. Tests that
// exercise admission install their own seams through newCapHarness.
//
// #1622: the pre-merge recheck settles the check set over checkSettleReads reads
// checkSettleInterval apart. TestMain keeps the production values in
// productionCheckSettleReads/productionCheckSettleInterval (the defaults pin in
// checksettle_test.go reads them) and runs every test with one read and no
// wait, so an existing tick fixture that scripts one `pr checks` read per
// recheck neither sleeps for real nor runs out of script. Tests of the settle
// behavior install their own values with withCheckSettle.
//
// #1712: the wait between ticks can poll for a wake marker and probe the PR.
// TestMain pins loadHostSettings to the fallback settings (60m ceiling, probe
// off) and wakePollInterval to 0 (no marker polling), so every existing Run
// fixture still waits with exactly one sleep(delay) per wait and never reads a
// developer's fleet config. Tests of the wait loop (wake_test.go) install their
// own settings, poll interval and a waitNow clock that their sleep stub advances.
func TestMain(m *testing.M) {
	productionCheckSettleReads, productionCheckSettleInterval = checkSettleReads, checkSettleInterval
	restoreSettle := SetCheckSettleForTest(1, 0)
	originalHostSettings, originalPoll := loadHostSettings, wakePollInterval
	loadHostSettings = func(time.Duration) (hostSettings, []string) { return fallbackSettings, nil }
	wakePollInterval = 0
	original := fleetConfigPath
	originalPolicy := localPolicyPath
	originalInventory := tmuxPaneInventory
	originalCommonDir := gitCommonDir
	originalLedger, originalSnapshot, originalOrphans := capacityLedgerFn, daemonSnapshotFn, orphanCountFn
	originalCleanup, originalLimits := cleanupInventoryFn, limitsPath
	originalState, hadState := os.LookupEnv("XDG_STATE_HOME")
	stateHome, err := os.MkdirTemp("", "babysit-state-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "babysit TestMain:", err)
		os.Exit(1)
	}
	if err := os.Setenv("XDG_STATE_HOME", stateHome); err != nil {
		fmt.Fprintln(os.Stderr, "babysit TestMain:", err)
		os.Exit(1)
	}
	fleetConfigPath = func() string { return "" }
	localPolicyPath = func() string { return filepath.Join(stateHome, "no-config.json") }
	tmuxPaneInventory = func(string, string) (string, error) { return noWorkerInventory, nil }
	gitCommonDir = func(string) (string, error) { return "", errors.New("gitCommonDir is not stubbed in this test") }
	daemonSnapshotFn = func() ([]capacity.Session, error) { return nil, nil }
	orphanCountFn = func() (int, error) { return 0, nil }
	cleanupInventoryFn = func(string) (tmux.CleanupInventory, error) { return tmux.CleanupInventory{}, nil }
	limitsPath = func() string { return filepath.Join(stateHome, "no-config.json") }
	restoreCapability := SetWorkflowCapability(func(string, string) bool { return true })
	// #2046: no test reaches a real Core. A test that launches a Core worker
	// installs its own `cenci run`, and one that needs an outage its own check.
	originalRunCenci, originalReadiness, originalCoreInventory := runCenci, coreReadiness, coreInventoryFn
	runCenci = func([]string, string, ...string) (string, string, error) {
		return "", "", fmt.Errorf("%w: runCenci is not stubbed in this test", errCenciNotStarted)
	}
	coreReadiness = func(context.Context, string) herdr.CoreReadiness {
		return herdr.CoreReadiness{State: herdr.CoreReady, Allows: true}
	}
	coreInventoryFn = func(string, []capacity.Entry) (capacity.SocketInventory, error) {
		return capacity.SocketInventory{}, errors.New("coreInventoryFn is not stubbed in this test")
	}
	// #1739: the arm fixtures that stub startSupervisor never run a child, so
	// nothing would confirm the supervision record. The fake confirms it as this
	// process, then runs the real wait; the supervision tests that need the
	// unconfirmed paths install their own wait (armEnv.await/realWait).
	originalAwait := awaitConfirmation
	awaitConfirmation = confirmingAwait
	code := m.Run()
	awaitConfirmation = originalAwait
	runCenci, coreReadiness, coreInventoryFn = originalRunCenci, originalReadiness, originalCoreInventory
	restoreCapability()
	restoreSettle()
	loadHostSettings, wakePollInterval = originalHostSettings, originalPoll
	fleetConfigPath = original
	localPolicyPath = originalPolicy
	tmuxPaneInventory = originalInventory
	gitCommonDir = originalCommonDir
	capacityLedgerFn, daemonSnapshotFn, orphanCountFn = originalLedger, originalSnapshot, originalOrphans
	cleanupInventoryFn, limitsPath = originalCleanup, originalLimits
	if hadState {
		_ = os.Setenv("XDG_STATE_HOME", originalState)
	} else {
		_ = os.Unsetenv("XDG_STATE_HOME")
	}
	_ = os.RemoveAll(stateHome)
	os.Exit(code)
}

// productionCheckSettleReads and productionCheckSettleInterval hold the
// package's production settle defaults, saved by TestMain before it installs the
// test values (#1622).
var (
	productionCheckSettleReads    int
	productionCheckSettleInterval time.Duration
)

// noWorkerInventory is a 3-column pane inventory with no repair worker in it.
const noWorkerInventory = "1-implement\t0\t\n"

// paneRowOf renders one inventory row: window name, pane_dead and repo-dir.
func paneRowOf(window string, dead bool, repoDir string) string {
	d := "0"
	if dead {
		d = "1"
	}
	return window + "\t" + d + "\t" + repoDir + "\n"
}

// stubPanes replaces the tmuxPaneInventory seam with inventory, which receives
// the 1-based read number, and returns the recorded reads as
// "<socket>|<session>".
func stubPanes(t *testing.T, inventory func(read int) (string, error)) *[]string {
	t.Helper()
	var reads []string
	original := tmuxPaneInventory
	tmuxPaneInventory = func(socket, session string) (string, error) {
		reads = append(reads, socket+"|"+session)
		return inventory(len(reads))
	}
	t.Cleanup(func() { tmuxPaneInventory = original })
	return &reads
}

// panesAlways serves the same inventory on every read.
func panesAlways(inventory string) func(int) (string, error) {
	return func(int) (string, error) { return inventory, nil }
}

// TestGhJSONRejectsNonzeroExitEvenWithValidJSON is the #886 fail-closed
// rewrite of the deleted TestGhJSONAcceptsChecksExitWithValidJSON: ghJSON no
// longer tolerates a nonzero gh exit just because stdout still happens to
// decode as valid JSON, for both `gh pr checks` (the old carve-out's exact
// exit-8-pending case) and an ordinary non-checks command -- covering AC 1
// ("non-check gh commands ... fail closed") and AC 2 ("gh pr checks accepts
// only the documented pending exit with complete valid JSON") together.
func TestGhJSONRejectsNonzeroExitEvenWithValidJSON(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"gh pr checks exit 8 with valid JSON must now be an error (no more carve-out)", []string{"pr", "checks", "42"}},
		{"a non-checks command exiting nonzero with valid JSON stdout must also error", []string{"pr", "view", "42"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := execGh
			execGh = func(...string) (string, string, error) {
				return `[{"bucket":"fail","name":"test"}]`, "", errors.New("exit status 1")
			}
			t.Cleanup(func() { execGh = original })
			var checks []check
			if err := ghJSON(&checks, tc.args...); err == nil {
				t.Fatalf("ghJSON(%v): err = nil, want an error: a nonzero gh exit must fail closed even when stdout decodes as valid JSON", tc.args)
			}
		})
	}
}

// TestGhJSONReturnsErrorWhenOutputTruncatedEvenIfDecodable pins #854's item
// 3 fix: execGh's errGhOutputTruncated must surface unconditionally, even
// when the (truncated) stdout still happens to decode successfully as
// valid JSON -- previously ghJSON's "decode succeeded ⇒ success" shortcut
// ran before the error was ever inspected, silently discarding the
// truncation signal and treating a possibly-incomplete read as complete.
func TestGhJSONReturnsErrorWhenOutputTruncatedEvenIfDecodable(t *testing.T) {
	original := execGh
	execGh = func(...string) (string, string, error) {
		return `[{"bucket":"pass","name":"test"}]`, "", errGhOutputTruncated
	}
	t.Cleanup(func() { execGh = original })
	var checks []check
	err := ghJSON(&checks, "pr", "checks", "42")
	if err == nil {
		t.Fatal("ghJSON: err = nil, want an error when execGh reports truncation, even though stdout still decodes as valid JSON")
	}
	if !errors.Is(err, errGhOutputTruncated) {
		t.Fatalf("ghJSON err = %v, want errors.Is(err, errGhOutputTruncated)", err)
	}
}

// TestGhJSONFailureClassification pins that ghJSON's strict rewrite (#886)
// surfaces execGh's classified sentinel errors unchanged (errors.Is) and
// that classifyGhFailure resolves each to its own distinct, content-specific
// class -- never a bare non-empty check (watch/docs/error-handling.md #446).
func TestGhJSONFailureClassification(t *testing.T) {
	for _, tc := range []struct {
		name    string
		ghErr   error
		wantErr error
		want    string
	}{
		{"timeout", errGhTimeout, errGhTimeout, failureClassTimeout},
		{"cancelled", errGhCancelled, errGhCancelled, failureClassCancelled},
		{"truncated", errGhOutputTruncated, errGhOutputTruncated, failureClassTruncated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := execGh
			execGh = func(...string) (string, string, error) { return "", "", tc.ghErr }
			t.Cleanup(func() { execGh = original })
			var checks []check
			err := ghJSON(&checks, "pr", "checks", "42")
			if err == nil {
				t.Fatal("ghJSON: err = nil, want an error")
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("ghJSON err = %v, want errors.Is(err, %v)", err, tc.wantErr)
			}
			if got := classifyGhFailure(err); got != tc.want {
				t.Fatalf("classifyGhFailure(ghJSON err) = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestGhJSONNonJSONBodyClassifiesAsParse pins ghJSON's decode-failure
// sentinel (errGhDecode, #886): a zero-exit gh call whose stdout is not
// valid JSON at all must classify as failureClassParse, distinct from every
// other failure class.
func TestGhJSONNonJSONBodyClassifiesAsParse(t *testing.T) {
	original := execGh
	execGh = func(...string) (string, string, error) { return "not json", "", nil }
	t.Cleanup(func() { execGh = original })
	var checks []check
	err := ghJSON(&checks, "pr", "checks", "42")
	if err == nil {
		t.Fatal("ghJSON: err = nil, want an error on a non-JSON body with a zero gh exit")
	}
	if !errors.Is(err, errGhDecode) {
		t.Fatalf("ghJSON err = %v, want errors.Is(err, errGhDecode)", err)
	}
	if got := classifyGhFailure(err); got != failureClassParse {
		t.Fatalf("classifyGhFailure(ghJSON err) = %q, want %q", got, failureClassParse)
	}
}

// withCommands stubs both the package's `gh` seam (execGh) and its
// non-`gh` seam (command, still used for `git rev-parse` and the `cenci
// run` self-exec) for the duration of a test, serving responses in order
// for every `gh` invocation and recording every call (both seams) into
// calls in call order -- preserving the pre-#854 `[]string{"gh", ...}`
// recorded-call shape so every existing assertion keeps working unchanged.
//
// It also installs default stubs for the two #975 tmux seams
// (currentTmuxSession/tmuxHasSession): a live session name and a true
// probe are the "everything is fine" defaults, so every pre-existing
// tick()-driven test keeps exercising its intended branch once launch()
// starts consulting these seams (Phase 4) instead of failing on the new
// "no session recorded"/"session gone" gates. Tests that care about the
// tmux-target resolution/probe behavior itself override them directly,
// after calling withCommands. The #1457 pane inventory seam is reset to a
// session with no repair worker; stubPanes overrides it.
func withCommands(t *testing.T, responses []string, calls *[][]string) {
	t.Helper()
	originalCommand := command
	originalExecGh := execGh
	originalCurrentTmuxSession := currentTmuxSession
	originalTmuxHasSession := tmuxHasSession
	originalInventory := tmuxPaneInventory
	i := 0
	// #1738: every `cenci run` argv recorded here, kept apart from *calls because
	// a test may reset that slice mid-test. The cleanup below checks the whole lot.
	var runs [][]string
	command = func(name string, args ...string) ([]byte, error) {
		*calls = append(*calls, append([]string{name}, args...))
		if len(args) > 0 && args[0] == "run" {
			runs = append(runs, slices.Clone(args))
		}
		return []byte(""), nil
	}
	execGh = func(args ...string) (string, string, error) {
		// #1472: the PR conversation read and the collaborator-permission lookup
		// are answered by path, never consuming a positional slot nor appearing in
		// calls, so every positional script keeps its pre-#1472 shape.
		if out, err, ok := ghPathAnswer(args); ok {
			return out, "", err
		}
		*calls = append(*calls, append([]string{"gh"}, args...))
		if i >= len(responses) {
			return "", "", fmt.Errorf("unexpected command: %s", strings.Join(args, " "))
		}
		out := responses[i]
		i++
		return out, "", nil
	}
	currentTmuxSession = func() (string, error) { return "test-session", nil }
	tmuxHasSession = func(string, string) (bool, error) { return true, nil }
	tmuxPaneInventory = func(string, string) (string, error) { return noWorkerInventory, nil }
	t.Cleanup(func() {
		command = originalCommand
		execGh = originalExecGh
		currentTmuxSession = originalCurrentTmuxSession
		tmuxHasSession = originalTmuxHasSession
		tmuxPaneInventory = originalInventory
		for _, args := range runs {
			requireNoCodexOpusRun(t, args)
		}
	})
}

// requireNoCodexOpusRun fails t when a recorded `cenci run` argv sends Opus to
// Codex (--agent codex with --model opus) or runs merge-repair under any agent
// but claude (#1738).
func requireNoCodexOpusRun(t *testing.T, args []string) {
	t.Helper()
	flagValue := func(flag string) string {
		for i, a := range args {
			if a == flag && i+1 < len(args) {
				return args[i+1]
			}
		}
		return ""
	}
	agent, model := flagValue("--agent"), flagValue("--model")
	if agent == "codex" && model == "opus" {
		t.Errorf("cenci run argv %q carries --agent codex and --model opus", args)
	}
	if len(args) > 1 && args[1] == "merge-repair" && agent != "claude" {
		t.Errorf("cenci run argv %q: merge-repair names agent %q, want claude", args, agent)
	}
}

// -- #1472: PR conversation comments and collaborator permission -------------

var (
	// discussionServed is the page body every fake gh serves, for any page, on
	// `repos/<repo>/issues/<n>/comments` (default: no comments); discussionErr, when
	// set, makes that read fail. permissionServed maps a login to the
	// `permission` value `repos/<repo>/collaborators/<login>/permission` answers
	// (an unlisted login is `none`; humanComment's author and the fixtures' inline
	// and review author `reviewer` default to `write`, so a launch over their
	// feedback is trusted unless a test says otherwise, #1539).
	// permissionFailing lists logins whose lookup errors. All are restored by the
	// serve* helpers' cleanup.
	discussionServed = "[]"
	discussionErr    error
	// discussionSequence, when set, serves its k-th body (the last repeats) on
	// the k-th discussion read instead of discussionServed; discussionReads counts
	// the reads (a one-page read is one request).
	discussionSequence []string
	discussionReads    int
	permissionServed   = map[string]string{humanLogin: "write", "reviewer": "write"}
	permissionFailing  = map[string]bool{}

	// #862: the fake `gh api user` answers automationLoginServed (distinct from
	// `reviewer` and humanLogin, so a fixture's ordinary actors never collide with
	// the automation identity) unless automationLoginErr is set. The dismissal
	// timeline (a graphql call naming REVIEW_DISMISSED_EVENT) serves its k-th page
	// from dismissalPagesServed (the last repeats; nil serves one empty, complete
	// page) unless dismissalErr is set. The counters count every such read and
	// every collaborator-permission read per login; trackActorReads zeroes them.
	automationLoginServed = defaultAutomationLogin
	automationLoginErr    error
	automationLoginReads  int
	dismissalPagesServed  []string
	dismissalErr          error
	dismissalReads        int
	permissionReads       = map[string]int{}

	discussionPathRe = regexp.MustCompile(`^repos/[^/]+/[^/]+/issues/[0-9]+/comments\?`)
	permissionPathRe = regexp.MustCompile(`^repos/[^/]+/[^/]+/collaborators/([^/]+)/permission$`)
)

// ghPathAnswer answers the two #1472 gh reads by path. Every fake gh in this
// package that serves a tick calls it first, so a discussion read never shifts a
// positional script.
func ghPathAnswer(args []string) (out string, err error, ok bool) {
	if len(args) < 2 || args[0] != "api" {
		return "", nil, false
	}
	// #862: the dismissal-event timeline read is a graphql call matched by content
	// (its query names REVIEW_DISMISSED_EVENT), never by position, so it can not
	// shift a positional script and is never mistaken for the reviewThreads read.
	if args[1] == "graphql" {
		for _, a := range args[2:] {
			if strings.Contains(a, "REVIEW_DISMISSED_EVENT") {
				dismissalReads++
				if dismissalErr != nil {
					return "", dismissalErr, true
				}
				if len(dismissalPagesServed) > 0 {
					return dismissalPagesServed[min(dismissalReads, len(dismissalPagesServed))-1], nil, true
				}
				return dismissalPage(false, ""), nil, true
			}
		}
		return "", nil, false
	}
	if len(args) != 2 {
		return "", nil, false
	}
	switch {
	case args[1] == "user":
		automationLoginReads++
		if automationLoginErr != nil {
			return "", automationLoginErr, true
		}
		return fmt.Sprintf(`{"login":%q}`, automationLoginServed), nil, true
	case discussionPathRe.MatchString(args[1]):
		discussionReads++
		if len(discussionSequence) > 0 {
			return discussionSequence[min(discussionReads, len(discussionSequence))-1], nil, true
		}
		return discussionServed, discussionErr, true
	case permissionPathRe.MatchString(args[1]):
		login := permissionPathRe.FindStringSubmatch(args[1])[1]
		permissionReads[login]++
		if permissionFailing[login] {
			return "", errors.New("gh: permission lookup failed"), true
		}
		p, listed := permissionServed[login]
		if !listed {
			p = "none"
		}
		return fmt.Sprintf(`{"permission":%q}`, p), nil, true
	}
	return "", nil, false
}

// serveDiscussion makes every fake gh answer the PR conversation read with the
// given comment objects (see discussionJSON).
func serveDiscussion(t *testing.T, comments ...string) {
	t.Helper()
	serveDiscussionBody(t, jsonArray(comments...), nil)
}

// serveDiscussionBody serves a raw page body and error for every page.
func serveDiscussionBody(t *testing.T, body string, err error) {
	t.Helper()
	originalBody, originalErr := discussionServed, discussionErr
	discussionServed, discussionErr = body, err
	t.Cleanup(func() { discussionServed, discussionErr = originalBody, originalErr })
}

// serveDiscussionSequence serves one body per discussion read, in order (the last
// repeats), and restarts the read count: a tick's read, then the pre-merge
// recheck's read, can differ.
func serveDiscussionSequence(t *testing.T, bodies ...string) {
	t.Helper()
	discussionSequence, discussionReads = bodies, 0
	t.Cleanup(func() { discussionSequence, discussionReads = nil, 0 })
}

// servePermission grants login the named collaborator permission.
func servePermission(t *testing.T, login, permission string) {
	t.Helper()
	original := permissionServed
	permissionServed = maps.Clone(original)
	permissionServed[login] = permission
	t.Cleanup(func() { permissionServed = original })
}

// servePermissionFailure makes the collaborator-permission lookup for login
// fail (a gh error), as a timeout or a decode failure would.
func servePermissionFailure(t *testing.T, login string) {
	t.Helper()
	original := permissionFailing
	permissionFailing = maps.Clone(original)
	permissionFailing[login] = true
	t.Cleanup(func() { permissionFailing = original })
}

// defaultAutomationLogin is the login the fake `gh api user` reports: the identity
// the supervisor's own gh (and every worker it launches) acts under (#862).
const defaultAutomationLogin = "cenci-automation"

// serveAutomationLogin makes the fake `gh api user` answer login (an empty or
// malformed one is served as is) or, when err is set, fail.
func serveAutomationLogin(t *testing.T, login string, err error) {
	t.Helper()
	originalLogin, originalErr := automationLoginServed, automationLoginErr
	automationLoginServed, automationLoginErr = login, err
	t.Cleanup(func() { automationLoginServed, automationLoginErr = originalLogin, originalErr })
}

// serveDismissals serves one dismissal-event timeline page per read, in order (the
// last repeats), and restarts the read count. Build pages with dismissalPage and
// dismissalEvent.
func serveDismissals(t *testing.T, pages ...string) {
	t.Helper()
	original := dismissalPagesServed
	dismissalPagesServed, dismissalReads = pages, 0
	t.Cleanup(func() { dismissalPagesServed, dismissalReads = original, 0 })
}

// serveDismissalFailure makes the fake dismissal-event timeline read fail.
func serveDismissalFailure(t *testing.T, err error) {
	t.Helper()
	original := dismissalErr
	dismissalErr = err
	t.Cleanup(func() { dismissalErr = original })
}

// trackActorReads zeroes the identity, timeline and permission read counters for
// this test and zeroes them again afterwards.
func trackActorReads(t *testing.T) {
	t.Helper()
	zero := func() {
		automationLoginReads, dismissalReads = 0, 0
		permissionReads = map[string]int{}
	}
	zero()
	t.Cleanup(zero)
}

// permissionReadTotal is the number of collaborator-permission reads, over every login.
func permissionReadTotal() int {
	n := 0
	for _, c := range permissionReads {
		n += c
	}
	return n
}

// dismissalEvent is one ReviewDismissedEvent timeline node for the review with
// databaseId reviewID; an empty actor serves `"actor": null` (a deleted account).
func dismissalEvent(reviewID int64, actor string) string {
	if actor == "" {
		return fmt.Sprintf(`{"actor":null,"review":{"databaseId":%d}}`, reviewID)
	}
	return fmt.Sprintf(`{"actor":{"login":%q},"review":{"databaseId":%d}}`, actor, reviewID)
}

// dismissalPage is one page of the dismissal-event timeline read.
func dismissalPage(hasNextPage bool, endCursor string, events ...string) string {
	return fmt.Sprintf(`{"data":{"repository":{"pullRequest":{"timelineItems":{"pageInfo":{"hasNextPage":%v,"endCursor":%q},"nodes":[%s]}}}}}`,
		hasNextPage, endCursor, strings.Join(events, ","))
}

// servePermission must override a login the fake already serves (alice defaults
// to write): the override wins, and the default is back once the test ends.
func TestServePermissionOverridesAnAlreadyServedLogin(t *testing.T) {
	path := "repos/o/r/collaborators/" + humanLogin + "/permission"
	served := func() string {
		out, _, _ := ghPathAnswer([]string{"api", path})
		return out
	}
	t.Run("override", func(t *testing.T) {
		servePermission(t, humanLogin, "read")
		if got, want := served(), `{"permission":"read"}`; got != want {
			t.Fatalf("permission for %s = %s, want %s", humanLogin, got, want)
		}
	})
	if got, want := served(), `{"permission":"write"}`; got != want {
		t.Fatalf("after the override's cleanup: permission = %s, want the default %s", got, want)
	}
}

// servePermissionFailure must make an already-failing-or-served login fail, and
// restore it afterwards.
func TestServePermissionFailureOverridesAnAlreadyServedLogin(t *testing.T) {
	path := "repos/o/r/collaborators/" + humanLogin + "/permission"
	t.Run("failure", func(t *testing.T) {
		permissionFailing[humanLogin] = false
		t.Cleanup(func() { delete(permissionFailing, humanLogin) })
		servePermissionFailure(t, humanLogin)
		if _, err, _ := ghPathAnswer([]string{"api", path}); err == nil {
			t.Fatalf("lookup for %s succeeded, want the failure to win over the earlier false entry", humanLogin)
		}
	})
}

// withReviewSeams pins the two review-launch seams: the nonces newReviewNonce
// mints, in order (the last repeats), and the launch clock.
func withReviewSeams(t *testing.T, at time.Time, nonces ...string) {
	t.Helper()
	originalNonce, originalClock := newReviewNonce, launchClock
	n := 0
	newReviewNonce = func() (string, error) {
		i := n
		if i >= len(nonces) {
			i = len(nonces) - 1
		}
		n++
		return nonces[i], nil
	}
	launchClock = func() time.Time { return at }
	t.Cleanup(func() { newReviewNonce, launchClock = originalNonce, originalClock })
}

func openPR() string {
	return `{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":"abc","url":"https://example/pr/42","closingIssuesReferences":[]}`
}

func TestTickQuietBacksOff(t *testing.T) {
	var calls [][]string
	withCommands(t, []string{openPR(), `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`, `[]`, `[]`}, &calls)
	s := State{PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60}
	terminal, delay, err := tick(&s)
	if err != nil || terminal {
		t.Fatalf("tick = terminal %v, err %v", terminal, err)
	}
	if delay != 120*time.Second || s.CurrentDelaySeconds != 120 {
		t.Fatalf("delay = %v, state = %d", delay, s.CurrentDelaySeconds)
	}
	if s.LastHeadSHA != "abc" || s.FixAttempts != 0 {
		t.Fatalf("unexpected CI state: %#v", s)
	}
}

func TestTickLaunchesAddressReviewForNewFeedback(t *testing.T) {
	var calls [][]string
	// #897: reconcileFeedback now runs before detectNewFeedbackKeys, so the
	// new comment:7 key does not exist yet when reconcileFeedback's own
	// hasCommentKey gate is evaluated (PendingKeys/AddressedKeys are both
	// still empty at that point) -- its lazy GraphQL thread fetch never fires
	// this tick, and the 5th scripted response below (unresolvedThread) is
	// never consumed; withCommands tolerates the surplus. comment:7 is added
	// to PendingKeys only after reconcileFeedback returns, so it still
	// reaches the #885 dedup-driven address-review launch (PendingKeys \
	// LaunchedKeys) unlaunched, and PendingKeys still equals [comment:7]
	// afterward, matching the assertions below.
	unresolvedThread := `{"data":{"repository":{"pullRequest":{"reviewThreads":{"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[{"isResolved":false,"comments":{"totalCount":1,"nodes":[{"databaseId":7}]}}]}}}}}`
	withCommands(t, []string{openPR(), `[]`, `[{"id":7,"updated_at":"2026-01-02T00:00:00Z","user":{"login":"reviewer"}}]`, `[]`, unresolvedThread}, &calls)
	s := State{PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 300, CurrentDelaySeconds: 900, LaunchSession: "work"}
	_, delay, err := tick(&s)
	if err != nil {
		t.Fatal(err)
	}
	if delay != 300*time.Second || s.PendingCommentAt == "" || !reflect.DeepEqual(s.PendingKeys, []string{"comment:7"}) {
		t.Fatalf("unexpected state: %#v", s)
	}
	if !reflect.DeepEqual(s.LaunchedKeys, []string{"comment:7"}) {
		t.Fatalf("LaunchedKeys = %v, want [comment:7]: still dispatched exactly once, holding automerge until GitHub reports resolution", s.LaunchedKeys)
	}
	found := false
	for _, c := range calls {
		if len(c) > 3 && c[1] == "run" && c[2] == "babysit-review" && strings.HasPrefix(c[3], "42 --receipt-nonce ") {
			found = true
		}
	}
	if !found {
		t.Fatalf("address-review was not launched: %#v", calls)
	}
}

// TestTickBannerFirstLineCommentIsExcludedFromDetection is #897 Item 3 (AC
// 10): an inline comment whose first line is the cenci attribution banner
// must be ignored entirely by detectNewFeedbackKeys -- no key recorded, no
// dispatch, no automerge hold, and no contribution to PendingCommentAt --
// since once Item 2 makes post-resolution comments actionable, cenci's own
// address-review reply would otherwise re-trigger dispatch indefinitely.
func TestTickBannerFirstLineCommentIsExcludedFromDetection(t *testing.T) {
	bannerBody := "> 🤖 **cenci** — review reply posted by `/cenci:address-review` (posting replies).\n\nJust re-checking this."
	bodyJSON, err := json.Marshal(bannerBody)
	if err != nil {
		t.Fatal(err)
	}
	comments := fmt.Sprintf(`[{"id":7,"body":%s,"updated_at":"2026-01-02T00:00:00Z","user":{"login":"reviewer"}}]`, bodyJSON)
	var calls [][]string
	withCommands(t, []string{openPR(), `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`, comments, `[]`}, &calls)
	s := State{PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 300, CurrentDelaySeconds: 900, LaunchSession: "work"}
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}
	if len(s.PendingKeys) != 0 {
		t.Fatalf("PendingKeys = %v, want empty: a banner-first-line comment must never become a key", s.PendingKeys)
	}
	if s.PendingCommentAt != "" {
		t.Fatalf("PendingCommentAt = %q, want empty: a banner-excluded comment must not contribute to the newest timestamp either", s.PendingCommentAt)
	}
	if n := countAddressReviewLaunches(calls); n != 0 {
		t.Fatalf("address-review launches = %d, want 0: a banner-excluded comment must never dispatch: %#v", n, calls)
	}
}

// TestTickBannerOnLaterLineIsStillDetectedNormally is #897 Item 3's
// watch/AGENTS.md-mandated regression case: the banner exclusion is narrowed
// to the comment's *first* line only -- a comment that merely contains the
// banner text somewhere later in its body (e.g. a human quoting cenci's own
// reply while raising a new point) must still be detected exactly as an
// ordinary new comment would be.
func TestTickBannerOnLaterLineIsStillDetectedNormally(t *testing.T) {
	quotedBannerBody := "Some genuine new review text.\n\n> 🤖 **cenci** — review reply posted by `/cenci:address-review` (posting replies)."
	bodyJSON, err := json.Marshal(quotedBannerBody)
	if err != nil {
		t.Fatal(err)
	}
	comments := fmt.Sprintf(`[{"id":7,"body":%s,"updated_at":"2026-01-02T00:00:00Z","user":{"login":"reviewer"}}]`, bodyJSON)
	var calls [][]string
	withCommands(t, []string{openPR(), `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`, comments, `[]`}, &calls)
	s := State{PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 300, CurrentDelaySeconds: 900, LaunchSession: "work"}
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(s.PendingKeys, []string{"comment:7"}) {
		t.Fatalf("PendingKeys = %v, want [comment:7]: the banner exclusion must be scoped to the first line only", s.PendingKeys)
	}
	if s.PendingCommentAt == "" {
		t.Fatal("PendingCommentAt = \"\", want the comment's timestamp recorded")
	}
	if n := countAddressReviewLaunches(calls); n != 1 {
		t.Fatalf("address-review launches = %d, want exactly 1: %#v", n, calls)
	}
}

func TestTickMergedRelabelsClosingIssues(t *testing.T) {
	var calls [][]string
	merged := `{"number":42,"title":"Done","state":"MERGED","url":"https://github.com/o/r/pull/42","closingIssuesReferences":[{"number":9,"url":"https://github.com/o/r/issues/9"}]}`
	// The 4th response answers #811's new post-relabel parent-relationship
	// read (`gh issue view 9 --json parent`); a null parent means
	// reconcileParents does no further work, so this test's original
	// relabel-only assertions still hold unchanged.
	withCommands(t, []string{merged, `{}`, `{}`, `{"parent":null}`}, &calls)
	s := State{PR: "42", Repo: "o/r", Agent: "claude", IntervalSeconds: 60, CurrentDelaySeconds: 60}
	terminal, _, err := tick(&s)
	if err != nil || !terminal {
		t.Fatalf("tick = terminal %v, err %v", terminal, err)
	}
	want := []string{"gh", "issue", "edit", "9", "--repo", "o/r", "--add-label", "Implemented", "--remove-label", "In Review"}
	found := false
	for _, c := range calls {
		if reflect.DeepEqual(c, want) {
			found = true
		}
	}
	if !found {
		t.Fatalf("issue relabel missing: %#v", calls)
	}
}

// -- #2039: a closing reference names a local issue only through its url ------

// mergedPRWithRefs is a merged `pr view` body carrying prURL and the raw closing
// references.
func mergedPRWithRefs(prURL string, refs ...string) string {
	return fmt.Sprintf(`{"number":42,"title":"Done","state":"MERGED","url":%q,"closingIssuesReferences":[%s]}`, prURL, strings.Join(refs, ","))
}

// The exact call list is asserted, so any `gh issue` call for a reference that
// is not in the PR's own repository fails the test.
func TestTickMergedActsOnlyOnTheOwnRepositoryClosingIssues(t *testing.T) {
	const (
		otherRepo = "is in another repository; not relabeled"
		noRepo    = "has an unknown repository; not relabeled"
	)
	skip := func(n int, why string) string { return fmt.Sprintf("PR #42: closing issue #%d %s\n", n, why) }
	for _, tc := range []struct {
		name      string
		refs      []string
		relabeled []int
		skipped   []string
	}{
		{"a local and a foreign issue", []string{closingRefJSON(9), foreignRefJSON(12)}, []int{9}, []string{skip(12, otherRepo)}},
		{"only a foreign issue", []string{foreignRefJSON(9)}, nil, []string{skip(9, otherRepo)}},
		{"the same number here and in another repository", []string{closingRefJSON(9), foreignRefJSON(9)}, []int{9}, []string{skip(9, otherRepo)}},
		{"a reference with no url", []string{`{"number":9}`}, nil, []string{skip(9, noRepo)}},
		{"a reference with an unparseable url", []string{`{"number":9,"url":"://nope"}`}, nil, []string{skip(9, noRepo)}},
		{"every skipped reference gets its own line", []string{foreignRefJSON(12), `{"number":13}`}, nil, []string{skip(12, otherRepo), skip(13, noRepo)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := map[string]ghResp{
				prViewCallKey("42"): {stdout: mergedPRWithRefs(testPRURL, tc.refs...)},
				selfHealKey:         {stdout: `{}`},
			}
			want := []string{"gh " + prViewCallKey("42"), "gh " + selfHealKey}
			for _, n := range tc.relabeled {
				edit := fmt.Sprintf("issue edit %d --repo o/r --add-label Implemented --remove-label In Review", n)
				parent := fmt.Sprintf("issue view %d --repo o/r --json parent", n)
				script[edit] = ghResp{stdout: `{}`}
				script[parent] = ghResp{stdout: `{"parent":null}`}
				want = append(want, "gh "+edit, "gh "+parent)
			}
			var calls [][]string
			ghStub(t, &calls, script)
			s := State{PR: "42", Repo: "o/r", Agent: "claude", IntervalSeconds: 60, CurrentDelaySeconds: 60}

			output := captureStdout(t)
			terminal, _, err := tick(&s)
			out := output()

			if err != nil || !terminal {
				t.Fatalf("tick = terminal %v, err %v, want terminal with no error", terminal, err)
			}
			if got := callLines(calls); !reflect.DeepEqual(got, want) {
				t.Errorf("calls = %#v, want exactly %#v", got, want)
			}
			var skipped []string
			for _, line := range strings.SplitAfter(out, "\n") {
				if strings.Contains(line, "not relabeled") {
					skipped = append(skipped, line)
				}
			}
			if !slices.Equal(skipped, tc.skipped) {
				t.Errorf("skip lines = %q, want %q", skipped, tc.skipped)
			}
		})
	}
}

// A repository renamed while supervised: state still records the old name, both
// URLs carry the new one, so the issue is local.
func TestTickMergedRenamedRepositoryStillRelabelsItsOwnIssues(t *testing.T) {
	const edit = "issue edit 9 --repo o/r --add-label Implemented --remove-label In Review"
	var calls [][]string
	ghStub(t, &calls, map[string]ghResp{
		prViewCallKey("42"):                     {stdout: mergedPRWithRefs("https://github.com/o/renamed/pull/42", `{"number":9,"url":"https://github.com/o/renamed/issues/9"}`)},
		selfHealKey:                             {stdout: `{}`},
		edit:                                    {stdout: `{}`},
		"issue view 9 --repo o/r --json parent": {stdout: `{"parent":null}`},
	})
	s := State{PR: "42", Repo: "o/r", Agent: "claude", IntervalSeconds: 60, CurrentDelaySeconds: 60}

	terminal, _, err := tick(&s)

	if err != nil || !terminal {
		t.Fatalf("tick = terminal %v, err %v, want terminal with no error", terminal, err)
	}
	if n := countCalls(calls, edit); n != 1 {
		t.Fatalf("relabels of #9 = %d, want 1: %#v", n, calls)
	}
}

// Unit table: the malformed-URL matrix an integration test cannot reasonably
// reach.
func TestClassifyClosingIssue(t *testing.T) {
	const issue9 = "https://github.com/o/r/issues/9"
	for _, tc := range []struct {
		name, prURL, issueURL string
		number                int
		want                  issueRepo
	}{
		{"same repository", testPRURL, issue9, 9, issueRepoSame},
		{"owner and name differ only in letter case", testPRURL, "https://GitHub.com/O/R/issues/9", 9, issueRepoSame},
		{"renamed repository, both URLs carry the new name", "https://github.com/o/new/pull/42", "https://github.com/o/new/issues/9", 9, issueRepoSame},
		{"another repository", testPRURL, "https://github.com/o/other/issues/9", 9, issueRepoOther},
		{"another owner", testPRURL, "https://github.com/other/r/issues/9", 9, issueRepoOther},
		{"another host", testPRURL, "https://ghe.example/o/r/issues/9", 9, issueRepoOther},
		{"no PR url", "", issue9, 9, issueRepoUnknown},
		{"PR url without a host", "/o/r/pull/42", issue9, 9, issueRepoUnknown},
		{"PR url is an issue url", "https://github.com/o/r/issues/42", issue9, 9, issueRepoUnknown},
		{"PR url has a further segment", testPRURL + "/files", issue9, 9, issueRepoUnknown},
		{"PR url number is not positive", "https://github.com/o/r/pull/0", issue9, 9, issueRepoUnknown},
		{"PR url has no owner", "https://github.com//r/pull/42", "https://github.com//r/issues/9", 9, issueRepoUnknown},
		{"no issue url", testPRURL, "", 9, issueRepoUnknown},
		{"unparseable issue url", testPRURL, "://nope", 9, issueRepoUnknown},
		{"issue url without a host", testPRURL, "/o/r/issues/9", 9, issueRepoUnknown},
		{"issue url is a pull url", testPRURL, "https://github.com/o/r/pull/9", 9, issueRepoUnknown},
		{"issue url ends in another number", testPRURL, "https://github.com/o/r/issues/12", 9, issueRepoUnknown},
		{"issue url pads the number", testPRURL, "https://github.com/o/r/issues/009", 9, issueRepoUnknown},
		{"issue number is not positive", testPRURL, "https://github.com/o/r/issues/0", 0, issueRepoUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyClosingIssue(tc.prURL, closingIssue{Number: tc.number, URL: tc.issueURL}); got != tc.want {
				t.Errorf("classifyClosingIssue(%q, #%d %q) = %v, want %v", tc.prURL, tc.number, tc.issueURL, got, tc.want)
			}
		})
	}
}

// prViewCallKey is the exact `pr view` call key tick() issues, shared by the
// #811 merge-time parent-reconciliation wiring tests below (each needs to
// script it via the arg-dispatching ghStub, unlike withCommands' sequential
// queue, since these tests also need to script tick's variable-length
// downstream reconcileParents calls by their own distinct argument shape).
func prViewCallKey(pr string) string {
	return fmt.Sprintf("pr view %s --repo o/r --json %s", pr, prViewFields)
}

// TestTickMergedNonChildClosingIssueMakesExactlyOneExtraParentRead pins #811
// items 1 and 4 together: a closing issue that is not itself a split child
// (its native `parent` relationship is null) leaves the existing per-child
// relabel untouched, costs exactly one extra `gh` call (the parent-read),
// and never reaches the parent write/comment-read paths at all.
func TestTickMergedNonChildClosingIssueMakesExactlyOneExtraParentRead(t *testing.T) {
	var calls [][]string
	merged := `{"number":42,"title":"Done","state":"MERGED","url":"https://github.com/o/r/pull/42","closingIssuesReferences":[{"number":9,"url":"https://github.com/o/r/issues/9"}]}`
	ghStub(t, &calls, map[string]ghResp{
		prViewCallKey("42"): {stdout: merged},
		selfHealKey:         {stdout: `{}`},
		"issue edit 9 --repo o/r --add-label Implemented --remove-label In Review": {stdout: `{}`},
		"issue view 9 --repo o/r --json parent":                                    {stdout: `{"parent":null}`},
	})
	s := State{PR: "42", Repo: "o/r", Agent: "claude", IntervalSeconds: 60, CurrentDelaySeconds: 60}
	terminal, _, err := tick(&s)
	if err != nil || !terminal {
		t.Fatalf("tick = terminal %v, err %v", terminal, err)
	}
	wantEdit := []string{"gh", "issue", "edit", "9", "--repo", "o/r", "--add-label", "Implemented", "--remove-label", "In Review"}
	found := false
	for _, c := range calls {
		if reflect.DeepEqual(c, wantEdit) {
			found = true
		}
	}
	if !found {
		t.Fatalf("existing per-child issue relabel missing: %#v", calls)
	}
	if n := countCalls(calls, "issue view 9 --repo o/r --json parent"); n != 1 {
		t.Fatalf("parent-relationship reads = %d, want exactly 1: %#v", n, calls)
	}
	got := writeCalls(calls)
	// #811 fix: the write list also legitimately contains tick's own
	// pre-existing, unconditional "gh label create Implemented" self-heal
	// call (scripted above via selfHealKey -- an unscripted call would fail
	// this test outright -- proving it does fire), alongside the pre-existing
	// child relabel; the substantive #811 property this test pins is that
	// neither of those pre-existing writes, nor any new one, ever targets
	// parent #20 (no *parent* write) on a null-parent closing issue.
	for _, c := range got {
		if strings.Contains(strings.Join(c, " "), "20") {
			t.Fatalf("issued a parent-numbered write on a null-parent closing issue: %#v", got)
		}
	}
	if len(got) != 2 {
		t.Fatalf("writes = %#v, want exactly the pre-existing self-heal and child relabel", got)
	}
	if n := countCalls(calls, "api ", "/comments"); n != 0 {
		t.Fatalf("comment reads = %d, want 0 when the closing issue has no parent: %#v", n, calls)
	}
}

// TestTickMergedParentReadFailureIsNonTerminalAndPreservesChildEdit pins
// #811 item 2: a failure reading a closing child's own parent relationship
// must not be swallowed as "no parent", must surface as tick's own
// non-terminal error (naming the child and the failed operation, so the
// backoff loop retries), and must never discard the child label transition
// that already succeeded earlier in the same tick.
func TestTickMergedParentReadFailureIsNonTerminalAndPreservesChildEdit(t *testing.T) {
	var calls [][]string
	merged := `{"number":42,"title":"Done","state":"MERGED","url":"https://github.com/o/r/pull/42","closingIssuesReferences":[{"number":9,"url":"https://github.com/o/r/issues/9"}]}`
	ghStub(t, &calls, map[string]ghResp{
		prViewCallKey("42"): {stdout: merged},
		selfHealKey:         {stdout: `{}`},
		"issue edit 9 --repo o/r --add-label Implemented --remove-label In Review": {stdout: `{}`},
		"issue view 9 --repo o/r --json parent":                                    {err: errors.New("exit status 1: network unreachable")},
	})
	s := State{PR: "42", Repo: "o/r", Agent: "claude", IntervalSeconds: 60, CurrentDelaySeconds: 60}
	terminal, _, err := tick(&s)
	if err == nil {
		t.Fatal("tick: err = nil, want a non-terminal error when the child's parent-relationship read fails")
	}
	if terminal {
		t.Fatal("tick: terminal = true, want false so the backoff loop retries a parent-read failure")
	}
	if !strings.Contains(err.Error(), "9") || !strings.Contains(err.Error(), reasonParentReadFailed) {
		t.Fatalf("tick err = %q, want it to name child #9 and %q", err.Error(), reasonParentReadFailed)
	}
	wantEdit := []string{"gh", "issue", "edit", "9", "--repo", "o/r", "--add-label", "Implemented", "--remove-label", "In Review"}
	found := false
	for _, c := range calls {
		if reflect.DeepEqual(c, wantEdit) {
			found = true
		}
	}
	if !found {
		t.Fatalf("the already-succeeded child relabel must survive a later parent-read failure in the same tick: %#v", calls)
	}
}

// TestTickMergedGapReportHoldIsTerminalWithDistinguishableStdoutLine pins
// #811 item 9: a parent held by a recorded gap-report comment is a terminal
// success (tick returns true, 0, nil, exactly like the ordinary
// "PR merged" case), not an error, but prints one extra distinguishable line
// naming the held parent before the existing terminal report -- and issues
// zero parent writes while the child's own relabel is retained.
func TestTickMergedGapReportHoldIsTerminalWithDistinguishableStdoutLine(t *testing.T) {
	var calls [][]string
	merged := `{"number":42,"title":"Done","state":"MERGED","url":"https://github.com/o/r/pull/42","closingIssuesReferences":[{"number":9,"url":"https://github.com/o/r/issues/9"}]}`
	script := map[string]ghResp{
		prViewCallKey("42"): {stdout: merged},
		selfHealKey:         {stdout: `{}`},
		"issue edit 9 --repo o/r --add-label Implemented --remove-label In Review": {stdout: `{}`},
		"issue view 9 --repo o/r --json parent":                                    {stdout: parentReadFor9},
		graphKey20:                                                                 {stdout: singleClosedGraph20},
		commentsPage1Key20:                                                         {stdout: commentsJSON("hello\n" + parentGapMarker + "\nmore")},
	}
	ghStub(t, &calls, script)

	r, w, pipeErr := os.Pipe()
	if pipeErr != nil {
		t.Fatalf("os.Pipe: %v", pipeErr)
	}
	originalStdout := os.Stdout
	os.Stdout = w
	s := State{PR: "42", Repo: "o/r", Agent: "claude", IntervalSeconds: 60, CurrentDelaySeconds: 60}
	terminal, _, err := tick(&s)
	_ = w.Close()
	os.Stdout = originalStdout
	out, readErr := io.ReadAll(r)
	if readErr != nil {
		t.Fatalf("read captured stdout: %v", readErr)
	}
	if err != nil || !terminal {
		t.Fatalf("tick = terminal %v, err %v, want terminal success (a gap-report hold is not an error)", terminal, err)
	}
	if !strings.Contains(string(out), "20") {
		t.Fatalf("tick stdout = %q, want a distinguishable line naming held parent #20", string(out))
	}
	wantEdit := []string{"gh", "issue", "edit", "9", "--repo", "o/r", "--add-label", "Implemented", "--remove-label", "In Review"}
	found := false
	for _, c := range calls {
		if reflect.DeepEqual(c, wantEdit) {
			found = true
		}
	}
	if !found {
		t.Fatalf("the child relabel must be retained alongside a held parent: %#v", calls)
	}
	if n := countCalls(calls, "issue edit 20"); n != 0 {
		t.Fatalf("parent 20 must never be edited while held by a gap report: %#v", calls)
	}
	if n := countCalls(calls, "issue close 20"); n != 0 {
		t.Fatalf("parent 20 must never be closed while held by a gap report: %#v", calls)
	}
}

// callLines renders each call as one line, cutting a comment post's free-text
// body after its `--body` flag, so a tick's exact call list can be compared.
func callLines(calls [][]string) []string {
	lines := make([]string, 0, len(calls))
	for _, c := range calls {
		line := strings.Join(c, " ")
		if prefix, _, hasBody := strings.Cut(line, " --body "); hasBody {
			line = prefix + " --body"
		}
		lines = append(lines, line)
	}
	return lines
}

// TestTickAcrossTwoSeparateMergesHoldsUnauditedParent exercises two
// independent merge events through the real tick() entry point. The first
// closes child #5 while sibling #9 is open: parent #20 gets no write. The
// second closes child #9, so every sub-issue is CLOSED, but neither merged PR
// closes the parent: it is held with one comment, never edited or closed
// (#2029). Before #2029 this test was
// TestTickAcrossTwoSeparateMergesClosesParentOnlyAfterSecondChild and expected
// the second tick to close the parent.
func TestTickAcrossTwoSeparateMergesHoldsUnauditedParent(t *testing.T) {
	mergedFirst := `{"number":42,"title":"Child A","state":"MERGED","url":"https://github.com/o/r/pull/42","closingIssuesReferences":[{"id":"I_5","number":5,"url":"https://github.com/o/r/issues/5"}]}`
	var calls1 [][]string
	ghStub(t, &calls1, map[string]ghResp{
		prViewCallKey("42"): {stdout: mergedFirst},
		selfHealKey:         {stdout: `{}`},
		"issue edit 5 --repo o/r --add-label Implemented --remove-label In Review": {stdout: `{}`},
		"issue view 5 --repo o/r --json parent":                                    {stdout: `{"parent":{"number":20}}`},
		graphKey20:                                                                 {stdout: `{"state":"OPEN","subIssues":{"totalCount":2,"nodes":[{"number":5,"state":"CLOSED"},{"number":9,"state":"OPEN"}]}}`},
	})
	s1 := State{PR: "42", Repo: "o/r", Agent: "claude", IntervalSeconds: 60, CurrentDelaySeconds: 60}
	terminal1, _, err1 := tick(&s1)
	if err1 != nil || !terminal1 {
		t.Fatalf("first tick = terminal %v, err %v, want terminal success", terminal1, err1)
	}
	wantCalls1 := []string{
		"gh " + prViewCallKey("42"),
		"gh " + selfHealKey,
		"gh issue edit 5 --repo o/r --add-label Implemented --remove-label In Review",
		"gh issue view 5 --repo o/r --json parent",
		"gh " + graphKey20,
	}
	if got := callLines(calls1); !reflect.DeepEqual(got, wantCalls1) {
		t.Fatalf("first tick calls = %#v, want exactly %#v", got, wantCalls1)
	}

	mergedSecond := `{"number":43,"title":"Child B","state":"MERGED","url":"https://github.com/o/r/pull/43","closingIssuesReferences":[{"id":"I_9","number":9,"url":"https://github.com/o/r/issues/9"}]}`
	var calls2 [][]string
	ghStub(t, &calls2, map[string]ghResp{
		prViewCallKey("43"): {stdout: mergedSecond},
		selfHealKey:         {stdout: `{}`},
		"issue edit 9 --repo o/r --add-label Implemented --remove-label In Review": {stdout: `{}`},
		"issue view 9 --repo o/r --json parent":                                    {stdout: parentReadFor9},
		graphKey20:                                                                 {stdout: allClosedGraph20},
		commentsPage1Key20:                                                         {stdout: commentsJSON("no marker here")},
		commentKey20:                                                               {stdout: `{}`},
	})
	s2 := State{PR: "43", Repo: "o/r", Agent: "claude", IntervalSeconds: 60, CurrentDelaySeconds: 60}
	output := captureStdout(t)
	terminal2, _, err2 := tick(&s2)
	out := output()
	if err2 != nil || !terminal2 {
		t.Fatalf("second tick = terminal %v, err %v, want terminal success", terminal2, err2)
	}
	wantCalls2 := []string{
		"gh " + prViewCallKey("43"),
		"gh " + selfHealKey,
		"gh issue edit 9 --repo o/r --add-label Implemented --remove-label In Review",
		"gh issue view 9 --repo o/r --json parent",
		"gh " + graphKey20,
		"gh " + commentsPage1Key20,
		"gh " + commentKey20,
	}
	if got := callLines(calls2); !reflect.DeepEqual(got, wantCalls2) {
		t.Fatalf("second tick calls = %#v, want exactly %#v", got, wantCalls2)
	}
	const wantLine = "Parent #20 held: no coverage audit ran; run /cenci:close 20\n"
	if !strings.Contains(out, wantLine) {
		t.Fatalf("second tick stdout = %q, want the line %q", out, wantLine)
	}
}

// mergedClosingParent is a merged PR that closes both child #9 and parent #20.
const mergedClosingParent = `{"number":42,"title":"Last child","state":"MERGED","url":"https://github.com/o/r/pull/42","closingIssuesReferences":[{"id":"I_9","number":9,"url":"https://github.com/o/r/issues/9"},{"id":"I_20","number":20,"url":"https://github.com/o/r/issues/20"}]}`

// mergedClosingParentScript answers a tick over mergedClosingParent that
// closes parent #20.
func mergedClosingParentScript() map[string]ghResp {
	script := closeSequenceScript(commentsJSON("no marker here"))
	script[prViewCallKey("42")] = ghResp{stdout: mergedClosingParent}
	script[graphKey20] = ghResp{stdout: allClosedGraph20}
	script["issue edit 9 --repo o/r --add-label Implemented --remove-label In Review"] = ghResp{stdout: `{}`}
	script["issue edit 20 --repo o/r --add-label Implemented --remove-label In Review"] = ghResp{stdout: `{}`}
	script["issue view 20 --repo o/r --json parent"] = ghResp{stdout: `{"parent":null}`}
	return script
}

// TestTickMergedParentClosingReferenceClosesParent pins the audited close
// through tick: the node-ID comparison costs no `gh` call of its own (#2029).
func TestTickMergedParentClosingReferenceClosesParent(t *testing.T) {
	var calls [][]string
	ghStub(t, &calls, mergedClosingParentScript())
	s := State{PR: "42", Repo: "o/r", Agent: "claude", IntervalSeconds: 60, CurrentDelaySeconds: 60}
	terminal, _, err := tick(&s)
	if err != nil || !terminal {
		t.Fatalf("tick = terminal %v, err %v, want terminal success", terminal, err)
	}
	want := []string{
		"gh " + prViewCallKey("42"),
		"gh " + selfHealKey,
		"gh issue edit 9 --repo o/r --add-label Implemented --remove-label In Review",
		"gh issue edit 20 --repo o/r --add-label Implemented --remove-label In Review",
		"gh issue view 9 --repo o/r --json parent",
		"gh issue view 20 --repo o/r --json parent",
		"gh " + graphKey20,
		"gh " + commentsPage1Key20,
		"gh " + selfHealKey,
		"gh " + inReviewSelfHealKey,
		"gh " + editKey20,
		"gh " + closeKey20,
		"gh " + verifyKey20,
	}
	if got := callLines(calls); !reflect.DeepEqual(got, want) {
		t.Fatalf("calls = %#v, want exactly %#v", got, want)
	}
}

// TestTickMergedParentCommentFailureIsPrinted pins that a failed reconciliation
// reaches stdout: the daemon loop retries the returned error without printing it.
func TestTickMergedParentCommentFailureIsPrinted(t *testing.T) {
	var calls [][]string
	script := closeSequenceScript(commentsJSON("no marker here"))
	script[prViewCallKey("42")] = ghResp{stdout: `{"number":42,"title":"Last child","state":"MERGED","url":"https://github.com/o/r/pull/42","closingIssuesReferences":[{"id":"I_9","number":9,"url":"https://github.com/o/r/issues/9"}]}`}
	script[graphKey20] = ghResp{stdout: allClosedGraph20}
	script["issue edit 9 --repo o/r --add-label Implemented --remove-label In Review"] = ghResp{stdout: `{}`}
	script[commentKey20] = ghResp{err: errors.New("exit status 1: rate limited")}
	ghStub(t, &calls, script)
	s := State{PR: "42", Repo: "o/r", Agent: "claude", IntervalSeconds: 60, CurrentDelaySeconds: 60}
	output := captureStdout(t)
	terminal, _, err := tick(&s)
	out := output()
	if err == nil || terminal {
		t.Fatalf("tick = terminal %v, err %v, want a non-terminal comment error", terminal, err)
	}
	for _, want := range []string{"PR #42 merged: reconciliation failed, will retry: ", "parent #20", reasonParentUnauditedCommentFailed} {
		if !strings.Contains(out, want) {
			t.Errorf("tick stdout = %q, want it to contain %q", out, want)
		}
	}
}

// TestTickMergedParentRelabelFailureIsNotAMissingAudit pins that the audit
// evidence is the PR's full closing list, not the issues whose relabel
// succeeded: a failed parent relabel is returned, with no unaudited comment.
func TestTickMergedParentRelabelFailureIsNotAMissingAudit(t *testing.T) {
	var calls [][]string
	script := mergedClosingParentScript()
	script["issue edit 20 --repo o/r --add-label Implemented --remove-label In Review"] = ghResp{err: errors.New("exit status 1: relabel failed")}
	ghStub(t, &calls, script)
	s := State{PR: "42", Repo: "o/r", Agent: "claude", IntervalSeconds: 60, CurrentDelaySeconds: 60}
	terminal, _, err := tick(&s)
	if err == nil || terminal {
		t.Fatalf("tick = terminal %v, err %v, want a non-terminal relabel error", terminal, err)
	}
	if !strings.Contains(err.Error(), "label issue #20") {
		t.Fatalf("tick err = %q, want the relabel failure of #20", err.Error())
	}
	if n := countCalls(calls, "gh issue comment "); n != 0 {
		t.Fatalf("comments posted = %d, want 0: %#v", n, calls)
	}
	if n := countExactCalls(calls, "gh "+closeKey20); n != 1 {
		t.Fatalf("parent close calls = %d, want 1: the evidence still holds: %#v", n, calls)
	}
}

func TestStatePathDoesNotExposeRepositoryName(t *testing.T) {
	p := statePath("/state", "secret-owner/private-repo", "42")
	if strings.Contains(p, "secret") || !strings.HasSuffix(p, "-42.json") {
		t.Fatalf("unsafe state path: %s", p)
	}
}

// -- close guard (#787) ------------------------------------------------------

// TestTickRecordsClosingIssuesAndCIStatus pins the two join keys the close
// guard reads off disk (#787): the issues the PR closes (so a ticket number
// resolves to a supervisor) and the collapsed CI verdict (so a green PR stops
// holding its window open). Both come from data tick already fetches.
func TestTickRecordsClosingIssuesAndCIStatus(t *testing.T) {
	prWithIssue := `{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":"abc","url":"https://example/pr/42","closingIssuesReferences":[{"number":782}]}`
	for _, tc := range []struct {
		name   string
		checks string
		want   string
	}{
		{"failing beats pending", `[{"bucket":"pending","name":"a"},{"bucket":"fail","name":"b"}]`, "failing"},
		{"pending beats pass", `[{"bucket":"pass","name":"a"},{"bucket":"pending","name":"b"}]`, "pending"},
		{"all pass is green", `[{"bucket":"pass","name":"a"}]`, "green"},
		// #924: zero checks now reports ciStatusUnknown instead of "" (D2) --
		// "not started" must not read as "passed" -- and the first such
		// observation must also start the settle clock (checked below).
		{"no checks is unknown", `[]`, ciStatusUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls [][]string
			withCommands(t, []string{prWithIssue, tc.checks, `[]`, `[]`}, &calls)
			s := State{PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60, LaunchSession: "work"}
			if _, _, err := tick(&s); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(s.ClosingIssues, []int{782}) {
				t.Errorf("ClosingIssues = %v, want [782]", s.ClosingIssues)
			}
			if s.CIStatus != tc.want {
				t.Errorf("CIStatus = %q, want %q", s.CIStatus, tc.want)
			}
			if tc.want == ciStatusUnknown && s.ChecksAbsentSince.IsZero() {
				t.Error("ChecksAbsentSince is zero, want tick to start the settle clock on the first zero-checks observation (#924)")
			}
		})
	}
}

// TestCancelBucketCIStatusUnknownBoundedClose is a #1129 inversion of the old
// #787/#854 regression pin (formerly TestCancelBucketCIStillAllowsClose): a
// cancel-bucket-only CI result used to collapse to ciStatusGreen and allow an
// immediate close -- that was ciStatus's fail-open (watch/docs/error-
// handling.md's default-deny rule). It now reports ciStatusUnknown, starts
// the ChecksAbsentSince/ChecksAbsentHeadSHA settle clock (bounded by
// checksSettleGrace, watch/AGENTS.md's #1079 bounded-way-out rule), blocks
// `cenci close` inside the grace, self-heals past it, and never launches
// ci-repair or any other attention workflow (actionable stays false, AC 9) --
// a cancelled check is not a failing one.
func TestCancelBucketCIStatusUnknownBoundedClose(t *testing.T) {
	stubProcessOwned(t, true)
	dir := t.TempDir()
	prWithIssue := `{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":"abc","url":"https://example/pr/42","closingIssuesReferences":[{"number":782}]}`
	var calls [][]string
	withCommands(t, []string{prWithIssue, `[{"bucket":"cancel","name":"a"}]`, `[]`, `[]`}, &calls)
	// PID must be set (mirroring TestBlocksCloseMatrix's live fixture) so
	// supervisorLive's own s.PID > 0 gate is satisfied and stubProcessOwned's
	// stubbed "live" answer is actually consulted -- tick() itself never
	// touches PID, so this value survives unchanged into writeGuardState.
	s := State{PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60, PID: 4242}
	before := time.Now().UTC()
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}
	if s.CIStatus != ciStatusUnknown {
		t.Fatalf("CIStatus = %q, want %q (#1129): a cancel-only bucket must no longer collapse to green", s.CIStatus, ciStatusUnknown)
	}
	if s.ChecksAbsentSince.Before(before) {
		t.Errorf("ChecksAbsentSince = %v, want a timestamp at/after %v: the settle clock must start on this first cancel-bucket observation", s.ChecksAbsentSince, before)
	}
	if _, found := launchCallArgs(calls, "ci-repair"); found {
		t.Fatalf("ci-repair was launched for a cancel-only bucket, want no launch (AC 9): %#v", calls)
	}
	// actionable (a local var in tick, not persisted) is only observable via
	// its backoff side effect: a cancel bucket triggers no other actionable
	// path (no failing checks, no pending review keys, automerge disabled by
	// default in tests), so a false actionable must double CurrentDelaySeconds
	// rather than leave it pinned at IntervalSeconds.
	if s.CurrentDelaySeconds != s.IntervalSeconds*2 {
		t.Errorf("CurrentDelaySeconds = %d, want %d: actionable must stay false for a cancel-only bucket (AC 9), backing off instead of polling at interval", s.CurrentDelaySeconds, s.IntervalSeconds*2)
	}

	writeGuardState(t, dir, s)
	blocks, _ := BlocksClose("782", "", dir)
	if !blocks {
		t.Fatal("BlocksClose = false, want true: a fresh ciStatusUnknown verdict must still block inside the settle grace")
	}

	// Past the settle grace, the same verdict must self-heal and stop
	// blocking -- the bounded-way-out half of the fix (#1079).
	pastGrace := s
	pastGrace.ChecksAbsentSince = time.Now().UTC().Add(-(checksSettleGrace + time.Minute))
	writeGuardState(t, dir, pastGrace)
	blocksPastGrace, _ := BlocksClose("782", "", dir)
	if blocksPastGrace {
		t.Fatal("BlocksClose = true, want false: a ciStatusUnknown verdict must stop blocking once checksSettleGrace has elapsed")
	}
}

// TestCIStatusPrecedenceMatrix pins ciStatus's full precedence contract
// (#1129 Decision): fail > pending > unknown > green. cancel/empty/
// unrecognized buckets are folded into ciStatusUnknown -- closing the guard's
// old fail-open -- but never outrank a genuine fail or pending, and
// skipping stays green-compatible (including a skipping-only, zero-pass set)
// so `cenci close` behavior on this repo's own path-filtered PRs is
// unchanged.
func TestCIStatusPrecedenceMatrix(t *testing.T) {
	for _, tc := range []struct {
		name   string
		checks []check
		want   string
	}{
		{"pending plus cancel is pending: pending outranks unknown", []check{{Bucket: "pending"}, {Bucket: "cancel"}}, ciStatusPending},
		{"fail plus cancel is failing: fail outranks unknown", []check{{Bucket: "fail"}, {Bucket: "cancel"}}, ciStatusFailing},
		{"pass plus skipping is green (unchanged)", []check{{Bucket: "pass"}, {Bucket: "skipping"}}, ciStatusGreen},
		{"skipping-only with zero pass is green (unchanged)", []check{{Bucket: "skipping"}}, ciStatusGreen},
		{"empty-bucket-only is unknown (fail-open closed)", []check{{Bucket: ""}}, ciStatusUnknown},
		{"unrecognized-value-only is unknown (fail-open closed)", []check{{Bucket: "neutral"}}, ciStatusUnknown},
		{"cancel-only is unknown (fail-open closed, inverts old green)", []check{{Bucket: "cancel"}}, ciStatusUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ciStatus(tc.checks)
			if got != tc.want {
				t.Fatalf("ciStatus(%v) = %q, want %q", tc.checks, got, tc.want)
			}
		})
	}
}

// -- CI exit-code tolerance (#923) -------------------------------------------
//
// gh pr checks documents two non-zero "normal state" exit codes -- 8
// (pending) and 1 (a check failed) -- and both still write complete, valid
// JSON to stdout. The bare ghJSON call at both of tick's/
// recheckAutomergeInputs' checks-fetch sites treats every nonzero exit as a
// hard read failure, so a normal pending or failing poll aborts the tick
// early, leaving s.ClosingIssues/s.CIStatus unpublished (the close guard's
// join key and verdict) and never reaching the ci-repair launch or
// automerge evaluation below it. These tests drive that fetch through tick
// itself (never an unexported helper directly) via the extended
// withScriptedCommands stub, which can now express "nonzero exit with JSON
// on stdout AND text on stderr" in a single scripted call.

// TestTickPendingCIExitCodeToleranceKeepsPollingAtInterval pins the exit-8
// (pending) carve-out: the checks fetch still decodes the pending-bucket
// JSON despite the nonzero exit, so the tick reaches the CIStatus/
// ClosingIssues publication and must not back off (a pending CI poll is a
// normal, actionable state, not a quiet no-op).
func TestTickPendingCIExitCodeToleranceKeepsPollingAtInterval(t *testing.T) {
	prWithIssue := `{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":"abc","url":"https://example/pr/42","closingIssuesReferences":[{"number":782}]}`
	var calls [][]string
	withScriptedCommands(t, []scriptedCall{
		{out: prWithIssue},
		{
			out:    `[{"bucket":"pending","name":"test","state":"PENDING"}]`,
			err:    &ghExitError{code: 8, err: errors.New("exit status 8")},
			stderr: "Some checks are still pending",
		},
		{out: `[]`},
		{out: `[]`},
	}, &calls)

	// CurrentDelaySeconds starts already backed off, so an unfixed tick that
	// still treats this as a quiet no-op (or a hard failure) is visible: the
	// former would double it further, the latter would leave it untouched.
	s := State{PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 900}
	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick: %v, want a pending-CI poll to succeed", err)
	}
	if s.CIStatus != "pending" {
		t.Errorf("CIStatus = %q, want %q", s.CIStatus, "pending")
	}
	if !reflect.DeepEqual(s.ClosingIssues, []int{782}) {
		t.Errorf("ClosingIssues = %v, want [782]", s.ClosingIssues)
	}
	if s.CurrentDelaySeconds != s.IntervalSeconds {
		t.Errorf("CurrentDelaySeconds = %d, want %d (IntervalSeconds): a pending CI poll must not back off", s.CurrentDelaySeconds, s.IntervalSeconds)
	}
	if s.Status == "retrying" {
		t.Errorf("Status = %q, want tick to never leave the supervisor in a retrying state for a successful pending-CI poll", s.Status)
	}
}

// TestTickFailingCIExitCodeToleranceLaunchesCIRepair pins the exit-1
// (failing) carve-out: the checks fetch still decodes the fail-bucket JSON
// despite the nonzero exit, reaching the existing failing-checks branch that
// launches ci-repair -- today's bare ghJSON call aborts before ever getting
// there. withScriptedCommands (unlike withCommands) installs no tmux seam
// defaults, so this stubs tmuxHasSession and sets LaunchSession itself
// (launch_test.go's pattern), or the launch would fail and the tick would
// exercise reasonWorkflowLaunchFailed instead.
func TestTickFailingCIExitCodeToleranceLaunchesCIRepair(t *testing.T) {
	prWithIssue := `{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":"abc","url":"https://example/pr/42","closingIssuesReferences":[{"number":782}]}`
	var calls [][]string
	withScriptedCommands(t, []scriptedCall{
		{out: prWithIssue},
		{
			out:    `[{"bucket":"fail","name":"test","state":"FAILURE"}]`,
			err:    &ghExitError{code: 1, err: errors.New("exit status 1")},
			stderr: "1 of 1 checks failing",
		},
		{out: `[]`},
		{out: `[]`},
	}, &calls)
	originalTmuxHasSession := tmuxHasSession
	tmuxHasSession = func(string, string) (bool, error) { return true, nil }
	t.Cleanup(func() { tmuxHasSession = originalTmuxHasSession })

	s := State{PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60, LaunchSession: "work"}
	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick: %v, want a failing-CI poll to succeed", err)
	}
	if s.CIStatus != "failing" {
		t.Errorf("CIStatus = %q, want %q", s.CIStatus, "failing")
	}
	if _, found := launchCallArgs(calls, "ci-repair"); !found {
		t.Fatalf("ci-repair was not launched: %#v", calls)
	}
}

// TestTickChecksUndecodableExitOneNoChecksReportedIsBenign pins the narrow
// exit-1-only stderr fallback: when stdout does not decode at all AND
// stderr matches "no checks reported", the PR genuinely has no checks yet --
// a benign, non-error state, not a read failure.
func TestTickChecksUndecodableExitOneNoChecksReportedIsBenign(t *testing.T) {
	prWithIssue := `{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":"abc","url":"https://example/pr/42","closingIssuesReferences":[{"number":782}]}`
	var calls [][]string
	withScriptedCommands(t, []scriptedCall{
		{out: prWithIssue},
		{
			out:    "not json",
			err:    &ghExitError{code: 1, err: errors.New("exit status 1")},
			stderr: "no checks reported on the 'x' branch",
		},
		{out: `[]`},
		{out: `[]`},
	}, &calls)

	s := State{PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60}
	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick: %v, want the 'no checks reported' fallback to succeed with zero checks", err)
	}
	if s.CIStatus != ciStatusUnknown {
		t.Errorf("CIStatus = %q, want %q (zero checks) (#924)", s.CIStatus, ciStatusUnknown)
	}
	if _, found := launchCallArgs(calls, "ci-repair"); found {
		t.Fatalf("ci-repair must not launch when there are zero checks: %#v", calls)
	}
}

// TestTickChecksUndecodableExitOneUnrelatedStderrIsHardFailure narrows the
// "no checks reported" fallback to its exact stderr match (watch/AGENTS.md's
// Critical Rule against broadening a match-miss exclusion into a silent
// catch-all): undecodable stdout plus unrelated stderr text must remain a
// hard read failure, routed through reasonUpstreamChecksUnreadable. The
// fleet automerge switch is enabled so the recorded reason surfaces the read
// failure itself, rather than recordUpstreamReadFailure's kill-switch
// override (automerge.go:1032-1038: with the switch off, every hold reason
// collapses to reasonAutomergeDisabled).
func TestTickChecksUndecodableExitOneUnrelatedStderrIsHardFailure(t *testing.T) {
	withFleetAutomergeEnabled(t, true)
	prWithIssue := `{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":"abc","url":"https://example/pr/42","closingIssuesReferences":[{"number":782}]}`
	var calls [][]string
	withScriptedCommands(t, []scriptedCall{
		{out: prWithIssue},
		{
			out:    "not json",
			err:    &ghExitError{code: 1, err: errors.New("exit status 1")},
			stderr: "rate limit exceeded",
		},
	}, &calls)

	s := State{PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60}
	if _, _, err := tick(&s); err == nil {
		t.Fatal("tick: err = nil, want unrelated stderr text to remain a hard read failure")
	}
	if s.AutomergeReason != reasonUpstreamChecksUnreadable {
		t.Fatalf("AutomergeReason = %q, want %q", s.AutomergeReason, reasonUpstreamChecksUnreadable)
	}
}

// TestTickChecksExitEightUndecodableIsHardFailureEvenWithNoChecksStderr pins
// that the exit-1-only stderr fallback never widens to exit 8: undecodable
// stdout on exit 8 must be a hard failure even when stderr happens to match
// the "no checks reported" pattern.
func TestTickChecksExitEightUndecodableIsHardFailureEvenWithNoChecksStderr(t *testing.T) {
	prWithIssue := `{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":"abc","url":"https://example/pr/42","closingIssuesReferences":[{"number":782}]}`
	var calls [][]string
	withScriptedCommands(t, []scriptedCall{
		{out: prWithIssue},
		{
			out:    "not json",
			err:    &ghExitError{code: 8, err: errors.New("exit status 8")},
			stderr: "no checks reported on the 'x' branch",
		},
	}, &calls)

	s := State{PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60}
	if _, _, err := tick(&s); err == nil {
		t.Fatal("tick: err = nil, want exit 8 with undecodable stdout to remain a hard failure regardless of stderr content")
	}
}

// TestTickChecksNonCommandFailureClassesAreNotSwallowed is the single most
// important new test: the exit-code tolerance must be gated on
// classifyGhFailure(err) == failureClassCommand, so a timeout, cancellation,
// or truncation joined alongside an otherwise-qualifying ghExitError must
// still be a hard read failure, even though the wrapped exit code (8,
// pending) and stdout (decodable pending JSON) would otherwise qualify for
// the carve-out.
func TestTickChecksNonCommandFailureClassesAreNotSwallowed(t *testing.T) {
	prWithIssue := `{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":"abc","url":"https://example/pr/42","closingIssuesReferences":[{"number":782}]}`
	pendingJSON := `[{"bucket":"pending","name":"test","state":"PENDING"}]`
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"truncated", errors.Join(&ghExitError{code: 8, err: errors.New("exit status 8")}, errGhOutputTruncated)},
		{"timeout", errors.Join(&ghExitError{code: 8, err: errors.New("exit status 8")}, errGhTimeout)},
		{"cancelled", errors.Join(&ghExitError{code: 8, err: errors.New("exit status 8")}, errGhCancelled)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyGhFailure(tc.err); got == failureClassCommand {
				t.Fatalf("test setup: classifyGhFailure(%v) = %q, want a non-command class -- otherwise this case does not exercise the gate", tc.err, got)
			}
			var calls [][]string
			withScriptedCommands(t, []scriptedCall{
				{out: prWithIssue},
				{out: pendingJSON, err: tc.err, stderr: "still pending"},
			}, &calls)
			s := State{PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60}
			if _, _, err := tick(&s); err == nil {
				t.Fatalf("tick: err = nil, want a %s checks-fetch failure to remain a hard failure even though the wrapped exit code (8, pending) and stdout would otherwise qualify for the tolerance", tc.name)
			}
		})
	}
}

// TestTickGenuineChecksReadFailureKeepsClosingIssuesAndSetsCIStatusUnknown
// covers the on-disk half of the close guard's AC: a genuine (non-tolerated)
// checks read failure must still leave s.ClosingIssues populated (published
// before the checks fetch now runs, from the already-completed pr view) and
// must set the new ciStatusUnknown value -- and BlocksClose, reading that
// state back off disk for a live supervisor, must hold.
func TestTickGenuineChecksReadFailureKeepsClosingIssuesAndSetsCIStatusUnknown(t *testing.T) {
	stubProcessOwned(t, true)
	dir := t.TempDir()
	prWithIssue := `{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":"abc","url":"https://example/pr/42","closingIssuesReferences":[{"number":782}]}`
	var calls [][]string
	withScriptedCommands(t, []scriptedCall{
		{out: prWithIssue},
		{
			out:    "not json",
			err:    &ghExitError{code: 1, err: errors.New("exit status 1")},
			stderr: "rate limit exceeded",
		},
	}, &calls)

	s := State{PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60, PID: 4242}
	if _, _, err := tick(&s); err == nil {
		t.Fatal("tick: err = nil, want the genuine checks-fetch failure to surface")
	}
	if !reflect.DeepEqual(s.ClosingIssues, []int{782}) {
		t.Fatalf("ClosingIssues = %v, want [782]: the close-guard join key must be published before the checks fetch, even when the checks fetch itself fails", s.ClosingIssues)
	}
	if s.CIStatus != ciStatusUnknown {
		t.Fatalf("CIStatus = %q, want ciStatusUnknown %q", s.CIStatus, ciStatusUnknown)
	}

	writeGuardState(t, dir, s)
	blocks, _ := BlocksClose("782", "", dir)
	if !blocks {
		t.Fatal("BlocksClose = false, want true: a live supervisor whose last checks read genuinely failed must hold the close guard, not fail open")
	}
}

// TestTickPRViewReadFailureSetsCIStatusUnknown covers the other tick
// upstream-read-failure site: a gh pr view failure (before ClosingIssues can
// even be published, since it comes from the pr view response itself) must
// still record ciStatusUnknown.
func TestTickPRViewReadFailureSetsCIStatusUnknown(t *testing.T) {
	var calls [][]string
	withScriptedCommands(t, []scriptedCall{
		{err: errors.New("exit status 1")},
	}, &calls)

	s := State{PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60}
	if _, _, err := tick(&s); err == nil {
		t.Fatal("tick: err = nil, want the pr view failure to surface")
	}
	if s.CIStatus != ciStatusUnknown {
		t.Fatalf("CIStatus = %q, want ciStatusUnknown %q", s.CIStatus, ciStatusUnknown)
	}
	if s.ChecksAbsentSince.IsZero() {
		t.Error("ChecksAbsentSince is zero, want tick to start the settle clock on a gh pr view failure too (#924 Q1: both unknown causes share the clock)")
	}
}

// -- checks-absent settle clock lifecycle (#924) -----------------------------
//
// Bounds the two ciStatusUnknown-writing causes (zero checks, and a genuine
// gh read failure) with the same checksSettleGrace clock (Q&A 11's Q1
// reconciliation with #923): tick starts/maintains ChecksAbsentSince and
// ChecksAbsentHeadSHA at every unknown-writing site, restarts on a new head
// SHA, and clears once real checks show up again.

// TestTickKeepsChecksAbsentClockAcrossRepeatedZeroChecksTicks pins that a
// second consecutive zero-checks tick, on the same head SHA, must not
// restart the clock -- otherwise a supervisor that keeps polling a no-CI PR
// would never cross the settle grace.
func TestTickKeepsChecksAbsentClockAcrossRepeatedZeroChecksTicks(t *testing.T) {
	prWithIssue := `{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":"abc","url":"https://example/pr/42","closingIssuesReferences":[{"number":782}]}`
	var calls [][]string
	withCommands(t, []string{prWithIssue, `[]`, `[]`, `[]`}, &calls)
	original := time.Now().UTC().Add(-5 * time.Minute)
	s := State{PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60, ChecksAbsentSince: original, ChecksAbsentHeadSHA: "abc"}
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}
	if s.CIStatus != ciStatusUnknown {
		t.Fatalf("CIStatus = %q, want ciStatusUnknown", s.CIStatus)
	}
	if !s.ChecksAbsentSince.Equal(original) {
		t.Errorf("ChecksAbsentSince = %v, want unchanged %v: a repeated zero-checks observation on the same head SHA must not restart the clock", s.ChecksAbsentSince, original)
	}
}

// TestTickRestartsChecksAbsentClockOnNewHeadSHA pins the reset half: a new
// head commit invalidates the previous observation window entirely, even if
// checks are still zero.
func TestTickRestartsChecksAbsentClockOnNewHeadSHA(t *testing.T) {
	prWithIssue := `{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":"def","url":"https://example/pr/42","closingIssuesReferences":[{"number":782}]}`
	var calls [][]string
	withCommands(t, []string{prWithIssue, `[]`, `[]`, `[]`}, &calls)
	stale := time.Now().UTC().Add(-20 * time.Minute)
	s := State{PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60, ChecksAbsentSince: stale, ChecksAbsentHeadSHA: "abc"}
	before := time.Now().UTC()
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}
	if !s.ChecksAbsentSince.After(stale) || s.ChecksAbsentSince.Before(before) {
		t.Errorf("ChecksAbsentSince = %v, want a fresh timestamp at/after %v (a new head SHA must restart the clock)", s.ChecksAbsentSince, before)
	}
	if s.ChecksAbsentHeadSHA != "def" {
		t.Errorf("ChecksAbsentHeadSHA = %q, want %q", s.ChecksAbsentHeadSHA, "def")
	}
}

// TestTickClearsChecksAbsentClockWhenChecksAppear pins the clear side: once
// real checks show up, the clock and its head SHA must be wiped so a later
// gap (e.g. a genuine read failure) starts its own fresh window instead of
// inheriting a stale one.
func TestTickClearsChecksAbsentClockWhenChecksAppear(t *testing.T) {
	prWithIssue := `{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":"abc","url":"https://example/pr/42","closingIssuesReferences":[{"number":782}]}`
	var calls [][]string
	withCommands(t, []string{prWithIssue, `[{"bucket":"pass","name":"a"}]`, `[]`, `[]`}, &calls)
	s := State{
		PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60,
		ChecksAbsentSince: time.Now().UTC().Add(-5 * time.Minute), ChecksAbsentHeadSHA: "abc",
	}
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}
	if s.CIStatus != "green" {
		t.Fatalf("CIStatus = %q, want green", s.CIStatus)
	}
	if !s.ChecksAbsentSince.IsZero() {
		t.Errorf("ChecksAbsentSince = %v, want zero once real checks appear", s.ChecksAbsentSince)
	}
	if s.ChecksAbsentHeadSHA != "" {
		t.Errorf("ChecksAbsentHeadSHA = %q, want empty once real checks appear", s.ChecksAbsentHeadSHA)
	}
}

// TestTickStartsChecksAbsentClockOnGenuineChecksReadFailure covers the Q1
// reconciliation: a genuine (non-tolerated) gh pr checks failure must also
// start the settle clock, exactly like the zero-checks case, so a broken gh
// auth or a lost network eventually stops wedging the window open forever.
func TestTickStartsChecksAbsentClockOnGenuineChecksReadFailure(t *testing.T) {
	prWithIssue := `{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":"abc","url":"https://example/pr/42","closingIssuesReferences":[{"number":782}]}`
	var calls [][]string
	withScriptedCommands(t, []scriptedCall{
		{out: prWithIssue},
		{out: "not json", err: &ghExitError{code: 1, err: errors.New("exit status 1")}, stderr: "rate limit exceeded"},
	}, &calls)
	s := State{PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60}
	before := time.Now().UTC()
	if _, _, err := tick(&s); err == nil {
		t.Fatal("tick: err = nil, want the genuine checks read failure to surface")
	}
	if s.ChecksAbsentSince.Before(before) {
		t.Errorf("ChecksAbsentSince = %v, want a timestamp at/after %v", s.ChecksAbsentSince, before)
	}
	if s.ChecksAbsentHeadSHA != "abc" {
		t.Errorf("ChecksAbsentHeadSHA = %q, want %q", s.ChecksAbsentHeadSHA, "abc")
	}
}

// TestTickKeepsChecksAbsentClockAcrossRepeatedChecksReadFailures pins the
// same no-restart rule for the read-failure cause: repeated failures on the
// same head SHA must not push the settle window out indefinitely.
func TestTickKeepsChecksAbsentClockAcrossRepeatedChecksReadFailures(t *testing.T) {
	prWithIssue := `{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":"abc","url":"https://example/pr/42","closingIssuesReferences":[{"number":782}]}`
	var calls [][]string
	withScriptedCommands(t, []scriptedCall{
		{out: prWithIssue},
		{out: "not json", err: &ghExitError{code: 1, err: errors.New("exit status 1")}, stderr: "rate limit exceeded"},
	}, &calls)
	original := time.Now().UTC().Add(-5 * time.Minute)
	s := State{PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60, ChecksAbsentSince: original, ChecksAbsentHeadSHA: "abc"}
	if _, _, err := tick(&s); err == nil {
		t.Fatal("tick: err = nil, want the genuine checks read failure to surface")
	}
	if !s.ChecksAbsentSince.Equal(original) {
		t.Errorf("ChecksAbsentSince = %v, want unchanged %v across repeated failures on the same head SHA", s.ChecksAbsentSince, original)
	}
}

// -- #1169: ci-repair dispatch race between a tick and CI turning red -------
//
// The ci-repair dispatch guard used to be keyed on LastHeadSHA -- but the
// head-gated reset branch advanced LastHeadSHA on any tick where checks are
// not red *yet* (pending, or green-so-far), burning the only edge the guard
// could fire on. (#1456 removed that head gate: the green reset is now
// head-independent and only runs on a conflict-free green tick.) A tick observing checks still pending or green at a head
// commit, followed by a later tick observing that SAME head commit's checks
// have turned failing, must still dispatch ci-repair -- previously it never
// did, and the PR backed off to the 1h ceiling forever. The two tests below
// drive tick 1 through a REAL tick() call (not fixture pre-seeding) to reach
// pending/green state, precisely because pre-seeding is what let this bug
// ship undetected in every pre-existing test.

// TestTickCIRepairDispatchesOnPendingToFailingTransitionSameSHA is #1169's
// Transition 1 (pending -> failing, same SHA): tick 1 observes
// ciStatusPending at headSHA (reached via a real tick() call), tick 2
// observes ciStatusFailing at the identical HeadRefOID. Tick 2 must dispatch
// exactly one ci-repair, set FixAttempts to 1 and RepairPending to true,
// stay actionable (no backoff), and print no "quiet -- no new actionable
// work" line. The absence assertion is paired with a positive one (the
// automerge-disabled decision line, which recordDecision unconditionally
// prints every tick) so an accidentally-empty stdout capture cannot pass
// vacuously.
func TestTickCIRepairDispatchesOnPendingToFailingTransitionSameSHA(t *testing.T) {
	headSHA := "sha-transition-pending"
	var calls [][]string
	withScriptedCommands(t, []scriptedCall{
		// Tick 1: checks still pending at headSHA.
		{out: cleanOpenPR(headSHA)},
		{out: `[{"bucket":"pending","name":"test","state":"PENDING"}]`},
		{out: `[]`},
		{out: `[]`},
		// Tick 2: same head SHA, checks now failing -- #1169's exact race.
		{out: cleanOpenPR(headSHA)},
		{out: `[{"bucket":"fail","name":"test","state":"FAILURE"}]`},
		{out: `[]`},
		{out: `[]`},
	}, &calls)
	// withScriptedCommands (unlike withCommands) installs no tmux seam
	// defaults (babysit_test.go's withCommands doc comment), so the launch
	// probe and target must be stubbed/set explicitly here.
	originalTmuxHasSession := tmuxHasSession
	tmuxHasSession = func(string, string) (bool, error) { return true, nil }
	t.Cleanup(func() { tmuxHasSession = originalTmuxHasSession })

	s := State{PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60, LaunchSession: "work"}

	// Tick 1 reaches ciStatusPending through a real tick() call.
	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick 1: %v", err)
	}
	if s.CIStatus != ciStatusPending {
		t.Fatalf("tick 1: CIStatus = %q, want %q (test setup)", s.CIStatus, ciStatusPending)
	}
	if n := countWorkflowLaunches(calls, "ci-repair"); n != 0 {
		t.Fatalf("tick 1: ci-repair launches = %d, want 0 (test setup): %#v", n, calls)
	}

	r, w, pipeErr := os.Pipe()
	if pipeErr != nil {
		t.Fatalf("os.Pipe: %v", pipeErr)
	}
	originalStdout := os.Stdout
	os.Stdout = w
	_, delay, err := tick(&s)
	_ = w.Close()
	os.Stdout = originalStdout
	out, readErr := io.ReadAll(r)
	if readErr != nil {
		t.Fatalf("read captured stdout: %v", readErr)
	}

	if err != nil {
		t.Fatalf("tick 2: %v", err)
	}
	if s.CIStatus != ciStatusFailing {
		t.Fatalf("tick 2: CIStatus = %q, want %q (test setup)", s.CIStatus, ciStatusFailing)
	}
	if n := countWorkflowLaunches(calls, "ci-repair"); n != 1 {
		t.Fatalf("tick 2: ci-repair launches = %d, want exactly 1: a failing CI result at an already-observed head SHA must still dispatch a repair (#1169): %#v", n, calls)
	}
	if s.FixAttempts != 1 {
		t.Fatalf("tick 2: FixAttempts = %d, want 1", s.FixAttempts)
	}
	if !s.RepairPending {
		t.Fatal("tick 2: RepairPending = false, want true")
	}
	if delay != time.Duration(s.IntervalSeconds)*time.Second || s.CurrentDelaySeconds != s.IntervalSeconds {
		t.Fatalf("tick 2: delay = %v, CurrentDelaySeconds = %d, want IntervalSeconds (%ds): a dispatched repair must stay actionable, never back off", delay, s.CurrentDelaySeconds, s.IntervalSeconds)
	}
	stdout := string(out)
	if !strings.Contains(stdout, reasonAutomergeDisabled) {
		t.Fatalf("tick 2 stdout = %q, want it to contain the automerge decision line %q -- otherwise the absence check below could pass vacuously on an empty capture", stdout, reasonAutomergeDisabled)
	}
	if strings.Contains(stdout, "quiet — no new actionable work") {
		t.Fatalf("tick 2 stdout = %q, want no 'quiet' backoff line: dispatching ci-repair means this tick is actionable", stdout)
	}
}

// TestTickCIRepairDispatchesOnGreenToFailingTransitionSameSHA is #1169's
// Transition 2 (green -> failing, same SHA): the same two-tick shape as
// above, except tick 1 observes ciStatusGreen (e.g. a check that later
// re-runs and fails, or reports late) rather than pending. A narrow "don't
// burn the SHA while pending" fix would not close this transition -- the
// dedicated LastRepairedSHA field must.
func TestTickCIRepairDispatchesOnGreenToFailingTransitionSameSHA(t *testing.T) {
	headSHA := "sha-transition-green"
	var calls [][]string
	withScriptedCommands(t, []scriptedCall{
		// Tick 1: checks all green at headSHA.
		{out: cleanOpenPR(headSHA)},
		{out: `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`},
		{out: `[]`},
		{out: `[]`},
		// Tick 2: same head SHA, a check re-runs/reports late and fails.
		{out: cleanOpenPR(headSHA)},
		{out: `[{"bucket":"fail","name":"test","state":"FAILURE"}]`},
		{out: `[]`},
		{out: `[]`},
	}, &calls)
	originalTmuxHasSession := tmuxHasSession
	tmuxHasSession = func(string, string) (bool, error) { return true, nil }
	t.Cleanup(func() { tmuxHasSession = originalTmuxHasSession })

	s := State{PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60, LaunchSession: "work"}

	// Tick 1 reaches ciStatusGreen through a real tick() call.
	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick 1: %v", err)
	}
	if s.CIStatus != ciStatusGreen {
		t.Fatalf("tick 1: CIStatus = %q, want %q (test setup)", s.CIStatus, ciStatusGreen)
	}
	if n := countWorkflowLaunches(calls, "ci-repair"); n != 0 {
		t.Fatalf("tick 1: ci-repair launches = %d, want 0 (test setup): %#v", n, calls)
	}

	r, w, pipeErr := os.Pipe()
	if pipeErr != nil {
		t.Fatalf("os.Pipe: %v", pipeErr)
	}
	originalStdout := os.Stdout
	os.Stdout = w
	_, delay, err := tick(&s)
	_ = w.Close()
	os.Stdout = originalStdout
	out, readErr := io.ReadAll(r)
	if readErr != nil {
		t.Fatalf("read captured stdout: %v", readErr)
	}

	if err != nil {
		t.Fatalf("tick 2: %v", err)
	}
	if s.CIStatus != ciStatusFailing {
		t.Fatalf("tick 2: CIStatus = %q, want %q (test setup)", s.CIStatus, ciStatusFailing)
	}
	if n := countWorkflowLaunches(calls, "ci-repair"); n != 1 {
		t.Fatalf("tick 2: ci-repair launches = %d, want exactly 1: a failing CI result at an already-observed (previously green) head SHA must still dispatch a repair (#1169): %#v", n, calls)
	}
	if s.FixAttempts != 1 {
		t.Fatalf("tick 2: FixAttempts = %d, want 1", s.FixAttempts)
	}
	if !s.RepairPending {
		t.Fatal("tick 2: RepairPending = false, want true")
	}
	if delay != time.Duration(s.IntervalSeconds)*time.Second || s.CurrentDelaySeconds != s.IntervalSeconds {
		t.Fatalf("tick 2: delay = %v, CurrentDelaySeconds = %d, want IntervalSeconds (%ds): a dispatched repair must stay actionable, never back off", delay, s.CurrentDelaySeconds, s.IntervalSeconds)
	}
	stdout := string(out)
	if !strings.Contains(stdout, reasonAutomergeDisabled) {
		t.Fatalf("tick 2 stdout = %q, want it to contain the automerge decision line %q -- otherwise the absence check below could pass vacuously on an empty capture", stdout, reasonAutomergeDisabled)
	}
	if strings.Contains(stdout, "quiet — no new actionable work") {
		t.Fatalf("tick 2 stdout = %q, want no 'quiet' backoff line: dispatching ci-repair means this tick is actionable", stdout)
	}
}

// TestTickCIRepairNoDispatchStormOnRepeatedFailingSameSHA is the "no
// dispatch storm" AC, rewritten for #1457's liveness-based retry episode: a
// tick still failing at the head a repair was already dispatched for launches
// again only once that worker has ended. A tracked dispatch with a live
// `42-ci-repair` pane launches nothing; the same state with no live pane
// retries at the unchanged head; a legacy state (the SHA marker without the
// tracking marker, written before #1457) keeps the old same-head hold, because
// its worker cannot be probed. Every case stays actionable (no backoff).
func TestTickCIRepairNoDispatchStormOnRepeatedFailingSameSHA(t *testing.T) {
	headSHA := "sha-storm"
	for _, tc := range []struct {
		name         string
		tracked      bool
		inventory    string
		wantLaunches int
		wantAttempts int
	}{
		{"tracked and live: no second launch", true, liveCI(), 0, 1},
		{"tracked and ended: retried at the same head", true, deadCI(), 1, 2},
		{"legacy marker: same-head hold kept", false, noWorkerInventory, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls [][]string
			withScriptedCommands(t, []scriptedCall{
				{out: cleanOpenPR(headSHA)},
				{out: `[{"bucket":"fail","name":"test","state":"FAILURE"}]`},
				{out: `[]`},
				{out: `[]`},
			}, &calls)
			originalTmuxHasSession := tmuxHasSession
			tmuxHasSession = func(string, string) (bool, error) { return true, nil }
			t.Cleanup(func() { tmuxHasSession = originalTmuxHasSession })
			stubPanes(t, panesAlways(tc.inventory))

			s := State{
				PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 900,
				LastHeadSHA: headSHA, LastRepairedSHA: headSHA, CIRepairTracked: tc.tracked,
				FixAttempts: 1, RepairPending: true,
				LaunchSession: "work", LaunchDir: "/repo/root",
			}
			if _, _, err := tick(&s); err != nil {
				t.Fatalf("tick: %v", err)
			}
			if n := countWorkflowLaunches(calls, "ci-repair"); n != tc.wantLaunches {
				t.Fatalf("ci-repair launches = %d, want %d: %#v", n, tc.wantLaunches, calls)
			}
			if s.FixAttempts != tc.wantAttempts {
				t.Fatalf("FixAttempts = %d, want %d", s.FixAttempts, tc.wantAttempts)
			}
			if !s.RepairPending {
				t.Fatal("RepairPending = false, want true")
			}
			if s.CurrentDelaySeconds != s.IntervalSeconds {
				t.Fatalf("CurrentDelaySeconds = %d, want %d (IntervalSeconds): still actionable, no backoff", s.CurrentDelaySeconds, s.IntervalSeconds)
			}
		})
	}
}

// TestTickCIRepairReArmsOnNewFailingHeadSHA is the "new push re-arms" AC:
// after the head SHA changes and checks are still failing, a new ci-repair
// must dispatch and FixAttempts must increment -- fixCap still bounds
// repairs across distinct failing commits, unchanged from before #1169.
func TestTickCIRepairReArmsOnNewFailingHeadSHA(t *testing.T) {
	oldSHA, newSHA := "sha-old", "sha-new"
	var calls [][]string
	withScriptedCommands(t, []scriptedCall{
		{out: cleanOpenPR(newSHA)},
		{out: `[{"bucket":"fail","name":"test","state":"FAILURE"}]`},
		{out: `[]`},
		{out: `[]`},
	}, &calls)
	originalTmuxHasSession := tmuxHasSession
	tmuxHasSession = func(string, string) (bool, error) { return true, nil }
	t.Cleanup(func() { tmuxHasSession = originalTmuxHasSession })

	s := State{
		PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60,
		LastHeadSHA: oldSHA, LastRepairedSHA: oldSHA,
		FixAttempts: 1, RepairPending: true,
		LaunchSession: "work",
	}
	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if n := countWorkflowLaunches(calls, "ci-repair"); n != 1 {
		t.Fatalf("ci-repair launches = %d, want exactly 1: a new push at a distinct failing head SHA must re-arm dispatch: %#v", n, calls)
	}
	if s.FixAttempts != 2 {
		t.Fatalf("FixAttempts = %d, want 2: fixCap must still bound repairs across distinct failing commits", s.FixAttempts)
	}
	if s.LastHeadSHA != newSHA || s.LastRepairedSHA != newSHA {
		t.Fatalf("LastHeadSHA/LastRepairedSHA = %q/%q, want both %q", s.LastHeadSHA, s.LastRepairedSHA, newSHA)
	}
}

// TestTickCIRepairRetryBudgetSurvivesPendingTickBetweenFailingSHAs is a
// code-review follow-up to #1169: a pending tick landing between two
// distinct failing head SHAs (the repair agent pushed a fix, CI has not
// turned red -- or green -- yet) must not reset the retry budget. Before
// this fix, the reset branch fired unconditionally on any head-SHA
// change, including a still-pending one, silently zeroing FixAttempts and
// making fixCap unreachable on a persistently-red PR: a pending tick
// between two failing commits is the very same tick/CI race #1169 itself
// closed for the dispatch guard, not an edge case for the reset branch.
// This overrides the ticket's original Assumption that "the reset branch
// keeps advancing LastHeadSHA unchanged; only the dispatch guard's
// comparand changes" -- that assumption is incompatible with fixCap's own
// AC ("still bounds repairs across distinct failing commits"). The head
// gate itself was removed in #1456: the green reset is now head-independent
// and only runs on a conflict-free green tick, so a pending tick never resets.
func TestTickCIRepairRetryBudgetSurvivesPendingTickBetweenFailingSHAs(t *testing.T) {
	var calls [][]string
	withScriptedCommands(t, []scriptedCall{
		// Tick 1: sha-1 failing -- dispatch #1.
		{out: cleanOpenPR("sha-1")},
		{out: `[{"bucket":"fail","name":"test","state":"FAILURE"}]`},
		{out: `[]`},
		{out: `[]`},
		// Tick 2: sha-2, checks still pending -- the repair agent pushed,
		// CI has not turned red (or green) yet.
		{out: cleanOpenPR("sha-2")},
		{out: `[{"bucket":"pending","name":"test","state":"PENDING"}]`},
		{out: `[]`},
		{out: `[]`},
		// Tick 3: sha-2, checks now failing -- dispatch #2 (a distinct SHA
		// from sha-1's LastRepairedSHA).
		{out: cleanOpenPR("sha-2")},
		{out: `[{"bucket":"fail","name":"test","state":"FAILURE"}]`},
		{out: `[]`},
		{out: `[]`},
	}, &calls)
	originalTmuxHasSession := tmuxHasSession
	tmuxHasSession = func(string, string) (bool, error) { return true, nil }
	t.Cleanup(func() { tmuxHasSession = originalTmuxHasSession })

	s := State{PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60, LaunchSession: "work"}

	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick 1: %v", err)
	}
	if s.FixAttempts != 1 {
		t.Fatalf("tick 1: FixAttempts = %d, want 1 (test setup)", s.FixAttempts)
	}

	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick 2: %v", err)
	}
	if s.CIStatus != ciStatusPending {
		t.Fatalf("tick 2: CIStatus = %q, want %q (test setup)", s.CIStatus, ciStatusPending)
	}

	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick 3: %v", err)
	}
	if n := countWorkflowLaunches(calls, "ci-repair"); n != 2 {
		t.Fatalf("ci-repair launches = %d, want exactly 2: a pending tick between two failing SHAs must not reset the retry budget: %#v", n, calls)
	}
	if s.FixAttempts != 2 {
		t.Fatalf("FixAttempts = %d, want 2: a still-pending tick at a new head SHA must not reset the retry budget -- only a GREEN observation proves the repair succeeded", s.FixAttempts)
	}
}

// TestTickCIRepairRetryBudgetSurvivesUnknownCIAtNewHeadSHA pins the other
// deliberately-conservative half of the green-only reset: a new head SHA
// observed with zero checks (ciStatusUnknown, #924) must not reset the retry
// budget either -- only a genuine GREEN observation proves the repair
// succeeded, not merely "CI hasn't reported red yet". LastHeadSHA must ALSO
// stay unchanged (a second code-review follow-up to #1169): only the green
// reset advances it, so a non-green tick leaves it alone and a LATER tick
// observing sha-new has actually gone green still resets the budget (see
// TestTickCIRepairGreenAfterUnknownAtNewSHAStillResetsBudget, which pins
// that exact chained scenario end to end).
func TestTickCIRepairRetryBudgetSurvivesUnknownCIAtNewHeadSHA(t *testing.T) {
	oldSHA, newSHA := "sha-old", "sha-new"
	var calls [][]string
	withCommands(t, []string{cleanOpenPR(newSHA), `[]`, `[]`, `[]`}, &calls)
	s := State{
		PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60,
		LastHeadSHA: oldSHA, LastRepairedSHA: oldSHA,
		FixAttempts: 1, RepairPending: true,
	}
	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if s.CIStatus != ciStatusUnknown {
		t.Fatalf("CIStatus = %q, want %q (test setup)", s.CIStatus, ciStatusUnknown)
	}
	if s.FixAttempts != 1 {
		t.Fatalf("FixAttempts = %d, want unchanged 1: a zero-checks (ciStatusUnknown) observation at a new head SHA must not reset the retry budget", s.FixAttempts)
	}
	if !s.RepairPending {
		t.Fatal("RepairPending = false, want unchanged true")
	}
	if s.LastHeadSHA != oldSHA {
		t.Fatalf("LastHeadSHA = %q, want unchanged %q: the reset branch must not advance LastHeadSHA on a non-green tick, or a LATER green observation at %s could never re-enter the branch", s.LastHeadSHA, oldSHA, newSHA)
	}
}

// TestTickCIRepairSuccessfulRepairResetsFixAttemptsAndRepairPending is the
// "successful repair resets" AC: a tick observing a new head SHA with CI
// actually GREEN must still reset FixAttempts to 0 and RepairPending to
// false -- no regression in the automerge reasonRepairPending release
// path. The reset is now explicitly gated on ciStatusGreen (a code-review
// follow-up to #1169: a pending or unknown observation at a new head SHA
// must NOT reset the budget, see
// TestTickCIRepairRetryBudgetSurvivesPendingTickBetweenFailingSHAs/
// TestTickCIRepairRetryBudgetSurvivesUnknownCIAtNewHeadSHA above).
// LastRepairedSHA is untouched by this branch, so it still names the
// superseded SHA and is simply never matched again.
func TestTickCIRepairSuccessfulRepairResetsFixAttemptsAndRepairPending(t *testing.T) {
	oldSHA, newSHA := "sha-old", "sha-fixed"
	var calls [][]string
	withCommands(t, []string{cleanOpenPR(newSHA), `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`, `[]`, `[]`}, &calls)
	s := State{
		PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60,
		LastHeadSHA: oldSHA, LastRepairedSHA: oldSHA,
		FixAttempts: 1, RepairPending: true,
	}
	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if s.FixAttempts != 0 {
		t.Fatalf("FixAttempts = %d, want reset to 0", s.FixAttempts)
	}
	if s.RepairPending {
		t.Fatal("RepairPending = true, want reset to false: the automerge reasonRepairPending release path depends on this")
	}
	if s.LastHeadSHA != newSHA {
		t.Fatalf("LastHeadSHA = %q, want %q", s.LastHeadSHA, newSHA)
	}
	if s.LastRepairedSHA != oldSHA {
		t.Fatalf("LastRepairedSHA = %q, want unchanged %q", s.LastRepairedSHA, oldSHA)
	}
}

// TestTickCIRepairGreenAfterPendingAtNewSHAStillResetsBudget is a second
// code-review follow-up to #1169: a GREEN observation must still be able to
// reset the retry budget even when an earlier tick already saw that same
// new head SHA as pending. Before this fix, the reset branch's
// `s.LastHeadSHA = pr.HeadRefOID` line ran unconditionally, outside the
// `if s.CIStatus == ciStatusGreen` guard -- so the PENDING tick at sha-2
// already advanced LastHeadSHA to sha-2, permanently spending the branch's
// only trigger for that SHA (`pr.HeadRefOID != s.LastHeadSHA`; that head
// gate was removed in #1456, the green reset no longer compares heads). The later
// GREEN tick at that same sha-2 could then never re-enter the branch, and
// RepairPending stayed stuck true forever -- blocking automerge.go:543's
// `!RepairPending` gate on any PR that took more than one poll to settle
// green after a repair, which is the ordinary case (CI virtually always
// reports pending at least once before passing). All three ticks are real
// tick() calls -- driving this precondition through fixture pre-seeding
// (as TestTickCIRepairSuccessfulRepairResetsFixAttemptsAndRepairPending
// above does, for an unrelated, narrower single-tick scenario) would land
// directly on the branch's first observation of the new SHA and never
// exercise the intervening non-green tick that actually breaks this.
func TestTickCIRepairGreenAfterPendingAtNewSHAStillResetsBudget(t *testing.T) {
	var calls [][]string
	withScriptedCommands(t, []scriptedCall{
		// Tick 1: sha-1 failing -- dispatch.
		{out: cleanOpenPR("sha-1")},
		{out: `[{"bucket":"fail","name":"test","state":"FAILURE"}]`},
		{out: `[]`},
		{out: `[]`},
		// Tick 2: sha-2, checks still pending -- the repair agent pushed,
		// CI has not settled yet.
		{out: cleanOpenPR("sha-2")},
		{out: `[{"bucket":"pending","name":"test","state":"PENDING"}]`},
		{out: `[]`},
		{out: `[]`},
		// Tick 3: sha-2, checks now green -- the repair actually succeeded.
		{out: cleanOpenPR("sha-2")},
		{out: `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`},
		{out: `[]`},
		{out: `[]`},
	}, &calls)
	originalTmuxHasSession := tmuxHasSession
	tmuxHasSession = func(string, string) (bool, error) { return true, nil }
	t.Cleanup(func() { tmuxHasSession = originalTmuxHasSession })

	s := State{PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60, LaunchSession: "work"}

	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick 1: %v", err)
	}
	if s.FixAttempts != 1 || !s.RepairPending {
		t.Fatalf("tick 1: FixAttempts=%d RepairPending=%v, want 1/true (test setup)", s.FixAttempts, s.RepairPending)
	}

	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick 2: %v", err)
	}
	if s.CIStatus != ciStatusPending {
		t.Fatalf("tick 2: CIStatus = %q, want %q (test setup)", s.CIStatus, ciStatusPending)
	}

	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick 3: %v", err)
	}
	if s.CIStatus != ciStatusGreen {
		t.Fatalf("tick 3: CIStatus = %q, want %q (test setup)", s.CIStatus, ciStatusGreen)
	}
	if s.FixAttempts != 0 {
		t.Fatalf("tick 3: FixAttempts = %d, want 0: a green observation at a head SHA an earlier tick already saw pending must still reset the retry budget", s.FixAttempts)
	}
	if s.RepairPending {
		t.Fatal("tick 3: RepairPending = true, want false: automerge.go:543's !RepairPending gate must release once a repair actually settles green")
	}
}

// TestTickCIRepairGreenAfterUnknownAtNewSHAStillResetsBudget is the
// ciStatusUnknown (#924, zero checks/unreadable) analogue of
// TestTickCIRepairGreenAfterPendingAtNewSHAStillResetsBudget above: unknown
// is gated identically to pending in the reset branch, so it must not
// spend the branch's trigger for that SHA either.
func TestTickCIRepairGreenAfterUnknownAtNewSHAStillResetsBudget(t *testing.T) {
	var calls [][]string
	withScriptedCommands(t, []scriptedCall{
		// Tick 1: sha-1 failing -- dispatch.
		{out: cleanOpenPR("sha-1")},
		{out: `[{"bucket":"fail","name":"test","state":"FAILURE"}]`},
		{out: `[]`},
		{out: `[]`},
		// Tick 2: sha-2, zero checks reported -- ciStatusUnknown (#924).
		{out: cleanOpenPR("sha-2")},
		{out: `[]`},
		{out: `[]`},
		{out: `[]`},
		// Tick 3: sha-2, checks now green.
		{out: cleanOpenPR("sha-2")},
		{out: `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`},
		{out: `[]`},
		{out: `[]`},
	}, &calls)
	originalTmuxHasSession := tmuxHasSession
	tmuxHasSession = func(string, string) (bool, error) { return true, nil }
	t.Cleanup(func() { tmuxHasSession = originalTmuxHasSession })

	s := State{PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60, LaunchSession: "work"}

	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick 1: %v", err)
	}
	if s.FixAttempts != 1 || !s.RepairPending {
		t.Fatalf("tick 1: FixAttempts=%d RepairPending=%v, want 1/true (test setup)", s.FixAttempts, s.RepairPending)
	}

	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick 2: %v", err)
	}
	if s.CIStatus != ciStatusUnknown {
		t.Fatalf("tick 2: CIStatus = %q, want %q (test setup)", s.CIStatus, ciStatusUnknown)
	}

	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick 3: %v", err)
	}
	if s.CIStatus != ciStatusGreen {
		t.Fatalf("tick 3: CIStatus = %q, want %q (test setup)", s.CIStatus, ciStatusGreen)
	}
	if s.FixAttempts != 0 {
		t.Fatalf("tick 3: FixAttempts = %d, want 0: a green observation at a head SHA an earlier tick already saw ciStatusUnknown must still reset the retry budget", s.FixAttempts)
	}
	if s.RepairPending {
		t.Fatal("tick 3: RepairPending = true, want false")
	}
}

// TestTickCIRepairRetryCapReachedOnlyAfterDistinctFailingHeadSHAs is the
// "retry cap still per-distinct-SHA" AC: fixCap escalation must count
// distinct failing head commits, never repeated ticks at one SHA (Decision:
// "cap semantics stay per-commit, not per-tick"). Drives fixCap distinct
// failing SHAs to reach the cap; each round interleaves TWO kinds of tick
// that must not advance FixAttempts: a repeated tick at the same SHA while
// that round's worker is still live (storm check; since #1457 an ended worker
// is retried at the same SHA) AND a PENDING tick at the next round's SHA (the
// coordinator's code-review follow-up: the repair agent pushed, CI has not
// reported red -- or green -- yet, the common case, not an edge case).
// A final distinct failing SHA then trips the retry-cap escalation (launch
// babysit-attention once, record the CI pause, set Status to "needs-input"
// and keep going: the tick returns no error, #1456).
func TestTickCIRepairRetryCapReachedOnlyAfterDistinctFailingHeadSHAs(t *testing.T) {
	shas := []string{"sha-1", "sha-2", "sha-3", "sha-4"}
	if len(shas) != fixCap+1 {
		t.Fatalf("test setup: need exactly fixCap+1 (%d) distinct SHAs, got %d", fixCap+1, len(shas))
	}
	failJSON := `[{"bucket":"fail","name":"test","state":"FAILURE"}]`
	pendingJSON := `[{"bucket":"pending","name":"test","state":"PENDING"}]`
	var script []scriptedCall
	for i, sha := range shas[:fixCap] {
		// Dispatch tick: a distinct failing SHA.
		script = append(script, scriptedCall{out: cleanOpenPR(sha)}, scriptedCall{out: failJSON}, scriptedCall{out: `[]`}, scriptedCall{out: `[]`})
		// Repeated tick at the same SHA, still failing (storm check).
		script = append(script, scriptedCall{out: cleanOpenPR(sha)}, scriptedCall{out: failJSON}, scriptedCall{out: `[]`}, scriptedCall{out: `[]`})
		// A pending tick at the NEXT round's SHA.
		nextSHA := shas[i+1]
		script = append(script, scriptedCall{out: cleanOpenPR(nextSHA)}, scriptedCall{out: pendingJSON}, scriptedCall{out: `[]`}, scriptedCall{out: `[]`})
	}
	// The cap-reached tick: the final SHA now failing. It no longer returns
	// early, so the comments/reviews fetches follow the checks fetch.
	finalSHA := shas[fixCap]
	script = append(script, scriptedCall{out: cleanOpenPR(finalSHA)}, scriptedCall{out: failJSON}, scriptedCall{out: `[]`}, scriptedCall{out: `[]`})

	var calls [][]string
	withScriptedCommands(t, script, &calls)
	originalTmuxHasSession := tmuxHasSession
	tmuxHasSession = func(string, string) (bool, error) { return true, nil }
	t.Cleanup(func() { tmuxHasSession = originalTmuxHasSession })
	// #1457: the repeated tick at each SHA sees that round's worker still live
	// (the even inventory reads; pending ticks read none), so it is the live
	// worker, not the SHA, that keeps it from launching again.
	stubPanes(t, func(read int) (string, error) {
		return paneRowOf("42-ci-repair", read%2 == 1, ""), nil
	})

	s := State{PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60, LaunchSession: "work"}
	for i, sha := range shas[:fixCap] {
		if _, _, err := tick(&s); err != nil {
			t.Fatalf("dispatch tick %d (%s): %v", i+1, sha, err)
		}
		if s.FixAttempts != i+1 {
			t.Fatalf("after dispatch tick %d (%s): FixAttempts = %d, want %d", i+1, sha, s.FixAttempts, i+1)
		}

		if _, _, err := tick(&s); err != nil {
			t.Fatalf("repeated tick at %s: %v", sha, err)
		}
		if s.FixAttempts != i+1 {
			t.Fatalf("after repeated tick at %s: FixAttempts = %d, want unchanged %d: the cap must count distinct failing SHAs, never repeated ticks", sha, s.FixAttempts, i+1)
		}

		nextSHA := shas[i+1]
		if _, _, err := tick(&s); err != nil {
			t.Fatalf("pending tick at %s: %v", nextSHA, err)
		}
		if s.CIStatus != ciStatusPending {
			t.Fatalf("pending tick at %s: CIStatus = %q, want %q (test setup)", nextSHA, s.CIStatus, ciStatusPending)
		}
		if s.FixAttempts != i+1 {
			t.Fatalf("after pending tick at %s: FixAttempts = %d, want unchanged %d: a pending tick at a new head SHA must not reset the retry budget", nextSHA, s.FixAttempts, i+1)
		}
	}
	if s.FixAttempts != fixCap {
		t.Fatalf("FixAttempts = %d, want %d at the cap", s.FixAttempts, fixCap)
	}

	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick at the fixCap+1-th distinct SHA (%s): err = %v, want nil: the cap pauses CI repair without stopping the tick", finalSHA, err)
	}
	if s.Status != "needs-input" {
		t.Fatalf("Status = %q, want %q", s.Status, "needs-input")
	}
	if !s.CIRepairPaused || !s.CICapNotified || s.FixAttempts != fixCap {
		t.Fatalf("CIRepairPaused=%v CICapNotified=%v FixAttempts=%d, want true/true/%d", s.CIRepairPaused, s.CICapNotified, s.FixAttempts, fixCap)
	}
	if n := countWorkflowLaunches(calls, "ci-repair"); n != fixCap {
		t.Fatalf("ci-repair launches = %d, want exactly %d (one per distinct failing SHA): %#v", n, fixCap, calls)
	}
	if n := countWorkflowLaunches(calls, "babysit-attention"); n != 1 {
		t.Fatalf("babysit-attention launches = %d, want exactly 1: %#v", n, calls)
	}
}

// TestTickFailingCIActionableOnlyWhileRepairPending exercises the
// RepairPending scoping in both directions, on a tick where the head SHA is
// unchanged (LastHeadSHA AND LastRepairedSHA both pinned to the fixture
// PR's headRefOid, per watch/docs/test-strategy.md's rule against pinning
// only one dependent identity field (#824)) so the dispatch guard does not
// fire, and the green reset cannot fire on a failing CIStatus, leaving only
// the actionable-seeding logic under test: a failing CIStatus is actionable
// while RepairPending is true (the supervisor keeps polling at
// IntervalSeconds, since a repair agent is expected to push), and still
// backs off when RepairPending is false.
func TestTickFailingCIActionableOnlyWhileRepairPending(t *testing.T) {
	prWithIssue := `{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":"abc","url":"https://example/pr/42","closingIssuesReferences":[{"number":782}]}`
	failJSON := `[{"bucket":"fail","name":"test","state":"FAILURE"}]`
	for _, tc := range []struct {
		name          string
		repairPending bool
		wantDelay     int64
	}{
		{"RepairPending true stays at interval (actionable)", true, 60},
		{"RepairPending false still backs off (not actionable)", false, 1800},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls [][]string
			withScriptedCommands(t, []scriptedCall{
				{out: prWithIssue},
				{out: failJSON},
				{out: `[]`},
				{out: `[]`},
			}, &calls)
			s := State{
				PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 900,
				LastHeadSHA:     "abc",
				LastRepairedSHA: "abc",
				RepairPending:   tc.repairPending,
			}
			if _, _, err := tick(&s); err != nil {
				t.Fatalf("tick: %v", err)
			}
			if s.CurrentDelaySeconds != tc.wantDelay {
				t.Fatalf("CurrentDelaySeconds = %d, want %d", s.CurrentDelaySeconds, tc.wantDelay)
			}
		})
	}
}

// #1456: the green reset no longer depends on the head moving. A rerun of the
// failed checks that goes green at the very commit a ci-repair worker was
// dispatched for clears RepairPending and the budget, whether or not the
// supervisor was ever CI-paused.
func TestTickGreenAtTheSameHeadClearsRepairPendingAndBudget(t *testing.T) {
	var calls [][]string
	withCommands(t, []string{openPR(), `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`, `[]`, `[]`}, &calls)
	s := State{
		PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60,
		FixAttempts: 1, RepairPending: true, LastHeadSHA: "abc", LastRepairedSHA: "abc", Status: "needs-input",
	}
	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if s.FixAttempts != 0 || s.RepairPending || s.Status != "running" || s.LastHeadSHA != "abc" {
		t.Fatalf("after a same-head green: FixAttempts=%d RepairPending=%v Status=%q LastHeadSHA=%q, want 0/false/running/abc", s.FixAttempts, s.RepairPending, s.Status, s.LastHeadSHA)
	}
}

// #1456: a tick in a conflict hold that shows green checks never resets the CI
// budget -- conflict repair keeps priority until the first non-held green tick.
func TestTickConflictHeldGreenTickDoesNotResetTheCIBudget(t *testing.T) {
	var calls [][]string
	withCommands(t, []string{conflictingOpenPR("abc"), `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`, `[]`, `[]`}, &calls)
	s := State{
		PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60, LaunchSession: "work",
		FixAttempts: 2, RepairPending: true, LastHeadSHA: "old", LastRepairedSHA: "old",
		CIRepairPaused: true, CICapNotified: true, Status: "needs-input",
	}
	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if s.FixAttempts != 2 || !s.RepairPending || !s.CIRepairPaused || !s.CICapNotified {
		t.Fatalf("after a conflict-held green tick: FixAttempts=%d RepairPending=%v CIRepairPaused=%v CICapNotified=%v, want 2/true/true/true",
			s.FixAttempts, s.RepairPending, s.CIRepairPaused, s.CICapNotified)
	}
	if n := countWorkflowLaunches(calls, "merge-repair"); n != 1 {
		t.Fatalf("merge-repair launches = %d, want 1: conflict repair keeps priority: %#v", n, calls)
	}
}

// With every non-conflict-held green tick now clearing RepairPending, the
// automerge "CI repair pending" hold is only reachable while the reset is
// suppressed by a conflict hold: the conflict episode is held open (a recorded
// ConflictRepairSHA, mergeability still UNKNOWN) while the checks are green.
func TestTickAutomergeHeldOnCIRepairPendingWhileTheGreenResetIsSuppressed(t *testing.T) {
	withFleetAutomergeEnabled(t, true)
	pr := `{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":"abc","baseRefName":"main","mergeable":"UNKNOWN","mergeStateStatus":"UNKNOWN","isDraft":false,"isCrossRepository":false,"changedFiles":1,"additions":5,"deletions":2,"files":[{"path":"watch/internal/babysit/x.go"}],"url":"https://github.com/o/r/pull/42","closingIssuesReferences":[{"number":9,"url":"https://github.com/o/r/issues/9"}]}`
	var calls [][]string
	withScriptedCommands(t, []scriptedCall{
		{out: pr},
		{out: `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`},
		{out: `[]`},
		{out: `[]`},
		{out: sizedLabelsOK},
	}, &calls)
	s := State{
		PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60, LaunchSession: "work",
		RepairPending: true, LastHeadSHA: "abc", ConflictRepairSHA: "abc",
	}
	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if s.AutomergeReason != reasonRepairPending {
		t.Fatalf("AutomergeReason = %q, want %q", s.AutomergeReason, reasonRepairPending)
	}
	for _, c := range calls {
		if len(c) > 2 && c[1] == "pr" && c[2] == "merge" {
			t.Fatalf("gh pr merge must not be issued while held: %#v", calls)
		}
	}
}

// TestRunWritesStateBeforeFirstTick covers the arm-to-first-poll window
// (#787): `cenci babysit` writes its state file before the supervisor loop
// starts polling, so a lazyboards cleanup firing between "supervisor armed"
// and "first tick completed" can already see that a supervisor owns the PR.
//
// #924 AC 13 extends this to the eager save's own CIStatus/clock/
// ClosingIssues handling: a state with no prior verdict fills ciStatusUnknown
// and starts the settle clock (this is the no-parent, `--once`/detached-child
// arm path -- there is no parent-resolved verdict to inherit yet), but an
// already-recorded verdict (a re-arm over an existing state file) must never
// be downgraded, and an existing ClosingIssues join key must survive
// untouched either way (Q&A 5).
func TestRunWritesStateBeforeFirstTick(t *testing.T) {
	for _, tc := range []struct {
		name             string
		seed             *State
		wantCIStatus     string
		wantClockSet     bool
		wantClosingIssue int
	}{
		{
			name:         "no prior state fills unknown and starts the clock",
			wantCIStatus: ciStatusUnknown,
			wantClockSet: true,
		},
		{
			name:         "existing green verdict is never downgraded",
			seed:         &State{PR: "42", Repo: "o/r", Agent: "claude", CIStatus: "green"},
			wantCIStatus: "green",
			wantClockSet: false,
		},
		{
			name:             "existing ClosingIssues and unknown verdict survive the eager save",
			seed:             &State{PR: "42", Repo: "o/r", Agent: "claude", CIStatus: ciStatusUnknown, ClosingIssues: []int{782}, ChecksAbsentSince: time.Now().UTC().Add(-time.Minute)},
			wantCIStatus:     ciStatusUnknown,
			wantClockSet:     true,
			wantClosingIssue: 782,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.seed != nil {
				if err := save(statePath(dir, "o/r", "42"), *tc.seed); err != nil {
					t.Fatal(err)
				}
			}
			var atFirstTick *State
			originalCommand := command
			command = func(name string, args ...string) ([]byte, error) {
				if name == "git" {
					return []byte("/repo/root\n"), nil
				}
				return []byte(""), nil
			}
			originalExecGh := execGh
			execGh = func(args ...string) (string, string, error) {
				switch {
				case len(args) > 0 && args[0] == "repo":
					return "o/r\n", "", nil
				case len(args) > 1 && args[0] == "pr" && args[1] == "view":
					s := load(statePath(dir, "o/r", "42"))
					atFirstTick = &s
					return "", "", errors.New("exit status 1")
				}
				return "", "", nil
			}
			t.Cleanup(func() {
				command = originalCommand
				execGh = originalExecGh
			})

			if err := Run(Options{PR: "42", Agent: "claude", StateDir: dir, Interval: time.Minute, Once: true}); err == nil {
				t.Fatal("Run: want the stubbed gh failure to surface")
			}
			if atFirstTick == nil {
				t.Fatal("the first tick never ran")
			}
			if atFirstTick.PR != "42" {
				t.Errorf("state at first tick has PR %q, want the state file already written with PR 42", atFirstTick.PR)
			}
			if atFirstTick.RepoRoot != "/repo/root" {
				t.Errorf("state at first tick has RepoRoot %q, want /repo/root", atFirstTick.RepoRoot)
			}
			if atFirstTick.PID != os.Getpid() {
				t.Errorf("state at first tick has PID %d, want the supervisor's own pid %d", atFirstTick.PID, os.Getpid())
			}
			if atFirstTick.CIStatus != tc.wantCIStatus {
				t.Errorf("state at first tick has CIStatus %q, want %q", atFirstTick.CIStatus, tc.wantCIStatus)
			}
			if tc.wantClockSet && atFirstTick.ChecksAbsentSince.IsZero() {
				t.Error("state at first tick has a zero ChecksAbsentSince, want the eager save to start/keep the settle clock")
			}
			if !tc.wantClockSet && !atFirstTick.ChecksAbsentSince.IsZero() {
				t.Error("state at first tick has a non-zero ChecksAbsentSince, want no clock started when downgrading is refused")
			}
			if tc.wantClosingIssue != 0 {
				if !reflect.DeepEqual(atFirstTick.ClosingIssues, []int{tc.wantClosingIssue}) {
					t.Errorf("state at first tick has ClosingIssues = %v, want [%d] preserved from the seeded state", atFirstTick.ClosingIssues, tc.wantClosingIssue)
				}
			}
		})
	}
}

// -- detaching parent's pre-Start write (#924) -------------------------------
//
// `cenci babysit` returns as soon as it has detached its child, so the
// child's own eager save gives Phase 9 no happens-before edge (D3). The
// detaching parent must resolve the PR's closing issues with one gh pr view
// and persist the guard-visible state -- ClosingIssues, a blocking
// ciStatusUnknown verdict, and its settle clock -- *before* cmd.Start()
// runs. Every test here drives Run's real forking-parent branch (isolated
// per Q&A 20 from the ambient CENCI_SANDBOX/CENCI_BABYSIT_SUPERVISOR env in
// this dev container, mirroring launch_test.go:288-294) and asserts from
// inside the startSupervisor seam callback -- the one point guaranteed to
// run only after the parent's own save.

// TestRunParentArmWritesJoinKeyBeforeStart pins the ordering contract itself:
// by the time startSupervisor is invoked, the state file on disk already
// carries the join key and a blocking verdict.
func TestRunParentArmWritesJoinKeyBeforeStart(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CENCI_SANDBOX", "")
	t.Setenv("CENCI_BABYSIT_SUPERVISOR", "")

	prWithIssue := `{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":"abc","url":"https://example/pr/42","closingIssuesReferences":[{"number":782}]}`
	originalCommand := command
	command = func(name string, args ...string) ([]byte, error) {
		if name == "git" {
			return []byte("/repo/root\n"), nil
		}
		return []byte(""), nil
	}
	originalExecGh := execGh
	execGh = func(args ...string) (string, string, error) {
		switch {
		case len(args) > 0 && args[0] == "repo":
			return "o/r\n", "", nil
		case len(args) > 1 && args[0] == "pr" && args[1] == "view":
			return prWithIssue, "", nil
		}
		return "", "", nil
	}
	originalCurrentTmuxSession := currentTmuxSession
	currentTmuxSession = func() (string, error) { return "host-session", nil }
	var atStart *State
	originalStartSupervisor := startSupervisor
	startSupervisor = func(cmd *exec.Cmd) error {
		s := load(statePath(dir, "o/r", "42"))
		atStart = &s
		return nil
	}
	t.Cleanup(func() {
		command = originalCommand
		execGh = originalExecGh
		currentTmuxSession = originalCurrentTmuxSession
		startSupervisor = originalStartSupervisor
	})

	if err := Run(Options{PR: "42", Agent: "claude", StateDir: dir, Interval: time.Minute}); err != nil {
		t.Fatalf("Run (arm): %v", err)
	}
	if atStart == nil {
		t.Fatal("startSupervisor was never invoked")
	}
	if !reflect.DeepEqual(atStart.ClosingIssues, []int{782}) {
		t.Errorf("state before Start has ClosingIssues = %v, want [782]", atStart.ClosingIssues)
	}
	if atStart.CIStatus != ciStatusUnknown {
		t.Errorf("state before Start has CIStatus = %q, want ciStatusUnknown %q", atStart.CIStatus, ciStatusUnknown)
	}
	if atStart.ChecksAbsentSince.IsZero() {
		t.Error("state before Start has a zero ChecksAbsentSince, want the parent to start the settle clock")
	}
	if atStart.Status != "arming" {
		t.Errorf("state before Start has Status = %q, want %q", atStart.Status, "arming")
	}
	if atStart.PID != 0 {
		t.Errorf("state before Start has PID = %d, want 0 (only the child fills its own pid)", atStart.PID)
	}
}

// TestRunParentArmGhPrViewFailureIsNonFatal pins AC 9: a failed parent-side
// gh pr view must not fail the arm itself -- Run still succeeds and still
// reaches startSupervisor. It also pins finding 4 from the Phase 6+7 review
// of #924: the failure must not be silent -- mirroring resolveLaunchTarget's
// own best-effort stderr convention, one line must be written to stderr so an
// operator has some signal during the window where ClosingIssues/CIStatus
// stay unpublished until the detached child's own first tick succeeds.
func TestRunParentArmGhPrViewFailureIsNonFatal(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CENCI_SANDBOX", "")
	t.Setenv("CENCI_BABYSIT_SUPERVISOR", "")

	originalCommand := command
	command = func(name string, args ...string) ([]byte, error) {
		if name == "git" {
			return []byte("/repo/root\n"), nil
		}
		return []byte(""), nil
	}
	originalExecGh := execGh
	execGh = func(args ...string) (string, string, error) {
		if len(args) > 0 && args[0] == "repo" {
			return "o/r\n", "", nil
		}
		return "", "", errors.New("exit status 1")
	}
	originalCurrentTmuxSession := currentTmuxSession
	currentTmuxSession = func() (string, error) { return "host-session", nil }
	startCalled := false
	originalStartSupervisor := startSupervisor
	startSupervisor = func(cmd *exec.Cmd) error {
		startCalled = true
		return nil
	}
	t.Cleanup(func() {
		command = originalCommand
		execGh = originalExecGh
		currentTmuxSession = originalCurrentTmuxSession
		startSupervisor = originalStartSupervisor
	})

	r, w, pipeErr := os.Pipe()
	if pipeErr != nil {
		t.Fatalf("os.Pipe: %v", pipeErr)
	}
	originalStderr := os.Stderr
	os.Stderr = w
	runErr := Run(Options{PR: "42", Agent: "claude", StateDir: dir, Interval: time.Minute})
	_ = w.Close()
	os.Stderr = originalStderr
	out, readErr := io.ReadAll(r)
	if readErr != nil {
		t.Fatalf("read captured stderr: %v", readErr)
	}

	if runErr != nil {
		t.Fatalf("Run (arm): %v, want a failed parent-side gh pr view to be non-fatal", runErr)
	}
	if !startCalled {
		t.Fatal("startSupervisor was never invoked; a failed gh pr view must not abort the arm")
	}
	if !strings.Contains(string(out), "could not resolve closing issues") {
		t.Errorf("captured stderr = %q, want a message reporting the failed parent-side gh pr view", string(out))
	}
}

// TestRunParentArmRemovesFreshStateFileOnStartFailure pins the cleanup half
// of the parent's pre-Start write: when the parent creates a brand-new state
// file (no prior supervisor for this PR) and cmd.Start() then fails, the
// parent-created file must be removed -- a failed arm must not leave behind
// a phantom "supervisor owns this ticket" record the close guard would
// wrongly honor.
func TestRunParentArmRemovesFreshStateFileOnStartFailure(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CENCI_SANDBOX", "")
	t.Setenv("CENCI_BABYSIT_SUPERVISOR", "")

	prWithIssue := `{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":"abc","url":"https://example/pr/42","closingIssuesReferences":[{"number":782}]}`
	originalCommand := command
	command = func(name string, args ...string) ([]byte, error) {
		if name == "git" {
			return []byte("/repo/root\n"), nil
		}
		return []byte(""), nil
	}
	originalExecGh := execGh
	execGh = func(args ...string) (string, string, error) {
		switch {
		case len(args) > 0 && args[0] == "repo":
			return "o/r\n", "", nil
		case len(args) > 1 && args[0] == "pr" && args[1] == "view":
			return prWithIssue, "", nil
		}
		return "", "", nil
	}
	originalCurrentTmuxSession := currentTmuxSession
	currentTmuxSession = func() (string, error) { return "host-session", nil }
	originalStartSupervisor := startSupervisor
	startSupervisor = func(cmd *exec.Cmd) error {
		return errors.New("fork/exec failed")
	}
	t.Cleanup(func() {
		command = originalCommand
		execGh = originalExecGh
		currentTmuxSession = originalCurrentTmuxSession
		startSupervisor = originalStartSupervisor
	})

	if err := Run(Options{PR: "42", Agent: "claude", StateDir: dir, Interval: time.Minute}); err == nil {
		t.Fatal("Run (arm): err = nil, want the stubbed Start failure to surface")
	}
	if _, err := os.Stat(statePath(dir, "o/r", "42")); !os.IsNotExist(err) {
		t.Fatalf("state file still exists after a failed Start on a fresh arm: %v", err)
	}
}

// TestRunParentArmPreservesExistingStateFileOnStartFailure is the sibling of
// the above: a re-arm over an *existing* supervisor state file must not wipe
// it out on a failed Start -- only a state file the parent itself created
// fresh is removed, and the pre-existing verdict is never downgraded.
func TestRunParentArmPreservesExistingStateFileOnStartFailure(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CENCI_SANDBOX", "")
	t.Setenv("CENCI_BABYSIT_SUPERVISOR", "")

	path := statePath(dir, "o/r", "42")
	if err := save(path, State{PR: "42", Repo: "o/r", Agent: "claude", CIStatus: "green"}); err != nil {
		t.Fatal(err)
	}

	prWithIssue := `{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":"abc","url":"https://example/pr/42","closingIssuesReferences":[{"number":782}]}`
	originalCommand := command
	command = func(name string, args ...string) ([]byte, error) {
		if name == "git" {
			return []byte("/repo/root\n"), nil
		}
		return []byte(""), nil
	}
	originalExecGh := execGh
	execGh = func(args ...string) (string, string, error) {
		switch {
		case len(args) > 0 && args[0] == "repo":
			return "o/r\n", "", nil
		case len(args) > 1 && args[0] == "pr" && args[1] == "view":
			return prWithIssue, "", nil
		}
		return "", "", nil
	}
	originalCurrentTmuxSession := currentTmuxSession
	currentTmuxSession = func() (string, error) { return "host-session", nil }
	originalStartSupervisor := startSupervisor
	startSupervisor = func(cmd *exec.Cmd) error {
		return errors.New("fork/exec failed")
	}
	t.Cleanup(func() {
		command = originalCommand
		execGh = originalExecGh
		currentTmuxSession = originalCurrentTmuxSession
		startSupervisor = originalStartSupervisor
	})

	if err := Run(Options{PR: "42", Agent: "claude", StateDir: dir, Interval: time.Minute}); err == nil {
		t.Fatal("Run (arm): err = nil, want the stubbed Start failure to surface")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("pre-existing state file was removed after a failed re-arm Start: %v", err)
	}
	s := load(path)
	if s.CIStatus != "green" {
		t.Errorf("CIStatus = %q after a failed re-arm, want the pre-existing green verdict preserved, not downgraded to unknown", s.CIStatus)
	}
}

// TestRunParentArmRefusesWhenSupervisorLockIsHeld pins the `.lock` half of the
// host re-arm edge case (#1135): a re-arm of a (repo, PR) that already has a
// live supervisor is refused by Run itself with `supervisor already running
// for PR #<n>`. It starts no second supervisor, publishes nothing over the
// existing state file and leaves the held lock exactly as the live supervisor
// wrote it. The daemon's arm cap deliberately skips such a re-arm and relies on
// this refusal.
func TestRunParentArmRefusesWhenSupervisorLockIsHeld(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CENCI_SANDBOX", "")
	t.Setenv("CENCI_BABYSIT_SUPERVISOR", "")
	t.Setenv("CENCI_LAUNCH_ID", "")
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	path := statePath(dir, "o/r", "42")
	if err := save(path, State{PR: "42", Repo: "o/r", Agent: "claude", Status: "watching", PID: 4242, CIStatus: "green"}); err != nil {
		t.Fatal(err)
	}
	stateBefore, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lockPath := path + ".lock"
	const lockOwner = "4242\n"
	if err := os.WriteFile(lockPath, []byte(lockOwner), 0600); err != nil {
		t.Fatal(err)
	}

	var ghPRViewCalls int
	var started bool
	originalCommand := command
	command = func(name string, args ...string) ([]byte, error) {
		if name == "git" {
			return []byte("/repo/root\n"), nil
		}
		return []byte(""), nil
	}
	originalExecGh := execGh
	execGh = func(args ...string) (string, string, error) {
		switch {
		case len(args) > 0 && args[0] == "repo":
			return "o/r\n", "", nil
		case len(args) > 1 && args[0] == "pr" && args[1] == "view":
			ghPRViewCalls++
		}
		return "", "", nil
	}
	originalCurrentTmuxSession := currentTmuxSession
	currentTmuxSession = func() (string, error) { return "host-session", nil }
	originalStartSupervisor := startSupervisor
	startSupervisor = func(cmd *exec.Cmd) error {
		started = true
		return nil
	}
	// A live, verified babysit process holds the lock but no confirmed
	// supervision record names it (#1739 P4/P38: a lock alone is no owner).
	originalOwned := processOwned
	processOwned = func(pid int, _ string) bool { return pid == 4242 }
	t.Cleanup(func() {
		command = originalCommand
		execGh = originalExecGh
		currentTmuxSession = originalCurrentTmuxSession
		startSupervisor = originalStartSupervisor
		processOwned = originalOwned
	})

	runErr := Run(Options{PR: "42", Agent: "claude", StateDir: dir, Interval: time.Minute})
	if runErr == nil {
		t.Fatal("Run (arm over a held lock): err = nil, want the not-armed refusal")
	}
	for _, want := range []string{"not armed", "supervisor already running for PR #42", "cenci babysit stop 42"} {
		if !strings.Contains(runErr.Error(), want) {
			t.Errorf("Run error = %q, want it to contain %q", runErr, want)
		}
	}
	rec, exists, err := openSupervision(dir).read("o/r", "42")
	if err != nil || !exists || rec.State != supRefused || rec.Generation != 1 || rec.Reason == "" {
		t.Errorf("record = %+v (exists %v, err %v), want refused generation 1 with a reason", rec, exists, err)
	}
	if started {
		t.Error("startSupervisor was invoked; a held lock must not spawn a second supervisor")
	}
	if ghPRViewCalls != 0 {
		t.Errorf("gh pr view ran %d times; the refusal must come before any arming work", ghPRViewCalls)
	}
	stateAfter, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("state file gone after a refused re-arm: %v", err)
	}
	if string(stateAfter) != string(stateBefore) {
		t.Errorf("state file changed by a refused re-arm:\nbefore: %s\nafter:  %s", stateBefore, stateAfter)
	}
	lockAfter, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatalf("held lock was removed by a refused re-arm: %v", err)
	}
	if string(lockAfter) != lockOwner {
		t.Errorf("lock content = %q, want the live supervisor's %q untouched", lockAfter, lockOwner)
	}
}

// TestRunParentArmRestartsClockForInheritedUnknownVerdict pins finding 1 from
// the Phase 6+7 review of #924: the parent must call noteChecksUnknown
// whenever the verdict it publishes is ciStatusUnknown, whether freshly
// filled in or inherited as-is from the loaded state (Q&A 16) -- not only
// when CIStatus was previously empty. A re-arm over an existing state file
// already carrying ciStatusUnknown, a stale/past-grace ChecksAbsentSince, and
// an old ChecksAbsentHeadSHA must restart the clock against the freshly-read
// HeadRefOID, not leave it stale/elapsed.
func TestRunParentArmRestartsClockForInheritedUnknownVerdict(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CENCI_SANDBOX", "")
	t.Setenv("CENCI_BABYSIT_SUPERVISOR", "")

	path := statePath(dir, "o/r", "42")
	staleSince := time.Now().UTC().Add(-(checksSettleGrace + time.Hour))
	if err := save(path, State{
		PR:                  "42",
		Repo:                "o/r",
		Agent:               "claude",
		CIStatus:            ciStatusUnknown,
		ChecksAbsentSince:   staleSince,
		ChecksAbsentHeadSHA: "old-sha",
	}); err != nil {
		t.Fatal(err)
	}

	prNewHead := `{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":"new-sha","url":"https://example/pr/42","closingIssuesReferences":[{"number":782}]}`
	originalCommand := command
	command = func(name string, args ...string) ([]byte, error) {
		if name == "git" {
			return []byte("/repo/root\n"), nil
		}
		return []byte(""), nil
	}
	originalExecGh := execGh
	execGh = func(args ...string) (string, string, error) {
		switch {
		case len(args) > 0 && args[0] == "repo":
			return "o/r\n", "", nil
		case len(args) > 1 && args[0] == "pr" && args[1] == "view":
			return prNewHead, "", nil
		}
		return "", "", nil
	}
	originalCurrentTmuxSession := currentTmuxSession
	currentTmuxSession = func() (string, error) { return "host-session", nil }
	originalStartSupervisor := startSupervisor
	startSupervisor = func(cmd *exec.Cmd) error { return nil }
	t.Cleanup(func() {
		command = originalCommand
		execGh = originalExecGh
		currentTmuxSession = originalCurrentTmuxSession
		startSupervisor = originalStartSupervisor
	})

	if err := Run(Options{PR: "42", Agent: "claude", StateDir: dir, Interval: time.Minute}); err != nil {
		t.Fatalf("Run (re-arm): %v", err)
	}

	s := load(path)
	if s.CIStatus != ciStatusUnknown {
		t.Fatalf("CIStatus = %q after re-arm, want %q preserved", s.CIStatus, ciStatusUnknown)
	}
	if s.ChecksAbsentHeadSHA != "new-sha" {
		t.Errorf("ChecksAbsentHeadSHA = %q after re-arm, want the freshly-read head SHA %q", s.ChecksAbsentHeadSHA, "new-sha")
	}
	if !s.ChecksAbsentSince.After(staleSince) {
		t.Errorf("ChecksAbsentSince = %v, want the clock restarted (after the stale %v), not left stale/elapsed", s.ChecksAbsentSince, staleSince)
	}
}

// TestRunParentArmDoesNotRemoveConcurrentlyArmedStateFileOnStartFailure pins
// finding 3 from the Phase 6+7 review of #924: `preexisting` is computed from
// an os.Stat taken before this parent's own save/Start, so a concurrent
// `cenci babysit` for the same PR can race past that stat, save its own
// arming write, and have its child start successfully before this parent's
// own Start fails. The failed-arm cleanup must not unconditionally remove
// the file in that case -- it must re-load it and only remove it if it still
// looks like this parent's own untouched write (Status "arming", PID 0),
// leaving a state some other process has since taken over in place.
func TestRunParentArmDoesNotRemoveConcurrentlyArmedStateFileOnStartFailure(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CENCI_SANDBOX", "")
	t.Setenv("CENCI_BABYSIT_SUPERVISOR", "")

	path := statePath(dir, "o/r", "42")
	// No pre-existing state file at this parent's own stat: preexisting ==
	// false for this arm.

	originalCommand := command
	command = func(name string, args ...string) ([]byte, error) {
		if name == "git" {
			return []byte("/repo/root\n"), nil
		}
		return []byte(""), nil
	}
	originalExecGh := execGh
	execGh = func(args ...string) (string, string, error) {
		if len(args) > 0 && args[0] == "repo" {
			return "o/r\n", "", nil
		}
		return "", "", errors.New("exit status 1")
	}
	originalCurrentTmuxSession := currentTmuxSession
	currentTmuxSession = func() (string, error) { return "host-session", nil }
	originalStartSupervisor := startSupervisor
	startSupervisor = func(cmd *exec.Cmd) error {
		// Simulate a concurrent arm for the same PR that raced past this
		// parent's own preexisting stat, saved its own arming write, and
		// then had its child start successfully (a nonzero PID) -- all
		// before this parent's own Start returns its failure below.
		if err := save(path, State{PR: "42", Repo: "o/r", Agent: "claude", Status: "running", PID: 99999}); err != nil {
			t.Fatal(err)
		}
		return errors.New("fork/exec failed")
	}
	t.Cleanup(func() {
		command = originalCommand
		execGh = originalExecGh
		currentTmuxSession = originalCurrentTmuxSession
		startSupervisor = originalStartSupervisor
	})

	if err := Run(Options{PR: "42", Agent: "claude", StateDir: dir, Interval: time.Minute}); err == nil {
		t.Fatal("Run (arm): err = nil, want the stubbed Start failure to surface")
	}
	s := load(path)
	if s.PID != 99999 || s.Status != "running" {
		t.Fatalf("state file after failed Start = %+v, want the concurrently-armed live state (PID 99999, Status running) left in place, not removed/clobbered", s)
	}
}

// writeGuardState writes s as a supervisor state file in dir under an
// arbitrary name — BlocksClose globs the directory rather than recomputing a
// repo-hashed path, so the file name is deliberately not the production one.
func writeGuardState(t *testing.T, dir string, s State) {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state-"+s.PR+".json"), b, 0600); err != nil {
		t.Fatal(err)
	}
}

// stubProcessOwned replaces the /proc-backed liveness check for the duration
// of a test so the guard matrix can model "live supervisor" and "dead
// supervisor" without spawning real processes.
func stubProcessOwned(t *testing.T, owned bool) {
	t.Helper()
	original := processOwned
	processOwned = func(int, string) bool { return owned }
	t.Cleanup(func() { processOwned = original })
}

// stubProcessGone replaces the signal-0 "is this pid gone" probe for the
// duration of a test (#1490). Tests that stub processOwned to false with a
// made-up pid stub this to false too, so they keep exercising the
// live-but-not-ours refusal instead of depending on whether that pid exists.
func stubProcessGone(t *testing.T, gone bool) {
	t.Helper()
	original := processGone
	processGone = func(int) bool { return gone }
	t.Cleanup(func() { processGone = original })
}

func TestBlocksCloseMatrix(t *testing.T) {
	live := State{PR: "790", RepoRoot: "/repo/root", ClosingIssues: []int{782}, CIStatus: "failing", PID: 4242, Status: "running"}
	now := time.Now().UTC()
	insideGrace := now.Add(-2 * time.Minute)
	pastGrace := now.Add(-(checksSettleGrace + time.Minute))
	futureDated := now.Add(time.Hour)
	for _, tc := range []struct {
		name       string
		state      State
		procOwned  bool
		ticket     string
		repoRoot   string
		wantBlocks bool
	}{
		{"live supervisor with failing CI blocks", live, true, "782", "/repo/root", true},
		{"live supervisor with pending CI blocks", func() State { s := live; s.CIStatus = "pending"; return s }(), true, "782", "/repo/root", true},
		{"green CI allows", func() State { s := live; s.CIStatus = "green"; return s }(), true, "782", "/repo/root", false},
		{"green CI with a fresh clock still allows (green is unconditional)", func() State { s := live; s.CIStatus = "green"; s.ChecksAbsentSince = insideGrace; return s }(), true, "782", "/repo/root", false},

		// #924 D2/AC 14: zero checks ("") is now default-deny -- it splits
		// into a fresh-clock row that blocks and a legacy-state row (no clock
		// ever recorded) that still allows, per the missing/zero ⇒
		// already-elapsed audit rule (Q&A 15, kept verbatim per Q1).
		{"zero checks with a fresh clock blocks (AC 14 inversion)", func() State { s := live; s.CIStatus = ""; s.ChecksAbsentSince = insideGrace; return s }(), true, "782", "/repo/root", true},
		{"zero checks with no clock (legacy state) allows", func() State { s := live; s.CIStatus = ""; return s }(), true, "782", "/repo/root", false},
		{"zero checks with a future-dated clock allows (anomalous timestamp audit)", func() State { s := live; s.CIStatus = ""; s.ChecksAbsentSince = futureDated; return s }(), true, "782", "/repo/root", false},
		{"zero checks past the settle grace allows", func() State { s := live; s.CIStatus = ""; s.ChecksAbsentSince = pastGrace; return s }(), true, "782", "/repo/root", false},

		// #923/#924 Q1: a genuine gh read failure writes ciStatusUnknown and
		// must gain its own fresh settle clock to keep blocking -- otherwise
		// the missing-clock allow rule above would silently give it a
		// zero-second hold, reverting #923.
		{"unknown CI (read failure) with a fresh clock blocks", func() State { s := live; s.CIStatus = ciStatusUnknown; s.ChecksAbsentSince = insideGrace; return s }(), true, "782", "/repo/root", true},
		{"unknown CI (read failure) past the settle grace allows", func() State { s := live; s.CIStatus = ciStatusUnknown; s.ChecksAbsentSince = pastGrace; return s }(), true, "782", "/repo/root", false},
		{"unknown CI (read failure) with no clock (legacy state) allows", func() State { s := live; s.CIStatus = ciStatusUnknown; return s }(), true, "782", "/repo/root", false},
		{"unknown CI (read failure) with a future-dated clock allows", func() State { s := live; s.CIStatus = ciStatusUnknown; s.ChecksAbsentSince = futureDated; return s }(), true, "782", "/repo/root", false},

		// Unrecognized verdicts fall under the same default-deny + grace rule
		// as unknown/"" -- never a silent catch-all allow (watch/AGENTS.md's
		// Critical Rule against broadening a match-miss exclusion).
		{"unrecognized CI value with a fresh clock blocks", func() State { s := live; s.CIStatus = "weird-value"; s.ChecksAbsentSince = insideGrace; return s }(), true, "782", "/repo/root", true},
		{"unrecognized CI value with no clock allows", func() State { s := live; s.CIStatus = "weird-value"; return s }(), true, "782", "/repo/root", false},
		{"unrecognized CI value past the settle grace allows", func() State { s := live; s.CIStatus = "weird-value"; s.ChecksAbsentSince = pastGrace; return s }(), true, "782", "/repo/root", false},

		{"dead supervisor allows", live, false, "782", "/repo/root", false},
		{"paused supervisor with no pid blocks", func() State { s := live; s.PID = 0; s.Status = "needs-input"; return s }(), false, "782", "/repo/root", true},
		// #924: arming (PID 0, Status "arming") must count as live, so a
		// re-armed supervisor's inherited-blocking verdict still blocks the
		// close before the child's own first tick runs -- as long as the
		// arm-time UpdatedAt is still within armingLivenessGrace.
		{"arming supervisor with PID 0 blocks", func() State { s := live; s.PID = 0; s.Status = "arming"; s.UpdatedAt = now; return s }(), false, "782", "/repo/root", true},
		// #924 (finding 2): an orphaned arm -- the child crashed/exited before
		// its own first save -- must not hold the guard forever; once
		// UpdatedAt is older than armingLivenessGrace, arming no longer
		// counts as live and the inherited verdict's own settle-grace rule
		// applies (here CIStatus "failing" blocks unconditionally once
		// non-live, matching supervisorLive's fall-through unrelated to
		// arming).
		{"stale arming supervisor with PID 0 is no longer live", func() State {
			s := live
			s.PID = 0
			s.Status = "arming"
			s.UpdatedAt = now.Add(-(armingLivenessGrace + time.Minute))
			return s
		}(), false, "782", "/repo/root", false},
		{"another ticket allows", live, true, "999", "/repo/root", false},
		{"different repo root allows", live, true, "782", "/other/root", false},
		{"unknown caller repo root fails open to blocking", live, true, "782", "", true},
		{"unknown state repo root fails open to blocking", func() State { s := live; s.RepoRoot = ""; return s }(), true, "782", "/repo/root", true},
		{"non-numeric ticket allows", live, true, "add-dark-mode", "/repo/root", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubProcessOwned(t, tc.procOwned)
			dir := t.TempDir()
			writeGuardState(t, dir, tc.state)
			blocks, reason := BlocksClose(tc.ticket, tc.repoRoot, dir)
			if blocks != tc.wantBlocks {
				t.Fatalf("BlocksClose = %v (%q), want %v", blocks, reason, tc.wantBlocks)
			}
			if blocks && !strings.Contains(reason, "#790") {
				t.Errorf("reason = %q, want it to name the supervised PR", reason)
			}
			if !blocks && reason != "" {
				t.Errorf("reason = %q, want empty when nothing blocks", reason)
			}
		})
	}
}

// TestBlocksCloseFailsOpenOnUnreadableState covers the fail-open contract
// (#787): the guard must never wedge a window open because of an I/O or
// decode failure, so a missing state directory and a corrupt state file both
// allow the close.
func TestBlocksCloseFailsOpenOnUnreadableState(t *testing.T) {
	stubProcessOwned(t, true)

	missing := filepath.Join(t.TempDir(), "never-created")
	if blocks, _ := BlocksClose("782", "/repo/root", missing); blocks {
		t.Error("a missing state directory must fail open (allow the close)")
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "corrupt.json"), []byte("{not json"), 0600); err != nil {
		t.Fatal(err)
	}
	if blocks, _ := BlocksClose("782", "/repo/root", dir); blocks {
		t.Error("a corrupt state file must fail open (allow the close)")
	}
}

// TestBlocksCloseScansPastNonMatchingEntries asserts a corrupt or unrelated
// entry never short-circuits the scan: a real blocking supervisor later in
// the directory must still be found.
func TestBlocksCloseScansPastNonMatchingEntries(t *testing.T) {
	stubProcessOwned(t, true)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aaa-corrupt.json"), []byte("{not json"), 0600); err != nil {
		t.Fatal(err)
	}
	writeGuardState(t, dir, State{PR: "111", RepoRoot: "/repo/root", ClosingIssues: []int{1}, CIStatus: "green", PID: 1})
	writeGuardState(t, dir, State{PR: "790", RepoRoot: "/repo/root", ClosingIssues: []int{782}, CIStatus: "pending", PID: 4242})

	blocks, reason := BlocksClose("782", "/repo/root", dir)
	if !blocks {
		t.Fatalf("BlocksClose = false, want the later blocking supervisor to be found")
	}
	if !strings.Contains(reason, "#790") {
		t.Errorf("reason = %q, want it to name PR #790", reason)
	}
}

// TestDefaultProcessOwnedRejectsUnusedPID keeps the real liveness check
// honest: the stubbed matrix above proves the decision logic, this proves the
// production probe still says "not ours" for a pid that isn't running.
func TestDefaultProcessOwnedRejectsUnusedPID(t *testing.T) {
	pid := unusedPID(t)
	if defaultProcessOwned(pid, "790") {
		t.Errorf("defaultProcessOwned(%d) = true, want false for a pid that is not running", pid)
	}
}

// unusedPID returns a pid with no live process behind it.
func unusedPID(t *testing.T) int {
	t.Helper()
	for pid := 1 << 20; pid > 0; pid-- {
		if err := syscall.Kill(pid, 0); err != nil && !errors.Is(err, syscall.EPERM) {
			return pid
		}
	}
	t.Skip("no unused pid available")
	return 0
}

// -- automerge State persistence (#824) --------------------------------------

// TestStateSaveLoadRoundTripsAutomergeFields pins the data contract the close
// guard and the supervisor's own detached-mode logging depend on: since the
// supervisor's cmd.Stdout is nil under detached mode, the automerge decision
// log line only reaches a terminal under --once, so the decision must survive
// a save/load round trip through the state file instead.
func TestStateSaveLoadRoundTripsAutomergeFields(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	want := State{
		PR:                "42",
		Repo:              "o/r",
		AutomergeDecision: "held",
		AutomergeReason:   reasonLabelMissing,
		AutomergeDetail:   "some captured gh output",
		AutomergeConditions: []conditionResult{
			{Key: "enabled", Reached: true, Pass: true},
			{Key: "label", Reached: true, Pass: false},
		},
		AutomergeCheckedAt: time.Date(2026, 7, 30, 12, 0, 0, 0, time.UTC),
	}
	if err := save(path, want); err != nil {
		t.Fatal(err)
	}
	got := load(path)
	if got.AutomergeDecision != want.AutomergeDecision {
		t.Errorf("AutomergeDecision = %q, want %q", got.AutomergeDecision, want.AutomergeDecision)
	}
	if got.AutomergeReason != want.AutomergeReason {
		t.Errorf("AutomergeReason = %q, want %q", got.AutomergeReason, want.AutomergeReason)
	}
	if got.AutomergeDetail != want.AutomergeDetail {
		t.Errorf("AutomergeDetail = %q, want %q", got.AutomergeDetail, want.AutomergeDetail)
	}
	if !reflect.DeepEqual(got.AutomergeConditions, want.AutomergeConditions) {
		t.Errorf("AutomergeConditions = %#v, want %#v", got.AutomergeConditions, want.AutomergeConditions)
	}
	if !got.AutomergeCheckedAt.Equal(want.AutomergeCheckedAt) {
		t.Errorf("AutomergeCheckedAt = %v, want %v", got.AutomergeCheckedAt, want.AutomergeCheckedAt)
	}
}

// -- #850: GitHub-authoritative review-feedback resolution --------------------

// threadComment is one comment node of a thread, by author (#862); an empty
// author serves `"author": null` (a deleted account).
func threadComment(id int64, author string) string {
	if author == "" {
		return fmt.Sprintf(`{"databaseId":%d,"author":null}`, id)
	}
	return fmt.Sprintf(`{"databaseId":%d,"author":{"login":%q}}`, id, author)
}

// actorThreadNode is one reviewThreads node (#862): its resolution state, who
// resolved it (an empty resolver serves `"resolvedBy": null`, as GitHub does for
// an unresolved thread or a deleted account) and its comments, oldest first.
func actorThreadNode(resolved bool, resolver string, comments ...string) string {
	resolvedBy := "null"
	if resolver != "" {
		resolvedBy = fmt.Sprintf(`{"login":%q}`, resolver)
	}
	return fmt.Sprintf(`{"isResolved":%v,"resolvedBy":%s,"comments":{"totalCount":%d,"nodes":[%s]}}`,
		resolved, resolvedBy, len(comments), strings.Join(comments, ","))
}

// threadsResponse is a complete one-page GraphQL reviewThreads response.
func threadsResponse(nodes ...string) string {
	return threadPage(false, "", nodes...)
}

// unresolvedThreadFor builds a GraphQL reviewThreads response reporting a
// single unresolved thread whose one comment, by the reviewer, carries id.
func unresolvedThreadFor(id int64) string {
	return threadsResponse(actorThreadNode(false, "", threadComment(id, "reviewer")))
}

// resolvedThreadFor builds a GraphQL reviewThreads response reporting a single
// thread, resolved by its own author (the write-access reviewer, who is not the
// automation login), whose one comment carries id. #862: an authorized resolution,
// so a fixture that only needs a resolved thread keeps its expectations.
func resolvedThreadFor(id int64) string {
	return resolvedThreadBy(id, "reviewer", "reviewer")
}

// resolvedThreadBy is a single resolved thread, resolved by resolver, whose one
// comment is by author and carries id.
func resolvedThreadBy(id int64, resolver, author string) string {
	return threadsResponse(actorThreadNode(true, resolver, threadComment(id, author)))
}

// TestTickUnrelatedPushLeavesFeedbackPending is AC 1: the PR's head commit
// advances for a reason unrelated to the pending feedback (GitHub still
// reports the thread unresolved) -- PendingKeys must stay unchanged and
// AddressedKeys must stay empty. This is the exact regression the deleted
// head-change-clearing block (babysit.go:253-258) caused.
func TestTickUnrelatedPushLeavesFeedbackPending(t *testing.T) {
	var calls [][]string
	pr := `{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":"new-sha","closingIssuesReferences":[],"url":"https://example/pr/42"}`
	withCommands(t, []string{pr, `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`, `[]`, `[]`, unresolvedThreadFor(5)}, &calls)
	s := State{
		PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60,
		LastHeadSHA:      "old-sha",
		PendingKeys:      []string{"comment:5"},
		PendingCommentAt: "2026-01-01T00:00:00Z",
		PendingHeadSHA:   "old-sha",
		LaunchSession:    "work",
	}
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(s.PendingKeys, []string{"comment:5"}) {
		t.Fatalf("PendingKeys = %v, want unchanged [comment:5]: an unrelated push must not resolve pending feedback", s.PendingKeys)
	}
	if len(s.AddressedKeys) != 0 {
		t.Fatalf("AddressedKeys = %v, want empty", s.AddressedKeys)
	}
}

// TestTickRepairPushWithoutResolutionLeavesFeedbackPending is AC 2: a push
// from babysit's own repair session (ci-repair or babysit-review) is still
// just a local signal -- proving an attempt, not reviewer acceptance -- so it
// must not clear PendingKeys either, even though it advances the head exactly
// the way the deleted rule keyed off of (PendingHeadSHA no longer proves
// anything).
func TestTickRepairPushWithoutResolutionLeavesFeedbackPending(t *testing.T) {
	var calls [][]string
	pr := `{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":"repair-sha","closingIssuesReferences":[],"url":"https://example/pr/42"}`
	withCommands(t, []string{pr, `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`, `[]`, `[]`, unresolvedThreadFor(5)}, &calls)
	s := State{
		PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60,
		LastHeadSHA:      "pre-repair-sha",
		PendingKeys:      []string{"comment:5"},
		PendingCommentAt: "2026-01-01T00:00:00Z",
		PendingHeadSHA:   "pre-repair-sha",
		LaunchSession:    "work",
	}
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(s.PendingKeys, []string{"comment:5"}) {
		t.Fatalf("PendingKeys = %v, want unchanged [comment:5]: a repair push alone is not proof of reviewer resolution", s.PendingKeys)
	}
	if len(s.AddressedKeys) != 0 {
		t.Fatalf("AddressedKeys = %v, want empty", s.AddressedKeys)
	}
}

// TestTickResolvedThreadClearsPendingKey is AC 3's thread path: once
// GitHub's review-thread state reports isResolved, the key moves to
// AddressedKeys, LastCommentAt advances to the cleared set's watermark, and
// PendingCommentAt/PendingHeadSHA both clear.
func TestTickResolvedThreadClearsPendingKey(t *testing.T) {
	var calls [][]string
	pr := `{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":"new-sha","closingIssuesReferences":[],"url":"https://example/pr/42"}`
	withCommands(t, []string{pr, `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`, `[]`, `[]`, resolvedThreadFor(5)}, &calls)
	s := State{
		PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60,
		LastHeadSHA:      "old-sha",
		LastCommentAt:    "2025-12-01T00:00:00Z",
		PendingKeys:      []string{"comment:5"},
		PendingCommentAt: "2026-01-01T00:00:00Z",
		PendingHeadSHA:   "old-sha",
	}
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}
	if len(s.PendingKeys) != 0 {
		t.Fatalf("PendingKeys = %v, want empty once GitHub reports the thread resolved", s.PendingKeys)
	}
	if !reflect.DeepEqual(s.AddressedKeys, []string{"comment:5"}) {
		t.Fatalf("AddressedKeys = %v, want [comment:5]", s.AddressedKeys)
	}
	if s.LastCommentAt != "2026-01-01T00:00:00Z" {
		t.Errorf("LastCommentAt = %q, want it advanced to the cleared pending set's watermark", s.LastCommentAt)
	}
	if s.PendingCommentAt != "" || s.PendingHeadSHA != "" {
		t.Errorf("PendingCommentAt/PendingHeadSHA = %q/%q, want both cleared once the pending set empties", s.PendingCommentAt, s.PendingHeadSHA)
	}
}

// TestTickReorderDetectsAndResolvesResolvedThreadCommentAcrossTwoTicks is
// #897 Item 2 (AC 6/7/8): a brand-new comment on a thread GitHub already
// classifies as resolved must not be silently dropped in the same tick it is
// detected. Before the fix, detectNewFeedbackKeys appended the new key to
// PendingKeys before reconcileFeedback ran, so reconcileFeedback's own
// end-of-tick fetch (triggered by the very key just added) immediately
// classified it resolved and moved it straight to AddressedKeys -- no
// dispatch, no hold, ever. After the fix, reconcileFeedback runs first (when
// the key does not exist yet, so its lazy GraphQL thread fetch does not even
// fire) and detectNewFeedbackKeys runs after, so the new key survives to the
// PendingKeys \ LaunchedKeys launch trigger this same tick. The *next* tick
// is the one that authoritatively reclassifies it once GitHub's thread state
// is actually consulted for a now-tracked key.
func TestTickReorderDetectsAndResolvesResolvedThreadCommentAcrossTwoTicks(t *testing.T) {
	withFleetAutomergeEnabled(t, true)
	s := State{PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 300, CurrentDelaySeconds: 900, LaunchSession: "work"}

	// Tick 1: the new comment lands on a thread GitHub will later report
	// resolved, but PendingKeys/AddressedKeys are both still empty when this
	// tick's reconcileFeedback pass runs, so its lazy GraphQL thread fetch
	// never fires (hasCommentKey is computed from the pre-tick state) --
	// exactly 5 gh calls, no threads probe.
	var calls1 [][]string
	newComment := `[{"id":7,"updated_at":"2026-01-02T00:00:00Z","user":{"login":"reviewer"}}]`
	withCommands(t, []string{
		automergeEligiblePR(),
		`[{"bucket":"pass","name":"test","state":"SUCCESS"}]`,
		newComment,
		`[]`,
		sizedLabelsOK,
	}, &calls1)
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(s.PendingKeys, []string{"comment:7"}) {
		t.Fatalf("tick 1: PendingKeys = %v, want [comment:7]: the new comment must survive this tick's reconcile pass, never be silently classified away", s.PendingKeys)
	}
	if !reflect.DeepEqual(s.LaunchedKeys, []string{"comment:7"}) {
		t.Fatalf("tick 1: LaunchedKeys = %v, want [comment:7]: the reorder must let this tick's own launch trigger see the new key", s.LaunchedKeys)
	}
	if len(s.AddressedKeys) != 0 {
		t.Fatalf("tick 1: AddressedKeys = %v, want empty: nothing may resolve a key before its own thread state was ever consulted", s.AddressedKeys)
	}
	if n := countAddressReviewLaunches(calls1); n != 1 {
		t.Fatalf("tick 1: address-review launches = %d, want exactly 1: %#v", n, calls1)
	}
	if s.AutomergeDecision != "held" || s.AutomergeReason != reasonReviewPending {
		t.Fatalf("tick 1: AutomergeDecision/Reason = %q/%q, want held/%q: the freshly-detected key must hold automerge this same tick", s.AutomergeDecision, s.AutomergeReason, reasonReviewPending)
	}
	if s.LastCommentAt != "" {
		t.Fatalf("tick 1: LastCommentAt = %q, want unchanged (empty): nothing resolved yet, so the watermark must not advance", s.LastCommentAt)
	}
	tick1PendingCommentAt := s.PendingCommentAt
	if tick1PendingCommentAt == "" {
		t.Fatal("tick 1: PendingCommentAt = \"\", want the new comment's timestamp recorded")
	}

	// Tick 2: GitHub now reports the thread resolved. No new comments arrive,
	// so this is purely reconcileFeedback reclassifying the key tick 1
	// recorded -- the key moves to AddressedKeys, drops out of LaunchedKeys,
	// triggers no second dispatch, and the feedback-specific automerge hold
	// clears. The labels response deliberately omits "automerge:ok" so this
	// tick's own automerge outcome holds for an unrelated reason, keeping the
	// assertion scoped to "no longer reasonReviewPending" rather than
	// requiring a full green merge chain.
	var calls2 [][]string
	withCommands(t, []string{
		automergeEligiblePR(),
		`[{"bucket":"pass","name":"test","state":"SUCCESS"}]`,
		`[]`,
		`[]`,
		resolvedThreadFor(7),
		`{"labels":[]}`,
	}, &calls2)
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}
	if len(s.PendingKeys) != 0 {
		t.Fatalf("tick 2: PendingKeys = %v, want empty once GitHub reports the thread resolved", s.PendingKeys)
	}
	if !reflect.DeepEqual(s.AddressedKeys, []string{"comment:7"}) {
		t.Fatalf("tick 2: AddressedKeys = %v, want [comment:7]", s.AddressedKeys)
	}
	if len(s.LaunchedKeys) != 0 {
		t.Fatalf("tick 2: LaunchedKeys = %v, want empty: a resolved key's episode is over", s.LaunchedKeys)
	}
	if n := countAddressReviewLaunches(calls2); n != 0 {
		t.Fatalf("tick 2: address-review must not relaunch for an already-launched, now-resolved key: %#v", calls2)
	}
	if s.AutomergeReason == reasonReviewPending {
		t.Fatal("tick 2: AutomergeReason still reasonReviewPending, want the feedback hold cleared now that the key resolved")
	}
	if s.LastCommentAt != tick1PendingCommentAt {
		t.Fatalf("tick 2: LastCommentAt = %q, want it advanced to tick 1's PendingCommentAt (%q) -- monotonic, never regressing", s.LastCommentAt, tick1PendingCommentAt)
	}
	if s.PendingCommentAt != "" || s.PendingHeadSHA != "" {
		t.Fatalf("tick 2: PendingCommentAt/PendingHeadSHA = %q/%q, want both cleared once the pending set empties", s.PendingCommentAt, s.PendingHeadSHA)
	}
}

// TestDetectNewFeedbackKeysSameSecondCommentNotNarrowedBySinceWatermark is a
// direct unit test on detectNewFeedbackKeys -- the one deliberate exception
// to this ticket's integration-first strategy, justified because AC 8's
// same-second non-narrowing case requires a comment timestamp that is
// byte-equal to the watermark reconcileFeedback advances s.LastCommentAt to
// *during the same tick*, strictly before detectNewFeedbackKeys itself runs.
// A tick-level fixture cannot express this deterministically: it would
// require reconcileFeedback's own advance and the new comment's `updated_at`
// to land on the exact same value it independently computes. Calling
// detectNewFeedbackKeys directly lets the test hold `since` (the entry-time
// watermark, snapshotted before reconcileFeedback ran) and s.LastCommentAt
// (already advanced by a simulated reconcileFeedback pass) as two distinct,
// explicit values.
//
// #897 Decision/Q2: without threading an explicit `since` parameter, a
// same-second comment landing after a prior tick's fetch would be
// permanently dropped once reconcileFeedback advances s.LastCommentAt to
// that same second -- exactly the narrowing AC 8 forbids.
func TestDetectNewFeedbackKeysSameSecondCommentNotNarrowedBySinceWatermark(t *testing.T) {
	const (
		since             = "2026-01-01T00:00:00Z" // entry-time watermark, snapshotted before reconcileFeedback ran this tick
		advancedWatermark = "2026-01-02T00:00:00Z" // s.LastCommentAt, already advanced by this same tick's reconcileFeedback pass
	)

	t.Run("comment at the entry-time watermark exactly is not new", func(t *testing.T) {
		s := &State{LastCommentAt: advancedWatermark}
		comments := []comment{{ID: 1, UpdatedAt: since, User: struct{ Login string }{"reviewer"}}}
		keys, newest := detectNewFeedbackKeys(s, comments, nil, since)
		if len(keys) != 0 {
			t.Fatalf("keys = %v, want empty: a comment timestamped exactly at `since` is not strictly newer", keys)
		}
		if newest != advancedWatermark {
			t.Fatalf("newest = %q, want unchanged %q", newest, advancedWatermark)
		}
	})

	t.Run("comment at the just-advanced LastCommentAt (same second) is still new against the older since watermark", func(t *testing.T) {
		s := &State{LastCommentAt: advancedWatermark}
		comments := []comment{{ID: 2, UpdatedAt: advancedWatermark, User: struct{ Login string }{"reviewer"}}}
		keys, newest := detectNewFeedbackKeys(s, comments, nil, since)
		if !reflect.DeepEqual(keys, []string{"comment:2"}) {
			t.Fatalf("keys = %v, want [comment:2]: AC 8 -- a same-second comment must not be narrowed out just because reconcileFeedback already advanced LastCommentAt to that same second", keys)
		}
		// newest is seeded from the live s.LastCommentAt (never from `since`),
		// so the watermark can never move backward: this comment's own
		// timestamp equals that seed, so newest must stay exactly at it, not
		// regress to `since`.
		if newest != advancedWatermark {
			t.Fatalf("newest = %q, want %q: the watermark must never move backward from the live LastCommentAt seed", newest, advancedWatermark)
		}
	})

	t.Run("comment newer than the live LastCommentAt advances newest beyond it", func(t *testing.T) {
		const newer = "2026-01-03T00:00:00Z"
		s := &State{LastCommentAt: advancedWatermark}
		comments := []comment{{ID: 3, UpdatedAt: newer, User: struct{ Login string }{"reviewer"}}}
		keys, newest := detectNewFeedbackKeys(s, comments, nil, since)
		if !reflect.DeepEqual(keys, []string{"comment:3"}) {
			t.Fatalf("keys = %v, want [comment:3]", keys)
		}
		if newest != newer {
			t.Fatalf("newest = %q, want %q", newest, newer)
		}
	})

	t.Run("an already-seen key is skipped regardless of the since/LastCommentAt split", func(t *testing.T) {
		s := &State{LastCommentAt: advancedWatermark, PendingKeys: []string{"comment:4"}}
		comments := []comment{{ID: 4, UpdatedAt: advancedWatermark, User: struct{ Login string }{"reviewer"}}}
		keys, _ := detectNewFeedbackKeys(s, comments, nil, since)
		if len(keys) != 0 {
			t.Fatalf("keys = %v, want empty: an already-tracked key must never be re-reported as new", keys)
		}
	})
}

// TestTickDismissedOrSupersededChangeRequestClears is AC 3's review path:
// a CHANGES_REQUESTED review clears only when it is DISMISSED or the
// reviewer's latest effective review is APPROVED -- asserted as separate
// subtests. Neither subtest's pending set contains a comment: key, so the
// lazy GraphQL thread fetch must never be invoked either.
func TestTickDismissedOrSupersededChangeRequestClears(t *testing.T) {
	pr := `{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":"new-sha","closingIssuesReferences":[],"url":"https://example/pr/42"}`
	for _, tc := range []struct {
		name    string
		reviews string
		// dismissals is the dismissal-event timeline the dismissed case needs (#862):
		// the dismissal counts only through its event's actor.
		dismissals []string
	}{
		{"blocking review dismissed", `[{"id":10,"state":"DISMISSED","submitted_at":"2026-01-02T00:00:00Z","user":{"login":"alice"}}]`,
			[]string{dismissalPage(false, "", dismissalEvent(10, "alice"))}},
		{"reviewer's latest effective review is approved", `[{"id":10,"state":"CHANGES_REQUESTED","submitted_at":"2026-01-01T00:00:00Z","user":{"login":"alice"}},{"id":11,"state":"APPROVED","submitted_at":"2026-01-02T00:00:00Z","user":{"login":"alice"}}]`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			serveDismissals(t, tc.dismissals...)
			var calls [][]string
			withCommands(t, []string{pr, `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`, `[]`, tc.reviews}, &calls)
			s := State{
				PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60,
				LastHeadSHA:      "old-sha",
				PendingKeys:      []string{"review:10"},
				PendingCommentAt: "2026-01-01T00:00:00Z",
				PendingHeadSHA:   "old-sha",
			}
			if _, _, err := tick(&s); err != nil {
				t.Fatal(err)
			}
			if len(s.PendingKeys) != 0 {
				t.Fatalf("PendingKeys = %v, want empty", s.PendingKeys)
			}
			if !reflect.DeepEqual(s.AddressedKeys, []string{"review:10"}) {
				t.Fatalf("AddressedKeys = %v, want [review:10]", s.AddressedKeys)
			}
			for _, c := range calls {
				if len(c) > 2 && c[1] == "api" && c[2] == "graphql" && strings.Contains(strings.Join(c, " "), "reviewThreads") {
					t.Fatalf("a review:-only pending set must never call the GraphQL reviewThreads fetch: %#v", calls)
				}
			}
		})
	}
}

// TestTickFreshlyDetectedReviewSupersededSameTickClears is the Should-Fix
// follow-up from #897 Phase 6/7 review: pins the same-tick review-supersession
// block (babysit.go's #897/#920 fix, gated on reviewsComplete) for a review
// key detectNewFeedbackKeys returns brand-new THIS tick -- unlike
// TestTickDismissedOrSupersededChangeRequestClears above, which pre-seeds
// PendingKeys with the review key and exercises the pre-existing
// classifyKey path. Here the CHANGES_REQUESTED review is never
// pre-seeded: it is only ever discovered by this tick's own
// detectNewFeedbackKeys call, already superseded by a later same-login
// APPROVED/DISMISSED review in that very same reviews fetch. It must resolve
// straight to AddressedKeys without ever surfacing in PendingKeys or
// LaunchedKeys, and without triggering an address-review launch.
func TestTickFreshlyDetectedReviewSupersededSameTickClears(t *testing.T) {
	pr := `{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":"new-sha","closingIssuesReferences":[],"url":"https://example/pr/42"}`
	for _, tc := range []struct {
		name       string
		reviews    string
		dismissals []string // #862: the later review's dismissal event, when it was dismissed
	}{
		{"superseded by approved", `[{"id":10,"state":"CHANGES_REQUESTED","submitted_at":"2026-01-01T00:00:00Z","user":{"login":"alice"}},{"id":11,"state":"APPROVED","submitted_at":"2026-01-02T00:00:00Z","user":{"login":"alice"}}]`, nil},
		{"superseded by dismissed", `[{"id":10,"state":"CHANGES_REQUESTED","submitted_at":"2026-01-01T00:00:00Z","user":{"login":"alice"}},{"id":11,"state":"DISMISSED","submitted_at":"2026-01-02T00:00:00Z","user":{"login":"alice"}}]`,
			[]string{dismissalPage(false, "", dismissalEvent(11, "alice"))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			serveDismissals(t, tc.dismissals...)
			var calls [][]string
			withCommands(t, []string{pr, `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`, `[]`, tc.reviews}, &calls)
			s := State{
				PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60,
				LastHeadSHA:   "old-sha",
				LaunchSession: "work",
			}
			if _, _, err := tick(&s); err != nil {
				t.Fatal(err)
			}
			if len(s.PendingKeys) != 0 {
				t.Fatalf("PendingKeys = %v, want empty: a freshly-detected but already-superseded review must never surface as pending", s.PendingKeys)
			}
			if len(s.LaunchedKeys) != 0 {
				t.Fatalf("LaunchedKeys = %v, want empty", s.LaunchedKeys)
			}
			if !reflect.DeepEqual(s.AddressedKeys, []string{"review:10"}) {
				t.Fatalf("AddressedKeys = %v, want [review:10]", s.AddressedKeys)
			}
			for _, c := range calls {
				if len(c) > 2 && c[1] == "run" && c[2] == "babysit-review" {
					t.Fatalf("a freshly-detected review already superseded in the same tick must never trigger an address-review launch: %#v", calls)
				}
			}
		})
	}
}

// -- #862: resolution-actor authorization at the tick boundary -----------------
//
// A GitHub-side resolution counts as reviewer acceptance only when its actor is
// not the automation login (what the fake `gh api user` reports,
// defaultAutomationLogin) and is either the item's own author or has admin/write
// permission. Every test drives a real tick over the fake gh (ghPathAnswer
// serves `api user`, the dismissal timeline and the collaborator permission by
// content, so no positional script shifts) and asserts the saved State. The
// identity, timeline and permission reads are counted (trackActorReads).

const (
	actorGreenChecks = `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`
	// actorLabelsOK lets the automerge chain reach its review stage; actorLabelsNone
	// stops it at the label stage, for ticks whose feedback verdict is clean.
	actorLabelsOK   = sizedLabelsOK
	actorLabelsNone = `{"labels":[]}`
	actorT1         = "2026-01-01T00:00:00Z"
	actorT2         = "2026-01-02T00:00:00Z"
)

// actorReview is one REST review object.
func actorReview(id int64, state, submittedAt, login string) string {
	return fmt.Sprintf(`{"id":%d,"state":%q,"submitted_at":%q,"user":{"login":%q}}`, id, state, submittedAt, login)
}

// actorState is a supervisor state for PR 42 whose pending keys are all already
// launched (so no review launch, and none of its author lookups, muddies the read
// counts) and whose LastCommentAt is later than every fixture comment or review (so
// detection finds nothing new).
func actorState(pending ...string) State {
	return State{
		PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60,
		LastHeadSHA: "abc", LastCommentAt: "2026-02-01T00:00:00Z", LaunchSession: "work",
		PendingKeys: pending, LaunchedKeys: slices.Clone(pending),
	}
}

// actorTickIn is the scripted reads of one actorTick: the inline comments, the
// reviews, the reviewThreads response (omitted when empty: the tick makes no
// thread call) and the closing issue's labels.
type actorTickIn struct {
	comments, reviews, thread, labels string
}

// actorTick runs one automerge-enabled tick over a green, eligible PR with in as
// the scripted reads, zeroing the read counters first, and returns the recorded
// calls. Defaults: no comments, no reviews, no labels.
func actorTick(t *testing.T, s *State, in actorTickIn) [][]string {
	t.Helper()
	withFleetAutomergeEnabled(t, true)
	trackActorReads(t)
	or := func(v, def string) string {
		if v == "" {
			return def
		}
		return v
	}
	responses := []string{automergeEligiblePR(), actorGreenChecks, or(in.comments, `[]`), or(in.reviews, `[]`)}
	if in.thread != "" {
		responses = append(responses, in.thread)
	}
	responses = append(responses, or(in.labels, actorLabelsNone))
	var calls [][]string
	withCommands(t, responses, &calls)
	if _, _, err := tick(s); err != nil {
		t.Fatalf("tick: %v", err)
	}
	return calls
}

// requireActorHeld asserts key is held for its actor: still pending, not addressed,
// the only ActorHeldKeys entry, the automerge hold names the key and its `resolve`
// recovery, and the status is needs-input.
func requireActorHeld(t *testing.T, s State, key, actor string) {
	t.Helper()
	if !slices.Contains(s.PendingKeys, key) || slices.Contains(s.AddressedKeys, key) {
		t.Errorf("pending/addressed = %v/%v, want %s still pending and not addressed", s.PendingKeys, s.AddressedKeys, key)
	}
	if want := map[string]string{key: actor}; !reflect.DeepEqual(s.ActorHeldKeys, want) {
		t.Errorf("ActorHeldKeys = %#v, want %#v", s.ActorHeldKeys, want)
	}
	if s.AutomergeReason != reasonResolutionActorUnauthorized {
		t.Errorf("AutomergeReason = %q, want %q", s.AutomergeReason, reasonResolutionActorUnauthorized)
	}
	if !strings.Contains(s.AutomergeDetail, key) || !strings.Contains(s.AutomergeDetail, "cenci babysit resolve 42 "+key) {
		t.Errorf("AutomergeDetail = %q, want it to name %s and `cenci babysit resolve 42 %s`", s.AutomergeDetail, key, key)
	}
	if s.Status != "needs-input" {
		t.Errorf("Status = %q, want needs-input", s.Status)
	}
}

// requireActorAddressed asserts key moved to addressed with nothing held.
func requireActorAddressed(t *testing.T, s State, key string) {
	t.Helper()
	if !slices.Contains(s.AddressedKeys, key) || slices.Contains(s.PendingKeys, key) {
		t.Errorf("pending/addressed = %v/%v, want %s addressed", s.PendingKeys, s.AddressedKeys, key)
	}
	if len(s.ActorHeldKeys) != 0 {
		t.Errorf("ActorHeldKeys = %#v, want empty", s.ActorHeldKeys)
	}
	if s.AutomergeReason == reasonResolutionActorUnauthorized {
		t.Errorf("AutomergeReason = %q, want the actor hold cleared", s.AutomergeReason)
	}
}

// AC 27: a comment key whose thread was resolved by the automation login stays
// pending, is held in ActorHeldKeys, the automerge hold names the key and its
// `resolve` recovery, the status is needs-input, no worker is launched for it and
// the automation login costs no collaborator-permission lookup.
func TestActor_AC27_AutomationResolvedThreadStaysPendingAndHoldsTheKey(t *testing.T) {
	s := actorState("comment:5")
	calls := actorTick(t, &s, actorTickIn{thread: resolvedThreadBy(5, defaultAutomationLogin, "reviewer"), labels: actorLabelsOK})

	requireActorHeld(t, s, "comment:5", defaultAutomationLogin)
	if n := countAddressReviewLaunches(calls); n != 0 {
		t.Errorf("address-review launches = %d, want 0", n)
	}
	if n := permissionReadTotal(); n != 0 {
		t.Errorf("collaborator-permission reads = %d, want 0 for the automation login", n)
	}
}

// AC 28: a thread resolved by a login that is neither the automation login nor the
// thread author, and has admin or write permission, moves to addressed in that tick
// after exactly one permission lookup for it.
func TestActor_AC28_ResolvedByAWriteAccessLoginIsAccepted(t *testing.T) {
	for _, perm := range []string{"write", "admin"} {
		t.Run(perm, func(t *testing.T) {
			servePermission(t, "maintainer", perm)
			s := actorState("comment:5")
			actorTick(t, &s, actorTickIn{thread: resolvedThreadBy(5, "maintainer", "reviewer")})

			requireActorAddressed(t, s, "comment:5")
			if got := permissionReads["maintainer"]; got != 1 {
				t.Errorf("permission reads for maintainer = %d, want exactly 1", got)
			}
		})
	}
}

// AC 29: a thread resolved by its own first-comment author (not the automation
// login) is accepted with no permission lookup for that login. The author is the
// FIRST comment's, also when the key names a later reply (Assumption 3).
func TestActor_AC29_ResolvedByTheThreadAuthorNeedsNoPermissionLookup(t *testing.T) {
	t.Run("the key names the first comment", func(t *testing.T) {
		s := actorState("comment:5")
		actorTick(t, &s, actorTickIn{thread: resolvedThreadBy(5, "reviewer", "reviewer")})

		requireActorAddressed(t, s, "comment:5")
		if n := permissionReadTotal(); n != 0 {
			t.Errorf("collaborator-permission reads = %d, want 0 (%v)", n, permissionReads)
		}
	})
	thread := func(resolver string) string {
		return threadsResponse(actorThreadNode(true, resolver, threadComment(5, "reviewer"), threadComment(6, "replier")))
	}
	t.Run("the key names a reply and the resolver is the thread's first author", func(t *testing.T) {
		s := actorState("comment:6")
		actorTick(t, &s, actorTickIn{thread: thread("reviewer")})

		requireActorAddressed(t, s, "comment:6")
		if n := permissionReadTotal(); n != 0 {
			t.Errorf("collaborator-permission reads = %d, want 0 (%v)", n, permissionReads)
		}
	})
	t.Run("the reply's own author is not the thread author", func(t *testing.T) {
		servePermission(t, "replier", "read")
		s := actorState("comment:6")
		actorTick(t, &s, actorTickIn{thread: thread("replier"), labels: actorLabelsOK})

		requireActorHeld(t, s, "comment:6", "replier")
		if got := permissionReads["replier"]; got != 1 {
			t.Errorf("permission reads for replier = %d, want 1: author equality is against the first comment only", got)
		}
	})
}

// AC 30: a thread resolved by a login that is neither the automation login nor the
// author and whose permission is read, triage or none stays pending in ActorHeldKeys.
func TestActor_AC30_ResolvedByALoginWithoutWriteAccessIsHeld(t *testing.T) {
	for _, perm := range []string{"read", "triage", "none"} {
		t.Run(perm, func(t *testing.T) {
			servePermission(t, "outsider", perm)
			s := actorState("comment:5")
			calls := actorTick(t, &s, actorTickIn{thread: resolvedThreadBy(5, "outsider", "reviewer"), labels: actorLabelsOK})

			requireActorHeld(t, s, "comment:5", "outsider")
			if n := countAddressReviewLaunches(calls); n != 0 {
				t.Errorf("address-review launches = %d, want 0", n)
			}
		})
	}
}

// AC 31 (the classifyReviewKey path): a DISMISSED review counts only through the
// actor of its ReviewDismissedEvent. The automation login or a login without write
// access holds the key; the review's own author or a write-access login accepts it,
// after one timeline read.
func TestActor_AC31_DismissedReviewCountsOnlyThroughItsDismissalActor(t *testing.T) {
	servePermission(t, "outsider", "read")
	servePermission(t, "maintainer", "write")
	dismissed := actorReview(10, "DISMISSED", actorT2, "alice")
	for _, tc := range []struct {
		name, actor string
		held        bool
		permReads   map[string]int
	}{
		{"dismissed by the automation login", defaultAutomationLogin, true, nil},
		{"dismissed by a login without write access", "outsider", true, map[string]int{"outsider": 1}},
		{"dismissed by the review's own author", "alice", false, nil},
		{"dismissed by a write-access maintainer", "maintainer", false, map[string]int{"maintainer": 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			serveDismissals(t, dismissalPage(false, "", dismissalEvent(10, tc.actor)))
			s := actorState("review:10")
			in := actorTickIn{reviews: jsonArray(dismissed)}
			if tc.held {
				in.labels = actorLabelsOK
			}
			actorTick(t, &s, in)

			if tc.held {
				requireActorHeld(t, s, "review:10", tc.actor)
			} else {
				requireActorAddressed(t, s, "review:10")
			}
			if dismissalReads != 1 {
				t.Errorf("dismissal timeline reads = %d, want exactly 1", dismissalReads)
			}
			if !reflect.DeepEqual(permissionReadsOrEmpty(), orEmpty(tc.permReads)) {
				t.Errorf("permission reads = %v, want %v", permissionReads, tc.permReads)
			}
		})
	}
}

// permissionReadsOrEmpty and orEmpty compare the permission read counters with an
// expectation that may be nil.
func permissionReadsOrEmpty() map[string]int { return orEmpty(permissionReads) }

func orEmpty(m map[string]int) map[string]int {
	if m == nil {
		return map[string]int{}
	}
	return m
}

// supersessionCases are AC 32's four later reviews, shared by the two paths that
// enforce it: a CHANGES_REQUESTED review (id 10) by alice, superseded by review 11.
func supersessionCases() []struct {
	name       string
	reviews    string
	dismissals []string
	held       bool
	heldActor  string
	timeline   int // expected dismissal timeline reads
} {
	cr := actorReview(10, "CHANGES_REQUESTED", actorT1, "alice")
	return []struct {
		name       string
		reviews    string
		dismissals []string
		held       bool
		heldActor  string
		timeline   int
	}{
		{"later review dismissed by the automation login",
			jsonArray(cr, actorReview(11, "DISMISSED", actorT2, "alice")),
			[]string{dismissalPage(false, "", dismissalEvent(11, defaultAutomationLogin))}, true, defaultAutomationLogin, 1},
		{"later review dismissed by a write-access maintainer",
			jsonArray(cr, actorReview(11, "DISMISSED", actorT2, "alice")),
			[]string{dismissalPage(false, "", dismissalEvent(11, "maintainer"))}, false, "", 1},
		{"later review approved by its author",
			jsonArray(cr, actorReview(11, "APPROVED", actorT2, "alice")), nil, false, "", 0},
		{"later review approved by the automation login",
			jsonArray(actorReview(10, "CHANGES_REQUESTED", actorT1, defaultAutomationLogin), actorReview(11, "APPROVED", actorT2, defaultAutomationLogin)),
			nil, true, defaultAutomationLogin, 0},
	}
}

// AC 32, path 1 (classifyReviewKey): a CHANGES_REQUESTED review superseded by the
// same reviewer's later review clears only when that later review passes the actor
// check: its dismissal event's actor for a dismissal, its author for an approval.
func TestActor_AC32_SupersededReviewClearsOnlyWhenTheLaterReviewPassesTheActorCheck(t *testing.T) {
	servePermission(t, "maintainer", "write")
	for _, tc := range supersessionCases() {
		t.Run(tc.name, func(t *testing.T) {
			serveDismissals(t, tc.dismissals...)
			s := actorState("review:10")
			in := actorTickIn{reviews: tc.reviews}
			if tc.held {
				in.labels = actorLabelsOK
			}
			actorTick(t, &s, in)

			if tc.held {
				requireActorHeld(t, s, "review:10", tc.heldActor)
			} else {
				requireActorAddressed(t, s, "review:10")
			}
			if dismissalReads != tc.timeline {
				t.Errorf("dismissal timeline reads = %d, want %d", dismissalReads, tc.timeline)
			}
		})
	}
}

// AC 32, path 2 (the same-tick supersession block in tick): the review key is
// freshly detected this tick, already superseded in the same reviews read. The same
// four later reviews apply: a held key stays pending (never addressed, never
// launched), an accepted one resolves straight to addressed.
func TestActor_AC32_FreshlyDetectedSupersededReviewClearsOnlyWhenTheLaterReviewPassesTheActorCheck(t *testing.T) {
	servePermission(t, "maintainer", "write")
	for _, tc := range supersessionCases() {
		t.Run(tc.name, func(t *testing.T) {
			serveDismissals(t, tc.dismissals...)
			s := actorState()
			s.LastCommentAt = "" // the review below is new this tick
			in := actorTickIn{reviews: tc.reviews}
			if tc.held {
				in.labels = actorLabelsOK
			}
			calls := actorTick(t, &s, in)

			if tc.held {
				requireActorHeld(t, s, "review:10", tc.heldActor)
				if len(s.LaunchedKeys) != 0 || countAddressReviewLaunches(calls) != 0 {
					t.Errorf("LaunchedKeys %v, launches %d: a held key must never be launched", s.LaunchedKeys, countAddressReviewLaunches(calls))
				}
			} else {
				requireActorAddressed(t, s, "review:10")
				if len(s.LaunchedKeys) != 0 || countAddressReviewLaunches(calls) != 0 {
					t.Errorf("LaunchedKeys %v, launches %d: an accepted supersession must never launch", s.LaunchedKeys, countAddressReviewLaunches(calls))
				}
			}
			if dismissalReads != tc.timeline {
				t.Errorf("dismissal timeline reads = %d, want %d", dismissalReads, tc.timeline)
			}
		})
	}
}

// AC 34: an already-addressed key whose current GitHub resolution fails the actor
// check moves back to pending and into ActorHeldKeys on the next tick, with no
// worker relaunched for it.
func TestActor_AC34_AddressedKeyReResolvedByTheAutomationLoginMovesBackAndHolds(t *testing.T) {
	for _, tc := range []struct {
		name, key string
		in        actorTickIn
	}{
		{"an inline comment", "comment:5", actorTickIn{
			comments: `[{"id":5,"updated_at":"2026-01-01T00:00:00Z","user":{"login":"reviewer"}}]`,
			thread:   resolvedThreadBy(5, defaultAutomationLogin, "reviewer"), labels: actorLabelsOK}},
		{"a dismissed review", "review:10", actorTickIn{
			reviews: jsonArray(actorReview(10, "DISMISSED", actorT2, "alice")), labels: actorLabelsOK}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			serveDismissals(t, dismissalPage(false, "", dismissalEvent(10, defaultAutomationLogin)))
			s := actorState()
			s.AddressedKeys = []string{tc.key}
			calls := actorTick(t, &s, tc.in)

			requireActorHeld(t, s, tc.key, defaultAutomationLogin)
			if len(s.LaunchedKeys) != 0 || countAddressReviewLaunches(calls) != 0 {
				t.Errorf("LaunchedKeys %v, launches %d: the revoked key must not relaunch a worker on an already-resolved item", s.LaunchedKeys, countAddressReviewLaunches(calls))
			}
		})
	}
}

// An attested key (`cenci babysit resolve`) that is pending but not launched -- it was
// addressed, revoked back to pending, held, then released by the human -- must not
// relaunch a babysit-review worker on a tick whose feedback pass returned early on a
// fetch failure, so nothing moved it: GitHub reports the thread resolved and a human
// attested it. Once GitHub reports the thread unresolved the attestation is dropped and
// the key relaunches like any other pending key.
func TestActor_AttestedPendingKeyIsNotRelaunchedAndReopenedOneIs(t *testing.T) {
	attested := map[string]actorAttestation{"comment:5": {Actor: defaultAutomationLogin, Source: "cli"}}
	comments := `[{"id":5,"updated_at":"2026-01-01T00:00:00Z","user":{"login":"reviewer"}}]`

	t.Run("a fetch failure leaves the attested key unlaunched", func(t *testing.T) {
		serveAutomationLogin(t, "", errors.New("gh: api user failed"))
		s := actorState("comment:5")
		s.LaunchedKeys = nil
		s.ActorAttestations = attested
		calls := actorTick(t, &s, actorTickIn{comments: comments, thread: resolvedThreadFor(5), labels: actorLabelsOK})

		if s.AutomergeReason != reasonFeedbackUnreadable || !strings.Contains(s.AutomergeDetail, "automation identity lookup failed") {
			t.Errorf("AutomergeReason/Detail = %q/%q, want %q naming `automation identity lookup failed`: the tick must take the fetch-level early return", s.AutomergeReason, s.AutomergeDetail, reasonFeedbackUnreadable)
		}
		if n := countAddressReviewLaunches(calls); n != 0 || len(s.LaunchedKeys) != 0 {
			t.Errorf("launches %d, LaunchedKeys %v: an attested pending key must not relaunch a worker on a thread a human attested", n, s.LaunchedKeys)
		}
		if _, ok := s.ActorAttestations["comment:5"]; !ok {
			t.Errorf("ActorAttestations = %v, want the attestation kept: a failed read proves nothing about the thread", s.ActorAttestations)
		}
	})

	t.Run("a reopened thread drops the attestation and relaunches", func(t *testing.T) {
		s := actorState("comment:5")
		s.LaunchedKeys = nil
		s.ActorAttestations = attested
		calls := actorTick(t, &s, actorTickIn{comments: comments, thread: unresolvedThreadFor(5)})

		if _, ok := s.ActorAttestations["comment:5"]; ok {
			t.Errorf("ActorAttestations = %v, want the attestation dropped once the thread is unresolved", s.ActorAttestations)
		}
		if n := countAddressReviewLaunches(calls); n != 1 || !slices.Contains(s.LaunchedKeys, "comment:5") {
			t.Errorf("launches %d, LaunchedKeys %v, want the reopened key relaunched once", n, s.LaunchedKeys)
		}
	})
}

// A held key is released the moment an authorized actor resolves it: the next
// tick moves it to addressed, empties ActorHeldKeys and the status returns to
// running.
func TestActor_HeldKeyIsReleasedWhenAnAuthorizedActorResolvesIt(t *testing.T) {
	s := actorState("comment:5")
	s.Status = "needs-input"
	s.ActorHeldKeys = map[string]string{"comment:5": defaultAutomationLogin}
	actorTick(t, &s, actorTickIn{thread: resolvedThreadBy(5, "reviewer", "reviewer")})

	requireActorAddressed(t, s, "comment:5")
	if s.Status != "running" {
		t.Errorf("Status = %q, want running once nothing is held", s.Status)
	}
}

// ActorHeldKeys only ever names pending keys: an entry for a key that is not
// pending (a stale entry) is pruned every tick.
func TestActor_HeldKeysAreCappedToPendingKeys(t *testing.T) {
	s := actorState()
	s.ActorHeldKeys = map[string]string{"comment:9": defaultAutomationLogin}
	actorTick(t, &s, actorTickIn{})

	if len(s.ActorHeldKeys) != 0 {
		t.Errorf("ActorHeldKeys = %#v, want the non-pending entry pruned", s.ActorHeldKeys)
	}
}

// Edge 45: a resolved thread with `resolvedBy: null` (a deleted account) holds under
// the actor reason with the detail `resolver unknown`, recording "" as the actor.
func TestActor_Edge45_NullResolverIsHeldAsUnknown(t *testing.T) {
	s := actorState("comment:5")
	actorTick(t, &s, actorTickIn{thread: threadsResponse(actorThreadNode(true, "", threadComment(5, "reviewer"))), labels: actorLabelsOK})

	requireActorHeld(t, s, "comment:5", "")
	if !strings.Contains(s.AutomergeDetail, "resolver unknown") {
		t.Errorf("AutomergeDetail = %q, want the detail `resolver unknown`", s.AutomergeDetail)
	}
}

// Edge 46: a DISMISSED review whose dismissal actor cannot be established -- no
// matching event in a complete timeline, an event with a null actor, or several
// events naming different actors -- holds with the detail `dismissal actor unknown`.
func TestActor_Edge46_DismissedReviewWithAnUnknownDismissalActorIsHeld(t *testing.T) {
	for _, tc := range []struct {
		name string
		page string
	}{
		{"no event at all", dismissalPage(false, "")},
		{"only events for other reviews", dismissalPage(false, "", dismissalEvent(99, "alice"))},
		{"a null actor", dismissalPage(false, "", dismissalEvent(10, ""))},
		{"conflicting events for the same review", dismissalPage(false, "", dismissalEvent(10, "alice"), dismissalEvent(10, "maintainer"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			servePermission(t, "maintainer", "write")
			serveDismissals(t, tc.page)
			s := actorState("review:10")
			actorTick(t, &s, actorTickIn{reviews: jsonArray(actorReview(10, "DISMISSED", actorT2, "alice")), labels: actorLabelsOK})

			requireActorHeld(t, s, "review:10", "")
			if !strings.Contains(s.AutomergeDetail, "dismissal actor unknown") {
				t.Errorf("AutomergeDetail = %q, want the detail `dismissal actor unknown`", s.AutomergeDetail)
			}
		})
	}
}

// Edge 47: an actor that fails githubLoginPattern (a GitHub App or `[bot]` login) is
// denied without any collaborator-permission call and the key goes to ActorHeldKeys.
func TestActor_Edge47_BotActorIsDeniedWithoutAPermissionLookup(t *testing.T) {
	t.Run("a bot dismisses the review", func(t *testing.T) {
		serveDismissals(t, dismissalPage(false, "", dismissalEvent(10, "ci-helper[bot]")))
		s := actorState("review:10")
		actorTick(t, &s, actorTickIn{reviews: jsonArray(actorReview(10, "DISMISSED", actorT2, "alice")), labels: actorLabelsOK})

		requireActorHeld(t, s, "review:10", "ci-helper[bot]")
		if n := permissionReadTotal(); n != 0 {
			t.Errorf("collaborator-permission reads = %d (%v), want 0 for a login that fails the pattern", n, permissionReads)
		}
	})
	t.Run("a bot resolves the thread", func(t *testing.T) {
		s := actorState("comment:5")
		actorTick(t, &s, actorTickIn{thread: resolvedThreadBy(5, "ci-helper[bot]", "reviewer"), labels: actorLabelsOK})

		requireActorHeld(t, s, "comment:5", "ci-helper[bot]")
		if n := permissionReadTotal(); n != 0 {
			t.Errorf("collaborator-permission reads = %d (%v), want 0 for a login that fails the pattern", n, permissionReads)
		}
	})
}

// Edge 48: the maintainer's own inline comment, resolved by the maintainer (thread
// author == resolver == the automation login) is held: being the author does not
// exempt the automation login.
func TestActor_Edge48_AutomationAuthoredThreadResolvedByAutomationIsHeld(t *testing.T) {
	s := actorState("comment:5")
	actorTick(t, &s, actorTickIn{thread: resolvedThreadBy(5, defaultAutomationLogin, defaultAutomationLogin), labels: actorLabelsOK})

	requireActorHeld(t, s, "comment:5", defaultAutomationLogin)
}

// Edge 49: a `gh api user` failure, an empty login or a login that fails
// githubLoginPattern fails the whole comment/review pass closed under `review
// feedback state unreadable` / `automation identity lookup failed`. No key moves in
// either direction, and the next tick retries.
func TestActor_Edge49_AutomationIdentityLookupFailureHoldsTheWholePass(t *testing.T) {
	for _, tc := range []struct {
		name  string
		login string
		err   error
	}{
		{"gh api user fails", "", errors.New("gh: api user failed")},
		{"an empty login", "", nil},
		{"a login that fails the pattern", "not a login!", nil},
	} {
		for _, shape := range []string{"pending", "addressed"} {
			t.Run(tc.name+", key "+shape, func(t *testing.T) {
				serveAutomationLogin(t, tc.login, tc.err)
				s := actorState()
				if shape == "pending" {
					s.PendingKeys, s.LaunchedKeys = []string{"comment:5"}, []string{"comment:5"}
				} else {
					s.AddressedKeys = []string{"comment:5"}
				}
				before := s
				actorTick(t, &s, actorTickIn{thread: resolvedThreadFor(5), labels: actorLabelsOK})

				if s.AutomergeReason != reasonFeedbackUnreadable || !strings.Contains(s.AutomergeDetail, "automation identity lookup failed") {
					t.Errorf("AutomergeReason/Detail = %q/%q, want %q naming `automation identity lookup failed`", s.AutomergeReason, s.AutomergeDetail, reasonFeedbackUnreadable)
				}
				if !reflect.DeepEqual(s.PendingKeys, before.PendingKeys) || !reflect.DeepEqual(s.AddressedKeys, before.AddressedKeys) || len(s.ActorHeldKeys) != 0 {
					t.Errorf("pending/addressed/held = %v/%v/%v, want every key where it was", s.PendingKeys, s.AddressedKeys, s.ActorHeldKeys)
				}

				// The next tick retries the lookup and, now that it succeeds, resolves.
				serveAutomationLogin(t, defaultAutomationLogin, nil)
				actorTick(t, &s, actorTickIn{thread: resolvedThreadFor(5)})
				requireActorAddressed(t, s, "comment:5")
			})
		}
	}
}

// Edge 50: a permission lookup for a resolver that comes back unknown leaves that key
// where it was -- not in ActorHeldKeys -- under `review feedback state unreadable` /
// `resolution actor permission lookup failed for <key>; will retry`, and the next
// tick looks the actor up again.
func TestActor_Edge50_UnknownPermissionLeavesTheKeyWhereItWasAndRetries(t *testing.T) {
	thread := resolvedThreadBy(5, "outsider", "reviewer")
	wantDetail := "resolution actor permission lookup failed for comment:5; will retry"

	t.Run("a pending key stays pending and is looked up again", func(t *testing.T) {
		servePermissionFailure(t, "outsider")
		s := actorState("comment:5")
		actorTick(t, &s, actorTickIn{thread: thread, labels: actorLabelsOK})

		if s.AutomergeReason != reasonFeedbackUnreadable || !strings.Contains(s.AutomergeDetail, wantDetail) {
			t.Errorf("AutomergeReason/Detail = %q/%q, want %q naming %q", s.AutomergeReason, s.AutomergeDetail, reasonFeedbackUnreadable, wantDetail)
		}
		if !slices.Contains(s.PendingKeys, "comment:5") || len(s.AddressedKeys) != 0 || len(s.ActorHeldKeys) != 0 {
			t.Errorf("pending/addressed/held = %v/%v/%v, want comment:5 left pending and not held", s.PendingKeys, s.AddressedKeys, s.ActorHeldKeys)
		}
		if got := permissionReads["outsider"]; got != 1 {
			t.Errorf("permission reads for outsider = %d, want 1", got)
		}

		servePermission(t, "outsider", "write")
		delete(permissionFailing, "outsider") // servePermissionFailure's entry wins over a served value
		actorTick(t, &s, actorTickIn{thread: thread})
		requireActorAddressed(t, s, "comment:5")
		if got := permissionReads["outsider"]; got != 1 {
			t.Errorf("permission reads for outsider on the retry tick = %d, want it looked up again (1)", got)
		}
	})
	t.Run("an addressed key stays addressed", func(t *testing.T) {
		servePermissionFailure(t, "outsider")
		s := actorState()
		s.AddressedKeys = []string{"comment:5"}
		actorTick(t, &s, actorTickIn{thread: thread, labels: actorLabelsOK})

		if !slices.Equal(s.AddressedKeys, []string{"comment:5"}) || len(s.PendingKeys) != 0 || len(s.ActorHeldKeys) != 0 {
			t.Errorf("pending/addressed/held = %v/%v/%v, want comment:5 left addressed", s.PendingKeys, s.AddressedKeys, s.ActorHeldKeys)
		}
		if s.AutomergeReason != reasonFeedbackUnreadable || !strings.Contains(s.AutomergeDetail, wantDetail) {
			t.Errorf("AutomergeReason/Detail = %q/%q, want %q naming %q", s.AutomergeReason, s.AutomergeDetail, reasonFeedbackUnreadable, wantDetail)
		}
	})
	t.Run("an already-held key stays held", func(t *testing.T) {
		servePermissionFailure(t, "outsider")
		s := actorState("comment:5")
		s.ActorHeldKeys = map[string]string{"comment:5": defaultAutomationLogin}
		actorTick(t, &s, actorTickIn{thread: thread, labels: actorLabelsOK})

		if want := map[string]string{"comment:5": defaultAutomationLogin}; !reflect.DeepEqual(s.ActorHeldKeys, want) {
			t.Errorf("ActorHeldKeys = %#v, want %#v: an unknown lookup must not change a key's membership", s.ActorHeldKeys, want)
		}
	})
}

// Edge 51 (and the timeline half of the identity rule): a dismissal timeline read that
// hits its page cap with hasNextPage still true holds under `review feedback state
// truncated`, a failed read under `review feedback state unreadable`; either way no key
// moves in either direction.
func TestActor_Edge51_UnreadableOrTruncatedDismissalTimelineHoldsTheWholePass(t *testing.T) {
	pending := func() State {
		s := actorState("review:10", "comment:5")
		return s
	}
	in := actorTickIn{
		reviews: jsonArray(actorReview(10, "DISMISSED", actorT2, "alice")),
		thread:  resolvedThreadFor(5), labels: actorLabelsOK,
	}
	t.Run("hasNextPage still true at the page cap", func(t *testing.T) {
		pages := make([]string, maxThreadPages)
		for i := range pages {
			pages[i] = dismissalPage(true, fmt.Sprintf("C%d", i), dismissalEvent(99, "alice"))
		}
		serveDismissals(t, pages...)
		s := pending()
		actorTick(t, &s, in)

		if s.AutomergeReason != reasonFeedbackTruncated {
			t.Errorf("AutomergeReason = %q, want %q", s.AutomergeReason, reasonFeedbackTruncated)
		}
		if dismissalReads != maxThreadPages {
			t.Errorf("dismissal timeline reads = %d, want exactly maxThreadPages (%d)", dismissalReads, maxThreadPages)
		}
		if !slices.Equal(s.PendingKeys, []string{"review:10", "comment:5"}) || len(s.AddressedKeys) != 0 || len(s.ActorHeldKeys) != 0 {
			t.Errorf("pending/addressed/held = %v/%v/%v, want every key where it was", s.PendingKeys, s.AddressedKeys, s.ActorHeldKeys)
		}
	})
	t.Run("the timeline read fails", func(t *testing.T) {
		serveDismissalFailure(t, errors.New("gh: timeline failed"))
		s := pending()
		actorTick(t, &s, in)

		if s.AutomergeReason != reasonFeedbackUnreadable {
			t.Errorf("AutomergeReason = %q, want %q", s.AutomergeReason, reasonFeedbackUnreadable)
		}
		if !slices.Equal(s.PendingKeys, []string{"review:10", "comment:5"}) || len(s.AddressedKeys) != 0 || len(s.ActorHeldKeys) != 0 {
			t.Errorf("pending/addressed/held = %v/%v/%v, want every key where it was", s.PendingKeys, s.AddressedKeys, s.ActorHeldKeys)
		}
	})
}

// Edge 52: an attested key whose thread GitHub later reports isResolved:false drops its
// attestation and returns to pending through the existing reopen path. A later
// re-resolution by the automation login then holds it again in ActorHeldKeys.
func TestActor_Edge52_ReopenedAttestedKeyDropsItsAttestationAndIsHeldAgainOnReResolution(t *testing.T) {
	s := actorState()
	s.AddressedKeys = []string{"comment:5"}
	s.ActorAttestations = map[string]actorAttestation{"comment:5": {Actor: defaultAutomationLogin, AttestedAt: time.Unix(1_700_000_000, 0).UTC(), Source: "human-cli"}}

	// Tick 1: GitHub reports the thread unresolved.
	actorTick(t, &s, actorTickIn{comments: reopenedComment5, thread: unresolvedThreadFor(5), labels: actorLabelsOK})
	if !slices.Contains(s.PendingKeys, "comment:5") || len(s.AddressedKeys) != 0 {
		t.Fatalf("tick 1: pending/addressed = %v/%v, want comment:5 back in pending", s.PendingKeys, s.AddressedKeys)
	}
	if len(s.ActorAttestations) != 0 {
		t.Fatalf("tick 1: ActorAttestations = %#v, want the attestation dropped", s.ActorAttestations)
	}

	// Tick 2: the automation login re-resolves it; the dropped attestation no longer vouches.
	actorTick(t, &s, actorTickIn{comments: reopenedComment5, thread: resolvedThreadBy(5, defaultAutomationLogin, "reviewer"), labels: actorLabelsOK})
	requireActorHeld(t, s, "comment:5", defaultAutomationLogin)
}

// Edge 53 and the attestation lifetime: an attestation for the actor GitHub still
// reports accepts the key and is NOT consumed (an addressed key is re-checked every
// tick); one for a different actor does not vouch, so the key is re-evaluated under
// the actor rule.
func TestActor_Edge53_AttestationVouchesOnlyForTheActorItRecorded(t *testing.T) {
	attest := func(actor string) map[string]actorAttestation {
		return map[string]actorAttestation{"comment:5": {Actor: actor, AttestedAt: time.Unix(1_700_000_000, 0).UTC(), Source: "human-cli"}}
	}
	t.Run("a matching attestation accepts the automation login's resolution and is kept", func(t *testing.T) {
		s := actorState("comment:5")
		s.ActorAttestations = attest(defaultAutomationLogin)
		actorTick(t, &s, actorTickIn{thread: resolvedThreadBy(5, defaultAutomationLogin, "reviewer")})

		requireActorAddressed(t, s, "comment:5")
		if !reflect.DeepEqual(s.ActorAttestations, attest(defaultAutomationLogin)) {
			t.Errorf("ActorAttestations = %#v, want the attestation kept after it accepted the key", s.ActorAttestations)
		}
		// The next tick re-checks the addressed key and keeps it addressed.
		actorTick(t, &s, actorTickIn{thread: resolvedThreadBy(5, defaultAutomationLogin, "reviewer")})
		requireActorAddressed(t, s, "comment:5")
	})
	t.Run("an attestation for another actor does not vouch for the automation login", func(t *testing.T) {
		s := actorState("comment:5")
		s.ActorAttestations = attest("maintainer")
		actorTick(t, &s, actorTickIn{thread: resolvedThreadBy(5, defaultAutomationLogin, "reviewer"), labels: actorLabelsOK})

		requireActorHeld(t, s, "comment:5", defaultAutomationLogin)
	})
	t.Run("an attestation for another actor does not vouch for a login without write access", func(t *testing.T) {
		servePermission(t, "outsider", "read")
		s := actorState("comment:5")
		s.ActorAttestations = attest(defaultAutomationLogin)
		actorTick(t, &s, actorTickIn{thread: resolvedThreadBy(5, "outsider", "reviewer"), labels: actorLabelsOK})

		requireActorHeld(t, s, "comment:5", "outsider")
	})
}

// Edge 54: a state with only discussion keys makes no `gh api user`, no dismissal
// timeline and no collaborator-permission call in a tick.
func TestActor_Edge54_DiscussionOnlyStateMakesNoActorLookups(t *testing.T) {
	s := actorState("discussion:11")
	calls := actorTick(t, &s, actorTickIn{})

	if automationLoginReads != 0 || dismissalReads != 0 || permissionReadTotal() != 0 {
		t.Errorf("api user / timeline / permission reads = %d/%d/%d, want none", automationLoginReads, dismissalReads, permissionReadTotal())
	}
	for _, c := range calls {
		if strings.Contains(strings.Join(c, " "), "collaborators") {
			t.Errorf("unexpected collaborator call %v", c)
		}
	}
}

// Edge 55: a tick in which no comment:/review: key would resolve or stay resolved
// makes no `gh api user` call (and no timeline read).
func TestActor_Edge55_NoResolvingKeyMeansNoIdentityLookup(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(s *State)
		in    actorTickIn
	}{
		{"a pending comment on an unresolved thread", func(s *State) {},
			actorTickIn{thread: unresolvedThreadFor(5), labels: actorLabelsOK}},
		{"a pending review still the reviewer's latest", func(s *State) { s.PendingKeys, s.LaunchedKeys = []string{"review:10"}, []string{"review:10"} },
			actorTickIn{reviews: jsonArray(actorReview(10, "CHANGES_REQUESTED", actorT1, "alice")), labels: actorLabelsOK}},
		{"a pending comment GitHub no longer reports", func(s *State) {},
			actorTickIn{thread: threadsResponse(actorThreadNode(true, "reviewer", threadComment(999, "reviewer"))), labels: actorLabelsOK}},
		{"an addressed comment reopened", func(s *State) { s.PendingKeys, s.LaunchedKeys, s.AddressedKeys = nil, nil, []string{"comment:5"} },
			actorTickIn{comments: reopenedComment5, thread: unresolvedThreadFor(5), labels: actorLabelsOK}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := actorState("comment:5")
			tc.setup(&s)
			actorTick(t, &s, tc.in)

			if automationLoginReads != 0 || dismissalReads != 0 {
				t.Errorf("api user / timeline reads = %d/%d, want none: no key would resolve or stay resolved", automationLoginReads, dismissalReads)
			}
		})
	}
}

// Edge 56: a review key superseded by the same reviewer's later CHANGES_REQUESTED
// review stays pending, and no actor lookup (identity, timeline, permission) runs.
func TestActor_Edge56_SupersededByAnotherChangesRequestedMakesNoActorLookup(t *testing.T) {
	s := actorState("review:10")
	actorTick(t, &s, actorTickIn{
		reviews: jsonArray(actorReview(10, "CHANGES_REQUESTED", actorT1, "alice"), actorReview(12, "CHANGES_REQUESTED", actorT2, "alice")),
		labels:  actorLabelsOK,
	})

	if !slices.Contains(s.PendingKeys, "review:10") || len(s.AddressedKeys) != 0 || len(s.ActorHeldKeys) != 0 {
		t.Errorf("pending/addressed/held = %v/%v/%v, want review:10 still pending and not held", s.PendingKeys, s.AddressedKeys, s.ActorHeldKeys)
	}
	if automationLoginReads != 0 || dismissalReads != 0 || permissionReadTotal() != 0 {
		t.Errorf("api user / timeline / permission reads = %d/%d/%d, want none", automationLoginReads, dismissalReads, permissionReadTotal())
	}
}

// TestTickNewFeedbackAfterRepairTrackedIndependently is AC 4: a brand-new
// comment arriving while an older comment is still unresolved gets its own
// independent key and does not clear (or get merged with) the older one.
func TestTickNewFeedbackAfterRepairTrackedIndependently(t *testing.T) {
	var calls [][]string
	pr := `{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":"new-sha","closingIssuesReferences":[],"url":"https://example/pr/42"}`
	newComment := `[{"id":9,"updated_at":"2026-01-03T00:00:00Z","user":{"login":"reviewer"}}]`
	bothUnresolved := `{"data":{"repository":{"pullRequest":{"reviewThreads":{"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[{"isResolved":false,"comments":{"totalCount":1,"nodes":[{"databaseId":5}]}},{"isResolved":false,"comments":{"totalCount":1,"nodes":[{"databaseId":9}]}}]}}}}}`
	withCommands(t, []string{pr, `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`, newComment, `[]`, bothUnresolved}, &calls)
	s := State{
		PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60,
		LastHeadSHA:      "old-sha",
		LastCommentAt:    "2026-01-01T00:00:00Z",
		PendingKeys:      []string{"comment:5"},
		PendingCommentAt: "2026-01-01T00:00:00Z",
		PendingHeadSHA:   "old-sha",
		LaunchSession:    "work",
	}
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(s.PendingKeys, []string{"comment:5", "comment:9"}) {
		t.Fatalf("PendingKeys = %v, want [comment:5 comment:9]: the new comment must be tracked independently, not merged with or clearing the old one", s.PendingKeys)
	}
}

// TestTickDoesNotRelaunchAddressReviewForStillPendingFeedback pins that the
// pre-existing launch-dedup discipline survives #850's changes: a comment
// that is already pending and still unresolved must not trigger a second
// address-review launch on a later tick.
func TestTickDoesNotRelaunchAddressReviewForStillPendingFeedback(t *testing.T) {
	pr := `{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":"new-sha","closingIssuesReferences":[],"url":"https://example/pr/42"}`
	comments := `[{"id":5,"updated_at":"2026-01-01T00:00:00Z","user":{"login":"reviewer"}}]`

	var calls [][]string
	withCommands(t, []string{pr, `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`, comments, `[]`, unresolvedThreadFor(5)}, &calls)
	s := State{PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60, LaunchSession: "work"}
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}
	launches := 0
	for _, c := range calls {
		if len(c) > 3 && c[1] == "run" && c[2] == "babysit-review" {
			launches++
		}
	}
	if launches != 1 {
		t.Fatalf("first tick: address-review launches = %d, want exactly 1", launches)
	}

	calls = nil
	withCommands(t, []string{pr, `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`, comments, `[]`, unresolvedThreadFor(5)}, &calls)
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}
	for _, c := range calls {
		if len(c) > 3 && c[1] == "run" && c[2] == "babysit-review" {
			t.Fatalf("second tick: address-review must not relaunch for a comment that is already pending and still unresolved: %#v", calls)
		}
	}
	if !reflect.DeepEqual(s.PendingKeys, []string{"comment:5"}) {
		t.Fatalf("PendingKeys = %v, want [comment:5] still pending after the second tick", s.PendingKeys)
	}
}

// -- #885: reopen/launch-dedup/restart at the tick boundary -------------------
//
// TestPendingFeedbackSurvivesRestart (AC 6: a save/load round trip with
// SchemaVersion 1 and pre-existing PendingKeys, then a tick, proving the hold
// reproduces purely from persisted state) is superseded by the schema-
// migration tests below: TestLoadMigratesSchema1SeedsLaunchedKeysFromPendingKeys
// pins the same SchemaVersion-1-round-trip case (now asserting the migrated
// SchemaVersion 2 and the seeded LaunchedKeys, since a legacy SchemaVersion-1
// state no longer round-trips as 1 -- load() always migrates it), and
// TestTickAfterSchemaMigrationDoesNotRelaunchAlreadyPendingKey below carries
// forward its "the hold reproduces purely from persisted state" tick-level
// assertion.

// countAddressReviewLaunches counts how many recorded calls are a `cenci run
// address-review` launch -- shared by every reopen/dedup test below.
func countAddressReviewLaunches(calls [][]string) int {
	n := 0
	for _, c := range calls {
		if len(c) > 3 && c[1] == "run" && c[2] == "babysit-review" {
			n++
		}
	}
	return n
}

// reopenedComment5 is the inline comment page the reopen tests serve: comment 5
// by the write-access reviewer. #1539 looks up every launched key's author, and a
// key whose comment is missing from the read has no author and is held.
const reopenedComment5 = `[{"id":5,"updated_at":"2026-01-01T00:00:00Z","user":{"login":"reviewer"}}]`

// TestTickReopensAddressedKeyAndDedupsLaunchAcrossTicks is AC 1/AC 2/Decision
// 3: a previously-addressed key whose thread GitHub now reports unresolved
// moves back to PendingKeys and fires exactly one address-review launch for
// the new episode; two further ticks with the thread still unresolved fire
// no additional launch, proving the dedup persists beyond a single
// subsequent tick.
func TestTickReopensAddressedKeyAndDedupsLaunchAcrossTicks(t *testing.T) {
	pr := `{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":"sha1","closingIssuesReferences":[],"url":"https://example/pr/42"}`
	s := State{
		PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60,
		LastHeadSHA:   "sha1",
		AddressedKeys: []string{"comment:5"},
		LaunchSession: "work",
	}

	// Tick 1: the reopen transition itself -- launches exactly once.
	var calls1 [][]string
	withCommands(t, []string{pr, `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`, reopenedComment5, `[]`, unresolvedThreadFor(5)}, &calls1)
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(s.PendingKeys, []string{"comment:5"}) {
		t.Fatalf("tick 1: PendingKeys = %v, want [comment:5]: the reopened key must move back to pending", s.PendingKeys)
	}
	if len(s.AddressedKeys) != 0 {
		t.Fatalf("tick 1: AddressedKeys = %v, want empty", s.AddressedKeys)
	}
	if !reflect.DeepEqual(s.LaunchedKeys, []string{"comment:5"}) {
		t.Fatalf("tick 1: LaunchedKeys = %v, want [comment:5]", s.LaunchedKeys)
	}
	if n := countAddressReviewLaunches(calls1); n != 1 {
		t.Fatalf("tick 1: address-review launches = %d, want exactly 1", n)
	}

	// Tick 2: still unresolved -- no relaunch for the same episode.
	var calls2 [][]string
	withCommands(t, []string{pr, `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`, reopenedComment5, `[]`, unresolvedThreadFor(5)}, &calls2)
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}
	if n := countAddressReviewLaunches(calls2); n != 0 {
		t.Fatalf("tick 2: address-review must not relaunch for the same still-unresolved episode: %#v", calls2)
	}
	if !reflect.DeepEqual(s.PendingKeys, []string{"comment:5"}) {
		t.Fatalf("tick 2: PendingKeys = %v, want unchanged [comment:5]", s.PendingKeys)
	}

	// Tick 3: still unresolved -- still no relaunch, proving the dedup
	// persists across more than one subsequent tick.
	var calls3 [][]string
	withCommands(t, []string{pr, `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`, reopenedComment5, `[]`, unresolvedThreadFor(5)}, &calls3)
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}
	if n := countAddressReviewLaunches(calls3); n != 0 {
		t.Fatalf("tick 3: address-review must not relaunch: %#v", calls3)
	}
}

// TestTickReopenLaunchFailureRetriesNextTickAndPreservesReopenState is the
// Test Strategy's "launch failure on a reopened key" case: the reopen is
// still recorded into PendingKeys (and out of AddressedKeys) even though the
// address-review launch itself fails -- "merge safety must not depend on
// launch success" (Decision 3) -- LaunchedKeys stays unmarked so the very
// next tick retries the launch.
func TestTickReopenLaunchFailureRetriesNextTickAndPreservesReopenState(t *testing.T) {
	pr := `{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":"sha1","closingIssuesReferences":[],"url":"https://example/pr/42"}`
	s := State{
		PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60,
		LastHeadSHA:   "sha1",
		AddressedKeys: []string{"comment:5"},
		LaunchSession: "work",
	}

	responses := []string{pr, `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`, reopenedComment5, `[]`, unresolvedThreadFor(5)}
	var calls [][]string
	originalCommand := command
	originalExecGh := execGh
	i := 0
	execGh = func(args ...string) (string, string, error) {
		if out, err, ok := ghPathAnswer(args); ok {
			return out, "", err
		}
		calls = append(calls, append([]string{"gh"}, args...))
		if i >= len(responses) {
			return "", "", fmt.Errorf("unexpected command: %s", strings.Join(args, " "))
		}
		out := responses[i]
		i++
		return out, "", nil
	}
	command = func(name string, args ...string) ([]byte, error) {
		calls = append(calls, append([]string{name}, args...))
		return []byte("boom"), errors.New("exit status 1")
	}
	// #975: a stubbed tmuxHasSession is required so the review
	// launch attempt below reaches the command() self-exec (and fails
	// there, as intended) rather than short-circuiting on the recorded-
	// session gate before command() is ever called.
	originalTmuxHasSession := tmuxHasSession
	tmuxHasSession = func(string, string) (bool, error) { return true, nil }
	t.Cleanup(func() {
		command = originalCommand
		execGh = originalExecGh
		tmuxHasSession = originalTmuxHasSession
	})

	if _, _, err := tick(&s); err == nil {
		t.Fatal("tick: err = nil, want the address-review launch failure for the reopened key to surface as a tick error")
	}
	if !reflect.DeepEqual(s.PendingKeys, []string{"comment:5"}) {
		t.Fatalf("PendingKeys = %v, want [comment:5]: merge safety must record the reopen even though the launch failed", s.PendingKeys)
	}
	if len(s.AddressedKeys) != 0 {
		t.Fatalf("AddressedKeys = %v, want empty: the reopened key must leave AddressedKeys regardless of launch success", s.AddressedKeys)
	}
	if len(s.LaunchedKeys) != 0 {
		t.Fatalf("LaunchedKeys = %v, want empty: a failed launch must not mark the key as launched, so the next tick retries", s.LaunchedKeys)
	}

	// Next tick: LaunchedKeys is still empty, so PendingKeys \ LaunchedKeys
	// still contains comment:5 -- retry the launch, this time succeeding.
	var calls2 [][]string
	withCommands(t, []string{pr, `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`, reopenedComment5, `[]`, unresolvedThreadFor(5)}, &calls2)
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}
	if n := countAddressReviewLaunches(calls2); n != 1 {
		t.Fatalf("retry tick: address-review launches = %d, want exactly 1 (the retried launch for the still-undelivered episode)", n)
	}
	if !reflect.DeepEqual(s.LaunchedKeys, []string{"comment:5"}) {
		t.Fatalf("LaunchedKeys = %v, want [comment:5] after the retried launch succeeds", s.LaunchedKeys)
	}
}

// TestLoadMigratesSchema1SeedsLaunchedKeysFromPendingKeys is AC 6's restart
// case: a legacy schema-1 state file (no LaunchedKeys field at all) must
// have LaunchedKeys seeded from its existing PendingKeys on load, and
// SchemaVersion bumped to 2 -- so upgrading a supervisor with in-flight
// feedback does not fire one spurious address-review launch for work that
// was already dispatched under the old schema.
func TestLoadMigratesSchema1SeedsLaunchedKeysFromPendingKeys(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	saved := State{
		SchemaVersion: 1,
		PR:            "42",
		Repo:          "o/r",
		PendingKeys:   []string{"comment:5", "review:10"},
	}
	if err := save(path, saved); err != nil {
		t.Fatal(err)
	}
	got := load(path)
	if got.SchemaVersion != 2 {
		t.Fatalf("SchemaVersion = %d, want migrated to 2", got.SchemaVersion)
	}
	if !reflect.DeepEqual(got.LaunchedKeys, []string{"comment:5", "review:10"}) {
		t.Fatalf("LaunchedKeys = %v, want seeded from PendingKeys %v so upgrading mid-episode does not fire a spurious relaunch", got.LaunchedKeys, saved.PendingKeys)
	}
}

// TestTickAfterSchemaMigrationDoesNotRelaunchAlreadyPendingKey is the
// tick-level continuation of the schema-1 migration: immediately after a
// legacy restart, a tick observing the same still-unresolved pending key
// must not fire a spurious address-review launch, and the hold itself must
// reproduce purely from persisted state (formerly
// TestPendingFeedbackSurvivesRestart's assertion, folded in here since both
// exercise the exact same schema-1-restart-then-tick shape).
func TestTickAfterSchemaMigrationDoesNotRelaunchAlreadyPendingKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	saved := State{
		SchemaVersion:       1,
		PR:                  "42",
		Repo:                "o/r",
		Agent:               "codex",
		IntervalSeconds:     60,
		CurrentDelaySeconds: 60,
		LastHeadSHA:         "sha1",
		PendingKeys:         []string{"comment:5"},
		PendingCommentAt:    "2026-01-01T00:00:00Z",
		PendingHeadSHA:      "sha1",
	}
	if err := save(path, saved); err != nil {
		t.Fatal(err)
	}
	restarted := load(path)
	if !reflect.DeepEqual(restarted.LaunchedKeys, []string{"comment:5"}) {
		t.Fatalf("test setup: restarted.LaunchedKeys = %v, want [comment:5] seeded by the migration", restarted.LaunchedKeys)
	}

	pr := `{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":"sha1","closingIssuesReferences":[],"url":"https://example/pr/42"}`
	var calls [][]string
	withCommands(t, []string{pr, `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`, `[]`, `[]`, unresolvedThreadFor(5)}, &calls)
	if _, _, err := tick(&restarted); err != nil {
		t.Fatal(err)
	}
	if n := countAddressReviewLaunches(calls); n != 0 {
		t.Fatalf("a legacy schema-1 restart migrating PendingKeys into LaunchedKeys must not fire a spurious relaunch on the very next tick: %#v", calls)
	}
	if !reflect.DeepEqual(restarted.PendingKeys, []string{"comment:5"}) {
		t.Fatalf("PendingKeys = %v, want the hold to reproduce from persisted state alone: [comment:5]", restarted.PendingKeys)
	}
}

// TestSchema2StateRoundTripsReopenAndLaunchDedupMarker is AC 6's other
// restart case: a schema-2 state file mid-episode -- a reopened key already
// pending AND already launched -- must round-trip both PendingKeys and
// LaunchedKeys independently through save/load.
func TestSchema2StateRoundTripsReopenAndLaunchDedupMarker(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	want := State{
		SchemaVersion: 2,
		PR:            "42",
		Repo:          "o/r",
		PendingKeys:   []string{"comment:5"},
		LaunchedKeys:  []string{"comment:5"},
	}
	if err := save(path, want); err != nil {
		t.Fatal(err)
	}
	got := load(path)
	if got.SchemaVersion != 2 {
		t.Fatalf("SchemaVersion = %d, want 2 (unchanged, already current)", got.SchemaVersion)
	}
	if !reflect.DeepEqual(got.PendingKeys, want.PendingKeys) {
		t.Fatalf("PendingKeys = %v, want %v", got.PendingKeys, want.PendingKeys)
	}
	if !reflect.DeepEqual(got.LaunchedKeys, want.LaunchedKeys) {
		t.Fatalf("LaunchedKeys = %v, want %v: the launch-dedup marker must survive a restart independent of the reopen itself", got.LaunchedKeys, want.LaunchedKeys)
	}
}

// TestTickAfterSchema2RestartDoesNotRelaunchAlreadyLaunchedReopen is the
// tick-level continuation of the schema-2 round trip: a restart carrying a
// mid-episode LaunchedKeys marker must not relaunch on the next tick, and
// the reopen itself must survive the restart unchanged.
func TestTickAfterSchema2RestartDoesNotRelaunchAlreadyLaunchedReopen(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	saved := State{
		SchemaVersion:       2,
		PR:                  "42",
		Repo:                "o/r",
		Agent:               "codex",
		IntervalSeconds:     60,
		CurrentDelaySeconds: 60,
		LastHeadSHA:         "sha1",
		PendingKeys:         []string{"comment:5"},
		LaunchedKeys:        []string{"comment:5"},
		PendingCommentAt:    "2026-01-01T00:00:00Z",
		PendingHeadSHA:      "sha1",
	}
	if err := save(path, saved); err != nil {
		t.Fatal(err)
	}
	restarted := load(path)

	pr := `{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":"sha1","closingIssuesReferences":[],"url":"https://example/pr/42"}`
	var calls [][]string
	withCommands(t, []string{pr, `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`, `[]`, `[]`, unresolvedThreadFor(5)}, &calls)
	if _, _, err := tick(&restarted); err != nil {
		t.Fatal(err)
	}
	if n := countAddressReviewLaunches(calls); n != 0 {
		t.Fatalf("a restart carrying a mid-episode LaunchedKeys marker must not relaunch on the next tick: %#v", calls)
	}
	if !reflect.DeepEqual(restarted.PendingKeys, []string{"comment:5"}) {
		t.Fatalf("PendingKeys = %v, want unchanged [comment:5] across the restart", restarted.PendingKeys)
	}
}

// -- #975: supervisor log file must not perturb the close guard's glob ------

// TestBlocksCloseIgnoresSupervisorLogFiles pins a #975 regression: the new
// per-repo/PR supervisor log file (auto-adopted answer #6,
// "<state-dir>/<sha256(repo)[:6]hex>-<pr>.log") lives beside the state file
// in the same state directory. BlocksClose's directory scan
// (filepath.Glob(dir, "*.json")) must keep finding and correctly
// classifying the real state file even with an unrelated ".log" sibling
// present -- the log file must never be mistaken for state, and must never
// cause the real state file to be skipped.
func TestBlocksCloseIgnoresSupervisorLogFiles(t *testing.T) {
	stubProcessOwned(t, true)
	dir := t.TempDir()
	writeGuardState(t, dir, State{PR: "790", RepoRoot: "/repo/root", ClosingIssues: []int{782}, CIStatus: "failing", PID: 4242, Status: "running"})
	if err := os.WriteFile(filepath.Join(dir, "aabbcc-790.log"), []byte("supervisor stdout/stderr\n"), 0600); err != nil {
		t.Fatal(err)
	}

	blocks, reason := BlocksClose("782", "/repo/root", dir)
	if !blocks {
		t.Fatal("BlocksClose = false, want the real state file still found alongside its .log sibling")
	}
	if !strings.Contains(reason, "#790") {
		t.Errorf("reason = %q, want it to name PR #790", reason)
	}
}

// -- #1300: BlocksCloseStrict, the fail-closed variant for worktree reclaim --

// blockingGuardState is a live, failing-CI supervisor of PR 790 that closes
// ticket 782 -- it blocks under stubProcessOwned(t, true).
func blockingGuardState() State {
	return State{PR: "790", RepoRoot: "/repo/root", ClosingIssues: []int{782}, CIStatus: "failing", PID: 4242, Status: "running"}
}

// skipAsRoot skips a test that relies on file mode 000 stopping a read: root
// ignores permission bits.
func skipAsRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root ignores file permissions, so mode 000 does not make anything unreadable")
	}
}

// writeStrictFile writes name in dir with the given content and mode, and
// restores a readable mode on cleanup so t.TempDir can remove it.
func writeStrictFile(t *testing.T, dir, name, content string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0600) })
	return path
}

// stateFailure is one way the babysit state cannot be read; setup builds it and
// returns the state-dir override to pass ("" = the standard location) plus the
// text an error naming the cause must contain.
type stateFailure struct {
	name   string
	root   bool // runs as root too; false relies on mode 000 and is skipped as root
	setup  func(t *testing.T) (override, wantInErr string)
	wantAC string
}

func stateFailures() []stateFailure {
	return []stateFailure{
		{name: "the state directory cannot be resolved", root: true, wantAC: "a", setup: func(t *testing.T) (string, string) {
			t.Setenv("HOME", "")
			t.Setenv("XDG_STATE_HOME", "")
			return "", ""
		}},
		{name: "the state directory cannot be listed", root: false, wantAC: "b", setup: func(t *testing.T) (string, string) {
			dir := filepath.Join(t.TempDir(), "state")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			writeGuardState(t, dir, blockingGuardState())
			if err := os.Chmod(dir, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
			return dir, dir
		}},
		{name: "a state file cannot be read", root: false, wantAC: "c", setup: func(t *testing.T) (string, string) {
			dir := t.TempDir()
			return dir, writeStrictFile(t, dir, "locked.json", "{}", 0)
		}},
		{name: "a state entry is a directory", root: true, wantAC: "c", setup: func(t *testing.T) (string, string) {
			dir := t.TempDir()
			path := filepath.Join(dir, "x.json")
			if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
			return dir, path
		}},
		{name: "a state file is corrupt JSON", root: true, wantAC: "d", setup: func(t *testing.T) (string, string) {
			dir := t.TempDir()
			return dir, writeStrictFile(t, dir, "corrupt.json", "{not json", 0600)
		}},
	}
}

// Each way the state cannot be read is an error with nothing blocked -- the
// caller must keep the worktree rather than read "not armed".
func TestBlocksCloseStrict_ReportsEveryStateReadFailure(t *testing.T) {
	for _, f := range stateFailures() {
		t.Run(f.name, func(t *testing.T) {
			if !f.root {
				skipAsRoot(t)
			}
			stubProcessOwned(t, true)
			override, wantInErr := f.setup(t)

			blocked, reason, err := BlocksCloseStrict("782", "/repo/root", override)

			if err == nil {
				t.Fatalf("BlocksCloseStrict = %v, %q, nil; want an error (AC %s)", blocked, reason, f.wantAC)
			}
			if blocked || reason != "" {
				t.Errorf("BlocksCloseStrict = %v, %q; want nothing blocked when the state cannot be read", blocked, reason)
			}
			if wantInErr != "" && !strings.Contains(err.Error(), wantInErr) {
				t.Errorf("error %q does not name %q, so the user cannot find what to fix", err, wantInErr)
			}
		})
	}
}

// BlocksClose keeps its fail-open contract for every one of those failures: it
// is what `cenci close` and the daemon rely on never to block on an error.
func TestBlocksClose_StaysFailOpenOnEveryStateReadFailure(t *testing.T) {
	for _, f := range stateFailures() {
		t.Run(f.name, func(t *testing.T) {
			if !f.root {
				skipAsRoot(t)
			}
			stubProcessOwned(t, true)
			override, _ := f.setup(t)

			blocked, reason := BlocksClose("782", "/repo/root", override)

			if blocked || reason != "" {
				t.Errorf("BlocksClose = %v, %q; want (false, \"\") on a state read failure", blocked, reason)
			}
		})
	}
}

// A state directory that lists but cannot be searched (mode 0600) makes every Lstat
// of its files fail with EACCES. That proves nothing about a file, so it is a plain
// read error, never a refusal: BlocksClose stays fail-open (no host-wide close hold
// with a wrong "symlink or foreign owner" reason) and the strict variant's error is
// not errStateRefused.
func TestBlocksClose_AnUnsearchableStateDirectoryIsAReadErrorNotARefusal(t *testing.T) {
	skipAsRoot(t)
	stubProcessOwned(t, true)
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	writeGuardState(t, dir, blockingGuardState())
	if err := os.Chmod(dir, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0700) })

	blocked, reason := BlocksClose("782", "/repo/root", dir)
	if blocked || reason != "" {
		t.Errorf("BlocksClose = %v, %q; want (false, \"\") when the state directory cannot be searched", blocked, reason)
	}

	blocked, reason, err := BlocksCloseStrict("782", "/repo/root", dir)
	if err == nil {
		t.Fatalf("BlocksCloseStrict = %v, %q, nil; want a read error", blocked, reason)
	}
	if errors.Is(err, errStateRefused) {
		t.Errorf("BlocksCloseStrict error %q wraps errStateRefused; an Lstat failure is not a refusal", err)
	}
}

func TestBlocksCloseStrict_MissingStateDirectoryMeansNothingIsArmed(t *testing.T) {
	stubProcessOwned(t, true)

	blocked, reason, err := BlocksCloseStrict("782", "/repo/root", filepath.Join(t.TempDir(), "never-created"))

	if blocked || reason != "" || err != nil {
		t.Errorf("BlocksCloseStrict = %v, %q, %v; want (false, \"\", nil)", blocked, reason, err)
	}
}

func TestBlocksCloseStrict_NonNumericTicketIsAnError(t *testing.T) {
	stubProcessOwned(t, true)
	dir := t.TempDir()
	writeGuardState(t, dir, blockingGuardState())

	blocked, _, err := BlocksCloseStrict("add-dark-mode", "/repo/root", dir)

	if err == nil || blocked {
		t.Errorf("BlocksCloseStrict = %v, %v; want an error and nothing blocked", blocked, err)
	}
}

// With every entry readable it answers exactly as BlocksClose does.
func TestBlocksCloseStrict_HealthyStateAnswersWithoutAnError(t *testing.T) {
	stubProcessOwned(t, true)
	dir := t.TempDir()
	writeGuardState(t, dir, blockingGuardState())

	blocked, reason, err := BlocksCloseStrict("782", "/repo/root", dir)
	if err != nil || !blocked || !strings.Contains(reason, "#790") {
		t.Errorf("BlocksCloseStrict(782) = %v, %q, %v; want (true, a reason naming #790, nil)", blocked, reason, err)
	}
	blocked, reason, err = BlocksCloseStrict("999", "/repo/root", dir)
	if err != nil || blocked || reason != "" {
		t.Errorf("BlocksCloseStrict(999) = %v, %q, %v; want (false, \"\", nil)", blocked, reason, err)
	}
}

// A supervisor that blocks the ticket wins over an unreadable or corrupt entry
// beside it, wherever in the sorted listing the bad entry falls.
func TestBlocksCloseStrict_ABlockingMatchOutranksReadErrors(t *testing.T) {
	tests := []struct {
		name  string
		root  bool
		plant func(t *testing.T, dir string)
	}{
		{name: "corrupt entries on both sides", root: true, plant: func(t *testing.T, dir string) {
			writeStrictFile(t, dir, "aaa-corrupt.json", "{not json", 0600)
			writeStrictFile(t, dir, "zzz-corrupt.json", "{not json", 0600)
		}},
		{name: "directory entries on both sides", root: true, plant: func(t *testing.T, dir string) {
			for _, name := range []string{"aaa.json", "zzz.json"} {
				if err := os.Mkdir(filepath.Join(dir, name), 0700); err != nil {
					t.Fatal(err)
				}
			}
		}},
		{name: "unreadable entries on both sides", root: false, plant: func(t *testing.T, dir string) {
			writeStrictFile(t, dir, "aaa-locked.json", "{}", 0)
			writeStrictFile(t, dir, "zzz-locked.json", "{}", 0)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !tt.root {
				skipAsRoot(t)
			}
			stubProcessOwned(t, true)
			dir := t.TempDir()
			tt.plant(t, dir)
			writeGuardState(t, dir, blockingGuardState())

			blocked, reason, err := BlocksCloseStrict("782", "/repo/root", dir)

			if err != nil || !blocked || !strings.Contains(reason, "#790") {
				t.Errorf("BlocksCloseStrict = %v, %q, %v; want (true, a reason naming #790, nil)", blocked, reason, err)
			}
		})
	}
}

// Files that are not state are not read errors; a symlink named like a state file is
// (#1934): the state reader refuses it rather than follow it, so a dangling one is no
// longer read as a file a Stop just removed, and the worktree is kept.
func TestBlocksCloseStrict_IgnoresEntriesThatAreNotState(t *testing.T) {
	tests := []struct {
		name    string
		plant   func(t *testing.T, dir string)
		wantErr string // "" is no error alone
	}{
		{name: "supervisor log and temp siblings", plant: func(t *testing.T, dir string) {
			writeStrictFile(t, dir, "aabbcc-790.log", "supervisor output\n", 0600)
			writeStrictFile(t, dir, "state-790.json.tmp", "{half written", 0600)
			writeStrictFile(t, dir, "state-790.json.lock", "4242\n", 0600)
		}},
		{name: "a dangling symlink named like a state file", wantErr: "gone.json", plant: func(t *testing.T, dir string) {
			if err := os.Symlink(filepath.Join(dir, "removed-by-stop"), filepath.Join(dir, "gone.json")); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stubProcessOwned(t, true)
			dir := t.TempDir()
			tt.plant(t, dir)

			blocked, reason, err := BlocksCloseStrict("782", "/repo/root", dir)
			if blocked || reason != "" || (err != nil) != (tt.wantErr != "") || (err != nil && !strings.Contains(err.Error(), tt.wantErr)) {
				t.Errorf("alone: BlocksCloseStrict = %v, %q, %v; want (false, \"\", an error naming %q)", blocked, reason, err, tt.wantErr)
			}

			writeGuardState(t, dir, blockingGuardState())
			blocked, reason, err = BlocksCloseStrict("782", "/repo/root", dir)
			if err != nil || !blocked || !strings.Contains(reason, "#790") {
				t.Errorf("beside a blocking state: BlocksCloseStrict = %v, %q, %v; want (true, a reason naming #790, nil)", blocked, reason, err)
			}
		})
	}
}

// untrustedStatePlants are the ways #1934 makes a babysit state file untrusted. Each
// writes a valid state of o/r PR 42 recording pid, which a reader that trusted it would
// act on, in the state directory dir as the file or link the readers find and returns
// that path.
func untrustedStatePlants() map[string]func(t *testing.T, dir string, pid int) string {
	state := func(pid int) State {
		s := blockingGuardState()
		s.Repo, s.PID = "o/r", pid
		return s
	}
	chmodTo := func(mode os.FileMode) func(t *testing.T, dir string, pid int) string {
		return func(t *testing.T, dir string, pid int) string {
			path := statePath(dir, "o/r", "42")
			writeStateFile(t, path, state(pid))
			if err := os.Chmod(path, mode); err != nil {
				t.Fatal(err)
			}
			return path
		}
	}
	return map[string]func(t *testing.T, dir string, pid int) string{
		"oversized": func(t *testing.T, dir string, pid int) string {
			path := statePath(dir, "o/r", "42")
			b, err := json.Marshal(state(pid))
			if err != nil {
				t.Fatal(err)
			}
			b = append(b, bytes.Repeat([]byte(" "), maxStateBytes)...)
			if err := os.WriteFile(path, b, 0o600); err != nil {
				t.Fatal(err)
			}
			return path
		},
		"a symlink to a valid state": func(t *testing.T, dir string, pid int) string {
			target := filepath.Join(t.TempDir(), "real.json")
			writeStateFile(t, target, state(pid))
			path := statePath(dir, "o/r", "42")
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
			return path
		},
		"group-writable": chmodTo(0o620),
		"other-writable": chmodTo(0o602),
	}
}

// #1934: a state file that is oversized, a symlink or group- or other-writable is
// refused by the strict worktree guard, which keeps the worktree on every one.
func TestBlocksCloseStrict_RefusesUntrustedStateFiles(t *testing.T) {
	for name, plant := range untrustedStatePlants() {
		t.Run(name, func(t *testing.T) {
			stubProcessOwned(t, true)
			dir := t.TempDir()
			path := plant(t, dir, 4242)

			blocked, reason, err := BlocksCloseStrict("782", "/repo/root", dir)

			if blocked || reason != "" || err == nil || !strings.Contains(err.Error(), path) {
				t.Errorf("BlocksCloseStrict = %v, %q, %v; want (false, \"\", an error naming %s)", blocked, reason, err, path)
			}
		})
	}
}

// #1985: the fail-open guard holds the close for a refused state file (it may belong to
// a live supervisor, and a refused file cannot be tied to a ticket) with a path-free
// reason that says what to do; a readable blocking state is still the reason shown.
func TestBlocksClose_HoldsTheCloseForARefusedStateFileUnlessAReadableStateBlocksFirst(t *testing.T) {
	for name, plant := range untrustedStatePlants() {
		t.Run(name, func(t *testing.T) {
			stubProcessOwned(t, true)
			dir := t.TempDir()
			path := plant(t, dir, 4242)

			blocked, reason := BlocksClose("782", "/repo/root", dir)

			if !blocked {
				t.Fatalf("BlocksClose = false, %q; want true for a refused state file", reason)
			}
			for _, want := range []string{"babysit state refused", "remove it by hand"} {
				if !strings.Contains(reason, want) {
					t.Errorf("reason %q does not contain %q", reason, want)
				}
			}
			for _, leaked := range []string{dir, path} {
				if strings.Contains(reason, leaked) {
					t.Errorf("reason %q names the path %s; it must be path-free", reason, leaked)
				}
			}

			readable := blockingGuardState()
			readable.PR = "791"
			writeGuardState(t, dir, readable)
			blocked, reason = BlocksClose("782", "/repo/root", dir)
			if want := "babysit supervising PR #791, CI not green"; !blocked || reason != want {
				t.Errorf("beside a blocking state: BlocksClose = %v, %q; want (true, %q)", blocked, reason, want)
			}
		})
	}
}

// Distinguish a new merge-repair dispatch from a repeated observation.
const (
	conflictWindowOpenedMarker = "opened merge-repair"
	conflictStillOpenMarker    = "repair already dispatched"
)

// conflictingOpenPR is an OPEN PR fixture with mergeStateStatus DIRTY --
// #995's escalation-trigger predicate. mergeable CONFLICTING is paired with
// it the way real GitHub state reports it; headRefOid is parameterized so
// the dedup/re-arm tests below can control the head-SHA comparison
// explicitly.
func conflictingOpenPR(headSHA string) string {
	return fmt.Sprintf(`{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":%q,"mergeable":"CONFLICTING","mergeStateStatus":"DIRTY","url":"https://example/pr/42","closingIssuesReferences":[]}`, headSHA)
}

// cleanOpenPR is an OPEN PR fixture with mergeStateStatus CLEAN (not
// conflicting) -- #995's conflict-cleared release case needs a PR whose
// conflict has resolved since the previous tick.
func cleanOpenPR(headSHA string) string {
	return fmt.Sprintf(`{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":%q,"mergeable":"MERGEABLE","mergeStateStatus":"CLEAN","url":"https://example/pr/42","closingIssuesReferences":[]}`, headSHA)
}

// countWorkflowLaunches counts how many recorded calls are a `cenci run
// <workflow>` launch -- generalizes countAddressReviewLaunches (#885) to any
// workflow name, for #995's conflict-escalation tests below.
func countWorkflowLaunches(calls [][]string, workflow string) int {
	n := 0
	for _, c := range calls {
		if len(c) > 2 && c[1] == "run" && c[2] == workflow {
			n++
		}
	}
	return n
}

// TestPrConflictingTable pins prConflicting's fail-safe OR predicate (#995's
// Assumptions): MergeStateStatus == "DIRTY" is authoritative on its own;
// Mergeable == "CONFLICTING" only falls back to conflicting when
// MergeStateStatus is empty or "UNKNOWN" -- a narrow fail-safe, per
// watch/AGENTS.md's rule against broadening a match-miss into a silent
// catch-all. Any other non-empty, recognized status (e.g. BLOCKED) is
// authoritative and NOT conflicting -- pinned by its own regression case, as
// that rule requires.
func TestPrConflictingTable(t *testing.T) {
	for _, tc := range []struct {
		name             string
		mergeable        string
		mergeStateStatus string
		want             bool
	}{
		{"DIRTY is conflicting regardless of mergeable", "CONFLICTING", "DIRTY", true},
		{"CONFLICTING with empty mergeStateStatus falls back to conflicting", "CONFLICTING", "", true},
		{"CONFLICTING with mergeStateStatus UNKNOWN falls back to conflicting", "CONFLICTING", "UNKNOWN", true},
		{"CONFLICTING with mergeStateStatus BLOCKED is NOT conflicting (regression: a recognized non-DIRTY status is authoritative)", "CONFLICTING", "BLOCKED", false},
		{"MERGEABLE with empty mergeStateStatus is not conflicting", "MERGEABLE", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := prView{Mergeable: tc.mergeable, MergeStateStatus: tc.mergeStateStatus}
			if got := prConflicting(pr); got != tc.want {
				t.Fatalf("prConflicting(mergeable=%q, mergeStateStatus=%q) = %v, want %v", tc.mergeable, tc.mergeStateStatus, got, tc.want)
			}
		})
	}
}

// Green CI does not hide a conflict, even with automerge disabled.
func TestTickConflictingDIRTYLaunchesMergeRepairOnce(t *testing.T) {
	var calls [][]string
	withCommands(t, []string{conflictingOpenPR("abc"), `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`, `[]`, `[]`}, &calls)
	s := State{PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 300, CurrentDelaySeconds: 900, LastHeadSHA: "abc", LaunchSession: "work"}

	r, w, pipeErr := os.Pipe()
	if pipeErr != nil {
		t.Fatalf("os.Pipe: %v", pipeErr)
	}
	originalStdout := os.Stdout
	os.Stdout = w
	terminal, delay, err := tick(&s)
	_ = w.Close()
	os.Stdout = originalStdout
	out, readErr := io.ReadAll(r)
	if readErr != nil {
		t.Fatalf("read captured stdout: %v", readErr)
	}

	if err != nil || terminal {
		t.Fatalf("tick = terminal %v, err %v, want terminal false, err nil", terminal, err)
	}
	if delay != 300*time.Second || s.CurrentDelaySeconds != 300 {
		t.Fatalf("delay = %v, CurrentDelaySeconds = %d, want IntervalSeconds (300s): a conflicting tick must stay actionable, never back off", delay, s.CurrentDelaySeconds)
	}
	if s.Status != "running" {
		t.Fatalf("Status = %q, want running", s.Status)
	}
	if s.ConflictRepairSHA != "abc" {
		t.Fatalf("ConflictRepairSHA = %q, want abc", s.ConflictRepairSHA)
	}
	if n := countWorkflowLaunches(calls, "merge-repair"); n != 1 {
		t.Fatalf("merge-repair launches = %d, want exactly 1: %#v", n, calls)
	}
	stdout := string(out)
	if !strings.Contains(stdout, conflictWindowOpenedMarker) {
		t.Fatalf("tick stdout = %q, want it to contain %q", stdout, conflictWindowOpenedMarker)
	}
	if strings.Contains(stdout, conflictStillOpenMarker) {
		t.Fatalf("tick stdout = %q, want it to NOT contain the still-conflicting line %q on a first notification", stdout, conflictStillOpenMarker)
	}
	if strings.Contains(stdout, "quiet — no new actionable work") {
		t.Fatalf("tick stdout = %q, want no 'quiet' backoff line on a conflicting-but-actionable tick", stdout)
	}
}

// Repeated observations retain the normal polling interval without launching again.
func TestTickConflictSameSHAStillConflictingOpensNoSecondWindow(t *testing.T) {
	var calls [][]string
	withCommands(t, []string{conflictingOpenPR("abc"), `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`, `[]`, `[]`}, &calls)
	stubPanes(t, panesAlways(paneRowOf("42-merge-repair", false, "/repo/root")))
	s := State{
		PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 300, CurrentDelaySeconds: 900,
		LastHeadSHA: "abc", LaunchSession: "work", LaunchDir: "/repo/root",
		Status: "running", ConflictRepairSHA: "abc", ConflictFixAttempts: 1,
	}

	r, w, pipeErr := os.Pipe()
	if pipeErr != nil {
		t.Fatalf("os.Pipe: %v", pipeErr)
	}
	originalStdout := os.Stdout
	os.Stdout = w
	_, delay, err := tick(&s)
	_ = w.Close()
	os.Stdout = originalStdout
	out, readErr := io.ReadAll(r)
	if readErr != nil {
		t.Fatalf("read captured stdout: %v", readErr)
	}

	if err != nil {
		t.Fatal(err)
	}
	if delay != 300*time.Second || s.CurrentDelaySeconds != 300 {
		t.Fatalf("delay = %v, CurrentDelaySeconds = %d, want IntervalSeconds (300s): a still-conflicting tick must stay actionable", delay, s.CurrentDelaySeconds)
	}
	if n := countWorkflowLaunches(calls, "merge-repair"); n != 0 {
		t.Fatalf("merge-repair launches = %d, want 0: the same head commit must not re-open a window: %#v", n, calls)
	}
	if s.ConflictRepairSHA != "abc" || s.ConflictFixAttempts != 1 {
		t.Fatalf("dedup consumed retry budget: %+v", s)
	}
	stdout := string(out)
	if !strings.Contains(stdout, conflictStillOpenMarker) {
		t.Fatalf("tick stdout = %q, want it to contain %q", stdout, conflictStillOpenMarker)
	}
	if strings.Contains(stdout, conflictWindowOpenedMarker) {
		t.Fatalf("tick stdout = %q, want it to NOT contain the window-opened line %q: no second window opened this tick", stdout, conflictWindowOpenedMarker)
	}
	if strings.Contains(stdout, "quiet — no new actionable work") {
		t.Fatalf("tick stdout = %q, want no 'quiet' backoff line", stdout)
	}
}

// A new conflicting head can launch another repair within the episode budget.
func TestTickConflictNewHeadSHAReArmsWindow(t *testing.T) {
	var calls [][]string
	withCommands(t, []string{conflictingOpenPR("def"), `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`, `[]`, `[]`}, &calls)
	stubPanes(t, panesAlways(paneRowOf("42-merge-repair", true, "/repo/root")))
	s := State{
		PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 300, CurrentDelaySeconds: 900,
		LastHeadSHA: "abc", LaunchSession: "work",
		Status: "running", ConflictRepairSHA: "abc", ConflictFixAttempts: 1,
	}
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}
	if n := countWorkflowLaunches(calls, "merge-repair"); n != 1 {
		t.Fatalf("merge-repair launches = %d, want exactly 1: a new head commit must re-arm the window: %#v", n, calls)
	}
	if s.ConflictRepairSHA != "def" || s.ConflictFixAttempts != 2 {
		t.Fatalf("new-head repair did not advance bookkeeping: %+v", s)
	}
	if s.Status != "running" {
		t.Fatalf("Status = %q, want running", s.Status)
	}
}

// TestTickConflictClearedResetsStatusAndConflictNotifiedSHA is #995's
// Implementation Order step 4 release case: once a later tick observes the
// conflict cleared, Status resets to "running" and ConflictNotifiedSHA
// clears (watch/AGENTS.md #1079's bounded-hold convention) -- and
// supervisorLive stops treating the PID-0 supervisor as live once that
// reset lands, so BlocksClose no longer holds `cenci close` open on its
// behalf.
func TestTickConflictClearedResetsStatusAndConflictNotifiedSHA(t *testing.T) {
	var calls [][]string
	withCommands(t, []string{cleanOpenPR("def"), `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`, `[]`, `[]`}, &calls)
	s := State{
		PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 300, CurrentDelaySeconds: 900,
		LastHeadSHA: "def", LaunchSession: "work",
		Status: "needs-input", ConflictNotifiedSHA: "def", PID: 0,
	}
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}
	if s.Status != "running" {
		t.Fatalf("Status = %q, want %q: the conflict-cleared reset must land", s.Status, "running")
	}
	if s.ConflictNotifiedSHA != "" {
		t.Fatalf("ConflictNotifiedSHA = %q, want empty: cleared on release", s.ConflictNotifiedSHA)
	}
	if n := countWorkflowLaunches(calls, "babysit-attention"); n != 0 {
		t.Fatalf("babysit-attention launches = %d, want 0: a MERGEABLE PR must not escalate: %#v", n, calls)
	}
	if supervisorLive(s) {
		t.Fatal("supervisorLive = true, want false: the reset must stop holding cenci close open for a PID-0, non-arming, non-needs-input supervisor")
	}
}

// Merge repair takes precedence without consuming or resetting the CI budget.
func TestTickConflictPrecedesCIRepairAndRetryCapOnNewSHA(t *testing.T) {
	for _, tc := range []struct {
		name            string
		startFixAttempt int
		wantFixAttempts int
	}{
		{"below the retry cap", 0, 0},
		{"already at the retry cap", fixCap, fixCap},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls [][]string
			withCommands(t, []string{conflictingOpenPR("new-sha"), `[{"bucket":"fail","name":"test","state":"FAILURE"}]`, `[]`, `[]`}, &calls)
			s := State{
				PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 300, CurrentDelaySeconds: 900,
				LastHeadSHA: "old-sha", LaunchSession: "work",
				FixAttempts: tc.startFixAttempt,
			}
			_, _, err := tick(&s)
			if err != nil {
				t.Fatalf("tick: %v, want the conflict path to never return an error, even at the retry cap", err)
			}
			if n := countWorkflowLaunches(calls, "merge-repair"); n != 1 {
				t.Fatalf("merge-repair launches = %d, want exactly 1: %#v", n, calls)
			}
			if n := countWorkflowLaunches(calls, "ci-repair"); n != 0 {
				t.Fatalf("ci-repair launches = %d, want 0: a conflicting tick must never launch ci-repair: %#v", n, calls)
			}
			if s.FixAttempts != tc.wantFixAttempts {
				t.Fatalf("FixAttempts = %d, want unchanged %d", s.FixAttempts, tc.wantFixAttempts)
			}
			if s.RepairPending {
				t.Fatal("RepairPending = true without a CI repair dispatch")
			}
			if s.LastHeadSHA != "old-sha" {
				t.Fatalf("LastHeadSHA = %q, want old-sha", s.LastHeadSHA)
			}
			if s.LastRepairedSHA != "" {
				t.Fatalf("LastRepairedSHA = %q without a CI repair dispatch", s.LastRepairedSHA)
			}
			if s.ConflictRepairSHA != "new-sha" {
				t.Fatalf("ConflictRepairSHA = %q, want new-sha", s.ConflictRepairSHA)
			}
			if s.Status != "running" {
				t.Fatalf("Status = %q, want running", s.Status)
			}
		})
	}
}

// Review feedback waits so two repair workflows do not write the same branch.
func TestTickConflictDefersAddressReviewLaunch(t *testing.T) {
	var calls [][]string
	withCommands(t, []string{
		conflictingOpenPR("abc"),
		`[{"bucket":"pass","name":"test","state":"SUCCESS"}]`,
		`[{"id":7,"updated_at":"2026-01-02T00:00:00Z","user":{"login":"reviewer"}}]`,
		`[]`,
	}, &calls)
	s := State{PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 300, CurrentDelaySeconds: 900, LastHeadSHA: "abc", LaunchSession: "work"}
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}
	if n := countWorkflowLaunches(calls, "merge-repair"); n != 1 {
		t.Fatalf("merge-repair launches = %d, want exactly 1: %#v", n, calls)
	}
	if n := countAddressReviewLaunches(calls); n != 0 {
		t.Fatalf("address-review launches = %d, want zero concurrent branch writers: %#v", n, calls)
	}
}

// A failed launch remains visible and can retry without spending the repair budget.
func TestTickConflictLaunchFailureRecordsWorkflowLaunchFailedAndRetries(t *testing.T) {
	withFleetAutomergeEnabled(t, true)
	pr := conflictingOpenPR("abc")
	responses := []string{pr, `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`}
	var calls [][]string
	originalCommand := command
	originalExecGh := execGh
	i := 0
	execGh = func(args ...string) (string, string, error) {
		calls = append(calls, append([]string{"gh"}, args...))
		if i >= len(responses) {
			return "", "", fmt.Errorf("unexpected command: %s", strings.Join(args, " "))
		}
		out := responses[i]
		i++
		return out, "", nil
	}
	command = func(name string, args ...string) ([]byte, error) {
		calls = append(calls, append([]string{name}, args...))
		return []byte("boom"), errors.New("exit status 1")
	}
	originalTmuxHasSession := tmuxHasSession
	tmuxHasSession = func(string, string) (bool, error) { return true, nil }
	t.Cleanup(func() {
		command = originalCommand
		execGh = originalExecGh
		tmuxHasSession = originalTmuxHasSession
	})

	s := State{PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 300, CurrentDelaySeconds: 900, LastHeadSHA: "abc", LaunchSession: "work"}
	_, _, err := tick(&s)
	if err == nil {
		t.Fatal("tick: err = nil, want the conflict-path launch failure to surface as a tick error")
	}
	if s.CIRepairPaused || s.Status == "needs-input" {
		t.Fatalf("a failed conflict-path launch paused the supervisor: CIRepairPaused=%v Status=%q, want the conflict path to never pause it (Decision)", s.CIRepairPaused, s.Status)
	}
	if s.ConflictRepairSHA != "" || s.ConflictFixAttempts != 0 {
		t.Fatalf("failed launch consumed repair bookkeeping: %+v", s)
	}
	if s.AutomergeReason != reasonWorkflowLaunchFailed {
		t.Fatalf("AutomergeReason = %q, want %q", s.AutomergeReason, reasonWorkflowLaunchFailed)
	}

	// Next tick: command() now succeeds, so the retry launches successfully.
	var calls2 [][]string
	withCommands(t, []string{pr, `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`, `[]`, `[]`}, &calls2)
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}
	if n := countWorkflowLaunches(calls2, "merge-repair"); n != 1 {
		t.Fatalf("retry tick: merge-repair launches = %d, want exactly 1: %#v", n, calls2)
	}
	if s.ConflictRepairSHA != "abc" || s.ConflictFixAttempts != 1 {
		t.Fatalf("successful retry repair bookkeeping: %+v", s)
	}
}

// -- #2112: host commands are held to the enrolled repository ----------------

// hostRun is one host babysit command over a seeded o/r fixture. stateRoot is
// every file the command may read or write; acted asserts it worked on o/r.
type hostRun struct {
	run       func() error
	stateRoot string
	acted     func(t *testing.T, stdout string)
	untouched func(t *testing.T)
}

// hostVerb seeds the fixture for one host command.
type hostVerb struct {
	name string
	seed func(t *testing.T) hostRun
}

// envRun is the hostRun of a verb over a resetEnv: nothing may be started.
func envRun(e *resetEnv, run func() error, acted func(t *testing.T, stdout string)) hostRun {
	return hostRun{run: run, stateRoot: e.dir, acted: acted, untouched: func(t *testing.T) {
		t.Helper()
		e.requireNoStart(t)
	}}
}

func resolveRun(t *testing.T, s State, key string, acted func(t *testing.T, s State)) hostRun {
	t.Helper()
	e := newResolveEnv(t)
	writeStateFile(t, e.path, s)
	return envRun(e, func() error { return Resolve("42", key, e.dir, nil) }, func(t *testing.T, _ string) {
		t.Helper()
		acted(t, mustReadState(t, e.path))
	})
}

func hostVerbs() []hostVerb {
	head := strings.Repeat("a", 40)
	return []hostVerb{
		{"arm", func(t *testing.T) hostRun {
			e := newArmEnv(t)
			var res ArmResult
			return hostRun{
				run:       func() (err error) { res, err = e.arm(); return err },
				stateRoot: e.dir,
				acted: func(t *testing.T, _ string) {
					t.Helper()
					if res.Repo != "o/r" || res.Outcome != OutcomeConfirmed {
						t.Errorf("Arm = %+v, want a confirmed arm of o/r", res)
					}
					e.requireRecord(supConfirmed, 1)
				},
				untouched: func(t *testing.T) {
					t.Helper()
					if n := e.started.Load(); n != 0 {
						t.Errorf("supervisor starts = %d, want 0", n)
					}
				},
			}
		}},
		{"status", func(t *testing.T) hostRun {
			e := newResetEnv(t)
			writeStateFile(t, e.path, State{SchemaVersion: stateSchemaVersion, PR: "42", Repo: "o/r", Status: "running"})
			return envRun(e, func() error { return StatusWith("42", e.dir, true) }, func(t *testing.T, stdout string) {
				t.Helper()
				if !strings.Contains(stdout, `"o/r"`) {
					t.Errorf("status = %q, want the o/r state", stdout)
				}
			})
		}},
		{"status --require-idle", func(t *testing.T) hostRun {
			e := newArmEnv(t)
			root := os.Getenv("XDG_STATE_HOME")
			return hostRun{
				run:       func() error { return RequireIdle("42") },
				stateRoot: root,
				acted: func(t *testing.T, stdout string) {
					t.Helper()
					if !strings.Contains(stdout, `"repo":"o/r"`) {
						t.Errorf("status = %q, want o/r", stdout)
					}
				},
				untouched: func(t *testing.T) {
					t.Helper()
					if n := e.started.Load(); n != 0 {
						t.Errorf("supervisor starts = %d, want 0", n)
					}
				},
			}
		}},
		{"stop", func(t *testing.T) hostRun {
			e := newResetEnv(t)
			owner := startOwnedFixture(t, false)
			writeStateFile(t, e.path, State{SchemaVersion: stateSchemaVersion, PR: "42", Repo: "o/r", Status: "running", PID: owner.pid})
			h := envRun(e, func() error { return Stop("42", e.dir) }, func(t *testing.T, _ string) {
				t.Helper()
				if got := mustReadState(t, e.path); got.Status != "stopped" || owner.alive() {
					t.Errorf("status = %q, supervisor alive = %v; want stopped", got.Status, owner.alive())
				}
			})
			h.untouched = func(t *testing.T) {
				t.Helper()
				if !owner.alive() {
					t.Error("the o/r supervisor was signalled")
				}
				e.requireNoStart(t)
			}
			return h
		}},
		{"reset", func(t *testing.T) hostRun {
			e := newResetEnv(t)
			writeStateFile(t, e.path, pausedState())
			return envRun(e, func() error { return ResetTo("42", e.dir, ResetTarget{}, nil) }, func(t *testing.T, _ string) {
				t.Helper()
				if got := mustReadState(t, e.path); got.FixAttempts != 0 || len(e.started) != 1 {
					t.Errorf("fix attempts = %d, starts = %d; want a reset and one re-arm", got.FixAttempts, len(e.started))
				}
			})
		}},
		{"resolve discussion", func(t *testing.T) hostRun {
			return resolveRun(t, resolveState(0), "discussion:11", func(t *testing.T, s State) {
				t.Helper()
				if slices.Contains(s.PendingKeys, "discussion:11") {
					t.Errorf("pending = %v, want discussion:11 resolved", s.PendingKeys)
				}
			})
		}},
		{"resolve head", func(t *testing.T) hostRun {
			s := resolveState(0)
			s.HeadMoveHold = &headMoveHold{HeadSHA: head, Nonce: testReviewNonce, RaisedAt: testLaunchAt}
			return resolveRun(t, s, "head:"+head, func(t *testing.T, s State) {
				t.Helper()
				if s.HeadMoveHold != nil {
					t.Errorf("head-move hold = %+v, want cleared", s.HeadMoveHold)
				}
			})
		}},
		{"resolve actor-held comment", func(t *testing.T) hostRun {
			s := resolveState(0)
			s.ActorHeldKeys = map[string]string{"comment:2": defaultAutomationLogin}
			return resolveRun(t, s, "comment:2", func(t *testing.T, s State) {
				t.Helper()
				if _, ok := s.ActorAttestations["comment:2"]; !ok {
					t.Errorf("attestations = %v, want comment:2 attested", s.ActorAttestations)
				}
			})
		}},
		{"wake", func(t *testing.T) hostRun {
			e := newResetEnv(t)
			original := processOwned
			processOwned = func(pid int, _ string) bool { return pid == 4242 }
			t.Cleanup(func() { processOwned = original })
			writeStateFile(t, e.path, State{SchemaVersion: stateSchemaVersion, PR: "42", Repo: "o/r", Status: "running", PID: 4242, WakeSupport: true})
			return envRun(e, func() error { return Wake("42", e.dir) }, func(t *testing.T, _ string) {
				t.Helper()
				if _, err := os.Stat(wakeMarkerPath(e.path)); err != nil {
					t.Errorf("wake marker: %v", err)
				}
			})
		}},
	}
}

var bareRepoView = []string{"repo", "view", "--json", "nameWithOwner", "--jq", ".nameWithOwner"}

// namedRepoView is the lookup that names the enrolled spelling "O/R".
var namedRepoView = []string{"repo", "view", "O/R", "--json", "nameWithOwner", "--jq", ".nameWithOwner"}

// gitHubSays answers the two repository lookups (bare for the checkout's own,
// "o/r" for the named one), records every gh call and passes the rest to the
// fixture's fake. Call it after the fixture installed execGh.
func gitHubSays(t *testing.T, bare string) *[][]string {
	t.Helper()
	next := execGh
	calls := &[][]string{}
	execGh = func(args ...string) (string, string, error) {
		*calls = append(*calls, slices.Clone(args))
		switch {
		case slices.Equal(args, bareRepoView):
			return bare + "\n", "", nil
		case slices.Equal(args, namedRepoView):
			return "o/r\n", "", nil
		}
		return next(args...)
	}
	t.Cleanup(func() { execGh = next })
	return calls
}

func repoViews(calls [][]string) [][]string {
	var out [][]string
	for _, c := range calls {
		if len(c) > 0 && c[0] == "repo" {
			out = append(out, c)
		}
	}
	return out
}

func requireRepoViews(t *testing.T, calls [][]string, want []string) {
	t.Helper()
	if got := repoViews(calls); !reflect.DeepEqual(got, [][]string{want}) {
		t.Errorf("repository lookups = %q, want exactly %q", got, want)
	}
}

// realTempDir is a temp directory with no symlink in its path.
func realTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// chdirWorktree makes a linked-worktree style directory under dir the working one.
func chdirWorktree(t *testing.T, dir string) {
	t.Helper()
	worktree := filepath.Join(dir, ".worktrees", "slug")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(worktree)
}

func enrollment(repo, dir string) string {
	return fmt.Sprintf(`{"repo":%q,"dir":%q}`, repo, dir)
}

// stateSnapshot is snapshotTree, reading a root nothing has created yet (an
// unarmed `arm`) as empty.
func stateSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	if _, err := os.Stat(root); errors.Is(err, fs.ErrNotExist) {
		return map[string]string{}
	}
	return snapshotTree(t, root)
}

// refuse runs h and requires an error containing every want, with no state
// write, signal or start.
func (h hostRun) refuse(t *testing.T, wants ...string) {
	t.Helper()
	before := stateSnapshot(t, h.stateRoot)
	done := captureStdout(t)
	err := h.run()
	out := done()
	if err == nil {
		t.Fatalf("err = nil (stdout %q), want a refusal", out)
	}
	for _, want := range wants {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %q, want it to contain %q", err, want)
		}
	}
	if out != "" {
		t.Errorf("stdout = %q, want none", out)
	}
	if after := stateSnapshot(t, h.stateRoot); !maps.Equal(before, after) {
		t.Errorf("state changed: before %q, after %q", before, after)
	}
	h.untouched(t)
}

func (h hostRun) succeed(t *testing.T) {
	t.Helper()
	done := captureStdout(t)
	err := h.run()
	out := done()
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	h.acted(t, out)
}

func TestHostCommandsInAnEnrolledCheckoutUseTheEnrolledRepository(t *testing.T) {
	for _, verb := range hostVerbs() {
		t.Run(verb.name, func(t *testing.T) {
			h := verb.seed(t)
			dir := realTempDir(t)
			withEnrollment(t, enrollment("O/R", dir))
			chdirWorktree(t, dir)
			calls := gitHubSays(t, "x/other")

			h.succeed(t)

			// GitHub's answer, not the enrolled "O/R", names the state files.
			requireRepoViews(t, *calls, namedRepoView)
		})
	}
}

// blockState replaces the state root with a regular file, so that reading or
// listing any state fails with an error of its own.
func (h hostRun) blockState(t *testing.T) {
	t.Helper()
	if err := os.RemoveAll(h.stateRoot); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.stateRoot, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// The refusal writes no state (seeded) and does not fail on a state read
// (blocked: a read whose error is returned would surface first). A read whose
// error is ignored, as in wake, is not caught.
func TestHostCommandsInAnUnenrolledCheckoutRefuseARepositoryEnrolledElsewhere(t *testing.T) {
	for _, verb := range hostVerbs() {
		for state, blocked := range map[string]bool{"seeded state": false, "blocked state": true} {
			t.Run(verb.name+"/"+state, func(t *testing.T) {
				h := verb.seed(t)
				enrolled := realTempDir(t)
				withEnrollment(t, enrollment("O/R", enrolled))
				t.Chdir(realTempDir(t))
				calls := gitHubSays(t, "o/r")
				if blocked {
					h.blockState(t)
				}

				h.refuse(t, "o/r", enrolled, "run the command there")

				requireRepoViews(t, *calls, bareRepoView)
			})
		}
	}
}

func TestHostCommandsInAnUnenrolledCheckoutActOnAnUnenrolledRepository(t *testing.T) {
	for _, verb := range hostVerbs() {
		t.Run(verb.name, func(t *testing.T) {
			h := verb.seed(t)
			withEnrollment(t, enrollment("x/other", realTempDir(t)))
			t.Chdir(realTempDir(t))
			calls := gitHubSays(t, "o/r")

			h.succeed(t)

			requireRepoViews(t, *calls, bareRepoView)
		})
	}
}

// withUnreadableEnrollment makes the host config a directory: it exists and
// cannot be read.
func withUnreadableEnrollment(t *testing.T) {
	t.Helper()
	path := t.TempDir()
	original := localPolicyPath
	localPolicyPath = func() string { return path }
	t.Cleanup(func() { localPolicyPath = original })
}

func TestHostCommandsFailOnAnUnusableEnrollmentBeforeAnyGhCall(t *testing.T) {
	for _, tc := range []struct {
		name   string
		enroll func(t *testing.T, dir string)
		wants  []string
	}{
		{"unparseable config", func(t *testing.T, _ string) { withEnrollment(t, `{`) }, []string{"not valid JSON"}},
		{"config that cannot be read", func(t *testing.T, _ string) { withUnreadableEnrollment(t) }, []string{"host enrollment in config"}},
		{"relative dir", func(t *testing.T, _ string) { withEnrollment(t, `{"repo":"o/r","dir":"rel"}`) }, []string{"dir"}},
		{"two repositories at one directory", func(t *testing.T, dir string) {
			withEnrollment(t, enrollment("o/r", dir)+","+enrollment("x/other", dir))
		}, []string{"o/r", "x/other"}},
	} {
		for _, verb := range hostVerbs() {
			t.Run(tc.name+"/"+verb.name, func(t *testing.T) {
				h := verb.seed(t)
				dir := realTempDir(t)
				tc.enroll(t, dir)
				chdirWorktree(t, dir)
				calls := gitHubSays(t, "o/r")

				h.refuse(t, append(tc.wants, localPolicyPath())...)

				if len(*calls) != 0 {
					t.Errorf("gh calls = %q, want none", *calls)
				}
			})
		}
	}
}

// A sandbox has no host enrollment to read: it asks gh in the checkout and
// forwards, and the daemon applies the rule.
func TestASandboxReadsNoHostEnrollment(t *testing.T) {
	var stopped, asked string
	socket := startControlReceiver(t,
		func(req ipc.BabysitStopRequest) ipc.BabysitStopResponse {
			stopped = req.Repo
			return ipc.BabysitStopResponse{}
		},
		func(req ipc.BabysitStatusRequest) ipc.BabysitStatusResponse {
			asked = req.Repo
			return ipc.BabysitStatusResponse{}
		})
	for name, run := range map[string]func() error{
		"arm": func() error {
			_, err := Arm(Options{PR: "42", Agent: "claude", Interval: time.Minute})
			return err
		},
		"status": func() error { return StatusWith("42", "", true) },
		"stop":   func() error { return Stop("42", "") },
	} {
		t.Run(name, func(t *testing.T) {
			stopped, asked = "", ""
			sandboxControlFixture(t, socket)
			original := localPolicyPath
			reads := 0
			localPolicyPath = func() string { reads++; return original() }
			t.Cleanup(func() { localPolicyPath = original })
			calls := gitHubSays(t, "o/r")
			done := captureStdout(t)

			// The receiver has no arm handler and answers no result: only what
			// happens before the forward is asserted.
			_ = run()
			done()

			if reads != 0 {
				t.Errorf("host enrollment reads = %d, want 0", reads)
			}
			requireRepoViews(t, *calls, bareRepoView)
			if name == "stop" && stopped != "o/r" || name == "status" && asked != "o/r" {
				t.Errorf("forwarded stop = %q, status = %q; want o/r", stopped, asked)
			}
		})
	}
}

// -- #1390: host `Stop` output pin (P34) ------------------------------------

// hostStopFixture isolates a host-side `Stop`/`Status` call: CENCI_SANDBOX
// cleared (watch/docs/test-isolation.md -- the dev sandbox sets it ambiently),
// the gh repo lookup answered with repo, and a temp state directory. It
// returns the directory and the state file path for (repo, pr).
func hostStopFixture(t *testing.T, repo, pr string) (dir, path string) {
	t.Helper()
	t.Setenv("CENCI_SANDBOX", "")
	original := execGh
	execGh = func(args ...string) (string, string, error) {
		if len(args) > 0 && args[0] == "repo" {
			return repo + "\n", "", nil
		}
		return "", "", fmt.Errorf("unexpected gh call: %v", args)
	}
	t.Cleanup(func() { execGh = original })
	dir = t.TempDir()
	return dir, statePath(dir, repo, pr)
}

func writeStateFile(t *testing.T, path string, s State) {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestStop_HostOutputAndErrorsUnchanged pins `cenci babysit stop <pr>` run on
// the host byte for byte (#1390 P34) before Stop is split into a repo-keyed
// StopRepo plus a wrapper: the success line, the no-supervisor error, and the
// refusal to signal an unverified pid.
func TestStop_HostOutputAndErrorsUnchanged(t *testing.T) {
	t.Run("stopped prints the host message and keeps only the feedback bookkeeping", func(t *testing.T) {
		dir, path := hostStopFixture(t, "o/r", "42")
		writeStateFile(t, path, State{PR: "42", Repo: "o/r", Status: "running"})

		done := captureStdout(t)
		err := Stop("42", dir)
		out := done()
		if err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if out != "Stopped babysitting PR #42.\n" {
			t.Errorf("stdout = %q, want %q", out, "Stopped babysitting PR #42.\n")
		}
		if got := mustReadState(t, path); got.Status != "stopped" || got.PID != 0 {
			t.Errorf("state after Stop = status %q pid %d, want a stopped state with no pid", got.Status, got.PID)
		}
	})

	t.Run("missing state keeps the no supervisor text", func(t *testing.T) {
		dir, _ := hostStopFixture(t, "o/r", "42")
		err := Stop("42", dir)
		if err == nil || err.Error() != "no supervisor found for PR #42" {
			t.Fatalf("Stop err = %v, want exactly %q", err, "no supervisor found for PR #42")
		}
	})

	t.Run("a corrupt state is still treated as empty: removed and reported stopped", func(t *testing.T) {
		dir, path := hostStopFixture(t, "o/r", "42")
		if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}

		done := captureStdout(t)
		err := Stop("42", dir)
		out := done()
		if err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if out != "Stopped babysitting PR #42.\n" {
			t.Errorf("stdout = %q, want %q", out, "Stopped babysitting PR #42.\n")
		}
		if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
			t.Errorf("corrupt state file still exists after host Stop (stat err = %v)", statErr)
		}
	})

	t.Run("an unverified pid keeps the refusal text and the state", func(t *testing.T) {
		dir, path := hostStopFixture(t, "o/r", "42")
		stubProcessOwned(t, false)
		stubProcessGone(t, false)
		writeStateFile(t, path, State{PR: "42", Repo: "o/r", PID: 4242, Status: "running"})

		err := Stop("42", dir)
		want := stopText(refusalText(4242))
		if err == nil || err.Error() != want {
			t.Fatalf("Stop err = %v, want exactly %q", err, want)
		}
		if _, statErr := os.Stat(path); statErr != nil {
			t.Errorf("state file must survive a refused stop, stat err = %v", statErr)
		}
	})
}

// -- #1390: repo-keyed StopRepo / StatusRepo ---------------------------------

// TestStopRepo_ClassifiesFailuresBySentinel pins the sentinels the daemon
// maps to fixed reasons (watch/docs/error-handling.md: a new sentinel gets a
// direct errors.Is test at the package boundary) and that the host text of
// each class is unchanged.
func TestStopRepo_ClassifiesFailuresBySentinel(t *testing.T) {
	t.Run("missing state is ErrNoSupervisor", func(t *testing.T) {
		dir := t.TempDir()
		err := StopRepo("o/r", "42", dir)
		if !errors.Is(err, ErrNoSupervisor) {
			t.Fatalf("err = %v, want errors.Is(err, ErrNoSupervisor)", err)
		}
		if err.Error() != "no supervisor found for PR #42" {
			t.Errorf("err text = %q", err.Error())
		}
	})

	t.Run("an unverified pid is ErrSupervisorUnverified and is never signalled", func(t *testing.T) {
		dir := t.TempDir()
		stubProcessOwned(t, false)
		stubProcessGone(t, false)
		writeStateFile(t, statePath(dir, "o/r", "42"), State{PR: "42", Repo: "o/r", PID: 4242})
		err := StopRepo("o/r", "42", dir)
		if !errors.Is(err, ErrSupervisorUnverified) {
			t.Fatalf("err = %v, want errors.Is(err, ErrSupervisorUnverified)", err)
		}
		if errors.Is(err, ErrStopFailed) {
			t.Error("an unverified pid must not also classify as ErrStopFailed")
		}
	})

	t.Run("a failed signal is ErrStopFailed and keeps the state", func(t *testing.T) {
		dir := t.TempDir()
		stubProcessOwned(t, true)
		stubProcfsAvailable(t, true)
		stubSupervisorCommandLine(t, func(int, string) bool { return true })
		originalWait := resetExitWait
		resetExitWait = 50 * time.Millisecond
		t.Cleanup(func() { resetExitWait = originalWait })
		const gonePID = 2147483000 // above any real pid_max: the supervisor never exits
		path := statePath(dir, "o/r", "42")
		writeStateFile(t, path, State{PR: "42", Repo: "o/r", PID: gonePID})
		err := StopRepo("o/r", "42", dir)
		if !errors.Is(err, ErrStopFailed) {
			t.Fatalf("err = %v, want errors.Is(err, ErrStopFailed)", err)
		}
		if _, statErr := os.Stat(path); statErr != nil {
			t.Errorf("state file must survive a failed signal, stat err = %v", statErr)
		}
	})

	t.Run("a failed state removal is ErrStopFailed", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("a read-only directory does not stop root from removing the state")
		}
		dir := t.TempDir()
		path := statePath(dir, "o/r", "42")
		writeStateFile(t, path, State{PR: "42", Repo: "o/r", Status: "running"})
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		err := StopRepo("o/r", "42", dir)
		if !errors.Is(err, ErrStopFailed) {
			t.Fatalf("err = %v, want errors.Is(err, ErrStopFailed)", err)
		}
	})

	t.Run("a corrupt state is ErrStateUnreadable, is kept and names no path", func(t *testing.T) {
		dir := t.TempDir()
		path := statePath(dir, "o/r", "42")
		if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := StopRepo("o/r", "42", dir)
		if !errors.Is(err, ErrStateUnreadable) {
			t.Fatalf("err = %v, want errors.Is(err, ErrStateUnreadable)", err)
		}
		if errors.Is(err, ErrNoSupervisor) {
			t.Error("a corrupt state must not classify as ErrNoSupervisor")
		}
		if strings.Contains(err.Error(), dir) || strings.Contains(err.Error(), ".json") {
			t.Errorf("err text %q names the state path", err.Error())
		}
		if _, statErr := os.Stat(path); statErr != nil {
			t.Errorf("state file must survive an unreadable-state stop, stat err = %v", statErr)
		}
	})

	t.Run("an unreadable state file is ErrStateUnreadable, not ErrNoSupervisor", func(t *testing.T) {
		dir := t.TempDir()
		path := statePath(dir, "o/r", "42")
		if err := os.MkdirAll(path, 0o700); err != nil { // a directory where the file belongs
			t.Fatal(err)
		}
		err := StopRepo("o/r", "42", dir)
		if !errors.Is(err, ErrStateUnreadable) {
			t.Fatalf("err = %v, want errors.Is(err, ErrStateUnreadable)", err)
		}
		if _, statErr := os.Stat(path); statErr != nil {
			t.Errorf("state must survive, stat err = %v", statErr)
		}
	})

	t.Run("a stopped supervisor keeps a stopped feedback-only state and returns nil", func(t *testing.T) {
		dir := t.TempDir()
		path := statePath(dir, "o/r", "42")
		writeStateFile(t, path, State{PR: "42", Repo: "o/r", Status: "running"})
		if err := StopRepo("o/r", "#42", dir); err != nil {
			t.Fatalf("StopRepo: %v", err)
		}
		if got := mustReadState(t, path); got.Status != "stopped" {
			t.Errorf("Status = %q, want stopped", got.Status)
		}
	})

	// #1490: the daemon-forwarded stop inherits the gone path, but it prints
	// nothing: the host-only stderr note belongs to the host Stop.
	t.Run("a dead recorded pid returns nil, keeps a stopped state, removes the lock and prints nothing", func(t *testing.T) {
		dir := t.TempDir()
		path := statePath(dir, "o/r", "42")
		lock := path + ".lock"
		dead := deadPID(t)
		writeStateFile(t, path, ciPausedLiveState(dead))
		writeLock(t, lock, dead)

		doneErr := captureStderr(t)
		doneOut := captureStdout(t)
		err := StopRepo("o/r", "42", dir)
		out, errOut := doneOut(), doneErr()

		if err != nil {
			t.Fatalf("StopRepo: %v", err)
		}
		if got := mustReadState(t, path); got.Status != "stopped" || got.PID != 0 {
			t.Errorf("state = status %q pid %d, want stopped with no pid", got.Status, got.PID)
		}
		requireMissing(t, lock, "lock file")
		if out != "" || errOut != "" {
			t.Errorf("StopRepo wrote stdout %q stderr %q, want nothing", out, errOut)
		}
	})

	t.Run("a dead recorded pid with a lock naming a live supervisor is ErrSupervisorUnverified and changes nothing", func(t *testing.T) {
		dir := t.TempDir()
		path := statePath(dir, "o/r", "42")
		lock := path + ".lock"
		owner := startOwnedFixture(t, false)
		writeStateFile(t, path, ciPausedLiveState(deadPID(t)))
		writeLock(t, lock, owner.pid)
		stateBefore, lockBefore := readFileBytes(t, path), readFileBytes(t, lock)

		err := StopRepo("o/r", "42", dir)

		if !errors.Is(err, ErrSupervisorUnverified) {
			t.Fatalf("err = %v, want errors.Is(err, ErrSupervisorUnverified)", err)
		}
		if errors.Is(err, ErrStopFailed) {
			t.Error("a live-supervisor lock refusal must not also classify as ErrStopFailed")
		}
		if want := stopText(fmt.Sprintf("supervisor already running for PR #42 (%d)", owner.pid)); err.Error() != want {
			t.Errorf("err text = %q, want exactly %q", err.Error(), want)
		}
		requireStillRunning(t, owner)
		if !bytes.Equal(readFileBytes(t, path), stateBefore) || !bytes.Equal(readFileBytes(t, lock), lockBefore) {
			t.Error("state file or lock changed")
		}
	})
}

// #1934: readStateStrict is the one reader every verb, the arm and the scan share. The
// refusals are pinned directly because the scan's fixed reasons hide the path and the
// size boundary: a state that is a symlink, group- or other-writable, owned by another
// uid or over maxStateBytes (4 MiB) is refused with an error naming the path, wrapping
// errStateRefused and never fs.ErrNotExist; exactly maxStateBytes still reads; a missing
// path and a corrupt file keep their own classes.
func TestReadStateStrictRefusesUntrustedFiles(t *testing.T) {
	for name, plant := range untrustedStatePlants() {
		t.Run(name, func(t *testing.T) {
			path := plant(t, t.TempDir(), 4242)

			s, err := readStateStrict(path)

			if !errors.Is(err, errStateRefused) || errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), path) {
				t.Errorf("readStateStrict = %v, want a refusal that names %s and is not ErrNotExist", err, path)
			}
			if s.PID != 0 || s.Repo != "" {
				t.Errorf("state = %+v, want nothing from a refused file", s)
			}
		})
	}

	t.Run("owned by another user", func(t *testing.T) {
		path := statePath(t.TempDir(), "o/r", "42")
		writeStateFile(t, path, blockingGuardState())
		original := supervisionUID
		supervisionUID = func() int { return os.Getuid() + 1 }
		t.Cleanup(func() { supervisionUID = original })

		if _, err := readStateStrict(path); !errors.Is(err, errStateRefused) {
			t.Errorf("readStateStrict = %v, want a refusal", err)
		}
	})

	t.Run("a file of exactly the cap reads and one byte more is refused naming the cap", func(t *testing.T) {
		path := statePath(t.TempDir(), "o/r", "42")
		pad := func(n int) []byte {
			return append([]byte(`{"pr":"42","repo":"o/r"}`), bytes.Repeat([]byte(" "), n-len(`{"pr":"42","repo":"o/r"}`))...)
		}

		if err := os.WriteFile(path, pad(maxStateBytes), 0o600); err != nil {
			t.Fatal(err)
		}
		if s, err := readStateStrict(path); err != nil || s.Repo != "o/r" {
			t.Errorf("readStateStrict at the cap = %+v, %v, want it read", s, err)
		}

		if err := os.WriteFile(path, pad(maxStateBytes+1), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := readStateStrict(path)
		capText := fmt.Sprintf("%d MiB", maxStateBytes>>20)
		if !errors.Is(err, errStateRefused) || !strings.Contains(err.Error(), capText) || !strings.Contains(err.Error(), path) {
			t.Errorf("readStateStrict over the cap = %v, want a refusal naming the path and %s", err, capText)
		}
	})

	t.Run("a missing path is fs.ErrNotExist, not a refusal", func(t *testing.T) {
		_, err := readStateStrict(statePath(t.TempDir(), "o/r", "42"))
		if !errors.Is(err, fs.ErrNotExist) || errors.Is(err, errStateRefused) {
			t.Errorf("readStateStrict = %v, want fs.ErrNotExist alone", err)
		}
	})

	t.Run("a directory is unreadable, not a refusal: the host stop still discards it", func(t *testing.T) {
		path := statePath(t.TempDir(), "o/r", "42")
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		_, err := readStateStrict(path)
		if err == nil || errors.Is(err, errStateRefused) || errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), path) {
			t.Errorf("readStateStrict = %v, want a plain error naming the path", err)
		}
	})

	t.Run("a corrupt file is a decode error, not a refusal", func(t *testing.T) {
		path := statePath(t.TempDir(), "o/r", "42")
		if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := readStateStrict(path)
		if err == nil || errors.Is(err, errStateRefused) || errors.Is(err, fs.ErrNotExist) {
			t.Errorf("readStateStrict = %v, want a decode error that is neither a refusal nor ErrNotExist", err)
		}
	})
}

// stateShape sizes saturatedState: how many comment:/review: keys are addressed and
// pending, how many discussion comments are receipted, and how many pending keys a
// human attested.
type stateShape struct{ addressed, pending, receipted, attested int }

// saturatedState builds a State of the given shape with every field filled at full
// width: 10-digit GitHub ids, 64-hex revisions and nonces, 40-hex head SHAs,
// 39-character logins and the whole automerge condition chain. Each pending key is
// also launched, held as untrusted, carried (trusted) by the outstanding review launch
// and actor-held; each receipted discussion comment is addressed and has a revision, a
// receipt, an untrusted launch count and a consumed nonce.
func saturatedState(shape stateShape) State {
	const idBase = 2_000_000_000
	reviewKeys := func(offset, n int) []string {
		out := make([]string, 0, n)
		for i := 0; i < n; i++ {
			out = append(out, fmt.Sprintf("%s%d", []string{"comment:", "review:"}[i%2], idBase+offset+i))
		}
		return out
	}
	hex := func(n, width int) string { return fmt.Sprintf("%0*x", width, n) }
	login := strings.Repeat("a", 39)
	at := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

	s := State{
		SchemaVersion: stateSchemaVersion, PR: "99999", Repo: "an-organisation-name/a-long-repository-name",
		Agent: "claude", Status: "running", UpdatedAt: at, PID: 4194304,
		AddressedKeys: reviewKeys(0, shape.addressed), PendingKeys: reviewKeys(1_000_000, shape.pending),
		HeldUntrustedKeys: reviewKeys(1_000_000, shape.pending), ActorHeldKeys: map[string]string{}, ActorAttestations: map[string]actorAttestation{},
		DiscussionRevisions: map[string]string{}, DiscussionReceipts: map[string]discussionReceipt{},
		UntrustedLaunchCounts: map[string]int{}, ConsumedReviewNonces: map[string]int64{},
	}
	s.LaunchedKeys = slices.Clone(s.PendingKeys)
	s.ReviewLaunch = &reviewLaunchRecord{
		Nonce: hex(1, 64), LaunchedAt: at, HeadSHA: hex(2, 40), HeadChecked: true,
		Keys: slices.Clone(s.PendingKeys), TrustedKeys: slices.Clone(s.PendingKeys),
	}
	for i, k := range s.PendingKeys {
		s.ActorHeldKeys[k] = login
		if i < shape.attested {
			s.ActorAttestations[k] = actorAttestation{Actor: login, AttestedAt: at, Source: "cli"}
		}
	}
	for i := 0; i < shape.receipted; i++ {
		key := fmt.Sprintf("%s%d", discussionKeyPrefix, idBase+2_000_000+i)
		s.AddressedKeys = append(s.AddressedKeys, key)
		s.DiscussionRevisions[key] = hex(i, 64)
		s.DiscussionReceipts[key] = discussionReceipt{
			CommentID: int64(idBase + 2_000_000 + i), Revision: hex(i, 64), HeadSHA: hex(i, 40),
			Outcome: receiptOutcomeAddressed, ReceiptCommentID: int64(idBase + 3_000_000 + i), Source: receiptSourceHumanCLI,
		}
		s.UntrustedLaunchCounts[key] = 99
		s.ConsumedReviewNonces[hex(i, 64)] = int64(idBase + 3_000_000 + i)
	}
	for _, k := range automergeStageKeys {
		s.AutomergeConditions = append(s.AutomergeConditions, conditionResult{Key: k, Reached: true, Pass: true})
	}
	return s
}

// #1934 Amendment 2: the 4 MiB read cap (maxStateBytes) must never refuse a file the supervisor itself
// wrote, or that PR becomes unmanageable (stop refuses an oversize state and leaves it
// in place). save has no size bound of its own, so the cap holds only because the
// state's inputs are bounded; this pins that with the real `save` and `readStateStrict`.
//
// What bounds the lists today (an addressed comment: or review: key is never pruned,
// #885, so the page caps are its only bound; the rest is pruned or derived, #1986):
//   - every comment, review and discussion key is born from a fetchPaged read, which
//     stops at maxFeedbackPages (10) pages of feedbackPageSize (100): at most 1,000
//     objects per endpoint (pulls/<pr>/comments, pulls/<pr>/reviews,
//     issues/<pr>/comments), so at most 3,000 distinct live keys across AddressedKeys
//     and PendingKeys; LaunchedKeys, HeldUntrustedKeys, ActorHeldKeys and the
//     outstanding ReviewLaunch only ever hold keys from PendingKeys;
//   - DiscussionRevisions, DiscussionReceipts and ConsumedReviewNonces are keyed by
//     discussion comment, so at most 1,000 entries
//     (the nonces are pruned to the current receipt comments each complete tick, #1539);
//   - AutomergeConditions holds at most one entry per stage in automergeStageKeys;
//   - a complete discussion read prunes every addressed `discussion:` key GitHub no
//     longer reports, with its DiscussionRevisions and DiscussionReceipts entries
//     (a comment edited so it no longer qualifies counts as no longer reported);
//     UntrustedLaunchCounts keeps the pruned key's count, so a key GitHub reports
//     again stays capped (#1539);
//   - ActorAttestations is derived: reconcileFeedback drops every entry whose key is
//     in neither PendingKeys nor AddressedKeys, so it never outgrows those lists.
//
// Not bounded: an addressed comment: or review: key for a comment GitHub no longer
// reports stays recorded (#885 holds it under review feedback state unknown), so churn
// on one PR can add those keys beyond the live ceiling. UntrustedLaunchCounts is never
// pruned (state.go, #1539, #1986): one entry per discussion key a launch ever carried as
// untrusted, so it can outgrow the live ceiling too; saturatedState fills it at the
// live ceiling only. Neither growth is organic, and neither is capped here.
//
// Measured with every field full width (see saturatedState): the live ceiling comes to
// 0.93 MiB (about 0.23 of the 4 MiB cap) with 100 attestations, so the cap has roughly
// four times that headroom. A new State field or a higher maxFeedbackPages must keep
// this test green or move the cap.
func TestSaveNeverWritesAStateReadStateStrictRefuses(t *testing.T) {
	live := maxFeedbackPages * feedbackPageSize
	for _, tc := range []struct {
		name     string
		shape    stateShape
		maxBytes int
	}{
		// Far past an organic PR: 1,000 addressed and 500 pending comment/review keys,
		// 100 of them attested, and 500 receipted discussion comments, every field at
		// once (about 0.10 of the cap when measured). Must stay under a quarter of the cap.
		{"generous organic worst case", stateShape{addressed: 1000, pending: 500, receipted: 500, attested: 100}, maxStateBytes / 4},
		// The structural ceiling of live reads: every comment and review the page caps
		// admit (2,000) pending, every discussion comment (1,000) receipted and
		// addressed (about 0.23 of the cap when measured). Must stay under a third of the
		// cap, the headroom the cap was sized for.
		{"ceiling of the fetch page caps", stateShape{pending: 2 * live, receipted: live, attested: 100}, maxStateBytes / 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := saturatedState(tc.shape)
			path := statePath(t.TempDir(), want.Repo, want.PR)

			if err := save(path, want); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if info.Size() > int64(tc.maxBytes) {
				t.Errorf("state is %d bytes, want at most %d (the read cap is %d)", info.Size(), tc.maxBytes, maxStateBytes)
			}

			got, err := readStateStrict(path)
			if err != nil {
				t.Fatalf("readStateStrict refused a state save wrote (%d bytes): %v", info.Size(), err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("state did not round-trip through save and readStateStrict (%d bytes)", info.Size())
			}
			t.Logf("%s: %d bytes of %d", tc.name, info.Size(), maxStateBytes)
		})
	}
}

// #1934: stop and status read the same state, so a file the hardened reader refuses
// must make them fail visibly and leave everything as it was: never the host stop's
// "unreadable, so remove it" path (that would delete a file that may belong to a live
// supervisor), never a signal, never a stopped-state rewrite. Only a plain corrupt file
// keeps the host stop's documented removal (TestStop_HostOutputAndErrorsUnchanged).
func TestStopAndStatusRefuseAnUntrustedStateFileAndLeaveItInPlace(t *testing.T) {
	for name, plant := range untrustedStatePlants() {
		t.Run(name, func(t *testing.T) {
			supervisor := startOwnedFixture(t, false)
			dir, _ := hostStopFixture(t, "o/r", "42")
			path := plant(t, dir, supervisor.pid)
			before := snapshotTree(t, dir)

			stops := []struct {
				name     string
				call     func() error
				pathFree bool // the daemon-relayed classes never name a path (#1390 P33)
			}{
				{"host Stop", func() error { return Stop("42", dir) }, false},
				{"StopRepo", func() error { return StopRepo("o/r", "42", dir) }, true},
				{"StopForwarded", func() error { return StopForwarded("o/r", "42", dir) }, true},
			}
			for _, tc := range stops {
				err := tc.call()
				if !errors.Is(err, ErrStateUnreadable) {
					t.Errorf("%s = %v, want ErrStateUnreadable", tc.name, err)
					continue
				}
				if named := strings.Contains(err.Error(), path); named == tc.pathFree {
					t.Errorf("%s error %q: names the state path = %v, want %v", tc.name, err, named, !tc.pathFree)
				}
			}
			for _, status := range []func(string, string, string) (ipc.BabysitStatus, error){StatusRepo, StatusForwarded} {
				if st, err := status("o/r", "42", dir); !errors.Is(err, ErrStateUnreadable) || strings.Contains(err.Error(), dir) {
					t.Errorf("status = %+v, %v, want a path-free ErrStateUnreadable", st, err)
				}
			}

			requireStillRunning(t, supervisor)
			if after := snapshotTree(t, dir); !maps.Equal(before, after) {
				t.Errorf("the state directory changed: before %v, after %v", before, after)
			}
		})
	}
}

// A failed Lstat (an unsearchable state directory) keeps BlocksClose fail-open, but
// stop must keep the possibly live file and fail, not remove it as unreadable.
func TestStop_AnUnsearchableStateDirectoryKeepsTheFileAndFailsAsUnreadable(t *testing.T) {
	skipAsRoot(t)
	dir, path := hostStopFixture(t, "o/r", "42")
	writeStateFile(t, path, State{Repo: "o/r", PR: "42"})
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	if err = Stop("42", dir); !errors.Is(err, ErrStateUnreadable) {
		t.Errorf("Stop = %v, want ErrStateUnreadable", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
		t.Errorf("state file after Stop = %q, %v; want it kept and unchanged", got, err)
	}
}

// The arm's error for a state it could not inspect must not promise `stop` removes it.
func TestReadStrictForRun_AnUnsearchableStateDirectoryDoesNotPromiseStopRemovesTheFile(t *testing.T) {
	skipAsRoot(t)
	dir, path := hostStopFixture(t, "o/r", "42")
	if err := os.Chmod(dir, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	_, err := readStrictForRun(path)
	if err == nil || !strings.Contains(err.Error(), "keeps a file it cannot inspect") || strings.Contains(err.Error(), "removes the file") {
		t.Errorf("readStrictForRun error = %v, want it to say stop keeps the file", err)
	}
}

// #1934: an arm given a relative --dir keeps working and records the absolute path,
// so the recovery start (which treats a relative recorded directory as gone) can use it.
func TestArmRecordsAnAbsoluteLaunchDir(t *testing.T) {
	e := newArmEnv(t)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	var argv []string
	startSupervisor = func(cmd *exec.Cmd) error { e.started.Add(1); argv = cmd.Args; return nil }
	o := e.opts()
	o.Dir = filepath.Join("work", "o-r")

	if res, err := Arm(o); err != nil || res.Outcome != OutcomeConfirmed {
		t.Fatalf("Arm = %+v, %v; want confirmed", res, err)
	}

	if got, want := argvOptions(t, argv).Dir, filepath.Join(cwd, "work", "o-r"); got != want {
		t.Errorf("supervisor --dir = %q, want the absolute %q", got, want)
	}
	if target, _ := resolveLaunchTarget(Options{Session: "work", Dir: "work/o-r"}); !filepath.IsAbs(target.dir) {
		t.Errorf("resolveLaunchTarget dir = %q, want an absolute path", target.dir)
	}
}

// TestStatusRepo_ReportsPersistedStateAndLiveness covers P24: liveness is
// "has a verified pid", not supervisorLive's broader needs-input/arming rule.
func TestStatusRepo_ReportsPersistedStateAndLiveness(t *testing.T) {
	const repo = "o/r"
	for _, tc := range []struct {
		name         string
		state        State
		owned        bool
		wantLive     bool
		wantState    string
		wantActivity string
	}{
		{"pid 0 needs-input is not live", State{PR: "42", Status: "needs-input"}, true, false, "needs-input", "needs-input"},
		{"pid 0 arming is not live", State{PR: "42", Status: "arming"}, true, false, "arming", "monitoring"},
		{"owned pid is live", State{PR: "42", PID: 4242, Status: "running"}, true, true, "running", "monitoring"},
		{"unowned pid is not live", State{PR: "42", PID: 4242, Status: "running"}, false, false, "running", "monitoring"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			stubProcessOwned(t, tc.owned)
			tc.state.FixAttempts = 2
			tc.state.ConflictFixAttempts = 1
			writeStateFile(t, statePath(dir, repo, "42"), tc.state)

			got, err := StatusRepo(repo, "42", dir)
			if err != nil {
				t.Fatalf("StatusRepo: %v", err)
			}
			want := ipc.BabysitStatus{PR: 42, Repo: repo, Status: tc.wantState, CIFixAttempts: 2, ConflictFixAttempts: 1, FixCap: fixCap, SupervisorLive: tc.wantLive, Activity: tc.wantActivity}
			if got != want {
				t.Fatalf("StatusRepo = %+v, want %+v", got, want)
			}
		})
	}
}

func TestStatusRepo_MissingStateIsErrNoSupervisor(t *testing.T) {
	_, err := StatusRepo("o/r", "42", t.TempDir())
	if !errors.Is(err, ErrNoSupervisor) {
		t.Fatalf("err = %v, want errors.Is(err, ErrNoSupervisor)", err)
	}
	if err.Error() != "no supervisor found for PR #42" {
		t.Errorf("err text = %q", err.Error())
	}
}

// TestStatusRepo_CorruptStateIsPathFree covers P4/P33: a corrupt or
// unreadable state yields a fixed message that never names the state path.
func TestStatusRepo_CorruptStateIsPathFree(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(statePath(dir, "o/r", "42"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := StatusRepo("o/r", "42", dir)
	if !errors.Is(err, ErrStateUnreadable) {
		t.Fatalf("err = %v, want errors.Is(err, ErrStateUnreadable)", err)
	}
	const want = "babysit state for PR #42 could not be read"
	if err.Error() != want {
		t.Fatalf("err text = %q, want exactly %q", err.Error(), want)
	}
	if strings.Contains(err.Error(), dir) {
		t.Errorf("err text %q leaks the state directory", err.Error())
	}
}

// -- #1835: forwarded stop/status repository ownership -----------------------

// stateTreeSnapshot reads every regular file under dir (state file, lock and the
// supervision record) into path -> bytes, so a test can prove a refused request
// left all of them byte-identical and created nothing.
func stateTreeSnapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			out[path] = string(readFileBytes(t, path))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// foreignRepoFixture is a state directory holding PR 42 of "o/r" whose recorded
// Repo is recordedRepo, supervised by a real owned process, with a lock naming it
// and a supervision record, so a request that wrongly proceeded would signal the
// process and rewrite the state, the lock and the record.
func foreignRepoFixture(t *testing.T, recordedRepo string) (dir string, owner *fixtureProc) {
	t.Helper()
	dir = t.TempDir()
	owner = startOwnedFixture(t, false)
	path := statePath(dir, "o/r", "42")
	writeStateFile(t, path, State{PR: "42", Repo: recordedRepo, PID: owner.pid, Status: "running"})
	writeLock(t, path+".lock", owner.pid)
	if _, _, err := openSupervision(dir).request("o/r", "42", "process:1:1", selfProc()); err != nil {
		t.Fatalf("seed supervision record: %v", err)
	}
	return dir, owner
}

// foreignRepoCases are the recorded Repo values that are not the verified
// repository "o/r": another repository, and a state that records none.
var foreignRepoCases = []struct{ name, recorded string }{
	{"another repository", "o/other"},
	{"no recorded repository", ""},
}

// requireRepoNotOwned pins the refusal's class and that its text is path-free and
// names neither the other repository nor the directory.
func requireRepoNotOwned(t *testing.T, err error, dir, recorded string) {
	t.Helper()
	if !errors.Is(err, ErrRepoNotOwned) {
		t.Fatalf("err = %v, want errors.Is(err, ErrRepoNotOwned)", err)
	}
	for _, other := range []error{ErrNoSupervisor, ErrStopFailed, ErrStateUnreadable, ErrSupervisorUnverified} {
		if errors.Is(err, other) {
			t.Errorf("a repository refusal must not also classify as %v", other)
		}
	}
	if strings.Contains(err.Error(), dir) || strings.Contains(err.Error(), ".json") {
		t.Errorf("err text %q names the state path", err.Error())
	}
	if recorded != "" && strings.Contains(err.Error(), recorded) {
		t.Errorf("err text %q leaks the recorded repository", err.Error())
	}
}

// TestStopForwarded_RefusesAStateRecordedForAnotherRepo covers P11 for stop: the
// owner check runs after the state read and before any signal, lock removal,
// state write or supervision update.
func TestStopForwarded_RefusesAStateRecordedForAnotherRepo(t *testing.T) {
	for _, tc := range foreignRepoCases {
		t.Run(tc.name, func(t *testing.T) {
			dir, owner := foreignRepoFixture(t, tc.recorded)
			before := stateTreeSnapshot(t, dir)

			err := StopForwarded("o/r", "42", dir)

			requireRepoNotOwned(t, err, dir, tc.recorded)
			requireStillRunning(t, owner)
			if after := stateTreeSnapshot(t, dir); !maps.Equal(before, after) {
				t.Errorf("state directory changed by a refused stop:\nbefore %v\nafter  %v", before, after)
			}
		})
	}
}

// TestStopForwarded_StopsAStateRecordedForTheVerifiedRepo pins the success side:
// the same fixture with a matching Repo, compared case-insensitively, is stopped.
func TestStopForwarded_StopsAStateRecordedForTheVerifiedRepo(t *testing.T) {
	for _, recorded := range []string{"o/r", "O/R"} {
		t.Run(recorded, func(t *testing.T) {
			dir, owner := foreignRepoFixture(t, recorded)

			if err := StopForwarded("o/r", "42", dir); err != nil {
				t.Fatalf("StopForwarded: %v", err)
			}

			select {
			case <-owner.done:
			case <-time.After(5 * time.Second):
				t.Error("the supervisor was not signalled")
			}
			got := mustReadState(t, statePath(dir, "o/r", "42"))
			if got.Status != "stopped" || got.PID != 0 {
				t.Errorf("state = status %q pid %d, want stopped with no pid", got.Status, got.PID)
			}
		})
	}
}

// TestStatusForwarded_RefusesAStateRecordedForAnotherRepo covers P11 for status:
// no status object comes back for a state the verified repository does not own.
func TestStatusForwarded_RefusesAStateRecordedForAnotherRepo(t *testing.T) {
	for _, tc := range foreignRepoCases {
		t.Run(tc.name, func(t *testing.T) {
			dir, owner := foreignRepoFixture(t, tc.recorded)
			before := stateTreeSnapshot(t, dir)

			got, err := StatusForwarded("o/r", "42", dir)

			requireRepoNotOwned(t, err, dir, tc.recorded)
			if !reflect.DeepEqual(got, ipc.BabysitStatus{}) {
				t.Errorf("status = %+v, want no status object", got)
			}
			requireStillRunning(t, owner)
			if after := stateTreeSnapshot(t, dir); !maps.Equal(before, after) {
				t.Errorf("state directory changed by a refused status:\nbefore %v\nafter  %v", before, after)
			}
		})
	}
}

func TestStatusForwarded_ReportsAStateRecordedForTheVerifiedRepo(t *testing.T) {
	for _, recorded := range []string{"o/r", "O/R"} {
		t.Run(recorded, func(t *testing.T) {
			dir, _ := foreignRepoFixture(t, recorded)

			got, err := StatusForwarded("o/r", "42", dir)
			if err != nil {
				t.Fatalf("StatusForwarded: %v", err)
			}
			if got.PR != 42 || got.Repo != "o/r" || got.Status != "running" || !got.SupervisorLive {
				t.Errorf("status = %+v, want PR 42 of o/r, running and live", got)
			}
		})
	}
}

// TestForwardedRepoCheck_KeepsTheOtherFailureClasses pins that the owner check
// sits after the state read: a missing or corrupt state keeps its own class.
func TestForwardedRepoCheck_KeepsTheOtherFailureClasses(t *testing.T) {
	t.Run("missing state is ErrNoSupervisor", func(t *testing.T) {
		dir := t.TempDir()
		if err := StopForwarded("o/r", "42", dir); !errors.Is(err, ErrNoSupervisor) {
			t.Errorf("StopForwarded err = %v, want errors.Is(err, ErrNoSupervisor)", err)
		}
		if _, err := StatusForwarded("o/r", "42", dir); !errors.Is(err, ErrNoSupervisor) {
			t.Errorf("StatusForwarded err = %v, want errors.Is(err, ErrNoSupervisor)", err)
		}
	})
	t.Run("corrupt state is ErrStateUnreadable and kept", func(t *testing.T) {
		dir := t.TempDir()
		path := statePath(dir, "o/r", "42")
		if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := StopForwarded("o/r", "42", dir); !errors.Is(err, ErrStateUnreadable) {
			t.Errorf("StopForwarded err = %v, want errors.Is(err, ErrStateUnreadable)", err)
		}
		if _, err := StatusForwarded("o/r", "42", dir); !errors.Is(err, ErrStateUnreadable) {
			t.Errorf("StatusForwarded err = %v, want errors.Is(err, ErrStateUnreadable)", err)
		}
		if got := string(readFileBytes(t, path)); got != "{not json" {
			t.Errorf("corrupt state changed to %q", got)
		}
	})
}

// TestHostStopAndStatus_DoNotApplyTheForwardedRepoCheck covers P12: with
// CENCI_SANDBOX unset the host CLI (Stop, StatusWith) and the daemon-facing
// StopRepo/StatusRepo keep acting on a state whose recorded Repo differs.
func TestHostStopAndStatus_DoNotApplyTheForwardedRepoCheck(t *testing.T) {
	t.Run("host Stop stops it", func(t *testing.T) {
		dir, path := hostStopFixture(t, "o/r", "42")
		writeStateFile(t, path, State{PR: "42", Repo: "o/other", Status: "running"})

		done := captureStdout(t)
		err := Stop("42", dir)
		out := done()

		if err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if out != "Stopped babysitting PR #42.\n" {
			t.Errorf("stdout = %q", out)
		}
		if got := mustReadState(t, path); got.Status != "stopped" {
			t.Errorf("state Status = %q, want stopped", got.Status)
		}
	})

	t.Run("host StatusWith reports it", func(t *testing.T) {
		dir, path := hostStopFixture(t, "o/r", "42")
		writeStateFile(t, path, State{PR: "42", Repo: "o/other", Status: "running"})

		done := captureStdout(t)
		err := StatusWith("42", dir, true)
		out := done()

		if err != nil {
			t.Fatalf("StatusWith: %v", err)
		}
		if !strings.Contains(out, `"status":"running"`) {
			t.Errorf("stdout = %q, want a status object reporting running", out)
		}
	})

	t.Run("StopRepo stops it", func(t *testing.T) {
		dir := t.TempDir()
		path := statePath(dir, "o/r", "42")
		writeStateFile(t, path, State{PR: "42", Repo: "o/other", Status: "running"})
		if err := StopRepo("o/r", "42", dir); err != nil {
			t.Fatalf("StopRepo: %v", err)
		}
		if got := mustReadState(t, path); got.Status != "stopped" {
			t.Errorf("state Status = %q, want stopped", got.Status)
		}
	})

	t.Run("StatusRepo reports it", func(t *testing.T) {
		dir := t.TempDir()
		writeStateFile(t, statePath(dir, "o/r", "42"), State{PR: "42", Repo: "o/other", Status: "running"})
		got, err := StatusRepo("o/r", "42", dir)
		if err != nil {
			t.Fatalf("StatusRepo: %v", err)
		}
		if got.Status != "running" {
			t.Errorf("status = %+v, want running", got)
		}
	})
}

// -- #1390 P9: attention launch reasons are plain labels ---------------------

func launchArg(calls [][]string, workflow string) (string, bool) {
	for _, c := range calls {
		if len(c) > 3 && c[1] == "run" && c[2] == workflow {
			return c[3], true
		}
	}
	return "", false
}

func TestTick_CIRetryCapLaunchReasonIsAPlainLabel(t *testing.T) {
	var calls [][]string
	withCommands(t, []string{cleanOpenPR("sha-x"), `[{"bucket":"fail","name":"test","state":"FAILURE"}]`, `[]`, `[]`}, &calls)
	s := State{PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 60, LaunchSession: "work", FixAttempts: fixCap}
	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick err = %v, want nil: the cap pauses CI repair without stopping the tick", err)
	}
	arg, ok := launchArg(calls, "babysit-attention")
	if !ok {
		t.Fatalf("no babysit-attention launch: %#v", calls)
	}
	if arg != "42 CI retry cap reached" {
		t.Errorf("launch arg = %q, want %q", arg, "42 CI retry cap reached")
	}
}

func TestTick_MergeRepairCapLaunchReasonIsAPlainLabel(t *testing.T) {
	var calls [][]string
	withCommands(t, []string{conflictingOpenPR("def"), `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`, `[]`, `[]`}, &calls)
	s := State{
		PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 300, CurrentDelaySeconds: 900,
		LastHeadSHA: "abc", LaunchSession: "work", Status: "running", ConflictRepairSHA: "abc", ConflictFixAttempts: fixCap,
	}
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}
	arg, ok := launchArg(calls, "babysit-attention")
	if !ok {
		t.Fatalf("no babysit-attention launch: %#v", calls)
	}
	if arg != "42 merge repair retry cap reached" {
		t.Errorf("launch arg = %q, want %q", arg, "42 merge repair retry cap reached")
	}
}

// TestPackageHasNoDecideWhetherToRetryWording scans every Go file in the
// package (tests included) so the old launch-reason tail cannot survive in a
// comment, a constant or a fixture. The needle is assembled so this file does
// not match itself.
func TestPackageHasNoDecideWhetherToRetryWording(t *testing.T) {
	needle := "decide whether " + "to retry"
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("glob *.go: %v (%d files)", err, len(files))
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), needle) {
			t.Errorf("%s still contains %q", f, needle)
		}
	}
}

// -- #1455: finite ci-repair workers -----------------------------------------

// ciRepairTickResponses scripts one failing-checks tick at headSHA (pr view,
// checks, comments, reviews).
func ciRepairTickResponses(headSHA string) []string {
	return []string{cleanOpenPR(headSHA), `[{"bucket":"fail","name":"test","state":"FAILURE"}]`, `[]`, `[]`}
}

// ciRepairSeedState is a supervisor with one repair already dispatched at an
// older head, so a dispatch, a refusal and a suppression are all observable on
// the four repair fields.
func ciRepairSeedState() State {
	return State{
		PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 900,
		LastHeadSHA: "sha-old", LastRepairedSHA: "sha-old", FixAttempts: 1, RepairPending: true,
		LaunchSession: "work", LaunchDir: "/repo/root",
	}
}

// assertCIRepairFieldsUnchanged compares the four ci-repair bookkeeping fields.
func assertCIRepairFieldsUnchanged(t *testing.T, got, want State) {
	t.Helper()
	if got.FixAttempts != want.FixAttempts || got.RepairPending != want.RepairPending ||
		got.LastHeadSHA != want.LastHeadSHA || got.LastRepairedSHA != want.LastRepairedSHA {
		t.Errorf("repair fields = {FixAttempts:%d RepairPending:%v LastHeadSHA:%q LastRepairedSHA:%q}, want unchanged {%d %v %q %q}",
			got.FixAttempts, got.RepairPending, got.LastHeadSHA, got.LastRepairedSHA,
			want.FixAttempts, want.RepairPending, want.LastHeadSHA, want.LastRepairedSHA)
	}
}

// A live `<PR>-ci-repair` worker in the recorded session suppresses another
// launch: no `cenci run`, no attempt consumed, and the tick stays actionable so
// the supervisor keeps polling at its interval.
func TestTickCIRepairLiveWorkerSuppressesDispatch(t *testing.T) {
	var calls [][]string
	withCommands(t, ciRepairTickResponses("sha-new"), &calls)
	reads := stubPanes(t, panesAlways(liveCI()))
	s := ciRepairSeedState()
	before := s

	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if n := countWorkflowLaunches(calls, "ci-repair"); n != 0 {
		t.Fatalf("ci-repair launches = %d, want 0 while 42-ci-repair is live: %#v", n, calls)
	}
	if !reflect.DeepEqual(*reads, []string{"|work"}) {
		t.Errorf("inventory reads %v, want exactly one of the recorded session [|work]", *reads)
	}
	assertCIRepairFieldsUnchanged(t, s, before)
	if s.CurrentDelaySeconds != s.IntervalSeconds {
		t.Errorf("CurrentDelaySeconds = %d, want %d: a live repair keeps the tick actionable", s.CurrentDelaySeconds, s.IntervalSeconds)
	}
}

// An unreadable pane inventory fails closed: no launch, no attempt consumed,
// and the tick records reasonWorkflowLaunchFailed with the probe error.
func TestTickCIRepairProbeErrorRefusesDispatch(t *testing.T) {
	withFleetAutomergeEnabled(t, true)
	var calls [][]string
	withCommands(t, ciRepairTickResponses("sha-new"), &calls)
	stubPanes(t, func(int) (string, error) { return "42-ci-repair\t0\n", nil })
	s := ciRepairSeedState()
	before := s

	_, _, err := tick(&s)
	if err == nil || !strings.Contains(err.Error(), "malformed pane inventory") {
		t.Fatalf("tick err = %v, want the probe failure", err)
	}
	if n := countWorkflowLaunches(calls, "ci-repair"); n != 0 {
		t.Fatalf("ci-repair launches = %d, want 0 on an unreadable inventory: %#v", n, calls)
	}
	assertCIRepairFieldsUnchanged(t, s, before)
	if s.AutomergeReason != reasonWorkflowLaunchFailed {
		t.Errorf("AutomergeReason = %q, want %q", s.AutomergeReason, reasonWorkflowLaunchFailed)
	}
}

// With no recorded session and no backend the pane inventory is never read: the
// tick holds before admission (#1682) and nothing is consumed.
func TestTickCIRepairNoSessionSkipsProbe(t *testing.T) {
	withFleetAutomergeEnabled(t, true)
	// A confirmed ci-repair entry of a dead supervisor, whose worker window is
	// still listed, is neither adopted nor touched by a tick that holds.
	h := newCapHarness(t, 3)
	predecessor := h.admitAs(capDeadLauncher, capacity.Request{
		Kind: capacity.KindCIRepair, Repo: "o/r", Ticket: 42, Branch: "feature",
		Socket: capDefaultSocket, Window: "42-ci-repair", Dir: "/repo/root",
	})
	if err := h.ledger.Confirm(predecessor, capacity.Confirmation{Socket: capDefaultSocket, Window: "42-ci-repair", Dir: "/repo/root"}); err != nil {
		t.Fatal(err)
	}
	h.addWindow(capDefaultSocket, "42-ci-repair", "/repo/root", false)
	original := h.entries()
	if len(original) != 1 || original[0].State != capacity.StateConfirmed || original[0].LauncherPID != capDeadLauncher {
		t.Fatalf("seeded ledger = %+v, want one confirmed entry of the dead launcher", original)
	}
	var calls [][]string
	withCommands(t, ciRepairTickResponses("sha-new"), &calls)
	reads := stubPanes(t, panesAlways(noWorkerInventory))
	s := ciRepairSeedState()
	s.LaunchSession = ""
	before := s

	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick: %v", err)
	}
	assertCIRepairFieldsUnchanged(t, s, before)
	if !strings.Contains(s.HoldReason, "--backend herdr") {
		t.Errorf("HoldReason = %q, want the no-target hold", s.HoldReason)
	}
	if len(*reads) != 0 {
		t.Errorf("inventory reads = %v, want none without a recorded session", *reads)
	}
	if n := countWorkflowLaunches(calls, "ci-repair"); n != 0 {
		t.Errorf("cenci run ci-repair calls = %d, want 0", n)
	}
	got := h.entries()
	if len(got) != 1 {
		t.Fatalf("ledger entries = %+v, want the predecessor entry to survive the held tick", got)
	}
	want := original[0]
	if got[0].HolderID != want.HolderID || got[0].State != capacity.StateConfirmed ||
		got[0].Socket != want.Socket || got[0].Window != want.Window || got[0].Dir != want.Dir ||
		got[0].LauncherPID != want.LauncherPID || got[0].LauncherStart != want.LauncherStart {
		t.Errorf("entry = %+v, want its original holder, state confirmed, socket, window, dir and launcher %+v", got[0], want)
	}
}

// stubCenciRunExit makes the `cenci run` self-exec exit with code (a real
// *exec.ExitError), printing msg; every other command succeeds. Calls are
// recorded like withCommands does.
func stubCenciRunExit(t *testing.T, calls *[][]string, code int, msg string) {
	t.Helper()
	original := command
	command = func(name string, args ...string) ([]byte, error) {
		*calls = append(*calls, append([]string{name}, args...))
		if len(args) > 0 && args[0] == "run" {
			return exec.Command("sh", "-c", `printf '%s\n' "$1"; exit "$2"`, "sh", msg, fmt.Sprint(code)).CombinedOutput()
		}
		return []byte(""), nil
	}
	t.Cleanup(func() { command = original })
}

// `cenci run` exit 3 means the window was spawned but its post-spawn setup
// failed: babysit counts the attempt as dispatched, and the next tick at the
// same head, with that window's pane live, starts no second ci-repair window.
func TestTickCIRepairWindowSpawnedCountsAsDispatched(t *testing.T) {
	var calls [][]string
	withCommands(t, append(ciRepairTickResponses("sha-new"), ciRepairTickResponses("sha-new")...), &calls)
	stubCenciRunExit(t, &calls, 3, "cenci run: setting automatic-rename off on \"work:42-ci-repair\": boom: tmux window already spawned")
	stubPanes(t, panesByTick("", liveCI()))
	s := ciRepairSeedState()

	restore := captureStdout(t)
	_, _, err := tick(&s)
	stdout := restore()
	if err != nil {
		t.Fatalf("tick 1: %v, want a spawned window counted as dispatched", err)
	}
	if n := countWorkflowLaunches(calls, "ci-repair"); n != 1 {
		t.Fatalf("tick 1: ci-repair launches = %d, want 1: %#v", n, calls)
	}
	if s.FixAttempts != 2 || !s.RepairPending || s.LastRepairedSHA != "sha-new" {
		t.Fatalf("tick 1: FixAttempts/RepairPending/LastRepairedSHA = %d/%v/%q, want 2/true/sha-new", s.FixAttempts, s.RepairPending, s.LastRepairedSHA)
	}
	if !strings.Contains(stdout, "warning") || !strings.Contains(stdout, "automatic-rename") {
		t.Errorf("stdout = %q, want a warning carrying cenci run's post-spawn failure", stdout)
	}

	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick 2: %v", err)
	}
	if n := countWorkflowLaunches(calls, "ci-repair"); n != 1 {
		t.Fatalf("tick 2 at the same head: ci-repair launches = %d total, want still 1: %#v", n, calls)
	}
	if s.FixAttempts != 2 {
		t.Errorf("tick 2: FixAttempts = %d, want unchanged 2", s.FixAttempts)
	}
}

// Any other `cenci run` failure is still a pre-spawn refusal: nothing consumed.
func TestTickCIRepairOrdinaryLaunchFailureConsumesNothing(t *testing.T) {
	withFleetAutomergeEnabled(t, true)
	var calls [][]string
	withCommands(t, ciRepairTickResponses("sha-new"), &calls)
	stubCenciRunExit(t, &calls, 1, "cenci run: codex adapter unavailable")
	s := ciRepairSeedState()
	before := s

	if _, _, err := tick(&s); err == nil {
		t.Fatal("tick: err = nil, want the exit-1 launch failure")
	}
	assertCIRepairFieldsUnchanged(t, s, before)
	if s.AutomergeReason != reasonWorkflowLaunchFailed {
		t.Errorf("AutomergeReason = %q, want %q", s.AutomergeReason, reasonWorkflowLaunchFailed)
	}
}

// Exit 3 counts as dispatched for ci-repair and, since #1472, babysit-review
// (the nonce is saved and the keys are launched); a babysit-attention launch
// that exits 3 is still a failed launch.
func TestTickWindowSpawnedIsStillAFailureOutsideTheFiniteWorkers(t *testing.T) {
	var calls [][]string
	withCommands(t, ciRepairTickResponses("sha-new"), &calls)
	stubCenciRunExit(t, &calls, 3, "cenci run: tmux window already spawned")
	s := ciRepairSeedState()
	s.FixAttempts = fixCap

	if _, _, err := tick(&s); err == nil {
		t.Fatal("tick: err = nil, want a babysit-attention exit 3 to stay a launch failure")
	}
	if s.CICapNotified {
		t.Errorf("CICapNotified = true, want false after a failed babysit-attention launch")
	}
}

// The retry-cap path launches the interactive babysit-attention with its
// unchanged argument; since #1456 it pauses only CI repair, so the tick itself
// succeeds. Since #1457 it waits while the last worker is still live: that
// tick opens nothing, and the first tick after the pane ends opens it.
func TestTickCIRetryCapLaunchesAttentionUnchanged(t *testing.T) {
	var calls [][]string
	withCommands(t, append(ciRepairTickResponses("sha-new"), ciRepairTickResponses("sha-new")...), &calls)
	stubPanes(t, panesByTick(liveCI(), deadCI()))
	s := ciRepairSeedState()
	s.FixAttempts = fixCap

	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick 1: %v", err)
	}
	if n := countWorkflowLaunches(calls, "babysit-attention"); n != 0 || s.CIRepairPaused || s.CICapNotified {
		t.Fatalf("tick 1 with a live worker: attention launches=%d CIRepairPaused=%v CICapNotified=%v, want 0/false/false", n, s.CIRepairPaused, s.CICapNotified)
	}
	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick 2 err = %v, want nil: the cap pauses CI repair, not the supervisor", err)
	}
	if !s.CIRepairPaused || !s.CICapNotified {
		t.Errorf("CIRepairPaused/CICapNotified = %v/%v, want true/true", s.CIRepairPaused, s.CICapNotified)
	}
	if n := countWorkflowLaunches(calls, "ci-repair"); n != 0 {
		t.Errorf("ci-repair launches = %d, want 0 at the cap", n)
	}
	arg, ok := launchArg(calls, "babysit-attention")
	if !ok || arg != "42 CI retry cap reached" {
		t.Errorf("babysit-attention arg = %q (found %v), want %q", arg, ok, "42 CI retry cap reached")
	}
}

// -- #1472: ordinary PR discussion, receipts and the finite babysit-review worker --

const (
	humanBody  = "please also cover the empty input"
	maintainer = "maintainer"
	humanLogin = "alice"
)

// humanComment renders a never-edited human discussion comment; every comment
// shares one created_at/updated_at pair on purpose (equal timestamps).
func humanComment(id int64, body string) string {
	return humanCommentBy(id, humanLogin, body)
}

// humanCommentBy is humanComment authored by login.
func humanCommentBy(id int64, login, body string) string {
	return discussionJSON(id, login, body, "2026-11-10T11:00:00Z", "2026-11-10T11:00:00Z")
}

// reviewState is a supervisor for PR 42 with a recorded session and directory.
func reviewState() State {
	return State{PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 300, CurrentDelaySeconds: 900, LaunchSession: "work", LaunchDir: ownedRepoDir}
}

// outstandingReviewState is reviewState with discussion:11 launched to a
// babysit-review worker (nonce testReviewNonce) and no receipt yet.
func outstandingReviewState() State {
	s := reviewState()
	s.PendingKeys = []string{"discussion:11"}
	s.LaunchedKeys = []string{"discussion:11"}
	s.DiscussionRevisions = map[string]string{"discussion:11": bodyRevision(humanBody)}
	s.ReviewLaunch = &reviewLaunchRecord{Nonce: testReviewNonce, LaunchedAt: testLaunchAt, Keys: []string{"discussion:11"}, TrustedKeys: []string{"discussion:11"}}
	return s
}

// serveReceipt serves discussion:11 and a receipt for it with outcome, posted by
// a maintainer who has write permission.
func serveReceipt(t *testing.T, outcome string) {
	t.Helper()
	servePermission(t, maintainer, "write")
	body := testReceiptBody(testReviewNonce, testReceiptHead, receiptEntry{ID: 11, Revision: bodyRevision(humanBody), Outcome: outcome})
	serveDiscussion(t, humanComment(11, humanBody), discussionJSON(12, maintainer, body, afterLaunch, afterLaunch))
}

// automergeOnResponses scripts one tick on an eligible PR whose automerge chain
// stops at the review stage: pr view, green checks, comments, reviews, labels.
func automergeOnResponses() []string {
	return []string{automergeEligiblePR(), ciCapGreen, `[]`, `[]`, sizedLabelsOK}
}

func graphqlCalls(calls [][]string) int {
	n := 0
	for _, c := range calls {
		if len(c) > 2 && c[0] == "gh" && c[1] == "api" && c[2] == "graphql" {
			n++
		}
	}
	return n
}

func liveReview() string { return paneRowOf("42-babysit-review", false, ownedRepoDir) }

// tickOK runs one tick and fails the test on an error.
func tickOK(t *testing.T, s *State) {
	t.Helper()
	if _, _, err := tick(s); err != nil {
		t.Fatalf("tick: %v", err)
	}
}

// AC: a human PR conversation comment becomes a pending discussion key bound to
// its body revision; automerge holds on it; exactly one babysit-review launch
// carries the nonce and the revision; a discussion-only state never reads
// review threads.
func TestTickDiscussionCommentBecomesPendingAndLaunchesBabysitReviewOnce(t *testing.T) {
	withFleetAutomergeEnabled(t, true)
	var calls [][]string
	withCommands(t, automergeOnResponses(), &calls)
	withReviewSeams(t, testLaunchAt, testReviewNonce)
	serveDiscussion(t, humanComment(11, humanBody))
	s := reviewState()

	tickOK(t, &s)

	rev := bodyRevision(humanBody)
	if !reflect.DeepEqual(s.PendingKeys, []string{"discussion:11"}) || !reflect.DeepEqual(s.LaunchedKeys, []string{"discussion:11"}) {
		t.Fatalf("pending/launched = %v/%v, want [discussion:11] both", s.PendingKeys, s.LaunchedKeys)
	}
	if !reflect.DeepEqual(s.DiscussionRevisions, map[string]string{"discussion:11": rev}) {
		t.Errorf("DiscussionRevisions = %v, want discussion:11 at %s", s.DiscussionRevisions, rev)
	}
	if s.AutomergeReason != reasonReviewPending {
		t.Errorf("AutomergeReason = %q, want %q", s.AutomergeReason, reasonReviewPending)
	}
	if n := countWorkflowLaunches(calls, "babysit-review"); n != 1 {
		t.Fatalf("babysit-review launches = %d, want exactly 1: %#v", n, calls)
	}
	if arg, _ := launchArg(calls, "babysit-review"); arg != "42 --receipt-nonce "+testReviewNonce+" discussion:11="+rev {
		t.Errorf("launch argument = %q, want the pr, the nonce and discussion:11=<revision>", arg)
	}
	if n := countWorkflowLaunches(calls, "address-review"); n != 0 {
		t.Errorf("address-review launches = %d, want 0: the supervisor no longer launches the interactive workflow", n)
	}
	// #1539: the launch records the PR head it started from (automergeEligiblePR's).
	want := &reviewLaunchRecord{Nonce: testReviewNonce, LaunchedAt: testLaunchAt, Keys: []string{"discussion:11"}, TrustedKeys: []string{"discussion:11"}, HeadSHA: "abc"}
	if !reflect.DeepEqual(s.ReviewLaunch, want) {
		t.Errorf("ReviewLaunch = %+v, want %+v", s.ReviewLaunch, want)
	}
	if n := graphqlCalls(calls); n != 0 {
		t.Errorf("gh api graphql calls = %d, want 0 for a discussion-only state", n)
	}
}

// AC: an unreadable discussion read leaves every key byte-identical and records
// the named reason, never an empty discussion set.
func TestTickDiscussionUnreadableLeavesKeysUntouchedAndRecordsTheReason(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		err  error
	}{
		{"gh exits non-zero", "", errors.New("exit status 1")},
		{"page does not decode", "not json", nil},
		{"object without id", `[{"user":{"login":"a"},"body":"x"}]`, nil},
		{"object without user.login", `[{"id":5,"user":{},"body":"x"}]`, nil},
		{"object without body", `[{"id":5,"user":{"login":"a"}}]`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withFleetAutomergeEnabled(t, true)
			var calls [][]string
			withCommands(t, []string{openPR(), ciCapGreen, `[]`, `[]`}, &calls)
			serveDiscussionBody(t, tc.body, tc.err)
			s := outstandingReviewState()
			s.AddressedKeys = []string{"discussion:9"}
			before := s

			if _, _, err := tick(&s); err == nil {
				t.Fatal("tick: err = nil, want the unreadable discussion to fail the tick")
			}
			if !reflect.DeepEqual(s.PendingKeys, before.PendingKeys) || !reflect.DeepEqual(s.AddressedKeys, before.AddressedKeys) || !reflect.DeepEqual(s.LaunchedKeys, before.LaunchedKeys) {
				t.Errorf("keys changed on an unreadable read: pending %v addressed %v launched %v", s.PendingKeys, s.AddressedKeys, s.LaunchedKeys)
			}
			if s.AutomergeReason != reasonUpstreamDiscussionUnreadable {
				t.Errorf("AutomergeReason = %q, want %q", s.AutomergeReason, reasonUpstreamDiscussionUnreadable)
			}
			if n := countWorkflowLaunches(calls, "babysit-review"); n != 0 {
				t.Errorf("babysit-review launches = %d, want 0", n)
			}
		})
	}
}

// AC (Q&A 13): a discussion read the page cap cut short holds with its own
// reason, mutates no discussion state, consumes no receipt and launches nothing,
// while the comment:/review: reconcile pass runs unchanged.
func TestTickDiscussionTruncatedReadHoldsWithoutDiscussionMutation(t *testing.T) {
	withFleetAutomergeEnabled(t, true)
	var calls [][]string
	withCommands(t, []string{automergeEligiblePR(), ciCapGreen, `[]`, `[]`, resolvedThreadFor(7), sizedLabelsOK}, &calls)
	withReviewSeams(t, testLaunchAt, testWrongNonce)
	servePermission(t, maintainer, "write")
	receipt := testReceiptBody(testReviewNonce, testReceiptHead, receiptEntry{ID: 11, Revision: bodyRevision(humanBody), Outcome: "addressed"})
	page := []string{humanComment(11, humanBody), discussionJSON(12, maintainer, receipt, afterLaunch, afterLaunch)}
	for id := int64(100); len(page) < feedbackPageSize; id++ {
		page = append(page, humanComment(id, "filler"))
	}
	serveDiscussionBody(t, jsonArray(page...), nil)
	s := outstandingReviewState()
	s.PendingKeys = []string{"comment:7", "discussion:11"}
	s.LaunchedKeys = []string{"comment:7"}
	before := s

	tickOK(t, &s)

	if !reflect.DeepEqual(s.PendingKeys, []string{"discussion:11"}) || !reflect.DeepEqual(s.AddressedKeys, []string{"comment:7"}) {
		t.Errorf("pending/addressed = %v/%v, want the resolved thread moved and discussion:11 untouched", s.PendingKeys, s.AddressedKeys)
	}
	if !reflect.DeepEqual(s.DiscussionRevisions, before.DiscussionRevisions) || !reflect.DeepEqual(s.ReviewLaunch, before.ReviewLaunch) || len(s.ConsumedReviewNonces) != 0 || len(s.DiscussionReceipts) != 0 {
		t.Errorf("discussion state changed on a truncated read: %+v", s)
	}
	if s.AutomergeReason != reasonDiscussionReadTruncated {
		t.Errorf("AutomergeReason = %q, want %q", s.AutomergeReason, reasonDiscussionReadTruncated)
	}
	if n := countWorkflowLaunches(calls, "babysit-review"); n != 0 {
		t.Errorf("babysit-review launches = %d, want 0 on a truncated read", n)
	}
}

// An incomplete read could turn a comment it never reached into a deletion, so an
// addressed discussion key the page leaves out keeps its AddressedKeys,
// DiscussionRevisions and DiscussionReceipts entries: only a complete read prunes.
func TestTickDiscussionTruncatedReadKeepsADeletedAddressedKey(t *testing.T) {
	withFleetAutomergeEnabled(t, true)
	var calls [][]string
	withCommands(t, automergeOnResponses(), &calls)
	withReviewSeams(t, testLaunchAt, testWrongNonce)
	page := []string{}
	for id := int64(100); len(page) < feedbackPageSize; id++ {
		page = append(page, humanComment(id, "filler"))
	}
	serveDiscussionBody(t, jsonArray(page...), nil)
	s := reviewState()
	rev := bodyRevision(humanBody)
	receipt := discussionReceipt{CommentID: 9, Revision: rev, Outcome: "addressed", Source: receiptSourceReceipt}
	s.AddressedKeys = []string{"discussion:9"}
	s.DiscussionRevisions = map[string]string{"discussion:9": rev}
	s.DiscussionReceipts = map[string]discussionReceipt{"discussion:9": receipt}

	tickOK(t, &s)

	if s.AutomergeReason != reasonDiscussionReadTruncated {
		t.Errorf("AutomergeReason = %q, want %q", s.AutomergeReason, reasonDiscussionReadTruncated)
	}
	if !reflect.DeepEqual(s.AddressedKeys, []string{"discussion:9"}) || len(s.PendingKeys) != 0 {
		t.Errorf("addressed/pending = %v/%v, want discussion:9 still addressed", s.AddressedKeys, s.PendingKeys)
	}
	if !reflect.DeepEqual(s.DiscussionRevisions, map[string]string{"discussion:9": rev}) {
		t.Errorf("DiscussionRevisions = %v, want discussion:9 kept at %s", s.DiscussionRevisions, rev)
	}
	if !reflect.DeepEqual(s.DiscussionReceipts, map[string]discussionReceipt{"discussion:9": receipt}) {
		t.Errorf("DiscussionReceipts = %v, want discussion:9's receipt kept", s.DiscussionReceipts)
	}
}

// AC: a valid receipt addresses exactly the keys it lists with addressed or
// no-action; the state records the evidence and the nonce is consumed.
func TestTickDiscussionValidReceiptAddressesTheListedKey(t *testing.T) {
	for _, outcome := range []string{"addressed", "no-action"} {
		t.Run(outcome, func(t *testing.T) {
			var calls [][]string
			withCommands(t, []string{openPR(), ciCapGreen, `[]`, `[]`}, &calls)
			serveReceipt(t, outcome)
			s := outstandingReviewState()

			tickOK(t, &s)

			if len(s.PendingKeys) != 0 || !reflect.DeepEqual(s.AddressedKeys, []string{"discussion:11"}) || len(s.LaunchedKeys) != 0 {
				t.Fatalf("pending/addressed/launched = %v/%v/%v, want discussion:11 addressed and out of launched", s.PendingKeys, s.AddressedKeys, s.LaunchedKeys)
			}
			want := map[string]discussionReceipt{"discussion:11": {CommentID: 11, Revision: bodyRevision(humanBody), HeadSHA: testReceiptHead, Outcome: outcome, ReceiptCommentID: 12, Source: receiptSourceReceipt}}
			if !reflect.DeepEqual(s.DiscussionReceipts, want) {
				t.Errorf("DiscussionReceipts = %+v, want %+v", s.DiscussionReceipts, want)
			}
			if !reflect.DeepEqual(s.ConsumedReviewNonces, map[string]int64{testReviewNonce: 12}) {
				t.Errorf("ConsumedReviewNonces = %v, want the nonce consumed by comment 12", s.ConsumedReviewNonces)
			}
			if s.ReviewLaunch != nil {
				t.Errorf("ReviewLaunch = %+v, want cleared: consumed and the window has ended", s.ReviewLaunch)
			}
			if n := countWorkflowLaunches(calls, "babysit-review"); n != 0 {
				t.Errorf("babysit-review launches = %d, want 0 once addressed", n)
			}
		})
	}
}

// AC: blocked and failed keys stay pending and launched (no relaunch), the status
// is needs-input and the hold names `cenci babysit resolve`.
func TestTickDiscussionBlockedReceiptKeepsTheKeyPendingAndNeedsInput(t *testing.T) {
	for _, outcome := range []string{"blocked", "failed"} {
		t.Run(outcome, func(t *testing.T) {
			withFleetAutomergeEnabled(t, true)
			var calls [][]string
			withCommands(t, append(automergeOnResponses(), automergeOnResponses()...), &calls)
			serveReceipt(t, outcome)
			s := outstandingReviewState()

			tickOK(t, &s)
			tickOK(t, &s)

			if !reflect.DeepEqual(s.PendingKeys, []string{"discussion:11"}) || !reflect.DeepEqual(s.LaunchedKeys, []string{"discussion:11"}) {
				t.Fatalf("pending/launched = %v/%v, want discussion:11 still both", s.PendingKeys, s.LaunchedKeys)
			}
			if s.Status != "needs-input" {
				t.Errorf("Status = %q, want needs-input recomputed every tick", s.Status)
			}
			if !strings.Contains(s.AutomergeDetail, "cenci babysit resolve 42 discussion:11") {
				t.Errorf("AutomergeDetail = %q, want it to name `cenci babysit resolve 42 discussion:11`", s.AutomergeDetail)
			}
			if s.DiscussionReceipts["discussion:11"].Outcome != outcome {
				t.Errorf("recorded receipt = %+v, want outcome %s", s.DiscussionReceipts["discussion:11"], outcome)
			}
			if n := countWorkflowLaunches(calls, "babysit-review"); n != 0 {
				t.Errorf("babysit-review launches = %d, want 0: no relaunch for the same revision", n)
			}
		})
	}
}

// Edge case: a receipt posted while its pane is still live addresses its keys,
// but automerge stays held until the pane ends.
func TestTickDiscussionReceiptWhileThePaneIsLiveStillHoldsAutomerge(t *testing.T) {
	withFleetAutomergeEnabled(t, true)
	var calls [][]string
	withCommands(t, automergeOnResponses(), &calls)
	stubPanes(t, panesAlways(liveReview()))
	serveReceipt(t, "addressed")
	s := outstandingReviewState()

	tickOK(t, &s)

	if !reflect.DeepEqual(s.AddressedKeys, []string{"discussion:11"}) || len(s.PendingKeys) != 0 {
		t.Errorf("pending/addressed = %v/%v, want discussion:11 addressed", s.PendingKeys, s.AddressedKeys)
	}
	if s.AutomergeReason != reasonRepairWorkerLive {
		t.Errorf("AutomergeReason = %q, want %q while 42-babysit-review is live", s.AutomergeReason, reasonRepairWorkerLive)
	}
	if s.ReviewLaunch == nil {
		t.Error("ReviewLaunch cleared while the window is live, want it kept until the window ends")
	}
}

// AC/edge cases: a receipt with a wrong, spoofed or already-used nonce, or from an
// author without write permission, addresses nothing; each rejection is recorded
// in automergeDetail.
func TestTickDiscussionRejectedReceiptsAddressNothingAndAreRecorded(t *testing.T) {
	withFleetAutomergeEnabled(t, true)
	var calls [][]string
	withCommands(t, automergeOnResponses(), &calls)
	servePermission(t, maintainer, "write")
	entry := receiptEntry{ID: 11, Revision: bodyRevision(humanBody), Outcome: "addressed"}
	serveDiscussion(t,
		humanComment(11, humanBody),
		discussionJSON(21, maintainer, testReceiptBody(testWrongNonce, testReceiptHead, entry), afterLaunch, afterLaunch),
		discussionJSON(22, "stranger", testReceiptBody(testReviewNonce, testReceiptHead, entry), afterLaunch, afterLaunch),
		discussionJSON(23, maintainer, testReceiptBody("ffffffffffffffffffffffffffffffff", testReceiptHead, entry), afterLaunch, afterLaunch),
	)
	s := outstandingReviewState()
	s.ConsumedReviewNonces = map[string]int64{"ffffffffffffffffffffffffffffffff": 99}

	tickOK(t, &s)

	if !reflect.DeepEqual(s.PendingKeys, []string{"discussion:11"}) || len(s.AddressedKeys) != 0 {
		t.Fatalf("pending/addressed = %v/%v, want nothing addressed", s.PendingKeys, s.AddressedKeys)
	}
	if got := s.ConsumedReviewNonces[testReviewNonce]; got != 0 {
		t.Errorf("outstanding nonce consumed by comment %d, want it left outstanding", got)
	}
	for _, rejection := range []string{
		receiptRejection{CommentID: 21, Reason: receiptRejectNonceUnknown}.String(),
		receiptRejection{CommentID: 22, Reason: receiptRejectNoWritePermission}.String(),
		receiptRejection{CommentID: 23, Reason: receiptRejectNonceConsumed}.String(),
	} {
		if !strings.Contains(s.AutomergeDetail, rejection) {
			t.Errorf("AutomergeDetail = %q, want the rejection %q", s.AutomergeDetail, rejection)
		}
	}
}

// AC: a window that ended without a valid receipt leaves its keys pending and
// launched (no relaunch for the same revision) and holds under its own reason,
// naming `cenci babysit resolve`.
func TestTickDiscussionEndedWithoutReceiptHoldsAndDoesNotRelaunch(t *testing.T) {
	withFleetAutomergeEnabled(t, true)
	var calls [][]string
	withCommands(t, append(automergeOnResponses(), automergeOnResponses()...), &calls)
	serveDiscussion(t, humanComment(11, humanBody))
	s := outstandingReviewState()

	tickOK(t, &s)
	tickOK(t, &s)

	if !reflect.DeepEqual(s.PendingKeys, []string{"discussion:11"}) || !reflect.DeepEqual(s.LaunchedKeys, []string{"discussion:11"}) {
		t.Errorf("pending/launched = %v/%v, want discussion:11 kept in both", s.PendingKeys, s.LaunchedKeys)
	}
	if s.AutomergeReason != reasonReviewWorkerEndedWithoutReceipt {
		t.Errorf("AutomergeReason = %q, want %q", s.AutomergeReason, reasonReviewWorkerEndedWithoutReceipt)
	}
	if !strings.Contains(s.AutomergeDetail, "cenci babysit resolve 42 discussion:11") {
		t.Errorf("AutomergeDetail = %q, want it to name `cenci babysit resolve 42 discussion:11`", s.AutomergeDetail)
	}
	if n := countWorkflowLaunches(calls, "babysit-review"); n != 0 {
		t.Errorf("babysit-review launches = %d, want 0: no relaunch for the same revision", n)
	}
}

// AC: an addressed key whose comment is edited (new body SHA-256) goes back to
// pending under `review feedback reopened`, and a new launch carries the new
// revision.
func TestTickDiscussionEditedAddressedCommentReopensAndRelaunches(t *testing.T) {
	withFleetAutomergeEnabled(t, true)
	var calls [][]string
	withCommands(t, automergeOnResponses(), &calls)
	withReviewSeams(t, testLaunchAt, testWrongNonce)
	const edited = "actually, handle the nil case too"
	serveDiscussion(t, humanComment(11, edited))
	s := reviewState()
	s.AddressedKeys = []string{"discussion:11"}
	s.DiscussionRevisions = map[string]string{"discussion:11": bodyRevision(humanBody)}
	s.DiscussionReceipts = map[string]discussionReceipt{"discussion:11": {CommentID: 11, Revision: bodyRevision(humanBody), Outcome: "addressed", ReceiptCommentID: 12, Source: receiptSourceReceipt}}

	tickOK(t, &s)

	if !reflect.DeepEqual(s.PendingKeys, []string{"discussion:11"}) || len(s.AddressedKeys) != 0 {
		t.Fatalf("pending/addressed = %v/%v, want the edited key reopened", s.PendingKeys, s.AddressedKeys)
	}
	if s.AutomergeReason != reasonFeedbackReopened {
		t.Errorf("AutomergeReason = %q, want %q", s.AutomergeReason, reasonFeedbackReopened)
	}
	if arg, ok := launchArg(calls, "babysit-review"); !ok || !strings.HasSuffix(arg, "discussion:11="+bodyRevision(edited)) {
		t.Errorf("launch argument = %q (found %v), want discussion:11 at the edited revision", arg, ok)
	}
	if s.DiscussionRevisions["discussion:11"] != bodyRevision(edited) {
		t.Errorf("DiscussionRevisions = %v, want the edited revision recorded", s.DiscussionRevisions)
	}
}

// AC: an edit of a pending, already-launched key leaves LaunchedKeys, so a new
// episode launches (superseding the old nonce).
func TestTickDiscussionEditedLaunchedKeyRelaunchesAndSupersedesTheNonce(t *testing.T) {
	var calls [][]string
	withCommands(t, openPR2(), &calls)
	withReviewSeams(t, testLaunchAt.Add(time.Hour), testWrongNonce)
	const edited = "actually, handle the nil case too"
	serveDiscussion(t, humanComment(11, edited))
	s := outstandingReviewState()

	tickOK(t, &s)

	if arg, ok := launchArg(calls, "babysit-review"); !ok || arg != "42 --receipt-nonce "+testWrongNonce+" discussion:11="+bodyRevision(edited) {
		t.Fatalf("launch argument = %q (found %v), want a relaunch at the edited revision with the new nonce", arg, ok)
	}
	if s.ReviewLaunch == nil || s.ReviewLaunch.Nonce != testWrongNonce {
		t.Errorf("ReviewLaunch = %+v, want the new launch", s.ReviewLaunch)
	}
	// #1539 (planning Q&A 7): the superseded nonce is recorded with comment id 0,
	// then the tick-end prune drops it at once because no receipt comment on the PR
	// carries it; a late receipt for it is still rejected (as not the outstanding
	// launch's), and one already on the PR keeps it recorded (discussion_test.go).
	if _, ok := s.ConsumedReviewNonces[testReviewNonce]; ok {
		t.Errorf("ConsumedReviewNonces = %v, want the superseded, uncarried nonce pruned", s.ConsumedReviewNonces)
	}
}

func openPR2() []string { return []string{openPR(), ciCapGreen, `[]`, `[]`} }

// AC: two comments with identical timestamps arriving on different ticks are both
// pending (a seen-set of ids, not a `>=` watermark).
func TestTickDiscussionEqualTimestampsOnDifferentTicksAreBothDetected(t *testing.T) {
	var calls [][]string
	withCommands(t, append(openPR2(), openPR2()...), &calls)
	serveDiscussion(t, humanComment(11, "first"))
	s := reviewState()
	tickOK(t, &s)
	serveDiscussion(t, humanComment(11, "first"), humanComment(12, "second"))

	tickOK(t, &s)

	if !reflect.DeepEqual(s.PendingKeys, []string{"discussion:11", "discussion:12"}) {
		t.Errorf("PendingKeys = %v, want both discussion comments", s.PendingKeys)
	}
}

// Edge cases: a deleted pending key holds as unknown; a deleted addressed key is
// pruned with no hold; bot comments and cenci-banner comments never become keys; a
// PR with no discussion is quiet and skips the pane probe.
func TestTickDiscussionDeletedExcludedAndQuietCases(t *testing.T) {
	t.Run("a deleted pending key holds as unknown", func(t *testing.T) {
		withFleetAutomergeEnabled(t, true)
		var calls [][]string
		withCommands(t, automergeOnResponses(), &calls)
		serveDiscussion(t)
		s := outstandingReviewState()
		tickOK(t, &s)
		if s.AutomergeReason != reasonReviewStateUnknown || !reflect.DeepEqual(s.PendingKeys, []string{"discussion:11"}) {
			t.Errorf("reason %q pending %v, want %q with the key still pending", s.AutomergeReason, s.PendingKeys, reasonReviewStateUnknown)
		}
	})
	t.Run("a deleted addressed key is pruned with no hold", func(t *testing.T) {
		withFleetAutomergeEnabled(t, true)
		var calls [][]string
		withCommands(t, automergeOnResponses(), &calls)
		serveDiscussion(t)
		s := reviewState()
		s.AddressedKeys = []string{"discussion:11"}
		s.DiscussionRevisions = map[string]string{"discussion:11": bodyRevision(humanBody)}
		tickOK(t, &s)
		if len(s.AddressedKeys) != 0 || len(s.PendingKeys) != 0 || !hasCondition(s.AutomergeConditions, "review", true) {
			t.Errorf("addressed %v pending %v review-stage conditions %v, want the key pruned and no hold", s.AddressedKeys, s.PendingKeys, s.AutomergeConditions)
		}
		if _, ok := s.DiscussionRevisions["discussion:11"]; ok {
			t.Errorf("DiscussionRevisions = %v, want discussion:11 pruned with its addressed key", s.DiscussionRevisions)
		}
	})
	t.Run("bot and banner comments never become keys", func(t *testing.T) {
		var calls [][]string
		withCommands(t, openPR2(), &calls)
		banner := "> 🤖 **cenci** — review reply posted by `/cenci:address-review` (posting replies).\n\nre-checking"
		serveDiscussion(t, discussionJSON(31, "dependabot[bot]", "bump", "2026-11-10T11:00:00Z", "2026-11-10T11:00:00Z"), discussionJSON(32, "alice", banner, "2026-11-10T11:00:00Z", "2026-11-10T11:00:00Z"))
		s := reviewState()
		tickOK(t, &s)
		if len(s.PendingKeys) != 0 || len(s.DiscussionRevisions) != 0 || countWorkflowLaunches(calls, "babysit-review") != 0 {
			t.Errorf("pending %v revisions %v launches %d, want a quiet tick", s.PendingKeys, s.DiscussionRevisions, countWorkflowLaunches(calls, "babysit-review"))
		}
	})
	t.Run("zero comments is quiet and never probes", func(t *testing.T) {
		var calls [][]string
		withCommands(t, openPR2(), &calls)
		reads := stubPanes(t, panesAlways(noWorkerInventory))
		s := reviewState()
		tickOK(t, &s)
		if len(*reads) != 0 || countWorkflowLaunches(calls, "babysit-review") != 0 {
			t.Errorf("pane reads %v launches %d, want a quiet tick with no probe", *reads, countWorkflowLaunches(calls, "babysit-review"))
		}
		if s.CurrentDelaySeconds <= s.IntervalSeconds {
			t.Errorf("CurrentDelaySeconds = %d, want it backed off past %d", s.CurrentDelaySeconds, s.IntervalSeconds)
		}
	})
}

// Priority and one writer per PR: a live babysit-review pane suppresses every
// other branch writer; a discussion comment created while it is live is pending
// and unlaunched; a conflict seen while it is live records the episode and the
// first tick after it ends launches merge-repair first.
func TestTickLiveBabysitReviewWindowSuppressesEveryOtherWriter(t *testing.T) {
	failingDirty := func(head string) []string { return []string{conflictingOpenPR(head), ciCapFailing, `[]`, `[]`} }
	failingClean := func(head string) []string { return []string{cleanOpenPR(head), ciCapFailing, `[]`, `[]`} }
	for _, tc := range []struct {
		name      string
		responses []string
	}{
		{"unchanged head", append(failingClean("sha-a"), failingClean("sha-a")...)},
		{"after a head change", append(failingClean("sha-a"), failingClean("sha-b")...)},
		{"conflicting", append(failingDirty("sha-a"), failingDirty("sha-b")...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls [][]string
			withCommands(t, tc.responses, &calls)
			stubPanes(t, panesAlways(liveReview()))
			serveDiscussion(t, humanComment(11, humanBody))
			s := outstandingReviewState()
			s.DiscussionRevisions = nil
			s.PendingKeys, s.LaunchedKeys = nil, nil

			tickOK(t, &s)
			tickOK(t, &s)

			if got := runOrder(calls); len(got) != 0 {
				t.Errorf("cenci run calls = %q, want none while 42-babysit-review is live", got)
			}
			if !reflect.DeepEqual(s.PendingKeys, []string{"discussion:11"}) || len(s.LaunchedKeys) != 0 {
				t.Errorf("pending/launched = %v/%v, want the comment pending and unlaunched", s.PendingKeys, s.LaunchedKeys)
			}
		})
	}

	t.Run("conflict then merge-repair first after the window ends", func(t *testing.T) {
		var calls [][]string
		withCommands(t, append(append(failingDirty("sha-a"), failingDirty("sha-a")...), failingDirty("sha-a")...), &calls)
		stubPanes(t, panesByTick(liveReview(), liveReview(), deadReview()))
		serveDiscussion(t, humanComment(11, humanBody))
		s := reviewState()

		tickOK(t, &s)
		if s.ConflictRepairSHA != "sha-a" || len(runOrder(calls)) != 0 {
			t.Fatalf("tick 1: conflictRepairHeadSha %q launches %q, want the episode recorded and nothing launched", s.ConflictRepairSHA, runOrder(calls))
		}
		tickOK(t, &s)
		tickOK(t, &s)
		if got := runOrder(calls); !reflect.DeepEqual(got, []string{"merge-repair"}) {
			t.Errorf("cenci run calls = %q, want exactly merge-repair first after the window ended", got)
		}
	})
}

func deadReview() string { return paneRowOf("42-babysit-review", true, ownedRepoDir) }

// A failing-CI tick with a new discussion comment makes exactly one `cenci run`
// (ci-repair); the first green tick after that window ends launches babysit-review.
func TestTickFailingCIAndNewDiscussionLaunchesOnlyCIRepairFirst(t *testing.T) {
	var calls [][]string
	withCommands(t, append(ciRepairTickResponses("sha-a"), cleanOpenPR("sha-b"), ciCapGreen, `[]`, `[]`), &calls)
	stubPanes(t, panesByTick("", deadCI()))
	serveDiscussion(t, humanComment(11, humanBody))
	s := reviewState()

	tickOK(t, &s)
	if got := runOrder(calls); !reflect.DeepEqual(got, []string{"ci-repair"}) {
		t.Fatalf("tick 1: cenci run calls = %q, want exactly ci-repair", got)
	}
	if !reflect.DeepEqual(s.PendingKeys, []string{"discussion:11"}) || len(s.LaunchedKeys) != 0 {
		t.Errorf("tick 1: pending/launched = %v/%v, want pending and unlaunched", s.PendingKeys, s.LaunchedKeys)
	}
	tickOK(t, &s)
	if got := runOrder(calls); !reflect.DeepEqual(got, []string{"ci-repair", "babysit-review"}) {
		t.Errorf("cenci run calls = %q, want babysit-review on the first tick with no writer live", got)
	}
}

// Launch safety: an unreadable inventory, a vanished session, an address-review
// window, a live same-name window of another repository and exit 3.
func TestTickBabysitReviewLaunchGuards(t *testing.T) {
	t.Run("an unreadable pane inventory launches nothing and records the failure", func(t *testing.T) {
		withFleetAutomergeEnabled(t, true)
		var calls [][]string
		withCommands(t, openPR2(), &calls)
		stubPanes(t, func(int) (string, error) { return "42-babysit-review\t0\n", nil })
		serveDiscussion(t, humanComment(11, humanBody))
		s := reviewState()
		if _, _, err := tick(&s); err == nil {
			t.Fatal("tick: err = nil, want the inventory failure")
		}
		if n := countWorkflowLaunches(calls, "babysit-review"); n != 0 || s.AutomergeReason != reasonWorkflowLaunchFailed || len(s.LaunchedKeys) != 0 {
			t.Errorf("launches %d reason %q launched %v, want 0 / %q / none", n, s.AutomergeReason, s.LaunchedKeys, reasonWorkflowLaunchFailed)
		}
	})
	t.Run("a recorded session that no longer exists launches nothing", func(t *testing.T) {
		withFleetAutomergeEnabled(t, true)
		var calls [][]string
		withCommands(t, openPR2(), &calls)
		tmuxHasSession = func(string, string) (bool, error) { return false, nil }
		serveDiscussion(t, humanComment(11, humanBody))
		s := reviewState()
		if _, _, err := tick(&s); err == nil {
			t.Fatal("tick: err = nil, want the missing-session failure")
		}
		if n := countWorkflowLaunches(calls, "babysit-review"); n != 0 || s.AutomergeReason != reasonWorkflowLaunchFailed {
			t.Errorf("launches %d reason %q, want 0 / %q", n, s.AutomergeReason, reasonWorkflowLaunchFailed)
		}
		if !reflect.DeepEqual(s.PendingKeys, []string{"discussion:11"}) || len(s.LaunchedKeys) != 0 || s.ReviewLaunch != nil {
			t.Errorf("pending/launched/launch = %v/%v/%v, want the key pending and nothing recorded", s.PendingKeys, s.LaunchedKeys, s.ReviewLaunch)
		}
	})
	t.Run("exit 3 counts as dispatched", func(t *testing.T) {
		var calls [][]string
		withCommands(t, openPR2(), &calls)
		stubCenciRunExit(t, &calls, 3, "cenci run: setting automatic-rename off: boom: tmux window already spawned")
		withReviewSeams(t, testLaunchAt, testReviewNonce)
		serveDiscussion(t, humanComment(11, humanBody))
		s := reviewState()
		tickOK(t, &s)
		if !reflect.DeepEqual(s.LaunchedKeys, []string{"discussion:11"}) || s.ReviewLaunch == nil || s.ReviewLaunch.Nonce != testReviewNonce {
			t.Errorf("launched %v launch %+v, want the keys launched and the nonce saved", s.LaunchedKeys, s.ReviewLaunch)
		}
	})
	t.Run("a live window of another repository does not block", func(t *testing.T) {
		var calls [][]string
		withCommands(t, openPR2(), &calls)
		stubGitCommonDir(t, map[string]string{ownedRepoDir: "/repo/root/.git", "/elsewhere/repo": "/elsewhere/repo/.git"})
		stubPanes(t, panesAlways(paneRowOf("42-babysit-review", false, "/elsewhere/repo")))
		serveDiscussion(t, humanComment(11, humanBody))
		s := reviewState()
		tickOK(t, &s)
		if n := countWorkflowLaunches(calls, "babysit-review"); n != 1 {
			t.Errorf("babysit-review launches = %d, want 1: a foreign window never blocks", n)
		}
	})
	t.Run("a live address-review window blocks every launch and automerge", func(t *testing.T) {
		withFleetAutomergeEnabled(t, true)
		var calls [][]string
		withCommands(t, automergeOnResponses(), &calls)
		stubPanes(t, panesAlways(paneRowOf("42-address-review", false, ownedRepoDir)))
		serveDiscussion(t, humanComment(11, humanBody))
		s := reviewState()
		tickOK(t, &s)
		if got := runOrder(calls); len(got) != 0 {
			t.Errorf("cenci run calls = %q, want none while 42-address-review is live", got)
		}
		if s.AutomergeReason != reasonRepairWorkerLive || !strings.Contains(s.AutomergeDetail, "work:42-address-review") || !strings.Contains(s.AutomergeDetail, "close it once its edits are preserved") {
			t.Errorf("reason %q detail %q, want the live hold naming the window and the close instruction", s.AutomergeReason, s.AutomergeDetail)
		}
	})
}

// Q&A 5: a launch carries at most maxReviewLaunchKeys discussion keys; the rest
// stay pending and unlaunched for a later tick.
func TestTickBabysitReviewLaunchCarriesAtMostFortyDiscussionKeys(t *testing.T) {
	var calls [][]string
	withCommands(t, openPR2(), &calls)
	withReviewSeams(t, testLaunchAt, testReviewNonce)
	var comments []string
	for id := int64(1); id <= 45; id++ {
		comments = append(comments, humanComment(id, fmt.Sprintf("comment %d", id)))
	}
	serveDiscussion(t, comments...)
	s := reviewState()

	tickOK(t, &s)

	arg, _ := launchArg(calls, "babysit-review")
	if n := strings.Count(arg, "discussion:"); n != maxReviewLaunchKeys {
		t.Errorf("launch carries %d discussion keys, want %d", n, maxReviewLaunchKeys)
	}
	if len(s.PendingKeys) != 45 || len(s.LaunchedKeys) != 40 {
		t.Errorf("pending %d launched %d, want 45 pending and 40 launched", len(s.PendingKeys), len(s.LaunchedKeys))
	}
}

// Save and reload preserve the new discussion fields exactly; a v2 file without
// them loads with an empty seen-set and its first tick re-detects every human
// discussion comment.
func TestStateDiscussionFieldsRoundTripAndV2UpgradeRedetects(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	want := outstandingReviewState()
	want.SchemaVersion = stateSchemaVersion
	want.AddressedKeys = []string{"discussion:9"}
	want.DiscussionReceipts = map[string]discussionReceipt{"discussion:9": {CommentID: 9, Revision: strings.Repeat("a", 64), HeadSHA: testReceiptHead, Outcome: "no-action", ReceiptCommentID: 8, Source: receiptSourceHumanCLI}}
	want.ConsumedReviewNonces = map[string]int64{testWrongNonce: 8, "cccccccccccccccccccccccccccccccc": 0}
	if err := save(path, want); err != nil {
		t.Fatal(err)
	}
	got, err := readStateStrict(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("reloaded state differs:\n got %+v\nwant %+v", got, want)
	}

	v2 := filepath.Join(t.TempDir(), "v2.json")
	if err := os.WriteFile(v2, []byte(`{"schemaVersion":2,"pr":"42","repo":"o/r","agent":"codex","status":"running"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := readStateStrict(v2)
	if err != nil || len(s.DiscussionRevisions) != 0 {
		t.Fatalf("v2 load: %v revisions %v, want an empty seen-set", err, s.DiscussionRevisions)
	}
	var calls [][]string
	withCommands(t, openPR2(), &calls)
	serveDiscussion(t, humanComment(11, "one"), humanComment(12, "two"))
	s.LaunchSession, s.LaunchDir = "work", ownedRepoDir
	tickOK(t, &s)
	if !reflect.DeepEqual(s.PendingKeys, []string{"discussion:11", "discussion:12"}) {
		t.Errorf("PendingKeys = %v, want every human discussion comment re-detected", s.PendingKeys)
	}
}

// -- #870: the automerge grant pin ---------------------------------------------

// armAt runs the arming parent (the detaching `cenci babysit <pr>` invocation)
// for PR pr in dir over a stubbed gh that serves view for every `pr view` (an
// empty view fails the read, like an unreachable network). It returns the state
// and the raw state file exactly as they stood when the supervisor was started,
// the one point guaranteed to run only after the parent's own save.
func armAt(t *testing.T, dir, pr, view string) (State, []byte) {
	t.Helper()
	t.Setenv("CENCI_SANDBOX", "")
	t.Setenv("CENCI_BABYSIT_SUPERVISOR", "")
	originalCommand, originalExecGh := command, execGh
	originalSession, originalStart := currentTmuxSession, startSupervisor
	t.Cleanup(func() {
		command, execGh = originalCommand, originalExecGh
		currentTmuxSession, startSupervisor = originalSession, originalStart
	})
	command = func(name string, args ...string) ([]byte, error) {
		if name == "git" {
			return []byte("/repo/root\n"), nil
		}
		return []byte(""), nil
	}
	execGh = func(args ...string) (string, string, error) {
		switch {
		case len(args) > 0 && args[0] == "repo":
			return "o/r\n", "", nil
		case len(args) > 1 && args[0] == "pr" && args[1] == "view":
			if view == "" {
				return "", "", errors.New("exit status 1")
			}
			return view, "", nil
		}
		return "", "", nil
	}
	currentTmuxSession = func() (string, error) { return "host-session", nil }
	var atStart State
	var raw []byte
	started := false
	startSupervisor = func(*exec.Cmd) error {
		started = true
		path := statePath(dir, "o/r", pr)
		atStart, raw = load(path), readFileBytes(t, path)
		return nil
	}
	if err := Run(Options{PR: pr, Agent: "claude", StateDir: dir, Interval: time.Minute}); err != nil {
		t.Fatalf("Run (arm PR %s): %v", pr, err)
	}
	if !started {
		t.Fatalf("the supervisor for PR %s was never started", pr)
	}
	return atStart, raw
}

// rawPin decodes the `automergePin` object of a raw state file, so a test sees
// the persisted JSON keys rather than the Go struct's view of them.
func rawPin(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("state file is not JSON: %v", err)
	}
	pin, ok := doc["automergePin"].(map[string]any)
	if !ok {
		t.Fatalf("state file has no automergePin object: %s", raw)
	}
	return pin
}

func requirePinnedRecently(t *testing.T, label string, pin *automergePin) {
	t.Helper()
	if pin == nil {
		t.Fatalf("%s: AutomergePin is nil", label)
	}
	if age := time.Since(pin.PinnedAt); pin.PinnedAt.IsZero() || age < 0 || age > time.Minute {
		t.Errorf("%s: pinnedAt = %v, want the time the pin was taken", label, pin.PinnedAt)
	}
}

// AC: arming with a successful `gh pr view` and no pin writes `automergePin`
// to the state file before the supervisor is started; the closing issues are
// sorted ascending and de-duplicated, and the persisted keys are the documented
// ones.
func TestRunParentArmPinsTheSortedDedupedGrantInputsBeforeStart(t *testing.T) {
	view := grantPRBody("main", grantNotFork, 12, 9, 9)

	atStart, raw := armAt(t, t.TempDir(), "42", view)

	requirePin(t, "state before Start", atStart.AutomergePin, "main", 9, 12)
	requirePinnedRecently(t, "state before Start", atStart.AutomergePin)
	pin := rawPin(t, raw)
	if !reflect.DeepEqual(pin["closingIssues"], []any{float64(9), float64(12)}) || pin["baseRef"] != "main" {
		t.Errorf("persisted automergePin = %v, want closingIssues [9 12] and baseRef main", pin)
	}
	if _, ok := pin["pinnedAt"].(string); !ok {
		t.Errorf("persisted automergePin = %v, want a pinnedAt timestamp", pin)
	}
}

// AC: an empty closing-issue set is pinned too, and stored as [] -- never as
// null, which would make "pinned with nothing" read as "no pin" (the nil-slice
// rule in watch/docs/go-gotchas.md).
func TestRunParentArmStoresAnEmptyPinAsAnEmptyArray(t *testing.T) {
	atStart, raw := armAt(t, t.TempDir(), "42", grantPRBody("main", grantNotFork))

	requirePin(t, "state before Start", atStart.AutomergePin, "main")
	pin := rawPin(t, raw)
	if got, ok := pin["closingIssues"].([]any); !ok || len(got) != 0 {
		t.Errorf("persisted closingIssues = %#v, want an empty array, not null", pin["closingIssues"])
	}
}

// AC: a state that already has a pin is never re-pinned by arm or re-arm, even
// when the PR now reports another closing-issue set and base: seed [9]/main,
// arm against [12]/release, and the stored pin is still [9]/main, pinnedAt and
// all.
func TestRunParentArmNeverRepinsAnExistingPin(t *testing.T) {
	dir := t.TempDir()
	seeded := grantPinOf("main", 9)
	if err := save(statePath(dir, "o/r", "42"), State{SchemaVersion: stateSchemaVersion, PR: "42", Repo: "o/r", Agent: "claude", AutomergePin: seeded}); err != nil {
		t.Fatal(err)
	}

	atStart, raw := armAt(t, dir, "42", grantPRBody("release", grantNotFork, 12))

	requirePin(t, "state before Start", atStart.AutomergePin, "main", 9)
	if !atStart.AutomergePin.PinnedAt.Equal(seeded.PinnedAt) {
		t.Errorf("pinnedAt = %v, want the seeded %v: a re-arm must not rewrite the pin", atStart.AutomergePin.PinnedAt, seeded.PinnedAt)
	}
	if pin := rawPin(t, raw); !reflect.DeepEqual(pin["closingIssues"], []any{float64(9)}) || pin["baseRef"] != "main" {
		t.Errorf("persisted automergePin = %v, want it unchanged at [9] on main", pin)
	}
}

// AC: the pin is an additive field -- the schema version is not bumped, the
// pin survives a save and reload exactly, and a state without one omits the key.
func TestStateAutomergePinRoundTripsAndIsOmittedWhenNil(t *testing.T) {
	if stateSchemaVersion != 2 {
		t.Fatalf("stateSchemaVersion = %d, want 2: #870's pin is additive and must not bump it", stateSchemaVersion)
	}
	path := filepath.Join(t.TempDir(), "state.json")
	want := State{SchemaVersion: stateSchemaVersion, PR: "42", Repo: "o/r", AutomergePin: grantPinOf("main", 9, 12)}
	if err := save(path, want); err != nil {
		t.Fatal(err)
	}
	got, err := readStateStrict(path)
	if err != nil {
		t.Fatal(err)
	}
	requirePin(t, "reloaded", got.AutomergePin, "main", 9, 12)
	if !got.AutomergePin.PinnedAt.Equal(want.AutomergePin.PinnedAt) {
		t.Errorf("reloaded pinnedAt = %v, want %v", got.AutomergePin.PinnedAt, want.AutomergePin.PinnedAt)
	}

	if err := save(path, State{SchemaVersion: stateSchemaVersion, PR: "42", Repo: "o/r"}); err != nil {
		t.Fatal(err)
	}
	if raw := readFileBytes(t, path); bytes.Contains(raw, []byte("automergePin")) {
		t.Errorf("a state with no pin still writes the key: %s", raw)
	}
}

// AC: when arming's `gh pr view` fails, the first tick whose view succeeds writes
// the pin before the checks fetch -- a tick whose checks read then fails still
// leaves the pin persisted.
func TestPin_FirstTickAfterAFailedArmReadPinsEvenWhenTheChecksReadFails(t *testing.T) {
	e := newCICapEnv(t,
		ciCapStep{view: "gh: no route to host"},                                                // 1: the arming parent's read does not decode
		ciCapStep{view: ciCapOpen("head-a", 12, 9, 9), checksErr: errors.New("exit status 1")}, // 2: the first tick reads the PR, then its checks fail
		ciCapMerged(9),
	)
	e.seed(State{Status: "running", LocalModeSupport: true})

	armed, started := hdArm(t, e)
	if started != 1 || armed.AutomergePin != nil {
		t.Fatalf("after the failed arm read: %d supervisors started, pin %+v, want 1 and no pin", started, armed.AutomergePin)
	}

	if armed.LocalModeSupport {
		t.Fatal("the arming parent inherited a capability record from a previous supervisor")
	}
	e.runKilledAtSleep(1)

	s := mustReadState(t, e.path)
	if !s.LocalModeSupport {
		t.Fatal("the running supervisor did not publish its local mode capability")
	}
	if s.Status != "retrying" {
		t.Fatalf("status = %q, want retrying: the tick must have failed at its checks read", s.Status)
	}
	requirePin(t, "after the failed tick", s.AutomergePin, "main", 9, 12)
	requirePinnedRecently(t, "after the failed tick", s.AutomergePin)
}

// AC and Edge case: a state written before this change has no pin and pins on
// its first successful tick, which holds under no grant reason (it has nothing
// to differ from); a later tick that differs holds, and the pin it holds
// against is the first one, untouched.
func TestTickPinsALegacyStateOnItsFirstViewAndNeverRepinsLater(t *testing.T) {
	withFleetAutomergeEnabled(t, true)
	legacy := filepath.Join(t.TempDir(), "legacy.json")
	if err := os.WriteFile(legacy, []byte(`{"schemaVersion":2,"pr":"42","repo":"o/r","agent":"codex","intervalSeconds":60,"currentDelaySeconds":60,"status":"running"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := readStateStrict(legacy)
	if err != nil || s.AutomergePin != nil {
		t.Fatalf("legacy load: err %v pin %+v, want it to load with no pin", err, s.AutomergePin)
	}
	g := newGrantGh(t, grantPRBody("main", grantNotFork, 9), grantPRBody("release", grantNotFork, 12))
	g.checks = ciCapPending // the chain stops at the ci stage, after the label stage

	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick 1: %v", err)
	}
	requirePin(t, "after the first tick", s.AutomergePin, "main", 9)
	requirePinnedRecently(t, "after the first tick", s.AutomergePin)
	if s.AutomergeReason != reasonCICheckPending {
		t.Errorf("first tick: reason %q, want %q: the tick that pins holds under no grant reason", s.AutomergeReason, reasonCICheckPending)
	}
	firstPinnedAt := s.AutomergePin.PinnedAt

	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick 2: %v", err)
	}
	if s.AutomergeReason != reasonClosingIssuesChanged {
		t.Errorf("second tick: reason %q, want %q against the first view's pin", s.AutomergeReason, reasonClosingIssuesChanged)
	}
	requirePin(t, "after the second tick", s.AutomergePin, "main", 9)
	if !s.AutomergePin.PinnedAt.Equal(firstPinnedAt) {
		t.Errorf("pinnedAt = %v, want the first tick's %v: a tick never re-pins", s.AutomergePin.PinnedAt, firstPinnedAt)
	}
	if n := g.count(isDefaultBranchCall); n != 0 {
		t.Errorf("default-branch reads = %d, want 0: neither tick got past the ci stage", n)
	}
}

// Edge case: the state file removed on a MERGED terminal tick takes its pin with
// it. A later arm for a different PR number never inherits it, and a later arm
// for the same number pins what the PR reports then.
func TestPin_TerminalTickRemovesThePinSoALaterArmPinsFresh(t *testing.T) {
	e := newCICapEnv(t, ciCapMerged(9))
	e.seed(State{Status: "running", AutomergePin: grantPinOf("main", 9)})

	if err := e.run(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	e.requireStateRemoved()

	other, _ := armAt(t, e.dir, "43", grantPRBody("develop", grantNotFork, 5))
	requirePin(t, "PR 43", other.AutomergePin, "develop", 5)

	again, _ := armAt(t, e.dir, "42", grantPRBody("main", grantNotFork, 7))
	requirePin(t, "PR 42 armed again", again.AutomergePin, "main", 7)
}

// AC: every `gh pr view` requests isCrossRepository, and prView decodes it into
// a pointer so a view with no such field is told apart from an explicit false
// (the default-deny rule: absent is never read as "not a fork").
func TestPRViewRequestsAndDecodesIsCrossRepositoryAsAPointer(t *testing.T) {
	if !strings.Contains(","+prViewFields+",", ",isCrossRepository,") {
		t.Errorf("prViewFields = %q, want it to request isCrossRepository", prViewFields)
	}
	for _, tc := range []struct {
		name string
		body string
		want *bool
	}{
		{"explicit false", `{"isCrossRepository":false}`, boolp(false)},
		{"explicit true", `{"isCrossRepository":true}`, boolp(true)},
		{"absent", `{"number":42}`, nil},
		{"null", `{"isCrossRepository":null}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var pr prView
			if err := json.Unmarshal([]byte(tc.body), &pr); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(pr.IsCrossRepository, tc.want) {
				t.Errorf("IsCrossRepository = %v, want %v", pr.IsCrossRepository, tc.want)
			}
		})
	}
}

// -- #1135: LiveSupervisors, the live-supervisor counts behind the arm caps ---

// liveTestPID is the one pid the pid-aware processOwned stub accepts, so a
// "dead PID" state is a different number, not a stub toggle.
const liveTestPID = 4242

// stubLivePID makes processOwned accept only liveTestPID (pid-aware, unlike
// stubProcessOwned's all-or-nothing answer).
func stubLivePID(t *testing.T) {
	t.Helper()
	original := processOwned
	processOwned = func(pid int, _ string) bool { return pid == liveTestPID }
	t.Cleanup(func() { processOwned = original })
}

// writeLiveState writes s under its production file name (the repo hash and PR).
func writeLiveState(t *testing.T, dir string, s State) {
	t.Helper()
	writeStateFile(t, statePath(dir, s.Repo, s.PR), s)
}

func TestLiveSupervisors_CountsExactlyTheStatesSupervisorLiveAccepts(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		name  string
		state State
		live  bool
	}{
		{"a running supervisor whose pid is alive", State{PID: liveTestPID, Status: "running"}, true},
		{"a needs-input state with no pid", State{Status: "needs-input"}, true},
		{"an arming state under the grace window", State{Status: "arming", UpdatedAt: now.Add(-ArmingLivenessGrace / 4)}, true},
		{"an arming state past the grace window", State{Status: "arming", UpdatedAt: now.Add(-ArmingLivenessGrace - time.Minute)}, false},
		{"a running state whose pid is dead", State{PID: liveTestPID + 1, Status: "running"}, false},
		{"a stopped state with no pid", State{Status: "stopped"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubLivePID(t)
			dir := t.TempDir()
			tc.state.PR, tc.state.Repo = "7", "Acme/Widgets"
			writeLiveState(t, dir, tc.state)

			got, err := LiveSupervisors(dir)
			if err != nil {
				t.Fatalf("LiveSupervisors: %v", err)
			}
			want := LiveCounts{ByRepo: map[string]int{}}
			if tc.live {
				want = LiveCounts{ByRepo: map[string]int{"acme/widgets": 1}, Total: 1}
			}
			if got.Total != want.Total || !maps.Equal(got.ByRepo, want.ByRepo) {
				t.Errorf("LiveSupervisors = {ByRepo:%v Total:%d}, want {ByRepo:%v Total:%d}", got.ByRepo, got.Total, want.ByRepo, want.Total)
			}
			if got.Live("acme/widgets", "7") != tc.live {
				t.Errorf("Live(acme/widgets, 7) = %v, want %v", !tc.live, tc.live)
			}
		})
	}
}

// Counts are per lower-cased repo (gh and the origin URL can disagree on case),
// and Live answers for one (repo, pr) key whatever the case the caller passes.
func TestLiveSupervisors_CountsPerLowerCasedRepoAndAnswersLiveByKey(t *testing.T) {
	stubLivePID(t)
	dir := t.TempDir()
	live := func(repo, pr string) State { return State{Repo: repo, PR: pr, PID: liveTestPID, Status: "running"} }
	writeLiveState(t, dir, live("Acme/Widgets", "1"))
	writeLiveState(t, dir, live("acme/widgets", "2"))
	writeLiveState(t, dir, live("other/repo", "1"))
	writeLiveState(t, dir, State{Repo: "acme/widgets", PR: "3", PID: liveTestPID + 1, Status: "running"})

	got, err := LiveSupervisors(dir)
	if err != nil {
		t.Fatalf("LiveSupervisors: %v", err)
	}
	if want := map[string]int{"acme/widgets": 2, "other/repo": 1}; !maps.Equal(got.ByRepo, want) {
		t.Errorf("ByRepo = %v, want %v", got.ByRepo, want)
	}
	if got.Total != 3 {
		t.Errorf("Total = %d, want 3", got.Total)
	}
	for _, tc := range []struct {
		repo, pr string
		want     bool
	}{
		{"acme/widgets", "1", true},
		{"ACME/WIDGETS", "1", true},
		{"acme/widgets", "2", true},
		{"other/repo", "1", true},
		{"other/repo", "2", false},
		{"acme/widgets", "3", false}, // dead pid
		{"acme/widgets", "99", false},
		{"nobody/nothing", "1", false},
	} {
		if g := got.Live(tc.repo, tc.pr); g != tc.want {
			t.Errorf("Live(%q, %q) = %v, want %v", tc.repo, tc.pr, g, tc.want)
		}
	}
}

// #2111: liveness is matched on the lower-cased repo while a state file is named
// by the exact spelling, so the daemon must be able to tell a (repo, PR) that is
// live only under another spelling from one live under its own.
func TestLiveSupervisors_ReportsAKeyLiveOnlyUnderAnotherSpelling(t *testing.T) {
	stubLivePID(t)
	dir := t.TempDir()
	live := func(repo, pr string) State { return State{Repo: repo, PR: pr, PID: liveTestPID, Status: "running"} }
	writeLiveState(t, dir, live("Acme/Widgets", "1"))
	writeLiveState(t, dir, live("Acme/Widgets", "2"))
	writeLiveState(t, dir, live("acme/widgets", "2"))

	got, err := LiveSupervisors(dir)
	if err != nil {
		t.Fatalf("LiveSupervisors: %v", err)
	}
	for _, tc := range []struct {
		repo, pr string
		want     bool
	}{
		{"Acme/Widgets", "1", false}, // its own spelling
		{"acme/widgets", "1", true},
		{"ACME/WIDGETS", "1", true},
		{"Acme/Widgets", "2", false}, // live under both, each its own
		{"acme/widgets", "2", false},
		{"ACME/WIDGETS", "2", true},
		{"acme/widgets", "99", false}, // not live at all
		{"other/repo", "1", false},
	} {
		if g := got.LiveOnlyUnderAnotherSpelling(tc.repo, tc.pr); g != tc.want {
			t.Errorf("LiveOnlyUnderAnotherSpelling(%q, %q) = %v, want %v", tc.repo, tc.pr, g, tc.want)
		}
	}
}

// A file the strict read rejects cannot be attributed to a repo or PR, but it
// may be a live supervisor, so it counts toward the host total only.
func TestLiveSupervisors_ACorruptFileCountsTowardTheTotalOnly(t *testing.T) {
	stubLivePID(t)
	dir := t.TempDir()
	writeLiveState(t, dir, State{Repo: "acme/widgets", PR: "1", PID: liveTestPID, Status: "running"})
	if err := os.WriteFile(filepath.Join(dir, "corrupt.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := LiveSupervisors(dir)
	if err != nil {
		t.Fatalf("LiveSupervisors: %v (a corrupt state file is counted, not an error)", err)
	}
	if got.Total != 2 {
		t.Errorf("Total = %d, want 2 (the live state plus the unreadable file)", got.Total)
	}
	if want := map[string]int{"acme/widgets": 1}; !maps.Equal(got.ByRepo, want) {
		t.Errorf("ByRepo = %v, want %v -- the corrupt file belongs to no repo", got.ByRepo, want)
	}
}

// #1985: an unreadable file whose name is `<12 hex>-<pr>.json` is attributed to the
// repo that hashes to its prefix through RepoCount, on top of the live ByRepo count and
// never as ByRepo or Live; any other name stays in the host total alone.
func TestLiveSupervisors_AnUnreadableWellFormedNameCountsInRepoCountAndOtherNamesDoNot(t *testing.T) {
	stubLivePID(t)
	dir := t.TempDir()
	writeLiveState(t, dir, State{Repo: "acme/widgets", PR: "1", PID: liveTestPID, Status: "running"})
	wellFormed := statePath(dir, "acme/widgets", "5")
	hash := strings.TrimSuffix(filepath.Base(wellFormed), "-5.json")
	names := []string{
		filepath.Base(wellFormed),
		"corrupt.json",
		hash + "-05.json",
		hash + "-0.json",
		hash + "-x.json",
		hash + ".json",
		strings.ToUpper(hash) + "-5.json",
		hash[:11] + "-5.json",
		hash + "0-5.json",
	}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	got, err := LiveSupervisors(dir)
	if err != nil {
		t.Fatalf("LiveSupervisors: %v", err)
	}
	if want := 1 + len(names); got.Total != want {
		t.Errorf("Total = %d, want %d (the live state plus every unreadable file)", got.Total, want)
	}
	if want := map[string]int{"acme/widgets": 1}; !maps.Equal(got.ByRepo, want) {
		t.Errorf("ByRepo = %v, want %v -- unreadable files are never live supervisors", got.ByRepo, want)
	}
	if n := got.RepoCount("acme/widgets"); n != 2 {
		t.Errorf("RepoCount(acme/widgets) = %d, want 2 (one live plus the one well-formed unreadable name)", n)
	}
	if n := got.RepoCount("other/repo"); n != 0 {
		t.Errorf("RepoCount(other/repo) = %d, want 0", n)
	}
	if got.Live("acme/widgets", "5") {
		t.Error("Live(acme/widgets, 5) = true for an unreadable file")
	}
}

// #1985: RepoCount matches an unreadable file when the exact or the lower-cased
// spelling of the repo hashes to its name prefix; one hashed from another spelling is
// in the host total alone.
func TestLiveSupervisors_RepoCountMatchesTheExactOrLowerCasedSpellingOnly(t *testing.T) {
	for _, tc := range []struct {
		name, hashedFrom, asked string
		want                    int
	}{
		{"the same lower-case spelling counts once", "acme/widgets", "acme/widgets", 1},
		{"a lower-cased file matches a mixed-case ask", "acme/widgets", "Acme/Widgets", 1},
		{"an exact mixed-case spelling matches itself", "Acme/Widgets", "Acme/Widgets", 1},
		{"another spelling is not matched", "ACME/WIDGETS", "Acme/Widgets", 0},
		{"a mixed-case file does not match the lower-cased ask", "Acme/Widgets", "acme/widgets", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubLivePID(t)
			dir := t.TempDir()
			if err := os.WriteFile(statePath(dir, tc.hashedFrom, "5"), []byte("{not json"), 0o600); err != nil {
				t.Fatal(err)
			}

			got, err := LiveSupervisors(dir)
			if err != nil {
				t.Fatalf("LiveSupervisors: %v", err)
			}
			if got.Total != 1 {
				t.Errorf("Total = %d, want 1 whatever the spelling", got.Total)
			}
			if n := got.RepoCount(tc.asked); n != tc.want {
				t.Errorf("RepoCount(%q) = %d, want %d for a file hashed from %q", tc.asked, n, tc.want, tc.hashedFrom)
			}
		})
	}
}

// Only *.json entries are state; a lock, a log or a stray temp file that holds a
// live-looking state is ignored. A symlink named like a state file is refused, not
// followed (#1934), so it counts as one unreadable file toward the host total and
// never as a vanished entry.
func TestLiveSupervisors_IgnoresNonStateEntriesAndCountsALinkAsUnreadable(t *testing.T) {
	stubLivePID(t)
	dir := t.TempDir()
	liveState := State{Repo: "acme/widgets", PR: "1", PID: liveTestPID, Status: "running"}
	writeLiveState(t, dir, liveState)
	body, err := json.Marshal(State{Repo: "decoy/repo", PR: "9", PID: liveTestPID, Status: "running"})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"supervisor.log", "x.lock", "state.json.tmp"} {
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(dir, "never-existed"), filepath.Join(dir, "gone.json")); err != nil {
		t.Fatal(err)
	}

	got, err := LiveSupervisors(dir)
	if err != nil {
		t.Fatalf("LiveSupervisors: %v", err)
	}
	if got.Total != 2 || !maps.Equal(got.ByRepo, map[string]int{"acme/widgets": 1}) {
		t.Errorf("LiveSupervisors = {ByRepo:%v Total:%d}, want the one real live state plus the link counted as unreadable", got.ByRepo, got.Total)
	}
}

// #1934: every untrusted state file counts toward the host total as one unreadable
// state and never toward a repo, so the arm cap stays fail-closed.
func TestLiveSupervisors_CountsAnUntrustedStateFileAsUnreadable(t *testing.T) {
	for name, plant := range untrustedStatePlants() {
		t.Run(name, func(t *testing.T) {
			stubLivePID(t)
			dir := t.TempDir()
			plant(t, dir, liveTestPID)

			got, err := LiveSupervisors(dir)

			if err != nil || got.Total != 1 || len(got.ByRepo) != 0 || got.Live("o/r", "42") {
				t.Errorf("LiveSupervisors = {ByRepo:%v Total:%d}, %v; want one unreadable file counted to the total alone, never as live", got.ByRepo, got.Total, err)
			}
			if n := got.RepoCount("o/r"); n != 1 {
				t.Errorf("RepoCount(o/r) = %d, want 1 (the file name hashes to o/r)", n)
			}
			if n := got.RepoCount("o/other"); n != 0 {
				t.Errorf("RepoCount(o/other) = %d, want 0", n)
			}
		})
	}
}

func TestLiveSupervisors_AMissingDirectoryIsZeroAndNotAnError(t *testing.T) {
	got, err := LiveSupervisors(filepath.Join(t.TempDir(), "never-created"))
	if err != nil {
		t.Fatalf("LiveSupervisors: %v, want nil for a directory that does not exist", err)
	}
	if got.Total != 0 || len(got.ByRepo) != 0 {
		t.Errorf("LiveSupervisors = {ByRepo:%v Total:%d}, want zero counts", got.ByRepo, got.Total)
	}
	if got.Live("acme/widgets", "1") {
		t.Error("Live = true on an empty directory")
	}
}

// A directory that exists but cannot be listed is an error, never zero: the
// caller must refuse the arm rather than read "no supervisors". The positive
// control proves mode 000 really stops this uid's read -- a root runner, which
// ignores the mode, fails here instead of passing without covering the branch.
func TestLiveSupervisors_AnUnreadableDirectoryIsAnErrorNotZero(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeLiveState(t, dir, State{Repo: "acme/widgets", PR: "1", PID: liveTestPID, Status: "running"})
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if _, cerr := os.ReadDir(dir); cerr == nil {
		t.Fatalf("positive control failed: %s is still listable at mode 000 (running as root?), so this test would not reach the error branch", dir)
	}
	stubLivePID(t)

	got, err := LiveSupervisors(dir)
	if err == nil {
		t.Fatalf("LiveSupervisors = {ByRepo:%v Total:%d}, nil; want an error for an unreadable directory", got.ByRepo, got.Total)
	}
	if !strings.Contains(err.Error(), dir) {
		t.Errorf("error %q does not name %s", err, dir)
	}
	if got.Total != 0 {
		t.Errorf("Total = %d alongside an error, want zero", got.Total)
	}
}

// An empty override resolves the standard location, $XDG_STATE_HOME/cenci/babysit
// (the same directory the daemon's spawned supervisor writes to).
func TestLiveSupervisors_EmptyOverrideUsesTheStandardStateDirectory(t *testing.T) {
	stubLivePID(t)
	home := t.TempDir()
	t.Setenv("XDG_STATE_HOME", home)
	dir := filepath.Join(home, "cenci", "babysit")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeLiveState(t, dir, State{Repo: "acme/widgets", PR: "1", PID: liveTestPID, Status: "running"})

	got, err := LiveSupervisors("")
	if err != nil {
		t.Fatalf("LiveSupervisors: %v", err)
	}
	if got.Total != 1 || !got.Live("acme/widgets", "1") {
		t.Errorf("LiveSupervisors(\"\") = {ByRepo:%v Total:%d}, want the one state under %s", got.ByRepo, got.Total, dir)
	}
}

// #1469 AC82: `cenci babysit status <pr>` still prints one JSON object, now with an
// `activity` key; every existing key keeps its name and value. The object is
// decoded back from what Status writes to stdout, not read off the struct.
func TestStatusPrintsOneJSONObjectWithTheActivityKeyAndEveryExistingKey(t *testing.T) {
	t.Setenv("CENCI_SANDBOX", "")
	originalGh := execGh
	execGh = func(...string) (string, string, error) { return "o/r\n", "", nil }
	t.Cleanup(func() { execGh = originalGh })
	dir := t.TempDir()
	if err := save(statePath(dir, "o/r", "42"), State{
		SchemaVersion: stateSchemaVersion, PR: "42", Repo: "o/r", Status: "running", FixAttempts: 2, ConflictFixAttempts: 1,
		RepairWorkerLive: true,
	}); err != nil {
		t.Fatal(err)
	}

	restore := captureStdout(t)
	err := Status("42", dir)
	out := restore()

	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if strings.Count(out, "\n") != 1 || !strings.HasSuffix(out, "\n") {
		t.Fatalf("stdout = %q, want exactly one JSON line", out)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("stdout %q is not one JSON object: %v", out, err)
	}
	want := map[string]any{
		"pr": 42.0, "repo": "o/r", "status": "running", "ciFixAttempts": 2.0, "conflictFixAttempts": 1.0,
		"fixCap": 3.0, "supervisorLive": false, "activity": "repairing",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("status object = %v, want %v", got, want)
	}
}

// confirmingAwait is TestMain's wait: it confirms the record the way a detached
// child would, then runs the production wait. The owner is this process's real pid
// and start time, a live owner the wait accepts (so the printed pid is checkable);
// a fixture that arms one PR twice stops the first record between the arms.
func confirmingAwait(sup *supervisionStore, repo, pr string, gen int64, cmd *exec.Cmd) waitResult {
	_ = sup.confirm(repo, pr, gen, selfProc())
	return defaultAwaitConfirmation(sup, repo, pr, gen, cmd)
}

// P3: the arm reports the PR as watched only once the record shows the child as
// owner, and says who owns it.
func TestArmConfirmedOnlyAfterTheChildRecordsItselfOwner(t *testing.T) {
	e := newArmEnv(t)
	restore := captureStdout(t)
	err := Run(e.opts())
	out := restore()
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	rec := e.requireRecord(supConfirmed, 1)
	if rec.Owner.PID != os.Getpid() {
		t.Errorf("owner = %+v, want pid %d", rec.Owner, os.Getpid())
	}
	want := fmt.Sprintf("Babysitting PR #42 in the background (pid %d). Supervisor log: ", os.Getpid())
	if !strings.Contains(out, want) {
		t.Errorf("stdout = %q, want it to contain %q", out, want)
	}
}

// P3: a child that exits before it confirms is a refusal with a reason, never
// "Babysitting PR".
func TestArmRefusedWhenTheChildExitsBeforeConfirming(t *testing.T) {
	e := newArmEnv(t)
	e.realWait()
	exe, err := exec.LookPath("true")
	if err != nil {
		t.Skipf("no true binary: %v", err)
	}
	startSupervisor = func(cmd *exec.Cmd) error {
		e.started.Add(1)
		cmd.Path, cmd.Args = exe, []string{"true"}
		return cmd.Start()
	}
	supervisionConfirmWait = 5 * time.Second

	restore := captureStdout(t)
	res, err := e.arm()
	out := restore()
	if res.Outcome != OutcomeRefused || res.Reason != reasonChildExited || err == nil || !strings.HasPrefix(err.Error(), "not armed: ") {
		t.Fatalf("Arm = %+v, %v; want refused with the child-exited reason", res, err)
	}
	if strings.Contains(out, "Babysitting PR") {
		t.Errorf("stdout %q reports the PR as watched", out)
	}
	if rec := e.requireRecord(supRefused, 1); rec.Reason != reasonChildExited {
		t.Errorf("record reason = %q", rec.Reason)
	}
}

// P3: a host stop during the arm window leaves the record stopped with no owner, so
// the child never confirmed; that is a refusal, never "Babysitting PR".
func TestArmRefusedWhenStoppedBeforeTheChildConfirms(t *testing.T) {
	e := newArmEnv(t)
	awaitConfirmation = func(sup *supervisionStore, repo, pr string, gen int64, cmd *exec.Cmd) waitResult {
		_ = sup.stop(repo, pr, gen, nil)
		return defaultAwaitConfirmation(sup, repo, pr, gen, cmd)
	}
	res, err := e.arm()
	if res.Outcome != OutcomeRefused || res.Reason != reasonStoppedBeforeConfirm || err == nil || !strings.HasPrefix(err.Error(), "not armed: ") {
		t.Fatalf("Arm = %+v, %v; want refused with the stopped-before-confirm reason", res, err)
	}
	e.requireRecord(supStopped, 1)

	restore := captureStdout(t)
	runErr := Run(e.opts())
	if out := restore(); runErr == nil || strings.Contains(out, "Babysitting PR") {
		t.Errorf("Run = %v, stdout %q; want an error and no watched line", runErr, out)
	}
}

// P3 and P22: a child not confirmed within the bound is pending (naming the status
// command, exit-1 text); its late confirmation of the same generation then reads
// confirmed through status.
func TestArmPendingThenLateConfirmationIsConfirmedForTheSameGeneration(t *testing.T) {
	e := newArmEnv(t)
	e.realWait()
	// The fake startSupervisor leaves the child at pid 0, which status reads as gone
	// (#1798). Record a live child (this process) before the real wait, the way the
	// parent records the supervisor it spawned.
	awaitConfirmation = func(sup *supervisionStore, repo, pr string, gen int64, cmd *exec.Cmd) waitResult {
		if err := sup.spawned(repo, pr, gen, selfProc()); err != nil {
			t.Errorf("record the live child: %v", err)
		}
		return defaultAwaitConfirmation(sup, repo, pr, gen, cmd)
	}

	res, err := e.arm()
	if res.Outcome != OutcomePending || res.Generation != 1 || err == nil {
		t.Fatalf("Arm = %+v, %v; want pending generation 1", res, err)
	}
	for _, want := range []string{"arm status unknown", "cenci babysit status 42"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want it to contain %q", err, want)
		}
	}
	if st, serr := StatusRepo("o/r", "42", e.dir); serr != nil || st.Status != "arming" || st.Supervision == nil || st.Supervision.State != supPending {
		t.Fatalf("status before the confirmation = %+v (supervision %+v), %v; want an arming status with supervision pending", st, st.Supervision, serr)
	}

	if cerr := e.sup().confirm("o/r", "42", 1, selfProc()); cerr != nil {
		t.Fatalf("late confirm: %v", cerr)
	}
	st, serr := StatusRepo("o/r", "42", e.dir)
	if serr != nil || st.Supervision == nil || st.Supervision.State != supConfirmed || st.Supervision.Generation != 1 {
		t.Errorf("status after the late confirmation = %+v, %v; want supervision confirmed generation 1", st.Supervision, serr)
	}
}

// P4: a confirmed live owner is a duplicate; nothing is written and nothing starts.
func TestArmDuplicateWhileAConfirmedOwnerIsLive(t *testing.T) {
	e := newArmEnv(t)
	e.seed(true)
	before, err := os.ReadFile(e.recordPath())
	if err != nil {
		t.Fatal(err)
	}

	res, err := e.arm()
	if res.Outcome != OutcomeDuplicate || res.Generation != 1 || err == nil || !strings.Contains(err.Error(), "supervisor already running for PR #42") {
		t.Fatalf("Arm = %+v, %v; want duplicate generation 1 with the already-running error", res, err)
	}
	if e.started.Load() != 0 {
		t.Error("a duplicate started a supervisor")
	}
	if after, _ := os.ReadFile(e.recordPath()); !bytes.Equal(after, before) {
		t.Error("a duplicate rewrote the record")
	}
}

// P4 and P16: a lock naming a dead pid, with no record, is not an owner and does
// not block the arm; the stale lock is cleared.
func TestArmStaleLockWithNoConfirmedRecordDoesNotBlock(t *testing.T) {
	e := newArmEnv(t)
	lock := statePath(e.dir, "o/r", "42") + ".lock"
	e.mkdir()
	if err := os.WriteFile(lock, []byte("2147483646\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := e.arm()
	if err != nil || res.Outcome != OutcomeConfirmed {
		t.Fatalf("Arm = %+v, %v; want confirmed over a stale lock", res, err)
	}
	if _, serr := os.Stat(lock); !os.IsNotExist(serr) {
		t.Errorf("the stale lock survived the arm (stat err %v)", serr)
	}
	if e.started.Load() != 1 {
		t.Errorf("supervisors started = %d, want 1", e.started.Load())
	}
}

// P19: two simultaneous arms end with one supervisor: one confirmed and the other
// duplicate or pending.
func TestSimultaneousArmsStartExactlyOneSupervisor(t *testing.T) {
	e := newArmEnv(t)
	// The child that wins is live (this process), so the other arm cannot start a
	// second one however late it asks.
	awaitConfirmation = func(sup *supervisionStore, repo, pr string, gen int64, cmd *exec.Cmd) waitResult {
		_ = sup.confirm(repo, pr, gen, selfProc())
		return defaultAwaitConfirmation(sup, repo, pr, gen, cmd)
	}
	results := make([]ArmResult, 2)
	var wg sync.WaitGroup
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], _ = e.arm()
		}()
	}
	wg.Wait()

	confirmed := 0
	for _, r := range results {
		switch r.Outcome {
		case OutcomeConfirmed:
			confirmed++
		case OutcomeDuplicate, OutcomePending:
		default:
			t.Errorf("outcome %q, want confirmed, duplicate or pending", r.Outcome)
		}
	}
	if confirmed != 1 || e.started.Load() != 1 {
		t.Errorf("confirmed = %d, supervisors started = %d, want exactly one of each (%+v)", confirmed, e.started.Load(), results)
	}
}

// P6: the supervision key is omitted with no record, and reported with one.
func TestStatusSupervisionKeyOmittedWithoutARecordAndReportedWithOne(t *testing.T) {
	e := newArmEnv(t)
	if err := save(statePath(e.dir, "o/r", "42"), State{PR: "42", Repo: "o/r", Agent: "claude", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	st, err := StatusRepo("o/r", "42", e.dir)
	if err != nil || st.Supervision != nil {
		t.Fatalf("status without a record = %+v, %v; want no supervision", st.Supervision, err)
	}
	if raw, _ := json.Marshal(st); bytes.Contains(raw, []byte("supervision")) {
		t.Errorf("status JSON %s carries a supervision key", raw)
	}

	e.seed(true)
	st, err = StatusRepo("o/r", "42", e.dir)
	if err != nil || st.Supervision == nil || st.Supervision.State != supConfirmed || st.Supervision.Generation != 1 {
		t.Errorf("status with a record = %+v, %v; want confirmed generation 1", st.Supervision, err)
	}
}

// P6: a pending or refused arm is reported even though no state file exists.
// Only an explicitly stopped record with no lock can establish absence.
func TestStatusReportsPendingAndRefusedArmsWithoutAStateFile(t *testing.T) {
	e := newArmEnv(t)
	e.seed(false)
	// A pending record reads pending only while its child is live (#1798): pid 0 is
	// gone, so record this process as the child.
	if err := e.sup().spawned("o/r", "42", 1, selfProc()); err != nil {
		t.Fatal(err)
	}
	if err := e.sup().markPending("o/r", "42", 1); err != nil {
		t.Fatal(err)
	}
	st, err := StatusRepo("o/r", "42", e.dir)
	if err != nil || st.Status != "arming" || st.SupervisorLive || st.CIFixAttempts != 0 || st.Supervision == nil || st.Supervision.State != supPending {
		t.Errorf("pending: status = %+v, %v; want an arming status with supervision pending", st, err)
	}

	if err := e.sup().refuse("o/r", "42", 1, "no free slot"); err != nil {
		t.Fatal(err)
	}
	st, err = StatusRepo("o/r", "42", e.dir)
	if err != nil || st.Status != "stopped" || st.Supervision == nil || st.Supervision.State != supRefused || st.Supervision.Reason != "no free slot" {
		t.Errorf("refused: status = %+v, %v; want a stopped status with the refusal reason", st, err)
	}

	other := newArmEnv(t)
	other.seed(true)
	for _, status := range []func(string, string, string) (ipc.BabysitStatus, error){StatusRepo, StatusForwarded} {
		if _, err := status("o/r", "42", other.dir); !errors.Is(err, ErrSupervisorUnverified) || strings.Contains(err.Error(), other.dir) {
			t.Errorf("confirmed record, no state file: err = %v, want path-free ErrSupervisorUnverified", err)
		}
	}
	if err := other.sup().stop("o/r", "42", 1, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := StatusRepo("o/r", "42", other.dir); !errors.Is(err, ErrNoSupervisor) {
		t.Errorf("stopped record, no state file: err = %v, want ErrNoSupervisor", err)
	}

	// #1798 Edge 2: a stale record without state is still relevant to
	// recovery. Do not lose that information by reporting absence.
	gone := newArmEnv(t)
	gone.seed(true)
	fake := stubSupervisionProbe(t)
	fake.set(os.Getpid(), probeAnswer{})
	if st, err := StatusRepo("o/r", "42", gone.dir); err != nil || st.Status != "stopped" || st.SupervisorLive || st.Supervision == nil || st.Supervision.State != supStale {
		t.Errorf("confirmed record with a gone owner, no state file: status = %+v, %v, want stale", st, err)
	}
}

func TestStatusMissingStateWithUnverifiableOwnership(t *testing.T) {
	for _, tc := range []string{"unreadable record", "malformed lock", "dangling state link"} {
		t.Run(tc, func(t *testing.T) {
			e := newArmEnv(t)
			if err := os.MkdirAll(e.dir, 0o700); err != nil {
				t.Fatal(err)
			}
			path := statePath(e.dir, "o/r", "42")
			want := ErrSupervisorUnverified
			switch tc {
			case "unreadable record":
				e.seed(true)
				path = e.recordPath()
			case "malformed lock":
				path += ".lock"
			case "dangling state link":
				want = ErrStateUnreadable
				if err := os.Symlink("missing", path); err != nil {
					t.Fatal(err)
				}
			}
			if tc != "dangling state link" {
				if err := os.WriteFile(path, []byte("malformed"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for _, status := range []func(string, string, string) (ipc.BabysitStatus, error){StatusRepo, StatusForwarded} {
				if _, err := status("o/r", "42", e.dir); !errors.Is(err, want) || strings.Contains(err.Error(), e.dir) {
					t.Errorf("got %v, want path-free %v", err, want)
				}
			}
			if _, err := os.Lstat(path); err != nil {
				t.Fatalf("status changed ownership evidence: %v", err)
			}
		})
	}
}

// P6: an unreadable record beside a readable state file is reported as
// unreadable, path-free, and the status still prints.
func TestStatusReportsUnreadableRecordBesideAReadableState(t *testing.T) {
	e := newArmEnv(t)
	e.seed(false)
	if err := os.WriteFile(e.recordPath(), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := save(statePath(e.dir, "o/r", "42"), State{PR: "42", Repo: "o/r", Agent: "claude", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	st, err := StatusRepo("o/r", "42", e.dir)
	if err != nil || st.Supervision == nil || st.Supervision.State != "unreadable" || st.Supervision.Generation != 0 || st.Supervision.Reason == "" {
		t.Fatalf("status = %+v, %v; want supervision unreadable generation 0 with a reason", st.Supervision, err)
	}
	if strings.Contains(st.Supervision.Reason, e.dir) {
		t.Errorf("reason %q names a path", st.Supervision.Reason)
	}
}

// P6 and P7: stop records `stopped` for the current generation, the record is
// kept, and the supervisor's own state file is stopped.
func TestStopRecordsStoppedForTheCurrentGeneration(t *testing.T) {
	e := newArmEnv(t)
	if res, err := e.arm(); err != nil || res.Outcome != OutcomeConfirmed {
		t.Fatalf("Arm = %+v, %v", res, err)
	}
	// The confirming fake recorded this test process as the owner: it is declared
	// gone, so stop never looks at the test binary as a supervisor to signal.
	stubSupervisionProbe(t).set(os.Getpid(), probeAnswer{})
	if _, err := stopRepo("o/r", "42", e.dir, true); err != nil {
		t.Fatalf("stopRepo: %v", err)
	}
	e.requireRecord(supStopped, 1)
}

// -- #2023: stop ends or refuses every supervisor ------------------------------

// seedStopState writes o/r PR 42's readable state file with no pid, as an arm
// leaves it before its supervisor saves one.
func seedStopState(t *testing.T, e *armEnv) string {
	t.Helper()
	e.mkdir()
	path := statePath(e.dir, "o/r", "42")
	writeStateFile(t, path, State{PR: "42", Repo: "o/r", Agent: "claude", Status: "arming"})
	return path
}

// requireStopped pins what a successful stop leaves behind: a stopped state with
// no pid, the record stopped at gen and no lock file.
func requireStopped(t *testing.T, e *armEnv, path string, gen int64) {
	t.Helper()
	requireStoppedState(t, path)
	e.requireRecord(supStopped, gen)
	requireMissing(t, path+".lock", "lock file")
}

// requireExited fails when p is still running: stop only returns once the
// supervisor it signalled is gone.
func requireExited(t *testing.T, p *fixtureProc) {
	t.Helper()
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
		t.Errorf("process %d is still running", p.pid)
	}
}

// requireUnchanged pins a refusal: every file under the state directory is as it
// was before.
func requireUnchanged(t *testing.T, e *armEnv, before map[string]string) {
	t.Helper()
	if after := stateTreeSnapshot(t, e.dir); !maps.Equal(before, after) {
		t.Errorf("state directory changed by a refused stop:\nbefore %v\nafter  %v", before, after)
	}
}

// writeUnreadableRecord plants a record that does not decode.
func writeUnreadableRecord(t *testing.T, e *armEnv) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(e.recordPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.recordPath(), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A stop over a state with no live pid ends the supervisor the record names: the
// confirmed child that has not saved its pid yet.
func TestStop_EndsTheConfirmedOwnerOfAStateWithNoLivePID(t *testing.T) {
	stops := map[string]func(dir string) error{
		"host stop":      func(dir string) error { return Stop("42", dir) },
		"forwarded stop": func(dir string) error { return StopForwarded("o/r", "42", dir) },
	}
	for name, stop := range stops {
		for _, gonePID := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, gone state pid %v", name, gonePID), func(t *testing.T) {
				e := newArmEnv(t)
				path := seedStopState(t, e)
				if gonePID {
					writeStateFile(t, path, State{PR: "42", Repo: "o/r", PID: deadPID(t), Status: "running"})
				}
				owner := startOwnedFixture(t, false)
				seedRecordFor(t, e, supConfirmed, procOf(owner.pid))
				writeLock(t, path+".lock", owner.pid)

				if err := stop(e.dir); err != nil {
					t.Fatalf("stop: %v", err)
				}

				requireExited(t, owner)
				requireStopped(t, e, path, 1)
			})
		}
	}
}

// The child confirms its record before it saves its pid: a stop that read the
// state before both still ends the supervisor.
func TestStop_ASupervisorThatConfirmsAfterTheStateReadIsStillStopped(t *testing.T) {
	for _, status := range []string{"running", "needs-input"} {
		t.Run(status, func(t *testing.T) {
			e := newArmEnv(t)
			path := seedStopState(t, e)
			owner := startOwnedFixture(t, false)
			proc := procOf(owner.pid)
			if _, _, err := e.sup().request("o/r", "42", originOf("", selfProc()), selfProc()); err != nil {
				t.Fatal(err)
			}
			// The state read makes the first two trust checks (before and after the
			// open), so the third is the record's first: the state has been read.
			original := supervisionUID
			checks, fired := 0, false
			supervisionUID = func() int {
				checks++
				if checks == 3 {
					supervisionUID, fired = original, true
					if err := e.sup().confirm("o/r", "42", 1, proc); err != nil {
						t.Errorf("confirm: %v", err)
					}
					writeLock(t, path+".lock", owner.pid)
					writeStateFile(t, path, State{PR: "42", Repo: "o/r", Agent: "claude", PID: owner.pid, Status: status})
				}
				return original()
			}
			t.Cleanup(func() { supervisionUID = original })

			if err := StopRepo("o/r", "42", e.dir); err != nil {
				t.Fatalf("StopRepo: %v", err)
			}

			if !fired {
				t.Fatal("the confirmation hook never ran")
			}
			requireExited(t, owner)
			requireStopped(t, e, path, 1)
		})
	}
}

// holdStoreLock takes the record store's lock, so no record can be marked until
// the returned file is closed.
func holdStoreLock(t *testing.T, e *armEnv) *os.File {
	t.Helper()
	lock, err := os.OpenFile(filepath.Join(e.dir, supervisionDirName, ".lock"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Close() })
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	return lock
}

// startTermOnceOwner starts a supervisor that outlives its first SIGTERM and dies
// on the next, and shortens the SIGTERM wait so a stop gives up on it quickly.
func startTermOnceOwner(t *testing.T) *fixtureProc {
	t.Helper()
	owner := startScriptFixture(t, `trap 'trap - TERM' TERM; : > "$2"; while :; do sleep 0.05; done`)
	originalWait, originalPoll := resetExitWait, resetPollInterval
	resetExitWait, resetPollInterval = 300*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { resetExitWait, resetPollInterval = originalWait, originalPoll })
	return owner
}

// A record that cannot be marked because the store is busy fails the stop, which
// is safe to re-run.
func TestStop_ABusyRecordStoreFailsAndIsSafeToRerun(t *testing.T) {
	for _, state := range []string{supRequested, supPending} {
		t.Run(state, func(t *testing.T) {
			e := newArmEnv(t)
			path := seedStopState(t, e)
			seedRecordFor(t, e, state, selfProc())
			lock := holdStoreLock(t, e)
			before := stateTreeSnapshot(t, e.dir)

			err := StopRepo("o/r", "42", e.dir)

			if !errors.Is(err, ErrStopFailed) {
				t.Fatalf("StopRepo = %v, want errors.Is ErrStopFailed", err)
			}
			if strings.Contains(err.Error(), e.dir) {
				t.Errorf("err text %q names a path", err.Error())
			}
			requireUnchanged(t, e, before)

			if err := lock.Close(); err != nil {
				t.Fatal(err)
			}
			if err := StopRepo("o/r", "42", e.dir); err != nil {
				t.Fatalf("second StopRepo: %v", err)
			}
			requireStopped(t, e, path, 1)
		})
	}
}

// A stop that cannot mark the record still succeeds when the record shows that
// nothing is left that could run or start a supervisor.
func TestStop_AFailedMarkSucceedsOnlyWhenNothingCanStillRun(t *testing.T) {
	stopped := func(t *testing.T, e *armEnv, owner procID) {
		t.Helper()
		seedRecordFor(t, e, supConfirmed, owner)
		if err := e.sup().stop("o/r", "42", 1, nil); err != nil {
			t.Fatal(err)
		}
	}
	refused := func(t *testing.T, e *armEnv) {
		t.Helper()
		seedRecordFor(t, e, supRequested, selfProc())
		if err := e.sup().refuse("o/r", "42", 1, reasonStoppedBeforeConfirm); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, e *armEnv, path string) (running *fixtureProc)
		// blocker is what a failing stop names; empty when the stop succeeds.
		blocker string
	}{
		{"a stopped record with a gone owner", func(t *testing.T, e *armEnv, _ string) *fixtureProc {
			stopped(t, e, procID{PID: deadPID(t), Start: "1"})
			return nil
		}, ""},
		{"a refused record", func(t *testing.T, e *armEnv, _ string) *fixtureProc {
			refused(t, e)
			return nil
		}, ""},
		{"a requested record", func(t *testing.T, e *armEnv, _ string) *fixtureProc {
			seedRecordFor(t, e, supRequested, selfProc())
			return nil
		}, "the record still shows an unfinished arm"},
		{"a stopped record with a live owner", func(t *testing.T, e *armEnv, _ string) *fixtureProc {
			owner := startOwnedFixture(t, false)
			stopped(t, e, procOf(owner.pid))
			return owner
		}, "the record names a live supervisor"},
		{"a refused record with a blocking lock", func(t *testing.T, e *armEnv, path string) *fixtureProc {
			refused(t, e)
			holder := startOwnedFixture(t, false)
			writeLock(t, path+".lock", holder.pid)
			return holder
		}, "a supervisor lock blocks it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newArmEnv(t)
			path := seedStopState(t, e)
			running := tc.setup(t, e, path)
			holdStoreLock(t, e)
			before := stateTreeSnapshot(t, e.dir)
			recordBefore := readFileBytes(t, e.recordPath())

			err := StopRepo("o/r", "42", e.dir)

			if running != nil {
				requireStillRunning(t, running)
			}
			if tc.blocker != "" {
				requireUnsettledStop(t, e, err, tc.blocker, errSupervisionBusy)
				requireUnchanged(t, e, before)
				return
			}
			if err != nil {
				t.Fatalf("StopRepo: %v", err)
			}
			requireStoppedState(t, path)
			if !bytes.Equal(readFileBytes(t, e.recordPath()), recordBefore) {
				t.Error("the record was rewritten while its store was locked")
			}
		})
	}
}

// A lock another verified supervisor takes once the record is marked belongs to
// that process or a newer arm: stop leaves it and succeeds.
func TestStop_ALockAnotherSupervisorTakesAfterTheMarkIsKept(t *testing.T) {
	for _, state := range []string{supConfirmed, supRequested} {
		t.Run(state, func(t *testing.T) {
			e := newArmEnv(t)
			path := seedStopState(t, e)
			var owner *fixtureProc
			if state == supConfirmed {
				owner = startOwnedFixture(t, false)
				seedRecordFor(t, e, state, procOf(owner.pid))
				writeLock(t, path+".lock", owner.pid)
			} else {
				seedRecordFor(t, e, state, selfProc())
			}
			other := startOwnedFixture(t, false)
			// The mark reads the clock after the lock rule has passed.
			original := supervisionNow
			fired := false
			supervisionNow = func() time.Time {
				fired = true
				writeLock(t, path+".lock", other.pid)
				return original()
			}
			t.Cleanup(func() { supervisionNow = original })

			if err := StopRepo("o/r", "42", e.dir); err != nil {
				t.Fatalf("StopRepo: %v", err)
			}

			if !fired {
				t.Fatal("the mark hook never ran")
			}
			if owner != nil {
				requireExited(t, owner)
			}
			requireStillRunning(t, other)
			if got, want := string(readFileBytes(t, path+".lock")), fmt.Sprintf("%d\n", other.pid); got != want {
				t.Errorf("lock = %q, want the other supervisor's %q", got, want)
			}
			requireStoppedState(t, path)
			e.requireRecord(supStopped, 1)
		})
	}
}

func TestStop_AnUnverifiedRecordOwnerRefusesAndChangesNothing(t *testing.T) {
	e := newArmEnv(t)
	path := seedStopState(t, e)
	owner := startUnrelatedFixture(t)
	seedRecordFor(t, e, supConfirmed, procOf(owner.pid))
	writeLock(t, path+".lock", owner.pid)
	before := stateTreeSnapshot(t, e.dir)

	err := StopRepo("o/r", "42", e.dir)

	if !errors.Is(err, ErrSupervisorUnverified) {
		t.Fatalf("StopRepo = %v, want errors.Is ErrSupervisorUnverified", err)
	}
	if want := stopText(refusalText(owner.pid)); err.Error() != want {
		t.Errorf("err text = %q, want %q", err.Error(), want)
	}
	requireStillRunning(t, owner)
	requireUnchanged(t, e, before)
}

// With no live state pid, a lock that may belong to a supervisor other than the
// record's owner refuses the stop, with or without a record.
func TestStop_ABlockingLockRefusesAndChangesNothing(t *testing.T) {
	records := map[string]func(t *testing.T, e *armEnv){
		"no record": func(*testing.T, *armEnv) {},
		"a requested record": func(t *testing.T, e *armEnv) {
			seedRecordFor(t, e, supRequested, selfProc())
		},
		"a confirmed record with a gone owner": func(t *testing.T, e *armEnv) {
			seedRecordFor(t, e, supConfirmed, procID{PID: deadPID(t), Start: "1"})
		},
		"a confirmed record with another live owner": func(t *testing.T, e *armEnv) {
			seedRecordFor(t, e, supConfirmed, procOf(startOwnedFixture(t, false).pid))
		},
	}
	locks := map[string]func(t *testing.T) string{
		"an empty lock":        func(*testing.T) string { return "" },
		"an unparseable lock":  func(*testing.T) string { return "not a pid\n" },
		"another supervisor's": func(t *testing.T) string { return fmt.Sprintf("%d\n", startOwnedFixture(t, false).pid) },
	}
	for recordName, record := range records {
		for lockName, lock := range locks {
			t.Run(lockName+" with "+recordName, func(t *testing.T) {
				e := newArmEnv(t)
				path := seedStopState(t, e)
				record(t, e)
				if err := os.WriteFile(path+".lock", []byte(lock(t)), 0o600); err != nil {
					t.Fatal(err)
				}
				before := stateTreeSnapshot(t, e.dir)

				err := StopRepo("o/r", "42", e.dir)

				if !errors.Is(err, ErrSupervisorUnverified) {
					t.Fatalf("StopRepo = %v, want errors.Is ErrSupervisorUnverified", err)
				}
				requireUnchanged(t, e, before)
			})
		}
	}
}

func TestStop_AnUnreadableRecordRefusesAndChangesNothing(t *testing.T) {
	for _, held := range []bool{true, false} {
		t.Run(fmt.Sprintf("lock held by a live child %v", held), func(t *testing.T) {
			e := newArmEnv(t)
			path := seedStopState(t, e)
			writeUnreadableRecord(t, e)
			var child *fixtureProc
			if held {
				child = startOwnedFixture(t, false)
				writeLock(t, path+".lock", child.pid)
			}
			before := stateTreeSnapshot(t, e.dir)

			err := StopRepo("o/r", "42", e.dir)

			if !errors.Is(err, ErrSupervisorUnverified) {
				t.Fatalf("StopRepo = %v, want errors.Is ErrSupervisorUnverified", err)
			}
			if strings.Contains(err.Error(), e.dir) {
				t.Errorf("err text %q names a path", err.Error())
			}
			if child != nil {
				requireStillRunning(t, child)
			}
			requireUnchanged(t, e, before)
		})
	}
}

func TestStop_AStaleLockIsRemovedAndNothingIsSignalled(t *testing.T) {
	t.Run("the confirmed owner has exited", func(t *testing.T) {
		e := newArmEnv(t)
		path := seedStopState(t, e)
		dead := deadPID(t)
		seedRecordFor(t, e, supConfirmed, procID{PID: dead, Start: "1"})
		writeLock(t, path+".lock", dead)

		if err := StopRepo("o/r", "42", e.dir); err != nil {
			t.Fatalf("StopRepo: %v", err)
		}
		requireStopped(t, e, path, 1)
	})

	t.Run("the owner pid now belongs to an unrelated process", func(t *testing.T) {
		e := newArmEnv(t)
		path := seedStopState(t, e)
		other := startUnrelatedFixture(t)
		seedRecordFor(t, e, supConfirmed, procID{PID: other.pid, Start: "1"})
		writeLock(t, path+".lock", other.pid)

		if err := StopRepo("o/r", "42", e.dir); err != nil {
			t.Fatalf("StopRepo: %v", err)
		}
		requireStillRunning(t, other)
		requireStopped(t, e, path, 1)
	})

	t.Run("there is no record", func(t *testing.T) {
		e := newArmEnv(t)
		path := seedStopState(t, e)
		writeLock(t, path+".lock", deadPID(t))

		if err := StopRepo("o/r", "42", e.dir); err != nil {
			t.Fatalf("StopRepo: %v", err)
		}
		requireMissing(t, path+".lock", "lock file")
		requireMissing(t, filepath.Join(e.dir, supervisionDirName), "supervision store")
	})
}

func TestStop_AnOwnerThatOutlivesSIGTERMFailsAndASecondStopEndsIt(t *testing.T) {
	e := newArmEnv(t)
	path := seedStopState(t, e)
	owner := startTermOnceOwner(t)
	seedRecordFor(t, e, supConfirmed, procOf(owner.pid))
	writeLock(t, path+".lock", owner.pid)

	if err := StopRepo("o/r", "42", e.dir); !errors.Is(err, ErrStopFailed) {
		t.Fatalf("StopRepo = %v, want errors.Is ErrStopFailed", err)
	}
	e.requireRecord(supStopped, 1)
	if !owner.alive() {
		t.Fatal("the fixture did not outlive its first SIGTERM")
	}

	resetExitWait = 5 * time.Second
	if err := StopRepo("o/r", "42", e.dir); err != nil {
		t.Fatalf("second StopRepo: %v", err)
	}
	requireExited(t, owner)
	requireStopped(t, e, path, 1)
}

// A supervisor signalled through the state file's own pid is stopped whether or
// not the record can be marked.
func TestStop_AfterAVerifiedStatePIDAFailedMarkOnlyWarns(t *testing.T) {
	e := newArmEnv(t)
	path := seedStopState(t, e)
	owner := startOwnedFixture(t, false)
	writeStateFile(t, path, State{PR: "42", Repo: "o/r", PID: owner.pid, Status: "running"})
	writeLock(t, path+".lock", owner.pid)
	writeUnreadableRecord(t, e)

	done := captureStderr(t)
	err := StopRepo("o/r", "42", e.dir)
	errOut := done()

	if err != nil {
		t.Fatalf("StopRepo: %v", err)
	}
	requireExited(t, owner)
	if !strings.Contains(errOut, "the supervision record was not marked stopped") {
		t.Errorf("stderr = %q, want the unmarked record warning", errOut)
	}
	requireStoppedState(t, path)
}

// A record owner other than the state file's pid is verified and ended too.
func TestStop_AfterAVerifiedStatePIDADifferentRecordOwnerIsHandled(t *testing.T) {
	setup := func(t *testing.T, other *fixtureProc) (*armEnv, string, *fixtureProc) {
		t.Helper()
		e := newArmEnv(t)
		path := seedStopState(t, e)
		statePID := startOwnedFixture(t, false)
		writeStateFile(t, path, State{PR: "42", Repo: "o/r", PID: statePID.pid, Status: "running"})
		seedRecordFor(t, e, supConfirmed, procOf(other.pid))
		return e, path, statePID
	}

	t.Run("a verified owner is terminated", func(t *testing.T) {
		other := startOwnedFixture(t, false)
		e, path, statePID := setup(t, other)
		writeLock(t, path+".lock", statePID.pid)

		if err := StopRepo("o/r", "42", e.dir); err != nil {
			t.Fatalf("StopRepo: %v", err)
		}
		requireExited(t, statePID)
		requireExited(t, other)
		requireStopped(t, e, path, 1)
	})

	t.Run("an unverified owner fails the stop unsignalled", func(t *testing.T) {
		other := startUnrelatedFixture(t)
		e, path, statePID := setup(t, other)
		recordBefore, stateBefore := readFileBytes(t, e.recordPath()), readFileBytes(t, path)

		err := StopRepo("o/r", "42", e.dir)

		if !errors.Is(err, ErrStopFailed) {
			t.Fatalf("StopRepo = %v, want errors.Is ErrStopFailed", err)
		}
		if want := stopText(refusalText(other.pid)); err.Error() != want {
			t.Errorf("err text = %q, want %q", err.Error(), want)
		}
		requireExited(t, statePID)
		requireStillRunning(t, other)
		if !bytes.Equal(readFileBytes(t, e.recordPath()), recordBefore) || !bytes.Equal(readFileBytes(t, path), stateBefore) {
			t.Error("the record or the state file was rewritten")
		}
	})
}

// processOwned is only a liveness probe on a host with no procfs, and the pid may
// have been reused. So a record owner whose start time cannot be read now is
// never signalled, one with no recorded start needs the supervisor's command
// line too, and with two matching start times the command line is not asked for.
func TestStop_ARecordOwnerWithNoComparableStartNeedsTheSupervisorCommandLine(t *testing.T) {
	starts := []struct {
		name             string
		recorded, probed bool
	}{
		{"no recorded start", false, true},
		{"no probed start", true, false},
		{"both starts", true, true},
	}
	paths := []struct {
		name        string
		afterSignal bool
		refusal     error
	}{
		{"no state pid", false, ErrSupervisorUnverified},
		{"after the state pid", true, ErrStopFailed},
	}
	for _, start := range starts {
		for _, path := range paths {
			for _, named := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, %s, command line %v", start.name, path.name, named), func(t *testing.T) {
					e := newArmEnv(t)
					file := seedStopState(t, e)
					owner := startUnrelatedFixture(t)
					proc := procOf(owner.pid)
					if !start.recorded {
						proc.Start = ""
					}
					seedRecordFor(t, e, supConfirmed, proc)
					var statePID *fixtureProc
					if path.afterSignal {
						statePID = startOwnedFixture(t, false)
						writeStateFile(t, file, State{PR: "42", Repo: "o/r", PID: statePID.pid, Status: "running"})
					} else {
						writeLock(t, file+".lock", owner.pid)
					}
					if !start.probed {
						stubSupervisionProbe(t).set(owner.pid, probeAnswer{alive: true})
					}
					// The liveness-only answer a host with no procfs gives.
					original := processOwned
					processOwned = func(pid int, pr string) bool {
						return (pid == owner.pid && syscall.Kill(pid, 0) == nil) || original(pid, pr)
					}
					t.Cleanup(func() { processOwned = original })
					// The state pid is always the supervisor; named is about the record owner.
					stubSupervisorCommandLine(t, func(pid int, _ string) bool { return pid != owner.pid || named })
					before := stateTreeSnapshot(t, e.dir)

					err := StopRepo("o/r", "42", e.dir)

					if statePID != nil {
						requireExited(t, statePID)
					}
					if !start.probed || (!start.recorded && !named) {
						if !errors.Is(err, path.refusal) {
							t.Fatalf("StopRepo = %v, want errors.Is %v", err, path.refusal)
						}
						requireStillRunning(t, owner)
						requireUnchanged(t, e, before)
						return
					}
					if err != nil {
						t.Fatalf("StopRepo: %v", err)
					}
					requireExited(t, owner)
					requireStopped(t, e, file, 1)
				})
			}
		}
	}
}

// Each check of a record owner reads its start time once and decides liveness and
// identity from that reading: an empty one refuses even when the next would
// succeed, and only a reading equal to the recorded start is signalled. A
// differing first reading is a reused pid: it is left running and stop succeeds.
func TestStop_ARecordOwnerIsSignalledOnlyOnAStartTimeThatCompares(t *testing.T) {
	const recorded, other = "1000", "2000"
	cases := []struct {
		name  string
		reads []string // successive start reads of the owner; the last repeats
		// refusedAt is the check that refuses (1, or 2 just before the signal).
		refusedAt int
		signalled bool
	}{
		{name: "empty then matching", reads: []string{"", recorded}, refusedAt: 1},
		{name: "always empty", reads: []string{""}, refusedAt: 1},
		{name: "matching then empty", reads: []string{recorded, ""}, refusedAt: 2},
		{name: "matching then differing", reads: []string{recorded, other}, refusedAt: 2},
		{name: "differing", reads: []string{other}},
		{name: "matching", reads: []string{recorded}, signalled: true},
	}
	paths := []struct {
		name        string
		afterSignal bool
		firstCheck  error
	}{
		{"no state pid", false, ErrSupervisorUnverified},
		{"after the state pid", true, ErrStopFailed},
	}
	for _, c := range cases {
		for _, path := range paths {
			t.Run(c.name+", "+path.name, func(t *testing.T) {
				e := newArmEnv(t)
				file := seedStopState(t, e)
				owner := startOwnedFixture(t, false)
				seedRecordFor(t, e, supConfirmed, procID{PID: owner.pid, Start: recorded})
				if path.afterSignal {
					statePID := startOwnedFixture(t, false)
					writeStateFile(t, file, State{PR: "42", Repo: "o/r", PID: statePID.pid, Status: "running"})
				}
				reads := c.reads
				original := supervisionProbe
				supervisionProbe = func(pid int) (string, bool) {
					if pid != owner.pid {
						return original(pid)
					}
					start := reads[0]
					if len(reads) > 1 {
						reads = reads[1:]
					}
					return start, syscall.Kill(pid, 0) == nil
				}
				t.Cleanup(func() { supervisionProbe = original })

				err := StopRepo("o/r", "42", e.dir)

				if c.refusedAt > 0 {
					want := path.firstCheck
					if c.refusedAt == 2 {
						want = ErrStopFailed
					}
					if !errors.Is(err, want) {
						t.Fatalf("StopRepo = %v, want errors.Is %v", err, want)
					}
					requireStillRunning(t, owner)
					return
				}
				if err != nil {
					t.Fatalf("StopRepo: %v", err)
				}
				if c.signalled {
					requireExited(t, owner)
				} else {
					requireStillRunning(t, owner)
				}
			})
		}
	}
}

// A record that cannot be marked is still read: the other live owner it names is
// ended, or fails the stop when it cannot be verified.
func TestStop_AfterAVerifiedStatePIDABusyStoreStillHandlesTheRecordOwner(t *testing.T) {
	for _, verified := range []bool{true, false} {
		t.Run(fmt.Sprintf("verified %v", verified), func(t *testing.T) {
			e := newArmEnv(t)
			path := seedStopState(t, e)
			statePID := startOwnedFixture(t, false)
			writeStateFile(t, path, State{PR: "42", Repo: "o/r", PID: statePID.pid, Status: "running"})
			writeLock(t, path+".lock", statePID.pid)
			var other *fixtureProc
			if verified {
				other = startOwnedFixture(t, false)
			} else {
				other = startUnrelatedFixture(t)
			}
			seedRecordFor(t, e, supConfirmed, procOf(other.pid))
			holdStoreLock(t, e)
			recordBefore, stateBefore := readFileBytes(t, e.recordPath()), readFileBytes(t, path)

			done := captureStderr(t)
			err := StopRepo("o/r", "42", e.dir)
			errOut := done()

			requireExited(t, statePID)
			if !bytes.Equal(readFileBytes(t, e.recordPath()), recordBefore) {
				t.Error("the record was rewritten while its store was locked")
			}
			if !verified {
				if !errors.Is(err, ErrStopFailed) {
					t.Fatalf("StopRepo = %v, want errors.Is ErrStopFailed", err)
				}
				requireStillRunning(t, other)
				if !bytes.Equal(readFileBytes(t, path), stateBefore) {
					t.Error("the state file was rewritten")
				}
				return
			}
			if err != nil {
				t.Fatalf("StopRepo: %v", err)
			}
			requireExited(t, other)
			requireStoppedState(t, path)
			if !strings.Contains(errOut, "the supervision record was not marked stopped") {
				t.Errorf("stderr = %q, want the unmarked record warning", errOut)
			}
		})
	}
}

// requireUnsettledStop pins the failure of a stop whose record could not be
// marked: it names what blocks it and why the mark failed, without a path, and is
// not the refusal class of a stop that changed nothing.
func requireUnsettledStop(t *testing.T, e *armEnv, err error, blocker string, markErr error) {
	t.Helper()
	if !errors.Is(err, ErrStopFailed) || !errors.Is(err, markErr) {
		t.Fatalf("StopRepo = %v, want errors.Is ErrStopFailed and the mark error %v", err, markErr)
	}
	if errors.Is(err, ErrSupervisorUnverified) {
		t.Errorf("err %q is errors.Is ErrSupervisorUnverified", err)
	}
	for _, want := range []string{blocker, markErr.Error()} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err text %q, want it to contain %q", err.Error(), want)
		}
	}
	if strings.Contains(err.Error(), e.dir) {
		t.Errorf("err text %q names a path", err.Error())
	}
}

func TestStop_AFailedMarkOfAnUnreadableFileNamesTheCause(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode 0 file")
	}
	e := newArmEnv(t)
	seedStopState(t, e)
	seedRecordFor(t, e, supRequested, selfProc())
	if err := os.Chmod(e.recordPath(), 0); err != nil {
		t.Fatal(err)
	}

	err := StopRepo("o/r", "42", e.dir)

	requireUnsettledStop(t, e, err, "the record could not be read", errSupervisionIO)
}

func TestStop_AnUndecodableStateEndsTheRecordOwnerBeforeRemovingTheFile(t *testing.T) {
	e := newArmEnv(t)
	e.mkdir()
	path := statePath(e.dir, "o/r", "42")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	owner := startOwnedFixture(t, false)
	seedRecordFor(t, e, supConfirmed, procOf(owner.pid))
	writeLock(t, path+".lock", owner.pid)

	if err := Stop("42", e.dir); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	requireExited(t, owner)
	requireMissing(t, path, "state file")
	requireMissing(t, path+".lock", "lock file")
	e.requireRecord(supStopped, 1)
}

// The undecodable file is removed only once the record's owner has exited.
func TestStop_AnUndecodableStateIsKeptWhileTheRecordOwnerRuns(t *testing.T) {
	e := newArmEnv(t)
	e.mkdir()
	path := statePath(e.dir, "o/r", "42")
	corrupt := []byte("{not json")
	if err := os.WriteFile(path, corrupt, 0o600); err != nil {
		t.Fatal(err)
	}
	owner := startTermOnceOwner(t)
	seedRecordFor(t, e, supConfirmed, procOf(owner.pid))
	writeLock(t, path+".lock", owner.pid)

	if err := Stop("42", e.dir); !errors.Is(err, ErrStopFailed) {
		t.Fatalf("Stop = %v, want errors.Is ErrStopFailed", err)
	}
	if !owner.alive() {
		t.Fatal("the fixture did not outlive its first SIGTERM")
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, corrupt) {
		t.Fatalf("state file = %q, %v; want it kept while its owner runs", got, err)
	}

	resetExitWait = 5 * time.Second
	if err := Stop("42", e.dir); err != nil {
		t.Fatalf("second Stop: %v", err)
	}
	requireExited(t, owner)
	requireMissing(t, path, "state file")
}

func TestStopForwarded_AnotherReposStateWithNoPIDLeavesTheOwnerRunning(t *testing.T) {
	e := newArmEnv(t)
	path := seedStopState(t, e)
	writeStateFile(t, path, State{PR: "42", Repo: "o/other", Status: "running"})
	owner := startOwnedFixture(t, false)
	seedRecordFor(t, e, supConfirmed, procOf(owner.pid))
	writeLock(t, path+".lock", owner.pid)
	before := stateTreeSnapshot(t, e.dir)

	err := StopForwarded("o/r", "42", e.dir)

	requireRepoNotOwned(t, err, e.dir, "o/other")
	requireStillRunning(t, owner)
	requireUnchanged(t, e, before)
}

// -- #2023: a stopped arm is never adopted -------------------------------------

func TestRun_DaemonChildRefusesARecordStoppedBeforeItAdopted(t *testing.T) {
	parent := forwardedParent()
	for _, tc := range []struct {
		name  string
		child func() procID
		// seen is the parent the arming child reads.
		seen procID
	}{
		{"the child already recorded", selfProc, parent},
		{"the child not yet recorded", func() procID { return procID{} }, parent},
		{"a reparented recorded child", selfProc, procOf(1)},
		{"a recorded child that cannot read its parent's start", selfProc, procID{PID: parent.PID}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newAdoptionEnvChild(t, parent, tc.seen, originOf(forwardedLaunchID, procID{}), tc.child())
			if err := e.sup().stop("o/r", "42", 1, nil); err != nil {
				t.Fatal(err)
			}
			before := readFileBytes(t, e.recordPath())

			res, err := e.arm()

			if err == nil || res.Outcome != OutcomeRefused || res.Generation != 1 ||
				res.Reason != "the arm was stopped before the supervisor confirmed" {
				t.Fatalf("Arm = %+v, %v; want refused at generation 1 as stopped before confirmation", res, err)
			}
			if e.started.Load() != 0 {
				t.Errorf("supervisors started = %d, want 0", e.started.Load())
			}
			if after := readFileBytes(t, e.recordPath()); !bytes.Equal(after, before) {
				t.Errorf("record = %s, want it unchanged %s", after, before)
			}
		})
	}
}

// Only the daemon's own stopped record refuses its child, known by its parent or
// by the record naming it: every other stopped record is superseded as before.
func TestRequestAdopting_OnlyTheParentsStoppedLaunchRecordRefuses(t *testing.T) {
	parent := forwardedParent()
	other := procID{PID: parent.PID, Start: parent.Start + "9"}
	launchOrigin := originOf(forwardedLaunchID, procID{})
	anotherChild := procID{PID: probeFakeRequesterID, Start: "1"}
	for _, tc := range []struct {
		name    string
		origin  string
		parent  procID
		child   procID
		refused bool
	}{
		{"the parent's launch record", launchOrigin, parent, procID{}, true},
		{"the recorded child under another parent", launchOrigin, other, selfProc(), true},
		{"the recorded child with a zero parent", launchOrigin, procID{}, selfProc(), true},
		{"a process origin", originOf("", parent), parent, procID{}, false},
		{"a process origin naming the child", originOf("", parent), parent, selfProc(), false},
		{"another parent", launchOrigin, other, procID{}, false},
		{"another parent and another child", launchOrigin, other, anotherChild, false},
		{"a zero parent", launchOrigin, procID{}, procID{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newAdoptionEnvChild(t, parent, tc.parent, tc.origin, tc.child)
			if err := e.sup().stop("o/r", "42", 1, nil); err != nil {
				t.Fatal(err)
			}

			verdict, rec, err := e.sup().requestAdopting("o/r", "42", launchOrigin, selfProc(), tc.parent)
			if err != nil {
				t.Fatal(err)
			}

			if tc.refused {
				if verdict == verdictFresh || rec.Generation != 1 || rec.State != supStopped {
					t.Fatalf("verdict %d, record %+v; want no new arm over the stopped record", verdict, rec)
				}
				e.requireRecord(supStopped, 1)
				return
			}
			if verdict != verdictFresh || rec.Generation != 2 {
				t.Fatalf("verdict %d, generation %d; want a fresh arm at generation 2", verdict, rec.Generation)
			}
		})
	}
}

// The daemon marks the child it starts with the record's generation, so a stop of
// that generation is final whatever the record says about parent and child.
func TestRun_AMarkedArmNeverStartsAfterAStop(t *testing.T) {
	const marker = "CENCI_BABYSIT_ARM_GENERATION"
	const stopped = "the arm was stopped before the supervisor confirmed"
	const invalid = "the forwarded arm's generation marker is invalid"
	parent := forwardedParent()
	reparented := procOf(1)
	value := func(s string) *string { return &s }
	for _, tc := range []struct {
		name   string
		marker *string // nil is a host arm
		seen   procID  // the parent the child reads
		reason string  // "" wants a fresh confirmed arm
	}{
		{"a reparented child not yet recorded", value("1"), reparented, stopped},
		{"a child that cannot read its parent's start", value("1"), procID{PID: parent.PID}, stopped},
		{"a stop older than the marked generation", value("2"), reparented, ""},
		{"no marker", nil, reparented, ""},
		{"an empty marker", value(""), reparented, invalid},
		{"a zero marker", value("0"), reparented, invalid},
		{"a marker that is not a number", value("one"), reparented, invalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newAdoptionEnvChild(t, parent, tc.seen, originOf(forwardedLaunchID, procID{}), procID{})
			if err := e.sup().stop("o/r", "42", 1, nil); err != nil {
				t.Fatal(err)
			}
			before := readFileBytes(t, e.recordPath())
			t.Setenv(marker, "")
			if tc.marker == nil {
				if err := os.Unsetenv(marker); err != nil {
					t.Fatal(err)
				}
			} else {
				t.Setenv(marker, *tc.marker)
				// The daemon that marks a child also hands it the repository (#2111).
				t.Setenv("CENCI_BABYSIT_ARM_REPO", "o/r")
			}

			res, err := e.arm()

			if v, set := os.LookupEnv(marker); set {
				t.Errorf("%s = %q after the arm, want it unset", marker, v)
			}
			if tc.reason == "" {
				if err != nil || res.Outcome != OutcomeConfirmed || res.Generation != 2 || e.started.Load() != 1 {
					t.Fatalf("Arm = %+v, %v (started %d); want confirmed at generation 2", res, err, e.started.Load())
				}
				return
			}
			if err == nil || res.Outcome != OutcomeRefused || res.Reason != tc.reason || e.started.Load() != 0 {
				t.Fatalf("Arm = %+v, %v (started %d); want refused as %q", res, err, e.started.Load(), tc.reason)
			}
			if after := readFileBytes(t, e.recordPath()); !bytes.Equal(after, before) {
				t.Errorf("record = %s, want it unchanged %s", after, before)
			}
		})
	}
	if got := ScrubSupervisorEnv([]string{marker + "=1", "CENCI_BABYSIT_ARM_REPO=o/r", "A=b"}); !slices.Equal(got, []string{"A=b"}) {
		t.Errorf("ScrubSupervisorEnv = %q, want the marker and the repository stripped", got)
	}
}

// Every on-host refusal and failure of a stop names what to do next.
func TestStop_ErrorsNameTheNextStep(t *testing.T) {
	for _, tc := range []struct {
		name string
		// setup arranges the failure and returns the whole expected error text.
		setup func(t *testing.T, e *armEnv, path string) string
	}{
		{"an unreadable record", func(t *testing.T, e *armEnv, _ string) string {
			writeUnreadableRecord(t, e)
			return "the supervision record for PR #42 is unreadable or untrusted, so a supervisor cannot be ruled out; nothing was stopped; " +
				"make sure no `cenci babysit 42` process for o/r is running, fix the owner and mode of the PR's supervision record and its directories or move the record aside, then run `cenci babysit stop 42` again"
		}},
		{"a blocking lock", func(t *testing.T, _ *armEnv, path string) string {
			if err := os.WriteFile(path+".lock", nil, 0o600); err != nil {
				t.Fatal(err)
			}
			return "supervisor already running for PR #42 (the lock file is empty); " +
				"end any `cenci babysit 42` process for o/r still running, remove the PR's .lock file from the babysit state directory if one remains, then run `cenci babysit stop 42` again"
		}},
		{"a blocking lock beside a gone state pid", func(t *testing.T, _ *armEnv, path string) string {
			writeStateFile(t, path, State{PR: "42", Repo: "o/r", PID: deadPID(t), Status: "running"})
			if err := os.WriteFile(path+".lock", nil, 0o600); err != nil {
				t.Fatal(err)
			}
			return "supervisor already running for PR #42 (the lock file is empty); " +
				"end any `cenci babysit 42` process for o/r still running, remove the PR's .lock file from the babysit state directory if one remains, then run `cenci babysit stop 42` again"
		}},
		{"an unverified pid", func(t *testing.T, e *armEnv, _ string) string {
			owner := startUnrelatedFixture(t)
			seedRecordFor(t, e, supConfirmed, procOf(owner.pid))
			return fmt.Sprintf("refusing to signal pid %d: it is not the recorded cenci babysit process; "+
				"end it if it is the supervisor for PR #42 in o/r, otherwise wait for it to exit, then run `cenci babysit stop 42` again", owner.pid)
		}},
		{"an owner that outlives SIGTERM", func(t *testing.T, e *armEnv, _ string) string {
			owner := startTermOnceOwner(t)
			seedRecordFor(t, e, supConfirmed, procOf(owner.pid))
			return fmt.Sprintf("supervisor for PR #42 did not exit within %s of SIGTERM; its state was not changed; "+
				"it is safe to re-run `cenci babysit stop 42`, and if pid %d still does not exit, end it first", resetExitWait, owner.pid)
		}},
		{"an unreadable lock", func(t *testing.T, _ *armEnv, path string) string {
			// A directory fails the read whatever the uid.
			if err := os.Mkdir(path+".lock", 0o700); err != nil {
				t.Fatal(err)
			}
			_, readErr := os.ReadFile(path + ".lock")
			return fmt.Sprintf("the lock for PR #42 could not be read (%v), so a supervisor cannot be ruled out; nothing was stopped; ", readErr) +
				"make sure no `cenci babysit 42` process for o/r is running, fix the owner and mode of the PR's .lock file or remove it, then run `cenci babysit stop 42` again"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newArmEnv(t)
			want := tc.setup(t, e, seedStopState(t, e))
			if err := StopRepo("o/r", "42", e.dir); err == nil || err.Error() != want {
				t.Errorf("StopRepo = %v\nwant %s", err, want)
			}
		})
	}
}

// -- #2061: a state pid on a host without procfs, and the unreadable lock -----

// stubNoProcfsOwnership models a host without procfs on Linux: processOwned is
// only a liveness probe there, so the command line is the one thing that can
// confirm a state pid.
func stubNoProcfsOwnership(t *testing.T) {
	t.Helper()
	stubProcfsAvailable(t, false)
	original := processOwned
	processOwned = func(pid int, _ string) bool { return syscall.Kill(pid, 0) == nil }
	t.Cleanup(func() { processOwned = original })
}

// seedStatePID records p as o/r PR 42's supervisor in the state file, the lock
// and a confirmed supervision record.
func seedStatePID(t *testing.T, e *armEnv, p *fixtureProc) string {
	t.Helper()
	path := seedStopState(t, e)
	writeStateFile(t, path, State{PR: "42", Repo: "o/r", Agent: "claude", PID: p.pid, Status: "running"})
	writeLock(t, path+".lock", p.pid)
	seedRecordFor(t, e, supConfirmed, procOf(p.pid))
	return path
}

// requireUnverifiedStop pins a refused stop of p: the class, the exact text, the
// process left running and nothing on disk changed.
func requireUnverifiedStop(t *testing.T, e *armEnv, err error, p *fixtureProc, before map[string]string) {
	t.Helper()
	if !errors.Is(err, ErrSupervisorUnverified) {
		t.Errorf("StopRepo = %v, want errors.Is ErrSupervisorUnverified", err)
	}
	if want := stopText(refusalText(p.pid)); err == nil || err.Error() != want {
		t.Errorf("StopRepo = %v\nwant %s", err, want)
	}
	requireStillRunning(t, p)
	requireUnchanged(t, e, before)
}

func TestStop_AStatePIDWithoutProcfsThatIsNotTheSupervisorIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name  string
		start func(t *testing.T) *fixtureProc
	}{
		{"an unrelated process", startUnrelatedFixture},
		{"another PR's supervisor", func(t *testing.T) *fixtureProc {
			return startScriptFixtureFor(t, "142", `: > "$2"; sleep 30; :`)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newArmEnv(t)
			p := tc.start(t)
			seedStatePID(t, e, p)
			stubNoProcfsOwnership(t)
			before := stateTreeSnapshot(t, e.dir)

			err := StopRepo("o/r", "42", e.dir)

			requireUnverifiedStop(t, e, err, p, before)
		})
	}
}

func TestStop_AConfirmedStatePIDWithoutProcfsIsStopped(t *testing.T) {
	e := newArmEnv(t)
	owner := startOwnedFixture(t, false)
	path := seedStatePID(t, e, owner)
	stubNoProcfsOwnership(t)

	if err := StopRepo("o/r", "42", e.dir); err != nil {
		t.Fatalf("StopRepo: %v", err)
	}

	requireExited(t, owner)
	requireStopped(t, e, path, 1)
}

// A `ps` that fails or times out refuses a healthy supervisor, and re-running
// the stop once it answers ends it.
func TestStop_AStatePIDWithoutProcfsIsStoppedOnceItsCommandLineCanBeRead(t *testing.T) {
	e := newArmEnv(t)
	owner := startOwnedFixture(t, false)
	path := seedStatePID(t, e, owner)
	stubNoProcfsOwnership(t)
	answers := false
	stubSupervisorCommandLine(t, func(int, string) bool { return answers })
	before := stateTreeSnapshot(t, e.dir)

	err := StopRepo("o/r", "42", e.dir)

	requireUnverifiedStop(t, e, err, owner, before)

	answers = true
	if err := StopRepo("o/r", "42", e.dir); err != nil {
		t.Fatalf("second StopRepo: %v", err)
	}
	requireExited(t, owner)
	requireStopped(t, e, path, 1)
}

func TestStop_AGoneStatePIDWithoutProcfsIsClearedWithoutReadingItsCommandLine(t *testing.T) {
	dir, path := hostStopFixture(t, "o/r", "42")
	dead := deadPID(t)
	writeStateFile(t, path, State{PR: "42", Repo: "o/r", PID: dead, Status: "running"})
	writeLock(t, path+".lock", dead)
	stubNoProcfsOwnership(t)
	var asked []int
	stubSupervisorCommandLine(t, func(pid int, _ string) bool {
		asked = append(asked, pid)
		return false
	})

	if err := StopRepo("o/r", "42", dir); err != nil {
		t.Fatalf("StopRepo: %v", err)
	}

	requireStoppedState(t, path)
	requireMissing(t, path+".lock", "lock file")
	if slices.Contains(asked, dead) {
		t.Errorf("command line asked for %v, want it never asked for the gone pid %d", asked, dead)
	}
}

// Where procfs is readable, neither the command line nor the recorded start of a state
// pid is read with `ps`.
func TestStop_AVerifiedStatePIDWithProcfsNeverRunsPS(t *testing.T) {
	dir, path := hostStopFixture(t, "o/r", "42")
	owner := startOwnedFixture(t, false)
	writeStateWithStart(t, path, State{PR: "42", Repo: "o/r", PID: owner.pid, Status: "running"}, procOf(owner.pid).Start)
	writeLock(t, path+".lock", owner.pid)
	stubProcfsAvailable(t, true)
	forbidPSCommandLine(t)
	stubPSStartTime(t, func(pid int) string {
		t.Errorf("ps read the start of pid %d on a host with procfs", pid)
		return ""
	})

	if err := StopRepo("o/r", "42", dir); err != nil {
		t.Fatalf("StopRepo: %v", err)
	}

	requireExited(t, owner)
	requireStoppedState(t, path)
}

// -- #2070: the recorded start, the second check and the real `ps` -------------

// rawState decodes the state file at path as the raw JSON it holds, so a test reads keys
// by their on-disk names.
func rawState(t *testing.T, path string) map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(readFileBytes(t, path)))
	dec.UseNumber()
	var raw map[string]any
	if err := dec.Decode(&raw); err != nil {
		t.Fatalf("decode state %s: %v", path, err)
	}
	return raw
}

// writeStateWithStart writes s with start recorded beside its pid. An empty start would
// silently test the no-recorded-start rule instead, so it fails the fixture.
func writeStateWithStart(t *testing.T, path string, s State, start string) {
	t.Helper()
	if start == "" {
		t.Fatal("fixture: no start time to record")
	}
	s.PIDStart = start
	writeStateFile(t, path, s)
}

// requireNoRecordedPID fails when the state file still records a pid or its start.
func requireNoRecordedPID(t *testing.T, path string) {
	t.Helper()
	raw := rawState(t, path)
	if raw["repo"] != "o/r" {
		t.Fatalf("state %v has no identity, want a real saved state", raw)
	}
	for _, key := range []string{"pid", "pidStart"} {
		if v, ok := raw[key]; ok {
			t.Errorf("state file still records %s = %v, want the key absent", key, v)
		}
	}
}

// otherStart is a start time that is not p's.
func otherStart(p *fixtureProc) string { return procOf(p.pid).Start + "9" }

// A supervisor that takes its lock records its own start beside its pid. The start comes
// from the supervision probe, and the schema version does not move.
func TestRun_ASupervisorRecordsItsStartTimeBesideItsPID(t *testing.T) {
	const start = "987654"
	for _, tc := range []struct {
		name  string
		child bool
	}{
		{"--once", false},
		{"the detached supervisor", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newArmEnv(t)
			e.mkdir() // neither path arms, so nothing else creates the state directory
			if tc.child {
				t.Setenv("CENCI_BABYSIT_SUPERVISOR", "1")
			}
			stubSupervisionProbe(t).set(os.Getpid(), probeAnswer{start: start, alive: true})
			originalSleep := sleep
			sleep = func(time.Duration) { t.Fatal("the supervisor waited for a second tick") }
			t.Cleanup(func() { sleep = originalSleep })
			path := statePath(e.dir, "o/r", "42")
			var atFirstTick map[string]any
			execGh = func(args ...string) (string, string, error) {
				switch {
				case len(args) > 0 && args[0] == "repo":
					return "o/r\n", "", nil
				case len(args) > 1 && args[0] == "pr" && args[1] == "view":
					if atFirstTick == nil {
						atFirstTick = rawState(t, path)
					}
					if tc.child {
						return `{"number":42,"title":"Done","state":"MERGED","url":"https://github.com/o/r/pull/42","closingIssuesReferences":[]}`, "", nil
					}
				}
				return "", "", errors.New("exit status 1")
			}

			opts := e.opts()
			opts.Once = !tc.child
			err := Run(opts)

			if atFirstTick == nil {
				t.Fatalf("the first tick never ran (Run = %v)", err)
			}
			if got := fmt.Sprint(atFirstTick["pid"]); got != strconv.Itoa(os.Getpid()) {
				t.Errorf("pid = %s, want this process %d", got, os.Getpid())
			}
			if got := atFirstTick["pidStart"]; got != start {
				t.Errorf("pidStart = %v, want %q", got, start)
			}
			if got := fmt.Sprint(atFirstTick["schemaVersion"]); got != "2" {
				t.Errorf("schemaVersion = %s, want 2", got)
			}
		})
	}
}

// A supervisor that cannot read its own start time says so in its log, since it records no
// pidStart and stop, reset and resolve then have the command line alone.
func TestRun_ASupervisorLogsAnUnreadableOwnStartTime(t *testing.T) {
	const line = "babysit: PR #42: own start time could not be read; pidStart not recorded\n"
	for _, tc := range []struct {
		name  string
		start string
		want  int
	}{
		{"unreadable start", "", 1},
		{"readable start", "987654", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newArmEnv(t)
			e.mkdir()
			stubSupervisionProbe(t).set(os.Getpid(), probeAnswer{start: tc.start, alive: true})
			execGh = func(args ...string) (string, string, error) {
				if len(args) > 0 && args[0] == "repo" {
					return "o/r\n", "", nil
				}
				return "", "", errors.New("exit status 1")
			}
			opts := e.opts()
			opts.Once = true

			stderr := captureStderr(t)
			err := Run(opts)
			out := stderr()

			if raw := rawState(t, statePath(e.dir, "o/r", "42")); raw["repo"] != "o/r" {
				t.Fatalf("state %v has no identity, want a supervisor that took its lock (Run = %v)", raw, err)
			}
			if got := strings.Count(out, line); got != tc.want {
				t.Errorf("stderr carries the line %d times, want %d:\n%s", got, tc.want, out)
			}
		})
	}
}

// An arm over a state that records a dead supervisor leaves neither its pid nor its start.
func TestArm_TheArmingWriteDropsTheRecordedPIDAndStart(t *testing.T) {
	e := newArmEnv(t)
	path := seedStopState(t, e)
	writeStateWithStart(t, path, State{PR: "42", Repo: "o/r", Agent: "claude", PID: deadPID(t), Status: "running"}, "123")

	if _, err := e.arm(); err != nil {
		t.Fatalf("Arm: %v", err)
	}

	requireNoRecordedPID(t, path)
}

// seedStatePIDStart is seedStatePID with start recorded beside the state pid.
func seedStatePIDStart(t *testing.T, e *armEnv, p *fixtureProc, start string) string {
	t.Helper()
	path := seedStatePID(t, e, p)
	writeStateWithStart(t, path, State{PR: "42", Repo: "o/r", Agent: "claude", PID: p.pid, Status: "running"}, start)
	return path
}

// A matching start and command line end the supervisor, and the stopped state records
// neither pid nor start.
func TestStop_AStatePIDWithAMatchingStartAndCommandLineIsStopped(t *testing.T) {
	e := newArmEnv(t)
	owner := startOwnedFixture(t, false)
	path := seedStatePIDStart(t, e, owner, procOf(owner.pid).Start)

	if err := StopRepo("o/r", "42", e.dir); err != nil {
		t.Fatalf("StopRepo: %v", err)
	}

	requireExited(t, owner)
	requireStopped(t, e, path, 1)
	requireNoRecordedPID(t, path)
}

// The command line matches the PR, but the pid started at another time than the recorded
// supervisor: it is another process, such as another repository's supervisor of PR 42.
func TestStop_AStatePIDWhoseStartDiffersFromTheRecordedOneIsRefused(t *testing.T) {
	e := newArmEnv(t)
	p := startOwnedFixture(t, false)
	seedStatePIDStart(t, e, p, otherStart(p))
	before := stateTreeSnapshot(t, e.dir)

	err := StopRepo("o/r", "42", e.dir)

	requireUnverifiedStop(t, e, err, p, before)
}

// A state with a pid and no start (an older binary, or a failed start read) is decided by
// the command line alone.
func TestStop_AStatePIDWithNoRecordedStartNeedsOnlyTheCommandLine(t *testing.T) {
	t.Run("a matching command line is stopped", func(t *testing.T) {
		e := newArmEnv(t)
		owner := startOwnedFixture(t, false)
		path := seedStatePID(t, e, owner)

		if err := StopRepo("o/r", "42", e.dir); err != nil {
			t.Fatalf("StopRepo: %v", err)
		}

		requireExited(t, owner)
		requireStopped(t, e, path, 1)
	})

	t.Run("another command line is refused", func(t *testing.T) {
		e := newArmEnv(t)
		p := startUnrelatedFixture(t)
		seedStatePID(t, e, p)
		before := stateTreeSnapshot(t, e.dir)

		err := StopRepo("o/r", "42", e.dir)

		requireUnverifiedStop(t, e, err, p, before)
	})
}

// A recorded start that cannot be compared now refuses, and the same stop succeeds once
// the start can be read.
func TestStop_ARecordedStartThatCannotBeReadRefusesUntilItCan(t *testing.T) {
	e := newArmEnv(t)
	owner := startOwnedFixture(t, false)
	start := procOf(owner.pid).Start
	path := seedStatePIDStart(t, e, owner, start)
	probe := stubSupervisionProbe(t)
	probe.set(owner.pid, probeAnswer{alive: true})
	before := stateTreeSnapshot(t, e.dir)

	err := StopRepo("o/r", "42", e.dir)

	requireUnverifiedStop(t, e, err, owner, before)

	probe.set(owner.pid, probeAnswer{start: start, alive: true})
	if err := StopRepo("o/r", "42", e.dir); err != nil {
		t.Fatalf("second StopRepo: %v", err)
	}
	requireExited(t, owner)
	requireStopped(t, e, path, 1)
}

// The pid is verified again just before the signal: a check that passes and then fails on
// a live process signals nothing.
func TestStop_ASecondCheckThatFailsOnALiveStatePIDSignalsNothing(t *testing.T) {
	e := newArmEnv(t)
	owner := startOwnedFixture(t, false)
	seedStatePIDStart(t, e, owner, procOf(owner.pid).Start)
	checks := 0
	stubSupervisorCommandLine(t, func(int, string) bool {
		checks++
		return checks == 1
	})
	before := stateTreeSnapshot(t, e.dir)

	err := StopRepo("o/r", "42", e.dir)

	requireUnverifiedStop(t, e, err, owner, before)
	if checks != 2 {
		t.Errorf("command line checks = %d, want one before and one just before the signal", checks)
	}
}

// A supervisor that exits between the first check and the signal counts as exited.
func TestStop_ASupervisorThatExitsBeforeTheSignalCountsAsExited(t *testing.T) {
	e := newArmEnv(t)
	owner := startOwnedFixture(t, false)
	path := seedStatePIDStart(t, e, owner, procOf(owner.pid).Start)
	checks := 0
	stubSupervisorCommandLine(t, func(pid int, pr string) bool {
		checks++
		if checks == 1 {
			return true
		}
		if err := owner.cmd.Process.Kill(); err != nil {
			t.Errorf("kill the fixture: %v", err)
		}
		<-owner.done // reaped before the check answers
		return false
	})

	if err := StopRepo("o/r", "42", e.dir); err != nil {
		t.Fatalf("StopRepo: %v", err)
	}

	if checks != 2 {
		t.Errorf("command line checks = %d, want the second check to have run", checks)
	}
	requireStopped(t, e, path, 1)
}

// A record owner is verified again just before the signal too, start comparison included.
// Both record-owner paths fail with ErrStopFailed, since the record is already stopped.
func TestStop_ASecondCheckThatFailsOnALiveRecordOwnerIsErrStopFailed(t *testing.T) {
	for _, afterSignal := range []bool{false, true} {
		for _, cause := range []string{"the command line stops matching", "the start time changes"} {
			t.Run(fmt.Sprintf("after the state pid %v, %s", afterSignal, cause), func(t *testing.T) {
				e := newArmEnv(t)
				file := seedStopState(t, e)
				owner := startOwnedFixture(t, false)
				proc := procOf(owner.pid)
				byStart := cause == "the start time changes"
				if !byStart {
					proc.Start = "" // no comparable start, so the command line is asked
				}
				seedRecordFor(t, e, supConfirmed, proc)
				var statePID *fixtureProc
				if afterSignal {
					statePID = startOwnedFixture(t, false)
					writeStateFile(t, file, State{PR: "42", Repo: "o/r", PID: statePID.pid, Status: "running"})
				}
				if byStart {
					// The record is marked after the first check: the pid is reused then.
					probe := stubSupervisionProbe(t)
					original := supervisionNow
					supervisionNow = func() time.Time {
						probe.set(owner.pid, probeAnswer{start: proc.Start + "9", alive: true})
						return original()
					}
					t.Cleanup(func() { supervisionNow = original })
				} else {
					checks := 0
					stubSupervisorCommandLine(t, func(pid int, _ string) bool {
						if pid != owner.pid {
							return true
						}
						checks++
						return checks == 1
					})
				}

				err := StopRepo("o/r", "42", e.dir)

				if !errors.Is(err, ErrStopFailed) {
					t.Errorf("StopRepo = %v, want errors.Is ErrStopFailed", err)
				}
				if want := stopText(refusalText(owner.pid)); err == nil || err.Error() != want {
					t.Errorf("StopRepo = %v\nwant %s", err, want)
				}
				requireStillRunning(t, owner)
				if statePID != nil {
					requireExited(t, statePID)
				}
			})
		}
	}
}

// processOwned may fall back to liveness even while procfs reads as available: a command
// line must still match before a state pid is signalled.
func TestStop_AStatePIDConfirmedOnlyByLivenessIsRefused(t *testing.T) {
	e := newArmEnv(t)
	p := startUnrelatedFixture(t)
	seedStatePID(t, e, p)
	stubNoProcfsOwnership(t)
	stubProcfsAvailable(t, true)
	before := stateTreeSnapshot(t, e.dir)

	err := StopRepo("o/r", "42", e.dir)

	requireUnverifiedStop(t, e, err, p, before)
}

// With no procfs, the installed `ps` alone confirms a supervisor and refuses anything else.
func TestStop_WithoutProcfsTheInstalledPSDecidesWhichStatePIDIsSignalled(t *testing.T) {
	t.Run("a supervisor is stopped", func(t *testing.T) {
		e := newArmEnv(t)
		owner := startOwnedFixture(t, false)
		useRealPS(t)
		path := seedStatePIDStart(t, e, owner, procOf(owner.pid).Start)

		if err := StopRepo("o/r", "42", e.dir); err != nil {
			t.Fatalf("StopRepo: %v", err)
		}

		requireExited(t, owner)
		requireStopped(t, e, path, 1)
	})

	t.Run("an unrelated process is refused", func(t *testing.T) {
		e := newArmEnv(t)
		p := startUnrelatedFixture(t)
		useRealPS(t)
		seedStatePIDStart(t, e, p, procOf(p.pid).Start)
		before := stateTreeSnapshot(t, e.dir)

		err := StopRepo("o/r", "42", e.dir)

		requireUnverifiedStop(t, e, err, p, before)
	})
}

// requireLockFailure pins an unreadable or unremovable lock: ErrStopFailed with
// the OS cause kept and the exact text.
func requireLockFailure(t *testing.T, err, cause error, want string) {
	t.Helper()
	if !errors.Is(err, ErrStopFailed) {
		t.Errorf("err = %v, want errors.Is ErrStopFailed", err)
	}
	if !errors.Is(err, cause) {
		t.Errorf("err = %v, want the OS cause %v kept", err, cause)
	}
	if err == nil || err.Error() != want {
		t.Errorf("err = %v\nwant %s", err, want)
	}
}

// lockStopFailureText is the failure once a stop has passed its checks, so it
// does not claim that nothing was stopped.
func lockStopFailureText(cause error) string {
	return fmt.Sprintf("the lock for PR #42 could not be read or removed (%v); ", cause) +
		"make sure no `cenci babysit 42` process for o/r is running, fix the owner and mode of the PR's .lock file or remove it, then run `cenci babysit stop 42` again"
}

func TestStop_ALockPathThatIsADirectoryKeepsTheCauseAndTheRecord(t *testing.T) {
	e := newArmEnv(t)
	path := seedStopState(t, e)
	seedRecordFor(t, e, supConfirmed, procID{PID: deadPID(t), Start: "1"})
	if err := os.Mkdir(path+".lock", 0o700); err != nil {
		t.Fatal(err)
	}
	before := stateTreeSnapshot(t, e.dir)

	err := StopRepo("o/r", "42", e.dir)

	if !errors.Is(err, ErrStopFailed) || !errors.Is(err, syscall.EISDIR) {
		t.Fatalf("StopRepo = %v, want errors.Is ErrStopFailed and syscall.EISDIR", err)
	}
	if !strings.Contains(err.Error(), "then run `cenci babysit stop 42` again") {
		t.Errorf("err text = %q, want the next step", err.Error())
	}
	requireUnchanged(t, e, before)
}

// A stale lock that cannot be removed. It calls clearStoppedLock directly:
// through StopRepo a read-only directory would also fail the state write.
func TestClearStaleLock_AStoppedLockThatCannotBeRemovedNamesTheNextStep(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("a read-only directory does not stop root from removing the lock")
	}
	dir := t.TempDir()
	lockPath := statePath(dir, "o/r", "42") + ".lock"
	writeLock(t, lockPath, deadPID(t))
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	removeErr := os.Remove(lockPath)
	if removeErr == nil {
		t.Fatal("the fixture lock could be removed")
	}

	err := clearStoppedLock(lockPath, "o/r", "42")

	requireLockFailure(t, err, fs.ErrPermission, lockStopFailureText(removeErr))
}

// The lock turns unreadable after the lock rule has passed, with an owner to
// terminate and without one.
func TestStop_ALockThatFailsAfterTheChecksNamesTheNextStep(t *testing.T) {
	for _, state := range []string{supConfirmed, supRequested} {
		t.Run(state, func(t *testing.T) {
			e := newArmEnv(t)
			path := seedStopState(t, e)
			var owner *fixtureProc
			if state == supConfirmed {
				owner = startOwnedFixture(t, false)
				seedRecordFor(t, e, state, procOf(owner.pid))
				writeLock(t, path+".lock", owner.pid)
			} else {
				seedRecordFor(t, e, state, selfProc())
			}
			// The mark reads the clock after the lock rule has passed.
			original := supervisionNow
			fired := false
			supervisionNow = func() time.Time {
				fired = true
				_ = os.Remove(path + ".lock")
				if err := os.Mkdir(path+".lock", 0o700); err != nil {
					t.Errorf("swap the lock for a directory: %v", err)
				}
				return original()
			}
			t.Cleanup(func() { supervisionNow = original })

			err := StopRepo("o/r", "42", e.dir)

			if !fired {
				t.Fatal("the mark hook never ran")
			}
			if owner != nil {
				requireExited(t, owner)
			}
			_, readErr := os.ReadFile(path + ".lock")
			requireLockFailure(t, err, syscall.EISDIR, lockStopFailureText(readErr))
		})
	}
}

func TestRun_ANewForwardedArmAfterAStopIsAdopted(t *testing.T) {
	parent := forwardedParent()
	origin := originOf(forwardedLaunchID, procID{})
	e := newAdoptionEnv(t, parent, parent, origin)
	if err := e.sup().stop("o/r", "42", 1, nil); err != nil {
		t.Fatal(err)
	}
	verdict, rec, err := e.sup().request("o/r", "42", origin, parent)
	if err != nil || verdict != verdictFresh || rec.Generation != 2 {
		t.Fatalf("request after the stop = %d, %+v, %v; want a fresh generation 2", verdict, rec, err)
	}
	if err := e.sup().spawned("o/r", "42", 2, selfProc()); err != nil {
		t.Fatal(err)
	}

	if res, err := e.arm(); err != nil || res.Outcome != OutcomeConfirmed || res.Generation != 2 {
		t.Fatalf("Arm = %+v, %v; want confirmed at generation 2", res, err)
	}
	e.requireRecord(supConfirmed, 2)
}

// Close guard (#1739, no code change): a pending or requested arm carries the
// parent's `arming` state file, which BlocksClose already treats as live within the
// grace. A wait that cannot read the record leaves it requested.
func TestUnsettledArmsStillBlockTheCloseGuard(t *testing.T) {
	for _, tc := range []struct {
		name  string
		wait  waitResult
		state string
	}{{"pending", waitTimeout, supPending}, {"requested", waitUnknown, supRequested}} {
		t.Run(tc.name, func(t *testing.T) {
			e := newArmEnv(t)
			e.await(tc.wait)
			if res, _ := e.arm(); res.Outcome == OutcomeConfirmed {
				t.Fatalf("Arm outcome = %q, want an unsettled arm", res.Outcome)
			}
			e.requireRecord(tc.state, 1)
			if blocked, reason := BlocksClose("782", "", e.dir); !blocked {
				t.Errorf("BlocksClose = (%v, %q), want a %s arm to block the close", blocked, reason, tc.state)
			}
		})
	}
}

// P3: the arm reports the PR as watched only when the owner the child recorded is
// live with a matching start time; a confirmed record naming a reused pid is not.
func TestArmReportsWatchedOnlyForALiveOwnerWithAMatchingStartTime(t *testing.T) {
	if s := selfProc().Start; s == "" || s == "1" {
		t.Skip("this process cannot be told apart by its start time")
	}
	for _, tc := range []struct{ name, start, want string }{
		{"matching start time", selfProc().Start, OutcomeConfirmed},
		{"mismatched start time", "1", OutcomeUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newArmEnv(t)
			e.realWait()
			startSupervisor = func(*exec.Cmd) error {
				e.started.Add(1)
				return e.sup().confirm("o/r", "42", 1, procID{PID: os.Getpid(), Start: tc.start})
			}
			if res, _ := e.arm(); res.Outcome != tc.want {
				t.Errorf("outcome = %q (%q), want %q", res.Outcome, res.Reason, tc.want)
			}
		})
	}
}

// P4: a confirmed record whose pid now has another start time is not a live owner,
// so the next arm starts a fresh supervisor instead of reporting a duplicate.
func TestArmStartsFreshWhenTheConfirmedOwnerStartTimeNoLongerMatches(t *testing.T) {
	if s := selfProc().Start; s == "" || s == "1" {
		t.Skip("this process cannot be told apart by its start time")
	}
	e := newArmEnv(t)
	e.seed(false)
	if err := e.sup().confirm("o/r", "42", 1, procID{PID: os.Getpid(), Start: "1"}); err != nil {
		t.Fatal(err)
	}
	res, err := e.arm()
	if err != nil || res.Outcome != OutcomeConfirmed || res.Generation != 2 || e.started.Load() != 1 {
		t.Errorf("Arm = %+v, %v (started %d); want a fresh confirmed generation 2", res, err, e.started.Load())
	}
}

// P38: a pipeline state file that claims a supervisor, a claimed PR URL and a
// lock-free state grant no control: the arm starts fresh, and the record it leaves
// is not a live owner.
func TestPipelineFileAndClaimedURLGrantNoSupervisionControl(t *testing.T) {
	e := newArmEnv(t)
	e.await(waitTimeout)
	repo := t.TempDir()
	pipelineDir := filepath.Join(repo, ".cenci", "pipeline")
	if err := os.MkdirAll(pipelineDir, 0o700); err != nil {
		t.Fatal(err)
	}
	claim := fmt.Sprintf(`{"pr":"https://example/pr/42","supervisor":"confirmed","pid":%d}`, os.Getpid())
	if err := os.WriteFile(filepath.Join(pipelineDir, "782.json"), []byte(claim), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repo)

	res, _ := e.arm()
	if res.Outcome == OutcomeDuplicate || res.Generation != 1 || e.started.Load() != 1 {
		t.Errorf("Arm = %+v (started %d), want a fresh generation 1 arm, not a duplicate", res, e.started.Load())
	}
	if rec := e.requireRecord(supPending, 1); liveOwner(rec) {
		t.Errorf("record %+v is a live owner", rec)
	}
}

// #1739: a detached supervisor started with the handoff env confirms its record
// before any gh call and skips the repo lookup; one started without it runs as
// before, looks the repo up and writes no record.
func TestSupervisorConfirmsBeforeAnyGhCallOnlyWithTheHandoffEnv(t *testing.T) {
	for _, handoff := range []bool{true, false} {
		t.Run(fmt.Sprintf("handoff=%v", handoff), func(t *testing.T) {
			e := newArmEnv(t)
			e.mkdir()
			t.Setenv("CENCI_BABYSIT_SUPERVISOR", "1")
			if handoff {
				e.seed(false)
				t.Setenv(envGeneration, "1")
				t.Setenv(envRepo, "o/r")
			}
			var calls, statesAtCall []string
			execGh = func(args ...string) (string, string, error) {
				rec, _, _ := e.sup().read("o/r", "42")
				calls, statesAtCall = append(calls, args[0]), append(statesAtCall, rec.State)
				if args[0] == "repo" {
					return "o/r\n", "", nil
				}
				return `{"number":42,"title":"Change","state":"CLOSED"}`, "", nil
			}
			if err := Run(e.opts()); err != nil {
				t.Fatalf("Run: %v", err)
			}
			if handoff {
				if len(calls) == 0 || slices.Contains(calls, "repo") || slices.Contains(statesAtCall, supRequested) {
					t.Errorf("gh calls %v saw record states %v, want no repo lookup and the record already confirmed at each", calls, statesAtCall)
				}
				e.requireRecord(supStopped, 1)
				return
			}
			if !slices.Contains(calls, "repo") {
				t.Errorf("gh calls %v, want the repo lookup", calls)
			}
			if _, err := os.Stat(filepath.Join(e.dir, supervisionDirName)); !os.IsNotExist(err) {
				t.Errorf("a supervisor without the handoff env created a supervision store (stat err %v)", err)
			}
		})
	}
}

// -- #1786: the daemon-written record, parent-bound adoption -------------------

const forwardedLaunchID = "0123456789abcdef0123456789abcdef"

// forwardedParent is the process an arming child started by the daemon sees as its
// parent. The test process's own parent is live and is not this process.
func forwardedParent() procID { return procOf(os.Getppid()) }

// adoptionEnv is newArmEnv with the parent seam pinned to parent, gh calls
// recorded, and a requested record seeded the way the daemon writes it.
type adoptionEnv struct {
	*armEnv
	ghCalls []string
	seeded  supervisionRecord
}

// newAdoptionEnv seeds the record the way the daemon leaves it once it recorded the
// child it started (#1888): this process is that child, so the arm under test is the
// one the record names.
func newAdoptionEnv(t *testing.T, requester, parent procID, origin string) *adoptionEnv {
	t.Helper()
	return newAdoptionEnvChild(t, requester, parent, origin, selfProc())
}

// newAdoptionEnvChild is newAdoptionEnv with the record's child set to child; the
// zero child leaves the record as the daemon writes it before it records the child.
func newAdoptionEnvChild(t *testing.T, requester, parent procID, origin string, child procID) *adoptionEnv {
	t.Helper()
	e := &adoptionEnv{armEnv: newArmEnv(t)}
	e.mkdir()
	_, seeded, err := e.sup().request("o/r", "42", origin, requester)
	if err != nil {
		t.Fatalf("seed the daemon's record: %v", err)
	}
	if child != (procID{}) {
		if err := e.sup().spawned("o/r", "42", seeded.Generation, child); err != nil {
			t.Fatalf("seed the daemon's record of its child: %v", err)
		}
	}
	e.seeded = seeded
	inner := execGh
	execGh = func(args ...string) (string, string, error) {
		e.ghCalls = append(e.ghCalls, strings.Join(args[:min(2, len(args))], " "))
		return inner(args...)
	}
	originalParent := supervisionParent
	supervisionParent = func() procID { return parent }
	t.Cleanup(func() { supervisionParent = originalParent })
	return e
}

// handDaemonEnv sets the environment entries the daemon adds to the arming child
// it starts for o/r at generation 1 (#2111), exactly as ChildEnv words them.
func handDaemonEnv(t *testing.T) {
	t.Helper()
	for _, kv := range (ForwardedArm{Repo: "o/r", PR: "42", Generation: 1}).ChildEnv() {
		key, value, _ := strings.Cut(kv, "=")
		t.Setenv(key, value)
	}
}

// requireDaemonEnvUnset fails the test when an arm left either of the daemon's
// arming-child variables set.
func requireDaemonEnvUnset(t *testing.T) {
	t.Helper()
	for _, key := range []string{"CENCI_BABYSIT_ARM_REPO", "CENCI_BABYSIT_ARM_GENERATION"} {
		if v, set := os.LookupEnv(key); set {
			t.Errorf("%s = %q after the arm, want it unset", key, v)
		}
	}
}

// Q&A 1: the arming child started by the daemon takes over the daemon's requested
// record (same generation, same origin) when the daemon is its live parent. It
// takes the repository from the daemon (#2111), reads the PR with gh and goes
// through requestAdopting().
func TestRun_DaemonChildAdoptsItsParentsRequestedRecord(t *testing.T) {
	parent := forwardedParent()
	origin := originOf(forwardedLaunchID, procID{})
	e := newAdoptionEnv(t, parent, parent, origin)
	handDaemonEnv(t)

	res, err := e.arm()

	if err != nil || res.Outcome != OutcomeConfirmed || res.Generation != e.seeded.Generation {
		t.Fatalf("Arm = %+v, %v; want confirmed at the daemon's generation %d", res, err, e.seeded.Generation)
	}
	rec := e.requireRecord(supConfirmed, e.seeded.Generation)
	if rec.Origin != origin {
		t.Errorf("origin = %q, want the daemon's %q kept", rec.Origin, origin)
	}
	if rec.Requester != selfProc() {
		t.Errorf("requester = %+v, want the adopting child %+v", rec.Requester, selfProc())
	}
	if !slices.Equal(e.ghCalls, []string{"pr view"}) {
		t.Errorf("gh calls = %v, want the PR view only: the daemon gave the repository", e.ghCalls)
	}
	if e.started.Load() != 1 {
		t.Errorf("supervisors started = %d, want 1", e.started.Load())
	}
}

// #2111: the arming child of a forwarded arm uses the repository the daemon
// verified and never asks gh for one, so a sandbox that redirects `gh repo view`
// (an upstream remote, a gh default) cannot arm another repository.
func TestRun_DaemonChildArmsTheDaemonsRepositoryNotGhs(t *testing.T) {
	parent := forwardedParent()
	e := newAdoptionEnv(t, parent, parent, originOf(forwardedLaunchID, procID{}))
	handDaemonEnv(t)
	recorded := execGh
	execGh = func(args ...string) (string, string, error) {
		out, stderr, err := recorded(args...)
		if args[0] == "repo" {
			return "o/other\n", "", nil
		}
		return out, stderr, err
	}
	var childEnv []string
	start := startSupervisor
	startSupervisor = func(cmd *exec.Cmd) error {
		childEnv = cmd.Env
		return start(cmd)
	}

	res, err := e.arm()

	if err != nil || res.Outcome != OutcomeConfirmed || res.Repo != "o/r" || res.Generation != e.seeded.Generation {
		t.Fatalf("Arm = %+v, %v; want o/r confirmed at the daemon's generation %d", res, err, e.seeded.Generation)
	}
	e.requireRecord(supConfirmed, e.seeded.Generation)
	if !slices.Equal(e.ghCalls, []string{"pr view"}) {
		t.Errorf("gh calls = %v, want no repo view", e.ghCalls)
	}
	if _, exists, err := e.sup().read("o/other", "42"); err != nil || exists {
		t.Errorf("a record for gh's repository exists (exists %v, err %v), want none", exists, err)
	}
	if _, err := os.Stat(statePath(e.dir, "o/other", "42")); !os.IsNotExist(err) {
		t.Errorf("a state file for gh's repository exists (stat err %v), want none", err)
	}
	requireDaemonEnvUnset(t)
	for _, key := range []string{"CENCI_BABYSIT_ARM_REPO", "CENCI_BABYSIT_ARM_GENERATION"} {
		if slices.ContainsFunc(childEnv, func(kv string) bool { return strings.HasPrefix(kv, key+"=") }) {
			t.Errorf("the supervisor's environment carries %s", key)
		}
	}
	if childEnv == nil {
		t.Error("no supervisor command was captured")
	}
}

// #2111: a marked child without a usable repository (an older daemon sends none)
// is refused before any gh call and writes nothing; it never falls back to gh.
func TestRun_AMarkedArmWithoutAValidRepositoryIsRefused(t *testing.T) {
	value := func(s string) *string { return &s }
	for _, tc := range []struct {
		name string
		repo *string // nil is unset
	}{
		{"no repository", nil},
		{"an empty repository", value("")},
		{"no owner", value("widgets")},
		{"an empty owner", value("/widgets")},
		{"an empty name", value("acme/")},
		{"too many parts", value("a/b/c")},
		{"a space", value("acme/wid gets")},
		{"a trailing newline", value("acme/widgets\n")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent := forwardedParent()
			e := newAdoptionEnv(t, parent, parent, originOf(forwardedLaunchID, procID{}))
			t.Setenv("CENCI_BABYSIT_ARM_GENERATION", "1")
			t.Setenv("CENCI_BABYSIT_ARM_REPO", "")
			if tc.repo == nil {
				if err := os.Unsetenv("CENCI_BABYSIT_ARM_REPO"); err != nil {
					t.Fatal(err)
				}
			} else {
				t.Setenv("CENCI_BABYSIT_ARM_REPO", *tc.repo)
			}
			before := readFileBytes(t, e.recordPath())
			tree := stateTreeSnapshot(t, e.dir)

			res, err := e.arm()

			if err == nil || res.Outcome != OutcomeRefused || !strings.Contains(res.Reason, "cenci daemon restart") || strings.Contains(res.Reason, e.dir) {
				t.Fatalf("Arm = %+v, %v; want a path-free refusal that says to restart the daemon", res, err)
			}
			if len(e.ghCalls) != 0 || e.started.Load() != 0 {
				t.Errorf("gh calls %v, supervisors started %d; want none", e.ghCalls, e.started.Load())
			}
			if after := readFileBytes(t, e.recordPath()); !bytes.Equal(after, before) {
				t.Errorf("record = %s, want it byte for byte %s", after, before)
			}
			requireUnchanged(t, e.armEnv, tree)
			requireDaemonEnvUnset(t)
		})
	}
}

// #2111: without the daemon's marker the repository variable means nothing: a host
// arm arms what `gh repo view` reports, and both variables are unset either way.
func TestRun_HostArmIgnoresTheDaemonsRepositoryWithoutItsMarker(t *testing.T) {
	e := newArmEnv(t)
	t.Setenv("CENCI_BABYSIT_ARM_REPO", "evil/repo")

	res, err := e.arm()

	if err != nil || res.Outcome != OutcomeConfirmed || res.Repo != "o/r" {
		t.Fatalf("Arm = %+v, %v; want a confirmed arm of o/r", res, err)
	}
	if _, exists, err := e.sup().read("evil/repo", "42"); err != nil || exists {
		t.Errorf("a record for the environment's repo exists (exists %v, err %v), want none", exists, err)
	}
	if v, set := os.LookupEnv("CENCI_BABYSIT_ARM_REPO"); set {
		t.Errorf("CENCI_BABYSIT_ARM_REPO = %q after the arm, want it unset", v)
	}
}

// #2111: inside a sandbox the two variables are unset and otherwise ignored: the
// request is forwarded with the repository gh reports there.
func TestRun_SandboxArmUnsetsAndIgnoresTheDaemonsVariables(t *testing.T) {
	newArmEnv(t)
	t.Setenv("CENCI_SANDBOX", "1")
	t.Setenv("CENCI_BABYSIT_ARM_GENERATION", "zero")
	t.Setenv("CENCI_BABYSIT_ARM_REPO", "evil/repo")
	original := sendArmRequest
	var sent ipc.ArmRequest
	sendArmRequest = func(_ string, req ipc.ArmRequest) (ipc.ArmResponse, error) {
		sent = req
		return ipc.ArmResponse{OK: true, Outcome: OutcomeConfirmed, Generation: 1}, nil
	}
	t.Cleanup(func() { sendArmRequest = original })

	res, err := run(Options{PR: "42", Agent: "claude", Interval: time.Minute})

	if err != nil || res.Outcome != OutcomeConfirmed || sent.Repo != "o/r" {
		t.Fatalf("run = %+v, %v; sent repo %q, want the sandbox's o/r forwarded", res, err, sent.Repo)
	}
	requireDaemonEnvUnset(t)
}

// P33: what adopting the daemon's record costs the arming child, measured at the
// seams (docs/babysit.md cites it). Its one gh call is the PR view (the daemon
// gives the repository, #2111), with no extra process start, and the probes are
// the adoption's own: the parent's identity, this process and the confirmed
// owner's liveness reads.
func TestRun_DaemonChildAdoptionCosts(t *testing.T) {
	parent := forwardedParent()
	e := newAdoptionEnv(t, parent, parent, originOf(forwardedLaunchID, procID{}))
	handDaemonEnv(t)
	var probes int
	restore := SetSupervisionProbeForTest(func(pid int) (string, bool) {
		probes++
		return capacity.ProbeProcess(pid)
	})
	t.Cleanup(restore)

	if res, err := e.arm(); err != nil || res.Outcome != OutcomeConfirmed {
		t.Fatalf("Arm = %+v, %v", res, err)
	}

	// Four probes: this process's identity for the request, the parent's identity for
	// the adoption, the confirming fake's own identity (it plays the supervisor) and
	// the one owner-liveness read that sees the confirmation. Binding the adoption to
	// the recorded child (#1888) adds none: adoptable compares the record's child with
	// the identity this process already read for the request, and a record that names
	// the child never enters the bounded re-read.
	const wantProbes = 4
	if !slices.Equal(e.ghCalls, []string{"pr view"}) || e.started.Load() != 1 || probes != wantProbes {
		t.Errorf("gh calls %v, starts %d, probes %d; want the PR view only, 1 start and %d probes", e.ghCalls, e.started.Load(), probes, wantProbes)
	}
}

// Q&A 1, #1888: every other record is classified as before. A record is adopted only
// when it is requested, requested by this process's live parent, from a launch
// origin, names this process as its child and is inside the arming grace; a zero
// parent never adopts. Every in-flight answer is immediate: a record that cannot be
// the daemon's, or that already names another process, is never waited on. The rows
// whose record names no child prove it is the parent and origin rules, not the
// child, that keep the arm from the bounded re-read.
func TestRun_RecordRequestedByANonParentIsInFlight(t *testing.T) {
	parent := forwardedParent()
	launchOrigin := originOf(forwardedLaunchID, procID{})
	// Another process: the next pid, with this process's own start time, so only the
	// pid tells it from this process.
	otherChild := procID{PID: os.Getpid() + 1, Start: selfProc().Start}
	for _, tc := range []struct {
		name       string
		origin     string
		seedParent procID // the parent seam
		noChild    bool   // the record names no child, as before the daemon records it
		setup      func(t *testing.T, e *adoptionEnv)
		wantOut    string
		wantGen    int64
		// wantChild, when set, is the child the row seeded: an in-flight arm must leave
		// the record naming it. The zero value is a row that seeds no such child.
		wantChild procID
	}{
		{name: "requested by someone else", origin: launchOrigin, seedParent: procID{PID: parent.PID, Start: parent.Start + "9"}, noChild: true, wantOut: OutcomePending, wantGen: 1},
		{name: "a zero parent", origin: launchOrigin, seedParent: procID{}, noChild: true, wantOut: OutcomePending, wantGen: 1},
		{name: "a host arm's process origin", origin: originOf("", parent), seedParent: parent, noChild: true, wantOut: OutcomePending, wantGen: 1},
		{name: "child names another process", origin: launchOrigin, seedParent: parent, wantOut: OutcomePending, wantGen: 1, wantChild: otherChild,
			setup: func(t *testing.T, e *adoptionEnv) {
				if err := e.sup().spawned("o/r", "42", 1, otherChild); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "child names this process", origin: launchOrigin, seedParent: parent, wantOut: OutcomeConfirmed, wantGen: 1,
			setup: func(t *testing.T, e *adoptionEnv) {
				if err := e.sup().spawned("o/r", "42", 1, selfProc()); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "a pending record", origin: launchOrigin, seedParent: parent, wantOut: OutcomePending, wantGen: 1,
			setup: func(t *testing.T, e *adoptionEnv) {
				if err := e.sup().spawned("o/r", "42", 1, selfProc()); err != nil {
					t.Fatal(err)
				}
				if err := e.sup().markPending("o/r", "42", 1); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "outside the arming grace", origin: launchOrigin, seedParent: parent, wantOut: OutcomeConfirmed, wantGen: 2,
			setup: func(t *testing.T, _ *adoptionEnv) {
				original := supervisionNow
				later := original().Add(armingLivenessGrace + time.Second)
				supervisionNow = func() time.Time { return later }
				t.Cleanup(func() { supervisionNow = original })
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			child := selfProc()
			if tc.noChild {
				child = procID{}
			}
			e := newAdoptionEnvChild(t, parent, tc.seedParent, tc.origin, child)
			if tc.setup != nil {
				tc.setup(t, e)
			}

			began := time.Now()
			res, err := e.arm()
			elapsed := time.Since(began)

			if res.Outcome != tc.wantOut || res.Generation != tc.wantGen {
				t.Fatalf("Arm = %+v, %v; want %s at generation %d", res, err, tc.wantOut, tc.wantGen)
			}
			if tc.wantOut == OutcomePending {
				if res.Reason != reasonArmInFlight || e.started.Load() != 0 {
					t.Errorf("reason %q, supervisors started %d; want an in-flight pending and no start", res.Reason, e.started.Load())
				}
				rec, exists, readErr := e.sup().read("o/r", "42")
				if readErr != nil || !exists || rec.Generation != 1 || rec.Requester != parent {
					t.Errorf("record = %+v (exists %v, err %v), want generation 1 with its original requester untouched", rec, exists, readErr)
				}
				if tc.wantChild != (procID{}) && (rec.Child.PID != tc.wantChild.PID || rec.Child.Start != tc.wantChild.Start) {
					t.Errorf("record child = %+v, want the seeded child %+v left unchanged", rec.Child, tc.wantChild)
				}
				// The answer is immediate: nothing here is the daemon's child still to
				// be recorded, so the bounded re-read never starts.
				if elapsed >= adoptionChildWait {
					t.Errorf("the in-flight answer took %v, want it without the %v re-read", elapsed, adoptionChildWait)
				}
			}
			if tc.wantOut == OutcomeConfirmed && tc.wantGen == 1 {
				if rec := e.requireRecord(supConfirmed, 1); rec.Requester != selfProc() {
					t.Errorf("requester = %+v, want the adopting child %+v", rec.Requester, selfProc())
				}
			}
		})
	}
}

// noStartProbe is the supervision probe of a host that cannot read a process start
// time (capacity.ProbeProcess off Linux): aliveness only, the start always empty.
func noStartProbe(t *testing.T) {
	t.Helper()
	fixedStartProbe(t, "")
}

// fixedStartProbe is the supervision probe of a host that reads start for every
// process (aliveness as the real probe judges it); an empty start is a host that
// reads none.
func fixedStartProbe(t *testing.T, start string) {
	t.Helper()
	t.Cleanup(SetSupervisionProbeForTest(func(pid int) (string, bool) {
		_, alive := capacity.ProbeProcess(pid)
		return start, alive
	}))
}

// F1 (#1786): off Linux a start time can never be read, so the daemon's record and
// its arming child's parent both carry an empty start. The pid alone then identifies
// the parent, as capacity.ProcessGone judges it, and the child adopts the record.
func TestRun_DaemonChildAdoptsWhenNoStartTimeIsReadable(t *testing.T) {
	noStartProbe(t)
	parent := procID{PID: os.Getppid()}
	origin := originOf(forwardedLaunchID, procID{})
	e := newAdoptionEnv(t, parent, parent, origin)

	res, err := e.arm()

	if err != nil || res.Outcome != OutcomeConfirmed || res.Generation != e.seeded.Generation {
		t.Fatalf("Arm = %+v, %v; want confirmed at the daemon's generation %d", res, err, e.seeded.Generation)
	}
	rec := e.requireRecord(supConfirmed, e.seeded.Generation)
	if rec.Origin != origin || rec.Requester != selfProc() {
		t.Errorf("origin %q requester %+v, want the daemon's origin kept and the adopting child %+v", rec.Origin, rec.Requester, selfProc())
	}
}

// F1 (#1786): an empty start on one side only is still no adoption. A record the
// daemon wrote with a start time never matches a child whose probe read none, and a
// pid-only record never matches a parent that now reads a start time, so the arm is
// the in-flight pending as for any other requester.
func TestRun_OneSidedStartTimeIsNotAdopted(t *testing.T) {
	ppid := os.Getppid()
	launchOrigin := originOf(forwardedLaunchID, procID{})
	for _, tc := range []struct {
		name      string
		requester procID
		parent    procID
		// child is the record's child; the zero value is this process as the probe
		// reads it. selfStart, when set, is the start time the probe reads for every
		// process (this one included); empty is a host that reads none.
		child     procID
		selfStart string
	}{
		{name: "record has a start, parent has none", requester: procID{PID: ppid, Start: "123"}, parent: procID{PID: ppid}},
		{name: "record has none, parent has a start", requester: procID{PID: ppid}, parent: procID{PID: ppid, Start: "123"}},
		{name: "starts differ", requester: procID{PID: ppid, Start: "123"}, parent: procID{PID: ppid, Start: "124"}},
		// #1888: the same two one-sided rules hold for the recorded child.
		{name: "child has a start, this process reads none", requester: procID{PID: ppid}, parent: procID{PID: ppid},
			child: procID{PID: os.Getpid(), Start: "123"}},
		{name: "child has none, this process reads a start", requester: procID{PID: ppid}, parent: procID{PID: ppid},
			child: procID{PID: os.Getpid()}, selfStart: "777"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.selfStart != "" {
				fixedStartProbe(t, tc.selfStart)
			} else {
				noStartProbe(t)
			}
			child := tc.child
			if child == (procID{}) {
				child = selfProc()
			}
			e := newAdoptionEnvChild(t, tc.requester, tc.parent, launchOrigin, child)

			res, err := e.arm()

			if res.Outcome != OutcomePending || res.Reason != reasonArmInFlight || e.started.Load() != 0 {
				t.Fatalf("Arm = %+v, %v, starts %d; want the in-flight pending and no start", res, err, e.started.Load())
			}
			rec, exists, readErr := e.sup().read("o/r", "42")
			if readErr != nil || !exists || rec.Generation != 1 || rec.Requester != tc.requester {
				t.Errorf("record = %+v (exists %v, err %v), want generation 1 with its original requester untouched", rec, exists, readErr)
			}
		})
	}
}

// #1888: the record is taken over only by the process it names as its child. The
// table drives requestAdopting directly: a record whose child is this process
// (pid and start time) is adopted, keeping its generation and origin; every other
// child (none, another pid, the same pid with another start time, a start time on one
// side only) leaves the record exactly as it was, and the parent, origin and grace
// rules keep their own verdicts.
func TestRequestAdopting_AdoptsOnlyTheRecordedChild(t *testing.T) {
	daemon := forwardedParent()
	launchOrigin := originOf(forwardedLaunchID, procID{})
	self := procID{PID: os.Getpid(), Start: "4242"}
	selfNoStart := procID{PID: self.PID}
	for _, tc := range []struct {
		name        string
		origin      string
		child       procID // the record's child; the zero value names none
		self        procID // the adopting process
		parent      procID // the adopting process's parent
		later       time.Duration
		wantVerdict armVerdict
		wantGen     int64
	}{
		{name: "child is this process", origin: launchOrigin, child: self, self: self, parent: daemon, wantVerdict: verdictFresh, wantGen: 1},
		{name: "child is this process, no start time on either side", origin: launchOrigin, child: selfNoStart, self: selfNoStart, parent: daemon, wantVerdict: verdictFresh, wantGen: 1},
		{name: "no child recorded", origin: launchOrigin, self: self, parent: daemon, wantVerdict: verdictInFlight, wantGen: 1},
		{name: "child is another pid", origin: launchOrigin, child: procID{PID: self.PID + 1, Start: self.Start}, self: self, parent: daemon, wantVerdict: verdictInFlight, wantGen: 1},
		{name: "child is the same pid with another start", origin: launchOrigin, child: procID{PID: self.PID, Start: "4243"}, self: self, parent: daemon, wantVerdict: verdictInFlight, wantGen: 1},
		{name: "child has a start, this process none", origin: launchOrigin, child: self, self: selfNoStart, parent: daemon, wantVerdict: verdictInFlight, wantGen: 1},
		{name: "child has none, this process has a start", origin: launchOrigin, child: selfNoStart, self: self, parent: daemon, wantVerdict: verdictInFlight, wantGen: 1},
		{name: "a process origin, as a host arm writes", origin: originOf("", daemon), child: self, self: self, parent: daemon, wantVerdict: verdictInFlight, wantGen: 1},
		{name: "requested by someone other than the parent", origin: launchOrigin, child: self, self: self, parent: procID{PID: daemon.PID, Start: daemon.Start + "9"}, wantVerdict: verdictInFlight, wantGen: 1},
		{name: "a zero parent", origin: launchOrigin, child: self, self: self, parent: procID{}, wantVerdict: verdictInFlight, wantGen: 1},
		{name: "outside the arming grace", origin: launchOrigin, child: self, self: self, parent: daemon, later: armingLivenessGrace + time.Second, wantVerdict: verdictFresh, wantGen: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newArmEnv(t)
			e.mkdir()
			if _, _, err := e.sup().request("o/r", "42", tc.origin, daemon); err != nil {
				t.Fatalf("seed the daemon's record: %v", err)
			}
			if tc.child != (procID{}) {
				if err := e.sup().spawned("o/r", "42", 1, tc.child); err != nil {
					t.Fatalf("seed the recorded child: %v", err)
				}
			}
			before, err := os.ReadFile(e.recordPath())
			if err != nil {
				t.Fatal(err)
			}
			if tc.later > 0 {
				pinSupervisionNow(t, supervisionNow().Add(tc.later))
			}
			childOrigin := originOf("", tc.self)

			verdict, rec, err := e.sup().requestAdopting("o/r", "42", childOrigin, tc.self, tc.parent)

			if err != nil || verdict != tc.wantVerdict || rec.Generation != tc.wantGen {
				t.Fatalf("requestAdopting = verdict %d, generation %d, %v; want verdict %d at generation %d", verdict, rec.Generation, err, tc.wantVerdict, tc.wantGen)
			}
			after, readErr := os.ReadFile(e.recordPath())
			if readErr != nil {
				t.Fatal(readErr)
			}
			switch {
			case tc.wantVerdict == verdictInFlight:
				if !bytes.Equal(before, after) {
					t.Errorf("the record was rewritten: before %s, after %s; want it untouched", before, after)
				}
				if rec.Requester != daemon {
					t.Errorf("requester = %+v, want the daemon %+v kept", rec.Requester, daemon)
				}
			case tc.wantGen == 1:
				if rec.State != supRequested || rec.Requester != tc.self || rec.Origin != tc.origin || rec.Child != tc.child {
					t.Errorf("adopted record = %+v, want requested by %+v with the daemon's origin and its recorded child kept", rec, tc.self)
				}
			default:
				if rec.Requester != tc.self || rec.Origin != childOrigin || rec.Child != (procID{}) {
					t.Errorf("new record = %+v, want a fresh one for %+v with no child and its own origin", rec, tc.self)
				}
			}
		})
	}
}

// #1888 (two sandboxes, one daemon): a second arming child of the daemon that
// resolves the same (repo, PR) but is not the recorded child never takes the record.
// It answers in flight at once, and the first arm's record keeps the daemon as its
// requester and its recorded child, byte for byte.
func TestRun_SecondDaemonChildIsNotTheRecordedChild(t *testing.T) {
	sleepPath, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("needs a `sleep` binary to stand in for the first sandbox's arming child")
	}
	first := exec.Command(sleepPath, "60")
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = first.Process.Kill()
		_ = first.Wait()
	})
	firstChild := procOf(first.Process.Pid)
	parent := forwardedParent()
	e := newAdoptionEnvChild(t, parent, parent, originOf(forwardedLaunchID, procID{}), firstChild)
	before, err := os.ReadFile(e.recordPath())
	if err != nil {
		t.Fatal(err)
	}

	began := time.Now()
	res, armErr := e.arm()
	elapsed := time.Since(began)

	if res.Outcome != OutcomePending || res.Reason != reasonArmInFlight || res.Generation != 1 || e.started.Load() != 0 {
		t.Fatalf("Arm = %+v, %v, starts %d; want the in-flight pending at generation 1 and no start", res, armErr, e.started.Load())
	}
	if elapsed >= adoptionChildWait {
		t.Errorf("the in-flight answer took %v, want it without the %v re-read: the record already names a child", elapsed, adoptionChildWait)
	}
	rec, exists, readErr := e.sup().read("o/r", "42")
	if readErr != nil || !exists || rec.Requester != parent || rec.Child != firstChild {
		t.Errorf("record = %+v (exists %v, err %v), want the daemon as requester and %+v as child", rec, exists, readErr, firstChild)
	}
	if after, _ := os.ReadFile(e.recordPath()); !bytes.Equal(before, after) {
		t.Errorf("the second child rewrote the first arm's record: before %s, after %s", before, after)
	}
}

// #1888: the arming child can read the record before the daemon's child write
// lands. It re-reads at supervisionPoll and adopts as soon as the record names it. The
// write is made by a goroutine the child's first read releases, after that read has
// left the store lock: a probe runs under the lock, so writing from it would block.
func TestRun_DaemonChildWaitsForItsChildRecordThenAdopts(t *testing.T) {
	parent := forwardedParent()
	e := newAdoptionEnvChild(t, parent, parent, originOf(forwardedLaunchID, procID{}), procID{})
	self := selfProc()

	released := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(released) }) }
	t.Cleanup(SetSupervisionProbeForTest(func(pid int) (string, bool) {
		if pid == parent.PID { // the first read judging the record's requester
			release()
		}
		return capacity.ProbeProcess(pid)
	}))
	var wg sync.WaitGroup
	var recordErr error
	var requesterBeforeChild procID // who requested the record when the child was recorded
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-released
		if rec, _, err := e.sup().read("o/r", "42"); err == nil {
			requesterBeforeChild = rec.Requester
		}
		for range 100 {
			if recordErr = e.sup().spawned("o/r", "42", e.seeded.Generation, self); !errors.Is(recordErr, errSupervisionBusy) {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()

	began := time.Now()
	res, err := e.arm()
	elapsed := time.Since(began)
	release() // never leave the writer waiting if the arm never read the record
	wg.Wait()

	if recordErr != nil {
		t.Fatalf("recording the child: %v", recordErr)
	}
	if requesterBeforeChild != parent {
		t.Errorf("requester when the child was recorded = %+v, want the daemon %+v still: the arm took the record before the daemon named its child", requesterBeforeChild, parent)
	}
	if err != nil || res.Outcome != OutcomeConfirmed || res.Generation != e.seeded.Generation {
		t.Fatalf("Arm = %+v, %v; want confirmed at the daemon's generation %d once the child was recorded", res, err, e.seeded.Generation)
	}
	if elapsed >= adoptionChildWait {
		t.Errorf("the arm took %v, want it to adopt as soon as the child was recorded, well inside the %v wait", elapsed, adoptionChildWait)
	}
	if rec := e.requireRecord(supConfirmed, e.seeded.Generation); rec.Requester != self {
		t.Errorf("requester = %+v, want the adopting child %+v", rec.Requester, self)
	}
	if !slices.Equal(e.ghCalls, []string{"repo view", "pr view"}) || e.started.Load() != 1 {
		t.Errorf("gh calls %v, supervisors started %d; want the repo lookup and the PR view, and 1 start", e.ghCalls, e.started.Load())
	}
}

// #1888 (never recorded, and an old daemon's child-less record): the arming child
// re-reads for at most adoptionChildWait and then ends pending exactly as an
// in-flight arm does. The record stays requested by the daemon with no child and no
// supervisor is started. The bound is asserted three ways: the number of re-reads is
// capped by the poll period, the wait is not cut short, and the whole arm stays near
// the bound (generous, for a loaded or -race run).
func TestRun_DaemonChildWithNoRecordedChildEndsPendingWithinTheWait(t *testing.T) {
	parent := forwardedParent()
	e := newAdoptionEnvChild(t, parent, parent, originOf(forwardedLaunchID, procID{}), procID{})
	var reads atomic.Int32
	t.Cleanup(SetSupervisionProbeForTest(func(pid int) (string, bool) {
		if pid == parent.PID { // one per read: each judges the record's requester
			reads.Add(1)
		}
		return capacity.ProbeProcess(pid)
	}))

	began := time.Now()
	res, err := e.arm()
	elapsed := time.Since(began)
	gotReads := int(reads.Load())

	if res.Outcome != OutcomePending || res.Reason != reasonArmInFlight || res.Generation != 1 || e.started.Load() != 0 {
		t.Fatalf("Arm = %+v, %v, starts %d; want the in-flight pending at generation 1 and no start", res, err, e.started.Load())
	}
	rec, exists, readErr := e.sup().read("o/r", "42")
	if readErr != nil || !exists || rec.State != supRequested || rec.Requester != parent || rec.Child != (procID{}) {
		t.Errorf("record = %+v (exists %v, err %v), want it requested by the daemon with no child", rec, exists, readErr)
	}
	if elapsed < adoptionChildWait {
		t.Errorf("the arm took %v, want the whole %v wait for the daemon to record its child", elapsed, adoptionChildWait)
	}
	if elapsed >= adoptionChildWait+2*time.Second {
		t.Errorf("the arm took %v, want it to end within about %v", elapsed, adoptionChildWait)
	}
	if maxReads := int(adoptionChildWait/supervisionPoll) + 1; gotReads < 2 || gotReads > maxReads {
		t.Errorf("record reads = %d, want a re-read every %v and no more than %d inside %v", gotReads, supervisionPoll, maxReads, adoptionChildWait)
	}
}

// #1888: the re-read must fit inside the daemon's own wait for the confirmation, or a
// late adoption could never be answered confirmed.
func TestAdoptionChildWait_FitsInsideTheConfirmWait(t *testing.T) {
	if adoptionChildWait <= 0 || adoptionChildWait >= supervisionConfirmWait {
		t.Errorf("adoptionChildWait = %v, supervisionConfirmWait = %v; want 0 < adoptionChildWait < supervisionConfirmWait", adoptionChildWait, supervisionConfirmWait)
	}
}

// Constraint 2: a handoff in the environment does not let a `cenci babysit` that is
// not the detached supervisor skip the request step or the host's repo lookup, and
// the repo it arms is the one gh resolved, never the one the environment named.
func TestRun_HandoffEnvWithoutSupervisorFlagStillRequestsAndLooksUpRepo(t *testing.T) {
	e := newArmEnv(t)
	t.Setenv(envGeneration, "7")
	t.Setenv(envRepo, "evil/repo")
	var repoLookups int
	inner := execGh
	execGh = func(args ...string) (string, string, error) {
		if args[0] == "repo" {
			repoLookups++
		}
		return inner(args...)
	}

	res, err := e.arm()

	if err != nil || res.Outcome != OutcomeConfirmed || res.Repo != "o/r" || res.Generation != 1 {
		t.Fatalf("Arm = %+v, %v; want a confirmed arm of o/r at generation 1", res, err)
	}
	if repoLookups != 1 {
		t.Errorf("repo lookups = %d, want the host's gh repo view exactly once", repoLookups)
	}
	e.requireRecord(supConfirmed, 1)
	if _, exists, err := e.sup().read("evil/repo", "42"); err != nil || exists {
		t.Errorf("a record for the environment's repo exists (exists %v, err %v), want none", exists, err)
	}
}

// -- #1786: the exported forwarded-arm API the daemon uses --------------------

// forwardedStore is the store RequestForwarded writes to, under the isolated
// XDG_STATE_HOME newArmEnv sets.
func forwardedStore(t *testing.T) *supervisionStore {
	t.Helper()
	dir, err := stateDir("")
	if err != nil {
		t.Fatal(err)
	}
	return openSupervision(dir)
}

// deadProc is a process that ran and exited.
func deadProc(t *testing.T) procID {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return procID{PID: cmd.Process.Pid, Start: "1"}
}

func TestRequestForwarded_WritesTheRecordHardenedWithOnlyTheLaunchFingerprint(t *testing.T) {
	newArmEnv(t)

	arm, err := RequestForwarded("o/r", "42", forwardedLaunchID)

	if err != nil || arm.Verdict != ForwardedFresh || arm.Generation != 1 || arm.Repo != "o/r" || arm.PR != "42" {
		t.Fatalf("RequestForwarded = %+v, %v; want a fresh generation 1 for o/r#42", arm, err)
	}
	rec, exists, err := forwardedStore(t).read("o/r", "42")
	if err != nil || !exists || rec.State != supRequested || rec.Requester != selfProc() || rec.Origin != originOf(forwardedLaunchID, procID{}) {
		t.Fatalf("record = %+v (exists %v, err %v), want requested by this process with the launch fingerprint", rec, exists, err)
	}
	raw, err := os.ReadFile(SupervisionRecordPathForTest("o/r", "42"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(forwardedLaunchID)) {
		t.Error("the record stores the launch ID; only its SHA-256 fingerprint may be kept")
	}
	if info, err := os.Stat(filepath.Dir(filepath.Dir(SupervisionRecordPathForTest("o/r", "42")))); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("state directory = %v (err %v), want mode 0700", info, err)
	}
}

func TestRequestForwarded_ClassifiesAnExistingRecordAndWritesNothing(t *testing.T) {
	newArmEnv(t)
	first, err := RequestForwarded("o/r", "42", forwardedLaunchID)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(SupervisionRecordPathForTest("o/r", "42"))

	again, err := RequestForwarded("o/r", "42", forwardedLaunchID)
	if err != nil || again.Verdict != ForwardedInFlight || again.Generation != first.Generation {
		t.Errorf("a second request = %+v, %v; want in flight at generation %d", again, err, first.Generation)
	}
	if after, _ := os.ReadFile(SupervisionRecordPathForTest("o/r", "42")); !bytes.Equal(before, after) {
		t.Error("an in-flight request rewrote the record")
	}

	if err := ConfirmSupervisionForTest("o/r", "42", first.Generation); err != nil {
		t.Fatal(err)
	}
	dup, err := RequestForwarded("o/r", "42", forwardedLaunchID)
	if err != nil || dup.Verdict != ForwardedDuplicate || dup.Generation != first.Generation {
		t.Errorf("a request over a live owner = %+v, %v; want a duplicate at generation %d", dup, err, first.Generation)
	}
}

// Constraint 3 and 5: an unreadable record is reported as such and left byte for
// byte as it was; nothing is written and no generation is made up.
func TestRequestForwarded_UnreadableRecordIsReportedAndNeverRewritten(t *testing.T) {
	newArmEnv(t)
	if _, err := RequestForwarded("o/r", "42", forwardedLaunchID); err != nil {
		t.Fatal(err)
	}
	path := SupervisionRecordPathForTest("o/r", "42")
	const garbage = `{"schema":1,"repo":`
	if err := os.WriteFile(path, []byte(garbage), 0o600); err != nil {
		t.Fatal(err)
	}

	arm, err := RequestForwarded("o/r", "42", forwardedLaunchID)

	if !errors.Is(err, ErrSupervisionUnreadable) || arm.Verdict != 0 {
		t.Fatalf("RequestForwarded = %+v, %v; want ErrSupervisionUnreadable and no verdict", arm, err)
	}
	if got, _ := os.ReadFile(path); string(got) != garbage {
		t.Errorf("record = %q, want it byte-identical", got)
	}
	if strings.Contains(err.Error(), path) {
		t.Errorf("error %q names the record path", err)
	}
}

// F2 (#1786): the reaper's refusal write that could not be made is reported to its
// caller, path-free and with the record untouched, so the daemon can log that the arm
// will sit requested until its grace ends; a bad reason writes nothing either.
func TestRefuseForwardedOnExit_ReportsAWriteThatCouldNotBeMade(t *testing.T) {
	newArmEnv(t)
	arm, err := RequestForwarded("o/r", "42", forwardedLaunchID)
	if err != nil {
		t.Fatal(err)
	}
	path := SupervisionRecordPathForTest("o/r", "42")

	if refused, err := RefuseForwardedOnExit(arm, "", "child exited"); refused || err == nil {
		t.Errorf("an empty reason = %v, %v; want nothing refused and an error", refused, err)
	}

	const garbage = `{"schema":1,"repo":`
	if err := os.WriteFile(path, []byte(garbage), 0o600); err != nil {
		t.Fatal(err)
	}
	refused, err := RefuseForwardedOnExit(arm, "not adopted", "child exited")

	if refused || !errors.Is(err, ErrSupervisionUnreadable) {
		t.Fatalf("RefuseForwardedOnExit = %v, %v; want nothing refused and ErrSupervisionUnreadable", refused, err)
	}
	if got, _ := os.ReadFile(path); string(got) != garbage {
		t.Errorf("record = %q, want it byte-identical", got)
	}
	if strings.Contains(err.Error(), path) {
		t.Errorf("error %q names the record path", err)
	}
}

func TestRequestForwarded_InvalidKeyWritesNothing(t *testing.T) {
	newArmEnv(t)
	for _, tc := range []struct{ repo, pr, launch string }{
		{"not a repo", "42", forwardedLaunchID},
		{"o/r", "042", forwardedLaunchID},
		{"o/r", "42", ""},
	} {
		if arm, err := RequestForwarded(tc.repo, tc.pr, tc.launch); err == nil {
			t.Errorf("RequestForwarded(%q, %q, %q) = %+v, want an error", tc.repo, tc.pr, tc.launch, arm)
		}
	}
	if _, err := os.Stat(SupervisionRecordPathForTest("o/r", "42")); !os.IsNotExist(err) {
		t.Errorf("a record exists after invalid requests (stat err %v)", err)
	}
}

// awaitWith runs AwaitForwarded for arm under a context that ends after budget.
func awaitWith(arm ForwardedArm, budget time.Duration, exited <-chan struct{}) (ForwardedWait, string) {
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	return AwaitForwarded(ctx, arm, exited)
}

// Constraint 3: during the wait, what the record shows decides the answer, and
// only a live confirmed owner is confirmed. Everything else that is not a plain
// wait is a refusal-class result, never confirmed, and the wait never writes.
func TestAwaitForwarded_AnswersFromTheRecordAndNeverConfirmsAnAnomaly(t *testing.T) {
	for _, tc := range []struct {
		name       string
		mutate     func(t *testing.T, arm ForwardedArm)
		want       ForwardedWait
		wantReason string
	}{
		{name: "still requested at the end of the budget", mutate: func(*testing.T, ForwardedArm) {}, want: ForwardedPending},
		{name: "confirmed by a live owner", mutate: func(t *testing.T, a ForwardedArm) {
			if err := ConfirmSupervisionForTest(a.Repo, a.PR, a.Generation); err != nil {
				t.Fatal(err)
			}
		}, want: ForwardedConfirmed},
		{name: "pending with the child marked", mutate: func(t *testing.T, a ForwardedArm) {
			if err := forwardedStore(t).markPending(a.Repo, a.PR, a.Generation); err != nil {
				t.Fatal(err)
			}
		}, want: ForwardedPending},
		{name: "refused by the child", mutate: func(t *testing.T, a ForwardedArm) {
			if err := forwardedStore(t).refuse(a.Repo, a.PR, a.Generation, "the supervisor state could not be used"); err != nil {
				t.Fatal(err)
			}
		}, want: ForwardedRefused, wantReason: "the supervisor state could not be used"},
		{name: "stopped before confirming", mutate: func(t *testing.T, a ForwardedArm) {
			if err := StopSupervisionForTest(a.Repo, a.PR, a.Generation); err != nil {
				t.Fatal(err)
			}
		}, want: ForwardedStopped},
		{name: "stopped after confirming", mutate: func(t *testing.T, a ForwardedArm) {
			if err := ConfirmSupervisionForTest(a.Repo, a.PR, a.Generation); err != nil {
				t.Fatal(err)
			}
			if err := StopSupervisionForTest(a.Repo, a.PR, a.Generation); err != nil {
				t.Fatal(err)
			}
		}, want: ForwardedStopped},
		{name: "a corrupted record", mutate: func(t *testing.T, a ForwardedArm) {
			if err := os.WriteFile(SupervisionRecordPathForTest(a.Repo, a.PR), []byte(`{"schema":1,`), 0o600); err != nil {
				t.Fatal(err)
			}
		}, want: ForwardedUnreadable},
		{name: "a newer generation", mutate: func(t *testing.T, a ForwardedArm) {
			if err := StopSupervisionForTest(a.Repo, a.PR, a.Generation); err != nil {
				t.Fatal(err)
			}
			if next, err := RequestForwarded(a.Repo, a.PR, forwardedLaunchID); err != nil || next.Generation != a.Generation+1 {
				t.Fatalf("second request = %+v, %v", next, err)
			}
		}, want: ForwardedMoved},
		{name: "a removed record", mutate: func(t *testing.T, a ForwardedArm) {
			if err := os.Remove(SupervisionRecordPathForTest(a.Repo, a.PR)); err != nil {
				t.Fatal(err)
			}
		}, want: ForwardedMoved},
		{name: "confirmed, then the owner is gone", mutate: func(t *testing.T, a ForwardedArm) {
			if err := ConfirmSupervisionForTest(a.Repo, a.PR, a.Generation); err != nil {
				t.Fatal(err)
			}
			restore := SetSupervisionProbeForTest(func(int) (string, bool) { return "", false })
			t.Cleanup(restore)
		}, want: ForwardedOwnerNotLive},
	} {
		t.Run(tc.name, func(t *testing.T) {
			newArmEnv(t)
			arm, err := RequestForwarded("o/r", "42", forwardedLaunchID)
			if err != nil {
				t.Fatal(err)
			}
			tc.mutate(t, arm)
			before, readErr := os.ReadFile(SupervisionRecordPathForTest("o/r", "42"))

			got, reason := awaitWith(arm, 150*time.Millisecond, nil)

			if got != tc.want || reason != tc.wantReason {
				t.Errorf("AwaitForwarded = %v, %q; want %v, %q", got, reason, tc.want, tc.wantReason)
			}
			if after, err := os.ReadFile(SupervisionRecordPathForTest("o/r", "42")); (err == nil) != (readErr == nil) || !bytes.Equal(before, after) {
				t.Error("the wait wrote to the record")
			}
		})
	}
}

// A confirmation that lands after the wait began is seen on the next poll, well
// before the budget ends, and a child that exited (the reaper refused the record
// before closing the channel) ends the wait with its stored reason.
func TestAwaitForwarded_ReturnsAsSoonAsTheRecordSettles(t *testing.T) {
	t.Run("a late confirmation", func(t *testing.T) {
		newArmEnv(t)
		arm, err := RequestForwarded("o/r", "42", forwardedLaunchID)
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			time.Sleep(100 * time.Millisecond)
			_ = ConfirmSupervisionForTest(arm.Repo, arm.PR, arm.Generation)
		}()

		start := time.Now()
		got, _ := awaitWith(arm, 3*time.Second, nil)

		if got != ForwardedConfirmed || time.Since(start) > time.Second {
			t.Errorf("AwaitForwarded = %v after %v, want confirmed shortly after the confirmation", got, time.Since(start))
		}
	})

	t.Run("a child that exited", func(t *testing.T) {
		newArmEnv(t)
		arm, err := RequestForwarded("o/r", "42", forwardedLaunchID)
		if err != nil {
			t.Fatal(err)
		}
		exited := make(chan struct{})
		go func() {
			time.Sleep(100 * time.Millisecond)
			if _, err := RefuseForwardedOnExit(arm, "not adopted", "child exited"); err != nil {
				t.Errorf("RefuseForwardedOnExit: %v", err)
			}
			close(exited)
		}()

		start := time.Now()
		got, reason := awaitWith(arm, 3*time.Second, exited)

		if got != ForwardedRefused || reason != "not adopted" || time.Since(start) > time.Second {
			t.Errorf("AwaitForwarded = %v, %q after %v, want the reaper's refusal shortly after the exit", got, reason, time.Since(start))
		}
	})
}

// #1888: the daemon records the child it started, and only on the record it asked
// for. On a requested record of the arm's own generation ForwardedSpawned writes
// the child's pid and the start time the probe reads for it and nothing else; in any
// other state (a confirmed record whose owner is that very pid included, which the
// store's own spawned() would take as a no-op), another generation or an invalid
// pid it returns an error and leaves the record file byte for byte as it was.
func TestForwardedSpawned_RecordsTheChildOnlyOnItsOwnRequestedRecord(t *testing.T) {
	const childPID = 4242 // never signalled: only the injected probe reads it
	for _, tc := range []struct {
		name       string
		pid        int
		probeStart string
		// setup moves the record to the state under test and returns the arm the
		// call is made with.
		setup     func(t *testing.T, arm ForwardedArm) ForwardedArm
		wantErr   error
		wantChild procID
	}{
		{name: "requested, own generation", pid: childPID, probeStart: "987654", wantChild: procID{PID: childPID, Start: "987654"}},
		{name: "requested, no start time readable", pid: childPID, probeStart: "", wantChild: procID{PID: childPID}},
		{name: "pending", pid: childPID, probeStart: "987654", wantErr: errSupervisionStale,
			setup: func(t *testing.T, arm ForwardedArm) ForwardedArm {
				if err := forwardedStore(t).markPending(arm.Repo, arm.PR, arm.Generation); err != nil {
					t.Fatal(err)
				}
				return arm
			}},
		{name: "confirmed, owned by that very pid", pid: childPID, probeStart: "987654", wantErr: errSupervisionStale,
			setup: func(t *testing.T, arm ForwardedArm) ForwardedArm {
				if err := forwardedStore(t).confirm(arm.Repo, arm.PR, arm.Generation, procID{PID: childPID, Start: "987654"}); err != nil {
					t.Fatal(err)
				}
				return arm
			}},
		{name: "refused", pid: childPID, probeStart: "987654", wantErr: errSupervisionStale,
			setup: func(t *testing.T, arm ForwardedArm) ForwardedArm {
				if err := forwardedStore(t).refuse(arm.Repo, arm.PR, arm.Generation, "child said no"); err != nil {
					t.Fatal(err)
				}
				return arm
			}},
		{name: "stopped", pid: childPID, probeStart: "987654", wantErr: errSupervisionStale,
			setup: func(t *testing.T, arm ForwardedArm) ForwardedArm {
				if err := StopSupervisionForTest(arm.Repo, arm.PR, arm.Generation); err != nil {
					t.Fatal(err)
				}
				return arm
			}},
		{name: "an older arm's generation", pid: childPID, probeStart: "987654", wantErr: errSupervisionStale,
			setup: func(t *testing.T, old ForwardedArm) ForwardedArm {
				if err := StopSupervisionForTest(old.Repo, old.PR, old.Generation); err != nil {
					t.Fatal(err)
				}
				if next, err := RequestForwarded(old.Repo, old.PR, forwardedLaunchID); err != nil || next.Generation != old.Generation+1 {
					t.Fatalf("second request = %+v, %v", next, err)
				}
				return old
			}},
		{name: "pid 0", pid: 0, probeStart: "987654", wantErr: errSupervisionInvalid},
		{name: "a negative pid", pid: -1, probeStart: "987654", wantErr: errSupervisionInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			newArmEnv(t)
			arm, err := RequestForwarded("o/r", "42", forwardedLaunchID)
			if err != nil {
				t.Fatal(err)
			}
			if tc.setup != nil {
				arm = tc.setup(t, arm)
			}
			t.Cleanup(SetSupervisionProbeForTest(func(pid int) (string, bool) {
				if pid == childPID {
					return tc.probeStart, true
				}
				return capacity.ProbeProcess(pid)
			}))
			path := SupervisionRecordPathForTest("o/r", "42")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}

			err = ForwardedSpawned(arm, tc.pid)

			after, readErr := os.ReadFile(path)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Errorf("ForwardedSpawned = %v, want %v", err, tc.wantErr)
				}
				if !bytes.Equal(before, after) {
					t.Errorf("the record was rewritten: before %s, after %s; want it byte for byte as it was", before, after)
				}
				return
			}
			if err != nil {
				t.Fatalf("ForwardedSpawned: %v", err)
			}
			rec, exists, err := forwardedStore(t).read("o/r", "42")
			if err != nil || !exists {
				t.Fatalf("record read = (exists %v, err %v)", exists, err)
			}
			if rec.Child != tc.wantChild {
				t.Errorf("child = %+v, want %+v", rec.Child, tc.wantChild)
			}
			if rec.State != supRequested || rec.Generation != arm.Generation || rec.Requester != arm.requester ||
				rec.Origin != originOf(forwardedLaunchID, procID{}) || rec.Owner != (procID{}) || rec.Reason != "" {
				t.Errorf("record = %+v, want it still requested by the daemon at generation %d with only the child added", rec, arm.Generation)
			}
		})
	}
}

// Q&A 4: the reaper refuses only what it owns. It writes the not-adopted reason for
// a record still requested by the daemon, the exited reason for a record whose
// adopted requester is gone with no live child or whose pending child is gone, and
// leaves every other state alone.
func TestRefuseForwardedOnExit_RefusesOnlyWhatTheReaperOwns(t *testing.T) {
	dead := deadProc(t)
	adopt := func(t *testing.T, arm ForwardedArm, requester procID) {
		t.Helper()
		// The daemon records the child it started, which is the adopting process
		// (#1888), and then that child adopts the record: its parent is the daemon.
		if err := forwardedStore(t).spawned(arm.Repo, arm.PR, arm.Generation, requester); err != nil {
			t.Fatalf("recording the daemon's child: %v", err)
		}
		if _, rec, err := forwardedStore(t).requestAdopting("o/r", "42", originOf(forwardedLaunchID, procID{}), requester, arm.requester); err != nil || rec.Generation != arm.Generation || rec.Requester != requester {
			t.Fatalf("adoption = %+v, %v; want generation %d adopted by %+v", rec, err, arm.Generation, requester)
		}
	}
	for _, tc := range []struct {
		name      string
		setup     func(t *testing.T, arm ForwardedArm)
		want      bool
		wantState string
		wantWhy   string
	}{
		{name: "still requested by the daemon", setup: func(*testing.T, ForwardedArm) {}, want: true, wantState: supRefused, wantWhy: "not adopted"},
		// #1888: the daemon recorded the child it started, but nothing took the record
		// over, so the daemon is still its requester and the child's exit is "not adopted".
		{name: "still requested by the daemon, daemon-recorded child", setup: func(t *testing.T, a ForwardedArm) {
			if err := ForwardedSpawned(a, dead.PID); err != nil {
				t.Fatalf("ForwardedSpawned: %v", err)
			}
			if rec, _, err := forwardedStore(t).read(a.Repo, a.PR); err != nil || rec.Child.PID != dead.PID || rec.Requester != a.requester || rec.State != supRequested {
				t.Fatalf("record = %+v (err %v), want it requested by the daemon and naming the child %d", rec, err, dead.PID)
			}
		}, want: true, wantState: supRefused, wantWhy: "not adopted"},
		{name: "adopted, requester gone, only itself recorded as the child", setup: func(t *testing.T, a ForwardedArm) { adopt(t, a, dead) }, want: true, wantState: supRefused, wantWhy: "child exited"},
		{name: "adopted, requester gone, child gone", setup: func(t *testing.T, a ForwardedArm) {
			adopt(t, a, dead)
			if err := forwardedStore(t).spawned(a.Repo, a.PR, a.Generation, dead); err != nil {
				t.Fatal(err)
			}
		}, want: true, wantState: supRefused, wantWhy: "child exited"},
		{name: "adopted, requester gone, child live", setup: func(t *testing.T, a ForwardedArm) {
			adopt(t, a, dead)
			if err := forwardedStore(t).spawned(a.Repo, a.PR, a.Generation, forwardedParent()); err != nil {
				t.Fatal(err)
			}
		}, want: false, wantState: supRequested},
		{name: "adopted, requester live", setup: func(t *testing.T, a ForwardedArm) { adopt(t, a, forwardedParent()) }, want: false, wantState: supRequested},
		{name: "pending, child gone", setup: func(t *testing.T, a ForwardedArm) {
			adopt(t, a, dead)
			if err := forwardedStore(t).spawned(a.Repo, a.PR, a.Generation, dead); err != nil {
				t.Fatal(err)
			}
			if err := forwardedStore(t).markPending(a.Repo, a.PR, a.Generation); err != nil {
				t.Fatal(err)
			}
		}, want: true, wantState: supRefused, wantWhy: "child exited"},
		{name: "pending, child live", setup: func(t *testing.T, a ForwardedArm) {
			adopt(t, a, dead)
			if err := forwardedStore(t).spawned(a.Repo, a.PR, a.Generation, forwardedParent()); err != nil {
				t.Fatal(err)
			}
			if err := forwardedStore(t).markPending(a.Repo, a.PR, a.Generation); err != nil {
				t.Fatal(err)
			}
		}, want: false, wantState: supPending},
		{name: "confirmed", setup: func(t *testing.T, a ForwardedArm) {
			if err := ConfirmSupervisionForTest(a.Repo, a.PR, a.Generation); err != nil {
				t.Fatal(err)
			}
		}, want: false, wantState: supConfirmed},
		{name: "already refused by the child", setup: func(t *testing.T, a ForwardedArm) {
			if err := forwardedStore(t).refuse(a.Repo, a.PR, a.Generation, "child said no"); err != nil {
				t.Fatal(err)
			}
		}, want: false, wantState: supRefused, wantWhy: "child said no"},
		{name: "stopped", setup: func(t *testing.T, a ForwardedArm) {
			if err := StopSupervisionForTest(a.Repo, a.PR, a.Generation); err != nil {
				t.Fatal(err)
			}
		}, want: false, wantState: supStopped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			newArmEnv(t)
			arm, err := RequestForwarded("o/r", "42", forwardedLaunchID)
			if err != nil {
				t.Fatal(err)
			}
			tc.setup(t, arm)

			got, gotErr := RefuseForwardedOnExit(arm, "not adopted", "child exited")

			if got != tc.want || gotErr != nil {
				t.Errorf("RefuseForwardedOnExit = %v, %v; want %v and no error", got, gotErr, tc.want)
			}
			rec, exists, err := forwardedStore(t).read("o/r", "42")
			if err != nil || !exists || rec.State != tc.wantState || rec.Generation != arm.Generation || rec.Reason != tc.wantWhy {
				t.Errorf("record = %+v (exists %v, err %v), want %s at generation %d with reason %q", rec, exists, err, tc.wantState, arm.Generation, tc.wantWhy)
			}
		})
	}
}

// A refusal of an older generation never touches a newer record.
func TestRefuseForwarded_OnlyTheArmsOwnGeneration(t *testing.T) {
	newArmEnv(t)
	old, err := RequestForwarded("o/r", "42", forwardedLaunchID)
	if err != nil {
		t.Fatal(err)
	}
	if err := StopSupervisionForTest(old.Repo, old.PR, old.Generation); err != nil {
		t.Fatal(err)
	}
	newer, err := RequestForwarded("o/r", "42", forwardedLaunchID)
	if err != nil || newer.Generation != old.Generation+1 {
		t.Fatalf("newer = %+v, %v", newer, err)
	}

	if err := RefuseForwarded(old, "the supervisor process could not be started"); err == nil {
		t.Error("RefuseForwarded of a superseded generation succeeded, want an error")
	}
	if refused, err := RefuseForwardedOnExit(old, "not adopted", "child exited"); refused || err != nil {
		t.Errorf("RefuseForwardedOnExit of another generation = %v, %v; want nothing refused and no error", refused, err)
	}
	if rec, _, _ := forwardedStore(t).read("o/r", "42"); rec.State != supRequested || rec.Generation != newer.Generation {
		t.Errorf("record = %+v, want the newer requested record untouched", rec)
	}
	if err := RefuseForwarded(newer, "the supervisor process could not be started"); err != nil {
		t.Errorf("RefuseForwarded of its own generation: %v", err)
	}
}

// -- #1848: the recovery start --------------------------------------------------

// crashedAndClaimed seeds o/r PR 42 as a supervisor that died after confirming
// (a confirmed record whose owner is gone, and a readable state file), claims it as
// this process and returns the claimed generation.
func (e *armEnv) crashedAndClaimed(t *testing.T) int64 {
	t.Helper()
	owner := procID{PID: probeFakePID, Start: "5"}
	stubSupervisionProbe(t).set(owner.PID, probeAnswer{})
	seedRecordFor(t, e, supConfirmed, owner)
	writeRunningState(t, e)
	rec, err := e.sup().claimRecovery("o/r", "42", 1, selfProc())
	if err != nil {
		t.Fatalf("claimRecovery: %v", err)
	}
	return rec.Generation
}

// forbidRepoLookup fails the test on any `gh repo` call: a recovery start is handed
// its repository.
func forbidRepoLookup(t *testing.T) {
	t.Helper()
	base := execGh
	execGh = func(args ...string) (string, string, error) {
		if len(args) > 0 && args[0] == "repo" {
			t.Errorf("a recovery start ran gh %v", args)
		}
		return base(args...)
	}
}

// startRecorded starts a supervisor over pr's recorded state file for the claim at
// gen, the way the scan's launchOptions does for a recorded state: the file's agent,
// interval and launch target, so every budget and hold it carries survives the
// restart. It runs the supervisor as os.Args[0] (the empty exe).
func startRecorded(t *testing.T, dir, repo, pr string, gen int64) (ArmResult, error) {
	t.Helper()
	s, err := readStateStrict(statePath(dir, repo, pr))
	if err != nil {
		t.Fatalf("readStateStrict: %v", err)
	}
	return startClaimed(recordedOptions(dir, pr, s), repo, gen, "")
}

// #1848 P5: a start refuses, with no spawn and no write to the supervision record
// or the state file, when it is not a host start, when the PR is not a plain number,
// or when the record is no longer the requested one at the claimed generation. A
// missing, unreadable or stopped state file is refused by the scan's launchOptions
// before any start: TestRecoveryScanStoppedStateFileNeverRestarts and
// TestRecoveryScanMissingStateFileOnlyRequested cover it.
func TestRecoveryStartRefusesWithoutSpawningOrWriting(t *testing.T) {
	cases := []struct {
		name     string
		env      map[string]string
		once     bool
		direct   bool   // startClaimed with the arm's options instead of the recorded state file's
		pr       string // the PR argument of the recorded start, "42" when empty
		reason   string // the fixed refusal reason, reasonClaimMovedOn when empty
		genDelta int64
		prep     func(t *testing.T, e *armEnv, gen int64)
	}{
		{name: "inside a sandbox", env: map[string]string{"CENCI_SANDBOX": "1"}, direct: true, reason: reasonRecoveryHostOnly},
		{name: "inside a supervisor", env: map[string]string{"CENCI_BABYSIT_SUPERVISOR": "1"}, direct: true, reason: reasonRecoveryHostOnly},
		{name: "with --once", once: true, direct: true, reason: reasonRecoveryHostOnly},
		{name: "a PR that is not a plain number", pr: "1/../../x", reason: reasonRecordUnknown, prep: func(t *testing.T, e *armEnv, _ int64) {
			// The traversed path is a decodable state file outside dir: only the key guard refuses it.
			if err := save(statePath(e.dir, "o/r", "1/../../x"), State{PR: "42", Repo: "o/r", Agent: "claude", Status: "running"}); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "record stopped after the claim", prep: func(t *testing.T, e *armEnv, _ int64) {
			if _, _, err := e.sup().stopCurrent("o/r", "42", nil); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "record confirmed by a live owner", prep: func(t *testing.T, e *armEnv, gen int64) {
			if err := e.sup().confirm("o/r", "42", gen, selfProc()); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "record refused", prep: func(t *testing.T, e *armEnv, gen int64) {
			if err := e.sup().refuse("o/r", "42", gen, "no free slot"); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "record superseded by a newer arm", prep: func(t *testing.T, e *armEnv, gen int64) {
			if err := e.sup().stop("o/r", "42", gen, nil); err != nil {
				t.Fatal(err)
			}
			if _, _, err := e.sup().request("o/r", "42", originOf("", selfProc()), selfProc()); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "claimed generation behind the record", genDelta: -1},
		{name: "claimed generation ahead of the record", genDelta: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newArmEnv(t)
			gen := e.crashedAndClaimed(t)
			e.await(waitConfirmed)
			forbidRepoLookup(t)
			if tc.prep != nil {
				tc.prep(t, e, gen)
			}
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			recordBefore, _ := os.ReadFile(e.recordPath())
			stateBefore, _ := os.ReadFile(statePath(e.dir, "o/r", "42"))

			var res ArmResult
			var err error
			if tc.direct {
				o := e.opts()
				o.Once = tc.once
				res, err = startClaimed(o, "o/r", gen, "")
			} else {
				res, err = startRecorded(t, e.dir, "o/r", cmp.Or(tc.pr, "42"), gen+tc.genDelta)
			}

			if err == nil || res.Outcome != OutcomeRefused || res.Reason != cmp.Or(tc.reason, reasonClaimMovedOn) {
				t.Errorf("start = %+v, %v; want a refusal with reason %q", res, err, cmp.Or(tc.reason, reasonClaimMovedOn))
			}
			if e.started.Load() != 0 {
				t.Errorf("supervisors started = %d, want 0", e.started.Load())
			}
			if after, _ := os.ReadFile(e.recordPath()); !bytes.Equal(after, recordBefore) {
				t.Errorf("supervision record = %q, want it byte-identical to %q", after, recordBefore)
			}
			if after, _ := os.ReadFile(statePath(e.dir, "o/r", "42")); !bytes.Equal(after, stateBefore) {
				t.Errorf("state file = %q, want it byte-identical to %q", after, stateBefore)
			}
		})
	}
}

// recoveryFixture is o/r PR 42 after its supervisor crashed (#1848 P4, P5): a state
// file full of budgets and holds, the dead supervisor's lock, a confirmed record
// whose owner is gone, and a recovery claim of the next generation. The supervisor
// child is never spawned; the test runs it in this process from the captured argv
// and environment.
type recoveryFixture struct {
	e       *ciCapEnv
	pre     State
	claimed int64
	started int
	cmd     *exec.Cmd
}

// preservedFields are the eight state-file fields P4 names.
type preservedFields struct {
	FixAttempts, ConflictFixAttempts int
	CIRepairPaused                   bool
	HoldReason                       string
	HeadMoveHold                     *headMoveHold
	PendingKeys                      []string
	ActorHeldKeys                    map[string]string
	BranchUpdate                     *branchUpdate
}

func preservedOf(s State) preservedFields {
	return preservedFields{s.FixAttempts, s.ConflictFixAttempts, s.CIRepairPaused, s.HoldReason, s.HeadMoveHold, s.PendingKeys, s.ActorHeldKeys, s.BranchUpdate}
}

// newRecoveryFixture leaves the lock naming lockOwner. The PR is unchanged and
// conflicting at head-a, so the child's first tick launches nothing and only
// observes: its ticks never lift a cap, a hold or a pending key.
func newRecoveryFixture(t *testing.T, lockOwner *fixtureProc) *recoveryFixture {
	t.Helper()
	e := newCICapEnv(t,
		ciCapStep{view: ciCapOpen("head-a", rwIssue)}, // the start's own pr view
		ciCapStep{view: ciCapDirty("head-a", rwIssue), checks: ciCapFailing, comments: hdInlineComment, discussion: "[]"}, // the child's first tick
	)
	t.Setenv("CENCI_BABYSIT_SUPERVISOR", "")
	// The recorded launch target stays missing, so the first tick keeps the hold.
	e.sessionUp = func(int) bool { return false }
	base := execGh
	execGh = func(args ...string) (string, string, error) {
		if len(args) > 1 && args[0] == "api" && (args[1] == "user" || args[1] == "graphql") {
			if out, err, ok := ghPathAnswer(args); ok {
				return out, "", err
			}
			// Comment 7's thread is resolved by the automation login: an actor hold.
			return resolvedThreadBy(7, defaultAutomationLogin, "reviewer"), "", nil
		}
		return base(args...)
	}

	pre := State{
		SchemaVersion: stateSchemaVersion, PR: "42", Repo: "o/r", Agent: "claude",
		IntervalSeconds: 300, CurrentDelaySeconds: 300, Status: "needs-input", PID: lockOwner.pid,
		LaunchSession: "work", LaunchDir: ownedRepoDir,
		LastHeadSHA: "head-a", LastRepairedSHA: "head-a", CIStatus: ciStatusFailing,
		FixAttempts: fixCap, RepairPending: true, CIRepairPaused: true, CICapNotified: true,
		ConflictFixAttempts: fixCap, ConflictNotifiedSHA: "head-a", ConflictRepairSHA: "head-a",
		TargetGoneTicks: targetGoneCap, HoldReason: reasonLaunchTargetMissing, HoldDetail: "session \"work\" is gone",
		HeadMoveHold:  &headMoveHold{HeadSHA: "head-a", Nonce: "n-1", RaisedAt: time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)},
		PendingKeys:   []string{"comment:7"},
		LaunchedKeys:  []string{"comment:7"},
		ActorHeldKeys: map[string]string{"comment:7": defaultAutomationLogin},
		BranchUpdate:  &branchUpdate{HeadSHA: "head-a", BaseSHA: "base-a", Outcome: branchUpdateFailed, FailedAttempts: branchUpdateCap, AttemptedAt: time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC)},
	}
	if err := save(e.path, pre); err != nil {
		t.Fatal(err)
	}
	pre = mustReadState(t, e.path)
	writeLock(t, e.path+".lock", lockOwner.pid)

	crashed := procID{PID: probeFakePID, Start: "5"}
	stubSupervisionProbe(t).set(crashed.PID, probeAnswer{})
	requester := procID{PID: probeFakeRequesterID, Start: "1"}
	sup := openSupervision(e.dir)
	if _, _, err := sup.request("o/r", "42", originOf("", requester), requester); err != nil {
		t.Fatal(err)
	}
	if err := sup.confirm("o/r", "42", 1, crashed); err != nil {
		t.Fatal(err)
	}
	claim, err := sup.claimRecovery("o/r", "42", 1, selfProc())
	if err != nil {
		t.Fatalf("claimRecovery: %v", err)
	}

	f := &recoveryFixture{e: e, pre: pre, claimed: claim.Generation}
	originalStart, originalAwait := startSupervisor, awaitConfirmation
	t.Cleanup(func() { startSupervisor, awaitConfirmation = originalStart, originalAwait })
	startSupervisor = func(cmd *exec.Cmd) error { f.started++; f.cmd = cmd; return nil }
	// The wait runs out: the record is left pending and the child confirms it.
	awaitConfirmation = func(*supervisionStore, string, string, int64, *exec.Cmd) waitResult { return waitTimeout }
	return f
}

func (f *recoveryFixture) start() (ArmResult, error) {
	return startRecorded(f.e.t, f.e.dir, "o/r", "42", f.claimed)
}

// argvOptions is the Options the supervisor child would parse from its argv.
func argvOptions(t *testing.T, args []string) Options {
	t.Helper()
	if len(args) < 3 || args[1] != "babysit" {
		t.Fatalf("supervisor argv %q is not `babysit <pr> ...`", args)
	}
	o := Options{PR: args[2]}
	for i := 3; i+1 < len(args); i += 2 {
		v := args[i+1]
		switch args[i] {
		case "--agent":
			o.Agent = v
		case "--interval":
			d, err := time.ParseDuration(v)
			if err != nil {
				t.Fatalf("--interval %q: %v", v, err)
			}
			o.Interval = d
		case "--state-dir":
			o.StateDir = v
		case "--backend":
			o.Backend = v
		case "--session":
			o.Session = v
		case "--dir":
			o.Dir = v
		case "--tmux-socket":
			o.TmuxSocket = v
		default:
			t.Fatalf("unexpected supervisor flag %q in %q", args[i], args)
		}
	}
	return o
}

// runChild runs the captured supervisor child in this process, with its environment
// and argv, until its first wait, and returns the state it saved.
func (f *recoveryFixture) runChild(t *testing.T) State {
	t.Helper()
	if f.cmd == nil {
		t.Fatal("no supervisor was started")
	}
	for _, kv := range f.cmd.Env {
		if k, v, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "CENCI_BABYSIT_") {
			t.Setenv(k, v)
		}
	}
	o := argvOptions(t, f.cmd.Args)
	f.e.killAtSleep = 1
	killed := false
	var runErr error
	func() {
		defer func() {
			if r := recover(); r != nil {
				if _, ok := r.(ciCapKill); !ok {
					panic(r)
				}
				killed = true
			}
		}()
		runErr = Run(o)
	}()
	f.e.killAtSleep = 0
	if !killed {
		t.Fatalf("the supervisor returned before its first wait (Run returned: %v)", runErr)
	}
	return mustReadState(t, f.e.path)
}

// #1848 P4: a recovery start runs the supervisor over the PR's existing state file
// with its recorded agent, interval and launch target, and after the first tick on
// an unchanged PR the eight budget and hold fields equal their pre-crash values.
func TestRecoveryStartKeepsEveryBudgetAndHold(t *testing.T) {
	f := newRecoveryFixture(t, startUnrelatedFixture(t))
	want := preservedOf(f.pre)
	if want.FixAttempts == 0 || want.ConflictFixAttempts == 0 || !want.CIRepairPaused || want.HoldReason == "" ||
		want.HeadMoveHold == nil || len(want.PendingKeys) == 0 || len(want.ActorHeldKeys) == 0 || want.BranchUpdate == nil {
		t.Fatalf("fixture = %+v, want every one of the eight fields non-zero", want)
	}

	if _, err := f.start(); err == nil || f.started != 1 {
		t.Fatalf("start = %v with %d supervisors started, want one start whose wait ran out", err, f.started)
	}
	for flag, value := range map[string]string{"--agent": "claude", "--interval": "5m0s", "--session": "work", "--dir": ownedRepoDir, "--state-dir": f.e.dir} {
		assertFlagValue(t, f.cmd.Args, flag, value)
	}
	post := f.runChild(t)

	if got := preservedOf(post); !reflect.DeepEqual(got, want) {
		t.Errorf("after the first tick = %+v, want the pre-crash %+v", got, want)
	}
}

// #1848 P5: a recovery start is given its repository and the claimed generation (no
// gh repo view), clears the dead supervisor's lock without signalling anything or
// stopping the record, and its child confirms exactly the claimed generation.
func TestRecoveryStartTakesRepoAndGenerationAndNeverStops(t *testing.T) {
	bystander := startUnrelatedFixture(t) // the pid the dead supervisor's lock now names
	f := newRecoveryFixture(t, bystander)

	res, _ := f.start()

	if f.started != 1 || res.Generation != f.claimed || res.Repo != "o/r" {
		t.Fatalf("start = %+v with %d supervisors started, want one for o/r at generation %d", res, f.started, f.claimed)
	}
	if f.e.ghCalled("repo") {
		t.Errorf("a recovery start ran gh repo view: %v", f.e.calls)
	}
	for _, want := range []string{
		fmt.Sprintf("%s=%d", envGeneration, f.claimed), envRepo + "=o/r", "CENCI_BABYSIT_SUPERVISOR=1",
	} {
		if !slices.Contains(f.cmd.Env, want) {
			t.Errorf("supervisor env lacks %q", want)
		}
	}
	if _, err := os.Stat(f.e.path + ".lock"); !os.IsNotExist(err) {
		t.Errorf("the dead supervisor's lock still exists (stat err %v)", err)
	}
	requireStillRunning(t, bystander)

	f.runChild(t)

	rec, _, err := openSupervision(f.e.dir).read("o/r", "42")
	if err != nil || rec.State != supConfirmed || rec.Generation != f.claimed || rec.Owner != selfProc() {
		t.Errorf("record = %+v, %v; want confirmed at the claimed generation %d by the child", rec, err, f.claimed)
	}
	requireStillRunning(t, bystander)
}

// #1848 P5: a lock naming a live supervisor of the PR refuses the start and spawns
// nothing; the live supervisor is not signalled.
func TestRecoveryStartRefusesAndSignalsNothingForALiveLock(t *testing.T) {
	owner := startOwnedFixture(t, false)
	f := newRecoveryFixture(t, owner)

	res, err := f.start()

	if err == nil || res.Outcome != OutcomeRefused {
		t.Errorf("start = %+v, %v; want a refusal", res, err)
	}
	if f.started != 0 {
		t.Errorf("supervisors started = %d, want 0", f.started)
	}
	requireStillRunning(t, owner)
	// A failed recovery start is never terminal: the record stays claimable.
	rec, _, rerr := openSupervision(f.e.dir).read("o/r", "42")
	if rerr != nil || rec.State != supPending || rec.Generation != f.claimed {
		t.Errorf("record = %+v, %v; want pending at the claimed generation %d, never refused", rec, rerr, f.claimed)
	}
}

// #1848 Q5: a recovery start that fails (the process cannot start, the child exits
// before confirming, the wait runs out) consumes one attempt and leaves the record
// claimable, never refused or stopped, so a later claim starts again until the
// persisted budget of three launches is spent. The caller claims, records the
// attempt, then starts; a failed start never refunds it.
func TestRecoveryFailedStartConsumesAttempt(t *testing.T) {
	const launches = 3
	base := time.Date(2026, 12, 16, 13, 0, 0, 0, time.UTC)
	modes := []struct {
		name string
		fail func(e *armEnv)
	}{
		{"the process cannot be started", func(e *armEnv) {
			startSupervisor = func(*exec.Cmd) error { e.started.Add(1); return errors.New("exec failed") }
		}},
		{"the child exits before it confirms", func(e *armEnv) { e.await(waitChildExited) }},
		{"the confirmation wait runs out", func(e *armEnv) { e.await(waitTimeout) }},
	}
	for _, m := range modes {
		t.Run(m.name, func(t *testing.T) {
			e := newArmEnv(t)
			now := pinSupervisionNow(t, base)
			gen := e.crashedAndClaimed(t)
			m.fail(e)
			budget := openRecoveryBudget(e.dir)

			for launch := 1; launch <= launches; launch++ {
				if launch > 1 {
					// The previous claim's arming grace ran out, so its requester no
					// longer holds the arm in flight.
					*now = now.Add(armingLivenessGrace + time.Second)
					claim, err := e.sup().claimRecovery("o/r", "42", gen, selfProc())
					if err != nil {
						t.Fatalf("launch %d: claimRecovery of the failed start's record: %v", launch, err)
					}
					gen = claim.Generation
				}
				if err := budget.record("o/r", "42", budgetNext); err != nil {
					t.Fatalf("launch %d: record: %v", launch, err)
				}

				res, err := startRecorded(t, e.dir, "o/r", "42", gen)

				if err == nil || res.Outcome == OutcomeConfirmed {
					t.Fatalf("launch %d: start = %+v, %v; want a failure", launch, res, err)
				}
				got, exists, rerr := e.sup().read("o/r", "42")
				if rerr != nil || !exists || got.Generation != gen || got.State != supPending {
					t.Fatalf("launch %d: record = %+v (%v); want pending at generation %d, claimable again", launch, got, rerr, gen)
				}
				if _, serr := os.Stat(statePath(e.dir, "o/r", "42")); serr != nil {
					t.Errorf("launch %d: the state file is gone: %v", launch, serr)
				}
				requireAttempts(t, budget, "o/r", "42", launch)
			}
			if e.started.Load() != launches {
				t.Errorf("supervisors started = %d, want %d", e.started.Load(), launches)
			}
			requireAttempts(t, budget, "o/r", "42", launches)

			// The budget fails closed: a fourth launch is refused by record with the
			// fixed sentinel, leaves the file as it was, and so is never started.
			*now = now.Add(armingLivenessGrace + time.Second)
			if _, err := e.sup().claimRecovery("o/r", "42", gen, selfProc()); err != nil {
				t.Fatalf("fourth claim: %v", err)
			}
			before := readFileBytes(t, budgetFile(e.dir, "o/r", "42"))
			err := budget.record("o/r", "42", budgetNext)
			if !errors.Is(err, errRecoveryBudgetExhausted) || err.Error() != "recovery attempts exhausted" {
				t.Fatalf("fourth record = %v, want exactly `recovery attempts exhausted`", err)
			}
			if after := readFileBytes(t, budgetFile(e.dir, "o/r", "42")); !bytes.Equal(after, before) {
				t.Errorf("attempt file = %q, want it unchanged from %q", after, before)
			}
			if e.started.Load() != launches {
				t.Errorf("supervisors started = %d after the refused record, want still %d", e.started.Load(), launches)
			}
			requireAttempts(t, budget, "o/r", "42", launches)

			// A confirmed live owner returns the count to 0, so launches are possible again.
			if err := budget.settle("o/r", "42", budgetRec(supConfirmed, selfProc(), "o/r", 42)); err != nil {
				t.Fatalf("settle: %v", err)
			}
			requireAttempts(t, budget, "o/r", "42", 0)
			if err := budget.record("o/r", "42", budgetNext); err != nil {
				t.Errorf("record after the reset = %v, want a launch to be possible again", err)
			}
		})
	}
}
