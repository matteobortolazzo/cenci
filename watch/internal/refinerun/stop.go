package refinerun

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
)

// Outcome is what Stop did, a closed set. The zero value is OutcomeUnknown, so a
// result nothing set claims nothing: the run may still be running.
type Outcome int

const (
	// OutcomeUnknown: the stop could not be verified or completed. Something may
	// or may not have been signaled (only after the terminal kill), and the run
	// may still be running. The record is kept.
	OutcomeUnknown Outcome = iota
	// OutcomeStopped: the Core kill of the run's verified Herdr terminal returned
	// success and, for a sandbox launch, so did the launch kill. It does not prove
	// the process exited: the record is kept until a later Lookup proves the exit.
	OutcomeStopped
	// OutcomeRefused: the handle or the run is not one Stop acts on. Nothing was
	// signaled.
	OutcomeRefused
)

// String returns a fixed, path-free name; any value outside the set reads as
// "unknown".
func (o Outcome) String() string {
	switch o {
	case OutcomeStopped:
		return "stopped"
	case OutcomeRefused:
		return "refused"
	}
	return "unknown"
}

// StopResult is Stop's answer: the outcome and a fixed, path-free reason. It never
// carries the generation, a launch ID, a container or a socket.
type StopResult struct {
	Outcome Outcome
	Reason  string
}

// Fixed reasons of Stop. None names a recorded, probed or resolved value.
const (
	reasonStopNotHerdr         = "only a Herdr run can be stopped"
	reasonStopLegacy           = "a run recorded by an older release cannot be stopped"
	reasonStopNotConfirmed     = "the run has no confirmed terminal yet, so there is nothing to stop"
	reasonStopBadAddress       = "the run's recorded terminal is not a local Herdr terminal address"
	reasonStopNoEndpoint       = "the Herdr Core endpoint cannot be resolved"
	reasonStopCancelled        = "the stop was cancelled before the kill, so nothing was stopped"
	reasonStopKillFailed       = "the Herdr Core kill failed or timed out; the run is not proven stopped and its record is kept"
	reasonStopLaunchKillFailed = "the Herdr terminal was killed but its launch processes could not be confirmed stopped; the launch watchdog and cenci sandbox reap-orphans will clean them up, and the record is kept"
	reasonStopKilled           = "the run's Herdr terminal was killed; its record is kept until a later lookup proves the exit"
	reasonStopRunChanged       = "the run's Herdr terminal or its process no longer matches what was verified, so nothing was stopped"
	reasonStopStale            = "the last check of the run took too long, so nothing was stopped; try again"
	ReasonStopNotIdle          = "the run's Herdr terminal does not report done or idle, so nothing was stopped"
	ReasonStopBusy             = "the run's Herdr terminal reports working or waiting for input, so nothing was stopped"
	reasonStopHeld             = "the caller's last check held the run, so nothing was stopped"
)

// maxObservationAge caps how old Stop's final Core observation may be when the
// locked owner re-check returns and the kill is next. It is a cap on the age of
// that observation, set well below the store's 3s lock timeout so a contended lock
// cannot leave a long gap before the kill; it is NOT a guarantee about address
// reuse, which can still happen inside it.
const maxObservationAge = 500 * time.Millisecond

// Stop ends the owned Herdr run handle names, after re-verifying it before the
// kill. It never deletes or rewrites the record and never touches the
// capacity ledger: the next Lookup deletes the record on a proven exit.
//
// The handle resolves through resolveHandle, and a handle that does not name
// exactly one readable run is returned as that typed error with OutcomeRefused
// (ErrInvalid, ErrNoRun, ErrAmbiguousHandle) or OutcomeUnknown (a store or record
// error), with nothing probed. Only a confirmed schema 3 Herdr record with a local
// terminal address goes on; a tmux, legacy or not-yet-confirmed run is refused.
//
// The Core endpoint is resolved once (the Endpoint seam) and passed verbatim to
// the verification reads (TerminalAt) and to the kill, so the reads and the kill
// use the same Core socket path. A Core restarted on that path is not detected by
// the pin itself; the revalidation read is what checks identity. An endpoint that
// is not a clean absolute path is OutcomeUnknown before any probe (the run could
// not be verified, so it may still be running).
//
// The order is: the classifier must call the run Active (verified), reading Core
// first and the launch processes last, as the store's probe-outside-the-lock
// pattern; then stillVerified reads the terminal and its process again on the same
// endpoint (the final Core observation, lock released); then a locked owner
// re-check of launch ID, generation, schema and status, after every probe, which
// is the stop decision; then the staleness check; then the context check; then the
// kill, with the lock released, because a kill can outlast the store's lock wait.
// Anything that no longer matches is OutcomeUnknown with nothing signaled
// (reasonTerminalUnreadable when the re-read could not reach Core,
// reasonStopRunChanged for every other mismatch). No store operation replaces a
// live confirmed run: Reserve and Lookup replace a record only after a proven
// exit, and Confirm and Release accept only a reservation.
//
// The staleness check reads the injected clock right before the final Core
// observation and again after the locked re-check returned: more than
// maxObservationAge (500ms) apart is OutcomeUnknown (reasonStopStale), because
// the read can return long after Core answered it (up to herdr.ProbeTimeout) and
// the wait for the store lock can last up to the store's lock timeout.
//
// The residual window is address reuse. It runs from the final Core observation to
// the kill, and is capped by maxObservationAge plus the time to issue the kill;
// within it a Core restart or a terminal exit that lets the address name another
// terminal is not detected. Stop does not close that window.
//
// A cancelled context after the re-check kills nothing (OutcomeUnknown). A failed
// or timed-out terminal kill is OutcomeUnknown and the launch kill does not run:
// if Core ended the terminal anyway, the launch watchdog kills the launch once its
// client is gone. For a sandbox run (a recorded container) the launch kill follows
// the terminal kill; its failure is OutcomeUnknown, with the watchdog and
// `cenci sandbox reap-orphans` as the backstop. A launch the watchdog already
// cleaned up is nothing to signal and counts as stopped. Errors from the seams are
// never shown: every reason is fixed.
func (s *Store) Stop(ctx context.Context, handle string) (StopResult, error) {
	return s.stop(ctx, handle, nil, nil)
}

// StopIdle is Stop for an unattended caller: the final Core observation must
// also report the terminal done or idle, so a resumed program is not killed.
func (s *Store) StopIdle(ctx context.Context, handle string) (StopResult, error) {
	return s.stop(ctx, handle, refuseNotIdle, nil)
}

// refuseNotIdle is StopIdle's check of the final Core observation.
func refuseNotIdle(term herdr.Terminal) string {
	if !term.Idle() {
		return ReasonStopNotIdle
	}
	return ""
}

// refuseBusy is Close's check of the final Core observation. It is weaker than
// refuseNotIdle, because a finished run can report an error or nothing at all.
func refuseBusy(term herdr.Terminal) string {
	if term.Busy() {
		return ReasonStopBusy
	}
	return ""
}

// stop is Stop with two optional checks, each skipped when nil. refuse judges the
// final Core observation of the verified terminal; a reason it returns stops
// nothing. allow is asked after the classifier's slow probes and before that
// observation, so maxObservationAge still holds; false stops nothing.
func (s *Store) stop(ctx context.Context, handle string, refuse func(herdr.Terminal) string, allow func() bool) (StopResult, error) {
	nr, err := s.resolveHandle(handle)
	if err != nil {
		outcome := OutcomeUnknown
		if errors.Is(err, ErrInvalid) || errors.Is(err, ErrNoRun) || errors.Is(err, ErrAmbiguousHandle) {
			outcome = OutcomeRefused
		}
		return StopResult{Outcome: outcome, Reason: err.Error()}, err
	}
	rec := nr.rec
	switch {
	case rec.Schema != schemaVersion:
		return refused(reasonStopLegacy), nil
	case rec.Backend != BackendHerdr:
		return refused(reasonStopNotHerdr), nil
	case rec.Status != StatusConfirmed:
		return refused(reasonStopNotConfirmed), nil
	case !herdr.ValidAddress(rec.Address):
		return refused(reasonStopBadAddress), nil
	}

	// One endpoint for the verification read and the kill.
	socket := s.seams.Endpoint()
	if herdr.TerminalScope(socket) == "" {
		return StopResult{Outcome: OutcomeUnknown, Reason: reasonStopNoEndpoint}, nil
	}
	verify := *s
	verify.seams.Terminal = func(ctx context.Context, address string) (herdr.Terminal, herdr.Result) {
		return s.seams.TerminalAt(ctx, socket, address)
	}
	state, reason := verify.classify(ctx, rec)
	switch state {
	case Active:
	case Unknown:
		return StopResult{Outcome: OutcomeUnknown, Reason: reason}, nil
	default:
		return refused(reason), nil
	}

	if allow != nil && !allow() {
		return refused(reasonStopHeld), nil
	}

	// The classifier reads Core first and the launch processes last (a container
	// probe that can take long), so its Core answer may be stale by now: read the
	// terminal and its process again on the same endpoint, with the lock released.
	// The clock is read first, so a slow read counts toward the observation's age.
	observed := s.seams.Now()
	if reason := s.stillVerified(ctx, socket, rec, refuse); reason != "" {
		return StopResult{Outcome: OutcomeUnknown, Reason: reason}, nil
	}

	k := Key{Repo: rec.Repo, Issue: rec.Issue, Workflow: rec.Workflow}
	var still bool
	if err := s.store.WithLock(func() error {
		var err error
		still, _, err = s.recheck(nr.name, k, rec, state)
		return err
	}); err != nil {
		err = mapErr(err)
		return StopResult{Outcome: OutcomeUnknown, Reason: err.Error()}, err
	}
	if !still {
		return StopResult{Outcome: OutcomeUnknown, Reason: reasonChanged}, nil
	}
	if s.seams.Now().Sub(observed) > maxObservationAge {
		return StopResult{Outcome: OutcomeUnknown, Reason: reasonStopStale}, nil
	}
	if ctx.Err() != nil {
		return StopResult{Outcome: OutcomeUnknown, Reason: reasonStopCancelled}, nil
	}

	if err := s.seams.Kill(ctx, socket, rec.Address); err != nil {
		return StopResult{Outcome: OutcomeUnknown, Reason: reasonStopKillFailed}, nil
	}
	if rec.Container != "" {
		if err := s.seams.KillLaunch(ctx, rec.Runtime, rec.Container, rec.LaunchID); err != nil {
			return StopResult{Outcome: OutcomeUnknown, Reason: reasonStopLaunchKillFailed}, nil
		}
	}
	return StopResult{Outcome: OutcomeStopped, Reason: reasonStopKilled}, nil
}

// stillVerified repeats classifyVerified's Core checks on the pinned endpoint:
// the terminal at the recorded address is present and matches the recorded
// identity (herdr.Match, with the Core instance the host process reads now), and
// the recorded terminal process is not gone and has its recorded start. It
// returns "" when all hold, reasonTerminalUnreadable when Core could not be read
// and reasonStopRunChanged for everything else. A verified terminal is then
// judged by refuse, when not nil, whose reason is returned as it is.
func (s *Store) stillVerified(ctx context.Context, socket string, rec Record, refuse func(herdr.Terminal) string) string {
	term, res := s.seams.TerminalAt(ctx, socket, rec.Address)
	switch res {
	case herdr.Present:
	case herdr.Unreachable:
		return reasonTerminalUnreadable
	default:
		return reasonStopRunChanged
	}
	ev := rec.evidence()
	host := s.seams.HostProcess(ev.pid)
	ident := herdr.Identity{Address: rec.Address, Name: rec.Name, CreatedMs: ev.createdMs, Pid: ev.pid, Instance: ev.instance}
	if herdr.Match(ident, term, host.Instance) != herdr.VerifyVerified || host.Gone || host.Start != ev.start {
		return reasonStopRunChanged
	}
	if refuse != nil {
		return refuse(term)
	}
	return ""
}

func refused(reason string) StopResult {
	return StopResult{Outcome: OutcomeRefused, Reason: reason}
}

// killLaunch is the real KillLaunch seam: sandbox.KillLaunch bounded by the grace
// plus sandbox.CloseKillMargin, on a context that outlives the caller's own
// cancellation (the terminal is already gone, so the launch must still be
// signaled), with its output discarded. The error names the launch ID and the
// container, so Stop never shows it.
func killLaunch(ctx context.Context, runtime, container, launchID string) error {
	grace := sandbox.GraceFromEnv()
	kctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), grace+sandbox.CloseKillMargin)
	defer cancel()
	return sandbox.KillLaunch(kctx, runtime, container, launchID, grace, io.Discard, io.Discard)
}
