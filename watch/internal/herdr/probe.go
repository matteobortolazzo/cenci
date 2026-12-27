package herdr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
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
	// runName is the legacy terminal name `cenci run` gives a Remote Control run:
	// <issue>-<workflow>, for the two workflows schema 1 and 2 records carry
	// (refine and implement). It is the only bare form accepted.
	runName = regexp.MustCompile(`^[0-9]+-(refine|implement)$`)
	// scopedRunName is the repo-scoped terminal name: <number>-<workflow>- and the
	// first 8 lowercase hex digits of the SHA-256 of the lowercased repository,
	// for the five workflows of internal/refinerun's schema 3.
	scopedRunName = regexp.MustCompile(`^[0-9]+-(refine|implement|ci-repair|merge-repair|babysit-review)-[0-9a-f]{8}$`)
)

// ValidAddress reports whether s is a Herdr Core terminal address.
func ValidAddress(s string) bool { return localAddress.MatchString(s) }

// ValidTarget reports whether target is a Herdr address, a legacy
// <digits>-refine or <digits>-implement terminal name, or a repo-scoped
// <digits>-<workflow>-<8 lowercase hex> name of one of the five workflows
// (refine, implement, ci-repair, merge-repair, babysit-review). Any other bare
// form, such as <digits>-ci-repair or <digits>-bogus, is rejected. Every shape
// starts with a letter or digit, so a validated target can never be read as a
// flag.
func ValidTarget(target string) bool {
	return ValidAddress(target) || runName.MatchString(target) || scopedRunName.MatchString(target)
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
	_, res := get(ctx, "", target, timeout)
	return res
}

// getReply is the part of a `get --json` reply the package reads. Every field
// but Address stays raw so a caller that does not need it never fails on its
// shape: Labels is read only by SpaceOf, and Name, Pid, CreatedMs and State only
// by Inspect, so a wrongly typed evidence field can never turn Probe or SpaceOf
// into Unreachable.
type getReply struct {
	Address   *string         `json:"address"`
	Labels    json.RawMessage `json:"labels"`
	Name      json.RawMessage `json:"name"`
	Pid       json.RawMessage `json:"pid"`
	CreatedMs json.RawMessage `json:"created_ms"`
	State     json.RawMessage `json:"state"`
	Status    json.RawMessage `json:"status"`
	Records   json.RawMessage `json:"records"`
}

// stateLive is the Core-owned `state` of a running terminal.
const stateLive = "live"

// Terminal is the Core-owned identity Inspect observed for a terminal. Only the
// fields herdr-core 0.1.23's `get --json` reply owns are read: address, name,
// pid, created_ms and state. Labels, title, status, identity, cwd and argv are
// writable by the terminal's own process, so they are never identity. The zero
// value is "nothing observed".
type Terminal struct {
	// Address is the Core terminal address.
	Address string
	// Name is the terminal's Core name.
	Name string
	// CreatedMs is Core's creation time of the terminal, in milliseconds.
	CreatedMs int64
	// Pid is the terminal process id Core reports.
	Pid int
	// State is Core's terminal state; only "live" can verify.
	State string
	// Status is the program's reported state ("" for none) and HelperBusy says a
	// helper reports anything but done or idle. The program writes both, so they are
	// never evidence of identity: they are read only to refuse a stop (Idle, Busy).
	Status     string
	HelperBusy bool
	// HelperActive says a helper reports working or blocked.
	HelperActive bool
}

// Idle reports whether the terminal's own report allows an idle-only stop.
func (t Terminal) Idle() bool {
	return (t.Status == "done" || t.Status == "idle") && !t.HelperBusy
}

// Busy reports whether the terminal's own report says it is working or waiting for
// input, itself or through a helper. As in the daemon's owned status, a program
// that reports an error is not busy whatever its helpers say. It is not the
// opposite of Idle: an error, no report and an unrecognized one are neither.
func (t Terminal) Busy() bool {
	return t.Status == "working" || t.Status == "blocked" || t.HelperActive && t.Status != "error"
}

// Identity is the terminal identity a run recorded when it was launched, to be
// compared with a later observation by Match. The zero value is "nothing
// recorded" and never verifies.
type Identity struct {
	// Address is the recorded Core terminal address.
	Address string
	// Name is the recorded Core terminal name.
	Name string
	// CreatedMs is the recorded Core creation time, in milliseconds.
	CreatedMs int64
	// Pid is the recorded terminal process id.
	Pid int
	// Instance is the recorded Core instance, derived by the caller from host
	// process evidence because Core's reply carries no instance id.
	Instance string
}

// Verification is what Match established. The zero value is VerifyUnknown, so a
// caller that forgets to set it fails closed.
type Verification int

const (
	// VerifyUnknown: nothing could be compared, because a recorded, observed or
	// instance value is missing (zero).
	VerifyUnknown Verification = iota
	// VerifyVerified: address, name, created_ms, pid and a non-empty instance all
	// match and Core reports the terminal live.
	VerifyVerified
	// VerifyOther: the address now names another incarnation, because the name or
	// created_ms differs from the recorded one.
	VerifyOther
	// VerifyMismatch: any other difference: the address, the pid, the instance or
	// a terminal that is not live.
	VerifyMismatch
)

// String returns a fixed, path-free name; any value outside the set reads as
// "unknown".
func (v Verification) String() string {
	switch v {
	case VerifyVerified:
		return "verified"
	case VerifyOther:
		return "other"
	case VerifyMismatch:
		return "mismatch"
	}
	return "unknown"
}

// Match compares a recorded identity with an observed terminal and the observed
// Core instance. It is pure: no I/O, no clock.
//
// A zero value never compares equal to another zero value. If any recorded
// field (address, name, created_ms, pid, instance), any observed field
// (address, name, created_ms, pid, state) or the observed instance is zero or
// empty, the result is VerifyUnknown. Otherwise, in this order: a different
// address is VerifyMismatch; a different name or created_ms is VerifyOther;
// a different pid, a different instance or a state other than "live" is
// VerifyMismatch; everything matching is VerifyVerified.
func Match(recorded Identity, observed Terminal, instance string) Verification {
	if recorded.Address == "" || recorded.Name == "" || recorded.CreatedMs <= 0 || recorded.Pid <= 0 || recorded.Instance == "" ||
		observed.Address == "" || observed.Name == "" || observed.CreatedMs <= 0 || observed.Pid <= 0 || observed.State == "" ||
		instance == "" {
		return VerifyUnknown
	}
	if recorded.Address != observed.Address {
		return VerifyMismatch
	}
	if recorded.Name != observed.Name || recorded.CreatedMs != observed.CreatedMs {
		return VerifyOther
	}
	if recorded.Pid != observed.Pid || recorded.Instance != instance || observed.State != stateLive {
		return VerifyMismatch
	}
	return VerifyVerified
}

// Inspect runs one `herdr-core get <target> --json` under ProbeTimeout and
// returns the Core-owned identity of the terminal with Probe's classification:
// Present with a complete Terminal, Absent (exit 3), or Unreachable. A Present
// reply must carry a string name, a positive integer pid, a positive integer
// created_ms and a string state; any other shape, or a missing or empty field,
// is Unreachable with a zero Terminal, never a partial one. Only a live reply
// can be verified later: Inspect reports the state as Core printed it.
func Inspect(ctx context.Context, target string) (Terminal, Result) {
	return inspect(ctx, "", target, ProbeTimeout)
}

// inspect is Inspect against the Core at socket; an empty socket keeps the
// environment as it is (get).
func inspect(ctx context.Context, socket, target string, timeout time.Duration) (Terminal, Result) {
	reply, res := get(ctx, socket, target, timeout)
	if res != Present {
		return Terminal{}, res
	}
	term := Terminal{Address: *reply.Address}
	if json.Unmarshal(reply.Name, &term.Name) != nil || term.Name == "" ||
		json.Unmarshal(reply.State, &term.State) != nil || term.State == "" ||
		json.Unmarshal(reply.Pid, &term.Pid) != nil || term.Pid <= 0 ||
		json.Unmarshal(reply.CreatedMs, &term.CreatedMs) != nil || term.CreatedMs <= 0 {
		return Terminal{}, Unreachable
	}
	// Anything unreadable in the report leaves the terminal not idle.
	var report struct{ State string }
	if json.Unmarshal(reply.Status, &report) == nil {
		term.Status = report.State
	}
	var helpers map[string]struct{ State string }
	term.HelperBusy = len(reply.Records) > 0 && json.Unmarshal(reply.Records, &helpers) != nil
	for _, h := range helpers {
		term.HelperBusy = term.HelperBusy || h.State != "done" && h.State != "idle"
		term.HelperActive = term.HelperActive || h.State == "working" || h.State == "blocked"
	}
	return term, Present
}

// get runs `herdr-core get <target> --json` under timeout and classifies the
// outcome as Probe documents. The reply is meaningful only with Present. A
// non-empty socket pins HC_SOCKET to it, so the read can only reach that Core;
// an empty one leaves the environment as it is.
func get(ctx context.Context, socket, target string, timeout time.Duration) (getReply, Result) {
	if !ValidTarget(target) {
		return getReply{}, Unreachable
	}
	path, err := exec.LookPath("herdr-core")
	if err != nil {
		return getReply{}, Unreachable
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "get", target, "--json")
	cmd.WaitDelay = probeWaitDelay
	if socket != "" {
		cmd.Env = append(os.Environ(), "HC_SOCKET="+socket)
	}
	var out cappedBuffer
	cmd.Stdout = &out
	// Stderr stays nil (the null device): a reply is judged by exit status and
	// stdout alone, and nothing from Core may reach the caller's log.
	err = cmd.Run()
	ctxErr := ctx.Err()
	if out.overflow || ctxErr != nil || errors.Is(err, exec.ErrWaitDelay) {
		return getReply{}, Unreachable
	}
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == exitNotFound {
			return getReply{}, Absent
		}
		return getReply{}, Unreachable
	}
	var reply getReply
	if json.Unmarshal(out.buf.Bytes(), &reply) != nil || reply.Address == nil || !ValidAddress(*reply.Address) {
		return getReply{}, Unreachable
	}
	if ValidAddress(target) && *reply.Address != target {
		return getReply{}, Unreachable
	}
	return reply, Present
}

// spaceLabel is the Herdr label that places a Core terminal in an app space. A
// terminal carrying it without herdr.tab shows up as a new tab of that space.
const spaceLabel = "herdr.space"

// maxSpaceBytes bounds a forwarded space id. Core's own ids are short (`s3`); the
// cap only keeps a corrupt label from becoming an unbounded argv element.
const maxSpaceBytes = 256

// ValidSpace reports whether s is a Herdr app space id this package forwards: not
// empty, valid UTF-8, at most maxSpaceBytes bytes, with no control character (C0,
// DEL or C1) and not whitespace only. Nothing else is judged, because the id is
// not interpreted: it reaches herdr-core as the single argv element
// `herdr.space=<id>` (no shell is involved, and the `herdr.space=` prefix means a
// leading `-` can never read as a flag), so quotes, spaces, `$()`, `/` or
// non-ASCII text are carried verbatim rather than silently dropping a real id the
// app would then never show.
func ValidSpace(s string) bool {
	if s == "" || len(s) > maxSpaceBytes || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return strings.TrimSpace(s) != ""
}

// SpaceOf returns the `herdr.space` label of the Core terminal at address, the
// calling terminal's Herdr app space. ok is false for everything else: an address
// that is not a terminal address (nothing runs), a timeout, a missing binary, a
// terminal Core does not know, an unparsable reply, a reply for another address,
// no such label, a label that is not a string and an id ValidSpace rejects. The
// only labels shape read is the object of string values herdr-core 0.1.23 prints;
// a list or any other shape means no space. The lookup is read-only and runs
// under ProbeTimeout.
func SpaceOf(ctx context.Context, address string) (id string, ok bool) {
	return spaceOf(ctx, address, ProbeTimeout)
}

func spaceOf(ctx context.Context, address string, timeout time.Duration) (string, bool) {
	if !ValidAddress(address) {
		return "", false
	}
	reply, res := get(ctx, "", address, timeout)
	if res != Present {
		return "", false
	}
	var labels map[string]json.RawMessage
	if json.Unmarshal(reply.Labels, &labels) != nil {
		return "", false
	}
	var id string
	if json.Unmarshal(labels[spaceLabel], &id) != nil || !ValidSpace(id) {
		return "", false
	}
	return id, true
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
