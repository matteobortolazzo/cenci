package run

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
)

// #1778: a Herdr launch started in a Herdr app terminal carries that terminal's
// herdr.space label, so the app opens the new terminal as a tab of the same space.
// These tests run the real herdr.SpaceOf against a fake herdr-core on PATH, so the
// `get <address> --json` call, its reply shape and the launch argv are all real; the
// Opts.HerdrSpace seam has its own tests below.

const (
	spaceCaller = "t7" // the calling terminal's address, $HC_TERMINAL_ID
	spaceLabel  = "herdr.space=s3"
)

// labelsReply is what herdr-core 0.1.23 prints for `get <address> --json` of the
// calling terminal: the full terminal record, labels as an object of strings
// (recorded from the real binary by TestHerdrCoreSpaceLabel).
func labelsReply(labels map[string]string) string {
	data, err := json.Marshal(map[string]any{"address": spaceCaller, "state": "live", "labels": labels})
	if err != nil {
		panic(err)
	}
	return string(data)
}

// newSpaceWorld is a Herdr world whose fake herdr-core answers `get` with the
// shell fragment getTail (it runs after the argv is logged) and every other call,
// `run` included, with the launch receipt t1a2. $HC_TERMINAL_ID is left empty:
// spaceLaunch sets it for the launches that are started inside the terminal.
func newSpaceWorld(t *testing.T, getTail string) *herdrWorld {
	t.Helper()
	return newHerdrWorldScript(t, "if [ \"$1\" = get ]; then\n"+getTail+"\nfi\nprintf '%s' '{\"address\":\"t1a2\"}'\nexit 0\n")
}

// replyTail serves reply byte for byte, so a hostile reply is never re-parsed by
// the fake's own shell.
func replyTail(t *testing.T, reply string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "reply.json")
	if err := os.WriteFile(file, []byte(reply), 0o600); err != nil {
		t.Fatal(err)
	}
	return "cat " + exectest.ShellQuote(file) + "\nexit 0"
}

// runArgvs are the argv of every `herdr-core run` call, in order.
func (h *herdrWorld) runArgvs() [][]string {
	h.t.Helper()
	var out [][]string
	for _, c := range h.calls() {
		if len(c) > 1 && c[0] == "--json" && c[1] == "run" {
			out = append(out, c)
		}
	}
	return out
}

// getCalls counts the `herdr-core get` reads.
func (h *herdrWorld) getCalls() int {
	h.t.Helper()
	n := 0
	for _, c := range h.calls() {
		if len(c) > 0 && c[0] == "get" {
			n++
		}
	}
	return n
}

// plainLaunch makes the launch an untracked one (#1800): address-review is not a
// workflow the run store keys, so repeating it launches again every time and the
// baseline and the launch under test stay comparable.
func plainLaunch(o *Opts) { o.RemoteControl, o.Workflow = false, "address-review" }

// spaceLaunch makes one plain Herdr launch, as started from the terminal at
// caller ("" for a shell outside Herdr), and returns the `run` argv it issued.
func spaceLaunch(t *testing.T, h *herdrWorld, caller string) []string {
	t.Helper()
	t.Setenv("HC_TERMINAL_ID", caller)
	before := len(h.runArgvs())
	h.out.Reset()
	h.warn.Reset()
	if _, err := h.run(plainLaunch); err != nil {
		t.Fatalf("launch from terminal %q: %v", caller, err)
	}
	runs := h.runArgvs()
	if len(runs) != before+1 {
		t.Fatalf("herdr-core run calls = %d, want %d", len(runs), before+1)
	}
	if got := h.out.String(); got != "t1a2\n" {
		t.Errorf("stdout = %q, want the terminal address only", got)
	}
	if got := h.warn.String(); got != "" {
		t.Errorf("stderr = %q, want nothing extra", got)
	}
	return runs[len(runs)-1]
}

// withSpace is argv with the space label added, where #1778 puts it: right after
// the cenci label.
func withSpace(t *testing.T, argv []string, label string) []string {
	t.Helper()
	i := slices.IndexFunc(argv, func(a string) bool { return strings.HasPrefix(a, "cenci=") })
	if i < 1 || argv[i-1] != "--label" {
		t.Fatalf("argv = %q, want a --label cenci=<terminal name>", argv)
	}
	return slices.Insert(slices.Clone(argv), i+1, "--label", label)
}

func TestHerdrLaunchInAnAppTerminalAddsOnlyTheSpaceLabel(t *testing.T) {
	h := newSpaceWorld(t, replyTail(t, labelsReply(map[string]string{"herdr.space": "s3", "herdr.tab": "tab4", "other": "x"})))
	baseline := spaceLaunch(t, h, "")

	got := spaceLaunch(t, h, spaceCaller)

	if want := withSpace(t, baseline, spaceLabel); !slices.Equal(got, want) {
		t.Errorf("argv = %q, want today's argv %q plus --label %s", got, baseline, spaceLabel)
	}
	for _, a := range got {
		if strings.Contains(a, "herdr.tab") {
			t.Errorf("argv element %q: the launch must carry no herdr.tab, so the app creates the tab", a)
		}
	}
	if n := h.getCalls(); n != 1 {
		t.Errorf("herdr-core get calls = %d, want one (the launch from outside Herdr reads nothing)", n)
	}
}

func TestHerdrLaunchReadsTheCallingTerminalByItsAddress(t *testing.T) {
	h := newSpaceWorld(t, replyTail(t, labelsReply(map[string]string{"herdr.space": "s3"})))

	spaceLaunch(t, h, spaceCaller)

	for _, c := range h.calls() {
		if len(c) > 0 && c[0] == "get" {
			if want := []string{"get", spaceCaller, "--json"}; !slices.Equal(c, want) {
				t.Errorf("lookup argv = %q, want %q", c, want)
			}
			return
		}
	}
	t.Fatal("herdr-core was never asked for the calling terminal")
}

// A Remote Control launch: the reserved launch (the second herdrArgs call, with the
// launch ID) carries the label and is still confirmed; a repeat reuses the run.
func TestHerdrRemoteControlLaunchFromAnAppTerminalCarriesTheSpaceLabelAndConfirms(t *testing.T) {
	h := newSpaceWorld(t, replyTail(t, labelsReply(map[string]string{"herdr.space": "s3"})))
	t.Setenv("HC_TERMINAL_ID", spaceCaller)

	res := h.mustRun()

	requireState(t, res, StateLaunched)
	if res.Terminal.Backend != "herdr" || res.Terminal.Address != "t1a2" {
		t.Errorf("terminal = %+v, want the confirmed Herdr address t1a2", res.Terminal)
	}
	runs := h.runArgvs()
	if len(runs) != 1 {
		t.Fatalf("herdr-core run calls = %v, want one", runs)
	}
	argv := runs[0]
	wantRun := []string{"--label", "cenci=" + rcHerdrRefineTerminal, "--label", spaceLabel,
		"--label", "cenci.repo=d782c874402305a00adcd10a58001c70", "--label", "cenci.agent=claude", "--name", rcHerdrRefineTerminal, "--", "/bin/sh", "-c"}
	if at := slices.Index(argv, "--label"); at < 0 || len(argv) < at+len(wantRun) || !slices.Equal(argv[at:at+len(wantRun)], wantRun) {
		t.Fatalf("argv = %q, want the labels and name %q", argv, wantRun)
	}
	if i := slices.Index(argv, "cenci-run"); i < 0 || argv[i+3] != rcLaunchID1 {
		t.Errorf("argv = %q, want the reserved launch ID after cenci-run", argv)
	}
	if got := h.out.String(); got != "t1a2\n" {
		t.Errorf("stdout = %q, want the address printed once, after the confirm", got)
	}

	h.live = true
	again := h.mustRun()

	requireState(t, again, StateActive)
	if again.Terminal != res.Terminal || again.LaunchID != res.LaunchID {
		t.Errorf("repeat = %+v, want the first run's terminal and launch ID %+v", again, res)
	}
	if n := h.runCalls(); n != 1 {
		t.Errorf("herdr-core run calls after the repeat = %d, want 1: the repeat starts no second terminal", n)
	}
}

// A calling terminal without a usable space, or a read that fails, launches with
// today's exact argv and exit status, and prints nothing extra.
func TestHerdrLaunchWithoutAUsableSpaceKeepsTodaysArgv(t *testing.T) {
	cases := []struct{ name, tail string }{
		{"labels without herdr.space", replyTail(t, labelsReply(map[string]string{"cenci": "7-refine"}))},
		{"no labels at all", replyTail(t, `{"address":"t7"}`)},
		{"labels as a list", replyTail(t, `{"address":"t7","labels":["herdr.space=s3"]}`)},
		{"space of another type", replyTail(t, `{"address":"t7","labels":{"herdr.space":3}}`)},
		{"unparsable reply", replyTail(t, `not json`)},
		{"reply for another terminal", replyTail(t, `{"address":"t9","labels":{"herdr.space":"s3"}}`)},
		{"empty reply", `exit 0`},
		{"get fails", `echo 'core server unavailable' >&2; exit 9`},
		{"terminal not found", `exit 3`},
		{"get killed by a signal", `kill -9 $$`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newSpaceWorld(t, tc.tail)
			baseline := spaceLaunch(t, h, "")

			got := spaceLaunch(t, h, spaceCaller)

			if !slices.Equal(got, baseline) {
				t.Errorf("argv = %q, want today's argv %q", got, baseline)
			}
			if n := h.getCalls(); n != 1 {
				t.Errorf("herdr-core get calls = %d, want the one lookup that failed", n)
			}
		})
	}
}

// A get that never answers must not hold the launch past the probe bound; it takes
// the probe's whole ProbeTimeout, so this is the one slow case.
func TestHerdrLaunchWithATimedOutLookupKeepsTodaysArgv(t *testing.T) {
	h := newSpaceWorld(t, `exec sleep 30`)
	baseline := spaceLaunch(t, h, "")

	got := spaceLaunch(t, h, spaceCaller)

	if !slices.Equal(got, baseline) {
		t.Errorf("argv = %q, want today's argv %q", got, baseline)
	}
}

func TestHerdrLaunchWithoutACallingTerminalReadsNothing(t *testing.T) {
	// $HC_TERMINAL_ID that is not a terminal address never reaches herdr-core.
	for _, caller := range []string{"", "-x", "t7;rm", "../t7", "T7", "t 7", "42-refine", "t7\n"} {
		t.Run(caller, func(t *testing.T) {
			h := newSpaceWorld(t, replyTail(t, labelsReply(map[string]string{"herdr.space": "s3"})))

			argv := spaceLaunch(t, h, caller)

			if n := h.getCalls(); n != 0 {
				t.Errorf("herdr-core get calls = %d for $HC_TERMINAL_ID %q, want none", n, caller)
			}
			if slices.Contains(argv, spaceLabel) {
				t.Errorf("argv = %q carries the label without a calling terminal", argv)
			}
		})
	}
}

// --dry-run does the same read-only lookup and prints the argv the launch would use,
// the label included, and creates nothing.
func TestHerdrDryRunPrintsTheSpaceLabelAndSpawnsNothing(t *testing.T) {
	for _, tc := range []struct {
		name         string
		remoteContol bool
	}{{"plain", false}, {"remote control", true}} {
		t.Run(tc.name, func(t *testing.T) {
			h := newSpaceWorld(t, replyTail(t, labelsReply(map[string]string{"herdr.space": "s3"})))
			dry := func(caller string) string {
				t.Setenv("HC_TERMINAL_ID", caller)
				h.out.Reset()
				if _, err := h.run(func(o *Opts) { o.DryRun, o.RemoteControl = true, tc.remoteContol }); err != nil {
					t.Fatalf("dry run from terminal %q: %v", caller, err)
				}
				return h.out.String()
			}
			baseline := dry("")

			got := dry(spaceCaller)

			cenciLabel := "--label cenci=" + rcHerdrRefineTerminal
			if want := strings.Replace(baseline, cenciLabel, cenciLabel+" --label "+spaceLabel, 1); got != want || !strings.Contains(got, cenciLabel+" --label "+spaceLabel+" ") {
				t.Errorf("dry run = %q, want the baseline %q plus --label %s", got, baseline, spaceLabel)
			}
			if n := len(h.runArgvs()); n != 0 {
				t.Errorf("herdr-core run calls = %d, want none from a dry run", n)
			}
			if n := h.getCalls(); n != 1 {
				t.Errorf("herdr-core get calls = %d, want the one read-only lookup", n)
			}
			h.requireNoRecordFile()
		})
	}
}

func TestHerdrDryRunWithoutASpacePrintsTodaysCommand(t *testing.T) {
	h := newSpaceWorld(t, `exit 9`)
	var outs []string
	for _, caller := range []string{"", spaceCaller} {
		t.Setenv("HC_TERMINAL_ID", caller)
		h.out.Reset()
		if _, err := h.run(func(o *Opts) { o.DryRun, o.RemoteControl = true, false }); err != nil {
			t.Fatalf("dry run from terminal %q: %v", caller, err)
		}
		outs = append(outs, h.out.String())
	}
	if outs[0] != outs[1] || strings.Contains(outs[1], "herdr.space") {
		t.Errorf("dry run after a failed lookup = %q, want today's %q", outs[1], outs[0])
	}
}

// The injectable seam: it is handed the calling terminal's address, its answer is
// used, and the real herdr-core is never asked.
func TestHerdrSpaceSeamReplacesTheRealLookup(t *testing.T) {
	h := newSpaceWorld(t, replyTail(t, labelsReply(map[string]string{"herdr.space": "from-core"})))
	baseline := spaceLaunch(t, h, "")
	t.Setenv("HC_TERMINAL_ID", spaceCaller)
	var asked []string
	h.out.Reset()

	_, err := h.run(func(o *Opts) {
		plainLaunch(o)
		o.HerdrSpace = func(address string) (string, bool) {
			asked = append(asked, address)
			return "s3", true
		}
	})

	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(asked, []string{spaceCaller}) {
		t.Errorf("seam calls = %q, want one call with %q", asked, spaceCaller)
	}
	runs := h.runArgvs()
	if got, want := runs[len(runs)-1], withSpace(t, baseline, spaceLabel); !slices.Equal(got, want) {
		t.Errorf("argv = %q, want %q", got, want)
	}
	if n := h.getCalls(); n != 0 {
		t.Errorf("herdr-core get calls = %d, want none: the seam replaces the lookup", n)
	}
}

func TestHerdrSpaceSeamIsNotCalledWithoutACallingTerminalOrOnTmux(t *testing.T) {
	h := newSpaceWorld(t, `exit 9`)
	called := false
	seam := func(string) (string, bool) { called = true; return "s3", true }

	t.Setenv("HC_TERMINAL_ID", "")
	if _, err := h.run(func(o *Opts) { o.RemoteControl, o.HerdrSpace = false, seam }); err != nil {
		t.Fatal(err)
	}
	if called {
		t.Error("the seam was called without $HC_TERMINAL_ID")
	}

	t.Setenv("HC_TERMINAL_ID", spaceCaller)
	if _, err := h.rcWorld.run(func(o *Opts) { o.RemoteControl, o.Backend, o.HerdrSpace = false, "tmux", seam }); err != nil {
		t.Fatal(err)
	}
	if called {
		t.Error("the seam was called for a tmux launch")
	}
}
