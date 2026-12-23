package run

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// A desktop-adopted tab from the herdr-app layout. A neighbor on either side
// makes a rename that moves the tab visible. Unknown data must survive intact.
const tabLayout = `{"future":9007199254740993,"spaces":[{"id":"s3","folder":"/repo","tabs":[
	{"id":"before","name":"Keep me","root":{"children":[]}},
	{"id":"adopt:tb:t1a2","name":"","root":{"type":"row","id":"adopt:tb:t1a2","children":[
		{"id":"adopt:p:t1a2","type":"block","content":{"terminal":"t1a2"}}]}},
	{"id":"after","name":"Notes","root":{"children":[]}}]},
	{"id":"other","tabs":[]}]}`

// Serve the layout side of Core on a private socket. The real run path still
// launches through the herdr-core CLI fixture, including reservation and receipt.
type tabCore struct {
	label, layout                   string
	delay, conflict, rename, reject bool
	reads, writes                   int
}

func (c *tabCore) serve(t *testing.T) func() {
	t.Helper()
	// t.TempDir includes the full subtest name, which can exceed the Unix
	// socket path limit under macOS's per-user temporary directory.
	dir, err := os.MkdirTemp("", "hc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "hc")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HC_SOCKET", path)
	t.Setenv("HC_TERMINAL_SOCKET", path)
	t.Setenv("HC_TERMINAL_ID", spaceCaller)
	t.Setenv("CENCI_SANDBOX", "")
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := ln.Accept()
		if err != nil {
			return // launch paths that never open the layout
		}
		defer func() { _ = conn.Close() }()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		dec, enc := json.NewDecoder(conn), json.NewEncoder(conn)
		version := 31
		for {
			var req struct {
				ID     int
				Method string
				Params struct {
					Name, Terminal string
					Version        int
					Value          json.RawMessage
				}
			}
			if dec.Decode(&req) != nil {
				return
			}
			reply := map[string]any{"jsonrpc": "2.0", "id": req.ID}
			switch req.Method {
			case "hello":
				reply["result"] = map[string]any{"generation": 1, "core": map[string]string{"id": strings.Repeat("a", 32)}}
			case "terminal.get":
				if req.Params.Terminal != "t1a2" {
					t.Errorf("looked up unrelated terminal %q", req.Params.Terminal)
				}
				reply["result"] = map[string]any{"address": "t1a2", "state": "live", "title": "Agent progress", "labels": map[string]string{"herdr.space": "s3", "cenci": c.label}}
			case "doc.get":
				c.reads++
				if req.Params.Name != "herdr-app" {
					t.Errorf("unexpected document %q", req.Params.Name)
				}
				switch {
				case c.delay && c.reads == 1:
					reply["result"] = map[string]any{"version": 0, "value": nil}
				case c.delay && c.reads == 2:
					reply["result"] = map[string]any{"version": version, "value": json.RawMessage(`{"spaces":[{"id":"s3","tabs":[]}]}`)}
				default:
					reply["result"] = map[string]any{"version": version, "value": json.RawMessage(c.layout)}
				}
			case "doc.set":
				c.writes++
				if req.Params.Name != "herdr-app" || req.Params.Version != version {
					t.Errorf("unexpected write to %q at version %d, want herdr-app at %d", req.Params.Name, req.Params.Version, version)
					return
				}
				version++
				if c.reject {
					reply["error"] = map[string]any{"code": -32000, "message": "private session detail"}
				} else if c.conflict && c.writes == 1 {
					c.layout = strings.Replace(c.layout, "Notes", "Concurrent edit", 1)
					if c.rename {
						c.layout = strings.Replace(c.layout, `"name":""`, `"name":"My work"`, 1)
					}
					reply["error"] = map[string]any{"code": -32000, "message": "stale", "data": map[string]string{"kind": "conflict"}}
				} else {
					c.layout = string(req.Params.Value)
					reply["result"] = map[string]int{"version": version}
				}
			default:
				t.Errorf("unexpected Core request %q", req.Method)
				return
			}
			if enc.Encode(reply) != nil {
				return
			}
		}
	}()
	stop := func() { _ = ln.Close(); <-done }
	t.Cleanup(stop)
	return stop
}

func checkTabLayout(t *testing.T, got, want string) {
	t.Helper()
	decode := func(s string) any {
		d := json.NewDecoder(strings.NewReader(s))
		d.UseNumber()
		var v any
		if err := d.Decode(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if !reflect.DeepEqual(decode(got), decode(want)) {
		t.Errorf("saved layout = %s, want %s", got, want)
	}
}

func TestHerdrTicketTab(t *testing.T) {
	for _, tc := range []struct {
		workflow, label, want string
	}{
		{"implement", "42-implement-d782c874", "42-implement"},
		{"refine", "42-refine-d782c874", "42-refine"},
		{"address-review", "42-address-review", "42-address-review"},
	} {
		t.Run(tc.workflow, func(t *testing.T) {
			h := newSpaceWorld(t, replyTail(t, labelsReply(map[string]string{"herdr.space": "s3"})))
			c := tabCore{label: tc.label, layout: tabLayout, delay: true, conflict: true}
			stop := c.serve(t)
			res, err := h.run(func(o *Opts) {
				o.Workflow, o.RemoteControl = tc.workflow, tc.workflow == "refine"
				if tc.workflow == "address-review" {
					o.Ticket, o.WindowTicket = ".plans/review.md", "#42 review details"
				}
			})
			stop()
			warn := ""
			if tc.workflow == "refine" {
				warn = "remote-control: requested as \"acme/widgets #42\" (not a confirmed mobile connection)\n"
			}
			if err != nil || h.out.String() != "t1a2\n" || h.warn.String() != warn {
				t.Fatalf("run = %v, output %q, warnings %q", err, h.out.String(), h.warn.String())
			}
			if tc.workflow != "address-review" && res.Terminal.Name != tc.label {
				t.Fatalf("Core name = %q, want %q", res.Terminal.Name, tc.label)
			}
			want := strings.Replace(tabLayout, "Notes", "Concurrent edit", 1)
			want = strings.Replace(want, `"name":""`, fmt.Sprintf(`"name":%q`, tc.want), 1)
			checkTabLayout(t, c.layout, want)
		})
	}
}

func TestHerdrTabBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, layout string
		change       func(*testing.T, *Opts)
		skip         bool
	}{
		{"user name", strings.Replace(tabLayout, `"name":""`, `"name":"My work"`, 1), nil, false},
		{"different terminal", strings.Replace(tabLayout, `"terminal":"t1a2"`, `"terminal":"t5"`, 1), nil, false},
		{"split", strings.Replace(tabLayout, `"children":[`+"\n", `"children":[{"content":{"terminal":"t3"}},`, 1), nil, false},
		{"moved", strings.Replace(tabLayout, `"id":"s3"`, `"id":"s4"`, 1), nil, false},
		{"nested pane", strings.Replace(tabLayout, `"type":"block"`, `"type":"column"`, 1), nil, false},
		{"different socket", tabLayout, func(t *testing.T, _ *Opts) { t.Setenv("HC_SOCKET", "/other.sock") }, true},
		{"sandbox", tabLayout, func(t *testing.T, _ *Opts) { t.Setenv("CENCI_SANDBOX", "1") }, true},
		{"free text", tabLayout, func(_ *testing.T, o *Opts) { o.Ticket = "investigate delays"; o.Slug = "42-refine" }, true},
		{"dry run", tabLayout, func(_ *testing.T, o *Opts) { o.DryRun = true }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newSpaceWorld(t, replyTail(t, labelsReply(map[string]string{"herdr.space": "s3"})))
			c := tabCore{label: "42-address-review", layout: tc.layout}
			stop := c.serve(t)
			_, err := h.run(func(o *Opts) {
				plainLaunch(o)
				if tc.change != nil {
					tc.change(t, o)
				}
			})
			stop()
			if err != nil || c.writes != 0 || (tc.skip && c.reads != 0) || (!tc.skip && c.reads == 0) {
				t.Fatalf("run = %v, reads=%d writes=%d", err, c.reads, c.writes)
			}
		})
	}
}

func TestHerdrTabConcurrentRename(t *testing.T) {
	h := newSpaceWorld(t, replyTail(t, labelsReply(map[string]string{"herdr.space": "s3"})))
	c := tabCore{label: "42-address-review", layout: tabLayout, conflict: true, rename: true}
	stop := c.serve(t)
	_, err := h.run(plainLaunch)
	stop()
	if err != nil || c.writes != 1 || c.reads != 2 || !strings.Contains(c.layout, `"name":"My work"`) || h.warn.Len() != 0 {
		t.Fatalf("run = %v, reads=%d writes=%d, layout=%s, warning=%q", err, c.reads, c.writes, c.layout, h.warn.String())
	}
}

func TestHerdrTabFailurePreservesLaunch(t *testing.T) {
	for _, tc := range []struct {
		name, label string
		writes      int
	}{
		{"different launch", "99-implement", 0},
		{"write refused", "42-address-review", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newSpaceWorld(t, replyTail(t, labelsReply(map[string]string{"herdr.space": "s3"})))
			c := tabCore{label: tc.label, layout: tabLayout, reject: true}
			stop := c.serve(t)
			_, err := h.run(plainLaunch)
			stop()
			if err != nil || c.writes != tc.writes || h.out.String() != "t1a2\n" ||
				h.warn.String() != "Herdr terminal t1a2 launched, but its tab could not be named\n" {
				t.Fatalf("run = %v, writes=%d, output=%q, warning=%q", err, c.writes, h.out.String(), h.warn.String())
			}
		})
	}
}

func TestHerdrTabAdoptionTimeout(t *testing.T) {
	h := newSpaceWorld(t, replyTail(t, labelsReply(map[string]string{"herdr.space": "s3"})))
	c := tabCore{label: rcHerdrRefineTerminal, layout: `{"spaces":[{"id":"s3","tabs":[]}]}`}
	stop := c.serve(t)
	start := time.Now()
	res, err := h.run(func(o *Opts) { o.RemoteControl = false })
	elapsed := time.Since(start)
	stop()
	if err != nil || c.reads < 2 || c.writes != 0 || elapsed > 4*time.Second {
		t.Fatalf("run = %v after %v, reads=%d writes=%d", err, elapsed, c.reads, c.writes)
	}
	requireState(t, res, StateLaunched)
	if res.Terminal.Address != "t1a2" || h.out.String() != "t1a2\n" ||
		h.warn.String() != "Herdr terminal t1a2 launched, but its tab could not be named\n" {
		t.Fatalf("address=%q, output=%q, warning=%q", res.Terminal.Address, h.out.String(), h.warn.String())
	}
}
