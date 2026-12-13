package statushooks

import (
	"bytes"
	"fmt"
	"maps"
	"slices"
	"testing"
)

// These fictitious rows exercise selection. Never load a test fixture or
// caller data into Generate's reviewed release evidence.
func simulatedRelease(client string) release {
	v := versions{client, "1.2.3", "0.1.23"}
	r := release{targets: []versions{v}, results: map[trial]observation{}}
	for _, mode := range []string{"host-attended", "host-batch", "sandbox-attended", "sandbox-batch"} {
		for check, issue := range map[string]int{
			"trusted-launch": 1678, "status-feed": 1683, "missing-report": 1683,
			"active": 1756, "choice": 1756, "resume": 1756, "interrupt": 1756,
			"background": 1756, "child": 1756, "ci-repair": 1756, "turn-terminal-live": 1756,
			"session-start": 1756, "session-end": 1756, "failure": 1756, "idle-without-completion": 1756,
			"mixed-version": 1757, "outside-core": 1757, "unknown-version": 1757,
			"phone-without-notify": 1524,
		} {
			if (mode == "host-batch" || mode == "sandbox-batch") && (check == "choice" || check == "resume") {
				continue
			}
			if (mode == "host-attended" || mode == "sandbox-attended") && check == "ci-repair" {
				continue
			}
			r.results[trial{v, mode, check}] = observation{"observed", "pass", fmt.Sprintf("https://github.com/matteobortolazzo/cenci/issues/%d#issuecomment-1", issue)}
		}
	}
	return r
}

func TestRetainSharedRegistrationsUntilCoverageIsComplete(t *testing.T) {
	raw := marketplace(t, "codex")
	requireLegacy := func(name string, r release) {
		t.Helper()
		if !bytes.Equal(raw, render(t, r, "codex", raw)) {
			t.Fatalf("%s changed the marketplace registrations", name)
		}
	}
	requireLegacy("no evidence", release{})
	requireLegacy("wrong client", simulatedRelease("claude"))
	partial := simulatedRelease("codex")
	partial.targets = append(partial.targets, versions{"codex", "2.0.0", "0.1.23"})
	requireLegacy("missing supported version", partial)
	r := simulatedRelease("codex")
	for _, key := range slices.Collect(maps.Keys(r.results)) {
		t.Run(key.mode+"/"+key.check, func(t *testing.T) {
			incomplete := release{targets: r.targets, results: maps.Clone(r.results)}
			delete(incomplete.results, key)
			if !bytes.Equal(raw, render(t, incomplete, "codex", raw)) {
				t.Fatalf("missing %v changed the marketplace registrations", key)
			}
		})
	}
	key := trial{r.targets[0], "host-attended", "status-feed"}
	prev := r.results[key]
	for _, obs := range []observation{
		{"observed", "fail", prev.source}, {"observed", "", prev.source},
		{"simulated", "pass", prev.source}, {"unavailable", "pass", prev.source}, {"claimed", "pass", prev.source},
		{"observed", "pass", ""}, {"observed", "pass", "agent says ready"},
		{"observed", "pass", "https://github.com/matteobortolazzo/cenci/issues/1756#issuecomment-1"},
		{"observed", "pass", prev.source + "/other"},
	} {
		r.results[key] = obs
		requireLegacy(fmt.Sprint("invalid record ", obs), r)
	}
	r.results[key] = prev
	for _, target := range []versions{
		{"codex", "1.2.4", "0.1.23"}, {"codex", "1.2.3", "0.1.24"},
	} {
		r.targets[0] = target
		requireLegacy(fmt.Sprint("different pair ", target), r)
	}
}

func TestExactMarketplaceVersions(t *testing.T) {
	original := marketplace(t, "claude")
	// Match every row to the malformed target, so lookup mismatch cannot
	// mask a broken version validator.
	for _, bad := range []versions{
		{"claude", "*", "0.1.23"}, {"claude", "1.2.3", "latest"},
		{"claude", "1.2", "0.1.23"}, {"claude", "1.2.3", ""},
	} {
		r := simulatedRelease("claude")
		r.targets[0] = bad
		newRows := make(map[trial]observation)
		for k, v := range r.results {
			k.versions = bad
			newRows[k] = v
		}
		r.results = newRows
		if !bytes.Equal(original, render(t, r, "claude", original)) {
			t.Errorf("non-exact version %v retired a publisher", bad)
		}
	}
}
