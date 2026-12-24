package capacity

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func heldEntry(repo string, ticket int, socket, window string) Entry {
	return Entry{HolderID: repo + "#" + window, Kind: KindImplement, Repo: repo, Ticket: ticket, Socket: socket, Window: window, State: StateConfirmed}
}

func TestCountUsageSumsHeldUnjoinedAndOrphans(t *testing.T) {
	entries := []Entry{heldEntry("o/a", 1, "s", "1-implement"), heldEntry("o/b", 2, "s", "2-implement")}
	obs := Observation{
		Sessions: []Session{{Socket: "s", Window: "manual", PaneID: "%9", Running: true}},
		Orphans:  2,
	}
	got := CountUsage(entries, obs)
	if got.Machine != 5 {
		t.Fatalf("Machine = %d, want 2 held + 1 manual + 2 orphans = 5", got.Machine)
	}
	if got.Held != 2 || got.Unjoined != 1 || got.Orphans != 2 {
		t.Errorf("breakdown = held %d unjoined %d orphans %d; want 2, 1, 2", got.Held, got.Unjoined, got.Orphans)
	}
}

func TestCountUsageCountsALedgerWorkerThatIsAlsoARunningSessionOnce(t *testing.T) {
	entries := []Entry{heldEntry("o/a", 1, "s", "1-implement")}
	obs := Observation{Sessions: []Session{{Socket: "s", Window: "1-implement", PaneID: "%3", Running: true}}}
	if got := CountUsage(entries, obs).Machine; got != 1 {
		t.Fatalf("Machine = %d, want 1: a held worker that also runs counts once", got)
	}
}

func TestCountUsageJoinsByPaneIDThroughTheInventory(t *testing.T) {
	entries := []Entry{heldEntry("o/a", 1, "s", "1-implement")}
	obs := Observation{
		// The daemon session carries only a pane id; the inventory ties that pane to
		// the entry's window.
		Sessions: []Session{{Socket: "s", PaneID: "%3", Running: true}},
		Inventory: Inventory{"s": {Complete: true, Windows: []Window{
			{Name: "1-implement", PaneIDs: []string{"%3"}},
		}}},
	}
	if got := CountUsage(entries, obs).Machine; got != 1 {
		t.Fatalf("Machine = %d, want 1: a pane id in the entry's window is the same worker", got)
	}
}

func TestCountUsageDoesNotJoinAcrossSockets(t *testing.T) {
	entries := []Entry{heldEntry("o/a", 1, "s1", "1-implement")}
	obs := Observation{Sessions: []Session{{Socket: "s2", Window: "1-implement", Running: true}}}
	if got := CountUsage(entries, obs).Machine; got != 2 {
		t.Fatalf("Machine = %d, want 2: the same window name on another socket is another worker", got)
	}
}

func TestCountUsageCountsAManualRunningSessionWithNoEntry(t *testing.T) {
	obs := Observation{Sessions: []Session{{Socket: "s", Window: "scratch", Running: true}}}
	if got := CountUsage(nil, obs).Machine; got != 1 {
		t.Fatalf("Machine = %d, want 1", got)
	}
}

func TestCountUsageIgnoresSessionsThatAreNotRunning(t *testing.T) {
	obs := Observation{Sessions: []Session{
		{Socket: "s", Window: "a", Running: false},
		{Socket: "s", Window: "b", Running: false},
	}}
	if got := CountUsage(nil, obs).Machine; got != 0 {
		t.Fatalf("Machine = %d, want 0: sessions in a non-running status count zero", got)
	}
}

func TestCountUsagePerRepoCountsOnlyThatRepoLedgerEntries(t *testing.T) {
	entries := []Entry{
		heldEntry("o/a", 1, "s", "1-implement"),
		heldEntry("o/a", 2, "s", "2-implement"),
		heldEntry("o/b", 3, "s", "3-implement"),
	}
	obs := Observation{
		Sessions: []Session{{Socket: "s", Window: "manual", Running: true}},
		Orphans:  4,
	}
	got := CountUsage(entries, obs)
	if got.Repo("o/a") != 2 || got.Repo("O/B") != 1 || got.Repo("o/none") != 0 {
		t.Fatalf("per-repo = a:%d b:%d none:%d; want 2, 1, 0 (manual and orphan sessions count against the machine only)",
			got.Repo("o/a"), got.Repo("O/B"), got.Repo("o/none"))
	}
}

func TestCountUsageNeverGoesNegative(t *testing.T) {
	// More entries than running sessions is the normal case right after a launch.
	entries := []Entry{heldEntry("o/a", 1, "s", "1-implement"), heldEntry("o/a", 2, "s", "2-implement")}
	if got := CountUsage(entries, Observation{}).Machine; got != 2 {
		t.Fatalf("Machine = %d, want 2", got)
	}
}

const coreLaunch = "0123456789abcdef0123456789abcdef"

func coreEntry(ticket int) Entry {
	e := heldEntry("o/a", ticket, CoreSocket, fmt.Sprintf("%d-ci-repair-0011aabb", ticket))
	e.LaunchID = coreLaunch
	return e
}

// A Core session joins its entry by terminal address, placed by the launch ID of
// an inventory row, and one entry accounts for one session only.
func TestCountUsageJoinsAtMostOneSessionPerCoreEntry(t *testing.T) {
	entry := coreEntry(7)
	rows := func(launch string) Inventory {
		return Inventory{CoreSocket: {Complete: true, Windows: []Window{{LaunchID: launch, PaneIDs: []string{"t3"}}}}}
	}
	at := func(address string) Session { return Session{Socket: CoreSocket, PaneID: address, Running: true} }
	cases := []struct {
		name     string
		inv      Inventory
		sessions []Session
		want     int
	}{
		{"its own session", rows(coreLaunch), []Session{at("t3")}, 1},
		{"two sessions claim one address", rows(coreLaunch), []Session{at("t3"), at("t3")}, 2},
		{"another terminal", rows(coreLaunch), []Session{at("t4")}, 2},
		{"a row of another launch", rows(strings.Repeat("f", 32)), []Session{at("t3")}, 2},
		{"no Core inventory", Inventory{}, []Session{at("t3")}, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := CountUsage([]Entry{entry}, Observation{Sessions: tc.sessions, Inventory: tc.inv}).Machine
			if got != tc.want {
				t.Errorf("Machine = %d, want %d", got, tc.want)
			}
		})
	}
}

// A tmux entry keeps counting every session of its window once.
func TestCountUsageStillJoinsEveryPaneOfATmuxWindow(t *testing.T) {
	entries := []Entry{heldEntry("o/a", 1, "s", "1-implement")}
	session := Session{Socket: "s", Window: "1-implement", Running: true}
	if got := CountUsage(entries, Observation{Sessions: []Session{session, session}}).Machine; got != 1 {
		t.Fatalf("Machine = %d, want 1", got)
	}
}

// A Core worker is matched by launch ID alone, never by name or directory.
func TestWorkerInMatchesACoreEntryByLaunchIDOnly(t *testing.T) {
	entry := coreEntry(7)
	entry.Dir = "/work/a"
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		rows []Window
		want WorkerState
	}{
		{"live row", []Window{{LaunchID: coreLaunch}}, WorkerAlive},
		{"proven exit", []Window{{LaunchID: coreLaunch, AllDead: true}}, WorkerAbsent},
		{"same name, another launch", []Window{{Name: entry.Window, Dir: entry.Dir, LaunchID: strings.Repeat("f", 32)}}, WorkerAbsent},
		{"same name, no launch", []Window{{Name: entry.Window}}, WorkerAbsent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inv := Inventory{CoreSocket: {Complete: true, ReadAt: at, Windows: tc.rows}}
			if got := entry.WorkerIn(inv); got != tc.want {
				t.Errorf("WorkerIn = %v, want %v", got, tc.want)
			}
		})
	}
}
