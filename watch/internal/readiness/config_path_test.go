package readiness

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/dispatch"
)

func checkOf(t *testing.T, r Report, name string) Check {
	t.Helper()
	for _, c := range r.Checks {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no %q check in %+v", name, r.Checks)
	return Check{}
}

// A report resolved for an alternate config must read the fleet automerge
// switch and the runtime selection from that file, not from the default one.
func TestResolveReadsAutomergeAndRuntimeFromTheGivenConfig(t *testing.T) {
	empty := t.TempDir()
	t.Setenv("PATH", empty)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	socketDir, err := os.MkdirTemp("", "cenci")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	t.Setenv("CENCI_SOCKET_DIR", socketDir)

	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	defaultPath := filepath.Join(xdg, "cenci", "config.json")
	if err := os.MkdirAll(filepath.Dir(defaultPath), 0o700); err != nil {
		t.Fatal(err)
	}
	// The default file turns automerge on and keeps the sandbox runtime.
	if err := os.WriteFile(defaultPath, []byte(`{"automerge":{"enabled":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	alt := filepath.Join(t.TempDir(), "alt.json")
	body := fmt.Sprintf(`{"sandbox":false,"automerge":{"enabled":false},"dispatch":{"repos":[{"repo":"o/r","dir":%q,"mode":"pr-only","agent":"claude","session":"cenci"}]}}`, dir)
	if err := os.WriteFile(alt, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	r := Resolve(alt, dispatch.RepoIdentity{Repo: "o/r", Dir: dir})
	if got := checkOf(t, r, "fleet automerge"); got.Detail != "fleet automerge off" {
		t.Errorf("fleet automerge read from the default config: %+v", got)
	}
	if got := checkOf(t, r, "runtime"); got.Detail != "host" || got.State != "ready" {
		t.Errorf("runtime selected from the default config, want the alternate's host runtime: %+v", got)
	}
}

// A config that cannot be loaded is reported as such, never as a problem with
// the automerge switch that was not read.
func TestResolveNamesUnreadableConfigNotAutomerge(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte(`{"dispatch":{"memoryHeadroom":500}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r := Resolve(bad, dispatch.RepoIdentity{Repo: "o/r"})
	if r.Mode != "not ready (config unreadable)" || !r.ProbeError {
		t.Fatalf("mode %q probeError %t", r.Mode, r.ProbeError)
	}
	for _, c := range r.Checks {
		if strings.Contains(c.Name+c.Detail, "automerge") {
			t.Errorf("config failure blamed on automerge: %+v", c)
		}
	}
}
