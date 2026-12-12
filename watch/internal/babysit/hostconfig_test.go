package babysit

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// #1712 P10/P34/P35/P17: the two host fleet keys babysit.maxInterval and
// babysit.probeInterval, read once by the supervisor through config.ReadFleet.
// A missing file or key keeps the defaults (60m ceiling, 2m probe); every value
// that cannot be used falls back to today's behaviour (60m ceiling, probe off)
// with exactly one log line naming the key. The table pins each settings value
// and the exact lines, which Run prints to the supervisor log.
func TestReadHostSettings(t *testing.T) {
	const bothFallBack = "babysit.maxInterval falls back to 60m and babysit.probeInterval to off"
	base := 15 * time.Minute
	defaults := hostSettings{ceiling: 60 * time.Minute, probe: 2 * time.Minute}
	for _, tc := range []struct {
		name  string
		body  *string // nil: no file at all
		want  hostSettings
		lines []string
	}{
		{name: "no file", body: nil, want: defaults},
		{name: "no babysit block", body: ptr(`{"dispatch":{"concurrencyCap":2}}`), want: defaults},
		{name: "empty babysit block", body: ptr(`{"babysit":{}}`), want: defaults},
		{name: "probe off", body: ptr(`{"babysit":{"probeInterval":"off"}}`), want: hostSettings{ceiling: time.Hour}},
		{name: "probe 5m", body: ptr(`{"babysit":{"probeInterval":"5m"}}`), want: hostSettings{ceiling: time.Hour, probe: 5 * time.Minute}},
		{name: "probe exactly 1m", body: ptr(`{"babysit":{"probeInterval":"1m"}}`), want: hostSettings{ceiling: time.Hour, probe: time.Minute}},
		{name: "ceiling 2h", body: ptr(`{"babysit":{"maxInterval":"2h"}}`), want: hostSettings{ceiling: 2 * time.Hour, probe: 2 * time.Minute}},
		{name: "ceiling 30m", body: ptr(`{"babysit":{"maxInterval":"30m"}}`), want: hostSettings{ceiling: 30 * time.Minute, probe: 2 * time.Minute}},
		{name: "ceiling equal to the base", body: ptr(`{"babysit":{"maxInterval":"15m"}}`), want: hostSettings{ceiling: 15 * time.Minute, probe: 2 * time.Minute}},
		{
			name: "ceiling garbage", body: ptr(`{"babysit":{"maxInterval":"soon"}}`),
			want:  defaults,
			lines: []string{`babysit.maxInterval "soon" is not a Go duration of at least 1m; using the 60m default ceiling`},
		},
		{
			name: "ceiling 30s is below the 1m minimum", body: ptr(`{"babysit":{"maxInterval":"30s"}}`),
			want:  defaults,
			lines: []string{`babysit.maxInterval "30s" is not a Go duration of at least 1m; using the 60m default ceiling`},
		},
		{
			name: "ceiling is not a string", body: ptr(`{"babysit":{"maxInterval":7200}}`),
			want:  defaults,
			lines: []string{`babysit.maxInterval 7200 is not a Go duration of at least 1m; using the 60m default ceiling`},
		},
		{
			name: "ceiling below the base interval", body: ptr(`{"babysit":{"maxInterval":"10m"}}`),
			want:  hostSettings{ceiling: 15 * time.Minute, probe: 2 * time.Minute},
			lines: []string{"babysit.maxInterval 10m is below this PR's babysitInterval 15m; using 15m as the backoff ceiling"},
		},
		{
			name: "probe garbage", body: ptr(`{"babysit":{"probeInterval":"often"}}`),
			want:  hostSettings{ceiling: time.Hour},
			lines: []string{`babysit.probeInterval "often" is not "off" or a Go duration of at least 1m; the PR probe is off`},
		},
		{
			name: "probe 30s is below the 1m minimum", body: ptr(`{"babysit":{"probeInterval":"30s"}}`),
			want:  hostSettings{ceiling: time.Hour},
			lines: []string{`babysit.probeInterval "30s" is not "off" or a Go duration of at least 1m; the PR probe is off`},
		},
		{
			name: "probe null", body: ptr(`{"babysit":{"probeInterval":null}}`),
			want:  hostSettings{ceiling: time.Hour},
			lines: []string{`babysit.probeInterval null is not "off" or a Go duration of at least 1m; the PR probe is off`},
		},
		{
			name: "both keys invalid log one line each", body: ptr(`{"babysit":{"maxInterval":"x","probeInterval":"y"}}`),
			want: hostSettings{ceiling: time.Hour},
			lines: []string{
				`babysit.maxInterval "x" is not a Go duration of at least 1m; using the 60m default ceiling`,
				`babysit.probeInterval "y" is not "off" or a Go duration of at least 1m; the PR probe is off`,
			},
		},
		{
			name: "keys are matched exactly", body: ptr(`{"babysit":{"MaxInterval":"2h","ProbeInterval":"off"}}`),
			want: defaults,
		},
		{
			name: "malformed JSON", body: ptr(`{"babysit":`),
			want:  hostSettings{ceiling: time.Hour},
			lines: []string{"the fleet config is not valid JSON; " + bothFallBack},
		},
		{
			name: "babysit is not an object", body: ptr(`{"babysit":"2h"}`),
			want:  hostSettings{ceiling: time.Hour},
			lines: []string{"babysit in the fleet config is not an object; " + bothFallBack},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			if tc.body != nil {
				if err := os.WriteFile(path, []byte(*tc.body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			got, lines := readHostSettings(path, base)
			if got != tc.want {
				t.Errorf("settings = %+v, want %+v", got, tc.want)
			}
			if !slices.Equal(lines, tc.lines) {
				t.Errorf("log lines = %q, want %q", lines, tc.lines)
			}
		})
	}
}

// An unreadable fleet file (here a directory, which config.ReadFleet refuses as
// not a regular file) falls back for both keys with one line, and an unresolved
// path ("" when no home is known) keeps the defaults like a missing file.
func TestReadHostSettingsUnreadableAndUnresolved(t *testing.T) {
	got, lines := readHostSettings(t.TempDir(), 15*time.Minute)
	if want := (hostSettings{ceiling: time.Hour}); got != want {
		t.Errorf("unreadable: settings = %+v, want %+v", got, want)
	}
	want := []string{"the fleet config could not be read (the config file is not a regular file); babysit.maxInterval falls back to 60m and babysit.probeInterval to off"}
	if !slices.Equal(lines, want) {
		t.Errorf("unreadable: log lines = %q, want %q", lines, want)
	}

	got, lines = readHostSettings("", 15*time.Minute)
	if want := (hostSettings{ceiling: time.Hour, probe: 2 * time.Minute}); got != want || len(lines) != 0 {
		t.Errorf("unresolved path: settings = %+v lines = %q, want %+v and no lines", got, lines, want)
	}
}

// The production loader reads the file limitsPath resolves (the same fleet
// config the capacity limits come from) against the PR's base interval.
func TestDefaultLoadHostSettingsReadsTheFleetConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"babysit":{"maxInterval":"2h","probeInterval":"off"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	original := limitsPath
	limitsPath = func() string { return path }
	t.Cleanup(func() { limitsPath = original })

	got, lines := defaultLoadHostSettings(15 * time.Minute)
	if want := (hostSettings{ceiling: 2 * time.Hour}); got != want || len(lines) != 0 {
		t.Errorf("settings = %+v lines = %q, want %+v and no lines", got, lines, want)
	}
}

func ptr(s string) *string { return &s }
