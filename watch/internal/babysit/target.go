package babysit

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/localmode"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
)

// Launch-target recovery (#1711). The supervisor launches every worker into the
// tmux session it recorded at arm time (State.LaunchSession on LaunchSocket). When
// that session, or the whole server on its socket, is gone, a launch can never
// succeed, and retrying with a doubling delay says nothing to anyone. So the
// supervisor counts the failures (State.TargetGoneTicks), holds at targetGoneCap
// (State.HoldReason, status needs-input), re-checks the target every tick at the
// armed interval, and recovers on its own: it switches to the repo's enrolled
// session when that one is live on the dedicated socket (ensureLaunchTarget), and
// resumes the moment its own session returns. `cenci babysit reset` can also take
// or re-resolve a target (reset.go).

// errLaunchTargetGone marks a launch failure caused by the recorded tmux target
// being gone. Only a has-session probe answering (false, nil) produces it: a
// probe error, a timeout or a refused socket says nothing about the target and
// stays an ordinary launch failure (watch/AGENTS.md's narrow-exclusion rule).
var errLaunchTargetGone = errors.New("launch target gone")

// errNoLiveTarget is what liveOrEnrolledTarget returns when the recorded target is
// definitely not live and no enrolled session can be taken instead. Only that
// definite answer produces it, never a probe error (watch/AGENTS.md's
// narrow-exclusion rule), so callers tell "gone" from "cannot tell" with errors.Is.
var errNoLiveTarget = errors.New("no live launch target")

// targetGoneCap is how many consecutive target-gone launch failures start the
// hold. It mirrors fixCap.
const targetGoneCap = 3

// reasonCoreOutage is the hold of a Core target whose Core the readiness check
// refuses; HoldDetail ends with coreNextStep and the step that clears it.
const reasonCoreOutage = "Herdr Core is not available"

// coreNextStep separates, in the outage hold's detail, what happened from the
// step the operator takes.
const coreNextStep = "; next: "

// noCoreEndpointReason is the hold of a Core target with no recorded endpoint.
func noCoreEndpointReason(pr string) string {
	return "no Herdr Core endpoint recorded; run " + herdrResetCommand(pr)
}

// coreArmed reports a supervisor whose launch target is Herdr Core.
func coreArmed(s *State) bool { return s.LaunchBackend == refinerun.BackendHerdr }

// herdrResetCommand is the command that moves the supervisor of pr to Herdr Core.
func herdrResetCommand(pr string) string { return resetCommand(pr) + " --backend herdr" }

// noLaunchTargetReason is the hold of a state that records no usable target.
func noLaunchTargetReason(pr string) string {
	return "no launch target recorded; run " + herdrResetCommand(pr)
}

// holdClearCommand is the command that clears the hold of s: recoverCommand only
// for a missing tmux target, the next step its detail ends with for a Core outage
// (kept there so it survives a restart), else the move to Herdr Core. A
// Core-armed supervisor is never told to reset to tmux.
func holdClearCommand(s *State) string {
	switch s.HoldReason {
	case reasonLaunchTargetMissing:
		return recoverCommand(s.PR)
	case reasonCoreOutage:
		if _, next, ok := strings.Cut(s.HoldDetail, coreNextStep); ok {
			return next
		}
	}
	return herdrResetCommand(s.PR)
}

// usableTmuxTarget reports a target workers can launch on: a recorded tmux
// session, under the tmux backend or in a state that predates the backend.
func usableTmuxTarget(s *State) bool {
	return s.LaunchSession != "" && (s.LaunchBackend == "" || s.LaunchBackend == refinerun.BackendTmux)
}

// holdWorkerLaunch is asked before each worker launch, ahead of any admission
// (#1682), and reports true when nothing is to be launched, spent or reserved
// while the rest of the tick goes on. A usable tmux target holds nothing. Without
// a recorded target, or a Core one with no endpoint, it records the hold. On Core
// an attention notice is not started at all: it records no hold, so the cap or
// branch-update reason shows and the notice stays unsent. A branch writer is held
// while Core's readiness check refuses (#2046). HoldDetail carries only fixed,
// path-free text, because it reaches sandboxes.
func holdWorkerLaunch(s *State, workflow string) bool {
	if usableTmuxTarget(s) {
		return false
	}
	var reason, detail string
	switch {
	case !coreArmed(s):
		reason = noLaunchTargetReason(s.PR)
	case s.LaunchEndpoint == "":
		reason = noCoreEndpointReason(s.PR)
	default:
		if _, charged := chargedKind(workflow); !charged {
			fmt.Printf("PR #%s: no %s worker is started on Herdr Core\n", s.PR, workflow)
			return true
		}
		r, down := coreRefusal(s)
		if !down {
			return false
		}
		reason, detail = reasonCoreOutage, ": "+r.Reason+coreNextStep+r.Next
	}
	s.HoldReason = reason
	s.HoldDetail = workflow + " was not started" + detail
	s.Status = "needs-input"
	fmt.Printf("PR #%s: %s; %s\n", s.PR, s.HoldReason, s.HoldDetail)
	return true
}

// describeTarget names a (session, socket) launch target for a message. A state
// recorded before sockets existed (or armed on the ambient server) has no socket.
func describeTarget(session, socket string) string {
	if socket == "" {
		socket = "the default tmux server"
	}
	return fmt.Sprintf("session %q on %s", session, socket)
}

// recoverCommand is the command that re-arms the supervisor of pr on a target
// the user picks. The placeholders are the user's to fill in.
func recoverCommand(pr string) string {
	return "cenci babysit reset " + pr + " --session <name> --tmux-socket <path>"
}

// targetHoldDetail is State.HoldDetail: which target is gone, how it resumes by
// itself and the command that moves the supervisor elsewhere.
func targetHoldDetail(s *State) string {
	return sanitizeBounded(fmt.Sprintf("%s is gone; recreating it resumes the supervisor by itself, or run %s",
		describeTarget(s.LaunchSession, s.LaunchSocket), recoverCommand(s.PR)), workerNoteMaxLen)
}

// noteTargetGone counts one more consecutive target-gone launch failure and, at
// targetGoneCap, enters the hold. It reports whether the supervisor is held. The
// count stops at the cap, so a long outage cannot overflow it.
func noteTargetGone(s *State) bool {
	if s.TargetGoneTicks < targetGoneCap {
		s.TargetGoneTicks++
	}
	if s.TargetGoneTicks < targetGoneCap {
		return false
	}
	s.HoldReason = reasonLaunchTargetMissing
	s.HoldDetail = targetHoldDetail(s)
	s.Status = "needs-input"
	return true
}

// clearTargetHold ends the run of failures and the hold, because a probe found
// the target live or the supervisor moved to another one. The status leaves
// needs-input only when nothing else keeps the supervisor there; the tick's own
// status recompute decides the rest.
func clearTargetHold(s *State) {
	held := s.HoldReason != ""
	s.TargetGoneTicks, s.HoldReason, s.HoldDetail = 0, "", ""
	if held && s.Status == "needs-input" && !otherNeedsInputHold(s) {
		s.Status = "running"
	}
}

// otherNeedsInputHold reports a hold, besides the launch-target one, that keeps
// the status needs-input: the same set Run's startup status derivation reads,
// plus the held untrusted and actor-held keys.
func otherNeedsInputHold(s *State) bool {
	return s.CIRepairPaused || s.HeadMoveHold != nil || branchUpdateHeld(s) || s.ConflictNotifiedSHA != "" ||
		len(s.HeldUntrustedKeys) > 0 || len(s.ActorHeldKeys) > 0
}

// targetProbe is the one has-session answer ensureLaunchTarget took for
// (socket, session) this tick. It is good for the rest of that tick only: tick
// clears it on the way out, and nothing outside a tick ever sets it.
type targetProbe struct {
	socket, session string
	live            bool
	err             error
}

// recordedTargetProbe answers whether the recorded target is live: the tick's
// own probe when ensureLaunchTarget already took one for this exact target, else a
// fresh has-session. A launch, or the pane inventory's fallback, on a tick the
// pre-step already probed therefore costs no second tmux call. Only the pre-step
// stores an answer, so a call outside a tick always probes.
func recordedTargetProbe(s *State) (live bool, err error) {
	if p := s.probe; p != nil && p.socket == s.LaunchSocket && p.session == s.LaunchSession {
		return p.live, p.err
	}
	return tmuxHasSession(s.LaunchSocket, s.LaunchSession)
}

// ensureLaunchTarget is the pre-step of every tick that has launch failures to
// recover from: while TargetGoneTicks is counting or a hold is recorded, it
// probes the recorded target once. Live ends the count and the hold (the
// session came back by itself). Gone moves the supervisor to the repo's enrolled
// session when there is a live one (enrolledTarget), persisting the new target
// and logging the move, so the tick launches there. A probe error, a timeout or
// an unrecorded session decides nothing: the count and the hold stay as they
// were (a held supervisor reports the probe error on stderr). The answer is kept for the tick (recordedTargetProbe), so the launch that
// follows does not probe the same target again. Supervisors are independent: it
// reads and writes only s.
//
// With no tmux target (#1682) there is nothing to probe, and any hold is cleared:
// holdWorkerLaunch raises it again on a tick that needs a worker. A hold left by
// such a target is cleared the same way after a move back to tmux.
func ensureLaunchTarget(s *State) {
	if !usableTmuxTarget(s) {
		clearTargetHold(s)
		return
	}
	if s.HoldReason != "" && s.HoldReason != reasonLaunchTargetMissing {
		clearTargetHold(s)
	}
	if s.TargetGoneTicks == 0 && s.HoldReason == "" {
		return
	}
	live, err := tmuxHasSession(s.LaunchSocket, s.LaunchSession)
	s.probe = &targetProbe{socket: s.LaunchSocket, session: s.LaunchSession, live: live, err: err}
	if err != nil {
		// The hold stays, but a held supervisor does not sit silent behind an
		// unreadable target: one line per tick. The counting phase stays quiet.
		if s.HoldReason != "" {
			fmt.Fprintf(os.Stderr, "babysit: PR #%s launch target probe failed, keeping the hold: %v\n", s.PR, err)
		}
		return
	}
	if live {
		clearTargetHold(s)
		return
	}
	session, socket, ok := enrolledTarget(s.Repo, s.LaunchSession, s.LaunchSocket)
	if !ok {
		return
	}
	fmt.Printf("babysit: PR #%s launch target switched from %s to %s\n", s.PR, describeTarget(s.LaunchSession, s.LaunchSocket), describeTarget(session, socket))
	s.LaunchSession, s.LaunchSocket = session, socket
	s.probe = nil
	clearTargetHold(s)
}

// liveOrEnrolledTarget is the decision ResetTo and the recovery scan share: keep
// the recorded (session, socket) when it is live, else move to the repo's enrolled
// session (enrolledTarget). source says which: "recorded" or "from enrollment". An
// empty session is not live and skips the probe. A probe error is returned as is,
// so a caller can wrap it, and is never read as "gone"; errNoLiveTarget means the
// target is definitely gone and no enrolled session can be taken.
func liveOrEnrolledTarget(repo, session, socket string) (s, sock, source string, err error) {
	if session != "" {
		live, probeErr := tmuxHasSession(socket, session)
		if probeErr != nil {
			return "", "", "", probeErr
		}
		if live {
			return session, socket, "recorded", nil
		}
	}
	if enrolledSession, enrolledSocket, ok := enrolledTarget(repo, session, socket); ok {
		return enrolledSession, enrolledSocket, "from enrollment", nil
	}
	return "", "", "", errNoLiveTarget
}

// enrolledTarget finds the session repo is enrolled on (repos[].session) when the
// supervisor may move there: the repo is in a configured mode (not legacy, and
// nothing holds its work), it names a session, that session is not the recorded
// target itself, and it is live on the dedicated cenci socket, which is where
// dispatch launches the repo's runs. Any doubt is "no": an unreadable
// enrollment, an unresolved socket and a probe that errors all give ok == false.
func enrolledTarget(repo, recordedSession, recordedSocket string) (session, socket string, ok bool) {
	policy := supervisorPolicy(repo)
	if policy.Mode == localmode.Legacy || policy.WorkHold() != "" {
		return "", "", false
	}
	session = localmode.ReadSession(localPolicyPath(), repo)
	if session == "" {
		return "", "", false
	}
	socket, err := tmux.CenciSocketPath()
	if err != nil {
		return "", "", false
	}
	if session == recordedSession && socket == recordedSocket {
		return "", "", false
	}
	live, err := tmuxHasSession(socket, session)
	if err != nil || !live {
		return "", "", false
	}
	return session, socket, true
}

// TmuxClaim is what ArmedTmuxSupervisor found; the zero value is nothing. PR is
// the supervised pull request. Unreadable marks a claim that comes only from a
// state file that could not be read. Worker marks the PR of a repair worker that
// may be working on the issue. CustomDir marks a state in a recorded --state-dir.
type TmuxClaim struct {
	PR                            string
	Unreadable, Worker, CustomDir bool
}

// ArmedTmuxSupervisor reports what may hold number in repo (#1802). First, a
// repair worker: repairPRs are the pull requests with one in the capacity ledger,
// which may outlive its supervisor. It counts when a state says its PR closes the
// issue, or no state can say what the PR closes. Then the armed supervisor with a
// tmux launch target that may launch such work: the supervised PR itself when
// byPR, else a PR closing that issue. A PR never read may close any issue. Armed
// is supervisorLive; an arming state counts before it records its target.
// Repositories compare case-insensitively. It reads the default directory and
// every recorded one (stateDirs), following TargetHolds' listing rules, except
// that it fails closed on a state file that cannot be read, or whose PR is not a
// number: that is a claim when the file's name belongs to repo and, when byPR, to
// that PR. A readable claim is reported before an unreadable one. It is read-only
// and reads local files only; ArmedTmuxSupervisorWithGitHub may also ask GitHub.
func ArmedTmuxSupervisor(stateDirOverride, repo string, number int, byPR bool, repairPRs ...int) (TmuxClaim, error) {
	return armedTmuxSupervisor(stateDirOverride, repo, number, byPR, false, repairPRs)
}

// ArmedTmuxSupervisorWithGitHub is ArmedTmuxSupervisor for a caller that may
// reach GitHub (#2060): a repair PR that no state file describes counts only when
// GitHub says it closes the issue or the read fails.
func ArmedTmuxSupervisorWithGitHub(stateDirOverride, repo string, number int, byPR bool, repairPRs ...int) (TmuxClaim, error) {
	return armedTmuxSupervisor(stateDirOverride, repo, number, byPR, true, repairPRs)
}

// armedTmuxSupervisor is the scan behind both exported readers.
func armedTmuxSupervisor(stateDirOverride, repo string, number int, byPR, askGitHub bool, repairPRs []int) (TmuxClaim, error) {
	dir, err := stateDir(stateDirOverride)
	if err != nil {
		return TmuxClaim{}, fmt.Errorf("resolve babysit state directory: %w", err)
	}
	dirs, err := stateDirs(dir)
	if err != nil {
		return TmuxClaim{}, err
	}
	want := strconv.Itoa(number)
	var armed, unreadable TmuxClaim
	// Per PR: a state says it may close the issue, or one says it does not.
	mayClose, closesOther := map[string]bool{}, map[string]bool{}
	for i, d := range dirs {
		entries, err := os.ReadDir(d)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return TmuxClaim{}, fmt.Errorf("list babysit state directory %s: %w", d, err)
		}
		for _, e := range entries {
			if !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			s, err := readStateStrict(filepath.Join(d, e.Name()))
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			// The claim's PR goes into a command the user is told to run.
			if err != nil || !allDigits(s.PR) {
				hash, ok := stateFileRepoHash(e.Name())
				if !ok || hash != stateRepoHash(repo) && hash != stateRepoHash(strings.ToLower(repo)) {
					continue
				}
				// stateFileRepoHash accepted the name, so it is `<hash>-<pr>.json`.
				pr := strings.TrimSuffix(e.Name()[len(hash)+1:], ".json")
				mayClose[pr] = true
				if !byPR || pr == want {
					unreadable = TmuxClaim{PR: pr, Unreadable: true, CustomDir: i > 0}
				}
				continue
			}
			if !strings.EqualFold(s.Repo, repo) {
				continue
			}
			// A failed re-arm read leaves only the pin (#870) after a stop. The
			// first successful PR read sets it, so neither means never read.
			closes := closesIssue(s, number) || s.AutomergePin != nil && slices.Contains(s.AutomergePin.ClosingIssues, number)
			if closes || s.AutomergePin == nil && len(s.ClosingIssues) == 0 {
				mayClose[s.PR], closes = true, true
			} else {
				closesOther[s.PR] = true
			}
			matches := s.PR == want
			if !byPR {
				matches = closes
			}
			// An arming state with no session yet (an older arm) still counts, a
			// Herdr Core arm never does (#1682).
			targeted := s.LaunchBackend != refinerun.BackendHerdr && (s.LaunchSession != "" || s.Status == "arming")
			if armed.PR == "" && matches && targeted && supervisorLive(s) {
				armed = TmuxClaim{PR: s.PR, CustomDir: i > 0}
			}
		}
	}
	for _, n := range repairPRs {
		pr := strconv.Itoa(n)
		noState := !mayClose[pr] && !closesOther[pr]
		if mayClose[pr] || noState && (!askGitHub || prMayClose(repo, pr, number)) {
			return TmuxClaim{PR: pr, Worker: true}, nil
		}
	}
	if armed.PR != "" {
		return armed, nil
	}
	return unreadable, nil
}

// prMayClose reads from GitHub what pr closes. Only a complete reply that does
// not name number proves that pr leaves it open: a failed or undecodable read, a
// missing list and a reference without a number all count as closing it. The
// error text is dropped, because the refusal that follows prints no gh output.
func prMayClose(repo, pr string, number int) bool {
	var reply struct {
		ClosingIssuesReferences []closingIssue `json:"closingIssuesReferences"`
	}
	err := ghJSON(&reply, "pr", "view", pr, "--repo", repo, "--json", "closingIssuesReferences")
	if err != nil || reply.ClosingIssuesReferences == nil {
		return true
	}
	return slices.ContainsFunc(reply.ClosingIssuesReferences, func(c closingIssue) bool {
		return c.Number == number || c.Number < 1
	})
}

// allDigits reports a non-empty string of ASCII digits.
func allDigits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

// TargetHold is one supervisor in the launch-target hold, as TargetHolds reports
// it for the daemon's attention scan. The recorded session and socket stay out: a
// host path has no place in an entry the snapshot broadcasts.
type TargetHold struct{ Repo, PR string }

// TargetHolds lists the supervisors in the launch-target hold in the babysit
// state directory (stateDirOverride mirrors --state-dir; "" is the standard
// location), sorted by repo and PR number. It follows LiveSupervisors' listing
// rules: a directory that does not exist means nothing is held (nil, nil, nil),
// one that cannot be listed is an error, only *.json entries are state, and an
// entry that vanished between the listing and the read is skipped. A state file
// that cannot be read or decoded is never listed as a hold and never fails the
// scan: its path is returned in unreadable, so the caller can report it once.
func TargetHolds(stateDirOverride string) (holds []TargetHold, unreadable []string, err error) {
	dir, err := stateDir(stateDirOverride)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve babysit state directory: %w", err)
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("list babysit state directory %s: %w", dir, err)
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		s, err := readStateStrict(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			unreadable = append(unreadable, path)
			continue
		}
		if s.HoldReason == reasonLaunchTargetMissing {
			holds = append(holds, TargetHold{Repo: s.Repo, PR: s.PR})
		}
	}
	slices.SortFunc(holds, func(a, b TargetHold) int {
		if c := cmp.Compare(strings.ToLower(a.Repo), strings.ToLower(b.Repo)); c != 0 {
			return c
		}
		an, aerr := strconv.Atoi(a.PR)
		bn, berr := strconv.Atoi(b.PR)
		if aerr != nil || berr != nil {
			return cmp.Compare(a.PR, b.PR)
		}
		return cmp.Compare(an, bn)
	})
	return holds, unreadable, nil
}
