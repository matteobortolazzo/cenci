package babysit

import (
	"encoding/json"
	"testing"
)

// -- ResolveProjectScopes (#1618) --------------------------------------------
//
// The status surface must report, per project, what enforcement does for a
// changed file under it. These tests pin ResolveProjectScopes to
// resolvePolicy/ownerBlock so the two can never drift apart again.

func resolveScopesFor(t *testing.T, configJSON string) []ProjectScopeResolution {
	t.Helper()
	got, err := ResolveProjectScopes([]byte(configJSON))
	if err != nil {
		t.Fatalf("ResolveProjectScopes: %v", err)
	}
	return got
}

func scopeBySlug(t *testing.T, scopes []ProjectScopeResolution, slug string) ProjectScopeResolution {
	t.Helper()
	for _, s := range scopes {
		if s.Slug == slug {
			return s
		}
	}
	t.Fatalf("scope %q not found in %+v", slug, scopes)
	return ProjectScopeResolution{}
}

func TestResolveProjectScopes_AgreesWithEnforcementForFilesUnderTheProject(t *testing.T) {
	const raw = `{
  "projects": [
    {"slug": "api", "path": "packages/api"},
    {"slug": "ui", "path": "packages/ui", "automerge": {"maxChangedFiles": 3, "maxDiffLines": 30}}
  ],
  "automerge": {"maxChangedFiles": 10, "maxDiffLines": 400}
}`
	var cfg repoConfigFile
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	scopes := resolveScopesFor(t, raw)

	for slug, file := range map[string]string{"api": "packages/api/handler/x.go", "ui": "packages/ui/src/y.ts"} {
		_, reason := resolvePolicy(cfg, []string{file})
		got := scopeBySlug(t, scopes, slug)
		if got.DenyReason != reason {
			t.Errorf("%s: DenyReason = %q, enforcement for %s = %q", slug, got.DenyReason, file, reason)
		}
	}
	if got := scopeBySlug(t, scopes, "api"); !got.Inherits {
		t.Errorf("api without its own block: Inherits = false, want true (enforcement falls back to the top-level block)")
	}
	if got := scopeBySlug(t, scopes, "ui"); got.Inherits {
		t.Errorf("ui with its own block: Inherits = true, want false")
	}
}

// The resolution must equal what enforcement decides for a real changed file
// inside the project's directory, including path spellings the ownership
// rule does not match (a trailing slash, ".") and nested projects.
func TestResolveProjectScopes_AgreesWithEnforcementForPathSpellingsAndNesting(t *testing.T) {
	const malformedTop = `"automerge": {"maxChangedFiles": 10}`
	const ownBlock = `"automerge": {"maxChangedFiles": 3, "maxDiffLines": 30}`
	cases := []struct {
		name string
		raw  string
		// slug -> a real changed file inside that project's directory
		files map[string]string
	}{
		{
			name:  "trailing slash path",
			raw:   `{"projects":[{"slug":"api","path":"packages/api/",` + ownBlock + `}],` + malformedTop + `}`,
			files: map[string]string{"api": "packages/api/x.go"},
		},
		{
			name:  "dot path",
			raw:   `{"projects":[{"slug":"root","path":".",` + ownBlock + `}],` + malformedTop + `}`,
			files: map[string]string{"root": "x.go"},
		},
		{
			name: "nested child without a block under a parent with one",
			raw: `{"projects":[{"slug":"pkgs","path":"packages",` + ownBlock + `},` +
				`{"slug":"api","path":"packages/api"}],` + malformedTop + `}`,
			files: map[string]string{"pkgs": "packages/readme.md", "api": "packages/api/x.go"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var cfg repoConfigFile
			if err := json.Unmarshal([]byte(tc.raw), &cfg); err != nil {
				t.Fatal(err)
			}
			scopes := resolveScopesFor(t, tc.raw)
			for slug, file := range tc.files {
				owner := ownerBlock(cfg, file)
				_, reason := resolvePolicy(cfg, []string{file})
				got := scopeBySlug(t, scopes, slug)
				if want := owner != nil && owner == cfg.Automerge; got.Inherits != want {
					t.Errorf("%s: Inherits = %v, enforcement for %s inherits = %v", slug, got.Inherits, file, want)
				}
				if got.DenyReason != reason {
					t.Errorf("%s: DenyReason = %q, enforcement for %s = %q", slug, got.DenyReason, file, reason)
				}
			}
		})
	}
}

func TestResolveProjectScopes_NoTopLevelBlockDeniesAsAbsent(t *testing.T) {
	scopes := resolveScopesFor(t, `{"projects":[{"slug":"api","path":"packages/api"}]}`)
	got := scopeBySlug(t, scopes, "api")
	if got.Inherits {
		t.Error("Inherits = true with no top-level block, want false (nothing to inherit)")
	}
	if got.DenyReason != reasonPolicyAbsent {
		t.Errorf("DenyReason = %q, want %q", got.DenyReason, reasonPolicyAbsent)
	}
}

func TestResolveProjectScopes_MalformedTopLevelDeniesInheritingProject(t *testing.T) {
	const raw = `{"projects":[{"slug":"api","path":"packages/api"}],"automerge":{"maxChangedFiles":10}}`
	var cfg repoConfigFile
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	_, reason := resolvePolicy(cfg, []string{"packages/api/x.go"})
	if reason != reasonPolicyMalformed {
		t.Fatalf("enforcement reason = %q, want %q (test premise)", reason, reasonPolicyMalformed)
	}
	got := scopeBySlug(t, resolveScopesFor(t, raw), "api")
	if !got.Inherits || got.DenyReason != reasonPolicyMalformed {
		t.Errorf("got %+v, want Inherits with DenyReason %q", got, reasonPolicyMalformed)
	}
}

func TestResolveProjectScopes_InvalidJSONIsAnError(t *testing.T) {
	if _, err := ResolveProjectScopes([]byte(`{`)); err == nil {
		t.Error("ResolveProjectScopes on malformed JSON returned nil error")
	}
}
