package pipeline

// The read-only pre-evaluation behind `cenci planning eligibility` (#1847): the
// verdict `plan --authorization` would compute (judgePlan), over one explicitly
// named plan file, so a session can write its front matter before it binds. It
// ignores front matter, applies no escalation state, takes no lock and writes no
// file. The binding call owns the verdict; this one never records anything.

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

// EligibilityPreview is the pre-evaluated verdict. Decision is the requested
// kind or `held`; Reasons is never nil; Summary is HoldFull of Reasons when
// held and empty otherwise.
type EligibilityPreview struct {
	Decision AuthorizationKind `json:"decision"`
	Reasons  HoldReason        `json:"reasons"`
	Summary  string            `json:"summary"`
}

const plansDirName = ".plans"

// PreviewEligibility judges planFile for o's ticket and requested autonomous
// kind (o.Authorization) from the persisted stage. planFile is relative to the
// plan repo root and is validated before any state or policy is read. No error
// carries the rejected value or plan text.
func PreviewEligibility(o Opts, planFile string) (EligibilityPreview, error) {
	loc, err := resolveStateLocation(o)
	if err != nil {
		return EligibilityPreview{}, err
	}
	plan, err := readPreviewPlan(o, planFile)
	if err != nil {
		return EligibilityPreview{}, err
	}
	stage, err := peekPersistedStage(loc)
	if err != nil {
		return EligibilityPreview{}, err
	}
	kind := AuthorizationKind(o.Authorization)
	reason, err := judgePlan(o, plan, kind, stage, false)
	if err != nil {
		return EligibilityPreview{}, err
	}
	if len(reason) > 0 {
		return EligibilityPreview{Decision: AuthorizationHeld, Reasons: reason, Summary: HoldFull(reason)}, nil
	}
	return EligibilityPreview{Decision: kind, Reasons: HoldReason{}}, nil
}

// isPreviewPlanName reports whether name is ticket id's saved plan,
// <id>-<slug>.md, or its resume candidate, .<id>-<slug>.candidate.md.
func isPreviewPlanName(id, name string) bool {
	for _, form := range []struct{ prefix, suffix string }{
		{id + "-", ".md"},
		{"." + id + "-", ".candidate.md"},
	} {
		rest, hasPrefix := strings.CutPrefix(name, form.prefix)
		slug, hasSuffix := strings.CutSuffix(rest, form.suffix)
		if hasPrefix && hasSuffix && isValidPlanSlug(slug) {
			return true
		}
	}
	return false
}

// readPreviewPlan reads planFile through a handle on a plain .plans directory,
// with the state file's symlink, FIFO, swap and size checks.
func readPreviewPlan(o Opts, planFile string) ([]byte, error) {
	name, inPlans := strings.CutPrefix(planFile, plansDirName+"/")
	if !inPlans || !isPreviewPlanName(o.ID, name) {
		return nil, fmt.Errorf("--plan-file must be %[1]s/<id>-<slug>.md or %[1]s/.<id>-<slug>.candidate.md", plansDirName)
	}
	repoRoot, err := resolvePlanRepoRoot(o.RepoRoot)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(repoRoot)
	if err != nil {
		return nil, fmt.Errorf("open repo root: %w", err)
	}
	defer func() { _ = root.Close() }()
	plans, err := descend(root, repoRoot, plansDirName)
	if err != nil {
		return nil, fmt.Errorf("%s is missing or not a plain directory", plansDirName)
	}
	dir := &stateDir{root: plans, dir: plansDirName, file: name}
	defer func() { _ = dir.Close() }()
	data, err := dir.readRaw()
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, errors.New("plan file not found")
	case err != nil:
		return nil, fmt.Errorf("plan file could not be read (it must be a regular file of at most %d bytes)", maxStateFileBytes)
	}
	return data, nil
}

// peekPersistedStage reads the ticket's stage without creating the state
// directory or taking its lock; state saves are atomic renames, so the read is
// consistent. Nothing recorded is StageNew, and an unreadable state is an error.
func peekPersistedStage(loc stateLocation) (Stage, error) {
	dir, err := openStateDir(loc, false)
	if errors.Is(err, fs.ErrNotExist) {
		return StageNew, nil
	}
	if err != nil {
		return "", err
	}
	defer func() { _ = dir.Close() }()
	state, err := dir.load()
	if err != nil {
		return "", err
	}
	return state.Stage, nil
}
