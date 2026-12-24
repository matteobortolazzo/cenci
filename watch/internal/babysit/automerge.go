package babysit

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/localmode"
)

// Automerge skip/hold reasons (#824). Every stage of the condition chain has
// its own distinct constant -- never collapsed into another -- per
// watch/docs/error-handling.md #446 and watch/docs/go-gotchas.md #598: a
// regression that collapses two failure classes into the same reason string
// must be caught by a content-specific test assertion, not a bare
// true/false check.
const (
	reasonAutomergeDisabled = "automerge disabled (fleet config)"
	reasonNoClosingIssue    = "PR closes no issue"
	reasonLabelUnreadable   = "closing issue labels unreadable"
	reasonLabelMissing      = "ticket lacks automerge:ok"
	reasonNoChecks          = "no CI checks reported"
	reasonRepairPending     = "CI repair pending"
	// reasonRepairWorkerLive (#1457) holds while this PR's ci-repair or
	// merge-repair worker (owned or of unknown ownership) is still running:
	// it may still push, and a merge worker that outlives a clear GitHub read
	// has no other hold. Checked first in the review stage.
	reasonRepairWorkerLive = "branch repair worker still running"
	reasonReviewPending    = "review feedback pending"
	// The four #850 feedback-hold reasons: distinct from reasonReviewPending
	// (an ordinary, resolvable hold) because none of these states can ever
	// resolve on their own -- an unreadable/truncated/unknown/unsupported
	// feedback state holds automerge indefinitely and needs a human merge.
	reasonFeedbackUnreadable  = "review feedback state unreadable"
	reasonFeedbackTruncated   = "review feedback state truncated"
	reasonReviewStateUnknown  = "review feedback state unknown"
	reasonFeedbackUnsupported = "unsupported review feedback type"
	// reasonFeedbackReopened (#885) is a revoked-resolution class, distinct
	// from the plain, resolvable reasonReviewPending: it fires only when a
	// key that was previously in AddressedKeys is reclassified back to
	// pending against fresh GitHub state (a resolved thread reopened, or a
	// dismissed/superseded CHANGES_REQUESTED review became blocking again),
	// never for an ordinary first-time pending key. Carries the reopened
	// key name(s) in Detail (Q2).
	reasonFeedbackReopened = "review feedback reopened"
	reasonDraft            = "PR is a draft"
	reasonMergeableUnknown = "mergeable state unknown"
	reasonNotMergeable     = "PR not mergeable"
	// reasonMergeConflicts and reasonBranchBehind (#995) refine the
	// mergeable stage's catch-all reasonNotMergeable, keyed only on
	// MergeStateStatus (never on Mergeable itself, per the ticket's
	// Assumption): DIRTY (the real-world pairing with Mergeable ==
	// CONFLICTING) yields reasonMergeConflicts; BEHIND yields
	// reasonBranchBehind. Any other non-MERGEABLE state, including an
	// empty/unrecognized MergeStateStatus, still falls back to
	// reasonNotMergeable -- kept as the catch-all so no existing consumer
	// loses its match.
	reasonMergeConflicts = "PR has merge conflicts"
	// reasonBranchBehind (#1475) holds the mergeable stage whenever
	// mergeStateStatus is BEHIND, whatever mergeable says: GitHub reports a branch
	// that must be updated as MERGEABLE + BEHIND, which used to reach `gh pr merge`.
	// The hold clears once the head-pinned branch update (branchupdate.go) lands and
	// the new head's checks are green; an unsupported or exhausted update keeps it
	// until the branch is updated by hand or `cenci babysit reset <pr>` re-arms it.
	reasonBranchBehind = "PR branch is behind base"
	// noteBranchUpdateUnsupported and noteBranchUpdateExhausted (#1475) are the
	// input-needed notes of the two branch-update holds. noteBranchUpdateUnsupported
	// is followed by " (<reason>)". Both lead AutomergeDetail and the
	// babysit-attention launch argument, and are recovered by `cenci babysit reset
	// <pr>` (or by updating the branch by hand).
	noteBranchUpdateUnsupported = "input needed: branch update unsupported"
	noteBranchUpdateExhausted   = "input needed: branch update attempts exhausted"
	reasonHeadSHAUnknown        = "PR head commit SHA unknown"
	reasonNoChanges             = "PR has no changed files"
	reasonDiffTruncated         = "diff file list truncated"
	reasonPolicyUnreadable      = "automerge policy unreadable"
	reasonPolicyAbsent          = "automerge policy absent"
	reasonPolicyMalformed       = "automerge policy malformed"
	// reasonPolicyCapsOverBound (#1706) holds a block whose maxChangedFiles or
	// maxDiffLines is above the bound of the block's own maxSize (S 10/400, M
	// 30/2,000). It names flow/docs/ticket-sizing.md, the table the bounds
	// mirror, so the operator knows where to read the limits. It is a distinct
	// reason from reasonPolicyMalformed: the block parses, its caps just promise
	// more than its size allows.
	reasonPolicyCapsOverBound = "automerge policy caps exceed the maxSize bound (see flow/docs/ticket-sizing.md)"
	// The four #1706 "size" stage holds. reasonSizeMissing: a closing issue's
	// body has no "### Size Estimate:" heading line. reasonSizeAmbiguous: two or
	// more such lines, or a letter that is not exactly S, M or L.
	// reasonSizeExceedsMax: a closing issue's letter is above the effective
	// maxSize. reasonNoSizedClosingIssue: every closing issue is a split parent,
	// so no letter judges the PR.
	reasonSizeMissing           = "ticket size missing"
	reasonSizeAmbiguous         = "ticket size ambiguous"
	reasonSizeExceedsMax        = "ticket size exceeds automerge maxSize"
	reasonNoSizedClosingIssue   = "no sized closing issue"
	reasonTooManyFiles          = "too many changed files"
	reasonTooManyLines          = "too many changed lines"
	reasonProtectedPath         = "touches a protected path"
	reasonMergeMethodDisallowed = "merge method disallowed on repo"
	reasonMergeMethodUnknown    = "repo allowed merge methods unknown"
	// reasonMergeFailed is not part of evaluateAutomerge's pure chain -- it
	// classifies the actual `gh pr merge` attempt runAutomerge makes after a
	// Merge==true verdict, e.g. a branch-protection rejection.
	reasonMergeFailed = "gh pr merge failed"
)

// #854 additions: strict pass-only CI bucket holds, squash-only execution,
// the merge-queue gate, merge execution/verification, detection-read
// pagination truncation, and per-upstream-read tick failures. Each stays its
// own distinct constant per watch/docs/error-handling.md #446 -- never
// collapsed into an existing reason, even though several are conceptually
// related to one already above.
const (
	// automergeCIHold's per-bucket holds (Decisions 1/2, #1129): CI is green
	// when at least one check is "pass" and every other check is "pass" or
	// "skipping" -- a paths-filtered monorepo's skipped, unaffected-project
	// checks must not hold automerge forever. reasonNoChecks (zero checks at
	// all) already exists above and is reused unchanged. These are the
	// remaining buckets the classifier distinguishes individually: fail,
	// pending, cancel (gh 2.97's closed bucket set), an empty bucket string
	// (malformed), and any future/unknown bucket value. reasonCIAllChecksSkipped
	// covers the zero-pass, all-skipping case, distinct from reasonNoChecks.
	reasonCICheckFailed      = "CI check failed"
	reasonCICheckPending     = "CI check pending"
	reasonCICheckCancelled   = "CI check cancelled"
	reasonCIAllChecksSkipped = "all CI checks skipped"
	reasonCIBucketEmpty      = "CI check bucket empty"
	reasonCIBucketUnknown    = "CI check bucket unrecognized"

	// reasonCICheckSetChanged (#1622) holds the "ci" stage of the pre-merge
	// recheck when the multiset of check names differed between two of its
	// settle reads: a fanned-out job or a second workflow registered while the
	// window was open, so the checks that decide the PR may not all exist yet.
	// An ordinary retry-next-tick hold, like reasonCICheckPending: it sets no
	// FailureClass and no needs-input status, and the next tick's recheck
	// settles again. Evaluated before automergeCIHold, so a set change surfaces
	// under this reason even when the new check is itself pending. Only the
	// recheck can produce it: the first pass reads the checks once.
	reasonCICheckSetChanged = "CI check set changed while settling"

	// Squash-only execution (Decision 3): a resolved policy mergeMethod
	// other than "squash" holds here, evaluated before any allowed-merge-
	// methods fetch -- distinct from reasonMergeMethodDisallowed, which is
	// the repo's own settings rejecting the (already-squash) method.
	reasonMergeMethodNotSquash = "merge method is not squash"

	// Merge-queue gate (Decision 4, Q3): an explicit isInMergeQueue or
	// isMergeQueueEnabled true holds under reasonMergeQueueRequired --
	// automerge must never enqueue as a side effect. A probe error or
	// either field left absent (nil, not merely false) holds under
	// reasonMergeQueueUnknown: absence must never be read as "not
	// required".
	reasonMergeQueueRequired = "PR requires the merge queue"
	reasonMergeQueueUnknown  = "merge queue state unknown"

	// reasonHeadSHAChanged is runAutomerge's pre-merge TOCTOU guard (Decision
	// 9): the pre-merge re-evaluation's own fresh `gh pr view` re-fetch
	// reports the PR's current head commit, so a push landing between the
	// first evaluation and the merge attempt is caught here -- distinct
	// from reasonHeadSHAUnknown (an empty SHA at evaluation time) and from
	// a rejected `gh pr merge` (reasonMergeFailed), since this hold happens
	// before the merge command is ever issued at all. #1622 adds a second
	// trigger: the merge-queue probe, which runs after the settle reads,
	// reports a non-empty head commit different from that `gh pr view` head,
	// so a push landing during the settle window is caught the same way.
	reasonHeadSHAChanged = "PR head commit changed since evaluation"

	// Detection-read pagination (#854, pulled in from #862's scope): a
	// cap-exhausted (or otherwise unproven-complete) comments/reviews
	// detection read forces an automerge hold under its own reason --
	// distinct from the pre-existing #850 feedback-resolution truncation
	// reasons (reasonFeedbackTruncated etc.), which cover the separate
	// GraphQL review-thread resolution read, not this detection read.
	reasonCommentsReadTruncated = "PR comments detection read truncated"
	reasonReviewsReadTruncated  = "PR reviews detection read truncated"

	// Ordinary PR discussion (#1472). reasonDiscussionReadTruncated is the
	// discussion twin of the two reasons above: a conversation read that hit
	// its page cap holds, makes no discussion mutation and launches nothing.
	// reasonUpstreamDiscussionUnreadable is its read-failure twin (a gh failure,
	// an undecodable page or a malformed comment object), recorded by tick and
	// by the recheck. reasonReviewWorkerEndedWithoutReceipt holds a launched
	// babysit-review key whose window ended with no valid receipt: it stays
	// pending and launched (no relaunch for the same revision) until
	// `cenci babysit resolve <pr> <key>` or an edit of the comment.
	// reasonStateUnreadable names an undecodable or unreadable state file at
	// arm and in `status`: the supervisor never starts from an empty
	// PendingKeys, and `cenci babysit stop` removes the file (the recovery).
	reasonDiscussionReadTruncated         = "PR discussion detection read truncated"
	reasonUpstreamDiscussionUnreadable    = "PR discussion unreadable"
	reasonReviewWorkerEndedWithoutReceipt = "review worker ended without receipt"
	reasonStateUnreadable                 = "babysit state unreadable"
	// reasonHeadMovedUntrustedReview (#1539) is the PR-level security hold: a
	// babysit-review launch that carried untrusted input (a key outside its
	// trustedKeys, or a launch with no recorded head) ended with the PR head
	// changed. The worker posts and pushes under the maintainer's own identity,
	// so no GitHub-side signal clears it: only an attended host `cenci babysit
	// resolve <pr> head:<sha>` naming State.HeadMoveHold's recorded head does.
	// It blocks automerge and sets needs-input; repair and review launches go on.
	reasonHeadMovedUntrustedReview = "head moved during untrusted review launch"

	// reasonResolutionActorUnauthorized (#862): GitHub reports a thread resolved or
	// a review dismissed/superseded, but the actor is the automation login (the
	// login the supervisor's `gh` reports, which its workers inherit), an unknown
	// actor, or a login that neither authored the item nor has admin/write. The
	// key stays pending in State.ActorHeldKeys and status is needs-input; only an
	// attended host `cenci babysit resolve <pr> comment:<id>|review:<id>` clears it.
	reasonResolutionActorUnauthorized = "review resolution actor not authorized"

	// Post-merge verification (Decisions 5/6): a zero-exit `gh pr merge`
	// followed by a single refetch that does not report MERGED is
	// indeterminate, never success (Q5: one refetch, no polling); a refetch
	// that itself fails to read is a distinct reason from an indeterminate
	// but successfully-read non-MERGED state.
	reasonMergeIndeterminate    = "gh pr merge exited zero but PR is not MERGED"
	reasonMergeVerifyUnreadable = "post-merge verification read failed"
	// reasonMergeHeadMismatch (#897): the post-merge refetch reports MERGED,
	// but its headRefOid is either empty or does not byte-equal the headSHA
	// executeMerge was called with (the same commit --match-head-commit
	// pinned) -- a refetch reporting MERGED is not, by itself, proof that
	// babysit's own merge is what landed; another actor could have merged a
	// different commit in the race between the pre-merge head-SHA validation
	// and this refetch. Covers both the mismatch and the empty-headRefOid
	// case (fail closed per watch/docs/error-handling.md's default-deny
	// rule -- absence is never proof); Detail distinguishes them. Sets no
	// FailureClass: no `gh` transport failure occurred, only a refetch that
	// disproves this was babysit's own merge.
	reasonMergeHeadMismatch = "PR merged at a different head commit"

	// One-decision-per-tick (Decision 7): every enabled automerge tick
	// persists and logs exactly one full decision, including an upstream
	// PR/check/comment/review read failure -- previously these read
	// failures aborted tick() before runAutomerge ever ran, leaving no
	// automerge decision recorded at all for that tick.
	reasonUpstreamPRUnreadable       = "PR view unreadable"
	reasonUpstreamChecksUnreadable   = "CI checks unreadable"
	reasonUpstreamCommentsUnreadable = "PR comments unreadable"
	reasonUpstreamReviewsUnreadable  = "PR reviews unreadable"

	// reasonWorkflowLaunchFailed covers the same one-decision-per-tick gap
	// (Decision 7) for the three launch() call sites in tick() (babysit-
	// attention, ci-repair, babysit-review): a failed workflow dispatch
	// previously returned tick's error without ever recording an automerge
	// decision, leaving a stale decision from the previous tick displayed.
	reasonWorkflowLaunchFailed = "workflow launch failed"

	// reasonLaunchTargetMissing (#1711) replaces reasonWorkflowLaunchFailed on
	// the tick that reaches targetGoneCap, and on every held tick after it that
	// fails to launch for the same cause: the recorded tmux session, or the
	// server on its socket, is gone. It is also State.HoldReason's one value.
	reasonLaunchTargetMissing = "launch target missing"

	// reasonMergeRepairClaudeMissing (#1738) holds a conflicting PR before any
	// capacity permit exists: merge-repair always runs `--agent claude --model
	// opus`, and the injected capability seam reports Claude's merge-repair
	// workflow absent (a disabled Claude, a build without the workflow, or no
	// seam installed). Fixed and path-free. The supervisor rechecks it every
	// tick, so the recovery is enabling Claude or updating cenci; the hold then
	// lifts by itself.
	reasonMergeRepairClaudeMissing = "merge-repair needs claude"
)

// The seven #870 grant-input holds: the pin-drift, fork and missing-pin holds
// sit in the "label" stage, the default-branch holds in the "policy" stage.
const (
	reasonClosingIssuesChanged    = "closing issues changed since arm"
	reasonBaseChanged             = "base branch changed since arm"
	reasonForkPR                  = "PR head is in a different repository"
	reasonCrossRepositoryUnknown  = "PR cross-repository state unknown"
	reasonGrantPinMissing         = "automerge grant pin missing"
	reasonBaseNotDefault          = "PR base is not the default branch"
	reasonDefaultBranchUnreadable = "default branch unreadable"
)

// The two #2039 grant-input holds, both in the "label" stage: a PR that closes
// an issue outside its own repository, or one whose repository cannot be told,
// is merged by a human.
const (
	reasonClosingIssueOtherRepo   = "PR closes an issue in another repository"
	reasonClosingIssueRepoUnknown = "closing issue repository unknown"
)

// The five kill-switch recheck reasons (#886): recheckAutomergeInputs' final
// pre-merge re-read of the fleet automerge.enabled switch (loadFleetSwitch)
// distinguishes each way that re-read can come back disabled -- distinct
// from reasonAutomergeDisabled (the first-pass hold in evaluateAutomerge's
// own "enabled" stage, which never distinguishes *why* it's disabled) so a
// switch that flips (or a config that breaks) strictly between the first
// evaluation and the merge attempt is distinguishable in logs/state from an
// ordinary first-pass disabled tick.
const (
	reasonKillSwitchDisabled         = "fleet automerge switch explicitly disabled"
	reasonKillSwitchConfigMissing    = "fleet automerge config missing"
	reasonKillSwitchConfigUnreadable = "fleet automerge config unreadable"
	reasonKillSwitchConfigMalformed  = "fleet automerge config malformed"
	reasonKillSwitchEnabledAbsent    = "fleet automerge config enabled key absent"
)

// checkSettleReads is how many times the pre-merge recheck reads `gh pr
// checks` before it evaluates the last read (#1622). The default is 3: with
// checkSettleInterval it gives a window of about 40s, enough to cover the few
// seconds a fanned-out job (`needs:`) or a second workflow takes to register,
// on a repository whose status checks cannot be marked required and so has no
// GitHub-side backstop. A value below 1 counts as 1, so a bad value can never
// skip the read. A package var, not config: a config key would let a user
// weaken a merge gate. Only SetCheckSettleForTest changes it.
var checkSettleReads = 3

// checkSettleInterval is the wait between two consecutive settle reads
// (#1622), taken through the sleep seam. The default is 20s: two waits make
// the settle window about 40s, which stays below babysit's 1-minute minimum
// tick interval, so a merge-eligible tick still finishes before the next one is
// due. Only SetCheckSettleForTest changes it.
var checkSettleInterval = 20 * time.Second

// checkSettleVerdict is recheckAutomergeInputs' answer to "did the check set
// stop growing" (#1622). The zero value means "no settle reads happened", which
// is what the first pass carries: it never reads the checks more than once, so
// it can never report a change.
type checkSettleVerdict struct {
	// Reads is how many settle reads ran, always filled by the recheck.
	Reads int
	// Changed is true when the name multiset of some read differed from the
	// read before it. ChangedRead is the first such read, numbered from 1, and
	// Added/Removed are the names that pair gained and lost.
	Changed     bool
	ChangedRead int
	Added       []string
	Removed     []string
}

// detail renders the Changed verdict for the decision's Detail: the read that
// showed the change, then the added and removed check names. Check names are
// untrusted text; the caller passes the result through sanitizeDetail.
func (v checkSettleVerdict) detail() string {
	return fmt.Sprintf("read %d of %d: added %s; removed %s", v.ChangedRead, v.Reads, joinNames(v.Added), joinNames(v.Removed))
}

// joinNames renders names for a Detail: comma-separated, or "none" when empty.
func joinNames(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

// automergeStageKeys is the fixed, ordered set of condition-chain stages
// logLine renders -- independent of the order evaluateAutomerge actually
// reaches them, since a stage not yet reached always renders "-". "queue" is
// #854's new terminal stage (Decision 4): appended last since it is always
// the final gate evaluateAutomerge reaches on an otherwise-passing chain.
// "size" (#1706) sits directly after "policy": the ticket-size stage runs once
// the policy that carries the effective maxSize has resolved, ahead of the
// diff-size caps it tightens.
var automergeStageKeys = []string{"enabled", "label", "ci", "review", "mergeable", "headsha", "policy", "size", "files", "filecap", "lines", "protected", "method", "queue"}

// conditionResult records one evaluated stage of the automerge condition
// chain, for the full-verdict log line and for State persistence (the
// supervisor's detached mode has no stdout, so the decision must survive a
// save/load round trip -- #824 Assumption).
type conditionResult struct {
	Key     string `json:"key"`
	Reached bool   `json:"reached"`
	Pass    bool   `json:"pass"`
}

// automergeDecision is evaluateAutomerge's pure verdict, plus the PR number
// runAutomerge fills in for logLine.
type automergeDecision struct {
	PR     string
	Merge  bool
	Reason string
	// Detail is the underlying `gh` failure output for a hold, when
	// available (e.g. a rejected merge's combined output, or a wrapped
	// fetch error's message) -- purely diagnostic, layered onto the stable
	// Reason constant rather than replacing it, so the reason string a
	// caller matches on never changes shape.
	Detail     string
	Conditions []conditionResult
	// SkippedChecks is the number of "skipping"-bucket checks counted at
	// evaluation time (#1129 AC 11) -- purely diagnostic, rendered as a
	// "(skipped=N)" suffix on the "ci" stage of conditionBracket when
	// non-zero, so an operator can see at a glance how many paths-filtered
	// checks were treated as pass-like. Not persisted onto State (no
	// stateSchemaVersion bump): both consumers (logLine, the post-merge
	// attribution comment) render from the live decision, never from
	// State.AutomergeConditions.
	SkippedChecks int
	// FailureClass is the orthogonal "cause" axis to Reason's "site" axis
	// (#886): which kind of underlying `gh` failure (command/timeout/
	// cancelled/truncated/parse) produced this decision, via
	// classifyGhFailure, when the hold stemmed from a `gh` failure at all.
	// "" for every ordinary condition-chain hold and every clean merge.
	FailureClass string
	// Recover (#1711) is the command that gets a held decision unstuck. logLine
	// ends the line with `; recover: <command>` when it is set, and renders
	// every other line exactly as before. Only the launch-target failures set
	// it; it is not persisted, because the hold's own detail carries the command.
	Recover string
}

// logLine renders one line per tick, avoiding the " skip:" / " dispatch "
// substrings lazyboards classifies decision lines on (mainsync.go:217-219's
// rule applied to this new log line). Detail renders on both the merged and
// held branches (#886) -- a confirmed merge can still carry a diagnostic
// Detail (e.g. a nonzero `gh pr merge` exit the post-merge refetch
// overrode), and it must not be silently dropped just because the verdict
// was ultimately a success. FailureClass renders as " class=<class>" inside
// the bracketed condition-chain segment, only when non-empty.
func (d automergeDecision) logLine() string {
	verdict := "merged"
	if !d.Merge {
		verdict = "held: " + d.Reason
	}
	if d.Detail != "" {
		verdict += " (" + d.Detail + ")"
	}
	line := fmt.Sprintf("babysit: automerge PR #%s %s %s", d.PR, verdict, d.conditionBracket())
	if d.Recover != "" {
		line += "; recover: " + d.Recover
	}
	return line
}

// conditionBracket renders the bracketed condition-chain segment shared by
// logLine above and the post-merge attribution comment (#1049): every stage
// in automergeStageKeys order, plus the " class=<class>" suffix when
// FailureClass is non-empty. Extracted so the durable record left on the PR
// and the line written to the operator's log are the same rendering rather
// than two independently-drifting ones.
//
// The "ci" stage additionally grows a "(skipped=N)" suffix (#1129 AC 11)
// when the rendered symbol is not "-" (the stage was actually reached) AND
// SkippedChecks > 0 -- gated on the rendered symbol, not merely on the field
// being non-zero, so a SkippedChecks value computed once at the top of
// evaluateAutomerge (before an earlier stage like "label" ever reaches "ci"
// at all) never leaks onto an unreached "ci=-" stage.
func (d automergeDecision) conditionBracket() string {
	parts := make([]string, len(automergeStageKeys))
	for i, k := range automergeStageKeys {
		symbol := conditionSymbol(d.Conditions, k)
		if k == "ci" && symbol != "-" && d.SkippedChecks > 0 {
			symbol += fmt.Sprintf("(skipped=%d)", d.SkippedChecks)
		}
		parts[i] = k + "=" + symbol
	}
	bracket := strings.Join(parts, " ")
	if d.FailureClass != "" {
		bracket += " class=" + d.FailureClass
	}
	return "[" + bracket + "]"
}

// conditionSymbol renders "yes"/"no"/"-" for key: "-" when the stage was
// never reached (short-circuited by an earlier failing stage).
func conditionSymbol(conds []conditionResult, key string) string {
	for _, c := range conds {
		if c.Key != key {
			continue
		}
		if !c.Reached {
			return "-"
		}
		if c.Pass {
			return "yes"
		}
		return "no"
	}
	return "-"
}

// automergeInputs is the full, explicit input to evaluateAutomerge -- mirrors
// dispatch.Decide's Inputs discipline (decide.go:38-49): every field a pure
// decision needs, no hidden I/O.
type automergeInputs struct {
	Enabled bool

	// ClosingIssues are the numbers of the closing issues in the PR's own
	// repository (#2039). OtherRepoIssues and UnknownRepoIssues are the other
	// closing references: any entry holds, and no label or body is read for it.
	ClosingIssues     []int
	OtherRepoIssues   []int
	UnknownRepoIssues []int
	IssueLabels       map[int][]string
	// IssueBodies (#1706) are the closing issues' bodies from the same `gh issue
	// view` call as IssueLabels (so LabelsErr covers both). The size stage reads
	// only the "### Size Estimate:" heading and the Bound line under it. A body is
	// untrusted input: nothing from it reaches Detail.
	IssueBodies map[int]string
	LabelsErr   error

	// #870 grant inputs: Pin is State.AutomergePin (nil: no pin), BaseRef the
	// observed base, IsCrossRepository the observed fork state (nil: absent),
	// DefaultBranch/DefaultBranchErr the repository's default branch read.
	Pin               *automergePin
	BaseRef           string
	IsCrossRepository *bool
	DefaultBranch     string
	DefaultBranchErr  error

	RepairPending bool
	// RepairWorkerLive (#1457) is this tick's pane inventory verdict: a live
	// ci-repair or merge-repair worker for this PR. Never stored.
	RepairWorkerLive bool
	PendingKeys      []string
	// FeedbackHold is the feedback-resolution verdict for this evaluation
	// pass -- reconcileFeedback's (tick's own mutating resolution pass) or
	// revalidateFeedback's (the pre-merge recheck's read-only pass, #885):
	// one of the five feedback-hold reason constants (unreadable, truncated,
	// unknown, unsupported, or reopened) when GitHub's review-feedback state
	// -- across both PendingKeys and previously-AddressedKeys -- fails to
	// positively confirm resolution, "" when clean. It is checked after
	// RepairPending and before len(PendingKeys) so a fail-closed feedback
	// state never masquerades as the ordinary reasonReviewPending hold. Both
	// callers reread authoritative GitHub state fresh for their own pass --
	// neither ever carries a stale verdict forward from an earlier pass
	// (#885: the pre-merge recheck previously carried the first pass's
	// already-computed verdict, which let a PR merge with feedback reopened
	// strictly between the two passes). FeedbackDetail is the raw,
	// unsanitized diagnostic string -- like LabelsErr/PolicyErr/
	// AllowedMethodsErr below, it is sanitized exactly once, inside
	// evaluateAutomerge, not at this struct's construction site.
	FeedbackHold   string
	FeedbackDetail string

	IsDraft   bool
	Mergeable string
	// MergeStateStatus (#995) refines the mergeable stage's reason when
	// Mergeable != "MERGEABLE": see reasonMergeConflicts/reasonBranchBehind
	// above. Never consulted when Mergeable == "UNKNOWN" -- that check stays
	// ordered ahead of it, untouched. When Mergeable == "MERGEABLE" only BEHIND
	// is consulted (#1475).
	MergeStateStatus string
	// HeadRefOID is the PR's head commit SHA at the moment the condition
	// chain was evaluated -- runAutomerge pins `gh pr merge` to this exact
	// value via --match-head-commit (the TOCTOU guard). An empty value here
	// (e.g. a transient `gh pr view` gap) would make `gh` silently omit
	// --match-head-commit's expectedHeadOid from the merge mutation, so the
	// TOCTOU guard must fail closed rather than merge unpinned.
	HeadRefOID string

	ChangedFiles int
	Additions    int
	Deletions    int
	Files        []string

	// PolicyErr is set when fetchPolicy itself failed (unreadable/non-JSON).
	// PolicyReason is set by resolvePolicy when Policy is nil for a reason
	// other than "not fetched yet" (absent or malformed) -- runAutomerge's
	// lazy-fetch loop uses the absence of both plus a nil Policy as its
	// "policy stage not yet reached" sentinel.
	PolicyErr    error
	PolicyReason string
	Policy       *effectivePolicy

	MergeMethod       string
	AllowedMethods    map[string]bool
	AllowedMethodsErr error

	// Checks is automergeCIHold's input (#854, #1129): unlike ciStatus()
	// (babysit.go), the pre-collapsed verdict that feeds BlocksClose (#787)
	// and keeps its own, separately-evolving semantics, Checks carries every
	// check bucket so automergeCIHold can distinguish fail/pending/cancel/
	// empty/unknown buckets individually (treating skipping as pass-like)
	// instead of collapsing them into a single "not green" reason. In the
	// pre-merge recheck it is the last of the settle reads (#1622).
	Checks []check
	// CheckSettle is the recheck's settle verdict (#1622): zero on the first
	// pass, filled by recheckAutomergeInputs. A Changed verdict holds the "ci"
	// stage under reasonCICheckSetChanged before Checks is classified.
	CheckSettle checkSettleVerdict

	// Merge-queue gate inputs (#854, Q3): pointer fields so an absent
	// GraphQL field is distinguishable from an explicit false
	// (dispatch/config.go:102-123's absent-vs-false pattern) -- an absent
	// isInMergeQueue/isMergeQueueEnabled must never be read as "not
	// required". QueueProbed disambiguates runAutomerge's lazy-fetch "not
	// yet probed" trial sentinel (QueueProbed == false, both fields still
	// zero) from a probe that has genuinely run and come back with nothing
	// (QueueProbed == true, both fields nil) -- a real GraphQL response
	// shaped like {"pullRequest":null} (deleted/renumbered/inaccessible PR,
	// transient null-propagation, zero exit, no top-level errors[]) decodes
	// to exactly that same both-nil shape, and without this flag it would
	// be indistinguishable from "queue stage not yet reached" and pass
	// through as if the probe had never run at all.
	QueueInMergeQueue *bool
	QueueEnabled      *bool
	QueueErr          error
	QueueProbed       bool
	// QueueHeadRefOID (#1622) is the head commit the merge-queue probe
	// reported. The recheck's probe runs after its settle reads, so a value
	// that is non-empty and differs from HeadRefOID means the head moved during
	// the settle window. Empty when the probe failed or reported none: that
	// never holds on its own, `--match-head-commit` still pins the merge.
	QueueHeadRefOID string

	// Detection-read completeness (#854): false when the comments or
	// reviews detection read hit its pagination cap while still returning
	// full pages (or otherwise could not be proven complete) -- forces
	// reasonCommentsReadTruncated/reasonReviewsReadTruncated rather than
	// silently treating a partial detection read as complete.
	CommentsComplete bool
	ReviewsComplete  bool
	// DiscussionComplete (#1472) is the same signal for the PR conversation
	// read; it is checked right after ReviewsComplete.
	DiscussionComplete bool
}

// automergeCIHold classifies checks under the #1129 relaxed-skipping rule
// (Decisions 1/2): CI is green when at least one check is "pass" and every
// other check is "pass" or "skipping" -- a paths-filtered monorepo's
// skipped, unaffected-project checks must not hold automerge forever.
// Otherwise, buckets are scanned in the order checks appear treating
// "skipping" as pass-like (never itself a holding bucket), and the first
// genuinely non-pass bucket found wins its own distinct reason -- unlike
// ciStatus's severity-priority ordering (fail beats pending), automerge's
// contract denies on ANY non-pass/non-skipping bucket, so first-found-in-
// order is the simplest, most predictable contract to specify and test. An
// empty checks slice reuses the existing reasonNoChecks ("no CI checks
// reported") rather than a new constant; a zero-pass, all-skipping set holds
// under its own distinct reasonCIAllChecksSkipped instead.
func automergeCIHold(checks []check) string {
	if len(checks) == 0 {
		return reasonNoChecks
	}
	tally := countBuckets(checks)
	if tally.Pass >= 1 && tally.Pass+tally.Skipping == tally.Total {
		return ""
	}
	for _, c := range checks {
		switch c.Bucket {
		case "pass":
			continue
		case "skipping":
			continue
		case "fail":
			return reasonCICheckFailed
		case "pending":
			return reasonCICheckPending
		case "cancel":
			return reasonCICheckCancelled
		case "":
			return reasonCIBucketEmpty
		default:
			return reasonCIBucketUnknown
		}
	}
	// Every check is "skipping" (zero "pass") -- the green rule above
	// requires at least one pass, so this loop falls through here rather
	// than returning a per-bucket reason: distinct from reasonNoChecks
	// (zero checks at all).
	return reasonCIAllChecksSkipped
}

// automergeQueueHold classifies the merge-queue GraphQL probe's result
// under Decision 4 (Q3): an explicit isInMergeQueue or isMergeQueueEnabled
// true holds under reasonMergeQueueRequired (automerge must never enqueue
// as a side effect); a probe error holds under reasonMergeQueueUnknown; and
// a probe result with exactly one of the two fields nil (a malformed/partial
// GraphQL response) also holds under reasonMergeQueueUnknown -- absence is
// never read as "not required".
//
// Both fields nil with no error is ambiguous by itself: it's both
// runAutomerge's lazy-fetch "not yet probed" trial sentinel (mirroring the
// policy/allowed-methods absent-sentinel pattern) AND the shape a genuine
// GraphQL response with a null pullRequest decodes to (deleted/renumbered/
// inaccessible PR, transient null-propagation, zero exit, no top-level
// errors[]). probed disambiguates the two: probed == false means the
// lazy-fetch loop hasn't triggered the probe yet, so this passes through
// (the loop reads that as "every earlier stage passed" and fetches for
// real); probed == true means the probe genuinely ran and came back with
// nothing, which must hold under reasonMergeQueueUnknown rather than pass
// through as if the probe had never run (#854 fix -- previously both cases
// were indistinguishable and a genuinely-probed null response silently
// passed as if the probe were still pending).
func automergeQueueHold(inQueue, enabled *bool, err error, probed bool) string {
	if err != nil {
		return reasonMergeQueueUnknown
	}
	if inQueue == nil && enabled == nil {
		if !probed {
			return ""
		}
		return reasonMergeQueueUnknown
	}
	if inQueue == nil || enabled == nil {
		return reasonMergeQueueUnknown
	}
	if *inQueue || *enabled {
		return reasonMergeQueueRequired
	}
	return ""
}

// formatIssues renders an issue set for a drift Detail: "#9, #12", or "none"
// for an empty set.
func formatIssues(issues []int) string {
	if len(issues) == 0 {
		return "none"
	}
	parts := make([]string, len(issues))
	for i, n := range issues {
		parts[i] = "#" + strconv.Itoa(n)
	}
	return strings.Join(parts, ", ")
}

// automergeGrantHold is the #870 label-stage grant check, pure so runAutomerge
// and recheckAutomergeInputs can ask it before spending a label fetch. It
// returns the hold reason and its sanitized Detail, or "" when the grant inputs
// are intact. Order: fork state unknown, fork, closing issue in another
// repository, closing issue of unknown repository (#2039), no pin, closing
// issues drifted, base drifted. The fork and repository checks need no pin, and
// the repository checks come first so the PR reports the real cause instead of a
// pin difference. The drift checks run ahead of reasonNoClosingIssue so a pin
// taken with no closing issue followed by a PR that later adds one reads as
// drift. Both sets are compared normalized (sorted, de-duplicated) without
// reordering the caller's slices. A repository or drift Detail leads with the
// recovery, so sanitizeDetail's length cut can only drop trailing values, never
// the instruction.
func automergeGrantHold(in automergeInputs) (reason, detail string) {
	switch {
	case in.IsCrossRepository == nil:
		return reasonCrossRepositoryUnknown, ""
	case *in.IsCrossRepository:
		return reasonForkPR, ""
	case len(in.OtherRepoIssues) > 0:
		return reasonClosingIssueOtherRepo, sanitizeDetail(fmt.Sprintf("merge by hand: closes %s in another repository", formatIssues(in.OtherRepoIssues)))
	case len(in.UnknownRepoIssues) > 0:
		return reasonClosingIssueRepoUnknown, sanitizeDetail("merge by hand: repository unknown for " + formatIssues(in.UnknownRepoIssues))
	case in.Pin == nil:
		return reasonGrantPinMissing, ""
	}
	pinned, observed := normalizeIssues(in.Pin.ClosingIssues), normalizeIssues(in.ClosingIssues)
	if !slices.Equal(pinned, observed) {
		return reasonClosingIssuesChanged, sanitizeDetail(fmt.Sprintf("merge by hand: pinned %s, observed %s", formatIssues(pinned), formatIssues(observed)))
	}
	if in.BaseRef != in.Pin.BaseRef {
		return reasonBaseChanged, sanitizeDetail(fmt.Sprintf("merge by hand: pinned base %s, observed base %s", in.Pin.BaseRef, in.BaseRef))
	}
	return "", ""
}

// evaluateAutomerge is pure: identical automergeInputs yield an identical
// automergeDecision, no I/O. It follows the condition chain's exact order
// (see the plan's "Condition chain" section) and returns the first failing
// stage's reason -- mirrors dispatch.Decide's first-failing-gate-wins
// discipline (decide.go:51-53).
func evaluateAutomerge(in automergeInputs) automergeDecision {
	var conds []conditionResult
	// Computed once, up front, so both the "held" and "merged" return paths
	// below carry the same diagnostic count (#1129 AC 11) -- independent of
	// which stage the chain actually reaches, since a hold at an earlier
	// stage (e.g. "label") must still render "ci=-" with no suffix via
	// conditionBracket's own reached-symbol gate, not by this value being
	// zero.
	skipped := countBuckets(in.Checks).Skipping
	fail := func(key, reason string) automergeDecision {
		conds = append(conds, conditionResult{Key: key, Reached: true, Pass: false})
		return automergeDecision{Merge: false, Reason: reason, Conditions: conds, SkippedChecks: skipped}
	}
	pass := func(key string) {
		conds = append(conds, conditionResult{Key: key, Reached: true, Pass: true})
	}

	// 1. automerge.enabled (fleet).
	if !in.Enabled {
		return fail("enabled", reasonAutomergeDisabled)
	}
	pass("enabled")

	// 2. Grant inputs intact (#870): no fork, a pin, no closing-issue or base
	// drift -- then closing issues exist; labels (and bodies, one fetch) readable;
	// all carry automerge:ok. The grant holds live in this stage rather than in a
	// stage key of their own.
	if reason, detail := automergeGrantHold(in); reason != "" {
		d := fail("label", reason)
		d.Detail = detail
		return d
	}
	if len(in.ClosingIssues) == 0 {
		return fail("label", reasonNoClosingIssue)
	}
	if in.LabelsErr != nil {
		d := fail("label", reasonLabelUnreadable)
		d.Detail = sanitizeDetail(in.LabelsErr.Error())
		return d
	}
	for _, issue := range in.ClosingIssues {
		if !hasAutomergeOK(in.IssueLabels[issue]) {
			return fail("label", reasonLabelMissing)
		}
	}
	pass("label")

	// 3. CI (Decisions 1/2, #854, relaxed by #1129): green when at least one
	// check is "pass" and every other check is "pass" or "skipping";
	// fail/pending/cancel/empty/unknown buckets each hold under their own
	// distinct reason via automergeCIHold. #1622: a check set that changed
	// between the recheck's settle reads is judged first, so it always surfaces
	// under its own reason, even when the new check is pending.
	if in.CheckSettle.Changed {
		d := fail("ci", reasonCICheckSetChanged)
		d.Detail = sanitizeDetail(in.CheckSettle.detail())
		return d
	}
	if hold := automergeCIHold(in.Checks); hold != "" {
		return fail("ci", hold)
	}
	pass("ci")

	// 4. no live branch repair worker && !RepairPending && detection reads
	// proven complete && no feedback hold && len(PendingKeys) == 0.
	if in.RepairWorkerLive {
		return fail("review", reasonRepairWorkerLive)
	}
	if in.RepairPending {
		return fail("review", reasonRepairPending)
	}
	// #854: a comments/reviews detection read that could not be proven
	// complete (pagination cap exhausted, or otherwise unproven) forces a
	// hold under its own distinct reason -- checked before the ordinary
	// feedback-hold/PendingKeys checks, since an incomplete read means
	// PendingKeys itself may be missing entries GitHub actually reports.
	if !in.CommentsComplete {
		return fail("review", reasonCommentsReadTruncated)
	}
	if !in.ReviewsComplete {
		return fail("review", reasonReviewsReadTruncated)
	}
	if !in.DiscussionComplete {
		return fail("review", reasonDiscussionReadTruncated)
	}
	// #850: FeedbackHold is checked before the ordinary PendingKeys check so
	// an unreadable/truncated/unknown/unsupported feedback state is never
	// collapsed into the resolvable reasonReviewPending hold.
	if in.FeedbackHold != "" {
		d := fail("review", in.FeedbackHold)
		d.Detail = sanitizeDetail(in.FeedbackDetail)
		return d
	}
	if len(in.PendingKeys) != 0 {
		return fail("review", reasonReviewPending)
	}
	pass("review")

	// 5. !isDraft; mergeable == MERGEABLE.
	if in.IsDraft {
		return fail("mergeable", reasonDraft)
	}
	if in.Mergeable == "UNKNOWN" {
		return fail("mergeable", reasonMergeableUnknown)
	}
	if in.Mergeable != "MERGEABLE" {
		// #995: refine the reason by MergeStateStatus alone -- never by
		// Mergeable itself, so an empty/unrecognized status still falls
		// back to the generic reasonNotMergeable (the regression case the
		// plan's Assumption pins).
		switch in.MergeStateStatus {
		case "DIRTY":
			return fail("mergeable", reasonMergeConflicts)
		case mergeStateBehind:
			return fail("mergeable", reasonBranchBehind)
		default:
			return fail("mergeable", reasonNotMergeable)
		}
	}
	// #1475: a MERGEABLE PR that is BEHIND its base still holds. Only the
	// mergeStateStatus is consulted, so every other state of a mergeable PR (CLEAN,
	// UNSTABLE, HAS_HOOKS, BLOCKED, or none) passes as before.
	if in.MergeStateStatus == mergeStateBehind {
		return fail("mergeable", reasonBranchBehind)
	}
	pass("mergeable")

	// 5b. The head commit SHA the merge will be pinned to (--match-head-
	// commit) must actually be known -- an empty value would make `gh`
	// silently drop the pin instead of failing closed.
	if in.HeadRefOID == "" {
		return fail("headsha", reasonHeadSHAUnknown)
	}
	pass("headsha")

	// 6. changedFiles > 0; len(files) == changedFiles (no gh truncation).
	if in.ChangedFiles <= 0 {
		return fail("files", reasonNoChanges)
	}
	if len(in.Files) != in.ChangedFiles {
		return fail("files", reasonDiffTruncated)
	}
	pass("files")

	// 7. Default-branch base (#870), ahead of any policy fetch so a non-default
	// base's .cenci/config.json is never read: a failed or empty default-branch
	// read holds (an unread value is never a match), then the base must equal it
	// exactly. An empty DefaultBranch with no error is also runAutomerge's "not
	// fetched yet" sentinel, so a caller that forgets the fetch still holds.
	if in.DefaultBranchErr != nil {
		d := fail("policy", reasonDefaultBranchUnreadable)
		d.Detail = sanitizeDetail(in.DefaultBranchErr.Error())
		d.FailureClass = classifyGhFailure(in.DefaultBranchErr)
		return d
	}
	if in.DefaultBranch == "" {
		return fail("policy", reasonDefaultBranchUnreadable)
	}
	if in.BaseRef != in.DefaultBranch {
		return fail("policy", reasonBaseNotDefault)
	}

	// Policy fetch/resolve.
	if in.PolicyErr != nil {
		d := fail("policy", reasonPolicyUnreadable)
		d.Detail = sanitizeDetail(in.PolicyErr.Error())
		return d
	}
	if in.Policy == nil {
		reason := in.PolicyReason
		if reason == "" {
			reason = reasonPolicyAbsent
		}
		return fail("policy", reason)
	}
	pass("policy")

	// 7b. Ticket size (#1706). Every closing issue's body must carry exactly one
	// "### Size Estimate:" line with a letter within the effective maxSize; a split
	// parent (a tracking epic that ships no PR of its own) is exempt and judges
	// nothing. The first unusable or oversized issue, in ClosingIssues order, holds.
	// The Detail carries only the issue number and the validated letters: a body is
	// untrusted input and never reaches it. An effective maxSize that is not "S" or
	// "M" ranks 0, so every letter exceeds it and the stage holds (default-deny).
	maxRank := sizeRank(in.Policy.MaxSize)
	maxLabel := in.Policy.MaxSize
	if maxRank == 0 {
		maxLabel = "unknown"
	}
	smallest := ""
	for _, issue := range in.ClosingIssues {
		size, reason := parseTicketSize(in.IssueBodies[issue])
		if reason != "" {
			d := fail("size", reason)
			d.Detail = fmt.Sprintf("#%d", issue)
			return d
		}
		if size.SplitParent {
			continue
		}
		if sizeRank(size.Letter) > maxRank {
			d := fail("size", reasonSizeExceedsMax)
			d.Detail = fmt.Sprintf("#%d is %s; maxSize %s", issue, size.Letter, maxLabel)
			return d
		}
		if smallest == "" || sizeRank(size.Letter) < sizeRank(smallest) {
			smallest = size.Letter
		}
	}
	if smallest == "" {
		return fail("size", reasonNoSizedClosingIssue)
	}
	pass("size")

	// 8. Diff-size caps. The file-count cap gets its own "filecap" key,
	// distinct from stage 6's "files" (changedFiles > 0 && no truncation):
	// reusing "files" here would let stage 6's earlier passing entry win in
	// conditionSymbol's first-match lookup, rendering "files=yes" on a hold
	// this stage actually produced. #1706: each cap is the smaller of the
	// policy's and the bound of the smallest ticket letter (a PR closing an S
	// ticket never uses an M repo's larger caps); the Detail names the ticket
	// bound only when it is strictly the tighter one.
	ticketBound := sizeBounds[smallest]
	maxFiles, filesDetail := in.Policy.MaxChangedFiles, ""
	if ticketBound.files < maxFiles {
		maxFiles = ticketBound.files
		filesDetail = fmt.Sprintf("%s ticket bound: <= %d changed files", smallest, ticketBound.files)
	}
	maxLines, linesDetail := in.Policy.MaxDiffLines, ""
	if ticketBound.lines < maxLines {
		maxLines = ticketBound.lines
		linesDetail = fmt.Sprintf("%s ticket bound: <= %d changed lines", smallest, ticketBound.lines)
	}
	if in.ChangedFiles > maxFiles {
		d := fail("filecap", reasonTooManyFiles)
		d.Detail = filesDetail
		return d
	}
	pass("filecap")
	if in.Additions+in.Deletions > maxLines {
		d := fail("lines", reasonTooManyLines)
		d.Detail = linesDetail
		return d
	}
	pass("lines")

	// 9. No changed file matches a protected-path glob.
	for _, f := range in.Files {
		for _, p := range in.Policy.ProtectedPaths {
			matched, err := matchesProtected(p, f)
			if err != nil || matched {
				// A malformed pattern here is defensive-only: resolvePolicy
				// already rejects empty patterns as reasonPolicyMalformed
				// before an effectivePolicy is ever produced. Default-deny
				// per watch/docs/error-handling.md rather than silently
				// ignore a matcher error.
				return fail("protected", reasonProtectedPath)
			}
		}
	}
	pass("protected")

	// 10. Squash-only execution (Decision 3, #854): mergeMethod stays
	// readable for configuration compatibility, but only "squash" ever
	// executes -- any other resolved policy mergeMethod holds here, before
	// any allowed-merge-methods fetch, so a non-squash policy costs zero
	// extra gh calls beyond the policy fetch itself.
	if in.MergeMethod != "squash" {
		return fail("method", reasonMergeMethodNotSquash)
	}
	if in.AllowedMethodsErr != nil {
		d := fail("method", reasonMergeMethodUnknown)
		d.Detail = sanitizeDetail(in.AllowedMethodsErr.Error())
		return d
	}
	if !in.AllowedMethods["squash"] {
		return fail("method", reasonMergeMethodDisallowed)
	}
	pass("method")

	// 11. Merge-queue gate (Decision 4, #854): terminal stage, evaluated
	// only once every earlier stage has passed -- a lazy GraphQL probe
	// plugs into runAutomerge's fetch loop the same way policy/allowed-
	// methods do.
	if hold := automergeQueueHold(in.QueueInMergeQueue, in.QueueEnabled, in.QueueErr, in.QueueProbed); hold != "" {
		return fail("queue", hold)
	}
	pass("queue")

	return automergeDecision{Merge: true, Reason: "", Conditions: conds, SkippedChecks: skipped}
}

// detailMaxLen bounds sanitizeDetail's output length in bytes. Truncation
// itself is rune-boundary-safe (see sanitizeDetail) so a multi-byte UTF-8
// character straddling this cutoff is never split mid-encoding.
const detailMaxLen = 200

// sanitizeDetail collapses every C0 control character (not just "\n") and
// truncates detail to a bounded length before it's assigned onto
// automergeDecision.Detail -- Detail is raw `gh` failure output, unbounded
// and potentially multi-line, but it feeds into logLine's single-line-per-
// tick format that downstream tooling (lazyboards) substring-classifies,
// and it's also persisted onto State. Stripping "\n" alone left "\r" and
// other control bytes (form feed, vertical tab, ANSI escape sequences, ...)
// free to break that one-line contract or corrupt the persisted state file;
// every rune below 0x20, plus DEL (0x7f), is replaced with a single space.
func sanitizeDetail(detail string) string {
	return sanitizeBounded(detail, detailMaxLen)
}

// workerNoteMaxLen bounds the supervisor's own recovery notes in Detail
// (#1457). They are longer than detailMaxLen allows for raw `gh` output, and
// the instruction they carry must survive whole; the bound still caps the
// session name a note echoes.
const workerNoteMaxLen = 1024

// sanitizeBounded is sanitizeDetail with an explicit byte bound.
func sanitizeBounded(detail string, maxLen int) string {
	var sb strings.Builder
	sb.Grow(len(detail))
	for _, r := range detail {
		if r < 0x20 || r == 0x7f {
			sb.WriteByte(' ')
			continue
		}
		sb.WriteRune(r)
	}
	sanitized := sb.String()
	if len(sanitized) > maxLen {
		// Walk back from the byte cutoff to the nearest rune start so a
		// multi-byte UTF-8 character straddling maxLen is never split
		// mid-encoding in the persisted state file or log line.
		cut := maxLen
		for cut > 0 && !utf8.RuneStart(sanitized[cut]) {
			cut--
		}
		sanitized = sanitized[:cut] + "..."
	}
	return sanitized
}

// hasAutomergeOK reports whether labels contains the automerge:ok grant.
func hasAutomergeOK(labels []string) bool {
	for _, l := range labels {
		if l == "automerge:ok" {
			return true
		}
	}
	return false
}

// -- policy types and resolution (#824) --------------------------------------

// policyBlock is one on-disk "automerge" block (top-level or per-project).
// MaxChangedFiles/MaxDiffLines are pointer fields so an absent or explicit
// non-positive value is distinguishable from a legitimately small cap and
// treated as malformed (per dispatch/config.go:102-123's pointer-field
// pattern and the plan's Assumption on per-field default-deny).
type policyBlock struct {
	ProtectedPaths  []string `json:"protectedPaths"`
	MaxChangedFiles *int     `json:"maxChangedFiles"`
	MaxDiffLines    *int     `json:"maxDiffLines"`
	MergeMethod     string   `json:"mergeMethod"`
	// MaxSize (#1706) is raw JSON so a wrong type (a number, an array) or a
	// literal null is validated by the block, never by the whole-file decode: a
	// typed string field would fail the file as "automerge policy unreadable"
	// for a bad value, or fold null into "absent" (watch/docs/go-gotchas.md). An
	// absent key (len 0) resolves to "S"; a present value must be exactly "S" or
	// "M".
	MaxSize json.RawMessage `json:"maxSize"`
}

// projectPolicy is one entry of the repo config's "projects" array, scoped to
// what resolvePolicy needs: the project's path prefix and its own automerge
// block (nil when the project sets none).
type projectPolicy struct {
	Slug      string       `json:"slug"`
	Path      string       `json:"path"`
	Automerge *policyBlock `json:"automerge"`
}

// repoConfigFile is the base-ref .cenci/config.json shape resolvePolicy reads.
// It deliberately has no configVersion field: policy evaluation ignores the
// stamp, so a missing, older or newer value resolves identically (#841). Any
// change to how policy is interpreted may only add protection; removing
// protection needs a new explicit key (docs/autonomous-loop.md §3). A lagging
// stamp is reported only by the advisory SessionStart nudge and /cenci:maintain.
type repoConfigFile struct {
	Automerge *policyBlock    `json:"automerge"`
	Projects  []projectPolicy `json:"projects"`
}

// effectivePolicy is the fully-resolved, validated policy resolvePolicy
// produces for a specific set of changed files.
type effectivePolicy struct {
	ProtectedPaths  []string
	MaxChangedFiles int
	MaxDiffLines    int
	MergeMethod     string
	// MaxSize is the resolved, validated ticket size ("S" or "M"): the most
	// restrictive across the blocks that apply to the PR's files (#1706).
	MaxSize string
}

// sizeBound is one row of flow/docs/ticket-sizing.md's size table: the changed
// file and changed line bounds a PR of that size stays within.
type sizeBound struct{ files, lines int }

// sizeBounds mirrors the S and M bound lines of flow/docs/ticket-sizing.md
// ("The bound lines, verbatim"; the doc's author note lists this file as a
// mirror): S 10 files / 400 lines, M 30 / 2,000. The two numbers each size
// permits are the only copy of them in the gate: a change to the table changes
// them here together with scripts/pr-size.sh and .cenci/config.json. L has no
// row: it is never automergeable, so it is neither a valid maxSize nor a letter
// that can reach the ticket-bound caps (sizeRank still ranks it above both).
var sizeBounds = map[string]sizeBound{
	"S": {files: 10, lines: 400},
	"M": {files: 30, lines: 2000},
}

// sizeRank orders the size letters S < M < L as 1 < 2 < 3. Any other value,
// including "", ranks 0: below every real size, so a comparison "letter above the
// limit" holds for an unknown limit instead of passing.
func sizeRank(letter string) int {
	switch letter {
	case "S":
		return 1
	case "M":
		return 2
	case "L":
		return 3
	}
	return 0
}

// ticketSize is parseTicketSize's result for one closing issue body.
type ticketSize struct {
	// Letter is the validated "S", "M" or "L".
	Letter string
	// SplitParent is true when the line right after the heading is a Bound line
	// carrying the split-parent reason: a tracking epic that ships no PR of its
	// own, which is exempt from judging the PR.
	SplitParent bool
}

// sizeHeadingPrefix opens the one line a ticket body's size is read from, and
// splitParentMarker is the start of the exact reason flow/docs/ticket-sizing.md
// "Split parents" writes into a split parent's Bound line.
const (
	sizeHeadingPrefix = "### Size Estimate:"
	boundLinePrefix   = "Bound:"
	splitParentMarker = "split parent: a tracking epic that ships no PR of its own"
)

// parseTicketSize reads a closing issue body's size, strictly (#1706): the body
// must hold exactly one line that starts with "### Size Estimate:" (a trailing
// "\r" is ignored), and the rest of that line, trimmed of spaces and tabs, must be
// exactly "S", "M" or "L". Headings inside code fences count, so a quoted heading
// makes a body ambiguous rather than being skipped. No such line is
// reasonSizeMissing; two or more, or any other letter, is reasonSizeAmbiguous.
//
// Only after that strict parse passes is the split-parent exemption read: the
// line right after the single heading must start with "Bound:" and contain
// splitParentMarker, so a malformed parent still holds as missing or ambiguous.
// The body is untrusted: a forged exemption can only remove a letter from the
// judgement, never widen the caps (the ticket-bound caps in evaluateAutomerge only
// shrink them).
func parseTicketSize(body string) (ticketSize, string) {
	lines := strings.Split(body, "\n")
	heading := -1
	for i, line := range lines {
		if !strings.HasPrefix(strings.TrimSuffix(line, "\r"), sizeHeadingPrefix) {
			continue
		}
		if heading >= 0 {
			return ticketSize{}, reasonSizeAmbiguous
		}
		heading = i
	}
	if heading < 0 {
		return ticketSize{}, reasonSizeMissing
	}
	letter := strings.Trim(strings.TrimPrefix(strings.TrimSuffix(lines[heading], "\r"), sizeHeadingPrefix), " \t")
	if sizeRank(letter) == 0 {
		return ticketSize{}, reasonSizeAmbiguous
	}
	size := ticketSize{Letter: letter}
	if heading+1 < len(lines) {
		bound := strings.TrimSuffix(lines[heading+1], "\r")
		size.SplitParent = strings.HasPrefix(bound, boundLinePrefix) && strings.Contains(bound, splitParentMarker)
	}
	return size, ""
}

// blockMaxSize resolves one block's raw maxSize: an absent key is "S", and a
// present value must be the JSON string "S" or "M". A JSON null, a number, an
// object, "" and any other string are rejected (ok false), so a present-but-wrong
// value is never read as absent.
func blockMaxSize(raw json.RawMessage) (size string, ok bool) {
	if len(raw) == 0 {
		return "S", true
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", false
	}
	if s == "S" || s == "M" {
		return s, true
	}
	return "", false
}

// validateBlock is the per-block half of policy validation shared by
// resolvePolicy and ValidatePolicyBlock: both required caps present and positive,
// no empty protected-path pattern, a valid maxSize, and the caps within the
// bound of that size. It returns the block's resolved maxSize, or a reason:
// reasonPolicyMalformed for any structural problem (checked in that order, so an
// invalid maxSize outranks over-bound caps), reasonPolicyCapsOverBound for caps
// above the size's bound. Cross-block rules (mergeMethod agreement, the most
// restrictive merge) stay in resolvePolicy.
func validateBlock(b *policyBlock) (maxSize, reason string) {
	if b.MaxChangedFiles == nil || *b.MaxChangedFiles <= 0 {
		return "", reasonPolicyMalformed
	}
	if b.MaxDiffLines == nil || *b.MaxDiffLines <= 0 {
		return "", reasonPolicyMalformed
	}
	if slices.Contains(b.ProtectedPaths, "") {
		return "", reasonPolicyMalformed
	}
	size, ok := blockMaxSize(b.MaxSize)
	if !ok {
		return "", reasonPolicyMalformed
	}
	if bound := sizeBounds[size]; *b.MaxChangedFiles > bound.files || *b.MaxDiffLines > bound.lines {
		return "", reasonPolicyCapsOverBound
	}
	return size, ""
}

// ValidatePolicyBlock validates one raw automerge block exactly as enforcement
// does and reports its resolved maxSize ("S" or "M") with an empty reason, or an
// empty maxSize and the reason the block is rejected under. The status surfaces
// (internal/dispatch's policy summary, behind `cenci automerge status`) call it so
// what they print cannot drift from what babysit holds on. A block that does not
// decode into the typed shape is malformed, never valid by default.
func ValidatePolicyBlock(raw json.RawMessage) (maxSize, reason string) {
	var b policyBlock
	if err := json.Unmarshal(raw, &b); err != nil {
		return "", reasonPolicyMalformed
	}
	return validateBlock(&b)
}

// resolvePolicy resolves cfg against files: each file is owned by the
// longest-path-prefix project in cfg.Projects (falling back to the top-level
// block when the owning project sets none, or when no project owns the
// file); the effective policy is the most-restrictive merge (min of each
// numeric cap, union of protectedPaths, and the smallest maxSize) across every
// block actually applicable to files. Any file with no applicable block at all,
// any malformed block (absent or non-positive MaxChangedFiles/MaxDiffLines, an
// empty protectedPaths pattern, a maxSize that is present but not exactly "S" or
// "M"), and any mergeMethod disagreement across applicable blocks all deny with
// a distinct reason -- Q2's "absent block denies, no fallback to built-in
// defaults" applied consistently. #1706: each block is validated on its own
// (validateBlock) before it is merged, so a block whose caps exceed the bound of
// its own maxSize (an absent maxSize is S) denies under reasonPolicyCapsOverBound
// even when another applicable block is valid; an M block next to an S block
// resolves to S.
func resolvePolicy(cfg repoConfigFile, files []string) (effectivePolicy, string) {
	var blocks []*policyBlock
	for _, f := range files {
		b := ownerBlock(cfg, f)
		if b == nil {
			return effectivePolicy{}, reasonPolicyAbsent
		}
		if !containsBlock(blocks, b) {
			blocks = append(blocks, b)
		}
	}
	if len(blocks) == 0 {
		return effectivePolicy{}, reasonPolicyAbsent
	}

	var out effectivePolicy
	var mergeMethod string
	protected := map[string]bool{}
	for i, b := range blocks {
		size, reason := validateBlock(b)
		if reason != "" {
			return effectivePolicy{}, reason
		}
		for _, p := range b.ProtectedPaths {
			protected[p] = true
		}
		method := b.MergeMethod
		if method == "" {
			method = "squash"
		}
		if i == 0 {
			mergeMethod = method
			out.MaxChangedFiles = *b.MaxChangedFiles
			out.MaxDiffLines = *b.MaxDiffLines
			out.MaxSize = size
			continue
		}
		if method != mergeMethod {
			return effectivePolicy{}, reasonPolicyMalformed
		}
		if *b.MaxChangedFiles < out.MaxChangedFiles {
			out.MaxChangedFiles = *b.MaxChangedFiles
		}
		if *b.MaxDiffLines < out.MaxDiffLines {
			out.MaxDiffLines = *b.MaxDiffLines
		}
		if sizeRank(size) < sizeRank(out.MaxSize) {
			out.MaxSize = size
		}
	}
	out.MergeMethod = mergeMethod
	for p := range protected {
		out.ProtectedPaths = append(out.ProtectedPaths, p)
	}
	return out, ""
}

// ownerBlock returns the automerge block that applies to file: the longest
// projects[].path prefix match's own block, falling back to the top-level
// block when that project sets none (or no project owns file at all). Nil
// means no block applies at all (Q2: absent, not built-in defaults).
func ownerBlock(cfg repoConfigFile, file string) *policyBlock {
	var best *projectPolicy
	for i := range cfg.Projects {
		p := &cfg.Projects[i]
		if !fileOwnedByProject(file, p.Path) {
			continue
		}
		if best == nil || len(p.Path) > len(best.Path) {
			best = p
		}
	}
	if best != nil && best.Automerge != nil {
		return best.Automerge
	}
	return cfg.Automerge
}

// ProjectScopeResolution is what enforcement does for a changed file at one
// projects[] entry's path (#1618), for status surfaces: Inherits is true when
// the project's applicable block is the top-level one, and DenyReason is
// resolvePolicy's own denial reason for that file ("" when it admits).
type ProjectScopeResolution struct {
	Slug       string
	Inherits   bool
	DenyReason string
}

// ResolveProjectScopes parses a .cenci/config.json and resolves each project
// through the same ownerBlock/resolvePolicy path enforcement uses, probing
// with a file directly inside the project's directory, so a status surface cannot drift from what babysit does. Results
// follow the projects[] order.
func ResolveProjectScopes(configJSON []byte) ([]ProjectScopeResolution, error) {
	var cfg repoConfigFile
	if err := json.Unmarshal(configJSON, &cfg); err != nil {
		return nil, err
	}
	out := make([]ProjectScopeResolution, 0, len(cfg.Projects))
	for _, p := range cfg.Projects {
		// A real changed file is a clean repo-relative path, so the probe is
		// the cleaned directory plus a file name; fileOwnedByProject still
		// sees the raw p.Path, exactly as it does for a real file.
		probe := filepath.ToSlash(filepath.Join(p.Path, "x"))
		owner := ownerBlock(cfg, probe)
		_, reason := resolvePolicy(cfg, []string{probe})
		out = append(out, ProjectScopeResolution{
			Slug:       p.Slug,
			Inherits:   owner != nil && owner == cfg.Automerge,
			DenyReason: reason,
		})
	}
	return out, nil
}

// fileOwnedByProject reports whether file falls under path: an exact match or
// anything below path/ -- never a bare string-prefix match, so a project
// path "watch" never accidentally claims a sibling directory "watching/...".
func fileOwnedByProject(file, path string) bool {
	if path == "" {
		return false
	}
	return file == path || strings.HasPrefix(file, path+"/")
}

// containsBlock reports whether blocks already holds b (identity, not deep
// equality) -- resolvePolicy validates/merges each distinct applicable block
// exactly once even when multiple files share the same owning block.
func containsBlock(blocks []*policyBlock, b *policyBlock) bool {
	for _, x := range blocks {
		if x == b {
			return true
		}
	}
	return false
}

// matchesProtected reports whether path matches the pattern, which has one of
// three shapes:
//
//   - A pattern containing "*" is a glob: "*" spans "/" (a wildcard shell glob
//     would not, but a protected-path denylist must catch "everything under
//     this directory"). It gets no directory extension, so "watch/*_cmd.go"
//     matches only paths that end in "_cmd.go".
//   - A pattern ending in "/" (a bare directory-prefix entry, no "*") means
//     "this directory and everything under it": the config's shipped
//     protected-path entries are directory prefixes like
//     "watch/internal/sandbox/", and requiring every such entry to be hand-
//     rewritten with a trailing "*" would make them silently dead against any
//     real file path.
//   - A pattern with neither "*" nor a trailing "/" (#841) matches that exact
//     path or anything below it ("flow/skills" covers "flow/skills/x.md"), the
//     same exact-or-directory rule fileOwnedByProject uses. A file literal such
//     as "watch/main.go" keeps its exact meaning, and a sibling whose name only
//     starts with the pattern ("watch/plugins/x.go" for "watch/plugin") is
//     never matched.
//
// Matching is case-insensitive, and every literal segment is
// regexp.QuoteMeta-escaped (watch/docs/go-gotchas.md #528) so a metacharacter
// in a hand-written pattern (".", "+", etc.) is never silently reinterpreted.
// An empty pattern is malformed -- unescaped, it would otherwise compile to a
// matches-everything regex.
//
// The compiled regex uses the "i" (case-insensitive) and "s" (dot matches
// \n) flags together, and \A/\z anchors rather than ^/$, so a changed-file
// path with an embedded newline cannot dodge a "*"-wildcard pattern that
// spans it.
func matchesProtected(pattern, path string) (bool, error) {
	if pattern == "" {
		return false, errors.New("empty protected-path pattern")
	}
	var sb strings.Builder
	sb.WriteString(`(?is)\A`)
	segments := strings.Split(pattern, "*")
	for i, s := range segments {
		if i > 0 {
			sb.WriteString(".*")
		}
		sb.WriteString(regexp.QuoteMeta(s))
	}
	if strings.HasSuffix(pattern, "/") && !strings.HasSuffix(pattern, "*") {
		sb.WriteString(".*")
	} else if !strings.Contains(pattern, "*") {
		sb.WriteString(`(?:/.*)?`)
	}
	sb.WriteString(`\z`)
	re, err := regexp.Compile(sb.String())
	if err != nil {
		return false, err
	}
	return re.MatchString(path), nil
}

// -- fleet enable switch (#824) -----------------------------------------------

// fleetConfigPath is a test seam over defaultFleetConfigPath, mirroring the
// package's existing command/processOwned seam shape. "" disables automerge
// entirely (loadFleetEnabled's default-deny path).
var fleetConfigPath = defaultFleetConfigPath

// Production shares the fleet config path with both capacity admission and
// automerge. Tests can change a repo mode independently of those probes.
var localPolicyPath = defaultFleetConfigPath

func supervisorPolicy(repo string) localmode.Policy {
	return localmode.Read(localPolicyPath(), repo)
}

// defaultFleetConfigPath resolves the fleet config.json location:
// $XDG_CONFIG_HOME/cenci/config.json, falling back to
// ~/.config/cenci/config.json, "" when no home is known. Mirrors
// internal/run.defaultConfigPath, duplicated locally rather than imported:
// internal/run imports internal/daemon, which imports this package, and
// importing internal/run here would close that cycle.
func defaultFleetConfigPath() string {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "cenci", "config.json")
}

// fleetAutomergeFile is the fleet config's relevant shape: only the
// automerge.enabled kill switch, a pointer so an explicit false is
// distinguishable from unset (dispatch/config.go:102-123's pattern).
type fleetAutomergeFile struct {
	Automerge struct {
		Enabled *bool `json:"enabled"`
	} `json:"automerge"`
}

// loadFleetEnabled reports the fleet-wide automerge.enabled kill switch
// (default false): missing path, unreadable file, malformed JSON, or an
// absent/false enabled key all resolve to disabled -- automerge only ever
// turns on with an explicit "enabled": true. A thin wrapper over
// loadFleetSwitch, discarding the specific hold reason: the first-pass
// caller (runAutomerge's own in.Enabled) has never needed to distinguish
// *why* the switch is off, only recheckAutomergeInputs' final pre-merge
// re-read does (#886).
func loadFleetEnabled() bool {
	enabled, _ := loadFleetSwitch()
	return enabled
}

// loadFleetSwitch reports the fleet-wide automerge.enabled kill switch, plus
// -- when disabled -- which of the five distinct ways it came back disabled
// (#886): an explicit "enabled": false, a missing config path/file
// (fleetConfigPath's "" seam value, or os.ReadFile's fs.ErrNotExist --
// per watch/docs/go-gotchas.md, errors.Is(err, fs.ErrNotExist), never the
// os/exec-only os.IsNotExist), an unreadable file (e.g. a directory,
// permission denied), malformed JSON, or a valid JSON document whose
// "enabled" key is simply absent. holdReason is "" only when enabled is
// true.
func loadFleetSwitch() (enabled bool, holdReason string) {
	path := fleetConfigPath()
	if path == "" {
		return false, reasonKillSwitchConfigMissing
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, reasonKillSwitchConfigMissing
		}
		return false, reasonKillSwitchConfigUnreadable
	}
	var f fleetAutomergeFile
	if err := json.Unmarshal(data, &f); err != nil {
		return false, reasonKillSwitchConfigMalformed
	}
	if f.Automerge.Enabled == nil {
		return false, reasonKillSwitchEnabledAbsent
	}
	if !*f.Automerge.Enabled {
		return false, reasonKillSwitchDisabled
	}
	return true, ""
}

// -- gh fetch orchestration (#824) -------------------------------------------

// fetchPolicy reads .cenci/config.json from repo's baseRef -- never the PR's
// head ref (Q1): a PR must never be able to widen its own policy to self-
// approve by editing the file on its own branch. Non-JSON/unreadable output
// is reported as reasonPolicyUnreadable. baseRef is query-escaped before
// interpolation: a branch ref name can legally contain characters (e.g. "#",
// "&") that would otherwise corrupt the query string.
func fetchPolicy(repo, baseRef string) (repoConfigFile, error) {
	stdout, stderr, err := execGh("api", "-H", "Accept: application/vnd.github.raw", "repos/"+repo+"/contents/.cenci/config.json?ref="+url.QueryEscape(baseRef))
	if err != nil {
		return repoConfigFile{}, fmt.Errorf("%s: %s: %w", reasonPolicyUnreadable, strings.TrimSpace(stderr), err)
	}
	var cfg repoConfigFile
	if err := json.Unmarshal([]byte(stdout), &cfg); err != nil {
		return repoConfigFile{}, fmt.Errorf("%s: %w", reasonPolicyUnreadable, err)
	}
	return cfg, nil
}

// issueResp is the `gh issue view --json labels,body` response shape (#1706).
// A null body decodes to "" and holds as reasonSizeMissing.
type issueResp struct {
	Labels []struct{ Name string } `json:"labels"`
	Body   string                  `json:"body"`
}

// fetchClosingIssues fetches each closing issue's labels and body in order, in
// one `gh issue view --json labels,body` call per issue (the call that used to
// ask for labels alone, so no extra `gh` call is added), stopping at the first
// failure (LabelsErr) so the caller can report reasonLabelUnreadable rather than
// papering over a partial fetch. The bodies feed the size stage; they are
// untrusted text.
func fetchClosingIssues(repo string, issues []int) (labels map[int][]string, bodies map[int]string, err error) {
	labels = make(map[int][]string, len(issues))
	bodies = make(map[int]string, len(issues))
	for _, n := range issues {
		var resp issueResp
		if err := ghJSON(&resp, "issue", "view", strconv.Itoa(n), "--repo", repo, "--json", "labels,body"); err != nil {
			return labels, bodies, err
		}
		names := make([]string, 0, len(resp.Labels))
		for _, l := range resp.Labels {
			names = append(names, l.Name)
		}
		labels[n] = names
		bodies[n] = resp.Body
	}
	return labels, bodies, nil
}

// allowedMethodsResp is the repo-settings probe's --jq-projected shape.
type allowedMethodsResp struct {
	Squash bool `json:"squash"`
	Merge  bool `json:"merge"`
	Rebase bool `json:"rebase"`
}

// fetchAllowedMethods probes the repo's allowed merge methods (branch-
// protection/repo settings), so a configured mergeMethod that the repo
// itself disallows (e.g. allow_merge_commit: false) is caught before
// attempting a merge that would hard-fail.
func fetchAllowedMethods(repo string) (map[string]bool, error) {
	var resp allowedMethodsResp
	if err := ghJSON(&resp, "api", "repos/"+repo, "--jq", "{squash:.allow_squash_merge,merge:.allow_merge_commit,rebase:.allow_rebase_merge}"); err != nil {
		return nil, err
	}
	return map[string]bool{"squash": resp.Squash, "merge": resp.Merge, "rebase": resp.Rebase}, nil
}

// defaultBranchResp is the default-branch probe's --jq-projected shape. A JSON
// null or a missing key decodes to "", which holds: a literal "null" can never
// be read as a branch name.
type defaultBranchResp struct {
	DefaultBranch string `json:"default_branch"`
}

// fetchDefaultBranch reads the repository's current default branch (#870), the
// only base a PR may target before its policy is read. It mirrors
// fetchAllowedMethods's `gh api repos/<repo> --jq` object projection.
func fetchDefaultBranch(repo string) (string, error) {
	var resp defaultBranchResp
	if err := ghJSON(&resp, "api", "repos/"+repo, "--jq", "{default_branch:.default_branch}"); err != nil {
		return "", err
	}
	return resp.DefaultBranch, nil
}

// recordDecision persists d onto s (for the detached supervisor, whose
// cmd.Stdout is nil) and emits automerge's one-line-per-tick log line
// (Decision 7, #854) -- the single place both runAutomerge's own outcomes
// and tick's upstream-read-failure paths (via recordHold) funnel through, so
// every enabled automerge tick persists and logs exactly one full decision.
func recordDecision(s *State, d automergeDecision, merged bool) {
	d.PR = s.PR
	s.AutomergeReason = d.Reason
	s.AutomergeDetail = d.Detail
	s.AutomergeConditions = d.Conditions
	// Assigned unconditionally, every call (#886): a decision with no
	// FailureClass (d.FailureClass == "", the ordinary case for every
	// condition-chain hold and every clean merge) must clear a stale class a
	// previous failed tick left behind, not merely leave it untouched.
	s.AutomergeFailureClass = d.FailureClass
	s.AutomergeCheckedAt = time.Now().UTC()
	if merged {
		s.AutomergeDecision = "merge"
	} else {
		s.AutomergeDecision = "held"
	}
	fmt.Println(d.logLine())
}

// recordHold persists reason/detail/failureClass as a held automerge
// decision -- shared by tick's upstream-read-failure paths (which never
// reach runAutomerge or evaluateAutomerge at all) and any other hold
// recorded outside the pure condition chain.
func recordHold(s *State, reason, detail, failureClass string) {
	recordDecision(s, automergeDecision{Reason: reason, Detail: detail, FailureClass: failureClass}, false)
}

// recordUpstreamReadFailure records reason as a held automerge decision for
// an upstream PR/checks/comments/reviews read failure (Decision 7) -- with
// the fleet kill switch off, the recorded reason stays reasonAutomergeDisabled
// even though an upstream read also failed (Q4), matching today's healthy-
// tick behavior rather than surfacing the specific read failure when
// automerge was never going to run anyway. FailureClass is set via
// classifyGhFailure(err) regardless (#886) -- it's the diagnostic cause of
// the read failure itself, independent of whether automerge was even going
// to run this tick.
//
// A workflow launch that failed because the recorded tmux target is gone
// (#1711, errLaunchTargetGone) is also counted here, once per tick: every launch
// failure of the tick funnels through this one call, so the count and the one
// automerge line per tick cannot disagree. At targetGoneCap the reason becomes
// reasonLaunchTargetMissing with the hold's detail; every such line ends with the
// recovery command. The fleet-switch rewrite below still applies on top, while
// State.HoldReason stays reasonLaunchTargetMissing.
func recordUpstreamReadFailure(s *State, reason string, err error) {
	d := automergeDecision{Reason: reason, Detail: sanitizeDetail(err.Error()), FailureClass: classifyGhFailure(err)}
	if reason == reasonWorkflowLaunchFailed && errors.Is(err, errLaunchTargetGone) {
		if noteTargetGone(s) {
			d.Reason, d.Detail = reasonLaunchTargetMissing, s.HoldDetail
		}
		d.Recover = recoverCommand(s.PR)
	}
	if !loadFleetEnabled() {
		d.Reason = reasonAutomergeDisabled
	}
	recordDecision(s, d, false)
}

// runAutomerge evaluates the automerge condition chain for pr and, on a
// Merge==true verdict, issues `gh pr merge --squash` (never --delete-branch,
// per epic #661 Decision 4 -- PR worktrees still reference the branch and
// delete_branch_on_merge is off on this repo), pinned to the exact head
// commit evaluateAutomerge actually evaluated via --match-head-commit -- so
// a push landing between evaluation and merge can never get content merged
// that was never checked. It fetches lazily: labels and bodies (one `gh issue
// view --json labels,body` per closing issue, #1706) are fetched only when
// automerge is enabled, the PR closes an issue and no grant hold applies (a
// fork, a closing issue that is not in the PR's own repository (#2039), a
// missing pin, or closing-issue/base drift costs no `gh` call at all); the
// repo's default branch (#870), the base-ref policy, the repo's
// allowed-merge-methods, and the merge-queue/head-SHA probe are each fetched
// only once evaluateAutomerge's trial verdict (with that stage's inputs still
// zero-valued) shows every earlier stage already passed -- the default branch
// strictly before the policy, so a non-default base's policy is never read --
// so a PR held by an earlier stage costs zero extra `gh` calls beyond the
// labels fetch. s.AutomergePin is the pin tick or arm wrote; runAutomerge never
// pins, so an unpinned state holds under reasonGrantPinMissing.
// verdict is reconcileFeedback's already-computed result
// (#850, generalized by #885 to reclassify AddressedKeys too): tick calls
// reconcileFeedback once, unconditionally, right after the reviews fetch --
// before this tick's new keys are even detected via detectNewFeedbackKeys and
// appended onto PendingKeys, and before the single PendingKeys-\-LaunchedKeys
// babysit-review launch (#897: reordered so a brand-new comment on an
// already-resolved thread is not silently classified away in the same tick it
// lands) -- immediately before calling runAutomerge, so s.PendingKeys/
// s.AddressedKeys already reflect GitHub-authoritative resolution (including
// any reopen) by the time runAutomerge reads them below. It persists exactly
// one decision via recordDecision and returns whether a merge was actually
// issued this tick, so tick can reset the backoff delay. fleetEnabled is the
// fleet switch tick already read once this tick (#1472: it also decides whether
// the pane inventory is read), so the first-pass read count is unchanged.
// workerLive is tick's pane inventory verdict (#1457) and workerNote its
// recovery instructions (unknown ownership, legacy hold); the note leads the
// recorded Detail for every outcome, including automerge disabled, so `cenci
// babysit status` readers see it.
func runAutomerge(s *State, pr prView, checks []check, verdict feedbackVerdict, commentsComplete, reviewsComplete, discussionComplete, workerLive, fleetEnabled bool, workerNote string) bool {
	local := supervisorPolicy(s.Repo)
	if hold := local.MergeHold(); hold != "" {
		recordHold(s, hold, workerNote, "")
		return false
	}
	in := automergeInputs{
		Enabled:            fleetEnabled,
		Checks:             checks,
		RepairWorkerLive:   workerLive,
		RepairPending:      s.RepairPending,
		PendingKeys:        s.PendingKeys,
		FeedbackHold:       verdict.Hold,
		FeedbackDetail:     verdict.Detail,
		IsDraft:            pr.IsDraft,
		Mergeable:          pr.Mergeable,
		MergeStateStatus:   pr.MergeStateStatus,
		HeadRefOID:         pr.HeadRefOID,
		ChangedFiles:       pr.ChangedFiles,
		Additions:          pr.Additions,
		Deletions:          pr.Deletions,
		CommentsComplete:   commentsComplete,
		ReviewsComplete:    reviewsComplete,
		DiscussionComplete: discussionComplete,
		Pin:                s.AutomergePin,
		BaseRef:            pr.BaseRefName,
		IsCrossRepository:  pr.IsCrossRepository,
	}
	in.ClosingIssues, in.OtherRepoIssues, in.UnknownRepoIssues = splitClosingIssues(pr)
	for _, f := range pr.Files {
		in.Files = append(in.Files, f.Path)
	}
	if grantHold, _ := automergeGrantHold(in); in.Enabled && grantHold == "" && len(in.ClosingIssues) > 0 {
		in.IssueLabels, in.IssueBodies, in.LabelsErr = fetchClosingIssues(s.Repo, in.ClosingIssues)
	}

	defaultBranchFetched, policyFetched, methodsFetched, queueFetched := false, false, false, false
	var decision automergeDecision
	for {
		decision = evaluateAutomerge(in)
		// #870: an empty DefaultBranch with no error is the "not read yet"
		// sentinel evaluateAutomerge holds on; fetching exactly once keeps a
		// genuinely empty read a hold rather than a loop.
		if !defaultBranchFetched && decision.Reason == reasonDefaultBranchUnreadable && in.DefaultBranch == "" && in.DefaultBranchErr == nil {
			defaultBranchFetched = true
			in.DefaultBranch, in.DefaultBranchErr = fetchDefaultBranch(s.Repo)
			continue
		}
		if !policyFetched && decision.Reason == reasonPolicyAbsent {
			policyFetched = true
			cfg, err := fetchPolicy(s.Repo, pr.BaseRefName)
			switch {
			case err != nil:
				in.PolicyErr = err
			default:
				if policy, reason := resolvePolicy(cfg, in.Files); reason != "" {
					in.PolicyReason = reason
				} else {
					in.Policy = &policy
					in.MergeMethod = policy.MergeMethod
				}
			}
			continue
		}
		if !methodsFetched && decision.Reason == reasonMergeMethodDisallowed {
			methodsFetched = true
			methods, err := fetchAllowedMethods(s.Repo)
			if err != nil {
				in.AllowedMethodsErr = err
			} else {
				in.AllowedMethods = methods
			}
			continue
		}
		// Merge-queue gate (Decision 4, #854): the terminal stage of the
		// first, trial evaluation pass -- probed lazily exactly once every
		// earlier stage's trial verdict already passes. QueueProbed is set
		// unconditionally right after the fetch (#854 fix, item 1): a
		// genuinely-probed null/malformed response must hold under
		// reasonMergeQueueUnknown via automergeQueueHold, never pass
		// through as if the probe had never run.
		if !queueFetched && decision.Merge {
			queueFetched = true
			inQueue, enabled, _, err := fetchMergeQueueState(s.Repo, s.PR)
			in.QueueInMergeQueue = inQueue
			in.QueueEnabled = enabled
			in.QueueErr = err
			in.QueueProbed = true
			continue
		}
		break
	}

	// Pre-merge re-evaluation (Decision 9, #854): immediately before ever
	// issuing `gh pr merge`, re-fetch everything the first pass evaluated --
	// PR view (head SHA, mergeable, files), checks (read checkSettleReads
	// times, checkSettleInterval apart, so a check set still growing holds
	// under reasonCICheckSetChanged, #1622), labels and bodies (#1706), base-ref
	// policy, paginated comments/reviews (feeding a fresh new-feedback
	// detection pass), and merge-queue state (whose head commit is
	// compared with the PR view's, #1622) -- and re-run the same
	// evaluator against this freshly-fetched automergeInputs (the plan's
	// chosen design: one evaluator, one decision shape, one log line).
	// AllowedMethods carries over unchanged from the first pass (repo
	// settings, not PR state, per the plan's Assumption). The fleet kill
	// switch, by contrast, is re-read fresh as recheckAutomergeInputs' own
	// final step, immediately before this point (#886): the smallest
	// possible window between confirming automerge is still enabled and
	// actually issuing `gh pr merge`. Only a still-Merge==true second
	// verdict proceeds to executeMerge; every hold here reuses an existing
	// reason constant with a "recheck: "-prefixed Detail rather than a
	// parallel constant set, per the plan's Assumption -- except the fleet
	// kill-switch holds below, which use their own distinct reasonKillSwitch*
	// constants instead (#886).
	if decision.Merge {
		recheck, failReason, err := recheckAutomergeInputs(s, in)
		switch {
		case err != nil:
			decision.Merge = false
			decision.Reason = failReason
			decision.Detail = sanitizeDetail("recheck: " + err.Error())
			decision.FailureClass = classifyGhFailure(err)
			// The second pass never ran, so pass 1's Conditions (all "yes",
			// since decision.Merge was true) would render as a self-
			// contradictory "held: ... [enabled=yes ... queue=yes]" log line
			// during incident triage -- clear it so every stage renders "-"
			// (never reached) instead, distinct from the "recheck ran and
			// found a regression" branch below, which sets fresh Conditions
			// from recheckDecision and must not be touched here.
			decision.Conditions = nil
		case failReason != "":
			// The fleet kill switch itself changed between the first
			// evaluation and this final pre-merge check (#886, AC 5/6):
			// unlike the err != nil branch above, recheckAutomergeInputs'
			// own upstream reads all succeeded here, so this is a genuine
			// disabled-switch verdict, not an I/O failure -- rendered with a
			// single synthetic "enabled=no" Condition (mirroring
			// evaluateAutomerge's own first stage) so the log line reads
			// naturally, rather than every stage rendering "-" as if nothing
			// had been reached at all.
			decision.Merge = false
			decision.Reason = failReason
			decision.Detail = ""
			decision.Conditions = []conditionResult{{Key: "enabled", Reached: true, Pass: false}}
		default:
			recheckDecision := evaluateAutomerge(recheck)
			// The TOCTOU guard (Decision 9): a head commit that changed
			// between the first evaluation and this point must hold under
			// reasonHeadSHAChanged, never merge on stale evidence, even if
			// the fresh commit would otherwise independently evaluate
			// green (its checks/mergeable state may not even be settled
			// yet).
			if recheck.HeadRefOID != "" && in.HeadRefOID != "" && recheck.HeadRefOID != in.HeadRefOID {
				recheckDecision.Merge = false
				recheckDecision.Reason = reasonHeadSHAChanged
				recheckDecision.Detail = ""
			}
			// #1622: the recheck's merge-queue probe ran after its settle reads and
			// reports the head commit as of then. A non-empty value that differs
			// from the `gh pr view` head means a push landed during the settle
			// window: same hold and same empty Detail as the guard above. An
			// empty value on either side holds nothing on its own,
			// --match-head-commit still pins the merge.
			if recheck.QueueHeadRefOID != "" && recheck.HeadRefOID != "" && recheck.QueueHeadRefOID != recheck.HeadRefOID {
				recheckDecision.Merge = false
				recheckDecision.Reason = reasonHeadSHAChanged
				recheckDecision.Detail = ""
			}
			if recheckDecision.Merge {
				in = recheck
			} else {
				detail := "recheck"
				if recheckDecision.Detail != "" {
					detail = "recheck: " + recheckDecision.Detail
				}
				recheckDecision.Detail = detail
			}
			decision = recheckDecision
		}
	}

	merged := false
	if decision.Merge && supervisorPolicy(s.Repo) != local {
		decision.Merge = false
		decision.Reason = "local mode changed"
		decision.Conditions = nil
	}
	if decision.Merge {
		merged, decision = executeMerge(s, in.HeadRefOID, decision)
		if merged {
			// #1049: the merge is already confirmed by executeMerge's own
			// refetch, so this is a pure audit-trail write -- it runs only on
			// a confirmed merge (never on a held, indeterminate, or
			// verify-unreadable outcome) and cannot change the verdict.
			decision = postMergeAttributionComment(s, in.HeadRefOID, decision)
		}
	}

	if workerNote != "" {
		note := sanitizeBounded(workerNote, workerNoteMaxLen)
		if decision.Detail != "" {
			note += "; " + decision.Detail
		}
		decision.Detail = note
	}
	recordDecision(s, decision, merged)
	return merged
}
