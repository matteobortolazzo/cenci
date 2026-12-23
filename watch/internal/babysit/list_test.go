package babysit

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
)

// listFixture is the base for List's states: a supervisor for PR pr of repo whose
// pid liveTestPID processOwned accepts (stubLivePID), last saved a minute ago, and
// written by a supervisor that records hold reasons.
func listFixture(repo, pr string, mutate func(*State)) State {
	s := State{
		Repo:                repo,
		PR:                  pr,
		PID:                 liveTestPID,
		Status:              "running",
		UpdatedAt:           time.Now().UTC().Truncate(time.Second).Add(-time.Minute),
		CurrentDelaySeconds: 300,
		WaitReasonSupport:   true,
	}
	if mutate != nil {
		mutate(&s)
	}
	return s
}

// listOne writes s into a fresh state directory with the live-pid stub installed
// and returns the only row List reports.
func listOne(t *testing.T, s State) ListRow {
	t.Helper()
	stubLivePID(t)
	stubProcessGone(t, false)
	dir := t.TempDir()
	writeLiveState(t, dir, s)
	rows, unreadable, err := List(dir)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(unreadable) != 0 {
		t.Fatalf("List reported unreadable files %v", unreadable)
	}
	if len(rows) != 1 {
		t.Fatalf("List = %d rows, want 1: %+v", len(rows), rows)
	}
	return rows[0]
}

func rfc3339(ts time.Time) string { return ts.UTC().Format(time.RFC3339) }

func TestList_RowCarriesRepoPRStatusHoldAndTimes(t *testing.T) {
	next := time.Now().UTC().Truncate(time.Second).Add(4 * time.Minute)
	s := listFixture("Acme/Widgets", "7", func(s *State) {
		s.WaitReason = "workflow launch failed (read the pane inventory of tmux session \"cenci\")"
		s.WaitDetail = "merge-repair attempts: 1/3"
		s.NextCheckAt = next
		s.ProbeIntervalSeconds = 300
	})

	row := listOne(t, s)

	if row.Repo != "Acme/Widgets" || row.PR != "7" {
		t.Errorf("row identity = %q #%q, want Acme/Widgets #7", row.Repo, row.PR)
	}
	if row.Status != "running" {
		t.Errorf("Status = %q, want running", row.Status)
	}
	if row.HoldReason != s.WaitReason || row.HoldDetail != s.WaitDetail {
		t.Errorf("hold = %q / %q, want the recorded wait %q / %q", row.HoldReason, row.HoldDetail, s.WaitReason, s.WaitDetail)
	}
	if row.LastTickAt != rfc3339(s.UpdatedAt) {
		t.Errorf("LastTickAt = %q, want %q", row.LastTickAt, rfc3339(s.UpdatedAt))
	}
	if row.NextCheckAt != rfc3339(next) {
		t.Errorf("NextCheckAt = %q, want the recorded %q", row.NextCheckAt, rfc3339(next))
	}
	if row.ProbeIntervalSeconds != 300 {
		t.Errorf("ProbeIntervalSeconds = %d, want 300", row.ProbeIntervalSeconds)
	}
}

func TestList_NeedsInputRowShowsRecordedReasonAndClearCommand(t *testing.T) {
	row := listOne(t, listFixture("acme/widgets", "12", func(s *State) {
		s.Status = "needs-input"
		s.WaitReason = "CI retry cap reached"
		s.WaitDetail = "ci-repair attempts: 3/3"
		s.ClearCommand = "cenci babysit reset 12"
	}))

	if row.Status != "needs-input" {
		t.Errorf("Status = %q, want needs-input", row.Status)
	}
	if row.HoldReason != "CI retry cap reached" || row.HoldDetail != "ci-repair attempts: 3/3" {
		t.Errorf("hold = %q / %q", row.HoldReason, row.HoldDetail)
	}
	if row.ClearCommand != "cenci babysit reset 12" {
		t.Errorf("ClearCommand = %q, want the recorded reset command", row.ClearCommand)
	}
}

// The launch-target hold lives in State.HoldReason/HoldDetail, not in the wait
// fields: the row still shows it.
func TestList_LaunchTargetHoldShowsHoldReasonAndDetail(t *testing.T) {
	row := listOne(t, listFixture("acme/widgets", "5", func(s *State) {
		s.Status = "needs-input"
		s.HoldReason = reasonLaunchTargetMissing
		s.HoldDetail = "tmux session \"cenci\" on /run/user/1000/tmux-1000/cenci is gone; run: cenci up"
		s.ClearCommand = "cenci up"
	}))

	if row.HoldReason != reasonLaunchTargetMissing {
		t.Errorf("HoldReason = %q, want %q", row.HoldReason, reasonLaunchTargetMissing)
	}
	if !strings.Contains(row.HoldDetail, "cenci up") {
		t.Errorf("HoldDetail = %q, want the recorded recovery", row.HoldDetail)
	}
	if row.ClearCommand != "cenci up" {
		t.Errorf("ClearCommand = %q", row.ClearCommand)
	}
}

func TestList_StatusFollowsLivenessNotJustTheRecordedStatus(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		name      string
		mutate    func(*State)
		goneProbe bool
		want      string
	}{
		{"a live running supervisor", nil, false, "running"},
		{"a live retrying supervisor", func(s *State) { s.Status = "retrying" }, false, "retrying"},
		{"a live needs-input supervisor", func(s *State) { s.Status = "needs-input" }, false, "needs-input"},
		{"an arming state inside the grace window", func(s *State) {
			s.Status, s.PID, s.UpdatedAt = "arming", 0, now.Add(-ArmingLivenessGrace/4)
		}, false, "arming"},
		{"an arming state past the grace window", func(s *State) {
			s.Status, s.PID, s.UpdatedAt = "arming", 0, now.Add(-ArmingLivenessGrace-time.Minute)
		}, false, "not running"},
		{"a running state with pid 0", func(s *State) { s.PID = 0 }, false, "not running"},
		{"an old needs-input state with pid 0", func(s *State) { s.Status, s.PID = "needs-input", 0 }, false, "not running"},
		{"a recorded pid that is gone", func(s *State) { s.PID = liveTestPID + 1 }, true, "not running"},
		{"a recorded pid that is live but not a supervisor for the PR", func(s *State) { s.PID = liveTestPID + 1 }, false, "not running"},
		{"a stopped state", func(s *State) { s.Status = "stopped" }, false, "not running"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubLivePID(t)
			stubProcessGone(t, tc.goneProbe)
			dir := t.TempDir()
			writeLiveState(t, dir, listFixture("acme/widgets", "9", tc.mutate))

			rows, _, err := List(dir)
			if err != nil {
				t.Fatalf("List: %v", err)
			}
			if len(rows) != 1 || rows[0].Status != tc.want {
				t.Fatalf("rows = %+v, want one row with status %q", rows, tc.want)
			}
		})
	}
}

func TestList_NextCheck(t *testing.T) {
	updated := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	recorded := updated.Add(10 * time.Minute)
	for _, tc := range []struct {
		name   string
		mutate func(*State)
		want   string
	}{
		{"the recorded next check", func(s *State) { s.NextCheckAt = recorded }, rfc3339(recorded)},
		{"updatedAt plus the delay when none is recorded", func(s *State) { s.CurrentDelaySeconds = 120 }, rfc3339(updated.Add(2 * time.Minute))},
		{"none for a state that is not running", func(s *State) { s.PID, s.NextCheckAt = 0, recorded }, ""},
		{"none for an arming state", func(s *State) {
			s.Status, s.PID, s.NextCheckAt = "arming", 0, recorded
			s.UpdatedAt = time.Now().UTC()
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := listOne(t, listFixture("acme/widgets", "3", func(s *State) {
				s.UpdatedAt = updated
				tc.mutate(s)
			}))
			if row.NextCheckAt != tc.want {
				t.Errorf("NextCheckAt = %q, want %q", row.NextCheckAt, tc.want)
			}
		})
	}
}

func TestList_TextAppendsTheProbeIntervalToTheNextCheck(t *testing.T) {
	row := listOne(t, listFixture("acme/widgets", "3", func(s *State) {
		s.NextCheckAt = time.Now().UTC().Add(10 * time.Minute)
		s.ProbeIntervalSeconds = 300
	}))

	text := RenderListText([]ListRow{row})
	if !strings.Contains(text, row.NextCheckAt) || !strings.Contains(text, "probe every 5m") {
		t.Errorf("text %q does not show the next check %q with `probe every 5m`", text, row.NextCheckAt)
	}

	off := listOne(t, listFixture("acme/widgets", "3", func(s *State) { s.NextCheckAt = time.Now().UTC().Add(time.Minute) }))
	if text := RenderListText([]ListRow{off}); strings.Contains(text, "probe every") {
		t.Errorf("text %q names a probe interval for a supervisor with the probe off", text)
	}
}

func TestList_AutomergeStage(t *testing.T) {
	failingLabel := []conditionResult{
		{Key: "enabled", Reached: true, Pass: true},
		{Key: "label", Reached: true, Pass: false},
		{Key: "ci", Reached: false},
	}
	for _, tc := range []struct {
		name      string
		mutate    func(*State)
		wantStage string
	}{
		{"the first failing stage with its reason", func(s *State) {
			s.AutomergeDecision, s.AutomergeReason, s.AutomergeConditions = "held", "ticket lacks automerge:ok", failingLabel
		}, "label: ticket lacks automerge:ok"},
		{"the earliest failing stage in chain order", func(s *State) {
			s.AutomergeDecision, s.AutomergeReason = "held", "checks not green"
			s.AutomergeConditions = []conditionResult{
				{Key: "ci", Reached: true, Pass: false},
				{Key: "enabled", Reached: true, Pass: false},
			}
		}, "enabled: checks not green"},
		{"held with no conditions", func(s *State) {
			s.AutomergeDecision, s.AutomergeReason = "held", "automerge disabled"
		}, "held: automerge disabled"},
		{"a merge decision has no failing stage", func(s *State) {
			s.AutomergeDecision, s.AutomergeReason = "merge", "all conditions met"
			s.AutomergeConditions = []conditionResult{{Key: "enabled", Reached: true, Pass: true}}
		}, ""},
		{"no automerge decision at all", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := listOne(t, listFixture("acme/widgets", "4", tc.mutate))
			if row.AutomergeStage != tc.wantStage {
				t.Errorf("AutomergeStage = %q, want %q", row.AutomergeStage, tc.wantStage)
			}
			if row.AutomergeDecision != listFixture("", "", tc.mutate).AutomergeDecision {
				t.Errorf("AutomergeDecision = %q", row.AutomergeDecision)
			}
		})
	}
}

func TestList_AutomergeReasonAndDecisionAreCopiedThrough(t *testing.T) {
	row := listOne(t, listFixture("acme/widgets", "4", func(s *State) {
		s.AutomergeDecision, s.AutomergeReason = "held", "ticket lacks automerge:ok"
		s.AutomergeConditions = []conditionResult{{Key: "label", Reached: true}}
	}))
	if row.AutomergeDecision != "held" || row.AutomergeReason != "ticket lacks automerge:ok" {
		t.Errorf("automerge = %q / %q", row.AutomergeDecision, row.AutomergeReason)
	}
}

func TestList_AStateFromBeforeHoldReasonsShowsNotRecorded(t *testing.T) {
	row := listOne(t, listFixture("acme/widgets", "8", func(s *State) { s.WaitReasonSupport = false }))
	if row.HoldReason != "not recorded" {
		t.Errorf("HoldReason = %q, want `not recorded`", row.HoldReason)
	}
	if row.HoldDetail != "" || row.ClearCommand != "" {
		t.Errorf("detail %q and clear command %q for a state that recorded nothing", row.HoldDetail, row.ClearCommand)
	}
}

// `not recorded` means "written by a supervisor that predates hold reasons": the
// state `cenci babysit stop` leaves (stoppedState never carries the support flag)
// was written by the current binary and has no hold to show.
func TestList_AStoppedStateShowsNoHoldNotNotRecorded(t *testing.T) {
	stopped := stoppedState(State{Repo: "acme/widgets", PR: "8", WaitReasonSupport: true, WaitReason: "stale"}, "acme/widgets", "8")
	if stopped.WaitReasonSupport {
		t.Fatal("fixture: stoppedState must not carry the support flag")
	}
	row := listOne(t, stopped)
	if row.Status != ListStatusNotRunning {
		t.Fatalf("Status = %q, want %q", row.Status, ListStatusNotRunning)
	}
	if row.HoldReason != "" {
		t.Errorf("a stopped state shows HoldReason %q, want none", row.HoldReason)
	}
}

// A supervisor that records hold reasons and has none shows no reason, and a
// freshly armed state (the arming parent never attests to its child) is not
// reported as an old one.
func TestList_NoHoldIsEmptyNotNotRecorded(t *testing.T) {
	if row := listOne(t, listFixture("acme/widgets", "8", nil)); row.HoldReason != "" {
		t.Errorf("a hold-free supervisor shows HoldReason %q, want none", row.HoldReason)
	}
	arming := listOne(t, listFixture("acme/widgets", "8", func(s *State) {
		s.Status, s.PID, s.WaitReasonSupport, s.UpdatedAt = "arming", 0, false, time.Now().UTC()
	}))
	if arming.HoldReason != "" {
		t.Errorf("an arming state shows HoldReason %q, want none", arming.HoldReason)
	}
}

// A state recorded `arming` inside the grace window with no pid and no support flag
// still lists as `arming` (the arming parent never attests to its child), with no
// hold to show rather than `not recorded`.
func TestList_AnArmingStateInsideTheGraceListsArmingWithNoHold(t *testing.T) {
	stubLivePID(t)
	stubProcessGone(t, false)
	dir := t.TempDir()
	writeLiveState(t, dir, listFixture("acme/widgets", "8", func(s *State) {
		s.Status, s.PID, s.WaitReasonSupport, s.UpdatedAt = "arming", 0, false, time.Now().UTC()
	}))

	rows, unreadable, err := List(dir)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(unreadable) != 0 || len(rows) != 1 {
		t.Fatalf("rows = %+v, unreadable = %v, want one readable row", rows, unreadable)
	}
	if rows[0].Status != listStatusArming {
		t.Errorf("Status = %q, want %q", rows[0].Status, listStatusArming)
	}
	if rows[0].HoldReason != "" {
		t.Errorf("HoldReason = %q, want none for an arming state", rows[0].HoldReason)
	}
}

// A state recorded `arming` is never an old one, whatever its liveness verdict: the
// arming parent never attests to its child, so a supervisor that died before taking
// its lock leaves a `not running` row with no hold, not `not recorded`.
func TestList_ARecordedArmingStateNeverShowsNotRecorded(t *testing.T) {
	for _, tc := range []struct {
		name      string
		mutate    func(*State)
		goneProbe bool
	}{
		{"past the grace window with no pid", func(s *State) {
			s.Status, s.PID, s.WaitReasonSupport = "arming", 0, false
			s.UpdatedAt = time.Now().UTC().Add(-ArmingLivenessGrace - time.Minute)
		}, false},
		{"a recorded pid that is gone", func(s *State) {
			s.Status, s.PID, s.WaitReasonSupport = "arming", liveTestPID+1, false
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubLivePID(t)
			stubProcessGone(t, tc.goneProbe)
			dir := t.TempDir()
			writeLiveState(t, dir, listFixture("acme/widgets", "9", tc.mutate))

			rows, unreadable, err := List(dir)
			if err != nil {
				t.Fatalf("List: %v", err)
			}
			if len(unreadable) != 0 || len(rows) != 1 {
				t.Fatalf("rows = %+v, unreadable = %v, want one readable row", rows, unreadable)
			}
			if rows[0].Status != ListStatusNotRunning {
				t.Errorf("Status = %q, want %q", rows[0].Status, ListStatusNotRunning)
			}
			if rows[0].HoldReason != "" {
				t.Errorf("HoldReason = %q, want none for a state recorded arming", rows[0].HoldReason)
			}
		})
	}
}

func TestList_RowsAreSortedByRepoThenPRNumber(t *testing.T) {
	stubLivePID(t)
	stubProcessGone(t, false)
	dir := t.TempDir()
	for _, s := range []State{
		listFixture("zeta/app", "1", nil),
		listFixture("Acme/Widgets", "10", nil),
		listFixture("acme/widgets", "9", nil),
		listFixture("acme/api", "30", nil),
	} {
		writeLiveState(t, dir, s)
	}

	rows, _, err := List(dir)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	var got []string
	for _, r := range rows {
		got = append(got, r.Repo+"#"+r.PR)
	}
	want := []string{"acme/api#30", "acme/widgets#9", "Acme/Widgets#10", "zeta/app#1"}
	if !slices.Equal(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
}

func TestList_TextIsOneLinePerRowWithTheFieldsTheOwnerReads(t *testing.T) {
	stubLivePID(t)
	stubProcessGone(t, false)
	dir := t.TempDir()
	writeLiveState(t, dir, listFixture("acme/widgets", "12", func(s *State) {
		s.Status = "needs-input"
		s.WaitReason = "CI retry cap reached\ninjected second line"
		s.WaitDetail = "ci-repair attempts: 3/3"
		s.ClearCommand = "cenci babysit reset 12"
		s.AutomergeDecision, s.AutomergeReason = "held", "ticket lacks automerge:ok"
		s.AutomergeConditions = []conditionResult{{Key: "label", Reached: true}}
	}))
	writeLiveState(t, dir, listFixture("acme/widgets", "13", nil))

	rows, _, err := List(dir)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	text := RenderListText(rows)

	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	if len(lines) != 2 || !strings.HasSuffix(text, "\n") {
		t.Fatalf("text has %d lines, want one per row (a control character in a reason must not add one):\n%s", len(lines), text)
	}
	for _, want := range []string{"acme/widgets", "#12", "needs-input", "CI retry cap reached", "ci-repair attempts: 3/3", "cenci babysit reset 12", "label: ticket lacks automerge:ok", rows[0].LastTickAt, rows[0].NextCheckAt} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("line 1 %q lacks %q", lines[0], want)
		}
	}
	if !strings.Contains(lines[1], "#13") || !strings.Contains(lines[1], "running") {
		t.Errorf("line 2 %q is not the PR 13 running row", lines[1])
	}
}

func TestList_TextForNoRowsIsTheEmptyMessage(t *testing.T) {
	if got := RenderListText(nil); got != "No armed babysit supervisors.\n" {
		t.Errorf("RenderListText(nil) = %q", got)
	}
}

func TestList_JSONRowsCarryEveryKeyAlways(t *testing.T) {
	stubLivePID(t)
	stubProcessGone(t, false)
	dir := t.TempDir()
	writeLiveState(t, dir, listFixture("acme/widgets", "7", nil))
	if err := os.WriteFile(filepath.Join(dir, "deadbeef0000-8.json"), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	rows, _, err := List(dir)
	if err != nil {
		t.Fatalf("List: %v", err)
	}

	out, err := RenderListJSON(rows)
	if err != nil {
		t.Fatalf("RenderListJSON: %v", err)
	}
	if !bytes.HasSuffix(out, []byte("\n")) || bytes.Count(out, []byte("\n")) != 1 {
		t.Errorf("output %q is not exactly one line", out)
	}
	var decoded []map[string]any
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatalf("output is not one JSON array: %v\n%s", err, out)
	}
	wantKeys := []string{"automergeDecision", "automergeReason", "automergeStage", "clearCommand", "holdDetail", "holdReason", "lastTickAt", "nextCheckAt", "pr", "probeIntervalSeconds", "repo", "status"}
	if len(decoded) != 2 {
		t.Fatalf("decoded %d rows, want 2", len(decoded))
	}
	for i, obj := range decoded {
		var keys []string
		for k := range obj {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		if !slices.Equal(keys, wantKeys) {
			t.Errorf("row %d keys = %v, want %v", i, keys, wantKeys)
		}
		if _, ok := obj["pr"].(string); !ok {
			t.Errorf("row %d pr = %#v, want a string", i, obj["pr"])
		}
		if _, ok := obj["probeIntervalSeconds"].(float64); !ok {
			t.Errorf("row %d probeIntervalSeconds = %#v, want a number", i, obj["probeIntervalSeconds"])
		}
	}
	byPR := map[any]map[string]any{}
	for _, obj := range decoded {
		byPR[obj["pr"]] = obj
	}
	if r := byPR["7"]; r["status"] != "running" || r["repo"] != "acme/widgets" {
		t.Errorf("PR 7 row = %v", r)
	}
	if r := byPR["8"]; r["status"] != "state unreadable" || r["repo"] != "" {
		t.Errorf("PR 8 row = %v, want the unreadable file's row with an empty repo", r)
	}
}

func TestList_JSONDoesNotEscapeRecoveryPlaceholders(t *testing.T) {
	out, err := RenderListJSON([]ListRow{{Repo: "a/b", PR: "1", Status: "needs-input", ClearCommand: "cenci babysit resolve 1 <key>"}})
	if err != nil {
		t.Fatalf("RenderListJSON: %v", err)
	}
	if !strings.Contains(string(out), "<key>") {
		t.Errorf("output %s escapes the <key> placeholder", out)
	}
}

func TestList_AMissingDirectoryIsEmptyForTextAndJSON(t *testing.T) {
	rows, unreadable, err := List(filepath.Join(t.TempDir(), "never-created"))
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(rows) != 0 || len(unreadable) != 0 {
		t.Fatalf("rows = %+v, unreadable = %v, want none", rows, unreadable)
	}
	if got := RenderListText(rows); got != "No armed babysit supervisors.\n" {
		t.Errorf("text = %q", got)
	}
	out, err := RenderListJSON(rows)
	if err != nil {
		t.Fatalf("RenderListJSON: %v", err)
	}
	if string(out) != "[]\n" {
		t.Errorf("JSON = %q, want `[]` (never null)", out)
	}
}

func TestList_AnEmptyDirectoryAndNonStateEntriesAreEmpty(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"notes.txt", ".lock", "abc-1.json.tmp"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rows, unreadable, err := List(dir)
	if err != nil || len(rows) != 0 || len(unreadable) != 0 {
		t.Fatalf("List = %+v, %v, %v; want nothing: only *.json entries are state", rows, unreadable, err)
	}
	out, err := RenderListJSON(rows)
	if err != nil || string(out) != "[]\n" {
		t.Errorf("RenderListJSON = %q, %v; want `[]`", out, err)
	}
}

func TestList_AnUnlistableDirectoryIsAnErrorNotAnEmptyList(t *testing.T) {
	file := filepath.Join(t.TempDir(), "state")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	rows, _, err := List(file)
	if err == nil {
		t.Fatalf("List(a regular file) = %+v, nil; want an error", rows)
	}
	if !strings.Contains(err.Error(), file) {
		t.Errorf("error %q does not name %s", err, file)
	}
}

func TestList_AnUnreadableOrMalformedFileIsARowAndTheOthersStillList(t *testing.T) {
	stubLivePID(t)
	stubProcessGone(t, false)
	dir := t.TempDir()
	writeLiveState(t, dir, listFixture("acme/widgets", "7", nil))
	malformed := filepath.Join(dir, "0123456789ab-42.json")
	noNumber := filepath.Join(dir, "garbage.json")
	truncated := filepath.Join(dir, "ffffffffffff-x1.json")
	for _, p := range []string{malformed, noNumber, truncated} {
		if err := os.WriteFile(p, []byte(`{"repo": "acme/widgets", "pr": `), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	rows, unreadable, err := List(dir)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(rows) != 4 {
		t.Fatalf("rows = %+v, want 4 (one readable, three unreadable)", rows)
	}
	gotUnreadable := slices.Clone(unreadable)
	slices.Sort(gotUnreadable)
	wantUnreadable := []string{truncated, malformed, noNumber}
	slices.Sort(wantUnreadable)
	if !slices.Equal(gotUnreadable, wantUnreadable) {
		t.Errorf("unreadable = %v, want %v", gotUnreadable, wantUnreadable)
	}

	prs := map[string]string{}
	var readable int
	for _, r := range rows {
		if r.Status == "state unreadable" {
			prs[r.PR] = r.Status
			if r.HoldReason != "" || r.NextCheckAt != "" {
				t.Errorf("an unreadable row carries %+v", r)
			}
			continue
		}
		readable++
		if r.PR != "7" || r.Status != "running" {
			t.Errorf("readable row = %+v", r)
		}
	}
	if readable != 1 {
		t.Errorf("%d readable rows, want 1", readable)
	}
	if prs["42"] == "" {
		t.Errorf("no `state unreadable` row for PR 42 (from the file name): %v", prs)
	}
	if prs["?"] == "" {
		t.Errorf("no `state unreadable` row with PR `?` for a file name carrying no number: %v", prs)
	}
}

// #1985: List reads through the same checks as readStateStrict, so every untrusted
// state file (oversized, a symlink, group- or other-writable) is a `state unreadable`
// row for its PR with its path in unreadable, and the state beside it still lists.
func TestList_AnUntrustedStateFileIsAnUnreadableRowAndTheOthersStillList(t *testing.T) {
	for name, plant := range untrustedStatePlants() {
		t.Run(name, func(t *testing.T) {
			stubLivePID(t)
			stubProcessGone(t, false)
			dir := t.TempDir()
			writeLiveState(t, dir, listFixture("acme/widgets", "7", nil))
			path := plant(t, dir, liveTestPID)

			rows, unreadable, err := List(dir)
			if err != nil {
				t.Fatalf("List: %v", err)
			}
			if !slices.Equal(unreadable, []string{path}) {
				t.Errorf("unreadable = %v, want only %s", unreadable, path)
			}
			var live, refused []ListRow
			for _, r := range rows {
				if r.Status == ListStatusUnreadable {
					refused = append(refused, r)
				} else {
					live = append(live, r)
				}
			}
			if len(refused) != 1 || refused[0].PR != "42" {
				t.Errorf("`state unreadable` rows = %+v, want exactly one for PR 42 (from the file name)", refused)
			}
			if len(live) != 1 || live[0].PR != "7" || live[0].Status != "running" {
				t.Errorf("other rows = %+v, want only the live PR 7 running", live)
			}
		})
	}
}

// #1985: a FIFO named like a state file must not hang `cenci babysit list`; it is a
// `state unreadable` row for its PR, like any file the strict read does not accept.
func TestList_AFIFOStateFileIsUnreadableWithoutBlocking(t *testing.T) {
	stubLivePID(t)
	stubProcessGone(t, false)
	dir := t.TempDir()
	fifo := statePath(dir, "o/r", "42")
	exectest.MakeFIFO(t, fifo)

	type result struct {
		rows       []ListRow
		unreadable []string
		err        error
	}
	done := make(chan result, 1)
	go func() {
		rows, unreadable, err := List(dir)
		done <- result{rows, unreadable, err}
	}()
	select {
	case got := <-done:
		if got.err != nil {
			t.Fatalf("List: %v", got.err)
		}
		if !slices.Equal(got.unreadable, []string{fifo}) {
			t.Errorf("unreadable = %v, want only %s", got.unreadable, fifo)
		}
		if len(got.rows) != 1 || got.rows[0].Status != ListStatusUnreadable || got.rows[0].PR != "42" {
			t.Errorf("rows = %+v, want one `state unreadable` row for PR 42", got.rows)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("List blocked on a FIFO named like a state file")
	}
}

// A file whose top-level JSON value is an object with no keys, or null, carries no
// state at all: it is `state unreadable` like any other file List cannot use, not a
// harmless `not running` row built from a zero state.
func TestList_ABlankStateFileIsUnreadableAndTheOthersStillList(t *testing.T) {
	for _, tc := range []struct {
		name     string
		fileName string
		content  string
		wantPR   string
	}{
		{"an empty object", "0123456789ab-42.json", "{}", "42"},
		{"null", "0123456789ab-43.json", "null", "43"},
		{"an empty object with whitespace and a newline inside", "0123456789ab-44.json", "{ \n }", "44"},
		{"a zero-byte file", "0123456789ab-45.json", "", "45"},
		{"an empty object in a file name carrying no PR number", "garbage.json", "{}", "?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubLivePID(t)
			stubProcessGone(t, false)
			dir := t.TempDir()
			writeLiveState(t, dir, listFixture("acme/widgets", "7", nil))
			blank := filepath.Join(dir, tc.fileName)
			if err := os.WriteFile(blank, []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}

			rows, unreadable, err := List(dir)
			if err != nil {
				t.Fatalf("List: %v", err)
			}
			if len(unreadable) != 1 || unreadable[0] != blank {
				t.Errorf("unreadable = %v, want only %s", unreadable, blank)
			}
			if len(rows) != 2 {
				t.Fatalf("rows = %+v, want 2 (the live PR 7 and the blank file)", rows)
			}
			var live, blanked *ListRow
			for i := range rows {
				if rows[i].Status == ListStatusUnreadable {
					blanked = &rows[i]
				} else {
					live = &rows[i]
				}
			}
			if blanked == nil {
				t.Fatalf("no `%s` row for %s: %+v", ListStatusUnreadable, tc.fileName, rows)
			}
			if blanked.PR != tc.wantPR {
				t.Errorf("unreadable row PR = %q, want %q (from the file name)", blanked.PR, tc.wantPR)
			}
			if blanked.HoldReason != "" || blanked.NextCheckAt != "" {
				t.Errorf("an unreadable row carries %+v", *blanked)
			}
			if live == nil || live.PR != "7" || live.Status != "running" {
				t.Errorf("live row = %+v, want PR 7 running", live)
			}
		})
	}
}

// The blank-file rule is the exact empty-object/null case: a minimal state that
// names a repo and PR is an ordinary row, and it is not reported as unreadable.
func TestList_AMinimalNonEmptyStateIsAnOrdinaryRow(t *testing.T) {
	stubLivePID(t)
	stubProcessGone(t, false)
	dir := t.TempDir()
	minimal := filepath.Join(dir, "0123456789ab-5.json")
	if err := os.WriteFile(minimal, []byte(`{"repo":"acme/widgets","pr":"5"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	rows, unreadable, err := List(dir)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(unreadable) != 0 {
		t.Errorf("unreadable = %v, want none for a state that names a repo and PR", unreadable)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want 1", rows)
	}
	if r := rows[0]; r.Status != ListStatusNotRunning || r.Repo != "acme/widgets" || r.PR != "5" {
		t.Errorf("row = %+v, want a `%s` row for acme/widgets #5", r, ListStatusNotRunning)
	}
}

func TestList_AnUnreadableFileKeepsTheSurvivingRowsPrinting(t *testing.T) {
	stubLivePID(t)
	stubProcessGone(t, false)
	dir := t.TempDir()
	writeLiveState(t, dir, listFixture("acme/widgets", "7", nil))
	locked := filepath.Join(dir, "0123456789ab-3.json")
	if err := os.WriteFile(locked, []byte("{}"), 0o000); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(locked); err == nil {
		t.Skip("a mode 000 file is still readable (running as root?)")
	}

	rows, unreadable, err := List(dir)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(rows) != 2 || len(unreadable) != 1 || unreadable[0] != locked {
		t.Fatalf("rows = %+v, unreadable = %v", rows, unreadable)
	}
	text := RenderListText(rows)
	if !strings.Contains(text, "state unreadable") || !strings.Contains(text, "#3") || !strings.Contains(text, "#7") {
		t.Errorf("text does not show both rows:\n%s", text)
	}
}

func TestList_EmptyOverrideUsesTheStandardStateDirectory(t *testing.T) {
	stubLivePID(t)
	stubProcessGone(t, false)
	xdg := t.TempDir()
	t.Setenv("XDG_STATE_HOME", xdg)
	dir := filepath.Join(xdg, "cenci", "babysit")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeLiveState(t, dir, listFixture("acme/widgets", "7", nil))

	rows, _, err := List("")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(rows) != 1 || rows[0].PR != "7" {
		t.Errorf("rows = %+v, want the one state under $XDG_STATE_HOME/cenci/babysit", rows)
	}
}

// snapshotDir records every entry's name, size, mtime and mode.
func snapshotDir(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	snap := map[string]string{}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		snap[e.Name()] = strings.Join([]string{
			info.Mode().String(),
			time.Duration(info.Size()).String(),
			info.ModTime().UTC().Format(time.RFC3339Nano),
		}, "|")
	}
	return snap
}

// Listing is read-only: it never calls gh or any other command, and it leaves the
// state directory exactly as it found it, for every kind of file it reads.
func TestList_MakesNoCommandCallAndWritesNothing(t *testing.T) {
	var ghCalls, commandCalls int
	originalGh, originalCommand := execGh, command
	execGh = func(...string) (string, string, error) {
		ghCalls++
		return "", "", nil
	}
	command = func(string, ...string) ([]byte, error) {
		commandCalls++
		return nil, nil
	}
	t.Cleanup(func() { execGh, command = originalGh, originalCommand })

	stubLivePID(t)
	stubProcessGone(t, false)
	dir := t.TempDir()
	writeLiveState(t, dir, listFixture("acme/widgets", "7", func(s *State) { s.Status = "needs-input"; s.WaitReason = "CI retry cap reached" }))
	writeLiveState(t, dir, listFixture("acme/widgets", "8", func(s *State) { s.PID = 0; s.WaitReasonSupport = false }))
	writeLiveState(t, dir, listFixture("acme/widgets", "9", func(s *State) { s.Status, s.PID, s.UpdatedAt = "arming", 0, time.Now().UTC() }))
	if err := os.WriteFile(filepath.Join(dir, "0123456789ab-10.json"), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := snapshotDir(t, dir)

	rows, _, err := List(dir)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	_ = RenderListText(rows)
	if _, err := RenderListJSON(rows); err != nil {
		t.Fatalf("RenderListJSON: %v", err)
	}

	if len(rows) != 4 {
		t.Fatalf("List = %d rows, want 4: the fixture was not read", len(rows))
	}
	if ghCalls != 0 || commandCalls != 0 {
		t.Errorf("List made %d gh calls and %d command calls, want none", ghCalls, commandCalls)
	}
	after := snapshotDir(t, dir)
	if !maps.Equal(before, after) {
		t.Errorf("the state directory changed:\nbefore %v\nafter  %v", before, after)
	}
}

func TestList_NeedsInputCountCountsOnlyNeedsInputRows(t *testing.T) {
	rows := []ListRow{
		{Status: "needs-input"},
		{Status: "running"},
		{Status: "needs-input"},
		{Status: "not running"},
		{Status: "state unreadable"},
	}
	if got := NeedsInputCount(rows); got != 2 {
		t.Errorf("NeedsInputCount = %d, want 2", got)
	}
	if got := NeedsInputCount(nil); got != 0 {
		t.Errorf("NeedsInputCount(nil) = %d, want 0", got)
	}
}

func TestList_StatusLineIsOneCompactLineWithPRRepoStatusHoldAndNextCheck(t *testing.T) {
	row := ListRow{
		Repo: "acme/widgets", PR: "12", Status: "needs-input",
		HoldReason: "CI retry cap reached\nsecond line", NextCheckAt: "2026-12-12T10:00:00Z",
	}
	line := row.StatusLine()
	if strings.Contains(line, "\n") {
		t.Errorf("StatusLine %q spans lines", line)
	}
	for _, want := range []string{"#12", "acme/widgets", "needs-input", "CI retry cap reached", "2026-12-12T10:00:00Z"} {
		if !strings.Contains(line, want) {
			t.Errorf("StatusLine %q lacks %q", line, want)
		}
	}

	bare := ListRow{Repo: "acme/widgets", PR: "13", Status: "not running"}.StatusLine()
	if !strings.Contains(bare, "#13") || !strings.Contains(bare, "not running") {
		t.Errorf("StatusLine %q lacks the PR or status", bare)
	}
}
