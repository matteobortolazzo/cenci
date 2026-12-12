package herdr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"regexp"
	"time"
)

// Result is what a Herdr Core probe established about a terminal. The zero value
// is Unreachable, so a caller that forgets to set it fails closed: it never
// reads a probe it could not complete as proof of presence or of absence.
type Result int

const (
	// Unreachable: the probe could not tell (timeout, a wedged Core, a missing
	// binary, an unexpected exit status or reply).
	Unreachable Result = iota
	// Present: Core resolved the target to a terminal address.
	Present
	// Absent: Core answered that no such terminal exists.
	Absent
)

func (r Result) String() string {
	switch r {
	case Present:
		return "present"
	case Absent:
		return "absent"
	}
	return "unreachable"
}

const (
	// ProbeTimeout bounds one herdr-core get. A probe that does not answer is
	// Unreachable, which every caller classifies as unknown.
	ProbeTimeout = 5 * time.Second
	// probeWaitDelay bounds the wait after the timeout kills the child, or after
	// it exits while a grandchild still holds the output pipe.
	probeWaitDelay = time.Second
	// maxProbeStdout caps the reply read; a get reply is one small JSON object.
	maxProbeStdout = 64 << 10
	// exitNotFound is herdr-core's exit status for `not_found`.
	exitNotFound = 3
)

var (
	// localAddress is the address shape `herdr-core run` prints, the same check
	// internal/run applies to a launch receipt.
	localAddress = regexp.MustCompile(`^t[0-9a-z]+$`)
	// runName is the terminal name `cenci run` gives a Remote Control run:
	// <issue>-<workflow>, for the two workflows in internal/refinerun's closed
	// set (refine and implement).
	runName = regexp.MustCompile(`^[0-9]+-(refine|implement)$`)
)

// ValidAddress reports whether s is a Herdr Core terminal address.
func ValidAddress(s string) bool { return localAddress.MatchString(s) }

// ValidTarget reports whether target is a Herdr address or a <digits>-refine or
// <digits>-implement terminal name. Both shapes start with a letter or digit, so
// a validated target can never be read as a flag.
func ValidTarget(target string) bool {
	return ValidAddress(target) || runName.MatchString(target)
}

// Probe runs `herdr-core get <target> --json` under ProbeTimeout.
//
// Exit 0 with JSON whose address is well formed (and, for an address target,
// equal to it) is Present; exit 3 (`not_found`) is Absent. Anything else is
// Unreachable: an invalid target or a missing binary (neither runs anything), a
// timeout, a lingering pipe holder, a signal, another exit status, a malformed
// or oversize reply, or an address that is not the target's.
func Probe(ctx context.Context, target string) Result {
	return probe(ctx, target, ProbeTimeout)
}

func probe(ctx context.Context, target string, timeout time.Duration) Result {
	if !ValidTarget(target) {
		return Unreachable
	}
	path, err := exec.LookPath("herdr-core")
	if err != nil {
		return Unreachable
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "get", target, "--json")
	cmd.WaitDelay = probeWaitDelay
	var out cappedBuffer
	cmd.Stdout = &out
	// Stderr stays nil (the null device): a reply is judged by exit status and
	// stdout alone, and nothing from Core may reach the caller's log.
	err = cmd.Run()
	ctxErr := ctx.Err()
	if out.overflow || ctxErr != nil || errors.Is(err, exec.ErrWaitDelay) {
		return Unreachable
	}
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == exitNotFound {
			return Absent
		}
		return Unreachable
	}
	var reply struct {
		Address *string `json:"address"`
	}
	if json.Unmarshal(out.buf.Bytes(), &reply) != nil || reply.Address == nil || !ValidAddress(*reply.Address) {
		return Unreachable
	}
	if ValidAddress(target) && *reply.Address != target {
		return Unreachable
	}
	return Present
}

// cappedBuffer collects at most maxProbeStdout bytes. Past the cap it records
// the overflow and fails the write, so the copy stops instead of buffering an
// unbounded reply.
type cappedBuffer struct {
	buf      bytes.Buffer
	overflow bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if c.buf.Len()+len(p) > maxProbeStdout {
		c.overflow = true
		return 0, errors.New("herdr-core reply over the size cap")
	}
	return c.buf.Write(p)
}
