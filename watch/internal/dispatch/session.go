package dispatch

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/localmode"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/run"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

// ErrSessionUnconfigured is the sentinel a real pass returns for every repo
// whose ticket was skipped with `session unconfigured`: an empty or
// whitespace-only repos[].session (#927, #1464). Plain errors.New, no
// internal/errcode registration -- mirrors ErrReconcileStateUnreadable
// (state.go).
var ErrSessionUnconfigured = errors.New("dispatch: session unconfigured")

// ErrSessionMissing is the sentinel a real pass returns for every repo whose
// ticket was skipped with `session absent`: a non-empty repos[].session that
// HasSession reported absent (#927, #1464).
var ErrSessionMissing = errors.New("dispatch: session missing")

// ErrSessionProbeFailed is the sentinel a real pass returns for every repo
// whose ticket was skipped with `session probe failed`: HasSession returned an
// error, so the session's existence is unknown (#1464). Kept distinct from
// ErrSessionMissing so "absent" and "could not check" never merge.
var ErrSessionProbeFailed = errors.New("dispatch: session probe failed")

// buildSessionByRepo maps repo -> its configured (possibly empty) session,
// mirroring dirByRepo's exact shape (dispatch.go) and keyed the same way, off
// rc.Repo (last entry wins on a duplicated repo). The value is trimmed once
// here so the eligibility probe (resolveSessionEligibility) and the value
// spawned into run.Opts.Session are guaranteed to be the same string, rather
// than relying solely on run.Run's own downstream trim.
func buildSessionByRepo(repos []RepoConfig) map[string]string {
	sessionByRepo := make(map[string]string, len(repos))
	for _, rc := range repos {
		sessionByRepo[rc.Repo] = strings.TrimSpace(rc.Session)
	}
	return sessionByRepo
}

// Setup creates its sessions on the dedicated cenci server. Legacy enrollments
// keep the server selected by their caller. Group probes by target server so
// the same session name on two different sockets is never conflated. The third
// result is every probed repo's outcome (#1710), keyed by repo, which the
// combined loop's stall tracker consumes; the fourth maps each repo left out of
// the probe because of a deliberate work hold to its reason, which that tracker
// treats as an end to their absence, not as an idle pass. A hold derived from a
// configuration problem (Policy.Invalid) is left out of that map: it can lift
// without anyone deciding anything, so it must not end a stall.
func passSessions(cfg Config, modes localmode.Index, tickets []Ticket, ctrl run.Controller, dryRun bool, out io.Writer) (map[string]SessionEligibility, map[string]string, map[string]sessionOutcome, map[string]string) {
	var legacy, configured []RepoConfig
	held := map[string]string{}
	for _, repo := range cfg.Repos {
		mode := modes.For(repo.Repo)
		switch {
		case mode.WorkHold() != "":
			// Decide reports this reason even when the session is absent.
			if mode.Invalid == "" {
				held[repo.Repo] = mode.WorkHold()
			}
		case mode.Mode == localmode.Legacy:
			legacy = append(legacy, repo)
		default:
			configured = append(configured, repo)
		}
	}
	eligible := map[string]SessionEligibility{}
	sockets := map[string]string{}
	outcomes := map[string]sessionOutcome{}
	probe := func(repos []RepoConfig, isLegacy bool, resolve func() (string, error)) {
		if len(repos) == 0 {
			return
		}
		var socket string
		var err error
		if !dryRun {
			socket, err = resolve()
		}
		groupEligible, groupOutcomes := resolveSessionEligibility(repos, isLegacy, tickets, ctrl, socket, err, dryRun, cfg.Path, out)
		maps.Copy(eligible, groupEligible)
		maps.Copy(outcomes, groupOutcomes)
		for _, repo := range repos {
			sockets[repo.Repo] = socket
		}
	}
	probe(legacy, true, resolveLaunchSocket)
	probe(configured, false, tmux.CenciSocketPath)
	return eligible, sockets, outcomes, held
}

// sessionCandidateRepos is the set of repos holding at least one ticket that
// could become a dispatch this pass: one carrying Planned, Input Needed or
// Refined. Decide's board-state rule turns every other ticket away before any
// launch, so this is a superset of the repos with an ActionDispatch decision --
// a repo outside it never needs a probe.
func sessionCandidateRepos(tickets []Ticket) map[string]bool {
	repos := make(map[string]bool)
	for _, t := range tickets {
		if hasLabel(t.Labels, labelPlanned) || hasLabel(t.Labels, labelInputNeeded) || hasLabel(t.Labels, labelRefined) {
			repos[t.Repo] = true
		}
	}
	return repos
}

// resolveSessionEligibility is the #1464 per-repo session verdict, resolved
// once per pass before Decide so an ineligible repo's tickets are skipped ahead
// of the cap check and never take a slot (replacing #927's post-Decide
// gateSessions). For every candidate repo (sessionCandidateRepos), in config
// order:
//
//   - an empty/whitespace-only repos[].session is SessionUnconfigured;
//   - otherwise the trimmed name is probed with ctrl.HasSession on socket (the
//     one tmux socket the spawn will launch on, #1431) -- at most once per
//     distinct name per pass, so repos sharing a session share one probe --
//     giving SessionProbeFailed on an error, SessionAbsent on false and
//     SessionEligible on true. ctrl.CurrentSession is never consulted: config
//     is the only source of the target. When socketErr is non-nil the socket
//     could not be resolved: nothing is probed (never on the ambient server),
//     every probed repo is SessionProbeFailed, and the cause is logged once.
//
// A dry run probes nothing: a configured session gets no entry (the dispatch
// line notes it as not probed instead), while SessionUnconfigured, known from
// config alone, is still reported. Each ineligible repo logs one line naming
// its remedy. A repo absent from the result is permissive in Decide (mirroring
// RepoMemory), but applyDispatch spawns only for an explicit SessionEligible.
//
// #1710: legacy says which mode group repos belong to (it picks the recovery
// text of an absent session). Beside the verdicts the second result is every
// probed repo's sessionOutcome. An absent verdict is classified once per
// distinct session per pass (the absence notes and the default-server hint, both
// read-only probes that never change the verdict).
func resolveSessionEligibility(repos []RepoConfig, legacy bool, tickets []Ticket, ctrl run.Controller, socket string, socketErr error, dryRun bool, configPath string, out io.Writer) (map[string]SessionEligibility, map[string]sessionOutcome) {
	candidates := sessionCandidateRepos(tickets)
	sessionByRepo := buildSessionByRepo(repos)
	type probeResult struct {
		live bool
		err  error
		note string
	}
	probes := make(map[string]probeResult)
	eligibility := make(map[string]SessionEligibility)
	outcomes := make(map[string]sessionOutcome)
	socketErrLogged := false

	for _, rc := range repos {
		if !candidates[rc.Repo] {
			continue
		}
		if _, done := eligibility[rc.Repo]; done {
			continue
		}
		session := sessionByRepo[rc.Repo]
		if session == "" {
			eligibility[rc.Repo] = SessionUnconfigured
			outcomes[rc.Repo] = sessionOutcome{Verdict: SessionUnconfigured}
			logf(out, "dispatch: no target tmux session for %s; set repos[].session in %s\n", rc.Repo, configPath)
			continue
		}
		if dryRun {
			continue
		}
		if socketErr != nil {
			eligibility[rc.Repo] = SessionProbeFailed
			outcomes[rc.Repo] = sessionOutcome{Verdict: SessionProbeFailed, Session: session}
			if !socketErrLogged {
				socketErrLogged = true
				logf(out, "dispatch: resolving the tmux socket to probe sessions on failed: %v; check $TMUX\n", socketErr)
			}
			continue
		}
		p, probed := probes[session]
		if !probed {
			live, err := ctrl.HasSession(socket, session)
			p = probeResult{live: live, err: err}
			if err == nil && !live {
				p.note = absenceNote(socket, session)
			}
			probes[session] = p
		}
		outcome := sessionOutcome{Session: session, Socket: socket}
		switch {
		case p.err != nil:
			outcome.Verdict = SessionProbeFailed
			logf(out, "dispatch: probing configured session %q for %s on tmux server %s failed: %v; check that the server is running and reachable (`cenci up` starts the cenci server)\n", session, rc.Repo, socket, p.err)
		case !p.live:
			outcome.Verdict = SessionAbsent
			outcome.Note = p.note
			outcome.Recover = sessionRecovery(rc, legacy, session, socket)
			// A legacy recovery already offers the re-point; a configured-mode one
			// names `cenci up` and adds it.
			alternative := ""
			if !legacy {
				alternative = "; or point repos[].session at an existing session with `cenci dispatch enroll --session <name>`"
			}
			logf(out, "dispatch: configured session %q for %s not found on tmux server %s; recover: %s%s\n", session, rc.Repo, socket, outcome.Recover, alternative)
		default:
			outcome.Verdict = SessionEligible
		}
		eligibility[rc.Repo] = outcome.Verdict
		outcomes[rc.Repo] = outcome
	}
	return eligibility, outcomes
}

// sessionSkipSentinels builds a real pass's session sentinels from its
// decisions: one wrapped sentinel per repo with a session-skip decision, in
// decision order, joined (nil when there is none). A dry run never calls it.
func sessionSkipSentinels(decisions []Decision) error {
	seen := make(map[string]bool)
	var errs []error
	for _, d := range decisions {
		if d.Action != ActionSkip || seen[d.Ticket.Repo] {
			continue
		}
		var sentinel error
		switch d.Reason {
		case reasonSessionUnconfigured:
			sentinel = ErrSessionUnconfigured
		case reasonSessionAbsent:
			sentinel = ErrSessionMissing
		case reasonSessionProbeFailed:
			sentinel = ErrSessionProbeFailed
		default:
			continue
		}
		seen[d.Ticket.Repo] = true
		errs = append(errs, fmt.Errorf("%s: %w", d.Ticket.Repo, sentinel))
	}
	return errors.Join(errs...)
}

// legacySessionRepos returns, in cfg.Repos order, the repo names whose
// configured session is empty -- the set the #927 legacy top-level
// dispatch.session deprecation line names when Config.LegacyTopLevelSession
// is true. Read-only: it never mutates or back-fills anything.
func legacySessionRepos(repos []RepoConfig) []string {
	var names []string
	for _, rc := range repos {
		if strings.TrimSpace(rc.Session) == "" {
			names = append(names, rc.Repo)
		}
	}
	return names
}

// logLegacyTopLevelSessionDeprecation logs the once-per-pass #927 deprecation
// line when cfg still carries a leftover top-level dispatch.session with a
// non-empty value AND >=1 enrolled repo has no session of its own -- purely
// informational, it never gates a pass (Config.LegacyTopLevelSession is
// read-only detection) and never reaches LastError.
func logLegacyTopLevelSessionDeprecation(cfg Config, out io.Writer) {
	if !cfg.LegacyTopLevelSession {
		return
	}
	names := legacySessionRepos(cfg.Repos)
	if len(names) == 0 {
		return
	}
	logf(out, "dispatch: config %s has a legacy top-level dispatch.session; it is no longer used -- set repos[].session for %s\n", cfg.Path, strings.Join(names, ", "))
}

// sessionPresenceFn is the classified session probe (#1710) behind the absence
// notes and the default-server hint: it tells "no server on the socket" from
// "no such session" and never creates anything (tmux.ProbeSession issues
// has-session only). defaultTmuxSocketFn names the default server's socket for
// the hint. Both are seams so tests never exec the developer's tmux
// (TestMain stubs them, watch/docs/test-isolation.md). HasSession stays the
// source of the verdict: a failed classification only drops a note.
var (
	sessionPresenceFn   = tmux.ProbeSession
	defaultTmuxSocketFn = tmux.DefaultSocketPath
)

// sessionOutcome is one probed repo's session verdict and what is known about
// it, resolved once per pass by resolveSessionEligibility.
type sessionOutcome struct {
	Verdict SessionEligibility
	// Session is the trimmed repos[].session that was probed ("" when unconfigured).
	Session string
	// Socket is the tmux socket the probe ran on ("" when it was never resolved).
	Socket string
	// Note is the absence notes for a SessionAbsent verdict, joined by "; ": which
	// of "no server" or "no such session" it is, then the same-name-on-the-default-
	// server hint. Empty when neither could be established.
	Note string
	// Recover is the operator's recovery text for a SessionAbsent verdict.
	Recover string
}

// sessionReport carries one real pass's per-repo outcomes, keyed by repos[].repo,
// out of applyDispatch to the combined loop's stall tracker. Only a repo the pass
// actually probed (a candidate ticket, a resolved session) has an entry.
type sessionReport struct {
	Outcomes map[string]sessionOutcome
	// Excluded maps each repo passSessions deliberately left out of the probe
	// because a decided work hold keeps it from launching (mode off, the unverified
	// codex handoff) to that hold's reason. A hold that comes from a configuration
	// problem (localmode.Policy.Invalid: an unreadable machine profile, a mistyped
	// mode or agent, a duplicate row) is not listed: the repo's mode is unknown, not
	// decided, so it is treated like a repo missing from both maps, which was merely
	// idle (or unknowable) this pass and holds its count.
	Excluded map[string]string
}

// safeRecoveryDir is the directory text `cd <dir> && cenci up` carries bare; any
// other directory is %q-quoted, so a newline or quote in config can never forge
// a `stalled:` line.
var safeRecoveryDir = regexp.MustCompile(`^[A-Za-z0-9_./~+-]+$`)

// sessionRecovery is the operator's recovery text for a repo whose configured
// session is absent (#1710). A configured-mode repo is recreated by `cenci up`
// from its checkout; a legacy repo keeps the server selected by its caller, which
// `cenci up` does not touch, so it is told to start the session or re-point it.
func sessionRecovery(rc RepoConfig, legacy bool, session, socket string) string {
	if legacy {
		return fmt.Sprintf("start session %q on %s, or re-point it with cenci dispatch enroll --session <name>", session, socket)
	}
	dir := strings.TrimSpace(rc.Dir)
	switch {
	case dir == "":
		return fmt.Sprintf("cenci up from the %s checkout", rc.Repo)
	case safeRecoveryDir.MatchString(dir):
		return "cd " + dir + " && cenci up"
	default:
		return fmt.Sprintf("cd %q && cenci up", dir)
	}
}

// absenceNote builds the notes a `session absent` skip line carries (#1710) from
// two bounded, read-only probes of an absent session: the probed server's own
// answer (nothing listening, or a server without the session) and whether the
// same name exists on the default tmux server. Either failing, or timing out,
// only drops its own note; the verdict never depends on it.
func absenceNote(socket, session string) string {
	var notes []string
	if presence, err := sessionPresenceFn(socket, session); err == nil {
		switch presence {
		case tmux.SessionNoServer:
			notes = append(notes, "no tmux server on "+socket)
		case tmux.SessionMissing:
			notes = append(notes, fmt.Sprintf("server running, no session %q", session))
		}
	}
	if hint := defaultServerHint(socket, session); hint != "" {
		notes = append(notes, hint)
	}
	return strings.Join(notes, "; ")
}

// defaultServerHint names the default tmux server when it holds a session called
// session: the usual cause of an absent configured session is that it was
// started on the wrong server. It is skipped when the probed socket already is
// the default server's.
func defaultServerHint(probedSocket, session string) string {
	def, err := defaultTmuxSocketFn()
	if err != nil || filepath.Clean(def) == filepath.Clean(probedSocket) {
		return ""
	}
	if presence, err := sessionPresenceFn(def, session); err != nil || presence != tmux.SessionLive {
		return ""
	}
	return fmt.Sprintf("a session %q exists on the default tmux server %s", session, def)
}

// stallTracker counts, per enrolled repo, the consecutive probed passes in which
// its configured session was absent, and holds the repos that crossed
// dispatch.sessionMissingPasses (#1710). It lives in memory only, owned by
// RunCombinedLoop: a restarted daemon starts again at zero, and one-shot passes
// and dry runs never hold one.
//
// Per pass, in cfg.Repos order: an absent verdict counts; an eligible verdict
// clears the count and the stall; a repo the pass did not probe (no candidate
// ticket) and a probe failure or unconfigured session hold both as they were. A
// repo that leaves cfg.Repos, whose trimmed session or probed socket changed, or
// that a deliberate work hold excludes from the probe (sessionReport.Excluded;
// not a hold caused by a configuration problem, which holds like an idle pass) is
// dropped, because its count described another target or no longer blocks
// anything. Each
// clear of a raised stall logs one line. Every method is nil-safe so a caller
// without a tracker needs no branch (reset, the loop turned off, logs nothing).
type stallTracker struct {
	repos map[string]*stallState
	// order is the stalled repos in cfg.Repos order as of the last observe.
	order []string
}

type stallState struct {
	session, socket, recover string
	passes                   int
	stalled                  bool
}

func newStallTracker() *stallTracker {
	return &stallTracker{repos: map[string]*stallState{}}
}

// drop forgets a repo's count and stall for a reason other than finding its
// session, and logs one `loop stall cleared` line when a raised stall goes: a
// raise is logged, so a silent clear would leave the operator guessing. A repo
// that never reached the stalled state is dropped without a line. The line must
// not contain `loop stalled`, the substring P2 counts.
func (t *stallTracker) drop(repo, reason string, out io.Writer) {
	if st := t.repos[repo]; st != nil && st.stalled {
		logf(out, "dispatch: loop stall cleared for %s: %s\n", repo, reason)
	}
	delete(t.repos, repo)
}

// observe folds one real pass's report into the tracker and logs one
// `loop stalled` line for each repo that stalls on this pass, and one
// `loop recovered` or `loop stall cleared` line for each stalled repo it clears.
func (t *stallTracker) observe(cfg Config, report *sessionReport, out io.Writer) {
	if t == nil {
		return
	}
	threshold := cfg.SessionMissingPasses
	if threshold < 1 {
		threshold = defaultSessionMissingPasses
	}
	sessions := make(map[string]string, len(cfg.Repos))
	var enrolled []string
	for _, rc := range cfg.Repos {
		if _, dup := sessions[rc.Repo]; !dup {
			sessions[rc.Repo] = strings.TrimSpace(rc.Session)
			enrolled = append(enrolled, rc.Repo)
		}
	}
	for _, repo := range slices.Sorted(maps.Keys(t.repos)) {
		if _, ok := sessions[repo]; !ok {
			t.drop(repo, "the repo is no longer enrolled", out)
		}
	}

	var stalled []string
	for _, repo := range enrolled {
		session := sessions[repo]
		st := t.repos[repo]
		if st != nil && st.session != session {
			t.drop(repo, fmt.Sprintf("its session changed from %q to %q", st.session, session), out)
			st = nil
		}
		var outcome sessionOutcome
		probed := false
		if report != nil {
			outcome, probed = report.Outcomes[repo]
			// A repo under a deliberate work hold was left out of the probe on purpose:
			// its absence no longer blocks anything, unlike an idle repo, which holds
			// its count.
			if reason, held := report.Excluded[repo]; held {
				t.drop(repo, fmt.Sprintf("the repo is on a work hold (%s)", reason), out)
				continue
			}
		}
		if probed && st != nil && outcome.Socket != "" && st.socket != "" && outcome.Socket != st.socket {
			t.drop(repo, fmt.Sprintf("its probed socket changed from %s to %s", st.socket, outcome.Socket), out)
			st = nil
		}
		if probed {
			switch outcome.Verdict {
			case SessionAbsent:
				if st == nil {
					st = &stallState{session: session}
					t.repos[repo] = st
				}
				st.socket, st.recover = outcome.Socket, outcome.Recover
				st.passes++
				if !st.stalled && st.passes >= threshold {
					st.stalled = true
					logf(out, "dispatch: loop stalled for %s: session %q missing on %s; recover: %s\n", repo, session, st.socket, st.recover)
				}
			case SessionEligible:
				if st != nil && st.stalled {
					logf(out, "dispatch: loop recovered for %s: session %q found on %s\n", repo, session, outcome.Socket)
				}
				delete(t.repos, repo)
				st = nil
			}
		}
		if st != nil && st.stalled {
			stalled = append(stalled, repo)
		}
	}
	t.order = stalled
}

// windows is the stalled repos' synthetic attention entries: status `failed`
// (P43, no new status), named `<owner/repo> dispatch stalled`. A fresh slice on
// every call, nil when no repo is stalled, so a published snapshot never aliases
// the tracker.
func (t *stallTracker) windows() []watch.WindowState {
	if t == nil || len(t.order) == 0 {
		return nil
	}
	out := make([]watch.WindowState, 0, len(t.order))
	for _, repo := range t.order {
		out = append(out, watch.WindowState{WindowName: repo + " dispatch stalled", Status: "failed"})
	}
	return out
}

// records is the stalled repos' DispatchState records, with the same freshness
// and nil-when-empty contract as windows (the JSON key is omitempty).
func (t *stallTracker) records() []watch.DispatchStall {
	if t == nil || len(t.order) == 0 {
		return nil
	}
	out := make([]watch.DispatchStall, 0, len(t.order))
	for _, repo := range t.order {
		st := t.repos[repo]
		out = append(out, watch.DispatchStall{Repo: repo, Session: st.session, Socket: st.socket, Recover: st.recover})
	}
	return out
}

// reset forgets every count and stall: the loop was turned off.
func (t *stallTracker) reset() {
	if t == nil {
		return
	}
	clear(t.repos)
	t.order = nil
}

// isSessionSentinel reports whether err is (or wraps) any session sentinel
// (#927, #1464) -- the check RunOnce, isLoopContinuable and passError use to
// treat a per-repo session skip distinctly from every other RunOnce error.
func isSessionSentinel(err error) bool {
	return errors.Is(err, ErrSessionUnconfigured) || errors.Is(err, ErrSessionMissing) || errors.Is(err, ErrSessionProbeFailed)
}
