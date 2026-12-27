package statushooks

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func marketplace(t *testing.T, client string) []byte {
	t.Helper()
	dir := map[string]string{"claude": "hooks", "codex": "codex"}[client]
	b, err := os.ReadFile(filepath.Join("../../plugin", dir, "hooks.json"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func decode(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if err := d.Decode(&m); err != nil {
		t.Fatal(err)
	}
	return m
}

func encode(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func render(t *testing.T, r release, client string, input []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := r.generate(client, bytes.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func pilot(t *testing.T, client string, input []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := GeneratePilot(client, bytes.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// Pilot mode removes only Watch's routine handlers. A custom hook that shares
// a group or only an event with one of them survives unchanged.
func TestPilotMarketplaceKeepsCustomHooks(t *testing.T) {
	for _, client := range []string{"claude", "codex"} {
		t.Run(client, func(t *testing.T) {
			input := decode(t, marketplace(t, client))
			hooks := input["hooks"].(map[string]any)
			guard := map[string]any{"type": "command", "command": "./check-sensitive-files.sh"}
			group := hooks["PreToolUse"].([]any)[0].(map[string]any)
			group["hooks"] = append(group["hooks"].([]any), guard)
			own := map[string]any{"hooks": []any{map[string]any{"type": "command", "command": "./personal/notify.sh"}}}
			hooks["Stop"] = append(hooks["Stop"].([]any), own)

			got := decode(t, pilot(t, client, encode(t, input)))["hooks"].(map[string]any)

			if want := []any{map[string]any{"hooks": []any{guard}}}; !reflect.DeepEqual(got["PreToolUse"], want) {
				t.Errorf("PreToolUse = %v, want only the custom guard", got["PreToolUse"])
			}
			if want := []any{own}; !reflect.DeepEqual(got["Stop"], want) {
				t.Errorf("Stop = %v, want only the custom hook", got["Stop"])
			}
			if _, ok := got["UserPromptSubmit"]; ok {
				t.Errorf("routine Watch event still subscribed: %v", got["UserPromptSubmit"])
			}
		})
	}
}

// No client is approved, so normal generation keeps printing the full
// manifest, also when a pilot bundle is the input. Pilot output is a fixed
// point of pilot mode.
func TestNormalGenerationAfterPilot(t *testing.T) {
	for _, client := range []string{"claude", "codex"} {
		t.Run(client, func(t *testing.T) {
			shipped := marketplace(t, client)
			off := pilot(t, client, shipped)
			for name, input := range map[string][]byte{"shipped": shipped, "pilot": off} {
				var out bytes.Buffer
				if err := Generate(client, bytes.NewReader(input), &out); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(decode(t, out.Bytes()), decode(t, shipped)) {
					t.Errorf("normal generation from %s input is not the full manifest: %s", name, out.Bytes())
				}
			}
			if again := pilot(t, client, off); !bytes.Equal(off, again) {
				t.Errorf("pilot mode changed its own output:\n%s", again)
			}
		})
	}
}

// Check the actual release artifacts, independent of which client, if any,
// has completed its cutover. Terminal hints cannot alter the output.
func TestReleasedMarketplace(t *testing.T) {
	t.Setenv("HC_TERMINAL_ID", "t1")
	t.Setenv("HC_TERMINAL_SOCKET", "/tmp/example")
	t.Setenv("TERM_PROGRAM", "ghostty")
	t.Setenv("CENCI_SANDBOX", "1")
	for _, client := range []string{"claude", "codex"} {
		t.Run(client, func(t *testing.T) {
			b := marketplace(t, client)
			var out bytes.Buffer
			if err := Generate(client, bytes.NewReader(b), &out); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(b, out.Bytes()) {
				t.Fatalf("release output differs from shipped %s marketplace bundle\n%s", client, out.Bytes())
			}
		})
	}
}

// No supported pair has passed #1683/#1756 yet. Keep this explicit until
// native evidence lands.
func TestPendingMarketplaceInventory(t *testing.T) {
	for client, events := range map[string]string{
		"claude": "SessionStart UserPromptSubmit Notification PreToolUse PermissionRequest PermissionDenied PostToolUse PostToolUseFailure Stop StopFailure PostModelSwitch SessionEnd",
		"codex":  "SessionStart UserPromptSubmit PermissionRequest PreToolUse PostToolUse Stop Interrupt SessionEnd",
	} {
		t.Run(client, func(t *testing.T) {
			m := decode(t, marketplace(t, client))
			hooks := m["hooks"].(map[string]any)
			if len(hooks) != len(strings.Fields(events)) {
				t.Fatalf("unexpected marketplace inventory: %v", hooks)
			}
			for _, name := range strings.Fields(events) {
				groups, ok := hooks[name].([]any)
				if !ok || len(groups) != 1 || len(groups[0].(map[string]any)["hooks"].([]any)) != 1 {
					t.Errorf("want one %s handler, got %v", name, hooks[name])
				}
			}
		})
	}
}

func TestMixedGenerationMarketplace(t *testing.T) {
	for _, client := range []string{"claude", "codex"} {
		t.Run(client, func(t *testing.T) {
			standard := marketplace(t, client)
			approved := simulatedRelease(client)
			retired := render(t, approved, client, standard)
			for _, inputs := range [][2][]byte{{standard, retired}, {retired, standard}} {
				mixed := decode(t, inputs[0])
				hooks := mixed["hooks"].(map[string]any)
				for event, groups := range decode(t, inputs[1])["hooks"].(map[string]any) {
					current, _ := hooks[event].([]any)
					hooks[event] = append(current, groups.([]any)...)
				}
				for _, tc := range []struct {
					policy release
					expect []byte
					count  int
				}{{release{}, standard, 6}, {approved, retired, 0}} {
					bundle := render(t, tc.policy, client, encode(t, mixed))
					if !reflect.DeepEqual(decode(t, bundle), decode(t, tc.expect)) {
						t.Fatalf("mixed bundle did not converge to one registration per event: %s", bundle)
					}
					got := replay(t, client, bundle)
					if got.bootstrapProcesses != 1 || got.notifyCalls != tc.count || got.wrapperProcesses != tc.count {
						t.Fatalf("unexpected duplicate or missing delivery in mixed bundle: %+v", got)
					}
				}
			}
		})
	}
}

func TestMarketplaceClaudeModules(t *testing.T) {
	for _, modules := range [][]any{{"./custom.js"}, {"./custom.js", "./register.js", "./register.js"}} {
		for _, r := range []release{{}, simulatedRelease("claude")} {
			m := decode(t, marketplace(t, "claude"))
			m["modules"] = modules
			got := decode(t, render(t, r, "claude", encode(t, m)))
			if !reflect.DeepEqual(got["modules"], []any{"./custom.js", "./register.js"}) {
				t.Errorf("want one independent measurements and command module plus custom module, got %v", got["modules"])
			}
		}
	}
}

// Exercise the actual release transform on mixed groups, including a Flow
// guard, customized lookalikes, unknown metadata and a large JSON number.
func TestMarketplaceUpgradeAndRepeat(t *testing.T) {
	for _, client := range []string{"claude", "codex"} {
		t.Run(client, func(t *testing.T) {
			fresh := decode(t, marketplace(t, client))
			fresh["extra"] = json.Number("9007199254740993")
			fresh["status"] = map[string]any{"owner": "core", "verified": true}
			hooks := fresh["hooks"].(map[string]any)
			group := hooks["PreToolUse"].([]any)[0].(map[string]any)
			watch := group["hooks"].([]any)[0].(map[string]any)
			guard := map[string]any{"type": "command", "command": "./check-sensitive-files.sh"}
			changed := decode(t, encode(t, watch))
			changed["command"] = "./personal/notify.sh"
			changed["timeout"] = json.Number("9")
			group["hooks"] = []any{guard, watch, changed}
			owned := map[string]any{"hooks": []any{watch}}
			matcher := map[string]any{"matcher": "Bash", "hooks": []any{changed}}
			annotated := map[string]any{"custom": true, "hooks": []any{changed}}
			hooks["PreToolUse"] = []any{group, matcher, annotated}
			hooks["NewEvent"] = []any{owned}
			want := encode(t, fresh)
			hooks["PreToolUse"] = []any{group, owned, matcher, annotated}
			group["hooks"] = []any{guard, watch, watch, changed}
			for _, name := range []string{"SessionStart", "Stop", "SessionEnd"} {
				groups := hooks[name].([]any)
				hooks[name] = append(groups, groups[0])
			}
			upgrade := encode(t, fresh)
			legacy := render(t, release{}, client, upgrade)
			if !reflect.DeepEqual(decode(t, legacy), decode(t, want)) {
				t.Fatalf("upgrade changed custom hooks or left duplicates:\n%s\nwant:\n%s", legacy, want)
			}
			if !bytes.Equal(legacy, render(t, release{}, client, legacy)) {
				t.Fatal("repeat setup changed the legacy bundle")
			}
			r := simulatedRelease(client)
			candidate := render(t, r, client, upgrade)
			clean := decode(t, candidate)
			retained := clean["hooks"].(map[string]any)
			group["hooks"] = []any{guard, changed}
			if !reflect.DeepEqual(retained["PreToolUse"], []any{group, matcher, annotated}) ||
				!reflect.DeepEqual(clean["status"], fresh["status"]) ||
				!reflect.DeepEqual(retained["NewEvent"], hooks["NewEvent"]) || clean["extra"] != fresh["extra"] {
				t.Fatalf("custom hook or metadata changed on retirement: %s", candidate)
			}
			if !bytes.Equal(candidate, render(t, r, client, candidate)) {
				t.Fatal("repeat setup changed the candidate bundle")
			}
			if !reflect.DeepEqual(clean, decode(t, render(t, r, client, want))) {
				t.Fatal("upgraded and fresh candidate registrations differ")
			}
		})
	}
}

func TestMarketplaceRestoresMissingHandlers(t *testing.T) {
	for _, client := range []string{"claude", "codex"} {
		t.Run(client, func(t *testing.T) {
			raw := marketplace(t, client)
			input := decode(t, raw)
			delete(input["hooks"].(map[string]any), "Stop")
			delete(input["hooks"].(map[string]any), "PostModelSwitch")
			got := decode(t, render(t, release{}, client, encode(t, input)))
			if !reflect.DeepEqual(got, decode(t, raw)) {
				t.Fatalf("incomplete recovery of missing hooks: %v", got)
			}
		})
	}
}

func TestMarketplaceRetirement(t *testing.T) {
	for _, client := range []string{"claude", "codex"} {
		t.Run(client, func(t *testing.T) {
			raw := marketplace(t, client)
			legacy := decode(t, raw)
			candidate := decode(t, render(t, simulatedRelease(client), client, raw))
			hooks := candidate["hooks"].(map[string]any)
			events := []string{"SessionStart"}
			if client == "claude" {
				events = append(events, "PostModelSwitch")
				if !reflect.DeepEqual(candidate["modules"], []any{"./register.js"}) ||
					!reflect.DeepEqual(hooks["PostModelSwitch"], legacy["hooks"].(map[string]any)["PostModelSwitch"]) {
					t.Fatalf("lost measurements, status command or model switch receipt: %v", candidate)
				}
			}
			if len(hooks) != len(events) {
				t.Fatalf("extra or missing events: %v", hooks)
			}
			for event := range hooks {
				if !slices.Contains(events, event) {
					t.Fatalf("routine hook still subscribed: %s", event)
				}
			}
			groups := hooks["SessionStart"].([]any)
			start := groups[0].(map[string]any)
			handlers := start["hooks"].([]any)
			command := handlers[0].(map[string]any)["command"].(string)
			if len(groups) != 1 || len(handlers) != 1 || start["matcher"] != "startup|resume|clear" ||
				!strings.Contains(command, "bootstrap.sh") || strings.Contains(command, "notify") {
				t.Fatalf("expected detached bootstrap only, got %v", groups)
			}
			// A later release which withdraws an approval must restore the
			// previous registrations, even given the retired manifest as input.
			rollback := render(t, release{}, client, encode(t, candidate))
			if !reflect.DeepEqual(legacy, decode(t, rollback)) {
				t.Fatalf("loss of coverage failed to restore the publisher: %s", rollback)
			}
		})
	}
}

func TestInvalidMarketplaceInputEmitsNothing(t *testing.T) {
	bad := decode(t, marketplace(t, "claude"))
	bad["hooks"].(map[string]any)["Stop"] = nil
	badModules := decode(t, marketplace(t, "claude"))
	badModules["modules"] = "custom"
	for _, tc := range []struct{ client, input, reason string }{
		{"unknown", "{}", "client"},
		{"codex", `{"hooks":{}} {}`, "JSON"},
		{"claude", `{"hooks":{},"hooks":{}}`, "duplicate"},
		{"codex", `{"hooks":{"PreToolUse":[{"hooks":[],"hooks":[]}]}}`, "duplicate"},
		{"codex", `{"hooks":42}`, "hooks"},
		{"claude", string(encode(t, bad)), "Stop"},
		{"claude", string(encode(t, badModules)), "modules"},
		{"claude", `{"hooks":{"SessionStart":[null]}}`, "SessionStart"},
		{"codex", string(marketplace(t, "claude")), "SessionStart"},
	} {
		var out bytes.Buffer
		err := Generate(tc.client, strings.NewReader(tc.input), &out)
		if err == nil || !strings.Contains(err.Error(), tc.reason) || out.Len() != 0 {
			t.Errorf("%s input: error %v, output %q, want %s error and no output", tc.client, err, out.String(), tc.reason)
		}
	}
}

func TestMarketplaceManifestBounds(t *testing.T) {
	b := marketplace(t, "codex")
	bad := decode(t, b)
	group := bad["hooks"].(map[string]any)["PreToolUse"].([]any)[0].(map[string]any)
	group["hooks"] = append(group["hooks"].([]any), nil)
	deep := `{"metadata":` + strings.Repeat("[", 128) + "0" + strings.Repeat("]", 128) + "," + string(b[1:])
	// Input fits the reader, but filling in missing handlers makes the
	// output too large to inspect or process on a subsequent invocation.
	large := decode(t, b)
	large["hooks"] = map[string]any{"SessionStart": large["hooks"].(map[string]any)["SessionStart"]}
	large["padding"] = ""
	large["padding"] = strings.Repeat("x", (1<<20)-len(encode(t, large)))
	for _, tc := range []struct{ input, want string }{
		{string(encode(t, bad)), "PreToolUse"},
		{deep, "nesting"},
		{string(encode(t, large)), "output"},
	} {
		var out bytes.Buffer
		if err := Generate("codex", strings.NewReader(tc.input), &out); err == nil || !strings.Contains(err.Error(), tc.want) || out.Len() != 0 {
			t.Errorf("want %s rejection before output, got %v and %d bytes", tc.want, err, out.Len())
		}
	}
}
