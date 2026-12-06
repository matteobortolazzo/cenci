// Package localmode describes the machine-local restrictions on unattended work.
package localmode

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/config"
	"strings"
)

const (
	Legacy            = "legacy"
	Off               = "off"
	PROnly            = "pr-only"
	EligibleAutomerge = "eligible-automerge"
)

type Policy struct {
	Mode    string
	Agent   string
	Invalid string
}

// Parse preserves the permissive legacy behavior only for an absent field. A
// present null, empty string, or unrecognized value cannot grant permission.
func Parse(mode, agent json.RawMessage) Policy {
	p := Policy{Mode: Legacy}
	if len(mode) > 0 {
		value, err := stringValue(mode)
		switch {
		case err != nil:
			return Policy{Mode: Off, Invalid: "invalid local mode (expected a string)"}
		case value == Off || value == PROnly || value == EligibleAutomerge:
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
		case value == "claude" || value == "codex":
			p.Agent = value
		default:
			return Policy{Mode: Off, Invalid: fmt.Sprintf("invalid local agent %q", value)}
		}
	} else if p.Mode != Legacy {
		p.Agent = "claude"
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
	case p.Agent == "codex":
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

func (index Index) Add(repo string, mode, agent json.RawMessage) {
	key := strings.ToLower(repo)
	if _, ok := index[key]; ok {
		index[key] = Policy{Mode: Off, Invalid: "duplicate local repo configuration"}
		return
	}
	index[key] = Parse(mode, agent)
}

func (index Index) For(repo string) Policy {
	if p, ok := index[strings.ToLower(repo)]; ok {
		return p
	}
	return Policy{Mode: Legacy}
}

// Read returns the selection for a detached supervisor. No config yet is a
// supported legacy profile; an unreadable config suspends new work.
func Read(path, repo string) Policy {
	index, err := Load(path)
	if err != nil {
		return Policy{Mode: Off, Invalid: "local mode config unreadable"}
	}
	return index.For(repo)
}

// Load reads every enrollment once so a dispatch pass can apply the default
// machine restrictions even when the caller supplied an alternate --config.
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
	// Distinguish an absent dispatch block or repos key (legacy) from an
	// explicit null or malformed structure (unknown permissions).
	var fleet *struct{ Dispatch json.RawMessage }
	if err := json.Unmarshal(data, &fleet); err != nil || fleet == nil {
		return nil, errors.New("expected a fleet config object")
	}
	if len(fleet.Dispatch) == 0 {
		return nil, nil
	}
	var dispatch *struct{ Repos json.RawMessage }
	if err := json.Unmarshal(fleet.Dispatch, &dispatch); err != nil || dispatch == nil {
		return nil, errors.New("expected a dispatch object")
	}
	if len(dispatch.Repos) == 0 {
		return nil, nil
	}
	var repos []struct {
		Repo        string
		Mode, Agent json.RawMessage
	}
	if err := json.Unmarshal(dispatch.Repos, &repos); err != nil || repos == nil {
		return nil, errors.New("expected dispatch.repos array")
	}
	index := Index{}
	for _, r := range repos {
		if strings.TrimSpace(r.Repo) == "" {
			return nil, errors.New("expected an enrolled repository name")
		}
		index.Add(r.Repo, r.Mode, r.Agent)
	}
	return index, nil
}
