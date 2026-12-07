package dispatch

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSetupPreservesOtherEnrollmentsAndReplaysWithoutWriting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	const second = `{"repo":"o/s","dir":"/s","session":"s","unknown":true}`
	const third = `{"vendor":{"threshold":1e+1},"repo":"o/t","filters":{"labelsAny":["bug"]},"concurrencyCap":4,"session":"t","dir":"/t"}`
	before := `{"dispatch":{"repos":[{"repo":"o/r","dir":"/work","session":"existing","filters":{},"future":7},` + second + "," + third + `]},"unknown":"top"}`
	if err := os.WriteFile(path, []byte(before), 0600); err != nil {
		t.Fatal(err)
	}
	opts := SetupChoices{Identity: RepoIdentity{Repo: "o/r", Dir: "/work"}, Mode: "pr-only", Agent: "claude", Capacity: 2, Session: "existing", PlanRefined: true, Loop: true}
	plan, err := PreviewSetup(path, opts)
	if err != nil {
		t.Fatal(err)
	}
	current, _ := os.ReadFile(path)
	if string(current) != before {
		t.Fatal("preview mutated config")
	}
	if err := plan.Apply(); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path)
	if err != nil || len(cfg.Repos) != 3 || !cfg.LoopEnabled || !cfg.PlanRefined || string(cfg.Repos[0].Mode) != `"pr-only"` {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
	after, _ := os.ReadFile(path)
	var compact bytes.Buffer
	if err := json.Compact(&compact, after); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(compact.String(), second) || !strings.Contains(compact.String(), third) {
		t.Fatalf("setup reserialized unrelated objects: %s", &compact)
	}
	for _, want := range []string{`"unknown": true`, `"future": 7`, `"unknown": "top"`, `"filters": {}`, `"session": "existing"`} {
		if !strings.Contains(string(after), want) {
			t.Fatalf("lost %s: %s", want, after)
		}
	}
	plan, err = PreviewSetup(path, opts)
	if err != nil || len(plan.Changes) != 0 {
		t.Fatalf("second preview: %+v %v", plan, err)
	}
	if err := plan.Apply(); err != nil {
		t.Fatal(err)
	}
	current, _ = os.ReadFile(path)
	if string(current) != string(after) {
		t.Fatal("rerun changed bytes")
	}
	if _, _, err := EnrollRepo(path, RepoIdentity{Repo: "o/r", Dir: "/new"}, ""); err != nil {
		t.Fatal(err)
	}
	current, _ = os.ReadFile(path)
	if !strings.Contains(string(current), `"future": 7`) || !strings.Contains(string(current), `"unknown": true`) {
		t.Fatal("enroll lost unknown repo keys")
	}
}

func TestSetupTurnsTheLoopOnOnlyWhenAuthorized(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	opts := SetupChoices{Identity: RepoIdentity{Repo: "o/r", Dir: "/work"}, Mode: "pr-only", Agent: "claude", Capacity: 1, Session: "s"}
	plan, err := PreviewSetup(path, opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range plan.Changes {
		if strings.HasPrefix(change, "dispatch.loopEnabled") || strings.HasPrefix(change, "dispatch.daemonInterval") {
			t.Fatalf("loop switch changed without authorization: %q", change)
		}
	}
	if plan.FleetChange {
		t.Fatal("withheld loop switch reported as a fleet change")
	}
	opts.Loop = true
	plan, err = PreviewSetup(path, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.FleetChange || !slices.Contains(plan.Changes, "dispatch.loopEnabled = true") {
		t.Fatalf("authorized loop switch missing: %q", plan.Changes)
	}
}

func TestSetupDeclineAndStalePreview(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	opts := SetupChoices{Identity: RepoIdentity{Repo: "o/r", Dir: "/work"}, Decline: true}
	p, err := PreviewSetup(path, opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"changed":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := p.Apply(); err == nil {
		t.Fatal("applied stale preview")
	}
	p, err = PreviewSetup(path, opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Apply(); err != nil {
		t.Fatal(err)
	}
	got, err := Onboarding(path, "o/r")
	if err != nil || got != "declined" {
		t.Fatalf("record=%s err=%v", got, err)
	}
	e, err := QueryEnrollment(path, "o/r")
	if err != nil || e.Enrolled {
		t.Fatalf("enrollment %+v %v", e, err)
	}
	if err := os.WriteFile(path, []byte(`{"onboarding":42}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := PreviewSetup(path, opts); err == nil {
		t.Fatal("malformed history was overwritten")
	}
}
func TestSetupIdentityFollowsPrimaryCheckout(t *testing.T) {
	dir := t.TempDir()
	main := filepath.Join(dir, "main")
	runGit(t, dir, "init", main)
	runGit(t, main, "remote", "add", "origin", "git@github.com:o/r.git")
	runGit(t, main, "-c", "user.name=test", "-c", "user.email=t@localhost", "commit", "--allow-empty", "-m", "fixture")
	linked := filepath.Join(dir, "linked")
	runGit(t, main, "worktree", "add", "-b", "feature", linked)
	got, err := SetupIdentity(linked)
	if err != nil || got.Dir != main || got.Repo != "o/r" {
		t.Fatalf("linked identity %+v %v", got, err)
	}
	separate := filepath.Join(dir, "separate")
	runGit(t, dir, "init", "--separate-git-dir="+filepath.Join(dir, "admin"), separate)
	runGit(t, separate, "remote", "add", "origin", "https://github.com/o/else.git")
	got, err = SetupIdentity(separate)
	if err != nil || got.Dir != separate || got.Repo != "o/else" {
		t.Fatalf("separate identity %+v %v", got, err)
	}
	runGit(t, separate, "remote", "set-url", "origin", "https://other.invalid/o/else.git")
	if _, err := SetupIdentity(separate); err == nil {
		t.Fatal("accepted non-GitHub origin")
	}
}
func TestSetupAndEnrollmentSerializeConfigPublication(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	plan, err := PreviewSetup(path, SetupChoices{Identity: RepoIdentity{Repo: "o/r", Dir: "/r"}, Mode: "off", Agent: "claude", Capacity: 1, Session: "cenci"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := EnrollRepo(path, RepoIdentity{Repo: "other/new", Dir: "/new"}, "work"); err != nil {
		t.Fatal(err)
	}
	if err := plan.Apply(); err == nil {
		t.Fatal("setup overwrote a newly enrolled repo")
	}
	enrollment, err := QueryEnrollment(path, "other/new")
	if err != nil || !enrollment.Enrolled {
		t.Fatalf("concurrent enrollment: %+v %v", enrollment, err)
	}
	if got, _ := Onboarding(path, "o/r"); got != "" {
		t.Fatal("failed setup recorded onboarding")
	}
}

func TestMalformedOfferRequiresAnExplicitReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	original := []byte(`{"onboarding":{"o/r":false,"o/other":"configured"}}`)
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := Onboarding(path, "o/r"); got != "" || err == nil {
		t.Fatal("reported malformed offer as valid")
	}
	p, err := PreviewSetup(path, SetupChoices{Identity: RepoIdentity{Repo: "o/r"}, Decline: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Changes) != 1 || !strings.Contains(p.Changes[0], "replace unreadable offer record") {
		t.Fatalf("silent replacement: %q", p.Changes)
	}
	got, _ := os.ReadFile(path)
	if !bytes.Equal(got, original) {
		t.Fatal("preview edited malformed history")
	}
	if err := p.Apply(); err != nil {
		t.Fatal(err)
	}
	if other, _ := Onboarding(path, "o/other"); other != "configured" {
		t.Fatal("unrelated offer overwritten")
	}
}
func TestSetupCannotPublishAnUnreadableOversizedProfile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	payload := `{"preserve":"` + strings.Repeat("x", (1<<20)-20) + `"}`
	if err := os.WriteFile(path, []byte(payload), 0600); err != nil {
		t.Fatal(err)
	}
	p, err := PreviewSetup(path, SetupChoices{Identity: RepoIdentity{Repo: "o/r", Dir: "/r"}, Mode: "off", Agent: "claude", Capacity: 1, Session: "cenci"})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Apply(); err == nil {
		t.Fatal("published oversized, unreadable config")
	}
	got, _ := os.ReadFile(path)
	if string(got) != payload {
		t.Fatal("failed size check replaced original config")
	}
}

func TestOnboardingSharesGitHubCaseAliases(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	plan, err := PreviewSetup(path, SetupChoices{Identity: RepoIdentity{Repo: "ORG/Repo"}, Decline: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := plan.Apply(); err != nil {
		t.Fatal(err)
	}
	if state, err := Onboarding(path, "org/REPO"); err != nil || state != "declined" {
		t.Fatalf("missing offer %q %v", state, err)
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), `"org/repo"`) {
		t.Fatal("new key was not normalized")
	}
	duplicate := []byte(`{"onboarding":{"org/repo":"declined","Org/Repo":"configured"}}`)
	if err := os.WriteFile(path, duplicate, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := PreviewSetup(path, SetupChoices{Identity: RepoIdentity{Repo: "org/repo"}, Decline: true}); err == nil {
		t.Fatal("ambiguous offers overwritten")
	}
}
