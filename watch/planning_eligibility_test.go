package main_test

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/pipeline"
)

// -- cenci planning eligibility <id> --authorization K --plan-file P (#1847) --
//
// The read-only pre-evaluation of `plan --authorization`: the same verdict over
// an explicitly named plan file, writing nothing. Reuses the tipRepo fixture of
// the binding call's tests.

const (
	eligibilityPlan      = ".plans/42-add-thing.md"
	eligibilityCandidate = ".plans/.42-add-thing.candidate.md"
)

// runEligibility is one `cenci planning eligibility` call over r, with args
// used verbatim after the verb.
func (r tipRepo) runEligibility(t *testing.T, env []string, args ...string) (stdout, stderr string, exit int) {
	t.Helper()
	cmd := exec.Command(binaryPath, append([]string{"planning", "eligibility"}, args...)...)
	cmd.Dir = r.repo
	cmd.Env = pipelineEnvWith(r.fakeDir, append([]string{"XDG_CONFIG_HOME=" + r.configHome}, env...)...)
	var out, errOut strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("planning eligibility %v: %v", args, err)
		}
		exit = exitErr.ExitCode()
	}
	return out.String(), errOut.String(), exit
}

func (r tipRepo) eligibilityArgs(kind, planFile string) []string {
	return []string{"42", "--authorization", kind, "--plan-file", planFile, "--json", "--state-dir", r.stateDir, "--repo", r.repo}
}

type eligibilityResult struct {
	Decision string              `json:"decision"`
	Reasons  pipeline.HoldReason `json:"reasons"`
	Summary  string              `json:"summary"`
}

// assertEligibility requires a computed verdict: exit 0, one JSON line with
// exactly decision, reasons and summary, holding want (nil: eligible for kind).
func (r tipRepo) assertEligibility(t *testing.T, env []string, kind, planFile string, want []string) (stderr string) {
	t.Helper()
	stdout, stderr, exit := r.runEligibility(t, env, r.eligibilityArgs(kind, planFile)...)
	if exit != 0 || strings.Count(stdout, "\n") != 1 || !strings.HasSuffix(stdout, "\n") {
		t.Fatalf("exit = %d stdout = %q stderr = %q, want 0 and one JSON line", exit, stdout, stderr)
	}
	if want == nil {
		if exact := `{"decision":"` + kind + `","reasons":[],"summary":""}` + "\n"; stdout != exact {
			t.Errorf("stdout = %q, want %q", stdout, exact)
		}
		return stderr
	}
	var keys map[string]json.RawMessage
	var got eligibilityResult
	if err := errors.Join(json.Unmarshal([]byte(stdout), &keys), json.Unmarshal([]byte(stdout), &got)); err != nil {
		t.Fatalf("decode %q: %v", stdout, err)
	}
	if len(keys) != 3 || keys["decision"] == nil || keys["reasons"] == nil || keys["summary"] == nil {
		t.Errorf("stdout = %q, want exactly the keys decision, reasons and summary", stdout)
	}
	var codes []string
	for _, c := range got.Reasons {
		codes = append(codes, string(c.Code))
	}
	if got.Decision != "held" || !slices.Equal(codes, want) {
		t.Errorf("decision = %q codes = %v, want held %v", got.Decision, codes, want)
	}
	if got.Summary != pipeline.HoldFull(got.Reasons) {
		t.Errorf("summary = %q, want %q", got.Summary, pipeline.HoldFull(got.Reasons))
	}
	return stderr
}

// waitForInput moves ticket 42 to waiting_for_input, the resumed draft's stage.
func (r tipRepo) waitForInput(t *testing.T, env []string) {
	t.Helper()
	r.step(t, env, "prepare", "42")
	r.step(t, env, "await-input", "42")
}

func TestPlanningEligibility_EligiblePlanNamesTheRequestedKind(t *testing.T) {
	for _, tc := range []struct {
		kind    string
		waiting bool
	}{
		{kind: "lean"},
		{kind: "lean-decided"},
		{kind: "trivial"},
		{kind: "lean-resumed", waiting: true},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			r := newTipRepo(t)
			env := []string{unattendedEnv}
			if tc.waiting {
				r.waitForInput(t, env)
			}
			if stderr := r.assertEligibility(t, env, tc.kind, eligibilityPlan, nil); stderr != "" {
				t.Errorf("stderr = %q, want none", stderr)
			}
		})
	}
}

// heldEverywhereBody fails every plan-byte rule of the full set.
var heldEverywhereBody = strings.NewReplacer(
	"watch/internal/foo.go", "src/auth/login.go",
	"1. Do it.", "1. Do it, then rm -rf the cache.",
	"### Size Estimate: S", "### Size Estimate: L",
	"### Open Questions\nNone.", "### Open Questions\n- which one?",
).Replace(tipPlanBody)

func TestPlanningEligibility_HeldListsCodesInOrderAndAgreesWithTheBindingCall(t *testing.T) {
	all := []string{"attended", "interactive", "sensitive-path", "open-question", "size", "destructive-signal"}
	for _, tc := range []struct {
		name, kind string
		env        []string
		waiting    bool
		want       []string
	}{
		{name: "lean", kind: "lean", env: []string{attendedEnv}, want: all},
		{name: "lean-decided", kind: "lean-decided", env: []string{attendedEnv}, want: all},
		{name: "lean-resumed", kind: "lean-resumed", env: []string{unattendedEnv}, waiting: true,
			want: []string{"sensitive-path", "destructive-signal"}},
		{name: "lean-resumed outside waiting_for_input", kind: "lean-resumed", env: []string{unattendedEnv},
			want: []string{"inconclusive"}},
		{name: "trivial from waiting_for_input", kind: "trivial", env: []string{unattendedEnv}, waiting: true,
			want: []string{"escalated"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTipRepo(t)
			r.commitConfig(t, `{"planning":{"autonomy":"interactive"}}`)
			r.writePlan(t, "42-add-thing.md", "status: planned", heldEverywhereBody)
			if tc.waiting {
				r.waitForInput(t, tc.env)
			} else {
				r.step(t, tc.env, "prepare", "42")
			}

			r.assertEligibility(t, tc.env, tc.kind, eligibilityPlan, tc.want)
			c := r.step(t, tc.env, "plan", "42", "--authorization", tc.kind)
			r.assertVerdict(t, c, tc.kind, tc.want)
		})
	}
}

func TestPlanningEligibility_FrontMatterNeverChangesTheVerdict(t *testing.T) {
	for _, tc := range []struct {
		name, content string
		want          []string
	}{
		{name: "no front matter", content: tipPlanBody},
		{name: "status awaiting-input", content: "---\nstatus: awaiting-input\n---\n" + tipPlanBody},
		{name: "no status", content: "---\nversion: 1\n---\n" + tipPlanBody},
		{name: "claims approval", content: "---\nstatus: planned\napproval: lean\n---\n" + sensitivePlanBody,
			want: []string{"sensitive-path"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTipRepo(t)
			writeTestFile(t, filepath.Join(r.repo, eligibilityPlan), tc.content)
			r.assertEligibility(t, []string{unattendedEnv}, "lean", eligibilityPlan, tc.want)
		})
	}
}

func TestPlanningEligibility_CandidateIsJudgedWhileTheDraftIsInPlace(t *testing.T) {
	r := newTipRepo(t)
	env := []string{unattendedEnv}
	r.writePlan(t, "42-add-thing.md", "status: awaiting-input", sensitivePlanBody)
	writeTestFile(t, filepath.Join(r.repo, eligibilityCandidate), tipPlanBody)
	r.waitForInput(t, env)

	r.assertEligibility(t, env, "lean-resumed", eligibilityCandidate, nil)
	r.assertEligibility(t, env, "lean-resumed", eligibilityPlan, []string{"sensitive-path"})
}

func TestPlanningEligibility_WritesNothing(t *testing.T) {
	t.Run("recorded state", func(t *testing.T) {
		r := newTipRepo(t)
		env := []string{unattendedEnv}
		r.step(t, env, "prepare", "42")
		if err := os.Remove(filepath.Join(r.stateDir, "42.json.lock")); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(r.repo, eligibilityCandidate), sensitivePlanBody)
		plans := filepath.Join(r.repo, ".plans")
		before := snapshotPaths(t, r.stateDir, plans)

		r.assertEligibility(t, env, "lean", eligibilityPlan, nil)
		r.assertEligibility(t, env, "lean", eligibilityCandidate, []string{"sensitive-path"})

		if after := snapshotPaths(t, r.stateDir, plans); after != before {
			t.Errorf("the preview changed the tree:\nbefore %s\nafter  %s", before, after)
		}
	})
	t.Run("no state directory", func(t *testing.T) {
		r := newTipRepo(t)
		missing := filepath.Join(r.stateDir, "missing")
		repoState := filepath.Join(r.repo, ".cenci", "pipeline")
		for _, extra := range [][]string{{"--repo", r.repo, "--state-dir", missing}, {"--repo", r.repo}} {
			args := append([]string{"42", "--authorization", "lean", "--plan-file", eligibilityPlan, "--json"}, extra...)
			if stdout, stderr, exit := r.runEligibility(t, []string{unattendedEnv}, args...); exit != 0 {
				t.Fatalf("%v: exit = %d stdout = %q stderr = %q, want 0", args, exit, stdout, stderr)
			}
		}
		for _, dir := range []string{missing, repoState} {
			if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("%s: err = %v, want it never created", dir, err)
			}
		}
	})
}

func TestPlanningEligibility_NoStateFileReadsAsNew(t *testing.T) {
	r := newTipRepo(t)
	env := []string{unattendedEnv}
	r.assertEligibility(t, env, "trivial", eligibilityPlan, nil)
	r.assertEligibility(t, env, "lean-resumed", eligibilityPlan, []string{"inconclusive"})
}

func TestPlanningEligibility_UnreadableStateExits1(t *testing.T) {
	for name, plant := range map[string]func(t *testing.T, path string){
		"undecodable": func(t *testing.T, path string) { writeTestFile(t, path, "not json") },
		"a directory": func(t *testing.T, path string) {
			if err := os.Mkdir(path, 0o755); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newTipRepo(t)
			plant(t, filepath.Join(r.stateDir, "42.json"))
			stdout, stderr, exit := r.runEligibility(t, []string{unattendedEnv}, r.eligibilityArgs("lean", eligibilityPlan)...)
			if exit != 1 || stdout != "" || !strings.HasPrefix(stderr, "cenci planning eligibility: ") {
				t.Fatalf("exit = %d stdout = %q stderr = %q, want 1, no stdout and the prefixed error", exit, stdout, stderr)
			}
		})
	}
}

func TestPlanningEligibility_RefusesAnyOtherPlanFile(t *testing.T) {
	const (
		notAllowed = "cenci planning eligibility: --plan-file must be .plans/<id>-<slug>.md or .plans/.<id>-<slug>.candidate.md\n"
		notFound   = "cenci planning eligibility: plan file not found\n"
		unreadable = "cenci planning eligibility: plan file could not be read (it must be a regular file of at most 1048576 bytes)\n"
		badDir     = "cenci planning eligibility: .plans is missing or not a plain directory\n"
	)
	symlink := func(t *testing.T, target, link string) {
		t.Helper()
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, planFile, stderr string
		plant                  func(t *testing.T, r tipRepo)
	}{
		{name: "parent segment", planFile: ".plans/../.plans/42-add-thing.md", stderr: notAllowed},
		{name: "dot-dot in the slug", planFile: ".plans/42-a..b.md", stderr: notAllowed},
		{name: "absolute", planFile: "ABSOLUTE", stderr: notAllowed},
		{name: "nested", planFile: ".plans/done/42-add-thing.md", stderr: notAllowed},
		{name: "outside .plans", planFile: "42-add-thing.md", stderr: notAllowed},
		{name: "dot prefix", planFile: "./.plans/42-add-thing.md", stderr: notAllowed},
		{name: "another ticket", planFile: ".plans/43-add-thing.md", stderr: notAllowed},
		{name: "no slug", planFile: ".plans/42-.md", stderr: notAllowed},
		{name: "hidden without candidate", planFile: ".plans/.42-add-thing.md", stderr: notAllowed},
		{name: "candidate without the dot", planFile: ".plans/42-add-thing.candidate", stderr: notAllowed},
		{name: "empty", planFile: "", stderr: notAllowed},
		{name: "missing file", planFile: ".plans/42-absent.md", stderr: notFound},
		{name: "symlink", planFile: ".plans/42-link.md", stderr: unreadable, plant: func(t *testing.T, r tipRepo) {
			symlink(t, "42-add-thing.md", filepath.Join(r.repo, ".plans", "42-link.md"))
		}},
		{name: "directory", planFile: ".plans/42-dir.md", stderr: unreadable, plant: func(t *testing.T, r tipRepo) {
			if err := os.Mkdir(filepath.Join(r.repo, ".plans", "42-dir.md"), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "fifo", planFile: ".plans/42-fifo.md", stderr: unreadable, plant: func(t *testing.T, r tipRepo) {
			if err := syscall.Mkfifo(filepath.Join(r.repo, ".plans", "42-fifo.md"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "oversized", planFile: ".plans/42-big.md", stderr: unreadable, plant: func(t *testing.T, r tipRepo) {
			writeTestFile(t, filepath.Join(r.repo, ".plans", "42-big.md"), tipPlanBody+strings.Repeat("x", 1<<20))
		}},
		{name: "symlinked .plans", planFile: eligibilityPlan, stderr: badDir, plant: func(t *testing.T, r tipRepo) {
			if err := os.Rename(filepath.Join(r.repo, ".plans"), filepath.Join(r.repo, "elsewhere")); err != nil {
				t.Fatal(err)
			}
			symlink(t, "elsewhere", filepath.Join(r.repo, ".plans"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTipRepo(t)
			if tc.plant != nil {
				tc.plant(t, r)
			}
			planFile := tc.planFile
			if planFile == "ABSOLUTE" {
				planFile = filepath.Join(r.repo, eligibilityPlan)
			}
			stdout, stderr, exit := r.runEligibility(t, []string{unattendedEnv}, r.eligibilityArgs("lean", planFile)...)
			if exit != 1 || stdout != "" || stderr != tc.stderr {
				t.Fatalf("exit = %d stdout = %q stderr = %q, want 1, no stdout and %q", exit, stdout, stderr, tc.stderr)
			}
			if n := r.policyReads(t); n != 0 {
				t.Errorf("policy reads = %d, want none for a refused file", n)
			}
		})
	}
}

func TestPlanningEligibility_UsageErrorsExit2(t *testing.T) {
	ok := []string{"--authorization", "lean", "--plan-file", eligibilityPlan, "--json"}
	with := func(args ...string) []string { return append(append([]string{"42"}, ok...), args...) }
	kind := func(k string) []string { return []string{"42", "--authorization", k, "--plan-file", eligibilityPlan, "--json"} }
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"no arguments", nil},
		{"no id", ok},
		{"non-numeric id", append([]string{"zz-rejected"}, ok...)},
		{"missing --json", []string{"42", "--authorization", "lean", "--plan-file", eligibilityPlan}},
		{"missing --authorization", []string{"42", "--plan-file", eligibilityPlan, "--json"}},
		{"missing --plan-file", []string{"42", "--authorization", "lean", "--json"}},
		{"held kind", kind("held")},
		{"human kind", kind("human")},
		{"unknown kind", kind("zz-rejected")},
		{"extra argument", with("zz-rejected")},
		{"unknown flag", with("--zz-rejected")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTipRepo(t)
			stdout, stderr, exit := r.runEligibility(t, []string{unattendedEnv}, tc.args...)
			if exit != 2 || stdout != "" || !strings.Contains(stderr, "usage: cenci planning eligibility <id>") {
				t.Fatalf("exit = %d stdout = %q stderr = %q, want 2, no stdout and the usage line", exit, stdout, stderr)
			}
			if strings.Contains(stderr, "zz-rejected") {
				t.Errorf("stderr = %q, want the rejected value never echoed", stderr)
			}
		})
	}
}

// A failed policy or attended read is a held verdict (exit 0), named on one
// stderr line under this command's own prefix.
func TestPlanningEligibility_FailedReadsHoldAndNameThemselves(t *testing.T) {
	t.Run("policy", func(t *testing.T) {
		r := newTipRepo(t)
		r.commitConfig(t, `{"planning":{"autonomy":"lean"},"security":{"sensitivePaths":"zz-private/*"}}`)
		stderr := r.assertEligibility(t, []string{unattendedEnv}, "lean", eligibilityPlan, []string{"inconclusive"})
		want := "cenci planning eligibility: security.sensitivePaths policy read is malformed: security.sensitivePaths is not an array\n"
		if stderr != want {
			t.Errorf("stderr = %q, want %q", stderr, want)
		}
	})
	t.Run("planning.attended", func(t *testing.T) {
		r := newTipRepo(t)
		writeTestFile(t, filepath.Join(r.configHome, "cenci", "config.json"), `{"planning":{"attended":"zz-yes"}}`)
		stderr := r.assertEligibility(t, nil, "lean", eligibilityPlan, nil)
		want := "cenci planning eligibility: planning.attended query failed; treating the session as not attended\n"
		if stderr != want {
			t.Errorf("stderr = %q, want %q", stderr, want)
		}
	})
}

func TestPlanningEligibility_HelpListsVerb(t *testing.T) {
	out, _ := exec.Command(binaryPath, "--help").CombinedOutput()
	if want := "planning eligibility <id> --authorization KIND --plan-file .plans/NAME --json"; !strings.Contains(string(out), want) {
		t.Errorf("help does not list %q:\n%s", want, out)
	}
}
