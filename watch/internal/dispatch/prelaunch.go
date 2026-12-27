package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/pipeline"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/planfile"
)

// The pre-launch re-read (#1783). Decide works from what the pass collected, which
// can be a minute old by the time a launch is next in line: a human may have added
// `Manual`, taken the issue over, closed it or edited its plan since. Between Decide
// and admission, recheckBeforeLaunch re-reads the labels, assignees and state of
// every issue about to launch, and the plan file's fingerprint for a decision that
// carries a plan, and rewrites a decision that no longer qualifies to a skip whose
// reason starts with "pre-launch:". It runs before newAdmitter/admitDecisions, so a
// skipped ticket takes no worker slot, no daily-quota unit, no label edit and no
// window. A dry run never calls it.
//
// Closing an earlier worker's terminal can take over a minute, so a pass that
// tried such a stop runs the same check again after its last admission
// (admitDecisions), and a ticket it rewrites then gives its slot and unmarked
// quota unit back.
//
// Every failure fails closed (watch/docs/error-handling.md, default-deny): an
// unreadable, truncated, timed-out or unrecognized read skips the ticket for this
// pass, and the next pass reads it again.
//
// This read is never cached or shared. The sibling #1784 shares read-only
// observations within one combined pass; the pre-launch re-read is excluded from
// that, because its whole purpose is to see the issue as it is now, after the
// pass's earlier reads.

// issueState is the closed set of live issue states the re-read recognizes. The
// zero value is deliberately none of them: an issue whose state was not read is
// not open.
type issueState string

const (
	issueStateOpen   issueState = "OPEN"
	issueStateClosed issueState = "CLOSED"
)

// liveIssue is one issue as the pre-launch re-read found it.
type liveIssue struct {
	Labels    []string
	Assignees []string
	State     issueState
}

// planFingerprintReader returns the current fingerprint of plan's file, or an
// error when it cannot be proven (default-deny).
type planFingerprintReader func(Plan) (string, error)

// The seams are package variables, like runFn, so no test reaches a real gh or a
// real `.plans` directory (watch/docs/test-isolation.md); TestMain installs
// pass-through defaults.
var (
	// prelaunchIssueFn re-reads the live labels, assignees and state of t.
	prelaunchIssueFn = func(t Ticket) (liveIssue, error) { return readLiveIssue(t.Repo, t.Number) }
	// prelaunchPlanFn opens a reader over one repo's `.plans` directory. The
	// directory is read once when the reader is opened, however many plans of the
	// repo the pass compares.
	prelaunchPlanFn = readPlanFingerprint
	// prelaunchReadTimeout bounds one issue re-read; a test shortens it.
	prelaunchReadTimeout = ghTimeout
)

// prelaunchMaxOutput caps the issue re-read: a label and assignee list is a few
// kilobytes, so anything near this cap is not one.
const prelaunchMaxOutput = 1 << 20

// Reasons recheckBeforeLaunch gives a skip, the literal text docs and tests quote.
const (
	reasonPrelaunchIssueReadFailed = "pre-launch: issue re-read failed"
	reasonPrelaunchIssueClosed     = "pre-launch: issue closed"
	reasonPrelaunchWorking         = "pre-launch: already " + labelWorking
	reasonPrelaunchAssigneesMoved  = "pre-launch: assignees changed"
	reasonPrelaunchPlanReadFailed  = "pre-launch: plan re-read failed"
	reasonPrelaunchPlanChanged     = "pre-launch: plan changed"
	// prelaunchHoldPrefix precedes defaultHoldSkip's own reason.
	prelaunchHoldPrefix = "pre-launch: "
)

// liveIssueWire is the shape `gh issue view --json labels,assignees,state` prints.
// Every field is a pointer so a missing or null key is told apart from an empty
// one: the re-read is the last check before a launch, so a payload that omits a
// field is a read failure, never an empty value.
type liveIssueWire struct {
	Labels    *[]*liveLabelWire    `json:"labels"`
	Assignees *[]*liveAssigneeWire `json:"assignees"`
	State     *string              `json:"state"`
}

type liveLabelWire struct {
	Name *string `json:"name"`
}

type liveAssigneeWire struct {
	Login *string `json:"login"`
}

// readLiveIssue reads the labels, assignees and state of repo#number through the
// bounded gh helper. Anything but exactly the expected shape is an error: a failed
// or timed-out call (errGhTimeout), an over-long reply (errGhOutputTruncated), a
// reply that does not decode, a missing or null key, a label or assignee without a
// name, trailing data, or a state other than OPEN or CLOSED. The error carries no
// gh stderr: a network call's stderr can echo a remote URL.
func readLiveIssue(repo string, number int) (liveIssue, error) {
	ctx, cancel := context.WithTimeout(context.Background(), prelaunchReadTimeout)
	defer cancel()
	stdout, _, err := execGhBoundedCtx(ctx, prelaunchMaxOutput, "issue", "view", strconv.Itoa(number), "--repo", repo, "--json", "labels,assignees,state")
	if err != nil {
		return liveIssue{}, fmt.Errorf("gh issue view %s#%d failed: %w", repo, number, err)
	}

	dec := json.NewDecoder(strings.NewReader(stdout))
	var wire liveIssueWire
	if err := dec.Decode(&wire); err != nil {
		return liveIssue{}, fmt.Errorf("gh issue view %s#%d returned an undecodable issue: %w", repo, number, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return liveIssue{}, fmt.Errorf("gh issue view %s#%d returned data after the issue", repo, number)
	}
	if wire.Labels == nil || wire.Assignees == nil || wire.State == nil {
		return liveIssue{}, fmt.Errorf("gh issue view %s#%d reported no labels, assignees or state (null or missing)", repo, number)
	}

	live := liveIssue{Labels: make([]string, 0, len(*wire.Labels)), Assignees: make([]string, 0, len(*wire.Assignees))}
	for _, l := range *wire.Labels {
		if l == nil || l.Name == nil || *l.Name == "" {
			return liveIssue{}, fmt.Errorf("gh issue view %s#%d returned a label with no name", repo, number)
		}
		live.Labels = append(live.Labels, *l.Name)
	}
	for _, a := range *wire.Assignees {
		if a == nil || a.Login == nil || *a.Login == "" {
			return liveIssue{}, fmt.Errorf("gh issue view %s#%d returned an assignee with no login", repo, number)
		}
		live.Assignees = append(live.Assignees, *a.Login)
	}
	switch state := issueState(*wire.State); state {
	case issueStateOpen, issueStateClosed:
		live.State = state
	default:
		return liveIssue{}, fmt.Errorf("gh issue view %s#%d returned an unrecognized state", repo, number)
	}
	return live, nil
}

// readPlanFingerprint reads dir's `.plans` inventory once, through the hardened
// planfile reader Decide's own plan read uses (symlink, oversize and ambiguity
// handling), and returns a reader over it. The reader answers only for a ticket
// with exactly one healthy plan file: an incomplete inventory, no plan, an
// ambiguous or broken claim, or a plan that is not healthy is an error, never a
// fingerprint.
func readPlanFingerprint(dir string) planFingerprintReader {
	inv := planfile.Read(dir)
	return func(p Plan) (string, error) {
		if !inv.Complete() {
			return "", fmt.Errorf(".plans directory could not be fully read (%s): %v", inv.State, inv.Err)
		}
		sel := inv.Select(p.TicketID)
		if sel.Result != planfile.SelectSingle || sel.Entry == nil || sel.Entry.Health != planfile.HealthOK {
			return "", fmt.Errorf("no single healthy plan file for #%d (%q)", p.TicketID, sel.Result)
		}
		return pipeline.PlanFingerprint(sel.Entry.Content), nil
	}
}

// recheckBeforeLaunch re-reads, for exactly the decisions admission considers
// (spawns(d) with an explicit SessionEligible verdict), the issue each is about to
// launch, and rewrites a decision that no longer qualifies to an ActionSkip whose
// reason starts with "pre-launch:", in place, so the ticket keeps exactly one
// decision line. The first failing check names the skip:
//
//  1. the read failed or timed out, or returned a state other than OPEN/CLOSED
//  2. the issue is closed
//  3. a default-held label is on the live labels (defaultHoldSkip over the repo's
//     filter, so a positive filter releases it exactly as at Decide time)
//  4. the live labels carry Working
//  5. the assignees are not exactly the current user
//  6. for a decision that carries a plan: the plan can no longer be read, or its
//     fingerprint differs from the one Decide approved
//
// Each rewrite logs one `dispatch: #<n> pre-launch: ...` line. The line has no
// " skip:" or " dispatch " substring, which downstream consumers classify decision
// lines by (formatDecision). A ticket Decide skipped, and a dispatch the spawn loop
// would leave untouched for lack of a session verdict, are never read.
func recheckBeforeLaunch(cfg Config, decisions []Decision, eligibility map[string]SessionEligibility, currentUser string, dirByRepo map[string]string, out io.Writer) {
	filterByRepo := buildFilterByRepo(cfg.Repos)
	planReaders := map[string]planFingerprintReader{}
	planReaderFor := func(repo string) planFingerprintReader {
		r, ok := planReaders[repo]
		if !ok {
			r = prelaunchPlanFn(dirByRepo[repo])
			planReaders[repo] = r
		}
		return r
	}

	for i, d := range decisions {
		if !spawns(d) || eligibility[d.Ticket.Repo] != SessionEligible {
			continue
		}
		reason, detail := prelaunchSkip(d, filterByRepo[d.Ticket.Repo], currentUser, planReaderFor)
		if reason == "" {
			continue
		}
		logPrelaunchSkip(out, d.Ticket.Number, reason, detail)
		decisions[i] = Decision{Ticket: d.Ticket, Action: ActionSkip, Reason: reason}
	}
}

// logPrelaunchSkip writes the one log line of a failed check.
func logPrelaunchSkip(out io.Writer, number int, reason, detail string) {
	if detail != "" {
		reason += ": " + truncateDetail(collapseLines(detail), maxProbeLogDetailBytes)
	}
	logf(out, "dispatch: #%d %s\n", number, reason)
}

// prelaunchSkip runs the checks for one decision in their fixed order and returns
// the skip reason of the first one that fails, with the underlying error text for
// the log line. It returns "" when the decision still qualifies.
func prelaunchSkip(d Decision, filter RepoFilter, currentUser string, planReaderFor func(repo string) planFingerprintReader) (reason, detail string) {
	live, err := prelaunchIssueFn(d.Ticket)
	if err != nil {
		return reasonPrelaunchIssueReadFailed, err.Error()
	}
	switch live.State {
	case issueStateOpen:
	case issueStateClosed:
		return reasonPrelaunchIssueClosed, ""
	default:
		return reasonPrelaunchIssueReadFailed, "unrecognized issue state"
	}
	if held, isHeld := defaultHoldSkip(filter, Ticket{Labels: live.Labels}); isHeld {
		return prelaunchHoldPrefix + held, ""
	}
	if hasLabel(live.Labels, labelWorking) {
		return reasonPrelaunchWorking, ""
	}
	if !solelyAssignedTo(live.Assignees, currentUser) {
		return reasonPrelaunchAssigneesMoved, ""
	}
	if d.Plan != nil {
		got, err := planReaderFor(d.Ticket.Repo)(*d.Plan)
		if err != nil {
			return reasonPrelaunchPlanReadFailed, err.Error()
		}
		if got != d.Plan.Sha256 {
			return reasonPrelaunchPlanChanged, ""
		}
	}
	return "", ""
}
