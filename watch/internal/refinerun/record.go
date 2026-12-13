// Package refinerun is the per-user store of refine-run records under
// $XDG_STATE_HOME/cenci/refine-runs/ (#1658): one record per (repository,
// issue, workflow) key, reserved before a launch, confirmed once the launch has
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
// Every record written is schema 2. It carries a generation: a random 32-hex
// token Reserve mints, distinct from the launch ID (which is exported into the
// agent's environment), that only this host store and the reserving caller
// know. Confirm and Release need it as well as the launch ID. A schema 1 record
// from an older release has none: it is classified by the same rule, deleted
// only on a proven exit, and never confirmed, released or rewritten. An older
// release reads a schema 2 record as unknown.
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
	// schema 2 reservation, or another launch or generation holds it.
	ErrNotOwned = errors.New("the refine-run record is not a reservation held by this launch")
)

const (
	// schemaVersion is the only schema written. legacySchema records are read
	// and classified, never written.
	schemaVersion = 2
	legacySchema  = 1
	// WorkflowRefine and WorkflowImplement are the two workflows in the closed
	// set; every other workflow name is refused.
	WorkflowRefine    = "refine"
	WorkflowImplement = "implement"
	BackendTmux       = "tmux"
	BackendHerdr      = "herdr"
	StatusReserved    = "reserved"
	// StatusConfirmed: the launch has a window and pane, or a Herdr address.
	StatusConfirmed = "confirmed"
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
	// same ID (or Herdr resolves the recorded address).
	Active
	// Exited: the launch is proven gone; the record was deleted.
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

// Key identifies one refine run. Repo is `owner/name` (case-insensitive).
type Key struct {
	Repo     string
	Issue    int
	Workflow string
}

// normalize lowercases the repository and validates the key: a workflow outside
// the closed set (refine, implement) is refused.
func (k Key) normalize() (Key, error) {
	k.Repo = strings.ToLower(k.Repo)
	if !repoPattern.MatchString(k.Repo) || k.Issue <= 0 || (k.Workflow != WorkflowRefine && k.Workflow != WorkflowImplement) {
		return Key{}, ErrInvalid
	}
	return k, nil
}

// fileName is <sha256-hex of "owner/name\x00issue\x00workflow">.json.
func (k Key) fileName() (string, error) {
	k, err := k.normalize()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(k.Repo + "\x00" + strconv.Itoa(k.Issue) + "\x00" + k.Workflow))
	return hex.EncodeToString(sum[:]) + ".json", nil
}

// runName is the window or terminal name of the run: <issue>-<workflow>
// (<issue>-refine or <issue>-implement).
func (k Key) runName() string { return strconv.Itoa(k.Issue) + "-" + k.Workflow }

// Launch is what Reserve records before anything spawns: the reserving
// process (pid and /proc start time), the backend, the tmux socket and session
// the window will be created in (tmux only) and the launch ID the run will
// carry.
//
// Session is the BARE tmux session name, as list-panes reports it, never the
// exact target "=<name>": the classifier compares it with the listed session
// names, and a caller adds the '=' only when it builds a tmux target (a leading
// '=' is refused).
type Launch struct {
	LauncherPID   int
	LauncherStart string
	Backend       string
	Socket        string
	Session       string
	LaunchID      string
}

// Placement is what Confirm records once the launch exists: the window and
// pane ids (tmux) or the Herdr address, and the container and runtime the
// agent runs in.
type Placement struct {
	WindowID, PaneID, Address, Container, Runtime string
}

// Record is a record file: schema 2, or a read-only schema 1 record, whose
// Generation is empty.
//
// Generation is the host-private token that authorizes Confirm and Release.
// Only the Fresh result of the Reserve that minted it carries it; every other
// Result has it zeroed, and it must never be printed, logged or exported.
type Record struct {
	Schema        int       `json:"schema"`
	Repo          string    `json:"repo"`
	Issue         int       `json:"issue"`
	Workflow      string    `json:"workflow"`
	LauncherPID   int       `json:"launcherPid"`
	LauncherStart string    `json:"launcherStart"`
	Backend       string    `json:"backend"`
	Socket        string    `json:"socket"`
	Session       string    `json:"session"`
	WindowID      string    `json:"windowId"`
	PaneID        string    `json:"paneId"`
	Address       string    `json:"address"`
	LaunchID      string    `json:"launchId"`
	Container     string    `json:"container"`
	Runtime       string    `json:"runtime"`
	Name          string    `json:"name"`
	Status        string    `json:"status"`
	ReservedAt    time.Time `json:"reservedAt"`
	ConfirmedAt   time.Time `json:"confirmedAt"`
	Generation    string    `json:"generation"`
}

// legacyKeys is the schema 1 key set.
var legacyKeys = []string{
	"schema", "repo", "issue", "workflow", "launcherPid", "launcherStart", "backend",
	"socket", "session", "windowId", "paneId", "address", "launchId", "container",
	"runtime", "name", "status", "reservedAt", "confirmedAt",
}

// recordKeys is, per schema, every key a record must carry, in this case, with
// no other key and no null: schema 2 is schema 1 plus generation. It is checked
// on the key set, not on occurrences: a key repeated in the file collapses in
// that set and encoding/json keeps the last value, so the full struct is
// validated afterwards as well.
var recordKeys = map[int][]string{
	legacySchema:  legacyKeys,
	schemaVersion: append(slices.Clone(legacyKeys), "generation"),
}

// Result is a classification. Reason is a fixed, path-free explanation for
// anything other than Fresh; Record is the record read (or written), when any,
// with its Generation zeroed unless State is Fresh from Reserve.
type Result struct {
	State  State
	Reason string
	Record Record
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
// new schema 2 reserved record carrying the generation and returns Fresh, whose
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
	if !validLaunch(l) {
		return unknown(ErrInvalid)
	}
	gen, err := s.seams.NewGeneration()
	if err != nil || !sandbox.ValidLaunchID(gen) || gen == l.LaunchID {
		return Result{State: Unknown, Reason: reasonNoGeneration}, nil
	}
	fresh := Record{
		Schema: schemaVersion, Repo: k.Repo, Issue: k.Issue, Workflow: k.Workflow,
		LauncherPID: l.LauncherPID, LauncherStart: l.LauncherStart, Backend: l.Backend,
		Socket: l.Socket, Session: l.Session, LaunchID: l.LaunchID, Name: k.runName(),
		Status: StatusReserved, ReservedAt: s.seams.Now().UTC(), Generation: gen,
	}
	// With no record there is nothing to probe: the reservation is written under
	// the snapshot's own lock, so exactly one of concurrent reservers wins.
	rec, ok, err := s.snapshot(name, k, func() error { return s.write(name, fresh) })
	if err != nil {
		return unknown(err)
	}
	if !ok {
		return Result{State: Fresh, Record: fresh}, nil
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
		return Result{State: Fresh}, nil
	}
	state, reason := s.classify(ctx, rec)
	return s.apply(name, k, rec, state, reason, nil)
}

// Confirm records where a reservation's launch now lives. Only a schema 2
// reserved record carrying both launchID and generation is confirmed; anything
// else is ErrNotOwned and the record is left as it was.
func (s *Store) Confirm(k Key, launchID, generation string, p Placement) error {
	return s.owned(k, launchID, generation, func(name string, rec Record) error {
		if !validPlacement(rec.Backend, p) {
			return ErrInvalid
		}
		rec.WindowID, rec.PaneID, rec.Address = p.WindowID, p.PaneID, p.Address
		rec.Container, rec.Runtime = p.Container, p.Runtime
		rec.Status, rec.ConfirmedAt = StatusConfirmed, s.seams.Now().UTC()
		return s.write(name, rec)
	})
}

// Release deletes a reservation whose launch failed before it spawned. Only a
// schema 2 reserved record carrying both launchID and generation is released;
// anything else is ErrNotOwned and the record is left as it was.
func (s *Store) Release(k Key, launchID, generation string) error {
	return s.owned(k, launchID, generation, func(name string, _ Record) error {
		return s.remove(name)
	})
}

// owned runs fn under the lock on the key's record when it is a schema 2
// reservation carrying launchID and generation. A schema 1 record has no
// generation, so it is never owned.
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

// decodeRecord reads schema first (1 or 2; any other is ErrUnknownSchema), then
// requires that schema's recordKeys key set with no null, a
// DisallowUnknownFields decode and valid fields (see recordKeys on duplicated
// keys).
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
	if json.Unmarshal(data, &raw) != nil || len(raw) != len(keys) {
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

func validPlacement(backend string, p Placement) bool {
	if !sandbox.ValidSandboxContainerName(p.Container) || !sandbox.ValidLaunchRuntime(p.Runtime) {
		return false
	}
	if backend == BackendHerdr {
		return p.WindowID == "" && p.PaneID == "" && herdr.ValidAddress(p.Address)
	}
	return tmux.ValidWindowID(p.WindowID) && sandbox.ValidPaneID(p.PaneID) && p.Address == ""
}

func validRecord(r Record) bool {
	k, err := Key{Repo: r.Repo, Issue: r.Issue, Workflow: r.Workflow}.normalize()
	if err != nil || k.Repo != r.Repo || r.Name != k.runName() || r.ReservedAt.IsZero() {
		return false
	}
	// A schema 1 record has no generation; a schema 2 one has a well-formed
	// generation that is not its exported launch ID.
	if r.Schema == legacySchema && r.Generation != "" {
		return false
	}
	if r.Schema == schemaVersion && (!sandbox.ValidLaunchID(r.Generation) || r.Generation == r.LaunchID) {
		return false
	}
	launch := Launch{r.LauncherPID, r.LauncherStart, r.Backend, r.Socket, r.Session, r.LaunchID}
	if !validLaunch(launch) {
		return false
	}
	switch r.Status {
	case StatusReserved:
		return r.ConfirmedAt.IsZero() && r.WindowID == "" && r.PaneID == "" && r.Address == "" && r.Container == "" && r.Runtime == ""
	case StatusConfirmed:
		return !r.ConfirmedAt.IsZero() && validPlacement(r.Backend, Placement{r.WindowID, r.PaneID, r.Address, r.Container, r.Runtime})
	}
	return false
}

// write stores rec. Only schema 2 is ever written: a schema 1 record is never
// re-encoded.
func (s *Store) write(name string, rec Record) error {
	if rec.Schema != schemaVersion {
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
	return Result{State: Unknown, Reason: err.Error()}, err
}
