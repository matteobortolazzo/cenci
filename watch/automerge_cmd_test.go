package main_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// -- cenci automerge on|off|status (ticket #964) ---------------------------

// automergeStatusJSON mirrors the pinned --json output shape.
type automergeStatusJSON struct {
	Enabled bool   `json:"enabled"`
	Config  string `json:"config"`
	Repo    *struct {
		Root   string `json:"root"`
		Scopes []struct {
			Scope   string `json:"scope"`
			Present bool   `json:"present"`
		} `json:"scopes"`
	} `json:"repo,omitempty"`
}

func TestAutomergeOn_CreatesConfigAndPreservesKeys(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "cenci", "config.json")

	// First run creates the file and its parent dir.
	out, err := exec.Command(binaryPath, "automerge", "on", "--config", configPath, "--dir", t.TempDir()).CombinedOutput()
	if err != nil {
		t.Fatalf("automerge on: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "Automerge: enabled") {
		t.Errorf("automerge on output = %q, want to contain %q", out, "Automerge: enabled")
	}

	// Seed an unrelated key next to the switch, then toggle off: the key
	// must survive the raw-map round trip.
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("reading config: %v", err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		t.Fatalf("decoding config: %v\n%s", err, data)
	}
	top["defaultAgent"] = json.RawMessage(`"claude"`)
	seeded, err := json.Marshal(top)
	if err != nil {
		t.Fatalf("re-encoding config: %v", err)
	}
	if err := os.WriteFile(configPath, seeded, 0o600); err != nil {
		t.Fatalf("seeding config: %v", err)
	}

	out, err = exec.Command(binaryPath, "automerge", "off", "--config", configPath, "--dir", t.TempDir()).CombinedOutput()
	if err != nil {
		t.Fatalf("automerge off: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "Automerge: disabled") {
		t.Errorf("automerge off output = %q, want to contain %q", out, "Automerge: disabled")
	}
	data, err = os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("re-reading config: %v", err)
	}
	if !strings.Contains(string(data), `"defaultAgent"`) {
		t.Errorf("unrelated defaultAgent key not preserved, got:\n%s", data)
	}
	if !strings.Contains(string(data), `"enabled": false`) {
		t.Errorf("automerge.enabled not persisted false, got:\n%s", data)
	}
}

func TestAutomergeStatus_NoConfigFileReportsDisabled(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.json")

	out, err := exec.Command(binaryPath, "automerge", "status", "--config", configPath, "--dir", t.TempDir()).CombinedOutput()
	if err != nil {
		t.Fatalf("automerge status with no config file: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "Automerge: disabled") {
		t.Errorf("status output = %q, want to contain %q", out, "Automerge: disabled")
	}
	if _, statErr := os.Stat(configPath); !os.IsNotExist(statErr) {
		t.Errorf("status must never write the config file; stat err = %v", statErr)
	}
}

func TestAutomergeStatus_JSONIncludesRepoPolicyScopes(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.json")
	repoDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repoDir, ".cenci"), 0o755); err != nil {
		t.Fatal(err)
	}
	repoConfig := `{
  "isMonorepo": true,
  "projects": [
    {"slug": "api", "path": "packages/api", "automerge": {"protectedPaths": ["*secret*"], "maxChangedFiles": 8, "maxDiffLines": 400}},
    {"slug": "web", "path": "apps/web"}
  ]
}`
	if err := os.WriteFile(filepath.Join(repoDir, ".cenci", "config.json"), []byte(repoConfig), 0o600); err != nil {
		t.Fatal(err)
	}

	out, err := exec.Command(binaryPath, "automerge", "status", "--config", configPath, "--dir", repoDir, "--json").Output()
	if err != nil {
		t.Fatalf("automerge status --json: %v\n%s", err, out)
	}
	var got automergeStatusJSON
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("decoding status JSON: %v\n%s", err, out)
	}
	if got.Enabled {
		t.Error("enabled = true with no fleet config, want false")
	}
	if got.Config != configPath {
		t.Errorf("config = %q, want %q", got.Config, configPath)
	}
	if got.Repo == nil {
		t.Fatalf("repo section missing from %s", out)
	}
	present := map[string]bool{}
	for _, s := range got.Repo.Scopes {
		present[s.Scope] = s.Present
	}
	if !present["api"] {
		t.Errorf("scope api present = %v, want true (scopes: %+v)", present["api"], got.Repo.Scopes)
	}
	if webPresent, ok := present["web"]; !ok || webPresent {
		t.Errorf("scope web = (%v, found %v), want reported absent", webPresent, ok)
	}
}

// automergeStatusLines runs `automerge status` over a repo whose
// .cenci/config.json is repoConfig and returns its output lines.
func automergeStatusLines(t *testing.T, repoConfig string) []string {
	t.Helper()
	repoDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repoDir, ".cenci"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, ".cenci", "config.json"), []byte(repoConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(binaryPath, "automerge", "status", "--config", filepath.Join(t.TempDir(), "config.json"), "--dir", repoDir).CombinedOutput()
	if err != nil {
		t.Fatalf("automerge status: %v\n%s", err, out)
	}
	return strings.Split(string(out), "\n")
}

func requireStatusLine(t *testing.T, lines []string, want string) {
	t.Helper()
	for _, l := range lines {
		if l == want {
			return
		}
	}
	t.Errorf("status output has no line %q; got:\n%s", want, strings.Join(lines, "\n"))
}

func requireNoStatusLine(t *testing.T, lines []string, unwanted string) {
	t.Helper()
	for _, l := range lines {
		if l == unwanted {
			t.Errorf("status output unexpectedly has line %q; got:\n%s", unwanted, strings.Join(lines, "\n"))
		}
	}
}

// A project without its own block inherits the top-level policy in
// enforcement, so status must not report it as denying (#1618).
func TestAutomergeStatus_ProjectWithoutBlockInheritsValidTopLevel(t *testing.T) {
	lines := automergeStatusLines(t, `{
  "projects": [
    {"slug": "api", "path": "packages/api"},
    {"slug": "ui", "path": "packages/ui"}
  ],
  "automerge": {"protectedPaths": ["*secret*"], "maxChangedFiles": 10, "maxDiffLines": 400}
}`)
	requireStatusLine(t, lines, "  api: inherits top-level")
	requireStatusLine(t, lines, "  ui: inherits top-level")
	requireStatusLine(t, lines, "  top-level: files<=10 lines<=400 method=squash protected=1")
	requireNoStatusLine(t, lines, "  api: absent — denies (policy absent)")
	requireNoStatusLine(t, lines, "  ui: absent — denies (policy absent)")
}

func TestAutomergeStatus_ProjectWithoutBlockDeniesWhenNoTopLevel(t *testing.T) {
	lines := automergeStatusLines(t, `{"projects": [{"slug": "api", "path": "packages/api"}]}`)
	requireStatusLine(t, lines, "  api: absent — denies (policy absent)")
	requireStatusLine(t, lines, "  top-level: absent — denies (policy absent)")
}

func TestAutomergeStatus_ProjectWithOwnBlockReportedAsBefore(t *testing.T) {
	lines := automergeStatusLines(t, `{
  "projects": [
    {"slug": "api", "path": "packages/api", "automerge": {"protectedPaths": ["*secret*"], "maxChangedFiles": 8, "maxDiffLines": 300, "mergeMethod": "squash"}}
  ],
  "automerge": {"maxChangedFiles": 10, "maxDiffLines": 400}
}`)
	requireStatusLine(t, lines, "  api: files<=8 lines<=300 method=squash protected=1")
	requireStatusLine(t, lines, "  top-level: files<=10 lines<=400 method=squash protected=0")
}

func TestAutomergeStatus_ProjectWithoutBlockDeniesWhenTopLevelMalformed(t *testing.T) {
	lines := automergeStatusLines(t, `{
  "projects": [{"slug": "api", "path": "packages/api"}],
  "automerge": {"maxChangedFiles": 10}
}`)
	requireStatusLine(t, lines, "  api: inherits top-level — denies (automerge policy malformed)")
	requireStatusLine(t, lines, "  top-level: malformed — denies (needs positive maxChangedFiles and maxDiffLines)")
	requireNoStatusLine(t, lines, "  api: inherits top-level")
}

// A wrong-typed field makes the whole file unreadable to babysit, so status
// reports that instead of per-scope lines.
func TestAutomergeStatus_WrongTypedFieldReportsUnreadableWithoutScopeLines(t *testing.T) {
	lines := automergeStatusLines(t, `{
  "projects": [{"slug": "api", "path": "packages/api"}],
  "automerge": {"maxChangedFiles": "x", "maxDiffLines": 400}
}`)
	found := false
	for _, l := range lines {
		if strings.HasPrefix(l, "Repo policy: unreadable or malformed — every PR denies until fixed") {
			found = true
		}
		if strings.HasPrefix(l, "  api:") || strings.HasPrefix(l, "  top-level:") {
			t.Errorf("unexpected per-scope line %q", l)
		}
	}
	if !found {
		t.Errorf("no unreadable-or-malformed line; got:\n%s", strings.Join(lines, "\n"))
	}
}

// --json keeps its shape and exit code; an inheriting project only gains the
// additive "inherits" marker (#1618).
func TestAutomergeStatus_JSONMarksInheritingProject(t *testing.T) {
	repoDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repoDir, ".cenci"), 0o755); err != nil {
		t.Fatal(err)
	}
	repoConfig := `{
  "projects": [{"slug": "api", "path": "packages/api"}],
  "automerge": {"maxChangedFiles": 10, "maxDiffLines": 400}
}`
	if err := os.WriteFile(filepath.Join(repoDir, ".cenci", "config.json"), []byte(repoConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(binaryPath, "automerge", "status", "--config", filepath.Join(t.TempDir(), "config.json"), "--dir", repoDir, "--json").Output()
	if err != nil {
		t.Fatalf("automerge status --json: %v\n%s", err, out)
	}
	var got struct {
		Repo struct {
			Scopes []struct {
				Scope    string `json:"scope"`
				Present  bool   `json:"present"`
				Inherits bool   `json:"inherits"`
			} `json:"scopes"`
		} `json:"repo"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("decoding status JSON: %v\n%s", err, out)
	}
	for _, s := range got.Repo.Scopes {
		switch s.Scope {
		case "api":
			if s.Present || !s.Inherits {
				t.Errorf("api scope = %+v, want present=false inherits=true", s)
			}
		case "":
			if !s.Present || s.Inherits {
				t.Errorf("top-level scope = %+v, want present=true inherits=false", s)
			}
		}
	}
}

func TestAutomergeUnknownSubcommandExits2(t *testing.T) {
	cmd := exec.Command(binaryPath, "automerge", "enable")
	out, err := cmd.CombinedOutput()
	exitErr, ok := err.(*exec.ExitError)
	if !ok || exitErr.ExitCode() != 2 {
		t.Fatalf("automerge enable: err = %v (out %q), want exit 2", err, out)
	}
	if !strings.Contains(string(out), "unknown subcommand") {
		t.Errorf("output = %q, want an unknown-subcommand hint", out)
	}
}

func TestAutomergeNoSubcommandExits2(t *testing.T) {
	cmd := exec.Command(binaryPath, "automerge")
	out, err := cmd.CombinedOutput()
	exitErr, ok := err.(*exec.ExitError)
	if !ok || exitErr.ExitCode() != 2 {
		t.Fatalf("bare automerge: err = %v (out %q), want exit 2", err, out)
	}
	if !strings.Contains(string(out), "on, off, or status") {
		t.Errorf("output = %q, want a subcommand hint", out)
	}
}
