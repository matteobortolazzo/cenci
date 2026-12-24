package run

// #1802: `cenci run` declines a Herdr launch while legacy tmux work may still hold
// the ticket, before any herdr-core or tmux call and without writing anything.
// These tests run the built binary with fakes on PATH, because the exit code and
// the absence of calls are the contract.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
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

const (
	legacyLaunchID = "0123456789abcdef0123456789abcdef"
	legacySocket   = "/tmp/tmux-1000/cenci"
	// legacyDeadPID is above every kernel's pid_max, so it never names a process.
	legacyDeadPID = 2147483000
	// legacySpawn is what a launch leaves in the call log.
	legacySpawn = "herdr-core --json run "
)

type legacyHost struct {
	t                     *testing.T
	root, bin, repo, logf string
	state, cenci          string
	env                   []string
}

// newLegacyHost is an isolated host: PATH holds only git and logging fakes, and
// the checkout's origin is github.com/<repo>.
func newLegacyHost(t *testing.T, cenci, origin string) *legacyHost {
	t.Helper()
	root := t.TempDir()
	h := &legacyHost{
		t: t, cenci: cenci, root: root,
		bin: filepath.Join(root, "bin"), repo: rcRepo(t, "repo", "https://github.com/"+origin+".git"),
		logf: filepath.Join(root, "calls.log"), state: filepath.Join(root, "state"),
	}
	for _, dir := range []string{h.bin, h.state, filepath.Join(root, "home"), filepath.Join(root, "sock")} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(git, filepath.Join(h.bin, "git")); err != nil {
		t.Fatal(err)
	}
	h.fake("herdr-core", 1)
	h.fake("tmux", 1)
	h.fake("claude", 0)
	h.fake("cenci", 0)
	h.env = []string{
		"PATH=" + h.bin,
		"HOME=" + filepath.Join(root, "home"),
		"XDG_STATE_HOME=" + h.state,
		"XDG_CONFIG_HOME=" + filepath.Join(root, "config"),
		"XDG_DATA_HOME=" + filepath.Join(root, "data"),
		"GIT_CONFIG_NOSYSTEM=1",
		// No daemon is ever started by a launch these tests let through.
		"CENCI_SANDBOX=1",
		"CENCI_SOCKET_DIR=" + filepath.Join(root, "sock"),
		// Set in every case, so an early `herdr-core get` would show in the log.
		"HC_TERMINAL_ID=t1",
		"HC_SOCKET=" + filepath.Join(root, "missing.sock"),
	}
	return h
}

// fake writes a command that logs its argv and exits code.
func (h *legacyHost) fake(name string, code int) {
	h.t.Helper()
	script := "#!/bin/sh\necho \"" + name + " $*\" >> '" + h.logf + "'\nexit " + strconv.Itoa(code) + "\n"
	if err := os.WriteFile(filepath.Join(h.bin, name), []byte(script), 0o700); err != nil {
		h.t.Fatal(err)
	}
}

// fakeGh writes a gh that answers only the closing-issues read of owner/repo PR 7
// (#2060). It stays out of the call log, which a refusal keeps empty.
func (h *legacyHost) fakeGh(reply string) {
	h.t.Helper()
	h.writeGh(`[ "$*" = 'pr view 7 --repo owner/repo --json closingIssuesReferences' ] || exit 1` +
		"\nprintf '%s\\n' " + exectest.ShellQuote(reply) + "\n")
}

// failingGh writes a gh that fails and names its own path on stderr, so a refusal
// that echoed gh's error text would name a path.
func (h *legacyHost) failingGh() {
	h.t.Helper()
	h.writeGh("printf '%s: failed\\n' \"$0\" >&2\nexit 1\n")
}

func (h *legacyHost) writeGh(body string) {
	h.t.Helper()
	exectest.WriteExecutable(h.t, filepath.Join(h.bin, "gh"), "#!/bin/sh\n"+body)
}

func (h *legacyHost) run(args ...string) (code int, stdout, stderr string) {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var out, errOut strings.Builder
	cmd := exec.CommandContext(ctx, h.cenci, append([]string{"run"}, args...)...)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = h.repo, h.env, &out, &errOut
	code = exitCodeOf(h.t, "cenci run "+strings.Join(args, " "), cmd.Run())
	return code, out.String(), errOut.String()
}

func (h *legacyHost) calls() string {
	h.t.Helper()
	data, err := os.ReadFile(h.logf)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		h.t.Fatal(err)
	}
	return string(data)
}

// snapshot is every file of the state directory and its content.
func (h *legacyHost) snapshot() map[string]string {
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

// stateDir creates <state>/cenci/<name>, every level private.
func (h *legacyHost) stateDir(name string) string {
	h.t.Helper()
	dir := filepath.Join(h.state, "cenci", name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		h.t.Fatal(err)
	}
	for _, d := range []string{filepath.Dir(dir), dir} {
		if err := os.Chmod(d, 0o700); err != nil {
			h.t.Fatal(err)
		}
	}
	return dir
}

func (h *legacyHost) write(path, data string) {
	h.t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		h.t.Fatal(err)
	}
}

// seedTmuxRecord stores a schema 1 tmux refine run of owner/repo#42, confirmed
// (its container runtime is not installed) or only reserved by launcherPID.
func (h *legacyHost) seedTmuxRecord(confirmed bool, launcherPID int) {
	h.t.Helper()
	dir := h.stateDir("refine-runs")
	store := refinerun.New(dir, refinerun.Options{})
	key := refinerun.Key{Repo: "owner/repo", Issue: 42, Workflow: refinerun.WorkflowRefine}
	if _, err := store.Reserve(context.Background(), key, refinerun.Launch{
		LauncherPID: launcherPID, Backend: refinerun.BackendTmux,
		Socket: legacySocket, Session: "cenci", LaunchID: legacyLaunchID,
	}); err != nil {
		h.t.Fatal(err)
	}
	paths, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil || len(paths) != 1 {
		h.t.Fatalf("record files = %v, %v; want one", paths, err)
	}
	status, confirmedAt, window, pane, container, runtime := "reserved", "0001-01-01T00:00:00Z", "", "", "", ""
	if confirmed {
		status, confirmedAt, window, pane, container, runtime = "confirmed", "2026-12-01T10:05:00Z", "@4", "%9", "claude-cenci-repo", "docker"
	}
	h.write(paths[0], `{"schema":1,"repo":"owner/repo","issue":42,"workflow":"refine","launcherPid":`+strconv.Itoa(launcherPID)+
		`,"launcherStart":"","backend":"tmux","socket":"`+legacySocket+`","session":"cenci","windowId":"`+window+`","paneId":"`+pane+
		`","address":"","launchId":"`+legacyLaunchID+`","container":"`+container+`","runtime":"`+runtime+`","name":"42-refine","status":"`+status+
		`","reservedAt":"2026-12-01T10:00:00Z","confirmedAt":"`+confirmedAt+`"}`)
}

// seedLedger stores a confirmed dispatch worker of owner/repo#42 in its window.
func (h *legacyHost) seedLedger() {
	h.t.Helper()
	h.seedEntry("implement", 42)
}

// seedEntry stores a confirmed worker of owner/repo in its tmux window.
func (h *legacyHost) seedEntry(kind string, number int) {
	h.t.Helper()
	h.seedEntryOn(legacySocket, kind, number)
}

// seedEntryOn is seedEntry on socket; capacity.CoreSocket is a Core worker.
func (h *legacyHost) seedEntryOn(socket, kind string, number int) {
	h.t.Helper()
	n := strconv.Itoa(number)
	h.write(filepath.Join(h.stateDir("capacity"), "ledger.json"), `{"schema":2,"entries":[{"holderId":"h1","kind":"`+kind+`","repo":"owner/repo","ticket":`+n+`,"branch":"",`+
		`"launcherPid":1,"launcherStart":"","socket":"`+socket+`","window":"`+n+`-`+kind+`","dir":"/repo","launchId":"`+legacyLaunchID+`","state":"confirmed",`+
		`"createdAt":"2026-12-01T10:00:00Z","updatedAt":"2026-12-01T10:00:00Z"}],"waits":[]}`)
}

// seedRepair stores a live repair worker of PR 7 whose supervisor was stopped:
// the stopped state keeps only the pinned closing issue.
func (h *legacyHost) seedRepair(closes int) {
	h.t.Helper()
	h.seedEntry("merge-repair", 7)
	h.seedBabysit(`{"repo":"owner/repo","pr":"7","status":"stopped","automergePin":{"closingIssues":[` + strconv.Itoa(closes) + `]}}`)
}

// seedBabysit stores data as the babysit state file of owner/repo PR 7.
func (h *legacyHost) seedBabysit(data string) {
	h.t.Helper()
	sum := sha256.Sum256([]byte("owner/repo"))
	h.write(filepath.Join(h.stateDir("babysit"), hex.EncodeToString(sum[:6])+"-7.json"), data)
}

// seedSupervisor stores a re-arming supervisor of owner/repo PR 7, which closes
// #42 and still carries its earlier launch target.
func (h *legacyHost) seedSupervisor() {
	h.t.Helper()
	h.seedBabysit(`{"repo":"owner/repo","pr":"7","status":"arming","updatedAt":"` + time.Now().UTC().Format(time.RFC3339) +
		`","launchSession":"cenci","launchSocket":"` + legacySocket + `","closingIssues":[42]}`)
}

// seedFreshArm stores what a first arm of PR 7 writes when it could not read the
// PR: no launch target, no closing issues and no pin.
func (h *legacyHost) seedFreshArm() {
	h.t.Helper()
	h.seedBabysit(`{"repo":"owner/repo","pr":"7","agent":"claude","status":"arming","updatedAt":"` +
		time.Now().UTC().Format(time.RFC3339) + `"}`)
}

var legacyJSONKeys = []string{
	"issue", "launchId", "nativeUrl", "nativeUrlNote", "previous", "recovery", "reopen", "repo", "requestedBy",
	"runner", "sessionName", "state", "terminal", "ticketState", "verdict", "workflow",
}

// #1745: the status count is the repository's tmux run records plus its capacity
// ledger entries, read without a tmux call or a write.
func TestRunLegacyRuns(t *testing.T) {
	newHost := func(t *testing.T) *legacyHost {
		t.Helper()
		bin := t.TempDir()
		h := &legacyHost{t: t, bin: bin, state: t.TempDir(), logf: filepath.Join(bin, "calls.log")}
		// PATH holds only the logging tmux, so no real runtime is ever asked about
		// the seeded launch: its processes are unproven and the run still counts.
		h.fake("tmux", 1)
		t.Setenv("PATH", bin)
		t.Setenv("XDG_STATE_HOME", h.state)
		return h
	}
	ledger := func(h *legacyHost, repos ...string) {
		h.t.Helper()
		entries := make([]string, 0, len(repos))
		for i, repo := range repos {
			n := strconv.Itoa(100 + i)
			entries = append(entries, `{"holderId":"h`+n+`","kind":"implement","repo":"`+repo+`","ticket":`+n+`,"branch":"",`+
				`"launcherPid":1,"launcherStart":"","socket":"`+legacySocket+`","window":"`+n+`-implement","dir":"/repo","launchId":"`+legacyLaunchID+`","state":"confirmed",`+
				`"createdAt":"2026-12-01T10:00:00Z","updatedAt":"2026-12-01T10:00:00Z"}`)
		}
		h.write(filepath.Join(h.stateDir("capacity"), "ledger.json"), `{"schema":2,"entries":[`+strings.Join(entries, ",")+`],"waits":[]}`)
	}
	assertCount := func(t *testing.T, h *legacyHost, repo string, want int) {
		t.Helper()
		before := h.snapshot()
		got, err := LegacyRuns(context.Background(), repo)
		if err != nil || got != want {
			t.Errorf("LegacyRuns(%q) = %d, %v; want %d", repo, got, err, want)
		}
		if after := h.snapshot(); !maps.Equal(before, after) {
			t.Errorf("state files changed:\nbefore %v\nafter  %v", before, after)
		}
		if calls := h.calls(); calls != "" {
			t.Errorf("calls = %q; want none", calls)
		}
	}

	t.Run("nothing recorded", func(t *testing.T) {
		assertCount(t, newHost(t), "owner/repo", 0)
	})

	t.Run("records and this repository's ledger entries are summed", func(t *testing.T) {
		h := newHost(t)
		h.seedTmuxRecord(true, 1)
		ledger(h, "owner/repo", "Owner/Repo", "owner/other")
		assertCount(t, h, "owner/repo", 3)
		assertCount(t, h, "OWNER/repo", 3)
		assertCount(t, h, "owner/other", 1)
	})

	t.Run("a Core entry is not tmux work", func(t *testing.T) {
		h := newHost(t)
		h.seedEntryOn(capacity.CoreSocket, "ci-repair", 7)
		assertCount(t, h, "owner/repo", 0)
	})

	t.Run("a ledger entry with no record counts", func(t *testing.T) {
		h := newHost(t)
		ledger(h, "owner/repo")
		assertCount(t, h, "owner/repo", 1)
	})

	for name, path := range map[string][2]string{
		"unreadable ledger": {"capacity", "ledger.json"},
		"unreadable record": {"refine-runs", strings.Repeat("a", 64) + ".json"},
	} {
		t.Run(name+" is an error, never a lower count", func(t *testing.T) {
			h := newHost(t)
			ledger(h, "owner/repo")
			h.write(filepath.Join(h.stateDir(path[0]), path[1]), "{")
			before := h.snapshot()
			got, err := LegacyRuns(context.Background(), "owner/repo")
			if err == nil || got != 0 {
				t.Errorf("LegacyRuns = %d, %v; want 0 and an error", got, err)
			}
			if after := h.snapshot(); !maps.Equal(before, after) {
				t.Errorf("state files changed:\nbefore %v\nafter  %v", before, after)
			}
		})
	}
}

func TestCenciRunDeclinesLegacyTmuxState(t *testing.T) {
	cenci := buildCenci(t)

	claims := []struct {
		name     string
		seed     func(*legacyHost)
		args     []string
		runner   string
		recovery []string
	}{
		{"schema 1 tmux record, no container runtime", func(h *legacyHost) { h.seedTmuxRecord(true, 1) },
			[]string{"refine", "42"}, "refine", []string{`"42-refine"`, `"Draining legacy tmux runs"`}},
		{"ledger entry with a tmux window", (*legacyHost).seedLedger,
			[]string{"implement", "42"}, "worker", []string{`"42-implement"`, "cenci dispatch --reconcile",
				// Without tmux, reconcile cannot free the entry.
				`; if tmux is gone, follow "Draining legacy tmux runs" in the cenci-watch README`}},
		{"armed supervisor, closing issue", (*legacyHost).seedSupervisor,
			// Stopping it leaves a repair worker it started holding the ticket.
			[]string{"implement", "42"}, "implement", []string{"cenci babysit stop 7", "repair worker", "cenci dispatch --reconcile"}},
		{"repair worker of a stopped supervisor", func(h *legacyHost) { h.seedRepair(42) },
			[]string{"implement", "42"}, "worker",
			[]string{`repair worker of PR #7`, `"7-merge-repair"`, "cenci dispatch --reconcile", `"Draining legacy tmux runs"`}},
		{"repair worker with no babysit state", func(h *legacyHost) { h.seedEntry("ci-repair", 7) },
			[]string{"refine", "42"}, "worker", []string{`repair worker of PR #7`, `"7-ci-repair"`}},
		{"repair worker with no babysit state, GitHub says the PR closes the issue", func(h *legacyHost) {
			h.seedEntry("ci-repair", 7)
			h.fakeGh(`{"closingIssuesReferences":[{"number":42}]}`)
		}, []string{"implement", "42"}, "worker",
			[]string{`repair worker of PR #7`, `"7-ci-repair"`, "cenci dispatch --reconcile"}},
		{"repair worker with no babysit state, gh fails", func(h *legacyHost) {
			h.seedEntry("ci-repair", 7)
			h.failingGh()
		}, []string{"refine", "42"}, "worker",
			[]string{`repair worker of PR #7`, `"7-ci-repair"`, "cenci dispatch --reconcile"}},
		{"armed supervisor, supervised PR", (*legacyHost).seedSupervisor,
			[]string{"ci-repair", "7"}, "ci-repair", []string{"cenci babysit stop 7"}},
		{"Core repair worker of a PR", func(h *legacyHost) { h.seedEntryOn(capacity.CoreSocket, "ci-repair", 7) },
			[]string{"refine", "42"}, "worker",
			[]string{`repair worker of PR #7`, `its terminal "7-ci-repair"`, "cenci dispatch --reconcile"}},
		{"fresh arm that could not read the PR", (*legacyHost).seedFreshArm,
			[]string{"implement", "42"}, "implement", []string{"cenci babysit stop 7"}},
		{"corrupt babysit state", func(h *legacyHost) { h.seedBabysit("{") },
			[]string{"implement", "42"}, "implement",
			[]string{"cenci babysit list, confirm no supervisor is running for PR #7, then"}},
		{"corrupt capacity ledger", func(h *legacyHost) { h.write(filepath.Join(h.stateDir("capacity"), "ledger.json"), "{") },
			[]string{"implement", "42"}, "implement",
			[]string{"cenci dispatch status", `"Shared worker limit and the admission ledger" in the cenci-watch README`}},
	}
	for _, tc := range claims {
		t.Run(tc.name, func(t *testing.T) {
			h := newLegacyHost(t, cenci, "owner/repo")
			tc.seed(h)
			before := h.snapshot()
			code, stdout, stderr := h.run(tc.args...)
			if code != 1 || stdout != "" {
				t.Errorf("exit = %d, stdout = %q; want 1 and nothing\nstderr: %s", code, stdout, stderr)
			}
			_, recovery, ok := strings.Cut(stderr, "\nrecovery: ")
			if !ok {
				t.Errorf("stderr has no recovery line: %q", stderr)
			}
			for _, want := range tc.recovery {
				if !strings.Contains(recovery, want) {
					t.Errorf("recovery = %q; want it to contain %q", recovery, want)
				}
			}
			if strings.Contains(stderr, h.root) || strings.Contains(stderr, h.repo) || strings.Contains(stderr, legacySocket) {
				t.Errorf("stderr names a path: %q", stderr)
			}
			// A Core worker is never described as tmux work.
			if strings.HasPrefix(tc.name, "Core ") && strings.Contains(stderr, "tmux") {
				t.Errorf("stderr = %q; want no tmux wording", stderr)
			}
			code, stdout, stderr = h.run(append(slices.Clone(tc.args), "--json")...)
			var obj map[string]any
			if err := json.Unmarshal([]byte(stdout), &obj); err != nil {
				t.Fatalf("--json stdout %q: %v\nstderr: %s", stdout, err, stderr)
			}
			if got := slices.Sorted(maps.Keys(obj)); !slices.Equal(got, legacyJSONKeys) {
				t.Errorf("--json keys = %v; want %v", got, legacyJSONKeys)
			}
			if code != 1 || obj["state"] != "unknown" || obj["runner"] != tc.runner || obj["recovery"] == nil {
				t.Errorf("--json exit = %d, object = %v; want 1, unknown, runner %q and a recovery", code, obj, tc.runner)
			}
			if got := h.calls(); got != "" {
				t.Errorf("calls = %q; want none", got)
			}
			if after := h.snapshot(); !maps.Equal(before, after) {
				t.Errorf("state files changed:\nbefore %v\nafter  %v", before, after)
			}
		})
	}

	seedAll := func(h *legacyHost) {
		h.seedTmuxRecord(true, 1)
		h.seedLedger()
		h.seedSupervisor()
	}
	for _, tc := range []struct{ name, origin, number string }{
		{"another number launches", "owner/repo", "43"},
		{"another repository launches", "owner/other", "42"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newLegacyHost(t, cenci, tc.origin)
			seedAll(h)
			_, _, stderr := h.run("refine", tc.number, "--no-sandbox")
			if strings.Contains(stderr, "recovery:") || !strings.Contains(h.calls(), legacySpawn) {
				t.Errorf("stderr = %q, calls = %q; want the launch attempted", stderr, h.calls())
			}
		})
	}

	t.Run("a repair worker of a PR closing another issue launches", func(t *testing.T) {
		h := newLegacyHost(t, cenci, "owner/repo")
		h.seedRepair(43)
		_, _, stderr := h.run("implement", "42", "--no-sandbox")
		if strings.Contains(stderr, "recovery:") || !strings.Contains(h.calls(), legacySpawn) {
			t.Errorf("stderr = %q, calls = %q; want the launch attempted", stderr, h.calls())
		}
	})

	// #2060: with no babysit state for the PR, GitHub says which issues it closes.
	t.Run("a repair worker with no babysit state of a PR closing another issue launches", func(t *testing.T) {
		h := newLegacyHost(t, cenci, "owner/repo")
		h.seedEntry("ci-repair", 7)
		h.fakeGh(`{"closingIssuesReferences":[{"number":43}]}`)
		_, _, stderr := h.run("implement", "42", "--no-sandbox")
		if strings.Contains(stderr, "recovery:") || !strings.Contains(h.calls(), legacySpawn) {
			t.Errorf("stderr = %q, calls = %q; want the launch attempted", stderr, h.calls())
		}
	})

	t.Run("a missing recorded state directory does not refuse the launch", func(t *testing.T) {
		h := newLegacyHost(t, cenci, "owner/repo")
		recorded := filepath.Join(h.root, "custom-state")
		sum := sha256.Sum256([]byte(recorded))
		h.write(filepath.Join(h.stateDir(filepath.Join("babysit", "state-dirs")), hex.EncodeToString(sum[:])), recorded)

		// Positive control: the record is read, so a path that cannot be listed
		// refuses the launch.
		h.write(recorded, "")
		code, _, stderr := h.run("implement", "42", "--no-sandbox")
		if code != 1 || !strings.Contains(stderr, "state-dirs records") || h.calls() != "" {
			t.Fatalf("exit = %d, stderr = %q, calls = %q; want the unreadable state refusal", code, stderr, h.calls())
		}

		if err := os.Remove(recorded); err != nil {
			t.Fatal(err)
		}
		_, _, stderr = h.run("implement", "42", "--no-sandbox")
		if strings.Contains(stderr, "recovery:") || !strings.Contains(h.calls(), legacySpawn) {
			t.Errorf("stderr = %q, calls = %q; want the launch attempted", stderr, h.calls())
		}
	})

	t.Run("a dry run is not checked", func(t *testing.T) {
		h := newLegacyHost(t, cenci, "owner/repo")
		seedAll(h)
		code, stdout, stderr := h.run("implement", "42", "--dry-run")
		if code != 0 || !strings.Contains(stdout, "backend: herdr") {
			t.Errorf("exit = %d, stdout = %q, stderr = %q; want the dry run", code, stdout, stderr)
		}
	})

	t.Run("the tmux backend still reports a worker as active", func(t *testing.T) {
		h := newLegacyHost(t, cenci, "owner/repo")
		h.fake("docker", 0)
		h.fake("tmux", 0)
		h.seedLedger()
		code, stdout, stderr := h.run("implement", "42", "--backend", "tmux", "--session", "cenci", "--remote-control", "--json")
		if code != 0 || !strings.Contains(stdout, `"state":"active"`) || !strings.Contains(stdout, `"runner":"worker"`) {
			t.Errorf("exit = %d, stdout = %q, stderr = %q; want an active worker", code, stdout, stderr)
		}
	})

	// A reservation whose launcher is gone is no claim by itself, so the lookup
	// judges it: anything but a proven exit is refused the same way.
	for _, tc := range []struct {
		name  string
		setup func(*legacyHost)
	}{
		{"unreadable tmux", func(*legacyHost) {}},
		{"no tmux installed", func(h *legacyHost) {
			if err := os.Remove(filepath.Join(h.bin, "tmux")); err != nil {
				h.t.Fatal(err)
			}
		}},
	} {
		t.Run("dead reserver, "+tc.name, func(t *testing.T) {
			h := newLegacyHost(t, cenci, "owner/repo")
			h.seedTmuxRecord(false, legacyDeadPID)
			tc.setup(h)
			before := h.snapshot()
			code, _, stderr := h.run("refine", "42", "--no-sandbox")
			if code != 1 || !strings.Contains(stderr, `"Draining legacy tmux runs"`) {
				t.Errorf("exit = %d, stderr = %q; want the legacy record refusal", code, stderr)
			}
			if strings.Contains(h.calls(), legacySpawn) {
				t.Errorf("calls = %q; want no launch", h.calls())
			}
			if after := h.snapshot(); !maps.Equal(before, after) {
				t.Errorf("state files changed:\nbefore %v\nafter  %v", before, after)
			}
		})
	}

	for _, flags := range [][]string{
		{"--backend", "tmux"},
		{"--session", "cenci"},
		{"--session", "cenci", "--tmux-socket", legacySocket},
	} {
		t.Run("missing tmux with "+strings.Join(flags, " "), func(t *testing.T) {
			h := newLegacyHost(t, cenci, "owner/repo")
			if err := os.Remove(filepath.Join(h.bin, "tmux")); err != nil {
				t.Fatal(err)
			}
			code, _, stderr := h.run(append([]string{"refine", "42"}, flags...)...)
			want := "cenci run: the tmux backend was selected but tmux is not on PATH; drop --backend tmux, --session and --tmux-socket to launch on Herdr Core\n"
			if code != 1 || stderr != want {
				t.Errorf("exit = %d, stderr = %q; want 1 and %q", code, stderr, want)
			}
		})
	}
}
