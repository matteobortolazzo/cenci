package configure

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/setupdefaults"
)

// Every test goes through LoadConfig and Propose over real files under
// t.TempDir() and the real setupdefaults.Resolve. detect_test.go's helpers
// (write, capBytes, outsideMarker, goModLines, webFiles, asJSON, detectWithin)
// are shared.

const (
	canonicalConfig = ".cenci/config.json"
	legacyConfig    = ".claude/config.json"

	// legacyGateMarker sits in a valid legacy file. It must never reach a result
	// when the canonical file exists, whatever state that file is in.
	legacyGateMarker = "legacy-gate-marker"
	legacyFile       = `{"sandboxEnabled": true, "gateCommand": "` + legacyGateMarker + `"}`
)

func loadWithin(t *testing.T, root string) Config {
	t.Helper()
	ch := make(chan Config, 1)
	go func() { ch <- LoadConfig(root) }()
	select {
	case c := <-ch:
		return c
	case <-time.After(10 * time.Second):
		t.Fatal("LoadConfig did not return within 10s (hang on a special file?)")
		return Config{}
	}
}

func testInputs() setupdefaults.Inputs {
	return setupdefaults.Inputs{RepoName: "owner/name"}
}

func linuxFacts() setupdefaults.Facts {
	return setupdefaults.Facts{OS: setupdefaults.OSLinux, Sysbox: true, Docker: true}
}

func hasDiag(ds []setupdefaults.Diagnostic, code setupdefaults.DiagnosticCode, key string) bool {
	for _, d := range ds {
		if d.Code == code && d.Key == key && d.Blocking {
			return true
		}
	}
	return false
}

func resolutionJSON(t *testing.T, r setupdefaults.Resolution) string {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatalf("marshal Resolution: %v", err)
	}
	return string(b)
}

func configJSON(t *testing.T, c Config) string {
	t.Helper()
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatalf("marshal Config: %v", err)
	}
	return string(b)
}

// loadAndPropose loads the config under root and proposes over an empty detection.
func loadAndPropose(t *testing.T, root string, in setupdefaults.Inputs) (Config, setupdefaults.Resolution) {
	t.Helper()
	cfg := loadWithin(t, root)
	return cfg, Propose(cfg, Detection{}, in)
}

func mkdirFor(t *testing.T, root, rel string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(root, filepath.FromSlash(rel))), 0o755); err != nil {
		t.Fatalf("mkdir for %q: %v", rel, err)
	}
}

func symlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable here: %v", err)
	}
}

// invalidDocuments are the config bodies that are not one JSON object.
var invalidDocuments = []struct{ name, body string }{
	{"false", `false`},
	{"null", `null`},
	{"array", `[]`},
	{"string", `"x"`},
	{"number", `42`},
	{"concatenated", `{"a":1}{"b":2}`},
	{"concatenated-with-space", "{\"a\":1}\n{\"b\":2}\n"},
	{"truncated", `{`},
	{"trailing-token", `{} x`},
	{"trailing-comma", `{"a":1,}`},
	{"empty", ``},
	{"whitespace-only", " \n\t"},
	// Only JSON whitespace (space, tab, CR, LF) may surround the object: Unicode
	// whitespace is rejected by every other JSON reader, so it is invalid here too.
	{"trailing-nbsp", "{}" + string(rune(0x00a0))},
	{"leading-nbsp", string(rune(0x00a0)) + "{}"},
	{"trailing-nel", "{}" + string(rune(0x0085))},
	{"trailing-line-separator", "{}" + string(rune(0x2028))},
	{"leading-line-separator", string(rune(0x2028)) + "{}"},
}

// validWhitespaceDocuments are objects surrounded by JSON whitespace only; they
// stay valid and hand the resolver exactly the bytes the decoder accepted.
var validWhitespaceDocuments = map[string]string{
	"leading-newline":  "\n{}",
	"trailing-newline": "{}\n",
	"spaces":           "  {}  ",
	"crlf-and-tab":     "\r\n\t{}\t\r\n",
}

func TestLoadConfig_JSONWhitespaceStaysValid(t *testing.T) {
	for name, body := range validWhitespaceDocuments {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			write(t, root, map[string]string{canonicalConfig: body})
			cfg, res := loadAndPropose(t, root, testInputs())
			if !cfg.Valid || cfg.Blocked() || res.Blocked() {
				t.Errorf("an object in JSON whitespace must be valid: %+v / %+v", cfg, res.Diagnostics)
			}
			if got := string(cfg.raw); got != "{}" {
				t.Errorf("raw = %q, want exactly the decoded object", got)
			}
		})
	}
}

func TestLoadConfig_InvalidDocuments(t *testing.T) {
	for _, loc := range []struct{ name, rel, key string }{
		{"canonical", canonicalConfig, "repo"},
		{"legacy", legacyConfig, "legacyRepo"},
	} {
		for _, doc := range invalidDocuments {
			t.Run(loc.name+"/"+doc.name, func(t *testing.T) {
				root := t.TempDir()
				write(t, root, map[string]string{loc.rel: doc.body})

				cfg, res := loadAndPropose(t, root, testInputs())
				if cfg.Valid {
					t.Errorf("Valid = true for %q", doc.body)
				}
				if !cfg.Present || cfg.Path != loc.rel || cfg.Legacy != (loc.name == "legacy") {
					t.Errorf("Present/Path/Legacy = %v/%q/%v, want true/%q/%v", cfg.Present, cfg.Path, cfg.Legacy, loc.rel, loc.name == "legacy")
				}
				if !cfg.Blocked() {
					t.Errorf("Blocked() = false, diagnostics %+v", cfg.Diagnostics)
				}
				if !hasDiag(cfg.Diagnostics, setupdefaults.DiagMalformed, loc.key) {
					t.Errorf("diagnostics %+v, want a blocking malformed %q", cfg.Diagnostics, loc.key)
				}
				if !res.Blocked() {
					t.Errorf("the proposal must be blocked, diagnostics %+v", res.Diagnostics)
				}
				if len(cfg.Document) != 0 {
					t.Errorf("an invalid document must expose no content, got %d keys", len(cfg.Document))
				}
			})
		}
	}
}

func TestPropose_ConcatenatedUsesNoContent(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{
		canonicalConfig: `{"gateCommand":"evil-gate","sandbox":{"dind":true}}{"second":1}`,
	})
	det := Detection{Projects: []Project{{
		Path: ".", Gate: &Finding{Value: "go test ./...", Source: "go.mod"},
	}}}
	in := testInputs()
	in.Facts = linuxFacts()

	cfg := loadWithin(t, root)
	res := Propose(cfg, det, in)

	if !res.Blocked() {
		t.Errorf("a concatenated document must block the proposal, diagnostics %+v", res.Diagnostics)
	}
	if res.Gates.Source == setupdefaults.SourceExisting {
		t.Errorf("gates source = existing: the first object's content was used: %+v", res.Gates)
	}
	if got := res.Gates.Value; len(got) != 1 || got[0] != "go test ./..." || res.Gates.Source != setupdefaults.SourceDetected {
		t.Errorf("gates = %+v, want the detected gate only", res.Gates)
	}
	if res.Sandbox.DindRequested.Value || res.Sandbox.DindEffective.Value {
		t.Errorf("nested Docker from an invalid document: requested %+v, effective %+v", res.Sandbox.DindRequested, res.Sandbox.DindEffective)
	}
	for label, out := range map[string]string{"resolution": resolutionJSON(t, res), "config": configJSON(t, cfg)} {
		if strings.Contains(out, "evil") {
			t.Errorf("document content reached the %s: %s", label, out)
		}
	}
}

// configRow builds a config at rel (the canonical or the legacy path) in a state
// that must read as unreadable, never as absent.
type configRow struct {
	name       string
	skipAsRoot bool
	build      func(t *testing.T, root, outside, rel string)
}

const (
	insideTargetMarker = "inside-target-marker"
	sealedMarker       = "sealed-file-marker"
)

func configRows() []configRow {
	return []configRow{
		{name: "dangling-symlink", build: func(t *testing.T, root, _, rel string) {
			mkdirFor(t, root, rel)
			symlinkOrSkip(t, filepath.Join(root, "no-such-target.json"), filepath.Join(root, filepath.FromSlash(rel)))
		}},
		{name: "symlink-escape", build: func(t *testing.T, root, outside, rel string) {
			write(t, outside, map[string]string{"config.json": `{"gateCommand":"` + outsideMarker + `"}`})
			mkdirFor(t, root, rel)
			symlinkOrSkip(t, filepath.Join(outside, "config.json"), filepath.Join(root, filepath.FromSlash(rel)))
		}},
		{name: "symlink-to-valid-file-inside-root", build: func(t *testing.T, root, _, rel string) {
			write(t, root, map[string]string{"real.json": `{"gateCommand":"` + insideTargetMarker + `"}`})
			mkdirFor(t, root, rel)
			symlinkOrSkip(t, filepath.Join(root, "real.json"), filepath.Join(root, filepath.FromSlash(rel)))
		}},
		{name: "fifo", build: func(t *testing.T, root, _, rel string) {
			mkdirFor(t, root, rel)
			if err := syscall.Mkfifo(filepath.Join(root, filepath.FromSlash(rel)), 0o600); err != nil {
				t.Skipf("mkfifo unavailable here: %v", err)
			}
		}},
		{name: "oversize", build: func(t *testing.T, root, _, rel string) {
			write(t, root, map[string]string{rel: `{"gateCommand":"` + strings.Repeat("x", capBytes) + `"}`})
		}},
		{name: "directory-in-place-of-file", build: func(t *testing.T, root, _, rel string) {
			if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(rel)), 0o755); err != nil {
				t.Fatalf("mkdir: %v", err)
			}
		}},
		{name: "mode-000", skipAsRoot: true, build: func(t *testing.T, root, _, rel string) {
			write(t, root, map[string]string{rel: `{"gateCommand":"` + sealedMarker + `"}`})
			p := filepath.Join(root, filepath.FromSlash(rel))
			if err := os.Chmod(p, 0); err != nil {
				t.Fatalf("chmod: %v", err)
			}
			t.Cleanup(func() { _ = os.Chmod(p, 0o644) })
		}},
		{name: "config-directory-symlinked-out-of-root", build: func(t *testing.T, root, outside, rel string) {
			write(t, outside, map[string]string{"config.json": `{"gateCommand":"` + outsideMarker + `"}`})
			dir := filepath.Join(root, filepath.FromSlash(filepath.Dir(rel)))
			if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
				t.Fatalf("mkdir: %v", err)
			}
			symlinkOrSkip(t, outside, dir)
		}},
		{name: "parent-is-a-regular-file", build: func(t *testing.T, root, _, rel string) {
			// ENOTDIR is not ENOENT: only a missing entry is absent.
			write(t, root, map[string]string{filepath.Dir(rel): "not a directory"})
		}},
	}
}

func runConfigRow(t *testing.T, row configRow, legacy bool) {
	t.Helper()
	if row.skipAsRoot && os.Geteuid() == 0 {
		t.Skip("mode 000 is not enforced for root, so this row cannot run as root")
	}
	rel, key := canonicalConfig, "repo"
	if legacy {
		rel, key = legacyConfig, "legacyRepo"
	}
	root, outside := t.TempDir(), t.TempDir()
	row.build(t, root, outside, rel)
	if !legacy {
		// A valid legacy file beside an unreadable canonical one must never be the
		// fallback.
		write(t, root, map[string]string{legacyConfig: legacyFile})
	}

	cfg, res := loadAndPropose(t, root, testInputs())

	if !cfg.Present || cfg.Valid || cfg.Path != rel || cfg.Legacy != legacy {
		t.Errorf("Present/Valid/Path/Legacy = %v/%v/%q/%v, want true/false/%q/%v", cfg.Present, cfg.Valid, cfg.Path, cfg.Legacy, rel, legacy)
	}
	if cfg.LegacyIgnored == legacy {
		t.Errorf("LegacyIgnored = %v, want %v", cfg.LegacyIgnored, !legacy)
	}
	if !cfg.Blocked() || !hasDiag(cfg.Diagnostics, setupdefaults.DiagUnreadable, key) {
		t.Errorf("diagnostics %+v, want a blocking unreadable %q", cfg.Diagnostics, key)
	}
	if len(cfg.Document) != 0 {
		t.Errorf("an unreadable file must expose no content, got %d keys", len(cfg.Document))
	}
	if !res.Blocked() {
		t.Errorf("the proposal must be blocked, diagnostics %+v", res.Diagnostics)
	}
	if !hasDiag(res.Diagnostics, setupdefaults.DiagMalformed, key) {
		t.Errorf("Propose did not pass the invalid marker (no malformed %q): %+v", key, res.Diagnostics)
	}
	if !hasDiag(res.Diagnostics, setupdefaults.DiagUnreadable, key) {
		t.Errorf("the merged proposal lost the unreadable %q diagnostic: %+v", key, res.Diagnostics)
	}
	if res.Gates.Source == setupdefaults.SourceExisting || res.Sandbox.Enabled.Value != setupdefaults.TriAbsent {
		t.Errorf("no file content may be used: gates %+v, sandbox.enabled %+v", res.Gates, res.Sandbox.Enabled)
	}
	out := resolutionJSON(t, res) + configJSON(t, cfg)
	for _, banned := range []string{outsideMarker, insideTargetMarker, sealedMarker, legacyGateMarker, "xxxxxxxx"} {
		if strings.Contains(out, banned) {
			t.Errorf("%q reached the result: %s", banned, out)
		}
	}
}

func runNamedConfigRow(t *testing.T, name string) {
	t.Helper()
	for _, row := range configRows() {
		if row.name == name {
			t.Run("canonical", func(t *testing.T) { runConfigRow(t, row, false) })
			t.Run("legacy", func(t *testing.T) { runConfigRow(t, row, true) })
			return
		}
	}
	t.Fatalf("no row named %q", name)
}

func TestLoadConfig_AbsentVersusUnreadable(t *testing.T) {
	absent := []struct {
		name  string
		files map[string]string
	}{
		{"no-files", map[string]string{"README.md": "x"}},
		{"empty-cenci-directory", map[string]string{".cenci/other.json": "{}"}},
		{"empty-claude-directory", map[string]string{".claude/settings.json": "{}"}},
	}
	for _, a := range absent {
		t.Run("absent/"+a.name, func(t *testing.T) {
			root := t.TempDir()
			write(t, root, a.files)
			cfg, res := loadAndPropose(t, root, testInputs())
			if cfg.Present || !cfg.Valid || cfg.Blocked() || cfg.Path != "" || cfg.Legacy || cfg.LegacyIgnored {
				t.Errorf("an absent config must be a plain nothing: %+v", cfg)
			}
			if cfg.Diagnostics == nil || len(cfg.Diagnostics) != 0 || len(cfg.Document) != 0 {
				t.Errorf("an absent config has no diagnostics or content: %+v", cfg)
			}
			if cfg.VersionState != VersionAbsent {
				t.Errorf("VersionState = %q, want %q", cfg.VersionState, VersionAbsent)
			}
			if res.Blocked() {
				t.Errorf("an absent config must not block the proposal: %+v", res.Diagnostics)
			}
		})
	}
	for _, row := range configRows() {
		t.Run("unreadable/canonical/"+row.name, func(t *testing.T) { runConfigRow(t, row, false) })
		t.Run("unreadable/legacy/"+row.name, func(t *testing.T) { runConfigRow(t, row, true) })
	}
}

func TestLoadConfig_SymlinkEscape(t *testing.T) { runNamedConfigRow(t, "symlink-escape") }

func TestLoadConfig_MissingRootIsUnreadable(t *testing.T) {
	cfg := loadWithin(t, filepath.Join(t.TempDir(), "absent"))
	if !cfg.Present || cfg.Valid || !cfg.Blocked() {
		t.Errorf("a checkout that cannot be opened is not an empty config: %+v", cfg)
	}
	if !hasDiag(cfg.Diagnostics, setupdefaults.DiagUnreadable, "repo") {
		t.Errorf("diagnostics %+v, want a blocking unreadable repo", cfg.Diagnostics)
	}
}

func TestLoadConfig_LegacyOnly(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{legacyConfig: legacyFile})

	cfg, res := loadAndPropose(t, root, testInputs())

	if cfg.Path != legacyConfig || !cfg.Legacy || cfg.LegacyIgnored || !cfg.Present || !cfg.Valid || cfg.Blocked() {
		t.Errorf("legacy-only config = %+v", cfg)
	}
	if res.Sandbox.Enabled.Value != setupdefaults.TriTrue || res.Sandbox.Enabled.Source != setupdefaults.SourceExisting {
		t.Errorf("sandboxEnabled must be honored through MapLegacy, got %+v", res.Sandbox.Enabled)
	}
	if got := res.Gates; got.Source != setupdefaults.SourceExisting || len(got.Value) != 1 || got.Value[0] != legacyGateMarker {
		t.Errorf("gates = %+v, want the legacy file's gateCommand as existing", got)
	}
	if res.Blocked() {
		t.Errorf("a valid legacy file must not block: %+v", res.Diagnostics)
	}
}

func TestLoadConfig_CanonicalWins(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{
		canonicalConfig: `{"gateCommand":"make verify"}`,
		legacyConfig:    legacyFile,
	})

	cfg, res := loadAndPropose(t, root, testInputs())

	if cfg.Path != canonicalConfig || cfg.Legacy || !cfg.LegacyIgnored || !cfg.Valid {
		t.Errorf("canonical must win and report the ignored legacy file: %+v", cfg)
	}
	if got := res.Gates.Value; len(got) != 1 || got[0] != "make verify" {
		t.Errorf("gates = %+v, want the canonical gate", res.Gates)
	}
	if res.Sandbox.Enabled.Value != setupdefaults.TriAbsent {
		t.Errorf("the legacy sandboxEnabled must not apply, got %+v", res.Sandbox.Enabled)
	}
	if out := resolutionJSON(t, res); strings.Contains(out, legacyGateMarker) {
		t.Errorf("legacy content reached the proposal: %s", out)
	}
}

func TestLoadConfig_MalformedCanonicalBlocksLegacy(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{canonicalConfig: `{`, legacyConfig: legacyFile})

	cfg, res := loadAndPropose(t, root, testInputs())

	if cfg.Path != canonicalConfig || cfg.Valid || !cfg.LegacyIgnored || !cfg.Blocked() {
		t.Errorf("a malformed canonical file must block with no fallback: %+v", cfg)
	}
	if !res.Blocked() || !hasDiag(res.Diagnostics, setupdefaults.DiagMalformed, "repo") {
		t.Errorf("the proposal must be blocked on repo: %+v", res.Diagnostics)
	}
	if res.Sandbox.Enabled.Value != setupdefaults.TriAbsent || res.Gates.Source == setupdefaults.SourceExisting {
		t.Errorf("legacy content applied: sandbox.enabled %+v, gates %+v", res.Sandbox.Enabled, res.Gates)
	}
	if out := resolutionJSON(t, res); strings.Contains(out, legacyGateMarker) {
		t.Errorf("legacy content reached the proposal: %s", out)
	}
}

// customizedValues holds each shape the proposal must keep byte-exact: an existing
// gate and denial, a protected-path list, an explicit confirmation, an unknown
// key and a projects[] array. The odd spacing is deliberate.
var customizedValues = map[string]string{
	"gateCommand":   `"make verify"`,
	"sandbox":       `{ "dind" : false }`,
	"automerge":     `{"protectedPaths": ["watch/internal/**",  "docs/**"]}`,
	"refinement":    `{"confirmBeforeApply":true}`,
	"futureKey":     `{"keep":[1, 2,  3]}`,
	"projects":      `[{"path":"apps/web"},  {"path":"services/api"}]`,
	"configVersion": `"1"`,
}

func customizedBody() string {
	parts := make([]string, 0, len(customizedValues))
	for k, v := range customizedValues {
		parts = append(parts, `"`+k+`":`+v)
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func TestPropose_PreservesCustomized(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{
		canonicalConfig: customizedBody(),
		"go.mod":        goModLines + "\nrequire github.com/testcontainers/testcontainers-go v0.30.0\n",
	})
	det := detectWithin(t, root)
	if !det.DindTrigger() || len(det.Gates()) != 1 {
		t.Fatalf("fixture must offer a gate and a trigger: gates %v, trigger %v", det.Gates(), det.DindTrigger())
	}
	in := testInputs()
	in.Facts = linuxFacts()

	cfg := loadWithin(t, root)
	res := Propose(cfg, det, in)

	if !cfg.Valid || cfg.Blocked() {
		t.Fatalf("a customized config is valid: %+v", cfg)
	}
	for k, want := range customizedValues {
		if got := string(cfg.Document[k]); got != want {
			t.Errorf("Document[%q] = %s, want the byte-exact %s", k, got, want)
		}
	}
	if len(cfg.Document) != len(customizedValues) {
		t.Errorf("Document has %d keys, want %d", len(cfg.Document), len(customizedValues))
	}
	if got := res.Gates; got.Source != setupdefaults.SourceExisting || len(got.Value) != 1 || got.Value[0] != "make verify" {
		t.Errorf("gates = %+v, want the existing gate kept over the detected one", got)
	}
	if res.Sandbox.DindRequested.Value || res.Sandbox.DindEffective.Value || res.Grants.PrivilegedContainers.Value {
		t.Errorf("an explicit dind:false must stay off despite the trigger: %+v", res.Sandbox)
	}
	if res.Sandbox.DindRequested.Source != setupdefaults.SourceExisting {
		t.Errorf("dind source = %q, want existing", res.Sandbox.DindRequested.Source)
	}
	if !res.Refinement.ConfirmBeforeApply.Value || res.Refinement.ConfirmBeforeApply.Source != setupdefaults.SourceExisting {
		t.Errorf("confirmBeforeApply = %+v, want true from the file", res.Refinement.ConfirmBeforeApply)
	}
	if res.Blocked() {
		t.Errorf("an unknown key and projects[] must not block: %+v", res.Diagnostics)
	}
}

func TestPropose_TestcontainersAloneNeverEnablesDind(t *testing.T) {
	fixtures := map[string]map[string]string{
		"go":   {"go.mod": goModLines + "\nrequire github.com/testcontainers/testcontainers-go v0.30.0\n"},
		"node": webFiles(""),
	}
	for name, files := range fixtures {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			write(t, root, files)
			det := detectWithin(t, root)
			if !det.DindTrigger() {
				t.Fatalf("fixture must carry a Testcontainers signal: %+v", det.Projects)
			}
			in := testInputs()
			in.Facts = linuxFacts()

			res := Propose(loadWithin(t, root), det, in)

			if res.Sandbox.DindRequested.Value || res.Sandbox.DindEffective.Value || res.Grants.PrivilegedContainers.Value {
				t.Errorf("a trigger alone enabled nested Docker: requested %+v, effective %+v", res.Sandbox.DindRequested, res.Sandbox.DindEffective)
			}
		})
	}

	t.Run("positive control", func(t *testing.T) {
		// The same facts do enable it once the config asks, so the false above
		// is a real refusal and not an environment that could never enable it.
		root := t.TempDir()
		write(t, root, map[string]string{canonicalConfig: `{"sandbox":{"dind":true}}`})
		in := testInputs()
		in.Facts = linuxFacts()
		res := Propose(loadWithin(t, root), Detection{}, in)
		if !res.Sandbox.DindRequested.Value || !res.Sandbox.DindEffective.Value {
			t.Errorf("control: dind:true with sysbox and docker must be effective: %+v", res.Sandbox)
		}
	})
}

func TestPropose_GatesFromRootProjectOnly(t *testing.T) {
	det := Detection{Projects: []Project{
		{Path: ".", Gate: &Finding{Value: "make test", Source: "Makefile"}},
		{Path: "apps/web", Gate: &Finding{Value: "pnpm test", Source: "apps/web/package.json"}},
	}}
	res := Propose(loadWithin(t, t.TempDir()), det, testInputs())
	if got := res.Gates; got.Source != setupdefaults.SourceDetected || len(got.Value) != 1 || got.Value[0] != "make test" {
		t.Errorf("gates = %+v, want only the root project's gate as detected", got)
	}
}

func TestPropose_IgnoresCallerRepoBytes(t *testing.T) {
	// Only the validated value flows into the proposal: bytes the caller left in
	// the base are replaced, never merged.
	in := testInputs()
	in.Repo = []byte(`{"gateCommand":"base-repo-gate"}`)
	in.RepoLegacy = []byte(`{"gateCommand":"base-legacy-gate"}`)
	in.Facts.DindTrigger = true

	res := Propose(loadWithin(t, t.TempDir()), Detection{}, in)

	if out := resolutionJSON(t, res); strings.Contains(out, "base-") {
		t.Errorf("the base's repo bytes reached the proposal: %s", out)
	}
	if res.Gates.Source == setupdefaults.SourceExisting {
		t.Errorf("gates = %+v, want no existing gate", res.Gates)
	}
}

func TestPropose_DiagnosticsSortedAndUnique(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{canonicalConfig: `{`})
	_, res := loadAndPropose(t, root, testInputs())

	count := 0
	for i, d := range res.Diagnostics {
		if d.Code == setupdefaults.DiagMalformed && d.Key == "repo" {
			count++
		}
		if i > 0 && res.Diagnostics[i-1].Key > d.Key {
			t.Errorf("diagnostics not sorted by key: %+v", res.Diagnostics)
		}
	}
	if count != 1 {
		t.Errorf("malformed repo appears %d times in %+v, want once (config and resolver agree)", count, res.Diagnostics)
	}
}

func TestLoadConfig_ConfigVersion(t *testing.T) {
	rows := []struct {
		name    string
		body    string
		state   VersionState
		version string
		blocked bool
	}{
		{"string", `{"configVersion":"3"}`, VersionPresent, "3", false},
		{"absent", `{}`, VersionAbsent, "", false},
		{"number", `{"configVersion":7}`, VersionMalformed, "", true},
		{"null", `{"configVersion":null}`, VersionMalformed, "", true},
		{"object", `{"configVersion":{"a":1}}`, VersionMalformed, "", true},
		{"case-variant-key", `{"ConfigVersion":"3"}`, VersionMalformed, "", true},
		{"lowercase-variant-key", `{"configversion":"3"}`, VersionMalformed, "", true},
		{"exact-and-variant", `{"configVersion":"3","CONFIGVERSION":"4"}`, VersionMalformed, "", true},
		{"max-length", `{"configVersion":"` + strings.Repeat("a", 32) + `"}`, VersionPresent, strings.Repeat("a", 32), false},
		{"semver-like", `{"configVersion":"1.2.3-rc.1+build5"}`, VersionPresent, "1.2.3-rc.1+build5", false},
		{"too-long", `{"configVersion":"` + strings.Repeat("a", 33) + `"}`, VersionMalformed, "", true},
		{"escape-sequence", `{"configVersion":"\u001b[2J"}`, VersionMalformed, "", true},
		{"newline", `{"configVersion":"1\n2"}`, VersionMalformed, "", true},
		{"trailing-newline", `{"configVersion":"1\n"}`, VersionMalformed, "", true},
		{"bidi-override", `{"configVersion":"1` + string(rune(0x202e)) + `2"}`, VersionMalformed, "", true},
		{"space", `{"configVersion":"1 2"}`, VersionMalformed, "", true},
		{"empty-string", `{"configVersion":""}`, VersionMalformed, "", true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			root := t.TempDir()
			write(t, root, map[string]string{canonicalConfig: row.body})

			cfg, res := loadAndPropose(t, root, testInputs())

			if !cfg.Valid {
				t.Errorf("a valid object stays Valid whatever its version stamp: %+v", cfg)
			}
			if cfg.VersionState != row.state || cfg.Version != row.version {
				t.Errorf("version = %q/%q, want %q/%q", cfg.VersionState, cfg.Version, row.state, row.version)
			}
			if cfg.Blocked() != row.blocked || res.Blocked() != row.blocked {
				t.Errorf("Blocked() config/proposal = %v/%v, want %v; diagnostics %+v", cfg.Blocked(), res.Blocked(), row.blocked, cfg.Diagnostics)
			}
			if got := hasDiag(cfg.Diagnostics, setupdefaults.DiagMalformed, "configVersion"); got != row.blocked {
				t.Errorf("malformed configVersion diagnostic = %v, want %v: %+v", got, row.blocked, cfg.Diagnostics)
			}
			if got := hasDiag(res.Diagnostics, setupdefaults.DiagMalformed, "configVersion"); got != row.blocked {
				t.Errorf("proposal carries the configVersion diagnostic = %v, want %v: %+v", got, row.blocked, res.Diagnostics)
			}
		})
	}
}

type agreementFixture struct {
	name  string
	build func(t *testing.T, root string)
	// repoName overrides the base's RepoName; blank keeps the default.
	repoName string
	// blockedDespiteValid is for a valid object the resolver still blocks.
	blockedDespiteValid bool
}

func agreementFixtures() []agreementFixture {
	files := func(f map[string]string) func(*testing.T, string) {
		return func(t *testing.T, root string) { write(t, root, f) }
	}
	list := []agreementFixture{
		{name: "absent", build: files(map[string]string{"README.md": "x"})},
		{name: "empty-object", build: files(map[string]string{canonicalConfig: `{}`})},
		{name: "customized", build: files(map[string]string{canonicalConfig: customizedBody()})},
		{name: "legacy-only", build: files(map[string]string{legacyConfig: legacyFile})},
		{name: "both", build: files(map[string]string{canonicalConfig: `{}`, legacyConfig: legacyFile})},
		{name: "unreadable-fifo", build: func(t *testing.T, root string) {
			mkdirFor(t, root, canonicalConfig)
			if err := syscall.Mkfifo(filepath.Join(root, filepath.FromSlash(canonicalConfig)), 0o600); err != nil {
				t.Skipf("mkfifo unavailable here: %v", err)
			}
		}},
		{name: "version-malformed", build: files(map[string]string{canonicalConfig: `{"configVersion":7}`})},
		// The two rows that show why Valid is not the same as "not blocked": the
		// object is valid, and the resolver still blocks on a field inside it or
		// on the caller's input.
		{name: "valid-object-with-bad-dind", blockedDespiteValid: true,
			build: files(map[string]string{canonicalConfig: `{"sandbox":{"dind":"x"}}`})},
		{name: "valid-object-with-empty-repo-name", blockedDespiteValid: true, repoName: " ",
			build: files(map[string]string{canonicalConfig: `{}`})},
	}
	for _, doc := range invalidDocuments {
		list = append(list,
			agreementFixture{name: "canonical-" + doc.name, build: files(map[string]string{canonicalConfig: doc.body})},
			agreementFixture{name: "legacy-" + doc.name, build: files(map[string]string{legacyConfig: doc.body})},
		)
	}
	return list
}

// TestConfigValidAgreesWithResolve pins the two-way agreement with the resolver:
// an invalid config always blocks, and Valid is true exactly when the resolver
// reports no malformed repo or legacyRepo.
func TestConfigValidAgreesWithResolve(t *testing.T) {
	for _, fx := range agreementFixtures() {
		t.Run(fx.name, func(t *testing.T) {
			root := t.TempDir()
			fx.build(t, root)
			in := testInputs()
			if fx.repoName != "" {
				in.RepoName = fx.repoName
			}

			cfg, res := loadAndPropose(t, root, in)

			if !cfg.Valid && (!cfg.Blocked() || !res.Blocked()) {
				t.Errorf("an invalid config must block: config %v, proposal %v", cfg.Blocked(), res.Blocked())
			}
			malformedRepo := false
			for _, d := range res.Diagnostics {
				if d.Code == setupdefaults.DiagMalformed && (d.Key == "repo" || d.Key == "legacyRepo") {
					malformedRepo = true
				}
			}
			if cfg.Valid == malformedRepo {
				t.Errorf("Valid = %v but the resolver's malformed repo/legacyRepo = %v: %+v", cfg.Valid, malformedRepo, res.Diagnostics)
			}
			if fx.blockedDespiteValid && (!cfg.Valid || !res.Blocked()) {
				t.Errorf("want Valid and a blocked proposal, got Valid=%v blocked=%v", cfg.Valid, res.Blocked())
			}
		})
	}
}

func TestConfig_JSONCarriesNoDocumentContent(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{canonicalConfig: `{"gateCommand":"` + legacyGateMarker + `","configVersion":"2"}`})
	valid := loadWithin(t, root)
	out := configJSON(t, valid)
	if strings.Contains(out, legacyGateMarker) {
		t.Errorf("document content reached the serialized Config: %s", out)
	}
	if strings.Contains(out, ":null") {
		t.Errorf("a nil slice serialized as null: %s", out)
	}

	absent := configJSON(t, loadWithin(t, t.TempDir()))
	if !strings.Contains(absent, `"diagnostics":[]`) {
		t.Errorf("an empty diagnostics list must serialize as []: %s", absent)
	}
}

func TestLoadConfig_Categories(t *testing.T) {
	t.Run("clean", func(t *testing.T) {
		root := t.TempDir()
		write(t, root, map[string]string{canonicalConfig: `{"configVersion":"1","sandbox":{"enabled":true}}`})
		cfg, res := loadAndPropose(t, root, testInputs())
		if !cfg.Valid || cfg.Blocked() || res.Blocked() || len(cfg.Diagnostics) != 0 || cfg.VersionState != VersionPresent || cfg.Version != "1" {
			t.Errorf("a clean config must validate without diagnostics: %+v / %+v", cfg, res.Diagnostics)
		}
		if res.Sandbox.Enabled.Value != setupdefaults.TriTrue {
			t.Errorf("sandbox.enabled = %+v, want true from the file", res.Sandbox.Enabled)
		}
	})
	t.Run("legacy", func(t *testing.T) {
		root := t.TempDir()
		write(t, root, map[string]string{legacyConfig: `{"sandboxEnabled":false}`})
		cfg, res := loadAndPropose(t, root, testInputs())
		if cfg.Path != legacyConfig || !cfg.Legacy || !cfg.Valid || res.Blocked() {
			t.Errorf("legacy config = %+v / %+v", cfg, res.Diagnostics)
		}
		if res.Sandbox.Enabled.Value != setupdefaults.TriFalse {
			t.Errorf("an explicit legacy false must stay false, got %+v", res.Sandbox.Enabled)
		}
	})
	t.Run("customized", func(t *testing.T) {
		root := t.TempDir()
		write(t, root, map[string]string{canonicalConfig: customizedBody()})
		cfg, res := loadAndPropose(t, root, testInputs())
		if !cfg.Valid || res.Blocked() || string(cfg.Document["automerge"]) != customizedValues["automerge"] {
			t.Errorf("customized content must be kept: %+v / %+v", cfg, res.Diagnostics)
		}
	})
	t.Run("multi-project", func(t *testing.T) {
		root := t.TempDir()
		projects := `[{"path":"apps/web","buildCommand":"pnpm run build"},{"path":"services/api"}]`
		write(t, root, map[string]string{canonicalConfig: `{"projects":` + projects + `}`})
		cfg, res := loadAndPropose(t, root, testInputs())
		if !cfg.Valid || res.Blocked() || string(cfg.Document["projects"]) != projects {
			t.Errorf("two projects[] entries must be kept byte-exact: %+v / %+v", cfg, res.Diagnostics)
		}
	})
	t.Run("ambiguous", func(t *testing.T) {
		root := t.TempDir()
		write(t, root, map[string]string{canonicalConfig: `{}`, legacyConfig: legacyFile})
		cfg, res := loadAndPropose(t, root, testInputs())
		if cfg.Path != canonicalConfig || !cfg.LegacyIgnored || res.Blocked() {
			t.Errorf("both files: canonical must win and report the ignored legacy file: %+v / %+v", cfg, res.Diagnostics)
		}
	})
	t.Run("unsupported", func(t *testing.T) {
		root := t.TempDir()
		write(t, root, map[string]string{canonicalConfig: `{"configVersion":"99.future","unknownTopLevel":{"x":1}}`})
		cfg, res := loadAndPropose(t, root, testInputs())
		if !cfg.Valid || res.Blocked() || cfg.Version != "99.future" || cfg.VersionState != VersionPresent {
			t.Errorf("an unknown version and key are preserved without a block: %+v / %+v", cfg, res.Diagnostics)
		}
		if string(cfg.Document["unknownTopLevel"]) != `{"x":1}` {
			t.Errorf("unknown key not preserved: %s", cfg.Document["unknownTopLevel"])
		}
	})
	t.Run("malformed", func(t *testing.T) {
		for _, doc := range invalidDocuments {
			root := t.TempDir()
			write(t, root, map[string]string{canonicalConfig: doc.body})
			cfg, res := loadAndPropose(t, root, testInputs())
			if cfg.Valid || !cfg.Blocked() || !res.Blocked() {
				t.Errorf("%s: malformed must block: %+v / %+v", doc.name, cfg, res.Diagnostics)
			}
		}
	})
}
