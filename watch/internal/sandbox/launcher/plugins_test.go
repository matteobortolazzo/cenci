package launcher

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// -- RepoSandboxPlugins ---------------------------------------------------
//
// NOTE (red phase): RepoSandboxPlugins, ResolveSandboxPlugins,
// DefaultSandboxPlugins, sandboxPluginsEnvValue, and sandboxPluginsDiffer do
// not exist yet -- they land in plugins.go in the next, non-red phase
// (ticket #1002's Implementation Order step 2). Every reference to them
// below is therefore a compile error until that lands; that is the intended
// red-phase state (mirroring dind_test.go's own RepoDindConfig precedent),
// not a bug to fix by stubbing the implementation in this file.

// TestRepoSandboxPlugins_ValueAndErrorClasses pins RepoSandboxPlugins'
// .cenci/config.json "sandbox.plugins" contract (#1002), mirroring
// RepoDindConfig's exact two-stage decode/failure taxonomy (dind_test.go's
// TestRepoDindConfig_ValueAndErrorClasses) plus the plugins-specific closed-
// set/duplicate rules: an absent file, an absent "sandbox"/"plugins" key all
// resolve to the safe default pair (["cenci","cenci-watch"], nil error); a
// valid subset (including the empty array, which is a DIFFERENT valid value
// than the default -- resolves to an empty, not the default, list) resolves
// cleanly; every other failure class -- unreadable file, unparsable JSON, a
// non-object top level, wrong-typed "sandbox"/"plugins" fields, a non-string
// element, an unrecognized plugin name (including the "cenci-sandbox"
// near-miss), and a duplicate name -- resolves to (nil, error) with a
// path-bearing, non-usage error (#632: exit 1, never exit 2), and each
// failure class's error text must be distinguishable from every other
// class's (watch/docs/error-handling.md rule #446).
func TestRepoSandboxPlugins_ValueAndErrorClasses(t *testing.T) {
	const configRelPath = ".cenci/config.json"

	cases := []struct {
		name string
		// content is written as the config.json file content. If empty and
		// asDir is false, no file is written at all (the "absent file" case).
		content string
		// asDir, if true, creates a directory at the config.json path instead
		// of a file, forcing a portable (no chmod/root dependency) read
		// failure at that exact path.
		asDir bool

		wantPlugins []string
		wantErr     bool
		// wantErrContains lists substrings that must ALL appear in the
		// error's message -- chosen so each failure class has content
		// distinguishable from every other class, per watch rule #446.
		wantErrContains []string
	}{
		{
			name:        "absent file resolves the default pair",
			wantPlugins: []string{"cenci", "cenci-watch"},
		},
		{
			name:        "absent sandbox key resolves the default pair",
			content:     `{}`,
			wantPlugins: []string{"cenci", "cenci-watch"},
		},
		{
			name:        "absent plugins key resolves the default pair",
			content:     `{"sandbox":{}}`,
			wantPlugins: []string{"cenci", "cenci-watch"},
		},
		{
			name:        "valid single-element subset resolves that subset",
			content:     `{"sandbox":{"plugins":["cenci"]}}`,
			wantPlugins: []string{"cenci"},
		},
		{
			name:        "valid full subset in explicit order resolves verbatim, not re-sorted",
			content:     `{"sandbox":{"plugins":["cenci-watch","cenci"]}}`,
			wantPlugins: []string{"cenci-watch", "cenci"},
		},
		{
			name:        "empty array resolves an empty list, not the default",
			content:     `{"sandbox":{"plugins":[]}}`,
			wantPlugins: []string{},
		},
		{
			name:            "unreadable file errors",
			asDir:           true,
			wantErr:         true,
			wantErrContains: []string{"reading", configRelPath},
		},
		{
			name:            "unparsable JSON errors",
			content:         `{not valid json`,
			wantErr:         true,
			wantErrContains: []string{"parsing", configRelPath},
		},
		{
			name:            "non-object top level (array) errors",
			content:         `[]`,
			wantErr:         true,
			wantErrContains: []string{"top level", configRelPath},
		},
		{
			name:            "non-object top level (scalar) errors",
			content:         `42`,
			wantErr:         true,
			wantErrContains: []string{"top level", configRelPath},
		},
		{
			name:            "sandbox wrong type (string) errors",
			content:         `{"sandbox":"nope"}`,
			wantErr:         true,
			wantErrContains: []string{"sandbox", "must be an object", configRelPath},
		},
		{
			name:            "plugins wrong type (string) errors",
			content:         `{"sandbox":{"plugins":"cenci"}}`,
			wantErr:         true,
			wantErrContains: []string{"plugins", "must be an array", configRelPath},
		},
		{
			name:            "plugins wrong type (object) errors",
			content:         `{"sandbox":{"plugins":{"cenci":true}}}`,
			wantErr:         true,
			wantErrContains: []string{"plugins", "must be an array", configRelPath},
		},
		{
			name:            "non-string element errors",
			content:         `{"sandbox":{"plugins":["cenci",42]}}`,
			wantErr:         true,
			wantErrContains: []string{"plugins", configRelPath},
		},
		{
			name:            "unknown plugin name errors, naming the offending value and the allowed set",
			content:         `{"sandbox":{"plugins":["cenci","bogus-plugin"]}}`,
			wantErr:         true,
			wantErrContains: []string{"bogus-plugin", "cenci", "cenci-watch", configRelPath},
		},
		{
			name:            `"cenci-sandbox" near-miss is rejected, not silently accepted`,
			content:         `{"sandbox":{"plugins":["cenci-sandbox"]}}`,
			wantErr:         true,
			wantErrContains: []string{"cenci-sandbox", configRelPath},
		},
		{
			name:            "duplicate plugin name errors, not silently deduped",
			content:         `{"sandbox":{"plugins":["cenci","cenci"]}}`,
			wantErr:         true,
			wantErrContains: []string{"cenci", "duplicate", configRelPath},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := t.TempDir()
			configPath := filepath.Join(repo, ".cenci", "config.json")
			switch {
			case tc.asDir:
				if err := os.MkdirAll(configPath, 0o755); err != nil {
					t.Fatalf("mkdir %s: %v", configPath, err)
				}
			case tc.content != "":
				writeFile(t, configPath, tc.content)
			}

			plugins, err := RepoSandboxPlugins(repo)

			if !tc.wantErr {
				if err != nil {
					t.Fatalf("RepoSandboxPlugins(repo) unexpected error: %v", err)
				}
				if !reflect.DeepEqual(plugins, tc.wantPlugins) {
					t.Errorf("RepoSandboxPlugins(repo) = %#v, want %#v", plugins, tc.wantPlugins)
				}
				if plugins == nil {
					t.Error("RepoSandboxPlugins(repo) returned a nil slice on success, want a fresh non-nil slice (watch/docs/go-gotchas.md nil-slice/JSON rule)")
				}
				return
			}

			if err == nil {
				t.Fatalf("RepoSandboxPlugins(repo) = nil error, want an error for case %q", tc.name)
			}
			if plugins != nil {
				t.Errorf("RepoSandboxPlugins(repo) plugins = %#v alongside an error, want nil", plugins)
			}
			if IsUsage(err) {
				t.Errorf("RepoSandboxPlugins(repo) error is a usage error (would exit 2), want a plain hard-fail error (exit 1): %v", err)
			}
			for _, want := range tc.wantErrContains {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("RepoSandboxPlugins(repo) error = %q, want it to contain %q", err.Error(), want)
				}
			}
		})
	}
}

// TestRepoSandboxPlugins_EmptyArrayReturnsFreshNonNilSlice pins the plan's
// Assumption directly: `plugins: []` must resolve to a fresh, non-nil,
// zero-length slice -- distinguishable in principle from a nil slice a
// caller could accidentally mutate a shared package-level default through
// (watch/docs/go-gotchas.md nil-slice/JSON rule), even though both compare
// equal via reflect.DeepEqual to []string{}.
func TestRepoSandboxPlugins_EmptyArrayReturnsFreshNonNilSlice(t *testing.T) {
	repo := t.TempDir()
	writeFile(t, filepath.Join(repo, ".cenci", "config.json"), `{"sandbox":{"plugins":[]}}`)

	plugins, err := RepoSandboxPlugins(repo)
	if err != nil {
		t.Fatalf("RepoSandboxPlugins(repo): %v", err)
	}
	if plugins == nil {
		t.Fatal("RepoSandboxPlugins(repo) with plugins:[] returned a nil slice, want a fresh non-nil empty slice")
	}
	if len(plugins) != 0 {
		t.Errorf("RepoSandboxPlugins(repo) with plugins:[] = %#v, want an empty (but non-nil) slice", plugins)
	}
}

// TestRepoSandboxPlugins_DefaultCallsDoNotShareBackingArray pins the same
// Assumption for the default-pair path: two independent calls that both
// resolve to the default must not return slices sharing a backing array, or
// one caller mutating its returned slice in place could corrupt every other
// caller's "default" value.
func TestRepoSandboxPlugins_DefaultCallsDoNotShareBackingArray(t *testing.T) {
	repoA := t.TempDir()
	repoB := t.TempDir()

	a, err := RepoSandboxPlugins(repoA)
	if err != nil {
		t.Fatalf("RepoSandboxPlugins(repoA): %v", err)
	}
	b, err := RepoSandboxPlugins(repoB)
	if err != nil {
		t.Fatalf("RepoSandboxPlugins(repoB): %v", err)
	}

	if len(a) == 0 || len(b) == 0 {
		t.Fatalf("expected both calls to resolve the non-empty default pair, got a=%#v b=%#v", a, b)
	}
	a[0] = "mutated"
	if b[0] == "mutated" {
		t.Error("mutating one call's returned default slice corrupted another call's returned default slice -- they share a backing array")
	}
}

// -- DefaultSandboxPlugins --------------------------------------------------

// TestDefaultSandboxPlugins_ReturnsTheClosedSetPair pins the default value
// itself: exactly {"cenci","cenci-watch"}, in that order (the order every
// golden create-arg/refresh-command assertion elsewhere depends on).
func TestDefaultSandboxPlugins_ReturnsTheClosedSetPair(t *testing.T) {
	got := DefaultSandboxPlugins()
	want := []string{"cenci", "cenci-watch"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("DefaultSandboxPlugins() = %#v, want %#v", got, want)
	}
}

// TestDefaultSandboxPlugins_ReturnsFreshSliceEachCall pins the non-nil,
// non-shared slice requirement for the default constructor itself: a caller
// that appends to or mutates one call's result must never affect another.
func TestDefaultSandboxPlugins_ReturnsFreshSliceEachCall(t *testing.T) {
	a := DefaultSandboxPlugins()
	b := DefaultSandboxPlugins()
	if len(a) == 0 {
		t.Fatal("DefaultSandboxPlugins() returned an empty slice, want the default pair")
	}
	a[0] = "mutated"
	if b[0] == "mutated" {
		t.Error("mutating one DefaultSandboxPlugins() call's result corrupted another call's result -- they share a backing array")
	}
}

// -- ResolveSandboxPlugins ---------------------------------------------------

// TestResolveSandboxPlugins_LegacyScopeDefaultsWithoutReadingConfig pins the
// ResolveDind precedent (dind.go:93-99, dind_test.go's
// "--no-dind still works with a malformed repo config" case): in legacy
// (non-repo) scope the default applies and RepoSandboxPlugins is never
// invoked at all -- proven here by pointing RepoRoot at a directory holding
// a malformed config.json that would hard-fail if it were ever read.
func TestResolveSandboxPlugins_LegacyScopeDefaultsWithoutReadingConfig(t *testing.T) {
	repo := t.TempDir()
	writeFile(t, filepath.Join(repo, ".cenci", "config.json"), `{not valid json`)
	scope := Scope{WorkspaceScope: "legacy", RepoRoot: repo}

	plugins, err := ResolveSandboxPlugins(scope)
	if err != nil {
		t.Fatalf("ResolveSandboxPlugins(legacy scope) with malformed config present: %v", err)
	}
	want := []string{"cenci", "cenci-watch"}
	if !reflect.DeepEqual(plugins, want) {
		t.Errorf("ResolveSandboxPlugins(legacy scope) = %#v, want the default pair %#v", plugins, want)
	}
}

// TestResolveSandboxPlugins_RepoScopeReadsConfig pins the repo-scope half:
// ResolveSandboxPlugins in repo scope resolves exactly what RepoSandboxPlugins
// would for that repo root, including a non-default subset.
func TestResolveSandboxPlugins_RepoScopeReadsConfig(t *testing.T) {
	repo := t.TempDir()
	writeFile(t, filepath.Join(repo, ".cenci", "config.json"), `{"sandbox":{"plugins":["cenci"]}}`)
	scope := Scope{WorkspaceScope: "repo", RepoRoot: repo}

	plugins, err := ResolveSandboxPlugins(scope)
	if err != nil {
		t.Fatalf("ResolveSandboxPlugins(repo scope): %v", err)
	}
	want := []string{"cenci"}
	if !reflect.DeepEqual(plugins, want) {
		t.Errorf("ResolveSandboxPlugins(repo scope) = %#v, want %#v", plugins, want)
	}
}

// TestResolveSandboxPlugins_RepoScopeMalformedConfigHardFails pins the
// #632-mirroring hard-fail: unlike legacy scope, repo scope propagates
// RepoSandboxPlugins' error unchanged -- a plain, non-usage error.
func TestResolveSandboxPlugins_RepoScopeMalformedConfigHardFails(t *testing.T) {
	repo := t.TempDir()
	writeFile(t, filepath.Join(repo, ".cenci", "config.json"), `{not valid json`)
	scope := Scope{WorkspaceScope: "repo", RepoRoot: repo}

	plugins, err := ResolveSandboxPlugins(scope)
	if err == nil {
		t.Fatal("ResolveSandboxPlugins(repo scope) with malformed config = nil error, want an error")
	}
	if IsUsage(err) {
		t.Errorf("ResolveSandboxPlugins(repo scope) malformed-config error is a usage error (would exit 2), want a plain hard-fail error (exit 1): %v", err)
	}
	if plugins != nil {
		t.Errorf("ResolveSandboxPlugins(repo scope) plugins = %#v alongside an error, want nil", plugins)
	}
}

// -- sandboxPluginsEnvValue --------------------------------------------------

// TestSandboxPluginsEnvValue_SpaceJoinsInConfigOrder pins the CENCI_SANDBOX_
// PLUGINS env value's exact formatting (Q&A #5): space-separated, in the
// resolved list's own order -- never re-sorted -- and "" for an empty list
// (the env var is still SET for the empty-list case, per the ticket's
// Decisions -- sandboxPluginsEnvValue only formats the value, the caller is
// responsible for always emitting the "-e CENCI_SANDBOX_PLUGINS=" flag).
func TestSandboxPluginsEnvValue_SpaceJoinsInConfigOrder(t *testing.T) {
	cases := []struct {
		name    string
		plugins []string
		want    string
	}{
		{"default pair", []string{"cenci", "cenci-watch"}, "cenci cenci-watch"},
		{"single element", []string{"cenci"}, "cenci"},
		{"explicit non-default order is preserved, not re-sorted", []string{"cenci-watch", "cenci"}, "cenci-watch cenci"},
		{"empty list joins to the empty string", []string{}, ""},
		{"nil list joins to the empty string", nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sandboxPluginsEnvValue(tc.plugins); got != tc.want {
				t.Errorf("sandboxPluginsEnvValue(%#v) = %q, want %q", tc.plugins, got, tc.want)
			}
		})
	}
}

// -- sandboxPluginsDiffer ----------------------------------------------------

// TestSandboxPluginsDiffer pins the attach-path drift comparison (Q&A #5):
// set-wise, so element order alone never produces a spurious drift warning;
// and an absent (runningFound=false) running value is the legacy-container
// signal, compared against DefaultSandboxPlugins() rather than against an
// empty running set.
func TestSandboxPluginsDiffer(t *testing.T) {
	cases := []struct {
		name         string
		resolved     []string
		running      string
		runningFound bool
		want         bool
	}{
		{
			name:         "identical order, found: no drift",
			resolved:     []string{"cenci", "cenci-watch"},
			running:      "cenci cenci-watch",
			runningFound: true,
			want:         false,
		},
		{
			name:         "same set, different order, found: no drift (order-insensitive)",
			resolved:     []string{"cenci-watch", "cenci"},
			running:      "cenci cenci-watch",
			runningFound: true,
			want:         false,
		},
		{
			name:         "narrowed resolved set vs a wider running set, found: drift",
			resolved:     []string{"cenci"},
			running:      "cenci cenci-watch",
			runningFound: true,
			want:         true,
		},
		{
			name:         "empty resolved vs non-empty running, found: drift",
			resolved:     []string{},
			running:      "cenci cenci-watch",
			runningFound: true,
			want:         true,
		},
		{
			name:         "not found (legacy container) compares against the default pair: resolved default -> no drift",
			resolved:     []string{"cenci", "cenci-watch"},
			running:      "",
			runningFound: false,
			want:         false,
		},
		{
			name:         "not found (legacy container) compares against the default pair: narrowed resolved -> drift",
			resolved:     []string{"cenci"},
			running:      "",
			runningFound: false,
			want:         true,
		},
		{
			name:         "both empty sets, found: no drift",
			resolved:     []string{},
			running:      "",
			runningFound: true,
			want:         false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sandboxPluginsDiffer(tc.resolved, tc.running, tc.runningFound); got != tc.want {
				t.Errorf("sandboxPluginsDiffer(%#v, %q, %t) = %t, want %t", tc.resolved, tc.running, tc.runningFound, got, tc.want)
			}
		})
	}
}

// -- First-party host plugin rejection (#1841, P5, P35) -----------------------

// TestFirstPartyHostPlugins_SourceMatrix pins which marketplace sources name the
// cenci repository. The matcher is deliberately lenient (case, scheme, www, port,
// userinfo, trailing slash, .git): a spelling the resolver would refuse for another
// reason must still be recognized as first-party.
func TestFirstPartyHostPlugins_SourceMatrix(t *testing.T) {
	first := []string{
		"matteobortolazzo/cenci",
		"MatteoBortolazzo/Cenci",
		"matteobortolazzo/cenci.git",
		"matteobortolazzo/cenci/",
		"https://github.com/matteobortolazzo/cenci",
		"https://github.com/matteobortolazzo/cenci.git",
		"https://github.com/matteobortolazzo/cenci/",
		"https://github.com/matteobortolazzo/Cenci.git",
		"https://github.com/MatteoBortolazzo/cenci",
		"HTTPS://GITHUB.COM/MATTEOBORTOLAZZO/CENCI",
		"http://github.com/matteobortolazzo/cenci",
		"https://www.github.com/matteobortolazzo/cenci",
		"https://www.github.com/matteobortolazzo/cenci.git",
		"https://github.com:443/matteobortolazzo/cenci",
		"https://github.com:443/matteobortolazzo/cenci.git",
		"https://user:token@github.com/matteobortolazzo/cenci.git",
		"github.com/matteobortolazzo/cenci",
		"git@github.com:matteobortolazzo/cenci.git",
		"ssh://git@github.com/matteobortolazzo/cenci.git",
		// The pre-rename repository (docs/migrating-to-cenci.md): GitHub redirects it
		// to cenci, so it is first-party in every spelling the current name has.
		"matteobortolazzo/agent-stack",
		"MatteoBortolazzo/Agent-Stack",
		"matteobortolazzo/agent-stack.git",
		"matteobortolazzo/agent-stack/",
		"https://github.com/matteobortolazzo/agent-stack",
		"https://github.com/matteobortolazzo/agent-stack.git",
		"https://github.com/matteobortolazzo/agent-stack/",
		"HTTPS://GITHUB.COM/MATTEOBORTOLAZZO/AGENT-STACK",
		"http://github.com/matteobortolazzo/agent-stack",
		"https://www.github.com/matteobortolazzo/agent-stack.git",
		"https://github.com:443/matteobortolazzo/agent-stack.git",
		"https://user:token@github.com/matteobortolazzo/agent-stack.git",
		"github.com/matteobortolazzo/agent-stack",
		"git@github.com:matteobortolazzo/agent-stack.git",
		"ssh://git@github.com/matteobortolazzo/agent-stack.git",
	}
	other := []string{
		"matteobortolazzo/agent-stack-extras",
		"matteobortolazzo/agent-stackx",
		"matteobortolazzo/xagent-stack",
		"someone/agent-stack",
		"https://github.com/someone/agent-stack",
		"https://github.com/matteobortolazzo/agent-stack-extras.git",
		"https://gitlab.com/matteobortolazzo/agent-stack",
		"",
		"matteobortolazzo",
		"matteobortolazzo/cenci-extras",
		"matteobortolazzo/cenci-watch",
		"matteobortolazzo/cencix",
		"matteobortolazzo/xcenci",
		"someone/cenci",
		"someone/matteobortolazzo",
		"https://github.com/someone/cenci",
		"https://github.com/someone/matteobortolazzo/cenci",
		"https://github.com/matteobortolazzo/cenci-extras.git",
		"https://gitlab.com/matteobortolazzo/cenci",
		"https://example.com/matteobortolazzo/cenci.git",
	}
	for _, src := range first {
		if !isCenciMarketplaceSource(src) {
			t.Errorf("isCenciMarketplaceSource(%q) = false, want true", src)
		}
	}
	for _, src := range other {
		if isCenciMarketplaceSource(src) {
			t.Errorf("isCenciMarketplaceSource(%q) = true, want false", src)
		}
	}
}

func TestFirstPartyHostPlugins_RejectsByNameAndBySource(t *testing.T) {
	entry := func(id, marketplace, source string) hostPluginEntry {
		return hostPluginEntry{ID: id, Marketplace: marketplace, Source: source, hostPluginPin: hostPluginPin{Version: "1.0.0"}}
	}
	rejected := []hostPluginEntry{
		entry("cenci@cenci", "cenci", ""),
		entry("cenci-watch@cenci", "cenci", ""),
		entry("tool@cenci", "cenci", "someone/else"), // any plugin of a marketplace named cenci
		entry("tool@CENCI", "CENCI", ""),             // the name is compared without case
		entry("cenci-sandbox@cenci", "cenci", ""),
		entry("tool@mine", "mine", "matteobortolazzo/cenci"), // third-party plugin, cenci source: shorthand
		entry("tool@mine2", "mine2", "https://github.com/matteobortolazzo/cenci"),
		entry("tool@mine3", "mine3", "https://github.com/matteobortolazzo/cenci.git"),
		entry("tool@mine4", "mine4", "https://github.com/MatteoBortolazzo/Cenci.git"),
		entry("tool@mine5", "mine5", "https://www.github.com/matteobortolazzo/cenci"),
		entry("tool@mine6", "mine6", "https://github.com:443/matteobortolazzo/cenci"),
		// The pre-rename marketplace name and repository are first-party too.
		entry("tool@agent-stack", "agent-stack", ""),
		entry("tool@Agent-Stack", "Agent-Stack", "someone/else"),
		entry("cenci@agent-stack", "agent-stack", ""),
		entry("tool@old", "old", "matteobortolazzo/agent-stack"),
		entry("tool@old2", "old2", "https://github.com/matteobortolazzo/agent-stack.git"),
		entry("tool@old3", "old3", "https://www.github.com/MatteoBortolazzo/Agent-Stack"),
		entry("tool@old4", "old4", "git@github.com:matteobortolazzo/agent-stack.git"),
	}
	kept := []hostPluginEntry{
		// A plugin that merely shares a first-party plugin name, from another marketplace and source.
		entry("cenci@other", "other", "someone/else"),
		entry("cenci-watch@other", "other", "https://github.com/someone/else.git"),
		entry("tool@mycenci", "mycenci", "someone/else"),
		entry("tool@cenci-extras", "cenci-extras", "matteobortolazzo/cenci-extras"),
		entry("tool@plain", "plain", "someone/cenci"),
		entry("tool@nosource", "nosource", ""),
		// Near misses of the pre-rename name and repository stay third-party.
		entry("tool@agent-stack-extras", "agent-stack-extras", "matteobortolazzo/agent-stack-extras"),
		entry("tool@myagent-stack", "myagent-stack", "someone/else"),
		entry("tool@plain2", "plain2", "someone/agent-stack"),
	}
	// Interleave so order and the narrow match are both checked.
	var in []hostPluginEntry
	for i := 0; i < len(rejected) || i < len(kept); i++ {
		if i < len(rejected) {
			in = append(in, rejected[i])
		}
		if i < len(kept) {
			in = append(in, kept[i])
		}
	}
	gotKept, gotRejected := rejectFirstPartyHostPlugins(in)

	if !reflect.DeepEqual(gotKept, kept) {
		t.Errorf("kept = %+v\nwant   %+v", gotKept, kept)
	}
	var want []hostPluginResult
	for _, e := range rejected {
		want = append(want, hostPluginResult{ID: e.ID, State: "rejected", Installed: false, Reason: "first-party"})
	}
	if !reflect.DeepEqual(gotRejected, want) {
		t.Errorf("rejected = %+v\nwant     %+v", gotRejected, want)
	}
}

func TestFirstPartyHostPlugins_NothingRejectedWhenNothingIsFirstParty(t *testing.T) {
	in := []hostPluginEntry{{ID: "tool@plain", Marketplace: "plain", Source: "someone/else", hostPluginPin: hostPluginPin{Version: "1.0.0"}}}
	kept, rejected := rejectFirstPartyHostPlugins(in)
	if !reflect.DeepEqual(kept, in) || len(rejected) != 0 {
		t.Errorf("kept = %+v, rejected = %+v", kept, rejected)
	}
}

// TestFirstPartyHostPlugins_ResolverRefusesEveryFirstPartySpelling drives the whole
// resolver over real registries (P5): no identity of a marketplace named cenci or
// agent-stack, and no identity whose marketplace source is the cenci repository
// under either name and any spelling, enters the payload, so a host selection
// cannot add back a first-party plugin a sandbox.plugins exclusion removed. The
// resolver never reads sandbox.plugins; allowedSandboxPlugins staying closed is
// pinned by TestSandboxPlugins_ClosedSetIsNotExtendedByHostPlugins.
func TestFirstPartyHostPlugins_ResolverRefusesEveryFirstPartySpelling(t *testing.T) {
	eachHostPluginClient(t, func(t *testing.T, f *hostPluginFixture) {
		// Each first-party marketplace spelling, with the allowedSources entry that equals it.
		const (
			gitURL    = "https://github.com/matteobortolazzo/cenci"
			oldGitURL = "https://github.com/matteobortolazzo/agent-stack"
		)
		firstPartySources := []struct {
			registry map[string]any
			allow    string
		}{
			{f.repoSource("matteobortolazzo/cenci"), f.canon("matteobortolazzo/cenci")},
			{f.repoSource("MatteoBortolazzo/Cenci"), f.canon("MatteoBortolazzo/Cenci")},
			{f.gitSource(gitURL + ".git"), gitURL + ".git"},
			{f.gitSource(gitURL), gitURL},
			{f.repoSource("matteobortolazzo/agent-stack"), f.canon("matteobortolazzo/agent-stack")},
			{f.repoSource("MatteoBortolazzo/Agent-Stack"), f.canon("MatteoBortolazzo/Agent-Stack")},
			{f.gitSource(oldGitURL + ".git"), oldGitURL + ".git"},
			{f.gitSource(oldGitURL), oldGitURL},
		}
		// Plugins of marketplaces named cenci and agent-stack, whatever source they carry.
		f.install(
			hpInstall{plugin: "cenci", market: "cenci", source: f.repoSource("matteobortolazzo/cenci"), sha: hpSHA, version: "1.0.0"},
			hpInstall{plugin: "cenci-watch", market: "cenci", source: f.repoSource("matteobortolazzo/cenci"), sha: hpSHA, version: "1.0.0"},
			hpInstall{plugin: "extra", market: "cenci", source: f.repoSource("matteobortolazzo/cenci"), sha: hpSHA, version: "1.0.0"},
			hpInstall{plugin: "cenci", market: "agent-stack", source: f.repoSource("someone/else"), sha: hpSHA, version: "1.0.0"},
			hpInstall{plugin: "tool", market: "agent-stack", source: f.repoSource("matteobortolazzo/agent-stack"), sha: hpSHA, version: "1.0.0"},
		)
		selected := []string{"cenci@cenci", "cenci-watch@cenci", "extra@cenci", "ghost@cenci", "cenci@agent-stack", "tool@agent-stack", "ghost@agent-stack"}
		var allowed []string
		for i, src := range firstPartySources {
			market := fmt.Sprintf("mine%d", i)
			f.install(hpInstall{plugin: "tool", market: market, source: src.registry, sha: hpSHA, version: "1.0.0"})
			selected = append(selected, "tool@"+market)
			allowed = append(allowed, src.allow)
		}
		// Allowed or not, a first-party identity is refused as first-party, not as a source miss.
		for _, allow := range [][]string{allowed, nil} {
			res := f.resolve(selected, allow)
			wantPayloadIDs(t, res)
			for _, id := range selected {
				wantHPResult(t, res, id, "rejected", "first-party")
			}
		}
		// Unrelated plugins in the same registry still resolve, near misses of the old
		// name included: the rejection is narrow.
		f.install(
			hpInstall{plugin: "fine", market: "plain", source: f.repoSource("someone/else"), sha: hpSHA, version: "1.0.0"},
			hpInstall{plugin: "fine", market: "agent-stack-extras", source: f.repoSource("matteobortolazzo/agent-stack-extras"), sha: hpSHA, version: "1.0.0"},
			hpInstall{plugin: "fine", market: "elsewhere", source: f.repoSource("someone/agent-stack"), sha: hpSHA, version: "1.0.0"},
		)
		more := []string{"fine@plain", "fine@agent-stack-extras", "fine@elsewhere"}
		extraAllowed := []string{f.canon("someone/else"), f.canon("matteobortolazzo/agent-stack-extras"), f.canon("someone/agent-stack")}
		res := f.resolve(append(slices.Clone(selected), more...), append(slices.Clone(allowed), extraAllowed...))
		wantPayloadIDs(t, res, more...)
	})
}

// TestSandboxPlugins_ClosedSetIsNotExtendedByHostPlugins pins P35: the first-party
// list keeps exactly cenci and cenci-watch, and a general plugin identity can
// neither enter it nor be named by sandbox.plugins.
func TestSandboxPlugins_ClosedSetIsNotExtendedByHostPlugins(t *testing.T) {
	f := newHostPluginFixture(t, "claude")
	f.install(hpInstall{plugin: "tool", market: "mk", source: f.repoSource("o/r"), sha: hpSHA, version: "1.0.0"})
	res := f.resolve([]string{"tool@mk", "cenci@cenci"}, []string{"o/r"})
	wantPayloadIDs(t, res, "tool@mk")

	if len(allowedSandboxPlugins) != 2 || !allowedSandboxPlugins["cenci"] || !allowedSandboxPlugins["cenci-watch"] {
		t.Errorf("allowedSandboxPlugins = %v, want exactly cenci and cenci-watch", allowedSandboxPlugins)
	}
	for _, id := range []string{"tool", "tool@mk", "cenci@cenci", "cenci-watch@cenci"} {
		if allowedSandboxPlugins[id] {
			t.Errorf("allowedSandboxPlugins admits %q", id)
		}
	}
	if got := DefaultSandboxPlugins(); !slices.Equal(got, []string{"cenci", "cenci-watch"}) {
		t.Errorf("DefaultSandboxPlugins = %v", got)
	}
	for _, name := range []string{"tool", "tool@mk", "cenci@cenci"} {
		repo := t.TempDir()
		writeFile(t, filepath.Join(repo, ".cenci", "config.json"), `{"sandbox":{"plugins":["`+name+`"]}}`)
		if _, err := RepoSandboxPlugins(repo); err == nil {
			t.Errorf("sandbox.plugins [%q] accepted", name)
		}
	}
}
