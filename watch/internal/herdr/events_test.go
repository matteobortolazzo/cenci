package herdr

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

const sample = `{"seq":5,"terminals":[{"address":"t3","state":"live","pid":88,"created_ms":123,"name":"review","labels":{"cenci":"42-refine","other":"secret-label"},"argv":["secret-cmd"],"cwd":"secret-path","status":{"app":"codex","state":"working","msg":"secret-msg","title":"secret-title"},"records":{"secret-id":{"app":"claude-code","state":"blocked"}},"reported":true,"turn":2},{"address":"box/t3","state":"live","created_ms":789,"pid":99,"status":{"state":"error","app":"codex"}}]}`

func TestObservationSequenceAndLifecycle(t *testing.T) {
	var v Observation
	if !v.replace([]byte(sample)) {
		t.Fatal("snapshot rejected")
	}
	local, remote := v.Terminals["t3"], v.Terminals["box/t3"]
	if len(v.Terminals) != 2 || local.Status.State != "working" || local.Turn != 2 || local.Labels.Cenci != "42-refine" || remote.Status.State != "failed" {
		t.Fatalf("snapshot: %+v", v)
	}
	for key, child := range local.Records {
		if len(key) != 32 || child.State != "blocked" {
			t.Fatalf("helper = %q %+v", key, child)
		}
	}
	raw, err := json.Marshal(v)
	if err != nil || len(local.Records) != 1 || strings.Contains(string(raw), "secret") {
		t.Fatalf("retained unneeded fields or lost helper: %s (%v)", raw, err)
	}

	step := func(method string, raw string) {
		t.Helper()
		if _, ok := v.apply(method, []byte(raw)); !ok {
			t.Fatalf("%s rejected: %s", method, raw)
		}
	}
	step("event", `{"seq":6,"type":"status","terminal":"t3","data":{"status":{"app":"codex","state":"done"},"records":{},"reported":true}}`)
	if row := v.Terminals["t3"]; row.Turn != 2 || row.State != "live" || row.Status.State != "done" || len(row.Records) != 0 {
		t.Fatalf("turn status changed process or retained helper: %+v", row)
	}
	if local.Status.State != "working" || len(local.Records) != 1 {
		t.Fatal("update mutated a previously published record")
	}
	step("event", `{"seq":7,"type":"turn","terminal":"t3","data":{"turn":3,"state":"done"}}`)
	step("event", `{"seq":8,"type":"status","terminal":"t3","data":{"reported":true,"status":null,"records":{}}}`)
	if row := v.Terminals["t3"]; row.Turn != 3 || row.State != "live" || row.Status != nil || !row.Reported {
		t.Fatalf("cleared report: %+v", row)
	}
	step("event", `{"seq":9,"type":"lost","terminal":"t3","data":{"reason":"holder_lost"}}`)
	if row := v.Terminals["t3"]; row.State != "lost" || row.PID != 0 || row.Status != nil {
		t.Fatalf("lost shell: %+v", row)
	}
	step("event", `{"seq":10,"type":"restarted","terminal":"t3","data":{"address":"t3","state":"live","pid":33,"created_ms":123,"foreground":{"name":"bash","argv":["secret"]}}}`)
	if row := v.Terminals["t3"]; row.PID != 33 || row.State != "live" || row.Status != nil || row.Turn != 0 || row.Labels.Cenci != "" {
		t.Fatalf("restarted shell inherited the old program: %+v", row)
	}
	step("event", `{"seq":11,"type":"created","terminal":"box/t3","data":{"address":"box/t3","pid":44,"created_ms":988,"state":"live","status":{"state":"idle","app":"codex"}}}`)
	step("event", `{"seq":12,"type":"labels","terminal":"box/t3","data":{"labels":{"cenci":"10-implement"}}}`)
	if row := v.Terminals["box/t3"]; len(v.Terminals) != 2 || row.PID != 44 || row.CreatedMS != 988 || row.Status.State != "idle" || row.Labels.Cenci != "10-implement" {
		t.Fatalf("replacement after reconnect: %+v", v.Terminals)
	}
	step("event", `{"seq":13,"type":"finished","terminal":"box/t3","data":{"exit_code":0}}`)
	if row := v.Terminals["box/t3"]; row.State != "finished" || row.Status != nil {
		t.Fatalf("finished: %+v", row)
	}
	step("event", `{"seq":14,"type":"removed","terminal":"box/t3","data":{}}`)
	step("event", `{"seq":14,"type":"removed","terminal":"t3","data":{}}`)
	step("event", `{"seq":13,"type":"removed","terminal":"t3","data":{}}`)
	step("heartbeat", `{"seq":14}`)
	if len(v.Terminals) != 1 || v.Terminals["t3"].PID != 33 {
		t.Fatalf("replay changed the new process: %+v", v.Terminals)
	}
	step("missed", `{"seq":44,"terminals":[{"address":"t4","state":"live","created_ms":200,"pid":101,"status":{"state":"bogus","app":"bad|secret"}}]}`)
	step("missed", sample)
	step("event", `{"seq":44,"type":"removed","terminal":"t4","data":{}}`)
	if len(v.Terminals) != 1 || v.Terminals["t4"].Status.State != "unknown" || v.Terminals["t4"].Status.App != "" {
		t.Fatalf("missed or malformed status: %+v", v)
	}
}

// Core reuses an address only after removing it. The new terminal must not
// inherit anything from the one that held the address before.
func TestObservationAddressReuseAfterRemoval(t *testing.T) {
	var v Observation
	if !v.replace([]byte(sample)) {
		t.Fatal("snapshot rejected")
	}
	old := v.Terminals["t3"]
	if old.Labels.Cenci == "" || old.Turn == 0 || len(old.Records) == 0 || !old.Reported {
		t.Fatalf("fixture lacks state to carry over: %+v", old)
	}
	for _, raw := range []string{
		`{"seq":6,"type":"removed","terminal":"t3","data":{}}`,
		`{"seq":7,"type":"created","terminal":"t3","data":{"address":"t3","state":"live","pid":55,"created_ms":456,"status":{"state":"idle","app":"codex"}}}`,
	} {
		if _, ok := v.apply("event", []byte(raw)); !ok {
			t.Fatalf("rejected: %s", raw)
		}
	}
	want := ObservedTerminal{Address: "t3", State: "live", PID: 55, CreatedMS: 456, Status: &Report{App: "codex", State: "idle"}}
	if got := v.Terminals["t3"]; !reflect.DeepEqual(got, want) || v.helpers != 0 {
		t.Fatalf("reused address kept the old terminal's state: %+v helpers=%d", got, v.helpers)
	}
	if v.Terminals["t3"].PID == old.PID || v.Terminals["t3"].CreatedMS == old.CreatedMS {
		t.Fatal("new terminal is indistinguishable from the old one")
	}
}

func TestObservationRequiresFreshSnapshot(t *testing.T) {
	for _, tc := range []struct{ method, raw string }{
		{"event", `{"seq":7,"type":"removed","terminal":"t3","data":{}}`},
		{"heartbeat", `{"seq":9}`},
		{"heartbeat", `{"seq":2}`},
		{"missed", `{"seq":7,"terminals":null}`},
		{"missed", `{"seq":7,"terminals":[{"address":"other/box/t4","state":"live"}]}`},
		{"missed", `{"seq":7,"terminals":[{"address":"t2","state":"live","created_ms":3},{"address":"t2","state":"live","created_ms":4}]}`},
		{"event", `{"seq":6,"type":"status","terminal":"t3","data":{}}`},
		{"event", `{"seq":6,"type":"turn","terminal":"t3","data":{}}`},
		{"event", `{"seq":6,"type":"created","terminal":"t4","data":{"address":"t3","state":"live","created_ms":45}}`},
		{"event", `{"seq":6,"type":"remove","terminal":"t3","data":{}}`},
		{"event", `{"type":"doc","data":{}}`},
		{"event", `{"seq":6,"type":"status","terminal":"t8","data":{"status":null}}`},
		{"other", `{"seq":6}`},
	} {
		var v Observation
		if !v.replace([]byte(sample)) {
			t.Fatal("bad fixture")
		}
		if _, ok := v.apply(tc.method, []byte(tc.raw)); ok || len(v.Terminals) != 2 || v.Terminals["t3"].PID != 88 {
			t.Errorf("incomplete evidence accepted: %s %s", tc.method, tc.raw)
		}
	}
}

func TestObservationTerminalIDBounds(t *testing.T) {
	// Core v0.1.23 terminals.rs::address(u32::MAX) is t6kf3jk5.
	for address, valid := range map[string]bool{
		"t9zzzzz": true, "box/t6kf3jk5": true, "t6kf3jk6": false,
		"box/t10000000": false, "t9zzzzzzzzzzzzzzzz/t3": false,
	} {
		var v Observation
		if v.replace([]byte(strings.Replace(sample, "box/t3", address, 1))) != valid {
			t.Errorf("address %q: want accepted=%t", address, valid)
		}
	}
}

func TestReportersInsideOneShell(t *testing.T) {
	var v Observation
	if !v.replace([]byte(`{"seq":0,"terminals":[{"address":"t1","state":"live","created_ms":22,"pid":77,"status":{"app":"codex","state":"working"},"foreground":{"name":"private","pid":88}}]}`)) {
		t.Fatal("snapshot rejected")
	}
	first := v.Terminals["t1"].Foreground
	if _, ok := v.apply("event", []byte(`{"seq":1,"type":"foreground","terminal":"t1","data":{"name":"private","pid":99}}`)); !ok {
		t.Fatal("replacement rejected")
	}
	second := v.Terminals["t1"].Foreground
	if first == nil || first.Name != "" || first.PID != 88 || second == nil || second.Name != "" || second.PID != 99 {
		t.Fatalf("want two distinct anonymous foreground programs, got %+v and %+v", first, second)
	}
}

func TestObservationForegroundAndSilentPrograms(t *testing.T) {
	var v Observation
	if !v.replace([]byte(`{"seq":0,"terminals":[{"address":"t1","state":"live","created_ms":22,"pid":77,"status":null,"reported":true,"labels":{"cenci":"123-private-prompt"},"template":"secret","foreground":{"name":"secret","cwd":"secret"}}]}`)) {
		t.Fatal("silent record rejected")
	}
	if row := v.Terminals["t1"]; row.Status != nil || row.Foreground != nil || row.Labels.Cenci != "" || row.Template != "" {
		t.Fatalf("silent shell became an agent: %+v", row)
	}
	for i, data := range []string{`{"name":"codex","pid":123,"argv":["secret"],"cwd":"secret"}`, "null"} {
		raw := fmt.Sprintf(`{"seq":%d,"type":"foreground","terminal":"t1","data":%s}`, i+1, data)
		if _, ok := v.apply("event", []byte(raw)); !ok {
			t.Fatal("foreground rejected")
		}
		proc := v.Terminals["t1"].Foreground
		if i == 0 && (proc == nil || proc.Name != "codex" || proc.PID != 123) || i == 1 && proc != nil {
			t.Fatalf("foreground disappeared or lingered: %+v", proc)
		}
	}
}

func TestPartialStatusPreservesHelperUntilExplicitClear(t *testing.T) {
	var v Observation
	if !v.replace([]byte(sample)) {
		t.Fatal("bad fixture")
	}
	_, ok := v.apply("event", []byte(`{"seq":6,"type":"status","terminal":"t3","data":{"status":{"app":"codex","state":"done"}}}`))
	row := v.Terminals["t3"]
	if !ok || row.Status.State != "done" || !row.Reported || len(row.Records) != 1 {
		t.Fatalf("omitted helper fields lost: %+v", row)
	}
	_, ok = v.apply("event", []byte(`{"seq":7,"type":"status","terminal":"t3","data":{"records":{}}}`))
	row = v.Terminals["t3"]
	if !ok || row.Status.State != "done" || !row.Reported || len(row.Records) != 0 {
		t.Fatalf("explicit clear lost root or kept helpers: %+v", row)
	}
}

const labelRepo = "9878039a5961a553f8a3ead67c246caa" // acme/repo

// snapshotLabels returns the labels observed from a snapshot holding one live
// terminal labeled with cenci and repo.
func snapshotLabels(t *testing.T, cenci, repo string) Labels {
	t.Helper()
	var v Observation
	row := fmt.Appendf(nil, `{"seq":1,"terminals":[{"address":"t1","state":"live","created_ms":22,"pid":77,"labels":{"cenci":%q,"cenci.repo":%q,"cenci.agent":"claude"}}]}`, cenci, repo)
	if !v.replace(row) {
		t.Fatalf("snapshot rejected for label %q", cenci)
	}
	return v.Terminals["t1"].Labels
}

func TestSnapshotKeepsWorkflowLabels(t *testing.T) {
	for _, name := range []string{
		"42-refine-d782c874", "42-implement-d782c874", "42-ci-repair-d782c874",
		"42-merge-repair-d782c874", "42-babysit-review-d782c874",
		"42-refine", "42-implement", "42-design", "42-plan", "42-review",
		"42-ci-repair", "42-merge-repair", "42-babysit-review",
	} {
		t.Run(name, func(t *testing.T) {
			want := Labels{Cenci: name, Repo: labelRepo, Agent: "claude"}
			if got := snapshotLabels(t, name, labelRepo); got != want {
				t.Fatalf("labels = %+v, want %+v", got, want)
			}
		})
	}
}

func TestSnapshotClearsUnrecognizedWorkflowLabels(t *testing.T) {
	for _, name := range []string{
		"42-implement-d782c87", "42-implement-d782c8740", "42-implement-D782C874",
		"42-implement-password", "42-implement-d782c874-private",
		"42-design-d782c874", "42-plan-d782c874", "42-review-d782c874",
		"42-bogus-d782c874", "042-implement-d782c874",
	} {
		t.Run(name, func(t *testing.T) {
			if got := snapshotLabels(t, name, labelRepo); got != (Labels{}) {
				t.Fatalf("labels = %+v, want all cleared", got)
			}
		})
	}
}

func TestSnapshotClearsOnlyMalformedRepoOfSuffixedLabel(t *testing.T) {
	want := Labels{Cenci: "42-implement-d782c874", Agent: "claude"}
	if got := snapshotLabels(t, want.Cenci, "acme/repo"); got != want {
		t.Fatalf("labels = %+v, want %+v", got, want)
	}
}

func TestLabelsEventKeepsSuffixedWorkflowLabel(t *testing.T) {
	var v Observation
	if !v.replace([]byte(`{"seq":1,"terminals":[{"address":"t1","state":"live","created_ms":22,"pid":77}]}`)) {
		t.Fatal("snapshot rejected")
	}
	if got := v.Terminals["t1"].Labels; got != (Labels{}) {
		t.Fatalf("row already has labels: %+v", got)
	}
	raw := `{"seq":2,"type":"labels","terminal":"t1","data":{"labels":{"cenci":"42-implement-d782c874","cenci.repo":"` + labelRepo + `","cenci.agent":"claude"}}}`
	if _, ok := v.apply("event", []byte(raw)); !ok {
		t.Fatal("labels event rejected")
	}
	want := Labels{Cenci: "42-implement-d782c874", Repo: labelRepo, Agent: "claude"}
	if got := v.Terminals["t1"].Labels; got != want {
		t.Fatalf("labels = %+v, want %+v", got, want)
	}
}

// The facts the observer keeps about a local root program (#2099): when its
// state last changed, when it last started working and how its turn ended. These
// are unit tests because a daemon test cannot see the transitions the observer's
// coalescing hides.
type turnFacts struct {
	Status, Working uint64
	End             string
}

func factsOf(row ObservedTerminal) turnFacts {
	return turnFacts{row.StatusMS, row.WorkingMS, row.TurnEnd}
}

// statusStamp is the status_ms member Core sends, none for 0.
func statusStamp(ms uint64) string {
	if ms == 0 {
		return ""
	}
	return fmt.Sprintf(`,"status_ms":%d`, ms)
}

// reportRow is a live terminal whose program has been in state since ms.
func reportRow(address string, created, pid int, state string, ms uint64) string {
	return fmt.Sprintf(`{"address":%q,"state":"live","created_ms":%d,"pid":%d,"status":{"app":"claude-code","state":%q}%s}`,
		address, created, pid, state, statusStamp(ms))
}

func applyNext(t *testing.T, v *Observation, kind, address, data string) {
	t.Helper()
	raw := fmt.Sprintf(`{"seq":%d,"type":%q,"terminal":%q,"data":%s}`, v.seq+1, kind, address, data)
	if _, ok := v.apply("event", []byte(raw)); !ok {
		t.Fatalf("rejected: %s", raw)
	}
}

// sendStatus applies a status event in the form Core 0.1.23 sends it.
func sendStatus(t *testing.T, v *Observation, address, state string, ms uint64) {
	t.Helper()
	applyNext(t, v, "status", address, fmt.Sprintf(`{"status":{"app":"claude-code","state":%q},"records":{},"reported":true%s}`, state, statusStamp(ms)))
}

type stateAt struct {
	state string
	ms    uint64
}

// reporting is a view whose terminal t1 went through the reports.
func reporting(t *testing.T, reports ...stateAt) *Observation {
	t.Helper()
	v := &Observation{}
	if !v.replace([]byte(`{"seq":1,"terminals":[{"address":"t1","state":"live","created_ms":22,"pid":77,"status":null}]}`)) {
		t.Fatal("snapshot rejected")
	}
	for _, r := range reports {
		sendStatus(t, v, "t1", r.state, r.ms)
	}
	return v
}

func missedRow(t *testing.T, v *Observation, row string) {
	t.Helper()
	if _, ok := v.apply("missed", fmt.Appendf(nil, `{"seq":%d,"terminals":[%s]}`, v.seq+10, row)); !ok {
		t.Fatalf("missed rejected: %s", row)
	}
}

func TestObservationKeepsHowTheLastTurnEnded(t *testing.T) {
	working, idle, done := stateAt{"working", 100}, stateAt{"idle", 300}, stateAt{"done", 200}
	for _, tt := range []struct {
		name    string
		reports []stateAt
		want    turnFacts
	}{
		{"working", []stateAt{working}, turnFacts{100, 100, ""}},
		{"working then idle", []stateAt{working, idle}, turnFacts{300, 100, "idle"}},
		{"working then done", []stateAt{working, done}, turnFacts{200, 100, "done"}},
		{"done then idle", []stateAt{working, done, idle}, turnFacts{300, 100, "done"}},
		{"idle twice", []stateAt{working, {"idle", 200}, idle}, turnFacts{300, 100, "idle"}},
		{"working again", []stateAt{working, {"idle", 200}, {"working", 300}}, turnFacts{300, 300, ""}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := factsOf(reporting(t, tt.reports...).Terminals["t1"]); got != tt.want {
				t.Fatalf("facts = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// Only working then idle was observed as an interruption (#2098).
func TestObservationIdleAfterAQuestionIsNoInterruption(t *testing.T) {
	for name, tt := range map[string]struct {
		reports []stateAt
		working uint64
	}{
		"blocked then idle":          {[]stateAt{{"blocked", 200}, {"idle", 300}}, 0},
		"working, blocked then idle": {[]stateAt{{"working", 100}, {"blocked", 200}, {"idle", 300}}, 100},
		"done, blocked then idle":    {[]stateAt{{"working", 100}, {"done", 150}, {"blocked", 200}, {"idle", 300}}, 100},
	} {
		t.Run(name, func(t *testing.T) {
			got := factsOf(reporting(t, tt.reports...).Terminals["t1"])
			if got.Status != 300 || got.Working != tt.working {
				t.Errorf("facts = %+v, want status 300 and working %d", got, tt.working)
			}
			if got.End == "idle" || got.End == "done" {
				t.Errorf("turn end = %q, want neither an interruption nor a completed turn", got.End)
			}
		})
	}
}

func TestObservationKeepsRootFactsAcrossOtherReports(t *testing.T) {
	v := reporting(t, stateAt{"working", 100}, stateAt{"idle", 200})
	want := turnFacts{200, 100, "idle"}
	check := func(step string) {
		t.Helper()
		if got := factsOf(v.Terminals["t1"]); got != want {
			t.Fatalf("%s: facts = %+v, want %+v", step, got, want)
		}
	}
	check("interrupted")
	// A child report repeats the root's word and its time.
	applyNext(t, v, "status", "t1", `{"status":{"app":"claude-code","state":"idle"},"status_ms":200,"records":{"one":{"app":"claude-code","state":"done"}},"reported":true}`)
	check("child report")
	applyNext(t, v, "status", "t1", `{"records":{}}`)
	check("records only")
	applyNext(t, v, "status", "t1", `{"status":{"app":"claude-code","state":"idle"}}`)
	check("no status_ms")
	applyNext(t, v, "turn", "t1", `{"turn":4,"state":"idle"}`)
	check("turn event")
}

func TestObservationFirstSnapshotFacts(t *testing.T) {
	var v Observation
	if !v.replace([]byte(`{"seq":1,"terminals":[` + reportRow("t1", 22, 77, "working", 100) + `,` + reportRow("t2", 23, 78, "idle", 100) + `]}`)) {
		t.Fatal("snapshot rejected")
	}
	if got := factsOf(v.Terminals["t1"]); got != (turnFacts{100, 100, ""}) {
		t.Errorf("working row = %+v, want its work since 100", got)
	}
	if got := factsOf(v.Terminals["t2"]); got != (turnFacts{100, 0, ""}) {
		t.Errorf("idle row = %+v, want an unseen ending", got)
	}
}

// A missed snapshot replaces the rows. What the observer saw of the same process
// still holds only as far as the state has not changed.
func TestObservationMissedSnapshotCarriesOnlyWhatStillHolds(t *testing.T) {
	for _, tt := range []struct {
		name  string
		state string
		ms    uint64
		want  turnFacts
	}{
		{"unchanged", "idle", 200, turnFacts{200, 100, "idle"}},
		{"idle changed meanwhile", "idle", 300, turnFacts{300, 100, ""}},
		{"done meanwhile", "done", 300, turnFacts{300, 100, "done"}},
		{"working meanwhile", "working", 300, turnFacts{300, 300, ""}},
		{"no time any more", "idle", 0, turnFacts{0, 100, ""}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			v := reporting(t, stateAt{"working", 100}, stateAt{"idle", 200})
			missedRow(t, v, reportRow("t1", 22, 77, tt.state, tt.ms))
			if got := factsOf(v.Terminals["t1"]); got != tt.want {
				t.Fatalf("facts = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// Without a time, an equal status_ms is no proof that nothing happened.
func TestObservationNeverCarriesATurnEndingWithoutATime(t *testing.T) {
	v := reporting(t, stateAt{"working", 0}, stateAt{"idle", 0})
	missedRow(t, v, reportRow("t1", 22, 77, "idle", 0))
	if got := factsOf(v.Terminals["t1"]); got != (turnFacts{}) {
		t.Fatalf("facts = %+v, want none", got)
	}
}

func TestObservationAnotherProcessInheritsNoFacts(t *testing.T) {
	for name, replace := range map[string]func(*testing.T, *Observation){
		"restarted": func(t *testing.T, v *Observation) {
			applyNext(t, v, "restarted", "t1", `{"address":"t1","state":"live","pid":33,"created_ms":22,"status":{"app":"claude-code","state":"idle"},"status_ms":200}`)
		},
		"missed with another pid": func(t *testing.T, v *Observation) {
			missedRow(t, v, reportRow("t1", 22, 33, "idle", 200))
		},
		"missed with another terminal": func(t *testing.T, v *Observation) {
			missedRow(t, v, reportRow("t1", 23, 77, "idle", 200))
		},
	} {
		t.Run(name, func(t *testing.T) {
			v := reporting(t, stateAt{"working", 100}, stateAt{"idle", 200})
			if got := factsOf(v.Terminals["t1"]); got != (turnFacts{200, 100, "idle"}) {
				t.Fatalf("facts before = %+v, nothing to inherit", got)
			}
			replace(t, v)
			if got := factsOf(v.Terminals["t1"]); got != (turnFacts{200, 0, ""}) {
				t.Fatalf("facts = %+v, want only the new process's time", got)
			}
		})
	}
}

// confirmMirrors compares a peer's rows with reflect.DeepEqual, and only local
// runs are owned.
func TestObservationRemoteRowsCarryNoFacts(t *testing.T) {
	var v Observation
	rows := reportRow("t3", 22, 77, "working", 100) + `,` + reportRow("box/t3", 23, 78, "working", 100)
	if !v.replace([]byte(`{"seq":1,"terminals":[` + rows + `]}`)) {
		t.Fatal("snapshot rejected")
	}
	check := func(step string, local turnFacts) {
		t.Helper()
		if got := factsOf(v.Terminals["box/t3"]); got != (turnFacts{}) {
			t.Fatalf("%s: remote facts = %+v, want none", step, got)
		}
		if got := factsOf(v.Terminals["t3"]); got != local {
			t.Fatalf("%s: local facts = %+v, want %+v", step, got, local)
		}
	}
	check("snapshot", turnFacts{100, 100, ""})
	sendStatus(t, &v, "box/t3", "idle", 200)
	sendStatus(t, &v, "t3", "idle", 200)
	check("events", turnFacts{200, 100, "idle"})
	rows = reportRow("t3", 22, 77, "idle", 200) + `,` + reportRow("box/t3", 23, 78, "idle", 200)
	if _, ok := v.apply("missed", []byte(`{"seq":20,"terminals":[`+rows+`]}`)); !ok {
		t.Fatal("missed rejected")
	}
	check("missed", turnFacts{200, 100, "idle"})
}

func TestOversizeHelperListRejected(t *testing.T) {
	var v Observation
	row := `{"address":"t1","state":"live","created_ms":22,"pid":1,"records":{`
	for i := range 257 {
		row += fmt.Sprintf(`"%d":{"state":"working"},`, i)
	}
	row = strings.TrimSuffix(row, ",") + "}}"
	if v.replace([]byte(`{"seq":1,"terminals":[` + row + `]}`)) {
		t.Fatal("accepted over 256 helpers")
	}
}
