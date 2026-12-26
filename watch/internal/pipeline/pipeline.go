// Package pipeline implements the `cenci pipeline <stage> <id>` engine
// (ticket #558): the state machine, structured output contract, per-repo
// state persistence, flock-based concurrency guard, and the deterministic
// retry policy backing prepare's `gh issue view` call. pipeline_cmd.go
// (package main) owns flag parsing, dispatch, and rendering; this package
// owns everything below that boundary.
package pipeline

import (
	"fmt"
	"time"
)

// Opts are the resolved inputs to one `cenci pipeline <stage> <id>`
// invocation. RepoRoot and StateDir are test/override hooks mirroring the
// CLI's --repo/--state-dir flags: StateDir, when set, is used verbatim as
// the directory holding <id>.json (bypassing repo-root resolution
// entirely); otherwise RepoRoot (or, if empty, the git repo root resolved
// from the working directory) anchors the canonical
// <repo>/.cenci/pipeline/<id>.json path.
//
// Authorization (#1464) is `cenci pipeline plan --authorization <kind>`: the
// kind of plan-authorization record bare `plan` persists, bound to the plan
// file's bytes (authorization.go). Empty leaves the record unchanged; it is
// rejected on any other stage and together with Approve. An autonomous kind is
// recorded only when the plan is eligible, else held (#1846).
//
// Attended and Policy (#1846) are the evaluator's inputs. A nil Attended counts
// as attended and a nil Policy is the zero PlanPolicy, so a caller without them
// holds. Attended does not change Unattended(). Policy is called with the plan
// repo root, only for an autonomous `--authorization` kind whose rule set needs
// it and for the re-check of an unattended `--approve` over an autonomous record
// (#2056).
//
// HoldReasons and HoldMatches (#1695) are `--hold-reason <code>` and
// `--hold-match <code>:<pattern>=<location>`, each repeatable: the reason a
// `--authorization held` record carries. They are refused with any other
// authorization, on any other stage and together with Approve.
type Opts struct {
	Stage            string
	ID               string
	Approve          bool
	UseAuthorization string // Require this authorized digest, even for an attended no-op.
	NewPlanSHA256    string // Bind the first persist to the worker's own candidate.
	Authorization    string
	HoldReasons      []string
	HoldMatches      []string
	Attended         *bool
	Policy           func(repoRoot string) PlanPolicy
	RepoRoot         string
	StateDir         string
}

// PlanPolicy is the trusted planning policy of one plan repo: the raw
// planning.autonomy value and the sensitive-path policy. The zero value holds.
type PlanPolicy struct {
	Autonomy  string
	Sensitive SensitivePolicy
}

// Output is the structured {state, next_actions, artifacts, warnings,
// errors} contract every stage command emits on stdout. All four arrays are
// always non-nil (empty when there is nothing to report).
//
// Decision and Plan (ticket #560) are omitempty additions carried by
// `cenci pipeline plan-check`'s output. Besides it only `plan` sets Decision, and
// only for an autonomous `--authorization` request (#1846): the effective record
// kind (the requested one, `held` or a kept `human`). Every other stage/mechanics
// command leaves both absent, preserving the frozen #558 contract.
// DraftFreshness (#853) is the same shape: omitempty, populated only
// alongside plan-check's "awaiting-input" decision. Pipeline (#1293) is a
// pointer + omitempty for the same reason and is the last field, so
// plan-check's output without it is byte-identical to the pre-#1293 output.
type Output struct {
	State          string        `json:"state"`
	NextActions    []string      `json:"next_actions"`
	Artifacts      []string      `json:"artifacts"`
	Warnings       []string      `json:"warnings"`
	Errors         []string      `json:"errors"`
	Decision       string        `json:"decision,omitempty"`
	Plan           *PlanMeta     `json:"plan,omitempty"`
	DraftFreshness string        `json:"draft_freshness,omitempty"`
	Pipeline       *PipelineInfo `json:"pipeline,omitempty"`
}

// PipelineInfo (#1293) is the persisted pipeline state `plan-check` echoes
// next to its decision, so the implement skill can route a resumed run on
// the stage it crashed in. Empty strings and a zero PRNumber are omitted;
// WorktreeRegistered is always present. Stage is also omitted when the state
// file could not be read (WorktreeRegistered is then false).
type PipelineInfo struct {
	Stage              string `json:"stage,omitempty"`
	WorktreePath       string `json:"worktreePath,omitempty"`
	Branch             string `json:"branch,omitempty"`
	PRURL              string `json:"prUrl,omitempty"`
	PRNumber           int    `json:"prNumber,omitempty"`
	WorktreeRegistered bool   `json:"worktreeRegistered"`
}

// Run executes one pipeline stage command: it acquires the per-ticket state
// lock, loads the current stage, (for prepare, on the first run) confirms
// the ticket exists via a retried `gh issue view`, (for `plan --approve`
// only, ticket #688) grants plan-file-triggered stage adoption when
// adoptPlanFileStage's default-deny gate is satisfied, applies the
// state-machine transition, persists the result, and returns the structured
// contract. A refused call saves nothing, except a failed approve re-check,
// which saves the `held` record alone (#2056). A non-nil error always pairs with
// a fully-populated Output (state, next_actions, and errors[] all set) so callers
// can render the contract regardless of success or domain-level failure.
func Run(o Opts) (Output, error) {
	loc, err := resolveStateLocation(o)
	if err != nil {
		return errOutput(StageNew, "", err), err
	}
	d, err := openStateDir(loc, true)
	if err != nil {
		return errOutput(StageNew, loc.display, err), err
	}
	defer func() { _ = d.Close() }()
	path := d.displayPath()

	var out Output
	lockErr := withLock(d, defaultRetryConfig(), func() error {
		s, lerr := d.load()
		if lerr != nil {
			out = errOutput(StageNew, path, lerr)
			return lerr
		}

		if uerr := checkAuthorizationOpts(o); uerr != nil {
			out = errOutput(s.Stage, path, uerr)
			return uerr
		}

		if o.Stage == "prepare" && s.Stage == StageNew {
			if _, ghErr := ghIssueView(o.ID, defaultRetryConfig()); ghErr != nil {
				out = errOutput(s.Stage, path, ghErr)
				return ghErr
			}
		}

		// Plan-file-triggered stage adoption (ticket #688, closing #718
		// item 1): mutates s.Stage/s.PlanPath in memory, inside this same
		// lock acquisition, before the untouched transition() runs. See
		// adopt.go's doc comment for the full default-deny gate.
		var adoptedPath string
		var adopted bool
		// The state as loaded, before adoption moves it: what a failed approve
		// re-check saves its hold onto.
		loaded := s
		oldStage := s.Stage
		if adoptedPath, adopted = adoptPlanFileStage(o, s); adopted {
			s.Stage = StageWaitingForPlanApproval
			if s.PlanPath == "" {
				s.PlanPath = adoptedPath
			}
		}

		next, noop, tErr := transition(s.Stage, o.Stage, o.Approve)
		if tErr != nil {
			out = errOutput(s.Stage, path, tErr)
			return tErr
		}

		// Authorization rules run after the transition is known to be valid
		// and before anything mutates or saves: a refusal reports the
		// persisted stage (oldStage, not an adopted in-memory one) and leaves
		// the state file untouched. The one exception is a failed approve
		// re-check, which saves its `held` record onto the loaded state.
		auth, aErr := applyAuthorization(o, &s, noop)
		if aErr != nil {
			if auth != nil && auth.recheckHold != nil {
				loaded.Authorization = auth.recheckHold
				if serr := d.save(loaded); serr != nil {
					// The stored record is still the autonomous one, so the
					// release command aErr names would find nothing held.
					aErr = fmt.Errorf("%w; the hold was NOT recorded, so `cenci dispatch approve` will not see it: repair the pipeline state directory and re-run `plan --approve` first (saving the hold failed: %w)", aErr, serr)
				}
			}
			out = errOutput(oldStage, path, aErr)
			return aErr
		}

		warnings := []string{}
		if adopted {
			warnings = append(warnings, planAdoptionWarning(adoptedPath, oldStage))
		}
		warnings = append(warnings, auth.warnings...)
		held := auth.decision == AuthorizationHeld
		if held {
			warnings = append(warnings, fmt.Sprintf("plan for #%s is held for human review: %s", o.ID, HoldFull(auth.reason)))
		}
		if noop {
			warnings = append(warnings, noopWarning(next, o.Stage, o.Approve))
		}

		s.Stage = next
		s.ID = o.ID
		s.SchemaVersion = CurrentSchemaVersion
		s.UpdatedAt = time.Now().UTC()
		if serr := d.save(s); serr != nil {
			out = errOutput(next, path, serr)
			return serr
		}

		out = successOutput(next, path, warnings)
		out.Decision = string(auth.decision)
		if held {
			// The stage's default actions suggest a `--approve` that an
			// unattended session is refused.
			out.NextActions = []string{fmt.Sprintf("run `cenci dispatch approve %s` from an attended session", o.ID)}
		}
		return nil
	})

	if lockErr != nil {
		if out.State == "" {
			// The lock was never acquired (ErrLockContention): fn never ran,
			// so out was never populated. Best-effort peek at the current
			// on-disk stage (outside the lock, for reporting purposes only)
			// so the contract's state field isn't empty.
			out = errOutput(d.peekStage(), path, lockErr)
		}
		return out, lockErr
	}
	return out, nil
}

func successOutput(stage Stage, path string, warnings []string) Output {
	return Output{
		State:       string(stage),
		NextActions: nextActionsFor(stage),
		Artifacts:   []string{path},
		Warnings:    warnings,
		Errors:      []string{},
	}
}

func errOutput(stage Stage, path string, err error) Output {
	artifacts := []string{}
	if path != "" {
		artifacts = []string{path}
	}
	return Output{
		State:       string(stage),
		NextActions: nextActionsFor(stage),
		Artifacts:   artifacts,
		Warnings:    []string{},
		Errors:      []string{err.Error()},
	}
}
