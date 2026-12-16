package configure

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/setupdefaults"
)

const (
	canonicalConfigPath = ".cenci/config.json"
	legacyConfigPath    = ".claude/config.json"

	// maxConfigBytes caps one config read. A real config is a few KiB; the cap
	// only bounds a hostile or runaway file, and an oversize file is unreadable,
	// never a prefix parse.
	maxConfigBytes = 1 << 20

	// versionKey is the setup-schema stamp. Comparing it with the current schema
	// version belongs to version.go (#1753); this file only reports what it holds.
	versionKey = "configVersion"

	// Resolver keys of the two config sources (setupdefaults.loadRepo).
	repoDiagKey       = "repo"
	legacyRepoDiagKey = "legacyRepo"
)

// versionRE is the only shape of a configVersion string that is kept. Version is
// echoed to callers and terminals, so a longer string or one with control,
// bidirectional or whitespace characters is malformed, never stored.
var versionRE = regexp.MustCompile(`^[0-9A-Za-z.+-]{1,32}$`)

// VersionState is the closed set of states of the configVersion stamp. The zero
// value means the file could not be validated, so no stamp was read. Every switch
// over it needs an explicit default (go-gotchas rule 11).
type VersionState string

const (
	// VersionAbsent: the file is valid and has no configVersion member.
	VersionAbsent VersionState = "absent"
	// VersionPresent: configVersion is exactly one string member of 1 to 32
	// characters from [0-9A-Za-z.+-].
	VersionPresent VersionState = "present"
	// VersionMalformed: configVersion is not such a string (a number, an empty,
	// longer or otherwise-charactered string), or a case-variant key such as
	// ConfigVersion is present.
	VersionMalformed VersionState = "malformed"
)

// Config is the repository's existing configuration, read once and validated.
// Valid means the file is exactly one JSON object; it is not "not blocked",
// because a valid object can still hold a field the resolver blocks on
// (sandbox.dind: "x") and Propose reports that too.
type Config struct {
	// Path is the file that was read, relative to the checkout: the canonical
	// .cenci/config.json, else the legacy .claude/config.json. Empty when neither
	// exists.
	Path string `json:"path"`
	// Legacy is true when Path is the legacy file.
	Legacy bool `json:"legacy"`
	// LegacyIgnored is true when the canonical file decided the config and a
	// legacy file also exists. Its content is never read into the proposal.
	LegacyIgnored bool `json:"legacyIgnored"`
	// Present is true when a file exists, in any state. Absent means exactly one
	// thing: the open failed with ENOENT. Anything else that is not a readable
	// regular file is Present and not Valid.
	Present bool `json:"present"`
	// Valid is false only for a file that exists and could not be validated; an
	// absent config is Valid and empty.
	Valid        bool         `json:"valid"`
	Version      string       `json:"version"`
	VersionState VersionState `json:"versionState"`
	// Document is the decoded top-level object, each member as its exact source
	// bytes, so unknown keys and customized content survive. It is never
	// serialized: it holds file content. Empty unless Valid.
	Document    map[string]json.RawMessage `json:"-"`
	Diagnostics []setupdefaults.Diagnostic `json:"diagnostics"`

	// raw is the validated document, the only bytes Propose hands the resolver.
	raw []byte
}

// Blocked reports whether this config alone blocks apply: an invalid file, or any
// blocking diagnostic. The resolver can still block on a field inside a valid
// object, which Propose reports.
func (c Config) Blocked() bool {
	if !c.Valid {
		return true
	}
	for _, d := range c.Diagnostics {
		if d.Blocking {
			return true
		}
	}
	return false
}

// LoadConfig reads the repository config at dir. It never fails open: only a
// missing entry is absent, and everything else that is not a readable regular
// file of at most 1 MiB is reported as unreadable, blocks apply, and never falls
// back to the legacy file.
func LoadConfig(dir string) Config {
	root, err := os.OpenRoot(dir)
	if err != nil {
		// The checkout itself cannot be opened, so nothing can be said about its
		// config. That is not an empty config.
		return failedConfig(canonicalConfigPath, false, setupdefaults.DiagUnreadable)
	}
	defer func() { _ = root.Close() }() // read-only: a close error cannot lose data

	if cfg, found := loadFile(root, canonicalConfigPath, false); found {
		// An existing canonical file, valid or not, blocks the fallback.
		_, statErr := root.Lstat(legacyConfigPath)
		cfg.LegacyIgnored = !errors.Is(statErr, fs.ErrNotExist)
		return cfg
	}
	if cfg, found := loadFile(root, legacyConfigPath, true); found {
		return cfg
	}
	return Config{
		Valid:        true,
		VersionState: VersionAbsent,
		Document:     make(map[string]json.RawMessage),
		Diagnostics:  make([]setupdefaults.Diagnostic, 0),
	}
}

// loadFile reads and decodes one config file. found is false only when the file
// is absent.
func loadFile(root *os.Root, rel string, legacy bool) (cfg Config, found bool) {
	data, status := readBounded(root, rel, maxConfigBytes)
	switch status {
	case readAbsent:
		return Config{}, false
	case readOK:
		return decodeConfig(data, rel, legacy), true
	case readUnreadable, readTooLarge:
		return failedConfig(rel, legacy, setupdefaults.DiagUnreadable), true
	default:
		// An unknown status is never read as success or as absent.
		return failedConfig(rel, legacy, setupdefaults.DiagUnreadable), true
	}
}

// jsonWhitespace is the whole of JSON's insignificant whitespace (RFC 8259). It is
// not unicode.IsSpace: a config with U+00A0, U+0085 or U+2028 around the object is
// rejected by every other JSON reader, so it must not load as valid here.
const jsonWhitespace = " \t\r\n"

// decodeConfig decodes data once: it must be exactly one JSON object, optionally
// surrounded by JSON whitespace. raw holds exactly what the decoder accepted.
func decodeConfig(data []byte, rel string, legacy bool) Config {
	trimmed := bytes.Trim(data, jsonWhitespace)
	doc, ok := decodeObject(trimmed)
	if !ok {
		return failedConfig(rel, legacy, setupdefaults.DiagMalformed)
	}
	cfg := Config{
		Path:        rel,
		Legacy:      legacy,
		Present:     true,
		Valid:       true,
		Document:    doc,
		Diagnostics: make([]setupdefaults.Diagnostic, 0),
		raw:         trimmed,
	}
	cfg.readVersion()
	return cfg
}

// decodeObject decodes exactly one JSON object and nothing after it. A null, a
// scalar, an array, a second concatenated value or a trailing token is not an
// object, matching setupdefaults' asObject.
func decodeObject(trimmed []byte) (map[string]json.RawMessage, bool) {
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	var doc map[string]json.RawMessage
	if err := dec.Decode(&doc); err != nil || doc == nil {
		return nil, false
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, false
	}
	return doc, true
}

// readVersion records the configVersion stamp. A member that is not a string, or a
// case-variant key that a reader looking up the exact key would miss, is
// malformed and blocks, never absent.
func (c *Config) readVersion() {
	c.VersionState = VersionAbsent
	malformed := false
	for key := range c.Document {
		if key != versionKey && strings.EqualFold(key, versionKey) {
			malformed = true
		}
	}
	if raw, has := c.Document[versionKey]; has {
		var version string
		if len(raw) > 0 && raw[0] == '"' && json.Unmarshal(raw, &version) == nil && versionRE.MatchString(version) {
			c.Version = version
			c.VersionState = VersionPresent
		} else {
			malformed = true
		}
	}
	if malformed {
		c.Version, c.VersionState = "", VersionMalformed
		c.Diagnostics = append(c.Diagnostics, blockingDiagnostic(setupdefaults.DiagMalformed, versionKey))
	}
}

// failedConfig is a file that exists and could not be validated. It carries no
// content, and no value reaches its diagnostic.
func failedConfig(rel string, legacy bool, code setupdefaults.DiagnosticCode) Config {
	key := repoDiagKey
	if legacy {
		key = legacyRepoDiagKey
	}
	return Config{
		Path:        rel,
		Legacy:      legacy,
		Present:     true,
		Document:    make(map[string]json.RawMessage),
		Diagnostics: []setupdefaults.Diagnostic{blockingDiagnostic(code, key)},
	}
}

// blockingDiagnostic builds a repo-scope diagnostic for a code setupdefaults
// blocks on (malformed and unreadable both do).
func blockingDiagnostic(code setupdefaults.DiagnosticCode, key string) setupdefaults.Diagnostic {
	return setupdefaults.Diagnostic{Code: code, Key: key, Scope: setupdefaults.ScopeRepo, Blocking: true}
}

// resolverInputs returns the Repo and RepoLegacy bytes for setupdefaults. Only
// the validated document reaches the resolver; a config that exists but is not
// valid is a JSON null, which the resolver reports as malformed and never reads
// as absent, and whose slot stops the legacy fallback.
func (c Config) resolverInputs() (repo, legacy []byte) {
	validated := c.Valid && c.Present && len(c.raw) > 0
	switch {
	case c.Valid && !c.Present:
		return nil, nil
	case validated && c.Legacy:
		return nil, c.raw
	case validated:
		return c.raw, nil
	case c.Legacy:
		return nil, []byte("null")
	default:
		return []byte("null"), nil
	}
}

// Propose resolves the recommended setup from the loaded config, the detection
// and the caller's base inputs (host config, RepoName, host facts and
// overrides). It overwrites only the repo and legacy bytes, Detection.Gates (the
// root project's gate) and Facts.DindTrigger; the last is informational and
// never enables nested Docker. The config's own diagnostics are merged into the
// resolution, sorted and de-duplicated.
//
// Propose surfaces only config diagnostics: setupdefaults.Resolution has no field
// for detection flags, so none of Detection.Flags or Project.Flags reach the
// result. The walker-level flags (a symlink, a FIFO, an unreadable, oversize or
// hostile-named entry, a walk cap) are recorded in Detection.Flags only, and any
// entry there means detection did not see everything, which invalidates
// confidence in every project value. The caller (the apply step, #1810) must
// check Detection.Flags and each Project.Flags before it applies a proposal.
//
// The caller must also check Config.LegacyIgnored: with a valid canonical file
// the legacy bytes never reach the resolver, so legacy diagnostics cannot fire
// and LegacyIgnored is the only signal that a legacy file exists.
func Propose(c Config, d Detection, base setupdefaults.Inputs) setupdefaults.Resolution {
	in := base
	in.Repo, in.RepoLegacy = c.resolverInputs()
	in.Detection.Gates = d.Gates()
	in.Facts.DindTrigger = d.DindTrigger()

	res := setupdefaults.Resolve(in)
	res.Diagnostics = mergeDiagnostics(res.Diagnostics, c.Diagnostics)
	return res
}

// mergeDiagnostics orders and de-duplicates as setupdefaults does, so a problem
// both layers report (a malformed repo) appears once.
func mergeDiagnostics(a, b []setupdefaults.Diagnostic) []setupdefaults.Diagnostic {
	out := make([]setupdefaults.Diagnostic, 0, len(a)+len(b))
	out = append(out, a...)
	out = append(out, b...)
	slices.SortFunc(out, func(x, y setupdefaults.Diagnostic) int {
		return cmp.Or(cmp.Compare(x.Key, y.Key), cmp.Compare(x.Scope, y.Scope), cmp.Compare(x.Code, y.Code))
	})
	return slices.Compact(out)
}
