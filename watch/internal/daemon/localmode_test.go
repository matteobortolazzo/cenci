package daemon

import (
	"encoding/json"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux/tmuxtest"
)

func TestNewDaemonAdvertisesLocalModesBeforeFirstDispatchTick(t *testing.T) {
	daemon := newTestDaemon(&tmuxtest.MockClient{})
	wire, err := json.Marshal(daemon.buildSnapshot())
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		LocalModeSupport bool `json:"localModeSupport"`
	}
	if err := json.Unmarshal(wire, &got); err != nil || !got.LocalModeSupport {
		t.Fatalf("snapshot lacks mode enforcement capability: %s (%v)", wire, err)
	}
}
