package capacity

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadLimitsDefaultsToThree(t *testing.T) {
	for name, content := range map[string]string{
		"empty object":           `{}`,
		"no dispatch block":      `{"automerge":{"enabled":true}}`,
		"dispatch without a cap": `{"dispatch":{"repos":[{"repo":"o/a","dir":"/x"}]}}`,
		"null cap":               `{"dispatch":{"concurrencyCap":null}}`,
		"null dispatch":          `{"dispatch":null}`,
	} {
		t.Run(name, func(t *testing.T) {
			got, err := LoadLimits(writeConfig(t, content))
			if err != nil {
				t.Fatalf("LoadLimits: %v", err)
			}
			if got.Machine != 3 || DefaultMachineCap != 3 {
				t.Fatalf("Machine = %d (default %d), want 3", got.Machine, DefaultMachineCap)
			}
			if _, ok := got.RepoCap("o/a"); ok {
				t.Fatalf("a repo without a cap must have none")
			}
		})
	}
}

func TestLoadLimitsAbsentFileDefaultsToThree(t *testing.T) {
	got, err := LoadLimits(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil || got.Machine != 3 {
		t.Fatalf("LoadLimits(absent) = %+v, %v; want machine 3 and no error", got, err)
	}
}

func TestLoadLimitsReadsMachineAndRepoCaps(t *testing.T) {
	got, err := LoadLimits(writeConfig(t, `{"dispatch":{"concurrencyCap":5,"repos":[
		{"repo":"o/a","dir":"/a","concurrencyCap":1},
		{"repo":"o/b","dir":"/b"},
		{"repo":"o/z","dir":"/z","concurrencyCap":0}]}}`))
	if err != nil {
		t.Fatalf("LoadLimits: %v", err)
	}
	if got.Machine != 5 {
		t.Errorf("Machine = %d, want 5", got.Machine)
	}
	if c, ok := got.RepoCap("o/a"); !ok || c != 1 {
		t.Errorf("RepoCap(o/a) = %d, %v; want 1, true", c, ok)
	}
	if _, ok := got.RepoCap("o/b"); ok {
		t.Errorf("o/b has no repo cap")
	}
	if c, ok := got.RepoCap("o/z"); !ok || c != 0 {
		t.Errorf("RepoCap(o/z) = %d, %v; want 0, true (admit nothing)", c, ok)
	}
}

func TestLimitsEffectiveRepoCapNeverExceedsMachineCap(t *testing.T) {
	l := Limits{Machine: 3, Repos: map[string]int{"o/high": 10, "o/low": 1, "o/zero": 0}}
	for repo, want := range map[string]int{"o/high": 3, "o/low": 1, "o/zero": 0} {
		if got, ok := l.EffectiveRepoCap(repo); !ok || got != want {
			t.Errorf("EffectiveRepoCap(%s) = %d, %v; want %d", repo, got, ok, want)
		}
	}
	if _, ok := l.EffectiveRepoCap("o/none"); ok {
		t.Error("a repo without a cap has no effective cap")
	}
}

func TestLoadLimitsRepoMatchIgnoresCase(t *testing.T) {
	got, err := LoadLimits(writeConfig(t, `{"dispatch":{"repos":[{"repo":"Owner/Repo","concurrencyCap":2}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := got.RepoCap("owner/repo"); !ok || c != 2 {
		t.Fatalf("RepoCap(owner/repo) = %d, %v; want 2, true", c, ok)
	}
}

func TestLoadLimitsMachineCapZeroIsAPauseAndNegativeIsToo(t *testing.T) {
	for _, v := range []string{"0", "-2"} {
		got, err := LoadLimits(writeConfig(t, `{"dispatch":{"concurrencyCap":`+v+`}}`))
		if err != nil || got.Machine != 0 {
			t.Errorf("cap %s: Machine = %d, err %v; want 0 and no error", v, got.Machine, err)
		}
	}
}

func TestLoadLimitsUnreadableConfigIsAnErrorNotADefault(t *testing.T) {
	dir := t.TempDir()
	for name, path := range map[string]string{
		"invalid json":      writeConfig(t, `{"dispatch":`),
		"string cap":        writeConfig(t, `{"dispatch":{"concurrencyCap":"3"}}`),
		"fractional cap":    writeConfig(t, `{"dispatch":{"concurrencyCap":1.5}}`),
		"dispatch not obj":  writeConfig(t, `{"dispatch":[1]}`),
		"repo cap null":     writeConfig(t, `{"dispatch":{"repos":[{"repo":"o/a","concurrencyCap":null}]}}`),
		"repo cap negative": writeConfig(t, `{"dispatch":{"repos":[{"repo":"o/a","concurrencyCap":-1}]}}`),
		"repo cap string":   writeConfig(t, `{"dispatch":{"repos":[{"repo":"o/a","concurrencyCap":"1"}]}}`),
		"directory":         dir,
		"empty path":        "",
		"too large":         writeConfig(t, `{"x":"`+strings.Repeat("a", 2<<20)+`"}`),
	} {
		t.Run(name, func(t *testing.T) {
			got, err := LoadLimits(path)
			if err == nil {
				t.Fatalf("LoadLimits = %+v, nil; want an error", got)
			}
			if path != "" && strings.Contains(err.Error(), path) {
				t.Errorf("error %q leaks the config path", err)
			}
			for _, banned := range []string{" dispatch ", " skip:"} {
				if strings.Contains(err.Error(), banned) {
					t.Errorf("error %q contains %q", err, banned)
				}
			}
		})
	}
}

func TestLoadLimitsInvalidRepoCapNamesTheKey(t *testing.T) {
	_, err := LoadLimits(writeConfig(t, `{"dispatch":{"repos":[{"repo":"o/a","concurrencyCap":-1}]}}`))
	if err == nil || !strings.Contains(err.Error(), "dispatch.repos[].concurrencyCap") {
		t.Fatalf("error = %v; want it to name dispatch.repos[].concurrencyCap", err)
	}
}

func TestLoadLimitsFollowsASymlinkedConfig(t *testing.T) {
	real := writeConfig(t, `{"dispatch":{"concurrencyCap":7}}`)
	link := filepath.Join(t.TempDir(), "config.json")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	got, err := LoadLimits(link)
	if err != nil || got.Machine != 7 {
		t.Fatalf("LoadLimits(symlink) = %+v, %v; want machine 7", got, err)
	}
}

func TestParseRepoCap(t *testing.T) {
	valid := map[string]int{"0": 0, "1": 1, "12": 12}
	for raw, want := range valid {
		got, err := ParseRepoCap(json.RawMessage(raw))
		if err != nil || got == nil || *got != want {
			t.Errorf("ParseRepoCap(%s) = %v, %v; want %d", raw, got, err, want)
		}
	}
	if got, err := ParseRepoCap(nil); err != nil || got != nil {
		t.Errorf("ParseRepoCap(absent) = %v, %v; want nil, nil", got, err)
	}
	for _, raw := range []string{"null", "-1", `"2"`, "1.5", "true", "[1]", "{}"} {
		got, err := ParseRepoCap(json.RawMessage(raw))
		if err == nil || got != nil {
			t.Errorf("ParseRepoCap(%s) = %v, %v; want an error", raw, got, err)
			continue
		}
		if !strings.Contains(err.Error(), "dispatch.repos[].concurrencyCap") {
			t.Errorf("ParseRepoCap(%s) error %q does not name the key", raw, err)
		}
	}
}

// Stricter is the one rule dispatch applies under `--config <alt>`: the lower of
// the two machine caps, and per repo the lower cap, a cap present in only one of
// the two applying as it stands. It is a pure function of two Limits, so the
// rule is pinned here in both directions; the admission tests in internal/dispatch
// drive it through real files.
func TestStricterTakesTheLowerMachineCapInBothDirections(t *testing.T) {
	for _, tc := range []struct{ a, b, want int }{{2, 5, 2}, {5, 2, 2}, {3, 1, 1}, {1, 3, 1}, {3, 3, 3}} {
		if got := Stricter(Limits{Machine: tc.a}, Limits{Machine: tc.b}).Machine; got != tc.want {
			t.Errorf("Stricter(machine %d, machine %d) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestStricterCombinesRepoCapsAsTheMinimumAndKeepsACapPresentInOneSideOnly(t *testing.T) {
	def := Limits{Machine: 5, Repos: map[string]int{"o/a": 2, "o/b": 1}}
	alt := Limits{Machine: 5, Repos: map[string]int{"o/a": 1, "o/c": 1}}
	for name, got := range map[string]Limits{"default, alt": Stricter(def, alt), "alt, default": Stricter(alt, def)} {
		for repo, want := range map[string]int{"o/a": 1, "o/b": 1, "o/c": 1} {
			if c, ok := got.RepoCap(repo); !ok || c != want {
				t.Errorf("%s: RepoCap(%s) = %d, %v; want %d, true", name, repo, c, ok, want)
			}
		}
		if _, ok := got.RepoCap("o/none"); ok {
			t.Errorf("%s: a repo capped in neither file must stay uncapped", name)
		}
		if len(got.Repos) != 3 {
			t.Errorf("%s: Repos = %v, want exactly the union of both files", name, got.Repos)
		}
	}
}

func TestStricterLeavesBothInputsUntouched(t *testing.T) {
	def := Limits{Machine: 5, Repos: map[string]int{"o/a": 2}}
	alt := Limits{Machine: 1, Repos: map[string]int{"o/a": 1, "o/c": 1}}
	_ = Stricter(def, alt)
	if def.Machine != 5 || len(def.Repos) != 1 || def.Repos["o/a"] != 2 {
		t.Errorf("Stricter mutated its first argument: %+v", def)
	}
	if alt.Machine != 1 || len(alt.Repos) != 2 || alt.Repos["o/a"] != 1 {
		t.Errorf("Stricter mutated its second argument: %+v", alt)
	}
}

func TestStricterWithNilRepoMapsDoesNotPanic(t *testing.T) {
	got := Stricter(Limits{Machine: 3}, Limits{Machine: 2, Repos: map[string]int{"o/a": 1}})
	if c, ok := got.RepoCap("o/a"); !ok || c != 1 || got.Machine != 2 {
		t.Fatalf("Stricter = %+v, want machine 2 and o/a capped at 1", got)
	}
	if got := Stricter(Limits{Machine: 3}, Limits{Machine: 3}); got.Machine != 3 || len(got.Repos) != 0 {
		t.Fatalf("Stricter of two bare limits = %+v, want machine 3 and no repo caps", got)
	}
}

func TestStricterAPauseInEitherFileWins(t *testing.T) {
	def := Limits{Machine: 3, Repos: map[string]int{}}
	alt := Limits{Machine: 0, Repos: map[string]int{"o/a": 2}}
	for name, got := range map[string]Limits{"default, alt": Stricter(def, alt), "alt, default": Stricter(alt, def)} {
		if got.Machine != 0 {
			t.Errorf("%s: Machine = %d, want the pause (0)", name, got.Machine)
		}
	}
	zeroRepo := Stricter(Limits{Machine: 3, Repos: map[string]int{"o/a": 0}}, Limits{Machine: 3, Repos: map[string]int{"o/a": 2}})
	if c, ok := zeroRepo.RepoCap("o/a"); !ok || c != 0 {
		t.Errorf("RepoCap(o/a) = %d, %v; a repo pause in one file must win", c, ok)
	}
}

func TestStricterRepoCapAboveTheEffectiveMachineCapIsClamped(t *testing.T) {
	// The alt file allows o/a 4 workers, but the default file's machine cap is 2.
	got := Stricter(Limits{Machine: 2}, Limits{Machine: 5, Repos: map[string]int{"o/a": 4}})
	if c, ok := got.EffectiveRepoCap("o/a"); !ok || c != 2 {
		t.Fatalf("EffectiveRepoCap(o/a) = %d, %v; want the effective machine cap 2", c, ok)
	}
}

// ---- dispatch.repairReserve (#1714) ----------------------------------------

const (
	reserveKey = "dispatch.repairReserve"
	capKey     = "dispatch.concurrencyCap"
)

func TestLoadLimitsRepairReserveDefaultsToZero(t *testing.T) {
	for name, content := range map[string]string{
		"empty object":           `{}`,
		"no dispatch block":      `{"automerge":{"enabled":true}}`,
		"null dispatch":          `{"dispatch":null}`,
		"dispatch without a key": `{"dispatch":{"concurrencyCap":5}}`,
	} {
		t.Run(name, func(t *testing.T) {
			got, err := LoadLimits(writeConfig(t, content))
			if err != nil {
				t.Fatalf("LoadLimits: %v", err)
			}
			if got.RepairReserve != 0 {
				t.Fatalf("RepairReserve = %d, want the default 0", got.RepairReserve)
			}
		})
	}
	got, err := LoadLimits(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil || got.RepairReserve != 0 {
		t.Fatalf("LoadLimits(absent file) = %+v, %v; want reserve 0 and no error", got, err)
	}
}

func TestLoadLimitsReadsTheRepairReserve(t *testing.T) {
	for name, tc := range map[string]struct {
		content          string
		machine, reserve int
	}{
		"below an explicit cap":    {`{"dispatch":{"concurrencyCap":5,"repairReserve":2}}`, 5, 2},
		"one below the cap":        {`{"dispatch":{"concurrencyCap":3,"repairReserve":2}}`, 3, 2},
		"against the default cap":  {`{"dispatch":{"repairReserve":1}}`, DefaultMachineCap, 1},
		"explicit zero":            {`{"dispatch":{"concurrencyCap":3,"repairReserve":0}}`, 3, 0},
		"next to a repo cap":       {`{"dispatch":{"concurrencyCap":4,"repairReserve":1,"repos":[{"repo":"o/a","concurrencyCap":2}]}}`, 4, 1},
		"the pause with a zero":    {`{"dispatch":{"concurrencyCap":0,"repairReserve":0}}`, 0, 0},
		"a negative cap pause too": {`{"dispatch":{"concurrencyCap":-2,"repairReserve":0}}`, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := LoadLimits(writeConfig(t, tc.content))
			if err != nil {
				t.Fatalf("LoadLimits: %v", err)
			}
			if got.Machine != tc.machine || got.RepairReserve != tc.reserve {
				t.Fatalf("LoadLimits = machine %d, reserve %d; want machine %d, reserve %d", got.Machine, got.RepairReserve, tc.machine, tc.reserve)
			}
		})
	}
}

func TestLoadLimitsInvalidRepairReserveNamesTheKeyAndLeaksNoPath(t *testing.T) {
	for name, value := range map[string]string{
		"null":       `null`,
		"negative":   `-1`,
		"fractional": `1.5`,
		"string":     `"1"`,
		"boolean":    `true`,
		"array":      `[1]`,
		"object":     `{}`,
	} {
		t.Run(name, func(t *testing.T) {
			path := writeConfig(t, `{"dispatch":{"concurrencyCap":5,"repairReserve":`+value+`}}`)
			got, err := LoadLimits(path)
			if err == nil {
				t.Fatalf("LoadLimits = %+v, nil; want an error", got)
			}
			if !strings.Contains(err.Error(), reserveKey) {
				t.Errorf("error %q does not name %s", err, reserveKey)
			}
			if strings.Contains(err.Error(), path) {
				t.Errorf("error %q leaks the config path", err)
			}
		})
	}
}

func TestLoadLimitsReserveAtOrAboveTheCapNamesBothKeys(t *testing.T) {
	for name, content := range map[string]string{
		"equal to the cap":                `{"dispatch":{"concurrencyCap":3,"repairReserve":3}}`,
		"above the cap":                   `{"dispatch":{"concurrencyCap":3,"repairReserve":4}}`,
		"equal to a cap of one":           `{"dispatch":{"concurrencyCap":1,"repairReserve":1}}`,
		"equal to the default cap":        `{"dispatch":{"repairReserve":3}}`,
		"above the default cap":           `{"dispatch":{"repairReserve":9}}`,
		"a paused cap with a reserve":     `{"dispatch":{"concurrencyCap":0,"repairReserve":1}}`,
		"a negative cap with a reserve":   `{"dispatch":{"concurrencyCap":-2,"repairReserve":1}}`,
		"a reserve above a repo-capped 4": `{"dispatch":{"concurrencyCap":4,"repairReserve":5,"repos":[{"repo":"o/a","concurrencyCap":1}]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			path := writeConfig(t, content)
			got, err := LoadLimits(path)
			if err == nil {
				t.Fatalf("LoadLimits = %+v, nil; want an error", got)
			}
			for _, key := range []string{reserveKey, capKey} {
				if !strings.Contains(err.Error(), key) {
					t.Errorf("error %q does not name %s", err, key)
				}
			}
			if strings.Contains(err.Error(), path) {
				t.Errorf("error %q leaks the config path", err)
			}
		})
	}
}

func TestParseRepairReserve(t *testing.T) {
	valid := []struct {
		raw     string
		machine int
		want    int
	}{
		{"0", 3, 0},
		{"1", 3, 1},
		{"2", 3, 2},
		{"0", 0, 0},
		{"0", -2, 0},
		{"4", 5, 4},
	}
	for _, tc := range valid {
		got, err := ParseRepairReserve(json.RawMessage(tc.raw), tc.machine)
		if err != nil || got != tc.want {
			t.Errorf("ParseRepairReserve(%s, cap %d) = %d, %v; want %d", tc.raw, tc.machine, got, err, tc.want)
		}
	}
	for _, machine := range []int{0, 1, 3, -2} {
		if got, err := ParseRepairReserve(nil, machine); err != nil || got != 0 {
			t.Errorf("ParseRepairReserve(absent, cap %d) = %d, %v; want 0, nil", machine, got, err)
		}
	}
	for _, raw := range []string{"null", "-1", `"2"`, "1.5", "true", "[1]", "{}"} {
		got, err := ParseRepairReserve(json.RawMessage(raw), 5)
		if err == nil {
			t.Errorf("ParseRepairReserve(%s) = %d, nil; want an error", raw, got)
			continue
		}
		if !strings.Contains(err.Error(), reserveKey) {
			t.Errorf("ParseRepairReserve(%s) error %q does not name %s", raw, err, reserveKey)
		}
	}
	for _, tc := range []struct {
		raw     string
		machine int
	}{{"3", 3}, {"4", 3}, {"1", 1}, {"1", 0}, {"1", -2}} {
		got, err := ParseRepairReserve(json.RawMessage(tc.raw), tc.machine)
		if err == nil {
			t.Errorf("ParseRepairReserve(%s, cap %d) = %d, nil; want an error", tc.raw, tc.machine, got)
			continue
		}
		for _, key := range []string{reserveKey, capKey} {
			if !strings.Contains(err.Error(), key) {
				t.Errorf("ParseRepairReserve(%s, cap %d) error %q does not name %s", tc.raw, tc.machine, err, key)
			}
		}
	}
}

// Stricter keeps the larger of the two reserves, the stricter direction for
// dispatch kinds, in both argument orders (P39 at the unit level).
func TestStricterTakesTheLargerRepairReserveInBothDirections(t *testing.T) {
	for _, tc := range []struct{ a, b, want int }{{0, 1, 1}, {1, 0, 1}, {1, 2, 2}, {2, 1, 2}, {2, 2, 2}, {0, 0, 0}} {
		got := Stricter(Limits{Machine: 5, RepairReserve: tc.a}, Limits{Machine: 5, RepairReserve: tc.b}).RepairReserve
		if got != tc.want {
			t.Errorf("Stricter(reserve %d, reserve %d) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestStricterTakesTheLowerCapAndTheLargerReserveTogetherWithoutValidating(t *testing.T) {
	// Two valid files can combine to a reserve at or above the cap: Stricter
	// validates nothing, so the combination admits no dispatch kind while a repair
	// still has the free slots the cap leaves.
	got := Stricter(Limits{Machine: 2, RepairReserve: 0}, Limits{Machine: 5, RepairReserve: 3})
	if got.Machine != 2 || got.RepairReserve != 3 {
		t.Fatalf("Stricter = machine %d, reserve %d; want machine 2, reserve 3", got.Machine, got.RepairReserve)
	}
}
