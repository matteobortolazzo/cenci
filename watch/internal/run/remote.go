package run

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ticketstate"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
)

// RemoteState is what `cenci run refine|implement <n>` reports when it requests
// Remote Control, by --remote-control or by remoteControl.refine /
// remoteControl.implement (#1659, #1703, #1704), and what any other Herdr Core
// launch of a trackable workflow reports (#1800).
// The zero value is StateUnknown, so a result nothing filled in fails closed: a
// caller that sees it takes no further launch action and exits 1. Unknown does not
// say that nothing is running (see StateUnknown).
type RemoteState int

const (
	// StateUnknown: the run's state could not be proven. The record, if any, was
	// kept. Callers must not assume nothing is running: after a refused confirm
	// (notOwned) the run's terminal may still be alive although no record tracks it.
	StateUnknown RemoteState = iota
	// StateLaunched: this call started a new run.
	StateLaunched
	// StateActive: a run is already working on the issue; nothing was launched.
	StateActive
	// StateStarting: a run is being launched but is not provably running yet;
	// nothing was launched.
	StateStarting
)

func (s RemoteState) String() string {
	switch s {
	case StateLaunched:
		return "launched"
	case StateActive:
		return "active"
	case StateStarting:
		return "starting"
	}
	return "unknown"
}

// MarshalText renders the state's name in the JSON result.
func (s RemoteState) MarshalText() ([]byte, error) { return []byte(s.String()), nil }

const (
	// PreviousNone / PreviousFinished: whether this call found a run that had
	// finished (a confirmed exit) before it launched.
	PreviousNone     = "none"
	PreviousFinished = "finished"
	// RunnerRefine / RunnerImplement / RunnerWorker: who holds the issue. A worker
	// is a dispatch session found in the capacity ledger.
	RunnerRefine    = "refine"
	RunnerImplement = "implement"
	RunnerWorker    = "worker"
	// RequestedByFlag / RequestedByConfig: who asked for Remote Control (#1703).
	// A request names its source and nothing else: no link, QR code or login.
	// RequestedByNone (#1743): a tracked launch that requested no Remote Control.
	// The run record stores the same three values (#1901).
	RequestedByFlag   = refinerun.RequestedByFlag
	RequestedByConfig = refinerun.RequestedByConfig
	RequestedByNone   = refinerun.RequestedByNone
)

// Verdict is what the evidence behind a result proves (#1743): refinerun's closed
// Verdict set (pending, verified, exited, unknown), derived from the store's result
// when the result is built and never stored. Its zero value is unknown.
type Verdict refinerun.Verdict

func (v Verdict) String() string { return refinerun.Verdict(v).String() }

// MarshalText renders the verdict's name in the JSON result.
func (v Verdict) MarshalText() ([]byte, error) { return []byte(v.String()), nil }

// RemoteTerminal is the handle of the run's terminal. Every key is always
// present; a part that does not apply is the empty string. Socket is the tmux
// server's: it is empty for a Herdr run (terminalSocket).
type RemoteTerminal struct {
	Backend  string `json:"backend"`
	Name     string `json:"name"`
	Socket   string `json:"socket"`
	Session  string `json:"session"`
	WindowID string `json:"windowId"`
	PaneID   string `json:"paneId"`
	Address  string `json:"address"`
}

// RemoteResult is the `--json` object: exactly these keys, in every state. The
// native URL is never captured (#1659): NativeURL is always null and the note
// says what to use instead; a run with no Remote Control session has an empty
// SessionName and NativeURLNote. ticketState, reopen and recovery are null unless
// they apply. RequestedBy is RequestedByFlag, RequestedByConfig or RequestedByNone
// in every state of a tracked result (#1743). RequestedBy, SessionName,
// NativeURLNote and the Claude app clause of Reopen describe the recorded run
// when a run record naming its requester was read, and this call's request
// otherwise (#1901). Verdict is pending for a launched or
// starting run, verified only for a verified Herdr run, and unknown for a worker,
// an unknown state and an active tmux run. Reason is for the human output only and never
// serialized, and so is Tracked, which is true for every result of a reserved
// launch (Remote Control or not, #1800) and false for the zero result of a launch
// that reserved nothing (whose RequestedBy stays empty).
type RemoteResult struct {
	State         RemoteState    `json:"state"`
	Previous      string         `json:"previous"`
	Runner        string         `json:"runner"`
	Repo          string         `json:"repo"`
	Issue         int            `json:"issue"`
	Workflow      string         `json:"workflow"`
	SessionName   string         `json:"sessionName"`
	Terminal      RemoteTerminal `json:"terminal"`
	TicketState   *string        `json:"ticketState"`
	Reopen        *string        `json:"reopen"`
	Recovery      *string        `json:"recovery"`
	NativeURL     *string        `json:"nativeUrl"`
	NativeURLNote string         `json:"nativeUrlNote"`
	LaunchID      string         `json:"launchId"`
	RequestedBy   string         `json:"requestedBy"`
	Verdict       Verdict        `json:"verdict"`

	Reason  string `json:"-"`
	Tracked bool   `json:"-"`
}

// RunStore is the part of *refinerun.Store a tracked launch uses; it is an
// interface only so a test can make the store misbehave.
type RunStore interface {
	Lookup(ctx context.Context, k refinerun.Key) (refinerun.Result, error)
	Reserve(ctx context.Context, k refinerun.Key, l refinerun.Launch) (refinerun.Result, error)
	Confirm(k refinerun.Key, launchID, generation string, p refinerun.Placement) error
	Release(k refinerun.Key, launchID, generation string) error
}

// LedgerPeeker is the part of *capacity.Ledger a tracked launch reads.
type LedgerPeeker interface {
	Peek() (capacity.Snapshot, error)
}

// RefineSeams are the collaborators of a tracked launch (Remote Control or not). A
// nil field uses the real one, except Placement, which only the caller can supply
// (package internal/run cannot import the sandbox launcher): a real sandbox launch
// without it fails before anything is reserved.
type RefineSeams struct {
	// Store is the refine-run record store (refinerun.New over refinerun.Dir()).
	Store RunStore
	// Ledger is the dispatch capacity ledger, read without a lock through Peek.
	Ledger LedgerPeeker
	// Outcomes re-reads one issue's open/closed state after a confirmed exit.
	Outcomes func(ctx context.Context, repo ticketstate.Repo, issue int) ticketstate.OutcomeResult
	// Placement resolves the sandbox container and container runtime the run's
	// agent will live in, for the launch directory. A host launch never calls it.
	Placement func(agent, dir string) (container, runtime string, err error)
	// NewLaunchID returns a fresh launch ID (sandbox.NewLaunchID).
	NewLaunchID func() (string, error)
	// Self returns this process's pid and /proc start time, the reserver the
	// record names (capacity.ProbeProcess of os.Getpid).
	Self func() (pid int, start string)
}

// remoteAdmitTimeout bounds the ledger read, the record lookup, the ticket-state
// read and the reservation together.
const remoteAdmitTimeout = 30 * time.Second

// remoteIdentity names the run a tracked launch starts: the Remote Control session
// name (empty for an ordinary launch, #1800), the GitHub repository (Opts.Repo,
// else the one the origin resolved to), the issue number, the launch directory, the workflow (one of the five
// refinerun workflows; Remote Control is refine or implement only), the agent, whether
// it runs on the host with no sandbox container, and who requested Remote Control
// (RequestedByFlag or RequestedByConfig, empty without one).
type remoteIdentity struct {
	Name        string
	Repo        ticketstate.Repo
	Issue       int
	Dir         string
	Workflow    string
	Agent       string
	Host        bool
	RequestedBy string
}

// key is the run's record key.
func (id remoteIdentity) key() refinerun.Key {
	return refinerun.Key{Repo: id.Repo.Owner + "/" + id.Repo.Name, Issue: id.Issue, Workflow: id.Workflow}
}

// runName is the tmux window name of a run: <issue>-<workflow> (`<n>-refine` or
// `<n>-implement`), the form the record store matches. A Herdr run is named
// refinerun.Key.TerminalName instead.
func runName(issue int, workflow string) string { return strconv.Itoa(issue) + "-" + workflow }

// remoteRun is one tracked launch's reservation flow: ledger Peek, record Lookup,
// ticket-state read, Reserve, then Confirm or Release around the spawn. Its record
// key carries the workflow, so a refine run and an implement run of one issue are
// two records.
type remoteRun struct {
	opts    Opts
	id      remoteIdentity
	key     refinerun.Key
	store   RunStore
	backend string
	// name is the window or terminal name the launch gives the run, recorded with
	// it: runName for tmux, refinerun.Key.TerminalName for Herdr.
	name string
	// socket and session are the tmux server and the bare session name the window
	// is created in. For Herdr, session is empty and socket is the endpoint of the
	// Core the terminal is created on, empty when it did not resolve (#2124).
	socket, session string
	// container and runtime are the sandbox the agent lives in; both empty for a host
	// launch.
	container, runtime string

	launchID string
	// generation is the host-private token Reserve minted for this run's record. It
	// authorizes Confirm and Release and is never exported: not in the environment,
	// the herdr-core argv, any Reason or the RemoteResult.
	generation string
	// verdict is the verdict of Reserve's Fresh result, the launched result's.
	verdict     refinerun.Verdict
	previous    string
	ticketState *string
}

// newRemoteRun resolves the sandbox placement of a sandbox launch (a host launch has
// none, and records an empty container and runtime), the one step that can fail
// before the reservation. Nothing has been reserved when it fails. name is the
// window or terminal name the launch gives the run.
func newRemoteRun(opts Opts, id remoteIdentity, backend, socket, session, name string) (*remoteRun, error) {
	var container, runtime string
	if !id.Host {
		if opts.Refine.Placement == nil {
			return nil, errors.New("the launch has no sandbox placement resolver to track the run with")
		}
		var err error
		container, runtime, err = opts.Refine.Placement(id.Agent, id.Dir)
		if err != nil {
			return nil, fmt.Errorf("the launch could not resolve the sandbox container of this repository: %w", err)
		}
		// Confirm refuses an invalid placement, but only after the window exists: check
		// it with the same validators now, while nothing is reserved. The values are
		// not echoed.
		if !sandbox.ValidSandboxContainerName(container) || !sandbox.ValidLaunchRuntime(runtime) {
			return nil, errors.New("the launch resolved an invalid sandbox container or container runtime for this repository")
		}
	}
	store := opts.Refine.Store
	if store == nil {
		store = refinerun.New(refinerun.Dir(), refinerun.Options{})
	}
	return &remoteRun{
		opts: opts, id: id, store: store, backend: backend, name: name, socket: socket, session: session,
		container: container, runtime: runtime, previous: PreviousNone, key: id.key(),
	}, nil
}

// admit decides whether this call may launch. It reads the ledger, then the
// run's record, then (after a confirmed exit) the issue's state, then reserves.
// launch is true only when the reservation was written: the caller must then
// spawn and Confirm or Release. Any other outcome is a finished result and
// nothing was spawned. err is only a launch ID that could not be generated; the
// reservation was not written then.
func (r *remoteRun) admit() (res RemoteResult, launch bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), remoteAdmitTimeout)
	defer cancel()

	snap, perr := r.ledger().Peek()
	if perr != nil {
		return r.unknown(ledgerUnreadableReason, refinerun.Record{}), false, nil
	}
	var own capacity.Entry
	if r.opts.Reservation != "" {
		var ok bool
		if own, ok = r.ownEntry(snap); !ok {
			return r.refuse(reservationReason, reservationRecovery, refinerun.Record{}), false, nil
		}
		// Only the caller's own entry is skipped: any other one still holds the key.
		snap.Entries = slices.DeleteFunc(slices.Clone(snap.Entries), func(e capacity.Entry) bool { return e.HolderID == own.HolderID })
	}
	if _, held := heldBy(snap, r.key); held {
		return r.worker(), false, nil
	}

	look, lerr := r.store.Lookup(ctx, r.key)
	if lerr != nil {
		// Fail closed whatever State came back with the error.
		look.State = refinerun.Unknown
		look.Reason = storeFailureReason(look.Reason)
	}
	// With the legacy check on, a Herdr launch meeting a tmux run the lookup did
	// not prove over says how to drain it (#1802).
	if r.opts.DeclineLegacy != nil && r.backend == refinerun.BackendHerdr && look.Record.Backend == refinerun.BackendTmux {
		switch look.State {
		case refinerun.Starting, refinerun.Active, refinerun.Unknown:
			return r.legacyRecord(look.Record), false, nil
		}
	}
	switch look.State {
	case refinerun.Fresh:
	case refinerun.Starting:
		return r.fromRecord(StateStarting, look), false, nil
	case refinerun.Active:
		return r.fromRecord(StateActive, look), false, nil
	case refinerun.Exited:
		// The classifier already deleted the record: a retry after this point
		// reports previous none, which is accepted (the run is proven gone).
		r.previous = PreviousFinished
		if res, ok := r.readOutcome(ctx); !ok {
			return res, false, nil
		}
	default:
		return r.unknownFrom(look), false, nil
	}

	newID := r.opts.Refine.NewLaunchID
	if newID == nil {
		newID = sandbox.NewLaunchID
	}
	if r.opts.Reservation != "" {
		// The ledger entry named the run at admission.
		newID = func() (string, error) { return own.LaunchID, nil }
	}
	launchID, gerr := newID()
	if gerr != nil {
		return RemoteResult{}, false, fmt.Errorf("generating the launch ID: %w", gerr)
	}
	pid, start := os.Getpid(), ""
	if r.opts.Refine.Self != nil {
		pid, start = r.opts.Refine.Self()
	} else {
		// An unavailable start time (a host without /proc) is accepted: the record
		// then relies on the launcher's pid liveness alone.
		start, _ = capacity.ProbeProcess(pid)
	}
	reserved, rerr := r.store.Reserve(ctx, r.key, refinerun.Launch{
		LauncherPID: pid, LauncherStart: start, Backend: r.backend,
		Socket: r.socket, Session: r.session, LaunchID: launchID, Name: r.name,
		RequestedBy: r.id.RequestedBy,
	})
	if rerr != nil {
		// Fail closed whatever State came back with the error: nothing launches.
		reserved.State = refinerun.Unknown
		reserved.Reason = storeFailureReason(reserved.Reason)
	}
	switch reserved.State {
	case refinerun.Fresh:
		r.launchID, r.generation, r.verdict = launchID, reserved.Record.Generation, reserved.Verdict
		// The supervisor or a reconcile may have moved the reservation meanwhile.
		if r.opts.Reservation != "" {
			held, err := r.stillReserved(launchID)
			reason, recovery := reservationReason, reservationRecovery
			if err != nil {
				reason, recovery = ledgerUnreadableReason, ledgerRecovery
			}
			if !held {
				if err := r.store.Release(r.key, r.launchID, r.generation); err != nil {
					// The store's errors are path-free.
					reason += ", and the run reservation could not be released: " + err.Error()
				}
				return r.refuse(reason, recovery, refinerun.Record{}), false, nil
			}
		}
		return RemoteResult{}, true, nil
	case refinerun.Starting:
		return r.fromRecord(StateStarting, reserved), false, nil
	case refinerun.Active:
		return r.fromRecord(StateActive, reserved), false, nil
	}
	return r.unknownFrom(reserved), false, nil
}

// ledgerUnreadableReason is the fixed reason of an unreadable capacity ledger.
const ledgerUnreadableReason = "the dispatch capacity ledger cannot be read"

// The fixed refusal of a --reservation that is not this run's. Neither line holds
// the holder ID.
const (
	reservationReason   = "the capacity reservation given to this launch is not this run's open Herdr Core reservation"
	reservationRecovery = "nothing was launched: check cenci dispatch status; the babysit supervisor that reserved the slot settles it and reserves again"
)

// ownEntry is the ledger entry --reservation names. ok is true only for the open
// reservation of a Core worker of this repository and number whose kind runs this
// workflow, under this run's terminal name and on this launch's Core: the slot's
// evidence reader probes that Core by that name. An entry naming no Core is
// accepted on any; one naming a Core is refused by a launch whose own endpoint did
// not resolve (#2130).
func (r *remoteRun) ownEntry(snap capacity.Snapshot) (capacity.Entry, bool) {
	e, ok := snap.Holder(r.opts.Reservation)
	return e, ok && e.Core() && e.State == capacity.StateReserved && e.Kind.Workflow() == r.key.Workflow &&
		e.Ticket == r.key.Issue && strings.EqualFold(e.Repo, r.key.Repo) && e.Window == r.name &&
		(e.CoreEndpoint == "" || e.CoreEndpoint == r.socket)
}

// stillReserved re-reads the ledger just before the spawn: the reservation must
// still be open under the launch ID the run took from it. An error is a ledger
// that cannot be read.
func (r *remoteRun) stillReserved(launchID string) (bool, error) {
	snap, err := r.ledger().Peek()
	if err != nil {
		return false, err
	}
	e, ok := r.ownEntry(snap)
	return ok && e.LaunchID == launchID, nil
}

// ledger is the dispatch capacity ledger the run reads.
func (r *remoteRun) ledger() LedgerPeeker {
	if r.opts.Refine.Ledger != nil {
		return r.opts.Refine.Ledger
	}
	return capacity.NewLedger(capacity.Dir(), capacity.Options{})
}

// heldBy is the ledger entry of a worker holding the key's number.
func heldBy(snap capacity.Snapshot, k refinerun.Key) (capacity.Entry, bool) {
	for _, e := range snap.Entries {
		if strings.EqualFold(e.Repo, k.Repo) && e.Ticket == k.Issue {
			return e, true
		}
	}
	return capacity.Entry{}, false
}

// storeFailureReason keeps the store's own fixed, path-free reason and falls back
// to one of this file's when it gave none; the store's error is never echoed.
func storeFailureReason(reason string) string {
	if reason != "" {
		return reason
	}
	return "the refine-run store could not answer"
}

// readOutcome re-reads the issue's open/closed state after a confirmed exit. An
// unreadable state is unknown and nothing launches (P20); otherwise ok is true and
// the state is remembered for the launched result.
func (r *remoteRun) readOutcome(ctx context.Context) (RemoteResult, bool) {
	read := r.opts.Refine.Outcomes
	if read == nil {
		read = readIssueOutcome
	}
	out := read(ctx, r.id.Repo, r.key.Issue)
	var state string
	switch {
	case out.Err != nil:
	case out.Outcome == ticketstate.OutcomeOpen:
		state = "open"
	case out.Outcome == ticketstate.OutcomeIssueClosed, out.Outcome == ticketstate.OutcomePRMerged, out.Outcome == ticketstate.OutcomePRClosedUnmerged:
		state = "closed"
	}
	if state == "" {
		return r.unknown("the issue's state cannot be read after the previous run finished", refinerun.Record{}), false
	}
	r.ticketState = &state
	return RemoteResult{}, true
}

// readIssueOutcome is the real outcome reader: one issue through ticketstate.Reader.
func readIssueOutcome(ctx context.Context, repo ticketstate.Repo, issue int) ticketstate.OutcomeResult {
	res, ok := (&ticketstate.Reader{}).ReadOutcomes(ctx, repo, []int{issue})[issue]
	if !ok {
		return ticketstate.OutcomeResult{Err: errors.New("no outcome was returned")}
	}
	return res
}

// confirm records where the new run lives. A failure leaves the reservation in
// place: the window or terminal exists.
//
// stale is true when the store refused the confirm because the record is no longer
// this launch's reservation (refinerun.ErrNotOwned: it was replaced by another
// launch, is gone, or was already confirmed); err is nil then, and the caller reports notOwned()
// instead of a launched run. Every other failure is err and keeps wrapping
// ErrWindowSpawned at the call sites.
func (r *remoteRun) confirm(p refinerun.Placement) (stale bool, err error) {
	p.Container, p.Runtime = r.container, r.runtime
	err = r.store.Confirm(r.key, r.launchID, r.generation, p)
	switch {
	case err == nil:
		return false, nil
	case errors.Is(err, refinerun.ErrNotOwned):
		return true, nil
	}
	return false, fmt.Errorf("recording the %s run: %w", r.key.Workflow, err)
}

// release gives the reservation back after a launch that provably created no
// window or terminal, and returns cause. A release that itself fails is added to
// the message, so the stuck reservation is visible.
func (r *remoteRun) release(cause error) error {
	if err := r.store.Release(r.key, r.launchID, r.generation); err != nil {
		return fmt.Errorf("%w (the reservation could not be released: %v)", cause, err)
	}
	return cause
}

// killedBySignal reports whether err is a launcher process that a signal ended (an
// OOM kill, a SIGTERM): an *exec.ExitError with no exit code. Such a launcher
// cannot prove it had not created the window or terminal yet, unlike one that
// ran to a non-zero exit and refused.
func killedBySignal(err error) bool {
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr) && exitErr.ExitCode() < 0
}

// afterTmuxSpawnError settles the reservation after NewWindowIDs failed: released
// unless tmux may already have created the window (ErrWindowMayExist), the call
// timed out or tmux was killed by a signal, which keeps the record so the next
// call classifies it.
func (r *remoteRun) afterTmuxSpawnError(err error) error {
	if errors.Is(err, tmux.ErrWindowMayExist) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if killedBySignal(err) {
		return fmt.Errorf("%w; the tmux window may exist, inspect the session before retrying", err)
	}
	return r.release(err)
}

// commandPrefix is the shell assignment that hands the launch ID to `cenci open`,
// placed after the `cd` prefix like CENCI_ATTENDED so it reaches the agent
// command and not the cd.
func (r *remoteRun) commandPrefix() string {
	return sandbox.RunLaunchIDEnvName + "=" + r.launchID + " "
}

// launched is the result of the run this call started.
func (r *remoteRun) launched(p refinerun.Placement) RemoteResult {
	res := r.base(StateLaunched)
	res.LaunchID, res.Verdict = r.launchID, Verdict(r.verdict)
	res.Terminal = RemoteTerminal{
		Backend: r.backend, Name: r.name, Socket: terminalSocket(r.backend, r.socket), Session: r.session,
		WindowID: p.WindowID, PaneID: p.PaneID, Address: p.Address,
	}
	res.Reopen = r.reopen(res.Terminal)
	return res
}

// worker is the result for an issue a dispatch worker holds.
func (r *remoteRun) worker() RemoteResult {
	res := r.base(StateActive)
	res.Runner = RunnerWorker
	return res
}

// describing is r as it describes the run rec records (#1901): the recorded
// requester, and that run's Claude app session name, or no name for a run without
// Remote Control. A record that names no requester (none was
// read, or an earlier release wrote it) leaves this call's own request. It is for
// building a result only: r itself is not changed.
func (r *remoteRun) describing(rec refinerun.Record) *remoteRun {
	if rec.RequestedBy == "" {
		return r
	}
	d := *r
	d.id.RequestedBy = rec.RequestedBy
	switch {
	case rec.RequestedBy == RequestedByNone:
		d.id.Name = ""
	case d.id.Name == "":
		d.id.Name = remoteSessionName(d.id.Repo, d.key.Issue, d.key.Workflow)
	}
	return &d
}

// fromRecord is the result for a run another call recorded, with the verdict the
// store derived for it, described by that run's recorded request.
func (r *remoteRun) fromRecord(state RemoteState, found refinerun.Result) RemoteResult {
	r = r.describing(found.Record)
	res := r.base(state)
	res.LaunchID, res.Verdict = found.Record.LaunchID, Verdict(found.Verdict)
	res.Terminal = recordTerminal(found.Record, r.backend, r.name)
	res.Reopen = r.reopen(res.Terminal)
	return res
}

// unknown is the result for a state that could not be proven. reason is one of
// the fixed, path-free strings of refinerun or of this file, never a probed value.
// With a record, the result is described by that run's recorded request.
func (r *remoteRun) unknown(reason string, rec refinerun.Record) RemoteResult {
	res := r.describing(rec).base(StateUnknown)
	res.Reason = reason
	res.LaunchID = rec.LaunchID
	res.Terminal = recordTerminal(rec, r.backend, r.name)
	recovery := fmt.Sprintf("close the terminal named %q (the tmux window or the Herdr terminal) or wait for the backend to answer, then run this command again", res.Terminal.Name)
	res.Recovery = &recovery
	return res
}

// heldRecovery is the recovery line of a reservation held because its program may
// still run: closing a terminal or waiting does not clear it. heldRetry goes
// before it for a hold that a later run may clear.
const (
	heldRecovery = "confirm that no terminal or process of this run remains on the host or in a sandbox, delete its record file as described in watch/docs/herdr-run-identity.md (its name comes from sha256sum on Linux, shasum -a 256 on macOS), then run this command again"
	heldRetry    = "run this command again first, and start the container runtime if it does not answer; if the run is still held, "
)

// unknownFrom is unknown for a store result. A held reservation names the manual
// step (heldRecovery), after a retry where one may help. When the run's own terminal has finished but its exit is
// not proven, the recovery line names the command that removes that terminal;
// cenci never removes it itself. The command runs against the caller's ambient
// Core and an address is unique per Core only, so a record that stores its
// endpoint (#2124) adds that caveat, never the path.
func (r *remoteRun) unknownFrom(found refinerun.Result) RemoteResult {
	res := r.unknown(found.Reason, found.Record)
	if found.HeldReservation() {
		recovery := heldRecovery
		if found.HeldRetryable() {
			recovery = heldRetry + recovery
		}
		res.Recovery = &recovery
		return res
	}
	if found.FinishedUnproven() && res.Terminal.Address != "" {
		onCore := ""
		if found.Record.Socket != "" {
			onCore = " against the Core the run was launched on (set HC_SOCKET to it first)"
		}
		recovery := fmt.Sprintf("the terminal named %q has finished but its run is not proven over: run this command again, and if it is still unknown remove the finished terminal with herdr-core rm %s%s, then run this command again", res.Terminal.Name, res.Terminal.Address, onCore)
		res.Recovery = &recovery
	}
	return res
}

// staleConfirmReason is the fixed reason of a launch whose confirm the store
// refused. It echoes no stored or probed value.
const staleConfirmReason = "this run's reservation was no longer held when its launch was confirmed"

// untrackedNote is the fixed clause a post-spawn failure carries after a refused
// confirm, so the exit 3 error still says the terminal is running and untracked.
// Like notOwned's recovery it names only the run's terminal: no generation, no path.
func (r *remoteRun) untrackedNote() string {
	return fmt.Sprintf("the reservation was no longer held when the launch was confirmed, so the terminal named %q is still running but no record tracks it: close that terminal, then run this command again", r.name)
}

// notOwned is the result for a launch whose Confirm the store refused: the
// terminal exists but no record tracks it, so the state is unknown (exit 1 with a
// nil error), never launched. It carries no record handle (the launch ID, address,
// window id and pane id are all left out) and fixed, path-free text that names only
// the run's terminal; the generation never reaches it.
func (r *remoteRun) notOwned() RemoteResult {
	res := r.base(StateUnknown)
	res.Reason = staleConfirmReason
	recovery := fmt.Sprintf("the launch was refused after its terminal opened, so the terminal named %q (the tmux window or the Herdr terminal) is still running but no record tracks it: close that terminal, then run this command again", res.Terminal.Name)
	res.Recovery = &recovery
	return res
}

// base is the result every state starts from. Its runner is the workflow that holds
// the issue, which worker() replaces for a dispatch worker. The session name,
// requester and native URL note come from r.id: this call's request, or the
// recorded run's when r comes from describing. The note belongs to a Remote
// Control session, so an ordinary run carries none and says requestedBy none
// (#1743). Its verdict is unknown until the state sets another.
func (r *remoteRun) base(state RemoteState) RemoteResult {
	requestedBy := r.id.RequestedBy
	if requestedBy == "" {
		requestedBy = RequestedByNone
	}
	res := RemoteResult{
		State:       state,
		Previous:    r.previous,
		Runner:      r.key.Workflow,
		Repo:        r.key.Repo,
		Issue:       r.key.Issue,
		Workflow:    r.key.Workflow,
		SessionName: r.id.Name,
		Terminal:    RemoteTerminal{Backend: r.backend, Name: r.name},
		TicketState: r.ticketState,
		RequestedBy: requestedBy,
		Tracked:     true,
	}
	if r.id.Name != "" {
		res.NativeURLNote = nativeURLNote(r.id.Name)
	}
	return res
}

// recordTerminal is a record's terminal handle; a call with no record yet falls
// back to the launching backend and the run's name.
func recordTerminal(rec refinerun.Record, backend, name string) RemoteTerminal {
	if rec.Backend == "" {
		return RemoteTerminal{Backend: backend, Name: name}
	}
	return RemoteTerminal{
		Backend: rec.Backend, Name: rec.Name, Socket: terminalSocket(rec.Backend, rec.Socket), Session: rec.Session,
		WindowID: rec.WindowID, PaneID: rec.PaneID, Address: rec.Address,
	}
}

// terminalSocket is the socket a result shows: the tmux server's. A Core run's
// endpoint is host state the record keeps and no result prints.
func terminalSocket(backend, socket string) string {
	if backend == refinerun.BackendHerdr {
		return ""
	}
	return socket
}

// reopen is the line that tells a developer how to get back into the run: the
// Claude app session name r.id holds for a Remote Control run (an ordinary run
// has none; a found run's name is the recorded run's, see describing); for
// a Herdr run, the Core terminal to open in Herdr Mobile (#1743), with its address
// once recorded; and the attach command once the terminal's handle is recorded. A
// worker's session has no terminal cenci can name. nil when there is nothing to say.
func (r *remoteRun) reopen(t RemoteTerminal) *string {
	var parts []string
	if r.id.Name != "" {
		parts = append(parts, fmt.Sprintf("open %q in the Claude app", r.id.Name))
	}
	if t.Backend == "herdr" && t.Name != "" {
		at := ""
		if t.Address != "" {
			at = " at " + t.Address
		}
		parts = append(parts, fmt.Sprintf("open the terminal %q%s in Herdr Mobile (Inbox or Search)", t.Name, at))
	}
	switch {
	case t.Backend == "herdr" && t.Address != "":
		parts = append(parts, "attach the terminal: "+HerdrAttachCommand(t.Address))
	case t.Backend == "tmux" && t.Socket != "" && t.Session != "" && t.WindowID != "":
		parts = append(parts, "attach the terminal: tmux -S "+shellQuote(t.Socket)+" attach -t "+shellQuote("="+t.Session+":"+t.WindowID))
	}
	if len(parts) == 0 {
		return nil
	}
	line := strings.Join(parts, ", or ")
	return &line
}

// HerdrAttachCommand is the command that attaches to the Herdr Core terminal at
// address: the one wording `reopen` and `cenci runs` show.
func HerdrAttachCommand(address string) string { return "herdr-core attach " + address }

// nativeURLNote is the fixed statement that no native URL is returned (#1659):
// the installed client exposes the in-app name and the terminal handle only.
func nativeURLNote(sessionName string) string {
	return fmt.Sprintf("no native URL is captured: the installed client exposes only the in-app name and the terminal handle (open %q in the Claude app, or attach the terminal)", sessionName)
}
