package setupdefaults_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/setupdefaults"
)

// watchLegacyConfig is the full content of watch/.claude/config.json: the legacy
// config this repository itself carries, with the `sandboxEnabled` alias and
// several keys the current schema no longer knows.
const watchLegacyConfig = `{
  "ticketSystem": "github",
  "prSystem": "github",
  "ticketPrefix": "#",
  "branchPattern": "feature/<id>-<description>",
  "stack": {
    "backend": "go",
    "testing": "go-test"
  },
  "sandboxEnabled": true,
  "claudeMdLocation": "CLAUDE.md",
  "mcpServers": {
    "context7": true
  }
}
`

func decode(t *testing.T, doc string) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(doc), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// legacyOnly is a repository that has only the legacy .claude/config.json.
func legacyOnly(doc string) setupdefaults.Inputs {
	in := fresh()
	in.Repo, in.RepoLegacy = nil, b(doc)
	return in
}

func TestLegacyAlias_WatchConfigFixture(t *testing.T) {
	r := resolve(legacyOnly(watchLegacyConfig))

	if r.Sandbox.Enabled.Value != setupdefaults.TriTrue || r.Sandbox.Enabled.Source != setupdefaults.SourceExisting {
		t.Fatalf("sandbox.enabled = %+v, want true from existing", r.Sandbox.Enabled)
	}
	// The retired keys (ticketSystem, claudeMdLocation, ...) are unknown to the
	// current schema and are preserved, so they must not block apply.
	requireNotBlocked(t, r)
	for _, d := range r.Diagnostics {
		if d.Blocking {
			t.Errorf("legacy key %q produced a blocking diagnostic", d.Key)
		}
	}
	// Reading the legacy file must not change anything else.
	if r.Mode.Value != setupdefaults.ModePROnly || r.Sandbox.Launch.Value != true {
		t.Errorf("a legacy file changed unrelated settings: mode=%s launch=%v", r.Mode.Value, r.Sandbox.Launch.Value)
	}
}

func TestMapLegacy_ThreeStates(t *testing.T) {
	cases := []struct {
		name string
		doc  string
		want setupdefaults.Tri
	}{
		{"true", `{"sandboxEnabled":true}`, setupdefaults.TriTrue},
		{"false is an explicit denial", `{"sandboxEnabled":false}`, setupdefaults.TriFalse},
		{"absent", `{}`, setupdefaults.TriAbsent},
		{"canonical true", `{"sandbox":{"enabled":true}}`, setupdefaults.TriTrue},
		{"canonical false", `{"sandbox":{"enabled":false}}`, setupdefaults.TriFalse},
		{"sandbox block without enabled", `{"sandbox":{"dind":true}}`, setupdefaults.TriAbsent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, diags := setupdefaults.MapLegacy(decode(t, tc.doc))
			if got != tc.want {
				t.Errorf("MapLegacy = %q, want %q", got, tc.want)
			}
			if len(diags) != 0 {
				t.Errorf("unexpected diagnostics %+v", diags)
			}
		})
	}
}

func TestLegacyFalseIsAnExplicitDenialNotAnOmission(t *testing.T) {
	denied := resolve(legacyOnly(`{"sandboxEnabled":false}`))
	omitted := resolve(legacyOnly(`{}`))
	if denied.Sandbox.Enabled.Value != setupdefaults.TriFalse || denied.Sandbox.Enabled.Source != setupdefaults.SourceExisting {
		t.Fatalf("legacy false = %+v, want an existing explicit false", denied.Sandbox.Enabled)
	}
	if omitted.Sandbox.Enabled.Value != setupdefaults.TriAbsent || omitted.Sandbox.Enabled.Source != setupdefaults.SourceDefault {
		t.Fatalf("omitted = %+v, want absent from default", omitted.Sandbox.Enabled)
	}
}

func TestReverseLegacy_RoundTripsAllThreeStates(t *testing.T) {
	for _, doc := range []string{`{"sandboxEnabled":true}`, `{"sandboxEnabled":false}`, `{}`} {
		t.Run(doc, func(t *testing.T) {
			state, diags := setupdefaults.MapLegacy(decode(t, doc))
			if len(diags) != 0 {
				t.Fatalf("unexpected diagnostics %+v", diags)
			}
			raw, ok := setupdefaults.ReverseLegacy(state)

			back := map[string]json.RawMessage{}
			if ok {
				back["sandboxEnabled"] = raw
			}
			if want := decode(t, doc); !reflect.DeepEqual(back, want) {
				t.Fatalf("reverse(map(%s)) = %v, want %v", doc, back, want)
			}
		})
	}

	if raw, ok := setupdefaults.ReverseLegacy(setupdefaults.TriTrue); !ok || string(raw) != "true" {
		t.Errorf("ReverseLegacy(true) = %q, %v", raw, ok)
	}
	if raw, ok := setupdefaults.ReverseLegacy(setupdefaults.TriFalse); !ok || string(raw) != "false" {
		t.Errorf("ReverseLegacy(false) = %q, %v", raw, ok)
	}
	if raw, ok := setupdefaults.ReverseLegacy(setupdefaults.TriAbsent); ok || raw != nil {
		t.Errorf("ReverseLegacy(absent) = %q, %v, want the alias omitted", raw, ok)
	}
}

func TestLegacyAliasAndCanonicalKeyTogether(t *testing.T) {
	t.Run("equal values are redundant", func(t *testing.T) {
		r := resolve(legacyOnly(`{"sandboxEnabled":true,"sandbox":{"enabled":true}}`))
		d, ok := find(r, setupdefaults.DiagLegacyRedundant, "sandboxEnabled")
		if !ok || d.Blocking || d.Scope != setupdefaults.ScopeRepo {
			t.Fatalf("want a non-blocking repo legacy-redundant, got %+v", r.Diagnostics)
		}
		requireSetting(t, "sandbox.enabled", r.Sandbox.Enabled, setupdefaults.TriTrue, setupdefaults.SourceExisting)
		requireNotBlocked(t, r)
	})
	t.Run("different values: the canonical key wins", func(t *testing.T) {
		r := resolve(legacyOnly(`{"sandboxEnabled":true,"sandbox":{"enabled":false}}`))
		d, ok := find(r, setupdefaults.DiagLegacyConflict, "sandboxEnabled")
		if !ok || d.Blocking {
			t.Fatalf("want a non-blocking legacy-conflict, got %+v", r.Diagnostics)
		}
		requireSetting(t, "sandbox.enabled", r.Sandbox.Enabled, setupdefaults.TriFalse, setupdefaults.SourceExisting)
		requireNotBlocked(t, r)
	})
	t.Run("MapLegacy reports the same", func(t *testing.T) {
		got, diags := setupdefaults.MapLegacy(decode(t, `{"sandboxEnabled":false,"sandbox":{"enabled":true}}`))
		if got != setupdefaults.TriTrue || len(diags) != 1 || diags[0].Code != setupdefaults.DiagLegacyConflict || diags[0].Blocking {
			t.Fatalf("MapLegacy = %q, %+v", got, diags)
		}
	})
}

func TestLegacyMalformedValuesBlockAndLeaveItAbsent(t *testing.T) {
	cases := map[string]struct {
		doc string
		key string
	}{
		"string alias":              {`{"sandboxEnabled":"true"}`, "sandboxEnabled"},
		"number alias":              {`{"sandboxEnabled":1}`, "sandboxEnabled"},
		"null alias":                {`{"sandboxEnabled":null}`, "sandboxEnabled"},
		"object alias":              {`{"sandboxEnabled":{}}`, "sandboxEnabled"},
		"case-variant alias":        {`{"SandboxEnabled":true}`, "sandboxEnabled"},
		"string canonical":          {`{"sandbox":{"enabled":"true"}}`, "sandbox.enabled"},
		"null canonical":            {`{"sandbox":{"enabled":null}}`, "sandbox.enabled"},
		"case-variant canon.":       {`{"sandbox":{"Enabled":true}}`, "sandbox.enabled"},
		"bad alias, good canonical": {`{"sandboxEnabled":"x","sandbox":{"enabled":true}}`, "sandboxEnabled"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := resolve(legacyOnly(tc.doc))
			requireBlocking(t, r, setupdefaults.DiagMalformed, tc.key)
			// Only the malformed key is lost: a bad alias never turns the
			// sandbox on or off on its own.
			if name != "bad alias, good canonical" && r.Sandbox.Enabled.Value != setupdefaults.TriAbsent {
				t.Errorf("sandbox.enabled = %q, want absent", r.Sandbox.Enabled.Value)
			}

			state, diags := setupdefaults.MapLegacy(decode(t, tc.doc))
			if name != "bad alias, good canonical" && state != setupdefaults.TriAbsent {
				t.Errorf("MapLegacy = %q, want absent", state)
			}
			found := false
			for _, d := range diags {
				found = found || (d.Code == setupdefaults.DiagMalformed && d.Key == tc.key && d.Blocking)
			}
			if !found {
				t.Errorf("MapLegacy diagnostics %+v lack a blocking malformed %q", diags, tc.key)
			}
		})
	}
}

func TestLegacyFileInvalidJSONBlocks(t *testing.T) {
	for name, doc := range map[string]string{"invalid": `{"sandboxEnabled":`, "array": `[true]`, "null": `null`} {
		t.Run(name, func(t *testing.T) {
			r := resolve(legacyOnly(doc))
			requireBlocking(t, r, setupdefaults.DiagMalformed, "legacyRepo")
		})
	}
}

func TestRepoConfigWinsOverTheLegacyFile(t *testing.T) {
	// .claude/config.json is only a fallback for a repository with no
	// .cenci/config.json.
	in := fresh()
	in.RepoLegacy = b(`{"sandboxEnabled":true}`)

	in.Repo = b(`{}`)
	requireSetting(t, "sandbox.enabled", resolve(in).Sandbox.Enabled, setupdefaults.TriAbsent, setupdefaults.SourceDefault)

	in.Repo = b(`{"sandbox":{"enabled":false}}`)
	r := resolve(in)
	requireSetting(t, "sandbox.enabled", r.Sandbox.Enabled, setupdefaults.TriFalse, setupdefaults.SourceExisting)
	if len(r.Diagnostics) != 0 {
		t.Errorf("the ignored legacy file must report nothing, got %+v", r.Diagnostics)
	}

	in.Repo = nil
	requireSetting(t, "sandbox.enabled", resolve(in).Sandbox.Enabled, setupdefaults.TriTrue, setupdefaults.SourceExisting)
}

func TestLegacyResolutionRepeatsIdentically(t *testing.T) {
	in := legacyOnly(watchLegacyConfig)
	first, second := resolve(in), resolve(in)
	requirePopulated(t, first)
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("two resolutions differ:\n%+v\n%+v", first, second)
	}
	j1, _ := json.Marshal(first)
	j2, _ := json.Marshal(second)
	if string(j1) != string(j2) {
		t.Fatalf("two resolutions marshal differently:\n%s\n%s", j1, j2)
	}
}

// -- Conflicting repository and host scopes ----------------------------------------

func TestHostOwnedKeysInTheRepositoryConfigNeverTakeEffect(t *testing.T) {
	cases := []struct {
		name  string
		repo  string
		key   string
		check func(*testing.T, setupdefaults.Resolution)
	}{
		{"fleet automerge", `{"automerge":{"enabled":true,"maxSize":"S"}}`, "automerge.enabled", func(t *testing.T, r setupdefaults.Resolution) {
			requireSetting(t, "automerge", r.Automerge, false, setupdefaults.SourceDefault)
		}},
		{"dispatch block", `{"dispatch":{"loopEnabled":true,"planRefined":true}}`, "dispatch", func(t *testing.T, r setupdefaults.Resolution) {
			requireSetting(t, "loop", r.Activation.Loop, false, setupdefaults.SourceDefault)
			requireSetting(t, "unattended writes", r.Grants.UnattendedWrites, false, setupdefaults.SourceDefault)
		}},
		{"attended planning", `{"planning":{"attended":true,"autonomy":"lean"}}`, "planning.attended", nil},
		{"remote control", `{"remoteControl":{"refine":true}}`, "remoteControl", nil},
		{"host default agent", `{"defaultAgent":"codex"}`, "defaultAgent", func(t *testing.T, r setupdefaults.Resolution) {
			requireSetting(t, "agent", r.Agent, setupdefaults.AgentClaude, setupdefaults.SourceDefault)
		}},
		{"forwarded environment", `{"sandboxEnv":{"forward":["TOKEN"]}}`, "sandboxEnv", func(t *testing.T, r setupdefaults.Resolution) {
			requireSetting(t, "shared credentials", r.Grants.SharedCredentials, false, setupdefaults.SourceDefault)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := fresh()
			in.Repo = b(tc.repo)
			r := resolve(in)
			d, ok := find(r, setupdefaults.DiagScopeConflict, tc.key)
			if !ok || d.Blocking || d.Scope != setupdefaults.ScopeRepo {
				t.Fatalf("want a non-blocking repo scope-conflict for %q, got %+v", tc.key, r.Diagnostics)
			}
			requireNotBlocked(t, r)
			if tc.check != nil {
				tc.check(t, r)
			}
		})
	}
}

func TestRepositoryOwnedKeysInTheHostConfigNeverTakeEffect(t *testing.T) {
	in := fresh()
	in.Host = b(`{"gateCommand":"rm -rf /","stack":{"backend":"go"},"sandbox":{"azure":true,"dind":true}}`)
	r := resolve(in)
	for _, key := range []string{"gateCommand", "stack"} {
		d, ok := find(r, setupdefaults.DiagScopeConflict, key)
		if !ok || d.Blocking || d.Scope != setupdefaults.ScopeHost {
			t.Errorf("want a non-blocking host scope-conflict for %q, got %+v", key, r.Diagnostics)
		}
	}
	if r.Gates.Source != setupdefaults.SourceDetected || !reflect.DeepEqual(r.Gates.Value, detectedGates) {
		t.Errorf("a gate in the host config must not replace the detected gates, got %+v", r.Gates)
	}
	// The host `sandbox` key is a boolean, so an object there is not the
	// repository's block and must not grant anything.
	if r.Grants.CloudAccess.Value || r.Grants.PrivilegedContainers.Value {
		t.Errorf("a sandbox object in the host config must not grant: %+v", r.Grants)
	}
	requireBlocking(t, r, setupdefaults.DiagMalformed, "sandbox")
}

func TestKeysInTheirOwnScopeProduceNoDiagnostics(t *testing.T) {
	in := fresh()
	in.Repo = b(`{
		"sandbox": {"enabled": true, "plugins": ["cenci"]},
		"planning": {"autonomy": "lean"},
		"refinement": {"autonomy": "lean"},
		"automerge": {"maxSize": "S", "protectedPaths": ["watch/internal/"]},
		"gateCommand": "make gate"
	}`)
	in.Host = b(`{
		"sandbox": true,
		"planning": {"attended": false},
		"automerge": {"enabled": false},
		"defaultAgent": "claude",
		"remoteControl": {"refine": false},
		"dispatch": {"loopEnabled": false, "planRefined": false}
	}`)
	if r := resolve(in); len(r.Diagnostics) != 0 {
		t.Fatalf("keys in their owning scope must not be diagnosed, got %+v", r.Diagnostics)
	}
}

func TestTheScopeTableMatchesTheInventory(t *testing.T) {
	// docs/configuration-defaults.md: Repository keys are read from
	// .cenci/config.json, Host keys only from the host config.json.
	want := map[string]setupdefaults.Scope{
		"sandbox.enabled": setupdefaults.ScopeRepo, "sandbox.dind": setupdefaults.ScopeRepo,
		"sandbox.azure": setupdefaults.ScopeRepo, "sandbox.plugins": setupdefaults.ScopeRepo,
		"gateCommand": setupdefaults.ScopeRepo, "refinement.automerge": setupdefaults.ScopeRepo,
		"refinement.confirmBeforeApply": setupdefaults.ScopeRepo,
		"dispatch.repos[].mode":         setupdefaults.ScopeHost, "dispatch.concurrencyCap": setupdefaults.ScopeHost,
		"dispatch.loopEnabled": setupdefaults.ScopeHost, "dispatch.planRefined": setupdefaults.ScopeHost,
		"automerge.enabled": setupdefaults.ScopeHost, "sandboxEnv.forward": setupdefaults.ScopeHost,
		"defaultAgent": setupdefaults.ScopeHost, "dispatch.defaultAgent": setupdefaults.ScopeHost,
		"planning.attended": setupdefaults.ScopeHost,
	}
	for key, scope := range want {
		if row := tableRow(t, key); row.Scope != scope {
			t.Errorf("%s scope = %s, want %s", key, row.Scope, scope)
		}
	}
}
