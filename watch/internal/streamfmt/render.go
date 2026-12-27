// Package streamfmt renders a Claude Code `--output-format stream-json` run or a
// `codex exec --json` run as readable progress lines and supervises the agent
// process behind it, so a finite worker window shows what the run is doing and
// closes on its own once the run has reported its result (#1604).
//
// render.go (Claude) and codex.go (Codex) turn one stream line into zero or more
// printable lines; the process supervision lives in supervise.go. The package
// imports only the standard library, internal/sandbox and internal/tmux.
package streamfmt

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// toolSummaryRunes bounds the summary of a `[tool]` line.
	toolSummaryRunes = 120
	// textErrorRunes bounds the text of a `[tool error]` or `[error]` line.
	textErrorRunes = 200
	// rawMaxBytes bounds a `[raw]` line so one huge unrecognized line cannot
	// flood the pane.
	rawMaxBytes = 2000
	// rawTruncatedSuffix marks a `[raw]` line cut at rawMaxBytes.
	rawTruncatedSuffix = " [truncated]"
	// maxLineBytes bounds how much of one stream line is held in memory. The
	// stream is the output of an agent that may run inside a container, so a
	// writer that never sends a newline must not be able to exhaust the host
	// formatter's memory. Bytes past the cap are read and discarded.
	maxLineBytes = 8 << 20
)

// toolMainField names the input field summarized for each well-known tool.
var toolMainField = map[string]string{
	"Bash":         "command",
	"Read":         "file_path",
	"Write":        "file_path",
	"Edit":         "file_path",
	"NotebookEdit": "file_path",
	"Grep":         "pattern",
	"Glob":         "pattern",
	"Task":         "description",
	"Agent":        "description",
	"WebFetch":     "url",
	"WebSearch":    "query",
	"Skill":        "skill",
}

// resultEvent is what the supervisor needs to know about a `result` event.
type resultEvent struct {
	IsError bool
}

// errShape marks a line that is JSON but not an event of the shape its type
// promises; render prints such a line as [raw] instead.
var errShape = errors.New("unexpected event shape")

// object is one decoded JSON object whose values are decoded on demand.
type object = map[string]json.RawMessage

// lineRenderer turns one stream line into its printable lines and, when the
// line ends a turn, the result it reports.
type lineRenderer func(line string) ([]string, *resultEvent)

// consume reads newline-delimited stream lines from r, writes what renderLine
// makes of each to w and reports every result event to onResult, in order. It reads
// with a bufio.Reader rather than bufio.Scanner so a line longer than 64 KiB (a
// big tool output) never ends the stream (watch/docs/go-gotchas.md), and it
// renders a final line that has no trailing newline. A line longer than
// maxLineBytes is reported once as a truncated [raw] line the moment the cap is
// passed and the rest of it is discarded; it is never parsed.
//
// It returns when r is exhausted or fails: nil for io.EOF and for a read end
// that was closed on purpose (os.ErrClosed), otherwise the read error.
func consume(r io.Reader, w io.Writer, renderLine lineRenderer, onResult func(resultEvent)) error {
	br := bufio.NewReader(r)
	for {
		line, overflow, unfinished, err := readLine(br)
		switch {
		case overflow:
			// The retained prefix is only for display: a truncated line is never
			// parsed, so it can never be taken for a result event.
			_, _ = io.WriteString(w, rawLineTruncated(string(line))+"\n")
			if unfinished {
				err = discardLine(br)
			}
		case len(line) > 0:
			lines, res := renderLine(strings.TrimRight(string(line), "\r\n"))
			if len(lines) > 0 {
				_, _ = io.WriteString(w, strings.Join(lines, "\n")+"\n")
			}
			if res != nil {
				onResult(*res)
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, os.ErrClosed) {
				return nil
			}
			return err
		}
	}
}

// readLine reads one line without its newline, retaining at most maxLineBytes
// of it. When the line is longer it returns the first maxLineBytes bytes with
// overflow set as soon as the cap is passed, without reading further:
// unfinished then says the rest of the line (up to its newline) is still
// unread and for discardLine to skip. The error is the read error that ended
// the line, if any; a final line without a newline comes back with io.EOF.
func readLine(br *bufio.Reader) (line []byte, overflow, unfinished bool, err error) {
	for {
		var chunk []byte
		chunk, err = br.ReadSlice('\n')
		more := errors.Is(err, bufio.ErrBufferFull)
		if err == nil {
			chunk = chunk[:len(chunk)-1]
		}
		if room := maxLineBytes - len(line); len(chunk) > room {
			if more {
				err = nil
			}
			return append(line, chunk[:room]...), true, more, err
		}
		line = append(line, chunk...)
		if !more {
			return line, false, false, err
		}
	}
}

// discardLine skips input up to and including the next newline without
// retaining any of it. It returns nil once the newline is consumed.
func discardLine(br *bufio.Reader) error {
	for {
		if _, err := br.ReadSlice('\n'); !errors.Is(err, bufio.ErrBufferFull) {
			return err
		}
	}
}

// render turns one Claude stream line into its printable lines and, for a
// well-formed result event, the result it reports. A blank line renders to
// nothing. A line that is not JSON, not an object, of an unknown or missing type,
// or of a recognized type with the wrong shape renders to exactly one [raw] line
// and never reports a result. Every returned line is free of control characters.
func render(line string) ([]string, *resultEvent) {
	return renderWith(line, renderEvent)
}

// renderWith applies the blank-line and [raw] rules around one client's event
// decoder.
func renderWith(line string, decode func(string) ([]string, *resultEvent, error)) ([]string, *resultEvent) {
	if strings.TrimSpace(line) == "" {
		return nil, nil
	}
	lines, res, err := decode(line)
	if err != nil {
		return []string{rawLine(line)}, nil
	}
	return lines, res
}

// decodeEvent decodes a line as a JSON object and returns it with its type,
// which is empty when the key is absent.
func decodeEvent(line string) (object, string, error) {
	var ev object
	if err := json.Unmarshal([]byte(line), &ev); err != nil || ev == nil {
		return nil, "", errShape
	}
	typ, _, err := field[string](ev, "type")
	if err != nil {
		return nil, "", err
	}
	return ev, typ, nil
}

func renderEvent(line string) ([]string, *resultEvent, error) {
	ev, typ, err := decodeEvent(line)
	if err != nil {
		return nil, nil, err
	}
	switch typ {
	case "system":
		lines, err := renderSystem(ev)
		return lines, nil, err
	case "assistant":
		lines, err := renderAssistant(ev)
		return lines, nil, err
	case "user":
		lines, err := renderUser(ev)
		return lines, nil, err
	case "result":
		return renderResult(ev)
	}
	return nil, nil, errShape
}

func renderSystem(ev object) ([]string, error) {
	subtype, _, err := field[string](ev, "subtype")
	if err != nil {
		return nil, err
	}
	if subtype != "init" {
		return nil, nil
	}
	session, _, err := field[string](ev, "session_id")
	if err != nil {
		return nil, err
	}
	model, _, err := field[string](ev, "model")
	if err != nil {
		return nil, err
	}
	return []string{fmt.Sprintf("[start] session %s, model %s", clean(session), clean(model))}, nil
}

func renderAssistant(ev object) ([]string, error) {
	blocks, err := contentBlocks(ev, false)
	if err != nil {
		return nil, err
	}
	var lines []string
	for _, b := range blocks {
		bt, _, err := field[string](b, "type")
		if err != nil {
			return nil, err
		}
		switch bt {
		case "text":
			text, ok, err := field[string](b, "text")
			if err != nil || !ok {
				return nil, errShape
			}
			lines = append(lines, textLines(text)...)
		case "tool_use":
			l, err := renderToolUse(b)
			if err != nil {
				return nil, err
			}
			lines = append(lines, l)
		}
	}
	return lines, nil
}

// textLines splits agent text into its sanitized lines, without trailing line
// breaks; empty text has none.
func textLines(text string) []string {
	text = strings.TrimRight(text, "\r\n")
	if text == "" {
		return nil
	}
	var lines []string
	for l := range strings.SplitSeq(text, "\n") {
		lines = append(lines, clean(l))
	}
	return lines
}

func renderToolUse(b object) (string, error) {
	name, ok, err := field[string](b, "name")
	if err != nil || !ok {
		return "", errShape
	}
	input, _, err := field[object](b, "input")
	if err != nil {
		return "", err
	}
	line := "[tool] " + clean(name)
	if summary := toolSummary(name, input); summary != "" {
		line += ": " + summary
	}
	return line, nil
}

// toolSummary returns the one-line, control-free summary of a tool call: the
// tool's main field when it has one and it is a string, else the first
// string-valued input field in sorted key order, else "".
func toolSummary(name string, input object) string {
	if key := toolMainField[name]; key != "" {
		if s, ok, _ := field[string](input, key); ok {
			return summarize(s)
		}
	}
	keys := make([]string, 0, len(input))
	for k := range input {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if s, ok, _ := field[string](input, k); ok {
			return summarize(s)
		}
	}
	return ""
}

// summarize flattens a tool summary to one line of at most toolSummaryRunes.
func summarize(s string) string {
	return flatten(s, toolSummaryRunes)
}

// flatten turns line breaks into spaces (a multi-line shell command stays one
// line), removes control characters and truncates to n runes.
func flatten(s string, n int) string {
	s = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(s)
	return truncateRunes(clean(s), n)
}

func renderUser(ev object) ([]string, error) {
	blocks, err := contentBlocks(ev, true)
	if err != nil {
		return nil, err
	}
	var lines []string
	for _, b := range blocks {
		bt, _, err := field[string](b, "type")
		if err != nil {
			return nil, err
		}
		if bt != "tool_result" {
			continue
		}
		isErr, _, err := field[bool](b, "is_error")
		if err != nil {
			return nil, err
		}
		if !isErr {
			continue
		}
		text, err := toolResultText(b)
		if err != nil {
			return nil, err
		}
		lines = append(lines, strings.TrimRight("[tool error] "+firstLineText(text, textErrorRunes), " "))
	}
	return lines, nil
}

// toolResultText returns the text of a tool_result block whose content is a
// string or an array of text blocks (other block kinds carry no text).
func toolResultText(b object) (string, error) {
	raw, ok := b["content"]
	if !ok || isNull(raw) {
		return "", nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s, nil
	}
	var parts []object
	if err := json.Unmarshal(raw, &parts); err != nil {
		return "", errShape
	}
	var texts []string
	for _, p := range parts {
		if p == nil {
			return "", errShape
		}
		if pt, _, err := field[string](p, "type"); err != nil {
			return "", err
		} else if pt != "text" {
			continue
		}
		text, ok, err := field[string](p, "text")
		if err != nil {
			return "", err
		}
		if ok {
			texts = append(texts, text)
		}
	}
	return strings.Join(texts, "\n"), nil
}

func renderResult(ev object) ([]string, *resultEvent, error) {
	subtype, _, err := field[string](ev, "subtype")
	if err != nil {
		return nil, nil, err
	}
	isErr, _, err := field[bool](ev, "is_error")
	if err != nil {
		return nil, nil, err
	}
	turns, hasTurns, err := field[float64](ev, "num_turns")
	if err != nil {
		return nil, nil, err
	}
	durMS, hasDur, err := field[float64](ev, "duration_ms")
	if err != nil {
		return nil, nil, err
	}
	cost, hasCost, err := field[float64](ev, "total_cost_usd")
	if err != nil {
		return nil, nil, err
	}
	text, _, err := field[string](ev, "result")
	if err != nil {
		return nil, nil, err
	}

	var b strings.Builder
	b.WriteString("[result]")
	if subtype != "" {
		b.WriteString(" " + clean(subtype))
	}
	if isErr {
		b.WriteString(" (error)")
	}
	if hasTurns {
		b.WriteString(", " + strconv.FormatFloat(turns, 'f', -1, 64) + " turns")
	}
	if hasDur {
		b.WriteString(", " + roundedDuration(durMS).String())
	}
	if hasCost {
		fmt.Fprintf(&b, ", $%.2f", cost)
	}
	lines := []string{b.String()}
	if isErr && text != "" {
		lines = append(lines, errorLine(text))
	}
	return lines, &resultEvent{IsError: isErr}, nil
}

// errorLine is the [error] line for the first line of text.
func errorLine(text string) string {
	return strings.TrimRight("[error] "+firstLineText(text, textErrorRunes), " ")
}

// maxDurationMS keeps the millisecond-to-Duration conversion inside int64.
const maxDurationMS = float64(1 << 40)

// roundedDuration converts a millisecond count to a Duration rounded to whole
// seconds; negative and absurd values are clamped.
func roundedDuration(ms float64) time.Duration {
	ms = min(max(ms, 0), maxDurationMS)
	return (time.Duration(ms) * time.Millisecond).Round(time.Second)
}

// contentBlocks returns the content blocks of an event's message. A string
// content (a user prompt) yields no blocks when allowString is set; any other
// shape is errShape.
func contentBlocks(ev object, allowString bool) ([]object, error) {
	msg, ok, err := field[object](ev, "message")
	if err != nil || !ok {
		return nil, errShape
	}
	raw, ok := msg["content"]
	if !ok || isNull(raw) {
		return nil, errShape
	}
	if allowString {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return nil, nil
		}
	}
	var blocks []object
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return nil, errShape
	}
	for _, b := range blocks {
		if b == nil {
			return nil, errShape
		}
	}
	return blocks, nil
}

// field decodes obj[key] into a T. An absent key and a JSON null both report
// present == false; a value of the wrong JSON type is errShape.
func field[T any](obj object, key string) (v T, present bool, err error) {
	raw, ok := obj[key]
	if !ok || isNull(raw) {
		return v, false, nil
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		var zero T
		return zero, false, errShape
	}
	return v, true, nil
}

func isNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// rawLine renders a line the formatter does not understand: sanitized,
// capped at rawMaxBytes (never inside a rune) and prefixed with [raw].
func rawLine(line string) string {
	s := clean(line)
	if len(s) > rawMaxBytes {
		return rawLineTruncated(s)
	}
	return "[raw] " + s
}

// rawLineTruncated renders the retained prefix of a line that was cut at
// maxLineBytes: like rawLine, but the truncation marker is always present
// because the line itself is longer than what was kept.
func rawLineTruncated(prefix string) string {
	s := clean(prefix)
	if len(s) > rawMaxBytes {
		cut := rawMaxBytes
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut]
	}
	return "[raw] " + s + rawTruncatedSuffix
}

// firstLineText returns the first line of s, sanitized and truncated to n runes.
func firstLineText(s string, n int) string {
	first, _, _ := strings.Cut(s, "\n")
	return truncateRunes(clean(first), n)
}

// truncateRunes cuts s to at most n runes.
func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	count := 0
	for i := range s {
		if count == n {
			return s[:i]
		}
		count++
	}
	return s
}

// clean makes s safe to write to a terminal: invalid UTF-8 becomes U+FFFD
// first (so a raw 8-bit 0x9B CSI byte can never reach the pane), then C0
// controls other than tab, DEL, C1 controls and ESC are removed.
func clean(s string) string {
	s = strings.ToValidUTF8(s, "�")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t':
			return r
		case r < 0x20, r == 0x7f, r >= 0x80 && r <= 0x9f:
			return -1
		}
		return r
	}, s)
}
