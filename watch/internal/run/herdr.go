package run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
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

// heldStderrCap bounds what heldStderr keeps back; Core's refusal text is a line.
const heldStderrCap = 16 << 10

// heldStderr holds what herdr-core writes to stderr until flush hands it to dst.
// Once more than heldStderrCap has arrived it hands over what it holds and streams
// the rest as it comes. Dropping the text is the caller's choice (never calling
// flush). A nil *heldStderr flushes nothing, so a launch that holds nothing needs
// no checks. Not safe for concurrent use: exec's copy goroutine is the only writer
// until Output returns.
type heldStderr struct {
	dst       io.Writer
	buf       bytes.Buffer
	streaming bool
}

func (h *heldStderr) Write(p []byte) (int, error) {
	if !h.streaming && h.buf.Len()+len(p) > heldStderrCap {
		h.streaming = true
		h.flush()
	}
	if h.streaming {
		return h.dst.Write(p)
	}
	return h.buf.Write(p)
}

func (h *heldStderr) flush() {
	if h == nil || h.buf.Len() == 0 {
		return
	}
	_, _ = h.dst.Write(h.buf.Bytes())
	h.buf.Reset()
}

// Herdr Core owns the new PTY and its environment. Specify the cwd and clear
// stale pane information on the program it runs, even if its server started
// under tmux. Only the CLI's printed command is shell-quoted.
//
// remoteControl is the Remote Control session name (#1645), or "" when the
// opt-in is off, which leaves every byte of the output unchanged. argv already
// carries the name; this only adds the "requested" line to the dry run and the
// note to stderr once the terminal exists. source is the dry run's
// `remote-control source:` value (#1703), or "" for no such line; only the dry run
// prints it, and the soft `off:` line was already printed by run.
//
// reserving is non-nil only for a real (not dry-run) Remote Control launch
// (#1659): the run is then reserved before the terminal is created, and either
// released or confirmed after it. When a worker or a run already holds the
// issue, *result holds that state and nothing is launched. The address is printed
// only once the run is confirmed.
//
// A reserved launch that Core refuses while a live terminal already holds the
// terminal name (Core keeps --name unique among live terminals) fails with one
// line naming the cause and the fix instead of Core's own stderr (#1669).
func launchHerdr(opts Opts, name string, argv []string, hostProfile, provenance, remoteControl, source string, out io.Writer, ensureDaemon func(), reserving *remoteIdentity, result *RemoteResult) error {
	dir, err := launchRepoDir(opts.Dir)
	if err != nil {
		return fmt.Errorf("resolving Herdr working directory: %w", err)
	}
	pin := os.Getenv("CENCI_ATTENDED")
	if opts.Unattended || (pin != "" && pin != "1") {
		pin = "0"
	}
	// A Remote Control implement launch is an attended conversation on the phone and
	// in the terminal (#1704): the pin is 1 (Run already refused an inherited value
	// other than 1 or unset). Every other launch, a Remote Control refine included,
	// keeps the pin computed above: the inherited 1, or empty when none was set.
	if remoteControl != "" && opts.Workflow == refinerun.WorkflowImplement {
		pin = "1"
	}
	args := herdrArgs(dir, name, pin, hostProfile, "", argv)
	if opts.DryRun {
		text := fmt.Sprintf("backend: herdr\nterminal: %s\ncommand: herdr-core %s\ntemplate: %s\n", name, shellJoin(args), provenance)
		if remoteControl != "" {
			text += remoteControlLine(remoteControl) + "\n"
		}
		if source != "" {
			text += remoteControlSourceLine(source) + "\n"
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
	cmd.Stderr = opts.warnWriter()
	// A Remote Control launch holds Core's stderr until it knows whether the
	// refusal is a proven duplicate name (#1669), which prints one line of its own.
	var held *heldStderr
	if rr != nil {
		held = &heldStderr{dst: cmd.Stderr}
		cmd.Stderr = held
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
			held.flush()
			return fmt.Errorf("unknown Herdr Core launch status: %w; inspect herdr-core ls before retrying", err)
		}
		launchErr := fmt.Errorf("launching Herdr terminal %q: %w", name, err)
		if rr != nil {
			// herdr-core ran to a non-zero exit and refused, or it could not start at
			// all: no terminal was created. Only a refusal while a live terminal
			// holds the name is worth a better message, and only a probe proves it:
			// Core's error text is not a stable contract.
			if refused && herdr.Probe(context.Background(), name) == herdr.Present {
				return rr.release(fmt.Errorf("the Herdr terminal name %q is already used by a live Herdr Core terminal; close that terminal, or rerun with --backend tmux", name))
			}
			held.flush()
			return rr.release(launchErr)
		}
		return launchErr
	}
	held.flush()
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
