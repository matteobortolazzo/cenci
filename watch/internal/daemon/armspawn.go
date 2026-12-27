package daemon

// Ticket #1095: the real armSpawn seam -- reads the forwarded pane's tmux
// session and the request's host repo directory, then starts a detached host
// `cenci babysit` with cmd.Dir and --session/--dir set to the resolved values,
// gated by a mutex-guarded token-bucket spawn-rate bound.
//
// Ticket #1135: the request is bound to its sandbox launch. The pane's
// host-written launch options (@cenci-launch-id, @cenci-container,
// @cenci-runtime) are read in the same tmux call as its session, the pane's
// launch ID must equal the request's (constant-time), and the repo is resolved
// only from the container recorded on that pane (hostrepo.ResolveContainer),
// never by scanning every container. Live supervisors are then capped per repo
// and per host, counting the babysit state directory plus this daemon's own
// in-flight arms (armReservations).
//
// Ticket #2112: the resolved checkout is also held to the host enrollment
// (armResolveEnrolledRepo), because a sandbox can rewrite the `origin` the
// container resolution reads.
//
// Ticket #1682: a request with an empty pane is bound through the Active
// refine-run record carrying its launch ID (verifyBabysitLaunch, #1835) and its
// supervisor is started with `--backend herdr` and no tmux flag. Since #2111 that
// record must be a Herdr Core run, and for both arm kinds the child is handed the
// repository this daemon verified (ForwardedArm.ChildEnv) instead of looking one
// up.
//
// Ticket #1786: the reply is no longer a bare ack after the start. The daemon
// writes the requested supervision record (babysit.RequestForwarded) before it
// starts the child, waits for the child to confirm within armSpawnBudget and
// answers confirmed, duplicate, pending or refused with the record's generation;
// reapArmSpawn turns an early child exit into a refused record. A reply never
// claims more than the record shows: confirmed needs a live owner at this
// generation, and an unreadable, moved or stopped record is refused.
//
// Ticket #1888: the arming child takes the daemon's record over only when the
// record names it as the child the daemon started. Right after the start the
// daemon records that child's pid and start time (babysit.ForwardedSpawned, through
// armRecordChild), before the reaper and the wait, so another child of this daemon
// that resolves the same (repo, PR) cannot adopt the record and be answered
// confirmed for a supervisor the daemon did not start for the request.

import (
	"bytes"
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/babysit"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/hostrepo"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/selfexe"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
)

// armBucketBurst and armBucketRefill are hostArmSpawn's token-bucket
// tunables (plan Assumptions): a normal implement run arms once, so a
// burst of 5 is invisible to legitimate use, while capping a looping
// container to roughly 2 forever-living host supervisors per minute
// (armBucketRefill's one-token-per-30s refill rate).
//
// armRepoSupervisorCap and armHostSupervisorCap bound how many supervisors
// stay alive (#1135), which the rate alone does not: a new (repo, PR) is
// refused once its repo has 8 live supervisors or the host has 24. The
// dispatch default ConcurrencyCap is 3, so 8 per repo leaves more than twice
// that for dispatched and hand-armed PRs. The per-repo key is the repo the
// daemon verified against the bound container's `origin`, the host enrollment of
// its checkout and GitHub's spelling, and hands to the spawned child, which
// records it in State.Repo and looks nothing up (#2111),
// so an `upstream` remote or a `gh` default cannot move a supervisor to another
// repo's name. An enrolled checkout is held to its repository, and a repository
// enrolled elsewhere is refused (#2112); a container in an unenrolled checkout
// that rewrites its `origin` (the accepted gap in watch/docs/tmux.md) can still
// fill slots under another unenrolled repo's name and reach the shared host-wide
// cap. The caps bound resource use; they do not isolate one repo or container
// from another.
const (
	armBucketBurst       = 5
	armBucketRefill      = 30 * time.Second
	armRepoSupervisorCap = 8
	armHostSupervisorCap = 24
)

// armSpawnBudget bounds the whole of hostArmSpawn: the pane- and repo-resolution
// work it does before starting a process and then (#1786) the wait for the
// spawned supervisor to confirm. It is comfortably inside ipc.armResponseDeadline
// (5s) so a truthful-but-late reply -- a nack, or pending -- is never read by
// the client as "arm status unknown": the wait is bounded by whatever is left of
// this budget, not added to it.
const armSpawnBudget = 4 * time.Second

// armExecWaitDelay bounds how long cmd.Wait can block after a subprocess
// this file starts has already exited or been killed by armSpawnBudget's
// deadline, mirroring watch/internal/dispatch/mainsync.go's gitWaitDelay.
const armExecWaitDelay = 5 * time.Second

// armNow is hostArmSpawn's injectable clock seam for the token bucket and the
// arm reservations' expiry, so tests can advance time deterministically
// without a real sleep -- mirrors the package's existing
// closeGuard/killer/reaper/armSpawn seam style.
var armNow = time.Now

// armTokenBucket is a minimal mutex-guarded token bucket gating the whole
// hostArmSpawn path (#1095 Decisions: "gate the whole armSpawn path, not
// just the fork"). Its zero value is a full bucket on first use (last.IsZero()
// below), so neither newDaemon nor any test constructor needs to initialize
// it. It is reached only from the ipc.EventReceiver connection goroutine
// (see hostArmSpawn) and must never touch d.sessions/d.pending/d.attention
// or any d.loop-owned field.
type armTokenBucket struct {
	mu     sync.Mutex
	tokens float64
	last   time.Time
}

// take consumes one token if available, refilling at armBucketRefill's rate
// (one token per interval) since the last call, capped at armBucketBurst.
// Reports whether a token was available.
func (b *armTokenBucket) take() bool {
	b.mu.Lock()
	defer b.mu.Unlock()

	now := armNow()
	if b.last.IsZero() {
		b.tokens = armBucketBurst
	} else if elapsed := now.Sub(b.last); elapsed > 0 {
		b.tokens += elapsed.Seconds() / armBucketRefill.Seconds()
		if b.tokens > armBucketBurst {
			b.tokens = armBucketBurst
		}
	}
	b.last = now

	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// armReservationKey is one (repo, PR) an admitted arm is spawning, with the
// repo lower-cased like babysit.LiveCounts' keys.
type armReservationKey struct{ repo, pr string }

// armReservations holds the arms this daemon admitted whose supervisor is not
// yet visible in the babysit state directory (#1135): the direct child
// detaches the real supervisor and exits, so between the spawn and the child's
// first "arming" write nothing on disk counts it. Each reservation counts
// toward the caps (the repo cap also counts an unreadable state file named for
// the repo, #1985) until the state shows that (repo, PR) live or
// babysit.ArmingLivenessGrace passes -- the same bound after which an orphaned
// "arming" state stops counting. Its zero value holds no reservation. Like
// armTokenBucket it is mutex-guarded and never touches a d.loop-owned field. It is
// reached from the ipc.EventReceiver connection goroutine (hostArmSpawn) and, since
// #1850, from the recovery scan's goroutine, which admits each restart through admit
// (babysit.NewRecovery); the mutex is what makes the two callers safe together.
type armReservations struct {
	mu      sync.Mutex
	pending map[armReservationKey]*armReservation
}

// armReservation is one admitted arm's reservation: when it was made, and the
// repository spelling it was admitted for.
type armReservation struct {
	at   time.Time
	repo string
}

// admit decides whether an arm for (repo, pr) may spawn under the live
// supervisor caps. It reads armLiveSupervisors under the mutex, so concurrent
// arms see each other's reservations, and prunes reservations that expired or
// whose supervisor became live (counted once, on disk). A (repo, PR) that is
// live or reserved only under another letter case is refused with
// ReasonArmHostRepoNotFound (#2111): a state file and its .lock are named by the
// exact spelling, so each spelling would get its own supervisor, uncapped by the
// next rule. Otherwise a (repo, PR) that is already live or reserved is never
// refused: its supervisor's .lock refuses the duplicate with the clearer
// "supervisor already running". Any other arm is refused when the repo's count
// plus its reservations reaches armRepoSupervisorCap, or the host total plus
// every reservation reaches armHostSupervisorCap; an admitted arm is reserved.
// The repo's count is
// babysit.LiveCounts.RepoCount (#1985): its live supervisors plus every
// unreadable (for example refused) state file named for the repo, since such a
// file may be a live supervisor. The repo is passed as the request spelled it so
// RepoCount can match both that spelling and its lower-cased form.
//
// It returns either a non-empty nack reason (with the count error or
// babysit.ErrArmOtherSpelling for the host log and the recovery scan, when there is
// one) or a release func
// that drops this arm's own reservation -- the caller runs it at once when the
// spawn fails, so a failed arm never holds quota. A recovery restart (#1850) that is refused is reported
// pending with a fixed reason, whatever text a refusal carries.
func (r *armReservations) admit(repo, pr string) (release func(), reason string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	live, err := armLiveSupervisors("")
	if err != nil {
		return nil, ReasonArmSupervisorCountUnavailable, err
	}

	now := armNow()
	for k, res := range r.pending {
		if now.Sub(res.at) >= babysit.ArmingLivenessGrace || live.Live(k.repo, k.pr) {
			delete(r.pending, k)
		}
	}

	key := armReservationKey{strings.ToLower(repo), pr}
	held, reserved := r.pending[key]
	// Before the shortcut below: Live ignores letter case.
	if live.LiveOnlyUnderAnotherSpelling(repo, pr) || (reserved && held.repo != repo) {
		return nil, ReasonArmHostRepoNotFound, babysit.ErrArmOtherSpelling
	}
	if reserved || live.Live(key.repo, key.pr) {
		return func() {}, "", nil
	}

	pendingForRepo := 0
	for k := range r.pending {
		if k.repo == key.repo {
			pendingForRepo++
		}
	}
	if live.RepoCount(repo)+pendingForRepo >= armRepoSupervisorCap || live.Total+len(r.pending) >= armHostSupervisorCap {
		return nil, ReasonArmSupervisorCapReached, nil
	}

	if r.pending == nil {
		r.pending = map[armReservationKey]*armReservation{}
	}
	own := &armReservation{at: now, repo: repo}
	r.pending[key] = own
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		// Only this arm's own entry: a pruned-then-renewed key belongs to
		// another arm.
		if r.pending[key] == own {
			delete(r.pending, key)
		}
	}, "", nil
}

// armResolveContainerRepo is the injectable seam over
// hostrepo.ResolveContainer (#1135): the repo resolution from the one container
// a verified launch records -- the pane or Active refine-run record of a
// forwarded arm, stop or status request (#1835, #1682). No daemon path scans
// every container (hostrepo.Resolve).
// Tests substitute a scripted fake so the daemon suite never shells out to a
// real container runtime or git.
var armResolveContainerRepo = hostrepo.ResolveContainer

// armResolveEnrolledRepo is the repo resolution forwarded arm, stop and status
// requests share: armResolveContainerRepo, whose origin check a sandbox can
// satisfy by rewriting its own git config, then the host enrollment of the
// resolved checkout, which it cannot write (#2112). An enrolled checkout is held
// to its repository, and a repository enrolled elsewhere is refused from an
// unenrolled one. A checkout is enrolled for a request only when its own path is
// in an enrolled directory: a sandbox can link a path under its checkout into
// another's directory. All three refusals wrap hostrepo.ErrNoMatch. A config
// that leaves the placement unknown is any other error.
//
// On failure step is the fixed label of where it failed and dir is "". The error
// can name host paths and repositories: it never goes into a reply.
func armResolveEnrolledRepo(ctx context.Context, runtime, container, repo string) (dir, step string, err error) {
	dir, err = armResolveContainerRepo(ctx, runtime, container, repo)
	if err != nil {
		return "", "container resolution", err
	}
	placement, err := babysit.PlaceCheckout(dir)
	if err != nil {
		return "", "host enrollment", err
	}
	otherRepo := placement.Repo != "" && !strings.EqualFold(placement.Repo, repo)
	enrolledElsewhere := placement.Repo == "" && len(placement.DirsOf(repo)) > 0
	onlyLinked := placement.Repo != "" && !placement.PathEnrolled
	if otherRepo || enrolledElsewhere || onlyLinked {
		return "", "host enrollment", fmt.Errorf("the checkout is not enrolled for the requested repository: %w", hostrepo.ErrNoMatch)
	}
	return dir, "", nil
}

// armCanonicalRepo is the injectable seam over ghCanonicalRepo (#2111): the one
// `gh` call of a forwarded arm. Tests substitute an identity fake.
var armCanonicalRepo = ghCanonicalRepo

// armLiveSupervisors is the injectable seam over babysit.LiveSupervisors, the
// live-supervisor counts armReservations.admit caps against (#1135). Tests
// keep the real function over an isolated XDG_STATE_HOME, and replace it only
// to inject a count failure that does not depend on the runner's uid.
var armLiveSupervisors = babysit.LiveSupervisors

// errArmNotCanonicalRepo is the host-log detail of an arm refused because GitHub
// reports another name for the requested repository: other letter case, or renamed.
var errArmNotCanonicalRepo = errors.New("the requested repository is not spelled as GitHub reports it")

// armHostRepoFailureReason maps an armResolveEnrolledRepo or armCanonicalRepo
// error to its nack reason: a timeout ahead of the step-specific classes, and the
// probe-failed reason for everything unrecognized, an unreadable or ambiguous host
// enrollment included. The repo resolution is shared by
// the arm spawn and the babysit stop/status requests (#1390, #1835). ResolveContainer never returns
// ErrAmbiguous (only hostrepo.Resolve's every-container scan does, and no
// daemon path calls it); the mapping keeps that class for completeness.
func armHostRepoFailureReason(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return ReasonArmResolutionTimedOut
	case errors.Is(err, hostrepo.ErrNoMatch):
		return ReasonArmHostRepoNotFound
	case errors.Is(err, hostrepo.ErrAmbiguous):
		return ReasonArmHostRepoAmbiguous
	default:
		return ReasonArmHostRepoProbeFailed
	}
}

// armPaneInfo is one pane-identity read: the pane's session and the three
// launch options the sandbox launcher alone writes on its own pane (#1252).
// Any field may be empty (an untagged pane has no launch options).
type armPaneInfo struct {
	session   string
	launchID  string
	container string
	runtime   string
}

// armPaneIdentityFormat is the one `display-message -p` format the pane read
// uses: the session and the three launch options, tab-separated.
const armPaneIdentityFormat = "#{session_name}\t#{" + sandbox.PaneOptionLaunchID + "}\t#{" + sandbox.PaneOptionContainer + "}\t#{" + sandbox.PaneOptionRuntime + "}"

// errArmPaneGone is a pane read that came back empty: tmux's answer for a pane
// that does not exist (watch/docs/tmux.md). errArmPaneMalformed is an answer
// that is not exactly four tab-separated fields. Neither carries any part of
// the answer, so no option value (the pane's launch ID included) can reach a
// log through them.
var (
	errArmPaneGone      = errors.New("tmux pane not found")
	errArmPaneMalformed = errors.New("tmux pane identity is not four tab-separated fields")
)

// armPaneIdentity is the injectable seam over the bounded pane-identity read
// (#1135, replacing #1095's session-only armSessionForPane) on the request's
// own socket, or the daemon's ambient server when that is empty (#1431).
// Distinct from internal/babysit's currentTmuxSession, which resolves the
// *current* process's own $TMUX_PANE -- this seam reads an arbitrary
// caller-supplied pane ID crossing the container->host trust boundary.
var armPaneIdentity = defaultArmPaneIdentity

// armStartBabysit is the injectable seam over the detached `cenci babysit`
// child's process start, mirroring internal/babysit's startSupervisor seam
// shape exactly: it receives the fully-built *exec.Cmd (argv, Dir, Env,
// SysProcAttr all already set by hostArmSpawn) so tests can capture and
// assert on it without a real process ever starting.
var armStartBabysit = defaultArmStartBabysit

// armResolveSelfExe is the injectable seam over selfexe.Resolve (#1372): the
// binary hostArmSpawn starts as the detached `cenci babysit` child. It is not
// os.Executable, which names a deleted path once a plugin refresh removes the
// daemon's own cache directory.
var armResolveSelfExe = selfexe.Resolve

// armRecordChild is the injectable seam over recording the started child's pid and
// start time in the arm's record (#1888): hostArmSpawn calls it right after
// armStartBabysit succeeded and before the reaper and the confirmation wait, so the
// arming child can adopt only the record that names it. Tests inject a failure or
// play the child's confirmation after the real record.
var armRecordChild = babysit.ForwardedSpawned

// defaultArmPaneIdentity is armPaneIdentity's production implementation: one
// bounded `tmux display-message -t <pane> -p <armPaneIdentityFormat>`, parsed
// by parseArmPaneIdentity.
//
// A pane id like %5 repeats across tmux servers, so a non-empty socket (the
// arm request's own, already validated by handleArmRequest, #1431) reads the
// pane on that server through the hardened tmux.RunSocket -- `-S <socket>`,
// allowlisted env, inside ctx (armSpawnBudget). An empty socket keeps the bare
// execArmTmux call. Neither path trims stdout: an untagged pane's answer ends
// in empty fields that whitespace trimming would drop.
func defaultArmPaneIdentity(ctx context.Context, socket, pane string) (armPaneInfo, error) {
	args := []string{"display-message", "-t", pane, "-p", armPaneIdentityFormat}
	var stdout, stderr string
	var err error
	if socket == "" {
		stdout, stderr, err = execArmTmux(ctx, args...)
	} else {
		var outBuf, errBuf bytes.Buffer
		err = tmux.RunSocket(ctx, socket, &outBuf, &errBuf, args...)
		stdout, stderr = outBuf.String(), strings.TrimSpace(errBuf.String())
	}
	if err != nil {
		return armPaneInfo{}, fmt.Errorf("tmux display-message: %s: %w", stderr, err)
	}
	return parseArmPaneIdentity(stdout)
}

// parseArmPaneIdentity parses one pane-identity answer: exactly one trailing
// newline is stripped (never other whitespace), an empty answer is
// errArmPaneGone (tmux exits 0 with empty stdout for a pane that does not
// exist, watch/docs/tmux.md), and anything but exactly four tab-separated
// fields is errArmPaneMalformed -- fail closed, never shifted into the wrong
// field.
func parseArmPaneIdentity(out string) (armPaneInfo, error) {
	out = strings.TrimSuffix(out, "\n")
	if out == "" {
		return armPaneInfo{}, errArmPaneGone
	}
	fields := strings.Split(out, "\t")
	if len(fields) != 4 {
		return armPaneInfo{}, errArmPaneMalformed
	}
	return armPaneInfo{session: fields[0], launchID: fields[1], container: fields[2], runtime: fields[3]}, nil
}

// execArmTmux runs `tmux <args...>` bounded by ctx, with cmd.WaitDelay
// bounding a lingering grandchild, separate bounded stdout/stderr buffers,
// and cmd.Stdin = nil -- mirrors internal/babysit/tmux.go's execTmux
// bounded-subprocess convention (watch/AGENTS.md rule #5). stdout is returned
// as tmux wrote it (the pane-identity parser needs its empty trailing
// fields); stderr is trimmed.
//
// ctx.Err() is read here, before hostArmSpawn's own deferred cancel() fires,
// and joined into runErr when it explains the failure -- mirrors
// internal/babysit/gh.go's execGh / internal/dispatch/gh.go's
// execGhBoundedCtx (#886). A context.WithTimeout deadline firing mid-Run()
// kills the process but Cmd.Wait does NOT itself wrap ctx.Err() into the
// returned error (Go only does that automatically when the deadline had
// already expired before Start()), and a cmd.WaitDelay-triggered kill (a
// lingering grandchild holding the pipes open) similarly returns bare
// exec.ErrWaitDelay -- both are, operationally, "ctx's deadline is why this
// failed", so both get context.DeadlineExceeded joined in directly. This is
// what lets hostArmSpawn's existing errors.Is(err, context.DeadlineExceeded)
// classification branches actually fire on a real subprocess timeout,
// instead of always seeing the step-specific reason (#1095 review fix).
func execArmTmux(ctx context.Context, args ...string) (stdout, stderr string, err error) {
	cmd := exec.CommandContext(ctx, "tmux", args...)
	cmd.WaitDelay = armExecWaitDelay
	cmd.Stdin = nil
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	runErr := cmd.Run()
	if runErr != nil {
		if ctx.Err() == context.DeadlineExceeded {
			runErr = errors.Join(runErr, context.DeadlineExceeded)
		}
		if errors.Is(runErr, exec.ErrWaitDelay) {
			runErr = errors.Join(runErr, context.DeadlineExceeded)
		}
	}
	return outBuf.String(), strings.TrimSpace(errBuf.String()), runErr
}

// defaultArmStartBabysit is armStartBabysit's production implementation: a
// plain detached cmd.Start() -- the caller (hostArmSpawn) has already set
// argv/Dir/Env/SysProcAttr.
func defaultArmStartBabysit(cmd *exec.Cmd) error {
	return cmd.Start()
}

// armLaunchMatches reports whether the pane's recorded launch ID is well formed
// and equal to the request's, compared in constant time (#1135).
func armLaunchMatches(pane armPaneInfo, requestID string) bool {
	return sandbox.ValidLaunchID(pane.launchID) && subtle.ConstantTimeCompare([]byte(pane.launchID), []byte(requestID)) == 1
}

// paneBinding is bindPaneLaunch's verdict on a pane's launch binding. Its zero
// value is paneUnverified, so a binding nobody set fails closed.
type paneBinding int

const (
	// paneUnverified: the pane read was malformed, or the pane's launch ID is
	// missing, malformed or not the request's, or its container or runtime
	// option fails the sandbox validators.
	paneUnverified paneBinding = iota
	// paneBound: the pane carries the request's launch ID and a valid sandbox
	// container and runtime.
	paneBound
	// paneTimedOut: the pane read ran past the caller's ctx deadline.
	paneTimedOut
	// paneUnresolvable: the pane is gone, has no session, or the read failed
	// for any other reason.
	paneUnresolvable
)

// bindPaneLaunch is the one pane launch binding (#1135) the arm request and the
// forwarded babysit stop/status requests (#1835) share: one pane-identity read
// on socket (already sanitized by the caller), then the constant-time launch-ID
// match and the container and runtime validators. It returns the pane read (its
// session, container and runtime are meaningful only when bound), the verdict,
// and the read error, when there was one, for the caller's own host log. The
// error never carries a pane option value, the launch ID included.
//
// A read error classifies as a timeout ahead of a malformed read, and a
// malformed read ahead of every other failure (arm's precedence).
func bindPaneLaunch(ctx context.Context, socket, pane, launchID string) (armPaneInfo, paneBinding, error) {
	info, err := armPaneIdentity(ctx, socket, pane)
	if err == nil && info.session == "" {
		err = errArmPaneGone
	}
	if err != nil {
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			return armPaneInfo{}, paneTimedOut, err
		case errors.Is(err, errArmPaneMalformed):
			return armPaneInfo{}, paneUnverified, err
		}
		return armPaneInfo{}, paneUnresolvable, err
	}
	if !armLaunchMatches(info, launchID) || !sandbox.IsSandboxContainerName(info.container) || !sandbox.ValidLaunchRuntime(info.runtime) {
		return armPaneInfo{}, paneUnverified, nil
	}
	return info, paneBound, nil
}

// bindArmLaunch is hostArmSpawn's launch binding: the pane binding for a request
// with a pane, else the run record (#1682), whose info carries no session. It
// returns a non-empty nack reason on failure, with what to write to the host log.
func (d *Daemon) bindArmLaunch(ctx context.Context, req ipc.ArmRequest) (armPaneInfo, string, error) {
	if req.TmuxPane == "" {
		runtime, container, reason, step := d.verifyBabysitLaunch(ctx, babysitKindArm, ipc.BabysitStopRequest{Repo: req.Repo, LaunchID: req.LaunchID})
		switch reason {
		case "":
			return armPaneInfo{container: container, runtime: runtime}, "", nil
		case ReasonBabysitControlLaunchUnverified:
			reason = ReasonArmLaunchUnverified
		}
		return armPaneInfo{}, reason, errors.New(step)
	}
	pane, binding, err := bindPaneLaunch(ctx, req.TmuxSocket, req.TmuxPane, req.LaunchID)
	switch binding {
	case paneBound:
		return pane, "", nil
	case paneTimedOut:
		return armPaneInfo{}, ReasonArmResolutionTimedOut, err
	case paneUnresolvable:
		return armPaneInfo{}, ReasonArmPaneUnresolvable, err
	}
	return armPaneInfo{}, ReasonArmLaunchUnverified, err
}

// hostArmSpawn is the real armSpawn seam Ticket #1095 supplies, installed
// by daemon.Run as d.armSpawn = d.hostArmSpawn. It executes on the
// ipc.EventReceiver's connection goroutine, not d.loop -- the only daemon
// state it touches is d.armLimiter and d.armReservations (both mutex-guarded)
// and d.cfg (immutable after construction).
//
// Sequencing (#1095 Decisions, #1135):
//  1. The token-bucket take is the FIRST action, so an over-rate request never
//     burns a tmux read, an inspect, a git call or a fork/exec.
//  2. bindPaneLaunch: one pane-identity read (session plus launch options) on
//     the request's socket; a gone pane or empty session is
//     ReasonArmPaneUnresolvable.
//  3. Still in bindPaneLaunch: the pane's launch ID must be well formed and
//     equal req.LaunchID (constant-time), and its container and runtime must
//     pass the sandbox validators; every identity failure is the one
//     ReasonArmLaunchUnverified, so a caller learns nothing about which check
//     failed. A paneless request replaces steps 2 and 3 with the run record
//     lookup (bindArmLaunch, #1682).
//  4. The repo is resolved from that container alone (ResolveContainer), and
//     the resolved checkout's host enrollment must allow req.Repo
//     (armResolveEnrolledRepo, #2112), ahead of any gh call, reservation or
//     record.
//  5. GitHub must report req.Repo byte for byte (armCanonicalRepo, #2111): state is
//     keyed on the exact spelling and the child looks none up. A failed or slow
//     lookup, or any other answer, is refused with nothing written.
//  6. The live-supervisor caps admit and reserve the arm.
//  7. The requested supervision record is written (babysit.RequestForwarded,
//     #1786) BEFORE anything is started. An unreadable record is refused with no
//     process and the file untouched; a live confirmed owner is answered duplicate
//     and an arm already in flight pending, both spawning nothing.
//  8. selfexe resolution and the spawn; a failure refuses the record and releases
//     the reservation.
//  9. For a started process, the child's pid and start time are recorded in the
//     record (armRecordChild, #1888) before anything else can see the process
//     confirm; a failure is logged (logArmRecordChildFailure), never kills the
//     child and leaves a record no child can adopt.
//  10. The reaper is started (only for a started process) and the confirmation is
//     awaited on this goroutine within min(what is left of armSpawnBudget,
//     armConfirmWait): confirmed, pending (the record is left as it is, so the
//     arm stays in flight) or one of the refusals of armWaitReply. The wait never
//     runs on d.loop and holds only this connection's goroutine.
//
// A context.DeadlineExceeded-wrapped resolution failure classifies as
// ReasonArmResolutionTimedOut ahead of the step-specific reason. Neither the
// request's nor the pane's launch ID ever reaches a reply, a log line, the
// child's argv or its environment, and the record keeps only its fingerprint.
//
// Every reply past step 6 carries the record's generation. Only requests that took
// a token reach the always-on outcome line (logArmForwardedOutcome), so the log is
// bounded by armTokenBucket; the rate-limited and pre-record rejects stay
// verbose-only, being container-triggerable.
func (d *Daemon) hostArmSpawn(req ipc.ArmRequest) ipc.ArmResponse {
	if !d.armLimiter.take() {
		d.logArmSpawnReject(req, ReasonArmRateLimited, nil)
		return armRefused(ReasonArmRateLimited)
	}

	ctx, cancel := context.WithTimeout(context.Background(), armSpawnBudget)
	defer cancel()

	bound, reason, err := d.bindArmLaunch(ctx, req)
	if reason != "" {
		d.logArmSpawnReject(req, reason, err)
		return armRefused(reason)
	}

	dir, _, err := armResolveEnrolledRepo(ctx, bound.runtime, bound.container, req.Repo)
	if err != nil {
		reason := armHostRepoFailureReason(err)
		d.logArmSpawnReject(req, reason, err)
		return armRefused(reason)
	}

	// Ahead of admit, which holds a mutex the recovery scan shares.
	canonical, err := armCanonicalRepo(ctx, req.Repo)
	if err != nil {
		reason := armHostRepoFailureReason(err)
		d.logArmSpawnReject(req, reason, err)
		return armRefused(reason)
	}
	if canonical != req.Repo {
		d.logArmSpawnReject(req, ReasonArmHostRepoNotFound, errArmNotCanonicalRepo)
		return armRefused(ReasonArmHostRepoNotFound)
	}

	release, reason, err := d.armReservations.admit(req.Repo, req.PR)
	if reason != "" {
		if reason == ReasonArmSupervisorCountUnavailable {
			d.logArmSupervisorCountFailure(req, err)
		} else {
			d.logArmSpawnReject(req, reason, err)
		}
		return armRefused(reason)
	}

	// The record is written before anything is started (#1786), so the arm is
	// visible to status, and to a second delivery, from the first instant. Only a
	// fresh record may spawn: the key is the request's repo, already verified
	// against the bound container's origin and the host enrollment (#2112), which
	// the child is handed and uses (arm.ChildEnv, #2111).
	arm, err := babysit.RequestForwarded(req.Repo, req.PR, req.LaunchID)
	if err != nil {
		release()
		reason := ReasonArmRecordUnavailable
		if errors.Is(err, babysit.ErrSupervisionUnreadable) {
			reason = ReasonArmRecordUnreadable
		}
		d.logArmRecordFault(req, reason, err)
		return armRefused(reason)
	}
	switch arm.Verdict {
	case babysit.ForwardedDuplicate:
		release()
		return d.armReply(req, arm, ipc.ArmResponse{OK: true, Outcome: ipc.ArmOutcomeDuplicate}, "")
	case babysit.ForwardedInFlight:
		release()
		return d.armReply(req, arm, ipc.ArmResponse{Reason: ReasonArmInFlight, Outcome: ipc.ArmOutcomePending}, "")
	}

	exePath, err := armResolveSelfExe()
	if err != nil {
		release()
		d.refuseSpawnFailed(req, arm)
		d.logArmSpawnFailure(req, "", err)
		return withGeneration(armRefused(ReasonArmSpawnFailed), arm)
	}

	// The backend is always explicit: the child inherits the daemon's own
	// TMUX_PANE, which must not decide the target (#1682).
	args := []string{"babysit", req.PR, "--agent", req.Agent, "--interval", req.Interval.String()}
	if req.TmuxPane == "" {
		args = append(args, "--backend", refinerun.BackendHerdr, "--dir", dir)
	} else {
		args = append(args, "--backend", refinerun.BackendTmux, "--session", bound.session, "--dir", dir)
		// The supervisor records the server its session was found on (#1431).
		if req.TmuxSocket != "" {
			args = append(args, "--tmux-socket", req.TmuxSocket)
		}
	}
	cmd := exec.Command(exePath, args...)
	cmd.Dir = dir
	// The strip list (#1095, #1786) is internal/babysit's, shared with the supervisor
	// starts that package makes itself (#1934), so the two cannot drift.
	cmd.Env = append(babysit.ScrubSupervisorEnv(os.Environ()), arm.ChildEnv()...)
	cmd.Stdin = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	if err := armStartBabysit(cmd); err != nil {
		release()
		d.refuseSpawnFailed(req, arm)
		d.logArmSpawnFailure(req, exePath, err)
		return withGeneration(armRefused(ReasonArmSpawnFailed), arm)
	}

	// The reaper exists only for a process that was started (cmd.Process is set
	// by a real Start): a test fake that starts nothing has nothing to reap and
	// nothing to watch, as defaultAwaitConfirmation in internal/babysit does. The
	// same guard records the child (#1888), before the reaper and the wait, so the
	// arming child finds its own pid and start time in the record it adopts. A
	// failure is logged, never kills the child and leaves the record child-less:
	// nothing can adopt it, the wait ends pending or refused, and the reaper refuses
	// it as not adopted once the child exits. exited closes after the reaper's
	// refusal write, so the final poll of the wait below sees any refusal.
	var exited <-chan struct{}
	if cmd.Process != nil {
		if err := armRecordChild(arm, cmd.Process.Pid); err != nil {
			d.logArmRecordChildFailure(req, arm, err)
		}
		done := make(chan struct{})
		exited = done
		go d.reapArmSpawn(cmd, arm, done)
	}

	// The wait is bounded by what is left of armSpawnBudget (ctx) and by
	// armConfirmWait, whichever ends first, and runs on this connection goroutine
	// only. Whatever it finds, the daemon never writes the record from here: the
	// reaper is the one writer of the exit refusal.
	waitCtx, cancelWait := context.WithTimeout(ctx, armConfirmWait)
	defer cancelWait()
	result, stored := babysit.AwaitForwarded(waitCtx, arm, exited)
	return d.armReply(req, arm, armWaitReply(result, stored), stored)
}

// armConfirmWait bounds how long hostArmSpawn waits for the spawned supervisor to
// confirm. Its default is the whole armSpawnBudget, and the wait is cut by what
// is left of it (the budget also paid for the pane read, the repo resolution and
// the record write), so the reply always lands inside ipc.armResponseDeadline.
// Tests shorten it.
var armConfirmWait = armSpawnBudget

// armWaitReply maps what babysit.AwaitForwarded found onto the reply, without the
// generation (armReply adds it). Only a confirmed record with a live owner is
// ok; a wait that ended with the record still requested or pending is pending,
// and every record anomaly is a refusal with its own fixed reason -- an
// unreadable or vanished record, another generation, a stopped supervision (even
// one that had confirmed) and an owner that is gone are never answered confirmed.
// An unknown wait value fails closed as refused.
//
// A refusal the record stores is relayed only when it is one the daemon itself
// writes (the reaper's, the spawn failure's); any other stored text, which a
// future host writer could fill with detail, is answered ReasonArmChildExited, so
// no record text ever reaches a sandbox.
func armWaitReply(result babysit.ForwardedWait, stored string) ipc.ArmResponse {
	switch result {
	case babysit.ForwardedConfirmed:
		return ipc.ArmResponse{OK: true, Outcome: ipc.ArmOutcomeConfirmed}
	case babysit.ForwardedPending:
		return ipc.ArmResponse{Reason: ReasonArmUnconfirmed, Outcome: ipc.ArmOutcomePending}
	case babysit.ForwardedRefused:
		switch stored {
		case ReasonArmNotAdopted, ReasonArmChildExited, ReasonArmSpawnFailed:
			return armRefused(stored)
		}
		return armRefused(ReasonArmChildExited)
	case babysit.ForwardedUnreadable:
		return armRefused(ReasonArmRecordUnreadable)
	case babysit.ForwardedMoved:
		return armRefused(ReasonArmRecordMoved)
	case babysit.ForwardedStopped:
		return armRefused(ReasonArmSupervisionStopped)
	case babysit.ForwardedOwnerNotLive:
		return armRefused(ReasonArmOwnerNotLive)
	}
	return armRefused(ReasonArmRecordUnavailable)
}

// withGeneration is resp tied to the supervision record arm names.
func withGeneration(resp ipc.ArmResponse, arm babysit.ForwardedArm) ipc.ArmResponse {
	resp.Generation = arm.Generation
	return resp
}

// armReply finishes a reply that is tied to arm's record: it adds the generation
// and writes the one always-on outcome line (logArmForwardedOutcome). stored is the
// refusal text the record held when the wait found it refused, "" otherwise; it
// reaches the log line only.
func (d *Daemon) armReply(req ipc.ArmRequest, arm babysit.ForwardedArm, resp ipc.ArmResponse, stored string) ipc.ArmResponse {
	resp = withGeneration(resp, arm)
	d.logArmForwardedOutcome(req, resp, stored)
	return resp
}

// refuseSpawnFailed marks arm's record refused after the daemon failed to start
// its child, so the record never reads as an arm in flight until its grace
// expires. A record that cannot be refused (it moved on, or is unreadable now) is
// left as it is and said so, bounded like logArmSpawnFailure.
func (d *Daemon) refuseSpawnFailed(req ipc.ArmRequest, arm babysit.ForwardedArm) {
	if err := babysit.RefuseForwarded(arm, ReasonArmSpawnFailed); err != nil {
		log.Printf("arm: could not refuse the supervision record after a failed spawn pr=%q repo=%q generation=%d: %v", req.PR, req.Repo, arm.Generation, err)
	}
}

// reapArmSpawn waits for a successfully-started spawned babysit supervisor, logs
// a non-zero exit under cfg.Verbose, and then makes the one write of the exit
// refusal (#1786): babysit.RefuseForwardedOnExit refuses the arm's own generation
// when the record shows nothing took it over (ReasonArmNotAdopted) or the child
// that did is gone unconfirmed (ReasonArmChildExited), and leaves every other
// record -- a confirmed one above all -- as it is. The order is load-bearing: Wait,
// then the refusal, then close(exited), so the wait's last poll sees the refusal.
// It never blocks hostArmSpawn's reply and touches no daemon state besides d.cfg.
//
// The refusal line, and the one line that says the refusal could not be written
// (the record may then read in flight until its arming grace ends, and the daemon may
// have answered pending), are always-on and bounded: a child is started only for a
// request that took a token and wrote a fresh record, so there is at most one
// line per admitted request. The error is the babysit package's own path-free one.
func (d *Daemon) reapArmSpawn(cmd *exec.Cmd, arm babysit.ForwardedArm, exited chan<- struct{}) {
	if err := cmd.Wait(); err != nil && d.cfg.Verbose {
		log.Printf("arm: spawned babysit supervisor (%v) exited: %v", cmd.Args, err)
	}
	refused, err := babysit.RefuseForwardedOnExit(arm, ReasonArmNotAdopted, ReasonArmChildExited)
	switch {
	case err != nil:
		log.Printf("arm: could not refuse the supervision record after the spawned process exited pr=%q repo=%q generation=%d: %v; the record may read in flight until its arming grace ends", arm.PR, arm.Repo, arm.Generation, err)
	case refused:
		log.Printf("arm: refused the supervision record after the spawned process exited unconfirmed pr=%q repo=%q generation=%d", arm.PR, arm.Repo, arm.Generation)
	}
	close(exited)
}

// logArmForwardedOutcome writes the always-on host log line for a forwarded arm
// that has a supervision record: its outcome (confirmed, duplicate, pending or
// refused), the PR, the repo, the record generation and the fixed reason. It is
// the operator's trace beside the `supervision` status key. It ignores
// cfg.Verbose and is bounded the way logArmSpawnFailure is: it is reached only by
// a request that took a token from armTokenBucket, one line per request, while
// the rate-limited and pre-record rejects, which a container can trigger freely,
// stay verbose-only. Like every arm log line it names the PR and repo, never the
// launch ID (the record's fingerprint stays out of it too).
//
// stored is the refusal text the record held when it differs from the reply's
// reason: the reply never relays a text the daemon did not write itself, so the
// line is where an operator reads the real one. It is host-written and path-free by
// the record's own rules, and is still stripped of control characters and cut to
// armLogTextMax bytes before it is logged, as one more field on the same line.
func (d *Daemon) logArmForwardedOutcome(req ipc.ArmRequest, resp ipc.ArmResponse, stored string) {
	detail := ""
	if stored != "" && stored != resp.Reason {
		detail = fmt.Sprintf(" stored=%q", armLogText(stored))
	}
	log.Printf("arm: forwarded arm outcome=%s pr=%q repo=%q generation=%d reason=%q%s", resp.Outcome, req.PR, req.Repo, resp.Generation, resp.Reason, detail)
}

// armLogTextMax caps a stored record text in a log line.
const armLogTextMax = 256

// armLogText is s without control characters, cut to armLogTextMax bytes on a rune
// boundary.
func armLogText(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	if len(s) <= armLogTextMax {
		return s
	}
	cut := armLogTextMax
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// logArmRecordFault writes the always-on host log line for a supervision record
// that could not be written or read before anything was started: usually a host
// fault (a misplaced or untrusted babysit state directory, or a record the daemon
// must not rewrite) that refuses every arm of the key until fixed. A container can
// also reach it: handleArmRequest accepts any positive PR number, one at or above
// the record's cap (a billion) included, and the record store refuses that key. It
// is bounded by armTokenBucket like logArmSpawnFailure either way, being reached
// only by a request that took a token; err is the package's own path-free error,
// and the reply carries only the fixed reason.
func (d *Daemon) logArmRecordFault(req ipc.ArmRequest, reason string, err error) {
	log.Printf("arm: supervision record refused the arm pr=%q repo=%q: %s: %v", req.PR, req.Repo, reason, err)
}

// logArmRecordChildFailure writes the always-on host log line for a started child
// that could not be recorded in the arm's record (#1888). The child is left running
// and nothing can adopt the child-less record, so the arm ends pending or refused;
// this line is the only place the cause is named. It claims only that the started
// child cannot adopt the record: the record may meanwhile have been stopped,
// refused or moved on, so the line promises no later refusal. It is bounded to one
// line per admitted request by armTokenBucket, names the PR, repo and generation
// and never the launch ID, and err is the babysit package's own path-free error.
func (d *Daemon) logArmRecordChildFailure(req ipc.ArmRequest, arm babysit.ForwardedArm, err error) {
	log.Printf("arm: could not record the started babysit child pr=%q repo=%q generation=%d: %v; the record cannot be adopted by the started child", req.PR, req.Repo, arm.Generation, err)
}

// logArmSpawnFailure writes the always-on host log line for a spawn failure
// (#1372): a selfexe resolution failure (exePath empty) or a start failure of
// the resolved exePath. Unlike logArmSpawnReject it ignores cfg.Verbose, so a
// normal daemon leaves a trace of why every arm request is nacked; it is
// bounded to one line per admitted request by armTokenBucket. The nack reason
// stays the bare ReasonArmSpawnFailed -- path and error only reach this log.
// Like every arm log line it names the PR and repo, never the launch ID.
func (d *Daemon) logArmSpawnFailure(req ipc.ArmRequest, exePath string, err error) {
	const hint = "restart the daemon with `systemctl --user restart cenci-watch.service` or `cenci daemon restart`"
	if exePath != "" {
		log.Printf("arm: failed to spawn host babysit supervisor pr=%q repo=%q exe=%q: %v (%s)", req.PR, req.Repo, exePath, err, hint)
		return
	}
	log.Printf("arm: failed to spawn host babysit supervisor pr=%q repo=%q: %v (%s)", req.PR, req.Repo, err, hint)
}

// logArmSupervisorCountFailure writes the always-on host log line for a
// live-supervisor count failure (ReasonArmSupervisorCountUnavailable). It is a
// host fault -- an unreadable or misplaced babysit state directory -- that nacks
// every arm until fixed and that no container can trigger, so like
// logArmSpawnFailure it ignores cfg.Verbose and is bounded to one line per
// admitted request by armTokenBucket. The nack reason stays the bare constant;
// the wrapped state-directory error only reaches this log. Like every arm log
// line it names the PR and repo, never the launch ID.
func (d *Daemon) logArmSupervisorCountFailure(req ipc.ArmRequest, err error) {
	log.Printf("arm: cannot count live babysit supervisors pr=%q repo=%q: %v", req.PR, req.Repo, err)
}

// logArmSpawnReject logs a hostArmSpawn reject branch under cfg.Verbose
// (watch/docs/hook-events.md rule 2). The nack reason returned to the
// client carries no host detail (arm.go's Reason* constants); err, when
// non-nil, is only ever written to this host-side log, and no error on the arm
// path carries a launch ID (the pane-read sentinels carry no option value).
// Spawn failures (resolver and start errors), live-supervisor count failures,
// supervision record faults, a started child that could not be recorded and every
// outcome of an admitted arm are not logged here: logArmSpawnFailure,
// logArmSupervisorCountFailure, logArmRecordFault, logArmRecordChildFailure and
// logArmForwardedOutcome log them always, being host faults or replies of a
// request that took a token, rather than container-triggerable rejections.
func (d *Daemon) logArmSpawnReject(req ipc.ArmRequest, reason string, err error) {
	if !d.cfg.Verbose {
		return
	}
	if err != nil {
		log.Printf("arm: hostArmSpawn rejected pr=%q repo=%q: %s: %v", req.PR, req.Repo, reason, err)
		return
	}
	log.Printf("arm: hostArmSpawn rejected pr=%q repo=%q: %s", req.PR, req.Repo, reason)
}
