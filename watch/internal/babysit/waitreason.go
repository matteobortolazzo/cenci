package babysit

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Why a supervisor is waiting (#1713). The supervisor records the reason it logs,
// in four display-only State fields, so `cenci babysit list` (and `status`) can
// show it without opening a log:
//
//   - WaitReason and WaitDetail are the words of the site that holds the PR (a
//     merge-repair cause, a capacity refusal, or a needs-input cause) and its
//     detail (the merge-repair attempts). The launch-target hold's detail names the
//     host tmux socket, so it stays in State.HoldDetail and is never copied here;
//   - ClearCommand is the command that clears a needs-input hold, or
//     clearMergeByHand when none does;
//   - WaitReasonSupport is published by the running supervisor, so a reader tells a
//     state with no hold from one a supervisor that predates these fields wrote.
//
// No gate, repair budget or delay reads any of them (P41): tickWithSettings clears
// the three text fields when it starts and every site only writes. They are the
// reason this package keeps State.HoldReason (the launch-target hold, which forces
// needs-input and drives polling) separate. Every text is bounded, control
// characters are replaced, and an error contributes only its leading clause (the
// text before the first ": "), because the rest of an error carries socket and
// host paths that must never reach the status the daemon relays into a sandbox.

const (
	// mergeRepairUnknownHead is the unknown-head-SHA site's hold, shared with its
	// log line so the two cannot drift apart.
	mergeRepairUnknownHead = "has merge conflicts but its head commit SHA is unknown; not opening a new merge-repair window"
	// reasonCIRetryCap and reasonMergeRepairRetryCap are the retry-cap holds, the
	// same plain labels the babysit-attention launch carries.
	reasonCIRetryCap          = "CI retry cap reached"
	reasonMergeRepairRetryCap = "merge repair retry cap reached"
	// reasonNeedsInputUnknown is recorded for a needs-input status no known hold
	// explains: the status word itself, which no site words any further.
	// clearMergeByHand is then the command.
	reasonNeedsInputUnknown = "needs-input"
	clearMergeByHand        = "merge by hand"
)

// LaunchTargetMissingReason is the reason of the launch-target hold, the one hold
// whose detail names a host path (the recorded tmux socket): the daemon strips that
// detail, and only that one, before relaying a status into a sandbox.
const LaunchTargetMissingReason = reasonLaunchTargetMissing

// leadingClause is text up to its first ": ", the part of an error message that
// says what failed without the host paths and command output that follow it.
func leadingClause(text string) string {
	clause, _, _ := strings.Cut(text, ": ")
	return clause
}

// resetCommand and resolveCommand are the commands that clear a hold a human owns.
func resetCommand(pr string) string { return "cenci babysit reset " + pr }

func resolveCommand(pr, key string) string { return "cenci babysit resolve " + pr + " " + key }

// mergeRepairDetail is the attempts detail of every merge-repair cause.
func mergeRepairDetail(s *State) string {
	return fmt.Sprintf("merge-repair attempts: %d/%d", s.ConflictFixAttempts, fixCap)
}

// conflictDetail is mergeRepairDetail for a site every tick reaches, whatever the
// PR's state: it names the attempts only when the PR is conflicting or a conflict
// episode is in progress, so a PR with no conflict never shows merge-repair
// attempts.
func conflictDetail(s *State, conflicting bool) string {
	if conflicting || s.ConflictRepairSHA != "" || s.ConflictNotifiedSHA != "" || s.ConflictFixAttempts != 0 {
		return mergeRepairDetail(s)
	}
	return ""
}

// shownHold is the hold a reader (`status`, `list`) names: the launch-target hold
// (State.HoldReason) keeps its own reason and detail, otherwise the recorded wait.
func shownHold(s *State) (reason, detail string) {
	if s.HoldReason != "" {
		return s.HoldReason, s.HoldDetail
	}
	return s.WaitReason, s.WaitDetail
}

// clearWait forgets the recorded wait: a tick starts from none, so a tick that ends
// with no hold leaves none.
func clearWait(s *State) {
	s.WaitReason, s.WaitDetail, s.ClearCommand = "", "", ""
}

// dropTargetWait forgets a wait recorded for the launch-target hold, whose clear
// command names tmux, and records what still needs a human (#2046).
func dropTargetWait(s *State) {
	if s.WaitReason == reasonLaunchTargetMissing {
		clearWait(s)
		recordNeedsInput(s)
	}
}

// recordWait stores one wait.
func recordWait(s *State, reason, detail, command string) {
	s.WaitReason = sanitizeBounded(reason, workerNoteMaxLen)
	s.WaitDetail = sanitizeBounded(detail, workerNoteMaxLen)
	s.ClearCommand = sanitizeBounded(command, workerNoteMaxLen)
}

// recordFailureWait records reason with err's leading clause, the way the log
// names a failed read or launch without its output: `<reason> (<clause>)`.
func recordFailureWait(s *State, reason string, err error, detail string) {
	if strings.HasPrefix(s.WaitReason, reasonWorkflowLaunchFailed) {
		detail = cmp.Or(s.WaitDetail, detail) // a Core recovery wins
	}
	recordWait(s, reason+" ("+sanitizeBounded(leadingClause(err.Error()), detailMaxLen)+")", detail, "")
}

// recordFailedTick is Run's failed-tick fallback: a tick that failed at a site that
// records no wait of its own (a read or launch that only returns its error) leaves
// the status `retrying`, and the row would read `retrying | hold: -`. The reason is
// then the status word itself, never prose of its own and never the error's text.
func recordFailedTick(s *State) {
	if s.Status == "retrying" && s.WaitReason == "" {
		recordWait(s, s.Status, "", "")
	}
}

// needsHumanNote is the recovery note for the discussion keys whose review worker
// reported blocked or failed.
func needsHumanNote(pr string, keys []string) string {
	return "the review worker reported blocked or failed (or the comment's author lacks write permission); once handled by a write-access human, run " + resolveHint(pr, keys)
}

// recordNeedsInput records why a needs-input supervisor needs a human, and the
// command that clears it, from the state alone. The order is fixed: launch target,
// head move, untrusted keys, actor-held keys, branch update, CI cap, merge cap,
// then the discussion keys a worker could not handle; when none applies the PR is
// merged by hand. The merge cap also applies when this tick recorded it for a
// notice not yet sent (a launch target that holds it, a Core outage included). A
// status that is not needs-input leaves what its tick's own site recorded.
func recordNeedsInput(s *State) {
	if s.Status != "needs-input" {
		return
	}
	pr := s.PR
	switch {
	case s.HoldReason != "":
		// HoldDetail names the host tmux socket, so it is not copied: shownHold shows
		// the hold's own detail to a host reader, and WaitDetail stays path-free.
		recordWait(s, s.HoldReason, "", holdClearCommand(s))
	case s.HeadMoveHold != nil:
		recordWait(s, headMoveNote(pr, s.HeadMoveHold), "", resolveCommand(pr, "head:"+s.HeadMoveHold.HeadSHA))
	case len(s.HeldUntrustedKeys) > 0:
		other, discussion := splitDiscussionKeys(s.HeldUntrustedKeys)
		recordWait(s, heldUntrustedNote(pr, s.HeldUntrustedKeys), "", resolveCommand(pr, slices.Concat(discussion, other)[0]))
	case len(s.ActorHeldKeys) > 0:
		keys := slices.Sorted(maps.Keys(s.ActorHeldKeys))
		recordWait(s, actorHeldNote(pr, s.ActorHeldKeys), "", resolveCommand(pr, keys[0]))
	case branchUpdateHeld(s):
		recordWait(s, branchUpdateHoldNote(s), "", resetCommand(pr))
	case s.CIRepairPaused:
		recordWait(s, reasonCIRetryCap, fmt.Sprintf("ci-repair attempts: %d/%d", s.FixAttempts, fixCap), resetCommand(pr))
	case s.ConflictNotifiedSHA != "" || s.WaitReason == reasonMergeRepairRetryCap:
		recordWait(s, reasonMergeRepairRetryCap, mergeRepairDetail(s), resetCommand(pr))
	default:
		if keys := needsHumanDiscussionKeys(s); len(keys) > 0 {
			recordWait(s, needsHumanNote(pr, keys), "", resolveCommand(pr, keys[0]))
			return
		}
		recordWait(s, reasonNeedsInputUnknown, "", clearMergeByHand)
	}
}
