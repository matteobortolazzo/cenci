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

// -- cenci planning sensitive-exemptions [--dir PATH] --json (#1621) --------
//
// The resolver's statuses are pinned in internal/dispatch/sensitiveexempt_test.go
// against real bare remotes. These binary tests pin the CLI contract around it:
// usage errors exit 2, --json is required, a resolved result always exits 0 with
// one JSON object whose key set is fixed, and the two classes that need no
// network or `gh` (a non-git directory, a repo with no origin) fail closed as
// unreadable.

var sensitiveExemptionsKeys = []string{"detail", "exemptions", "ignored", "ref", "status"}

// runSensitiveExemptions runs the real binary and returns its stdout, stderr
// and exit code.
func runSensitiveExemptions(t *testing.T, dir string, args ...string) (stdout, stderr string, exit int) {
	t.Helper()
	cmd := exec.Command(binaryPath, append([]string{"planning", "sensitive-exemptions"}, args...)...)
	cmd.Dir = dir
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	if exitErr, ok := err.(*exec.ExitError); ok {
		return outBuf.String(), errBuf.String(), exitErr.ExitCode()
	}
	if err != nil {
		t.Fatalf("running planning sensitive-exemptions %v: %v", args, err)
	}
	return outBuf.String(), errBuf.String(), 0
}

// assertUnreadableJSON checks one resolved-and-failed-closed result: exit 0,
// one JSON line, the pinned key set, status unreadable and an empty array.
func assertUnreadableJSON(t *testing.T, stdout, stderr string, exit int) {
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
	if !reflect.DeepEqual(keys, sensitiveExemptionsKeys) {
		t.Errorf("JSON keys = %v, want %v", keys, sensitiveExemptionsKeys)
	}
	var status string
	if err := json.Unmarshal(raw["status"], &status); err != nil || status != "unreadable" {
		t.Errorf("status = %s, want \"unreadable\"", raw["status"])
	}
	if string(raw["exemptions"]) != "[]" {
		t.Errorf("exemptions = %s, want []", raw["exemptions"])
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

func TestPlanningSensitiveExemptions_NonGitDirIsUnreadable(t *testing.T) {
	stdout, stderr, exit := runSensitiveExemptions(t, t.TempDir(), "--json", "--dir", t.TempDir())
	assertUnreadableJSON(t, stdout, stderr, exit)
}

// TestPlanningSensitiveExemptions_DefaultsDirToCwd: --dir defaults to the
// current directory.
func TestPlanningSensitiveExemptions_DefaultsDirToCwd(t *testing.T) {
	stdout, stderr, exit := runSensitiveExemptions(t, t.TempDir(), "--json")
	assertUnreadableJSON(t, stdout, stderr, exit)
}

// TestPlanningSensitiveExemptions_NoOriginIsUnreadable: edge case 4.
func TestPlanningSensitiveExemptions_NoOriginIsUnreadable(t *testing.T) {
	dir := t.TempDir()
	runGit(t, dir, "init")
	stdout, stderr, exit := runSensitiveExemptions(t, t.TempDir(), "--dir", dir, "--json")
	assertUnreadableJSON(t, stdout, stderr, exit)
}

// TestPlanningSensitiveExemptions_JSONIsRequired: without --json the verb is a
// usage error with a one-line hint on stderr and nothing on stdout.
func TestPlanningSensitiveExemptions_JSONIsRequired(t *testing.T) {
	stdout, stderr, exit := runSensitiveExemptions(t, t.TempDir(), "--dir", t.TempDir())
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

func TestPlanningSensitiveExemptions_UsageErrorsExit2(t *testing.T) {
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
			stdout, stderr, exit := runSensitiveExemptions(t, t.TempDir(), c.args...)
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

// TestPlanningSensitiveExemptions_NoSubcommandHintNamesVerb: the "expected a
// subcommand" hint lists the new verb beside attended.
func TestPlanningSensitiveExemptions_NoSubcommandHintNamesVerb(t *testing.T) {
	cmd := exec.Command(binaryPath, "planning")
	out, err := cmd.CombinedOutput()
	exitErr, ok := err.(*exec.ExitError)
	if !ok || exitErr.ExitCode() != 2 {
		t.Fatalf("planning (no subcommand): err = %v (out %q), want exit 2", err, out)
	}
	for _, want := range []string{"attended", "sensitive-exemptions"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("hint = %q, want it to name %q", out, want)
		}
	}
}

// TestPlanningSensitiveExemptions_HelpListsVerb: the `cenci` help listing
// carries one line for the verb.
func TestPlanningSensitiveExemptions_HelpListsVerb(t *testing.T) {
	out, _ := exec.Command(binaryPath, "--help").CombinedOutput()
	if !strings.Contains(string(out), "planning sensitive-exemptions [--dir PATH] --json") {
		t.Errorf("help does not list the verb:\n%s", out)
	}
}
