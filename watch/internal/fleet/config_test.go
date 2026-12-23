package fleet

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFleetRegistryRequiresExplicitUniquePinsAndCapabilities(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fleet.json")
	const one = `{"name":"box","id":"11111111111111111111111111111111","agents":["codex"],"slots":2,"repos":{"Org/Tools":"/srv/my tools"}}`
	save := func(row string) ([]Worker, error) {
		t.Helper()
		if err := os.WriteFile(path, []byte(`{"workers":[`+row+`]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		return LoadWorkers(dir)
	}
	if _, err := LoadWorkers(dir); err == nil || !strings.Contains(err.Error(), "fleet.json") {
		t.Fatalf("missing config = %v", err)
	}
	workers, err := save(one)
	if err != nil || len(workers) != 1 || workers[0].Repos["org/tools"] != "/srv/my tools" || workers[0].Slots != 2 {
		t.Fatalf("registry = %+v, %v", workers, err)
	}
	// Sandbox names use the normalized checkout basename, per worker.
	two := strings.NewReplacer("box", "other", "1111", "2222", "/srv/my tools", "/opt/MY-tools").Replace(one)
	if workers, err := save(one + "," + two); err != nil || len(workers) != 2 {
		t.Fatalf("identical sandbox names on separate workers: %v", err)
	}
	collision := strings.Replace(one, `"/srv/my tools"`, `"/srv/my tools","other/tools":"/opt/MY-tools"`, 1)
	if _, err := save(collision); err == nil || !strings.Contains(err.Error(), "sandbox") {
		t.Fatalf("worker could map two checkouts to one sandbox: %v", err)
	}
	for _, rows := range []string{
		"", one + "," + strings.Replace(one, "box", "other", 1),
		one + "," + strings.ReplaceAll(one, "1111", "2222"),
		strings.Replace(one, "box", "--flag", 1),
		strings.Replace(one, "box", "t1", 1),
		strings.Replace(one, "1111", "", 1),
		strings.Replace(one, "codex", "other", 1),
		strings.Replace(one, "codex", `codex","codex`, 1),
		strings.Replace(one, "/srv", "relative", 1),
		strings.Replace(one, "/srv", "/srv/../", 1),
		strings.Replace(one, `"slots":2`, `"slots":0`, 1),
		strings.Replace(one, `"slots":2`, `"slots":1,"slots":3`, 1),
		strings.Replace(one, "Org/Tools", "org/../../tools", 1),
	} {
		if _, err := save(rows); err == nil {
			t.Errorf("accepted invalid worker registry %s", rows)
		}
	}
	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}
	if _, err := save(one); err == nil {
		t.Fatal("accepted writable fleet.json")
	}
}
