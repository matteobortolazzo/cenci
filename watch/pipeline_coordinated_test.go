package main_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// A coordinator can run in a human-looking cenci open session. Exercise the
// binary in that environment, including the no-op paths on a resumed run.
func TestPipelineCoordinatedAuthorization(t *testing.T) {
	fake, repo := t.TempDir(), t.TempDir()
	writeFakeGhTicketView(t, fake, "OPEN", "2026-07-20T19:00:00Z")
	initGitRepoWithCommitForCLITest(t, repo)
	gitCommitPlanFile(t, repo, "42", "add-thing", gitHeadShaForCLITest(t, repo), "2026-07-20T20:00:00Z")
	digest := cliPlanHash(t, repo)
	env := []string{unattendedEnv, "CENCI_ATTENDED_ORIGIN=host-config", "GH_TOKEN=", "GITHUB_TOKEN=", "GH_CONFIG_DIR=" + t.TempDir(), "GH_ENTERPRISE_TOKEN=", "GITHUB_ENTERPRISE_TOKEN=", "GH_HOST="}
	for _, tc := range []struct {
		name, kind, refusal string
	}{
		{"lean", "lean", ""},
		{"trivial", "trivial", ""},
		{"human", "human", ""},
		{"held", "held", "awaiting human plan review"},
		{"absent", "", "authorization unrecorded"},
		{"malformed", "bad", "authorization unreadable"},
		{"changed", "changed", "plan changed since approval"},
	} {
		for _, stage := range []string{"waiting_for_plan_approval", "executed"} {
			t.Run(tc.name+"/"+stage, func(t *testing.T) {
				dir := t.TempDir()
				path := filepath.Join(dir, "42.json")
				var auth string
				if tc.kind != "" {
					kind, sha, extra := tc.kind, digest, ""
					switch kind {
					case "human":
						extra = `,"source":"cli"`
					case "changed":
						kind, sha = "lean", strings.Repeat("0", 64)
					}
					auth = fmt.Sprintf(`,"authorization":{"kind":%q,"planSha256":%q,"recordedAt":"2026-07-20T19:30:00Z"%s}`, kind, sha, extra)
				}
				state := fmt.Sprintf(`{"schemaVersion":2,"id":"42","stage":%q%s}`, stage, auth)
				if err := os.WriteFile(path, []byte(state), 0o600); err != nil {
					t.Fatal(err)
				}
				original := cliAuthorization(t, dir)
				unchanged := func() {
					t.Helper()
					if b, err := os.ReadFile(path); err != nil || string(b) != state {
						t.Fatalf("unexpected state change: %s (%v)", b, err)
					}
				}
				c, out, exit := runPipelineCLIWith(t, fake, env, "plan-check", "42", "--require-authorized", "--repo", repo, "--state-dir", dir, "--repo-slug", "o/r")
				unchanged()
				var result struct {
					Decision string
					Plan     struct{ AuthorizedSHA256 string }
				}
				if err := json.Unmarshal(out, &result); err != nil {
					t.Fatalf("plan-check: %v, %v, %q", exit, err, out)
				}
				if tc.refusal == "" {
					if exit != nil || result.Decision != "resume" || result.Plan.AuthorizedSHA256 != digest || len(c.Errors) != 0 {
						t.Fatalf("expected authorized plan: %v %s", exit, out)
					}
				} else if exit == nil || exit.ExitCode() != 1 || result.Decision != "" || result.Plan.AuthorizedSHA256 != "" || !strings.Contains(strings.Join(c.Errors, " "), tc.refusal) {
					t.Fatalf("expected %q without a decision or digest: %v %s", tc.refusal, exit, out)
				}

				for _, verb := range []string{"plan", "execute"} {
					if verb == "execute" && stage == "waiting_for_plan_approval" && tc.refusal != "" {
						continue // invalid transition, independent of authorization
					}
					c, out, exit := runPipelineCLIWith(t, fake, env, verb, "42", "--use-authorization", digest, "--repo", repo, "--state-dir", dir)
					if tc.refusal != "" {
						if exit == nil || exit.ExitCode() != 1 || c.State != stage || !strings.Contains(strings.Join(c.Errors, " "), tc.refusal) {
							t.Fatalf("%s expected %q: %v %s", verb, tc.refusal, exit, out)
						}
						unchanged()
						continue
					}
					want := "executed"
					if stage == "waiting_for_plan_approval" && verb == "plan" {
						want = "plan_approved"
					}
					if exit != nil || c.State != want || len(c.Errors) != 0 || !reflect.DeepEqual(cliAuthorization(t, dir), original) {
						t.Fatalf("%s must advance without granting anything: %v %s", verb, exit, out)
					}
				}
			})
		}
	}
}

func TestPipelineCoordinatedHandoffDrift(t *testing.T) {
	fake, repo, dir := t.TempDir(), t.TempDir(), t.TempDir()
	writeFakeGhTicketView(t, fake, "OPEN", "2026-07-20T21:00:00Z")
	initGitRepoWithCommitForCLITest(t, repo)
	sha := gitHeadShaForCLITest(t, repo)
	// An S-sized plan: `trivial` is eligible while attended and reads no policy.
	commitPlan := func(createdAt string) {
		t.Helper()
		gitCommitPlanFile(t, repo, "42", "add-thing", sha, createdAt)
		path := filepath.Join(repo, ".plans", "42-add-thing.md")
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, path, strings.Replace(string(b), "do the thing", "### Size Estimate: S", 1))
	}
	commitPlan("2026-07-20T20:00:00Z")
	env := []string{attendedEnv, "GH_TOKEN=", "GITHUB_TOKEN=", "GH_CONFIG_DIR=" + t.TempDir(), "GH_ENTERPRISE_TOKEN=", "GITHUB_ENTERPRISE_TOKEN=", "GH_HOST="}
	cliStep(t, fake, env, dir, repo, "prepare", "42")
	cliStep(t, fake, env, dir, repo, "plan", "42", "--authorization", "trivial")
	digest := cliPlanHash(t, repo)
	_, out, exit := runPipelineCLIWith(t, fake, env, "plan-check", "42", "--require-authorized", "--repo", repo, "--state-dir", dir, "--repo-slug", "o/r")
	if exit != nil || !strings.Contains(string(out), `"decision":"stale"`) || !strings.Contains(string(out), `"authorizedSha256":"`+digest+`"`) {
		t.Fatalf("expected authorized stale plan: %v %s", exit, out)
	}
	cliStep(t, fake, env, dir, repo, "plan", "42", "--use-authorization", digest)
	// Replace the plan between the two transitions. Even a separate valid
	// grant on the new bytes cannot let this worker use its old handoff.
	commitPlan("2026-07-20T20:30:00Z")
	for _, reauthorized := range []bool{false, true} {
		if reauthorized {
			cliStep(t, fake, env, dir, repo, "plan", "42", "--authorization", "trivial")
			if a := cliAuthorization(t, dir); a["kind"] != "trivial" || a["planSha256"] != cliPlanHash(t, repo) {
				t.Fatalf("authorization = %v, want a valid grant on the new bytes", a)
			}
		}
		before := cliAuthorization(t, dir)
		for _, verb := range []string{"plan", "execute"} {
			c, out, exit := runPipelineCLIWith(t, fake, env, verb, "42", "--use-authorization", digest, "--repo", repo, "--state-dir", dir)
			if exit == nil || exit.ExitCode() != 1 || c.State != "plan_approved" || !strings.Contains(strings.Join(c.Errors, " "), "changed") || !reflect.DeepEqual(before, cliAuthorization(t, dir)) {
				t.Fatalf("%s reauthorized=%t: expected refusal on drift: %v %s", verb, reauthorized, exit, out)
			}
		}
	}
}

func TestPipelineCoordinatedRequiresOnePlannedFile(t *testing.T) {
	for _, tc := range []struct{ name, refusal string }{
		{"missing", "no plan file"},
		{"multiple", "multiple plan files"},
		{"draft", "status planned"},
		{"unknown status", "status planned"},
		{"broken state", "could not read pipeline state"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, dir := t.TempDir(), t.TempDir()
			initGitRepoWithCommitForCLITest(t, repo)
			sha := gitHeadShaForCLITest(t, repo)
			const created = "2026-07-20T20:00:00Z"
			switch tc.name {
			case "multiple":
				gitCommitPlanFile(t, repo, "42", "one", sha, created)
				gitCommitPlanFile(t, repo, "42", "two", sha, created)
			case "draft":
				gitCommitPlanFileWithStatus(t, repo, "42", "draft", sha, created, "awaiting-input")
			case "unknown status":
				gitCommitPlanFileWithStatus(t, repo, "42", "draft", sha, created, "other")
			case "broken state":
				if err := os.WriteFile(filepath.Join(dir, "42.json"), []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			c, out, exit := runPipelineCLI(t, "", "plan-check", "42", "--require-authorized", "--repo", repo, "--state-dir", dir)
			if exit == nil || exit.ExitCode() != 1 || !strings.Contains(strings.Join(c.Errors, " "), tc.refusal) ||
				strings.Contains(string(out), `"decision"`) || strings.Contains(string(out), `"authorizedSha256"`) {
				t.Fatalf("expected %q and no handoff: %v %s", tc.refusal, exit, out)
			}
		})
	}
}

func TestPipelineCoordinatedUsage(t *testing.T) {
	sha := strings.Repeat("a", 64)
	for _, args := range [][]string{
		{"plan", "42", "--new-plan-sha256", sha},
		{"plan", "42", "--authorization", "trivial", "--new-plan-sha256", ""},
		{"plan", "42", "--authorization", "lean", "--new-plan-sha256", "short"},
		{"plan", "42", "--authorization", "held", "--new-plan-sha256", sha, "--new-plan-sha256", sha},
		{"execute", "42", "--new-plan-sha256", sha},
		{"plan", "42", "--use-authorization", ""},
		{"plan", "42", "--use-authorization", "short"},
		{"plan", "42", "--use-authorization", strings.ToUpper(sha)},
		{"plan", "42", "--use-authorization", sha, "--approve"},
		{"plan", "42", "--use-authorization", sha, "--authorization", "lean"},
		{"plan", "42", "--use-authorization", sha, "--use-authorization", sha},
		{"review", "42", "--use-authorization", sha},
		{"plan-check", "42", "--require-authorized", "--replan-requested"},
		{"plan-check", "42", "--require-authorized", "--dispatch-replan"},
	} {
		_, out, exit := runPipelineCLI(t, "", append(args, "--state-dir", t.TempDir(), "--repo", t.TempDir())...)
		if exit == nil || exit.ExitCode() != 2 || len(out) > 0 {
			t.Errorf("%v: expected usage error, got %v %q", args, exit, out)
		}
	}
}

// The coordinated calls keep their digest and record checks and are not
// re-checked against tip policy (#2056).
func TestPipelineCoordinatedUseAuthorizationIsNotRechecked(t *testing.T) {
	env := []string{unattendedEnv}
	r := newTipRepo(t)
	control := r
	control.stateDir = t.TempDir()
	for _, repo := range []tipRepo{r, control} {
		repo.step(t, env, "prepare", "42")
		repo.step(t, env, "plan", "42", "--authorization", "lean")
	}
	r.commitConfig(t, sensitiveTipConfig)

	// Positive control: the unpinned approve reads the policy once and refuses.
	reads := r.policyReads(t)
	if c, _, code := control.run(t, env, "plan", "42", "--approve"); code != 1 || r.policyReads(t) != reads+1 {
		t.Fatalf("unpinned approve: exit = %d errors = %v policy reads = %d, want one read and a refusal", code, c.Errors, r.policyReads(t)-reads)
	}

	before, digest, reads := cliRawAuthorization(t, r.stateDir), cliPlanHash(t, r.repo), r.policyReads(t)
	for _, step := range []struct{ verb, state string }{{"plan", "plan_approved"}, {"execute", "executed"}} {
		if c := r.step(t, env, step.verb, "42", "--use-authorization", digest); c.State != step.state {
			t.Errorf("%s: state = %q, want %q", step.verb, c.State, step.state)
		}
	}
	if got := cliRawAuthorization(t, r.stateDir); got != before {
		t.Errorf("authorization = %s, want it unchanged (%s)", got, before)
	}
	if got := r.policyReads(t); got != reads {
		t.Errorf("policy reads = %d, want %d", got, reads)
	}
}

// The first grant is also a race boundary. In particular, the later
// --use-authorization check cannot undo a hold overwritten at persist time.
func TestPipelineCoordinatedFirstGrant(t *testing.T) {
	shared := newTipRepo(t)
	for _, tc := range []struct {
		name, kind, prior, refusal string
	}{
		{"trivial", "trivial", "", ""},
		{"lean", "lean", "", ""},
		{"hold", "held", "", ""},
		{"computed hold", "lean", "disqualified", ""},
		{"changed before persist", "lean-decided", "replaced", "changed"},
		{"competing held replacement", "trivial", "replaced and held", "already"},
		{"same bytes held", "lean", "held", "already"},
		{"unreadable record", "lean", "unreadable", "already"},
		{"another grant", "held", "lean", "already"},
		{"draft", "lean", "awaiting-input", "status planned"},
		{"recorded worktree", "lean", "worktree", "worktree or PR is already recorded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := shared
			r.stateDir = t.TempDir()
			path := filepath.Join(r.stateDir, "42.json")
			front, body := "status: planned", tipPlanBody
			switch tc.prior {
			case "disqualified":
				body = sensitivePlanBody
			case "awaiting-input":
				front = "status: awaiting-input"
			}
			r.writePlan(t, "42-add-thing.md", front, body)
			digest := cliPlanHash(t, r.repo)
			if strings.HasPrefix(tc.prior, "replaced") {
				r.writePlan(t, "42-add-thing.md", front, body+"\nedited\n")
			}
			state := `{"schemaVersion":2,"id":"42","stage":"prepared"}`
			if tc.prior == "worktree" {
				state = `{"schemaVersion":2,"id":"42","stage":"prepared","worktreePath":"/other"}`
			}
			if tc.prior == "unreadable" {
				state = `{"schemaVersion":2,"id":"42","stage":"prepared","authorization":{"kind":"unknown"}}`
			}
			if err := os.WriteFile(path, []byte(state), 0o600); err != nil {
				t.Fatal(err)
			}
			switch tc.prior {
			case "held", "replaced and held":
				r.step(t, nil, "plan", "42", "--authorization", "held")
			case "lean":
				r.step(t, nil, "plan", "42", "--authorization", "lean")
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			reads := r.policyReads(t)
			// Refusals hold even for an attended session; an eligible lean grant
			// needs an unattended one.
			posture := attendedEnv
			if tc.refusal == "" {
				posture = unattendedEnv
			}
			c, _, code := r.run(t, []string{posture}, "plan", "42", "--authorization", tc.kind, "--new-plan-sha256", digest)
			if tc.refusal == "" {
				want := tc.kind
				if tc.prior == "disqualified" {
					want = "held"
				}
				a := cliAuthorization(t, r.stateDir)
				if code != 0 || c.State != "waiting_for_plan_approval" || a["kind"] != want || a["planSha256"] != digest {
					t.Fatalf("exit = %d state = %q errors = %v record = %v, want a new %s record on the pinned digest", code, c.State, c.Errors, a, want)
				}
				// Positive control for the "no policy read" assertion below.
				if read := r.policyReads(t) > reads; read != (tc.kind == "lean") {
					t.Errorf("policy read = %t, want one for lean only", read)
				}
				return
			}
			if code != 1 || !strings.Contains(strings.Join(c.Errors, " "), tc.refusal) {
				t.Fatalf("exit = %d errors = %v, want %q refusal", code, c.Errors, tc.refusal)
			}
			if after, err := os.ReadFile(path); err != nil || string(before) != string(after) {
				t.Fatalf("state changed despite refusal: %v %s", err, after)
			}
			if got := r.policyReads(t); got != reads {
				t.Errorf("policy reads = %d, want %d: a guard refusal reads no policy", got, reads)
			}
		})
	}
}
