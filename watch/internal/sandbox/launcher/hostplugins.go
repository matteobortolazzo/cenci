package launcher

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/pelletier/go-toml/v2"
)

// Host plugin resolution (#1841, 1/3 of #1519). The resolver reads the host
// client's own plugin registry read-only, applies the repository-independent
// opt-in policy (selected identities plus allowed marketplace sources) and
// returns the sanitized payload the in-container helper consumes (#1842) with a
// fixed-code result per identity that did not enter it. Nothing here is wired
// into a launch yet: the "plugins" refusal in hostprofile.go stays until #1843.
//
// Three rules hold throughout. Nothing the host registry or the policy holds
// reaches an error, a result or the payload except the fixed codes below and the
// validated identity, marketplace, source and pin (no install path, project path,
// credential or unrelated config value). Every read goes through
// checkHostProfilePath and validatePersonalFile, so a registry that is missing,
// malformed, writable by others or reached through a link fails closed. Nothing
// is ever written.

// Result states, a closed set (watch/docs/go-gotchas.md).
const (
	hostPluginStateMissing     = "missing"
	hostPluginStateUnsupported = "unsupported"
	hostPluginStateRejected    = "rejected"
)

// Result reasons, a closed set. A reason is never raw text.
const (
	hostPluginReasonNotInstalled             = "not-installed"
	hostPluginReasonFirstParty               = "first-party"
	hostPluginReasonSourceNotAllowed         = "source-not-allowed"
	hostPluginReasonDisallowedSource         = "disallowed-source"
	hostPluginReasonUnsupportedSource        = "unsupported-source"
	hostPluginReasonNoPin                    = "no-pin"
	hostPluginReasonAmbiguousInstall         = "ambiguous-install"
	hostPluginReasonRegistryUnavailable      = "registry-unavailable"
	hostPluginReasonInvalidIdentity          = "invalid-identity"
	hostPluginReasonMarketplaceNotRegistered = "marketplace-not-registered"
)

// Inventory states, a closed set. hostPluginInventoryNotRead means the resolver
// had nothing to read: an agent that does not inherit host plugins, or no
// selected identity.
const (
	hostPluginInventoryOK          = "ok"
	hostPluginInventoryUnsupported = "unsupported"
	hostPluginInventoryNotRead     = "not-read"
)

const (
	hostPluginSchema = 1
	// hostPluginFileLimit caps every registry file read, as resolvePreferences does.
	hostPluginFileLimit = 4 << 20
	// hostPluginCacheListLimit bounds how many entries one Codex cache directory
	// listing may hold before the listing is refused.
	hostPluginCacheListLimit = 256
	// hostPluginClaudeRegistryVersion is the installed_plugins.json layout read.
	hostPluginClaudeRegistryVersion = 2
)

var (
	// An identity half: no separator, no traversal, no leading dash or dot.
	hostPluginIdentityHalf = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	hostPluginSegment      = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	hostPluginHostname     = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$`)
	hostPluginCommit       = regexp.MustCompile(`^[0-9a-f]{40}$`)
	// A dotted numeric version of 2-4 components with an optional suffix.
	hostPluginExactVersion = regexp.MustCompile(`^[0-9]+(\.[0-9]+){1,3}([-+][0-9A-Za-z.-]+)?$`)
)

// hostPluginPolicy is the decoded "plugins" object of a host profile.
type hostPluginPolicy struct {
	Selected       []string
	AllowedSources []string
}

// hostPluginPin holds the two pin fields of a payload entry. Exactly one is
// non-empty. It is its own type, resolved by resolveHostPluginPin alone, so a
// change from a per-plugin commit to a marketplace-level revision is a small
// delta here.
type hostPluginPin struct {
	Revision string `json:"revision"`
	Version  string `json:"version"`
}

// hostPluginEntry is one plugin of the payload sent into the container.
type hostPluginEntry struct {
	ID          string `json:"id"`
	Marketplace string `json:"marketplace"`
	Source      string `json:"source"`
	hostPluginPin
}

// hostPluginPayload is the parent's fixed stdin schema.
type hostPluginPayload struct {
	Schema  int               `json:"schema"`
	Client  string            `json:"client"`
	Plugins []hostPluginEntry `json:"plugins"`
}

// hostPluginResult is the parent's fixed per-identity result.
type hostPluginResult struct {
	ID        string `json:"id"`
	State     string `json:"state"`
	Installed bool   `json:"installed"`
	Reason    string `json:"reason"`
}

// hostPluginInventory reports whether the client's registry could be read.
type hostPluginInventory struct {
	Client string `json:"client"`
	State  string `json:"state"`
	Reason string `json:"reason"`
}

// hostPluginResolution is everything one resolution produces.
type hostPluginResolution struct {
	Payload   hostPluginPayload
	Results   []hostPluginResult
	Inventory hostPluginInventory
}

// -- policy -------------------------------------------------------------------

// decodeHostPluginPolicy strictly decodes the "plugins" object of a host
// profile. Keys are matched exactly (encoding/json would fold case), each field
// must be an array of strings, and every error names the field or index only:
// a source value is never echoed.
func decodeHostPluginPolicy(raw json.RawMessage) (hostPluginPolicy, error) {
	var policy hostPluginPolicy
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return policy, nil
	}
	if raw[0] != '{' || !json.Valid(raw) {
		return policy, errors.New("plugins must be an object")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if _, err := dec.Token(); err != nil { // the opening brace
		return policy, errors.New("plugins must be an object")
	}
	seen := map[string]bool{}
	for dec.More() {
		keyToken, err := dec.Token()
		if err != nil {
			return policy, errors.New("plugins must be an object")
		}
		key, _ := keyToken.(string)
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return policy, errors.New("plugins must be an object")
		}
		if seen[key] {
			return policy, fmt.Errorf("plugins repeats the field %q", key)
		}
		seen[key] = true
		switch key {
		case "selected":
			ids, err := decodeHostPluginStrings(value, "plugins.selected")
			if err != nil {
				return policy, err
			}
			dup := map[string]bool{}
			for i, id := range ids {
				if !validHostPluginIdentity(id) {
					return policy, fmt.Errorf("plugins.selected[%d] must be <plugin>@<marketplace>", i)
				}
				if dup[id] {
					return policy, fmt.Errorf("plugins.selected[%d] repeats an earlier identity", i)
				}
				dup[id] = true
			}
			policy.Selected = ids
		case "allowedSources":
			sources, err := decodeHostPluginStrings(value, "plugins.allowedSources")
			if err != nil {
				return policy, err
			}
			for i, source := range sources {
				if !validHostPluginSource(source) {
					return policy, fmt.Errorf("plugins.allowedSources[%d] is not an allowed source form", i)
				}
			}
			policy.AllowedSources = sources
		default:
			return policy, fmt.Errorf("plugins has an unknown field %q", key)
		}
	}
	return policy, nil
}

// decodeHostPluginStrings decodes value, which must be a JSON array of strings.
func decodeHostPluginStrings(value json.RawMessage, field string) ([]string, error) {
	value = bytes.TrimSpace(value)
	if len(value) == 0 || value[0] != '[' {
		return nil, fmt.Errorf("%s must be an array of strings", field)
	}
	var items []json.RawMessage
	if err := json.Unmarshal(value, &items); err != nil {
		return nil, fmt.Errorf("%s must be an array of strings", field)
	}
	out := make([]string, 0, len(items))
	for i, item := range items {
		item = bytes.TrimSpace(item)
		var s string
		if len(item) == 0 || item[0] != '"' || json.Unmarshal(item, &s) != nil {
			return nil, fmt.Errorf("%s[%d] must be a string", field, i)
		}
		out = append(out, s)
	}
	return out, nil
}

// splitHostPluginIdentity splits <plugin>@<marketplace>. Both halves must match
// the identity grammar, which every cache path is built from.
func splitHostPluginIdentity(id string) (plugin, marketplace string, ok bool) {
	plugin, marketplace, ok = strings.Cut(id, "@")
	ok = ok && hostPluginIdentityHalf.MatchString(plugin) && hostPluginIdentityHalf.MatchString(marketplace)
	return plugin, marketplace, ok
}

func validHostPluginIdentity(id string) bool {
	_, _, ok := splitHostPluginIdentity(id)
	return ok
}

// validHostPluginSource reports whether s is a supported marketplace source
// form: GitHub owner/repo shorthand, or a canonical https URL.
func validHostPluginSource(s string) bool {
	return validHostPluginShorthand(s) || validHostPluginURL(s)
}

func validHostPluginSegment(s string) bool {
	return hostPluginSegment.MatchString(s) && s != "." && s != ".." && !strings.HasPrefix(s, "-")
}

// validHostPluginShorthand accepts owner/repo, two plain segments.
func validHostPluginShorthand(s string) bool {
	owner, repo, ok := strings.Cut(s, "/")
	return ok && len(s) <= 256 && validHostPluginSegment(owner) && validHostPluginSegment(repo)
}

// validHostPluginURL accepts only canonical https://host/seg[/seg...] URLs: no
// userinfo, port, query, fragment, escape, empty or dot segment, whitespace or
// control character. A form that a URL parser would normalize is refused rather
// than normalized, because the allowlist compares exact strings.
func validHostPluginURL(s string) bool {
	rest, ok := strings.CutPrefix(s, "https://")
	if !ok || len(s) > 512 {
		return false
	}
	host, path, ok := strings.Cut(rest, "/")
	if !ok || !hostPluginHostname.MatchString(host) || strings.Contains(host, "..") {
		return false
	}
	for segment := range strings.SplitSeq(path, "/") {
		if !validHostPluginSegment(segment) {
			return false
		}
	}
	return true
}

// -- pin ----------------------------------------------------------------------

// resolveHostPluginPin resolves a registry's commit and version to the payload
// pin: the commit when there is one, else an exact version. A commit that is
// present but malformed never falls back to the version: the registry named a
// commit the sandbox could not reproduce.
func resolveHostPluginPin(revision, version string) (hostPluginPin, bool) {
	if revision != "" {
		if hostPluginCommit.MatchString(revision) {
			return hostPluginPin{Revision: revision}, true
		}
		return hostPluginPin{}, false
	}
	if len(version) <= 128 && hostPluginExactVersion.MatchString(version) {
		return hostPluginPin{Version: version}, true
	}
	return hostPluginPin{}, false
}

// -- registries ---------------------------------------------------------------

// hostPluginRef is one valid selected identity.
type hostPluginRef struct{ id, plugin, marketplace string }

// hostPluginInstall is what a registry records about one installed plugin.
type hostPluginInstall struct{ revision, version string }

// hostPluginMarketplace is a marketplace source as a registry records it.
type hostPluginMarketplace struct {
	// raw is what the registry names, kept only to recognise a first-party source.
	raw string
	// source is the validated source string; empty when state is set.
	source string
	// state and reason are set when the source cannot be used.
	state, reason string
}

// hostPluginRegistry is one client's registry, reduced to what resolution needs.
type hostPluginRegistry struct {
	installs     map[string][]hostPluginInstall
	marketplaces map[string]hostPluginMarketplace
	// pin resolves the pin of an installed plugin; a non-empty reason means it
	// could not be.
	pin func(ref hostPluginRef, in hostPluginInstall) (hostPluginPin, string)
}

// classifyHostPluginSource validates one registry source value: a ref or path
// the payload cannot carry is unsupported, a value outside the supported forms
// is rejected, and neither is echoed.
func classifyHostPluginSource(value, ref, path string, valid func(string) bool) hostPluginMarketplace {
	m := hostPluginMarketplace{raw: value}
	switch {
	case value == "" || ref != "" || path != "":
		m.state, m.reason = hostPluginStateUnsupported, hostPluginReasonUnsupportedSource
	case !valid(value):
		m.state, m.reason = hostPluginStateRejected, hostPluginReasonDisallowedSource
	default:
		m.source = value
	}
	return m
}

type claudeInstalledPlugins struct {
	Version int                        `json:"version"`
	Plugins map[string][]claudeInstall `json:"plugins"`
}

// claudeInstall deliberately has no install path field: it is never decoded.
type claudeInstall struct {
	Scope        string `json:"scope"`
	Version      string `json:"version"`
	GitCommitSHA string `json:"gitCommitSha"`
}

type claudeMarketplace struct {
	Source struct {
		Type string `json:"source"`
		Repo string `json:"repo"`
		URL  string `json:"url"`
		Ref  string `json:"ref"`
		Path string `json:"path"`
	} `json:"source"`
}

// classifyClaudeSource accepts the registry source types github (repo, shorthand)
// and git (url, https); every other type is unsupported.
func classifyClaudeSource(m claudeMarketplace) hostPluginMarketplace {
	s := m.Source
	switch s.Type {
	case "github":
		return classifyHostPluginSource(s.Repo, s.Ref, s.Path, validHostPluginShorthand)
	case "git":
		return classifyHostPluginSource(s.URL, s.Ref, s.Path, validHostPluginURL)
	}
	raw := s.Repo
	if raw == "" {
		raw = s.URL
	}
	return hostPluginMarketplace{raw: raw, state: hostPluginStateUnsupported, reason: hostPluginReasonUnsupportedSource}
}

func readClaudeRegistry(scope Scope, home string) (hostPluginRegistry, error) {
	dir := filepath.Join(home, ".claude", "plugins")
	var installed claudeInstalledPlugins
	if err := readHostPluginJSON(filepath.Join(dir, "installed_plugins.json"), home, scope, &installed); err != nil {
		return hostPluginRegistry{}, err
	}
	if installed.Version != hostPluginClaudeRegistryVersion || installed.Plugins == nil {
		return hostPluginRegistry{}, errors.New("unsupported installed_plugins.json layout")
	}
	var known map[string]claudeMarketplace
	if err := readHostPluginJSON(filepath.Join(dir, "known_marketplaces.json"), home, scope, &known); err != nil {
		return hostPluginRegistry{}, err
	}
	if known == nil {
		return hostPluginRegistry{}, errors.New("unsupported known_marketplaces.json layout")
	}
	reg := hostPluginRegistry{
		installs:     map[string][]hostPluginInstall{},
		marketplaces: make(map[string]hostPluginMarketplace, len(known)),
		pin: func(_ hostPluginRef, in hostPluginInstall) (hostPluginPin, string) {
			if pin, ok := resolveHostPluginPin(in.revision, in.version); ok {
				return pin, ""
			}
			return hostPluginPin{}, hostPluginReasonNoPin
		},
	}
	for id, entries := range installed.Plugins {
		for _, e := range entries {
			// Project and local installs are declared by the repository the
			// container already sees and carry a host project path.
			if e.Scope == "user" {
				reg.installs[id] = append(reg.installs[id], hostPluginInstall{revision: e.GitCommitSHA, version: e.Version})
			}
		}
	}
	for name, m := range known {
		reg.marketplaces[name] = classifyClaudeSource(m)
	}
	return reg, nil
}

// codexConfig holds only the two tables the reader needs; every other table of
// config.toml (which may hold secrets) is decoded into nothing.
type codexConfig struct {
	Plugins map[string]struct {
		Enabled bool `toml:"enabled"`
	} `toml:"plugins"`
	Marketplaces map[string]struct {
		SourceType string `toml:"source_type"`
		Source     string `toml:"source"`
		Ref        string `toml:"ref"`
	} `toml:"marketplaces"`
}

// hostCodexHome is $CODEX_HOME when set, else <home>/.codex. A relative value is
// refused, never resolved against the working directory; a value outside the
// host home is refused by checkHostProfilePath.
func hostCodexHome(home string) (string, bool) {
	v := os.Getenv("CODEX_HOME")
	if v == "" {
		return filepath.Join(home, ".codex"), true
	}
	if !filepath.IsAbs(v) {
		return "", false
	}
	return filepath.Clean(v), true
}

func readCodexRegistry(scope Scope, home string) (hostPluginRegistry, error) {
	codexHome, ok := hostCodexHome(home)
	if !ok {
		return hostPluginRegistry{}, errors.New("CODEX_HOME must be absolute")
	}
	data, err := readHostPluginFile(filepath.Join(codexHome, "config.toml"), home, scope)
	if err != nil {
		return hostPluginRegistry{}, err
	}
	var cfg codexConfig
	if err := toml.Unmarshal(data, &cfg); err != nil {
		return hostPluginRegistry{}, errors.New("malformed config.toml")
	}
	reg := hostPluginRegistry{
		installs:     map[string][]hostPluginInstall{},
		marketplaces: make(map[string]hostPluginMarketplace, len(cfg.Marketplaces)),
		pin: func(ref hostPluginRef, _ hostPluginInstall) (hostPluginPin, string) {
			return codexCachePin(codexHome, home, scope, ref)
		},
	}
	for id, p := range cfg.Plugins {
		if p.Enabled {
			reg.installs[id] = []hostPluginInstall{{}}
		}
	}
	for name, m := range cfg.Marketplaces {
		if m.SourceType == "git" {
			reg.marketplaces[name] = classifyHostPluginSource(m.Source, m.Ref, "", validHostPluginURL)
			continue
		}
		reg.marketplaces[name] = hostPluginMarketplace{raw: m.Source, state: hostPluginStateUnsupported, reason: hostPluginReasonUnsupportedSource}
	}
	return reg, nil
}

// codexCachePin finds the version Codex cached for ref: the only directory under
// plugins/cache/<marketplace>/<plugin>/ whose name is an exact version. Codex
// records no commit. The identity grammar has already been applied, so neither
// half can traverse. Symlinks, plain files and dotfiles are ignored and the
// listing is bounded.
func codexCachePin(codexHome, home string, scope Scope, ref hostPluginRef) (hostPluginPin, string) {
	dir := filepath.Join(codexHome, "plugins", "cache", ref.marketplace, ref.plugin)
	_, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return hostPluginPin{}, hostPluginReasonNoPin
	}
	if err != nil {
		return hostPluginPin{}, hostPluginReasonRegistryUnavailable
	}
	if err := checkHostProfilePath(dir, home, scope); err != nil {
		return hostPluginPin{}, hostPluginReasonRegistryUnavailable
	}
	d, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
	if err != nil {
		return hostPluginPin{}, hostPluginReasonRegistryUnavailable
	}
	defer func() { _ = d.Close() }()
	entries, err := d.ReadDir(hostPluginCacheListLimit + 1)
	if err != nil && !errors.Is(err, io.EOF) || len(entries) > hostPluginCacheListLimit {
		return hostPluginPin{}, hostPluginReasonRegistryUnavailable
	}
	var found []hostPluginPin
	for _, e := range entries {
		if !e.IsDir() { // a symlink or plain file never counts
			continue
		}
		if pin, ok := resolveHostPluginPin("", e.Name()); ok {
			found = append(found, pin)
		}
	}
	switch len(found) {
	case 0:
		return hostPluginPin{}, hostPluginReasonNoPin
	case 1:
		return found[0], ""
	}
	return hostPluginPin{}, hostPluginReasonAmbiguousInstall
}

// readHostPluginFile reads one registry file read-only: the canonical-path and
// ancestor trust walk, an O_NOFOLLOW|O_NONBLOCK open (a FIFO must not block), a
// regular, singly linked, owner-writable-only check on the open handle, and a
// 4 MiB cap. Its errors may name a path and never leave this file.
func readHostPluginFile(path, home string, scope Scope) ([]byte, error) {
	if err := checkHostProfilePath(path, home, scope); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if err := validatePersonalFile(path, info); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(f, hostPluginFileLimit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > hostPluginFileLimit {
		return nil, errors.New("host plugin registry file exceeds 4 MiB")
	}
	return data, nil
}

// readHostPluginJSON decodes one registry file as a single JSON value. Unknown
// fields are allowed: the clients add fields over time.
func readHostPluginJSON(path, home string, scope Scope, v any) error {
	data, err := readHostPluginFile(path, home, scope)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing data after the registry value")
	}
	return nil
}

// -- resolution ---------------------------------------------------------------

// resolveHostPlugins resolves the identities policy selects against agent's host
// registry under home. Only Claude Code and Codex inherit host plugins, and with
// nothing selected no registry is read: every other case returns an empty
// resolution. An identity enters the payload only when it is selected, installed
// on the host, from a first-party-free marketplace whose source equals an
// allowedSources entry, and resolvable to a commit or exact version. Every other
// selected identity gets one fixed-code result.
func resolveHostPlugins(agent string, policy hostPluginPolicy, scope Scope, home string) hostPluginResolution {
	res := hostPluginResolution{
		Payload:   hostPluginPayload{Schema: hostPluginSchema, Client: agent, Plugins: []hostPluginEntry{}},
		Results:   []hostPluginResult{},
		Inventory: hostPluginInventory{Client: agent, State: hostPluginInventoryNotRead},
	}
	if (agent != "claude" && agent != "codex") || len(policy.Selected) == 0 {
		return res
	}

	var order []string // distinct selected identities, in selected order
	results := map[string]hostPluginResult{}
	entries := map[string]hostPluginEntry{}
	var refs []hostPluginRef
	for _, id := range policy.Selected {
		if slices.Contains(order, id) {
			continue
		}
		order = append(order, id)
		plugin, marketplace, ok := splitHostPluginIdentity(id)
		if !ok {
			results[id] = hostPluginResult{ID: id, State: hostPluginStateUnsupported, Reason: hostPluginReasonInvalidIdentity}
			continue
		}
		refs = append(refs, hostPluginRef{id: id, plugin: plugin, marketplace: marketplace})
	}

	if len(refs) > 0 {
		reg, err := readHostPluginRegistry(agent, scope, home)
		// First-party identities are refused before anything else, by name even
		// when the registry cannot be read, and by marketplace source when it can.
		candidates := make([]hostPluginEntry, 0, len(refs))
		for _, ref := range refs {
			candidates = append(candidates, hostPluginEntry{ID: ref.id, Marketplace: ref.marketplace, Source: reg.marketplaces[ref.marketplace].raw})
		}
		_, firstParty := rejectFirstPartyHostPlugins(candidates)
		for _, r := range firstParty {
			results[r.ID] = r
		}
		res.Inventory.State = hostPluginInventoryOK
		if err != nil {
			res.Inventory.State, res.Inventory.Reason = hostPluginInventoryUnsupported, hostPluginReasonRegistryUnavailable
		}
		for _, ref := range refs {
			if _, done := results[ref.id]; done {
				continue
			}
			if err != nil {
				results[ref.id] = hostPluginResult{ID: ref.id, State: hostPluginStateUnsupported, Reason: hostPluginReasonRegistryUnavailable}
				continue
			}
			if entry, failure := reg.resolve(ref, policy.AllowedSources); failure != nil {
				results[ref.id] = *failure
			} else {
				entries[ref.id] = entry
			}
		}
	}

	for _, id := range order {
		if r, ok := results[id]; ok {
			res.Results = append(res.Results, r)
		} else if e, ok := entries[id]; ok {
			res.Payload.Plugins = append(res.Payload.Plugins, e)
		}
	}
	return res
}

// readHostPluginRegistry reads agent's registry. Any failure is reported as a
// bare error: the detail may name a path, so no caller may print it.
func readHostPluginRegistry(agent string, scope Scope, home string) (hostPluginRegistry, error) {
	if agent == "claude" {
		return readClaudeRegistry(scope, home)
	}
	return readCodexRegistry(scope, home)
}

// resolve applies the installed, source and pin gates, in that order, to one
// valid identity. A nil failure means the returned entry enters the payload.
func (reg hostPluginRegistry) resolve(ref hostPluginRef, allowed []string) (hostPluginEntry, *hostPluginResult) {
	fail := func(state, reason string) (hostPluginEntry, *hostPluginResult) {
		return hostPluginEntry{}, &hostPluginResult{ID: ref.id, State: state, Reason: reason}
	}
	installs := reg.installs[ref.id]
	if len(installs) == 0 {
		return fail(hostPluginStateMissing, hostPluginReasonNotInstalled)
	}
	if len(installs) > 1 {
		return fail(hostPluginStateUnsupported, hostPluginReasonAmbiguousInstall)
	}
	mk, ok := reg.marketplaces[ref.marketplace]
	switch {
	case !ok:
		return fail(hostPluginStateUnsupported, hostPluginReasonMarketplaceNotRegistered)
	case mk.state != "":
		return fail(mk.state, mk.reason)
	case !slices.Contains(allowed, mk.source):
		return fail(hostPluginStateRejected, hostPluginReasonSourceNotAllowed)
	}
	pin, reason := reg.pin(ref, installs[0])
	if reason != "" {
		return fail(hostPluginStateUnsupported, reason)
	}
	return hostPluginEntry{ID: ref.id, Marketplace: ref.marketplace, Source: mk.source, hostPluginPin: pin}, nil
}
