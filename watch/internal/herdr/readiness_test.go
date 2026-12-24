package herdr

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr/herdrtest"
)

// The next actions are fixed text an operator reads, so they are spelled out here
// rather than shared with the code under test.
const (
	wantInstall = "install Herdr Core"
	wantStart   = "herdr-core server start"
	wantStatus  = "herdr-core server status"
	wantAccount = "run cenci as the account that owns Herdr Core"
	wantUpdate  = "herdr-core update --version 0.1.23"
	wantNothing = "no action needed"
)

// coreHost is everything one probe can read, isolated: no ambient socket, session
// or XDG state, and a logging fake tmux first on PATH that no probe may call.
type coreHost struct {
	t                            *testing.T
	bin, socket, coreLog, tmuxIn string
}

func newCoreHost(t *testing.T) *coreHost {
	t.Helper()
	root, err := os.MkdirTemp("", "hc-") // short: unix socket path limit
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	bin := t.TempDir()
	h := &coreHost{
		t: t, bin: bin, socket: filepath.Join(root, "hc.sock"),
		coreLog: filepath.Join(bin, "core.log"), tmuxIn: filepath.Join(bin, "tmux.log"),
	}
	t.Setenv("HC_SOCKET", h.socket)
	t.Setenv("HC_SESSION", "")
	for _, key := range []string{"HOME", "XDG_RUNTIME_DIR", "XDG_STATE_HOME", "XDG_CONFIG_HOME"} {
		t.Setenv(key, root)
	}
	exectest.WriteExecutable(t, filepath.Join(bin, "tmux"),
		"#!/bin/sh\necho \"$*\" >> "+exectest.ShellQuote(h.tmuxIn)+"\nexit 1\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	// P25: no probe, whatever it finds, runs tmux.
	t.Cleanup(func() {
		if got := h.read(h.tmuxIn); got != "" {
			t.Errorf("the probe ran tmux: %q", got)
		}
	})
	return h
}

func (h *coreHost) read(path string) string {
	h.t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		h.t.Fatal(err)
	}
	return string(data)
}

// calls is the argv of every herdr-core run, one per line.
func (h *coreHost) calls() string { return h.read(h.coreLog) }

// install puts a fake herdr-core first on PATH that logs its argv and runs body.
func (h *coreHost) install(body string) {
	h.t.Helper()
	exectest.WriteExecutable(h.t, filepath.Join(h.bin, "herdr-core"),
		"#!/bin/sh\necho \"$*\" >> "+exectest.ShellQuote(h.coreLog)+"\n"+body+"\n")
}

// installVersion is a herdr-core whose --version prints out.
func (h *coreHost) installVersion(out string) {
	h.t.Helper()
	h.install("printf '%s\\n' " + exectest.ShellQuote(out))
}

func (h *coreHost) listen() *net.UnixListener {
	h.t.Helper()
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: h.socket, Net: "unix"})
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { _ = ln.Close() })
	return ln
}

// serve is a Core on the socket that answers each hello with reply; an empty
// reply accepts and never answers.
func (h *coreHost) serve(reply string) {
	h.t.Helper()
	herdrtest.Serve(h.t, h.listen(), reply)
}

func assertReadiness(t *testing.T, got CoreReadiness, state CoreState, allows bool, next string) {
	t.Helper()
	if got.State != state || got.Allows != allows || got.Next != next {
		t.Errorf("readiness = state %v, allows %v, next %q (%q); want state %v, allows %v, next %q",
			got.State, got.Allows, got.Next, got.Reason, state, allows, next)
	}
	if got.Reason == "" {
		t.Error("no reason")
	}
}

func TestCheckCore_ZeroValueFailsClosed(t *testing.T) {
	var zero CoreReadiness
	if zero.State != CoreUnavailable || zero.Allows {
		t.Errorf("zero value = %+v; want unavailable and holding", zero)
	}
	for state, want := range map[CoreState]string{
		CoreUnavailable: "unavailable", CoreUnverified: "unverified", CoreReady: "ready", CoreState(99): "unavailable",
	} {
		if got := state.String(); got != want {
			t.Errorf("CoreState(%d) = %q; want %q", int(state), got, want)
		}
	}
}

func TestCheckCore_TestedVersionAndDefaultBounds(t *testing.T) {
	if TestedCoreVersion != "0.1.23" {
		t.Errorf("TestedCoreVersion = %q", TestedCoreVersion)
	}
	got := defaultCoreOptions()
	want := coreOptions{uid: uint32(os.Getuid()), socketTimeout: 2 * time.Second, versionTimeout: 5 * time.Second}
	if got != want {
		t.Errorf("defaults = %+v; want %+v", got, want)
	}
}

// The older of the installed and running versions decides (P19).
func TestCheckCore_JudgesTheOlderOfInstalledAndRunningVersions(t *testing.T) {
	for _, tc := range []struct {
		name, installed, running string
		state                    CoreState
		allows                   bool
		next, reason             string
	}{
		{"tested", "herdr-core 0.1.23", `"0.1.23"`, CoreReady, true, wantNothing, "0.1.23"},
		{"another program name", "hc 0.1.23", `"0.1.23"`, CoreReady, true, wantNothing, "0.1.23"},
		{"older", "herdr-core 0.1.22", `"0.1.22"`, CoreUnverified, false, wantUpdate, "0.1.22 is older"},
		{"compared numerically", "herdr-core 0.1.9", `"0.1.9"`, CoreUnverified, false, wantUpdate, "0.1.9 is older"},
		{"newer patch warns", "herdr-core 0.1.24", `"0.1.24"`, CoreUnverified, true, wantNothing, "0.1.24 is newer"},
		{"newer minor warns", "herdr-core 0.2.0", `"0.2.0"`, CoreUnverified, true, wantNothing, "0.2.0 is newer"},
		{"older running Core", "herdr-core 0.1.23", `"0.1.22"`, CoreUnverified, false, wantUpdate, "0.1.22 is older"},
		{"older installed binary", "herdr-core 0.1.22", `"0.1.24"`, CoreUnverified, false, wantUpdate, "0.1.22 is older"},
		{"newer binary, tested Core", "herdr-core 0.1.24", `"0.1.23"`, CoreReady, true, wantNothing, "0.1.23"},
		{"tested binary, newer Core", "herdr-core 0.1.23", `"0.1.24"`, CoreReady, true, wantNothing, "0.1.23"},
		// P31: nothing that is not exactly three numbers is read as a version.
		{"pre-release binary", "herdr-core 0.1.23-rc.1", `"0.1.23"`, CoreUnverified, false, wantUpdate, "cannot be read"},
		{"pre-release Core", "herdr-core 0.1.23", `"0.1.23-rc.1"`, CoreUnverified, false, wantUpdate, "cannot be read"},
		{"newer pre-release", "herdr-core 0.2.0-rc.1", `"0.1.23"`, CoreUnverified, false, wantUpdate, "cannot be read"},
		{"unparseable binary", "herdr-core unknown", `"0.1.23"`, CoreUnverified, false, wantUpdate, "cannot be read"},
		{"no version in hello", "herdr-core 0.1.23", "", CoreUnverified, false, wantUpdate, "cannot be read"},
		{"null version in hello", "herdr-core 0.1.23", `null`, CoreUnverified, false, wantUpdate, "cannot be read"},
		{"numeric version in hello", "herdr-core 0.1.23", `23`, CoreUnverified, false, wantUpdate, "cannot be read"},
		{"named version in hello", "herdr-core 0.1.23", `"herdr-core 0.1.23"`, CoreUnverified, false, wantUpdate, "cannot be read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newCoreHost(t)
			h.installVersion(tc.installed)
			h.serve(herdrtest.HelloReply(tc.running))

			got := CheckCore(context.Background())

			assertReadiness(t, got, tc.state, tc.allows, tc.next)
			if !strings.Contains(got.Reason, tc.reason) {
				t.Errorf("reason = %q; want it to contain %q", got.Reason, tc.reason)
			}
			// P28: the version flag is the only herdr-core run, never server or ls.
			if calls := h.calls(); calls != "--version\n" {
				t.Errorf("herdr-core runs = %q; want only --version", calls)
			}
		})
	}
}

// Every finding that leaves no usable Core is unavailable and holds, and none of
// them runs herdr-core, so none can start Core (P27, P28).
func TestCheckCore_Unavailable(t *testing.T) {
	usable := func(h *coreHost) { h.installVersion("herdr-core 0.1.23") }
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, h *coreHost)
		next  string
	}{
		{"binary missing beside a live Core", func(t *testing.T, h *coreHost) {
			h.serve(herdrtest.HelloReply(`"0.1.23"`))
			t.Setenv("PATH", h.bin)
		}, wantInstall},
		{"relative socket override", func(t *testing.T, h *coreHost) {
			usable(h)
			t.Setenv("HC_SOCKET", "relative.sock")
		}, wantStatus},
		{"socket path is a regular file", func(t *testing.T, h *coreHost) {
			usable(h)
			if err := os.WriteFile(h.socket, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}, wantStatus},
		{"socket path is a symlink to a live socket", func(t *testing.T, h *coreHost) {
			usable(h)
			h.serve(herdrtest.HelloReply(`"0.1.23"`))
			link := h.socket + ".link"
			if err := os.Symlink(h.socket, link); err != nil {
				t.Fatal(err)
			}
			t.Setenv("HC_SOCKET", link)
		}, wantStatus},
		{"no socket", func(_ *testing.T, h *coreHost) { usable(h) }, wantStart},
		{"leftover socket with no listener", func(_ *testing.T, h *coreHost) {
			usable(h)
			ln := h.listen()
			ln.SetUnlinkOnClose(false)
			_ = ln.Close()
		}, wantStart},
		{"hello refused", func(_ *testing.T, h *coreHost) {
			usable(h)
			h.serve(`{"jsonrpc":"2.0","id":1,"error":{"code":-32000,"message":"no"}}`)
		}, wantStatus},
		{"another protocol generation", func(_ *testing.T, h *coreHost) {
			usable(h)
			h.serve(`{"jsonrpc":"2.0","id":1,"result":{"generation":2,"core":{"id":"` + localID + `"},"version":"0.1.23"}}`)
		}, wantStatus},
		{"garbled reply", func(_ *testing.T, h *coreHost) {
			usable(h)
			h.serve("not json")
		}, wantStatus},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newCoreHost(t)
			tc.setup(t, h)

			got := CheckCore(context.Background())

			assertReadiness(t, got, CoreUnavailable, false, tc.next)
			if calls := h.calls(); calls != "" {
				t.Errorf("herdr-core runs = %q; want none", calls)
			}
		})
	}
}

// P29: a Core that accepts and never answers is bounded by the socket timeout.
func TestCheckCore_SilentCoreIsUnavailableWithinItsBound(t *testing.T) {
	h := newCoreHost(t)
	h.installVersion("herdr-core 0.1.23")
	h.serve("")
	opts := defaultCoreOptions()
	opts.socketTimeout = 100 * time.Millisecond

	start := time.Now()
	got := checkCore(context.Background(), opts)

	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("probe took %v", elapsed)
	}
	assertReadiness(t, got, CoreUnavailable, false, wantStatus)
}

// P30: a socket of another account is named as such and never contacted.
func TestCheckCore_ForeignSocketIsNeverContacted(t *testing.T) {
	h := newCoreHost(t)
	h.installVersion("herdr-core 0.1.23")
	ln := h.listen()
	opts := defaultCoreOptions()
	opts.uid++

	got := checkCore(context.Background(), opts)

	assertReadiness(t, got, CoreUnavailable, false, wantAccount)
	if !strings.Contains(got.Reason, "another account") {
		t.Errorf("reason = %q; want the account mismatch", got.Reason)
	}
	if err := ln.SetDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if conn, err := ln.Accept(); err == nil {
		_ = conn.Close()
		t.Error("the probe connected to another account's socket")
	}
	if calls := h.calls(); calls != "" {
		t.Errorf("herdr-core runs = %q; want none", calls)
	}
}

// A version command that fails, floods or hangs leaves no version to judge.
func TestCheckCore_UnreadableVersionCommandHolds(t *testing.T) {
	for name, body := range map[string]string{
		"non-zero exit": "echo 'herdr-core 0.1.23'; exit 1",
		"over the cap":  "echo 'herdr-core 0.1.23'; head -c 100000 /dev/zero",
		"hang":          "exec sleep 30",
	} {
		t.Run(name, func(t *testing.T) {
			h := newCoreHost(t)
			h.install(body)
			h.serve(herdrtest.HelloReply(`"0.1.23"`))
			opts := defaultCoreOptions()
			opts.versionTimeout = 500 * time.Millisecond

			start := time.Now()
			got := checkCore(context.Background(), opts)

			if elapsed := time.Since(start); elapsed > 3*time.Second {
				t.Errorf("probe took %v", elapsed)
			}
			assertReadiness(t, got, CoreUnverified, false, wantUpdate)
		})
	}
}

// P32: nothing herdr-core or Core prints reaches the result but a numeric version.
func TestCheckCore_NeverRelaysRawOutput(t *testing.T) {
	const marker = "SECRETMARKER"
	for name, tc := range map[string]struct{ body, running string }{
		"suffixed versions": {"echo 'herdr-core 0.1.23-" + marker + "'", `"0.1.23-` + marker + `"`},
		"extra lines":       {"echo 'herdr-core 0.1.22'; echo " + marker + "; echo " + marker + " >&2", `"0.1.22"`},
		"failing command":   {"echo " + marker + "; echo " + marker + " >&2; exit 1", `"` + marker + `"`},
	} {
		t.Run(name, func(t *testing.T) {
			h := newCoreHost(t)
			h.install(tc.body)
			h.serve(herdrtest.HelloReply(tc.running))

			got := CheckCore(context.Background())

			if got.State != CoreUnverified || strings.Contains(got.Reason+got.Next, marker) {
				t.Errorf("readiness = %+v; want unverified with no raw output", got)
			}
		})
	}
}

func TestCheckCore_EndedContextHolds(t *testing.T) {
	h := newCoreHost(t)
	h.installVersion("herdr-core 0.1.23")
	h.serve(herdrtest.HelloReply(`"0.1.23"`))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	got := CheckCore(ctx)

	assertReadiness(t, got, CoreUnavailable, false, wantStatus)
}

func TestParseCoreVersion(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"herdr-core 0.1.23\n", "0.1.23"},
		{"hc 0.1.23", "0.1.23"},
		{"herdr-core 10.200.3000\nbuild abc\n", "10.200.3000"},
		{"herdr-core 999999999.0.0\n", "999999999.0.0"},
		{"herdr-core 1000000000.0.0\n", ""},
		{"", ""},
		{"\nherdr-core 0.1.23\n", ""},
		{"0.1.23\n", ""},
		{"herdr-core v0.1.23\n", ""},
		{"herdr-core version 0.1.23\n", ""},
		{"herdr-core 0.1\n", ""},
		{"herdr-core 0.1.23.4\n", ""},
		{"herdr-core 0.1.23-rc.1\n", ""},
		{"herdr-core 0.1.23+build\n", ""},
		{"herdr-core 0.1.23 (abc)\n", ""},
	} {
		got, ok := ParseCoreVersion([]byte(tc.in))
		if got != tc.want || ok != (tc.want != "") {
			t.Errorf("ParseCoreVersion(%q) = %q, %v; want %q", tc.in, got, ok, tc.want)
		}
	}
}
