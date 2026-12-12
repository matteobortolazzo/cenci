package dispatch

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// -- #1708: ResolveGeneratedPaths (generatedpaths.go) -----------------------
//
// Same shape as the #1621 sensitive-exemptions tests: every case drives real
// temporary repos (a bare origin and a clone of it) through
// resolveGeneratedPathsAt, with only the default-branch metadata seam, the
// fetch seam and the timeout seam stubbed. Assertions target the classified
// status, the globs, the ignored count, the confirmed ref and the marshaled
// JSON, never how many git commands ran.

// The bare-origin-plus-clone fixture (sensitiveExemptRemote) and its repo key
// (sensitiveExemptRepo) are the #1621 test helpers: they only place a config
// file at .cenci/config.json on the remote main, whatever key it carries.

// generatedPathsConfig wraps a glob array literal in the committed config shape.
func generatedPathsConfig(array string) string {
	return `{"sizing":{"generatedPaths":` + array + `}}`
}

// generatedPathsKeys is the pinned top-level JSON key set of the result.
var generatedPathsKeys = []string{"detail", "globs", "ignored", "ref", "status"}

// assertGeneratedPathsJSON marshals got and checks the contract that holds for
// every status: exactly the five documented keys, globs an array (never null),
// and want's status and globs.
func assertGeneratedPathsJSON(t *testing.T, got GeneratedPaths, wantStatus GeneratedPathsStatus, wantGlobs []string) {
	t.Helper()
	data, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("unmarshal %s: %v", data, err)
	}
	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if !reflect.DeepEqual(keys, generatedPathsKeys) {
		t.Errorf("JSON keys = %v, want %v (%s)", keys, generatedPathsKeys, data)
	}
	if string(raw["globs"]) == "null" {
		t.Errorf("globs marshaled as null, want an array (%s)", data)
	}
	if got.Status != wantStatus {
		t.Errorf("status = %q, want %q (detail %q)", got.Status, wantStatus, got.Detail)
	}
	if wantGlobs == nil {
		wantGlobs = []string{}
	}
	if !reflect.DeepEqual(got.Globs, wantGlobs) {
		t.Errorf("globs = %#v, want %#v", got.Globs, wantGlobs)
	}
}

func TestGeneratedPaths_AbsentKeyIsAbsent(t *testing.T) {
	cases := map[string]string{
		"no sizing block":       `{"planning":{"autonomy":"lean"}}`,
		"sizing without key":    `{"sizing":{"other":1}}`,
		"empty sizing block":    `{"sizing":{}}`,
		"empty config object":   `{}`,
		"only the exempt key":   `{"security":{"sensitivePathExemptions":["docs/*"]}}`,
		"key under wrong block": `{"automerge":{"generatedPaths":["go.sum"]}}`,
	}
	for name, config := range cases {
		t.Run(name, func(t *testing.T) {
			local, bare := sensitiveExemptRemote(t, config)
			got := resolveGeneratedPathsAt(local, sensitiveExemptRepo)
			assertGeneratedPathsJSON(t, got, GeneratedPathsAbsent, nil)
			if got.Ref != bareBranchOID(t, bare, "main") {
				t.Errorf("ref = %q, want the remote main tip %q", got.Ref, bareBranchOID(t, bare, "main"))
			}
			if got.Ignored != 0 {
				t.Errorf("ignored = %d, want 0", got.Ignored)
			}
		})
	}
}

// TestGeneratedPaths_MissingConfigFileIsAbsent: no .cenci/config.json on the
// default branch at all.
func TestGeneratedPaths_MissingConfigFileIsAbsent(t *testing.T) {
	local, bare := sensitiveExemptRemote(t, "")
	got := resolveGeneratedPathsAt(local, sensitiveExemptRepo)
	assertGeneratedPathsJSON(t, got, GeneratedPathsAbsent, nil)
	if got.Ref != bareBranchOID(t, bare, "main") {
		t.Errorf("ref = %q, want the remote main tip", got.Ref)
	}
}

func TestGeneratedPaths_ValidKeyIsOK(t *testing.T) {
	local, bare := sensitiveExemptRemote(t, generatedPathsConfig(`["go.sum","docs/api/"]`))
	got := resolveGeneratedPathsAt(local, sensitiveExemptRepo)
	assertGeneratedPathsJSON(t, got, GeneratedPathsOK, []string{"go.sum", "docs/api/"})
	if got.Ignored != 0 {
		t.Errorf("ignored = %d, want 0", got.Ignored)
	}
	if got.Ref != bareBranchOID(t, bare, "main") {
		t.Errorf("ref = %q, want the remote main tip", got.Ref)
	}
	if got.Detail != "" {
		t.Errorf("detail = %q, want empty on ok", got.Detail)
	}
}

// TestGeneratedPaths_EmptyArrayIsOKAndEmpty: identical in effect to an absent
// key, but reported as ok.
func TestGeneratedPaths_EmptyArrayIsOKAndEmpty(t *testing.T) {
	local, _ := sensitiveExemptRemote(t, generatedPathsConfig(`[]`))
	got := resolveGeneratedPathsAt(local, sensitiveExemptRepo)
	assertGeneratedPathsJSON(t, got, GeneratedPathsOK, nil)
}

// TestGeneratedPaths_MalformedKeyIsMalformed (P16): a value that is not an
// array of strings, an explicit null, a non-object sizing block or an
// unparseable file all fail closed as malformed, and the marshaled result never
// echoes the config's other content.
func TestGeneratedPaths_MalformedKeyIsMalformed(t *testing.T) {
	cases := []struct{ name, config string }{
		{"string instead of array", `{"sizing":{"generatedPaths":"go.sum"}}`},
		{"object instead of array", `{"sizing":{"generatedPaths":{"a":1}}}`},
		{"number instead of array", `{"sizing":{"generatedPaths":7}}`},
		{"number element", `{"sizing":{"generatedPaths":["go.sum",7]}}`},
		{"null element", `{"sizing":{"generatedPaths":[null]}}`},
		{"nested array element", `{"sizing":{"generatedPaths":[["go.sum"]]}}`},
		{"explicit null key", `{"sizing":{"generatedPaths":null}}`},
		{"sizing is a string", `{"sizing":"SECRET-VALUE"}`},
		{"sizing is an array", `{"sizing":["SECRET-VALUE"]}`},
		{"sizing is null", `{"sizing":null}`},
		{"not JSON", `{"sizing": SECRET-VALUE`},
		{"top level array", `["SECRET-VALUE"]`},
		{"top level null", `null`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			local, bare := sensitiveExemptRemote(t, c.config)
			got := resolveGeneratedPathsAt(local, sensitiveExemptRepo)
			assertGeneratedPathsJSON(t, got, GeneratedPathsMalformed, nil)
			if got.Detail == "" {
				t.Error("detail is empty, want the failure class")
			}
			if got.Ref != bareBranchOID(t, bare, "main") {
				t.Errorf("ref = %q, want the remote main tip (the tip was read)", got.Ref)
			}
			data, _ := json.Marshal(got)
			if strings.Contains(string(data), "SECRET-VALUE") {
				t.Errorf("JSON echoes config content: %s", data)
			}
		})
	}
}

// TestGeneratedPaths_MalformedElementDropsValidSiblings: one bad element
// poisons the whole key -- no partial glob list survives, and nothing is
// counted as ignored.
func TestGeneratedPaths_MalformedElementDropsValidSiblings(t *testing.T) {
	local, _ := sensitiveExemptRemote(t, generatedPathsConfig(`["go.sum","*",7]`))
	got := resolveGeneratedPathsAt(local, sensitiveExemptRepo)
	assertGeneratedPathsJSON(t, got, GeneratedPathsMalformed, nil)
	if got.Ignored != 0 {
		t.Errorf("ignored = %d, want 0 for a malformed key", got.Ignored)
	}
}

// TestGeneratedPaths_WrongCaseKeyIsAbsent: the key lookup is exact, so
// encoding/json's case-insensitive struct matching can never recognize a
// wrong-case key.
func TestGeneratedPaths_WrongCaseKeyIsAbsent(t *testing.T) {
	cases := map[string]string{
		"wrong-case key":   `{"sizing":{"GeneratedPaths":["go.sum"]}}`,
		"upper-case key":   `{"sizing":{"GENERATEDPATHS":["go.sum"]}}`,
		"wrong-case block": `{"Sizing":{"generatedPaths":["go.sum"]}}`,
	}
	for name, config := range cases {
		t.Run(name, func(t *testing.T) {
			local, _ := sensitiveExemptRemote(t, config)
			assertGeneratedPathsJSON(t, resolveGeneratedPathsAt(local, sensitiveExemptRepo), GeneratedPathsAbsent, nil)
		})
	}
}

// TestGeneratedPaths_StarOnlyAndEmptyEntriesAreIgnored (P17): an entry made
// only of `*` (or empty) would match every path, so it is dropped and counted,
// never returned.
func TestGeneratedPaths_StarOnlyAndEmptyEntriesAreIgnored(t *testing.T) {
	local, _ := sensitiveExemptRemote(t, generatedPathsConfig(`["*","**","","go.sum"]`))
	got := resolveGeneratedPathsAt(local, sensitiveExemptRepo)
	assertGeneratedPathsJSON(t, got, GeneratedPathsOK, []string{"go.sum"})
	if got.Ignored != 3 {
		t.Errorf("ignored = %d, want 3 (*, **, empty)", got.Ignored)
	}
}

func TestGeneratedPaths_AllIgnoredIsOKWithEmptyList(t *testing.T) {
	local, _ := sensitiveExemptRemote(t, generatedPathsConfig(`["*","**"]`))
	got := resolveGeneratedPathsAt(local, sensitiveExemptRepo)
	assertGeneratedPathsJSON(t, got, GeneratedPathsOK, nil)
	if got.Ignored != 2 {
		t.Errorf("ignored = %d, want 2", got.Ignored)
	}
}

// TestGeneratedPaths_StarWithOtherCharactersIsKept: only an entry made solely
// of `*` is dropped; `*.lock` and `a*` keep their literal part.
func TestGeneratedPaths_StarWithOtherCharactersIsKept(t *testing.T) {
	local, _ := sensitiveExemptRemote(t, generatedPathsConfig(`["*.lock","gen/*"]`))
	got := resolveGeneratedPathsAt(local, sensitiveExemptRepo)
	assertGeneratedPathsJSON(t, got, GeneratedPathsOK, []string{"*.lock", "gen/*"})
	if got.Ignored != 0 {
		t.Errorf("ignored = %d, want 0", got.Ignored)
	}
}

// TestGeneratedPaths_WorkingTreeEditIsNotRead (P18): an uncommitted local edit
// can never declare generated paths.
func TestGeneratedPaths_WorkingTreeEditIsNotRead(t *testing.T) {
	local, bare := sensitiveExemptRemote(t, "")
	path := filepath.Join(local, ".cenci", "config.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(generatedPathsConfig(`["go.sum"]`)), 0o644); err != nil {
		t.Fatal(err)
	}
	got := resolveGeneratedPathsAt(local, sensitiveExemptRepo)
	assertGeneratedPathsJSON(t, got, GeneratedPathsAbsent, nil)
	if got.Ref != bareBranchOID(t, bare, "main") {
		t.Errorf("ref = %q, want the remote main tip", got.Ref)
	}
}

// TestGeneratedPaths_LocalUnpushedCommitIsNotRead (P18): a local commit the
// remote never saw can never declare generated paths either; the read is at the
// OID ls-remote reported, not at local HEAD or a local ref.
func TestGeneratedPaths_LocalUnpushedCommitIsNotRead(t *testing.T) {
	local, bare := sensitiveExemptRemote(t, "")
	commitFile(t, local, ".cenci/config.json", generatedPathsConfig(`["go.sum"]`))
	got := resolveGeneratedPathsAt(local, sensitiveExemptRepo)
	assertGeneratedPathsJSON(t, got, GeneratedPathsAbsent, nil)
	if got.Ref == gitTest(t, local, "rev-parse", "HEAD") {
		t.Errorf("ref = local HEAD %q, want the remote main tip", got.Ref)
	}
	if got.Ref != bareBranchOID(t, bare, "main") {
		t.Errorf("ref = %q, want the remote main tip %q", got.Ref, bareBranchOID(t, bare, "main"))
	}
}

// TestGeneratedPaths_StaleTrackingRefIsNotTrusted: the remote's current tip
// carries the key, the clone's own tracking ref and HEAD predate it. The read
// still follows the tip ls-remote reports (fetching it first).
func TestGeneratedPaths_StaleTrackingRefIsNotTrusted(t *testing.T) {
	mainSyncGitEnv(t)
	local, bare := initBareOriginAndLocalOn(t, "main")
	pushFileOn(t, bare, "main", ".cenci/config.json", generatedPathsConfig(`["go.sum"]`))
	got := resolveGeneratedPathsAt(local, sensitiveExemptRepo)
	assertGeneratedPathsJSON(t, got, GeneratedPathsOK, []string{"go.sum"})
	if got.Ref != bareBranchOID(t, bare, "main") {
		t.Errorf("ref = %q, want the remote main tip", got.Ref)
	}
}

// TestGeneratedPaths_UnreachableRemoteIsUnconfirmed (P19): the detail carries
// the failure class only, never the remote's location.
func TestGeneratedPaths_UnreachableRemoteIsUnconfirmed(t *testing.T) {
	local, _ := sensitiveExemptRemote(t, generatedPathsConfig(`["go.sum"]`))
	gone := filepath.Join(t.TempDir(), "no-such-remote-marker")
	gitTest(t, local, "remote", "set-url", "origin", gone)

	got := resolveGeneratedPathsAt(local, sensitiveExemptRepo)
	assertGeneratedPathsJSON(t, got, GeneratedPathsUnconfirmed, nil)
	if got.Ref != "" {
		t.Errorf("ref = %q, want empty for an unconfirmed result", got.Ref)
	}
	if got.Detail == "" {
		t.Error("detail is empty, want the failure class")
	}
	if strings.Contains(got.Detail, "no-such-remote-marker") {
		t.Errorf("detail %q echoes the remote location", got.Detail)
	}
}

// TestGeneratedPaths_FetchFailureIsUnconfirmed: a confirmed commit that is
// missing locally and cannot be fetched confirms nothing.
func TestGeneratedPaths_FetchFailureIsUnconfirmed(t *testing.T) {
	mainSyncGitEnv(t)
	local, bare := initBareOriginAndLocalOn(t, "main")
	pushFileOn(t, bare, "main", ".cenci/config.json", generatedPathsConfig(`["go.sum"]`))
	calls := stubSensitiveExemptFetch(t, func(string, string) error { return fmt.Errorf("boom") })

	got := resolveGeneratedPathsAt(local, sensitiveExemptRepo)
	assertGeneratedPathsJSON(t, got, GeneratedPathsUnconfirmed, nil)
	if got.Detail == "" {
		t.Error("detail is empty, want the failure class")
	}
	if *calls != 1 {
		t.Errorf("fetch calls = %d, want exactly 1 (bounded)", *calls)
	}
}

// TestGeneratedPaths_MetadataFailureIsUnreadable (P19): the default-branch name
// is the metadata read's alone; a failed, empty or invalid name resolves
// nothing.
func TestGeneratedPaths_MetadataFailureIsUnreadable(t *testing.T) {
	local, _ := sensitiveExemptRemote(t, generatedPathsConfig(`["go.sum"]`))
	cases := []struct {
		name string
		fn   func(string) (string, error)
	}{
		{"metadata read fails", func(string) (string, error) { return "", fmt.Errorf("gh api failed") }},
		{"empty name", func(string) (string, error) { return "", nil }},
		{"invalid name", func(string) (string, error) { return "bad..name", nil }},
		{"option-shaped name", func(string) (string, error) { return "--upload-pack=x", nil }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			stubDefaultBranch(t, c.fn)
			got := resolveGeneratedPathsAt(local, sensitiveExemptRepo)
			assertGeneratedPathsJSON(t, got, GeneratedPathsUnreadable, nil)
			if got.Detail == "" {
				t.Error("detail is empty, want the failure class")
			}
		})
	}
}

// TestGeneratedPaths_ReadFailuresAreUnreadable: a committed file git cannot
// list or show is unreadable, never an empty (absent or malformed) result.
func TestGeneratedPaths_ReadFailuresAreUnreadable(t *testing.T) {
	cases := []struct{ name, shim, detail string }{
		{"ls-tree fails", `case " $* " in *" ls-tree "*) exit 1;; esac`, "git ls-tree failed"},
		{"show fails", `case " $* " in *" show "*) exit 1;; esac`, "git show failed"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			local, _ := sensitiveExemptRemote(t, generatedPathsConfig(`["go.sum"]`))
			installGitShim(t, c.shim)
			got := resolveGeneratedPathsAt(local, sensitiveExemptRepo)
			assertGeneratedPathsJSON(t, got, GeneratedPathsUnreadable, nil)
			if !strings.Contains(got.Detail, c.detail) {
				t.Errorf("detail = %q, want it to name %q", got.Detail, c.detail)
			}
		})
	}
}

// TestGeneratedPaths_ReplaceRefCannotRedirectTheRead: a refs/replace/* entry
// that swaps the confirmed tip for a commit declaring globs must never change
// what the resolver reads (the shared tip reader runs every git call with
// --no-replace-objects).
func TestGeneratedPaths_ReplaceRefCannotRedirectTheRead(t *testing.T) {
	local, bare := sensitiveExemptRemote(t, "")
	tip := bareBranchOID(t, bare, "main")
	commitFile(t, local, ".cenci/config.json", generatedPathsConfig(`["go.sum"]`))
	other := gitTest(t, local, "rev-parse", "HEAD")
	gitTest(t, local, "replace", tip, other)
	if got := gitTest(t, local, "show", tip+":.cenci/config.json"); !strings.Contains(got, "go.sum") {
		t.Fatalf("precondition: the replace ref should redirect an ordinary read, got %q", got)
	}

	got := resolveGeneratedPathsAt(local, sensitiveExemptRepo)
	assertGeneratedPathsJSON(t, got, GeneratedPathsAbsent, nil)
	if got.Ref != tip {
		t.Errorf("ref = %q, want the confirmed remote tip %q", got.Ref, tip)
	}
}

// TestGeneratedPaths_NonGitDirIsUnreadable (P19).
func TestGeneratedPaths_NonGitDirIsUnreadable(t *testing.T) {
	mainSyncGitEnv(t)
	got := ResolveGeneratedPaths(t.TempDir())
	assertGeneratedPathsJSON(t, got, GeneratedPathsUnreadable, nil)
	if got.Ref != "" {
		t.Errorf("ref = %q, want empty", got.Ref)
	}
	if got.Detail == "" {
		t.Error("detail is empty, want the failure class")
	}
}

// TestGeneratedPaths_NoOriginIsUnreadable: the metadata read is never
// attempted for a repo with no identity.
func TestGeneratedPaths_NoOriginIsUnreadable(t *testing.T) {
	mainSyncGitEnv(t)
	dir := t.TempDir()
	gitTest(t, dir, "init", "-b", "main")
	stubDefaultBranch(t, func(string) (string, error) {
		t.Error("default branch metadata read for a repo with no origin")
		return "main", nil
	})
	assertGeneratedPathsJSON(t, ResolveGeneratedPaths(dir), GeneratedPathsUnreadable, nil)
}
