package babysit

// The supervision recovery scan (#1849, part of #1740): it lists the standard host state
// directory's supervision records, classifies each and restarts the dead supervisors through
// #1848's claim, attempt budget and start, returning one entry per PR that needs reporting.
//
// Every decision fails closed: an unreadable record, state file or attempt file, an
// unknown liveness, a work hold, an unreadable PR and a refused admission start
// nothing. The scan holds no supervision or attempt store lock across a gh or tmux
// call: it re-reads everything before the claim and the claim itself is generation
// checked. Its own writes are the generation-checked record transitions (a claim, a
// stop for a merged or closed PR) and the attempt store; it never deletes a record, a
// state file or a lock (only #1848's start clears the lock of a supervisor whose pid is
// provably gone). Entries carry fixed texts only: no path, launch ID or raw gh error.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/localmode"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
)

// RecoveryOutcome is the closed set of results a scan entry reports.
type RecoveryOutcome string

const (
	// RecoveryPending: the PR is not recovered yet and nothing is wrong (an arm in
	// flight, a retry scheduled, a start that is not confirmed yet).
	RecoveryPending RecoveryOutcome = "pending"
	// RecoveryRecovered: a supervisor was started and confirmed for the PR.
	RecoveryRecovered RecoveryOutcome = "recovered"
	// RecoveryBlocked: recovery is held for the PR with a fixed reason and a next action.
	RecoveryBlocked RecoveryOutcome = "blocked"
)

// RecoveryEntry is one PR's result. Reason and NextAction are fixed texts: they carry
// no path, launch ID or raw gh error.
type RecoveryEntry struct {
	Repo       string          `json:"repo"`
	PR         string          `json:"pr"`
	Outcome    RecoveryOutcome `json:"outcome"`
	Reason     string          `json:"reason"`
	NextAction string          `json:"nextAction"`
}

// RecoveryReport is what one scan found. Entries is never nil, and the three counts
// are the entries of each outcome.
type RecoveryReport struct {
	Pending   int             `json:"pending"`
	Recovered int             `json:"recovered"`
	Blocked   int             `json:"blocked"`
	Entries   []RecoveryEntry `json:"entries"`
}

// The closed set of entry reasons. The only reasons outside it, through workHoldReason,
// are the known work-hold texts.
const (
	recReasonRestarted     = "supervisor restarted"
	recReasonArmInProgress = "arm in progress"
	recReasonUnreadable    = "supervision record unreadable"
	recReasonLiveness      = "supervisor liveness unknown"
	recReasonGitHub        = "GitHub unavailable"
	recReasonExhausted     = "recovery attempts exhausted (3/3)"
	recReasonBudget        = "recovery budget unreadable"
	recReasonTargetMissing = "launch target missing"
	recReasonTargetUnknown = "launch target unknown"
	recReasonNoAgent       = "no recorded agent"
	recReasonCap           = "supervisor cap reached"
	recReasonCount         = "supervisor count unavailable"
	recReasonOtherSpelling = "PR is supervised under another spelling of the repository"
	recReasonUnconfirmed   = "supervisor confirmation pending"
	recReasonScheduled     = "recovery retry scheduled"
	recReasonStartFailed   = "supervisor start failed"
	recReasonPolicyHold    = "local policy hold"
	recReasonRefused       = "supervisor arm refused"
	recReasonUnverified    = "supervisor liveness unverified"
)

// SupervisorCountUnavailableReason is recReasonCount, exported because the daemon's
// forwarded-arm nack gives the same text when the supervisor count cannot be read.
const SupervisorCountUnavailableReason = recReasonCount

// ErrArmOtherSpelling is the daemon's admission error for a (repo, PR) that is
// live or reserved under another letter case (#2111). Its text is path-free.
var ErrArmOtherSpelling = errors.New("this PR is live or reserved under another spelling of the repository")

// The next actions that are not a command built from the PR.
const (
	nextNone       = "none; the supervisor is running"
	nextWait       = "wait; the next recovery scan retries on its own"
	nextPolicy     = "clear the local policy hold; the next recovery scan retries on its own"
	nextUnreadable = "inspect and fix the host babysit files for this PR, then re-arm with cenci babysit <pr> --agent <agent>"

	nextUnverified = "check that the PR's supervisor is still running; the next recovery scan checks again"
)

// supervisorCommandLine is a test seam: it reports whether pid's command line is readable
// and names pr's supervisor. Unlike processOwned it has no #787 liveness fallback, so a
// host without procfs never confirms a process by being alive (#1936).
var supervisorCommandLine = defaultSupervisorCommandLine

// procCommandLine is a test seam over the procfs command-line read of
// defaultSupervisorCommandLine, so a test on Linux can reach the real `ps` read (#2070).
var procCommandLine = func(pid int) ([]byte, error) {
	return os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
}

// defaultSupervisorCommandLine reads /proc/<pid>/cmdline. Where procfs is readable at all
// (Linux), a command line that cannot be read is "not confirmed" and `ps` is never run.
// Where procfs is unavailable entirely (macOS), the command line comes from a bounded
// `ps -ww -o command= -p <pid>` (recover_ps.go); a failed, timed-out or empty read is "not
// confirmed" too. Both paths test the text with cmdlineIsSupervisor, which needs the PR as
// the token right after `babysit` (#1987), so another PR's supervisor is not this one's.
func defaultSupervisorCommandLine(pid int, pr string) bool {
	b, err := procCommandLine(pid)
	if err == nil {
		return cmdlineIsSupervisor(b, pr)
	}
	if procfsAvailable() {
		return false
	}
	out, err := psCommandLine(pid)
	return err == nil && cmdlineIsSupervisor(out, pr)
}

// workHoldReasons are the fixed leading texts of a localmode WorkHold. localmode appends
// a cause or a quoted value to some of them, which can carry config content or a path,
// so an entry reports the matching leading text and any other hold as recReasonPolicyHold.
var workHoldReasons = []string{
	"local mode off", "codex unattended handoff unverified", "duplicate local repo configuration",
	"invalid local mode", "invalid local agent", "local mode config unreadable",
}

// recoveryBaseDelay is the first retry delay; it doubles up to defaultMaxInterval.
const recoveryBaseDelay = time.Minute

var (
	errRecoveryList = errors.New("recovery scan: the supervision directory could not be listed")

	// recordFileName is the name a supervision record is filed under (statePath).
	recordFileName = regexp.MustCompile(`^[0-9a-f]{12}-[1-9][0-9]*\.json$`)
)

// recoveryMemo is one PR's in-memory delay: the consecutive outcomes that started
// nothing, the retry time they set and the entry the scans before it repeat.
type recoveryMemo struct {
	fails int
	next  time.Time
	last  *RecoveryEntry
}

// Recovery holds what must outlive one scan: the admission hook and the in-memory retry
// delays. The persisted attempt count and next-retry time live in supervision-recovery/.
type Recovery struct {
	admit func(repo, pr string) (release func(), reason string, err error)

	mu   sync.Mutex
	memo map[string]*recoveryMemo
}

// NewRecovery returns a scan that admits each restart through admit, the signature of
// the daemon's armReservations.admit. A nil admit fails closed: nothing is started.
func NewRecovery(admit func(repo, pr string) (release func(), reason string, err error)) *Recovery {
	return &Recovery{admit: admit, memo: map[string]*recoveryMemo{}}
}

// scanPass is one scan's view of the standard host state directory.
type scanPass struct {
	r      *Recovery
	dir    string
	sup    *supervisionStore
	budget *recoveryBudgetStore
}

// Scan classifies the standard host state directory's supervision records and
// restarts the supervisors that died. A start blocks for up to supervisionConfirmWait,
// so the caller runs it off its event loop and never twice at once. A directory that
// cannot be listed is an error with no path in it; an absent one is an empty report.
func (r *Recovery) Scan(ctx context.Context) (RecoveryReport, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rep := RecoveryReport{Entries: []RecoveryEntry{}}
	dir, err := stateDir("")
	if err != nil {
		return rep, errRecoveryList
	}
	files, err := os.ReadDir(filepath.Join(dir, supervisionDirName))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return rep, nil
	case err != nil:
		return rep, errRecoveryList
	}
	p := &scanPass{r: r, dir: dir, sup: openSupervision(dir), budget: openRecoveryBudget(dir)}
	for _, f := range files {
		if !recordFileName.MatchString(f.Name()) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		e := p.scanFile(f.Name())
		if e == nil {
			continue
		}
		rep.Entries = append(rep.Entries, *e)
		switch e.Outcome {
		case RecoveryPending:
			rep.Pending++
		case RecoveryRecovered:
			rep.Recovered++
		case RecoveryBlocked:
			rep.Blocked++
		}
	}
	return rep, nil
}

// recordKind is the classification of a supervision record.
type recordKind int

const (
	kindStopped    recordKind = iota // ended: left alone and uncounted
	kindRefused                      // the arm will not start a supervisor: blocked, never retried
	kindUnknown                      // a process is alive but its start time cannot be read
	kindLive                         // a confirmed, live owner
	kindUnverified                   // a live owner with no recorded or no probed start time and whose command line is not the supervisor's
	kindBusy                         // an arm in flight, or a recorded child still alive
	kindStale                        // the supervisor is gone: recoverable
)

// classify applies Arm's liveness rules (liveOwner, inFlight) and two stricter ones: a
// process whose liveness cannot be told is never taken for gone, and a requested record
// whose recorded child is alive is never claimed (its requester may have exited after
// spawning, and the child is about to confirm). A live owner with no start time to compare
// (the record has none, or the probe reads none, as on macOS when the `ps` start read
// fails) is accepted as live only when its command line names the PR's supervisor: the pid
// may have been reused (#1936). A macOS owner whose recorded start differs from the probed
// one is not a live owner at all (liveOwner), so it is stale and recovered (#1987).
func classify(rec supervisionRecord) recordKind {
	switch {
	case rec.State == supStopped:
		return kindStopped
	case rec.State == supRefused:
		return kindRefused
	case livenessUnknown(rec):
		return kindUnknown
	case liveOwner(rec):
		if ownerUnverified(rec) {
			return kindUnverified
		}
		return kindLive
	case inFlight(rec), rec.State == supRequested && !capacity.ProcessGone(supervisionProbe, rec.Child.PID, rec.Child.Start):
		return kindBusy
	}
	return kindStale
}

// livenessUnknown reports whether a process the record's state is judged by is alive
// while its start time cannot be read although the record has one (on Linux,
// defaultProbe then fell back to kill(0)): it cannot be told from a reused pid.
func livenessUnknown(rec supervisionRecord) bool {
	procs := []procID{rec.Requester, rec.Child}
	switch rec.State {
	case supConfirmed:
		procs = []procID{rec.Owner}
	case supPending:
		procs = []procID{rec.Child}
	}
	return slices.ContainsFunc(procs, func(p procID) bool {
		if p.PID <= 0 || p.Start == "" {
			return false
		}
		start, alive := supervisionProbe(p.PID)
		return alive && start == ""
	})
}

// ownerUnverified reports whether a live confirmed owner cannot be told from a reused pid:
// the record or the probe has no start time for it (livenessUnknown already took the record
// that had one while the probe now reads none), and its command line, read from /proc or, on
// a host with no procfs, through a bounded `ps`, does not confirm the PR's supervisor. The
// command line is skipped only when the recorded and the probed start are both non-empty,
// which is every Linux owner and a macOS owner recorded through the `ps` start read (#1987).
// A record written with an empty start (before that read existed) keeps the command-line
// check even when the probe now returns a start, because that start was never compared with
// anything (#1936).
func ownerUnverified(rec supervisionRecord) bool {
	start, _ := supervisionProbe(rec.Owner.PID)
	if rec.Owner.Start != "" && start != "" {
		return false
	}
	return !supervisorCommandLine(rec.Owner.PID, strconv.Itoa(rec.PR))
}

// scanFile classifies the record filed under name and recovers it when it is stale.
func (p *scanPass) scanFile(name string) *RecoveryEntry {
	rec, err := readRecordFile(p.sup, name)
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, errSupervisionBusy):
		return nil // it vanished, or a writer is on it: the next scan reads it
	case err != nil:
		return &RecoveryEntry{Repo: "?", PR: prFromStateFileName(name), Outcome: RecoveryBlocked, Reason: recReasonUnreadable, NextAction: nextUnreadable}
	}
	key := rec.Repo + "#" + strconv.Itoa(rec.PR)
	switch classify(rec) {
	case kindStopped:
		delete(p.r.memo, key)
		return nil
	case kindRefused:
		// The stored reason is printable and bounded but not path-free, and the entry
		// reaches the sandbox-mounted broadcast socket: report a fixed class (#1850).
		e := p.entry(rec, RecoveryBlocked, recReasonRefused)
		e.NextAction = p.rearm(rec)
		return e
	case kindUnknown:
		m := p.r.memoOf(key)
		if m.last != nil && supervisionNow().Before(m.next) {
			return m.last
		}
		a, _ := p.budget.read(rec.Repo, strconv.Itoa(rec.PR)) // unreadable: step from 0
		return m.delay(a.Attempts, p.entry(rec, RecoveryBlocked, recReasonLiveness))
	case kindLive:
		delete(p.r.memo, key)
		p.settle(rec)
		return nil
	case kindUnverified:
		// A fresh entry on every scan: no settle, so the budget is never reset on an owner
		// that may be a reused pid, and no memo delay, so a real death is recovered on the
		// scan that sees it instead of after a backoff the healthy scans built up (#1936).
		return p.entry(rec, RecoveryBlocked, recReasonUnverified)
	case kindBusy:
		return p.entry(rec, RecoveryPending, recReasonArmInProgress)
	}
	return p.recoverStale(rec, key)
}

// readRecordFile reads the record filed under name without a lock: the owner and mode
// check, a bounded read, a strict decode, and the repo and PR matching the file name.
// A record that vanished is fs.ErrNotExist.
func readRecordFile(sup *supervisionStore, name string) (supervisionRecord, error) {
	if !trustedFile(filepath.Join(sup.dir, name)) {
		return supervisionRecord{}, errSupervisionUnreadable
	}
	data, exists, err := sup.store.ReadFile(name)
	switch {
	case err != nil:
		return supervisionRecord{}, mapSupervisionErr(err)
	case !exists:
		return supervisionRecord{}, fs.ErrNotExist
	}
	rec, err := decodeSupervision(data)
	if err == nil && statePath("", rec.Repo, strconv.Itoa(rec.PR)) != name {
		err = errSupervisionUnreadable
	}
	return rec, err
}

// recoveryHealthyWindow is how long a confirmed owner must stay live past the persisted
// next-retry time before its attempt count returns to 0 (#1850). The daemon's 60 second
// timer is the scan's first production caller, so a supervisor that dies a minute or two
// after a launch must keep spending attempts and end exhausted at 3. 30 minutes is far
// past the longest retry delay (4 minutes before the third launch) and the scan cadence,
// and well under the 2 hours after which a supervisor is plainly healthy again.
const recoveryHealthyWindow = 30 * time.Minute

// settle returns the PR's attempt count to 0 once a confirmed owner is live and now is
// past the persisted next-retry time by recoveryHealthyWindow. Settling earlier would let
// a supervisor that confirms and dies soon after a launch reset its own budget and be
// restarted forever.
func (p *scanPass) settle(rec supervisionRecord) {
	repo, pr := rec.Repo, strconv.Itoa(rec.PR)
	a, err := p.budget.read(repo, pr)
	if err != nil || a.zero() || !supervisionNow().After(a.NextRetryAt.Add(recoveryHealthyWindow)) {
		return
	}
	if err := p.budget.settle(repo, pr, rec); err != nil {
		p.warn(rec, "the attempt count was not settled", err)
	}
}

// warn writes one host-side stderr line for a recovery step that failed. The cause stays
// on the host: the scan's entries carry fixed texts only.
func (p *scanPass) warn(rec supervisionRecord, what string, err error) {
	fmt.Fprintf(os.Stderr, "cenci babysit: recovery of %s PR #%d: %s: %v\n", rec.Repo, rec.PR, what, err)
}

// recoverStale restarts the supervisor of a stale record: retry time, work hold, PR,
// attempt budget, launch target, binary, lock-free re-read, admission, claim, attempt and
// start. An outcome after the PR read that starts nothing delays the next retry, spending
// no attempt; so does a start that fails before it spawns anything, which gives back the
// attempt it recorded (#1934). A child that was spawned keeps its attempt whatever follows.
func (p *scanPass) recoverStale(rec supervisionRecord, key string) *RecoveryEntry {
	repo, pr := rec.Repo, strconv.Itoa(rec.PR)
	a, err := p.budget.read(repo, pr)
	if err != nil {
		return p.entry(rec, RecoveryBlocked, recReasonBudget)
	}
	m := p.r.memoOf(key)
	if now := supervisionNow(); now.Before(a.NextRetryAt) || now.Before(m.next) {
		if m.last != nil {
			return m.last
		}
		return p.entry(rec, RecoveryPending, recReasonScheduled)
	}
	if hold := supervisorPolicy(repo).WorkHold(); hold != "" {
		return p.entry(rec, RecoveryBlocked, workHoldReason(hold))
	}
	delayed := func(outcome RecoveryOutcome, reason string) *RecoveryEntry {
		return m.delay(a.Attempts, p.entry(rec, outcome, reason))
	}

	var view struct {
		State string `json:"state"`
	}
	if ghJSON(&view, "pr", "view", pr, "--repo", repo, "--json", "state") != nil ||
		!slices.Contains([]string{"OPEN", "MERGED", "CLOSED"}, view.State) {
		return delayed(RecoveryBlocked, recReasonGitHub)
	}
	if view.State != "OPEN" {
		if err := p.sup.stop(repo, pr, rec.Generation, nil); err != nil && !errors.Is(err, errSupervisionStale) {
			p.warn(rec, "the record of a closed PR was not stopped", err)
			return delayed(RecoveryBlocked, recReasonUnreadable)
		}
		delete(p.r.memo, key)
		return nil
	}
	if a.Attempts >= maxRecoveryLaunches {
		return delayed(RecoveryBlocked, recReasonExhausted)
	}
	o, reason := p.launchOptions(rec)
	if reason != "" {
		return delayed(RecoveryBlocked, reason)
	}
	// The binary comes before the first thing that is claimed, admitted or spent
	// (#1934): after a plugin refresh the daemon's own path is gone, and a start that
	// can only fail with ENOENT must cost no attempt. The cause stays on the host; the
	// entry is the visible, fixed start failure, delayed like any start that ran nothing.
	exe, err := resolveSupervisorExe()
	if err != nil {
		p.warn(rec, "the supervisor binary could not be resolved", err)
		return delayed(RecoveryPending, recReasonStartFailed)
	}

	// Nothing was locked above: re-read the record so a stop, confirmation or newer arm is not claimed over.
	cur, exists, err := p.sup.read(repo, pr)
	if err != nil {
		return delayed(RecoveryBlocked, recReasonUnreadable)
	}
	if !exists || cur.Generation != rec.Generation || classify(cur) != kindStale {
		return nil
	}
	release, reason := p.r.admission(repo, pr)
	if reason != "" {
		return delayed(RecoveryPending, reason)
	}
	claimed, err := p.sup.claimRecovery(repo, pr, rec.Generation, selfProc())
	if err != nil {
		release()
		switch {
		case errors.Is(err, errSupervisionStale):
			return nil
		case errors.Is(err, errSupervisionUnreadable):
			return delayed(RecoveryBlocked, recReasonUnreadable)
		}
		p.warn(rec, "the claim failed", err)
		return delayed(RecoveryPending, recReasonScheduled)
	}
	if err := p.budget.record(repo, pr, supervisionNow().Add(recoveryDelay(a.Attempts))); err != nil {
		release()
		if errors.Is(err, errRecoveryBudgetExhausted) {
			return delayed(RecoveryBlocked, recReasonExhausted)
		}
		return delayed(RecoveryBlocked, recReasonBudget)
	}

	res, err := startClaimed(o, repo, claimed.Generation, exe)
	switch res.Outcome {
	case OutcomeConfirmed:
		*m = recoveryMemo{}
		return p.entry(rec, RecoveryRecovered, recReasonRestarted) // the reservation stays held
	case OutcomePending, OutcomeUnknown:
		*m = recoveryMemo{}
		reason = recReasonUnconfirmed
	default:
		reason = recReasonStartFailed
		p.warn(rec, "the start failed", err)
		if !res.spawned {
			// Nothing ran, so the attempt recorded above bought nothing (#1934). A child
			// that was started and failed to confirm keeps its attempt: it may be running
			// or crash-looping, and the budget is what bounds that. A refund that fails
			// leaves the attempt spent, on stderr rather than silent.
			if rerr := p.budget.refund(repo, pr); rerr != nil {
				p.warn(rec, "the attempt of the failed start was not refunded", rerr)
			}
			release()
			return delayed(RecoveryPending, reason)
		}
		*m = recoveryMemo{}
	}
	release()
	m.last = p.entry(rec, RecoveryPending, reason)
	return m.last
}

// launchOptions are the options the restart is started with, or the reason there are
// none. A state file that is stopped, unreadable or missing never restarts a PR, except
// that a requested record (a crash after the PR was created) with no state file starts
// with the policy's agent, the enrolled session and directory and the default interval.
func (p *scanPass) launchOptions(rec supervisionRecord) (Options, string) {
	repo, pr := rec.Repo, strconv.Itoa(rec.PR)
	var o Options
	s, err := readStateStrict(statePath(p.dir, repo, pr))
	switch {
	case err == nil && !stoppedFeedbackOnly(s):
		o = recordedOptions(p.dir, pr, s)
	case errors.Is(err, fs.ErrNotExist) && rec.State == supRequested:
		agent := supervisorPolicy(repo).Agent
		if agent == "" {
			return o, recReasonNoAgent
		}
		o = Options{PR: pr, Agent: agent, Interval: defaultResetInterval, StateDir: p.dir}
	case errors.Is(err, fs.ErrNotExist):
		return o, recReasonNoAgent
	default:
		return o, recReasonUnreadable
	}
	return o, resolveRecoveryTarget(repo, &o)
}

// resolveRecoveryTarget settles o's launch target as ResetTo does (liveOrEnrolledTarget):
// the recorded session when it is live, else the repository's enrolled session. An empty recorded session
// or directory is a gone target (never the ambient tmux session), and a probe that
// errors is not a guess that the target is live. A recorded directory that is not
// absolute is as gone as an empty one (#1934: an arm records the absolute path, so a
// relative one is hand-edited or old, and the scan's own working directory is not the
// arm's). A Herdr Core target (#1682) has no session to probe: only the directory
// rule applies to it. It returns the reason when there is no usable target.
func resolveRecoveryTarget(repo string, o *Options) string {
	if o.Dir == "" || !filepath.IsAbs(o.Dir) {
		o.Dir = localmode.ReadDir(localPolicyPath(), repo)
	}
	if o.Backend != refinerun.BackendHerdr {
		session, socket, _, err := liveOrEnrolledTarget(repo, o.Session, o.TmuxSocket)
		switch {
		case errors.Is(err, errNoLiveTarget):
			return recReasonTargetMissing
		case err != nil:
			return recReasonTargetUnknown
		}
		o.Session, o.TmuxSocket = session, socket
	}
	if o.Dir == "" {
		return recReasonTargetMissing
	}
	return ""
}

// workHoldReason is the fixed text an entry gives a work hold.
func workHoldReason(hold string) string {
	for _, known := range workHoldReasons {
		if strings.HasPrefix(hold, known) {
			return known
		}
	}
	return recReasonPolicyHold
}

// admission asks the daemon's hook for a restart slot. A nil hook, an error (another
// spelling apart from a failed count) and a refusal each give a fixed reason whatever
// text the daemon gave: nothing is claimed or started.
func (r *Recovery) admission(repo, pr string) (release func(), reason string) {
	if r.admit == nil {
		return nil, recReasonCount
	}
	release, why, err := r.admit(repo, pr)
	switch {
	case errors.Is(err, ErrArmOtherSpelling):
		return nil, recReasonOtherSpelling
	case err != nil:
		return nil, recReasonCount
	case why != "" || release == nil:
		return nil, recReasonCap
	}
	return release, ""
}

// memoOf is the PR's memo, created on first use.
func (r *Recovery) memoOf(key string) *recoveryMemo {
	m := r.memo[key]
	if m == nil {
		m = &recoveryMemo{}
		r.memo[key] = m
	}
	return m
}

// delay records that e started nothing: the next retry waits recoveryDelay of the
// persisted attempts plus the consecutive outcomes before this one, and e is what the
// scans before then repeat. No attempt is spent.
func (m *recoveryMemo) delay(attempts int, e *RecoveryEntry) *RecoveryEntry {
	m.next = supervisionNow().Add(recoveryDelay(attempts + m.fails))
	m.fails++
	m.last = e
	return e
}

// recoveryDelay is recoveryBaseDelay doubled step times, capped at defaultMaxInterval.
func recoveryDelay(step int) time.Duration {
	d := recoveryBaseDelay
	for ; step > 0 && d < defaultMaxInterval; step-- {
		d *= 2
	}
	return min(d, defaultMaxInterval)
}

// entry is the report entry of rec with the next action its reason calls for.
func (p *scanPass) entry(rec supervisionRecord, outcome RecoveryOutcome, reason string) *RecoveryEntry {
	pr := strconv.Itoa(rec.PR)
	next := nextWait
	switch {
	case reason == recReasonRestarted:
		next = nextNone
	case reason == recReasonTargetMissing:
		next = recoverCommand(pr)
	case reason == recReasonUnreadable, reason == recReasonBudget:
		next = nextUnreadable
	case reason == recReasonPolicyHold, slices.Contains(workHoldReasons, reason):
		next = nextPolicy
	case reason == recReasonExhausted, reason == recReasonNoAgent:
		next = p.rearm(rec)
	case reason == recReasonUnverified:
		next = nextUnverified
	}
	return &RecoveryEntry{Repo: rec.Repo, PR: pr, Outcome: outcome, Reason: reason, NextAction: next}
}

// rearm is the manual arm of rec's PR. The agent is the state file's, then the
// policy's, and the <agent> placeholder when neither names claude or codex.
func (p *scanPass) rearm(rec supervisionRecord) string {
	pr := strconv.Itoa(rec.PR)
	agent := ""
	if s, err := readStateStrict(statePath(p.dir, rec.Repo, pr)); err == nil {
		agent = s.Agent
	}
	if agent != "claude" && agent != "codex" {
		agent = supervisorPolicy(rec.Repo).Agent
	}
	if agent == "" {
		agent = "<agent>"
	}
	return "cenci babysit " + pr + " --agent " + agent
}
