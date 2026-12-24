package watch_test

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

// -- StatusSummary.Escalated (#826) -----------------------------------------

// TestStatusSummary_EscalatedWireKey locks in the JSON key "escalated" for
// the new counter, distinct from the pre-existing "need_input" key -- the
// exact naming asymmetry the plan calls out (label "Input Needed", internal
// counter "Escalated"/"escalated", deliberately NOT "input_needed" so it
// cannot be confused with NeedInput/"need_input" at a glance).
func TestStatusSummary_EscalatedWireKey(t *testing.T) {
	data, err := json.Marshal(watch.StatusSummary{NeedInput: 1, Escalated: 2})
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if !strings.Contains(string(data), `"escalated":2`) {
		t.Errorf("marshaled summary = %s, want an %q key", data, `"escalated":2`)
	}
	if !strings.Contains(string(data), `"need_input":1`) {
		t.Errorf("marshaled summary = %s, want the pre-existing %q key preserved", data, `"need_input":1`)
	}
}

// -- WindowState.Socket (#1429) ---------------------------------------------

// A window on the default server (an empty socket) carries no "socket" key, so
// a snapshot is byte-identical to one from a daemon that predates the field.
// This is a JSON-shape unit test on purpose: an integration test decoding into
// the same struct cannot catch a tag or omitempty typo.
func TestWindowState_SocketOmittedWhenEmpty(t *testing.T) {
	data, err := json.Marshal(watch.WindowState{Session: "main", WindowIndex: "0", PaneID: "%5", Status: "idle"})
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if strings.Contains(string(data), `"socket"`) {
		t.Errorf("marshaled window = %s, want no %q key when Socket is empty", data, "socket")
	}
}

// A window on a named server surfaces its socket under the wire key "socket".
func TestWindowState_SocketPresentWhenSet(t *testing.T) {
	const socket = "/run/user/1000/tmux-1000/work"
	data, err := json.Marshal(watch.WindowState{Session: "main", WindowIndex: "0", PaneID: "%5", Status: "idle", Socket: socket})
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if want := `"socket":"` + socket + `"`; !strings.Contains(string(data), want) {
		t.Errorf("marshaled window = %s, want %s", data, want)
	}

	var back watch.WindowState
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	if back.Socket != socket {
		t.Errorf("round-tripped Socket = %q, want %q", back.Socket, socket)
	}
}

// A snapshot from an older daemon has no "socket" key and still decodes, with an
// empty Socket (the default server), leaving every other field intact.
func TestWindowState_OlderSnapshotWithoutSocketDecodes(t *testing.T) {
	const older = `{"session":"main","window_index":"2","pane_id":"%7","window_name":"42-implement","task_name":"t","status":"running","manually_named":false}`
	var w watch.WindowState
	if err := json.Unmarshal([]byte(older), &w); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	if w.Socket != "" {
		t.Errorf("Socket = %q, want empty for a snapshot without the key", w.Socket)
	}
	if w.Session != "main" || w.WindowIndex != "2" || w.PaneID != "%7" || w.WindowName != "42-implement" || w.Status != "running" {
		t.Errorf("decoded window = %+v, want the older fields intact", w)
	}
}

// -- StateSnapshot.Dispatch (#219) -----------------------------------------

// TestStateSnapshot_DispatchOmittedWhenNil locks in that a nil Dispatch field
// leaves the "dispatch" key out of the marshaled JSON entirely, so every
// existing NDJSON consumer of StateSnapshot (predating this field) is
// completely unaffected until #220 wires up live population.
func TestStateSnapshot_DispatchOmittedWhenNil(t *testing.T) {
	snap := watch.StateSnapshot{Timestamp: "t1", Summary: watch.StatusSummary{Total: 1}}

	data, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if strings.Contains(string(data), `"dispatch"`) {
		t.Errorf("marshaled snapshot = %s, want no %q key when Dispatch is nil", data, "dispatch")
	}
}

// TestStateSnapshot_DispatchKeyPresentWhenPopulated locks in that a non-nil
// Dispatch field surfaces as a top-level "dispatch" key alongside the
// existing StateSnapshot keys.
func TestStateSnapshot_DispatchKeyPresentWhenPopulated(t *testing.T) {
	snap := watch.StateSnapshot{
		Timestamp: "t1",
		Summary:   watch.StatusSummary{Total: 1},
		Dispatch:  &watch.DispatchState{Enabled: true},
	}

	data, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}

	var got map[string]json.RawMessage
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	if _, ok := got["dispatch"]; !ok {
		t.Fatalf("marshaled snapshot = %s, want a %q key when Dispatch is populated", data, "dispatch")
	}
	if _, ok := got["timestamp"]; !ok {
		t.Errorf("marshaled snapshot = %s, want the pre-existing %q key preserved", data, "timestamp")
	}
	if _, ok := got["summary"]; !ok {
		t.Errorf("marshaled snapshot = %s, want the pre-existing %q key preserved", data, "summary")
	}
}

// -- DispatchState wire shape (#219) ----------------------------------------

// TestDispatchState_ZeroValueOmitsEmptyFields locks in the exact tagged JSON
// shape for a zero-value DispatchState: Interval, LastRunAt, LastError, and
// ResolveError (#446) carry omitempty and must be absent, while the
// remaining fields (including the falsy bools and zero ints, which have no
// omitempty tag) must still be present.
func TestDispatchState_ZeroValueOmitsEmptyFields(t *testing.T) {
	data, err := json.Marshal(watch.DispatchState{})
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	want := `{"enabled":false,"daemon_running":false,"pass_running":false,"last_dispatched":0,"last_skipped":0}`
	if string(data) != want {
		t.Errorf("zero-value DispatchState JSON = %s, want %s", data, want)
	}
}

// TestDispatchState_MarshalsAllTaggedFields locks in the exact tagged JSON
// shape for a fully populated DispatchState, so #220's daemon-side population
// can rely on this wire format staying stable. ResolveError (#446) is
// populated here too, locking in its "resolve_error" wire key.
func TestDispatchState_MarshalsAllTaggedFields(t *testing.T) {
	state := watch.DispatchState{
		Enabled:        true,
		DaemonRunning:  true,
		Interval:       "5m",
		PassRunning:    true,
		LastRunAt:      "2026-07-13T00:00:00Z",
		LastDispatched: 2,
		LastSkipped:    1,
		LastError:      "boom",
		ResolveError:   "read snapshot: unexpected end of JSON input",
	}

	data, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	want := `{"enabled":true,"daemon_running":true,"interval":"5m","pass_running":true,"last_run_at":"2026-07-13T00:00:00Z","last_dispatched":2,"last_skipped":1,"last_error":"boom","resolve_error":"read snapshot: unexpected end of JSON input"}`
	if string(data) != want {
		t.Errorf("populated DispatchState JSON = %s, want %s", data, want)
	}
}

// -- DispatchState.Stalled (#1710) --------------------------------------------

// TestDispatchState_StalledWireShape pins the new field's wire keys and that it
// is absent (not null, not []) when no repo is stalled, so an older reader and a
// healthy snapshot are byte-identical to before.
func TestDispatchState_StalledWireShape(t *testing.T) {
	healthy, err := json.Marshal(watch.DispatchState{Enabled: true, Stalled: []watch.DispatchStall{}})
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if strings.Contains(string(healthy), "stalled") {
		t.Errorf("DispatchState with no stalled repo = %s, want no stalled key", healthy)
	}

	state := watch.DispatchState{Stalled: []watch.DispatchStall{{
		Repo:    "o/r",
		Session: "work",
		Socket:  "/tmp/tmux-1000/cenci",
		Recover: "cenci up from the o/r checkout",
	}}}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	want := `{"enabled":false,"daemon_running":false,"pass_running":false,"last_dispatched":0,"last_skipped":0,"stalled":[{"repo":"o/r","session":"work","socket":"/tmp/tmux-1000/cenci","recover":"cenci up from the o/r checkout"}]}`
	if string(data) != want {
		t.Errorf("stalled DispatchState JSON = %s, want %s", data, want)
	}

	var back watch.DispatchState
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	if !reflect.DeepEqual(back.Stalled, state.Stalled) {
		t.Errorf("round trip Stalled = %+v, want %+v", back.Stalled, state.Stalled)
	}
}

// -- StateSnapshot.OwnedIncomplete (#2062) ----------------------------------

// The ownedIncomplete key is absent when false and exactly true when set, and a
// line without it, as an older daemon sends, decodes to false. A unit test
// because decoding into the same struct elsewhere cannot catch a tag or
// omitempty typo.
func TestStateSnapshot_OwnedIncompleteWireShape(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value bool
		want  string // "" means the key must be absent
	}{
		{"a complete owned set omits the key", false, ""},
		{"a possibly incomplete owned set says true", true, "true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, err := json.Marshal(watch.StateSnapshot{Timestamp: "t1", OwnedIncomplete: tc.value})
			if err != nil {
				t.Fatalf("json.Marshal: %v", err)
			}
			var top map[string]json.RawMessage
			if err := json.Unmarshal(data, &top); err != nil {
				t.Fatalf("json.Unmarshal: %v", err)
			}
			if raw, present := top["ownedIncomplete"]; present != (tc.want != "") || string(raw) != tc.want {
				t.Fatalf("snapshot = %s, want ownedIncomplete %q (empty: no key)", data, tc.want)
			}
			var back watch.StateSnapshot
			if err := json.Unmarshal(data, &back); err != nil {
				t.Fatalf("json.Unmarshal snapshot: %v", err)
			}
			if back.OwnedIncomplete != tc.value {
				t.Errorf("round-tripped OwnedIncomplete = %v, want %v", back.OwnedIncomplete, tc.value)
			}
		})
	}
	t.Run("a line without the key decodes to false", func(t *testing.T) {
		const older = `{"timestamp":"t1","windows":[],"summary":{"total":0}}`
		var snap watch.StateSnapshot
		if err := json.Unmarshal([]byte(older), &snap); err != nil {
			t.Fatalf("json.Unmarshal: %v", err)
		}
		if snap.OwnedIncomplete || snap.Timestamp != "t1" {
			t.Errorf("decoded = %+v, want OwnedIncomplete false and the other fields kept", snap)
		}
	})
}

// -- StateSnapshot.BabysitRecovery (#1850) ----------------------------------

// P15: the babysitRecovery object carries the three counts and one entry per pending
// or blocked PR, is absent until a scan completed, keeps entries an array when there
// are none, shows stale only when set, and decodes back into the same value.
func TestStateSnapshot_BabysitRecoveryWireShape(t *testing.T) {
	entry := watch.BabysitRecoveryEntry{Repo: "o/r", PR: "42", Outcome: "blocked", Reason: "launch target missing", NextAction: "cenci babysit reset 42"}
	entryJSON := map[string]any{"repo": "o/r", "pr": "42", "outcome": "blocked", "reason": "launch target missing", "nextAction": "cenci babysit reset 42"}
	cases := []struct {
		name string
		rec  *watch.BabysitRecovery
		want map[string]any // nil: the key must be absent
	}{
		{"absent before the first scan completes", nil, nil},
		{"an empty summary keeps entries an array", &watch.BabysitRecovery{Entries: []watch.BabysitRecoveryEntry{}},
			map[string]any{"pending": 0.0, "recovered": 0.0, "blocked": 0.0, "entries": []any{}}},
		{"counts and one entry per pending or blocked PR", &watch.BabysitRecovery{Pending: 1, Recovered: 2, Blocked: 1, Entries: []watch.BabysitRecoveryEntry{entry}},
			map[string]any{"pending": 1.0, "recovered": 2.0, "blocked": 1.0, "entries": []any{entryJSON}}},
		{"a stale summary says so", &watch.BabysitRecovery{Stale: true, Entries: []watch.BabysitRecoveryEntry{}},
			map[string]any{"pending": 0.0, "recovered": 0.0, "blocked": 0.0, "stale": true, "entries": []any{}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data, err := json.Marshal(watch.StateSnapshot{Timestamp: "t1", BabysitRecovery: tc.rec})
			if err != nil {
				t.Fatalf("json.Marshal: %v", err)
			}
			var top map[string]json.RawMessage
			if err := json.Unmarshal(data, &top); err != nil {
				t.Fatalf("json.Unmarshal: %v", err)
			}
			raw, present := top["babysitRecovery"]
			if tc.want == nil {
				if present {
					t.Fatalf("snapshot = %s, want no babysitRecovery key", data)
				}
				return
			}
			if !present {
				t.Fatalf("snapshot = %s, want a babysitRecovery key", data)
			}
			var got map[string]any
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatalf("json.Unmarshal object: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("babysitRecovery = %s, want %v", raw, tc.want)
			}
			var back watch.StateSnapshot
			if err := json.Unmarshal(data, &back); err != nil {
				t.Fatalf("json.Unmarshal snapshot: %v", err)
			}
			if !reflect.DeepEqual(back.BabysitRecovery, tc.rec) {
				t.Errorf("round trip = %+v, want %+v", back.BabysitRecovery, tc.rec)
			}
		})
	}
}

// Equal is what the daemon compares a new summary with the broadcast one by, so a
// difference it misses is a change that is never sent. Nil-safe, and an empty Entries
// equals a nil one (a summary never carries nil, but the wire cannot tell them apart).
func TestBabysitRecovery_Equal(t *testing.T) {
	entry := watch.BabysitRecoveryEntry{Repo: "o/r", PR: "42", Outcome: "blocked", Reason: "launch target missing", NextAction: "cenci babysit reset 42"}
	base := func() *watch.BabysitRecovery {
		return &watch.BabysitRecovery{Pending: 1, Recovered: 2, Blocked: 3, Stale: true, Entries: []watch.BabysitRecoveryEntry{entry}}
	}
	with := func(change func(*watch.BabysitRecovery)) *watch.BabysitRecovery {
		r := base()
		change(r)
		return r
	}
	cases := []struct {
		name string
		a, b *watch.BabysitRecovery
		want bool
	}{
		{"nil and nil", nil, nil, true},
		{"nil and a summary", nil, base(), false},
		{"a summary and nil", base(), nil, false},
		{"the same summary", base(), base(), true},
		{"a different pending count", base(), with(func(r *watch.BabysitRecovery) { r.Pending++ }), false},
		{"a different recovered count", base(), with(func(r *watch.BabysitRecovery) { r.Recovered++ }), false},
		{"a different blocked count", base(), with(func(r *watch.BabysitRecovery) { r.Blocked++ }), false},
		{"a different stale marker", base(), with(func(r *watch.BabysitRecovery) { r.Stale = false }), false},
		{"an entry fewer", base(), with(func(r *watch.BabysitRecovery) { r.Entries = nil }), false},
		{"an entry more", base(), with(func(r *watch.BabysitRecovery) { r.Entries = append(r.Entries, entry) }), false},
		{"a different entry repo", base(), with(func(r *watch.BabysitRecovery) { r.Entries[0].Repo = "o/other" }), false},
		{"a different entry pr", base(), with(func(r *watch.BabysitRecovery) { r.Entries[0].PR = "43" }), false},
		{"a different entry outcome", base(), with(func(r *watch.BabysitRecovery) { r.Entries[0].Outcome = "pending" }), false},
		{"a different entry reason", base(), with(func(r *watch.BabysitRecovery) { r.Entries[0].Reason = "other" }), false},
		{"a different entry next action", base(), with(func(r *watch.BabysitRecovery) { r.Entries[0].NextAction = "other" }), false},
		{"nil and empty entries", &watch.BabysitRecovery{}, &watch.BabysitRecovery{Entries: []watch.BabysitRecoveryEntry{}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.a.Equal(tc.b); got != tc.want {
				t.Errorf("a.Equal(b) = %v, want %v\na = %+v\nb = %+v", got, tc.want, tc.a, tc.b)
			}
		})
	}
}

// A field added to BabysitRecovery that Equal ignores would silently stop broadcasts
// for changes in it. This changes each field in turn by reflection, so the new field
// fails here until Equal covers it (and a field of a kind this test cannot change fails
// the test too, rather than passing without being checked).
func TestBabysitRecovery_EqualComparesEveryField(t *testing.T) {
	typ := reflect.TypeFor[watch.BabysitRecovery]()
	for i := range typ.NumField() {
		field := typ.Field(i)
		t.Run(field.Name, func(t *testing.T) {
			a := &watch.BabysitRecovery{Entries: []watch.BabysitRecoveryEntry{{Repo: "o/r"}}}
			b := &watch.BabysitRecovery{Entries: []watch.BabysitRecoveryEntry{{Repo: "o/r"}}}
			if !a.Equal(b) {
				t.Fatalf("two identical summaries differ: %+v and %+v", a, b)
			}
			v := reflect.ValueOf(b).Elem().Field(i)
			switch v.Kind() {
			case reflect.Int:
				v.SetInt(v.Int() + 1)
			case reflect.Bool:
				v.SetBool(!v.Bool())
			case reflect.Slice:
				v.Set(reflect.Append(v, reflect.Zero(v.Type().Elem())))
			default:
				t.Fatalf("field %s is a %s, which this test cannot change: extend it", field.Name, v.Kind())
			}
			if a.Equal(b) {
				t.Errorf("Equal ignores %s: %+v equals %+v", field.Name, a, b)
			}
		})
	}
}

// -- WindowState.NativeMeasurement (#1450) ----------------------------------

func ptr[T any](v T) *T { return &v }

// nativeFixture is a fully populated measurement: every optional key is
// present, so a key-set assertion sees the whole wire shape.
func nativeFixture() *watch.NativeMeasurement {
	return &watch.NativeMeasurement{
		MeasuredAt:    "2026-11-08T11:59:00Z",
		Source:        "claude-mods",
		ClaudeVersion: "2.1.0",
		Context: &watch.NativeContext{
			Tokens:     ptr(int64(250000)),
			Window:     ptr(int64(200000)),
			Percent:    ptr(125.0),
			OverWindow: true,
		},
		Quota: []watch.NativeQuotaWindow{
			{Kind: "five_hour", PercentUsed: ptr(42.5), ResetsAt: "2026-11-08T15:00:00Z"},
		},
		Missing: []string{"claude_version"},
		Invalid: []string{},
	}
}

func snapshotWithNative(m *watch.NativeMeasurement) watch.StateSnapshot {
	return watch.StateSnapshot{
		Timestamp: "2026-11-08T12:00:00Z",
		Windows: []watch.WindowState{{
			Session: "main", WindowIndex: "0", WindowName: "42-implement",
			TaskName: "t", Status: "running", NativeMeasurement: m,
		}},
		Summary: watch.StatusSummary{Total: 1, Running: 1},
	}
}

func jsonKeys(t *testing.T, raw []byte) []string {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("decode object %s: %v", raw, err)
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func wantKeys(t *testing.T, what string, raw []byte, want ...string) {
	t.Helper()
	sort.Strings(want)
	if got := jsonKeys(t, raw); !reflect.DeepEqual(got, want) {
		t.Errorf("%s keys = %v, want %v (in %s)", what, got, want, raw)
	}
}

// allKeys collects every object key at any depth.
func allKeys(v any, out *[]string) {
	switch x := v.(type) {
	case map[string]any:
		for k, child := range x {
			*out = append(*out, k)
			allKeys(child, out)
		}
	case []any:
		for _, child := range x {
			allKeys(child, out)
		}
	}
}

// TestWindowState_NativeMeasurementWireShape pins P2 and P6: the measurement
// sits under a per-window native_measurement object with separate context and
// quota members, and the snapshot gains no other key.
func TestWindowState_NativeMeasurementWireShape(t *testing.T) {
	data, err := json.Marshal(snapshotWithNative(nativeFixture()))
	if err != nil {
		t.Fatal(err)
	}

	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		t.Fatal(err)
	}
	wantKeys(t, "StateSnapshot", data, "timestamp", "windows", "summary")

	var windows []json.RawMessage
	if err := json.Unmarshal(top["windows"], &windows); err != nil || len(windows) != 1 {
		t.Fatalf("windows = %s, err %v", top["windows"], err)
	}
	wantKeys(t, "WindowState", windows[0],
		"session", "window_index", "window_name", "task_name", "status", "manually_named", "native_measurement")

	var win map[string]json.RawMessage
	if err := json.Unmarshal(windows[0], &win); err != nil {
		t.Fatal(err)
	}
	nm := win["native_measurement"]
	wantKeys(t, "native_measurement", nm,
		"measured_at", "source", "claude_version", "context", "quota", "missing", "invalid")

	var parts map[string]json.RawMessage
	if err := json.Unmarshal(nm, &parts); err != nil {
		t.Fatal(err)
	}
	wantKeys(t, "context", parts["context"], "tokens", "window", "percent", "over_window")

	var quota []json.RawMessage
	if err := json.Unmarshal(parts["quota"], &quota); err != nil || len(quota) != 1 {
		t.Fatalf("quota = %s, err %v", parts["quota"], err)
	}
	wantKeys(t, "quota entry", quota[0], "kind", "percent_used", "resets_at")
}

// TestStateSnapshot_NativeMeasurementCarriesNoAccountOrAggregateKey pins P6:
// measurements are per window only. No key anywhere in the encoded snapshot may
// name an account, profile, fleet, organisation, user or aggregate.
func TestStateSnapshot_NativeMeasurementCarriesNoAccountOrAggregateKey(t *testing.T) {
	data, err := json.Marshal(snapshotWithNative(nativeFixture()))
	if err != nil {
		t.Fatal(err)
	}
	var decoded any
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	var keys []string
	allKeys(decoded, &keys)
	if !contains(keys, "native_measurement") {
		t.Fatalf("precondition: native_measurement missing from %s", data)
	}
	for _, k := range keys {
		for _, banned := range []string{"account", "profile", "fleet", "aggregate", "org", "user", "email", "total_quota", "overall"} {
			if strings.Contains(strings.ToLower(k), banned) {
				t.Errorf("snapshot key %q names %q; native measurements are per window only", k, banned)
			}
		}
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// TestWindowState_NativeMeasurementOmittedWhenNil keeps every pre-#1450 NDJSON
// consumer unaffected: a window without a measurement has no such key.
func TestWindowState_NativeMeasurementOmittedWhenNil(t *testing.T) {
	data, err := json.Marshal(watch.WindowState{Session: "main", Status: "idle"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "native_measurement") {
		t.Errorf("window JSON = %s, want no native_measurement key when nil", data)
	}
}

// TestStateSnapshot_HeadroomKeepsItsShapeAlongsideNativeMeasurement pins P2:
// the existing top-level headroom key, type and values do not change.
func TestStateSnapshot_HeadroomKeepsItsShapeAlongsideNativeMeasurement(t *testing.T) {
	snap := snapshotWithNative(nativeFixture())
	snap.Headroom = map[string]float64{"claude": 0.4}
	data, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		t.Fatal(err)
	}
	if got := string(top["headroom"]); got != `{"claude":0.4}` {
		t.Errorf("headroom = %s, want {\"claude\":0.4}", got)
	}
}

// TestNativeMeasurement_QuotaNullVersusEmptyArray pins the distinction between
// an absent rate_limits key (null) and an empty array ([]).
func TestNativeMeasurement_QuotaNullVersusEmptyArray(t *testing.T) {
	absent := nativeFixture()
	absent.Quota = nil
	empty := nativeFixture()
	empty.Quota = []watch.NativeQuotaWindow{}

	absentJSON, err := json.Marshal(absent)
	if err != nil {
		t.Fatal(err)
	}
	emptyJSON, err := json.Marshal(empty)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(absentJSON), `"quota":null`) {
		t.Errorf("absent quota JSON = %s, want \"quota\":null", absentJSON)
	}
	if !strings.Contains(string(emptyJSON), `"quota":[]`) {
		t.Errorf("empty quota JSON = %s, want \"quota\":[]", emptyJSON)
	}
}

// TestNativeMeasurement_MissingAndInvalidEncodeAsEmptyArrays pins the
// nil-slice JSON rule (watch/docs/go-gotchas.md): an empty list is [], and the
// keys are never omitted, so a consumer can tell "nothing missing" from an old
// daemon.
func TestNativeMeasurement_MissingAndInvalidEncodeAsEmptyArrays(t *testing.T) {
	m := nativeFixture()
	m.Missing = make([]string, 0)
	m.Invalid = make([]string, 0)
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"missing":[]`, `"invalid":[]`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("JSON = %s, want %s", data, want)
		}
	}
	if strings.Contains(string(data), `"missing":null`) || strings.Contains(string(data), `"invalid":null`) {
		t.Errorf("JSON = %s, empty lists must never encode as null", data)
	}
}

// TestNativeMeasurement_RoundTripKeepsRejectedValuesNil pins "a rejected value
// is a nil pointer, never 0" across the wire.
func TestNativeMeasurement_RoundTripKeepsRejectedValuesNil(t *testing.T) {
	m := nativeFixture()
	m.Context = &watch.NativeContext{Window: ptr(int64(200000))}
	data, err := json.Marshal(snapshotWithNative(m))
	if err != nil {
		t.Fatal(err)
	}
	var got watch.StateSnapshot
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	nm := got.Windows[0].NativeMeasurement
	if nm == nil || nm.Context == nil {
		t.Fatalf("decoded snapshot lost the measurement: %s", data)
	}
	if nm.Context.Tokens != nil || nm.Context.Percent != nil {
		t.Errorf("rejected tokens/percent decoded as %v/%v, want nil (not zero)", nm.Context.Tokens, nm.Context.Percent)
	}
	if nm.Context.Window == nil || *nm.Context.Window != 200000 {
		t.Errorf("window = %v, want 200000", nm.Context.Window)
	}
}

// preChangeWindowState and preChangeSnapshot are test-local copies of the
// snapshot structs as they were before #1450, standing in for an old consumer.
type preChangeWindowState struct {
	Session       string `json:"session"`
	WindowIndex   string `json:"window_index"`
	PaneID        string `json:"pane_id,omitempty"`
	WindowName    string `json:"window_name"`
	TaskName      string `json:"task_name"`
	Status        string `json:"status"`
	Agent         string `json:"agent,omitempty"`
	ManuallyNamed bool   `json:"manually_named"`
}

type preChangeSnapshot struct {
	Timestamp string                 `json:"timestamp"`
	Windows   []preChangeWindowState `json:"windows"`
	Summary   watch.StatusSummary    `json:"summary"`
	Headroom  map[string]float64     `json:"headroom,omitempty"`
}

// TestStateSnapshot_NewJSONDecodesIntoPreChangeStruct pins P8 (second half): an
// old consumer decodes a snapshot that carries native_measurement without error
// and keeps every field it knows.
func TestStateSnapshot_NewJSONDecodesIntoPreChangeStruct(t *testing.T) {
	data, err := json.Marshal(snapshotWithNative(nativeFixture()))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"native_measurement"`) {
		t.Fatalf("precondition: snapshot JSON %s carries no native_measurement", data)
	}
	var old preChangeSnapshot
	if err := json.Unmarshal(data, &old); err != nil {
		t.Fatalf("pre-change struct failed to decode a new snapshot: %v", err)
	}
	if len(old.Windows) != 1 || old.Windows[0].WindowName != "42-implement" || old.Windows[0].Status != "running" {
		t.Errorf("pre-change decode = %+v, want the window fields intact", old)
	}
	if old.Summary.Running != 1 {
		t.Errorf("pre-change summary = %+v, want running=1", old.Summary)
	}
}

// TestStateSnapshot_PreChangeJSONDecodesWithNilMeasurement pins P8 (first
// half): a snapshot line from an older daemon has no native_measurement key and
// decodes with a nil measurement.
func TestStateSnapshot_PreChangeJSONDecodesWithNilMeasurement(t *testing.T) {
	old := preChangeSnapshot{
		Timestamp: "2026-11-08T12:00:00Z",
		Windows:   []preChangeWindowState{{Session: "main", WindowIndex: "0", WindowName: "42-implement", TaskName: "t", Status: "idle"}},
		Summary:   watch.StatusSummary{Total: 1, Idle: 1},
	}
	data, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	var got watch.StateSnapshot
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("decode pre-change snapshot: %v", err)
	}
	if len(got.Windows) != 1 {
		t.Fatalf("windows = %d, want 1", len(got.Windows))
	}
	if got.Windows[0].NativeMeasurement != nil {
		t.Errorf("native measurement = %+v, want nil for a pre-change snapshot", got.Windows[0].NativeMeasurement)
	}
}

// -- WindowState owned fields (#1683) ---------------------------------------

// A window with no owned fields marshals byte-identically to the JSON of a
// daemon that predates them. The goldens are JSON-shape pins: an integration
// test decoding into the same struct cannot catch a tag or omitempty typo.
func TestWindowState_NoOwnedFieldsMarshalsAsBefore(t *testing.T) {
	cases := []struct {
		name   string
		window watch.WindowState
		want   string
	}{
		{
			name: "zero value",
			want: `{"session":"","window_index":"","window_name":"","task_name":"","status":"","manually_named":false}`,
		},
		{
			name: "every pre-existing field set",
			window: watch.WindowState{
				Session: "main", WindowIndex: "2", PaneID: "%7", HerdrTerminal: "t1", Socket: "/run/s",
				WindowName: "42-implement", TaskName: "t", Status: "running", Agent: "codex", ManuallyNamed: true,
				ModelSwitches:     []watch.ModelSwitch{{FromModel: "a", ToModel: "b", Source: "auto", Fallback: true}},
				ModelSwitchesMore: 1,
				NativeMeasurement: &watch.NativeMeasurement{MeasuredAt: "2026-11-08T11:59:00Z", Missing: []string{}, Invalid: []string{}},
				Association:       watch.AssociationUnproven,
				SessionID:         "s1",
			},
			want: `{"session":"main","window_index":"2","pane_id":"%7","herdr_terminal":"t1","socket":"/run/s","window_name":"42-implement","task_name":"t","status":"running","agent":"codex","manually_named":true,` +
				`"model_switches":[{"from_model":"a","to_model":"b","source":"auto","subagent":false,"fallback":true}],"model_switches_more":1,` +
				`"native_measurement":{"measured_at":"2026-11-08T11:59:00Z","quota":null,"missing":[],"invalid":[]},"association":"unproven","session_id":"s1"}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data, err := json.Marshal(tc.window)
			if err != nil {
				t.Fatalf("json.Marshal: %v", err)
			}
			if string(data) != tc.want {
				t.Errorf("marshaled window =\n%s\nwant\n%s", data, tc.want)
			}
		})
	}
}

// A fully set owned window round-trips, and owned adds exactly five wire keys.
// The broadcast socket is mounted into sandboxes, so the private launch evidence
// (launch ID, handle, generation) must never gain a key here.
func TestWindowState_OwnedFieldsRoundTrip(t *testing.T) {
	plain := watch.WindowState{Session: "main", WindowIndex: "0", WindowName: "42-refine", Status: "running", Agent: "claude"}
	owned := plain
	owned.Owned = watch.OwnedHerdr
	owned.OwnedStatus = "working"
	owned.Workflow = "refine"
	owned.Model = "opus"
	owned.RepoKey = "0123456789abcdef0123456789abcdef"

	data, err := json.Marshal(owned)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	var back watch.WindowState
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	if !reflect.DeepEqual(back, owned) {
		t.Errorf("round trip = %+v, want %+v", back, owned)
	}

	plainData, err := json.Marshal(plain)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	wantKeys(t, "owned WindowState", data, append(jsonKeys(t, plainData), "owned", "owned_status", "workflow", "model", "repo_key")...)
	for _, want := range []string{`"owned":"herdr"`, `"owned_status":"working"`, `"workflow":"refine"`, `"model":"opus"`, `"repo_key":"0123456789abcdef0123456789abcdef"`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("marshaled window = %s, want %s", data, want)
		}
	}
	for _, k := range jsonKeys(t, data) {
		for _, banned := range []string{"launch", "handle", "generation"} {
			if strings.Contains(k, banned) {
				t.Errorf("owned window key %q names private launch evidence %q", k, banned)
			}
		}
	}
}

// Only the exact Herdr provenance marks an entry as an owned run: any other
// value keeps counting as an ordinary window.
func TestWindowState_IsOwnedRun(t *testing.T) {
	cases := []struct {
		owned string
		want  bool
	}{
		{"herdr", true},
		{"", false},
		{"tmux", false},
		{"Herdr", false},
		{"herdr ", false},
	}
	for _, tc := range cases {
		if got := (watch.WindowState{Owned: tc.owned}).IsOwnedRun(); got != tc.want {
			t.Errorf("WindowState{Owned: %q}.IsOwnedRun() = %v, want %v", tc.owned, got, tc.want)
		}
	}
}

// TestStateSnapshot_NativeMeasurementRoundTrips proves the decode side of the
// public wire contract: what the daemon encodes, a client reads back whole.
func TestStateSnapshot_NativeMeasurementRoundTrips(t *testing.T) {
	want := nativeFixture()
	data, err := json.Marshal(snapshotWithNative(want))
	if err != nil {
		t.Fatal(err)
	}
	var got watch.StateSnapshot
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Windows[0].NativeMeasurement, want) {
		t.Errorf("round trip = %+v, want %+v", got.Windows[0].NativeMeasurement, want)
	}
}
