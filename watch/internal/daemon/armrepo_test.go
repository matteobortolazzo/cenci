package daemon

// #2111: babysit state is keyed on the exact repository spelling, and the arming
// child no longer asks GitHub for it, so the daemon admits a forwarded arm only
// for the spelling GitHub itself reports.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/babysit"
)

// requireArmLeftNoTrace checks that a refused arm of (repo, 42) reserved, wrote and
// started nothing.
func requireArmLeftNoTrace(t *testing.T, d *Daemon, calls *armSeamCalls, repo string) {
	t.Helper()
	if s := calls.start.Load(); s != 0 {
		t.Errorf("starts = %d, want 0", s)
	}
	if _, err := os.Stat(babysit.SupervisionRecordPathForTest(repo, "42")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stat of the supervision record = %v, want it not to exist", err)
	}
	if n := len(d.armReservations.pending); n != 0 {
		t.Errorf("supervisor-cap reservations = %d, want 0", n)
	}
}

// A container forwards `stop` for o/r, re-cases its origin and arms O/R. No
// supervisor is live, so only the canonical-name check stands between it and a
// state with no automerge pin and no holds.
func TestHostArmSpawn_RefusesAnOffCaseArmOfAStoppedSupervisor(t *testing.T) {
	d := newArmSpawnTestDaemon()
	calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), okStart())
	var asked []string
	armCanonicalRepo = func(_ context.Context, repo string) (string, error) {
		asked = append(asked, repo)
		return "o/r", nil
	}
	captureLog(t)
	if err := os.MkdirAll(calls.stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stateFile := filepath.Join(calls.stateDir, filepath.Base(babysit.SupervisionRecordPathForTest("o/r", "42")))
	const stopped = `{"pr":"42","repo":"o/r","status":"stopped","holdReason":"launch target missing",` +
		`"automergePin":{"closingIssues":[7],"baseRef":"main","pinnedAt":"2026-01-01T00:00:00Z"}}`
	if err := os.WriteFile(stateFile, []byte(stopped), 0o600); err != nil {
		t.Fatal(err)
	}

	resp := d.hostArmSpawn(armReqFor("O/R", 42))

	if resp != nack(ReasonArmHostRepoNotFound) {
		t.Errorf("resp = %+v, want %+v", resp, nack(ReasonArmHostRepoNotFound))
	}
	if want := []string{"O/R"}; !slices.Equal(asked, want) {
		t.Errorf("canonical-name lookups = %q, want %q", asked, want)
	}
	requireArmLeftNoTrace(t, d, calls, "O/R")
	got, err := os.ReadFile(stateFile)
	if err != nil || string(got) != stopped {
		t.Errorf("stopped state = %q, %v; want it byte for byte, pin and hold intact", got, err)
	}
	entries, err := filepath.Glob(filepath.Join(calls.stateDir, "*.json"))
	if err != nil || len(entries) != 1 {
		t.Errorf("state files = %q, %v; want only the stopped one", entries, err)
	}
}

// Every lookup that does not answer the request's own spelling refuses the arm
// before anything is reserved, written or started.
func TestHostArmSpawn_CanonicalRepoRefusals(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer string
		err    error
		want   string
	}{
		{"gh failure", "", errors.New("gh repo view: HTTP 401"), ReasonArmHostRepoProbeFailed},
		{"deadline", "", errors.Join(errors.New("gh repo view"), context.DeadlineExceeded), ReasonArmResolutionTimedOut},
		{"renamed repository", "o/renamed", nil, ReasonArmHostRepoNotFound},
		{"other letter case", "O/r", nil, ReasonArmHostRepoNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newArmSpawnTestDaemon()
			calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), okStart())
			armCanonicalRepo = func(context.Context, string) (string, error) { return tc.answer, tc.err }
			captureLog(t)

			resp := d.hostArmSpawn(armReqFor("o/r", 42))

			if resp != nack(tc.want) {
				t.Errorf("resp = %+v, want %+v", resp, nack(tc.want))
			}
			requireArmLeftNoTrace(t, d, calls, "o/r")
		})
	}
}

// The canonical spelling is admitted, and it is the string the child is handed.
func TestHostArmSpawn_AdmitsTheCanonicalSpelling(t *testing.T) {
	d := newArmSpawnTestDaemon()
	calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), okStart())
	var bounded bool
	armCanonicalRepo = func(ctx context.Context, _ string) (string, error) {
		deadline, ok := ctx.Deadline()
		bounded = ok && time.Until(deadline) <= armSpawnBudget
		return "Owner/Repo", nil
	}
	captureLog(t)

	resp := d.hostArmSpawn(armReqFor("Owner/Repo", 42))

	if !resp.OK {
		t.Fatalf("resp = %+v, want an ack", resp)
	}
	if !bounded {
		t.Error("the lookup context has no deadline inside armSpawnBudget")
	}
	if env := calls.capturedCmd().Env; !slices.Contains(env, "CENCI_BABYSIT_ARM_REPO=Owner/Repo") {
		t.Errorf("child env lacks CENCI_BABYSIT_ARM_REPO=Owner/Repo: %q", env)
	}
}

// installShimGh puts a `gh` first on PATH that runs body.
func installShimGh(t *testing.T, body string) {
	t.Helper()
	shim := t.TempDir()
	if err := os.WriteFile(filepath.Join(shim, "gh"), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shim+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// The real lookup names the repository explicitly and runs outside any checkout,
// with no GH_REPO to answer for it.
func TestGhCanonicalRepo_AsksGitHubFromAHostPrivateDirectory(t *testing.T) {
	log := filepath.Join(t.TempDir(), "gh.log")
	installShimGh(t, "{ pwd; printf '%s\\n' \"$*\" \"GH_REPO=${GH_REPO-unset}\"; } > '"+log+"'\n"+
		"printf '{\"nameWithOwner\":\"O/R\"}\\n'\n")
	t.Setenv("GH_REPO", "evil/repo")

	got, err := ghCanonicalRepo(t.Context(), "o/r")

	if err != nil || got != "O/R" {
		t.Fatalf("ghCanonicalRepo = %q, %v; want O/R", got, err)
	}
	want := []string{"/", "repo view o/r --json nameWithOwner", "GH_REPO=unset"}
	if lines := readCallLog(t, log); !slices.Equal(lines, want) {
		t.Errorf("gh saw %q, want %q", lines, want)
	}
}

// Anything but one well-formed owner/name from a successful gh is an error.
func TestGhCanonicalRepo_FailsClosed(t *testing.T) {
	answer := func(json string) string { return "printf '%s' '" + json + "'\n" }
	for name, body := range map[string]string{
		"non-zero exit with a usable answer": answer(`{"nameWithOwner":"o/r"}`) + "exit 1\n",
		"not JSON":                           answer(`o/r`),
		"trailing data":                      answer(`{"nameWithOwner":"o/r"} extra`),
		"no name":                            answer(`{}`),
		"not owner/name":                     answer(`{"nameWithOwner":"o/r/x"}`),
		"dot segment":                        answer(`{"nameWithOwner":"o/.."}`),
		"over the stdout cap":                answer(`{"nameWithOwner":"o/r"}`) + "head -c 100000 /dev/zero | tr '\\0' ' '\n",
	} {
		t.Run(name, func(t *testing.T) {
			installShimGh(t, body)
			got, err := ghCanonicalRepo(t.Context(), "o/r")
			if err == nil {
				t.Fatalf("ghCanonicalRepo = %q, nil; want an error", got)
			}
			if errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("err = %v, want it not to read as a timeout", err)
			}
		})
	}
}

func TestGhCanonicalRepo_DeadlineReadsAsATimeout(t *testing.T) {
	installShimGh(t, "exec sleep 30\n")
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()

	_, err := ghCanonicalRepo(ctx, "o/r")

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
}
