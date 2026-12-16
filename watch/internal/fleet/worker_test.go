package fleet

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/run"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ticketstate"
)

const workerLaunchID = "0123456789abcdef0123456789abcdef"

type workerFixture struct {
	host     workerHost
	core     herdr.Result
	log      string
	starting bool
	onProbe  func()
}

// Exercise real Git resolution, launch tracking and local capacity files. No
// daemon, Docker, credentials, real Core session or external service is used.
func newWorkerFixture(t *testing.T) *workerFixture {
	t.Helper()
	for _, name := range []string{"HOME", "XDG_STATE_HOME", "XDG_CONFIG_HOME", "CENCI_SOCKET_DIR"} {
		t.Setenv(name, t.TempDir())
	}
	for _, name := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "CENCI_ATTENDED", "CENCI_SANDBOX", "HC_TERMINAL_ID"} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Chdir(t.TempDir())
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "https://github.com/Acme/Widgets.git"}} {
		if out, err := exec.CommandContext(t.Context(), "git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git fixture: %v, %s", err, out)
		}
	}
	bin := t.TempDir()
	f := &workerFixture{log: filepath.Join(bin, "launch"), core: herdr.Present}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FLEET_TEST_LOG", f.log)
	exectest.WriteExecutable(t, filepath.Join(bin, "herdr-core"), `#!/bin/sh
printf '%s\n' "$@" >> "$FLEET_TEST_LOG"
echo '{"address":"t1"}'
`)
	exectest.WriteExecutable(t, filepath.Join(bin, "cenci"), "#!/bin/sh\nexit 1\n")
	req := probeRequest()
	f.host.machines = func(context.Context) (map[string]herdr.Machine, error) {
		return map[string]herdr.Machine{"": {ID: req.ID, State: "connected"}}, nil
	}
	f.host.run = func(opts run.Opts, ctrl run.Controller) (run.RemoteResult, error) {
		opts.EnsureDaemon = func() {}
		if opts.Refine.Outcomes == nil {
			opts.Refine.Outcomes = func(context.Context, ticketstate.Repo, int) ticketstate.OutcomeResult {
				t.Fatal("unexpected ticket state lookup")
				return ticketstate.OutcomeResult{}
			}
		}
		return run.RunResult(opts, ctrl)
	}
	f.host.runs = refinerun.NewForFleet(refinerun.Dir(), refinerun.Options{Seams: refinerun.Seams{
		Terminal: func(context.Context, string) (herdr.Terminal, herdr.Result) {
			if f.onProbe != nil {
				f.onProbe()
			}
			key := refinerun.Key{Repo: req.Repo, Issue: req.Ticket, Workflow: req.Workflow}
			return herdr.Terminal{Address: "t1", Name: key.TerminalName(), Pid: 4242, CreatedMs: 42, State: "live"}, f.core
		},
		HostProcess: func(int) refinerun.HostState {
			const boot = "@0123abcd-0123-4abc-8def-0123456789ab"
			return refinerun.HostState{Start: "5000" + boot, Instance: "300:4000" + boot}
		},
		LaunchProcesses: func(_ context.Context, _, _, id string) ([]sandbox.ProcTarget, error) {
			if f.core == herdr.Present && id == workerLaunchID && !f.starting {
				return []sandbox.ProcTarget{{PID: "300", Start: "100"}}, nil
			}
			return nil, nil
		},
	}})
	return f
}

func (f *workerFixture) send(t *testing.T, req Request, state, reason string) Report {
	t.Helper()
	rep, err := f.host.handle(t.Context(), req, func(agent, dir string) (string, string, error) {
		if req.Action != "launch" || agent != req.Agent || dir == "" {
			t.Fatal("unexpected placement request")
		}
		return agent + "-cenci-widgets", "docker", nil
	})
	if err != nil || rep.State != state || rep.Reason != reason || !rep.Valid(req) {
		t.Fatalf("%s wanted %q/%q, got %+v, %v", req.Action, state, reason, rep, err)
	}
	return rep
}

func workerConfig(t *testing.T, body string) {
	t.Helper()
	path := run.DefaultConfigPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestWorkerLaunchInspectAndDisconnect(t *testing.T) {
	f := newWorkerFixture(t)
	workerConfig(t, `{"sandbox":false,"remoteControl":{"implement":true}}`)
	req := probeRequest()
	req.Agent = "claude"
	f.send(t, req, "ready", "")
	if _, err := os.Stat(filepath.Dir(refinerun.Dir())); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("probe created state: %v", err)
	}
	req.Action, req.LaunchID = "launch", workerLaunchID
	if rep := f.send(t, req, Active, ""); rep.Address != "t1" {
		t.Fatal("no local terminal")
	}
	f.send(t, req, Active, "")
	args, err := os.ReadFile(f.log)
	if err != nil || strings.Count(string(args), "\nrun\n") != 1 || !strings.Contains(string(args), workerLaunchID+"\n") ||
		!strings.Contains(string(args), "\nopen\n") || strings.Contains(string(args), "--remote-control") {
		t.Fatalf("expected one sandboxed run bound to controller ID: %q, %v", args, err)
	}
	conflict := probeRequest()
	conflict.Workflow = "refine"
	f.send(t, conflict, "refused", "tracked")
	req.Action = "inspect"
	workerConfig(t, `{"dispatch":{"loopEnabled":true,"repos":[{"repo":"acme/widgets"}]}}`)
	f.send(t, req, Active, "")
	wrong := req
	wrong.LaunchID = strings.Repeat("3", 32)
	f.send(t, wrong, "unknown", "")
	wrong = req
	wrong.Workflow = "refine"
	f.send(t, wrong, "unknown", "")
	f.core = herdr.Unreachable
	f.send(t, req, "unknown", "")
	workerConfig(t, "{}")
	generic := Request{Version: 1, ID: req.ID, Job: Job{Repo: req.Repo}, Action: "probe"}
	if got := f.send(t, generic, "ready", ""); !slices.Equal(got.Busy, []string{workerLaunchID}) {
		t.Fatal("lost unreachable launch")
	}
	f.core = herdr.Absent
	f.send(t, req, Idle, "")
	f.send(t, req, Idle, "")
	if got := f.send(t, generic, "ready", ""); len(got.Busy) != 0 {
		t.Fatal("exited launch still consumes capacity")
	}
}

func TestWorkerRejectsWrongTargetAndUnavailableLocalState(t *testing.T) {
	if _, err := Handle(t.Context(), Request{}, nil); err == nil {
		t.Fatal("invalid request accepted")
	}
	f := newWorkerFixture(t)
	req := probeRequest()
	mismatch := req
	mismatch.ID = strings.Repeat("b", 32)
	f.send(t, mismatch, "refused", "identity")
	mismatch = req
	mismatch.Repo = "acme/other"
	f.send(t, mismatch, "refused", "checkout")
	t.Run("subdirectory", func(t *testing.T) {
		if err := os.Mkdir("nested", 0o700); err != nil {
			t.Fatal(err)
		}
		t.Chdir("nested")
		f.send(t, req, "refused", "checkout")
	})
	workerConfig(t, `{"dispatch":{"loopEnabled":true,"repos":[{"repo":"Acme/Widgets"}]}}`)
	f.send(t, req, "refused", "dispatch")
	workerConfig(t, `{"agents":{"codex":{"sandboxCommand":"custom-command"}}}`)
	f.send(t, req, "refused", "template")
	generic := req
	generic.Job = Job{Repo: req.Repo}
	f.send(t, generic, "ready", "")
	workerConfig(t, `{"dispatch":{"repairReserve":99}}`)
	f.send(t, req, "unknown", "")
	workerConfig(t, "{}")
	if err := capacity.NewStore(capacity.Dir()).WriteFile("ledger.json", []byte("{")); err != nil {
		t.Fatal(err)
	}
	f.send(t, req, "unknown", "")
	if _, err := os.Stat(f.log); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a refused or read-only request spawned")
	}
}

func TestWorkerRechecksCapacityBeforeLaunch(t *testing.T) {
	f := newWorkerFixture(t)
	req := probeRequest()
	workerConfig(t, `{"dispatch":{"concurrencyCap":4,"repairReserve":1,"repos":[{"repo":"ACME/widgets","concurrencyCap":1}]}}`)
	if r := f.send(t, req, "ready", ""); r.Limit != 1 {
		t.Fatalf("repo limit %d", r.Limit)
	}
	ledger := capacity.NewLedger(capacity.Dir(), capacity.Options{})
	for _, ticket := range []int{20, 42} {
		dec, err := ledger.Admit(capacity.Request{Kind: capacity.KindImplement, Ticket: ticket, Repo: req.Repo, Limits: capacity.Limits{Machine: 5}})
		if err != nil || !dec.Admitted {
			t.Fatalf("seed dispatch reservation: %v, %s", err, dec.Reason)
		}
		if ticket == 20 {
			req.Action, req.LaunchID = "launch", workerLaunchID
			f.send(t, req, "refused", "full")
		}
	}
	f.send(t, req, "refused", "dispatch")
	workerConfig(t, `{"dispatch":{"concurrencyCap":4,"repairReserve":1}}`)
	if err := ledger.Wait(capacity.WaitRequest{Repo: req.Repo, Ticket: 60, Kind: capacity.KindCIRepair, Interval: time.Minute, Reason: capacity.ReasonMachineCap}); err != nil {
		t.Fatal(err)
	}
	req.Ticket = 43
	req.Action, req.LaunchID = "probe", ""
	if r := f.send(t, req, "ready", ""); r.Limit != 3 || r.Other != 3 {
		t.Fatalf("reserve or wait not counted: %+v", r)
	}
	req.Action, req.LaunchID = "launch", workerLaunchID
	f.send(t, req, "refused", "full")
	if _, err := os.Stat(f.log); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("overbooked worker")
	}
}

func TestWorkerDispatchConflict(t *testing.T) {
	newWorkerFixture(t)
	for _, tc := range []struct {
		cfg  string
		want bool
	}{
		{`{}`, false},
		{`{"dispatch":{"repos":[{"repo":"Acme/Widgets"}]}}`, false},
		{`{"dispatch":{"loopEnabled":true,"repos":[{"repo":"other/repo"}]}}`, false},
		{`{"dispatch":{"loopEnabled":true,"repos":[{"repo":"Acme/Widgets"}]}}`, true},
		{`{`, true},
	} {
		workerConfig(t, tc.cfg)
		if got := DispatchConflict("acme/widgets"); got != tc.want {
			t.Errorf("config %s, conflict = %v", tc.cfg, got)
		}
	}
}

func TestWorkerPendingRunConsumesOneSlot(t *testing.T) {
	f := newWorkerFixture(t)
	req := probeRequest()
	key := refinerun.Key{Repo: req.Repo, Issue: req.Ticket, Workflow: req.Workflow}
	res, err := f.host.runs.Reserve(t.Context(), key, refinerun.Launch{
		LauncherPID: os.Getpid(), Backend: refinerun.BackendHerdr, LaunchID: workerLaunchID,
	})
	if err != nil || res.State != refinerun.Fresh {
		t.Fatalf("reserve: %v, %v", res.State, err)
	}
	req.Action, req.LaunchID = "inspect", workerLaunchID
	f.send(t, req, Pending, "")
	req.Action = "launch"
	f.send(t, req, Pending, "")
	ledger := capacity.NewLedger(capacity.Dir(), capacity.Options{})
	dec, err := ledger.Admit(capacity.Request{
		Kind: capacity.KindImplement, Ticket: req.Ticket, Repo: req.Repo,
		LaunchID: workerLaunchID, Limits: capacity.Limits{Machine: 5},
	})
	if err != nil || !dec.Admitted {
		t.Fatalf("seed dispatch reservation: %v, %s", err, dec.Reason)
	}
	probe := probeRequest()
	probe.Ticket++
	if r := f.send(t, probe, "ready", ""); !slices.Equal(r.Busy, []string{workerLaunchID}) || r.Other != 0 {
		t.Fatalf("a pending run must consume exactly one slot: %+v", r)
	}
	// A damaged capacity file must not hide a proven conflict from the
	// scheduler, which could then attempt the same ticket on another worker.
	if err := capacity.NewStore(capacity.Dir()).WriteFile("ledger.json", []byte("{")); err != nil {
		t.Fatal(err)
	}
	f.send(t, probeRequest(), "refused", "tracked")
}

func TestWorkerAdmissionAfterDryRun(t *testing.T) {
	f := newWorkerFixture(t)
	req := probeRequest()
	workerConfig(t, `{"dispatch":{"concurrencyCap":1}}`)
	preflight := f.host.run
	f.host.run = func(opts run.Opts, ctrl run.Controller) (run.RemoteResult, error) {
		if !opts.DryRun {
			t.Fatal("attempted to launch after the last slot was taken during preflight")
		}
		res, err := preflight(opts, ctrl)
		dec, admitErr := capacity.NewLedger(capacity.Dir(), capacity.Options{}).Admit(capacity.Request{
			Kind: capacity.KindCIRepair, Ticket: 20, Repo: req.Repo, Limits: capacity.Limits{Machine: 1},
		})
		if admitErr != nil || !dec.Admitted {
			t.Fatalf("seed concurrent repair: %v, %s", admitErr, dec.Reason)
		}
		return res, err
	}
	req.Action, req.LaunchID = "launch", workerLaunchID
	f.send(t, req, "refused", "full")
}

func TestWorkerRejectsAnotherWorkflowStartedDuringDryRun(t *testing.T) {
	f := newWorkerFixture(t)
	req := probeRequest()
	preflight := f.host.run
	f.host.run = func(opts run.Opts, ctrl run.Controller) (run.RemoteResult, error) {
		if !opts.DryRun {
			t.Fatal("attempted to launch after a different workflow reserved the ticket")
		}
		res, err := preflight(opts, ctrl)
		key := refinerun.Key{Repo: req.Repo, Issue: req.Ticket, Workflow: "refine"}
		row, reserveErr := f.host.runs.Reserve(t.Context(), key, refinerun.Launch{
			LauncherPID: os.Getpid(), Backend: refinerun.BackendHerdr, LaunchID: strings.Repeat("b", 32),
		})
		if reserveErr != nil || row.State != refinerun.Fresh {
			t.Fatalf("seed concurrent workflow: %v, %v", reserveErr, row.State)
		}
		return res, err
	}
	req.Action, req.LaunchID = "launch", workerLaunchID
	f.send(t, req, "refused", "tracked")
}

func TestWorkerAmbiguousLaunchNeverClaimsSuccess(t *testing.T) {
	f := newWorkerFixture(t)
	req := probeRequest()
	req.Action, req.LaunchID = "launch", workerLaunchID
	preflight := f.host.run
	for _, mode := range []string{"error", "wrong id", "wrong issue", "remote terminal", "untracked"} {
		f.host.run = func(opts run.Opts, ctrl run.Controller) (run.RemoteResult, error) {
			if opts.DryRun {
				return preflight(opts, ctrl)
			}
			res := run.RemoteResult{
				Tracked: true, Repo: req.Repo, Issue: req.Ticket, Workflow: req.Workflow, Runner: req.Workflow,
				LaunchID: req.LaunchID, State: run.StateLaunched, Terminal: run.RemoteTerminal{Backend: "herdr", Address: "t1"},
			}
			switch mode {
			case "error":
				return res, errors.New("private path or error detail")
			case "wrong id":
				res.LaunchID = strings.Repeat("a", 32)
			case "wrong issue":
				res.Issue++
			case "remote terminal":
				res.Terminal.Address = "other/t1"
			case "untracked":
				res.Tracked = false
			}
			return res, nil
		}
		f.send(t, req, "unknown", "")
	}
}

func TestWorkerReceiptAloneDoesNotExposeTerminal(t *testing.T) {
	for _, mode := range []string{"missing terminal evidence", "process starting"} {
		t.Run(mode, func(t *testing.T) {
			f := newWorkerFixture(t)
			if mode == "missing terminal evidence" {
				f.core = herdr.Unreachable
			} else {
				f.starting = true
			}
			req := probeRequest()
			req.Action, req.LaunchID = "launch", workerLaunchID
			f.send(t, req, Pending, "")
			req.Action = "inspect"
			f.core = herdr.Present
			f.send(t, req, "unknown", "")
			f.starting = false
			if mode == "process starting" {
				f.send(t, req, Active, "")
			}
		})
	}
}

func TestWorkerInspectDoesNotDependOnUnrelatedRuns(t *testing.T) {
	f := newWorkerFixture(t)
	req := probeRequest()
	req.Action, req.LaunchID = "launch", workerLaunchID
	f.send(t, req, Active, "")
	path := filepath.Join(refinerun.Dir(), strings.Repeat("a", 64)+".json")
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.send(t, probeRequest(), "unknown", "")
	f.send(t, req, Active, "") // Recover a replay without relying on the broken inventory.
	fresh := req
	fresh.LaunchID, fresh.Ticket = strings.Repeat("3", 32), req.Ticket+1
	f.send(t, fresh, "refused", "runtime")
	req.Action = "inspect"
	f.send(t, req, Active, "")
	f.core = herdr.Absent
	f.send(t, req, Idle, "")
	req.Action = "launch"
	f.send(t, req, "unknown", "")
	if args, err := os.ReadFile(f.log); err != nil || strings.Count(string(args), "\nrun\n") != 1 {
		t.Fatal("replayed a launch with a damaged inventory")
	}
}

func TestWorkerRefusesAdmissionReadFailureBeforeSpawn(t *testing.T) {
	for _, mode := range []string{"machine", "config", "ledger", "changing inventory"} {
		t.Run(mode, func(t *testing.T) {
			f := newWorkerFixture(t)
			req := probeRequest()
			req.Action, req.LaunchID = "launch", workerLaunchID
			switch mode {
			case "machine":
				f.host.machines = func(context.Context) (map[string]herdr.Machine, error) {
					return nil, errors.New("Core unavailable")
				}
			case "config":
				workerConfig(t, "{")
			case "ledger":
				if err := capacity.NewStore(capacity.Dir()).WriteFile("ledger.json", []byte("{")); err != nil {
					t.Fatal(err)
				}
			case "changing inventory":
				f.send(t, req, Active, "")
				req.Ticket, req.LaunchID = req.Ticket+1, strings.Repeat("3", 32)
				f.onProbe = func() {
					f.onProbe = nil
					key := refinerun.Key{Repo: req.Repo, Issue: req.Ticket + 1, Workflow: req.Workflow}
					_, err := f.host.runs.Reserve(t.Context(), key, refinerun.Launch{
						LauncherPID: os.Getpid(), Backend: refinerun.BackendHerdr, LaunchID: strings.Repeat("4", 32),
					})
					if err != nil {
						t.Fatal(err)
					}
				}
			}
			call := f.host.run
			f.host.run = func(opts run.Opts, ctrl run.Controller) (run.RemoteResult, error) {
				if !opts.DryRun {
					t.Fatal("launch attempted despite invalid admission")
				}
				return call(opts, ctrl)
			}
			f.send(t, req, "refused", "runtime")
			if mode != "changing inventory" {
				f.send(t, probeRequest(), "unknown", "")
			}
			req.Action = "inspect"
			f.send(t, req, "unknown", "")
		})
	}
}

func TestWorkerRefusesFailedOutcomeBeforeReservation(t *testing.T) {
	f := newWorkerFixture(t)
	req := probeRequest()
	req.Action, req.LaunchID = "launch", workerLaunchID
	f.send(t, req, Active, "")
	f.core = herdr.Absent
	req.LaunchID = strings.Repeat("3", 32)
	call, checked := f.host.run, false
	f.host.run = func(opts run.Opts, ctrl run.Controller) (run.RemoteResult, error) {
		opts.Refine.Outcomes = func(context.Context, ticketstate.Repo, int) ticketstate.OutcomeResult {
			checked = true
			return ticketstate.OutcomeResult{Err: errors.New("offline")}
		}
		return call(opts, ctrl)
	}
	f.send(t, req, "refused", "runtime")
	if args, err := os.ReadFile(f.log); !checked || err != nil || strings.Count(string(args), "\nrun\n") != 1 {
		t.Fatal("expected an offline outcome read and only the original launch")
	}
}

type unconfirmedStore struct{ run.RunStore }

func (unconfirmedStore) Confirm(refinerun.Key, string, string, refinerun.Placement) error {
	return refinerun.ErrNotOwned
}

func TestWorkerLateAdmissionConflictsAndUncertainConfirmation(t *testing.T) {
	for _, tc := range []struct{ mode, state, reason string }{
		{"dispatch", "refused", "dispatch"},
		{"unreadable ledger", "refused", "runtime"},
		{"competing reservation", "refused", "tracked"},
		{"same reservation", Pending, ""},
		{"stale confirmation", "unknown", ""},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			f := newWorkerFixture(t)
			req := probeRequest()
			req.Action, req.LaunchID = "launch", workerLaunchID
			call := f.host.run
			f.host.run = func(opts run.Opts, ctrl run.Controller) (run.RemoteResult, error) {
				if opts.DryRun {
					return call(opts, ctrl)
				}
				switch tc.mode {
				case "dispatch":
					dec, err := capacity.NewLedger(capacity.Dir(), capacity.Options{}).Admit(capacity.Request{
						Kind: capacity.KindImplement, Ticket: req.Ticket, Repo: req.Repo, Limits: capacity.Limits{Machine: 5},
					})
					if err != nil || !dec.Admitted {
						t.Fatalf("seed dispatch reservation: %v, %s", err, dec.Reason)
					}
				case "unreadable ledger":
					if err := capacity.NewStore(capacity.Dir()).WriteFile("ledger.json", []byte("{")); err != nil {
						t.Fatal(err)
					}
				case "competing reservation", "same reservation":
					id := req.LaunchID
					if tc.mode == "competing reservation" {
						id = strings.Repeat("b", 32)
					}
					key := refinerun.Key{Repo: req.Repo, Issue: req.Ticket, Workflow: req.Workflow}
					if _, err := f.host.runs.Reserve(t.Context(), key, refinerun.Launch{
						LauncherPID: os.Getpid(), Backend: refinerun.BackendHerdr, LaunchID: id,
					}); err != nil {
						t.Fatal(err)
					}
				case "stale confirmation":
					opts.Refine.Store = unconfirmedStore{opts.Refine.Store}
				}
				return call(opts, ctrl)
			}
			f.send(t, req, tc.state, tc.reason)
			if _, err := os.Stat(f.log); (tc.mode == "stale confirmation") != (err == nil) {
				t.Fatalf("unexpected Core launch evidence: %v", err)
			}
		})
	}
}

type unreleasedStore struct{ run.RunStore }

func (unreleasedStore) Release(refinerun.Key, string, string) error {
	return errors.New("release failed")
}

func TestWorkerRuntimeRefusalRequiresProof(t *testing.T) {
	for _, mode := range []string{"placement failure", "Core refusal", "lost receipt", "release failure"} {
		t.Run(mode, func(t *testing.T) {
			f := newWorkerFixture(t)
			req := probeRequest()
			req.Action, req.LaunchID = "launch", workerLaunchID
			core := filepath.Join(filepath.Dir(f.log), "herdr-core")
			switch mode {
			case "placement failure":
				rep, err := f.host.handle(t.Context(), req, func(string, string) (string, string, error) {
					return "", "", errors.New("private runtime detail")
				})
				if err != nil || rep.State != "refused" || rep.Reason != "runtime" || !rep.Valid(req) {
					t.Fatalf("placement failed before launch: %+v, %v", rep, err)
				}
			case "Core refusal":
				exectest.WriteExecutable(t, core, "#!/bin/sh\nexit 1\n")
				f.send(t, req, "refused", "runtime")
			case "lost receipt", "release failure":
				if mode == "release failure" {
					call := f.host.run
					f.host.run = func(opts run.Opts, ctrl run.Controller) (run.RemoteResult, error) {
						opts.Refine.Store = unreleasedStore{opts.Refine.Store}
						return call(opts, ctrl)
					}
					exectest.WriteExecutable(t, core, "#!/bin/sh\nexit 1\n")
				} else {
					exectest.WriteExecutable(t, core, "#!/bin/sh\necho '{}'\n")
				}
				f.send(t, req, "unknown", "")
				req.Action = "inspect"
				f.send(t, req, Pending, "")
				return
			}
			if rows, err := f.host.runs.Inventory(t.Context()); err != nil || len(rows) != 0 {
				t.Fatalf("a refused launch must have no reservation: %v, %v", len(rows), err)
			}
		})
	}
}

func TestWorkerStatusUsesMachineCapacity(t *testing.T) {
	f := newWorkerFixture(t)
	req := probeRequest()
	workerConfig(t, `{"dispatch":{"concurrencyCap":4,"repairReserve":1,"loopEnabled":true,"repos":[{"repo":"Acme/Widgets","concurrencyCap":0}]}}`)
	f.send(t, req, "refused", "dispatch")
	req.Job = Job{Repo: req.Repo}
	if got := f.send(t, req, "ready", ""); got.Limit != 3 {
		t.Fatalf("repo policy changed machine limit to %d", got.Limit)
	}
}

func TestWorkerLimitsNewTicketsAtInventoryBoundary(t *testing.T) {
	newWorkerFixture(t)
	req := probeRequest()
	workerConfig(t, `{"dispatch":{"concurrencyCap":8}}`)
	rows := make([]refinerun.Result, 1024)
	for i := range rows {
		rows[i] = refinerun.Result{Verdict: refinerun.VerdictExited, Record: refinerun.Record{
			Repo: req.Repo, Issue: req.Ticket + 1 + i, Workflow: req.Workflow,
		}}
	}
	for _, free := range []int{1, 0} {
		rep, reason, err := workerCapacity(req, rows[:len(rows)-free])
		if err != nil || reason != "" || rep.Limit != free || len(rep.Busy) != 0 || rep.Other != 0 {
			t.Errorf("expected room for %d additional tickets, got %+v, %q, %v", free, rep, reason, err)
		}
	}
}
