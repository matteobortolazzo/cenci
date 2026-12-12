package babysit

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/config"
)

// Host fleet keys for the supervisor's wait between ticks (#1712), read from the
// same fleet config.json as the capacity limits (limitsPath):
//
//	{"babysit": {"maxInterval": "60m", "probeInterval": "2m"}}
//
// maxInterval is the backoff ceiling a quiet or failing supervisor's delay
// doubles up to; probeInterval is how often a sleep longer than it asks GitHub
// whether the PR changed ("off" turns the probe off).
const (
	defaultMaxInterval   = 60 * time.Minute
	defaultProbeInterval = 2 * time.Minute
	minHostInterval      = time.Minute
)

// hostSettings is what the supervisor reads once, after taking its lock. probe 0
// means the probe is off. ceiling is never below the PR's base interval.
type hostSettings struct {
	ceiling time.Duration
	probe   time.Duration
}

// fallbackSettings is today's behaviour, which every value that cannot be used
// falls back to: the 60m ceiling and no probe.
var fallbackSettings = hostSettings{ceiling: defaultMaxInterval}

// loadHostSettings is a test seam over defaultLoadHostSettings: it returns the
// settings for a PR with the given base interval and the log lines (no prefix,
// no newline) Run prints for any fallback. TestMain pins it to the fallback
// settings, so a fixture never probes unless it asks to.
var loadHostSettings = defaultLoadHostSettings

func defaultLoadHostSettings(base time.Duration) (hostSettings, []string) {
	return readHostSettings(limitsPath(), base)
}

// readHostSettings reads the babysit block of the fleet config at path:
//   - no path, no file, no block or no key: the default (60m ceiling, 2m probe).
//   - a file that cannot be read, is not JSON, or whose babysit value is not an
//     object: both keys fall back (60m ceiling, probe off), one line.
//   - maxInterval that is not a duration string of at least 1m: 60m, one line
//     naming the key. One below base: base, one line naming babysit.maxInterval
//     and babysitInterval.
//   - probeInterval "off": off. Anything else that is not a duration string of
//     at least 1m: off, one line naming the key.
//
// Keys are matched exactly (watch/docs/go-gotchas.md: encoding/json would
// otherwise accept "MaxInterval").
func readHostSettings(path string, base time.Duration) (hostSettings, []string) {
	settings := hostSettings{ceiling: defaultMaxInterval, probe: defaultProbeInterval}
	if path == "" {
		return settings, nil
	}
	const bothFallBack = "babysit.maxInterval falls back to 60m and babysit.probeInterval to off"
	data, err := config.ReadFleet(path)
	if errors.Is(err, os.ErrNotExist) {
		return settings, nil
	}
	if err != nil {
		return fallbackSettings, []string{fmt.Sprintf("the fleet config could not be read (%v); %s", err, bothFallBack)}
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		return fallbackSettings, []string{"the fleet config is not valid JSON; " + bothFallBack}
	}
	raw, ok := top["babysit"]
	if !ok {
		return settings, nil
	}
	var block map[string]json.RawMessage
	if err := json.Unmarshal(raw, &block); err != nil || block == nil {
		return fallbackSettings, []string{"babysit in the fleet config is not an object; " + bothFallBack}
	}
	var lines []string
	if v, ok := block["maxInterval"]; ok {
		if d, ok := durationValue(v); ok {
			settings.ceiling = d
		} else {
			lines = append(lines, fmt.Sprintf("babysit.maxInterval %s is not a Go duration of at least 1m; using the 60m default ceiling", rawText(v)))
		}
	}
	if settings.ceiling < base {
		lines = append(lines, fmt.Sprintf("babysit.maxInterval %s is below this PR's babysitInterval %s; using %s as the backoff ceiling", durationText(settings.ceiling), durationText(base), durationText(base)))
		settings.ceiling = base
	}
	if v, ok := block["probeInterval"]; ok {
		var s string
		if json.Unmarshal(v, &s) == nil && s == "off" {
			settings.probe = 0
		} else if d, ok := durationValue(v); ok {
			settings.probe = d
		} else {
			settings.probe = 0
			lines = append(lines, fmt.Sprintf(`babysit.probeInterval %s is not "off" or a Go duration of at least 1m; the PR probe is off`, rawText(v)))
		}
	}
	return settings, lines
}

// durationValue decodes a JSON string holding a Go duration of at least 1m. A
// JSON null, a number or any other value is not one.
func durationValue(raw json.RawMessage) (time.Duration, bool) {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return 0, false
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < minHostInterval {
		return 0, false
	}
	return d, true
}

// rawText is a config value as written, bounded to one short line.
func rawText(raw json.RawMessage) string {
	return sanitizeBounded(string(raw), 64)
}

// durationText renders a whole number of minutes as "15m" and anything else in
// Go's own form.
func durationText(d time.Duration) string {
	if d%time.Minute == 0 {
		return fmt.Sprintf("%dm", int64(d/time.Minute))
	}
	return d.String()
}
