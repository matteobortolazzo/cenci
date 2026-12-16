package herdr

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
)

const (
	bindAddr    = "t7"
	bindName    = "42-refine-0a1b2c3d"
	bindCreated = 1700000000000
	bindPID     = 4242
	bindEpoch   = 5
)

// bindInput is everything Bind takes. The base is a bound, live, working
// terminal whose verification carries the observation's epoch.
type bindInput struct {
	v       Observation
	address string
	id      Identity
	epoch   uint64
}

type edit func(*bindInput)

func newBindInput() bindInput {
	row := ObservedTerminal{
		Address: bindAddr, Name: bindName, CreatedMS: bindCreated, PID: bindPID,
		State: "live", Turn: 3, Reported: true,
		Labels: Labels{Cenci: "42-refine"}, Status: &Report{App: "claude", State: "working"},
	}
	return bindInput{
		v:       Observation{Epoch: bindEpoch, Terminals: map[string]ObservedTerminal{bindAddr: row}},
		address: bindAddr, epoch: bindEpoch,
		id: Identity{Address: bindAddr, Name: bindName, CreatedMs: bindCreated, Pid: bindPID},
	}
}

func (in bindInput) bind() Binding { return Bind(in.v, in.address, in.id, in.epoch) }

func row(f func(*ObservedTerminal)) edit {
	return func(in *bindInput) {
		r := in.v.Terminals[bindAddr]
		f(&r)
		in.v.Terminals[bindAddr] = r
	}
}

func ident(f func(*Identity)) edit  { return func(in *bindInput) { f(&in.id) } }
func obs(f func(*Observation)) edit { return func(in *bindInput) { f(&in.v) } }

// moveTo observes the same terminal at another address.
func moveTo(address string) edit {
	return func(in *bindInput) {
		r := in.v.Terminals[bindAddr]
		delete(in.v.Terminals, bindAddr)
		r.Address = address
		in.v.Terminals[address], in.address = r, address
	}
}

// fromCore decodes the row through the real normalizer, so the report state
// is what Observe would have published for a Core report of that state.
func fromCore(t *testing.T, state string) edit {
	t.Helper()
	raw := fmt.Sprintf(`{"seq":1,"terminals":[{"address":%q,"name":%q,"created_ms":%d,"pid":%d,"state":"live","reported":true,"turn":3,"status":{"app":"claude","state":%q}}]}`,
		bindAddr, bindName, bindCreated, bindPID, state)
	var v Observation
	if !v.replace([]byte(raw)) {
		t.Fatalf("fixture for report state %q did not decode", state)
	}
	return func(in *bindInput) { in.v.Terminals = v.Terminals }
}

func status(state string) edit {
	return row(func(r *ObservedTerminal) { r.Status = &Report{App: "claude", State: state} })
}
func noRow() edit { return func(in *bindInput) { delete(in.v.Terminals, bindAddr) } }
func stale() edit { return obs(func(v *Observation) { v.Stale = true }) }
func epochs(observed, verified uint64) edit {
	return func(in *bindInput) { in.v.Epoch, in.epoch = observed, verified }
}

func with(e ...edit) []edit { return e }

func TestBindVerdicts(t *testing.T) {
	cases := []struct {
		name string
		in   []edit
		want Binding
	}{
		// Program status is independent of lifecycle and turn (AC2).
		{"live working is bound", nil, Binding{Bound, LifecycleLive, ProgramWorking, 3}},
		{"reported with a null status is cleared", with(row(func(r *ObservedTerminal) { r.Status = nil })), Binding{Bound, LifecycleLive, ProgramCleared, 3}},
		{"never reported and no status is none", with(row(func(r *ObservedTerminal) { r.Status, r.Reported = nil, false })), Binding{Bound, LifecycleLive, ProgramNone, 3}},
		{"blocked", with(status("blocked")), Binding{Bound, LifecycleLive, ProgramBlocked, 3}},
		{"idle", with(status("idle")), Binding{Bound, LifecycleLive, ProgramIdle, 3}},
		{"done with an advanced turn stays live", with(status("done"), row(func(r *ObservedTerminal) { r.Turn = 4 })), Binding{Bound, LifecycleLive, ProgramDone, 4}},
		{"Core error is failed", with(fromCore(t, "error")), Binding{Bound, LifecycleLive, ProgramFailed, 3}},
		{"Core unrecognized state is unknown", with(fromCore(t, "levitating")), Binding{Bound, LifecycleLive, ProgramUnknown, 3}},
		{"an unrecognized report state in the view is unknown", with(status("levitating")), Binding{Bound, LifecycleLive, ProgramUnknown, 3}},
		{"a failed report in the view is failed", with(status("failed")), Binding{Bound, LifecycleLive, ProgramFailed, 3}},

		// Labels, title and status never decide identity (AC3).
		{"cleared labels stay bound", with(row(func(r *ObservedTerminal) { r.Labels = Labels{} })), Binding{Bound, LifecycleLive, ProgramWorking, 3}},
		{"a changed status stays bound", with(status("idle")), Binding{Bound, LifecycleLive, ProgramIdle, 3}},
		{"a matching cenci label does not rescue another pid", with(row(func(r *ObservedTerminal) { r.PID++ })), Binding{BindUnknown, LifecycleRestarted, ProgramUnknown, 0}},
		{"a matching cenci label does not rescue another created_ms", with(row(func(r *ObservedTerminal) { r.CreatedMS++ })), Binding{BindUnknown, LifecycleReplaced, ProgramUnknown, 0}},

		// Lifecycle: the process ends, or the address names another terminal.
		{"lost reports none, never working", with(row(func(r *ObservedTerminal) { r.State, r.PID, r.Status = "lost", 0, nil })), Binding{Bound, LifecycleLost, ProgramNone, 3}},
		{"finished with exit 0 is finished and nothing more", with(row(func(r *ObservedTerminal) { r.State, r.PID, r.Status = "finished", 0, nil })), Binding{Bound, LifecycleFinished, ProgramNone, 3}},
		{"another pid at the same created_ms is restarted", with(row(func(r *ObservedTerminal) { r.PID = 9 })), Binding{BindUnknown, LifecycleRestarted, ProgramUnknown, 0}},
		{"another created_ms at the address is replaced", with(row(func(r *ObservedTerminal) { r.CreatedMS = bindCreated + 1 })), Binding{BindUnknown, LifecycleReplaced, ProgramUnknown, 0}},
		{"another name at the address is replaced", with(row(func(r *ObservedTerminal) { r.Name = "other" })), Binding{BindUnknown, LifecycleReplaced, ProgramUnknown, 0}},
		{"gone from a fresh view in the same epoch is removed", with(noRow()), Binding{BindUnknown, LifecycleRemoved, ProgramUnknown, 0}},
		{"gone from a fresh view in a new epoch is reverify", with(noRow(), epochs(bindEpoch+1, bindEpoch)), Binding{Reverify, LifecycleRemoved, ProgramUnknown, 0}},
		{"an unrecognized Core state is unknown, never bound", with(row(func(r *ObservedTerminal) { r.State = "levitating" })), Binding{BindUnknown, LifecycleUnknown, ProgramUnknown, 0}},

		// Epoch: a new subscription forces re-verification (AC3).
		{"an older verification is reverify", with(epochs(bindEpoch, bindEpoch-1)), Binding{Reverify, LifecycleLive, ProgramWorking, 3}},
		{"a future verification is reverify", with(epochs(bindEpoch, bindEpoch+1)), Binding{Reverify, LifecycleLive, ProgramWorking, 3}},
		{"a verification for the new epoch is bound again", with(epochs(bindEpoch+1, bindEpoch+1)), Binding{Bound, LifecycleLive, ProgramWorking, 3}},
		{"a restart in a new epoch still needs reverify", with(epochs(bindEpoch+1, bindEpoch), row(func(r *ObservedTerminal) { r.PID = 9 })), Binding{Reverify, LifecycleRestarted, ProgramUnknown, 0}},
		{"never subscribed is unknown with no lifecycle", with(epochs(0, 0)), Binding{}},
		{"never subscribed with a stale view is degraded with no lifecycle", with(epochs(0, 0), stale()), Binding{Verdict: Degraded}},
		{"a zero observation is unknown, not removed", with(obs(func(v *Observation) { *v = Observation{} })), Binding{}},
		{"a stale observation with no terminals is degraded, not removed", with(obs(func(v *Observation) { *v = Observation{Stale: true} })), Binding{Verdict: Degraded}},

		// Stale evidence is degraded with the last observed lifecycle (AC4).
		{"stale keeps the last lifecycle and program", with(stale()), Binding{Degraded, LifecycleLive, ProgramWorking, 3}},
		{"stale finished", with(stale(), row(func(r *ObservedTerminal) { r.State, r.PID, r.Status = "finished", 0, nil })), Binding{Degraded, LifecycleFinished, ProgramNone, 3}},
		{"stale outranks a changed epoch", with(stale(), epochs(bindEpoch+1, bindEpoch)), Binding{Degraded, LifecycleLive, ProgramWorking, 3}},
		{"stale restarted is not refused", with(stale(), row(func(r *ObservedTerminal) { r.PID = 9 })), Binding{Degraded, LifecycleRestarted, ProgramUnknown, 0}},

		// Unknown and refused carry no state read from a foreign row (AC4).
		{"a zero identity is unknown", with(ident(func(i *Identity) { *i = Identity{} })), Binding{}},
		{"a missing identity address is unknown", with(ident(func(i *Identity) { i.Address = "" })), Binding{}},
		{"a missing identity name is unknown", with(ident(func(i *Identity) { i.Name = "" })), Binding{}},
		{"a missing identity created_ms is unknown", with(ident(func(i *Identity) { i.CreatedMs = 0 })), Binding{}},
		{"a missing identity pid is unknown", with(ident(func(i *Identity) { i.Pid = 0 })), Binding{}},
		{"a zero identity outranks stale", with(stale(), ident(func(i *Identity) { *i = Identity{} })), Binding{}},
		{"a local terminal with no verified identity is refused", with(ident(func(i *Identity) { i.Address = "t8" })), Binding{Verdict: Refused}},
		{"a 42-refine label with an identity for another address is refused", with(row(func(r *ObservedTerminal) { r.Labels.Cenci = "42-refine" }), ident(func(i *Identity) { i.Address = "t8" })), Binding{Verdict: Refused}},
		{"remote box/t7 is refused even when everything else matches", with(moveTo("box/" + bindAddr)), Binding{Verdict: Refused}},
		{"remote box/t7 is refused even with a remote identity", with(moveTo("box/"+bindAddr), ident(func(i *Identity) { i.Address = "box/" + bindAddr })), Binding{Verdict: Refused}},
		{"remote outranks stale", with(moveTo("box/"+bindAddr), stale()), Binding{Verdict: Refused}},
		{"an invalid locator is refused", with(moveTo("bogus")), Binding{Verdict: Refused}},
	}
	derived := map[string]bool{} // "<set>/<value>" of every result a fixture produced
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := newBindInput()
			for _, e := range tc.in {
				e(&in)
			}
			got := in.bind()
			if got != tc.want {
				t.Errorf("Bind = %+v, want %+v", got, tc.want)
			}
			derived[fmt.Sprintf("program/%d", got.Program)] = true
			derived[fmt.Sprintf("lifecycle/%d", got.Lifecycle)] = true
			derived[fmt.Sprintf("verdict/%d", got.Verdict)] = true
		})
	}
	for _, c := range closedSets {
		for _, v := range c.values {
			if !derived[fmt.Sprintf("%s/%d", c.set, v.n)] {
				t.Errorf("no fixture derives %s %q", c.set, v.name)
			}
		}
	}
}

// Each single condition of AC3 is enough to withhold bound.
func TestBindSingleConditionNegationsAreNeverBound(t *testing.T) {
	control := newBindInput()
	if got := control.bind().Verdict; got != Bound {
		t.Fatalf("control Verdict = %v, want bound", got)
	}
	negations := map[string]edit{
		"stale":                stale(),
		"remote address":       moveTo("box/" + bindAddr),
		"epoch behind":         epochs(bindEpoch, bindEpoch-1),
		"epoch ahead":          epochs(bindEpoch, bindEpoch+1),
		"never subscribed":     epochs(0, 0),
		"address":              ident(func(i *Identity) { i.Address = "t8" }),
		"name":                 ident(func(i *Identity) { i.Name = "other" }),
		"created_ms":           ident(func(i *Identity) { i.CreatedMs++ }),
		"live terminal pid":    ident(func(i *Identity) { i.Pid++ }),
		"terminal row removed": noRow(),
	}
	for name, e := range negations {
		t.Run(name, func(t *testing.T) {
			in := newBindInput()
			e(&in)
			if got := in.bind().Verdict; got == Bound {
				t.Errorf("Verdict = bound with only %s changed", name)
			}
		})
	}
}

// A pid at or above 1<<32 in the identity never equals a Core pid, so the
// comparison is never narrowed to uint32.
func TestBindPidIsNotNarrowedToUint32(t *testing.T) {
	if strconv.IntSize != 64 {
		t.Skip("needs a 64-bit int")
	}
	in := newBindInput()
	in.id.Pid = int(bindPID) + 1<<32
	want := Binding{BindUnknown, LifecycleRestarted, ProgramUnknown, 0}
	if got := in.bind(); got != want {
		t.Errorf("Bind = %+v, want %+v", got, want)
	}
}

type named struct {
	n    int
	name string
}

var closedSets = []struct {
	set    string
	str    func(int) string
	values []named
}{
	{"program", func(n int) string { return Program(n).String() }, []named{{int(ProgramUnknown), "unknown"}, {int(ProgramNone), "none"}, {int(ProgramCleared), "cleared"}, {int(ProgramWorking), "working"}, {int(ProgramBlocked), "blocked"}, {int(ProgramIdle), "idle"}, {int(ProgramDone), "done"}, {int(ProgramFailed), "failed"}}},
	{"lifecycle", func(n int) string { return Lifecycle(n).String() }, []named{{int(LifecycleUnknown), "unknown"}, {int(LifecycleLive), "live"}, {int(LifecycleLost), "lost"}, {int(LifecycleFinished), "finished"}, {int(LifecycleRestarted), "restarted"}, {int(LifecycleReplaced), "replaced"}, {int(LifecycleRemoved), "removed"}}},
	{"verdict", func(n int) string { return Verdict(n).String() }, []named{{int(BindUnknown), "unknown"}, {int(Bound), "bound"}, {int(Reverify), "reverify"}, {int(Degraded), "degraded"}, {int(Refused), "refused"}}},
}

func TestBindClosedSetStrings(t *testing.T) {
	for _, c := range closedSets {
		for _, v := range c.values {
			if got := c.str(v.n); got != v.name {
				t.Errorf("%s %d String = %q, want %q", c.set, v.n, got, v.name)
			}
			// No value of any set may claim merged, safe to terminate or success.
			for _, claim := range []string{"merge", "safe", "terminat", "succe"} {
				if strings.Contains(v.name, claim) {
					t.Errorf("%s value %q claims %q", c.set, v.name, claim)
				}
			}
		}
		for _, outside := range []int{-1, len(c.values), 1 << 20} {
			if got := c.str(outside); got != "unknown" {
				t.Errorf("%s %d String = %q, want the unknown fallback", c.set, outside, got)
			}
		}
	}
}
