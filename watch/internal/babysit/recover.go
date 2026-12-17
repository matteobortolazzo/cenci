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
	"encoding/json"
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
	"github.com/matteobortolazzo/cenci/watch/v2/internal/config"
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
	recReasonUnconfirmed   = "supervisor confirmation pending"
	recReasonScheduled     = "recovery retry scheduled"
	recReasonStartFailed   = "supervisor start failed"
	recReasonPolicyHold    = "local policy hold"
	recReasonRefused       = "supervisor arm refused"
)

// The next actions that are not a command built from the PR.
const (
	nextNone       = "none; the supervisor is running"
	nextWait       = "wait; the next recovery scan retries on its own"
	nextPolicy     = "clear the local policy hold; the next recovery scan retries on its own"
	nextUnreadable = "inspect and fix the host babysit files for this PR, then re-arm with cenci babysit <pr> --agent <agent>"
)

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
	kindStopped recordKind = iota // ended: left alone and uncounted
	kindRefused                   // the arm will not start a supervisor: blocked, never retried
	kindUnknown                   // a process is alive but its start time cannot be read
	kindLive                      // a confirmed, live owner
	kindBusy                      // an arm in flight, or a recorded child still alive
	kindStale                     // the supervisor is gone: recoverable
)

// classify applies Arm's liveness rules (liveOwner, inFlight) and two stricter ones: a
// process whose liveness cannot be told is never taken for gone, and a requested record
// whose recorded child is alive is never claimed (its requester may have exited after
// spawning, and the child is about to confirm).
func classify(rec supervisionRecord) recordKind {
	switch {
	case rec.State == supStopped:
		return kindStopped
	case rec.State == supRefused:
		return kindRefused
	case livenessUnknown(rec):
		return kindUnknown
	case liveOwner(rec):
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
		fmt.Fprintf(os.Stderr, "cenci babysit: recovery of %s PR #%s: the attempt count was not settled: %v\n", repo, pr, err)
	}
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
			fmt.Fprintf(os.Stderr, "cenci babysit: recovery of %s PR #%s: the record of a closed PR was not stopped: %v\n", repo, pr, err)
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
		fmt.Fprintf(os.Stderr, "cenci babysit: recovery of %s PR #%s: the supervisor binary could not be resolved: %v\n", repo, pr, err)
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
		fmt.Fprintf(os.Stderr, "cenci babysit: recovery of %s PR #%s: the claim failed: %v\n", repo, pr, err)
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
		fmt.Fprintf(os.Stderr, "cenci babysit: recovery of %s PR #%s: the start failed: %v\n", repo, pr, err)
		if !res.spawned {
			// Nothing ran, so the attempt recorded above bought nothing (#1934). A child
			// that was started and failed to confirm keeps its attempt: it may be running
			// or crash-looping, and the budget is what bounds that. A refund that fails
			// leaves the attempt spent, on stderr rather than silent.
			if rerr := p.budget.refund(repo, pr); rerr != nil {
				fmt.Fprintf(os.Stderr, "cenci babysit: recovery of %s PR #%s: the attempt of the failed start was not refunded: %v\n", repo, pr, rerr)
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

// resolveRecoveryTarget settles o's launch target as ResetTo does: the recorded session
// when it is live, else the repository's enrolled session. An empty recorded session
// or directory is a gone target (never the ambient tmux session), and a probe that
// errors is not a guess that the target is live. A recorded directory that is not
// absolute is as gone as an empty one (#1934: an arm records the absolute path, so a
// relative one is hand-edited or old, and the scan's own working directory is not the
// arm's). It returns the reason when there is no usable target.
func resolveRecoveryTarget(repo string, o *Options) string {
	if o.Dir == "" || !filepath.IsAbs(o.Dir) {
		o.Dir = enrolledDir(repo)
	}
	session, socket, live := o.Session, o.TmuxSocket, false
	if session != "" {
		var err error
		if live, err = tmuxHasSession(socket, session); err != nil {
			return recReasonTargetUnknown
		}
	}
	if !live {
		var ok bool
		if session, socket, ok = enrolledTarget(repo, session, socket); !ok {
			return recReasonTargetMissing
		}
	}
	if o.Dir == "" {
		return recReasonTargetMissing
	}
	o.Session, o.TmuxSocket = session, socket
	return ""
}

// enrolledDir is the absolute repos[].dir enrolled for repo, "" for anything it cannot
// say for certain: the lenient reading localmode.ReadSession gives the session.
func enrolledDir(repo string) string {
	path := localPolicyPath()
	if path == "" {
		return ""
	}
	data, err := config.ReadFleet(path)
	if err != nil {
		return ""
	}
	var fleet struct {
		Dispatch *struct{ Repos []json.RawMessage }
	}
	if json.Unmarshal(data, &fleet) != nil || fleet.Dispatch == nil {
		return ""
	}
	dir, matches := "", 0
	for _, raw := range fleet.Dispatch.Repos {
		var entry struct {
			Repo string
			Dir  json.RawMessage
		}
		if json.Unmarshal(raw, &entry) != nil || !strings.EqualFold(strings.TrimSpace(entry.Repo), repo) {
			continue
		}
		matches++
		dir = ""
		_ = json.Unmarshal(entry.Dir, &dir) // not a string: no directory, the entry still counts
		dir = strings.TrimSpace(dir)
	}
	if matches != 1 || !filepath.IsAbs(dir) {
		return ""
	}
	return dir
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

// admission asks the daemon's hook for a restart slot. A nil hook, an error and a refusal
// each give a fixed reason whatever text the daemon gave: nothing is claimed or started.
func (r *Recovery) admission(repo, pr string) (release func(), reason string) {
	if r.admit == nil {
		return nil, recReasonCount
	}
	release, why, err := r.admit(repo, pr)
	switch {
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
