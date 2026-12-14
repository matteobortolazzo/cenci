package launcher

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pelletier/go-toml/v2"
)

// Host plugin resolution (#1841, 1/3 of #1519). Every test builds a private
// $HOME in t.TempDir() and writes the registry files of the client under test:
// the Claude Code registry (~/.claude/plugins/installed_plugins.json plus
// known_marketplaces.json) or the Codex one (config.toml tables plus
// plugins/cache/<marketplace>/<plugin>/<version>/). No test touches a real
// client directory.

const (
	hpSHA      = "0123456789abcdef0123456789abcdef01234567"
	hpOtherSHA = "fedcba9876543210fedcba9876543210fedcba98"
	// hpSecret is planted in every credential-bearing or path-bearing source; it
	// must never reach an error, a result, the inventory or the payload.
	hpSecret = "secrettoken"
	// hpDecoy is planted in unrelated Codex config tables the reader must not copy.
	hpDecoy = "decoysecret"
)

// hpInstall describes one plugin installed on the fixture host.
type hpInstall struct {
	plugin, market string
	// source is the marketplace source in the client's own registry schema (see
	// repoSource, gitSource, otherSource); nil leaves the marketplace unregistered.
	source map[string]any
	// sha and version are the Claude registry's gitCommitSha and version. Codex
	// records no commit: only version is used, as the cache directory name.
	sha, version string
	scope        string // Claude scope; "" means user
	emptyScope   bool   // Claude: write "scope": "" (scope above cannot say so)
	projectPath  string // Claude path of a project or local scope entry
	disabled     bool   // Codex: enabled = false
	noEnabled    bool   // Codex: the [plugins] table omits enabled
	cacheOnly    bool   // cached without a registry entry (Codex: no [plugins] entry; Claude: no installed_plugins.json entry)
}

type hostPluginFixture struct {
	t            *testing.T
	agent, home  string
	codexHomeDir string
	installs     []hpInstall
}

func newHostPluginFixture(t *testing.T, agent string) *hostPluginFixture {
	t.Helper()
	home := t.TempDir()
	// t.TempDir honours the umask; an ancestor the owner shares with a group would
	// be refused by the very trust walk this resolver must apply.
	if err := os.Chmod(home, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", "")
	return &hostPluginFixture{t: t, agent: agent, home: home}
}

func hostPluginSubtest(t *testing.T, agent, name string, fn func(t *testing.T, f *hostPluginFixture)) {
	t.Helper()
	t.Run(agent+"/"+name, func(t *testing.T) { fn(t, newHostPluginFixture(t, agent)) })
}

func eachHostPluginClient(t *testing.T, fn func(t *testing.T, f *hostPluginFixture)) {
	t.Helper()
	for _, agent := range []string{"claude", "codex"} {
		t.Run(agent, func(t *testing.T) { fn(t, newHostPluginFixture(t, agent)) })
	}
}

func (f *hostPluginFixture) codexHome() string {
	if f.codexHomeDir != "" {
		return f.codexHomeDir
	}
	return filepath.Join(f.home, ".codex")
}

// registryDir is the directory holding the registry files the client keeps.
func (f *hostPluginFixture) registryDir() string {
	if f.agent == "claude" {
		return filepath.Join(f.home, ".claude", "plugins")
	}
	return f.codexHome()
}

func (f *hostPluginFixture) registryFiles() []string {
	if f.agent == "claude" {
		return []string{filepath.Join(f.registryDir(), "installed_plugins.json"), filepath.Join(f.registryDir(), "known_marketplaces.json")}
	}
	return []string{filepath.Join(f.registryDir(), "config.toml")}
}

// repoSource is the GitHub repository repo as the client records it, and canon
// the one string an allowedSources entry needs to equal it.
func (f *hostPluginFixture) repoSource(repo string) map[string]any {
	if f.agent == "claude" {
		return map[string]any{"source": "github", "repo": repo}
	}
	return map[string]any{"source_type": "git", "source": "https://github.com/" + repo + ".git"}
}

func (f *hostPluginFixture) canon(repo string) string {
	if f.agent == "claude" {
		return repo
	}
	return "https://github.com/" + repo + ".git"
}

// gitSource is a git source with url, in the client's schema.
func (f *hostPluginFixture) gitSource(url string) map[string]any {
	if f.agent == "claude" {
		return map[string]any{"source": "git", "url": url}
	}
	return map[string]any{"source_type": "git", "source": url}
}

// otherSource is a source of an arbitrary kind (directory, local, ...).
func (f *hostPluginFixture) otherSource(kind, value string) map[string]any {
	if f.agent == "claude" {
		return map[string]any{"source": kind, "path": value}
	}
	return map[string]any{"source_type": kind, "source": value}
}

func withKeys(src map[string]any, kv ...string) map[string]any {
	out := maps.Clone(src)
	for i := 0; i+1 < len(kv); i += 2 {
		out[kv[i]] = kv[i+1]
	}
	return out
}

// pin is the payload pin the client's registry yields for sha and version.
func (f *hostPluginFixture) pin(sha, version string) hostPluginPin {
	if f.agent == "claude" && sha != "" {
		return hostPluginPin{Revision: sha}
	}
	return hostPluginPin{Version: version}
}

func (f *hostPluginFixture) install(in ...hpInstall) {
	f.t.Helper()
	f.installs = append(f.installs, in...)
	f.write()
}

func (f *hostPluginFixture) installHealthy() {
	f.t.Helper()
	f.install(
		hpInstall{plugin: "a", market: "m", source: f.repoSource("o/r"), sha: hpSHA, version: "1.0.0"},
		hpInstall{plugin: "b", market: "m", source: f.repoSource("o/r"), sha: hpOtherSHA, version: "2.0.0"},
	)
}

func (f *hostPluginFixture) write() {
	f.t.Helper()
	if f.agent == "claude" {
		f.writeClaude()
		return
	}
	f.writeCodex()
}

func writeJSONFile(t *testing.T, path string, v any) {
	t.Helper()
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, string(b)+"\n")
}

func (f *hostPluginFixture) writeClaude() {
	dir := f.registryDir()
	plugins := map[string][]any{}
	markets := map[string]any{}
	for _, in := range f.installs {
		if in.cacheOnly { // cached without a registry entry
			continue
		}
		scope := in.scope
		if scope == "" && !in.emptyScope {
			scope = "user"
		}
		entry := map[string]any{
			"scope":       scope,
			"installPath": filepath.Join(dir, "cache", in.market, in.plugin, "1.0.0"),
			"installedAt": "2026-01-01T00:00:00.000Z",
			"lastUpdated": "2026-01-01T00:00:00.000Z",
			"futureField": true,
		}
		if in.version != "" {
			entry["version"] = in.version
		}
		if in.sha != "" {
			entry["gitCommitSha"] = in.sha
		}
		if in.projectPath != "" {
			entry["projectPath"] = in.projectPath
		}
		id := in.plugin + "@" + in.market
		plugins[id] = append(plugins[id], entry)
		if _, seen := markets[in.market]; !seen && in.source != nil {
			markets[in.market] = map[string]any{
				"source":          in.source,
				"installLocation": filepath.Join(dir, "marketplaces", in.market),
				"lastUpdated":     "2026-01-01T00:00:00.000Z",
			}
		}
	}
	writeJSONFile(f.t, filepath.Join(dir, "installed_plugins.json"), map[string]any{"version": 2, "plugins": plugins})
	writeJSONFile(f.t, filepath.Join(dir, "known_marketplaces.json"), markets)
}

func (f *hostPluginFixture) writeCodex() {
	home := f.codexHome()
	var b strings.Builder
	// Unrelated tables a real config.toml carries; none may be copied or fail the read.
	fmt.Fprintf(&b, "model = \"gpt-test\"\n\n[mcp_servers.decoy]\ncommand = \"decoy\"\nenv = { API_KEY = %q }\n\n", hpDecoy)
	b.WriteString("[projects.\"/work/repo\"]\ntrust_level = \"trusted\"\n\n")
	seenPlugin, seenMarket := map[string]bool{}, map[string]bool{}
	for _, in := range f.installs {
		id := in.plugin + "@" + in.market
		if !in.cacheOnly && !seenPlugin[id] {
			seenPlugin[id] = true
			if in.noEnabled {
				fmt.Fprintf(&b, "[plugins.%s]\n\n", strconv.Quote(id))
			} else {
				fmt.Fprintf(&b, "[plugins.%s]\nenabled = %t\n\n", strconv.Quote(id), !in.disabled)
			}
		}
		if in.source != nil && !seenMarket[in.market] {
			seenMarket[in.market] = true
			fmt.Fprintf(&b, "[marketplaces.%s]\n", strconv.Quote(in.market))
			for _, k := range slices.Sorted(maps.Keys(in.source)) {
				fmt.Fprintf(&b, "%s = %s\n", k, strconv.Quote(in.source[k].(string)))
			}
			b.WriteString("last_updated = \"2026-01-01T00:00:00Z\"\n\n")
		}
		if in.version != "" {
			pluginDir := filepath.Join(home, "plugins", "cache", in.market, in.plugin)
			writeFile(f.t, filepath.Join(pluginDir, in.version, "plugin.json"), "{}")
			writeFile(f.t, filepath.Join(pluginDir, ".cache-meta"), "dotfile")
		}
	}
	writeFile(f.t, filepath.Join(home, "config.toml"), b.String())
}

func (f *hostPluginFixture) resolve(selected, allowed []string) hostPluginResolution {
	f.t.Helper()
	return f.resolveIn(Scope{}, selected, allowed)
}

// resolveIn runs the resolver with a bound: a reader that blocks on a FIFO must
// fail the test, not hang the suite.
func (f *hostPluginFixture) resolveIn(scope Scope, selected, allowed []string) hostPluginResolution {
	f.t.Helper()
	done := make(chan hostPluginResolution, 1)
	go func() {
		done <- resolveHostPlugins(f.agent, hostPluginPolicy{Selected: selected, AllowedSources: allowed}, scope, f.home)
	}()
	select {
	case res := <-done:
		return res
	case <-time.After(10 * time.Second):
		f.t.Fatal("resolveHostPlugins did not return within 10s")
		return hostPluginResolution{}
	}
}

// mustResolveHealthy is the positive control of every refusal test: without it a
// resolver that resolves nothing would pass each "yields no selection" case.
func (f *hostPluginFixture) mustResolveHealthy() {
	f.t.Helper()
	res := f.resolve([]string{"a@m", "b@m"}, []string{f.canon("o/r")})
	if got := payloadIDs(res); !slices.Equal(got, []string{"a@m", "b@m"}) {
		f.t.Fatalf("healthy fixture resolved %v with results %+v, want [a@m b@m]", got, res.Results)
	}
}

func payloadIDs(res hostPluginResolution) []string {
	ids := []string{}
	for _, e := range res.Payload.Plugins {
		ids = append(ids, e.ID)
	}
	return ids
}

func payloadEntry(t *testing.T, res hostPluginResolution, id string) hostPluginEntry {
	t.Helper()
	for _, e := range res.Payload.Plugins {
		if e.ID == id {
			return e
		}
	}
	t.Fatalf("payload has no entry %q: %v", id, payloadIDs(res))
	return hostPluginEntry{}
}

func wantPayloadIDs(t *testing.T, res hostPluginResolution, want ...string) {
	t.Helper()
	if want == nil {
		want = []string{}
	}
	if got := payloadIDs(res); !slices.Equal(got, want) {
		t.Errorf("payload entries = %v, want %v (results %+v)", got, want, res.Results)
	}
}

func wantHPResult(t *testing.T, res hostPluginResolution, id, state, reason string) {
	t.Helper()
	var got []hostPluginResult
	for _, r := range res.Results {
		if r.ID == id {
			got = append(got, r)
		}
	}
	if len(got) != 1 {
		t.Errorf("results for %q = %+v, want exactly one (all results: %+v)", id, got, res.Results)
		return
	}
	if want := (hostPluginResult{ID: id, State: state, Installed: false, Reason: reason}); got[0] != want {
		t.Errorf("result for %q = %+v, want %+v", id, got[0], want)
	}
}

func wantInventory(t *testing.T, res hostPluginResolution, client, state, reason string) {
	t.Helper()
	if want := (hostPluginInventory{Client: client, State: state, Reason: reason}); res.Inventory != want {
		t.Errorf("inventory = %+v, want %+v", res.Inventory, want)
	}
}

// renderedHostPlugins is every byte a resolution can hand a caller.
func renderedHostPlugins(t *testing.T, res hostPluginResolution) string {
	t.Helper()
	b, err := json.Marshal(struct {
		Payload   hostPluginPayload
		Results   []hostPluginResult
		Inventory hostPluginInventory
	}{res.Payload, res.Results, res.Inventory})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func wantNoLeak(t *testing.T, f *hostPluginFixture, out string, extra ...string) {
	t.Helper()
	for _, secret := range append([]string{hpSecret, hpDecoy, f.home, "installPath"}, extra...) {
		if strings.Contains(out, secret) {
			t.Errorf("output leaks %q: %s", secret, out)
		}
	}
}

// -- P2: policy decode -------------------------------------------------------

func TestHostPluginPolicy_DecodeAcceptsTheDocumentedShape(t *testing.T) {
	cases := []struct {
		name, raw         string
		selected, allowed []string
	}{
		{"absent", "", nil, nil},
		{"null", `null`, nil, nil},
		{"empty object", `{}`, nil, nil},
		{"empty arrays", `{"selected":[],"allowedSources":[]}`, nil, nil},
		{"selected only", `{"selected":["a@m","b@n"]}`, []string{"a@m", "b@n"}, nil},
		{"both, order kept", `{"allowedSources":["o/r","https://github.com/o/r.git"],"selected":["b@m","a@m"]}`,
			[]string{"b@m", "a@m"}, []string{"o/r", "https://github.com/o/r.git"}},
		{"identity grammar edges", `{"selected":["a.b_c-d@m.n_o-p","1@2"]}`, []string{"a.b_c-d@m.n_o-p", "1@2"}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var raw json.RawMessage
			if c.raw != "" {
				raw = json.RawMessage(c.raw)
			}
			got, err := decodeHostPluginPolicy(raw)
			if err != nil {
				t.Fatalf("decode %s: %v", c.raw, err)
			}
			if !slices.Equal(got.Selected, c.selected) || !slices.Equal(got.AllowedSources, c.allowed) {
				t.Errorf("decode %s = %+v, want selected %v allowedSources %v", c.raw, got, c.selected, c.allowed)
			}
		})
	}
}

func TestHostPluginPolicy_DecodeErrorsNameTheField(t *testing.T) {
	cases := []struct {
		name, raw string
		want      []string
	}{
		{"array", `[]`, []string{"plugins"}},
		{"string", `"x"`, []string{"plugins"}},
		{"number", `1`, []string{"plugins"}},
		{"bool", `true`, []string{"plugins"}},
		{"unknown key", `{"selected":[],"extra":[]}`, []string{"extra"}},
		{"wrong-case key is unknown, not folded", `{"Selected":["a@m"]}`, []string{"Selected"}},
		{"selected is a string", `{"selected":"a@m"}`, []string{"plugins.selected"}},
		{"selected is an object", `{"selected":{}}`, []string{"plugins.selected"}},
		{"selected is null", `{"selected":null}`, []string{"plugins.selected"}},
		{"allowedSources is a string", `{"allowedSources":"o/r"}`, []string{"plugins.allowedSources"}},
		{"allowedSources is null", `{"allowedSources":null}`, []string{"plugins.allowedSources"}},
		{"non-string identity", `{"selected":["a@m",7]}`, []string{"plugins.selected[1]"}},
		{"non-string source", `{"allowedSources":[{"x":1}]}`, []string{"plugins.allowedSources[0]"}},
		{"duplicate identity", `{"selected":["a@m","b@m","a@m"]}`, []string{"plugins.selected[2]"}},
		{"identity without @", `{"selected":["a@m","nobody"]}`, []string{"plugins.selected[1]"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := decodeHostPluginPolicy(json.RawMessage(c.raw))
			if err == nil {
				t.Fatalf("decode %s accepted", c.raw)
			}
			for _, want := range c.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("decode %s error %q does not name %q", c.raw, err, want)
				}
			}
		})
	}
}

func TestHostPluginPolicy_IdentityGrammar(t *testing.T) {
	bad := []string{
		"a@b@c", "@m", "a@", "", " a@m", "a@m ", "a b@m", "a@m\n", "a@m\x00",
		"../x@m", "p@..", ".@m", "p@.", "-p@m", "p@-m", "p/q@m", "p@m/n", `p\q@m`,
		"p%41@m", "pé@m", "p:q@m", "p@m@", "p@ m",
	}
	for _, id := range bad {
		quoted, err := json.Marshal(id)
		if err != nil {
			t.Fatal(err)
		}
		raw := `{"selected":["ok@m",` + string(quoted) + `]}`
		_, err = decodeHostPluginPolicy(json.RawMessage(raw))
		if err == nil {
			t.Errorf("identity %q accepted", id)
			continue
		}
		if !strings.Contains(err.Error(), "plugins.selected[1]") {
			t.Errorf("identity %q: error %q does not name plugins.selected[1]", id, err)
		}
	}
}

// -- P14: source forms in the policy ----------------------------------------

func TestHostPluginPolicy_SourceFormsAccepted(t *testing.T) {
	for _, src := range []string{
		"o/r", "owner.name/repo_name-1", "https://github.com/o/r", "https://github.com/o/r.git",
		"https://example.com/group/sub/r.git",
	} {
		quoted, _ := json.Marshal(src)
		got, err := decodeHostPluginPolicy(json.RawMessage(`{"allowedSources":[` + string(quoted) + `]}`))
		if err != nil {
			t.Errorf("source %q rejected: %v", src, err)
			continue
		}
		if !slices.Equal(got.AllowedSources, []string{src}) {
			t.Errorf("source %q decoded to %v", src, got.AllowedSources)
		}
	}
}

func TestHostPluginPolicy_SourceFormsRejectedWithoutEchoingTheValue(t *testing.T) {
	bad := []string{
		// credentials
		"https://user:" + hpSecret + "@github.com/o/r.git",
		"https://" + hpSecret + "@github.com/o/r.git",
		// ssh, scp-style, git protocol, plain http
		"git@github.com:" + hpSecret + "/r.git",
		"ssh://git@github.com/" + hpSecret + "/r.git",
		"git://github.com/" + hpSecret + "/r.git",
		"http://github.com/" + hpSecret + "/r.git",
		// file URL and local paths
		"file:///tmp/" + hpSecret + "/r",
		"/tmp/" + hpSecret + "/r",
		"./" + hpSecret + "/r",
		"../" + hpSecret + "/r",
		"~/" + hpSecret + "/r",
		// query, forced query, fragment
		"https://github.com/" + hpSecret + "/r.git?token=x",
		"https://github.com/" + hpSecret + "/r.git?",
		"https://github.com/" + hpSecret + "/r.git#frag",
		// non-canonical URLs: port, trailing slash, percent escape, dot and empty segments
		"https://github.com:443/" + hpSecret + "/r.git",
		"https://github.com/" + hpSecret + "/r.git/",
		"https://github.com/" + hpSecret + "/%72.git",
		"https://github.com/" + hpSecret + "/../r.git",
		"https://github.com/./" + hpSecret + "/r.git",
		"https://github.com/" + hpSecret + "//r.git",
		"https:///" + hpSecret + "/r.git",
		// whitespace, control characters, a leading dash
		"https://github.com/" + hpSecret + "/r.git\n",
		"https://github.com/" + hpSecret + " /r.git",
		"https://github.com/" + hpSecret + "/r.git\t",
		"https://-" + hpSecret + ".example.com/o/r.git",
		"-" + hpSecret + "/r",
		hpSecret + "/-r",
		// malformed shorthand
		hpSecret, hpSecret + "/r/x", hpSecret + "/", "/" + hpSecret, hpSecret + "/..", "..", ".", "",
		hpSecret + "/ r", hpSecret + "/r\n",
	}
	for _, src := range bad {
		quoted, _ := json.Marshal(src)
		_, err := decodeHostPluginPolicy(json.RawMessage(`{"allowedSources":["o/r",` + string(quoted) + `]}`))
		if err == nil {
			t.Errorf("source %q accepted", src)
			continue
		}
		msg := err.Error()
		if !strings.Contains(msg, "plugins.allowedSources[1]") {
			t.Errorf("source %q: error %q does not name plugins.allowedSources[1]", src, msg)
		}
		// The field path is not an echo: a value such as "." is a substring of it.
		rest := strings.ReplaceAll(msg, "plugins.allowedSources[1]", "")
		if strings.Contains(msg, hpSecret) || (src != "" && strings.Contains(rest, src)) {
			t.Errorf("source %q: error echoes the value: %q", src, msg)
		}
	}
}

// -- P4: pin resolution ------------------------------------------------------

func TestHostPluginPin_PrefersTheCommitAndFallsBackToAnExactVersion(t *testing.T) {
	cases := []struct {
		name, revision, version string
		want                    hostPluginPin
		ok                      bool
	}{
		{"sha and version: sha wins, version cleared", hpSHA, "1.2.3", hostPluginPin{Revision: hpSHA}, true},
		{"sha only", hpSHA, "", hostPluginPin{Revision: hpSHA}, true},
		{"version only", "", "1.2.3", hostPluginPin{Version: "1.2.3"}, true},
		{"two components", "", "1.2", hostPluginPin{Version: "1.2"}, true},
		{"four components", "", "1.2.3.4", hostPluginPin{Version: "1.2.3.4"}, true},
		{"pre-release suffix", "", "1.2.3-beta.1", hostPluginPin{Version: "1.2.3-beta.1"}, true},
		{"build suffix", "", "1.2.3+build.5", hostPluginPin{Version: "1.2.3+build.5"}, true},
		{"neither", "", "", hostPluginPin{}, false},
		{"unknown", "", "unknown", hostPluginPin{}, false},
		{"latest", "", "latest", hostPluginPin{}, false},
		{"one component", "", "1", hostPluginPin{}, false},
		{"five components", "", "1.2.3.4.5", hostPluginPin{}, false},
		{"caret range", "", "^1.2.3", hostPluginPin{}, false},
		{"tilde range", "", "~1.2", hostPluginPin{}, false},
		{"comparison range", "", ">=1.0.0", hostPluginPin{}, false},
		{"wildcard", "", "1.x", hostPluginPin{}, false},
		{"v prefix", "", "v1.2.3", hostPluginPin{}, false},
		{"trailing space", "", "1.2.3 ", hostPluginPin{}, false},
		{"flag-shaped", "", "--version", hostPluginPin{}, false},
		{"shell metacharacter suffix", "", "1.2.3-$(x)", hostPluginPin{}, false},
		{"uppercase sha", strings.ToUpper(hpSHA), "", hostPluginPin{}, false},
		{"39-char sha", hpSHA[:39], "", hostPluginPin{}, false},
		{"41-char sha", hpSHA + "a", "", hostPluginPin{}, false},
		{"non-hex sha", strings.Repeat("g", 40), "", hostPluginPin{}, false},
		{"flag-shaped sha", "--upload-pack=x", "", hostPluginPin{}, false},
		// A commit that is present but malformed never falls back to a valid exact version.
		{"uppercase sha with an exact version", strings.ToUpper(hpSHA), "1.2.3", hostPluginPin{}, false},
		{"39-char sha with an exact version", hpSHA[:39], "1.2.3", hostPluginPin{}, false},
		{"non-hex sha with an exact version", strings.Repeat("g", 40), "1.2.3", hostPluginPin{}, false},
		{"flag-shaped sha with an exact version", "--upload-pack=x", "1.2.3", hostPluginPin{}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := resolveHostPluginPin(c.revision, c.version)
			if ok != c.ok || got != c.want {
				t.Errorf("resolveHostPluginPin(%q, %q) = %+v, %v; want %+v, %v", c.revision, c.version, got, ok, c.want, c.ok)
			}
		})
	}
}

func TestHostPlugin_ClaudeRegistryPinsReachThePayload(t *testing.T) {
	cases := []struct {
		name, sha, version string
		want               hostPluginPin
		ok                 bool
	}{
		{"sha preferred over version", hpSHA, "1.0.0", hostPluginPin{Revision: hpSHA}, true},
		{"sha only", hpSHA, "", hostPluginPin{Revision: hpSHA}, true},
		{"version fallback", "", "1.0.0", hostPluginPin{Version: "1.0.0"}, true},
		{"neither", "", "", hostPluginPin{}, false},
		{"unknown version", "", "unknown", hostPluginPin{}, false},
		{"malformed sha without version", strings.ToUpper(hpSHA), "", hostPluginPin{}, false},
		{"short sha without version", hpSHA[:39], "", hostPluginPin{}, false},
		// The registry named a commit the sandbox could not reproduce: no fallback to the version.
		{"malformed sha with an exact version", strings.ToUpper(hpSHA), "1.0.0", hostPluginPin{}, false},
		{"short sha with an exact version", hpSHA[:39], "1.0.0", hostPluginPin{}, false},
	}
	for _, c := range cases {
		hostPluginSubtest(t, "claude", c.name, func(t *testing.T, f *hostPluginFixture) {
			f.install(hpInstall{plugin: "p", market: "mk", source: f.repoSource("o/r"), sha: c.sha, version: c.version})
			res := f.resolve([]string{"p@mk"}, []string{"o/r"})
			if !c.ok {
				wantPayloadIDs(t, res)
				wantHPResult(t, res, "p@mk", "unsupported", "no-pin")
				return
			}
			wantPayloadIDs(t, res, "p@mk")
			if got := payloadEntry(t, res, "p@mk").hostPluginPin; got != c.want {
				t.Errorf("pin = %+v, want %+v", got, c.want)
			}
			if len(res.Results) != 0 {
				t.Errorf("results = %+v, want none for a resolved identity", res.Results)
			}
		})
	}
}

// -- P3, P18: the effective selection ---------------------------------------

func TestHostPlugin_EffectiveSelectionIsSelectedInstalledAndAllowed(t *testing.T) {
	eachHostPluginClient(t, func(t *testing.T, f *hostPluginFixture) {
		f.install(
			hpInstall{plugin: "alpha", market: "mk", source: f.repoSource("o/r"), sha: hpSHA, version: "1.0.0"},
			hpInstall{plugin: "zeta", market: "mk", source: f.repoSource("o/r"), sha: hpOtherSHA, version: "2.0.0"},
			// installed but never selected: excluded
			hpInstall{plugin: "beta", market: "mk", source: f.repoSource("o/r"), sha: hpSHA, version: "3.0.0"},
			// selected and installed, but its marketplace source is not allowed; no pin
			hpInstall{plugin: "gamma", market: "other", source: f.repoSource("p/q")},
		)
		res := f.resolve([]string{"zeta@mk", "alpha@mk", "gamma@other", "delta@mk"}, []string{f.canon("o/r")})

		wantPayloadIDs(t, res, "zeta@mk", "alpha@mk")
		alpha := payloadEntry(t, res, "alpha@mk")
		if alpha.Marketplace != "mk" || alpha.Source != f.canon("o/r") || alpha.hostPluginPin != f.pin(hpSHA, "1.0.0") {
			t.Errorf("alpha@mk = %+v", alpha)
		}
		if zeta := payloadEntry(t, res, "zeta@mk"); zeta.hostPluginPin != f.pin(hpOtherSHA, "2.0.0") {
			t.Errorf("zeta@mk pin = %+v", zeta.hostPluginPin)
		}
		// The source gate runs before the pin gate: gamma has no pin but is refused for its source.
		wantHPResult(t, res, "gamma@other", "rejected", "source-not-allowed")
		// P18: an identity that is not installed is a missing result naming it.
		wantHPResult(t, res, "delta@mk", "missing", "not-installed")
		if len(res.Results) != 2 {
			t.Errorf("results = %+v, want one per identity that did not enter the payload", res.Results)
		}
		for _, r := range res.Results {
			if r.ID == "beta@mk" {
				t.Errorf("unselected host plugin has a result: %+v", r)
			}
		}
		wantInventory(t, res, f.agent, "ok", "")
		if res.Payload.Schema != 1 || res.Payload.Client != f.agent {
			t.Errorf("payload header = schema %d client %q", res.Payload.Schema, res.Payload.Client)
		}
	})
}

func TestHostPlugin_NoAllowedSourcesRejectsEveryIdentity(t *testing.T) {
	eachHostPluginClient(t, func(t *testing.T, f *hostPluginFixture) {
		f.installHealthy()
		res := f.resolve([]string{"a@m", "b@m"}, nil)
		wantPayloadIDs(t, res)
		wantHPResult(t, res, "a@m", "rejected", "source-not-allowed")
		wantHPResult(t, res, "b@m", "rejected", "source-not-allowed")
	})
}

func TestHostPlugin_NotInstalledIsMissingNotRejected(t *testing.T) {
	eachHostPluginClient(t, func(t *testing.T, f *hostPluginFixture) {
		f.installHealthy()
		// ghost@nomarket has neither an install nor a registered marketplace: not-installed wins.
		res := f.resolve([]string{"ghost@m", "ghost@nomarket", "a@m"}, []string{f.canon("o/r")})
		wantPayloadIDs(t, res, "a@m")
		wantHPResult(t, res, "ghost@m", "missing", "not-installed")
		wantHPResult(t, res, "ghost@nomarket", "missing", "not-installed")
	})
}

func TestHostPlugin_InstalledPluginWithUnregisteredMarketplace(t *testing.T) {
	eachHostPluginClient(t, func(t *testing.T, f *hostPluginFixture) {
		f.install(
			hpInstall{plugin: "orphan", market: "gone", sha: hpSHA, version: "1.0.0"}, // no source: marketplace not registered
			hpInstall{plugin: "a", market: "m", source: f.repoSource("o/r"), sha: hpSHA, version: "1.0.0"},
		)
		res := f.resolve([]string{"orphan@gone", "a@m"}, []string{f.canon("o/r")})
		wantPayloadIDs(t, res, "a@m")
		wantHPResult(t, res, "orphan@gone", "unsupported", "marketplace-not-registered")
		wantInventory(t, res, f.agent, "ok", "")
	})
}

// -- Claude Code registry scopes (Q2) ---------------------------------------

func TestHostPlugin_ClaudeOnlyAUserEntryCountsAsInstalled(t *testing.T) {
	proj := func(sha string) hpInstall {
		return hpInstall{plugin: "a", market: "m", source: map[string]any{"source": "github", "repo": "o/r"}, scope: "project", projectPath: "/work/" + hpSecret, sha: sha, version: "9.9.9"}
	}
	user := hpInstall{plugin: "a", market: "m", source: map[string]any{"source": "github", "repo": "o/r"}, sha: hpSHA, version: "1.0.0"}
	local := proj(hpOtherSHA)
	local.scope = "local"
	cases := []struct {
		name     string
		installs []hpInstall
		state    string // "" means resolved into the payload
		reason   string
	}{
		{"project scope only", []hpInstall{proj(hpOtherSHA)}, "missing", "not-installed"},
		{"local scope only", []hpInstall{local}, "missing", "not-installed"},
		{"user and project: the user entry counts", []hpInstall{proj(hpOtherSHA), user}, "", ""},
		{"user, project and local: the user entry counts", []hpInstall{proj(hpOtherSHA), local, user}, "", ""},
		{"two user entries are ambiguous", []hpInstall{user, user}, "unsupported", "ambiguous-install"},
	}
	for _, c := range cases {
		hostPluginSubtest(t, "claude", c.name, func(t *testing.T, f *hostPluginFixture) {
			f.install(c.installs...)
			res := f.resolve([]string{"a@m"}, []string{"o/r"})
			if c.state == "" {
				wantPayloadIDs(t, res, "a@m")
				if got := payloadEntry(t, res, "a@m").hostPluginPin; got != (hostPluginPin{Revision: hpSHA}) {
					t.Errorf("pin = %+v, want the user entry's commit", got)
				}
				wantNoLeak(t, f, renderedHostPlugins(t, res), "/work/")
				return
			}
			wantPayloadIDs(t, res)
			wantHPResult(t, res, "a@m", c.state, c.reason)
		})
	}
}

// TestHostPlugin_ClaudeAnEmptyOrUnknownScopeIsNotInstalled pins the default-deny
// reading of the registry: only the exact scope "user" counts, so an entry whose
// scope is empty, absent in effect, or one this reader has never heard of (a
// future or managed scope) is not an install, whatever commit it carries.
func TestHostPlugin_ClaudeAnEmptyOrUnknownScopeIsNotInstalled(t *testing.T) {
	cases := []struct {
		name  string
		entry hpInstall
	}{
		{"empty scope", hpInstall{emptyScope: true}},
		{"unknown scope managed", hpInstall{scope: "managed"}},
		{"differently cased user scope", hpInstall{scope: "User"}},
	}
	for _, c := range cases {
		hostPluginSubtest(t, "claude", c.name, func(t *testing.T, f *hostPluginFixture) {
			c.entry.plugin, c.entry.market, c.entry.source = "a", "m", f.repoSource("o/r")
			c.entry.sha, c.entry.version = hpSHA, "1.0.0"
			f.install(c.entry)
			res := f.resolve([]string{"a@m"}, []string{"o/r"})
			wantPayloadIDs(t, res)
			wantHPResult(t, res, "a@m", "missing", "not-installed")
		})
	}
}

// -- Codex registry layout (verified against codex-cli 0.177.3) --------------

// TestHostPlugin_CodexPluginTableWithoutEnabledIsNotInstalled pins the default-deny
// reading of config.toml: a [plugins."id"] table that omits enabled is not an
// enabled plugin, so it is missing, not resolved from its cache.
func TestHostPlugin_CodexPluginTableWithoutEnabledIsNotInstalled(t *testing.T) {
	hostPluginSubtest(t, "codex", "enabled omitted", func(t *testing.T, f *hostPluginFixture) {
		f.install(hpInstall{plugin: "a", market: "m", source: f.repoSource("o/r"), version: "1.0.0", noEnabled: true})
		res := f.resolve([]string{"a@m"}, []string{f.canon("o/r")})
		wantPayloadIDs(t, res)
		wantHPResult(t, res, "a@m", "missing", "not-installed")
		wantInventory(t, res, "codex", "ok", "")
	})
}

func TestHostPlugin_CodexMembershipComesFromThePluginsTable(t *testing.T) {
	hostPluginSubtest(t, "codex", "membership", func(t *testing.T, f *hostPluginFixture) {
		f.install(
			hpInstall{plugin: "a", market: "m", source: f.repoSource("o/r"), version: "1.0.0"},
			// cached with no [plugins] entry, as a real cache sometimes is
			hpInstall{plugin: "cached", market: "m", source: f.repoSource("o/r"), version: "1.0.0", cacheOnly: true},
			hpInstall{plugin: "off", market: "m", source: f.repoSource("o/r"), version: "1.0.0", disabled: true},
		)
		res := f.resolve([]string{"a@m", "cached@m", "off@m"}, []string{f.canon("o/r")})
		wantPayloadIDs(t, res, "a@m")
		if e := payloadEntry(t, res, "a@m"); e.hostPluginPin != (hostPluginPin{Version: "1.0.0"}) || e.Source != "https://github.com/o/r.git" {
			t.Errorf("a@m = %+v", e)
		}
		wantHPResult(t, res, "cached@m", "missing", "not-installed")
		wantHPResult(t, res, "off@m", "missing", "not-installed")
		wantInventory(t, res, "codex", "ok", "")
	})
}

func TestHostPlugin_CodexCacheDirectoryDecidesTheVersion(t *testing.T) {
	mk := func(t *testing.T, dir string, names ...string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, n := range names {
			if err := os.MkdirAll(filepath.Join(dir, n), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	cases := []struct {
		name   string
		setup  func(t *testing.T, f *hostPluginFixture, dir string)
		want   string // resolved version; empty when state is set
		state  string
		reason string
	}{
		{"one exact version", func(t *testing.T, _ *hostPluginFixture, dir string) { mk(t, dir, "1.2.3") }, "1.2.3", "", ""},
		{"pre-release version", func(t *testing.T, _ *hostPluginFixture, dir string) { mk(t, dir, "1.2.3-beta.1") }, "1.2.3-beta.1", "", ""},
		{"two components", func(t *testing.T, _ *hostPluginFixture, dir string) { mk(t, dir, "0.4") }, "0.4", "", ""},
		{"a dotfile and a plain file beside it are ignored", func(t *testing.T, _ *hostPluginFixture, dir string) {
			mk(t, dir, "1.2.3")
			writeFile(t, filepath.Join(dir, ".DS_Store"), "x")
			writeFile(t, filepath.Join(dir, "README"), "x")
			mk(t, dir, ".hidden")
		}, "1.2.3", "", ""},
		{"a symlinked version directory is ignored", func(t *testing.T, f *hostPluginFixture, dir string) {
			mk(t, dir, "1.2.3")
			target := filepath.Join(f.home, "elsewhere", "real")
			mk(t, target)
			if err := os.Symlink(target, filepath.Join(dir, "9.9.9")); err != nil {
				t.Fatal(err)
			}
		}, "1.2.3", "", ""},
		{"only a symlinked version directory", func(t *testing.T, f *hostPluginFixture, dir string) {
			target := filepath.Join(f.home, "elsewhere", "real")
			mk(t, target)
			mk(t, dir)
			if err := os.Symlink(target, filepath.Join(dir, "1.2.3")); err != nil {
				t.Fatal(err)
			}
		}, "", "unsupported", "no-pin"},
		{"only a plain file named like a version", func(t *testing.T, _ *hostPluginFixture, dir string) {
			writeFile(t, filepath.Join(dir, "1.2.3"), "x")
		}, "", "unsupported", "no-pin"},
		{"no cache directory", func(*testing.T, *hostPluginFixture, string) {}, "", "unsupported", "no-pin"},
		{"empty cache directory", func(t *testing.T, _ *hostPluginFixture, dir string) { mk(t, dir) }, "", "unsupported", "no-pin"},
		{"directory name is not an exact version: local", func(t *testing.T, _ *hostPluginFixture, dir string) { mk(t, dir, "local") }, "", "unsupported", "no-pin"},
		{"directory name is not an exact version: latest", func(t *testing.T, _ *hostPluginFixture, dir string) { mk(t, dir, "latest") }, "", "unsupported", "no-pin"},
		{"directory name is a single component", func(t *testing.T, _ *hostPluginFixture, dir string) { mk(t, dir, "1") }, "", "unsupported", "no-pin"},
		{"two version directories are ambiguous", func(t *testing.T, _ *hostPluginFixture, dir string) { mk(t, dir, "1.0.0", "2.0.0") }, "", "unsupported", "ambiguous-install"},
		{"a listing over the bound is refused", func(t *testing.T, _ *hostPluginFixture, dir string) {
			mk(t, dir, "1.2.3")
			for i := 0; i <= hostPluginCacheListLimit; i++ {
				writeFile(t, filepath.Join(dir, fmt.Sprintf("file-%d", i)), "x")
			}
		}, "", "unsupported", "registry-unavailable"},
	}
	for _, c := range cases {
		hostPluginSubtest(t, "codex", c.name, func(t *testing.T, f *hostPluginFixture) {
			// version "" writes the registry entry but no cache directory.
			f.install(hpInstall{plugin: "p", market: "mk", source: f.repoSource("o/r")})
			c.setup(t, f, filepath.Join(f.codexHome(), "plugins", "cache", "mk", "p"))
			res := f.resolve([]string{"p@mk"}, []string{f.canon("o/r")})
			if c.state == "" {
				wantPayloadIDs(t, res, "p@mk")
				if got := payloadEntry(t, res, "p@mk").hostPluginPin; got != (hostPluginPin{Version: c.want}) {
					t.Errorf("pin = %+v, want version %q and no revision", got, c.want)
				}
				return
			}
			wantPayloadIDs(t, res)
			wantHPResult(t, res, "p@mk", c.state, c.reason)
		})
	}
}

// -- Source allowlist: exact string equality (Q4, near misses) ---------------

func TestHostPlugin_AllowedSourceMustEqualTheRegistrySourceExactly(t *testing.T) {
	near := map[string][]string{
		"claude": {"O/R", "o/R", "o/r.git", "https://github.com/o/r", "https://github.com/o/r.git", "o/r2", "o"},
		"codex": {
			"https://github.com/o/r", "https://github.com/O/R.git", "https://GitHub.com/o/r.git",
			"https://www.github.com/o/r.git", "https://github.com/o/r2.git", "o/r", "o/r.git",
		},
	}
	for agent, misses := range near {
		hostPluginSubtest(t, agent, "near misses are not allowed", func(t *testing.T, f *hostPluginFixture) {
			f.install(hpInstall{plugin: "p", market: "mk", source: f.repoSource("o/r"), sha: hpSHA, version: "1.0.0"})
			for _, miss := range misses {
				res := f.resolve([]string{"p@mk"}, []string{miss})
				wantPayloadIDs(t, res)
				wantHPResult(t, res, "p@mk", "rejected", "source-not-allowed")
			}
			// The exact string passes, even among near misses, and is what the payload carries.
			res := f.resolve([]string{"p@mk"}, append(slices.Clone(misses), f.canon("o/r")))
			wantPayloadIDs(t, res, "p@mk")
			if got := payloadEntry(t, res, "p@mk").Source; got != f.canon("o/r") {
				t.Errorf("payload source = %q, want %q", got, f.canon("o/r"))
			}
		})
	}
}

func TestHostPlugin_GitSourcesAreMatchedAsURLsNeverAsShorthand(t *testing.T) {
	eachHostPluginClient(t, func(t *testing.T, f *hostPluginFixture) {
		const url = "https://example.com/group/r.git"
		f.install(hpInstall{plugin: "p", market: "mk", source: f.gitSource(url), sha: hpSHA, version: "1.0.0"})
		res := f.resolve([]string{"p@mk"}, []string{url})
		wantPayloadIDs(t, res, "p@mk")
		if got := payloadEntry(t, res, "p@mk").Source; got != url {
			t.Errorf("payload source = %q, want %q", got, url)
		}
		for _, miss := range []string{"https://example.com/group/r", "group/r", "https://example.com/group/R.git"} {
			res := f.resolve([]string{"p@mk"}, []string{miss})
			wantPayloadIDs(t, res)
			wantHPResult(t, res, "p@mk", "rejected", "source-not-allowed")
		}
	})
}

// -- P14: sources and credentials in the host registry -----------------------

func TestHostPlugin_RegistrySourceFormsAreRejectedWithoutLeaking(t *testing.T) {
	bad := []string{
		"https://user:" + hpSecret + "@github.com/o/r.git",
		"https://" + hpSecret + "@github.com/o/r.git",
		"git@github.com:" + hpSecret + "/r.git",
		"ssh://git@github.com/" + hpSecret + "/r.git",
		"git://github.com/" + hpSecret + "/r.git",
		"http://github.com/" + hpSecret + "/r.git",
		"file:///tmp/" + hpSecret + "/r",
		"/tmp/" + hpSecret + "/r",
		"./" + hpSecret + "/r",
		"../" + hpSecret + "/r",
		"https://github.com/" + hpSecret + "/r.git?token=x",
		"https://github.com/" + hpSecret + "/r.git?",
		"https://github.com/" + hpSecret + "/r.git#frag",
		"https://github.com:443/" + hpSecret + "/r.git",
		"https://github.com/" + hpSecret + "/r.git/",
		"https://github.com/" + hpSecret + "/%72.git",
		"https://github.com/" + hpSecret + "/../r.git",
		"https://github.com/./" + hpSecret + "/r.git",
		"https://github.com/" + hpSecret + "//r.git",
		"https:///" + hpSecret + "/r.git",
		"https://github.com/" + hpSecret + "/r.git\n",
		"https://github.com/" + hpSecret + " /r.git",
		"https://-" + hpSecret + ".example.com/o/r.git",
		"-" + hpSecret + "/r",
		hpSecret + "/-r",
	}
	for _, src := range bad {
		hostPluginSubtest(t, "claude", fmt.Sprintf("git %q", src), func(t *testing.T, f *hostPluginFixture) {
			wantDisallowedSource(t, f, f.gitSource(src))
		})
		hostPluginSubtest(t, "codex", fmt.Sprintf("git %q", src), func(t *testing.T, f *hostPluginFixture) {
			wantDisallowedSource(t, f, f.gitSource(src))
		})
	}
	// Claude's github type carries a repo, held to the shorthand grammar.
	for _, repo := range []string{"/tmp/" + hpSecret + "/r", "o/" + hpSecret + "/r", "-" + hpSecret + "/r", hpSecret, "https://github.com/" + hpSecret + "/r", hpSecret + "/.."} {
		hostPluginSubtest(t, "claude", fmt.Sprintf("github repo %q", repo), func(t *testing.T, f *hostPluginFixture) {
			wantDisallowedSource(t, f, map[string]any{"source": "github", "repo": repo})
		})
	}
}

func wantDisallowedSource(t *testing.T, f *hostPluginFixture, source map[string]any) {
	t.Helper()
	f.install(hpInstall{plugin: "p", market: "mk", source: source, sha: hpSHA, version: "1.0.0"})
	res := f.resolve([]string{"p@mk"}, []string{f.canon("o/r")})
	wantPayloadIDs(t, res)
	wantHPResult(t, res, "p@mk", "rejected", "disallowed-source")
	wantNoLeak(t, f, renderedHostPlugins(t, res))
}

func TestHostPlugin_UnsupportedRegistrySources(t *testing.T) {
	type shape struct {
		name  string
		build func(f *hostPluginFixture) map[string]any
	}
	shapes := map[string][]shape{
		"claude": {
			{"directory", func(f *hostPluginFixture) map[string]any { return f.otherSource("directory", "/tmp/"+hpSecret+"/r") }},
			{"file", func(f *hostPluginFixture) map[string]any { return f.otherSource("file", "/tmp/"+hpSecret+"/r.json") }},
			{"url type", func(*hostPluginFixture) map[string]any {
				return map[string]any{"source": "url", "url": "https://github.com/o/" + hpSecret + ".git"}
			}},
			{"npm type", func(*hostPluginFixture) map[string]any { return map[string]any{"source": "npm", "package": hpSecret} }},
			{"github without repo", func(*hostPluginFixture) map[string]any { return map[string]any{"source": "github"} }},
			{"git without url", func(*hostPluginFixture) map[string]any { return map[string]any{"source": "git"} }},
			{"no source type", func(*hostPluginFixture) map[string]any { return map[string]any{"repo": "o/r"} }},
			{"github with a ref", func(f *hostPluginFixture) map[string]any { return withKeys(f.repoSource("o/r"), "ref", "main") }},
			{"git with a ref", func(f *hostPluginFixture) map[string]any {
				return withKeys(f.gitSource("https://example.com/o/r.git"), "ref", "v1")
			}},
			{"github with a path", func(f *hostPluginFixture) map[string]any { return withKeys(f.repoSource("o/r"), "path", "sub") }},
		},
		"codex": {
			{"local", func(f *hostPluginFixture) map[string]any { return f.otherSource("local", "/tmp/"+hpSecret+"/r") }},
			{"directory", func(f *hostPluginFixture) map[string]any { return f.otherSource("directory", "/tmp/"+hpSecret+"/r") }},
			{"github shorthand type", func(*hostPluginFixture) map[string]any {
				return map[string]any{"source_type": "github", "source": "o/" + hpSecret}
			}},
			{"no source type", func(*hostPluginFixture) map[string]any {
				return map[string]any{"source": "https://github.com/o/" + hpSecret + ".git"}
			}},
			{"git without source", func(*hostPluginFixture) map[string]any { return map[string]any{"source_type": "git"} }},
			{"a ref", func(f *hostPluginFixture) map[string]any { return withKeys(f.repoSource("o/r"), "ref", "main") }},
		},
	}
	for agent, list := range shapes {
		for _, s := range list {
			hostPluginSubtest(t, agent, s.name, func(t *testing.T, f *hostPluginFixture) {
				f.install(hpInstall{plugin: "p", market: "mk", source: s.build(f), sha: hpSHA, version: "1.0.0"})
				res := f.resolve([]string{"p@mk"}, []string{f.canon("o/r")})
				wantPayloadIDs(t, res)
				wantHPResult(t, res, "p@mk", "unsupported", "unsupported-source")
				wantNoLeak(t, f, renderedHostPlugins(t, res))
			})
		}
	}
	// An absent or empty ref is no ref.
	hostPluginSubtest(t, "codex", "an empty ref is accepted", func(t *testing.T, f *hostPluginFixture) {
		f.install(hpInstall{plugin: "p", market: "mk", source: withKeys(f.repoSource("o/r"), "ref", ""), version: "1.0.0"})
		wantPayloadIDs(t, f.resolve([]string{"p@mk"}, []string{f.canon("o/r")}), "p@mk")
	})
}

// -- P15: the payload schema --------------------------------------------------

func sortedKeys(m map[string]any) []string { return slices.Sorted(maps.Keys(m)) }

func TestHostPlugin_PayloadAndResultsCarryOnlyTheFixedFields(t *testing.T) {
	eachHostPluginClient(t, func(t *testing.T, f *hostPluginFixture) {
		f.install(
			hpInstall{plugin: "a", market: "mk", source: f.repoSource("o/r"), sha: hpSHA, version: "1.0.0"},
			hpInstall{plugin: "bad", market: "evil", source: f.gitSource("https://user:" + hpSecret + "@github.com/o/r.git"), sha: hpSHA, version: "1.0.0"},
		)
		if f.agent == "claude" {
			// A project entry carries a host project path that must not travel.
			f.install(hpInstall{plugin: "a", market: "mk", scope: "project", projectPath: "/work/" + hpSecret, sha: hpOtherSHA})
		}
		res := f.resolve([]string{"a@mk", "bad@evil", "missing@mk"}, []string{f.canon("o/r")})
		wantPayloadIDs(t, res, "a@mk")

		var payload map[string]any
		raw, err := json.Marshal(res.Payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatal(err)
		}
		if got, want := sortedKeys(payload), []string{"client", "plugins", "schema"}; !slices.Equal(got, want) {
			t.Errorf("payload keys = %v, want %v", got, want)
		}
		if payload["schema"] != float64(1) || payload["client"] != f.agent {
			t.Errorf("payload header = %v / %v", payload["schema"], payload["client"])
		}
		entries, _ := payload["plugins"].([]any)
		if len(entries) != 1 {
			t.Fatalf("payload plugins = %v, want exactly a@mk", payload["plugins"])
		}
		entry := entries[0].(map[string]any)
		if got, want := sortedKeys(entry), []string{"id", "marketplace", "revision", "source", "version"}; !slices.Equal(got, want) {
			t.Errorf("entry keys = %v, want %v (an unused pin is an empty string, not omitted)", got, want)
		}
		for k, v := range entry {
			if _, ok := v.(string); !ok {
				t.Errorf("entry field %s = %#v, want a string", k, v)
			}
		}
		want := f.pin(hpSHA, "1.0.0")
		if entry["revision"] != want.Revision || entry["version"] != want.Version {
			t.Errorf("entry pin = revision %q version %q, want %+v", entry["revision"], entry["version"], want)
		}

		for _, r := range res.Results {
			rawResult, _ := json.Marshal(r)
			var m map[string]any
			_ = json.Unmarshal(rawResult, &m)
			if got, want := sortedKeys(m), []string{"id", "installed", "reason", "state"}; !slices.Equal(got, want) {
				t.Errorf("result keys = %v, want %v", got, want)
			}
		}
		rawInv, _ := json.Marshal(res.Inventory)
		var inv map[string]any
		_ = json.Unmarshal(rawInv, &inv)
		if got, want := sortedKeys(inv), []string{"client", "reason", "state"}; !slices.Equal(got, want) {
			t.Errorf("inventory keys = %v, want %v", got, want)
		}
		// No install path, project path, home prefix, credential or unrelated config value.
		wantNoLeak(t, f, renderedHostPlugins(t, res), "/work/")
	})
}

func TestHostPlugin_EmptyPayloadMarshalsAnEmptyArray(t *testing.T) {
	eachHostPluginClient(t, func(t *testing.T, f *hostPluginFixture) {
		f.installHealthy()
		res := f.resolve([]string{"ghost@m"}, []string{f.canon("o/r")})
		raw, err := json.Marshal(res.Payload)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), `"plugins":[]`) || strings.Contains(string(raw), "null") {
			t.Errorf("empty payload = %s, want a plugins array and no null", raw)
		}
	})
}

func TestHostPlugin_ResultsMarshalAnEmptyArrayNeverNull(t *testing.T) {
	eachHostPluginClient(t, func(t *testing.T, f *hostPluginFixture) {
		f.installHealthy()
		// Everything resolves, so no identity has a result: the empty list still marshals as [].
		wantEmptyResults(t, f.resolve([]string{"a@m", "b@m"}, []string{f.canon("o/r")}))
		// Nothing selected: nothing is read and nothing is reported.
		wantEmptyResults(t, f.resolve(nil, []string{f.canon("o/r")}))
	})
}

func wantEmptyResults(t *testing.T, res hostPluginResolution) {
	t.Helper()
	if res.Results == nil || len(res.Results) != 0 {
		t.Errorf("results = %#v, want an empty non-nil list", res.Results)
	}
	raw, err := json.Marshal(res.Results)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "[]" {
		t.Errorf("results marshal as %s, want []", raw)
	}
}

// -- P16: read-only -----------------------------------------------------------

func ageHostTree(t *testing.T, root string) {
	t.Helper()
	old := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink != 0 {
			return err
		}
		return os.Chtimes(p, old, old)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// hostTreeState records type, mode, mtime and SHA-256 of every entry under root.
func hostTreeState(t *testing.T, root string) map[string]string {
	t.Helper()
	state := map[string]string{}
	err := filepath.WalkDir(root, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		desc := fmt.Sprintf("%s %o %d", info.Mode().Type(), info.Mode().Perm(), info.ModTime().UnixNano())
		if info.Mode().IsRegular() {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			desc += fmt.Sprintf(" %x", sha256.Sum256(b))
		}
		state[p] = desc
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func TestHostPlugin_ResolutionLeavesRegistryAndCacheFilesUntouched(t *testing.T) {
	eachHostPluginClient(t, func(t *testing.T, f *hostPluginFixture) {
		f.installHealthy()
		f.install(hpInstall{plugin: "cached", market: "m", source: f.repoSource("o/r"), version: "1.0.0", cacheOnly: true})
		ageHostTree(t, f.home)
		before := hostTreeState(t, f.home)

		res := f.resolve([]string{"a@m", "b@m", "cached@m", "ghost@m"}, []string{f.canon("o/r")})
		wantPayloadIDs(t, res, "a@m", "b@m")

		after := hostTreeState(t, f.home)
		if !maps.Equal(before, after) {
			for p, was := range before {
				if now, ok := after[p]; !ok || now != was {
					t.Errorf("%s changed: %q -> %q", strings.TrimPrefix(p, f.home), was, now)
				}
			}
			for p := range after {
				if _, ok := before[p]; !ok {
					t.Errorf("%s was created", strings.TrimPrefix(p, f.home))
				}
			}
		}

		// Positive control: rewriting a registry file with identical bytes is exactly what
		// this snapshot must notice, so an unchanged snapshot above means something.
		path := f.registryFiles()[0]
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
		if maps.Equal(before, hostTreeState(t, f.home)) {
			t.Fatal("snapshot cannot see a rewrite of a registry file")
		}
	})
}

// -- P17: an unreadable registry --------------------------------------------

func wantUnavailable(t *testing.T, f *hostPluginFixture, res hostPluginResolution, selected ...string) {
	t.Helper()
	wantInventory(t, res, f.agent, "unsupported", "registry-unavailable")
	if res.Payload.Plugins == nil || len(res.Payload.Plugins) != 0 {
		t.Errorf("payload plugins = %#v, want an empty non-nil selection", res.Payload.Plugins)
	}
	if res.Payload.Client != f.agent {
		t.Errorf("payload client = %q, want %q", res.Payload.Client, f.agent)
	}
	for _, id := range selected {
		wantHPResult(t, res, id, "unsupported", "registry-unavailable")
	}
	if len(res.Results) != len(selected) {
		t.Errorf("results = %+v, want one per selected identity", res.Results)
	}
	wantNoLeak(t, f, renderedHostPlugins(t, res))
}

func TestHostPlugin_UnreadableRegistryYieldsAnUnsupportedInventoryAndNoSelection(t *testing.T) {
	selected := []string{"a@m", "b@m"}
	perFile := []struct {
		name   string
		mutate func(t *testing.T, f *hostPluginFixture, path string)
	}{
		{"missing", func(t *testing.T, _ *hostPluginFixture, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}},
		{"group-writable", func(t *testing.T, _ *hostPluginFixture, path string) {
			if err := os.Chmod(path, 0o664); err != nil {
				t.Fatal(err)
			}
		}},
		{"other-writable", func(t *testing.T, _ *hostPluginFixture, path string) {
			if err := os.Chmod(path, 0o646); err != nil {
				t.Fatal(err)
			}
		}},
		{"symlink outside its canonical location", func(t *testing.T, f *hostPluginFixture, path string) {
			target := filepath.Join(f.home, "elsewhere", filepath.Base(path))
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(path, target); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
		}},
		{"hard-linked", func(t *testing.T, f *hostPluginFixture, path string) {
			if err := os.Link(path, filepath.Join(f.home, "hardlink-"+filepath.Base(path))); err != nil {
				t.Fatal(err)
			}
		}},
		{"FIFO", func(t *testing.T, _ *hostPluginFixture, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(path, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"over 4 MiB", func(t *testing.T, _ *hostPluginFixture, path string) {
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			// Trailing whitespace keeps it valid JSON and TOML, so only the cap can refuse it.
			if err := os.WriteFile(path, append(b, []byte(strings.Repeat(" ", 4<<20+1))...), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, agent := range []string{"claude", "codex"} {
		files := newHostPluginFixture(t, agent).registryFiles()
		for i := range files {
			for _, c := range perFile {
				hostPluginSubtest(t, agent, fmt.Sprintf("%s file %d", c.name, i), func(t *testing.T, f *hostPluginFixture) {
					f.installHealthy()
					f.mustResolveHealthy()
					c.mutate(t, f, f.registryFiles()[i])
					wantUnavailable(t, f, f.resolve(selected, []string{f.canon("o/r")}), selected...)
				})
			}
		}
	}

	malformed := map[string][][]string{ // agent -> per file -> contents
		"claude": {
			{"{", "[]", "", `{"version":2,"plugins":[]}`, `{"version":99,"plugins":{}}`, `{"version":2,"plugins":{}} trailing`},
			{"{", "[]", ""},
		},
		"codex": {
			{"[plugins", `plugins = "x"`, `marketplaces = ["x"]`},
		},
	}
	for agent, perFileContents := range malformed {
		for i, contents := range perFileContents {
			for _, content := range contents {
				hostPluginSubtest(t, agent, fmt.Sprintf("malformed file %d %q", i, content), func(t *testing.T, f *hostPluginFixture) {
					f.installHealthy()
					f.mustResolveHealthy()
					if err := os.WriteFile(f.registryFiles()[i], []byte(content), 0o644); err != nil {
						t.Fatal(err)
					}
					wantUnavailable(t, f, f.resolve(selected, []string{f.canon("o/r")}), selected...)
				})
			}
		}
	}

	perDir := []struct {
		name   string
		mutate func(t *testing.T, f *hostPluginFixture) Scope
	}{
		{"registry directory missing", func(t *testing.T, f *hostPluginFixture) Scope {
			if err := os.RemoveAll(f.registryDir()); err != nil {
				t.Fatal(err)
			}
			return Scope{}
		}},
		{"registry directory is a symlink", func(t *testing.T, f *hostPluginFixture) Scope {
			real := filepath.Join(f.home, "real-registry")
			if err := os.Rename(f.registryDir(), real); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(real, f.registryDir()); err != nil {
				t.Fatal(err)
			}
			return Scope{}
		}},
		{"registry directory is group-writable", func(t *testing.T, f *hostPluginFixture) Scope {
			if err := os.Chmod(f.registryDir(), 0o775); err != nil {
				t.Fatal(err)
			}
			return Scope{}
		}},
		{"registry directory is other-writable", func(t *testing.T, f *hostPluginFixture) Scope {
			if err := os.Chmod(f.registryDir(), 0o757); err != nil {
				t.Fatal(err)
			}
			return Scope{}
		}},
		{"registry inside the writable workspace", func(_ *testing.T, f *hostPluginFixture) Scope {
			return Scope{WorkspaceBindHost: f.home}
		}},
	}
	for _, agent := range []string{"claude", "codex"} {
		for _, c := range perDir {
			hostPluginSubtest(t, agent, c.name, func(t *testing.T, f *hostPluginFixture) {
				f.installHealthy()
				f.mustResolveHealthy()
				scope := c.mutate(t, f)
				wantUnavailable(t, f, f.resolveIn(scope, selected, []string{f.canon("o/r")}), selected...)
			})
		}
	}
}

// TestHostPlugin_FirstPartyByNameHoldsWhenTheRegistryCannotBeRead pins that the
// first-party refusal by marketplace name needs no registry: an unreadable registry
// reports every other identity as unavailable but still refuses cenci@cenci and
// agent-stack@agent-stack as first-party.
func TestHostPlugin_FirstPartyByNameHoldsWhenTheRegistryCannotBeRead(t *testing.T) {
	eachHostPluginClient(t, func(t *testing.T, f *hostPluginFixture) {
		f.installHealthy()
		f.mustResolveHealthy()
		if err := os.Remove(f.registryFiles()[0]); err != nil {
			t.Fatal(err)
		}
		res := f.resolve([]string{"a@m", "cenci@cenci", "b@m", "tool@Agent-Stack"}, []string{f.canon("o/r")})
		wantInventory(t, res, f.agent, "unsupported", "registry-unavailable")
		wantPayloadIDs(t, res)
		wantHPResult(t, res, "a@m", "unsupported", "registry-unavailable")
		wantHPResult(t, res, "b@m", "unsupported", "registry-unavailable")
		wantHPResult(t, res, "cenci@cenci", "rejected", "first-party")
		wantHPResult(t, res, "tool@Agent-Stack", "rejected", "first-party")
		if len(res.Results) != 4 {
			t.Errorf("results = %+v, want one per selected identity", res.Results)
		}
		wantNoLeak(t, f, renderedHostPlugins(t, res))
	})
}

// -- Codex home (Q3; CODEX_HOME is never resolved against the working directory) --

func TestHostPlugin_CodexHomeMustBeAbsoluteAndUnderTheHostHome(t *testing.T) {
	selected := []string{"a@m", "b@m"}
	hostPluginSubtest(t, "codex", "absolute CODEX_HOME under home is used", func(t *testing.T, f *hostPluginFixture) {
		f.codexHomeDir = filepath.Join(f.home, "custom-codex")
		t.Setenv("CODEX_HOME", f.codexHomeDir)
		f.installHealthy()
		f.mustResolveHealthy()
	})
	hostPluginSubtest(t, "codex", "unset CODEX_HOME uses ~/.codex", func(t *testing.T, f *hostPluginFixture) {
		f.installHealthy()
		f.mustResolveHealthy()
	})
	hostPluginSubtest(t, "codex", "relative CODEX_HOME is refused, not resolved against the working directory", func(t *testing.T, f *hostPluginFixture) {
		f.installHealthy() // under ~/.codex
		t.Chdir(f.home)
		t.Setenv("CODEX_HOME", ".codex") // would name ~/.codex if resolved against the working directory
		wantUnavailable(t, f, f.resolve(selected, []string{f.canon("o/r")}), selected...)
	})
	hostPluginSubtest(t, "codex", "CODEX_HOME outside the host home is refused", func(t *testing.T, f *hostPluginFixture) {
		outside := t.TempDir()
		if err := os.Chmod(outside, 0o700); err != nil {
			t.Fatal(err)
		}
		f.codexHomeDir = outside
		t.Setenv("CODEX_HOME", outside)
		f.installHealthy()
		wantUnavailable(t, f, f.resolve(selected, []string{f.canon("o/r")}), selected...)
	})
	hostPluginSubtest(t, "claude", "CODEX_HOME does not affect the Claude Code reader", func(t *testing.T, f *hostPluginFixture) {
		f.installHealthy()
		t.Setenv("CODEX_HOME", "relative/nowhere")
		f.mustResolveHealthy()
	})
}

// -- Addition: identity grammar before any cache path is built ----------------

func TestHostPlugin_IdentityGrammarIsAppliedBeforeAnyCachePathIsBuilt(t *testing.T) {
	// Hand-built policy, as a caller that skipped decodeHostPluginPolicy would pass. For
	// Codex the fixture also plants a version directory exactly where each traversal lands.
	traversal := []hpInstall{
		{plugin: "p", market: ".."},      // cache/../p
		{plugin: "../x", market: "m"},    // cache/m/../x
		{plugin: "x", market: "../y"},    // cache/../y/x
		{plugin: ".", market: "m"},       // cache/m/.
		{plugin: "p", market: "."},       // cache/./p
		{plugin: "-p", market: "m"},      // leading dash
		{plugin: "p", market: "-m"},      // leading dash
		{plugin: "p/q", market: "m"},     // separator
		{plugin: "p", market: "m\\n"},    // backslash
		{plugin: "p%2e%2e", market: "m"}, // percent escape
		{plugin: "p q", market: "m"},     // space
		{plugin: "p", market: "mé"},      // non-ASCII
	}
	eachHostPluginClient(t, func(t *testing.T, f *hostPluginFixture) {
		var ids []string
		for _, in := range traversal {
			in.source = f.repoSource("o/r")
			in.sha = hpSHA
			in.version = "1.0.0"
			f.installs = append(f.installs, in)
			ids = append(ids, in.plugin+"@"+in.market)
		}
		f.write()
		ids = append(ids, "a@b@c", "nobody", "@m", "p@")
		res := f.resolve(ids, []string{f.canon("o/r")})
		wantPayloadIDs(t, res)
		for _, id := range ids {
			wantHPResult(t, res, id, "unsupported", "invalid-identity")
		}
	})
}

// -- Addition: no policy, no registry read -----------------------------------

func TestHostPlugin_AnAbsentOrEmptyPolicyReadsNoRegistry(t *testing.T) {
	for _, agent := range []string{"claude", "codex"} {
		for _, policy := range []hostPluginPolicy{{}, {Selected: []string{}}, {AllowedSources: []string{"o/r"}}} {
			hostPluginSubtest(t, agent, fmt.Sprintf("policy %+v over a malformed registry", policy), func(t *testing.T, f *hostPluginFixture) {
				f.installHealthy()
				for _, p := range f.registryFiles() {
					if err := os.WriteFile(p, []byte("{ not a registry"), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				res := resolveHostPlugins(agent, policy, Scope{}, f.home)
				wantNoRegistryRead(t, f, res)
			})
			hostPluginSubtest(t, agent, fmt.Sprintf("policy %+v with no registry at all", policy), func(t *testing.T, f *hostPluginFixture) {
				res := resolveHostPlugins(agent, policy, Scope{}, f.home)
				wantNoRegistryRead(t, f, res)
			})
		}
	}
}

// wantNoRegistryRead: a resolver that had read the registry would report it unreadable.
func wantNoRegistryRead(t *testing.T, f *hostPluginFixture, res hostPluginResolution) {
	t.Helper()
	if res.Inventory.State == "unsupported" || res.Inventory.Reason == "registry-unavailable" {
		t.Errorf("inventory = %+v: the registry was read without a selection", res.Inventory)
	}
	wantEmptyResults(t, res)
	if res.Payload.Plugins == nil || len(res.Payload.Plugins) != 0 {
		t.Errorf("payload plugins = %#v, want an empty non-nil selection", res.Payload.Plugins)
	}
	if res.Payload.Client != f.agent {
		t.Errorf("payload client = %q, want %q", res.Payload.Client, f.agent)
	}
}

// -- P34: only Claude Code and Codex inherit ---------------------------------

func TestHostPlugin_OtherAgentsReadNothingAndKeepTheirBehavior(t *testing.T) {
	// The same host holds a healthy registry for both clients, so a resolver that
	// ignored the agent would produce an entry here.
	claude := newHostPluginFixture(t, "claude")
	claude.installHealthy()
	for _, agent := range []string{"claude", "codex"} {
		f := &hostPluginFixture{t: t, agent: agent, home: claude.home}
		f.installHealthy()
		f.mustResolveHealthy()
	}
	for _, agent := range []string{"opencode", "gemini", ""} {
		t.Run("agent "+agent, func(t *testing.T) {
			res := resolveHostPlugins(agent, hostPluginPolicy{Selected: []string{"a@m", "b@m"}, AllowedSources: []string{"o/r", "https://github.com/o/r.git"}}, Scope{}, claude.home)
			if len(res.Payload.Plugins) != 0 || res.Payload.Plugins == nil {
				t.Errorf("payload plugins = %#v, want an empty non-nil selection", res.Payload.Plugins)
			}
			wantEmptyResults(t, res)
			if res.Inventory.State == "unsupported" {
				t.Errorf("inventory = %+v, want no registry failure for an agent that never reads one", res.Inventory)
			}
		})
	}
	// A malformed registry changes nothing for them: nothing is read.
	for _, p := range append(claude.registryFiles(), filepath.Join(claude.home, ".codex", "config.toml")) {
		if err := os.WriteFile(p, []byte("{ not a registry"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	res := resolveHostPlugins("opencode", hostPluginPolicy{Selected: []string{"a@m"}, AllowedSources: []string{"o/r"}}, Scope{}, claude.home)
	if res.Inventory.State == "unsupported" || len(res.Results) != 0 || len(res.Payload.Plugins) != 0 {
		t.Errorf("opencode over a malformed registry = %+v", res)
	}
}

// TestHostPlugin_FixturesAreValidRegistries guards the fixtures themselves: a
// registry the writer got wrong would make every "refused" case pass for the wrong
// reason, so the files written for the awkward sources must parse as JSON and TOML.
func TestHostPlugin_FixturesAreValidRegistries(t *testing.T) {
	awkward := []string{"https://github.com/o/r.git\n", "https://github.com/o /r.git", "https://user:" + hpSecret + "@github.com/o/r.git", "/tmp/" + hpSecret}
	for _, agent := range []string{"claude", "codex"} {
		hostPluginSubtest(t, agent, "parse", func(t *testing.T, f *hostPluginFixture) {
			f.installHealthy()
			for i, src := range awkward {
				f.install(hpInstall{plugin: "p", market: fmt.Sprintf("mk%d", i), source: f.gitSource(src), version: "1.0.0"})
			}
			for _, p := range f.registryFiles() {
				b, err := os.ReadFile(p)
				if err != nil {
					t.Fatal(err)
				}
				var v map[string]any
				if agent == "claude" {
					err = json.Unmarshal(b, &v)
				} else {
					err = toml.Unmarshal(b, &v)
				}
				if err != nil {
					t.Errorf("%s does not parse: %v", filepath.Base(p), err)
				}
			}
			if agent == "codex" {
				var cfg struct {
					Plugins      map[string]struct{ Enabled bool }
					Marketplaces map[string]struct{ Source, SourceType string }
				}
				b, _ := os.ReadFile(f.registryFiles()[0])
				if err := toml.Unmarshal(b, &cfg); err != nil {
					t.Fatal(err)
				}
				if got := cfg.Marketplaces["mk0"].Source; got != awkward[0] {
					t.Errorf("round-tripped source = %q, want %q", got, awkward[0])
				}
				if !cfg.Plugins["a@m"].Enabled {
					t.Errorf("plugins table = %+v", cfg.Plugins)
				}
			}
		})
	}
}
