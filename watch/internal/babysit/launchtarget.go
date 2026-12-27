package babysit

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
)

// launchTarget is where a supervisor launches its workers (#1682). A tmux target
// has a session and maybe a socket, a Herdr Core target maybe an endpoint; both
// have a start directory.
type launchTarget struct{ backend, session, socket, endpoint, dir string }

// record stores t on s, which clears the other backend's fields. A Core target
// also drops the hold a missing tmux target left (#2046), whose recovery command
// names tmux.
func (t launchTarget) record(s *State) {
	s.LaunchBackend, s.LaunchEndpoint = t.backend, t.endpoint
	s.LaunchSession, s.LaunchSocket, s.LaunchDir = t.session, t.socket, t.dir
	if t.backend != refinerun.BackendHerdr || s.HoldReason != reasonLaunchTargetMissing {
		return
	}
	clearTargetHold(s)
	dropTargetWait(s)
}

// resolveLaunchTarget is the arm rule (#975, #1682). `--backend herdr` is Herdr
// Core. `--backend tmux`, `--session` or `--tmux-socket` is tmux, with the
// session of the arming pane when none is given, and is refused when there is
// none. Otherwise a session resolved from the pane is tmux and anything else is
// Core, so arming outside tmux succeeds.
//
// The socket (#1431) is the explicit --tmux-socket value when given. Otherwise,
// for a session resolved from the arming pane, it is the first field of $TMUX:
// the server that bare lookup actually queried (inlined, because this package
// cannot import internal/run). An explicit --session without a socket stays ""
// -- the legacy bare behaviour -- since nothing says which server holds it.
//
// A Core target keeps a recorded endpoint, else resolves one; an unresolved one
// only warns.
func resolveLaunchTarget(o Options) (launchTarget, error) {
	if o.Backend != refinerun.BackendHerdr {
		session := strings.TrimSpace(o.Session)
		socket := o.TmuxSocket
		wantTmux := o.Backend == refinerun.BackendTmux || session != "" || socket != ""
		var paneErr error
		if session == "" {
			if session, paneErr = currentTmuxSession(); paneErr != nil {
				session = ""
			} else if socket == "" {
				socket, _, _ = strings.Cut(os.Getenv("TMUX"), ",")
			}
		}
		if session != "" {
			return launchTarget{backend: refinerun.BackendTmux, session: session, socket: socket, dir: startDir(o.Dir)}, nil
		}
		if wantTmux {
			err := errors.New("no tmux session to record for the tmux backend; pass --session <name>")
			if paneErr != nil {
				err = fmt.Errorf("%w: %w", err, paneErr)
			}
			return launchTarget{}, err
		}
		if paneErr != nil && os.Getenv("TMUX_PANE") != "" {
			fmt.Fprintf(os.Stderr, "cenci babysit: TMUX_PANE is set but tmux gave no session (%v); arming on Herdr Core\n", paneErr)
		}
	}
	t := launchTarget{backend: refinerun.BackendHerdr, endpoint: cmp.Or(o.CoreEndpoint, herdr.Endpoint()), dir: startDir(o.Dir)}
	if t.endpoint == "" {
		fmt.Fprintln(os.Stderr, "cenci babysit: the Herdr Core endpoint could not be resolved; arming with no endpoint recorded")
	}
	return t, nil
}

// startDir is the directory every launch() call's window starts in: the flag,
// else `git rev-parse --show-toplevel`, else os.Getwd(), computed independently
// of RepoRoot. A relative flag is made absolute here (#1934), where the arming
// parent and the detached child both resolve it, so the recorded LaunchDir is
// the directory the arm named and a recovery can use it.
func startDir(flag string) string {
	dir := strings.TrimSpace(flag)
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
	return dir
}

// gitToplevel runs `git rev-parse --show-toplevel` via the package's command
// seam, returning "" on any failure -- the shared implementation behind both
// localRepoRoot and startDir's fallback, which both need the checkout root and
// both already tolerate a "" result (localRepoRoot's own documented fail-open
// contract, and startDir's further os.Getwd() fallback).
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
	return filepath.Join(dir, stateRepoHash(repo)+"-"+pr+".log")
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
