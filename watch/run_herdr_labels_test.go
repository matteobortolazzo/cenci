package main_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
)

// First 16 bytes of SHA-256("acme/widgets"), independent of the checkout path,
// transport, credentials or casing on the machine that starts the terminal.
const widgetsLabel = "cenci.repo=d782c874402305a00adcd10a58001c70"

func TestRunHerdrBoardLabelsFollowLaunchDirAndAgent(t *testing.T) {
	w := newRefineWorld(t, "herdr")
	caller := w.repo("caller", "Team/Other")
	target := remoteControlRepo(t, "target", "https://user:secret@github.com/Acme/WIDGETS.git")
	sub := filepath.Join(target, "deep dir")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	config := writeRunConfig(t, `{"defaultAgent":"codex"}`)
	t.Chdir(caller)

	for _, tc := range []struct {
		flags       []string
		repo, agent string
	}{
		{nil, "cenci.repo=ff6e3109e091d8fc66ec18e70e9ebf47", "codex"},
		{[]string{"--dir", sub}, widgetsLabel, "codex"},
		{[]string{"--dir", sub, "--agent", "claude"}, widgetsLabel, "claude"},
	} {
		args := append([]string{"run", "refine", "#42 review", "--backend", "herdr", "--config", config}, tc.flags...)
		want := []string{"--label", "cenci=42-refine", "--label", tc.repo, "--label", "cenci.agent=" + tc.agent, "--"}
		dry := execCenci(t, w.env, append(args, "--dry-run")...)
		if dry.code != 0 || dry.stderr != "" || !strings.Contains(dry.stdout, strings.Join(want, " ")) ||
			strings.Contains(dry.stdout, "secret") || strings.Contains(dry.stdout, "Acme/") {
			t.Errorf("dry run with %q = %+v, want only safe labels %q", tc.flags, dry, want)
		}
		res := execCenci(t, w.env, args...)
		if res.code != 0 || res.stderr != "" {
			t.Fatalf("run with %q = %+v", tc.flags, res)
		}
		runs := w.runCalls()
		if len(runs) == 0 {
			t.Fatal("no herdr-core launch")
		}
		argv := runs[len(runs)-1]
		if at := slices.Index(argv, "--label"); at < 0 || len(argv) < at+len(want) || !slices.Equal(argv[at:at+len(want)], want) {
			t.Errorf("herdr-core argv with %q = %q, want %q", tc.flags, argv, want)
		}
		if slices.Contains(argv, "codex") != (tc.agent == "codex") {
			t.Errorf("sandbox runner does not match %s label: %q", tc.agent, argv)
		}
	}
}

func TestRunHerdrMissingOrAmbiguousOriginLaunchesWithoutRepoLabel(t *testing.T) {
	for _, tc := range []struct{ name, origin string }{
		{"missing", ""},
		{"malformed", "https://user:secret@github.com/incomplete"},
		{"another host", "https://github.com:secret@example.net/acme/widgets.git"},
		{"extra path", "git@github.com:group/acme/widgets.git"},
		{"multiple", remoteControlOrigin},
		{"failed Git", remoteControlOrigin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newRefineWorld(t, "herdr")
			repo := remoteControlRepo(t, "target", tc.origin)
			switch tc.name {
			case "multiple":
				runGit(t, repo, "remote", "set-url", "--add", "origin", "git@github.com:team/other.git")
			case "failed Git":
				w.install("git", "#!/bin/sh\necho secret >&2\nexit 1\n", "")
			}
			res, argv := w.plainLaunch(w.env, repo)
			if res.code != 0 || res.stdout != "t1\n" || res.stderr != "" {
				t.Fatalf("run = %+v, want a successful launch with only its address", res)
			}
			joined := strings.Join(argv, " ")
			if !slices.Contains(argv, "cenci=42-refine") || !slices.Contains(argv, "cenci.agent=claude") ||
				strings.Contains(joined, "cenci.repo=") || strings.Contains(joined, "secret") {
				t.Errorf("argv = %q, want agent and ticket only", argv)
			}
		})
	}
}

func TestRunHerdrBoardLabelsIgnoreCustomAgentAndNumberedSlug(t *testing.T) {
	w := newRefineWorld(t, "herdr")
	repo := w.repo("widgets", "acme/widgets")
	config := writeRunConfig(t, `{"defaultAgent":"custom","sandbox":false,"agents":{"custom":{"command":"local-worker run","workflows":{"refine":{"args":["{ticket}"]}}}}}`)
	got := execCenci(t, w.env, w.plainArgs(repo, "--dry-run", "--config", config)...)
	if got.code != 0 || !strings.Contains(got.stdout, "--label "+widgetsLabel+" --") || strings.Contains(got.stdout, "cenci.agent=") {
		t.Errorf("custom agent = %+v, want repo and ticket only", got)
	}
	got = execCenci(t, w.env, "run", "refine", "new task", "--slug", "42-refine", "--backend", "herdr", "--dir", repo, "--dry-run")
	if got.code != 0 || !strings.Contains(got.stdout, "--label cenci=42-refine -- /bin/sh") {
		t.Errorf("free text = %+v, want original slug with no additional labels", got)
	}
}

func TestRunHerdrRemoteControlSharesOneOriginRead(t *testing.T) {
	w := newRefineWorld(t, "herdr")
	repo := w.repo("widgets", "acme/widgets")
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(w.ctlDir, "origin-reads")
	w.install("git", `#!/bin/sh
case "$*" in *"remote get-url"*) echo read >> @LOG@ ;; esac
exec `+exectest.ShellQuote(git)+` "$@"
`, log)
	w.launchRefine(repo, "42")
	runs := w.runCalls()
	if len(runs) != 1 || !slices.Contains(runs[0], widgetsLabel) {
		t.Fatalf("launch = %q, want the reserved repository label", runs)
	}
	if data, err := os.ReadFile(log); err != nil || string(data) != "read\n" {
		t.Errorf("origin reads = %q, %v; want one read shared with the reservation", data, err)
	}
}
