package babysit

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// recycledPIDInventory writes one running supervisor state for o/r#12 whose
// recorded PID answers signal 0 (a live process), with ownership decided by the
// owned and foreign stubs.
func recycledPIDInventory(t *testing.T, status string, owned, foreign bool) {
	t.Helper()
	const pid = 4312
	priorOwned, priorGone, priorForeign := processOwned, processGone, processForeign
	processOwned = func(int, string) bool { return owned }
	processGone = func(int) bool { return false }
	processForeign = func(int, string) bool { return foreign }
	t.Cleanup(func() { processOwned, processGone, processForeign = priorOwned, priorGone, priorForeign })
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir, err := stateDir("")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"repo":"o/r","pr":"12","updatedAt":%q,"pid":%d,"status":%q,"localModeSupport":true}`, time.Now().UTC().Format(time.RFC3339Nano), pid, status)
	if err := os.WriteFile(statePath(dir, "o/r", "12"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

// A supervisor that died in a reboot leaves a running state whose PID now
// belongs to an unrelated process. That is not an active supervisor, exactly as
// supervisorLive treats it.
func TestRecycledPIDIsNotAnActiveSupervisor(t *testing.T) {
	recycledPIDInventory(t, "running", false, true)
	for _, scope := range []string{"", "o/r"} {
		if err := CheckLocalModeSupport(scope); err != nil {
			t.Errorf("scope %q: a dead supervisor's recycled PID blocked setup: %v", scope, err)
		}
	}
	repos, err := ActiveLocalModeRepos()
	if err != nil || len(repos) != 0 {
		t.Fatalf("repos=%v err=%v, want none", repos, err)
	}
}

// supervisorLive keeps a needs-input state live whatever its PID, so the
// inventory does too; the recycled PID proves no capability for it.
func TestRecycledPIDNeedsInputStaysActiveWithoutEvidence(t *testing.T) {
	recycledPIDInventory(t, "needs-input", false, true)
	repos, err := ActiveLocalModeRepos()
	if err != nil || !slices.Equal(repos, []string{"o/r"}) {
		t.Fatalf("repos=%v err=%v", repos, err)
	}
}

// A PID whose ownership cannot be determined (a hidden PID) stays on the
// conservative path: still active, and its recorded capability is not trusted.
func TestUndeterminableOwnershipStaysActiveAndUnverified(t *testing.T) {
	recycledPIDInventory(t, "running", false, false)
	err := CheckLocalModeSupport("o/r")
	if err == nil || !strings.Contains(err.Error(), "o/r#12") {
		t.Fatalf("undeterminable ownership must stay unverified, got %v", err)
	}
	repos, listErr := ActiveLocalModeRepos()
	if listErr != nil || !slices.Equal(repos, []string{"o/r"}) {
		t.Fatalf("repos=%v err=%v", repos, listErr)
	}
}

// defaultProcessForeign reports a definite mismatch only from a readable
// cmdline; an unreadable one is "could not determine".
func TestDefaultProcessForeignSeparatesDefiniteFromUndeterminable(t *testing.T) {
	if !procfsReadable() {
		t.Skip("procfs is not readable on this host")
	}
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	if !defaultProcessForeign(cmd.Process.Pid, "12") {
		t.Error("a live sleep process is definitely not the supervisor for PR 12")
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if defaultProcessForeign(cmd.Process.Pid, "12") {
		t.Error("a reaped pid has no readable cmdline; that is undeterminable, not foreign")
	}
}

func TestUpgradeReadsCapabilitiesFromActiveSupervisors(t *testing.T) {
	prior := processOwned
	processOwned = func(pid int, pr string) bool { return pid == os.Getpid() && pr == "12" }
	t.Cleanup(func() { processOwned = prior })
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir, err := stateDir("")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(repo, pr, fields string) {
		t.Helper()
		if err := os.WriteFile(statePath(dir, repo, pr), []byte(fmt.Sprintf(`{"repo":%q,"pr":%q,"updatedAt":%q,%s}`, repo, pr, time.Now().UTC().Format(time.RFC3339Nano), fields)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("Ow/Old", "11", `"status":"arming"`)
	write("ow/new", "12", fmt.Sprintf(`"pid":%d,"status":"running","localModeSupport":true`, os.Getpid()))
	write("ow/stopped", "13", `"status":"stopped"`)
	if err := CheckLocalModeSupport("ow/new"); err != nil {
		t.Fatal(err)
	}
	for _, scope := range []string{"", "ow/old"} {
		if err := CheckLocalModeSupport(scope); err == nil || !strings.Contains(err.Error(), "#11") || !strings.Contains(err.Error(), "re-arm") {
			t.Errorf("old supervisor %q: %v", scope, err)
		}
	}
	repos, err := ActiveLocalModeRepos()
	if err != nil || !slices.Equal(repos, []string{"ow/new", "ow/old"}) {
		t.Fatalf("repos=%v err=%v", repos, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bad.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := CheckLocalModeSupport("ow/new"); err == nil {
		t.Fatal("unreadable inventory permitted setup")
	}
}
