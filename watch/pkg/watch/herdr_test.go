package watch_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

func TestHerdrObservationWire(t *testing.T) {
	const local = `{"timestamp":"2026-12-14T10:00:00Z","windows":[{"agent":"claude","status":"running","herdr_terminal":"t3"}],"summary":{"total":1,"running":1}}`
	const observed = `{"stale":false,"refreshed_at":"2026-12-14T10:00:00Z","total":1,"attention":1,"machines":[{"name":"box","local":false,"state":"connected","stale":false,"total":1,"attention":1,"agents":[{"id":"ab","terminal":"box/t3","agent":"codex","name":"42-refine","status":"blocked","helper":false,"stale":false}]}]}`
	var snap watch.StateSnapshot
	if err := json.Unmarshal([]byte(local[:len(local)-1]+`,"herdr":`+observed+"}"), &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.Windows) != 1 || snap.Windows[0].HerdrTerminal != "t3" || snap.Summary != (watch.StatusSummary{Total: 1, Running: 1}) {
		t.Fatalf("local window or counts changed: %+v", snap)
	}
	data, err := json.Marshal(snap.Herdr)
	if err != nil {
		t.Fatal(err)
	}
	var got, want any
	if json.Unmarshal(data, &got) != nil || json.Unmarshal([]byte(observed), &want) != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("observation = %s, want %s", data, observed)
	}
	old, err := json.Marshal(watch.StateSnapshot{Windows: []watch.WindowState{{}}})
	if err != nil || strings.Contains(string(old), "herdr") {
		t.Fatalf("an unconfigured daemon must omit optional fields: %s (%v)", old, err)
	}
}
