package herdr

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	localID  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	remoteID = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	onePeer  = `[{"name":"box","state":"connected","id":"` + remoteID + `","target":"secret"}]`
)

func observerFixture(t *testing.T) (*net.UnixListener, settings) {
	t.Helper()
	tmp, err := os.MkdirTemp("", "hc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })
	path := filepath.Join(tmp, "hc.sock")
	t.Setenv("HC_SOCKET", path)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	opts := defaults()
	opts.retry, opts.maxRetry = time.Millisecond, 20*time.Millisecond
	opts.flush = 5 * time.Millisecond
	opts.timeout = time.Second
	opts.machines, opts.resync = time.Hour, time.Hour
	return ln, opts
}

// The fake only answers the public read methods. A peer check on the same
// connection must be explicitly answered by the test.
func answer(t *testing.T, ln *net.UnixListener, peers, snapshot string) net.Conn {
	t.Helper()
	if err := ln.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	conn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	rd := json.NewDecoder(conn)
	for _, call := range []struct{ method, result string }{
		{"hello", `{"generation":1,"core":{"id":"` + localID + `","name":"secret"}}`},
		{"machine.list", `{"machines":` + peers + `}`},
		{"events.subscribe", snapshot},
	} {
		if call.result == "" {
			break
		}
		var req struct {
			Method string
			ID     int
			Params map[string]any
		}
		if err := rd.Decode(&req); err != nil {
			t.Fatal(err)
		}
		if req.Method != call.method || req.Params == nil || req.Method != "hello" && len(req.Params) != 0 {
			t.Fatalf("unexpected request: %+v", req)
		}
		if _, err := fmt.Fprintf(conn, "{\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":%s}\n", req.ID, call.result); err != nil {
			t.Fatal(err)
		}
	}
	return conn
}

func next(t *testing.T, out <-chan Observation) Observation {
	t.Helper()
	select {
	case v, ok := <-out:
		if !ok {
			t.Fatal("observer exited early")
		}
		return v
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for observation")
		return Observation{}
	}
}

func TestObserveRecoversFromDroppedEventsAndRestart(t *testing.T) {
	ln, opts := observerFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	out := observe(ctx, opts)
	first := answer(t, ln, onePeer, sample)
	v := next(t, out)
	if v.Stale || v.Machines["box"].ID != remoteID || v.Machines[""].ID != localID || len(v.Terminals) != 2 || v.Updated.IsZero() {
		t.Fatalf("initial view = %+v", v)
	}
	_, err := fmt.Fprintln(first, `{"jsonrpc":"2.0","method":"event","params":{"seq":7,"type":"removed","terminal":"t3","data":{}}}`)
	if err != nil {
		t.Fatal(err)
	}
	if stale := next(t, out); !stale.Stale || len(stale.Terminals) != 2 || stale.Updated != v.Updated {
		t.Fatalf("gap discarded evidence or renewed freshness: %+v", stale)
	}
	second := answer(t, ln, "[]", `{"seq":0,"terminals":[]}`)
	if after := next(t, out); after.Stale || len(after.Machines) != 1 || len(after.Terminals) != 0 {
		t.Fatalf("Core restart did not replace state: %+v", after)
	}
	if _, err := fmt.Fprintln(second, `{"jsonrpc":"2.0","method":"missed","params":`+sample+"}"); err != nil {
		t.Fatal(err)
	}
	if got := next(t, out); got.Stale || got.Terminals["t3"].PID != 88 {
		t.Fatalf("missed did not replace state: %+v", got)
	}
	cancel()
	select {
	case _, ok := <-out:
		if ok {
			t.Fatal("unexpected observation at shutdown")
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation did not interrupt socket read")
	}
	if _, err := bufio.NewReader(second).ReadByte(); err == nil {
		t.Fatal("connection still writable after cancellation or unexpected request")
	}
}

// A new subscription brings a snapshot without the transitions behind it, so the
// observer carries what it saw of the same process (#2099).
func TestObserveTurnFactsSurviveANewSubscription(t *testing.T) {
	for _, tt := range []struct {
		name                    string
		started, before, rejoin uint64
		want                    turnFacts
	}{
		{"unchanged", 100, 200, 200, turnFacts{200, 100, "idle"}},
		{"changed meanwhile", 100, 200, 300, turnFacts{300, 100, ""}},
		{"no time from Core", 0, 0, 0, turnFacts{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ln, opts := observerFixture(t)
			out := observe(t.Context(), opts)
			first := answer(t, ln, "[]", `{"seq":1,"terminals":[`+reportRow("t1", 22, 77, "working", tt.started)+`]}`)
			next(t, out)
			if _, err := fmt.Fprintf(first, `{"jsonrpc":"2.0","method":"event","params":{"seq":2,"type":"status","terminal":"t1","data":{"status":{"app":"claude-code","state":"idle"}%s}}}`+"\n", statusStamp(tt.before)); err != nil {
				t.Fatal(err)
			}
			if seen := next(t, out); seen.Terminals["t1"].Status.State != "idle" {
				t.Fatalf("the change never showed: %+v", seen.Terminals["t1"])
			}
			_ = first.Close()
			if !next(t, out).Stale {
				t.Fatal("stream disconnect did not mark cached view stale")
			}
			answer(t, ln, "[]", `{"seq":0,"terminals":[`+reportRow("t1", 22, 77, "idle", tt.rejoin)+`]}`)
			got := next(t, out)
			if got.Stale || got.Epoch != 2 || factsOf(got.Terminals["t1"]) != tt.want {
				t.Fatalf("epoch %d, facts = %+v, want %+v", got.Epoch, factsOf(got.Terminals["t1"]), tt.want)
			}
		})
	}
}

func TestObserveBoundsHalfOpenAndMalformedConnections(t *testing.T) {
	for _, name := range []string{"heartbeat loss", "oversize", "bad JSON", "unsupported"} {
		t.Run(name, func(t *testing.T) {
			ln, opts := observerFixture(t)
			opts.silence = 150 * time.Millisecond
			out := observe(t.Context(), opts)
			c := answer(t, ln, onePeer, sample)
			ready := next(t, out)
			if ready.Stale {
				t.Fatal("fixture never reached a fresh state")
			}
			switch name {
			case "oversize":
				_, _ = fmt.Fprint(c, strings.Repeat("x", maxLine+1))
			case "bad JSON":
				_, _ = fmt.Fprintln(c, "{")
			case "unsupported":
				_, _ = fmt.Fprintln(c, `{"jsonrpc":"2.0","method":"other","params":{}}`)
			}
			if got := next(t, out); !got.Stale || got.Updated != ready.Updated {
				t.Fatalf("unreliable stream stayed fresh: %+v", got)
			}
		})
	}
}

func TestObserveMachineChangesWithoutTerminalEvents(t *testing.T) {
	ln, opts := observerFixture(t)
	opts.machines = 50 * time.Millisecond
	out := observe(t.Context(), opts)
	stream := answer(t, ln, onePeer, sample)
	if got := next(t, out); got.Stale || len(got.Terminals) != 2 {
		t.Fatal("no initial view")
	}
	offline := strings.Replace(onePeer, "connected", "needs_login", 1)
	answer(t, ln, offline, "")
	if got := next(t, out); got.Stale || got.Machines["box"].State != "needs_login" || got.Terminals["box/t3"].PID != 99 || got.Machines[""].State != "connected" {
		t.Fatalf("offline peer hid local work or removed stale records: %+v", got)
	}
	probe := answer(t, ln, onePeer, "")
	// Core marks the link connected before receiving the peer snapshot.
	// A fresh local subscription here could still contain the old mirror.
	if got := next(t, out); got.Stale || got.Machines["box"].State != "connecting" || got.Machines[""].State != "connected" {
		t.Fatalf("the link alone made old programs current: %+v", got)
	}
	updated := strings.Replace(sample, `"pid":99`, `"pid":101`, 1)
	if _, err := fmt.Fprintf(stream, `{"jsonrpc":"2.0","method":"missed","params":%s}`+"\n", updated); err != nil {
		t.Fatal(err)
	}
	if got := next(t, out); got.Terminals["box/t3"].PID != 101 {
		t.Fatalf("missed did not replace the old mirror: %+v", got)
	}
	answerList(t, probe, onePeer, updated)
	if got := next(t, out); got.Stale || got.Machines["box"].State != "connected" || len(got.Terminals) != 2 || got.Terminals["box/t3"].PID != 101 {
		t.Fatalf("reconnected peer reused stale state: %+v", got)
	}
}

// Unlike the subscription, terminal.list asks the peers over Core's existing
// connections. A slow peer may be omitted even when its line is connected.
func answerList(t *testing.T, c net.Conn, machines, snapshot string) {
	t.Helper()
	var req struct {
		Method string
		ID     int
		Params map[string]any
	}
	if err := json.NewDecoder(c).Decode(&req); err != nil {
		t.Fatal(err)
	}
	if req.Method != "terminal.list" || len(req.Params) != 1 || req.Params["all"] != true {
		t.Fatalf("unexpected reconnect check: %+v", req)
	}
	var body struct{ Terminals json.RawMessage }
	if err := json.Unmarshal([]byte(snapshot), &body); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(c, `{"jsonrpc":"2.0","id":%d,"result":{"machines":%s,"terminals":%s}}`+"\n", req.ID, machines, body.Terminals); err != nil {
		t.Fatal(err)
	}
}

func TestObservePeerNeedsOwnEvidenceAcrossSubscriptions(t *testing.T) {
	for _, renew := range []bool{false, true} {
		t.Run(fmt.Sprintf("renew=%t", renew), func(t *testing.T) {
			ln, opts := observerFixture(t)
			if renew {
				opts.resync = 100 * time.Millisecond
			}
			out := observe(t.Context(), opts)
			offline := strings.Replace(onePeer, "connected", "unreachable", 1)
			first := answer(t, ln, offline, sample)
			if got := next(t, out); got.Machines["box"].State != "unreachable" {
				t.Fatal("peer not initially offline")
			}
			if !renew {
				_ = first.Close()
				if !next(t, out).Stale {
					t.Fatal("stream disconnect did not mark cached view stale")
				}
			}
			answer(t, ln, onePeer, sample)
			if got := next(t, out); got.Stale || got.Machines["box"].State != "connecting" || got.Terminals["box/t3"].PID != 99 {
				t.Fatalf("subscription revived an old mirror: %+v", got)
			}
			answerList(t, answer(t, ln, onePeer, ""), onePeer, sample)
			if got := next(t, out); got.Stale || got.Machines["box"].State != "connected" {
				t.Fatalf("quiet peer did not recover after renewal: %+v", got)
			}
		})
	}
}

// Core's stream can send an empty helper set as "records":{} while
// terminal.list omits the field for the same row. Both mean no helpers, so a
// returning peer must still be confirmed instead of staying "connecting".
func TestObserveReturningPeerEmptyRecordsMatchOmittedRecords(t *testing.T) {
	ln, opts := observerFixture(t)
	out := observe(t.Context(), opts)
	withEmpty := strings.Replace(sample, `"pid":99,`, `"pid":99,"records":{},`, 1)
	if withEmpty == sample {
		t.Fatal("fixture did not add empty records")
	}
	offline := strings.Replace(onePeer, "connected", "unreachable", 1)
	_ = answer(t, ln, offline, withEmpty).Close()
	next(t, out)
	if !next(t, out).Stale {
		t.Fatal("stream disconnect did not mark cached view stale")
	}
	answer(t, ln, onePeer, withEmpty)
	if got := next(t, out); got.Machines["box"].State != "connecting" {
		t.Fatalf("returning peer was not held for confirmation: %+v", got.Machines["box"])
	}
	answerList(t, answer(t, ln, onePeer, ""), onePeer, sample)
	if got := next(t, out); got.Stale || got.Machines["box"].State != "connected" {
		t.Fatalf("empty records kept the peer connecting: %+v", got.Machines["box"])
	}
}

func TestObserveMissedForAnotherPeerCannotReviveOldMirror(t *testing.T) {
	ln, opts := observerFixture(t)
	opts.machines = 50 * time.Millisecond
	out := observe(t.Context(), opts)
	peers := strings.TrimSuffix(onePeer, "]") + `,{"name":"east","state":"connected","id":"cccccccccccccccccccccccccccccccc"}]`
	both := strings.TrimSuffix(sample, "]}") + `,{"address":"east/t3","state":"live","created_ms":789,"pid":100}]}`
	stream := answer(t, ln, strings.Replace(peers, "connected", "unreachable", 1), both)
	if got := next(t, out); got.Machines["box"].State != "unreachable" || got.Machines["east"].State != "connected" {
		t.Fatal("bad initial state")
	}
	updated := strings.Replace(both, `"pid":100`, `"pid":101`, 1)
	if _, err := fmt.Fprintf(stream, `{"jsonrpc":"2.0","method":"missed","params":%s}`+"\n", updated); err != nil {
		t.Fatal(err)
	}
	if got := next(t, out); got.Terminals["east/t3"].PID != 101 {
		t.Fatal("healthy peer did not update")
	}
	probe := answer(t, ln, peers, "")
	if got := next(t, out); got.Stale || got.Machines["box"].State != "connecting" || got.Machines["east"].State != "connected" {
		t.Fatalf("another peer's mirror refreshed box: %+v", got)
	}
	// A stalled check must not block local events.
	if _, err := fmt.Fprintln(stream, `{"jsonrpc":"2.0","method":"event","params":{"seq":6,"type":"turn","terminal":"t3","data":{"turn":3}}}`); err != nil {
		t.Fatal(err)
	}
	if got := next(t, out); got.Stale || got.Terminals["t3"].Turn != 3 || got.Machines["box"].State != "connecting" {
		t.Fatalf("slow peer disrupted local observation: %+v", got)
	}
	answerList(t, probe, peers, `{"terminals":[]}`)
	for _, check := range []struct{ machines, snapshot string }{
		{strings.Replace(peers, remoteID, strings.Repeat("d", 32), 1), updated},
		{strings.Replace(peers, "connected", "needs_login", 1), updated},
		{peers, strings.Replace(updated, `"pid":99`, `"pid":110`, 1)},
		{peers, strings.Replace(updated, `"state":"error"`, `"state":"working"`, 1)},
		{peers, strings.Replace(updated, "east/t3", "box/t4", 1)},
		{peers, updated},
	} {
		probe = answer(t, ln, peers, "")
		if _, err := fmt.Fprintln(stream, `{"jsonrpc":"2.0","method":"heartbeat","params":{"seq":6}}`); err != nil {
			t.Fatal(err)
		}
		if got := next(t, out); got.Stale || got.Machines["box"].State != "connecting" {
			t.Fatalf("missing or mismatched records restored box: %+v", got)
		}
		answerList(t, probe, check.machines, check.snapshot)
	}
	if got := next(t, out); got.Stale || got.Machines["box"].State != "connected" || got.Terminals["box/t3"].PID != 99 || got.Terminals["t3"].Turn != 3 {
		t.Fatalf("quiet peer did not recover independently: %+v", got)
	}
}

func TestObserveMirrorCheckBacksOffOnPartialReply(t *testing.T) {
	ln, opts := observerFixture(t)
	opts.machines = 100 * time.Millisecond
	opts.maxRetry = time.Second
	out := observe(t.Context(), opts)
	answer(t, ln, strings.Replace(onePeer, "connected", "unreachable", 1), sample)
	if got := next(t, out); got.Machines["box"].State != "unreachable" {
		t.Fatal("bad fixture")
	}
	answerList(t, answer(t, ln, onePeer, ""), onePeer, `{"terminals":[]}`)
	if got := next(t, out); got.Stale || got.Machines["box"].State != "connecting" {
		t.Fatal("incomplete response revived the peer")
	}
	// Local connection checks continue while the more expensive remote
	// read backs off. A second terminal.list would write to this socket.
	probe := answer(t, ln, onePeer, "")
	if _, err := bufio.NewReader(probe).ReadByte(); err != io.EOF {
		t.Fatalf("expected a local-only machine check, got %v", err)
	}
}

func TestObserveReturningPeerIsIndependentOfSlowPeer(t *testing.T) {
	ln, opts := observerFixture(t)
	opts.machines = 100 * time.Millisecond
	opts.maxRetry = time.Second
	out := observe(t.Context(), opts)
	peers := strings.TrimSuffix(onePeer, "]") + `,{"name":"east","state":"connected","id":"cccccccccccccccccccccccccccccccc"}]`
	both := strings.TrimSuffix(sample, "]}") + `,{"address":"east/t3","state":"live","created_ms":789,"pid":100}]}`
	allDown := strings.ReplaceAll(peers, "connected", "unreachable")
	answer(t, ln, allDown, both)
	if got := next(t, out); got.Machines["box"].State != "unreachable" || got.Machines["east"].State != "unreachable" {
		t.Fatal("bad fixture")
	}
	boxOnly := strings.Replace(allDown, "unreachable", "connected", 1)
	answerList(t, answer(t, ln, boxOnly, ""), boxOnly, `{"terminals":[]}`)
	if got := next(t, out); got.Machines["box"].State != "connecting" {
		t.Fatal("box should still be waiting")
	}
	// East need not wait for box's retry delay. Its own records must be
	// enough to restore east while box is still missing.
	probe := answer(t, ln, peers, "")
	if got := next(t, out); got.Machines["east"].State != "connecting" {
		t.Fatal("east should be awaiting its first check")
	}
	answerList(t, probe, peers, `{"terminals":[{"address":"east/t3","state":"live","created_ms":789,"pid":100}]}`)
	if got := next(t, out); got.Stale || got.Machines["east"].State != "connected" || got.Machines["box"].State != "connecting" {
		t.Fatalf("incorrect peer freshness: %+v", got)
	}
}

func TestObserveEmptyMirrorDropsOfflineLocators(t *testing.T) {
	ln, opts := observerFixture(t)
	opts.machines = 50 * time.Millisecond
	out := observe(t.Context(), opts)
	stream := answer(t, ln, strings.Replace(onePeer, "connected", "unreachable", 1), sample)
	if got := next(t, out); got.Terminals["box/t3"].PID != 99 {
		t.Fatal("offline locator missing")
	}
	if _, err := fmt.Fprintln(stream, `{"jsonrpc":"2.0","method":"missed","params":{"seq":6,"terminals":[]}}`); err != nil {
		t.Fatal(err)
	}
	if got := next(t, out); got.Terminals["box/t3"].PID != 99 || got.Machines["box"].State != "unreachable" {
		t.Fatal("lost the offline locator before reconnect")
	}
	answer(t, ln, onePeer, "")
	if got := next(t, out); got.Stale || got.Machines["box"].State != "connected" || len(got.Terminals) != 0 {
		t.Fatalf("empty current mirror retained old rows: %+v", got)
	}
}

func TestObserveNoViewerBackpressure(t *testing.T) {
	ln, opts := observerFixture(t)
	out := observe(t.Context(), opts)
	c := answer(t, ln, onePeer, sample)
	// Leave the first view queued while many updates arrive. End on a
	// heartbeat so the last observation is the confirmed latest state.
	for i := 6; i <= 505; i++ {
		if _, err := fmt.Fprintf(c, `{"jsonrpc":"2.0","method":"event","params":{"seq":%d,"type":"turn","terminal":"t3","data":{"turn":%d}}}`+"\n", i, i); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := fmt.Fprintln(c, `{"jsonrpc":"2.0","method":"heartbeat","params":{"seq":505}}`); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(2 * time.Second)
	for {
		select {
		case v, ok := <-out:
			if !ok || v.Stale {
				t.Fatal("burst caused a disconnect")
			}
			if v.Terminals["t3"].Turn == 505 {
				return
			}
		case <-deadline:
			t.Fatal("slow viewer did not converge")
		}
	}
}

func TestObserveUnavailableAndPeriodicRecovery(t *testing.T) {
	ln, opts := observerFixture(t)
	opts.resync = time.Second / 10
	path := os.Getenv("HC_SOCKET")
	t.Setenv("HC_SOCKET", path+".missing")
	ctx, cancel := context.WithCancel(t.Context())
	out := observe(ctx, opts)
	if !next(t, out).Stale {
		t.Fatal("explicit unreachable endpoint should be unavailable")
	}
	cancel()
	for range out {
	}
	t.Setenv("HC_SOCKET", path)
	out = observe(t.Context(), opts)
	answer(t, ln, onePeer, sample)
	if next(t, out).Stale {
		t.Fatal("fixture never reached a fresh state")
	}
	answer(t, ln, "[]", `{"seq":8,"terminals":[]}`)
	if got := next(t, out); got.Stale || len(got.Terminals) != 0 {
		t.Fatalf("periodic snapshot did not converge: %+v", got)
	}
}

func TestReplaysDoNotExtendFreshness(t *testing.T) {
	ln, opts := observerFixture(t)
	opts.silence = 150 * time.Millisecond
	out := observe(t.Context(), opts)
	conn := answer(t, ln, onePeer, sample)
	initial := next(t, out)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.After(time.Second)
	for {
		select {
		case <-ticker.C:
			_, _ = fmt.Fprintln(conn, `{"jsonrpc":"2.0","method":"missed","params":{"seq":4,"terminals":[]}}`)
			_, _ = fmt.Fprintln(conn, `{"jsonrpc":"2.0","method":"event","params":{"type":"removed","terminal":"t3","seq":5,"data":{}}}`)
		case got := <-out:
			if !got.Stale || got.Updated != initial.Updated || got.Terminals["t3"].PID != 88 {
				t.Fatalf("replay changed observation: %+v", got)
			}
			if s := got.Stats; s.Wakeups != 0 || s.Missed != 0 || s.Duplicates == 0 {
				t.Fatalf("replays counted as liveness evidence or never seen: %+v", s)
			}
			return
		case <-deadline:
			t.Fatal("a replay kept the connection fresh")
		}
	}
}

func TestOfflineAgentSurvivesCoreRestartUntilPeerIsReconciled(t *testing.T) {
	ln, opts := observerFixture(t)
	out := observe(t.Context(), opts)
	first := answer(t, ln, onePeer, sample)
	if got := next(t, out); len(got.Terminals) != 2 {
		t.Fatal("bad fixture")
	}
	_ = first.Close()
	if !next(t, out).Stale {
		t.Fatal("Core went away")
	}
	offline := strings.Replace(onePeer, "connected", "unreachable", 1)
	const empty = `{"seq":0,"terminals":[]}`
	second := answer(t, ln, offline, empty)
	if got := next(t, out); got.Stale || len(got.Terminals) != 1 || got.Terminals["box/t3"].PID != 99 || got.Machines["box"].State != "unreachable" {
		t.Fatalf("lost the disconnected peer's last locator: %+v", got)
	}
	if _, err := fmt.Fprintln(second, `{"jsonrpc":"2.0","method":"missed","params":{"seq":4,"terminals":[]}}`); err != nil {
		t.Fatal(err)
	}
	if got := next(t, out); len(got.Terminals) != 1 || got.Terminals["box/t3"].PID != 99 {
		t.Fatalf("missed during outage lost the last locator: %+v", got)
	}
	_ = second.Close()
	if !next(t, out).Stale {
		t.Fatal("expected second disconnect")
	}
	answer(t, ln, strings.Replace(offline, remoteID, strings.Repeat("c", 32), 1), empty)
	if got := next(t, out); got.Stale || len(got.Terminals) != 0 {
		t.Fatalf("reused machine alias inherited a stale terminal: %+v", got)
	}
}

func notice(method, params string) string {
	return `{"jsonrpc":"2.0","method":"` + method + `","params":` + params + `}`
}

func send(t *testing.T, c net.Conn, line string) {
	t.Helper()
	if _, err := fmt.Fprintln(c, line); err != nil {
		t.Fatal(err)
	}
}

// until reads published views until one satisfies done.
func until(t *testing.T, out <-chan Observation, done func(Observation) bool) Observation {
	t.Helper()
	for {
		if v := next(t, out); done(v) {
			return v
		}
	}
}

func TestObserveEpoch(t *testing.T) {
	for _, tc := range []struct {
		name   string
		resync time.Duration
		drive  func(t *testing.T, ln *net.UnixListener, out <-chan Observation, conn net.Conn) []uint64
		want   []uint64 // the first view's epoch, then whatever drive observed
	}{
		{"the first subscribe is epoch 1", 0, func(*testing.T, *net.UnixListener, <-chan Observation, net.Conn) []uint64 { return nil }, []uint64{1}},
		{"a missed notification keeps the epoch", 0, func(t *testing.T, _ *net.UnixListener, out <-chan Observation, conn net.Conn) []uint64 {
			send(t, conn, notice("missed", `{"seq":9,"terminals":[]}`))
			return []uint64{until(t, out, func(v Observation) bool { return len(v.Terminals) == 0 }).Epoch}
		}, []uint64{1, 1}},
		{"a reconnect increments it and the stale republish keeps it", 0, func(t *testing.T, ln *net.UnixListener, out <-chan Observation, conn net.Conn) []uint64 {
			_ = conn.Close()
			stale := next(t, out)
			if !stale.Stale {
				t.Fatalf("closed connection stayed fresh: %+v", stale)
			}
			answer(t, ln, onePeer, sample)
			return []uint64{stale.Epoch, next(t, out).Epoch}
		}, []uint64{1, 1, 2}},
		{"a periodic resync increments it", 50 * time.Millisecond, func(t *testing.T, ln *net.UnixListener, out <-chan Observation, _ net.Conn) []uint64 {
			answer(t, ln, onePeer, sample)
			return []uint64{next(t, out).Epoch}
		}, []uint64{1, 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ln, opts := observerFixture(t)
			if tc.resync != 0 {
				opts.resync = tc.resync
			}
			out := observe(t.Context(), opts)
			conn := answer(t, ln, onePeer, sample)
			got := []uint64{next(t, out).Epoch}
			got = append(got, tc.drive(t, ln, out, conn)...)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("epochs = %v, want %v", got, tc.want)
			}
		})
	}
}

// Counters are stamped on the next published view, so every case ends with a
// heartbeat that forces one.
func TestObserveCounters(t *testing.T) {
	removed := func(seq int) string {
		return notice("event", fmt.Sprintf(`{"seq":%d,"type":"removed","terminal":"t3","data":{}}`, seq))
	}
	beat := func(seq int) string { return notice("heartbeat", fmt.Sprintf(`{"seq":%d}`, seq)) }
	missed := func(seq int) string { return notice("missed", fmt.Sprintf(`{"seq":%d,"terminals":[]}`, seq)) }
	for _, tc := range []struct {
		name      string
		lines     []string
		final     int // sequence of the closing heartbeat
		want      Stats
		terminals int
	}{
		{"events at or below the sequence are duplicates", []string{removed(5), removed(3)}, 5, Stats{Wakeups: 1, Duplicates: 2}, 2},
		{"a missed notification below the sequence is not counted", []string{missed(4)}, 5, Stats{Wakeups: 1}, 2},
		{"a missed notification at the sequence is counted", []string{missed(5)}, 5, Stats{Wakeups: 2, Missed: 1}, 0},
		{"a missed notification above the sequence is counted", []string{missed(9)}, 9, Stats{Wakeups: 2, Missed: 1}, 0},
		{"each heartbeat is one wakeup", []string{beat(5), beat(5)}, 5, Stats{Wakeups: 3}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ln, opts := observerFixture(t)
			out := observe(t.Context(), opts)
			conn := answer(t, ln, onePeer, sample)
			next(t, out)
			for _, line := range append(tc.lines, beat(tc.final)) {
				send(t, conn, line)
			}
			got := until(t, out, func(v Observation) bool { return v.Stats.Wakeups >= tc.want.Wakeups })
			s := got.Stats
			if s.Wakeups != tc.want.Wakeups || s.Duplicates != tc.want.Duplicates || s.Missed != tc.want.Missed || len(got.Terminals) != tc.terminals {
				t.Fatalf("stats = %+v with %d terminals, want %+v with %d", s, len(got.Terminals), tc.want, tc.terminals)
			}
			if tc.terminals == 2 && got.Terminals["t3"].PID != 88 {
				t.Fatalf("a replay changed the terminals: %+v", got.Terminals)
			}
		})
	}
}

func TestObserveFailedConnectionConverges(t *testing.T) {
	ln, opts := observerFixture(t)
	out := observe(t.Context(), opts)
	first := answer(t, ln, onePeer, sample)
	if v := next(t, out); v.Stats.Reconnects != 0 || v.Epoch != 1 {
		t.Fatalf("initial view = %+v", v.Stats)
	}
	_ = first.Close()
	if !next(t, out).Stale {
		t.Fatal("closed connection stayed fresh")
	}
	// Core accepts and answers the probe calls, then drops before subscribing.
	_ = answer(t, ln, onePeer, "").Close()
	answer(t, ln, onePeer, sample)
	got := until(t, out, func(v Observation) bool { return !v.Stale })
	if s := got.Stats; s.Reconnects != 2 || s.SnapshotRequests != 3 || s.Converge <= 0 || got.Epoch != 2 || len(got.Terminals) != 2 {
		t.Fatalf("no convergence after the failed connection: epoch=%d %+v", got.Epoch, s)
	}
}

// One subscription serves every read. Anything else on the wire, or a second
// connection while the interval is stable, would be a per-consumer cost.
func TestObserveSingleSubscriptionServesReads(t *testing.T) {
	ln, opts := observerFixture(t)
	out := observe(t.Context(), opts)
	conn := answer(t, ln, onePeer, sample)
	var wg sync.WaitGroup
	wg.Add(1)
	t.Cleanup(func() { _ = conn.Close(); wg.Wait() })
	go func() {
		defer wg.Done()
		rd := json.NewDecoder(conn)
		for {
			var req struct{ Method string }
			if rd.Decode(&req) != nil {
				return
			}
			switch req.Method {
			case "hello", "machine.list", "events.subscribe", "terminal.list":
			default:
				t.Errorf("unexpected method %q", req.Method)
			}
		}
	}()
	got := next(t, out)
	const reads = 10
	for range reads {
		send(t, conn, notice("heartbeat", `{"seq":5}`))
		got = next(t, out)
	}
	if err := ln.SetDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if extra, err := ln.Accept(); err == nil {
		_ = extra.Close()
		t.Error("a second connection was opened")
	} else if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Error(err)
	}
	if s := got.Stats; s.SnapshotRequests != 1 || s.MachineLists != 1 || s.TerminalLists != 0 || s.Reconnects != 0 || s.Wakeups != reads || got.Epoch != 1 {
		t.Fatalf("stats after %d reads = %+v epoch=%d", reads, s, got.Epoch)
	}
}

func TestObserveCostComparison(t *testing.T) {
	ln, opts := observerFixture(t)
	opts.flush = 100 * time.Millisecond
	out := observe(t.Context(), opts)
	conn := answer(t, ln, onePeer, sample)
	view := next(t, out)
	t.Logf("start: epoch=%d %+v", view.Epoch, view.Stats)
	// check logs a phase and asserts what it added since the previous one.
	check := func(phase string, got Observation, snapshots, reconnects uint64) {
		t.Helper()
		t.Logf("%s: epoch=%d %+v", phase, got.Epoch, got.Stats)
		if s, r := got.Stats.SnapshotRequests-view.Stats.SnapshotRequests, got.Stats.Reconnects-view.Stats.Reconnects; s != snapshots || r != reconnects {
			t.Fatalf("%s added %d snapshot requests and %d reconnects, want %d and %d", phase, s, r, snapshots, reconnects)
		}
		view = got
	}

	select {
	case v := <-out:
		t.Fatalf("an idle stream published %+v", v.Stats)
	case <-time.After(150 * time.Millisecond):
	}
	send(t, conn, notice("heartbeat", `{"seq":5}`))
	check("idle", next(t, out), 0, 0)

	const events = 50
	for i := 6; i < 6+events; i++ {
		send(t, conn, notice("event", fmt.Sprintf(`{"seq":%d,"type":"turn","terminal":"t3","data":{"turn":%d}}`, i, i)))
	}
	views := 0
	burst := until(t, out, func(v Observation) bool { views++; return v.Terminals["t3"].Turn == 5+events })
	if views >= events || burst.Stats.Wakeups-view.Stats.Wakeups != events {
		t.Fatalf("burst of %d events published %d views and %d wakeups", events, views, burst.Stats.Wakeups-view.Stats.Wakeups)
	}
	check("burst", burst, 0, 0)

	send(t, conn, notice("event", `{"seq":99,"type":"turn","terminal":"t3","data":{"turn":99}}`))
	if !next(t, out).Stale {
		t.Fatal("a sequence gap stayed fresh")
	}
	// No peers from here on: a returning peer would add a mirror check.
	conn = answer(t, ln, "[]", sample)
	dropped := next(t, out)
	if dropped.Terminals["t3"].Turn != 2 {
		t.Fatalf("snapshot did not replace the terminals: %+v", dropped.Terminals["t3"])
	}
	check("dropped event", dropped, 1, 1)

	_ = conn.Close()
	if !next(t, out).Stale {
		t.Fatal("a closed connection stayed fresh")
	}
	conn = answer(t, ln, "[]", sample)
	check("reconnect", next(t, out), 1, 1)

	_ = conn.Close()
	if !next(t, out).Stale {
		t.Fatal("a closed connection stayed fresh")
	}
	conn = answer(t, ln, "[]", `{"seq":0,"terminals":[]}`)
	restarted := next(t, out)
	check("restart with a sequence reset", restarted, 1, 1)
	send(t, conn, notice("heartbeat", `{"seq":0}`))
	if after := next(t, out); after.Stale || len(after.Terminals) != 0 || after.Epoch != restarted.Epoch {
		t.Fatalf("the reset sequence was not accepted: %+v", after)
	}
}

// A consumer that reads nothing never blocks the observer or sees a partial
// state: one slot holds the latest complete view, and each periodic resync
// costs exactly one snapshot request.
func TestObserveSlowConsumerPeriodicResync(t *testing.T) {
	ln, opts := observerFixture(t)
	opts.resync = 40 * time.Millisecond
	out := observe(t.Context(), opts)
	snapshot := func(i int) string {
		return fmt.Sprintf(`{"seq":%d,"terminals":[{"address":"t1","state":"live","created_ms":22,"pid":%d}]}`, i, 100+i)
	}
	const served = 4
	answer(t, ln, "[]", snapshot(1))
	paused := time.Now()
	for i := 2; i <= served; i++ {
		answer(t, ln, "[]", snapshot(i))
	}
	if elapsed := time.Since(paused); elapsed < 3*opts.resync {
		t.Fatalf("the consumer paused %v, want at least 3 resync intervals", elapsed)
	}
	// Core stops answering at hello, so nothing newer than snapshot 4 exists.
	if err := ln.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	stuck, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stuck.Close() })
	var req struct{ Method string }
	if err := json.NewDecoder(stuck).Decode(&req); err != nil || req.Method != "hello" {
		t.Fatalf("expected a hello request, got %q (%v)", req.Method, err)
	}
	if cap(out) != 1 || len(out) != 1 {
		t.Fatalf("buffered %d of %d views, want exactly one slot in use", len(out), cap(out))
	}
	got := next(t, out)
	if got.Stale || got.Terminals["t1"].PID != 100+served || got.Epoch != served || got.Stats.SnapshotRequests != served {
		t.Fatalf("first read after the pause = epoch %d, %+v, %+v", got.Epoch, got.Stats, got.Terminals)
	}
}

func TestObserveLimitedMachineAndTerminalDecoding(t *testing.T) {
	// A million tiny JSON objects fit under the byte limit. Reject the
	// collection at its element bound without allocating every record.
	for _, limit := range []int{1024, maxTerminals} {
		raw := []byte("[" + strings.Repeat("{},", limit) + "{}]")
		seen := 0
		ok := decodeList(raw, limit, func(row ObservedTerminal) bool {
			seen++
			return true
		})
		if ok || seen != limit {
			t.Fatalf("limit %d: accepted=%t saw %d", limit, ok, seen)
		}
	}
}
