package babysit

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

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
