package babysit

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// `cenci babysit list` (#1713): what every supervised PR is waiting for and when it
// is checked next, read from the state files alone. List makes no gh call and
// writes nothing: it reads each state file once, read-only, through the strict read
// every other reader uses (readStateBytesStrict: a symlink, another user's or a
// group- or other-writable file, an over-size file and a FIFO are unreadable, #1985),
// decodes it through
// decodeStateStrict (a file that is empty, `{}` or `null` is unreadable, not a
// zero state), asks processOwned whether the recorded supervisor still runs, and
// derives everything else from the recorded fields. The renderers below are what
// `cenci babysit list`, `cenci status` and the widget count call.

const (
	// ListStatusNeedsInput is the status of a live supervisor waiting for a human.
	ListStatusNeedsInput = "needs-input"
	// ListStatusNotRunning is the status of a state whose supervisor is gone: no
	// recorded pid, a pid that is gone or is not this PR's supervisor, a stopped
	// state, or an arming one past armingLivenessGrace.
	ListStatusNotRunning = "not running"
	// ListStatusUnreadable is the status of a state file that cannot be read or
	// decoded, or whose top-level JSON value is an object with no keys or `null`
	// (a blanked file, not a state).
	ListStatusUnreadable = "state unreadable"
	// HoldNotRecorded is the hold reason of a state a supervisor that predates hold
	// reasons wrote (no WaitReasonSupport). A state recorded `arming` or `stopped`
	// never carries it, whatever its derived status.
	HoldNotRecorded = "not recorded"
	// NoSupervisorsText is the text output when there is no row.
	NoSupervisorsText = "No armed babysit supervisors."

	listStatusArming   = "arming"
	listStatusRunning  = "running"
	listStatusRetrying = "retrying"
	// listStatusStopped is the recorded status of a state `cenci babysit stop` left.
	listStatusStopped = "stopped"
	// listUnknownPR stands for a PR number that is neither in the state nor in its
	// file name.
	listUnknownPR = "?"
)

// ListRow is one state file of the babysit state directory. Its JSON keys are the
// fixed output of `cenci babysit list --json`, all always present; times are
// RFC 3339 in UTC, and an empty string means "none".
type ListRow struct {
	Repo string `json:"repo"`
	// PR is the PR number as text, or "?" for an unreadable file whose name has none.
	PR string `json:"pr"`
	// Status is arming, running, retrying, needs-input, not running or state
	// unreadable.
	Status string `json:"status"`
	// HoldReason and HoldDetail are the words the supervisor logs for what it is
	// waiting on; HoldNotRecorded for a state that predates them.
	HoldReason string `json:"holdReason"`
	HoldDetail string `json:"holdDetail"`
	// ClearCommand is the command that clears a needs-input hold, `merge by hand`
	// when none does.
	ClearCommand      string `json:"clearCommand"`
	AutomergeDecision string `json:"automergeDecision"`
	// AutomergeStage is the first failing stage of a held decision, rendered
	// `<key>: <reason>`, or `held: <reason>` when no stage failed.
	AutomergeStage  string `json:"automergeStage"`
	AutomergeReason string `json:"automergeReason"`
	// LastTickAt is when the state was last saved by its supervisor.
	LastTickAt string `json:"lastTickAt"`
	// NextCheckAt is empty for a row that is not running or is still arming.
	NextCheckAt          string `json:"nextCheckAt"`
	ProbeIntervalSeconds int64  `json:"probeIntervalSeconds"`
}

// List reads every supervisor state in the babysit state directory (stateDirOverride
// mirrors --state-dir; "" is the standard location) into rows sorted by repo and PR
// number. It follows TargetHolds' and LiveSupervisors' listing rules: a directory
// that does not exist is empty (nil, nil, nil), one that cannot be listed is an
// error, only *.json entries are state, and an entry that vanished between the
// listing and the read is skipped. Each file is read through readStateBytesStrict,
// the byte-returning half of readStateStrict, so List and the guards agree on what
// is readable. A state file that cannot be read or decoded, or
// whose top-level JSON value is an object with no keys or `null`, is a
// `state unreadable` row (its PR taken from the file name, else "?") and its path is
// also returned in unreadable, so the caller can fail without losing the other rows.
func List(stateDirOverride string) (rows []ListRow, unreadable []string, err error) {
	dir, err := stateDir(stateDirOverride)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve babysit state directory: %w", err)
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("list babysit state directory %s: %w", dir, err)
	}
	now := time.Now()
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		b, err := readStateBytesStrict(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		var s State
		ok := err == nil && !blankStateJSON(b)
		if ok {
			s, err = decodeStateStrict(path, b)
			ok = err == nil
		}
		if !ok {
			unreadable = append(unreadable, path)
			rows = append(rows, ListRow{PR: prFromStateFileName(e.Name()), Status: ListStatusUnreadable})
			continue
		}
		rows = append(rows, listRowOf(s, e.Name(), now))
	}
	slices.SortStableFunc(rows, compareListRows)
	return rows, unreadable, nil
}

// blankStateJSON reports whether b is a JSON object with no keys or `null`
// (whitespace allowed): what a blanked state file holds. Empty or truncated
// input is not blank, it already fails to decode.
func blankStateJSON(b []byte) bool {
	var m map[string]json.RawMessage
	return json.Unmarshal(b, &m) == nil && len(m) == 0
}

// compareListRows orders by repo (case-insensitively), then by PR number.
func compareListRows(a, b ListRow) int {
	if c := cmp.Compare(strings.ToLower(a.Repo), strings.ToLower(b.Repo)); c != 0 {
		return c
	}
	an, aerr := strconv.Atoi(a.PR)
	bn, berr := strconv.Atoi(b.PR)
	if aerr != nil || berr != nil {
		return cmp.Compare(a.PR, b.PR)
	}
	return cmp.Compare(an, bn)
}

// prFromStateFileName is the PR number of a state file named `<repo hash>-<pr>.json`,
// "?" for any other name.
func prFromStateFileName(name string) string {
	base := strings.TrimSuffix(name, ".json")
	i := strings.LastIndex(base, "-")
	if i < 0 {
		return listUnknownPR
	}
	pr := base[i+1:]
	if n, err := strconv.Atoi(pr); err != nil || n <= 0 || strconv.Itoa(n) != pr {
		return listUnknownPR
	}
	return pr
}

// listRowOf derives a row from a decoded state. Every text is single-line and
// bounded: the file is plain JSON a person or an older binary may have written.
func listRowOf(s State, fileName string, now time.Time) ListRow {
	pr := sanitizeBounded(s.PR, detailMaxLen)
	if pr == "" {
		pr = prFromStateFileName(fileName)
	}
	status := listStatusOf(s, pr, now)
	row := ListRow{
		Repo:              sanitizeBounded(s.Repo, detailMaxLen),
		PR:                pr,
		Status:            status,
		AutomergeDecision: sanitizeBounded(s.AutomergeDecision, detailMaxLen),
		AutomergeStage:    sanitizeBounded(listAutomergeStage(s), workerNoteMaxLen),
		AutomergeReason:   sanitizeBounded(s.AutomergeReason, workerNoteMaxLen),
		LastTickAt:        listTime(s.UpdatedAt),
	}
	switch reason, detail := shownHold(&s); {
	case reason != "":
		row.HoldReason, row.HoldDetail, row.ClearCommand = reason, detail, s.ClearCommand
	case !s.WaitReasonSupport && s.Status != listStatusArming && s.Status != listStatusStopped:
		// The arming parent never attests to its child, so a state recorded arming is
		// not an old one, inside armingLivenessGrace or past it (its derived status is
		// then not running), whatever its pid; and the state `cenci babysit stop`
		// writes (stoppedState) never carries the flag: neither predates hold reasons.
		row.HoldReason = HoldNotRecorded
	}
	row.HoldReason = sanitizeBounded(row.HoldReason, workerNoteMaxLen)
	row.HoldDetail = sanitizeBounded(row.HoldDetail, workerNoteMaxLen)
	row.ClearCommand = sanitizeBounded(row.ClearCommand, workerNoteMaxLen)

	if status == listStatusRunning || status == listStatusRetrying || status == ListStatusNeedsInput {
		next := s.NextCheckAt
		if next.IsZero() && !s.UpdatedAt.IsZero() {
			next = s.UpdatedAt.Add(time.Duration(s.CurrentDelaySeconds) * time.Second)
		}
		row.NextCheckAt = listTime(next)
		row.ProbeIntervalSeconds = s.ProbeIntervalSeconds
	}
	return row
}

// listStatusOf is the supervisor status of s for PR pr: the recorded status when
// processOwned verifies the recorded pid, `arming` for an arming state inside
// armingLivenessGrace, and `not running` for everything else (no pid, a gone pid, a
// live pid that is not this PR's supervisor, a stopped state, an arming state past
// the grace window). It is stricter than supervisorLive, which counts an old PID-0
// needs-input state as live for the close guard: a list that said `needs-input` for
// a supervisor that is not there would mislead.
func listStatusOf(s State, pr string, now time.Time) string {
	if s.Status == listStatusStopped {
		return ListStatusNotRunning
	}
	if s.PID > 0 {
		if !processOwned(s.PID, pr) {
			return ListStatusNotRunning
		}
		switch s.Status {
		case listStatusArming, listStatusRetrying, ListStatusNeedsInput:
			return s.Status
		}
		return listStatusRunning
	}
	if s.Status == listStatusArming && now.Sub(s.UpdatedAt) < armingLivenessGrace {
		return listStatusArming
	}
	return ListStatusNotRunning
}

// listAutomergeStage is the first stage of the condition chain that was reached
// and failed, rendered `<key>: <reason>`, for a held decision; `held: <reason>`
// when the decision is held with no failing stage recorded (no conditions, or a
// merge the chain passed but GitHub rejected); empty otherwise.
func listAutomergeStage(s State) string {
	if s.AutomergeDecision != "held" {
		return ""
	}
	for _, key := range automergeStageKeys {
		for _, c := range s.AutomergeConditions {
			if c.Key == key && c.Reached && !c.Pass {
				if s.AutomergeReason == "" {
					return key
				}
				return key + ": " + s.AutomergeReason
			}
		}
	}
	if s.AutomergeReason == "" {
		return ""
	}
	return "held: " + s.AutomergeReason
}

func listTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// NeedsInputCount is how many rows are waiting for a human: the widget's
// babysit_needs_input.
func NeedsInputCount(rows []ListRow) int {
	n := 0
	for _, r := range rows {
		if r.Status == ListStatusNeedsInput {
			n++
		}
	}
	return n
}

// RenderListText is one line per row, in the order given, or NoSupervisorsText
// when there is none. Each line is
// `<repo> #<pr> | <status> | hold: <reason> — <detail> [| clear: <command>] |
// automerge: <decision> (<stage>) | last tick: <time> | next check: <time> [probe every <n>m]`,
// with `-` for an empty value.
func RenderListText(rows []ListRow) string {
	if len(rows) == 0 {
		return NoSupervisorsText + "\n"
	}
	var sb strings.Builder
	for _, r := range rows {
		sb.WriteString(r.textLine())
		sb.WriteByte('\n')
	}
	return sb.String()
}

func (r ListRow) textLine() string {
	parts := []string{listOneLine(listOr(r.Repo, listUnknownPR)) + " #" + listOneLine(r.PR), listOneLine(r.Status)}
	if r.Status == ListStatusUnreadable {
		return strings.Join(parts, " | ")
	}
	hold := listOr(listOneLine(r.HoldReason), "-")
	if r.HoldDetail != "" {
		hold += " — " + listOneLine(r.HoldDetail)
	}
	parts = append(parts, "hold: "+hold)
	if r.ClearCommand != "" {
		parts = append(parts, "clear: "+listOneLine(r.ClearCommand))
	}
	automerge := listOr(listOneLine(r.AutomergeDecision), "-")
	if r.AutomergeStage != "" {
		automerge += " (" + listOneLine(r.AutomergeStage) + ")"
	}
	parts = append(parts, "automerge: "+automerge, "last tick: "+listOr(r.LastTickAt, "-"), "next check: "+r.nextCheckText())
	return strings.Join(parts, " | ")
}

// nextCheckText is the next check time, `-` when there is none, and `probe every
// <n>m` after it while the supervisor's PR probe is on.
func (r ListRow) nextCheckText() string {
	if r.NextCheckAt == "" {
		return "-"
	}
	text := r.NextCheckAt
	if r.ProbeIntervalSeconds > 0 {
		text += " probe every " + durationText(time.Duration(r.ProbeIntervalSeconds)*time.Second)
	}
	return text
}

// StatusLine is the compact one-line form `cenci status` prints per row:
// `#<pr> <repo> <status>[; hold: <reason>]; next: <time or ->`.
func (r ListRow) StatusLine() string {
	line := "#" + listOneLine(r.PR) + " " + listOneLine(listOr(r.Repo, listUnknownPR)) + " " + listOneLine(r.Status)
	if r.HoldReason != "" {
		line += "; hold: " + listOneLine(r.HoldReason)
	}
	return line + "; next: " + listOr(r.NextCheckAt, "-")
}

// RenderListJSON is the rows as one JSON array on one line, `[]` when there is none
// (never null). HTML escaping is off, so the `<key>` placeholders of a recovery
// command read as written.
func RenderListJSON(rows []ListRow) ([]byte, error) {
	if rows == nil {
		rows = []ListRow{}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(rows); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// listOneLine keeps a rendered value on its line, whatever a caller put in a row.
func listOneLine(text string) string { return sanitizeBounded(text, workerNoteMaxLen) }

func listOr(text, fallback string) string {
	if text == "" {
		return fallback
	}
	return text
}
