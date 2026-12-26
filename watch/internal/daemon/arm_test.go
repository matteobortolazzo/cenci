package daemon

// Ticket #1094: daemon-side validation of a forwarded babysit-arm request,
// behind the injectable armSpawn seam (mirroring closeGuard/killer/reaper).
// d.armSpawn and d.handleArmRequest don't exist yet; this file is expected
// to fail to compile until Phase 4 adds arm.go.

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"strings"
	"testing"
	"time"

	tmuxfe "github.com/matteobortolazzo/cenci/watch/v2/internal/frontend/tmux"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux/tmuxtest"
)

// captureLog redirects the standard logger's output into a buffer for the
// duration of the test and restores the original output in t.Cleanup,
// mirroring pkg/watch/socket_test.go's helper of the same name.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	orig := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(orig) })
	return &buf
}

// recordingArmSpawn is a call-recording fake for the injectable armSpawn
// seam (#1094), mirroring the package's existing fakeKiller/countingGuard
// pattern: it records every validated request handed to it and returns a
// scripted response, so tests can assert both "never invoked on a rejected
// request" and "ack/nack passthrough" without any real host resolution.
type recordingArmSpawn struct {
	calls []ipc.ArmRequest
	resp  ipc.ArmResponse
}

func (s *recordingArmSpawn) spawn(req ipc.ArmRequest) ipc.ArmResponse {
	s.calls = append(s.calls, req)
	return s.resp
}

// armTestLaunchID is the fixed, well-formed launch ID (32 lowercase hex, the
// sandbox.ValidLaunchID contract) every valid test request carries (#1135).
const armTestLaunchID = "0123456789abcdef0123456789abcdef"

func validArmRequest() ipc.ArmRequest {
	return ipc.ArmRequest{PR: "42", Repo: "o/r", Agent: "claude", Interval: 15 * time.Minute, TmuxPane: "%3", LaunchID: armTestLaunchID}
}

// editedArmRequest is validArmRequest with f applied, for table rows.
func editedArmRequest(f func(*ipc.ArmRequest)) ipc.ArmRequest {
	req := validArmRequest()
	f(&req)
	return req
}

// -- validation: launch_id must be a well-formed launch ID (#1135) ----------

// TestHandleArmRequest_InvalidLaunchIDRejectedWithoutInvokingSpawn covers the
// shape half of the launch binding: a non-empty malformed launch_id nacks with
// the generic ReasonArmLaunchUnverified, with or without a tmux pane, before the
// spawn seam -- so before any tmux, runtime or git call -- and the rejected
// value never reaches the verbose log. An absent launch_id has its own reason
// (TestHandleArmRequest_AbsentIdentityRefusedWithItsOwnReason).
func TestHandleArmRequest_InvalidLaunchIDRejectedWithoutInvokingSpawn(t *testing.T) {
	for _, pane := range []string{"%3", ""} {
		for _, id := range []string{
			"0123456789ABCDEF0123456789ABCDEF",  // upper case
			"0123456789abcdef0123456789abcde",   // 31 chars
			"0123456789abcdef0123456789abcdef0", // 33 chars
			"zzzz456789abcdef0123456789abcdef",  // non-hex
			"__MALFORMED__",
		} {
			t.Run(fmt.Sprintf("pane %q id %q", pane, id), func(t *testing.T) {
				spawn := &recordingArmSpawn{resp: ipc.ArmResponse{OK: true}}
				d := newTestDaemon(&tmuxtest.MockClient{})
				d.armSpawn = spawn.spawn
				d.cfg.Verbose = true
				buf := captureLog(t)

				req := validArmRequest()
				req.TmuxPane, req.LaunchID = pane, id
				resp := d.handleArmRequest(req)

				if resp != nack(ReasonArmLaunchUnverified) {
					t.Errorf("resp = %+v, want a refused {OK:false Reason:%q}", resp, ReasonArmLaunchUnverified)
				}
				if len(spawn.calls) != 0 {
					t.Errorf("armSpawn calls = %d, want 0 -- the launch_id shape check must fail closed before the spawn seam", len(spawn.calls))
				}
				if buf.Len() == 0 {
					t.Error("verbose log is empty, want the reject branch to log")
				}
				if strings.Contains(buf.String(), id) {
					t.Errorf("log = %q echoes the rejected launch_id", buf.String())
				}
			})
		}
	}
}

// -- validation: an absent launch_id names its cause (#1601) ------------------

// TestHandleArmRequest_AbsentIdentityRefusedWithItsOwnReason pins the wire text
// that names a cause and a recovery. Clients relay it verbatim, so the literal
// text is the contract. An empty pane changes nothing about it.
func TestHandleArmRequest_AbsentIdentityRefusedWithItsOwnReason(t *testing.T) {
	const missingIdentity = "arm request carried no sandbox launch identity; run cenci update on the host, relaunch this sandbox, then arm again"
	for _, pane := range []string{"%3", ""} {
		t.Run(fmt.Sprintf("pane %q", pane), func(t *testing.T) {
			spawn := &recordingArmSpawn{resp: ipc.ArmResponse{OK: true}}
			d := newTestDaemon(&tmuxtest.MockClient{})
			d.armSpawn = spawn.spawn
			d.cfg.Verbose = true
			buf := captureLog(t)

			resp := d.handleArmRequest(editedArmRequest(func(r *ipc.ArmRequest) { r.TmuxPane, r.LaunchID = pane, "" }))

			if want := nack(missingIdentity); resp != want {
				t.Errorf("resp = %+v, want %+v", resp, want)
			}
			if len(spawn.calls) != 0 {
				t.Errorf("armSpawn calls = %d, want 0: a refusal never reaches the spawn seam", len(spawn.calls))
			}
			if buf.Len() == 0 {
				t.Error("verbose log is empty, want the reject branch to log")
			}
		})
	}
}

// #1682 P68: a request with a non-empty pane is judged by the pane alone. A
// malformed pane, or a well-formed one that fails its binding, is refused and the
// run record (which would match) is never consulted.
func TestHandleArmRequest_PaneFailureNeverFallsBackToTheRunRecord(t *testing.T) {
	for _, tc := range []struct{ name, pane, want string }{
		{"malformed pane", "not-a-pane-id", ReasonInvalidTmuxPane},
		{"gone pane", "%3", ReasonArmPaneUnresolvable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newArmSpawnTestDaemon()
			d.armSpawn = d.hostArmSpawn
			calls := installArmSeams(t, failingPane(errArmPaneGone), fixedRepoDir("/repo"), okStart())
			lookups := 0
			d.babysitLaunchLookup = func(context.Context, string) (refinerun.LaunchMatch, error) {
				lookups++
				return refinerun.LaunchMatch{Matched: true, Repo: "o/r", Container: armTestContainer, Runtime: armTestRuntime}, nil
			}

			resp := d.handleArmRequest(editedArmRequest(func(r *ipc.ArmRequest) { r.TmuxPane = tc.pane }))

			if resp != nack(tc.want) {
				t.Errorf("resp = %+v, want %+v", resp, nack(tc.want))
			}
			if s := calls.start.Load(); lookups != 0 || s != 0 {
				t.Errorf("record lookups = %d, starts = %d, want 0 and 0", lookups, s)
			}
		})
	}
}

// TestHandleArmRequest_RefusalPrecedence pins which reason wins when a request is
// wrong in more than one way: the PR, repo and agent checks come before the
// missing launch identity, and a malformed non-empty pane keeps its own reason
// whatever the launch_id.
func TestHandleArmRequest_RefusalPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name string
		req  ipc.ArmRequest
		want string
	}{
		{"malformed pane, valid launch ID", editedArmRequest(func(r *ipc.ArmRequest) { r.TmuxPane = "not-a-pane-id" }), ReasonInvalidTmuxPane},
		{"malformed pane, no launch ID", editedArmRequest(func(r *ipc.ArmRequest) { r.TmuxPane, r.LaunchID = "not-a-pane-id", "" }), ReasonInvalidTmuxPane},
		{"malformed pane, malformed launch ID", editedArmRequest(func(r *ipc.ArmRequest) { r.TmuxPane, r.LaunchID = "not-a-pane-id", "__MALFORMED__" }), ReasonInvalidTmuxPane},
		{"bad PR, no launch ID", editedArmRequest(func(r *ipc.ArmRequest) { r.PR, r.LaunchID = "abc", "" }), ReasonInvalidPR},
		{"bad repo, no launch ID", editedArmRequest(func(r *ipc.ArmRequest) { r.Repo, r.LaunchID = "not-owner-repo-shaped", "" }), ReasonInvalidRepo},
		{"bad agent, no launch ID", editedArmRequest(func(r *ipc.ArmRequest) { r.Agent, r.LaunchID = "not-a-real-agent", "" }), ReasonInvalidAgent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spawn := &recordingArmSpawn{resp: ipc.ArmResponse{OK: true}}
			d := newTestDaemon(&tmuxtest.MockClient{})
			d.armSpawn = spawn.spawn

			resp := d.handleArmRequest(tc.req)

			if want := nack(tc.want); resp != want {
				t.Errorf("resp = %+v, want %+v", resp, want)
			}
			if len(spawn.calls) != 0 {
				t.Errorf("armSpawn calls = %d, want 0: a refusal never reaches the spawn seam", len(spawn.calls))
			}
		})
	}
}

func TestHandleArmRequest_DisabledOpenCodeNeverSpawns(t *testing.T) {
	spawn := &recordingArmSpawn{resp: ipc.ArmResponse{OK: true}}
	d := newTestDaemon(&tmuxtest.MockClient{})
	d.armSpawn = spawn.spawn
	req := validArmRequest()
	req.Agent = "opencode"
	resp := d.handleArmRequest(req)
	if resp.OK || !strings.Contains(resp.Reason, "OpenCode is temporarily disabled") || len(spawn.calls) != 0 {
		t.Fatalf("disabled arm must nack without spawn: %+v, calls=%+v", resp, spawn.calls)
	}
}

// -- validation: PR must be a positive integer -------------------------------

// TestHandleArmRequest_InvalidPRRejectedWithoutInvokingSpawn covers the
// ticket's fail-closed decision: a PR that isn't a positive integer (zero,
// negative, non-numeric, empty) must nack without ever invoking the spawn
// seam, and every such malformed PR shares one stable reason.
func TestHandleArmRequest_InvalidPRRejectedWithoutInvokingSpawn(t *testing.T) {
	spawn := &recordingArmSpawn{resp: ipc.ArmResponse{OK: true}}
	d := newTestDaemon(&tmuxtest.MockClient{})
	d.armSpawn = spawn.spawn

	var reasons []string
	for _, pr := range []string{"0", "-5", "abc", ""} {
		req := validArmRequest()
		req.PR = pr
		resp := d.handleArmRequest(req)
		if resp.OK {
			t.Errorf("PR=%q: resp.OK = true, want a nack for a non-positive-integer PR", pr)
		}
		if resp.Reason == "" {
			t.Errorf("PR=%q: resp.Reason is empty, want a stable nack reason", pr)
		}
		reasons = append(reasons, resp.Reason)
	}
	for i := 1; i < len(reasons); i++ {
		if reasons[i] != reasons[0] {
			t.Errorf("invalid-PR reasons = %v, want every non-positive-integer PR to share one stable reason", reasons)
		}
	}
	if len(spawn.calls) != 0 {
		t.Fatalf("armSpawn calls = %d, want 0 -- validation must fail closed before invoking the spawn seam", len(spawn.calls))
	}
}

// -- validation: repo must be owner/repo-shaped ------------------------------

// TestHandleArmRequest_InvalidRepoRejectedWithoutInvokingSpawn covers the
// repo-shape half of the validation gate: anything that isn't a single
// "owner/repo" pair shaped like GitHub's own owner/repo charset must nack
// without invoking the spawn seam, sharing one stable reason distinct from
// the PR-validation reason. Includes regression cases for the tightened
// charset (#1094 security review): "../.." and a leading-dash owner segment
// must not slip through a merely "one non-slash segment, slash, one more
// non-slash segment" shape check, and an embedded space must not either.
func TestHandleArmRequest_InvalidRepoRejectedWithoutInvokingSpawn(t *testing.T) {
	spawn := &recordingArmSpawn{resp: ipc.ArmResponse{OK: true}}
	d := newTestDaemon(&tmuxtest.MockClient{})
	d.armSpawn = spawn.spawn

	var reasons []string
	for _, repo := range []string{"norepoowner", "o/r/extra", "", "/r", "o/", "../..", "-x/y", "a b/c"} {
		req := validArmRequest()
		req.Repo = repo
		resp := d.handleArmRequest(req)
		if resp.OK {
			t.Errorf("Repo=%q: resp.OK = true, want a nack for a non-owner/repo-shaped repo", repo)
		}
		if resp.Reason == "" {
			t.Errorf("Repo=%q: resp.Reason is empty, want a stable nack reason", repo)
		}
		reasons = append(reasons, resp.Reason)
	}
	for i := 1; i < len(reasons); i++ {
		if reasons[i] != reasons[0] {
			t.Errorf("invalid-repo reasons = %v, want every malformed repo to share one stable reason", reasons)
		}
	}
	if len(spawn.calls) != 0 {
		t.Fatalf("armSpawn calls = %d, want 0 -- validation must fail closed before invoking the spawn seam", len(spawn.calls))
	}
}

// -- validation: agent must be in the closed set -----------------------------

// TestHandleArmRequest_InvalidAgentRejectedWithoutInvokingSpawn covers
// auto-adopted answer #5: an agent outside parseBabysitArgs' closed set
// (claude, codex, opencode) must nack without invoking the spawn seam.
func TestHandleArmRequest_InvalidAgentRejectedWithoutInvokingSpawn(t *testing.T) {
	spawn := &recordingArmSpawn{resp: ipc.ArmResponse{OK: true}}
	d := newTestDaemon(&tmuxtest.MockClient{})
	d.armSpawn = spawn.spawn

	req := validArmRequest()
	req.Agent = "not-a-real-agent"
	resp := d.handleArmRequest(req)
	if resp.OK {
		t.Error("resp.OK = true, want a nack for an agent outside the closed set")
	}
	if resp.Reason == "" {
		t.Error("resp.Reason is empty, want a stable nack reason")
	}
	if len(spawn.calls) != 0 {
		t.Fatalf("armSpawn calls = %d, want 0 -- validation must fail closed before invoking the spawn seam", len(spawn.calls))
	}
}

// -- validation: interval must be within [1m, 1h] ----------------------------

// TestHandleArmRequest_IntervalOutOfBoundsRejectedWithoutInvokingSpawn covers
// the daemon's own bound check on the container-supplied Interval (#1094
// security review): the daemon's validation gate must not forward an
// out-of-bounds duration to armSpawn and rely solely on babysit.Run's
// downstream clamping. Zero, negative, and just-outside-each-bound values
// must all nack without invoking the spawn seam.
func TestHandleArmRequest_IntervalOutOfBoundsRejectedWithoutInvokingSpawn(t *testing.T) {
	spawn := &recordingArmSpawn{resp: ipc.ArmResponse{OK: true}}
	d := newTestDaemon(&tmuxtest.MockClient{})
	d.armSpawn = spawn.spawn

	var reasons []string
	for _, interval := range []time.Duration{
		0,
		-time.Minute,
		time.Minute - time.Nanosecond, // just under the 1m lower bound
		time.Hour + time.Nanosecond,   // just over the 1h upper bound
	} {
		req := validArmRequest()
		req.Interval = interval
		resp := d.handleArmRequest(req)
		if resp.OK {
			t.Errorf("Interval=%v: resp.OK = true, want a nack for an out-of-bounds interval", interval)
		}
		if resp.Reason == "" {
			t.Errorf("Interval=%v: resp.Reason is empty, want a stable nack reason", interval)
		}
		reasons = append(reasons, resp.Reason)
	}
	for i := 1; i < len(reasons); i++ {
		if reasons[i] != reasons[0] {
			t.Errorf("invalid-interval reasons = %v, want every out-of-bounds interval to share one stable reason", reasons)
		}
	}
	if len(spawn.calls) != 0 {
		t.Fatalf("armSpawn calls = %d, want 0 -- validation must fail closed before invoking the spawn seam", len(spawn.calls))
	}
}

// TestHandleArmRequest_IntervalAtBoundsAccepted covers the inclusive edges of
// the [1m, 1h] interval bound: exactly 1 minute and exactly 1 hour must both
// pass validation and reach the spawn seam.
func TestHandleArmRequest_IntervalAtBoundsAccepted(t *testing.T) {
	for _, interval := range []time.Duration{time.Minute, time.Hour} {
		spawn := &recordingArmSpawn{resp: ipc.ArmResponse{OK: true}}
		d := newTestDaemon(&tmuxtest.MockClient{})
		d.armSpawn = spawn.spawn

		req := validArmRequest()
		req.Interval = interval
		resp := d.handleArmRequest(req)
		if !resp.OK {
			t.Errorf("Interval=%v: resp.OK = false (reason %q), want an ack -- bounds are inclusive", interval, resp.Reason)
		}
		if len(spawn.calls) != 1 {
			t.Errorf("Interval=%v: armSpawn calls = %d, want exactly 1", interval, len(spawn.calls))
		}
	}
}

// -- validation: tmux pane must match tmux's pane-id grammar -----------------

// TestHandleArmRequest_InvalidTmuxPaneRejectedWithoutInvokingSpawn covers the
// container->host trust-boundary crossing TmuxPane makes (#1094 security
// review): a non-empty pane ID that doesn't match tmux's own "%<digits>" grammar
// must nack without invoking the spawn seam -- a missing "%" and a
// "session:window.pane" form must both be rejected. An empty pane is valid: a
// paneless launch (#1682).
func TestHandleArmRequest_InvalidTmuxPaneRejectedWithoutInvokingSpawn(t *testing.T) {
	spawn := &recordingArmSpawn{resp: ipc.ArmResponse{OK: true}}
	d := newTestDaemon(&tmuxtest.MockClient{})
	d.armSpawn = spawn.spawn

	var reasons []string
	for _, pane := range []string{"3", "session:window.pane"} {
		req := validArmRequest()
		req.TmuxPane = pane
		resp := d.handleArmRequest(req)
		if resp.OK {
			t.Errorf("TmuxPane=%q: resp.OK = true, want a nack for a non-pane-id-shaped tmux pane", pane)
		}
		if resp.Reason == "" {
			t.Errorf("TmuxPane=%q: resp.Reason is empty, want a stable nack reason", pane)
		}
		reasons = append(reasons, resp.Reason)
	}
	for i := 1; i < len(reasons); i++ {
		if reasons[i] != reasons[0] {
			t.Errorf("invalid-tmux-pane reasons = %v, want every malformed pane to share one stable reason", reasons)
		}
	}
	if len(spawn.calls) != 0 {
		t.Fatalf("armSpawn calls = %d, want 0 -- validation must fail closed before invoking the spawn seam", len(spawn.calls))
	}
}

// TestHandleArmRequest_ValidTmuxPaneAccepted covers the accept side of the
// tmux pane-id grammar: single- and multi-digit pane IDs must both pass
// validation and reach the spawn seam.
func TestHandleArmRequest_ValidTmuxPaneAccepted(t *testing.T) {
	for _, pane := range []string{"%0", "%12"} {
		spawn := &recordingArmSpawn{resp: ipc.ArmResponse{OK: true}}
		d := newTestDaemon(&tmuxtest.MockClient{})
		d.armSpawn = spawn.spawn

		req := validArmRequest()
		req.TmuxPane = pane
		resp := d.handleArmRequest(req)
		if !resp.OK {
			t.Errorf("TmuxPane=%q: resp.OK = false (reason %q), want an ack", pane, resp.Reason)
		}
		if len(spawn.calls) != 1 {
			t.Errorf("TmuxPane=%q: armSpawn calls = %d, want exactly 1", pane, len(spawn.calls))
		}
	}
}

// -- validation: PR is canonicalized before forwarding ------------------------

// TestHandleArmRequest_PRCanonicalizedBeforeForwarding covers the
// canonicalization fix (#1094 security review): strconv.Atoi validates
// "+42"/"0042" as positive integers, but the seam must receive the
// canonicalized decimal form, not the raw un-canonicalized input string.
func TestHandleArmRequest_PRCanonicalizedBeforeForwarding(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want string
	}{
		{raw: "+42", want: "42"},
		{raw: "0042", want: "42"},
	} {
		spawn := &recordingArmSpawn{resp: ipc.ArmResponse{OK: true}}
		d := newTestDaemon(&tmuxtest.MockClient{})
		d.armSpawn = spawn.spawn

		req := validArmRequest()
		req.PR = tc.raw
		resp := d.handleArmRequest(req)
		if !resp.OK {
			t.Fatalf("PR=%q: resp.OK = false (reason %q), want an ack", tc.raw, resp.Reason)
		}
		if len(spawn.calls) != 1 {
			t.Fatalf("PR=%q: armSpawn calls = %d, want exactly 1", tc.raw, len(spawn.calls))
		}
		if spawn.calls[0].PR != tc.want {
			t.Errorf("PR=%q: armSpawn called with PR=%q, want the canonicalized form %q", tc.raw, spawn.calls[0].PR, tc.want)
		}
	}
}

// TestHandleArmRequest_ValidationReasonsAreDistinctPerCategory pins the "own
// stable nack reason" per validation category (#1094 auto-adopted answer
// #5): a caller must be able to tell a bad PR from a bad repo from a bad
// agent from a bad interval from a bad tmux pane apart, never one
// interchangeable placeholder string for all of them (watch/docs/error-handling.md #446).
func TestHandleArmRequest_ValidationReasonsAreDistinctPerCategory(t *testing.T) {
	spawn := &recordingArmSpawn{resp: ipc.ArmResponse{OK: true}}
	d := newTestDaemon(&tmuxtest.MockClient{})
	d.armSpawn = spawn.spawn

	badPR := validArmRequest()
	badPR.PR = "abc"
	badRepo := validArmRequest()
	badRepo.Repo = "not-owner-repo-shaped"
	badAgent := validArmRequest()
	badAgent.Agent = "not-a-real-agent"
	badInterval := validArmRequest()
	badInterval.Interval = 0
	badTmuxPane := validArmRequest()
	badTmuxPane.TmuxPane = "not-a-pane-id"
	badLaunchID := validArmRequest()
	badLaunchID.LaunchID = "__MALFORMED__"
	missingIdentity := validArmRequest()
	missingIdentity.LaunchID = ""
	// Capability categories (#1215): a codex request whose predicate denies
	// ci-repair, and a daemon whose predicate was never injected (nil).
	lacksCapability := validArmRequest()
	lacksCapability.Agent = "codex"
	d.armCapable = denyArmCapability("codex", "ci-repair")

	prReason := d.handleArmRequest(badPR).Reason
	repoReason := d.handleArmRequest(badRepo).Reason
	agentReason := d.handleArmRequest(badAgent).Reason
	intervalReason := d.handleArmRequest(badInterval).Reason
	tmuxPaneReason := d.handleArmRequest(badTmuxPane).Reason
	launchIDReason := d.handleArmRequest(badLaunchID).Reason
	missingIdentityReason := d.handleArmRequest(missingIdentity).Reason
	lacksCapabilityReason := d.handleArmRequest(lacksCapability).Reason
	d.armCapable = nil
	capabilityUnavailableReason := d.handleArmRequest(validArmRequest()).Reason

	reasons := map[string]string{
		"pr":        prReason,
		"repo":      repoReason,
		"agent":     agentReason,
		"interval":  intervalReason,
		"tmux_pane": tmuxPaneReason,
		"launch_id": launchIDReason,

		"missing_identity": missingIdentityReason,

		"lacks_capability":       lacksCapabilityReason,
		"capability_unavailable": capabilityUnavailableReason,
	}
	seen := make(map[string]string, len(reasons))
	for category, reason := range reasons {
		if reason == "" {
			t.Fatalf("reasons = %v, want %s non-empty", reasons, category)
		}
		if other, ok := seen[reason]; ok {
			t.Errorf("reasons = %v, want %s and %s distinct, both got %q", reasons, category, other, reason)
		}
		seen[reason] = category
	}
}

// -- #1786: every refusal names its outcome ----------------------------------------

// TestHandleArmRequest_EveryNackCarriesTheRefusedOutcome pins that each way the
// handler refuses a forwarded arm -- every validation reject, the missing or
// denying capability predicate and the default seam -- answers outcome
// "refused" (never an empty outcome a client would have to guess from), with the
// stable reason and no generation: nothing was recorded for any of them.
func TestHandleArmRequest_EveryNackCarriesTheRefusedOutcome(t *testing.T) {
	for _, tc := range []struct {
		name        string
		req         ipc.ArmRequest
		capable     func(agent, workflow string) bool
		defaultSeam bool // use newDaemon's own default armSpawn seam
		wantReason  string
	}{
		{"bad PR", editedArmRequest(func(r *ipc.ArmRequest) { r.PR = "abc" }), allowArm, false, ReasonInvalidPR},
		{"bad repo", editedArmRequest(func(r *ipc.ArmRequest) { r.Repo = "not-owner-repo-shaped" }), allowArm, false, ReasonInvalidRepo},
		{"bad agent", editedArmRequest(func(r *ipc.ArmRequest) { r.Agent = "not-a-real-agent" }), allowArm, false, ReasonInvalidAgent},
		{"disabled agent", editedArmRequest(func(r *ipc.ArmRequest) { r.Agent = "opencode" }), allowArm, false, ""},
		{"bad interval", editedArmRequest(func(r *ipc.ArmRequest) { r.Interval = 0 }), allowArm, false, ReasonInvalidInterval},
		{"bad tmux pane", editedArmRequest(func(r *ipc.ArmRequest) { r.TmuxPane = "not-a-pane-id" }), allowArm, false, ReasonInvalidTmuxPane},
		{"bad launch ID", editedArmRequest(func(r *ipc.ArmRequest) { r.LaunchID = "__MALFORMED__" }), allowArm, false, ReasonArmLaunchUnverified},
		{"missing launch identity", editedArmRequest(func(r *ipc.ArmRequest) { r.LaunchID = "" }), allowArm, false, ReasonArmLaunchIdentityMissing},
		{"capability unavailable", validArmRequest(), nil, false, ReasonArmCapabilityUnavailable},
		{"capability denied", editedArmRequest(func(r *ipc.ArmRequest) { r.Agent = "codex" }), denyArmCapability("codex", "ci-repair"), false, ""},
		{"default seam", validArmRequest(), allowArm, true, ReasonHostRepoResolutionUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spawn := &recordingArmSpawn{resp: ipc.ArmResponse{OK: true}}
			d := newTestDaemon(&tmuxtest.MockClient{})
			if !tc.defaultSeam {
				d.armSpawn = spawn.spawn
			} else {
				d.armSpawn = newDaemon(testConfig(), nil, make(chan ipc.HookEvent), &mockReaper{}).armSpawn
			}
			d.armCapable = tc.capable

			resp := d.handleArmRequest(tc.req)

			if resp.OK || resp.Outcome != ipc.ArmOutcomeRefused || resp.Generation != 0 {
				t.Errorf("resp = %+v, want OK=false, outcome %q and no generation", resp, ipc.ArmOutcomeRefused)
			}
			if resp.Reason == "" || (tc.wantReason != "" && resp.Reason != tc.wantReason) {
				t.Errorf("resp.Reason = %q, want %q", resp.Reason, tc.wantReason)
			}
			if len(spawn.calls) != 0 {
				t.Errorf("armSpawn calls = %d, want 0: a refusal never reaches the spawn seam", len(spawn.calls))
			}
		})
	}
}

// allowArm is the permissive capability predicate newTestDaemon installs.
func allowArm(string, string) bool { return true }

// -- ack/nack passthrough -----------------------------------------------------

// TestHandleArmRequest_ValidRequestInvokesSpawnAndRelaysVerbatim covers the
// synchronous-handler seam's whole point: a validated request reaches
// armSpawn exactly once, and whatever ArmResponse it returns (ack or nack,
// including a reason the daemon package never itself defines) is relayed
// back unchanged -- the "relay, never re-derive" rule.
func TestHandleArmRequest_ValidRequestInvokesSpawnAndRelaysVerbatim(t *testing.T) {
	req := validArmRequest()
	for _, want := range []ipc.ArmResponse{
		{OK: true},
		{OK: false, Reason: "a reason ticket 2 will define, not this daemon package"},
	} {
		spawn := &recordingArmSpawn{resp: want}
		d := newTestDaemon(&tmuxtest.MockClient{})
		d.armSpawn = spawn.spawn

		got := d.handleArmRequest(req)
		if got != want {
			t.Errorf("handleArmRequest = %+v, want the spawn seam's response %+v relayed verbatim", got, want)
		}
		if len(spawn.calls) != 1 {
			t.Fatalf("armSpawn calls = %d, want exactly 1 for a valid request", len(spawn.calls))
		}
		if spawn.calls[0] != req {
			t.Errorf("armSpawn called with %+v, want the validated request %+v", spawn.calls[0], req)
		}
	}
}

// TestHandleArmRequest_DefaultSpawnNacksHostRepoResolutionUnavailable pins
// the interim-honesty contract (#1094 Goal): newDaemon's default armSpawn
// nacks every otherwise-valid request with this exact, stable reason --
// only a live Run installs the real resolver (#1095's hostArmSpawn).
func TestHandleArmRequest_DefaultSpawnNacksHostRepoResolutionUnavailable(t *testing.T) {
	d := newTestDaemon(&tmuxtest.MockClient{})
	// newTestDaemon does not override armSpawn -- exercise newDaemon's real
	// default seam.
	resp := d.handleArmRequest(validArmRequest())
	if resp.OK {
		t.Fatal("resp.OK = true, want the default seam to nack")
	}
	if resp.Reason != "host repo resolution unavailable" {
		t.Errorf("resp.Reason = %q, want %q", resp.Reason, "host repo resolution unavailable")
	}
}

// -- verbose-gated reject logging ---------------------------------------------

// TestHandleArmRequest_RejectLogsUnderVerbose covers the reject-branch
// logging rule (watch/docs/hook-events.md): a validation-reject branch must
// log under cfg.Verbose, and must stay silent when it's off.
func TestHandleArmRequest_RejectLogsUnderVerbose(t *testing.T) {
	d := newTestDaemon(&tmuxtest.MockClient{})
	req := validArmRequest()
	req.PR = "not-a-number"

	buf := captureLog(t)
	d.cfg.Verbose = false
	d.handleArmRequest(req)
	if buf.Len() != 0 {
		t.Errorf("log output with cfg.Verbose=false: %q, want no output", buf.String())
	}

	buf.Reset()
	d.cfg.Verbose = true
	d.handleArmRequest(req)
	if buf.Len() == 0 {
		t.Error("log output with cfg.Verbose=true: empty, want the reject branch to log")
	}
}

// -- capability gate (#1215) --------------------------------------------------

// denyArmCapability returns a capability predicate that is true for every pair
// except the one (agent, workflow) denial.
func denyArmCapability(agent, workflow string) func(string, string) bool {
	return func(a, w string) bool { return a != agent || w != workflow }
}

// TestHandleArmRequest_AgentLackingArmCapabilityNacksWithoutSpawn covers the
// daemon half of the arm-time capability gate: an agent missing any of the
// workflows babysit launches (here codex without ci-repair) is nacked with a
// reason naming the missing workflow and never reaches the spawn seam, while a
// different agent is unaffected by that denial.
func TestHandleArmRequest_AgentLackingArmCapabilityNacksWithoutSpawn(t *testing.T) {
	spawn := &recordingArmSpawn{resp: ipc.ArmResponse{OK: true}}
	d := newTestDaemon(&tmuxtest.MockClient{})
	d.armSpawn = spawn.spawn
	d.armCapable = denyArmCapability("codex", "ci-repair")

	req := validArmRequest()
	req.Agent = "codex"
	resp := d.handleArmRequest(req)
	if resp.OK {
		t.Fatal("resp.OK = true, want a nack for an agent without built-in ci-repair")
	}
	if !strings.Contains(resp.Reason, "ci-repair") {
		t.Errorf("resp.Reason = %q, want it to name the missing ci-repair workflow", resp.Reason)
	}
	if len(spawn.calls) != 0 {
		t.Fatalf("armSpawn calls = %d, want 0 -- the capability gate must fail closed before the spawn seam", len(spawn.calls))
	}

	other := d.handleArmRequest(validArmRequest()) // claude: not denied
	if !other.OK || len(spawn.calls) != 1 {
		t.Errorf("claude resp = %+v, armSpawn calls = %d, want an ack and exactly 1 call: the denial is codex-only", other, len(spawn.calls))
	}
}

// TestHandleArmRequest_DenyingEachArmWorkflowNacks pins that every required arm
// workflow gates arming, not just the one the previous test denies.
func TestHandleArmRequest_DenyingEachArmWorkflowNacks(t *testing.T) {
	for _, wf := range []string{"babysit-attention", "babysit-review", "ci-repair"} {
		t.Run(wf, func(t *testing.T) {
			spawn := &recordingArmSpawn{resp: ipc.ArmResponse{OK: true}}
			d := newTestDaemon(&tmuxtest.MockClient{})
			d.armSpawn = spawn.spawn
			d.armCapable = denyArmCapability("claude", wf)

			resp := d.handleArmRequest(validArmRequest())
			if resp.OK || !strings.Contains(resp.Reason, wf) || len(spawn.calls) != 0 {
				t.Fatalf("resp = %+v, armSpawn calls = %d, want a nack naming %q and 0 spawns", resp, len(spawn.calls), wf)
			}
		})
	}
}

// TestHandleArmRequest_MergeRepairIsNotAnArmRequirement pins that merge-repair
// (pinned to Claude at launch time) does not gate arming for another agent.
func TestHandleArmRequest_MergeRepairIsNotAnArmRequirement(t *testing.T) {
	spawn := &recordingArmSpawn{resp: ipc.ArmResponse{OK: true}}
	d := newTestDaemon(&tmuxtest.MockClient{})
	d.armSpawn = spawn.spawn
	d.armCapable = denyArmCapability("codex", "merge-repair")

	req := validArmRequest()
	req.Agent = "codex"
	if resp := d.handleArmRequest(req); !resp.OK || len(spawn.calls) != 1 {
		t.Fatalf("resp = %+v, armSpawn calls = %d, want an ack and exactly 1 spawn", resp, len(spawn.calls))
	}
}

// TestHandleArmRequest_NilCapabilityPredicateRefusesByDefault pins the
// default-refuse rule (watch/docs/error-handling.md): a daemon constructed
// through newDaemon, which leaves armCapable nil, nacks even an otherwise-valid
// claude request with ReasonArmCapabilityUnavailable and never spawns.
func TestHandleArmRequest_NilCapabilityPredicateRefusesByDefault(t *testing.T) {
	cfg := testConfig()
	d := newDaemon(cfg, tmuxfe.New(cfg, &tmuxtest.MockClient{}), make(chan ipc.HookEvent, 1), &mockReaper{})
	spawn := &recordingArmSpawn{resp: ipc.ArmResponse{OK: true}}
	d.armSpawn = spawn.spawn

	resp := d.handleArmRequest(validArmRequest())
	if resp.OK || resp.Reason != ReasonArmCapabilityUnavailable {
		t.Fatalf("resp = %+v, want a nack with reason %q", resp, ReasonArmCapabilityUnavailable)
	}
	if len(spawn.calls) != 0 {
		t.Fatalf("armSpawn calls = %d, want 0 -- an uninjected predicate must refuse", len(spawn.calls))
	}
}

// TestHandleArmRequest_CapabilityRefusalLogsUnderVerbose covers the reject-branch
// logging rule (watch/docs/hook-events.md) for both capability reject branches.
func TestHandleArmRequest_CapabilityRefusalLogsUnderVerbose(t *testing.T) {
	for name, capable := range map[string]func(string, string) bool{
		"denied":      denyArmCapability("claude", "ci-repair"),
		"unavailable": nil,
	} {
		t.Run(name, func(t *testing.T) {
			d := newTestDaemon(&tmuxtest.MockClient{})
			d.armCapable = capable

			buf := captureLog(t)
			d.cfg.Verbose = false
			d.handleArmRequest(validArmRequest())
			if buf.Len() != 0 {
				t.Errorf("log output with cfg.Verbose=false: %q, want no output", buf.String())
			}

			buf.Reset()
			d.cfg.Verbose = true
			d.handleArmRequest(validArmRequest())
			if buf.Len() == 0 {
				t.Error("log output with cfg.Verbose=true: empty, want the capability reject branch to log")
			}
		})
	}
}

// TestArmSupervisorCountReasonText pins the wire text of the forwarded-arm nack
// (#1938). The daemon takes it from babysit's recovery reason so the two share one
// definition; without this pin a babysit edit would silently change what a caller
// reads.
func TestArmSupervisorCountReasonText(t *testing.T) {
	if got, want := ReasonArmSupervisorCountUnavailable, "supervisor count unavailable"; got != want {
		t.Fatalf("ReasonArmSupervisorCountUnavailable = %q, want %q", got, want)
	}
}
