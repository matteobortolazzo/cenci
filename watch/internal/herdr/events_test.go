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
