package run

import (
	"errors"
	"strings"
	"testing"
)

func TestRequireTrackedRepoRejectsBeforeLaunch(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*testing.T, *Opts)
	}{
		{"wrong repository", func(_ *testing.T, o *Opts) { o.RequireTrackedRepo = "other/widgets" }},
		{"missing origin", func(t *testing.T, o *Opts) { o.Dir = rcRepo(t, "repo", "") }},
		{"custom sandbox", func(t *testing.T, o *Opts) {
			o.ConfigPath = writeConfigFile(t, `{"agents":{"claude":{"sandboxCommand":"cenci open --extra"}}}`)
		}},
		{"claude prompt changes workflow", func(t *testing.T, o *Opts) {
			o.ConfigPath = writeConfigFile(t, `{"agents":{"claude":{"workflows":{"refine":{"args":["--","/cenci:implement {ticket}"]}}}}}`)
		}},
		{"codex sandbox changes workflow", func(t *testing.T, o *Opts) {
			o.Agent, o.Workflow = "codex", "implement"
			o.ConfigPath = writeConfigFile(t, `{"agents":{"codex":{"workflows":{"implement":{"sandboxArgs":["--agent","codex","--","$cenci:refine {ticket}"]}}}}}`)
		}},
		{"custom container", func(t *testing.T, o *Opts) {
			o.ConfigPath = writeConfigFile(t, `{"agents":{"claude":{"workflows":{"refine":{"sandboxArgs":["--name","different","--","/cenci:refine {ticket}"]}}}}}`)
		}},
		{"host launch", func(_ *testing.T, o *Opts) { o.Sandbox, o.SandboxSet = false, true }},
		{"untracked ticket", func(_ *testing.T, o *Opts) { o.Ticket = "tidy up" }},
		{"other backend", func(_ *testing.T, o *Opts) { o.Backend = "tmux" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
			h.ordinary = true
			for _, dry := range []bool{false, true} {
				res, err := h.run(func(o *Opts) {
					o.RequireTrackedRepo, o.DryRun = "acme/widgets", dry
					tc.set(t, o)
				})
				if err == nil || errors.Is(err, ErrWindowSpawned) || !strings.Contains(err.Error(), "tracked") || res.Tracked {
					t.Fatalf("dry run %v: expected tracking refusal, got %v", dry, err)
				}
			}
			if len(h.calls()) != 0 || len(h.ctrl.windows) != 0 || len(h.issued) != 0 {
				t.Fatal("a refused run reached a launcher or reserved a launch ID")
			}
			h.requireNoRecordFile()
		})
	}
}

func TestRequireTrackedRepoMatchesOriginCaseInsensitively(t *testing.T) {
	h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
	h.ordinary = true
	res, err := h.run(func(o *Opts) {
		o.Workflow, o.RequireTrackedRepo = "implement", "Acme/Widgets"
	})
	if err != nil || !res.Tracked || res.State != StateLaunched || !strings.EqualFold(res.Repo, "acme/widgets") ||
		res.Terminal.Address != "t1a2" || res.LaunchID != rcLaunchID1 || h.runCalls() != 1 {
		t.Fatalf("wanted one tracked launch, got state %s, tracked %t, calls %d, err %v", res.State, res.Tracked, h.runCalls(), err)
	}
}

func TestRequireTrackedRepoUsesBuiltinSandboxWithWorkerModel(t *testing.T) {
	h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
	h.ordinary = true
	res, err := h.run(func(o *Opts) {
		o.Agent, o.Workflow, o.Ticket, o.RequireTrackedRepo = "codex", "implement", "42", "acme/widgets"
		o.ConfigPath = writeConfigFile(t, `{"agents":{"codex":{"command":"local-only","model":"worker-model","workflows":{"implement":{"args":["local only"]}}}}}`)
	})
	if err != nil || !res.Tracked || res.State != StateLaunched || h.runCalls() != 1 {
		t.Fatalf("expected one tracked launch, got state %s, tracked %t, calls %d, err %v", res.State, res.Tracked, h.runCalls(), err)
	}
	if args := strings.Join(h.runArgvs()[0], "\n"); !strings.Contains(args, "\nopen\n--model\nworker-model\n--agent\ncodex\n--\n$cenci:implement 42\n") {
		t.Fatalf("wrong worker command: %s", args)
	}
}
