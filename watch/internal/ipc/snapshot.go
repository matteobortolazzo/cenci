package ipc

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

// Existing pkg/watch and board scanners accept 64 KiB including the newline.
const snapshotJSONLimit = 64*1024 - 1

type snapshotFrame struct {
	line    []byte
	expires time.Time
}

func newSnapshotFrame(s StateSnapshot) (snapshotFrame, error) {
	data, err := marshalSnapshot(s)
	f := snapshotFrame{line: append(data, '\n')}
	if h := s.Herdr; h != nil && !h.Stale {
		// Invalid timestamps also expire immediately.
		at, _ := time.Parse(time.RFC3339, h.RefreshedAt)
		f.expires = at.Add(herdr.StaleAfter)
	}
	return f, err
}

// Check the wall clock at delivery, including a cached or queued line read
// immediately after suspend, before the observer can publish a fresh view.
// Only an expired frame needs decoding. Never mutate the shared cache.
func (f snapshotFrame) currentLine() ([]byte, error) {
	if f.expires.IsZero() || time.Now().Before(f.expires) {
		return f.line, nil
	}
	var s StateSnapshot
	if err := json.Unmarshal(f.line, &s); err != nil {
		return nil, err
	}
	h := s.Herdr
	if h == nil {
		return f.line, nil
	}
	h.Stale, h.Total, h.Attention = true, 0, 0
	for i := range h.Machines {
		m := &h.Machines[i]
		m.Stale, m.Total, m.Attention = true, 0, 0
		for j := range m.Agents {
			a := &m.Agents[j]
			a.Stale, a.Status = true, "unknown"
		}
	}
	data, err := marshalSnapshot(s)
	return append(data, '\n'), err
}

// marshalSnapshot never trims operational state to fit display data. Measure
// the actual escaped JSON and reserve room for full counts before adding any
// rows. If the complete view will not fit, retry once with the truncation
// marker. Never marshal a large fleet in its entirety.
func marshalSnapshot(snap StateSnapshot) ([]byte, error) {
	if snap.Herdr == nil {
		return marshalLocal(snap)
	}
	full := snap.Herdr
	view := *full
	snap.Herdr = &view
	for {
		view.Machines = []watch.HerdrMachine{}
		base, err := json.Marshal(snap)
		if err != nil {
			return nil, err
		}
		if len(base) > snapshotJSONLimit {
			snap.Herdr = nil
			return marshalLocal(snap)
		}
		complete, err := fitMachines(&view, full.Machines, snapshotJSONLimit-len(base))
		if err != nil {
			return nil, err
		}
		if complete || view.Truncated {
			return json.Marshal(snap)
		}
		view.Truncated = true
	}
}

// The daemon keeps each root immediately before its helpers. If truncation
// hides an alert, leave the strongest one on the root so a matching local
// hook cannot count the same terminal twice.
func terminalAlert(rows []watch.HerdrAgent) string {
	status := rows[0].Status
	if rows[0].Stale || status == "failed" {
		return status
	}
	for _, a := range rows[1:] {
		if !a.Helper || a.Terminal != rows[0].Terminal {
			break
		}
		if a.Stale {
			continue
		}
		switch a.Status {
		case "failed":
			return "failed"
		case "blocked":
			status = "blocked"
		}
	}
	return status
}

// Keep the first agent of each machine, then fill round-robin in the daemon's
// priority order so a busy machine cannot crowd out every other machine.
func fitMachines(view *watch.HerdrView, machines []watch.HerdrMachine, budget int) (bool, error) {
	fits := func(index int, row any) (bool, error) {
		data, err := json.Marshal(row)
		if err != nil {
			return false, err
		}
		cost := len(data)
		if index > 0 {
			cost++ // comma between array elements
		}
		if cost > budget {
			return false, nil
		}
		budget -= cost
		return true, nil
	}
	complete := true
	roots := make([]int, len(machines))
	for n := 0; ; n++ {
		added := false
		for i, m := range machines {
			if n == 0 {
				header := m
				header.Agents = []watch.HerdrAgent{}
				if ok, err := fits(i, header); err != nil || !ok {
					return false, err
				}
				view.Machines = append(view.Machines, header)
			}
			kept := &view.Machines[i]
			if n >= len(m.Agents) || n != len(kept.Agents) {
				continue
			}
			row := m.Agents[n]
			if view.Truncated && !row.Helper {
				roots[i] = n
				row.Status = terminalAlert(m.Agents[n:])
			}
			// If the alerting helper fits, restore the original root. Charge
			// its status on the helper instead: the two JSON lengths add up
			// exactly, including when "idle" was promoted to "blocked".
			cost := row
			r := roots[i]
			restore := view.Truncated && row.Helper && !row.Stale && n > r && !kept.Agents[r].Helper &&
				kept.Agents[r].Terminal == row.Terminal && kept.Agents[r].Status == row.Status
			if restore {
				cost.Status = m.Agents[r].Status
			}
			if ok, err := fits(n, cost); err != nil || !ok {
				if err != nil || !view.Truncated {
					return false, err
				}
				complete = false
				continue // a smaller row on another machine may still fit
			}
			if view.Truncated {
				if restore {
					kept.Agents[r] = m.Agents[r]
				}
				kept.Agents = append(kept.Agents, row)
			} else {
				kept.Agents = m.Agents[:n+1]
			}
			added = true
		}
		if !added {
			return complete, nil
		}
	}
}

// A full legacy line can leave no room even for hook correlation hints. It gives
// way in stages: the hints, then what describes an owned run, then the owned
// entries. Summary still counts a dropped entry, and the owned marker never
// leaves without its entry, which would then take a worker slot.
func marshalLocal(snap StateSnapshot) ([]byte, error) {
	data, err := json.Marshal(snap)
	if err != nil || len(data) <= snapshotJSONLimit {
		return data, err
	}
	snap.Windows = slices.Clone(snap.Windows)
	for i := range snap.Windows {
		snap.Windows[i].HerdrTerminal = ""
	}
	if data, err = json.Marshal(snap); err != nil || len(data) <= snapshotJSONLimit {
		return data, err
	}
	for i := range snap.Windows {
		w := &snap.Windows[i]
		w.OwnedStatus, w.Workflow, w.Model, w.RepoKey = "", "", "", ""
	}
	if data, err = json.Marshal(snap); err != nil || len(data) <= snapshotJSONLimit {
		return data, err
	}
	snap.Windows = slices.DeleteFunc(snap.Windows, watch.WindowState.IsOwnedRun)
	return json.Marshal(snap)
}
