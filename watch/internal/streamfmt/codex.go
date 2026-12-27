package streamfmt

import (
	"strconv"
	"strings"
)

// The events of `codex exec --json` (codex 0.180.0). Only turn.completed and
// turn.failed end a turn: a top-level error is also what Codex prints for each
// reconnect attempt before a turn that then succeeds.

// codexErrorRunes bounds the text of a Codex `[error]` line. It is larger than
// textErrorRunes because the whole message is kept, and it can be a JSON body.
const codexErrorRunes = 500

// renderCodex is render for a Codex stream: the same blank-line and [raw]
// rules, with Codex's events.
func renderCodex(line string) ([]string, *resultEvent) {
	return renderWith(line, renderCodexEvent)
}

func renderCodexEvent(line string) ([]string, *resultEvent, error) {
	ev, typ, err := decodeEvent(line)
	if err != nil {
		return nil, nil, err
	}
	switch typ {
	case "thread.started":
		id, err := required[string](ev, "thread_id")
		if err != nil {
			return nil, nil, err
		}
		return []string{"[start] session " + clean(id)}, nil, nil
	case "turn.started":
		return nil, nil, nil
	case "turn.completed":
		return []string{"[result] completed"}, &resultEvent{}, nil
	case "turn.failed":
		lines, err := renderCodexTurnFailed(ev)
		if err != nil {
			return nil, nil, err
		}
		return lines, &resultEvent{IsError: true}, nil
	case "error":
		message, err := required[string](ev, "message")
		if err != nil {
			return nil, nil, err
		}
		return []string{codexErrorLine(message)}, nil, nil
	case "item.started", "item.updated", "item.completed":
		lines, err := renderCodexItem(typ, ev)
		return lines, nil, err
	}
	return nil, nil, errShape
}

func renderCodexTurnFailed(ev object) ([]string, error) {
	failure, _, err := field[object](ev, "error")
	if err != nil {
		return nil, err
	}
	message, _, err := field[string](failure, "message")
	if err != nil {
		return nil, err
	}
	lines := []string{"[result] failed (error)"}
	if message != "" {
		lines = append(lines, codexErrorLine(message))
	}
	return lines, nil
}

// codexErrorLine is the [error] line for a whole message. A Codex message is
// often a pretty-printed JSON body, whose first line alone says nothing.
func codexErrorLine(message string) string {
	return strings.TrimRight("[error] "+flatten(message, codexErrorRunes), " ")
}

// renderCodexItem renders one item event: a tool call when it starts, a message,
// file change or error when it completes, and a failure of any item. An item of
// an unknown type is errShape whatever the event.
func renderCodexItem(event string, ev object) ([]string, error) {
	item, err := required[object](ev, "item")
	if err != nil {
		return nil, err
	}
	typ, err := required[string](item, "type")
	if err != nil {
		return nil, err
	}
	switch typ {
	case "agent_message", "command_execution", "mcp_tool_call", "web_search", "collab_tool_call",
		"tool_call", "file_change", "error", "reasoning", "todo_list", "function_call_output",
		"hook_prompt", "sub_agent_activity":
	default:
		return nil, errShape
	}
	if event == "item.updated" {
		return nil, nil
	}
	if typ == "error" {
		message, err := required[string](item, "message")
		if err != nil {
			return nil, err
		}
		return []string{codexErrorLine(message)}, nil
	}
	if event == "item.completed" {
		status, _, err := field[string](item, "status")
		if err != nil {
			return nil, err
		}
		if status == "failed" || status == "declined" {
			return renderCodexFailure(typ, status, item)
		}
	}
	switch {
	case typ == "agent_message" && event == "item.completed":
		return renderCodexMessage(item)
	case typ == "file_change" && event == "item.completed":
		paths, err := changedPaths(item)
		if err != nil {
			return nil, err
		}
		return []string{toolLine(typ, paths)}, nil
	case event == "item.started":
		return renderCodexToolStart(typ, item)
	}
	return nil, nil
}

func renderCodexMessage(item object) ([]string, error) {
	text, err := required[string](item, "text")
	if err != nil {
		return nil, err
	}
	return textLines(text), nil
}

// renderCodexToolStart renders the [tool] line of a started tool call; the other
// item types print nothing when they start.
func renderCodexToolStart(typ string, item object) ([]string, error) {
	var (
		summary string
		err     error
	)
	switch typ {
	case "command_execution":
		summary, err = required[string](item, "command")
	case "mcp_tool_call":
		var server string
		if server, _, err = field[string](item, "server"); err == nil {
			summary, err = required[string](item, "tool")
			if server != "" {
				summary = server + "." + summary
			}
		}
	case "web_search":
		// The query can still be empty when the search starts.
		summary, _, err = field[string](item, "query")
	case "collab_tool_call":
		summary, err = required[string](item, "tool")
	case "tool_call":
		summary, _, err = field[string](item, "tool")
	default:
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return []string{toolLine(typ, summary)}, nil
}

// renderCodexFailure renders the [tool error] line of a failed or declined item:
// its type and status, then what the item says about why.
func renderCodexFailure(typ, status string, item object) ([]string, error) {
	line := "[tool error] " + typ + " " + status
	var detail string
	switch typ {
	case "command_execution":
		code, ok, err := field[int](item, "exit_code")
		if err != nil {
			return nil, err
		}
		if ok {
			line += ", exit " + strconv.Itoa(code)
		}
		output, _, err := field[string](item, "aggregated_output")
		if err != nil {
			return nil, err
		}
		detail = firstLineText(output, textErrorRunes)
	case "mcp_tool_call":
		failure, _, err := field[object](item, "error")
		if err != nil {
			return nil, err
		}
		message, _, err := field[string](failure, "message")
		if err != nil {
			return nil, err
		}
		detail = firstLineText(message, textErrorRunes)
	case "file_change":
		paths, err := changedPaths(item)
		if err != nil {
			return nil, err
		}
		detail = summarize(paths)
	}
	if detail != "" {
		line += ": " + detail
	}
	return []string{line}, nil
}

// changedPaths joins the paths of a file_change item.
func changedPaths(item object) (string, error) {
	changes, err := required[[]object](item, "changes")
	if err != nil {
		return "", err
	}
	paths := make([]string, 0, len(changes))
	for _, c := range changes {
		path, err := required[string](c, "path")
		if err != nil {
			return "", err
		}
		paths = append(paths, path)
	}
	return strings.Join(paths, ", "), nil
}

// toolLine is the [tool] line of a Codex item, named by the item's type.
func toolLine(typ, summary string) string {
	line := "[tool] " + typ
	if s := summarize(summary); s != "" {
		line += ": " + s
	}
	return line
}

// required is field for a key the event cannot do without.
func required[T any](obj object, key string) (T, error) {
	v, present, err := field[T](obj, key)
	if err == nil && !present {
		err = errShape
	}
	return v, err
}
