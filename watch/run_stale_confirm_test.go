package main_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
)

// #1678: a Remote Control launch confirms its record with the host-private
// generation Reserve minted. When the reservation is no longer held (for example
// another launch replaced it) between the reserve and the confirm, the store refuses the confirm, and the launch (the
// terminal exists by then) reports state unknown, exit 1, with no printed address.
// These tests take that path end to end through the built binary: a shim in front
// of the fake tmux or herdr-core rewrites the generation in the record file just
// as the terminal is created, using only sed and cat so it is portable (GNU and BSD
// `sed -i` differ), and the refused confirm is what exits 1.

const (
	staleGeneration     = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	staleConfirmReason  = "this run's reservation was no longer held when its launch was confirmed"
	staleConfirmRecover = `the launch was refused after its terminal opened, so the terminal named %q (the tmux window or the Herdr terminal) is still running but no record tracks it: close that terminal, then run this command again`
)

// staleShim runs the rewrite when the call it wraps creates the terminal, then
// execs the world's real fake. The rewrite saves the generation Reserve wrote to
// ctl/original-generation so a test can prove it never reaches the output.
const staleShim = `#!/bin/sh
%s
exec @REAL@ "$@"
`

const staleRewrite = `for f in @STORE@/*.json; do
  [ -f "$f" ] || continue
  sed -n 's/.*"generation":"\([0-9a-f]*\)".*/\1/p' "$f" > @CTL@/original-generation
  sed 's/"generation":"[0-9a-f]*"/"generation":"` + staleGeneration + `"/' "$f" > @FAKE@/rewrite.tmp
  cat @FAKE@/rewrite.tmp > "$f"
done`

// newStaleConfirmWorld is a refine world whose terminal-creating call first
// replaces the record's generation, so the launch's own confirm is stale.
func newStaleConfirmWorld(t *testing.T, backend string) *refineWorld {
	t.Helper()
	w := newRefineWorld(t, backend)
	name, script, log, when := "tmux", refineFakeTmux, w.tmuxLog, `case " $* " in *" new-window "*)`
	if backend == "herdr" {
		name, script, log, when = "herdr-core", refineFakeHerdrCore, w.coreLog, `case "$1" in --json)`
	}
	realName := name + "-real"
	w.install(realName, script, log)
	shim := fmt.Sprintf(staleShim, when+"\n"+staleRewrite+"\n;;\nesac")
	shim = strings.NewReplacer(
		"@STORE@", exectest.ShellQuote(w.recordDir()),
		"@REAL@", exectest.ShellQuote(filepath.Join(w.binDir, realName)),
	).Replace(shim)
	w.install(name, shim, "")
	return w
}

// originalGeneration is the generation Reserve wrote, as the shim saved it.
func (w *refineWorld) originalGeneration() string {
	w.t.Helper()
	data, err := os.ReadFile(filepath.Join(w.ctlDir, "original-generation"))
	if err != nil {
		w.t.Fatalf("the shim never saw a reserved record to rewrite: %v", err)
	}
	gen := strings.TrimSpace(string(data))
	if !launchIDPattern.MatchString(gen) {
		w.t.Fatalf("saved generation = %q, want 32 lowercase hex", gen)
	}
	return gen
}

// requireStaleRecordKept asserts exactly one launch ran, no output carries either
// generation, and the one record is kept as the "other launch" left it.
func requireStaleRecordKept(t *testing.T, w *refineWorld, run cenciRun) {
	t.Helper()
	original := w.originalGeneration()
	for what, text := range map[string]string{"stdout": run.stdout, "stderr": run.stderr} {
		for _, secret := range []string{original, staleGeneration} {
			if strings.Contains(text, secret) {
				t.Errorf("%s carries the host-private generation %q: %q", what, secret, text)
			}
		}
	}
	if n := w.launches(); n != 1 {
		t.Errorf("launches = %d, want 1: the terminal was created before the confirm was refused", n)
	}
	if n := len(w.records()); n != 1 {
		t.Fatalf("records = %d, want the 1 kept record", n)
	}
	text := w.recordsText()
	if !strings.Contains(text, `"generation":"`+staleGeneration+`"`) || strings.Contains(text, original) {
		t.Errorf("record = %q, want it left with the other launch's generation and not the original %q", text, original)
	}
}

func scenarioStaleConfirmIsUnknownExit1(t *testing.T, backend string) {
	t.Run("json", func(t *testing.T) {
		w := newStaleConfirmWorld(t, backend)
		repo := w.repo("widgets", "acme/widgets")

		res, run := w.refineJSON(repo, "42")

		requireRefine(t, res, run, "unknown", 1)
		want := refineTerminal{Backend: backend, Name: w.terminalName(42)}
		if res.Terminal != want {
			t.Errorf("terminal = %+v, want %+v: no printed address, window or pane id", res.Terminal, want)
		}
		if res.LaunchID != "" {
			t.Errorf("launchId = %q, want none: no record tracks this run", res.LaunchID)
		}
		if wantRecovery := fmt.Sprintf(staleConfirmRecover, want.Name); res.Recovery == nil || *res.Recovery != wantRecovery {
			t.Errorf("recovery = %v, want %q", res.Recovery, wantRecovery)
		}
		requireStaleRecordKept(t, w, run)
	})
	t.Run("text", func(t *testing.T) {
		w := newStaleConfirmWorld(t, backend)
		repo := w.repo("widgets", "acme/widgets")

		run := w.refine(repo, "42")

		if run.code != 1 {
			t.Fatalf("exit = %d, want 1\nstdout: %q\nstderr: %q", run.code, run.stdout, run.stderr)
		}
		if run.stdout != "" {
			t.Errorf("stdout = %q, want no printed address", run.stdout)
		}
		wantErr := remoteControlNote + "\n" + "cenci run: unknown: " + staleConfirmReason + "\n" + "recovery: " + fmt.Sprintf(staleConfirmRecover, w.terminalName(42)) + "\n"
		if run.stderr != wantErr {
			t.Errorf("stderr = %q, want the requested note, then the reason and the recovery line: %q", run.stderr, wantErr)
		}
		requireStaleRecordKept(t, w, run)
	})
}

func TestRunTmuxRemoteControlStaleConfirmIsUnknownExit1(t *testing.T) {
	scenarioStaleConfirmIsUnknownExit1(t, "tmux")
}

func TestRunHerdrRemoteControlStaleConfirmIsUnknownExit1(t *testing.T) {
	scenarioStaleConfirmIsUnknownExit1(t, "herdr")
}
