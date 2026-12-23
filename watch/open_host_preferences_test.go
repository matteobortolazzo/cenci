package main_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// hostPreferencesFixture wires the production image helper into the runtime
// shim for one agent. Every scenario builds its own, so each gets a private
// sandbox home, host source and policy.
type hostPreferencesFixture struct {
	addDirOpenFixture
	t                                  *testing.T
	agent, python, helper, sandboxHome string
	source, policy, config, container  string
}

// The runtime shim invokes the production image helper against a test home
// and starts a stand-in client that reads its native config. TEST_HELPER_MODE
// swaps the helper for a failure, a bad report or an incomplete report.
func newHostPreferencesFixture(t *testing.T, agent string) hostPreferencesFixture {
	t.Helper()
	python := os.Getenv("CENCI_TEST_PYTHON")
	if python == "" {
		python = "/usr/bin/python3"
	}
	if err := exec.Command(python, "-I", "-c", "import tomlkit, tomllib").Run(); err != nil {
		if os.Getenv("CI") == "true" {
			t.Fatal("requires python3 with tomlkit and tomllib")
		}
		t.Skip("requires python3 with tomlkit and tomllib")
	}
	helper, err := filepath.Abs("../sandbox/lib/host-preferences.py")
	if err != nil {
		t.Fatal(err)
	}
	f := newAddDirOpenFixture(t)
	name := "settings.json"
	if agent == "codex" {
		name = "config.toml"
	}
	h := hostPreferencesFixture{
		addDirOpenFixture: f, t: t, agent: agent, python: python, helper: helper,
		sandboxHome: t.TempDir(),
		source:      filepath.Join(mkdirAll(t, f.home, "."+agent), name),
		policy:      filepath.Join(mkdirAll(t, f.home, ".config", "cenci"), "config.json"),
		container:   strings.Replace(f.container, "claude-", agent+"-", 1),
	}
	h.config = filepath.Join(mkdirAll(t, h.sandboxHome, "."+agent), name)
	h.write(h.policy, fmt.Sprintf(`{"sandboxHostProfiles":{%q:{"repositories":[%q],"preferences":{"source":%q}}}}`, agent, f.repo, h.source))
	for _, runtime := range []string{"docker", "podman"} {
		path := filepath.Join(f.fakeDir, runtime)
		if err := os.Rename(path, path+".original"); err != nil {
			t.Fatal(err)
		}
		shim := `#!/bin/sh
case "$*" in
  *'/usr/local/bin/lib/host-preferences.py'*)
     case "$TEST_HELPER_MODE" in
       fail) exit 3 ;;
       badjson) echo not-json; exit 0 ;;
       incomplete) echo '{"imported":[],"overridden":[]}'; exit 0 ;;
     esac
     exec "$TEST_PYTHON" -I "$TEST_HELPER" "$TEST_AGENT" "$TEST_VOLUME" apply ;;
  'exec -it '*)
     exec "$TEST_PYTHON" -I -c 'import json,sys,tomllib,pathlib; f=pathlib.Path(sys.argv[1]); d=json.loads(f.read_text()) if f.suffix==".json" else tomllib.loads(f.read_text());print("model read by client",d.get("model","absent"))' "$TEST_CONFIG" ;;
esac
exec "$0.original" "$@"
`
		if err := os.WriteFile(path, []byte(shim), 0700); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

func (h hostPreferencesFixture) write(path, data string) {
	h.t.Helper()
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		h.t.Fatal(err)
	}
}

// writeModel writes a native config holding only the model: JSON for Claude,
// TOML for Codex.
func (h hostPreferencesFixture) writeModel(path, model string) {
	h.t.Helper()
	if h.agent == "claude" {
		data, _ := json.Marshal(map[string]string{"model": model})
		h.write(path, string(data))
		return
	}
	h.write(path, fmt.Sprintf("model=%q\n", model))
}

// open runs cenci open fresh, or against the running container, with the
// optional extra environment (such as TEST_HELPER_MODE=fail).
func (h hostPreferencesFixture) open(running bool, extra ...string) openRun {
	h.t.Helper()
	env := h.env
	if running {
		env = h.runningEnvNamed(h.container)
	}
	env = append(env, "TEST_PYTHON="+h.python, "TEST_HELPER="+h.helper, "TEST_VOLUME="+h.sandboxHome, "TEST_AGENT="+h.agent,
		"FAKE_AGENT_MOUNTS=cenci-agent-cli-"+h.agent+"|/opt/cenci-agent|false\n", "TEST_CONFIG="+h.config)
	return runCenci(h.t, append(env, extra...), h.repo, "open", "--agent", h.agent)
}

// optOut writes the repository's own opt-out of host profiles.
func (h hostPreferencesFixture) optOut() {
	h.t.Helper()
	h.write(filepath.Join(mkdirAll(h.t, h.repo, ".cenci"), "config.json"), `{"sandbox":{"hostProfile":false}}`)
}

func (h hostPreferencesFixture) expectOpen(r openRun, phase, stdout string) {
	h.t.Helper()
	if r.exitCode != 0 || !strings.Contains(r.stdout, stdout) {
		h.t.Fatalf("%s: exit %d, stdout=%s stderr=%s", phase, r.exitCode, r.stdout, r.stderr)
	}
}

func TestOpenAppliesHostPreferencesBeforeStartingClient(t *testing.T) {
	for _, agent := range []string{"claude", "codex"} {
		t.Run(agent, func(t *testing.T) {
			h := newHostPreferencesFixture(t, agent)
			for _, phase := range []string{"fresh", "attach", "disabled"} {
				model := "model-" + phase
				h.writeModel(h.source, model)
				if phase == "disabled" {
					h.write(h.policy, "{}")
					model = "absent"
				}
				h.expectOpen(h.open(phase != "fresh"), phase, "model read by client "+model)
			}
		})
	}
}

// A helper that fails, or whose report cannot be trusted, must stop the open
// before the client starts, on a fresh start and on an attach, and never echo
// the host value.
func TestOpenStopsOnHostPreferencesHelperFailure(t *testing.T) {
	const canary = "model-host-canary"
	for _, agent := range []string{"claude", "codex"} {
		t.Run(agent, func(t *testing.T) {
			h := newHostPreferencesFixture(t, agent)
			h.writeModel(h.source, canary)
			for _, c := range []struct{ mode, want string }{
				{"fail", "cannot apply " + agent + " sandbox preferences"},
				{"badjson", "could not verify that " + agent + " sandbox preferences were applied"},
				{"incomplete", "incomplete " + agent + " sandbox preference report"},
			} {
				for _, running := range []bool{false, true} {
					r := h.open(running, "TEST_HELPER_MODE="+c.mode)
					if r.exitCode == 0 || strings.Contains(r.stdout, "model read by client") ||
						!strings.Contains(r.stderr, c.want) || strings.Contains(r.stderr, canary) {
						t.Fatalf("%s running=%v: exit %d, stdout=%s stderr=%s", c.mode, running, r.exitCode, r.stdout, r.stderr)
					}
				}
			}
		})
	}
}

// Skipped keys are named without their values, and a sandbox-local value wins
// over a changed host value with a note.
func TestOpenReportsHostPreferencesNotes(t *testing.T) {
	for _, agent := range []string{"claude", "codex"} {
		t.Run(agent, func(t *testing.T) {
			h := newHostPreferencesFixture(t, agent)
			if agent == "claude" {
				h.write(h.source, `{"model":"model-fresh","fixtureUnknownKey":"fixture-unknown-canary"}`)
			} else {
				h.write(h.source, "model=\"model-fresh\"\nfixtureUnknownKey=\"fixture-unknown-canary\"\n")
			}
			r := h.open(false)
			h.expectOpen(r, "skipped key", "model read by client model-fresh")
			if !strings.Contains(r.stderr, "Skipped unsupported host preferences in "+h.source+": fixtureUnknownKey") ||
				strings.Contains(r.stderr, "fixture-unknown-canary") {
				t.Fatalf("skipped-key note: stderr=%s", r.stderr)
			}
			h.writeModel(h.config, "model-local")
			h.writeModel(h.source, "model-host-two")
			r = h.open(true)
			h.expectOpen(r, "local override", "model read by client model-local")
			if !strings.Contains(r.stderr, "Sandbox-local preferences take precedence for model") {
				t.Fatalf("local-override note: stderr=%s", r.stderr)
			}
		})
	}
}

// The launcher never reads the repo's own agent config: the project file stays
// byte-identical and only the host value reaches the sandbox-home config.
func TestOpenLeavesProjectConfigWithHostPreferences(t *testing.T) {
	for _, agent := range []string{"claude", "codex"} {
		t.Run(agent, func(t *testing.T) {
			h := newHostPreferencesFixture(t, agent)
			h.writeModel(h.source, "model-host")
			dir, name := ".claude", "settings.json"
			if agent == "codex" {
				dir, name = ".codex", "config.toml"
			}
			project := filepath.Join(mkdirAll(t, h.repo, dir), name)
			h.writeModel(project, "model-project")
			before, err := os.ReadFile(project)
			if err != nil {
				t.Fatal(err)
			}
			h.expectOpen(h.open(false), "open", "model read by client model-host")
			after, err := os.ReadFile(project)
			if err != nil || string(after) != string(before) {
				t.Fatalf("project config changed: err=%v before=%q after=%q", err, before, after)
			}
			got, err := os.ReadFile(h.config)
			if err != nil || !strings.Contains(string(got), "model-host") || strings.Contains(string(got), "model-project") {
				t.Fatalf("sandbox-home config: err=%v %q", err, got)
			}
		})
	}
}

// A repository opt-out, with the host policy still granting preferences,
// removes unchanged imports and keeps sandbox-local overrides.
func TestOpenRepoOptOutCleansHostPreferences(t *testing.T) {
	for _, agent := range []string{"claude", "codex"} {
		t.Run(agent+"/after-import", func(t *testing.T) {
			h := newHostPreferencesFixture(t, agent)
			h.writeModel(h.source, "model-fresh")
			h.expectOpen(h.open(false), "import", "model read by client model-fresh")
			h.optOut()
			h.expectOpen(h.open(true), "opt-out", "model read by client absent")
		})
		t.Run(agent+"/after-local-override", func(t *testing.T) {
			h := newHostPreferencesFixture(t, agent)
			h.writeModel(h.source, "model-fresh")
			h.expectOpen(h.open(false), "import", "model read by client model-fresh")
			h.writeModel(h.config, "model-local")
			h.optOut()
			h.expectOpen(h.open(true), "opt-out", "model read by client model-local")
		})
		t.Run(agent+"/fresh-home", func(t *testing.T) {
			h := newHostPreferencesFixture(t, agent)
			h.writeModel(h.source, "model-fresh")
			// Nothing was ever imported, so the stand-in client needs a native
			// config to read; the helper has no ledger and must write nothing.
			if agent == "claude" {
				h.write(h.config, "{}")
			} else {
				h.write(h.config, "")
			}
			h.optOut()
			h.expectOpen(h.open(false), "opt-out", "model read by client absent")
		})
	}
}
