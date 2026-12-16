package fleet

import (
	"errors"
	"fmt"
)

// Used counts each launch once, including reservations that may still be in
// flight or absent from an inventory taken before the controller lock.
func (c Candidate) Used(assignments []Assignment) int {
	ids := make(map[string]bool, len(c.Busy))
	for _, id := range c.Busy {
		ids[id] = true
	}
	for _, a := range assignments {
		if a.ID == c.Worker.ID && a.State != Idle {
			ids[a.LaunchID] = true
		}
	}
	return len(ids) + c.Other
}

// place picks the most free slots, breaking ties by alias. An idle ticket
// keeps its original checkout, even across a change of agent or workflow.
func place(job Job, on string, candidates []Candidate, pin Assignment, assignments []Assignment) (Worker, error) {
	var best Worker
	most := 0
	eligible := false
	for _, c := range candidates {
		w := c.Worker
		if !w.Supports(job) || (on != "" && on != w.Name) {
			continue
		}
		if pin.ID != "" && (w.ID != pin.ID || w.Name != pin.Worker || w.Repos[job.Repo] != pin.Dir) {
			continue
		}
		eligible = true
		free := w.Slots - c.Used(assignments)
		if free > most || (free == most && free > 0 && w.Name < best.Name) {
			best, most = w, free
		}
	}
	if most > 0 {
		return best, nil
	}
	if eligible {
		return Worker{}, errors.New("no capacity on eligible fleet workers")
	}
	if pin.ID != "" {
		return Worker{}, fmt.Errorf("ticket is pinned to %s and its original checkout is unavailable or incompatible", pin.Worker)
	}
	return Worker{}, errors.New("no available fleet worker supports this repository and agent")
}
