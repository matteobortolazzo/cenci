package main_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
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
	writeFakeGit(t, binDir, gitNotARepo)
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
	launched := requireOneHerdrRunCall(t, w, repo, w.terminalName(42), "")
	tmuxArgv := remoteControlTmuxArgv(t, repo, cfg)
	if launched[0] != w.cenciBin || !slices.Equal(launched[1:], tmuxArgv[1:]) {
		t.Errorf("launched argv = %q, want %q with the executable %q", launched, tmuxArgv, w.cenciBin)
	}
}

func TestRunHerdrRemoteControlLaunchReportsTheRun(t *testing.T) {
	scenarioLaunchReportsTheRun(t, "herdr", formRemoteControl)
}
func TestRunHerdrRemoteControlRepeatWhileActiveReopens(t *testing.T) {
	scenarioRepeatWhileActiveReopens(t, "herdr", formRemoteControl)
}
func TestRunHerdrRemoteControlConcurrentCallersLaunchOnce(t *testing.T) {
	scenarioConcurrentCallersLaunchOnce(t, "herdr", formRemoteControl)
}
func TestRunHerdrRemoteControlCallerDuringLaunchIsStarting(t *testing.T) {
	scenarioCallerDuringLaunchIsStarting(t, "herdr", formRemoteControl)
}
func TestRunHerdrRemoteControlCallerDuringLaunchHumanFormIsStarting(t *testing.T) {
	scenarioCallerDuringLaunchHumanFormIsStarting(t, "herdr", formRemoteControl)
}
func TestRunHerdrRemoteControlUnprovableStateIsUnknown(t *testing.T) {
	scenarioUnprovableStateIsUnknown(t, "herdr", formRemoteControl)
}
func TestRunHerdrRemoteControlRepeatSurvivesLauncherExitAndDaemonRestart(t *testing.T) {
	scenarioRepeatSurvivesLauncherExitAndDaemonRestart(t, "herdr", formRemoteControl)
}
func TestRunHerdrRemoteControlRetryAfterConfirmedExitRelaunches(t *testing.T) {
	scenarioRetryAfterConfirmedExitRelaunches(t, "herdr", formRemoteControl)
}
func TestRunHerdrRemoteControlUnreadableTicketStateAfterExitIsUnknown(t *testing.T) {
	scenarioUnreadableTicketStateAfterExitIsUnknown(t, "herdr", formRemoteControl)
}
func TestRunHerdrRemoteControlUnknownWithoutSpawning(t *testing.T) {
	scenarioHerdrUnknownWithoutSpawning(t, formRemoteControl)
}

// #1669, #1800: Herdr Core keeps a terminal name unique among live terminals (the
// fake Core refuses a second --name), so a launch is named after its repository too.
// The same issue number in a second repository launches while the first run is live,
// in a terminal of its own, each with its own record; Remote Control or not
// (TestRunHerdrOrdinarySameNumberInTwoRepositories).
func TestRunHerdrSameNumberInTwoRepositoriesLaunchesBoth(t *testing.T) {
	scenarioSameNumberInTwoRepositories(t, "herdr", formRemoteControl)
}
func TestRunHerdrRemoteControlDifferentIssueLaunches(t *testing.T) {
	scenarioDifferentIssueLaunches(t, "herdr", formRemoteControl)
}
func TestRunHerdrRemoteControlPhoneDisconnectStaysActive(t *testing.T) {
	scenarioPhoneDisconnectStaysActive(t, "herdr", formRemoteControl)
}

// #1743: the shared scenarios for an ordinary launch (no Remote Control request),
// which Herdr Core tracks like any other run.
func TestRunHerdrOrdinaryLaunchReportsTheRun(t *testing.T) {
	scenarioLaunchReportsTheRun(t, "herdr", formOrdinary)
}
func TestRunHerdrOrdinaryRepeatWhileActiveReopens(t *testing.T) {
	scenarioRepeatWhileActiveReopens(t, "herdr", formOrdinary)
}
func TestRunHerdrOrdinaryConcurrentCallersLaunchOnce(t *testing.T) {
	scenarioConcurrentCallersLaunchOnce(t, "herdr", formOrdinary)
}
func TestRunHerdrOrdinaryCallerDuringLaunchIsStarting(t *testing.T) {
	scenarioCallerDuringLaunchIsStarting(t, "herdr", formOrdinary)
}
func TestRunHerdrOrdinaryCallerDuringLaunchHumanFormIsStarting(t *testing.T) {
	scenarioCallerDuringLaunchHumanFormIsStarting(t, "herdr", formOrdinary)
}
func TestRunHerdrOrdinaryUnprovableStateIsUnknown(t *testing.T) {
	scenarioUnprovableStateIsUnknown(t, "herdr", formOrdinary)
}
func TestRunHerdrOrdinaryUnknownWithoutSpawning(t *testing.T) {
	scenarioHerdrUnknownWithoutSpawning(t, formOrdinary)
}
func TestRunHerdrOrdinaryRepeatSurvivesLauncherExitAndDaemonRestart(t *testing.T) {
	scenarioRepeatSurvivesLauncherExitAndDaemonRestart(t, "herdr", formOrdinary)
}
func TestRunHerdrOrdinaryRetryAfterConfirmedExitRelaunches(t *testing.T) {
	scenarioRetryAfterConfirmedExitRelaunches(t, "herdr", formOrdinary)
}
func TestRunHerdrOrdinaryUnreadableTicketStateAfterExitIsUnknown(t *testing.T) {
	scenarioUnreadableTicketStateAfterExitIsUnknown(t, "herdr", formOrdinary)
}
func TestRunHerdrOrdinarySameNumberInTwoRepositories(t *testing.T) {
	scenarioSameNumberInTwoRepositories(t, "herdr", formOrdinary)
}
func TestRunHerdrOrdinaryDifferentIssueLaunches(t *testing.T) {
	scenarioDifferentIssueLaunches(t, "herdr", formOrdinary)
}
func TestRunHerdrOrdinaryPhoneDisconnectStaysActive(t *testing.T) {
	scenarioPhoneDisconnectStaysActive(t, "herdr", formOrdinary)
}
func TestRunHerdrOrdinaryRefineAndImplementAreSeparateRuns(t *testing.T) {
	scenarioRefineAndImplementAreSeparateRuns(t, "herdr", formOrdinary)
}

// An ordinary refine launch hands the agent no --remote-control argument and no
// CENCI_ATTENDED value: the launcher script's pin positional is empty, so the script
// unsets the variable and exports none.
func TestRunHerdrOrdinaryRefinePassesNoRemoteControlOrAttendedPin(t *testing.T) {
	w := newFormWorld(t, "herdr", formOrdinary)
	repo := w.repo("widgets", "acme/widgets")

	w.launchRefine(repo, "42")

	launched := requireOneHerdrRunCall(t, w, repo, w.terminalName(42), "")
	if joined := strings.Join(launched, " "); strings.Contains(joined, "--remote-control") || strings.Contains(joined, "CENCI_ATTENDED") {
		t.Errorf("launched argv = %q, want no Remote Control argument and no attended pin", launched)
	}
}

// The phone viewer closing changes nothing cenci can see: while the terminal is live
// and a process carries the launch ID a repeat is active on the same address and
// spawns nothing. With the terminal gone but the process alive it is still not over
// (unknown, no spawn); only once every launch process is gone too does one new
// terminal launch, reporting the previous run finished, and a further call finds that
// new run instead of launching again (the stale record allowed exactly one).
func TestRunHerdrOrdinaryViewerClosedStaysActiveUntilProvenGone(t *testing.T) {
	w := newFormWorld(t, "herdr", formOrdinary)
	repo := w.repo("widgets", "acme/widgets")
	first := w.launchRefine(repo, "42")

	res, run := w.refineJSON(repo, "42")
	requireRefine(t, res, run, "active", 0)
	if res.Terminal.Address != first.Terminal.Address || w.launches() != 1 {
		t.Fatalf("viewer closed = %+v with %d launches, want active on %s and no spawn", res, w.launches(), first.Terminal.Address)
	}

	w.writeTerminalFile(first, "gone", "")
	if res, run = w.refineJSON(repo, "42"); res.State != "unknown" || run.code != 1 || w.launches() != 1 {
		t.Fatalf("terminal gone, process alive = %+v exit %d with %d launches, want unknown and no spawn", res, run.code, w.launches())
	}

	w.agentExits(first.LaunchID)
	w.setIssueState("OPEN")
	res, run = w.refineJSON(repo, "42")
	requireRefine(t, res, run, "launched", 0)
	if res.Previous != "finished" || res.LaunchID == first.LaunchID || w.launches() != 2 {
		t.Errorf("relaunch = %+v with %d launches, want previous finished, a new launch ID and 2 launches", res, w.launches())
	}
	if again, run := w.refineJSON(repo, "42"); again.State != "active" || run.code != 0 || again.LaunchID != res.LaunchID || w.launches() != 2 {
		t.Errorf("after the relaunch = %+v exit %d with %d launches, want the new run active and no third launch", again, run.code, w.launches())
	}
}

// finishedRun is a launched `cenci run implement 42` whose terminal program is a
// sleep the test owns, so its exit can be proven or withheld (#2028).
type finishedRun struct {
	w     *refineWorld
	repo  string
	first refineResult
	// extra are the flags every call of this run adds (--no-sandbox for a host
	// launch).
	extra []string
	// endProgram kills and reaps the terminal's program.
	endProgram func()
}

func launchFinishedRun(t *testing.T, host bool) finishedRun {
	t.Helper()
	w := newFormWorld(t, "herdr", formOrdinary)
	w.workflow = "implement"
	var extra []string
	if host {
		exectest.WriteExecutable(t, filepath.Join(w.binDir, "claude"), "#!/bin/sh\nexit 0\n")
		extra = []string{"--no-sandbox"}
	}
	program := exec.Command("sleep", "600")
	if err := program.Start(); err != nil {
		t.Fatal(err)
	}
	end := func() { _ = program.Process.Kill(); _ = program.Wait() }
	t.Cleanup(end)
	// It stays set for the whole test: the first terminal must keep its pid.
	w.writeCtl("terminal-pid", strconv.Itoa(program.Process.Pid))
	repo := w.repo("widgets", "acme/widgets")

	first, run := w.refineJSON(repo, "42", extra...)

	requireRefine(t, first, run, "launched", 0)
	if want := fmt.Sprintf(`"terminalPid":%d`, program.Process.Pid); !strings.Contains(w.recordsText(), want) {
		t.Fatalf("records:\n%s\nwant evidence of the terminal program (%s)", w.recordsText(), want)
	}
	return finishedRun{w: w, repo: repo, first: first, extra: extra, endProgram: end}
}

// requireRelaunch is a repeat that must start a new run after the finished one.
func (r finishedRun) requireRelaunch(t *testing.T) {
	t.Helper()
	r.w.setIssueState("OPEN")

	res, run := r.w.refineJSON(r.repo, "42", r.extra...)

	requireRefine(t, res, run, "launched", 0)
	if res.Previous != "finished" || res.Workflow != "implement" || res.LaunchID == r.first.LaunchID {
		t.Errorf("relaunch = %+v, want an implement run with previous finished and a new launch ID", res)
	}
	if n := r.w.launches(); n != 2 {
		t.Errorf("launches = %d, want 2", n)
	}
}

// #2028: Core keeps a finished terminal listed. Once its program and every launch
// process are gone, the next call launches a new run without any `herdr-core rm`.
func TestRunHerdrOrdinaryFinishedTerminalWithAProvenExitRelaunches(t *testing.T) {
	for _, tc := range []struct {
		name string
		host bool
	}{{"sandbox", false}, {"--no-sandbox", true}} {
		t.Run(tc.name, func(t *testing.T) {
			r := launchFinishedRun(t, tc.host)
			r.w.writeTerminalFile(r.first, "finished", "")
			r.endProgram()
			if !tc.host {
				r.w.agentExits(r.first.LaunchID)
			}

			r.requireRelaunch(t)
		})
	}
}

// #2028: a finished terminal whose exit is not proven stays unknown, launches
// nothing and names `herdr-core rm <address>`; once it is removed and the run's
// processes are gone, the next call launches.
func TestRunHerdrOrdinaryFinishedTerminalWithoutAProvenExitIsUnknown(t *testing.T) {
	const (
		unproven = "the run's Herdr terminal finished but its exit cannot be proven"
		remain   = "the terminal finished but launch processes may remain"
	)
	for _, tc := range []struct {
		name, reason string
		host         bool
		// programEnds and agentEnds say which half of the proof the run has.
		programEnds, agentEnds bool
	}{
		{"sandbox, terminal program alive", unproven, false, false, true},
		{"sandbox, launch process alive", remain, false, true, false},
		{"--no-sandbox, terminal program alive", unproven, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := launchFinishedRun(t, tc.host)
			w := r.w
			w.writeTerminalFile(r.first, "finished", "")
			if tc.programEnds {
				r.endProgram()
			}
			if tc.agentEnds {
				w.agentExits(r.first.LaunchID)
			}
			recordBefore := w.recordsText()
			remove := "herdr-core rm " + r.first.Terminal.Address

			res, run := w.refineJSON(r.repo, "42", r.extra...)

			requireRefine(t, res, run, "unknown", 1)
			if res.Verdict != "unknown" || res.Recovery == nil || !strings.Contains(*res.Recovery, remove) {
				got := "null"
				if res.Recovery != nil {
					got = *res.Recovery
				}
				t.Errorf("verdict %q, recovery %q; want unknown and a line with %q", res.Verdict, got, remove)
			}

			human := w.refine(r.repo, "42", r.extra...)

			_, recovery, found := strings.Cut(human.stderr, "\nrecovery: ")
			if human.code != 1 || human.stdout != "" || !strings.HasPrefix(human.stderr, "cenci run: unknown: "+tc.reason+"\n") ||
				!found || !strings.Contains(recovery, remove) {
				t.Errorf("human output = exit %d, stdout %q, stderr %q; want exit 1, the reason %q and a recovery line with %q on stderr", human.code, human.stdout, human.stderr, tc.reason, remove)
			}
			if n := w.launches(); n != 1 {
				t.Errorf("launches = %d, want 1: nothing launches on unknown", n)
			}
			if got := w.recordsText(); got != recordBefore {
				t.Errorf("the record changed:\n%s\nwas:\n%s", got, recordBefore)
			}

			w.writeTerminalFile(r.first, "gone", "") // herdr-core rm
			r.endProgram()
			if !tc.agentEnds && w.processCarries(r.first.LaunchID) {
				w.agentExits(r.first.LaunchID)
			}
			r.requireRelaunch(t)
		})
	}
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
	if res.Terminal.Name != w.terminalName(42) || res.Recovery == nil {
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

	if res.code != 0 || !strings.Contains(res.stdout, "--label cenci="+w.terminalName(42)+" --label "+widgetsLabel+" --label cenci.agent=claude --") ||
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

// requireTmuxUntouched asserts the world's fake tmux was never invoked.
func requireTmuxUntouched(t *testing.T, w *refineWorld) {
	t.Helper()
	if data, err := os.ReadFile(w.tmuxLog); err == nil && len(data) != 0 {
		t.Errorf("tmux was invoked: %q", data)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

// #1800: `cenci run refine <n>` with no --backend, --session or Remote Control
// launches on Herdr Core and never touches tmux, whatever terminal it runs in. The
// launch is tracked: a repeat finds the run and launches nothing.
func TestRunWithoutBackendLaunchesOnHerdrCoreNeverTmux(t *testing.T) {
	w := newRefineWorld(t, "herdr")
	repo := w.repo("widgets", "acme/widgets")
	args := []string{"run", "refine", "42", "--dir", repo}

	first := execCenci(t, w.env, args...)

	if first.code != 0 || first.stdout != "t1\n" || first.stderr != "" {
		t.Fatalf("first run = exit %d, stdout %q, stderr %q; want exit 0 and only the terminal address", first.code, first.stdout, first.stderr)
	}
	if runs := herdrRunCalls(w); len(runs) != 1 {
		t.Fatalf("herdr-core run calls = %q, want exactly one", runs)
	}
	name := w.terminalName(42)

	second := execCenci(t, w.env, args...)

	if second.code != 0 || second.stderr != "" || !strings.HasPrefix(second.stdout, "active: "+name+"\n") || !strings.Contains(second.stdout, "herdr-core attach t1") {
		t.Errorf("repeat = exit %d, stdout %q, stderr %q; want exit 0 and `active: %s` with the attach line", second.code, second.stdout, second.stderr, name)
	}
	if runs := herdrRunCalls(w); len(runs) != 1 {
		t.Errorf("herdr-core run calls after the repeat = %d, want still 1", len(runs))
	}
	requireTmuxUntouched(t, w)
}

// #1800: a dry run with no --backend names Herdr Core and the repo-scoped terminal,
// without --name or a launch ID, and reserves and spawns nothing.
func TestRunWithoutBackendDryRunNamesTheRepoScopedTerminalReadOnly(t *testing.T) {
	w := newRefineWorld(t, "herdr")
	repo := w.repo("widgets", "acme/widgets")

	res := execCenci(t, w.env, "run", "refine", "42", "--dry-run", "--dir", repo)

	const name = "42-refine-d782c874"
	if res.code != 0 || res.stderr != "" || !strings.HasPrefix(res.stdout, "backend: herdr\nterminal: "+name+"\n") ||
		!strings.Contains(res.stdout, "--label cenci="+name+" ") {
		t.Errorf("dry run = exit %d, stdout %q, stderr %q; want the herdr backend and the terminal %s", res.code, res.stdout, res.stderr, name)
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
	requireTmuxUntouched(t, w)
}

// #1800: an ordinary launch that finds its run unprovable exits 1 with one fixed,
// path-free reason and the recovery line on stderr, and launches nothing again.
func TestRunOrdinaryUnknownLaunchExitsOne(t *testing.T) {
	w := newRefineWorld(t, "herdr")
	repo := w.repo("widgets", "acme/widgets")
	if first := w.byConfig(repo, "42"); first.code != 0 {
		t.Fatalf("first run = exit %d, stderr %q", first.code, first.stderr)
	}
	w.backendDown()

	res := w.byConfig(repo, "42")

	if res.code != 1 || res.stdout != "" || !strings.HasPrefix(res.stderr, "cenci run: unknown: ") ||
		!strings.Contains(res.stderr, "\nrecovery: close the terminal named \""+w.terminalName(42)+"\"") {
		t.Errorf("repeat = exit %d, stdout %q, stderr %q; want exit 1, no stdout, the unknown reason and the recovery line", res.code, res.stdout, res.stderr)
	}
	if strings.Contains(res.stderr, repo) || strings.Contains(res.stderr, w.stateHome) {
		t.Errorf("stderr %q names a path, want a fixed reason", res.stderr)
	}
	if n := w.launches(); n != 1 {
		t.Errorf("launches = %d, want still 1: nothing launches on unknown", n)
	}
}

// #1800: a git that cannot answer about the origin refuses a numbered built-in launch
// with exit 1 and one fixed, path-free line, before anything is reserved or spawned.
func TestRunUnreadableOriginRefusesWithExitOne(t *testing.T) {
	w := newRefineWorld(t, "herdr")
	repo := w.repo("widgets", "acme/widgets")
	writeFakeGit(t, w.binDir, gitKilled)

	res := execCenci(t, w.env, "run", "refine", "42", "--dir", repo)

	const want = "cenci run: the repository's origin remote could not be read, so this run cannot be tracked; try again\n"
	if res.code != 1 || res.stdout != "" || res.stderr != want {
		t.Errorf("run = exit %d, stdout %q, stderr %q; want exit 1, no stdout and exactly %q", res.code, res.stdout, res.stderr, want)
	}
	if calls := w.backendCalls(); len(calls) != 0 {
		t.Errorf("herdr-core calls = %q, want none", calls)
	}
	if _, err := os.Stat(filepath.Join(w.stateHome, "cenci")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the refused launch touched the state directory: %v", err)
	}
}

// #2073: a core.worktree left in the shared config refuses the launch with git's
// own error and the command that removes the key.
func TestRunLeftoverCoreWorktreeNamesTheUnsetCommand(t *testing.T) {
	w := newRefineWorld(t, "herdr")
	repo, err := filepath.EvalSymlinks(w.repo("widgets", "acme/widgets"))
	if err != nil {
		t.Fatal(err)
	}
	initGitRepoWithCommitForCLITest(t, repo)
	runGit(t, repo, "worktree", "add", "-q", filepath.Join(t.TempDir(), "linked"))
	config := filepath.Join(repo, ".git", "config")
	runGit(t, "/", "config", "--file", config, "core.worktree", filepath.Join(t.TempDir(), "gone", "worktree"))

	// Flags come first: words after the ticket number are ticket text.
	res := execCenci(t, w.env, "run", "--dry-run", "--dir", repo, "refine", "1")

	if res.code != 1 || res.stdout != "" {
		t.Errorf("run = exit %d, stdout %q; want exit 1 and no stdout", res.code, res.stdout)
	}
	for _, want := range []string{"fatal: ", "core.worktree", "git -C / config --file '" + config + "' --unset core.worktree"} {
		if !strings.Contains(res.stderr, want) {
			t.Errorf("stderr = %q, want it to contain %q", res.stderr, want)
		}
	}
}

// #1645 AC1: inside a Herdr terminal with no --backend (Herdr is the default,
// #1800), the opt-in picks Herdr, prints the same remote-control: line and ends the
// command with the same agent argv as --backend tmux.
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
	launched := requireOneHerdrRunCall(t, w, repo, w.terminalName(42), "1")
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

	if code != 0 || stderr != "" || !strings.HasPrefix(out, "backend: herdr\nterminal: 42-implement-d782c874\n") {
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
	scenarioRefineAndImplementAreSeparateRuns(t, "herdr", formRemoteControl)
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
	writeFakeGit(t, dir, gitNotARepo)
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
	writeFakeGit(t, dir, gitNotARepo)
	t.Setenv("TMUX_TMPDIR", dir)
	t.Setenv("HC_TERMINAL_ID", "t42")
	t.Setenv("HC_TERMINAL_SOCKET", "/private/core.sock")
	// Herdr Core is the default whatever the caller's terminal (#1800); only an
	// explicit tmux request selects tmux: --backend tmux, or --session / --tmux-socket
	// alone, which is how babysit (#1682 moves it) still launches.
	for _, test := range []struct {
		name, program, tmux, pane string
		flags                     []string
		wantHerdr                 bool
	}{
		{"board action", "ghostty", "", "", nil, true},
		{"explicit session", "ghostty", "", "", []string{"--session", "work"}, false},
		{"explicit socket", "ghostty", "", "", []string{"--tmux-socket="}, false},
		{"explicit backend", "ghostty", "", "", []string{"--backend", "tmux"}, false},
		{"babysit's argv", "ghostty", "", "", []string{"--agent", "claude", "--session", "work", "--unattended"}, false},
		{"unattended", "ghostty", "", "", []string{"--unattended"}, true},
		{"inner tmux", "tmux", "/tmp/test-sock,123,0", "%1", nil, true},
		{"Core started inside tmux", "ghostty", "/tmp/test-sock,123,0", "%1", nil, true},
		{"pane only", "", "", "%1", nil, true},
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
	writeFakeGit(t, binDir, gitNotARepo)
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

// #2101: a host Codex ci-repair runs under `cenci format-stream`, so it names two
// executables. Core has its own PATH, so it receives both as absolute paths, and
// the adapter probe runs the Codex one, never the formatter.
func TestRunHerdrHostCodexCIRepairResolvesBothCommands(t *testing.T) {
	for _, tc := range []struct{ name, command string }{
		{"codex from PATH", ""},
		{"codex relative to --dir", "./local-codex"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			binDir, repo := filepath.Join(dir, "bin"), filepath.Join(dir, "client repo")
			for _, d := range []string{binDir, repo} {
				if err := os.Mkdir(d, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", binDir)
			t.Setenv("HOME", dir)
			t.Setenv("CODEX_HOME", "")
			t.Setenv("CENCI_SANDBOX", "1")
			t.Setenv("CENCI_ATTENDED", "")
			writeFakeGit(t, binDir, gitNotARepo)
			log, probes := filepath.Join(dir, "core-args"), filepath.Join(dir, "probes")
			t.Setenv("CORE_ARGS", log)
			t.Setenv("PROBES", probes)
			exectest.WriteExecutable(t, filepath.Join(binDir, "herdr-core"), `#!/bin/sh
printf '%s\0' "$@" > "$CORE_ARGS"
echo '{"address":"t1"}'
`)
			exectest.WriteExecutable(t, filepath.Join(binDir, "cenci"), "#!/bin/sh\nexit 0\n")
			codex, config := filepath.Join(binDir, "codex"), filepath.Join(dir, "absent.json")
			if tc.command != "" {
				codex = filepath.Join(repo, "local-codex")
				config = writeRunConfig(t, `{"agents":{"codex":{"command":"`+tc.command+`"}}}`)
			}
			exectest.WriteExecutable(t, codex, `#!/bin/sh
printf '%s\n' "$*" >> "$PROBES"
echo '{"installed":[{"pluginId":"cenci@cenci","version":"1","installed":true,"enabled":true}]}'
`)
			adapter := filepath.Join(dir, ".codex", "plugins/cache/cenci/cenci/1/skills/ci-repair/codex.md")
			if err := os.MkdirAll(filepath.Dir(adapter), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(adapter, []byte("procedure"), 0o600); err != nil {
				t.Fatal(err)
			}

			cmd := exec.Command(binaryPath, "run", "ci-repair", "42", "--backend", "herdr", "--no-sandbox", "--agent", "codex",
				"--dir", repo, "--config", config)
			cmd.Dir = dir
			if out, err := cmd.CombinedOutput(); err != nil || string(out) != "t1\n" {
				t.Fatalf("run = %v, output %q", err, out)
			}

			probed, err := os.ReadFile(probes)
			if err != nil || string(probed) != "plugin list --json\n" {
				t.Errorf("codex calls = %q (%v), want exactly the adapter probe", probed, err)
			}
			data, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Split(string(bytes.TrimSuffix(data, []byte{0})), "\x00")
			want := []string{filepath.Join(binDir, "cenci"), "format-stream", "--agent", "codex", "--", codex, "exec", "--json", "$cenci:ci-repair 42"}
			if len(got) < len(want) || !slices.Equal(got[len(got)-len(want):], want) {
				t.Errorf("Core argv = %q, want it to end with %q", got, want)
			}
		})
	}
}

// attentionArgs is the `cenci run` command line babysit gives an attention
// launch on Core, which is untracked.
func attentionArgs(repo string) []string {
	return []string{"run", "babysit-attention", "42 CI retry cap reached", "--backend", "herdr",
		"--dir", repo, "--repo", "acme/widgets", "--unattended"}
}

// #2125: an untracked launch that may have opened a terminal exits 3, the only
// signal babysit gets. A refusal with its own status, and a launcher that never
// started, exit 1. The stderr text is the same either way. The timeout case runs
// the real 30-second bound.
func TestRunHerdrUntrackedUncertainLaunchExitsThree(t *testing.T) {
	for _, tc := range []struct {
		name, script, ctl, stderr string
		code                      int
	}{
		{"ended by a signal", "#!/bin/sh\nkill -KILL $$\n", "", "launching Herdr terminal", 3},
		{"past the launch timeout", "#!/bin/sh\nexec sleep 60\n", "", "unknown Herdr Core launch status", 3},
		{"pipes left open", "#!/bin/sh\nsleep 5 &\necho '{\"address\":\"t1\"}'\n", "", "unknown Herdr Core launch status", 3},
		{"unreadable receipt", "", "bad-receipt", "invalid Herdr Core launch receipt", 3},
		{"refused by Core", "#!/bin/sh\necho 'core server unavailable' >&2\nexit 9\n", "", "core server unavailable", 1},
		{"never started", "#!/no/such/interpreter\n", "", "launching Herdr terminal", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newRefineWorld(t, "herdr")
			repo := w.repo("widgets", "acme/widgets")
			if tc.script != "" {
				w.install("herdr-core", tc.script, w.coreLog)
			}
			if tc.ctl != "" {
				w.ctl(tc.ctl)
			}

			res := execCenci(t, w.env, attentionArgs(repo)...)

			if res.code != tc.code || res.stdout != "" || !strings.Contains(res.stderr, tc.stderr) {
				t.Errorf("run = exit %d, stdout %q, stderr %q; want exit %d, no stdout and %q", res.code, res.stdout, res.stderr, tc.code, tc.stderr)
			}
			w.requireNoRecords()
		})
	}
}

// The terminal exists once Core has answered, so an address that cannot be
// written exits 3 too.
func TestRunHerdrUntrackedUnwrittenAddressExitsThree(t *testing.T) {
	full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Skipf("no /dev/full to fail the write with: %v", err)
	}
	t.Cleanup(func() { _ = full.Close() })
	w := newRefineWorld(t, "herdr")
	repo := w.repo("widgets", "acme/widgets")
	cmd := exec.Command(binaryPath, attentionArgs(repo)...)
	var stderr bytes.Buffer
	cmd.Env, cmd.Stdout, cmd.Stderr = w.env, full, &stderr

	err = cmd.Run()

	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 3 || !strings.Contains(stderr.String(), "no space left on device") {
		t.Errorf("run = %v, stderr %q; want exit 3 naming the failed write", err, stderr.String())
	}
	if n := w.launches(); n != 1 {
		t.Errorf("launches = %d, want the one terminal", n)
	}
}

const (
	coreHolder  = "0123456789abcdef01234567"
	otherHolder = "89abcdef0123456789abcdef"
	coreLaunch  = "fedcba9876543210fedcba9876543210"
)

// coreName is the Core terminal name of a PR run of acme/widgets.
func coreName(kind capacity.Kind, pr int) string {
	return refinerun.Key{Repo: "acme/widgets", Issue: pr, Workflow: string(kind)}.TerminalName()
}

// coreEntry is the reserved ledger entry of a Core worker of acme/widgets PR pr.
func coreEntry(holder string, kind capacity.Kind, pr int) capacity.Entry {
	now := time.Now().UTC()
	return capacity.Entry{
		HolderID: holder, Kind: kind, Repo: "acme/widgets", Ticket: pr, LauncherPID: os.Getpid(),
		Socket: capacity.CoreSocket, Window: coreName(kind, pr), LaunchID: coreLaunch,
		State: capacity.StateReserved, CreatedAt: now, UpdatedAt: now,
	}
}

// seedCapacity stores entries as the capacity ledger and returns a reader of it.
func (w *refineWorld) seedCapacity(entries ...capacity.Entry) (read func() string) {
	w.t.Helper()
	data, err := json.Marshal(map[string]any{"schema": 4, "entries": append([]capacity.Entry{}, entries...), "waits": []capacity.Wait{},
		"quota": capacity.LedgerQuota{}, "handoffs": []capacity.Handoff{}})
	if err != nil {
		w.t.Fatal(err)
	}
	path := seedLedgerFile(w.t, w.stateHome, string(data))
	return func() string {
		got, err := os.ReadFile(path)
		if err != nil {
			w.t.Fatal(err)
		}
		return string(got)
	}
}

// superviseWidgets42 stores a live babysit supervisor of acme/widgets PR 42. An
// empty session is a Core-armed one: no tmux launch target. It is needs-input, which
// is live with no process, so only the missing target lets its launch through.
func (w *refineWorld) superviseWidgets42(session string) {
	w.t.Helper()
	status, target := "needs-input", ""
	if session != "" {
		status, target = "arming", `,"launchSession":"`+session+`"`
	}
	sum := sha256.Sum256([]byte("acme/widgets"))
	path := filepath.Join(w.stateHome, "cenci", "babysit", hex.EncodeToString(sum[:6])+"-42.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		w.t.Fatal(err)
	}
	state := `{"repo":"acme/widgets","pr":"42","status":"` + status + `","updatedAt":"` + time.Now().UTC().Format(time.RFC3339) + `"` + target + `}`
	if err := os.WriteFile(path, []byte(state), 0o600); err != nil {
		w.t.Fatal(err)
	}
}

// P74 and the legacy check: the launching supervisor's own reservation starts its
// Core repair under the reservation's launch ID; every other claim on the pull
// request, and every holder ID that is not this run's reservation, launches
// nothing. The holder ID never leaves the `cenci run` argv.
func TestRunHerdrReservationLaunchesOnlyTheCallersOwnRepair(t *testing.T) {
	own := coreEntry(coreHolder, capacity.KindCIRepair, 42)
	confirmed := own
	confirmed.State = capacity.StateConfirmed
	tmuxWorker := coreEntry(otherHolder, capacity.KindCIRepair, 42)
	tmuxWorker.Socket = "/tmp/tmux-1000/cenci"
	// The slot is judged by probing its Window, so it must name this run's terminal.
	renamed := own
	renamed.Window = "42-ci-repair"
	for _, tc := range []struct {
		name, session string
		entries       []capacity.Entry
		state, runner string
	}{
		{"own reservation, Core-armed supervisor", "", []capacity.Entry{own}, "launched", "ci-repair"},
		{"another Core worker also holds the PR", "", []capacity.Entry{own, coreEntry(otherHolder, capacity.KindMergeRepair, 42)}, "active", "worker"},
		{"own reservation already confirmed", "", []capacity.Entry{confirmed}, "unknown", "ci-repair"},
		{"holder naming another terminal", "", []capacity.Entry{renamed}, "unknown", "ci-repair"},
		{"holder of another PR", "", []capacity.Entry{coreEntry(coreHolder, capacity.KindCIRepair, 7)}, "unknown", "ci-repair"},
		{"holder of another repair kind", "", []capacity.Entry{coreEntry(coreHolder, capacity.KindMergeRepair, 42)}, "unknown", "ci-repair"},
		{"holder not in the ledger", "", nil, "unknown", "ci-repair"},
		{"tmux worker on the same PR", "", []capacity.Entry{tmuxWorker}, "unknown", "worker"},
		{"tmux supervisor on the same PR", "cenci", []capacity.Entry{own}, "unknown", "ci-repair"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newFormWorld(t, "herdr", formOrdinary)
			w.workflow = "ci-repair"
			w.install("herdr-core", strings.Replace(refineFakeHerdrCore, "#!/bin/sh\n", "#!/bin/sh\nenv >> @CTL@/core-env\n", 1), w.coreLog)
			repo := w.repo("widgets", "acme/widgets")
			w.superviseWidgets42(tc.session)
			ledger := w.seedCapacity(tc.entries...)
			before := ledger()

			res, run := w.refineJSON(repo, "42", "--unattended", "--reservation", coreHolder)

			code := 0
			if tc.state == "unknown" {
				code = 1
			}
			requireRefine(t, res, run, tc.state, code)
			if res.Runner != tc.runner {
				t.Errorf("runner = %q, want %q", res.Runner, tc.runner)
			}
			if tc.session != "" && (res.Recovery == nil || !strings.Contains(*res.Recovery, "cenci babysit stop 42")) {
				t.Errorf("recovery = %v, want the supervisor to stop", res.Recovery)
			}
			if got := ledger(); got != before {
				t.Errorf("the ledger changed: %s", got)
			}
			if tc.state != "launched" {
				if n := w.launches(); n != 0 {
					t.Errorf("launches = %d, want none", n)
				}
				w.requireNoRecords()
				return
			}
			if n := w.launches(); n != 1 || res.LaunchID != coreLaunch {
				t.Errorf("launches = %d, launch ID %q; want 1 with the reservation's %q", n, res.LaunchID, coreLaunch)
			}
			env, err := os.ReadFile(filepath.Join(w.ctlDir, "core-env"))
			if err != nil || len(env) == 0 {
				t.Fatalf("herdr-core environment = %q, %v", env, err)
			}
			for place, text := range map[string]string{
				"the herdr-core argv": w.launchedArgv(), "the herdr-core environment": string(env),
				"the run record": w.recordsText(), "stdout": run.stdout, "stderr": run.stderr,
			} {
				if strings.Contains(text, coreHolder) {
					t.Errorf("%s carries the holder ID: %q", place, text)
				}
			}
		})
	}
}

// --reservation is for a tracked Herdr Core launch: anything else is a usage error
// before anything is spawned or reserved, and the value is never echoed.
func TestRunHerdrReservationIsRefusedOutsideATrackedCoreLaunch(t *testing.T) {
	for name, args := range map[string][]string{
		"malformed holder":   {"ci-repair", "42", "--reservation", "not-a-holder"},
		"empty holder":       {"ci-repair", "42", "--reservation="},
		"tmux backend":       {"ci-repair", "42", "--reservation", coreHolder, "--backend", "tmux", "--session", refineSession},
		"tmux by --session":  {"ci-repair", "42", "--reservation", coreHolder, "--session", refineSession},
		"untracked launch":   {"ci-repair", "tidy", "the", "readme", "--reservation", coreHolder},
		"untracked, dry run": {"ci-repair", "tidy", "--reservation", coreHolder, "--dry-run"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newRefineWorld(t, "herdr")
			repo := w.repo("widgets", "acme/widgets")

			res := execCenci(t, w.env, append(append([]string{"run"}, args...), "--dir", repo)...)

			requireOneLineUsageError(t, res.stderr, res.code, w.backendCalls(), "--reservation")
			if res.stdout != "" || strings.Contains(res.stderr, coreHolder) || strings.Contains(res.stderr, "not-a-holder") {
				t.Errorf("stdout %q, stderr %q; want no output and no echoed value", res.stdout, res.stderr)
			}
			w.requireNoRecords()
		})
	}
}

// logOrigin puts a git in the world that records every origin lookup, then runs
// onRead, else the real git. It returns the recorded lookups.
func (w *refineWorld) logOrigin(onRead string) func() string {
	w.t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		w.t.Fatal(err)
	}
	log := filepath.Join(w.ctlDir, "origin-reads")
	w.install("git", "#!/bin/sh\ncase \"$*\" in *'remote get-url'*) echo read >> @LOG@; "+onRead+" ;; esac\nexec "+
		exectest.ShellQuote(git)+" \"$@\"\n", log)
	return func() string {
		data, err := os.ReadFile(log)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			w.t.Fatal(err)
		}
		return string(data)
	}
}

// #2124: --repo names the run, whatever the checkout's origin says.
func TestRunHerdrRepoFlagNamesTheRunWhateverOriginSays(t *testing.T) {
	for _, tc := range []struct{ name, origin, onRead string }{
		{"another repository", "https://github.com/team/other.git", ":"},
		{"missing origin", "", ":"},
		{"unreadable origin", "https://github.com/team/other.git", "kill -9 $$"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newFormWorld(t, "herdr", formOrdinary)
			w.workflow = "ci-repair"
			repo := remoteControlRepo(t, "target", tc.origin)
			reads := w.logOrigin(tc.onRead)

			res, run := w.refineJSON(repo, "7", "--repo", "acme/widgets")

			requireRefine(t, res, run, "launched", 0)
			name := w.terminalName(7)
			if res.Repo != "acme/widgets" || res.Terminal.Name != name {
				t.Errorf("result repo %q, terminal %q; want acme/widgets and %s", res.Repo, res.Terminal.Name, name)
			}
			if records := w.recordsText(); !strings.Contains(records, `"acme/widgets"`) || strings.Contains(records, "team/other") {
				t.Errorf("records = %s, want the named repository", records)
			}
			argv := w.launchedArgv()
			for _, want := range []string{"cenci=" + name, widgetsLabel, "CENCI_RUN_REPO=acme/widgets", "GH_REPO=acme/widgets"} {
				if !strings.Contains(argv, want) {
					t.Errorf("herdr-core argv = %q, want %q", argv, want)
				}
			}
			if got := reads(); got != "" {
				t.Errorf("origin reads = %q, want none", got)
			}
		})
	}
}

// #2124: with --repo no launch step reads origin, whatever decides it: the
// tracking decision, the Remote Control check or the board label.
func TestRunHerdrRepoFlagReadsNoOrigin(t *testing.T) {
	for _, tc := range []struct {
		name, backend string
		args          []string
	}{
		{"tracked ci-repair", "herdr", []string{"ci-repair", "7"}},
		{"untracked babysit-attention", "herdr", []string{"babysit-attention", "7"}},
		{"refine --remote-control", "herdr", []string{"refine", "7", "--remote-control"}},
		{"refine --remote-control on tmux", "tmux", []string{"refine", "7", "--remote-control", "--session", refineSession}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newRefineWorld(t, tc.backend)
			repo := w.repo("other", "team/other")
			reads := w.logOrigin(":")

			res := execCenci(t, w.env, append(append([]string{"run"}, tc.args...), "--repo", "acme/widgets", "--dir", repo)...)

			if res.code != 0 {
				t.Fatalf("run = exit %d, stdout %q, stderr %q", res.code, res.stdout, res.stderr)
			}
			if got := reads(); got != "" {
				t.Errorf("origin reads = %q, want none", got)
			}
			if tc.backend == "tmux" {
				calls := w.newWindowCalls()
				if len(calls) != 1 || !strings.Contains(strings.Join(calls[0], " "), "CENCI_RUN_REPO=acme/widgets GH_REPO=acme/widgets") {
					t.Errorf("new-window calls = %q, want one carrying the repository", calls)
				}
				return
			}
			if runs := herdrRunCalls(w); len(runs) != 1 || !slices.Contains(runs[0], widgetsLabel) {
				t.Errorf("herdr-core run calls = %q, want one labelled with the named repository", runs)
			}
		})
	}
}

// #2124: a malformed or empty --repo is a usage error that echoes nothing.
func TestRunMalformedRepoFlagIsAUsageError(t *testing.T) {
	for _, value := range []string{"", "zzsecret", "zzsecret/widgets/extra", "-zzsecret/widgets", "zzsecret/..", "zz secret/widgets", "zzsecret/widgets\nx"} {
		t.Run(strconv.Quote(value), func(t *testing.T) {
			w := newRefineWorld(t, "herdr")
			repo := w.repo("widgets", "acme/widgets")

			res := execCenci(t, w.env, "run", "ci-repair", "7", "--repo="+value, "--dir", repo)

			requireOneLineUsageError(t, res.stderr, res.code, w.backendCalls(), "--repo")
			if res.stdout != "" || strings.Contains(res.stderr, "secret") {
				t.Errorf("stdout %q, stderr %q; want no output and no echoed value", res.stdout, res.stderr)
			}
			w.requireNoRecords()
		})
	}
}

// #2124: the record stores the cleaned Core endpoint, and the launch and the
// duplicate-name probe go to it. An endpoint that does not resolve stays empty
// and nothing is pinned.
func TestRunHerdrRecordsTheCoreEndpointAndPinsTheLaunch(t *testing.T) {
	for _, tc := range []struct{ name, socket, stored, child string }{
		{"unclean", "/tmp/cenci-core/./run//core.sock", "/tmp/cenci-core/run/core.sock", "/tmp/cenci-core/run/core.sock"},
		{"relative", "relative/core.sock", "", "relative/core.sock"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newFormWorld(t, "herdr", formOrdinary)
			w.workflow = "ci-repair"
			w.install("herdr-core", strings.Replace(refineFakeHerdrCore, "#!/bin/sh\n",
				"#!/bin/sh\necho \"$1 ${HC_SOCKET-unset}\" >> @CTL@/core-sockets\n", 1), w.coreLog)
			w.env = append(w.env, "HC_SOCKET="+tc.socket)
			repo := w.repo("widgets", "acme/widgets")
			sockets := func() []string {
				data, err := os.ReadFile(filepath.Join(w.ctlDir, "core-sockets"))
				if err != nil {
					t.Fatal(err)
				}
				return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
			}

			res, run := w.refineJSON(repo, "7")

			requireRefine(t, res, run, "launched", 0)
			if records := w.recordsText(); !strings.Contains(records, `"socket":"`+tc.stored+`"`) {
				t.Errorf("records = %s, want socket %q", records, tc.stored)
			}
			// The launch, then Confirm's read of the terminal.
			if got, want := sockets(), []string{"--json " + tc.child, "get " + tc.child}; !slices.Equal(got, want) {
				t.Errorf("herdr-core calls and HC_SOCKET = %q, want %q", got, want)
			}

			// Another run of the same repository number finds its name held by a live
			// terminal no record tracks.
			taken := filepath.Join(w.fakeDir, "term.9")
			if err := os.MkdirAll(taken, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(taken, "name"), []byte(w.terminalName(8)), 0o644); err != nil {
				t.Fatal(err)
			}
			before := len(sockets())

			refused := w.refine(repo, "8")

			if refused.code != 1 || !strings.Contains(refused.stderr, "already used by a live Herdr Core terminal") {
				t.Fatalf("refused launch = exit %d, stderr %q", refused.code, refused.stderr)
			}
			if got, want := sockets()[before:], []string{"--json " + tc.child, "get " + tc.child}; !slices.Equal(got, want) {
				t.Errorf("refused launch's herdr-core calls and HC_SOCKET = %q, want %q", got, want)
			}
		})
	}
}

// P75: each PR workflow reports one result object in every state.
//
// #2124: the record keeps the Core endpoint and no state prints it.
func TestRunHerdrJSONReportsEveryPRWorkflow(t *testing.T) {
	const socket = "/tmp/cenci-core/core.sock"
	for _, workflow := range []string{"ci-repair", "merge-repair", "babysit-review"} {
		t.Run(workflow, func(t *testing.T) {
			w := newFormWorld(t, "herdr", formOrdinary)
			w.workflow = workflow
			w.env = append(w.env, "HC_SOCKET="+socket)
			repo := w.repo("widgets", "acme/widgets")
			w.ctl("hold-launch")
			t.Cleanup(func() { w.clearCtl("hold-launch") })
			done := make(chan cenciRun, 1)
			go func() { done <- execCenci(t, w.env, w.refineArgs(repo, "42", "--json")...) }()
			waitForFile(t, filepath.Join(w.ctlDir, "launch-entered"), 15*time.Second)

			step := func(state string, code int) {
				t.Helper()
				res, run := w.refineJSON(repo, "42")
				requireRefine(t, res, run, state, code)
				if res.Runner != workflow || res.Workflow != workflow {
					t.Errorf("%s result = %+v, want runner and workflow %q", state, res, workflow)
				}
				if res.Terminal.Socket != "" || !strings.Contains(w.recordsText(), `"socket":"`+socket+`"`) {
					t.Errorf("%s terminal socket = %q, want it empty while the record stores %s", state, res.Terminal.Socket, socket)
				}
			}
			step("starting", 0)
			w.clearCtl("hold-launch")
			select {
			case run := <-done:
				res := decodeRefineResult(t, run)
				requireRefine(t, res, run, "launched", 0)
				if res.Terminal.Socket != "" {
					t.Errorf("launched terminal socket = %q, want it empty", res.Terminal.Socket)
				}
			case <-time.After(30 * time.Second):
				t.Fatal("the launching call never finished")
			}
			step("active", 0)
			w.backendDown()
			step("unknown", 1)
		})
	}
}
