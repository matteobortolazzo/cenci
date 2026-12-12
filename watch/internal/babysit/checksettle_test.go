package babysit

import (
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"
	"time"
)

// -- #1622: the pre-merge recheck settles the check set ------------------------
//
// Every behavior test below takes a whole tick through the scripted `gh` and a
// recording `sleep`: the recheck's `gh pr checks` reads and the waits between
// them are observed from outside, never through settleChecks itself.

// ciHoldBracket is the condition chain of a hold in the "ci" stage of the
// recheck's evaluation: enabled and label passed, ci failed, nothing after it
// reached.
const ciHoldBracket = "[enabled=yes label=yes ci=no review=- mergeable=- headsha=- policy=- size=- files=- filecap=- lines=- protected=- method=- queue=-]"

// allYesBracket is the chain of a recheck that passed every stage.
const allYesBracket = "[enabled=yes label=yes ci=yes review=yes mergeable=yes headsha=yes policy=yes size=yes files=yes filecap=yes lines=yes protected=yes method=yes queue=yes]"

// withCheckSettle installs the settle read count and interval for one test and
// restores the TestMain values (one read, no wait) afterwards.
func withCheckSettle(t *testing.T, reads int, interval time.Duration) {
	t.Helper()
	t.Cleanup(SetCheckSettleForTest(reads, interval))
}

// settleRun is one scripted babysit supervisor: the state a tick works on, every
// `gh` call, and one ordered event log of both the `gh` calls (their first two
// arguments, e.g. "gh pr checks") and the waits ("sleep 20s").
type settleRun struct {
	s      State
	calls  [][]string
	events []string
	sleeps []time.Duration
}

// newSettleRun installs the fleet switch, the settle values, the scripted `gh`
// and the recording `sleep` seams for one test.
func newSettleRun(t *testing.T, reads int, interval time.Duration, script []scriptedCall) *settleRun {
	t.Helper()
	withFleetAutomergeEnabled(t, true)
	withCheckSettle(t, reads, interval)
	r := &settleRun{s: State{PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 60, CurrentDelaySeconds: 900}}
	withScriptedCommands(t, script, &r.calls)
	scripted := execGh
	execGh = func(args ...string) (string, string, error) {
		r.events = append(r.events, "gh "+strings.Join(args[:min(2, len(args))], " "))
		return scripted(args...)
	}
	originalSleep := sleep
	sleep = func(d time.Duration) {
		r.events = append(r.events, "sleep "+d.String())
		r.sleeps = append(r.sleeps, d)
	}
	t.Cleanup(func() { sleep = originalSleep })
	return r
}

// tick runs one supervisor tick on the run's state.
func (r *settleRun) tick(t *testing.T) {
	t.Helper()
	if _, _, err := tick(&r.s); err != nil {
		t.Fatalf("tick returned an error, want a recorded decision: %v", err)
	}
}

// count returns how many events equal event.
func (r *settleRun) count(event string) int {
	n := 0
	for _, e := range r.events {
		if e == event {
			n++
		}
	}
	return n
}

// requireMerged asserts the run issued exactly one `gh pr merge` pinned to head
// "abc" and recorded a merge decision.
func requireMerged(t *testing.T, r *settleRun) {
	t.Helper()
	if n := mergeCallCount(r.calls); n != 1 {
		t.Fatalf("gh pr merge issued %d times, want exactly 1: %#v", n, r.calls)
	}
	for _, c := range r.calls {
		if len(c) > 2 && c[1] == "pr" && c[2] == "merge" {
			if v, ok := argValue(c, "--match-head-commit"); !ok || v != "abc" {
				t.Errorf("merge call = %#v, want --match-head-commit abc", c)
			}
		}
	}
	if r.s.AutomergeDecision != "merge" || r.s.AutomergeReason != "" {
		t.Fatalf("decision = %q reason = %q (detail %q), want a recorded merge", r.s.AutomergeDecision, r.s.AutomergeReason, r.s.AutomergeDetail)
	}
}

// requireHeld asserts no `gh pr merge` was issued and the tick recorded a hold
// under wantReason with the exact detail and bracket.
func requireHeld(t *testing.T, r *settleRun, wantReason, wantDetail, wantBracket string) {
	t.Helper()
	if n := mergeCallCount(r.calls); n != 0 {
		t.Fatalf("gh pr merge issued %d times, want none: %#v", n, r.calls)
	}
	if r.s.AutomergeDecision == "merge" {
		t.Fatal("AutomergeDecision = \"merge\", want held")
	}
	if r.s.AutomergeReason != wantReason {
		t.Fatalf("AutomergeReason = %q, want %q", r.s.AutomergeReason, wantReason)
	}
	if r.s.AutomergeDetail != wantDetail {
		t.Fatalf("AutomergeDetail = %q, want %q", r.s.AutomergeDetail, wantDetail)
	}
	if got := (automergeDecision{Conditions: r.s.AutomergeConditions}).conditionBracket(); got != wantBracket {
		t.Fatalf("condition bracket = %s, want %s", got, wantBracket)
	}
	if r.s.AutomergeFailureClass != "" {
		t.Fatalf("AutomergeFailureClass = %q, want empty: this hold is not a gh failure", r.s.AutomergeFailureClass)
	}
}

// passing renders names as `pass` checks.
func passing(names ...string) []check {
	checks := make([]check, len(names))
	for i, n := range names {
		checks[i] = check{Bucket: "pass", Name: n, State: "SUCCESS"}
	}
	return checks
}

// readOf is one scripted `gh pr checks` answer carrying checks.
func readOf(t *testing.T, checks ...check) scriptedCall {
	t.Helper()
	type wire struct {
		Bucket string `json:"bucket"`
		Name   string `json:"name"`
		State  string `json:"state"`
	}
	wires := make([]wire, len(checks))
	for i, c := range checks {
		wires[i] = wire(c)
	}
	body, err := json.Marshal(wires)
	if err != nil {
		t.Fatal(err)
	}
	return scriptedCall{out: string(body)}
}

// noChecksRead is the exit-1 "no checks reported" shape fetchChecks tolerates.
func noChecksRead() scriptedCall {
	return scriptedCall{err: &ghExitError{code: 1, err: errors.New("exit status 1")}, stderr: "no checks reported on the 'feature' branch"}
}

// settleScript is a green first pass, then the recheck's script with the checks
// call replaced by reads, then tail.
func settleScript(reads []scriptedCall, tail ...scriptedCall) []scriptedCall {
	recheck := automergeGreenRecheckScript()
	script := append(automergeFirstPassScript(), recheck[0])
	script = append(script, reads...)
	script = append(script, recheck[2:]...)
	return append(script, tail...)
}

// settleMergeTail is what a merge adds after the recheck: `gh pr merge`, the
// post-merge refetch and the attribution comment.
func settleMergeTail() []scriptedCall {
	return []scriptedCall{
		{out: "Merged pull request #42 (o/r)"},
		{out: mergedPRWithHeadRefOID("abc")},
		{out: "https://example/pr/42#issuecomment-1"},
	}
}

// AC1: the recheck reads the checks checkSettleReads times, one sleep of
// checkSettleInterval between each pair, and nothing else in the recheck moves.
func TestTickRecheckReadsChecksThreeTimesWithTheIntervalBetweenEachPair(t *testing.T) {
	read := readOf(t, passing("test")...)
	r := newSettleRun(t, 3, 20*time.Second, settleScript([]scriptedCall{read, read, read}, settleMergeTail()...))

	r.tick(t)

	// The first pass reads once; the recheck starts at the second `pr view`.
	var views []int
	for i, e := range r.events {
		if e == "gh pr view" {
			views = append(views, i)
		}
	}
	if len(views) < 2 {
		t.Fatalf("want a first pass and a recheck pr view, events: %v", r.events)
	}
	start := views[1]
	want := []string{"gh pr view", "gh pr checks", "sleep 20s", "gh pr checks", "sleep 20s", "gh pr checks"}
	if end := start + len(want); end > len(r.events) {
		t.Fatalf("events end before the recheck's three reads: %v", r.events)
	} else if got := r.events[start:end]; strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("recheck order = %v, want %v", got, want)
	}
	if got := len(r.sleeps); got != 2 {
		t.Fatalf("slept %d times in the tick, want exactly 2 (one between each pair of reads): %v", got, r.events)
	}
	if r.count("gh pr checks") != 4 {
		t.Fatalf("pr checks read %d times, want 1 in the first pass plus 3 settle reads: %v", r.count("gh pr checks"), r.events)
	}
	mergeAt := -1
	for i, e := range r.events {
		if e == "gh pr merge" {
			mergeAt = i
		}
	}
	if mergeAt < start+len(want) {
		t.Fatalf("gh pr merge at event %d, want it after the last settle read (event %d): %v", mergeAt, start+len(want)-1, r.events)
	}
}

// AC2, EC1, EC4: a stable set merges in the same tick, pinned to the head: the
// same names in the same order, in a different order, or with a bucket that
// moves from pending to pass (the last read's buckets are the ones classified).
func TestTickRecheckMergesWhenTheCheckSetIsStable(t *testing.T) {
	pendingTest := []check{{Bucket: "pending", Name: "test", State: "IN_PROGRESS"}, {Bucket: "pass", Name: "lint", State: "SUCCESS"}}
	for _, tc := range []struct {
		name  string
		reads [][]check
	}{
		{"identical reads", [][]check{passing("test", "lint"), passing("test", "lint"), passing("test", "lint")}},
		{"same names in a different order (EC1)", [][]check{passing("test", "lint"), passing("lint", "test"), passing("test", "lint")}},
		{"a duplicated name on every read", [][]check{passing("test", "test"), passing("test", "test"), passing("test", "test")}},
		{"a bucket moves from pending to pass (EC4)", [][]check{pendingTest, passing("lint", "test"), passing("test", "lint")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads []scriptedCall
			for _, r := range tc.reads {
				reads = append(reads, readOf(t, r...))
			}
			r := newSettleRun(t, 3, 20*time.Second, settleScript(reads, settleMergeTail()...))
			r.tick(t)
			requireMerged(t, r)
		})
	}
}

// AC3, AC6, EC2, EC3, EC5, EC6, EC8: every hold of the recheck's ci stage, with
// the exact reason, Detail and bracket, and no merge. A changed set holds under
// its own reason before the bucket classifier runs; an unchanged set falls
// through to the existing reasons.
func TestTickRecheckHoldsInTheCIStage(t *testing.T) {
	pendingLint := []check{{Bucket: "pass", Name: "test", State: "SUCCESS"}, {Bucket: "pending", Name: "lint", State: "IN_PROGRESS"}}
	stillPending := []check{{Bucket: "pending", Name: "test", State: "IN_PROGRESS"}}
	for _, tc := range []struct {
		name       string
		reads      []scriptedCall
		wantReason string
		wantDetail string
	}{
		{
			"a name is added on read 2 (AC3)",
			[]scriptedCall{readOf(t, passing("test")...), readOf(t, passing("test", "lint")...), readOf(t, passing("test", "lint")...)},
			reasonCICheckSetChanged, "recheck: read 2 of 3: added lint; removed none",
		},
		{
			"a name is added on the last read",
			[]scriptedCall{readOf(t, passing("test")...), readOf(t, passing("test")...), readOf(t, passing("test", "lint")...)},
			reasonCICheckSetChanged, "recheck: read 3 of 3: added lint; removed none",
		},
		{
			"a name disappears on read 2 (EC3)",
			[]scriptedCall{readOf(t, passing("test", "lint")...), readOf(t, passing("test")...), readOf(t, passing("test")...)},
			reasonCICheckSetChanged, "recheck: read 2 of 3: added none; removed lint",
		},
		{
			"a duplicated name appears on read 2 (EC2)",
			[]scriptedCall{readOf(t, passing("build")...), readOf(t, passing("build", "build")...), readOf(t, passing("build", "build")...)},
			reasonCICheckSetChanged, "recheck: read 2 of 3: added build; removed none",
		},
		{
			"the set changes and changes back keeps the first change",
			[]scriptedCall{readOf(t, passing("test", "lint")...), readOf(t, passing("test")...), readOf(t, passing("test", "lint")...)},
			reasonCICheckSetChanged, "recheck: read 2 of 3: added none; removed lint",
		},
		{
			"a changed set with a pending check holds under the new reason (EC6)",
			[]scriptedCall{readOf(t, passing("test")...), readOf(t, pendingLint...), readOf(t, pendingLint...)},
			reasonCICheckSetChanged, "recheck: read 2 of 3: added lint; removed none",
		},
		{
			"an unchanged set still pending on the last read holds under CI check pending (EC5)",
			[]scriptedCall{readOf(t, stillPending...), readOf(t, stillPending...), readOf(t, stillPending...)},
			reasonCICheckPending, "recheck",
		},
		{
			"every read reporting zero checks is a stable set under no CI checks reported (EC8)",
			[]scriptedCall{noChecksRead(), noChecksRead(), noChecksRead()},
			reasonNoChecks, "recheck",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRun(t, 3, 20*time.Second, settleScript(tc.reads))
			r.tick(t)
			requireHeld(t, r, tc.wantReason, tc.wantDetail, ciHoldBracket)
		})
	}
}

// AC6: Detail passes the untrusted check names through sanitizeDetail: control
// characters become spaces and the length stays bounded, while the read that
// showed the change still leads.
func TestTickRecheckSetChangeDetailSanitizesHostileCheckNames(t *testing.T) {
	for _, tc := range []struct {
		name, hostile string
	}{
		{"control characters", "evil\x1b[31m\nname\r\x7f"},
		{"an over-long name", strings.Repeat("x", 500)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hostile := append(passing("test"), check{Bucket: "pass", Name: tc.hostile, State: "SUCCESS"})
			reads := []scriptedCall{readOf(t, passing("test")...), readOf(t, hostile...), readOf(t, hostile...)}
			r := newSettleRun(t, 3, 20*time.Second, settleScript(reads))
			r.tick(t)

			if r.s.AutomergeReason != reasonCICheckSetChanged {
				t.Fatalf("AutomergeReason = %q, want %q", r.s.AutomergeReason, reasonCICheckSetChanged)
			}
			detail := r.s.AutomergeDetail
			for _, c := range detail {
				if c < 0x20 || c == 0x7f {
					t.Fatalf("Detail %q holds the control character %q", detail, c)
				}
			}
			const lead = "recheck: read 2 of 3: added "
			if !strings.HasPrefix(detail, lead) {
				t.Fatalf("Detail = %q, want it to lead with %q", detail, lead)
			}
			if len(detail) > len("recheck: ")+detailMaxLen+len("...") {
				t.Fatalf("Detail is %d bytes, want it bounded by sanitizeDetail", len(detail))
			}
			if tc.name == "control characters" && !strings.Contains(detail, "evil") {
				t.Fatalf("Detail = %q, want the sanitized name kept", detail)
			}
		})
	}
}

// AC4: after a set-change hold, the next tick with a stable set merges.
func TestTickMergesOnTheNextTickAfterACheckSetChangeHold(t *testing.T) {
	changing := []scriptedCall{readOf(t, passing("test")...), readOf(t, passing("test", "lint")...), readOf(t, passing("test", "lint")...)}
	stable := readOf(t, passing("test", "lint")...)
	script := settleScript(changing)
	script = append(script, settleScript([]scriptedCall{stable, stable, stable}, settleMergeTail()...)...)
	r := newSettleRun(t, 3, 20*time.Second, script)

	r.tick(t)
	requireHeld(t, r, reasonCICheckSetChanged, "recheck: read 2 of 3: added lint; removed none", ciHoldBracket)

	r.tick(t)
	requireMerged(t, r)
}

// AC5: reasonCICheckSetChanged differs from every other reason constant in
// automerge.go. The constants are read from the source so a reason added later is
// compared too; reasonCICheckPending and reasonNoChecks are named because the
// ticket calls them out.
func TestReasonCICheckSetChangedIsDistinctFromEveryOtherAutomergeReason(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "automerge.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	reasons := map[string]string{}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			vs := spec.(*ast.ValueSpec)
			for i, name := range vs.Names {
				if !strings.HasPrefix(name.Name, "reason") || i >= len(vs.Values) {
					continue
				}
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				value, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatalf("%s: %v", name.Name, err)
				}
				reasons[name.Name] = value
			}
		}
	}
	for _, named := range []string{"reasonCICheckSetChanged", "reasonCICheckPending", "reasonNoChecks"} {
		if _, ok := reasons[named]; !ok {
			t.Fatalf("automerge.go has no string constant %s; parsed %d reason constants", named, len(reasons))
		}
	}
	if reasons["reasonCICheckSetChanged"] != reasonCICheckSetChanged || reasonCICheckSetChanged != "CI check set changed while settling" {
		t.Fatalf("reasonCICheckSetChanged = %q, want %q", reasonCICheckSetChanged, "CI check set changed while settling")
	}
	for name, value := range reasons {
		if name != "reasonCICheckSetChanged" && value == reasonCICheckSetChanged {
			t.Errorf("%s = %q collides with reasonCICheckSetChanged", name, value)
		}
	}
}

// AC7: the production defaults. TestMain overrides them for the suite, so the
// values it saved before overriding are the ones pinned.
func TestCheckSettleProductionDefaults(t *testing.T) {
	if productionCheckSettleReads != 3 {
		t.Errorf("checkSettleReads default = %d, want 3", productionCheckSettleReads)
	}
	if productionCheckSettleInterval != 20*time.Second {
		t.Errorf("checkSettleInterval default = %v, want 20s", productionCheckSettleInterval)
	}
	// The settle window must stay below babysit's 1-minute minimum tick.
	if window := time.Duration(productionCheckSettleReads-1) * productionCheckSettleInterval; window >= time.Minute {
		t.Errorf("default settle window = %v, want it below the 1-minute minimum tick interval", window)
	}
}

// AC12: the suite runs with one read and no wait, so no tick test sleeps for real.
func TestMainInstallsOneSettleReadAndNoWait(t *testing.T) {
	if checkSettleReads != 1 || checkSettleInterval != 0 {
		t.Fatalf("settle values under TestMain = %d reads, %v apart, want 1 read, 0", checkSettleReads, checkSettleInterval)
	}
}

// AC8, EC9: the merge-queue probe runs after the settle reads. A non-empty head
// that differs from the recheck's pr view head holds under the existing head
// reason with the recheck's own conditions; an empty one holds nothing.
func TestTickRecheckPinsTheSettleWindowToTheQueueProbeHead(t *testing.T) {
	recheckWithQueue := func(queue string) []scriptedCall {
		recheck := automergeGreenRecheckScript()
		recheck[len(recheck)-1] = scriptedCall{out: queue}
		read := readOf(t, passing("test")...)
		recheck = append(recheck[:1:1], append([]scriptedCall{read, read, read}, recheck[2:]...)...)
		return append(automergeFirstPassScript(), recheck...)
	}

	t.Run("a different non-empty head holds", func(t *testing.T) {
		r := newSettleRun(t, 3, 20*time.Second, recheckWithQueue(queueProbeResponse(false, false, "other")))
		r.tick(t)
		requireHeld(t, r, reasonHeadSHAChanged, "recheck", allYesBracket)
	})
	t.Run("an empty head does not hold, --match-head-commit still pins", func(t *testing.T) {
		script := append(recheckWithQueue(queueProbeResponse(false, false, "")), settleMergeTail()...)
		r := newSettleRun(t, 3, 20*time.Second, script)
		r.tick(t)
		requireMerged(t, r)
	})
}

// EC7: a `gh pr checks` failure on a settle read after the first holds under the
// existing unreadable reason with the failure class, and never merges.
func TestTickRecheckHoldsUnreadableWhenALaterSettleReadFails(t *testing.T) {
	readErr := errors.New("exit status 1")
	for _, failing := range []int{2, 3} {
		t.Run("read "+strconv.Itoa(failing), func(t *testing.T) {
			reads := []scriptedCall{readOf(t, passing("test")...), readOf(t, passing("test")...), readOf(t, passing("test")...)}
			reads[failing-1] = scriptedCall{err: readErr}
			r := newSettleRun(t, 3, 20*time.Second, settleScript(reads))
			r.tick(t)

			if n := mergeCallCount(r.calls); n != 0 {
				t.Fatalf("gh pr merge issued %d times, want none", n)
			}
			if r.s.AutomergeReason != reasonUpstreamChecksUnreadable {
				t.Fatalf("AutomergeReason = %q, want %q", r.s.AutomergeReason, reasonUpstreamChecksUnreadable)
			}
			if want := classifyGhFailure(readErr); want == "" || r.s.AutomergeFailureClass != want {
				t.Fatalf("AutomergeFailureClass = %q, want classifyGhFailure's %q", r.s.AutomergeFailureClass, want)
			}
			if !strings.HasPrefix(r.s.AutomergeDetail, "recheck: ") {
				t.Fatalf("AutomergeDetail = %q, want the recheck error", r.s.AutomergeDetail)
			}
		})
	}
}

// EC10: the first pass reads the checks once and never waits, so a hold at its
// ci stage can never be the set-change reason.
func TestTickFirstPassHoldAtCINeverReadsTwiceOrYieldsTheSetChangeReason(t *testing.T) {
	script := automergeFirstPassScript()
	script[1] = readOf(t, check{Bucket: "pending", Name: "test", State: "IN_PROGRESS"})
	r := newSettleRun(t, 3, 20*time.Second, script)

	r.tick(t)

	if r.s.AutomergeReason != reasonCICheckPending {
		t.Fatalf("AutomergeReason = %q, want %q", r.s.AutomergeReason, reasonCICheckPending)
	}
	if got := r.count("gh pr checks"); got != 1 {
		t.Fatalf("pr checks read %d times on a first-pass hold, want 1", got)
	}
	if len(r.sleeps) != 0 {
		t.Fatalf("slept %v on a first-pass hold, want no settle wait", r.sleeps)
	}
}

// A read count below 1 still reads once: a bad value can never skip the CI read.
func TestTickRecheckReadsOnceWhenTheReadCountIsBelowOne(t *testing.T) {
	r := newSettleRun(t, 0, 20*time.Second, settleScript([]scriptedCall{readOf(t, passing("test")...)}, settleMergeTail()...))

	r.tick(t)

	requireMerged(t, r)
	if len(r.sleeps) != 0 {
		t.Fatalf("slept %v with one read, want no wait", r.sleeps)
	}
}

// Root rule #824: the verdict and the queue head the recheck returns are wired
// onto the inputs the evaluator reads. Four reads (not the default three) show
// Reads follows the live checkSettleReads rather than a literal.
func TestRecheckAutomergeInputsRecordsTheSettleVerdictAndTheQueueHead(t *testing.T) {
	withFleetAutomergeEnabled(t, true)
	withCheckSettle(t, 4, 0)
	read := readOf(t, passing("test")...)
	recheck := automergeGreenRecheckScript()
	script := append(recheck[:1:1], append([]scriptedCall{read, read, read, read}, recheck[2:]...)...)
	var calls [][]string
	withScriptedCommands(t, script, &calls)

	s := &State{PR: "42", Repo: "o/r", AutomergePin: &automergePin{ClosingIssues: []int{9}, BaseRef: "main"}}
	in, failReason, err := recheckAutomergeInputs(s, greenAutomergeInputs())
	if err != nil || failReason != "" {
		t.Fatalf("recheckAutomergeInputs = reason %q, err %v, want a clean recheck", failReason, err)
	}
	if in.CheckSettle.Reads != checkSettleReads || checkSettleReads != 4 {
		t.Fatalf("CheckSettle.Reads = %d, checkSettleReads = %d, want both 4", in.CheckSettle.Reads, checkSettleReads)
	}
	if in.CheckSettle.Changed {
		t.Fatalf("CheckSettle = %+v, want unchanged for four identical reads", in.CheckSettle)
	}
	if in.QueueHeadRefOID != "abc" {
		t.Fatalf("QueueHeadRefOID = %q, want the probe's %q", in.QueueHeadRefOID, "abc")
	}
}
