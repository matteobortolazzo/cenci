package daemon

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

// projectHerdr is a display-only join. A terminal without a machine record
// waits for machine.list instead of falling back to the local machine. This
// matters both on a newly added link and when a peer is being forgotten.
func projectHerdr(v herdr.Observation) *watch.HerdrView {
	h := &watch.HerdrView{Stale: v.Stale, Machines: make([]watch.HerdrMachine, 0, len(v.Machines))}
	if !v.Updated.IsZero() {
		h.RefreshedAt = v.Updated.UTC().Format(time.RFC3339)
	}
	groups := make(map[string][]herdr.ObservedTerminal)
	for addr, t := range v.Terminals {
		name, _, remote := strings.Cut(addr, "/")
		if !remote {
			name = ""
		}
		if t.State != "finished" {
			groups[name] = append(groups[name], t)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(v.Machines)) {
		link := v.Machines[name]
		m := watch.HerdrMachine{
			Name: cmp.Or(name, "local"), Local: name == "", State: link.State,
			Stale: v.Stale || link.State != "connected", Agents: []watch.HerdrAgent{},
		}
		alert := make(map[string]bool)
		for _, t := range groups[name] {
			start := len(m.Agents)
			m.Agents = appendProgram(m.Agents, link.ID, t, m.Stale)
			if start == len(m.Agents) || m.Agents[start].Stale {
				continue
			}
			m.Total++
			for _, a := range m.Agents[start:] {
				if a.Status == "blocked" || a.Status == "failed" {
					m.Attention++
					alert[t.Address] = true
					break
				}
			}
		}
		// Keep attention groups first even if a large view is wire-limited.
		// Show the root before its helpers, then the blocked helpers first.
		slices.SortFunc(m.Agents, func(a, b watch.HerdrAgent) int {
			switch {
			case alert[a.Terminal] != alert[b.Terminal]:
				if alert[a.Terminal] {
					return -1
				}
				return 1
			case a.Terminal != b.Terminal:
				return cmp.Compare(a.Terminal, b.Terminal)
			case a.Helper != b.Helper:
				if a.Helper {
					return 1
				}
				return -1
			case a.Status != b.Status:
				return cmp.Compare(helperPriority(a.Status), helperPriority(b.Status))
			default:
				return cmp.Compare(a.ID, b.ID)
			}
		})
		h.Total += m.Total
		h.Attention += m.Attention
		h.Machines = append(h.Machines, m)
	}
	return h
}

func helperPriority(status string) int {
	switch status {
	case "blocked":
		return 0
	case "failed":
		return 1
	case "working":
		return 2
	case "idle":
		return 3
	case "done":
		return 4
	default:
		return 5
	}
}

// terminalApp is the client of a terminal: the one the report names, else the one
// in its foreground, else the one it was started as; "" when nothing says.
func terminalApp(t herdr.ObservedTerminal, r *herdr.Report) string {
	var reported, foreground string
	if r != nil {
		reported = r.App
	}
	if t.Foreground != nil {
		foreground = t.Foreground.Name
	}
	return cmp.Or(reported, foreground, t.Template, t.Labels.Agent)
}

func appendProgram(rows []watch.HerdrAgent, machine string, t herdr.ObservedTerminal, offline bool) []watch.HerdrAgent {
	var foreground string
	var pid uint32
	if t.Foreground != nil {
		foreground = t.Foreground.Name
		// The initial report can precede Core's first foreground sample.
		// The terminal PID is already in the key. Only a distinct process
		// in that terminal needs an additional identity component.
		if t.Foreground.PID != t.PID {
			pid = t.Foreground.PID
		}
	}
	stale := offline || t.State != "live"
	add := func(r herdr.Report, record string) {
		agent := cmp.Or(terminalApp(t, &r), "agent")
		name := cmp.Or(t.Labels.Cenci, t.Name, agent)
		if record != "" {
			name = agent
		}
		status := cmp.Or(r.State, "unknown")
		if stale {
			status = "unknown"
		}
		// Keep identity across turns, replace it on machine, terminal or
		// process reuse. Neither private Core IDs nor helper keys leave here.
		key := fmt.Sprintf("%s/%s/%d/%d/%d/%s", machine, t.Address, t.CreatedMS, t.PID, pid, record)
		sum := sha256.Sum256([]byte(key))
		rows = append(rows, watch.HerdrAgent{
			ID: hex.EncodeToString(sum[:16]), Terminal: t.Address, Agent: agent,
			Name: name, RepoKey: t.Labels.Repo, Status: status, Helper: record != "", Stale: stale,
		})
	}
	// A past report or a display label alone cannot turn a shell into a
	// current agent. A lost reporter can still provide a stale locator.
	if t.Status != nil {
		add(*t.Status, "")
	} else if foreground != "" || t.Template != "" || t.State == "lost" && t.Reported {
		add(herdr.Report{}, "")
	}
	for key, r := range t.Records {
		add(r, key)
	}
	return rows
}
