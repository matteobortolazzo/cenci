package babysit

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// resolveLaunchTarget resolves the tmux session, the tmux server socket it
// lives on and the start directory every launch() call will target, at arm time
// (#975): an explicit Options field wins over ambient resolution, mirroring
// run.Opts's own "flag > current tmux session" precedence -- so a detached
// child or a `--once` invocation that already carries --session/--dir never
// re-resolves. Dir falls back from an explicit flag to `git rev-parse
// --show-toplevel` to os.Getwd(), computed independently of (and stored
// separately from) RepoRoot. An explicit relative Dir is made absolute here (#1934),
// where the arming parent and the detached child both resolve it, so the recorded
// LaunchDir is the directory the arm named and a recovery can use it. When no
// session can be resolved at all (armed outside tmux), arming must still succeed --
// this only warns to stderr and returns an empty session, which launch() later gates
// on (AC 6).
//
// The socket (#1431) is the explicit --tmux-socket value when given. Otherwise,
// for a session resolved from the arming pane, it is the first field of $TMUX:
// the server that bare lookup actually queried (inlined, because this package
// cannot import internal/run). An explicit --session without a socket stays ""
// -- the legacy bare behaviour -- since nothing says which server holds it.
func resolveLaunchTarget(o Options) (session, socket, dir string) {
	session = strings.TrimSpace(o.Session)
	socket = o.TmuxSocket
	if session == "" {
		if s, err := currentTmuxSession(); err == nil {
			session = s
			if socket == "" {
				socket, _, _ = strings.Cut(os.Getenv("TMUX"), ",")
			}
		} else {
			fmt.Fprintf(os.Stderr, "cenci babysit: %v -- no repair window can be opened until you re-arm from inside a tmux pane\n", err)
		}
	}
	dir = strings.TrimSpace(o.Dir)
	if dir != "" && !filepath.IsAbs(dir) {
		// #1934: the recorded directory outlives the shell that gave it, and a recovery
		// start treats one that is not absolute as gone, so a relative --dir is recorded
		// as the directory it named when the arm ran. An Abs that fails (no working
		// directory) keeps the relative text, which recovery then reads as gone.
		if abs, err := filepath.Abs(dir); err == nil {
			dir = abs
		}
	}
	if dir == "" {
		dir = gitToplevel()
		if dir == "" {
			if wd, err := os.Getwd(); err == nil {
				dir = wd
			}
		}
	}
	return session, socket, dir
}

// gitToplevel runs `git rev-parse --show-toplevel` via the package's command
// seam, returning "" on any failure -- the shared implementation behind both
// localRepoRoot and resolveLaunchTarget's dir fallback, which both need the
// checkout root and both already tolerate a "" result (localRepoRoot's own
// documented fail-open contract, and resolveLaunchTarget's further
// os.Getwd() fallback).
func gitToplevel() string {
	out, err := command("git", "rev-parse", "--show-toplevel")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// logPath is the detached supervisor's per-repo/PR stdout/stderr log path
// (#975), sharing statePath's hash-prefix convention: one per repo/PR,
// keeping the repo name off disk, and staying outside BlocksClose's *.json
// glob (auto-adopted answer #6).
func logPath(dir, repo, pr string) string {
	sum := sha256.Sum256([]byte(repo))
	return filepath.Join(dir, hex.EncodeToString(sum[:6])+"-"+pr+".log")
}

// openSupervisorLog opens (creating if needed) the detached supervisor's
// append-mode, 0600 log file. O_CREATE's mode argument only applies at
// creation, so an explicit Chmod normalizes a pre-existing looser-permission
// file to 0600 too (AC 5).
func openSupervisorLog(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(0600); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}
