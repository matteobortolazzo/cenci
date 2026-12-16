package herdr

import "strings"

// Program is the program status a terminal reported, independent of its
// lifecycle and turn. The zero value is ProgramUnknown, so a caller that
// forgets to set it fails closed. None of the three closed sets in this file
// has a value that means merged, safe to terminate or workflow succeeded.
type Program int

const (
	// ProgramUnknown: no row, an unrecognized or malformed report, or a row that
	// is not the verified incarnation.
	ProgramUnknown Program = iota
	// ProgramNone: nothing reported, or the terminal is not live.
	ProgramNone
	// ProgramCleared: the program reported once and then cleared its status.
	ProgramCleared
	ProgramWorking
	ProgramBlocked
	ProgramIdle
	// ProgramDone: the program finished a turn. It says nothing about the
	// process, whose lifecycle stays live.
	ProgramDone
	ProgramFailed
)

// String returns a fixed name; any value outside the set reads as "unknown".
func (p Program) String() string {
	switch p {
	case ProgramNone:
		return "none"
	case ProgramCleared:
		return "cleared"
	case ProgramWorking:
		return "working"
	case ProgramBlocked:
		return "blocked"
	case ProgramIdle:
		return "idle"
	case ProgramDone:
		return "done"
	case ProgramFailed:
		return "failed"
	}
	return "unknown"
}

// Lifecycle is what became of the verified terminal's process. The zero value
// is LifecycleUnknown.
type Lifecycle int

const (
	LifecycleUnknown Lifecycle = iota
	LifecycleLive
	// LifecycleLost: Core reports a live terminal with no process.
	LifecycleLost
	// LifecycleFinished: the process exited, whatever its exit code.
	LifecycleFinished
	// LifecycleRestarted: the same terminal runs another process.
	LifecycleRestarted
	// LifecycleReplaced: the address names another terminal.
	LifecycleReplaced
	// LifecycleRemoved: the address is gone from the observation.
	LifecycleRemoved
)

// String returns a fixed name; any value outside the set reads as "unknown".
func (l Lifecycle) String() string {
	switch l {
	case LifecycleLive:
		return "live"
	case LifecycleLost:
		return "lost"
	case LifecycleFinished:
		return "finished"
	case LifecycleRestarted:
		return "restarted"
	case LifecycleReplaced:
		return "replaced"
	case LifecycleRemoved:
		return "removed"
	}
	return "unknown"
}

// Verdict is whether an observed terminal is the verified launch. The zero
// value is BindUnknown, so a caller that forgets to set it never binds.
type Verdict int

const (
	// BindUnknown: the evidence cannot say, or the verified terminal is no
	// longer the observed one (its Lifecycle then says how).
	BindUnknown Verdict = iota
	// Bound: the observed terminal is the verified launch.
	Bound
	// Reverify: the observation is from another epoch than the verification.
	Reverify
	// Degraded: the observation is stale.
	Degraded
	// Refused: the terminal is remote, or is not the one the identity names.
	Refused
)

// String returns a fixed name; any value outside the set reads as "unknown".
func (v Verdict) String() string {
	switch v {
	case Bound:
		return "bound"
	case Reverify:
		return "reverify"
	case Degraded:
		return "degraded"
	case Refused:
		return "refused"
	}
	return "unknown"
}

// Binding is the closed-set result of Bind. Turn is separate from Program.
type Binding struct {
	Verdict   Verdict
	Lifecycle Lifecycle
	Program   Program
	Turn      uint64
}

// Bind judges the terminal observed at address against one verified identity
// (herdr.Inspect, then Match) and the Observation.Epoch that was current just
// before that verification read. It is pure and fails closed.
//
// The verdict is the first rule that applies:
//  1. A remote or invalid address is Refused.
//  2. An incomplete identity (a zero address, name, created_ms or pid) is
//     BindUnknown.
//  3. An identity for another address is Refused: nothing verified this one.
//  4. A Stale observation is Degraded, with the last observed lifecycle. A
//     view with Epoch 0 never subscribed and has none, so its Degraded
//     carries no lifecycle.
//  5. Epoch 0, which never subscribed, is BindUnknown with no lifecycle: it
//     has no terminals, so an empty map is not evidence of removal.
//  6. A verification stamped with another epoch, older or newer, is Reverify.
//  7. A Lifecycle other than live, lost or finished is BindUnknown: restarted,
//     replaced and removed are explicit states of the verified launch, not
//     Refused, which is only for remote or unrelated terminals.
//  8. Otherwise Bound.
//
// Address, name and created_ms must equal the identity's, and a live
// terminal's pid too, or the lifecycle is replaced or restarted. Restart
// detection compares the pid alone, so a restarted process that gets the same
// pid back reads as the same launch: Bind cannot see it. Before acting on
// Bound, the caller (#1683) must also re-check the process start time (the
// #1678 HostProcess evidence). Labels, title, template and the program status
// never decide the verdict, and Identity.Instance stays with the caller's own
// verification.
//
// Lifecycle, Program and Turn describe the verified identity's own row, so
// Refused and the incomplete-identity result carry none of them, nor does a
// restarted, replaced or removed row (another process's report is not this
// launch's), nor does a view that never subscribed.
func Bind(v Observation, address string, id Identity, epoch uint64) Binding {
	if !validLocator(address) || strings.Contains(address, "/") {
		return Binding{Verdict: Refused}
	}
	if id.Address == "" || id.Name == "" || id.CreatedMs <= 0 || id.Pid <= 0 {
		return Binding{}
	}
	if id.Address != address {
		return Binding{Verdict: Refused}
	}
	if v.Epoch == 0 {
		if v.Stale {
			return Binding{Verdict: Degraded}
		}
		return Binding{}
	}
	row, found := v.Terminals[address]
	b := Binding{Lifecycle: lifecycleOf(row, found, id)}
	own := b.Lifecycle == LifecycleLive || b.Lifecycle == LifecycleLost || b.Lifecycle == LifecycleFinished
	if own {
		b.Program, b.Turn = programOf(row), row.Turn
	}
	switch {
	case v.Stale:
		b.Verdict = Degraded
	case epoch != v.Epoch:
		b.Verdict = Reverify
	case own:
		b.Verdict = Bound
	}
	return b
}

// lifecycleOf compares the row at the verified address with the identity. The
// pid is compared only while the terminal is live, as Core reports none after.
func lifecycleOf(row ObservedTerminal, found bool, id Identity) Lifecycle {
	switch {
	case !found:
		return LifecycleRemoved
	case row.CreatedMS != uint64(id.CreatedMs) || row.Name != id.Name:
		return LifecycleReplaced
	case row.State == "live" && int64(row.PID) != int64(id.Pid):
		return LifecycleRestarted
	}
	switch row.State {
	case "live":
		return LifecycleLive
	case "lost":
		return LifecycleLost
	case "finished":
		return LifecycleFinished
	}
	return LifecycleUnknown
}

// programOf reads only the reported status of a row already known to be the
// verified incarnation. A terminal that is not live reports nothing.
func programOf(row ObservedTerminal) Program {
	if row.State != "live" {
		return ProgramNone
	}
	if row.Status == nil {
		if row.Reported {
			return ProgramCleared
		}
		return ProgramNone
	}
	switch row.Status.State {
	case "working":
		return ProgramWorking
	case "blocked":
		return ProgramBlocked
	case "idle":
		return ProgramIdle
	case "done":
		return ProgramDone
	case "failed", "error":
		return ProgramFailed
	}
	return ProgramUnknown
}
