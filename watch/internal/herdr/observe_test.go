package herdr

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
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
