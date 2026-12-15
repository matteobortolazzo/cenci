package sandbox

import (
	"bytes"
	"context"
	"io"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
)

// Herdr launches (#1884): a sandboxed agent attached from a direct Herdr Core
// terminal has no tmux pane. The launcher labels its terminal with the launch
// ID and, only when that worked, exports CENCI_SANDBOX_HERDR_SCOPE (the Core
// endpoint's scope). The scanner asks that Core whether a live terminal still
// carries the label.

const (
	herdrTestSocket = "/run/user/1000/herdr-core/orphans.sock"
	herdrLiveID     = "11111111111111111111111111111111"
	herdrDeadID     = "22222222222222222222222222222222"
	herdrOtherID    = "33333333333333333333333333333333"
)

// herdrTestScope is the scope a launch on herdrTestSocket exports.
var herdrTestScope = herdr.TerminalScope(herdrTestSocket)

// scanLineHerdr is a 6-field scan row of a Herdr launch: an empty pane and
// socket, the launch ID and the Core scope it was labelled on.
func scanLineHerdr(pid, start, launchID, scope string) string {
	return pid + "\t\t" + start + "\t\t" + launchID + "\t" + scope + "\n"
}

// writeFakeHerdrCore writes a fake herdr-core into dir that logs its argv to
// callLog (prefixed "herdr-core") and answers `ls --json --label
// cenci.launch=<id>` with one live terminal for every id in live and an empty
// list otherwise. unreachable makes every call fail like a Core that is down.
func writeFakeHerdrCore(t *testing.T, dir, callLog string, unreachable bool, live ...string) {
	t.Helper()
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	b.WriteString(`printf 'herdr-core %s\n' "$*" >> ` + exectest.ShellQuote(callLog) + "\n")
	if unreachable {
		b.WriteString("printf '{\"error\":{\"kind\":\"unavailable\"}}'\nexit 5\n")
	} else {
		b.WriteString("case \"$4\" in\n")
		for _, id := range live {
			b.WriteString("  " + exectest.ShellQuote(herdr.LaunchLabel+"="+id) + `) printf '{"terminals":[{"address":"t9","state":"live"}]}' ;;` + "\n")
		}
		b.WriteString(`  *) printf '{"hidden_finished":1,"terminals":[]}' ;;` + "\nesac\n")
	}
	exectest.WriteExecutable(t, filepath.Join(dir, "herdr-core"), b.String())
}

// herdrCoreCalls returns the herdr-core lines of the call log.
func herdrCoreCalls(lines []string) []string {
	var out []string
	for _, l := range lines {
		if strings.HasPrefix(l, "herdr-core ") {
			out = append(out, l)
		}
	}
	return out
}

func herdrLsCall(id string) string {
	return "herdr-core ls --json --label " + herdr.LaunchLabel + "=" + id
}

func scanOne(t *testing.T, container string) (ContainerOrphanScan, string) {
	t.Helper()
	var stdout bytes.Buffer
	scanner := NewOrphanScanner(&stdout, io.Discard)
	scan, err := scanner.ScanContainer(context.Background(), "docker", container)
	if err != nil {
		t.Fatalf("ScanContainer: %v", err)
	}
	return scan, stdout.String()
}

func TestScanContainer_HerdrRowsAreJudgedByTheirCoreLabel(t *testing.T) {
	dir, callLog := orphanFixture(t)
	t.Setenv("HC_SOCKET", herdrTestSocket)
	otherScope := herdr.TerminalScope("/run/user/1000/herdr-core/other.sock")
	scan := scanLineHerdr("10", "100", herdrLiveID, herdrTestScope) +
		scanLineHerdr("11", "101", herdrDeadID, herdrTestScope) +
		scanLineHerdr("12", "102", herdrDeadID, herdrTestScope) + // a child of the same dead launch
		scanLineHerdr("13", "103", herdrOtherID, otherScope) + // labelled on another Core
		scanLineHerdr("14", "104", malformedFieldMarker, herdrTestScope) +
		scanLineHerdr("15", "105", herdrOtherID, malformedFieldMarker) +
		scanLineLaunch("16", "", "106", "", herdrOtherID) + // no marker: never judged
		scanLineHerdr("1", "1", herdrDeadID, herdrTestScope) +
		scanLineLaunch("17", "%3", "107", orphanSocketA, herdrOtherID) + // a tmux row keeps the tmux rules
		scanLineLaunch("18", "%4", "108", orphanSocketA, herdrOtherID+"\t"+herdrTestScope) // a tmux row with a 6th field was shifted
	writeOrphanFakeRuntime(t, dir, callLog, orphanFakeRuntime{name: "docker", scans: map[string]string{orphanDockerContainer: scan}})
	writeOrphanFakeTmux(t, dir, callLog, map[string]orphanTmuxSocket{orphanSocketA: {mode: "noserver"}})
	writeFakeHerdrCore(t, dir, callLog, false, herdrLiveID)

	got, _ := scanOne(t, orphanDockerContainer)

	for _, tc := range []struct {
		pid  string
		want OrphanRowClass
		why  string
	}{
		{"10", OrphanLive, "a live terminal carries the launch label"},
		{"11", OrphanDeadPane, "no live terminal carries the launch label"},
		{"12", OrphanDeadPane, "a child of the dead launch"},
		{"13", OrphanUnresolvedHerdr, "labelled on a Core this scanner does not talk to"},
		{"14", OrphanMalformedLaunchID, "malformed launch ID"},
		{"15", OrphanUnresolvedHerdr, "malformed Core scope"},
		{"1", OrphanContainerInit, "the container init"},
		{"17", OrphanDeadPane, "tmux pane on a socket with no server"},
		{"18", OrphanMalformedLaunchID, "a tmux row never carries the Herdr scope"},
	} {
		requireRowClass(t, got, tc.pid, tc.want, tc.why)
	}
	if slices.ContainsFunc(got.Rows, func(r OrphanScanRow) bool { return r.PID == "16" }) {
		t.Error("a paneless row without the Herdr marker was classified; it must be skipped as before")
	}
	if got.HerdrUnresolvedCount != 2 {
		t.Errorf("HerdrUnresolvedCount = %d, want 2", got.HerdrUnresolvedCount)
	}
	// One query per distinct launch, never for the other Core, the malformed
	// rows, PID 1 or the tmux row.
	wantCalls := []string{herdrLsCall(herdrLiveID), herdrLsCall(herdrDeadID)}
	if calls := herdrCoreCalls(readOrphanCallLog(t, callLog)); !slices.Equal(calls, wantCalls) {
		t.Errorf("herdr-core calls = %q, want %q", calls, wantCalls)
	}
}

func TestScanContainer_UnreachableCoreFailsOpenAndIsAskedOnce(t *testing.T) {
	for _, tc := range []struct {
		name              string
		install, wantCall bool
	}{
		{"core down", true, true},
		{"no herdr-core binary", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, callLog := orphanFixture(t)
			t.Setenv("HC_SOCKET", herdrTestSocket)
			scan := scanLineHerdr("10", "100", herdrLiveID, herdrTestScope) +
				scanLineHerdr("11", "101", herdrDeadID, herdrTestScope)
			writeOrphanFakeRuntime(t, dir, callLog, orphanFakeRuntime{name: "docker", scans: map[string]string{orphanDockerContainer: scan}})
			if tc.install {
				writeFakeHerdrCore(t, dir, callLog, true)
			}

			got, stdout := scanOne(t, orphanDockerContainer)

			requireRowClass(t, got, "10", OrphanUnresolvedHerdr, "Core could not answer")
			requireRowClass(t, got, "11", OrphanUnresolvedHerdr, "Core could not answer")
			if got.HerdrUnresolvedCount != 2 {
				t.Errorf("HerdrUnresolvedCount = %d, want 2", got.HerdrUnresolvedCount)
			}
			want := 0
			if tc.wantCall {
				want = 1 // the failure is memoized for the sweep
			}
			if calls := herdrCoreCalls(readOrphanCallLog(t, callLog)); len(calls) != want {
				t.Errorf("herdr-core calls = %q, want %d", calls, want)
			}
			if stdout != "" {
				t.Errorf("the scanner printed %q; the Note belongs to the reaper", stdout)
			}
		})
	}
}

// The real scan script prints CENCI_SANDBOX_HERDR_SCOPE as the 6th field, empty
// when unset, and replaces a value that is not lowercase hex with the malformed
// marker, so a hostile value can neither forge a row nor shift a column.
func TestReapScanScript_HerdrScopeField(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reapScanScript reads /proc; Linux-only")
	}
	for _, tc := range []struct{ name, value, want string }{
		{"exported", herdrTestScope, herdrTestScope},
		{"absent", "", ""},
		{"forging a row", herdrTestScope + "\n" + forgedPID + "\t%1\t1\t/tmp/x\t" + herdrLiveID + "\t" + herdrTestScope, malformedFieldMarker},
		{"upper case", strings.ToUpper(herdrTestScope), malformedFieldMarker},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := []string{"TMUX_PANE=", LaunchIDEnvName + "=" + herdrLiveID}
			if tc.value != "" {
				env = append(env, HerdrScopeEnvName+"="+tc.value)
			}
			pid := spawnChildWithEnv(t, env)
			lines := runScanScriptRaw(t)
			requireNoForgedRow(t, lines)
			for _, line := range lines {
				fields := strings.Split(line, "\t")
				if fields[0] != strconv.Itoa(pid) {
					continue
				}
				if len(fields) != 6 || fields[1] != "" || fields[4] != herdrLiveID || fields[5] != tc.want {
					t.Fatalf("row = %q, want 6 fields, an empty pane, the launch ID and scope %q", fields, tc.want)
				}
				return
			}
			t.Fatalf("no scan row for pid %d in %q", pid, lines)
		})
	}
}

func TestCountOrphanedSessions_CountsDeadHerdrLaunchesOnly(t *testing.T) {
	dir, callLog := orphanFixture(t)
	t.Setenv("HC_SOCKET", herdrTestSocket)
	otherScope := herdr.TerminalScope("/run/user/1000/herdr-core/other.sock")
	scan := scanLineHerdr("10", "100", herdrLiveID, herdrTestScope) +
		scanLineHerdr("11", "101", herdrDeadID, herdrTestScope) +
		scanLineHerdr("12", "102", herdrDeadID, herdrTestScope) +
		scanLineHerdr("13", "103", herdrOtherID, otherScope)
	writeOrphanFakeRuntime(t, dir, callLog, orphanFakeRuntime{
		name: "docker", ps: []string{orphanDockerContainer}, scans: map[string]string{orphanDockerContainer: scan},
	})
	writeFakeHerdrCore(t, dir, callLog, false, herdrLiveID)

	if got := countOrphans(t, "docker"); got != 1 {
		t.Fatalf("CountOrphanedSessions = %d, want 1 (one dead Herdr launch; live and unresolved ones are not counted)", got)
	}
}
