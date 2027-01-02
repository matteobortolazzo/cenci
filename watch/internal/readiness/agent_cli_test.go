package readiness

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/dispatch"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox/launcher"
)

func TestCodexImplementationProbesWorkerAuthorization(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+":/bin:/usr/bin")
	cfg := filepath.Join(dir, "host.json")
	if err := os.WriteFile(cfg, []byte(`{"sandbox":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, current := range []bool{false, true} {
		usage := "--authorization held|lean"
		if current {
			usage += " --use-authorization SHA256"
		}
		if err := os.WriteFile(filepath.Join(dir, "cenci"), []byte("#!/bin/sh\necho '"+usage+"'\nexit 2\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		var r Report
		r.stageRuntimeStatus(cfg, dispatch.RepoIdentity{Dir: dir}, "implementation", "codex")
		if (r.hold == "") != current || !hasCheck(r, "implementation client", "ready") ||
			!hasCheck(r, "implementation hooks", "unverified") || !hasCheck(r, "implementation adapters", "unverified") {
			t.Errorf("current = %t, report = %+v", current, r)
		}
	}
}

// sandboxFixture stands in for `<runtime> exec ... <container>`: a script that
// logs each argv line (before rewriting) and runs the command locally, with the
// launcher's in-container agent directory redirected into a temp root and a PATH
// that excludes the agent. root/current/node_modules/.bin holds the "installed"
// agent CLI when a test creates one.
type sandboxFixture struct {
	t      *testing.T
	root   string
	log    string
	prefix []string
}

func newSandboxFixture(t *testing.T) *sandboxFixture {
	t.Helper()
	// The ambient container environment of a dev sandbox sets this.
	t.Setenv("CENCI_AGENT_CLI", "")
	dir := t.TempDir()
	f := &sandboxFixture{t: t, root: filepath.Join(dir, "opt-cenci-agent"), log: filepath.Join(dir, "calls.log")}
	runtime := filepath.Join(dir, "fake-runtime")
	script := `#!/bin/sh
printf '%s\n' "$*" >>"$FAKE_LOG"
n=$#
while [ "$n" -gt 0 ]; do
  a=$1; shift; n=$((n-1))
  case "$a" in
    /opt/cenci-agent/*) a="$FAKE_ROOT/${a#/opt/cenci-agent/}" ;;
  esac
  set -- "$@" "$a"
done
# drop "exec --user dev --workdir <dir> <container>"
shift 6
out=$("$@")
rc=$?
# present the redirected volume to the caller as the real in-container path
printf '%s\n' "$out" | sed "s#$FAKE_ROOT#/opt/cenci-agent#g"
exit "$rc"
`
	if err := os.WriteFile(runtime, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_LOG", f.log)
	t.Setenv("FAKE_ROOT", f.root)
	// Keep the real PATH for sh/jq-free coreutils, minus any ambient agent CLI.
	t.Setenv("PATH", "/usr/bin:/bin")
	f.prefix = []string{runtime, "exec", "--user", "dev", "--workdir", "/workspace", "box"}
	return f
}

func (f *sandboxFixture) target() agentTarget {
	return agentTarget{dir: f.t.TempDir(), prefix: f.prefix}
}

// install creates an executable agent CLI at rel under the fake agent volume,
// printing out for any invocation.
func (f *sandboxFixture) install(rel, out string) {
	f.t.Helper()
	path := filepath.Join(f.root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf '%s' '"+out+"'\n"), 0o755); err != nil {
		f.t.Fatal(err)
	}
}

func (f *sandboxFixture) calls() string {
	b, err := os.ReadFile(f.log)
	if err != nil && !os.IsNotExist(err) {
		f.t.Fatal(err)
	}
	return string(b)
}

func launcherRel(agent string) string {
	return strings.TrimPrefix(launcher.AgentCLIPath(agent), "/opt/cenci-agent/")
}

func TestSandboxResolvesAgentCLIAtLauncherPathWhenNotOnPATH(t *testing.T) {
	f := newSandboxFixture(t)
	f.install(launcherRel("claude"), `[]`)
	target := f.target()

	// resolveAgent is the step runtimeStatus performs before the later checks.
	if !target.resolveAgent("claude") {
		t.Fatal("claude at the launcher path must be found")
	}
	if want := launcher.AgentCLIPath("claude"); target.cli != want {
		t.Errorf("resolved %q, want %q", target.cli, want)
	}

	// Every later agent invocation carries the resolved path, never a bare name.
	var r Report
	target.claudeChecks(&r, "/workspace")
	want := launcher.AgentCLIPath("claude") + " plugin list --json"
	if !strings.Contains(f.calls(), want) {
		t.Errorf("plugin list not run with the resolved path; calls:\n%s", f.calls())
	}
	for _, line := range strings.Split(strings.TrimSpace(f.calls()), "\n") {
		if strings.Contains(line, " claude plugin") {
			t.Errorf("bare claude invoked: %s", line)
		}
	}
	// `[]` parses as an empty inventory: the adapter and hook checks ran.
	for _, name := range []string{"adapters", "hooks"} {
		if !hasCheck(r, name, "unsupported") {
			t.Errorf("check %q did not run after plugin list: %+v", name, r.Checks)
		}
	}
}

func TestSandboxPrefersAgentOnPATH(t *testing.T) {
	f := newSandboxFixture(t)
	bin := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	f.install(launcherRel("claude"), `[]`)

	exe, ok := f.target().executable("claude")
	if !ok || exe != "claude" {
		t.Errorf("got (%q, %v), want the bare name found on PATH", exe, ok)
	}
}

func TestSandboxWithoutAgentCLIIsNotFound(t *testing.T) {
	f := newSandboxFixture(t)
	if exe, ok := f.target().executable("claude"); ok {
		t.Errorf("found %q in a sandbox with no agent CLI", exe)
	}
}

func TestSandboxHonorsCENCIAgentCLIOnlyForThisAgent(t *testing.T) {
	f := newSandboxFixture(t)
	good := filepath.Join(t.TempDir(), "elsewhere", "claude")
	other := filepath.Join(t.TempDir(), "elsewhere", "not-claude")
	for _, p := range []string{good, other} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	t.Setenv("CENCI_AGENT_CLI", other)
	if exe, ok := f.target().executable("claude"); ok {
		t.Errorf("CENCI_AGENT_CLI naming another binary was accepted: %q", exe)
	}

	t.Setenv("CENCI_AGENT_CLI", "relative/claude")
	if exe, ok := f.target().executable("claude"); ok {
		t.Errorf("a relative CENCI_AGENT_CLI was accepted: %q", exe)
	}

	// An ignored override falls through to the launcher's own path.
	f.install(launcherRel("claude"), `[]`)
	t.Setenv("CENCI_AGENT_CLI", other)
	if exe, ok := f.target().executable("claude"); !ok || exe != launcher.AgentCLIPath("claude") {
		t.Errorf("got (%q, %v), want the launcher path after ignoring the override", exe, ok)
	}

	t.Setenv("CENCI_AGENT_CLI", good)
	exe, ok := f.target().executable("claude")
	if !ok || exe != good {
		t.Errorf("got (%q, %v), want the CENCI_AGENT_CLI path %q", exe, ok, good)
	}
}

func TestSandboxRejectsUnexpectedProbeOutput(t *testing.T) {
	dir := t.TempDir()
	for name, output := range map[string]string{
		"other absolute path":   "/evil/claude",
		"env marker, wrong bin": "env /evil/not-claude",
		"relative env path":     "env claude",
		"two lines":             "path\\n/evil/claude",
	} {
		t.Run(name, func(t *testing.T) {
			runtime := filepath.Join(dir, strings.ReplaceAll(name, " ", "-"))
			if err := os.WriteFile(runtime, []byte("#!/bin/sh\nprintf '"+output+"\\n'\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			target := agentTarget{dir: dir, prefix: []string{runtime}}
			if exe, ok := target.executable("claude"); ok {
				t.Errorf("accepted %q from a container printing %q", exe, output)
			}
		})
	}
}

func TestSandboxAgentNameIsNeverSplicedIntoShellSyntax(t *testing.T) {
	f := newSandboxFixture(t)
	marker := filepath.Join(t.TempDir(), "injected")
	if _, ok := f.target().executable("x; touch " + marker); ok {
		t.Error("a hostile agent name resolved")
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("agent name was executed as shell syntax")
	}
}

func TestHostResolvesAgentThroughLookPath(t *testing.T) {
	f := newSandboxFixture(t)
	// The launcher path exists in the fake volume but a host target must not
	// consult it, and never shells out.
	f.install(launcherRel("claude"), `[]`)
	host := agentTarget{dir: t.TempDir()}
	if exe, ok := host.executable("claude"); ok {
		t.Errorf("host found %q without it being on PATH", exe)
	}

	bin := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	if exe, ok := host.executable("claude"); !ok || exe != "claude" {
		t.Errorf("host got (%q, %v), want the bare name via LookPath", exe, ok)
	}
	if got := f.calls(); got != "" {
		t.Errorf("host path ran a container command: %s", got)
	}
}

func hasCheck(r Report, name, state string) bool {
	for _, c := range r.Checks {
		if c.Name == name && c.State == state {
			return true
		}
	}
	return false
}
