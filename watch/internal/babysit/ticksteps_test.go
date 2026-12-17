package babysit

import "testing"

// #1945: the tick's one has-session answer (#1711) is good for that tick only.
// The defer that drops it lives in tickWithSettings, not in a step: a defer
// inside a step would clear the answer before a later step's launch could reuse
// it, or leave it set when an earlier step ends the tick. Nothing outside the
// package reads State.probe, so this counts has-session calls instead of looking
// at the field, which a defer moved into any step would still leave nil:
//
//   - inside the tick, ensureLaunchTarget's probe is the only one made, even
//     when the tick goes on to launch babysit-review (the launch reuses it);
//   - after the tick, a launch's own probe asks tmux again, because the answer
//     did not outlive the tick, whichever exit the tick took.
//
// Each case starts with TargetGoneTicks above zero and a live session, so the
// pre-step probes. The exits cover the ones the steps end on: a work hold in the
// repair-writer step, a feedback read failing in the feedback step, a
// babysit-review launch in the review step and the quiet return of the
// automerge step.
func TestTickStepDropsTheTargetProbeOnEveryExit(t *testing.T) {
	const comment7 = `[{"id":7,"updated_at":"2026-01-02T00:00:00Z","user":{"login":"reviewer"}}]`
	const green = `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`
	for _, tc := range []struct {
		name      string
		responses []string
		workHold  bool
		wantErr   bool
		wantRun   bool
	}{
		{name: "work hold", responses: []string{openPR(), green}, workHold: true},
		{name: "comments read fails", responses: []string{openPR(), green}, wantErr: true},
		{name: "babysit-review launched", responses: []string{openPR(), `[]`, comment7, `[]`}, wantRun: true},
		{name: "quiet green tick", responses: []string{openPR(), green, `[]`, `[]`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.workHold {
				localModeConfig(t, "off", "claude")
			}
			var calls [][]string
			withCommands(t, tc.responses, &calls)
			probes := 0
			tmuxHasSession = func(string, string) (bool, error) { probes++; return true, nil }
			s := State{PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 300, CurrentDelaySeconds: 300, LaunchSession: "work", TargetGoneTicks: 1}

			done := captureAllStdout(t)
			_, _, err := tick(&s)
			done()

			if (err != nil) != tc.wantErr {
				t.Fatalf("tick err = %v, want error: %v", err, tc.wantErr)
			}
			ran := false
			for _, c := range calls {
				if len(c) > 2 && c[1] == "run" && c[2] == "babysit-review" {
					ran = true
				}
			}
			if ran != tc.wantRun {
				t.Fatalf("babysit-review launched = %v, want %v: the case no longer reaches the exit it names: %v", ran, tc.wantRun, calls)
			}
			if probes != 1 {
				t.Fatalf("has-session probes during the tick = %d, want exactly 1 (the pre-step's, reused by any launch)", probes)
			}
			// A launch after the tick asks tmux again: the tick's answer is gone.
			if live, err := recordedTargetProbe(&s); err != nil || !live {
				t.Fatalf("recordedTargetProbe after the tick = %v, %v, want live", live, err)
			}
			if probes != 2 {
				t.Fatalf("has-session probes after a launch following the tick = %d, want 2: the tick's answer outlived it", probes)
			}
		})
	}
}
