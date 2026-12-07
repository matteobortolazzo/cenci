package localmode

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/config"
)

func writeFleet(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

// Content the dispatch loader tolerates and that says nothing about the repo
// being asked about must read as legacy, exactly as a clean config does.
func TestLoadToleratesContentThatDoesNotConcernTheRepo(t *testing.T) {
	for name, body := range map[string]string{
		"top-level null":         `null`,
		"no dispatch block":      `{"automerge":{"enabled":true}}`,
		"dispatch null":          `{"dispatch":null}`,
		"repos missing":          `{"dispatch":{}}`,
		"repos null":             `{"dispatch":{"repos":null}}`,
		"repos empty":            `{"dispatch":{"repos":[]}}`,
		"null entry":             `{"dispatch":{"repos":[null]}}`,
		"blank repo entry":       `{"dispatch":{"repos":[{"repo":"","dir":"/x"},{"repo":"o/other","mode":"pr-only"}]}}`,
		"whitespace repo entry":  `{"dispatch":{"repos":[{"repo":"  ","mode":"off"}]}}`,
		"bad entry for another":  `{"dispatch":{"repos":[{"repo":"o/other","mode":"bogus"}]}}`,
		"duplicate for another":  `{"dispatch":{"repos":[{"repo":"o/other"},{"repo":"O/Other"}]}}`,
		"entry without repo key": `{"dispatch":{"repos":[{"dir":"/x"}]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			index, err := Load(writeFleet(t, body))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if got := index.For("o/r"); got != (Policy{Mode: Legacy}) {
				t.Fatalf("o/r = %+v, want legacy", got)
			}
			if got := Read(writeFleet(t, body), "o/r"); got.WorkHold() != "" || got.MergeHold() != "" {
				t.Fatalf("Read o/r = %+v, held %q", got, got.MergeHold())
			}
		})
	}
}

// Narrowing must not drop an explicit entry: the blank entries around it are
// skipped, the repo's own mode and every other repo's entry still apply.
func TestLoadKeepsExplicitEntriesBesideBlankOnes(t *testing.T) {
	path := writeFleet(t, `{"dispatch":{"repos":[{"repo":"","dir":"/x"},{"repo":"o/r","mode":"pr-only"},null,{"repo":"o/other","mode":"bogus"},{"repo":"o/off","mode":"off"}]}}`)
	index, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := index.For("O/R"); got.Mode != PROnly || got.MergeHold() != "local mode: pr-only" {
		t.Errorf("o/r = %+v", got)
	}
	if got := index.For("o/off"); got.WorkHold() != "local mode off" {
		t.Errorf("o/off = %+v", got)
	}
	if got := index.For("o/other"); !strings.Contains(got.WorkHold(), `invalid local mode "bogus"`) {
		t.Errorf("o/other = %+v", got)
	}
}

// A bad entry for the repo itself still holds it.
func TestLoadHoldsTheRepoWithAnInvalidOwnEntry(t *testing.T) {
	index, err := Load(writeFleet(t, `{"dispatch":{"repos":[{"repo":"o/r","mode":"bogus"}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := index.For("o/r"); !strings.Contains(got.WorkHold(), `invalid local mode "bogus"`) {
		t.Fatalf("o/r = %+v", got)
	}
}

// A file whose structure cannot be attributed (the dispatch loader refuses it
// too) leaves this repo's mode unknowable: Read fails closed and names the
// specific cause, one distinct marker per failure class.
func TestReadFailsClosedWithASpecificReasonWhenTheFileCannotBeRead(t *testing.T) {
	oversize := writeFleet(t, `{"pad":"`+strings.Repeat("x", config.MaxFleetBytes)+`"}`)
	dir := t.TempDir()
	for name, tc := range map[string]struct{ path, cause string }{
		"missing path":    {"", "unresolved fleet config path"},
		"invalid JSON":    {writeFleet(t, `{`), "not valid JSON"},
		"top-level array": {writeFleet(t, `[]`), "not valid JSON"},
		"oversize":        {oversize, "over the size bound"},
		"directory":       {dir, "not a regular file"},
		"dispatch string": {writeFleet(t, `{"dispatch":"x"}`), "dispatch is not an object"},
		"repos string":    {writeFleet(t, `{"dispatch":{"repos":"x"}}`), "dispatch.repos is not an array"},
		"entry string":    {writeFleet(t, `{"dispatch":{"repos":["x"]}}`), "dispatch.repos is not an array"},
		"repo not string": {writeFleet(t, `{"dispatch":{"repos":[{"repo":5}]}}`), "dispatch.repos is not an array"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(tc.path); err == nil {
				t.Fatal("Load accepted an unreadable config")
			}
			got := Read(tc.path, "o/r")
			if got.Mode != Off || !strings.HasPrefix(got.Invalid, "local mode config unreadable: ") || !strings.Contains(got.Invalid, tc.cause) {
				t.Fatalf("Read = %+v, want an unreadable reason containing %q", got, tc.cause)
			}
			if got.WorkHold() == "" || got.MergeHold() == "" {
				t.Fatalf("an unreadable config must hold work and merge: %+v", got)
			}
		})
	}
}

// No config file at all is the supported legacy profile.
func TestReadMissingConfigIsLegacy(t *testing.T) {
	got := Read(filepath.Join(t.TempDir(), "absent.json"), "o/r")
	if got != (Policy{Mode: Legacy}) {
		t.Fatalf("Read = %+v", got)
	}
}

func TestStageSelectionDoesNotOverrideLocalMergeMode(t *testing.T) {
	path := writeFleet(t, `{"dispatch":{"repos":[
		{"repo":"o/eligible","mode":"eligible-automerge","planAgent":"codex","implementAgent":"claude"},
		{"repo":"o/pr","mode":"pr-only","planAgent":"codex","implementAgent":"claude"},
		{"repo":"o/off","mode":"off","planAgent":"codex","implementAgent":"claude"},
		{"repo":"o/legacy","mode":"eligible-automerge","agent":"codex"},
		{"repo":"o/bad","mode":"eligible-automerge","planAgent":null}
	]}}`)
	index, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ repo, mergeHold string }{
		{"eligible", ""},
		{"pr", "local mode: pr-only"},
		{"off", "local mode off"},
		{"legacy", "codex unattended handoff unverified"},
		{"bad", "invalid local planning agent (expected claude or codex)"},
	} {
		t.Run(tc.repo, func(t *testing.T) {
			p := index.For("o/" + tc.repo)
			if got := p.MergeHold(); got != tc.mergeHold {
				t.Fatalf("merge hold = %q, want %q", got, tc.mergeHold)
			}
		})
	}
}
