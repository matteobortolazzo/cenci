package tmux

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
)

// PaneInfo holds the relevant fields from a tmux pane listing.
type PaneInfo struct {
	SessionName    string
	WindowIndex    string
	WindowName     string
	PaneIndex      string
	PaneCurrentCmd string
	PaneTitle      string
	PaneID         string // e.g. %5
	// ServerPID is tmux's #{pid}: the pid of the server that produced the
	// listing, the same value as the second field of $TMUX. It comes from the
	// listing that proves the pane, so it describes the same moment. Empty for a
	// row from a listing without the column.
	ServerPID string
	// PanePID is tmux's #{pane_pid}: the pid of the pane's first process. Empty
	// for a row from a listing without the column.
	PanePID string
}

// target returns the tmux target string for this pane (session:window.pane).
func (p PaneInfo) target() string {
	return fmt.Sprintf("%s:%s.%s", p.SessionName, p.WindowIndex, p.PaneIndex)
}

// WindowTarget returns the tmux target string for this pane's window.
func (p PaneInfo) WindowTarget() string {
	return fmt.Sprintf("%s:%s", p.SessionName, p.WindowIndex)
}

// Client is the interface for interacting with tmux. Every method takes the
// tmux socket it targets as its first argument: an empty socket is the ambient
// server (bare `tmux`, the full ambient environment), a non-empty one goes
// through RunSocket (`tmux -S <socket>`, shape-checked, allowlisted env).
type Client interface {
	ListPanes(socket string) ([]PaneInfo, error)
	RenameWindow(socket, target string, name string) error
	SetWindowOption(socket, target string, key string, value string) error
	GetWindowOption(socket, target string, key string) (string, error)
	// SetOption sets a session-wide (global) tmux option, e.g. for user
	// variables like @cenci-headroom-<agent> that aren't scoped to a
	// single window.
	SetOption(socket, key string, value string) error
}

// ExecClient implements Client by shelling out to the tmux binary.
type ExecClient struct{}

const listFormat = "#{session_name}\t#{window_index}\t#{window_name}\t#{pane_index}\t#{pane_current_command}\t#{pane_title}\t#{pane_id}\t#{pid}\t#{pane_pid}"

func (c *ExecClient) ListPanes(socket string) ([]PaneInfo, error) {
	out, err := tmuxCmd(socket, "list-panes", "-a", "-F", listFormat)
	if err != nil {
		return nil, err
	}
	return parsePanes(out), nil
}

func (c *ExecClient) RenameWindow(socket, target string, name string) error {
	_, err := tmuxCmd(socket, "rename-window", "-t", target, name)
	return err
}

func (c *ExecClient) SetWindowOption(socket, target string, key string, value string) error {
	_, err := tmuxCmd(socket, "set-window-option", "-t", target, key, value)
	return err
}

func (c *ExecClient) GetWindowOption(socket, target string, key string) (string, error) {
	out, err := tmuxCmd(socket, "show-window-option", "-t", target, "-v", key)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// SetOption sets a session-wide (global) tmux option.
func (c *ExecClient) SetOption(socket, key string, value string) error {
	_, err := tmuxCmd(socket, "set-option", "-g", key, value)
	return err
}

// CurrentSession returns the name of the tmux session the caller's pane
// belongs to, resolved via the inherited $TMUX_PANE environment variable (read
// in-process, so it is the -t target even when a non-empty socket scrubs the
// child env). It errors when $TMUX_PANE is unset/blank (no tmux pane context) or
// when it names a pane that no longer exists.
//
// These launcher-facing methods are intentionally kept OFF the daemon-facing
// Client interface so the frontend seam stays unchanged; the run package
// defines its own small consumer interface that *ExecClient satisfies.
func (c *ExecClient) CurrentSession(socket string) (string, error) {
	pane := strings.TrimSpace(os.Getenv("TMUX_PANE"))
	if pane == "" {
		return "", fmt.Errorf("TMUX_PANE is not set; not running inside a tmux pane")
	}
	out, err := tmuxCmd(socket, "display-message", "-t", pane, "-p", "#{session_name}")
	if err != nil {
		return "", err
	}
	session := strings.TrimSpace(out)
	if session == "" {
		// tmux display-message -p exits 0 with empty output when -t names a
		// pane that no longer exists, rather than erroring like most other
		// tmux subcommands do with an invalid target.
		return "", fmt.Errorf("tmux could not resolve a session for pane %q", pane)
	}
	return session, nil
}

// IsGroupedSession reports whether the given exact session target is part of
// a session group. New windows propagate to every session in a group, so the
// launcher refuses to spawn into one.
func (c *ExecClient) IsGroupedSession(socket, session string) (bool, error) {
	out, err := tmuxCmd(socket, "display-message", "-t", session, "-p", "#{session_grouped}")
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) == "1", nil
}

// NewWindow creates a detached window named name in the given exact session
// target running shellCommand. shellCommand is passed to tmux as a single
// argument, so it must already be a valid shell command line (see
// run.shellJoin).
func (c *ExecClient) NewWindow(socket, session, name, shellCommand string) error {
	_, err := tmuxCmd(socket, "new-window", "-d", "-t", session+":", "-n", name, shellCommand)
	return err
}

// NewWindowIDs is NewWindow that also returns the ids tmux assigned: it adds
// `-P -F '#{window_id} #{pane_id}'` and requires the output to be exactly one
// window id ("@N") and one pane id ("%N"). Any other output is an error that
// names the window as possibly created, because tmux already ran the command:
// a caller must not treat that outcome as "nothing was spawned". The ids are
// returned only with a nil error. Kept off the daemon-facing Client interface,
// like NewWindow.
//
// session is an exact session target ("=name", the form NewWindow and
// IsGroupedSession take, #927/#937): a bare name is refused before tmux runs,
// because tmux would resolve it by prefix or pattern and the window could land
// in another session. After the '=', a session holding ':', '.' or a control
// character is refused too (the characters refinerun's session pattern rejects),
// because it could move tmux's session/window split of "=<session>:"; the error
// never echoes the value.
//
// The unexpected-output error wraps ErrWindowMayExist and no other error this
// method returns does: a caller that reserved the launch (a `cenci run` Remote
// Control request, #1659, #1703) releases its reservation only for an error that does
// not wrap it (and is not a timeout), because only then did tmux provably create
// nothing.
func (c *ExecClient) NewWindowIDs(socket, session, name, shellCommand string) (windowID, paneID string, err error) {
	if !strings.HasPrefix(session, "=") {
		return "", "", errors.New("tmux new-window: the session target must be an exact match (a leading '=')")
	}
	if strings.ContainsFunc(session[1:], func(r rune) bool { return r == ':' || r == '.' || r < 0x20 || r == 0x7f }) {
		return "", "", errors.New("tmux new-window: the session name must not contain ':', '.' or a control character")
	}
	out, err := tmuxCmd(socket, "new-window", "-d", "-P", "-F", "#{window_id} #{pane_id}", "-t", session+":", "-n", name, shellCommand)
	if err != nil {
		return "", "", err
	}
	fields := strings.Fields(out)
	if len(fields) != 2 || !ValidWindowID(fields[0]) || !isPaneID(fields[1]) {
		return "", "", fmt.Errorf("tmux new-window: unexpected output %q: want a window id and a pane id; the window may have been created: %w", strings.TrimRight(out, "\n"), ErrWindowMayExist)
	}
	return fields[0], fields[1], nil
}

// ErrWindowMayExist marks a NewWindowIDs failure after tmux already ran the
// command, so a window may exist even though no ids came back. It is the only
// signal that tells that case from "tmux refused": a caller that must not
// release a reservation for a window that may be running checks it (together
// with context.DeadlineExceeded for a timed-out call).
var ErrWindowMayExist = errors.New("tmux window may exist")

// HasSession reports whether session exists on the tmux server (#927), via
// `tmux has-session -t =<name>`. The leading `=` forces an exact match --
// without it, tmux prefix-matches, so a configured "work" would falsely
// resolve against an unrelated "work-2". A nonzero tmux exit (no such
// session, or no server running at all) classifies as (false, nil): a normal
// negative result, not a probe failure. A failure to run tmux at all (e.g.
// the binary isn't resolvable) is a distinct (false, non-nil error)
// classification, and so is a timeout of a socket-carrying call: a context kill
// surfaces as an *exec.ExitError ("signal: killed"), so the deadline is checked
// first and a hung server never reads as "no such session". Kept off the
// daemon-facing Client interface for the same launcher/consumer-facing reason as
// CurrentSession/IsGroupedSession/NewWindow above.
func (c *ExecClient) HasSession(socket, session string) (bool, error) {
	_, err := tmuxCmd(socket, "has-session", "-t", "="+session)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return false, err
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// SessionPresence is the three-way verdict of ProbeSession. The zero value is
// deliberately none of them, so an unclassified result never reads as a verdict.
type SessionPresence int

const (
	// SessionLive: the server answered and the session exists.
	SessionLive SessionPresence = iota + 1
	// SessionMissing: the server is running and has no such session.
	SessionMissing
	// SessionNoServer: nothing is listening on the socket.
	SessionNoServer
)

// ProbeSession is the classified variant of HasSession for a caller that must
// tell "no server" from "no session" (#1710). It issues the same exact-match
// `has-session -t =<name>` through windowCmd and nothing else, so it never
// creates a session or starts a server. A zero exit is SessionLive;
// ErrWindowGone (tmux cannot find the session) is SessionMissing; ErrNoServer, or
// a non-empty socket whose file does not exist (nothing can be listening on it),
// is SessionNoServer. Anything else is an error with no verdict, a timeout
// first: the deadline is checked before the stderr classification so a hung
// server never reads as absent. The stderr wording is unverified against a real
// tmux (watch/docs/tmux.md).
func ProbeSession(socket, session string) (SessionPresence, error) {
	_, err := windowCmd(socket, "has-session", "-t", "="+session)
	switch {
	case err == nil:
		return SessionLive, nil
	case errors.Is(err, context.DeadlineExceeded):
		return 0, err
	case errors.Is(err, ErrNoServer):
		return SessionNoServer, nil
	case errors.Is(err, ErrWindowGone):
		return SessionMissing, nil
	case socket != "":
		if _, statErr := socketLstat(socket); errors.Is(statErr, fs.ErrNotExist) {
			return SessionNoServer, nil
		}
	}
	return 0, err
}

// KillWindow kills the tmux window at target (typically an exact
// "=SESSION:INDEX" target resolved from the daemon's window registry, so it
// unambiguously identifies one window regardless of which session the caller
// happens to be running in), or a pane id ("%5") that tmux resolves to the
// pane's window and that survives index renumbering (the window-cleanup pass
// kills this way, #1251). A target tmux reports as missing comes back
// wrapping ErrWindowGone, so a caller can count a window that already closed
// itself as closed. Kept off the Client interface for the same
// reason as CurrentSession/IsGroupedSession/NewWindow above: this is a
// launcher/consumer-facing capability, not part of the daemon frontend seam.
// Consumers that only need to kill a window define their own small interface
// (see internal/closecmd.windowKiller) rather than growing Client.
func (c *ExecClient) KillWindow(socket, target string) error {
	_, err := windowCmd(socket, "kill-window", "-t", target)
	return err
}

// ErrWindowGone marks a tmux target (window or session) that no longer exists:
// KillWindow, ListWindowPaneProcs and ReadCleanupWindow wrap it when tmux's
// stderr says it cannot find the window, session or pane. Every other tmux
// failure (no server, a protocol mismatch, a timeout) stays a plain error so a
// real problem is never read as "already closed".
var ErrWindowGone = errors.New("tmux window is gone")

// missingTargetMessages are the tmux stderr texts for a window or session that
// does not exist (watch/docs/tmux.md).
var missingTargetMessages = []string{"can't find window", "can't find session", "can't find pane"}

func isMissingTarget(stderr string) bool {
	return slices.ContainsFunc(missingTargetMessages, func(m string) bool {
		return strings.Contains(stderr, m)
	})
}

// windowCmdTimeout bounds one window-scoped tmux call (list-panes, kill-window)
// and every socket-carrying call (RunSocket) so a wedged tmux server can never
// stall a caller indefinitely; the matching WaitDelay covers a lingering
// grandchild holding the output pipes. windowCmdTimeout is a variable only so a
// test can shorten it.
var windowCmdTimeout = 5 * time.Second

const windowCmdWaitDelay = 2 * time.Second

// windowCmd runs `tmux <args...>` with windowCmdTimeout: against the ambient
// server for an empty socket, through RunSocket otherwise. A missing-target
// failure wraps ErrWindowGone; tmux's own message is kept in every error.
func windowCmd(socket string, args ...string) (string, error) {
	var stdout, stderr bytes.Buffer
	var err error
	if socket == "" {
		ctx, cancel := context.WithTimeout(context.Background(), windowCmdTimeout)
		defer cancel()

		cmd := exec.CommandContext(ctx, "tmux", args...)
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		cmd.WaitDelay = windowCmdWaitDelay
		err = cmd.Run()
		if err != nil && (ctx.Err() == context.DeadlineExceeded || errors.Is(err, exec.ErrWaitDelay)) {
			err = errors.Join(err, context.DeadlineExceeded)
		}
	} else {
		err = RunSocket(context.Background(), socket, &stdout, &stderr, args...)
	}
	if err == nil {
		return stdout.String(), nil
	}
	text := strings.TrimSpace(stderr.String())
	switch {
	case isMissingTarget(text):
		return "", fmt.Errorf("tmux %s: %w: %w: %s", args[0], err, ErrWindowGone, text)
	case strings.Contains(text, noServerMessage):
		return "", fmt.Errorf("tmux %s: %w: %w: %s", args[0], err, ErrNoServer, text)
	}
	return "", fmt.Errorf("tmux %s: %w: %s", args[0], err, text)
}

// PaneProc is one pane of a window as ListWindowPaneProcs reads it: the raw,
// unvalidated tmux fields. The launch options are empty for a pane that never
// had them set. PaneDead is tmux's own #{pane_dead} ("1" once the pane's process
// has exited and tmux kept the pane, "0" while it runs), carried verbatim: the
// caller decides what any other value means.
type PaneProc struct {
	PaneID, PanePID, PaneDead, LaunchID, Container, Runtime string
}

// paneProcFormat is the `list-panes -F` format ListWindowPaneProcs requests for
// the options: five TAB-separated columns (the pane id and pid, then the three
// launch options in PaneProc's order). pane_dead is not here: it comes from the
// tmux-owned listing.
const paneProcFormat = "#{pane_id}\t#{pane_pid}\t#{@cenci-launch-id}\t#{@cenci-container}\t#{@cenci-runtime}"

// paneOwnedFormat lists only the fields tmux itself owns. No pane option can put
// a newline or tab into them, so this listing is the authority on which
// (pane_id, pane_pid) pairs exist and on whether each pane is dead (#1458).
const paneOwnedFormat = "#{pane_id}\t#{pane_pid}\t#{pane_dead}"

// paneProcFields is the column count of paneProcFormat; paneOwnedFields that of
// paneOwnedFormat.
const (
	paneProcFields  = 5
	paneOwnedFields = 3
)

// ListWindowPaneProcs lists the panes of the window at target with their pid
// and recorded launch options, against the same server KillWindow targets (the
// ambient one for an empty socket). It returns the raw fields: validating their
// values (pane_dead included) is the caller's job. A missing target wraps
// ErrWindowGone.
//
// The options are user-writable and printed raw, so a newline or tab inside one
// can forge extra, well-formed five-field rows with an attacker-chosen pane_pid.
// The window is therefore listed twice: once for tmux's own fields alone
// (pane_id, pane_pid, pane_dead), then with the options. An option row is
// trusted only if its (pane_id, pane_pid) matches a tmux-owned pair exactly and
// its pane_id appears once in both listings; the accepted pane carries the
// tmux-owned pane_dead. Every other row (forged, mismatched, duplicated, malformed) is
// dropped, and so is a tmux-owned pane left without a trusted row; each is
// reported in the returned error alongside the panes that did pass, so one bad
// row neither hides nor shields its siblings. Only the trailing newline is
// trimmed: a pane with unset options prints trailing TABs that TrimSpace would
// swallow (watch/docs/tmux.md).
func ListWindowPaneProcs(socket, target string) ([]PaneProc, error) {
	ownedOut, err := windowCmd(socket, "list-panes", "-t", target, "-F", paneOwnedFormat)
	if err != nil {
		return nil, err
	}
	ownedOut = strings.TrimRight(ownedOut, "\n")
	if ownedOut == "" {
		return nil, nil
	}
	optionOut, err := windowCmd(socket, "list-panes", "-t", target, "-F", paneProcFormat)
	if err != nil {
		return nil, err
	}

	var errs []error
	ownedPID := map[string]string{}
	ownedDead := map[string]string{}
	ownedCount := map[string]int{}
	var ownedOrder []string
	for _, line := range strings.Split(ownedOut, "\n") {
		f := strings.Split(line, "\t")
		if len(f) != paneOwnedFields {
			errs = append(errs, fmt.Errorf("tmux list-panes: unexpected line %q: want pane_id, pane_pid and pane_dead", line))
			continue
		}
		id := f[0]
		if ownedCount[id] == 0 {
			ownedOrder = append(ownedOrder, id)
		}
		ownedPID[id], ownedDead[id] = f[1], f[2]
		ownedCount[id]++
	}

	var rows []PaneProc
	rowCount := map[string]int{}
	for _, line := range strings.Split(strings.TrimRight(optionOut, "\n"), "\n") {
		f := strings.Split(line, "\t")
		if len(f) != paneProcFields {
			errs = append(errs, fmt.Errorf("tmux list-panes: unexpected line %q: want %d TAB-separated fields, got %d", line, paneProcFields, len(f)))
			continue
		}
		rows = append(rows, PaneProc{PaneID: f[0], PanePID: f[1], LaunchID: f[2], Container: f[3], Runtime: f[4]})
		rowCount[f[0]]++
	}

	var panes []PaneProc
	accepted := map[string]bool{}
	for _, r := range rows {
		switch {
		case ownedCount[r.PaneID] == 0:
			errs = append(errs, fmt.Errorf("tmux list-panes: ignoring row for pane %q (pane_pid %q): tmux does not list that pane", r.PaneID, r.PanePID))
		case ownedCount[r.PaneID] > 1 || rowCount[r.PaneID] > 1:
			errs = append(errs, fmt.Errorf("tmux list-panes: ignoring row for pane %q (pane_pid %q): the pane id is listed more than once", r.PaneID, r.PanePID))
		case ownedPID[r.PaneID] != r.PanePID:
			errs = append(errs, fmt.Errorf("tmux list-panes: ignoring row for pane %q: pane_pid %q does not match tmux's own %q", r.PaneID, r.PanePID, ownedPID[r.PaneID]))
		default:
			r.PaneDead = ownedDead[r.PaneID]
			panes = append(panes, r)
			accepted[r.PaneID] = true
		}
	}
	for _, id := range ownedOrder {
		if ownedCount[id] == 1 && !accepted[id] && rowCount[id] == 0 {
			errs = append(errs, fmt.Errorf("tmux list-panes: pane %q has no matching option row; nothing signaled for it", id))
		}
	}
	return panes, errors.Join(errs...)
}

// LivePane is one pane of the live tmux server as ListLivePanes reads it.
type LivePane struct {
	PaneID, WindowName, CurrentPath string
}

// ErrNoServer marks "no tmux server is running": windowCmd wraps it when tmux's
// stderr says so, and it is the one benign failure of ListLivePanes (there are
// no windows to find). Every other tmux failure, "error connecting to" included,
// stays a plain error so a real problem is never read as "no windows".
var ErrNoServer = errors.New("tmux: no server running")

// noServerMessage is tmux's stderr text for a missing server (unverified against
// a real tmux, watch/docs/tmux.md).
const noServerMessage = "no server running"

// errLivePaneMismatch marks two listings that disagree on which panes exist,
// which ListLivePanes retries once.
var errLivePaneMismatch = errors.New("tmux list-panes: the listings disagree on which panes exist")

// The two listings ListLivePanes joins on the pane id. The pane id comes first
// in both and is tmux-owned; the window name and path are free text that can
// hold a newline or tab, so neither listing is trusted beyond its own rows.
const (
	liveWindowFormat = "#{pane_id}\t#{window_name}"
	livePathFormat   = "#{pane_id}\t#{pane_current_path}"
)

// ListLivePanes lists every pane of the ambient server with its window name and
// current path, from two listings joined on the pane id. A row whose first column
// is not a pane id, a pane id listed twice in one listing, or listings that
// still disagree on the pane set after one retry make the whole read an error: a
// forged or partial picture of what is live is never returned. A tmux that
// reports no server returns ErrNoServer. Only the trailing newline is trimmed
// and a row splits on its first TAB: an empty path keeps its row
// (watch/docs/tmux.md).
func ListLivePanes() ([]LivePane, error) {
	panes, err := readLivePanes()
	if errors.Is(err, errLivePaneMismatch) {
		panes, err = readLivePanes()
	}
	return panes, err
}

func readLivePanes() ([]LivePane, error) {
	windowOut, err := windowCmd("", "list-panes", "-a", "-F", liveWindowFormat)
	if err != nil {
		return nil, err
	}
	pathOut, err := windowCmd("", "list-panes", "-a", "-F", livePathFormat)
	if err != nil {
		return nil, err
	}
	windows, order, err := parseLiveRows(windowOut)
	if err != nil {
		return nil, err
	}
	paths, _, err := parseLiveRows(pathOut)
	if err != nil {
		return nil, err
	}
	if len(windows) != len(paths) {
		return nil, fmt.Errorf("%w: %d panes with window names, %d with paths", errLivePaneMismatch, len(windows), len(paths))
	}
	panes := make([]LivePane, 0, len(order))
	for _, id := range order {
		path, ok := paths[id]
		if !ok {
			return nil, fmt.Errorf("%w: pane %q has no path row", errLivePaneMismatch, id)
		}
		panes = append(panes, LivePane{PaneID: id, WindowName: windows[id], CurrentPath: path})
	}
	return panes, nil
}

// isPaneID reports whether s is a tmux pane id: "%" and one or more ASCII digits.
func isPaneID(s string) bool { return isTmuxID(s, "%") }

// ValidWindowID reports whether s is a tmux window id: "@" and one or more ASCII
// digits.
func ValidWindowID(s string) bool { return isTmuxID(s, "@") }

// isTmuxID reports whether s is prefix and one or more ASCII digits: the shape of
// a tmux pane id ("%") and of a window id ("@").
func isTmuxID(s, prefix string) bool {
	digits, ok := strings.CutPrefix(s, prefix)
	if !ok || digits == "" {
		return false
	}
	for _, r := range digits {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// parseLiveRows reads`<pane id><TAB><value>` rows into a map by pane id, with
// the ids in listing order. A malformed row or a repeated pane id is an error.
func parseLiveRows(out string) (map[string]string, []string, error) {
	rows := map[string]string{}
	var order []string
	out = strings.TrimRight(out, "\n")
	if out == "" {
		return rows, order, nil
	}
	for _, line := range strings.Split(out, "\n") {
		id, value, ok := strings.Cut(line, "\t")
		if !ok || !isPaneID(id) {
			return nil, nil, fmt.Errorf("tmux list-panes: unexpected line %q: want a pane id, a TAB and a value", line)
		}
		if _, dup := rows[id]; dup {
			return nil, nil, fmt.Errorf("tmux list-panes: pane %q is listed more than once", id)
		}
		rows[id] = value
		order = append(order, id)
	}
	return rows, order, nil
}

// SetPaneOption sets the pane-scoped user option key (e.g. @cenci-launch-id)
// on pane through the server at socket: `tmux -S <socket> set-option -p -t
// <pane> -- <key> <value>`. Pane options need tmux 3.0+; on older tmux the
// call fails and the caller decides how to degrade. The explicit -S and -t
// mean it never depends on the ambient $TMUX/$TMUX_PANE ownership resolution
// (watch/docs/tmux.md). It goes through RunSocket like every socket-carrying
// call: the socket is shape-checked, the child env is the allowlist rather than
// the full ambient environment, and the call is bounded by windowCmdTimeout plus
// windowCmdWaitDelay. A package function (not a method on ExecClient or the
// daemon-facing Client interface): the sandbox launcher holds no tmux client.
func SetPaneOption(socket, pane, key, value string) error {
	var stderr bytes.Buffer
	err := RunSocket(context.Background(), socket, io.Discard, &stderr, "set-option", "-p", "-t", pane, "--", key, value)
	if err == nil {
		return nil
	}
	return fmt.Errorf("tmux set-option %s: %w: %s", key, err, strings.TrimSpace(stderr.String()))
}

// tmuxCmd runs `tmux <args...>`: against the ambient server (no timeout, the
// full ambient environment) for an empty socket, through RunSocket otherwise.
func tmuxCmd(socket string, args ...string) (string, error) {
	var stdout, stderr bytes.Buffer
	var err error
	if socket == "" {
		cmd := exec.Command("tmux", args...)
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err = cmd.Run()
	} else {
		err = RunSocket(context.Background(), socket, &stdout, &stderr, args...)
	}
	if err != nil {
		return "", fmt.Errorf("tmux %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

// parsePanes parses the tab-separated output of tmux list-panes. A row needs the
// first seven columns; the eighth (the server pid) and the ninth (the pane's
// first process pid) are optional, so a row from a listing without them parses
// with an empty ServerPID and PanePID.
func parsePanes(output string) []PaneInfo {
	var panes []PaneInfo
	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		if line == "" {
			continue
		}
		fields := strings.SplitN(line, "\t", 9)
		if len(fields) < 7 {
			continue
		}
		serverPID, panePID := "", ""
		if len(fields) >= 8 {
			serverPID = fields[7]
		}
		if len(fields) == 9 {
			panePID = fields[8]
		}
		panes = append(panes, PaneInfo{
			SessionName:    fields[0],
			WindowIndex:    fields[1],
			WindowName:     fields[2],
			PaneIndex:      fields[3],
			PaneCurrentCmd: fields[4],
			PaneTitle:      fields[5],
			PaneID:         fields[6],
			ServerPID:      serverPID,
			PanePID:        panePID,
		})
	}
	return panes
}
