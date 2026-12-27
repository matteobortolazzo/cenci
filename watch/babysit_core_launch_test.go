package main_test

// Ticket #2125 (P79, P80): black-box tests of the four workers a Core-armed
// supervisor starts. A built `cenci babysit --once --backend herdr` ticks against
// a fake `gh`, self-execs `cenci run <workflow> --backend herdr`, and a fake
// `herdr-core` records the `run` call. The recorded command is then run the way
// Core would, in the recorded directory, against fake `claude` and `codex`
// clients across the host/sandbox x Claude/Codex matrix. A tmux-armed control
// runs the same four triggers and must never call `herdr-core`.
//
// Isolation (watch/docs/test-isolation.md): the world is babysit_ci_repair_launch_
// test.go's ciRepairWorld (isolated HOME, XDG dirs, daemon snapshot, fake tmux and
// runtimes, no gh credentials). HC_SOCKET names a test-owned socket that answers
// only Core's readiness hello, so no real Core is reachable.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox/launcher"
)

const (
	coreAttention     = "babysit-attention"
	coreAttentionArg  = ciRepairPR + " CI retry cap reached"
	coreMergeRepairOp = "/cenci:merge-repair " + ciRepairPR
)

var coreWorkflows = []string{"ci-repair", "merge-repair", "babysit-review", coreAttention}

// coreWorkerWorld is a ciRepairWorld whose next tick launches one workflow, plus
// a recording Herdr Core.
type coreWorkerWorld struct {
	*ciRepairWorld
	coreLog, factsLog, attachLog string
}

// newCoreWorkerWorld builds the fixtures that make the next tick of a supervisor
// launch workflow. Core is faked in every world, the tmux control's included, so
// a call to it is always recorded rather than failing on its own.
func newCoreWorkerWorld(t *testing.T, cell ciRepairCell, workflow string) *coreWorkerWorld {
	t.Helper()
	var base *ciRepairWorld
	if workflow == "babysit-review" {
		base = newReviewWorld(t, cell)
	} else {
		base = newCIRepairWorld(t, cell, ciRepairWorldOpts{})
		base.setPanes(t, ciRepairOtherRow)
		base.seedState(t)
	}
	// A sandboxed launch resolves its container from the repository that holds
	// the launch directory. The origin is never read: the launch names the repo.
	if out, err := exec.Command("git", "-C", base.workDir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	root := t.TempDir()
	w := &coreWorkerWorld{ciRepairWorld: base,
		coreLog: filepath.Join(root, "core.log"), factsLog: filepath.Join(root, "facts.log"), attachLog: filepath.Join(root, "attach.log")}

	switch workflow {
	case "merge-repair":
		data, err := os.ReadFile(filepath.Join(w.fixtures, "pr.json"))
		if err != nil {
			t.Fatal(err)
		}
		var pr map[string]any
		if err := json.Unmarshal(data, &pr); err != nil {
			t.Fatal(err)
		}
		pr["mergeStateStatus"], pr["mergeable"] = "DIRTY", "CONFLICTING"
		if data, err = json.Marshal(pr); err != nil {
			t.Fatal(err)
		}
		ciRepairWrite(t, filepath.Join(w.fixtures, "pr.json"), string(data))
	case coreAttention:
		// The CI retry budget is used up.
		data, err := json.Marshal(map[string]any{
			"schemaVersion": adapterLaunchSchema, "pr": ciRepairPR, "repo": ciRepairRepo, "agent": cell.agent,
			"intervalSeconds": 60, "currentDelaySeconds": 60, "status": "running", "updatedAt": "2026-01-01T00:00:00Z",
			"ciFixAttempts": 3,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(babysitStatePath(w.stateDir, ciRepairRepo, ciRepairPR), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	for _, kv := range w.env {
		if codexHome, ok := strings.CutPrefix(kv, "CODEX_HOME="); ok {
			for _, skill := range []string{"ci-repair", "address-review", coreAttention} {
				adapter := filepath.Join(codexHome, "plugins", "cache", "cenci", "cenci", "1.2.3", "skills", skill, "codex.md")
				if err := os.MkdirAll(filepath.Dir(adapter), 0o755); err != nil {
					t.Fatal(err)
				}
				ciRepairWrite(t, adapter, "# "+skill+" Codex procedure\n")
			}
		}
	}
	w.installRecordingClients(t)
	if cell.sandbox {
		w.installAttachLog(t)
	}
	w.installFakeCore(t, root)
	return w
}

// installRecordingClients replaces the fake clients: every one records its argv,
// its working directory and its attended pin, reports a finished turn when it was
// asked to stream, and exits, so an interactive launch ends too.
func (w *coreWorkerWorld) installRecordingClients(t *testing.T) {
	t.Helper()
	q := exectest.ShellQuote
	record := `printf '%s\000' "$#" "$@" >> ` + q(w.clientLog) + "\n" +
		`printf '%s %s\n' "$(pwd -P)" "${CENCI_ATTENDED-unset}" >> ` + q(w.factsLog) + "\n"
	exectest.WriteExecutable(t, filepath.Join(w.binDir, "claude"), "#!/bin/sh\n"+record+
		`for a do [ "$a" != --output-format ] || echo '{"type":"result","subtype":"success","is_error":false}'; done`+"\nexit 0\n")
	exectest.WriteExecutable(t, filepath.Join(w.binDir, "codex"), "#!/bin/sh\n"+
		`[ "$1 $2 $3" != "plugin list --json" ] || { cat `+q(filepath.Join(w.fixtures, "plugins.json"))+"; exit 0; }\n"+record+
		`for a do [ "$a" != --json ] || echo '{"type":"turn.completed"}'; done`+"\nexit 0\n")
}

// installAttachLog records every runtime `exec`, which carries the environment a
// sandboxed client is started with.
func (w *coreWorkerWorld) installAttachLog(t *testing.T) {
	t.Helper()
	for _, name := range []string{"docker", "podman"} {
		wrapped := filepath.Join(w.binDir, name+".wrapped")
		if err := os.Rename(filepath.Join(w.binDir, name), wrapped); err != nil {
			t.Fatal(err)
		}
		exectest.WriteExecutable(t, filepath.Join(w.binDir, name), "#!/bin/sh\n"+
			`[ "$1" != exec ] || printf '%s\000' "$#" "$@" >> `+exectest.ShellQuote(w.attachLog)+"\n"+
			"exec "+exectest.ShellQuote(wrapped)+` "$@"`+"\n")
	}
}

// installFakeCore puts run_test.go's recording herdr-core on PATH, answering
// --version too, and serves the readiness hello on a test-owned socket.
func (w *coreWorkerWorld) installFakeCore(t *testing.T, root string) {
	t.Helper()
	fake, ctl := filepath.Join(root, "core-state"), filepath.Join(root, "core-ctl")
	for _, d := range []string{filepath.Join(fake, "procs"), ctl} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script := strings.Replace(refineFakeHerdrCore, ">> @LOG@\n",
		">> @LOG@\n[ \"$1\" != --version ] || { echo 'herdr-core 0.1.23'; exit 0; }\n", 1)
	q := exectest.ShellQuote
	exectest.WriteExecutable(t, filepath.Join(w.binDir, "herdr-core"),
		strings.NewReplacer("@FAKE@", q(fake), "@CTL@", q(ctl), "@LOG@", q(w.coreLog)).Replace(script))

	// The process every fake terminal reports: a throwaway child, never the test.
	terminal := exec.Command("sleep", "600")
	if err := terminal.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = terminal.Process.Kill()
		_ = terminal.Wait()
	})

	serveCoreHello(t, "0.1.23")

	w.env = append(w.env,
		"HC_SOCKET="+os.Getenv("HC_SOCKET"), "HC_SESSION=", "HC_TERMINAL_ID=", "HC_TERMINAL_SOCKET=", "TMUX=", "TMUX_PANE=",
		"CENCI_ATTENDED=", "CENCI_ATTENDED_ORIGIN=", "CENCI_RUN_REPO=", "GH_REPO=",
		"FAKE_TERMINAL_PID="+strconv.Itoa(terminal.Process.Pid))
}

// coreTick is one `cenci babysit --once` of a Core-armed supervisor, started from
// a directory that is not the recorded launch directory.
func (w *coreWorkerWorld) coreTick(t *testing.T, step string) {
	t.Helper()
	cmd := exec.Command(binaryPath, "babysit", ciRepairPR, "--agent", w.cell.agent, "--once", "--backend", "herdr",
		"--state-dir", w.stateDir, "--dir", w.workDir)
	cmd.Dir, cmd.Env = t.TempDir(), w.env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: cenci babysit --once: %v; output:\n%s", step, err, out)
	}
}

// coreRuns are the terminal-creating calls Core received, in order.
func (w *coreWorkerWorld) coreRuns(t *testing.T) [][]string {
	t.Helper()
	var runs [][]string
	for _, c := range adapterLaunchCalls(t, w.coreLog) {
		if len(c) > 1 && c[0] == "--json" && c[1] == "run" {
			runs = append(runs, c)
		}
	}
	return runs
}

// recordedCoreRun is one recorded `run` call, split at its command.
type recordedCoreRun struct {
	dir     string
	flags   []string // before "--"
	command []string // the program Core runs
	pin     string   // the launch script's first positional
}

func (w *coreWorkerWorld) onlyCoreLaunch(t *testing.T) recordedCoreRun {
	t.Helper()
	runs := w.coreRuns(t)
	if len(runs) != 1 {
		t.Fatalf("Core run calls = %q, want exactly one", runs)
	}
	args := runs[0]
	sep := slices.Index(args, "--")
	at := slices.Index(args, "--cwd")
	script := slices.Index(args, "cenci-run")
	if sep < 0 || at < 0 || at+1 >= sep || script < sep || script+1 >= len(args) {
		t.Fatalf("Core run argv = %q, want --cwd <dir> and -- <launch script> cenci-run <pin>", args)
	}
	return recordedCoreRun{dir: args[at+1], flags: args[:sep], command: args[sep+1:], pin: args[script+1]}
}

// runInCore runs the recorded command in the recorded directory, as Core would,
// under an inherited attended pin that the launch must override.
func (w *coreWorkerWorld) runInCore(t *testing.T, l recordedCoreRun) {
	t.Helper()
	words := make([]string, len(l.command))
	for i, a := range l.command {
		words[i] = exectest.ShellQuote(a)
	}
	code, out := w.runWorker(t, "cd "+exectest.ShellQuote(l.dir)+" && exec "+strings.Join(words, " "), "CENCI_ATTENDED=1")
	if code != 0 {
		t.Fatalf("worker exit = %d, want 0; output:\n%s", code, out)
	}
}

// wantCoreClientArgv is the argv the routed client must receive for workflow.
func (w *coreWorkerWorld) wantCoreClientArgv(t *testing.T, workflow string) []string {
	t.Helper()
	cell := w.cell
	sandboxClaude := []string{"--dangerously-skip-permissions", "--model"}
	switch workflow {
	case "ci-repair":
		return cell.wantClientArgv()
	case "babysit-review":
		launch := reviewState(t, w.ciRepairWorld).ReviewLaunch
		if launch == nil {
			t.Fatal("no review launch is recorded")
		}
		return wantReviewArgv(cell, reviewArg(launch.Nonce))
	case "merge-repair":
		// Always Claude Opus, whatever the supervisor was armed as.
		if cell.sandbox {
			return append(sandboxClaude, "opus", "--print", "--output-format", "stream-json", "--verbose", coreMergeRepairOp)
		}
		return []string{"--model", "opus", "--print", "--output-format", "stream-json", "--verbose", "--", coreMergeRepairOp}
	}
	model := launcher.DefaultModel(cell.agent)
	switch {
	case cell.agent == "claude" && !cell.sandbox:
		return []string{"--", "/cenci:" + coreAttention + " " + coreAttentionArg}
	case cell.agent == "codex" && !cell.sandbox:
		return []string{"$cenci:" + coreAttention + " " + coreAttentionArg}
	case cell.agent == "claude":
		return append(sandboxClaude, model, "/cenci:"+coreAttention+" "+coreAttentionArg)
	default:
		return []string{"--dangerously-bypass-approvals-and-sandbox", "--dangerously-bypass-hook-trust", "--model", model, "$cenci:" + coreAttention + " " + coreAttentionArg}
	}
}

// P79: every worker starts on Core with the recorded directory, the configured
// sandbox setting, the routed client and the unattended pin, and merge-repair is
// Claude Opus.
func TestBabysitCoreWorkersStartAtTheProcessBoundary(t *testing.T) {
	for _, cell := range ciRepairCells {
		for _, workflow := range coreWorkflows {
			t.Run(cell.name()+"/"+workflow, func(t *testing.T) {
				w := newCoreWorkerWorld(t, cell, workflow)

				w.coreTick(t, "launch tick")

				l := w.onlyCoreLaunch(t)
				dir, err := filepath.EvalSymlinks(w.workDir)
				if err != nil {
					t.Fatal(err)
				}
				if l.dir != dir {
					t.Errorf("terminal directory = %q, want the recorded %q", l.dir, dir)
				}
				if l.pin != "0" {
					t.Errorf("attended pin = %q, want the unattended 0", l.pin)
				}
				agent := cell.agent
				if workflow == "merge-repair" {
					agent = "claude"
				}
				if !slices.Contains(l.flags, "cenci.agent="+agent) {
					t.Errorf("Core run flags = %q, want the client %s", l.flags, agent)
				}
				// Attention is untracked: no terminal name, so no run record.
				if named := slices.Contains(l.flags, "--name"); named != (workflow != coreAttention) {
					t.Errorf("Core run flags = %q, named terminal = %v", l.flags, named)
				}
				joined := strings.Join(l.command, "\x00")
				if opened := strings.Contains(joined, "cenci\x00open\x00"); opened != cell.sandbox {
					t.Errorf("command %q goes through `cenci open` = %v, want %v", l.command, opened, cell.sandbox)
				}
				w.requireWindows(t) // a Core launch opens no tmux window

				w.runInCore(t, l)

				if got, want := w.clientArgv(t), w.wantCoreClientArgv(t, workflow); !slices.Equal(got, want) {
					t.Errorf("client argv =\n %q\nwant\n %q", got, want)
				}
				if cell.sandbox {
					// The attach is the one exec that runs the client binary.
					var attached [][]string
					for _, c := range adapterLaunchCalls(t, w.attachLog) {
						if slices.Contains(c, "/opt/cenci-agent/current/node_modules/.bin/"+agent) {
							attached = append(attached, c)
						}
					}
					if len(attached) != 1 || !slices.Contains(attached[0], "CENCI_ATTENDED=0") || slices.Contains(attached[0], "CENCI_ATTENDED=1") {
						t.Errorf("sandbox attach = %q, want one carrying the unattended pin", attached)
					}
				} else {
					facts, err := os.ReadFile(w.factsLog)
					if err != nil {
						t.Fatal(err)
					}
					if got, want := string(facts), dir+" 0\n"; got != want {
						t.Errorf("client directory and pin = %q, want %q", got, want)
					}
				}

				// The notice of a hold is sent once.
				if workflow == coreAttention {
					w.coreTick(t, "tick after the notice")
					if runs := w.coreRuns(t); len(runs) != 1 {
						t.Errorf("Core run calls after a second tick = %q, want still one", runs)
					}
				}
			})
		}
	}
}

// P80: a review worker on Core receives its receipt nonce, and the supervisor
// accepts that nonce's receipt once: a later receipt under the same nonce settles
// nothing, even for a new revision of the comment.
func TestBabysitCoreReviewReceiptNonceIsAcceptedOnce(t *testing.T) {
	for _, cell := range []ciRepairCell{{"claude", false}, {"codex", false}} {
		t.Run(cell.name(), func(t *testing.T) {
			w := newCoreWorkerWorld(t, cell, "babysit-review")
			w.coreTick(t, "launch tick")
			launch := reviewState(t, w.ciRepairWorld).ReviewLaunch
			if launch == nil || !reviewNoncePattern.MatchString(launch.Nonce) {
				t.Fatalf("reviewLaunch = %+v, want a 32-hex nonce", launch)
			}
			nonce := launch.Nonce
			l := w.onlyCoreLaunch(t)
			w.runInCore(t, l)
			argv := w.clientArgv(t)
			if last := argv[len(argv)-1]; !strings.Contains(last, "--receipt-nonce "+nonce+" ") {
				t.Fatalf("the worker was given %q, want the recorded nonce %s", last, nonce)
			}

			w.setDiscussion(t, reviewHumanComment, reviewReceiptComment(nonce, "addressed"))
			w.coreTick(t, "receipt tick")
			done := reviewState(t, w.ciRepairWorld)
			if len(done.Pending) != 0 || !slices.Equal(done.Addressed, []string{"discussion:11"}) || done.Consumed[nonce] != 12 ||
				done.Receipts["discussion:11"].ReceiptCommentID != 12 {
				t.Fatalf("after the receipt: pending %v addressed %v consumed %v receipts %+v, want comment 12 accepted",
					done.Pending, done.Addressed, done.Consumed, done.Receipts)
			}
			// The worker's ledger entry is still held, so its launch stays
			// outstanding: only the consumed nonce stands against the replay below.
			if done.ReviewLaunch == nil || done.ReviewLaunch.Nonce != nonce {
				t.Fatalf("reviewLaunch = %+v, want the launch of nonce %s still outstanding", done.ReviewLaunch, nonce)
			}

			const edited = "please also cover the empty and the nil input"
			editedComment := reviewComment(reviewCommentID, reviewCommenter, edited, "2026-11-10T11:00:00Z", "2099-01-01T00:00:01Z")
			replay := "<!-- cenci-review-receipt:" + nonce + " -->\nhead: " + reviewHeadSHA + "\n" +
				"- discussion:" + fmt.Sprint(reviewCommentID) + " revision=" + reviewRevision(edited) + " outcome=addressed\n"
			// The accepted comment is gone, so the replay is the only receipt.
			w.setDiscussion(t, editedComment,
				reviewComment(14, reviewMaintainer, replay, "2099-01-01T00:00:02Z", "2099-01-01T00:00:02Z"))
			w.coreTick(t, "replay tick")

			again := reviewState(t, w.ciRepairWorld)
			// The refused replay is also read as an ordinary new comment.
			if !slices.Contains(again.Pending, "discussion:11") || slices.Contains(again.Addressed, "discussion:11") {
				t.Errorf("after a replayed nonce: pending %v addressed %v, want the edited discussion:11 still open", again.Pending, again.Addressed)
			}
			if again.Consumed[nonce] != 12 {
				t.Errorf("consumedReviewNonces = %v, want %s still consumed by comment 12", again.Consumed, nonce)
			}
			if got := again.Receipts["discussion:11"]; got.ReceiptCommentID == 14 || got.Revision == reviewRevision(edited) {
				t.Errorf("receipt record = %+v, want nothing taken from the replay", got)
			}
		})
	}
}

// A tmux-armed supervisor launches every worker into its session and never calls
// herdr-core, although one is on PATH and a Core socket is answering.
func TestBabysitCoreTmuxTargetNeverCallsCore(t *testing.T) {
	for _, workflow := range coreWorkflows {
		t.Run(workflow, func(t *testing.T) {
			w := newCoreWorkerWorld(t, ciRepairCell{"claude", false}, workflow)

			if out, code := w.babysitOnce(t, ciRepairSession); code != 0 {
				t.Fatalf("cenci babysit --once exit = %d; output:\n%s", code, out)
			}

			w.requireWindows(t, ciRepairPR+"-"+workflow)
			if _, err := os.Stat(w.coreLog); !os.IsNotExist(err) {
				calls := adapterLaunchCalls(t, w.coreLog)
				t.Errorf("herdr-core calls = %q (%v), want none", calls, err)
			}
		})
	}
}
