package dispatch

import "testing"

func TestSetupLowersCapacityWithoutDisturbingActiveWorkers(t *testing.T) {
	useLedger(t)
	useLiveWindows(t, "1-implement", "2-implement")
	path := fleetFile(t, 3, capRepo{name: "o/r", cap: intp(3)})
	useAdmissionLimits(t, path)
	spawns := recordSpawns(t)
	cfg := loadedConfig(t, path)
	mustRunPass(t, cfg, capacityDeps(ticketRef{repo: "o/r", number: 1}, ticketRef{repo: "o/r", number: 2}))
	assertLaunched(t, spawns, "1", "2")

	plan, err := PreviewSetup(path, SetupChoices{Identity: RepoIdentity{Repo: "o/r", Dir: t.TempDir()},
		Mode: "pr-only", Agent: "claude", Session: "test-session", Capacity: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := plan.Apply(); err != nil {
		t.Fatal(err)
	}
	cfg = loadedConfig(t, path)
	log := mustRunPass(t, cfg, capacityDeps(ticketRef{repo: "o/r", number: 3}))
	assertLaunched(t, spawns, "1", "2")
	assertSkipped(t, log, "o/r", 3, "repo concurrency cap reached")
	status := ReadCapacityStatus(cfg)
	if len(status.Repos) != 1 || status.Repos[0].Used != 2 || status.Repos[0].Cap != 1 {
		t.Fatalf("capacity after lowering limit: %+v", status)
	}
}
