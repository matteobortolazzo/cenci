package babysit

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// The wait between two supervisor ticks (#1712). Run sleeps the delay its tick
// chose, but two things end the sleep early and run a full tick at once:
//   - a wake marker, written by `cenci babysit wake <pr>` beside the state file
//     and polled every wakePollPeriod;
//   - a change the PR probe sees, when babysit.probeInterval is on and the
//     sleep is longer than it.
//
// Neither changes what the tick does once it runs (P43): the delay rules, gates
// and budgets are the tick's own.

// wakePollPeriod is how often a sleeping supervisor looks for a wake marker; it
// keeps P14's 10-second bound with margin.
const wakePollPeriod = 5 * time.Second

var (
	// wakePollInterval is the marker poll the wait uses. 0 turns polling off,
	// which TestMain pins so existing Run fixtures keep one sleep per wait.
	wakePollInterval = wakePollPeriod
	// waitNow is the clock the wait measures elapsed time with, rather than
	// summing sleeps, so a slow probe (bounded by ghTimeout) does not stretch
	// the sleep. A test that turns polling or probing on must advance it in its
	// sleep stub, or the wait never ends.
	waitNow = time.Now
)

// wakeMarkerPath is the marker beside the state file. Every state-dir scanner
// filters on the .json and .json.lock suffixes, so .json.wake is never read as
// a state.
func wakeMarkerPath(statePath string) string { return statePath + ".wake" }

// consumeWakeMarker removes the marker for the state at statePath and reports
// whether one was there. Run calls it at every tick start and as every sleep
// starts, so a marker written during a tick is served by that tick (P32). Those
// sites discard the answer and any removal failure; the sleep's poll reports a
// failure once through waiter.woken.
func consumeWakeMarker(statePath string) bool {
	removed, _ := removeWakeMarker(statePath)
	return removed
}

// removeWakeMarker removes the marker and reports whether one was there. Only an
// absent marker is "no marker"; any other failure is returned, stripped of the
// path so a log line never names the state directory.
func removeWakeMarker(statePath string) (bool, error) {
	err := os.Remove(wakeMarkerPath(statePath))
	if err == nil {
		return true, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		err = pathErr.Err
	}
	return false, err
}

// prProbeQuery reads, in one call, what a PR change shows up in: the head SHA,
// the check rollup of the head commit, mergeability, and the issue comment and
// review counts (a review or a reply to a review thread adds a review).
const prProbeQuery = `query($owner:String!,$name:String!,$number:Int!){repository(owner:$owner,name:$name){pullRequest(number:$number){headRefOid mergeable mergeStateStatus comments{totalCount} reviews{totalCount} commits(last:1){nodes{commit{statusCheckRollup{state}}}}}}}`

// prFingerprint is what the probe compares between two reads.
type prFingerprint struct {
	HeadRefOID       string
	Rollup           string
	Mergeable        string
	MergeStateStatus string
	Comments         int
	Reviews          int
}

var errProbeNoPR = errors.New("the probe returned no pull request")

// probePR is the one probe call, through execGh (so it carries ghTimeout,
// ghWaitDelay and the bounded output). A failed call, GraphQL errors[], a null
// pull request or an undecodable body is a failure, never a fingerprint.
func probePR(repo, pr string) (prFingerprint, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		return prFingerprint{}, fmt.Errorf("malformed repo %q, want owner/name", repo)
	}
	stdout, stderr, err := execGh("api", "graphql",
		"-f", "query="+prProbeQuery,
		"-f", "owner="+owner,
		"-f", "name="+name,
		"-F", "number="+pr,
	)
	if err != nil {
		detail := strings.TrimSpace(stderr)
		if errs := decodeGraphQLErrors(stdout); len(errs) > 0 {
			detail = errs[0].Message
		}
		return prFingerprint{}, fmt.Errorf("%s: %w", detail, err)
	}
	var resp struct {
		Data struct {
			Repository *struct {
				PullRequest *struct {
					HeadRefOID       string `json:"headRefOid"`
					Mergeable        string `json:"mergeable"`
					MergeStateStatus string `json:"mergeStateStatus"`
					Comments         struct {
						TotalCount int `json:"totalCount"`
					} `json:"comments"`
					Reviews struct {
						TotalCount int `json:"totalCount"`
					} `json:"reviews"`
					Commits struct {
						Nodes []struct {
							Commit struct {
								StatusCheckRollup *struct {
									State string `json:"state"`
								} `json:"statusCheckRollup"`
							} `json:"commit"`
						} `json:"nodes"`
					} `json:"commits"`
				} `json:"pullRequest"`
			} `json:"repository"`
		} `json:"data"`
		Errors []graphQLError `json:"errors"`
	}
	if err := json.Unmarshal([]byte(stdout), &resp); err != nil {
		return prFingerprint{}, errors.Join(err, errGhDecode)
	}
	if len(resp.Errors) > 0 {
		return prFingerprint{}, errors.New(resp.Errors[0].Message)
	}
	if resp.Data.Repository == nil || resp.Data.Repository.PullRequest == nil {
		return prFingerprint{}, errProbeNoPR
	}
	p := resp.Data.Repository.PullRequest
	fp := prFingerprint{
		HeadRefOID:       p.HeadRefOID,
		Mergeable:        p.Mergeable,
		MergeStateStatus: p.MergeStateStatus,
		Comments:         p.Comments.TotalCount,
		Reviews:          p.Reviews.TotalCount,
	}
	if n := len(p.Commits.Nodes); n > 0 && p.Commits.Nodes[n-1].Commit.StatusCheckRollup != nil {
		fp.Rollup = p.Commits.Nodes[n-1].Commit.StatusCheckRollup.State
	}
	return fp, nil
}

// waiter is Run's wait between ticks: the PR, its state file and the probe
// interval (0: off), plus whether the probe is in a run of failures, which
// spans waits so a run logs one line however long it lasts, and whether a
// marker removal failure was already logged (once per Run, so the 5s poll
// cannot repeat it).
type waiter struct {
	pr, repo, statePath string
	probe               time.Duration
	failing             bool
	removeFailLogged    bool
}

// recordNextCheck records, before a sleep of delay, when the scheduled tick runs
// and the probe interval (0 when off), for `cenci babysit status` readers (P16).
func recordNextCheck(s *State, delay time.Duration, settings hostSettings) {
	s.NextCheckAt = waitNow().Add(delay).UTC()
	s.ProbeIntervalSeconds = int64(settings.probe / time.Second)
}

// waitForNextTick waits delay, or less when a wake marker appears or the probe
// sees the PR change. With polling off and no probe for this sleep, it is
// exactly one sleep(delay). The probe runs only for a sleep longer than its interval
// (P36): a baseline as the sleep starts, then once per interval. A failed probe
// never ends the sleep (P13); when the baseline failed, the first successful
// probe becomes the baseline and does not wake the loop.
func (w *waiter) waitForNextTick(delay time.Duration) {
	// A marker written during the tick that just ended was served by it (P32).
	consumeWakeMarker(w.statePath)
	poll := wakePollInterval
	probing := w.probe > 0 && delay > w.probe
	if poll <= 0 && !probing {
		sleep(delay)
		return
	}
	start := waitNow()
	end := start.Add(delay)
	var baseline *prFingerprint
	var nextProbe time.Time
	if probing {
		baseline = w.probeOnce()
		nextProbe = start.Add(w.probe)
	}
	for {
		now := waitNow()
		if !now.Before(end) {
			return
		}
		step := end.Sub(now)
		if poll > 0 {
			step = min(step, poll)
		}
		if probing {
			step = min(step, max(nextProbe.Sub(now), 0))
		}
		if step > 0 {
			sleep(step)
		}
		if poll > 0 && w.woken() {
			fmt.Printf("PR #%s: woken by cenci babysit wake; checking now.\n", w.pr)
			return
		}
		now = waitNow()
		if !probing || now.Before(nextProbe) || !now.Before(end) {
			continue
		}
		nextProbe = now.Add(w.probe)
		fp := w.probeOnce()
		switch {
		case fp == nil: // a failed probe never ends the sleep (P13)
		case baseline == nil:
			baseline = fp
		case *fp != *baseline:
			fmt.Printf("PR #%s changed while waiting (head, checks, mergeability or comments); checking now.\n", w.pr)
			return
		}
	}
}

// woken is the sleep's marker poll: it removes the marker and reports whether
// one was there. A marker that cannot be removed is not a wake; the first such
// failure of a Run is logged and later ones are not.
func (w *waiter) woken() bool {
	removed, err := removeWakeMarker(w.statePath)
	if err != nil && !w.removeFailLogged {
		w.removeFailLogged = true
		fmt.Fprintf(os.Stderr, "babysit: PR #%s: cannot remove wake marker: %s\n", w.pr, sanitizeBounded(err.Error(), detailMaxLen))
	}
	return removed
}

// probeOnce runs one probe. A failure returns nil and logs one line on the
// first failure of a run; a success ends the run.
func (w *waiter) probeOnce() *prFingerprint {
	fp, err := probePR(w.repo, w.pr)
	if err != nil {
		if !w.failing {
			fmt.Fprintf(os.Stderr, "babysit: PR #%s: PR probe failed (class=%s): %s; the wait continues to the scheduled check (logged once until a probe succeeds)\n",
				w.pr, classifyGhFailure(err), sanitizeBounded(err.Error(), detailMaxLen))
		}
		w.failing = true
		return nil
	}
	w.failing = false
	return &fp
}

// Wake asks the running supervisor for pr to end its sleep and run a full tick
// (#1712): it writes the wake marker and nothing else, so no gate, budget or
// state field changes. It is host-only, like Reset: the supervisor and its
// state live on the host. The refusals, in order:
//   - inside a sandbox;
//   - a PR that is not a positive integer;
//   - no state file (ErrNoSupervisor) or an unreadable one (ErrStateUnreadable);
//   - not running: no recorded pid, or one processOwned does not verify (the
//     SupervisorLive predicate);
//   - a supervisor that predates wake (no wakeSupport), which would never read
//     the marker (P33).
//
// The marker is opened O_NOFOLLOW, mode 0600; an existing one is truncated only
// when it is a regular file with one link, owned by this user.
func Wake(pr, explicit string) error {
	cleanPR := strings.TrimPrefix(pr, "#")
	if os.Getenv("CENCI_SANDBOX") == "1" {
		return fmt.Errorf("not woken: cenci babysit wake <pr> is host-only, because the babysit supervisor runs on the host; run cenci babysit wake %s from a host shell", cleanPR)
	}
	if n, err := strconv.Atoi(cleanPR); err != nil || n <= 0 {
		return errors.New("PR must be a positive integer")
	}
	dir, err := stateDir(explicit)
	if err != nil {
		return err
	}
	repo, err := repository()
	if err != nil {
		return err
	}
	path := statePath(dir, repo, cleanPR)
	s, err := readStateStrict(path)
	if errors.Is(err, os.ErrNotExist) {
		return &classifiedError{class: ErrNoSupervisor, cause: err, msg: fmt.Sprintf("no supervisor found for PR #%s", cleanPR)}
	}
	if err != nil {
		return &classifiedError{class: ErrStateUnreadable, cause: err, msg: fmt.Sprintf("babysit state for PR #%s could not be read", cleanPR)}
	}
	if s.PID <= 0 || !processOwned(s.PID, cleanPR) {
		return fmt.Errorf("not woken: the supervisor for PR #%s is not running; nothing to wake (re-arm it with cenci babysit %s --agent <claude|codex>)", cleanPR, cleanPR)
	}
	if !s.WakeSupport {
		return fmt.Errorf("not woken: the supervisor for PR #%s predates cenci babysit wake; it checks at its next scheduled tick", cleanPR)
	}
	if err := writeWakeMarker(wakeMarkerPath(path)); err != nil {
		return fmt.Errorf("not woken: write the wake marker for PR #%s: %w", cleanPR, err)
	}
	fmt.Printf("Wake requested for PR #%s: the supervisor ends its wait within %s and runs a full check; a check already running counts.\n", cleanPR, wakePollPeriod)
	return nil
}

// writeWakeMarker creates (or truncates) the marker as a 0600 regular file. It
// never follows a symlink and never blocks on a FIFO (O_NONBLOCK). The open has
// no O_TRUNC: only after the open handle shows a regular file with one link,
// owned by this user, is it truncated and set to 0600, so a planted hard link
// never lets the write change the file it links to.
func writeWakeMarker(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return err
	}
	err = checkWakeMarker(f)
	if err == nil {
		err = f.Truncate(0)
	}
	if err == nil {
		err = f.Chmod(0o600)
	}
	return errors.Join(err, f.Close())
}

// checkWakeMarker refuses an open marker that is not a regular file, has more
// than one link, or is owned by another user.
func checkWakeMarker(f *os.File) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("the marker path is not a regular file")
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("the marker path's owner and link count cannot be read")
	}
	if st.Nlink != 1 {
		return errors.New("the marker path is a hard link to another file")
	}
	if int(st.Uid) != os.Getuid() {
		return errors.New("the marker path is owned by another user")
	}
	return nil
}
