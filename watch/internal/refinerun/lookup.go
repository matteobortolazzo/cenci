package refinerun

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
)

// Seams are the probes the classifier runs. A nil field uses the real one.
type Seams struct {
	// WindowPanes lists a window's panes with their launch options
	// (tmux.ListWindowPaneProcs).
	WindowPanes func(socket, windowID string) ([]tmux.PaneProc, error)
	// Panes lists every pane of a server with its session and window name
	// ((*tmux.ExecClient).ListPanes), to find a window by name.
	Panes func(socket string) ([]tmux.PaneInfo, error)
	// LaunchProcesses finds the processes carrying a launch ID in a container
	// (sandbox.ListLaunchProcesses).
	LaunchProcesses func(ctx context.Context, runtime, container, launchID string) ([]sandbox.ProcTarget, error)
	// RunningContainers lists a runtime's running containers
	// (sandbox.RunningContainerNames).
	RunningContainers func(ctx context.Context, runtime string) ([]string, error)
	// Herdr probes a Herdr Core address or terminal name (herdr.Probe).
	Herdr func(ctx context.Context, target string) herdr.Result
	// Process returns a pid's start time and liveness (capacity.ProbeProcess).
	Process func(pid int) (start string, alive bool)
	// Now is the clock for the recorded times.
	Now func() time.Time
}

func (s Seams) withDefaults() Seams {
	if s.WindowPanes == nil {
		s.WindowPanes = tmux.ListWindowPaneProcs
	}
	if s.Panes == nil {
		s.Panes = (&tmux.ExecClient{}).ListPanes
	}
	if s.LaunchProcesses == nil {
		s.LaunchProcesses = sandbox.ListLaunchProcesses
	}
	if s.RunningContainers == nil {
		s.RunningContainers = sandbox.RunningContainerNames
	}
	if s.Herdr == nil {
		s.Herdr = herdr.Probe
	}
	if s.Process == nil {
		s.Process = capacity.ProbeProcess
	}
	if s.Now == nil {
		s.Now = time.Now
	}
	return s
}

// verdict is a three-value answer from one probe: was it proven, disproven or
// neither. The zero value is unproven.
type verdict int

const (
	unproven verdict = iota
	yes
	no
)

// classify judges a validated record. Exited, the one verdict that deletes the
// record, needs the window, pane or address proven absent (or the pane proven
// to carry another launch ID) and the launch's processes proven dead. Every
// unreadable probe is Unknown. Reasons are fixed strings: no probe output and
// no recorded value reaches them.
func (s *Store) classify(ctx context.Context, rec Record) (State, string) {
	if ctx.Err() != nil {
		return Unknown, "the lookup ran out of time"
	}
	if rec.Status == StatusReserved {
		return s.classifyReserved(ctx, rec)
	}
	procs := s.launchAlive(ctx, rec)
	if rec.Backend == BackendHerdr {
		return classifyHerdr(s.seams.Herdr(ctx, rec.Address), procs)
	}
	return s.classifyTmux(rec, procs)
}

// classifyReserved judges a run that recorded no pane or address yet (P18). A
// live reserver is still launching. A dead one (pid gone, or its /proc start
// time changed) may have spawned the window or terminal before it died, so it
// is released only when nothing named <n>-<workflow> exists (the record's own
// Name: <n>-refine or <n>-implement).
func (s *Store) classifyReserved(ctx context.Context, rec Record) (State, string) {
	if !capacity.ProcessGone(s.seams.Process, rec.LauncherPID, rec.LauncherStart) {
		return Starting, "the reserving launcher is still running"
	}
	if rec.Backend == BackendHerdr {
		// The name probe can prove a terminal absent only if the launch names
		// it: the launch must start Herdr terminals with --name <n>-<workflow>
		// (not only --label cenci=<n>-<workflow>) before it calls Reserve, or a
		// reserver that dies between spawn and Confirm is wrongly released.
		if s.seams.Herdr(ctx, rec.Name) != herdr.Absent {
			return Unknown, "the reserving launcher died and a Herdr terminal of this run may exist"
		}
		return Exited, "the reserving launcher died before launching"
	}
	if rec.Socket == "" || rec.Session == "" {
		return Unknown, "the reserving launcher died and no tmux session was recorded to check"
	}
	panes, err := s.seams.Panes(rec.Socket)
	if err != nil {
		return Unknown, "the reserving launcher died and its tmux windows cannot be read"
	}
	// A live tmux server always has a pane, so a successful empty listing is
	// tmux misbehaving and proves no window is absent.
	if len(panes) == 0 {
		return Unknown, "the reserving launcher died and its tmux server listed no panes"
	}
	for _, p := range panes {
		if p.SessionName == rec.Session && p.WindowName == rec.Name {
			return Unknown, "the reserving launcher died and a window of this run exists"
		}
	}
	return Exited, "the reserving launcher died before launching"
}

// classifyTmux combines the recorded pane with the launch-process verdict. The
// pane must be live and carry the launch ID for Active (a reused pane id with
// another ID never is, P14); a live pane with the ID or with none yet and no
// process is Starting (P13).
func (s *Store) classifyTmux(rec Record, procs verdict) (State, string) {
	// An empty socket is the ambient tmux server and an empty session names no
	// window to check: neither may stand in for the run's own server.
	if rec.Socket == "" || rec.Session == "" {
		return Unknown, "the run recorded no tmux socket or session to check"
	}
	panes, err := s.seams.WindowPanes(rec.Socket, rec.WindowID)
	windowGone := errors.Is(err, tmux.ErrWindowGone) || errors.Is(err, tmux.ErrNoServer)
	if err != nil && !windowGone {
		return Unknown, "the run's tmux window cannot be read"
	}
	// A window that should exist and lists no pane at all is tmux misbehaving:
	// a vanished window or server is reported as an error, never as an empty
	// success, so an empty listing proves nothing.
	if err == nil && len(panes) == 0 {
		return Unknown, "the run's tmux window listed no panes"
	}
	var found *tmux.PaneProc
	for i := range panes {
		if panes[i].PaneID == rec.PaneID {
			found = &panes[i]
		}
	}
	paneGone := windowGone || found == nil
	switch {
	case procs == unproven:
		return Unknown, "the run's processes cannot be read"
	case paneGone || (found.LaunchID != rec.LaunchID && found.LaunchID != ""):
		if procs == no {
			return Exited, "the run's pane is gone or reused and no process carries its launch ID"
		}
		return Unknown, "a process carries the run's launch ID but its pane is gone or reused"
	case found.PaneDead != "0":
		return Unknown, "the run's pane is not running"
	case found.LaunchID == rec.LaunchID && procs == yes:
		return Active, "a process carries the launch ID recorded on the run's pane"
	case procs == no:
		return Starting, "the run's pane is live and its agent is not running yet"
	}
	return Unknown, "a process carries the run's launch ID but its pane is not tagged"
}

// classifyHerdr combines the Herdr address probe with the launch-process
// verdict. A resolving address without a process is never Active (P15).
func classifyHerdr(addr herdr.Result, procs verdict) (State, string) {
	switch {
	case addr == herdr.Unreachable || procs == unproven:
		return Unknown, "the run's Herdr terminal or processes cannot be read"
	case addr == herdr.Present && procs == yes:
		return Active, "a process carries the launch ID and the run's Herdr address resolves"
	case addr == herdr.Absent && procs == no:
		return Exited, "the run's Herdr terminal is gone and no process carries its launch ID"
	case addr == herdr.Present:
		return Unknown, "the run's Herdr address resolves but no process carries its launch ID"
	}
	return Unknown, "a process carries the run's launch ID but its Herdr terminal is gone"
}

// launchAlive applies the dispatch reconciler's launch-probe rule
// (internal/dispatch/launchprobe.go probeLaunch, copied because that package
// cannot be imported): a match is alive, even beside unreadable processes; no
// match with some unreadable is unproven; no match is dead. A failed probe is
// dead only when the container is absent from a successful running listing.
func (s *Store) launchAlive(ctx context.Context, rec Record) verdict {
	procs, err := s.seams.LaunchProcesses(ctx, rec.Runtime, rec.Container, rec.LaunchID)
	unreadable := errors.Is(err, sandbox.ErrUnreadableProcesses)
	if err == nil || unreadable {
		switch {
		case len(procs) > 0:
			return yes
		case unreadable:
			return unproven
		}
		return no
	}
	if ctx.Err() != nil {
		return unproven
	}
	names, err := s.seams.RunningContainers(ctx, rec.Runtime)
	if err != nil || slices.Contains(names, rec.Container) {
		return unproven
	}
	return no
}
