package statushooks

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"unicode/utf8"
)

// Only exact marketplace handlers in these events are ours. In particular,
// recognizing a PreToolUse event does not confer ownership of Flow's guards.
var events = map[string]string{
	"claude": "SessionStart UserPromptSubmit Notification PreToolUse PermissionRequest PermissionDenied PostToolUse PostToolUseFailure Stop StopFailure PostModelSwitch SessionEnd",
	"codex":  "SessionStart UserPromptSubmit PermissionRequest PreToolUse PostToolUse Stop Interrupt SessionEnd",
}

type object = map[string]any

// signatures identifies both generations of the managed registration. This
// also lets an uncovered release restore the legacy command on rollback.
func signatures(client, event string) (legacy, retained object) {
	dir := "${CLAUDE_PLUGIN_ROOT}/hooks"
	timeout := json.Number("5")
	if client == "codex" {
		dir = "${PLUGIN_ROOT}/codex"
		if event == "Interrupt" || event == "SessionEnd" {
			timeout = "3"
		}
	}
	command := `"` + dir + `/notify.sh" 2>/dev/null || true`
	if client == "codex" && event == "Stop" {
		command += `; printf '{}\n'`
	}
	if event == "SessionStart" {
		bootstrap := `nohup "` + dir + `/bootstrap.sh" </dev/null >/dev/null 2>&1 &`
		command = bootstrap + " " + command
		retained = object{"type": "command", "command": bootstrap, "timeout": timeout}
	}
	legacy = object{"type": "command", "command": command, "timeout": timeout}
	if event == "PostModelSwitch" {
		retained = legacy // Independent Claude workflow receipt.
	}
	return legacy, retained
}

// Generate writes the release's Watch marketplace manifest to dst.
func Generate(client string, src io.Reader, dst io.Writer) error {
	return reviewed.generate(client, src, dst)
}

// GeneratePilot writes the manifest an approved release would ship, without
// the routine status hooks, for a pilot session. It approves no release, so
// Generate still keeps the hooks.
func GeneratePilot(client string, src io.Reader, dst io.Writer) error {
	return transform(client, true, src, dst)
}

func (r release) generate(client string, src io.Reader, dst io.Writer) error {
	return transform(client, r.covered(client), src, dst)
}

// transform reconciles one client's manifest. covered drops the routine
// status hooks and keeps only the retained registrations.
func transform(client string, covered bool, src io.Reader, dst io.Writer) error {
	if _, ok := events[client]; !ok {
		return errors.New("unknown Watch client")
	}
	const limit = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(src, limit+1))
	if err != nil {
		return err
	}
	if len(raw) > limit || !utf8.Valid(raw) || !json.Valid(raw) {
		return errors.New("expected a single JSON manifest of at most 1 MiB")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	value, err := readValue(d, 0)
	if err != nil {
		return err
	}
	root, _ := value.(object)
	hooks, ok := root["hooks"].(object)
	if !ok {
		return errors.New("missing or invalid hooks object")
	}
	changed := false
	for _, event := range strings.Fields(events[client]) {
		groups, ok := hooks[event].([]any)
		if _, exists := hooks[event]; exists && !ok {
			return fmt.Errorf("%s must be an array", event)
		}
		next, edited, err := reconcile(client, event, groups, covered)
		if err != nil {
			return err
		}
		if edited {
			changed = true
			if len(next) == 0 {
				delete(hooks, event)
			} else {
				hooks[event] = next
			}
		}
	}
	if client == "claude" {
		modules, ok := root["modules"].([]any)
		if _, exists := root["modules"]; exists && !ok {
			return errors.New("expected an array of Claude modules")
		}
		// The module is independent of the status publisher. Preserve other
		// modules and their order while ensuring one opt-in registration.
		const register = "./register.js"
		next, seen := modules[:0], false
		for _, module := range modules {
			path, _ := module.(string)
			if strings.TrimSpace(path) == "" {
				return errors.New("invalid Claude module")
			}
			if path == register {
				if seen {
					continue
				}
				seen = true
			}
			next = append(next, module)
		}
		if !seen {
			next = append(next, register)
		}
		changed = changed || len(next) != len(modules)
		root["modules"] = next
	}
	if !changed {
		// Codex approval covers the plugin's contents. Avoid formatting churn.
		_, err := dst.Write(raw)
		return err
	}
	// A recovered bundle must fit the same limit on repeat setup. Keep
	// unknown metadata compact to avoid amplifying deeply nested input.
	var out bytes.Buffer
	e := json.NewEncoder(&out)
	e.SetEscapeHTML(false)
	if err := e.Encode(root); err != nil {
		return err
	}
	if out.Len() > limit {
		return errors.New("output manifest would exceed 1 MiB")
	}
	_, err = out.WriteTo(dst)
	return err
}

func reconcile(client, event string, groups []any, covered bool) ([]any, bool, error) {
	legacy, retained := signatures(client, event)
	want := legacy
	if covered {
		want = retained
	}
	start := event == "SessionStart"
	seen, changed := false, false
	next := groups[:0]
	for _, original := range groups {
		group, _ := original.(object)
		handlers, ok := group["hooks"].([]any)
		if !ok {
			return nil, false, fmt.Errorf("%s group must contain a hooks array", event)
		}
		matcher, ok := group["matcher"].(string)
		if _, exists := group["matcher"]; exists && !ok {
			return nil, false, fmt.Errorf("invalid %s matcher", event)
		}
		owned := (!start && len(group) == 1) || (start && len(group) == 2 && matcher == "startup|resume|clear")
		kept := handlers[:0]
		for _, value := range handlers {
			handler, _ := value.(object)
			kind, _ := handler["type"].(string)
			command, _ := handler["command"].(string)
			command = strings.TrimSpace(command)
			if strings.TrimSpace(kind) == "" || (kind == "command" && command == "") {
				return nil, false, fmt.Errorf("invalid %s handler", event)
			}
			if command != legacy["command"] && command != retained["command"] {
				kept = append(kept, handler)
				continue
			}
			// A customized timeout or matcher does not prevent the same
			// publisher from running. Neither replace it nor add a second one.
			if !owned || (!reflect.DeepEqual(handler, legacy) && !reflect.DeepEqual(handler, retained)) {
				return nil, false, fmt.Errorf("ambiguous %s Watch registration", event)
			}
			if !seen && want != nil {
				kept = append(kept, want)
				changed = changed || !reflect.DeepEqual(handler, want)
			} else {
				changed = true
			}
			seen = true
		}
		if len(kept) != 0 || len(handlers) == 0 {
			group["hooks"] = kept
			next = append(next, group)
		}
	}
	if !seen && start {
		// Never apply a Watch migration to a different plugin or client.
		return nil, false, fmt.Errorf("missing %s Watch SessionStart registration", client)
	}
	if !seen && want != nil {
		next = append(next, object{"hooks": []any{want}})
		changed = true
	}
	return next, changed, nil
}

// readValue reads an already validated JSON value with exact keys and
// numbers. Reject duplicate keys instead of silently losing custom entries
// when an otherwise unrelated change requires re-encoding the manifest.
func readValue(d *json.Decoder, depth int) (any, error) {
	if depth > 32 {
		return nil, errors.New("excessive manifest nesting")
	}
	token, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch token {
	case json.Delim('{'):
		m := object{}
		for d.More() {
			k, err := d.Token()
			if err != nil {
				return nil, err
			}
			key := k.(string)
			if _, found := m[key]; found {
				return nil, errors.New("duplicate JSON key")
			}
			m[key], err = readValue(d, depth+1)
			if err != nil {
				return nil, err
			}
		}
		_, err := d.Token()
		return m, err
	case json.Delim('['):
		items := []any{}
		for d.More() {
			item, err := readValue(d, depth+1)
			if err != nil {
				return nil, err
			}
			items = append(items, item)
		}
		_, err := d.Token()
		return items, err
	default:
		return token, nil
	}
}
