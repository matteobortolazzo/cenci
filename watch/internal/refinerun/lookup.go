package refinerun

import (
	"context"
	"crypto/subtle"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"syscall"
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
	// RunningContainers lists a runtime's running cenci sandbox containers, never
	// a foreign one (sandbox.RunningContainerNames): to confirm that a container
	// whose probe failed is gone, and to name the containers probed for a
	// reservation whose launcher is gone.
	RunningContainers func(ctx context.Context, runtime string) ([]string, error)
	// Herdr probes a Herdr Core address or terminal name on the ambient Core
	// (herdr.Probe). Only legacy (schema 1 and 2) records, the name probe of a
	// dead reserver and the capacity inventory's name probe use it, and only when
	// no endpoint is recorded or given; HerdrAt serves the others. A schema 3 run
	// is read through Terminal or TerminalAt.
	Herdr func(ctx context.Context, target string) herdr.Result
	// HerdrAt is Herdr pinned to the Core listening at socket (herdr.ProbeAt).
	HerdrAt func(ctx context.Context, socket, target string) herdr.Result
	// Terminal makes one Core get of a terminal address on the ambient Core and
	// returns its Core-owned identity (herdr.Inspect). It is the only Core read of
	// a schema 3 Herdr classification, and of Confirm's evidence, for a record that
	// stores no endpoint; TerminalAt serves a record that stores one.
	Terminal func(ctx context.Context, target string) (herdr.Terminal, herdr.Result)
	// HostProcess reads one host process: its start identity and the Core instance
	// derived from its parent. The defaults are the Linux and Darwin readers.
	HostProcess func(pid int) HostState
	// LaunchEnv reports whether the host process pid, with start identity start,
	// carries the launch ID in its environment (carries), or is gone (gone). Both
	// false means unproven: an unreadable, capped or Darwin environment, or no
	// evidence. Only gone may prove an exit.
	LaunchEnv func(pid int, start, launchID string) (carries, gone bool)
	// Process returns a pid's start time and liveness (capacity.ProbeProcess).
	Process func(pid int) (start string, alive bool)
	// Now is the clock for the recorded times.
	Now func() time.Time
	// NewGeneration mints a reservation's private generation
	// (sandbox.NewLaunchID: 32 hex characters from crypto/rand).
	NewGeneration func() (string, error)
	// Endpoint resolves the Herdr Core socket Stop reads and kills through when
	// the record stores none, once per stop (herdr.Endpoint).
	Endpoint func() string
	// TerminalAt is Terminal pinned to the Core listening at socket
	// (herdr.InspectAt): the Core read of a record that stores an endpoint, and
	// Stop's only Core read.
	TerminalAt func(ctx context.Context, socket, address string) (herdr.Terminal, herdr.Result)
	// Kill ends the Core terminal at address on the Core listening at socket
	// (herdr.Kill).
	Kill func(ctx context.Context, socket, address string) error
	// KillLaunch signals every process of a sandbox launch (killLaunch: a bounded
	// sandbox.KillLaunch with its output discarded).
	KillLaunch func(ctx context.Context, runtime, container, launchID string) error
	// HostLaunch scans this user's host processes for the launch ID of a
	// reservation whose launcher is gone. Only HostClear proves no carrier.
	HostLaunch func(ctx context.Context, launchID, launcherStart string) HostScan
	// Runtimes lists the installed container runtimes; with none there is no
	// container to probe.
	Runtimes func() []string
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
	if s.HerdrAt == nil {
		s.HerdrAt = herdr.ProbeAt
	}
	if s.Terminal == nil {
		s.Terminal = herdr.Inspect
	}
	if s.HostProcess == nil {
		s.HostProcess = readHostState
	}
	if s.LaunchEnv == nil {
		s.LaunchEnv = readLaunchEnv
	}
	if s.Process == nil {
		s.Process = capacity.ProbeProcess
	}
	if s.Now == nil {
		s.Now = time.Now
	}
	if s.NewGeneration == nil {
		s.NewGeneration = sandbox.NewLaunchID
	}
	if s.Endpoint == nil {
		s.Endpoint = herdr.Endpoint
	}
	if s.TerminalAt == nil {
		s.TerminalAt = herdr.InspectAt
	}
	if s.Kill == nil {
		s.Kill = herdr.Kill
	}
	if s.KillLaunch == nil {
		s.KillLaunch = killLaunch
	}
	if s.HostLaunch == nil {
		s.HostLaunch = scanHost
	}
	if s.Runtimes == nil {
		s.Runtimes = installedRuntimes
	}
	return s
}

// installedRuntimes is the real Runtimes. AvailableRuntimes errors only when
// neither runtime is on PATH, which counts as no containers.
func installedRuntimes() []string {
	runtimes, err := sandbox.AvailableRuntimes()
	if err != nil {
		return nil
	}
	return runtimes
}

// HostState is one reading of a host process.
type HostState struct {
	// Start is the process's start identity (`<ticks>@<boot id>` on Linux, a UTC
	// RFC 3339 time on Darwin); empty when it could not be read.
	Start string
	// Instance is the Core instance derived from the process's parent
	// (`<ppid>:<ppid start>`); empty when there is no evidence.
	Instance string
	// Gone is true only when the process is positively missing, a zombie or dead.
	// An unreadable process is neither Gone nor has a Start.
	Gone bool
}

// readHostState is the real HostProcess: it reads the process once, and the
// parent for the instance. A read failure is the zero HostState, never Gone.
func readHostState(pid int) HostState {
	info, err := readProc(pid)
	switch {
	case errors.Is(err, errNoProcess), err == nil && deadState(info.state):
		return HostState{Gone: true}
	case err != nil:
		return HostState{}
	}
	return HostState{Start: info.start, Instance: coreInstance(pid)}
}

// readLaunchEnv is the real LaunchEnv over launchEnvMatches.
func readLaunchEnv(pid int, start, launchID string) (carries, gone bool) {
	switch launchEnvMatches(pid, start, launchID) {
	case proofYes:
		return true, false
	case proofNo:
		return false, true
	}
	return false, false
}

// probeHerdr probes target on the Core a record stores (socket), or on the
// ambient Core when it stores none.
func (s *Store) probeHerdr(ctx context.Context, socket, target string) herdr.Result {
	if socket == "" {
		return s.seams.Herdr(ctx, target)
	}
	return s.seams.HerdrAt(ctx, socket, target)
}

// terminal is the Core get of address on the Core a record stores (socket), or on
// the ambient Core when it stores none.
func (s *Store) terminal(ctx context.Context, socket, address string) (herdr.Terminal, herdr.Result) {
	if socket == "" {
		return s.seams.Terminal(ctx, address)
	}
	return s.seams.TerminalAt(ctx, socket, address)
}

// reasonChanged is the Unknown reason when the record changed between the
// snapshot a verdict was reached on and the apply step.
const reasonChanged = "the run's record changed while it was being checked"

// snapshot reads the key's record under the store lock and releases it, so the
// probes that classify the record run unlocked. When there is no record and
// onEmpty is set, onEmpty runs under that same lock (a Reserve writes there).
func (s *Store) snapshot(name string, k Key, onEmpty func() error) (Record, bool, error) {
	var rec Record
	var ok bool
	err := s.store.WithLock(func() error {
		var err error
		if rec, ok, err = s.read(name, k); err != nil || ok || onEmpty == nil {
			return err
		}
		return onEmpty()
	})
	return rec, ok, err
}

// apply acts on the verdict reached about snap. Under the lock it re-reads the
// key's record and acts only when it is still snap (same launch ID, generation,
// schema and status). A reservation its own launch confirmed during the probe
// (confirmedByOwnLaunch) keeps its Starting verdict, built from snap, and
// nothing is written. Any other record that is gone or differs is kept and the
// result is Unknown. On a proven exit it deletes the record and, when replace is
// set (Reserve), writes replace and returns Fresh. A returned Record other than
// a Fresh one has its generation zeroed.
func (s *Store) apply(name string, k Key, snap Record, state State, reason string, replace *Record) (Result, error) {
	public := snap
	public.Generation = ""
	res := result(state, reason, public)
	err := s.store.WithLock(func() error {
		still, ownConfirmed, err := s.recheck(name, k, snap, state)
		if err != nil {
			return err
		}
		if ownConfirmed {
			return nil
		}
		if !still {
			res = result(Unknown, reasonChanged, Record{})
			return nil
		}
		if state != Exited {
			return nil
		}
		if err := s.remove(name); err != nil {
			res = result(Unknown, "the run exited but its record could not be removed", public)
			return nil
		}
		if replace == nil {
			return nil
		}
		if err := s.write(name, *replace); err != nil {
			return err
		}
		res = result(Fresh, "", *replace)
		return nil
	})
	if err != nil {
		return unknown(err)
	}
	return res, nil
}

// recheck is the read-only half of apply: it re-reads the key's record and
// reports whether it is still snap (still), or is snap's own reservation
// confirmed by its launch while a Starting verdict was being reached on it
// (ownConfirmed, with still false). A record that is gone or differs is neither.
// It writes nothing and must be called under the store lock, so apply still
// checks and deletes under one lock.
func (s *Store) recheck(name string, k Key, snap Record, state State) (still, ownConfirmed bool, err error) {
	cur, ok, err := s.read(name, k)
	if err != nil {
		return false, false, err
	}
	if ok && confirmedByOwnLaunch(cur, snap, state) {
		return false, true, nil
	}
	return ok && sameRun(cur, snap), false, nil
}

// sameRun reports whether cur is still snap, the record a verdict was reached
// on.
func sameRun(cur, snap Record) bool {
	return cur.LaunchID == snap.LaunchID && cur.Generation == snap.Generation &&
		cur.Schema == snap.Schema && cur.Status == snap.Status
}

// confirmedByOwnLaunch reports whether cur is snap's own reservation, confirmed
// by its launch while a Starting verdict was being reached on it: a current
// schema reserved snap and a confirmed cur with the same launch ID, generation
// and schema. That is the winning launch making progress, not a replacement. A
// legacy schema record (no generation) never qualifies, and neither does any
// other verdict, so every other change stays Unknown.
func confirmedByOwnLaunch(cur, snap Record, state State) bool {
	return state == Starting && snap.Status == StatusReserved && cur.Status == StatusConfirmed &&
		snap.Schema == schemaVersion && cur.Schema == snap.Schema &&
		cur.LaunchID == snap.LaunchID && cur.Generation == snap.Generation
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
// to carry another launch ID, or the address to hold another terminal or the
// run's own finished one) and the launch's processes proven dead. Every
// unreadable probe is Unknown. Reasons are fixed strings: no probe output and
// no recorded value reaches them.
func (s *Store) classify(ctx context.Context, rec Record) (State, string) {
	if ctx.Err() != nil {
		return Unknown, "the lookup ran out of time"
	}
	if rec.Status == StatusReserved {
		return s.classifyReserved(ctx, rec)
	}
	if rec.Backend == BackendHerdr && rec.Schema == schemaVersion {
		return s.classifyVerified(ctx, rec)
	}
	procs := s.launchAlive(ctx, rec)
	if rec.Backend == BackendHerdr {
		return classifyHerdr(s.probeHerdr(ctx, rec.Socket, rec.Address), procs)
	}
	return s.classifyTmux(rec, procs)
}

// Reasons of the verified Herdr classifier. Each is fixed: no probed or recorded
// value reaches one.
const (
	reasonTerminalUnreadable = "the run's Herdr terminal cannot be read"
	reasonNoEvidence         = "the run recorded no terminal evidence to verify, so it cannot be told from a kept shell"
	reasonUnverified         = "the run's Herdr terminal does not match the evidence recorded for it"
	reasonProcessChanged     = "the run's terminal process is no longer the recorded one"
	reasonProcsUnreadable    = "the run's launch processes cannot be read"
	// reasonKeptShell is a kept shell or a sandboxed run that is still starting;
	// the probes cannot tell them apart.
	reasonKeptShell = "the run's Herdr terminal matches but no process carries its launch ID"
	// reasonOtherProcess is a live terminal at the run's address under another
	// pid than the recorded one: a kept shell.
	reasonOtherProcess = "the run's Herdr terminal is live with another process than the recorded one"
	// reasonFinishedUnproven and reasonFinishedProcs are the two Unknowns about
	// the run's own finished terminal (Result.FinishedUnproven).
	reasonFinishedUnproven = "the run's Herdr terminal finished but its exit cannot be proven"
	reasonFinishedProcs    = "the terminal finished but launch processes may remain"
	// reasonFinishedExited is the Exited of the run's own finished terminal
	// (Result.EndedListed).
	reasonFinishedExited = "the terminal program finished and all launch processes are gone"
)

// KeptShell reports an Unknown about a live terminal at the run's own address
// that is not running the run: another process, or the recorded one with no
// process carrying the launch ID (a sandboxed run still starting reads the same).
func (r Result) KeptShell() bool {
	return r.State == Unknown && (r.Reason == reasonKeptShell || r.Reason == reasonOtherProcess)
}

// EndedListed reports a proven exit whose terminal Core still lists as
// finished, so a caller can name the command that removes it.
func (r Result) EndedListed() bool {
	return r.State == Exited && r.Reason == reasonFinishedExited
}

// FinishedUnproven reports an Unknown about the run's own terminal, which Core
// still lists as finished, so a caller can name the command that removes it.
func (r Result) FinishedUnproven() bool {
	return r.State == Unknown && (r.Reason == reasonFinishedUnproven || r.Reason == reasonFinishedProcs)
}

// classifyVerified judges a schema 3 confirmed Herdr run with ONE Core get on the
// record's Core (terminal) and the host and launch-process evidence recorded at
// Confirm.
// A run is Active only when every piece matches (herdr.Match: address, name,
// created_ms, pid, a live state and the same Core instance), the recorded
// terminal process still has its recorded start, and a process carries the
// launch ID. Exited needs the terminal proven gone or replaced (Absent, or an
// address now naming another name or created_ms, judged from Core's fields
// alone, so it holds even when the recorded terminal process is gone or
// reparented and reads with no Core instance) and every process of the launch
// proven gone: a container probe finding none, or for a host launch the recorded
// terminal process gone. Core can also retain a finished terminal after its
// program exits: that is Exited only with the recorded address, name, created_ms
// and pid, a host process proven gone and every process of the launch proven
// gone; the finished state alone proves nothing. Every other outcome is Unknown.
// A run that recorded no evidence cannot tell a replaced terminal apart, so it is
// Exited only when its terminal is Absent and its container proves every process
// of the launch gone. Outside the finished case, the same name
// and created_ms with an unreadable instance or a gone process is Unknown, never
// Exited. A reused pid alone never revokes anything, and an unreadable process
// never proves an exit.
func (s *Store) classifyVerified(ctx context.Context, rec Record) (State, string) {
	term, res := s.terminal(ctx, rec.Socket, rec.Address)
	if res == herdr.Unreachable {
		return Unknown, reasonTerminalUnreadable
	}
	ev := rec.evidence()
	var (
		seen  herdr.Verification
		host  HostState
		other bool
	)
	if res == herdr.Present && !ev.empty() {
		// Another incarnation of the address is decided from Core's own name and
		// created_ms alone (the meaning of herdr.VerifyOther), never from the host
		// read: a gone or reparented terminal process reads with no Core instance,
		// and the address must still prove to be someone else's.
		other = term.Name != rec.Name || term.CreatedMs != ev.createdMs
		if !other {
			host = s.seams.HostProcess(ev.pid)
			ident := herdr.Identity{Address: rec.Address, Name: rec.Name, CreatedMs: ev.createdMs, Pid: ev.pid, Instance: ev.instance}
			seen = herdr.Match(ident, term, host.Instance)
		}
	}
	switch {
	case res == herdr.Absent || other:
		switch s.launchProcs(ctx, rec) {
		case no:
			return Exited, "the run's Herdr terminal is gone or replaced and no process carries its launch ID"
		case yes:
			return Unknown, "a process carries the run's launch ID but its Herdr terminal is gone or replaced"
		}
		return Unknown, "the run's Herdr terminal is gone or replaced but its launch processes cannot be proven gone"
	case res == herdr.Present && term.State == "finished" && term.Address == rec.Address && term.Name == rec.Name:
		// With evidence, another created_ms already took the replacement branch
		// above. A retained terminal is not an exit on its own.
		if ev.empty() || term.Pid != ev.pid || !host.Gone {
			return Unknown, reasonFinishedUnproven
		}
		if s.launchProcs(ctx, rec) == no {
			return Exited, reasonFinishedExited
		}
		return Unknown, reasonFinishedProcs
	case res == herdr.Present && ev.empty():
		return Unknown, reasonNoEvidence
	case res == herdr.Present && term.State == "live" && term.Address == rec.Address && term.Pid > 0 && term.Pid != ev.pid:
		return Unknown, reasonOtherProcess
	case seen != herdr.VerifyVerified:
		return Unknown, reasonUnverified
	case host.Gone || host.Start != ev.start:
		return Unknown, reasonProcessChanged
	}
	switch s.launchProcs(ctx, rec) {
	case yes:
		return Active, "the run's Herdr terminal, its host process and a process carrying the launch ID match the recorded evidence"
	case no:
		return Unknown, reasonKeptShell
	}
	return Unknown, reasonProcsUnreadable
}

// launchProcs is the three-valued answer to "does a process of this launch
// remain": the container probe for a sandboxed launch, or for a host launch the
// environment of the recorded terminal process. Only no proves an exit. A host
// launch with no recorded evidence has nothing to read, so it is unproven: it can
// never prove an exit.
func (s *Store) launchProcs(ctx context.Context, rec Record) verdict {
	if rec.Container != "" {
		return s.launchAlive(ctx, rec)
	}
	if rec.TerminalPid <= 0 {
		return unproven
	}
	carries, gone := s.seams.LaunchEnv(rec.TerminalPid, rec.TerminalStart, rec.LaunchID)
	switch {
	case gone && !carries:
		return no
	case carries && !gone:
		return yes
	}
	return unproven
}

// Reasons that hold a reservation whose launcher is gone
// (Result.HeldReservation), one per cause. Each is fixed.
const (
	reasonHeldCarrier           = "the reserving launcher died and a process still carries the run's launch ID"
	reasonHeldHostUnproven      = "the reserving launcher died and the host processes cannot be listed"
	reasonHeldHostUnreadable    = "the reserving launcher died and a newer host process cannot be read"
	reasonHeldHostHidden        = "the reserving launcher died and the host process list cannot be read in full"
	reasonHeldUnlisted          = "the reserving launcher died and the running sandbox containers cannot be listed"
	reasonHeldSandboxUnreadable = "the reserving launcher died and a sandbox container's processes cannot be read"
	reasonHeldTimeout           = "the reserving launcher died and the process checks ran out of time"
)

// HeldReservation reports an Unknown about a reservation whose launcher is gone
// and whose program cannot be proven gone, so a caller can name the manual step.
func (r Result) HeldReservation() bool {
	switch r.Reason {
	case reasonHeldCarrier, reasonHeldHostUnproven, reasonHeldHostUnreadable, reasonHeldHostHidden,
		reasonHeldUnlisted, reasonHeldSandboxUnreadable, reasonHeldTimeout:
		return r.State == Unknown
	}
	return false
}

// HeldRetryable reports a held reservation that a later run may clear by
// itself: the checks ran out of time, or a container runtime did not answer.
func (r Result) HeldRetryable() bool {
	switch r.Reason {
	case reasonHeldUnlisted, reasonHeldSandboxUnreadable, reasonHeldTimeout:
		return r.State == Unknown
	}
	return false
}

// reservationHeld returns why the program of a dead Herdr reservation cannot be
// proven gone, or "" when the host scan and every running sandbox container
// prove it. A reserved record names no container, so each one is probed. It
// stops at the first answer that keeps the slot.
func (s *Store) reservationHeld(ctx context.Context, rec Record) string {
	switch s.seams.HostLaunch(ctx, rec.LaunchID, rec.LauncherStart) {
	case HostClear:
	case HostCarries:
		return reasonHeldCarrier
	case HostUnreadable:
		return reasonHeldHostUnreadable
	case HostHidden:
		return reasonHeldHostHidden
	default:
		return reasonHeldHostUnproven
	}
	for _, runtime := range s.seams.Runtimes() {
		names, err := s.seams.RunningContainers(ctx, runtime)
		if err != nil {
			return reasonHeldUnlisted
		}
		for _, name := range names {
			probed := rec
			probed.Runtime, probed.Container = runtime, name
			switch s.launchAlive(ctx, probed) {
			case yes:
				return reasonHeldCarrier
			case unproven:
				return reasonHeldSandboxUnreadable
			}
		}
	}
	return ""
}

// classifyReserved judges a run that recorded no pane or address yet (P18). A
// live reserver is still launching. A dead one (pid gone, or its /proc start
// time changed) may have spawned the window or terminal before it died. It is
// released only when nothing named by the record's own Name exists: the bare
// <n>-<workflow> (<n>-refine, <n>-implement) or, for a Herdr PR workflow, the
// repo-scoped <n>-<workflow>-<8 hex>. A Herdr program can also outlive its
// terminal name, so a Herdr reservation further needs the host scan and every
// running sandbox container to prove that no process carries its launch ID; a
// tmux reservation is judged by its windows alone.
func (s *Store) classifyReserved(ctx context.Context, rec Record) (State, string) {
	if !capacity.ProcessGone(s.seams.Process, rec.LauncherPID, rec.LauncherStart) {
		return Starting, "the reserving launcher is still running"
	}
	if s.fleet {
		return Unknown, "the launcher exited before confirming this reservation"
	}
	if rec.Backend == BackendHerdr {
		// The name probe can prove a terminal absent only if the launch names
		// it: the launch must start Herdr terminals with --name <n>-<workflow>
		// (not only --label cenci=<n>-<workflow>) before it calls Reserve, or a
		// reserver that dies between spawn and Confirm is wrongly released.
		if s.probeHerdr(ctx, rec.Socket, rec.Name) != herdr.Absent {
			return Unknown, "the reserving launcher died and a Herdr terminal of this run may exist"
		}
		held := s.reservationHeld(ctx, rec)
		// An ended context cut the probes short: it proves nothing, whatever they
		// answered.
		if ctx.Err() != nil {
			return Unknown, reasonHeldTimeout
		}
		if held != "" {
			return Unknown, held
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

// LaunchMatch is LookupLaunch's answer. Repo, Container, Runtime and Backend are
// set only when Matched; the first three are all non-empty then, and Backend is
// the matched record's (BackendTmux or BackendHerdr). Reason is a fixed,
// path-free explanation for a no-match and empty for a match; it never echoes a
// stored or probed value, the launch ID looked up included.
type LaunchMatch struct {
	Matched                  bool
	Reason                   string
	Repo, Container, Runtime string
	Backend                  string
}

// Fixed reasons of a no-match that no classifier or store error words. The
// classifier's own fixed reasons are returned as they are for a record that is
// not Active.
const (
	reasonNoLaunch         = "no record carries the launch ID"
	reasonLaunchAmbiguous  = "more than one record carries the launch ID"
	reasonStoreUnreadable  = "a record in the store could not be read"
	reasonNotCurrentSchema = "the record is not of the current schema"
	reasonNoLaunchTarget   = "the record names no repository, container and runtime"
)

// recordFileName is the name of a record file: Key.fileName's SHA-256 hex and
// ".json". The store's `.lock` and a writer's temp file never match it.
var recordFileName = regexp.MustCompile(`^[0-9a-f]{64}\.json$`)

// namedRecord is a record with the file name it was read under.
type namedRecord struct {
	name string
	rec  Record
}

// scan lists the store and reads every record file through the trusted
// readByName: the readable records in directory order, and one error per record
// file that cannot be read with certainty. A failed listing can return only some
// of the names, so it is ErrIO, never a partial scan. It must be called under the
// store lock, on a store that exists.
func (s *Store) scan() (recs []namedRecord, unreadable []error, err error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, nil, ErrIO
	}
	for _, e := range entries {
		if !recordFileName.MatchString(e.Name()) {
			continue
		}
		rec, err := s.readByName(e.Name())
		if err != nil {
			unreadable = append(unreadable, err)
			continue
		}
		recs = append(recs, namedRecord{name: e.Name(), rec: rec})
	}
	return recs, unreadable, nil
}

// withLaunchID returns the records carrying launchID. IDs are compared in
// constant time and the scan never stops early.
func withLaunchID(recs []namedRecord, launchID string) []namedRecord {
	var found []namedRecord
	for _, nr := range recs {
		if subtle.ConstantTimeCompare([]byte(nr.rec.LaunchID), []byte(launchID)) == 1 {
			found = append(found, nr)
		}
	}
	return found
}

// LookupLaunch finds the one record carrying launchID and matches it only when
// the classifier calls it Active, returning its repository, container and
// runtime. It is read-only: it never calls apply, so even a record it finds
// Exited is left in place, and it creates nothing, an absent store included.
//
// Every other state is a no-match with a fixed reason: no record, more than one
// record with the ID (an ambiguity hold, whatever else they are), a record file
// anywhere in the store that cannot be read with certainty (it could be a broken
// second claim on the ID), a record of a schema other than the current one, and
// a record that is not Active. A malformed launchID is ErrInvalid and nothing is
// scanned. A store error is returned, path-free, with the no-match, for the
// caller's log; a classifier no-match has no error.
//
// IDs are compared in constant time and the scan never stops early. Only the
// single matching record is probed, with the lock released, and it is re-read
// under the lock before it matches: a record that vanished, changed or stopped
// being trustworthy meanwhile is a no-match. The fields returned are the probed
// snapshot's.
func (s *Store) LookupLaunch(ctx context.Context, launchID string) (LaunchMatch, error) {
	if !sandbox.ValidLaunchID(launchID) {
		return noLaunchMatch(ErrInvalid)
	}
	if s.dir == "" {
		return noLaunchMatch(ErrUnresolved)
	}
	// WithLock creates the store; a lookup must not. An absent directory is no
	// record. Any other failure to stat it (a parent that cannot be searched, a
	// parent that is not a directory) cannot prove the store empty and must not
	// reach the lock, so it is an untrusted store. A directory that exists (a
	// symlink, a wrong owner) is left to the store's own checks.
	if _, err := os.Lstat(s.dir); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return LaunchMatch{Reason: reasonNoLaunch}, nil
		}
		return noLaunchMatch(ErrUntrustedStore)
	}

	var (
		recs       []namedRecord
		unreadable []error
	)
	err := s.store.WithLock(func() error {
		var err error
		recs, unreadable, err = s.scan()
		return err
	})
	if err != nil {
		return noLaunchMatch(err)
	}
	found := withLaunchID(recs, launchID)
	switch {
	case len(unreadable) > 0:
		return LaunchMatch{Reason: reasonStoreUnreadable}, mapErr(unreadable[0])
	case len(found) == 0:
		return LaunchMatch{Reason: reasonNoLaunch}, nil
	case len(found) > 1:
		return LaunchMatch{Reason: reasonLaunchAmbiguous}, nil
	}

	snap := found[0]
	// Refused before any probe: a schema other than the current one is never a
	// match, however the classifier would judge it.
	if snap.rec.Schema != schemaVersion {
		return LaunchMatch{Reason: reasonNotCurrentSchema}, nil
	}
	state, reason := s.classify(ctx, snap.rec)
	if state != Active {
		return LaunchMatch{Reason: reason}, nil
	}

	// Read-only re-check through the same trusted read every other path uses, so
	// any drift in readByName's copy of that gate can only refuse.
	k := Key{Repo: snap.rec.Repo, Issue: snap.rec.Issue, Workflow: snap.rec.Workflow}
	changed := false
	err = s.store.WithLock(func() error {
		still, _, err := s.recheck(snap.name, k, snap.rec, state)
		changed = !still
		return err
	})
	if err != nil {
		return noLaunchMatch(err)
	}
	if changed {
		return LaunchMatch{Reason: reasonChanged}, nil
	}
	return activeMatch(snap.rec), nil
}

// activeMatch is the match for a record the classifier called Active. It never
// answers with a half-empty target.
func activeMatch(rec Record) LaunchMatch {
	if rec.Repo == "" || rec.Container == "" || rec.Runtime == "" {
		return LaunchMatch{Reason: reasonNoLaunchTarget}
	}
	return LaunchMatch{Matched: true, Repo: rec.Repo, Container: rec.Container, Runtime: rec.Runtime, Backend: rec.Backend}
}

// noLaunchMatch is a no-match for a store error, with the path-free typed error.
func noLaunchMatch(err error) (LaunchMatch, error) {
	err = mapErr(err)
	return LaunchMatch{Reason: err.Error()}, err
}

// readByName is read for a file found by listing the store, not by key: the
// same trusted read, with the file name taken as given and the key its record
// names required to hash to it. It is the twin of read in record.go (which this
// file's change may not touch): the Lstat, owner and permission gate and the
// uid it uses must stay in sync with read's. A file that has gone since the
// listing is an error, not an absence.
func (s *Store) readByName(name string) (Record, error) {
	info, err := os.Lstat(filepath.Join(s.dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return Record{}, ErrIO
	}
	if err != nil {
		return Record{}, ErrUntrustedRecord
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || !ok || int(st.Uid) != s.uid() || info.Mode().Perm()&0o022 != 0 {
		return Record{}, ErrUntrustedRecord
	}
	data, exists, err := s.store.ReadFile(name)
	if err != nil {
		return Record{}, err
	}
	if !exists {
		return Record{}, ErrIO
	}
	rec, err := decodeRecord(data)
	if err != nil {
		return Record{}, err
	}
	if want, err := (Key{Repo: rec.Repo, Issue: rec.Issue, Workflow: rec.Workflow}).fileName(); err != nil || want != name {
		return Record{}, ErrKeyMismatch
	}
	return rec, nil
}
