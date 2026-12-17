package babysit

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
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
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/selfexe"
)

const fixCap = 3

// stateSchemaVersion is State's persisted schema version. Version 2 (#885)
// adds LaunchedKeys, split out of AddressedKeys' old dual role as both
// resolution truth and launch-dedup marker -- a dedup key must never double
// as merge authorization. load()'s migration seeds LaunchedKeys from
// PendingKeys for any state below this version, so a supervisor upgraded
// mid-episode does not fire one spurious review relaunch for work
// already dispatched under the old schema.
//
// #924 adds ChecksAbsentSince/ChecksAbsentHeadSHA without bumping this: both
// are purely additive `omitempty` fields with no migration to run (their
// zero value already means "clock not running" / "already elapsed"), and a
// bump would re-run the LaunchedKeys migration above on every already-healthy
// v2 state file, which can suppress a review dispatch (#885).
const stateSchemaVersion = 2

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
	// JSON asks the CLI for the structured arm result (#1739); Run and Arm ignore
	// it.
	JSON bool
}
type State struct {
	// Published by the running supervisor after it owns the lock. A detached
	// parent's arming record does not attest to its child's capabilities.
	LocalModeSupport    bool   `json:"localModeSupport,omitempty"`
	SchemaVersion       int    `json:"schemaVersion"`
	PR                  string `json:"pr"`
	Repo                string `json:"repo"`
	Agent               string `json:"agent"`
	IntervalSeconds     int64  `json:"intervalSeconds"`
	CurrentDelaySeconds int64  `json:"currentDelaySeconds"`
	// LastHeadSHA is the head commit of the last ci-repair dispatch or green
	// reset. It no longer gates the green reset (#1456): a fresh green result
	// clears the retry budget whether or not the head moved, so a same-head
	// rerun ends a CI-paused episode too. It is kept as recorded history.
	LastHeadSHA string `json:"lastCiHeadSha,omitempty"`
	// LastRepairedSHA (#1169) is the head commit SHA the failing-checks
	// branch last dispatched a ci-repair launch for -- purely additive
	// `omitempty`, no stateSchemaVersion bump. Set only after a CI repair
	// launch is dispatched; a conflicting tick defers CI repair without
	// consuming it or the retry budget.
	//
	// It no longer gates dispatch (#1457): a live `<PR>-ci-repair` or
	// `<PR>-merge-repair` worker does, read fresh from the pane inventory on
	// every tick, so an ended worker is retried at an unchanged head until
	// fixCap. It is kept as history and for the legacy gate: a value equal to
	// the failing head with no CIRepairTracked marker was written by an older
	// supervisor whose worker cannot be probed, so that head keeps the old
	// same-head hold (with a recovery instruction) until the head changes or
	// `cenci babysit reset` clears it.
	LastRepairedSHA string   `json:"lastRepairedCiHeadSha,omitempty"`
	FixAttempts     int      `json:"ciFixAttempts"`
	RepairPending   bool     `json:"ciRepairPending"`
	LastCommentAt   string   `json:"lastCommentTimestamp,omitempty"`
	AddressedKeys   []string `json:"addressedCommentKeys,omitempty"`
	PendingKeys     []string `json:"pendingCommentKeys,omitempty"`
	// LaunchedKeys records which currently-pending keys already had an
	// review workflow (babysit-review) dispatched for their *current* resolution
	// episode (#885). It is launch-dedup bookkeeping ONLY -- a key's
	// presence here means nothing more than "don't relaunch this episode's
	// workflow again"; it is never merge authorization, and resolution truth
	// stays entirely AddressedKeys/PendingKeys' job. A key drops out of
	// LaunchedKeys the moment reconcileFeedback resolves it, so a later
	// reopen of the same key starts its new episode unlaunched and is picked
	// up by tick's PendingKeys-\-LaunchedKeys launch trigger again.
	LaunchedKeys     []string `json:"launchedFeedbackKeys,omitempty"`
	PendingCommentAt string   `json:"pendingCommentTimestamp,omitempty"`
	// PendingHeadSHA is repair-attempt/deduplication metadata only -- it
	// records the head commit SHA at the moment new feedback was detected --
	// and is never proof of resolution (#850). A push landing after this SHA
	// (repair or otherwise) does not, by itself, mean a reviewer accepted
	// anything; only reconcileFeedback's GitHub-authoritative check (resolved
	// review thread, or a dismissed/superseded CHANGES_REQUESTED review)
	// clears a PendingKeys entry. Still written at detection time (see the
	// new-key append below), just no longer read to decide resolution.
	PendingHeadSHA string    `json:"pendingCommentHeadSha,omitempty"`
	PID            int       `json:"pid,omitempty"`
	Status         string    `json:"status"`
	UpdatedAt      time.Time `json:"updatedAt"`

	// RepoRoot is the supervised repository's local checkout root, resolved
	// once at startup. It is the repo half of BlocksClose's join key; a
	// network-free `git rev-parse` rather than repository()'s `gh` call,
	// because the close path must make no network calls (#787).
	RepoRoot string `json:"repoRoot,omitempty"`
	// LaunchSession is the tmux session every launch() call targets,
	// resolved once at arm time (#975) rather than inherited from whatever
	// $TMUX_PANE happens to be live when a much-later tick actually
	// launches a repair/attention/review workflow -- the arming
	// pane can be long gone by then. Additive; re-resolved on every arm, no
	// stateSchemaVersion bump needed (contrast #885's LaunchedKeys
	// migration).
	LaunchSession string `json:"launchSession,omitempty"`
	// LaunchSocket is the tmux server socket LaunchSession lives on (#1431),
	// recorded at arm time beside it. Additive and omitted when empty: a state
	// file without it keeps probing the ambient server with bare tmux.
	LaunchSocket string `json:"launchSocket,omitempty"`
	// LaunchDir is the working directory every launch() call's spawned
	// window starts in, resolved alongside LaunchSession at arm time
	// (#975).
	LaunchDir string `json:"launchDir,omitempty"`
	// ClosingIssues are the issue numbers the supervised PR closes — the
	// ticket half of BlocksClose's join key (#787).
	ClosingIssues []int `json:"closingIssues,omitempty"`
	// CIStatus is the collapsed CI verdict for the supervised PR:
	// ciStatusGreen, ciStatusFailing, ciStatusPending, ciStatusUnknown, or ""
	// when no tick has completed yet. ciStatusUnknown covers three distinct
	// causes -- a PR with zero checks configured, a genuine gh pr view/gh pr
	// checks read failure, and an unusable check bucket (cancel, an empty
	// bucket string, or an unrecognized value, #1129) -- all bound by the
	// same ChecksAbsentSince/ChecksAbsentHeadSHA settle clock (#924).
	// ciStatusFailing, ciStatusPending, and ciStatusUnknown all hold a
	// window open (#787, #923), but ciStatusUnknown's hold is now bounded to
	// up to checksSettleGrace (10 minutes) rather than unbounded while the
	// supervisor lives (#924's deliberate narrowing of #923 -- a lost
	// network or bad gh auth must not wedge every babysat window on the
	// board open forever with no self-heal); `cenci close --force` and
	// `cenci babysit stop <pr>` remain the documented remedies.
	CIStatus string `json:"ciStatus,omitempty"`

	// Ordinary PR discussion (#1472). All four are additive `omitempty` fields
	// with no stateSchemaVersion bump (a bump would re-run the LaunchedKeys
	// migration on every healthy v2 file): a v2 file without them loads with an
	// empty seen-set and its first tick re-detects every non-excluded human
	// discussion comment.
	//
	// DiscussionRevisions is the seen-set: each `discussion:<id>` key the
	// supervisor has detected, with the body revision (SHA-256) it last saw. It
	// is what detects edits and what makes equal created_at values on different
	// ticks both count (an id seen-set, not a `>=` watermark).
	DiscussionRevisions map[string]string `json:"discussionRevisions,omitempty"`
	// DiscussionReceipts is the evidence per addressed (or blocked/failed)
	// discussion key: comment id, revision, processed head SHA, outcome, the
	// receipt comment and its source (receipt or human-cli).
	DiscussionReceipts map[string]discussionReceipt `json:"discussionReceipts,omitempty"`
	// ReviewLaunch is the outstanding babysit-review launch a receipt is
	// verified against: its nonce, launch time and key set. It is cleared once
	// the nonce is consumed (or every key resolved) and the window has ended.
	ReviewLaunch *reviewLaunchRecord `json:"reviewLaunch,omitempty"`
	// ConsumedReviewNonces maps each consumed nonce to the comment that consumed
	// it (0 for a nonce a newer launch superseded), so the original receipt,
	// re-read every tick, is skipped silently while any other comment carrying
	// it is a recorded rejection. #1539: every tick with a complete discussion
	// read prunes it to the nonces a current receipt comment still carries plus
	// the outstanding launch's (pruneConsumedReviewNonces).
	ConsumedReviewNonces map[string]int64 `json:"consumedReviewNonces,omitempty"`

	// Untrusted-author limits (#1539). All three are additive `omitempty` fields
	// with no stateSchemaVersion bump; `cenci babysit stop` keeps them and `reset`
	// never clears them.
	//
	// HeldUntrustedKeys are pending keys whose author lacks write permission and
	// that no launch may carry: untrusted feedback with no trusted company, or an
	// untrusted discussion key past its launch cap. They are left out of the
	// launch trigger and keep status needs-input until a write-access human acts:
	// `cenci babysit resolve` for a discussion key, resolving it on GitHub for a
	// comment:/review: key (then `cenci babysit resolve` too when the resolution
	// was made as the automation login, #862). An edit or reopen of a held
	// discussion key releases it for a fresh author lookup.
	HeldUntrustedKeys []string `json:"heldUntrustedKeys,omitempty"`
	// UntrustedLaunchCounts counts, per discussion key, the dispatched launches
	// that carried it as untrusted, across every edit. At fixCap the key is held.
	UntrustedLaunchCounts map[string]int `json:"untrustedLaunchCounts,omitempty"`
	// HeadMoveHold is the PR-level reasonHeadMovedUntrustedReview hold, raised
	// when a launch that carried untrusted input ended with the PR head changed.
	// Only an attended host `cenci babysit resolve <pr> head:<sha>` naming its
	// HeadSHA clears it.
	HeadMoveHold *headMoveHold `json:"headMoveHold,omitempty"`

	// Resolution-actor authorization (#862). Both are additive `omitempty` fields
	// with no stateSchemaVersion bump; `cenci babysit stop` keeps them and `reset`
	// never clears them.
	//
	// ActorHeldKeys maps each pending comment:/review: key that GitHub reports
	// resolved, but whose actor failed the actor rule (the automation login, an
	// unknown actor, or a login that neither authored it nor has admin/write), to
	// the actor login the tick saw ("" for a null or unknown actor). Held keys are
	// left out of the launch trigger and keep status needs-input until an attended
	// host `cenci babysit resolve <pr> <key>` attests the actor.
	ActorHeldKeys map[string]string `json:"actorHeldKeys,omitempty"`
	// ActorAttestations records that attestation per key. It vouches only for the
	// recorded actor: GitHub stays authoritative for whether the key is resolved.
	ActorAttestations map[string]actorAttestation `json:"actorAttestations,omitempty"`

	// ChecksAbsentSince records when ciStatusUnknown was first observed for
	// the current ChecksAbsentHeadSHA (#924): set/maintained by
	// noteChecksUnknown at every tick site that publishes ciStatusUnknown
	// (zero checks or a genuine gh read failure), cleared by
	// clearChecksClock once real checks show up again. BlocksClose reads it
	// at decision time -- not tick -- to decide whether checksSettleGrace has
	// elapsed. A zero, missing, or future-dated value is treated as "already
	// elapsed" (fail open), covering legacy pre-#924 state files and
	// anomalous hand-edited timestamps alike.
	ChecksAbsentSince time.Time `json:"checksAbsentSince,omitempty"`
	// ChecksAbsentHeadSHA is the HeadRefOID the current ChecksAbsentSince
	// observation window is scoped to (#924): a new head commit invalidates
	// the previous window entirely, even if checks are still absent,
	// restarting the clock rather than letting a stale observation from a
	// since-superseded commit count toward the grace.
	ChecksAbsentHeadSHA string `json:"checksAbsentHeadSha,omitempty"`

	// ConflictNotifiedSHA preserves legacy attention notifications and now
	// deduplicates retry-cap attention. It must not suppress a first repair
	// when a supervisor is upgraded from the attention-only behavior.
	ConflictNotifiedSHA string `json:"conflictNotifiedHeadSha,omitempty"`
	// ConflictRepairSHA records that this episode observed or dispatched a worker. Worker
	// liveness, rather than SHA equality, gates another launch. Attempts are
	// bounded even when an ended worker left the head unchanged. Only a known
	// non-conflicting observation resets the episode.
	ConflictRepairSHA   string `json:"conflictRepairHeadSha,omitempty"`
	ConflictFixAttempts int    `json:"conflictFixAttempts,omitempty"`

	// CIRepairPaused (#1456) records that the CI repair budget is used up and
	// unresolved: the supervisor keeps polling (review, merge repair, MERGED/
	// CLOSED detection) with only CI repair paused. Set the first time a tick
	// reaches the CI cap branch; cleared only by a fresh green result for the
	// current head on a tick with no conflict hold, or by a host reset.
	// CICapNotified marks that the one babysit-attention session for this
	// episode was launched successfully, so it is never reopened on later
	// failing heads, retried reads, or supervisor restarts. Both are additive
	// `omitempty` fields with no stateSchemaVersion bump, mirroring
	// LastRepairedSHA/ConflictNotifiedSHA: their zero values already mean "not
	// paused" and "not notified". A state file written before they existed is
	// handled by deriveLegacyCIPause in Run.
	CIRepairPaused bool `json:"ciRepairPaused,omitempty"`
	CICapNotified  bool `json:"ciCapNotified,omitempty"`
	// CIRepairTracked (#1457) marks that LastRepairedSHA was written by a
	// supervisor that dedups ci-repair launches on worker liveness: it is set
	// with LastRepairedSHA on every dispatched launch and cleared by a host
	// reset. Its absence beside a LastRepairedSHA equal to the failing head is
	// the legacy same-head hold (a pre-#1457 worker cannot be probed). Additive
	// `omitempty`, no stateSchemaVersion bump.
	CIRepairTracked bool `json:"ciRepairTracked,omitempty"`

	// CapacityWait (#1469) records that a repair this supervisor needs was
	// refused by the shared admission ledger (the host is full, or the ledger,
	// the limits or an observation could not be read), with the reason. It is
	// written every tick the repair is still refused and cleared the first tick
	// it is not (the repair launched, is no longer needed, or the PR merged,
	// closed or was stopped). `cenci babysit status` reads it, with no tmux or
	// ledger read, to derive the activity key. Additive `omitempty`, no
	// stateSchemaVersion bump.
	CapacityWait *capacityWait `json:"capacityWait,omitempty"`
	// RepairWorkerLive (#1469) is the last tick's verdict that a repair worker
	// (ci-repair, merge-repair or babysit-review) of this PR is running, so
	// `cenci babysit status` can say "repairing" without reading tmux: from the
	// pane inventory on a tick that probed, else from whether the ledger still
	// holds a repair entry of this PR after the tick's release.
	// Additive `omitempty`, no stateSchemaVersion bump.
	RepairWorkerLive bool `json:"repairWorkerLive,omitempty"`

	// Automerge fields (#824). The supervisor's detached mode sets
	// cmd.Stdout = nil, so the automerge decision log line only reaches a
	// terminal under --once -- these persist the decision into the state
	// file so it survives that, for both `cenci babysit status` and
	// debugging.
	AutomergeDecision string `json:"automergeDecision,omitempty"`
	AutomergeReason   string `json:"automergeReason,omitempty"`
	// AutomergeDetail is optional, purely diagnostic context layered onto
	// AutomergeReason -- e.g. a rejected merge's captured `gh` output, or a
	// wrapped policy/labels/allowed-methods fetch error's message. It never
	// replaces AutomergeReason's stable reason-constant contract.
	AutomergeDetail     string            `json:"automergeDetail,omitempty"`
	AutomergeConditions []conditionResult `json:"automergeConditions,omitempty"`
	AutomergeCheckedAt  time.Time         `json:"automergeCheckedAt,omitempty"`
	// AutomergeFailureClass is the orthogonal "cause" axis to
	// AutomergeReason's "site" axis (#886): AutomergeReason says which stage
	// of the condition chain (or which upstream read) held or failed,
	// AutomergeFailureClass says what kind of underlying `gh` failure
	// produced it (command/timeout/cancelled/truncated/parse), when the hold
	// stemmed from a `gh` failure at all. recordDecision assigns it
	// unconditionally on every call so a stale class from a previous failed
	// tick never survives into a later clean tick's persisted state.
	AutomergeFailureClass string `json:"automergeFailureClass,omitempty"`

	// AutomergePin (#870) is the grant inputs recorded on the first successful
	// `gh pr view`: additive `omitempty`, no stateSchemaVersion bump, kept by
	// stop, re-arm and reset, gone only with the state file. Nil means no pin.
	AutomergePin *automergePin `json:"automergePin,omitempty"`

	// BranchUpdate (#1475) is the per-(head, base) record of the head-pinned,
	// non-force branch update for a clean BEHIND PR. Additive `omitempty`, no
	// stateSchemaVersion bump; nil means no attempt yet.
	BranchUpdate *branchUpdate `json:"branchUpdate,omitempty"`

	// Launch-target hold (#1711). All three are additive `omitempty` fields with
	// no stateSchemaVersion bump: their zero values already mean "no launch
	// failed because the target is gone" and "no hold". They are separate fields
	// rather than read back from AutomergeReason, because the fleet automerge
	// switch rewrites that reason and every later tick overwrites it with its own
	// decision.
	//
	// TargetGoneTicks counts consecutive ticks whose workflow launch failed
	// because the recorded tmux target (session, or the whole server on the
	// recorded socket) is gone. It stops at targetGoneCap, where the hold starts,
	// and goes back to 0 when a launch succeeds or a probe finds the target live.
	TargetGoneTicks int `json:"targetGoneTicks,omitempty"`
	// HoldReason is set while the supervisor is held for a reason it can lift
	// itself: today only reasonLaunchTargetMissing. It keeps the status
	// needs-input and is what `cenci babysit status` and the daemon read. Only a
	// tick that finds the target live (or switches to the enrolled session), a
	// reset or a stop clears it.
	HoldReason string `json:"holdReason,omitempty"`
	// HoldDetail names the recorded session and socket and the recovery command.
	HoldDetail string `json:"holdDetail,omitempty"`

	// The wait between ticks (#1712). All three are additive with no
	// stateSchemaVersion bump: an absent value already means "no sleep scheduled",
	// "probe off" and "this supervisor predates wake".
	//
	// NextCheckAt is when the scheduled full tick runs, recorded before every
	// sleep (never by --once, which does not sleep). omitzero, because omitempty
	// never omits a zero time.Time.
	NextCheckAt time.Time `json:"nextCheckAt,omitzero"`
	// ProbeIntervalSeconds is babysit.probeInterval in seconds, recorded before
	// every sleep; 0 (absent) when the probe is off.
	ProbeIntervalSeconds int64 `json:"probeIntervalSeconds,omitempty"`
	// WakeSupport is published by the running supervisor after it owns the lock,
	// like LocalModeSupport: it polls for the `cenci babysit wake` marker. The
	// arming parent clears it, since its record does not attest to its child.
	WakeSupport bool `json:"wakeSupport,omitempty"`

	// Why the supervisor is waiting (#1713), display-only: `cenci babysit list`
	// and `status` read them, no gate, budget or delay does, which is why they are
	// not State.HoldReason (that one forces needs-input and drives polling). All
	// four are additive `omitempty` fields with no stateSchemaVersion bump. See
	// waitreason.go.
	//
	// WaitReason and WaitDetail are the words the holding site logs and their
	// detail; ClearCommand is the command that clears a needs-input hold. A tick
	// clears the three when it starts, so one that ends with no hold leaves none.
	WaitReason   string `json:"waitReason,omitempty"`
	WaitDetail   string `json:"waitDetail,omitempty"`
	ClearCommand string `json:"clearCommand,omitempty"`
	// WaitReasonSupport is published by the running supervisor after it owns the
	// lock, like WakeSupport, so a reader tells "no hold" from "this supervisor
	// predates hold reasons". The arming parent clears it.
	WaitReasonSupport bool `json:"waitReasonSupport,omitempty"`

	// probe is the tick's one has-session answer for the recorded target (#1711),
	// never persisted: see recordedTargetProbe.
	probe *targetProbe
}

// automergePin is State.AutomergePin (#870): the sorted, de-duplicated closing
// issues and the base ref the PR had when babysit first read it. ClosingIssues
// has no omitempty so an empty pin is stored as [].
type automergePin struct {
	ClosingIssues []int     `json:"closingIssues"`
	BaseRef       string    `json:"baseRef"`
	PinnedAt      time.Time `json:"pinnedAt"`
}

// headMoveHold is State.HeadMoveHold (#1539): HeadSHA is the live PR head the
// check saw (the SHA `cenci babysit resolve <pr> head:<sha>` must name),
// LaunchHeadSHA the head the launch recorded (empty for a legacy launch), Nonce
// that launch's nonce and RaisedAt when the hold was first raised. A later
// untrusted launch that also moved the head replaces HeadSHA, LaunchHeadSHA and
// Nonce, so one resolve covers everything up to the newest head.
type headMoveHold struct {
	HeadSHA       string    `json:"headSha"`
	LaunchHeadSHA string    `json:"launchHeadSha,omitempty"`
	Nonce         string    `json:"nonce"`
	RaisedAt      time.Time `json:"raisedAt"`
}

type prFile struct {
	Path string `json:"path"`
}
type prView struct {
	Number                  int                    `json:"number"`
	Title                   string                 `json:"title"`
	State                   string                 `json:"state"`
	HeadRefName             string                 `json:"headRefName"`
	HeadRefOID              string                 `json:"headRefOid"`
	BaseRefName             string                 `json:"baseRefName"`
	URL                     string                 `json:"url"`
	MergedAt                *time.Time             `json:"mergedAt"`
	ClosingIssuesReferences []struct{ Number int } `json:"closingIssuesReferences"`
	Mergeable               string                 `json:"mergeable"`
	MergeStateStatus        string                 `json:"mergeStateStatus"`
	IsDraft                 bool                   `json:"isDraft"`
	ChangedFiles            int                    `json:"changedFiles"`
	Additions               int                    `json:"additions"`
	Deletions               int                    `json:"deletions"`
	Files                   []prFile               `json:"files"`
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

// pinGrantIfAbsent records pr's closing issues and base ref as s.AutomergePin
// (#870) unless a pin already exists: an existing pin is never overwritten, so
// a PR that changes its own grant inputs while supervised is compared against
// what babysit first saw. Only arm and tick call it.
func pinGrantIfAbsent(s *State, pr prView) {
	if s.AutomergePin != nil {
		return
	}
	issues := make([]int, 0, len(pr.ClosingIssuesReferences))
	for _, i := range pr.ClosingIssuesReferences {
		issues = append(issues, i.Number)
	}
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

// launchClock is a test seam over the clock a babysit-review launch is stamped
// with: the receipt's created_at must be strictly later than this.
var launchClock = func() time.Time { return time.Now().UTC() }

// sleep is a test seam over time.Sleep for Run's poll and retry waits, and for
// the pre-merge recheck's settle waits (#1622: settleChecks sleeps
// checkSettleInterval between its reads), mirroring the
// command/processOwned/startSupervisor seams (a var pointing at a default func,
// restorable via t.Cleanup), so multi-tick Run fixtures finish instantly and can
// record every wait.
var sleep = time.Sleep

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

var command = func(name string, args ...string) ([]byte, error) { return exec.Command(name, args...).CombinedOutput() }

// startSupervisor is a test seam over the detached supervisor child's
// process start (#975), mirroring the package's existing command/
// processOwned seam shape (a var pointing at a default func, restorable via
// t.Cleanup).
var startSupervisor = defaultStartSupervisor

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
// after the scrub, so nothing inherited may skip either step. #1934 applies this to
// every spawn: a daemon autostarted by a hook can carry another launch's ID.
var supervisorEnvStripKeys = []string{
	"CENCI_SANDBOX", "CENCI_BABYSIT_SUPERVISOR",
	sandbox.LaunchIDEnvName, sandbox.RunLaunchIDEnvName,
	envGeneration, envRepo,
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

// maxStateBytes is the most readStateStrict reads of one state file (#1934): 4 MiB. The
// state holds bookkeeping lists and maps keyed by PR comment; at the fetch-page ceiling
// an organic state reaches about 0.93 MiB (unbounded attestations, unpruned addressed
// keys), so 4 MiB leaves roughly four times that headroom. A supervisor that wrote
// more has gone wrong, and every scan and every cap count re-reads the file.
const maxStateBytes = 4 << 20

// errStateRefused marks a state file readStateStrict refused to read: a symlink, a
// file not owned by this user, one that group or other can write, or one over
// maxStateBytes. It is not a decode failure and never ErrNotExist,
// so a caller can tell a file it must not touch from a corrupt one it may discard.
var errStateRefused = errors.New("refused")

// errNotRegularState is the plain read error for a state path that is a directory,
// FIFO or other non-regular file (#1850): unreadable, but not a refusal.
var errNotRegularState = errors.New("not a regular file")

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

// Fixed, path-free reasons: they are stored in the record and may reach a sandbox.
const (
	reasonArmInFlight   = "another arm of this PR is in flight"
	reasonChildExited   = "the supervisor process exited before it confirmed ownership; see the supervisor log"
	reasonUnconfirmed   = "the supervisor has not confirmed ownership yet"
	reasonRecordUnknown = "the supervision record could not be read"
	reasonOwnerNotLive  = "the supervisor recorded as owner is not running"

	reasonStoppedBeforeConfirm = "the arm was stopped before the supervisor confirmed"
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
// the child's gh repo view, stale-lock check, gh pr view, state save and exec, while
// the daemon's budget started at the spawn. The daemon may therefore answer pending
// before this wait marks the record pending, and a confirmation after either one is
// still taken for the same generation.
// supervisionPoll is the lock-free poll period (also AwaitForwarded's).
var (
	supervisionConfirmWait = 3 * time.Second
	supervisionPoll        = 25 * time.Millisecond
)

// adoptionChildWait bounds the arming child's re-read of its parent's record while
// the daemon has not yet recorded the child it started (#1888). The daemon writes
// that child within milliseconds of starting it, while the child first runs gh repo
// view, so the first read normally already names it; the re-read, every
// supervisionPoll, only covers the race. It stays well under supervisionConfirmWait
// and the daemon's 4s armSpawnBudget, so an adoption that lands late still fits the
// daemon's own wait for the confirmation. A record that names another child, or a
// parent that is not the daemon, is never waited on.
const adoptionChildWait = time.Second

// awaitConfirmation is a test seam over defaultAwaitConfirmation, like
// startSupervisor.
var awaitConfirmation = defaultAwaitConfirmation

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

// Arm is the structured host arm behind `cenci babysit <pr> --json` (#1739): the
// same path Run takes for an arm, reported as an ArmResult instead of prose. A
// determined outcome other than confirmed also comes with the human error text
// Run prints; an error with no outcome (a gh failure, say) is reported as refused.
// It never runs a supervisor: --once and the supervisor child are Run's.
func Arm(o Options) (ArmResult, error) {
	if o.Once || os.Getenv("CENCI_BABYSIT_SUPERVISOR") != "" {
		res := ArmResult{Outcome: OutcomeRefused, PR: prNumber(o.PR), Where: WhereHost, Reason: "arming is not available for --once or inside a supervisor"}
		return res, errors.New(res.Reason)
	}
	res, err := run(o)
	if err != nil && res.Outcome == "" {
		res = ArmResult{Outcome: OutcomeRefused, PR: prNumber(o.PR), Where: WhereHost, Reason: err.Error()}
	}
	return res, err
}

// startClaimed starts a supervisor for a recovery claim already written at gen
// (#1848): the host arm, run for the explicit repo with the request step skipped, so
// the child confirms exactly gen and nothing runs `gh repo view`. It is host-only and
// spawns only while the record is still the requested one at gen; anything else is
// refused with no write and no spawn. A start that then fails (the process cannot
// start, the child exits unconfirmed, the wait runs out) leaves the record pending,
// never refused or stopped, so a later claim can start again. The caller records
// the attempt in the recovery budget before calling, and gives it back when the
// result's spawned is false: nothing ran. exe is the binary the supervisor runs as
// (the caller resolved it with resolveSupervisorExe before claiming anything);
// empty keeps os.Args[0].
func startClaimed(o Options, repo string, gen int64, exe string) (ArmResult, error) {
	res := ArmResult{PR: prNumber(o.PR), Repo: repo, Generation: gen, Where: WhereHost}
	if o.Once || os.Getenv("CENCI_BABYSIT_SUPERVISOR") != "" || os.Getenv("CENCI_SANDBOX") == "1" {
		return refusedArm(res, reasonRecoveryHostOnly)
	}
	dir, err := stateDir(o.StateDir)
	if err != nil {
		return refusedArm(res, reasonRecordUnknown)
	}
	rec, exists, err := openSupervision(dir).read(repo, o.PR)
	if err != nil {
		return refusedArm(res, reasonRecordUnknown)
	}
	if !exists || rec.Generation != gen || rec.State != supRequested {
		return refusedArm(res, reasonClaimMovedOn)
	}
	started, err := runWith(o, armStart{repo: repo, claimed: gen, exe: exe})
	if err != nil && started.Outcome == "" {
		started, _ = refusedArm(res, reasonNotStarted)
	}
	return started, err
}

// startRecovery starts a supervisor over pr's recorded state file for the claim at
// gen (#1848): its recorded agent, interval and launch target, so every budget and
// hold the file carries survives the restart. A missing, unreadable or stopped state
// refuses the start with nothing written. It runs the supervisor as os.Args[0]: the
// scan resolves its own binary and calls startClaimed itself (#1934).
func startRecovery(dir, repo, pr string, gen int64) (ArmResult, error) {
	res := ArmResult{PR: prNumber(pr), Repo: repo, Generation: gen, Where: WhereHost}
	if _, _, err := supervisionKey(repo, pr); err != nil {
		return refusedArm(res, reasonStateRefused)
	}
	s, err := readStateStrict(statePath(dir, repo, pr))
	if err != nil || stoppedFeedbackOnly(s) {
		return refusedArm(res, reasonStateRefused)
	}
	return startClaimed(recordedOptions(dir, pr, s), repo, gen, "")
}

func prNumber(pr string) int {
	n, _ := strconv.Atoi(pr)
	return n
}

// announce prints the human line for an arm that is known to watch the PR: only a
// confirmed outcome prints one, the supervisor's own for a host arm and the
// forwarded line for a request the daemon confirmed. Pending, unknown, refused and
// duplicate print nothing here; their text is the error the arm returned.
func announce(res ArmResult) {
	if res.Outcome != OutcomeConfirmed {
		return
	}
	if res.Where == WhereForwarded {
		fmt.Printf(forwardedArmedFmt, res.PR)
		return
	}
	fmt.Printf("Babysitting PR #%d in the background (pid %d). Supervisor log: %s\n", res.PR, res.ownerPID, res.logPath)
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

// handoffEnv reads the generation and repo the arming parent handed this detached
// supervisor (#1739). ok is false for a supervisor started without them (a manual
// run, --once): it runs as before and writes no record. Only one of the two, or a
// malformed value, is an error: the supervisor never runs on a half handoff.
func handoffEnv(o Options) (gen int64, ok bool, err error) {
	g, r := os.Getenv(envGeneration), os.Getenv(envRepo)
	if o.Once || os.Getenv("CENCI_BABYSIT_SUPERVISOR") == "" || (g == "" && r == "") {
		return 0, false, nil
	}
	gen, perr := strconv.ParseInt(g, 10, 64)
	if perr != nil || gen < 1 || !repoKeyPattern.MatchString(r) {
		return 0, false, errors.New("invalid supervision handoff in the supervisor environment")
	}
	return gen, true, nil
}

// refusedArm reports a refusal. reason is stored and may reach a sandbox, so it is
// fixed and path-free.
func refusedArm(res ArmResult, reason string) (ArmResult, error) {
	res.Outcome, res.Reason = OutcomeRefused, reason
	return res, fmt.Errorf("not armed: %s", reason)
}

// armFailed ends a fresh arm that failed before a supervisor started: the record
// is refused, or left pending for a recovery start, with a fixed reason so it never
// reads as an arm in flight, and err is returned as it always was. A refusal that
// cannot be written leaves the record requested, which expires with its requester.
func armFailed(res ArmResult, sup *supervisionStore, repo, pr string, err error, reason string) (ArmResult, error) {
	_ = endFailedArm(res, sup, repo, pr, reason)
	res.Outcome, res.Reason = OutcomeRefused, reason
	return res, err
}

// endFailedArm records a failed arm in its record: refused with reason. A recovery
// start (#1848) is never refused: its record is marked pending, which the next claim
// supersedes once its child is gone, so the persisted attempt budget, not the
// record, bounds how often recovery starts again.
func endFailedArm(res ArmResult, sup *supervisionStore, repo, pr, reason string) error {
	if res.recovery {
		return sup.markPending(repo, pr, res.Generation)
	}
	return sup.refuse(repo, pr, res.Generation, reason)
}

// unsettledArm reports an arm that is not known to watch the PR (pending or
// unknown) as the human error Run prints.
func unsettledArm(res ArmResult, pr, outcome, reason string) (ArmResult, error) {
	res.Outcome, res.Reason = outcome, reason
	return res, fmt.Errorf("arm status unknown: %s; check with `cenci babysit status %s`", reason, pr)
}

// settleArm waits for the child's confirmation and maps the wait onto an outcome:
// the child exiting unconfirmed is a refusal, a wait that ran out is pending, and a
// record that cannot be read is unknown. A transition lost to the child's own
// confirmation is re-read and reported as confirmed.
func settleArm(res ArmResult, sup *supervisionStore, repo, pr string, cmd *exec.Cmd) (ArmResult, error) {
	gen := res.Generation
	switch awaitConfirmation(sup, repo, pr, gen, cmd) {
	case waitChildExited:
		if endFailedArm(res, sup, repo, pr, reasonChildExited) == nil {
			return refusedArm(res, reasonChildExited)
		}
	case waitTimeout:
		if sup.markPending(repo, pr, gen) == nil {
			return unsettledArm(res, pr, OutcomePending, reasonUnconfirmed)
		}
	}
	rec, exists, err := sup.read(repo, pr)
	if err == nil && exists && rec.Generation == gen {
		switch {
		case rec.State == supStopped && rec.Owner.PID <= 0:
			// Stopped with no owner: the stop beat the child's confirmation, so
			// nothing ever supervised the PR. The record is already terminal.
			return refusedArm(res, reasonStoppedBeforeConfirm)
		case rec.State == supStopped || liveOwner(rec):
			res.Outcome, res.ownerPID = OutcomeConfirmed, rec.Owner.PID
			return res, nil
		case rec.State == supConfirmed:
			// Confirmed, but the recorded owner is gone or its pid belongs to another
			// process now: nothing is known to watch the PR.
			return unsettledArm(res, pr, OutcomeUnknown, reasonOwnerNotLive)
		}
	}
	return unsettledArm(res, pr, OutcomeUnknown, reasonRecordUnknown)
}

// recordStopped marks the current generation of (repo, pr) stopped after a host
// stop. The record is never deleted; an unreadable or refused one is left alone and
// said so.
func recordStopped(dir, repo, pr string) {
	sup := openSupervision(dir)
	rec, exists, err := sup.read(repo, pr)
	if err == nil && exists {
		err = sup.stop(repo, pr, rec.Generation, nil)
	}
	if err != nil && !errors.Is(err, errSupervisionStale) {
		fmt.Fprintf(os.Stderr, "cenci babysit: PR #%s: the supervision record was not marked stopped: %v\n", pr, err)
	}
}

// selfProc is this process's identity (pid and start time) for the record.
func selfProc() procID { return procOf(os.Getpid()) }

// supervisionParent is this process's parent (pid and start time), the only
// process whose requested record request may adopt (#1786): the daemon, for an
// arming child it spawned. Adoption also needs the record to name this process as
// the child the daemon started (#1888), so a sibling child of the same daemon cannot
// take it. It is read from the process table, never from the environment, so
// nothing a caller exports lets a `cenci babysit` skip the request or take over a
// record. A test seam, like startSupervisor.
var supervisionParent = func() procID { return procOf(os.Getppid()) }

// procOf is pid's identity through the supervision probe; a start time that cannot
// be read stays empty, which the liveness rule then judges by pid alone.
func procOf(pid int) procID {
	start, _ := supervisionProbe(pid)
	return procID{PID: pid, Start: start}
}

// resolveLaunchTarget resolves the tmux session, the tmux server socket it
// lives on and the start directory every launch() call will target, at arm time
// (#975): an explicit Options field wins over ambient resolution, mirroring
// run.Opts's own "flag > current tmux session" precedence -- so a detached
// child or a `--once` invocation that already carries --session/--dir never
// re-resolves. Dir falls back from an explicit flag to `git rev-parse
// --show-toplevel` to os.Getwd(), computed independently of (and stored
// separately from) RepoRoot. An explicit relative Dir is made absolute here (#1934),
// where the arming parent and the detached child both resolve it, so the recorded
// LaunchDir is the directory the arm named and a recovery can use it. When no
// session can be resolved at all (armed outside tmux), arming must still succeed --
// this only warns to stderr and returns an empty session, which launch() later gates
// on (AC 6).
//
// The socket (#1431) is the explicit --tmux-socket value when given. Otherwise,
// for a session resolved from the arming pane, it is the first field of $TMUX:
// the server that bare lookup actually queried (inlined, because this package
// cannot import internal/run). An explicit --session without a socket stays ""
// -- the legacy bare behaviour -- since nothing says which server holds it.
func resolveLaunchTarget(o Options) (session, socket, dir string) {
	session = strings.TrimSpace(o.Session)
	socket = o.TmuxSocket
	if session == "" {
		if s, err := currentTmuxSession(); err == nil {
			session = s
			if socket == "" {
				socket, _, _ = strings.Cut(os.Getenv("TMUX"), ",")
			}
		} else {
			fmt.Fprintf(os.Stderr, "cenci babysit: %v -- no repair window can be opened until you re-arm from inside a tmux pane\n", err)
		}
	}
	dir = strings.TrimSpace(o.Dir)
	if dir != "" && !filepath.IsAbs(dir) {
		// #1934: the recorded directory outlives the shell that gave it, and a recovery
		// start treats one that is not absolute as gone, so a relative --dir is recorded
		// as the directory it named when the arm ran. An Abs that fails (no working
		// directory) keeps the relative text, which recovery then reads as gone.
		if abs, err := filepath.Abs(dir); err == nil {
			dir = abs
		}
	}
	if dir == "" {
		dir = gitToplevel()
		if dir == "" {
			if wd, err := os.Getwd(); err == nil {
				dir = wd
			}
		}
	}
	return session, socket, dir
}

// gitToplevel runs `git rev-parse --show-toplevel` via the package's command
// seam, returning "" on any failure -- the shared implementation behind both
// localRepoRoot and resolveLaunchTarget's dir fallback, which both need the
// checkout root and both already tolerate a "" result (localRepoRoot's own
// documented fail-open contract, and resolveLaunchTarget's further
// os.Getwd() fallback).
func gitToplevel() string {
	out, err := command("git", "rev-parse", "--show-toplevel")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// logPath is the detached supervisor's per-repo/PR stdout/stderr log path
// (#975), sharing statePath's hash-prefix convention: one per repo/PR,
// keeping the repo name off disk, and staying outside BlocksClose's *.json
// glob (auto-adopted answer #6).
func logPath(dir, repo, pr string) string {
	sum := sha256.Sum256([]byte(repo))
	return filepath.Join(dir, hex.EncodeToString(sum[:6])+"-"+pr+".log")
}

// openSupervisorLog opens (creating if needed) the detached supervisor's
// append-mode, 0600 log file. O_CREATE's mode argument only applies at
// creation, so an explicit Chmod normalizes a pre-existing looser-permission
// file to 0600 too (AC 5).
func openSupervisorLog(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(0600); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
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

// run is Run's body. The arming branch reports its ArmResult (every non-confirmed
// outcome with the human error text); the supervisor paths return the zero one.
func run(o Options) (ArmResult, error) { return runWith(o, armStart{}) }

// armStart is what a caller that already knows more than `cenci babysit <pr>` does
// hands the arming branch. A set repo is used instead of a `gh repo view`; a set
// claimed is a recovery claim already written at that generation (#1848), so the
// request step is skipped and the supervisor confirms exactly that generation. A set
// exe is the binary the supervisor is started as (#1934: the recovery start's
// selfexe.Resolve result); empty is os.Args[0], as every other start has always run it.
type armStart struct {
	repo    string
	claimed int64
	exe     string
}

// runWith is run with an explicit repository and, for recovery, an already-claimed
// generation. The zero armStart is run.
func runWith(o Options, start armStart) (ArmResult, error) {
	if reason := sandbox.AgentDisabledReason(o.Agent); reason != "" {
		return ArmResult{}, fmt.Errorf("%s", reason)
	}
	if o.Interval < time.Minute {
		o.Interval = time.Minute
	}
	if o.Interval > time.Hour {
		o.Interval = time.Hour
	}
	if _, err := strconv.Atoi(o.PR); err != nil {
		return ArmResult{}, fmt.Errorf("PR must be a number")
	}
	// A detached supervisor started with its generation and repo (#1739) skips the
	// gh lookup: it confirms its record before any gh call.
	gen, handoff, err := handoffEnv(o)
	if err != nil {
		return ArmResult{}, err
	}
	repo := os.Getenv(envRepo)
	switch {
	case start.repo != "":
		repo = start.repo
	case !handoff:
		if repo, err = repository(); err != nil {
			return ArmResult{}, err
		}
	}
	// Forward to the host daemon over the event socket instead of spawning a
	// local supervisor (#1094): CENCI_SANDBOX=1 marks a container-side
	// invocation, CENCI_BABYSIT_SUPERVISOR is only ever set on the detached
	// supervisor child itself (never the container's outer invocation), and
	// --once never forwards -- unchanged in and out of the container.
	if !o.Once && os.Getenv("CENCI_BABYSIT_SUPERVISOR") == "" && os.Getenv("CENCI_SANDBOX") == "1" {
		return forwardArm(o, repo)
	}
	dir, err := stateDir(o.StateDir)
	if err != nil {
		return ArmResult{}, err
	}
	path := statePath(dir, repo, o.PR)
	lockPath := path + ".lock"
	if !o.Once && os.Getenv("CENCI_BABYSIT_SUPERVISOR") == "" {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return ArmResult{}, err
		}
		if err := os.Chmod(dir, 0700); err != nil {
			return ArmResult{}, err
		}
		// #1739: the supervision record decides who may start a supervisor. A live
		// confirmed owner is a duplicate and an arm in flight is pending, both
		// writing nothing; an unreadable record refuses the arm untouched. Only
		// then is a lock looked at, and a lock alone is never an owner.
		sup := openSupervision(dir)
		res := ArmResult{PR: prNumber(o.PR), Repo: repo, Where: WhereHost, recovery: start.claimed > 0}
		self := selfProc()
		// The record the daemon wrote for a forwarded arm is adopted here only when
		// the daemon is this process's parent and the record names this process as
		// the child the daemon started (#1786, #1888); a shell-run arm cannot adopt.
		// The daemon records its child right after the start, so a first read can
		// still see the parent's record with no child: it is read again every
		// supervisionPoll for at most adoptionChildWait. A record that names
		// another child, or one that is not the parent's launch-origin record, is
		// in flight at once and never waited on.
		// A recovery claim (#1848) already wrote its requested record at the claimed
		// generation, so it asks for nothing and adopts nothing.
		verdict, rec := verdictFresh, supervisionRecord{Generation: start.claimed}
		var err error
		if start.claimed == 0 {
			parent, origin := supervisionParent(), originOf(os.Getenv(sandbox.LaunchIDEnvName), self)
			verdict, rec, err = sup.requestAdopting(repo, o.PR, origin, self, parent)
			for deadline := time.Now().Add(adoptionChildWait); err == nil && verdict == verdictInFlight && awaitingDaemonChild(rec, parent); {
				remaining := time.Until(deadline)
				if remaining <= 0 {
					break
				}
				time.Sleep(min(supervisionPoll, remaining))
				verdict, rec, err = sup.requestAdopting(repo, o.PR, origin, self, parent)
			}
		}
		if err != nil {
			return refusedArm(res, err.Error())
		}
		res.Generation = rec.Generation
		switch verdict {
		case verdictDuplicate:
			res.Outcome, res.ownerPID = OutcomeDuplicate, rec.Owner.PID
			return res, fmt.Errorf("supervisor already running for PR #%s (%d)", o.PR, rec.Owner.PID)
		case verdictInFlight:
			return unsettledArm(res, o.PR, OutcomePending, reasonArmInFlight)
		}
		if err := clearStaleLock(lockPath, o.PR); err != nil {
			if errors.Is(err, ErrSupervisorUnverified) {
				reason := fmt.Sprintf("supervisor already running for PR #%s with no confirmed supervision record; run `cenci babysit stop %s`, then arm again", o.PR, o.PR)
				_ = endFailedArm(res, sup, repo, o.PR, reason)
				return refusedArm(res, reason)
			}
			return armFailed(res, sup, repo, o.PR, err, reasonLockUncleared)
		}
		// Resolve the PR's closing issues and publish the close guard's
		// join key *before* forking the child (#924 D3): `cenci babysit`
		// returns as soon as it has detached its child, so the child's own
		// eager save (below) gives Phase 9 no happens-before edge. A failed
		// gh pr view here is non-fatal (AC 9) -- arming must still succeed
		// even when gh/the network is unavailable; the child's own first
		// tick will retry the same read.
		var pr prView
		ghErr := ghJSON(&pr, "pr", "view", o.PR, "--repo", repo, "--json", prViewFields)
		_, statErr := os.Stat(path)
		preexisting := statErr == nil
		// #1472: strict. An unreadable or undecodable state is never mistaken for an
		// empty one (the old fail-open load started from empty PendingKeys and
		// overwrote the file): arming refuses, names the path, leaves the file
		// byte-identical and starts no supervisor. `cenci babysit stop` removes the
		// file, which is the documented recovery.
		s, err := readStrictForRun(path)
		if err != nil {
			return armFailed(res, sup, repo, o.PR, err, reasonStateRefused)
		}
		// A stopped state (and one an earlier supervisor cleared) records no agent:
		// any agent may adopt it, keeping its feedback bookkeeping.
		if s.Repo != "" && (s.Repo != repo || (s.Agent != "" && s.Agent != o.Agent)) {
			return armFailed(res, sup, repo, o.PR, errors.New("existing supervisor state belongs to different repository or agent"), reasonStateRefused)
		}
		// Before the "arming" overwrite below, which would hide the old
		// needs-input status the derivation keys on.
		deriveLegacyCIPause(&s)
		s.PR = o.PR
		s.SchemaVersion = stateSchemaVersion
		s.Repo = repo
		s.Agent = o.Agent
		s.LocalModeSupport = false
		s.WakeSupport = false
		s.WaitReasonSupport = false
		s.Status = "arming"
		s.PID = 0
		if ghErr == nil {
			s.ClosingIssues = nil
			for _, i := range pr.ClosingIssuesReferences {
				s.ClosingIssues = append(s.ClosingIssues, i.Number)
			}
			// #870: pin the automerge grant inputs before the save below, so the
			// state file carries the pin before the supervisor ever starts. An
			// existing pin (a re-arm) is never replaced.
			pinGrantIfAbsent(&s, pr)
			// Never downgrade an already-recorded verdict on a re-arm
			// (Decision, AC 12/13) -- only fill it in when nothing has
			// published one yet.
			if s.CIStatus == "" {
				s.CIStatus = ciStatusUnknown
			}
			// The settle clock must be maintained whenever the verdict being
			// published is ciStatusUnknown, whether freshly set above or
			// inherited as-is from the loaded state (#924 Q&A 16) -- a re-arm
			// over a state whose CIStatus was already "unknown" from a prior
			// episode still needs its clock restarted against the fresh
			// HeadRefOID just read, or a stale/already-elapsed clock would
			// carry forward untouched and BlocksClose would fail open
			// immediately after arming.
			if s.CIStatus == ciStatusUnknown {
				noteChecksUnknown(&s, pr.HeadRefOID)
			}
		} else {
			// Best-effort only (AC 9): the arm must still proceed even when
			// gh/the network is unavailable, but a silent failure here would
			// leave ClosingIssues/CIStatus unpublished until the detached
			// child's own first tick succeeds -- with zero operator-visible
			// signal in the exact window #924 exists to close (mirrors
			// resolveLaunchTarget's own best-effort stderr convention below).
			fmt.Fprintf(os.Stderr, "cenci babysit: could not resolve closing issues yet (%v); the guard will pick them up on the first tick\n", ghErr)
		}
		s.UpdatedAt = time.Now().UTC()
		if err := save(path, s); err != nil {
			return armFailed(res, sup, repo, o.PR, err, reasonStateRefused)
		}
		session, socket, launchDir := resolveLaunchTarget(o)
		lp := logPath(dir, repo, o.PR)
		logFile, err := openSupervisorLog(lp)
		if err != nil {
			return armFailed(res, sup, repo, o.PR, fmt.Errorf("open supervisor log %s: %w", lp, err), reasonNotStarted)
		}
		argv := []string{"babysit", o.PR, "--agent", o.Agent, "--interval", o.Interval.String(), "--state-dir", dir, "--session", session, "--dir", launchDir}
		// The supervisor re-resolves its launch target from this argv, so the
		// socket the session was found on rides along when one is known (#1431);
		// with none the argv is unchanged and the child records no socket.
		if socket != "" {
			argv = append(argv, "--tmux-socket", socket)
		}
		cmd := exec.Command(cmp.Or(start.exe, os.Args[0]), argv...)
		// Every spawn is scrubbed (#1934): the inherited launch IDs and handoff values
		// never reach the child, which gets only the handoff appended here.
		cmd.Env = append(ScrubSupervisorEnv(os.Environ()), "CENCI_BABYSIT_SUPERVISOR=1", envGeneration+"="+strconv.FormatInt(res.Generation, 10), envRepo+"="+repo)
		cmd.Stdin = nil
		cmd.Stdout = logFile
		cmd.Stderr = logFile
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := startSupervisor(cmd); err != nil {
			_ = logFile.Close()
			if !preexisting {
				// Only a state file the parent itself created fresh is
				// removed on failure -- a pre-existing supervisor state
				// must never be wiped out by a failed re-arm (#924). The
				// `preexisting` stat, however, was taken before this
				// parent's own save/Start ran, so a concurrent `cenci
				// babysit` for the same PR can race in between: re-load the
				// file now and only remove it if it still looks like this
				// parent's own untouched arming write (Status "arming", PID
				// 0, same repo/PR) -- if some other arm's child has already
				// taken it over (e.g. a nonzero PID), leave it alone rather
				// than clobbering a supervisor that now owns it.
				if reloaded := load(path); reloaded.Status == "arming" && reloaded.PID == 0 && reloaded.Repo == repo && reloaded.PR == o.PR {
					_ = os.Remove(path)
				}
			}
			return armFailed(res, sup, repo, o.PR, fmt.Errorf("start supervisor: %w", err), reasonNotStarted)
		}
		// The parent's own fd is no longer needed once the child inherits it
		// across Start(); the child keeps writing to the same underlying file
		// via its own inherited descriptor.
		_ = logFile.Close()
		res.spawned = true
		if cmd.Process != nil {
			if err := sup.spawned(repo, o.PR, res.Generation, procOf(cmd.Process.Pid)); err != nil {
				fmt.Fprintf(os.Stderr, "cenci babysit: PR #%s: could not record the supervisor process: %v\n", o.PR, err)
			}
		}
		res.logPath = lp
		return settleArm(res, sup, repo, o.PR, cmd)
	}
	lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		if os.IsExist(err) {
			return ArmResult{}, fmt.Errorf("supervisor already owns PR #%s; stop it before using --once", o.PR)
		}
		return ArmResult{}, err
	}
	_, _ = fmt.Fprintf(lock, "%d\n", os.Getpid())
	_ = lock.Close()
	defer func() {
		_ = os.Remove(lockPath)
	}()
	// #1739: the detached child confirms its record as soon as it holds the lock,
	// before any gh call. A rejected confirmation (a stale generation, a refused or
	// stopped record, an unreadable one) ends it without supervising; the deferred
	// lock removal above runs.
	var sup *supervisionStore
	owner := selfProc()
	if handoff {
		sup = openSupervision(dir)
		if err := sup.confirm(repo, o.PR, gen, owner); err != nil {
			return ArmResult{}, fmt.Errorf("supervision handoff rejected: %w", err)
		}
	}
	s, err := readStrictForRun(path)
	if err != nil {
		return ArmResult{}, err
	}
	if s.Repo != "" && (s.Repo != repo || (s.Agent != "" && s.Agent != o.Agent)) {
		return ArmResult{}, errors.New("existing supervisor state belongs to different repository or agent")
	}
	// Before the startup status write below, which would hide the old
	// needs-input status the derivation keys on.
	deriveLegacyCIPause(&s)
	s.PR = o.PR
	s.SchemaVersion = stateSchemaVersion
	s.LocalModeSupport = true
	s.WakeSupport = true
	s.WaitReasonSupport = true
	s.Repo = repo
	s.Agent = o.Agent
	s.IntervalSeconds = int64(o.Interval.Seconds())
	if s.CurrentDelaySeconds == 0 {
		s.CurrentDelaySeconds = s.IntervalSeconds
	}
	// #1712: the host's backoff ceiling and PR probe interval, read once per
	// supervisor (a changed key takes effect on re-arm), with one log line per
	// fallback. A check that was scheduled by an earlier supervisor is not this
	// one's: the first tick runs now, and --once never schedules one.
	settings, settingsLines := loadHostSettings(o.Interval)
	for _, line := range settingsLines {
		fmt.Fprintf(os.Stderr, "babysit: PR #%s: %s\n", o.PR, line)
	}
	s.NextCheckAt, s.ProbeIntervalSeconds = time.Time{}, 0
	waits := &waiter{pr: o.PR, repo: repo, statePath: path, probe: settings.probe}
	s.PID = os.Getpid()
	// A restarted supervisor over a CI-paused state stays needs-input until its
	// first tick, rather than briefly reading as running (#1456). So does one
	// over a recorded head-move hold (#1539), or an unsupported or exhausted
	// branch update (#1475), which only `cenci babysit reset` clears. A recorded
	// launch-target hold (#1711) also keeps it, until the first tick re-checks the
	// target.
	s.Status = "running"
	if s.CIRepairPaused || s.HeadMoveHold != nil || branchUpdateHeld(&s) || s.HoldReason != "" {
		s.Status = "needs-input"
	}
	// #1713: the wait recorded by an earlier supervisor is not this one's; a
	// restarted needs-input supervisor shows its cause before its first tick.
	clearWait(&s)
	recordNeedsInput(&s)
	s.RepoRoot = localRepoRoot()
	s.LaunchSession, s.LaunchSocket, s.LaunchDir = resolveLaunchTarget(o)
	// Fill in a blocking verdict + settle clock only when nothing has
	// published one yet (#924 AC 13): a re-arm over an existing state file
	// (e.g. one the detaching parent already wrote, or a prior episode's
	// verdict) must never be downgraded, but a truly fresh state (no parent,
	// e.g. `--once`) needs *some* verdict recorded before the first tick, or
	// this eager save (below) publishes ClosingIssues with no CIStatus to
	// pair it with, and BlocksClose's closesIssue match finds an empty
	// verdict that (pre-#924) allowed the close outright.
	if s.CIStatus == "" {
		s.CIStatus = ciStatusUnknown
		noteChecksUnknown(&s, "")
	}
	// Persist once *before* the first poll: `cenci close` reads this file to
	// decide whether a supervisor still owns the ticket, and without an eager
	// save there is an arm-to-first-poll window (a full interval wide) in
	// which the supervisor is live but invisible to the guard (#787).
	s.UpdatedAt = time.Now().UTC()
	if err := save(path, s); err != nil {
		return ArmResult{}, err
	}
	// #1475: the branch update persists its attempt through this before the call,
	// so a supervisor that dies mid-call restarts to find the pair already tried.
	checkpoint := func() error {
		s.UpdatedAt = time.Now().UTC()
		return save(path, s)
	}
	for {
		// #1712 P32: a wake marker is served by the tick about to run.
		consumeWakeMarker(path)
		terminal, delay, err := tickWithSettings(&s, checkpoint, settings)
		s.UpdatedAt = time.Now().UTC()
		if err != nil {
			held := s.HoldReason != ""
			if held && errors.Is(err, errLaunchTargetGone) {
				// Held for a missing launch target (#1711) and failing because of it:
				// the supervisor stays needs-input and re-checks at the armed
				// interval, with no backoff, so it resumes within one interval of the
				// target returning.
				s.Status = "needs-input"
				s.CurrentDelaySeconds = s.IntervalSeconds
			} else {
				// Any other failure backs off, held or not: a gh outage on a held
				// supervisor must not poll at the armed interval. A held one keeps
				// its needs-input status and its hold.
				s.Status = "retrying"
				if held {
					s.Status = "needs-input"
				}
				s.CurrentDelaySeconds *= 2
				if s.CurrentDelaySeconds < 60 {
					s.CurrentDelaySeconds = 60
				}
				capDelay(&s, settings.ceiling)
			}
			// #1713: a held supervisor (needs-input) keeps its cause over the
			// failure's own record; any other status keeps the failing site's, and a
			// failure at a site that records none still names its status.
			recordNeedsInput(&s)
			recordFailedTick(&s)
			wait := time.Duration(s.CurrentDelaySeconds) * time.Second
			if !o.Once {
				recordNextCheck(&s, wait, settings)
			}
			if saveErr := save(path, s); saveErr != nil && held {
				// The hold and the launch-target switch live in this state file: a
				// failed write loses them on a restart, so it is never silent.
				fmt.Fprintf(os.Stderr, "babysit: PR #%s: could not persist state: %v\n", s.PR, saveErr)
			}
			if o.Once {
				s.PID = 0
				return ArmResult{}, err
			}
			waits.waitForNextTick(wait)
			continue
		}
		if terminal {
			_ = os.Remove(path)
			// The PR is over: the owning child ends its own supervision record
			// (owner and generation checked); it stays, so generations only grow.
			if sup != nil {
				if err := sup.stop(repo, o.PR, gen, &owner); err != nil {
					fmt.Fprintf(os.Stderr, "babysit: PR #%s: the supervision record was not marked stopped: %v\n", o.PR, err)
				}
			}
			return ArmResult{}, nil
		}
		if !o.Once {
			recordNextCheck(&s, delay, settings)
		}
		if err := save(path, s); err != nil {
			return ArmResult{}, err
		}
		if o.Once {
			return ArmResult{}, nil
		}
		waits.waitForNextTick(delay)
	}
}

// capDelay holds a backed-off delay at the host's ceiling (babysit.maxInterval,
// #1712; 60m by default), at both backoff sites: Run's failed tick and
// tickWithSettings' quiet tick.
func capDelay(s *State, ceiling time.Duration) {
	if limit := int64(ceiling / time.Second); s.CurrentDelaySeconds > limit {
		s.CurrentDelaySeconds = limit
	}
}

// tick is tickWith with no checkpoint: what every caller that does not persist
// the state mid-tick (the tests) uses.
func tick(s *State) (bool, time.Duration, error) {
	return tickWith(s, nil)
}

// tickWith is tickWithSettings with the fallback host settings (the 60m ceiling,
// probe off): the callers that run no Run loop (the tests) use it.
func tickWith(s *State, checkpoint func() error) (bool, time.Duration, error) {
	return tickWithSettings(s, checkpoint, fallbackSettings)
}

// tickWithSettings is one supervisor tick. checkpoint, when set, persists the
// state before the branch update's one mutation (#1475): if it fails, no update
// is made. Run passes a closure over save; tick passes nil. settings caps the
// quiet backoff and names what ends the wait in the quiet line (#1712).
func tickWithSettings(s *State, checkpoint func() error, settings hostSettings) (bool, time.Duration, error) {
	// The pre-step's has-session answer (#1711) is good for this tick only.
	defer func() { s.probe = nil }()
	// #1713: this tick records its own wait, so one that ends with no hold leaves
	// none (P30).
	clearWait(s)
	var pr prView
	if err := ghJSON(&pr, "pr", "view", s.PR, "--repo", s.Repo, "--json", prViewFields); err != nil {
		s.CIStatus = ciStatusUnknown
		// The PR body never decoded, so there is no fresh HeadRefOID to bind
		// the clock to; noteChecksUnknown with a blank headSHA neither
		// restarts nor adopts anything -- it only starts the clock if none
		// is running yet (#924 Q1: a genuine read failure shares the same
		// settle clock as the zero-checks cause).
		noteChecksUnknown(s, "")
		recordUpstreamReadFailure(s, reasonUpstreamPRUnreadable, err)
		// The logged reason only: the log's detail is the gh command line and its
		// class sits in the condition bracket, neither of them a hold reason.
		recordWait(s, reasonUpstreamPRUnreadable, conflictDetail(s, false), "")
		return false, 0, err
	}
	if pr.State == "MERGED" || pr.State == "CLOSED" {
		// #1469: a repair waiting for capacity is over with the PR. The wait is
		// dropped before Run removes the state file, so no record outlives it.
		dropCapacityWait(s)
		if pr.State == "MERGED" {
			_, _, _ = execGh("label", "create", "Implemented", "--repo", s.Repo, "--color", "6F42C1", "--description", "PR merged — done")
			var childErrs []error
			var closedChildren []int
			for _, i := range pr.ClosingIssuesReferences {
				if _, stderr, err := execGh("issue", "edit", strconv.Itoa(i.Number), "--repo", s.Repo, "--add-label", "Implemented", "--remove-label", "In Review"); err != nil {
					childErrs = append(childErrs, fmt.Errorf("label issue #%d: %s: %w", i.Number, strings.TrimSpace(stderr), err))
					continue
				}
				closedChildren = append(closedChildren, i.Number)
			}
			// #811: reconcile every native split-parent this tick's closed
			// children reach, before the terminal report below -- a held
			// parent (an unresolved gap report) still prints its own
			// distinguishable line first, and any graph/comment-read failure
			// joins alongside childErrs as a non-terminal error rather than
			// silently discarding the child relabel work that already
			// succeeded above.
			outcomes, parentErr := reconcileParents(s.Repo, closedChildren)
			for _, o := range outcomes {
				if o.Kind == parentOutcomeHeld {
					fmt.Printf("Parent #%d held: unresolved acceptance-criteria gap report on its comment thread; not auto-closing\n", o.Parent)
				}
			}
			if err := errors.Join(append(childErrs, parentErr)...); err != nil {
				return false, 0, err
			}
		}
		fmt.Printf("PR #%s %s: %s %s\n", s.PR, strings.ToLower(pr.State), pr.Title, pr.URL)
		return true, 0, nil
	}
	// #1711: a supervisor counting target-gone launch failures, or held for a
	// missing launch target, probes its recorded target once before anything
	// launches this tick. A live target ends the count and the hold; a gone one
	// moves to the live enrolled session when there is one. It runs after the
	// MERGED/CLOSED return (no tmux read for a finished PR) and before the
	// workers are probed, so the tick launches on the target it settled on.
	ensureLaunchTarget(s)
	// #1469: every live tick lets the shared admission ledger release the
	// reservations a complete tmux inventory proves gone, whoever made them, so the
	// next admitter sees the freed slots.
	ledgerHeld, ledgerKnown := reconcileCapacity(s)
	// Publish the close guard's join key from data this tick already fetched
	// — no extra API calls (#787) -- before the checks fetch runs, so a
	// checks failure still leaves it populated (#923).
	s.ClosingIssues = nil
	for _, i := range pr.ClosingIssuesReferences {
		s.ClosingIssues = append(s.ClosingIssues, i.Number)
	}
	// #870: the first successful view of a state with no pin (a failed arm read,
	// or a state written before the pin existed) pins here, before the checks
	// fetch, so a checks failure still leaves the pin persisted.
	pinGrantIfAbsent(s, pr)
	checks, err := fetchChecks(s.PR, s.Repo)
	if err != nil {
		s.CIStatus = ciStatusUnknown
		noteChecksUnknown(s, pr.HeadRefOID)
		recordUpstreamReadFailure(s, reasonUpstreamChecksUnreadable, err)
		recordWait(s, reasonUpstreamChecksUnreadable, conflictDetail(s, prConflicting(pr)), "")
		return false, 0, err
	}
	s.CIStatus = ciStatus(checks)
	if s.CIStatus == ciStatusUnknown {
		// Zero checks reported (#924 D2): start/maintain the same settle
		// clock a genuine read failure above uses.
		noteChecksUnknown(s, pr.HeadRefOID)
	} else {
		// Real checks are present again -- wipe any clock a prior tick's
		// zero-checks or read-failure observation started, so a later gap
		// starts its own fresh window (#924).
		clearChecksClock(s)
	}
	// Keep observing open PRs while local work is disabled. Preserve the
	// outstanding worker, attempt and feedback records for the next enabled
	// tick; no repair, attention window, branch update or merge may start.
	if hold := supervisorPolicy(s.Repo).WorkHold(); hold != "" {
		recordHold(s, hold, "", "")
		recordWait(s, hold, conflictDetail(s, prConflicting(pr)), "")
		dropCapacityWait(s)
		s.RepairWorkerLive = repairWorkerLive(s.RepairWorkerLive, false, nil, ledgerHeld, ledgerKnown)
		s.CurrentDelaySeconds = s.IntervalSeconds
		return false, time.Duration(s.CurrentDelaySeconds) * time.Second, nil
	}
	actionable := s.CIStatus == ciStatusPending || (s.CIStatus == ciStatusFailing && s.RepairPending)
	// #1457: branch-writer liveness comes from one pane inventory per tick,
	// read lazily the first time a decision needs it and memoized, so a quiet
	// green tick never probes. With no recorded session there is nothing to
	// read: launch() refuses with its own error instead. An unreadable inventory
	// fails the tick (watch/docs/error-handling.md), never "no worker".
	var observed *workerLiveness
	live := func() (workerLiveness, error) {
		if observed == nil {
			w := workerLiveness{}
			if s.LaunchSession != "" {
				var err error
				if w, err = observeWorkers(s); err != nil {
					recordUpstreamReadFailure(s, reasonWorkflowLaunchFailed, err)
					recordFailureWait(s, reasonWorkflowLaunchFailed, err, conflictDetail(s, prConflicting(pr)))
					return w, err
				}
			}
			observed = &w
		}
		return *observed, nil
	}
	// workerNotes carries this tick's recovery instructions into AutomergeDetail.
	var workerNotes []string
	// Conflict repair owns the branch ahead of CI repair and review work.
	conflicting := prConflicting(pr)
	if prConflictCleared(pr) && (s.ConflictNotifiedSHA != "" || s.ConflictRepairSHA != "" || s.ConflictFixAttempts != 0) {
		// Release before CI dispatch: even a CI retry-cap return must retain
		// the authoritative observation that this conflict episode ended. A
		// merge-repair worker that outlives GitHub's clear read may still push,
		// so the release waits for the first clear tick after it has ended.
		w, err := live()
		if err != nil {
			return false, 0, err
		}
		if w.mergeLive {
			fmt.Printf("PR #%s reports no merge conflicts, but merge-repair window %s-merge-repair is still running; keeping the conflict episode until it ends\n", s.PR, s.PR)
		} else {
			s.ConflictNotifiedSHA = ""
			s.ConflictRepairSHA = ""
			s.ConflictFixAttempts = 0
			s.Status = "running"
		}
	}
	// UNKNOWN is not proof that a repair finished. Keep other branch writers
	// deferred until GitHub authoritatively reports this episode clear.
	conflictHeld := conflicting || s.ConflictRepairSHA != "" || s.ConflictNotifiedSHA != "" || s.ConflictFixAttempts != 0
	if conflictHeld {
		actionable = true
	}
	var failing []string
	for _, c := range checks {
		if c.Bucket == "fail" {
			failing = append(failing, c.Name)
		}
	}
	// At most one branch writer launches per tick, in priority order: merge
	// repair for an observed conflict, then CI repair, then babysit-review
	// below. A live CI or merge worker for this PR suppresses all of them.
	ciLaunched := false
	// #1469: capWaiting is set when the admission ledger refused a repair this
	// tick (it waits for capacity); repairStarted when one was launched.
	capWaiting, repairStarted := false, false
	switch {
	case conflicting:
		// Merge repair is independent of automerge policy. A successful
		// dispatch keeps polling so a repaired push can release the hold.
		actionable = true
		if pr.HeadRefOID == "" {
			// No key to dedup on -- opening a window every tick would be
			// wrong (the Assumptions' degenerate case), so this only
			// observes and prints, leaving repair bookkeeping untouched.
			// reasonHeadSHAUnknown's own automerge hold already covers the
			// same underlying condition.
			fmt.Printf("PR #%s %s\n", s.PR, mergeRepairUnknownHead)
			recordWait(s, mergeRepairUnknownHead, mergeRepairDetail(s), "")
			break
		}
		outcome, err := repairConflict(s, pr, live)
		if err != nil {
			return false, 0, err
		}
		if outcome == repairHeld {
			// #1738: the missing-Claude hold is this tick's automerge decision, and
			// runAutomerge below would overwrite it. Mirror the WorkHold return
			// above: no capacity wait, and the delay back at the base interval, so
			// the hold is rechecked every tick.
			dropCapacityWait(s)
			s.RepairWorkerLive = repairWorkerLive(s.RepairWorkerLive, false, nil, ledgerHeld, ledgerKnown)
			s.CurrentDelaySeconds = s.IntervalSeconds
			return false, time.Duration(s.CurrentDelaySeconds) * time.Second, nil
		}
		capWaiting = outcome == repairWaiting
		repairStarted = outcome == repairLaunched
	case !conflictHeld && len(failing) > 0:
		if !s.CIRepairTracked && s.LastRepairedSHA != "" && s.LastRepairedSHA == pr.HeadRefOID {
			// Legacy hold: a state written before #1457 recorded this head's
			// launch without the tracking marker, and that worker (possibly a
			// pre-#1455 slug-named window) cannot be probed. Keep the old
			// same-head dedup and say how to recover, rather than silently
			// treating the worker as gone. A head change or a reset ends it.
			note := fmt.Sprintf("ci-repair was already launched for head commit %s by an earlier cenci version and cannot be tracked; let that worker finish in tmux session %s, or run cenci babysit reset %s to retry this head", pr.HeadRefOID, s.LaunchSession, s.PR)
			fmt.Printf("PR #%s has failing CI checks: %s\n", s.PR, note)
			workerNotes = append(workerNotes, note)
			break
		}
		w, err := live()
		if err != nil {
			return false, 0, err
		}
		if w.any() {
			// No launch and no attempt consumed, at this head or a new one:
			// an ended worker is retried on the first tick after it ends.
			fmt.Printf("PR #%s has failing CI checks at head commit %s; %s, no new window opened\n", s.PR, pr.HeadRefOID, w.describe(s.PR))
			break
		}
		if s.FixAttempts >= fixCap {
			// #1456: the CI budget is used up. Record the lasting paused
			// episode, open the one babysit-attention session for it, and fall
			// through -- the rest of the tick (merge repair, feedback, review,
			// automerge, MERGED/CLOSED detection on later ticks) keeps running.
			// Only CI repair is paused. The pause is cleared by a fresh green
			// result below or a host reset, never by a poll, push or restart.
			// #1457: reached only with no live writer, whether or not the head
			// ever changed.
			s.CIRepairPaused = true
			if !s.CICapNotified {
				if err := launch(s, "babysit-attention", s.PR+" CI retry cap reached", nil); err != nil {
					// One-decision-per-tick (Decision 7, #854): without this, a
					// failed workflow dispatch on an enabled automerge tick
					// returned tick's error with no automerge decision recorded
					// at all, leaving a stale decision from the previous tick
					// displayed. CICapNotified stays false, so Run's retry
					// backoff retries the notification on a later tick.
					recordUpstreamReadFailure(s, reasonWorkflowLaunchFailed, err)
					return false, 0, err
				}
				s.CICapNotified = true
			}
			break
		}
		outcome, err := dispatchCIRepair(s, pr, failing, w)
		if err != nil {
			recordUpstreamReadFailure(s, reasonWorkflowLaunchFailed, err)
			return false, 0, err
		}
		if outcome == repairWaiting {
			// #1469: the host is full. Nothing is consumed -- no retry budget, no
			// LastRepairedSHA -- and the tick stays at its base interval so the
			// repair is retried on the next poll.
			capWaiting = true
			actionable = true
			break
		}
		// Consume the CI retry budget only for work dispatched.
		ciLaunched = true
		repairStarted = true
		s.FixAttempts++
		s.RepairPending = true
		s.LastHeadSHA = pr.HeadRefOID
		// LastRepairedSHA is history now (#1457): liveness gates the next
		// launch. CIRepairTracked marks it as written under that rule, so it
		// is never mistaken for the legacy same-head hold above.
		s.LastRepairedSHA = pr.HeadRefOID
		s.CIRepairTracked = true
		actionable = true
	case !conflictHeld && s.CIStatus == ciStatusGreen:
		// #1456: only a fresh green result read from GitHub in this tick proves
		// a repair succeeded or the pause is over -- never a CIStatus saved from
		// an earlier tick, and never pending/unknown/zero checks, a read error
		// or a head change alone. The reset is independent of the head, so a
		// failed check rerun that goes green at the same commit ends the
		// episode too. A tick in a conflict hold never resets: conflict repair
		// keeps priority until the first non-held green tick. A notification
		// still pending when the PR turns green is dropped here. #1457: a green
		// read while a branch writer is live is not yet success (it may still
		// push), so the reset waits for the first green tick after it ends.
		if s.FixAttempts > 0 || s.RepairPending || s.CIRepairPaused || s.CICapNotified {
			w, err := live()
			if err != nil {
				return false, 0, err
			}
			if w.any() {
				fmt.Printf("PR #%s CI is green at head commit %s, but %s; keeping the CI retry episode until it ends\n", s.PR, pr.HeadRefOID, w.describe(s.PR))
				break
			}
		}
		s.FixAttempts = 0
		s.RepairPending = false
		s.LastHeadSHA = pr.HeadRefOID
		s.CIRepairPaused = false
		s.CICapNotified = false
		s.Status = "running"
	}
	// #1456: the status is needs-input for as long as the CI budget is used up
	// and unresolved, whatever the merge-repair block above set; once the green
	// reset clears the pause it keeps what the merge branch or the reset set
	// (running).
	if s.CIRepairPaused {
		s.Status = "needs-input"
	}
	// #1475: the head-pinned, non-force update of a clean BEHIND PR. It runs after
	// the conflict and CI repair decisions above, because conflict repair owns the
	// branch first and a writer launched this tick (or refused for capacity) defers
	// it; a live pane or ledger writer defers it inside. updateIssued keeps the
	// babysit-review launch below off the tick that moved the branch.
	launchedWriter := ""
	if ciLaunched {
		launchedWriter = "ci-repair"
	}
	updateInFlight, updateIssued, err := branchUpdateStep(s, pr, branchUpdateTick{
		conflictHeld: conflictHeld, launched: launchedWriter, waiting: capWaiting, live: live, checkpoint: checkpoint,
	})
	if err != nil {
		return false, 0, err
	}
	if updateInFlight {
		actionable = true
	}
	// Fully paginated (#854): fetchPaged follows every page up to
	// maxFeedbackPages, so a PR with more comments than one page no longer
	// silently misses them; commentsComplete records whether the traversal
	// actually proved completeness (a short/empty terminating page) or hit
	// the page cap while still full-sized.
	comments, commentsComplete, err := fetchPaged[comment]("repos/" + s.Repo + "/pulls/" + s.PR + "/comments")
	if err != nil {
		recordUpstreamReadFailure(s, reasonUpstreamCommentsUnreadable, err)
		return false, 0, err
	}
	// Fully paginated (#854): reviewsComplete feeds feedbackState.ReviewsComplete
	// (feedback.go), replacing #850's reviewsPageSize length tripwire with the
	// actual completeness signal from the traversal.
	reviews, reviewsComplete, err := fetchPaged[review]("repos/" + s.Repo + "/pulls/" + s.PR + "/reviews")
	if err != nil {
		recordUpstreamReadFailure(s, reasonUpstreamReviewsUnreadable, err)
		return false, 0, err
	}
	// #1472: ordinary PR discussion (`issues/<pr>/comments`). An unreadable read
	// returns before anything is touched (every key byte-identical, never an empty
	// set). A read that is not proven complete makes no discussion mutation, no
	// receipt consumption and no babysit-review launch, while the comment:/review:
	// pass below runs unchanged (Q&A 13). A complete read first consumes the
	// receipt of the outstanding launch (the only way a key becomes addressed from
	// here), then reconciles and detects discussion keys; reconcileFeedback's own
	// pass leaves discussion keys alone.
	discussion, discussionComplete, err := fetchDiscussion(s.Repo, s.PR)
	if err != nil {
		recordUpstreamReadFailure(s, reasonUpstreamDiscussionUnreadable, err)
		return false, 0, err
	}
	var discussionVerdict feedbackVerdict
	var receiptRejections []string
	// One lookup per login per tick, shared by receipt verification and the
	// launch's author-trust marking.
	permission := permissionResolver(s.Repo)
	if discussionComplete {
		receiptRejections = consumeReviewReceipt(s, discussion, permission)
		var changed bool
		discussionVerdict, changed = reconcileDiscussion(s, discussion)
		if changed {
			actionable = true
		}
	}
	// #897: snapshot the entry-time watermark before reconcileFeedback runs
	// below -- reconcileFeedback can advance s.LastCommentAt, so
	// detectNewFeedbackKeys compares this tick's new comments against this
	// snapshot rather than the (possibly already-advanced) live value. See
	// detectNewFeedbackKeys' own doc comment for why (AC 8's same-second
	// non-narrowing case).
	since := s.LastCommentAt
	// #850/#885/#897: re-fetch authoritative review-feedback state before
	// this tick's own new-feedback detection runs (reordered from "after,"
	// #897 AC 6/7/8) -- a brand-new comment on a thread GitHub already
	// reports resolved must not be classified away by this same tick's own
	// reconcile pass before the PendingKeys \ LaunchedKeys launch trigger
	// below ever sees it. Runs unconditionally, regardless of whether
	// automerge itself is enabled, since the launch-dedup/AddressedKeys
	// bookkeeping it performs matters independent of automerge.
	// reconcileFeedback also reclassifies every previously-addressed key
	// against fresh GitHub state (#885), so a reopened thread or review is
	// caught here even though its key already lives in AddressedKeys;
	// verdict.Reopened names any such key.
	actors := newLiveActorContext(s, permission)
	verdict := reconcileFeedback(s, reviews, reviewsComplete, actors)
	if len(verdict.Reopened) > 0 {
		actionable = true
	}
	keys, newest := detectNewFeedbackKeys(s, comments, reviews, since)
	if len(keys) > 0 {
		s.PendingKeys = append(s.PendingKeys, keys...)
		s.PendingCommentAt = newest
		s.PendingHeadSHA = pr.HeadRefOID
		actionable = true
	}
	// #897 (guards a #920 chain-suite regression): a newly-detected
	// CHANGES_REQUESTED review already superseded by a later effective
	// review from the same reviewer resolves immediately, in this same
	// tick -- unlike a comment on an already-resolved thread, a review's
	// resolution is fully determined by this tick's own already-fetched
	// reviews list (latestEffectiveReview), with no separate async fetch
	// whose result could go stale between detection and classification, so
	// there is no reason to defer it to the next tick the way the
	// comment-on-resolved-thread fix above must. Scoped to only the review
	// keys detectNewFeedbackKeys just returned -- never touches any
	// already-tracked pending/addressed key -- so it can never reintroduce
	// the comment-swallow bug the reorder above exists to fix. Gated on
	// reviewsComplete (#854): an unproven-complete reviews read must never
	// be trusted to declare a review already superseded.
	// #862: the same actor rule as every other resolution path -- the keys go
	// through classifyKey with this tick's actorContext, so a supersession by the
	// automation login (or any actor that fails the rule) leaves the key pending in
	// ActorHeldKeys, and a failed lookup leaves it pending under its own hold.
	if reviewsComplete {
		state := feedbackState{Reviews: reviews, ReviewsComplete: true, Attestations: s.ActorAttestations, Actors: actors, PR: s.PR}
		judged := map[string]keyVerdict{}
		for _, key := range keys {
			if strings.HasPrefix(key, "review:") {
				judged[key] = classifyKey(key, state)
			}
		}
		// A failed identity or timeline read holds the whole pass: no key moves.
		if actors.err != nil {
			hold, detail := feedbackErrHold(actors.err)
			verdict = combineHolds(verdict, feedbackVerdict{Hold: hold, Detail: detail})
			judged = nil
		}
		resolvedAny := false
		for _, key := range keys {
			v, ok := judged[key]
			if !ok {
				continue
			}
			switch v.Status {
			case keyResolved:
				s.PendingKeys = removeKeys(s.PendingKeys, []string{key})
				s.AddressedKeys = append(s.AddressedKeys, key)
				resolvedAny = true
			case keyActorDenied, keyActorLookupFailed:
				if v.Status == keyActorDenied {
					if s.ActorHeldKeys == nil {
						s.ActorHeldKeys = map[string]string{}
					}
					s.ActorHeldKeys[key] = v.Actor
				}
				hold, detail := holdFor(key, v, s.PR)
				verdict = combineHolds(verdict, feedbackVerdict{Hold: hold, Detail: detail})
			}
		}
		if resolvedAny && len(s.PendingKeys) == 0 && s.PendingCommentAt != "" {
			s.LastCommentAt = s.PendingCommentAt
			s.PendingCommentAt, s.PendingHeadSHA = "", ""
		}
	}
	// #885/#897/#1472: the single per-tick review launch trigger
	// (babysit-review), driven by PendingKeys \ LaunchedKeys \ HeldUntrustedKeys
	// (#1539) \ ActorHeldKeys (#862) \ ActorAttestations (#862) -- covers both this tick's brand-new keys
	// (detected above, after reconcileFeedback) and any key reconcileFeedback
	// just reopened above, exactly once per resolution episode (Decision 3).
	// Runs last, after both reconcileFeedback and detectNewFeedbackKeys, so
	// it always sees this tick's complete PendingKeys. A launch failure
	// still leaves the keys recorded as pending (merge safety must not
	// depend on launch success) but out of LaunchedKeys, so the very next
	// tick retries -- matching today's effectively-unbounded retry behavior,
	// no fixCap-style cap. #1457: review is the lowest-priority branch writer:
	// it waits while a conflict is held, when ci-repair launched this tick, and
	// while this PR's CI or merge worker is live. Deferred keys stay pending and
	// out of LaunchedKeys, so the first tick with no writer launches them.
	// #1472 (Q&A 8): the pane inventory is also read when a review launch is
	// outstanding, a launched discussion key still has no receipt, or the fleet
	// automerge switch is on, so a live review window holds automerge and the
	// ended-without-receipt hold knows the window has ended. A quiet tick with
	// automerge off and nothing outstanding still skips the probe.
	unreceipted := unreceiptedDiscussionKeys(s)
	fleetEnabled := loadFleetEnabled()
	if s.ReviewLaunch != nil || len(unreceipted) > 0 || fleetEnabled {
		if _, err := live(); err != nil {
			return false, 0, err
		}
	}
	reviewWindowLive := observed != nil && observed.reviewLive
	launchedNow := false
	// #1539: the head-move check runs once per launch, on the first tick that sees
	// its window ended with a known live head, before this tick's own launch and
	// before the holds are combined, so it also catches a push made after the
	// receipt was posted. An unknown live head defers it (automerge is already held
	// by the headsha stage): while the check is owed (reviewHeadCheckOwed) the
	// launch record is never cleared and no new babysit-review launch supersedes
	// it, so the next tick with a known head still runs it. Once raised, the hold
	// is re-asserted every tick until an attended host `resolve <pr> head:<sha>`
	// clears it.
	if s.ReviewLaunch != nil && !s.ReviewLaunch.HeadChecked && !reviewWindowLive && pr.HeadRefOID != "" {
		checkReviewLaunchHead(s, pr.HeadRefOID)
	}
	var headMoveVerdict feedbackVerdict
	if s.HeadMoveHold != nil {
		headMoveVerdict = feedbackVerdict{Hold: reasonHeadMovedUntrustedReview, Detail: "the PR head is now " + s.HeadMoveHold.HeadSHA}
	}
	// A launched key whose worker has ended with no receipt for its revision
	// holds, lowest precedence, with no relaunch (it is still in LaunchedKeys)
	// until `cenci babysit resolve` or an edit. Evaluated before this tick's own
	// launch so a key launched just now is never "ended".
	if discussionComplete && !reviewWindowLive && len(unreceipted) > 0 {
		discussionVerdict = combineHolds(discussionVerdict, feedbackVerdict{
			Hold:   reasonReviewWorkerEndedWithoutReceipt,
			Detail: unreceipted[0] + ": the review worker ended without a valid receipt; once handled, run " + resolveHint(s.PR, unreceipted),
		})
	}
	// The head-move hold is combined first, so it wins a tie at the top rank.
	verdict = combineHolds(headMoveVerdict, combineHolds(verdict, discussionVerdict))
	// #1539: a held untrusted key stays held only while it is pending; one that
	// resolved on GitHub (comment:/review:) or was resolved leaves the set.
	s.HeldUntrustedKeys = slices.DeleteFunc(s.HeldUntrustedKeys, func(k string) bool { return !slices.Contains(s.PendingKeys, k) })
	// #862: likewise a key held for its resolution actor stays held only while it is
	// pending.
	maps.DeleteFunc(s.ActorHeldKeys, func(k, _ string) bool { return !slices.Contains(s.PendingKeys, k) })
	if len(s.ActorHeldKeys) == 0 {
		s.ActorHeldKeys = nil
	}
	// The launch trigger described above is skipped on an unproven-complete
	// discussion read (a partial read cannot say which keys are pending). Held
	// untrusted keys are left out of it (#1539): only an edit, a reopen or a human
	// releases them. So are the keys held for their resolution actor (#862): GitHub
	// already reports them resolved, so a worker has nothing to address, and an
	// addressed key that returned to pending must not relaunch one. Nor do the keys
	// a human attested (`cenci babysit resolve`): a tick whose feedback pass returned
	// early on a fetch failure has not yet moved one to addressed, and a relaunch
	// there would run a worker on a thread a human vouched for. An attestation is
	// dropped once GitHub reports the thread unresolved, so a reopen still relaunches.
	// An attested key that stays keyUnknown (the thread was deleted or purged) stays
	// excluded until the thread reappears or the attestation is dropped: it already
	// holds under reasonReviewStateUnknown and a worker has nothing to act on.
	heldKeys := slices.Concat(s.HeldUntrustedKeys, slices.Collect(maps.Keys(s.ActorHeldKeys)), slices.Collect(maps.Keys(s.ActorAttestations)))
	if toLaunch := removeKeys(removeKeys(s.PendingKeys, s.LaunchedKeys), heldKeys); discussionComplete && !conflictHeld && !ciLaunched && !capWaiting && !updateIssued && len(toLaunch) > 0 {
		w, err := live()
		if err != nil {
			return false, 0, err
		}
		if w.any() {
			fmt.Printf("PR #%s has new review feedback, but %s; babysit-review waits for it\n", s.PR, w.describe(s.PR))
		} else if reviewHeadCheckOwed(s) {
			// The window has ended, so the check was deferred by an unknown live head:
			// a new launch would overwrite the record it needs. The keys stay pending
			// and unlaunched, no nonce is minted, and a tick with a known head launches.
			fmt.Printf("PR #%s has new review feedback, but the previous babysit-review launch's head check waits for a known PR head; babysit-review waits for it\n", s.PR)
		} else {
			plan := reviewLaunchKeys(s, toLaunch, discussion, comments, reviews, permission)
			for _, k := range plan.skipped {
				workerNotes = append(workerNotes, "author permission lookup failed for "+k+"; will retry")
			}
			if len(plan.held) > 0 {
				for _, k := range plan.held {
					if !slices.Contains(s.HeldUntrustedKeys, k) {
						s.HeldUntrustedKeys = append(s.HeldUntrustedKeys, k)
					}
				}
				fmt.Printf("PR #%s: holding untrusted review feedback for a write-access human, no worker launched for it: %s (capped: %s)\n", s.PR, strings.Join(plan.held, ", "), strings.Join(plan.capped, ", "))
			}
			if len(plan.keys) > 0 {
				outcome, err := launchBabysitReview(s, pr, plan.keys, plan.trusted, w)
				if err != nil {
					recordUpstreamReadFailure(s, reasonWorkflowLaunchFailed, err)
					return false, 0, err
				}
				// A refused review (#1469) leaves the keys pending and unlaunched,
				// the tick actionable, and launches the review on a later tick.
				capWaiting = capWaiting || outcome == repairWaiting
				launchedNow = outcome == repairLaunched
				repairStarted = repairStarted || launchedNow
				actionable = true
			}
		}
	}
	// The outstanding launch is cleared once its nonce is consumed (or every
	// discussion key it carried is resolved) and its window has ended. The pane
	// inventory was read before this tick's own launch, so a launch made now is
	// never cleared in the same tick: a comment:/review:-only launch is settled
	// the moment it exists and would otherwise lose its nonce before the worker's
	// zero-key receipt could consume it. #1539: a launch whose head check is still
	// owed is kept, settled or not, so the deferred check is not lost.
	if s.ReviewLaunch != nil && !launchedNow && !reviewWindowLive && !reviewHeadCheckOwed(s) && reviewLaunchSettled(s) {
		s.ReviewLaunch = nil
	}
	// blocked/failed receipts and the recovery for every hold the supervisor
	// cannot clear itself lead AutomergeDetail; status is recomputed every tick,
	// after the green reset above.
	// #1539: the head-move hold and the held untrusted keys also need a human, and
	// their recovery notes go first, ahead of every other note, because the notes
	// are capped at workerNoteMaxLen. #862: so do the keys held for their
	// resolution actor.
	var leadingNotes []string
	if s.HeadMoveHold != nil {
		leadingNotes = append(leadingNotes, headMoveNote(s.PR, s.HeadMoveHold))
	}
	if len(s.HeldUntrustedKeys) > 0 {
		leadingNotes = append(leadingNotes, heldUntrustedNote(s.PR, s.HeldUntrustedKeys))
	}
	if len(s.ActorHeldKeys) > 0 {
		leadingNotes = append(leadingNotes, actorHeldNote(s.PR, s.ActorHeldKeys))
	}
	// #1475: an unsupported or exhausted branch update also needs a human; it
	// stays needs-input, in this recompute and across a restart, until
	// `cenci babysit reset <pr>` clears the record.
	if note := branchUpdateHoldNote(s); note != "" {
		leadingNotes = append(leadingNotes, note)
	}
	needsHuman := needsHumanDiscussionKeys(s)
	if len(needsHuman) > 0 {
		workerNotes = append(workerNotes, needsHumanNote(s.PR, needsHuman))
	}
	// #1711: a recorded launch-target hold keeps it needs-input too, and keeps the
	// tick actionable, so a held supervisor polls at its armed interval with no
	// backoff and notices its target returning within one interval.
	if len(needsHuman) > 0 || len(leadingNotes) > 0 || s.HoldReason != "" {
		s.Status = "needs-input"
	} else if s.Status == "needs-input" && !s.CIRepairPaused && s.ConflictNotifiedSHA == "" {
		s.Status = "running"
	}
	if s.HoldReason != "" {
		actionable = true
	}
	// #1713: a needs-input tick records its cause and the command that clears it.
	recordNeedsInput(s)
	workerNotes = append(workerNotes, receiptRejections...)
	// A live writer keeps the tick actionable, holds automerge, and its
	// unknown-ownership notes lead the recorded AutomergeDetail, after the
	// human-recovery notes above.
	workerLive := observed != nil && observed.any()
	actionable = actionable || workerLive
	// #1469: the capacity wait lasts exactly as long as a repair is still refused;
	// a tick that needs none (it launched, or nothing is wanted) ends it. The live
	// repair worker is persisted for `cenci babysit status`; a quiet tick takes it
	// from the ledger's release above, with no pane read.
	if !capWaiting {
		dropCapacityWait(s)
	}
	s.RepairWorkerLive = repairWorkerLive(s.RepairWorkerLive, repairStarted, observed, ledgerHeld, ledgerKnown)
	if observed != nil {
		workerNotes = append(slices.Clone(observed.notes), workerNotes...)
	}
	workerNotes = append(leadingNotes, workerNotes...)
	if runAutomerge(s, pr, checks, verdict, commentsComplete, reviewsComplete, discussionComplete, workerLive, fleetEnabled, strings.Join(workerNotes, "; ")) {
		actionable = true
	}
	// #1539: on a complete discussion read (never a partial one, which cannot say
	// which receipts are still on the PR), the consumed nonces shrink to the ones a
	// current receipt comment still carries plus the outstanding launch's, after
	// this tick's own launch.
	if discussionComplete {
		outstanding := ""
		if s.ReviewLaunch != nil {
			outstanding = s.ReviewLaunch.Nonce
		}
		before := len(s.ConsumedReviewNonces)
		s.ConsumedReviewNonces = pruneConsumedReviewNonces(s.ConsumedReviewNonces, discussion, outstanding)
		if pruned := before - len(s.ConsumedReviewNonces); pruned > 0 {
			fmt.Printf("PR #%s: pruned %d consumed review nonce(s) no current receipt comment carries\n", s.PR, pruned)
		}
	}
	if actionable {
		s.CurrentDelaySeconds = s.IntervalSeconds
	} else {
		s.CurrentDelaySeconds *= 2
		capDelay(s, settings.ceiling)
		// #1712 P15: the quiet line says what ends the wait early.
		if settings.probe > 0 {
			fmt.Printf("PR #%s quiet — no new actionable work. Next check in ~%dm (backing off); a PR change ends the wait early (probe every %s), or run cenci babysit wake %s.\n", s.PR, s.CurrentDelaySeconds/60, durationText(settings.probe), s.PR)
		} else {
			fmt.Printf("PR #%s quiet — no new actionable work. Next check in ~%dm (backing off; probe off) — run cenci babysit wake %s to check now.\n", s.PR, s.CurrentDelaySeconds/60, s.PR)
		}
	}
	return false, time.Duration(s.CurrentDelaySeconds) * time.Second, nil
}

// repairConflict handles a conflicting tick with a known head (#1457: one
// writer per tick). A live CI or merge worker for this PR, ours or of unknown
// ownership, means no launch: the episode is recorded (a manual worker keeps
// ownership across a later UNKNOWN tick) and an ended worker is retried on the
// first tick after it ends. Otherwise the cap branch opens attention once per
// head, or merge-repair launches -- if Claude's merge-repair workflow is
// available (#1738) and the admission ledger grants it a slot (#1469). Without
// Claude it is repairHeld, checked before admission so no permit exists. A
// refusal is repairWaiting: it is recorded as a capacity wait and leaves the
// attempt count and the conflict episode untouched.
func repairConflict(s *State, pr prView, live func() (workerLiveness, error)) (repairOutcome, error) {
	// Probe even before our first recorded dispatch: a manually-started
	// repair owns the same branch and must not receive a second writer.
	w, err := live()
	if err != nil {
		return repairNone, err
	}
	switch {
	case w.any():
		if s.ConflictRepairSHA == "" {
			s.ConflictRepairSHA = pr.HeadRefOID
		}
		s.Status = "running"
		held := "repair already dispatched or " + w.describe(s.PR) + ", no new window opened"
		fmt.Printf("PR #%s has merge conflicts at head commit %s; %s\n", s.PR, pr.HeadRefOID, held)
		recordWait(s, held, mergeRepairDetail(s), "")
	case s.ConflictFixAttempts >= fixCap:
		recordWait(s, reasonMergeRepairRetryCap, mergeRepairDetail(s), resetCommand(s.PR))
		if s.ConflictNotifiedSHA != pr.HeadRefOID {
			if err := launch(s, "babysit-attention", s.PR+" "+reasonMergeRepairRetryCap, nil); err != nil {
				recordUpstreamReadFailure(s, reasonWorkflowLaunchFailed, err)
				return repairNone, err
			}
			s.ConflictNotifiedSHA = pr.HeadRefOID
		}
		s.Status = "needs-input"
	default:
		// #1738: merge-repair always runs Claude, so check Claude's workflow before
		// anything is admitted. Held here, no permit exists, no attempt is counted
		// and the conflict episode is untouched; the next tick rechecks.
		if InstalledMergeRepairRefusal() != "" {
			recordHold(s, reasonMergeRepairClaudeMissing, "merge-repair needs the built-in claude merge-repair workflow, which is not available; enable Claude or update cenci. Rechecked every tick, so the hold lifts once it is available.", "")
			s.Status = "needs-input"
			fmt.Printf("PR #%s has merge conflicts at head commit %s; %s, no merge-repair launched\n", s.PR, pr.HeadRefOID, reasonMergeRepairClaudeMissing)
			return repairHeld, nil
		}
		permit, reason := admitRepair(s, pr, capacity.KindMergeRepair, w)
		if permit == nil {
			recordCapacityWait(s, capacity.KindMergeRepair, reason)
			return repairWaiting, nil
		}
		if err := launch(s, "merge-repair", s.PR, permit); err != nil {
			recordUpstreamReadFailure(s, reasonWorkflowLaunchFailed, err)
			recordFailureWait(s, reasonWorkflowLaunchFailed, err, mergeRepairDetail(s))
			return repairNone, err
		}
		s.ConflictRepairSHA = pr.HeadRefOID
		s.ConflictFixAttempts++
		s.Status = "running"
		fmt.Printf("PR #%s has merge conflicts at head commit %s; opened merge-repair with Claude Opus\n", s.PR, pr.HeadRefOID)
		return repairLaunched, nil
	}
	return repairNone, nil
}

// dispatchCIRepair starts one finite ci-repair worker for the failing checks
// (#1455). The argument leads with the PR number, so `cenci run` names the
// window `<PR>-ci-repair`; the prose after it is unchanged. tick has already
// read the pane inventory and found no live writer (#1457), and w is that
// reading. The admission ledger must grant a slot first (#1469): a refusal is
// repairWaiting, recorded as a capacity wait, with nothing launched and nothing
// consumed. A `cenci run` that spawned the window but failed its post-spawn setup
// (exit 3) is a dispatched attempt: the worker is starting. Any other error is a
// launch that consumed nothing.
func dispatchCIRepair(s *State, pr prView, failing []string, w workerLiveness) (repairOutcome, error) {
	permit, reason := admitRepair(s, pr, capacity.KindCIRepair, w)
	if permit == nil {
		recordCapacityWait(s, capacity.KindCIRepair, reason)
		return repairWaiting, nil
	}
	prompt := fmt.Sprintf("%s PR #%s (%s) has failing CI checks: %s. Diagnose, fix, test, commit, and push without force-pushing.", s.PR, s.PR, pr.HeadRefName, strings.Join(failing, ", "))
	if err := launch(s, "ci-repair", prompt, permit); err != nil {
		if !errors.Is(err, errWindowSpawned) {
			return repairNone, err
		}
		fmt.Printf("warning: PR #%s: %v; the ci-repair window was spawned, counting the attempt as dispatched\n", s.PR, err)
	}
	return repairLaunched, nil
}

// consumeReviewReceipt verifies the outstanding launch's receipt against the
// complete discussion read and applies it onto s (#1472). The receipt is the only
// evidence that moves a discussion key to addressed: the nonce must be the
// recorded one, the author must have write permission (looked up only for a
// comment carrying the outstanding nonce), created_at must be after the launch,
// and each listed revision must equal the key's current body hash. An accepted
// receipt consumes the nonce; `addressed` and `no-action` keys move to
// AddressedKeys with their evidence, `blocked` and `failed` keys stay pending and
// launched (recorded, no relaunch for the same revision). It returns the
// rejection notes for automergeDetail.
func consumeReviewReceipt(s *State, comments []discussionComment, permission func(login string) writePermission) []string {
	res := verifyReceipt(s.ReviewLaunch, s.ConsumedReviewNonces, comments, discussionRevisionMap(comments), permission)
	var notes []string
	for _, r := range res.Rejections {
		notes = append(notes, r.String())
	}
	if !res.Accepted {
		return notes
	}
	notes = append(notes, res.Refused...)
	if s.ConsumedReviewNonces == nil {
		s.ConsumedReviewNonces = map[string]int64{}
	}
	s.ConsumedReviewNonces[res.Nonce] = res.ReceiptCommentID
	if s.DiscussionReceipts == nil {
		s.DiscussionReceipts = map[string]discussionReceipt{}
	}
	for _, key := range sortedKeys(res.Addressed) {
		rec := res.Addressed[key]
		markDiscussionAddressed(s, key, rec)
		if s.DiscussionRevisions == nil {
			s.DiscussionRevisions = map[string]string{}
		}
		s.DiscussionRevisions[key] = rec.Revision
	}
	for _, key := range sortedKeys(res.Unresolved) {
		s.DiscussionReceipts[key] = res.Unresolved[key]
	}
	return notes
}

// sortedKeys returns m's keys in comment-id order, so applying a receipt is
// deterministic.
func sortedKeys(m map[string]discussionReceipt) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, compareDiscussionKeys)
	return keys
}

// reviewLaunchPlan is reviewLaunchKeys' decision for one tick (#1539). keys are
// carried by the launch (none when no candidate is trusted) and trusted is the
// subset recorded as the launch's allow-list. skipped are keys whose author lookup
// failed (left pending, not held, retried next tick); held are the keys to hold
// for a write-access human, of which capped are the untrusted discussion keys
// past their launch cap.
type reviewLaunchPlan struct {
	keys, trusted, skipped, held, capped []string
}

// reviewLaunchKeys picks the feedback keys one babysit-review launch carries from
// the pending, unlaunched and unheld toLaunch: every comment:/review: key, plus at
// most maxReviewLaunchKeys discussion keys whose comment is still on the PR at the
// recorded revision (a deleted or just-edited comment is not launched; the rest
// stay pending and unlaunched for a later tick).
//
// Every candidate's author is looked up through permission (#1539): a discussion
// key's comment author, a comment: key's inline-comment `user.login` and a
// review: key's review `user.login`, read from this tick's already-fetched lists.
// An author missing from them is the empty login, which fetchWritePermission
// denies without a gh call. Granted (`admin`/`write`) keys are trusted: the launch
// records exactly these as its allow-list. A failed lookup (`unknown`: a gh error,
// timeout or decode failure) is not a denial: that key is skipped -- left pending
// and unlaunched, not carried, not held -- so the next tick looks again, exactly
// as the receipt-author lookup retries. A denied key is untrusted: a discussion
// key already carried in fixCap launches is capped and held; any other denied key
// rides along only with a trusted key (an untrusted discussion key marked
// `:untrusted` in the argument). With no trusted key, nothing launches: every
// denied key is held, unless some lookup was unknown, in which case only the
// capped keys are held this tick (the retried key may yet be trusted company).
func reviewLaunchKeys(s *State, toLaunch []string, discussion []discussionComment, comments []comment, reviews []review, permission func(login string) writePermission) reviewLaunchPlan {
	current := discussionRevisionMap(discussion)
	authors := map[string]string{}
	for _, c := range humanDiscussion(discussion) {
		authors[discussionKey(c.ID)] = c.Login
	}
	for _, c := range comments {
		authors["comment:"+strconv.FormatInt(c.ID, 10)] = c.User.Login
	}
	for _, r := range reviews {
		authors["review:"+strconv.FormatInt(r.ID, 10)] = r.User.Login
	}
	var plan reviewLaunchPlan
	var untrusted []string
	carried := map[string]bool{}
	discussionKeys := 0
	for _, k := range toLaunch {
		isDiscussion := isDiscussionKey(k)
		if isDiscussion {
			if discussionKeys >= maxReviewLaunchKeys {
				continue
			}
			if rev := s.DiscussionRevisions[k]; rev == "" || current[k] != rev {
				continue
			}
		}
		switch permission(authors[k]) {
		case writePermissionGranted:
			plan.trusted = append(plan.trusted, k)
		case writePermissionDenied:
			if isDiscussion && s.UntrustedLaunchCounts[k] >= fixCap {
				plan.capped = append(plan.capped, k)
				continue
			}
			untrusted = append(untrusted, k)
		default:
			plan.skipped = append(plan.skipped, k)
			continue
		}
		carried[k] = true
		if isDiscussion {
			discussionKeys++
		}
	}
	plan.held = slices.Clone(plan.capped)
	switch {
	case len(plan.trusted) > 0:
		for _, k := range toLaunch {
			if carried[k] {
				plan.keys = append(plan.keys, k)
			}
		}
	case len(plan.skipped) == 0:
		plan.held = append(plan.held, untrusted...)
	}
	return plan
}

// untrustedSuffix marks a discussion key in the babysit-review launch argument
// whose comment author lacks write permission.
const untrustedSuffix = ":untrusted"

// reviewLaunchArg renders the babysit-review argument: `<pr> --receipt-nonce
// <nonce>` followed by each carried discussion key with its revision,
// `discussion:<id>=<sha256>`, so the worker echoes revisions it was given rather
// than hashing bodies itself. comment:/review: keys ride in the launch record
// only (the worker resolves them from GitHub), exactly as the old launch passed
// just the PR. A discussion key not in trusted carries the `:untrusted` suffix
// (`discussion:<id>=<sha256>:untrusted`); trusted keys are unchanged.
func reviewLaunchArg(s *State, nonce string, keys, trusted []string) string {
	parts := []string{s.PR, "--receipt-nonce", nonce}
	for _, k := range keys {
		if isDiscussionKey(k) {
			token := k + "=" + s.DiscussionRevisions[k]
			if !slices.Contains(trusted, k) {
				token += untrustedSuffix
			}
			parts = append(parts, token)
		}
	}
	return strings.Join(parts, " ")
}

// launchBabysitReview dispatches one finite babysit-review worker for keys, with
// a fresh nonce bound to this launch (#1472). `cenci run` exit status 3 (window
// spawned, post-spawn setup failed) counts as dispatched, like ci-repair: the
// worker is starting. Any other failure consumes nothing: no nonce is recorded
// and the keys stay unlaunched. A still-outstanding earlier nonce is superseded
// (recorded in ConsumedReviewNonces with comment id 0), so a late receipt for it
// is a rejection. #1539: the launch records pr's head, the PR head it starts
// from, for the head-move check, and every dispatched launch (exit 3 included)
// counts once toward each untrusted discussion key's launch cap. #1469: the
// admission ledger must grant a slot first (w is the tick's worker liveness); a
// refusal is repairWaiting, recorded as a capacity wait, and mints and records
// nothing: no nonce is consumed and the keys stay pending and unlaunched.
func launchBabysitReview(s *State, pr prView, keys, trusted []string, w workerLiveness) (repairOutcome, error) {
	permit, reason := admitRepair(s, pr, capacity.KindBabysitReview, w)
	if permit == nil {
		recordCapacityWait(s, capacity.KindBabysitReview, reason)
		return repairWaiting, nil
	}
	nonce, err := newReviewNonce()
	if err != nil {
		settlePermit(s, "babysit-review", permit, false)
		return repairNone, err
	}
	launchedAt := launchClock()
	if err := launch(s, "babysit-review", reviewLaunchArg(s, nonce, keys, trusted), permit); err != nil {
		if !errors.Is(err, errWindowSpawned) {
			return repairNone, err
		}
		fmt.Printf("warning: PR #%s: %v; the babysit-review window was spawned, counting the launch as dispatched\n", s.PR, err)
	}
	if old := s.ReviewLaunch; old != nil {
		if _, used := s.ConsumedReviewNonces[old.Nonce]; !used {
			if s.ConsumedReviewNonces == nil {
				s.ConsumedReviewNonces = map[string]int64{}
			}
			s.ConsumedReviewNonces[old.Nonce] = 0
		}
	}
	s.ReviewLaunch = &reviewLaunchRecord{Nonce: nonce, LaunchedAt: launchedAt, Keys: slices.Clone(keys), TrustedKeys: slices.Clone(trusted), HeadSHA: pr.HeadRefOID}
	s.LaunchedKeys = append(s.LaunchedKeys, keys...)
	for _, k := range keys {
		if isDiscussionKey(k) && !slices.Contains(trusted, k) {
			if s.UntrustedLaunchCounts == nil {
				s.UntrustedLaunchCounts = map[string]int{}
			}
			s.UntrustedLaunchCounts[k]++
		}
	}
	return repairLaunched, nil
}

// checkReviewLaunchHead is the head-move check (#1539), run once per launch on
// the first tick that sees its window ended with a known live head: it marks the
// check done and, when the launch carried an untrusted key and its recorded head
// (empty for a legacy launch, which fails closed) differs from the live head,
// raises the head-move hold -- or, with one already recorded, replaces its head
// with this newer one, so a single resolve covers everything up to it.
func checkReviewLaunchHead(s *State, liveHead string) {
	l := s.ReviewLaunch
	l.HeadChecked = true
	if !launchCarriedUntrusted(l) || l.HeadSHA == liveHead {
		return
	}
	launchHead := l.HeadSHA
	if launchHead == "" {
		launchHead = "an unrecorded head"
	}
	fmt.Printf("PR #%s: the babysit-review launch that carried untrusted input started at %s and its window ended at head %s; holding for a human: %s\n", s.PR, launchHead, liveHead, headMoveResolveHint(s.PR, liveHead))
	if s.HeadMoveHold != nil {
		s.HeadMoveHold.HeadSHA, s.HeadMoveHold.LaunchHeadSHA, s.HeadMoveHold.Nonce = liveHead, l.HeadSHA, l.Nonce
		return
	}
	s.HeadMoveHold = &headMoveHold{HeadSHA: liveHead, LaunchHeadSHA: l.HeadSHA, Nonce: l.Nonce, RaisedAt: launchClock().UTC()}
}

// reviewHeadCheckOwed reports whether the outstanding launch's head-move check
// (#1539) has not run yet. The check sets HeadChecked whenever it runs with a known
// live head, whatever the launch carried, so an unchecked launch whose window has
// ended was deferred by an unknown head. It is the one predicate that gates both
// clearing the launch record and superseding it with a new launch: either would
// drop the recorded HeadSHA and skip the check, defaulting to allow (fail open).
func reviewHeadCheckOwed(s *State) bool {
	return s.ReviewLaunch != nil && !s.ReviewLaunch.HeadChecked
}

// headMoveResolveHint is the recovery for the head-move hold at head.
func headMoveResolveHint(pr, head string) string {
	return "review every change up to " + head + ", then run `cenci babysit resolve " + pr + " head:" + head + "`"
}

// headMoveNote is the head-move hold's AutomergeDetail note.
func headMoveNote(pr string, h *headMoveHold) string {
	return reasonHeadMovedUntrustedReview + ": the PR head is now " + h.HeadSHA + "; " + headMoveResolveHint(pr, h.HeadSHA)
}

// reviewLaunchSettled reports whether the outstanding launch needs no further
// receipt: its nonce was consumed by an accepted receipt, or no discussion key it
// carried is pending any more (resolved, or addressed some other way).
func reviewLaunchSettled(s *State) bool {
	if id, ok := s.ConsumedReviewNonces[s.ReviewLaunch.Nonce]; ok && id != 0 {
		return true
	}
	for _, k := range s.ReviewLaunch.Keys {
		if isDiscussionKey(k) && slices.Contains(s.PendingKeys, k) {
			return false
		}
	}
	return true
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
// the arming pane can be long gone by then. An empty recorded session (armed
// outside tmux) fails immediately with no probe and no `cenci run` call; a
// recorded session that no longer exists fails with an error naming it,
// again issuing zero `cenci run` calls -- never falling back to another
// session, never creating one (ticket Decision). The probe-error and
// session-absent branches are kept as separate returns
// (watch/docs/error-handling.md's rule against collapsing "probe errored"
// into "condition false"). A `cenci run` exit status 3 (window spawned,
// post-spawn setup failed) returns an error wrapping errWindowSpawned.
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
func launch(s *State, workflow, arg string, permit *capacity.Permit) error {
	if kind, charged := chargedKind(workflow); charged && (permit == nil || permit.Kind != kind) {
		return fmt.Errorf("launch %s: no capacity reservation for it: a branch-writing launch needs a permit from the admission ledger", workflow)
	}
	ran, err := runWorkflow(s, workflow, arg)
	settlePermit(s, workflow, permit, ran)
	return err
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
	agent := s.Agent
	policy := supervisorPolicy(s.Repo)
	if hold := policy.WorkHold(); hold != "" {
		return false, fmt.Errorf("launch %s held: %s", workflow, hold)
	}
	if policy.Agent != "" {
		agent = policy.Agent
	}
	if workflow == "merge-repair" {
		// #1738: merge-repair is exempt from the repo-agent override above. Its
		// built-in adapter is Claude-only and always runs Opus, so an enrollment's
		// agent, planAgent or implementAgent never reaches it.
		agent = mergeRepairAgent
	}
	args := []string{"run", workflow, arg, "--agent", agent, "--session", s.LaunchSession}
	if s.LaunchSocket != "" {
		args = append(args, "--tmux-socket", s.LaunchSocket)
	}
	if workflow == "merge-repair" {
		args = append(args, "--model", "opus")
	}
	if s.LaunchDir != "" {
		args = append(args, "--dir", s.LaunchDir)
	}
	args = append(args, "--unattended")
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
func repository() (string, error) {
	stdout, stderr, err := execGh("repo", "view", "--json", "nameWithOwner", "--jq", ".nameWithOwner")
	if err != nil {
		return "", fmt.Errorf("resolve repository: %s: %w", strings.TrimSpace(stderr), err)
	}
	r := strings.TrimSpace(stdout)
	if !strings.Contains(r, "/") {
		return "", errors.New("could not resolve owner/repository")
	}
	return r, nil
}
func stateDir(explicit string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		h, e := os.UserHomeDir()
		if e != nil {
			return "", e
		}
		base = filepath.Join(h, ".local", "state")
	}
	return filepath.Join(base, "cenci", "babysit"), nil
}
func statePath(dir, repo, pr string) string {
	sum := sha256.Sum256([]byte(repo))
	return filepath.Join(dir, hex.EncodeToString(sum[:6])+"-"+pr+".json")
}
func load(path string) State {
	var s State
	b, e := os.ReadFile(path)
	if e == nil {
		_ = json.Unmarshal(b, &s)
	}
	migrateState(&s)
	return s
}

// readStrictForRun is Run's state load (#1472): a missing file is a fresh state,
// but an unreadable or undecodable one fails with reasonStateUnreadable and the
// path (readStateStrict's error names it), so neither the arm nor the supervisor
// child ever starts from an empty PendingKeys.
func readStrictForRun(path string) (State, error) {
	s, err := readStateStrict(path)
	if errors.Is(err, os.ErrNotExist) {
		migrateState(&s)
		return s, nil
	}
	if errors.Is(err, errStateRefused) {
		// `stop` keeps a file the reader refused (it may belong to a live supervisor),
		// so the recovery is by hand: look at it, then remove it.
		return State{}, fmt.Errorf("%s: %w; check the file and remove it by hand if it is not a babysit state", reasonStateUnreadable, err)
	}
	if err != nil {
		return State{}, fmt.Errorf("%s: %w; `cenci babysit stop` removes the file if it cannot be recovered", reasonStateUnreadable, err)
	}
	return s, nil
}

// readStateStrict is load for callers that must not mistake an unreadable
// state for an empty one (#1300). It returns the migrated State it managed to
// decode -- zero when the file could not be read, possibly partly filled when
// decoding failed midway, exactly what load returns -- plus the read or decode
// error, which names path.
//
// The file is trusted as the supervision record and the recovery attempt file are
// (#1934): trustedFile first (a regular file owned by the uid with no group or other
// write bit; a symlink is neither), then an open with O_NOFOLLOW whose own fd is
// checked again, which closes the gap between the Lstat and the open, and a read
// capped at maxStateBytes. It is also opened non-blocking (#1850): a FIFO named like
// a state file would otherwise hang the reader, and the daemon's live-supervisor
// count reads every state file under its reservation mutex.
//
// A file refused for any of those reasons (a symlink, a regular file owned by another
// uid or writable by group or other, one over the cap) returns an error that names
// path and wraps errStateRefused, never fs.ErrNotExist (an absent path still does, so
// "no state" and "a state I must not read" stay apart) and never a decode error. A
// refusal is not "unreadable, so discard it": the file may belong to a live supervisor,
// so no caller removes or rewrites it (stopRepoOwned keeps it and fails; every other
// reader reports the PR as unreadable). A directory, FIFO or other non-regular file is
// the older plain "not a regular file" error: nothing a supervisor wrote, so the host
// stop's documented removal of an unreadable state still applies to it.
func readStateStrict(path string) (State, error) {
	if !trustedFile(path) {
		if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
			return State{}, fmt.Errorf("read babysit state %s: %w", path, errNotRegularState)
		}
		return State{}, refusedState(path, "a symlink, or not owned by this user, or writable by group or other")
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, syscall.ELOOP) {
		return State{}, refusedState(path, "a symlink")
	}
	if err != nil {
		return State{}, fmt.Errorf("read babysit state %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return State{}, fmt.Errorf("read babysit state %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return State{}, fmt.Errorf("read babysit state %s: %w", path, errNotRegularState)
	}
	// The same owner and mode rule on the open file, so a swap between the Lstat and
	// the open cannot slip a file past it.
	if st, ok := info.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != supervisionUID() || info.Mode().Perm()&0o022 != 0 {
		return State{}, refusedState(path, "not owned by this user, or writable by group or other")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxStateBytes+1))
	if err != nil {
		return State{}, fmt.Errorf("read babysit state %s: %w", path, err)
	}
	if len(b) > maxStateBytes {
		return State{}, refusedState(path, "larger than 4 MiB")
	}
	return decodeStateStrict(path, b)
}

// refusedState is readStateStrict's refusal: path, why, and errStateRefused.
func refusedState(path, why string) error {
	return fmt.Errorf("read babysit state %s: %w", path, fmt.Errorf("%w: %s", errStateRefused, why))
}

// decodeStateStrict is readStateStrict's decode step over bytes the caller
// already read from path: the migrated State it managed to decode, possibly
// partly filled when decoding failed midway, plus the decode error, which names
// path. List reads each file itself so it can inspect the bytes first.
func decodeStateStrict(path string, b []byte) (State, error) {
	var s State
	err := json.Unmarshal(b, &s)
	migrateState(&s)
	if err != nil {
		return s, fmt.Errorf("decode babysit state %s: %w", path, err)
	}
	return s, nil
}

// migrateState applies the schema migration (#885): a state persisted below
// stateSchemaVersion predates LaunchedKeys -- its PendingKeys already
// represents in-flight feedback dispatched under the old AddressedKeys-as-dedup
// scheme, so seed LaunchedKeys from it here, before Run() (or any other
// caller) ever overwrites s.SchemaVersion, so an upgraded supervisor with
// in-flight feedback does not fire one spurious review relaunch for
// work already dispatched. Both the standalone `load()` callers (BlocksClose,
// `cenci babysit status`) and Run()'s own startup load see the migrated value.
func migrateState(s *State) {
	if s.SchemaVersion < stateSchemaVersion {
		if len(s.PendingKeys) > 0 {
			s.LaunchedKeys = append(append([]string{}, s.LaunchedKeys...), s.PendingKeys...)
		}
		s.SchemaVersion = stateSchemaVersion
	}
}
func save(path string, s State) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err = os.WriteFile(tmp, b, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Sentinels classifying why StopRepo/StatusRepo failed, so the daemon can map
// each class to a fixed reason without ever relaying the error text (which
// names paths and PIDs) to a container (#1390 P33). The error text itself is
// the host CLI's message and stays byte-for-byte what `cenci babysit stop`
// printed before the split (#1390 P34).
var (
	// ErrNoSupervisor: no state file exists for the (repo, PR).
	ErrNoSupervisor = errors.New("no supervisor found")
	// ErrSupervisorUnverified: nothing was signalled or removed because the
	// recorded supervisor could not be verified: the state records a live PID
	// that is not the recorded cenci babysit process ("refusing to signal
	// pid"), or its PID is gone but the lock names a live supervisor for the PR
	// or cannot be parsed ("supervisor already running", #1490). Status also
	// uses it when a lock or supervision record prevents proving absence.
	ErrSupervisorUnverified = errors.New("recorded supervisor process could not be verified")
	// ErrStopFailed: signalling the verified supervisor or removing its state
	// failed.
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
// signals the recorded PID only after processOwned verifies it, then removes
// the state file. Unlike the host CLI's Stop, which keeps treating a corrupt
// or non-regular state as empty (a file the reader refuses, #1934, is kept in
// both), it reads the state strictly: a container-driven
// stop must never report success for a supervisor it could not identify.
// A recorded PID has three outcomes (#1490): owned and live (SIGTERM, then the
// state is removed), gone (processGone proved ESRCH: nothing is signalled, the
// stale lock is cleared, then the state is removed), or live but not ours
// (refused, state and lock untouched). A gone PID prints nothing here: the
// daemon reply carries no PID.
// Failures wrap ErrNoSupervisor, ErrStateUnreadable (state kept, message
// path-free), ErrSupervisorUnverified (a live PID that is not ours, or a lock
// naming a live supervisor or that cannot be parsed) or ErrStopFailed.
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
	// #1739: a stop that succeeded ends the supervision record's current generation.
	defer func() {
		if err == nil {
			recordStopped(dir, repo, cleanPR)
		}
	}()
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
	if errors.Is(rerr, errStateRefused) {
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
	if s.PID > 0 {
		if processOwned(s.PID, cleanPR) {
			// SIGTERM the verified supervisor, wait for it to exit and remove its
			// lock (it has no SIGTERM handler, so its deferred lock removal never
			// runs): Reset's sequence. The state is only rewritten after the
			// supervisor can no longer save over it (#1472).
			if e := terminateAndWait(s.PID, cleanPR); e != nil {
				return 0, &classifiedError{class: ErrStopFailed, cause: e, msg: e.Error()}
			}
			if e := os.Remove(path + ".lock"); e != nil && !os.IsNotExist(e) {
				return 0, &classifiedError{class: ErrStopFailed, cause: e, msg: e.Error()}
			}
			// The supervisor may have saved while it was dying: re-read before
			// rewriting.
			fresh, e := readStateStrict(path)
			switch {
			case errors.Is(e, os.ErrNotExist):
				return 0, nil // it finished (MERGED/CLOSED) and removed its own state
			case e != nil && (strict || errors.Is(e, errStateRefused)):
				return 0, &classifiedError{class: ErrStateUnreadable, cause: e, msg: fmt.Sprintf("babysit state for PR #%s could not be read", cleanPR)}
			case e != nil:
				unreadable = true
			default:
				s, unreadable = fresh, false
			}
		} else {
			if !processGone(s.PID) {
				return 0, &classifiedError{class: ErrSupervisorUnverified, msg: fmt.Sprintf("refusing to signal pid %d: it is not the recorded cenci babysit process", s.PID)}
			}
			if e := clearStaleLock(path+".lock", cleanPR); e != nil {
				if errors.Is(e, ErrSupervisorUnverified) {
					return 0, e
				}
				return 0, &classifiedError{class: ErrStopFailed, cause: e, msg: e.Error()}
			}
			gonePID = s.PID
		}
	}
	if unreadable {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return 0, &classifiedError{class: ErrStopFailed, cause: err, msg: err.Error()}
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
		return 0, &classifiedError{class: ErrStopFailed, cause: err, msg: err.Error()}
	}
	return gonePID, nil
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
		// pid is gone or hidden — stay strict, since Stop signals on this
		// answer and a recycled pid must never be signalled. Where procfs is
		// unavailable *entirely* (no /proc mount, non-Linux), ownership
		// cannot be established at all and an unconditional false would make
		// BlocksClose a silent no-op, so fall back to a liveness-only probe
		// there (#787).
		if procfsReadable() {
			return false
		}
		return syscall.Kill(pid, 0) == nil
	}
	return cmdlineIsSupervisor(b, pr)
}

func cmdlineIsSupervisor(raw []byte, pr string) bool {
	cmdline := strings.ReplaceAll(string(raw), "\x00", " ")
	return strings.Contains(cmdline, "babysit") && strings.Contains(cmdline, pr)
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
// recorded supervisor pid is provably gone (#1490). Callers consult it only
// after processOwned is false, to tell a gone pid from a live one that is not
// ours.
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

// clearStaleLock removes the supervisor lock at lockPath once the state's
// recorded pid is gone (#1490), unless the lock may belong to a live
// supervisor: an empty or unparseable lock (an arm may be writing its pid) or
// one naming a pid processOwned verifies for pr is refused with the same
// "supervisor already running" error Run's arming branch gives, classified
// ErrSupervisorUnverified. A lock naming a dead pid, or a live one that is not
// ours, is stale and removed. A missing lock is not an error; a lock that
// cannot be read or removed is returned as is. The lock is read and then
// removed by path, so a lock a concurrent arm creates in between can be removed
// too (the accepted arm race; the losing child's O_EXCL open is the backstop).
func clearStaleLock(lockPath, pr string) error {
	owner, err := os.ReadFile(lockPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	held := strings.TrimSpace(string(owner))
	lockPID, perr := strconv.Atoi(held)
	if perr != nil || lockPID <= 0 || processOwned(lockPID, pr) {
		return &classifiedError{class: ErrSupervisorUnverified, msg: fmt.Sprintf("supervisor already running for PR #%s (%s)", pr, held)}
	}
	if err := os.Remove(lockPath); err != nil && !os.IsNotExist(err) {
		return err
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
func BlocksClose(ticket, repoRoot, stateDirOverride string) (bool, string) {
	blocked, reason, _ := BlocksCloseStrict(ticket, repoRoot, stateDirOverride)
	return blocked, reason
}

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
// load does, so BlocksClose answers exactly as it always has.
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
	// cannot be attributed to a repo or PR, so it counts here and nowhere else.
	Total int

	live map[liveKey]struct{}
}

// liveKey identifies one supervisor: the lower-cased repo and its PR number.
type liveKey struct{ repo, pr string }

// Live reports whether a live supervisor already owns (repo, pr), with repo
// compared case-insensitively like the ByRepo keys.
func (c LiveCounts) Live(repo, pr string) bool {
	_, ok := c.live[liveKey{strings.ToLower(repo), pr}]
	return ok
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
// is skipped. A state file that cannot be read or decoded adds to Total only
// (see LiveCounts.Total): refusing to under-count keeps the cap fail-closed.
func LiveSupervisors(stateDirOverride string) (LiveCounts, error) {
	counts := LiveCounts{ByRepo: map[string]int{}, live: map[liveKey]struct{}{}}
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
			continue
		}
		if !supervisorLive(s) {
			continue
		}
		repo := strings.ToLower(s.Repo)
		counts.ByRepo[repo]++
		counts.Total++
		counts.live[liveKey{repo, s.PR}] = struct{}{}
	}
	return counts, nil
}
