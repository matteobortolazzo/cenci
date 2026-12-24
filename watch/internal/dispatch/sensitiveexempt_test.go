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

	"github.com/matteobortolazzo/cenci/watch/v2/internal/pipeline"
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

// -- #1845: ResolvePlanningPolicy (sensitiveexempt.go) -----------------------
//
// One confirmed-tip read is parsed into exemptions, security.sensitivePaths and
// planning.autonomy, each with its own status. Same real-repo discipline as the
// suite above: only the metadata, fetch and timeout seams are stubbed.

// policyWant is the expected outcome of one resolution. A nil globs means an
// empty, non-nil list.
type policyWant struct {
	paths      SensitivePathsStatus
	globs      []string
	exemptions SensitiveExemptStatus
	autonomy   RepoAutonomy
}

// policyLeakMarkers are distinctive strings fixtures place in config content
// that no Detail may ever echo.
var policyLeakMarkers = []string{"DISTINCT-GLOB", "SECRET-VALUE"}

// planningPolicyConfig builds a committed config from the raw JSON values of
// security.sensitivePaths, security.sensitivePathExemptions and
// planning.autonomy; an empty value omits that key.
func planningPolicyConfig(sensitivePaths, exemptions, autonomy string) string {
	var security, top []string
	if sensitivePaths != "" {
		security = append(security, `"sensitivePaths":`+sensitivePaths)
	}
	if exemptions != "" {
		security = append(security, `"sensitivePathExemptions":`+exemptions)
	}
	if len(security) > 0 {
		top = append(top, `"security":{`+strings.Join(security, ",")+`}`)
	}
	if autonomy != "" {
		top = append(top, `"planning":{"autonomy":`+autonomy+`}`)
	}
	return "{" + strings.Join(top, ",") + "}"
}

// assertPlanningPolicy checks the three statuses, the sensitivePaths globs
// (never nil), the shared Ref and that no Detail echoes config content.
func assertPlanningPolicy(t *testing.T, got PlanningPolicy, want policyWant) {
	t.Helper()
	if got.SensitivePaths.Status != want.paths {
		t.Errorf("sensitivePaths status = %q, want %q (detail %q)", got.SensitivePaths.Status, want.paths, got.SensitivePaths.Detail)
	}
	if got.SensitivePaths.Globs == nil {
		t.Error("sensitivePaths globs is nil, want a non-nil list")
	}
	wantGlobs := want.globs
	if wantGlobs == nil {
		wantGlobs = []string{}
	}
	if !reflect.DeepEqual(got.SensitivePaths.Globs, wantGlobs) {
		t.Errorf("sensitivePaths globs = %#v, want %#v", got.SensitivePaths.Globs, wantGlobs)
	}
	if want.paths == SensitivePathsOK && got.SensitivePaths.Detail != "" {
		t.Errorf("ok sensitivePaths detail = %q, want empty", got.SensitivePaths.Detail)
	}
	if want.paths != SensitivePathsOK && got.SensitivePaths.Detail == "" {
		t.Error("non-ok sensitivePaths detail is empty, want the failure class")
	}
	if got.Exemptions.Status != want.exemptions {
		t.Errorf("exemptions status = %q, want %q (detail %q)", got.Exemptions.Status, want.exemptions, got.Exemptions.Detail)
	}
	if got.Exemptions.Exemptions == nil {
		t.Error("exemptions list is nil, want a non-nil list")
	}
	if got.Autonomy != want.autonomy {
		t.Errorf("autonomy = %q, want %q", got.Autonomy, want.autonomy)
	}
	if got.Ref != got.Exemptions.Ref {
		t.Errorf("ref = %q but exemptions ref = %q, want one shared snapshot ref", got.Ref, got.Exemptions.Ref)
	}
	for _, detail := range []string{got.SensitivePaths.Detail, got.Exemptions.Detail} {
		for _, marker := range policyLeakMarkers {
			if strings.Contains(detail, marker) {
				t.Errorf("detail %q echoes config content %q", detail, marker)
			}
		}
	}
}

// assertPolicyAtRemoteTip checks the policy's Ref is the bare origin's main tip.
func assertPolicyAtRemoteTip(t *testing.T, got PlanningPolicy, bare string) {
	t.Helper()
	if want := bareBranchOID(t, bare, "main"); got.Ref != want {
		t.Errorf("ref = %q, want the remote main tip %q", got.Ref, want)
	}
}

// TestPlanningPolicy_AbsentKeysResolveOK: P41 -- a config without
// security.sensitivePaths (this repository's own case) is an OK policy with no
// globs, never non-ok. Wrong-case keys are never recognised (exact lookup), and
// a null `planning` value is not malformed: it resolves interactive exactly as
// dispatch's autonomy probe does today.
func TestPlanningPolicy_AbsentKeysResolveOK(t *testing.T) {
	cases := []struct{ name, config string }{
		{"P41 planning only", `{"planning":{"autonomy":"interactive"}}`},
		{"empty object", `{}`},
		{"empty security block", `{"security":{}}`},
		{"null planning", `{"planning":null}`},
		{"wrong-case key", `{"security":{"SensitivePaths":["DISTINCT-GLOB/*"]}}`},
		{"wrong-case block", `{"Security":{"sensitivePaths":["DISTINCT-GLOB/*"]},"Planning":{"autonomy":"lean"}}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			local, bare := sensitiveExemptRemote(t, c.config)
			got := resolvePlanningPolicyAt(local, sensitiveExemptRepo)
			assertPlanningPolicy(t, got, policyWant{SensitivePathsOK, nil, SensitiveExemptAbsent, RepoAutonomyInteractive})
			assertPolicyAtRemoteTip(t, got, bare)
		})
	}
}

// TestPlanningPolicy_MissingConfigFile: no .cenci/config.json at the tip is an
// OK, empty policy with autonomy missing.
func TestPlanningPolicy_MissingConfigFile(t *testing.T) {
	local, bare := sensitiveExemptRemote(t, "")
	got := resolvePlanningPolicyAt(local, sensitiveExemptRepo)
	assertPlanningPolicy(t, got, policyWant{SensitivePathsOK, nil, SensitiveExemptAbsent, RepoAutonomyMissing})
	assertPolicyAtRemoteTip(t, got, bare)
}

// TestPlanningPolicy_ValidConfig: all three keys resolve from the one read, and
// every sensitivePaths entry is kept exactly as written -- star-only and empty
// strings included, because the list is additive and can only make review
// stricter (unlike exemptions, which drop them).
func TestPlanningPolicy_ValidConfig(t *testing.T) {
	cases := []struct {
		name, config string
		globs        []string
	}{
		{"globs kept in order", planningPolicyConfig(`["watch/internal/*","DISTINCT-GLOB/**"]`, `["docs/lessons/*"]`, `"lean"`), []string{"watch/internal/*", "DISTINCT-GLOB/**"}},
		{"star-only and empty kept as written", planningPolicyConfig(`["*","**","","docs/*"]`, `["docs/lessons/*"]`, `"lean"`), []string{"*", "**", "", "docs/*"}},
		{"empty array is ok and empty", planningPolicyConfig(`[]`, `["docs/lessons/*"]`, `"lean"`), nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			local, bare := sensitiveExemptRemote(t, c.config)
			got := resolvePlanningPolicyAt(local, sensitiveExemptRepo)
			assertPlanningPolicy(t, got, policyWant{SensitivePathsOK, c.globs, SensitiveExemptOK, RepoAutonomyLean})
			if !reflect.DeepEqual(got.Exemptions.Exemptions, []string{"docs/lessons/*"}) {
				t.Errorf("exemptions = %#v, want [docs/lessons/*]", got.Exemptions.Exemptions)
			}
			assertPolicyAtRemoteTip(t, got, bare)
		})
	}
}

// TestPlanningPolicy_StarOnlyKeptForSensitivePathsDroppedForExemptions pins the
// asymmetry in one fixture: the same `*` is kept (and counted nowhere) under
// sensitivePaths and dropped and counted under sensitivePathExemptions.
func TestPlanningPolicy_StarOnlyKeptForSensitivePathsDroppedForExemptions(t *testing.T) {
	local, _ := sensitiveExemptRemote(t, planningPolicyConfig(`["*"]`, `["*"]`, ""))
	got := resolvePlanningPolicyAt(local, sensitiveExemptRepo)
	assertPlanningPolicy(t, got, policyWant{SensitivePathsOK, []string{"*"}, SensitiveExemptOK, RepoAutonomyInteractive})
	if len(got.Exemptions.Exemptions) != 0 || got.Exemptions.Ignored != 1 {
		t.Errorf("exemptions = %#v ignored %d, want none and 1 ignored", got.Exemptions.Exemptions, got.Exemptions.Ignored)
	}
}

// TestPlanningPolicy_MalformedConfig: a malformed sensitivePaths (non-array,
// explicit null, a non-string element, a non-object security block) or an
// unparseable file is non-ok with no globs, never a partial list. Exemptions and
// autonomy keep their own existing rules, asserted per row. A top-level null
// file still resolves autonomy interactive: that is probeRepoAutonomyDetailed's
// unchanged rule, not a malformed signal.
func TestPlanningPolicy_MalformedConfig(t *testing.T) {
	malformedPaths := func(exemptions SensitiveExemptStatus, autonomy RepoAutonomy) policyWant {
		return policyWant{SensitivePathsMalformed, nil, exemptions, autonomy}
	}
	cases := []struct {
		name, config string
		want         policyWant
	}{
		{"string instead of array", `{"security":{"sensitivePaths":"DISTINCT-GLOB/*"}}`, malformedPaths(SensitiveExemptAbsent, RepoAutonomyInteractive)},
		{"object instead of array", `{"security":{"sensitivePaths":{"a":1}}}`, malformedPaths(SensitiveExemptAbsent, RepoAutonomyInteractive)},
		{"number element", `{"security":{"sensitivePaths":["DISTINCT-GLOB/*",7]}}`, malformedPaths(SensitiveExemptAbsent, RepoAutonomyInteractive)},
		{"null element", `{"security":{"sensitivePaths":["DISTINCT-GLOB/*",null]}}`, malformedPaths(SensitiveExemptAbsent, RepoAutonomyInteractive)},
		{"explicit null key", `{"security":{"sensitivePaths":null}}`, malformedPaths(SensitiveExemptAbsent, RepoAutonomyInteractive)},
		{"security is a string", `{"security":"SECRET-VALUE"}`, malformedPaths(SensitiveExemptMalformed, RepoAutonomyInteractive)},
		{"security is null", `{"security":null}`, malformedPaths(SensitiveExemptMalformed, RepoAutonomyInteractive)},
		{"not JSON", `{"security": SECRET-VALUE`, malformedPaths(SensitiveExemptMalformed, RepoAutonomyMalformed)},
		{"top level array", `["SECRET-VALUE"]`, malformedPaths(SensitiveExemptMalformed, RepoAutonomyMalformed)},
		{"top level null", `null`, malformedPaths(SensitiveExemptMalformed, RepoAutonomyInteractive)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			local, bare := sensitiveExemptRemote(t, c.config)
			got := resolvePlanningPolicyAt(local, sensitiveExemptRepo)
			assertPlanningPolicy(t, got, c.want)
			assertPolicyAtRemoteTip(t, got, bare)
		})
	}
}

// TestPlanningPolicy_KeysAreIndependent: a malformed value under one key never
// changes what the other two resolve to.
func TestPlanningPolicy_KeysAreIndependent(t *testing.T) {
	cases := []struct {
		name, config string
		want         policyWant
	}{
		{
			"malformed sensitivePaths",
			`{"security":{"sensitivePaths":"bad","sensitivePathExemptions":["docs/lessons/*"]},"planning":{"autonomy":"lean"}}`,
			policyWant{SensitivePathsMalformed, nil, SensitiveExemptOK, RepoAutonomyLean},
		},
		{
			"malformed exemptions",
			`{"security":{"sensitivePaths":["DISTINCT-GLOB/*"],"sensitivePathExemptions":"bad"},"planning":{"autonomy":"lean"}}`,
			policyWant{SensitivePathsOK, []string{"DISTINCT-GLOB/*"}, SensitiveExemptMalformed, RepoAutonomyLean},
		},
		{
			"malformed planning",
			`{"security":{"sensitivePaths":["DISTINCT-GLOB/*"],"sensitivePathExemptions":["docs/lessons/*"]},"planning":"bad"}`,
			policyWant{SensitivePathsOK, []string{"DISTINCT-GLOB/*"}, SensitiveExemptOK, RepoAutonomyMalformed},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			local, _ := sensitiveExemptRemote(t, c.config)
			got := resolvePlanningPolicyAt(local, sensitiveExemptRepo)
			assertPlanningPolicy(t, got, c.want)
			if c.want.exemptions == SensitiveExemptOK && !reflect.DeepEqual(got.Exemptions.Exemptions, []string{"docs/lessons/*"}) {
				t.Errorf("exemptions = %#v, want [docs/lessons/*]", got.Exemptions.Exemptions)
			}
		})
	}
}

// policyFixture is one tip-read outcome class: setup builds the repo (and any
// seam stubs) and returns the clone.
type policyFixture struct {
	name  string
	setup func(t *testing.T) string
	want  policyWant
}

// policyFixtures covers every status class the tip read can produce. Every
// config carries a distinctive glob so a leaking Detail would be caught.
func policyFixtures() []policyFixture {
	valid := planningPolicyConfig(`["DISTINCT-GLOB/*"]`, `["docs/lessons/*"]`, `"lean"`)
	withShim := func(shim string) func(t *testing.T) string {
		return func(t *testing.T) string {
			local, _ := sensitiveExemptRemote(t, valid)
			installGitShim(t, shim)
			return local
		}
	}
	stubBranch := func(fn func(string) (string, error)) func(t *testing.T) string {
		return func(t *testing.T) string {
			local, _ := sensitiveExemptRemote(t, valid)
			stubDefaultBranch(t, fn)
			return local
		}
	}
	unconfirmed := policyWant{SensitivePathsUnconfirmed, nil, SensitiveExemptUnconfirmed, RepoAutonomyFetchUnconfirmed}
	unreadable := policyWant{SensitivePathsUnreadable, nil, SensitiveExemptUnreadable, RepoAutonomyUnreadable}
	return []policyFixture{
		{"absent", func(t *testing.T) string {
			local, _ := sensitiveExemptRemote(t, `{"planning":{"autonomy":"interactive"}}`)
			return local
		}, policyWant{SensitivePathsOK, nil, SensitiveExemptAbsent, RepoAutonomyInteractive}},
		{"ok", func(t *testing.T) string {
			local, _ := sensitiveExemptRemote(t, valid)
			return local
		}, policyWant{SensitivePathsOK, []string{"DISTINCT-GLOB/*"}, SensitiveExemptOK, RepoAutonomyLean}},
		{"malformed", func(t *testing.T) string {
			local, _ := sensitiveExemptRemote(t, `{"security":{"sensitivePaths":["DISTINCT-GLOB/*",7],"sensitivePathExemptions":"y"}}`)
			return local
		}, policyWant{SensitivePathsMalformed, nil, SensitiveExemptMalformed, RepoAutonomyInteractive}},
		{"unconfirmed: fetch fails", func(t *testing.T) string {
			mainSyncGitEnv(t)
			local, bare := initBareOriginAndLocalOn(t, "main")
			pushFileOn(t, bare, "main", ".cenci/config.json", valid)
			stubSensitiveExemptFetch(t, func(string, string) error { return errors.New("boom") })
			return local
		}, unconfirmed},
		{"unconfirmed: unreachable remote", func(t *testing.T) string {
			local, _ := sensitiveExemptRemote(t, valid)
			gitTest(t, local, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "no-such-remote-marker"))
			return local
		}, unconfirmed},
		{"unconfirmed: branch not advertised", stubBranch(func(string) (string, error) { return "trunk", nil }), unconfirmed},
		{"unreadable: metadata read fails", stubBranch(func(string) (string, error) { return "", errors.New("gh api failed") }), unreadable},
		{"unreadable: invalid branch name", stubBranch(func(string) (string, error) { return "bad..name", nil }), unreadable},
		{"unreadable: ls-tree fails", withShim(`case " $* " in *" ls-tree "*) exit 1;; esac`), unreadable},
		{"unreadable: show fails", withShim(`case " $* " in *" show "*) exit 1;; esac`), unreadable},
	}
}

// TestPlanningPolicy_UnconfirmedAndUnreadableTips: AC1 -- an unconfirmed or
// unreadable tip turns all three keys non-ok together (autonomy
// fetch_unconfirmed or unreadable), with no globs, and an unconfirmed result
// never carries a ref or the remote's location.
func TestPlanningPolicy_UnconfirmedAndUnreadableTips(t *testing.T) {
	for _, f := range policyFixtures() {
		t.Run(f.name, func(t *testing.T) {
			got := resolvePlanningPolicyAt(f.setup(t), sensitiveExemptRepo)
			assertPlanningPolicy(t, got, f.want)
			if f.want.paths == SensitivePathsUnconfirmed && got.Ref != "" {
				t.Errorf("ref = %q, want empty for an unconfirmed result", got.Ref)
			}
			if strings.Contains(got.SensitivePaths.Detail, "no-such-remote-marker") {
				t.Errorf("detail %q echoes the remote location", got.SensitivePaths.Detail)
			}
		})
	}
}

// TestPlanningPolicy_IdentityFailureIsUnreadable: a directory with no usable
// repository identity resolves all three keys unreadable and never asks the
// default-branch metadata.
func TestPlanningPolicy_IdentityFailureIsUnreadable(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T) string
	}{
		{"non-git directory", func(t *testing.T) string { return t.TempDir() }},
		{"no origin", func(t *testing.T) string {
			dir := t.TempDir()
			gitTest(t, dir, "init", "-b", "main")
			return dir
		}},
		{"unparseable origin", func(t *testing.T) string {
			local, _ := sensitiveExemptRemote(t, `{"planning":{"autonomy":"lean"}}`)
			return local
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mainSyncGitEnv(t)
			dir := c.setup(t)
			stubDefaultBranch(t, func(string) (string, error) {
				t.Error("default branch metadata read for a repo with no identity")
				return "main", nil
			})
			got := ResolvePlanningPolicy(dir)
			assertPlanningPolicy(t, got, policyWant{SensitivePathsUnreadable, nil, SensitiveExemptUnreadable, RepoAutonomyUnreadable})
			if got.Ref != "" {
				t.Errorf("ref = %q, want empty", got.Ref)
			}
		})
	}
}

// TestPlanningPolicy_OneTipReadPerResolution: the three keys come from one
// snapshot -- the default-branch metadata seam is asked exactly once, and the
// three results carry the one confirmed ref.
func TestPlanningPolicy_OneTipReadPerResolution(t *testing.T) {
	local, bare := sensitiveExemptRemote(t, planningPolicyConfig(`["DISTINCT-GLOB/*"]`, `["docs/lessons/*"]`, `"lean"`))
	calls := 0
	stubDefaultBranch(t, func(repo string) (string, error) {
		calls++
		if repo != sensitiveExemptRepo {
			t.Errorf("metadata read for %q, want %q", repo, sensitiveExemptRepo)
		}
		return "main", nil
	})
	got := resolvePlanningPolicyAt(local, sensitiveExemptRepo)
	assertPlanningPolicy(t, got, policyWant{SensitivePathsOK, []string{"DISTINCT-GLOB/*"}, SensitiveExemptOK, RepoAutonomyLean})
	if calls != 1 {
		t.Errorf("default branch metadata reads = %d, want exactly 1 per resolution", calls)
	}
	// assertPlanningPolicy already pins Exemptions.Ref to Ref.
	assertPolicyAtRemoteTip(t, got, bare)
}

// TestPlanningPolicy_ExemptionsMatchTheStandaloneResolver: the CLI-facing
// exemption result is unchanged -- for every tip-read class the policy's
// Exemptions deep-equals what resolveSensitiveExemptionsAt returns.
func TestPlanningPolicy_ExemptionsMatchTheStandaloneResolver(t *testing.T) {
	for _, f := range policyFixtures() {
		t.Run(f.name, func(t *testing.T) {
			local := f.setup(t)
			got := resolvePlanningPolicyAt(local, sensitiveExemptRepo)
			want := resolveSensitiveExemptionsAt(local, sensitiveExemptRepo)
			if !reflect.DeepEqual(got.Exemptions, want) {
				t.Errorf("policy exemptions = %#v, want the standalone result %#v", got.Exemptions, want)
			}
		})
	}
}

// TestPlanningPolicy_WorkingTreeEditIsNotRead: restrictive direction -- an
// uncommitted edit that adds sensitivePaths and lean autonomy changes nothing.
func TestPlanningPolicy_WorkingTreeEditIsNotRead(t *testing.T) {
	local, bare := sensitiveExemptRemote(t, `{"planning":{"autonomy":"interactive"}}`)
	path := filepath.Join(local, ".cenci", "config.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(planningPolicyConfig(`["DISTINCT-GLOB/*"]`, "", `"lean"`)), 0o644); err != nil {
		t.Fatal(err)
	}
	got := resolvePlanningPolicyAt(local, sensitiveExemptRepo)
	assertPlanningPolicy(t, got, policyWant{SensitivePathsOK, nil, SensitiveExemptAbsent, RepoAutonomyInteractive})
	assertPolicyAtRemoteTip(t, got, bare)
}

// TestPlanningPolicy_LocalEditsCannotLoosenTheTipPolicy: permissive direction --
// the tip carries sensitivePaths globs and interactive autonomy; an unpushed
// local commit and then a working-tree edit both drop the globs, add an
// exemption and set lean. The resolved policy is still the tip's.
func TestPlanningPolicy_LocalEditsCannotLoosenTheTipPolicy(t *testing.T) {
	local, bare := sensitiveExemptRemote(t, planningPolicyConfig(`["DISTINCT-GLOB/*"]`, "", `"interactive"`))
	commitFile(t, local, ".cenci/config.json", planningPolicyConfig(`[]`, `["docs/*"]`, `"lean"`))
	path := filepath.Join(local, ".cenci", "config.json")
	if err := os.WriteFile(path, []byte(planningPolicyConfig(``, `["watch/*"]`, `"lean"`)), 0o644); err != nil {
		t.Fatal(err)
	}
	got := resolvePlanningPolicyAt(local, sensitiveExemptRepo)
	assertPlanningPolicy(t, got, policyWant{SensitivePathsOK, []string{"DISTINCT-GLOB/*"}, SensitiveExemptAbsent, RepoAutonomyInteractive})
	assertPolicyAtRemoteTip(t, got, bare)
	if got.Ref == gitTest(t, local, "rev-parse", "HEAD") {
		t.Errorf("ref = local HEAD %q, want the remote main tip", got.Ref)
	}
}

// TestPlanningPolicy_ZeroValueIsNotOK: a zero PlanningPolicy (an unset or
// forgotten result) must never read as an OK, lean policy.
func TestPlanningPolicy_ZeroValueIsNotOK(t *testing.T) {
	var zero PlanningPolicy
	if zero.SensitivePaths.Status == SensitivePathsOK {
		t.Error("zero SensitivePaths status reads as ok")
	}
	if zero.Exemptions.Status == SensitiveExemptOK {
		t.Error("zero Exemptions status reads as ok")
	}
	if zero.Autonomy == RepoAutonomyLean {
		t.Error("zero Autonomy reads as lean")
	}
}

// TestPlanningPolicy_MapsOntoTheEvaluatorPolicy is a unit test on purpose: it
// catches status combinations (ok paths beside malformed exemptions, a non-ok
// status that still carries lists) that would each need their own remote fixture.
func TestPlanningPolicy_MapsOntoTheEvaluatorPolicy(t *testing.T) {
	globs, exempt := []string{"infra/*"}, []string{"docs/*"}
	cases := []struct {
		name           string
		paths          SensitivePathsStatus
		exemptions     SensitiveExemptStatus
		autonomy       RepoAutonomy
		wantStatus     pipeline.SensitivePolicyStatus
		wantGlobs      []string
		wantExemptions []string
	}{
		{"all ok", SensitivePathsOK, SensitiveExemptOK, RepoAutonomyLean, pipeline.SensitivePolicyOK, globs, exempt},
		{"exemptions absent", SensitivePathsOK, SensitiveExemptAbsent, RepoAutonomyInteractive, pipeline.SensitivePolicyOK, globs, nil},
		{"exemptions malformed", SensitivePathsOK, SensitiveExemptMalformed, RepoAutonomyLean, pipeline.SensitivePolicyOK, globs, nil},
		{"exemptions unconfirmed", SensitivePathsOK, SensitiveExemptUnconfirmed, RepoAutonomyLean, pipeline.SensitivePolicyOK, globs, nil},
		{"paths malformed", SensitivePathsMalformed, SensitiveExemptOK, RepoAutonomyLean, pipeline.SensitivePolicyMalformed, nil, exempt},
		{"paths unconfirmed", SensitivePathsUnconfirmed, SensitiveExemptOK, RepoAutonomyFetchUnconfirmed, pipeline.SensitivePolicyUnconfirmed, nil, exempt},
		{"paths unreadable", SensitivePathsUnreadable, SensitiveExemptOK, RepoAutonomyUnreadable, pipeline.SensitivePolicyUnreadable, nil, exempt},
		{"paths zero value", "", "", "", pipeline.SensitivePolicyUnreadable, nil, nil},
		{"paths unknown", "bogus", SensitiveExemptOK, RepoAutonomyLean, pipeline.SensitivePolicyUnreadable, nil, exempt},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := PlanningPolicy{
				SensitivePaths: SensitivePathsPolicy{Status: tc.paths, Globs: globs},
				Exemptions:     SensitiveExemptions{Status: tc.exemptions, Exemptions: exempt},
				Autonomy:       tc.autonomy,
			}.PlanPolicy()
			want := pipeline.PlanPolicy{
				Autonomy:  string(tc.autonomy),
				Sensitive: pipeline.SensitivePolicy{Status: tc.wantStatus, Globs: tc.wantGlobs, Exemptions: tc.wantExemptions},
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("PlanPolicy() = %+v, want %+v", got, want)
			}
		})
	}
}

// TestPlanningPolicy_UnknownTipStatusFailsClosed: a tip status no case names
// (a bogus value or the zero value) reads unreadable for all three keys, with
// no globs and a detail that never echoes the config's content.
func TestPlanningPolicy_UnknownTipStatusFailsClosed(t *testing.T) {
	content := planningPolicyConfig(`["DISTINCT-GLOB/*"]`, `["docs/*"]`, `"lean"`)
	for _, status := range []repoConfigTipStatus{"bogus", ""} {
		t.Run(string(status), func(t *testing.T) {
			got := planningPolicyFromRead(repoConfigRead{Status: status, Content: content})
			assertPlanningPolicy(t, got, policyWant{SensitivePathsUnreadable, nil, SensitiveExemptUnreadable, RepoAutonomyUnreadable})
			if got.SensitivePaths.Detail == "" || strings.Contains(got.SensitivePaths.Detail, "DISTINCT-GLOB") {
				t.Errorf("detail = %q, want a non-empty detail without config content", got.SensitivePaths.Detail)
			}
		})
	}
}
