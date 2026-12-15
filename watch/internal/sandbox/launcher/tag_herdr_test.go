package launcher

import (
	"bytes"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
)

// testCoreSocket is the Core endpoint a test Herdr terminal belongs to.
const testCoreSocket = "/run/user/1000/herdr-core/launcher-test.sock"

// herdrLaunchRecorder records the launcher's two Herdr side effects (#1884):
// the terminal label write and the watchdog start.
type herdrLaunchRecorder struct {
	labels   [][3]string // socket, address, id
	watches  []LaunchWatch
	labelErr error
	watchErr error
}

// installHerdrRecorder replaces the label and watchdog seams with a recorder
// for the rest of the test.
func installHerdrRecorder(t *testing.T) *herdrLaunchRecorder {
	t.Helper()
	rec := &herdrLaunchRecorder{}
	origLabel, origWatch := labelHerdrLaunch, startLaunchWatch
	labelHerdrLaunch = func(socket, address, id string) error {
		rec.labels = append(rec.labels, [3]string{socket, address, id})
		return rec.labelErr
	}
	startLaunchWatch = func(w LaunchWatch) error {
		rec.watches = append(rec.watches, w)
		return rec.watchErr
	}
	t.Cleanup(func() { labelHerdrLaunch, startLaunchWatch = origLabel, origWatch })
	return rec
}

func TestTagLaunchPane_HerdrLabelsTheTerminalAndStartsTheWatchdog(t *testing.T) {
	for _, tc := range []struct {
		name               string
		socket             string
		labelErr, watchErr error
		wantLabel          bool
		wantMarker         bool
		wantWarning        string
	}{
		{"both succeed", testCoreSocket, nil, nil, true, true, ""},
		{"label fails", testCoreSocket, errors.New("core down"), nil, true, false, "could not label Herdr terminal t1"},
		{"no usable Core socket", "relative.sock", nil, nil, false, false, "could not label Herdr terminal t1"},
		{"watchdog fails to start", testCoreSocket, nil, errors.New("no exe"), true, true, "could not start the launch watchdog"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inHerdrTerminal(t)
			t.Setenv("HC_TERMINAL_SOCKET", tc.socket)
			rec := installHerdrRecorder(t)
			rec.labelErr, rec.watchErr = tc.labelErr, tc.watchErr
			rec2 := installPaneOptionRecorder(t)
			var stderr bytes.Buffer
			e := &Engine{Runtime: "docker", Stderr: &stderr}
			const container = "claude-cenci-repo"

			argv := attachArgvWithTag("claude", container, e.tagLaunchPane(container))

			ids := launchIDEnvTokens(argv)
			if len(ids) != 1 {
				t.Fatalf("launch ID tokens = %v, want one", ids)
			}
			id := strings.TrimPrefix(ids[0], launchIDEnvName+"=")
			if tc.wantLabel != (len(rec.labels) == 1) || (tc.wantLabel && rec.labels[0] != [3]string{tc.socket, "t1", id}) {
				t.Errorf("label writes = %v, want one of (%s, t1, %s): %v", rec.labels, tc.socket, id, tc.wantLabel)
			}
			marker := envTokens(argv, sandbox.HerdrScopeEnvName)
			var want []string
			if tc.wantMarker {
				want = []string{sandbox.HerdrScopeEnvName + "=" + herdr.TerminalScope(testCoreSocket)}
			}
			if !slices.Equal(marker, want) {
				t.Errorf("marker tokens = %v, want present = %v", marker, tc.wantMarker)
			}
			start, _ := capacity.ProbeProcess(os.Getpid())
			wantWatch := LaunchWatch{Runtime: "docker", Container: container, LaunchID: id, PID: os.Getpid(), Start: start}
			if len(rec.watches) != 1 || rec.watches[0] != wantWatch {
				t.Errorf("watchdog starts = %+v, want exactly %+v", rec.watches, wantWatch)
			}
			if len(rec2.Calls) != 0 {
				t.Errorf("tmux was called from a Herdr terminal: %+v", rec2.Calls)
			}
			if got := stderr.String(); (tc.wantWarning == "") != (got == "") || !strings.Contains(got, tc.wantWarning) {
				t.Errorf("stderr = %q, want warning %q", got, tc.wantWarning)
			}
		})
	}
}

// Where the launcher's start time cannot be read (no /proc), the watchdog only
// sees liveness, so a reused pid would keep it waiting: say so once.
func TestTagLaunchPane_HerdrWarnsWhenPidReuseDetectionIsOff(t *testing.T) {
	inHerdrTerminal(t)
	rec := installHerdrRecorder(t)
	orig := probeSelf
	probeSelf = func(int) (string, bool) { return "", true }
	t.Cleanup(func() { probeSelf = orig })
	var stderr bytes.Buffer
	e := &Engine{Runtime: "docker", Stderr: &stderr}

	e.tagLaunchPane("claude-cenci-repo")

	if len(rec.watches) != 1 || rec.watches[0].Start != "" {
		t.Fatalf("watchdog starts = %+v, want one with no start time", rec.watches)
	}
	if got := stderr.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "pid-reuse detection is off") {
		t.Errorf("stderr = %q, want one pid-reuse warning", got)
	}
}

// A tmux launch is unchanged: no Core label, no marker, no watchdog.
func TestTagLaunchPane_TmuxNeverTouchesHerdr(t *testing.T) {
	inTmux(t)
	rec := installHerdrRecorder(t)
	installPaneOptionRecorder(t)
	e := &Engine{Runtime: "docker", Stderr: &bytes.Buffer{}}

	argv := attachArgvWithTag("claude", "claude-cenci-repo", e.tagLaunchPane("claude-cenci-repo"))

	if len(rec.labels) != 0 || len(rec.watches) != 0 {
		t.Errorf("tmux launch labelled %v / started %v", rec.labels, rec.watches)
	}
	if got := envTokens(argv, sandbox.HerdrScopeEnvName); len(got) != 0 {
		t.Errorf("tmux launch carried %v", got)
	}
}
