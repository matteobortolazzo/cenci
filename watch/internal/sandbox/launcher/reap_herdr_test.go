package launcher

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
)

// #1884: a Herdr launch whose terminal is gone is reaped by `cenci sandbox
// reap-orphans` and by the attach-time sweep; a live one, and every launch
// whose Core cannot answer, is never signaled.

const (
	reapHerdrSocket = "/run/user/1000/herdr-core/reap.sock"
	reapHerdrLive   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	reapHerdrDead   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	reapHerdrOther  = "cccccccccccccccccccccccccccccccc"
)

// herdrSweepRow is a scan row of a Herdr launch labelled on the test Core.
func herdrSweepRow(pid, launchID string) string {
	return pid + "\t\t" + pid + "000\t\t" + launchID + "\t" + herdr.TerminalScope(reapHerdrSocket) + "\n"
}

// writeReapFakeCore writes a fake herdr-core answering a Core snapshot: one
// live terminal, t4, labelled cenci.launch.<id> for every id in live (an
// unrelated launch's ID included by the callers); down makes Core unavailable.
func writeReapFakeCore(t *testing.T, dir, callLog string, down bool, live ...string) {
	t.Helper()
	body := "#!/bin/sh\nprintf 'herdr-core %s\\n' \"$*\" >> " + exectest.ShellQuote(callLog) + "\n"
	if down {
		body += "exit 5\n"
	} else {
		labels := make([]string, 0, len(live))
		for _, id := range live {
			labels = append(labels, `"`+herdr.LaunchLabelKey(id)+`":"1"`)
		}
		body += "case \"$1\" in\n" +
			"ls) printf '%s' '{\"terminals\":[{\"address\":\"t4\"}]}' ;;\n" +
			"get) printf '%s' " + exectest.ShellQuote(`{"address":"t4","state":"live","labels":{`+strings.Join(labels, ",")+`}}`) + " ;;\n" +
			"esac\n"
	}
	exectest.WriteExecutable(t, filepath.Join(dir, "herdr-core"), body)
}

func TestReapOrphans_HerdrLaunches(t *testing.T) {
	const container = "claude-cenci-herdrreap"
	for _, tc := range []struct {
		name          string
		down          bool
		onlyContainer string
		wantReaped    []string
	}{
		{"reap-orphans reaps the dead launch only", false, "", []string{"4001", "4002"}},
		{"the attach-time sweep reaps it too", false, container, []string{"4001", "4002"}},
		{"an unreachable Core signals nothing", true, "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, callLog := newReapSweep(t, false)
			t.Setenv("HC_SOCKET", reapHerdrSocket)
			setSweepContainers(t, container)
			setContainerScan(t, dir, container,
				herdrSweepRow("4001", reapHerdrDead),
				herdrSweepRow("4002", reapHerdrDead),
				herdrSweepRow("4003", reapHerdrLive),
			)
			writeReapFakeCore(t, dir, callLog, tc.down, reapHerdrLive, reapHerdrOther)

			stdout, stderr, err := runSweepWithTimeout(t, []string{"docker"}, tc.onlyContainer)
			if err != nil {
				t.Fatalf("reapOrphans: %v\nstderr: %s", err, stderr)
			}
			calls := readCallLog(t, callLog)
			requireNoSignals(t, calls, "4003")
			for _, pid := range tc.wantReaped {
				if !strings.Contains(stdout, reapedLine(container, pid, "")) {
					t.Errorf("pid %s of the dead launch was not reaped:\n%s", pid, stdout)
				}
				if len(signalsTo(calls, pid)) == 0 {
					t.Errorf("pid %s of the dead launch was never signaled", pid)
				}
			}
			if tc.wantReaped == nil {
				requireNoSignals(t, calls, "4001", "4002")
				note := "Note: 3 Herdr launch process(es) in container " + container + " could not be checked against Herdr Core"
				if !strings.Contains(stdout, note) {
					t.Errorf("missing %q:\n%s", note, stdout)
				}
				if strings.Contains(stdout, "No orphaned processes found.") {
					t.Errorf("claimed a clean sweep while Core could not answer:\n%s", stdout)
				}
			}
		})
	}
}

// A paneless row without the marker (a launch whose label write failed, or an
// older launcher) is skipped exactly as before: Core is never asked.
func TestReapOrphans_UnmarkedPanelessRowIsNeverJudged(t *testing.T) {
	const container = "claude-cenci-unmarked"
	dir, callLog := newReapSweep(t, false)
	t.Setenv("HC_SOCKET", reapHerdrSocket)
	setSweepContainers(t, container)
	setContainerScan(t, dir, container, "4101\t\t4101000\t\t"+reapHerdrDead+"\n")
	writeReapFakeCore(t, dir, callLog, false)

	stdout, _, err := runSweepWithTimeout(t, []string{"docker"}, "")
	if err != nil {
		t.Fatalf("reapOrphans: %v", err)
	}
	calls := readCallLog(t, callLog)
	requireNoSignals(t, calls, "4101")
	for _, c := range calls {
		if strings.HasPrefix(c, "herdr-core ") {
			t.Errorf("Core was asked about an unmarked row: %s", c)
		}
	}
	if !strings.Contains(stdout, "No orphaned processes found.") {
		t.Errorf("stdout = %q", stdout)
	}
}
