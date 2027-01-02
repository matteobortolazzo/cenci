package run

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// -- ticket #1087: dispatch-launched sessions pin CENCI_ATTENDED=0 ---------
//
// #1086's fleet gate already stops dispatch from starting a planning session
// while planning.attended is on. This is the defense-in-depth layer for a flag
// toggled mid-flight: a dispatched session must never be able to route into an
// interactive AskUserQuestion inside a detached tmux window, where it would
// wait forever with the ticket stuck on Working. Opts.Unattended pins the
// variable in the spawned window's own environment, which covers BOTH runtimes
// — the sandbox launcher honors the pinned value over the host config
// (assembleExecEnv, watch/internal/sandbox/launcher), and a --no-sandbox
// session's skill reads the same variable directly.

// spawnedCommand runs opts through Run with a stub controller and returns the
// single shell command handed to tmux.
func spawnedCommand(t *testing.T, opts Opts) string {
	t.Helper()
	m := &mockCtrl{session: "work"}
	if err := Run(opts, m); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(m.windows) != 1 {
		t.Fatalf("expected 1 NewWindow, got %d", len(m.windows))
	}
	return m.windows[0].cmd
}

func TestRunHostPickupPinsOriginAgainstInheritedTmuxEnvironment(t *testing.T) {
	dir := t.TempDir()
	record := "#!/bin/sh\nprintf '%s|%s|%s' \"$CENCI_ATTENDED\" \"$CENCI_ATTENDED_ORIGIN\" \"$1\"\n"
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte(record), 0o755); err != nil {
		t.Fatal(err)
	}
	opts := noConfigOpts(t)
	opts.Agent, opts.Workflow, opts.Ticket = "codex", "implement", ".plans/42-task.md"
	opts.Unattended, opts.SandboxSet, opts.Sandbox = true, true, false
	var calls []probeCall
	opts.ProbeAdapter = recordingProbe(nil, &calls)
	cmd := exec.Command("/bin/sh", "-c", spawnedCommand(t, opts))
	cmd.Env = []string{"PATH=" + dir, "CENCI_ATTENDED=1", "CENCI_ATTENDED_ORIGIN=host-config"}
	got, err := cmd.CombinedOutput()
	if err != nil || string(got) != "0|pinned|$cenci:implement .plans/42-task.md" {
		t.Fatalf("host pickup = %q, err = %v", got, err)
	}
}

// TestRunUnattendedPinsAttendedZero covers the AC that a session launched by
// `cenci dispatch` carries CENCI_ATTENDED=0.
func TestRunUnattendedPinsAttendedZero(t *testing.T) {
	opts := noConfigOpts(t)
	opts.Workflow, opts.Ticket, opts.Unattended = "implement", "40", true

	cmd := spawnedCommand(t, opts)
	if !strings.Contains(cmd, "CENCI_ATTENDED=0 ") {
		t.Errorf("unattended spawn command does not pin CENCI_ATTENDED=0; got: %s", cmd)
	}
	if strings.Contains(cmd, "CENCI_ATTENDED=1") {
		t.Errorf("unattended spawn command must never pin CENCI_ATTENDED=1; got: %s", cmd)
	}
}

// TestRunAttendedPinIsUnattendedOnly pins the negative: the interactive
// `cenci run` path without `--unattended` and without Remote Control leaves
// CENCI_ATTENDED entirely unset, preserving the absent third state a host run must
// keep for #1088's resolution order (absent means "no launcher resolved this; read
// the host config"). The one launch that pins CENCI_ATTENDED=1 is a Remote Control
// implement launch (#1704, tested below).
func TestRunAttendedPinIsUnattendedOnly(t *testing.T) {
	opts := noConfigOpts(t)
	opts.Workflow, opts.Ticket = "implement", "40"

	cmd := spawnedCommand(t, opts)
	if strings.Contains(cmd, "CENCI_ATTENDED") {
		t.Errorf("interactive spawn command must not set CENCI_ATTENDED at all; got: %s", cmd)
	}
}

// TestRunUnattendedPinFollowsDirPrefix pins the ordering against Opts.Dir: the
// env assignment must sit between the `cd <dir> &&` prefix and the agent argv,
// never before the cd (where it would be a no-op assignment consumed by the
// shell's own `cd` builtin invocation instead of the agent's).
func TestRunUnattendedPinFollowsDirPrefix(t *testing.T) {
	opts := noConfigOpts(t)
	opts.Workflow, opts.Ticket, opts.Unattended = "implement", "40", true
	opts.Dir = "/tmp/repo"

	cmd := spawnedCommand(t, opts)
	prefix := "cd /tmp/repo && CENCI_ATTENDED=0 "
	if !strings.HasPrefix(cmd, prefix) {
		t.Errorf("unattended spawn command with Dir set = %q, want prefix %q", cmd, prefix)
	}
}

// TestRunUnattendedPinAppearsInDryRun pins that `--dry-run` previews the same
// command a real spawn would run: a preview that hid the pin would let an
// operator verify the wrong thing.
func TestRunUnattendedPinAppearsInDryRun(t *testing.T) {
	var out strings.Builder
	opts := noConfigOpts(t)
	opts.Workflow, opts.Ticket, opts.Unattended = "implement", "40", true
	opts.DryRun, opts.Out = true, &out

	if err := Run(opts, &mockCtrl{session: "work"}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(out.String(), "CENCI_ATTENDED=0 ") {
		t.Errorf("dry-run output does not preview the CENCI_ATTENDED=0 pin; got:\n%s", out.String())
	}
}

// -- ticket #1630: pane-mode stop questions ride next to the attended pin ----
//
// A `pane` repo's dispatched Claude session carries CENCI_STOP_QUESTIONS=pane
// in its window environment, but only ever as an addition to the unchanged
// CENCI_ATTENDED=0 pin: pane mode is never a human, so no launch may carry the
// new variable without the pin (P17).

// TestRunStopQuestionsPaneFollowsAttendedPinAndDirPrefix pins the exact prefix
// shape: cd, then the unchanged attended pin, then the pane marker, then argv.
func TestRunStopQuestionsPaneFollowsAttendedPinAndDirPrefix(t *testing.T) {
	opts := noConfigOpts(t)
	opts.Workflow, opts.Ticket, opts.Unattended = "implement", "40", true
	opts.StopQuestionsPane = true
	opts.Dir = "/tmp/repo"

	cmd := spawnedCommand(t, opts)
	prefix := "cd /tmp/repo && CENCI_ATTENDED=0 CENCI_STOP_QUESTIONS=pane "
	if !strings.HasPrefix(cmd, prefix) {
		t.Errorf("pane spawn command = %q, want prefix %q", cmd, prefix)
	}
	if strings.Contains(cmd, "CENCI_ATTENDED=1") {
		t.Errorf("pane spawn command must never pin CENCI_ATTENDED=1; got: %s", cmd)
	}
}

// TestRunStopQuestionsPaneWithoutUnattendedEmitsNeitherVar pins P17 at the
// launch layer: pane mode applies only inside the unattended pin, so a launch
// that is not unattended carries neither variable.
func TestRunStopQuestionsPaneWithoutUnattendedEmitsNeitherVar(t *testing.T) {
	opts := noConfigOpts(t)
	opts.Workflow, opts.Ticket = "implement", "40"
	opts.StopQuestionsPane = true

	cmd := spawnedCommand(t, opts)
	for _, name := range []string{"CENCI_STOP_QUESTIONS", "CENCI_ATTENDED"} {
		if strings.Contains(cmd, name) {
			t.Errorf("pane launch without Unattended must not set %s; got: %s", name, cmd)
		}
	}
}

// TestRunUnattendedWithoutPaneCarriesNoStopQuestions pins the default: an
// unattended launch that did not opt in to pane mode keeps today's command.
func TestRunUnattendedWithoutPaneCarriesNoStopQuestions(t *testing.T) {
	opts := noConfigOpts(t)
	opts.Workflow, opts.Ticket, opts.Unattended = "implement", "40", true

	cmd := spawnedCommand(t, opts)
	if strings.Contains(cmd, "CENCI_STOP_QUESTIONS") {
		t.Errorf("unattended launch without pane mode must not set CENCI_STOP_QUESTIONS; got: %s", cmd)
	}
	if !strings.HasPrefix(cmd, "CENCI_ATTENDED=0 ") {
		t.Errorf("unattended launch without pane mode = %q, want today's CENCI_ATTENDED=0 prefix", cmd)
	}
}

// TestRunStopQuestionsPaneAppearsInDryRun covers P18: the preview a
// `cenci run --dry-run` prints shows both variables together.
func TestRunStopQuestionsPaneAppearsInDryRun(t *testing.T) {
	var out strings.Builder
	opts := noConfigOpts(t)
	opts.Workflow, opts.Ticket, opts.Unattended = "implement", "40", true
	opts.StopQuestionsPane = true
	opts.DryRun, opts.Out = true, &out

	if err := Run(opts, &mockCtrl{session: "work"}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(out.String(), "CENCI_ATTENDED=0 CENCI_STOP_QUESTIONS=pane ") {
		t.Errorf("dry-run output does not preview CENCI_STOP_QUESTIONS=pane next to CENCI_ATTENDED=0; got:\n%s", out.String())
	}
}

// -- ticket #1704: a Remote Control implement launch pins CENCI_ATTENDED=1 --------
//
// The phone and the terminal share one attended conversation, so planning asks in
// the session and stops for plan review. Only that launch carries the pin: refine
// questions follow refinement.autonomy, and an implement launch without Remote
// Control leaves the variable unset.

// launchCommand returns the one shell command a run handed tmux (dry run: the
// printed `command:` line without its newline).
func launchCommand(t *testing.T, w *rcWorld, dryRun bool) string {
	t.Helper()
	if dryRun {
		line := dryRunLine(w.out.String(), "command: ")
		if line == "" {
			t.Fatalf("dry-run output = %q, want a command: line", w.out.String())
		}
		return strings.TrimPrefix(line, "command: ")
	}
	if len(w.ctrl.windows) != 1 {
		t.Fatalf("windows = %+v, want one launch", w.ctrl.windows)
	}
	return w.ctrl.windows[0].cmd
}

// P13: the tmux prefix sits on the agent argv, after the cd and the launch-ID
// assignment, exactly once, in a real launch and in the dry run.
func TestRunRemoteControlImplementPinsAttendedOnceAfterCdAndLaunchID(t *testing.T) {
	for _, mode := range runModes() {
		t.Run(mode.name, func(t *testing.T) {
			w := newRCWorld(t)

			if _, err := w.run(func(o *Opts) { o.Workflow, o.DryRun = "implement", mode.dryRun }); err != nil {
				t.Fatalf("Run: %v", err)
			}

			cmd := launchCommand(t, w, mode.dryRun)
			if n := strings.Count(cmd, "CENCI_ATTENDED"); n != 1 {
				t.Errorf("command = %q holds %d CENCI_ATTENDED, want exactly one", cmd, n)
			}
			want := "cd " + shellQuote(w.dir) + " && CENCI_ATTENDED=1 cenci open -- "
			if !mode.dryRun {
				want = "cd " + shellQuote(w.dir) + " && CENCI_RUN_LAUNCH_ID=" + rcLaunchID1 + " CENCI_ATTENDED=1 cenci open -- "
			}
			if !strings.HasPrefix(cmd, want) {
				t.Errorf("command = %q, want prefix %q", cmd, want)
			}
		})
	}
}

// P13: refine with Remote Control, and implement without it, carry no
// CENCI_ATTENDED, whether the request was a flag, the config, or none.
func TestRunAttendedPinIsOnlyForRemoteControlImplement(t *testing.T) {
	const bothKeys = `{"remoteControl":{"refine":true,"implement":true}}`
	for _, tc := range []struct {
		name  string
		build func(w *rcWorld) func(*Opts)
	}{
		{"refine with --remote-control", func(*rcWorld) func(*Opts) { return nil }},
		{"refine with the config key", func(w *rcWorld) func(*Opts) { return w.cenciRun(bothKeys, nil) }},
		{"implement without Remote Control", func(*rcWorld) func(*Opts) {
			return func(o *Opts) { o.Workflow, o.RemoteControl = "implement", false }
		}},
		{"implement with --no-remote-control and the key on", func(w *rcWorld) func(*Opts) {
			return w.cenciRun(bothKeys, func(o *Opts) { o.Workflow, o.NoRemoteControl = "implement", true })
		}},
	} {
		for _, mode := range runModes() {
			t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
				w := newRCWorld(t)
				build := tc.build(w)

				if _, err := w.run(func(o *Opts) {
					if build != nil {
						build(o)
					}
					o.DryRun = mode.dryRun
				}); err != nil {
					t.Fatalf("Run: %v", err)
				}

				if cmd := launchCommand(t, w, mode.dryRun); strings.Contains(cmd, "CENCI_ATTENDED") {
					t.Errorf("command = %q, want CENCI_ATTENDED left unset", cmd)
				}
			})
		}
	}
}

// P12/P32: `cenci run implement --unattended` with the key on is the plain
// unattended launch: one off line, CENCI_ATTENDED=0 and never the Remote Control pin.
func TestRunUnattendedImplementWithTheKeyOnKeepsAttendedZero(t *testing.T) {
	for _, mode := range runModes() {
		t.Run(mode.name, func(t *testing.T) {
			w := newRCWorld(t)

			if _, err := w.run(w.cenciRun(`{"remoteControl":{"implement":true}}`, func(o *Opts) {
				o.Workflow, o.Unattended, o.DryRun = "implement", true, mode.dryRun
			})); err != nil {
				t.Fatalf("Run: %v", err)
			}

			cmd := launchCommand(t, w, mode.dryRun)
			if want := "cd " + shellQuote(w.dir) + " && CENCI_ATTENDED=0 cenci open -- "; !strings.HasPrefix(cmd, want) {
				t.Errorf("command = %q, want prefix %q", cmd, want)
			}
			if strings.Contains(cmd, "CENCI_ATTENDED=1") {
				t.Errorf("command = %q, want no Remote Control pin on an unattended launch", cmd)
			}
			requireOneOffLine(t, w, "not supported with --unattended")
		})
	}
}

// P13 on Herdr Core: the launcher script's attended pin is `1` for a Remote Control
// implement launch, empty for a Remote Control refine launch and for an implement
// launch without Remote Control, and `0` for an unattended one.
func TestRunHerdrAttendedPinIsOnlyForRemoteControlImplement(t *testing.T) {
	for _, tc := range []struct {
		name    string
		set     func(*Opts)
		wantPin string
	}{
		{"implement with Remote Control", func(o *Opts) { o.Workflow = "implement" }, "1"},
		{"refine with Remote Control", nil, ""},
		{"implement without Remote Control", func(o *Opts) { o.Workflow, o.RemoteControl = "implement", false }, ""},
		{"unattended implement", func(o *Opts) { o.Workflow, o.RemoteControl, o.Unattended = "implement", false, true }, "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)

			if _, err := h.run(tc.set); err != nil {
				t.Fatalf("RunResult: %v", err)
			}

			calls := h.calls()
			if len(calls) != 1 {
				t.Fatalf("herdr-core calls = %v, want one run", calls)
			}
			at := slices.Index(calls[0], "cenci-run")
			if at < 0 || len(calls[0]) < at+3 {
				t.Fatalf("argv = %v, want the cenci-run launcher script", calls[0])
			}
			if got := calls[0][at+1]; got != tc.wantPin {
				t.Errorf("attended pin = %q, want %q", got, tc.wantPin)
			}
		})
	}
}

// #1800: the default Core path exports the attended pin to the agent itself. The fake
// Core execs the launcher script with a stale CENCI_ATTENDED=1 in its own environment,
// as a long-running Core server that kept one would, and the fake agent records the
// value and the origin it received: `0` for an unattended run, `1` for a Remote
// Control implement run, and nothing at all, the stale value cleared, for a plain one.
// #2053: the fake Core keeps a stale CENCI_STOP_QUESTIONS=pane too, and only an
// unattended pane-mode launch hands the agent that marker.
func TestRunHerdrDefaultCorePathExportsTheAttendedPin(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*Opts)
		want string
	}{
		{"unattended run", func(o *Opts) { o.Workflow, o.RemoteControl, o.Unattended = "implement", false, true }, "0 pinned unset"},
		{"unattended pane run", func(o *Opts) {
			o.Workflow, o.RemoteControl, o.Unattended, o.StopQuestionsPane = "implement", false, true, true
		}, "0 pinned pane"},
		{"pane without unattended", func(o *Opts) { o.RemoteControl, o.StopQuestionsPane = false, true }, "unset unset unset"},
		{"Remote Control implement run", func(o *Opts) { o.Workflow = "implement" }, "1 pinned unset"},
		{"plain run", func(o *Opts) { o.RemoteControl = false }, "unset unset unset"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHerdrWorldScript(t, "while [ \"$#\" -gt 0 ] && [ \"$1\" != -- ]; do shift; done\nshift\n"+
				"CENCI_ATTENDED=1 CENCI_ATTENDED_ORIGIN=host-config CENCI_STOP_QUESTIONS=pane \"$@\" || exit 1\nprintf '%s' '{\"address\":\"t1a2\"}'\n")
			seen := filepath.Join(t.TempDir(), "agent-env")
			t.Setenv("AGENT_ENV", seen)
			agent, err := exec.LookPath("cenci")
			if err != nil {
				t.Fatal(err)
			}
			const record = "#!/bin/sh\nprintf '%s %s %s' \"${CENCI_ATTENDED-unset}\" \"${CENCI_ATTENDED_ORIGIN-unset}\" \"${CENCI_STOP_QUESTIONS-unset}\" > \"$AGENT_ENV\"\n"
			if err := os.WriteFile(agent, []byte(record), 0o755); err != nil {
				t.Fatal(err)
			}

			if _, err := h.run(tc.set); err != nil {
				t.Fatalf("RunResult: %v", err)
			}

			got, err := os.ReadFile(seen)
			if err != nil {
				t.Fatalf("the agent never ran: %v", err)
			}
			if string(got) != tc.want {
				t.Errorf("the agent saw CENCI_ATTENDED, its origin and CENCI_STOP_QUESTIONS as %q, want %q", got, tc.want)
			}
		})
	}
}
