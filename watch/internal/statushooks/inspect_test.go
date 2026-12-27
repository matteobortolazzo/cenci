package statushooks

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func TestInspectMarketplace(t *testing.T) {
	for _, client := range []string{"claude", "codex"} {
		t.Run(client, func(t *testing.T) {
			// Different generations have the same versioned layout. Compare
			// against what that release actually ships, never a runtime hint.
			t.Setenv("HC_TERMINAL_ID", "t5")
			t.Setenv("CENCI_SANDBOX", "1")
			r := release{}
			ready := simulatedRelease(client)
			old := render(t, r, client, marketplace(t, client))
			next := render(t, ready, client, old)
			manifest := decode(t, old)
			hooks := manifest["hooks"].(object)
			hooks["Stop"] = append(hooks["Stop"].([]any), hooks["Stop"].([]any)...)
			duplicate := encode(t, manifest)
			delete(hooks, "Stop")
			missing := encode(t, manifest)
			// One routine event restored is neither a pilot nor the full bundle.
			restored := decode(t, next)
			restored["hooks"].(object)["Stop"] = decode(t, old)["hooks"].(object)["Stop"]
			partial := encode(t, restored)
			for _, tc := range []struct {
				name    string
				release release
				src     io.Reader
				want    string
			}{
				{"active", r, bytes.NewReader(old), "watch"},
				{"repeated", r, bytes.NewReader(duplicate), "drift"},
				{"missing", r, bytes.NewReader(missing), "drift"},
				{"pilot", r, bytes.NewReader(next), "pilot"},
				{"partial pilot", r, bytes.NewReader(partial), "drift"},
				{"obsolete", ready, bytes.NewReader(old), "drift"},
				{"approved", ready, bytes.NewReader(next), "core"},
				{"bad json", r, strings.NewReader("{PRIVATE"), "unknown"},
				{"wrong plugin", r, strings.NewReader("{\"hooks\":{}}"), "unknown"},
				{"oversized", r, io.MultiReader(bytes.NewReader(old), strings.NewReader(strings.Repeat(" ", 1<<20))), "unknown"},
				{"partial", r, io.MultiReader(bytes.NewReader(old), iotest.ErrReader(errors.New("PRIVATE"))), "unknown"},
			} {
				if got := tc.release.inspect(client, tc.src); got != tc.want {
					t.Errorf("%s = %q, want %q", tc.name, got, tc.want)
				}
			}
		})
	}
}
