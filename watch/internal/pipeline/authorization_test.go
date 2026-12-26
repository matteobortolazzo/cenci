package pipeline

// Tests for the plan-authorization record (#1464): the SHA-256-bound
// `authorization` field of .cenci/pipeline/<id>.json, its closed-set parser,
// the fingerprint, the unattended predicate, the persist rules of bare
// `plan --authorization K`, the `plan --approve` gate (unattended and
// attended), and the `dispatch approve` engine (ApproveHeldPlan).
//
// Everything runs through the public Run / ApproveHeldPlan entry points
// against real temp repos, real `.plans/<id>-*.md` files and real state files.
// Every test pins CENCI_ATTENDED and the origin marker itself (setAttended /
// setUnattended): the developer sandbox these run in sets CENCI_ATTENDED=0
// ambiently, so an unpinned test would silently change posture.

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func setAttended(t *testing.T) {
	t.Helper()
	t.Setenv(AttendedEnv, "1")
	t.Setenv(AttendedOriginEnv, "")
}

func setUnattended(t *testing.T) {
	t.Helper()
	t.Setenv(AttendedEnv, "0")
	t.Setenv(AttendedOriginEnv, "")
}

// authFixture is one ticket (#42) with a plan, a state file at a chosen stage and
// evaluator inputs (#1846) under which the plan is eligible by default.
type authFixture struct {
	repoRoot    string
	stateDir    string
	planPath    string
	attended    bool
	policy      PlanPolicy
	policyReads []string
}

func newAuthFixture(t *testing.T, stage Stage) *authFixture {
	t.Helper()
	f := &authFixture{repoRoot: t.TempDir(), stateDir: t.TempDir(),
		policy: PlanPolicy{Autonomy: "lean", Sensitive: SensitivePolicy{Status: SensitivePolicyOK}}}
	f.writePlan(t, base(), nil)
	mustSeedState(t, f.stateDir, "42", stage)
	return f
}

// writePlan (re)writes the ticket's plan file with body, overriding the default
// front-matter fields with extra.
func (f *authFixture) writePlan(t *testing.T, body fx, extra map[string]string) {
	t.Helper()
	fields := defaultPlanFields("42", "add-thing", "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef", "2026-07-20T20:00:00Z")
	maps.Copy(fields, extra)
	f.planPath = writePlanFile(t, f.repoRoot, "42", "add-thing", fields, body.String())
}

func (f *authFixture) opts(stage string, approve bool, kind string) Opts {
	return Opts{Stage: stage, ID: "42", Approve: approve, Authorization: kind, RepoRoot: f.repoRoot, StateDir: f.stateDir,
		Attended: &f.attended,
		Policy: func(root string) PlanPolicy {
			f.policyReads = append(f.policyReads, root)
			return f.policy
		}}
}

func (f *authFixture) statePath() string { return filepath.Join(f.stateDir, "42.json") }

func (f *authFixture) hash(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(f.planPath)
	if err != nil {
		t.Fatalf("read plan: %v", err)
	}
	return PlanFingerprint(string(b))
}

func (f *authFixture) run(stage string, approve bool, kind string) (Output, error) {
	return Run(f.opts(stage, approve, kind))
}

// assertHeldOutcome pins the structured result of a held autonomous request.
func assertHeldOutcome(t *testing.T, out Output, reason HoldReason) {
	t.Helper()
	if out.Decision != string(AuthorizationHeld) {
		t.Errorf("Decision = %q, want held", out.Decision)
	}
	if !slices.ContainsFunc(out.Warnings, func(w string) bool { return strings.Contains(w, HoldFull(reason)) }) {
		t.Errorf("Warnings = %v, want one carrying %q", out.Warnings, HoldFull(reason))
	}
	if release := "run `cenci dispatch approve 42` from an attended session"; !slices.Equal(out.NextActions, []string{release}) {
		t.Errorf("NextActions = %q, want only %q", out.NextActions, release)
	}
}

func codesOf(r HoldReason) []HoldCode {
	var codes []HoldCode
	for _, c := range r {
		codes = append(codes, c.Code)
	}
	return codes
}

func (f *authFixture) approve() (Output, error) { return f.run("plan", true, "") }

func (f *authFixture) stateBytes(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(f.statePath())
	if err != nil {
		t.Fatalf("read state file: %v", err)
	}
	return b
}

func (f *authFixture) state(t *testing.T) State {
	t.Helper()
	s, err := loadState(f.statePath())
	if err != nil {
		t.Fatalf("load state: %v", err)
	}
	return s
}

func (f *authFixture) record(t *testing.T) (Authorization, AuthorizationClass) {
	t.Helper()
	return ParseAuthorization(f.state(t).Authorization)
}

func (f *authFixture) seedRaw(t *testing.T, raw string) {
	t.Helper()
	s := f.state(t)
	s.Authorization = json.RawMessage(raw)
	if err := saveState(f.statePath(), s); err != nil {
		t.Fatalf("seed raw authorization: %v", err)
	}
}

func (f *authFixture) seedRecord(t *testing.T, kind AuthorizationKind, hash, source string) {
	t.Helper()
	raw, err := json.Marshal(Authorization{Kind: kind, PlanSHA256: hash, RecordedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), Source: source})
	if err != nil {
		t.Fatalf("marshal record: %v", err)
	}
	f.seedRaw(t, string(raw))
}

// seedSameHash seeds kind bound to the plan's current bytes, with the source
// its kind requires.
func (f *authFixture) seedSameHash(t *testing.T, kind AuthorizationKind) {
	t.Helper()
	source := ""
	if kind == AuthorizationHuman {
		source = AuthorizationSourceCLI
	}
	f.seedRecord(t, kind, f.hash(t), source)
}

// changePlan rewrites the plan so its fingerprint no longer matches any
// earlier record.
func (f *authFixture) changePlan(t *testing.T) {
	t.Helper()
	b, err := os.ReadFile(f.planPath)
	if err != nil {
		t.Fatalf("read plan: %v", err)
	}
	if err := os.WriteFile(f.planPath, append(b, []byte("\nextra line\n")...), 0o644); err != nil {
		t.Fatalf("rewrite plan: %v", err)
	}
}

const otherHash = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

var autonomousKinds = []AuthorizationKind{AuthorizationLean, AuthorizationTrivial, AuthorizationLeanResumed, AuthorizationLeanDecided}

// assertRefused pins a refused call: a non-nil error detectable as sentinel,
// a populated errors[], the reported stage unchanged and the state file
// byte-identical (a refusal never saves).
func assertRefused(t *testing.T, f *authFixture, before []byte, out Output, err error, sentinel error, wantStage Stage) {
	t.Helper()
	if err == nil {
		t.Fatalf("want an error wrapping %v, got nil (state now %s)", sentinel, f.stateBytes(t))
	}
	if !errors.Is(err, sentinel) {
		t.Errorf("error = %v, want errors.Is(_, %v)", err, sentinel)
	}
	if len(out.Errors) == 0 {
		t.Errorf("Output.Errors = [], want the refusal in errors[]")
	}
	if out.State != string(wantStage) {
		t.Errorf("Output.State = %q, want %q", out.State, wantStage)
	}
	if after := f.stateBytes(t); !bytes.Equal(before, after) {
		t.Errorf("a refusal changed the state file:\nbefore: %s\nafter:  %s", before, after)
	}
}

// -- parser ----------------------------------------------------------------------

func TestParseAuthorization_Classes(t *testing.T) {
	good := `"planSha256":"` + otherHash + `","recordedAt":"2026-01-02T03:04:05Z"`
	cases := []struct {
		name string
		raw  string
		want AuthorizationClass
	}{
		{"nil is absent", "", AuthorizationAbsent},
		{"whitespace is absent", "  \n", AuthorizationAbsent},
		{"held", `{"kind":"held",` + good + `}`, AuthorizationRecorded},
		{"lean", `{"kind":"lean",` + good + `}`, AuthorizationRecorded},
		{"trivial", `{"kind":"trivial",` + good + `}`, AuthorizationRecorded},
		{"lean-resumed", `{"kind":"lean-resumed",` + good + `}`, AuthorizationRecorded},
		{"lean-decided", `{"kind":"lean-decided",` + good + `}`, AuthorizationRecorded},
		{"human cli", `{"kind":"human","source":"cli",` + good + `}`, AuthorizationRecorded},
		{"human attended-launch", `{"kind":"human","source":"attended-launch",` + good + `}`, AuthorizationRecorded},
		{"not json", `not json`, AuthorizationUnreadable},
		{"json null", `null`, AuthorizationUnreadable},
		{"json array", `[]`, AuthorizationUnreadable},
		{"json string", `"held"`, AuthorizationUnreadable},
		{"empty object", `{}`, AuthorizationUnreadable},
		{"unknown kind", `{"kind":"bogus",` + good + `}`, AuthorizationUnreadable},
		{"empty kind", `{"kind":"",` + good + `}`, AuthorizationUnreadable},
		{"kind wrong type", `{"kind":7,` + good + `}`, AuthorizationUnreadable},
		{"kind wrong case", `{"kind":"HELD",` + good + `}`, AuthorizationUnreadable},
		{"missing planSha256", `{"kind":"held"}`, AuthorizationUnreadable},
		{"short planSha256", `{"kind":"held","planSha256":"abc123"}`, AuthorizationUnreadable},
		{"uppercase planSha256", `{"kind":"held","planSha256":"` + strings.ToUpper(otherHash) + `"}`, AuthorizationUnreadable},
		{"non-hex planSha256", `{"kind":"held","planSha256":"` + strings.Repeat("z", 64) + `"}`, AuthorizationUnreadable},
		{"65-char planSha256", `{"kind":"held","planSha256":"` + otherHash + `a"}`, AuthorizationUnreadable},
		{"human without source", `{"kind":"human",` + good + `}`, AuthorizationUnreadable},
		{"human unknown source", `{"kind":"human","source":"alice",` + good + `}`, AuthorizationUnreadable},
		{"autonomous kind with a source", `{"kind":"lean","source":"cli",` + good + `}`, AuthorizationUnreadable},
		{"bad recordedAt", `{"kind":"held","planSha256":"` + otherHash + `","recordedAt":"yesterday"}`, AuthorizationUnreadable},
		{"trailing data", `{"kind":"held",` + good + `} {}`, AuthorizationUnreadable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, got := ParseAuthorization(json.RawMessage(tc.raw))
			if got != tc.want {
				t.Errorf("ParseAuthorization(%q) class = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestParseAuthorization_ReturnsTheRecordedFields(t *testing.T) {
	raw := `{"kind":"human","planSha256":"` + otherHash + `","recordedAt":"2026-01-02T03:04:05Z","source":"attended-launch"}`
	a, class := ParseAuthorization(json.RawMessage(raw))
	if class != AuthorizationRecorded {
		t.Fatalf("class = %q, want recorded", class)
	}
	if a.Kind != AuthorizationHuman || a.PlanSHA256 != otherHash || a.Source != AuthorizationSourceAttendedLaunch {
		t.Errorf("record = %+v, want human/%s/attended-launch", a, otherHash)
	}
	if !a.RecordedAt.Equal(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)) {
		t.Errorf("RecordedAt = %v", a.RecordedAt)
	}
}

func TestPlanFingerprint_IsSHA256OfTheExactBytes(t *testing.T) {
	const abc = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	if got := PlanFingerprint("abc"); got != abc {
		t.Errorf("PlanFingerprint(abc) = %q, want %q", got, abc)
	}
	if PlanFingerprint("abc\n") == PlanFingerprint("abc") {
		t.Error("a one-byte change (trailing newline) must change the fingerprint")
	}
}

func TestUnattended_Matrix(t *testing.T) {
	// An empty value reads as unset (os.Getenv cannot tell them apart), so
	// "" stands for both.
	cases := []struct {
		name             string
		attended, origin string
		want             bool
	}{
		{"CENCI_ATTENDED unset", "", "", false},
		{"CENCI_ATTENDED=1", "1", "", false},
		{"CENCI_ATTENDED=0 and no origin marker", "0", "", true},
		{"CENCI_ATTENDED=0 with a pinned origin", "0", "pinned", true},
		{"CENCI_ATTENDED=0 with an unrecognized origin fails closed", "0", "anything-else", true},
		{"CENCI_ATTENDED=0 from host config is a human session", "0", AttendedOriginHostConfig, false},
		{"CENCI_ATTENDED=1 from host config", "1", AttendedOriginHostConfig, false},
		{"any other value is not an unattended pin", "false", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(AttendedEnv, tc.attended)
			t.Setenv(AttendedOriginEnv, tc.origin)
			if got := Unattended(); got != tc.want {
				t.Errorf("Unattended() = %v, want %v", got, tc.want)
			}
		})
	}
}

// paneStopQuestionsEnv is the dispatch pane-mode posture variable (#1630). The
// pipeline package must not import internal/run, so the name is pinned here as
// a literal: the test fails if Unattended() ever starts reading it.
const paneStopQuestionsEnv = "CENCI_STOP_QUESTIONS"

// setPaneMode puts the session in the posture a pane-mode dispatched Claude
// session has: the attended pin plus CENCI_STOP_QUESTIONS=pane.
func setPaneMode(t *testing.T, attended, origin string) {
	t.Helper()
	t.Setenv(AttendedEnv, attended)
	t.Setenv(AttendedOriginEnv, origin)
	t.Setenv(paneStopQuestionsEnv, "pane")
}

// Pane mode never counts as a human (#1630 P8): the variable changes no answer
// of Unattended(). Each row is the same posture as TestUnattended_Matrix with
// the variable added, so a row flipping would mean pane mode started to
// authorize (or to deny) something.
func TestUnattended_PaneStopQuestions_NeverChangesTheAnswer(t *testing.T) {
	cases := []struct {
		name             string
		attended, origin string
		want             bool
	}{
		{"pane with CENCI_ATTENDED=0 and no origin marker", "0", "", true},
		{"pane with CENCI_ATTENDED=0 and a pinned origin", "0", "pinned", true},
		{"pane with CENCI_ATTENDED=0 from host config stays a human session", "0", AttendedOriginHostConfig, false},
		{"pane with CENCI_ATTENDED=1 is not unattended", "1", "", false},
		{"pane with CENCI_ATTENDED unset is not unattended", "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setPaneMode(t, tc.attended, tc.origin)
			if got := Unattended(); got != tc.want {
				t.Errorf("Unattended() = %v, want %v with %s=pane", got, tc.want, paneStopQuestionsEnv)
			}
		})
	}
}

func TestOriginMarkerConstants(t *testing.T) {
	if AttendedEnv != "CENCI_ATTENDED" || AttendedOriginEnv != "CENCI_ATTENDED_ORIGIN" || AttendedOriginHostConfig != "host-config" {
		t.Errorf("marker names drifted: %q %q %q (the launcher mirrors them)", AttendedEnv, AttendedOriginEnv, AttendedOriginHostConfig)
	}
}

// An agent-writable record must round-trip through every other state writer
// untouched, even when this binary cannot parse it: a bad field becomes
// "plan authorization unreadable" for the reader, never a state-load failure
// and never a silent drop.
func TestStateAuthorization_RoundTripsRawBytesThroughOtherWriters(t *testing.T) {
	setAttended(t)
	f := newAuthFixture(t, StagePlanApproved)
	f.seedRaw(t, `{"kind":"from-the-future","planSha256":"x","extra":[1,2]}`)

	if _, err := Run(Opts{Stage: "execute", ID: "42", StateDir: f.stateDir}); err != nil {
		t.Fatalf("execute over an unparseable authorization record: %v (it must not fail state load)", err)
	}
	got := f.state(t).Authorization
	var compact bytes.Buffer
	if err := json.Compact(&compact, got); err != nil {
		t.Fatalf("authorization no longer valid JSON after another writer saved: %s", got)
	}
	if want := `{"kind":"from-the-future","planSha256":"x","extra":[1,2]}`; compact.String() != want {
		t.Errorf("authorization = %s, want it preserved verbatim as %s", compact.String(), want)
	}
	if _, class := ParseAuthorization(got); class != AuthorizationUnreadable {
		t.Errorf("class = %q, want unreadable", class)
	}
}

// -- flag misuse -----------------------------------------------------------------

func TestRun_AuthorizationMisuse_IsAUsageError(t *testing.T) {
	setAttended(t)
	cases := []struct {
		name  string
		stage string
		appr  bool
		kind  string
	}{
		{"human is never writable through plan", "plan", false, "human"},
		{"unknown kind", "plan", false, "bogus"},
		{"together with --approve", "plan", true, "lean"},
		{"on a non-plan stage", "execute", false, "lean"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newAuthFixture(t, StageWaitingForPlanApproval)
			before := f.stateBytes(t)
			out, err := f.run(tc.stage, tc.appr, tc.kind)
			assertRefused(t, f, before, out, err, ErrAuthorizationUsage, StageWaitingForPlanApproval)
		})
	}
}

// -- bare `plan --authorization K` -----------------------------------------------

func TestRun_PersistHeld_RecordsHeldBoundToThePlanHash(t *testing.T) {
	setUnattended(t)
	f := newAuthFixture(t, StagePrepared)
	before := time.Now().Add(-time.Minute)

	out, err := f.run("plan", false, "held")
	if err != nil {
		t.Fatalf("plan --authorization held: %v", err)
	}
	if out.State != string(StageWaitingForPlanApproval) {
		t.Errorf("State = %q, want waiting_for_plan_approval", out.State)
	}
	rec, class := f.record(t)
	if class != AuthorizationRecorded || rec.Kind != AuthorizationHeld {
		t.Fatalf("record = %+v (%s), want held", rec, class)
	}
	if rec.PlanSHA256 != f.hash(t) {
		t.Errorf("planSha256 = %q, want the plan file's SHA-256 %q", rec.PlanSHA256, f.hash(t))
	}
	if rec.Source != "" {
		t.Errorf("source = %q, want none for a non-human kind (no usernames, no source)", rec.Source)
	}
	if rec.RecordedAt.Before(before) {
		t.Errorf("recordedAt = %v, want a current timestamp", rec.RecordedAt)
	}
}

func TestRun_PersistAutonomousKinds_RecordEachKindUnattended(t *testing.T) {
	setUnattended(t)
	for _, kind := range autonomousKinds {
		t.Run(string(kind), func(t *testing.T) {
			stage := StagePrepared
			if kind == AuthorizationLeanResumed {
				stage = StageWaitingForInput
			}
			f := newAuthFixture(t, stage)
			out, err := f.run("plan", false, string(kind))
			if err != nil {
				t.Fatalf("plan --authorization %s: %v", kind, err)
			}
			rec, class := f.record(t)
			if class != AuthorizationRecorded || rec.Kind != kind || rec.PlanSHA256 != f.hash(t) || rec.Source != "" {
				t.Errorf("record = %+v (%s), want %s bound to the plan hash with no source", rec, class, kind)
			}
			if out.Decision != string(kind) || !slices.Equal(out.NextActions, nextActionsFor(StageWaitingForPlanApproval)) {
				t.Errorf("Output = decision %q next %q, want %s with the stage's default actions", out.Decision, out.NextActions, kind)
			}
		})
	}
}

func TestRun_PersistHeld_ReplacesAnEarlierHumanApproval(t *testing.T) {
	setUnattended(t)
	f := newAuthFixture(t, StageWaitingForPlanApproval)
	f.seedSameHash(t, AuthorizationHuman)

	if _, err := f.run("plan", false, "held"); err != nil {
		t.Fatalf("re-plan with held: %v", err)
	}
	if rec, _ := f.record(t); rec.Kind != AuthorizationHeld {
		t.Errorf("kind = %q, want held: a re-plan replaces the earlier human approval", rec.Kind)
	}
}

func TestRun_PersistWritesEvenWhenTheStageStepIsANoOp(t *testing.T) {
	setUnattended(t)
	f := newAuthFixture(t, StageExecuted)
	f.seedSameHash(t, AuthorizationHuman)

	out, err := f.run("plan", false, "held")
	if err != nil {
		t.Fatalf("plan --authorization held over executed: %v", err)
	}
	if out.State != string(StageExecuted) {
		t.Errorf("State = %q, want the unchanged executed (a no-op never rewinds)", out.State)
	}
	if rec, _ := f.record(t); rec.Kind != AuthorizationHeld {
		t.Errorf("kind = %q, want held written even though the stage step was a no-op", rec.Kind)
	}
}

// A held record for the same plan bytes is returned as it is, in either mode, so
// a retried computed hold is idempotent. Nothing is evaluated again.
func TestRun_PersistAutonomous_OverHeldSameHash_ReturnsItUnchanged(t *testing.T) {
	seeds := []struct {
		name string
		seed func(t *testing.T, f *authFixture)
	}{
		{"caller reasons", func(t *testing.T, f *authFixture) {
			if _, err := f.runHeld([]string{"sensitive-path"}, []string{holdMatchArg("sensitive-path", holdPatAuth, holdLocAuth)}); err != nil {
				t.Fatalf("seed reasoned hold: %v", err)
			}
		}},
		{"computed hold", func(t *testing.T, f *authFixture) {
			f.attended = true
			if _, err := f.run("plan", false, "lean"); err != nil {
				t.Fatalf("seed computed hold: %v", err)
			}
			f.attended, f.policyReads = false, nil
		}},
	}
	for mode, setMode := range map[string]func(*testing.T){"attended": setAttended, "unattended": setUnattended} {
		for _, seed := range seeds {
			for _, kind := range autonomousKinds {
				t.Run(mode+"/"+seed.name+"/"+string(kind), func(t *testing.T) {
					setMode(t)
					f := newAuthFixture(t, StageWaitingForPlanApproval)
					seed.seed(t, f)
					before := f.state(t).Authorization

					out, err := f.run("plan", false, string(kind))
					if err != nil {
						t.Fatalf("plan --authorization %s over held: %v", kind, err)
					}
					if !bytes.Equal(before, f.state(t).Authorization) {
						t.Errorf("authorization = %s, want the held record unchanged (%s)", f.state(t).Authorization, before)
					}
					rec, _ := f.record(t)
					assertHeldOutcome(t, out, rec.Reason)
					if len(f.policyReads) != 0 {
						t.Errorf("policy reads = %v, want none over a same-hash held record", f.policyReads)
					}
				})
			}
		}
	}
}

// The second call leaves the record byte-identical even under inputs that would
// now hold the plan: nothing is evaluated again for the same kind and bytes.
func TestRun_PersistAutonomous_SameKindSameHash_IsANoOp(t *testing.T) {
	setUnattended(t)
	for _, kind := range autonomousKinds {
		t.Run(string(kind), func(t *testing.T) {
			f := newAuthFixture(t, StageWaitingForPlanApproval)
			f.seedSameHash(t, kind)
			f.attended, f.policy = true, PlanPolicy{}
			before := f.state(t).Authorization

			out, err := f.run("plan", false, string(kind))
			if err != nil {
				t.Fatalf("repeated plan --authorization %s: %v", kind, err)
			}
			if !bytes.Equal(before, f.state(t).Authorization) {
				t.Errorf("authorization = %s, want it unchanged (%s)", f.state(t).Authorization, before)
			}
			if out.Decision != string(kind) || !slices.Equal(out.NextActions, nextActionsFor(StageWaitingForPlanApproval)) {
				t.Errorf("Output = decision %q next %q, want %s with the default actions", out.Decision, out.NextActions, kind)
			}
			if len(f.policyReads) != 0 {
				t.Errorf("policy reads = %v, want none for a no-op", f.policyReads)
			}
		})
	}
}

const sensitiveFile = "- `src/auth/login.go` — change"

// A caller's kind, front matter or earlier record never promotes a plan: an
// ineligible one is recorded held, bound to the bytes that were evaluated, with
// the computed reason and no new record field.
func TestRun_PersistAutonomous_IneligiblePlan_IsRecordedHeld(t *testing.T) {
	setUnattended(t)
	sensitive := base().body("### Files to Modify", sensitiveFile)
	cases := []struct {
		name  string
		stage Stage // "" is prepared
		kind  AuthorizationKind
		setup func(t *testing.T, f *authFixture)
		want  []HoldCode
	}{
		{"sensitive path", "", AuthorizationLean, func(t *testing.T, f *authFixture) { f.writePlan(t, sensitive, nil) }, []HoldCode{HoldSensitivePath}},
		{"front matter claiming approval: lean", "", AuthorizationLean, func(t *testing.T, f *authFixture) {
			f.writePlan(t, sensitive, map[string]string{"approval": "lean"})
		}, []HoldCode{HoldSensitivePath}},
		{"a lean record bound to earlier plan bytes", "", AuthorizationLean, func(t *testing.T, f *authFixture) {
			f.seedRecord(t, AuthorizationLean, f.hash(t), "")
			f.writePlan(t, sensitive, nil)
		}, []HoldCode{HoldSensitivePath}},
		{"another kind over a same-hash lean record is evaluated", "", AuthorizationLeanDecided, func(t *testing.T, f *authFixture) {
			f.seedSameHash(t, AuthorizationLean)
			f.attended = true
		}, []HoldCode{HoldAttended}},
		{"interactive repo", "", AuthorizationLean, func(_ *testing.T, f *authFixture) { f.policy.Autonomy = "interactive" }, []HoldCode{HoldInteractive}},
		{"open question", "", AuthorizationLean, func(t *testing.T, f *authFixture) {
			f.writePlan(t, base().body("### Open Questions", "- which?"), nil)
		}, []HoldCode{HoldOpenQuestion}},
		{"unreadable policy", "", AuthorizationLean, func(_ *testing.T, f *authFixture) {
			f.policy = PlanPolicy{Sensitive: SensitivePolicy{Status: SensitivePolicyUnreadable}}
		}, []HoldCode{HoldInteractive, HoldInconclusive}},
		{"repo sensitive glob", "", AuthorizationLean, func(_ *testing.T, f *authFixture) { f.policy.Sensitive.Globs = []string{"watch/*"} }, []HoldCode{HoldSensitivePath}},
		{"trivial from a resumed draft", StageWaitingForInput, AuthorizationTrivial, func(*testing.T, *authFixture) {}, []HoldCode{HoldEscalated}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newAuthFixture(t, cmp.Or(tc.stage, StagePrepared))
			tc.setup(t, f)

			out, err := f.run("plan", false, string(tc.kind))
			if err != nil {
				t.Fatalf("plan --authorization %s: %v (a computed hold is an outcome, not an error)", tc.kind, err)
			}
			rec, class := f.record(t)
			if class != AuthorizationRecorded || rec.Kind != AuthorizationHeld || rec.PlanSHA256 != f.hash(t) {
				t.Fatalf("record = %+v (%s), want held bound to the plan hash", rec, class)
			}
			if got := codesOf(rec.Reason); !slices.Equal(got, tc.want) {
				t.Errorf("codes = %v, want %v", got, tc.want)
			}
			keys := slices.Sorted(maps.Keys(f.authRaw(t)))
			if want := []string{"kind", "planSha256", "reason", "recordedAt"}; !slices.Equal(keys, want) {
				t.Errorf("record fields = %v, want %v", keys, want)
			}
			assertHeldOutcome(t, out, rec.Reason)
		})
	}
}

// A caller that resolved neither input gets the closed answer.
func TestRun_PersistAutonomous_NoAttendedValueOrPolicySource_Holds(t *testing.T) {
	setUnattended(t)
	f := newAuthFixture(t, StagePrepared)

	out, err := Run(Opts{Stage: "plan", ID: "42", Authorization: "lean", RepoRoot: f.repoRoot, StateDir: f.stateDir})
	if err != nil {
		t.Fatalf("plan --authorization lean: %v", err)
	}
	rec, _ := f.record(t)
	want := []HoldCode{HoldAttended, HoldInteractive, HoldInconclusive}
	if got := codesOf(rec.Reason); rec.Kind != AuthorizationHeld || !slices.Equal(got, want) {
		t.Fatalf("record = %s %v, want held %v", rec.Kind, got, want)
	}
	assertHeldOutcome(t, out, rec.Reason)
}

// status: awaiting-input holds with `escalated` for every autonomous kind, in
// canonical order, also where the rule set itself ignores escalation.
func TestRun_PersistAutonomous_AwaitingInputPlan_HoldsEscalated(t *testing.T) {
	setUnattended(t)
	cases := []struct {
		name  string
		stage Stage
		kind  AuthorizationKind
		setup func(f *authFixture)
		body  fx
		want  []HoldCode
	}{
		{"an otherwise eligible lean-resumed verdict becomes held", StageWaitingForInput, AuthorizationLeanResumed, nil, base(), []HoldCode{HoldEscalated}},
		{"after attended and interactive", StagePrepared, AuthorizationLean, func(f *authFixture) { f.attended, f.policy.Autonomy = true, "" }, base(),
			[]HoldCode{HoldAttended, HoldInteractive, HoldEscalated}},
		{"before inconclusive", StagePrepared, AuthorizationLeanResumed, nil, base(), []HoldCode{HoldEscalated, HoldInconclusive}},
		{"listed once", StagePrepared, AuthorizationTrivial, nil, base(), []HoldCode{HoldEscalated}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newAuthFixture(t, tc.stage)
			f.writePlan(t, tc.body, map[string]string{"status": "awaiting-input"})
			if tc.setup != nil {
				tc.setup(f)
			}

			out, err := f.run("plan", false, string(tc.kind))
			if err != nil {
				t.Fatalf("plan --authorization %s: %v", tc.kind, err)
			}
			rec, _ := f.record(t)
			if got := codesOf(rec.Reason); rec.Kind != AuthorizationHeld || !slices.Equal(got, tc.want) {
				t.Fatalf("record = %s %v, want held %v", rec.Kind, got, tc.want)
			}
			assertHeldOutcome(t, out, rec.Reason)
		})
	}
}

func TestRun_PersistAuthorization_ReadsThePolicyOnlyWhenTheRuleSetNeedsIt(t *testing.T) {
	setUnattended(t)
	for _, tc := range []struct {
		stage Stage
		kind  AuthorizationKind
		reads int
	}{
		{StagePrepared, AuthorizationLean, 1},
		{StageWaitingForInput, AuthorizationLeanResumed, 1},
		{StagePrepared, AuthorizationLeanResumed, 0},
		{StagePrepared, AuthorizationTrivial, 0},
		{StagePrepared, AuthorizationHeld, 0},
	} {
		t.Run(string(tc.kind)+" from "+string(tc.stage), func(t *testing.T) {
			f := newAuthFixture(t, tc.stage)
			out, err := f.run("plan", false, string(tc.kind))
			if err != nil {
				t.Fatalf("plan --authorization %s: %v", tc.kind, err)
			}
			if want := slices.Repeat([]string{f.repoRoot}, tc.reads); !slices.Equal(f.policyReads, want) {
				t.Errorf("policy reads = %q, want %q", f.policyReads, want)
			}
			if tc.kind == AuthorizationHeld && out.Decision != "" {
				t.Errorf("Decision = %q, want none for an explicit held request", out.Decision)
			}
		})
	}
}

func TestApproveHeldPlan_ReleasesAComputedHold(t *testing.T) {
	setUnattended(t)
	f := newAuthFixture(t, StagePrepared)
	f.attended = true
	if _, err := f.run("plan", false, "lean"); err != nil {
		t.Fatalf("computed hold: %v", err)
	}
	before := f.stateBytes(t)
	out, err := f.approve()
	assertRefused(t, f, before, out, err, ErrAuthorizationHeld, StageWaitingForPlanApproval)

	setAttended(t)
	res, err := ApproveHeldPlan(approveOpts(f))
	if err != nil || !res.Released || !res.HeldReplaced || !slices.Equal(codesOf(res.HoldReason), []HoldCode{HoldAttended}) {
		t.Fatalf("approve: result=%+v err=%v, want the computed hold released", res, err)
	}
	if rec, _ := f.record(t); rec.Kind != AuthorizationHuman {
		t.Errorf("kind = %q, want human", rec.Kind)
	}
}

func TestRun_PersistAutonomous_UnattendedOverHeldChangedHash_IsAdmitted(t *testing.T) {
	setUnattended(t)
	f := newAuthFixture(t, StageWaitingForPlanApproval)
	f.seedRecord(t, AuthorizationHeld, otherHash, "")

	if _, err := f.run("plan", false, "lean"); err != nil {
		t.Fatalf("lean over a held record for different plan bytes: %v (the defence is content-exact)", err)
	}
	rec, _ := f.record(t)
	if rec.Kind != AuthorizationLean || rec.PlanSHA256 != f.hash(t) {
		t.Errorf("record = %+v, want lean bound to the current plan", rec)
	}
}

func TestRun_PersistAutonomous_OverHumanSameHash_LeavesTheRecordAndWarns(t *testing.T) {
	setUnattended(t)
	f := newAuthFixture(t, StageWaitingForPlanApproval)
	f.seedSameHash(t, AuthorizationHuman)
	before := f.state(t).Authorization

	out, err := f.run("plan", false, "lean")
	if err != nil {
		t.Fatalf("lean over a matching human record: %v", err)
	}
	if !bytes.Equal(before, f.state(t).Authorization) {
		t.Errorf("authorization = %s, want the human record unchanged (%s)", f.state(t).Authorization, before)
	}
	if out.Decision != string(AuthorizationHuman) || len(f.policyReads) != 0 {
		t.Errorf("decision = %q, policy reads = %v, want human and none", out.Decision, f.policyReads)
	}
	named := 0
	for _, w := range out.Warnings {
		if strings.Contains(w, "approved by a human") {
			named++
		}
	}
	if named != 1 {
		t.Errorf("Warnings = %v, want exactly one warning naming the kept human approval", out.Warnings)
	}
}

func TestRun_PersistAutonomous_OverHumanChangedHash_Writes(t *testing.T) {
	setUnattended(t)
	f := newAuthFixture(t, StageWaitingForPlanApproval)
	f.seedRecord(t, AuthorizationHuman, otherHash, AuthorizationSourceCLI)

	if _, err := f.run("plan", false, "trivial"); err != nil {
		t.Fatalf("trivial over a stale human record: %v", err)
	}
	rec, _ := f.record(t)
	if rec.Kind != AuthorizationTrivial || rec.PlanSHA256 != f.hash(t) {
		t.Errorf("record = %+v, want trivial bound to the current plan", rec)
	}
}

// An unreadable record may be a held one this binary cannot parse, so an
// unattended autonomous persist must not overwrite it (default-deny): the
// no-downgrade defence would otherwise be bypassed by corrupting the record.
func TestRun_PersistAutonomous_UnattendedOverUnreadableRecord_IsRefused(t *testing.T) {
	setUnattended(t)
	for _, kind := range autonomousKinds {
		t.Run(string(kind), func(t *testing.T) {
			f := newAuthFixture(t, StageWaitingForPlanApproval)
			f.seedRaw(t, `{"kind":"held","planSha256":"bogus"}`)
			before := f.stateBytes(t)

			out, err := f.run("plan", false, string(kind))
			assertRefused(t, f, before, out, err, ErrAuthorizationUnreadable, StageWaitingForPlanApproval)
			if !strings.Contains(err.Error(), "cenci dispatch approve 42") {
				t.Errorf("error = %q, want it to name the release command", err)
			}
		})
	}
}

func TestRun_PersistHeld_UnattendedOverUnreadableRecord_Overwrites(t *testing.T) {
	setUnattended(t)
	f := newAuthFixture(t, StageWaitingForPlanApproval)
	f.seedRaw(t, `"garbage"`)

	if _, err := f.run("plan", false, "held"); err != nil {
		t.Fatalf("held over an unreadable record: %v", err)
	}
	if rec, class := f.record(t); class != AuthorizationRecorded || rec.Kind != AuthorizationHeld || rec.PlanSHA256 != f.hash(t) {
		t.Errorf("record = %+v (%s), want held bound to the current plan", rec, class)
	}
}

func TestRun_PersistAutonomous_AttendedOverUnreadableRecord_OverwritesAndWarns(t *testing.T) {
	cases := []struct {
		name, raw, wantKind string
	}{
		{"plain raw kind", `{"kind":"held","planSha256":"bogus"}`, "held"},
		{"not an object", `"garbage"`, "unreadable"},
		{"hostile kind text is never echoed", "{\"kind\":\"a\\u001b[31mb\"}", "unreadable"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setAttended(t)
			f := newAuthFixture(t, StageWaitingForPlanApproval)
			f.seedRaw(t, tc.raw)

			out, err := f.run("plan", false, "lean")
			if err != nil {
				t.Fatalf("attended lean over an unreadable record: %v", err)
			}
			if rec, class := f.record(t); class != AuthorizationRecorded || rec.Kind != AuthorizationLean || rec.PlanSHA256 != f.hash(t) {
				t.Errorf("record = %+v (%s), want lean bound to the current plan", rec, class)
			}
			named := 0
			for _, w := range out.Warnings {
				if strings.Contains(w, "unreadable plan authorization") && strings.Contains(w, "(kind "+tc.wantKind+")") {
					named++
				}
				if strings.Contains(w, "\x1b") {
					t.Errorf("warning %q echoes hostile record text", w)
				}
			}
			if named != 1 {
				t.Errorf("Warnings = %v, want exactly one warning naming the replaced kind %q", out.Warnings, tc.wantKind)
			}
		})
	}
}

func TestRun_PersistAutonomous_OverAbsentRecord_WritesWithoutWarning(t *testing.T) {
	setUnattended(t)
	f := newAuthFixture(t, StageWaitingForPlanApproval)

	out, err := f.run("plan", false, "lean")
	if err != nil {
		t.Fatalf("lean with no record: %v", err)
	}
	if rec, class := f.record(t); class != AuthorizationRecorded || rec.Kind != AuthorizationLean {
		t.Errorf("record = %+v (%s), want lean", rec, class)
	}
	for _, w := range out.Warnings {
		if strings.Contains(w, "unreadable") {
			t.Errorf("Warnings = %v, want no replaced-record warning over an absent record", out.Warnings)
		}
	}
}

func TestRun_PlanWithoutAuthorizationFlag_LeavesTheRecordUnchanged(t *testing.T) {
	setUnattended(t)
	f := newAuthFixture(t, StageWaitingForPlanApproval)
	f.seedSameHash(t, AuthorizationHuman)
	before := f.state(t).Authorization

	if _, err := f.run("plan", false, ""); err != nil {
		t.Fatalf("bare plan, no flag: %v", err)
	}
	if !bytes.Equal(before, f.state(t).Authorization) {
		t.Errorf("authorization = %s, want it unchanged when the flag is omitted", f.state(t).Authorization)
	}
}

func TestRun_Persist_PlanFileCannotBeResolved_FailsWithoutWriting(t *testing.T) {
	setUnattended(t)
	f := newAuthFixture(t, StagePrepared)
	if err := os.Remove(f.planPath); err != nil {
		t.Fatalf("remove plan: %v", err)
	}
	before := f.stateBytes(t)

	out, err := f.run("plan", false, "held")
	assertRefused(t, f, before, out, err, ErrPlanNotFound, StagePrepared)
}

// -- `plan --approve`, unattended, a real transition -----------------------------

func TestRun_ApproveUnattended_FromWaiting_Matrix(t *testing.T) {
	setUnattended(t)
	type seed func(t *testing.T, f *authFixture)
	cases := []struct {
		name     string
		seed     seed
		sentinel error // nil: the approve must succeed
	}{
		{"held", func(t *testing.T, f *authFixture) { f.seedSameHash(t, AuthorizationHeld) }, ErrAuthorizationHeld},
		{"human, plan changed since approval", func(t *testing.T, f *authFixture) {
			f.seedRecord(t, AuthorizationHuman, otherHash, AuthorizationSourceCLI)
		}, ErrAuthorizationChanged},
		{"no record (legacy)", func(t *testing.T, f *authFixture) {}, ErrAuthorizationUnrecorded},
		{"unreadable record", func(t *testing.T, f *authFixture) { f.seedRaw(t, `{"kind":"bogus"}`) }, ErrAuthorizationUnreadable},
		{"human, same plan", func(t *testing.T, f *authFixture) { f.seedSameHash(t, AuthorizationHuman) }, nil},
	}
	for _, k := range autonomousKinds {
		cases = append(cases,
			struct {
				name     string
				seed     seed
				sentinel error
			}{string(k) + ", same plan", func(t *testing.T, f *authFixture) { f.seedSameHash(t, k) }, nil},
			struct {
				name     string
				seed     seed
				sentinel error
			}{string(k) + ", plan changed (a mismatch on any non-held kind is refused)", func(t *testing.T, f *authFixture) {
				f.seedRecord(t, k, otherHash, "")
			}, ErrAuthorizationChanged},
		)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newAuthFixture(t, StageWaitingForPlanApproval)
			tc.seed(t, f)
			before := f.stateBytes(t)

			out, err := f.approve()
			if tc.sentinel != nil {
				assertRefused(t, f, before, out, err, tc.sentinel, StageWaitingForPlanApproval)
				if got := f.state(t).Stage; got != StageWaitingForPlanApproval {
					t.Errorf("persisted stage = %q, want it left at waiting_for_plan_approval", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("plan --approve: %v", err)
			}
			if out.State != string(StagePlanApproved) || len(out.Errors) != 0 {
				t.Errorf("Output = state %q errors %v, want plan_approved with no errors", out.State, out.Errors)
			}
		})
	}
}

func TestRun_ApproveUnattended_RefusalCarriesTheReleaseCommand(t *testing.T) {
	setUnattended(t)
	f := newAuthFixture(t, StageWaitingForPlanApproval)
	f.seedSameHash(t, AuthorizationHeld)
	out, _ := f.approve()
	if len(out.Errors) != 1 || !strings.Contains(out.Errors[0], "cenci dispatch approve 42") {
		t.Errorf("Errors = %v, want one entry naming `cenci dispatch approve 42`", out.Errors)
	}
}

func TestRun_ApproveUnattended_PlanFileCannotBeResolved_IsRefused(t *testing.T) {
	setUnattended(t)
	f := newAuthFixture(t, StageWaitingForPlanApproval)
	f.seedSameHash(t, AuthorizationLean)
	if err := os.Remove(f.planPath); err != nil {
		t.Fatalf("remove plan: %v", err)
	}
	before := f.stateBytes(t)

	out, err := f.approve()
	assertRefused(t, f, before, out, err, ErrPlanNotFound, StageWaitingForPlanApproval)
}

// -- `plan --approve`, unattended, a no-op at or past plan_approved ---------------

func TestRun_ApproveUnattended_NoOp_Matrix(t *testing.T) {
	setUnattended(t)
	for _, stage := range []Stage{StagePlanApproved, StageExecuted, StageReviewed} {
		t.Run(string(stage), func(t *testing.T) {
			t.Run("non-held record is admitted without a hash re-check", func(t *testing.T) {
				f := newAuthFixture(t, stage)
				f.seedRecord(t, AuthorizationLean, otherHash, "")
				out, err := f.approve()
				if err != nil {
					t.Fatalf("plan --approve no-op: %v", err)
				}
				if out.State != string(stage) {
					t.Errorf("State = %q, want unchanged %q", out.State, stage)
				}
			})
			t.Run("no record is admitted (legacy in-flight execution)", func(t *testing.T) {
				f := newAuthFixture(t, stage)
				if _, err := f.approve(); err != nil {
					t.Fatalf("plan --approve no-op with no record: %v", err)
				}
				if _, class := f.record(t); class != AuthorizationAbsent {
					t.Errorf("class = %q, want absent: a no-op must not invent a record", class)
				}
			})
			t.Run("held record is refused", func(t *testing.T) {
				f := newAuthFixture(t, stage)
				f.seedSameHash(t, AuthorizationHeld)
				before := f.stateBytes(t)
				out, err := f.approve()
				assertRefused(t, f, before, out, err, ErrAuthorizationHeld, stage)
			})
			t.Run("unreadable record is refused", func(t *testing.T) {
				f := newAuthFixture(t, stage)
				f.seedRaw(t, `{"kind":"bogus"}`)
				before := f.stateBytes(t)
				out, err := f.approve()
				assertRefused(t, f, before, out, err, ErrAuthorizationUnreadable, stage)
			})
		})
	}
}

// -- `plan --approve`, attended --------------------------------------------------

func TestRun_ApproveAttended_RecordsHumanForTheCurrentPlan(t *testing.T) {
	setAttended(t)
	cases := []struct {
		name string
		seed func(t *testing.T, f *authFixture)
	}{
		{"held record", func(t *testing.T, f *authFixture) { f.seedSameHash(t, AuthorizationHeld) }},
		{"absent record", func(t *testing.T, f *authFixture) {}},
		{"human record for other plan bytes", func(t *testing.T, f *authFixture) {
			f.seedRecord(t, AuthorizationHuman, otherHash, AuthorizationSourceCLI)
		}},
		{"autonomous record for other plan bytes", func(t *testing.T, f *authFixture) {
			f.seedRecord(t, AuthorizationLean, otherHash, "")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newAuthFixture(t, StageWaitingForPlanApproval)
			tc.seed(t, f)

			out, err := f.approve()
			if err != nil {
				t.Fatalf("attended plan --approve: %v", err)
			}
			if out.State != string(StagePlanApproved) {
				t.Errorf("State = %q, want plan_approved", out.State)
			}
			rec, class := f.record(t)
			if class != AuthorizationRecorded || rec.Kind != AuthorizationHuman || rec.Source != AuthorizationSourceAttendedLaunch || rec.PlanSHA256 != f.hash(t) {
				t.Errorf("record = %+v (%s), want human/attended-launch bound to the current plan hash", rec, class)
			}
		})
	}
}

func TestRun_ApproveAttended_MatchingAutonomousRecord_IsLeftUnchanged(t *testing.T) {
	setAttended(t)
	for _, kind := range autonomousKinds {
		t.Run(string(kind), func(t *testing.T) {
			f := newAuthFixture(t, StageWaitingForPlanApproval)
			f.seedSameHash(t, kind)
			before := f.state(t).Authorization

			if _, err := f.approve(); err != nil {
				t.Fatalf("attended plan --approve: %v", err)
			}
			if !bytes.Equal(before, f.state(t).Authorization) {
				t.Errorf("authorization = %s, want the matching %s record unchanged", f.state(t).Authorization, kind)
			}
		})
	}
}

func TestRun_ApproveAttended_MatchingHumanRecord_IsLeftUnchanged(t *testing.T) {
	setAttended(t)
	f := newAuthFixture(t, StageWaitingForPlanApproval)
	f.seedSameHash(t, AuthorizationHuman)
	before := f.state(t).Authorization
	if _, err := f.approve(); err != nil {
		t.Fatalf("attended plan --approve: %v", err)
	}
	if !bytes.Equal(before, f.state(t).Authorization) {
		t.Errorf("authorization = %s, want the cli-approved record kept as is", f.state(t).Authorization)
	}
}

func TestRun_ApproveAttended_UnreadableRecord_IsRefusedPointingAtDispatchApprove(t *testing.T) {
	setAttended(t)
	f := newAuthFixture(t, StageWaitingForPlanApproval)
	f.seedRaw(t, `{"kind":"bogus"}`)
	before := f.stateBytes(t)

	out, err := f.approve()
	assertRefused(t, f, before, out, err, ErrAuthorizationUnreadable, StageWaitingForPlanApproval)
	if !strings.Contains(out.Errors[0], "cenci dispatch approve 42") {
		t.Errorf("Errors = %v, want it to point at `cenci dispatch approve 42`", out.Errors)
	}
}

func TestRun_ApproveAttended_NoOp(t *testing.T) {
	setAttended(t)
	t.Run("held record is released to human for the current plan", func(t *testing.T) {
		f := newAuthFixture(t, StageExecuted)
		f.seedSameHash(t, AuthorizationHeld)
		if _, err := f.approve(); err != nil {
			t.Fatalf("attended no-op approve: %v", err)
		}
		rec, _ := f.record(t)
		if rec.Kind != AuthorizationHuman || rec.Source != AuthorizationSourceAttendedLaunch || rec.PlanSHA256 != f.hash(t) {
			t.Errorf("record = %+v, want human/attended-launch for the current plan", rec)
		}
	})
	t.Run("absent record stays absent", func(t *testing.T) {
		f := newAuthFixture(t, StageExecuted)
		if _, err := f.approve(); err != nil {
			t.Fatalf("attended no-op approve: %v", err)
		}
		if _, class := f.record(t); class != AuthorizationAbsent {
			t.Errorf("class = %q, want absent", class)
		}
	})
	t.Run("unreadable record is refused", func(t *testing.T) {
		f := newAuthFixture(t, StageExecuted)
		f.seedRaw(t, `[]`)
		before := f.stateBytes(t)
		out, err := f.approve()
		assertRefused(t, f, before, out, err, ErrAuthorizationUnreadable, StageExecuted)
	})
}

func TestRun_ApproveFromHostConfigOrigin_CountsAsAttended(t *testing.T) {
	t.Setenv(AttendedEnv, "0")
	t.Setenv(AttendedOriginEnv, AttendedOriginHostConfig)
	f := newAuthFixture(t, StageWaitingForPlanApproval)
	f.seedSameHash(t, AuthorizationHeld)

	if _, err := f.approve(); err != nil {
		t.Fatalf("plan --approve from a host-config sandbox session: %v", err)
	}
	if rec, _ := f.record(t); rec.Kind != AuthorizationHuman {
		t.Errorf("kind = %q, want human (a human `cenci open` session)", rec.Kind)
	}
}

func TestRun_ApproveFromPinnedUnattended_IsNotAttended(t *testing.T) {
	t.Setenv(AttendedEnv, "0")
	t.Setenv(AttendedOriginEnv, "pinned")
	f := newAuthFixture(t, StageWaitingForPlanApproval)
	f.seedSameHash(t, AuthorizationHeld)
	before := f.stateBytes(t)

	out, err := f.approve()
	assertRefused(t, f, before, out, err, ErrAuthorizationHeld, StageWaitingForPlanApproval)
}

// A pane-mode session (CENCI_ATTENDED=0 plus CENCI_STOP_QUESTIONS=pane) that
// answers a stop question in its pane is still not a human approver (#1630
// P8): `plan --approve` refuses with the same sentinel per record class as a
// ticket-mode unattended session, and the state file stays byte-identical.
func TestRun_ApproveUnattended_PaneMode_IsRefused(t *testing.T) {
	cases := []struct {
		name     string
		seed     func(t *testing.T, f *authFixture)
		sentinel error
	}{
		{"held plan", func(t *testing.T, f *authFixture) { f.seedSameHash(t, AuthorizationHeld) }, ErrAuthorizationHeld},
		{"no record (legacy)", func(t *testing.T, f *authFixture) {}, ErrAuthorizationUnrecorded},
		{"human approval of an earlier plan", func(t *testing.T, f *authFixture) {
			f.seedRecord(t, AuthorizationHuman, otherHash, AuthorizationSourceCLI)
		}, ErrAuthorizationChanged},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setPaneMode(t, "0", "pinned")
			f := newAuthFixture(t, StageWaitingForPlanApproval)
			tc.seed(t, f)
			before := f.stateBytes(t)

			out, err := f.approve()
			assertRefused(t, f, before, out, err, tc.sentinel, StageWaitingForPlanApproval)
		})
	}
}

// The pin without an origin marker is the dispatch shape on the host (the
// sandbox adds the marker only for a host-config `cenci open`).
func TestRun_ApproveUnattended_PaneModeWithoutOriginMarker_IsRefused(t *testing.T) {
	setPaneMode(t, "0", "")
	f := newAuthFixture(t, StageWaitingForPlanApproval)
	f.seedSameHash(t, AuthorizationHeld)
	before := f.stateBytes(t)

	out, err := f.approve()
	assertRefused(t, f, before, out, err, ErrAuthorizationHeld, StageWaitingForPlanApproval)
}

// -- ApproveHeldPlan (`cenci dispatch approve`) -----------------------------------

func approveOpts(f *authFixture) ApproveOpts {
	return ApproveOpts{ID: "42", RepoRoot: f.repoRoot, StateDir: f.stateDir}
}

func TestApproveHeldPlan_ReleasesAHeldPlan(t *testing.T) {
	setAttended(t)
	f := newAuthFixture(t, StageWaitingForPlanApproval)
	f.seedSameHash(t, AuthorizationHeld)

	res, err := ApproveHeldPlan(approveOpts(f))
	if err != nil {
		t.Fatalf("ApproveHeldPlan: %v", err)
	}
	if !res.Released || res.PlanPath != f.planPath || res.Fingerprint != f.hash(t) {
		t.Errorf("result = %+v, want released for %s with fingerprint %s", res, f.planPath, f.hash(t))
	}
	rec, class := f.record(t)
	if class != AuthorizationRecorded || rec.Kind != AuthorizationHuman || rec.Source != AuthorizationSourceCLI || rec.PlanSHA256 != f.hash(t) {
		t.Errorf("record = %+v (%s), want human/cli bound to the plan hash", rec, class)
	}
	if got := f.state(t).Stage; got != StageWaitingForPlanApproval {
		t.Errorf("stage = %q, want unchanged: approve records authorization, it does not advance the pipeline", got)
	}
	if res.ReplacedKind != string(AuthorizationHeld) {
		t.Errorf("ReplacedKind = %q, want held", res.ReplacedKind)
	}
}

func TestApproveHeldPlan_ThenUnattendedApproveAdvances(t *testing.T) {
	setAttended(t)
	f := newAuthFixture(t, StageWaitingForPlanApproval)
	f.seedSameHash(t, AuthorizationHeld)
	if _, err := ApproveHeldPlan(approveOpts(f)); err != nil {
		t.Fatalf("ApproveHeldPlan: %v", err)
	}

	setUnattended(t)
	out, err := f.approve()
	if err != nil || out.State != string(StagePlanApproved) {
		t.Fatalf("unattended plan --approve after release: state %q err %v, want plan_approved", out.State, err)
	}
}

func TestApproveHeldPlan_ChangedPlanNeedsFreshApproval(t *testing.T) {
	setAttended(t)
	f := newAuthFixture(t, StageWaitingForPlanApproval)
	f.seedSameHash(t, AuthorizationHeld)
	if _, err := ApproveHeldPlan(approveOpts(f)); err != nil {
		t.Fatalf("first approve: %v", err)
	}
	f.changePlan(t)

	setUnattended(t)
	before := f.stateBytes(t)
	out, err := f.approve()
	assertRefused(t, f, before, out, err, ErrAuthorizationChanged, StageWaitingForPlanApproval)

	setAttended(t)
	res, err := ApproveHeldPlan(approveOpts(f))
	if err != nil || !res.Released {
		t.Fatalf("second approve: released=%v err=%v, want the changed plan released again", res.Released, err)
	}
	if res.ReplacedKind != string(AuthorizationHuman) {
		t.Errorf("ReplacedKind = %q, want human (the stale approval)", res.ReplacedKind)
	}
	if rec, _ := f.record(t); rec.PlanSHA256 != f.hash(t) {
		t.Errorf("planSha256 = %q, want the new plan hash %q", rec.PlanSHA256, f.hash(t))
	}
}

func TestApproveHeldPlan_NoRecord_WritesHumanAndReplacesNothing(t *testing.T) {
	setAttended(t)
	f := newAuthFixture(t, StageWaitingForPlanApproval)

	res, err := ApproveHeldPlan(approveOpts(f))
	if err != nil || !res.Released {
		t.Fatalf("approve with no record: released=%v err=%v", res.Released, err)
	}
	if res.ReplacedKind != "" {
		t.Errorf("ReplacedKind = %q, want none", res.ReplacedKind)
	}
	if rec, _ := f.record(t); rec.Kind != AuthorizationHuman {
		t.Errorf("kind = %q, want human", rec.Kind)
	}
}

func TestApproveHeldPlan_NoStateFile_CreatesOneAtTheCanonicalPath(t *testing.T) {
	setAttended(t)
	repoRoot := t.TempDir()
	mustWriteValidAdoptPlan(t, repoRoot, "42", "add-thing")

	res, err := ApproveHeldPlan(ApproveOpts{ID: "42", RepoRoot: repoRoot})
	if err != nil || !res.Released {
		t.Fatalf("approve with no state file: released=%v err=%v", res.Released, err)
	}
	s, lerr := loadState(filepath.Join(repoRoot, ".cenci", "pipeline", "42.json"))
	if lerr != nil {
		t.Fatalf("state file: %v", lerr)
	}
	if rec, class := ParseAuthorization(s.Authorization); class != AuthorizationRecorded || rec.Kind != AuthorizationHuman {
		t.Errorf("record = %+v (%s), want human", rec, class)
	}
	if s.ID != "42" || s.SchemaVersion != CurrentSchemaVersion {
		t.Errorf("state = %+v, want id 42 at the current schema version", s)
	}
}

func TestApproveHeldPlan_UnreadableRecord_IsOverwrittenAndTheRawKindReported(t *testing.T) {
	setAttended(t)
	cases := []struct {
		name, raw, wantKind string
	}{
		{"unknown kind", `{"kind":"bogus"}`, "bogus"},
		{"malformed hash", `{"kind":"lean","planSha256":"nothex"}`, "lean"},
		{"not an object", `"x"`, "unreadable"},
		{"hostile kind text is never echoed", "{\"kind\":\"a\\u001b[31mb\"}", "unreadable"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newAuthFixture(t, StageWaitingForPlanApproval)
			f.seedRaw(t, tc.raw)

			res, err := ApproveHeldPlan(approveOpts(f))
			if err != nil || !res.Released {
				t.Fatalf("approve: released=%v err=%v", res.Released, err)
			}
			if res.ReplacedKind != tc.wantKind {
				t.Errorf("ReplacedKind = %q, want %q", res.ReplacedKind, tc.wantKind)
			}
			if rec, class := f.record(t); class != AuthorizationRecorded || rec.Kind != AuthorizationHuman {
				t.Errorf("record = %+v (%s), want it overwritten with human", rec, class)
			}
		})
	}
}

func TestApproveHeldPlan_NotHeld_IsANoOpAndLeavesTheFileByteIdentical(t *testing.T) {
	setAttended(t)
	for _, kind := range append([]AuthorizationKind{AuthorizationHuman}, autonomousKinds...) {
		t.Run(string(kind), func(t *testing.T) {
			f := newAuthFixture(t, StageWaitingForPlanApproval)
			f.seedSameHash(t, kind)
			before := f.stateBytes(t)

			res, err := ApproveHeldPlan(approveOpts(f))
			if err != nil {
				t.Fatalf("approve: %v", err)
			}
			if res.Released || res.Kind != kind {
				t.Errorf("result = %+v, want not released with kind %s", res, kind)
			}
			if after := f.stateBytes(t); !bytes.Equal(before, after) {
				t.Errorf("state file changed:\nbefore: %s\nafter:  %s", before, after)
			}
		})
	}
}

func TestApproveHeldPlan_UnattendedIsRefusedWithNoWriteAtAll(t *testing.T) {
	setUnattended(t)
	t.Run("existing state is byte-identical", func(t *testing.T) {
		f := newAuthFixture(t, StageWaitingForPlanApproval)
		f.seedSameHash(t, AuthorizationHeld)
		before := f.stateBytes(t)

		_, err := ApproveHeldPlan(approveOpts(f))
		if !errors.Is(err, ErrAttendedRequired) {
			t.Fatalf("error = %v, want errors.Is(_, ErrAttendedRequired)", err)
		}
		if after := f.stateBytes(t); !bytes.Equal(before, after) {
			t.Errorf("state file changed on a refusal:\nbefore: %s\nafter:  %s", before, after)
		}
	})
	t.Run("nothing is created for a ticket with no state", func(t *testing.T) {
		repoRoot := t.TempDir()
		mustWriteValidAdoptPlan(t, repoRoot, "42", "add-thing")
		if _, err := ApproveHeldPlan(ApproveOpts{ID: "42", RepoRoot: repoRoot}); !errors.Is(err, ErrAttendedRequired) {
			t.Fatalf("error = %v, want ErrAttendedRequired", err)
		}
		if _, err := os.Stat(filepath.Join(repoRoot, ".cenci")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf(".cenci stat err = %v, want not-exist: a refused approve writes nothing", err)
		}
	})
	t.Run("a pinned-unattended origin marker is still unattended", func(t *testing.T) {
		t.Setenv(AttendedOriginEnv, "pinned")
		f := newAuthFixture(t, StageWaitingForPlanApproval)
		if _, err := ApproveHeldPlan(approveOpts(f)); !errors.Is(err, ErrAttendedRequired) {
			t.Fatalf("error = %v, want ErrAttendedRequired", err)
		}
	})
}

// Releasing a held plan from the pane is out of scope (#1630 P24): with
// CENCI_STOP_QUESTIONS=pane and the unattended pin, ApproveHeldPlan keeps
// refusing and writes nothing.
func TestApproveHeldPlan_PaneMode_IsRefusedWithNoWriteAtAll(t *testing.T) {
	setPaneMode(t, "0", "pinned")
	t.Run("existing state is byte-identical", func(t *testing.T) {
		f := newAuthFixture(t, StageWaitingForPlanApproval)
		f.seedSameHash(t, AuthorizationHeld)
		before := f.stateBytes(t)

		res, err := ApproveHeldPlan(approveOpts(f))
		if !errors.Is(err, ErrAttendedRequired) {
			t.Fatalf("error = %v, want errors.Is(_, ErrAttendedRequired)", err)
		}
		if res.Released {
			t.Errorf("result = %+v, want not released", res)
		}
		if after := f.stateBytes(t); !bytes.Equal(before, after) {
			t.Errorf("state file changed on a refusal:\nbefore: %s\nafter:  %s", before, after)
		}
		if rec, _ := f.record(t); rec.Kind != AuthorizationHeld {
			t.Errorf("kind = %q, want the plan still held", rec.Kind)
		}
	})
	t.Run("no origin marker is the same refusal", func(t *testing.T) {
		t.Setenv(AttendedOriginEnv, "")
		f := newAuthFixture(t, StageWaitingForPlanApproval)
		f.seedSameHash(t, AuthorizationHeld)
		before := f.stateBytes(t)

		if _, err := ApproveHeldPlan(approveOpts(f)); !errors.Is(err, ErrAttendedRequired) {
			t.Fatalf("error = %v, want ErrAttendedRequired", err)
		}
		if after := f.stateBytes(t); !bytes.Equal(before, after) {
			t.Errorf("state file changed on a refusal:\nbefore: %s\nafter:  %s", before, after)
		}
	})
}

func TestApproveHeldPlan_PlanFileProblems_WriteNothing(t *testing.T) {
	setAttended(t)
	t.Run("no plan file", func(t *testing.T) {
		f := newAuthFixture(t, StageWaitingForPlanApproval)
		if err := os.Remove(f.planPath); err != nil {
			t.Fatalf("remove plan: %v", err)
		}
		before := f.stateBytes(t)
		_, err := ApproveHeldPlan(approveOpts(f))
		if !errors.Is(err, ErrPlanNotFound) {
			t.Fatalf("error = %v, want errors.Is(_, ErrPlanNotFound)", err)
		}
		if err.Error() != "no plan file for #42" {
			t.Errorf("message = %q, want exactly %q", err.Error(), "no plan file for #42")
		}
		if !bytes.Equal(before, f.stateBytes(t)) {
			t.Error("state file changed")
		}
	})
	t.Run("two plan files name both paths", func(t *testing.T) {
		f := newAuthFixture(t, StageWaitingForPlanApproval)
		second := mustWriteValidAdoptPlan(t, f.repoRoot, "42", "add-thing-v2")
		before := f.stateBytes(t)
		_, err := ApproveHeldPlan(approveOpts(f))
		if !errors.Is(err, ErrMultiplePlans) {
			t.Fatalf("error = %v, want errors.Is(_, ErrMultiplePlans)", err)
		}
		if !strings.Contains(err.Error(), f.planPath) || !strings.Contains(err.Error(), second) {
			t.Errorf("message = %q, want both plan paths named", err.Error())
		}
		if !bytes.Equal(before, f.stateBytes(t)) {
			t.Error("state file changed")
		}
	})
	t.Run("awaiting-input draft", func(t *testing.T) {
		f := newAuthFixture(t, StageWaitingForInput)
		fields := defaultPlanFields("42", "add-thing", "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef", "2026-07-20T20:00:00Z")
		fields["status"] = "awaiting-input"
		writePlanFile(t, f.repoRoot, "42", "add-thing", fields, validPlanBody)
		before := f.stateBytes(t)
		_, err := ApproveHeldPlan(approveOpts(f))
		if !errors.Is(err, ErrPlanAwaitingInput) {
			t.Fatalf("error = %v, want errors.Is(_, ErrPlanAwaitingInput)", err)
		}
		for _, want := range []string{"answer the escalation on the ticket", "gate stop", "re-run /cenci:implement 42 attended"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("message = %q, want it to contain %q", err.Error(), want)
			}
		}
		if !bytes.Equal(before, f.stateBytes(t)) {
			t.Error("state file changed")
		}
	})
}

func TestApproveHeldPlan_StateAccessFailures_WriteNothing(t *testing.T) {
	setAttended(t)
	t.Run("unreadable state file", func(t *testing.T) {
		f := newAuthFixture(t, StageWaitingForPlanApproval)
		if err := os.WriteFile(f.statePath(), []byte("{not json"), 0o644); err != nil {
			t.Fatalf("corrupt state: %v", err)
		}
		before := f.stateBytes(t)
		if _, err := ApproveHeldPlan(approveOpts(f)); err == nil {
			t.Fatal("want an error for an unreadable state file, got nil")
		}
		if !bytes.Equal(before, f.stateBytes(t)) {
			t.Error("state file changed")
		}
	})
	t.Run("symlinked .cenci/pipeline level", func(t *testing.T) {
		repoRoot := t.TempDir()
		mustWriteValidAdoptPlan(t, repoRoot, "42", "add-thing")
		outside := t.TempDir()
		if err := os.MkdirAll(filepath.Join(repoRoot, ".cenci"), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.Symlink(outside, filepath.Join(repoRoot, ".cenci", "pipeline")); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		if _, err := ApproveHeldPlan(ApproveOpts{ID: "42", RepoRoot: repoRoot}); err == nil {
			t.Fatal("want an error for a symlinked .cenci/pipeline, got nil")
		}
		if entries, _ := os.ReadDir(outside); len(entries) != 0 {
			t.Errorf("the symlink target now holds %d entries, want none written", len(entries))
		}
	})
}

func TestApproveHeldPlan_InvalidID_IsRejected(t *testing.T) {
	setAttended(t)
	if _, err := ApproveHeldPlan(ApproveOpts{ID: "../x", RepoRoot: t.TempDir()}); err == nil {
		t.Fatal("want an error for a non-numeric id, got nil")
	}
}

// -- hold reason (#1695) -----------------------------------------------------------
//
// `plan --authorization held --hold-reason <code> [--hold-match
// <code>:<pattern>=<location> ...]` records why a plan was held. Round trips,
// refusals and replacement run through Run against real state files. The
// parser matrix is a unit test on purpose: ParseAuthorization's real input is an
// agent-writable state file, so the unreadable classes (an ESC or C1 character,
// a reason on a non-held kind, an unknown code) cannot be driven through the CLI,
// whose write-time validation refuses them first.

const (
	holdPatAuth    = "*auth*"
	holdLocAuth    = "src/auth/x.go"
	holdPatMigrate = "*migrat*"
	holdLocMigrate = "db/migrations/001.sql"
	holdPatDrop    = "drop table"
	holdHeadingMod = "### Files to Modify"
	holdConfigPat  = "security.sensitivePaths"
)

func holdMatchArg(code, pattern, location string) string {
	return code + ":" + pattern + "=" + location
}

// runHeld is `plan --authorization held` with the given hold flags.
func (f *authFixture) runHeld(reasons, matches []string) (Output, error) {
	return Run(Opts{Stage: "plan", ID: "42", Authorization: "held", HoldReasons: reasons, HoldMatches: matches, RepoRoot: f.repoRoot, StateDir: f.stateDir})
}

// authRaw is the authorization field of the state file as a decoded object.
func (f *authFixture) authRaw(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(f.state(t).Authorization, &m); err != nil {
		t.Fatalf("decode authorization %s: %v", f.state(t).Authorization, err)
	}
	return m
}

func TestRun_PersistHeldWithReason_RoundTripsEachCode(t *testing.T) {
	setUnattended(t)
	cases := []struct {
		code    HoldCode
		matches []string
		want    []HoldMatch
	}{
		{HoldSensitivePath, []string{holdMatchArg("sensitive-path", holdPatAuth, holdLocAuth)}, []HoldMatch{{holdPatAuth, holdLocAuth}}},
		{HoldDestructiveSignal, []string{holdMatchArg("destructive-signal", holdPatDrop, holdHeadingMod)}, []HoldMatch{{holdPatDrop, holdHeadingMod}}},
		{HoldOpenQuestion, nil, nil},
		{HoldSize, nil, nil},
		{HoldAttended, nil, nil},
		{HoldInteractive, nil, nil},
		{HoldEscalated, nil, nil},
		{HoldInconclusive, nil, nil},
	}
	for _, tc := range cases {
		t.Run(string(tc.code), func(t *testing.T) {
			f := newAuthFixture(t, StagePrepared)
			if _, err := f.runHeld([]string{string(tc.code)}, tc.matches); err != nil {
				t.Fatalf("plan --authorization held --hold-reason %s: %v", tc.code, err)
			}
			rec, class := f.record(t)
			if class != AuthorizationRecorded || rec.Kind != AuthorizationHeld || rec.PlanSHA256 != f.hash(t) {
				t.Fatalf("record = %+v (%s), want held bound to the plan hash", rec, class)
			}
			if len(rec.Reason) != 1 || rec.Reason[0].Code != tc.code {
				t.Fatalf("reason = %+v, want exactly the condition %s", rec.Reason, tc.code)
			}
			if got := rec.Reason[0].Matches; len(got) != len(tc.want) || (len(got) > 0 && got[0] != tc.want[0]) {
				t.Errorf("matches = %+v, want %+v", got, tc.want)
			}
			if rec.Reason[0].Omitted != 0 {
				t.Errorf("omitted = %d, want 0", rec.Reason[0].Omitted)
			}
			if _, has := f.authRaw(t)["reason"]; !has {
				t.Error("the authorization object has no reason field")
			}
		})
	}
}

func TestRun_PersistHeldWithReason_KeepsEveryConditionInGivenOrder(t *testing.T) {
	setUnattended(t)
	f := newAuthFixture(t, StagePrepared)
	_, err := f.runHeld(
		[]string{"escalated", "sensitive-path", "open-question", "sensitive-path"},
		[]string{
			holdMatchArg("sensitive-path", holdPatAuth, holdLocAuth),
			holdMatchArg("sensitive-path", holdPatMigrate, holdLocMigrate),
		})
	if err != nil {
		t.Fatalf("held with several reasons: %v", err)
	}
	rec, _ := f.record(t)
	codes := codesOf(rec.Reason)
	if want := []HoldCode{HoldEscalated, HoldSensitivePath, HoldOpenQuestion}; !equalCodes(codes, want) {
		t.Fatalf("codes = %v, want %v (a repeated --hold-reason is kept once, at its first position)", codes, want)
	}
	if got := rec.Reason[1].Matches; len(got) != 2 || got[0] != (HoldMatch{holdPatAuth, holdLocAuth}) || got[1] != (HoldMatch{holdPatMigrate, holdLocMigrate}) {
		t.Errorf("matches = %+v, want both, in the order given", got)
	}
}

func equalCodes(a, b []HoldCode) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// A held call with no reason flags still records a held record, with no reason
// field at all: an older plugin's hold stays valid and reads "reason unrecorded".
func TestRun_PersistHeldWithoutReason_RecordsNoReasonField(t *testing.T) {
	setUnattended(t)
	f := newAuthFixture(t, StagePrepared)
	if _, err := f.run("plan", false, "held"); err != nil {
		t.Fatalf("plan --authorization held: %v", err)
	}
	rec, class := f.record(t)
	if class != AuthorizationRecorded || rec.Kind != AuthorizationHeld {
		t.Fatalf("record = %+v (%s), want held", rec, class)
	}
	if _, has := f.authRaw(t)["reason"]; has {
		t.Errorf("authorization = %s, want no reason field", f.state(t).Authorization)
	}
	if got := HoldSummary(rec.Reason); got != "reason unrecorded" {
		t.Errorf("summary = %q, want %q", got, "reason unrecorded")
	}
}

func TestRun_PersistHeld_ReasonDoesNotChangeThePlanHash(t *testing.T) {
	setUnattended(t)
	plain := newAuthFixture(t, StagePrepared)
	if _, err := plain.run("plan", false, "held"); err != nil {
		t.Fatalf("plain held: %v", err)
	}
	reasoned := newAuthFixture(t, StagePrepared)
	if _, err := reasoned.runHeld([]string{"open-question"}, nil); err != nil {
		t.Fatalf("reasoned held: %v", err)
	}
	pr, _ := plain.record(t)
	rr, _ := reasoned.record(t)
	if pr.PlanSHA256 != plain.hash(t) || rr.PlanSHA256 != reasoned.hash(t) {
		t.Errorf("planSha256 = %q / %q, want the SHA-256 of the plan file's exact bytes in both", pr.PlanSHA256, rr.PlanSHA256)
	}
	if pr.PlanSHA256 != rr.PlanSHA256 {
		t.Errorf("the same plan bytes hash differently with and without a reason: %q vs %q", pr.PlanSHA256, rr.PlanSHA256)
	}
}

func TestRun_PersistHeld_LegacyDecoderStillReadsAReasonedRecordAsHeld(t *testing.T) {
	setUnattended(t)
	f := newAuthFixture(t, StagePrepared)
	if _, err := f.runHeld([]string{"sensitive-path"}, []string{holdMatchArg("sensitive-path", holdPatAuth, holdLocAuth)}); err != nil {
		t.Fatalf("held: %v", err)
	}
	// The record shape before #1695: the four known fields, nothing else.
	var old struct {
		Kind       AuthorizationKind `json:"kind"`
		PlanSHA256 string            `json:"planSha256"`
		RecordedAt time.Time         `json:"recordedAt"`
		Source     string            `json:"source,omitempty"`
	}
	if err := json.Unmarshal(f.state(t).Authorization, &old); err != nil {
		t.Fatalf("an older binary cannot decode a reasoned record: %v", err)
	}
	if old.Kind != AuthorizationHeld || old.PlanSHA256 != f.hash(t) {
		t.Errorf("old decode = %+v, want held bound to the plan hash", old)
	}
}

func TestRun_PersistHeld_ReplanReplacesThePreviousReason(t *testing.T) {
	setUnattended(t)
	f := newAuthFixture(t, StagePrepared)
	if _, err := f.runHeld([]string{"sensitive-path", "size"}, []string{holdMatchArg("sensitive-path", holdPatAuth, holdLocAuth)}); err != nil {
		t.Fatalf("first held: %v", err)
	}
	if _, err := f.runHeld([]string{"open-question"}, nil); err != nil {
		t.Fatalf("second held: %v", err)
	}
	rec, _ := f.record(t)
	if len(rec.Reason) != 1 || rec.Reason[0].Code != HoldOpenQuestion {
		t.Fatalf("reason = %+v, want only the new open-question (a re-plan replaces the reason)", rec.Reason)
	}
	if strings.Contains(string(f.state(t).Authorization), "auth") {
		t.Errorf("authorization = %s, want no trace of the replaced reason", f.state(t).Authorization)
	}

	if _, err := f.run("plan", false, "held"); err != nil {
		t.Fatalf("third held, no reason: %v", err)
	}
	if _, has := f.authRaw(t)["reason"]; has {
		t.Errorf("authorization = %s, want a reasonless re-plan to drop the earlier reason", f.state(t).Authorization)
	}
}

func TestRun_HoldFlagMisuse_IsAUsageErrorAndLeavesTheStateByteIdentical(t *testing.T) {
	setAttended(t)
	cases := []struct {
		name    string
		opts    Opts
		wantMsg string
	}{
		{"reason with a non-held authorization", Opts{Stage: "plan", Authorization: "lean", HoldReasons: []string{"size"}}, ""},
		{"reason with trivial", Opts{Stage: "plan", Authorization: "trivial", HoldReasons: []string{"size"}}, ""},
		{"reason with lean-resumed", Opts{Stage: "plan", Authorization: "lean-resumed", HoldReasons: []string{"size"}}, ""},
		{"reason with lean-decided", Opts{Stage: "plan", Authorization: "lean-decided", HoldReasons: []string{"size"}}, ""},
		{"reason with no authorization", Opts{Stage: "plan", HoldReasons: []string{"size"}}, ""},
		{"match with no authorization", Opts{Stage: "plan", HoldMatches: []string{holdMatchArg("sensitive-path", holdPatAuth, holdLocAuth)}}, ""},
		{"reason with --approve", Opts{Stage: "plan", Approve: true, HoldReasons: []string{"size"}}, ""},
		{"reason with --approve and held", Opts{Stage: "plan", Approve: true, Authorization: "held", HoldReasons: []string{"size"}}, ""},
		{"reason on a non-plan stage", Opts{Stage: "execute", Authorization: "held", HoldReasons: []string{"size"}}, ""},
		{"reason on prepare", Opts{Stage: "prepare", HoldReasons: []string{"size"}}, ""},
		{"unknown code", Opts{Stage: "plan", Authorization: "held", HoldReasons: []string{"bogus-code"}}, "bogus-code"},
		{"empty code", Opts{Stage: "plan", Authorization: "held", HoldReasons: []string{""}}, ""},
		{"match without any reason", Opts{Stage: "plan", Authorization: "held", HoldMatches: []string{holdMatchArg("sensitive-path", holdPatAuth, holdLocAuth)}}, ""},
		{"match code missing from the reasons", Opts{Stage: "plan", Authorization: "held", HoldReasons: []string{"size"}, HoldMatches: []string{holdMatchArg("sensitive-path", holdPatAuth, holdLocAuth)}}, ""},
		{"match code is not a pattern code", Opts{Stage: "plan", Authorization: "held", HoldReasons: []string{"open-question"}, HoldMatches: []string{holdMatchArg("open-question", holdPatAuth, holdLocAuth)}}, ""},
		{"match code is unknown", Opts{Stage: "plan", Authorization: "held", HoldReasons: []string{"sensitive-path"}, HoldMatches: []string{holdMatchArg("nope", holdPatAuth, holdLocAuth)}}, "nope"},
		{"match without a colon", Opts{Stage: "plan", Authorization: "held", HoldReasons: []string{"sensitive-path"}, HoldMatches: []string{"sensitive-path"}}, ""},
		{"match without an equals", Opts{Stage: "plan", Authorization: "held", HoldReasons: []string{"sensitive-path"}, HoldMatches: []string{"sensitive-path:*auth*"}}, ""},
		{"pattern is empty", Opts{Stage: "plan", Authorization: "held", HoldReasons: []string{"destructive-signal"}, HoldMatches: []string{holdMatchArg("destructive-signal", "", holdHeadingMod)}}, ""},
		{"pattern is 65 bytes", Opts{Stage: "plan", Authorization: "held", HoldReasons: []string{"destructive-signal"}, HoldMatches: []string{holdMatchArg("destructive-signal", strings.Repeat("a", 65), holdHeadingMod)}}, ""},
		{"pattern has a forbidden character", Opts{Stage: "plan", Authorization: "held", HoldReasons: []string{"destructive-signal"}, HoldMatches: []string{holdMatchArg("destructive-signal", "drop;table", holdHeadingMod)}}, "drop;table"},
		{"pattern has a colon", Opts{Stage: "plan", Authorization: "held", HoldReasons: []string{"destructive-signal"}, HoldMatches: []string{"destructive-signal:a:b=" + holdHeadingMod}}, ""},
		{"location is empty", Opts{Stage: "plan", Authorization: "held", HoldReasons: []string{"sensitive-path"}, HoldMatches: []string{holdMatchArg("sensitive-path", holdPatAuth, "")}}, ""},
		{"location is 257 bytes", Opts{Stage: "plan", Authorization: "held", HoldReasons: []string{"sensitive-path"}, HoldMatches: []string{holdMatchArg("sensitive-path", holdPatAuth, strings.Repeat("a", 257))}}, ""},
		{"location has an ESC", Opts{Stage: "plan", Authorization: "held", HoldReasons: []string{"sensitive-path"}, HoldMatches: []string{holdMatchArg("sensitive-path", holdPatAuth, "src/\x1b[31mauth.go")}}, "\x1b"},
		{"location has a NUL", Opts{Stage: "plan", Authorization: "held", HoldReasons: []string{"sensitive-path"}, HoldMatches: []string{holdMatchArg("sensitive-path", holdPatAuth, "src/\x00auth.go")}}, ""},
		{"location has a newline", Opts{Stage: "plan", Authorization: "held", HoldReasons: []string{"sensitive-path"}, HoldMatches: []string{holdMatchArg("sensitive-path", holdPatAuth, "src/a\nb.go")}}, ""},
		{"location has DEL", Opts{Stage: "plan", Authorization: "held", HoldReasons: []string{"sensitive-path"}, HoldMatches: []string{holdMatchArg("sensitive-path", holdPatAuth, "src/\x7fauth.go")}}, ""},
		{"location has a C1 control", Opts{Stage: "plan", Authorization: "held", HoldReasons: []string{"sensitive-path"}, HoldMatches: []string{holdMatchArg("sensitive-path", holdPatAuth, "src/\u0085auth.go")}}, "\u0085"},
		{"location is not valid UTF-8", Opts{Stage: "plan", Authorization: "held", HoldReasons: []string{"sensitive-path"}, HoldMatches: []string{holdMatchArg("sensitive-path", holdPatAuth, "src/\xffauth.go")}}, "\xff"},
		// The closed allowlist: only the built-in pattern literals and the
		// literal security.sensitivePaths are ever stored, never a config glob.
		{"sensitive-path pattern is a config glob", Opts{Stage: "plan", Authorization: "held", HoldReasons: []string{"sensitive-path"}, HoldMatches: []string{holdMatchArg("sensitive-path", "internal/*custom*", holdLocAuth)}}, "custom"},
		{"sensitive-path pattern is a glob that fits the charset", Opts{Stage: "plan", Authorization: "held", HoldReasons: []string{"sensitive-path"}, HoldMatches: []string{holdMatchArg("sensitive-path", "*", holdLocAuth)}}, ""},
		{"destructive-signal location is not a scanned heading", Opts{Stage: "plan", Authorization: "held", HoldReasons: []string{"destructive-signal"}, HoldMatches: []string{holdMatchArg("destructive-signal", holdPatDrop, "src/db.sql")}}, "db.sql"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newAuthFixture(t, StageWaitingForPlanApproval)
			before := f.stateBytes(t)
			o := tc.opts
			o.ID, o.RepoRoot, o.StateDir = "42", f.repoRoot, f.stateDir

			out, err := Run(o)
			assertRefused(t, f, before, out, err, ErrAuthorizationUsage, StageWaitingForPlanApproval)
			if tc.wantMsg != "" {
				if strings.Contains(err.Error(), tc.wantMsg) {
					t.Errorf("error %q echoes the rejected raw value %q", err, tc.wantMsg)
				}
				for _, e := range out.Errors {
					if strings.Contains(e, tc.wantMsg) {
						t.Errorf("errors[] entry %q echoes the rejected raw value %q", e, tc.wantMsg)
					}
				}
			}
			if cerr := CheckAuthorizationOpts(o); !errors.Is(cerr, ErrAuthorizationUsage) {
				t.Errorf("CheckAuthorizationOpts = %v, want errors.Is(_, ErrAuthorizationUsage): the CLI refuses through the same check", cerr)
			}
		})
	}
}

func TestRun_HoldMatch_AcceptsEveryBuiltInSentinelAndTheConfigLiteral(t *testing.T) {
	setUnattended(t)
	for _, pat := range []string{"*auth*", "*login*", "*.pem", "*.key", "*.env*", "*api_key*", "*migrat*", "*schema*", "*stripe*", holdConfigPat} {
		t.Run(pat, func(t *testing.T) {
			f := newAuthFixture(t, StagePrepared)
			if _, err := f.runHeld([]string{"sensitive-path"}, []string{holdMatchArg("sensitive-path", pat, holdLocAuth)}); err != nil {
				t.Fatalf("held with pattern %q: %v", pat, err)
			}
			rec, _ := f.record(t)
			if len(rec.Reason) != 1 || len(rec.Reason[0].Matches) != 1 || rec.Reason[0].Matches[0].Pattern != pat {
				t.Errorf("reason = %+v, want the pattern %q stored as given", rec.Reason, pat)
			}
		})
	}
}

func TestRun_HoldMatch_DestructiveSignalPatternsAndHeadings(t *testing.T) {
	setUnattended(t)
	for _, tc := range []struct{ pattern, heading string }{
		{"drop table", "### Files to Modify"},
		{"push --force", "### Files to Create"},
		{"--force-with-lease", "### Implementation Order"},
		{"branch -D", "### Risks"},
		{"missing heading", "### Risks"},
		{"duplicate heading", "### Files to Modify"},
		{"unclosed fence", "### Implementation Order"},
	} {
		t.Run(tc.pattern+" under "+tc.heading, func(t *testing.T) {
			f := newAuthFixture(t, StagePrepared)
			if _, err := f.runHeld([]string{"destructive-signal"}, []string{holdMatchArg("destructive-signal", tc.pattern, tc.heading)}); err != nil {
				t.Fatalf("held: %v", err)
			}
			rec, _ := f.record(t)
			if len(rec.Reason) == 0 {
				t.Fatalf("record = %+v, want a reason", rec)
			}
			if got := rec.Reason[0].Matches; len(got) != 1 || got[0] != (HoldMatch{tc.pattern, tc.heading}) {
				t.Errorf("matches = %+v, want %q under %q", got, tc.pattern, tc.heading)
			}
		})
	}
}

// A location is a repo-relative path: the part after the first `=` may itself
// carry `=` and `:`.
func TestRun_HoldMatch_SplitsAtTheFirstColonThenTheFirstEquals(t *testing.T) {
	setUnattended(t)
	f := newAuthFixture(t, StagePrepared)
	loc := "src/a:b=c/auth.go"
	if _, err := f.runHeld([]string{"sensitive-path"}, []string{holdMatchArg("sensitive-path", holdPatAuth, loc)}); err != nil {
		t.Fatalf("held: %v", err)
	}
	rec, _ := f.record(t)
	if len(rec.Reason) == 0 {
		t.Fatalf("record = %+v, want a reason", rec)
	}
	if got := rec.Reason[0].Matches; len(got) != 1 || got[0] != (HoldMatch{holdPatAuth, loc}) {
		t.Errorf("matches = %+v, want pattern %q and location %q", got, holdPatAuth, loc)
	}
}

func authMatches(prefix string, n int) []string {
	var out []string
	for i := 0; i < n; i++ {
		out = append(out, holdMatchArg("sensitive-path", holdPatAuth, fmt.Sprintf("%s%02d.go", prefix, i)))
	}
	return out
}

func TestRun_PersistHeld_CapsMatchesAtTwentyAndCountsTheOmitted(t *testing.T) {
	setUnattended(t)
	for _, tc := range []struct{ given, wantStored, wantOmitted int }{
		{1, 1, 0},
		{20, 20, 0},
		{21, 20, 1},
		{25, 20, 5},
	} {
		t.Run(fmt.Sprintf("%d matches", tc.given), func(t *testing.T) {
			f := newAuthFixture(t, StagePrepared)
			if _, err := f.runHeld([]string{"sensitive-path"}, authMatches("src/auth/f", tc.given)); err != nil {
				t.Fatalf("held: %v", err)
			}
			rec, class := f.record(t)
			if class != AuthorizationRecorded || len(rec.Reason) == 0 {
				t.Fatalf("class = %q reason = %+v, want recorded with a reason", class, rec.Reason)
			}
			c := rec.Reason[0]
			if len(c.Matches) != tc.wantStored || c.Omitted != tc.wantOmitted {
				t.Fatalf("stored %d omitted %d, want %d and %d", len(c.Matches), c.Omitted, tc.wantStored, tc.wantOmitted)
			}
			if c.Matches[0].Location != "src/auth/f00.go" || c.Matches[len(c.Matches)-1].Location != fmt.Sprintf("src/auth/f%02d.go", tc.wantStored-1) {
				t.Errorf("stored locations = %v ... %v, want the first %d given", c.Matches[0], c.Matches[len(c.Matches)-1], tc.wantStored)
			}
			if tc.wantOmitted == 0 {
				if _, has := f.authRawCondition(t)["omitted"]; has {
					t.Error("a condition with nothing omitted carries an omitted field")
				}
			}
		})
	}
}

// authRawCondition is the first condition of the stored reason, as raw JSON.
func (f *authFixture) authRawCondition(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	var conds []map[string]json.RawMessage
	if err := json.Unmarshal(f.authRaw(t)["reason"], &conds); err != nil || len(conds) == 0 {
		t.Fatalf("reason is not a non-empty array: %s (%v)", f.authRaw(t)["reason"], err)
	}
	return conds[0]
}

// -- parser: reason -----------------------------------------------------------------

func TestParseAuthorization_Reason_Classes(t *testing.T) {
	hdr := func(kind string) string {
		return `{"kind":"` + kind + `","planSha256":"` + otherHash + `","recordedAt":"2026-01-02T03:04:05Z"`
	}
	held := hdr("held")
	match := func(pattern, location string) string {
		return `{"pattern":` + pattern + `,"location":` + location + `}`
	}
	sp := func(matches ...string) string {
		return `"reason":[{"code":"sensitive-path","matches":[` + strings.Join(matches, ",") + `]}]`
	}
	okMatch := match(`"*auth*"`, `"src/auth/x.go"`)
	manyMatches := func(n int) string {
		var ms []string
		for i := 0; i < n; i++ {
			ms = append(ms, match(`"*auth*"`, fmt.Sprintf(`"src/auth/f%02d.go"`, i)))
		}
		return strings.Join(ms, ",")
	}
	cases := []struct {
		name string
		raw  string
		want AuthorizationClass
	}{
		{"legacy held without reason", held + `}`, AuthorizationRecorded},
		{"held with a code-only reason", held + `,"reason":[{"code":"open-question"}]}`, AuthorizationRecorded},
		{"held with several conditions", held + `,"reason":[{"code":"escalated"},{"code":"inconclusive"},{"code":"size"}]}`, AuthorizationRecorded},
		{"held with a sensitive-path match", held + `,` + sp(okMatch) + `}`, AuthorizationRecorded},
		{"held with the config literal", held + `,` + sp(match(`"security.sensitivePaths"`, `"src/x.go"`)) + `}`, AuthorizationRecorded},
		{"held with a destructive-signal match", held + `,"reason":[{"code":"destructive-signal","matches":[` + match(`"missing heading"`, `"### Risks"`) + `]}]}`, AuthorizationRecorded},
		{"held with 20 matches", held + `,` + sp(manyMatches(20)) + `}`, AuthorizationRecorded},
		{"held with 20 matches and omitted", held + `,"reason":[{"code":"sensitive-path","matches":[` + manyMatches(20) + `],"omitted":5}]}`, AuthorizationRecorded},
		{"held with all eight codes", held + `,"reason":[{"code":"sensitive-path"},{"code":"destructive-signal"},{"code":"open-question"},{"code":"size"},{"code":"attended"},{"code":"interactive"},{"code":"escalated"},{"code":"inconclusive"}]}`, AuthorizationRecorded},

		{"reason on lean", hdr("lean") + `,"reason":[{"code":"size"}]}`, AuthorizationUnreadable},
		{"reason on trivial", hdr("trivial") + `,"reason":[{"code":"size"}]}`, AuthorizationUnreadable},
		{"reason on lean-resumed", hdr("lean-resumed") + `,"reason":[{"code":"size"}]}`, AuthorizationUnreadable},
		{"reason on lean-decided", hdr("lean-decided") + `,"reason":[{"code":"size"}]}`, AuthorizationUnreadable},
		{"reason on human", hdr("human") + `,"source":"cli","reason":[{"code":"size"}]}`, AuthorizationUnreadable},
		{"reason null", held + `,"reason":null}`, AuthorizationUnreadable},
		{"reason empty array", held + `,"reason":[]}`, AuthorizationUnreadable},
		{"reason is an object", held + `,"reason":{"code":"size"}}`, AuthorizationUnreadable},
		{"reason is a string", held + `,"reason":"size"}`, AuthorizationUnreadable},
		{"reason condition is a string", held + `,"reason":["size"]}`, AuthorizationUnreadable},
		{"unknown code", held + `,"reason":[{"code":"bogus"}]}`, AuthorizationUnreadable},
		{"empty code", held + `,"reason":[{"code":""}]}`, AuthorizationUnreadable},
		{"missing code", held + `,"reason":[{}]}`, AuthorizationUnreadable},
		{"wrong-case code", held + `,"reason":[{"code":"SIZE"}]}`, AuthorizationUnreadable},
		{"duplicate codes", held + `,"reason":[{"code":"size"},{"code":"size"}]}`, AuthorizationUnreadable},
		{"nine conditions", held + `,"reason":[{"code":"sensitive-path"},{"code":"destructive-signal"},{"code":"open-question"},{"code":"size"},{"code":"attended"},{"code":"interactive"},{"code":"escalated"},{"code":"inconclusive"},{"code":"size"}]}`, AuthorizationUnreadable},
		{"matches on open-question", held + `,"reason":[{"code":"open-question","matches":[` + okMatch + `]}]}`, AuthorizationUnreadable},
		{"matches on size", held + `,"reason":[{"code":"size","matches":[` + okMatch + `]}]}`, AuthorizationUnreadable},
		{"omitted on a code with no matches", held + `,"reason":[{"code":"size","omitted":3}]}`, AuthorizationUnreadable},
		{"21 matches", held + `,` + sp(manyMatches(21)) + `}`, AuthorizationUnreadable},
		{"omitted with fewer than 20 matches", held + `,"reason":[{"code":"sensitive-path","matches":[` + manyMatches(19) + `],"omitted":2}]}`, AuthorizationUnreadable},
		{"negative omitted", held + `,"reason":[{"code":"sensitive-path","matches":[` + manyMatches(20) + `],"omitted":-1}]}`, AuthorizationUnreadable},
		{"absurd omitted", held + `,"reason":[{"code":"sensitive-path","matches":[` + manyMatches(20) + `],"omitted":99999999999}]}`, AuthorizationUnreadable},
		{"omitted is a string", held + `,"reason":[{"code":"sensitive-path","matches":[` + manyMatches(20) + `],"omitted":"5"}]}`, AuthorizationUnreadable},
		{"matches is null", held + `,"reason":[{"code":"sensitive-path","matches":null}]}`, AuthorizationRecorded},
		{"empty pattern", held + `,` + sp(match(`""`, `"src/x.go"`)) + `}`, AuthorizationUnreadable},
		{"pattern with a forbidden character", held + `,` + sp(match(`"*auth*;"`, `"src/x.go"`)) + `}`, AuthorizationUnreadable},
		{"pattern longer than 64", held + `,` + sp(match(`"`+strings.Repeat("a", 65)+`"`, `"src/x.go"`)) + `}`, AuthorizationUnreadable},
		{"pattern is a config glob", held + `,` + sp(match(`"internal/*custom*"`, `"src/x.go"`)) + `}`, AuthorizationUnreadable},
		{"empty location", held + `,` + sp(match(`"*auth*"`, `""`)) + `}`, AuthorizationUnreadable},
		{"location longer than 256", held + `,` + sp(match(`"*auth*"`, `"`+strings.Repeat("a", 257)+`"`)) + `}`, AuthorizationUnreadable},
		{"location with ESC", held + `,` + sp(match(`"*auth*"`, `"src/\u001b[31mx.go"`)) + `}`, AuthorizationUnreadable},
		{"location with NUL", held + `,` + sp(match(`"*auth*"`, `"src/\u0000x.go"`)) + `}`, AuthorizationUnreadable},
		{"location with a newline", held + `,` + sp(match(`"*auth*"`, `"src/\nx.go"`)) + `}`, AuthorizationUnreadable},
		{"location with DEL", held + `,` + sp(match(`"*auth*"`, `"src/\u007fx.go"`)) + `}`, AuthorizationUnreadable},
		{"location with a C1 control", held + `,` + sp(match(`"*auth*"`, `"src/\u0085x.go"`)) + `}`, AuthorizationUnreadable},
		{"location with a bidi override", held + `,` + sp(match(`"*auth*"`, fmt.Sprintf(`"src/\u%04xx.go"`, 0x202e))) + `}`, AuthorizationUnreadable},
		{"destructive-signal location is not a heading", held + `,"reason":[{"code":"destructive-signal","matches":[` + match(`"drop table"`, `"src/db.sql"`) + `]}]}`, AuthorizationUnreadable},
		{"match missing its location", held + `,` + sp(`{"pattern":"*auth*"}`) + `}`, AuthorizationUnreadable},
		{"match missing its pattern", held + `,` + sp(`{"location":"src/x.go"}`) + `}`, AuthorizationUnreadable},
		{"match is a string", held + `,` + sp(`"src/x.go"`) + `}`, AuthorizationUnreadable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, got := ParseAuthorization(json.RawMessage(tc.raw))
			if got != tc.want {
				t.Fatalf("class = %q, want %q for %s", got, tc.want, tc.raw)
			}
			if got == AuthorizationUnreadable && (a.Reason != nil || a.Kind != "") {
				t.Errorf("an unreadable verdict returned data: %+v", a)
			}
		})
	}
}

func TestParseAuthorization_Reason_ReturnsTheStoredConditions(t *testing.T) {
	raw := `{"kind":"held","planSha256":"` + otherHash + `","recordedAt":"2026-01-02T03:04:05Z","reason":[` +
		`{"code":"sensitive-path","matches":[{"pattern":"*auth*","location":"src/auth/x.go"},{"pattern":"*migrat*","location":"db/m.sql"}],"omitted":0},` +
		`{"code":"open-question"}]}`
	a, class := ParseAuthorization(json.RawMessage(raw))
	if class != AuthorizationRecorded {
		t.Fatalf("class = %q, want recorded", class)
	}
	want := HoldReason{
		{Code: HoldSensitivePath, Matches: []HoldMatch{{"*auth*", "src/auth/x.go"}, {"*migrat*", "db/m.sql"}}},
		{Code: HoldOpenQuestion},
	}
	if len(a.Reason) != 2 || a.Reason[0].Code != want[0].Code || len(a.Reason[0].Matches) != 2 || a.Reason[0].Matches[1] != want[0].Matches[1] || a.Reason[1].Code != HoldOpenQuestion {
		t.Errorf("reason = %+v, want %+v", a.Reason, want)
	}
}

// -- renderers ------------------------------------------------------------------------

func TestHoldSummary_And_HoldFull(t *testing.T) {
	loc := func(n int) string { return fmt.Sprintf("src/auth/f%02d.go", n) }
	m := func(n int) HoldMatch { return HoldMatch{holdPatAuth, loc(n)} }
	var twenty []HoldMatch
	for i := 0; i < 20; i++ {
		twenty = append(twenty, m(i))
	}
	cases := []struct {
		name         string
		reason       HoldReason
		wantSummary  string
		wantFullPart []string
	}{
		{"nil reads unrecorded", nil, "reason unrecorded", []string{"reason unrecorded"}},
		{"empty reads unrecorded", HoldReason{}, "reason unrecorded", []string{"reason unrecorded"}},
		{"one code", HoldReason{{Code: HoldOpenQuestion}}, "open-question", []string{"open-question"}},
		{"codes in stored order", HoldReason{{Code: HoldEscalated}, {Code: HoldInconclusive}, {Code: HoldSize}}, "escalated, inconclusive, size", []string{"escalated; inconclusive; size"}},
		{"one match", HoldReason{{Code: HoldSensitivePath, Matches: []HoldMatch{m(0)}}}, "sensitive-path: " + loc(0) + " [*auth*]", []string{"sensitive-path (" + loc(0) + " [*auth*])"}},
		{"three matches show no more", HoldReason{{Code: HoldSensitivePath, Matches: []HoldMatch{m(0), m(1), m(2)}}},
			"sensitive-path: " + loc(0) + " [*auth*], " + loc(1) + " [*auth*], " + loc(2) + " [*auth*]", []string{loc(0), loc(1), loc(2)}},
		{"four matches truncate to three and +1 more", HoldReason{{Code: HoldSensitivePath, Matches: []HoldMatch{m(0), m(1), m(2), m(3)}}},
			"sensitive-path: " + loc(0) + " [*auth*], " + loc(1) + " [*auth*], " + loc(2) + " [*auth*], +1 more", []string{loc(3)}},
		{"twenty stored and five omitted show +22 more", HoldReason{{Code: HoldSensitivePath, Matches: twenty, Omitted: 5}},
			"sensitive-path: " + loc(0) + " [*auth*], " + loc(1) + " [*auth*], " + loc(2) + " [*auth*], +22 more", []string{loc(19), "+5 omitted"}},
		{"three matches in total across conditions, in stored order",
			HoldReason{
				{Code: HoldSensitivePath, Matches: []HoldMatch{m(0), m(1)}},
				{Code: HoldOpenQuestion},
				{Code: HoldDestructiveSignal, Matches: []HoldMatch{{holdPatDrop, holdHeadingMod}, {"rm -rf", "### Risks"}}},
			},
			"sensitive-path, open-question, destructive-signal: " + loc(0) + " [*auth*], " + loc(1) + " [*auth*], ### Files to Modify [drop table], +1 more",
			[]string{"sensitive-path (", "open-question", "destructive-signal (### Files to Modify [drop table], ### Risks [rm -rf])"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := HoldSummary(tc.reason); got != tc.wantSummary {
				t.Errorf("HoldSummary = %q, want %q", got, tc.wantSummary)
			}
			full := HoldFull(tc.reason)
			for _, part := range tc.wantFullPart {
				if !strings.Contains(full, part) {
					t.Errorf("HoldFull = %q, want it to contain %q", full, part)
				}
			}
			if strings.ContainsAny(HoldSummary(tc.reason)+full, "\n\x1b") {
				t.Errorf("a rendering holds a newline or ESC: %q / %q", HoldSummary(tc.reason), full)
			}
		})
	}
}

func TestHoldFull_ListsEveryStoredMatchAndTheOmittedCount(t *testing.T) {
	var ms []HoldMatch
	for i := 0; i < 20; i++ {
		ms = append(ms, HoldMatch{holdPatAuth, fmt.Sprintf("src/auth/f%02d.go", i)})
	}
	full := HoldFull(HoldReason{{Code: HoldSensitivePath, Matches: ms, Omitted: 5}, {Code: HoldSize}})
	for i := 0; i < 20; i++ {
		if want := fmt.Sprintf("src/auth/f%02d.go [*auth*]", i); !strings.Contains(full, want) {
			t.Errorf("HoldFull omits stored match %q: %s", want, full)
		}
	}
	if !strings.Contains(full, "+5 omitted") || !strings.HasSuffix(full, "size") {
		t.Errorf("HoldFull = %q, want the omitted count and the trailing size condition", full)
	}
}

// -- approve: the replaced hold ---------------------------------------------------------

func TestApproveHeldPlan_ReportsTheReplacedHoldReason(t *testing.T) {
	setUnattended(t)
	f := newAuthFixture(t, StagePrepared)
	if _, err := f.runHeld([]string{"sensitive-path", "size"}, []string{holdMatchArg("sensitive-path", holdPatAuth, holdLocAuth)}); err != nil {
		t.Fatalf("seed hold: %v", err)
	}
	setAttended(t)
	res, err := ApproveHeldPlan(approveOpts(f))
	if err != nil || !res.Released {
		t.Fatalf("approve: released=%v err=%v", res.Released, err)
	}
	if !res.HeldReplaced || len(res.HoldReason) != 2 || res.HoldReason[0].Code != HoldSensitivePath {
		t.Errorf("result = %+v, want HeldReplaced with the stored two-condition reason", res)
	}
	if rec, _ := f.record(t); rec.Kind != AuthorizationHuman || len(rec.Reason) != 0 {
		t.Errorf("record = %+v, want human with no reason carried over", rec)
	}
}

func TestApproveHeldPlan_LegacyHeldRecord_IsReleasedWithNoReason(t *testing.T) {
	setAttended(t)
	f := newAuthFixture(t, StageWaitingForPlanApproval)
	f.seedSameHash(t, AuthorizationHeld)
	res, err := ApproveHeldPlan(approveOpts(f))
	if err != nil || !res.Released {
		t.Fatalf("approve: released=%v err=%v", res.Released, err)
	}
	if !res.HeldReplaced || len(res.HoldReason) != 0 {
		t.Errorf("result = %+v, want HeldReplaced with an empty reason (reads reason unrecorded)", res)
	}
}

func TestApproveHeldPlan_NoHeldRecordReplaced_ReportsNoHold(t *testing.T) {
	setAttended(t)
	cases := []struct {
		name string
		seed func(t *testing.T, f *authFixture)
	}{
		{"no record", func(*testing.T, *authFixture) {}},
		{"lean for other bytes", func(t *testing.T, f *authFixture) { f.seedRecord(t, AuthorizationLean, otherHash, "") }},
		{"human for other bytes", func(t *testing.T, f *authFixture) {
			f.seedRecord(t, AuthorizationHuman, otherHash, AuthorizationSourceCLI)
		}},
		{"unreadable record that names itself held", func(t *testing.T, f *authFixture) {
			f.seedRaw(t, `{"kind":"held","planSha256":"bogus","reason":[{"code":"size"}]}`)
		}},
		{"held record with a malformed reason", func(t *testing.T, f *authFixture) {
			f.seedRaw(t, `{"kind":"held","planSha256":"`+otherHash+`","recordedAt":"2026-01-02T03:04:05Z","reason":[{"code":"bogus"}]}`)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newAuthFixture(t, StageWaitingForPlanApproval)
			tc.seed(t, f)
			res, err := ApproveHeldPlan(approveOpts(f))
			if err != nil || !res.Released {
				t.Fatalf("approve: released=%v err=%v", res.Released, err)
			}
			if res.HeldReplaced || len(res.HoldReason) != 0 {
				t.Errorf("result = %+v, want no hold reported: the replaced record was not a readable held one", res)
			}
		})
	}
}

func TestApproveHeldPlan_NotHeld_ReportsNoHold(t *testing.T) {
	setAttended(t)
	f := newAuthFixture(t, StageWaitingForPlanApproval)
	f.seedSameHash(t, AuthorizationLean)
	res, err := ApproveHeldPlan(approveOpts(f))
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	if res.Released || res.HeldReplaced || len(res.HoldReason) != 0 {
		t.Errorf("result = %+v, want not released and no hold reported over a lean record", res)
	}
}

// -- BuildHoldReason ----------------------------------------------------------------------

func TestBuildHoldReason_NoFlagsIsNoReason(t *testing.T) {
	r, err := BuildHoldReason(nil, nil)
	if err != nil || len(r) != 0 {
		t.Errorf("BuildHoldReason(nil, nil) = %+v, %v, want an empty reason and no error", r, err)
	}
}

func TestBuildHoldReason_RefusalsWrapTheUsageSentinel(t *testing.T) {
	_, err := BuildHoldReason([]string{"bogus"}, nil)
	if !errors.Is(err, ErrAuthorizationUsage) {
		t.Fatalf("error = %v, want errors.Is(_, ErrAuthorizationUsage)", err)
	}
	if strings.Contains(err.Error(), "bogus") {
		t.Errorf("error %q echoes the rejected code", err)
	}
}

// -- the at-use re-check of an unattended `plan --approve` (#2056) ---------------

// releaseCommand is the way out every use-time refusal names.
const releaseCommand = "cenci dispatch approve 42"

// sizeOnly is a Trivial Fast Path plan: nothing but the Size Estimate under
// `## Implementation Plan`.
func sizeOnly() fx {
	return base().edit(func([]sec) []sec { return []sec{{"### Size Estimate: S", "Small."}} })
}

// stateWithoutAuthorization is every field of the state file but the record.
func (f *authFixture) stateWithoutAuthorization(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(f.stateBytes(t), &fields); err != nil {
		t.Fatalf("decode state file: %v", err)
	}
	delete(fields, "authorization")
	return fields
}

// assertNamesRelease pins the release command in a use-time refusal.
func assertNamesRelease(t *testing.T, err error) {
	t.Helper()
	if !strings.Contains(err.Error(), releaseCommand) {
		t.Errorf("error = %q, want it to name `%s`", err, releaseCommand)
	}
}

// assertHeldByReCheck pins a failed re-check: refused as held with the release
// command, the persisted stage reported, and nothing but the record rewritten,
// as held for the current plan bytes with want.
func assertHeldByReCheck(t *testing.T, f *authFixture, before map[string]json.RawMessage, out Output, err error, want HoldReason, wantStage Stage) {
	t.Helper()
	if err == nil {
		t.Fatalf("want a refusal holding %+v, got success (state now %s)", want, f.stateBytes(t))
	}
	if !errors.Is(err, ErrAuthorizationHeld) {
		t.Errorf("error = %v, want errors.Is(_, ErrAuthorizationHeld)", err)
	}
	assertNamesRelease(t, err)
	if !strings.Contains(err.Error(), HoldFull(want)) {
		t.Errorf("error = %q, want it to say why: %q", err, HoldFull(want))
	}
	if len(out.Errors) != 1 || out.State != string(wantStage) {
		t.Errorf("Output = state %q errors %v, want %q with the refusal", out.State, out.Errors, wantStage)
	}
	rec, class := f.record(t)
	if class != AuthorizationRecorded || rec.Kind != AuthorizationHeld || rec.PlanSHA256 != f.hash(t) || rec.Source != "" {
		t.Fatalf("record = %+v (%s), want held bound to the current plan", rec, class)
	}
	if !reflect.DeepEqual(rec.Reason, want) {
		t.Errorf("reason = %+v, want %+v", rec.Reason, want)
	}
	if after := f.stateWithoutAuthorization(t); !reflect.DeepEqual(before, after) {
		t.Errorf("more than the authorization changed:\nbefore: %s\nafter:  %s", before, after)
	}
}

func TestRun_ApproveUnattended_ReCheck_EligiblePlanIsAdmittedWithOnePolicyRead(t *testing.T) {
	setUnattended(t)
	for _, kind := range autonomousKinds {
		t.Run(string(kind), func(t *testing.T) {
			f := newAuthFixture(t, StageWaitingForPlanApproval)
			f.seedSameHash(t, kind)
			before := f.state(t).Authorization

			out, err := f.approve()
			if err != nil {
				t.Fatalf("plan --approve: %v", err)
			}
			if out.State != string(StagePlanApproved) {
				t.Errorf("State = %q, want plan_approved", out.State)
			}
			if !slices.Equal(f.policyReads, []string{f.repoRoot}) {
				t.Errorf("policy reads = %q, want exactly one of the plan repo", f.policyReads)
			}
			if !bytes.Equal(before, f.state(t).Authorization) {
				t.Errorf("authorization = %s, want the %s record unchanged", f.state(t).Authorization, kind)
			}
		})
	}
}

func TestRun_ApproveUnattended_ReCheck_SizeOnlyTrivialPlanIsAdmitted(t *testing.T) {
	setUnattended(t)
	f := newAuthFixture(t, StageWaitingForPlanApproval)
	f.writePlan(t, sizeOnly(), nil)
	f.seedSameHash(t, AuthorizationTrivial)

	out, err := f.approve()
	if err != nil {
		t.Fatalf("plan --approve over a size-only trivial plan: %v", err)
	}
	if out.State != string(StagePlanApproved) {
		t.Errorf("State = %q, want plan_approved", out.State)
	}
}

func TestRun_ApproveUnattended_ReCheck_IneligibleBytesAreHeld(t *testing.T) {
	setUnattended(t)
	cases := []struct {
		name  string
		kind  AuthorizationKind
		body  fx
		globs []string
		want  HoldReason
	}{
		{"trivial over a full plan naming a sensitive path", AuthorizationTrivial, base().body("### Files to Modify", sensitiveFile), nil,
			HoldReason{cond(HoldSensitivePath, hit("*auth*", "src/auth/login.go"))}},
		{"trivial over a full plan with a destructive pattern", AuthorizationTrivial, base().body("### Risks", "- run rm -rf build"), nil,
			HoldReason{cond(HoldDestructiveSignal, hit("rm -rf", "### Risks"))}},
		{"lean under a configured glob", AuthorizationLean, base(), []string{"watch/int*"},
			HoldReason{cond(HoldSensitivePath, hit(HoldConfigPattern, "watch/internal/foo.go"))}},
		{"lean-decided with a destructive pattern", AuthorizationLeanDecided, base().body("### Implementation Order", "1. git reset --hard"), nil,
			HoldReason{cond(HoldDestructiveSignal, hit("reset --hard", "### Implementation Order"))}},
		{"lean-resumed naming a sensitive path", AuthorizationLeanResumed, base().body("### Files to Modify", sensitiveFile), nil,
			HoldReason{cond(HoldSensitivePath, hit("*auth*", "src/auth/login.go"))}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newAuthFixture(t, StageWaitingForPlanApproval)
			f.writePlan(t, tc.body, nil)
			f.policy.Sensitive.Globs = tc.globs
			f.seedSameHash(t, tc.kind)
			before := f.stateWithoutAuthorization(t)

			out, err := f.approve()
			assertHeldByReCheck(t, f, before, out, err, tc.want, StageWaitingForPlanApproval)
			for _, glob := range tc.globs {
				if strings.Contains(err.Error(), glob) || bytes.Contains(f.stateBytes(t), []byte(glob)) {
					t.Errorf("the configured glob %q leaked into the error or the record: %v", glob, err)
				}
			}
		})
	}
}

func TestRun_ApproveUnattended_ReCheck_UntrustedPolicyHoldsInconclusive(t *testing.T) {
	setUnattended(t)
	// "" stands for no policy source at all.
	statuses := []SensitivePolicyStatus{SensitivePolicyMalformed, SensitivePolicyUnconfirmed, SensitivePolicyUnreadable, ""}
	for _, kind := range autonomousKinds {
		for _, status := range statuses {
			t.Run(fmt.Sprintf("%s with policy %q", kind, status), func(t *testing.T) {
				f := newAuthFixture(t, StageWaitingForPlanApproval)
				f.seedSameHash(t, kind)
				f.policy = PlanPolicy{Sensitive: SensitivePolicy{Status: status}}
				before := f.stateWithoutAuthorization(t)
				opts := f.opts("plan", true, "")
				if status == "" {
					opts.Policy = nil
				}

				out, err := Run(opts)
				assertHeldByReCheck(t, f, before, out, err, HoldReason{cond(HoldInconclusive)}, StageWaitingForPlanApproval)
			})
		}
	}
}

func TestRun_ApproveUnattended_ReCheck_UnscopablePlanHoldsInconclusive(t *testing.T) {
	setUnattended(t)
	none, twice := base(), base()
	none.impl = ""
	twice.arch = "## Implementation Plan\n" + twice.arch
	for name, body := range map[string]fx{"no Implementation Plan": none, "two Implementation Plans": twice} {
		for _, kind := range autonomousKinds {
			t.Run(name+" "+string(kind), func(t *testing.T) {
				f := newAuthFixture(t, StageWaitingForPlanApproval)
				f.writePlan(t, body, nil)
				f.seedSameHash(t, kind)
				before := f.stateWithoutAuthorization(t)

				out, err := f.approve()
				assertHeldByReCheck(t, f, before, out, err, HoldReason{cond(HoldInconclusive)}, StageWaitingForPlanApproval)
			})
		}
	}
}

func TestRun_ApproveUnattended_ReCheck_SavesOnlyTheAuthorization(t *testing.T) {
	setUnattended(t)
	f := newAuthFixture(t, StageWaitingForPlanApproval)
	f.seedSameHash(t, AuthorizationLean)
	s := f.state(t)
	s.SchemaVersion, s.PlanPath, s.Branch = 1, "somewhere/plan.md", "feature/42-add-thing"
	s.UpdatedAt = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := saveState(f.statePath(), s); err != nil {
		t.Fatalf("seed state: %v", err)
	}
	f.policy.Sensitive.Status = SensitivePolicyUnreadable
	before := f.stateWithoutAuthorization(t)

	out, err := f.approve()
	assertHeldByReCheck(t, f, before, out, err, HoldReason{cond(HoldInconclusive)}, StageWaitingForPlanApproval)
}

// Adoption moves the loaded state in memory only: a failed re-check must not
// save that move.
func TestRun_ApproveUnattended_ReCheck_AfterAdoption_KeepsThePersistedStage(t *testing.T) {
	setUnattended(t)
	f := newAuthFixture(t, StagePrepared)
	f.seedSameHash(t, AuthorizationLean)
	f.policy.Sensitive.Status = SensitivePolicyUnreadable
	before := f.stateWithoutAuthorization(t)

	out, err := f.approve()
	assertHeldByReCheck(t, f, before, out, err, HoldReason{cond(HoldInconclusive)}, StagePrepared)
	if s := f.state(t); s.Stage != StagePrepared || s.PlanPath != "" {
		t.Errorf("state = stage %q plan path %q, want prepared with an empty plan path", s.Stage, s.PlanPath)
	}
}

// Removing the state directory from inside the policy read makes the save fail
// for any user, root included.
func TestRun_ApproveUnattended_ReCheck_SaveFailureStillRefuses(t *testing.T) {
	setUnattended(t)
	f := newAuthFixture(t, StageWaitingForPlanApproval)
	f.seedSameHash(t, AuthorizationLean)
	opts := f.opts("plan", true, "")
	opts.Policy = func(string) PlanPolicy {
		if err := os.RemoveAll(f.stateDir); err != nil {
			t.Fatalf("remove state dir: %v", err)
		}
		return PlanPolicy{}
	}

	out, err := Run(opts)
	if !errors.Is(err, ErrAuthorizationHeld) || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("error = %v, want both the refusal and the failed save", err)
	}
	if !strings.Contains(err.Error(), releaseCommand) || !strings.Contains(err.Error(), "saving the hold") {
		t.Errorf("error = %q, want it to name the release command and the failed save", err)
	}
	for _, want := range []string{
		"the hold was NOT recorded",
		"`cenci dispatch approve` will not see it",
		"repair the pipeline state directory and re-run `plan --approve`",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want it to say %q", err, want)
		}
	}
	if len(out.Errors) != 1 || out.State != string(StageWaitingForPlanApproval) {
		t.Errorf("Output = state %q errors %v, want the persisted stage with the refusal", out.State, out.Errors)
	}
}

func TestRun_ApproveUnattended_ReCheck_SecondApproveIsRefusedAsHeldWithoutAPolicyRead(t *testing.T) {
	setUnattended(t)
	f := newAuthFixture(t, StageWaitingForPlanApproval)
	f.seedSameHash(t, AuthorizationLean)
	f.policy.Sensitive.Status = SensitivePolicyUnreadable
	if _, err := f.approve(); !errors.Is(err, ErrAuthorizationHeld) {
		t.Fatalf("first approve: error = %v, want a failed re-check", err)
	}
	before := f.stateBytes(t)

	out, err := f.approve()
	assertRefused(t, f, before, out, err, ErrAuthorizationHeld, StageWaitingForPlanApproval)
	if len(f.policyReads) != 1 {
		t.Errorf("policy reads = %q, want only the first approve's", f.policyReads)
	}
}

func TestRun_ApproveUnattended_ReCheck_ReleasedHoldIsAdmittedWithoutAPolicyRead(t *testing.T) {
	setUnattended(t)
	f := newAuthFixture(t, StageWaitingForPlanApproval)
	f.seedSameHash(t, AuthorizationLean)
	f.policy.Sensitive.Status = SensitivePolicyUnreadable
	if _, err := f.approve(); !errors.Is(err, ErrAuthorizationHeld) {
		t.Fatalf("first approve: error = %v, want a failed re-check", err)
	}
	setAttended(t)
	if res, err := ApproveHeldPlan(approveOpts(f)); err != nil || !res.Released {
		t.Fatalf("release: %+v, %v", res, err)
	}
	setUnattended(t)

	out, err := f.approve()
	if err != nil || out.State != string(StagePlanApproved) {
		t.Fatalf("approve after release: state %q err %v, want plan_approved", out.State, err)
	}
	if len(f.policyReads) != 1 {
		t.Errorf("policy reads = %q, want only the failed approve's", f.policyReads)
	}
}

func TestRun_Approve_ReadsNoPolicyWhenNoReCheckRuns(t *testing.T) {
	cases := []struct {
		name     string
		attended bool
		stage    Stage
		seed     func(t *testing.T, f *authFixture)
		sentinel error
	}{
		{"changed plan bytes", false, StageWaitingForPlanApproval, func(t *testing.T, f *authFixture) { f.seedRecord(t, AuthorizationLean, otherHash, "") }, ErrAuthorizationChanged},
		{"human record", false, StageWaitingForPlanApproval, func(t *testing.T, f *authFixture) { f.seedSameHash(t, AuthorizationHuman) }, nil},
		{"held record", false, StageWaitingForPlanApproval, func(t *testing.T, f *authFixture) { f.seedSameHash(t, AuthorizationHeld) }, ErrAuthorizationHeld},
		{"no-op", false, StagePlanApproved, func(t *testing.T, f *authFixture) { f.seedSameHash(t, AuthorizationLean) }, nil},
		{"attended over an autonomous record", true, StageWaitingForPlanApproval, func(t *testing.T, f *authFixture) { f.seedSameHash(t, AuthorizationLean) }, nil},
		{"attended over a held record", true, StageWaitingForPlanApproval, func(t *testing.T, f *authFixture) { f.seedSameHash(t, AuthorizationHeld) }, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setUnattended(t)
			if tc.attended {
				setAttended(t)
			}
			f := newAuthFixture(t, tc.stage)
			f.policy.Sensitive.Status = SensitivePolicyUnreadable
			tc.seed(t, f)

			if _, err := f.approve(); !errors.Is(err, tc.sentinel) {
				t.Fatalf("approve: error = %v, want %v", err, tc.sentinel)
			}
			if len(f.policyReads) != 0 {
				t.Errorf("policy reads = %q, want none", f.policyReads)
			}
		})
	}
}

// -- unattended `execute` over a record (#2056) -----------------------------------

var executeStages = []Stage{StagePlanApproved, StageExecuted, StageReviewed, StageFinalized}

func (f *authFixture) execute() (Output, error) { return f.run("execute", false, "") }

func TestRun_ExecuteUnattended_HeldOrUnreadable_IsRefused(t *testing.T) {
	setUnattended(t)
	cases := []struct {
		name     string
		seed     func(t *testing.T, f *authFixture)
		sentinel error
	}{
		{"held", func(t *testing.T, f *authFixture) { f.seedSameHash(t, AuthorizationHeld) }, ErrAuthorizationHeld},
		{"held for other plan bytes", func(t *testing.T, f *authFixture) { f.seedRecord(t, AuthorizationHeld, otherHash, "") }, ErrAuthorizationHeld},
		{"unreadable", func(t *testing.T, f *authFixture) { f.seedRaw(t, `{"kind":"bogus"}`) }, ErrAuthorizationUnreadable},
	}
	for _, stage := range executeStages {
		for _, tc := range cases {
			t.Run(string(stage)+" "+tc.name, func(t *testing.T) {
				f := newAuthFixture(t, stage)
				tc.seed(t, f)
				before := f.stateBytes(t)

				out, err := f.execute()
				assertRefused(t, f, before, out, err, tc.sentinel, stage)
				assertNamesRelease(t, err)
				if len(f.policyReads) != 0 {
					t.Errorf("policy reads = %q, want none", f.policyReads)
				}
			})
		}
	}
}

// No record is a legacy in-flight execution, and execute does no hash check.
func TestRun_ExecuteUnattended_AbsentOrOtherRecord_Runs(t *testing.T) {
	setUnattended(t)
	cases := []struct {
		name string
		seed func(t *testing.T, f *authFixture)
	}{
		{"no record", func(*testing.T, *authFixture) {}},
		{"lean for other plan bytes", func(t *testing.T, f *authFixture) { f.seedRecord(t, AuthorizationLean, otherHash, "") }},
		{"human for other plan bytes", func(t *testing.T, f *authFixture) {
			f.seedRecord(t, AuthorizationHuman, otherHash, AuthorizationSourceCLI)
		}},
	}
	for _, stage := range executeStages {
		for _, tc := range cases {
			t.Run(string(stage)+" "+tc.name, func(t *testing.T) {
				f := newAuthFixture(t, stage)
				tc.seed(t, f)
				if _, err := f.execute(); err != nil {
					t.Fatalf("execute: %v", err)
				}
			})
		}
	}
}

func TestRun_ExecuteUnattended_BelowPlanApproved_KeepsTheTooEarlyError(t *testing.T) {
	setUnattended(t)
	f := newAuthFixture(t, StageWaitingForPlanApproval)
	f.seedSameHash(t, AuthorizationHeld)
	before := f.stateBytes(t)

	out, err := f.execute()
	assertRefused(t, f, before, out, err, ErrPlanNotApproved, StageWaitingForPlanApproval)
}

func TestRun_ExecuteAttended_HeldRecord_RunsAndKeepsTheRecord(t *testing.T) {
	for name, env := range map[string][2]string{"attended": {"1", ""}, "host-config": {"0", AttendedOriginHostConfig}} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(AttendedEnv, env[0])
			t.Setenv(AttendedOriginEnv, env[1])
			f := newAuthFixture(t, StagePlanApproved)
			f.seedSameHash(t, AuthorizationHeld)
			before := f.state(t).Authorization

			out, err := f.execute()
			if err != nil || out.State != string(StageExecuted) {
				t.Fatalf("execute: state %q err %v, want executed", out.State, err)
			}
			if !bytes.Equal(before, f.state(t).Authorization) {
				t.Errorf("authorization = %s, want it left as stored", f.state(t).Authorization)
			}
		})
	}
}

// -- the plan `status` at persist (#2056) ------------------------------------------

// writePlanWithoutStatus rewrites the plan with no `status` line at all.
func (f *authFixture) writePlanWithoutStatus(t *testing.T) {
	t.Helper()
	fields := defaultPlanFields("42", "add-thing", "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef", "2026-07-20T20:00:00Z")
	delete(fields, "status")
	f.planPath = writePlanFile(t, f.repoRoot, "42", "add-thing", fields, base().String())
}

func TestRun_PersistAutonomous_PlanStatusNotPlanned_HoldsInconclusive(t *testing.T) {
	setUnattended(t)
	statuses := map[string]func(t *testing.T, f *authFixture){
		"missing": func(t *testing.T, f *authFixture) { f.writePlanWithoutStatus(t) },
	}
	for _, v := range []string{"", "planed", "Planned", "done"} {
		statuses[fmt.Sprintf("%q", v)] = func(t *testing.T, f *authFixture) {
			f.writePlan(t, base(), map[string]string{"status": v})
		}
	}
	for name, write := range statuses {
		for _, kind := range autonomousKinds {
			t.Run(name+" "+string(kind), func(t *testing.T) {
				stage := StagePrepared
				if kind == AuthorizationLeanResumed {
					stage = StageWaitingForInput
				}
				f := newAuthFixture(t, stage)
				write(t, f)

				out, err := f.run("plan", false, string(kind))
				if err != nil {
					t.Fatalf("plan --authorization %s: %v", kind, err)
				}
				rec, _ := f.record(t)
				if got := codesOf(rec.Reason); rec.Kind != AuthorizationHeld || !slices.Equal(got, []HoldCode{HoldInconclusive}) {
					t.Fatalf("record = %s %v, want held [inconclusive]", rec.Kind, got)
				}
				assertHeldOutcome(t, out, rec.Reason)
			})
		}
	}
}

func TestRun_PersistAutonomous_PlanStatusNotPlanned_ListsInconclusiveOnceInOrder(t *testing.T) {
	setUnattended(t)
	cases := []struct {
		name  string
		kind  AuthorizationKind
		setup func(t *testing.T, f *authFixture)
		want  []HoldCode
	}{
		{"after attended and interactive, before the pattern codes", AuthorizationLean, func(t *testing.T, f *authFixture) {
			f.attended, f.policy.Autonomy = true, ""
			f.writePlan(t, base().body("### Files to Modify", sensitiveFile), map[string]string{"status": "planed"})
		}, []HoldCode{HoldAttended, HoldInteractive, HoldInconclusive, HoldSensitivePath}},
		{"already inconclusive from the rule set", AuthorizationLeanResumed, func(t *testing.T, f *authFixture) {
			f.writePlanWithoutStatus(t)
		}, []HoldCode{HoldInconclusive}},
		{"already inconclusive from the policy", AuthorizationLean, func(t *testing.T, f *authFixture) {
			f.writePlanWithoutStatus(t)
			f.policy = PlanPolicy{Sensitive: SensitivePolicy{Status: SensitivePolicyUnreadable}}
		}, []HoldCode{HoldInteractive, HoldInconclusive}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newAuthFixture(t, StagePrepared)
			tc.setup(t, f)

			if _, err := f.run("plan", false, string(tc.kind)); err != nil {
				t.Fatalf("plan --authorization %s: %v", tc.kind, err)
			}
			rec, _ := f.record(t)
			if got := codesOf(rec.Reason); rec.Kind != AuthorizationHeld || !slices.Equal(got, tc.want) {
				t.Fatalf("record = %s %v, want held %v", rec.Kind, got, tc.want)
			}
		})
	}
}
