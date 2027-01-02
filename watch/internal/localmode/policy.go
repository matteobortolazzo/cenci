// Package localmode describes the machine-local restrictions on unattended work.
package localmode

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/config"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/setupdefaults"
)

// The modes are setupdefaults' constants, so the two can never drift.
const (
	Legacy            = setupdefaults.ModeLegacy
	Off               = setupdefaults.ModeOff
	PROnly            = setupdefaults.ModePROnly
	EligibleAutomerge = setupdefaults.ModeEligibleAutomerge
)

type Policy struct {
	Mode           string
	Agent          string
	PlanAgent      string
	ImplementAgent string
	Invalid        string
}

func (p Policy) HasStageAgents() bool { return p.PlanAgent != "" || p.ImplementAgent != "" }

// Parse preserves the permissive legacy behavior only for an absent field. A
// present null, empty string, or unrecognized value cannot grant permission.
func Parse(mode, agent json.RawMessage, stages ...json.RawMessage) Policy {
	p := Policy{Mode: setupdefaults.UnsetEnrollmentMode}
	if len(mode) > 0 {
		value, err := stringValue(mode)
		switch {
		case err != nil:
			return Policy{Mode: Off, Invalid: "invalid local mode (expected a string)"}
		case setupdefaults.ValidMode(value):
			p.Mode = value
		default:
			return Policy{Mode: Off, Invalid: fmt.Sprintf("invalid local mode %q", value)}
		}
	}
	if len(agent) > 0 {
		value, err := stringValue(agent)
		switch {
		case err != nil:
			return Policy{Mode: Off, Invalid: "invalid local agent (expected a string)"}
		case setupdefaults.ValidAgent(value):
			p.Agent = value
		default:
			return Policy{Mode: Off, Invalid: fmt.Sprintf("invalid local agent %q", value)}
		}
	} else if p.Mode != setupdefaults.UnsetEnrollmentMode {
		p.Agent = setupdefaults.DefaultAgent
	}
	for i, stage := range []struct {
		name string
		dst  *string
	}{{"planning", &p.PlanAgent}, {"implementation", &p.ImplementAgent}} {
		if i >= len(stages) || len(stages[i]) == 0 {
			continue
		}
		value, err := stringValue(stages[i])
		// A stage client is stricter than setup's: `inherit` is not a client, so an
		// unattended runner never reads it as one.
		if err != nil || !setupdefaults.ValidAgent(value) {
			p.Invalid = "invalid local " + stage.name + " agent (expected claude or codex)"
			p.Mode = Off
			return p
		}
		*stage.dst = value
	}
	return p
}

func stringValue(raw json.RawMessage) (string, error) {
	var value *string
	if err := json.Unmarshal(raw, &value); err != nil || value == nil {
		return "", errors.New("expected a string")
	}
	return *value, nil
}

// WorkHold narrows all automatic work. An explicitly selected Codex runner
// has no verified unattended handoff until #1196.
func (p Policy) WorkHold() string {
	switch {
	case p.Invalid != "":
		return p.Invalid
	case p.Mode == Off:
		return "local mode off"
	case p.Agent == setupdefaults.AgentCodex && !p.HasStageAgents():
		return "codex unattended handoff unverified"
	}
	return ""
}

func (p Policy) MergeHold() string {
	if hold := p.WorkHold(); hold != "" {
		return hold
	}
	if p.Mode == PROnly {
		return "local mode: pr-only"
	}
	return ""
}

// Index folds GitHub's case-insensitive repository identities and refuses
// ambiguous duplicate entries in both dispatch and the detached supervisor.
type Index map[string]Policy

func (index Index) Add(repo string, mode, agent json.RawMessage, stages ...json.RawMessage) {
	key := strings.ToLower(repo)
	if _, ok := index[key]; ok {
		index[key] = Policy{Mode: Off, Invalid: "duplicate local repo configuration"}
		return
	}
	index[key] = Parse(mode, agent, stages...)
}

func (index Index) For(repo string) Policy {
	if p, ok := index[strings.ToLower(repo)]; ok {
		return p
	}
	return Policy{Mode: setupdefaults.UnsetEnrollmentMode}
}

// Read returns the selection for a detached supervisor. No config yet is a
// supported legacy profile. A config that cannot be read or parsed leaves this
// repo's mode unknowable (an explicit `off` cannot be ruled out), so it
// suspends new work; the reason names the cause and is re-evaluated on every
// call, so the hold lifts as soon as the config is readable again.
func Read(path, repo string) Policy {
	index, err := Load(path)
	if err != nil {
		return Policy{Mode: Off, Invalid: "local mode config unreadable: " + err.Error()}
	}
	return index.For(repo)
}

// ReadSession returns the trimmed repos[].session enrolled for repo (matched
// case-insensitively, like Load), or "" when there is no enrolled session the
// caller can rely on (#1711). It is lenient on purpose: the detached supervisor
// only uses it to find a tmux session to move to, so anything it cannot say for
// certain is "" and no move happens. An unresolved or unreadable file, a missing
// or malformed dispatch block, a `session` that is absent, blank, null or not a
// string, and a repo listed more than once (which Load also refuses, as
// "duplicate local repo configuration") all give "". Unlike Load it never errors:
// an entry it cannot decode is skipped, and the mode is Read's business.
func ReadSession(path, repo string) string {
	raw, ok := enrolledEntry(path, repo)
	if !ok {
		return ""
	}
	var entry struct{ Session json.RawMessage }
	if err := json.Unmarshal(raw, &entry); err != nil || len(entry.Session) == 0 {
		return ""
	}
	value, err := stringValue(entry.Session)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(value)
}

// ReadDir returns the trimmed repos[].dir enrolled for repo, with the same leniency
// as ReadSession: anything it cannot say for certain is "". A `dir` that is not an
// absolute path is "" too, so the caller never resolves it against its own working
// directory.
func ReadDir(path, repo string) string {
	raw, ok := enrolledEntry(path, repo)
	if !ok {
		return ""
	}
	var entry struct{ Dir json.RawMessage }
	if err := json.Unmarshal(raw, &entry); err != nil || len(entry.Dir) == 0 {
		return ""
	}
	value, err := stringValue(entry.Dir)
	if err != nil {
		return ""
	}
	if dir := strings.TrimSpace(value); filepath.IsAbs(dir) {
		return dir
	}
	return ""
}

// enrolledEntry returns the dispatch.repos[] element enrolled for repo (matched
// case-insensitively), and false when the caller cannot rely on one: an unresolved or
// unreadable file, a missing or malformed dispatch block, no match, or several (which
// Load also refuses). An element it cannot decode is skipped. The caller decodes the
// field it wants from the element, so encoding/json's key matching stays the caller's.
func enrolledEntry(path, repo string) (json.RawMessage, bool) {
	if path == "" {
		return nil, false
	}
	data, err := config.ReadFleet(path)
	if err != nil {
		return nil, false
	}
	var fleet struct {
		Dispatch *struct{ Repos []json.RawMessage }
	}
	if err := json.Unmarshal(data, &fleet); err != nil || fleet.Dispatch == nil {
		return nil, false
	}
	want := strings.TrimSpace(repo)
	var found json.RawMessage
	matches := 0
	for _, raw := range fleet.Dispatch.Repos {
		var entry struct{ Repo string }
		if err := json.Unmarshal(raw, &entry); err != nil || !strings.EqualFold(strings.TrimSpace(entry.Repo), want) {
			continue
		}
		matches++
		found = raw
	}
	return found, matches == 1
}

// Load reads every enrollment once so a dispatch pass can apply the default
// machine restrictions even when the caller supplied an alternate --config.
//
// It is never stricter than the dispatch config loader about content that does
// not concern the repo being asked about: a null or absent dispatch block, a
// null or absent repos list, and null or blank-named entries carry no mode for
// any repo and are skipped, so a repo with no valid explicit entry reads as
// legacy. An error is returned only where the dispatch loader also refuses the
// file (it cannot be read, is not valid JSON, or has a dispatch block or repos
// list of the wrong shape), because an entry that cannot be attributed to a
// repo might be this one's. Every error text is a fixed string: it is recorded
// as a reason and must not echo config content.
func Load(path string) (Index, error) {
	repos, err := enrollments(path)
	if err != nil || repos == nil {
		return nil, err
	}
	index := Index{}
	for _, r := range repos {
		index.Add(r.Repo, r.Mode, r.Agent, r.PlanAgent, r.ImplementAgent)
	}
	return index, nil
}

// enrollment is one dispatch.repos[] element that names a repository. Dir stays
// raw so that only PlaceCheckout judges it.
type enrollment struct {
	Repo                                        string
	Dir, Mode, Agent, PlanAgent, ImplementAgent json.RawMessage
}

// enrollments is the strict decoding Load and PlaceCheckout share: nil when
// there is no file or no repos list, else the entries with a non-blank repo.
func enrollments(path string) ([]enrollment, error) {
	if path == "" {
		return nil, errors.New("unresolved fleet config path")
	}
	data, err := config.ReadFleet(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var fleet struct {
		Dispatch       *json.RawMessage
		WorkflowAgents setupdefaults.WorkflowAgents
	}
	if err := json.Unmarshal(data, &fleet); err != nil {
		return nil, errors.New("the config file is not valid JSON for a fleet config object")
	}
	if fleet.Dispatch == nil {
		return nil, nil
	}
	var dispatch *struct{ Repos json.RawMessage }
	if err := json.Unmarshal(*fleet.Dispatch, &dispatch); err != nil {
		return nil, errors.New("dispatch is not an object")
	}
	if dispatch == nil || len(dispatch.Repos) == 0 {
		return nil, nil
	}
	var repos []enrollment
	if err := json.Unmarshal(dispatch.Repos, &repos); err != nil {
		return nil, errors.New("dispatch.repos is not an array of repository objects")
	}
	for i := range repos {
		fleet.WorkflowAgents.ApplyStages(&repos[i].PlanAgent, &repos[i].ImplementAgent)
	}
	return slices.DeleteFunc(repos, func(r enrollment) bool { return strings.TrimSpace(r.Repo) == "" }), nil
}

// Placement is what the host enrollment says about one checkout (#2112).
type Placement struct {
	// Repo is the repository enrolled at the checkout, as enrolled; "" when the
	// checkout is in no enrolled directory.
	Repo string
	// PathEnrolled says the checkout's cleaned path is itself in an enrolled
	// directory, so Repo is not only what a link at that path points into.
	PathEnrolled bool
	dirs         map[string][]string
}

// DirsOf returns the directories repo (matched ignoring case) is enrolled at,
// none when it is not enrolled.
func (p Placement) DirsOf(repo string) []string {
	return p.dirs[strings.ToLower(strings.TrimSpace(repo))]
}

// PlaceCheckout maps checkout, an absolute directory, to the repository the
// host config at path enrolls there, and records where each repository is
// enrolled. The config is the authority because a sandbox cannot write it.
//
// The checkout's cleaned path and its symlink-resolved path are each matched
// against every enrolled directory, cleaned and resolved. For each form the
// deepest directory wins, unless only resolved paths put it there and a
// different repository's cleaned directory holds the form too. That, and two
// different repositories at one depth or across the two forms, are an error
// naming both, so replacing a checkout's directory with a symlink never moves it
// out of its enrollment.
//
// A sandbox can replace anything inside the directory it is mounted at. An
// enrolled directory's resolved path therefore stops counting when it is an
// ancestor of the directory itself, or does not follow an enrolled directory
// around the recorded path (dropSwappedLinks). An enrollment below the checkout
// never holds it, however its link points. An enrolled directory whose resolved
// path does not count, or cannot be read, still counts by its cleaned path, and
// none of this is an error.
//
// Known gap: the config cannot tell an operator's alias from a swapped link.
// An enrolled directory that lives inside, or is aliased into, a checkout a
// sandbox mounts can be replaced with a link. The link's target then counts
// unless another repository's cleaned directory holds it: a target that is not
// enrolled, or is enrolled only through an alias, is still taken.
//
// A missing file enrolls nothing. Everything else that leaves the answer
// unknown is an error: a file Load refuses, a dir that is neither blank nor an
// absolute path string, and a checkout that cannot be resolved while some
// directory is enrolled.
func PlaceCheckout(path, checkout string) (Placement, error) {
	repos, err := enrollments(path)
	if err != nil {
		return Placement{}, err
	}
	var placed []enrolledDir
	p := Placement{dirs: map[string][]string{}}
	for _, r := range repos {
		if len(r.Dir) == 0 || string(r.Dir) == "null" {
			continue
		}
		value, err := stringValue(r.Dir)
		if err != nil {
			return Placement{}, errors.New("a dispatch.repos dir is not a string")
		}
		dir := strings.TrimSpace(value)
		if dir == "" {
			continue
		}
		if !filepath.IsAbs(dir) {
			return Placement{}, errors.New("a dispatch.repos dir is not an absolute path")
		}
		dir = filepath.Clean(dir)
		repo := strings.TrimSpace(r.Repo)
		key := strings.ToLower(repo)
		p.dirs[key] = append(p.dirs[key], dir)
		// A directory that cannot be resolved keeps only its cleaned path, and so
		// does a link to its own ancestor, which is never another name for it.
		resolved, err := filepath.EvalSymlinks(dir)
		if err != nil || strictlyWithin(resolved, dir) {
			resolved = ""
		}
		placed = append(placed, enrolledDir{repo, dir, resolved})
	}
	if len(placed) == 0 {
		return p, nil
	}
	if !filepath.IsAbs(checkout) {
		return Placement{}, errors.New("the checkout path is not absolute")
	}
	resolved, err := filepath.EvalSymlinks(checkout)
	if err != nil {
		return Placement{}, fmt.Errorf("the checkout path %s cannot be resolved: %w", checkout, err)
	}
	// Recorded paths are judged first, so a resolved path dropped there cannot go
	// on to judge the others.
	placed = dropSwappedLinks(placed, func(e enrolledDir) string { return e.dir })
	placed = dropSwappedLinks(placed, func(e enrolledDir) string { return e.resolved })
	cleaned := filepath.Clean(checkout)
	for _, form := range []string{cleaned, resolved} {
		var found []string // the repositories of the deepest directory holding form
		var named []string // the repositories whose recorded path holds form
		depth, byPath := 0, false
		for _, e := range placed {
			// An enrollment below the checkout does not hold it. Only the recorded
			// path of the checkout rules one out for both forms: a checkout swapped
			// for a link to an ancestor of its enrollment stays enrolled.
			if strictlyWithin(cleaned, e.dir) || strictlyWithin(form, e.dir) {
				continue
			}
			if within(e.dir, form) {
				named = append(named, e.repo)
			}
			for _, dir := range []string{e.dir, e.resolved} {
				// Every directory holding form is a prefix of it: longer is deeper.
				if dir == "" || len(dir) < depth || !within(dir, form) {
					continue
				}
				if len(dir) > depth {
					found, depth, byPath = nil, len(dir), false
				}
				found = append(found, e.repo)
				byPath = byPath || dir == e.dir
			}
		}
		if form == cleaned && len(found) > 0 {
			p.PathEnrolled = true
		}
		// A match known only by where a link leads cannot take form from another
		// repository whose recorded path holds it: the two are ambiguous.
		if !byPath {
			found = append(found, named...)
		}
		for _, repo := range found {
			switch {
			case p.Repo == "":
				p.Repo = repo
			case !strings.EqualFold(p.Repo, repo):
				return Placement{}, fmt.Errorf("the checkout is in the enrolled directories of two repositories, %s and %s; enroll each by its real "+
					"path: run `cenci dispatch enroll --dir \"$(pwd -P)\"` from the repository's real directory", p.Repo, repo)
			}
		}
	}
	return p, nil
}

// enrolledDir is one enrolled directory: its cleaned path, and its
// symlink-resolved path while that counts, else "".
type enrolledDir struct {
	repo, dir, resolved string
}

// dropSwappedLinks returns placed without each resolved path that does not
// follow the enrolled directories around it. base names the path an enrollment
// encloses others by. A directory recorded under it must resolve to the same
// place under that enrollment's resolved path.
func dropSwappedLinks(placed []enrolledDir, base func(enrolledDir) string) []enrolledDir {
	kept := slices.Clone(placed)
	for i, e := range placed {
		for _, outer := range placed {
			// Nesting is decided by the recorded path, never by where it resolves.
			from := base(outer)
			if e.resolved == "" || from == "" || !strictlyWithin(from, e.dir) {
				continue
			}
			rel, err := filepath.Rel(from, e.dir)
			if err != nil || e.resolved != filepath.Join(outer.resolved, rel) {
				kept[i].resolved = ""
			}
		}
	}
	return kept
}

// within reports whether path is dir or lies under it.
func within(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && filepath.IsLocal(rel)
}

// strictlyWithin reports whether path lies under dir.
func strictlyWithin(dir, path string) bool { return path != dir && within(dir, path) }
