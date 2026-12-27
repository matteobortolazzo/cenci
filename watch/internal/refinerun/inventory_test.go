package refinerun

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
)

// ---- the read-only inventory (#1801): List, Inspect and Probe ----

// Two fixed generations, so a handle and the generation it hides are known
// values. A real mint is random.
const (
	genA = "9f3b7c1d5e2a48608b9d7c6e5f4a3b21"
	genB = "1a2b3c4d5e6f70819a0b1c2d3e4f5061"
)

var verbs = []string{"List", "Inspect", "Probe"}

// wantHandle is the handle of a generation computed from the documented rule
// (the first 16 hex of the SHA-256 of a fixed domain, a NUL and the generation),
// not by the code under test.
func wantHandle(gen string) string {
	sum := sha256.Sum256([]byte("cenci refine-run handle v1\x00" + gen))
	return hex.EncodeToString(sum[:])[:16]
}

// sequence is a NewGeneration seam that mints gens in order, then the last one
// again.
func sequence(gens ...string) func() (string, error) {
	return func() (string, error) {
		gen := gens[0]
		if len(gens) > 1 {
			gens = gens[1:]
		}
		return gen, nil
	}
}

// runVerb runs one verb; List returns its entries, the others the one entry.
func runVerb(s *Store, verb, handle string) ([]Entry, error) {
	ctx := context.Background()
	switch verb {
	case "List":
		return s.List(ctx)
	case "Inspect":
		e, err := s.Inspect(ctx, handle)
		return []Entry{e}, err
	}
	e, err := s.Probe(ctx, handle)
	return []Entry{e}, err
}

func only(t *testing.T, entries []Entry) Entry {
	t.Helper()
	if len(entries) != 1 {
		t.Fatalf("got %d entries; want 1", len(entries))
	}
	return entries[0]
}

// generationOf reads the generation a record file holds ("" when it holds none
// or is not JSON), independently of the code under test.
func generationOf(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Generation string `json:"generation"`
	}
	_ = json.Unmarshal(data, &f)
	return f.Generation
}

// ageAll sets every record file's mtime into the past, so a rewrite is detectable.
func ageAll(t *testing.T, dir string) {
	t.Helper()
	for _, name := range dirEntryNames(t, dir) {
		if strings.HasSuffix(name, ".json") {
			agePath(t, filepath.Join(dir, name))
		}
	}
}

// rawStore is a store holding data as k's record file, created through the
// store's own lock so the directory and its `.lock` exist as after any Reserve.
func rawStore(t *testing.T, seams Seams, k Key, data []byte) (*Store, string) {
	t.Helper()
	s, dir := newTestStore(t, seams)
	if err := s.store.WithLock(func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	writeRecordFile(t, dir, k, data)
	return s, dir
}

// chmodUntilCleanup sets path's mode now and restores 0700 when the test ends.
func chmodUntilCleanup(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o700) })
}

// assertNoLeak fails when any text a caller can render (handle, display state and
// reason, result reason, error) contains a secret.
func assertNoLeak(t *testing.T, entries []Entry, err error, secrets ...string) {
	t.Helper()
	var texts []string
	for _, e := range entries {
		state, reason := e.Display()
		texts = append(texts, e.Handle, state, reason, e.Result.Reason)
	}
	if err != nil {
		texts = append(texts, err.Error())
	}
	for _, text := range texts {
		for _, secret := range secrets {
			if secret != "" && strings.Contains(text, secret) {
				t.Errorf("%q names %q", text, secret)
			}
		}
	}
}

// secretsOf are the values a seeded record must never reach any rendered text
// through: its launch IDs, generation, container and the store path.
func secretsOf(dir, gen string) []string {
	return []string{dir, gen, testLaunchID, otherLaunchID, testContainer}
}

// kind is one sort of record file and what every verb must say about it.
type kind struct {
	name            string
	build           func(t *testing.T) (*Store, string) // a store holding testKey()'s record
	state, reason   string                              // the Display of its entry; "" reason = any fixed one
	listErr, runErr error                               // what List and Inspect/Probe return
	noHandle        bool                                // the entry carries no handle
	probes          bool                                // classifying it runs probes
}

func kinds() []kind {
	k := testKey()
	exitedWorld := modified(healthyWorld(), func(w *world) { w.core = herdr.Absent; w.procs = 0 })
	return []kind{
		{name: "active, verified", state: "active", probes: true, build: func(t *testing.T) (*Store, string) {
			return herdrRun(t, healthyWorld(), healthyWorld(), containerPlacement)
		}},
		{name: "starting, reserved", state: "starting", probes: true, build: func(t *testing.T) (*Store, string) {
			s, dir := newTestStore(t, world{reserverStart: testStart}.seams())
			setupRecord(t, s, k, BackendTmux, false)
			return s, dir
		}},
		{name: "exited, record kept", state: "exited", probes: true, build: func(t *testing.T) (*Store, string) {
			return herdrRun(t, healthyWorld(), exitedWorld, containerPlacement)
		}},
		{name: "tmux run that classifies active is not verified", state: "unknown", reason: reasonUnverifiedActive, probes: true,
			build: func(t *testing.T) (*Store, string) {
				s, dir := newTestStore(t, activeWorld().seams())
				setupRecord(t, s, k, BackendTmux, true)
				return s, dir
			}},
		// A Herdr Core that cannot be read proves nothing: Unknown, never Active.
		{name: "Core unreachable, confirmed run", state: "unknown", reason: reasonTerminalUnreadable, probes: true,
			build: func(t *testing.T) (*Store, string) {
				return herdrRun(t, healthyWorld(), world{procs: 1}, containerPlacement)
			}},
		{name: "Core unreachable, dead reserver", state: "unknown", reason: "the reserving launcher died and a Herdr terminal of this run may exist", probes: true,
			build: func(t *testing.T) (*Store, string) {
				s, dir := newTestStore(t, world{}.seams())
				setupRecord(t, s, k, BackendHerdr, false)
				return s, dir
			}},
		{name: "schema 2", state: "unknown", reason: reasonLegacyReadOnly, build: func(t *testing.T) (*Store, string) {
			return rawStore(t, world{}.seams(), k, legacyRecordJSONSchema(t, 2, k, BackendHerdr, true))
		}},
		{name: "schema 1 has no handle", state: "unknown", reason: reasonLegacyReadOnly, noHandle: true, runErr: ErrNoRun,
			build: func(t *testing.T) (*Store, string) {
				return rawStore(t, world{}.seams(), k, legacyRecordJSONSchema(t, 1, k, BackendTmux, true))
			}},
		{name: "corrupt", state: "unknown", noHandle: true, listErr: ErrCorrupt, runErr: ErrCorrupt,
			build: func(t *testing.T) (*Store, string) {
				return rawStore(t, world{}.seams(), k, []byte(`{"schema":3,`))
			}},
	}
}

// Every verb, for every kind of record file, classifies it read-only: the
// directory listing and every record's bytes, mode and mtime are identical
// afterwards (an Exited record is kept, never deleted), a legacy or unreadable
// record is never probed, no Generation is returned and no rendered text names
// the launch ID, generation, container or store path.
func TestInventory_ClassifiesEveryKindOfRecordAndLeavesTheStoreByteIdentical(t *testing.T) {
	for _, verb := range verbs {
		for _, tc := range kinds() {
			t.Run(verb+", "+tc.name, func(t *testing.T) {
				s, dir := tc.build(t)
				gen := generationOf(t, recordPath(t, dir, testKey()))
				// A handle no record can hold when the record has no generation.
				handle := wantHandle(gen)
				log := &probeLog{}
				s.seams = log.wrap(s.seams)
				ageAll(t, dir)
				img := imageOf(t, dir)

				entries, err := runVerb(s, verb, handle)

				img.assertSame(t, dir)
				wantErr := tc.runErr
				if verb == "List" {
					wantErr = tc.listErr
				}
				if wantErr == nil && err != nil || !errors.Is(err, wantErr) {
					t.Fatalf("%s error = %v; want %v", verb, err, wantErr)
				}
				e := only(t, entries)
				state, reason := e.Display()
				if state != tc.state {
					t.Errorf("state = %q (%q); want %q", state, reason, tc.state)
				}
				if e.Result.Record.Generation != "" {
					t.Errorf("the entry carries the generation")
				}
				switch {
				case err != nil:
					if reason != err.Error() || e.Handle != "" || e.Result.Record != (Record{}) {
						t.Errorf("an error entry = %+v (%q); want the error's text and no other field", e, reason)
					}
				case tc.noHandle:
					if e.Handle != "" || e.Result.Record.Issue != testKey().Issue {
						t.Errorf("entry = %+v; want no handle and the record's fields", e)
					}
				default:
					if e.Handle != handle || e.Result.Record.Repo != "owner/repo" || e.Result.Record.Workflow != WorkflowRefine {
						t.Errorf("entry handle %q, record %+v; want handle %q and the record's fields", e.Handle, e.Result.Record, handle)
					}
					assertFixedReason(t, reason)
					if tc.reason != "" && reason != tc.reason {
						t.Errorf("reason = %q; want %q", reason, tc.reason)
					}
				}
				if tc.probes != (len(log.calls) > 0) {
					t.Errorf("probes run = %v; want probes %v", log.calls, tc.probes)
				}
				assertNoLeak(t, entries, err, secretsOf(dir, gen)...)
			})
		}
	}
}

// A store lists every record file it holds, each judged on its own: the healthy
// run is probed (once), a legacy record is listed unknown and never probed, and a
// corrupt file is one unknown entry with empty fields and a non-nil error, never
// skipped.
func TestList_ShowsEveryRecordFileAndProbesOnlyTheCurrentSchemaRun(t *testing.T) {
	s, dir := herdrRun(t, healthyWorld(), healthyWorld(), containerPlacement)
	gen := generationOf(t, recordPath(t, dir, testKey()))
	at := func(n int) Key { return Key{Repo: "Owner/Repo", Issue: n, Workflow: WorkflowRefine} }
	writeRecordFile(t, dir, at(43), legacyRecordJSONSchema(t, 2, at(43), BackendHerdr, true))
	writeRecordFile(t, dir, at(44), legacyRecordJSONSchema(t, 1, at(44), BackendTmux, true))
	writeRecordFile(t, dir, at(45), []byte(`{"schema":3,`))
	log := &probeLog{}
	s.seams = log.wrap(s.seams)
	img := imageOf(t, dir)

	entries, err := s.List(context.Background())

	if !errors.Is(err, ErrCorrupt) {
		t.Errorf("List error = %v; want ErrCorrupt", err)
	}
	byIssue := map[int]Entry{}
	var unreadable []Entry
	for _, e := range entries {
		if e.Result.Record.Issue == 0 {
			unreadable = append(unreadable, e)
		} else {
			byIssue[e.Result.Record.Issue] = e
		}
	}
	if len(entries) != 4 || len(unreadable) != 1 || len(byIssue) != 3 {
		t.Fatalf("entries = %+v; want 3 records and 1 unreadable file", entries)
	}
	want := map[int]struct{ handle, state, reason string }{
		42: {wantHandle(gen), "active", ""},
		43: {wantHandle(testGeneration), "unknown", reasonLegacyReadOnly},
		44: {"", "unknown", reasonLegacyReadOnly},
	}
	for issue, w := range want {
		state, reason := byIssue[issue].Display()
		if byIssue[issue].Handle != w.handle || state != w.state || (w.reason != "" && reason != w.reason) {
			t.Errorf("#%d: handle %q state %q reason %q; want %+v", issue, byIssue[issue].Handle, state, reason, w)
		}
	}
	u := unreadable[0]
	if state, reason := u.Display(); u.Handle != "" || u.Result.Record != (Record{}) || state != "unknown" || reason != err.Error() {
		t.Errorf("unreadable entry = %+v (%q, %q); want unknown, empty fields and the error's text", u, state, reason)
	}
	log.assert(t, "Terminal "+testAddress, fmt.Sprintf("HostProcess %d", testTermPid), "LaunchProcesses "+testLaunchID)
	img.assertSame(t, dir)
}

// A Core terminal that claims to be a run (the repo-scoped name, live) but has no
// host record is not a run: the store is the only source of ownership, so it never
// appears and Core is never asked about it.
func TestList_ACoreTerminalWithoutARecordNeverAppearsAndIsNeverProbed(t *testing.T) {
	const strayAddress = "t9z9"
	stray := herdr.Terminal{Address: strayAddress, Name: testKey().TerminalName(), CreatedMs: testCreatedMs, Pid: testTermPid, State: "live"}
	for _, seeded := range []bool{false, true} {
		t.Run(fmt.Sprintf("the store holds a real run: %v", seeded), func(t *testing.T) {
			var (
				s   *Store
				dir string
			)
			if seeded {
				s, dir = herdrRun(t, healthyWorld(), healthyWorld(), containerPlacement)
			} else {
				s, dir = newTestStore(t, healthyWorld().seams())
				if err := s.store.WithLock(func() error { return nil }); err != nil {
					t.Fatal(err)
				}
			}
			core := s.seams.Terminal
			s.seams.Terminal = func(ctx context.Context, target string) (herdr.Terminal, herdr.Result) {
				if target == strayAddress {
					return stray, herdr.Present
				}
				return core(ctx, target)
			}
			log := &probeLog{}
			s.seams = log.wrap(s.seams)
			img := imageOf(t, dir)

			entries, err := s.List(context.Background())

			if err != nil || len(entries) != map[bool]int{false: 0, true: 1}[seeded] {
				t.Fatalf("List = %+v, %v; want only the store's own runs", entries, err)
			}
			for _, call := range log.calls {
				if strings.Contains(call, strayAddress) {
					t.Errorf("Core was asked about a terminal with no record: %q", call)
				}
			}
			if !seeded {
				log.assert(t)
			}
			img.assertSame(t, dir)
		})
	}
}

// The handle is the first 16 hex of SHA-256(domain, NUL, generation) and reveals
// nothing of the generation: no substring of 6 or more characters in common (both
// are lowercase hex, so shorter ones cannot be avoided) and no 16-character
// window of the generation equal to it.
func TestInventory_HandleIsDerivedFromTheGenerationAndRevealsNothingOfIt(t *testing.T) {
	seams := world{reserverStart: testStart}.seams()
	seams.NewGeneration = sequence(genA, genB)
	s, _ := newTestStore(t, seams)
	k2 := Key{Repo: "Owner/Repo", Issue: 43, Workflow: WorkflowRefine}
	setupRecord(t, s, testKey(), BackendTmux, false)
	setupRecord(t, s, k2, BackendTmux, false)

	entries, err := s.List(context.Background())

	if err != nil || len(entries) != 2 {
		t.Fatalf("List = %+v, %v; want 2 entries", entries, err)
	}
	handles := map[string]bool{}
	for _, e := range entries {
		gen := map[int]string{testKey().Issue: genA, k2.Issue: genB}[e.Result.Record.Issue]
		if e.Handle != wantHandle(gen) || !ValidHandle(e.Handle) {
			t.Errorf("#%d handle = %q; want the documented derivation %q", e.Result.Record.Issue, e.Handle, wantHandle(gen))
		}
		// Dispatch derives a run's handle itself, from Reserve's generation (#2140).
		if HandleOf(gen) != e.Handle || HandleOf("") != "" {
			t.Errorf("HandleOf = %q and %q for no generation; want the listed handle %q and none", HandleOf(gen), HandleOf(""), e.Handle)
		}
		handles[e.Handle] = true
		for i := 0; i+6 <= len(e.Handle); i++ {
			if strings.Contains(gen, e.Handle[i:i+6]) {
				t.Errorf("handle %q shares %q with generation %q", e.Handle, e.Handle[i:i+6], gen)
			}
		}
		for i := 0; i+len(e.Handle) <= len(gen); i++ {
			if gen[i:i+len(e.Handle)] == e.Handle {
				t.Errorf("handle %q is a window of generation %q", e.Handle, gen)
			}
		}
	}
	if len(handles) != 2 {
		t.Errorf("two generations gave handles %v; want two distinct ones", handles)
	}
}

// A new reservation of a key whose run proved exited rotates the generation, so
// the old handle stops resolving and the new one resolves.
func TestInventory_HandleStopsResolvingOnceTheKeyIsReservedAgain(t *testing.T) {
	reserverStart := "" // the reserver is gone, and no window is named 42-refine: Exited
	seams := world{named: named(testSession, "41-refine")}.seams()
	seams.Process = func(pid int) (string, bool) { return reserverStart, pid == testPID && reserverStart != "" }
	seams.NewGeneration = sequence(genA, genB)
	s, dir := newTestStore(t, seams)
	k := testKey()
	setupRecord(t, s, k, BackendTmux, false)
	oldHandle, newHandle := wantHandle(genA), wantHandle(genB)
	if e, err := s.Inspect(context.Background(), oldHandle); err != nil || e.Handle != oldHandle {
		t.Fatalf("control: Inspect(old handle) = %+v, %v; want it to resolve", e, err)
	}
	if res, err := s.Reserve(context.Background(), k, tmuxLaunch(otherLaunchID)); err != nil || res.State != Fresh || res.Record.Generation != genB {
		t.Fatalf("re-Reserve = %v (%q), %v; want fresh with the next generation", res.State, res.Reason, err)
	}
	reserverStart = testStart
	log := &probeLog{}
	s.seams = log.wrap(s.seams)
	img := imageOf(t, dir)

	for _, verb := range []string{"Inspect", "Probe"} {
		if _, err := runVerb(s, verb, oldHandle); !errors.Is(err, ErrNoRun) {
			t.Errorf("%s(old handle) error = %v; want ErrNoRun", verb, err)
		}
	}
	log.assert(t)
	for _, verb := range verbs {
		entries, err := runVerb(s, verb, newHandle)
		if e := only(t, entries); err != nil || e.Handle != newHandle || e.Result.Record.LaunchID != otherLaunchID {
			t.Errorf("%s(new handle) = %+v, %v; want the new reservation", verb, e, err)
		}
	}
	img.assertSame(t, dir)
}

// Two records that hash to one handle are ambiguous, not a first match: nothing is
// probed and neither is chosen. ls still shows both.
func TestInventory_TwoRunsWithOneHandleAreAmbiguousAndNothingIsProbed(t *testing.T) {
	seams := world{reserverStart: testStart}.seams()
	seams.NewGeneration = sequence(genA) // every reservation gets one generation
	s, dir, log := newCountingStore(t, seams)
	setupRecord(t, s, testKey(), BackendTmux, false)
	setupRecord(t, s, Key{Repo: "Owner/Repo", Issue: 43, Workflow: WorkflowRefine}, BackendTmux, false)
	handle := wantHandle(genA)
	img := imageOf(t, dir)
	log.reset()

	for _, verb := range []string{"Inspect", "Probe"} {
		entries, err := runVerb(s, verb, handle)
		if e := only(t, entries); !errors.Is(err, ErrAmbiguousHandle) || e.Handle != "" || e.Result.Record != (Record{}) {
			t.Errorf("%s = %+v, %v; want ErrAmbiguousHandle and no record", verb, e, err)
		}
		assertNoLeak(t, entries, err, secretsOf(dir, genA)...)
	}

	log.assert(t)
	img.assertSame(t, dir)
	entries, err := s.List(context.Background())
	if err != nil || len(entries) != 2 || entries[0].Handle != handle || entries[1].Handle != handle {
		t.Errorf("List = %+v, %v; want both runs under the one handle", entries, err)
	}
}

// A handle is exactly 16 lowercase hex characters. Anything else, a prefix of a
// real handle included, is ErrInvalid before the store is read, never echoed: a
// corrupt sibling file fails every scan, so an ErrInvalid beside it proves none ran.
func TestInventory_MalformedHandleIsInvalidAndNothingIsScannedOrProbed(t *testing.T) {
	seams := world{reserverStart: testStart}.seams()
	seams.NewGeneration = sequence(genA)
	s, dir, log := newCountingStore(t, seams)
	setupRecord(t, s, testKey(), BackendTmux, false)
	writeRecordFile(t, dir, Key{Repo: "Owner/Repo", Issue: 45, Workflow: WorkflowRefine}, []byte(`{"schema":3,`))
	real := wantHandle(genA)
	if strings.ToUpper(real) == real || !ValidHandle(real) {
		t.Fatalf("fixture handle %q cannot test uppercase", real)
	}
	if _, err := s.Inspect(context.Background(), real); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("control: Inspect(real handle) error = %v; want the corrupt sibling to fail the scan", err)
	}
	img := imageOf(t, dir)
	log.reset()

	for _, handle := range []string{"", real[:15], real[:8], real + "0", real + "\n", strings.ToUpper(real), strings.Repeat("z", 16), " " + real[1:]} {
		if ValidHandle(handle) {
			t.Errorf("ValidHandle(%q) = true", handle)
		}
		for _, verb := range []string{"Inspect", "Probe"} {
			entries, err := runVerb(s, verb, handle)
			if !errors.Is(err, ErrInvalid) {
				t.Errorf("%s(%q) error = %v; want ErrInvalid", verb, handle, err)
			}
			assertNoLeak(t, entries, err, handle)
		}
	}

	log.assert(t)
	img.assertSame(t, dir)
}

// Every store failure is one typed, path-free error and nothing is probed. An
// absent store is "no runs" (an empty list, never nil; ErrNoRun) and none of the
// verbs creates it; an empty store path is ErrUnresolved, as for LookupLaunch,
// never an empty list.
func TestInventory_StoreFailuresAreTypedAndPathFreeAndNothingIsProbedOrCreated(t *testing.T) {
	cases := []struct {
		name            string
		seed            bool // a record exists before prep
		skipAsRoot      bool
		absent          bool // the store directory must still not exist afterwards
		prep            func(t *testing.T, s *Store, dir string) *Store
		listErr, runErr error
	}{
		{name: "empty store directory", listErr: ErrUnresolved, runErr: ErrUnresolved,
			prep: func(_ *testing.T, s *Store, _ string) *Store { return New("", Options{Seams: s.seams}) }},
		{name: "absent store", absent: true, runErr: ErrNoRun},
		{name: "absent store under an existing parent", absent: true, runErr: ErrNoRun,
			prep: func(t *testing.T, s *Store, dir string) *Store {
				if err := os.Mkdir(filepath.Dir(dir), 0o700); err != nil {
					t.Fatal(err)
				}
				return s
			}},
		{name: "store without records", runErr: ErrNoRun,
			prep: func(t *testing.T, s *Store, _ string) *Store {
				if err := s.store.WithLock(func() error { return nil }); err != nil {
					t.Fatal(err)
				}
				return s
			}},
		{name: "parent that is not a directory", absent: true, listErr: ErrUntrustedStore, runErr: ErrUntrustedStore,
			prep: func(t *testing.T, s *Store, dir string) *Store {
				if err := os.WriteFile(filepath.Dir(dir), nil, 0o600); err != nil {
					t.Fatal(err)
				}
				return s
			}},
		{name: "parent that cannot be searched", absent: true, skipAsRoot: true, listErr: ErrUntrustedStore, runErr: ErrUntrustedStore,
			prep: func(t *testing.T, s *Store, dir string) *Store {
				if err := os.Mkdir(filepath.Dir(dir), 0o700); err != nil {
					t.Fatal(err)
				}
				chmodUntilCleanup(t, filepath.Dir(dir), 0)
				return s
			}},
		{name: "symlinked store directory", seed: true, listErr: ErrUntrustedStore, runErr: ErrUntrustedStore,
			prep: func(t *testing.T, s *Store, dir string) *Store {
				real := filepath.Join(t.TempDir(), "elsewhere")
				if err := os.Rename(dir, real); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(real, dir); err != nil {
					t.Fatal(err)
				}
				return s
			}},
		{name: "group-writable store directory", seed: true, listErr: ErrUntrustedStore, runErr: ErrUntrustedStore,
			prep: func(t *testing.T, s *Store, dir string) *Store {
				chmodUntilCleanup(t, dir, 0o770)
				return s
			}},
		{name: "directory that cannot be listed", seed: true, skipAsRoot: true, listErr: ErrIO, runErr: ErrIO,
			prep: func(t *testing.T, s *Store, dir string) *Store {
				chmodUntilCleanup(t, dir, 0o300)
				return s
			}},
		{name: "lock held elsewhere", seed: true, listErr: ErrLockUnavailable, runErr: ErrLockUnavailable,
			prep: func(t *testing.T, s *Store, dir string) *Store {
				f, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_RDWR, 0)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = f.Close() })
				if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
					t.Fatal(err)
				}
				return s
			}},
	}
	for _, tc := range cases {
		for _, verb := range verbs {
			t.Run(tc.name+", "+verb, func(t *testing.T) {
				if tc.skipAsRoot && os.Getuid() == 0 {
					t.Skip("root can search and list any directory")
				}
				s, dir, log := newCountingStore(t, activeWorld().seams())
				gen := genA
				if tc.seed {
					gen = setupRecord(t, s, testKey(), BackendTmux, true)
				}
				log.reset()
				if tc.prep != nil {
					s = tc.prep(t, s, dir)
				}

				entries, err := runVerb(s, verb, wantHandle(gen))

				wantErr := tc.runErr
				if verb == "List" {
					wantErr = tc.listErr
					if entries == nil || len(entries) != 0 {
						t.Errorf("List entries = %#v; want an empty non-nil list", entries)
					}
				}
				if wantErr == nil && err != nil || !errors.Is(err, wantErr) {
					t.Errorf("%s error = %v; want %v", verb, err, wantErr)
				}
				if verb != "List" {
					e := only(t, entries)
					if state, reason := e.Display(); err == nil || state != "unknown" || reason != err.Error() || e.Handle != "" || e.Result.Record != (Record{}) {
						t.Errorf("entry = %+v (%q, %q); want unknown with the error's text and no other field", e, state, reason)
					}
				}
				assertNoLeak(t, entries, err, secretsOf(dir, gen)...)
				log.assert(t)
				if tc.absent {
					parent := filepath.Dir(dir)
					_ = os.Chmod(parent, 0o700)
					if _, err := os.Lstat(dir); err == nil {
						t.Errorf("the store directory was created")
					}
					if info, err := os.Lstat(parent); err == nil && info.IsDir() && len(dirEntryNames(t, parent)) != 0 {
						t.Errorf("the store's parent gained %v", dirEntryNames(t, parent))
					}
				}
			})
		}
	}
}

// The re-check under the lock is for every verdict: a run judged Starting, Active
// or Exited whose record was removed or replaced while it was probed is not
// reported as the old run. The result is Unknown with the fixed reason, no handle
// and no record, and what the interference left is untouched (nothing resurrected,
// nothing deleted).
func TestInventory_RecordChangedDuringTheProbeIsUnknownForEveryVerdictAndVerb(t *testing.T) {
	replaceWith := func(launchID string) func(t *testing.T, dir, path string) {
		return func(t *testing.T, dir, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			l := Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: BackendTmux, Socket: testSocket, Session: testSession, LaunchID: launchID}
			if res, err := New(dir, Options{}).Reserve(context.Background(), testKey(), l); err != nil || res.State != Fresh {
				t.Fatalf("replacing Reserve = %v, %v", res.State, err)
			}
			agePath(t, path)
		}
	}
	mutations := []struct {
		name   string
		mutate func(t *testing.T, dir, path string)
	}{
		{"removed", func(t *testing.T, _, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}},
		{"replaced by another launch", replaceWith(otherLaunchID)},
		// Only the generation tells this one apart from the record that was probed.
		{"replaced by the same launch ID with a new generation", replaceWith(testLaunchID)},
	}
	cases := append(nonExitedCases(), probeCase{"exited, dead reserver", false, world{named: named(testSession, "41-refine")}, Exited, duringProcess})
	for _, verb := range verbs {
		for _, tc := range cases {
			for _, m := range mutations {
				t.Run(verb+", "+tc.name+", "+m.name, func(t *testing.T) {
					seams := tc.w.seams()
					var (
						dir, path string
						after     storeImage
						once      sync.Once
					)
					tc.wrap(&seams, func() {
						once.Do(func() {
							m.mutate(t, dir, path)
							after = imageOf(t, dir)
						})
					})
					s, d := newTestStore(t, seams)
					dir, path = d, recordPath(t, d, testKey())
					gen := setupRecord(t, s, testKey(), BackendTmux, tc.confirmed)

					entries, err := runVerb(s, verb, wantHandle(gen))

					if after.names == nil {
						t.Fatal("the record was not changed during the probe")
					}
					e := only(t, entries)
					state, reason := e.Display()
					if err != nil || state != "unknown" || reason != reasonRecordChanged || e.Handle != "" || e.Result.Record != (Record{}) {
						t.Errorf("%s = %+v (%q, %q), %v; want unknown, the record-changed reason and no other field", verb, e, state, reason, err)
					}
					after.assertSame(t, dir)
				})
			}
		}
	}
}

// A reservation its own launch confirms while it is probed is the launch making
// progress, not a replacement: it keeps its Starting verdict, built from the
// snapshot, and nothing is written.
func TestInventory_ReservationConfirmedByItsOwnLaunchDuringTheProbeStaysStarting(t *testing.T) {
	for _, verb := range verbs {
		t.Run(verb, func(t *testing.T) {
			k := testKey()
			seams := world{reserverStart: testStart}.seams()
			var (
				dir, path, gen string
				confirmed      fileState
				confirmErr     error
				once           sync.Once
			)
			duringProcess(&seams, func() {
				once.Do(func() {
					if confirmErr = New(dir, Options{}).Confirm(k, testLaunchID, gen, testPlacement); confirmErr == nil {
						agePath(t, path)
						confirmed = snapshot(t, path)
					}
				})
			})
			s, d := newTestStore(t, seams)
			dir, path = d, recordPath(t, d, k)
			gen = setupRecord(t, s, k, BackendTmux, false)

			entries, err := runVerb(s, verb, wantHandle(gen))

			if confirmErr != nil {
				t.Fatalf("confirming during the probe: %v", confirmErr)
			}
			e := only(t, entries)
			state, _ := e.Display()
			rec := e.Result.Record
			if err != nil || state != "starting" || e.Handle != wantHandle(gen) || rec.Status != StatusReserved || rec.Generation != "" || rec.LaunchID != testLaunchID {
				t.Errorf("%s = %+v, %v; want the snapshot's starting reservation under its handle", verb, e, err)
			}
			assertUnchanged(t, path, confirmed)
		})
	}
}

// ---- the legacy tmux claim (#1802) ----

// A tmux record is claimed until its launch processes are proven gone, or, for a
// reservation, its launcher is gone. No tmux seam runs and no file changes.
func TestLegacyClaim(t *testing.T) {
	exited := world{}
	unlisted := world{procsErr: errUnreadable, runningErr: errUnreadable}
	for _, tc := range []struct {
		name      string
		backend   string
		schema    int // 0 is the current schema
		confirmed bool
		world     world
		claimed   bool
	}{
		{"confirmed, process alive", BackendTmux, 0, true, world{procs: 1}, true},
		{"confirmed, processes unreadable", BackendTmux, 0, true, unlisted, true},
		{"confirmed, processes proven gone", BackendTmux, 0, true, exited, false},
		{"reserved, launcher alive", BackendTmux, 0, false, world{reserverStart: testStart}, true},
		{"reserved, launcher gone", BackendTmux, 0, false, exited, false},
		{"schema 1, processes unreadable", BackendTmux, 1, true, unlisted, true},
		{"schema 2, process alive", BackendTmux, 2, true, world{procs: 1}, true},
		{"Herdr run", BackendHerdr, 0, true, world{procs: 1}, false},
		{"schema 1 Herdr run", BackendHerdr, 1, true, unlisted, false},
		{"no record", "", 0, false, world{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seams := tc.world.seams()
			seams.Panes = func(string) ([]tmux.PaneInfo, error) {
				t.Error("LegacyClaim listed tmux panes")
				return nil, errUnreadable
			}
			seams.WindowPanes = func(string, string) ([]tmux.PaneProc, error) {
				t.Error("LegacyClaim listed a tmux window")
				return nil, errUnreadable
			}
			s, dir := newTestStore(t, seams)
			switch {
			case tc.backend == "":
			case tc.schema != 0:
				if err := s.store.WithLock(func() error { return nil }); err != nil {
					t.Fatal(err)
				}
				writeRecordFile(t, dir, testKey(), legacyRecordJSONSchema(t, tc.schema, testKey(), tc.backend, tc.confirmed))
			default:
				setupRecord(t, s, testKey(), tc.backend, tc.confirmed)
			}
			var img storeImage
			if tc.backend != "" {
				ageAll(t, dir)
				img = imageOf(t, dir)
			}

			rec, claimed, err := s.LegacyClaim(context.Background(), testKey())

			if err != nil || claimed != tc.claimed {
				t.Fatalf("claimed = %v, err = %v; want %v", claimed, err, tc.claimed)
			}
			if claimed && (rec.Backend != BackendTmux || rec.Name != "42-refine" || rec.LaunchID != testLaunchID || rec.Generation != "") {
				t.Errorf("record = %+v; want the tmux record without its generation", rec)
			}
			if !claimed && rec != (Record{}) {
				t.Errorf("record = %+v; want none", rec)
			}
			if tc.backend == "" {
				if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("Lstat(%s) = %v; want no store created", dir, err)
				}
				return
			}
			for name, before := range img.files {
				assertUnchanged(t, filepath.Join(dir, name), before)
			}
			if got := dirEntryNames(t, dir); len(got) != len(img.names) {
				t.Errorf("entries = %v; want %v", got, img.names)
			}
		})
	}
}

// A record that cannot be read is an error, never a claim and never removed.
func TestLegacyClaim_UnreadableRecordIsAnError(t *testing.T) {
	s, dir := rawStore(t, world{}.seams(), testKey(), []byte(`{"schema":3,`))
	ageAll(t, dir)
	img := imageOf(t, dir)

	_, claimed, err := s.LegacyClaim(context.Background(), testKey())

	if claimed || !errors.Is(err, ErrCorrupt) {
		t.Errorf("claimed = %v, err = %v; want false and ErrCorrupt", claimed, err)
	}
	for name, before := range img.files {
		assertUnchanged(t, filepath.Join(dir, name), before)
	}
}

// ---- the legacy tmux count (#1745) ----

// LegacyRuns counts a repository's tmux records by LegacyClaim's rule: a
// confirmed run until its launch processes are proven gone, a reservation until
// its launcher is. It calls no tmux seam and changes no file.
func TestLegacyRuns(t *testing.T) {
	at := func(n int) Key { return Key{Repo: "owner/repo", Issue: n, Workflow: WorkflowRefine} }
	other := Key{Repo: "owner/other", Issue: 50, Workflow: WorkflowRefine}
	// A confirmed tmux run of each schema, a dead reservation, a Herdr run and
	// another repository's run.
	seed := func(t *testing.T, seams Seams) (*Store, string) {
		t.Helper()
		seams.Panes = func(string) ([]tmux.PaneInfo, error) {
			t.Error("LegacyRuns listed tmux panes")
			return nil, errUnreadable
		}
		seams.WindowPanes = func(string, string) ([]tmux.PaneProc, error) {
			t.Error("LegacyRuns listed a tmux window")
			return nil, errUnreadable
		}
		s, dir := newTestStore(t, seams)
		setupRecord(t, s, testKey(), BackendTmux, true)
		writeRecordFile(t, dir, at(43), legacyRecordJSONSchema(t, 1, at(43), BackendTmux, true))
		writeRecordFile(t, dir, at(44), legacyRecordJSONSchema(t, 2, at(44), BackendTmux, true))
		writeRecordFile(t, dir, at(45), legacyRecordJSONSchema(t, 2, at(45), BackendTmux, false))
		writeRecordFile(t, dir, at(46), legacyRecordJSONSchema(t, 2, at(46), BackendHerdr, true))
		writeRecordFile(t, dir, other, legacyRecordJSONSchema(t, 1, other, BackendTmux, true))
		return s, dir
	}
	for _, tc := range []struct {
		name, repo string
		world      world
		want       int
	}{
		{"live launch processes", "owner/repo", world{procs: 1}, 3},
		{"repository matched without case", "Owner/REPO", world{procs: 1}, 3},
		{"unreadable processes still count", "owner/repo", world{procsErr: errUnreadable, runningErr: errUnreadable}, 3},
		{"proven gone", "owner/repo", world{}, 0},
		{"live reservation counts too", "owner/repo", world{reserverStart: testStart}, 1},
		{"another repository", "owner/other", world{procs: 1}, 1},
		{"a repository with no run", "owner/none", world{procs: 1}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, dir := seed(t, tc.world.seams())
			ageAll(t, dir)
			img := imageOf(t, dir)

			got, err := s.LegacyRuns(context.Background(), tc.repo)

			if err != nil || got != tc.want {
				t.Fatalf("LegacyRuns = %d, %v; want %d", got, err, tc.want)
			}
			img.assertSame(t, dir)
		})
	}

	t.Run("a deleted lock is not recreated", func(t *testing.T) {
		s, dir := seed(t, world{procs: 1}.seams())
		if err := os.Remove(filepath.Join(dir, ".lock")); err != nil {
			t.Fatal(err)
		}
		img := imageOf(t, dir)
		if got, err := s.LegacyRuns(context.Background(), "owner/repo"); err != nil || got != 3 {
			t.Fatalf("LegacyRuns = %d, %v; want 3", got, err)
		}
		img.assertSame(t, dir)
	})

	t.Run("an unreadable record is an error, never a lower count", func(t *testing.T) {
		s, dir := seed(t, world{procs: 1}.seams())
		writeRecordFile(t, dir, at(47), []byte(`{"schema":3,`))
		img := imageOf(t, dir)
		got, err := s.LegacyRuns(context.Background(), "owner/repo")
		if got != 0 || !errors.Is(err, ErrCorrupt) {
			t.Errorf("LegacyRuns = %d, %v; want 0 and ErrCorrupt", got, err)
		}
		img.assertSame(t, dir)
	})

	t.Run("an ended context is an error", func(t *testing.T) {
		s, _ := seed(t, world{procs: 1}.seams())
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		got, err := s.LegacyRuns(ctx, "owner/repo")
		if got != 0 || !errors.Is(err, context.Canceled) {
			t.Errorf("LegacyRuns = %d, %v; want 0 and context.Canceled", got, err)
		}
	})

	t.Run("an absent store is zero and is not created", func(t *testing.T) {
		s, dir := newTestStore(t, world{}.seams())
		got, err := s.LegacyRuns(context.Background(), "owner/repo")
		if got != 0 || err != nil {
			t.Errorf("LegacyRuns = %d, %v; want 0", got, err)
		}
		if _, err := os.Lstat(filepath.Dir(dir)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("Lstat = %v; want no store created", err)
		}
	})

	t.Run("an unresolved store or repository is an error", func(t *testing.T) {
		if got, err := New("", Options{}).LegacyRuns(context.Background(), "owner/repo"); got != 0 || !errors.Is(err, ErrUnresolved) {
			t.Errorf("empty dir: LegacyRuns = %d, %v; want ErrUnresolved", got, err)
		}
		s, _ := newTestStore(t, world{}.seams())
		if got, err := s.LegacyRuns(context.Background(), ""); got != 0 || !errors.Is(err, ErrInvalid) {
			t.Errorf("empty repository: LegacyRuns = %d, %v; want ErrInvalid", got, err)
		}
	})
}

// WithLock recreates a `.lock` that was deleted (empty, 0600), as LookupLaunch does:
// it is the only thing a verb may create, and no record is touched.
func TestInventory_ADeletedLockFileIsRecreatedEmptyAndNoRecordChanges(t *testing.T) {
	for _, verb := range verbs {
		t.Run(verb, func(t *testing.T) {
			s, dir := herdrRun(t, healthyWorld(), healthyWorld(), containerPlacement)
			lock := filepath.Join(dir, ".lock")
			if err := os.Remove(lock); err != nil {
				t.Fatal(err)
			}
			ageAll(t, dir)
			img := imageOf(t, dir)

			_, err := runVerb(s, verb, wantHandle(generationOf(t, recordPath(t, dir, testKey()))))

			for name, before := range img.files {
				assertUnchanged(t, filepath.Join(dir, name), before)
			}
			info, statErr := os.Lstat(lock)
			if err != nil || statErr != nil || info.Size() != 0 || info.Mode().Perm() != 0o600 || len(dirEntryNames(t, dir)) != len(img.names)+1 {
				t.Errorf("%s: error %v, lock %v, %v, entries %v; want an empty 0600 lock beside the untouched records", verb, err, info, statErr, dirEntryNames(t, dir))
			}
		})
	}
}
