package ipc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

func liveBroadcast(t *testing.T, initial StateSnapshot) (*Server, func() *watch.Client) {
	t.Helper()
	path := tempSocket(t)
	srv, err := NewServer(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	go srv.Accept(t.Context())
	srv.Broadcast(initial)
	return srv, func() *watch.Client {
		t.Helper()
		c, err := watch.Dial(path)
		if err != nil {
			t.Fatal(err)
		}
		timer := time.AfterFunc(5*time.Second, func() { _ = c.Close() })
		t.Cleanup(func() {
			timer.Stop()
			_ = c.Close()
		})
		return c
	}
}

func fleet(size int) *watch.HerdrView {
	view := &watch.HerdrView{Total: 2 * size, Attention: 2, RefreshedAt: time.Now().UTC().Format(time.RFC3339)}
	for _, host := range []string{"east", "west"} {
		m := watch.HerdrMachine{Name: host, State: "connected", Total: size, Attention: 1}
		for i := 1; i <= size; i++ {
			terminal := fmt.Sprintf("%s/t%d", host, i)
			m.Agents = append(m.Agents, watch.HerdrAgent{
				ID: fmt.Sprintf("%s%028d", host, i), Agent: "codex", Terminal: terminal,
				Name: "开発", Status: "working",
			})
		}
		m.Agents[0].Status = "blocked"
		view.Machines = append(view.Machines, m)
	}
	return view
}

func TestServerExpiresSleepingHerdrCache(t *testing.T) {
	// A subscriber can wake up before the Core reader or daemon loop.
	// Preserve the legacy local fields and locator, but never a stale alert.
	h := fleet(1)
	h.RefreshedAt = time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	s := StateSnapshot{Windows: []WindowState{{WindowName: "1-local"}}, Herdr: h}
	srv, connect := liveBroadcast(t, s)
	c := connect()
	got, err := c.ReadSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Windows, s.Windows) || got.Herdr == nil || !got.Herdr.Stale || got.Herdr.Total != 0 || got.Herdr.Attention != 0 || got.Herdr.RefreshedAt != h.RefreshedAt {
		t.Fatalf("cached alert was not expired: %+v", got.Herdr)
	}
	m := got.Herdr.Machines[0]
	if !m.Stale || m.Total != 0 || m.Attention != 0 || m.Agents[0].Terminal != "east/t1" || !m.Agents[0].Stale || m.Agents[0].Status != "unknown" {
		t.Fatalf("expired machine: %+v", m)
	}
	s.Herdr = fleet(1)
	srv.Broadcast(s)
	fresh, err := c.ReadSnapshot()
	if err != nil || fresh.Herdr.Stale || fresh.Herdr.Attention != 2 {
		t.Fatalf("fresh alert did not recover: %+v %v", fresh, err)
	}
}

func TestServerLargeHerdrSnapshot(t *testing.T) {
	snap := StateSnapshot{
		Windows: []WindowState{{TaskName: strings.Repeat("<a&b>\n", 500), Status: "running", HerdrTerminal: "t1"}},
		Summary: StatusSummary{Total: 1, Running: 1},
		Herdr:   fleet(2000),
	}
	before, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	srv, connect := liveBroadcast(t, snap)
	c := connect()
	got, err := c.ReadSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Windows, snap.Windows) || got.Summary != snap.Summary {
		t.Fatal("local sessions changed")
	}
	v := got.Herdr
	if v == nil || !v.Truncated || v.Total != 4000 || v.Attention != 2 || len(v.Machines) != 2 {
		t.Fatal("expected a truncated view with complete counts on both machines")
	}
	for i, m := range v.Machines {
		want := snap.Herdr.Machines[i]
		n := len(m.Agents)
		if m.Total != 2000 || m.Attention != 1 || n < 100 || n >= m.Total || !reflect.DeepEqual(m.Agents, want.Agents[:n]) {
			t.Errorf("%s lost counts or leading agents, retained %d of %d", m.Name, n, m.Total)
		}
	}
	after, err := json.Marshal(snap)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("broadcast mutated the source snapshot")
	}

	// The same subscriber can recover on the next, smaller snapshot.
	snap.Herdr = fleet(1)
	srv.Broadcast(snap)
	if next, err := c.ReadSnapshot(); err != nil || !reflect.DeepEqual(next, &snap) {
		t.Fatalf("small update missing or changed: %v", err)
	}
}

func TestServerHerdrExactFit(t *testing.T) {
	for _, headersOnly := range []bool{false, true} {
		want := StateSnapshot{Windows: []WindowState{{Status: "running"}}, Herdr: fleet(1)}
		if headersOnly {
			want.Herdr.Truncated = true
			want.Herdr.Machines = want.Herdr.Machines[:1]
			want.Herdr.Machines[0].Agents = []watch.HerdrAgent{}
		}
		base, err := json.Marshal(want)
		if err != nil {
			t.Fatal(err)
		}
		want.Windows[0].TaskName = strings.Repeat("x", 65535-len(base))
		_, connect := liveBroadcast(t, StateSnapshot{Windows: want.Windows, Herdr: fleet(1)})
		if got, err := connect().ReadSnapshot(); err != nil || !reflect.DeepEqual(got, &want) {
			t.Errorf("lost data that fit exactly, headers only = %t: %v", headersOnly, err)
		}
	}
}

func TestServerTruncatedHerdrAlerts(t *testing.T) {
	for _, tt := range []struct {
		name, root, lastHelper, want string
		visible                      int
		stale                        bool
	}{
		{"larger status", "idle", "done", "blocked", 1, false},
		{"stronger hidden failure", "working", "failed", "failed", 2, false},
		{"failed root", "failed", "done", "failed", 1, false},
		{"stale helpers", "working", "done", "working", 1, true},
		{"complete alert", "idle", "done", "idle", 2, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := StateSnapshot{Windows: []WindowState{{Status: "running"}}, Herdr: fleet(1)}
			m := &s.Herdr.Machines[0]
			m.Agents[0].Status = tt.root
			helper := watch.HerdrAgent{
				ID: strings.Repeat("a", 32), Name: "longer than the west root", Agent: "codex",
				Terminal: m.Agents[0].Terminal, Helper: true, Status: "blocked", Stale: tt.stale,
			}
			m.Agents = append(m.Agents, helper)
			helper.ID = strings.Repeat("b", 32)
			helper.Status = tt.lastHelper
			m.Agents = append(m.Agents, helper)
			// Fit the exact expected prefix of east, plus all of west.
			want := *s.Herdr
			want.Truncated = true
			want.Machines = slices.Clone(s.Herdr.Machines)
			want.Machines[0].Agents = slices.Clone(m.Agents[:tt.visible])
			want.Machines[0].Agents[0].Status = tt.want
			base, err := json.Marshal(StateSnapshot{Windows: s.Windows, Herdr: &want})
			if err != nil {
				t.Fatal(err)
			}
			s.Windows[0].TaskName = strings.Repeat("x", 65535-len(base))
			_, connect := liveBroadcast(t, s)
			got, err := connect().ReadSnapshot()
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got.Herdr, &want) || m.Agents[0].Status != tt.root {
				t.Fatalf("wrong alert, lost peer or mutated input: %+v", got.Herdr)
			}
			// With one fewer byte a row must give way, including when a
			// longer promoted status is the only reason it no longer fits.
			s.Windows[0].TaskName += "x"
			_, smaller := liveBroadcast(t, s)
			if got, err := smaller().ReadSnapshot(); err != nil || got.Herdr == nil || !got.Herdr.Truncated ||
				len(got.Herdr.Machines) != 2 || len(got.Herdr.Machines[0].Agents)+len(got.Herdr.Machines[1].Agents) != tt.visible {
				t.Fatalf("one byte over budget: wrong row count or unreadable snapshot: %v", err)
			}
		})
	}
}

func TestServerTruncatedHerdrSkipsOversizeRoot(t *testing.T) {
	s := StateSnapshot{Windows: []WindowState{{Status: "running"}}, Herdr: fleet(1)}
	// An oversized first root cannot fit, even by itself. A helper with no
	// root report on the second machine still deserves its own alert.
	s.Herdr.Machines[0].Agents[0].Name = strings.Repeat("x", 65536)
	s.Herdr.Machines[1].Agents[0].Helper = true
	_, connect := liveBroadcast(t, s)
	got, err := connect().ReadSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	h := got.Herdr
	if h == nil || !h.Truncated || h.Total != 2 || h.Attention != 2 || len(h.Machines) != 2 ||
		len(h.Machines[0].Agents) != 0 || !reflect.DeepEqual(h.Machines[1], s.Herdr.Machines[1]) {
		t.Fatalf("oversized root starved a peer: %+v", h)
	}
}

func TestServerPreservesFullLocalLine(t *testing.T) {
	// Fill the 64 KiB scanner exactly, including the newline. Neither the
	// optional view nor even a single new local hint fits.
	legacy := StateSnapshot{Windows: []WindowState{{Status: "running"}}}
	base, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	legacy.Windows[0].TaskName = strings.Repeat("a", 65535-len(base))
	snap := legacy
	snap.Windows = []WindowState{legacy.Windows[0]}
	snap.Windows[0].HerdrTerminal = "t3"
	snap.Herdr = fleet(1)
	srv, connect := liveBroadcast(t, snap)
	c := connect()
	for i := range 2 {
		if i == 1 {
			snap.Herdr = nil
			srv.Broadcast(snap)
		}
		if got, err := c.ReadSnapshot(); err != nil || !reflect.DeepEqual(got, &legacy) || snap.Windows[0].HerdrTerminal != "t3" {
			t.Fatalf("legacy snapshot changed or unreadable on pass %d: %v", i, err)
		}
	}
}

// An oversize local line gives way in stages (#1907): the display hints, then an
// owned entry's descriptive fields, and only then the entry. The marker never
// leaves without its entry, because an unmarked row would take a worker slot.
func TestServerOversizeLocalLineStripsOwnedFieldsBeforeTheEntry(t *testing.T) {
	ordinary := WindowState{WindowName: "1-local", Status: "running", HerdrTerminal: "t1"}
	owned := WindowState{
		WindowName: "42-refine", Status: "need-input", Agent: "claude", HerdrTerminal: "t2",
		Owned: watch.OwnedHerdr, OwnedStatus: "waiting for input", Workflow: "refine",
		Model: "opus", RepoKey: strings.Repeat("a", 32),
	}
	hinted, bare := ordinary, owned
	hinted.HerdrTerminal, bare.HerdrTerminal = "", ""
	marked := bare
	marked.OwnedStatus, marked.Workflow, marked.Model, marked.RepoKey = "", "", "", ""
	summary := StatusSummary{Total: 2, Running: 1, NeedInput: 1}
	for _, tt := range []struct {
		name string
		want []WindowState
	}{
		{"display hints first", []WindowState{hinted, bare}},
		{"then the owned fields", []WindowState{hinted, marked}},
		{"then the owned entry", []WindowState{hinted}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Pad so that this stage's line fits exactly, and so no earlier one does.
			want := StateSnapshot{Windows: slices.Clone(tt.want), Summary: summary}
			base, err := json.Marshal(want)
			if err != nil {
				t.Fatal(err)
			}
			want.Windows[0].TaskName = strings.Repeat("x", 65535-len(base))
			source := []WindowState{ordinary, owned}
			source[0].TaskName = want.Windows[0].TaskName
			before := slices.Clone(source)

			_, connect := liveBroadcast(t, StateSnapshot{Windows: source, Summary: summary})
			got, err := connect().ReadSnapshot()

			if err != nil || !reflect.DeepEqual(got, &want) {
				t.Fatalf("wrong stage (%v): got %d windows, summary %+v, last %+v", err, len(got.Windows), got.Summary, got.Windows[len(got.Windows)-1])
			}
			if !reflect.DeepEqual(source, before) {
				t.Error("broadcast mutated the source snapshot")
			}
		})
	}
}

func TestServerStalledReaderDoesNotBlockOthers(t *testing.T) {
	srv, connect := liveBroadcast(t, StateSnapshot{Timestamp: "start"})
	slow, fast := connect(), connect()
	for _, c := range []*watch.Client{slow, fast} {
		if got, err := c.ReadSnapshot(); err != nil || got.Timestamp != "start" {
			t.Fatalf("missing initial state: %v", err)
		}
	}

	// Fill the non-reader's socket while a second subscriber keeps reading.
	// Fail before the safety timer could close the slow client for us.
	timer := time.AfterFunc(4*time.Second, func() { _ = fast.Close() })
	defer timer.Stop()
	burst := StateSnapshot{Herdr: fleet(150)}
	go func() {
		for range 64 {
			srv.Broadcast(burst)
		}
		srv.Broadcast(StateSnapshot{Timestamp: "latest"})
	}()
	for {
		got, err := fast.ReadSnapshot()
		if err != nil {
			t.Fatalf("active reader stalled or disconnected: %v", err)
		}
		if got.Timestamp == "latest" {
			break
		}
	}
	if got, err := connect().ReadSnapshot(); err != nil || got.Timestamp != "latest" {
		t.Fatalf("new reader did not get latest state: %v", err)
	}
}
