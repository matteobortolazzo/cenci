// Package localmode describes the machine-local restrictions on unattended work.
package localmode

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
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
	var fleet struct{ Dispatch *json.RawMessage }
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
	var repos []struct {
		Repo                                   string
		Mode, Agent, PlanAgent, ImplementAgent json.RawMessage
	}
	if err := json.Unmarshal(dispatch.Repos, &repos); err != nil {
		return nil, errors.New("dispatch.repos is not an array of repository objects")
	}
	index := Index{}
	for _, r := range repos {
		if strings.TrimSpace(r.Repo) == "" {
			continue
		}
		index.Add(r.Repo, r.Mode, r.Agent, r.PlanAgent, r.ImplementAgent)
	}
	return index, nil
}
