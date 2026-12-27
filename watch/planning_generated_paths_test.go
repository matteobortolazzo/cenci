package main_test

import (
	"bytes"
	"encoding/json"
	"os/exec"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// -- cenci planning generated-paths [--dir PATH] --json (#1708) -------------
//
// The resolver's statuses are pinned in internal/dispatch/generatedpaths_test.go
// against real bare remotes. These binary tests pin the CLI contract around it,
// mirroring planning_sensitive_exemptions_test.go: usage errors exit 2, --json
// is required, a resolved result always exits 0 with one JSON object whose key
// set is fixed, and the two classes that need no network or `gh` (a non-git
// directory, a repo with no origin) fail closed as unreadable.

var generatedPathsKeys = []string{"detail", "globs", "ignored", "ref", "status"}

// planningVerbList is the exact list the no-subcommand hint and the
// unknown-subcommand error both end with.
const planningVerbList = "attended, sensitive-exemptions, generated-paths or eligibility"

// runGeneratedPaths runs the real binary and returns its stdout, stderr and
// exit code.
func runGeneratedPaths(t *testing.T, dir string, args ...string) (stdout, stderr string, exit int) {
	t.Helper()
	cmd := exec.Command(binaryPath, append([]string{"planning", "generated-paths"}, args...)...)
	cmd.Dir = dir
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	if exitErr, ok := err.(*exec.ExitError); ok {
		return outBuf.String(), errBuf.String(), exitErr.ExitCode()
	}
	if err != nil {
		t.Fatalf("running planning generated-paths %v: %v", args, err)
	}
	return outBuf.String(), errBuf.String(), 0
}

// assertGeneratedPathsUnreadableJSON checks one resolved-and-failed-closed
// result: exit 0, one JSON line, the pinned key set, status unreadable and an
// empty (never null) globs array.
func assertGeneratedPathsUnreadableJSON(t *testing.T, stdout, stderr string, exit int) {
	t.Helper()
	if exit != 0 {
		t.Fatalf("exit = %d, want 0 once the JSON is written (stdout %q, stderr %q)", exit, stdout, stderr)
	}
	if strings.Count(strings.TrimSuffix(stdout, "\n"), "\n") != 0 {
		t.Errorf("stdout = %q, want one JSON line", stdout)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(stdout), &raw); err != nil {
		t.Fatalf("stdout is not one JSON object: %v\n%s", err, stdout)
	}
	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if !reflect.DeepEqual(keys, generatedPathsKeys) {
		t.Errorf("JSON keys = %v, want %v", keys, generatedPathsKeys)
	}
	var status string
	if err := json.Unmarshal(raw["status"], &status); err != nil || status != "unreadable" {
		t.Errorf("status = %s, want \"unreadable\"", raw["status"])
	}
	if string(raw["globs"]) != "[]" {
		t.Errorf("globs = %s, want []", raw["globs"])
	}
	if string(raw["ignored"]) != "0" {
		t.Errorf("ignored = %s, want 0", raw["ignored"])
	}
	if string(raw["ref"]) != `""` {
		t.Errorf("ref = %s, want an empty string", raw["ref"])
	}
	var detail string
	if err := json.Unmarshal(raw["detail"], &detail); err != nil || detail == "" {
		t.Errorf("detail = %s, want the failure class", raw["detail"])
	}
}

func TestPlanningGeneratedPaths_NonGitDirIsUnreadable(t *testing.T) {
	stdout, stderr, exit := runGeneratedPaths(t, t.TempDir(), "--json", "--dir", t.TempDir())
	assertGeneratedPathsUnreadableJSON(t, stdout, stderr, exit)
}

// TestPlanningGeneratedPaths_DefaultsDirToCwd: --dir defaults to the current
// directory.
func TestPlanningGeneratedPaths_DefaultsDirToCwd(t *testing.T) {
	stdout, stderr, exit := runGeneratedPaths(t, t.TempDir(), "--json")
	assertGeneratedPathsUnreadableJSON(t, stdout, stderr, exit)
}

func TestPlanningGeneratedPaths_NoOriginIsUnreadable(t *testing.T) {
	dir := t.TempDir()
	runGit(t, dir, "init")
	stdout, stderr, exit := runGeneratedPaths(t, t.TempDir(), "--dir", dir, "--json")
	assertGeneratedPathsUnreadableJSON(t, stdout, stderr, exit)
}

// TestPlanningGeneratedPaths_JSONIsRequired: without --json the verb is a usage
// error with a one-line hint on stderr and nothing on stdout.
func TestPlanningGeneratedPaths_JSONIsRequired(t *testing.T) {
	stdout, stderr, exit := runGeneratedPaths(t, t.TempDir(), "--dir", t.TempDir())
	if exit != 2 {
		t.Fatalf("exit = %d, want 2 (stdout %q, stderr %q)", exit, stdout, stderr)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty on a usage error", stdout)
	}
	if !strings.Contains(stderr, "--json") {
		t.Errorf("stderr = %q, want a hint naming --json", stderr)
	}
	if strings.Count(strings.TrimSuffix(stderr, "\n"), "\n") != 0 {
		t.Errorf("stderr = %q, want a one-line hint", stderr)
	}
}

func TestPlanningGeneratedPaths_UsageErrorsExit2(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"extra positional", []string{"--json", "extra"}, "unexpected argument"},
		{"unknown flag", []string{"--json", "--nope"}, "nope"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			stdout, stderr, exit := runGeneratedPaths(t, t.TempDir(), c.args...)
			if exit != 2 {
				t.Fatalf("exit = %d, want 2 (stdout %q, stderr %q)", exit, stdout, stderr)
			}
			if stdout != "" {
				t.Errorf("stdout = %q, want empty on a usage error", stdout)
			}
			if !strings.Contains(stderr, c.want) {
				t.Errorf("stderr = %q, want it to contain %q", stderr, c.want)
			}
		})
	}
}

// TestPlanningGeneratedPaths_NoSubcommandHintNamesAllVerbs: the "expected a
// subcommand" hint lists every verb.
func TestPlanningGeneratedPaths_NoSubcommandHintNamesAllVerbs(t *testing.T) {
	out, err := exec.Command(binaryPath, "planning").CombinedOutput()
	exitErr, ok := err.(*exec.ExitError)
	if !ok || exitErr.ExitCode() != 2 {
		t.Fatalf("planning (no subcommand): err = %v (out %q), want exit 2", err, out)
	}
	if !strings.Contains(string(out), planningVerbList) {
		t.Errorf("hint = %q, want it to list %q", out, planningVerbList)
	}
}

// TestPlanningGeneratedPaths_UnknownSubcommandNamesAllVerbs: the unknown
// subcommand error names the offender and lists every verb.
func TestPlanningGeneratedPaths_UnknownSubcommandNamesAllVerbs(t *testing.T) {
	out, err := exec.Command(binaryPath, "planning", "bogus-verb").CombinedOutput()
	exitErr, ok := err.(*exec.ExitError)
	if !ok || exitErr.ExitCode() != 2 {
		t.Fatalf("planning bogus-verb: err = %v (out %q), want exit 2", err, out)
	}
	for _, want := range []string{"bogus-verb", planningVerbList} {
		if !strings.Contains(string(out), want) {
			t.Errorf("error = %q, want it to contain %q", out, want)
		}
	}
}

// TestPlanningGeneratedPaths_HelpListsVerb: the `cenci` help listing carries
// the verb line and its one-line description.
func TestPlanningGeneratedPaths_HelpListsVerb(t *testing.T) {
	out, _ := exec.Command(binaryPath, "--help").CombinedOutput()
	help := string(out)
	if !strings.Contains(help, "planning generated-paths [--dir PATH] --json") {
		t.Errorf("help does not list the verb:\n%s", help)
	}
	if !strings.Contains(help, "sizing.generatedPaths") {
		t.Errorf("help does not describe the key the verb reads:\n%s", help)
	}
}
