package main

// Tests for `cenci dispatch approve <id> [--repo PATH]` (#1464): the exit-code
// contract (0 released or not-held, 1 refusal or runtime failure, 2 usage) and
// every approve edge case. They call dispatchApprove, the verb's exit-code
// returning entry point, directly: routing the `approve` token through
// runDispatch is wired in dispatch_cmd.go, which a different change owns.
//
// Each test pins CENCI_ATTENDED and its origin marker through the pipeline
// package's own constants; the developer sandbox these run in sets
// CENCI_ATTENDED=0 ambiently.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/pipeline"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/run"
)

func approveSetPosture(t *testing.T, attended string) {
	t.Helper()
	t.Setenv(pipeline.AttendedEnv, attended)
	t.Setenv(pipeline.AttendedOriginEnv, "")
}

const approvePlanContent = "---\nslug: add-thing\nticketId: 42\n---\n" +
	"\n## Ticket Details\nsome details\n\n## Implementation Plan\ndo things\n\n## Architectural Context\nsome context\n"

// approveFakeGh puts a fake `gh` first on PATH, so a release never reaches the
// real one, and returns the file each call appends `<cwd>|<args>` to. reply is
// the script's body after that record.
func approveFakeGh(t *testing.T, reply string) (callLog string) {
	t.Helper()
	dir := t.TempDir()
	callLog = filepath.Join(dir, "calls")
	exectest.WriteExecutable(t, filepath.Join(dir, "gh"), "#!/bin/sh\necho \"$(pwd -P)|$*\" >>'"+callLog+"'\n"+reply+"\n")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return callLog
}

// approveRepo returns a repo directory holding one valid plan for ticket 42,
// with a fake `gh` reporting no labels.
func approveRepo(t *testing.T) (repo, planPath string) {
	t.Helper()
	approveFakeGh(t, `echo '{"labels":[]}'`)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	repo = t.TempDir()
	approveGit(t, repo, "init", "-q")
	approveGit(t, repo, "remote", "add", "origin", "https://github.com/acme/widgets.git")
	if err := os.MkdirAll(filepath.Join(repo, ".plans"), 0o755); err != nil {
		t.Fatalf("mkdir .plans: %v", err)
	}
	planPath = filepath.Join(repo, ".plans", "42-add-thing.md")
	if err := os.WriteFile(planPath, []byte(approvePlanContent), 0o644); err != nil {
		t.Fatalf("write plan: %v", err)
	}
	return repo, planPath
}

func approveGit(t *testing.T, repo string, args ...string) {
	t.Helper()
	if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func approveStatePath(repo string) string {
	return filepath.Join(repo, ".cenci", "pipeline", "42.json")
}

// approveSeedState writes a state file for ticket 42 whose authorization
// field is exactly authJSON ("" omits the field).
func approveSeedState(t *testing.T, repo, authJSON string) {
	t.Helper()
	body := `{"schemaVersion":2,"id":"42","stage":"waiting_for_plan_approval","updatedAt":"2026-01-01T00:00:00Z"`
	if authJSON != "" {
		body += `,"authorization":` + authJSON
	}
	body += "}"
	if err := os.MkdirAll(filepath.Dir(approveStatePath(repo)), 0o755); err != nil {
		t.Fatalf("mkdir state dir: %v", err)
	}
	if err := os.WriteFile(approveStatePath(repo), []byte(body), 0o644); err != nil {
		t.Fatalf("write state: %v", err)
	}
}

func approveAuthJSON(kind, hash, source string) string {
	s := `{"kind":"` + kind + `","planSha256":"` + hash + `","recordedAt":"2026-01-02T03:04:05Z"`
	if source != "" {
		s += `,"source":"` + source + `"`
	}
	return s + "}"
}

func approvePlanHash(t *testing.T, planPath string) string {
	t.Helper()
	b, err := os.ReadFile(planPath)
	if err != nil {
		t.Fatalf("read plan: %v", err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func approveRun(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = dispatchApprove(args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func approveReadState(t *testing.T, repo string) []byte {
	t.Helper()
	b, err := os.ReadFile(approveStatePath(repo))
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	return b
}

func approveStateAuth(t *testing.T, repo string) map[string]any {
	t.Helper()
	var s struct {
		Authorization map[string]any `json:"authorization"`
	}
	if err := json.Unmarshal(approveReadState(t, repo), &s); err != nil {
		t.Fatalf("decode state: %v", err)
	}
	return s.Authorization
}

func approveAssertNothingCreated(t *testing.T, repo string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(repo, ".cenci")); !os.IsNotExist(err) {
		t.Errorf(".cenci stat err = %v, want it absent: nothing may be written on a refusal", err)
	}
}

func TestDispatchApprove_UsageErrors_Exit2WithNoSideEffects(t *testing.T) {
	approveSetPosture(t, "1")
	repo, _ := approveRepo(t)
	cases := []struct {
		name string
		args []string
	}{
		{"no id", nil},
		{"only flags", []string{"--repo", repo}},
		{"non-numeric id", []string{"abc", "--repo", repo}},
		{"extra positional", []string{"42", "43", "--repo", repo}},
		{"unknown flag", []string{"42", "--bogus", "--repo", repo}},
		{"--repo without a value", []string{"42", "--repo"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := approveRun(t, tc.args...)
			if code != 2 {
				t.Errorf("exit = %d, want 2", code)
			}
			if !strings.Contains(stderr, "cenci dispatch approve: usage:") {
				t.Errorf("stderr = %q, want the one-line usage hint", stderr)
			}
			if stdout != "" {
				t.Errorf("stdout = %q, want empty", stdout)
			}
			approveAssertNothingCreated(t, repo)
		})
	}
}

func TestDispatchApprove_AttendedReleasesTheExactPlan(t *testing.T) {
	approveSetPosture(t, "1")
	repo, planPath := approveRepo(t)
	hash := approvePlanHash(t, planPath)
	approveSeedState(t, repo, approveAuthJSON("held", hash, ""))

	code, stdout, stderr := approveRun(t, "42", "--repo", repo)
	if code != 0 {
		t.Fatalf("exit = %d, want 0\nstderr: %s", code, stderr)
	}
	if !strings.Contains(stdout, planPath) {
		t.Errorf("stdout = %q, want the approved plan path %q", stdout, planPath)
	}
	if !strings.Contains(stdout, hash[:12]) {
		t.Errorf("stdout = %q, want the first 12 hex characters %q of the plan's SHA-256", stdout, hash[:12])
	}
	if strings.Contains(stdout, hash) {
		t.Errorf("stdout = %q, want only the 12-character prefix, never the full hash", stdout)
	}
	auth := approveStateAuth(t, repo)
	if auth["kind"] != "human" || auth["planSha256"] != hash || auth["source"] != "cli" {
		t.Errorf("authorization = %v, want kind human, planSha256 %s, source cli", auth, hash)
	}
	for k := range auth {
		if k != "kind" && k != "planSha256" && k != "recordedAt" && k != "source" {
			t.Errorf("authorization carries unexpected field %q (no usernames or hostnames are stored)", k)
		}
	}
}

// A hold the engine computed itself (#1846) is released like a caller's one. The
// call carries no attended value or policy source, so it holds.
func TestDispatchApprove_ReleasesAComputedHold(t *testing.T) {
	approveSetPosture(t, "1")
	repo, planPath := approveRepo(t)
	approveSeedState(t, repo, "")
	out, err := pipeline.Run(pipeline.Opts{Stage: "plan", ID: "42", Authorization: "lean", RepoRoot: repo})
	if err != nil || out.Decision != "held" {
		t.Fatalf("plan --authorization lean: decision = %q err = %v, want a computed hold", out.Decision, err)
	}

	code, stdout, stderr := approveRun(t, "42", "--repo", repo)
	if code != 0 {
		t.Fatalf("exit = %d, want 0\nstderr: %s", code, stderr)
	}
	if !strings.Contains(stdout, "hold reason:") || !strings.Contains(stdout, "attended") || !strings.Contains(stdout, "inconclusive") {
		t.Errorf("stdout = %q, want the computed hold reason", stdout)
	}
	if auth := approveStateAuth(t, repo); auth["kind"] != "human" || auth["source"] != "cli" || auth["planSha256"] != approvePlanHash(t, planPath) {
		t.Errorf("authorization = %v, want human bound to the plan", auth)
	}
}

func TestDispatchApprove_ResolvesTheRepoFromTheWorkingDirectory(t *testing.T) {
	approveSetPosture(t, "1")
	repo, planPath := approveRepo(t)
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	t.Chdir(repo)

	code, stdout, stderr := approveRun(t, "42")
	if code != 0 {
		t.Fatalf("exit = %d, want 0\nstderr: %s", code, stderr)
	}
	if !strings.Contains(stdout, ".plans/42-add-thing.md") {
		t.Errorf("stdout = %q, want the plan path", stdout)
	}
	if auth := approveStateAuth(t, repo); auth["kind"] != "human" || auth["planSha256"] != approvePlanHash(t, planPath) {
		t.Errorf("authorization = %v, want human for the plan", auth)
	}
}

func TestDispatchApprove_ChangedPlanIsReleasedAgainByAFreshApproval(t *testing.T) {
	approveSetPosture(t, "1")
	repo, planPath := approveRepo(t)
	approveSeedState(t, repo, approveAuthJSON("held", approvePlanHash(t, planPath), ""))
	if code, _, stderr := approveRun(t, "42", "--repo", repo); code != 0 {
		t.Fatalf("first approve: exit %d\n%s", code, stderr)
	}
	first := approveStateAuth(t, repo)["planSha256"]

	if err := os.WriteFile(planPath, []byte(approvePlanContent+"\nedited\n"), 0o644); err != nil {
		t.Fatalf("edit plan: %v", err)
	}
	newHash := approvePlanHash(t, planPath)
	code, stdout, stderr := approveRun(t, "42", "--repo", repo)
	if code != 0 {
		t.Fatalf("second approve: exit %d\n%s", code, stderr)
	}
	if !strings.Contains(stdout, newHash[:12]) {
		t.Errorf("stdout = %q, want the new hash prefix %q", stdout, newHash[:12])
	}
	if got := approveStateAuth(t, repo)["planSha256"]; got == first || got != newHash {
		t.Errorf("planSha256 = %v, want the new plan hash %s (was %v)", got, newHash, first)
	}
	if !strings.Contains(stdout, "human") {
		t.Errorf("stdout = %q, want the replaced human record named", stdout)
	}
}

func TestDispatchApprove_UnattendedIsRefusedAndLeavesStateByteIdentical(t *testing.T) {
	approveSetPosture(t, "0")
	repo, planPath := approveRepo(t)
	approveSeedState(t, repo, approveAuthJSON("held", approvePlanHash(t, planPath), ""))
	before := approveReadState(t, repo)

	code, stdout, stderr := approveRun(t, "42", "--repo", repo)
	if code != 1 {
		t.Errorf("exit = %d, want 1", code)
	}
	if !strings.Contains(stderr, "attended session") {
		t.Errorf("stderr = %q, want a message saying approval requires an attended session", stderr)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
	if after := approveReadState(t, repo); !bytes.Equal(before, after) {
		t.Errorf("state changed on an unattended approve:\nbefore: %s\nafter:  %s", before, after)
	}
}

func TestDispatchApprove_UnattendedWithNoStateCreatesNothing(t *testing.T) {
	approveSetPosture(t, "0")
	repo, _ := approveRepo(t)
	if code, _, _ := approveRun(t, "42", "--repo", repo); code != 1 {
		t.Errorf("exit = %d, want 1", code)
	}
	approveAssertNothingCreated(t, repo)
}

func TestDispatchApprove_HostConfigSandboxSessionCountsAsAttended(t *testing.T) {
	t.Setenv(pipeline.AttendedEnv, "0")
	t.Setenv(pipeline.AttendedOriginEnv, pipeline.AttendedOriginHostConfig)
	repo, planPath := approveRepo(t)
	approveSeedState(t, repo, approveAuthJSON("held", approvePlanHash(t, planPath), ""))

	if code, _, stderr := approveRun(t, "42", "--repo", repo); code != 0 {
		t.Fatalf("exit = %d, want 0 for a human `cenci open` sandbox session\n%s", code, stderr)
	}
}

func TestDispatchApprove_NotHeldKinds_PrintTheNoticeAndLeaveStateByteIdentical(t *testing.T) {
	approveSetPosture(t, "1")
	for _, kind := range []string{"lean", "trivial", "lean-resumed", "lean-decided", "human"} {
		t.Run(kind, func(t *testing.T) {
			repo, planPath := approveRepo(t)
			source := ""
			if kind == "human" {
				source = "cli"
			}
			approveSeedState(t, repo, approveAuthJSON(kind, approvePlanHash(t, planPath), source))
			before := approveReadState(t, repo)

			code, stdout, stderr := approveRun(t, "42", "--repo", repo)
			if code != 0 {
				t.Fatalf("exit = %d, want 0\nstderr: %s", code, stderr)
			}
			if want := "#42 is not awaiting human review (" + kind + ")\n"; stdout != want {
				t.Errorf("stdout = %q, want exactly %q", stdout, want)
			}
			if after := approveReadState(t, repo); !bytes.Equal(before, after) {
				t.Errorf("state changed for a not-held plan:\nbefore: %s\nafter:  %s", before, after)
			}
		})
	}
}

func TestDispatchApprove_UnreadableRecord_IsOverwrittenAndReportsPathHashAndReplacedKind(t *testing.T) {
	approveSetPosture(t, "1")
	repo, planPath := approveRepo(t)
	hash := approvePlanHash(t, planPath)
	approveSeedState(t, repo, `{"kind":"bogus","planSha256":"nothex"}`)

	code, stdout, stderr := approveRun(t, "42", "--repo", repo)
	if code != 0 {
		t.Fatalf("exit = %d, want 0\nstderr: %s", code, stderr)
	}
	for _, want := range []string{planPath, hash[:12], "bogus"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout = %q, want it to contain %q", stdout, want)
		}
	}
	if auth := approveStateAuth(t, repo); auth["kind"] != "human" || auth["planSha256"] != hash {
		t.Errorf("authorization = %v, want the unreadable record overwritten with human for the plan", auth)
	}
}

// approveHeldWithReason is a held record for hash carrying reasonJSON.
func approveHeldWithReason(hash, reasonJSON string) string {
	return strings.TrimSuffix(approveAuthJSON("held", hash, ""), "}") + `,"reason":` + reasonJSON + "}"
}

// indexOf is strings.Index that fails the test when sub is absent.
func indexOf(t *testing.T, s, sub string) int {
	t.Helper()
	i := strings.Index(s, sub)
	if i < 0 {
		t.Fatalf("output %q does not contain %q", s, sub)
	}
	return i
}

// Releasing a held plan prints why it was held (#1695), before the approval
// line so the reason is read while the decision is made.
func TestDispatchApprove_HeldWithReason_PrintsTheFullReasonBeforeTheApprovalLine(t *testing.T) {
	approveSetPosture(t, "1")
	repo, planPath := approveRepo(t)
	hash := approvePlanHash(t, planPath)
	approveSeedState(t, repo, approveHeldWithReason(hash,
		`[{"code":"sensitive-path","matches":[{"pattern":"*auth*","location":"src/auth/x.go"},{"pattern":"*migrat*","location":"db/migrations/001.sql"}]},`+
			`{"code":"destructive-signal","matches":[{"pattern":"drop table","location":"### Files to Modify"}]},{"code":"open-question"}]`))

	code, stdout, stderr := approveRun(t, "42", "--repo", repo)
	if code != 0 {
		t.Fatalf("exit = %d, want 0\nstderr: %s", code, stderr)
	}
	const wantLine = "hold reason: sensitive-path (src/auth/x.go [*auth*], db/migrations/001.sql [*migrat*]); " +
		"destructive-signal (### Files to Modify [drop table]); open-question\n"
	if !strings.HasPrefix(stdout, wantLine) {
		t.Errorf("stdout = %q, want it to open with %q", stdout, wantLine)
	}
	if indexOf(t, stdout, "hold reason:") > indexOf(t, stdout, "approved #42:") {
		t.Errorf("stdout = %q, want the hold reason before the approved line", stdout)
	}
	if got := approveStateAuth(t, repo); got["kind"] != "human" {
		t.Errorf("authorization = %v, want human", got)
	}
}

func TestDispatchApprove_HeldWithTwentyMatches_PrintsEveryMatchAndTheOmittedCount(t *testing.T) {
	approveSetPosture(t, "1")
	repo, planPath := approveRepo(t)
	var ms []string
	for i := 0; i < 20; i++ {
		ms = append(ms, `{"pattern":"*auth*","location":"src/auth/f`+string(rune('a'+i))+`.go"}`)
	}
	approveSeedState(t, repo, approveHeldWithReason(approvePlanHash(t, planPath),
		`[{"code":"sensitive-path","matches":[`+strings.Join(ms, ",")+`],"omitted":5}]`))

	code, stdout, stderr := approveRun(t, "42", "--repo", repo)
	if code != 0 {
		t.Fatalf("exit = %d, want 0\nstderr: %s", code, stderr)
	}
	for i := 0; i < 20; i++ {
		if want := "src/auth/f" + string(rune('a'+i)) + ".go [*auth*]"; !strings.Contains(stdout, want) {
			t.Errorf("stdout = %q, want stored match %q listed", stdout, want)
		}
	}
	if !strings.Contains(stdout, "+5 omitted") {
		t.Errorf("stdout = %q, want the omitted count", stdout)
	}
}

// A hold written before #1695 has no reason: it is released all the same and
// the line says so.
func TestDispatchApprove_LegacyHeldRecord_PrintsReasonUnrecorded(t *testing.T) {
	approveSetPosture(t, "1")
	repo, planPath := approveRepo(t)
	approveSeedState(t, repo, approveAuthJSON("held", approvePlanHash(t, planPath), ""))

	code, stdout, stderr := approveRun(t, "42", "--repo", repo)
	if code != 0 {
		t.Fatalf("exit = %d, want 0\nstderr: %s", code, stderr)
	}
	if !strings.HasPrefix(stdout, "hold reason: reason unrecorded\napproved #42: ") {
		t.Errorf("stdout = %q, want %q then the approved line", stdout, "hold reason: reason unrecorded")
	}
	if got := approveStateAuth(t, repo); got["kind"] != "human" {
		t.Errorf("authorization = %v, want the legacy hold released as human", got)
	}
}

// Only a readable held record that a release replaces gets a hold reason line.
func TestDispatchApprove_NoHeldRecordReplaced_PrintsNoHoldReasonLine(t *testing.T) {
	approveSetPosture(t, "1")
	otherHash := strings.Repeat("ab", 32)
	cases := []struct {
		name string
		// auth builds the seeded authorization field ("" for none).
		auth         func(hash string) string
		wantReleased bool
		wantOut      string
	}{
		{"lean for the current bytes", func(h string) string { return approveAuthJSON("lean", h, "") }, false, "#42 is not awaiting human review (lean)\n"},
		{"no record", func(string) string { return "" }, true, ""},
		{"lean for other bytes", func(string) string { return approveAuthJSON("lean", otherHash, "") }, true, "replaced authorization record: lean"},
		{"unreadable record", func(string) string { return `{"kind":"bogus","planSha256":"nothex"}` }, true, "replaced authorization record: bogus"},
		{"record that names itself held but is unreadable", func(string) string {
			return `{"kind":"held","planSha256":"nothex","reason":[{"code":"size"}]}`
		}, true, "replaced authorization record: held"},
		{"held record whose reason is malformed", func(h string) string {
			return approveHeldWithReason(h, `[{"code":"not-a-code"}]`)
		}, true, "replaced authorization record: held"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo, planPath := approveRepo(t)
			approveSeedState(t, repo, tc.auth(approvePlanHash(t, planPath)))

			code, stdout, stderr := approveRun(t, "42", "--repo", repo)
			if code != 0 {
				t.Fatalf("exit = %d, want 0\nstderr: %s", code, stderr)
			}
			if strings.Contains(stdout, "hold reason:") {
				t.Errorf("stdout = %q, want no hold reason line", stdout)
			}
			if !tc.wantReleased && stdout != tc.wantOut {
				t.Errorf("stdout = %q, want exactly %q", stdout, tc.wantOut)
			}
			if tc.wantReleased && (!strings.Contains(stdout, "approved #42:") || !strings.Contains(stdout, tc.wantOut)) {
				t.Errorf("stdout = %q, want the approved line and %q", stdout, tc.wantOut)
			}
		})
	}
}

// A released plan on a ticket still at Input Needed relaunches nothing (#2081),
// so the command says an attended re-run is needed.
func TestDispatchApprove_ReleaseOfInputNeededTicket_SaysAttendedRerun(t *testing.T) {
	approveSetPosture(t, "1")
	repo, planPath := approveRepo(t)
	approveSeedState(t, repo, approveAuthJSON("held", approvePlanHash(t, planPath), ""))
	calls := approveFakeGh(t, `echo '{"labels":[{"name":"Planned"},{"name":"Input Needed"}]}'`)

	code, stdout, stderr := approveRun(t, "42", "--repo", repo)
	if code != 0 {
		t.Fatalf("exit = %d, want 0\nstderr: %s", code, stderr)
	}
	const note = "note: #42 carries the Input Needed label, so dispatch will not relaunch it; re-run /cenci:implement 42 attended\n"
	if !strings.Contains(stdout, "approved #42:") || !strings.HasSuffix(stdout, note) {
		t.Errorf("stdout = %q, want the approved line then %q", stdout, note)
	}
	got, err := os.ReadFile(calls)
	if err != nil {
		t.Fatalf("gh was never called: %v", err)
	}
	root, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatalf("resolve repo: %v", err)
	}
	if want := root + "|issue view 42 --repo acme/widgets --json labels\n"; string(got) != want {
		t.Errorf("gh calls = %q, want exactly one %q", got, want)
	}
	if auth := approveStateAuth(t, repo); auth["kind"] != "human" {
		t.Errorf("authorization = %v, want the release unchanged", auth)
	}
}

func TestDispatchApprove_ReleaseWithoutInputNeeded_PrintsNoNote(t *testing.T) {
	approveSetPosture(t, "1")
	repo, _ := approveRepo(t)

	code, stdout, stderr := approveRun(t, "42", "--repo", repo)
	if code != 0 || stderr != "" {
		t.Fatalf("exit = %d stderr = %q, want a clean release", code, stderr)
	}
	if strings.Contains(stdout, "note:") {
		t.Errorf("stdout = %q, want no note", stdout)
	}
}

// An already authorized ticket stuck at Input Needed relaunches nothing either,
// so the not-held answer carries the same note.
func TestDispatchApprove_NotReleasedInputNeededTicket_SaysAttendedRerun(t *testing.T) {
	approveSetPosture(t, "1")
	repo, planPath := approveRepo(t)
	approveSeedState(t, repo, approveAuthJSON("lean", approvePlanHash(t, planPath), ""))
	before := approveReadState(t, repo)
	calls := approveFakeGh(t, `echo '{"labels":[{"name":"Input Needed"}]}'`)

	code, stdout, stderr := approveRun(t, "42", "--repo", repo)
	if code != 0 {
		t.Fatalf("exit = %d, want 0\nstderr: %s", code, stderr)
	}
	const want = "#42 is not awaiting human review (lean)\n" +
		"note: #42 carries the Input Needed label, so dispatch will not relaunch it; re-run /cenci:implement 42 attended\n"
	if stdout != want {
		t.Errorf("stdout = %q, want exactly %q", stdout, want)
	}
	got, err := os.ReadFile(calls)
	if err != nil {
		t.Fatalf("gh was never called: %v", err)
	}
	root, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatalf("resolve repo: %v", err)
	}
	if wantCall := root + "|issue view 42 --repo acme/widgets --json labels\n"; string(got) != wantCall {
		t.Errorf("gh calls = %q, want exactly one %q", got, wantCall)
	}
	if after := approveReadState(t, repo); !bytes.Equal(before, after) {
		t.Errorf("state changed for a not-held plan:\nbefore: %s\nafter:  %s", before, after)
	}
}

// An unreadable label list is not read as "no Input Needed". The release and the
// exit code do not change.
func TestDispatchApprove_ReleaseWithUnreadableLabels_SaysTheyCouldNotBeChecked(t *testing.T) {
	cases := map[string]string{
		"gh fails":         "echo 'HTTP 502' 1>&2\nexit 1",
		"malformed JSON":   `echo 'not json'`,
		"no labels field":  `echo '{}'`,
		"null labels":      `echo '{"labels":null}'`,
		"large NUL output": `head -c 2000000 /dev/zero`,
	}
	for name, reply := range cases {
		t.Run(name, func(t *testing.T) {
			approveSetPosture(t, "1")
			repo, _ := approveRepo(t)
			approveFakeGh(t, reply)

			code, stdout, stderr := approveRun(t, "42", "--repo", repo)
			if code != 0 {
				t.Fatalf("exit = %d, want 0\nstderr: %s", code, stderr)
			}
			const note = "note: could not check the labels of #42; if it carries Input Needed, re-run /cenci:implement 42 attended\n"
			if !strings.Contains(stdout, "approved #42:") || !strings.HasSuffix(stdout, note) {
				t.Errorf("stdout = %q, want the approved line then %q", stdout, note)
			}
			if !strings.Contains(stderr, "cenci dispatch approve: label check failed:") {
				t.Errorf("stderr = %q, want the failure named", stderr)
			}
		})
	}
}

func TestDispatchApprove_PlanFileEdgeCases_Exit1AndWriteNothing(t *testing.T) {
	approveSetPosture(t, "1")

	t.Run("no plan file", func(t *testing.T) {
		repo := t.TempDir()
		code, _, stderr := approveRun(t, "42", "--repo", repo)
		if code != 1 {
			t.Errorf("exit = %d, want 1", code)
		}
		if !strings.Contains(stderr, "no plan file for #42") {
			t.Errorf("stderr = %q, want %q", stderr, "no plan file for #42")
		}
		approveAssertNothingCreated(t, repo)
	})

	t.Run("two plan files name both paths", func(t *testing.T) {
		repo, planPath := approveRepo(t)
		second := filepath.Join(repo, ".plans", "42-add-thing-v2.md")
		if err := os.WriteFile(second, []byte(approvePlanContent), 0o644); err != nil {
			t.Fatalf("write second plan: %v", err)
		}
		code, _, stderr := approveRun(t, "42", "--repo", repo)
		if code != 1 {
			t.Errorf("exit = %d, want 1", code)
		}
		if !strings.Contains(stderr, planPath) || !strings.Contains(stderr, second) {
			t.Errorf("stderr = %q, want both plan paths named", stderr)
		}
		approveAssertNothingCreated(t, repo)
	})

	t.Run("awaiting-input draft", func(t *testing.T) {
		repo, planPath := approveRepo(t)
		draft := strings.Replace(approvePlanContent, "ticketId: 42\n", "ticketId: 42\nstatus: awaiting-input\n", 1)
		if err := os.WriteFile(planPath, []byte(draft), 0o644); err != nil {
			t.Fatalf("write draft: %v", err)
		}
		code, _, stderr := approveRun(t, "42", "--repo", repo)
		if code != 1 {
			t.Errorf("exit = %d, want 1", code)
		}
		for _, want := range []string{"answer the escalation on the ticket", "gate stop", "re-run /cenci:implement 42 attended"} {
			if !strings.Contains(stderr, want) {
				t.Errorf("stderr = %q, want it to contain %q", stderr, want)
			}
		}
		approveAssertNothingCreated(t, repo)
	})
}

// The label read names its repository (#2081): gh must never pick one from
// GH_REPO or a fork's upstream remote, where the same number is another issue.
func TestDispatchApprove_LabelReadNamesTheRepository(t *testing.T) {
	tests := []struct {
		name     string
		enrolled bool
		want     string
	}{
		{name: "the origin of an unenrolled checkout", want: "|issue view 42 --repo acme/widgets --json labels"},
		{name: "the enrolled entry dispatch passes", enrolled: true, want: "|issue view 42 --repo acme/enrolled --json labels"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			approveSetPosture(t, "1")
			repo, _ := approveRepo(t)
			approveGit(t, repo, "remote", "add", "upstream", "https://github.com/other/widgets.git")
			t.Setenv("GH_REPO", "other/widgets")
			if tt.enrolled {
				config := run.DefaultConfigPath()
				if err := os.MkdirAll(filepath.Dir(config), 0o755); err != nil {
					t.Fatalf("mkdir config dir: %v", err)
				}
				body := fmt.Sprintf(`{"dispatch":{"repos":[{"repo":"acme/enrolled","dir":%q}]}}`, repo)
				if err := os.WriteFile(config, []byte(body), 0o600); err != nil {
					t.Fatalf("write config: %v", err)
				}
			}
			calls := approveFakeGh(t, `echo '{"labels":[]}'`)

			if code, _, stderr := approveRun(t, "42", "--repo", repo); code != 0 {
				t.Fatalf("exit = %d, stderr = %q", code, stderr)
			}

			got, err := os.ReadFile(calls)
			if err != nil {
				t.Fatalf("read gh calls: %v", err)
			}
			if !strings.HasSuffix(strings.TrimSpace(string(got)), tt.want) {
				t.Errorf("gh calls = %q, want the argv %q", got, tt.want)
			}
		})
	}
}

func TestDispatchApprove_NoResolvableRepository_ReadsNoLabelsAndSaysSo(t *testing.T) {
	approveSetPosture(t, "1")
	repo, _ := approveRepo(t)
	approveGit(t, repo, "remote", "remove", "origin")
	calls := approveFakeGh(t, `echo '{"labels":[]}'`)

	code, stdout, _ := approveRun(t, "42", "--repo", repo)

	if code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	if !strings.Contains(stdout, "could not check the labels of #42") {
		t.Errorf("stdout = %q, want the unchecked-labels note", stdout)
	}
	if got, err := os.ReadFile(calls); !os.IsNotExist(err) {
		t.Errorf("gh calls = %q (err %v), want none", got, err)
	}
}

func TestDispatchApprove_LabelReadTimeout_SaysTheyCouldNotBeChecked(t *testing.T) {
	approveSetPosture(t, "1")
	repo, _ := approveRepo(t)
	approveFakeGh(t, `exec sleep 30`)
	timeout := approveGhTimeout
	approveGhTimeout = 200 * time.Millisecond
	t.Cleanup(func() { approveGhTimeout = timeout })

	start := time.Now()
	code, stdout, stderr := approveRun(t, "42", "--repo", repo)

	if code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("took %s, want the read cut off at its timeout", elapsed)
	}
	if !strings.Contains(stdout, "approved #42") || !strings.Contains(stdout, "could not check the labels of #42") {
		t.Errorf("stdout = %q, want the release and the unchecked-labels note", stdout)
	}
	if !strings.Contains(stderr, "label check failed") {
		t.Errorf("stderr = %q, want the failed read reported", stderr)
	}
}

func TestDispatchApprove_StateAccessFailures_Exit1AndWriteNothing(t *testing.T) {
	approveSetPosture(t, "1")

	t.Run("unreadable state file", func(t *testing.T) {
		repo, _ := approveRepo(t)
		if err := os.MkdirAll(filepath.Dir(approveStatePath(repo)), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(approveStatePath(repo), []byte("{not json"), 0o644); err != nil {
			t.Fatalf("corrupt state: %v", err)
		}
		before := approveReadState(t, repo)
		code, _, stderr := approveRun(t, "42", "--repo", repo)
		if code != 1 || stderr == "" {
			t.Errorf("exit = %d stderr = %q, want exit 1 with a reason", code, stderr)
		}
		if after := approveReadState(t, repo); !bytes.Equal(before, after) {
			t.Errorf("state changed: %s", after)
		}
	})

	t.Run("symlinked .cenci/pipeline level", func(t *testing.T) {
		repo, _ := approveRepo(t)
		outside := t.TempDir()
		if err := os.MkdirAll(filepath.Join(repo, ".cenci"), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.Symlink(outside, filepath.Join(repo, ".cenci", "pipeline")); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		code, _, stderr := approveRun(t, "42", "--repo", repo)
		if code != 1 || stderr == "" {
			t.Errorf("exit = %d stderr = %q, want exit 1 with a reason", code, stderr)
		}
		if entries, _ := os.ReadDir(outside); len(entries) != 0 {
			t.Errorf("the symlink target holds %d entries, want nothing written through it", len(entries))
		}
	})
}
