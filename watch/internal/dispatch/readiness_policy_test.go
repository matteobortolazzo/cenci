package dispatch

import "testing"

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
