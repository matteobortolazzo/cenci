package run

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/frontend"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/setupdefaults"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
)

// mockCtrl records launcher calls for assertions.
type mockCtrl struct {
	session      string
	sessionErr   error
	grouped      bool
	groupedErr   error
	newWindowErr error
	// optErr, when set, is returned by every SetWindowOption call -- the
	// post-NewWindow failure ErrWindowSpawned wraps (#853).
	optErr error
	// optErrByKey fails SetWindowOption for one option key only (#1250); a key
	// present here wins over the optErr catch-all, and a nil value there makes
	// that key succeed.
	optErrByKey map[string]error
	// hasSession/hasSessionErr are HasSession's canned return (#927). Run
	// itself never calls HasSession (that's dispatch's per-repo gate, not the
	// interactive `cenci run` path), so no existing Run test depends on these;
	// they exist so mockCtrl keeps satisfying run.Controller.
	hasSession    bool
	hasSessionErr error

	// windowID/paneID are what NewWindowIDs returns on success (#1659); empty
	// values default to "@1" and "%1". newWindowErr fails it like NewWindow.
	windowID, paneID string

	// windows records every window creation, NewWindow and NewWindowIDs alike;
	// idsWindows records only the NewWindowIDs ones, so a test can tell a Remote
	// Control launch from any other.
	windows         []winCall
	idsWindows      []winCall
	options         []optCall
	groupedSessions []string
	// socketCalls records, in order, the Controller method and the tmux socket
	// of every call (#1431), so a test can assert what reached tmux.
	socketCalls []socketCall
}

type winCall struct{ session, name, cmd string }
type optCall struct{ target, key, value string }

// socketCall is one Controller call: the method name and the socket it carried.
type socketCall struct{ method, socket string }

func (m *mockCtrl) CurrentSession(socket string) (string, error) {
	m.socketCalls = append(m.socketCalls, socketCall{"CurrentSession", socket})
	return m.session, m.sessionErr
}
func (m *mockCtrl) IsGroupedSession(socket, session string) (bool, error) {
	m.socketCalls = append(m.socketCalls, socketCall{"IsGroupedSession", socket})
	m.groupedSessions = append(m.groupedSessions, session)
	return m.grouped, m.groupedErr
}
func (m *mockCtrl) NewWindow(socket, session, name, cmd string) error {
	m.socketCalls = append(m.socketCalls, socketCall{"NewWindow", socket})
	m.windows = append(m.windows, winCall{session, name, cmd})
	return m.newWindowErr
}
func (m *mockCtrl) NewWindowIDs(socket, session, name, cmd string) (string, string, error) {
	m.socketCalls = append(m.socketCalls, socketCall{"NewWindowIDs", socket})
	m.windows = append(m.windows, winCall{session, name, cmd})
	m.idsWindows = append(m.idsWindows, winCall{session, name, cmd})
	if m.newWindowErr != nil {
		return "", "", m.newWindowErr
	}
	windowID, paneID := m.windowID, m.paneID
	if windowID == "" {
		windowID = "@1"
	}
	if paneID == "" {
		paneID = "%1"
	}
	return windowID, paneID, nil
}
func (m *mockCtrl) SetWindowOption(socket, target, key, value string) error {
	m.socketCalls = append(m.socketCalls, socketCall{"SetWindowOption", socket})
	m.options = append(m.options, optCall{target, key, value})
	if err, ok := m.optErrByKey[key]; ok {
		return err
	}
	return m.optErr
}
func (m *mockCtrl) HasSession(socket, _ string) (bool, error) {
	m.socketCalls = append(m.socketCalls, socketCall{"HasSession", socket})
	return m.hasSession, m.hasSessionErr
}

// noConfigOpts returns Opts pinned to a non-existent config (built-ins only),
// so tests are deterministic. $TMUX is cleared and $TMUX_TMPDIR points at a
// test-owned directory, so the socket Run resolves never depends on the
// developer's (or the sandbox's) ambient tmux (watch/docs/test-isolation.md).
func noConfigOpts(t *testing.T) Opts {
	t.Helper()
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_TMPDIR", t.TempDir())
	return Opts{
		ConfigPath: filepath.Join(t.TempDir(), "none.json"),
		// Stub the daemon hook: the real daemon.EnsureRunning spawns
		// os.Executable(), which inside `go test` is this test binary —
		// every spawned child re-runs the suite and spawns more children
		// (a fork bomb, masked in sandboxes where CENCI_SANDBOX=1 short-
		// circuits EnsureRunning). Tests asserting the hook override this.
		EnsureDaemon: func() {},
	}
}

func TestRunSpawnsWindowAndPinsName(t *testing.T) {
	m := &mockCtrl{session: "work"}
	opts := noConfigOpts(t)
	// A numeric ticket names the window `<number>-<skill>`; --slug is ignored.
	opts.Workflow, opts.Ticket, opts.Slug = "implement", "40", "demo"

	if err := Run(opts, m); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if len(m.windows) != 1 {
		t.Fatalf("expected 1 NewWindow, got %d", len(m.windows))
	}
	w := m.windows[0]
	if len(m.groupedSessions) != 1 || m.groupedSessions[0] != "=work" {
		t.Errorf("grouped-session targets = %q, want [=work]", m.groupedSessions)
	}
	if w.session != "=work" {
		t.Errorf("session = %q, want =work", w.session)
	}
	if w.name != "40-implement" {
		t.Errorf("name = %q, want 40-implement", w.name)
	}
	// With no flag and no config, the default is now the sandbox launcher (#98).
	if !strings.Contains(w.cmd, "cenci open") || !strings.Contains(w.cmd, "/cenci:implement 40") {
		t.Errorf("command = %q", w.cmd)
	}

	found := false
	for _, o := range m.options {
		if o.target == "=work:=40-implement" && o.key == "automatic-rename" && o.value == "off" {
			found = true
		}
	}
	if !found {
		t.Errorf("expected automatic-rename off on =work:=40-implement, got %+v", m.options)
	}
}

func TestRunTreatsLeadingEqualsAsPartOfRawSessionName(t *testing.T) {
	m := &mockCtrl{}
	opts := noConfigOpts(t)
	opts.Workflow, opts.Ticket, opts.Session = "implement", "40", "=work"

	if err := Run(opts, m); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if len(m.groupedSessions) != 1 || m.groupedSessions[0] != "==work" {
		t.Errorf("grouped-session targets = %q, want [==work]", m.groupedSessions)
	}
	if len(m.windows) != 1 || m.windows[0].session != "==work" {
		t.Errorf("window calls = %+v, want the raw name =work encoded as exact target ==work", m.windows)
	}
	// automatic-rename off, then the repo-dir option (#1250): both must carry
	// the exact target.
	if len(m.options) != 2 {
		t.Fatalf("option calls = %+v, want automatic-rename and the repo-dir option", m.options)
	}
	for _, o := range m.options {
		if o.target != "==work:=40-implement" {
			t.Errorf("option call %+v, want exact target ==work:=40-implement", o)
		}
	}
}

// TestRunWindowTicketNamesWindowIndependentOfTicket guards the dispatch path:
// dispatch passes a plan-file path as Ticket (the implement skill's positional
// argument) but must still get the uniform `<number>-implement` join key that
// Lazyboards and dispatch's own matching join on. WindowTicket carries the
// numeric identity for naming only, without disturbing the command argument.
func TestRunWindowTicketNamesWindowIndependentOfTicket(t *testing.T) {
	m := &mockCtrl{session: "work"}
	opts := noConfigOpts(t)
	opts.Workflow, opts.Ticket, opts.WindowTicket = "implement", ".plans/42-x.md", "42"

	if err := Run(opts, m); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if len(m.windows) != 1 {
		t.Fatalf("expected 1 NewWindow, got %d", len(m.windows))
	}
	w := m.windows[0]
	// The join key comes from WindowTicket, not the (non-numeric) plan path.
	if w.name != "42-implement" {
		t.Errorf("name = %q, want 42-implement", w.name)
	}
	// The skill argument still comes from Ticket — the plan path must survive.
	if !strings.Contains(w.cmd, ".plans/42-x.md") {
		t.Errorf("command must carry the plan path from Ticket, got %q", w.cmd)
	}

	found := false
	for _, o := range m.options {
		if o.target == "=work:=42-implement" && o.key == "automatic-rename" && o.value == "off" {
			found = true
		}
	}
	if !found {
		t.Errorf("expected automatic-rename off on =work:=42-implement, got %+v", m.options)
	}
}

func TestRunDefaultsToSandbox(t *testing.T) {
	m := &mockCtrl{session: "work"}
	opts := noConfigOpts(t)
	opts.Workflow, opts.Ticket = "implement", "40"

	if err := Run(opts, m); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(m.windows) != 1 {
		t.Fatalf("expected 1 NewWindow, got %d", len(m.windows))
	}
	// No flag and no config default → sandbox launcher (#98).
	if !strings.Contains(m.windows[0].cmd, "cenci open") {
		t.Errorf("command = %q, want sandbox launcher", m.windows[0].cmd)
	}
}

func TestRunNoSandboxForcesHost(t *testing.T) {
	m := &mockCtrl{session: "work"}
	opts := noConfigOpts(t)
	opts.Workflow, opts.Ticket = "implement", "40"
	// Mirrors `--no-sandbox`: flag is set, sandbox is false.
	opts.SandboxSet = true
	opts.Sandbox = false

	if err := Run(opts, m); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(m.windows) != 1 {
		t.Fatalf("expected 1 NewWindow, got %d", len(m.windows))
	}
	cmd := m.windows[0].cmd
	if strings.Contains(cmd, "cenci open") {
		t.Errorf("--no-sandbox must not use the sandbox launcher: %q", cmd)
	}
	if !strings.Contains(cmd, "claude") {
		t.Errorf("command = %q, want host claude launcher", cmd)
	}
}

// TestRunSetupDefaultDecisions pins run's actual agent and sandbox decisions for
// an omitted value (the shared setupdefaults defaults), an explicit denial (the
// flag or the host `sandbox:false`, never widened back to the sandbox) and the
// host `sandbox` boolean, which duplicates the run flag.
func TestRunSetupDefaultDecisions(t *testing.T) {
	yes, no := true, false
	for _, tc := range []struct {
		name, config string
		flag         *bool // --sandbox / --no-sandbox; nil when neither is passed
		wantSandbox  bool
		wantAgent    string
	}{
		{"omitted: no flag and no config launches claude in the sandbox", ``, nil, setupdefaults.LaunchInSandbox(nil), setupdefaults.DefaultAgent},
		{"denial: --no-sandbox launches on the host", ``, &no, false, setupdefaults.DefaultAgent},
		{"denial: config sandbox false launches on the host", `{"sandbox":false}`, nil, false, setupdefaults.DefaultAgent},
		{"alias: config sandbox true launches in the sandbox", `{"sandbox":true}`, nil, true, setupdefaults.DefaultAgent},
		{"alias: --sandbox overrides config sandbox false", `{"sandbox":false}`, &yes, true, setupdefaults.DefaultAgent},
		{"alias: --no-sandbox overrides config sandbox true", `{"sandbox":true}`, &no, false, setupdefaults.DefaultAgent},
		{"config defaultAgent beats the built-in default", `{"defaultAgent":"` + setupdefaults.AgentCodex + `"}`, nil, true, setupdefaults.AgentCodex},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &mockCtrl{session: "work"}
			opts := noConfigOpts(t)
			if tc.config != "" {
				opts.ConfigPath = filepath.Join(t.TempDir(), "config.json")
				if err := os.WriteFile(opts.ConfigPath, []byte(tc.config), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			opts.Workflow, opts.Ticket, opts.DryRun = "implement", "40", true
			var out bytes.Buffer
			opts.Out = &out
			if tc.flag != nil {
				opts.SandboxSet, opts.Sandbox = true, *tc.flag
			}
			if err := Run(opts, m); err != nil {
				t.Fatalf("Run: %v", err)
			}
			got := out.String()
			if sandboxed := strings.Contains(got, "cenci open"); sandboxed != tc.wantSandbox {
				t.Errorf("sandbox launch = %v, want %v in %q", sandboxed, tc.wantSandbox, got)
			}
			if codex := strings.Contains(got, "codex"); codex != (tc.wantAgent == setupdefaults.AgentCodex) {
				t.Errorf("agent = codex? %v, want %q in %q", codex, tc.wantAgent, got)
			}
		})
	}
}

func TestRunMergeRepairExplicitClaudeOpusOverridesDefaults(t *testing.T) {
	for _, defaultAgent := range []string{"claude", "codex", "opencode"} {
		for _, sandbox := range []bool{false, true} {
			runtime := "host"
			wantCommand := mergeRepairHostStream
			if sandbox {
				runtime = "sandbox"
				wantCommand = mergeRepairSandboxStream
			}
			t.Run(defaultAgent+"/"+runtime, func(t *testing.T) {
				opts := noConfigOpts(t)
				config := `{"defaultAgent":"` + defaultAgent + `","agents":{"claude":{"model":"sonnet"}}}`
				if err := os.WriteFile(opts.ConfigPath, []byte(config), 0o600); err != nil {
					t.Fatal(err)
				}
				opts.Workflow, opts.Ticket = "merge-repair", "42"
				opts.Agent, opts.Model = "claude", "opus"
				opts.SandboxSet, opts.Sandbox = true, sandbox
				ctrl := &mockCtrl{session: "work"}

				if err := Run(opts, ctrl); err != nil {
					t.Fatalf("Run: %v", err)
				}
				if len(ctrl.windows) != 1 {
					t.Fatalf("windows = %v, want one merge-repair window", ctrl.windows)
				}
				window := ctrl.windows[0]
				if window.name != "42-merge-repair" || window.session != "=work" {
					t.Errorf("window = %+v, want 42-merge-repair in =work", window)
				}
				if window.cmd != wantCommand {
					t.Errorf("command = %q, want %q", window.cmd, wantCommand)
				}
				// The window closes when the formatter exits, so the launch
				// must not keep a dead pane around (#1604).
				for _, o := range ctrl.options {
					if o.key == "remain-on-exit" {
						t.Errorf("window option %+v set: a finite worker window must close with its process", o)
					}
				}
			})
		}
	}
}

// The built-in merge-repair window commands with the formatter prefix (#1604),
// for the explicit `--model opus` the override tests below launch with.
const (
	mergeRepairHostStream    = "cenci format-stream -- claude --model opus --print --output-format stream-json --verbose -- '/cenci:merge-repair 42'"
	mergeRepairSandboxStream = "cenci format-stream --sandbox -- cenci open --model opus -- --print --output-format stream-json --verbose '/cenci:merge-repair 42'"
)

func TestRunMergeRepairTemplateOverridesPreserveOtherRuntime(t *testing.T) {
	for _, tc := range []struct {
		name        string
		override    string
		wantHost    string
		wantSandbox string
	}{
		{
			name:        "host args only",
			override:    `{"args":["--print","--","/repair-native {ticket}"]}`,
			wantHost:    "claude --model opus --print -- '/repair-native 42'",
			wantSandbox: mergeRepairSandboxStream,
		},
		{
			name:        "sandbox args only",
			override:    `{"sandboxArgs":["--","--print","/repair-sandbox {ticket}"]}`,
			wantHost:    mergeRepairHostStream,
			wantSandbox: "cenci open --model opus -- --print '/repair-sandbox 42'",
		},
		{
			name:        "empty args preserve defaults",
			override:    `{"args":[],"sandboxArgs":[]}`,
			wantHost:    mergeRepairHostStream,
			wantSandbox: mergeRepairSandboxStream,
		},
		{
			name:        "sandbox model placeholder",
			override:    `{"sandboxArgs":["--model","{model}","--","--print","/repair-sandbox {ticket}"]}`,
			wantHost:    mergeRepairHostStream,
			wantSandbox: "cenci open --model opus -- --print '/repair-sandbox 42'",
		},
	} {
		for _, sandbox := range []bool{false, true} {
			runtime, wantCommand := "host", tc.wantHost
			if sandbox {
				runtime, wantCommand = "sandbox", tc.wantSandbox
			}
			t.Run(tc.name+"/"+runtime, func(t *testing.T) {
				opts := noConfigOpts(t)
				config := `{"agents":{"claude":{"workflows":{"merge-repair":` + tc.override + `}}}}`
				if err := os.WriteFile(opts.ConfigPath, []byte(config), 0o600); err != nil {
					t.Fatal(err)
				}
				opts.Workflow, opts.Ticket = "merge-repair", "42"
				opts.Agent, opts.Model = "claude", "opus"
				opts.SandboxSet, opts.Sandbox = true, sandbox
				ctrl := &mockCtrl{session: "work"}

				if err := Run(opts, ctrl); err != nil {
					t.Fatalf("Run: %v", err)
				}
				if len(ctrl.windows) != 1 || ctrl.windows[0].cmd != wantCommand {
					t.Errorf("windows = %+v, want command %q", ctrl.windows, wantCommand)
				}
			})
		}
	}
}

func TestRunPrependsDir(t *testing.T) {
	m := &mockCtrl{session: "work"}
	opts := noConfigOpts(t)
	opts.Workflow, opts.Ticket = "implement", "40"
	opts.Dir = "/repos/my project"

	if err := Run(opts, m); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(m.windows) != 1 {
		t.Fatalf("expected 1 NewWindow, got %d", len(m.windows))
	}
	cmd := m.windows[0].cmd
	// The command must start by cd'ing into the (quoted) dir, then run the agent.
	if !strings.HasPrefix(cmd, "cd '/repos/my project' && ") {
		t.Errorf("command missing cd prefix: %q", cmd)
	}
	if !strings.Contains(cmd, "/cenci:implement 40") {
		t.Errorf("command dropped the workflow: %q", cmd)
	}
}

// TestRunPrependsDirInDryRun is ticket #975's AC 1 dry-run variant of
// TestRunPrependsDir above: the cd prefix opts.Dir adds must reach dry-run
// output too, since Dir is prepended into shellCommand unconditionally,
// before the dry-run print — proving --dry-run shows the resolved
// directory without spawning anything.
func TestRunPrependsDirInDryRun(t *testing.T) {
	m := &mockCtrl{session: "work"}
	var buf bytes.Buffer
	opts := noConfigOpts(t)
	opts.Workflow, opts.Ticket = "implement", "40"
	opts.Dir = "/repos/my project"
	opts.DryRun = true
	opts.Out = &buf

	if err := Run(opts, m); err != nil {
		t.Fatal(err)
	}
	if len(m.windows) != 0 {
		t.Errorf("dry-run must not spawn, got %+v", m.windows)
	}
	out := buf.String()
	if !strings.Contains(out, "cd '/repos/my project' && ") {
		t.Errorf("dry-run output missing cd prefix: %q", out)
	}
}

// OpenCode remains disabled for both host/sandbox runs and config overrides.
func TestRunOpenCodeDisabledNeverSpawns(t *testing.T) {
	for _, dryRun := range []bool{false, true} {
		for _, host := range []bool{false, true} {
			for _, fromConfig := range []bool{false, true} {
				m := &mockCtrl{session: "work"}
				opts := noConfigOpts(t)
				opts.Agent, opts.Workflow, opts.Ticket = "opencode", "implement", "40"
				opts.DryRun = dryRun
				opts.SandboxSet, opts.Sandbox = host, !host
				if fromConfig {
					opts.Agent = ""
					if err := os.WriteFile(opts.ConfigPath, []byte(`{"defaultAgent":"opencode","agents":{"opencode":{"command":"custom-opencode"}}}`), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				var buf bytes.Buffer
				opts.Out = &buf
				err := Run(opts, m)
				if err == nil || !strings.Contains(err.Error(), "OpenCode is temporarily disabled") {
					t.Fatalf("expected pause refusal, got %v", err)
				}
				if len(m.windows) != 0 || buf.Len() != 0 {
					t.Fatalf("disabled run created a window or printed a launch command: %+v %s", m.windows, buf.String())
				}
			}
		}
	}
}

// TestRunQuotesPromptWithSpecialCharacters guards shell-safety: a ticket
// carrying spaces/quotes must reach the spawned command as a single,
// safely-quoted shell word (shellQuote handles this generically). It replaces
// the retired OpenCode-specific variant (#1214): the contract is the same for
// the supported clients.
func TestRunQuotesPromptWithSpecialCharacters(t *testing.T) {
	m := &mockCtrl{session: "work"}
	opts := noConfigOpts(t)
	opts.Agent, opts.Workflow = "claude", "implement"
	opts.Ticket = `42 fix the "quoting" bug`

	if err := Run(opts, m); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(m.windows) != 1 {
		t.Fatalf("expected 1 NewWindow, got %d", len(m.windows))
	}
	cmd := m.windows[0].cmd
	wantQuoted := `'/cenci:implement 42 fix the "quoting" bug'`
	if !strings.Contains(cmd, wantQuoted) {
		t.Errorf("command = %q, want prompt single-quoted as %q", cmd, wantQuoted)
	}
}

// --- #1214: pre-spawn capability, sandbox and disabled-agent safety ---

// runOutcome is everything a #1214 test observes about one Run call.
type runOutcome struct {
	err          error
	ctrl         *mockCtrl
	out          string
	configPath   string
	daemonCalled bool
}

// runCase runs Run against a config body ("" = built-ins only). set mutates
// the default Opts (workflow implement, ticket 40) before the call.
func runCase(t *testing.T, configBody string, dryRun bool, set func(*Opts)) runOutcome {
	t.Helper()
	var o runOutcome
	opts := noConfigOpts(t)
	if configBody != "" {
		opts.ConfigPath = writeConfigFile(t, configBody)
	}
	o.configPath = opts.ConfigPath
	opts.Workflow, opts.Ticket = "implement", "40"
	opts.DryRun = dryRun
	var buf bytes.Buffer
	opts.Out = &buf
	opts.EnsureDaemon = func() { o.daemonCalled = true }
	if set != nil {
		set(&opts)
	}
	o.ctrl = &mockCtrl{session: "work"}
	o.err = Run(opts, o.ctrl)
	o.out = buf.String()
	return o
}

// assertNothingSpawned pins the pre-spawn contract: no window, no grouped
// session probe, no option write, no daemon start, and no dry-run output.
func assertNothingSpawned(t *testing.T, o runOutcome) {
	t.Helper()
	if len(o.ctrl.windows) != 0 {
		t.Errorf("a window was created: %+v", o.ctrl.windows)
	}
	if len(o.ctrl.options) != 0 {
		t.Errorf("window options were set: %+v", o.ctrl.options)
	}
	if len(o.ctrl.groupedSessions) != 0 {
		t.Errorf("IsGroupedSession was probed: %v (the failure must precede session resolution)", o.ctrl.groupedSessions)
	}
	if o.daemonCalled {
		t.Error("EnsureDaemon was called for a launch that cannot succeed")
	}
	if o.out != "" {
		t.Errorf("dry-run printed output for a launch that cannot succeed:\n%s", o.out)
	}
}

// dryRunLine returns the dry-run output line starting with prefix, or "".
func dryRunLine(out, prefix string) string {
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, prefix) {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

func acmeConfigWith(top string) string {
	return `{` + top + `"agents":{"acme":{"command":"acme","workflows":{"refine":{"args":["--task","{ticket}"]}}}}}`
}

func runModes() []struct {
	name   string
	dryRun bool
} {
	return []struct {
		name   string
		dryRun bool
	}{{"dry-run", true}, {"real", false}}
}

// Missing template (AC 2): a custom unsupported agent, independent of the
// disabled-OpenCode guard.
func TestRunMissingTemplateFailsBeforeSpawn(t *testing.T) {
	cases := []struct {
		name  string
		agent string
		set   func(*Opts)
	}{
		{"custom agent opted out of sandbox", "acme", func(o *Opts) { o.SandboxSet, o.Sandbox = true, false }},
		// The missing-template check must win over the sandbox check: the
		// operator should hear about the more fundamental problem first.
		{"custom agent with default sandbox", "acme", nil},
		{"unknown agent", "ghost", func(o *Opts) { o.SandboxSet, o.Sandbox = true, false }},
	}
	for _, tc := range cases {
		for _, mode := range runModes() {
			t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
				o := runCase(t, acmeConfig, mode.dryRun, func(opts *Opts) {
					opts.Agent = tc.agent
					if tc.set != nil {
						tc.set(opts)
					}
				})
				if o.err == nil {
					t.Fatal("expected an error")
				}
				if !errors.Is(o.err, ErrMissingTemplate) {
					t.Errorf("err = %v, want errors.Is(_, ErrMissingTemplate)", o.err)
				}
				if errors.Is(o.err, ErrWindowSpawned) {
					t.Errorf("err = %v, must not wrap ErrWindowSpawned", o.err)
				}
				for _, want := range []string{tc.agent, "implement", "agents." + tc.agent + ".workflows.implement", o.configPath} {
					if !strings.Contains(o.err.Error(), want) {
						t.Errorf("err = %q, want it to contain %q", o.err, want)
					}
				}
				assertNothingSpawned(t, o)
			})
		}
	}
}

// Unsatisfied sandbox (AC 3): requested via flag, config, or the #98 default,
// but the agent has no sandboxCommand. Fails before spawn, dry run included.
func TestRunUnsatisfiedSandboxFailsBeforeSpawn(t *testing.T) {
	sources := []struct {
		name        string
		config      string
		set         func(*Opts)
		wantInErr   []string
		absentInErr []string
	}{
		{
			name:        "flag",
			config:      acmeConfig,
			set:         func(o *Opts) { o.SandboxSet, o.Sandbox = true, true },
			wantInErr:   []string{"--sandbox"},
			absentInErr: []string{`"sandbox": true`},
		},
		{
			name:        "config",
			config:      acmeConfigWith(`"sandbox":true,`),
			wantInErr:   []string{`"sandbox": true`},
			absentInErr: []string{"--sandbox"},
		},
		{
			name:        "default",
			config:      acmeConfig,
			wantInErr:   []string{"default"},
			absentInErr: []string{`"sandbox": true`, "--sandbox"},
		},
	}
	for _, src := range sources {
		for _, mode := range runModes() {
			t.Run(src.name+"/"+mode.name, func(t *testing.T) {
				o := runCase(t, src.config, mode.dryRun, func(opts *Opts) {
					opts.Agent, opts.Workflow = "acme", "refine"
					if src.set != nil {
						src.set(opts)
					}
				})
				if o.err == nil {
					t.Fatal("expected an error: sandbox requested but acme has no sandboxCommand")
				}
				if !errors.Is(o.err, ErrSandboxUnavailable) {
					t.Errorf("err = %v, want errors.Is(_, ErrSandboxUnavailable)", o.err)
				}
				if errors.Is(o.err, ErrMissingTemplate) || errors.Is(o.err, ErrAgentDisabled) || errors.Is(o.err, ErrWindowSpawned) {
					t.Errorf("err = %v, must wrap only ErrSandboxUnavailable", o.err)
				}
				msg := o.err.Error()
				// Names the agent and BOTH remedies.
				for _, want := range append([]string{"acme", "sandboxCommand", "agents.acme.sandboxCommand", "--no-sandbox", `"sandbox": false`}, src.wantInErr...) {
					if !strings.Contains(strings.ToLower(msg), strings.ToLower(want)) {
						t.Errorf("err = %q, want it to contain %q", msg, want)
					}
				}
				// Each request source is named distinctly (#446).
				for _, banned := range src.absentInErr {
					if strings.Contains(strings.ToLower(msg), strings.ToLower(banned)) {
						t.Errorf("err = %q, must not name another source (%q)", msg, banned)
					}
				}
				if src.name == "config" && !strings.Contains(msg, o.configPath) {
					t.Errorf("err = %q, want the config path %s that requested the sandbox", msg, o.configPath)
				}
				assertNothingSpawned(t, o)
			})
		}
	}
}

// A whitespace-only sandboxCommand is unset, not a runnable launcher.
func TestRunWhitespaceSandboxCommandIsUnsatisfied(t *testing.T) {
	cfg := `{"agents":{"acme":{"command":"acme","sandboxCommand":"  \t ","workflows":{"refine":{"args":["--task","{ticket}"]}}}}}`
	o := runCase(t, cfg, false, func(opts *Opts) { opts.Agent, opts.Workflow = "acme", "refine" })
	if !errors.Is(o.err, ErrSandboxUnavailable) {
		t.Fatalf("err = %v, want errors.Is(_, ErrSandboxUnavailable)", o.err)
	}
	assertNothingSpawned(t, o)
}

// Positive control: a custom agent that DOES define sandboxCommand launches it
// when the sandbox is requested (the default).
func TestRunCustomAgentWithSandboxCommandLaunchesIt(t *testing.T) {
	cfg := `{"agents":{"acme":{"command":"acme","sandboxCommand":"acme-box run","workflows":{"refine":{"args":["--task","{ticket}"]}}}}}`
	o := runCase(t, cfg, false, func(opts *Opts) { opts.Agent, opts.Workflow = "acme", "refine" })
	if o.err != nil {
		t.Fatalf("Run: %v", o.err)
	}
	if len(o.ctrl.windows) != 1 || o.ctrl.windows[0].cmd != "acme-box run --task 40" {
		t.Errorf("windows = %+v, want one window running %q", o.ctrl.windows, "acme-box run --task 40")
	}
}

// Explicit host opt-out still works for a custom agent with a user-defined
// template (AC 4), via --no-sandbox and via config "sandbox": false.
func TestRunExplicitHostOptOutStillWorksForCustomAgent(t *testing.T) {
	cases := []struct {
		name   string
		config string
		set    func(*Opts)
	}{
		{"--no-sandbox flag", acmeConfig, func(o *Opts) { o.SandboxSet, o.Sandbox = true, false }},
		{`config "sandbox": false`, acmeConfigWith(`"sandbox":false,`), nil},
	}
	for _, tc := range cases {
		for _, mode := range runModes() {
			t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
				o := runCase(t, tc.config, mode.dryRun, func(opts *Opts) {
					opts.Agent, opts.Workflow = "acme", "refine"
					if tc.set != nil {
						tc.set(opts)
					}
				})
				if o.err != nil {
					t.Fatalf("Run: %v", o.err)
				}
				const wantCommand = "acme --task 40"
				if mode.dryRun {
					if len(o.ctrl.windows) != 0 {
						t.Errorf("dry-run must not spawn, got %+v", o.ctrl.windows)
					}
					if got := dryRunLine(o.out, "command:"); got != "command: "+wantCommand {
						t.Errorf("command line = %q, want %q\n%s", got, "command: "+wantCommand, o.out)
					}
					return
				}
				if len(o.ctrl.windows) != 1 || o.ctrl.windows[0].cmd != wantCommand {
					t.Errorf("windows = %+v, want one window running %q", o.ctrl.windows, wantCommand)
				}
			})
		}
	}
}

// Provenance (AC 4): dry run labels where the resolved template came from.
func TestRunDryRunLabelsTemplateProvenance(t *testing.T) {
	claudeOverride := `{"agents":{"claude":{"workflows":{"implement":{"args":["--","/overridden {ticket}"]},"file-added":{"args":["--","/added {ticket}"]}}}}}`
	cases := []struct {
		name   string
		config string
		set    func(*Opts)
		want   func(path string) string
	}{
		{"built-in claude", "", nil, func(string) string { return "template: built-in" }},
		{"built-in codex", "", func(o *Opts) { o.Agent = "codex" }, func(string) string { return "template: built-in" }},
		{"args-only override stays built-in", claudeOverride, func(o *Opts) { o.SandboxSet, o.Sandbox = true, false },
			func(string) string { return "template: built-in" }},
		{"file-added workflow on built-in agent", claudeOverride, func(o *Opts) { o.Workflow = "file-added" },
			func(p string) string { return "template: user-defined (" + p + ")" }},
		{"custom agent", acmeConfig, func(o *Opts) { o.Agent, o.Workflow, o.SandboxSet, o.Sandbox = "acme", "refine", true, false },
			func(p string) string { return "template: user-defined (" + p + ")" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o := runCase(t, tc.config, true, tc.set)
			if o.err != nil {
				t.Fatalf("Run: %v", o.err)
			}
			want := tc.want(o.configPath)
			if got := dryRunLine(o.out, "template:"); got != want {
				t.Errorf("template line = %q, want %q\n%s", got, want, o.out)
			}
			// The pre-existing resolution lines are still printed.
			for _, prefix := range []string{"session:", "window:", "command:"} {
				if dryRunLine(o.out, prefix) == "" {
					t.Errorf("dry-run output lost its %q line:\n%s", prefix, o.out)
				}
			}
		})
	}
}

// TestRunSandboxArgsRequireSandboxCommand replaces the former assertion of a
// silent host fallback (#1214 AC 3): sandboxArgs only apply with a
// sandboxCommand, so a sandbox request against an agent without one now fails
// closed, while the explicit opt-out runs the host args.
func TestRunSandboxArgsRequireSandboxCommand(t *testing.T) {
	config := `{"agents":{"custom":{"command":"claude","workflows":{"repair":{"args":["--print","--","/repair-host {ticket}"],"sandboxArgs":["--","--print","/repair-sandbox {ticket}"]}}}}}`
	set := func(sandbox bool) func(*Opts) {
		return func(o *Opts) {
			o.Workflow, o.Ticket = "repair", "42"
			o.Agent, o.Model = "custom", "opus"
			o.SandboxSet, o.Sandbox = true, sandbox
		}
	}

	t.Run("sandbox requested fails closed", func(t *testing.T) {
		o := runCase(t, config, false, set(true))
		if !errors.Is(o.err, ErrSandboxUnavailable) {
			t.Fatalf("err = %v, want errors.Is(_, ErrSandboxUnavailable)", o.err)
		}
		assertNothingSpawned(t, o)
	})

	t.Run("explicit opt-out runs host args", func(t *testing.T) {
		o := runCase(t, config, false, set(false))
		if o.err != nil {
			t.Fatalf("Run: %v", o.err)
		}
		wantCommand := "claude --model opus --print -- '/repair-host 42'"
		if len(o.ctrl.windows) != 1 || o.ctrl.windows[0].cmd != wantCommand {
			t.Errorf("windows = %+v, want host command %q", o.ctrl.windows, wantCommand)
		}
	})
}

// Disabled OpenCode (AC 5, AC 7): every route to the opencode agent -- the
// --agent flag, the config defaultAgent, and a config override that supplies
// opencode workflows plus a sandboxCommand -- reports the temporary disable,
// never suggests a config override, and spawns nothing.
func TestRunDisabledOpenCodeFailsBeforeSpawn(t *testing.T) {
	openCodeOverride := `{"agents":{"opencode":{"command":"opencode","sandboxCommand":"cenci open","workflows":{"implement":{"args":["--auto","--prompt","/cenci:implement {ticket}"]}}}}}`
	cases := []struct {
		name   string
		config string
		set    func(*Opts)
	}{
		{"--agent opencode, default sandbox", "", func(o *Opts) { o.Agent = "opencode" }},
		{"--agent opencode, opted out of sandbox", "", func(o *Opts) { o.Agent = "opencode"; o.SandboxSet, o.Sandbox = true, false }},
		{"config defaultAgent", `{"defaultAgent":"opencode"}`, nil},
		{"config override with workflows and sandboxCommand", openCodeOverride, func(o *Opts) { o.Agent = "opencode" }},
		{"config override, opted out of sandbox", openCodeOverride, func(o *Opts) { o.Agent = "opencode"; o.SandboxSet, o.Sandbox = true, false }},
		{"config defaultAgent plus override", `{"defaultAgent":"opencode","agents":{"opencode":{"command":"opencode","sandboxCommand":"cenci open","workflows":{"implement":{"args":["{ticket}"]}}}}}`, nil},
	}
	for _, tc := range cases {
		for _, mode := range runModes() {
			t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
				o := runCase(t, tc.config, mode.dryRun, tc.set)
				if o.err == nil {
					t.Fatal("expected an error: opencode is temporarily disabled")
				}
				if !errors.Is(o.err, ErrAgentDisabled) {
					t.Errorf("err = %v, want errors.Is(_, ErrAgentDisabled)", o.err)
				}
				if errors.Is(o.err, ErrMissingTemplate) || errors.Is(o.err, ErrSandboxUnavailable) || errors.Is(o.err, ErrWindowSpawned) {
					t.Errorf("err = %v, must wrap only ErrAgentDisabled", o.err)
				}
				msg := o.err.Error()
				for _, want := range []string{"OpenCode", "temporarily disabled"} {
					if !strings.Contains(msg, want) {
						t.Errorf("err = %q, want it to contain %q", msg, want)
					}
				}
				for _, banned := range []string{"config.json", "add one"} {
					if strings.Contains(msg, banned) {
						t.Errorf("err = %q, must not suggest a config override (%q)", msg, banned)
					}
				}
				assertNothingSpawned(t, o)
			})
		}
	}
}

func TestRunRefusesGroupedSession(t *testing.T) {
	m := &mockCtrl{session: "work", grouped: true}
	opts := noConfigOpts(t)
	opts.Workflow, opts.Ticket, opts.Slug = "implement", "40", "demo"

	if err := Run(opts, m); err == nil {
		t.Fatal("expected an error for a grouped session")
	}
	if len(m.windows) != 0 {
		t.Errorf("must not spawn into a grouped session, got %+v", m.windows)
	}
}

// -- ErrWindowSpawned (#853): a post-NewWindow SetWindowOption failure is
// confirmed-alive launch evidence -- the tmux window was demonstrably
// created even though this call failed -- so the caller (dispatch's resume
// rollback) can retain Working instead of rolling back to Input Needed. Every
// failure that happens before ctrl.NewWindow ever succeeds must NOT carry the
// sentinel, since no window exists at all in that case.

// TestRunSetWindowOptionFailureWrapsErrWindowSpawned covers the positive
// case: NewWindow succeeds (so the window was demonstrably created), then
// SetWindowOption fails -- the returned error must be detectable via
// errors.Is(_, ErrWindowSpawned).
func TestRunSetWindowOptionFailureWrapsErrWindowSpawned(t *testing.T) {
	m := &mockCtrl{session: "work", optErr: errors.New("tmux set-option failed")}
	opts := noConfigOpts(t)
	opts.Workflow, opts.Ticket, opts.Slug = "implement", "40", "demo"

	err := Run(opts, m)
	if err == nil {
		t.Fatal("expected an error when SetWindowOption fails")
	}
	if !errors.Is(err, ErrWindowSpawned) {
		t.Errorf("error = %v, want errors.Is(_, ErrWindowSpawned) -- the window was already created before this failure", err)
	}
	if strings.Contains(err.Error(), "=work:40-implement") || !strings.Contains(err.Error(), "work:40-implement") {
		t.Errorf("error = %q, want the human-readable session target without tmux's exact-match marker", err)
	}
	if len(m.windows) != 1 {
		t.Errorf("expected the window to have been created before the failure, got %+v", m.windows)
	}
}

// TestRunPreNewWindowFailuresNeverWrapErrWindowSpawned covers every failure
// class that can occur before ctrl.NewWindow ever succeeds: none of them may
// carry ErrWindowSpawned, since no tmux window was ever demonstrably created.
func TestRunPreNewWindowFailuresNeverWrapErrWindowSpawned(t *testing.T) {
	cases := []struct {
		name   string
		ctrl   *mockCtrl
		config string // "" = built-ins only
		set    func(*Opts)
	}{
		{name: "grouped session refused", ctrl: &mockCtrl{session: "work", grouped: true}},
		{name: "no session and none passed", ctrl: &mockCtrl{session: "", sessionErr: errors.New("no server running")}},
		{name: "NewWindow itself fails", ctrl: &mockCtrl{session: "work", newWindowErr: errors.New("tmux new-window failed")}},
		// #1214: the new fail-closed classes are all pre-spawn too.
		{name: "disabled agent", ctrl: &mockCtrl{session: "work"}, set: func(o *Opts) { o.Agent = "opencode" }},
		{name: "missing template", ctrl: &mockCtrl{session: "work"}, config: acmeConfig, set: func(o *Opts) { o.Agent = "acme" }},
		{name: "unsatisfied sandbox", ctrl: &mockCtrl{session: "work"}, config: acmeConfig, set: func(o *Opts) { o.Agent, o.Workflow = "acme", "refine" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := noConfigOpts(t)
			if tc.config != "" {
				opts.ConfigPath = writeConfigFile(t, tc.config)
			}
			opts.Workflow, opts.Ticket, opts.Slug = "implement", "40", "demo"
			if tc.set != nil {
				tc.set(&opts)
			}

			err := Run(opts, tc.ctrl)
			if err == nil {
				t.Fatal("expected an error")
			}
			if errors.Is(err, ErrWindowSpawned) {
				t.Errorf("error = %v, must NOT wrap ErrWindowSpawned -- no window was ever demonstrably created", err)
			}
		})
	}
}

// TestRunEnsuresDaemonBeforeSpawning guards #139: a window spawned before the
// daemon (and thus the event socket `cenci open` mounts into the sandbox) is
// up never gets status wired in for its whole lifetime.
func TestRunEnsuresDaemonBeforeSpawning(t *testing.T) {
	m := &mockCtrl{session: "work"}
	opts := noConfigOpts(t)
	opts.Workflow, opts.Ticket, opts.Slug = "implement", "40", "demo"

	called := false
	opts.EnsureDaemon = func() { called = true }

	if err := Run(opts, m); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !called {
		t.Error("expected EnsureDaemon to be called before spawning the window")
	}
	if len(m.windows) != 1 {
		t.Fatalf("expected 1 NewWindow, got %d", len(m.windows))
	}
}

func TestRunDryRunDoesNotEnsureDaemon(t *testing.T) {
	m := &mockCtrl{session: "work"}
	var buf bytes.Buffer
	opts := noConfigOpts(t)
	opts.Workflow, opts.Ticket, opts.Slug = "implement", "40", "demo"
	opts.DryRun = true
	opts.Out = &buf

	called := false
	opts.EnsureDaemon = func() { called = true }

	if err := Run(opts, m); err != nil {
		t.Fatal(err)
	}
	if called {
		t.Error("dry-run must not start the daemon")
	}
}

func TestRunRefusedGroupedSessionDoesNotEnsureDaemon(t *testing.T) {
	m := &mockCtrl{session: "work", grouped: true}
	opts := noConfigOpts(t)
	opts.Workflow, opts.Ticket, opts.Slug = "implement", "40", "demo"

	called := false
	opts.EnsureDaemon = func() { called = true }

	if err := Run(opts, m); err == nil {
		t.Fatal("expected an error for a grouped session")
	}
	if called {
		t.Error("a refused grouped session must not start the daemon")
	}
}

func TestRunErrorsWhenNotInTmuxWithoutSession(t *testing.T) {
	m := &mockCtrl{session: "", sessionErr: errors.New("no server running")}
	opts := noConfigOpts(t)
	opts.Workflow, opts.Ticket, opts.Slug = "implement", "40", "demo"

	if err := Run(opts, m); err == nil {
		t.Fatal("expected an error when not in tmux and no --session")
	}
	if len(m.windows) != 0 {
		t.Errorf("must not spawn, got %+v", m.windows)
	}
}

func TestRunUsesExplicitSession(t *testing.T) {
	m := &mockCtrl{session: "", sessionErr: errors.New("no server running")}
	opts := noConfigOpts(t)
	opts.Workflow, opts.Ticket, opts.Slug = "implement", "40", "demo"
	opts.Session = "explicit"

	if err := Run(opts, m); err != nil {
		t.Fatalf("Run with explicit session: %v", err)
	}
	if len(m.windows) != 1 || m.windows[0].session != "=explicit" {
		t.Errorf("expected spawn into exact explicit session, got %+v", m.windows)
	}
}

func TestRunDryRunPrintsAndDoesNotSpawn(t *testing.T) {
	m := &mockCtrl{session: "work"}
	var buf bytes.Buffer
	opts := noConfigOpts(t)
	opts.Workflow, opts.Ticket, opts.Slug = "implement", "40", "demo"
	opts.DryRun = true
	opts.Out = &buf

	if err := Run(opts, m); err != nil {
		t.Fatal(err)
	}
	if len(m.windows) != 0 {
		t.Errorf("dry-run must not spawn, got %+v", m.windows)
	}
	out := buf.String()
	for _, want := range []string{"work", "40-implement", "/cenci:implement 40"} {
		if !strings.Contains(out, want) {
			t.Errorf("dry-run output missing %q:\n%s", want, out)
		}
	}
}

func TestSlugify(t *testing.T) {
	cases := map[string]string{
		"Hello World":     "hello-world",
		"foo_bar":         "foo-bar",
		"  a  b  ":        "a-b",
		"Add: New! Thing": "add-new-thing",
		"already-slug":    "already-slug",
		"--x--y--":        "x-y",
		"":                "",
	}
	for in, want := range cases {
		if got := slugify(in); got != want {
			t.Errorf("slugify(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestWindowName(t *testing.T) {
	// A numeric ticket names the window `<number>-<skill>`, one of the three
	// cenci workflows — short and uniform.
	if got := windowName("230", "refine", ""); got != "230-refine" {
		t.Errorf("numeric refine = %q, want 230-refine", got)
	}
	if got := windowName("255", "implement", ""); got != "255-implement" {
		t.Errorf("numeric implement = %q, want 255-implement", got)
	}
	if got := windowName("412", "babysit", ""); got != "412-babysit" {
		t.Errorf("numeric babysit = %q, want 412-babysit", got)
	}
	// Trailing context after a numeric id is ignored: the name is skill-only.
	if got := windowName("42 focus on the API layer", "refine", ""); got != "42-refine" {
		t.Errorf("id+context = %q, want 42-refine", got)
	}
	// A leading '#' on the id is stripped.
	if got := windowName("#1 focus on API", "babysit", ""); got != "1-babysit" {
		t.Errorf("hash id = %q, want 1-babysit", got)
	}
	// --slug is ignored for a numeric ticket — the name is always the skill.
	if got := windowName("42 raw context", "implement", "chosen"); got != "42-implement" {
		t.Errorf("slug ignored for numeric = %q, want 42-implement", got)
	}

	// Free-text task description (implement's ticketless mode) keeps its
	// descriptive slug — it has no ticket number and is never joined on.
	if got := windowName("feature-x", "implement", ""); got != "feature-x" {
		t.Errorf("non-numeric ticket = %q, want feature-x", got)
	}
	if got := windowName("add dark mode toggle", "implement", ""); got != "add-dark-mode-toggle" {
		t.Errorf("task description = %q, want add-dark-mode-toggle", got)
	}
	// An explicit --slug wins for free-text.
	if got := windowName("add dark mode toggle", "implement", "chosen"); got != "chosen" {
		t.Errorf("explicit slug should win = %q, want chosen", got)
	}

	// The cap still applies to a long free-text slug, keeping any prefix intact.
	long := windowName("free "+strings.Repeat("a", 100), "implement", "")
	if len([]rune(long)) > windowNameMaxLen {
		t.Errorf("windowName not capped: len=%d (%q)", len([]rune(long)), long)
	}
}

// #1455: babysit's numeric-first ci-repair argument names the window by the
// leading PR number alone. Numbers later in the prose (a closed issue, a check
// name with digits, a `#2` suffix) and shell-hostile branch characters never
// change the name.
func TestWindowNameCIRepairUsesLeadingPRNumber(t *testing.T) {
	for _, arg := range []string{
		"42 PR #42 (fix/closes-7) has failing CI checks: py3.11-shard-2. Diagnose, fix, test, commit, and push without force-pushing.",
		"42 PR #42 (7-fix) has failing CI checks: lint, test (3.11), e2e #2. Diagnose, fix, test, commit, and push without force-pushing.",
		"42 PR #42 (it's $HOME `id` (x) a b) has failing CI checks: lint. Diagnose, fix, test, commit, and push without force-pushing.",
	} {
		if got := windowName(arg, "ci-repair", ""); got != "42-ci-repair" {
			t.Errorf("windowName(%q) = %q, want 42-ci-repair", arg, got)
		}
	}
}

// TestRunImplementExplicitSandboxFlagResolvesSandbox pins that an explicit
// --sandbox flag (SandboxSet && Sandbox) resolves the sandbox launcher, the
// same as the default (#98).
func TestRunImplementExplicitSandboxFlagResolvesSandbox(t *testing.T) {
	m := &mockCtrl{session: "work"}
	opts := noConfigOpts(t)
	opts.Workflow, opts.Ticket = "implement", "40"
	opts.SandboxSet, opts.Sandbox = true, true

	if err := Run(opts, m); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(m.windows) != 1 {
		t.Fatalf("expected 1 NewWindow, got %d", len(m.windows))
	}
	if !strings.Contains(m.windows[0].cmd, "cenci open") {
		t.Errorf("implement --sandbox must still resolve sandbox: %q", m.windows[0].cmd)
	}
}

func TestRunForwardsFullTicketArgument(t *testing.T) {
	m := &mockCtrl{session: "work"}
	opts := noConfigOpts(t)
	opts.Workflow = "implement"
	opts.Ticket = "42 focus on the API layer"

	if err := Run(opts, m); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(m.windows) != 1 {
		t.Fatalf("expected 1 NewWindow, got %d", len(m.windows))
	}
	w := m.windows[0]
	// The whole argument reaches the skill, not just the first token.
	if !strings.Contains(w.cmd, "/cenci:implement 42 focus on the API layer") {
		t.Errorf("command dropped context: %q", w.cmd)
	}
	// The window name is the skill only — trailing context does not leak in.
	if w.name != "42-implement" {
		t.Errorf("window name = %q, want 42-implement", w.name)
	}
}

// --- #1250: recording the launch repo directory on every spawned window ---

// repoDirCalls returns the SetWindowOption calls that wrote the repo-dir option.
func repoDirCalls(m *mockCtrl) []optCall {
	var calls []optCall
	for _, o := range m.options {
		if o.key == frontend.RepoDirOption {
			calls = append(calls, o)
		}
	}
	return calls
}

// requireOneRepoDir asserts the window got exactly one repo-dir write, aimed
// at the window Run just named, and returns its value.
func requireOneRepoDir(t *testing.T, m *mockCtrl) string {
	t.Helper()
	calls := repoDirCalls(m)
	if len(calls) != 1 {
		t.Fatalf("repo-dir option writes = %+v, want exactly one (all options: %+v)", calls, m.options)
	}
	if calls[0].target != "=work:=40-implement" {
		t.Errorf("repo-dir target = %q, want =work:=40-implement", calls[0].target)
	}
	return calls[0].value
}

func TestRepoDirOptionName(t *testing.T) {
	if frontend.RepoDirOption != "@cenci-repo-dir" {
		t.Errorf("RepoDirOption = %q, want @cenci-repo-dir (the @cenci-* window-option naming)", frontend.RepoDirOption)
	}
}

func TestRunRecordsAbsoluteDirOnSpawnedWindow(t *testing.T) {
	dir := t.TempDir()
	m := &mockCtrl{session: "work"}
	var warn bytes.Buffer
	opts := noConfigOpts(t)
	opts.Workflow, opts.Ticket, opts.Dir, opts.Warn = "implement", "40", dir, &warn

	if err := Run(opts, m); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := requireOneRepoDir(t, m); got != dir {
		t.Errorf("repo-dir value = %q, want the absolute launch dir %q", got, dir)
	}
	// automatic-rename off is still written first, then the repo dir.
	if len(m.options) < 2 || m.options[0].key != "automatic-rename" || m.options[1].key != frontend.RepoDirOption {
		t.Errorf("options = %+v, want automatic-rename first and the repo-dir option right after it", m.options)
	}
	if warn.Len() != 0 {
		t.Errorf("a successful launch must not warn, got %q", warn.String())
	}
}

func TestRunRecordsTrimmedDir(t *testing.T) {
	dir := t.TempDir()
	m := &mockCtrl{session: "work"}
	opts := noConfigOpts(t)
	opts.Workflow, opts.Ticket, opts.Dir = "implement", "40", "  "+dir+"\t\n"

	if err := Run(opts, m); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := requireOneRepoDir(t, m); got != dir {
		t.Errorf("repo-dir value = %q, want the trimmed dir %q", got, dir)
	}
}

func TestRunMakesRelativeDirAbsoluteAgainstCwd(t *testing.T) {
	base := t.TempDir()
	t.Chdir(base)
	m := &mockCtrl{session: "work"}
	opts := noConfigOpts(t)
	opts.Workflow, opts.Ticket, opts.Dir = "implement", "40", filepath.Join("repos", "app")

	if err := Run(opts, m); err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := filepath.Join(base, "repos", "app")
	if got := requireOneRepoDir(t, m); got != want {
		t.Errorf("repo-dir value = %q, want %q (relative Dir made absolute against the cwd)", got, want)
	}
}

func TestRunRecordsCwdWhenDirIsUnset(t *testing.T) {
	for _, dir := range []string{"", "   "} {
		t.Run("Dir="+strings.ReplaceAll(dir, " ", "_"), func(t *testing.T) {
			base := t.TempDir()
			t.Chdir(base)
			m := &mockCtrl{session: "work"}
			opts := noConfigOpts(t)
			opts.Workflow, opts.Ticket, opts.Dir = "implement", "40", dir

			if err := Run(opts, m); err != nil {
				t.Fatalf("Run: %v", err)
			}
			if got := requireOneRepoDir(t, m); got != base {
				t.Errorf("repo-dir value = %q, want the working directory %q", got, base)
			}
		})
	}
}

// TestRunRepoDirFailureWarnsButLaunchSucceeds pins AC 1's soft-failure clause:
// the window exists and runs, so a failed repo-dir write only costs the
// window its auto-close and must never surface as an error (let alone
// ErrWindowSpawned, which dispatch treats as a launch failure).
func TestRunRepoDirFailureWarnsButLaunchSucceeds(t *testing.T) {
	setErr := errors.New("tmux set-option exploded")
	m := &mockCtrl{session: "work", optErrByKey: map[string]error{frontend.RepoDirOption: setErr}}
	var warn bytes.Buffer
	opts := noConfigOpts(t)
	opts.Workflow, opts.Ticket, opts.Dir, opts.Warn = "implement", "40", t.TempDir(), &warn

	err := Run(opts, m)
	if err != nil {
		t.Fatalf("Run = %v, want nil: the window was created and a repo-dir failure is only a warning", err)
	}
	if errors.Is(err, ErrWindowSpawned) {
		t.Error("a repo-dir failure must not wrap ErrWindowSpawned")
	}
	if len(m.windows) != 1 {
		t.Errorf("windows = %+v, want the window created", m.windows)
	}
	if len(repoDirCalls(m)) != 1 {
		t.Errorf("repo-dir writes = %+v, want exactly one attempt", repoDirCalls(m))
	}
	msg := warn.String()
	if lines := strings.Split(strings.TrimSpace(msg), "\n"); len(lines) != 1 || lines[0] == "" {
		t.Fatalf("warning = %q, want exactly one line", msg)
	}
	for _, want := range []string{"40-implement", setErr.Error(), "auto-closed"} {
		if !strings.Contains(msg, want) {
			t.Errorf("warning = %q, want it to contain %q", msg, want)
		}
	}
}

// TestRunUnresolvableCwdWarnsButLaunchSucceeds covers the other half of the
// soft-failure clause: the cwd fallback cannot be determined at all.
func TestRunUnresolvableCwdWarnsButLaunchSucceeds(t *testing.T) {
	gone := t.TempDir()
	t.Chdir(gone)
	if err := os.Remove(gone); err != nil {
		t.Fatalf("removing the working directory: %v", err)
	}
	if _, err := os.Getwd(); err == nil {
		t.Skip("this platform still resolves a removed working directory")
	}
	m := &mockCtrl{session: "work"}
	var warn bytes.Buffer
	opts := noConfigOpts(t)
	opts.Workflow, opts.Ticket, opts.Warn = "implement", "40", &warn

	if err := Run(opts, m); err != nil {
		t.Fatalf("Run = %v, want nil: an unresolvable cwd only costs the window its auto-close", err)
	}
	if len(m.windows) != 1 {
		t.Errorf("windows = %+v, want the window created", m.windows)
	}
	if calls := repoDirCalls(m); len(calls) != 0 {
		t.Errorf("repo-dir writes = %+v, want none when the dir cannot be resolved", calls)
	}
	msg := warn.String()
	if lines := strings.Split(strings.TrimSpace(msg), "\n"); len(lines) != 1 || lines[0] == "" {
		t.Fatalf("warning = %q, want exactly one line", msg)
	}
	for _, want := range []string{"40-implement", "auto-closed"} {
		if !strings.Contains(msg, want) {
			t.Errorf("warning = %q, want it to contain %q", msg, want)
		}
	}
}

// TestRunRepoDirWarningDefaultsToStderr pins "nil Warn means os.Stderr".
func TestRunRepoDirWarningDefaultsToStderr(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stderr
	os.Stderr = w
	restored := false
	restore := func() {
		if !restored {
			os.Stderr = orig
			restored = true
		}
	}
	defer restore()

	m := &mockCtrl{session: "work", optErrByKey: map[string]error{frontend.RepoDirOption: errors.New("boom-on-repo-dir")}}
	opts := noConfigOpts(t)
	opts.Workflow, opts.Ticket, opts.Dir = "implement", "40", t.TempDir()
	runErr := Run(opts, m)
	restore()
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	var captured bytes.Buffer
	if _, err := captured.ReadFrom(r); err != nil {
		t.Fatal(err)
	}
	if runErr != nil {
		t.Fatalf("Run: %v", runErr)
	}
	if !strings.Contains(captured.String(), "boom-on-repo-dir") {
		t.Errorf("stderr = %q, want the warning when Opts.Warn is nil", captured.String())
	}
}

// TestRunDryRunRecordsNothing: --dry-run touches no tmux state, so no option
// (including the repo dir) is written and nothing is warned.
func TestRunDryRunRecordsNothing(t *testing.T) {
	m := &mockCtrl{session: "work"}
	var out, warn bytes.Buffer
	opts := noConfigOpts(t)
	opts.Workflow, opts.Ticket, opts.Dir = "implement", "40", t.TempDir()
	opts.DryRun, opts.Out, opts.Warn = true, &out, &warn

	if err := Run(opts, m); err != nil {
		t.Fatal(err)
	}
	if len(m.options) != 0 || len(m.windows) != 0 {
		t.Errorf("dry-run touched tmux: windows=%+v options=%+v", m.windows, m.options)
	}
	if warn.Len() != 0 {
		t.Errorf("dry-run warned: %q", warn.String())
	}
}

// TestRunAutomaticRenameFailureNeverRecordsRepoDir pins the plan assumption
// that the repo dir is written only after automatic-rename succeeds: a failed
// rename keeps today's ErrWindowSpawned error and writes nothing further.
func TestRunAutomaticRenameFailureNeverRecordsRepoDir(t *testing.T) {
	m := &mockCtrl{session: "work", optErrByKey: map[string]error{"automatic-rename": errors.New("rename refused")}}
	opts := noConfigOpts(t)
	opts.Workflow, opts.Ticket, opts.Dir = "implement", "40", t.TempDir()

	err := Run(opts, m)
	if !errors.Is(err, ErrWindowSpawned) {
		t.Fatalf("err = %v, want errors.Is(_, ErrWindowSpawned)", err)
	}
	if calls := repoDirCalls(m); len(calls) != 0 {
		t.Errorf("repo-dir writes = %+v, want none after an automatic-rename failure", calls)
	}
}

// --- Host-Codex adapter probe (#1237 AC 2) ---

// probeCall is one ProbeAdapter invocation.
type probeCall struct{ command, workflow, adapter string }

// recordingProbe returns a ProbeAdapter seam that records its calls and
// returns result.
func recordingProbe(result error, calls *[]probeCall) func(command, workflow, adapter string) error {
	return func(command, workflow, adapter string) error {
		*calls = append(*calls, probeCall{command, workflow, adapter})
		return result
	}
}

func TestRunRefusesHostCodexWhenAdapterUnavailableBeforeSpawn(t *testing.T) {
	var calls []probeCall
	probeErr := errors.Join(ErrAdapterUnavailable, errors.New("probe says no"))
	o := runCase(t, "", false, func(o *Opts) {
		o.Agent, o.Workflow, o.Ticket = "codex", "ci-repair", "42"
		o.SandboxSet, o.Sandbox = true, false
		o.ProbeAdapter = recordingProbe(probeErr, &calls)
	})
	if !errors.Is(o.err, ErrAdapterUnavailable) {
		t.Fatalf("err = %v, want errors.Is(_, ErrAdapterUnavailable)", o.err)
	}
	if errors.Is(o.err, ErrWindowSpawned) {
		t.Errorf("err = %v, must not wrap ErrWindowSpawned: nothing was spawned", o.err)
	}
	assertNothingSpawned(t, o)
	want := probeCall{"codex", "ci-repair", "skills/ci-repair/codex.md"}
	if len(calls) != 1 || calls[0] != want {
		t.Errorf("probe calls = %+v, want [%+v]", calls, want)
	}
}

func TestRunSpawnsHostCodexWhenProbePasses(t *testing.T) {
	var calls []probeCall
	o := runCase(t, "", false, func(o *Opts) {
		o.Agent, o.Workflow, o.Ticket = "codex", "ci-repair", "42"
		o.SandboxSet, o.Sandbox = true, false
		o.ProbeAdapter = recordingProbe(nil, &calls)
	})
	if o.err != nil {
		t.Fatalf("Run: %v", o.err)
	}
	if len(calls) != 1 {
		t.Errorf("probe calls = %+v, want exactly one", calls)
	}
	if len(o.ctrl.windows) != 1 || !o.daemonCalled {
		t.Errorf("windows = %+v, daemonCalled = %v, want one window after a passing probe", o.ctrl.windows, o.daemonCalled)
	}
}

// TestRunProbesTheConfiguredCodexCommandAndPortableAdapter: the probe gets the
// FIRST TOKEN of the resolved host command (a multi-token command keeps its
// flags out), and a built-in whose args the file overrides is still probed.
func TestRunProbesTheConfiguredCodexCommandAndPortableAdapter(t *testing.T) {
	var calls []probeCall
	config := `{"agents":{"codex":{"command":"/opt/bin/codex --profile x","workflows":{"babysit":{"args":["exec","{ticket}"]}}}}}`
	o := runCase(t, config, false, func(o *Opts) {
		o.Agent, o.Workflow, o.Ticket = "codex", "babysit", "42"
		o.SandboxSet, o.Sandbox = true, false
		o.ProbeAdapter = recordingProbe(nil, &calls)
	})
	if o.err != nil {
		t.Fatalf("Run: %v", o.err)
	}
	want := probeCall{"/opt/bin/codex", "babysit", "skills/babysit/SKILL.md"}
	if len(calls) != 1 || calls[0] != want {
		t.Errorf("probe calls = %+v, want [%+v]", calls, want)
	}
}

// TestRunSkipsAdapterProbeOutsideHostCodex: sandbox Codex (explicit and by the
// sandbox-on default), host Claude, dry-run, and user-defined workflows or
// agents never consult the probe. A positive control proves the seam is wired.
func TestRunSkipsAdapterProbeOutsideHostCodex(t *testing.T) {
	custom := `{"agents":{"codex":{"workflows":{"custom":{"args":["x {ticket}"]}}},"acme":{"command":"acme","workflows":{"refine":{"args":["--task","{ticket}"]}}}}}`
	for _, tc := range []struct {
		name   string
		config string
		dryRun bool
		set    func(*Opts)
	}{
		{"sandbox codex (explicit)", "", false, func(o *Opts) {
			o.Agent, o.Workflow, o.SandboxSet, o.Sandbox = "codex", "ci-repair", true, true
		}},
		{"sandbox codex (default on)", "", false, func(o *Opts) { o.Agent, o.Workflow = "codex", "ci-repair" }},
		{"sandbox codex (config on)", `{"sandbox":true}`, false, func(o *Opts) { o.Agent, o.Workflow = "codex", "ci-repair" }},
		{"host claude", "", false, func(o *Opts) {
			o.Agent, o.Workflow, o.SandboxSet, o.Sandbox = "claude", "ci-repair", true, false
		}},
		{"dry-run host codex", "", true, func(o *Opts) {
			o.Agent, o.Workflow, o.SandboxSet, o.Sandbox = "codex", "ci-repair", true, false
		}},
		{"user-defined codex workflow", custom, false, func(o *Opts) {
			o.Agent, o.Workflow, o.SandboxSet, o.Sandbox = "codex", "custom", true, false
		}},
		{"user-defined agent", custom, false, func(o *Opts) {
			o.Agent, o.Workflow, o.SandboxSet, o.Sandbox = "acme", "refine", true, false
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []probeCall
			o := runCase(t, tc.config, tc.dryRun, func(o *Opts) {
				o.Ticket = "42"
				tc.set(o)
				o.ProbeAdapter = recordingProbe(ErrAdapterUnavailable, &calls)
			})
			if o.err != nil {
				t.Fatalf("Run: %v (a refusing probe must not be consulted here)", o.err)
			}
			if len(calls) != 0 {
				t.Errorf("probe was called: %+v", calls)
			}
		})
	}
}

// TestRunDefaultProbeRunsTheConfiguredCodexBinary: with no seam, Run runs the
// real probe against agents.codex.command. A fake codex that lists no plugins
// refuses the launch before any window or daemon.
func TestRunDefaultProbeRunsTheConfiguredCodexBinary(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	f := newFakeCodex(t, pluginList(), "", 0)
	o := runCase(t, `{"agents":{"codex":{"command":"`+f.command+`"}}}`, false, func(o *Opts) {
		o.Agent, o.Workflow, o.Ticket = "codex", "ci-repair", "42"
		o.SandboxSet, o.Sandbox = true, false
	})
	if !errors.Is(o.err, ErrAdapterUnavailable) {
		t.Fatalf("err = %v, want errors.Is(_, ErrAdapterUnavailable)", o.err)
	}
	if !strings.Contains(o.err.Error(), "not installed") {
		t.Errorf("err = %q, want the not-installed class marker", o.err)
	}
	assertNothingSpawned(t, o)
	if calls := f.calls(t); len(calls) != 1 || calls[0] != "plugin list --json" {
		t.Errorf("fake codex calls = %q, want exactly [plugin list --json]", calls)
	}
}

// TestRunAdapterRefusalDoesNotMaskEarlierRefusals: a disabled agent and a
// missing template still refuse with their own sentinels, never the adapter one.
func TestRunAdapterRefusalDoesNotMaskEarlierRefusals(t *testing.T) {
	var calls []probeCall
	for _, tc := range []struct {
		name string
		set  func(*Opts)
		want error
	}{
		{"disabled agent", func(o *Opts) { o.Agent = "opencode" }, ErrAgentDisabled},
		{"missing template", func(o *Opts) { o.Agent, o.Workflow = "codex", "frobnicate" }, ErrMissingTemplate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := runCase(t, "", false, func(o *Opts) {
				o.SandboxSet, o.Sandbox = true, false
				tc.set(o)
				o.ProbeAdapter = recordingProbe(ErrAdapterUnavailable, &calls)
			})
			if !errors.Is(o.err, tc.want) || errors.Is(o.err, ErrAdapterUnavailable) {
				t.Errorf("err = %v, want only %v", o.err, tc.want)
			}
		})
	}
	if len(calls) != 0 {
		t.Errorf("probe was called for an earlier refusal: %+v", calls)
	}
}

// -- #1431: every Controller call goes to one resolved tmux socket -----------

// requireSocketCalls asserts the exact ordered Controller calls Run made and
// that every one of them carried want: the launcher never mixes sockets and
// never falls back to the ambient (empty) one.
func requireSocketCalls(t *testing.T, m *mockCtrl, want string, methods ...string) {
	t.Helper()
	var got []string
	for _, c := range m.socketCalls {
		got = append(got, c.method)
		if c.socket != want {
			t.Errorf("%s targeted socket %q, want %q", c.method, c.socket, want)
		}
	}
	if strings.Join(got, ",") != strings.Join(methods, ",") {
		t.Errorf("Controller calls = %v, want %v", got, methods)
	}
}

// P11: with $TMUX set, the first field of it is the invoking pane's server and
// every call (session lookup, grouped check, window, both window options)
// carries it.
func TestRunTargetsTheInvokingPanesServer(t *testing.T) {
	m := &mockCtrl{session: "work"}
	opts := noConfigOpts(t)
	t.Setenv("TMUX", "/s/a,4242,0")
	opts.Workflow, opts.Ticket = "implement", "40"

	if err := Run(opts, m); err != nil {
		t.Fatalf("Run: %v", err)
	}
	requireSocketCalls(t, m, "/s/a", "CurrentSession", "IsGroupedSession", "NewWindow", "SetWindowOption", "SetWindowOption")
}

// P11: outside tmux (no $TMUX) a run with --session targets the cenci socket
// under the trusted tmux directory, never the default server.
func TestRunHeadlessTargetsTheCenciSocket(t *testing.T) {
	m := &mockCtrl{}
	opts := noConfigOpts(t)
	tmpdir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMUX_TMPDIR", tmpdir)
	opts.Workflow, opts.Ticket, opts.Session = "implement", "40", "work"

	if err := Run(opts, m); err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := filepath.Join(tmpdir, fmt.Sprintf("tmux-%d", os.Getuid()), "cenci")
	requireSocketCalls(t, m, want, "IsGroupedSession", "NewWindow", "SetWindowOption", "SetWindowOption")
}

// An explicit Opts.TmuxSocket (the --tmux-socket flag) wins over $TMUX.
func TestRunExplicitSocketWinsOverTMUX(t *testing.T) {
	m := &mockCtrl{}
	opts := noConfigOpts(t)
	t.Setenv("TMUX", "/s/a,4242,0")
	opts.Workflow, opts.Ticket, opts.Session, opts.TmuxSocket = "implement", "40", "work", "/s/b"

	if err := Run(opts, m); err != nil {
		t.Fatalf("Run: %v", err)
	}
	requireSocketCalls(t, m, "/s/b", "IsGroupedSession", "NewWindow", "SetWindowOption", "SetWindowOption")
}

// --- #1645: the opt-in off leaves every launch byte-identical ---

// TestRunOptInOffOutputsAreGolden pins the dry-run output of the launches the
// opt-in must never change, plus the recorded argv of a real tmux launch and the
// absence of any stderr note. Herdr includes the display label for the agent.
func TestRunOptInOffOutputsAreGolden(t *testing.T) {
	override := `{"agents":{"claude":{"workflows":{"refine":{"args":["--","/custom {ticket}"],"sandboxArgs":["--","/custom {ticket}"]}}}}}`
	for _, tc := range []struct {
		name, config string
		set          func(*Opts)
		want         string
	}{
		{"refine tmux", "", func(o *Opts) { o.Workflow, o.Ticket = "refine", "42" },
			"session: work\nwindow:  42-refine\ncommand: cenci open -- '/cenci:refine 42'\ntemplate: built-in\n"},
		{"refine herdr", "", func(o *Opts) {
			o.Workflow, o.Ticket, o.Backend, o.Dir = "refine", "42", "herdr", "/work/repo"
		}, "backend: herdr\nterminal: 42-refine\ncommand: herdr-core --json run --bg --no-parent --cwd /work/repo --label cenci=42-refine --label cenci.agent=claude -- /bin/sh -c 'if [ -n \"$CENCI_RUN_REPO\" ] && [ \"$GH_REPO\" = \"$CENCI_RUN_REPO\" ]; then unset GH_REPO; fi; unset TMUX TMUX_PANE CENCI_TMUX_SOCKET CENCI_ATTENDED CENCI_ATTENDED_ORIGIN CENCI_STOP_QUESTIONS CENCI_RUN_REPO; if [ -n \"$1\" ]; then export CENCI_ATTENDED=\"$1\" CENCI_ATTENDED_ORIGIN=pinned; fi; if [ -n \"$2\" ]; then export CODEX_HOME=\"$2\"; fi; shift 2; exec \"$@\"' cenci-run '' '' cenci open -- '/cenci:refine 42'\ntemplate: built-in\n"},
		{"implement tmux", "", func(o *Opts) { o.Workflow, o.Ticket = "implement", "42" },
			"session: work\nwindow:  42-implement\ncommand: cenci open -- '/cenci:implement 42'\ntemplate: built-in\n"},
		{"refine codex", "", func(o *Opts) { o.Workflow, o.Ticket, o.Agent = "refine", "42", "codex" },
			"session: work\nwindow:  42-refine\ncommand: cenci open --agent codex -- '$cenci:refine 42'\ntemplate: built-in\n"},
		{"refine unattended", "", func(o *Opts) { o.Workflow, o.Ticket, o.Unattended = "refine", "42", true },
			"session: work\nwindow:  42-refine\ncommand: CENCI_ATTENDED=0 cenci open -- '/cenci:refine 42'\ntemplate: built-in\n"},
		{"refine with a file-overridden template", override, func(o *Opts) { o.Workflow, o.Ticket = "refine", "42" },
			"session: work\nwindow:  42-refine\ncommand: cenci open -- '/custom 42'\ntemplate: built-in\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CENCI_ATTENDED", "")
			want, dir := tc.want, ""
			if tc.name == "refine herdr" {
				// A launch directory git cannot answer for is refused, so the
				// directory is a real repository whose origin is confirmed absent.
				dir = rcRepo(t, "repo", "")
				want = strings.ReplaceAll(want, "/work/repo", dir)
			}
			var warn bytes.Buffer
			o := runCase(t, tc.config, true, func(opts *Opts) {
				opts.Session = "work"
				opts.Warn = &warn
				tc.set(opts)
				if dir != "" {
					opts.Dir = dir
				}
			})
			if o.err != nil {
				t.Fatalf("Run: %v", o.err)
			}
			if o.out != want {
				t.Errorf("dry-run output = %q, want %q", o.out, want)
			}
			if warn.Len() != 0 {
				t.Errorf("stderr = %q, want nothing", warn.String())
			}
		})
	}

	t.Run("refine tmux real launch", func(t *testing.T) {
		var warn bytes.Buffer
		o := runCase(t, "", false, func(opts *Opts) {
			opts.Workflow, opts.Ticket, opts.Session, opts.Warn = "refine", "42", "work", &warn
			opts.Dir = "/work/repo"
		})
		if o.err != nil {
			t.Fatalf("Run: %v", o.err)
		}
		const wantCmd = "cd /work/repo && cenci open -- '/cenci:refine 42'"
		if len(o.ctrl.windows) != 1 || o.ctrl.windows[0] != (winCall{"=work", "42-refine", wantCmd}) {
			t.Errorf("windows = %+v, want one 42-refine window running %q", o.ctrl.windows, wantCmd)
		}
		if warn.Len() != 0 {
			t.Errorf("stderr = %q, want nothing", warn.String())
		}
	})
}

// --- #1645: the --remote-control opt-in ---

const (
	rcWidgetsOrigin = "https://github.com/acme/widgets.git"
	rcWidgetsNote   = `remote-control: requested as "acme/widgets #42" (not a confirmed mobile connection)`
	rcWidgetsPrompt = `'--remote-control=acme/widgets #42' '/cenci:refine 42'`

	// #1704: the implement form of the same launch. Its session name carries the
	// workflow so it never collides with the refine session of the same ticket.
	rcImplementName   = "acme/widgets #42 implement"
	rcImplementNote   = `remote-control: requested as "acme/widgets #42 implement" (not a confirmed mobile connection)`
	rcImplementPrompt = `'--remote-control=acme/widgets #42 implement' '/cenci:implement 42'`

	// The dry run's source line (#1703): where the Remote Control request came from.
	rcSourceFlag   = "remote-control source: flag"
	rcSourceConfig = "remote-control source: config"
	rcSourceOff    = "remote-control source: off"
)

// rcImplementPlainDryRun is the dry-run output of an implement launch in dir that
// requests no Remote Control: no named session, no pin, and the source line `off`.
func rcImplementPlainDryRun(dir string) string {
	return "session: work\nwindow:  42-implement\ncommand: cd " + shellQuote(dir) + " && cenci open -- '/cenci:implement 42'\ntemplate: built-in\n" + rcSourceOff + "\n"
}

// rcRepo creates a git repository named name under a fresh temp directory, with
// an origin remote when origin is non-empty, and returns its absolute path.
func rcRepo(t *testing.T, name, origin string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	rcGit(t, dir, "init")
	if origin != "" {
		rcGit(t, dir, "remote", "add", "origin", origin)
	}
	return dir
}

func rcGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// unpinAttended clears an ambient CENCI_ATTENDED, which a --remote-control launch
// reads: an empty value counts as unset.
func unpinAttended(t *testing.T) { t.Setenv("CENCI_ATTENDED", "") }

// rcCase runs a refine of ticket 42 with the opt-in on from dir, on tmux session
// "work", and returns the outcome and what Run wrote to stderr.
func rcCase(t *testing.T, dir, config string, dryRun bool, set func(*Opts)) (runOutcome, *bytes.Buffer) {
	t.Helper()
	var warn bytes.Buffer
	o := runCase(t, config, dryRun, func(opts *Opts) {
		opts.Workflow, opts.Ticket, opts.Session, opts.Dir = "refine", "42", "work", dir
		opts.RemoteControl, opts.Warn = true, &warn
		opts.Refine = rcSeams(t)
		if set != nil {
			set(opts)
		}
	})
	return o, &warn
}

func requireNoURL(t *testing.T, label, text string) {
	t.Helper()
	if strings.Contains(text, "http") {
		t.Errorf("%s leaks a URL: %q", label, text)
	}
}

// AC1/AC2 and the edge cases: the element sits after `cenci open --`, before the
// prompt, in the dry-run output and the spawned window alike, and the note
// follows the spawn on stderr.
func TestRunRemoteControlNamesTheSessionFromOrigin(t *testing.T) {
	for _, tc := range []struct {
		name, repo, origin, config, ticket, model, tail string
	}{
		{"plain", "repo", rcWidgetsOrigin, "", "42", "", "cenci open -- " + rcWidgetsPrompt},
		{"scp-style origin", "repo", "git@github.com:acme/widgets.git", "", "42", "", "cenci open -- " + rcWidgetsPrompt},
		{"model override", "repo", rcWidgetsOrigin, "", "42", "m", "cenci open --model m -- " + rcWidgetsPrompt},
		{"trailing context", "repo", rcWidgetsOrigin, "", "42 focus on the API", "",
			"cenci open -- '--remote-control=acme/widgets #42' '/cenci:refine 42 focus on the API'"},
		{"file sets only model and command", "repo", rcWidgetsOrigin,
			`{"agents":{"claude":{"command":"my-claude","model":"sonnet"}}}`, "42", "",
			"cenci open --model sonnet -- " + rcWidgetsPrompt},
		{"other repository", "repo", "https://github.com/acme/gadgets.git", "", "42", "",
			"cenci open -- '--remote-control=acme/gadgets #42' '/cenci:refine 42'"},
		{"directory with a space", "my repo", rcWidgetsOrigin, "", "42", "", "cenci open -- " + rcWidgetsPrompt},
	} {
		for _, mode := range runModes() {
			t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
				unpinAttended(t)
				dir := rcRepo(t, tc.repo, tc.origin)
				wantCmd := "cd " + shellQuote(dir) + " && " + tc.tail
				// A real launch reserves first and hands its launch ID to `cenci open`
				// (#1659), assigned after the cd prefix; the dry run reserves nothing.
				wantSpawn := "cd " + shellQuote(dir) + " && CENCI_RUN_LAUNCH_ID=" + rcLaunchID1 + " " + tc.tail
				_, name, _ := strings.Cut(tc.tail, "'--remote-control=")
				name, _, _ = strings.Cut(name, "' ")
				wantNote := `remote-control: requested as "` + name + `" (not a confirmed mobile connection)`

				o, warn := rcCase(t, dir, tc.config, mode.dryRun, func(opts *Opts) {
					opts.Ticket, opts.Model = tc.ticket, tc.model
				})

				if o.err != nil {
					t.Fatalf("Run: %v", o.err)
				}
				requireNoURL(t, "stdout", o.out)
				requireNoURL(t, "stderr", warn.String())
				if mode.dryRun {
					want := "session: work\nwindow:  42-refine\ncommand: " + wantCmd + "\ntemplate: built-in\n" + wantNote + "\n" + rcSourceFlag + "\n"
					if o.out != want {
						t.Errorf("dry-run output = %q, want %q", o.out, want)
					}
					if warn.Len() != 0 {
						t.Errorf("dry-run stderr = %q, want nothing", warn.String())
					}
					return
				}
				if len(o.ctrl.windows) != 1 || o.ctrl.windows[0] != (winCall{"=work", "42-refine", wantSpawn}) {
					t.Errorf("windows = %+v, want one 42-refine window running %q", o.ctrl.windows, wantSpawn)
				}
				if len(o.ctrl.idsWindows) != 1 {
					t.Errorf("NewWindowIDs windows = %+v, want the launch to use the id-returning call", o.ctrl.idsWindows)
				}
				if got := warn.String(); got != wantNote+"\n" {
					t.Errorf("stderr = %q, want the requested note %q", got, wantNote)
				}
				if strings.Contains(o.ctrl.windows[0].cmd, "CENCI_ATTENDED") {
					t.Errorf("command %q pins CENCI_ATTENDED, want it left unset", o.ctrl.windows[0].cmd)
				}
			})
		}
	}
}

// AC1: the Herdr dry-run prints the same line, and the vector ends with the same
// agent argv (the printed command is shell-quoted; the launched argv is not).
func TestRunRemoteControlHerdrDryRun(t *testing.T) {
	unpinAttended(t)
	dir := rcRepo(t, "repo", rcWidgetsOrigin)

	o, warn := rcCase(t, dir, "", true, func(opts *Opts) { opts.Backend = "herdr" })

	if o.err != nil {
		t.Fatalf("Run: %v", o.err)
	}
	wantTail := "cenci open -- " + rcWidgetsPrompt + "\ntemplate: built-in\n" + rcWidgetsNote + "\n" + rcSourceFlag + "\n"
	if !strings.HasPrefix(o.out, "backend: herdr\nterminal: "+rcHerdrRefineTerminal+"\ncommand: herdr-core ") || !strings.HasSuffix(o.out, wantTail) {
		t.Errorf("dry-run output = %q, want a herdr-core command for %s ending %q", o.out, rcHerdrRefineTerminal, wantTail)
	}
	requireNoURL(t, "stdout", o.out)
	if warn.Len() != 0 {
		t.Errorf("dry-run stderr = %q, want nothing", warn.String())
	}
}

// #1800: a Herdr dry run of an ordinary launch names the terminal it would create,
// the repo-scoped name, in the terminal: line and the cenci label, from a local-git
// read alone. The printed command still carries no --name and no launch ID: nothing
// is reserved, spawned or written.
func TestRunHerdrDryRunNamesTheRepoScopedTerminalAndReservesNothing(t *testing.T) {
	h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
	h.ordinary = true

	if _, err := h.run(func(o *Opts) { o.DryRun = true }); err != nil {
		t.Fatalf("Run: %v", err)
	}

	out := h.out.String()
	if !strings.HasPrefix(out, "backend: herdr\nterminal: "+rcHerdrRefineTerminal+"\ncommand: herdr-core ") || !strings.Contains(out, " --label cenci="+rcHerdrRefineTerminal+" ") {
		t.Errorf("dry-run output = %q, want the scoped terminal %s in the terminal line and the cenci label", out, rcHerdrRefineTerminal)
	}
	if strings.Contains(out, "--name") || !strings.Contains(out, "cenci-run '' '' cenci open") {
		t.Errorf("dry-run output = %q, want no --name and no launch-ID script argument", out)
	}
	if calls := h.calls(); len(calls) != 0 {
		t.Errorf("herdr-core calls = %v, want none from a dry run", calls)
	}
	h.requireNoRecordFile()
	if h.placementCalls != 0 || h.ledger.peeks != 0 || len(h.issued) != 0 {
		t.Errorf("placement calls = %d, ledger peeks = %d, launch IDs = %d, want nothing reserved", h.placementCalls, h.ledger.peeks, len(h.issued))
	}
}

// P11/P13: an attended implement launch names the session
// `<owner>/<repo> #<n> implement`, spawns a window named `<n>-implement`, and
// forwards CENCI_ATTENDED=1 as the one command prefix after the cd and the launch
// ID, in the dry run and the real launch alike. The note follows the spawn.
func TestRunRemoteControlImplementNamesTheSessionAndPinsAttended(t *testing.T) {
	for _, tc := range []struct {
		name, attended, ticket, tail string
	}{
		{"plain", "", "42", "CENCI_ATTENDED=1 cenci open -- " + rcImplementPrompt},
		{"inherited CENCI_ATTENDED=1", "1", "42", "CENCI_ATTENDED=1 cenci open -- " + rcImplementPrompt},
		{"trailing context", "", "42 focus on the API", "CENCI_ATTENDED=1 cenci open -- '--remote-control=acme/widgets #42 implement' '/cenci:implement 42 focus on the API'"},
	} {
		for _, mode := range runModes() {
			t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
				unpinAttended(t)
				if tc.attended != "" {
					t.Setenv("CENCI_ATTENDED", tc.attended)
				}
				dir := rcRepo(t, "repo", rcWidgetsOrigin)

				o, warn := rcCase(t, dir, "", mode.dryRun, func(opts *Opts) {
					opts.Workflow, opts.Ticket = "implement", tc.ticket
				})

				if o.err != nil {
					t.Fatalf("Run: %v", o.err)
				}
				requireNoURL(t, "stdout", o.out)
				requireNoURL(t, "stderr", warn.String())
				if mode.dryRun {
					want := "session: work\nwindow:  42-implement\ncommand: cd " + shellQuote(dir) + " && " + tc.tail + "\ntemplate: built-in\n" + rcImplementNote + "\n" + rcSourceFlag + "\n"
					if o.out != want {
						t.Errorf("dry-run output = %q, want %q", o.out, want)
					}
					if warn.Len() != 0 {
						t.Errorf("dry-run stderr = %q, want nothing", warn.String())
					}
					return
				}
				wantSpawn := "cd " + shellQuote(dir) + " && CENCI_RUN_LAUNCH_ID=" + rcLaunchID1 + " " + tc.tail
				if len(o.ctrl.windows) != 1 || o.ctrl.windows[0] != (winCall{"=work", "42-implement", wantSpawn}) {
					t.Errorf("windows = %+v, want one 42-implement window running %q", o.ctrl.windows, wantSpawn)
				}
				if len(o.ctrl.idsWindows) != 1 {
					t.Errorf("NewWindowIDs windows = %+v, want the launch to use the id-returning call", o.ctrl.idsWindows)
				}
				if got := warn.String(); got != rcImplementNote+"\n" {
					t.Errorf("stderr = %q, want the requested note %q", got, rcImplementNote)
				}
			})
		}
	}
}

// P11 on Herdr Core: the dry run prints the implement terminal name and session
// name, and passes the attended pin `1` where the refine launch passes none.
func TestRunRemoteControlImplementHerdrDryRun(t *testing.T) {
	unpinAttended(t)
	dir := rcRepo(t, "repo", rcWidgetsOrigin)

	o, warn := rcCase(t, dir, "", true, func(opts *Opts) { opts.Workflow, opts.Backend = "implement", "herdr" })

	if o.err != nil {
		t.Fatalf("Run: %v", o.err)
	}
	wantTail := "cenci-run 1 '' cenci open -- " + rcImplementPrompt + "\ntemplate: built-in\n" + rcImplementNote + "\n" + rcSourceFlag + "\n"
	if !strings.HasPrefix(o.out, "backend: herdr\nterminal: "+rcHerdrImplementTerminal+"\ncommand: herdr-core ") || !strings.HasSuffix(o.out, wantTail) {
		t.Errorf("dry-run output = %q, want a herdr-core command for %s ending %q", o.out, rcHerdrImplementTerminal, wantTail)
	}
	requireNoURL(t, "stdout", o.out)
	if warn.Len() != 0 {
		t.Errorf("dry-run stderr = %q, want nothing", warn.String())
	}
}

// The note is printed once the window exists, even when a later step fails with
// ErrWindowSpawned; a window that never opens prints none.
func TestRunRemoteControlNotePrintedOnlyAfterWindowOpens(t *testing.T) {
	unpinAttended(t)
	dir := rcRepo(t, "repo", rcWidgetsOrigin)

	t.Run("window spawn fails", func(t *testing.T) {
		unpinAttended(t)
		var warn bytes.Buffer
		opts := noConfigOpts(t)
		opts.Workflow, opts.Ticket, opts.Session, opts.Dir = "refine", "42", "work", dir
		opts.RemoteControl, opts.Warn = true, &warn
		opts.Refine = rcSeams(t)
		m := &mockCtrl{newWindowErr: errors.New("tmux refused")}
		if err := Run(opts, m); err == nil || errors.Is(err, ErrWindowSpawned) {
			t.Fatalf("Run err = %v, want a plain NewWindow failure", err)
		}
		if warn.Len() != 0 {
			t.Errorf("stderr = %q, want no note for a window that never opened", warn.String())
		}
	})
	t.Run("post-spawn failure", func(t *testing.T) {
		unpinAttended(t)
		var warn bytes.Buffer
		opts := noConfigOpts(t)
		opts.Workflow, opts.Ticket, opts.Session, opts.Dir = "refine", "42", "work", dir
		opts.RemoteControl, opts.Warn = true, &warn
		opts.Refine = rcSeams(t)
		m := &mockCtrl{optErrByKey: map[string]error{"automatic-rename": errors.New("tmux refused")}}
		if err := Run(opts, m); !errors.Is(err, ErrWindowSpawned) {
			t.Fatalf("Run err = %v, want ErrWindowSpawned", err)
		}
		if got := warn.String(); got != rcWidgetsNote+"\n" {
			t.Errorf("stderr = %q, want the note: the request was made", got)
		}
	})
}

// AC5: every unsupported combination is refused with the sentinel and a
// one-line message naming the part, before any controller call, daemon start or
// dry-run output, and the ticket text is never echoed.
func TestRunRemoteControlRejectsUnsupportedCombinations(t *testing.T) {
	const (
		prefix          = "--remote-control is not supported "
		wantTicketError = prefix + "without a ticket whose first word is a positive integer"
		wantOverride    = prefix + "with a config file that overrides agents.claude.workflows.refine or agents.claude.sandboxCommand"

		// #1704: the implement form is refused for the same reasons, and its template
		// refusal names the implement template.
		wantOverrideImplement = prefix + "with a config file that overrides agents.claude.workflows.implement or agents.claude.sandboxCommand"
	)
	setTicket := func(ticket string) func(*Opts) { return func(o *Opts) { o.Ticket = ticket } }
	// asImplement turns a refine row into the implement launch of the same ticket.
	asImplement := func(set func(*Opts)) func(*Opts) {
		return func(o *Opts) {
			o.Workflow = "implement"
			if set != nil {
				set(o)
			}
		}
	}
	for _, tc := range []struct {
		name, config, attended string
		set                    func(*Opts)
		want                   string
	}{
		{"unattended", "", "", func(o *Opts) { o.Unattended = true }, prefix + "with --unattended"},
		{"--no-sandbox", "", "", func(o *Opts) { o.SandboxSet, o.Sandbox = true, false }, prefix + "without the sandbox (--no-sandbox)"},
		{"sandbox false in config", `{"sandbox":false}`, "", nil, prefix + `without the sandbox ("sandbox": false in @CONFIG@)`},
		{"--agent codex", "", "", func(o *Opts) { o.Agent = "codex" }, prefix + `with agent "codex" (Claude only)`},
		{"defaultAgent codex", `{"defaultAgent":"codex"}`, "", nil, prefix + `with agent "codex" (Claude only)`},
		// Only refine and implement may request Remote Control; any other workflow is
		// refused, whatever agent it would run on.
		{"workflow review", "", "", func(o *Opts) { o.Workflow = "review" }, prefix + `with workflow "review" (refine and implement only)`},
		{"workflow ci-repair", "", "", func(o *Opts) { o.Workflow = "ci-repair" }, prefix + `with workflow "ci-repair" (refine and implement only)`},
		{"no ticket", "", "", setTicket(""), wantTicketError},
		{"blank ticket", "", "", setTicket("   "), wantTicketError},
		{"non-numeric ticket", "", "", setTicket("fix-login"), wantTicketError},
		{"zero ticket", "", "", setTicket("0"), wantTicketError},
		{"all-zero ticket", "", "", setTicket("000 x"), wantTicketError},
		{"hash ticket", "", "", setTicket("#42"), wantTicketError},
		{"negative ticket", "", "", setTicket("-1"), wantTicketError},
		{"non-ASCII digits", "", "", setTicket("４２"), wantTicketError},
		{"digits then letters", "", "", setTicket("42x"), wantTicketError},
		{"args override", `{"agents":{"claude":{"workflows":{"refine":{"args":["--","/mine {ticket}"]}}}}}`, "", nil, wantOverride},
		{"sandboxArgs override", `{"agents":{"claude":{"workflows":{"refine":{"sandboxArgs":["--","/mine {ticket}"]}}}}}`, "", nil, wantOverride},
		{"sandboxCommand override", `{"agents":{"claude":{"sandboxCommand":"my open"}}}`, "", nil, wantOverride},
		{"inherited CENCI_ATTENDED=0", "", "0", nil, prefix + "with an inherited CENCI_ATTENDED other than 1"},
		{"inherited CENCI_ATTENDED=true", "", "true", nil, prefix + "with an inherited CENCI_ATTENDED other than 1"},

		// P12: the implement form has refine's checks.
		{"implement unattended", "", "", asImplement(func(o *Opts) { o.Unattended = true }), prefix + "with --unattended"},
		{"implement --no-sandbox", "", "", asImplement(func(o *Opts) { o.SandboxSet, o.Sandbox = true, false }), prefix + "without the sandbox (--no-sandbox)"},
		{"implement sandbox false in config", `{"sandbox":false}`, "", asImplement(nil), prefix + `without the sandbox ("sandbox": false in @CONFIG@)`},
		{"implement --agent codex", "", "", asImplement(func(o *Opts) { o.Agent = "codex" }), prefix + `with agent "codex" (Claude only)`},
		{"implement no ticket", "", "", asImplement(setTicket("")), wantTicketError},
		{"implement non-numeric ticket", "", "", asImplement(setTicket("fix-login")), wantTicketError},
		{"implement args override", `{"agents":{"claude":{"workflows":{"implement":{"args":["--","/mine {ticket}"]}}}}}`, "", asImplement(nil), wantOverrideImplement},
		{"implement sandboxArgs override", `{"agents":{"claude":{"workflows":{"implement":{"sandboxArgs":["--","/mine {ticket}"]}}}}}`, "", asImplement(nil), wantOverrideImplement},
		{"implement sandboxCommand override", `{"agents":{"claude":{"sandboxCommand":"my open"}}}`, "", asImplement(nil), wantOverrideImplement},
		{"implement inherited CENCI_ATTENDED=0", "", "0", asImplement(nil), prefix + "with an inherited CENCI_ATTENDED other than 1"},
		{"implement inherited CENCI_ATTENDED=true", "", "true", asImplement(nil), prefix + "with an inherited CENCI_ATTENDED other than 1"},
	} {
		for _, mode := range runModes() {
			t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
				unpinAttended(t)
				if tc.attended != "" {
					t.Setenv("CENCI_ATTENDED", tc.attended)
				}
				dir := rcRepo(t, "repo", rcWidgetsOrigin)

				o, warn := rcCase(t, dir, tc.config, mode.dryRun, tc.set)

				if !errors.Is(o.err, ErrRemoteControlUnsupported) || errors.Is(o.err, ErrWindowSpawned) {
					t.Fatalf("Run err = %v, want ErrRemoteControlUnsupported and not ErrWindowSpawned", o.err)
				}
				want := strings.ReplaceAll(tc.want, "@CONFIG@", o.configPath)
				if o.err.Error() != want {
					t.Errorf("error = %q, want %q", o.err.Error(), want)
				}
				assertNothingSpawned(t, o)
				if len(o.ctrl.socketCalls) != 0 {
					t.Errorf("Controller calls = %+v, want none", o.ctrl.socketCalls)
				}
				if warn.Len() != 0 {
					t.Errorf("stderr = %q, want nothing", warn.String())
				}
			})
		}
	}
}

// Accepted look-alikes: an inherited CENCI_ATTENDED of 1 or an empty one, and a
// file that overrides only the host command or the model.
func TestRunRemoteControlAcceptsAttendedAndNonOverridingFiles(t *testing.T) {
	for _, tc := range []struct{ name, attended, config string }{
		{"CENCI_ATTENDED=1", "1", ""},
		{"CENCI_ATTENDED empty", "", ""},
		{"file overrides only the host command", "", `{"agents":{"claude":{"command":"my-claude"}}}`},
		{"file overrides only the model", "", `{"agents":{"claude":{"model":"sonnet"}}}`},
		{"file adds another workflow", "", `{"agents":{"claude":{"workflows":{"mine":{"args":["--","x"]}}}}}`},
		// Each workflow checks its own template: an implement override does not make a
		// refine launch ineligible.
		{"file overrides only the implement template", "", `{"agents":{"claude":{"workflows":{"implement":{"args":["--","/mine {ticket}"]}}}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CENCI_ATTENDED", tc.attended)
			dir := rcRepo(t, "repo", rcWidgetsOrigin)
			o, _ := rcCase(t, dir, tc.config, false, nil)
			if o.err != nil {
				t.Fatalf("Run: %v", o.err)
			}
			if len(o.ctrl.windows) != 1 {
				t.Errorf("windows = %+v, want one", o.ctrl.windows)
			}
		})
	}
}

// A refusal precedes the Herdr launcher lookup too: it never reaches herdr-core.
func TestRunRemoteControlRefusalPrecedesHerdrLookup(t *testing.T) {
	unpinAttended(t)
	dir := rcRepo(t, "repo", rcWidgetsOrigin)
	t.Setenv("PATH", t.TempDir())

	o, _ := rcCase(t, dir, "", false, func(opts *Opts) { opts.Backend, opts.Unattended = "herdr", true })

	if !errors.Is(o.err, ErrRemoteControlUnsupported) {
		t.Fatalf("Run err = %v, want ErrRemoteControlUnsupported before any launcher lookup", o.err)
	}
	assertNothingSpawned(t, o)
}

// AC6/AC10: a missing or unparsable GitHub origin, or no repository at all, fails
// closed with one fixed message that carries no URL, in dry-run and real runs,
// and never counts as an unsupported combination or a spawned window.
func TestRunRemoteControlNeedsAGitHubOrigin(t *testing.T) {
	const want = "--remote-control needs the repository's GitHub origin remote (owner/repo) to name the session"
	for _, tc := range []struct {
		name string
		dir  func(t *testing.T) string
	}{
		{"no origin remote", func(t *testing.T) string { return rcRepo(t, "repo", "") }},
		{"unparsable origin", func(t *testing.T) string { return rcRepo(t, "repo", "https://user:secret@example.com/onlyone") }},
		{"not a repository", func(t *testing.T) string { return t.TempDir() }},
	} {
		for _, backend := range []string{"", "herdr"} {
			for _, mode := range runModes() {
				t.Run(tc.name+"/"+backend+"/"+mode.name, func(t *testing.T) {
					unpinAttended(t)
					o, warn := rcCase(t, tc.dir(t), "", mode.dryRun, func(opts *Opts) { opts.Backend = backend })

					if o.err == nil || o.err.Error() != want {
						t.Fatalf("Run err = %v, want %q", o.err, want)
					}
					if errors.Is(o.err, ErrRemoteControlUnsupported) || errors.Is(o.err, ErrWindowSpawned) {
						t.Errorf("Run err = %v, want neither ErrRemoteControlUnsupported nor ErrWindowSpawned", o.err)
					}
					requireNoURL(t, "error", o.err.Error())
					if strings.Contains(o.err.Error(), "secret") {
						t.Errorf("error %q leaks credential text", o.err)
					}
					assertNothingSpawned(t, o)
					if len(o.ctrl.socketCalls) != 0 {
						t.Errorf("Controller calls = %+v, want none", o.ctrl.socketCalls)
					}
					if warn.Len() != 0 {
						t.Errorf("stderr = %q, want nothing", warn.String())
					}
				})
			}
		}
	}
}

// --- #1703: remoteControl.refine, the host config's default request ---

// rcKeyOn is the host run config key that asks refine runs for Remote Control.
const rcKeyOn = `"remoteControl":{"refine":true}`

// rcConfigBody is a host run config with remoteControl.refine true plus extra
// top-level keys (a JSON fragment, or "").
func rcConfigBody(extra string) string {
	if extra == "" {
		return "{" + rcKeyOn + "}"
	}
	return "{" + rcKeyOn + "," + extra + "}"
}

// requireOneOffLine pins what a soft refusal prints: exactly one stderr line, the
// `remote-control: off:` line with the given reason, and nothing else.
func requireOneOffLine(t *testing.T, w *rcWorld, reason string) {
	t.Helper()
	got := w.warn.String()
	if n := strings.Count(got, "remote-control: off:"); n != 1 {
		t.Errorf("stderr = %q holds %d off lines, want exactly one", got, n)
	}
	if want := "remote-control: off: " + reason + "\n"; got != want {
		t.Errorf("stderr = %q, want exactly %q", got, want)
	}
	requireNoURL(t, "stderr", got)
}

// requireRanWithoutRemoteControl pins the soft path's launch: one plain window
// with no session name and no launch ID, no reservation and no record, and the
// zero result.
func requireRanWithoutRemoteControl(t *testing.T, w *rcWorld, res RemoteResult) {
	t.Helper()
	w.requireWindows(0)
	if len(w.ctrl.windows) != 1 {
		t.Fatalf("windows = %+v, want one plain launch", w.ctrl.windows)
	}
	if cmd := w.ctrl.windows[0].cmd; strings.Contains(cmd, "--remote-control") || strings.Contains(cmd, "CENCI_RUN_LAUNCH_ID") {
		t.Errorf("window command = %q, want no Remote Control element and no launch ID", cmd)
	}
	w.requireNoRecordFile()
	if w.ledger.peeks != 0 || w.placementCalls != 0 || len(w.issued) != 0 {
		t.Errorf("ledger peeks = %d, placement calls = %d, launch IDs = %d, want nothing reserved", w.ledger.peeks, w.placementCalls, len(w.issued))
	}
	if res.RequestedBy != "" || res.State != StateUnknown || res.SessionName != "" {
		t.Errorf("result = %+v, want the zero result of a run that did not request Remote Control", res)
	}
}

// P1: a config request on an eligible launch reserves the run, names the session
// in the argv and prints the requested note, as the flag does.
func TestRunConfigRemoteControlRequestsItForAnEligibleRefine(t *testing.T) {
	w := newRCWorld(t)

	res, err := w.run(w.cenciRun(rcConfigBody(""), nil))

	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	requireState(t, res, StateLaunched)
	if res.RequestedBy != RequestedByConfig {
		t.Errorf("requestedBy = %q, want %q", res.RequestedBy, RequestedByConfig)
	}
	w.requireWindows(1)
	if cmd := w.ctrl.idsWindows[0].cmd; !strings.HasSuffix(cmd, "cenci open -- "+rcWidgetsPrompt) {
		t.Errorf("window command = %q, want the named session before the prompt", cmd)
	}
	if got := w.warn.String(); got != rcWidgetsNote+"\n" {
		t.Errorf("stderr = %q, want only the requested note %q", got, rcWidgetsNote)
	}
	if _, err := os.Stat(w.storeDir); err != nil {
		t.Errorf("the refine-run store directory: %v, want a reservation written", err)
	}
}

// P2: every ineligible launch runs without Remote Control, prints exactly one
// off line naming the reason, reserves and records nothing, and is no error.
func TestRunConfigRemoteControlIneligibleLaunchRunsWithoutItAndSaysWhy(t *testing.T) {
	const originReason = "no GitHub origin remote (owner/repo) to name the session"
	for _, tc := range []struct {
		name, config, attended string
		tweak                  func(t *testing.T, o *Opts)
		reason                 string
	}{
		{"agent codex", rcConfigBody(""), "", func(_ *testing.T, o *Opts) { o.Agent = "codex" }, `not supported with agent "codex" (Claude only)`},
		{"defaultAgent codex", rcConfigBody(`"defaultAgent":"codex"`), "", nil, `not supported with agent "codex" (Claude only)`},
		{"unattended", rcConfigBody(""), "", func(_ *testing.T, o *Opts) { o.Unattended = true }, "not supported with --unattended"},
		{"--no-sandbox", rcConfigBody(""), "", func(_ *testing.T, o *Opts) { o.SandboxSet, o.Sandbox = true, false }, "not supported without the sandbox (--no-sandbox)"},
		{"sandbox false in config", rcConfigBody(`"sandbox":false`), "", nil, `not supported without the sandbox ("sandbox": false in @CONFIG@)`},
		{"non-numeric ticket", rcConfigBody(""), "", func(_ *testing.T, o *Opts) { o.Ticket = "fix-login" }, "not supported without a ticket whose first word is a positive integer"},
		{"refine template override", rcConfigBody(`"agents":{"claude":{"workflows":{"refine":{"args":["--","/mine {ticket}"]}}}}`), "", nil,
			"not supported with a config file that overrides agents.claude.workflows.refine or agents.claude.sandboxCommand"},
		{"sandboxCommand override", rcConfigBody(`"agents":{"claude":{"sandboxCommand":"my open"}}`), "", nil,
			"not supported with a config file that overrides agents.claude.workflows.refine or agents.claude.sandboxCommand"},
		{"inherited CENCI_ATTENDED=0", rcConfigBody(""), "0", nil, "not supported with an inherited CENCI_ATTENDED other than 1"},
		{"no GitHub origin", rcConfigBody(""), "", func(t *testing.T, o *Opts) { o.Dir = rcRepo(t, "repo", "") }, originReason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newRCWorld(t)
			if tc.attended != "" {
				t.Setenv("CENCI_ATTENDED", tc.attended)
			}
			var configPath string

			res, err := w.run(w.cenciRun(tc.config, func(o *Opts) {
				configPath = o.ConfigPath
				if tc.tweak != nil {
					tc.tweak(t, o)
				}
			}))

			if err != nil {
				t.Fatalf("Run: %v, want a plain launch: a config request that cannot be honored is not an error", err)
			}
			requireOneOffLine(t, w, strings.ReplaceAll(tc.reason, "@CONFIG@", configPath))
			requireRanWithoutRemoteControl(t, w, res)
		})
	}
}

// P2 under --dry-run: the same one off line, and the dry run says the request
// source is off (P7).
func TestRunConfigRemoteControlIneligibleDryRunSaysOffOnBothStreams(t *testing.T) {
	w := newRCWorld(t)

	_, err := w.run(w.cenciRun(rcConfigBody(""), func(o *Opts) { o.DryRun, o.Unattended = true, true }))

	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	requireOneOffLine(t, w, "not supported with --unattended")
	if !strings.HasSuffix(w.out.String(), "\n"+rcSourceOff+"\n") || strings.Contains(w.out.String(), "requested as") {
		t.Errorf("dry-run output = %q, want it to end with %q and name no requested session", w.out.String(), rcSourceOff)
	}
	w.requireWindows(0)
	w.requireNoRecordFile()
}

// P4/P25: --no-remote-control wins over the key, prints nothing on stderr and, as
// a dry run, says the source is off. With the key off it launches as it always did.
func TestRunNoRemoteControlLaunchesPlainWhateverTheKeySays(t *testing.T) {
	for _, tc := range []struct{ name, config string }{
		{"key on", rcConfigBody("")},
		{"key off", `{"remoteControl":{"refine":false}}`},
		{"key absent", `{}`},
	} {
		for _, mode := range runModes() {
			t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
				w := newRCWorld(t)

				res, err := w.run(w.cenciRun(tc.config, func(o *Opts) { o.NoRemoteControl, o.DryRun = true, mode.dryRun }))

				if err != nil {
					t.Fatalf("Run: %v", err)
				}
				if w.warn.Len() != 0 {
					t.Errorf("stderr = %q, want nothing: no request, no off line", w.warn.String())
				}
				w.requireWindows(0)
				w.requireNoRecordFile()
				if res.RequestedBy != "" || w.ledger.peeks != 0 || w.placementCalls != 0 {
					t.Errorf("result = %+v, ledger peeks = %d, placement calls = %d, want nothing reserved", res, w.ledger.peeks, w.placementCalls)
				}
				if mode.dryRun {
					want := "session: work\nwindow:  42-refine\ncommand: cd " + shellQuote(w.dir) + " && cenci open -- '/cenci:refine 42'\ntemplate: built-in\n" + rcSourceOff + "\n"
					if got := w.out.String(); got != want {
						t.Errorf("dry-run output = %q, want %q", got, want)
					}
					return
				}
				if len(w.ctrl.windows) != 1 || strings.Contains(w.ctrl.windows[0].cmd, "--remote-control") {
					t.Errorf("windows = %+v, want one plain launch", w.ctrl.windows)
				}
			})
		}
	}
}

// P3: an explicit --remote-control stays strict whatever the key says: the same
// refusals and messages as without a config, nothing spawned and no off line.
func TestRunExplicitRemoteControlStaysStrictWhateverTheKeySays(t *testing.T) {
	for _, key := range []struct{ name, config string }{
		{"key on", rcConfigBody("")},
		{"key off", `{"remoteControl":{"refine":false}}`},
		{"key absent", `{}`},
	} {
		for _, tc := range []struct {
			name  string
			tweak func(t *testing.T, o *Opts)
			want  string
		}{
			{"unattended", func(_ *testing.T, o *Opts) { o.Unattended = true }, "--remote-control is not supported with --unattended"},
			{"agent codex", func(_ *testing.T, o *Opts) { o.Agent = "codex" }, `--remote-control is not supported with agent "codex" (Claude only)`},
			{"no GitHub origin", func(t *testing.T, o *Opts) { o.Dir = rcRepo(t, "repo", "") },
				"--remote-control needs the repository's GitHub origin remote (owner/repo) to name the session"},
		} {
			t.Run(key.name+"/"+tc.name, func(t *testing.T) {
				w := newRCWorld(t)

				_, err := w.run(w.cenciRun(key.config, func(o *Opts) {
					o.RemoteControl = true
					tc.tweak(t, o)
				}))

				if err == nil || err.Error() != tc.want {
					t.Fatalf("Run err = %v, want %q", err, tc.want)
				}
				if tc.name != "no GitHub origin" && !errors.Is(err, ErrRemoteControlUnsupported) {
					t.Errorf("Run err = %v, want ErrRemoteControlUnsupported", err)
				}
				if len(w.ctrl.windows) != 0 || len(w.ctrl.socketCalls) != 0 || w.warn.Len() != 0 {
					t.Errorf("windows = %+v, controller calls = %+v, stderr = %q, want nothing spawned and no off line", w.ctrl.windows, w.ctrl.socketCalls, w.warn.String())
				}
				w.requireNoRecordFile()
			})
		}
	}

	t.Run("flag with the key off still launches and says flag", func(t *testing.T) {
		w := newRCWorld(t)

		res, err := w.run(w.cenciRun(`{"remoteControl":{"refine":false}}`, func(o *Opts) { o.RemoteControl = true }))

		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		requireState(t, res, StateLaunched)
		if res.RequestedBy != RequestedByFlag {
			t.Errorf("requestedBy = %q, want %q", res.RequestedBy, RequestedByFlag)
		}
	})
}

// Defensive: the CLI exits 2 before Run for both flags, but Run itself refuses
// the pair rather than picking one.
func TestRunRefusesRemoteControlTogetherWithNoRemoteControl(t *testing.T) {
	w := newRCWorld(t)

	_, err := w.run(w.cenciRun(rcConfigBody(""), func(o *Opts) { o.RemoteControl, o.NoRemoteControl = true, true }))

	if err == nil || !strings.Contains(err.Error(), "--no-remote-control") || errors.Is(err, ErrWindowSpawned) {
		t.Fatalf("Run err = %v, want a refusal naming both flags that does not wrap ErrWindowSpawned", err)
	}
	if len(w.ctrl.windows) != 0 || len(w.ctrl.socketCalls) != 0 || w.warn.Len() != 0 {
		t.Errorf("windows = %+v, controller calls = %+v, stderr = %q, want nothing", w.ctrl.windows, w.ctrl.socketCalls, w.warn.String())
	}
	w.requireNoRecordFile()
}

// P7/P23: with RequireRemoteControl (`--json`) a launch that no request reaches,
// or whose config request is ineligible, is refused before anything is spawned
// or reserved, and says why. No off line is printed: the error carries the reason.
func TestRunRequireRemoteControlRefusesALaunchThatRequestsNone(t *testing.T) {
	for _, tc := range []struct {
		name, config string
		tweak        func(t *testing.T, o *Opts)
		want         []string
	}{
		{"key absent", `{}`, nil, []string{"--remote-control", "remoteControl.refine"}},
		{"key false", `{"remoteControl":{"refine":false}}`, nil, []string{"--remote-control", "remoteControl.refine"}},
		{"--no-remote-control with the key on", rcConfigBody(""), func(_ *testing.T, o *Opts) { o.NoRemoteControl = true }, []string{"--no-remote-control"}},
		{"other workflow with the key on", rcConfigBody(""), func(_ *testing.T, o *Opts) { o.Workflow = "review" }, []string{"--remote-control"}},
		{"ineligible: unattended", rcConfigBody(""), func(_ *testing.T, o *Opts) { o.Unattended = true }, []string{"not supported with --unattended"}},
		{"ineligible: no GitHub origin", rcConfigBody(""), func(t *testing.T, o *Opts) { o.Dir = rcRepo(t, "repo", "") },
			[]string{"no GitHub origin remote (owner/repo) to name the session"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newRCWorld(t)

			_, err := w.run(w.cenciRun(tc.config, func(o *Opts) {
				o.RequireRemoteControl = true
				if tc.tweak != nil {
					tc.tweak(t, o)
				}
			}))

			if !errors.Is(err, ErrRemoteControlRequired) || errors.Is(err, ErrWindowSpawned) || errors.Is(err, ErrRemoteControlUnsupported) {
				t.Fatalf("Run err = %v, want ErrRemoteControlRequired only", err)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %q, want it to name %q", err, want)
				}
			}
			requireNoURL(t, "error", err.Error())
			if len(w.ctrl.windows) != 0 || len(w.ctrl.socketCalls) != 0 || w.warn.Len() != 0 {
				t.Errorf("windows = %+v, controller calls = %+v, stderr = %q, want nothing spawned and no off line", w.ctrl.windows, w.ctrl.socketCalls, w.warn.String())
			}
			w.requireNoRecordFile()
			if w.ledger.peeks != 0 || w.placementCalls != 0 || len(w.issued) != 0 {
				t.Errorf("ledger peeks = %d, placement calls = %d, launch IDs = %d, want nothing reserved", w.ledger.peeks, w.placementCalls, len(w.issued))
			}
		})
	}

	for _, tc := range []struct {
		name, config, requestedBy string
		flag                      bool
	}{
		{"config request", rcConfigBody(""), RequestedByConfig, false},
		{"flag", `{}`, RequestedByFlag, true},
	} {
		t.Run("accepted: "+tc.name, func(t *testing.T) {
			w := newRCWorld(t)

			res, err := w.run(w.cenciRun(tc.config, func(o *Opts) { o.RequireRemoteControl, o.RemoteControl = true, tc.flag }))

			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			requireState(t, res, StateLaunched)
			if res.RequestedBy != tc.requestedBy {
				t.Errorf("requestedBy = %q, want %q", res.RequestedBy, tc.requestedBy)
			}
		})
	}
}

// #1743: on Herdr Core, RequireRemoteControl (`--json`) follows the tracking
// decision instead of the Remote Control request: every tracked refine or implement
// launch is accepted with requestedBy none when nothing requested Remote Control,
// including a config request the launch declined (agent codex, --unattended), which
// launches and prints the off line where tmux refuses it. An untracked launch and a
// tracked workflow other than refine and implement are refused before anything is
// reserved or spawned.
func TestRunRequireRemoteControlOnHerdrFollowsTheTrackingDecision(t *testing.T) {
	for _, tc := range []struct {
		name, config string
		set          func(t *testing.T, o *Opts)
		refusal      string // empty: accepted
		offLine      bool
	}{
		{"accepted: ordinary refine", `{}`, nil, "", false},
		{"accepted: ordinary implement", `{}`, func(_ *testing.T, o *Opts) { o.Workflow = "implement" }, "", false},
		{"accepted: --no-remote-control with the key on", rcConfigBody(""), func(_ *testing.T, o *Opts) { o.NoRemoteControl = true }, "", false},
		{"accepted: config request declined for agent codex", rcConfigBody(""), func(_ *testing.T, o *Opts) { o.Agent = "codex" }, "", true},
		{"accepted: config request declined for --unattended", rcConfigBody(""), func(_ *testing.T, o *Opts) { o.Unattended = true }, "", true},
		{"refused: free-text ticket", `{}`, func(_ *testing.T, o *Opts) { o.Ticket = "tidy the readme" }, "untracked", false},
		{"refused: no GitHub origin", `{}`, func(t *testing.T, o *Opts) { o.Dir = rcRepo(t, "repo", "") }, "untracked", false},
		{"accepted: tracked ci-repair", `{}`, func(_ *testing.T, o *Opts) { o.Workflow = "ci-repair" }, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
			h.ordinary = true

			res, err := h.run(h.cenciRun(tc.config, func(o *Opts) {
				o.RequireRemoteControl = true
				if tc.set != nil {
					tc.set(t, o)
				}
			}))

			if tc.refusal != "" {
				if !errors.Is(err, ErrRemoteControlRequired) || errors.Is(err, ErrWindowSpawned) ||
					!strings.Contains(err.Error(), "--json needs a tracked run") || !strings.Contains(err.Error(), tc.refusal) {
					t.Fatalf("Run err = %v, want ErrRemoteControlRequired naming %q", err, tc.refusal)
				}
				if calls := h.calls(); len(calls) != 0 || h.ledger.peeks != 0 || len(h.issued) != 0 {
					t.Errorf("herdr-core calls = %v, ledger peeks = %d, launch IDs = %d, want nothing reserved or spawned", calls, h.ledger.peeks, len(h.issued))
				}
				h.requireNoRecordFile()
				return
			}
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			requireState(t, res, StateLaunched)
			if res.RequestedBy != RequestedByNone || res.SessionName != "" {
				t.Errorf("requestedBy = %q, session = %q, want none and no session", res.RequestedBy, res.SessionName)
			}
			if got := strings.Contains(h.warn.String(), "remote-control: off: "); got != tc.offLine {
				t.Errorf("stderr = %q, want the off line: %v", h.warn.String(), tc.offLine)
			}
		})
	}
}

// P24: the keys mean refine and implement only (#1704). Another workflow prints no
// remote-control text, in a dry run or a real one, and reserves nothing, whichever
// key is on.
func TestRunConfigRemoteControlHasNoEffectOnOtherWorkflows(t *testing.T) {
	for _, tc := range []struct{ workflow, agent string }{
		{"review", "codex"}, // Claude has no review template
	} {
		for _, mode := range runModes() {
			t.Run(tc.workflow+"/"+mode.name, func(t *testing.T) {
				w := newRCWorld(t)

				res, err := w.run(w.cenciRun(`{"remoteControl":{"refine":true,"implement":true}}`, func(o *Opts) {
					o.Workflow, o.Agent, o.DryRun = tc.workflow, tc.agent, mode.dryRun
				}))

				if err != nil {
					t.Fatalf("Run: %v", err)
				}
				if w.warn.Len() != 0 || strings.Contains(w.out.String(), "remote-control") {
					t.Errorf("stderr = %q, stdout = %q, want no remote-control text", w.warn.String(), w.out.String())
				}
				w.requireWindows(0)
				w.requireNoRecordFile()
				if res.RequestedBy != "" || w.ledger.peeks != 0 || w.placementCalls != 0 {
					t.Errorf("result = %+v, ledger peeks = %d, placement calls = %d, want nothing reserved", res, w.ledger.peeks, w.placementCalls)
				}
				if !mode.dryRun && len(w.ctrl.windows) != 1 {
					t.Errorf("windows = %+v, want the plain launch", w.ctrl.windows)
				}
			})
		}
	}
}

// P15 and decision 1: each workflow reads only its own key (#1704). A config that
// sets implement alone requests nothing for a refine run (no argv element, no note,
// no record, source off), and requests Remote Control for an implement run exactly
// as remoteControl.refine does for refine. A config that sets refine alone requests
// nothing for an implement run.
func TestRunConfigRemoteControlKeysAreReadPerWorkflow(t *testing.T) {
	const implementOnly = `{"remoteControl":{"implement":true}}`

	for _, mode := range runModes() {
		t.Run("refine/"+mode.name, func(t *testing.T) {
			w := newRCWorld(t)

			res, err := w.run(w.cenciRun(implementOnly, func(o *Opts) { o.DryRun = mode.dryRun }))

			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if w.warn.Len() != 0 {
				t.Errorf("stderr = %q, want nothing: implement alone is no request and no off line", w.warn.String())
			}
			if mode.dryRun {
				if got := w.out.String(); !strings.HasSuffix(got, "\n"+rcSourceOff+"\n") || strings.Contains(got, "requested as") || strings.Contains(got, "--remote-control") {
					t.Errorf("dry-run output = %q, want it to end with %q and name no requested session", got, rcSourceOff)
				}
				w.requireWindows(0)
				w.requireNoRecordFile()
				if res.RequestedBy != "" || w.ledger.peeks != 0 || w.placementCalls != 0 || len(w.issued) != 0 {
					t.Errorf("result = %+v, ledger peeks = %d, placement calls = %d, launch IDs = %d, want nothing reserved", res, w.ledger.peeks, w.placementCalls, len(w.issued))
				}
				return
			}
			requireRanWithoutRemoteControl(t, w, res)
		})

		t.Run("implement with the implement key/"+mode.name, func(t *testing.T) {
			w := newRCWorld(t)

			res, err := w.run(w.cenciRun(implementOnly, func(o *Opts) { o.Workflow, o.DryRun = "implement", mode.dryRun }))

			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if mode.dryRun {
				want := "session: work\nwindow:  42-implement\ncommand: cd " + shellQuote(w.dir) + " && CENCI_ATTENDED=1 cenci open -- " + rcImplementPrompt +
					"\ntemplate: built-in\n" + rcImplementNote + "\n" + rcSourceConfig + "\n"
				if got := w.out.String(); got != want {
					t.Errorf("dry-run output = %q, want %q", got, want)
				}
				if w.warn.Len() != 0 {
					t.Errorf("dry-run stderr = %q, want nothing", w.warn.String())
				}
				w.requireWindows(0)
				w.requireNoRecordFile()
				return
			}
			requireState(t, res, StateLaunched)
			if res.RequestedBy != RequestedByConfig || res.Workflow != "implement" || res.SessionName != rcImplementName {
				t.Errorf("result = %+v, want a config-requested implement run named %q", res, rcImplementName)
			}
			w.requireWindows(1)
			if cmd := w.ctrl.idsWindows[0].cmd; !strings.HasSuffix(cmd, "CENCI_ATTENDED=1 cenci open -- "+rcImplementPrompt) {
				t.Errorf("window command = %q, want the attended pin and the named session before the prompt", cmd)
			}
			if got := w.warn.String(); got != rcImplementNote+"\n" {
				t.Errorf("stderr = %q, want only the requested note %q", got, rcImplementNote)
			}
			if _, err := os.Stat(w.storeDir); err != nil {
				t.Errorf("the refine-run store directory: %v, want a reservation written", err)
			}
		})

		t.Run("implement with the refine key only/"+mode.name, func(t *testing.T) {
			w := newRCWorld(t)

			res, err := w.run(w.cenciRun(rcConfigBody(""), func(o *Opts) { o.Workflow, o.DryRun = "implement", mode.dryRun }))

			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if w.warn.Len() != 0 {
				t.Errorf("stderr = %q, want nothing: the refine key is no request for implement and no off line", w.warn.String())
			}
			if mode.dryRun {
				if got, want := w.out.String(), rcImplementPlainDryRun(w.dir); got != want {
					t.Errorf("dry-run output = %q, want %q", got, want)
				}
				w.requireWindows(0)
				w.requireNoRecordFile()
				return
			}
			requireRanWithoutRemoteControl(t, w, res)
			if cmd := w.ctrl.windows[0].cmd; strings.Contains(cmd, "CENCI_ATTENDED") {
				t.Errorf("window command = %q, want CENCI_ATTENDED left unset without Remote Control", cmd)
			}
		})
	}
}

// P15: an implement config request the launch cannot honor still launches, with one
// `remote-control: off:` line naming the reason; the template refusal names the
// implement template. An --unattended launch runs plain with its CENCI_ATTENDED=0
// pin and never gets the Remote Control pin.
func TestRunConfigRemoteControlImplementIneligibleLaunchRunsWithoutItAndSaysWhy(t *testing.T) {
	const implementKey = `"remoteControl":{"implement":true}`
	for _, tc := range []struct {
		name, config, attended string
		tweak                  func(t *testing.T, o *Opts)
		reason                 string
		wantCmdPrefix          string
	}{
		{"unattended", "{" + implementKey + "}", "", func(_ *testing.T, o *Opts) { o.Unattended = true }, "not supported with --unattended", "CENCI_ATTENDED=0 "},
		{"implement template override", "{" + implementKey + `,"agents":{"claude":{"workflows":{"implement":{"args":["--","/mine {ticket}"]}}}}}`, "", nil,
			"not supported with a config file that overrides agents.claude.workflows.implement or agents.claude.sandboxCommand", ""},
		{"sandboxCommand override", "{" + implementKey + `,"agents":{"claude":{"sandboxCommand":"my open"}}}`, "", nil,
			"not supported with a config file that overrides agents.claude.workflows.implement or agents.claude.sandboxCommand", ""},
		{"inherited CENCI_ATTENDED=0", "{" + implementKey + "}", "0", nil, "not supported with an inherited CENCI_ATTENDED other than 1", ""},
		{"agent codex", "{" + implementKey + "}", "", func(_ *testing.T, o *Opts) { o.Agent = "codex" }, `not supported with agent "codex" (Claude only)`, ""},
		{"no GitHub origin", "{" + implementKey + "}", "", func(t *testing.T, o *Opts) { o.Dir = rcRepo(t, "repo", "") }, "no GitHub origin remote (owner/repo) to name the session", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newRCWorld(t)
			if tc.attended != "" {
				t.Setenv("CENCI_ATTENDED", tc.attended)
			}

			res, err := w.run(w.cenciRun(tc.config, func(o *Opts) {
				o.Workflow = "implement"
				if tc.tweak != nil {
					tc.tweak(t, o)
				}
			}))

			if err != nil {
				t.Fatalf("Run: %v, want a plain launch: a config request that cannot be honored is not an error", err)
			}
			requireOneOffLine(t, w, tc.reason)
			requireRanWithoutRemoteControl(t, w, res)
			cmd := w.ctrl.windows[0].cmd
			if tc.wantCmdPrefix != "" && !strings.Contains(cmd, tc.wantCmdPrefix) {
				t.Errorf("window command = %q, want it to keep %q", cmd, tc.wantCmdPrefix)
			}
			if strings.Contains(cmd, "CENCI_ATTENDED=1") {
				t.Errorf("window command = %q, want no Remote Control pin for a launch without Remote Control", cmd)
			}
		})
	}
}

// P15: --no-remote-control launches an implement run plain whatever the key says:
// nothing on stderr, no pin, nothing reserved, and a dry run that says the source
// is off.
func TestRunNoRemoteControlLaunchesImplementPlainWhateverTheKeySays(t *testing.T) {
	for _, tc := range []struct{ name, config string }{
		{"key on", `{"remoteControl":{"implement":true}}`},
		{"key off", `{"remoteControl":{"implement":false}}`},
	} {
		for _, mode := range runModes() {
			t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
				w := newRCWorld(t)

				res, err := w.run(w.cenciRun(tc.config, func(o *Opts) {
					o.Workflow, o.NoRemoteControl, o.DryRun = "implement", true, mode.dryRun
				}))

				if err != nil {
					t.Fatalf("Run: %v", err)
				}
				if w.warn.Len() != 0 {
					t.Errorf("stderr = %q, want nothing: no request, no off line", w.warn.String())
				}
				w.requireWindows(0)
				w.requireNoRecordFile()
				if res.RequestedBy != "" || w.ledger.peeks != 0 || w.placementCalls != 0 {
					t.Errorf("result = %+v, ledger peeks = %d, placement calls = %d, want nothing reserved", res, w.ledger.peeks, w.placementCalls)
				}
				if mode.dryRun {
					if got, want := w.out.String(), rcImplementPlainDryRun(w.dir); got != want {
						t.Errorf("dry-run output = %q, want %q", got, want)
					}
					return
				}
				if len(w.ctrl.windows) != 1 || strings.Contains(w.ctrl.windows[0].cmd, "--remote-control") || strings.Contains(w.ctrl.windows[0].cmd, "CENCI_ATTENDED") {
					t.Errorf("windows = %+v, want one plain launch with no Remote Control and no attended pin", w.ctrl.windows)
				}
			})
		}
	}
}

// P15: an explicit --remote-control on implement stays strict whatever the key
// says, and launches with the flag as its source with the key off.
func TestRunExplicitRemoteControlOnImplementStaysStrictWhateverTheKeySays(t *testing.T) {
	for _, config := range []string{`{"remoteControl":{"implement":true}}`, `{"remoteControl":{"implement":false}}`, `{}`} {
		t.Run("unattended/"+config, func(t *testing.T) {
			w := newRCWorld(t)

			_, err := w.run(w.cenciRun(config, func(o *Opts) { o.Workflow, o.RemoteControl, o.Unattended = "implement", true, true }))

			if want := "--remote-control is not supported with --unattended"; err == nil || err.Error() != want || !errors.Is(err, ErrRemoteControlUnsupported) {
				t.Fatalf("Run err = %v, want %q", err, want)
			}
			if len(w.ctrl.windows) != 0 || len(w.ctrl.socketCalls) != 0 || w.warn.Len() != 0 {
				t.Errorf("windows = %+v, controller calls = %+v, stderr = %q, want nothing spawned and no off line", w.ctrl.windows, w.ctrl.socketCalls, w.warn.String())
			}
			w.requireNoRecordFile()
		})
	}

	t.Run("flag with the key off still launches and says flag", func(t *testing.T) {
		w := newRCWorld(t)

		res, err := w.run(w.cenciRun(`{"remoteControl":{"implement":false}}`, func(o *Opts) { o.Workflow, o.RemoteControl = "implement", true }))

		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		requireState(t, res, StateLaunched)
		if res.RequestedBy != RequestedByFlag {
			t.Errorf("requestedBy = %q, want %q", res.RequestedBy, RequestedByFlag)
		}
	})
}

// P16/P32: a dispatch-launched implement session (Unattended, a plan path as the
// ticket, the issue number as the window ticket, none of the CLI fields) on a host
// with remoteControl.implement true gets no --remote-control argv element, no
// CENCI_ATTENDED=1, no record, no ledger read and no remote-control: line, in a dry
// run and a real launch alike.
func TestRunDispatchLaunchedImplementIgnoresTheConfigKey(t *testing.T) {
	for _, mode := range runModes() {
		t.Run(mode.name, func(t *testing.T) {
			w := newRCWorld(t)

			res, err := w.run(func(o *Opts) {
				o.RemoteControl = false
				o.ConfigPath = writeConfigFile(t, `{"remoteControl":{"implement":true,"refine":true}}`)
				o.Workflow, o.Ticket, o.WindowTicket = "implement", ".plans/42-feature.md", "42"
				o.Unattended, o.DryRun = true, mode.dryRun
			})

			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			text := w.out.String()
			if mode.dryRun {
				if !strings.Contains(text, "window:  42-implement\n") || !strings.Contains(text, "&& CENCI_ATTENDED=0 cenci open -- ") {
					t.Errorf("dry-run output = %q, want the plain unattended launch of 42-implement", text)
				}
			} else {
				if len(w.ctrl.windows) != 1 || w.ctrl.windows[0].name != "42-implement" || len(w.ctrl.idsWindows) != 0 {
					t.Fatalf("windows = %+v (ids %+v), want one plain NewWindow named 42-implement", w.ctrl.windows, w.ctrl.idsWindows)
				}
				text = w.ctrl.windows[0].cmd
				if !strings.HasPrefix(text, "cd "+shellQuote(w.dir)+" && CENCI_ATTENDED=0 cenci open -- ") {
					t.Errorf("window command = %q, want the unattended pin after the cd and nothing else", text)
				}
			}
			for _, banned := range []string{"--remote-control", "CENCI_ATTENDED=1", "CENCI_RUN_LAUNCH_ID", "remote-control"} {
				if strings.Contains(text, banned) || strings.Contains(w.warn.String(), banned) {
					t.Errorf("launch %q / stderr %q carries %q, want no Remote Control text or pin", text, w.warn.String(), banned)
				}
			}
			w.requireWindows(0)
			w.requireNoRecordFile()
			if res.RequestedBy != "" || res.State != StateUnknown || w.ledger.peeks != 0 || w.placementCalls != 0 || len(w.issued) != 0 {
				t.Errorf("result = %+v, ledger peeks = %d, placement calls = %d, launch IDs = %d, want nothing reserved", res, w.ledger.peeks, w.placementCalls, len(w.issued))
			}
		})
	}
}

// P15: with RequireRemoteControl (--json) an implement launch that no request
// reaches is refused naming remoteControl.implement, and an accepted request
// reports who asked.
func TestRunRequireRemoteControlOnImplementNamesItsOwnKey(t *testing.T) {
	for _, tc := range []struct {
		name, config string
		tweak        func(o *Opts)
		want         []string
	}{
		{"key absent", `{}`, nil, []string{"--remote-control", "remoteControl.implement"}},
		{"only the refine key on", rcConfigBody(""), nil, []string{"--remote-control", "remoteControl.implement"}},
		{"--no-remote-control with the key on", `{"remoteControl":{"implement":true}}`, func(o *Opts) { o.NoRemoteControl = true }, []string{"--no-remote-control"}},
		{"ineligible: unattended", `{"remoteControl":{"implement":true}}`, func(o *Opts) { o.Unattended = true },
			[]string{"remoteControl.implement is true but is off for this launch", "not supported with --unattended"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newRCWorld(t)

			_, err := w.run(w.cenciRun(tc.config, func(o *Opts) {
				o.Workflow, o.RequireRemoteControl = "implement", true
				if tc.tweak != nil {
					tc.tweak(o)
				}
			}))

			if !errors.Is(err, ErrRemoteControlRequired) || errors.Is(err, ErrWindowSpawned) {
				t.Fatalf("Run err = %v, want ErrRemoteControlRequired", err)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %q, want it to name %q", err, want)
				}
			}
			if strings.Contains(err.Error(), "remoteControl.refine") {
				t.Errorf("error = %q, want it to name the implement key, not the refine key", err)
			}
			requireNoURL(t, "error", err.Error())
			if len(w.ctrl.windows) != 0 || w.warn.Len() != 0 {
				t.Errorf("windows = %+v, stderr = %q, want nothing spawned and no off line", w.ctrl.windows, w.warn.String())
			}
			w.requireNoRecordFile()
		})
	}

	t.Run("accepted: config request", func(t *testing.T) {
		w := newRCWorld(t)

		res, err := w.run(w.cenciRun(`{"remoteControl":{"implement":true}}`, func(o *Opts) { o.Workflow, o.RequireRemoteControl = "implement", true }))

		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		requireState(t, res, StateLaunched)
		if res.RequestedBy != RequestedByConfig {
			t.Errorf("requestedBy = %q, want %q", res.RequestedBy, RequestedByConfig)
		}
	})
}

// P7/P22: a dry run names where the request came from on its own line after the
// unchanged requested line, on tmux and on Herdr, and reserves nothing.
func TestRunDryRunNamesTheSourceOfTheRemoteControlRequest(t *testing.T) {
	for _, backend := range []string{"", "herdr"} {
		for _, tc := range []struct {
			name, config string
			tweak        func(o *Opts)
			wantTail     string
		}{
			{"config", rcConfigBody(""), nil, "template: built-in\n" + rcWidgetsNote + "\n" + rcSourceConfig + "\n"},
			{"flag", `{}`, func(o *Opts) { o.RemoteControl = true }, "template: built-in\n" + rcWidgetsNote + "\n" + rcSourceFlag + "\n"},
			{"off: key absent", `{}`, nil, "template: built-in\n" + rcSourceOff + "\n"},
			{"off: --no-remote-control", rcConfigBody(""), func(o *Opts) { o.NoRemoteControl = true }, "template: built-in\n" + rcSourceOff + "\n"},
		} {
			t.Run(tc.name+"/"+backend, func(t *testing.T) {
				w := newRCWorld(t)

				_, err := w.run(w.cenciRun(tc.config, func(o *Opts) {
					o.DryRun, o.Backend = true, backend
					if tc.tweak != nil {
						tc.tweak(o)
					}
				}))

				if err != nil {
					t.Fatalf("Run: %v", err)
				}
				if got := w.out.String(); !strings.HasSuffix(got, tc.wantTail) {
					t.Errorf("dry-run output = %q, want it to end with %q", got, tc.wantTail)
				}
				if strings.Count(w.out.String(), "remote-control source:") != 1 {
					t.Errorf("dry-run output = %q, want exactly one source line", w.out.String())
				}
				w.requireWindows(0)
				w.requireNoRecordFile()
				if w.ledger.peeks != 0 || w.placementCalls != 0 || len(w.issued) != 0 {
					t.Errorf("ledger peeks = %d, placement calls = %d, launch IDs = %d, want nothing reserved", w.ledger.peeks, w.placementCalls, len(w.issued))
				}
			})
		}
	}
}

// A call that does not come from `cenci run` sets neither new field: dispatch and
// babysit never read the key, so a refine run through them carries no source line
// and no off line even with the key on.
func TestRunWithoutTheCLIFieldsIgnoresTheConfigKey(t *testing.T) {
	for _, mode := range runModes() {
		t.Run(mode.name, func(t *testing.T) {
			w := newRCWorld(t)

			res, err := w.run(func(o *Opts) {
				o.RemoteControl = false
				o.ConfigPath = writeConfigFile(t, rcConfigBody(""))
				o.DryRun = mode.dryRun
			})

			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if w.warn.Len() != 0 || strings.Contains(w.out.String(), "remote-control") {
				t.Errorf("stderr = %q, stdout = %q, want no remote-control text", w.warn.String(), w.out.String())
			}
			w.requireWindows(0)
			w.requireNoRecordFile()
			if res.RequestedBy != "" {
				t.Errorf("requestedBy = %q, want none", res.RequestedBy)
			}
		})
	}
}

// P19: the key is an object. Load fills each field that is present and reports a
// bool in its place as the usual `parsing config` error, as a bad "sandbox" does.
func TestLoadRemoteControlConfig(t *testing.T) {
	state := func(b *bool) string {
		switch {
		case b == nil:
			return "unset"
		case *b:
			return "true"
		}
		return "false"
	}
	for _, tc := range []struct{ name, body, refine, implement string }{
		{"absent", `{}`, "unset", "unset"},
		{"refine true", `{"remoteControl":{"refine":true}}`, "true", "unset"},
		{"refine false", `{"remoteControl":{"refine":false}}`, "false", "unset"},
		{"implement only", `{"remoteControl":{"implement":true}}`, "unset", "true"},
		{"both", `{"remoteControl":{"refine":true,"implement":false}}`, "true", "false"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Load(writeConfigFile(t, tc.body))

			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if got := state(cfg.RemoteControl.Refine); got != tc.refine {
				t.Errorf("remoteControl.refine = %s, want %s", got, tc.refine)
			}
			if got := state(cfg.RemoteControl.Implement); got != tc.implement {
				t.Errorf("remoteControl.implement = %s, want %s", got, tc.implement)
			}
		})
	}

	for _, body := range []string{`{"remoteControl":true}`, `{"remoteControl":{"refine":"yes"}}`} {
		t.Run("malformed "+body, func(t *testing.T) {
			path := writeConfigFile(t, body)

			_, err := Load(path)

			if err == nil || !strings.Contains(err.Error(), "parsing config "+path) {
				t.Errorf("Load err = %v, want `parsing config %s`", err, path)
			}
		})
	}
}

// --- #2124: the launcher names the repository ---------------------------------

// logOriginReads puts a git on PATH that records every origin lookup and then
// runs the real one, and returns the recorded lookups.
func logOriginReads(t *testing.T) func() string {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	log := filepath.Join(bin, "origin-reads")
	script := "#!/bin/sh\ncase \"$*\" in *'remote get-url'*) echo \"$*\" >> " + shellQuote(log) + " ;; esac\nexec " + shellQuote(git) + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() string {
		data, err := os.ReadFile(log)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		return string(data)
	}
}

func TestRunParseRepo(t *testing.T) {
	long := func(n int) string { return strings.Repeat("a", n) }
	for _, value := range []string{"acme/widgets", "Acme/WIDGETS.go", "a_b-c.d/.github", long(39) + "/" + long(100)} {
		repo, ok := ParseRepo(value)
		if !ok || repo.Owner+"/"+repo.Name != value {
			t.Errorf("ParseRepo(%q) = %+v, %v; want it accepted as written", value, repo, ok)
		}
	}
	for _, value := range []string{
		"", "acme", "acme/", "/widgets", "acme/widgets/extra", "-acme/widgets", "acme/-widgets",
		"./widgets", "acme/..", "acme/.", "../widgets", "acme/wid gets", "acme/widgets\n", "acme/w;id", "acme/$x",
		long(40) + "/widgets", "acme/" + long(101), "https://github.com/acme/widgets",
	} {
		if repo, ok := ParseRepo(value); ok {
			t.Errorf("ParseRepo(%q) = %+v, want it refused", value, repo)
		}
	}
}

func TestRunMalformedRepoSpawnsNothing(t *testing.T) {
	o := runCase(t, "", false, func(opts *Opts) { opts.Session, opts.Repo = "work", "zz secret/widgets" })

	if o.err == nil || strings.Contains(o.err.Error(), "secret") {
		t.Errorf("Run err = %v, want a refusal that does not echo the value", o.err)
	}
	assertNothingSpawned(t, o)
}

// The repository follows the attended pin, which stays directly after the cd.
func TestRunWithRepoHandsTheTmuxWorkerTheRepository(t *testing.T) {
	const assignments = "CENCI_RUN_REPO=Acme/Gadgets GH_REPO=Acme/Gadgets "
	for _, tc := range []struct {
		name string
		set  func(*Opts)
		want string
	}{
		{"plain", nil, assignments},
		{"unattended", func(o *Opts) { o.Unattended = true }, "CENCI_ATTENDED=0 " + assignments},
		{"unattended pane", func(o *Opts) { o.Unattended, o.StopQuestionsPane = true, true },
			"CENCI_ATTENDED=0 CENCI_STOP_QUESTIONS=pane " + assignments},
	} {
		for _, mode := range runModes() {
			t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
				o := runCase(t, "", mode.dryRun, func(opts *Opts) {
					opts.Session, opts.Dir, opts.Repo = "work", "/work/repo", "Acme/Gadgets"
					if tc.set != nil {
						tc.set(opts)
					}
				})

				if o.err != nil {
					t.Fatalf("Run: %v", o.err)
				}
				want := "cd /work/repo && " + tc.want + "cenci open -- '/cenci:implement 40'"
				got := o.out
				if !mode.dryRun {
					if len(o.ctrl.windows) != 1 {
						t.Fatalf("windows = %+v, want one", o.ctrl.windows)
					}
					got = o.ctrl.windows[0].cmd
				}
				if !strings.Contains(got, want) {
					t.Errorf("command = %q, want %q", got, want)
				}
			})
		}
	}
}

// A Remote Control launch names its session from the given repository on tmux
// and on Herdr Core, and never reads origin, which may name anything.
func TestRunWithRepoRemoteControlReadsNoOrigin(t *testing.T) {
	for _, backend := range []string{"tmux", "herdr"} {
		for name, origin := range map[string]string{"another repository": "https://github.com/team/other.git", "no origin": ""} {
			t.Run(backend+"/"+name, func(t *testing.T) {
				unpinAttended(t)
				dir := rcRepo(t, "repo", origin)
				reads := logOriginReads(t)

				o, warn := rcCase(t, dir, "", backend == "herdr", func(opts *Opts) {
					opts.Backend, opts.Repo = backend, "acme/widgets"
				})

				if o.err != nil {
					t.Fatalf("Run: %v", o.err)
				}
				if got := reads(); got != "" {
					t.Errorf("origin reads = %q, want none", got)
				}
				if backend == "herdr" {
					for _, want := range []string{rcHerdrRefineTerminal, rcWidgetsNote, "CENCI_RUN_REPO=acme/widgets GH_REPO=acme/widgets cenci open --"} {
						if !strings.Contains(o.out, want) {
							t.Errorf("dry run = %q, want it to contain %q", o.out, want)
						}
					}
					return
				}
				want := "cd " + shellQuote(dir) + " && CENCI_RUN_LAUNCH_ID=" + rcLaunchID1 +
					" CENCI_RUN_REPO=acme/widgets GH_REPO=acme/widgets cenci open -- " + rcWidgetsPrompt
				if len(o.ctrl.windows) != 1 || o.ctrl.windows[0].cmd != want {
					t.Errorf("windows = %+v, want one running %q", o.ctrl.windows, want)
				}
				if warn.String() != rcWidgetsNote+"\n" {
					t.Errorf("stderr = %q, want the requested note", warn.String())
				}
			})
		}
	}

	t.Run("without a repository origin is read", func(t *testing.T) {
		unpinAttended(t)
		dir := rcRepo(t, "repo", rcWidgetsOrigin)
		reads := logOriginReads(t)

		if o, _ := rcCase(t, dir, "", false, nil); o.err != nil {
			t.Fatalf("Run: %v", o.err)
		}
		if reads() == "" {
			t.Error("no origin read was recorded, so this test cannot prove there is none")
		}
	})
}

// The program Core starts receives the named repository. Without one, an
// inherited CENCI_RUN_REPO is cleared, an inherited GH_REPO holding the same
// value is cleared with it, and any other GH_REPO is left alone. coreRunRepo and
// coreGHRepo are what the fake Core's own environment holds.
func TestRunHerdrHandsTheAgentTheRepository(t *testing.T) {
	for _, tc := range []struct {
		name, repo, launcherDir, ticket string
		set                             func(*Opts)
		coreRunRepo, coreGHRepo         string
		want                            string
	}{
		{"named", "acme/widgets", "", "42", nil, "stale/run", "stale/gh", "acme/widgets acme/widgets unset"},
		{"named, untracked", "acme/widgets", "", "tidy", nil, "stale/run", "stale/gh", "acme/widgets acme/widgets unset"},
		{"named, pane mode", "acme/widgets", "", "42", func(o *Opts) { o.Unattended, o.StopQuestionsPane = true, true },
			"stale/run", "stale/gh", "acme/widgets acme/widgets pane"},
		// env would read a launcher path holding '=' as one more assignment.
		{"named, launcher path with =", "acme/widgets", "toolchain=stable", "42", nil, "stale/run", "stale/gh", "acme/widgets acme/widgets unset"},
		{"named, Core holds another pin", "acme/widgets", "", "42", nil, "stale/pin", "stale/pin", "acme/widgets acme/widgets unset"},
		{"not named", "", "", "42", nil, "stale/run", "stale/gh", "unset stale/gh unset"},
		{"not named, Core holds a pin", "", "", "42", nil, "stale/pin", "stale/pin", "unset unset unset"},
		{"not named, untracked, Core holds a pin", "", "", "tidy", nil, "stale/pin", "stale/pin", "unset unset unset"},
		{"not named, empty CENCI_RUN_REPO", "", "", "42", nil, "", "stale/gh", "unset stale/gh unset"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHerdrWorldScript(t, "while [ \"$#\" -gt 0 ] && [ \"$1\" != -- ]; do shift; done\nshift\n"+
				"CENCI_RUN_REPO="+shellQuote(tc.coreRunRepo)+" GH_REPO="+shellQuote(tc.coreGHRepo)+
				" \"$@\" || exit 1\nprintf '%s' '{\"address\":\"t1a2\"}'\n")
			h.ordinary = true
			seen := filepath.Join(t.TempDir(), "agent-env")
			t.Setenv("AGENT_ENV", seen)
			bin := filepath.Join(h.bin, tc.launcherDir)
			if tc.launcherDir != "" {
				if err := os.Mkdir(bin, 0o755); err != nil {
					t.Fatal(err)
				}
				t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			}
			const record = "#!/bin/sh\nprintf '%s %s %s' \"${CENCI_RUN_REPO-unset}\" \"${GH_REPO-unset}\" \"${CENCI_STOP_QUESTIONS-unset}\" > \"$AGENT_ENV\"\n"
			if err := os.WriteFile(filepath.Join(bin, "cenci"), []byte(record), 0o755); err != nil {
				t.Fatal(err)
			}

			_, err := h.run(func(o *Opts) {
				o.Repo, o.Ticket = tc.repo, tc.ticket
				if tc.set != nil {
					tc.set(o)
				}
			})

			if err != nil {
				t.Fatalf("RunResult: %v", err)
			}
			got, err := os.ReadFile(seen)
			if err != nil {
				t.Fatalf("the agent never ran: %v", err)
			}
			if string(got) != tc.want {
				t.Errorf("the agent saw CENCI_RUN_REPO, GH_REPO and CENCI_STOP_QUESTIONS as %q, want %q", got, tc.want)
			}
		})
	}
}

// #2135: `herdr-core run` can start a stopped Core, which keeps its caller's
// environment, so a worker's repository pin never reaches that child. A launch
// that names a repository still hands it to the agent through the argv.
func TestRunHerdrLaunchChildGetsNoRepositoryPin(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*Opts)
	}{
		{"tracked", nil},
		{"untracked", func(o *Opts) { o.Workflow = "address-review" }},
		{"naming a repository", func(o *Opts) { o.Repo = "acme/widgets" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seen := filepath.Join(t.TempDir(), "child-env")
			// Only `run` is recorded: the same fake also answers `get`.
			h := newHerdrWorldScript(t, "if [ \"$2\" = run ]; then\n"+
				"printf '%s %s' \"${CENCI_RUN_REPO-unset}\" \"${GH_REPO-unset}\" > "+shellQuote(seen)+"\n"+
				"fi\nprintf '%s' '{\"address\":\"t1a2\"}'\n")
			h.ordinary = true
			t.Setenv("CENCI_RUN_REPO", "team/pinned")
			t.Setenv("GH_REPO", "team/pinned")

			if _, err := h.run(tc.set); err != nil {
				t.Fatalf("RunResult: %v", err)
			}

			got, err := os.ReadFile(seen)
			if err != nil {
				t.Fatalf("herdr-core run never ran: %v", err)
			}
			if string(got) != "unset unset" {
				t.Errorf("herdr-core run saw CENCI_RUN_REPO and GH_REPO as %q, want %q", got, "unset unset")
			}
		})
	}
}

// A socket that fails the shape check, or a $TMUX with an empty socket field
// (which would otherwise read as "bare tmux"), returns ErrMalformedSocket
// before any tmux call and is never a spawned-window failure.
func TestRunMalformedSocketFailsBeforeAnyControllerCall(t *testing.T) {
	for _, tc := range []struct {
		name, explicit, tmuxEnv string
	}{
		{"relative explicit socket", "relative/sock", ""},
		{"explicit socket with a tab", "/tmp/tmux-1000/a\tb", ""},
		{"explicit socket with a newline", "/tmp/tmux-1000/a\nb", ""},
		{"empty socket field in $TMUX", "", ",4242,0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &mockCtrl{session: "work"}
			opts := noConfigOpts(t)
			t.Setenv("TMUX", tc.tmuxEnv)
			opts.Workflow, opts.Ticket, opts.TmuxSocket = "implement", "40", tc.explicit

			err := Run(opts, m)

			if !errors.Is(err, tmux.ErrMalformedSocket) {
				t.Fatalf("Run err = %v, want errors.Is tmux.ErrMalformedSocket", err)
			}
			if errors.Is(err, ErrWindowSpawned) {
				t.Errorf("Run err = %v, a refusal before any tmux call must not wrap ErrWindowSpawned", err)
			}
			if len(m.socketCalls) != 0 {
				t.Errorf("Controller calls = %+v, want none", m.socketCalls)
			}
		})
	}
}
