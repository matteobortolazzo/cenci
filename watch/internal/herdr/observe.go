package herdr

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"os"
	"reflect"
	"strings"
	"syscall"
	"time"
)

// Plain JSON-RPC is newline delimited. Subscribe includes retained terminals
// and their command metadata, so its reply can be much larger than a probe.
// Decode only the display fields, with a bound even on a partial line.
const maxLine = 8 << 20

// StaleAfter bounds the age of both the live stream and cached views.
// Core normally sends a heartbeat every 15 seconds when quiet.
const StaleAfter = 35 * time.Second

type settings struct {
	retry, maxRetry, timeout, silence, machines, resync, flush time.Duration
}

func defaults() settings {
	return settings{
		retry: time.Second, maxRetry: 30 * time.Second, timeout: 2 * time.Second,
		silence:  StaleAfter,
		machines: 5 * time.Second, resync: 5 * time.Minute, flush: 50 * time.Millisecond,
	}
}

// Observe shares one unfiltered event subscription across all views of the
// daemon. A slow reader gets the latest complete state, never a partial delta.
// The channel closes on cancellation. A host without Core stays silent.
func Observe(ctx context.Context) <-chan Observation {
	return observe(ctx, defaults())
}

func observe(ctx context.Context, opts settings) <-chan Observation {
	out := make(chan Observation, 1)
	go func() {
		defer close(out)
		o := observer{settings: opts, out: out, lostAt: time.Now()}
		delay := opts.retry
		for ctx.Err() == nil {
			path := Endpoint()
			connected, renew := o.session(ctx, path)
			if ctx.Err() != nil {
				return
			}
			if connected {
				o.lostAt = time.Now()
			}
			if renew {
				delay = opts.retry
				continue
			}
			// Suppress the integration until there is evidence of Core on
			// this machine. Once connected, an outage must remain visible.
			if !o.last.Stale && (!o.last.Updated.IsZero() || os.Getenv("HC_SOCKET") != "" || socketExists(path)) {
				o.last.Stale = true
				o.publish(o.last)
			}
			if connected {
				delay = opts.retry
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
			}
			delay = min(2*delay, opts.maxRetry)
		}
	}()
	return out
}

// observer's counters belong to its one goroutine. A new session starts a new
// Observation, so they live here and publish stamps them onto each view.
type observer struct {
	settings
	out    chan Observation
	last   Observation
	epoch  uint64
	stats  Stats
	dialed bool      // a subscription dial has happened
	lostAt time.Time // observer start, then the end of the last connected session
}

func (o *observer) publish(v Observation) {
	v.Epoch, v.Stats = o.epoch, o.stats // a stale republish keeps the epoch
	v.Terminals = maps.Clone(v.Terminals)
	// Keep last-known locators out of the stream's real mirror. An empty
	// replacement must stay empty when its machine comes back online.
	v.retainOffline(o.last)
	o.last = v
	select {
	case <-o.out:
	default:
	}
	o.out <- v // single producer, one buffered slot
}

func socketExists(path string) bool {
	return classifySocket(path, uint32(os.Getuid())) == socketOurs
}

type connection struct {
	net.Conn
	lines *bufio.Scanner
	stop  func() bool
	// version is the raw `version` of the hello reply. It stays raw so that only
	// CheckCore judges it and an odd value never breaks another caller.
	version json.RawMessage
}

// dialCore never auto-starts a server, opens an SSH connection or attaches a
// viewer. Only the user's local Unix socket receives requests.
func dialCore(ctx context.Context, path string, timeout time.Duration) (*connection, string) {
	c, id, _ := dialHello(ctx, path, timeout)
	return c, id
}

// dialHello is dialCore that also tells "nobody is listening" (absent: nothing at
// the path, or the connection is refused) from a socket that gives no usable
// answer.
func dialHello(ctx context.Context, path string, timeout time.Duration) (c *connection, id string, absent bool) {
	if class := classifySocket(path, uint32(os.Getuid())); class != socketOurs {
		return nil, "", class == socketMissing
	}
	d := net.Dialer{Timeout: timeout}
	conn, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, "", errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, fs.ErrNotExist)
	}
	c = &connection{Conn: conn, lines: bufio.NewScanner(conn)}
	c.lines.Buffer(make([]byte, 4096), maxLine)
	c.stop = context.AfterFunc(ctx, func() { _ = conn.Close() })
	var hello struct {
		Generation int
		Core       struct{ ID string }
		Version    json.RawMessage
	}
	if conn.SetDeadline(time.Now().Add(timeout)) != nil ||
		!c.call(1, "hello", `{"generation":1}`, &hello) || hello.Generation != 1 || !digest.MatchString(hello.Core.ID) {
		c.close()
		return nil, "", false
	}
	c.version = hello.Version
	return c, hello.Core.ID, false
}

func (o *observer) connect(ctx context.Context, path string) (*connection, map[string]Machine) {
	c, local := dialCore(ctx, path, o.timeout)
	if c == nil {
		return nil, nil
	}
	var peers struct{ Machines json.RawMessage }
	if !o.listMachines(c, &peers) {
		c.close()
		return nil, nil
	}
	machines := decodeMachines(peers.Machines, local)
	if machines == nil {
		c.close()
		return nil, nil
	}
	return c, machines
}

func (o *observer) listMachines(c *connection, peers any) bool {
	o.stats.MachineLists++
	return c.call(2, "machine.list", "{}", peers)
}

func decodeMachines(raw []byte, local string) map[string]Machine {
	machines := map[string]Machine{"": {ID: local, State: "connected"}}
	ids := map[string]bool{local: true}
	if !decodeList(raw, 1024, func(m Machine) bool {
		if !aliasPattern.MatchString(m.Name) || idShaped.MatchString(m.Name) || !digest.MatchString(m.ID) || ids[m.ID] || machines[m.Name].ID != "" {
			return false
		}
		switch m.State {
		case "connected", "connecting", "needs_login", "needs_update", "unreachable":
		default:
			m.State = "unknown"
		}
		ids[m.ID] = true
		machines[m.Name] = m
		return true
	}) {
		return nil
	}
	return machines
}

// A connected line can still have its pre-outage mirror. Neither a new
// subscription nor a missed snapshot tells us which peer was refreshed.
// Only peers with rows that could become current need confirmation.
func (v *Observation) holdReturning(previous Observation) map[string]Machine {
	if previous.Machines[""].ID != v.Machines[""].ID {
		return nil
	}
	pending := make(map[string]Machine)
	for address, row := range v.Terminals {
		name, _, remote := strings.Cut(address, "/")
		m, old := v.Machines[name], previous.Machines[name]
		if remote && row.State != "finished" && m.State == "connected" && m.ID == old.ID && (old.State != "connected" || previous.Stale) {
			pending[name] = m
			m.State = "connecting"
			v.Machines[name] = m
		}
	}
	return pending
}

// terminal.list asks over Core's existing links. Run one bounded request
// off the event reader on the machine probe's connection. Core waits up
// to three seconds for slow peers and can omit them from a successful reply.
func (c *connection) checkMirrors(local string, pending map[string]Machine) <-chan Observation {
	out := make(chan Observation, 1)
	go func() {
		defer close(out)
		defer c.close()
		var reply struct{ Machines, Terminals json.RawMessage }
		fresh := Observation{Machines: pending}
		if c.SetDeadline(time.Now().Add(4*time.Second)) != nil ||
			!c.call(3, "terminal.list", `{"all":true}`, &reply) || !fresh.decodeTerminals(reply.Terminals) {
			return
		}
		machines := decodeMachines(reply.Machines, local)
		for name, m := range pending {
			if machines[name] != m {
				delete(pending, name)
			}
		}
		out <- fresh
	}()
	return out
}

// A list never overwrites stream data. A quiet peer can return with
// identical rows, but every row must agree, including foreground and helpers.
func (v *Observation) confirmMirrors(fresh Observation) bool {
	for address, row := range v.Terminals {
		name, _, remote := strings.Cut(address, "/")
		if !remote || fresh.Machines[name].ID == "" {
			continue
		}
		if !reflect.DeepEqual(row, fresh.Terminals[address]) {
			delete(fresh.Machines, name)
		}
		delete(fresh.Terminals, address)
	}
	// Any remaining peer row is still missing from the stream.
	for address := range fresh.Terminals {
		if name, _, remote := strings.Cut(address, "/"); remote {
			delete(fresh.Machines, name)
		}
	}
	if len(fresh.Machines) == 0 {
		return false
	}
	v.Machines = maps.Clone(v.Machines)
	maps.Copy(v.Machines, fresh.Machines)
	return true
}

func (c *connection) close() {
	c.stop()
	_ = c.Close()
}

type message struct {
	JSONRPC               string
	ID                    *int
	Method                string
	Result, Error, Params json.RawMessage
}

func (c *connection) read(m *message) bool {
	return c.lines.Scan() && json.Unmarshal(c.lines.Bytes(), m) == nil && m.JSONRPC == "2.0"
}

// exchange returns the reply envelope so a writer can distinguish a version
// conflict from a transport failure. Methods are constants, params are JSON.
func (c *connection) exchange(id int, method, params string) (message, bool) {
	var m message
	if _, err := fmt.Fprintf(c.Conn, `{"jsonrpc":"2.0","id":%d,"method":"%s","params":%s}`+"\n", id, method, params); err != nil {
		return m, false
	}
	ok := c.read(&m) && m.ID != nil && *m.ID == id && m.Method == ""
	return m, ok
}

func (c *connection) call(id int, method, params string, result any) bool {
	m, ok := c.exchange(id, method, params)
	return ok && m.Error == nil && json.Unmarshal(m.Result, result) == nil
}

func (c *connection) notifications(ctx context.Context) <-chan message {
	ch := make(chan message)
	go func() {
		defer close(ch)
		for {
			var m message
			if !c.read(&m) || m.Error != nil || m.ID != nil || m.Method == "" {
				return
			}
			select {
			case <-ctx.Done():
				return
			case ch <- m:
			}
		}
	}()
	return ch
}

// session returns whether a snapshot was received and whether to renew
// immediately. Normal renewal closes the prior subscription first. A failed
// renewal marks the old observation stale and follows the same backoff path.
func (o *observer) session(parent context.Context, path string) (connected, renew bool) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	if socketExists(path) {
		if o.dialed {
			o.stats.Reconnects++
		}
		o.dialed = true
	}
	c, machines := o.connect(ctx, path)
	if c == nil {
		return false, false
	}
	defer c.close()
	var raw json.RawMessage
	v := Observation{Endpoint: path, Machines: machines}
	o.stats.SnapshotRequests++
	if !c.call(3, "events.subscribe", "{}", &raw) || !v.replace(raw) || c.SetDeadline(time.Time{}) != nil {
		return false, false
	}
	o.epoch++
	pending := v.holdReturning(o.last)
	v.carry(o.last.Terminals)
	v.Updated = time.Now().UTC()
	o.stats.Converge = time.Since(o.lostAt)
	o.publish(v)
	events := c.notifications(ctx)
	check := time.NewTimer(o.machines)
	defer check.Stop()
	if len(pending) > 0 {
		check.Reset(0)
	}
	resync := time.NewTimer(o.resync)
	defer resync.Stop()
	timeout := time.NewTimer(o.silence)
	defer timeout.Stop()
	var flush <-chan time.Time
	var mirrors <-chan Observation
	var nextList time.Time
	var delay time.Duration
	last := v.Updated
	for {
		select {
		case <-ctx.Done():
			return true, false
		case <-timeout.C:
			return true, false
		case <-resync.C:
			return true, true
		case <-flush:
			if time.Since(last) > o.silence {
				return true, false
			}
			flush = nil
			o.publish(v)
		case fresh, ok := <-mirrors:
			mirrors = nil
			if time.Since(last) > o.silence {
				return true, false
			}
			if ok && v.confirmMirrors(fresh) {
				o.publish(v)
			}
		case <-check.C:
			check.Reset(o.machines)
			// Link changes have no terminal event. machine.list reads
			// Core's local connection table without asking the peers.
			if time.Since(last) > o.silence {
				return true, false
			}
			if mirrors != nil {
				continue
			}
			probe, current := o.connect(ctx, path)
			if probe == nil {
				return true, false
			}
			if !maps.EqualFunc(current, v.Machines, func(a, b Machine) bool { return a.ID == b.ID }) {
				probe.close()
				return true, true
			}
			before := v
			v.Machines = current
			returning := v.holdReturning(before)
			// A newly returning peer gets its own first check, even
			// while a different peer has been slow to answer.
			for name := range returning {
				if _, waited := pending[name]; !waited {
					nextList, delay = time.Time{}, 0
					break
				}
			}
			pending = returning
			if len(pending) > 0 && !time.Now().Before(nextList) {
				o.stats.TerminalLists++
				mirrors = probe.checkMirrors(current[""].ID, maps.Clone(pending))
				delay = min(o.maxRetry, 2*max(o.machines, delay))
				nextList = time.Now().Add(delay)
			} else {
				probe.close()
			}
			if maps.Equal(before.Machines, current) {
				continue
			}
			o.publish(v)
		case event, open := <-events:
			now := time.Now().UTC() // Wall time also advances during suspend.
			if !open || now.Sub(last) > o.silence {
				return true, false
			}
			before := v.seq
			changed, ok := v.apply(event.Method, event.Params)
			if !ok {
				return true, false
			}
			if !changed && v.seq == before {
				if event.Method == "event" {
					o.stats.Duplicates++
				}
				continue // replays are not liveness evidence
			}
			if event.Method == "missed" {
				o.stats.Missed++ // a missed below the sequence was a replay
			}
			o.stats.Wakeups++
			last = now
			timeout.Reset(o.silence)
			if changed || now.Sub(v.Updated) >= 15*time.Second {
				v.Updated = now
				if flush == nil {
					flush = time.After(o.flush)
				}
			}
		}
	}
}
