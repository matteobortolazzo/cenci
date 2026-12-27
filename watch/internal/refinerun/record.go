// Package refinerun is the per-user store of refine-run records under
// $XDG_STATE_HOME/cenci/refine-runs/ (#1658): one record per (repository,
// number, workflow) key, reserved before a launch, confirmed once the launch has
// a window or terminal, and released when a launch fails before it spawned.
//
// The store is a capacity.Store (directory and parent 0700, owned by the uid, no
// symlink, a whole-store flock, bounded reads, temp+rename writes). A record is
// read only after an Lstat shows a regular file owned by the caller's uid with
// no group or other write bit, and it decodes strictly. Anything the store
// cannot read with certainty classifies Unknown and is never rewritten or
// deleted: a record is removed only on a proven exit or an explicit pre-spawn
// Release.
//
// Every record written is schema 3. It carries a generation: a random 32-hex
// token Reserve mints, distinct from the launch ID (which is exported into the
// agent's environment), that only this host store and the reserving caller
// know. Confirm and Release need it as well as the launch ID. A schema 1 or 2
// record from an older release is classified by the same rule as before,
// deleted only on a proven exit, and never confirmed, released or rewritten. An
// older release reads a schema 3 record as unknown.
//
// Schema 3 (#1799) keys a run by repository, number and workflow, for the five
// workflows of the closed set, and derives the subject (issue or PR) from the
// workflow. It also stores who requested the run's Remote Control session
// (#1901: flag, config or none). That requestedBy key is the one key a schema 3
// record may lack, because an earlier release wrote none; it is not part of the
// run's identity. A confirmed Herdr run also records the evidence Confirm read: the
// terminal's Core-owned created_ms and pid, the terminal process's start
// identity and a Core instance derived from its parent process. A run is
// verified only when a later check finds every piece of that evidence matching.
// The Core-owned fields are address, name, pid, created_ms and state; labels,
// titles, status and every other terminal metadata are writable by the
// terminal's own process and are never read as evidence, and neither is any
// repository-writable file or copied checkpoint.
//
// The probes behind a classification run with the store lock released: Lookup
// and Reserve read a snapshot under the lock, probe without it, then take the
// lock again and act only when the record is still the one they probed.
//
// Errors and reasons are path-free and never echo a stored or probed value.
//
// It imports only the stdlib, internal/capacity, internal/sandbox,
// internal/tmux and internal/herdr (never internal/run, internal/dispatch,
// internal/daemon or internal/ipc), and nothing outside it reads the store, so
// no record field reaches the daemon snapshot and the capacity ledger is never
// touched.
package refinerun

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
)

// Typed, path-free errors. Detect them with errors.Is. Every one of them comes
// with an Unknown result.
var (
	ErrInvalid         = errors.New("invalid refine-run key, launch or placement")
	ErrUnresolved      = errors.New("the refine-run store directory cannot be resolved")
	ErrUntrustedStore  = errors.New("the refine-run store is untrusted (symlink, not a directory, foreign-owned or group/other-writable)")
	ErrUntrustedRecord = errors.New("a refine-run record is not a regular file owned by this user without group or other write")
	ErrNotRegular      = errors.New("a refine-run record is not a regular file of bounded size")
	ErrCorrupt         = errors.New("a refine-run record is corrupt")
	ErrUnknownSchema   = errors.New("a refine-run record has an unknown schema")
	ErrKeyMismatch     = errors.New("a refine-run record belongs to another key")
	ErrLockUnavailable = errors.New("the refine-run store lock is unavailable")
	ErrIO              = errors.New("the refine-run store could not be read or written")
	// ErrNotOwned refuses a Confirm or Release: there is no record, it is not a
	// schema 3 reservation, or another launch or generation holds it.
	ErrNotOwned = errors.New("the refine-run record is not a reservation held by this launch")
)

const (
	// schemaVersion is the only schema written. Schemas 1 and 2 are legacy
	// records, read and classified, never written.
	schemaVersion = 3
	schema2       = 2
	legacySchema  = 1
	// The five workflows of the closed set; every other workflow name is refused.
	// Schemas 1 and 2 carry only the first two.
	WorkflowRefine        = "refine"
	WorkflowImplement     = "implement"
	WorkflowCIRepair      = "ci-repair"
	WorkflowMergeRepair   = "merge-repair"
	WorkflowBabysitReview = "babysit-review"
	// SubjectIssue and SubjectPR are what a key's number names, derived from the
	// workflow: refine and implement take an issue; ci-repair, merge-repair and
	// babysit-review take a pull request.
	SubjectIssue   = "issue"
	SubjectPR      = "pr"
	BackendTmux    = "tmux"
	BackendHerdr   = "herdr"
	StatusReserved = "reserved"
	// StatusConfirmed: the launch has a window and pane, or a Herdr address.
	StatusConfirmed = "confirmed"
	// RequestedByFlag, RequestedByConfig and RequestedByNone are the closed set of
	// who asked for a run's Remote Control session.
	RequestedByFlag   = "flag"
	RequestedByConfig = "config"
	RequestedByNone   = "none"
)

var (
	// repoPattern bounds the repository to GitHub's maximum (owner 39 characters,
	// name 100). It keeps the key short; that an encoded record fits under the
	// store's read cap is enforced by write (maxRecordBytes), not by this bound.
	repoPattern  = regexp.MustCompile(`^[a-z0-9_.-]{1,39}/[a-z0-9_.-]{1,100}$`)
	startPattern = regexp.MustCompile(`^[0-9]*$`)
	// sessionPattern: the bare tmux session name (no leading '=', which a caller
	// adds only to build a tmux target), with no control character and no ':' or
	// '.', so it can never shift a listing column or a target.
	sessionPattern = regexp.MustCompile(`^[^\x00-\x1f\x7f:.=][^\x00-\x1f\x7f:.]{0,255}$`)
)

// maxRecordBytes is capacity's 4096-byte read cap (its unexported maxFileBytes):
// a record longer than this would be refused by every later read, so write
// refuses to create one.
const maxRecordBytes = 4096

// State is a record's classification. The zero value is Unknown, so a result
// nothing set fails closed: the caller must not launch.
type State int

const (
	// Unknown: the state could not be proven. Any record is kept, and the
	// classifier never rewrites it. Unknown says nothing about whether a window
	// or terminal of the run exists, so a caller must assume neither.
	Unknown State = iota
	// Fresh: there was no record (or an exited one). Reserve returns it after
	// writing a reservation; Lookup returns it for "no record" and writes nothing.
	Fresh
	// Starting: the launch is under way and not yet provably running.
	Starting
	// Active: a process carries the launch ID and the recorded pane carries the
	// same ID (tmux), or Core's terminal, the host process and the launch's
	// process all match the evidence recorded at Confirm (schema 3 Herdr).
	Active
	// Exited: the launch is proven gone. Lookup deletes the record and
	// Inventory leaves it in place.
	Exited
)

func (s State) String() string {
	switch s {
	case Fresh:
		return "fresh"
	case Starting:
		return "starting"
	case Active:
		return "active"
	case Exited:
		return "exited"
	}
	return "unknown"
}

// Verdict is the closed set a caller reads beside State. The zero value is
// VerdictUnknown, so a result nothing set claims nothing.
type Verdict int

const (
	// VerdictUnknown: nothing is proven about the run. It covers every Unknown
	// State, a legacy or tmux run that is Active (no verified evidence exists for
	// them: @cenci-launch-id is a pane option the pane's own process can write)
	// and Lookup's "no record" Fresh, which says nothing about a run.
	VerdictUnknown Verdict = iota
	// VerdictPending: the launch is under way. A Starting record, or the Fresh
	// Reserve returns for its own reservation.
	VerdictPending
	// VerdictVerified: a schema 3 Herdr run whose every piece of evidence matched:
	// the Core terminal (address, name, created_ms, pid, state live), its host
	// process start, the derived Core instance and the process carrying the
	// launch ID. It is the only Active that is verified.
	VerdictVerified
	// VerdictExited: the run is proven gone. Inventory retains its record.
	VerdictExited
)

func (v Verdict) String() string {
	switch v {
	case VerdictPending:
		return "pending"
	case VerdictVerified:
		return "verified"
	case VerdictExited:
		return "exited"
	}
	return "unknown"
}

// verdictOf derives the verdict from a state and the record it was reached on.
// Every Result is built through result, so this is the only place a verdict is
// decided. Fresh is pending only for Reserve's own reservation, which carries
// the reserved record; Lookup's "no record" Fresh carries none and is unknown.
// Active is verified only for a schema 3 Herdr record, whose classifier reaches
// Active only through the verified path.
func verdictOf(state State, rec Record) Verdict {
	switch state {
	case Starting:
		return VerdictPending
	case Fresh:
		if rec.Status == StatusReserved {
			return VerdictPending
		}
	case Active:
		if rec.Schema == schemaVersion && rec.Backend == BackendHerdr {
			return VerdictVerified
		}
	case Exited:
		return VerdictExited
	}
	return VerdictUnknown
}

// Key identifies one refine run. Repo is `owner/name` (case-insensitive). Issue
// is the number of the subject the workflow runs on: an issue for refine and
// implement, a pull request for ci-repair, merge-repair and babysit-review.
type Key struct {
	Repo     string
	Issue    int
	Workflow string
}

// workflowSubject is the closed workflow set, with the subject each one runs on.
var workflowSubject = map[string]string{
	WorkflowRefine:        SubjectIssue,
	WorkflowImplement:     SubjectIssue,
	WorkflowCIRepair:      SubjectPR,
	WorkflowMergeRepair:   SubjectPR,
	WorkflowBabysitReview: SubjectPR,
}

// normalize lowercases the repository and validates the key: a workflow outside
// the closed set of five is refused.
func (k Key) normalize() (Key, error) {
	k.Repo = strings.ToLower(k.Repo)
	if _, ok := workflowSubject[k.Workflow]; !ok || !repoPattern.MatchString(k.Repo) || k.Issue <= 0 {
		return Key{}, ErrInvalid
	}
	return k, nil
}

// Subject is SubjectIssue or SubjectPR, derived from the workflow ("" for a
// workflow outside the set).
func (k Key) Subject() string { return workflowSubject[k.Workflow] }

// legacyWorkflow reports whether a schema 1 or 2 record may carry the workflow.
func legacyWorkflow(workflow string) bool {
	return workflow == WorkflowRefine || workflow == WorkflowImplement
}

// fileName is <sha256-hex of "owner/name\x00number\x00workflow">.json.
func (k Key) fileName() (string, error) {
	k, err := k.normalize()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(k.Repo + "\x00" + strconv.Itoa(k.Issue) + "\x00" + k.Workflow))
	return hex.EncodeToString(sum[:]) + ".json", nil
}

// runName is the bare window or terminal name of the run: <number>-<workflow>.
// Schema 1 and 2 records carry only this name, for refine and implement.
func (k Key) runName() string { return strconv.Itoa(k.Issue) + "-" + k.Workflow }

// TerminalName is the repo-scoped Core terminal name of the run:
// <number>-<workflow>-<first 8 hex of the SHA-256 of the lowercased repository>.
// Core keeps --name unique among live terminals, so the bare name collides
// across repositories; this one does not, and herdr.ValidTarget accepts it. The
// store records it as the run's name; a launch carries it through Launch.Name.
func (k Key) TerminalName() string {
	sum := sha256.Sum256([]byte(strings.ToLower(k.Repo)))
	return k.runName() + "-" + hex.EncodeToString(sum[:4])
}

// validName reports whether name is one of the two names a schema 3 record may
// carry for k: the repo-scoped TerminalName, or the bare name. A Herdr run on a
// pull request has no bare form: herdr.ValidTarget refuses <n>-ci-repair, so such
// a terminal could never be probed by name.
func (k Key) validName(backend, name string) bool {
	switch name {
	case k.TerminalName():
		return true
	case k.runName():
		return backend != BackendHerdr || k.Subject() != SubjectPR
	}
	return false
}

// defaultName is the name recorded when Launch.Name is empty: the bare name for
// tmux and for Herdr refine and implement (what internal/run launches today), and
// the repo-scoped name for a Herdr run on a pull request.
func (k Key) defaultName(backend string) string {
	if backend == BackendHerdr && k.Subject() == SubjectPR {
		return k.TerminalName()
	}
	return k.runName()
}

// Launch is what Reserve records before anything spawns: the reserving
// process (pid and /proc start time), the backend, the socket, the tmux session
// the window will be created in (tmux only), the launch ID the run will carry
// and the terminal name it will be given.
//
// Socket is the tmux server socket for tmux. For Herdr it is the endpoint of the
// Core the terminal will live on, which every later read of the run uses; empty
// means the ambient Core of whoever reads. Reserve refuses a Herdr socket that is
// not a clean absolute path.
//
// Session is the BARE tmux session name, as list-panes reports it, never the
// exact target "=<name>": the classifier compares it with the listed session
// names, and a caller adds the '=' only when it builds a tmux target (a leading
// '=' is refused).
//
// Name is optional: empty means the default (the bare <n>-<workflow> for tmux
// and for Herdr refine and implement, the repo-scoped Key.TerminalName for a
// Herdr run on a pull request). Any other value than the bare name or
// TerminalName is refused. The recorded name must equal the name the launch
// really gives the terminal, because a later check compares it with Core's.
//
// RequestedBy is who asked for the run's Remote Control session: RequestedByFlag,
// RequestedByConfig or RequestedByNone. Empty means none; any other value is
// refused.
type Launch struct {
	LauncherPID   int
	LauncherStart string
	Backend       string
	Socket        string
	Session       string
	LaunchID      string
	Name          string
	RequestedBy   string
}

// Placement is what Confirm records once the launch exists: the window and
// pane ids (tmux) or the Herdr address, and the container and runtime the
// agent runs in. A schema 3 Herdr launch with no container (a host launch)
// leaves both empty; a host launch whose evidence is empty can never prove an
// exit.
type Placement struct {
	WindowID, PaneID, Address, Container, Runtime string
}

// Record is a record file: schema 3, or a read-only schema 1 or 2 record, whose
// Subject and evidence are empty, and whose Generation is empty for schema 1.
//
// Socket is the Launch's: the tmux server socket, or for a Herdr run the endpoint
// of its Core, which every later read and stop of the run uses. An empty Herdr
// Socket, as on records from earlier releases, means the ambient Core.
//
// Generation is the host-private token that authorizes Confirm and Release.
// Only the Fresh result of the Reserve that minted it carries it; every other
// Result has it zeroed, and it must never be printed, logged or exported.
//
// TerminalPid, TerminalStart, TerminalCreatedMs and CoreInstance are the
// evidence Confirm read for a Herdr run: the terminal process Core reported, that
// process's start identity, Core's creation time of the terminal and the derived
// Core instance (`<ppid>:<ppid start>` of the terminal process). They are
// all-or-nothing: a reserved record, a tmux record and a Herdr run whose
// evidence could not be read all carry none, and such a run is never verified.
//
// RequestedBy is the Launch's requester as stored. It is empty, and absent from
// the file, only for a record an earlier release wrote.
type Record struct {
	Schema            int       `json:"schema"`
	Repo              string    `json:"repo"`
	Issue             int       `json:"issue"`
	Workflow          string    `json:"workflow"`
	Subject           string    `json:"subject"`
	LauncherPID       int       `json:"launcherPid"`
	LauncherStart     string    `json:"launcherStart"`
	Backend           string    `json:"backend"`
	Socket            string    `json:"socket"`
	Session           string    `json:"session"`
	WindowID          string    `json:"windowId"`
	PaneID            string    `json:"paneId"`
	Address           string    `json:"address"`
	LaunchID          string    `json:"launchId"`
	Container         string    `json:"container"`
	Runtime           string    `json:"runtime"`
	Name              string    `json:"name"`
	Status            string    `json:"status"`
	ReservedAt        time.Time `json:"reservedAt"`
	ConfirmedAt       time.Time `json:"confirmedAt"`
	Generation        string    `json:"generation"`
	TerminalPid       int       `json:"terminalPid"`
	TerminalStart     string    `json:"terminalStart"`
	TerminalCreatedMs int64     `json:"terminalCreatedMs"`
	CoreInstance      string    `json:"coreInstance"`
	RequestedBy       string    `json:"requestedBy,omitempty"`
}

// legacyKeys is the schema 1 key set.
var legacyKeys = []string{
	"schema", "repo", "issue", "workflow", "launcherPid", "launcherStart", "backend",
	"socket", "session", "windowId", "paneId", "address", "launchId", "container",
	"runtime", "name", "status", "reservedAt", "confirmedAt",
}

// recordKeys is, per schema, every key a record must carry, in this case, with
// no other key and no null: schema 2 is schema 1 plus generation, schema 3 is
// schema 2 plus subject and the four evidence fields. It is checked on the key
// set, not on occurrences: a key repeated in the file collapses in that set and
// encoding/json keeps the last value, so the full struct is validated
// afterwards as well. requestedBy is deliberately not listed: a schema 3 record
// may lack it (see decodeRecord).
var recordKeys = map[int][]string{
	legacySchema: legacyKeys,
	schema2:      append(slices.Clone(legacyKeys), "generation"),
	schemaVersion: append(slices.Clone(legacyKeys), "generation", "subject", "terminalPid", "terminalStart",
		"terminalCreatedMs", "coreInstance"),
}

// evidence is what Confirm read about a Herdr terminal: the values a later check
// compares with a fresh reading.
type evidence struct {
	pid       int
	start     string
	createdMs int64
	instance  string
}

func (r Record) evidence() evidence {
	return evidence{r.TerminalPid, r.TerminalStart, r.TerminalCreatedMs, r.CoreInstance}
}

func (e evidence) empty() bool { return e == evidence{} }

// complete reports whether every piece is present and well formed: a terminal
// pid above 1, a positive created_ms, a start identity this package writes and
// an instance `<ppid>:<start>` with a parent pid above 1. A partly filled
// record is corrupt, never half evidence.
func (e evidence) complete() bool {
	ppid, start, ok := strings.Cut(e.instance, ":")
	parent, err := strconv.Atoi(ppid)
	return e.pid > 1 && e.createdMs > 0 && wellFormedStart(e.start) &&
		ok && err == nil && parent > 1 && wellFormedStart(start)
}

// Result is a classification. Reason is a fixed, path-free explanation for
// anything other than Fresh; Record is the record read (or written), when any,
// with its Generation zeroed unless State is Fresh from Reserve. Verdict is
// derived from State and Record alone, by verdictOf.
type Result struct {
	State   State
	Verdict Verdict
	Reason  string
	Record  Record
}

// result is the one constructor of a Result, so no result is built without its
// verdict.
func result(state State, reason string, rec Record) Result {
	return Result{State: state, Verdict: verdictOf(state, rec), Reason: reason, Record: rec}
}

// Options configures a Store. A nil seam uses the real probe.
type Options struct {
	Seams Seams
}

// Store is the refine-run directory. It holds no open resources.
type Store struct {
	dir   string
	store *capacity.Store
	seams Seams
	fleet bool
	// uid is the caller's uid a record must be owned by; tests replace it to make
	// a record foreign-owned without a chown.
	uid func() int
}

// Dir returns <S>/cenci/refine-runs beside capacity.Dir(), or "" when the
// state directory does not resolve.
func Dir() string {
	c := capacity.Dir()
	if c == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(c), "refine-runs")
}

// New returns a Store over dir. An empty dir makes every operation fail with
// ErrUnresolved.
func New(dir string, opts Options) *Store {
	return &Store{dir: dir, store: capacity.NewStore(dir), seams: opts.Seams.withDefaults(), uid: os.Getuid}
}

// reasonNoGeneration is Reserve's Unknown reason when it cannot mint a
// generation. It names no value.
const reasonNoGeneration = "a private launch generation could not be created"

// Reserve mints a generation, then classifies the key's record. When there is
// none, or it proves exited (the exited record is deleted first), it writes a
// new schema 3 reserved record carrying the generation and returns Fresh, whose
// Record holds that generation. Any other classification is returned as is
// with nothing written; only Fresh lets the caller launch.
//
// The generation is minted before anything is read, deleted or written, so a
// mint that fails (or yields a value that is not a valid generation distinct
// from the launch ID) is Unknown and leaves the store as it was.
func (s *Store) Reserve(ctx context.Context, k Key, l Launch) (Result, error) {
	k, name, err := s.prepare(k)
	if err != nil {
		return unknown(err)
	}
	requestedBy := l.RequestedBy
	if requestedBy == "" {
		requestedBy = RequestedByNone
	}
	// A Core socket that is not clean could never be read or killed through
	// (herdr.InspectAt and herdr.Kill refuse it), so such a run could never be
	// verified. Existing records keep validLaunch's rule.
	if !validLaunch(l) || !validRequester(requestedBy) ||
		(l.Backend == BackendHerdr && l.Socket != "" && herdr.TerminalScope(l.Socket) == "") {
		return unknown(ErrInvalid)
	}
	runName := l.Name
	if runName == "" {
		runName = k.defaultName(l.Backend)
	} else if !k.validName(l.Backend, runName) {
		return unknown(ErrInvalid)
	}
	gen, err := s.seams.NewGeneration()
	if err != nil || !sandbox.ValidLaunchID(gen) || gen == l.LaunchID {
		return result(Unknown, reasonNoGeneration, Record{}), nil
	}
	fresh := Record{
		Schema: schemaVersion, Repo: k.Repo, Issue: k.Issue, Workflow: k.Workflow, Subject: k.Subject(),
		LauncherPID: l.LauncherPID, LauncherStart: l.LauncherStart, Backend: l.Backend,
		Socket: l.Socket, Session: l.Session, LaunchID: l.LaunchID, Name: runName,
		Status: StatusReserved, ReservedAt: s.seams.Now().UTC(), Generation: gen, RequestedBy: requestedBy,
	}
	// With no record there is nothing to probe: the reservation is written under
	// the snapshot's own lock, so exactly one of concurrent reservers wins.
	rec, ok, err := s.snapshot(name, k, func() error { return s.write(name, fresh) })
	if err != nil {
		return unknown(err)
	}
	if !ok {
		return result(Fresh, "", fresh), nil
	}
	state, reason := s.classify(ctx, rec)
	return s.apply(name, k, rec, state, reason, &fresh)
}

// Lookup classifies the key's record. No record is Fresh; an exited record is
// deleted and returned as Exited.
func (s *Store) Lookup(ctx context.Context, k Key) (Result, error) {
	k, name, err := s.prepare(k)
	if err != nil {
		return unknown(err)
	}
	rec, ok, err := s.snapshot(name, k, nil)
	if err != nil {
		return unknown(err)
	}
	if !ok {
		return result(Fresh, "", Record{}), nil
	}
	state, reason := s.classify(ctx, rec)
	return s.apply(name, k, rec, state, reason, nil)
}

// Confirm records where a reservation's launch now lives. Only a schema 3
// reserved record carrying both launchID and generation is confirmed; anything
// else is ErrNotOwned and the record is left as it was.
//
// For a Herdr run Confirm also binds the evidence a later check verifies. It
// checks ownership under the lock, then, with the lock released, makes one Core
// get of the address, on the reservation's stored endpoint, and reads the terminal process's start identity and Core
// instance through the HostProcess seam, then takes the lock again, re-checks the
// reservation and writes the placement. A reservation replaced meanwhile is
// ErrNotOwned and is not touched. If any read fails, or does not match the
// reservation's own name, or the Core instance has no evidence (the terminal has
// no usable parent), the placement is still confirmed with every evidence field
// empty: that run is never verified. A caller cannot supply evidence.
func (s *Store) Confirm(k Key, launchID, generation string, p Placement) error {
	var snap Record
	err := s.owned(k, launchID, generation, func(_ string, rec Record) error {
		if !validPlacement(rec.Schema, rec.Backend, p) {
			return ErrInvalid
		}
		snap = rec
		return nil
	})
	if err != nil {
		return err
	}
	var ev evidence
	if snap.Backend == BackendHerdr {
		ev = s.attest(snap, p.Address)
	}
	return s.owned(k, launchID, generation, func(name string, rec Record) error {
		if !validPlacement(rec.Schema, rec.Backend, p) {
			return ErrInvalid
		}
		rec.WindowID, rec.PaneID, rec.Address = p.WindowID, p.PaneID, p.Address
		rec.Container, rec.Runtime = p.Container, p.Runtime
		rec.TerminalPid, rec.TerminalStart, rec.TerminalCreatedMs, rec.CoreInstance = ev.pid, ev.start, ev.createdMs, ev.instance
		rec.Status, rec.ConfirmedAt = StatusConfirmed, s.seams.Now().UTC()
		return s.write(name, rec)
	})
}

// attest reads the evidence of the Herdr terminal at address, outside the store
// lock: one Core get on the reservation's Core (terminal), then one read of the
// terminal process (the HostProcess seam). It returns the empty evidence whenever any piece is
// missing or malformed, or the reading would not verify against the reservation
// itself (another name, a state other than live). herdr.Match decides that last
// part, so Confirm and the later check use the same comparison.
func (s *Store) attest(rec Record, address string) evidence {
	term, res := s.terminal(context.Background(), rec.Socket, address)
	if res != herdr.Present || term.Address != address || term.Pid <= 1 {
		return evidence{}
	}
	host := s.seams.HostProcess(term.Pid)
	ev := evidence{pid: term.Pid, start: host.Start, createdMs: term.CreatedMs, instance: host.Instance}
	ident := herdr.Identity{Address: address, Name: rec.Name, CreatedMs: ev.createdMs, Pid: ev.pid, Instance: ev.instance}
	if host.Gone || !ev.complete() || herdr.Match(ident, term, host.Instance) != herdr.VerifyVerified {
		return evidence{}
	}
	return ev
}

// Release deletes a reservation whose launch failed before it spawned. Only a
// schema 3 reserved record carrying both launchID and generation is released;
// anything else is ErrNotOwned and the record is left as it was.
func (s *Store) Release(k Key, launchID, generation string) error {
	return s.owned(k, launchID, generation, func(name string, _ Record) error {
		return s.remove(name)
	})
}

// owned runs fn under the lock on the key's record when it is a schema 3
// reservation carrying launchID and generation. A schema 1 record has no
// generation and a schema 2 record is read-only, so neither is ever owned.
func (s *Store) owned(k Key, launchID, generation string, fn func(name string, rec Record) error) error {
	k, name, err := s.prepare(k)
	if err != nil {
		return err
	}
	return mapErr(s.store.WithLock(func() error {
		rec, ok, err := s.read(name, k)
		if err != nil {
			return err
		}
		if !ok || rec.Schema != schemaVersion || rec.Status != StatusReserved || rec.LaunchID != launchID || rec.Generation != generation {
			return ErrNotOwned
		}
		return fn(name, rec)
	}))
}

func (s *Store) prepare(k Key) (Key, string, error) {
	if s.dir == "" {
		return Key{}, "", ErrUnresolved
	}
	k, err := k.normalize()
	if err != nil {
		return Key{}, "", err
	}
	name, err := k.fileName()
	return k, name, err
}

// read returns the key's record: (zero, false, nil) when there is none. The
// file must be a regular file owned by the caller's uid with no group or other
// write bit before it is opened.
func (s *Store) read(name string, k Key) (Record, bool, error) {
	info, err := os.Lstat(filepath.Join(s.dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return Record{}, false, nil
	}
	if err != nil {
		return Record{}, false, ErrUntrustedRecord
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || !ok || int(st.Uid) != s.uid() || info.Mode().Perm()&0o022 != 0 {
		return Record{}, false, ErrUntrustedRecord
	}
	data, exists, err := s.store.ReadFile(name)
	if err != nil {
		return Record{}, false, err
	}
	if !exists {
		return Record{}, false, nil
	}
	rec, err := decodeRecord(data)
	if err != nil {
		return Record{}, false, err
	}
	if rec.Repo != k.Repo || rec.Issue != k.Issue || rec.Workflow != k.Workflow {
		return Record{}, false, ErrKeyMismatch
	}
	return rec, true, nil
}

// decodeRecord reads schema first (1, 2 or 3; any other is ErrUnknownSchema),
// then requires that schema's recordKeys key set with no null, a
// DisallowUnknownFields decode and valid fields (see recordKeys on duplicated
// keys). The one key allowed beside that set is requestedBy, on schema 3 only
// and only when it is neither null nor the empty string.
func decodeRecord(data []byte) (Record, error) {
	var probe struct {
		Schema *int `json:"schema"`
	}
	if json.Unmarshal(data, &probe) != nil || probe.Schema == nil {
		return Record{}, ErrCorrupt
	}
	keys, known := recordKeys[*probe.Schema]
	if !known {
		return Record{}, ErrUnknownSchema
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(data, &raw) != nil {
		return Record{}, ErrCorrupt
	}
	want := len(keys)
	if v, ok := raw["requestedBy"]; ok && *probe.Schema == schemaVersion && string(v) != "null" && string(v) != `""` {
		want++
	}
	if len(raw) != want {
		return Record{}, ErrCorrupt
	}
	for _, key := range keys {
		if v, ok := raw[key]; !ok || string(v) == "null" {
			return Record{}, ErrCorrupt
		}
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var rec Record
	if dec.Decode(&rec) != nil || dec.Decode(&struct{}{}) != io.EOF || !validRecord(rec) {
		return Record{}, ErrCorrupt
	}
	return rec, nil
}

func validLaunch(l Launch) bool {
	return l.LauncherPID > 0 && startPattern.MatchString(l.LauncherStart) &&
		(l.Backend == BackendTmux || l.Backend == BackendHerdr) &&
		(l.Socket == "" || sandbox.ValidSocketPath(l.Socket)) &&
		(l.Session == "" || sessionPattern.MatchString(l.Session)) &&
		sandbox.ValidLaunchID(l.LaunchID)
}

// validRequester reports whether v is one of the closed requester set.
func validRequester(v string) bool {
	return v == RequestedByFlag || v == RequestedByConfig || v == RequestedByNone
}

// validPlacement checks a placement against the schema and backend of the record
// it goes into. The container and runtime are both required, except in schema 3
// for a Herdr host launch, which has neither.
func validPlacement(schema int, backend string, p Placement) bool {
	hostLaunch := schema == schemaVersion && backend == BackendHerdr && p.Container == "" && p.Runtime == ""
	if !hostLaunch && (!sandbox.ValidSandboxContainerName(p.Container) || !sandbox.ValidLaunchRuntime(p.Runtime)) {
		return false
	}
	if backend == BackendHerdr {
		return p.WindowID == "" && p.PaneID == "" && herdr.ValidAddress(p.Address)
	}
	return tmux.ValidWindowID(p.WindowID) && sandbox.ValidPaneID(p.PaneID) && p.Address == ""
}

// validRecord applies the rules of the record's own schema. Schemas 1 and 2 keep
// the old rules (refine or implement, the bare name, no subject, no evidence, no
// requester); schema 3 requires the derived subject, a valid name, a requester of
// the closed set when it has one and, for a confirmed Herdr run, evidence that is
// all or nothing.
func validRecord(r Record) bool {
	k, err := Key{Repo: r.Repo, Issue: r.Issue, Workflow: r.Workflow}.normalize()
	if err != nil || k.Repo != r.Repo || r.ReservedAt.IsZero() {
		return false
	}
	switch r.Schema {
	case legacySchema:
		// A schema 1 record has no generation.
		if r.Generation != "" {
			return false
		}
	case schema2, schemaVersion:
		// A schema 2 or 3 record has a well-formed generation that is not its
		// exported launch ID.
		if !sandbox.ValidLaunchID(r.Generation) || r.Generation == r.LaunchID {
			return false
		}
	default:
		return false
	}
	ev := r.evidence()
	if r.Schema == schemaVersion {
		if r.Subject != k.Subject() || !k.validName(r.Backend, r.Name) || (r.RequestedBy != "" && !validRequester(r.RequestedBy)) {
			return false
		}
	} else if !legacyWorkflow(r.Workflow) || r.Name != k.runName() || r.Subject != "" || !ev.empty() || r.RequestedBy != "" {
		return false
	}
	launch := Launch{LauncherPID: r.LauncherPID, LauncherStart: r.LauncherStart, Backend: r.Backend, Socket: r.Socket, Session: r.Session, LaunchID: r.LaunchID}
	if !validLaunch(launch) {
		return false
	}
	switch r.Status {
	case StatusReserved:
		return r.ConfirmedAt.IsZero() && r.WindowID == "" && r.PaneID == "" && r.Address == "" && r.Container == "" && r.Runtime == "" && ev.empty()
	case StatusConfirmed:
		if r.ConfirmedAt.IsZero() || !validPlacement(r.Schema, r.Backend, Placement{r.WindowID, r.PaneID, r.Address, r.Container, r.Runtime}) {
			return false
		}
		return ev.empty() || (r.Backend == BackendHerdr && ev.complete())
	}
	return false
}

// write stores rec. Only schema 3 is ever written: a schema 1 or 2 record is
// never re-encoded. A record this package would refuse to read back is refused.
func (s *Store) write(name string, rec Record) error {
	if rec.Schema != schemaVersion || !validRecord(rec) {
		return ErrInvalid
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return ErrIO
	}
	if len(data) > maxRecordBytes {
		return ErrInvalid
	}
	return s.store.WriteFile(name, data)
}

// remove deletes the record after a trusted read under the same lock. Remove
// never follows a symlink.
func (s *Store) remove(name string) error {
	if err := os.Remove(filepath.Join(s.dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return ErrIO
	}
	return nil
}

// mapErr turns a capacity store error into this package's path-free error;
// this package's own errors pass through.
func mapErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, capacity.ErrUnresolved):
		return ErrUnresolved
	case errors.Is(err, capacity.ErrUntrusted):
		return ErrUntrustedStore
	case errors.Is(err, capacity.ErrNotRegular):
		return ErrNotRegular
	case errors.Is(err, capacity.ErrLockUnavailable):
		return ErrLockUnavailable
	}
	for _, own := range []error{ErrInvalid, ErrUnresolved, ErrUntrustedStore, ErrUntrustedRecord, ErrNotRegular, ErrCorrupt, ErrUnknownSchema, ErrKeyMismatch, ErrLockUnavailable, ErrNotOwned} {
		if errors.Is(err, own) {
			return err
		}
	}
	return ErrIO
}

func unknown(err error) (Result, error) {
	err = mapErr(err)
	return result(Unknown, err.Error(), Record{}), err
}
