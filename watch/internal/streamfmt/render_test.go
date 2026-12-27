package streamfmt

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// assistantTool builds an assistant event carrying one tool_use block.
func assistantTool(t *testing.T, name string, input map[string]any) string {
	t.Helper()
	block := map[string]any{"type": "tool_use", "id": "toolu_1", "name": name}
	if input != nil {
		block["input"] = input
	}
	return mustJSON(t, map[string]any{
		"type":    "assistant",
		"message": map[string]any{"role": "assistant", "content": []any{block}},
	})
}

// userToolResult builds a user event carrying one tool_result block.
func userToolResult(t *testing.T, isError any, content any) string {
	t.Helper()
	block := map[string]any{"type": "tool_result", "tool_use_id": "toolu_1", "content": content}
	if isError != nil {
		block["is_error"] = isError
	}
	return mustJSON(t, map[string]any{
		"type":    "user",
		"message": map[string]any{"role": "user", "content": []any{block}},
	})
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal fixture: %v", err)
	}
	return string(b)
}

func assertLines(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("lines = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("line %d = %q, want %q (all: %q)", i, got[i], want[i], got)
		}
	}
}

func TestRenderAssistantTextPrintsItsLinesWithoutPrefix(t *testing.T) {
	line := mustJSON(t, map[string]any{
		"type": "assistant",
		"message": map[string]any{"content": []any{
			map[string]any{"type": "text", "text": "first line\nsecond line\n"},
			map[string]any{"type": "text", "text": "another block"},
		}},
	})
	got, res := render(line)
	assertLines(t, got, "first line", "second line", "another block")
	if res != nil {
		t.Fatalf("assistant event reported a result: %+v", res)
	}
}

func TestRenderToolUseSummaryUsesTheMainFieldPerTool(t *testing.T) {
	cases := []struct {
		tool, field string
	}{
		{"Bash", "command"},
		{"Read", "file_path"},
		{"Write", "file_path"},
		{"Edit", "file_path"},
		{"NotebookEdit", "file_path"},
		{"Grep", "pattern"},
		{"Glob", "pattern"},
		{"Task", "description"},
		{"Agent", "description"},
		{"WebFetch", "url"},
		{"WebSearch", "query"},
		{"Skill", "skill"},
	}
	for _, tc := range cases {
		t.Run(tc.tool, func(t *testing.T) {
			// "a_first" sorts before every mapped field: the mapping must win
			// over the generic first-key rule.
			input := map[string]any{"a_first": "decoy", tc.field: "main value"}
			got, _ := render(assistantTool(t, tc.tool, input))
			assertLines(t, got, "[tool] "+tc.tool+": main value")
		})
	}
}

func TestRenderToolUseSummaryTruncatesTo120Runes(t *testing.T) {
	long := strings.Repeat("é", 300)
	got, _ := render(assistantTool(t, "Bash", map[string]any{"command": long}))
	assertLines(t, got, "[tool] Bash: "+strings.Repeat("é", 120))
}

func TestRenderToolUseSummaryKeepsMultilineCommandOnOneLine(t *testing.T) {
	got, _ := render(assistantTool(t, "Bash", map[string]any{"command": "echo a\necho b"}))
	assertLines(t, got, "[tool] Bash: echo a echo b")
}

func TestRenderToolUseUnmappedToolUsesFirstStringFieldInSortedKeyOrder(t *testing.T) {
	input := map[string]any{"zeta": "last", "count": 3, "beta": "second", "alpha": 1, "mid": "mid"}
	got, _ := render(assistantTool(t, "Custom", input))
	assertLines(t, got, "[tool] Custom: second")
}

func TestRenderToolUseWithoutStringFieldIsBareToolLine(t *testing.T) {
	cases := map[string]map[string]any{
		"no input":         nil,
		"empty input":      {},
		"only non-strings": {"n": 1, "flag": true, "obj": map[string]any{"k": "v"}},
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			got, _ := render(assistantTool(t, "Custom", input))
			assertLines(t, got, "[tool] Custom")
		})
	}
}

func TestRenderMappedToolMissingItsMainFieldFallsBackToTheGenericRule(t *testing.T) {
	got, _ := render(assistantTool(t, "NotebookEdit", map[string]any{"new_source": "x = 1", "cell": 2}))
	assertLines(t, got, "[tool] NotebookEdit: x = 1")

	got, _ = render(assistantTool(t, "Read", map[string]any{"limit": 10}))
	assertLines(t, got, "[tool] Read")
}

func TestRenderToolErrorStringContentPrintsFirstLine(t *testing.T) {
	got, _ := render(userToolResult(t, true, "boom: it failed\nstack line 2\nstack line 3"))
	assertLines(t, got, "[tool error] boom: it failed")
}

func TestRenderToolErrorArrayContentPrintsFirstLineOfTextBlocks(t *testing.T) {
	content := []any{
		map[string]any{"type": "text", "text": "array failure\nmore detail"},
		map[string]any{"type": "text", "text": "second block"},
	}
	got, _ := render(userToolResult(t, true, content))
	assertLines(t, got, "[tool error] array failure")
}

func TestRenderToolErrorTruncatesTo200Runes(t *testing.T) {
	got, _ := render(userToolResult(t, true, strings.Repeat("ü", 500)))
	assertLines(t, got, "[tool error] "+strings.Repeat("ü", 200))
}

func TestRenderToolResultWithoutErrorPrintsNothing(t *testing.T) {
	for name, isError := range map[string]any{"is_error false": false, "is_error absent": nil} {
		t.Run(name, func(t *testing.T) {
			got, res := render(userToolResult(t, isError, "lots of successful output"))
			assertLines(t, got)
			if res != nil {
				t.Fatalf("tool_result reported a result: %+v", res)
			}
		})
	}
}

func TestRenderInitPrintsSessionAndModel(t *testing.T) {
	line := `{"type":"system","subtype":"init","session_id":"sess-42","model":"claude-opus-4","tools":["Bash"]}`
	got, _ := render(line)
	assertLines(t, got, "[start] session sess-42, model claude-opus-4")
}

func TestRenderOtherSystemSubtypesPrintNothing(t *testing.T) {
	got, _ := render(`{"type":"system","subtype":"hook_started","hook_id":"h"}`)
	assertLines(t, got)
}

func TestRenderResultWithAllFields(t *testing.T) {
	line := `{"type":"result","subtype":"success","is_error":false,"num_turns":7,"duration_ms":83400,"total_cost_usd":0.0456,"result":"done"}`
	got, res := render(line)
	assertLines(t, got, "[result] success, 7 turns, 1m23s, $0.05")
	if res == nil || res.IsError {
		t.Fatalf("result = %+v, want a non-error result", res)
	}
}

func TestRenderResultWithNoOptionalFields(t *testing.T) {
	got, res := render(`{"type":"result","subtype":"success"}`)
	assertLines(t, got, "[result] success")
	if res == nil || res.IsError {
		t.Fatalf("result = %+v, want a non-error result", res)
	}
}

func TestRenderResultAppendsOnlyThePresentFields(t *testing.T) {
	got, _ := render(`{"type":"result","subtype":"success","duration_ms":1500}`)
	assertLines(t, got, "[result] success, 2s")

	got, _ = render(`{"type":"result","subtype":"success","total_cost_usd":1.005,"num_turns":2}`)
	assertLines(t, got, "[result] success, 2 turns, $1.00")
}

func TestRenderResultDurationRoundsToSeconds(t *testing.T) {
	got, _ := render(`{"type":"result","subtype":"success","duration_ms":1499}`)
	assertLines(t, got, "[result] success, 1s")
}

func TestRenderErrorResultAddsMarkerAndErrorLine(t *testing.T) {
	line := `{"type":"result","subtype":"error_during_execution","is_error":true,"num_turns":3,"result":"it broke\nsecond line"}`
	got, res := render(line)
	assertLines(t, got,
		"[result] error_during_execution (error), 3 turns",
		"[error] it broke",
	)
	if res == nil || !res.IsError {
		t.Fatalf("result = %+v, want an error result", res)
	}
}

func TestRenderErrorResultErrorLineTruncatesTo200Runes(t *testing.T) {
	line := mustJSON(t, map[string]any{
		"type": "result", "subtype": "error_max_turns", "is_error": true,
		"result": strings.Repeat("x", 400),
	})
	got, _ := render(line)
	assertLines(t, got,
		"[result] error_max_turns (error)",
		"[error] "+strings.Repeat("x", 200),
	)
}

func TestRenderErrorResultWithoutResultTextHasNoSecondLine(t *testing.T) {
	got, _ := render(`{"type":"result","subtype":"error_max_turns","is_error":true,"result":""}`)
	assertLines(t, got, "[result] error_max_turns (error)")
}

func TestRenderSuccessResultNeverPrintsTheResultText(t *testing.T) {
	got, _ := render(`{"type":"result","subtype":"success","is_error":false,"result":"final answer"}`)
	assertLines(t, got, "[result] success")
}

func TestRenderRecognizedEventsWithNothingToShowAreNotRaw(t *testing.T) {
	cases := map[string]string{
		"thinking only": `{"type":"assistant","message":{"content":[{"type":"thinking","thinking":"hmm"}]}}`,
		"empty content": `{"type":"assistant","message":{"content":[]}}`,
		"user string":   `{"type":"user","message":{"role":"user","content":"a prompt"}}`,
	}
	for name, line := range cases {
		t.Run(name, func(t *testing.T) {
			got, _ := render(line)
			assertLines(t, got)
		})
	}
}

func TestRenderUnparseableOrUnrecognizedLinesAreRawExactlyOnce(t *testing.T) {
	cases := map[string]string{
		"plain text":          "Starting container claude-cenci-x",
		"truncated json":      `{"type":"assistant","message":`,
		"json array":          `[1,2,3]`,
		"json null":           `null`,
		"json string":         `"hello"`,
		"json number":         `42`,
		"unknown type":        `{"type":"rate_limit_event","x":1}`,
		"missing type":        `{"subtype":"init"}`,
		"non-string type":     `{"type":7}`,
		"assistant no msg":    `{"type":"assistant"}`,
		"assistant content":   `{"type":"assistant","message":{"content":"text"}}`,
		"text block no text":  `{"type":"assistant","message":{"content":[{"type":"text"}]}}`,
		"tool_use no name":    `{"type":"assistant","message":{"content":[{"type":"tool_use","input":{}}]}}`,
		"tool_use bad input":  `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","input":"ls"}]}}`,
		"user no message":     `{"type":"user"}`,
		"user bad is_error":   `{"type":"user","message":{"content":[{"type":"tool_result","is_error":"yes"}]}}`,
		"user bad content":    `{"type":"user","message":{"content":[{"type":"tool_result","is_error":true,"content":7}]}}`,
		"result bad is_error": `{"type":"result","subtype":"success","is_error":"no"}`,
		"result bad turns":    `{"type":"result","subtype":"success","num_turns":"many"}`,
		"system bad subtype":  `{"type":"system","subtype":3}`,
	}
	for name, line := range cases {
		t.Run(name, func(t *testing.T) {
			got, res := render(line)
			assertLines(t, got, "[raw] "+line)
			if res != nil {
				t.Fatalf("raw line reported a result: %+v", res)
			}
		})
	}
}

func TestRenderWrongShapeRecognizedLineIsNeverPartiallyRendered(t *testing.T) {
	// The first block renders fine; the second has the wrong shape, so the
	// whole line is one [raw] line and nothing else.
	line := `{"type":"assistant","message":{"content":[{"type":"text","text":"ok"},{"type":"tool_use"}]}}`
	got, _ := render(line)
	assertLines(t, got, "[raw] "+line)
}

func TestRenderBlankLinesPrintNothing(t *testing.T) {
	for _, line := range []string{"", " ", "\t  ", "\r"} {
		got, _ := render(line)
		assertLines(t, got)
	}
}

func TestRenderRawLineIsCappedAt2000BytesWithSuffix(t *testing.T) {
	got, _ := render(strings.Repeat("a", 5000))
	assertLines(t, got, "[raw] "+strings.Repeat("a", 2000)+" [truncated]")

	exact := strings.Repeat("b", 2000)
	got, _ = render(exact)
	assertLines(t, got, "[raw] "+exact)
}

func TestRenderRawCapNeverSplitsARune(t *testing.T) {
	got, _ := render(strings.Repeat("é", 1500)) // 3000 bytes of 2-byte runes
	if len(got) != 1 || !strings.HasSuffix(got[0], " [truncated]") {
		t.Fatalf("got %q", got)
	}
	body := strings.TrimSuffix(strings.TrimPrefix(got[0], "[raw] "), " [truncated]")
	if len(body) > 2000 || strings.ToValidUTF8(body, "") != body {
		t.Fatalf("capped body is %d bytes and may hold a split rune", len(body))
	}
}

func TestRenderRemovesControlCharactersFromEveryRenderedLine(t *testing.T) {
	const esc = "\x1b"
	dirty := "a" + esc + "[31mred" + esc + "]0;title\x07" + "\x00\x01\x08\x7f" + "b\tc" + "\u0085\u009b" + "d"
	wantClean := "a[31mred]0;titleb\tcd"

	cases := map[string]struct {
		line string
		want string
	}{
		"assistant text": {
			mustJSON(t, map[string]any{"type": "assistant", "message": map[string]any{"content": []any{map[string]any{"type": "text", "text": dirty}}}}),
			wantClean,
		},
		"tool summary": {
			assistantTool(t, "Bash", map[string]any{"command": dirty}),
			"[tool] Bash: " + wantClean,
		},
		"tool name": {
			assistantTool(t, "Ba"+esc+"sh", map[string]any{"command": "ls"}),
			"[tool] Bash: ls",
		},
		"tool error": {
			userToolResult(t, true, dirty),
			"[tool error] " + wantClean,
		},
		"init": {
			mustJSON(t, map[string]any{"type": "system", "subtype": "init", "session_id": "s" + esc + "1", "model": "m\u009b2"}),
			"[start] session s1, model m2",
		},
		"result subtype": {
			mustJSON(t, map[string]any{"type": "result", "subtype": "su" + esc + "ccess"}),
			"[result] success",
		},
		"raw": {
			"plain " + esc + "[2Jtext\x07",
			"[raw] plain [2Jtext",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, _ := render(tc.line)
			assertLines(t, got, tc.want)
			for _, l := range got {
				for _, r := range l {
					if r != '\t' && (r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f)) {
						t.Fatalf("control rune %U survived in %q", r, l)
					}
				}
			}
		})
	}
}

func TestRenderRawEightBitCSIByteCannotSurvive(t *testing.T) {
	// 0x9b is the C1 CSI introducer as a raw byte: invalid UTF-8, so it must
	// be replaced rather than passed through to the terminal.
	got, _ := render("before\x9b31mafter")
	assertLines(t, got, "[raw] before�31mafter")
}

func TestRenderRawInvalidUTF8IsReplaced(t *testing.T) {
	got, _ := render("bad \xff\xfe bytes")
	assertLines(t, got, "[raw] bad � bytes")
}

func TestConsumeRendersEveryLineAndReportsResultsInOrder(t *testing.T) {
	stream := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"s","model":"m"}`,
		"",
		"not json",
		`{"type":"result","subtype":"success","is_error":false}`,
		`{"type":"result","subtype":"error_max_turns","is_error":true}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	var results []resultEvent
	if err := consume(strings.NewReader(stream), &out, render, func(r resultEvent) { results = append(results, r) }); err != nil {
		t.Fatalf("consume error = %v", err)
	}

	want := "[start] session s, model m\n[raw] not json\n[result] success\n[result] error_max_turns (error)\n"
	if out.String() != want {
		t.Fatalf("output = %q, want %q", out.String(), want)
	}
	if len(results) != 2 || results[0].IsError || !results[1].IsError {
		t.Fatalf("results = %+v, want [ok, error]", results)
	}
}

func TestConsumeRendersAFinalLineWithoutTrailingNewline(t *testing.T) {
	var out bytes.Buffer
	if err := consume(strings.NewReader("first\n"+`{"type":"result","subtype":"success"}`), &out, render, func(resultEvent) {}); err != nil {
		t.Fatalf("consume error = %v", err)
	}
	if got, want := out.String(), "[raw] first\n[result] success\n"; got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

func TestConsumeHandlesLinesLongerThan64KiBAndKeepsReading(t *testing.T) {
	bigText := strings.Repeat("x", 200*1024)
	big := mustJSON(t, map[string]any{
		"type":    "assistant",
		"message": map[string]any{"content": []any{map[string]any{"type": "text", "text": bigText}}},
	})
	if len(big) <= 64*1024 {
		t.Fatalf("fixture line is %d bytes, want over 64 KiB", len(big))
	}
	stream := big + "\n" + `{"type":"result","subtype":"success"}` + "\n"

	var out bytes.Buffer
	var results int
	if err := consume(strings.NewReader(stream), &out, render, func(resultEvent) { results++ }); err != nil {
		t.Fatalf("consume error = %v", err)
	}

	want := bigText + "\n[result] success\n"
	if out.String() != want {
		t.Fatalf("output length %d, want %d (the long line or the line after it was lost)", out.Len(), len(want))
	}
	if results != 1 {
		t.Fatalf("results = %d, want 1", results)
	}
}

// fillReader serves n bytes of b without ever holding them, so a test can stream
// far more than the per-line cap through consume cheaply.
type fillReader struct {
	b byte
	n int64
}

func (f *fillReader) Read(p []byte) (int, error) {
	if f.n <= 0 {
		return 0, io.EOF
	}
	n := int(min(int64(len(p)), f.n))
	for i := range n {
		p[i] = f.b
	}
	f.n -= int64(n)
	return n, nil
}

// signalWriter records what consume writes and closes seen the first time a
// truncated [raw] line has been written completely.
type signalWriter struct {
	buf  bytes.Buffer
	seen chan struct{}
	done bool
}

func (s *signalWriter) Write(p []byte) (int, error) {
	n, _ := s.buf.Write(p)
	if !s.done && bytes.Contains(s.buf.Bytes(), []byte(rawTruncatedSuffix+"\n")) {
		s.done = true
		close(s.seen)
	}
	return n, nil
}

const (
	initLine   = `{"type":"system","subtype":"init","session_id":"s","model":"m"}`
	resultLine = `{"type":"result","subtype":"success","is_error":false}`
)

// wantTruncatedRaw is the single line printed for an over-cap line of x bytes.
func wantTruncatedRaw() string {
	return "[raw] " + strings.Repeat("x", rawMaxBytes) + rawTruncatedSuffix + "\n"
}

// An over-cap line is reported as soon as the cap is exceeded, not when it ends:
// the formatter never holds more than maxLineBytes of a line, so a writer that
// never sends a newline cannot exhaust its memory. The rest of the line, up to
// its newline, is discarded and the lines around it still render.
func TestConsumeReportsAnOverCapLineBeforeItEndsAndDiscardsTheRest(t *testing.T) {
	pr, pw := io.Pipe()
	t.Cleanup(func() { _ = pr.Close() })
	out := &signalWriter{seen: make(chan struct{})}
	reportedEarly := make(chan bool, 1)
	go func() {
		defer func() { _ = pw.Close() }()
		_, _ = io.WriteString(pw, initLine+"\n")
		// Past the cap by more than one bufio buffer (4 KiB): the cap is
		// noticed when a buffer-sized chunk crosses it.
		_, _ = io.Copy(pw, &fillReader{b: 'x', n: maxLineBytes + 16*1024})
		// The line has not ended: it must already have been reported.
		select {
		case <-out.seen:
			reportedEarly <- true
		case <-time.After(3 * time.Second):
			reportedEarly <- false
		}
		_, _ = io.Copy(pw, &fillReader{b: 'y', n: 2 * maxLineBytes})
		_, _ = io.WriteString(pw, "\n"+resultLine+"\n")
	}()

	var results int
	err := consume(pr, out, render, func(resultEvent) { results++ })

	if err != nil {
		t.Fatalf("consume error = %v, want nil at EOF", err)
	}
	if !<-reportedEarly {
		t.Fatalf("the over-cap line was not reported before its newline arrived: it is being held whole")
	}
	want := "[start] session s, model m\n" + wantTruncatedRaw() + "[result] success\n"
	if got := out.buf.String(); got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
	if results != 1 {
		t.Fatalf("results = %d, want 1 (the result after the over-cap line)", results)
	}
}

func TestConsumeReportsAnOverCapLineAtEOFWithoutANewlineOnce(t *testing.T) {
	stream := io.MultiReader(
		strings.NewReader(initLine+"\n"),
		&fillReader{b: 'x', n: 3*maxLineBytes + 17},
	)
	var out bytes.Buffer

	err := consume(stream, &out, render, func(resultEvent) { t.Errorf("an over-cap line reported a result") })

	if err != nil {
		t.Fatalf("consume error = %v, want nil at EOF", err)
	}
	if want := "[start] session s, model m\n" + wantTruncatedRaw(); out.String() != want {
		t.Fatalf("output = %q, want %q", out.String(), want)
	}
}

// A line of exactly maxLineBytes renders as it always did; one byte more is
// reported as a truncated [raw] line and never parsed, even though its prefix
// is a well-formed start of an assistant event.
func TestConsumeCapBoundaryIsExactlyMaxLineBytes(t *testing.T) {
	const head = `{"type":"assistant","message":{"content":[{"type":"text","text":"`
	const tail = `"}]}}`
	padFor := func(total int) string { return strings.Repeat("a", total-len(head)-len(tail)) }

	t.Run("at the cap", func(t *testing.T) {
		pad := padFor(maxLineBytes)
		var out bytes.Buffer
		err := consume(strings.NewReader(head+pad+tail+"\n"), &out, render, func(resultEvent) {})
		if err != nil {
			t.Fatalf("consume error = %v", err)
		}
		if out.String() != pad+"\n" {
			t.Fatalf("a line of exactly %d bytes was not rendered whole (output %d bytes)", maxLineBytes, out.Len())
		}
	})
	t.Run("one byte over the cap", func(t *testing.T) {
		pad := padFor(maxLineBytes + 1)
		var out bytes.Buffer
		err := consume(strings.NewReader(head+pad+tail+"\n"), &out, render, func(resultEvent) {})
		if err != nil {
			t.Fatalf("consume error = %v", err)
		}
		want := "[raw] " + head + pad[:rawMaxBytes-len(head)] + rawTruncatedSuffix + "\n"
		if out.String() != want {
			t.Fatalf("output = %.120q..., want the one truncated [raw] line %.120q...", out.String(), want)
		}
	})
}

func TestConsumeStopsOnReadErrorAndReturnsIt(t *testing.T) {
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	var out bytes.Buffer
	go func() {
		done <- consume(pr, &out, render, func(resultEvent) {})
	}()
	_, _ = fmt.Fprint(pw, "earlier line\npartial line with no newline")
	_ = pw.CloseWithError(io.ErrClosedPipe)
	err := <-done
	if !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("consume error = %v, want the read error %v", err, io.ErrClosedPipe)
	}
	if got, want := out.String(), "[raw] earlier line\n[raw] partial line with no newline\n"; got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

func TestConsumeReturnsNilAtEOF(t *testing.T) {
	var out bytes.Buffer
	if err := consume(strings.NewReader("one\ntwo"), &out, render, func(resultEvent) {}); err != nil {
		t.Fatalf("consume error = %v, want nil at EOF", err)
	}
	if got, want := out.String(), "[raw] one\n[raw] two\n"; got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

// drain closes the read end on purpose once the child is gone; that is the end
// of the stream, not a failure.
func TestConsumeReturnsNilWhenTheReadEndWasClosedOnPurpose(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	t.Cleanup(func() { _ = pw.Close() })
	_ = pr.Close()

	var out bytes.Buffer
	if err := consume(pr, &out, render, func(resultEvent) {}); err != nil {
		t.Fatalf("consume error = %v, want nil for a read end closed on purpose (%v)", err, os.ErrClosed)
	}
}
