package dispatch

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadinessPolicyConfirmsDefaultWithoutFetchingOrTrustingWorkingTree(t *testing.T) {
	mainSyncGitEnv(t)
	fixedDefaultBranch(t, "trunk")
	dir, bare := initBareOriginAndLocalOn(t, "trunk")
	runGit(t, dir, "remote", "set-url", "origin", "https://github.com/o/r.git")
	runGit(t, dir, "config", "url."+bare+".insteadOf", "https://github.com/o/r.git")
	installGitShim(t, `if [ "$3 $4 $5" = "remote get-url origin" ]; then echo "https://github.com/o/r.git"; exit 0; fi`)
	const policy = `{"planning":{"autonomy":"lean"},"automerge":{"maxChangedFiles":3,"maxDiffLines":100}}`
	id := RepoIdentity{Repo: "o/r", Dir: dir}
	pushFileOn(t, bare, "trunk", ".cenci/config.json", policy)
	check := func(lean, merge bool, wantErr bool) {
		t.Helper()
		p := InspectDefaultPolicy(id)
		if p.Lean != lean || p.Merge != merge || (p.Error != "") != wantErr {
			t.Fatalf("unexpected policy %+v", p)
		}
		if p.MergeReason != "" {
			t.Fatalf("a mergeable, absent or unreadable policy carries no rejection reason, got %+v", p)
		}
	}
	// The tracking ref is stale. Reading status must not fetch.
	check(false, false, true)
	check(false, false, true)
	runGit(t, dir, "pull", "--ff-only")
	check(true, true, false)
	// Local changes do not enlarge or revoke policy.
	runGit(t, dir, "rm", ".cenci/config.json")
	check(true, true, false)
	pushFileOn(t, bare, "trunk", ".cenci/config.json", `{"planning":{"autonomy":"lean"}}`)
	check(false, false, true)
	runGit(t, dir, "fetch", "origin")
	check(true, false, false)
}

// TestReadinessPolicyCarriesBabysitRejectionReason pins that a merged automerge
// block babysit rejects surfaces babysit's own reason, copied unchanged, and
// that the reason is empty whenever Merge is true, no block is committed on the
// confirmed default tip, or the read failed.
func TestReadinessPolicyCarriesBabysitRejectionReason(t *testing.T) {
	mainSyncGitEnv(t)
	fixedDefaultBranch(t, "trunk")
	dir, bare := initBareOriginAndLocalOn(t, "trunk")
	runGit(t, dir, "remote", "set-url", "origin", "https://github.com/o/r.git")
	runGit(t, dir, "config", "url."+bare+".insteadOf", "https://github.com/o/r.git")
	installGitShim(t, `if [ "$3 $4 $5" = "remote get-url origin" ]; then echo "https://github.com/o/r.git"; exit 0; fi`)
	id := RepoIdentity{Repo: "o/r", Dir: dir}
	const (
		capsReason      = "automerge policy caps exceed the maxSize bound (see flow/docs/ticket-sizing.md)"
		malformedReason = "automerge policy malformed"
		leanWith        = `{"planning":{"autonomy":"lean"},"automerge":`
	)
	commitPolicy := func(content string) {
		t.Helper()
		pushFileOn(t, bare, "trunk", ".cenci/config.json", content)
		runGit(t, dir, "fetch", "origin")
	}
	type policyCase struct {
		name, policy string
		wantMerge    bool
		wantError    string
		wantReason   string
	}
	run := func(cases ...policyCase) {
		t.Helper()
		for _, tc := range cases {
			commitPolicy(tc.policy)
			assertPolicy(t, tc.name, InspectDefaultPolicy(id), tc.wantMerge, tc.wantError, tc.wantReason)
		}
	}
	run(
		policyCase{"caps above the implicit S bound", leanWith + `{"maxChangedFiles":25,"maxDiffLines":800}}`, false, "", capsReason},
		policyCase{"well-formed block within bounds", leanWith + `{"maxChangedFiles":3,"maxDiffLines":100}}`, true, "", ""},
		policyCase{"lean with no automerge block", `{"planning":{"autonomy":"lean"}}`, false, "", ""},
	)

	// Only the confirmed default tip is read: a rejected block that exists only
	// in the working tree leaves the reason empty while the tip, which still
	// carries the previous case's lean policy, has no automerge block.
	if err := os.MkdirAll(filepath.Join(dir, ".cenci"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".cenci", "config.json"), []byte(leanWith+`{"maxChangedFiles":3,"maxDiffLines":100,"maxSize":"L"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	assertPolicy(t, "malformed block only in the working tree", InspectDefaultPolicy(id), false, "", "")

	run(
		policyCase{"invalid maxSize with positive caps", leanWith + `{"maxChangedFiles":3,"maxDiffLines":100,"maxSize":"L"}}`, false, "", malformedReason},
		policyCase{
			"first malformed scope wins over a later malformed top-level block",
			`{"planning":{"autonomy":"lean"},"projects":[{"slug":"a","path":"a","automerge":{"maxChangedFiles":3,"maxDiffLines":100,"maxSize":"L"}}],"automerge":{"maxChangedFiles":25,"maxDiffLines":800}}`,
			false, "", malformedReason,
		},
		policyCase{
			"a valid squash project scope keeps merge and clears the reason",
			`{"planning":{"autonomy":"lean"},"projects":[{"slug":"a","path":"a","automerge":{"maxChangedFiles":3,"maxDiffLines":100,"maxSize":"L"}},{"slug":"b","path":"b","automerge":{"maxChangedFiles":3,"maxDiffLines":100}}]}`,
			true, "", "",
		},
		policyCase{"a block typed decoding rejects is an error with no reason", leanWith + `{"maxChangedFiles":"x","maxDiffLines":100}}`, false, "committed policy malformed", ""},
		policyCase{"a well-formed block whose mergeMethod is not squash keeps policy not on default branch", leanWith + `{"maxChangedFiles":3,"maxDiffLines":100,"mergeMethod":"merge"}}`, false, "", ""},
	)
}

// assertPolicy expects the lean planning policy every fixture carries, except
// on an Error path where the probe reports no policy at all.
func assertPolicy(t *testing.T, name string, p ReadinessPolicy, wantMerge bool, wantError, wantReason string) {
	t.Helper()
	if !p.Lean && wantError == "" {
		t.Errorf("%s: Lean = false, want true (%+v)", name, p)
	}
	if p.Merge != wantMerge {
		t.Errorf("%s: Merge = %v, want %v (%+v)", name, p.Merge, wantMerge, p)
	}
	if p.Error != wantError {
		t.Errorf("%s: Error = %q, want %q (%+v)", name, p.Error, wantError, p)
	}
	if p.MergeReason != wantReason {
		t.Errorf("%s: MergeReason = %q, want %q (%+v)", name, p.MergeReason, wantReason, p)
	}
}
