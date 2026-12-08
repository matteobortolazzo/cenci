package dispatch

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

// -- #1621: ResolveSensitiveExemptions (sensitiveexempt.go) -----------------
//
// Every test drives real temporary repos: a bare origin, a clone of it, and a
// pass through resolveSensitiveExemptionsAt (or ResolveSensitiveExemptions for
// the identity classes). Only the default-branch metadata seam, the fetch seam
// and the timeout seam are stubbed. Assertions target the classified status,
// the exemptions, the ignored count, the confirmed ref and the marshaled JSON,
// never how many git commands ran.

const sensitiveExemptRepo = "o/r"

// sensitiveExemptConfig wraps an exemption array literal in the committed
// config shape.
func sensitiveExemptConfig(array string) string {
	return `{"security":{"sensitivePathExemptions":` + array + `}}`
}

// sensitiveExemptRemote builds a bare origin whose main carries config at
// .cenci/config.json (no file when config is ""), plus a clone that has
// already fetched it, so the confirmed OID is present locally.
func sensitiveExemptRemote(t *testing.T, config string) (local, bare string) {
	t.Helper()
	mainSyncGitEnv(t)
	local, bare = initBareOriginAndLocalOn(t, "main")
	if config != "" {
		pushFileOn(t, bare, "main", ".cenci/config.json", config)
	}
	gitTest(t, local, "fetch", "origin")
	return local, bare
}

// sensitiveExemptKeys is the pinned top-level JSON key set of the result.
var sensitiveExemptKeys = []string{"detail", "exemptions", "ignored", "ref", "status"}

// assertExemptionJSON marshals got and checks the contract that holds for
// every status: exactly the five documented keys, exemptions an array (never
// null), and want's status and exemptions.
func assertExemptionJSON(t *testing.T, got SensitiveExemptions, wantStatus SensitiveExemptStatus, wantExemptions []string) {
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
	if !reflect.DeepEqual(keys, sensitiveExemptKeys) {
		t.Errorf("JSON keys = %v, want %v (%s)", keys, sensitiveExemptKeys, data)
	}
	if string(raw["exemptions"]) == "null" {
		t.Errorf("exemptions marshaled as null, want an array (%s)", data)
	}
	if got.Status != wantStatus {
		t.Errorf("status = %q, want %q (detail %q)", got.Status, wantStatus, got.Detail)
	}
	if wantExemptions == nil {
		wantExemptions = []string{}
	}
	if !reflect.DeepEqual(got.Exemptions, wantExemptions) {
		t.Errorf("exemptions = %#v, want %#v", got.Exemptions, wantExemptions)
	}
}

func TestSensitiveExempt_AbsentKeyIsAbsent(t *testing.T) {
	local, bare := sensitiveExemptRemote(t, `{"planning":{"autonomy":"lean"}}`)
	got := resolveSensitiveExemptionsAt(local, sensitiveExemptRepo)
	assertExemptionJSON(t, got, SensitiveExemptAbsent, nil)
	if got.Ref != bareBranchOID(t, bare, "main") {
		t.Errorf("ref = %q, want the remote main tip %q", got.Ref, bareBranchOID(t, bare, "main"))
	}
	if got.Ignored != 0 {
		t.Errorf("ignored = %d, want 0", got.Ignored)
	}
}

// TestSensitiveExempt_MissingConfigFileIsAbsent: edge case 3 -- no
// .cenci/config.json on the default branch at all.
func TestSensitiveExempt_MissingConfigFileIsAbsent(t *testing.T) {
	local, bare := sensitiveExemptRemote(t, "")
	got := resolveSensitiveExemptionsAt(local, sensitiveExemptRepo)
	assertExemptionJSON(t, got, SensitiveExemptAbsent, nil)
	if got.Ref != bareBranchOID(t, bare, "main") {
		t.Errorf("ref = %q, want the remote main tip", got.Ref)
	}
}

func TestSensitiveExempt_ValidKeyIsOK(t *testing.T) {
	local, bare := sensitiveExemptRemote(t, sensitiveExemptConfig(`["docs/lessons/*"]`))
	got := resolveSensitiveExemptionsAt(local, sensitiveExemptRepo)
	assertExemptionJSON(t, got, SensitiveExemptOK, []string{"docs/lessons/*"})
	if got.Ignored != 0 {
		t.Errorf("ignored = %d, want 0", got.Ignored)
	}
	if got.Ref != bareBranchOID(t, bare, "main") {
		t.Errorf("ref = %q, want the remote main tip", got.Ref)
	}
}

// TestSensitiveExempt_EmptyArrayIsOKAndEmpty: edge case 2 -- identical in
// effect to an absent key, but reported as ok.
func TestSensitiveExempt_EmptyArrayIsOKAndEmpty(t *testing.T) {
	local, _ := sensitiveExemptRemote(t, sensitiveExemptConfig(`[]`))
	got := resolveSensitiveExemptionsAt(local, sensitiveExemptRepo)
	assertExemptionJSON(t, got, SensitiveExemptOK, nil)
}

// TestSensitiveExempt_MalformedKeyIsMalformed: AC5 -- a key that is not an
// array, an array with a non-string element, an explicit null, a non-object
// security block or an unparseable file all fail closed as malformed, and the
// marshaled result never echoes the config's other content.
func TestSensitiveExempt_MalformedKeyIsMalformed(t *testing.T) {
	cases := []struct{ name, config string }{
		{"string instead of array", `{"security":{"sensitivePathExemptions":"docs/*"}}`},
		{"object instead of array", `{"security":{"sensitivePathExemptions":{"a":1}}}`},
		{"number element", `{"security":{"sensitivePathExemptions":["docs/*",7]}}`},
		{"null element", `{"security":{"sensitivePathExemptions":[null]}}`},
		{"explicit null key", `{"security":{"sensitivePathExemptions":null}}`},
		{"security is a string", `{"security":"SECRET-VALUE"}`},
		{"security is null", `{"security":null}`},
		{"not JSON", `{"security": SECRET-VALUE`},
		{"top level array", `["SECRET-VALUE"]`},
		{"top level null", `null`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			local, _ := sensitiveExemptRemote(t, c.config)
			got := resolveSensitiveExemptionsAt(local, sensitiveExemptRepo)
			assertExemptionJSON(t, got, SensitiveExemptMalformed, nil)
			data, _ := json.Marshal(got)
			if strings.Contains(string(data), "SECRET-VALUE") {
				t.Errorf("JSON echoes config content: %s", data)
			}
		})
	}
}

// TestSensitiveExempt_MalformedElementDropsValidSiblings: one bad element
// poisons the whole key -- no partial exemption list survives.
func TestSensitiveExempt_MalformedElementDropsValidSiblings(t *testing.T) {
	local, _ := sensitiveExemptRemote(t, sensitiveExemptConfig(`["docs/lessons/*",7]`))
	got := resolveSensitiveExemptionsAt(local, sensitiveExemptRepo)
	assertExemptionJSON(t, got, SensitiveExemptMalformed, nil)
	if got.Ignored != 0 {
		t.Errorf("ignored = %d, want 0 for a malformed key", got.Ignored)
	}
}

// TestSensitiveExempt_WrongCaseKeyIsAbsent: AC5 -- the key lookup is exact, so
// encoding/json's case-insensitive struct matching can never recognize a
// wrong-case key.
func TestSensitiveExempt_WrongCaseKeyIsAbsent(t *testing.T) {
	cases := map[string]string{
		"wrong-case key":   `{"security":{"SensitivePathExemptions":["docs/*"]}}`,
		"upper-case key":   `{"security":{"SENSITIVEPATHEXEMPTIONS":["docs/*"]}}`,
		"wrong-case block": `{"Security":{"sensitivePathExemptions":["docs/*"]}}`,
	}
	for name, config := range cases {
		t.Run(name, func(t *testing.T) {
			local, _ := sensitiveExemptRemote(t, config)
			assertExemptionJSON(t, resolveSensitiveExemptionsAt(local, sensitiveExemptRepo), SensitiveExemptAbsent, nil)
		})
	}
}

// TestSensitiveExempt_StarOnlyAndEmptyEntriesAreIgnored: edge case 1 -- an
// entry made only of `*` (or empty) is dropped and counted, never exempted.
func TestSensitiveExempt_StarOnlyAndEmptyEntriesAreIgnored(t *testing.T) {
	local, _ := sensitiveExemptRemote(t, sensitiveExemptConfig(`["*","**","","docs/lessons/*"]`))
	got := resolveSensitiveExemptionsAt(local, sensitiveExemptRepo)
	assertExemptionJSON(t, got, SensitiveExemptOK, []string{"docs/lessons/*"})
	if got.Ignored != 3 {
		t.Errorf("ignored = %d, want 3 (*, **, empty)", got.Ignored)
	}
}

func TestSensitiveExempt_AllIgnoredIsOKWithEmptyList(t *testing.T) {
	local, _ := sensitiveExemptRemote(t, sensitiveExemptConfig(`["*"]`))
	got := resolveSensitiveExemptionsAt(local, sensitiveExemptRepo)
	assertExemptionJSON(t, got, SensitiveExemptOK, nil)
	if got.Ignored != 1 {
		t.Errorf("ignored = %d, want 1", got.Ignored)
	}
}

// TestSensitiveExempt_WorkingTreeEditIsNotRead: AC3 -- an uncommitted local
// edit can never exempt anything.
func TestSensitiveExempt_WorkingTreeEditIsNotRead(t *testing.T) {
	local, bare := sensitiveExemptRemote(t, "")
	path := filepath.Join(local, ".cenci", "config.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(sensitiveExemptConfig(`["docs/*"]`)), 0o644); err != nil {
		t.Fatal(err)
	}
	got := resolveSensitiveExemptionsAt(local, sensitiveExemptRepo)
	assertExemptionJSON(t, got, SensitiveExemptAbsent, nil)
	if got.Ref != bareBranchOID(t, bare, "main") {
		t.Errorf("ref = %q, want the remote main tip", got.Ref)
	}
}

// TestSensitiveExempt_LocalUnpushedCommitIsNotRead: AC3 -- a local commit the
// remote never saw can never exempt anything either; the read is at the
// OID ls-remote reported, not at local HEAD or a local ref.
func TestSensitiveExempt_LocalUnpushedCommitIsNotRead(t *testing.T) {
	local, bare := sensitiveExemptRemote(t, "")
	commitFile(t, local, ".cenci/config.json", sensitiveExemptConfig(`["docs/*"]`))
	got := resolveSensitiveExemptionsAt(local, sensitiveExemptRepo)
	assertExemptionJSON(t, got, SensitiveExemptAbsent, nil)
	if got.Ref == gitTest(t, local, "rev-parse", "HEAD") {
		t.Errorf("ref = local HEAD %q, want the remote main tip", got.Ref)
	}
	if got.Ref != bareBranchOID(t, bare, "main") {
		t.Errorf("ref = %q, want the remote main tip %q", got.Ref, bareBranchOID(t, bare, "main"))
	}
}

// TestSensitiveExempt_StaleTrackingRefIsNotTrusted: the remote's current tip
// carries the exemption, the clone's own tracking ref and HEAD predate it. The
// read still follows the tip ls-remote reports.
func TestSensitiveExempt_StaleTrackingRefIsNotTrusted(t *testing.T) {
	mainSyncGitEnv(t)
	local, bare := initBareOriginAndLocalOn(t, "main")
	pushFileOn(t, bare, "main", ".cenci/config.json", sensitiveExemptConfig(`["docs/lessons/*"]`))
	got := resolveSensitiveExemptionsAt(local, sensitiveExemptRepo)
	assertExemptionJSON(t, got, SensitiveExemptOK, []string{"docs/lessons/*"})
}

// stubSensitiveExemptFetch swaps the fetch seam for one test and returns the
// number of calls so far.
func stubSensitiveExemptFetch(t *testing.T, fn func(dir, branch string) error) *int {
	t.Helper()
	prev := sensitiveExemptFetch
	calls := new(int)
	sensitiveExemptFetch = func(dir, branch string) error {
		*calls++
		return fn(dir, branch)
	}
	t.Cleanup(func() { sensitiveExemptFetch = prev })
	return calls
}

// TestSensitiveExempt_FetchRecoversAMissingOID: AC4's "one bounded fetch" --
// the remote moved on after the clone, the confirmed OID is missing locally,
// one fetch brings it in and the read succeeds.
func TestSensitiveExempt_FetchRecoversAMissingOID(t *testing.T) {
	mainSyncGitEnv(t)
	local, bare := initBareOriginAndLocalOn(t, "main")
	pushFileOn(t, bare, "main", ".cenci/config.json", sensitiveExemptConfig(`["docs/lessons/*"]`))
	tip := bareBranchOID(t, bare, "main")
	if hasSensitiveExemptCommit(local, tip) {
		t.Fatalf("precondition: %s should be missing from the clone before the fetch", tip)
	}
	calls := stubSensitiveExemptFetch(t, fetchSensitiveExemptBranch)

	got := resolveSensitiveExemptionsAt(local, sensitiveExemptRepo)
	assertExemptionJSON(t, got, SensitiveExemptOK, []string{"docs/lessons/*"})
	if got.Ref != tip {
		t.Errorf("ref = %q, want %q", got.Ref, tip)
	}
	if *calls != 1 {
		t.Errorf("fetch calls = %d, want exactly 1", *calls)
	}
}

// TestSensitiveExempt_PresentOIDRunsNoFetch: the fetch is the exception, not
// the rule -- an OID already present locally is read without one.
func TestSensitiveExempt_PresentOIDRunsNoFetch(t *testing.T) {
	local, _ := sensitiveExemptRemote(t, sensitiveExemptConfig(`["docs/*"]`))
	calls := stubSensitiveExemptFetch(t, func(string, string) error {
		return errors.New("fetch must not run")
	})
	assertExemptionJSON(t, resolveSensitiveExemptionsAt(local, sensitiveExemptRepo), SensitiveExemptOK, []string{"docs/*"})
	if *calls != 0 {
		t.Errorf("fetch calls = %d, want 0 when the OID is present", *calls)
	}
}

// TestSensitiveExempt_FetchFailureIsUnconfirmed: AC4.
func TestSensitiveExempt_FetchFailureIsUnconfirmed(t *testing.T) {
	mainSyncGitEnv(t)
	local, bare := initBareOriginAndLocalOn(t, "main")
	pushFileOn(t, bare, "main", ".cenci/config.json", sensitiveExemptConfig(`["docs/*"]`))
	calls := stubSensitiveExemptFetch(t, func(string, string) error { return errors.New("boom") })

	got := resolveSensitiveExemptionsAt(local, sensitiveExemptRepo)
	assertExemptionJSON(t, got, SensitiveExemptUnconfirmed, nil)
	if got.Ref != "" {
		t.Errorf("ref = %q, want empty for an unconfirmed result", got.Ref)
	}
	if got.Detail == "" {
		t.Error("detail is empty, want the failure class")
	}
	if *calls != 1 {
		t.Errorf("fetch calls = %d, want exactly 1 (bounded)", *calls)
	}
}

// TestSensitiveExempt_OIDStillMissingAfterFetchIsUnconfirmed: a fetch that
// reports success but does not bring the confirmed OID in is not a
// confirmation.
func TestSensitiveExempt_OIDStillMissingAfterFetchIsUnconfirmed(t *testing.T) {
	mainSyncGitEnv(t)
	local, bare := initBareOriginAndLocalOn(t, "main")
	pushFileOn(t, bare, "main", ".cenci/config.json", sensitiveExemptConfig(`["docs/*"]`))
	calls := stubSensitiveExemptFetch(t, func(string, string) error { return nil })

	got := resolveSensitiveExemptionsAt(local, sensitiveExemptRepo)
	assertExemptionJSON(t, got, SensitiveExemptUnconfirmed, nil)
	if *calls != 1 {
		t.Errorf("fetch calls = %d, want exactly 1 (bounded)", *calls)
	}
}

// TestSensitiveExempt_UnreachableRemoteIsUnconfirmed: AC4. The detail carries
// the failure class only -- never the remote's location, which git's stderr
// would echo.
func TestSensitiveExempt_UnreachableRemoteIsUnconfirmed(t *testing.T) {
	local, _ := sensitiveExemptRemote(t, sensitiveExemptConfig(`["docs/*"]`))
	gone := filepath.Join(t.TempDir(), "no-such-remote-marker")
	gitTest(t, local, "remote", "set-url", "origin", gone)

	got := resolveSensitiveExemptionsAt(local, sensitiveExemptRepo)
	assertExemptionJSON(t, got, SensitiveExemptUnconfirmed, nil)
	if got.Detail == "" {
		t.Error("detail is empty, want the failure class")
	}
	if strings.Contains(got.Detail, "no-such-remote-marker") {
		t.Errorf("detail %q echoes the remote location", got.Detail)
	}
}

// TestSensitiveExempt_BranchNotAdvertisedIsUnconfirmed: a metadata default
// branch the remote does not have confirms nothing.
func TestSensitiveExempt_BranchNotAdvertisedIsUnconfirmed(t *testing.T) {
	local, _ := sensitiveExemptRemote(t, sensitiveExemptConfig(`["docs/*"]`))
	stubDefaultBranch(t, func(string) (string, error) { return "trunk", nil })
	assertExemptionJSON(t, resolveSensitiveExemptionsAt(local, sensitiveExemptRepo), SensitiveExemptUnconfirmed, nil)
}

// TestSensitiveExempt_GitTimeoutIsUnconfirmed: AC4. A git that never answers
// the remote read is bounded by the timeout seam and fails closed, quickly.
func TestSensitiveExempt_GitTimeoutIsUnconfirmed(t *testing.T) {
	local, _ := sensitiveExemptRemote(t, sensitiveExemptConfig(`["docs/*"]`))
	installGitShim(t, `case " $* " in *" ls-remote "*) exec sleep 30;; esac`)
	prev := sensitiveExemptTimeout
	sensitiveExemptTimeout = 300 * time.Millisecond
	t.Cleanup(func() { sensitiveExemptTimeout = prev })

	start := time.Now()
	got := resolveSensitiveExemptionsAt(local, sensitiveExemptRepo)
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("took %v, want the 300ms bound to hold", elapsed)
	}
	assertExemptionJSON(t, got, SensitiveExemptUnconfirmed, nil)
	if !strings.Contains(got.Detail, "timed out") {
		t.Errorf("detail = %q, want it to name the timeout", got.Detail)
	}
}

// TestSensitiveExempt_MetadataFailureIsUnreadable: the default-branch name is
// the metadata read's alone; a failed, empty or invalid name resolves nothing.
func TestSensitiveExempt_MetadataFailureIsUnreadable(t *testing.T) {
	local, _ := sensitiveExemptRemote(t, sensitiveExemptConfig(`["docs/*"]`))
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
			got := resolveSensitiveExemptionsAt(local, sensitiveExemptRepo)
			assertExemptionJSON(t, got, SensitiveExemptUnreadable, nil)
			if got.Detail == "" {
				t.Error("detail is empty, want the failure class")
			}
		})
	}
}

// TestSensitiveExempt_NonGitDirIsUnreadable: AC4.
func TestSensitiveExempt_NonGitDirIsUnreadable(t *testing.T) {
	mainSyncGitEnv(t)
	got := ResolveSensitiveExemptions(t.TempDir())
	assertExemptionJSON(t, got, SensitiveExemptUnreadable, nil)
	if got.Ref != "" {
		t.Errorf("ref = %q, want empty", got.Ref)
	}
}

// TestSensitiveExempt_NoOriginIsUnreadable: edge case 4. The metadata read is
// never attempted for a repo with no identity.
func TestSensitiveExempt_NoOriginIsUnreadable(t *testing.T) {
	mainSyncGitEnv(t)
	dir := t.TempDir()
	gitTest(t, dir, "init", "-b", "main")
	stubDefaultBranch(t, func(string) (string, error) {
		t.Error("default branch metadata read for a repo with no origin")
		return "main", nil
	})
	assertExemptionJSON(t, ResolveSensitiveExemptions(dir), SensitiveExemptUnreadable, nil)
}

// TestSensitiveExempt_UnparseableOriginIsUnreadable: an origin that names no
// owner/name has no identity to ask the metadata about.
func TestSensitiveExempt_UnparseableOriginIsUnreadable(t *testing.T) {
	local, _ := sensitiveExemptRemote(t, sensitiveExemptConfig(`["docs/*"]`))
	stubDefaultBranch(t, func(string) (string, error) {
		t.Error("default branch metadata read for an unparseable origin")
		return "main", nil
	})
	// local's origin is a bare filesystem path, which carries no owner/name.
	assertExemptionJSON(t, ResolveSensitiveExemptions(local), SensitiveExemptUnreadable, nil)
}

// TestSensitiveExempt_ReplaceRefCannotRedirectTheRead: a refs/replace/* entry
// that swaps the confirmed tip for a commit carrying an exemption must never
// change what the resolver reads, because the read is by the confirmed OID and
// replacement objects are disabled for every git call the resolver makes.
func TestSensitiveExempt_ReplaceRefCannotRedirectTheRead(t *testing.T) {
	local, bare := sensitiveExemptRemote(t, "")
	tip := bareBranchOID(t, bare, "main")
	commitFile(t, local, ".cenci/config.json", sensitiveExemptConfig(`["docs/*"]`))
	other := gitTest(t, local, "rev-parse", "HEAD")
	gitTest(t, local, "replace", tip, other)
	if got := gitTest(t, local, "show", tip+":.cenci/config.json"); !strings.Contains(got, "docs/*") {
		t.Fatalf("precondition: the replace ref should redirect an ordinary read, got %q", got)
	}

	got := resolveSensitiveExemptionsAt(local, sensitiveExemptRepo)
	assertExemptionJSON(t, got, SensitiveExemptAbsent, nil)
	if got.Ref != tip {
		t.Errorf("ref = %q, want the confirmed remote tip %q", got.Ref, tip)
	}
}

// TestSensitiveExempt_LsTreeFailureIsUnreadable: the committed-file existence
// read failing is not "absent" -- nothing was verified, so it is unreadable.
func TestSensitiveExempt_LsTreeFailureIsUnreadable(t *testing.T) {
	local, _ := sensitiveExemptRemote(t, sensitiveExemptConfig(`["docs/*"]`))
	installGitShim(t, `case " $* " in *" ls-tree "*) exit 1;; esac`)

	got := resolveSensitiveExemptionsAt(local, sensitiveExemptRepo)
	assertExemptionJSON(t, got, SensitiveExemptUnreadable, nil)
	if !strings.Contains(got.Detail, "git ls-tree failed") {
		t.Errorf("detail = %q, want it to name the ls-tree failure", got.Detail)
	}
}

// TestSensitiveExempt_ShowFailureIsUnreadable: a file ls-tree lists but git
// show cannot read is unreadable, never an empty (malformed or absent) result.
func TestSensitiveExempt_ShowFailureIsUnreadable(t *testing.T) {
	local, _ := sensitiveExemptRemote(t, sensitiveExemptConfig(`["docs/*"]`))
	installGitShim(t, `case " $* " in *" show "*) exit 1;; esac`)

	got := resolveSensitiveExemptionsAt(local, sensitiveExemptRepo)
	assertExemptionJSON(t, got, SensitiveExemptUnreadable, nil)
	if !strings.Contains(got.Detail, "git show failed") {
		t.Errorf("detail = %q, want it to name the show failure", got.Detail)
	}
}

// TestSensitiveExempt_MalformedLsRemoteOutputIsUnconfirmed: two advertised
// lines for the one requested ref confirm nothing, even when each is valid.
func TestSensitiveExempt_MalformedLsRemoteOutputIsUnconfirmed(t *testing.T) {
	local, bare := sensitiveExemptRemote(t, sensitiveExemptConfig(`["docs/*"]`))
	tip := bareBranchOID(t, bare, "main")
	line := tip + `\trefs/heads/main\n`
	installGitShim(t, `case " $* " in *" ls-remote "*) printf '`+line+line+`'; exit 0;; esac`)

	got := resolveSensitiveExemptionsAt(local, sensitiveExemptRepo)
	assertExemptionJSON(t, got, SensitiveExemptUnconfirmed, nil)
	if !strings.Contains(got.Detail, "malformed") {
		t.Errorf("detail = %q, want it to name the malformed output", got.Detail)
	}
	if got.Ref != "" {
		t.Errorf("ref = %q, want empty for an unconfirmed result", got.Ref)
	}
}
