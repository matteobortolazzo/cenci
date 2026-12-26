package babysit

// #1472: host-only, attended-only `cenci babysit resolve <pr> discussion:<id>`.
// These tests run a real Resolve against a temp state directory, reusing the
// Reset harness (newResetEnv): gh and git go through the stubbed seams, the
// detached supervisor start is captured through startSupervisor, and the
// liveness checks use real child processes (watch/docs/test-strategy.md). The
// attended and sandbox gates are env vars, so every test sets them explicitly
// (watch/docs/test-isolation.md).

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

var (
	resolveRevB = strings.Repeat("b", 64)
	resolveRevC = strings.Repeat("c", 64)
)

// newResolveEnv is newResetEnv plus an attended session: CENCI_ATTENDED and its
// origin marker are cleared, so a test that wants an unattended session sets them.
func newResolveEnv(t *testing.T) *resetEnv {
	t.Helper()
	e := newResetEnv(t)
	t.Setenv("CENCI_ATTENDED", "")
	t.Setenv("CENCI_ATTENDED_ORIGIN", "")
	return e
}

// resolveState is a live-looking supervisor for PR 42 with two pending
// discussion keys (one launched with an outstanding review launch), a pending
// inline key, one addressed inline key and a non-zero retry budget a resolve
// must not touch.
func resolveState(pid int) State {
	return State{
		SchemaVersion: stateSchemaVersion, PR: "42", Repo: "o/r", Agent: "codex",
		IntervalSeconds: 300, Status: "needs-input", PID: pid,
		LaunchSession: "work", LaunchDir: "/repo/work", FixAttempts: 2,
		AddressedKeys:       []string{"comment:1"},
		PendingKeys:         []string{"comment:2", "discussion:11", "discussion:12"},
		LaunchedKeys:        []string{"comment:2", "discussion:11"},
		DiscussionRevisions: map[string]string{"discussion:11": resolveRevB, "discussion:12": resolveRevC},
		ReviewLaunch:        &reviewLaunchRecord{Nonce: testReviewNonce, LaunchedAt: testLaunchAt, Keys: []string{"comment:2", "discussion:11"}},
	}
}

// requireRefused asserts a refusal left the state file byte-identical and
// started no supervisor.
func (e *resetEnv) requireRefused(t *testing.T, err error, want string, before []byte) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Resolve err = %v, want a refusal containing %q", err, want)
	}
	if !bytes.Equal(readFileBytes(t, e.path), before) {
		t.Error("the refused resolve changed the state file")
	}
	e.requireNoStart(t)
}

func TestResolve_RefusesInsideASandboxAndLeavesTheStateByteIdentical(t *testing.T) {
	e := newResolveEnv(t)
	t.Setenv("CENCI_SANDBOX", "1")
	writeStateFile(t, e.path, resolveState(0))
	before := readFileBytes(t, e.path)

	err := Resolve("42", "discussion:11", e.dir, nil)

	e.requireRefused(t, err, "runs on the host", before)
	if !strings.Contains(err.Error(), "cenci babysit resolve 42 discussion:11") {
		t.Errorf("Resolve err = %q, want it to name the host command", err)
	}
}

// #1682: the same refusal holds for a Core-armed supervisor, with no change.
func TestResolve_RefusesACoreStateInsideASandbox(t *testing.T) {
	e := newResolveEnv(t)
	t.Setenv("CENCI_SANDBOX", "1")
	s := resolveState(0)
	s.LaunchSession, s.LaunchBackend, s.LaunchEndpoint = "", "herdr", "/run/core.sock"
	writeStateFile(t, e.path, s)
	before := readFileBytes(t, e.path)

	err := Resolve("42", "discussion:11", e.dir, nil)

	e.requireRefused(t, err, "runs on the host", before)
}

// An unattended session can never resolve, whatever set CENCI_ATTENDED=0: the
// origin marker that exempts a host-config value for plan approval does not
// exempt this gate (fail closed, so a supervisor-launched worker is refused).
func TestResolve_RefusesAnUnattendedSessionWhateverTheOrigin(t *testing.T) {
	for _, origin := range []string{"", "host-config", "something-else"} {
		t.Run("origin "+origin, func(t *testing.T) {
			e := newResolveEnv(t)
			t.Setenv("CENCI_ATTENDED", "0")
			t.Setenv("CENCI_ATTENDED_ORIGIN", origin)
			writeStateFile(t, e.path, resolveState(0))
			before := readFileBytes(t, e.path)

			err := Resolve("42", "discussion:11", e.dir, nil)

			e.requireRefused(t, err, "CENCI_ATTENDED=0", before)
		})
	}
}

// A pane-mode dispatched session (#1630: CENCI_ATTENDED=0 plus
// CENCI_STOP_QUESTIONS=pane) answers its stop questions in the pane, but that
// answer is not a human recording that review feedback was addressed: Resolve
// refuses on the unattended pin and leaves the state byte-identical.
func TestResolve_RefusesAPaneModeSession(t *testing.T) {
	for _, origin := range []string{"", "pinned"} {
		t.Run("origin "+origin, func(t *testing.T) {
			e := newResolveEnv(t)
			t.Setenv("CENCI_ATTENDED", "0")
			t.Setenv("CENCI_ATTENDED_ORIGIN", origin)
			t.Setenv("CENCI_STOP_QUESTIONS", "pane")
			writeStateFile(t, e.path, resolveState(0))
			before := readFileBytes(t, e.path)

			err := Resolve("42", "discussion:11", e.dir, nil)

			e.requireRefused(t, err, "CENCI_ATTENDED=0", before)
		})
	}
}

// Control for the test above: the refusal comes from the unattended pin, not
// from the pane variable, so an attended session that merely inherits
// CENCI_STOP_QUESTIONS=pane still resolves.
func TestResolve_PaneVariableAloneDoesNotRefuseAnAttendedSession(t *testing.T) {
	e := newResolveEnv(t)
	t.Setenv("CENCI_ATTENDED", "1")
	t.Setenv("CENCI_STOP_QUESTIONS", "pane")
	writeStateFile(t, e.path, resolveState(0))

	done := captureStdout(t)
	err := Resolve("42", "discussion:11", e.dir, nil)
	_ = done()

	if err != nil {
		t.Fatalf("Resolve with CENCI_ATTENDED=1 and CENCI_STOP_QUESTIONS=pane: %v", err)
	}
}

func TestResolve_AttendedValueOtherThanZeroIsAllowed(t *testing.T) {
	e := newResolveEnv(t)
	t.Setenv("CENCI_ATTENDED", "1")
	writeStateFile(t, e.path, resolveState(0))

	done := captureStdout(t)
	err := Resolve("42", "discussion:11", e.dir, nil)
	_ = done()

	if err != nil {
		t.Fatalf("Resolve with CENCI_ATTENDED=1: %v", err)
	}
}

func TestResolve_InsideASupervisorRefusesWithoutSignallingIt(t *testing.T) {
	e := newResolveEnv(t)
	t.Setenv("CENCI_BABYSIT_SUPERVISOR", "1")
	p := startOwnedFixture(t, false)
	writeStateFile(t, e.path, resolveState(p.pid))
	writeLock(t, e.lock, p.pid)
	before := readFileBytes(t, e.path)

	err := Resolve("42", "discussion:11", e.dir, nil)

	e.requireRefused(t, err, "inside a babysit supervisor", before)
	if !p.alive() {
		t.Error("the live supervisor was signalled")
	}
}

// -- #862: comment:/review: keys held for an unauthorized resolution actor --------

// actorHeldResolveState is a supervisor for PR 42 with two pending keys, an inline
// comment resolved on GitHub by the automation login and a review dismissed by an
// unknown actor, both held in ActorHeldKeys and in HeldUntrustedKeys, plus an
// addressed key and a retry budget a resolve must not touch.
func actorHeldResolveState(pid int) State {
	return State{
		SchemaVersion: stateSchemaVersion, PR: "42", Repo: "o/r", Agent: "codex",
		IntervalSeconds: 300, CurrentDelaySeconds: 300, Status: "needs-input", PID: pid,
		LaunchSession: "work", LaunchDir: "/repo/work", FixAttempts: 2,
		LastHeadSHA: "abc", LastCommentAt: "2026-02-01T00:00:00Z",
		AddressedKeys:     []string{"comment:1"},
		PendingKeys:       []string{"comment:2", "review:7"},
		LaunchedKeys:      []string{"comment:2", "review:7"},
		HeldUntrustedKeys: []string{"comment:2", "review:7"},
		ActorHeldKeys:     map[string]string{"comment:2": defaultAutomationLogin, "review:7": ""},
	}
}

// AC 35: a comment:/review: key that is pending and held for its actor is accepted
// on an attended host. The resolve records an attestation for the key and the actor
// the supervisor saw, removes the key from ActorHeldKeys and HeldUntrustedKeys, prints
// `Resolved <key> for PR #42.` and re-arms -- and does NOT mark the key addressed: GitHub
// stays authoritative, the next tick moves it.
func TestResolve_AC35_AcceptsAHeldCommentOrReviewKeyAndRecordsAnAttestation(t *testing.T) {
	for _, tc := range []struct {
		key, actor, other string
	}{
		{"comment:2", defaultAutomationLogin, "review:7"},
		{"review:7", "", "comment:2"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			e := newResolveEnv(t)
			writeStateFile(t, e.path, actorHeldResolveState(0))
			started := time.Now().UTC().Add(-time.Second)

			done := captureStdout(t)
			err := Resolve("42", tc.key, e.dir, nil)
			out := done()

			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if want := "Resolved " + tc.key + " for PR #42."; !strings.Contains(out, want) {
				t.Errorf("stdout = %q, want %q", out, want)
			}
			got := mustReadState(t, e.path)
			want := actorHeldResolveState(0)
			if !reflect.DeepEqual(got.PendingKeys, want.PendingKeys) || !reflect.DeepEqual(got.AddressedKeys, want.AddressedKeys) || !reflect.DeepEqual(got.LaunchedKeys, want.LaunchedKeys) {
				t.Errorf("pending/addressed/launched = %v/%v/%v, want them untouched: %s stays pending until GitHub says otherwise", got.PendingKeys, got.AddressedKeys, got.LaunchedKeys, tc.key)
			}
			if !reflect.DeepEqual(got.ActorHeldKeys, map[string]string{tc.other: want.ActorHeldKeys[tc.other]}) {
				t.Errorf("ActorHeldKeys = %v, want only %s still held", got.ActorHeldKeys, tc.other)
			}
			if !slices.Equal(got.HeldUntrustedKeys, []string{tc.other}) {
				t.Errorf("HeldUntrustedKeys = %v, want only %s still held", got.HeldUntrustedKeys, tc.other)
			}
			att, ok := got.ActorAttestations[tc.key]
			if !ok || len(got.ActorAttestations) != 1 {
				t.Fatalf("ActorAttestations = %v, want exactly one entry, for %s", got.ActorAttestations, tc.key)
			}
			if att.Actor != tc.actor || att.Source != "human-cli" || att.AttestedAt.Before(started) || att.AttestedAt.After(time.Now().Add(time.Second)) {
				t.Errorf("attestation = %+v, want actor %q, source human-cli and a timestamp from this resolve", att, tc.actor)
			}
			if got.FixAttempts != 2 {
				t.Errorf("FixAttempts = %d, want the retry budget untouched", got.FixAttempts)
			}
			if got.PID != 0 || len(e.started) != 1 {
				t.Errorf("PID %d, supervisor starts %d, want 0 and exactly one re-arm", got.PID, len(e.started))
			}
		})
	}
}

// A stopped state records the attestation and is never re-armed, saying so.
func TestResolve_AC35_StoppedStateIsWrittenAndNeverReArmed(t *testing.T) {
	e := newResolveEnv(t)
	writeStateFile(t, e.path, stoppedState(actorHeldResolveState(0), "o/r", "42"))
	refusal := func(string) string { t.Error("the agent check ran for a stopped state"); return "refused" }

	done := captureStdout(t)
	err := Resolve("42", "comment:2", e.dir, refusal)
	out := done()

	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	e.requireNoStart(t)
	if !strings.Contains(out, "Resolved comment:2 for PR #42") || !strings.Contains(out, "not re-armed") {
		t.Errorf("stdout = %q, want the resolved line and the not-re-armed note", out)
	}
	s := mustReadState(t, e.path)
	if s.Status != "stopped" || s.PID != 0 {
		t.Errorf("status/pid = %q/%d, want a stopped state kept", s.Status, s.PID)
	}
	if att := s.ActorAttestations["comment:2"]; att.Actor != defaultAutomationLogin || len(s.ActorHeldKeys) != 1 {
		t.Errorf("attestation %+v held %v, want comment:2 attested for the automation login and review:7 still held", att, s.ActorHeldKeys)
	}
}

// AC 36: a comment:/review: key that is not in ActorHeldKeys -- pending but not held,
// addressed, or unknown -- is refused with exit-1 semantics: the state is byte-identical,
// no supervisor is started, and the message says to resolve it on GitHub.
func TestResolve_AC36_RefusesACommentOrReviewKeyThatIsNotHeldAndLeavesTheStateByteIdentical(t *testing.T) {
	for _, tc := range []struct {
		name, key string
		mutate    func(s *State)
	}{
		{"a pending comment key that is not held", "comment:2", func(s *State) { delete(s.ActorHeldKeys, "comment:2") }},
		{"a pending review key that is not held", "review:7", func(s *State) { delete(s.ActorHeldKeys, "review:7") }},
		{"an addressed comment key", "comment:1", func(s *State) {}},
		{"an unknown comment key", "comment:99", func(s *State) {}},
		{"an unknown review key", "review:99", func(s *State) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newResolveEnv(t)
			s := actorHeldResolveState(0)
			tc.mutate(&s)
			writeStateFile(t, e.path, s)
			before := readFileBytes(t, e.path)

			err := Resolve("42", tc.key, e.dir, nil)

			e.requireRefused(t, err, "resolve it on GitHub", before)
			if !strings.Contains(err.Error(), tc.key) {
				t.Errorf("Resolve err = %q, want it to name %s", err, tc.key)
			}
		})
	}
}

// AC 37: every existing refusal still applies to a comment:/review: key -- inside a
// sandbox, in an unattended session, inside a supervisor -- and each leaves the state
// byte-identical. The state HOLDS the key, so only the gate stands between the command
// and an attestation.
func TestResolve_AC37_ExistingRefusalsApplyToCommentAndReviewKeys(t *testing.T) {
	for _, key := range []string{"comment:2", "review:7"} {
		for _, tc := range []struct {
			name, env, value, want string
		}{
			{"CENCI_SANDBOX=1", "CENCI_SANDBOX", "1", "runs on the host"},
			{"CENCI_ATTENDED=0", "CENCI_ATTENDED", "0", "CENCI_ATTENDED=0"},
			{"CENCI_BABYSIT_SUPERVISOR set", "CENCI_BABYSIT_SUPERVISOR", "1", "inside a babysit supervisor"},
		} {
			t.Run(key+" with "+tc.name, func(t *testing.T) {
				e := newResolveEnv(t)
				t.Setenv(tc.env, tc.value)
				writeStateFile(t, e.path, actorHeldResolveState(0))
				before := readFileBytes(t, e.path)

				err := Resolve("42", key, e.dir, nil)

				e.requireRefused(t, err, tc.want, before)
			})
		}
	}
}

// The held key is re-checked once the supervisor is quiesced: it saved a state in
// which it had already moved the key (an authorized actor resolved it) while dying, so
// the resolve is refused, the supervisor's own state is kept with no attestation, and
// nothing is re-armed.
func TestResolve_AC35_RechecksTheHeldKeyAfterTheSupervisorDied(t *testing.T) {
	e := newResolveEnv(t)
	if !procfsReadable() {
		t.Skip("real ownership check needs a readable procfs")
	}
	staged := filepath.Join(t.TempDir(), "dying-save.json")
	ready := filepath.Join(t.TempDir(), "ready")
	script := `trap 'cp "$3" "$4"; exit 0' TERM; : > "$2"; sleep 30 & wait`
	p := spawnFixture(t, exec.Command("sh", "-c", script, "babysit", "42", ready, staged, e.path))
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("fixture process never became ready")
		}
	}
	writeStateFile(t, e.path, actorHeldResolveState(p.pid))
	writeLock(t, e.lock, p.pid)

	dying := actorHeldResolveState(p.pid)
	dying.PendingKeys = []string{"review:7"}
	dying.AddressedKeys = []string{"comment:1", "comment:2"}
	delete(dying.ActorHeldKeys, "comment:2")
	writeStateFile(t, staged, dying)

	err := Resolve("42", "comment:2", e.dir, nil)

	if err == nil || !strings.Contains(err.Error(), "not resolved") || !strings.Contains(err.Error(), "comment:2") {
		t.Fatalf("Resolve err = %v, want a refusal naming comment:2: the supervisor already moved it while dying", err)
	}
	s := mustReadState(t, e.path)
	if !slices.Equal(s.AddressedKeys, []string{"comment:1", "comment:2"}) || len(s.ActorAttestations) != 0 {
		t.Errorf("addressed %v attestations %v, want the supervisor's own save kept and nothing attested", s.AddressedKeys, s.ActorAttestations)
	}
	e.requireNoStart(t)
}

// After the resolve, the next tick moves the attested key to addressed -- GitHub still
// reports it resolved by the automation login, which the attestation now vouches for --
// and the attestation is kept (an addressed key is re-checked every tick).
func TestResolve_AC35_NextTickMovesTheAttestedKeyToAddressed(t *testing.T) {
	e := newResolveEnv(t)
	writeStateFile(t, e.path, actorHeldResolveState(0))

	done := captureStdout(t)
	err := Resolve("42", "comment:2", e.dir, nil)
	_ = done()
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	after := mustReadState(t, e.path)
	thread := threadsResponse(
		actorThreadNode(true, defaultAutomationLogin, threadComment(2, "reviewer")),
		actorThreadNode(true, "reviewer", threadComment(1, "reviewer")),
	)
	reviews := jsonArray(actorReview(7, "CHANGES_REQUESTED", actorT1, "alice"))
	actorTick(t, &after, actorTickIn{reviews: reviews, thread: thread, labels: actorLabelsOK})

	if !slices.Contains(after.AddressedKeys, "comment:2") || slices.Contains(after.PendingKeys, "comment:2") {
		t.Errorf("pending/addressed = %v/%v, want comment:2 addressed by the next tick", after.PendingKeys, after.AddressedKeys)
	}
	if _, held := after.ActorHeldKeys["comment:2"]; held {
		t.Errorf("ActorHeldKeys = %v, want comment:2 not held again", after.ActorHeldKeys)
	}
	if after.ActorAttestations["comment:2"].Actor != defaultAutomationLogin {
		t.Errorf("ActorAttestations = %v, want the attestation kept after it accepted the key", after.ActorAttestations)
	}
}

// resolve only accepts a PENDING discussion key: an addressed key, an unknown key
// and a pending key of another kind are all refused, with nothing changed.
func TestResolve_RefusesAKeyThatIsNotPending(t *testing.T) {
	for name, key := range map[string]string{"an addressed key": "discussion:9", "an unknown key": "discussion:99"} {
		t.Run(name, func(t *testing.T) {
			e := newResolveEnv(t)
			s := resolveState(0)
			s.AddressedKeys = append(s.AddressedKeys, "discussion:9")
			writeStateFile(t, e.path, s)
			before := readFileBytes(t, e.path)

			err := Resolve("42", key, e.dir, nil)

			e.requireRefused(t, err, key+" is not pending for PR #42", before)
		})
	}
}

func TestResolve_MalformedPRAndKeyAreUsageErrors(t *testing.T) {
	for _, tc := range []struct{ pr, key string }{
		{"abc", "discussion:11"}, {"0", "discussion:11"}, {"42", ""}, {"42", "foo"},
		{"42", "discussion:"}, {"42", "discussion:abc"}, {"42", "discussion:0"}, {"42", "discussion:-3"},
		{"42", "comment:"}, {"42", "review:"},
		// #862: a comment:/review: id is a positive decimal integer, as a discussion id is.
		{"42", "comment:abc"}, {"42", "review:abc"}, {"42", "comment:0"}, {"42", "review:0"},
		{"42", "comment:-3"}, {"42", "review:007"}, {"42", "comment:1x"},
	} {
		t.Run(tc.pr+" "+tc.key, func(t *testing.T) {
			e := newResolveEnv(t)
			writeStateFile(t, e.path, resolveState(0))
			before := readFileBytes(t, e.path)

			err := Resolve(tc.pr, tc.key, e.dir, nil)

			if !errors.Is(err, ErrResolveUsage) {
				t.Fatalf("Resolve(%q, %q) err = %v, want errors.Is ErrResolveUsage", tc.pr, tc.key, err)
			}
			if !bytes.Equal(readFileBytes(t, e.path), before) {
				t.Error("state file changed")
			}
			e.requireNoStart(t)
		})
	}
	for _, key := range []string{"discussion:11", "comment:5", "review:7"} {
		if !ValidResolveKey(key) {
			t.Errorf("ValidResolveKey(%q) = false, want true", key)
		}
	}
}

func TestResolve_MissingStateRefusesAndStartsNothing(t *testing.T) {
	e := newResolveEnv(t)

	err := Resolve("42", "discussion:11", e.dir, nil)

	if err == nil || err.Error() != "no supervisor found for PR #42" || !errors.Is(err, ErrNoSupervisor) {
		t.Fatalf("Resolve err = %v, want ErrNoSupervisor %q", err, "no supervisor found for PR #42")
	}
	if _, statErr := os.Stat(e.path); !os.IsNotExist(statErr) {
		t.Errorf("a state file was created (stat err = %v)", statErr)
	}
	e.requireNoStart(t)
}

// An unreadable or undecodable state is named with its path and cause, never
// mistaken for an empty one, and the file stays byte-identical.
func TestResolve_UnreadableStateIsRefusedByteIdentical(t *testing.T) {
	t.Run("undecodable", func(t *testing.T) {
		e := newResolveEnv(t)
		const garbage = `{"schemaVersion":2,"pr":"42","pendingCommentKeys":["discussion:11"`
		if err := os.WriteFile(e.path, []byte(garbage), 0o600); err != nil {
			t.Fatal(err)
		}

		err := Resolve("42", "discussion:11", e.dir, nil)

		e.requireRefused(t, err, reasonStateUnreadable+": "+e.path+": ", []byte(garbage))
		if !errors.Is(err, ErrStateUnreadable) {
			t.Errorf("Resolve err = %v, want errors.Is ErrStateUnreadable", err)
		}
	})
	t.Run("unreadable path", func(t *testing.T) {
		e := newResolveEnv(t)
		if err := os.Mkdir(e.path, 0o700); err != nil {
			t.Fatal(err)
		}

		err := Resolve("42", "discussion:11", e.dir, nil)

		if err == nil || !strings.HasPrefix(err.Error(), reasonStateUnreadable+": "+e.path+": ") {
			t.Fatalf("Resolve err = %v, want %q followed by the path and the cause", err, reasonStateUnreadable)
		}
		if info, statErr := os.Stat(e.path); statErr != nil || !info.IsDir() {
			t.Errorf("state path was replaced (stat err = %v)", statErr)
		}
		e.requireNoStart(t)
	})
}

// Success: the key moves from pending and launched to addressed with a
// human-cli receipt at the recorded revision; everything else (other keys, the
// retry budget, the outstanding launch) is untouched; the supervisor is re-armed
// with the recorded settings.
func TestResolve_RecordsAHumanCLIReceiptAndReArmsWithTheRecordedSettings(t *testing.T) {
	e := newResolveEnv(t)
	writeStateFile(t, e.path, resolveState(0))

	done := captureStdout(t)
	err := Resolve("42", "discussion:11", e.dir, nil)
	out := done()

	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if !strings.Contains(out, "Resolved discussion:11 for PR #42.") {
		t.Errorf("stdout = %q, want the resolved line", out)
	}
	s := mustReadState(t, e.path)
	if want := []string{"comment:2", "discussion:12"}; !reflect.DeepEqual(s.PendingKeys, want) {
		t.Errorf("PendingKeys = %v, want %v", s.PendingKeys, want)
	}
	if want := []string{"comment:2"}; !reflect.DeepEqual(s.LaunchedKeys, want) {
		t.Errorf("LaunchedKeys = %v, want %v", s.LaunchedKeys, want)
	}
	if want := []string{"comment:1", "discussion:11"}; !reflect.DeepEqual(s.AddressedKeys, want) {
		t.Errorf("AddressedKeys = %v, want %v", s.AddressedKeys, want)
	}
	wantReceipt := discussionReceipt{CommentID: 11, Revision: resolveRevB, Outcome: "addressed", ReceiptCommentID: 0, Source: "human-cli"}
	if got := s.DiscussionReceipts["discussion:11"]; got != wantReceipt {
		t.Errorf("receipt = %+v, want %+v", got, wantReceipt)
	}
	if len(s.DiscussionReceipts) != 1 {
		t.Errorf("receipts = %v, want only the resolved key's", s.DiscussionReceipts)
	}
	if !reflect.DeepEqual(s.DiscussionRevisions, resolveState(0).DiscussionRevisions) {
		t.Errorf("DiscussionRevisions = %v, want them unchanged", s.DiscussionRevisions)
	}
	if s.FixAttempts != 2 {
		t.Errorf("FixAttempts = %d, want the retry budget untouched (resolve is not reset)", s.FixAttempts)
	}
	if s.PID != 0 {
		t.Errorf("PID = %d, want 0 for the re-arm", s.PID)
	}

	if len(e.started) != 1 {
		t.Fatalf("supervisor starts = %d, want 1", len(e.started))
	}
	wantArgv := []string{os.Args[0], "babysit", "42", "--agent", "codex", "--interval", "5m0s", "--state-dir", e.dir, "--backend", "tmux", "--session", "work", "--dir", "/repo/work"}
	if !reflect.DeepEqual(e.started[0], wantArgv) {
		t.Errorf("supervisor argv = %q, want %q", e.started[0], wantArgv)
	}
}

// A save that fails after the supervisor was quiesced says so: the key was not
// resolved, nothing was re-armed, and how to re-arm; the cause stays matchable.
// The temp file's path is a directory, which fails the write whatever the uid.
func TestResolve_FailedSaveAfterTheSupervisorWasStoppedSaysSoAndKeepsTheCause(t *testing.T) {
	e := newResolveEnv(t)
	writeStateFile(t, e.path, resolveState(0))
	if err := os.Mkdir(e.path+".tmp", 0o700); err != nil {
		t.Fatal(err)
	}

	err := Resolve("42", "discussion:11", e.dir, nil)

	if err == nil {
		t.Fatal("Resolve: err = nil, want the failed save reported")
	}
	for _, want := range []string{"stopped", "discussion:11 was not resolved", "nothing was re-armed", "cenci babysit 42 --agent codex"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Resolve err = %q, want it to contain %q", err, want)
		}
	}
	var pathErr *os.PathError
	if !errors.As(err, &pathErr) {
		t.Errorf("Resolve err = %v, want the underlying *os.PathError kept for errors.As", err)
	}
	e.requireNoStart(t)
}

// A key a babysit-review receipt left pending because its comment author lacks write
// permission (the launch's trust record does not list it, the worker's `addressed`
// was refused) is the human's to handle: `resolve` clears it like any pending
// discussion key and keeps the launch's trust record as it was.
func TestResolve_ClearsAnUntrustedPendingKeyTheWorkerCouldNotAddress(t *testing.T) {
	e := newResolveEnv(t)
	s := resolveState(0)
	s.ReviewLaunch.TrustedKeys = []string{"discussion:12"}
	s.DiscussionReceipts = map[string]discussionReceipt{
		"discussion:11": {CommentID: 11, Revision: resolveRevB, Outcome: receiptOutcomeBlocked, ReceiptCommentID: 21, Source: receiptSourceReceipt},
	}
	writeStateFile(t, e.path, s)

	done := captureStdout(t)
	err := Resolve("42", "discussion:11", e.dir, nil)
	_ = done()

	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	got := mustReadState(t, e.path)
	if slices.Contains(got.PendingKeys, "discussion:11") || !slices.Contains(got.AddressedKeys, "discussion:11") {
		t.Errorf("pending/addressed = %v/%v, want discussion:11 addressed", got.PendingKeys, got.AddressedKeys)
	}
	if rec := got.DiscussionReceipts["discussion:11"]; rec.Source != receiptSourceHumanCLI || rec.Outcome != receiptOutcomeAddressed {
		t.Errorf("receipt = %+v, want a human-cli addressed record replacing the refused one", rec)
	}
	if got.ReviewLaunch == nil || !slices.Equal(got.ReviewLaunch.TrustedKeys, []string{"discussion:12"}) {
		t.Errorf("ReviewLaunch = %+v, want the outstanding launch (and its trust record) kept", got.ReviewLaunch)
	}
}

// Q&A 12: a stopped state records no agent and the human stopped it on purpose,
// so the resolution is written and nothing is started -- and the agent check, which
// only guards a re-arm, is never consulted.
func TestResolve_StoppedStateIsWrittenAndNeverReArmed(t *testing.T) {
	e := newResolveEnv(t)
	writeStateFile(t, e.path, stoppedState(resolveState(0), "o/r", "42"))
	refusal := func(string) string { t.Error("the agent check ran for a stopped state"); return "refused" }

	done := captureStdout(t)
	err := Resolve("42", "discussion:11", e.dir, refusal)
	out := done()

	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	e.requireNoStart(t)
	if !strings.Contains(out, "Resolved discussion:11 for PR #42") || !strings.Contains(out, "not re-armed") || !strings.Contains(out, "cenci babysit 42 --agent") {
		t.Errorf("stdout = %q, want the resolved line and the re-arm hint", out)
	}
	s := mustReadState(t, e.path)
	if s.Status != "stopped" || s.PID != 0 || s.Agent != "" {
		t.Errorf("status/pid/agent = %q/%d/%q, want a stopped state with no agent kept", s.Status, s.PID, s.Agent)
	}
	if want := []string{"comment:2", "discussion:12"}; !reflect.DeepEqual(s.PendingKeys, want) {
		t.Errorf("PendingKeys = %v, want %v", s.PendingKeys, want)
	}
	if !reflect.DeepEqual(s.AddressedKeys, []string{"comment:1", "discussion:11"}) || s.DiscussionReceipts["discussion:11"].Source != "human-cli" {
		t.Errorf("addressed = %v receipt = %+v, want discussion:11 addressed with a human-cli receipt", s.AddressedKeys, s.DiscussionReceipts["discussion:11"])
	}
}

// A live owned supervisor is verified, SIGTERMed and awaited, its lock removed,
// and only then is the resolution written and a new supervisor started: the old
// one can never save over it.
func TestResolve_LiveOwnedSupervisorIsTerminatedThenReArmed(t *testing.T) {
	e := newResolveEnv(t)
	p := startOwnedFixture(t, false)
	writeStateFile(t, e.path, resolveState(p.pid))
	writeLock(t, e.lock, p.pid)

	var stillOwned, lockGone bool
	var atStart State
	e.onStart = func() {
		stillOwned = processOwned(p.pid, "42")
		_, statErr := os.Stat(e.lock)
		lockGone = os.IsNotExist(statErr)
		atStart = mustReadState(t, e.path)
	}

	done := captureStdout(t)
	err := Resolve("42", "discussion:11", e.dir, nil)
	_ = done()

	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if len(e.started) != 1 {
		t.Fatalf("supervisor starts = %d, want 1", len(e.started))
	}
	if stillOwned || !lockGone {
		t.Errorf("at re-arm: old supervisor still running = %v, old lock removed = %v, want false/true", stillOwned, lockGone)
	}
	if atStart.PID != 0 || !reflect.DeepEqual(atStart.AddressedKeys, []string{"comment:1", "discussion:11"}) {
		t.Errorf("state at re-arm: pid %d addressed %v, want pid 0 with discussion:11 addressed", atStart.PID, atStart.AddressedKeys)
	}
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the old supervisor never exited")
	}
	if status, ok := p.cmd.ProcessState.Sys().(syscall.WaitStatus); !ok || !status.Signaled() || status.Signal() != syscall.SIGTERM {
		t.Errorf("old supervisor exit = %v, want it ended by SIGTERM", p.cmd.ProcessState)
	}
}

// The state is re-read strictly after the supervisor exits: the fixture saves a
// state on SIGTERM in which the supervisor had already accepted a receipt for the
// key. The resolution must apply to that fresh state (another key it moved stays
// moved), the already-addressed key is not recorded a second time, and the
// supervisor is still re-armed.
func TestResolve_UsesTheStateSavedWhileTheSupervisorDied(t *testing.T) {
	e := newResolveEnv(t)
	if !procfsReadable() {
		t.Skip("real ownership check needs a readable procfs")
	}
	staged := filepath.Join(t.TempDir(), "dying-save.json")
	ready := filepath.Join(t.TempDir(), "ready")
	script := `trap 'cp "$3" "$4"; exit 0' TERM; : > "$2"; sleep 30 & wait`
	p := spawnFixture(t, exec.Command("sh", "-c", script, "babysit", "42", ready, staged, e.path))
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("fixture process never became ready")
		}
	}
	before := resolveState(p.pid)
	writeStateFile(t, e.path, before)
	writeLock(t, e.lock, p.pid)

	dying := before
	dying.PendingKeys = []string{"comment:2"}
	dying.LaunchedKeys = []string{"comment:2"}
	dying.AddressedKeys = []string{"comment:1", "discussion:11", "discussion:12"}
	dying.DiscussionReceipts = map[string]discussionReceipt{
		"discussion:11": {CommentID: 11, Revision: resolveRevB, Outcome: "addressed", ReceiptCommentID: 900, Source: "receipt"},
	}
	writeStateFile(t, staged, dying)

	done := captureStdout(t)
	err := Resolve("42", "discussion:11", e.dir, nil)
	out := done()

	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	s := mustReadState(t, e.path)
	if !reflect.DeepEqual(s.AddressedKeys, []string{"comment:1", "discussion:11", "discussion:12"}) || !reflect.DeepEqual(s.PendingKeys, []string{"comment:2"}) {
		t.Errorf("addressed %v pending %v, want the save made while the supervisor died kept", s.AddressedKeys, s.PendingKeys)
	}
	if got := s.DiscussionReceipts["discussion:11"]; got.Source != "receipt" || got.ReceiptCommentID != 900 {
		t.Errorf("receipt = %+v, want the supervisor's own receipt kept, not overwritten", got)
	}
	if !strings.Contains(out, "already") {
		t.Errorf("stdout = %q, want a note that the key was already addressed", out)
	}
	if len(e.started) != 1 {
		t.Errorf("supervisor starts = %d, want the supervisor re-armed", len(e.started))
	}
}

// The agent check guards the re-arm: a refused agent is reported as
// ErrAgentRefused before any signal or write.
func TestResolve_RefusedAgentPrecedesAnySignalOrWrite(t *testing.T) {
	e := newResolveEnv(t)
	p := startOwnedFixture(t, false)
	writeStateFile(t, e.path, resolveState(p.pid))
	writeLock(t, e.lock, p.pid)
	before := readFileBytes(t, e.path)
	refusal := func(agent string) string { return "agent " + agent + " is disabled" }

	err := Resolve("42", "discussion:11", e.dir, refusal)

	if !errors.Is(err, ErrAgentRefused) || err.Error() != "agent codex is disabled" {
		t.Fatalf("Resolve err = %v, want ErrAgentRefused %q", err, "agent codex is disabled")
	}
	if !p.alive() {
		t.Error("the live supervisor was signalled")
	}
	if !bytes.Equal(readFileBytes(t, e.path), before) {
		t.Error("state file changed")
	}
	e.requireNoStart(t)
}

func TestResolve_UnownedPIDRefusesWithStateUnchanged(t *testing.T) {
	e := newResolveEnv(t)
	p := startUnrelatedFixture(t)
	writeStateFile(t, e.path, resolveState(p.pid))
	before := readFileBytes(t, e.path)

	err := Resolve("42", "discussion:11", e.dir, nil)

	e.requireRefused(t, err, resetRefusalText(p.pid), before)
	if !errors.Is(err, ErrSupervisorUnverified) {
		t.Errorf("Resolve err = %v, want errors.Is ErrSupervisorUnverified", err)
	}
	requireStillRunning(t, p)
}

// The resolution is saved before the re-arm, so a re-arm that fails leaves it on
// disk and Resolve names the failure and the manual re-arm.
func TestResolve_ReArmFailureReportsResolvedButNotReArmed(t *testing.T) {
	e := newResolveEnv(t)
	e.startErr = errors.New("spawn failed")
	writeStateFile(t, e.path, resolveState(0))

	done := captureStdout(t)
	err := Resolve("42", "discussion:11", e.dir, nil)
	_ = done()

	const want = "resolved discussion:11 for PR #42 but not re-armed: start supervisor: spawn failed; re-arm with cenci babysit 42 --agent codex"
	if err == nil || err.Error() != want {
		t.Fatalf("Resolve err = %v, want exactly %q", err, want)
	}
	if s := mustReadState(t, e.path); !reflect.DeepEqual(s.AddressedKeys, []string{"comment:1", "discussion:11"}) {
		t.Errorf("AddressedKeys = %v, want the resolution kept on disk", s.AddressedKeys)
	}
}

// Edge case: a pending discussion comment that was deleted holds with
// `review feedback state unknown`, and `resolve` is the documented recovery that
// clears the hold; the next tick is quiet for it and settles the launch.
func TestResolve_ClearsTheDeletedPendingCommentHold(t *testing.T) {
	e := newResolveEnv(t)
	resetGh, resetCommand := execGh, command
	withFleetAutomergeEnabled(t, true)
	var calls [][]string
	withCommands(t, automergeOnResponses(), &calls)
	serveDiscussion(t) // comment 11 was deleted on GitHub
	s := outstandingReviewState()
	s.SchemaVersion = stateSchemaVersion
	tickOK(t, &s)
	if s.AutomergeReason != reasonReviewStateUnknown || !reflect.DeepEqual(s.PendingKeys, []string{"discussion:11"}) {
		t.Fatalf("before resolve: reason %q pending %v, want the %q hold on discussion:11", s.AutomergeReason, s.PendingKeys, reasonReviewStateUnknown)
	}
	writeStateFile(t, e.path, s)
	execGh, command = resetGh, resetCommand

	done := captureStdout(t)
	err := Resolve("42", "discussion:11", e.dir, nil)
	_ = done()
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	after := mustReadState(t, e.path)
	if len(after.PendingKeys) != 0 || !reflect.DeepEqual(after.AddressedKeys, []string{"discussion:11"}) {
		t.Fatalf("resolved state: pending %v addressed %v, want the key addressed", after.PendingKeys, after.AddressedKeys)
	}
	var next [][]string
	withCommands(t, automergeOnResponses(), &next)
	serveDiscussion(t)
	tickOK(t, &after)
	// The comment is still deleted, so the tick prunes the now-addressed key (#1986).
	if after.AutomergeReason == reasonReviewStateUnknown || len(after.PendingKeys) != 0 || len(after.AddressedKeys) != 0 {
		t.Errorf("after resolve: reason %q pending %v addressed %v, want the unknown hold cleared and the deleted key pruned", after.AutomergeReason, after.PendingKeys, after.AddressedKeys)
	}
	if !hasCondition(after.AutomergeConditions, "review", true) {
		t.Errorf("review-stage conditions = %v, want the review stage to pass", after.AutomergeConditions)
	}
	if after.ReviewLaunch != nil {
		t.Errorf("ReviewLaunch = %+v, want the settled launch cleared by the tick", after.ReviewLaunch)
	}
	if countWorkflowLaunches(next, "babysit-review") != 0 {
		t.Error("the next tick relaunched babysit-review for the resolved key")
	}
}

// A resolved key whose comment is edited afterwards reopens: the human resolved
// the revision the supervisor last saw, not the new body.
func TestResolve_AnEditAfterwardsReopensTheKey(t *testing.T) {
	e := newResolveEnv(t)
	s := outstandingReviewState()
	s.SchemaVersion = stateSchemaVersion
	writeStateFile(t, e.path, s)
	done := captureStdout(t)
	err := Resolve("42", "discussion:11", e.dir, nil)
	_ = done()
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	var calls [][]string
	withCommands(t, openPR2(), &calls)
	serveDiscussion(t, humanComment(11, humanBody+" (edited)"))
	after := mustReadState(t, e.path)
	tickOK(t, &after)

	if !reflect.DeepEqual(after.PendingKeys, []string{"discussion:11"}) || len(after.AddressedKeys) != 0 {
		t.Errorf("pending %v addressed %v, want the edited comment pending again", after.PendingKeys, after.AddressedKeys)
	}
}

// -- #1539: `resolve <pr> head:<sha>` ------------------------------------------

var (
	// headHoldSHA is the newest head a head-move hold recorded; headOlderSHA the
	// head an earlier raise recorded before a second raise replaced it;
	// headLaunchSHA the head the launch started from.
	headHoldSHA   = strings.Repeat("d", 40)
	headOlderSHA  = strings.Repeat("e", 40)
	headLaunchSHA = strings.Repeat("a", 40)
	headRaisedAt  = time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)
)

// headMoveState is resolveState with a head-move hold recorded at headHoldSHA.
func headMoveState(pid int) State {
	s := resolveState(pid)
	s.HeadMoveHold = &headMoveHold{HeadSHA: headHoldSHA, LaunchHeadSHA: headLaunchSHA, Nonce: testReviewNonce, RaisedAt: headRaisedAt}
	return s
}

// AC 54: the SHA the hold recorded, on an attended host session, exits 0, clears
// the hold, prints a resolution line and re-arms with the recorded settings; every
// other field (pending keys, the retry budget, the outstanding launch) is untouched.
func TestResolve_HeadWithTheRecordedShaClearsTheHoldAndReArms(t *testing.T) {
	e := newResolveEnv(t)
	writeStateFile(t, e.path, headMoveState(0))

	done := captureStdout(t)
	err := Resolve("42", "head:"+headHoldSHA, e.dir, nil)
	out := done()

	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if want := "Resolved the head-move hold at " + headHoldSHA + " for PR #42."; !strings.Contains(out, want) {
		t.Errorf("stdout = %q, want %q", out, want)
	}
	s := mustReadState(t, e.path)
	if s.HeadMoveHold != nil {
		t.Errorf("HeadMoveHold = %+v, want it cleared", s.HeadMoveHold)
	}
	want := resolveState(0)
	if !reflect.DeepEqual(s.PendingKeys, want.PendingKeys) || !reflect.DeepEqual(s.LaunchedKeys, want.LaunchedKeys) || len(s.AddressedKeys) != len(want.AddressedKeys) {
		t.Errorf("pending/launched/addressed = %v/%v/%v, want the feedback keys untouched", s.PendingKeys, s.LaunchedKeys, s.AddressedKeys)
	}
	if s.FixAttempts != 2 {
		t.Errorf("FixAttempts = %d, want the retry budget untouched (resolve is not reset)", s.FixAttempts)
	}
	if s.ReviewLaunch == nil || s.ReviewLaunch.Nonce != testReviewNonce {
		t.Errorf("ReviewLaunch = %+v, want the outstanding launch kept", s.ReviewLaunch)
	}
	if s.PID != 0 {
		t.Errorf("PID = %d, want 0 for the re-arm", s.PID)
	}
	if len(e.started) != 1 {
		t.Fatalf("supervisor starts = %d, want 1", len(e.started))
	}
	wantArgv := []string{os.Args[0], "babysit", "42", "--agent", "codex", "--interval", "5m0s", "--state-dir", e.dir, "--backend", "tmux", "--session", "work", "--dir", "/repo/work"}
	if !reflect.DeepEqual(e.started[0], wantArgv) {
		t.Errorf("supervisor argv = %q, want %q", e.started[0], wantArgv)
	}
}

// A 64-hex (SHA-256 object format) head is accepted the same way.
func TestResolve_HeadAcceptsASixtyFourCharacterRecordedSha(t *testing.T) {
	e := newResolveEnv(t)
	sha := strings.Repeat("9", 64)
	s := headMoveState(0)
	s.HeadMoveHold.HeadSHA = sha
	writeStateFile(t, e.path, s)

	done := captureStdout(t)
	err := Resolve("42", "head:"+sha, e.dir, nil)
	_ = done()

	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got := mustReadState(t, e.path); got.HeadMoveHold != nil {
		t.Errorf("HeadMoveHold = %+v, want it cleared", got.HeadMoveHold)
	}
}

// AC 54: after the resolve the next tick no longer holds with `head moved during
// untrusted review launch`. The first tick proves the fixture really is held.
func TestResolve_HeadNextTickIsNotHeldOnTheHeadMove(t *testing.T) {
	e := newResolveEnv(t)
	resetGh, resetCommand := execGh, command
	withFleetAutomergeEnabled(t, true)
	var calls [][]string
	withCommands(t, automergeOnResponses(), &calls)
	serveDiscussion(t)
	s := reviewState()
	s.SchemaVersion = stateSchemaVersion
	s.HeadMoveHold = &headMoveHold{HeadSHA: headHoldSHA, LaunchHeadSHA: headLaunchSHA, Nonce: testReviewNonce, RaisedAt: headRaisedAt}
	tickOK(t, &s)
	if s.AutomergeReason != reasonHeadMovedUntrustedReview {
		t.Fatalf("before resolve: reason %q, want %q", s.AutomergeReason, reasonHeadMovedUntrustedReview)
	}
	writeStateFile(t, e.path, s)
	execGh, command = resetGh, resetCommand

	done := captureStdout(t)
	err := Resolve("42", "head:"+headHoldSHA, e.dir, nil)
	_ = done()
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	var next [][]string
	withCommands(t, automergeOnResponses(), &next)
	serveDiscussion(t)
	after := mustReadState(t, e.path)
	tickOK(t, &after)
	if after.AutomergeReason == reasonHeadMovedUntrustedReview {
		t.Errorf("after resolve: reason %q, want the head-move hold gone", after.AutomergeReason)
	}
	if after.HeadMoveHold != nil {
		t.Errorf("after resolve: HeadMoveHold = %+v, want it still cleared", after.HeadMoveHold)
	}
}

// A stopped state is written, never re-armed, and says so: the hold is cleared
// and the agent check (which only guards a re-arm) is never consulted.
func TestResolve_HeadOnAStoppedStateClearsTheHoldAndNeverReArms(t *testing.T) {
	e := newResolveEnv(t)
	writeStateFile(t, e.path, stoppedState(headMoveState(0), "o/r", "42"))
	refusal := func(string) string { t.Error("the agent check ran for a stopped state"); return "refused" }

	done := captureStdout(t)
	err := Resolve("42", "head:"+headHoldSHA, e.dir, refusal)
	out := done()

	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	e.requireNoStart(t)
	for _, want := range []string{"Resolved the head-move hold at " + headHoldSHA + " for PR #42", "not re-armed", "cenci babysit 42 --agent"} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout = %q, want it to contain %q", out, want)
		}
	}
	s := mustReadState(t, e.path)
	if s.Status != "stopped" || s.HeadMoveHold != nil {
		t.Errorf("status/hold = %q/%+v, want a stopped state with the hold cleared", s.Status, s.HeadMoveHold)
	}
}

// AC 55: a SHA other than the recorded one exits 1, naming the recorded head, with
// the state byte-identical and nothing started.
func TestResolve_HeadRefusesAShaThatIsNotTheRecordedHead(t *testing.T) {
	e := newResolveEnv(t)
	writeStateFile(t, e.path, headMoveState(0))
	before := readFileBytes(t, e.path)
	other := strings.Repeat("c", 40)

	err := Resolve("42", "head:"+other, e.dir, nil)

	e.requireRefused(t, err, "not resolved", before)
	if !strings.Contains(err.Error(), headHoldSHA) || !strings.Contains(err.Error(), "head:"+headHoldSHA) {
		t.Errorf("Resolve err = %q, want it to name the recorded head and the command that resolves it", err)
	}
}

// A second raise replaced the recorded head with the newer one, so a resolve that
// names the older head exits 1 and only the newest head resolves.
func TestResolve_HeadRefusesTheOlderShaAfterASecondRaiseReplacedTheHead(t *testing.T) {
	e := newResolveEnv(t)
	s := headMoveState(0)
	s.HeadMoveHold.HeadSHA, s.HeadMoveHold.LaunchHeadSHA = headHoldSHA, headOlderSHA
	writeStateFile(t, e.path, s)
	before := readFileBytes(t, e.path)

	err := Resolve("42", "head:"+headOlderSHA, e.dir, nil)

	e.requireRefused(t, err, "not resolved", before)
	if !strings.Contains(err.Error(), headHoldSHA) {
		t.Errorf("Resolve err = %q, want it to name the newest recorded head %s", err, headHoldSHA)
	}
}

// AC 55: with no head-move hold recorded there is nothing to resolve.
func TestResolve_HeadRefusesWhenNoHoldIsRecorded(t *testing.T) {
	e := newResolveEnv(t)
	writeStateFile(t, e.path, resolveState(0))
	before := readFileBytes(t, e.path)

	err := Resolve("42", "head:"+headHoldSHA, e.dir, nil)

	e.requireRefused(t, err, "no head-move hold is recorded for PR #42", before)
}

// AC 55: the same three environment refusals as `discussion:` apply to `head:`,
// each leaving the state file byte-identical.
func TestResolve_HeadRefusesInASandboxAnUnattendedSessionAndASupervisor(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
		want string
	}{
		{"CENCI_SANDBOX=1", map[string]string{"CENCI_SANDBOX": "1"}, "runs on the host"},
		{"CENCI_ATTENDED=0", map[string]string{"CENCI_ATTENDED": "0"}, "CENCI_ATTENDED=0"},
		{"CENCI_BABYSIT_SUPERVISOR set", map[string]string{"CENCI_BABYSIT_SUPERVISOR": "1"}, "inside a babysit supervisor"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newResolveEnv(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			writeStateFile(t, e.path, headMoveState(0))
			before := readFileBytes(t, e.path)

			err := Resolve("42", "head:"+headHoldSHA, e.dir, nil)

			e.requireRefused(t, err, tc.want, before)
			if after := mustReadState(t, e.path); after.HeadMoveHold == nil {
				t.Error("the refused resolve cleared the hold")
			}
		})
	}
}

// AC 55: a `head:` value that is not 40 or 64 lowercase hex characters is a usage
// error (the CLI's exit 2), shared by ValidResolveKey and Resolve, with the state
// byte-identical.
func TestResolve_HeadKeyShapeIsFortyOrSixtyFourLowercaseHex(t *testing.T) {
	valid := []string{"head:" + strings.Repeat("a", 40), "head:" + strings.Repeat("0", 64)}
	invalid := map[string]string{
		"empty":         "head:",
		"too short":     "head:abc123",
		"39 characters": "head:" + strings.Repeat("a", 39),
		"41 characters": "head:" + strings.Repeat("a", 41),
		"63 characters": "head:" + strings.Repeat("a", 63),
		"65 characters": "head:" + strings.Repeat("a", 65),
		"uppercase hex": "head:" + strings.Repeat("A", 40),
		"non-hex":       "head:" + strings.Repeat("g", 40),
		"padded":        "head: " + strings.Repeat("a", 40),
	}
	for _, key := range valid {
		if !ValidResolveKey(key) {
			t.Errorf("ValidResolveKey(%q) = false, want true", key)
		}
	}
	for name, key := range invalid {
		t.Run(name, func(t *testing.T) {
			if ValidResolveKey(key) {
				t.Errorf("ValidResolveKey(%q) = true, want false", key)
			}
			e := newResolveEnv(t)
			writeStateFile(t, e.path, headMoveState(0))
			before := readFileBytes(t, e.path)

			err := Resolve("42", key, e.dir, nil)

			if !errors.Is(err, ErrResolveUsage) {
				t.Fatalf("Resolve(%q) err = %v, want errors.Is ErrResolveUsage", key, err)
			}
			if !bytes.Equal(readFileBytes(t, e.path), before) {
				t.Error("state file changed")
			}
			e.requireNoStart(t)
		})
	}
}

// The recorded head is re-checked once the supervisor is quiesced: it saved a newer
// head while it was dying, so a resolve naming the head the human reviewed is
// refused, the newer hold is kept, and the stopped supervisor is not re-armed.
func TestResolve_HeadRechecksTheHoldAfterTheSupervisorDied(t *testing.T) {
	e := newResolveEnv(t)
	if !procfsReadable() {
		t.Skip("real ownership check needs a readable procfs")
	}
	staged := filepath.Join(t.TempDir(), "dying-save.json")
	ready := filepath.Join(t.TempDir(), "ready")
	script := `trap 'cp "$3" "$4"; exit 0' TERM; : > "$2"; sleep 30 & wait`
	p := spawnFixture(t, exec.Command("sh", "-c", script, "babysit", "42", ready, staged, e.path))
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("fixture process never became ready")
		}
	}
	writeStateFile(t, e.path, headMoveState(p.pid))
	writeLock(t, e.lock, p.pid)

	dying := headMoveState(p.pid)
	dying.HeadMoveHold.HeadSHA = headOlderSHA
	writeStateFile(t, staged, dying)

	err := Resolve("42", "head:"+headHoldSHA, e.dir, nil)

	if err == nil || !strings.Contains(err.Error(), "not resolved") || !strings.Contains(err.Error(), headOlderSHA) {
		t.Fatalf("Resolve err = %v, want a refusal naming the head saved while the supervisor died (%s)", err, headOlderSHA)
	}
	if s := mustReadState(t, e.path); s.HeadMoveHold == nil || s.HeadMoveHold.HeadSHA != headOlderSHA {
		t.Errorf("HeadMoveHold = %+v, want the hold the supervisor saved kept", s.HeadMoveHold)
	}
	e.requireNoStart(t)
}

// -- #2070: the recorded start, the real `ps` and the lock text ----------------

func TestResolve_AStatePIDIsSignalledOnlyWhenItsRecordedStartMatches(t *testing.T) {
	t.Run("a matching start is terminated", func(t *testing.T) {
		e := newResolveEnv(t)
		p := startOwnedFixture(t, false)
		e.seedPID(t, resolveState(p.pid), p, procOf(p.pid).Start)

		done := captureStdout(t)
		err := Resolve("42", "discussion:11", e.dir, nil)
		_ = done()

		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		requireExited(t, p)
		if len(e.started) != 1 {
			t.Errorf("supervisor starts = %d, want 1", len(e.started))
		}
	})

	t.Run("a differing start is refused", func(t *testing.T) {
		e := newResolveEnv(t)
		p := startOwnedFixture(t, false)
		e.seedPID(t, resolveState(p.pid), p, otherStart(p))
		stateBefore, lockBefore := readFileBytes(t, e.path), readFileBytes(t, e.lock)

		done := captureStdout(t)
		err := Resolve("42", "discussion:11", e.dir, nil)
		_ = done()

		e.requireUnverified(t, err, p, stateBefore, lockBefore)
	})
}

// Each key kind's own write records neither pid nor start. The re-arm is refused before
// it writes anything (an unreadable record), so the file is the one the resolve saved.
func TestResolve_LeavesNoRecordedStartBehind(t *testing.T) {
	for _, tc := range []struct {
		key   string
		state func(pid int) State
	}{
		{"discussion:11", resolveState},
		{"comment:2", actorHeldResolveState},
		{"head:" + headHoldSHA, headMoveState},
	} {
		t.Run(tc.key, func(t *testing.T) {
			e := newResolveEnv(t)
			writeStateWithStart(t, e.path, tc.state(deadPID(t)), "123")
			writeUnreadableRecord(t, &armEnv{t: t, dir: e.dir})

			doneErr := captureStderr(t)
			done := captureStdout(t)
			err := Resolve("42", tc.key, e.dir, nil)
			_, _ = done(), doneErr()

			if err == nil || !strings.Contains(err.Error(), "not re-armed") {
				t.Fatalf("Resolve err = %v, want the re-arm refused", err)
			}
			requireNoRecordedPID(t, e.path)
		})
	}
}

func TestResolve_WithoutProcfsTheInstalledPSDecidesWhichStatePIDIsSignalled(t *testing.T) {
	t.Run("a supervisor is terminated", func(t *testing.T) {
		e := newResolveEnv(t)
		p := startOwnedFixture(t, false)
		useRealPS(t)
		e.seedPID(t, resolveState(p.pid), p, procOf(p.pid).Start)

		done := captureStdout(t)
		err := Resolve("42", "discussion:11", e.dir, nil)
		_ = done()

		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		requireExited(t, p)
		if len(e.started) != 1 {
			t.Errorf("supervisor starts = %d, want 1", len(e.started))
		}
	})

	t.Run("an unrelated process is refused", func(t *testing.T) {
		e := newResolveEnv(t)
		p := startUnrelatedFixture(t)
		useRealPS(t)
		e.seedPID(t, resolveState(p.pid), p, procOf(p.pid).Start)
		stateBefore, lockBefore := readFileBytes(t, e.path), readFileBytes(t, e.lock)

		done := captureStdout(t)
		err := Resolve("42", "discussion:11", e.dir, nil)
		_ = done()

		e.requireUnverified(t, err, p, stateBefore, lockBefore)
	})
}

func TestResolve_WithNoStatePIDTheLockRefusalSaysWhy(t *testing.T) {
	t.Run("an empty lock", func(t *testing.T) {
		e := newResolveEnv(t)
		writeStateFile(t, e.path, resolveState(0))
		if err := os.WriteFile(e.lock, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		before := readFileBytes(t, e.path)

		err := Resolve("42", "discussion:11", e.dir, nil)

		e.requireRefused(t, err, "supervisor already running for PR #42 (the lock file is empty)", before)
	})

	t.Run("an unreadable lock keeps the read error", func(t *testing.T) {
		e := newResolveEnv(t)
		writeStateFile(t, e.path, resolveState(0))
		// A directory fails the read whatever the uid.
		if err := os.Mkdir(e.lock, 0o700); err != nil {
			t.Fatal(err)
		}
		_, readErr := os.ReadFile(e.lock)
		before := readFileBytes(t, e.path)

		err := Resolve("42", "discussion:11", e.dir, nil)

		e.requireRefused(t, err, fmt.Sprintf("supervisor already running for PR #42 (the lock file could not be read: %v)", readErr), before)
		if !errors.Is(err, syscall.EISDIR) {
			t.Errorf("Resolve err = %v, want errors.Is the OS error", err)
		}
	})
}

// -- Reset on a stopped state --------------------------------------------------

// A stopped state records no agent and no budget, so a reset has nothing to zero
// and no settings to re-arm with: it refuses with the re-arm hint, changing and
// starting nothing.
func TestReset_RefusesAStoppedStateWithAReArmHint(t *testing.T) {
	e := newResetEnv(t)
	writeStateFile(t, e.path, stoppedState(resolveState(0), "o/r", "42"))
	before := readFileBytes(t, e.path)

	err := Reset("42", e.dir, nil)

	if err == nil || !strings.Contains(err.Error(), "PR #42 is stopped") || !strings.Contains(err.Error(), "cenci babysit 42 --agent") {
		t.Fatalf("Reset err = %v, want a stopped refusal with the re-arm hint", err)
	}
	if !bytes.Equal(readFileBytes(t, e.path), before) {
		t.Error("state file changed")
	}
	e.requireNoStart(t)
}
