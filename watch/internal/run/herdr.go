package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
)

var herdrLocalAddress = regexp.MustCompile(`^t[0-9a-z]+$`)

// herdrLaunchTimeout bounds one `herdr-core run` call and herdrLaunchWaitDelay
// bounds how long Wait can block after it exited or was killed. Variables only so
// the unknown-status tests can shorten them.
var (
	herdrLaunchTimeout   = 30 * time.Second
	herdrLaunchWaitDelay = time.Second
)

// All launcher arguments, including the executable path, are positional data.
// The pin is a separate argument because an unpinned caller must also clear any
// stale attended posture inherited from the long-running Core.
const herdrLaunchScript = herdrLaunchEnvSetup + `shift 2; exec "$@"`

// herdrLaunchEnvSetup clears the inherited pane variables and exports the first
// two positional arguments; both launch scripts start with it.
const herdrLaunchEnvSetup = `unset TMUX TMUX_PANE CENCI_TMUX_SOCKET CENCI_ATTENDED CENCI_ATTENDED_ORIGIN; ` +
	`if [ -n "$1" ]; then export CENCI_ATTENDED="$1" CENCI_ATTENDED_ORIGIN=pinned; fi; ` +
	`if [ -n "$2" ]; then export CODEX_HOME="$2"; fi; `

// herdrRemoteLaunchScript is herdrLaunchScript plus a third positional argument,
// the launch ID of a reserved Remote Control run (#1659), exported as
// sandbox.RunLaunchIDEnvName so `cenci open` tags the pane or terminal with it.
// Only a Remote Control launch uses it; every other launch keeps the script above
// and its exact argv. The ID is positional data like every other argument, and
// the clear-inherited-environment design is unchanged.
const herdrRemoteLaunchScript = herdrLaunchEnvSetup +
	`export ` + sandbox.RunLaunchIDEnvName + `="$3"; shift 3; exec "$@"`

// herdrArgs builds the herdr-core argv. launchID is "" for every launch but a
// reserved Remote Control one, which also names the terminal (--name) so a
// reserver that died before Confirm can still find it (refinerun.Store probes
// the name); the --label stays as it always was.
func herdrArgs(dir, name, pin, hostProfile, launchID string, argv []string) []string {
	args := []string{"--json", "run", "--bg", "--no-parent", "--cwd", dir, "--label", "cenci=" + name}
	if launchID == "" {
		args = append(args, "--", "/bin/sh", "-c", herdrLaunchScript, "cenci-run", pin, hostProfile)
	} else {
		args = append(args, "--name", name, "--", "/bin/sh", "-c", herdrRemoteLaunchScript, "cenci-run", pin, hostProfile, launchID)
	}
	return append(args, argv...)
}

// Herdr Core owns the new PTY and its environment. Specify the cwd and clear
// stale pane information on the program it runs, even if its server started
// under tmux. Only the CLI's printed command is shell-quoted.
//
// remoteControl is the --remote-control session name (#1645), or "" when the
// opt-in is off, which leaves every byte of the output unchanged. argv already
// carries the name; this only adds the "requested" line to the dry run and the
// note to stderr once the terminal exists.
//
// reserving is non-nil only for a real (not dry-run) Remote Control launch
// (#1659): the run is then reserved before the terminal is created, and either
// released or confirmed after it. When a worker or a run already holds the
// issue, *result holds that state and nothing is launched. The address is printed
// only once the run is confirmed.
func launchHerdr(opts Opts, name string, argv []string, hostProfile, provenance, remoteControl string, out io.Writer, ensureDaemon func(), reserving *remoteIdentity, result *RemoteResult) error {
	dir, err := launchRepoDir(opts.Dir)
	if err != nil {
		return fmt.Errorf("resolving Herdr working directory: %w", err)
	}
	pin := os.Getenv("CENCI_ATTENDED")
	if opts.Unattended || (pin != "" && pin != "1") {
		pin = "0"
	}
	args := herdrArgs(dir, name, pin, hostProfile, "", argv)
	if opts.DryRun {
		text := fmt.Sprintf("backend: herdr\nterminal: %s\ncommand: herdr-core %s\ntemplate: %s\n", name, shellJoin(args), provenance)
		if remoteControl != "" {
			text += remoteControlLine(remoteControl) + "\n"
		}
		_, err := io.WriteString(out, text)
		return err
	}
	path, err := exec.LookPath("herdr-core")
	if err != nil {
		return fmt.Errorf("locating Herdr Core launcher: %w", err)
	}
	var rr *remoteRun
	if reserving != nil {
		if rr, err = newRemoteRun(opts, *reserving, refinerun.BackendHerdr, "", ""); err != nil {
			return err
		}
		res, launch, err := rr.admit()
		if err != nil {
			return err
		}
		if !launch {
			*result = res
			return nil
		}
		args = herdrArgs(dir, name, pin, hostProfile, rr.launchID, argv)
	}
	ensureDaemon()
	// run --bg only waits for Core to create the terminal. The agent remains
	// attached to Core's PTY after the CLI exits.
	ctx, cancel := context.WithTimeout(context.Background(), herdrLaunchTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.WaitDelay = herdrLaunchWaitDelay
	cmd.Stderr = opts.Warn
	if cmd.Stderr == nil {
		cmd.Stderr = os.Stderr
	}
	data, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		refused := errors.As(err, &exitErr) && !killedBySignal(err)
		notStarted := cmd.Process == nil
		if ctx.Err() != nil || errors.Is(err, exec.ErrWaitDelay) || (rr != nil && !refused && !notStarted) {
			// A terminal may exist: the reservation stays. This covers a launcher a
			// signal ended and any other failure after it started: neither can prove
			// that herdr-core had not created the terminal yet.
			return fmt.Errorf("unknown Herdr Core launch status: %w; inspect herdr-core ls before retrying", err)
		}
		launchErr := fmt.Errorf("launching Herdr terminal %q: %w", name, err)
		if rr != nil {
			// herdr-core ran to a non-zero exit and refused, or it could not start at
			// all: no terminal was created.
			return rr.release(launchErr)
		}
		return launchErr
	}
	var receipt struct {
		Address string `json:"address"`
	}
	if json.Unmarshal(data, &receipt) != nil || !herdrLocalAddress.MatchString(receipt.Address) {
		return fmt.Errorf("invalid Herdr Core launch receipt; inspect herdr-core ls before retrying")
	}
	if rr != nil {
		placement := refinerun.Placement{Address: receipt.Address}
		if err := rr.confirm(placement); err != nil {
			return fmt.Errorf("the Herdr terminal %q was created but %w: %w; inspect herdr-core ls before retrying", name, err, ErrWindowSpawned)
		}
		*result = rr.launched(placement)
	}
	if _, err = fmt.Fprintln(out, receipt.Address); err != nil {
		return err
	}
	if remoteControl != "" {
		_, err = fmt.Fprintln(opts.warnWriter(), remoteControlLine(remoteControl))
	}
	return err
}
