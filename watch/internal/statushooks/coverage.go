// Package statushooks prepares Watch marketplace hook registrations for a
// release. The clients load these manifests before any hook process starts.
package statushooks

import (
	"regexp"
	"strconv"
	"strings"
)

// Release evidence belongs in reviewed source, never in the caller's
// environment, the hook manifest, or an agent-provided payload. No target is
// approved while the #1683 status feed and the native observations listed in
// watch/docs/status-hook-evidence.md are outstanding.
var reviewed = release{}

type release struct {
	targets []versions
	results map[trial]observation
}

type versions struct {
	client, agent, core string
}

type trial struct {
	versions
	mode, check string
}

// A native run can expose a gap. Its provenance alone cannot pass a check.
type observation struct {
	origin, outcome, source string
}

var (
	version = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
	comment = regexp.MustCompile(`^https://github\.com/matteobortolazzo/cenci/issues/([0-9]+)#issuecomment-[1-9][0-9]*$`)
)

// Clients share a static marketplace file across host and sandbox installs.
// One uncovered mode or supported pair keeps the routine registrations in
// that client's bundle, including for direct sessions outside Core. A link is
// a review trail, not a way to verify an observation at runtime.
func (r release) covered(client string) bool {
	matched := false
	for _, v := range r.targets {
		if v.client != client {
			continue
		}
		if !version.MatchString(v.agent) || !version.MatchString(v.core) {
			return false
		}
		for _, mode := range []string{"host-attended", "host-batch", "sandbox-attended", "sandbox-batch"} {
			verified := func(issue int, checks ...string) bool {
				for _, check := range checks {
					o := r.results[trial{v, mode, check}]
					match := comment.FindStringSubmatch(o.source)
					if o.origin != "observed" || o.outcome != "pass" || match == nil || match[1] != strconv.Itoa(issue) {
						return false
					}
				}
				return true
			}
			if !verified(1678, "trusted-launch") ||
				!verified(1683, "status-feed", "missing-report") ||
				!verified(1756, "session-start", "active", "interrupt", "background", "child",
					"failure", "turn-terminal-live", "idle-without-completion", "session-end") ||
				!verified(1757, "mixed-version", "outside-core", "unknown-version") ||
				!verified(1524, "phone-without-notify") {
				return false
			}
			if strings.HasSuffix(mode, "-attended") {
				if !verified(1756, "choice", "resume") {
					return false
				}
			} else if !verified(1756, "ci-repair") {
				return false
			}
		}
		matched = true
	}
	return matched
}
