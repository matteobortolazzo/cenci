package herdr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// LaunchLabelPrefix starts the Core terminal label a sandboxed launch records
// itself under (#1884): `cenci.launch.<launch id>=1`. One key per launch, so a
// second launch from the same terminal (the first one suspended with Ctrl-Z)
// never overwrites the first one's label. A label is writable by the
// terminal's own program, so it is never identity evidence: it can only keep a
// launch alive (fail open).
const LaunchLabelPrefix = "cenci.launch."

// launchIDShape mirrors the sandbox package's launch-ID contract (32 lowercase
// hex). This package may not import internal/sandbox.
var launchIDShape = regexp.MustCompile(`^[0-9a-f]{32}$`)

// LaunchLabelKey is the label key launch id is recorded under.
func LaunchLabelKey(id string) string { return LaunchLabelPrefix + id }

// LabelLaunch records `cenci.launch.<id>=1` on the terminal at address of the
// Core listening at socket (`herdr-core label`, HC_SOCKET pinned to socket),
// under ProbeTimeout. An address that is not a local terminal address of at
// most 14 characters, a socket that is not an absolute path or a malformed id
// is refused before anything runs. Any failure to run, a timeout or a non-zero
// exit is an error.
func LabelLaunch(ctx context.Context, socket, address, id string) error {
	if !ValidTerminalHint(address, TerminalScope(socket)) || !launchIDShape.MatchString(id) {
		return errors.New("refused to label a Herdr terminal: invalid terminal address, Core socket or launch ID")
	}
	if _, err := runCore(ctx, socket, "label", address, LaunchLabelKey(id)+"=1"); err != nil {
		return fmt.Errorf("herdr-core label %s: %w", address, err)
	}
	return nil
}

// maxSnapshotTerminals caps how many live terminals one snapshot reads; a
// larger listing is Unreachable rather than an unbounded number of calls.
const maxSnapshotTerminals = 256

// LiveLaunches takes one snapshot of the Core listening at socket and returns
// the launch IDs recorded (LaunchLabelKey) on its live terminals: one
// `herdr-core ls --json`, then one `get <address> --json` per listed terminal.
// The number of calls depends on Core's own terminals, never on IDs a caller
// supplies. A terminal that is gone by its get (exit 3) or no longer live adds
// nothing. The result is Present only for a clean, well-formed snapshot (an
// empty set included); anything else is Unreachable with no IDs: an invalid
// socket (nothing runs), a missing binary, a timeout, a non-zero exit, a
// malformed reply, an address of the wrong shape or of another terminal,
// labels that are not an object, or more than maxSnapshotTerminals terminals.
func LiveLaunches(ctx context.Context, socket string) (map[string]bool, Result) {
	if TerminalScope(socket) == "" {
		return nil, Unreachable
	}
	out, err := runCore(ctx, socket, "ls", "--json")
	if err != nil {
		return nil, Unreachable
	}
	var list struct {
		Terminals *[]struct {
			Address string `json:"address"`
		} `json:"terminals"`
	}
	if json.Unmarshal(out, &list) != nil || list.Terminals == nil || len(*list.Terminals) > maxSnapshotTerminals {
		return nil, Unreachable
	}
	live := map[string]bool{}
	for _, term := range *list.Terminals {
		if !ValidAddress(term.Address) {
			return nil, Unreachable
		}
		out, err := runCore(ctx, socket, "get", term.Address, "--json")
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == exitNotFound {
			continue
		}
		if err != nil {
			return nil, Unreachable
		}
		var reply struct {
			Address string                     `json:"address"`
			State   string                     `json:"state"`
			Labels  map[string]json.RawMessage `json:"labels"`
		}
		if json.Unmarshal(out, &reply) != nil || reply.Address != term.Address {
			return nil, Unreachable
		}
		if reply.State != stateLive {
			continue
		}
		for key := range reply.Labels {
			if id, ok := strings.CutPrefix(key, LaunchLabelPrefix); ok && launchIDShape.MatchString(id) {
				live[id] = true
			}
		}
	}
	return live, Present
}

// runCore runs one bounded herdr-core command against the Core at socket and
// returns its stdout (runBounded under ProbeTimeout). HC_SOCKET is pinned so the
// call can never reach another Core session than the one named, and the child
// gets no repository pin (WithoutRepoPin), because the call can start a Core.
func runCore(ctx context.Context, socket string, args ...string) ([]byte, error) {
	path, err := exec.LookPath("herdr-core")
	if err != nil {
		return nil, err
	}
	return runBounded(ctx, ProbeTimeout, append(WithoutRepoPin(os.Environ()), "HC_SOCKET="+socket), path, args...)
}

// runBounded runs path and returns its stdout: timeout plus probeWaitDelay,
// stdout capped at maxProbeStdout, stderr discarded. A nil env inherits this
// process's. A non-zero exit is returned as the *exec.ExitError.
func runBounded(ctx context.Context, timeout time.Duration, env []string, path string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = env
	cmd.WaitDelay = probeWaitDelay
	var out cappedBuffer
	cmd.Stdout = &out
	err := cmd.Run()
	switch {
	case out.overflow:
		return nil, errors.New("reply over the size cap")
	case ctx.Err() != nil:
		return nil, fmt.Errorf("timed out after %s", timeout)
	case err != nil:
		return nil, err
	}
	return out.buf.Bytes(), nil
}
