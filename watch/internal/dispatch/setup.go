package dispatch

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
)

// SetupChoices contains only machine-local selections. Fleet switches
// (Loop, PlanRefined, Automerge) can only be turned on here, after the caller
// has checked that no other enrolled repo would be affected; a false switch is
// left exactly as the config has it.
type SetupChoices struct {
	Identity                              RepoIdentity
	Mode, Agent, Session                  string
	PlanAgent, ImplementAgent             string
	StagesOnly                            bool
	Capacity                              int
	Decline, Loop, PlanRefined, Automerge bool
}

// SetupPlan binds confirmation to the config that was previewed.
type SetupPlan struct {
	Changes      []string
	offerChanged bool
	// FleetChange is true if this preview enables a machine-wide switch.
	FleetChange bool
	path        string
	before      []byte
	top         map[string]json.RawMessage
}

func objectField(data map[string]json.RawMessage, key string) (map[string]json.RawMessage, error) {
	obj := map[string]json.RawMessage{}
	if raw, ok := data[key]; ok {
		if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
			return nil, fmt.Errorf("%s must be an object", key)
		}
	}
	return obj, nil
}

// offerKey preserves historical spelling, and refuses ambiguous case aliases.
func offerKey(offers map[string]json.RawMessage, repo string) (string, error) {
	var found string
	for key := range offers {
		if !strings.EqualFold(key, repo) {
			continue
		}
		if found != "" {
			return "", errors.New("offer record unreadable: duplicate repository")
		}
		found = key
	}
	if found != "" {
		return found, nil
	}
	return strings.ToLower(repo), nil
}

func readOffer(top map[string]json.RawMessage, repo string) (string, error) {
	offers, err := objectField(top, "onboarding")
	if err != nil {
		return "", err
	}
	key, err := offerKey(offers, repo)
	if err != nil {
		return "", err
	}
	raw, ok := offers[key]
	if !ok {
		return "", nil
	}
	var v string
	if err := json.Unmarshal(raw, &v); err != nil || v != "declined" && v != "configured" {
		return "", errors.New("offer record unreadable")
	}
	return v, nil
}

// Onboarding returns the last explicit decision for this repo on this host.
func Onboarding(path, repo string) (string, error) {
	path, err := resolveConfigPath(path)
	if err != nil {
		return "", err
	}
	top, err := readRawConfig(path)
	if err != nil {
		return "", err
	}
	return readOffer(top, repo)
}

// PreviewSetup builds the complete transaction without changing the config,
// enrolling a repo or marking the offer seen. String, integer and boolean
// values are also the exact JSON literals printed in the preview.
func PreviewSetup(path string, opts SetupChoices) (*SetupPlan, error) {
	path, err := resolveConfigPath(path)
	if err != nil {
		return nil, err
	}
	top, before, err := editRawConfig(path)
	if err != nil {
		return nil, fmt.Errorf("config unreadable: %w", err)
	}
	plan := &SetupPlan{path: path, before: before, top: top}
	offers, err := objectField(top, "onboarding")
	if err != nil {
		return nil, fmt.Errorf("offer record unreadable: %w; repair the onboarding object in the host config", err)
	}
	history := "declined"
	if !opts.Decline {
		if err := plan.setRepo(opts); err != nil {
			return nil, err
		}
		if opts.StagesOnly {
			return plan, nil
		}
		history = "configured"
	}
	_, recordErr := readOffer(top, opts.Identity.Repo)
	beforeOffer := len(plan.Changes)
	key, err := offerKey(offers, opts.Identity.Repo)
	if err != nil {
		return nil, err
	}
	plan.set(offers, "onboarding.", key, history)
	plan.offerChanged = len(plan.Changes) != beforeOffer
	if recordErr != nil {
		plan.Changes[len(plan.Changes)-1] += " (replace unreadable offer record)"
	}
	top["onboarding"], _ = json.Marshal(offers)
	return plan, nil
}

func (p *SetupPlan) set(block map[string]json.RawMessage, prefix, key string, v any) {
	raw, _ := json.Marshal(v) // callers supply only scalar strings, ints and bools
	if bytes.Equal(bytes.TrimSpace(block[key]), raw) {
		return
	}
	block[key] = raw
	if prefix == "automerge." || (prefix == "dispatch." && (key == "planRefined" || key == "loopEnabled")) {
		p.FleetChange = true
	}
	p.Changes = append(p.Changes, fmt.Sprintf("%s%s = %s", prefix, key, raw))
}

func (p *SetupPlan) setRepo(opts SetupChoices) error {
	dispatchRaw, err := objectField(p.top, "dispatch")
	if err != nil {
		return err
	}
	repos, err := rawRepos(dispatchRaw)
	if err != nil {
		return err
	}
	index, entry, err := setupEntry(repos, opts.Identity.Repo)
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if index == -1 {
		if opts.StagesOnly {
			return errors.New("repo not enrolled; provide --mode and --capacity to enroll")
		}
		index = len(repos)
		repos = append(repos, raw)
	}
	prefix := "dispatch.repos[" + opts.Identity.Repo + "]."
	if entry["repo"] == nil {
		p.set(entry, prefix, "repo", opts.Identity.Repo)
	}
	if !opts.StagesOnly {
		p.set(entry, prefix, "dir", opts.Identity.Dir)
		p.set(entry, prefix, "session", opts.Session)
		p.set(entry, prefix, "mode", opts.Mode)
		if opts.Agent != "" {
			p.set(entry, prefix, "agent", opts.Agent)
		}
		p.set(entry, prefix, "concurrencyCap", opts.Capacity)
	}
	for _, field := range []struct{ key, value string }{
		{"planAgent", opts.PlanAgent}, {"implementAgent", opts.ImplementAgent},
	} {
		switch field.value {
		case "":
		case "claude", "codex":
			p.set(entry, prefix, field.key, field.value)
		case "inherit":
			if _, ok := entry[field.key]; ok {
				delete(entry, field.key)
				p.Changes = append(p.Changes, prefix+field.key+" removed (inherit)")
			}
		default:
			return fmt.Errorf("invalid %s", field.key)
		}
	}
	if len(p.Changes) != 0 {
		repos[index], _ = json.Marshal(entry)
	}
	if !opts.StagesOnly && opts.Mode != "off" {
		if opts.Loop {
			p.set(dispatchRaw, "dispatch.", "loopEnabled", true)
			if _, ok := dispatchRaw["daemonInterval"]; !ok {
				p.set(dispatchRaw, "dispatch.", "daemonInterval", "5m")
			}
		}
		if opts.PlanRefined {
			p.set(dispatchRaw, "dispatch.", "planRefined", true)
		}
		if opts.Automerge && opts.Mode == "eligible-automerge" {
			merge, err := objectField(p.top, "automerge")
			if err != nil {
				return err
			}
			p.set(merge, "automerge.", "enabled", true)
			p.top["automerge"], _ = json.Marshal(merge)
		}
	}
	return storeRepos(dispatchRaw, repos, p.top)
}

// Apply publishes enrollment, mode, switch changes and onboarding together.
// A failed write cannot leave a newly enrolled repo briefly in legacy mode.
func (p *SetupPlan) Apply() error {
	return commitConfig(p.path, p.top, p.before, len(p.Changes) != 0)
}

// SplitOffer defers marking first-time onboarding complete until startup
// succeeds. Enrollment, mode, capacity and permission changes still commit
// atomically, so a newly enrolled repo is never visible in legacy mode.
func (p *SetupPlan) SplitOffer() (*SetupPlan, *SetupPlan, error) {
	if !p.offerChanged {
		return p, nil, nil
	}
	base := map[string]json.RawMessage{}
	if err := json.Unmarshal(p.before, &base); err != nil {
		return nil, nil, err
	}
	first := *p
	first.top = maps.Clone(p.top)
	if old, ok := base["onboarding"]; ok {
		first.top["onboarding"] = old
	} else {
		delete(first.top, "onboarding")
	}
	first.Changes = p.Changes[:len(p.Changes)-1]
	second := *p
	second.Changes = p.Changes[len(p.Changes)-1:]
	var err error
	if len(first.Changes) != 0 {
		second.before, err = json.Marshal(first.top)
	}
	return &first, &second, err
}

// RevokeOnly persists only an existing repo's off mode when a running older
// process cannot enforce the choices. In particular it cannot enroll, repair
// a missing session, increase its capacity, or change a fleet switch.
func (p *SetupPlan) RevokeOnly(repo string) error {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(p.before, &top); err != nil {
		return err
	}
	d, err := objectField(top, "dispatch")
	if err != nil {
		return err
	}
	repos, err := rawRepos(d)
	if err != nil {
		return err
	}
	index, entry, err := setupEntry(repos, repo)
	if err != nil {
		return err
	}
	if index == -1 {
		return fmt.Errorf("cannot revoke mode for unenrolled repo %s", repo)
	}
	changed := string(entry["mode"]) != `"off"`
	entry["mode"] = json.RawMessage(`"off"`)
	repos[index], _ = json.Marshal(entry)
	if err := storeRepos(d, repos, top); err != nil {
		return err
	}
	return commitConfig(p.path, top, p.before, changed)
}

// Decode only the selected object. Other enrollments retain their original
// field order and scalar spellings in the raw repos array.
func setupEntry(repos []json.RawMessage, repo string) (int, map[string]json.RawMessage, error) {
	index := -1
	entry := map[string]json.RawMessage{}
	for i, raw := range repos {
		var r struct {
			Repo string `json:"repo"`
		}
		if err := json.Unmarshal(raw, &r); err != nil || r.Repo == "" {
			return -1, nil, errors.New("invalid dispatch.repos entry")
		}
		if !strings.EqualFold(r.Repo, repo) {
			continue
		}
		if index != -1 {
			return -1, nil, fmt.Errorf("duplicate enrollment for %s", repo)
		}
		index = i
		if err := json.Unmarshal(raw, &entry); err != nil {
			return -1, nil, err
		}
	}
	return index, entry, nil
}

// SameConfig checks that the inputs of a preview stayed stable across probes.
func (p *SetupPlan) SameConfig(other *SetupPlan) bool { return bytes.Equal(p.before, other.before) }

var setupSlug = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*/[a-zA-Z0-9_][a-zA-Z0-9_.-]*$`)

// SetupIdentity accepts only a GitHub origin, including when gh is signed out.
// Never print the remote URL: it may contain embedded credentials.
func SetupIdentity(dir string) (RepoIdentity, error) {
	invalid := errors.New("not a GitHub checkout")
	root, _, err := execGitSeparate(dir, "rev-parse", "--show-toplevel")
	if err != nil || !filepath.IsAbs(root) {
		return RepoIdentity{}, invalid
	}
	// When git-dir and common-dir coincide, --show-toplevel already names the
	// primary checkout, even with git init --separate-git-dir. In a linked
	// tree the first worktree record identifies the primary checkout. Validate
	// it as an actual checkout before enrolling it as the durable runner root.
	dirs, _, err := execGitSeparate(root, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir")
	gitDir, commonDir, ok := strings.Cut(dirs, "\n")
	if err != nil || !ok {
		return RepoIdentity{}, invalid
	}
	if gitDir != commonDir {
		list, _, err := execGitSeparateRaw(root, "worktree", "list", "--porcelain", "-z")
		first, _, ok := strings.Cut(list, "\x00")
		primary, found := strings.CutPrefix(first, "worktree ")
		if err != nil || !ok || !found || !filepath.IsAbs(primary) {
			return RepoIdentity{}, invalid
		}
		top, _, err := execGitSeparate(primary, "rev-parse", "--show-toplevel")
		if err != nil || !filepath.IsAbs(top) {
			return RepoIdentity{}, errors.New("primary checkout could not be resolved; rerun from the primary checkout")
		}
		root = top
	}
	raw, _, err := execGitSeparate(root, "remote", "get-url", "origin")
	if err != nil {
		return RepoIdentity{}, invalid
	}
	var host, path string
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "https" && u.Scheme != "ssh" && u.Scheme != "http") || u.RawQuery != "" || u.Fragment != "" {
			return RepoIdentity{}, invalid
		}
		host, path = u.Hostname(), strings.TrimPrefix(u.Path, "/")
	} else {
		authority, rest, ok := strings.Cut(raw, ":")
		if !ok {
			return RepoIdentity{}, invalid
		}
		_, hostname, ok := strings.Cut(authority, "@")
		if !ok {
			hostname = authority
		}
		host, path = hostname, rest
	}
	slug := strings.TrimSuffix(strings.TrimSuffix(path, "/"), ".git")
	if !strings.EqualFold(host, "github.com") || !setupSlug.MatchString(slug) {
		return RepoIdentity{}, invalid
	}
	return RepoIdentity{Repo: slug, Dir: root}, nil
}
