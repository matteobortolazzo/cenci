package localmode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/config"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/setupdefaults"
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

// ReadSession (#1711) is the lenient read of repos[].session the detached
// supervisor uses to find the enrolled tmux session. Anything it cannot say for
// certain is "", which means "no enrolled session", never a guess.
func TestReadSession(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		repo string
		want string
	}{
		"present":                    {`{"dispatch":{"repos":[{"repo":"o/r","session":"main"}]}}`, "o/r", "main"},
		"trimmed":                    {`{"dispatch":{"repos":[{"repo":"o/r","session":"  main \t"}]}}`, "o/r", "main"},
		"repo matched ignoring case": {`{"dispatch":{"repos":[{"repo":"O/R","session":"main"}]}}`, "o/r", "main"},
		"beside other repos":         {`{"dispatch":{"repos":[{"repo":"o/other","session":"x"},{"repo":"o/r","session":"main"},{"repo":"","session":"y"},null]}}`, "o/r", "main"},
		"absent field":               {`{"dispatch":{"repos":[{"repo":"o/r","mode":"pr-only"}]}}`, "o/r", ""},
		"blank session":              {`{"dispatch":{"repos":[{"repo":"o/r","session":"   "}]}}`, "o/r", ""},
		"repo not listed":            {`{"dispatch":{"repos":[{"repo":"o/other","session":"x"}]}}`, "o/r", ""},
		"duplicate entry":            {`{"dispatch":{"repos":[{"repo":"o/r","session":"a"},{"repo":"O/R","session":"b"}]}}`, "o/r", ""},
		"duplicate with one blank":   {`{"dispatch":{"repos":[{"repo":"o/r","session":"a"},{"repo":"o/r"}]}}`, "o/r", ""},
		"session null":               {`{"dispatch":{"repos":[{"repo":"o/r","session":null}]}}`, "o/r", ""},
		"session number":             {`{"dispatch":{"repos":[{"repo":"o/r","session":5}]}}`, "o/r", ""},
		"session object":             {`{"dispatch":{"repos":[{"repo":"o/r","session":{"a":1}}]}}`, "o/r", ""},
		"no dispatch block":          {`{"automerge":{"enabled":true}}`, "o/r", ""},
		"repos null":                 {`{"dispatch":{"repos":null}}`, "o/r", ""},
		"repos not an array":         {`{"dispatch":{"repos":"x"}}`, "o/r", ""},
		"invalid JSON":               {`{`, "o/r", ""},
		"top-level null":             {`null`, "o/r", ""},
	} {
		t.Run(name, func(t *testing.T) {
			if got := ReadSession(writeFleet(t, tc.body), tc.repo); got != tc.want {
				t.Fatalf("ReadSession = %q, want %q", got, tc.want)
			}
		})
	}
}

// An unresolved, missing or unreadable file names no enrolled session either.
func TestReadSessionUnreadableFileIsEmpty(t *testing.T) {
	for name, path := range map[string]string{
		"unresolved path": "",
		"missing file":    filepath.Join(t.TempDir(), "absent.json"),
		"directory":       t.TempDir(),
	} {
		t.Run(name, func(t *testing.T) {
			if got := ReadSession(path, "o/r"); got != "" {
				t.Fatalf("ReadSession = %q, want empty", got)
			}
		})
	}
}

// ReadDir (#1938) is the lenient read of repos[].dir the babysit recovery scan uses
// to find the enrolled checkout. It shares ReadSession's one-entry rule: anything it
// cannot say for certain is "", and only an absolute path counts.
func TestReadDir(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		repo string
		want string
	}{
		"present absolute":           {`{"dispatch":{"repos":[{"repo":"o/r","dir":"/work/o-r"}]}}`, "o/r", "/work/o-r"},
		"trimmed":                    {`{"dispatch":{"repos":[{"repo":"o/r","dir":"  /work/o-r \t"}]}}`, "o/r", "/work/o-r"},
		"repo matched ignoring case": {`{"dispatch":{"repos":[{"repo":"O/R","dir":"/work/o-r"}]}}`, "o/r", "/work/o-r"},
		"beside other repos":         {`{"dispatch":{"repos":[{"repo":"o/other","dir":"/work/x"},{"repo":"o/r","dir":"/work/o-r"},{"repo":"","dir":"/work/y"},null]}}`, "o/r", "/work/o-r"},
		"relative dir":               {`{"dispatch":{"repos":[{"repo":"o/r","dir":"work/o-r"}]}}`, "o/r", ""},
		"absent field":               {`{"dispatch":{"repos":[{"repo":"o/r","mode":"pr-only"}]}}`, "o/r", ""},
		"blank dir":                  {`{"dispatch":{"repos":[{"repo":"o/r","dir":"   "}]}}`, "o/r", ""},
		"repo not listed":            {`{"dispatch":{"repos":[{"repo":"o/other","dir":"/work/x"}]}}`, "o/r", ""},
		"duplicate entry":            {`{"dispatch":{"repos":[{"repo":"o/r","dir":"/work/a"},{"repo":"O/R","dir":"/work/b"}]}}`, "o/r", ""},
		"duplicate with one blank":   {`{"dispatch":{"repos":[{"repo":"o/r","dir":"/work/a"},{"repo":"o/r"}]}}`, "o/r", ""},
		"dir null":                   {`{"dispatch":{"repos":[{"repo":"o/r","dir":null}]}}`, "o/r", ""},
		"dir number":                 {`{"dispatch":{"repos":[{"repo":"o/r","dir":5}]}}`, "o/r", ""},
		"dir object":                 {`{"dispatch":{"repos":[{"repo":"o/r","dir":{"a":1}}]}}`, "o/r", ""},
		"no dispatch block":          {`{"automerge":{"enabled":true}}`, "o/r", ""},
		"repos null":                 {`{"dispatch":{"repos":null}}`, "o/r", ""},
		"repos not an array":         {`{"dispatch":{"repos":"x"}}`, "o/r", ""},
		"invalid JSON":               {`{`, "o/r", ""},
		"top-level null":             {`null`, "o/r", ""},
	} {
		t.Run(name, func(t *testing.T) {
			if got := ReadDir(writeFleet(t, tc.body), tc.repo); got != tc.want {
				t.Fatalf("ReadDir = %q, want %q", got, tc.want)
			}
		})
	}
}

// An unresolved, missing or unreadable file names no enrolled directory either.
func TestReadDirUnreadableFileIsEmpty(t *testing.T) {
	for name, path := range map[string]string{
		"unresolved path": "",
		"missing file":    filepath.Join(t.TempDir(), "absent.json"),
		"directory":       t.TempDir(),
	} {
		t.Run(name, func(t *testing.T) {
			if got := ReadDir(path, "o/r"); got != "" {
				t.Fatalf("ReadDir = %q, want empty", got)
			}
		})
	}
}

// The decisions the shared defaults give localmode (#1809): an omitted value, an
// explicit denial, a legacy alias and a value setup would accept but localmode
// holds.
func TestParseSetupDefaultDecisions(t *testing.T) {
	raw := func(s string) json.RawMessage { return json.RawMessage(s) }
	for name, tc := range map[string]struct {
		mode, agent, plan json.RawMessage
		wantMode          string
		wantAgent         string
		wantHold          string
	}{
		"omitted agent takes the default": {raw(`"pr-only"`), nil, nil, setupdefaults.ModePROnly, setupdefaults.DefaultAgent, ""},
		"explicit off denies":             {raw(`"off"`), nil, nil, setupdefaults.ModeOff, setupdefaults.DefaultAgent, "local mode off"},
		"legacy entry with no mode":       {nil, nil, nil, setupdefaults.UnsetEnrollmentMode, "", ""},
		"inherit is not a local agent":    {raw(`"pr-only"`), raw(`"inherit"`), nil, setupdefaults.ModeOff, "", `invalid local agent "inherit"`},
		"inherit is not a stage agent":    {raw(`"pr-only"`), nil, raw(`"inherit"`), setupdefaults.ModeOff, setupdefaults.DefaultAgent, "invalid local planning agent (expected claude or codex)"},
	} {
		t.Run(name, func(t *testing.T) {
			p := Parse(tc.mode, tc.agent, tc.plan)
			if p.Mode != tc.wantMode || p.Agent != tc.wantAgent || p.WorkHold() != tc.wantHold {
				t.Fatalf("Parse = %+v (hold %q), want mode %q agent %q hold %q", p, p.WorkHold(), tc.wantMode, tc.wantAgent, tc.wantHold)
			}
		})
	}
	if got := (Index{}).For("o/unknown"); got != (Policy{Mode: setupdefaults.UnsetEnrollmentMode}) {
		t.Fatalf("an unknown repo = %+v, want the unset-enrollment mode", got)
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
