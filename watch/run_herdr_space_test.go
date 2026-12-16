package main_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// #1778 through the built binary: `cenci run` started from a Herdr app terminal
// (HC_TERMINAL_ID names a core terminal labelled herdr.space) passes that label to
// `herdr-core run`. The fake herdr-core answers `get tcaller --json` with the reply
// the test chose (ctl/caller-reply); the reply shape is the one the real pinned
// herdr-core prints (TestHerdrCoreSpaceLabel in internal/run).

const (
	appCaller     = "tcaller"
	appSpaceLabel = "herdr.space=s3"
)

func appReply(labels map[string]string) string {
	data, err := json.Marshal(map[string]any{"address": appCaller, "state": "live", "labels": labels})
	if err != nil {
		panic(err)
	}
	return string(data)
}

// inAppTerminal makes the world's later calls come from the Herdr app terminal
// whose `get` reply is reply ("" leaves the terminal unknown to Core).
func (w *refineWorld) inAppTerminal(reply string) {
	w.t.Helper()
	w.env = append(w.env, "HC_TERMINAL_ID="+appCaller)
	if reply != "" {
		w.writeCtl("caller-reply", reply)
	}
}

// plainArgs is a Remote-Control-free `cenci run refine` on Herdr.
func (w *refineWorld) plainArgs(repo string, extra ...string) []string {
	return append([]string{"run", "refine", "42", "--backend", "herdr", "--dir", repo}, extra...)
}

// untrackedArgs is `cenci run address-review` on Herdr: a workflow that is never
// tracked (#1800), so repeating the launch launches again and the argv stays
// comparable (a numbered refine reserves its run and the repeat reuses it).
func (w *refineWorld) untrackedArgs(repo string) []string {
	return []string{"run", "address-review", "42", "--backend", "herdr", "--dir", repo}
}

// runCalls are the `herdr-core run` argv the fake received, in order.
func (w *refineWorld) runCalls() [][]string {
	w.t.Helper()
	var out [][]string
	for _, c := range w.backendCalls() {
		if len(c) > 1 && c[0] == "--json" && c[1] == "run" {
			out = append(out, c)
		}
	}
	return out
}

// plainLaunch makes one plain launch from the terminal env and returns its result
// and the `run` argv it issued. untrackedLaunch is the same for a launch that is
// never tracked, which a test can repeat.
func (w *refineWorld) plainLaunch(env []string, repo string) (cenciRun, []string) {
	w.t.Helper()
	return w.launchOnce(env, w.plainArgs(repo))
}

func (w *refineWorld) untrackedLaunch(env []string, repo string) (cenciRun, []string) {
	w.t.Helper()
	return w.launchOnce(env, w.untrackedArgs(repo))
}

func (w *refineWorld) launchOnce(env, args []string) (cenciRun, []string) {
	w.t.Helper()
	before := len(w.runCalls())
	res := execCenci(w.t, env, args...)
	runs := w.runCalls()
	if len(runs) != before+1 {
		w.t.Fatalf("herdr-core run calls = %d, want %d; run = exit %d, stderr %q", len(runs), before+1, res.code, res.stderr)
	}
	return res, runs[len(runs)-1]
}

func appWithSpace(t *testing.T, argv []string, label string) []string {
	t.Helper()
	i := slices.Index(argv, "cenci=42-address-review")
	if i < 1 || argv[i-1] != "--label" {
		t.Fatalf("argv = %q, want a --label cenci=42-address-review", argv)
	}
	return slices.Insert(slices.Clone(argv), i+1, "--label", label)
}

func TestRunHerdrFromAppTerminalAddsOnlyTheSpaceLabel(t *testing.T) {
	w := newRefineWorld(t, "herdr")
	repo := w.repo("widgets", "acme/widgets")
	outside := w.env
	_, baseline := w.untrackedLaunch(outside, repo)
	w.inAppTerminal(appReply(map[string]string{"herdr.space": "s3", "herdr.tab": "tab4"}))

	res, got := w.untrackedLaunch(w.env, repo)

	if res.code != 0 || res.stdout != "t2\n" || res.stderr != "" {
		t.Errorf("run = exit %d, stdout %q, stderr %q; want exit 0, only the address, nothing on stderr", res.code, res.stdout, res.stderr)
	}
	if want := appWithSpace(t, baseline, appSpaceLabel); !slices.Equal(got, want) {
		t.Errorf("argv = %q, want today's argv %q plus --label %s", got, baseline, appSpaceLabel)
	}
	for _, a := range got {
		if strings.Contains(a, "herdr.tab") {
			t.Errorf("argv element %q: no herdr.tab, so the app creates the tab", a)
		}
	}
}

func TestRunHerdrRemoteControlFromAppTerminalCarriesTheSpaceLabelAndReusesTheRun(t *testing.T) {
	w := newRefineWorld(t, "herdr")
	repo := w.repo("widgets", "acme/widgets")
	w.inAppTerminal(appReply(map[string]string{"herdr.space": "s3"}))

	first := w.launchRefine(repo, "42")

	runs := w.runCalls()
	if len(runs) != 1 {
		t.Fatalf("herdr-core run calls = %q, want one", runs)
	}
	name := w.terminalName(42)
	wantRun := []string{"--label", "cenci=" + name, "--label", appSpaceLabel,
		"--label", widgetsLabel, "--label", "cenci.agent=claude", "--name", name, "--"}
	if at := slices.Index(runs[0], "--label"); at < 0 || len(runs[0]) < at+len(wantRun) || !slices.Equal(runs[0][at:at+len(wantRun)], wantRun) {
		t.Errorf("argv = %q, want the labels and name %q", runs[0], wantRun)
	}
	if first.Terminal.Address != "t1" || len(w.records()) != 1 {
		t.Errorf("terminal %+v, records %d; want the confirmed address t1 and one record", first.Terminal, len(w.records()))
	}

	again, run := w.refineJSON(repo, "42")

	requireRefine(t, again, run, "active", 0)
	if again.Terminal != first.Terminal || again.LaunchID != first.LaunchID {
		t.Errorf("repeat = %+v, want the first run %+v", again, first)
	}
	if n := w.launches(); n != 1 {
		t.Errorf("launches after the repeat = %d, want 1", n)
	}
}

// A terminal without herdr.space, a failing `get` and an unparsable reply launch
// with today's exact argv, stdout, stderr and exit status.
func TestRunHerdrFromAppTerminalWithoutAUsableSpaceKeepsTodaysLaunch(t *testing.T) {
	for _, tc := range []struct{ name, reply, ctl string }{
		{"no herdr.space label", appReply(map[string]string{"cenci": "7-refine"}), ""},
		{"no labels field", `{"address":"tcaller"}`, ""},
		{"labels as a list", `{"address":"tcaller","labels":["herdr.space=s3"]}`, ""},
		{"unparsable reply", `not json`, ""},
		{"core down, get fails", "", "core-down"},
		{"terminal unknown to core", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newRefineWorld(t, "herdr")
			repo := w.repo("widgets", "acme/widgets")
			outside := w.env
			base, baseline := w.untrackedLaunch(outside, repo)
			w.inAppTerminal(tc.reply)
			if tc.ctl != "" {
				w.ctl(tc.ctl)
			}

			res, got := w.untrackedLaunch(w.env, repo)

			if !slices.Equal(got, baseline) {
				t.Errorf("argv = %q, want today's argv %q", got, baseline)
			}
			if res.code != base.code || res.stderr != base.stderr || res.stdout != "t2\n" {
				t.Errorf("run = exit %d, stdout %q, stderr %q; want today's exit %d and stderr %q", res.code, res.stdout, res.stderr, base.code, base.stderr)
			}
		})
	}
}

// The one real-stack id matrix (the id rule itself is herdr.TestValidSpace). An id
// with quotes, `$()`, backticks, `;`, spaces, a leading `-` or non-ASCII text
// arrives verbatim as exactly one argv element, `herdr.space=<id>`, and no shell
// ever parses it; an unusable one (empty, whitespace only, control characters, over
// the byte cap) leaves today's argv.
func TestRunHerdrFromAppTerminalSpaceIdReachesHerdrCoreAsOneArgvElement(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "executed")
	launch := func(t *testing.T, id string) (baseline, got []string) {
		t.Helper()
		w := newRefineWorld(t, "herdr")
		repo := w.repo("widgets", "acme/widgets")
		outside := w.env
		_, baseline = w.untrackedLaunch(outside, repo)
		w.inAppTerminal(appReply(map[string]string{"herdr.space": id}))
		_, got = w.untrackedLaunch(w.env, repo)
		if _, err := os.Stat(marker); err == nil {
			t.Fatalf("the id %q was executed by a shell", id)
		}
		return baseline, got
	}
	for i, id := range []string{
		"a b", `s3"`, "'s3'", "$(touch " + marker + ")", "`touch " + marker + "`", "s3;touch " + marker,
		"s3 --label herdr.tab=1", "s3=x", "-s3", "s/3", "sp\u00e4ce-\u7a7a", "space_1.a-b", strings.Repeat("a", 256),
	} {
		t.Run(fmt.Sprintf("verbatim-%d", i), func(t *testing.T) {
			baseline, got := launch(t, id)

			if want := appWithSpace(t, baseline, "herdr.space="+id); !slices.Equal(got, want) {
				t.Errorf("argv = %q, want today's argv %q plus the single element %q", got, baseline, "herdr.space="+id)
			}
		})
	}
	for i, id := range []string{"", "   ", "s3\n--label\nx=y", "s3\x1b[2J", "s3\x00", strings.Repeat("a", 257)} {
		t.Run(fmt.Sprintf("dropped-%d", i), func(t *testing.T) {
			baseline, got := launch(t, id)

			if !slices.Equal(got, baseline) {
				t.Errorf("argv = %q, want today's argv %q for the unusable id %q", got, baseline, id)
			}
		})
	}
}

// --dry-run prints the label the launch would carry, after the same read-only
// lookup, and creates nothing: no run call, no record.
func TestRunHerdrDryRunFromAppTerminalPrintsTheSpaceLabelAndSpawnsNothing(t *testing.T) {
	for _, tc := range []struct {
		name  string
		extra []string
	}{{"plain", nil}, {"remote control", []string{"--remote-control"}}} {
		t.Run(tc.name, func(t *testing.T) {
			w := newRefineWorld(t, "herdr")
			repo := w.repo("widgets", "acme/widgets")
			args := append(w.plainArgs(repo, "--dry-run"), tc.extra...)
			baseline := execCenci(t, w.env, args...)
			w.inAppTerminal(appReply(map[string]string{"herdr.space": "s3"}))

			res := execCenci(t, w.env, args...)

			cenciLabel := "--label cenci=" + w.terminalName(42)
			want := strings.Replace(baseline.stdout, cenciLabel, cenciLabel+" --label "+appSpaceLabel, 1)
			if res.code != 0 || res.stderr != baseline.stderr || res.stdout != want || !strings.Contains(res.stdout, cenciLabel+" --label "+appSpaceLabel+" ") {
				t.Errorf("dry run = exit %d, stdout %q, stderr %q; want the baseline %q plus --label %s", res.code, res.stdout, res.stderr, baseline.stdout, appSpaceLabel)
			}
			if n := len(w.runCalls()); n != 0 {
				t.Errorf("herdr-core run calls = %d, want none", n)
			}
			for _, c := range w.backendCalls() {
				if len(c) == 0 || c[0] != "get" {
					t.Errorf("a dry run made the call %q, want only the read-only get", c)
				}
			}
			if _, err := os.Stat(filepath.Join(w.stateHome, "cenci")); !os.IsNotExist(err) {
				t.Errorf("the dry run touched the state directory: %v", err)
			}
		})
	}
}
