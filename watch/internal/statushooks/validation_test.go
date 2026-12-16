package statushooks

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func requireRejected(t *testing.T, client string, input []byte, reason string) {
	t.Helper()
	for _, policy := range []release{{}, simulatedRelease(client)} {
		var out bytes.Buffer
		err := policy.generate(client, bytes.NewReader(input), &out)
		if err == nil || !strings.Contains(err.Error(), reason) || out.Len() != 0 {
			t.Errorf("want %s rejection before output, got %v and %d bytes", reason, err, out.Len())
		}
		if got := policy.inspect(client, bytes.NewReader(input)); got != "unknown" {
			t.Errorf("invalid %s registration reported as %s", reason, got)
		}
	}
}

func TestCustomizedPublisherCollision(t *testing.T) {
	for _, client := range []string{"claude", "codex"} {
		t.Run(client, func(t *testing.T) {
			m := decode(t, marketplace(t, client))
			hooks := m["hooks"].(object)
			group := hooks["Stop"].([]any)[0].(object)
			cmd := group["hooks"].([]any)[0].(object)
			canonical := decode(t, encode(t, cmd))
			// A changed timeout alone does not stop the custom command from
			// forwarding status. Do not add a second copy, delete the custom
			// one or approve it alongside a future Core publisher.
			cmd["timeout"] = json.Number("9")
			custom := encode(t, m)
			if got := replay(t, client, custom); got.notifyCalls != 6 || got.wrapperProcesses != 6 {
				t.Fatalf("custom command failed to publish: %+v", got)
			}
			requireRejected(t, client, custom, "ambiguous Stop")
			group["hooks"] = []any{canonical, cmd}
			requireRejected(t, client, encode(t, m), "ambiguous Stop")
			cmd["timeout"] = canonical["timeout"]
			cmd["command"] = " " + canonical["command"].(string) + "\n"
			group["hooks"] = []any{cmd}
			requireRejected(t, client, encode(t, m), "ambiguous Stop")
			group["hooks"] = []any{canonical}
			group["matcher"] = "custom"
			requireRejected(t, client, encode(t, m), "ambiguous Stop")
			delete(group, "matcher")
			group["custom"] = true
			requireRejected(t, client, encode(t, m), "ambiguous Stop")
			retired := render(t, simulatedRelease(client), client, marketplace(t, client))
			m = decode(t, retired)
			start := m["hooks"].(object)["SessionStart"].([]any)[0].(object)
			start["hooks"].([]any)[0].(object)["timeout"] = json.Number("9")
			requireRejected(t, client, encode(t, m), "ambiguous SessionStart")
		})
	}
}

func TestInvalidMarketplaceSiblings(t *testing.T) {
	for _, client := range []string{"claude", "codex"} {
		t.Run(client, func(t *testing.T) {
			m := decode(t, marketplace(t, client))
			group := m["hooks"].(object)["Stop"].([]any)[0].(object)
			original := group["hooks"].([]any)
			for _, invalid := range []any{
				object{}, object{"type": "command"}, object{"type": "command", "command": nil},
				object{"type": "command", "command": 1}, object{"type": "command", "command": " "},
			} {
				group["hooks"] = append(original, invalid)
				requireRejected(t, client, encode(t, m), "Stop")
			}
			group["hooks"] = original
			group["matcher"] = 42
			requireRejected(t, client, encode(t, m), "Stop")
			delete(group, "matcher")
			if client == "claude" {
				for _, invalid := range []any{nil, 1, object{}, " "} {
					m["modules"] = []any{"./register.js", invalid}
					requireRejected(t, client, encode(t, m), "module")
				}
			}
		})
	}
}
