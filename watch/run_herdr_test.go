package main_test

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
)

func TestRunHerdrLaunch(t *testing.T) {
	dir := t.TempDir()
	repoDir := filepath.Join(dir, "repo with spaces")
	if err := os.Mkdir(repoDir, 0o700); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "core-args")
	clientLog := filepath.Join(dir, "client-args")
	t.Setenv("CORE_ARGS", log)
	t.Setenv("CLIENT_ARGS", clientLog)
	// A launcher may live in a directory that looks like an env assignment.
	binDir := filepath.Join(dir, "toolchain=stable")
	if err := os.Mkdir(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	t.Setenv("TMUX", "stale")
	t.Setenv("TMUX_PANE", "%7")
	t.Setenv("CENCI_TMUX_SOCKET", "/old/server")
	t.Setenv("CENCI_SANDBOX", "1") // Keep EnsureRunning away from the host daemon.
	t.Setenv("CENCI_ATTENDED_ORIGIN", "host-config")
	cenci := filepath.Join(binDir, "cenci")
	const clientScript = `#!/bin/sh
printf '%s\0' "$0" "$@" "${TMUX-unset}" "${TMUX_PANE-unset}" "${CENCI_TMUX_SOCKET-unset}" "${CENCI_ATTENDED-unset}" "${CENCI_ATTENDED_ORIGIN-unset}" > "$CLIENT_ARGS"
`
	if err := os.WriteFile(cenci, []byte(clientScript), 0o700); err != nil {
		t.Fatal(err)
	}
	const coreScript = `#!/bin/sh
printf '%s\0' "$@" > "$CORE_ARGS"
while [ "$#" -gt 0 ] && [ "$1" != "--" ]; do shift; done
shift
# The Core server may have retained a different environment from its caller.
TMUX=stale TMUX_PANE=%1 CENCI_TMUX_SOCKET=/old CENCI_ATTENDED=1 CENCI_ATTENDED_ORIGIN=host-config "$@" || exit 1
printf '{"address":"t43","state":"live"}\n'
`
	if err := os.WriteFile(filepath.Join(binDir, "herdr-core"), []byte(coreScript), 0o700); err != nil {
		t.Fatal(err)
	}
	const ticket = "42 question 'with quotes' $(touch NO)\n--now"
	for _, tt := range []struct {
		agent, workflow, ticket, attended, dir, label string
		flags, argv                                   []string
	}{
		{"claude", "refine", ticket, "1", repoDir, "42-refine", []string{"--dir", "repo with spaces", "--backend", "herdr"}, []string{cenci, "open", "--model", "a-model", "--", "/cenci:refine " + ticket}},
		{"codex", "implement", "mobile task", "0", dir, "mobile", []string{"--slug", "mobile"}, []string{cenci, "open", "--model", "a-model", "--agent", "codex", "--", "$cenci:implement mobile task"}},
		{"claude", "refine", "43", "", dir, "43-refine", []string{"--backend", "herdr"}, []string{cenci, "open", "--model", "a-model", "--", "/cenci:refine 43"}},
	} {
		t.Run(tt.agent, func(t *testing.T) {
			t.Setenv("CENCI_ATTENDED", tt.attended)
			if tt.agent == "codex" {
				t.Setenv("HC_TERMINAL_ID", "t1")
				t.Setenv("TMUX", "")
				t.Setenv("TMUX_PANE", "")
			}
			args := []string{"run", tt.workflow, tt.ticket, "--agent", tt.agent, "--model", "a-model", "--config", filepath.Join(dir, "absent.json")}
			cmd := exec.Command(binaryPath, append(args, tt.flags...)...)
			cmd.Dir = dir
			output, err := cmd.CombinedOutput()
			if err != nil || string(output) != "t43\n" {
				t.Fatalf("run = %v, output %q", err, output)
			}
			data, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			args = strings.Split(string(bytes.TrimSuffix(data, []byte{0})), "\x00")
			wantPrefix := []string{"--json", "run", "--bg", "--no-parent", "--cwd", tt.dir, "--label", "cenci=" + tt.label}
			if tt.label != "mobile" {
				wantPrefix = append(wantPrefix, "--label", "cenci.agent="+tt.agent)
			}
			wantPrefix = append(wantPrefix, "--")
			if len(args) < len(wantPrefix) || !slices.Equal(args[:len(wantPrefix)], wantPrefix) {
				t.Fatalf("unexpected Herdr argv %q", args)
			}
			data, err = os.ReadFile(clientLog)
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Split(string(bytes.TrimSuffix(data, []byte{0})), "\x00")
			pin, origin := tt.attended, "pinned"
			if pin == "" {
				pin, origin = "unset", "unset"
			}
			want := append(tt.argv, "unset", "unset", "unset", pin, origin)
			if !slices.Equal(got, want) {
				t.Fatalf("launched client args/env = %q, want %q", got, want)
			}
		})
	}
}

// herdrRunCalls are the `--json run` calls Herdr Core received, in order. The
// `get` reads (the store's evidence at Confirm and at each repeat call) are not
// launches and are not counted.
func herdrRunCalls(w *refineWorld) [][]string {
	var runs [][]string
	for _, c := range w.backendCalls() {
		if len(c) > 1 && c[0] == "--json" && c[1] == "run" {
			runs = append(runs, c)
		}
	}
	return runs
}

// requireOneHerdrRunCall asserts the world's Herdr Core saw exactly one `run --bg`
// call that names the terminal (--name and --label) with one --cwd argument, passes
// the wanted attended pin, an empty host profile and the 32-hex launch ID the
// record keeps (carried by the printed address t1), and returns the argv the
// launcher script execs. Only `run` calls count: the `get` reads are allowed.
func requireOneHerdrRunCall(t *testing.T, w *refineWorld, repo, terminal, wantPin string) []string {
	t.Helper()
	calls := herdrRunCalls(w)
	if len(calls) != 1 {
		t.Fatalf("Herdr run calls = %q, want exactly one run --bg", calls)
	}
	args := calls[0]
	wantPrefix := []string{"--json", "run", "--bg", "--no-parent", "--cwd", repo, "--label", "cenci=" + terminal,
		"--label", widgetsLabel, "--label", "cenci.agent=claude", "--name", terminal, "--"}
	if len(args) < len(wantPrefix) || !slices.Equal(args[:len(wantPrefix)], wantPrefix) {
		t.Fatalf("Herdr argv = %q, want prefix %q (one --cwd argument)", args, wantPrefix)
	}
	// After /bin/sh -c <script> cenci-run: the pin, the host profile, the launch ID, then argv.
	at := slices.Index(args, "cenci-run")
	if at < 0 || len(args) < at+5 {
		t.Fatalf("Herdr argv = %q, want the cenci-run launcher script", args)
	}
	pin, profile, launchID, launched := args[at+1], args[at+2], args[at+3], args[at+4:]
	if pin != wantPin || profile != "" {
		t.Errorf("attended pin %q and profile %q, want pin %q and an empty profile", pin, profile, wantPin)
	}
	if !launchIDPattern.MatchString(launchID) || !strings.Contains(w.recordsText(), launchID) {
		t.Errorf("launch ID positional %q, want the 32-hex ID the record keeps", launchID)
	}
	if got := w.carriers(launchID); len(got) != 1 || got[0].address != "t1" {
		t.Errorf("terminals carrying the launch ID = %v, want the printed address t1", got)
	}
	return launched
}

// #1645 AC3: a --remote-control Herdr launch makes exactly one `run --bg` call
// whose trailing argv is the tmux path's agent argv, passes an empty attended
// pin, prints only the terminal address on stdout and the requested note on
// stderr, and keeps a --cwd with a space as one argument.
func TestRunHerdrRemoteControlLaunch(t *testing.T) {
	isolateRemoteControlDryRun(t) // the dry run below resolves the tmux path's agent argv
	w := newRefineWorld(t, "herdr")
	repo := w.repo("my repo", "acme/widgets")
	cfg := filepath.Join(t.TempDir(), "absent.json")

	res := execCenci(t, w.env, w.refineArgs(repo, "42", "--config", cfg)...)
	w.requireNoURL(res)

	if res.code != 0 {
		t.Fatalf("run = exit %d, stdout %q, stderr %q", res.code, res.stdout, res.stderr)
	}
	if res.stdout != "t1\n" {
		t.Errorf("stdout = %q, want only the terminal address", res.stdout)
	}
	if res.stderr != remoteControlNote+"\n" {
		t.Errorf("stderr = %q, want the requested note", res.stderr)
	}
	launched := requireOneHerdrRunCall(t, w, repo, "42-refine", "")
	tmuxArgv := remoteControlTmuxArgv(t, repo, cfg)
	if launched[0] != w.cenciBin || !slices.Equal(launched[1:], tmuxArgv[1:]) {
		t.Errorf("launched argv = %q, want %q with the executable %q", launched, tmuxArgv, w.cenciBin)
	}
}

func TestRunHerdrRemoteControlLaunchReportsTheRun(t *testing.T) {
	scenarioLaunchReportsTheRun(t, "herdr")
}
func TestRunHerdrRemoteControlRepeatWhileActiveReopens(t *testing.T) {
	scenarioRepeatWhileActiveReopens(t, "herdr")
}
func TestRunHerdrRemoteControlConcurrentCallersLaunchOnce(t *testing.T) {
	scenarioConcurrentCallersLaunchOnce(t, "herdr")
}
func TestRunHerdrRemoteControlCallerDuringLaunchIsStarting(t *testing.T) {
	scenarioCallerDuringLaunchIsStarting(t, "herdr")
}
func TestRunHerdrRemoteControlCallerDuringLaunchHumanFormIsStarting(t *testing.T) {
	scenarioCallerDuringLaunchHumanFormIsStarting(t, "herdr")
}
func TestRunHerdrRemoteControlUnprovableStateIsUnknown(t *testing.T) {
	scenarioUnprovableStateIsUnknown(t, "herdr")
}
func TestRunHerdrRemoteControlRepeatSurvivesLauncherExitAndDaemonRestart(t *testing.T) {
	scenarioRepeatSurvivesLauncherExitAndDaemonRestart(t, "herdr")
}
func TestRunHerdrRemoteControlRetryAfterConfirmedExitRelaunches(t *testing.T) {
	scenarioRetryAfterConfirmedExitRelaunches(t, "herdr")
}
func TestRunHerdrRemoteControlUnreadableTicketStateAfterExitIsUnknown(t *testing.T) {
	scenarioUnreadableTicketStateAfterExitIsUnknown(t, "herdr")
}

// #1669: Herdr Core keeps a terminal name unique among live terminals and the
// refine terminal is named <issue>-refine without the repository, so the same issue
// number in a second repository is refused while the first run is live. The
// refusal is one stderr line that names the terminal and the fix, exits 1 and
// prints no JSON, in both forms; it releases the reservation, so the same call
// launches once the first terminal is gone. The tmux backend launches both (see
// TestRunRemoteControlSameNumberInTwoRepositories).
func TestRunHerdrRemoteControlSameNumberInTwoRepositoriesIsRefused(t *testing.T) {
	const wantRefusal = `cenci run: the Herdr terminal name "42-refine" is already used by a live Herdr Core terminal; close that terminal, or rerun with --backend tmux` + "\n"
	w := newRefineWorld(t, "herdr")
	widgets := w.repo("widgets", "acme/widgets")
	gadgets := w.repo("gadgets", "acme/gadgets")
	a := w.launchRefine(widgets, "42")

	for _, extra := range [][]string{{"--json"}, nil} {
		refused := w.refine(gadgets, "42", extra...)

		if refused.code != 1 || refused.stdout != "" || refused.stderr != wantRefusal {
			t.Errorf("refine with %q = exit %d, stdout %q, stderr %q; want exit 1, no stdout and exactly %q",
				extra, refused.code, refused.stdout, refused.stderr, wantRefusal)
		}
		if n := len(w.records()); n != 1 {
			t.Errorf("records after the refusal (%q) = %d, want 1: only the first repository's run, the reservation released", extra, n)
		}
	}

	w.finish(a)
	rerun := w.refine(gadgets, "42")

	if rerun.code != 0 || rerun.stdout != "t2\n" {
		t.Errorf("rerun after the first terminal is gone = exit %d, stdout %q, stderr %q; want exit 0 and the second terminal t2", rerun.code, rerun.stdout, rerun.stderr)
	}
	if n := len(w.records()); n != 2 {
		t.Errorf("records after the rerun = %d, want 2", n)
	}
}
func TestRunHerdrRemoteControlDifferentIssueLaunches(t *testing.T) {
	scenarioDifferentIssueLaunches(t, "herdr")
}
func TestRunHerdrRemoteControlPhoneDisconnectStaysActive(t *testing.T) {
	scenarioPhoneDisconnectStaysActive(t, "herdr")
}

// An address that still resolves is not proof of a running agent: with no process
// carrying the launch ID the run is unknown (never active), and it becomes active
// once the agent's process appears.
func TestRunHerdrRemoteControlAddressWithoutProcessIsNotActive(t *testing.T) {
	w := newRefineWorld(t, "herdr")
	repo := w.repo("widgets", "acme/widgets")
	w.ctl("delay-agent")
	first := w.launchRefine(repo, "42")

	res, run := w.refineJSON(repo, "42")

	requireRefine(t, res, run, "unknown", 1)
	if res.Terminal != first.Terminal || res.LaunchID != first.LaunchID {
		t.Errorf("unknown result = %+v, want the launched run's handle %+v", res, first)
	}
	if n := w.launches(); n != 1 {
		t.Errorf("launches = %d, want 1", n)
	}
	w.startAgent(first.LaunchID)
	res, run = w.refineJSON(repo, "42")
	requireRefine(t, res, run, "active", 0)
	w.requireHandleCarriesLaunchID(res)
}

// P17 on Herdr: the terminal exists but its launch receipt is unreadable (exit 1,
// the terminal may be running), so the record is kept and the next call is
// unknown without a second `run`.
func TestRunHerdrRemoteControlUnreadableReceiptKeepsTheRecord(t *testing.T) {
	w := newRefineWorld(t, "herdr")
	repo := w.repo("widgets", "acme/widgets")
	w.ctl("bad-receipt")

	failed := w.refine(repo, "42", "--json")

	if failed.code != 1 || failed.stdout != "" || !strings.Contains(failed.stderr, "invalid Herdr Core launch receipt") {
		t.Fatalf("partial launch = exit %d, stdout %q, stderr %q; want exit 1, no JSON, the receipt named", failed.code, failed.stdout, failed.stderr)
	}
	if n := w.launches(); n != 1 || len(w.records()) != 1 {
		t.Fatalf("launches %d, records %d; want one run and the record kept", n, len(w.records()))
	}
	w.clearCtl("bad-receipt")

	res, run := w.refineJSON(repo, "42")

	requireRefine(t, res, run, "unknown", 1)
	if res.Terminal.Name != "42-refine" || res.Recovery == nil {
		t.Errorf("unknown result = %+v, want the named terminal and a recovery line", res)
	}
	if n := w.launches(); n != 1 {
		t.Errorf("launches = %d after the next call, want still 1", n)
	}
}

// P21 on Herdr: a --remote-control dry run reserves nothing and names nothing: no
// launch ID, no --name, no store, no herdr-core call.
func TestRunHerdrRemoteControlDryRunReservesNothing(t *testing.T) {
	w := newRefineWorld(t, "herdr")
	repo := w.repo("widgets", "acme/widgets")

	res := execCenci(t, w.env, "run", "refine", "42", "--remote-control", "--backend", "herdr", "--dry-run", "--dir", repo)

	if res.code != 0 || !strings.Contains(res.stdout, "--label cenci=42-refine --label "+widgetsLabel+" --label cenci.agent=claude --") ||
		strings.Contains(res.stdout, "--name") || strings.Contains(res.stdout, "CENCI_RUN_LAUNCH_ID") {
		t.Errorf("dry run = exit %d, stdout %q, stderr %q", res.code, res.stdout, res.stderr)
	}
	if _, err := os.Stat(filepath.Join(w.stateHome, "cenci")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the dry run touched the state directory: %v", err)
	}
	if calls := w.backendCalls(); len(calls) != 0 {
		t.Errorf("herdr-core calls = %q, want none", calls)
	}
}

// #1645 AC1 and the auto-selection edge: inside a Herdr terminal with no
// --backend, the opt-in picks Herdr, prints the same remote-control: line and
// ends the command with the same agent argv as --backend tmux.
func TestRunHerdrRemoteControlDryRun(t *testing.T) {
	isolateRemoteControlDryRun(t)
	repo := remoteControlRepo(t, "my repo", remoteControlOrigin)
	cfg := filepath.Join(t.TempDir(), "absent.json")
	t.Setenv("CENCI_ATTENDED", "")
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_PANE", "")
	t.Setenv("HC_TERMINAL_ID", "t42")
	t.Setenv("HC_TERMINAL_SOCKET", "/private/core.sock")

	out, stderr, code := runDryRun(t, "refine", "42", "--remote-control", "--dir", repo, "--config", cfg)

	if code != 0 || stderr != "" || !strings.HasPrefix(out, "backend: herdr\n") {
		t.Fatalf("dry run = %d, stdout %q, stderr %q", code, out, stderr)
	}
	wantTail := "cenci open -- '--remote-control=acme/widgets #42' '/cenci:refine 42'\ntemplate: built-in\n" + remoteControlNote + "\nremote-control source: flag\n"
	if !strings.HasSuffix(out, wantTail) {
		t.Errorf("stdout = %q, want it to end with %q", out, wantTail)
	}
	if strings.Contains(out, "http") {
		t.Errorf("stdout leaks a URL: %q", out)
	}
	herdrArgv := exectest.ShellArgv(t, exectest.DryRunCommand(t, out), "herdr-core")
	at := slices.Index(herdrArgv, "cenci-run")
	if at < 0 || len(herdrArgv) < at+3 {
		t.Fatalf("Herdr argv = %q, want the cenci-run launcher script", herdrArgv)
	}
	t.Setenv("HC_TERMINAL_ID", "")
	tmuxArgv := remoteControlTmuxArgv(t, repo, cfg)
	if got := herdrArgv[at+3:]; !slices.Equal(got, tmuxArgv) {
		t.Errorf("Herdr agent argv = %q, want the tmux path's %q", got, tmuxArgv)
	}
}

// #1703 P5: the config request, the soft-ineligible launch and --no-remote-control
// each behave on Herdr Core as they do on tmux (scenarios in run_test.go).
func TestRunHerdrConfigRemoteControlRequestsItForRefine(t *testing.T) {
	scenarioConfigRequestLaunches(t, "herdr")
}
func TestRunHerdrConfigRemoteControlIneligibleLaunchRunsWithoutIt(t *testing.T) {
	scenarioConfigIneligibleRunsWithoutIt(t, "herdr")
}
func TestRunHerdrNoRemoteControlLaunchesPlain(t *testing.T) {
	scenarioNoRemoteControlLaunchesPlain(t, "herdr")
}
func TestRunHerdrConfigRemoteControlRepeatReopens(t *testing.T) {
	scenarioConfigRepeatReopens(t, "herdr")
}

// #1704 P11/P13: a --remote-control implement launch on Herdr Core makes exactly
// one `run --bg` call that names the terminal 42-implement (--name and --label),
// passes the attended pin `1` and an empty host profile, carries the launch ID the
// record keeps, and ends with the tmux path's implement agent argv.
func TestRunHerdrRemoteControlImplementLaunch(t *testing.T) {
	isolateRemoteControlDryRun(t) // the dry run below resolves the tmux path's agent argv
	w := newImplementWorld(t, "herdr")
	repo := w.repo("my repo", "acme/widgets")
	cfg := filepath.Join(t.TempDir(), "absent.json")

	res := execCenci(t, w.env, w.refineArgs(repo, "42", "--config", cfg)...)
	w.requireNoURL(res)

	if res.code != 0 {
		t.Fatalf("run = exit %d, stdout %q, stderr %q", res.code, res.stdout, res.stderr)
	}
	if res.stdout != "t1\n" || res.stderr != implementNote+"\n" {
		t.Errorf("stdout = %q, stderr = %q, want only the terminal address and the requested note", res.stdout, res.stderr)
	}
	launched := requireOneHerdrRunCall(t, w, repo, "42-implement", "1")
	want := []string{w.cenciBin, "open", "--", implementSessionArg, "/cenci:implement 42"}
	if !slices.Equal(launched, want) {
		t.Errorf("launched argv = %q, want %q", launched, want)
	}
}

// #1704 P11/P13 on Herdr: the dry run names the 42-implement terminal, passes the
// pin `1`, ends with the implement agent argv and the flag source, and reserves
// nothing.
func TestRunHerdrRemoteControlImplementDryRun(t *testing.T) {
	isolateRemoteControlDryRun(t)
	repo := remoteControlRepo(t, "my repo", remoteControlOrigin)
	cfg := filepath.Join(t.TempDir(), "absent.json")
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_PANE", "")
	t.Setenv("HC_TERMINAL_ID", "t42")
	t.Setenv("HC_TERMINAL_SOCKET", "/private/core.sock")

	out, stderr, code := runDryRun(t, "implement", "42", "--remote-control", "--dir", repo, "--config", cfg)

	if code != 0 || stderr != "" || !strings.HasPrefix(out, "backend: herdr\nterminal: 42-implement\n") {
		t.Fatalf("dry run = %d, stdout %q, stderr %q", code, out, stderr)
	}
	wantTail := "cenci-run 1 '' cenci open -- '--remote-control=acme/widgets #42 implement' '/cenci:implement 42'\ntemplate: built-in\n" + implementNote + "\nremote-control source: flag\n"
	if !strings.HasSuffix(out, wantTail) {
		t.Errorf("stdout = %q, want it to end with %q", out, wantTail)
	}
	if strings.Contains(out, "http") || strings.Contains(out, "--name") || strings.Contains(out, "CENCI_RUN_LAUNCH_ID") {
		t.Errorf("stdout = %q, want no URL, no --name and no launch ID", out)
	}
}

func TestRunHerdrRemoteControlImplementLaunchReportsTheRun(t *testing.T) {
	scenarioImplementLaunchReportsTheRun(t, "herdr")
}
func TestRunHerdrRemoteControlImplementRepeatReopens(t *testing.T) {
	scenarioImplementRepeatReopens(t, "herdr")
}
func TestRunHerdrRemoteControlRefineAndImplementAreSeparateRuns(t *testing.T) {
	scenarioRefineAndImplementAreSeparateRuns(t, "herdr")
}
func TestRunHerdrConfigRemoteControlRequestsItForImplement(t *testing.T) {
	scenarioImplementConfigRequest(t, "herdr")
}
func TestRunHerdrConfigRemoteControlIneligibleImplementRunsWithoutIt(t *testing.T) {
	scenarioImplementConfigIneligibleRunsWithoutIt(t, "herdr")
}
func TestRunHerdrNoRemoteControlLaunchesImplementPlain(t *testing.T) {
	scenarioImplementNoRemoteControlLaunchesPlain(t, "herdr")
}

// #1703 P7/P22 on Herdr: the dry run names the source of the request on its own line
// after the requested line, and reserves nothing and calls no herdr-core.
func TestRunHerdrDryRunNamesTheSourceOfTheRemoteControlRequest(t *testing.T) {
	for _, tc := range []struct {
		name, config string
		args         []string
		wantTail     string
	}{
		{"config", hostKeyOn, nil, remoteControlNote + "\nremote-control source: config\n"},
		{"key absent", `{}`, nil, "template: built-in\nremote-control source: off\n"},
		{"--no-remote-control", hostKeyOn, []string{"--no-remote-control"}, "template: built-in\nremote-control source: off\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newRefineWorld(t, "herdr")
			boardActionConfig(t, w, tc.config)
			repo := w.repo("widgets", "acme/widgets")

			res := execCenci(t, w.env, append([]string{"run", "refine", "42", "--backend", "herdr", "--dry-run", "--dir", repo}, tc.args...)...)

			if res.code != 0 || res.stderr != "" || !strings.HasPrefix(res.stdout, "backend: herdr\n") || !strings.HasSuffix(res.stdout, tc.wantTail) {
				t.Errorf("dry run = exit %d, stdout %q, stderr %q; want exit 0, no stderr, a Herdr dry run ending %q", res.code, res.stdout, res.stderr, tc.wantTail)
			}
			if strings.Contains(res.stdout, "--name") || strings.Contains(res.stdout, "CENCI_RUN_LAUNCH_ID") {
				t.Errorf("dry-run stdout = %q, want nothing reserved or named", res.stdout)
			}
			if _, err := os.Stat(filepath.Join(w.stateHome, "cenci")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the dry run touched the state directory: %v", err)
			}
			if calls := w.backendCalls(); len(calls) != 0 {
				t.Errorf("herdr-core calls = %q, want none", calls)
			}
		})
	}
}

func TestRunHerdrDryRunAndFailure(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("CODEX_HOME", dir)
	t.Setenv("CENCI_ATTENDED", "1")
	t.Setenv("TMUX", "malformed")
	t.Setenv("CENCI_SANDBOX", "1")
	args := []string{"run", "refine", "42", "--backend", "herdr", "--config", filepath.Join(dir, "none"), "--agent", "codex"}
	cmd := exec.Command(binaryPath, append(slices.Clone(args), "--dry-run", "--no-sandbox", "--unattended")...)
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "herdr-core --json run --bg") || !strings.Contains(string(out), "cenci-run 0 "+dir+" codex") || !strings.Contains(string(out), "$cenci:refine 42") {
		t.Fatalf("dry run = %v, output %q", err, out)
	}
	if err := os.Symlink(binaryPath, filepath.Join(dir, "cenci")); err != nil {
		t.Fatal(err)
	}
	out, err = exec.Command(binaryPath, args...).CombinedOutput()
	if err == nil || !strings.Contains(string(out), "herdr-core") {
		t.Fatalf("missing backend = %v, output %q", err, out)
	}
	if err := os.WriteFile(filepath.Join(dir, "herdr-core"), []byte("#!/bin/sh\necho 'core server unavailable' >&2\nexit 9\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	out, err = exec.Command(binaryPath, args...).CombinedOutput()
	if err == nil || !strings.Contains(string(out), "core server unavailable") {
		t.Fatalf("backend failure = %v, output %q", err, out)
	}
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte("#!/bin/sh\nprintf '{\"installed\":[]}\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	out, err = exec.Command(binaryPath, append(slices.Clone(args), "--no-sandbox")...).CombinedOutput()
	if err == nil || !strings.Contains(string(out), "adapter unavailable") || strings.Contains(string(out), "core server unavailable") {
		t.Fatalf("host Codex with missing adapter = %v, output %q", err, out)
	}
	for _, response := range []string{"no-json", "{}", `{"address":"t1\nwrong"}`, `{"address":"machine/t1"}`} {
		t.Setenv("PILOT_RECEIPT", response)
		if err := os.WriteFile(filepath.Join(dir, "herdr-core"), []byte("#!/bin/sh\nprintf '%s\\n' \"$PILOT_RECEIPT\"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		out, err = exec.Command(binaryPath, args...).CombinedOutput()
		if err == nil || !strings.Contains(string(out), "herdr-core ls") {
			t.Fatalf("malformed receipt %q = %v, output %q", response, err, out)
		}
	}
}

func TestRunHerdrTerminalSelection(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("TMUX_TMPDIR", dir)
	t.Setenv("HC_TERMINAL_ID", "t42")
	t.Setenv("HC_TERMINAL_SOCKET", "/private/core.sock")
	for _, test := range []struct {
		name, program, tmux, pane string
		flags                     []string
		wantHerdr                 bool
	}{
		{"board action", "ghostty", "", "", nil, true},
		{"explicit session", "ghostty", "", "", []string{"--session", "work"}, false},
		{"explicit socket", "ghostty", "", "", []string{"--tmux-socket="}, false},
		{"explicit backend", "ghostty", "", "", []string{"--backend", "tmux"}, false},
		{"unattended", "ghostty", "", "", []string{"--unattended"}, false},
		{"inner tmux", "tmux", "/tmp/test-sock,123,0", "%1", nil, false},
		{"Core started inside tmux", "ghostty", "/tmp/test-sock,123,0", "%1", nil, true},
		{"pane only", "", "", "%1", nil, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("TERM_PROGRAM", test.program)
			t.Setenv("TMUX", test.tmux)
			t.Setenv("TMUX_PANE", test.pane)
			args := []string{"refine", "42", "--config", filepath.Join(dir, "missing")}
			out, stderr, code := runDryRun(t, append(args, test.flags...)...)
			if code != 0 || strings.Contains(out, "backend: herdr") != test.wantHerdr {
				t.Fatalf("dry run = %d, stdout %q, stderr %q", code, out, stderr)
			}
		})
	}
}

func TestRunHerdrCustomHostCommand(t *testing.T) {
	cfg := writeRunConfig(t, `{"defaultAgent":"custom","sandbox":false,"agents":{"custom":{"command":"local-worker run","workflows":{"refine":{"args":["--implementation={model}","{ticket}"]}}}}}`)
	t.Setenv("CENCI_ATTENDED", "")
	out, stderr, code := runDryRun(t, "refine", "ticket context", "--backend", "herdr", "--config", cfg, "--model", "custom-model")
	if code != 0 || !strings.Contains(out, "cenci-run '' '' local-worker run --implementation=custom-model 'ticket context'") {
		t.Fatalf("custom host dry-run = %d, stdout %q, stderr %q", code, out, stderr)
	}
}

func TestRunHerdrResolvesHostAdapterRelativeToLaunchDir(t *testing.T) {
	dir := t.TempDir()
	repoDir := filepath.Join(dir, "client repo")
	if err := os.Mkdir(repoDir, 0o700); err != nil {
		t.Fatal(err)
	}
	codex := filepath.Join(repoDir, "local-codex")
	if err := os.WriteFile(codex, []byte("#!/bin/sh\nprintf '{\"installed\":[]}\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := writeRunConfig(t, `{"agents":{"codex":{"command":"./local-codex"}}}`)
	t.Setenv("PATH", dir)
	cmd := exec.Command(binaryPath, "run", "refine", "42", "--backend", "herdr", "--no-sandbox", "--agent", "codex", "--dir", "client repo", "--config", cfg)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "cenci@cenci is not installed") {
		t.Fatalf("host probe did not execute configured client in --dir: %v, %q", err, out)
	}
}

func TestRunHerdrRejectsConflictingTargets(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	for _, flags := range [][]string{{"--backend", "herdr", "--session", "work"}, {"--backend", "herdr", "--tmux-socket="}, {"--backend", "undefined"}} {
		out, err := exec.Command(binaryPath, append([]string{"run", "refine", "42"}, flags...)...).CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(string(out), "backend") || strings.Contains(string(out), "flag provided but not defined") {
			t.Errorf("%q => %v, %q", flags, err, out)
		}
	}
}

func TestRunHerdrHostCodexUsesProbedProfileAndRepo(t *testing.T) {
	dir := t.TempDir()
	binDir := filepath.Join(dir, "client=stable")
	if err := os.Mkdir(binDir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	t.Setenv("CENCI_SANDBOX", "1")
	t.Setenv("HOME", dir)
	repo := t.TempDir()
	t.Setenv("REPO", repo)
	exectest.WriteExecutable(t, filepath.Join(binDir, "codex"), `#!/bin/sh
if [ "$1" = plugin ]; then
    [ "$PWD" = "$REPO" ] || { echo 'probe ran outside target repo' >&2; exit 1; }
    echo '{"installed":[{"pluginId":"cenci@cenci","version":"1","installed":true,"enabled":true}]}'
else
    [ "$CODEX_HOME" = "$EXPECTED_PROFILE" ] || { echo 'wrong worker profile' >&2; exit 1; }
fi
`)
	exectest.WriteExecutable(t, filepath.Join(binDir, "herdr-core"), `#!/bin/sh
while [ "$1" != "--" ]; do shift; done
shift
cd "$REPO" || exit 1
CODEX_HOME=/stale/core/profile "$@" || exit 1
echo '{"address":"t1"}'
`)
	for _, profile := range []string{"", filepath.Join(dir, "private 'profile'")} {
		t.Setenv("CODEX_HOME", profile)
		if profile == "" {
			profile = filepath.Join(dir, ".codex")
		}
		t.Setenv("EXPECTED_PROFILE", profile)
		adapter := filepath.Join(profile, "plugins/cache/cenci/cenci/1/skills/refine/codex.md")
		if err := os.MkdirAll(filepath.Dir(adapter), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(adapter, []byte("procedure"), 0600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(binaryPath, "run", "refine", "42", "--backend", "herdr", "--no-sandbox", "--agent", "codex",
			"--dir", repo, "--config", filepath.Join(dir, "missing"))
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil || string(out) != "t1\n" {
			t.Errorf("profile %q: launch = %v, output %q", profile, err, out)
		}
	}
}
