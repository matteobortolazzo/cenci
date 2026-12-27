package streamfmt

import (
	"bytes"
	"context"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The event shapes are those of `codex exec --json` from codex 0.180.0.
const (
	codexThread    = `{"type":"thread.started","thread_id":"t-1"}`
	codexTurn      = `{"type":"turn.started"}`
	codexMessage   = `{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"all done"}}`
	codexDone      = `{"type":"turn.completed","usage":{"input_tokens":10,"cached_input_tokens":0,"output_tokens":2}}`
	codexFailed    = `{"type":"turn.failed","error":{"message":"request refused"}}`
	codexReconnect = `{"type":"error","message":"Reconnecting... 1/2"}`
)

const (
	codexWorking     = reportPrefix + "state=working:app=codex\x07"
	codexReportDone  = reportPrefix + "state=done:app=codex\x07"
	codexReportError = reportPrefix + "state=error:app=codex\x07"
)

// codexItem builds one item event.
func codexItem(t *testing.T, event string, item map[string]any) string {
	t.Helper()
	item["id"] = "item_1"
	return mustJSON(t, map[string]any{"type": event, "item": item})
}

func codexHarness(t *testing.T, script string, args ...string) *harness {
	t.Helper()
	h := reportHarness(t, script, args...)
	h.opts.Agent = AgentCodex
	return h
}

// ---- Rendering ------------------------------------------------------------

func TestCodexThreadStartedPrintsTheSessionAndTurnStartedNothing(t *testing.T) {
	got, res := renderCodex(codexThread)
	assertLines(t, got, "[start] session t-1")
	if res != nil {
		t.Fatalf("thread.started reported a result: %+v", res)
	}

	got, res = renderCodex(codexTurn)
	assertLines(t, got)
	if res != nil {
		t.Fatalf("turn.started reported a result: %+v", res)
	}
}

func TestCodexAgentMessagePrintsItsLinesWhenCompleted(t *testing.T) {
	got, res := renderCodex(codexItem(t, "item.completed", map[string]any{"type": "agent_message", "text": "first\nsecond \u001b[31m\n"}))
	assertLines(t, got, "first", "second [31m")
	if res != nil {
		t.Fatalf("agent_message reported a result: %+v", res)
	}
}

func TestCodexStartedToolItemsPrintOneToolLine(t *testing.T) {
	cases := []struct {
		name string
		item map[string]any
		want string
	}{
		{
			"command",
			map[string]any{"type": "command_execution", "command": "go test\n./...", "aggregated_output": "", "exit_code": nil, "status": "in_progress"},
			"[tool] command_execution: go test ./...",
		},
		{
			"long command is truncated",
			map[string]any{"type": "command_execution", "command": strings.Repeat("é", 300), "status": "in_progress"},
			"[tool] command_execution: " + strings.Repeat("é", toolSummaryRunes),
		},
		{
			"mcp tool",
			map[string]any{"type": "mcp_tool_call", "server": "docs", "tool": "search", "status": "in_progress"},
			"[tool] mcp_tool_call: docs.search",
		},
		{
			"web search",
			map[string]any{"type": "web_search", "query": "go generics"},
			"[tool] web_search: go generics",
		},
		{
			"web search without a query yet",
			map[string]any{"type": "web_search", "query": ""},
			"[tool] web_search",
		},
		{
			"collab tool",
			map[string]any{"type": "collab_tool_call", "tool": "spawn_agent", "status": "in_progress"},
			"[tool] collab_tool_call: spawn_agent",
		},
		{
			"generic tool call",
			map[string]any{"type": "tool_call", "tool": "lookup", "status": "in_progress"},
			"[tool] tool_call: lookup",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, res := renderCodex(codexItem(t, "item.started", tc.item))
			assertLines(t, got, tc.want)
			if res != nil {
				t.Fatalf("a tool item reported a result: %+v", res)
			}
		})
	}
}

func TestCodexCompletedFileChangeListsThePaths(t *testing.T) {
	got, _ := renderCodex(codexItem(t, "item.completed", map[string]any{
		"type":   "file_change",
		"status": "completed",
		"changes": []any{
			map[string]any{"path": "a.go", "kind": "update"},
			map[string]any{"path": "dir/b.go", "kind": "add"},
		},
	}))
	assertLines(t, got, "[tool] file_change: a.go, dir/b.go")
}

func TestCodexFailedAndDeclinedItemsPrintAToolError(t *testing.T) {
	cases := []struct {
		name string
		item map[string]any
		want string
	}{
		{
			"failed command",
			map[string]any{"type": "command_execution", "command": "false", "aggregated_output": "boom\nmore", "exit_code": 2, "status": "failed"},
			"[tool error] command_execution failed, exit 2: boom",
		},
		{
			"declined command without output",
			map[string]any{"type": "command_execution", "command": "rm x", "aggregated_output": "", "status": "declined"},
			"[tool error] command_execution declined",
		},
		{
			"failed mcp tool",
			map[string]any{"type": "mcp_tool_call", "server": "docs", "tool": "search", "status": "failed", "error": map[string]any{"message": "no server\ntrace"}},
			"[tool error] mcp_tool_call failed: no server",
		},
		{
			"failed file change",
			map[string]any{"type": "file_change", "status": "failed", "changes": []any{map[string]any{"path": "a.go", "kind": "update"}}},
			"[tool error] file_change failed: a.go",
		},
		{
			"failed collab tool",
			map[string]any{"type": "collab_tool_call", "tool": "wait", "status": "failed"},
			"[tool error] collab_tool_call failed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, res := renderCodex(codexItem(t, "item.completed", tc.item))
			assertLines(t, got, tc.want)
			if res != nil {
				t.Fatalf("a failed item reported a result: %+v", res)
			}
		})
	}
}

func TestCodexSuccessfulCompletedToolItemsPrintNothing(t *testing.T) {
	got, _ := renderCodex(codexItem(t, "item.completed", map[string]any{
		"type": "command_execution", "command": "true", "aggregated_output": "ok", "exit_code": 0, "status": "completed",
	}))
	assertLines(t, got)
}

func TestCodexQuietItemTypesAndUpdatesPrintNothing(t *testing.T) {
	for _, typ := range []string{"reasoning", "todo_list", "function_call_output", "hook_prompt", "sub_agent_activity"} {
		for _, event := range []string{"item.started", "item.updated", "item.completed"} {
			t.Run(typ+"/"+event, func(t *testing.T) {
				got, res := renderCodex(codexItem(t, event, map[string]any{"type": typ}))
				assertLines(t, got)
				if res != nil {
					t.Fatalf("result = %+v, want none", res)
				}
			})
		}
	}
	for _, typ := range []string{"agent_message", "command_execution", "mcp_tool_call", "web_search", "collab_tool_call", "tool_call", "file_change", "error"} {
		t.Run(typ+"/item.updated", func(t *testing.T) {
			got, res := renderCodex(codexItem(t, "item.updated", map[string]any{"type": typ}))
			assertLines(t, got)
			if res != nil {
				t.Fatalf("result = %+v, want none", res)
			}
		})
	}
}

// An error that is not the end of the turn is a progress line, never a result.
func TestCodexErrorEventAndErrorItemPrintALineAndNoResult(t *testing.T) {
	cases := map[string]string{
		"top-level error": `{"type":"error","message":"Reconnecting... 1/2\ndetail"}`,
		"error item":      codexItem(t, "item.completed", map[string]any{"type": "error", "message": "Reconnecting... 1/2\ndetail"}),
	}
	for name, line := range cases {
		t.Run(name, func(t *testing.T) {
			got, res := renderCodex(line)
			assertLines(t, got, "[error] Reconnecting... 1/2 detail")
			if res != nil {
				t.Fatalf("result = %+v, want none", res)
			}
		})
	}
}

// A Codex error message can be a pretty-printed JSON body, whose first line says
// nothing: the whole message goes on one sanitized, bounded line.
func TestCodexMultiLineErrorMessagesStayWholeOnOneLine(t *testing.T) {
	const message = "{\r\n  \"error\": {\n    \"message\": \"model not found\u001b[31m\"\r  }\n}\n"
	const flat = `[error] {   "error": {     "message": "model not found[31m"   } }`
	long := "first\n" + strings.Repeat("é", codexErrorRunes)
	capped := "[error] first " + strings.Repeat("é", codexErrorRunes-len("first "))

	for _, tc := range []struct {
		name, message, want string
	}{
		{"pretty-printed JSON", message, flat},
		{"over the cap", long, capped},
	} {
		lines := map[string]struct {
			line string
			want []string
		}{
			"turn.failed": {
				mustJSON(t, map[string]any{"type": "turn.failed", "error": map[string]any{"message": tc.message}}),
				[]string{"[result] failed (error)", tc.want},
			},
			"error event": {mustJSON(t, map[string]any{"type": "error", "message": tc.message}), []string{tc.want}},
			"error item":  {codexItem(t, "item.completed", map[string]any{"type": "error", "message": tc.message}), []string{tc.want}},
		}
		for kind, l := range lines {
			t.Run(tc.name+"/"+kind, func(t *testing.T) {
				got, _ := renderCodex(l.line)
				assertLines(t, got, l.want...)
			})
		}
	}
}

func TestCodexTurnEventsReportTheResult(t *testing.T) {
	got, res := renderCodex(codexDone)
	assertLines(t, got, "[result] completed")
	if res == nil || res.IsError {
		t.Fatalf("turn.completed result = %+v, want a success", res)
	}

	got, res = renderCodex(codexFailed)
	assertLines(t, got, "[result] failed (error)", "[error] request refused")
	if res == nil || !res.IsError {
		t.Fatalf("turn.failed result = %+v, want a failure", res)
	}

	got, res = renderCodex(`{"type":"turn.failed"}`)
	assertLines(t, got, "[result] failed (error)")
	if res == nil || !res.IsError {
		t.Fatalf("turn.failed without an error = %+v, want a failure", res)
	}
}

func TestCodexBlankLineRendersNothing(t *testing.T) {
	got, res := renderCodex("  \t")
	assertLines(t, got)
	if res != nil {
		t.Fatalf("result = %+v, want none", res)
	}
}

func TestCodexUnreadableLinesPrintOneRawLineAndNoResult(t *testing.T) {
	cases := map[string]string{
		"not json":                     "Reading additional input",
		"truncated json":               `{"type":"turn.completed"`,
		"not an object":                `["turn.completed"]`,
		"null":                         `null`,
		"missing type":                 `{"thread_id":"t"}`,
		"type not a string":            `{"type":7}`,
		"unknown event":                `{"type":"turn.paused"}`,
		"claude result event":          resultOK,
		"thread without id":            `{"type":"thread.started"}`,
		"turn failed error not object": `{"type":"turn.failed","error":"boom"}`,
		"error without message":        `{"type":"error"}`,
		"item missing":                 `{"type":"item.completed"}`,
		"item not an object":           `{"type":"item.completed","item":"x"}`,
		"item without type":            `{"type":"item.completed","item":{"id":"i"}}`,
		"unknown item type":            `{"type":"item.completed","item":{"type":"hologram"}}`,
		"unknown failed item type":     `{"type":"item.completed","item":{"type":"hologram","status":"failed"}}`,
		"unknown updated item type":    `{"type":"item.updated","item":{"type":"hologram"}}`,
		"message without text":         `{"type":"item.completed","item":{"type":"agent_message"}}`,
		"command not a string":         `{"type":"item.started","item":{"type":"command_execution","command":["ls"]}}`,
		"exit code not a number":       `{"type":"item.completed","item":{"type":"command_execution","status":"failed","exit_code":"2"}}`,
		"mcp without tool":             `{"type":"item.started","item":{"type":"mcp_tool_call","server":"docs"}}`,
		"changes not an array":         `{"type":"item.completed","item":{"type":"file_change","changes":"a.go"}}`,
		"change without path":          `{"type":"item.completed","item":{"type":"file_change","changes":[{"kind":"add"}]}}`,
		"status not a string":          `{"type":"item.completed","item":{"type":"reasoning","status":1}}`,
	}
	for name, line := range cases {
		t.Run(name, func(t *testing.T) {
			got, res := renderCodex(line)
			assertLines(t, got, "[raw] "+line)
			if res != nil {
				t.Fatalf("an unreadable line reported a result: %+v", res)
			}
		})
	}
}

// ---- The run: working, completed turn, failure ----------------------------

func TestCodexRunReportsItsStates(t *testing.T) {
	cases := []struct {
		name   string
		script string
		code   int
		want   []string
	}{
		{"completed turn", emit(codexThread, codexTurn, codexMessage, codexDone), 0, []string{codexWorking, codexReportDone}},
		// The final event decides, not the exit status that follows it.
		{"completed turn then non-zero exit", emit(codexThread, codexTurn, codexDone) + "; exit 1", 0, []string{codexWorking, codexReportDone}},
		{"failed turn", emit(codexThread, codexTurn, codexReconnect, codexFailed) + "; exit 1", 1, []string{codexWorking, codexReportError}},
		// The reconnect error is not final: the turn that follows still succeeds.
		{"reconnect then completed turn", emit(codexThread, codexTurn, codexReconnect, codexDone), 0, []string{codexWorking, codexReportDone}},
		{"stream ends without a final event", emit(codexThread, codexTurn, codexMessage) + "; exit 1", 1, []string{codexWorking, codexReportError}},
		{"stream ends after an error event only", emit(codexThread, codexTurn, codexReconnect), 1, []string{codexWorking, codexReportError}},
		{"exit zero without a final event", emit(codexThread, codexTurn), 1, []string{codexWorking, codexReportError}},
		{"a claude result is not a codex one", emit(resultOK), 1, []string{codexWorking, codexReportError}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := codexHarness(t, tc.script)

			code, _ := h.run()

			assertExit(t, code, tc.code)
			assertReports(t, h.out.String(), tc.want...)
		})
	}
}

func TestCodexRunSignalBeforeAFinalEventReportsAFailureAndNoCompletedTurn(t *testing.T) {
	h := codexHarness(t, `printf '%s\n' '`+codexThread+`'; exec sleep 30`)
	h.opts.ResultGrace = time.Minute
	sigs := make(chan os.Signal, 1)
	h.opts.Signals = sigs

	go func() {
		waitFor(t, "the start line", func() bool { return strings.Contains(h.out.String(), "[start] session t-1") })
		sigs <- syscall.SIGTERM
	}()
	code, _ := h.run()

	assertExit(t, code, 1)
	assertReports(t, h.out.String(), codexWorking, codexReportError)
}

func TestCodexRunPrintsABadLineOnceAndKeepsGoing(t *testing.T) {
	h := codexHarness(t, emit(codexThread, `{"type":"item.completed",`, codexMessage, codexDone))
	h.opts.Report = false

	code, _ := h.run()

	assertExit(t, code, 0)
	want := "[start] session t-1\n[raw] {\"type\":\"item.completed\",\nall done\n[result] completed\n"
	if got := h.out.String(); got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

// A line over the cap is reported truncated and the events after it still count.
func TestCodexConsumeKeepsReadingAfterAnOverCapLine(t *testing.T) {
	var out bytes.Buffer
	var results []resultEvent
	stream := strings.NewReader(strings.Repeat("x", maxLineBytes+1) + "\n" + codexDone + "\n")

	if err := consume(stream, &out, renderCodex, func(r resultEvent) { results = append(results, r) }); err != nil {
		t.Fatalf("consume error = %v", err)
	}

	if want := wantTruncatedRaw() + "[result] completed\n"; out.String() != want {
		t.Fatalf("output = %.120q, want %.120q", out.String(), want)
	}
	if len(results) != 1 || results[0].IsError {
		t.Fatalf("results = %+v, want one success", results)
	}
}

func TestRunRefusesAnUnknownAgent(t *testing.T) {
	h := newHarness(t, "echo ran")
	h.opts.Agent = "gemini"

	code := Run(context.Background(), h.opts)

	assertExit(t, code, 2)
	if got := h.out.String(); got != "[cenci] unknown agent \"gemini\"\n" {
		t.Fatalf("output = %q, want only the unknown-agent note", got)
	}
}
