// Package dispatch implements `cenci dispatch`: deterministic auto-pickup
// of planned, human-gated plans. The heart is a pure decision function
// (Decide) fed by impure adapters (GitHub ticket source, .plans front-matter
// reader, daemon snapshot, clock, budget provider). Dispatching an action is
// exactly the human keypress `cenci run implement .plans/<file>` — the
// intelligence stays inside the dispatched sessions, never in the dispatcher.
//
// The package is stdlib-only (no third-party deps).
//
// The reconciler (Reconcile/RunReconcileOnce) may terminally label a ticket
// `reconcile-stuck` (#265) when its apply-retry budget is exhausted, meaning
// reconciliation itself could not apply its verdict — distinct from
// `dispatch-failed`, which means the dispatched work failed.
package dispatch

import "github.com/matteobortolazzo/cenci/watch/v2/internal/pipeline"

// StageProbe classifies the collector's read of a ticket's persisted
// `cenci pipeline` stage (#732) into a closed set, rather than collapsing
// distinct failure classes (watch/docs/go-gotchas.md #598,
// watch/docs/error-handling.md #628). StageProbeAbsent is the zero value
// ("") so every existing Ticket construction site (reconcile paths, tests)
// keeps today's behavior unchanged without being touched.
type StageProbe string

const (
	// StageProbeAbsent is the zero value: no state file, or a persisted
	// stage that is literally "new" -- both mean "no pipeline run here",
	// which must never block dispatch (.cenci/pipeline/ is gitignored and
	// expendable; a deliberate permissive exception, #732).
	StageProbeAbsent StageProbe = ""
	// StageProbePresent means a readable, known stage was found; Stage
	// carries it verbatim.
	StageProbePresent StageProbe = "present"
	// StageProbeError means the read failed, the file could not be decoded,
	// or the persisted stage is not registered in pipeline's stage order --
	// broken input, not absent input, so it default-denies.
	StageProbeError StageProbe = "error"
)

// MainSync classifies the once-per-pass local default-branch sync (#822,
// generalized from the literal `main` to the remote-metadata default branch by
// #1475; the type keeps its name) that runs at the top of RunOnce for every
// enrolled repo, into a closed set, rather than
// collapsing distinct failure classes (watch/docs/go-gotchas.md #598,
// watch/docs/error-handling.md #628). MainSyncSkipped is the zero value ("")
// so every existing Ticket construction site (reconcile paths, tests) keeps
// today's behavior unchanged without being touched, and so a repo the
// collector never synced (nil mainSync map, e.g. the reconciler's
// CollectTickets call) is never gated.
//
// #851: a checked-out branch that is not `main`, a detached HEAD, or a
// configured-but-absent directory used to all collapse into the ungated
// MainSyncSkipped below -- they are now their own gated states
// (MainSyncNotMain/MainSyncDetached/MainSyncMissing), each blocking every
// pickup in the repo exactly like MainSyncDiverged/MainSyncFailed already
// did, per the plan's Q&A 1 resolution. MainSyncSkipped itself is preserved
// only for dir == "" (no Dir configured at all -- "no sync attempted"),
// distinct from a configured Dir that is absent from disk.
type MainSync string

const (
	// MainSyncSkipped is the zero value: dir == "" for this ticket's repo, so
	// no Dir was configured at all and no sync was ever attempted -- no
	// `.plans`/pipeline gate is trustworthy or untrustworthy either way, so
	// dispatch proceeds as if the gate did not exist. Distinct from
	// MainSyncMissing (#851), which is a configured, non-empty Dir that does
	// not exist on disk.
	MainSyncSkipped MainSync = ""
	// MainSyncSynced means the default branch is now caught up with (or was already at
	// or ahead of) refs/remotes/origin/<default> -- includes both an actual fast-forward and
	// the "Already up to date" no-op case (local ahead is not divergence).
	MainSyncSynced MainSync = "synced"
	// MainSyncDiverged means the local default branch and origin/<default> have both moved:
	// `git merge-base --is-ancestor` proves neither is an ancestor of the
	// other. Deterministic -- gates every ticket in the repo.
	MainSyncDiverged MainSync = "diverged"
	// MainSyncFailed means the merge --ff-only failed for a reason other
	// than divergence (e.g. a dirty tracked file the fast-forward would
	// overwrite, or dir is not a git repo at all). Gates every ticket in the
	// repo, distinct from MainSyncDiverged (#822 Q1).
	MainSyncFailed MainSync = "failed"
	// MainSyncFetchFailed means `git fetch origin` itself failed (network,
	// auth, unresolvable remote), or succeeded but left no
	// refs/remotes/origin/<default> (the remote lacks its own default branch).
	// Transient, so it self-heals on a later pass, but since #1475 it gates
	// every pickup in the repo for the pass: no fetch means no remote-confirmed
	// default branch to trust the freshness or policy reads against (it was
	// ungated through #822/#851).
	MainSyncFetchFailed MainSync = "fetch_failed"
	// MainSyncNotMain means the repo is checked out on a branch other than
	// `main` (#851, previously the ungated MainSyncSkipped). A non-main
	// checkout is untrustworthy for both plan-freshness and pipeline-stage
	// gating, so it gates every pickup in the repo, not only planning.
	MainSyncNotMain MainSync = "not_main"
	// MainSyncDetached means the repo's HEAD is detached (#851, previously
	// the ungated MainSyncSkipped) -- the dir IS a repo, it just isn't on any
	// branch. Gates every pickup in the repo, distinct from MainSyncNotMain
	// and from the non-repo-dir MainSyncFailed case.
	MainSyncDetached MainSync = "detached"
	// MainSyncMissing means a configured, non-empty Dir does not exist on
	// disk at all (#851, a new os.Stat precheck) -- distinct from
	// MainSyncFailed (a real, existing dir that merely isn't a git repo) and
	// from the ungated MainSyncSkipped zero value reserved for dir == "" (no
	// Dir configured). Gates every pickup in the repo.
	MainSyncMissing MainSync = "missing"
	// MainSyncNotDefault (#1475) means the repo's remote default branch is not
	// `main` and the checkout is on some other branch (a repo whose default is
	// `main` keeps reporting MainSyncNotMain). The detail names both the
	// checked-out branch and the default branch. Gates every pickup in the repo.
	MainSyncNotDefault MainSync = "not_default"
	// MainSyncDirty (#1475) means the fast-forward failed because tracked or
	// untracked local changes overlap the files it would rewrite. The detail
	// carries a bounded `git status --porcelain` listing; nothing is stashed,
	// reset or discarded. Any other failed fast-forward stays MainSyncFailed.
	// Gates every pickup in the repo.
	MainSyncDirty MainSync = "dirty"
	// MainSyncDefaultBranchUnreadable (#1475) means the repository metadata
	// `default_branch` could not be read, or came back empty or not a valid
	// branch name. No fetch-based authorization is attempted. Gates every
	// pickup in the repo.
	MainSyncDefaultBranchUnreadable MainSync = "default_branch_unreadable"
)

// String renders m for logging (#822 review nitpick fix #6). MainSyncSkipped
// is the zero value (""), so logging it verbatim (e.g. `syncMains`' "dispatch:
// main sync %s: %s (%s)" line) would print a blank token; render it as
// "skipped" instead. This is display-only -- it does NOT change the enum's
// underlying zero-value semantics used everywhere else (comparisons,
// Ticket.MainSync's default, mainSyncSkip's gate switch).
func (m MainSync) String() string {
	if m == MainSyncSkipped {
		return "skipped"
	}
	return string(m)
}

// DependencyState classifies the resolved openness of one entry in
// Ticket.DependsOn (#825) into a closed set, rather than collapsing distinct
// failure classes (watch/docs/go-gotchas.md #598, watch/docs/error-handling.md
// #628). Unlike StageProbe/MainSync above, there is deliberately NO zero-value
// ("unknown") constant here: this gate is opt-in per ticket -- only tickets
// that actually declare a dependency (a native "Blocked by" link, or a legacy
// `Depends on #N` body line) are ever gated at all,
// and Ticket.DependsOn empty/nil is the true "ungated" case, exercised by
// every pre-#825 Ticket construction site. A missing classification for a
// number the ticket DOES declare a dependency on (a DependencyStates map
// lookup miss, indistinguishable from the zero value) is never the
// expected/normal case, so it must fail closed via decide.go's
// dependencyGateSkip switch default, not be given its own permissive zero
// value the way StageProbeAbsent/MainSyncSkipped are.
type DependencyState string

const (
	// DependencyStateClosed means gh issue view resolved the referenced issue
	// as closed: it no longer blocks dispatch.
	DependencyStateClosed DependencyState = "closed"
	// DependencyStateOpen means the referenced issue is open -- either found
	// directly in the pass's own collected open-issue set, or via the gh
	// issue view fallback for numbers outside that set. Blocks dispatch while
	// it stays open.
	DependencyStateOpen DependencyState = "open"
	// DependencyStateUnresolved means the referenced issue's state could not
	// be determined (gh issue view failed, or returned malformed JSON) --
	// fails closed rather than assuming closed.
	DependencyStateUnresolved DependencyState = "unresolved"
)

// AnswerProbe classifies the resolved outcome of probing an `Input Needed`
// ticket's comment thread for a human answer to its escalation (#827) into a
// closed set, rather than collapsing distinct failure classes
// (watch/docs/go-gotchas.md #598, watch/docs/error-handling.md #628). Like
// DependencyState above, there is deliberately NO permissive zero-value
// constant here: a ticket carrying `Input Needed` that resolveAnswerProbes
// never covered (an Inputs.Answers map lookup miss) is indistinguishable
// from the zero value and must fail closed via decide.go's resumeGateSkip
// switch default, not be given its own permissive zero value the way
// StageProbeAbsent/MainSyncSkipped are.
type AnswerProbe string

const (
	// AnswerProbeAnswered means a non-bot comment with no `<!-- cenci-`
	// marker (blockquote-stripped first), an authorized authorAssociation
	// (`OWNER`, `MEMBER`, or `COLLABORATOR` -- #827 review fix #1, now a
	// coarse prefilter only, never final authorization -- #882) AND a
	// positively-verified CURRENT repository write permission (`admin` or
	// `write`, resolved via the authoritative collaborator-permission
	// endpoint, #882) was found positioned after the comment classifyComments
	// verified is the anchor (#849): anchor identity is the persisted
	// EscalationCommentID/EscalationNonce pair -- the exact stored comment ID
	// whose blockquote-stripped body contains the exact
	// `escalationAnchorPrefix + nonce` marker, never a content scan for "the
	// last anchor-shaped comment" -- a human answered the escalation.
	AnswerProbeAnswered AnswerProbe = "answered"
	// AnswerProbeWaiting means classifyComments (#849) located and verified
	// the persisted anchor (the exact stored comment ID/nonce pair), but
	// every comment after it is either cenci-authored (carries a `<!--
	// cenci-` marker), bot-authored (`*[bot]`/`app/*` login), or lacks an
	// authorized authorAssociation (`OWNER`, `MEMBER`, or `COLLABORATOR` --
	// #827 review fix #1, a coarse prefilter only -- #882) -- still waiting
	// on a human. A candidate that passes the association prefilter but is
	// then positively denied or left unresolved by the write-permission
	// check (#882) never lands here -- see AnswerProbeUnauthorized and the
	// permission-failure classes below.
	AnswerProbeWaiting AnswerProbe = "waiting"
	// AnswerProbeUnresolved means the probe itself failed: the `gh api
	// .../comments --paginate` call errored, its JSON was malformed, or the
	// pass's per-pass call budget (maxAnswerProbes) was already spent --
	// fails closed rather than assuming answered or waiting.
	AnswerProbeUnresolved AnswerProbe = "unresolved"

	// AnswerProbeAnchorUnset means the ticket's matched Plan carries no
	// usable escalation anchor (#849): EscalationNonce is empty or fails
	// escalationNoncePattern, or EscalationCommentID is <= 0 -- the
	// persisted draft itself never recorded a usable anchor, a fail-closed
	// case the human-triggered repair ladder
	// (flow/skills/implement/phases/phase-1-plan.md's
	// `## Repair Escalation Anchor`) exists to fix. Dispatch never repairs
	// it itself; it only fails closed.
	AnswerProbeAnchorUnset AnswerProbe = "anchor_unset"
	// AnswerProbeAnchorMismatch means the Plan carries a well-formed
	// nonce/comment-ID pair, but the stored comment ID could not be located
	// in the thread, or the comment at that ID does not contain the exact
	// nonce marker (#849) -- fails closed rather than falling back to a
	// content/last-comment scan.
	AnswerProbeAnchorMismatch AnswerProbe = "anchor_mismatch"

	// AnswerProbeUnauthorized (#882) means every post-anchor candidate that
	// passed the cheap association prefilter was positively denied CURRENT
	// repository write permission (the collaborator-permission endpoint's
	// top-level `permission` resolved to a recognized but insufficient value
	// -- "read", "triage", or "none") -- distinct from every unresolved
	// permission-probe class below, per the plan's Assumptions precedence
	// rule ("unresolved beats denied" only changes which reason is
	// *reported* when both occur; a lone positive denial reports this
	// reason).
	AnswerProbeUnauthorized AnswerProbe = "permission_denied"
	// AnswerProbeLoginInvalid (#882) means a candidate's author login failed
	// GitHub's login grammar (githubLoginPattern, permission.go) -- a
	// path-injection guard that fails closed before the login is ever
	// interpolated into the collaborator-permission endpoint path, without
	// spending a gh call.
	AnswerProbeLoginInvalid AnswerProbe = "permission_login_invalid"
	// AnswerProbePermissionAPIError (#882) means the write-permission `gh
	// api .../collaborators/<login>/permission` call itself failed (a
	// nonzero exit not otherwise classified as a timeout or output
	// truncation).
	AnswerProbePermissionAPIError AnswerProbe = "permission_api_error"
	// AnswerProbePermissionTimeout (#882) means the write-permission probe
	// was killed by its own bounded timeout (permissionProbeTimeout,
	// permission.go) -- distinct from an ordinary API error.
	AnswerProbePermissionTimeout AnswerProbe = "permission_timeout"
	// AnswerProbePermissionTruncated (#882) means the write-permission
	// probe's response exceeded its bounded stdout cap
	// (maxPermissionStdoutBytes, permission.go) -- fails closed rather than
	// decoding a truncated/corrupted partial payload.
	AnswerProbePermissionTruncated AnswerProbe = "permission_truncated"
	// AnswerProbePermissionMalformed (#882) means the write-permission
	// probe's response body could not be decoded as JSON at all.
	AnswerProbePermissionMalformed AnswerProbe = "permission_malformed"
	// AnswerProbePermissionMissingField (#882) means the write-permission
	// probe's response decoded as JSON but carried no top-level `permission`
	// field -- e.g. a response carrying only `role_name` (a custom org
	// role), which per the plan's Q1 must never be consulted as a
	// substitute signal.
	AnswerProbePermissionMissingField AnswerProbe = "permission_missing_field"
	// AnswerProbePermissionUnknownValue (#882) means the write-permission
	// probe's `permission` field held a value outside both the accepted
	// granting set (`admin`/`write`) and the recognized denied set
	// (`read`/`triage`/`none`) -- a future/unrecognized GitHub permission
	// value fails closed here rather than being silently granted or folded
	// into a positive denial. Also the default-deny mapping for a
	// zero-value/unrecognized WritePermission (writePermissionAnswerProbe,
	// permission.go).
	AnswerProbePermissionUnknownValue AnswerProbe = "permission_unknown_value"
	// AnswerProbePermissionCapExhausted (#882) means the per-pass, per-repo
	// write-permission lookup budget (maxPermissionLookupsPerRepo,
	// permission.go) was already spent for this candidate's repo -- fails
	// closed rather than assuming granted or denied.
	AnswerProbePermissionCapExhausted AnswerProbe = "permission_cap_exhausted"

	// AnswerProbeGateStopped (#2081) means a trusted unattended gate stop
	// (gateStopMarker) follows the verified anchor, so auto-resume has ended for
	// that anchor, whatever reply precedes or follows it.
	AnswerProbeGateStopped AnswerProbe = "gate_stopped"
)

// WritePermission classifies the resolved outcome of probing a comment
// author's CURRENT repository write permission (#882, permission.go's
// fetchWritePermission/permissionCache) into a closed set, rather than
// collapsing distinct failure classes (watch/docs/go-gotchas.md #598,
// watch/docs/error-handling.md #628). Like DependencyState/AnswerProbe above,
// there is deliberately NO permissive zero-value constant here: a caller that
// forgets to resolve a login's permission (a zero WritePermission("")) must
// fail closed via writePermissionAnswerProbe's switch default, not be
// silently treated as granted or denied.
type WritePermission string

const (
	// WritePermissionGranted means the collaborator-permission endpoint's
	// top-level `permission` field resolved to a value in the accepted
	// granting set (writePermissionGrantingValues: exactly "admin" or
	// "write", plan Q1) -- the login currently holds CURRENT repository
	// write authority.
	WritePermissionGranted WritePermission = "granted"
	// WritePermissionDenied means `permission` resolved to a recognized but
	// insufficient value -- "read", "triage", or "none" (an org member,
	// removed collaborator, or read/triage collaborator with no current
	// write access) -- a positive, authoritative denial, distinct from every
	// unresolved/error class below.
	WritePermissionDenied WritePermission = "denied"
	// WritePermissionLoginInvalid means the login failed GitHub's login
	// grammar (githubLoginPattern) before ever being interpolated into the
	// endpoint path -- a path-injection guard that fails closed without
	// spending a gh call.
	WritePermissionLoginInvalid WritePermission = "login_invalid"
	// WritePermissionAPIError means the `gh api
	// .../collaborators/<login>/permission` call itself failed (a nonzero
	// exit not otherwise classified as a timeout or output truncation).
	WritePermissionAPIError WritePermission = "api_error"
	// WritePermissionTimeout means the probe was killed by
	// permissionProbeTimeout's bound (errGhTimeout) -- distinct from an
	// ordinary API error.
	WritePermissionTimeout WritePermission = "timeout"
	// WritePermissionTruncated means the probe's response exceeded
	// maxPermissionStdoutBytes (errGhOutputTruncated) -- fails closed rather
	// than decoding a truncated/corrupted partial payload.
	WritePermissionTruncated WritePermission = "truncated"
	// WritePermissionMalformed means the response body could not be decoded
	// as JSON at all.
	WritePermissionMalformed WritePermission = "malformed"
	// WritePermissionMissingField means the response decoded as JSON but
	// carried no top-level `permission` field -- e.g. a response carrying
	// only `role_name` (a custom org role), which per the plan's Q1 must
	// never be consulted as a substitute signal.
	WritePermissionMissingField WritePermission = "missing_field"
	// WritePermissionUnknownValue means `permission` held a value outside
	// both the accepted granting set and the recognized denied set -- a
	// future/unrecognized GitHub permission value fails closed here rather
	// than being silently granted or folded into a positive denial.
	WritePermissionUnknownValue WritePermission = "unknown_value"
	// WritePermissionCapExhausted means the per-pass, per-repo lookup budget
	// (maxPermissionLookupsPerRepo) was already spent for this login's repo
	// -- fails closed rather than assuming granted or denied.
	WritePermissionCapExhausted WritePermission = "cap_exhausted"
)

// PlanningTrust classifies the planning trust probe's verdict on one
// unattended planning or re-plan candidate (#847, planningtrust.go): whether
// the issue author and every commenter currently hold repository write
// permission. Like AnswerProbe above there is deliberately NO permissive zero
// value: a candidate resolvePlanningTrust never covered (an
// Inputs.PlanningTrust map miss), the zero value and any unrecognized value
// all fail closed through decide.go's planningTrustSkip default.
type PlanningTrust string

const (
	// PlanningTrustTrusted means the author and every comment's author were
	// positively granted `admin` or `write` this pass -- the only class that
	// lets a planning pickup or re-plan proceed.
	PlanningTrustTrusted PlanningTrust = "trusted"
	// PlanningTrustAuthorDenied means the issue author is a bot, has an
	// invalid or empty login, or currently holds `read`/`triage`/`none`.
	PlanningTrustAuthorDenied PlanningTrust = "author_denied"
	// PlanningTrustCommentDenied means at least one comment's author failed
	// the trust rule (bot, association outside OWNER/MEMBER/COLLABORATOR,
	// invalid login, or a recognized non-write permission).
	// PlanningTrustProbe.CommentID names the lowest such REST comment ID.
	PlanningTrustCommentDenied PlanningTrust = "comment_denied"
	// PlanningTrustUnresolved means the comment thread could not be read:
	// the call failed, timed out, exceeded maxProbeStdoutBytes, returned
	// malformed JSON or a non-positive comment ID, or the per-pass trust probe
	// budget was already spent.
	PlanningTrustUnresolved PlanningTrust = "unresolved"
	// PlanningTrustPermissionUnresolved means a permission lookup the verdict
	// needed could not settle the question (any WritePermission other than
	// granted or denied, maxPermissionLookupsPerRepo included).
	PlanningTrustPermissionUnresolved PlanningTrust = "permission_unresolved"
)

// PlanningTrustProbe is one candidate's trust verdict (#847). CommentID is the
// REST numeric ID of the first untrusted comment in ascending-ID order and is
// meaningful only for PlanningTrustCommentDenied; a comment-denied verdict
// with a non-positive ID is default-denied as unrecognized.
type PlanningTrustProbe struct {
	Class     PlanningTrust
	CommentID int64
}

// RepoAutonomy classifies the resolved per-repository `planning.autonomy`
// authorization (#851), read from the enrolled repo's committed
// `.cenci/config.json` after the default-branch sync, into a closed set, rather than
// collapsing distinct failure classes (watch/docs/go-gotchas.md #598,
// watch/docs/error-handling.md #628). Like DependencyState/AnswerProbe
// above, there is deliberately NO permissive zero-value constant here:
// dispatch.planRefined remains the fleet kill switch, but is insufficient
// alone to authorize unattended planning/re-plan -- a repo this pass never
// probed (a nil Inputs.RepoAutonomy map, or a map lookup miss) must fail
// closed via decide.go's autonomyGateSkip switch default, not silently
// permit.
type RepoAutonomy string

const (
	// RepoAutonomyLean means the repo's committed `.cenci/config.json` has
	// `planning.autonomy` set to the exact, case-sensitive string "lean" --
	// the sole state that authorizes an unattended Refined pickup or
	// autonomous re-plan.
	RepoAutonomyLean RepoAutonomy = "lean"
	// RepoAutonomyInteractive means the committed config was read
	// successfully but does not grant lean: a missing `planning` block, a
	// missing `autonomy` key, an explicit non-"lean" value, or a wrong-case
	// match ("Lean") all resolve here -- default-deny, not a distinct
	// failure class per value.
	RepoAutonomyInteractive RepoAutonomy = "interactive"
	// RepoAutonomyMissing means `.cenci/config.json` is absent from the
	// resolved ref entirely (never committed), or dir == "" (no Dir
	// configured -- never probed, mirrors probeStage/syncMain's own
	// dir == "" convention).
	RepoAutonomyMissing RepoAutonomy = "missing"
	// RepoAutonomyMalformed means the committed config.json was read but
	// failed to decode as JSON.
	RepoAutonomyMalformed RepoAutonomy = "malformed"
	// RepoAutonomyUnreadable means the probe itself failed to run: a bad ref,
	// a non-git directory, or any other git command failure distinct from
	// "path absent from an otherwise-resolvable ref" (RepoAutonomyMissing).
	RepoAutonomyUnreadable RepoAutonomy = "unreadable"
	// RepoAutonomyFetchUnconfirmed means probeRepoAutonomies (#877) never ran
	// the probe at all this pass, because the repo's mainSyncResult carried no
	// confirmed AutonomyRef -- either `git fetch origin` itself failed this
	// pass (MainSyncFetchFailed, or MainSyncDefaultBranchUnreadable when the
	// default branch itself could not be named), the fetch succeeded but the
	// remote default-branch tip could not be confirmed (#903/#1475: a deleted
	// or renamed remote default branch, a stale
	// refs/remotes/origin/<default>, an ls-remote failure or a concurrent push
	// -- the reason is mainSyncResult.AutonomyDetail), or the repo had no entry
	// at all in the syncs map. ResolvePlanningPolicy (#1845) also reports it
	// when its own confirmed-tip read could not confirm the remote default
	// branch's tip. Distinct from RepoAutonomyUnreadable (the probe ran and the
	// git command itself failed) and from RepoAutonomyMissing (the probe ran
	// against a resolvable ref/dir but found no committed config, or dir ==
	// "" -- never probed for an unrelated reason). Fails closed exactly like
	// the other non-lean values, with its own distinct reason
	// (reasonAutonomyFetchUnconfirmed, decide.go) so an operator can tell "no
	// fetch confirmed this pass, retryable" apart from every other denial.
	RepoAutonomyFetchUnconfirmed RepoAutonomy = "fetch_unconfirmed"
	// RepoAutonomyAttended (#1086) means the fleet-wide planning.attended
	// switch narrowed this repo's committed RepoAutonomyLean verdict to a
	// deny for this pass -- produced ONLY by RunOnce's narrowing step
	// (narrowAutonomiesAttended, dispatch.go), immediately after
	// probeRepoAutonomies and before Decide ever runs. It is never produced
	// by the probe itself: probeRepoAutonomyDetailed/probeRepoAutonomies keep
	// reporting the repo's true committed verdict in their own log line and
	// via the exported QueryRepoAutonomy status probe, so an operator can
	// always tell which layer (the repo's own commit, or this machine's
	// attended flag) caused the deny. Narrowing-only: this value is reached
	// exclusively from RepoAutonomyLean and never masks any other denial
	// class (missing/malformed/unreadable/fetch_unconfirmed keep their own
	// reasons).
	RepoAutonomyAttended RepoAutonomy = "attended"
)

// PlanProbe classifies the collector's read of one .plans/<ticketId>-*.md
// file (#852) into a closed set, rather than collapsing distinct failure
// classes (watch/docs/go-gotchas.md #598, watch/docs/error-handling.md
// #628): a plan file that is missing entirely (verified absence) is a
// fundamentally different situation from one that exists but could not be
// read, whose front matter could not be parsed, whose ticketId could not be
// resolved, or whose staleness (CommitsBehind) could not be computed --
// ReadPlans previously collapsed every one of these into "no matched plan",
// which under the stage-aware planning-pickup gate (decide.go) launches a
// fresh planning session, and under the reconciler (reconcile.go) escalates
// to plan-invalid. PlanProbeAbsent is the zero value ("") so every
// pre-#852 construction site (tests, reconcile paths) keeps today's
// behavior unchanged without being touched -- mirrors StageProbeAbsent/
// MainSyncSkipped above. Unlike those two, every non-absent value here is a
// broken-input class that must default-deny, not a permissive exception:
// `.plans/` files are real, present-but-unreadable input, the opposite of
// `.cenci/pipeline/`'s gitignored-and-expendable StageProbeAbsent rationale.
type PlanProbe string

const (
	// PlanProbeAbsent is the zero value: no plan file matched this ticket at
	// all -- the true "verified absence" case (#852). Every pre-#852
	// construction site (ReadPlans callers, tests) keeps today's behavior
	// unchanged without being touched.
	PlanProbeAbsent PlanProbe = ""
	// PlanProbeOk means the plan file was read, its front matter parsed, and
	// its ticketId resolved cleanly -- a normal, healthy plan.
	PlanProbeOk PlanProbe = "ok"
	// PlanProbeReadError means the plan file exists (matched the .plans/*.md
	// glob) but os.ReadFile failed -- e.g. a permission error, or a transient
	// filesystem hiccup. Broken input, not absent input: must default-deny.
	PlanProbeReadError PlanProbe = "read_error"
	// PlanProbeParseError means the plan file was read but its front matter
	// could not be parsed (planfile.ParseFrontMatter returned false) --
	// e.g. a mid-write file with a truncated/never-closed front-matter
	// fence. Broken input, not absent input: must default-deny.
	PlanProbeParseError PlanProbe = "parse_error"
	// PlanProbeTicketIDError means the plan file's front matter parsed, but
	// its ticketId field could not be attributed to a real ticket (e.g. the
	// field is missing/malformed AND the filename itself carries no
	// attributable numeric prefix either). Broken input, not absent input:
	// must default-deny.
	PlanProbeTicketIDError PlanProbe = "ticket_id_error"
	// PlanProbeStalenessError means the plan file itself was read and
	// parsed cleanly, but its CommitsBehind count could not be computed
	// (the commitsBehind seam returned an error) -- must never be treated
	// as unknown-fresh (0 commits behind); fails closed instead.
	PlanProbeStalenessError PlanProbe = "staleness_error"
	// PlanProbeAmbiguous (#884) means two or more claims (any mix of
	// healthy/broken) attribute themselves to this ticket's plan key --
	// AC3/AC4: never resolved first-wins, and a broken duplicate never
	// silently absorbed into a healthy single. Broken input, not absent
	// input: must default-deny.
	PlanProbeAmbiguous PlanProbe = "ambiguous"
	// PlanProbeIDMismatch (#884, Q2) means a plan file's numeric filename
	// prefix and front-matter ticketId disagree (or the ticketId is
	// missing entirely, Q4: no legacy exemption) -- both the filename
	// claim and the front-matter claim are held with this same
	// classification. Broken input, not absent input: must default-deny.
	PlanProbeIDMismatch PlanProbe = "id_mismatch"
	// PlanProbePathAnomaly (#884) means a .plans entry attributable to this
	// ticket by filename is not a regular file (a symlink, a directory, or
	// other non-regular entry) -- classified from the directory entry's
	// type alone, never opened/read. Broken input, not absent input: must
	// default-deny.
	PlanProbePathAnomaly PlanProbe = "path_anomaly"
)

// PlanInventory classifies the collector's per-repo read of the whole
// `.plans` directory (#884) into a closed set, rather than collapsing
// distinct failure classes (watch/docs/go-gotchas.md #598,
// watch/docs/error-handling.md #628): a directory that could not be fully
// enumerated (unreadable, or a mid-enumeration partial read) can never prove
// absence for ANY ticket in the repo, so it must hold every pickup in that
// repo -- ordinary Planned dispatch, resume, and planning pickup alike (Q5)
// -- rather than only the tickets whose own plan file happened to be
// unreadable. PlanInventoryVerified is the zero value ("") so every existing
// Inputs/ReconcileInputs construction site (decide_test.go, reconcile_test.go,
// chain*_test.go) keeps today's behavior unchanged without being touched --
// mirrors PlanProbeAbsent/StageProbeAbsent/MainSyncSkipped above. Unlike
// those permissive zero values, every non-verified value here is a
// broken-input class that must default-deny (mirrors PlanProbe's own
// discipline): the two production writers (readPlansForRepos,
// RunReconcileOnce) are single call sites, each with an explicit "populated
// for every configured repo, every pass" wiring test, so the permissive zero
// value is never silently relied upon in production.
type PlanInventory string

const (
	// PlanInventoryVerified is the zero value: a proven complete
	// enumeration of `.plans` for this repo this pass (absent, empty, or a
	// complete directory listing) -- the true "verified" case.
	PlanInventoryVerified PlanInventory = ""
	// PlanInventoryUnreadable means `.plans` itself could not be opened at
	// all (permission denied, or the path is not a directory) -- a partial
	// enumeration can never prove no second file claims any given ticket,
	// so this holds every ticket in the repo (Q5).
	PlanInventoryUnreadable PlanInventory = "unreadable"
	// PlanInventoryPartial means directory enumeration started but failed
	// partway through (a mid-enumeration read error) -- the entries read
	// before the failure are known, but completeness is not proven, so
	// this holds every ticket in the repo exactly like
	// PlanInventoryUnreadable (Q5).
	PlanInventoryPartial PlanInventory = "partial"
)

// ContainerSessionProbe classifies the once-per-pass read of the orphaned
// container-session count (#1218, containers.go's resolveContainerSessions)
// that feeds the capacity gate. ContainerSessionProbeOK is the zero value ("")
// so every existing Inputs construction site (decide_test.go, chain*_test.go)
// keeps today's ungated behavior without being touched -- mirrors
// PlanInventoryVerified above, and carries the same discipline: the single
// production writer (applyDispatch, from resolveContainerSessions) has an
// explicit RunOnce wiring test, so the permissive zero value is never silently
// relied upon in production. Unlike the zero value, every other value is a
// broken-input class that default-denies at the capacity gate: without a
// trustworthy count the gate cannot prove there is headroom.
type ContainerSessionProbe string

const (
	// ContainerSessionProbeOK is the zero value: the count is trustworthy
	// (including 0 because no container runtime is installed).
	ContainerSessionProbeOK ContainerSessionProbe = ""
	// ContainerSessionProbeFailed means the probe errored (runtime `ps`/`exec`
	// failure, tmux query failure, or timeout): the count is unknown, so every
	// candidate this pass is held (fail closed, consistent with the
	// daemon-unreachable skip).
	ContainerSessionProbeFailed ContainerSessionProbe = "failed"
)

// MemoryProbe classifies the once-per-pass cgroup memory read of one repo's
// running workload containers (#1290, containers.go's resolveMemoryHeadroom)
// that feeds the capacity gate. MemoryProbeOK is the zero value ("") so every
// existing Inputs construction site keeps today's ungated behavior without
// being touched -- mirrors ContainerSessionProbeOK above. Every other value is
// a broken-input class that default-denies at the gate.
type MemoryProbe string

const (
	// MemoryProbeOK is the zero value: the reading is trustworthy (including
	// "no running container", which is not a failure).
	MemoryProbeOK MemoryProbe = ""
	// MemoryProbeFailed means a read of one of the repo's containers (or the
	// runtime listing) failed: the repo's memory is unknown, so every
	// candidate of that repo is held.
	MemoryProbeFailed MemoryProbe = "failed"
)

// RepoMemory is one repo's most-loaded limited container reading for the pass.
// Limited is false for a repo with no running limited container (none running,
// or every one unlimited). Current and Max are bytes.
type RepoMemory struct {
	Probe   MemoryProbe
	Limited bool
	Current int64
	Max     int64
}

// OpenPRProbe classifies the collector's bounded, cursor-paginated `gh api
// graphql` open-PR inventory read (#881, openpr.go's openPRInventory) into a
// closed set, rather than collapsing distinct failure classes
// (watch/docs/go-gotchas.md #598, watch/docs/error-handling.md #628):
// pagination truncation, cap exhaustion, a malformed page, a probe timeout,
// and a mid-pagination failure are each operationally distinct causes for
// "this repo's open-PR set could not be proven complete", and collapsing
// them would lose exactly the attribution an operator needs to fix the
// underlying cause. OpenPRProbeComplete is the zero value ("") so every
// pre-#881 Ticket construction site (reconcile paths, the ~100 existing test
// literals across this package) keeps today's behavior unchanged without
// being touched -- mirrors StageProbeAbsent/MainSyncSkipped/PlanProbeAbsent
// above: collectRepoTickets is the sole production construction site and
// always stamps this field explicitly on every ticket, so the permissive
// zero value is never what makes a real pass's happy path pass.
type OpenPRProbe string

const (
	// OpenPRProbeComplete is the zero value: the traversal reached
	// pageInfo.hasNextPage == false (the authoritative completeness signal)
	// without hitting any bound or failure -- every open PR in the repo was
	// actually seen, so HasOpenPR is trustworthy verbatim.
	OpenPRProbeComplete OpenPRProbe = ""
	// OpenPRProbeCapExhausted means either the totalCount pre-flight check
	// exceeded maxOpenPRRecords (a cheap short-circuit, never a strict
	// post-traversal equality proof) or the page bound (maxOpenPRPages) was
	// reached while the server still reported hasNextPage: true -- the repo
	// legitimately has more open PRs than this probe is bounded to traverse.
	// A partial inventory still sets HasOpenPR = true for every PR actually
	// seen; this classification governs the completeness verdict, not the
	// map contents.
	OpenPRProbeCapExhausted OpenPRProbe = "cap_exhausted"
	// OpenPRProbeTruncated means at least one PR's nested
	// closingIssuesReferences connection itself overflowed its own page
	// bound (pageInfo.hasNextPage == true on the nested connection) --
	// distinct from OpenPRProbeCapExhausted, which is the outer
	// pullRequests connection's own bound. Per Q5, this gates the whole
	// repo as incomplete, not only the affected PR's issues.
	OpenPRProbeTruncated OpenPRProbe = "truncated"
	// OpenPRProbeMalformed means a page's response body could not be
	// trusted at all: non-JSON stdout, a GraphQL errors[] payload, a
	// stdout-cap overflow (errGhOutputTruncated), or hasNextPage: true paired
	// with an empty/non-advancing endCursor (a cursor that never advances
	// must never be trusted to terminate the loop).
	OpenPRProbeMalformed OpenPRProbe = "malformed"
	// OpenPRProbeTimeout means a `gh api graphql` invocation was killed by
	// execGhBounded's ghTimeout bound (errGhTimeout) -- distinct from an
	// ordinary command failure (OpenPRProbeUnreadable below).
	OpenPRProbeTimeout OpenPRProbe = "timeout"
	// OpenPRProbeUnreadable means an ordinary `gh` command failure occurred
	// mid-pagination (a nonzero exit not otherwise classified as a timeout
	// or output truncation) -- the traversal broke, not merely hit a bound.
	OpenPRProbeUnreadable OpenPRProbe = "unreadable"
)

// MilestoneProbe classifies the collector's read of one issue's `milestone` JSON
// field (#1385) into a closed set, so a missing or malformed value is never
// folded into "no milestone" (watch/docs/go-gotchas.md #598,
// watch/docs/error-handling.md #628). MilestoneProbeUnknown is the zero value
// ("") so every Ticket literal that never set the field is read as unknown: it
// is ignored when the repo has no milestone filter and holds the ticket (fails
// closed) when it has one. collectRepoTickets always stamps the field
// explicitly.
type MilestoneProbe string

const (
	// MilestoneProbeUnknown is the zero value: the milestone key was missing or
	// its value was not a JSON null or an object with a positive integer
	// `number`. The milestone is not known, which is neither "none" nor a match.
	MilestoneProbeUnknown MilestoneProbe = ""
	// MilestoneProbeNone means gh reported an explicit JSON null: the issue
	// verifiably has no milestone.
	MilestoneProbeNone MilestoneProbe = "none"
	// MilestoneProbePresent means gh reported a milestone object with a positive
	// integer `number`; Ticket.Milestone carries it.
	MilestoneProbePresent MilestoneProbe = "present"
)

// RecordedLaunch is the sandbox launch a ticket's `working` claim recorded in
// its pipeline state (`session.launchId`/`container`/`runtime`, #1292),
// collector-filled from the same state-file read as Stage. It holds the raw
// values: the state file lives in the bind-mounted repo, so the values are
// agent-writable and the launch probe re-validates them (resolveLaunchVerdicts)
// before any of them reaches an exec argv. The zero value means no launch is
// recorded.
type RecordedLaunch struct {
	ID        string
	Container string
	Runtime   string
}

// LaunchVerdict is the once-per-pass launch-ID liveness verdict for one Working
// ticket (#1292), a closed set rather than a bool so a failed probe is never
// folded into "dead" (watch/docs/go-gotchas.md, watch/docs/error-handling.md).
// LaunchVerdictNone is the zero value: the ticket has no usable recorded launch
// (or none was probed), so Reconcile judges it by the window-name rule exactly
// as before. Every other value is produced only by resolveLaunchVerdicts.
type LaunchVerdict string

const (
	// LaunchVerdictNone is the zero value: no recorded launch to judge by.
	LaunchVerdictNone LaunchVerdict = ""
	// LaunchVerdictLive means the probe found at least one process carrying the
	// recorded launch ID: the session is alive whatever its window is named.
	LaunchVerdictLive LaunchVerdict = "live"
	// LaunchVerdictDead means the launch has no process left: the probe listed
	// zero processes, or the recorded container is absent from a successful
	// listing of the runtime's running containers (gone or stopped).
	LaunchVerdictDead LaunchVerdict = "dead"
	// LaunchVerdictUnknown means death could not be proven: the probe and the
	// running-container listing both failed, the pass's probe budget ran out, or
	// unreadable processes were the only evidence. Reconcile defers the ticket
	// (grace preserved, no Recovery); an unrecognized value is treated the same.
	LaunchVerdictUnknown LaunchVerdict = "unknown"
)

// Ticket is one open GitHub issue, as collected from a repo. Labels carry the
// board state (Planned, Blocked, agent:<name>, ...); Assignees carry GitHub
// logins; Agent is the pre-resolved agent:<name> value, if any.
type Ticket struct {
	Repo      string   // owner/repo
	Number    int      // issue number
	Title     string   // issue title
	Labels    []string // includes Planned, Blocked, agent:<name>, ...
	Assignees []string // GitHub logins; dispatch requires exactly CurrentUser
	HasOpenPR bool     // an open linked PR exists
	Agent     string   // resolved from an `agent:<name>` label, else ""

	// Author is the issue author's login and AuthorIsBot gh's `author.is_bot`
	// flag (collector-filled from the one `gh issue list` call, #847). Both
	// feed only the planning trust probe. An empty Author fails
	// githubLoginPattern there, so a Ticket built without it is never trusted.
	Author      string
	AuthorIsBot bool

	// Milestone is the repo-local milestone number (never the title or global
	// ID), meaningful only when MilestoneProbe is MilestoneProbePresent
	// (collector-filled, #1385). The machine-local dispatch filter keys on this
	// number alone.
	Milestone int
	// MilestoneProbe classifies how Milestone was obtained (collector-filled,
	// #1385; mirrors StageProbe above). The zero value is unknown.
	MilestoneProbe MilestoneProbe

	// OpenSubIssues is the number of the ticket's native GitHub sub-issues that
	// are still open (collector-filled from `subIssuesSummary`, #1616). A ticket
	// with any is a split or tracking parent and is never picked up
	// (parentGateSkip). SubIssueStateUnreadable is true when the summary could
	// not be read (classifySubIssues) and holds the ticket the same way. The
	// zero values (0, false) are the ungated case.
	OpenSubIssues           int
	SubIssueStateUnreadable bool
	// SubIssueTotal is the number of the ticket's native sub-issues, open and
	// closed (collector-filled from `subIssuesSummary`, #1783). A ticket whose
	// sub-issues are all closed (SubIssueTotal > 0, OpenSubIssues == 0) is a
	// finished split parent that ships no PR of its own, so it is held by default
	// (parentGateSkip). The zero value is "no sub-issues".
	SubIssueTotal int

	// Stage is the ticket's persisted `cenci pipeline` stage, verbatim
	// (collector-filled, #732; mirrors Plan.CommitsBehind above). Set
	// whenever a read succeeded, including the unknown-stage ->
	// StageProbeError case (so logs can name the offending value); stays ""
	// when no probe happened or the read failed.
	Stage string
	// StageProbe classifies how Stage was obtained (collector-filled, #732;
	// mirrors Plan.CommitsBehind above).
	StageProbe StageProbe

	// Branch is the pipeline branch recorded in the ticket's persisted state
	// (collector-filled, #1469, from the same state-file read as Stage). It is
	// the branch the dispatched session writes, so admission checks it against a
	// babysit repair that holds the same branch. Empty for a fresh pickup with no
	// recorded branch, which skips that check; the ticket-level exclusivity still
	// applies.
	Branch string

	// MainSync classifies the once-per-pass local default-branch sync outcome for
	// this ticket's repo (collector-filled, #822; mirrors StageProbe above).
	// Stays MainSyncSkipped (the zero value) when no sync map was supplied
	// to CollectTickets (the reconciler's path) or the repo's sync was
	// itself skipped.
	MainSync MainSync

	// DependsOn is the set of same-repo issue numbers this ticket declares a
	// dependency on (collector-filled), unioned by mergeDependencies from two
	// sources: GitHub's native "Blocked by" links (nativedeps.go, the
	// preferred form) and the legacy "Depends on #N" body line (#825, via
	// parseDependsOn) still carried by in-flight tickets. Native numbers come
	// first. Empty/nil, the zero value, is the true "ungated" case -- every
	// pre-#825 Ticket construction site keeps today's behavior unchanged
	// without being touched.
	DependsOn []int
	// DependencyStates classifies each DependsOn entry's resolved openness
	// (collector-filled, #825, via nativeDependencies for natively-linked
	// numbers and resolveDependencyStates for prose-only leftovers). A number
	// in DependsOn with no corresponding key here is treated identically to
	// an unrecognized DependencyState value by dependencyGateSkip's switch
	// default -- it fails closed, never as satisfied.
	DependencyStates map[int]DependencyState
	// DependencyAnomalies records, in body order, one entry per "Depends on
	// #N" reference whose number could not be classified as a valid
	// dependency at all -- e.g. one that overflows strconv.Atoi's int range,
	// or is otherwise out of range (#852, via parseDependsOn). Each entry is
	// truncated to maxDependencyTokenBytes so a hostile digit run can never
	// flood memory or a log line. Nil/empty, the zero value, is the true
	// "no anomalies" case -- every pre-#852 Ticket construction site keeps
	// today's behavior unchanged without being touched.
	DependencyAnomalies []string
	// NativeDependencyAnomalies records, in node order, one entry per native
	// "Blocked by" link that could not be expressed as a same-repo issue
	// number -- a cross-repo link (whose bare number would collide with a
	// same-numbered local issue), or a blocker list gh paged in only
	// partially (collector-filled, via nativeDependencies). Kept distinct
	// from DependencyAnomalies above rather than merged into it because the
	// two describe different failure classes with different operator fixes,
	// and collapsing distinct failure classes into one bucket is exactly what
	// watch/docs/go-gotchas.md #598 and watch/docs/error-handling.md #628
	// forbid; decide.go reports each via its own reason format. Each entry is
	// truncated to maxDependencyTokenBytes so an attacker-influenceable node
	// URL can never flood memory or a log line.
	NativeDependencyAnomalies []string

	// OpenPRProbe classifies how HasOpenPR above was obtained
	// (collector-filled, #881, via openpr.go's openPRInventory; mirrors
	// StageProbe/MainSync above). Stays OpenPRProbeComplete (the permissive
	// zero value) when no probe has run for this ticket's repo -- every
	// pre-#881 Ticket construction site keeps today's behavior unchanged
	// without being touched; collectRepoTickets, the sole production
	// construction site, always stamps this field explicitly.
	OpenPRProbe OpenPRProbe

	// Launch is the sandbox launch recorded in the ticket's pipeline state
	// (collector-filled, #1292, from the same GetArtifacts read as Stage; mirrors
	// StageProbe above). Raw and unvalidated; the zero value (no state file, an
	// unreadable one, or no launch keys) means no recorded launch, so every
	// pre-#1292 Ticket construction site keeps today's window-name liveness rule.
	Launch RecordedLaunch

	// Authorization is the plan-authorization record (#1464) read from the
	// same state-file read as Stage, meaningful only when AuthorizationProbe is
	// AuthorizationProbeRecorded. AuthorizationProbe classifies the read. Its
	// zero value is "no record", which holds an ordinary Planned dispatch and an
	// autonomous re-plan below plan_approved (authorizationSkip, decide.go): a
	// Ticket built without either field is never authorized.
	Authorization      pipeline.Authorization
	AuthorizationProbe AuthorizationProbe

	// DispatchReplanHold is the same pipeline stage/artifact guard used by
	// the split planner immediately before replacing a stale plan.
	DispatchReplanHold string
}

// AuthorizationProbe classifies the collector's read of a ticket's
// plan-authorization record (#1464), mirroring pipeline.AuthorizationClass
// with an absent zero value like StageProbe. An unrecognized value is
// default-denied as unreadable.
type AuthorizationProbe string

const (
	// AuthorizationProbeAbsent is the zero value: the state has no
	// authorization field (or there is no state file at all).
	AuthorizationProbeAbsent AuthorizationProbe = ""
	// AuthorizationProbeRecorded: a well-formed record of a known kind;
	// Ticket.Authorization carries it.
	AuthorizationProbeRecorded AuthorizationProbe = "recorded"
	// AuthorizationProbeUnreadable: the field, or the state file holding it,
	// could not be classified.
	AuthorizationProbeUnreadable AuthorizationProbe = "unreadable"
)

// SessionEligibility is one repo's once-per-pass session verdict (#1464),
// resolved by resolveSessionEligibility (session.go) before Decide runs and
// applied by sessionEligibilitySkip ahead of the cap check, so a repo whose
// session cannot take a launch never takes a capacity slot. A closed set
// without a permissive zero value: an Inputs.SessionEligibility map miss is
// permissive (mirroring RepoMemory), but an explicit "" is unrecognized and
// denied, and applyDispatch spawns only for an explicit SessionEligible.
type SessionEligibility string

const (
	// SessionEligible: the configured repos[].session exists in tmux.
	SessionEligible SessionEligibility = "eligible"
	// SessionUnconfigured: repos[].session is empty or whitespace-only.
	SessionUnconfigured SessionEligibility = "unconfigured"
	// SessionAbsent: HasSession reported the configured session absent.
	SessionAbsent SessionEligibility = "absent"
	// SessionProbeFailed: HasSession returned an error, so whether the
	// session exists is unknown.
	SessionProbeFailed SessionEligibility = "probe_failed"
)

// Plan is the parsed front matter of one .plans/<id>-<slug>.md file.
type Plan struct {
	Repo          string // owner/repo the plan belongs to (its RepoConfig)
	Path          string // full path to the plan file
	TicketID      int    // ticketId front-matter field
	Status        string // "planned" when ready to pick up
	PlanCommitSha string // HEAD when the plan was written
	IsChild       bool   // part of a parent/child split
	IsLastChild   bool   // the last child of its parent (parent-close signal for cenci/#46)
	ParentID      int    // parentId; 0 = none
	CommitsBehind int    // default-branch commits since PlanCommitSha (collector-filled; 0 = current/unknown-fresh)

	// StalenessPaths are repo-relative paths from the stalenessPaths front-matter
	// key; when non-empty, only commits touching them count toward CommitsBehind.
	// Empty = whole-repo counting (plan files without the key).
	StalenessPaths []string

	// EscalationNonce/EscalationCommentID (#849) are the awaiting-input
	// draft's persisted escalation-anchor fields, collector-filled by
	// ReadPlans from the plan's escalationNonce/escalationCommentId
	// front-matter keys. Left at their zero value ("" / 0) when absent or
	// malformed (nonce not matching escalationNoncePattern, or the comment
	// ID failing strconv.ParseInt base 10/64 or resolving <= 0) -- never a
	// plan-file drop; the malformed value is simply not trusted.
	EscalationNonce     string
	EscalationCommentID int64

	// Sha256 is the lowercase hex SHA-256 of the plan file's exact bytes
	// (#1464, pipeline.PlanFingerprint over planfile.Entry.Content), compared
	// against the ticket's authorization record below plan_approved.
	Sha256 string
}

// Action is the outcome the engine chose for a ticket.
type Action string

const (
	ActionDispatch Action = "dispatch"
	ActionSkip     Action = "skip"
)

// Decision is the engine's verdict for a single ticket. Exactly one is produced
// per ticket. Reason is always set — for dispatched and skipped alike — so the
// loop can log every outcome (silent skips are undebuggable).
type Decision struct {
	Ticket Ticket
	Plan   *Plan // matched plan; non-nil on dispatch except a planning pickup (Planning && !Replan), which is nil by design
	Action Action
	Reason string // always set
	Agent  string // resolved agent for the dispatch

	// Resume (#827) is true when this dispatch relaunches an `Input Needed`
	// ticket's `status: awaiting-input` draft after a human answered its
	// escalation, rather than picking up an ordinary `status: planned` plan.
	// Deliberately additive to Action (never a third Action value): a new
	// ActionResume would perturb formatDecision's `dispatch`/`skip:`
	// substrings, a documented downstream contract with lazyboards
	// (dispatch.go's formatDecision doc comment) -- Resume plus a
	// content-distinct Reason ("resume — human answered") keeps that
	// contract byte-unchanged.
	Resume bool

	// AnswerCommentID (#910) is the ID of the one escalation-answer comment
	// the dispatch probe found authorized (the first comment whose author
	// was granted write permission). Set only on a Resume decision, and only
	// to a positive ID: a resume without one is skipped
	// (reasonAnswerCommentIDMissing), never launched. dispatchTicketArg
	// carries it to the session as the `answer-comment=<id>` launch token.
	// It is a pointer, never authorization: the launched session re-checks
	// that comment (thread position, author association, current write
	// permission) before reading its body, and stays 0 on every non-resume
	// decision.
	AnswerCommentID int64

	// Planning (#828) is true when this dispatch is a stage-aware planning
	// session rather than an ordinary status: planned pickup: either a
	// Refined ticket with no plan yet (Plan == nil), or an autonomous
	// re-plan of an existing-but-stale plan (Plan != nil, Replan also
	// true). Deliberately additive to Action (never a third Action value),
	// for the same lazyboards-substring-contract reason documented on
	// Resume above. Invariant: Replan ⇒ Planning.
	Planning bool

	// Replan (#828) is true when Planning is also true and the dispatch is
	// an autonomous re-plan of a stale plan, rather than a fresh planning
	// pickup for a Refined ticket with no plan yet. Invariants: Replan ⇒
	// Plan != nil; Planning && !Replan ⇒ Plan == nil.
	Replan bool

	// PlanOnly marks a planning or draft-resume launch whose implementation
	// must be picked up separately by dispatch instead of starting in this window.
	PlanOnly bool

	// Note is an optional remark rendered after Reason on the decision line
	// (#1464): `legacy approval (unrecorded provenance)` from Decide, and
	// applyDispatch's dry-run `session not probed (dry-run)`. Never a skip
	// reason: a noted dispatch is still a dispatch. On a `session absent` skip
	// (#1710) applyDispatch adds the absence notes after `; `: `no tmux server on
	// <socket>` or `server running, no session "<s>"`, then `a session "<s>"
	// exists on the default tmux server <socket>` when the same name lives on the
	// default server. The reason, the sentinels and the last_error tokens are
	// unchanged.
	Note string

	// Spawned (#1566) is true when applyDispatch's spawn for this dispatch
	// succeeded. Set only by applyDispatch after run.Run returns nil -- Decide is
	// pure and never sets it -- so a combined pass counts its real launches
	// (DispatchState.LastDispatched) without an in-memory tally threaded in.
	Spawned bool
}
