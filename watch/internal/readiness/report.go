// Package readiness inspects the local runner without enrolling it or starting work.
package readiness

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/babysit"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/dispatch"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/localmode"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/run"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/setupdefaults"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/worktreeclean"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

type Policy = dispatch.ReadinessPolicy

func ReadPolicy(id dispatch.RepoIdentity) Policy { return dispatch.InspectDefaultPolicy(id) }

type Check struct {
	Name   string `json:"name"`
	State  string `json:"state"`
	Source string `json:"source"`
	Detail string `json:"detail"`
}

type Report struct {
	Repo           string  `json:"repo"`
	Dir            string  `json:"dir"`
	Enrolled       bool    `json:"enrolled"`
	Session        string  `json:"session"`
	Onboarding     string  `json:"onboarding"`
	Agent          string  `json:"agent"`
	PlanAgent      string  `json:"planAgent"`
	ImplementAgent string  `json:"implementAgent"`
	LocalMode      string  `json:"localMode"`
	ModeSource     string  `json:"modeSource"`
	Mode           string  `json:"mode"`
	Checks         []Check `json:"checks"`
	ProbeError     bool    `json:"probeError"`
	hold           string
}

func (r *Report) check(name, state, source, detail string, blocking, probeError bool) {
	r.Checks = append(r.Checks, Check{Name: name, State: state, Source: source, Detail: detail})
	if blocking && r.hold == "" {
		r.hold = detail
	}
	r.ProbeError = r.ProbeError || probeError
}

func (r *Report) finish(merge, fleet bool) {
	switch {
	case r.hold != "":
		r.Mode = "not ready (" + r.hold + ")"
	case (r.LocalMode == setupdefaults.ModeEligibleAutomerge || r.LocalMode == setupdefaults.UnsetEnrollmentMode) && merge && fleet:
		r.Mode = setupdefaults.ModeEligibleAutomerge
	default:
		r.Mode = "PR-only"
	}
}

// finishLocal is finish for a report that checked local files only: it can
// confirm a hold, but never that the repository is ready.
func (r *Report) finishLocal() {
	if r.hold != "" {
		r.Mode = "not ready (" + r.hold + ")"
		return
	}
	r.Mode = "not checked (" + r.LocalMode + " configured; run cenci autonomy status)"
}

func Resolve(configPath string, id dispatch.RepoIdentity) Report {
	return resolve(configPath, id, false)
}

// Summary reads only local files: the user config, the repository's local mode
// and onboarding record, and the capacity configuration. It starts no
// subprocess and makes no network call, so `cenci up` and `cenci dispatch
// status` never wait on GitHub, a container runtime, Herdr Core or the daemon.
// A local hold is conclusive and is reported as "not ready"; otherwise the mode
// says that readiness was not checked, because the remote and runtime
// prerequisites belong to Resolve (`cenci autonomy status`).
func Summary(configPath string, id dispatch.RepoIdentity) Report {
	return resolve(configPath, id, true)
}

func resolve(configPath string, id dispatch.RepoIdentity, summary bool) Report {
	r := Report{Repo: id.Repo, Dir: id.Dir}
	cfg, err := dispatch.LoadConfig(configPath)
	if err != nil {
		r.check("config", "failed", "user config", "config unreadable", true, true)
		r.finish(false, false)
		return r
	}
	index := dispatch.PassModes(cfg)
	var filter dispatch.RepoFilter
	for _, entry := range cfg.Repos {
		if strings.EqualFold(entry.Repo, id.Repo) {
			r.Enrolled = true
			id.Dir = entry.Dir
			r.Dir = entry.Dir
			r.Session = entry.Session
			filter = entry.Filter
		}
	}
	mode := index.For(id.Repo)
	r.LocalMode = mode.Mode
	r.Agent = mode.Agent
	if r.Agent == "" {
		r.Agent = cfg.DefaultAgent
	}
	r.PlanAgent = r.Agent
	r.ImplementAgent = r.Agent
	if mode.PlanAgent != "" {
		r.PlanAgent = mode.PlanAgent
	}
	if mode.ImplementAgent != "" {
		r.ImplementAgent = mode.ImplementAgent
	}
	r.ModeSource = "dispatch.repos[].mode"
	if mode.Mode == setupdefaults.UnsetEnrollmentMode {
		r.ModeSource = "legacy (no local mode)"
	}
	switch {
	case !r.Enrolled:
		r.check("enrollment", "failed", "dispatch.repos", "repo not enrolled", true, false)
	case mode.Invalid != "":
		r.check("local mode", "failed", r.ModeSource, mode.Invalid, true, false)
	case mode.Mode == setupdefaults.ModeOff:
		r.check("local mode", "configured", r.ModeSource, "local mode off", true, false)
	default:
		r.check("local mode", "configured", r.ModeSource, mode.Mode, false, false)
	}
	if r.Enrolled {
		r.check("enrollment", "configured", "dispatch.repos", id.Repo, false, false)
		if !summary {
			r.check("filters", "configured", "dispatch.repos[].filters", filtersDetail(filter), false, false)
		}
	}
	if summary && r.hold != "" {
		r.finishLocal()
		return r
	}
	offer, err := dispatch.Onboarding(configPath, id.Repo)
	if err != nil {
		r.check("onboarding", "unverified", "onboarding", "offer record unreadable", true, true)
	} else {
		r.Onboarding = offer
		detail := offer
		if detail == "" {
			detail = "not offered"
		}
		r.check("onboarding", "configured", "onboarding", detail, false, false)
	}
	fleet, err := dispatch.QueryAutomergeEnabled(configPath)
	if err != nil {
		r.check("fleet automerge", "failed", "automerge.enabled", "fleet automerge state unreadable", true, true)
	} else if fleet {
		r.check("fleet automerge", "configured", "automerge.enabled", "on", false, false)
	} else {
		r.check("fleet automerge", "configured", "automerge.enabled", "fleet automerge off", false, false)
	}
	if summary {
		r.capacityStatus(cfg, true)
		r.finishLocal()
		return r
	}
	auth, authErr := authStatus()
	switch {
	case authErr != nil:
		r.check("authentication", "failed", "gh auth status", "gh auth probe failed", true, true)
	case !auth:
		r.check("authentication", "failed", "gh auth status", "gh auth", true, false)
	default:
		r.check("authentication", "ready", "gh auth status", "authenticated", false, false)
	}
	var policy Policy
	if auth {
		policy = ReadPolicy(id)
		detail, err := workingHold(id)
		if err != nil {
			r.check("runner", "unverified", "GitHub Working / local pipeline", err.Error(), true, true)
		} else if detail != "" {
			r.check("runner", "failed", "GitHub Working / local pipeline", detail, true, false)
		} else {
			r.check("runner", "ready", "GitHub Working / local pipeline", "no foreign runner detected", false, false)
		}
	} else {
		policy.Error = "gh authentication required"
		r.check("runner", "unverified", "GitHub Working / local pipeline", policy.Error, true, false)
	}
	if policy.Error != "" {
		r.check("base sync", "unverified", "remote default / local tracking ref", policy.Error, true, auth)
	} else if policy.BaseIssue != "" {
		r.check("base sync", "failed", "remote default / local tracking ref", policy.BaseIssue, true, false)
	} else {
		r.check("base sync", "ready", "remote default / local tracking ref", "default branch confirmed", false, false)
	}
	if policy.Error != "" {
		r.check("committed policy", "unverified", "confirmed default branch", policy.Error, true, false)
	} else if !policy.Lean {
		r.check("committed policy", "failed", "confirmed default branch", "planning.autonomy is not lean", true, false)
	} else {
		r.check("committed policy", "ready", "confirmed default branch", "planning.autonomy is lean", false, false)
	}
	r.mergePolicyStatus(policy)
	r.coreStatus(herdr.CheckCore(context.Background()))
	r.sessionStatus()
	if r.Enrolled {
		r.tmuxRunsStatus()
	}
	if mode.HasStageAgents() {
		r.stageRuntimeStatus(configPath, id, "planning", r.PlanAgent)
		r.stageRuntimeStatus(configPath, id, "implementation", r.ImplementAgent)
	} else {
		r.runtimeStatus(configPath, id, false)
	}
	snap, snapshotErr := worktreeclean.ReadSnapshotWithin(watch.DefaultSocketPath(), probeTimeout)
	var loop watch.DispatchState
	if snap != nil && snap.Dispatch != nil {
		loop = *snap.Dispatch
	}
	switch {
	case snapshotErr != nil && !errors.Is(snapshotErr, watch.ErrDaemonUnreachable):
		r.check("supervisor", "failed", "daemon socket", "daemon snapshot unreadable", true, true)
	case snap == nil || !loop.DaemonRunning:
		r.check("supervisor", "failed", "daemon socket", "daemon unavailable", true, false)
	default:
		if err := CheckDaemonSupport(snap); err != nil {
			r.check("supervisor", "unsupported", "daemon socket", err.Error(), true, false)
		} else if mode.HasStageAgents() && !snap.StageAgentSupport {
			r.check("supervisor", "unsupported", "daemon socket", stageRunnerUnsupported, true, false)
		} else if err := babysit.CheckLocalModeSupport(id.Repo); err != nil {
			r.check("supervisor", "unverified", "active babysit supervisors", err.Error(), true, true)
		} else {
			r.check("supervisor", "ready", "daemon and active babysit supervisors", "local modes supported", false, false)
		}
	}

	switch {
	case !cfg.PlanRefined:
		r.check("dispatch pickup", "configured", "dispatch.planRefined", "fleet planning off", true, false)
	case cfg.PlanningAttended:
		r.check("dispatch pickup", "configured", "planning.attended", "attended planning enabled", true, false)
	default:
		r.check("dispatch pickup", "configured", "dispatch.planRefined", "refined pickup on", false, false)
	}
	if !loop.Enabled || !cfg.LoopEnabled || cfg.DaemonInterval <= 0 {
		r.check("dispatch loop", "failed", "daemon / dispatch.loopEnabled", "dispatch loop disabled", true, false)
	} else {
		r.check("dispatch loop", "configured", "daemon / dispatch.loopEnabled", "loop enabled", false, false)
	}
	r.capacityStatus(cfg, false)
	r.finish(policy.Merge, fleet)
	return r
}

// mergePolicyStatus records the merge policy check. A repository whose local
// mode is explicitly eligible-automerge is held when the confirmed default
// branch was read successfully and carries no automerge block: that is a
// successful negative probe, so it blocks without a probe error. Legacy and
// pr-only repositories keep the non-blocking downgrade, and an unreadable
// policy stays unverified because base sync already records that hold.
//
// When the confirmed default branch carries an automerge block that babysit
// rejects, policy.MergeReason (babysit's own reason) replaces the detail text
// of the non-configured checks. It never changes the state or whether the
// check blocks, and an Error keeps the default detail.
func (r *Report) mergePolicyStatus(policy Policy) {
	const source = "confirmed default branch"
	detail := "policy not on default branch"
	if policy.Error == "" && policy.MergeReason != "" {
		detail = policy.MergeReason
	}
	switch {
	case policy.Merge:
		r.check("merge policy", "configured", source, "per-ticket automerge:ok and PR-specific CI, feedback and policy checks required", false, false)
	case policy.Error == "" && r.LocalMode == localmode.EligibleAutomerge:
		r.check("merge policy", "failed", source, detail, true, false)
	default:
		r.check("merge policy", "unverified", source, detail, false, false)
	}
}

// filtersDetail renders the set dimensions of a repository's machine-local
// filters on one line, labels quoted; "none" when nothing restricts pickup.
func filtersDetail(f dispatch.RepoFilter) string {
	var parts []string
	if len(f.Milestones) > 0 {
		numbers := make([]string, len(f.Milestones))
		for i, n := range f.Milestones {
			numbers[i] = strconv.Itoa(n)
		}
		parts = append(parts, "milestones: "+strings.Join(numbers, ", "))
	}
	for _, dimension := range []struct {
		name   string
		labels []string
	}{{"labelsAll", f.LabelsAll}, {"labelsAny", f.LabelsAny}, {"labelsNone", f.LabelsNone}} {
		if len(dimension.labels) == 0 {
			continue
		}
		quoted := make([]string, len(dimension.labels))
		for i, label := range dimension.labels {
			quoted[i] = strconv.Quote(label)
		}
		parts = append(parts, dimension.name+": "+strings.Join(quoted, ", "))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, "; ")
}

// coreStatus records the Herdr Core verdict. A hold is a successful negative
// probe, never a probe error, and a Core that allows work grants nothing: the
// other checks still decide.
func (r *Report) coreStatus(core herdr.CoreReadiness) {
	r.check("core", core.State.String(), "herdr-core", core.Reason+"; next: "+core.Next, !core.Allows, false)
}

// tmuxRunsStatus reports the repository's unfinished legacy tmux work. It is
// information only: it never holds, and a count that cannot be read is
// "unknown", never zero.
func (r *Report) tmuxRunsStatus() {
	const source = "run records and capacity ledger"
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	count, err := run.LegacyRuns(ctx, r.Repo)
	if err != nil {
		r.check("tmux runs", "unverified", source, "unknown", false, false)
		return
	}
	r.check("tmux runs", "configured", source, fmt.Sprintf("unfinished runs recorded on tmux: %d; they keep their original identity", count), false, false)
}

func (r *Report) sessionStatus() {
	source := "cenci tmux socket"
	resolve := tmux.CenciSocketPath
	if r.LocalMode == localmode.Legacy {
		source = "dispatch tmux socket"
		resolve = tmux.ResolveSocket
	}
	if strings.TrimSpace(r.Session) == "" {
		r.check("session", "failed", source, "session unconfigured", true, false)
		return
	}
	socket, err := resolve()
	if err != nil {
		r.check("session", "failed", source, "socket unavailable", true, true)
		return
	}
	present, err := (&tmux.ExecClient{}).HasSession(socket, r.Session)
	switch {
	case err != nil:
		r.check("session", "failed", source, "session probe failed", true, true)
	case !present:
		r.check("session", "failed", source, "session "+r.Session+" not found", true, false)
	default:
		r.check("session", "ready", source, r.Session, false, false)
	}
}

func (r *Report) capacityStatus(cfg dispatch.Config, summary bool) {
	if summary {
		limit, reason := dispatch.RepoSlotLimit(cfg, r.Repo)
		if reason != "" {
			r.check("worker admission", "unverified", "shared branch-writer ledger", reason, true, true)
		} else if limit == 0 {
			r.check("worker admission", "configured", "shared branch-writer ledger", "capacity is zero", true, false)
		}
		return
	}

	st := dispatch.ReadCapacityStatus(cfg)
	if st.Err != "" {
		r.check("capacity", "unverified", "worker admission ledger / daemon", st.Err, true, true)
		r.check("worker admission", "unverified", "shared branch-writer ledger", st.Err, true, true)
		return
	}
	used, limit := st.Used, st.Total
	for _, c := range st.Repos {
		if strings.EqualFold(c.Repo, r.Repo) {
			used, limit = c.Used, c.Cap
			break
		}
	}
	detail := fmt.Sprintf("%d/%d slots", used, limit)
	if st.Reserved > 0 {
		// The reserve binds every dispatch launch, a repo-capped repo's included
		// (#1714), so the suffix does not depend on which cap the detail shows.
		detail += fmt.Sprintf(", %d reserved for repairs", st.Reserved)
	}
	r.check("capacity", "configured", "worker admission ledger / daemon", detail, false, false)
	if limit == 0 {
		r.check("worker admission", "configured", "shared branch-writer ledger", "capacity is zero", true, false)
	} else {
		r.check("worker admission", "ready", "shared branch-writer ledger", "serialized branch writers", false, false)
	}
}
