package dispatch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/pipeline"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/planfile"
)

func installFakeGH(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "gh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
}

// installFakeGHOnPath installs a fake `gh` exactly like installFakeGH, but
// PREPENDS its directory to PATH rather than replacing PATH wholesale. Any
// test that also exercises the #822 main-sync path (syncMain/syncMains, or a
// RunOnce/RunReconcileOnce pass over a real repo) needs the real `git` binary
// to remain resolvable -- installFakeGH's PATH replacement would make `git`
// unresolvable and silently reclassify every repo as MainSyncFailed, a
// green-looking false pass (see mainsync_test.go's wiring tests).
func installFakeGHOnPath(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "gh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestCurrentGitHubLogin(t *testing.T) {
	t.Run("returns trimmed active login", func(t *testing.T) {
		installFakeGH(t, "printf 'OctoCat\\n'\n")
		got, err := currentGitHubLogin()
		if err != nil {
			t.Fatalf("currentGitHubLogin returned unexpected error: %v", err)
		}
		if got != "OctoCat" {
			t.Errorf("login = %q, want OctoCat", got)
		}
	})

	t.Run("fails closed on gh error", func(t *testing.T) {
		installFakeGH(t, "exit 1\n")
		if _, err := currentGitHubLogin(); err == nil {
			t.Fatal("expected an error")
		}
	})

	t.Run("rejects empty login", func(t *testing.T) {
		installFakeGH(t, "exit 0\n")
		if _, err := currentGitHubLogin(); err == nil || !strings.Contains(err.Error(), "empty login") {
			t.Fatalf("error = %v, want empty-login error", err)
		}
	})

	// TestCurrentGitHubLogin/large gh output on failure is bounded pins #852
	// review finding #3: a ghTimeout kill mid-stream (or a verbose gh
	// diagnostic) can leave a large payload in stdout/stderr, and the
	// resulting error string must be bounded, not splice that content in
	// verbatim. Uses installFakeGHOnPath (#852 second review round, finding
	// C), not installFakeGH: installFakeGH replaces PATH wholesale, which
	// makes the shim's own `yes`/`tr`/`head` pipeline unresolvable (no shell
	// builtins on PATH), so it emits a short "command not found" message
	// instead of the intended 5000-byte payload -- the test would then still
	// pass even with truncateDetail removed entirely.
	t.Run("large gh output on failure is bounded", func(t *testing.T) {
		installFakeGHOnPath(t, "yes x | tr -d '\\n' | head -c 5000 >&2\nexit 1\n")
		_, err := currentGitHubLogin()
		if err == nil {
			t.Fatal("expected an error")
		}
		if got := len(err.Error()); got > maxProbeLogDetailBytes+200 {
			t.Fatalf("error string not bounded: got %d bytes (want roughly <= %d): %q", got, maxProbeLogDetailBytes, err.Error()[:200])
		}
	})
}

// emptyOpenPRPageJSON is the shared `gh api graphql` response fixture for a
// repo with zero open PRs -- a single, complete page (#881): every fake-gh
// script in this package that previously served `"pr list") printf '[]'`
// for the legacy `gh pr list` call now serves this instead, since
// collectRepoTickets' openPRInventory call shells out to `gh api graphql`
// (routed on "$1 $2" == "api graphql", matching every other fake-gh branch
// convention in this package). See openpr_test.go's package doc comment for
// the full response shape this mirrors.
const emptyOpenPRPageJSON = `{"data":{"repository":{"pullRequests":{"totalCount":0,"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[]}}}}`

func TestCollectRepoTicketsIncludesAssignees(t *testing.T) {
	installFakeGH(t, `
case "$1 $2" in
  "issue list") printf '[{"number":42,"title":"Fix thing","labels":[{"name":"Planned"}],"assignees":[{"login":"octocat"}]}]' ;;
  "api graphql") printf '`+emptyOpenPRPageJSON+`' ;;
  *) exit 1 ;;
esac
`)

	tickets, err := collectRepoTickets(RepoConfig{Repo: "o/r"}, MainSyncSkipped, true, io.Discard, fetchRepo)
	if err != nil {
		t.Fatalf("collectRepoTickets returned unexpected error: %v", err)
	}
	if len(tickets) != 1 || !equalStrings(tickets[0].Assignees, []string{"octocat"}) {
		t.Fatalf("tickets = %+v, want one ticket assigned to octocat", tickets)
	}
}

// TestCollectRepoTickets_AuthorFromIssueList covers #847's author source: the
// issue author comes from the one `gh issue list` call (`author` in its --json
// list), never from an extra per-ticket gh call. A user author, a GitHub App
// author (`app/<slug>`, `is_bot`) and a missing author key all decode without
// failing the repo.
func TestCollectRepoTickets_AuthorFromIssueList(t *testing.T) {
	callLog := installMilestoneFakeGH(t, `[`+
		`{"number":1,"title":"A","labels":[],"assignees":[],"author":{"id":"U_1","is_bot":false,"login":"octocat","name":"Octo Cat"}},`+
		`{"number":2,"title":"B","labels":[],"assignees":[],"author":{"id":"BOT_1","is_bot":true,"login":"app/github-actions","name":""}},`+
		`{"number":3,"title":"C","labels":[],"assignees":[]},`+
		`{"number":4,"title":"D","labels":[],"assignees":[],"author":null}`+
		`]`)

	tickets, err := collectRepoTickets(RepoConfig{Repo: "o/r"}, MainSyncSkipped, true, io.Discard, fetchRepo)
	if err != nil {
		t.Fatalf("collectRepoTickets returned unexpected error: %v", err)
	}
	want := map[int]struct {
		login string
		isBot bool
	}{1: {"octocat", false}, 2: {"app/github-actions", true}, 3: {"", false}, 4: {"", false}}
	if len(tickets) != len(want) {
		t.Fatalf("got %d tickets, want %d", len(tickets), len(want))
	}
	for _, tk := range tickets {
		w := want[tk.Number]
		if tk.Author != w.login || tk.AuthorIsBot != w.isBot {
			t.Errorf("#%d author = (%q, %v), want (%q, %v)", tk.Number, tk.Author, tk.AuthorIsBot, w.login, w.isBot)
		}
	}
	for _, call := range readGHCalls(t, callLog) {
		if !strings.HasPrefix(call, "issue list ") && !strings.HasPrefix(call, "api graphql") {
			t.Errorf("unexpected gh call %q: the author must come from the issue list alone", call)
		}
	}
}

// -- #1385: milestone collection for the machine-local pickup filter --------

// installMilestoneFakeGH installs a fake gh that serves issuesJSON for every
// `issue list` and an empty open-PR page, and appends each invocation's argv
// (one line per call) to the returned log file, so a test can prove how many
// gh calls the collector made and with which flags. Any other gh subcommand
// exits 1, so a stray per-ticket milestone read would also surface as an error.
func installMilestoneFakeGH(t *testing.T, issuesJSON string) (callLog string) {
	t.Helper()
	callLog = filepath.Join(t.TempDir(), "gh-calls.log")
	installFakeGH(t, fmt.Sprintf(`
printf '%%s\n' "$*" >> %q
case "$1 $2" in
  "issue list") printf '%%s' '%s' ;;
  "api graphql") printf '%%s' '%s' ;;
  *) exit 1 ;;
esac
`, callLog, issuesJSON, emptyOpenPRPageJSON))
	return callLog
}

func readGHCalls(t *testing.T, callLog string) []string {
	t.Helper()
	data, err := os.ReadFile(callLog)
	if err != nil {
		t.Fatalf("reading gh call log: %v", err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// TestCollectRepoTickets_MilestoneShapes covers every shape of the `milestone`
// JSON key (#1385): a real gh object fills the number, an explicit null is "no
// milestone", and a missing key or any malformed value is "unknown" -- without
// failing the repo's collection. The whole repo is served by one `issue list`.
func TestCollectRepoTickets_MilestoneShapes(t *testing.T) {
	issue := func(number int, milestone string) string {
		extra := ""
		if milestone != "" {
			extra = `,"milestone":` + milestone
		}
		return fmt.Sprintf(`{"number":%d,"title":"T%d","body":"","labels":[{"name":"Planned"}],"assignees":[{"login":"octocat"}]%s}`, number, number, extra)
	}
	cases := []struct {
		number    int
		milestone string // "" omits the key
		probe     MilestoneProbe
		want      int
		name      string
	}{
		{1, `{"number":3,"title":"v3 release","description":"","dueOn":null,"id":99001}`, MilestoneProbePresent, 3, "real-shaped gh object"},
		{2, `null`, MilestoneProbeNone, 0, "explicit null"},
		{3, "", MilestoneProbeUnknown, 0, "missing key"},
		{4, `"v3"`, MilestoneProbeUnknown, 0, "string value"},
		{5, `{"title":"v3"}`, MilestoneProbeUnknown, 0, "object without number"},
		{6, `{"number":0,"title":"v0"}`, MilestoneProbeUnknown, 0, "zero number"},
		{7, `{"number":-4}`, MilestoneProbeUnknown, 0, "negative number"},
		{8, `{"number":"3"}`, MilestoneProbeUnknown, 0, "string number"},
		{9, `{"number":3.5}`, MilestoneProbeUnknown, 0, "fractional number"},
		{10, `{"number":null}`, MilestoneProbeUnknown, 0, "null number"},
		{11, `[3]`, MilestoneProbeUnknown, 0, "array value"},
		{12, `7`, MilestoneProbeUnknown, 0, "bare number value"},
		{13, `true`, MilestoneProbeUnknown, 0, "boolean value"},
	}
	var issues []string
	for _, c := range cases {
		issues = append(issues, issue(c.number, c.milestone))
	}
	callLog := installMilestoneFakeGH(t, "["+strings.Join(issues, ",")+"]")

	tickets, err := collectRepoTickets(RepoConfig{Repo: "o/r"}, MainSyncSkipped, true, io.Discard, fetchRepo)
	if err != nil {
		t.Fatalf("collectRepoTickets returned %v; a malformed milestone must never fail the repo's collection", err)
	}
	if len(tickets) != len(cases) {
		t.Fatalf("got %d tickets, want %d (a malformed milestone must not drop its ticket): %+v", len(tickets), len(cases), tickets)
	}
	byNumber := map[int]Ticket{}
	for _, tk := range tickets {
		byNumber[tk.Number] = tk
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tk, ok := byNumber[c.number]
			if !ok {
				t.Fatalf("ticket #%d missing", c.number)
			}
			if tk.MilestoneProbe != c.probe {
				t.Errorf("MilestoneProbe = %q, want %q", tk.MilestoneProbe, c.probe)
			}
			if tk.Milestone != c.want {
				t.Errorf("Milestone = %d, want %d", tk.Milestone, c.want)
			}
			if !equalStrings(tk.Labels, []string{"Planned"}) || !equalStrings(tk.Assignees, []string{"octocat"}) {
				t.Errorf("a milestone shape must not disturb the other fields: %+v", tk)
			}
		})
	}

	calls := readGHCalls(t, callLog)
	var issueLists int
	for _, call := range calls {
		switch {
		case strings.HasPrefix(call, "issue list "):
			issueLists++
			if !strings.Contains(call, " --json number,title,body,labels,assignees,blockedBy,milestone,author,subIssuesSummary ") {
				t.Errorf("issue list argv = %q, want the --json field list ending in milestone,author,subIssuesSummary", call)
			}
			if strings.Contains(call, "--milestone") || strings.Contains(call, "--label") || strings.Contains(call, "--search") {
				t.Errorf("issue list argv = %q, must stay unfiltered (no --milestone/--label/--search)", call)
			}
		case strings.HasPrefix(call, "api graphql"):
			// the open-PR inventory probe, unrelated to milestones
		default:
			t.Errorf("unexpected gh call %q: no per-ticket milestone lookup may be issued", call)
		}
	}
	if issueLists != 1 {
		t.Errorf("issue list ran %d times, want exactly one per repo; calls: %q", issueLists, calls)
	}
}

// TestCollectTickets_MalformedMilestoneInOneRepoDoesNotFailTheOthers: the
// error contract is per repo, and a malformed milestone is not an error at all.
func TestCollectTickets_MalformedMilestoneInOneRepoDoesNotFailTheOthers(t *testing.T) {
	installFakeGH(t, `
case "$1 $2" in
  "issue list")
    case "$*" in
      *o/bad*) printf '[{"number":1,"title":"A","milestone":"oops"}]' ;;
      *) printf '[{"number":2,"title":"B","milestone":{"number":4}}]' ;;
    esac ;;
  "api graphql") printf '`+emptyOpenPRPageJSON+`' ;;
  *) exit 1 ;;
esac
`)
	tickets, err := CollectTickets([]RepoConfig{{Repo: "o/bad"}, {Repo: "o/good"}}, nil, true, io.Discard)
	if err != nil {
		t.Fatalf("CollectTickets returned %v, want no error", err)
	}
	if len(tickets) != 2 {
		t.Fatalf("got %d tickets, want 2: %+v", len(tickets), tickets)
	}
	for _, tk := range tickets {
		switch tk.Repo {
		case "o/bad":
			if tk.MilestoneProbe != MilestoneProbeUnknown {
				t.Errorf("o/bad probe = %q, want unknown", tk.MilestoneProbe)
			}
		case "o/good":
			if tk.MilestoneProbe != MilestoneProbePresent || tk.Milestone != 4 {
				t.Errorf("o/good probe = %q milestone %d, want present 4", tk.MilestoneProbe, tk.Milestone)
			}
		}
	}
}

// TestCollectRepoTickets_FilterExcludedIssueStillBlocksIncludedDependents:
// collection is unfiltered, so an excluded open issue resolves from the
// collected open set (no `gh issue view`) as a legacy `Depends on #N` target
// and as a native blockedBy node, and the included dependents then skip on the
// dependency gate while the excluded issue itself skips on the filter.
func TestCollectRepoTickets_FilterExcludedIssueStillBlocksIncludedDependents(t *testing.T) {
	const nativeBlocker = `{"nodes":[{"number":11,"state":"OPEN","url":"https://github.com/o/r/issues/11"}],"totalCount":1}`
	issue := func(number, milestone int, body, blockedBy string) string {
		return fmt.Sprintf(`{"number":%d,"title":"T%d","body":%q,"labels":[{"name":"Planned"}],"assignees":[{"login":"octocat"}],"milestone":{"number":%d},"blockedBy":%s}`,
			number, number, body, milestone, blockedBy)
	}
	callLog := installMilestoneFakeGH(t, "["+strings.Join([]string{
		issue(10, 3, "Depends on #11", `{"nodes":[],"totalCount":0}`),
		issue(11, 7, "", `{"nodes":[],"totalCount":0}`),
		issue(12, 3, "", nativeBlocker),
	}, ",")+"]")

	tickets, err := collectRepoTickets(RepoConfig{Repo: "o/r"}, MainSyncSkipped, true, io.Discard, fetchRepo)
	if err != nil {
		t.Fatalf("collectRepoTickets: %v", err)
	}
	for _, call := range readGHCalls(t, callLog) {
		if strings.HasPrefix(call, "issue view") {
			t.Errorf("gh issue view ran (%q): the excluded issue must resolve from the collected set", call)
		}
	}

	in := baseInputs()
	in.Tickets = tickets
	in.Config.Repos = []RepoConfig{{Repo: "o/r", Filter: RepoFilter{Milestones: []int{3}}}}
	in.Plans = []Plan{
		{Repo: "o/r", Path: ".plans/10.md", TicketID: 10, Status: "planned"},
		{Repo: "o/r", Path: ".plans/11.md", TicketID: 11, Status: "planned"},
		{Repo: "o/r", Path: ".plans/12.md", TicketID: 12, Status: "planned"},
	}
	assertDecisions(t, Decide(in), []wantDecision{
		{10, ActionSkip, "waiting on dependency #11", ""},
		{11, ActionSkip, "filter: milestone 7 not in [3]", ""},
		{12, ActionSkip, "waiting on dependency #11", ""},
	})
}

// TestCollectRepoTickets_MilestoneFilterKeysOnNumberNotMilestoneTitle: the same
// issue is collected twice through the real gh path, once under milestone
// {"number":3,"title":"v1"} and once after the milestone was renamed to
// "v1-renamed". The decision is identical (dispatch under milestones:[3], the
// same number-only skip reason under milestones:[4]), so the gate never reads
// the milestone title.
func TestCollectRepoTickets_MilestoneFilterKeysOnNumberNotMilestoneTitle(t *testing.T) {
	decide := func(t *testing.T, milestoneTitle string, filterMilestones []int) [2]string {
		t.Helper()
		installMilestoneFakeGH(t, fmt.Sprintf(`[{"number":10,"title":"T10","body":"","labels":[{"name":"Planned"}],"assignees":[{"login":"octocat"}],"milestone":{"number":3,"title":%q}}]`, milestoneTitle))
		tickets, err := collectRepoTickets(RepoConfig{Repo: "o/r"}, MainSyncSkipped, true, io.Discard, fetchRepo)
		if err != nil {
			t.Fatalf("collectRepoTickets: %v", err)
		}
		if len(tickets) != 1 || tickets[0].MilestoneProbe != MilestoneProbePresent || tickets[0].Milestone != 3 {
			t.Fatalf("tickets = %+v, want one ticket carrying milestone number 3", tickets)
		}
		in := baseInputs()
		in.Tickets = tickets
		in.Config.Repos = []RepoConfig{{Repo: "o/r", Filter: RepoFilter{Milestones: filterMilestones}}}
		in.Plans = []Plan{{Repo: "o/r", Path: ".plans/10.md", TicketID: 10, Status: "planned"}}
		authorizedAll(in.Tickets, in.Plans)
		decisions := Decide(in)
		if len(decisions) != 1 {
			t.Fatalf("decisions = %+v, want one", decisions)
		}
		return [2]string{string(decisions[0].Action), decisions[0].Reason}
	}

	for _, filter := range [][]int{{3}, {4}} {
		original := decide(t, "v1", filter)
		renamed := decide(t, "v1-renamed", filter)
		if original != renamed {
			t.Errorf("milestones %v: decision changed with the milestone title: %v vs %v", filter, original, renamed)
		}
		wantSkip := filter[0] != 3
		if (renamed[0] == string(ActionSkip)) != wantSkip {
			t.Errorf("milestones %v: decision = %v, want skip=%v", filter, renamed, wantSkip)
		}
	}
}

// TestOpenPRInventory_LargeGhOutputOnFailure_LogsBoundedAndClassifiesUnreadable
// retargets the pre-#881 TestOpenPRIssues_LargeGhOutputOnFailure_ErrorBounded
// (#852 review finding #3) at the new probe: `gh api graphql` stdout/stderr
// on a busy repo can be large, and a ghTimeout kill mid-stream can leave a
// large partial payload -- but per Q1, an incomplete/unreadable open-PR
// probe must now be logged and gate the affected ticket(s), never propagate
// as a collectRepoTickets error. This fixture is an ordinary nonzero exit
// with a large STDERR diagnostic (ONE gh call, not a truncated stdout body),
// so it classifies OpenPRProbeUnreadable (a plain command failure), distinct
// from OpenPRProbeMalformed's stdout-cap-overflow class (openpr_test.go).
// Uses installFakeGHOnPath (#852 second review round, finding C):
// installFakeGH replaces PATH wholesale, leaving the shim's
// `yes`/`tr`/`head` pipeline unresolvable, so it would emit a short error
// instead of the intended 5000-byte payload and the test would pass even
// with truncateDetail removed.
func TestOpenPRInventory_LargeGhOutputOnFailure_LogsBoundedAndClassifiesUnreadable(t *testing.T) {
	installFakeGHOnPath(t, `
case "$1 $2" in
  "issue list") printf '[{"number":42,"title":"Fix thing"}]' ;;
  "api graphql") yes x | tr -d '\n' | head -c 5000 >&2; exit 1 ;;
  *) exit 1 ;;
esac
`)

	var buf strings.Builder
	tickets, err := collectRepoTickets(RepoConfig{Repo: "o/r"}, MainSyncSkipped, true, &buf, fetchRepo)
	if err != nil {
		t.Fatalf("collectRepoTickets returned unexpected error: %v (Q1: an incomplete/unreadable open-PR probe must gate, never fail the whole collection)", err)
	}
	if len(tickets) != 1 {
		t.Fatalf("got %d tickets, want 1: %+v", len(tickets), tickets)
	}
	if tickets[0].OpenPRProbe != OpenPRProbeUnreadable {
		t.Errorf("ticket #%d OpenPRProbe = %q, want OpenPRProbeUnreadable", tickets[0].Number, tickets[0].OpenPRProbe)
	}
	logged := buf.String()
	if got := len(logged); got > maxProbeLogDetailBytes+300 {
		t.Fatalf("log line not bounded: got %d bytes (want roughly <= %d): %q", got, maxProbeLogDetailBytes, logged[:200])
	}
	if !strings.Contains(logged, "o/r") {
		t.Errorf("expected the bounded diagnostic to name the repo, got %q", logged)
	}
}

// TestCollectRepoTickets_IssueListLargeGhOutputOnFailure_ErrorBounded pins
// #852 second review round, finding B: the `gh issue list` error path was
// newly introduced by this ticket's execGh migration and left unbounded --
// `--json number,title,body,labels,assignees,blockedBy,milestone,author --limit 200` can return up to
// 200 full issue bodies (potentially attacker-authored content on a public
// repo), and a ghTimeout/WaitDelay kill mid-stream can leave a large partial
// payload spliced into the propagated error verbatim. Uses
// installFakeGHOnPath, mirroring the other two bounded-output regression
// tests in this file, so the shim's `yes`/`tr`/`head` pipeline actually
// produces the intended large payload instead of a vacuous short error.
func TestCollectRepoTickets_IssueListLargeGhOutputOnFailure_ErrorBounded(t *testing.T) {
	installFakeGHOnPath(t, `
case "$1 $2" in
  "issue list") yes x | tr -d '\n' | head -c 5000 >&2; exit 1 ;;
  *) exit 1 ;;
esac
`)

	_, err := collectRepoTickets(RepoConfig{Repo: "o/r"}, MainSyncSkipped, true, io.Discard, fetchRepo)
	if err == nil {
		t.Fatal("expected an error")
	}
	if got := len(err.Error()); got > maxProbeLogDetailBytes+200 {
		t.Fatalf("error string not bounded: got %d bytes (want roughly <= %d): %q", got, maxProbeLogDetailBytes, err.Error()[:200])
	}
}

// twoIssuesFakeGHScript returns two open issues (numbers 10 and 11) and no
// open PRs, for the #822 collector-stamping tests below.
const twoIssuesFakeGHScript = `
case "$1 $2" in
  "issue list") printf '[{"number":10,"title":"First"},{"number":11,"title":"Second"}]' ;;
  "api graphql") printf '` + emptyOpenPRPageJSON + `' ;;
  *) exit 1 ;;
esac
`

// TestCollectTickets_StampsMainSyncFromMap covers plan test 19: every ticket
// collected from a repo present in the mainSync map is stamped with that
// repo's outcome.
func TestCollectTickets_StampsMainSyncFromMap(t *testing.T) {
	installFakeGHOnPath(t, twoIssuesFakeGHScript)

	repos := []RepoConfig{{Repo: "o/r"}}
	mainSync := map[string]MainSync{"o/r": MainSyncDiverged}

	tickets, err := CollectTickets(repos, mainSync, true, io.Discard)
	if err != nil {
		t.Fatalf("CollectTickets returned unexpected error: %v", err)
	}
	if len(tickets) != 2 {
		t.Fatalf("got %d tickets, want 2: %+v", len(tickets), tickets)
	}
	for _, tk := range tickets {
		if tk.MainSync != MainSyncDiverged {
			t.Errorf("ticket #%d MainSync = %q, want MainSyncDiverged", tk.Number, tk.MainSync)
		}
	}
}

// TestCollectTickets_NilMainSyncMapLeavesZeroValue covers plan test 20: the
// reconciler's CollectTickets(repos, nil, false, io.Discard) call must leave
// every ticket at the ungated zero value, never panicking on a nil map
// lookup.
func TestCollectTickets_NilMainSyncMapLeavesZeroValue(t *testing.T) {
	installFakeGHOnPath(t, twoIssuesFakeGHScript)

	repos := []RepoConfig{{Repo: "o/r"}}

	tickets, err := CollectTickets(repos, nil, false, io.Discard)
	if err != nil {
		t.Fatalf("CollectTickets returned unexpected error: %v", err)
	}
	if len(tickets) != 2 {
		t.Fatalf("got %d tickets, want 2: %+v", len(tickets), tickets)
	}
	for _, tk := range tickets {
		if tk.MainSync != MainSyncSkipped {
			t.Errorf("ticket #%d MainSync = %q, want the zero value MainSyncSkipped with a nil sync map", tk.Number, tk.MainSync)
		}
	}
}

// TestCollectTicketsAttemptsEveryRepoOnFailure locks in CollectTickets' best-
// effort contract (ticket #122): a failure on one repo must not stop
// collection from being attempted on the rest, and every per-repo failure
// must be joined into the returned error so the caller's log names every
// failing repo, not just the first. collectRepoTickets shells out to gh with
// no injection seam (by design, out of scope here), so this drives it with
// repos gh cannot resolve (nonexistent owner/repo, and no gh auth in the test
// environment either way) to get a deterministic per-repo error from each.
func TestCollectTicketsAttemptsEveryRepoOnFailure(t *testing.T) {
	repos := []RepoConfig{
		{Repo: "o/nonexistent-a", Dir: t.TempDir()},
		{Repo: "o/nonexistent-b", Dir: t.TempDir()},
		{Repo: "o/nonexistent-c", Dir: t.TempDir()},
	}

	tickets, err := CollectTickets(repos, nil, true, io.Discard)

	if err == nil {
		t.Fatal("expected a joined error from three failing repos, got nil")
	}
	if len(tickets) != 0 {
		t.Errorf("expected no tickets from all-failing repos, got %+v", tickets)
	}

	msg := err.Error()
	for _, rc := range repos {
		if !strings.Contains(msg, rc.Repo) {
			t.Errorf("joined error %q must name every failing repo, missing %q", msg, rc.Repo)
		}
	}
}

// TestCollectTicketsJoinsMultipleErrors is a basic sanity check that the
// errors.Join composition used by CollectTickets behaves as errors.Join
// contracts: unwrapping the joined error yields every individual per-repo
// error, and errors.Is finds each of them.
func TestCollectTicketsJoinsMultipleErrors(t *testing.T) {
	repos := []RepoConfig{
		{Repo: "o/nonexistent-x", Dir: t.TempDir()},
		{Repo: "o/nonexistent-y", Dir: t.TempDir()},
	}

	_, err := CollectTickets(repos, nil, true, io.Discard)
	if err == nil {
		t.Fatal("expected a non-nil joined error")
	}

	joined, ok := err.(interface{ Unwrap() []error })
	if !ok {
		t.Fatalf("expected an errors.Join-composed error implementing Unwrap() []error, got %T", err)
	}
	unwrapped := joined.Unwrap()
	if len(unwrapped) != len(repos) {
		t.Fatalf("expected %d unwrapped errors, got %d: %v", len(repos), len(unwrapped), unwrapped)
	}
	for i, rc := range repos {
		if !strings.Contains(unwrapped[i].Error(), rc.Repo) {
			t.Errorf("unwrapped error[%d] = %q, want it to name %q", i, unwrapped[i].Error(), rc.Repo)
		}
		if !errors.Is(err, unwrapped[i]) {
			t.Errorf("errors.Is must find the per-repo error for %q in the joined error", rc.Repo)
		}
	}
}

// writePlan writes a plan file into <dir>/.plans/<name> for ReadPlans tests.
func writePlan(t *testing.T, dir, name, content string) {
	t.Helper()
	plansDir := filepath.Join(dir, ".plans")
	if err := os.MkdirAll(plansDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plansDir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestReadPlansStalenessPaths locks in the stalenessPaths contract: a plan
// listing paths has them parsed (comma-split, trimmed, empties dropped) and
// passed to the commitsBehind seam; a plan without the key passes no paths,
// preserving whole-repo staleness counting for existing plan files.
func TestReadPlansStalenessPaths(t *testing.T) {
	dir := t.TempDir()
	writePlan(t, dir, "42-scoped.md", `---
ticketId: 42
status: planned
planCommitSha: aaa111
stalenessPaths: watch, plugin/hooks,
---
body
`)
	writePlan(t, dir, "43-whole-repo.md", `---
ticketId: 43
status: planned
planCommitSha: bbb222
---
body
`)

	pathsBySha := make(map[string][]string)
	scan, err := ReadPlans("o/r", dir, func(sha string, paths []string) (int, error) {
		pathsBySha[sha] = paths
		return 7, nil
	}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	plans := scan.Plans
	if len(plans) != 2 {
		t.Fatalf("expected 2 plans, got %d: %+v", len(plans), plans)
	}

	scoped := plans[0]
	if want := []string{"watch", "plugin/hooks"}; !equalStrings(scoped.StalenessPaths, want) {
		t.Errorf("scoped plan StalenessPaths = %v, want %v", scoped.StalenessPaths, want)
	}
	if scoped.CommitsBehind != 7 {
		t.Errorf("scoped plan CommitsBehind = %d, want 7 (from the seam)", scoped.CommitsBehind)
	}
	if got := pathsBySha["aaa111"]; !equalStrings(got, []string{"watch", "plugin/hooks"}) {
		t.Errorf("commitsBehind received paths %v for aaa111, want [watch plugin/hooks]", got)
	}

	whole := plans[1]
	if len(whole.StalenessPaths) != 0 {
		t.Errorf("plan without stalenessPaths must have none, got %v", whole.StalenessPaths)
	}
	if got, ok := pathsBySha["bbb222"]; !ok || len(got) != 0 {
		t.Errorf("commitsBehind for bbb222 must be called with no paths, got %v (called=%v)", got, ok)
	}
}

// TestReadPlans_EmptyDir_NeverProbes_NoCwdRelativeRead covers #884 review
// round 2 finding #3, ReadPlans' own dir=="" guard, mirroring
// TestProbeStage_EmptyDir_NeverProbes_NoCwdRelativeRead's identical
// no-cwd-relative-read requirement: dir=="" must never let planfile.Read
// resolve a `.plans` directory relative to the daemon's own working
// directory, and -- unlike probeStage's permissive StageProbeAbsent
// treatment of dir=="" -- must classify PlanInventoryUnreadable, never be
// silently reported as verified absence. Proven by chdir'ing into a real
// repo dir that DOES have a healthy plan file for ticket 42, and asserting
// ReadPlans("o/r", "", ...) still reports the unreadable hold rather than
// leaking that cwd-relative plan in as a verified match.
func TestReadPlans_EmptyDir_NeverProbes_NoCwdRelativeRead(t *testing.T) {
	repoDir := t.TempDir()
	writePlan(t, repoDir, "42-x.md", `---
ticketId: 42
status: planned
---
body
`)

	origWd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(repoDir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWd) })

	scan, err := ReadPlans("o/r", "", nil, io.Discard)
	if err == nil {
		t.Fatal("ReadPlans with dir=\"\" must return a non-nil error, want the empty-dir guard to fire")
	}
	if scan.Inventory != PlanInventoryUnreadable {
		t.Errorf("scan.Inventory = %q, want PlanInventoryUnreadable -- dir=\"\" must never be reported as verified absence", scan.Inventory)
	}
	if len(scan.Plans) != 0 {
		t.Errorf("scan.Plans = %v, want none -- dir=\"\" must never leak a cwd-relative plan file in", scan.Plans)
	}
}

// TestReadPlansLogsDroppedFiles covers #828 review fix #2: a plan file that
// cannot be read or whose front matter cannot be parsed is still dropped
// (unchanged behavior) but now must be logged to out by path and reason, so
// an operator can distinguish "never planned" from "a valid plan file had a
// transient read/parse hiccup this pass" -- otherwise indistinguishable
// under the stage-aware planning-pickup gate, where plan == nil now triggers
// a real dispatch rather than a no-op skip.
func TestReadPlansLogsDroppedFiles(t *testing.T) {
	dir := t.TempDir()
	writePlan(t, dir, "42-unparseable.md", "no front matter here\n")
	writePlan(t, dir, "43-good.md", `---
ticketId: 43
status: planned
---
body
`)

	var buf strings.Builder
	scan, err := ReadPlans("o/r", dir, func(sha string, paths []string) (int, error) { return 0, nil }, &buf)
	if err != nil {
		t.Fatal(err)
	}
	plans := scan.Plans
	if len(plans) != 1 {
		t.Fatalf("expected the unparseable file dropped and the good one kept, got %d plans: %+v", len(plans), plans)
	}
	if plans[0].TicketID != 43 {
		t.Errorf("expected the surviving plan to be ticket 43, got %+v", plans[0])
	}
	logged := buf.String()
	if !strings.Contains(logged, "42-unparseable.md") {
		t.Errorf("expected the dropped file's path logged, got %q", logged)
	}
}

// -- #851: syncMains' return-type change (map[string]mainSyncResult) must
// not perturb CollectTickets' own signature/behavior -----------------------

// TestSyncStatuses_AdaptsMainSyncResultMapForCollectTickets covers the
// plan's "syncStatuses() adapter keeps CollectTickets backward compatible"
// requirement: syncStatuses extracts just the MainSync half of each
// mainSyncResult, and CollectTickets, fed the adapted map, stamps tickets
// exactly as it did before syncMains' return type changed (#822's original
// TestCollectTickets_StampsMainSyncFromMap contract, unperturbed).
func TestSyncStatuses_AdaptsMainSyncResultMapForCollectTickets(t *testing.T) {
	syncs := map[string]mainSyncResult{
		"o/r": {Status: MainSyncDiverged, Detail: "local main and origin/main have diverged", FreshRef: "HEAD"},
	}
	adapted := syncStatuses(syncs)
	if len(adapted) != 1 {
		t.Fatalf("got %d adapted entries, want 1: %+v", len(adapted), adapted)
	}
	if adapted["o/r"] != MainSyncDiverged {
		t.Fatalf(`syncStatuses(syncs)["o/r"] = %q, want MainSyncDiverged`, adapted["o/r"])
	}

	installFakeGHOnPath(t, twoIssuesFakeGHScript)
	tickets, err := CollectTickets([]RepoConfig{{Repo: "o/r"}}, adapted, true, io.Discard)
	if err != nil {
		t.Fatalf("CollectTickets returned unexpected error: %v", err)
	}
	if len(tickets) != 2 {
		t.Fatalf("got %d tickets, want 2: %+v", len(tickets), tickets)
	}
	for _, tk := range tickets {
		if tk.MainSync != MainSyncDiverged {
			t.Errorf("ticket #%d MainSync = %q, want MainSyncDiverged (via the syncStatuses adapter)", tk.Number, tk.MainSync)
		}
	}
}

// -- #852 AC5: staleness-calculation errors classify PlanProbeStalenessError

// TestReadPlans_CommitsBehindSeamError_ClassifiesStalenessError covers AC5's
// collector-side half: when the injected commitsBehind seam returns an
// error, ReadPlans must classify PlanProbeStalenessError for that plan's
// key rather than silently swallowing the error and leaving CommitsBehind
// at its zero-value "fresh" -- the exact bug this ticket targets (today's
// `n, _ := planfile.CommitsBehind(...)` swallows the error).
func TestReadPlans_CommitsBehindSeamError_ClassifiesStalenessError(t *testing.T) {
	dir := t.TempDir()
	writePlan(t, dir, "42-x.md", `---
ticketId: 42
status: planned
planCommitSha: aaa111
---
body
`)

	scan, err := ReadPlans("o/r", dir, func(sha string, paths []string) (int, error) {
		return 0, fmt.Errorf("boom")
	}, io.Discard)
	if err != nil {
		t.Fatalf("ReadPlans returned unexpected top-level error: %v", err)
	}
	plans, probes := scan.Plans, scan.Probes
	if len(plans) != 1 {
		t.Fatalf("expected the plan kept (content-trust fields parsed fine), got %d: %+v", len(plans), plans)
	}
	key := planKey("o/r", 42)
	if got := probes[key]; got != PlanProbeStalenessError {
		t.Errorf("PlanProbes[%q] = %q, want PlanProbeStalenessError", key, got)
	}
}

// TestReadPlans_DuplicateTicketID_HealthyThenBroken_IsAmbiguityHold covers
// #884's AC4: two plan files that both resolve to the same ticketId -- a
// healthy one processed first, and a broken (mid-write) duplicate processed
// second -- must never silently resolve to the healthy file (superseding
// #852's success-overwrites-error first-wins rule for duplicate claims, per
// the plan's Assumptions): the pair is an ambiguity hold, so neither file is
// added to plans and probes[key] reports PlanProbeAmbiguous.
func TestReadPlans_DuplicateTicketID_HealthyThenBroken_IsAmbiguityHold(t *testing.T) {
	dir := t.TempDir()
	// Sorted so the healthy file is processed first and the broken
	// (unparseable front matter) duplicate second -- "42-a" < "42-b".
	writePlan(t, dir, "42-a-healthy.md", `---
ticketId: 42
status: planned
---
body
`)
	writePlan(t, dir, "42-b-broken.md", "no front matter here, mid-write\n")

	var buf strings.Builder
	scan, err := ReadPlans("o/r", dir, func(sha string, paths []string) (int, error) { return 0, nil }, &buf)
	if err != nil {
		t.Fatalf("ReadPlans returned unexpected error: %v", err)
	}
	if len(scan.Plans) != 0 {
		t.Fatalf("expected no plan matched (ambiguous duplicate claim), got %d plans: %+v", len(scan.Plans), scan.Plans)
	}

	key := planKey("o/r", 42)
	if got := scan.Probes[key]; got != PlanProbeAmbiguous {
		t.Errorf("PlanProbes[%q] = %q, want PlanProbeAmbiguous (a broken duplicate must never be silently absorbed into a healthy single, #884 AC4)", key, got)
	}
}

// TestReadPlans_DuplicateTicketID_BrokenThenHealthy_IsAmbiguityHold is the
// reverse-sort-order sibling of the case above (#884 AC3: ambiguity holds
// regardless of directory sort order) -- a broken/unparseable file that
// glob-sorts BEFORE its healthy duplicate for the same ticketId must reach
// the identical ambiguity verdict.
func TestReadPlans_DuplicateTicketID_BrokenThenHealthy_IsAmbiguityHold(t *testing.T) {
	dir := t.TempDir()
	// Sorted so the broken (unparseable front matter) file is processed
	// first and the healthy duplicate second -- "42-a" < "42-b".
	writePlan(t, dir, "42-a-broken.md", "no front matter here, mid-write\n")
	writePlan(t, dir, "42-b-healthy.md", `---
ticketId: 42
status: planned
---
body
`)

	var buf strings.Builder
	scan, err := ReadPlans("o/r", dir, func(sha string, paths []string) (int, error) { return 0, nil }, &buf)
	if err != nil {
		t.Fatalf("ReadPlans returned unexpected error: %v", err)
	}
	if len(scan.Plans) != 0 {
		t.Fatalf("expected no plan matched (ambiguous duplicate claim), got %d plans: %+v", len(scan.Plans), scan.Plans)
	}

	key := planKey("o/r", 42)
	if got := scan.Probes[key]; got != PlanProbeAmbiguous {
		t.Errorf("PlanProbes[%q] = %q, want PlanProbeAmbiguous (order must never matter, #884 AC3/AC4)", key, got)
	}
}

// mkPlansSubdir creates <dir>/.plans/<name> as a directory (a `done/` archive).
func mkPlansSubdir(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, ".plans", name), 0o755); err != nil {
		t.Fatal(err)
	}
}

// assertNoTicketZeroClaim fails when a ReadPlans result or log carries any
// trace of a claim on ticket 0 (#1620): no probe under key 0 and no
// duplicate-claim line naming ticket 0.
func assertNoTicketZeroClaim(t *testing.T, scan PlanScan, logged string) {
	t.Helper()
	if got, ok := scan.Probes[planKey("o/r", 0)]; ok {
		t.Errorf("PlanProbes[ticket 0] = %q, want no probe: nothing may claim ticket 0", got)
	}
	if strings.Contains(logged, "ticket 0 claimed") {
		t.Errorf("log contains a duplicate claim on ticket 0, want none; got %q", logged)
	}
}

// TestReadPlans_DirectoryInPlans_OnlyNotReadLine_NeverClaimsTicketZero covers
// #1620 AC1: a directory inside .plans (a `done/` archive) is reported by its
// `not read` line and claims no ticket key, so it never appears in a
// duplicate-claim line -- even next to a plan that has no usable front-matter
// ticket id.
func TestReadPlans_DirectoryInPlans_OnlyNotReadLine_NeverClaimsTicketZero(t *testing.T) {
	dir := t.TempDir()
	mkPlansSubdir(t, dir, "done")
	writePlan(t, dir, "5850-slug.md", "---\nticket: 5850\nstatus: planned\n---\nbody\n")

	var buf strings.Builder
	scan, err := ReadPlans("o/r", dir, nil, &buf)
	if err != nil {
		t.Fatalf("ReadPlans returned unexpected error: %v", err)
	}
	logged := buf.String()

	if !strings.Contains(logged, ".plans/done: directory entry inside .plans, not read") {
		t.Errorf("want the directory's `not read` line, got %q", logged)
	}
	assertNoTicketZeroClaim(t, scan, logged)
	if strings.Contains(logged, "claimed by") {
		t.Errorf("a directory must never appear in a duplicate-claim line, got %q", logged)
	}
}

// TestReadPlans_DirectoryOnly_ClaimsNothing pins that a lone directory leaves
// the scan with no probe at all.
func TestReadPlans_DirectoryOnly_ClaimsNothing(t *testing.T) {
	dir := t.TempDir()
	mkPlansSubdir(t, dir, "done")

	var buf strings.Builder
	scan, err := ReadPlans("o/r", dir, nil, &buf)
	if err != nil {
		t.Fatalf("ReadPlans returned unexpected error: %v", err)
	}
	if len(scan.Probes) != 0 || len(scan.Plans) != 0 {
		t.Errorf("want no plans and no probes for a lone directory, got plans=%+v probes=%+v", scan.Plans, scan.Probes)
	}
}

// TestReadPlans_NumericPrefixWithoutFrontMatterID_AttributedByFilename_NeverTicketZero
// covers #1620 AC2: a plan whose filename carries a numeric prefix but whose
// front matter has no usable ticketId (here `ticket:` instead of `ticketId:`)
// is attributed by its filename prefix -- the same way every identity mismatch
// already is -- held as PlanProbeIDMismatch under that ticket with its
// mismatch line visible, and never claims ticket 0.
func TestReadPlans_NumericPrefixWithoutFrontMatterID_AttributedByFilename_NeverTicketZero(t *testing.T) {
	dir := t.TempDir()
	writePlan(t, dir, "5850-slug.md", "---\nticket: 5850\nstatus: planned\n---\nbody\n")

	var buf strings.Builder
	scan, err := ReadPlans("o/r", dir, nil, &buf)
	if err != nil {
		t.Fatalf("ReadPlans returned unexpected error: %v", err)
	}
	logged := buf.String()

	if got := scan.Probes[planKey("o/r", 5850)]; got != PlanProbeIDMismatch {
		t.Errorf("PlanProbes[5850] = %q, want PlanProbeIDMismatch", got)
	}
	if !strings.Contains(logged, "plan file ticket identity mismatch (filename ticket=5850, front matter ticketId=0)") {
		t.Errorf("want the visible identity-mismatch line, got %q", logged)
	}
	assertNoTicketZeroClaim(t, scan, logged)
	if len(scan.Plans) != 0 {
		t.Errorf("a plan with no usable ticketId must not be matched, got %+v", scan.Plans)
	}
}

// TestReadPlans_RealDuplicateClaim_StillReported covers #1620 AC3: two plan
// files for the same non-zero ticket are still an ambiguity hold with the
// unchanged `claimed by N plan files` line, with a `done/` directory present.
func TestReadPlans_RealDuplicateClaim_StillReported(t *testing.T) {
	dir := t.TempDir()
	mkPlansSubdir(t, dir, "done")
	plan := "---\nticketId: 42\nstatus: planned\n---\nbody\n"
	writePlan(t, dir, "42-a.md", plan)
	writePlan(t, dir, "42-b.md", plan)

	var buf strings.Builder
	scan, err := ReadPlans("o/r", dir, nil, &buf)
	if err != nil {
		t.Fatalf("ReadPlans returned unexpected error: %v", err)
	}
	logged := buf.String()

	if got := scan.Probes[planKey("o/r", 42)]; got != PlanProbeAmbiguous {
		t.Errorf("PlanProbes[42] = %q, want PlanProbeAmbiguous", got)
	}
	want := "ticket 42 claimed by 2 plan files: " + filepath.Join(dir, ".plans", "42-a.md") + ", " + filepath.Join(dir, ".plans", "42-b.md")
	if !strings.Contains(logged, want) {
		t.Errorf("want duplicate-claim line %q, got %q", want, logged)
	}
	assertNoTicketZeroClaim(t, scan, logged)
}

// TestReadPlans_ValidPlanNextToDoneDirectory_StillMatched is the #1620
// regression guard: a healthy plan beside a `done/` directory is still matched
// to its ticket, with a healthy probe.
func TestReadPlans_ValidPlanNextToDoneDirectory_StillMatched(t *testing.T) {
	dir := t.TempDir()
	mkPlansSubdir(t, dir, "done")
	writePlan(t, dir, "42-good.md", "---\nticketId: 42\nstatus: planned\n---\nbody\n")

	var buf strings.Builder
	scan, err := ReadPlans("o/r", dir, func(sha string, paths []string) (int, error) { return 0, nil }, &buf)
	if err != nil {
		t.Fatalf("ReadPlans returned unexpected error: %v", err)
	}
	if len(scan.Plans) != 1 || scan.Plans[0].TicketID != 42 {
		t.Fatalf("want the healthy plan matched to ticket 42, got %+v", scan.Plans)
	}
	if got := scan.Probes[planKey("o/r", 42)]; got != PlanProbeOk {
		t.Errorf("PlanProbes[42] = %q, want PlanProbeOk", got)
	}
	assertNoTicketZeroClaim(t, scan, buf.String())
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// gitTest runs a git command in dir with a pinned identity, failing the test on
// error and returning trimmed stdout.
func gitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@test",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@test",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// commitFile makes one commit touching a single file under dir.
func commitFile(t *testing.T, dir, rel, msg string) {
	t.Helper()
	path := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(msg), 0o644); err != nil {
		t.Fatal(err)
	}
	gitTest(t, dir, "add", rel)
	gitTest(t, dir, "commit", "-m", msg)
}

// TestGitCommitsBehindPathAware exercises planfile.CommitsBehind (via
// ReadPlans' default commitsBehind wiring) against a real temporary repo:
// with paths it counts only commits touching those paths; without paths it
// keeps the whole-repo count. The path-scoping behavior itself is unit
// tested at its new home (internal/planfile/frontmatter_test.go); this test
// stays here as dispatch's own regression guard that ReadPlans' default
// wiring still calls through to it correctly.
func TestGitCommitsBehindPathAware(t *testing.T) {
	dir := t.TempDir()
	gitTest(t, dir, "init")
	commitFile(t, dir, "base.txt", "base")
	sha := gitTest(t, dir, "rev-parse", "HEAD")
	commitFile(t, dir, "watch/main.go", "watch change")
	commitFile(t, dir, "flow/skill.md", "flow change one")
	commitFile(t, dir, "flow/other.md", "flow change two")

	if got, err := planfile.CommitsBehind(dir, sha, nil); err != nil || got != 3 {
		t.Errorf("whole-repo count = %d, err = %v, want 3, nil", got, err)
	}
	if got, err := planfile.CommitsBehind(dir, sha, []string{"watch"}); err != nil || got != 1 {
		t.Errorf("watch-scoped count = %d, err = %v, want 1, nil", got, err)
	}
	if got, err := planfile.CommitsBehind(dir, sha, []string{"flow"}); err != nil || got != 2 {
		t.Errorf("flow-scoped count = %d, err = %v, want 2, nil", got, err)
	}
	if got, err := planfile.CommitsBehind(dir, sha, []string{"untouched"}); err != nil || got != 0 {
		t.Errorf("untouched-path count = %d, err = %v, want 0, nil", got, err)
	}
	if got, err := planfile.CommitsBehind(dir, sha, []string{"watch", "flow"}); err != nil || got != 3 {
		t.Errorf("multi-path count = %d, err = %v, want 3, nil", got, err)
	}
}

// -- #732: probeStage (the collector's persisted-stage classifier) ---------

// writeStateFile writes a raw pipeline state file at
// <dir>/.cenci/pipeline/<number>.json, driving probeStage directly against a
// real on-disk file rather than through gh.
func writeStateFile(t *testing.T, dir string, number int, content string) {
	t.Helper()
	pipelineDir := filepath.Join(dir, ".cenci", "pipeline")
	if err := os.MkdirAll(pipelineDir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(pipelineDir, strconv.Itoa(number)+".json")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fifoDeadline is how long a state-file read may take on a FIFO before the test
// calls it blocked: the open must be non-blocking.
const fifoDeadline = 5 * time.Second

// plantStateFifo creates a FIFO with no writer where ticket number's state file
// belongs. Its cleanup opens (and closes) a writer, so a read that wrongly
// blocked in open(2) is released instead of leaking a stuck goroutine.
func plantStateFifo(t *testing.T, dir string, number int) {
	t.Helper()
	pipelineDir := filepath.Join(dir, ".cenci", "pipeline")
	if err := os.MkdirAll(pipelineDir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(pipelineDir, strconv.Itoa(number)+".json")
	exectest.MakeFIFO(t, path)
}

// returnsWithin runs fn and fails the test when it has not returned within d.
func returnsWithin(t *testing.T, d time.Duration, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("call did not return within %v: it is blocked on the state file", d)
	}
}

// TestProbeStage_PresentKnownStage covers the AC's "readable, known stage"
// case: the persisted stage is recorded verbatim and classified Present.
func TestProbeStage_PresentKnownStage(t *testing.T) {
	dir := t.TempDir()
	writeStateFile(t, dir, 42, `{"schemaVersion":2,"id":"42","stage":"plan_approved"}`)

	stage, probe := probeStage(dir, 42)
	if stage != "plan_approved" || probe != StageProbePresent {
		t.Errorf(`probeStage = (%q, %q), want ("plan_approved", StageProbePresent)`, stage, probe)
	}
}

// TestProbeStage_FileAbsent_MapsToAbsent covers the AC's "no state file"
// case: GetArtifacts returns StageNew with a nil error, and that must map to
// StageProbeAbsent -- the deliberate permissive exception, since
// .cenci/pipeline/ is gitignored and "no pipeline run here" is the normal
// case that must not block dispatch.
func TestProbeStage_FileAbsent_MapsToAbsent(t *testing.T) {
	dir := t.TempDir()

	stage, probe := probeStage(dir, 42)
	if stage != "new" || probe != StageProbeAbsent {
		t.Errorf(`probeStage(missing file) = (%q, %q), want ("new", StageProbeAbsent)`, stage, probe)
	}
}

// TestProbeStage_LiteralNewStage_MapsToAbsent covers the AC's "a persisted
// stage that is literally new also maps to StageProbeAbsent" case: a state
// file that genuinely exists but records stage "new" must be
// indistinguishable from no state file at all.
func TestProbeStage_LiteralNewStage_MapsToAbsent(t *testing.T) {
	dir := t.TempDir()
	writeStateFile(t, dir, 42, `{"schemaVersion":2,"id":"42","stage":"new"}`)

	stage, probe := probeStage(dir, 42)
	if stage != "new" || probe != StageProbeAbsent {
		t.Errorf(`probeStage(stage="new") = (%q, %q), want ("new", StageProbeAbsent)`, stage, probe)
	}
}

// TestProbeStage_CorruptJSON_MapsToError covers the "unreadable/undecodable"
// half of the AC's default-deny case: a state file that fails to decode
// must classify StageProbeError, not be silently treated as absent.
func TestProbeStage_CorruptJSON_MapsToError(t *testing.T) {
	dir := t.TempDir()
	writeStateFile(t, dir, 42, `{not valid json`)

	stage, probe := probeStage(dir, 42)
	if stage != "" || probe != StageProbeError {
		t.Errorf(`probeStage(corrupt json) = (%q, %q), want ("", StageProbeError)`, stage, probe)
	}
}

// TestProbeStage_UnknownStageString_MapsToErrorWithStageRecorded covers the
// AC's "a stage value not registered in pipeline's stage order" case: the
// offending value must still be recorded verbatim (for logging) even though
// the probe classifies it as an error.
func TestProbeStage_UnknownStageString_MapsToErrorWithStageRecorded(t *testing.T) {
	dir := t.TempDir()
	writeStateFile(t, dir, 42, `{"schemaVersion":2,"id":"42","stage":"bogus"}`)

	stage, probe := probeStage(dir, 42)
	if stage != "bogus" || probe != StageProbeError {
		t.Errorf(`probeStage(unknown stage "bogus") = (%q, %q), want ("bogus", StageProbeError)`, stage, probe)
	}
}

// TestProbeStage_EmptyStageField_MapsToError covers a state file with the
// stage field absent/empty: it decodes successfully but is not a known
// stage, so it must classify StageProbeError, not Absent (only a genuinely
// missing file or an explicit stage:"new" get the permissive Absent
// classification).
func TestProbeStage_EmptyStageField_MapsToError(t *testing.T) {
	dir := t.TempDir()
	writeStateFile(t, dir, 42, `{"schemaVersion":2,"id":"42"}`)

	stage, probe := probeStage(dir, 42)
	if stage != "" || probe != StageProbeError {
		t.Errorf(`probeStage(empty/absent stage field) = (%q, %q), want ("", StageProbeError)`, stage, probe)
	}
}

// TestProbeStage_EmptyDir_NeverProbes_NoCwdRelativeRead covers the AC's
// "when rc.Dir is empty, the collector does not probe" requirement: dir=="""
// must never let pipeline.GetArtifacts fall back to resolving a repo root
// from the process cwd, which would read an unrelated repo's state. Proven
// by chdir'ing into a real repo dir that DOES have a finalized state at
// ticket 42, and asserting probeStage("", 42) still reports Absent rather
// than leaking that cwd-relative state in.
func TestProbeStage_EmptyDir_NeverProbes_NoCwdRelativeRead(t *testing.T) {
	repoDir := t.TempDir()
	writeStateFile(t, repoDir, 42, `{"schemaVersion":2,"id":"42","stage":"finalized"}`)

	origWd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(repoDir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWd) })

	stage, probe := probeStage("", 42)
	if stage != "" || probe != StageProbeAbsent {
		t.Errorf(`probeStage("", 42) with cwd containing a finalized state = (%q, %q), want ("", StageProbeAbsent) -- dir="" must never probe`, stage, probe)
	}
}

// -- #1292 AC14: the collector carries the recorded launch ------------------

// TestProbeStageState_CarriesRecordedLaunch covers AC14: the recorded launch
// triple comes from the same state-file read the stage classification uses,
// verbatim (re-validation is the probe's job, AC12), and is empty whenever that
// read produced no usable state.
func TestProbeStageState_CarriesRecordedLaunch(t *testing.T) {
	tests := []struct {
		name    string
		content string // "" = no state file at all
		// setup, when set, plants the state file itself (content is then unused),
		// for hostile files a plain write cannot make.
		setup      func(t *testing.T, dir string)
		wantStage  string
		wantProbe  StageProbe
		wantLaunch RecordedLaunch
	}{
		{
			name:       "full triple",
			content:    `{"schemaVersion":2,"id":"42","stage":"plan_approved","session":{"runId":"r1","launchId":"` + testLaunchID + `","container":"` + testLaunchContainer + `","runtime":"` + testLaunchRuntime + `"}}`,
			wantStage:  "plan_approved",
			wantProbe:  StageProbePresent,
			wantLaunch: testLaunch,
		},
		{
			name:       "partial triple is carried raw, not judged here",
			content:    `{"schemaVersion":2,"id":"42","stage":"plan_approved","session":{"launchId":"` + testLaunchID + `"}}`,
			wantStage:  "plan_approved",
			wantProbe:  StageProbePresent,
			wantLaunch: RecordedLaunch{ID: testLaunchID},
		},
		{
			name:       "malformed values are carried raw, not judged here",
			content:    `{"schemaVersion":2,"id":"42","stage":"plan_approved","session":{"launchId":"x","container":"; rm -rf","runtime":"sh"}}`,
			wantStage:  "plan_approved",
			wantProbe:  StageProbePresent,
			wantLaunch: RecordedLaunch{ID: "x", Container: "; rm -rf", Runtime: "sh"},
		},
		{
			name:      "session without launch keys",
			content:   `{"schemaVersion":2,"id":"42","stage":"plan_approved","session":{"runId":"r1"}}`,
			wantStage: "plan_approved",
			wantProbe: StageProbePresent,
		},
		{
			name:      "no session at all",
			content:   `{"schemaVersion":2,"id":"42","stage":"plan_approved"}`,
			wantStage: "plan_approved",
			wantProbe: StageProbePresent,
		},
		{
			name:      "no state file",
			wantStage: "new",
			wantProbe: StageProbeAbsent,
		},
		{
			name:      "unreadable state file yields no launch and StageProbeError",
			content:   `{not valid json`,
			wantStage: "",
			wantProbe: StageProbeError,
		},
		{
			name:      "bogus stage with a triple yields no launch and StageProbeError",
			content:   `{"schemaVersion":2,"id":"42","stage":"bogus","session":{"launchId":"` + testLaunchID + `","container":"` + testLaunchContainer + `","runtime":"` + testLaunchRuntime + `"}}`,
			wantStage: "bogus",
			wantProbe: StageProbeError,
		},
		{
			name:      "absent stage with a triple yields no launch and StageProbeError",
			content:   `{"schemaVersion":2,"id":"42","session":{"launchId":"` + testLaunchID + `","container":"` + testLaunchContainer + `","runtime":"` + testLaunchRuntime + `"}}`,
			wantStage: "",
			wantProbe: StageProbeError,
		},
		{
			// Valid JSON with a valid triple, padded one byte past the 1 MiB read
			// cap: without the cap this would read as a present stage with a launch.
			name: "state file one byte over the read cap yields no launch and StageProbeError",
			setup: func(t *testing.T, dir string) {
				body := `{"schemaVersion":2,"id":"42","stage":"plan_approved","session":{"launchId":"` + testLaunchID + `","container":"` + testLaunchContainer + `","runtime":"` + testLaunchRuntime + `"}}`
				writeStateFile(t, dir, 42, body+strings.Repeat(" ", 1<<20+1-len(body)))
			},
			wantStage: "",
			wantProbe: StageProbeError,
		},
		{
			name:      "FIFO state file yields no launch and StageProbeError without blocking",
			setup:     func(t *testing.T, dir string) { plantStateFifo(t, dir, 42) },
			wantStage: "",
			wantProbe: StageProbeError,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			switch {
			case tt.setup != nil:
				tt.setup(t, dir)
			case tt.content != "":
				writeStateFile(t, dir, 42, tt.content)
			}
			var got stageRead
			returnsWithin(t, fifoDeadline, func() { got = probeStageState(dir, 42) })
			if got.Stage != tt.wantStage || got.Probe != tt.wantProbe {
				t.Errorf("probeStageState = (%q, %q), want (%q, %q)", got.Stage, got.Probe, tt.wantStage, tt.wantProbe)
			}
			if got.Launch != tt.wantLaunch {
				t.Errorf("launch = %+v, want %+v", got.Launch, tt.wantLaunch)
			}
		})
	}
}

// TestCollectRepoTickets_FillsLaunchFromStateFile pins the production wiring:
// the Ticket the collector returns carries the launch recorded in its repo
// dir's state file, and a ticket without a state file carries none.
func TestCollectRepoTickets_FillsLaunchFromStateFile(t *testing.T) {
	installFakeGHOnPath(t, twoIssuesFakeGHScript)
	dir := t.TempDir()
	writeStateFile(t, dir, 10, `{"schemaVersion":2,"id":"10","stage":"plan_approved","session":{"launchId":"`+testLaunchID+`","container":"`+testLaunchContainer+`","runtime":"`+testLaunchRuntime+`"}}`)

	tickets, err := collectRepoTickets(RepoConfig{Repo: "o/r", Dir: dir}, MainSyncSkipped, true, io.Discard, fetchRepo)
	if err != nil {
		t.Fatalf("collectRepoTickets: %v", err)
	}
	byNumber := map[int]Ticket{}
	for _, tk := range tickets {
		byNumber[tk.Number] = tk
	}
	if got := byNumber[10].Launch; got != testLaunch {
		t.Errorf("#10 Launch = %+v, want %+v", got, testLaunch)
	}
	if got := byNumber[11].Launch; got != (RecordedLaunch{}) {
		t.Errorf("#11 Launch = %+v, want none (no state file)", got)
	}
}

// -- #1464: plan-authorization record and plan fingerprint -------------------

// seedPlanAuthorization writes the state file of a ticket whose plan was
// recorded `kind`, bound to the PlanFingerprint of the one plan file on disk
// (which must already be written). The record is written directly: the pipeline
// records an autonomous kind only for an eligible plan (#1846), and these
// collector and admission fixtures are about the record, not the verdict.
func seedPlanAuthorization(t *testing.T, repoDir string, number int, kind pipeline.AuthorizationKind) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(repoDir, ".plans", fmt.Sprintf("%d-*.md", number)))
	if err != nil || len(matches) != 1 {
		t.Fatalf("seeding %s authorization for #%d: plan files %v (%v), want one", kind, number, matches, err)
	}
	writeStateFile(t, repoDir, number, fmt.Sprintf(
		`{"schemaVersion":2,"id":"%d","stage":"waiting_for_plan_approval","authorization":{"kind":"%s","planSha256":"%s","recordedAt":"2026-11-08T12:00:00Z"}}`,
		number, kind, pipeline.PlanFingerprint(string(chainReadFile(t, matches[0])))))
}

// writeAuthorizedPlan is writePlan for a plan an unattended session approved:
// it writes .plans/<name> and seeds a `lean` authorization for it
// (seedPlanAuthorization), so an on-disk RunOnce fixture passes the admission
// hold exactly as a real lean-approved plan does.
// name must start with the ticket number ("42-x.md").
func writeAuthorizedPlan(t *testing.T, dir, name, content string) {
	t.Helper()
	writePlan(t, dir, name, content)
	prefix, _, _ := strings.Cut(name, "-")
	number, err := strconv.Atoi(prefix)
	if err != nil {
		t.Fatalf("writeAuthorizedPlan: plan name %q has no ticket-number prefix", name)
	}
	seedPlanAuthorization(t, dir, number, pipeline.AuthorizationLean)
}

// TestProbeStageState_AuthorizationClasses: the collector classifies the
// record from the same state-file read as the stage, default-deny.
func TestProbeStageState_AuthorizationClasses(t *testing.T) {
	record := func(kind, sha, source string) string {
		src := ""
		if source != "" {
			src = `,"source":"` + source + `"`
		}
		return `{"schemaVersion":2,"id":"42","stage":"waiting_for_plan_approval","authorization":{"kind":"` + kind + `","planSha256":"` + sha + `","recordedAt":"2026-11-08T12:00:00Z"` + src + `}}`
	}
	tests := []struct {
		name      string
		content   string // "" = no state file
		wantProbe AuthorizationProbe
		wantKind  pipeline.AuthorizationKind
	}{
		{"no state file", "", AuthorizationProbeAbsent, ""},
		{"state without a record", `{"schemaVersion":2,"id":"42","stage":"prepared"}`, AuthorizationProbeAbsent, ""},
		{"held record", record("held", testPlanSha, ""), AuthorizationProbeRecorded, pipeline.AuthorizationHeld},
		{"lean record", record("lean", testPlanSha, ""), AuthorizationProbeRecorded, pipeline.AuthorizationLean},
		{"human record", record("human", testPlanSha, "cli"), AuthorizationProbeRecorded, pipeline.AuthorizationHuman},
		{"undecodable record", `{"schemaVersion":2,"id":"42","stage":"prepared","authorization":"yes"}`, AuthorizationProbeUnreadable, ""},
		{"unknown kind", record("root", testPlanSha, ""), AuthorizationProbeUnreadable, ""},
		{"malformed planSha256", record("lean", "ABC", ""), AuthorizationProbeUnreadable, ""},
		{"undecodable state file", `{not json`, AuthorizationProbeUnreadable, ""},
		{"unknown stage", `{"schemaVersion":2,"id":"42","stage":"bogus","authorization":{"kind":"lean","planSha256":"` + testPlanSha + `","recordedAt":"2026-11-08T12:00:00Z"}}`, AuthorizationProbeUnreadable, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if tt.content != "" {
				writeStateFile(t, dir, 42, tt.content)
			}
			got := probeStageState(dir, 42)
			if got.AuthorizationProbe != tt.wantProbe || got.Authorization.Kind != tt.wantKind {
				t.Errorf("authorization = (%q, kind %q), want (%q, kind %q)", got.AuthorizationProbe, got.Authorization.Kind, tt.wantProbe, tt.wantKind)
			}
			if tt.wantProbe == AuthorizationProbeRecorded && got.Authorization.PlanSHA256 != testPlanSha {
				t.Errorf("planSha256 = %q, want %q", got.Authorization.PlanSHA256, testPlanSha)
			}
		})
	}
}

// TestReadPlans_Sha256MatchesPipelineRecord: Plan.Sha256 is the fingerprint of
// the plan file's exact bytes, and the collector reads back the record the real
// pipeline engine wrote for that same file -- both sides hash the same bytes.
// A `held` request, which is recorded as passed, keeps the real engine here.
func TestReadPlans_Sha256MatchesPipelineRecord(t *testing.T) {
	dir := t.TempDir()
	content := "---\nticketId: 42\nstatus: planned\n---\nbody\n"
	writePlan(t, dir, "42-x.md", content)
	writeStateFile(t, dir, 42, `{"schemaVersion":2,"id":"42","stage":"prepared"}`)
	if _, err := pipeline.Run(pipeline.Opts{Stage: "plan", ID: "42", Authorization: string(pipeline.AuthorizationHeld), RepoRoot: dir}); err != nil {
		t.Fatalf("pipeline plan --authorization held: %v", err)
	}

	scan, err := ReadPlans("o/r", dir, nil, io.Discard)
	if err != nil {
		t.Fatalf("ReadPlans: %v", err)
	}
	if len(scan.Plans) != 1 {
		t.Fatalf("plans = %+v, want one", scan.Plans)
	}
	if got, want := scan.Plans[0].Sha256, pipeline.PlanFingerprint(content); got != want {
		t.Errorf("Plan.Sha256 = %q, want %q (SHA-256 of the file's bytes)", got, want)
	}
	read := probeStageState(dir, 42)
	if read.AuthorizationProbe != AuthorizationProbeRecorded || read.Authorization.Kind != pipeline.AuthorizationHeld {
		t.Fatalf("authorization = (%q, %q), want a recorded held record", read.AuthorizationProbe, read.Authorization.Kind)
	}
	if read.Authorization.PlanSHA256 != scan.Plans[0].Sha256 {
		t.Errorf("record hash %q != Plan.Sha256 %q", read.Authorization.PlanSHA256, scan.Plans[0].Sha256)
	}
}

// TestDetectRepoIdentity_HungGitIsBounded (#1846): the planning policy read
// detects the repo identity inside the pipeline state lock, so a git that never
// answers must end at the resolver's bound.
func TestDetectRepoIdentity_HungGitIsBounded(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	installGitShim(t, `case " $* " in *" get-url "*) exec sleep 8;; esac`)
	prev := sensitiveExemptTimeout
	sensitiveExemptTimeout = 300 * time.Millisecond
	t.Cleanup(func() { sensitiveExemptTimeout = prev })

	start := time.Now()
	_, err := DetectRepoIdentity(dir)
	if elapsed := time.Since(start); err == nil || elapsed > 5*time.Second {
		t.Fatalf("err = %v after %v, want a failure within the 300ms bound", err, elapsed)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want it to carry context.DeadlineExceeded", err)
	}
}

// TestCollectRepoTickets_FillsBranchFromStateFile (#1469): the collected Ticket
// carries the pipeline branch recorded in its state file, from the same read as
// the stage; a ticket with no state, or a state with no branch, carries none.
func TestCollectRepoTickets_FillsBranchFromStateFile(t *testing.T) {
	installFakeGHOnPath(t, twoIssuesFakeGHScript)
	dir := t.TempDir()
	writeStateFile(t, dir, 10, `{"schemaVersion":2,"id":"10","stage":"prepared","branch":"feature/ten"}`)

	tickets, err := collectRepoTickets(RepoConfig{Repo: "o/r", Dir: dir}, MainSyncSkipped, true, io.Discard, fetchRepo)
	if err != nil {
		t.Fatalf("collectRepoTickets: %v", err)
	}
	byNumber := map[int]Ticket{}
	for _, tk := range tickets {
		byNumber[tk.Number] = tk
	}
	if got := byNumber[10].Branch; got != "feature/ten" {
		t.Errorf("#10 Branch = %q, want %q", got, "feature/ten")
	}
	if got := byNumber[11].Branch; got != "" {
		t.Errorf("#11 Branch = %q, want none (no state file)", got)
	}
}

func TestProbeStageState_ReadsBranchOnlyFromAReadableState(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{"recorded branch", `{"schemaVersion":2,"id":"42","stage":"prepared","branch":"fix/x"}`, "fix/x"},
		{"no branch recorded", `{"schemaVersion":2,"id":"42","stage":"prepared"}`, ""},
		{"unknown stage carries none", `{"schemaVersion":2,"id":"42","stage":"bogus","branch":"fix/x"}`, ""},
		{"undecodable state carries none", `{not json`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			writeStateFile(t, dir, 42, tt.content)
			if got := probeStageState(dir, 42).Branch; got != tt.want {
				t.Errorf("Branch = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestCollectRepoTickets_FillsAuthorizationFromStateFile pins the production
// wiring: the collected Ticket carries the record and its probe.
func TestCollectRepoTickets_FillsAuthorizationFromStateFile(t *testing.T) {
	installFakeGHOnPath(t, twoIssuesFakeGHScript)
	dir := t.TempDir()
	writeStateFile(t, dir, 10, `{"schemaVersion":2,"id":"10","stage":"waiting_for_plan_approval","authorization":{"kind":"held","planSha256":"`+testPlanSha+`","recordedAt":"2026-11-08T12:00:00Z"}}`)

	tickets, err := collectRepoTickets(RepoConfig{Repo: "o/r", Dir: dir}, MainSyncSkipped, true, io.Discard, fetchRepo)
	if err != nil {
		t.Fatalf("collectRepoTickets: %v", err)
	}
	byNumber := map[int]Ticket{}
	for _, tk := range tickets {
		byNumber[tk.Number] = tk
	}
	if got := byNumber[10]; got.AuthorizationProbe != AuthorizationProbeRecorded || got.Authorization.Kind != pipeline.AuthorizationHeld || got.Authorization.PlanSHA256 != testPlanSha {
		t.Errorf("#10 authorization = (%q, %+v), want a recorded held record", got.AuthorizationProbe, got.Authorization)
	}
	if got := byNumber[11]; got.AuthorizationProbe != AuthorizationProbeAbsent {
		t.Errorf("#11 AuthorizationProbe = %q, want absent (no state file)", got.AuthorizationProbe)
	}
}

// -- #825: Depends on #N dependency gate, collector stamping -----------------

// TestCollectRepoTickets_DependsOnResolvesViaOpenSet covers plan test 26:
// issue #10's body declares "Depends on #11", and #11 is itself present in
// the pass's own collected open-issue set -- the resolver's open-set fast
// path must classify it DependencyStateOpen.
func TestCollectRepoTickets_DependsOnResolvesViaOpenSet(t *testing.T) {
	installFakeGH(t, `
case "$1 $2" in
  "issue list") printf '[{"number":10,"title":"First","body":"Depends on #11"},{"number":11,"title":"Second","body":""}]' ;;
  "api graphql") printf '`+emptyOpenPRPageJSON+`' ;;
  *) exit 1 ;;
esac
`)

	tickets, err := collectRepoTickets(RepoConfig{Repo: "o/r"}, MainSyncSkipped, true, io.Discard, fetchRepo)
	if err != nil {
		t.Fatalf("collectRepoTickets returned unexpected error: %v", err)
	}
	if len(tickets) != 2 {
		t.Fatalf("got %d tickets, want 2: %+v", len(tickets), tickets)
	}

	var ten *Ticket
	for i := range tickets {
		if tickets[i].Number == 10 {
			ten = &tickets[i]
		}
	}
	if ten == nil {
		t.Fatalf("ticket #10 not found: %+v", tickets)
	}
	if !equalInts(ten.DependsOn, []int{11}) {
		t.Errorf("ticket #10 DependsOn = %v, want [11]", ten.DependsOn)
	}
	if got := ten.DependencyStates[11]; got != DependencyStateOpen {
		t.Errorf("ticket #10 DependencyStates[11] = %q, want DependencyStateOpen", got)
	}
}

// TestCollectRepoTickets_DependsOnOutsideWindowResolvesViaGhIssueView covers
// plan test 27: a body dependency on an issue absent from the pass's open
// set is resolved via the gh issue view fallback, reporting CLOSED.
func TestCollectRepoTickets_DependsOnOutsideWindowResolvesViaGhIssueView(t *testing.T) {
	installFakeGH(t, `
case "$1 $2" in
  "issue list") printf '[{"number":10,"title":"First","body":"Depends on #99"}]' ;;
  "api graphql") printf '`+emptyOpenPRPageJSON+`' ;;
  "issue view") printf '{"number":99,"state":"CLOSED"}' ;;
  *) exit 1 ;;
esac
`)

	tickets, err := collectRepoTickets(RepoConfig{Repo: "o/r"}, MainSyncSkipped, true, io.Discard, fetchRepo)
	if err != nil {
		t.Fatalf("collectRepoTickets returned unexpected error: %v", err)
	}
	if len(tickets) != 1 {
		t.Fatalf("got %d tickets, want 1: %+v", len(tickets), tickets)
	}
	if !equalInts(tickets[0].DependsOn, []int{99}) {
		t.Errorf("DependsOn = %v, want [99]", tickets[0].DependsOn)
	}
	if got := tickets[0].DependencyStates[99]; got != DependencyStateClosed {
		t.Errorf("DependencyStates[99] = %q, want DependencyStateClosed", got)
	}
}

// TestCollectRepoTickets_NoDependencyLineLeavesFieldsNil covers plan test 28:
// an issue whose body has no "Depends on #N" line leaves both new fields
// nil/empty.
func TestCollectRepoTickets_NoDependencyLineLeavesFieldsNil(t *testing.T) {
	installFakeGH(t, `
case "$1 $2" in
  "issue list") printf '[{"number":10,"title":"First","body":"just some prose"}]' ;;
  "api graphql") printf '`+emptyOpenPRPageJSON+`' ;;
  *) exit 1 ;;
esac
`)

	tickets, err := collectRepoTickets(RepoConfig{Repo: "o/r"}, MainSyncSkipped, true, io.Discard, fetchRepo)
	if err != nil {
		t.Fatalf("collectRepoTickets returned unexpected error: %v", err)
	}
	if len(tickets) != 1 {
		t.Fatalf("got %d tickets, want 1: %+v", len(tickets), tickets)
	}
	if len(tickets[0].DependsOn) != 0 {
		t.Errorf("DependsOn = %v, want nil/empty", tickets[0].DependsOn)
	}
	if len(tickets[0].DependencyStates) != 0 {
		t.Errorf("DependencyStates = %v, want nil/empty", tickets[0].DependencyStates)
	}
}

// TestCollectRepoTickets_ResolveDepsFalse_NeverShellsOutToGhIssueView covers
// the #825 review fix #1 regression: with resolveDeps=false (the
// reconciler's call), an issue whose body has a "Depends on #N" line for a
// number outside the pass's own open set must never invoke `gh issue view`
// at all -- parseDependsOn/resolveDependencyStates must be skipped entirely,
// not merely capped -- and DependsOn/DependencyStates must stay nil/empty.
// The fake gh script records a marker file on any "issue view" invocation so
// a regression that resolves dependencies anyway is caught even though it
// would otherwise still produce the same nil/empty fields via the
// (unwanted) call happening to fail.
func TestCollectRepoTickets_ResolveDepsFalse_NeverShellsOutToGhIssueView(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "issue-view.called")
	installFakeGH(t, fmt.Sprintf(`
case "$1 $2" in
  "issue list") printf '[{"number":10,"title":"First","body":"Depends on #99"}]' ;;
  "api graphql") printf '%s' ;;
  "issue view") printf 'x' >> "%s"; printf '{"number":99,"state":"OPEN"}' ;;
  *) exit 1 ;;
esac
`, emptyOpenPRPageJSON, marker))

	tickets, err := collectRepoTickets(RepoConfig{Repo: "o/r"}, MainSyncSkipped, false, io.Discard, fetchRepo)
	if err != nil {
		t.Fatalf("collectRepoTickets returned unexpected error: %v", err)
	}
	if len(tickets) != 1 {
		t.Fatalf("got %d tickets, want 1: %+v", len(tickets), tickets)
	}
	if len(tickets[0].DependsOn) != 0 {
		t.Errorf("DependsOn = %v, want nil/empty (resolveDeps=false must skip parsing entirely)", tickets[0].DependsOn)
	}
	if len(tickets[0].DependencyStates) != 0 {
		t.Errorf("DependencyStates = %v, want nil/empty (resolveDeps=false must skip resolution entirely)", tickets[0].DependencyStates)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("gh issue view was invoked despite resolveDeps=false")
	} else if !os.IsNotExist(err) {
		t.Fatalf("checking marker file: %v", err)
	}
}

// TestCollectTickets_FixtureOmittingBody_LeavesDependencyFieldsNil covers
// plan test 29: a pre-#825 fake-gh fixture that omits body from its issue
// list JSON (twoIssuesFakeGHScript, already used by
// TestCollectTickets_StampsMainSyncFromMap and
// TestCollectTickets_NilMainSyncMapLeavesZeroValue above) must continue to
// produce tickets with nil DependsOn/DependencyStates -- confirming the new
// fields are additive and never break an existing fixture.
func TestCollectTickets_FixtureOmittingBody_LeavesDependencyFieldsNil(t *testing.T) {
	installFakeGHOnPath(t, twoIssuesFakeGHScript)

	tickets, err := CollectTickets([]RepoConfig{{Repo: "o/r"}}, nil, true, io.Discard)
	if err != nil {
		t.Fatalf("CollectTickets returned unexpected error: %v", err)
	}
	if len(tickets) != 2 {
		t.Fatalf("got %d tickets, want 2: %+v", len(tickets), tickets)
	}
	for _, tk := range tickets {
		if len(tk.DependsOn) != 0 {
			t.Errorf("ticket #%d DependsOn = %v, want nil/empty (body omitted from fixture)", tk.Number, tk.DependsOn)
		}
		if len(tk.DependencyStates) != 0 {
			t.Errorf("ticket #%d DependencyStates = %v, want nil/empty (body omitted from fixture)", tk.Number, tk.DependencyStates)
		}
	}
}

// -- #881: collector stamping (Q2 guard) and the Q1 pass-error contract -----

// TestCollectRepoTickets_HealthyOpenPRProbe_StampsCompleteExplicitly covers
// Q2's guard directly: a healthy pass (a single, complete `gh api graphql`
// page) must stamp Ticket.OpenPRProbe = OpenPRProbeComplete explicitly on
// every collected ticket -- proving the happy-path tests can never pass
// merely because OpenPRProbeComplete happens to be the permissive zero
// value (types.go's Q2 rationale: "empty field == complete, mirroring
// StageProbe/MainSync/PlanProbe"). Risk mitigation named directly in the
// plan's Risks section.
func TestCollectRepoTickets_HealthyOpenPRProbe_StampsCompleteExplicitly(t *testing.T) {
	installFakeGHOnPath(t, twoIssuesFakeGHScript)

	tickets, err := collectRepoTickets(RepoConfig{Repo: "o/r"}, MainSyncSkipped, true, io.Discard, fetchRepo)
	if err != nil {
		t.Fatalf("collectRepoTickets returned unexpected error: %v", err)
	}
	if len(tickets) != 2 {
		t.Fatalf("got %d tickets, want 2: %+v", len(tickets), tickets)
	}
	for _, tk := range tickets {
		if tk.OpenPRProbe != OpenPRProbeComplete {
			t.Errorf("ticket #%d OpenPRProbe = %q, want the explicitly-stamped OpenPRProbeComplete", tk.Number, tk.OpenPRProbe)
		}
	}
}

// TestCollectRepoTickets_OpenPRProbeFailure_GatesUniformlyAcrossEveryTicket
// covers AC2's nested-truncation requirement that a repo-wide gate holds
// (a) EVERY ticket in that repo, including one no PR references at all, not
// only the tickets an overflowing PR happens to close (Q5: "gate the whole
// repo as incomplete... not just the affected issues") -- proving the
// collector stamps the SAME non-complete OpenPRProbe value onto every
// ticket in the repo, mirroring MainSync's existing per-repo stamping
// convention (TestCollectTickets_StampsMainSyncFromMap).
func TestCollectRepoTickets_OpenPRProbeFailure_GatesUniformlyAcrossEveryTicket(t *testing.T) {
	installFakeGHOnPath(t, `
case "$1 $2" in
  "issue list") printf '[{"number":10,"title":"First"},{"number":11,"title":"Second, never closed by any PR"}]' ;;
  "api graphql") printf '{"data":{"repository":{"pullRequests":{"totalCount":1,"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[{"number":5,"closingIssuesReferences":{"pageInfo":{"hasNextPage":true},"nodes":[{"number":10}]}}]}}}}' ;;
  *) exit 1 ;;
esac
`)

	tickets, err := collectRepoTickets(RepoConfig{Repo: "o/r"}, MainSyncSkipped, true, io.Discard, fetchRepo)
	if err != nil {
		t.Fatalf("collectRepoTickets returned unexpected error: %v (Q1: must gate, never fail collection)", err)
	}
	if len(tickets) != 2 {
		t.Fatalf("got %d tickets, want 2: %+v", len(tickets), tickets)
	}
	for _, tk := range tickets {
		if tk.OpenPRProbe != OpenPRProbeTruncated {
			t.Errorf("ticket #%d OpenPRProbe = %q, want OpenPRProbeTruncated on EVERY ticket in the repo, including #11 (never referenced by the overflowing PR)", tk.Number, tk.OpenPRProbe)
		}
	}
}

// TestCollectTickets_OpenPRProbeMidPaginationFailure_NeverFailsThePass covers
// the Q1 pass-error contract directly: a repo whose open-PR probe fails
// mid-pagination must yield CollectTickets returning a nil error (never
// joined into the collection-level error dispatch.go's passError renders as
// dispatch_pass_failed), while the log carries one bounded,
// newline-collapsed diagnostic line naming the repo.
func TestCollectTickets_OpenPRProbeMidPaginationFailure_NeverFailsThePass(t *testing.T) {
	dir := t.TempDir()
	countFile := filepath.Join(dir, "count")
	installFakeGHOnPath(t, fmt.Sprintf(`
case "$1 $2" in
  "issue list") printf '[{"number":42,"title":"Fix thing"}]' ;;
  "api graphql")
    n=$(cat %[1]q 2>/dev/null || echo 0)
    n=$((n + 1))
    echo "$n" > %[1]q
    if [ "$n" = "1" ]; then
      printf '{"data":{"repository":{"pullRequests":{"totalCount":150,"pageInfo":{"hasNextPage":true,"endCursor":"c2"},"nodes":[]}}}}'
    else
      echo "boom, rate limited" >&2
      exit 1
    fi
    ;;
  *) exit 1 ;;
esac
`, countFile))

	var buf bytes.Buffer
	tickets, err := CollectTickets([]RepoConfig{{Repo: "o/r"}}, nil, true, &buf)
	if err != nil {
		t.Fatalf("CollectTickets returned unexpected error: %v (Q1: an incomplete open-PR probe must gate, never fail the pass)", err)
	}
	if len(tickets) != 1 {
		t.Fatalf("got %d tickets, want 1: %+v", len(tickets), tickets)
	}
	if tickets[0].OpenPRProbe != OpenPRProbeUnreadable {
		t.Errorf("ticket #%d OpenPRProbe = %q, want OpenPRProbeUnreadable", tickets[0].Number, tickets[0].OpenPRProbe)
	}
	if got := passError(err, nil); got == "dispatch_pass_failed" {
		t.Fatalf("passError(%v, nil) = %q, want it to never render dispatch_pass_failed for a gated (not erroring) open-PR probe", err, got)
	}

	logged := buf.String()
	if !strings.Contains(logged, "o/r") {
		t.Errorf("expected the bounded diagnostic to name the repo, got %q", logged)
	}
	for _, line := range strings.Split(logged, "\n") {
		if got := len(line); got > maxProbeLogDetailBytes+300 {
			t.Errorf("log line not bounded: got %d bytes: %q", got, line)
		}
	}
}

// -- escalation anchor (#849): ReadPlans fills Plan.EscalationNonce/
// EscalationCommentID from the escalationNonce/escalationCommentId
// front-matter keys, validating nonce format (^[0-9a-f]{32}$) and comment-ID
// parse (strconv.ParseInt base 10/64, <= 0 treated as absent); malformed ->
// left at the zero value, never a plan-file drop.

func TestReadPlans_EscalationAnchor_PresentValid_Populated(t *testing.T) {
	dir := t.TempDir()
	writePlan(t, dir, "42-x.md", `---
ticketId: 42
status: awaiting-input
escalationNonce: 0123456789abcdef0123456789abcdef
escalationCommentId: 123456789
---
body
`)

	scan, err := ReadPlans("o/r", dir, func(sha string, paths []string) (int, error) { return 0, nil }, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	plans := scan.Plans
	if len(plans) != 1 {
		t.Fatalf("expected 1 plan, got %d: %+v", len(plans), plans)
	}
	if plans[0].EscalationNonce != "0123456789abcdef0123456789abcdef" {
		t.Errorf("EscalationNonce = %q, want the front-matter nonce", plans[0].EscalationNonce)
	}
	if plans[0].EscalationCommentID != 123456789 {
		t.Errorf("EscalationCommentID = %d, want 123456789", plans[0].EscalationCommentID)
	}
}

// TestReadPlans_EscalationAnchor_Absent_LeftZero is a non-regression
// confirmation (matching the plan's "malformed -> left zero, never a
// plan-file drop" requirement for the absent case too): it is expected to
// PASS already today, since a plan file with neither key present leaves
// both new fields at their zero value with no logic gap to expose. Kept
// for a complete present/absent/malformed table.
func TestReadPlans_EscalationAnchor_Absent_LeftZero(t *testing.T) {
	dir := t.TempDir()
	writePlan(t, dir, "42-x.md", `---
ticketId: 42
status: planned
---
body
`)

	scan, err := ReadPlans("o/r", dir, func(sha string, paths []string) (int, error) { return 0, nil }, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	plans := scan.Plans
	if len(plans) != 1 {
		t.Fatalf("expected 1 plan (never dropped), got %d: %+v", len(plans), plans)
	}
	if plans[0].EscalationNonce != "" {
		t.Errorf("EscalationNonce = %q, want empty (absent from front matter)", plans[0].EscalationNonce)
	}
	if plans[0].EscalationCommentID != 0 {
		t.Errorf("EscalationCommentID = %d, want 0 (absent from front matter)", plans[0].EscalationCommentID)
	}
}

// TestReadPlans_EscalationAnchor_MalformedNonce_LeftZeroNeverDropped covers
// the malformed-nonce half: a nonce not matching ^[0-9a-f]{32}$ must be
// rejected (left at the zero value), and the plan file must still be kept
// (never dropped) -- distinct from planfile.go's PlanMeta echo, which is
// deliberately unvalidated; ReadPlans is a real consumer and must fail
// closed here. Paired with a valid escalationCommentId so this test stays
// red purely on the not-yet-wired nonce validation, not incidentally on the
// ID.
func TestReadPlans_EscalationAnchor_MalformedNonce_LeftZeroNeverDropped(t *testing.T) {
	dir := t.TempDir()
	writePlan(t, dir, "42-x.md", `---
ticketId: 42
status: awaiting-input
escalationNonce: not-hex-and-wrong-length
escalationCommentId: 42
---
body
`)

	scan, err := ReadPlans("o/r", dir, func(sha string, paths []string) (int, error) { return 0, nil }, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	plans := scan.Plans
	if len(plans) != 1 {
		t.Fatalf("expected 1 plan (never dropped despite the malformed nonce), got %d: %+v", len(plans), plans)
	}
	if plans[0].TicketID != 42 {
		t.Errorf("TicketID = %d, want 42 (the rest of the plan must still parse)", plans[0].TicketID)
	}
	if plans[0].EscalationNonce != "" {
		t.Errorf("EscalationNonce = %q, want empty (a malformed nonce must be rejected, not passed through)", plans[0].EscalationNonce)
	}
	if plans[0].EscalationCommentID != 42 {
		t.Errorf("EscalationCommentID = %d, want the paired valid 42", plans[0].EscalationCommentID)
	}
}

// TestReadPlans_EscalationAnchor_MalformedCommentId_LeftZeroNeverDropped
// covers the malformed/non-positive-ID half, table-driven over the
// documented failure modes: a non-numeric value, a negative value, and
// zero must all resolve to the zero value (<= 0 or a parse error is treated
// as absent per the plan's Assumptions), and the plan file must never be
// dropped. Paired with a valid nonce so each case stays red purely on the
// not-yet-wired ID validation, not incidentally on the nonce.
func TestReadPlans_EscalationAnchor_MalformedCommentId_LeftZeroNeverDropped(t *testing.T) {
	cases := []struct {
		name      string
		commentID string
	}{
		{"non-numeric", "not-a-number"},
		{"negative", "-5"},
		{"zero", "0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writePlan(t, dir, "42-x.md", fmt.Sprintf(`---
ticketId: 42
status: awaiting-input
escalationNonce: 0123456789abcdef0123456789abcdef
escalationCommentId: %s
---
body
`, tc.commentID))

			scan, err := ReadPlans("o/r", dir, func(sha string, paths []string) (int, error) { return 0, nil }, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			plans := scan.Plans
			if len(plans) != 1 {
				t.Fatalf("expected 1 plan (never dropped despite the malformed comment ID), got %d: %+v", len(plans), plans)
			}
			if plans[0].EscalationCommentID != 0 {
				t.Errorf("EscalationCommentID = %d, want 0 (%q must resolve to absent)", plans[0].EscalationCommentID, tc.commentID)
			}
			if plans[0].EscalationNonce != "0123456789abcdef0123456789abcdef" {
				t.Errorf("EscalationNonce = %q, want the paired valid nonce", plans[0].EscalationNonce)
			}
		})
	}
}
