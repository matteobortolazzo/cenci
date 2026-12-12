package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/daemon"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/dispatch"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/localmode"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/run"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/up"
)

// upTmuxConfigName is the shipped tmux config `cenci-installer tmux-defaults`
// writes next to config.json.
const upTmuxConfigName = "tmux.conf"

const upUsage = `Usage: cenci up

Start or enter the cenci tmux server and its "cenci" session, and make sure
the daemon is running. Outside tmux it attaches; inside the cenci server it
switches the client; inside any other tmux server it refuses (exit 1) and tells
you how to attach on the cenci socket. Needs the config that
"cenci-installer tmux-defaults" installs.

Run from the checkout of an enrolled repo that has a local mode (not legacy) and
a configured dispatch session, it also creates that session on the cenci server
when it is missing, and prints: created session "<session>" for <owner/repo> on
<socket>. An existing session is left alone.
`

// runUp implements `cenci up`: flag parsing, wiring and exit codes (0 success,
// 1 failure or refusal, 2 usage error) around the internal/up engine.
func runUp(args []string) {
	fs := flag.NewFlagSet("up", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = fmt.Fprint(os.Stdout, upUsage)
			return
		}
		fmt.Fprintf(os.Stderr, "cenci up: %v\n", err)
		os.Exit(2)
	}
	rejectExtra("cenci up", fs.Args())

	configFile := run.DefaultConfigPath()
	if configFile == "" {
		fmt.Fprintln(os.Stderr, "cenci up: cannot resolve the config directory: no home directory is known")
		os.Exit(1)
	}

	repo, repoSession := enrolledCheckoutSession(configFile, os.Stderr)
	err := up.Run(context.Background(), up.Opts{
		Repo:        repo,
		RepoSession: repoSession,
		Stdout:      os.Stdout,
		BeforeEntry: func() {
			cfg, err := dispatch.LoadConfig(configFile)
			if err != nil {
				fmt.Fprintf(os.Stderr, "mode: not ready (config unreadable: %v)\n", err)
				return
			}
			printRepoModes(os.Stdout, cfg)
		},
		ConfigPath:   filepath.Join(filepath.Dir(configFile), upTmuxConfigName),
		EnsureDaemon: ensureDaemonReachable,
		LookPath:     exec.LookPath,
		Exec:         syscall.Exec,
		Env:          os.Environ,
		Stderr:       os.Stderr,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "cenci up: %v\n", err)
		os.Exit(1)
	}
}

// enrolledCheckoutSession names the enrolled repo and its dispatch session when
// the current directory is inside that repo's checkout (#1710), so `cenci up`
// can recreate a missing session. Empty strings mean "no repo session": the
// config cannot be read, or the checkout is not one the dispatch loop probes
// (see repoSessionAt). A working directory or a recorded checkout directory that
// cannot be resolved also means no session, but is noted on stderr (see
// noteUnresolvable) because the run would otherwise do nothing, silently.
func enrolledCheckoutSession(configFile string, stderr io.Writer) (repo, session string) {
	cfg, err := dispatch.LoadConfig(configFile)
	if err != nil {
		return "", ""
	}
	cwd, err := os.Getwd()
	if err != nil {
		noteUnresolvable(stderr, cfg, "", err)
		return "", ""
	}
	return repoSessionAt(cfg, cwd, stderr)
}

// repoEligible returns rc's trimmed session when `cenci up` may create it: the
// one set the dispatch loop probes on the cenci socket (a session other than
// `cenci`, a local mode that is not legacy, no work hold).
func repoEligible(rc dispatch.RepoConfig, modes localmode.Index) (string, bool) {
	session := strings.TrimSpace(rc.Session)
	mode := modes.For(rc.Repo)
	if session == "" || session == up.SessionName || mode.Mode == localmode.Legacy || mode.WorkHold() != "" {
		return "", false
	}
	return session, true
}

// noteUnresolvable prints one stderr line when a directory needed to match the
// cwd against an eligible enrolled repo cannot be resolved. repo names that
// repo; "" (the cwd itself failed) names every eligible repo with a recorded
// dir. Nothing is printed when no eligible repo is involved, so a machine
// without enrolled configured-mode repos stays silent.
func noteUnresolvable(stderr io.Writer, cfg dispatch.Config, repo string, err error) {
	if repo == "" {
		modes := dispatch.PassModes(cfg)
		var names []string
		for _, rc := range cfg.Repos {
			if _, ok := repoEligible(rc, modes); ok && rc.Dir != "" {
				names = append(names, rc.Repo)
			}
		}
		if len(names) == 0 {
			return
		}
		repo = strings.Join(names, ", ")
	}
	_, _ = fmt.Fprintf(stderr, "cenci up: note: cannot resolve the checkout directory for %s: %v\n", repo, err)
}

// repoSessionAt resolves dir (symlinks followed on both sides) to the enrolled
// repo whose checkout it equals or sits under, the longest match winning, and
// returns that repo with its trimmed session. The repo must be one the dispatch
// loop probes on the cenci socket (repoEligible). Anything else returns empty
// strings, so `cenci up` behaves exactly as it did before. A dir, or an eligible
// repo's recorded dir, that cannot be resolved is noted on stderr first.
func repoSessionAt(cfg dispatch.Config, dir string, stderr io.Writer) (repo, session string) {
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		noteUnresolvable(stderr, cfg, "", err)
		return "", ""
	}
	modes := dispatch.PassModes(cfg)
	var best *dispatch.RepoConfig
	bestDir := ""
	for i := range cfg.Repos {
		rc := &cfg.Repos[i]
		if rc.Dir == "" {
			continue
		}
		checkout, err := filepath.EvalSymlinks(rc.Dir)
		if err != nil {
			if _, ok := repoEligible(*rc, modes); ok {
				noteUnresolvable(stderr, cfg, rc.Repo, err)
			}
			continue
		}
		if !pathWithin(resolved, checkout) {
			continue
		}
		if best == nil || len(checkout) > len(bestDir) {
			best, bestDir = rc, checkout
		}
	}
	if best == nil {
		return "", ""
	}
	session, ok := repoEligible(*best, modes)
	if !ok {
		return "", ""
	}
	return best.Repo, session
}

// pathWithin reports whether path equals root or sits under it. Both are
// already resolved absolute paths.
func pathWithin(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && filepath.IsLocal(rel)
}

// ensureDaemonReachable starts the daemon when it is not running and reports
// whether it ended up reachable: EnsureRunning is silent and bounded, so the
// probe afterwards is what tells a failed start apart.
func ensureDaemonReachable() error {
	daemon.EnsureRunning()
	if !daemon.Alive(ipc.DefaultEventSocketPath()) {
		return errors.New("it did not become reachable")
	}
	return nil
}
