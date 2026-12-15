package herdr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"time"
)

// LaunchLabel is the Core terminal label a sandboxed launch records its launch
// ID under (#1884), so the orphan reaper can ask Core whether a live terminal
// still owns that launch. A label is writable by the terminal's own program, so
// it is never identity evidence: it can only keep a launch alive (fail open).
const LaunchLabel = "cenci.launch"

// launchIDShape mirrors the sandbox package's launch-ID contract (32 lowercase
// hex). This package may not import internal/sandbox.
var launchIDShape = regexp.MustCompile(`^[0-9a-f]{32}$`)

// LabelLaunch records id as the LaunchLabel of the terminal at address on the
// Core listening at socket (`herdr-core label <address> cenci.launch=<id>`, with
// HC_SOCKET pinned to socket), under ProbeTimeout. An address that is not a
// local terminal address of at most 14 characters, a socket that is not an
// absolute path or a malformed id is refused before anything runs. Any failure
// to run, a timeout or a non-zero exit is an error.
func LabelLaunch(ctx context.Context, socket, address, id string) error {
	if !ValidTerminalHint(address, TerminalScope(socket)) || !launchIDShape.MatchString(id) {
		return errors.New("refused to label a Herdr terminal: invalid terminal address, Core socket or launch ID")
	}
	if _, err := runCore(ctx, socket, "label", address, LaunchLabel+"="+id); err != nil {
		return fmt.Errorf("herdr-core label %s: %w", address, err)
	}
	return nil
}

// LaunchLive asks the Core listening at socket whether a live terminal carries
// id as its LaunchLabel (`herdr-core ls --json --label cenci.launch=<id>`, which
// lists live terminals only). A reply whose `terminals` list has an entry is
// Present and an empty list is Absent. Everything else is Unreachable: an
// invalid socket or id (nothing runs), a missing binary, a timeout, a non-zero
// exit, an oversize or malformed reply, or a missing or non-list `terminals`.
func LaunchLive(ctx context.Context, socket, id string) Result {
	if TerminalScope(socket) == "" || !launchIDShape.MatchString(id) {
		return Unreachable
	}
	out, err := runCore(ctx, socket, "ls", "--json", "--label", LaunchLabel+"="+id)
	if err != nil {
		return Unreachable
	}
	var reply struct {
		Terminals *[]json.RawMessage `json:"terminals"`
	}
	if json.Unmarshal(out, &reply) != nil || reply.Terminals == nil {
		return Unreachable
	}
	if len(*reply.Terminals) > 0 {
		return Present
	}
	return Absent
}

// runCore runs one bounded herdr-core command against the Core at socket and
// returns its stdout: ProbeTimeout plus probeWaitDelay, stdout capped at
// maxProbeStdout, stderr discarded. HC_SOCKET is pinned so the call can never
// reach another Core session than the one named.
func runCore(ctx context.Context, socket string, args ...string) ([]byte, error) {
	path, err := exec.LookPath("herdr-core")
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, ProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = append(os.Environ(), "HC_SOCKET="+socket)
	cmd.WaitDelay = probeWaitDelay
	var out cappedBuffer
	cmd.Stdout = &out
	err = cmd.Run()
	switch {
	case out.overflow:
		return nil, errors.New("reply over the size cap")
	case ctx.Err() != nil:
		return nil, fmt.Errorf("timed out after %s", time.Duration(ProbeTimeout))
	case err != nil:
		return nil, err
	}
	return out.buf.Bytes(), nil
}
