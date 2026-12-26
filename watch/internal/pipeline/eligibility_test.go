package pipeline

// Table tests for the pure plan-eligibility evaluator (#1844). Every case is an
// in-memory EligibilityInput: the evaluator reads no file, environment or clock.

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// sec is one H3 section of the Implementation Plan: its heading line and body.
type sec struct{ head, body string }

// fx builds a plan document: optional front matter, `## Ticket Details`,
// `## Implementation Plan` with H3 sections, `## Architectural Context`. The
// default is eligible under the full rule set. Setting ticket, impl or arch to
// "" removes that heading; the methods return copies.
type fx struct {
	front, ticket, impl, arch string
	secs                      []sec
}

type raw string

func (r raw) String() string { return string(r) }

func base() fx {
	return fx{
		ticket: "## Ticket Details\nTicket body.\n",
		impl:   "## Implementation Plan\n",
		arch:   "## Architectural Context\nPatterns.\n",
		secs: []sec{
			{"### Summary", "Short."},
			{"### Files to Modify", "- `watch/internal/foo.go` — change"},
			{"### Files to Create", "- `docs/readme.md` — new"},
			{"### Implementation Order", "1. Do it."},
			{"### Size Check", "Verdict: within"},
			{"### Size Estimate: M", "Bound: 30 files"},
			{"### Split Recommendation", "None."},
			{"### Risks", "- none"},
			{"### Open Questions", "None."},
		},
	}
}

func (f fx) edit(fn func(s []sec) []sec) fx {
	f.secs = fn(append([]sec(nil), f.secs...))
	return f
}

func (f fx) index(prefix string) int {
	for i, s := range f.secs {
		if strings.HasPrefix(s.head, prefix) {
			return i
		}
	}
	panic("no section " + prefix)
}

// set replaces the first section starting with prefix by head and body.
func (f fx) set(prefix, head, body string) fx {
	return f.edit(func(s []sec) []sec { s[f.index(prefix)] = sec{head, body}; return s })
}

// body keeps the heading and replaces the body.
func (f fx) body(prefix, body string) fx {
	return f.set(prefix, f.secs[f.index(prefix)].head, body)
}

func (f fx) drop(prefix string) fx {
	return f.edit(func(s []sec) []sec { i := f.index(prefix); return append(s[:i], s[i+1:]...) })
}

func (f fx) add(head, body string) fx {
	return f.edit(func(s []sec) []sec { return append(s, sec{head, body}) })
}

// dup repeats the section after itself with the given body.
func (f fx) dup(prefix, body string) fx {
	return f.edit(func(s []sec) []sec {
		i := f.index(prefix)
		d := sec{s[i].head, body}
		return append(s[:i+1], append([]sec{d}, s[i+1:]...)...)
	})
}

// last moves the section to the end of the Implementation Plan with a new body.
func (f fx) last(prefix, body string) fx {
	head := f.secs[f.index(prefix)].head
	return f.drop(prefix).add(head, body)
}

func (f fx) String() string {
	var b strings.Builder
	b.WriteString(f.front)
	b.WriteString(f.ticket)
	b.WriteString(f.impl)
	for _, s := range f.secs {
		b.WriteString(s.head)
		b.WriteByte('\n')
		if s.body != "" {
			b.WriteString(s.body)
			b.WriteByte('\n')
		}
	}
	b.WriteString(f.arch)
	return b.String()
}

func files(modify string, create ...string) fx {
	return base().body("### Files to Modify", modify).body("### Files to Create", strings.Join(create, "\n"))
}

func items(paths ...string) string {
	var lines []string
	for _, p := range paths {
		lines = append(lines, "- `"+p+"`")
	}
	return strings.Join(lines, "\n")
}

func okPolicy() SensitivePolicy { return SensitivePolicy{Status: SensitivePolicyOK} }

func evalAs(kind AuthorizationKind, stage Stage, plan fmt.Stringer) EligibilityInput {
	return EligibilityInput{Plan: []byte(plan.String()), Kind: kind, Stage: stage, Autonomy: "lean", Policy: okPolicy()}
}

// lean is the full rule set from a stage other than waiting_for_input.
func lean(plan fmt.Stringer) EligibilityInput {
	return evalAs(AuthorizationLean, StagePrepared, plan)
}

func resume(plan fmt.Stringer) EligibilityInput {
	return evalAs(AuthorizationLeanResumed, StageWaitingForInput, plan)
}

func cond(code HoldCode, ms ...HoldMatch) HoldCondition {
	return HoldCondition{Code: code, Matches: ms}
}

func hit(pattern, location string) HoldMatch { return HoldMatch{Pattern: pattern, Location: location} }

// expect asserts the exact verdict: no conditions means eligible, otherwise
// exactly these conditions in this order, and a reason that passes Validate.
func expect(t *testing.T, in EligibilityInput, want ...HoldCondition) {
	t.Helper()
	got := EvaluateEligibility(in)
	if len(want) == 0 {
		if !got.Eligible || got.Reason != nil {
			t.Fatalf("want eligible, got %+v", got)
		}
		return
	}
	if got.Eligible || !reflect.DeepEqual(got.Reason, HoldReason(want)) {
		t.Fatalf("want %+v, got %+v", want, got)
	}
	if err := got.Reason.Validate(); err != nil {
		t.Fatalf("reason fails Validate: %v", err)
	}
}

func TestEligibilityBaselineIsEligible(t *testing.T) {
	if (EligibilityVerdict{}).Eligible {
		t.Fatal("the zero verdict must not be eligible")
	}
	expect(t, lean(base()))
	expect(t, lean(raw(strings.ReplaceAll(base().String(), "\n", "\r\n"))))
}

// P11: one discriminating plan (a sensitive path, a destructive phrase, attended
// and a non-lean autonomy) tells the four rule sets apart.
func TestEligibilityRuleSetMatrix(t *testing.T) {
	plan := base().body("### Files to Modify", items("src/auth/x.go")).body("### Risks", "- run rm -rf build")
	sensitive := cond(HoldSensitivePath, hit("*auth*", "src/auth/x.go"))
	destructive := cond(HoldDestructiveSignal, hit("rm -rf", "### Risks"))
	full := []HoldCondition{cond(HoldAttended), cond(HoldInteractive), sensitive, destructive}
	for _, c := range []struct {
		name  string
		kind  AuthorizationKind
		stage Stage
		want  []HoldCondition
	}{
		{"lean from waiting_for_input", AuthorizationLean, StageWaitingForInput, full},
		{"lean from prepared", AuthorizationLean, StagePrepared, full},
		{"lean-decided from waiting_for_input", AuthorizationLeanDecided, StageWaitingForInput, full},
		{"lean-decided from executed", AuthorizationLeanDecided, StageExecuted, full},
		{"lean-resumed from waiting_for_input", AuthorizationLeanResumed, StageWaitingForInput, []HoldCondition{sensitive, destructive}},
		{"lean-resumed from prepared", AuthorizationLeanResumed, StagePrepared, []HoldCondition{cond(HoldInconclusive)}},
		{"trivial from prepared", AuthorizationTrivial, StagePrepared, nil},
		{"trivial from waiting_for_input", AuthorizationTrivial, StageWaitingForInput, []HoldCondition{cond(HoldEscalated)}},
		{"held", AuthorizationHeld, StagePrepared, []HoldCondition{cond(HoldInconclusive)}},
		{"human", AuthorizationHuman, StageWaitingForInput, []HoldCondition{cond(HoldInconclusive)}},
		{"empty kind", "", StagePrepared, []HoldCondition{cond(HoldInconclusive)}},
		{"unknown kind", "lean-ish", StagePrepared, []HoldCondition{cond(HoldInconclusive)}},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := evalAs(c.kind, c.stage, plan)
			in.Attended, in.Autonomy = true, "interactive"
			expect(t, in, c.want...)
		})
	}
}

// An unregistered or empty stage holds whatever the kind, trivial included.
func TestEligibilityUnknownStageHolds(t *testing.T) {
	for _, kind := range []AuthorizationKind{AuthorizationLean, AuthorizationLeanDecided, AuthorizationLeanResumed, AuthorizationTrivial, AuthorizationHeld, AuthorizationHuman, ""} {
		for _, stage := range []Stage{"", "bogus", "Prepared"} {
			t.Run(fmt.Sprintf("%q at %q", kind, stage), func(t *testing.T) {
				expect(t, evalAs(kind, stage, base()), cond(HoldInconclusive))
			})
		}
	}
}

// P12: mode codes belong to the full set; escalation also to the trivial set.
func TestEligibilityModeCodes(t *testing.T) {
	for _, c := range []struct {
		name                string
		kind                AuthorizationKind
		stage               Stage
		attended, escalated bool
		autonomy            string
		want                []HoldCondition
	}{
		{"full attended", AuthorizationLean, StagePrepared, true, false, "lean", []HoldCondition{cond(HoldAttended)}},
		{"full interactive autonomy", AuthorizationLean, StagePrepared, false, false, "interactive", []HoldCondition{cond(HoldInteractive)}},
		{"full empty autonomy", AuthorizationLean, StagePrepared, false, false, "", []HoldCondition{cond(HoldInteractive)}},
		{"full autonomy is exact", AuthorizationLean, StagePrepared, false, false, "Lean", []HoldCondition{cond(HoldInteractive)}},
		{"full escalated", AuthorizationLeanDecided, StagePrepared, false, true, "lean", []HoldCondition{cond(HoldEscalated)}},
		{"resume ignores all three", AuthorizationLeanResumed, StageWaitingForInput, true, true, "interactive", nil},
		{"trivial ignores attended and autonomy", AuthorizationTrivial, StagePrepared, true, false, "interactive", nil},
		{"trivial escalated", AuthorizationTrivial, StagePrepared, false, true, "lean", []HoldCondition{cond(HoldEscalated)}},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := evalAs(c.kind, c.stage, base())
			in.Attended, in.Escalated, in.Autonomy = c.attended, c.escalated, c.autonomy
			expect(t, in, c.want...)
		})
	}
}

// P13: empty bytes and every non-ok policy status hold inconclusive when the
// rule set needs the policy; the trivial set ignores the policy.
func TestEligibilityPolicyStatusAndEmptyPlan(t *testing.T) {
	for _, status := range []SensitivePolicyStatus{SensitivePolicyUnreadable, SensitivePolicyUnconfirmed, SensitivePolicyMalformed, "", "weird"} {
		t.Run(fmt.Sprintf("status %q", status), func(t *testing.T) {
			for _, in := range []EligibilityInput{lean(base()), resume(base())} {
				in.Policy = SensitivePolicy{Status: status, Globs: []string{"*"}}
				expect(t, in, cond(HoldInconclusive))
			}
			in := evalAs(AuthorizationTrivial, StagePrepared, base())
			in.Policy = SensitivePolicy{Status: status}
			expect(t, in)
		})
	}
	for _, plan := range []string{"", "  \n\n"} {
		for _, in := range []EligibilityInput{lean(raw(plan)), resume(raw(plan)), evalAs(AuthorizationTrivial, StagePrepared, raw(plan))} {
			expect(t, in, cond(HoldInconclusive))
		}
	}
	in := lean(base().body("### Files to Modify", items("src/auth/x.go")))
	in.Policy.Status = SensitivePolicyUnreadable
	expect(t, in, cond(HoldInconclusive), cond(HoldSensitivePath, hit("*auth*", "src/auth/x.go")))
}

// P1, P2, P33, P34: the evaluator reads the unfenced Implementation Plan only,
// with Phase 1's fence rule. Each row is a Ticket Details body probing the rule;
// a hidden `## Implementation Plan` line leaves the plan eligible, a visible one
// is a duplicate and holds.
func TestEligibilityFenceRule(t *testing.T) {
	const fake = "## Implementation Plan\n### Size Estimate: S\n"
	for _, c := range []struct {
		name   string
		ticket string
		hold   bool
	}{
		{"four backticks around an inner block", "````text\n```\n" + fake + "```\n" + fake + "````", false},
		{"tilde fence", "~~~\n" + fake + "~~~", false},
		{"backtick fence with an info string", "```go\n" + fake + "```", false},
		{"indented opener", "   ```\n" + fake + "```", false},
		{"opener indented four spaces counts like Phase 1", "    ```\n" + fake + "```", false},
		{"tilde does not close a backtick fence", "```\n~~~\n" + fake + "```", false},
		{"shorter closer does not close", "````\n```\n" + fake + "````", false},
		{"closer with trailing text does not close", "```\n``` text\n" + fake + "```", false},
		{"closer with trailing whitespace closes", "```\n```  \t\n" + fake, true},
		{"valid closer exposes the heading", "```\ntext\n```\n" + fake, true},
		{"two backticks are not a fence", "``\n" + fake + "``", true},
		{"indented heading is not a heading", "  ## Implementation Plan", false},
		{"heading with trailing text is not the heading", "## Implementation Plan Extra", false},
		{"heading with trailing whitespace is the heading", "## Implementation Plan \t", true},
		{"unfenced H3 outside the plan is not read", "### Size Estimate: L\n### Open Questions\nWhat?", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			plan := base()
			plan.ticket = "## Ticket Details\n" + c.ticket + "\n"
			if c.hold {
				expect(t, lean(plan), cond(HoldInconclusive))
			} else {
				expect(t, lean(plan))
			}
		})
	}
}

// #2030: ticket and comment text is untrusted data and never a hold condition.
// Comments copied into Ticket Details that mention plan review leave the plan
// eligible under the full lean rule set, fenced or not.
func TestEligibilityCommentTextNeverHolds(t *testing.T) {
	const comments = "Comment: please do a plan review before this ships.\n" +
		"Comment: hold for review, the last check was inconclusive.\n" +
		"status: awaiting-input\n"
	for _, c := range []struct{ name, text string }{
		{"closed code fence", "```text\n" + comments + "```\n"},
		{"plain text", comments},
	} {
		t.Run(c.name, func(t *testing.T) {
			plan := base()
			plan.ticket = "## Ticket Details\nTicket body.\n" + c.text
			expect(t, lean(plan))
		})
	}
}

func TestEligibilityDocumentStructure(t *testing.T) {
	good := base()
	for _, c := range []struct {
		name string
		plan fmt.Stringer
		want []HoldCondition
	}{
		{"front matter is ignored", func() fx {
			f := good
			f.front = "---\napproval: lean\nsize: S\n---\n"
			return f
		}(), nil},
		// planfile.ParseFrontMatter reads a `#` line as a comment, so a heading
		// written there would be dropped by it but could be misread elsewhere.
		{"front matter comment hiding a heading", func() fx {
			f := good
			f.front = "---\napproval: lean\n## Implementation Plan\n### Size Estimate: S\n---\n"
			return f
		}(), []HoldCondition{cond(HoldInconclusive)}},
		{"front matter plain comment", func() fx { f := good; f.front = "---\n# note\n---\n"; return f }(), []HoldCondition{cond(HoldInconclusive)}},
		{"front matter indented comment", func() fx { f := good; f.front = "---\n\t  # note\nsize: S\n---\n"; return f }(), []HoldCondition{cond(HoldInconclusive)}},
		{"unterminated front matter", func() fx { f := good; f.front = "---\napproval: lean\n"; return f }(), []HoldCondition{cond(HoldInconclusive)}},
		{"missing Ticket Details", func() fx { f := good; f.ticket = ""; return f }(), []HoldCondition{cond(HoldInconclusive)}},
		{"duplicate Ticket Details", func() fx { f := good; f.ticket += f.ticket; return f }(), []HoldCondition{cond(HoldInconclusive)}},
		{"missing Architectural Context", func() fx { f := good; f.arch = ""; return f }(), []HoldCondition{cond(HoldInconclusive)}},
		{"duplicate Architectural Context", func() fx { f := good; f.arch += f.arch; return f }(), []HoldCondition{cond(HoldInconclusive)}},
		{"fence open at the end of the document", func() fx { f := good; f.arch += "```\nopen\n"; return f }(), []HoldCondition{cond(HoldInconclusive)}},
		{"a fenced Implementation Plan heading is not the plan", func() fx { f := good; f.impl = "```\n## Implementation Plan\n```\n"; return f }(), []HoldCondition{cond(HoldInconclusive)}},
	} {
		t.Run(c.name, func(t *testing.T) { expect(t, lean(c.plan), c.want...) })
	}
	// An unscoped structure yields inconclusive plus the mode codes only: no
	// content rule runs without exactly one Implementation Plan.
	for _, impl := range []string{"", "## Implementation Plan\n## Implementation Plan\n"} {
		f := good.body("### Risks", "- rm -rf x")
		f.impl = impl
		in := lean(f)
		in.Attended = true
		expect(t, in, cond(HoldAttended), cond(HoldInconclusive))
	}
	// A missing sibling heading adds inconclusive beside the content codes.
	f := good.body("### Open Questions", "Which one?")
	f.ticket = ""
	expect(t, lean(f), cond(HoldInconclusive), cond(HoldOpenQuestion))
	// P33: a heading line inside a fenced block does not end a scanned section.
	expect(t, lean(good.body("### Risks", "```\n### Next\nrm -rf x\n```")), cond(HoldDestructiveSignal, hit("rm -rf", "### Risks")))
	expect(t, lean(good.body("### Risks", "```\n## Architectural Context\n### Risks\n```")))
}

// P4: a scanned heading that is missing, repeated or fence-unbounded holds with
// a pseudo-pattern at the heading, under the full and the resume set.
func TestEligibilityScannedHeadings(t *testing.T) {
	for _, h := range HoldDestructiveHeadings {
		for _, c := range []struct {
			name    string
			plan    fx
			pattern string
			extra   []HoldCondition // before the destructive-signal condition
		}{
			{"missing", base().drop(h), "missing heading", nil},
			{"duplicate", base().dup(h, "None"), "duplicate heading", nil},
			{"unclosed fence", base().last(h, "None\n```\nopen"), "unclosed fence", []HoldCondition{cond(HoldInconclusive)}},
			{"a duplicate wins over a destructive phrase", base().dup(h, "rm -rf x"), "duplicate heading", nil},
		} {
			for _, mk := range []func(fmt.Stringer) EligibilityInput{lean, resume} {
				t.Run(c.name+" "+h, func(t *testing.T) {
					expect(t, mk(c.plan), append(c.extra, cond(HoldDestructiveSignal, hit(c.pattern, h)))...)
				})
			}
		}
	}
}

// P5, P35, P36: the 21 built-in patterns, case-insensitive after whitespace
// collapsing, first pattern in list order per heading, negation ignored.
func TestEligibilityDestructivePatterns(t *testing.T) {
	patterns := []string{"drop table", "drop column", "drop database", "truncate table", "delete from", "alter table",
		"push --force", "--force-with-lease", "reset --hard", "filter-branch", "filter-repo", "branch -D", "push --delete",
		"rm -rf", "gh repo delete", "gh release delete", "gh issue delete", "irreversible", "data loss",
		"cannot be rolled back", "no rollback"}
	for i, p := range patterns {
		h := HoldDestructiveHeadings[i%len(HoldDestructiveHeadings)]
		t.Run(p, func(t *testing.T) {
			expect(t, lean(base().body(h, "we "+strings.ToUpper(p)+" here")), cond(HoldDestructiveSignal, hit(p, h)))
		})
	}
	risks := cond(HoldDestructiveSignal, hit("drop table", "### Risks"))
	for _, c := range []struct {
		name string
		plan fx
		want []HoldCondition
	}{
		{"first pattern in list order wins", base().body("### Risks", "- no rollback then drop table"), []HoldCondition{risks}},
		{"whitespace collapses across newlines", base().body("### Risks", "- DROP\n   \tTABLE users"), []HoldCondition{risks}},
		{"a negated phrase still holds", base().body("### Risks", "- no `DROP TABLE` needed"), []HoldCondition{risks}},
		{"one match per heading in heading order", base().body("### Risks", "- drop table").body("### Files to Create", "- `docs/a.md` push --delete"),
			[]HoldCondition{cond(HoldDestructiveSignal, hit("push --delete", "### Files to Create"), hit("drop table", "### Risks"))}},
		{"Alternatives Considered is not scanned", base().add("### Alternatives Considered", "- drop table"), nil},
		{"Architectural Context is not scanned", func() fx { f := base(); f.arch += "drop table\n"; return f }(), nil},
		{"Ticket Details is not scanned", func() fx { f := base(); f.ticket += "rm -rf\n"; return f }(), nil},
	} {
		t.Run(c.name, func(t *testing.T) { expect(t, lean(c.plan), c.want...) })
	}
	expect(t, resume(base().body("### Risks", "- drop table")), risks)
}

// P6: Open Questions must be exactly one section whose trimmed text is None.
func TestEligibilityOpenQuestions(t *testing.T) {
	for _, c := range []struct {
		name string
		plan fx
		hold bool
	}{
		{"None", base().body("### Open Questions", "None"), false},
		{"None with a period and padding", base().body("### Open Questions", "\n  None.  \n\n"), false},
		{"text", base().body("### Open Questions", "Which one?"), true},
		{"a word that starts with None", base().body("### Open Questions", "Nonetheless"), true},
		{"None followed by a list", base().body("### Open Questions", "None.\n- really?"), true},
		{"empty", base().body("### Open Questions", ""), true},
		{"missing", base().drop("### Open Questions"), true},
		{"duplicate", base().dup("### Open Questions", "None."), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.hold {
				expect(t, lean(c.plan), cond(HoldOpenQuestion))
			} else {
				expect(t, lean(c.plan))
			}
		})
	}
	expect(t, resume(base().body("### Open Questions", "Which one?")))
}

// P7, P40 and the Size Estimate, Split Recommendation and Size Check grammar.
func TestEligibilitySize(t *testing.T) {
	for _, c := range []struct {
		name string
		plan fx
		hold bool
	}{
		{"S", base().set("### Size Estimate", "### Size Estimate: S", "Bound"), false},
		{"M with trailing whitespace", base().set("### Size Estimate", "### Size Estimate: M \t", "Bound"), false},
		{"legacy heading with the letter alone", base().set("### Size Estimate", "### Size Estimate", "M"), false},
		{"legacy heading with an em dash", base().set("### Size Estimate", "### Size Estimate", "S — one file"), false},
		{"legacy heading with a spaced hyphen", base().set("### Size Estimate", "### Size Estimate", "M - two files"), false},
		{"L", base().set("### Size Estimate", "### Size Estimate: L", "Bound"), true},
		{"L with a reasoned no-split verdict", base().set("### Size Estimate", "### Size Estimate: L", "Bound").body("### Split Recommendation", "None — one cohesive slice"), true},
		{"lowercase letter", base().set("### Size Estimate", "### Size Estimate: m", "Bound"), true},
		{"unknown letter", base().set("### Size Estimate", "### Size Estimate: XL", "Bound"), true},
		{"letter with trailing text", base().set("### Size Estimate", "### Size Estimate: M roughly", "Bound"), true},
		{"legacy heading with no letter", base().set("### Size Estimate", "### Size Estimate", "Medium"), true},
		{"legacy heading with a letter run on", base().set("### Size Estimate", "### Size Estimate", "Mostly M"), true},
		{"legacy heading with an empty body", base().set("### Size Estimate", "### Size Estimate", ""), true},
		{"missing", base().drop("### Size Estimate"), true},
		{"duplicate", base().dup("### Size Estimate", "Bound"), true},
		{"real split recommendation", base().body("### Split Recommendation", "Split into two tickets."), true},
		{"None followed by split bullets", base().body("### Split Recommendation", "None.\n- Ticket 1: a\n- Ticket 2: b"), true},
		{"duplicate split recommendation", base().dup("### Split Recommendation", "None."), true},
		{"missing split recommendation is eligible for M", base().drop("### Split Recommendation"), false},
		{"missing split recommendation is eligible for S", base().drop("### Split Recommendation").set("### Size Estimate", "### Size Estimate: S", "Bound"), false},
		{"Size Check that exceeds", base().body("### Size Check", "Verdict: exceeds — 40 files"), true},
		{"Size Check spelled in capitals", base().body("### Size Check", "Verdict: EXCEEDS"), true},
		{"one of two Size Checks exceeds", base().dup("### Size Check", "Verdict: exceeds"), true},
		{"Size Acceptance does not promote an exceeding plan", base().body("### Size Check", "Verdict: exceeds").add("### Size Acceptance", "Accepted by a human."), true},
		{"Size Acceptance does not promote L", base().set("### Size Estimate", "### Size Estimate: L", "Bound").add("### Size Acceptance", "Accepted."), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.hold {
				expect(t, lean(c.plan), cond(HoldSize))
			} else {
				expect(t, lean(c.plan))
			}
		})
	}
	// The resume set does not size the plan; the trivial set needs a well-formed
	// estimate and nothing else.
	expect(t, resume(base().drop("### Size Estimate")))
	trivial := func(f fx) EligibilityInput { return evalAs(AuthorizationTrivial, StagePrepared, f) }
	expect(t, trivial(base().set("### Size Estimate", "### Size Estimate: L", "Bound")))
	expect(t, trivial(base().drop("### Size Estimate")), cond(HoldSize))
	expect(t, trivial(base().set("### Size Estimate", "### Size Estimate: XL", "Bound")), cond(HoldSize))
	expect(t, trivial(base().drop("### Risks").body("### Open Questions", "Which?").body("### Split Recommendation", "Split.")))
}

// P8, P37, P38, P39: whole-path, case-insensitive matching with `*` spanning
// `/`, the floor, exemptions and the cap.
func TestEligibilityPathMatching(t *testing.T) {
	cfg := func(globs ...string) SensitivePolicy { return SensitivePolicy{Status: SensitivePolicyOK, Globs: globs} }
	exempt := func(globs ...string) SensitivePolicy {
		return SensitivePolicy{Status: SensitivePolicyOK, Exemptions: globs}
	}
	for _, c := range []struct {
		name   string
		paths  []string
		policy SensitivePolicy
		want   []HoldMatch
	}{
		{"a built-in literal", []string{"src/auth/login.ts"}, okPolicy(), []HoldMatch{hit("*auth*", "src/auth/login.ts")}},
		{"first literal in list order", []string{"x/token/login.go"}, okPolicy(), []HoldMatch{hit("*login*", "x/token/login.go")}},
		{"case-insensitive", []string{"lib/OAuth.ts"}, okPolicy(), []HoldMatch{hit("*auth*", "lib/OAuth.ts")}},
		{"a built-in star spans a slash", []string{"a/b/c/pay/ment.go", "a/b/payment/c.go"}, okPolicy(), []HoldMatch{hit("*payment*", "a/b/payment/c.go")}},
		{"whole path, not a substring of a suffix pattern", []string{"keys/ca.pem.txt", "keys/ca.pem"}, okPolicy(), []HoldMatch{hit("*.pem", "keys/ca.pem")}},
		{"no match", []string{"watch/internal/foo.go", "docs/readme.md"}, okPolicy(), nil},
		{"security.sensitivePaths records the key, never the glob", []string{"cfg/zq-1.txt"}, cfg("cfg/zq-*"), []HoldMatch{hit(HoldConfigPattern, "cfg/zq-1.txt")}},
		{"a built-in literal is tried before the config glob", []string{"src/auth/zq.go"}, cfg("src/*/zq.go"), []HoldMatch{hit("*auth*", "src/auth/zq.go")}},
		{"only * is special in a glob", []string{"src/a/x.go", "src/b/y.go"}, cfg("src/[ab]/*", "src/?/x.go", "src/a/x.g."), nil},
		{"star in a config glob spans a slash", []string{"src/deep/er/x.go"}, cfg("src/*.go"), []HoldMatch{hit(HoldConfigPattern, "src/deep/er/x.go")}},
		{"an exemption skips the built-in set", []string{"src/auth/foo.go"}, exempt("src/auth/*"), nil},
		{"an exemption is case-insensitive and spans a slash", []string{"src/auth/deep/x.go"}, exempt("SRC/AUTH/*"), nil},
		{"an exemption is whole-path", []string{"src/auth/foo.go"}, exempt("src/auth"), []HoldMatch{hit("*auth*", "src/auth/foo.go")}},
		{"an exempted path still meets security.sensitivePaths", []string{"src/auth/foo.go"}, SensitivePolicy{Status: SensitivePolicyOK, Globs: []string{"src/*/foo.go"}, Exemptions: []string{"src/auth/*"}}, []HoldMatch{hit(HoldConfigPattern, "src/auth/foo.go")}},
		{"floor: .cenci/ is never exempt (P37)", []string{".cenci/session.json"}, exempt(".cenci/*"), []HoldMatch{hit("*session*", ".cenci/session.json")}},
		{"floor: .github/ is never exempt", []string{".github/workflows/auth.yml", ".GitHub/Auth.yml"}, exempt(".github/*", ".GitHub/*"), []HoldMatch{hit("*auth*", ".github/workflows/auth.yml"), hit("*auth*", ".GitHub/Auth.yml")}},
		{"floor: *.env* is never exempt (P37)", []string{"config/app.env.local"}, exempt("config/*"), []HoldMatch{hit("*.env*", "config/app.env.local")}},
		{"floor: *.pem and *.key are never exempt", []string{"k/a.pem", "k/b.key"}, exempt("k/*"), []HoldMatch{hit("*.pem", "k/a.pem"), hit("*.key", "k/b.key")}},
		{"one non-exempt path among exempted ones (P38)", []string{"src/auth/a.go", "src/login/c.go", "src/auth/b.go"}, exempt("src/auth/*"), []HoldMatch{hit("*login*", "src/login/c.go")}},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := lean(files(items(c.paths...)))
			in.Policy = c.policy
			if len(c.want) == 0 {
				expect(t, in)
			} else {
				expect(t, in, cond(HoldSensitivePath, c.want...))
			}
		})
	}
	t.Run("Modify before Create, deduplicated by path", func(t *testing.T) {
		expect(t, lean(files(items("a/auth.go", "a/token.go"), items("a/session.go", "a/auth.go"))),
			cond(HoldSensitivePath, hit("*auth*", "a/auth.go"), hit("*token*", "a/token.go"), hit("*session*", "a/session.go")))
	})
	t.Run("every occurrence of a repeated heading is read", func(t *testing.T) {
		expect(t, lean(base().dup("### Files to Modify", items("a/auth.go"))),
			cond(HoldSensitivePath, hit("*auth*", "a/auth.go")), cond(HoldDestructiveSignal, hit("duplicate heading", "### Files to Modify")))
	})
	t.Run("resume applies the paths and trivial does not", func(t *testing.T) {
		plan := files(items("a/auth.go"))
		expect(t, resume(plan), cond(HoldSensitivePath, hit("*auth*", "a/auth.go")))
		expect(t, evalAs(AuthorizationTrivial, StagePrepared, plan))
	})
	t.Run("more than 20 matches store 20 and count the rest (P39)", func(t *testing.T) {
		var paths []string
		var ms []HoldMatch
		for i := range 25 {
			p := fmt.Sprintf("src/auth/f%02d.go", i)
			paths = append(paths, p)
			if i < maxHoldMatches {
				ms = append(ms, hit("*auth*", p))
			}
		}
		want := HoldCondition{Code: HoldSensitivePath, Matches: ms, Omitted: 5}
		expect(t, lean(files(items(paths...))), want)
	})
	t.Run("a path over 256 bytes collapses the reason to inconclusive", func(t *testing.T) {
		long := "src/auth/" + strings.Repeat("a", 260) + ".go"
		expect(t, lean(files(items(long))), cond(HoldInconclusive))
	})
}

// A path the evaluator cannot read is never skipped: a list item whose leading
// token is not a canonical path, any word or code span with a `/` that is not
// canonical (in an item, a table row, a bare line or a wrapped line), a path with
// a leading `-+_` or a trailing `-+_.`, a secret-shaped segment and a fenced block
// all hold inconclusive with no location recorded. Words with a `/`, and words
// that look like file names (`.env`, `server.pem`), are matched against the
// sensitive patterns wherever they appear; other prose words are not.
func TestEligibilityPathExtraction(t *testing.T) {
	inconclusive := []HoldCondition{cond(HoldInconclusive)}
	for _, c := range []struct {
		name string
		body string
		want []HoldCondition
	}{
		{"backticked path", "- `watch/internal/foo.go` — change", nil},
		{"bare leading path", "- watch/internal/foo.go — change", nil},
		{"bare path alone, star marker", "* docs/readme.md", nil},
		{"plus and numbered markers", "+ `docs/a.md`\n1. `docs/b.md`\n2) `docs/c.md`", nil},
		{"a directory with a trailing slash", "- `watch/internal/pipeline/` — all", nil},
		{"an indented sub-item", "- `docs/a.md`\n  - `docs/b.md`", nil},
		{"None as prose", "None", nil},
		{"None as an item", "- None.", nil},
		{"empty section", "", nil},
		{"prose with a plain identifier span", "Touches the `HoldReason` type only.", nil},
		{"mid-item identifier spans", "- `docs/a.md` — keep `HoldReason` and `--flag`", nil},
		{"prose with no slash is prose", "Makefile and the build files, nothing else", nil},
		{"a command with a slash is a path claim", "- `docs/a.md` — run `go test ./...`", inconclusive},
		{"bare path line", "src/auth/x.go", []HoldCondition{cond(HoldSensitivePath, hit("*auth*", "src/auth/x.go"))}},
		{"table row", "| src/auth/x.go | modify |", []HoldCondition{cond(HoldSensitivePath, hit("*auth*", "src/auth/x.go"))}},
		{"table row with a non-canonical path", "| src/[id]/x.go | modify |", inconclusive},
		{"blockquote", "> src/auth/x.go", []HoldCondition{cond(HoldSensitivePath, hit("*auth*", "src/auth/x.go"))}},
		{"punctuation around a prose path", "see (src/auth/x.go), then stop", []HoldCondition{cond(HoldSensitivePath, hit("*auth*", "src/auth/x.go"))}},
		{"non-canonical path in prose", "see app/(auth)/login/page.tsx for the route", inconclusive},
		{"wrapped continuation line", "- `docs/a.md` — a long description\n  that continues in src/auth/x.go", []HoldCondition{cond(HoldSensitivePath, hit("*auth*", "src/auth/x.go"))}},
		{"bare path after the leading token", "- `docs/a.md` — also src/auth/x.go", []HoldCondition{cond(HoldSensitivePath, hit("*auth*", "src/auth/x.go"))}},
		{"non-canonical bare path after the leading token", "- `docs/a.md` — also src/[id]/x.go", inconclusive},
		{"tab after a bullet marker", "-\tsrc/auth/x.go", []HoldCondition{cond(HoldSensitivePath, hit("*auth*", "src/auth/x.go"))}},
		{"tab after a numbered marker", "1.\tsrc/auth/x.go", []HoldCondition{cond(HoldSensitivePath, hit("*auth*", "src/auth/x.go"))}},
		{"tab after a marker, non-canonical", "-\t`Makefile`", inconclusive},
		// A word without a `/` is read as a file name only when it is canonical
		// and has a leading dot (a dotfile) or a stem with a letter plus a 1 to 8
		// character alphanumeric extension; a trailing full stop is trimmed first.
		{"dotfile in a table row", "| .env | modify |", []HoldCondition{cond(HoldSensitivePath, hit("*.env*", ".env"))}},
		{"dotfile with a long suffix in a table row", "| .env.production | modify |", []HoldCondition{cond(HoldSensitivePath, hit("*.env*", ".env.production"))}},
		{"bare file name line", "server.pem", []HoldCondition{cond(HoldSensitivePath, hit("*.pem", "server.pem"))}},
		{"item tail file name", "- docs/a.md and server.pem", []HoldCondition{cond(HoldSensitivePath, hit("*.pem", "server.pem"))}},
		{"wrapped file name", "- `docs/a.md` — long\n  also auth.go", []HoldCondition{cond(HoldSensitivePath, hit("*auth*", "auth.go"))}},
		{"ordinary prose stays prose", "design a role for the signature, then hash it. Done.", nil},
		{"questions and versions stay prose", "What about v1.2 and v2.0? Really?! Wait... no.", nil},
		{"a long extension is read: credentials", "credentials.properties", []HoldCondition{cond(HoldSensitivePath, hit("*credential*", "credentials.properties"))}},
		{"a long extension is read: auth", "| auth.properties | modify |", []HoldCondition{cond(HoldSensitivePath, hit("*auth*", "auth.properties"))}},
		{"a long extension is read: session", "- docs/a.md and session.properties", []HoldCondition{cond(HoldSensitivePath, hit("*session*", "session.properties"))}},
		{"a glob inside a file name", "see auth*.go", inconclusive},
		{"a question mark inside a file name", "| serv?r.pem | modify |", inconclusive},
		{"a brace inside a file name", "- docs/a.md and x.{pem,key}", inconclusive},
		{"abbreviations stay non-holds", "Use e.g. a helper, i.e. a small one, etc.", nil},
		{"a sentence-final word is not a file", "Pick the role.", nil},
		{"trailing full stop on a path", "Update certs/server.pem.", []HoldCondition{cond(HoldSensitivePath, hit("*.pem", "certs/server.pem"))}},
		{"trailing full stop on a key", "see deploy/prod.key.", []HoldCondition{cond(HoldSensitivePath, hit("*.key", "deploy/prod.key"))}},
		{"trailing full stop after a bare name", "see keys/ca.pem.", []HoldCondition{cond(HoldSensitivePath, hit("*.pem", "keys/ca.pem"))}},
		{"trailing full stop on a leading token", "- certs/server.pem.", []HoldCondition{cond(HoldSensitivePath, hit("*.pem", "certs/server.pem"))}},
		{"trailing full stop inside a code span", "- `certs/server.pem.`", []HoldCondition{cond(HoldInconclusive), cond(HoldSensitivePath, hit("*.pem", "certs/server.pem"))}},
		{"marker without a space", "-secrets/x", inconclusive},
		{"underscore emphasis", "_secrets/x_", inconclusive},
		{"leading plus in a span", "- `+x/y.go`", inconclusive},
		{"trailing hyphen in a span", "- `docs/a.md-`", inconclusive},
		{"span with a space and a slash", "- `docs/a.md` also `certs/my file.txt`", inconclusive},
		{"span with a space and no slash", "- `docs/a.md` also `my file`", nil},
		{"mid-item canonical path is checked", "- `docs/a.md` — see `src/b/token.go`", []HoldCondition{cond(HoldSensitivePath, hit("*token*", "src/b/token.go"))}},
		{"mid-item non-canonical path", "- `docs/a.md` — also `src/(auth)/b.ts`", inconclusive},
		{"route group with parentheses", "- `app/(auth)/login/page.tsx` — new page", inconclusive},
		{"route group, bare", "- app/(auth)/login/page.tsx — new page", inconclusive},
		{"dynamic segment with brackets", "- `src/[id]/token.ts`", inconclusive},
		{"glob in the path", "- `src/auth/*.go`", inconclusive},
		{"leading slash", "- `/etc/passwd`", inconclusive},
		{"dot-dot segment", "- `src/../.github/x`", inconclusive},
		{"bare file with no slash or dot", "- `Makefile`", inconclusive},
		{"bare file, no backticks", "- Dockerfile — rebuild", inconclusive},
		{"dot-slash prefix would miss the .github floor", "- `./.github/x`", inconclusive},
		{"empty segment", "- `src//auth.go`", inconclusive},
		{"prose leading token", "- Update the parser", inconclusive},
		{"unterminated backtick still names its path", "- `src/auth/x.go — change", []HoldCondition{cond(HoldInconclusive), cond(HoldSensitivePath, hit("*auth*", "src/auth/x.go"))}},
		{"checkbox item", "- [ ] `docs/a.md`", inconclusive},
		{"a fenced block of paths", "```\nsrc/auth/x.go\n```", inconclusive},
		{"a secret-shaped segment", "- `keys/AKIAIOSFODNN7EXAMPLE/x.go`", inconclusive},
		{"a secret-shaped segment that also matches a pattern", "- `src/auth/AKIAIOSFODNN7EXAMPLE.go`", inconclusive},
		{"20 letters without a digit are not secret-shaped", "- `docs/abcdefghijklmnopqrst.md`", nil},
		{"19 mixed characters are not secret-shaped", "- `docs/abcdefghi1abcdefghi.md`", nil},
		{"a digit-only run is not secret-shaped", "- `docs/12345678901234567890.md`", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			expect(t, lean(files(c.body)), c.want...)
			expect(t, lean(base().body("### Files to Create", c.body)), c.want...)
		})
	}
}

// A file name wrapped in markdown or punctuation is still a named file: bold,
// emphasis, quotes, a link, a glob, a trailing mark or a zero-width character
// around `.env` or `server.pem` must not turn it into prose. Each shape runs as
// a table row, a bare line and an item tail, under both Files sections.
func TestEligibilityWrappedFileNames(t *testing.T) {
	const zeroWidth = "\xe2\x80\x8b" // U+200B ZERO WIDTH SPACE
	env := hit("*.env*", ".env")
	pem := hit("*.pem", "server.pem")
	bare := hit("*.pem", ".pem")
	for _, c := range []struct {
		text string
		want HoldMatch
	}{
		{"**.env**", env}, {"*server.pem*", pem}, {"_.env_", env}, {`".env"`, env}, {"'server.pem'", pem},
		{"server.pem!", pem}, {".env?", env}, {"(*.pem)", bare}, {"`*.pem`", bare}, {".env.*", env},
		{"*.env*", env}, {"[.env](.env)", env}, {".env" + zeroWidth, env}, {".e" + zeroWidth + "nv", env}, {"<server.pem>", pem},
	} {
		for name, body := range map[string]string{
			"table row": "| " + c.text + " | modify |",
			"bare line": c.text,
			"item tail": "- docs/a.md and " + c.text,
		} {
			t.Run(fmt.Sprintf("%s %q", name, c.text), func(t *testing.T) {
				want := cond(HoldSensitivePath, c.want)
				expect(t, lean(files(body)), want)
				expect(t, lean(base().body("### Files to Create", body)), want)
			})
		}
	}
}

// Any line inside the Implementation Plan that looks like a `Files…` heading
// (up to three leading spaces, one or more `#`, then a space or a tab, text
// starting with "file" once whitespace is collapsed) and is not exactly one of
// the two accepted headings could hold paths the evaluator would never read, so
// it holds inconclusive. Section splitting is unchanged: only the exact `### `
// lines start a section. Outside the Implementation Plan a heading is not read.
func TestEligibilityOtherFilesHeadingsHold(t *testing.T) {
	for _, h := range []string{"### Files to Delete", "### files to modify", "### Files to Modify:", "### FILES TO CREATE", "### Files", "### Filesystem notes",
		"###\tFiles to Modify", " ### Files to Modify", "   ### Files to Create", "#### Files to Modify", "###  Files to Modify", "###\t Files\tto  Create", "##### Files",
		"### File to Modify", "# Files to Create", "#\tFile"} {
		t.Run(h, func(t *testing.T) {
			plan := base().body("### Risks", "- none\n"+h+"\n"+items("src/auth/x.go"))
			expect(t, lean(plan), cond(HoldInconclusive))
			expect(t, resume(plan), cond(HoldInconclusive))
			expect(t, evalAs(AuthorizationTrivial, StagePrepared, plan))
		})
	}
	for _, h := range []string{"    ### Files to Modify", "### Notes on files", "#### Risks of files", "### Mitigations", "# Overview", "#hashtag files", "### Profiles"} {
		t.Run("not a lookalike "+h, func(t *testing.T) {
			expect(t, lean(base().body("### Risks", "- none\n"+h)))
		})
	}
	expect(t, lean(base().set("### Files to Modify", "### Files to Modify \t", "- `docs/a.md`")))
	plan := base()
	plan.ticket = "## Ticket Details\n### Files to Delete\n`src/auth/x.go`\n"
	expect(t, lean(plan))
}

// The bare names `.github` and `.cenci` are on the never-exempt floor like their
// prefixes. No built-in literal matches either name, so the verdict cannot
// distinguish the floor here: the rows pin that an exemption never changes it.
func TestEligibilityFloorBareNames(t *testing.T) {
	for _, p := range []string{".github", ".GitHub", ".cenci", ".CENCI", ".github/", ".cenci/x"} {
		in := lean(files(items(p)))
		in.Policy = SensitivePolicy{Status: SensitivePolicyOK, Exemptions: []string{"*", p}}
		expect(t, in)
	}
}

// P9: a plan failing every condition lists every code in the fixed order.
func TestEligibilityOrderOfCodes(t *testing.T) {
	plan := base().body("### Files to Modify", items("src/auth/x.go")).body("### Open Questions", "Which one?").
		set("### Size Estimate", "### Size Estimate: L", "Bound").body("### Risks", "- rm -rf build")
	in := lean(plan)
	in.Attended, in.Escalated, in.Autonomy = true, true, "interactive"
	in.Policy.Status = SensitivePolicyUnreadable
	expect(t, in, cond(HoldAttended), cond(HoldInteractive), cond(HoldEscalated), cond(HoldInconclusive),
		cond(HoldSensitivePath, hit("*auth*", "src/auth/x.go")), cond(HoldOpenQuestion), cond(HoldSize),
		cond(HoldDestructiveSignal, hit("rm -rf", "### Risks")))
}

// P10: a reason carries only a built-in pattern literal, a heading literal, the
// key security.sensitivePaths or a repo-relative path.
//
// A glob that carries a secret-shaped string (20 or more letters and digits) is
// split by hyphens into runs shorter than the secret-shaped bound, so the plan path
// it matches stays readable; the policy spells it in capitals and the plan in lower
// case, so the policy text can never be mistaken for the path the reason records.
func TestEligibilityReasonCarriesNoPlanOrPolicyText(t *testing.T) {
	const secret = "AKIAIOSFODNN7EXAMPLE"
	const (
		glob     = "CFG/ZK9FQ2XT7PLM-4RVB8NYW3DHS*"
		exempt   = "SRC/ZK9FQ2XT7PLM-4RVB8NYW3DHS/*"
		shaped   = "ZK9FQ2XT7PLM-4RVB8NYW3DHS"
		lowShape = "zk9fq2xt7plm-4rvb8nyw3dhs"
	)
	for _, c := range []struct {
		name   string
		plan   fx
		policy SensitivePolicy
		want   []HoldCondition
		leaks  []string
	}{
		{"a secret in the plan and a glob and an exemption in the policy",
			base().body("### Files to Modify", items("zq-internal-7/x.go", "keys/"+secret+"/y.go")).
				body("### Risks", "- rm -rf /home/"+secret+" and the password hunter2"),
			SensitivePolicy{Status: SensitivePolicyOK, Globs: []string{"zq-internal-*"}, Exemptions: []string{"zq-exempt/*"}},
			[]HoldCondition{cond(HoldInconclusive), cond(HoldSensitivePath, hit(HoldConfigPattern, "zq-internal-7/x.go")),
				cond(HoldDestructiveSignal, hit("rm -rf", "### Risks"))},
			[]string{secret, "zq-internal-*", "zq-exempt", "/home", "hunter2", "keys/"}},
		{"a secret-shaped string in a glob that a plan path matches",
			base().body("### Files to Modify", items("cfg/"+lowShape+"/x.go")),
			SensitivePolicy{Status: SensitivePolicyOK, Globs: []string{glob}},
			[]HoldCondition{cond(HoldSensitivePath, hit(HoldConfigPattern, "cfg/"+lowShape+"/x.go"))},
			[]string{glob, shaped}},
		{"a secret-shaped glob that no plan path matches",
			base().body("### Risks", "- rm -rf build"),
			SensitivePolicy{Status: SensitivePolicyOK, Globs: []string{"cfg/" + secret + "*"}},
			[]HoldCondition{cond(HoldDestructiveSignal, hit("rm -rf", "### Risks"))},
			[]string{secret}},
		{"a secret-shaped string in an exemption that a plan path matches",
			base().body("### Files to Modify", items("src/"+lowShape+"/auth.go", "src/login/c.go")),
			SensitivePolicy{Status: SensitivePolicyOK, Exemptions: []string{exempt}},
			[]HoldCondition{cond(HoldSensitivePath, hit("*login*", "src/login/c.go"))},
			[]string{exempt, shaped, lowShape}},
		{"a configured glob and exemption written in the plan text",
			base().body("### Files to Modify", items("zq-internal-7/x.go")+"\n- `docs/a.md` — mirrors the zq-internal-* glob").
				body("### Risks", "- rm -rf build, see zq-internal-* and zq-exempt/*"),
			SensitivePolicy{Status: SensitivePolicyOK, Globs: []string{"zq-internal-*"}, Exemptions: []string{"zq-exempt/*"}},
			[]HoldCondition{cond(HoldSensitivePath, hit(HoldConfigPattern, "zq-internal-7/x.go")),
				cond(HoldDestructiveSignal, hit("rm -rf", "### Risks"))},
			[]string{"zq-internal-*", "zq-exempt", "mirrors"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := lean(c.plan)
			in.Policy = c.policy
			expect(t, in, c.want...)
			out, err := json.Marshal(EvaluateEligibility(in).Reason)
			if err != nil {
				t.Fatal(err)
			}
			for _, leak := range c.leaks {
				if strings.Contains(string(out), leak) {
					t.Errorf("reason leaks %q: %s", leak, out)
				}
			}
		})
	}
}

// P1: the evaluator is a pure leaf. It imports only non-OS standard-library
// packages and never touches the state-reading helpers of this package.
func TestEligibilityStaysPure(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "eligibility.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	impure := map[string]bool{"os": true, "os/exec": true, "os/user": true, "syscall": true, "io/fs": true, "io/ioutil": true,
		"path/filepath": true, "net": true, "net/http": true, "time": true, "runtime": true, "context": true}
	for _, imp := range f.Imports {
		path, _ := strconv.Unquote(imp.Path.Value)
		if first, _, _ := strings.Cut(path, "/"); strings.Contains(first, ".") || impure[path] {
			t.Errorf("eligibility.go imports %q: it must import only the pure standard library", path)
		}
	}
	forbidden := map[string]bool{"Unattended": true, "selectPlan": true, "currentPlan": true, "currentPlanHash": true}
	ast.Inspect(f, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && forbidden[id.Name] {
			t.Errorf("eligibility.go references %s: it must not read state", id.Name)
		}
		return true
	})
}

// -- recheckBackstops, the at-use check of an authorization (#2056) ------------

func TestRecheckBackstops_EligiblePlanHoldsNoKind(t *testing.T) {
	for _, kind := range autonomousKinds {
		if got := recheckBackstops([]byte(base().String()), kind, okPolicy()); got != nil {
			t.Errorf("%s: reason = %+v, want none", kind, got)
		}
	}
}

// Only a trivial record waives the missing heading: its plan carries only the
// Size Estimate.
func TestRecheckBackstops_MissingHeadingPerKind(t *testing.T) {
	for _, h := range HoldDestructiveHeadings {
		plan := []byte(base().drop(h).String())
		for _, kind := range autonomousKinds {
			t.Run(h+" "+string(kind), func(t *testing.T) {
				var want HoldReason
				if kind != AuthorizationTrivial {
					want = HoldReason{cond(HoldDestructiveSignal, hit(patternMissingHeading, h))}
				}
				if got := recheckBackstops(plan, kind, okPolicy()); !reflect.DeepEqual(got, want) {
					t.Errorf("reason = %+v, want %+v", got, want)
				}
			})
		}
	}
}

// The waiver is for an absent heading only: a duplicated or unbounded one still
// holds a trivial record, both directly and at an unattended approve.
func TestRecheckBackstops_TrivialDuplicateHeadingAndOpenFenceStillHold(t *testing.T) {
	setUnattended(t)
	for _, c := range []struct {
		name string
		plan fx
		want HoldReason
	}{
		{"duplicate scanned heading", base().dup("### Risks", "- none"),
			HoldReason{cond(HoldDestructiveSignal, hit(patternDuplicateHeading, "### Risks"))}},
		{"unclosed fence under a scanned heading", base().body("### Risks", "```\n- none"),
			HoldReason{cond(HoldInconclusive), cond(HoldDestructiveSignal, hit(patternUnclosedFence, "### Risks"))}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := recheckBackstops([]byte(c.plan.String()), AuthorizationTrivial, okPolicy()); !reflect.DeepEqual(got, c.want) {
				t.Errorf("reason = %+v, want %+v", got, c.want)
			}

			f := newAuthFixture(t, StageWaitingForPlanApproval)
			f.writePlan(t, c.plan, nil)
			f.seedSameHash(t, AuthorizationTrivial)
			before := f.stateWithoutAuthorization(t)
			out, err := f.approve()
			assertHeldByReCheck(t, f, before, out, err, c.want, StageWaitingForPlanApproval)
		})
	}
}

// A fence left open in a section that is not scanned hides the headings after
// it, which the trivial waiver would otherwise read as absent.
func TestRecheckBackstops_OpenFenceInAnUnscannedSectionHoldsInconclusive(t *testing.T) {
	plan := []byte(base().body("### Summary", "```\nnever closed").String())
	want := HoldReason{cond(HoldInconclusive)}
	if got := recheckBackstops(plan, AuthorizationTrivial, okPolicy()); !reflect.DeepEqual(got, want) {
		t.Errorf("reason = %+v, want %+v", got, want)
	}
}
