package fleet

import (
	"errors"
	"path/filepath"
	"strings"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/setupdefaults"
)

// LoadWorkers only reads the controller's registry. A repository cannot
// enroll itself or choose a peer for an operator's launch.
func LoadWorkers(dir string) ([]Worker, error) {
	if !filepath.IsAbs(dir) {
		return nil, errors.New("cannot locate the host fleet.json")
	}
	data, exists, err := capacity.NewStore(dir).ReadLedgerFile("fleet.json")
	if err != nil || !exists {
		return nil, errors.New("cannot read trusted fleet.json. Run cenci fleet machines and configure an owner-controlled registry")
	}
	var cfg struct {
		Workers []Worker `json:"workers"`
	}
	if Decode(data, &cfg) != nil || len(cfg.Workers) < 1 || len(cfg.Workers) > 32 {
		return nil, errors.New("fleet.json must register 1 to 32 workers")
	}
	names, ids := make(map[string]bool), make(map[string]bool)
	for i, w := range cfg.Workers {
		if !ValidName(w.Name) || !validID(w.ID) || names[w.Name] || ids[w.ID] {
			return nil, errors.New("fleet.json requires unique Herdr machine names and Core IDs")
		}
		names[w.Name], ids[w.ID] = true, true
		if w.Slots < 1 || w.Slots > 1024 || len(w.Repos) == 0 || len(w.Agents) == 0 {
			return nil, errors.New("each fleet worker needs 1 to 1024 slots, agents and repositories")
		}
		agents := make(map[string]bool)
		for _, agent := range w.Agents {
			if agents[agent] || !setupdefaults.ValidAgent(agent) {
				return nil, errors.New("fleet worker agents must be distinct and supported (claude or codex)")
			}
			agents[agent] = true
		}
		repos := make(map[string]string)
		slugs := make(map[string]bool)
		for repo, path := range w.Repos {
			key := strings.ToLower(repo)
			if !ValidRepo(key) || !validDir(path) || repos[key] != "" {
				return nil, errors.New("invalid fleet repo, use owner/name and an absolute checkout path")
			}
			// A worker's sandbox containers and volumes are named by
			// checkout basename, independently of the GitHub owner.
			slug := sandbox.Slugify(filepath.Base(path))
			if slugs[slug] {
				return nil, errors.New("fleet checkouts on the same worker must have distinct sandbox names, rename a checkout directory")
			}
			slugs[slug] = true
			repos[key] = path
		}
		cfg.Workers[i].Repos = repos
	}
	return cfg.Workers, nil
}
