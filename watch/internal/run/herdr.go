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
)

var herdrLocalAddress = regexp.MustCompile(`^t[0-9a-z]+$`)

// All launcher arguments, including the executable path, are positional data.
// The pin is a separate argument because an unpinned caller must also clear any
// stale attended posture inherited from the long-running Core.
const herdrLaunchScript = `unset TMUX TMUX_PANE CENCI_TMUX_SOCKET CENCI_ATTENDED CENCI_ATTENDED_ORIGIN; ` +
	`if [ -n "$1" ]; then export CENCI_ATTENDED="$1" CENCI_ATTENDED_ORIGIN=pinned; fi; ` +
	`if [ -n "$2" ]; then export CODEX_HOME="$2"; fi; shift 2; exec "$@"`

// Herdr Core owns the new PTY and its environment. Specify the cwd and clear
// stale pane information on the program it runs, even if its server started
// under tmux. Only the CLI's printed command is shell-quoted.
//
// remoteControl is the --remote-control session name (#1645), or "" when the
// opt-in is off, which leaves every byte of the output unchanged. argv already
// carries the name; this only adds the "requested" line to the dry run and the
// note to stderr once the terminal exists.
func launchHerdr(opts Opts, name string, argv []string, hostProfile, provenance, remoteControl string, out io.Writer, ensureDaemon func()) error {
	dir, err := launchRepoDir(opts.Dir)
	if err != nil {
		return fmt.Errorf("resolving Herdr working directory: %w", err)
	}
	pin := os.Getenv("CENCI_ATTENDED")
	if opts.Unattended || (pin != "" && pin != "1") {
		pin = "0"
	}
	args := []string{"--json", "run", "--bg", "--no-parent", "--cwd", dir, "--label", "cenci=" + name,
		"--", "/bin/sh", "-c", herdrLaunchScript, "cenci-run", pin, hostProfile}
	args = append(args, argv...)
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
	ensureDaemon()
	// run --bg only waits for Core to create the terminal. The agent remains
	// attached to Core's PTY after the CLI exits.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.WaitDelay = time.Second
	cmd.Stderr = opts.Warn
	if cmd.Stderr == nil {
		cmd.Stderr = os.Stderr
	}
	data, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, exec.ErrWaitDelay) {
			return fmt.Errorf("unknown Herdr Core launch status: %w; inspect herdr-core ls before retrying", err)
		}
		return fmt.Errorf("launching Herdr terminal %q: %w", name, err)
	}
	var receipt struct {
		Address string `json:"address"`
	}
	if json.Unmarshal(data, &receipt) != nil || !herdrLocalAddress.MatchString(receipt.Address) {
		return fmt.Errorf("invalid Herdr Core launch receipt; inspect herdr-core ls before retrying")
	}
	if _, err = fmt.Fprintln(out, receipt.Address); err != nil {
		return err
	}
	if remoteControl != "" {
		_, err = fmt.Fprintln(opts.warnWriter(), remoteControlLine(remoteControl))
	}
	return err
}
