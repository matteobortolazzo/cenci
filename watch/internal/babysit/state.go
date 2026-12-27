package babysit

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
)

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
	PendingHeadSHA string `json:"pendingCommentHeadSha,omitempty"`
	PID            int    `json:"pid,omitempty"`
	// PIDStart (#2070) is PID's start time as supervisionProbe read it when the
	// supervisor took its lock: statePIDVerified compares it before PID is signalled,
	// so a reused pid is refused. Additive `omitempty`, no stateSchemaVersion bump.
	// Empty (an older supervisor, or a failed read) leaves the command line to decide.
	// It is cleared wherever PID is: a stopped state must not carry it, since idle.go
	// rejects unknown fields and an older binary does not know this one.
	PIDStart  string    `json:"pidStart,omitempty"`
	Status    string    `json:"status"`
	UpdatedAt time.Time `json:"updatedAt"`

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
	// LaunchBackend (#1682) is where workers launch: refinerun.BackendTmux or
	// refinerun.BackendHerdr, recorded at arm time. Additive `omitempty`, no
	// stateSchemaVersion bump: a state without it keeps a recorded tmux session.
	// LaunchEndpoint is the Herdr Core socket of a Core target; empty when it could
	// not be resolved. It is a host path: it never enters a sandbox.
	LaunchBackend  string `json:"launchBackend,omitempty"`
	LaunchEndpoint string `json:"launchEndpoint,omitempty"`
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
	// ticks both count (an id seen-set, not a `>=` watermark). A deleted addressed
	// key's entry is pruned with the key (#1986); a deleted pending key keeps it.
	DiscussionRevisions map[string]string `json:"discussionRevisions,omitempty"`
	// DiscussionReceipts is the evidence per addressed (or blocked/failed)
	// discussion key: comment id, revision, processed head SHA, outcome, the
	// receipt comment and its source (receipt or human-cli). Pruned with a deleted
	// addressed key (#1986).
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
	// It is never pruned, not even with a deleted addressed key (#1986): the key
	// stays capped if GitHub reports it again.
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
	// An entry survives only while its key is in PendingKeys or AddressedKeys
	// (#1986); reconcileFeedback drops the rest.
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
	// Its closing issues are those of the PR's own repository (#2039); a pin an
	// older version wrote may still hold another repository's number.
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
	// HoldReason is set while the supervisor cannot launch a worker: a missing tmux
	// target (reasonLaunchTargetMissing), an unavailable Herdr Core
	// (reasonCoreOutage), a Core target with no endpoint (noCoreEndpointReason) or
	// no target at all (noLaunchTargetReason). It keeps the status needs-input and
	// is what `cenci babysit status` and the daemon read. A tick that finds the
	// tmux target live (or switches to the enrolled session), a reset or a stop
	// clears it; the others are cleared at the start of each tick and raised again
	// by one that needs a worker.
	HoldReason string `json:"holdReason,omitempty"`
	// HoldDetail names the recorded session and socket and the recovery command for
	// a missing tmux target. Every other hold's detail is path-free; the Core
	// outage's ends with the next step, which is its clear command.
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
	// coreDown is the Core readiness refusal of the current tick, never persisted.
	coreDown *herdr.CoreReadiness
}

// automergePin is State.AutomergePin (#870): the sorted, de-duplicated closing
// issues of the PR's own repository (#2039) and the base ref the PR had when
// babysit first read it. ClosingIssues has no omitempty so an empty pin is
// stored as [].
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

// maxStateBytes is the most readStateStrict reads of one state file (#1934): 4 MiB. The
// state holds bookkeeping lists and maps keyed by PR comment; at the fetch-page ceiling
// an organic state reaches about 0.93 MiB, so 4 MiB leaves roughly four times that
// headroom. Deleted addressed discussion keys are pruned with their revision and
// receipt, and attestations are limited to pending and addressed keys (#1986); an
// addressed comment:/review: key stays (#885), so GitHub's page caps are the bound
// there. A supervisor that wrote more has gone wrong, and every scan and every cap
// count re-reads the file.
const maxStateBytes = 4 << 20

// errStateRefused marks a state file readStateStrict refused to read: a symlink, a
// file not owned by this user, one that group or other can write, or one over
// maxStateBytes. It is not a decode failure and never ErrNotExist,
// so a caller can tell a file it must not touch from a corrupt one it may discard.
var errStateRefused = errors.New("refused")

// errNotRegularState is the plain read error for a state path that is a directory,
// FIFO or other non-regular file (#1850): unreadable, but not a refusal.
var errNotRegularState = errors.New("not a regular file")

// errStateStat marks a failed Lstat of a state file: BlocksClose stays fail-open, but
// stop keeps the file (it may be live) instead of removing it. trustedFile trusts ENOENT,
// so only a file that vanishes between the two Lstats wraps this and ErrNotExist.
var errStateStat = errors.New("cannot stat")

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
	return filepath.Join(dir, stateRepoHash(repo)+"-"+pr+".json")
}

// stateRepoHash is the 12-hex repo prefix of a state file name, so the naming in
// statePath and the attribution of an unreadable file in LiveSupervisors cannot drift.
func stateRepoHash(repo string) string {
	sum := sha256.Sum256([]byte(repo))
	return hex.EncodeToString(sum[:6])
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
	if errors.Is(err, errStateStat) {
		// `stop` keeps a file it could not inspect too: check the directory, then retry.
		return State{}, fmt.Errorf("%s: %w; check the state directory's permissions and retry (`cenci babysit stop` keeps a file it cannot inspect)", reasonStateUnreadable, err)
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
	b, err := readStateBytesStrict(path)
	if err != nil {
		return State{}, err
	}
	return decodeStateStrict(path, b)
}

// readStateBytesStrict is readStateStrict's read step, split out so List (#1985) can
// inspect the bytes before decoding them: the trust checks, the O_NOFOLLOW|O_NONBLOCK
// open, the fd re-check and the maxStateBytes cap, with the same errors (a refusal
// wraps errStateRefused, a directory or FIFO is errNotRegularState).
func readStateBytesStrict(path string) ([]byte, error) {
	if !trustedFile(path) {
		info, err := os.Lstat(path)
		if err != nil {
			// An Lstat that fails (EACCES on an unsearchable state directory, EIO,
			// ENAMETOOLONG, or ENOENT when the file vanished since trustedFile's own
			// Lstat) proves nothing about the file: errStateStat, not a refusal.
			return nil, fmt.Errorf("read babysit state %s: %w: %w", path, errStateStat, err)
		}
		if !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
			return nil, fmt.Errorf("read babysit state %s: %w", path, errNotRegularState)
		}
		return nil, refusedState(path, "a symlink, or not owned by this user, or writable by group or other")
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, syscall.ELOOP) {
		return nil, refusedState(path, "a symlink")
	}
	if err != nil {
		return nil, fmt.Errorf("read babysit state %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("read babysit state %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("read babysit state %s: %w", path, errNotRegularState)
	}
	// The same owner and mode rule on the open file, so a swap between the Lstat and
	// the open cannot slip a file past it.
	if st, ok := info.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != supervisionUID() || info.Mode().Perm()&0o022 != 0 {
		return nil, refusedState(path, "not owned by this user, or writable by group or other")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxStateBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read babysit state %s: %w", path, err)
	}
	if len(b) > maxStateBytes {
		return nil, refusedState(path, "larger than 4 MiB")
	}
	return b, nil
}

// refusedState is readStateStrict's refusal: path, why, and errStateRefused.
func refusedState(path, why string) error {
	return fmt.Errorf("read babysit state %s: %w", path, fmt.Errorf("%w: %s", errStateRefused, why))
}

// decodeStateStrict is readStateStrict's decode step over bytes the caller
// already read from path: the migrated State it managed to decode, possibly
// partly filled when decoding failed midway, plus the decode error, which names
// path. List reads each file through readStateBytesStrict so it can inspect the
// bytes first.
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
