package herdr

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"os"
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
		o := observer{settings: opts, out: out}
		delay := opts.retry
		for ctx.Err() == nil {
			path := Endpoint()
			connected, renew := o.session(ctx, path)
			if ctx.Err() != nil {
				return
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

type observer struct {
	settings
	out  chan Observation
	last Observation
}

func (o *observer) publish(v Observation) {
	v.Terminals = maps.Clone(v.Terminals)
	o.last = v
	select {
	case <-o.out:
	default:
	}
	o.out <- v // single producer, one buffered slot
}

func socketExists(path string) bool {
	st, err := os.Lstat(path)
	return err == nil && st.Mode()&os.ModeSocket != 0 && owned(st)
}

type connection struct {
	net.Conn
	lines *bufio.Scanner
	stop  func() bool
}

// connect never auto-starts a server, opens an SSH connection or attaches a
// viewer. Only the user's local Unix socket receives requests.
func (o *observer) connect(ctx context.Context, path string) (*connection, map[string]Machine) {
	if !socketExists(path) {
		return nil, nil
	}
	d := net.Dialer{Timeout: o.timeout}
	conn, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, nil
	}
	c := &connection{Conn: conn, lines: bufio.NewScanner(conn)}
	c.lines.Buffer(make([]byte, 4096), maxLine)
	c.stop = context.AfterFunc(ctx, func() { _ = conn.Close() })
	var hello struct {
		Generation int
		Core       struct{ ID string }
	}
	var peers struct{ Machines json.RawMessage }
	if conn.SetDeadline(time.Now().Add(o.timeout)) != nil ||
		!c.call(1, "hello", `{"generation":1}`, &hello) || hello.Generation != 1 || !digest.MatchString(hello.Core.ID) ||
		!c.call(2, "machine.list", "{}", &peers) {
		c.close()
		return nil, nil
	}
	machines := map[string]Machine{"": {ID: hello.Core.ID, State: "connected"}}
	ids := map[string]bool{hello.Core.ID: true}
	if !decodeList(peers.Machines, 1024, func(m Machine) bool {
		if !aliasPattern.MatchString(m.Name) || terminalID.MatchString(m.Name) || !digest.MatchString(m.ID) || ids[m.ID] || machines[m.Name].ID != "" {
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
		c.close()
		return nil, nil
	}
	return c, machines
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
	return c.lines.Scan() && json.Unmarshal(c.lines.Bytes(), m) == nil && m.JSONRPC == "2.0" && m.Error == nil
}

func (c *connection) call(id int, method, params string, result any) bool {
	// All requests are constants. No machine or terminal value is sent.
	if _, err := fmt.Fprintf(c.Conn, `{"jsonrpc":"2.0","id":%d,"method":"%s","params":%s}`+"\n", id, method, params); err != nil {
		return false
	}
	var m message
	return c.read(&m) && m.ID != nil && *m.ID == id && m.Method == "" && json.Unmarshal(m.Result, result) == nil
}

func (c *connection) notifications(ctx context.Context) <-chan message {
	ch := make(chan message)
	go func() {
		defer close(ch)
		for {
			var m message
			if !c.read(&m) || m.ID != nil || m.Method == "" {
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
	c, machines := o.connect(ctx, path)
	if c == nil {
		return false, false
	}
	defer c.close()
	var raw json.RawMessage
	v := Observation{Endpoint: path, Machines: machines}
	if !c.call(3, "events.subscribe", "{}", &raw) || !v.replace(raw) || c.SetDeadline(time.Time{}) != nil {
		return false, false
	}
	v.retainOffline(o.last)
	v.Updated = time.Now().UTC()
	o.publish(v)
	events := c.notifications(ctx)
	check := time.NewTicker(o.machines)
	defer check.Stop()
	resync := time.NewTimer(o.resync)
	defer resync.Stop()
	timeout := time.NewTimer(o.silence)
	defer timeout.Stop()
	var flush <-chan time.Time
	// A connected line precedes its mirror. An unfiltered Core subscription
	// receives a missed snapshot when that mirror has been replaced.
	mirrorReplaced := false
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
		case <-check.C:
			// Link changes have no terminal event. machine.list reads
			// Core's local connection table without asking the peers.
			if time.Since(last) > o.silence {
				return true, false
			}
			probe, current := o.connect(ctx, path)
			if probe == nil {
				return true, false
			}
			probe.close()
			reconciled := mirrorReplaced
			mirrorReplaced = false
			for name, m := range current {
				old := v.Machines[name]
				if old.ID != m.ID {
					return true, true
				}
				if m.State == "connected" && old.State != "connected" {
					if reconciled {
						// Replace any offline locators, including for peers
						// whose new snapshot was completely empty.
						return true, true
					}
					m.State = "connecting"
					current[name] = m
				}
			}
			if len(current) != len(v.Machines) {
				return true, true
			}
			if maps.Equal(v.Machines, current) {
				continue
			}
			v.Machines = current
			o.publish(v)
		case event, open := <-events:
			now := time.Now().UTC() // Wall time also advances during suspend.
			if !open || now.Sub(last) > o.silence {
				return true, false
			}
			before := v
			changed, ok := v.apply(event.Method, event.Params)
			if !ok {
				return true, false
			}
			if !changed && v.seq == before.seq {
				continue // replays are not liveness evidence
			}
			if event.Method == "missed" {
				mirrorReplaced = true
				v.retainOffline(before)
			}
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
