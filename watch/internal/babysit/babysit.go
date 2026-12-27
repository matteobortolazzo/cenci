package babysit

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/localmode"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/selfexe"
)

const fixCap = 3

type Options struct {
	PR, Agent, StateDir string
	Interval            time.Duration
	Once                bool
	// Session, when set, is the tmux session babysit's launch() calls
	// target explicitly (#975) -- flag precedence over the arm-time local
	// tmux resolution, mirroring run.Opts.Session's own "flag > current
	// tmux session" precedence. The arming parent threads this onto the
	// detached supervisor child's argv (`cenci babysit ... --session
	// <name>`); the daemon-spawned path (#977) will set it directly.
	Session string
	// Dir, when set, is the working directory babysit's launch() calls
	// start their windows in (#975), mirroring run.Opts.Dir.
	Dir string
	// TmuxSocket, when set, is the tmux server socket the recorded Session
	// lives on (#1431): the `--tmux-socket` flag, which the arming parent and
	// the daemon-spawned path thread onto the detached supervisor's argv.
	TmuxSocket string
	// Backend (#1682) is the `--backend` flag: refinerun.BackendTmux,
	// refinerun.BackendHerdr, or "" for the arm rule (resolveLaunchTarget).
	Backend string
	// CoreEndpoint is a Core socket already recorded for this supervisor, reused
	// instead of resolving one. It is never a flag.
	CoreEndpoint string
	// JSON asks the CLI for the structured arm result (#1739); Run and Arm ignore
	// it.
	JSON bool
}

type prFile struct {
	Path string `json:"path"`
}

// closingIssue is one issue a PR closes on merge. ID is its immutable node ID,
// which tells it apart from a same-numbered issue of another repository. A PR
// can close an issue of another repository, so Number names a local issue only
// after classifyClosingIssue has compared URL with the PR's own url (#2039).
type closingIssue struct {
	ID     string `json:"id"`
	Number int    `json:"number"`
	URL    string `json:"url"`
}

// issueRepo is where a closing reference points, judged against the PR that
// carries it (#2039). The zero value is issueRepoUnknown, so a case nobody
// decided fails closed.
type issueRepo int

const (
	issueRepoUnknown issueRepo = iota
	issueRepoSame
	issueRepoOther
)

// classifyClosingIssue reports whether issue is in the repository of the PR at
// prURL: the url `gh pr view` returned in the same response, never
// State.Repo, which keeps the old name after a rename. The PR url must be
// /<owner>/<repo>/pull/<n> and the issue url /<owner>/<repo>/issues/<Number>,
// each with a host, else the answer is unknown. Host, owner and repository are
// compared case-insensitively.
func classifyClosingIssue(prURL string, issue closingIssue) issueRepo {
	prRepo, prNum, prOK := repoItemURL(prURL, "pull")
	refRepo, refNum, refOK := repoItemURL(issue.URL, "issues")
	switch {
	case !prOK || !refOK || prNum < 1 || refNum != issue.Number || refNum < 1:
		return issueRepoUnknown
	case strings.EqualFold(prRepo, refRepo):
		return issueRepoSame
	default:
		return issueRepoOther
	}
}

// repoItemURL splits a `<scheme>://<host>/<owner>/<repo>/<kind>/<n>` url into
// its "<host>/<owner>/<repo>" and n. n must be written canonically (no sign or
// leading zero).
func repoItemURL(rawURL, kind string) (repo string, n int, ok bool) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return "", 0, false
	}
	parts := strings.Split(u.Path, "/")
	if len(parts) != 5 || parts[0] != "" || parts[1] == "" || parts[2] == "" || parts[3] != kind {
		return "", 0, false
	}
	n, err = strconv.Atoi(parts[4])
	if err != nil || strconv.Itoa(n) != parts[4] {
		return "", 0, false
	}
	return u.Host + "/" + parts[1] + "/" + parts[2], n, true
}

// splitClosingIssues returns the numbers of pr's closing references by
// classifyClosingIssue's answer, each in the order the PR lists them.
func splitClosingIssues(pr prView) (same, other, unknown []int) {
	for _, i := range pr.ClosingIssuesReferences {
		switch classifyClosingIssue(pr.URL, i) {
		case issueRepoSame:
			same = append(same, i.Number)
		case issueRepoOther:
			other = append(other, i.Number)
		default:
			unknown = append(unknown, i.Number)
		}
	}
	return same, other, unknown
}

type prView struct {
	Number                  int            `json:"number"`
	Title                   string         `json:"title"`
	State                   string         `json:"state"`
	HeadRefName             string         `json:"headRefName"`
	HeadRefOID              string         `json:"headRefOid"`
	BaseRefName             string         `json:"baseRefName"`
	URL                     string         `json:"url"`
	MergedAt                *time.Time     `json:"mergedAt"`
	ClosingIssuesReferences []closingIssue `json:"closingIssuesReferences"`
	Mergeable               string         `json:"mergeable"`
	MergeStateStatus        string         `json:"mergeStateStatus"`
	IsDraft                 bool           `json:"isDraft"`
	ChangedFiles            int            `json:"changedFiles"`
	Additions               int            `json:"additions"`
	Deletions               int            `json:"deletions"`
	Files                   []prFile       `json:"files"`
	// IsCrossRepository (#870) is a pointer so an absent field is told apart
	// from an explicit false.
	IsCrossRepository *bool `json:"isCrossRepository"`
	// BaseRefOID (#1475) is the base branch's tip commit: with HeadRefOID it is the
	// (head, base) pair the branch update is attempted once per.
	BaseRefOID string `json:"baseRefOid"`
}

// prViewFields is the --json field set every `gh pr view` call in this
// package requests -- shared by tick's own fetch and merge.go's post-merge
// verification refetch so both decode the identical prView shape. It ends with
// isCrossRepository (#870) and baseRefOid (#1475); internal/dispatch's
// chainPRViewFields test mirror must stay byte-identical.
const prViewFields = "number,title,state,headRefName,headRefOid,mergedAt,closingIssuesReferences,url,baseRefName,mergeable,mergeStateStatus,isDraft,changedFiles,additions,deletions,files,isCrossRepository,baseRefOid"

// normalizeIssues returns issues sorted ascending and de-duplicated as a new,
// non-nil slice (an empty set marshals as [] rather than null, per
// watch/docs/go-gotchas.md), leaving the caller's slice untouched.
func normalizeIssues(issues []int) []int {
	out := make([]int, len(issues))
	copy(out, issues)
	slices.Sort(out)
	return slices.Compact(out)
}

// pinGrantIfAbsent records pr's closing issues of its own repository and its
// base ref as s.AutomergePin (#870) unless a pin already exists: an existing pin
// is never overwritten, so a PR that changes its own grant inputs while
// supervised is compared against what babysit first saw. Another repository's
// issue, or an unknown one, is left out (#2039), so a later swap to the
// same-numbered local issue reads as a change. Only arm and tick call it.
func pinGrantIfAbsent(s *State, pr prView) {
	if s.AutomergePin != nil {
		return
	}
	issues, _, _ := splitClosingIssues(pr)
	s.AutomergePin = &automergePin{
		ClosingIssues: normalizeIssues(issues),
		BaseRef:       pr.BaseRefName,
		PinnedAt:      time.Now().UTC(),
	}
}

// prConflicting is the pure, fail-safe OR predicate #995's escalation branch
// gates on: MergeStateStatus == "DIRTY" is authoritative on its own,
// regardless of Mergeable; Mergeable == "CONFLICTING" only falls back to
// conflicting when MergeStateStatus is empty or "UNKNOWN" -- a narrow
// fail-safe, per watch/AGENTS.md's rule against broadening a match-miss into
// a silent catch-all. Any other non-empty, recognized MergeStateStatus (e.g.
// "BLOCKED", "BEHIND") is authoritative and NOT conflicting, even paired with
// Mergeable == "CONFLICTING".
func prConflicting(pr prView) bool {
	if pr.MergeStateStatus == "DIRTY" {
		return true
	}
	if pr.Mergeable == "CONFLICTING" && (pr.MergeStateStatus == "" || pr.MergeStateStatus == "UNKNOWN") {
		return true
	}
	return false
}

func prConflictCleared(pr prView) bool {
	if prConflicting(pr) {
		return false
	}
	switch pr.MergeStateStatus {
	case "CLEAN", "UNSTABLE", "HAS_HOOKS", "BLOCKED", "BEHIND", "DRAFT":
		return true
	case "":
		return pr.Mergeable == "MERGEABLE"
	default:
		return false
	}
}

type check struct{ Bucket, Name, State string }
type comment struct {
	ID        int64  `json:"id"`
	Body      string `json:"body"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
	User      struct{ Login string }
}

type review struct {
	ID          int64  `json:"id"`
	State       string `json:"state"`
	SubmittedAt string `json:"submitted_at"`
	User        struct{ Login string }
}

// maxReviewLaunchKeys bounds the discussion keys (each carried with its
// revision on the tmux command line) one babysit-review launch takes (#1472
// Q&A 5). The rest stay pending and unlaunched and go out on a later tick with
// no live writer: a safe deferred launch, not a retry policy.
const maxReviewLaunchKeys = 40

// deriveLegacyCIPause marks a state file written before CIRepairPaused and
// CICapNotified existed as an already-notified CI-paused episode (#1456). Only
// a successful CI cap attention launch produced such a file: needs-input, the
// budget used up, and no ConflictNotifiedSHA (a merge-repair cap sets that
// marker, so it never reads as a sent CI notification). It runs once per Run
// load, before the startup status write overwrites needs-input, and only when
// neither marker is present, so it can never undo a new-format state.
func deriveLegacyCIPause(s *State) {
	if s.CIRepairPaused || s.CICapNotified {
		return
	}
	if s.Status == "needs-input" && s.FixAttempts >= fixCap && s.ConflictNotifiedSHA == "" {
		s.CIRepairPaused = true
		s.CICapNotified = true
	}
}

// resolveSupervisorExe is the injectable seam over selfexe.Resolve (#1934): the binary
// a recovery start runs as the supervisor. It is not os.Args[0], which names a deleted
// path once a plugin refresh removes the daemon's own cache directory, so recoverStale
// resolves it before it claims, admits or records anything and hands it to startClaimed.
var resolveSupervisorExe = selfexe.Resolve

// supervisorEnvStripKeys are the environment variables a supervisor child must never
// inherit, shared by every spawn (the host arm, a re-arm and a recovery start in runWith,
// and the daemon's forwarded-arm spawn through ScrubSupervisorEnv) so the lists cannot
// drift (#1095 auto-adopted answer #8): CENCI_SANDBOX would make babysit.Run re-forward to
// the daemon again (an arm->spawn->arm loop), and CENCI_BABYSIT_SUPERVISOR would make the
// child run its tick loop in the foreground instead of detaching.
//
// #1786 adds the names the child could otherwise read. The launch ID names
// (CENCI_LAUNCH_ID, CENCI_RUN_LAUNCH_ID) are bearer values that must never reach the
// child, where they would pick its origin from the spawner's own launch rather than the
// request's recorded fingerprint. The supervisor handoff names (CENCI_BABYSIT_GENERATION,
// CENCI_BABYSIT_REPO) would let a spawner started from an environment that carries them
// hand the child a record to confirm: each spawn appends its own handoff (or none)
// after the scrub, so nothing inherited may skip either step. The daemon's two
// arming-child names (#2023, #2111) are for that one child: the daemon appends its
// own values after the scrub. #1934 applies this to every spawn: a daemon
// autostarted by a hook can carry another launch's ID.
var supervisorEnvStripKeys = []string{
	"CENCI_SANDBOX", "CENCI_BABYSIT_SUPERVISOR",
	sandbox.LaunchIDEnvName, sandbox.RunLaunchIDEnvName,
	envGeneration, envRepo, envArmGeneration, envArmRepo,
}

// ScrubSupervisorEnv returns env (an os.Environ()-shaped slice) with every key in
// supervisorEnvStripKeys removed. It never changes env.
func ScrubSupervisorEnv(env []string) []string {
	scrubbed := make([]string, 0, len(env))
	for _, kv := range env {
		if !slices.ContainsFunc(supervisorEnvStripKeys, func(key string) bool { return strings.HasPrefix(kv, key+"=") }) {
			scrubbed = append(scrubbed, kv)
		}
	}
	return scrubbed
}

func defaultStartSupervisor(cmd *exec.Cmd) error {
	return cmd.Start()
}

// The five outcomes of one arm (#1739) and where it ran. Four of them are what the
// daemon says on the wire, so they alias the ipc constants (#1786); unknown is the
// client's own conclusion when no usable reply arrived and is never on the wire.
const (
	OutcomeConfirmed = ipc.ArmOutcomeConfirmed
	OutcomeDuplicate = ipc.ArmOutcomeDuplicate
	OutcomePending   = ipc.ArmOutcomePending
	OutcomeUnknown   = "unknown"
	OutcomeRefused   = ipc.ArmOutcomeRefused

	WhereHost      = "host"
	WhereForwarded = "forwarded"
)

// ArmResult is what Arm reports (#1739). Generation is the supervision record's
// launch generation: the host's own for a host arm, the daemon's reported one for a
// forwarded arm (0 when it reported none: an old daemon, a refusal before any record
// was written, or no reply at all); Reason is
// empty for confirmed and duplicate. ownerPID and logPath feed the human line;
// recovery marks a recovery start (#1848), whose failed arm leaves its record
// claimable instead of refused.
type ArmResult struct {
	Outcome    string `json:"outcome"`
	PR         int    `json:"pr"`
	Repo       string `json:"repo"`
	Generation int64  `json:"generation"`
	Where      string `json:"where"`
	Reason     string `json:"reason"`

	ownerPID int
	logPath  string
	recovery bool
	// spawned is set once the supervisor process was started (#1934): a recovery whose
	// start failed before that point used none of its attempt, one that failed after
	// it may have a child running or crash-looping and keeps it.
	spawned bool
}

// Env names the arming parent hands the detached supervisor so it can confirm its
// record before any gh call (#1739).
const (
	envGeneration = "CENCI_BABYSIT_GENERATION"
	envRepo       = "CENCI_BABYSIT_REPO"
)

// The two names the daemon sets for the arming child of a forwarded arm
// (ForwardedArm.ChildEnv, read by takeForwardedArmEnv): the record's generation,
// which marks the child (#2023), and the repository the daemon verified, which the
// marked child uses without looking one up (#2111).
const (
	envArmGeneration = "CENCI_BABYSIT_ARM_GENERATION"
	envArmRepo       = "CENCI_BABYSIT_ARM_REPO"
)

// Fixed, path-free reasons: they are stored in the record and may reach a sandbox.
const (
	reasonArmInFlight   = "another arm of this PR is in flight"
	reasonChildExited   = "the supervisor process exited before it confirmed ownership; see the supervisor log"
	reasonUnconfirmed   = "the supervisor has not confirmed ownership yet"
	reasonRecordUnknown = "the supervision record could not be read"
	reasonOwnerNotLive  = "the supervisor recorded as owner is not running"

	reasonStoppedBeforeConfirm = "the arm was stopped before the supervisor confirmed"
	reasonBadArmMarker         = "the forwarded arm's generation marker is invalid"
	reasonBadArmRepo           = "the forwarded arm names no valid repository; restart the host daemon with `cenci daemon restart`"
	reasonNotStarted           = "the supervisor process could not be started"
	reasonStateRefused         = "the supervisor state could not be used"
	reasonLockUncleared        = "the stale supervisor lock could not be cleared"

	reasonRecoveryHostOnly = "a recovery start runs on the host, outside a supervisor, and not with --once"
	reasonClaimMovedOn     = "the recovery claim is no longer the requested record"
)

// waitResult is awaitConfirmation's verdict on one arm's bounded wait.
type waitResult int

const (
	// waitConfirmed: the record shows a live owner (pid alive, start time matching)
	// or is already stopped (settleArm tells an owner's own stop from an earlier one).
	waitConfirmed waitResult = iota + 1
	// waitChildExited: the child exited and the record never showed it as owner.
	waitChildExited
	// waitTimeout: supervisionConfirmWait elapsed with the record unconfirmed.
	waitTimeout
	// waitUnknown: the record could not be read, or moved to another generation.
	waitUnknown
)

// supervisionConfirmWait bounds the parent's wait for the child's confirmation. For
// an arm forwarded from a sandbox the parent is the daemon's arming child (#1786),
// and the daemon answers from the same record inside its own 4s armSpawnBudget, the
// reply deadline being 5s. The two waits are not ordered: this one starts only after
// the child's stale-lock check, gh pr view, state save and exec, while the daemon's
// budget started at the spawn. The daemon may therefore answer pending
// before this wait marks the record pending, and a confirmation after either one is
// still taken for the same generation.
// supervisionPoll is the lock-free poll period (also AwaitForwarded's).
var (
	supervisionConfirmWait = 3 * time.Second
	supervisionPoll        = 25 * time.Millisecond
)

// adoptionChildWait bounds the arming child's re-read of its parent's record while
// the daemon has not yet recorded the child it started (#1888). The daemon writes
// that child within milliseconds of starting it, but the child looks up no
// repository first (#2111), so its first read can come before that write; the
// re-read, every supervisionPoll, covers the race. It stays well under
// supervisionConfirmWait and the daemon's 4s armSpawnBudget, so an adoption that
// lands late still fits the daemon's own wait for the confirmation. A record that
// names another child, or a parent that is not the daemon, is never waited on.
const adoptionChildWait = time.Second

// defaultAwaitConfirmation polls the record lock-free until the child confirms it,
// the child exits (watched through cmd.Wait when cmd.Process is set), the record
// cannot be read or the wait is up.
func defaultAwaitConfirmation(sup *supervisionStore, repo, pr string, gen int64, cmd *exec.Cmd) waitResult {
	var exited chan struct{}
	if cmd != nil && cmd.Process != nil {
		exited = make(chan struct{})
		go func() {
			_ = cmd.Wait()
			close(exited)
		}()
	}
	poll := func() (waitResult, bool) {
		rec, exists, err := sup.read(repo, pr)
		switch {
		case errors.Is(err, errSupervisionBusy):
			return 0, false
		case err != nil || !exists || rec.Generation != gen:
			return waitUnknown, true
		case rec.State == supStopped || liveOwner(rec):
			return waitConfirmed, true
		}
		return 0, false
	}
	deadline := time.NewTimer(supervisionConfirmWait)
	defer deadline.Stop()
	ticker := time.NewTicker(supervisionPoll)
	defer ticker.Stop()
	for {
		if w, done := poll(); done {
			return w
		}
		select {
		case <-exited:
			if w, done := poll(); done {
				return w
			}
			return waitChildExited
		case <-deadline.C:
			return waitTimeout
		case <-ticker.C:
		}
	}
}

func prNumber(pr string) int {
	n, _ := strconv.Atoi(pr)
	return n
}

// armedOrErr is the re-arm verdict reset and resolve share: confirmed prints the
// watched line, a duplicate (a confirmed owner already holds the PR) is success,
// and anything else is the arm's own error, which carries the outcome text.
func armedOrErr(res ArmResult, err error) error {
	switch {
	case res.Outcome == OutcomeDuplicate:
		return nil
	case err != nil:
		return err
	}
	announce(res)
	return nil
}

// selfProc is this process's identity (pid and start time) for the record.
func selfProc() procID { return procOf(os.Getpid()) }

// procOf is pid's identity through the supervision probe; a start time that cannot
// be read stays empty, which the liveness rule then judges by pid alone.
func procOf(pid int) procID {
	start, _ := supervisionProbe(pid)
	return procID{PID: pid, Start: start}
}

// Run arms a supervisor for o.PR (and prints the human outcome), or, as the
// detached child or with --once, runs it. The arming path itself is Arm's.
func Run(o Options) error {
	res, err := run(o)
	if err == nil {
		announce(res)
	}
	return err
}

// armStart is what a caller that already knows more than `cenci babysit <pr>` does
// hands the arming branch. A set repo is used instead of a `gh repo view`; a set
// claimed is a recovery claim already written at that generation (#1848), so the
// request step is skipped and the supervisor confirms exactly that generation. A set
// armed is the generation the daemon marked this arming child with (#2023), whose
// repo is then the daemon's (#2111). A set exe is the binary the supervisor is
// started as (#1934: the recovery start's selfexe.Resolve result); empty is
// os.Args[0], as every other start has always run it.
type armStart struct {
	repo    string
	claimed int64
	armed   int64
	exe     string
}

// capDelay holds a backed-off delay at the host's ceiling (babysit.maxInterval,
// #1712; 60m by default), at both backoff sites: Run's failed tick and
// tickWithSettings' quiet tick.
func capDelay(s *State, ceiling time.Duration) {
	if limit := int64(ceiling / time.Second); s.CurrentDelaySeconds > limit {
		s.CurrentDelaySeconds = limit
	}
}

// cenciRunExitWindowSpawned is the `cenci run` exit status for "the window was
// spawned but its post-spawn setup failed" (run.ErrWindowSpawned, mapped in
// watch/run_cmd.go). Duplicated rather than imported: internal/run imports
// internal/daemon, which imports this package.
const cenciRunExitWindowSpawned = 3

// errWindowSpawned is wrapped by launch() when `cenci run` exits
// cenciRunExitWindowSpawned. Only the ci-repair call site reads it as
// dispatched; every other caller still sees a failed launch.
var errWindowSpawned = errors.New("window spawned but its post-spawn setup failed")

// launch dispatches workflow via a self-exec of `cenci run`, targeting the
// tmux session recorded at arm time (#975) rather than inheriting whatever
// $TMUX_PANE/cwd happen to be live when this tick's launch actually fires --
// the arming pane can be long gone by then. An empty recorded session is refused
// with no probe and no `cenci run` call, a backstop behind holdWorkerLaunch; a
// recorded session that no longer exists fails with an error naming it,
// again issuing zero `cenci run` calls -- never falling back to another
// session, never creating one (ticket Decision). The probe-error and
// session-absent branches are kept as separate returns
// (watch/docs/error-handling.md's rule against collapsing "probe errored"
// into "condition false"). A `cenci run` exit status 3 (window spawned,
// post-spawn setup failed) returns an error wrapping errWindowSpawned.
//
// Every launch names the supervisor's repository as `--repo` (#2124): the one the
// supervisor was armed for, so `cenci run` never reads the checkout's origin to
// choose it. An empty one is passed too, and `cenci run` refuses it.
//
// Every launch is pinned unattended (#1497): `--unattended` is appended as the
// last argument, so `cenci run` pins CENCI_ATTENDED=0 on the agent command, the
// same pin dispatch sets. The workers read untrusted PR text and must never
// count as a human session that could release a held plan (#1464), whatever
// the host's planning.attended flag says.
//
// The recorded socket (#1431) is probed with has-session and forwarded as
// `--tmux-socket`, right after `--session`, so the window is created on the
// server the session was found on; a state with no recorded socket probes bare
// and passes no flag.
//
// Capacity (#1469): permit is the reservation the admission ledger granted for
// this launch. A branch writer (ci-repair, merge-repair, babysit-review) needs one
// of its own kind: with a nil or another kind's permit launch returns an error and
// runs nothing, so no call site can start an uncounted worker. babysit-attention is
// not charged and takes nil. A failure before `cenci run` ran releases the
// reservation; once `cenci run` ran, whatever it exited with, the reservation is
// confirmed to the deterministic window name (see settlePermit).
//
// A Core target (#2046) takes launchCore instead, which has its own result rule.
func launch(s *State, workflow, arg string, permit *capacity.Permit) error {
	if kind, charged := chargedKind(workflow); charged && (permit == nil || permit.Kind != kind) {
		return fmt.Errorf("launch %s: no capacity reservation for it: a branch-writing launch needs a permit from the admission ledger", workflow)
	}
	if coreArmed(s) {
		return launchCore(s, workflow, arg, permit)
	}
	ran, err := runWorkflow(s, workflow, arg)
	end := launchNotRun
	if ran {
		end = launchEvidenceDecides
	}
	settlePermit(s, workflow, permit, end)
	return err
}

// workerChoice is the agent a worker of workflow runs as and its model flags,
// shared by the tmux and Core launches. A host work hold is an error.
func workerChoice(s *State, workflow string) (agent string, model []string, err error) {
	policy := supervisorPolicy(s.Repo)
	if hold := policy.WorkHold(); hold != "" {
		return "", nil, fmt.Errorf("launch %s held: %s", workflow, hold)
	}
	if workflow == "merge-repair" {
		// #1738: merge-repair is exempt from the repo-agent override below. Its
		// built-in adapter is Claude-only and always runs Opus, so an enrollment's
		// agent, planAgent or implementAgent never reaches it.
		return mergeRepairAgent, []string{"--model", "opus"}, nil
	}
	if policy.Agent != "" {
		return policy.Agent, nil, nil
	}
	return s.Agent, nil, nil
}

// runWorkflow is launch's `cenci run` self-exec. ran reports whether `cenci run`
// was started: false for every refusal that issued no command.
func runWorkflow(s *State, workflow, arg string) (ran bool, err error) {
	if s.LaunchSession == "" {
		return false, fmt.Errorf("launch %s: no tmux session was recorded at arm time; re-arm from a host tmux pane", workflow)
	}
	// The probe runs on the socket recorded at arm time (#1431); a state without
	// one probes with bare tmux as before. A socket that fails the execTmux
	// re-check is an error here, so it never reaches `cenci run`.
	exists, err := recordedTargetProbe(s)
	if err != nil {
		return false, fmt.Errorf("launch %s: checking tmux session %q: %w", workflow, s.LaunchSession, err)
	}
	if !exists {
		// #1711: only this answer, has-session saying (false, nil), counts as a gone
		// target; the probe-error return above stays an ordinary failure.
		return false, fmt.Errorf("launch %s: recorded tmux session %q no longer exists: %w", workflow, s.LaunchSession, errLaunchTargetGone)
	}
	agent, model, err := workerChoice(s, workflow)
	if err != nil {
		return false, err
	}
	args := []string{"run", workflow, arg, "--agent", agent, "--session", s.LaunchSession}
	if s.LaunchSocket != "" {
		args = append(args, "--tmux-socket", s.LaunchSocket)
	}
	args = append(args, model...)
	if s.LaunchDir != "" {
		args = append(args, "--dir", s.LaunchDir)
	}
	args = append(args, "--repo", s.Repo, "--unattended")
	out, err := command(os.Args[0], args...)
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == cenciRunExitWindowSpawned {
			// The window was spawned: the target is live, so the run of target-gone
			// failures is over, whatever the post-spawn setup did (#1711).
			s.TargetGoneTicks = 0
			return true, fmt.Errorf("launch %s: %s: %w: %w", workflow, strings.TrimSpace(string(out)), err, errWindowSpawned)
		}
		return true, fmt.Errorf("launch %s: %s: %w", workflow, strings.TrimSpace(string(out)), err)
	}
	// A successful launch ends the run of target-gone failures (#1711).
	s.TargetGoneTicks = 0
	return true, nil
}

// detectNewFeedbackKeys is the pure, read-only new-feedback detection
// predicate, extracted out of tick's own inline loop so both tick and the
// pre-merge re-check (merge.go's recheckAutomergeInputs) share exactly one
// implementation (#854's rejected "reuse reconcileFeedback" alternative:
// that function mutates State and re-fetches GraphQL thread
// resolution, risking double-bookkeeping and unable to detect feedback that
// landed strictly between this tick's own fetch and the merge attempt).
// Given s's already-recorded AddressedKeys/PendingKeys and an explicit since
// watermark, it reports every comment/review key in comments/reviews not
// already seen, timestamped strictly after since, ignoring bot authors and
// cenci's own banner-first-line replies (#897 -- see commentBannerPrefix's
// doc comment in attribution.go), plus the newest timestamp found (seeded
// from the live s.LastCommentAt, never from since, so the watermark this
// returns can never move backward).
//
// since (#897, Decision/Q2) is an explicit parameter rather than always
// reading s.LastCommentAt directly: tick's caller snapshots s.LastCommentAt
// *before* reconcileFeedback runs and passes that snapshot here, since
// reconcileFeedback can advance s.LastCommentAt earlier in the same tick.
// Without this, a same-second comment landing after a prior tick's fetch
// would be permanently dropped once reconcile advances the watermark to that
// same second -- narrowing detection, which AC 8 forbids. The pre-merge
// recheck (merge.go's recheckAutomergeInputs) passes s.LastCommentAt
// directly, preserving its existing behavior byte-for-byte.
func detectNewFeedbackKeys(s *State, comments []comment, reviews []review, since string) (keys []string, newest string) {
	seen := map[string]bool{}
	for _, key := range append(append([]string{}, s.AddressedKeys...), s.PendingKeys...) {
		seen[key] = true
	}
	newest = s.LastCommentAt
	for _, c := range comments {
		ts := c.UpdatedAt
		if ts == "" {
			ts = c.CreatedAt
		}
		key := "comment:" + strconv.FormatInt(c.ID, 10)
		if !seen[key] && ts > since && !strings.HasSuffix(c.User.Login, "[bot]") && !isCommentBannerFirstLine(c.Body) {
			keys = append(keys, key)
			if ts > newest {
				newest = ts
			}
		}
	}
	for _, r := range reviews {
		key := "review:" + strconv.FormatInt(r.ID, 10)
		if r.State == "CHANGES_REQUESTED" && !seen[key] && r.SubmittedAt > since && !strings.HasSuffix(r.User.Login, "[bot]") {
			keys = append(keys, key)
			if r.SubmittedAt > newest {
				newest = r.SubmittedAt
			}
		}
	}
	return keys, newest
}

// ghJSON decodes dst from `gh <args...>`'s stdout. Strict (#886): any
// non-nil execGh error -- a nonzero exit, a bounded-output truncation
// (errGhOutputTruncated), a timeout, a cancellation -- fails closed
// unconditionally, before dst is ever decoded, even when stdout still
// happens to be complete, valid JSON. This removes the previous "gh pr
// checks exits 8 while checks are pending, but stdout still decodes, so
// treat it as success" carve-out entirely: a caller that wants to
// distinguish a genuine `gh` failure from a checks-pending exit must do so
// itself, not rely on ghJSON to paper over it (watch/docs/error-handling.md's
// default-deny rule). Only once execGh itself reported success does ghJSON
// attempt to decode; a decode failure there is wrapped with errGhDecode so
// classifyGhFailure resolves it to failureClassParse.
func ghJSON(dst any, args ...string) error {
	stdout, stderr, err := execGh(args...)
	if err != nil {
		return fmt.Errorf("gh %s: %s: %w", strings.Join(args, " "), strings.TrimSpace(stderr), err)
	}
	if decodeErr := json.Unmarshal([]byte(stdout), dst); decodeErr != nil {
		return fmt.Errorf("gh %s: decode: %w", strings.Join(args, " "), errors.Join(decodeErr, errGhDecode))
	}
	return nil
}

// PlaceCheckout places checkout in the host enrollment (#2112), read from the
// config that host babysit commands and the daemon share. Its error names that
// config, so it must never reach a sandbox.
func PlaceCheckout(checkout string) (localmode.Placement, error) {
	path := localPolicyPath()
	placement, err := localmode.PlaceCheckout(path, checkout)
	if err != nil {
		return localmode.Placement{}, fmt.Errorf("host enrollment in config %s: %w", path, err)
	}
	return placement, nil
}

// repository names the repository a babysit command acts on, in GitHub's
// spelling. Inside a sandbox that is the checkout's own answer, which the host
// daemon checks. On the host a sandbox can redirect that answer (#2112), so the
// repository enrolled for the working directory wins, and an unenrolled checkout
// is refused for a repository enrolled elsewhere.
func repository() (string, error) {
	if os.Getenv("CENCI_SANDBOX") == "1" {
		return viewRepository()
	}
	checkout, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("resolve repository: %w", err)
	}
	placement, err := PlaceCheckout(checkout)
	if err != nil {
		return "", fmt.Errorf("resolve repository: %w", err)
	}
	if placement.Repo != "" {
		return viewRepository(placement.Repo)
	}
	repo, err := viewRepository()
	if err != nil {
		return "", err
	}
	if dirs := placement.DirsOf(repo); len(dirs) > 0 {
		return "", fmt.Errorf("resolve repository: %s is enrolled at %s, not at %s; run the command there", repo, strings.Join(dirs, ", "), checkout)
	}
	return repo, nil
}

// viewRepository asks gh for the named repository, or with no name for the one
// gh picks for the working directory.
func viewRepository(name ...string) (string, error) {
	args := append([]string{"repo", "view"}, name...)
	stdout, stderr, err := execGh(append(args, "--json", "nameWithOwner", "--jq", ".nameWithOwner")...)
	if err != nil {
		return "", fmt.Errorf("resolve repository: %s: %w", strings.TrimSpace(stderr), err)
	}
	r := strings.TrimSpace(stdout)
	if !strings.Contains(r, "/") {
		return "", errors.New("could not resolve owner/repository")
	}
	return r, nil
}

// Sentinels classifying why StopRepo/StatusRepo failed, so the daemon can map
// each class to a fixed reason without ever relaying the error text (which
// names paths and PIDs) to a container (#1390 P33). The error text itself is
// the host CLI's message and stays byte-for-byte what `cenci babysit stop`
// printed before the split (#1390 P34).
var (
	// ErrNoSupervisor: no state file exists for the (repo, PR).
	ErrNoSupervisor = errors.New("no supervisor found")
	// ErrSupervisorUnverified: nothing was signalled or changed because stop could
	// not prove which supervisor to end (#2023): the state or, with no live state
	// pid, the supervision record names a live PID that is not the recorded cenci
	// babysit process ("refusing to signal pid"; a state pid needs a matching
	// command line and, where one is recorded, start time, both before and just
	// before the signal, #2070), there is no live state pid and
	// the lock may belong to another live supervisor or cannot be parsed
	// ("supervisor already running", #1490), or the supervision record is
	// unreadable. Status also uses it when a lock or supervision record prevents
	// proving absence.
	ErrSupervisorUnverified = errors.New("recorded supervisor process could not be verified")
	// ErrStopFailed: signalling a verified supervisor, reading or removing a lock,
	// or removing or rewriting the state failed, or a supervisor may still run or
	// start and the stop is safe to re-run (#2023): the record could not be marked
	// stopped, a record owner did not exit or failed the check repeated just before
	// the signal, or, after the state's own supervisor was terminated, the record
	// names another live PID that could not be verified.
	ErrStopFailed = errors.New("failed to stop the supervisor")
	// ErrStateUnreadable: the state file exists but could not be read or
	// decoded.
	ErrStateUnreadable = errors.New("babysit state could not be read")
	// ErrRepoNotOwned (#1835): StopForwarded or StatusForwarded read a readable
	// state whose recorded Repo is not the verified repository (an empty Repo
	// included), and refused before any signal, lock removal, state write,
	// supervision update or status. Its text names neither the recorded
	// repository nor a path.
	ErrRepoNotOwned = errors.New("babysit state does not belong to the requested repository")
)

// repoNotOwned is the refusal for a state recorded for another repository.
func repoNotOwned(cleanPR string) error {
	return &classifiedError{class: ErrRepoNotOwned, msg: fmt.Sprintf("babysit state for PR #%s does not belong to the requested repository", cleanPR)}
}

// ownsState is the forwarded-path ownership rule: the state's recorded Repo is
// the verified repository, compared case-insensitively. A state that records no
// Repo is not owned.
func ownsState(s State, repo string) bool {
	return s.Repo != "" && strings.EqualFold(s.Repo, repo)
}

// classifiedError carries a host-facing message and the sentinel class (and,
// when there is one, the underlying cause) that errors.Is can find.
type classifiedError struct {
	class error
	cause error
	msg   string
}

func (e *classifiedError) Error() string { return e.msg }

func (e *classifiedError) Unwrap() []error {
	if e.cause == nil {
		return []error{e.class}
	}
	return []error{e.class, e.cause}
}

// Stop stops the supervisor for pr. On the host it prints the historical
// "Stopped babysitting PR #N." line. Inside a sandbox the supervisor and its
// state live on the host, so the request is forwarded to the host daemon
// (#1390); explicit is ignored there, as the host uses its own state
// directory. When the recorded supervisor is gone (stopRepo's second outcome)
// the host additionally notes on stderr that its stale state was cleared;
// stdout is unchanged.
func Stop(pr, explicit string) error {
	cleanPR := strings.TrimPrefix(pr, "#")
	if os.Getenv("CENCI_SANDBOX") == "1" {
		repo, err := repository()
		if err != nil {
			return err
		}
		return stopOnHost(repo, cleanPR)
	}
	dir, err := stateDir(explicit)
	if err != nil {
		return err
	}
	repo, err := repository()
	if err != nil {
		return err
	}
	gonePID, err := stopRepo(repo, pr, dir, false)
	if errors.Is(err, ErrStateUnreadable) {
		// #1934: the host lenient read removes an undecodable state, so this is a file
		// the reader refused and stop kept: name it, as host `status` does, so the
		// operator can look at it.
		return unreadableStateError(statePath(dir, repo, cleanPR), err)
	}
	if err != nil {
		return err
	}
	if gonePID > 0 {
		fmt.Fprintln(os.Stderr, staleStateNote(gonePID, cleanPR))
	}
	fmt.Printf("Stopped babysitting PR #%s.\n", cleanPR)
	return nil
}

// StopRepo stops the supervisor recorded for (repo, pr) in the state
// directory (explicit, or the default), skipping the gh repository lookup
// Stop does: the host daemon calls it with a repo it already validated. It
// signals a PID only after it is verified (statePIDVerified for the state's,
// recordOwnerVerified for the record's), and verified again just before the
// signal (terminateAndWait), marks the current
// supervision record stopped and keeps a stopped state holding the feedback
// bookkeeping. Unlike the host CLI's Stop, which keeps treating a corrupt
// or non-regular state as empty (a file the reader refuses, #1934, is kept in
// both), it reads the state strictly: a container-driven
// stop must never report success for a supervisor it could not identify.
// A state PID has three outcomes (#1490): owned and live (SIGTERM first, then
// the record), gone (processGone proved ESRCH: nothing is signalled for it), or
// live but not ours (refused, state and lock untouched). With no live state PID
// the supervisor is the one the record names (#2023): see stopRecordedOwner. A
// gone PID prints nothing here: the daemon reply carries no PID.
// Failures wrap ErrNoSupervisor, ErrStateUnreadable (state kept, message
// path-free), ErrSupervisorUnverified (nothing signalled or changed) or
// ErrStopFailed.
func StopRepo(repo, pr, explicit string) error {
	_, err := stopRepo(repo, pr, explicit, true)
	return err
}

// StopForwarded is StopRepo for a request the daemon forwarded from a sandbox
// (#1835): after the strict state read and before any signal, lock removal,
// state write or supervision update it refuses, with ErrRepoNotOwned, a state
// whose recorded Repo is not repo (compared case-insensitively; an empty Repo
// is not owned). StopRepo and the host Stop keep acting on any state.
func StopForwarded(repo, pr, explicit string) error {
	_, err := stopRepoOwned(repo, pr, explicit, true, true)
	return err
}

// stopRepo is StopRepo with the state read mode chosen by strict. The host
// CLI passes false to keep its pre-#1390 handling of a corrupt or non-regular
// state byte for byte (#1390 P34); a file the reader refuses (#1934) is kept
// in both modes. It returns the recorded PID when it was gone, so
// the host Stop can note the cleared stale state and StopRepo stays silent;
// otherwise 0.
func stopRepo(repo, pr, explicit string, strict bool) (gonePID int, err error) {
	return stopRepoOwned(repo, pr, explicit, strict, false)
}

// stopRepoOwned is stopRepo with the forwarded-path ownership check switched on
// by requireOwner.
func stopRepoOwned(repo, pr, explicit string, strict, requireOwner bool) (gonePID int, err error) {
	dir, err := stateDir(explicit)
	if err != nil {
		return 0, err
	}
	cleanPR := strings.TrimPrefix(pr, "#")
	path := statePath(dir, repo, cleanPR)
	// The host CLI reads leniently: an undecodable file is the documented recovery
	// case for `stop`, so it is removed below instead of kept. The daemon's
	// container-driven stop reads strictly and keeps it. A file the reader refused
	// (#1934: a symlink, not owned or group/other-writable, over 4 MiB) is neither: it
	// may belong to a live supervisor, so stop fails on it in both modes before any
	// signal, removal or rewrite, and leaves it where it is.
	s, rerr := readStateStrict(path)
	if errors.Is(rerr, os.ErrNotExist) {
		return 0, &classifiedError{class: ErrNoSupervisor, msg: fmt.Sprintf("no supervisor found for PR #%s", pr)}
	}
	if errors.Is(rerr, errStateRefused) || errors.Is(rerr, errStateStat) {
		return 0, &classifiedError{class: ErrStateUnreadable, cause: rerr, msg: fmt.Sprintf("babysit state for PR #%s could not be read", cleanPR)}
	}
	unreadable := rerr != nil
	if unreadable && strict {
		return 0, &classifiedError{class: ErrStateUnreadable, cause: rerr, msg: fmt.Sprintf("babysit state for PR #%s could not be read", cleanPR)}
	}
	// #1835: a forwarded stop acts only on a state recorded for the verified
	// repository, decided before the first side effect below.
	if requireOwner && !ownsState(s, repo) {
		return 0, repoNotOwned(cleanPR)
	}
	lockPath := path + ".lock"
	sup := openSupervision(dir)
	// terminated is set once a supervisor was signalled: it may have saved while it
	// was dying, so the state is read again before it is rewritten.
	terminated := false
	verified := func() bool { return statePIDVerified(s.PID, s.PIDStart, cleanPR) }
	if s.PID > 0 && verified() {
		// SIGTERM the verified supervisor, wait for it to exit and remove its
		// lock (it has no SIGTERM handler, so its deferred lock removal never
		// runs): Reset's sequence. The state is only rewritten after the
		// supervisor can no longer save over it (#1472).
		if e := stopSupervisor(s.PID, repo, cleanPR, verified, ErrSupervisorUnverified); e != nil {
			return 0, e
		}
		if e := os.Remove(lockPath); e != nil && !os.IsNotExist(e) {
			return 0, stopFailed(e)
		}
		if e := stopRecordAfterSignal(sup, repo, cleanPR, lockPath, s.PID); e != nil {
			return 0, e
		}
		terminated = true
	} else {
		if s.PID > 0 {
			if !processGone(s.PID) {
				return 0, unverifiedPID(ErrSupervisorUnverified, s.PID, repo, cleanPR)
			}
			gonePID = s.PID
		}
		var e error
		if terminated, e = stopRecordedOwner(sup, repo, cleanPR, lockPath); e != nil {
			return 0, e
		}
	}
	if terminated {
		fresh, e := readStateStrict(path)
		switch {
		case errors.Is(e, os.ErrNotExist):
			return gonePID, nil // it finished (MERGED/CLOSED) and removed its own state
		case e != nil && (strict || errors.Is(e, errStateRefused) || errors.Is(e, errStateStat)):
			return 0, &classifiedError{class: ErrStateUnreadable, cause: e, msg: fmt.Sprintf("babysit state for PR #%s could not be read", cleanPR)}
		case e != nil:
			unreadable = true
		default:
			s, unreadable = fresh, false
		}
	}
	if unreadable {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return 0, stopFailed(err)
		}
		// The documented recovery for an unreadable state discards its feedback
		// bookkeeping; say so, so the loss is never silent.
		fmt.Fprintf(os.Stderr, "babysit state unreadable: %s: removed; the pending and addressed feedback bookkeeping for PR #%s was discarded, so every comment is detected again after a re-arm\n", path, cleanPR)
		return gonePID, nil
	}
	// #1469: a repair waiting for capacity is over when its supervisor is stopped.
	// stoppedState keeps no wait, and the ledger's record goes with it.
	s.Repo, s.PR = repo, cleanPR
	dropCapacityWait(&s)
	if err := save(path, stoppedState(s, repo, cleanPR)); err != nil {
		return 0, stopFailed(err)
	}
	return gonePID, nil
}

// stopRecordedOwner is the stop of a state with no live pid (#2023): the
// supervisor, if any, is the one the record names, since a child confirms its
// record before it saves its pid. In the record store's one locked step it finds
// that live owner, refuses an unverified one or a lock that may belong to another
// supervisor, and marks the record stopped; only then is the owner terminated (so
// a recovery scan cannot claim the PR in between) and the stale lock removed.
// Success means no supervisor is left and none can start from the stopped arm.
// terminated reports that an owner was signalled.
func stopRecordedOwner(sup *supervisionStore, repo, pr, lockPath string) (terminated bool, err error) {
	var (
		record  supervisionRecord
		owner   procID
		refusal error
	)
	_, exists, err := sup.stopCurrent(repo, pr, func(rec supervisionRecord) error {
		var now string
		record = rec
		owner, now = liveRecordedOwner(rec)
		if owner.PID > 0 && !recordOwnerVerified(rec, now, pr) {
			refusal = unverifiedPID(ErrSupervisorUnverified, owner.PID, repo, pr)
		} else {
			refusal = blockingLock(lockPath, repo, pr, owner.PID)
		}
		return refusal
	})
	switch {
	case refusal != nil:
		return false, refusal
	case errors.Is(err, errSupervisionUnreadable):
		return false, unreadableRecord(repo, pr)
	case err != nil:
		// An unmarked record signals nothing, even if check had named an owner.
		owner = procID{}
		if e := settledWithoutMark(sup, repo, pr, lockPath, err); e != nil {
			return false, e
		}
	case !exists:
		if e := blockingLock(lockPath, repo, pr, 0); e != nil {
			return false, e
		}
	}
	if owner.PID <= 0 {
		return false, clearStoppedLock(lockPath, repo, pr)
	}
	return true, endRecordedOwner(record, repo, pr, lockPath)
}

// stopRecordAfterSignal marks the record stopped once the state's own supervisor
// (signalled) has exited, and ends a different live owner the record names. An
// unverified one fails the stop with the record unmarked. A record that cannot be
// marked is still read for that owner, and the failed mark itself is only warned
// about: the state is rewritten as stopped, which the recovery scan never restarts.
func stopRecordAfterSignal(sup *supervisionStore, repo, pr, lockPath string, signalled int) error {
	var (
		other   supervisionRecord
		checked bool
		refusal error
	)
	_, _, err := sup.stopCurrent(repo, pr, func(rec supervisionRecord) error {
		checked = true
		other, refusal = otherRecordedOwner(rec, pr, signalled)
		return refusal
	})
	if err != nil && !checked {
		// The mark failed before the record was looked at: read it lock-free.
		if rec, exists, e := sup.read(repo, pr); e == nil && exists {
			other, refusal = otherRecordedOwner(rec, pr, signalled)
		}
	}
	if refusal != nil {
		return refusal
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "cenci babysit: PR #%s: the supervision record was not marked stopped: %v\n", pr, err)
	}
	if other.Owner.PID <= 0 {
		return nil
	}
	return endRecordedOwner(other, repo, pr, lockPath)
}

// otherRecordedOwner is rec when it names a live owner besides signalled, zero when
// it does not, with the failure of the stop when that owner cannot be verified.
func otherRecordedOwner(rec supervisionRecord, pr string, signalled int) (supervisionRecord, error) {
	owner, now := liveRecordedOwner(rec)
	if owner.PID <= 0 || owner.PID == signalled {
		return supervisionRecord{}, nil
	}
	if !recordOwnerVerified(rec, now, pr) {
		return rec, unverifiedPID(ErrStopFailed, owner.PID, rec.Repo, pr)
	}
	return rec, nil
}

// statePIDVerified reports whether the state file's pid may be signalled for pr
// (#2070): processOwned; when start, the state's recorded start time, is not empty,
// the same start read now (an unreadable one refuses); and always the supervisor's
// command line, since processOwned may answer from liveness alone and the pid may
// have been reused. processOwned goes first, so a gone pid's command line is never
// read; `ps` is never run where procfs is readable.
func statePIDVerified(pid int, start, pr string) bool {
	if !processOwned(pid, pr) {
		return false
	}
	if start != "" {
		if now, _ := supervisionProbe(pid); now != start {
			return false
		}
	}
	return supervisorCommandLine(pid, pr)
}

// recordOwnerVerified reports whether rec's live owner may be signalled for pr,
// given now, the start time liveRecordedOwner read for it. An unreadable one
// refuses. Otherwise it takes processOwned and either a recorded start equal to
// now or, with no recorded start to compare, the supervisor's command line, since
// processOwned is only a liveness probe on a host with no procfs and the pid may
// have been reused. The recovery scan's rule is ownerUnverified.
func recordOwnerVerified(rec supervisionRecord, now, pr string) bool {
	if now == "" || !processOwned(rec.Owner.PID, pr) {
		return false
	}
	if rec.Owner.Start != "" {
		return rec.Owner.Start == now
	}
	return supervisorCommandLine(rec.Owner.PID, pr)
}

// settledWithoutMark decides a stop whose record could not be marked (markErr) and
// whose state named no supervisor to signal: it succeeds only when nothing is left
// that could run or start one (no record, a refused one, or a stopped one with no
// live owner, and no blocking lock). A failure names the blocker and markErr, both
// path-free; the lock's own error is left out, as it can name a path and carries
// the class of a stop that changed nothing.
func settledWithoutMark(sup *supervisionStore, repo, pr, lockPath string, markErr error) error {
	rec, exists, err := sup.read(repo, pr)
	var blocker string
	switch {
	case errors.Is(err, errSupervisionUnreadable):
		return unreadableRecord(repo, pr)
	case err != nil:
		blocker = "the record could not be read"
	case exists && ownerRunning(rec):
		blocker = "the record names a live supervisor"
	case exists && rec.State != supRefused && rec.State != supStopped:
		blocker = "the record still shows an unfinished arm"
	case blockingLock(lockPath, repo, pr, 0) != nil:
		blocker = "a supervisor lock blocks it"
	default:
		return nil
	}
	return &classifiedError{class: ErrStopFailed, cause: markErr, msg: fmt.Sprintf("the supervision record for PR #%s could not be marked stopped (%v) and %s, so a supervisor may still run or start; it is safe to re-run `cenci babysit stop %s`", pr, markErr, blocker, pr)}
}

// liveRecordedOwner is the owner rec names that is neither gone nor reused by an
// unrelated process: a confirmed record's, or a stopped one's that is still
// running, such as after a stop that could not end it. It is the zero value for
// every other record. now is the owner's start time as read for that answer, empty
// when it could not be read, so identity is judged on the same reading.
func liveRecordedOwner(rec supervisionRecord) (owner procID, now string) {
	if rec.State != supConfirmed && rec.State != supStopped {
		return procID{}, ""
	}
	probe := func(pid int) (string, bool) {
		start, alive := supervisionProbe(pid)
		now = start
		return start, alive
	}
	if capacity.ProcessGone(probe, rec.Owner.PID, rec.Owner.Start) {
		return procID{}, ""
	}
	return rec.Owner, now
}

// ownerRunning reports whether rec names a live owner, verified or not.
func ownerRunning(rec supervisionRecord) bool {
	owner, _ := liveRecordedOwner(rec)
	return owner.PID > 0
}

// endRecordedOwner terminates the verified supervisor rec names, whose record is
// already stopped, and removes its lock. rec is the record as it was checked, so
// the check before the signal compares its start again.
func endRecordedOwner(rec supervisionRecord, repo, pr, lockPath string) error {
	verified := func() bool {
		owner, now := liveRecordedOwner(rec)
		return owner.PID > 0 && recordOwnerVerified(rec, now, pr)
	}
	if err := stopSupervisor(rec.Owner.PID, repo, pr, verified, ErrStopFailed); err != nil {
		return err
	}
	return clearStoppedLock(lockPath, repo, pr)
}

// stopSupervisor is terminateAndWait as a stop's failure, with what to do next.
// verified is the check the caller passed for pid, and class is what a failure of
// that check just before the signal is reported as.
func stopSupervisor(pid int, repo, pr string, verified func() bool, class error) error {
	err := terminateAndWait(pid, pr, verified)
	switch {
	case errors.Is(err, errUnverifiedAtSignal):
		return unverifiedPID(class, pid, repo, pr)
	case err != nil:
		return stopFailed(fmt.Errorf("%w; it is safe to re-run `cenci babysit stop %s`, and if pid %d still does not exit, end it first", err, pr, pid))
	}
	return nil
}

// clearStoppedLock removes the lock once the record is stopped. A lock another
// verified supervisor, or an arm writing its pid, holds by then is left: its
// confirmation is rejected, or it belongs to a newer arm.
func clearStoppedLock(lockPath, repo, pr string) error {
	if err := clearStaleLock(lockPath, pr); err != nil && !errors.Is(err, ErrSupervisorUnverified) {
		return lockFailed(err, fmt.Sprintf("the lock for PR #%s could not be read or removed (%v)", pr, err), repo, pr)
	}
	return nil
}

// lockFailed is the stop's failure for a lock that could not be read or removed:
// problem, then what to do next. It is ErrStopFailed with the OS cause kept.
func lockFailed(cause error, problem, repo, pr string) error {
	return &classifiedError{class: ErrStopFailed, cause: cause, msg: fmt.Sprintf("%s; make sure no `cenci babysit %[3]s` process for %[2]s is running, fix the owner and mode of the PR's .lock file or remove it, then run `cenci babysit stop %[3]s` again", problem, repo, pr)}
}

// stopFailed classifies err as ErrStopFailed, keeping its text.
func stopFailed(err error) error {
	return &classifiedError{class: ErrStopFailed, cause: err, msg: err.Error()}
}

// unverifiedPID is stop's refusal to signal a live pid that is not the recorded
// supervisor.
func unverifiedPID(class error, pid int, repo, pr string) error {
	return refusedPID(class, pid, repo, pr, fmt.Sprintf("run `cenci babysit stop %s` again", pr))
}

// refusedPID is that refusal for any command: retry is what to run once the pid
// has been dealt with.
func refusedPID(class error, pid int, repo, pr, retry string) error {
	return &classifiedError{class: class, msg: fmt.Sprintf("refusing to signal pid %d: it is not the recorded cenci babysit process; end it if it is the supervisor for PR #%s in %s, otherwise wait for it to exit, then %s", pid, pr, repo, retry)}
}

// unreadableRecord is the refusal for a record that could name a supervisor stop
// cannot see.
func unreadableRecord(repo, pr string) error {
	return &classifiedError{class: ErrSupervisorUnverified, msg: fmt.Sprintf("the supervision record for PR #%s is unreadable or untrusted, so a supervisor cannot be ruled out; nothing was stopped; make sure no `cenci babysit %[1]s` process for %[2]s is running, fix the owner and mode of the PR's supervision record and its directories or move the record aside, then run `cenci babysit stop %[1]s` again", pr, repo)}
}

// stoppedState is what `cenci babysit stop` leaves behind (#1472, Q&A 1): only the
// feedback bookkeeping a re-arm must restore -- the pending, addressed and
// launched keys, the comment watermarks, the discussion revisions and receipts,
// the outstanding review launch and the consumed nonces, and the untrusted-author
// limits (#1539: the held untrusted keys, the per-key untrusted launch counts and
// the head-move hold) and the automerge grant pin (#870: arm and stop can both be
// forwarded from the sandbox, so a re-arm that re-pinned would let the PR's own
// agent widen its grant) -- with status stopped
// and no pid. The agent, retry budgets, CI status and closing issues are
// cleared: a re-arm adopts a fresh agent and its budgets restart as they do
// today, and a stopped state never blocks a ticket close. Unresolved feedback
// therefore survives stop and keeps the review-stage hold after a re-arm.
func stoppedState(s State, repo, pr string) State {
	return State{
		SchemaVersion:        stateSchemaVersion,
		PR:                   pr,
		Repo:                 repo,
		Status:               "stopped",
		UpdatedAt:            time.Now().UTC(),
		LastCommentAt:        s.LastCommentAt,
		PendingCommentAt:     s.PendingCommentAt,
		PendingHeadSHA:       s.PendingHeadSHA,
		AddressedKeys:        s.AddressedKeys,
		PendingKeys:          s.PendingKeys,
		LaunchedKeys:         s.LaunchedKeys,
		DiscussionRevisions:  s.DiscussionRevisions,
		DiscussionReceipts:   s.DiscussionReceipts,
		ReviewLaunch:         s.ReviewLaunch,
		ConsumedReviewNonces: s.ConsumedReviewNonces,
		// #1539: dropping these would silently release a security hold.
		HeldUntrustedKeys:     s.HeldUntrustedKeys,
		UntrustedLaunchCounts: s.UntrustedLaunchCounts,
		HeadMoveHold:          s.HeadMoveHold,
		// #870: dropping this would silently let a re-arm re-pin a drifted grant.
		AutomergePin: s.AutomergePin,
		// #1475: dropping this would let a stop and re-arm make a second update call
		// at a (head, base) pair already tried; only `reset` clears it.
		BranchUpdate: s.BranchUpdate,
		// #862: like the #1539 holds, dropping these would release an actor hold.
		ActorHeldKeys:     s.ActorHeldKeys,
		ActorAttestations: s.ActorAttestations,
	}
}

// Status prints the supervisor summary for pr as one JSON object (#1390):
// from the host state file, or, inside a sandbox, from the host daemon over
// the event socket (explicit is ignored there). When the state records a hold (the
// launch-target hold, #1711, or a wait reason, #1713) it also writes the `hold:`
// line to stderr; StatusWith(…, true) does not.
func Status(pr, explicit string) error {
	return StatusWith(pr, explicit, false)
}

// StatusWith is Status with jsonOnly (`cenci babysit status --json`): stdout is
// the same one JSON object, and the stderr `hold:` line is left out.
func StatusWith(pr, explicit string, jsonOnly bool) error {
	cleanPR := strings.TrimPrefix(pr, "#")
	repo, err := repository()
	if err != nil {
		return err
	}
	if os.Getenv("CENCI_SANDBOX") == "1" {
		return statusOnHost(repo, cleanPR, jsonOnly)
	}
	st, err := StatusRepo(repo, cleanPR, explicit)
	if errors.Is(err, ErrStateUnreadable) {
		// #1472: on the host the unreadable state is a named failure with the
		// path and the cause (exit 1 at the CLI); the daemon-relayed class stays
		// path-free (#1390 P33).
		dir, derr := stateDir(explicit)
		if derr != nil {
			return err
		}
		return unreadableStateError(statePath(dir, repo, cleanPR), err)
	}
	if err != nil {
		return err
	}
	return printStatus(st, jsonOnly)
}

// StatusRepo reads the supervisor summary for (repo, pr) from the state
// directory (explicit, or the default). Its errors wrap ErrNoSupervisor,
// ErrSupervisorUnverified or ErrStateUnreadable and never name the state
// path. SupervisorLive requires a recorded PID that processOwned verifies:
// supervisorLive's broader rule (which also counts needs-input and arming as
// live) would misreport an old PID-0 needs-input state as running (#1390 P24).
// A live CI-paused supervisor keeps its verified pid, so it reports true; an
// old PID-0 paused state reports false until it is armed again (#1456). Its
// Supervision key reports a record that fails Arm's liveness rules as "stale"
// (#1798); StatusRepo only reads, so the stored record is never touched.
func StatusRepo(repo, pr, explicit string) (ipc.BabysitStatus, error) {
	return statusRepo(repo, pr, explicit, false)
}

// StatusForwarded is StatusRepo for a request the daemon forwarded from a
// sandbox (#1835): after the strict state read it returns ErrRepoNotOwned and no
// status object for a state whose recorded Repo is not repo (compared
// case-insensitively; an empty Repo is not owned). StatusRepo and the host
// StatusWith report any state.
func StatusForwarded(repo, pr, explicit string) (ipc.BabysitStatus, error) {
	return statusRepo(repo, pr, explicit, true)
}

// statusRepo is StatusRepo with the forwarded-path ownership check switched on
// by requireOwner.
func statusRepo(repo, pr, explicit string, requireOwner bool) (ipc.BabysitStatus, error) {
	cleanPR := strings.TrimPrefix(pr, "#")
	n, err := strconv.Atoi(cleanPR)
	if err != nil || n <= 0 {
		return ipc.BabysitStatus{}, errors.New("PR must be a positive integer")
	}
	dir, err := stateDir(explicit)
	if err != nil {
		return ipc.BabysitStatus{}, err
	}
	// #1739: the supervision record, read lock-free; an unreadable one is reported
	// as such (path-free) beside the state rather than failing the status. #1798:
	// a requested, pending or confirmed record that fails Arm's liveness rules is
	// reported "stale" (computed once here, never written back).
	rec, hasRec, recErr := openSupervision(dir).read(repo, cleanPR)
	var (
		supervision *ipc.BabysitSupervision
		stale       bool
	)
	switch {
	case recErr != nil:
		supervision = &ipc.BabysitSupervision{State: "unreadable", Reason: recErr.Error()}
	case hasRec:
		var state, reason string
		state, reason, stale = reportedSupervision(rec)
		supervision = &ipc.BabysitSupervision{State: state, Generation: rec.Generation, Reason: reason}
	}
	path := statePath(dir, repo, cleanPR)
	s, err := readStateStrict(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// A dangling link (or a state that appeared during the read) is
			// not evidence of absence. Never repair state from a status read.
			if _, statErr := os.Lstat(path); !errors.Is(statErr, os.ErrNotExist) {
				return ipc.BabysitStatus{}, &classifiedError{class: ErrStateUnreadable, cause: err, msg: fmt.Sprintf("babysit state for PR #%s could not be read", cleanPR)}
			}
			// A live owner still blocks a new arm, even if its state file
			// was lost. An unreadable record may hide the same owner.
			if recErr != nil {
				return ipc.BabysitStatus{}, &classifiedError{class: ErrSupervisorUnverified, cause: recErr, msg: fmt.Sprintf("supervision record for PR #%s could not be read and state is missing", cleanPR)}
			}
			if hasRec && rec.State == supConfirmed && !stale {
				return ipc.BabysitStatus{}, &classifiedError{class: ErrSupervisorUnverified, msg: fmt.Sprintf("PR #%s has a confirmed supervisor but its state is missing", cleanPR)}
			}
			// Preserve an in-flight arm, refusal or stale generation. A
			// stale generation is distinct from an explicit stop.
			if hasRec && rec.State != supStopped {
				status := "arming"
				if rec.State == supRefused || stale {
					status = "stopped"
				}
				return ipc.BabysitStatus{
					PR: n, Repo: repo, Status: status, FixCap: fixCap,
					Activity: activityOf(State{Status: status}, time.Now()), Supervision: supervision,
				}, nil
			}
			if lockErr := checkStatusLock(path, cleanPR); lockErr != nil {
				return ipc.BabysitStatus{}, lockErr
			}
			return ipc.BabysitStatus{}, &classifiedError{class: ErrNoSupervisor, cause: err, msg: fmt.Sprintf("no supervisor found for PR #%s", cleanPR)}
		}
		return ipc.BabysitStatus{}, &classifiedError{class: ErrStateUnreadable, cause: err, msg: fmt.Sprintf("babysit state for PR #%s could not be read", cleanPR)}
	}
	// #1835: a forwarded status reports only a state recorded for the verified
	// repository.
	if requireOwner && !ownsState(s, repo) {
		return ipc.BabysitStatus{}, repoNotOwned(cleanPR)
	}
	if s.Status == "stopped" {
		if err := checkStatusLock(path, cleanPR); err != nil {
			return ipc.BabysitStatus{}, err
		}
	}
	holdReason, holdDetail := shownHold(&s)
	st := ipc.BabysitStatus{
		PR:                  n,
		Repo:                repo,
		Status:              s.Status,
		CIFixAttempts:       s.FixAttempts,
		ConflictFixAttempts: s.ConflictFixAttempts,
		FixCap:              fixCap,
		SupervisorLive:      s.PID > 0 && processOwned(s.PID, cleanPR),
		Activity:            activityOf(s, time.Now()),
		HoldReason:          holdReason,
		HoldDetail:          holdDetail,
		Supervision:         supervision,
	}
	// The next check is the supervisor's own schedule: a state with no live
	// supervisor has none.
	if st.SupervisorLive {
		st.NextCheckAt = s.NextCheckAt
	}
	return st, nil
}

// A lock cannot prove ownership, but it can contradict an otherwise stopped
// or absent supervisor. Even an empty lock can belong to a child starting
// up. Status must never follow, wait on or clear a suspect lock.
func checkStatusLock(path, pr string) error {
	_, err := os.Lstat(path + ".lock")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return &classifiedError{class: ErrSupervisorUnverified, cause: err, msg: fmt.Sprintf("cannot verify absence of the supervisor lock for PR #%s", pr)}
}

// printStatus writes st as exactly one JSON line on stdout. A status that
// carries a hold reason -- the launch-target hold (#1711) or a recorded wait
// reason (#1713) -- also gets `hold: <reason> — <detail>` on stderr (just
// `hold: <reason>` when there is no detail, as in a status the daemon relayed into
// a sandbox) unless jsonOnly. HTML escaping is off, so the `<name>` and `<path>`
// placeholders in a recovery command read as written.
func printStatus(st ipc.BabysitStatus, jsonOnly bool) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(st); err != nil {
		return err
	}
	if jsonOnly || st.HoldReason == "" {
		return nil
	}
	line := "hold: " + sanitizeBounded(st.HoldReason, detailMaxLen)
	if st.HoldDetail != "" {
		line += " — " + sanitizeBounded(st.HoldDetail, workerNoteMaxLen)
	}
	_, err := fmt.Fprintln(os.Stderr, line)
	return err
}

// processOwned is a test seam over defaultProcessOwned, mirroring the
// package's existing `command` seam: BlocksClose's decision matrix must be
// testable without spawning real supervisor processes.
var processOwned = defaultProcessOwned

func defaultProcessOwned(pid int, pr string) bool {
	b, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
	if err != nil {
		// Where procfs is readable (Linux), an unreadable cmdline means the
		// pid is gone or hidden — stay strict, since stop signals on this
		// answer and a recycled pid must never be signalled. Where procfs is
		// unavailable *entirely* (no /proc mount, non-Linux), ownership
		// cannot be established here and an unconditional false would make
		// BlocksClose a silent no-op, so fall back to a liveness-only probe
		// there (#787). That answer alone signals nothing: a state pid also
		// needs a matching command line (statePIDVerified), and so does a
		// record owner with no comparable start (recordOwnerVerified).
		if procfsReadable() {
			return false
		}
		return syscall.Kill(pid, 0) == nil
	}
	return cmdlineIsSupervisor(b, pr)
}

// cmdlineIsSupervisor reports whether raw, a command line with NUL or white space between
// its arguments, is pr's supervisor: a `babysit` token immediately followed by a token equal
// to pr, the supervisor's own argv `babysit <pr> --agent ...` (#1987). A foreground
// `babysit #42 --once` keeps its hash in argv (the command strips it only in memory), so
// `#<pr>` matches too. So `babysit 142` is not PR 42's, nor is `babysit #142`, `babysit-42`
// or `babysit stop 42`. An empty pr never matches.
func cmdlineIsSupervisor(raw []byte, pr string) bool {
	tokens := strings.Fields(strings.ReplaceAll(string(raw), "\x00", " "))
	for i := 0; i+1 < len(tokens); i++ {
		if tokens[i] == "babysit" && (tokens[i+1] == pr || tokens[i+1] == "#"+pr) && pr != "" {
			return true
		}
	}
	return false
}

// processForeign is a test seam over defaultProcessForeign: it reports whether
// a live pid is definitely a different process than the PR's supervisor.
var processForeign = defaultProcessForeign

// defaultProcessForeign is true only when the pid's command line is readable
// and does not belong to the supervisor for pr (a recycled pid). An unreadable
// command line (a hidden pid, no procfs) is "could not determine", never
// foreign, so a caller keeps its conservative path.
func defaultProcessForeign(pid int, pr string) bool {
	b, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
	if err != nil {
		return false
	}
	return !cmdlineIsSupervisor(b, pr)
}

// processGone is a test seam over defaultProcessGone: it reports whether a
// recorded supervisor pid is provably gone (#1490). Stop and reset consult it
// only after statePIDVerified is false, to tell a gone pid from a live one that
// is not confirmed as ours.
var processGone = defaultProcessGone

// defaultProcessGone is true only when a signal-0 probe proves the pid does not
// exist (ESRCH). Every other result (the pid answers, EPERM, anything else) is
// not gone: default-deny, so an uncertain probe keeps the refusal.
func defaultProcessGone(pid int) bool {
	if pid <= 0 {
		return false
	}
	return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

// clearStaleLock removes a stale supervisor lock at lockPath (#1490), unless
// classifyLock says it may belong to a live supervisor. A missing lock is not an
// error; a lock that cannot be read or removed is returned as is. The lock is
// read and then removed by path, so a lock a concurrent arm creates in between
// can be removed too (the accepted arm race; the losing child's O_EXCL open is
// the backstop).
func clearStaleLock(lockPath, pr string) error {
	exists, err := classifyLock(lockPath, pr, 0)
	if err != nil || !exists {
		return err
	}
	if err := os.Remove(lockPath); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// classifyLock reports whether there is a lock at lockPath, refusing one that may
// belong to a live supervisor: an empty or unparseable lock (an arm may be
// writing its pid) or one naming a pid processOwned verifies for pr gets the same
// "supervisor already running" error Run's arming branch gives, classified
// ErrSupervisorUnverified. A lock naming a dead pid, a live one that is not ours,
// or allowed (the owner a stop is about to terminate; 0 is none) is no refusal.
func classifyLock(lockPath, pr string, allowed int) (exists bool, err error) {
	owner, err := os.ReadFile(lockPath)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	content := strings.TrimSpace(string(owner))
	lockPID, perr := strconv.Atoi(content)
	if perr == nil && lockPID > 0 && lockPID == allowed {
		return true, nil
	}
	if perr != nil || lockPID <= 0 || processOwned(lockPID, pr) {
		return true, &classifiedError{class: ErrSupervisorUnverified, msg: lockHeldText(pr, content)}
	}
	return true, nil
}

// lockHeldText is the refusal for pr's lock holding content, with white space
// already trimmed: it names the holder, or says there is none to name.
func lockHeldText(pr, content string) string {
	if content == "" {
		content = "the lock file is empty"
	}
	return fmt.Sprintf("supervisor already running for PR #%s (%s)", pr, content)
}

// blockingLock is classifyLock as a stop's refusal, with what to do next: a lock
// that cannot be read is ErrStopFailed.
func blockingLock(lockPath, repo, pr string, allowed int) error {
	_, err := classifyLock(lockPath, pr, allowed)
	switch {
	case errors.Is(err, ErrSupervisorUnverified):
		return &classifiedError{class: ErrSupervisorUnverified, msg: fmt.Sprintf("%v; end any `cenci babysit %[2]s` process for %[3]s still running, remove the PR's .lock file from the babysit state directory if one remains, then run `cenci babysit stop %[2]s` again", err, pr, repo)}
	case err != nil:
		return lockFailed(err, fmt.Sprintf("the lock for PR #%s could not be read (%v), so a supervisor cannot be ruled out; nothing was stopped", pr, err), repo, pr)
	}
	return nil
}

// staleStateNote is the host-only stderr line for a recorded supervisor pid
// that was no longer running when reset or stop cleared its stale state.
func staleStateNote(pid int, pr string) string {
	return fmt.Sprintf("cenci babysit: recorded supervisor pid %d for PR #%s is no longer running; cleared its stale state", pid, pr)
}

// procfsReadable reports whether this process can read its own procfs cmdline
// — i.e. whether /proc is mounted and readable for the caller at all.
func procfsReadable() bool {
	_, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(os.Getpid()), "cmdline"))
	return err == nil
}

// localRepoRoot resolves the supervised checkout's root without touching the
// network. "" when it cannot be resolved, which makes the guard's repo
// comparison fail open rather than block on an unknown repo (#787).
func localRepoRoot() string {
	return gitToplevel()
}

// ciStatusUnknown records that either this tick's own gh pr view or gh pr
// checks read genuinely failed (#923), the PR legitimately has zero checks
// configured at all (#924 D2), or the check set's only non-pass/pending/fail
// buckets are unusable -- cancel, an empty bucket string, or an unrecognized
// value (#1129) -- "not started" is not the same as "passed", so none of
// these must ever read as green. All three causes hold the close guard open,
// bound by the same ChecksAbsentSince/ChecksAbsentHeadSHA settle clock (see
// checksSettleGrace below).
const ciStatusUnknown = "unknown"

// ciStatusGreen, ciStatusFailing, and ciStatusPending are the guard's other
// three verdicts, collapsed by ciStatus below (#924: named alongside
// ciStatusUnknown instead of inline string literals, so every verdict site
// in this file references one constant set).
const (
	ciStatusGreen   = "green"
	ciStatusFailing = "failing"
	ciStatusPending = "pending"
)

// checksSettleGrace bounds how long BlocksClose keeps a ciStatusUnknown
// verdict blocking a close, evaluated read-side at BlocksClose's call time
// from ChecksAbsentSince (#924): a supervisor whose every poll fails (bad gh
// auth, no network) never republishes anything, so bounding this at tick's
// write side instead would leave its window blocked forever with no
// self-heal. Kept a package const, not a `now` seam (no test needs to fake
// the clock -- grace boundaries are computed relative to time.Now()).
const checksSettleGrace = 10 * time.Minute

// noteChecksUnknown records/maintains the checks-absent settle clock on s
// whenever a tick (or the arming parent) publishes ciStatusUnknown, from
// either cause (#924 Q&A 11/16): starts ChecksAbsentSince the first time the
// clock is unset, restarts both fields when a new headSHA invalidates the
// previous observation window, and adopts headSHA once the recorded SHA is
// still empty. A blank headSHA (the gh pr view failure site, where the PR
// body never decoded) neither restarts nor adopts anything -- it just
// leaves an already-running clock alone.
func noteChecksUnknown(s *State, headSHA string) {
	if s.ChecksAbsentHeadSHA != "" && headSHA != "" && headSHA != s.ChecksAbsentHeadSHA {
		s.ChecksAbsentSince = time.Now().UTC()
		s.ChecksAbsentHeadSHA = headSHA
		return
	}
	if s.ChecksAbsentSince.IsZero() {
		s.ChecksAbsentSince = time.Now().UTC()
	}
	if s.ChecksAbsentHeadSHA == "" {
		s.ChecksAbsentHeadSHA = headSHA
	}
}

// clearChecksClock wipes the checks-absent settle clock once real checks
// show up again (#924): a later gap (e.g. a genuine read failure) must start
// its own fresh window rather than inherit a stale one.
func clearChecksClock(s *State) {
	s.ChecksAbsentSince = time.Time{}
	s.ChecksAbsentHeadSHA = ""
}

// settleGraceElapsed reports whether s's checks-absent clock has crossed
// checksSettleGrace, treating a missing (zero) or future-dated
// ChecksAbsentSince as "already elapsed" (#924 Q&A 2/15): a legacy state
// file predating this ticket, or one bearing an anomalous hand-edited
// timestamp, must fail open rather than wedge a window forever.
func settleGraceElapsed(s State) bool {
	if s.ChecksAbsentSince.IsZero() {
		return true
	}
	elapsed := time.Since(s.ChecksAbsentSince)
	if elapsed < 0 {
		return true
	}
	return elapsed >= checksSettleGrace
}

// ciStatus collapses a PR's check buckets into the guard's verdict, in
// precedence order fail > pending > unknown > green (#1129 Decision): a
// still-pending check is in-flight work and must outrank the settle-clock-
// bounded unknown verdict, while a genuine failure keeps today's top
// position. A PR with no checks at all, or whose only non-pass/pending/fail
// buckets are unusable (cancel, an empty bucket string, or an unrecognized
// value), reports ciStatusUnknown rather than green -- "not started" or
// "unusable" is not the same as "passed" (#787, #924 D2, #1129's fail-open
// close). skipping stays green-compatible, including a skipping-only,
// zero-pass set, so `cenci close` behavior is unchanged on path-filtered
// PRs. Counts come from the shared countBuckets tally; ciStatusUnknown's
// hold is bounded by the settle clock (checksSettleGrace), maintained by the
// caller via noteChecksUnknown/clearChecksClock, not by ciStatus itself (a
// pure classifier).
func ciStatus(checks []check) string {
	t := countBuckets(checks)
	switch {
	case t.Total == 0:
		return ciStatusUnknown
	case t.Fail > 0:
		return ciStatusFailing
	case t.Pending > 0:
		return ciStatusPending
	case t.Cancel > 0 || t.Empty > 0 || t.Unknown > 0:
		return ciStatusUnknown
	default:
		return ciStatusGreen
	}
}

// BlocksClose reports whether a live supervisor owns a PR that closes the
// given ticket with CI not yet green, plus a human-readable reason for the
// skip line. It is the read side of the `cenci close` × `cenci babysit` join
// (#787): closing an agent's window while its PR is still being supervised
// destroys work in progress, since the ticket is "In Review", not
// "Implemented", until babysit says so.
//
// repoRoot scopes the answer to one checkout; an empty repoRoot on either
// side (caller or state file) skips the comparison rather than rejecting the
// match, so an unresolvable repo root degrades to a ticket-only match instead
// of silently disabling the guard. stateDirOverride mirrors babysit's
// --state-dir; "" uses the standard location.
//
// Every failure — missing directory, unreadable or corrupt state file, no
// procfs — fails *open* (returns false), and nothing is ever written to
// stdout: this runs on every lazyboards board refresh, and a guard that
// errored into "never close anything" would be worse than the bug it fixes.
// It makes no network calls for the same reason. It is a thin wrapper over
// BlocksCloseStrict that drops the error; the worktree-reclaim path, where a
// wrong "not armed" deletes work, calls BlocksCloseStrict and fails closed.
//
// The one exception is a refused state file (errStateRefused: a symlink, another
// user's, group- or other-writable or over 4 MiB, #1985). Such a file may belong to a
// live supervisor and cannot be tied to a ticket, so when no readable state blocks
// first the close is held with refusedStateCloseReason, for any ticket; `cenci close
// --force` bypasses the guard. Every other read error stays fail-open.
func BlocksClose(ticket, repoRoot, stateDirOverride string) (bool, string) {
	blocked, reason, err := BlocksCloseStrict(ticket, repoRoot, stateDirOverride)
	if !blocked && errors.Is(err, errStateRefused) {
		return true, refusedStateCloseReason
	}
	return blocked, reason
}

// refusedStateCloseReason is BlocksClose's reason for a refused state file. It names
// no path (the reason reaches the daemon and the sandbox); `cenci babysit list` prints
// the file on stderr.
const refusedStateCloseReason = "babysit state refused: a state file is a symlink, another user's, group- or other-writable or over 4 MiB; " +
	"find it with cenci babysit list, check it and remove it by hand if it is not a babysit state"

// IsRefusedStateReason reports whether reason is BlocksClose's refused-state hold.
func IsRefusedStateReason(reason string) bool { return reason == refusedStateCloseReason }

// BlocksCloseStrict is the fail-closed variant of BlocksClose for the worktree
// reclaim path (#1300), where a wrong "not armed" deletes a worktree a
// supervisor is still working in. It makes the same join and shares the
// matching, but reports every way the state could not be read instead of
// swallowing it: an unparsable ticket, an unresolvable state directory, a
// directory that cannot be listed, and a *.json entry that cannot be read or
// decoded. A state directory that does not exist means nothing is armed
// (false, "", nil), and an entry that vanished between the listing and the read
// (a supervisor Stop racing the pass) is skipped.
//
// A state that blocks the ticket outranks the errors: the first blocking match
// returns (true, reason, nil) even when another entry is corrupt or
// unreadable, because both outcomes keep the worktree and the specific reason
// is the more useful one. With no match the read errors come back joined, each
// naming its path. A state that decoded only partly is still evaluated, as
// load does, so the blocking decision matches BlocksClose's.
func BlocksCloseStrict(ticket, repoRoot, stateDirOverride string) (bool, string, error) {
	number, err := strconv.Atoi(strings.TrimPrefix(ticket, "#"))
	if err != nil {
		return false, "", fmt.Errorf("parse ticket %q: %w", ticket, err)
	}
	dir, err := stateDir(stateDirOverride)
	if err != nil {
		return false, "", fmt.Errorf("resolve babysit state directory: %w", err)
	}
	entries, listErr := os.ReadDir(dir)
	if errors.Is(listErr, fs.ErrNotExist) {
		return false, "", nil
	}
	var errs []error
	if listErr != nil {
		errs = append(errs, fmt.Errorf("list babysit state directory %s: %w", dir, listErr))
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		s, err := readStateStrict(filepath.Join(dir, e.Name()))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
		if stateBlocks(s, number, repoRoot) {
			return true, fmt.Sprintf("babysit supervising PR #%s, CI not green", s.PR), nil
		}
	}
	return false, "", errors.Join(errs...)
}

// stateBlocks reports whether the supervisor described by s holds the close of
// issue number: it supervises a PR that closes it, in this checkout, with CI
// not yet green, and is still on the hook for the PR.
func stateBlocks(s State, number int, repoRoot string) bool {
	if !closesIssue(s, number) {
		return false
	}
	if repoRoot != "" && s.RepoRoot != "" && repoRoot != s.RepoRoot {
		return false
	}
	// Default-deny (#924 D1): only an explicit ciStatusGreen verdict
	// allows the close unconditionally. ciStatusFailing/ciStatusPending
	// block unconditionally too (unchanged from #787/#923). Every other
	// value -- ciStatusUnknown, "", or anything unrecognized -- blocks
	// only subject to the settle-grace escape below (Q&A 15; never a
	// silent catch-all allow, watch/AGENTS.md's Critical Rule).
	switch s.CIStatus {
	case ciStatusGreen:
		return false
	case ciStatusFailing, ciStatusPending:
		// falls through to the liveness check below: blocks
		// unconditionally.
	default:
		if settleGraceElapsed(s) {
			return false
		}
	}
	return supervisorLive(s)
}

// closesIssue reports whether s's supervised PR closes issue number.
func closesIssue(s State, number int) bool {
	for _, i := range s.ClosingIssues {
		if i == number {
			return true
		}
	}
	return false
}

// armingLivenessGrace bounds how long a "arming" (Status "arming", PID 0)
// state is treated as live with no process to check yet (#924): it covers
// normal fork-to-first-tick latency between the parent's pre-Start save and
// the detached child's own first save (the parent's own gh pr view is itself
// bounded by ghTimeout, so 2 minutes safely exceeds that latency). Without a
// bound, a child that crashes or exits before its first save leaves an
// orphaned "arming" state that supervisorLive would treat as live forever,
// blocking a close unconditionally with no grace escape -- the unbounded-hold
// pattern watch/AGENTS.md's #1079 convention forbids.
const armingLivenessGrace = 2 * time.Minute

// supervisorLive reports whether the supervisor described by s is still on
// the hook for its PR. A running supervisor is identified by its own pid. A
// supervisor paused at the CI cap keeps polling and keeps that pid (#1456), so
// it is live through the pid check; the needs-input clause below exists for
// old states written before that, where a paused supervisor zeroed its pid and
// exited but had *not* finished the work, so its window must stay open too
// (#787). A supervisor mid-arm (Status "arming", PID 0 -- the
// detaching parent's pre-Start write, #924 D3) is live too: there is no
// process to check yet, but the guard must still hold before the child's
// first tick ever runs -- bounded by armingLivenessGrace so an orphaned arm
// (child crashed before its own first save) eventually stops counting as
// live.
func supervisorLive(s State) bool {
	if s.PID > 0 && processOwned(s.PID, s.PR) {
		return true
	}
	if s.Status == "needs-input" {
		return true
	}
	return s.Status == "arming" && time.Since(s.UpdatedAt) < armingLivenessGrace
}

// ArmingLivenessGrace is armingLivenessGrace for callers outside the package:
// the daemon's arm reservations (#1135) expire on the same bound an orphaned
// "arming" state stops counting as live, so the two never drift apart (#357).
const ArmingLivenessGrace = armingLivenessGrace

// LiveCounts is the set of live supervisors LiveSupervisors found in a state
// directory: a count per repo, a host-wide total and the (repo, PR) keys.
type LiveCounts struct {
	// ByRepo counts live supervisors per lower-cased "owner/repo".
	ByRepo map[string]int
	// Total counts every live supervisor on the host, plus every state file that
	// could not be read: an unreadable file may be a live supervisor, but it
	// cannot be attributed to a PR, so it counts here and, when its name is
	// `<12 hex>-<pr>.json`, in RepoCount for the repo that name hashes to (#1985).
	Total int

	// live holds, per lower-cased key, the repository spellings the live states
	// record.
	live map[liveKey][]string
	// unreadable counts the unreadable state files with a well-formed name per
	// 12-hex repo prefix (stateFileRepoHash).
	unreadable map[string]int
}

// RepoCount is the supervisors a repo is charged for under the per-repo cap: its live
// supervisors (ByRepo) plus the unreadable state files whose name prefix is the hash
// of repo's exact or lower-cased spelling, since an unreadable file may be a live
// supervisor of that repo (#1985). Such a file is never Live; it counts once even when
// both spellings hash alike.
func (c LiveCounts) RepoCount(repo string) int {
	lower := strings.ToLower(repo)
	exact, folded := stateRepoHash(repo), stateRepoHash(lower)
	n := c.ByRepo[lower] + c.unreadable[exact]
	if folded != exact {
		n += c.unreadable[folded]
	}
	return n
}

// stateFileRepoHash is the repo prefix of a state file named like statePath writes
// it: 12 lowercase hex characters, `-`, a canonical positive PR number, `.json`. Any
// other name is not attributable to a repo.
func stateFileRepoHash(name string) (string, bool) {
	base, ok := strings.CutSuffix(name, ".json")
	if !ok {
		return "", false
	}
	hash, pr, ok := strings.Cut(base, "-")
	if !ok || len(hash) != 12 {
		return "", false
	}
	for _, c := range hash {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return "", false
		}
	}
	if n, err := strconv.Atoi(pr); err != nil || n <= 0 || strconv.Itoa(n) != pr {
		return "", false
	}
	return hash, true
}

// liveKey identifies one supervisor: the lower-cased repo and its PR number.
type liveKey struct{ repo, pr string }

// Live reports whether a live supervisor already owns (repo, pr), with repo
// compared case-insensitively like the ByRepo keys.
func (c LiveCounts) Live(repo, pr string) bool {
	_, ok := c.live[liveKey{strings.ToLower(repo), pr}]
	return ok
}

// LiveOnlyUnderAnotherSpelling reports whether (repo, pr) is live, but under no
// state that spells the repository exactly as repo does (#2111). A state file, and
// so its supervisor's lock, is named by the exact spelling (statePath), so a
// supervisor started for repo would not find the one already running.
func (c LiveCounts) LiveOnlyUnderAnotherSpelling(repo, pr string) bool {
	spellings := c.live[liveKey{strings.ToLower(repo), pr}]
	return len(spellings) > 0 && !slices.Contains(spellings, repo)
}

// LiveSupervisors counts the live supervisors in the babysit state directory
// (stateDirOverride mirrors --state-dir; "" is the standard location), the
// source of the daemon's per-repo and per-host arm caps (#1135). A state counts
// exactly when supervisorLive accepts it. The detached grandchild supervisor
// leaves no handle the daemon holds, so this directory is the only record.
//
// It follows BlocksCloseStrict's listing: a directory that does not exist means
// nothing is armed (zero counts, nil error), a directory that cannot be listed
// is an error (the caller must refuse rather than read "none"), only *.json
// entries are state, and an entry that vanished between the listing and the read
// is skipped. A state file that cannot be read or decoded adds to Total and, when its
// name is `<12 hex>-<pr>.json`, to RepoCount for the repo that name hashes to, never to
// ByRepo or Live (see LiveCounts.Total): refusing to under-count keeps the cap
// fail-closed.
func LiveSupervisors(stateDirOverride string) (LiveCounts, error) {
	counts := LiveCounts{ByRepo: map[string]int{}, live: map[liveKey][]string{}, unreadable: map[string]int{}}
	dir, err := stateDir(stateDirOverride)
	if err != nil {
		return LiveCounts{}, fmt.Errorf("resolve babysit state directory: %w", err)
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return counts, nil
	}
	if err != nil {
		return LiveCounts{}, fmt.Errorf("list babysit state directory %s: %w", dir, err)
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		s, err := readStateStrict(filepath.Join(dir, e.Name()))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			counts.Total++
			if hash, ok := stateFileRepoHash(e.Name()); ok {
				counts.unreadable[hash]++
			}
			continue
		}
		if !supervisorLive(s) {
			continue
		}
		repo := strings.ToLower(s.Repo)
		counts.ByRepo[repo]++
		counts.Total++
		key := liveKey{repo, s.PR}
		counts.live[key] = append(counts.live[key], s.Repo)
	}
	return counts, nil
}
