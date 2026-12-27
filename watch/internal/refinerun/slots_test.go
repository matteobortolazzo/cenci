package refinerun

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
)

var slotKey = Key{Repo: "o/r", Issue: 7, Workflow: WorkflowCIRepair}

func coreSlot(launchID string) capacity.Entry {
	return capacity.Entry{HolderID: "holder", Repo: slotKey.Repo, Socket: capacity.CoreSocket, Window: slotKey.TerminalName(), LaunchID: launchID}
}

// slotWorld is the healthy world of a repair run named slotKey's terminal.
func slotWorld() world {
	w := healthyWorld()
	w.term = liveTerminal(slotKey.TerminalName())
	return w
}

// recordRun writes slotKey's run record with testLaunchID, confirmed or not.
func recordRun(t *testing.T, dir string, confirmed bool) {
	t.Helper()
	s := New(dir, Options{Seams: slotWorld().seams()})
	gen := mustReserve(t, s, slotKey, Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: BackendHerdr, LaunchID: testLaunchID}).Record.Generation
	if !confirmed {
		return
	}
	if err := s.Confirm(slotKey, testLaunchID, gen, containerPlacement); err != nil {
		t.Fatal(err)
	}
}

func brokenSibling(t *testing.T, dir string) {
	t.Helper()
	writeRecordFile(t, dir, Key{Repo: "o/r", Issue: 8, Workflow: WorkflowCIRepair}, []byte("{"))
}

// Each row of the slot table: what the run store and Core show for the entry's
// launch ID, and whether the slot is kept, freed (no row) or freed (dead row).
func TestCapacityInventory_KeepsOrFreesASlotFromTheRunEvidence(t *testing.T) {
	const (
		kept = "kept"
		dead = "dead"
		gone = "gone"
	)
	name := slotKey.TerminalName()
	byName := func(r herdr.Result) world { return world{herdr: map[string]herdr.Result{name: r}} }
	exited := slotWorld()
	exited.core, exited.procs = herdr.Absent, 0
	silent := slotWorld()
	silent.core = herdr.Unreachable
	reserved := func(t *testing.T, d string) { recordRun(t, d, false) }
	hostCarrier := byName(herdr.Absent)
	hostCarrier.hostScan = scanning(HostCarries)
	sandboxCarrier := byName(herdr.Absent)
	sandboxCarrier.runtimes, sandboxCarrier.running, sandboxCarrier.procs = []string{testRuntime}, []string{testContainer}, 1
	// An entry with no record is judged by its name alone, whatever a process
	// carries.
	unrecorded := sandboxCarrier
	unrecorded.hostScan = scanning(HostCarries)
	cases := []struct {
		name      string
		setup     func(t *testing.T, dir string)
		w         world
		launchID  string
		want      string
		wantError bool
	}{
		{"active run", func(t *testing.T, d string) { recordRun(t, d, true) }, slotWorld(), testLaunchID, kept, false},
		{"starting run", func(t *testing.T, d string) { recordRun(t, d, false) }, world{reserverStart: testStart}, testLaunchID, kept, false},
		{"unknown run, Core silent", func(t *testing.T, d string) { recordRun(t, d, true) }, silent, testLaunchID, kept, false},
		{"exited run", func(t *testing.T, d string) { recordRun(t, d, true) }, exited, testLaunchID, dead, false},
		{"no record, no such terminal", nil, byName(herdr.Absent), testLaunchID, gone, false},
		{"no record, terminal exists", nil, byName(herdr.Present), testLaunchID, kept, false},
		{"no record, Core silent", nil, byName(herdr.Unreachable), testLaunchID, kept, false},
		{"no record, an unreadable sibling", brokenSibling, byName(herdr.Absent), testLaunchID, kept, true},
		{"terminal held by another confirmed launch", func(t *testing.T, d string) { recordRun(t, d, true) }, byName(herdr.Present), otherLaunchID, gone, false},
		{"name only reserved by another launch", func(t *testing.T, d string) { recordRun(t, d, false) }, byName(herdr.Present), otherLaunchID, kept, false},
		{"dead reservation, nothing carries the launch ID", reserved, byName(herdr.Absent), testLaunchID, dead, false},
		{"dead reservation, a host carrier", reserved, hostCarrier, testLaunchID, kept, false},
		{"dead reservation, a container carrier", reserved, sandboxCarrier, testLaunchID, kept, false},
		{"no record, processes carry the launch ID", nil, unrecorded, testLaunchID, gone, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, dir := newTestStore(t, tc.w.seams())
			if tc.setup != nil {
				tc.setup(t, dir)
			}
			before := dirEntryNames(t, filepath.Dir(filepath.Dir(dir)))
			si, err := s.CapacityInventory(context.Background(), []capacity.Entry{coreSlot(tc.launchID)})
			if (err != nil) != tc.wantError || !si.Complete || si.ReadAt.IsZero() {
				t.Fatalf("CapacityInventory = %+v, %v", si, err)
			}
			got := gone
			for _, w := range si.Windows {
				if w.LaunchID != tc.launchID {
					t.Errorf("row for launch %q, want %q", w.LaunchID, tc.launchID)
				}
				got = kept
				if w.AllDead {
					got = dead
				}
			}
			if got != tc.want {
				t.Errorf("slot = %s, want %s (rows %+v)", got, tc.want, si.Windows)
			}
			if after := dirEntryNames(t, filepath.Dir(filepath.Dir(dir))); !slices.Equal(before, after) {
				t.Errorf("the read created something: %q -> %q", before, after)
			}
		})
	}
}

// A killed `cenci run` may leave its herdr-core child still spawning, so one
// Absent probe does not free a slot confirmed less than CoreLaunchGrace ago,
// unless a confirmed record shows what became of the run.
func TestCapacityInventory_AJustConfirmedSlotOutlivesTheLaunchGrace(t *testing.T) {
	absent := world{herdr: map[string]herdr.Result{slotKey.TerminalName(): herdr.Absent}}
	exited := slotWorld()
	exited.core, exited.procs = herdr.Absent, 0
	now := absent.seams().Now()
	young := CoreLaunchGrace - time.Second
	cases := []struct {
		name      string
		state     capacity.State
		age       time.Duration
		record    bool
		confirmed bool
		w         world
		rows      int
		dead      bool
	}{
		{"confirmed, young, dead reservation", capacity.StateConfirmed, young, true, false, absent, 1, false},
		{"confirmed, young, no record", capacity.StateConfirmed, young, false, false, absent, 1, false},
		{"confirmed, past the grace", capacity.StateConfirmed, CoreLaunchGrace, false, false, absent, 0, false},
		{"reserved, young, no record", capacity.StateReserved, young, false, false, absent, 0, false},
		{"confirmed, young, exited run", capacity.StateConfirmed, young, true, true, exited, 1, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, dir := newTestStore(t, tc.w.seams())
			if tc.record {
				recordRun(t, dir, tc.confirmed)
			}
			e := coreSlot(testLaunchID)
			e.State, e.UpdatedAt = tc.state, now.Add(-tc.age)
			si, err := s.CapacityInventory(context.Background(), []capacity.Entry{e})
			if err != nil || len(si.Windows) != tc.rows {
				t.Fatalf("CapacityInventory = %+v, %v; want %d rows", si, err, tc.rows)
			}
			if tc.rows == 1 && (si.Windows[0].LaunchID != testLaunchID || si.Windows[0].AllDead != tc.dead) {
				t.Errorf("row %+v, want dead %v", si.Windows[0], tc.dead)
			}
		})
	}
}

// A marked reservation whose launcher is gone may have left a herdr-core child
// still spawning, so it outlives the launch grace too. While the launcher lives,
// or without a mark, there is no grace.
func TestCapacityInventory_AMarkedReservationOfAGoneLauncherKeepsItsSlotForTheGrace(t *testing.T) {
	young := CoreLaunchGrace - time.Second
	absent := map[string]herdr.Result{slotKey.TerminalName(): herdr.Absent}
	cases := []struct {
		name     string
		marked   bool
		launcher string // the launcher pid's current start time; "" = gone
		age      time.Duration
		record   string // "", "reserved" or "confirmed"
		rows     int
		dead     bool
	}{
		{"launcher lives", true, testStart, young, "", 0, false},
		{"launcher gone", true, "", young, "", 1, false},
		{"launcher pid reused", true, "2000", young, "", 1, false},
		{"launcher gone, past the grace", true, "", CoreLaunchGrace, "", 0, false},
		{"unmarked, launcher gone", false, "", young, "", 0, false},
		{"launcher gone, record still reserved", true, "", young, "reserved", 1, false},
		{"launcher gone, record still reserved, past the grace", true, "", CoreLaunchGrace, "reserved", 1, true},
		{"launcher gone, confirmed run exited", true, "", young, "confirmed", 1, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := world{reserverStart: tc.launcher, core: herdr.Absent, herdr: absent}
			s, dir := newTestStore(t, w.seams())
			if tc.record != "" {
				recordRun(t, dir, tc.record == "confirmed")
			}
			e := coreSlot(testLaunchID)
			e.State, e.LaunchMarked = capacity.StateReserved, tc.marked
			e.LauncherPID, e.LauncherStart = testPID, testStart
			e.UpdatedAt = w.seams().Now().Add(-tc.age)

			si, err := s.CapacityInventory(context.Background(), []capacity.Entry{e})

			if err != nil || len(si.Windows) != tc.rows {
				t.Fatalf("CapacityInventory = %+v, %v; want %d rows", si, err, tc.rows)
			}
			if tc.rows == 1 && (si.Windows[0].LaunchID != testLaunchID || si.Windows[0].AllDead != tc.dead) {
				t.Errorf("row %+v, want dead %v", si.Windows[0], tc.dead)
			}
		})
	}
}

// A run's record is read through the endpoint it stores, and an entry that names
// no Core and has no record through the endpoint the reader is given. A Core that
// does not answer keeps the slot, whatever the ambient Core says.
func TestCapacityInventory_AnUnreachableStoredCoreKeepsTheSlot(t *testing.T) {
	name := slotKey.TerminalName()
	cases := []struct {
		name   string
		record string // "", "reserved" or "confirmed"
		stored herdr.Result
		want   string // "kept", "dead" or "gone"
	}{
		{"confirmed run, stored Core unreachable", "confirmed", herdr.Unreachable, "kept"},
		{"confirmed run, stored Core says gone", "confirmed", herdr.Absent, "dead"},
		{"dead reserver, stored Core unreachable", "reserved", herdr.Unreachable, "kept"},
		{"dead reserver, stored Core says absent", "reserved", herdr.Absent, "dead"},
		{"no record, stored Core unreachable", "", herdr.Unreachable, "kept"},
		{"no record, stored Core says absent", "", herdr.Absent, "gone"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stored := world{core: tc.stored, herdr: map[string]herdr.Result{name: tc.stored}}
			ambient := world{core: herdr.Absent, herdr: map[string]herdr.Result{name: herdr.Absent}}
			seams, calls := twoCores(stored, ambient)
			dir := filepath.Join(t.TempDir(), "cenci", "refine-runs")
			if tc.record != "" {
				setup, _ := twoCores(slotWorld(), slotWorld())
				s := New(dir, Options{Seams: setup})
				gen := mustReserve(t, s, slotKey, coreLaunch(storedSocket)).Record.Generation
				if tc.record == "confirmed" {
					if err := s.Confirm(slotKey, testLaunchID, gen, containerPlacement); err != nil {
						t.Fatal(err)
					}
				}
			}
			s := New(dir, Options{Seams: seams})
			entries := []capacity.Entry{coreSlot(testLaunchID)}
			var (
				si  capacity.SocketInventory
				err error
			)
			if tc.record == "" {
				si, err = s.CapacityInventoryAt(context.Background(), storedSocket, entries)
			} else {
				// A recorded endpoint holds for the ambient reader too.
				si, err = s.CapacityInventory(context.Background(), entries)
			}

			if got := slotOf(t, si, err); got != tc.want {
				t.Errorf("slot = %s, want %s (rows %+v)", got, tc.want, si.Windows)
			}
			assertReadCore(t, calls, storedSocket)
		})
	}
}

// The real name probe of the exported reader reaches the endpoint it is given,
// while HC_SOCKET names another Core.
func TestReadCapacityInventoryAt_ProbesAnEntryWithNoRecordOnTheGivenEndpoint(t *testing.T) {
	for _, tc := range []struct{ name, socket, want string }{
		{"given endpoint", storedSocket, storedSocket},
		{"no endpoint is the ambient Core", "", ambientSocket},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			probed := filepath.Join(bin, "socket.log")
			exectest.WriteExecutable(t, filepath.Join(bin, "herdr-core"),
				"#!/bin/sh\nprintf '%s\\n' \"$HC_SOCKET\" >> "+exectest.ShellQuote(probed)+"\nexit 3\n")
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("HC_SOCKET", ambientSocket)
			t.Setenv("XDG_STATE_HOME", t.TempDir())

			si, err := ReadCapacityInventoryAt(tc.socket, []capacity.Entry{coreSlot(testLaunchID)})

			if err != nil || !si.Complete || len(si.Windows) != 0 {
				t.Fatalf("ReadCapacityInventoryAt = %+v, %v; want the slot freed", si, err)
			}
			got, err := os.ReadFile(probed)
			if err != nil || string(got) != tc.want+"\n" {
				t.Errorf("probed endpoints = %q, %v; want %q once", got, err, tc.want)
			}
		})
	}
}

// slotOf is what an inventory of one entry says about its slot.
func slotOf(t *testing.T, si capacity.SocketInventory, err error) string {
	t.Helper()
	if err != nil || !si.Complete {
		t.Fatalf("inventory = %+v, %v", si, err)
	}
	got := "gone"
	for _, w := range si.Windows {
		got = "kept"
		if w.AllDead {
			got = "dead"
		}
	}
	return got
}

// namedCoreSlot is coreSlot of an entry that names the Core at endpoint.
func namedCoreSlot(launchID, endpoint string) capacity.Entry {
	e := coreSlot(launchID)
	e.CoreEndpoint = endpoint
	return e
}

// An entry with no record is judged by the Core it names, whichever Core the
// reader uses (#2130).
func TestCapacityInventory_AnEntryWithNoRecordAsksTheCoreItNames(t *testing.T) {
	name := slotKey.TerminalName()
	answers := func(r herdr.Result) world { return world{herdr: map[string]herdr.Result{name: r}} }
	cases := []struct {
		label        string
		reader       string
		named, other herdr.Result
		want         string
	}{
		{"reader on another Core, named Core has it", ambientSocket, herdr.Present, herdr.Absent, "kept"},
		{"reader on another Core, named Core does not", ambientSocket, herdr.Absent, herdr.Present, "gone"},
		{"ambient reader, named Core has it", "", herdr.Present, herdr.Absent, "kept"},
		{"ambient reader, named Core does not", "", herdr.Absent, herdr.Present, "gone"},
		// twoCores is silent for any pinned socket but the stored one, so only the
		// ambient reader can say its own Core reports the terminal absent.
		{"named Core silent, reader's own Core says absent", "", herdr.Unreachable, herdr.Absent, "kept"},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			seams, calls := twoCores(answers(tc.named), answers(tc.other))
			s, _ := newTestStore(t, seams)

			si, err := s.CapacityInventoryAt(context.Background(), tc.reader, []capacity.Entry{namedCoreSlot(testLaunchID, storedSocket)})

			if got := slotOf(t, si, err); got != tc.want {
				t.Errorf("slot = %s, want %s", got, tc.want)
			}
			assertReadCore(t, calls, storedSocket)
		})
	}
}

// An entry that names no Core is judged by the Core the reader is given, or by
// the ambient one.
func TestCapacityInventory_AnEntryNamingNoCoreAsksTheReadersCore(t *testing.T) {
	name := slotKey.TerminalName()
	absent := world{herdr: map[string]herdr.Result{name: herdr.Absent}}
	for _, tc := range []struct{ label, reader string }{
		{"given endpoint", storedSocket},
		{"ambient reader", ""},
	} {
		t.Run(tc.label, func(t *testing.T) {
			seams, calls := twoCores(absent, absent)
			s, _ := newTestStore(t, seams)

			si, err := s.CapacityInventoryAt(context.Background(), tc.reader, []capacity.Entry{coreSlot(testLaunchID)})

			if got := slotOf(t, si, err); got != "gone" {
				t.Errorf("slot = %s, want gone", got)
			}
			assertReadCore(t, calls, tc.reader)
		})
	}
}

// confirmedRunOn writes a confirmed record of testLaunchID that stores socket.
func confirmedRunOn(t *testing.T, dir, socket string) {
	t.Helper()
	setup, _ := twoCores(slotWorld(), slotWorld())
	s := New(dir, Options{Seams: setup})
	gen := mustReserve(t, s, slotKey, coreLaunch(socket)).Record.Generation
	if err := s.Confirm(slotKey, testLaunchID, gen, containerPlacement); err != nil {
		t.Fatal(err)
	}
}

// A same-name record of another launch frees an entry only when the two do not
// name different Cores: a name on Core B says nothing about Core A.
func TestCapacityInventory_ASameNameRecordCountsOnlyOnTheSameCore(t *testing.T) {
	name := slotKey.TerminalName()
	cases := []struct {
		label         string
		record, entry string
		named         herdr.Result
		want          string
		probes        bool // the entry's Core is asked
	}{
		{"another Core, the entry's Core has it", ambientSocket, storedSocket, herdr.Present, "kept", true},
		{"another Core, the entry's Core does not", ambientSocket, storedSocket, herdr.Absent, "gone", true},
		{"the same Core", storedSocket, storedSocket, herdr.Present, "gone", false},
		{"the record names none", "", storedSocket, herdr.Present, "gone", false},
		{"the entry names none", ambientSocket, "", herdr.Present, "gone", false},
		{"neither names one", "", "", herdr.Present, "gone", false},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			named := world{herdr: map[string]herdr.Result{name: tc.named}}
			seams, calls := twoCores(named, named)
			s, dir := newTestStore(t, seams)
			confirmedRunOn(t, dir, tc.record)

			si, err := s.CapacityInventory(context.Background(), []capacity.Entry{namedCoreSlot(otherLaunchID, tc.entry)})

			if got := slotOf(t, si, err); got != tc.want {
				t.Errorf("slot = %s, want %s", got, tc.want)
			}
			if tc.probes {
				assertReadCore(t, calls, tc.entry)
			} else if calls.ambient != 0 || len(calls.pinned) != 0 {
				t.Errorf("ambient reads %d, pinned reads %q; want no Core asked", calls.ambient, calls.pinned)
			}
		})
	}
}

// The record names the Core the launch really used, so it wins over the entry.
func TestCapacityInventory_TheRunRecordsEndpointWinsOverTheEntrys(t *testing.T) {
	exited := slotWorld()
	exited.core, exited.procs = herdr.Absent, 0
	seams, calls := twoCores(exited, slotWorld())
	s, dir := newTestStore(t, seams)
	confirmedRunOn(t, dir, storedSocket)

	si, err := s.CapacityInventoryAt(context.Background(), ambientSocket, []capacity.Entry{namedCoreSlot(testLaunchID, ambientSocket)})

	if got := slotOf(t, si, err); got != "dead" {
		t.Errorf("slot = %s, want dead from the record's Core", got)
	}
	assertReadCore(t, calls, storedSocket)
}

// The exported reader that dispatch and `cenci dispatch status` use reaches the
// entry's Core with `herdr-core get`, while HC_SOCKET names another.
func TestReadCapacityInventory_ProbesTheCoreTheEntryNames(t *testing.T) {
	bin := t.TempDir()
	probed := filepath.Join(bin, "socket.log")
	exectest.WriteExecutable(t, filepath.Join(bin, "herdr-core"),
		"#!/bin/sh\nprintf '%s %s\\n' \"$1\" \"$HC_SOCKET\" >> "+exectest.ShellQuote(probed)+"\nexit 3\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HC_SOCKET", ambientSocket)
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	si, err := ReadCapacityInventory([]capacity.Entry{namedCoreSlot(testLaunchID, storedSocket)})

	if got := slotOf(t, si, err); got != "gone" {
		t.Errorf("slot = %s, want gone", got)
	}
	got, err := os.ReadFile(probed)
	if want := "get " + storedSocket + "\n"; err != nil || string(got) != want {
		t.Errorf("herdr-core calls = %q, %v; want %q", got, err, want)
	}
}

// A live run's row carries its terminal address, so its session can be joined,
// and the read takes no lock and recreates none.
func TestCapacityInventory_ReadsWithoutTheStoreLockAndCreatesNothing(t *testing.T) {
	s, dir := newTestStore(t, slotWorld().seams())
	recordRun(t, dir, true)
	lock := filepath.Join(dir, ".lock")
	want := func(t *testing.T) {
		t.Helper()
		si, err := s.CapacityInventory(context.Background(), []capacity.Entry{coreSlot(testLaunchID)})
		if err != nil || len(si.Windows) != 1 || !slices.Equal(si.Windows[0].PaneIDs, []string{testAddress}) || si.Windows[0].AllDead {
			t.Fatalf("CapacityInventory = %+v, %v; want one live row at %s", si, err, testAddress)
		}
	}
	err := capacity.NewStore(dir).WithLock(func() error { want(t); return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	want(t)
	if _, err := os.Lstat(lock); !os.IsNotExist(err) {
		t.Errorf("the read recreated the lock file: %v", err)
	}
}

func TestCapacityInventory_AnUntrustedStoreIsIncomplete(t *testing.T) {
	s, dir := newTestStore(t, world{}.seams())
	recordRun(t, dir, true)
	chmodUntilCleanup(t, dir, 0o777)
	si, err := s.CapacityInventory(context.Background(), []capacity.Entry{coreSlot(testLaunchID)})
	if err == nil || si.Complete || len(si.Windows) != 0 {
		t.Fatalf("CapacityInventory = %+v, %v; want incomplete with an error", si, err)
	}
}

// Every probe runs under one total bound, and an ended context keeps the slot
// without asking Core.
func TestCapacityInventory_ProbesAreBoundedInTotal(t *testing.T) {
	asked := 0
	seams := world{}.seams()
	seams.Herdr = func(ctx context.Context, _ string) herdr.Result {
		asked++
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > CapacityProbeTimeout {
			t.Errorf("probe deadline = %v, %v; want within %v", deadline, ok, CapacityProbeTimeout)
		}
		return herdr.Absent
	}
	s, _ := newTestStore(t, seams)
	entries := []capacity.Entry{coreSlot(testLaunchID)}
	if si, _ := s.CapacityInventory(context.Background(), entries); len(si.Windows) != 0 || asked != 1 {
		t.Fatalf("rows %+v after %d probes; want the slot freed by one probe", si.Windows, asked)
	}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	if si, _ := s.CapacityInventory(ended, entries); len(si.Windows) != 1 || si.Windows[0].AllDead || asked != 1 {
		t.Errorf("rows %+v after %d probes; want the slot kept and no new probe", si.Windows, asked)
	}
}

// A record that changed while it was probed proves nothing.
func TestCapacityInventory_ARecordChangedDuringTheProbeKeepsTheSlot(t *testing.T) {
	w := slotWorld()
	w.core, w.procs = herdr.Absent, 0
	seams := w.seams()
	dir := filepath.Join(t.TempDir(), "cenci", "refine-runs")
	recordRun(t, dir, true)
	probe := seams.Terminal
	seams.Terminal = func(ctx context.Context, target string) (herdr.Terminal, herdr.Result) {
		rewriteRecord(t, recordPath(t, dir, slotKey), map[string]any{"launchId": otherLaunchID})
		return probe(ctx, target)
	}
	si, _ := New(dir, Options{Seams: seams}).CapacityInventory(context.Background(), []capacity.Entry{coreSlot(testLaunchID)})
	if len(si.Windows) != 1 || si.Windows[0].AllDead {
		t.Errorf("rows %+v; want the slot kept", si.Windows)
	}
}
