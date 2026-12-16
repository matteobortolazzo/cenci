// Package fleet places operator-requested, numbered workflows on Herdr peers.
// The controller owns assignments. Only the worker can verify its processes.
package fleet

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/setupdefaults"
)

const (
	Pending = "pending"
	Active  = "active"
	Idle    = "idle"
)

type Job struct {
	Repo     string `json:"repo"`
	Ticket   int    `json:"ticket"`
	Workflow string `json:"workflow"`
	Agent    string `json:"agent"`
}

type Worker struct {
	Name   string            `json:"name"`
	ID     string            `json:"id"`
	Slots  int               `json:"slots"`
	Agents []string          `json:"agents"`
	Repos  map[string]string `json:"repos"`
}

// Candidate combines the configured worker with a fresh inventory. Busy
// contains tracked launches. Other accounts for dispatch and repair slots.
type Candidate struct {
	Worker Worker
	Busy   []string
	Other  int
}

// Assignment remains pinned to the same checkout between workflow stages.
type Assignment struct {
	Job
	Worker   string `json:"worker"`
	ID       string `json:"id"`
	Dir      string `json:"dir"`
	LaunchID string `json:"launchId"`
	State    string `json:"state"`
	Address  string `json:"address,omitempty"`
}

// Request carries no command, environment, credentials, or shell fragment.
// Herdr sets the worker's cwd separately, before starting cenci.
type Request struct {
	Version int    `json:"version"`
	Action  string `json:"action"`
	ID      string `json:"id"`
	Job
	LaunchID string `json:"launchId,omitempty"`
}

type Report struct {
	Version  int      `json:"version"`
	ID       string   `json:"id"`
	LaunchID string   `json:"launchId,omitempty"`
	State    string   `json:"state"`
	Reason   string   `json:"reason,omitempty"`
	Address  string   `json:"address,omitempty"`
	Limit    int      `json:"limit,omitempty"`
	Busy     []string `json:"busy"`
	Other    int      `json:"other"`
}

var repoPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,38}/[a-z0-9._-]{1,100}$`)

func ValidRepo(s string) bool {
	return repoPattern.MatchString(s) && !strings.HasSuffix(s, "/.") && !strings.HasSuffix(s, "/..")
}

func ValidName(s string) bool {
	return s != "local" && herdr.ValidLocator(s, false, s+"/t1")
}

func validDir(s string) bool {
	return len(s) <= 4096 && filepath.IsAbs(s) && filepath.Clean(s) == s && s != "/" &&
		utf8.ValidString(s) && strings.IndexFunc(s, unicode.IsControl) < 0
}

func validID(s string) bool { return sandbox.ValidLaunchID(s) }

func (j Job) Valid() bool {
	return ValidRepo(j.Repo) && j.Ticket > 0 && int64(j.Ticket) < 10_000_000_000_000 &&
		(j.Workflow == "refine" || j.Workflow == "implement") &&
		setupdefaults.ValidAgent(j.Agent)
}

func (w Worker) Supports(j Job) bool {
	return w.Repos[j.Repo] != "" && slices.Contains(w.Agents, j.Agent)
}

func (r Request) Valid() bool {
	if r.Action == "probe" && r.Job == (Job{Repo: r.Repo}) {
		return r.Version == 1 && validID(r.ID) && ValidRepo(r.Repo) && r.LaunchID == ""
	}
	return r.Version == 1 && validID(r.ID) && r.Job.Valid() &&
		(r.Action == "probe" && r.LaunchID == "" ||
			(r.Action == "launch" || r.Action == "inspect") && validID(r.LaunchID))
}

func (r Report) Valid(req Request) bool {
	if !req.Valid() || r.Version != req.Version || r.ID != req.ID || r.LaunchID != req.LaunchID {
		return false
	}
	if r.Reason != "" && (r.State != "refused" || !slices.Contains([]string{
		"identity", "checkout", "dispatch", "tracked", "template", "full", "runtime",
	}, r.Reason)) {
		return false
	}
	if req.Action == "probe" && r.State == "ready" {
		if r.Limit < 0 || r.Limit > 1<<20 || r.Other < 0 || r.Other > 1<<20 ||
			r.Address != "" || r.Busy == nil || len(r.Busy) > 1024 {
			return false
		}
		seen := make(map[string]bool)
		for _, id := range r.Busy {
			if !validID(id) || seen[id] {
				return false
			}
			seen[id] = true
		}
		return true
	}
	if r.Limit != 0 || r.Other != 0 || len(r.Busy) != 0 {
		return false
	}
	if r.State == Active {
		return req.Action != "probe" && herdr.ValidLocator("local", true, r.Address)
	}
	return r.Address == "" && (r.State == "unknown" ||
		r.State == "refused" && r.Reason != "" && req.Action != "inspect" ||
		r.State == Idle && req.Action == "inspect" ||
		r.State == Pending && req.Action != "probe")
}
