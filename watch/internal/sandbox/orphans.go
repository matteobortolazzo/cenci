package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
)

// reapScanScript is the minimal POSIX in-container scan (originally ported
// verbatim from sandbox/cenci-sand's REAP_SCAN_SCRIPT; it now runs inside the
// container via `exec -u dev sh -c`; see ScanContainer's comment for why,
// #361 for the environ-unreadable diagnostics added below, #373 for the
// null-delimited match below, #1007 for the 4th socket field, and #1252 for
// the 5th launch-ID field and the field sanitization, #1884 for the 6th Herdr
// scope field, CENCI_SANDBOX_HERDR_SCOPE, sanitized like the launch ID): emits
// "<pid>\t<pane>\t<start>\t<socket>\t<launch id>\t<herdr scope>" for every process whose
// environ carries a TMUX_PANE key (pane may be empty; <start> is
// /proc/<pid>/stat field 22, read in the same loop pass, empty if the stat
// line couldn't be read/parsed; <socket> is that process's CENCI_TMUX_SOCKET
// value, empty for a legacy process that never carried the var; <launch id>
// is its CENCI_LAUNCH_ID value, empty for a process from before launch IDs),
// skipping processes lacking the TMUX_PANE key entirely. The TMUX_PANE,
// CENCI_TMUX_SOCKET and CENCI_LAUNCH_ID lines are matched directly against the
// raw NUL-delimited environ file via `grep --null-data` (the long-form flag,
// not `-z`, since some grep-compatible tools repurpose `-z` for
// `--decompress`) instead of translating NUL to newline first — a process
// fully controls its own environ, so a NUL→newline translation would let an
// embedded literal newline inside some other variable's value forge what
// looks like a `TMUX_PANE=` or `CENCI_TMUX_SOCKET=` line. The matched values
// are still process-controlled and may themselves carry a newline or tab, so
// each is sanitized in-script before it is printed: a pane with anything
// outside `%0-9`, a socket containing a control character, or a launch ID
// with any byte outside lowercase hex (the digits are spelled out, never an
// `a-f` range, so locale collation cannot change matching) is replaced by
// malformedFieldMarker, which no host-side shape check accepts — so a hostile
// value can neither forge a row nor shift a column, and fails open host-side.
// If a process's environ fails to read, parentEnvironScript first tries its
// same-user launcher ancestry. The child retains its own PID/start time. If
// ownership remains unknown and the process still exists, the scan emits a
// raw I/O fact — `__UNREADABLE__\t<pid>` — rather than silently skipping it.
// All classification — skip-empty-pane, skip-malformed-pane, skip-init,
// launch-ID and (socket, pane) liveness, fail-open on a missing/malformed/
// unresolved socket or malformed launch ID, reap-dead, and counting/reporting
// __UNREADABLE__ markers (including PID-1 exclusion) — happens host-side in
// OrphanScanner.ScanContainer, never inside this canned scan; the reaper's
// signaling stays in launcher.ReapOrphans, which drives the TERM→poll→KILL
// escalation and PID-reuse detection in escalate.go.
const reapScanScript = parentEnvironScript + `for e in /proc/[0-9]*/environ; do
  [ -f "$e" ] || continue
  p=${e#/proc/}; p=${p%/environ}
  line=$(grep --null-data --text --only-matching --max-count=1 '^TMUX_PANE=.*' "$e" 2>/dev/null); rc=$?
  if [ "$rc" -eq 2 ]; then
    if ancestor=$(cenci_parent_environ "$p"); then
      e=$ancestor
      line=$(grep --null-data --text --only-matching --max-count=1 '^TMUX_PANE=.*' "$e" 2>/dev/null); rc=$?
    fi
    if [ "$rc" -ne 0 ]; then
      [ -e "/proc/$p/environ" ] && printf "__UNREADABLE__\t%s\n" "$p"
      continue
    fi
  fi
  [ "$rc" -eq 0 ] || continue
  pane=${line#TMUX_PANE=}
  case "$pane" in *[!%0123456789]*) pane=` + malformedFieldMarker + `;; esac
  sock=$(grep --null-data --text --only-matching --max-count=1 '^CENCI_TMUX_SOCKET=.*' "$e" 2>/dev/null); sockrc=$?
  if [ "$sockrc" -eq 0 ]; then sock=${sock#CENCI_TMUX_SOCKET=}; else sock=""; fi
  case "$sock" in *[[:cntrl:]]*) sock=` + malformedFieldMarker + `;; esac
  lid=$(grep --null-data --text --only-matching --max-count=1 '^` + LaunchIDEnvName + `=.*' "$e" 2>/dev/null); lidrc=$?
  if [ "$lidrc" -eq 0 ]; then lid=${lid#` + LaunchIDEnvName + `=}; else lid=""; fi
  case "$lid" in *[!0123456789abcdef]*) lid=` + malformedFieldMarker + `;; esac
  hs=$(grep --null-data --text --only-matching --max-count=1 '^` + HerdrScopeEnvName + `=.*' "$e" 2>/dev/null); hsrc=$?
  if [ "$hsrc" -eq 0 ]; then hs=${hs#` + HerdrScopeEnvName + `=}; else hs=""; fi
  case "$hs" in *[!0123456789abcdef]*) hs=` + malformedFieldMarker + `;; esac
  st=$(cat "/proc/$p/stat" 2>/dev/null); st=${st##*) }; set -- $st
  if [ "$#" -ge 20 ]; then shift 19; start=$1; else start=""; fi
  printf "%s\t%s\t%s\t%s\t%s\t%s\n" "$p" "$pane" "$start" "$sock" "$lid" "$hs"
done`

// panePattern is tmux's real pane-id format; anything else in a TMUX_PANE
// value is malformed and never signaled.
var panePattern = regexp.MustCompile(`^%[0-9]+$`)

// A CENCI_TMUX_SOCKET value is validated with tmux.ValidSocket (the one
// definition of the socket shape check, #1007) before it is ever passed to
// `tmux -S`. A container process fully controls its own environ, so a malformed
// value — exactly like a missing socket — fails open: never signaled, never
// passed to tmux (see legacyNoSocketNoteText's aggregated diagnostic in
// launcher/reap_test.go).

// containerCmdTimeout bounds each container-runtime call the scan makes (`ps`
// and the in-container `exec` scan), so a hung runtime daemon or a stuck
// container can never stall a reap sweep or a dispatch pass indefinitely.
// Mirrors internal/dispatch/mainsync.go's gitTimeout convention; the caller's
// own ctx deadline still applies on top of it.
const containerCmdTimeout = 30 * time.Second

// containerCmdWaitDelay bounds how long Cmd.Wait can block after
// containerCmdTimeout's context has already killed the runtime process (same
// rationale as mainsync.go's gitWaitDelay).
const containerCmdWaitDelay = 5 * time.Second

// OrphanRowClass is the host-side classification of one scanned process row.
// The precedence ScanContainer applies is: malformed pane, container init,
// missing/malformed socket, unresolved socket (its query failed), malformed
// launch ID, then liveness: a row carrying a launch ID is live iff that ID is
// recorded (@cenci-launch-id) on a live pane of its socket (strict: a live pane
// without that ID does not keep it alive); a row without one is live iff its
// (socket, pane) pair is a live pane (the pre-#1252 rule). A Herdr launch row
// (#1884: an empty pane plus the CENCI_SANDBOX_HERDR_SCOPE marker) is judged
// apart by classifyHerdr: container init, malformed launch ID, then Herdr Core's
// answer for that launch ID; every other paneless row is skipped.
type OrphanRowClass int

const (
	// OrphanMalformedPane: the TMUX_PANE value is not a real tmux pane id
	// (rows with an empty pane are dropped before classification unless they
	// carry the Herdr marker, #1884, and are then judged by classifyHerdr).
	// Never a target.
	OrphanMalformedPane OrphanRowClass = iota
	// OrphanContainerInit: PID 1, the container init. Never a target,
	// whatever its pane says.
	OrphanContainerInit
	// OrphanNoSocket: no CENCI_TMUX_SOCKET, or a malformed one. Fails open:
	// treated as live, never a target.
	OrphanNoSocket
	// OrphanLive: the row's launch ID is recorded on a live pane of its
	// socket, or (no launch ID) its (socket, pane) pair is a live pane.
	OrphanLive
	// OrphanDeadPane: dead pane or dead launch -- the launch ID is recorded on
	// no live pane of its socket, or (no launch ID) the (socket, pane) pair is
	// absent from the socket's live pane set (or the socket has no tmux
	// server): the only reap target.
	OrphanDeadPane
	// OrphanMalformedLaunchID: the CENCI_LAUNCH_ID value is not 32 lowercase
	// hex (including the scan's malformed marker). Fails open: treated as live,
	// never a target.
	OrphanMalformedLaunchID
	// OrphanUnresolvedSocket: the row's well-formed socket was queried and the
	// query failed (a tmux error, a stall, or output that breaks the list-panes
	// format), so its liveness is unknown. Fails open like OrphanNoSocket, but
	// is not counted in NoSocketCount: the failure is reported once per socket in
	// ContainerOrphanScan.SocketFailures.
	OrphanUnresolvedSocket
	// OrphanUnresolvedHerdr: a Herdr launch row (#1884) whose liveness Herdr
	// Core could not settle: Core is unreachable or gave an unreadable reply,
	// the row names another Core's scope, or its scope is malformed. Fails open:
	// never a target, counted in HerdrUnresolvedCount.
	OrphanUnresolvedHerdr
)

// OrphanScanRow is one scanned process with its classification.
type OrphanScanRow struct {
	PID, Pane, Start, Socket string
	// LaunchID is the scan's 5th field: the process's CENCI_LAUNCH_ID, empty
	// for a process from before launch IDs, or the malformed marker for an
	// unsafe value (#1252).
	LaunchID string
	// HerdrScope is the scan's 6th field: the process's CENCI_SANDBOX_HERDR_SCOPE
	// (#1884), set only on a Herdr launch whose terminal label was recorded,
	// empty otherwise, or the malformed marker.
	HerdrScope string
	Class      OrphanRowClass
}

// SocketFailure is one tmux socket whose liveness query failed. Err names the
// socket and the cause as a single line: the run error's text and every other
// untrusted value in it are quoted, so no raw newline survives.
type SocketFailure struct {
	Socket string
	Err    error
}

// ContainerOrphanScan is one container's classified scan: Rows in scan order,
// plus the aggregate counts the reaper reports as Notes.
type ContainerOrphanScan struct {
	Rows []OrphanScanRow
	// SocketFailures lists each distinct socket this container's rows reference
	// whose query failed, in first-seen order, once per container. A failure
	// memoized by an earlier container of the same scanner is reported here
	// again, without being re-dialed or re-printed. Rows on those sockets are
	// classed OrphanUnresolvedSocket.
	SocketFailures []SocketFailure
	// UnreadableCount counts __UNREADABLE__ markers, excluding PID 1.
	UnreadableCount int
	// NoSocketCount counts rows classified OrphanNoSocket.
	NoSocketCount int
	// MalformedLaunchIDCount counts rows classified OrphanMalformedLaunchID.
	MalformedLaunchIDCount int
	// HerdrUnresolvedCount counts rows classified OrphanUnresolvedHerdr.
	HerdrUnresolvedCount int
}

// ScanError is returned by ScanContainer when the in-container scan command
// itself fails; Stderr carries the scan's trimmed stderr so the reaper can
// print its "failed to scan processes" diagnostic.
type ScanError struct {
	Runtime, Container, Stderr string
	Err                        error
}

func (e *ScanError) Error() string {
	msg := fmt.Sprintf("%s exec scan: %v", e.Runtime, e.Err)
	if stderr := strings.TrimSpace(e.Stderr); stderr != "" {
		msg += ": " + logSafeText(stderr)
	}
	return msg
}

func (e *ScanError) Unwrap() error { return e.Err }

// socketLiveness is the memoized per-socket resolution result: the set of
// live pane ids on that socket, and the set of well-formed launch IDs recorded
// (@cenci-launch-id) on those live panes. Populated once per distinct socket
// per sweep by resolveSocketLiveness and cached in the scanner's map. err is
// non-nil when the query failed: the failure is memoized for the whole sweep so
// the socket is not dialed again, and live/launchIDs are then unset. resolvedAt
// is the moment a successful snapshot's query started (never later than the
// listing it holds); the snapshot is reused only by a container whose scan
// finished at or before it, and is otherwise discarded and re-resolved.
type socketLiveness struct {
	live       map[string]bool
	launchIDs  map[string]bool
	err        error
	resolvedAt time.Time
}

// OrphanScanner runs the shared orphan scan: container listing, the
// in-container environ scan, and the per-row classification. It is shared by
// launcher.ReapOrphans (which then signals dead-pane/dead-launch rows) and
// CountOrphanedSessions (which never signals anything). Socket liveness is
// memoized across every container/runtime scanned by one scanner. Stdout and
// Stderr receive the "Note:" and "Error:" diagnostics a sweep prints.
type OrphanScanner struct {
	stdout, stderr io.Writer
	socketCache    map[string]socketLiveness
	// now is the clock that orders a container's scan against a socket snapshot's
	// start (see resolveSocketLiveness); tests inject a fake.
	now func() time.Time
	// herdrSnap is the latest clean Herdr Core snapshot of live launch labels
	// (#1884): one `ls` plus one `get` per live terminal, never one call per
	// container-supplied launch ID. Like a socket snapshot it is reused only by
	// a container whose scan finished at or before it was started (the launcher
	// labels the terminal before the agent exists, so a snapshot started after
	// the scan lists every launch the scan saw), else it is taken again.
	// herdrDown records that Core could not answer once, so a down Core costs
	// one timeout per sweep.
	herdrSnap *herdrSnapshot
	herdrDown bool
	// herdrEndpoint is the Core endpoint this scanner asks, resolved once.
	herdrEndpoint *string
}

// herdrSnapshot is one clean Core snapshot: the launch IDs labelled on live
// terminals, and when its query started.
type herdrSnapshot struct {
	live map[string]bool
	at   time.Time
}

// NewOrphanScanner returns a scanner that writes diagnostics to stdout/stderr.
func NewOrphanScanner(stdout, stderr io.Writer) *OrphanScanner {
	return &OrphanScanner{stdout: stdout, stderr: stderr, socketCache: map[string]socketLiveness{}, now: time.Now}
}

// herdrRow reports whether r is a Herdr launch row: no tmux pane, and the
// launcher's label marker present (#1884). Every other paneless row is skipped
// exactly as before.
func herdrRow(r OrphanScanRow) bool {
	return r.Pane == "" && r.HerdrScope != ""
}

// herdrSocket returns the Core endpoint this scanner asks and its scope, or ""
// when none resolves.
func (s *OrphanScanner) herdrSocket() (socket, scope string) {
	if s.herdrEndpoint == nil {
		ep := herdr.Endpoint()
		s.herdrEndpoint = &ep
	}
	return *s.herdrEndpoint, herdr.TerminalScope(*s.herdrEndpoint)
}

// herdrJudgeable reports whether classifyHerdr can judge r by this scanner's
// Core: not the container init, a well-formed launch ID, and a marker naming
// exactly this scanner's Core scope.
func (s *OrphanScanner) herdrJudgeable(r OrphanScanRow) bool {
	if !herdrRow(r) || r.PID == "1" || !ValidLaunchID(r.LaunchID) {
		return false
	}
	_, scope := s.herdrSocket()
	return scope != "" && r.HerdrScope == scope
}

// resolveHerdrLaunches makes sure a fresh Core snapshot exists for a container
// whose scan finished at scannedAt, when any of its rows can be judged. An
// unreachable or malformed snapshot marks Core down for the sweep. Only an
// ended caller context is an error.
func (s *OrphanScanner) resolveHerdrLaunches(ctx context.Context, rows []OrphanScanRow, scannedAt time.Time) error {
	if s.herdrDown || !slices.ContainsFunc(rows, s.herdrJudgeable) {
		return nil
	}
	if s.herdrSnap != nil && !s.herdrSnap.at.Before(scannedAt) {
		return nil
	}
	socket, _ := s.herdrSocket()
	started := s.now()
	live, res := herdr.LiveLaunches(ctx, socket)
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("asking Herdr Core for its live launches: %w", err)
	}
	if res != herdr.Present {
		s.herdrDown, s.herdrSnap = true, nil
		return nil
	}
	s.herdrSnap = &herdrSnapshot{live: live, at: started}
	return nil
}

// classifyHerdr classifies a Herdr launch row: the container init, a malformed
// launch ID, then, only for a row whose own marker names this scanner's Core,
// the snapshot: a launch labelled on a live terminal is live, one labelled on
// none is a dead launch. Everything Core could not settle (no clean snapshot,
// another Core's scope, a malformed scope) is OrphanUnresolvedHerdr, whatever
// another row with the same launch ID resolved to.
func (s *OrphanScanner) classifyHerdr(r OrphanScanRow) OrphanRowClass {
	if r.PID == "1" {
		return OrphanContainerInit
	}
	if !ValidLaunchID(r.LaunchID) {
		return OrphanMalformedLaunchID
	}
	if !s.herdrJudgeable(r) || s.herdrDown || s.herdrSnap == nil {
		return OrphanUnresolvedHerdr
	}
	if s.herdrSnap.live[r.LaunchID] {
		return OrphanLive
	}
	return OrphanDeadPane
}

// maxErrorTextBytes caps how much of an untrusted string (a runtime/tmux
// stderr, a container-supplied socket path) logSafeText embeds in an error.
const maxErrorTextBytes = 200

// classifierDefusers neutralise the two substrings downstream consumers
// (lazyboards) classify dispatch log lines by -- see internal/dispatch's
// formatDecision. %q alone keeps spaces, so a quoted value could still forge
// ` dispatch `/` skip:`; escaping the leading space of each occurrence removes
// the match without disturbing the rest of the text.
var classifierDefusers = strings.NewReplacer(" dispatch", `\x20dispatch`, " skip:", `\x20skip:`)

// logSafeText renders an untrusted string for embedding in an error that
// reaches the dispatch log: truncated to maxErrorTextBytes, quoted (no raw
// ESC/CR/newline), and with the log-classifier substrings defused.
func logSafeText(s string) string {
	if len(s) > maxErrorTextBytes {
		s = s[:maxErrorTextBytes] + "..."
	}
	return classifierDefusers.Replace(strconv.Quote(s))
}

// stderrSuffix renders a command's trimmed stderr as a ": <quoted>" error
// suffix, or "" when it wrote nothing.
func stderrSuffix(stderr *bytes.Buffer) string {
	if text := strings.TrimSpace(stderr.String()); text != "" {
		return ": " + logSafeText(text)
	}
	return ""
}

// classifyExecTimeout joins context.DeadlineExceeded into runErr when ctx's
// deadline (or cmd.WaitDelay) killed the process: os/exec returns a plain
// *exec.ExitError ("signal: killed") or bare exec.ErrWaitDelay otherwise, so a
// caller's errors.Is(err, context.DeadlineExceeded) would miss a real timeout
// (watch/docs/go-gotchas.md). It must run before the caller's deferred
// cancel() changes ctx.Err() to Canceled.
func classifyExecTimeout(ctx context.Context, runErr error) error {
	if ctx.Err() == context.DeadlineExceeded || errors.Is(runErr, exec.ErrWaitDelay) {
		return errors.Join(runErr, context.DeadlineExceeded)
	}
	return runErr
}

// RunningContainers lists the running sandbox containers (claude-cenci-/
// codex-cenci-/opencode-cenci- names only) on rt via `<rt> ps --format
// {{.Names}}`, bounded by containerCmdTimeout. Foreign containers are never
// returned. It delegates to RunningContainerNames.
func (s *OrphanScanner) RunningContainers(ctx context.Context, rt string) ([]string, error) {
	return RunningContainerNames(ctx, rt)
}

// RunningContainerNames lists the running sandbox containers (claude-cenci-/
// codex-cenci-/opencode-cenci- names only) on rt via `<rt> ps --format
// {{.Names}}`, bounded by containerCmdTimeout, containerCmdWaitDelay and the
// caller's ctx, with the runtime's stderr captured under a cap and quoted into
// the error. Foreign containers are never returned. Shared by the orphan scan
// and the dispatch memory probe (#1290), which both need a bounded listing, and
// by the dispatch launch-ID liveness probe (#1292). rt is exec'd directly, so
// anything outside the closed docker/podman set is rejected before any exec.
func RunningContainerNames(ctx context.Context, rt string) ([]string, error) {
	if !ValidLaunchRuntime(rt) {
		return nil, fmt.Errorf("invalid runtime %s", logSafeText(rt))
	}
	cctx, cancel := context.WithTimeout(ctx, containerCmdTimeout)
	defer cancel()

	var out bytes.Buffer
	errBuf := &cappedBuffer{limit: maxStderrCaptureBytes}
	cmd := exec.CommandContext(cctx, rt, "ps", "--format", "{{.Names}}")
	cmd.Stdout = &out
	cmd.Stderr = errBuf
	cmd.WaitDelay = containerCmdWaitDelay
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%s ps: %w%s", rt, classifyExecTimeout(cctx, err), stderrSuffix(&errBuf.buf))
	}

	return parseNames(out.String(), ""), nil
}

// ScanContainer runs the in-container environ scan on one container, resolves
// every distinct, shape-validated socket its output references, and returns
// the rows classified in scan order. A failing scan command is a *ScanError, and
// a caller context that ends while a socket is being resolved is returned as an
// error wrapping the context error; both abort the scan with no rows. The
// context abort still returns the SocketFailures recorded before it, so the
// caller can report them with the error. A tmux
// failure on one socket does not: it is scoped to that socket, recorded once in
// the result's SocketFailures (its "Error:" line already written to the
// scanner's stderr), and the rows carrying it are classed OrphanUnresolvedSocket
// while every other socket in the container is still resolved and classified.
// Nothing is signaled here.
func (s *OrphanScanner) ScanContainer(ctx context.Context, rt, container string) (ContainerOrphanScan, error) {
	// -u dev: the scan runs as the fixed sandbox agent user so
	// same-uid /proc/<pid>/environ reads succeed without
	// CAP_SYS_PTRACE (root lacks it under docker's default
	// capability set, so a root-run scan cannot read dev-owned
	// agent processes — the actual reap target). Root-owned helper
	// processes are outside the target set. PID 1 is guarded
	// below as defense-in-depth, though under the dev-user scan
	// it typically won't be readable at all, so it never
	// surfaces in practice (#356).
	cctx, cancel := context.WithTimeout(ctx, containerCmdTimeout)
	defer cancel()

	var scanOut, scanErr bytes.Buffer
	scan := exec.CommandContext(cctx, rt, "exec", "-u", "dev", container, "sh", "-c", reapScanScript)
	scan.Stdout = &scanOut
	scan.Stderr = &scanErr
	scan.WaitDelay = containerCmdWaitDelay
	if err := scan.Run(); err != nil {
		return ContainerOrphanScan{}, &ScanError{
			Runtime:   rt,
			Container: container,
			Stderr:    strings.TrimRight(scanErr.String(), "\n"),
			Err:       classifyExecTimeout(cctx, err),
		}
	}
	// The moment this container's scan finished: any process in its output was
	// launched, and its pane already tagged, before this instant, so only a
	// socket snapshot taken at or after it can be trusted to list that pane.
	scannedAt := s.now()

	var scanned ContainerOrphanScan
	var rows []OrphanScanRow
	for _, line := range SplitLines(scanOut.String()) {
		if strings.HasPrefix(line, "__UNREADABLE__\t") {
			pid := strings.TrimPrefix(line, "__UNREADABLE__\t")
			if pid != "1" {
				scanned.UnreadableCount++
			}
			continue
		}

		parts := strings.SplitN(line, "\t", 6)
		row := OrphanScanRow{PID: parts[0]}
		if len(parts) > 1 {
			row.Pane = parts[1]
		}
		if len(parts) > 2 {
			row.Start = parts[2]
		}
		if len(parts) > 3 {
			row.Socket = parts[3]
		}
		if len(parts) > 4 {
			row.LaunchID = parts[4]
		}
		if len(parts) > 5 {
			row.HerdrScope = parts[5]
		}
		// A paneless row is kept only as a Herdr launch row (#1884).
		if row.PID == "" || (row.Pane == "" && !herdrRow(row)) {
			continue
		}
		rows = append(rows, row)
	}

	// Pre-resolve every distinct, shape-validated socket this
	// container's scan output references *before* classifying anything
	// (#1007), so nothing in a container is classified as dead before every
	// socket it references has been resolved. A socket whose query fails is
	// recorded once and the loop continues (tests/reap-orphans.test.sh case 6
	// still sees its Error: line and non-zero exit through the caller); only an
	// ended caller context stops the scan.
	failed := map[string]bool{}
	for _, r := range rows {
		if r.PID == "1" || !panePattern.MatchString(r.Pane) {
			continue
		}
		if !tmux.ValidSocket(r.Socket) {
			continue
		}
		sl, err := s.resolveSocketLiveness(ctx, r.Socket, scannedAt)
		if err != nil {
			return ContainerOrphanScan{SocketFailures: scanned.SocketFailures}, err
		}
		if sl.err != nil && !failed[r.Socket] {
			failed[r.Socket] = true
			scanned.SocketFailures = append(scanned.SocketFailures, SocketFailure{Socket: r.Socket, Err: sl.err})
		}
	}

	// Herdr launch rows are judged by Core, asked after the scan finished.
	if err := s.resolveHerdrLaunches(ctx, rows, scannedAt); err != nil {
		return ContainerOrphanScan{SocketFailures: scanned.SocketFailures}, err
	}

	for _, r := range rows {
		if herdrRow(r) {
			r.Class = s.classifyHerdr(r)
		} else {
			r.Class = s.classify(r)
		}
		switch r.Class {
		case OrphanNoSocket:
			scanned.NoSocketCount++
		case OrphanMalformedLaunchID:
			scanned.MalformedLaunchIDCount++
		case OrphanUnresolvedHerdr:
			scanned.HerdrUnresolvedCount++
		}
		scanned.Rows = append(scanned.Rows, r)
	}
	return scanned, nil
}

// classify applies the precedence in OrphanRowClass's comment to one row whose
// sockets were already pre-resolved.
func (s *OrphanScanner) classify(r OrphanScanRow) OrphanRowClass {
	if !panePattern.MatchString(r.Pane) {
		return OrphanMalformedPane
	}

	// PID 1 is the container's init: signaling it destroys the
	// whole shared container and every agent session exec'd into
	// it. It can carry a (stale) TMUX_PANE on containers created
	// by pre-#356 launchers, which baked the creating pane's id
	// into the container-lifetime env at `run` time. Never a
	// valid reap target, whatever its pane says.
	if r.PID == "1" {
		return OrphanContainerInit
	}

	// No socket, or a malformed one (not an absolute path): fail
	// open — a container process fully controls its own
	// environ, and a false kill here is irreversible loss of
	// in-flight agent work. Never passed to tmux.
	if !tmux.ValidSocket(r.Socket) {
		return OrphanNoSocket
	}

	// A socket that passed tmux.ValidSocket above is always resolved
	// in ScanContainer's pre-resolve loop before classification runs (same
	// pid/pane/socket guards), so this cache-miss branch is
	// currently unreachable — defensive against future drift, so
	// a genuinely unresolved socket can never silently reap
	// (fails open exactly like the no-socket/malformed-socket
	// case above).
	sl, ok := s.socketCache[r.Socket]
	if !ok {
		return OrphanNoSocket
	}

	// The socket's query failed (memoized by resolveSocketLiveness): its
	// liveness is unknown, so the row fails open whatever launch ID it carries.
	if sl.err != nil {
		return OrphanUnresolvedSocket
	}

	// A row with a launch ID is judged by that ID alone: live iff it is
	// recorded on a live pane of this socket. A live pane that records no ID
	// (a pane id reused after a tmux server restart) does not keep it alive.
	// An empty value is "no launch ID", not malformed. A tmux row never carries
	// the Herdr scope (#1884): one that does was shifted by a value holding a tab
	// (the old 5th field's tail), so its launch ID cannot be trusted.
	if r.LaunchID != "" || r.HerdrScope != "" {
		if !ValidLaunchID(r.LaunchID) || r.HerdrScope != "" {
			return OrphanMalformedLaunchID
		}
		if sl.launchIDs[r.LaunchID] {
			return OrphanLive
		}
		return OrphanDeadPane
	}

	if sl.live[r.Pane] {
		return OrphanLive
	}
	return OrphanDeadPane
}

// socketListFormat is the `list-panes -F` format the reaper queries each
// socket with: the pane id, a literal TAB, then the pane's recorded launch ID
// (@cenci-launch-id; tmux expands an unset user option to the empty string, so
// a pane without one prints a trailing TAB and nothing after it).
const socketListFormat = "#{pane_id}\t#{" + PaneOptionLaunchID + "}"

// resolveSocketLiveness resolves and memoizes socket's live pane-id set and
// the launch IDs recorded on those panes via
// `tmux -S <socket> list-panes -a -F '#{pane_id}<TAB>#{@cenci-launch-id}'`
// (socketListFormat; a line with no tab or an empty second column is a pane
// with no ID; a non-empty line whose pane part is not a pane id, or whose
// second column is non-empty but fails ValidLaunchID, is an unexpected tmux
// format and fails the socket like any other tmux resolution error), run through
// tmux.RunSocket: a minimal allowlisted env so no ambient secret is ever
// available to hand to a hostile peer, and bounded by its timeout and WaitDelay
// (and the caller's ctx) so a peer that never completes the handshake can't
// block a scan indefinitely. A "no server running" stderr
// substring resolves to an empty live set (every pane on that socket is
// therefore an orphan) with a per-socket "Note:" retaining the existing "No
// tmux server detected" substring pinned by tests/reap-orphans.test.sh case 5.
// Any other tmux failure is that socket's own failure, never folded into the
// negative/empty-set case (watch/docs/error-handling.md's rule against folding
// a probe error into a benign negative condition): it prints one "Error:" line
// and is memoized as socketLiveness.err, so the socket is not dialed or
// reported again this sweep (a failure is never re-dialed: a stalling socket
// would otherwise cost its full timeout again per container). A successful
// snapshot is reused only by a container whose environ scan finished at or
// before the snapshot's query started (scannedAt). The launcher tags the pane
// before it execs the agent, so a listing started after a container's scan
// includes every agent that scan saw; an earlier one can miss an agent launched
// in between, which would class it a dead pane. A cache hit that predates
// scannedAt is discarded and the socket re-resolved through this same path (the
// new snapshot replaces the old one), and a re-resolution that fails is recorded
// and reported like any other failure. A socket referenced by several rows of one
// container is therefore dialed once for that container, and a healthy socket
// shared by several containers once per container. A "no server running" result
// counts as a successful resolution: it is cached the same way, so it may be
// re-resolved, and its Note printed again, for a later container. A failed
// resolution is returned on the result's err, not as the error return, which is
// reserved for the caller's context ending while the query ran: that is not the
// socket's fault, so nothing is printed or cached and the returned error wraps
// both the run error and ctx.Err() (it may span several lines, since
// tmux.RunSocket joins its own timeout error with a newline; the per-socket
// failure error, by contrast, is a single line). The socket path is
// attacker-controlled, so it's interpolated with %q (not %s) into both
// diagnostics below — an escaped rendering rather than raw control
// bytes/ANSI escapes reaching reaper stdout/stderr.
func (s *OrphanScanner) resolveSocketLiveness(ctx context.Context, socket string, scannedAt time.Time) (socketLiveness, error) {
	if sl, ok := s.socketCache[socket]; ok && (sl.err != nil || !sl.resolvedAt.Before(scannedAt)) {
		return sl, nil
	}

	started := s.now()
	var tmuxStdout, tmuxStderr bytes.Buffer
	runErr := tmux.RunSocket(ctx, socket, &tmuxStdout, &tmuxStderr, "list-panes", "-a", "-F", socketListFormat)
	if ctxErr := ctx.Err(); runErr != nil && ctxErr != nil {
		return socketLiveness{}, fmt.Errorf("tmux -S %s list-panes: %w: %w%s", logSafeText(socket), runErr, ctxErr, stderrSuffix(&tmuxStderr))
	}

	sl := socketLiveness{live: map[string]bool{}, launchIDs: map[string]bool{}, resolvedAt: started}
	if runErr == nil {
		for _, line := range SplitLines(tmuxStdout.String()) {
			if line == "" {
				continue
			}
			pane, id, _ := strings.Cut(line, "\t")
			// A line whose pane part is not a pane id means tmux did not
			// honor the format (an escaped tab, an unexpected build): folding
			// it into the live set would silently drop that pane's launch ID
			// and reap its agent. Fail the socket like any other tmux
			// resolution error, so none of its rows is ever signaled. The same
			// holds for a valid pane whose launch-ID column is non-empty but
			// malformed: dropping it would class the process carrying that
			// pane's real ID as a dead pane. Only an empty column means "no
			// launch ID".
			if !ValidPaneID(pane) || (id != "" && !ValidLaunchID(id)) {
				_, _ = fmt.Fprintf(s.stderr, "Error: unexpected tmux list-panes output on %q: line %q\n", socket, line)
				return s.failSocket(socket, fmt.Errorf("tmux -S %s list-panes: unexpected output line %s", logSafeText(socket), logSafeText(line))), nil
			}
			sl.live[pane] = true
			if id != "" {
				sl.launchIDs[id] = true
			}
		}
	} else if strings.Contains(strings.ToLower(tmuxStderr.String()), "no server running") {
		_, _ = fmt.Fprintf(s.stdout, "Note: No tmux server detected on %q; treating every TMUX_PANE-carrying process on that socket as orphaned.\n", socket)
	} else {
		errText := strings.TrimRight(tmuxStderr.String(), "\n")
		_, _ = fmt.Fprintf(s.stderr, "Error: failed to query tmux panes on %q: %q\n", socket, errText)
		// runErr's text is quoted, not wrapped with %w: tmux.RunSocket joins
		// context.DeadlineExceeded into its own timeout error with a newline,
		// and this error must stay one line (see SocketFailure). Failures are
		// recognised through SocketFailures, never errors.Is.
		return s.failSocket(socket, fmt.Errorf("tmux -S %s list-panes: %s%s", logSafeText(socket), logSafeText(runErr.Error()), stderrSuffix(&tmuxStderr))), nil
	}

	s.socketCache[socket] = sl
	return sl, nil
}

// failSocket memoizes err as socket's failed resolution and returns the cached
// entry.
func (s *OrphanScanner) failSocket(socket string, err error) socketLiveness {
	sl := socketLiveness{err: err}
	s.socketCache[socket] = sl
	return sl
}

// CountOrphanedSessions returns the number of distinct orphaned sessions that
// `cenci sandbox reap-orphans` would classify as dead reap targets across every
// sandbox container on runtimes (#1218). A session is identified by (tmux
// socket, launch ID) when its process carries a launch ID and by (tmux socket,
// pane) when it does not (#1252), so two dead launches that both used pane %0
// count as two and a live launch on %0 never hides a dead one. It shares the
// reaper's scan and classification (OrphanScanner) and is strictly read-only:
// it issues the -u dev environ scan and the tmux list-panes query only, and
// never signals any process. Any listing, scan, or tmux failure (including a
// ctx timeout) returns an error and no partial count, so a caller can fail
// closed. That holds for a single failing socket too, even when another socket
// in the same container resolved: the reaper scopes a socket failure to that
// socket's rows (ContainerOrphanScan.SocketFailures) and carries on, but a
// count missing the failed socket's sessions could under-report, so this
// returns the first recorded failure, a single line (SocketFailure.Err) because
// it reaches the line-classified dispatch log. A caller context that ends
// mid-scan returns an error wrapping the context error, which may span lines.
// The container and runtime are not part of the identity: the same session seen
// from several containers counts once.
func CountOrphanedSessions(ctx context.Context, runtimes []string, stdout, stderr io.Writer) (int, error) {
	scanner := NewOrphanScanner(stdout, stderr)
	sessions := map[[3]string]struct{}{}
	for _, rt := range runtimes {
		containers, err := scanner.RunningContainers(ctx, rt)
		if err != nil {
			return 0, err
		}
		for _, container := range containers {
			scanned, err := scanner.ScanContainer(ctx, rt, container)
			if err != nil {
				return 0, err
			}
			if len(scanned.SocketFailures) > 0 {
				return 0, scanned.SocketFailures[0].Err
			}
			for _, r := range scanned.Rows {
				if r.Class == OrphanDeadPane {
					sessions[orphanSessionKey(r)] = struct{}{}
				}
			}
		}
	}
	return len(sessions), nil
}

// orphanSessionKey is the identity CountOrphanedSessions counts a dead row
// under: {"launch", socket, launch ID} for a row carrying a launch ID, else
// {"pane", socket, pane}. The leading kind keeps the two identity spaces from
// colliding.
func orphanSessionKey(r OrphanScanRow) [3]string {
	if r.LaunchID != "" {
		return [3]string{"launch", r.Socket, r.LaunchID}
	}
	return [3]string{"pane", r.Socket, r.Pane}
}

// SplitLines splits command output into lines without the trailing empty
// element a final newline would produce. Byte-wise on '\n' only (not
// bufio.Scanner, which strips '\r' and fails on lines over 64KB) so socket
// values from a container's environ parse exactly as the reaper always
// parsed them. launcher's splitLines delegates here.
func SplitLines(s string) []string {
	var lines []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			lines = append(lines, s[start:i])
			start = i + 1
		}
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}
