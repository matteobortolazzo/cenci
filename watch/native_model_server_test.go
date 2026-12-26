package main_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// The scripted model stands in for both vendor APIs on loopback: Anthropic
// Messages and OpenAI Responses, both streamed. Each launch has its own base URL
// path, which selects its script and counts its requests, so no state is shared
// between checks.

type modelScript string

const (
	scriptText       modelScript = "text"
	scriptFailure    modelScript = "failure"
	scriptBackground modelScript = "background"
	scriptChild      modelScript = "child"
	scriptChoice     modelScript = "choice"
)

// choiceQuestion is what the client shows while it waits for a choice.
const choiceQuestion = "Which option"

// latch is a one-way signal that may be raised more than once.
type latch struct {
	context.Context
	raise context.CancelFunc
}

func newLatch() *latch {
	ctx, raise := context.WithCancel(context.Background())
	return &latch{ctx, raise}
}

func (l *latch) raised() bool { return l.Err() != nil }

// modelRun is one launch's script and what its client asked of the model.
type modelRun struct {
	script modelScript
	// hold keeps the first response open, after some text, until release.
	hold bool
	// command is the background command the client is told to run.
	command string
	// prompt and child mark the launch's own prompt and its subagent's.
	prompt, child string

	release, childRelease  *latch
	streamed, childStarted *latch
	// aborted and childAborted say the client gave up on a held response.
	aborted, childAborted *latch

	mu    sync.Mutex
	state modelState
}

// modelState is what a launch's requests have shown so far.
type modelState struct {
	requests int    // the client's own turn requests: no titles, no subagent
	replies  int    // text replies to tool results, written in full
	model    string // what the turn requests named
	// asynchronous says the question does not hold the turn.
	asynchronous bool
	lastByte     time.Time
	problem      string // a setup error, such as a tool the client did not offer
	seen         []string
}

func (r *modelRun) now() modelState {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state
}

func (r *modelRun) update(change func(*modelState)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	change(&r.state)
}

func (r *modelRun) fail(problem string) {
	r.update(func(s *modelState) { s.problem = problem })
}

type nativeModel struct {
	server *httptest.Server
	closed chan struct{}

	mu   sync.Mutex
	runs map[string]*modelRun
}

func newNativeModel(t *testing.T) *nativeModel {
	t.Helper()
	m := &nativeModel{closed: make(chan struct{}), runs: make(map[string]*modelRun)}
	m.server = httptest.NewServer(http.HandlerFunc(m.serve))
	t.Cleanup(func() {
		close(m.closed)
		m.server.Close()
	})
	return m
}

// add registers the script of one launch and returns its base URL.
func (m *nativeModel) add(name string, script modelScript, hold bool) (*modelRun, string) {
	r := &modelRun{
		script: script, hold: hold, prompt: "cenci-parent-" + name, child: "cenci-child-" + name,
		release: newLatch(), childRelease: newLatch(), streamed: newLatch(), childStarted: newLatch(),
		aborted: newLatch(), childAborted: newLatch(),
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.runs[name] = r
	return r, m.server.URL + "/" + name
}

func (m *nativeModel) serve(w http.ResponseWriter, req *http.Request) {
	name, path, _ := strings.Cut(strings.TrimPrefix(req.URL.Path, "/"), "/")
	m.mu.Lock()
	run := m.runs[name]
	m.mu.Unlock()
	body, err := io.ReadAll(io.LimitReader(req.Body, 16<<20))
	if run == nil || err != nil {
		http.NotFound(w, req)
		return
	}
	switch {
	case req.Method == http.MethodPost && path == "v1/messages":
		m.anthropic(w, req, run, body)
	case req.Method == http.MethodPost && path == "v1/responses":
		m.openai(w, req, run, body)
	default:
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[],"models":[],"input_tokens":10}`)
	}
}

// requestKind is what one model request is for.
type requestKind int

const (
	requestTitle requestKind = iota // title generation and other side requests
	requestChild                    // a subagent's own turn
	requestFirst                    // the turn's first request
	requestAfter                    // a follow-up, carrying a tool result
)

func (r *modelRun) classify(model string, title bool, userText string, hasResult bool) requestKind {
	kind := requestFirst
	switch {
	case title:
		kind = requestTitle
	case strings.Contains(userText, r.child) && !strings.Contains(userText, r.prompt):
		kind = requestChild
	case hasResult:
		kind = requestAfter
	}
	r.update(func(s *modelState) {
		if kind == requestFirst || kind == requestAfter {
			s.requests++
			// The turn's opening model: a client may fall back after an error.
			if s.model == "" {
				s.model = model
			}
		}
		s.seen = append(s.seen, [...]string{"title", "child", "first", "follow-up"}[kind]+" "+model)
	})
	return kind
}

// intercept handles what both protocols do before streaming. It answers a
// scripted failure with refusal and returns true. It also holds the parent's
// reply to its spawn call until the subagent has asked the model: a batch client
// otherwise may exit before the subagent starts.
func (m *nativeModel) intercept(w http.ResponseWriter, req *http.Request, run *modelRun, kind requestKind, refusal string) bool {
	if kind == requestFirst && run.script == scriptFailure {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, refusal)
		run.done(kind, false)
		return true
	}
	if kind == requestAfter && run.script == scriptChild {
		select {
		case <-run.childStarted.Done():
		case <-req.Context().Done():
		case <-m.closed:
		}
	}
	return false
}

// stream writes server-sent events, flushing each one.
type stream struct {
	w      http.ResponseWriter
	req    *http.Request
	closed chan struct{}
}

func (m *nativeModel) stream(w http.ResponseWriter, req *http.Request) stream {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	return stream{w: w, req: req, closed: m.closed}
}

func (s stream) send(kind string, event map[string]any) {
	event["type"] = kind
	// A write fails only once the client is gone, which the gates report.
	_, _ = fmt.Fprintf(s.w, "event: %s\ndata: %s\n\n", kind, jsonText(event))
	_ = http.NewResponseController(s.w).Flush()
}

// wait holds the response while this kind of request has a gate, and reports
// whether the client is still there to read the rest.
func (s stream) wait(r *modelRun, kind requestKind) bool {
	var started, release, aborted *latch
	switch {
	case kind == requestChild:
		started, release, aborted = r.childStarted, r.childRelease, r.childAborted
	case kind == requestFirst && r.hold:
		started, release, aborted = r.streamed, r.release, r.aborted
	default:
		return true
	}
	started.raise()
	select {
	case <-release.Done():
		return true
	case <-s.req.Context().Done():
		aborted.raise()
	case <-s.closed:
	}
	return false
}

// jsonText encodes a value this package built, which cannot fail.
func jsonText(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(data)
}

// text is the reply's text in two parts: what streams before a hold, and the
// rest. The first part ends a line, so a client that renders by line shows it.
func (r *modelRun) text(kind requestKind) (string, string) {
	switch kind {
	case requestTitle:
		return `{"title":"native test"}`, ""
	case requestChild:
		return "child working\n\n", "child finished"
	default:
		return "scripted-reply\n\n", "turn finished"
	}
}

// done records the end of a reply that is not held open any more.
func (r *modelRun) done(kind requestKind, tool bool) {
	if kind != requestFirst && kind != requestAfter {
		return
	}
	r.update(func(s *modelState) {
		s.lastByte = time.Now()
		if kind == requestAfter && !tool {
			s.replies++
		}
	})
}

type anthropicRequest struct {
	Model    string
	Messages []struct {
		Role    string
		Content json.RawMessage
	}
	Tools        []struct{ Name string }
	OutputConfig struct{ Format json.RawMessage } `json:"output_config"`
}

func (m *nativeModel) anthropic(w http.ResponseWriter, req *http.Request, run *modelRun, body []byte) {
	var in anthropicRequest
	if err := json.Unmarshal(body, &in); err != nil {
		run.fail("unreadable Messages request: " + err.Error())
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	var userText strings.Builder
	hasResult := false
	for _, message := range in.Messages {
		var blocks []struct{ Type, Text string }
		if json.Unmarshal(message.Content, &blocks) != nil {
			// The short form: the content is one string.
			var text string
			if json.Unmarshal(message.Content, &text) == nil && message.Role == "user" {
				userText.WriteString(text)
			}
			continue
		}
		for _, b := range blocks {
			hasResult = hasResult || b.Type == "tool_result"
			if message.Role == "user" && b.Type == "text" {
				userText.WriteString(b.Text)
			}
		}
	}
	kind := run.classify(in.Model, len(in.Tools) == 0 || len(in.OutputConfig.Format) != 0, userText.String(), hasResult)
	if m.intercept(w, req, run, kind, `{"type":"error","error":{"type":"invalid_request_error","message":"scripted failure"}}`) {
		return
	}
	offered := func(names ...string) string {
		for _, name := range names {
			for _, tool := range in.Tools {
				if tool.Name == name {
					return name
				}
			}
		}
		run.fail(fmt.Sprintf("the client offers none of the tools %v", names))
		return names[0]
	}
	// The tool call that opens a scripted turn, if it opens with one.
	var tool string
	var input map[string]any
	if kind == requestFirst {
		switch run.script {
		case scriptBackground:
			tool, input = offered("Bash"), map[string]any{
				"command": run.command, "description": "wait", "run_in_background": true}
		case scriptChild:
			tool, input = offered("Agent", "Task"), map[string]any{
				"description": "child work", "prompt": run.child, "subagent_type": "general-purpose"}
		case scriptChoice:
			tool, input = offered("AskUserQuestion"), map[string]any{"questions": []any{map[string]any{
				"question": choiceQuestion + "?", "header": "Pick", "multiSelect": false, "options": options()}}}
		}
	}

	s := m.stream(w, req)
	s.send("message_start", map[string]any{"message": map[string]any{
		"id": "msg_1", "type": "message", "role": "assistant", "model": in.Model, "content": []any{},
		"stop_reason": nil, "stop_sequence": nil, "usage": map[string]any{"input_tokens": 1, "output_tokens": 1}}})
	stop := "end_turn"
	if tool != "" {
		stop = "tool_use"
		s.send("content_block_start", map[string]any{"index": 0, "content_block": map[string]any{
			"type": "tool_use", "id": "toolu_cenci", "name": tool, "input": map[string]any{}}})
		s.send("content_block_delta", map[string]any{"index": 0, "delta": map[string]any{
			"type": "input_json_delta", "partial_json": jsonText(input)}})
	} else {
		first, rest := run.text(kind)
		delta := func(text string) {
			s.send("content_block_delta", map[string]any{"index": 0, "delta": map[string]any{"type": "text_delta", "text": text}})
		}
		s.send("content_block_start", map[string]any{"index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
		delta(first)
		if !s.wait(run, kind) {
			return
		}
		delta(rest)
	}
	s.send("content_block_stop", map[string]any{"index": 0})
	s.send("message_delta", map[string]any{"delta": map[string]any{"stop_reason": stop, "stop_sequence": nil},
		"usage": map[string]any{"output_tokens": 5}})
	s.send("message_stop", map[string]any{})
	run.done(kind, tool != "")
}

func options() []any {
	return []any{map[string]any{"label": "A", "description": "the first"}, map[string]any{"label": "B", "description": "the second"}}
}

type responsesTool struct {
	Type, Name string
	Tools      []struct{ Name string }
}

func (m *nativeModel) openai(w http.ResponseWriter, req *http.Request, run *modelRun, body []byte) {
	var in struct {
		Model string
		Input []json.RawMessage
		Tools []responsesTool
		Text  struct{ Format struct{ Type string } }
	}
	if err := json.Unmarshal(body, &in); err != nil {
		run.fail("unreadable Responses request: " + err.Error())
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	var userText strings.Builder
	hasResult := false
	tools := in.Tools
	for _, raw := range in.Input {
		var item struct {
			Type, Role string
			Tools      []responsesTool
		}
		if json.Unmarshal(raw, &item) != nil {
			continue
		}
		switch {
		case item.Type == "additional_tools":
			// Some models get their tools as an input item instead.
			tools = append(tools, item.Tools...)
		case strings.HasSuffix(item.Type, "_call_output"):
			hasResult = true
		case !strings.HasSuffix(item.Type, "_call") && item.Role != "assistant":
			// A subagent's task arrives as a message of a type that varies.
			userText.Write(raw)
		}
	}
	kind := run.classify(in.Model, len(tools) == 0 || in.Text.Format.Type == "json_schema", userText.String(), hasResult)
	if m.intercept(w, req, run, kind, `{"error":{"type":"invalid_request_error","message":"scripted failure"}}`) {
		return
	}
	var item map[string]any
	if kind == requestFirst {
		item = run.codexCall(tools)
	}

	s := m.stream(w, req)
	response := map[string]any{"id": "resp_1", "object": "response", "status": "in_progress", "output": []any{}}
	s.send("response.created", map[string]any{"response": response})
	tool := item != nil
	if tool {
		s.send("response.output_item.added", map[string]any{"output_index": 0, "item": item})
	} else {
		first, rest := run.text(kind)
		part := map[string]any{"type": "output_text", "text": "", "annotations": []any{}}
		item = map[string]any{"type": "message", "id": "m1", "role": "assistant", "status": "in_progress", "content": []any{}}
		at := func(extra map[string]any) map[string]any {
			extra["output_index"], extra["content_index"], extra["item_id"] = 0, 0, "m1"
			return extra
		}
		s.send("response.output_item.added", map[string]any{"output_index": 0, "item": item})
		s.send("response.content_part.added", at(map[string]any{"part": part}))
		s.send("response.output_text.delta", at(map[string]any{"delta": first}))
		if !s.wait(run, kind) {
			return
		}
		s.send("response.output_text.delta", at(map[string]any{"delta": rest}))
		part = map[string]any{"type": "output_text", "text": first + rest, "annotations": []any{}}
		s.send("response.output_text.done", at(map[string]any{"text": first + rest}))
		s.send("response.content_part.done", at(map[string]any{"part": part}))
		item = map[string]any{"type": "message", "id": "m1", "role": "assistant", "status": "completed", "content": []any{part}}
	}
	s.send("response.output_item.done", map[string]any{"output_index": 0, "item": item})
	response["status"], response["output"] = "completed", []any{item}
	response["usage"] = map[string]any{"input_tokens": 1, "output_tokens": 1, "total_tokens": 2,
		"input_tokens_details": map[string]any{"cached_tokens": 0}, "output_tokens_details": map[string]any{"reasoning_tokens": 0}}
	s.send("response.completed", map[string]any{"response": response})
	run.done(kind, tool)
}

// codexCall is the tool call that opens a scripted turn, or nil for a text.
func (r *modelRun) codexCall(tools []responsesTool) map[string]any {
	// find returns the namespace that offers name, "" for a top-level tool.
	find := func(name string) (string, bool) {
		for _, tool := range tools {
			if tool.Name == name {
				return "", true
			}
			for _, sub := range tool.Tools {
				if tool.Type == "namespace" && sub.Name == name {
					return tool.Name, true
				}
			}
		}
		return "", false
	}
	call := func(name string, input map[string]any) map[string]any {
		namespace, ok := find(name)
		if !ok {
			r.fail("the client does not offer the tool " + name)
		}
		item := map[string]any{"type": "function_call", "id": "f1", "call_id": "call_cenci", "name": name, "arguments": jsonText(input)}
		if namespace != "" {
			item["namespace"] = namespace
		}
		return item
	}
	switch r.script {
	case scriptBackground:
		// A short yield returns to the model while the command keeps running.
		input := map[string]any{"cmd": r.command, "yield_time_ms": 500}
		namespace, code := find("exec")
		if !code {
			return call("exec_command", input)
		}
		item := map[string]any{"type": "custom_tool_call", "id": "c1", "call_id": "call_cenci", "name": "exec",
			"input": "text(await tools.exec_command(" + jsonText(input) + "))"}
		if namespace != "" {
			item["namespace"] = namespace
		}
		return item
	case scriptChild:
		if namespace, _ := find("spawn_agent"); namespace == "collaboration" {
			// Without the parent's history, the subagent's requests are its own.
			return call("spawn_agent", map[string]any{"message": r.child, "task_name": "child", "fork_turns": "none"})
		}
		return call("spawn_agent", map[string]any{"message": r.child, "task_name": "child", "agent_type": "default"})
	case scriptChoice:
		if _, async := find("request_user_input_async"); async {
			r.update(func(s *modelState) { s.asynchronous = true })
			return call("request_user_input_async", map[string]any{"questions": []any{map[string]any{
				"title": choiceQuestion + "?", "options": []any{"A", "B"}}}})
		}
		return call("request_user_input", map[string]any{"questions": []any{map[string]any{
			"id": "q", "header": "Pick", "question": choiceQuestion + "?", "options": options()}}})
	}
	return nil
}
