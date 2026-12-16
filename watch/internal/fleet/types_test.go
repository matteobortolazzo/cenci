package fleet

import (
	"strings"
	"testing"
)

func TestFleetJSONRefusesAmbiguousReplies(t *testing.T) {
	for _, s := range []string{
		`{"state":"active","state":"idle"}`,
		`{"state":"active","State":"idle"}`,
		`{"state":"unknown","\u017ftate":"idle"}`,
		`{"state":"idle"} {}`, `{"unexpected":"idle"}`, `null`, `{"state":`,
	} {
		if Decode([]byte(s), &Report{}) == nil {
			t.Errorf("accepted %s", s)
		}
	}
	var r Report
	if err := Decode([]byte(`{"state":"idle"}`), &r); err != nil || r.State != Idle {
		t.Errorf("valid reply = %+v, %v", r, err)
	}
}

func TestFleetWireIdentityAndOutcomes(t *testing.T) {
	id := strings.Repeat("a", 32)
	token := strings.Repeat("b", 32)
	req := Request{Version: 1, ID: id, Action: "launch", LaunchID: token,
		Job: Job{Repo: "acme/widget", Ticket: 12, Agent: "codex", Workflow: "implement"}}
	live := Report{Version: 1, ID: id, LaunchID: token, State: Active, Address: "t5"}
	if !req.Valid() || !live.Valid(req) {
		t.Fatal("valid launch or matching reply was rejected")
	}
	withoutReason := Report{Version: 1, ID: id, LaunchID: token, State: "refused"}
	if withoutReason.Valid(req) {
		t.Fatal("accepted a refusal with no reason to release the pending claim")
	}
	for name, change := range map[string]func(*Report){
		"wrong worker":        func(r *Report) { r.ID = token },
		"previous generation": func(r *Report) { r.LaunchID = id },
		"no address":          func(r *Report) { r.Address = "" },
		"nested peer":         func(r *Report) { r.Address = "box/t5" },
		"wrong version":       func(r *Report) { r.Version++ },
		"turn completed":      func(r *Report) { r.State = "done" },
		"exit on spawn":       func(r *Report) { r.State, r.Address = Idle, "" },
	} {
		reply := live
		change(&reply)
		if reply.Valid(req) {
			t.Errorf("accepted %s", name)
		}
	}
	for _, repo := range []string{"acme/..", "bad/repo/X", "acme/.", "acme/widget\n", "ACME/widget"} {
		bad := req
		bad.Repo = repo
		if bad.Valid() {
			t.Errorf("accepted repo %q", repo)
		}
	}
	probe := req
	probe.Action, probe.LaunchID = "probe", ""
	ready := Report{Version: 1, ID: id, State: "ready", Limit: 3, Busy: []string{token}}
	if !ready.Valid(probe) || ready.Valid(req) {
		t.Fatal("probe and launch confused")
	}
	ready.Busy = append(ready.Busy, token)
	if ready.Valid(probe) {
		t.Fatal("accepted duplicate active IDs")
	}
}
