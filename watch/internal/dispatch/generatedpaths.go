package dispatch

// GeneratedPathsStatus is the closed set of outcomes ResolveGeneratedPaths
// reports (#1708). Only GeneratedPathsOK can carry globs; every other status
// means no path is generated and every changed path counts as hand-written.
type GeneratedPathsStatus string

const (
	// GeneratedPathsOK: the key is present, well formed and was read at the
	// confirmed default-branch tip (an empty array is OK with no globs).
	GeneratedPathsOK GeneratedPathsStatus = "ok"
	// GeneratedPathsAbsent: the confirmed tip has no .cenci/config.json, or the
	// file has no `sizing.generatedPaths` key.
	GeneratedPathsAbsent GeneratedPathsStatus = "absent"
	// GeneratedPathsMalformed: the file or the key is not the documented shape.
	GeneratedPathsMalformed GeneratedPathsStatus = "malformed"
	// GeneratedPathsUnconfirmed: the default-branch tip could not be confirmed
	// against the remote (unreachable, timed out, branch not advertised, or the
	// confirmed commit is still missing after one fetch).
	GeneratedPathsUnconfirmed GeneratedPathsStatus = "unconfirmed"
	// GeneratedPathsUnreadable: the repository identity, the default-branch name
	// or the committed file could not be read at all.
	GeneratedPathsUnreadable GeneratedPathsStatus = "unreadable"
)

// GeneratedPaths is ResolveGeneratedPaths' JSON result. Globs is never nil. Ref
// is the confirmed default-branch commit the key was read at, empty when no
// commit was confirmed and readable. Detail names the failure class (git error
// text only) and is empty on ok and absent; it never carries .cenci/config.json
// content or a network call's stderr, which can echo a remote URL.
type GeneratedPaths struct {
	Status  GeneratedPathsStatus `json:"status"`
	Globs   []string             `json:"globs"`
	Ignored int                  `json:"ignored"`
	Ref     string               `json:"ref"`
	Detail  string               `json:"detail"`
}

// ResolveGeneratedPaths reads `sizing.generatedPaths` from the committed
// .cenci/config.json at the default-branch tip that `git ls-remote` confirms
// during this call (#1708), the same trust anchor as ResolveSensitiveExemptions
// (#1621) and dispatch's planning.autonomy gate (#903): an uncommitted edit, a
// local unpushed commit or a moved tracking ref can never reclassify its own
// changes as generated. Any failed or inconclusive read is a non-ok status with
// no globs.
//
// dir must be a repository root with an `origin` remote whose URL names
// owner/name; anything else is GeneratedPathsUnreadable.
func ResolveGeneratedPaths(dir string) GeneratedPaths {
	identity, err := DetectRepoIdentity(dir)
	if err != nil {
		return generatedPathsResult(GeneratedPathsUnreadable, "", "repository identity unavailable: "+collapseLines(err.Error()))
	}
	return resolveGeneratedPathsAt(identity.Dir, identity.Repo)
}

// generatedPathsResult builds a result with the never-nil empty list.
func generatedPathsResult(status GeneratedPathsStatus, ref, detail string) GeneratedPaths {
	return GeneratedPaths{Status: status, Globs: make([]string, 0), Ref: ref, Detail: detail}
}

// resolveGeneratedPathsAt is ResolveGeneratedPaths after the identity check: it
// maps the shared tip read onto the generated-paths status set.
func resolveGeneratedPathsAt(dir, repo string) GeneratedPaths {
	read := readRepoConfigAtConfirmedTip(dir, repo)
	switch read.Status {
	case repoConfigTipOK:
		return parseGeneratedPaths(read.Content, read.Ref)
	case repoConfigTipAbsent:
		return generatedPathsResult(GeneratedPathsAbsent, read.Ref, "")
	case repoConfigTipUnconfirmed:
		return generatedPathsResult(GeneratedPathsUnconfirmed, read.Ref, read.Detail)
	case repoConfigTipUnreadable:
		return generatedPathsResult(GeneratedPathsUnreadable, read.Ref, read.Detail)
	default:
		return generatedPathsResult(GeneratedPathsUnreadable, "", "unknown tip read status")
	}
}

// parseGeneratedPaths decodes the committed config's generated-path globs: a
// top-level `sizing` object, then a `generatedPaths` array of strings.
//
// Like parseSensitiveExemptions, it decodes into map[string]json.RawMessage and
// looks up the literal keys, never a tagged struct, because encoding/json's
// case-insensitive field fallback would recognize a wrong-case key that every
// other reader of this schema ignores. A missing key is absent. An explicit
// null is malformed, not absent: unmarshalling null into a slice is a silent
// no-op that would read as "verified empty".
//
// An entry made only of `*` characters (or empty) would match every path, so it
// is dropped and counted in Ignored. One non-string element makes the whole key
// malformed: no partial list is ever returned.
func parseGeneratedPaths(content, ref string) GeneratedPaths {
	malformed := func(what string) GeneratedPaths {
		return generatedPathsResult(GeneratedPathsMalformed, ref, what)
	}
	top, ok := decodeJSONObject([]byte(content))
	if !ok {
		return malformed(repoConfigPath + " is not a JSON object")
	}
	sizingRaw, ok := top["sizing"]
	if !ok {
		return generatedPathsResult(GeneratedPathsAbsent, ref, "")
	}
	sizing, ok := decodeJSONObject(sizingRaw)
	if !ok {
		return malformed("sizing is not a JSON object")
	}
	globsRaw, ok := sizing["generatedPaths"]
	if !ok {
		return generatedPathsResult(GeneratedPathsAbsent, ref, "")
	}
	globs, ignored, problem := parseGlobList(globsRaw, "sizing.generatedPaths")
	if problem != "" {
		return malformed(problem)
	}
	result := generatedPathsResult(GeneratedPathsOK, ref, "")
	result.Globs, result.Ignored = globs, ignored
	return result
}
