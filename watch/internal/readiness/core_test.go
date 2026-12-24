package readiness

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/dispatch"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr/herdrtest"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/localmode"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

var readyCore = herdr.CoreReadiness{State: herdr.CoreReady, Allows: true, Reason: "Herdr Core 0.1.23 is the tested version", Next: "no action needed"}

var stoppedCore = herdr.CoreReadiness{State: herdr.CoreUnavailable, Reason: "no Herdr Core is running", Next: "herdr-core server start"}

func TestCoreHoldNamesTheFirstPrerequisiteThatHolds(t *testing.T) {
	const stopped = "not ready (no Herdr Core is running; next: herdr-core server start)"
	newer := herdr.CoreReadiness{State: herdr.CoreUnverified, Allows: true, Reason: "newer", Next: "no action needed"}

	for _, tc := range []struct {
		name            string
		before, after   string // details of a blocking check recorded around core
		core            herdr.CoreReadiness
		wantState, want string
	}{
		{name: "a held Core names the mode line", core: stoppedCore, wantState: "unavailable", want: stopped},
		{name: "an earlier hold wins", before: "gh auth", core: stoppedCore, wantState: "unavailable", want: "not ready (gh auth)"},
		{name: "a later hold does not replace it", after: "session cenci not found", core: stoppedCore, wantState: "unavailable", want: stopped},
		{name: "a newer Core holds nothing", core: newer, wantState: "unverified", want: "PR-only"},
		{name: "a ready Core leaves a later hold", after: "session cenci not found", core: readyCore, wantState: "ready", want: "not ready (session cenci not found)"},
		{name: "the zero verdict holds", wantState: "unavailable", want: "not ready (; next: )"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Report{LocalMode: localmode.PROnly}
			if tc.before != "" {
				r.check("authentication", "failed", "test", tc.before, true, false)
			}
			r.coreStatus(tc.core)
			if tc.after != "" {
				r.check("session", "failed", "test", tc.after, true, false)
			}
			r.finish(true, true)

			got := checkOf(t, r, "core")
			want := Check{Name: "core", State: tc.wantState, Source: "herdr-core", Detail: tc.core.Reason + "; next: " + tc.core.Next}
			if got != want {
				t.Errorf("core check = %+v, want %+v", got, want)
			}
			if r.Mode != tc.want || r.ProbeError {
				t.Errorf("mode %q, probe error %v; want %q and no probe error", r.Mode, r.ProbeError, tc.want)
			}
		})
	}
}

// P23 and P34: a ready Core alone grants nothing.
func TestCoreReadyGrantsNoAutomation(t *testing.T) {
	for _, tc := range []struct {
		name, localMode string
		policy          Policy
		fleet           bool
		want            string
	}{
		{"unready policy", localmode.EligibleAutomerge, Policy{}, true, "not ready (policy not on default branch)"},
		{"pr-only local mode", localmode.PROnly, Policy{Merge: true}, true, "PR-only"},
		{"fleet switch off", localmode.EligibleAutomerge, Policy{Merge: true}, false, "PR-only"},
		{"every other grant in place", localmode.EligibleAutomerge, Policy{Merge: true}, true, localmode.EligibleAutomerge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Report{LocalMode: tc.localMode}
			r.mergePolicyStatus(tc.policy)
			r.coreStatus(readyCore)
			r.finish(tc.policy.Merge, tc.fleet)
			if r.Mode != tc.want {
				t.Errorf("mode %q, want %q", r.Mode, tc.want)
			}
		})
	}
}

// coreRepo is an enrolled repo on a host with a running Core at the tested
// version: PATH holds only a fake herdr-core and a fake tmux, so no gh, git or
// container runtime is ever reached.
type coreRepo struct {
	t                                   *testing.T
	bin, state, config, dir, socketDir string
}

func newCoreRepo(t *testing.T) *coreRepo {
	t.Helper()
	short := func(prefix string) string {
		dir, err := os.MkdirTemp("", prefix) // unix socket path limit
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		return dir
	}
	h := &coreRepo{t: t, bin: t.TempDir(), state: t.TempDir(), dir: t.TempDir(), socketDir: short("cenci")}
	h.config = filepath.Join(t.TempDir(), "config.json")
	for name, body := range map[string]string{"herdr-core": "echo 'herdr-core 0.1.23'", "tmux": "exit 1"} {
		h.write(filepath.Join(h.bin, name), fmt.Sprintf("#!/bin/sh\necho \"$*\" >> %q\n%s\n", filepath.Join(h.bin, name+".log"), body), 0o700)
	}
	t.Setenv("PATH", h.bin)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", h.state)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("CENCI_SANDBOX", "")
	t.Setenv("CENCI_SOCKET_DIR", h.socketDir)
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_TMPDIR", t.TempDir())

	socket := filepath.Join(short("hc-"), "hc.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	herdrtest.Serve(t, ln, herdrtest.HelloReply(`"0.1.23"`))
	t.Setenv("HC_SOCKET", socket)
	t.Setenv("HC_SESSION", "")
	h.configure("")
	return h
}

func (h *coreRepo) write(path, data string, perm os.FileMode) {
	h.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), perm); err != nil {
		h.t.Fatal(err)
	}
}

// configure enrolls o/r; extra is raw entry members with a leading comma.
func (h *coreRepo) configure(extra string) {
	h.t.Helper()
	h.write(h.config, fmt.Sprintf(`{"sandbox":false,"dispatch":{"repos":[{"repo":"o/r","dir":%q,"mode":"pr-only","agent":"claude","session":"cenci"%s}]}}`, h.dir, extra), 0o600)
}

func (h *coreRepo) resolve(repo string) Report {
	h.t.Helper()
	return Resolve(h.config, dispatch.RepoIdentity{Repo: repo, Dir: h.dir})
}

// seedLedger writes one confirmed dispatch worker per repo, ticket 100 upward.
func (h *coreRepo) seedLedger(repos ...string) {
	h.t.Helper()
	entries := make([]string, 0, len(repos))
	for i, repo := range repos {
		entries = append(entries, fmt.Sprintf(`{"holderId":"h%[1]d","kind":"implement","repo":%[2]q,"ticket":%[1]d,"branch":"",`+
			`"launcherPid":1,"launcherStart":"","socket":"/tmp/none","window":"%[1]d-implement","dir":"/repo","launchId":"0123456789abcdef0123456789abcdef",`+
			`"state":"confirmed","createdAt":"2026-12-01T10:00:00Z","updatedAt":"2026-12-01T10:00:00Z"}`, 100+i, repo))
	}
	h.write(filepath.Join(capacity.Dir(), "ledger.json"), `{"schema":2,"entries":[`+strings.Join(entries, ",")+`],"waits":[]}`, 0o600)
}

// seedTmuxRun stores a confirmed tmux run of o/r#42. No container runtime is on
// PATH, so its processes are unproven and the run is unfinished.
func (h *coreRepo) seedTmuxRun() {
	h.t.Helper()
	const launchID = "fedcba9876543210fedcba9876543210"
	store := refinerun.New(refinerun.Dir(), refinerun.Options{})
	key := refinerun.Key{Repo: "o/r", Issue: 42, Workflow: refinerun.WorkflowRefine}
	res, err := store.Reserve(context.Background(), key, refinerun.Launch{
		LauncherPID: 1, Backend: refinerun.BackendTmux, Socket: "/tmp/none", Session: "cenci", LaunchID: launchID,
	})
	if err != nil || res.State != refinerun.Fresh {
		h.t.Fatalf("reserve: %v, %+v", err, res.State)
	}
	if err := store.Confirm(key, launchID, res.Record.Generation, refinerun.Placement{
		WindowID: "@4", PaneID: "%9", Container: "claude-cenci-repo", Runtime: "docker",
	}); err != nil {
		h.t.Fatal(err)
	}
}

// stateFiles is every file under XDG_STATE_HOME with its contents.
func (h *coreRepo) stateFiles() map[string]string {
	h.t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(h.state, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		files[path] = string(data)
		return err
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return files
}

func checkNames(r Report) []string {
	names := make([]string, 0, len(r.Checks))
	for _, c := range r.Checks {
		names = append(names, c.Name)
	}
	return names
}

func TestResolveListsCoreJustBeforeTheSession(t *testing.T) {
	h := newCoreRepo(t)
	r := h.resolve("o/r")

	names := checkNames(r)
	if i := slices.Index(names, "core"); i < 0 || i+1 >= len(names) || names[i+1] != "session" {
		t.Errorf("core is not listed just before session: %v", names)
	}
	if got := checkOf(t, r, "core"); got.State != "ready" {
		t.Errorf("core = %+v, want ready", got)
	}
	// P23: gh is missing, so the ready Core does not make the repo ready.
	if r.Mode != "not ready (gh auth probe failed)" {
		t.Errorf("mode %q with a ready Core and no gh", r.Mode)
	}
}

func TestResolveShowsTheMachineLocalFilters(t *testing.T) {
	for _, tc := range []struct{ name, extra, want string }{
		{"no filters key", "", "none"},
		{"empty object", `,"filters":{}`, "none"},
		{"one dimension", `,"filters":{"labelsAny":["ready","next up"]}`, `labelsAny: "ready", "next up"`},
		{"every dimension on one line", `,"filters":{"milestones":[3,4],"labelsAll":["area: watch"],"labelsAny":["a"],"labelsNone":["two\nlines"]}`,
			`milestones: 3, 4; labelsAll: "area: watch"; labelsAny: "a"; labelsNone: "two\nlines"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newCoreRepo(t)
			h.configure(tc.extra)
			got := checkOf(t, h.resolve("o/r"), "filters")
			want := Check{Name: "filters", State: "configured", Source: "dispatch.repos[].filters", Detail: tc.want}
			if got != want {
				t.Errorf("filters check = %+v, want %+v", got, want)
			}
		})
	}
}

func TestSummaryStartsNoCoreProbeAndAddsNoStatusOnlyCheck(t *testing.T) {
	h := newCoreRepo(t)
	h.seedTmuxRun()
	r := Summary(h.config, dispatch.RepoIdentity{Repo: "o/r", Dir: h.dir})
	for _, name := range checkNames(r) {
		if name == "core" || name == "filters" || name == "tmux runs" {
			t.Errorf("summary added a %q check", name)
		}
	}
	if data, err := os.ReadFile(filepath.Join(h.bin, "herdr-core.log")); !os.IsNotExist(err) {
		t.Errorf("summary ran herdr-core: %q, %v", data, err)
	}
}

// P24: the count is shown for an enrolled repo and a full Resolve writes no run
// record, ledger entry or supervisor state.
func TestResolveCountsUnfinishedTmuxRunsAndWritesNothing(t *testing.T) {
	h := newCoreRepo(t)
	h.seedTmuxRun()
	h.seedLedger("o/r", "other/repo")
	sum := sha256.Sum256([]byte("o/r"))
	h.write(filepath.Join(h.state, "cenci", "babysit", hex.EncodeToString(sum[:6])+"-7.json"),
		`{"repo":"o/r","pr":"7","status":"stopped"}`, 0o600)
	// A live daemon, so Resolve also reaches the supervisor state reader.
	srv, err := ipc.NewServer(watch.DefaultSocketPath())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = srv.Close()
	})
	go srv.Accept(ctx)
	srv.Broadcast(watch.StateSnapshot{LocalModeSupport: true, Dispatch: &watch.DispatchState{DaemonRunning: true}})

	before := h.stateFiles()
	r := h.resolve("o/r")
	if got := checkOf(t, r, "supervisor"); got.State != "ready" {
		t.Fatalf("supervisor state was not read: %+v", got)
	}
	got := checkOf(t, r, "tmux runs")
	want := Check{Name: "tmux runs", State: "configured", Source: "run records and capacity ledger",
		Detail: "unfinished runs recorded on tmux: 2; they keep their original identity"}
	if got != want {
		t.Errorf("tmux runs check = %+v, want %+v", got, want)
	}
	if after := h.stateFiles(); !maps.Equal(before, after) {
		t.Errorf("state files changed:\nbefore %v\nafter  %v", before, after)
	}

	if names := checkNames(h.resolve("not/enrolled")); slices.Contains(names, "tmux runs") {
		t.Errorf("a repo that is not enrolled got a tmux run count: %v", names)
	}
}

func TestResolveUnreadableTmuxRunCountIsUnknownAndHoldsNothing(t *testing.T) {
	h := newCoreRepo(t)
	h.write(filepath.Join(capacity.Dir(), "ledger.json"), "{", 0o600)

	r := Report{Repo: "o/r"}
	r.tmuxRunsStatus()
	got := checkOf(t, r, "tmux runs")
	if got.State != "unverified" || got.Detail != "unknown" {
		t.Errorf("tmux runs check = %+v, want unverified and unknown", got)
	}
	if r.hold != "" || r.ProbeError {
		t.Errorf("an unreadable count held work (%q) or failed status (%v)", r.hold, r.ProbeError)
	}
}
