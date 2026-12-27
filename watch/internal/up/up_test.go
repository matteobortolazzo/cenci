package up_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/up"
)

// These tests inject the failures the black-box tests in watch/up_cmd_test.go
// cannot reach without a real daemon or two racing processes: a daemon that
// cannot start, a lost create race, a failing board window, a lookup that
// reports ErrDot, a malformed $TMUX and a PATH without tmux. tmux itself is a
// fake /bin/sh script on PATH (shell builtins only: PATH holds nothing else)
// that keeps a state directory:
//
//	session.<name>            exists once that session has been created
//	race.<name>               new-session creates the session, then fails (a rival won)
//	fail-new-session.<name>   new-session fails and creates nothing
//	fail-new-window           new-window fails
//	calls                     one "TMUX=<set|unset> | <CENCI_RUN_REPO> <GH_REPO> |
//	                          <argv>" line per call, "unset" for a variable that is
//	                          not set
//
// The session a call targets is read from its -t (=name or =name:) or -s
// argument, so the cenci session and a repo session are tracked apart.
const fakeTmuxScript = `#!/bin/sh
S=%s
t=unset; [ -n "${TMUX+x}" ] && t=set
printf 'TMUX=%%s | %%s %%s | %%s\n' "$t" "${CENCI_RUN_REPO-unset}" "${GH_REPO-unset}" "$*" >> "$S/calls"
while [ $# -gt 0 ]; do
  case "$1" in
  -L|-f|-S) shift 2 ;;
  -*) shift ;;
  *) break ;;
  esac
done
sub="$1"
shift
name=""
while [ $# -gt 0 ]; do
  case "$1" in
  -t) n="${2#=}"; name="${n%%%%:*}"; shift 2 ;;
  -s) name="$2"; shift 2 ;;
  *) shift ;;
  esac
done
case "$sub" in
has-session)
  [ -e "$S/session.$name" ] && exit 0
  echo "can't find session: $name" >&2
  exit 1
  ;;
new-session)
  if [ -e "$S/session.$name" ]; then
    echo "duplicate session: $name" >&2
    exit 1
  fi
  if [ -e "$S/race.$name" ]; then
    : > "$S/session.$name"
    echo "duplicate session: $name" >&2
    exit 1
  fi
  if [ -e "$S/fail-new-session.$name" ]; then
    echo "boom: server exploded" >&2
    exit 1
  fi
  : > "$S/session.$name"
  exit 0
  ;;
new-window)
  if [ -e "$S/fail-new-window" ]; then
    echo "no space for new window" >&2
    exit 1
  fi
  exit 0
  ;;
esac
exit 0
`

type execCall struct {
	argv0 string
	argv  []string
	env   []string
}

type call struct {
	tmuxEnv string
	// pins is the CENCI_RUN_REPO and GH_REPO the call ran with.
	pins   string
	args   string
	subcmd string
}

type harness struct {
	t          *testing.T
	fakeDir    string
	stateDir   string
	tmuxPath   string
	lazyboards string
	conf       string
	execs      []execCall
	daemonRuns int
	daemonErr  error
	stderr     bytes.Buffer
	stdout     bytes.Buffer
}

// newHarness installs the fake tmux and lazyboards and pins PATH and
// TMUX_TMPDIR to temp directories, so the real tmux can never be reached.
func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{t: t, fakeDir: t.TempDir(), stateDir: t.TempDir()}
	h.tmuxPath = filepath.Join(h.fakeDir, "tmux")
	exectest.WriteExecutable(t, h.tmuxPath, fmt.Sprintf(fakeTmuxScript, exectest.ShellQuote(h.stateDir)))
	h.lazyboards = filepath.Join(h.fakeDir, "lazyboards")
	exectest.WriteExecutable(t, h.lazyboards, "#!/bin/sh\nexit 0\n")

	h.conf = filepath.Join(t.TempDir(), "tmux.conf")
	if err := os.WriteFile(h.conf, []byte("# fake tmux config\n"), 0o644); err != nil {
		t.Fatalf("write tmux.conf: %v", err)
	}

	t.Setenv("PATH", h.fakeDir)
	t.Setenv("TMUX_TMPDIR", t.TempDir())
	return h
}

func (h *harness) mark(name string) {
	h.t.Helper()
	if err := os.WriteFile(filepath.Join(h.stateDir, name), nil, 0o644); err != nil {
		h.t.Fatalf("mark %s: %v", name, err)
	}
}

// markSession sets a per-session switch of the fake tmux (session, race or
// fail-new-session) for the named session.
func (h *harness) markSession(kind, session string) {
	h.t.Helper()
	h.mark(kind + "." + session)
}

// sessionExists reports whether the fake tmux holds the named session.
func (h *harness) sessionExists(session string) bool {
	h.t.Helper()
	_, err := os.Stat(filepath.Join(h.stateDir, "session."+session))
	return err == nil
}

func (h *harness) lookPath(file string) (string, error) {
	switch file {
	case "tmux":
		return h.tmuxPath, nil
	case "lazyboards":
		return h.lazyboards, nil
	}
	return "", &exec.Error{Name: file, Err: exec.ErrNotFound}
}

// env is the ambient environment handed to Run: the process environment minus
// any real $TMUX/$TMUX_PANE, plus tmuxVar as $TMUX when it is non-empty.
func (h *harness) env(tmuxVar string) func() []string {
	return func() []string {
		var env []string
		for _, kv := range os.Environ() {
			if strings.HasPrefix(kv, "TMUX=") || strings.HasPrefix(kv, "TMUX_PANE=") {
				continue
			}
			env = append(env, kv)
		}
		if tmuxVar != "" {
			env = append(env, "TMUX="+tmuxVar)
		}
		return env
	}
}

func (h *harness) opts(tmuxVar string) up.Opts {
	return up.Opts{
		ConfigPath: h.conf,
		EnsureDaemon: func() error {
			h.daemonRuns++
			return h.daemonErr
		},
		LookPath: h.lookPath,
		Exec: func(argv0 string, argv, env []string) error {
			h.execs = append(h.execs, execCall{argv0: argv0, argv: argv, env: env})
			return nil
		},
		Env:    h.env(tmuxVar),
		Stderr: &h.stderr,
	}
}

func (h *harness) calls() []call {
	h.t.Helper()
	data, err := os.ReadFile(filepath.Join(h.stateDir, "calls"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		h.t.Fatalf("read tmux call log: %v", err)
	}
	var calls []call
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		prefix, logged, ok := strings.Cut(line, " | ")
		pins, args, okPins := strings.Cut(logged, " | ")
		if !ok || !okPins {
			h.t.Fatalf("malformed tmux call log line %q", line)
		}
		rest, ok := strings.CutPrefix(args, "-L cenci ")
		if !ok {
			h.t.Errorf("tmux call does not start with -L cenci: %q", args)
		}
		if strings.HasPrefix(rest, "-f ") {
			_, rest, _ = strings.Cut(strings.TrimPrefix(rest, "-f "), " ")
		}
		subcmd, _, _ := strings.Cut(rest, " ")
		calls = append(calls, call{tmuxEnv: strings.TrimPrefix(prefix, "TMUX="), pins: pins, args: args, subcmd: subcmd})
	}
	return calls
}

func count(calls []call, subcmd string) int {
	n := 0
	for _, c := range calls {
		if c.subcmd == subcmd {
			n++
		}
	}
	return n
}

func subcommands(calls []call) []string {
	names := make([]string, 0, len(calls))
	for _, c := range calls {
		names = append(names, c.subcmd)
	}
	return names
}

func containsSeq(args []string, seq ...string) bool {
	for i := 0; i+len(seq) <= len(args); i++ {
		if strings.Join(args[i:i+len(seq)], "\x00") == strings.Join(seq, "\x00") {
			return true
		}
	}
	return false
}

// assertAttached checks that Run handed the terminal to `tmux -L cenci
// attach-session -t =cenci` exactly once, through the resolved tmux binary and
// without $TMUX or $TMUX_PANE in its environment.
func (h *harness) assertAttached() {
	h.t.Helper()
	if len(h.execs) != 1 {
		h.t.Fatalf("Exec calls = %d, want exactly 1 attach", len(h.execs))
	}
	e := h.execs[0]
	if e.argv0 != h.tmuxPath {
		h.t.Errorf("Exec argv0 = %q, want the resolved tmux %q", e.argv0, h.tmuxPath)
	}
	if !containsSeq(e.argv, "-L", "cenci") || !containsSeq(e.argv, "attach-session", "-t", "=cenci") {
		h.t.Errorf("Exec argv = %v, want -L cenci ... attach-session -t =cenci", e.argv)
	}
	for _, kv := range e.env {
		if strings.HasPrefix(kv, "TMUX=") || strings.HasPrefix(kv, "TMUX_PANE=") {
			h.t.Errorf("attach environment carries %q, want TMUX and TMUX_PANE scrubbed", kv)
		}
	}
}

func TestRunWarnsOnceWhenDaemonCannotStartAndStillAttaches(t *testing.T) {
	h := newHarness(t)
	h.daemonErr = errors.New("daemon did not become reachable")

	if err := up.Run(context.Background(), h.opts("")); err != nil {
		t.Fatalf("Run: %v, want nil (a daemon failure only warns)", err)
	}

	if h.daemonRuns != 1 {
		t.Errorf("EnsureDaemon calls = %d, want exactly 1", h.daemonRuns)
	}
	var lines []string
	for _, l := range strings.Split(h.stderr.String(), "\n") {
		if strings.TrimSpace(l) != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "daemon did not become reachable") {
		t.Errorf("stderr = %q, want exactly one warning line carrying the cause", h.stderr.String())
	}
	if count(h.calls(), "new-session") != 1 {
		t.Errorf("the session must still be created, got calls %v", subcommands(h.calls()))
	}
	h.assertAttached()
}

func TestRunLostCreateRaceAttachesWithoutBoard(t *testing.T) {
	h := newHarness(t)
	h.markSession("race", up.SessionName)

	if err := up.Run(context.Background(), h.opts("")); err != nil {
		t.Fatalf("Run: %v, want nil (the rival run created the session)", err)
	}

	calls := h.calls()
	if n := count(calls, "new-session"); n != 1 {
		t.Errorf("new-session calls = %d, want 1", n)
	}
	if n := count(calls, "has-session"); n != 2 {
		t.Errorf("has-session probes = %d, want 2 (one before and one after the failed create)", n)
	}
	if n := count(calls, "new-window"); n != 0 {
		t.Errorf("new-window calls = %d, want 0: a session this run did not create gets no board", n)
	}
	h.assertAttached()
}

func TestRunFailedCreateWithoutSessionReturnsTmuxStderr(t *testing.T) {
	h := newHarness(t)
	h.markSession("fail-new-session", up.SessionName)

	err := up.Run(context.Background(), h.opts(""))
	if err == nil {
		t.Fatal("Run returned nil, want the failed create reported")
	}
	if !strings.Contains(err.Error(), "boom: server exploded") {
		t.Errorf("error %q does not carry tmux's stderr", err)
	}
	if len(h.execs) != 0 {
		t.Errorf("Exec calls = %d, want none after a failed create", len(h.execs))
	}
}

func TestRunBoardWindowFailureWarnsAndStillAttaches(t *testing.T) {
	h := newHarness(t)
	h.mark("fail-new-window")

	if err := up.Run(context.Background(), h.opts("")); err != nil {
		t.Fatalf("Run: %v, want nil (a failed board only warns)", err)
	}

	if count(h.calls(), "new-window") != 1 {
		t.Errorf("want the board window attempted once, got calls %v", subcommands(h.calls()))
	}
	if !strings.Contains(strings.ToLower(h.stderr.String()), "board") {
		t.Errorf("stderr = %q, want a warning about the board window", h.stderr.String())
	}
	h.assertAttached()
}

func TestRunLookPathErrDotMeansNoBoard(t *testing.T) {
	h := newHarness(t)
	opts := h.opts("")
	opts.LookPath = func(file string) (string, error) {
		if file == "lazyboards" {
			return "", &exec.Error{Name: file, Err: exec.ErrDot}
		}
		return h.lookPath(file)
	}

	if err := up.Run(context.Background(), opts); err != nil {
		t.Fatalf("Run: %v, want nil (a lookup error means lazyboards is absent)", err)
	}

	if n := count(h.calls(), "new-window"); n != 0 {
		t.Errorf("new-window calls = %d, want 0", n)
	}
	h.assertAttached()
}

// Outside tmux a stray $TMUX (set but empty) or $TMUX_PANE in the ambient
// environment must be dropped from the attach-session environment too, not just
// from the probe, create and board calls.
func TestRunOutsideTmuxAttachDropsStrayTmuxVars(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
	}{
		{"empty TMUX and TMUX_PANE set", map[string]string{"TMUX": "", "TMUX_PANE": "%3"}},
		{"TMUX_PANE set without TMUX", map[string]string{"TMUX_PANE": "%3"}},
		{"empty TMUX alone", map[string]string{"TMUX": ""}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			// os.Unsetenv is restored by t.Setenv's cleanup; the ambient process
			// environment is what Run reads here.
			t.Setenv("TMUX", "")
			t.Setenv("TMUX_PANE", "")
			if err := os.Unsetenv("TMUX"); err != nil {
				t.Fatalf("unset TMUX: %v", err)
			}
			if err := os.Unsetenv("TMUX_PANE"); err != nil {
				t.Fatalf("unset TMUX_PANE: %v", err)
			}
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			opts := h.opts("")
			opts.Env = os.Environ

			if err := up.Run(context.Background(), opts); err != nil {
				t.Fatalf("Run: %v, want nil", err)
			}

			for _, c := range h.calls() {
				if c.tmuxEnv != "unset" {
					t.Errorf("%s ran with $TMUX set: %q", c.subcmd, c.args)
				}
			}
			h.assertAttached()
		})
	}
}

func TestRunMalformedTmuxEnvIsPersonalServerRefusal(t *testing.T) {
	h := newHarness(t)

	err := up.Run(context.Background(), h.opts(",1,2"))
	if !errors.Is(err, up.ErrPersonalServer) {
		t.Fatalf("Run error = %v, want ErrPersonalServer", err)
	}

	calls := h.calls()
	if count(calls, "new-session") != 1 {
		t.Errorf("the cenci session must still be created, got calls %v", subcommands(calls))
	}
	if count(calls, "attach-session") != 0 || count(calls, "switch-client") != 0 {
		t.Errorf("must neither attach nor switch, got calls %v", subcommands(calls))
	}
	for _, c := range calls {
		if c.tmuxEnv != "unset" {
			t.Errorf("%s ran with $TMUX set: %q", c.subcmd, c.args)
		}
	}
	if len(h.execs) != 0 {
		t.Errorf("Exec calls = %d, want none", len(h.execs))
	}
}

func TestRunInsideCenciServerSwitchesClient(t *testing.T) {
	h := newHarness(t)
	h.markSession("session", up.SessionName)
	cenciSocket, err := tmux.CenciSocketPath()
	if err != nil || filepath.Base(cenciSocket) != "cenci" {
		t.Fatalf("CenciSocketPath() = %q, %v, want a path ending in /cenci", cenciSocket, err)
	}

	if err := up.Run(context.Background(), h.opts(cenciSocket+",1,0")); err != nil {
		t.Fatalf("Run: %v, want nil", err)
	}

	calls := h.calls()
	if got, want := strings.Join(subcommands(calls), ","), "has-session,switch-client"; got != want {
		t.Errorf("tmux subcommands = %s, want %s", got, want)
	}
	if len(h.execs) != 0 {
		t.Errorf("Exec calls = %d, want none: a switch is not an attach", len(h.execs))
	}
}

func TestRunMissingConfigFailsBeforeAnyWork(t *testing.T) {
	h := newHarness(t)
	opts := h.opts("")
	opts.ConfigPath = filepath.Join(t.TempDir(), "absent", "tmux.conf")

	err := up.Run(context.Background(), opts)
	if !errors.Is(err, up.ErrConfigMissing) {
		t.Fatalf("Run error = %v, want ErrConfigMissing", err)
	}
	if !strings.Contains(err.Error(), "run `cenci-installer tmux-defaults` to install it") {
		t.Errorf("error %q does not name the narrow installer command", err)
	}
	if strings.Contains(err.Error(), "cenci-installer "+"--tmux-defaults") {
		t.Errorf("error %q still names the full-chain flag as the remedy", err)
	}
	if h.daemonRuns != 0 {
		t.Errorf("EnsureDaemon calls = %d, want 0", h.daemonRuns)
	}
	if calls := h.calls(); len(calls) != 0 {
		t.Errorf("tmux calls = %v, want none", subcommands(calls))
	}
}

func TestCheckConfigMissingNamesTheNarrowCommand(t *testing.T) {
	path := filepath.Join(t.TempDir(), "absent", "tmux.conf")

	err := up.CheckConfig(path)
	if !errors.Is(err, up.ErrConfigMissing) {
		t.Fatalf("CheckConfig error = %v, want ErrConfigMissing", err)
	}
	for _, want := range []string{path, "run `cenci-installer tmux-defaults` to install it"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
}

// A parent that is a regular file makes the stat fail with ENOTDIR, which is
// not fs.ErrNotExist, so the result is deterministic even when run as root.
func TestCheckConfigUnreadablePathIsNotReportedAsMissing(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(parent, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	err := up.CheckConfig(filepath.Join(parent, "tmux.conf"))
	if err == nil {
		t.Fatal("CheckConfig returned nil for a path whose stat fails")
	}
	if errors.Is(err, up.ErrConfigMissing) || errors.Is(err, fs.ErrNotExist) {
		t.Errorf("error %v must not be classified as a missing file", err)
	}
	if !strings.Contains(err.Error(), "checking the tmux config") {
		t.Errorf("error %q lacks %q", err, "checking the tmux config")
	}
}

// Presence is all `cenci up` requires: an unmanaged or locally modified file
// passes the check.
func TestCheckConfigExistingFilePasses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tmux.conf")
	if err := os.WriteFile(path, []byte("set -g mouse on\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := up.CheckConfig(path); err != nil {
		t.Fatalf("CheckConfig(existing unmanaged file) = %v, want nil", err)
	}
}

func TestRunTmuxMissingFromPathNamesTmux(t *testing.T) {
	h := newHarness(t)
	t.Setenv("PATH", t.TempDir())
	opts := h.opts("")
	opts.LookPath = exec.LookPath

	err := up.Run(context.Background(), opts)
	if err == nil {
		t.Fatal("Run returned nil, want an error when tmux is not on PATH")
	}
	if !strings.Contains(err.Error(), "tmux") {
		t.Errorf("error %q does not name tmux", err)
	}
	if len(h.execs) != 0 {
		t.Errorf("Exec calls = %d, want none", len(h.execs))
	}
}
func TestDetachedSetupUsesCenciSocketAndNeverEntersSession(t *testing.T) {
	h := newHarness(t)
	o := h.opts("/tmp/personal,1,1")
	if err := up.StartDetached(context.Background(), o, "existing"); err != nil {
		t.Fatal(err)
	}
	if len(h.execs) != 0 {
		t.Fatal("attached to a session")
	}
	var found bool
	for _, c := range h.calls() {
		if !strings.HasPrefix(c.args, "-L cenci") || c.tmuxEnv != "unset" || c.subcmd == "switch-client" {
			t.Fatalf("unsafe tmux call: %+v", c)
		}
		if strings.Contains(c.args, "new-session -d -s existing") {
			found = true
		}
	}
	if !found {
		t.Fatal("configured session was not created")
	}
}

// #2135: the first client to start the cenci server sets the environment every
// later window inherits, so neither entry point hands tmux a worker's repository
// pin. A GH_REPO naming another repository is the user's own and stays.
func TestNewSessionGetsNoRepositoryPin(t *testing.T) {
	entries := []struct {
		name     string
		start    func(h *harness) error
		sessions int
	}{
		{"cenci up, with a repo session", func(h *harness) error {
			return up.Run(context.Background(), h.repoOpts())
		}, 2},
		{"detached setup", func(h *harness) error {
			return up.StartDetached(context.Background(), h.opts(""), "existing")
		}, 1},
	}
	for _, tc := range []struct{ name, ghRepo, want string }{
		{"both name the same repository", "acme/widgets", "unset unset"},
		{"GH_REPO names another repository", "team/other", "unset team/other"},
	} {
		for _, entry := range entries {
			t.Run(tc.name+"/"+entry.name, func(t *testing.T) {
				h := newHarness(t)
				t.Setenv("CENCI_RUN_REPO", "acme/widgets")
				t.Setenv("GH_REPO", tc.ghRepo)

				if err := entry.start(h); err != nil {
					t.Fatalf("start: %v", err)
				}

				creates := callsFor(h.calls(), "new-session", "")
				if len(creates) != entry.sessions {
					t.Fatalf("new-session calls = %d, want %d", len(creates), entry.sessions)
				}
				for _, c := range creates {
					if c.pins != tc.want {
						t.Errorf("new-session ran with CENCI_RUN_REPO and GH_REPO as %q, want %q", c.pins, tc.want)
					}
				}
			})
		}
	}
}

// switch-client only moves the caller's own client on a running server, so it
// keeps the ambient environment as it is (#2135).
func TestSwitchClientKeepsTheAmbientEnvironment(t *testing.T) {
	h := newHarness(t)
	h.markSession("session", up.SessionName)
	cenciSocket, err := tmux.CenciSocketPath()
	if err != nil {
		t.Fatalf("CenciSocketPath: %v", err)
	}
	t.Setenv("CENCI_RUN_REPO", "acme/widgets")
	t.Setenv("GH_REPO", "acme/widgets")

	if err := up.Run(context.Background(), h.opts(cenciSocket+",1,0")); err != nil {
		t.Fatalf("Run: %v", err)
	}

	const want = "acme/widgets acme/widgets"
	switches := callsFor(h.calls(), "switch-client", "")
	if len(switches) != 1 || switches[0].pins != want {
		t.Errorf("switch-client calls = %+v, want one with CENCI_RUN_REPO and GH_REPO as %q", switches, want)
	}
}

const (
	testRepo        = "o/r"
	testRepoSession = "work"
)

// repoOpts is opts for a run started from the checkout of an enrolled
// configured-mode repo whose dispatch session is testRepoSession.
func (h *harness) repoOpts() up.Opts {
	o := h.opts("")
	o.Repo = testRepo
	o.RepoSession = testRepoSession
	o.Stdout = &h.stdout
	return o
}

// callsFor returns the calls of one subcommand whose argv mentions needle.
func callsFor(calls []call, subcmd, needle string) []call {
	var out []call
	for _, c := range calls {
		if c.subcmd == subcmd && strings.Contains(c.args, needle) {
			out = append(out, c)
		}
	}
	return out
}

// P7, P9: a missing repo session is created detached on the cenci server after
// the cenci session, reported on stdout, given no board window and no start
// directory, and the cenci session is still entered as today.
func TestRunCreatesMissingRepoSessionAndReportsIt(t *testing.T) {
	h := newHarness(t)

	if err := up.Run(context.Background(), h.repoOpts()); err != nil {
		t.Fatalf("Run: %v, want nil", err)
	}

	cenciSocket, err := tmux.CenciSocketPath()
	if err != nil {
		t.Fatalf("CenciSocketPath: %v", err)
	}
	if want := fmt.Sprintf("created session %q for %s on %s\n", testRepoSession, testRepo, cenciSocket); h.stdout.String() != want {
		t.Errorf("stdout = %q, want %q", h.stdout.String(), want)
	}
	if !h.sessionExists(testRepoSession) {
		t.Error("the repo session was not created")
	}

	calls := h.calls()
	creates := callsFor(calls, "new-session", "-d -s ")
	if len(creates) != 2 {
		t.Fatalf("new-session calls = %v, want the cenci session then the repo session", subcommands(creates))
	}
	if !strings.HasSuffix(creates[0].args, " new-session -d -s "+up.SessionName) {
		t.Errorf("first create = %q, want the cenci session", creates[0].args)
	}
	if !strings.HasSuffix(creates[1].args, " new-session -d -s "+testRepoSession) {
		t.Errorf("second create = %q, want exactly `new-session -d -s %s` (no -c, no window command)", creates[1].args, testRepoSession)
	}
	windows := callsFor(calls, "new-window", "")
	if len(windows) != 1 || !strings.Contains(windows[0].args, "-t =cenci:") {
		t.Errorf("new-window calls = %v, want only the cenci session's board window", windows)
	}
	h.assertAttached()
}

// P7: an existing repo session is left alone, nothing is printed, and the
// cenci session is still entered.
func TestRunLeavesExistingRepoSessionAlone(t *testing.T) {
	h := newHarness(t)
	h.markSession("session", testRepoSession)

	if err := up.Run(context.Background(), h.repoOpts()); err != nil {
		t.Fatalf("Run: %v, want nil", err)
	}

	if h.stdout.Len() != 0 {
		t.Errorf("stdout = %q, want nothing for a session this run did not create", h.stdout.String())
	}
	if creates := callsFor(h.calls(), "new-session", "-s "+testRepoSession); len(creates) != 0 {
		t.Errorf("repo session creates = %v, want none", creates)
	}
	if h.stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty", h.stderr.String())
	}
	h.assertAttached()
}

// P26: losing the create race for the repo session re-probes, continues as
// existing and exits clean.
func TestRunLostRaceForRepoSessionContinuesAsExisting(t *testing.T) {
	h := newHarness(t)
	h.markSession("race", testRepoSession)

	if err := up.Run(context.Background(), h.repoOpts()); err != nil {
		t.Fatalf("Run: %v, want nil (the rival run created the repo session)", err)
	}

	calls := h.calls()
	if n := len(callsFor(calls, "new-session", "-s "+testRepoSession)); n != 1 {
		t.Errorf("repo session creates = %d, want 1", n)
	}
	if n := len(callsFor(calls, "has-session", "-t ="+testRepoSession)); n != 2 {
		t.Errorf("repo session probes = %d, want 2 (before and after the failed create)", n)
	}
	if h.stdout.Len() != 0 {
		t.Errorf("stdout = %q, want nothing: the rival run created the session", h.stdout.String())
	}
	if h.stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty", h.stderr.String())
	}
	h.assertAttached()
}

// A failed repo-session create warns once on stderr and the run still ensures
// the cenci session and attaches, exit clean.
func TestRunRepoSessionCreateFailureWarnsAndStillAttaches(t *testing.T) {
	h := newHarness(t)
	h.markSession("fail-new-session", testRepoSession)

	if err := up.Run(context.Background(), h.repoOpts()); err != nil {
		t.Fatalf("Run: %v, want nil (a failed repo session only warns)", err)
	}

	var lines []string
	for _, l := range strings.Split(h.stderr.String(), "\n") {
		if strings.TrimSpace(l) != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("stderr = %q, want exactly one warning line", h.stderr.String())
	}
	for _, want := range []string{"cenci up: warning:", fmt.Sprintf("%q", testRepoSession), "boom: server exploded"} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("warning %q lacks %q", lines[0], want)
		}
	}
	if h.stdout.Len() != 0 {
		t.Errorf("stdout = %q, want no created line", h.stdout.String())
	}
	if h.sessionExists(testRepoSession) {
		t.Error("the repo session exists although its create failed")
	}
	if !h.sessionExists(up.SessionName) {
		t.Error("the cenci session was not ensured")
	}
	h.assertAttached()
}

// cenci autonomy setup (StartDetached) ensures only its own session: a repo
// named in Opts is not its concern.
func TestDetachedSetupIgnoresRepoSession(t *testing.T) {
	h := newHarness(t)

	if err := up.StartDetached(context.Background(), h.repoOpts(), "existing"); err != nil {
		t.Fatal(err)
	}

	if h.sessionExists(testRepoSession) {
		t.Error("StartDetached created the repo session")
	}
	if h.stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty", h.stdout.String())
	}
}
