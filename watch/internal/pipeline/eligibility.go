package pipeline

// The pure plan-eligibility evaluator (#1844, part of #1762): plan bytes plus
// trusted, already-resolved inputs in, either an eligible verdict or an ordered,
// capped and redacted HoldReason out. It reads no file, environment, clock or
// pipeline state; the persist rule of an autonomous `plan --authorization`
// (authorization.go, evaluatePlan) resolves its inputs and calls it (#1846).
// An unattended `plan --approve` calls recheckBackstops instead (#2056), which
// runs only the sensitive-path and destructive-signal checks: the rule sets below
// apply at persist, not at use.
//
// The rule set is chosen by (requested kind, persisted pre-transition stage):
//
//   - lean, lean-decided: the full set (every rule below);
//   - lean-resumed from waiting_for_input: the resume set (the three required
//     headings, sensitive-path and destructive-signal);
//   - trivial from any other stage: the trivial set (the three required
//     headings, a well-formed Size Estimate and no escalation);
//   - every other cell holds and lists exactly one code, because the stage
//     waiting_for_input is shared by resumed drafts and fresh sizing re-plans:
//     lean-resumed elsewhere and any unknown kind is inconclusive, trivial from
//     waiting_for_input is escalated. A stage that is not registered
//     (IsKnownStage) is inconclusive whatever the kind.
//
// The plan is read the way flow/skills/implement/phases/phase-1-plan.md reads
// it: a fence opens on three or more backticks or tildes after any leading
// spaces and closes only on the same character, at least as long, followed only
// by whitespace; a heading is an exact `## ` or `### ` line with no leading
// space (trailing spaces, tabs and CR tolerated). Heading rules are scoped to
// the single unfenced `## Implementation Plan`, so a fenced ticket body that
// repeats a heading is never read as one.
//
// Nothing in a reason is plan text: a match carries a built-in pattern literal
// (or HoldConfigPattern) and a heading literal or a repo-relative path. A path
// the evaluator cannot state safely is never recorded: it holds `inconclusive`
// without a location.

import (
	"strings"
	"unicode"
)

// SensitivePolicyStatus is the closed set describing how the trusted
// sensitive-path policy was read. The zero value is not ok.
type SensitivePolicyStatus string

const (
	SensitivePolicyOK          SensitivePolicyStatus = "ok"
	SensitivePolicyMalformed   SensitivePolicyStatus = "malformed"
	SensitivePolicyUnconfirmed SensitivePolicyStatus = "unconfirmed"
	SensitivePolicyUnreadable  SensitivePolicyStatus = "unreadable"
)

// SensitivePolicy is the trusted sensitive-path policy: the globs of
// `security.sensitivePaths` and the resolved exemptions. Globs and Exemptions
// are read only when Status is ok; any other status holds `inconclusive`.
type SensitivePolicy struct {
	Status     SensitivePolicyStatus
	Globs      []string
	Exemptions []string
}

// EligibilityInput is everything the evaluator sees.
type EligibilityInput struct {
	// Plan is the whole plan file; its leading front matter is not evaluated.
	Plan []byte
	// Kind is the requested `plan --authorization` kind and Stage the persisted
	// pre-transition stage.
	Kind  AuthorizationKind
	Stage Stage
	// Attended is the already-resolved attended boolean. Its zero value, false,
	// is the permissive state (an unattended session): a caller must always set
	// it, and Escalated, explicitly from what it resolved, never leave either
	// to default.
	Attended bool
	// Autonomy is the raw repo planning.autonomy value; only exactly `lean` passes.
	Autonomy string
	// Escalated is the durable escalation state. Its zero value, false, is the
	// permissive state: a caller that cannot derive it must set it true.
	Escalated bool
	Policy    SensitivePolicy
}

// EligibilityVerdict is eligible, or a validated reason. The zero value is not
// eligible.
type EligibilityVerdict struct {
	Eligible bool
	Reason   HoldReason
}

// destructivePatterns are the built-in destructive-operation patterns of
// phase-1-plan.md `## Lean Approval Path`, in that list's order.
var destructivePatterns = []string{
	"drop table", "drop column", "drop database", "truncate table", "delete from",
	"alter table", "push --force", "--force-with-lease", "reset --hard",
	"filter-branch", "filter-repo", "branch -D", "push --delete", "rm -rf",
	"gh repo delete", "gh release delete", "gh issue delete", "irreversible",
	"data loss", "cannot be rolled back", "no rollback",
}

// The pseudo-patterns of a scanned heading that cannot be scanned.
const (
	patternMissingHeading   = "missing heading"
	patternDuplicateHeading = "duplicate heading"
	patternUnclosedFence    = "unclosed fence"
)

const (
	headingTicketDetails = "## Ticket Details"
	headingImplPlan      = "## Implementation Plan"
	headingArchContext   = "## Architectural Context"
	headingOpenQuestions = "### Open Questions"
	headingSizeCheck     = "### Size Check"
	headingSplit         = "### Split Recommendation"
	headingFilesModify   = "### Files to Modify"
	headingFilesCreate   = "### Files to Create"
	sizeEstimatePrefix   = "### Size Estimate"
	// secretRun is the length of an alphanumeric run, mixing letters and digits,
	// that makes a path segment secret-shaped.
	secretRun = 20
	// bom is the UTF-8 byte order mark that planfile.ParseFrontMatter drops.
	bom = "\xef\xbb\xbf"
)

type ruleSet int

const (
	ruleRefused ruleSet = iota // the zero value refuses: default-deny
	ruleFull
	ruleResume
	ruleTrivial
)

// needsPolicy reports whether rs reads Autonomy and Policy, so a caller resolves
// the trusted policy only then.
func (rs ruleSet) needsPolicy() bool { return rs == ruleFull || rs == ruleResume }

// selectRuleSet maps (kind, stage) to a rule set, or to the one code a refused
// cell returns.
func selectRuleSet(kind AuthorizationKind, stage Stage) (ruleSet, HoldCode) {
	if !IsKnownStage(stage) {
		return ruleRefused, HoldInconclusive
	}
	switch kind {
	case AuthorizationLean, AuthorizationLeanDecided:
		return ruleFull, ""
	case AuthorizationLeanResumed:
		if stage == StageWaitingForInput {
			return ruleResume, ""
		}
	case AuthorizationTrivial:
		if stage == StageWaitingForInput {
			return ruleRefused, HoldEscalated
		}
		return ruleTrivial, ""
	}
	return ruleRefused, HoldInconclusive
}

// EvaluateEligibility judges whether a plan may be authorized without a human.
func EvaluateEligibility(in EligibilityInput) EligibilityVerdict {
	rs, refusal := selectRuleSet(in.Kind, in.Stage)
	if rs == ruleRefused {
		return EligibilityVerdict{Reason: HoldReason{{Code: refusal}}}
	}

	d := parseDocument(in.Plan)
	var f findings
	f.inconclusive = !d.structureOK()
	pol := in.Policy
	if rs.needsPolicy() && pol.Status != SensitivePolicyOK {
		f.inconclusive = true
		pol = SensitivePolicy{} // untrusted globs and exemptions are never read
	}
	if d.scoped() {
		switch rs {
		case ruleFull:
			f.openQuestion = !d.noneSection(headingOpenQuestions)
			f.size = d.sizeHolds(true)
			f.checkPaths(d, pol)
			f.checkDestructive(d, false)
		case ruleResume:
			f.checkPaths(d, pol)
			f.checkDestructive(d, false)
		case ruleTrivial:
			f.size = d.sizeHolds(false)
		}
	}

	var r HoldReason
	add := func(on bool, c HoldCondition) {
		if on {
			r = append(r, c)
		}
	}
	full := rs == ruleFull
	add(full && in.Attended, HoldCondition{Code: HoldAttended})
	add(full && in.Autonomy != "lean", HoldCondition{Code: HoldInteractive})
	add((full || rs == ruleTrivial) && in.Escalated, HoldCondition{Code: HoldEscalated})
	add(f.inconclusive, HoldCondition{Code: HoldInconclusive})
	add(len(f.sensitive) > 0, capped(HoldSensitivePath, f.sensitive))
	add(f.openQuestion, HoldCondition{Code: HoldOpenQuestion})
	add(f.size, HoldCondition{Code: HoldSize})
	add(len(f.destructive) > 0, capped(HoldDestructiveSignal, f.destructive))

	if len(r) == 0 {
		return EligibilityVerdict{Eligible: true}
	}
	return EligibilityVerdict{Reason: storable(r)}
}

// recheckBackstops is the at-use check of an autonomous record (#2056): the
// sensitive-path and destructive-signal checks alone, run again on the current
// plan bytes under freshly read policy, whatever rule set recorded the plan. It
// returns nil when both pass. Only a `trivial` record is excused a missing
// scanned heading, because its plan carries only the Size Estimate; a repeated or
// fence-unbounded heading holds every kind. A plan that cannot be scoped, a fence
// left open anywhere and a policy that is not ok hold `inconclusive`.
func recheckBackstops(plan []byte, kind AuthorizationKind, pol SensitivePolicy) HoldReason {
	d := parseDocument(plan)
	var f findings
	f.inconclusive = !d.scoped() || d.fenceOpen
	if pol.Status != SensitivePolicyOK {
		f.inconclusive = true
		pol = SensitivePolicy{} // untrusted globs and exemptions are never read
	}
	if d.scoped() {
		f.checkPaths(d, pol)
		f.checkDestructive(d, kind == AuthorizationTrivial)
	}

	var r HoldReason
	if f.inconclusive {
		r = append(r, HoldCondition{Code: HoldInconclusive})
	}
	if len(f.sensitive) > 0 {
		r = append(r, capped(HoldSensitivePath, f.sensitive))
	}
	if len(f.destructive) > 0 {
		r = append(r, capped(HoldDestructiveSignal, f.destructive))
	}
	if len(r) == 0 {
		return nil
	}
	return storable(r)
}

// storable returns the non-empty r, or the one code that carries no text when r
// does not validate (for example a location over 256 bytes): such a reason must
// never be stored.
func storable(r HoldReason) HoldReason {
	if r.Validate() != nil {
		return HoldReason{{Code: HoldInconclusive}}
	}
	return r
}

// capped stores at most maxHoldMatches matches and counts the rest.
func capped(code HoldCode, ms []HoldMatch) HoldCondition {
	c := HoldCondition{Code: code, Matches: ms}
	if len(ms) > maxHoldMatches {
		c.Matches = ms[:maxHoldMatches]
		c.Omitted = min(len(ms)-maxHoldMatches, maxHoldOmitted)
	}
	return c
}

// findings collects what the rules found, in the evaluator's own terms.
type findings struct {
	inconclusive, openQuestion, size bool
	sensitive, destructive           []HoldMatch
}

// ---- document parsing -------------------------------------------------------

type docLine struct {
	text   string
	fenced bool // inside a fence, or a fence delimiter line
}

// section is one unfenced `### ` section of the Implementation Plan.
type section struct {
	heading   string // the heading line without trailing space, tab or CR
	body      []docLine
	openFence bool // a fence was still open after the last body line
}

type document struct {
	badFrontMatter bool
	filesLookalike bool           // an unfenced Implementation Plan line looks like a Files heading but is not one of the two
	fenceOpen      bool           // a fence is still open at the end of the document
	h2             map[string]int // unfenced occurrences of the three required headings
	sections       []section      // the H3 sections of every Implementation Plan occurrence
}

// parseDocument strips the front matter the way planfile.ParseFrontMatter reads
// it (an opening `---` line, then a closing line starting with `---`), then
// walks the lines with Phase 1's fence rule.
func parseDocument(plan []byte) document {
	d := document{h2: map[string]int{}}
	lines := strings.Split(strings.TrimPrefix(string(plan), bom), "\n")
	if lines[0] == "---" || lines[0] == "---\r" {
		end := -1
		for i := 2; i < len(lines); i++ {
			if strings.HasPrefix(lines[i], "---") {
				end = i
				break
			}
		}
		if end < 0 {
			d.badFrontMatter = true
			return d
		}
		for _, l := range lines[1:end] {
			// ParseFrontMatter reads a `#` line as a comment and drops it; the
			// block is not evaluated, so text hidden there must not pass unseen.
			if strings.HasPrefix(strings.TrimSpace(l), "#") {
				d.badFrontMatter = true
				return d
			}
		}
		lines = lines[end+1:]
	}

	var (
		fence, inImpl bool
		fenceCh       byte
		fenceLen      int
		cur           *section
	)
	closeSection := func() {
		if cur != nil {
			d.sections = append(d.sections, *cur)
			cur = nil
		}
	}
	for _, raw := range lines {
		delim := false
		t := strings.TrimLeft(raw, " ")
		if t != "" && (t[0] == '`' || t[0] == '~') {
			n := len(t) - len(strings.TrimLeft(t, t[:1]))
			switch {
			case n < 3:
			case !fence:
				fence, fenceCh, fenceLen, delim = true, t[0], n, true
			case t[0] == fenceCh && n >= fenceLen && strings.Trim(t[n:], " \t\r") == "":
				fence, delim = false, true
			}
		}
		fenced := fence || delim
		if inImpl && !fenced && filesLookalike(raw) {
			d.filesLookalike = true
		}
		switch {
		case !fenced && strings.HasPrefix(raw, "## "):
			closeSection()
			inImpl = false
			switch name := strings.TrimRight(raw, " \t\r"); name {
			case headingTicketDetails, headingArchContext:
				d.h2[name]++
			case headingImplPlan:
				d.h2[name]++
				inImpl = true
			}
		case inImpl && !fenced && strings.HasPrefix(raw, "### "):
			closeSection()
			cur = &section{heading: strings.TrimRight(raw, " \t\r")}
		case inImpl && cur != nil:
			cur.body = append(cur.body, docLine{raw, fenced})
		}
	}
	if fence && cur != nil {
		cur.openFence = true
	}
	closeSection()
	d.fenceOpen = fence
	return d
}

// structureOK reports whether the front matter is terminated, no fence is left
// open and each required heading appears exactly once.
func (d document) structureOK() bool {
	return !d.badFrontMatter && !d.fenceOpen &&
		d.h2[headingTicketDetails] == 1 && d.h2[headingImplPlan] == 1 && d.h2[headingArchContext] == 1
}

// scoped reports whether exactly one Implementation Plan exists; content rules
// run only then.
func (d document) scoped() bool { return !d.badFrontMatter && d.h2[headingImplPlan] == 1 }

func (d document) find(heading string) []section {
	var out []section
	for _, s := range d.sections {
		if s.heading == heading {
			out = append(out, s)
		}
	}
	return out
}

func (s section) text() string {
	parts := make([]string, len(s.body))
	for i, l := range s.body {
		parts[i] = l.text
	}
	return strings.Join(parts, "\n")
}

// collapse lowercases and folds every run of whitespace, newlines included, to
// one space.
func collapse(s string) string { return strings.Join(strings.Fields(strings.ToLower(s)), " ") }

// noneSection reports whether the heading appears exactly once with a trimmed
// body of `None` or `None.`.
func (d document) noneSection(heading string) bool {
	secs := d.find(heading)
	if len(secs) != 1 {
		return false
	}
	t := strings.TrimSpace(secs[0].text())
	return t == "None" || t == "None."
}

// ---- size -------------------------------------------------------------------

// sizeHolds reports whether the size rule holds the plan. The trivial set needs
// a well-formed estimate (S, M or L); the full set needs S or M and also holds on
// a real or repeated Split Recommendation and on an `exceeds` Size Check. A
// missing Split Recommendation is not a hold (planner.md: omit it or write None).
// A `### Size Acceptance` section is never read: it never promotes a plan.
func (d document) sizeHolds(full bool) bool {
	letter, ok := d.sizeEstimate()
	if !ok || (full && letter == 'L') {
		return true
	}
	if !full {
		return false
	}
	if secs := d.find(headingSplit); len(secs) > 1 || (len(secs) == 1 && !d.noneSection(headingSplit)) {
		return true
	}
	for _, s := range d.find(headingSizeCheck) {
		if strings.Contains(collapse(s.text()), "exceeds") {
			return true
		}
	}
	return false
}

// sizeEstimate parses the single `### Size Estimate: <S|M|L>` heading (trailing
// whitespace allowed) or the legacy bare heading whose next line starts with the
// letter followed by the end of the line, ` — ` or ` - `.
func (d document) sizeEstimate() (byte, bool) {
	var est []section
	for _, s := range d.sections {
		if rest, ok := strings.CutPrefix(s.heading, sizeEstimatePrefix); ok && (rest == "" || rest[0] == ':') {
			est = append(est, s)
		}
	}
	if len(est) != 1 {
		return 0, false
	}
	rest := strings.TrimPrefix(est[0].heading, sizeEstimatePrefix)
	if rest != "" {
		if len(rest) != 3 || rest[:2] != ": " {
			return 0, false
		}
		return rest[2], isSizeLetter(rest[2])
	}
	if len(est[0].body) == 0 {
		return 0, false
	}
	next := strings.TrimRight(est[0].body[0].text, " \t\r")
	if next == "" || !isSizeLetter(next[0]) {
		return 0, false
	}
	tail := next[1:]
	if tail != "" && !strings.HasPrefix(tail, " — ") && !strings.HasPrefix(tail, " - ") {
		return 0, false
	}
	return next[0], true
}

func isSizeLetter(c byte) bool { return c == 'S' || c == 'M' || c == 'L' }

// ---- destructive signals ----------------------------------------------------

// checkDestructive scans the four headings of HoldDestructiveHeadings, in that
// order, one match per heading: a missing, repeated or fence-unbounded heading
// is a pseudo-pattern that wins over any text pattern. Fenced content inside a
// scanned section is scanned too. waiveMissing drops the missing-heading match
// only.
func (f *findings) checkDestructive(d document, waiveMissing bool) {
	for _, h := range HoldDestructiveHeadings {
		secs := d.find(h)
		pattern := ""
		switch {
		case len(secs) == 0 && waiveMissing:
		case len(secs) == 0:
			pattern = patternMissingHeading
		case len(secs) > 1:
			pattern = patternDuplicateHeading
		case secs[0].openFence:
			pattern = patternUnclosedFence
		default:
			text := collapse(secs[0].text())
			for _, p := range destructivePatterns {
				if strings.Contains(text, strings.ToLower(p)) {
					pattern = p
					break
				}
			}
		}
		if pattern != "" {
			f.destructive = append(f.destructive, HoldMatch{Pattern: pattern, Location: h})
		}
	}
}

// ---- sensitive paths --------------------------------------------------------

// checkPaths matches every path named under `### Files to Modify` and then
// `### Files to Create` (every occurrence of a repeated heading, deduplicated by
// exact path, in first-appearance order) against the built-in literals and the
// policy. A named path the evaluator cannot read is never skipped: it holds
// `inconclusive` with no location.
func (f *findings) checkPaths(d document, pol SensitivePolicy) {
	paths, unreadable := namedPaths(d)
	// Any other Files-looking heading could name paths the evaluator never
	// reads, so it is unreadable rather than ignored.
	if unreadable || d.filesLookalike {
		f.inconclusive = true
	}
	for _, p := range paths {
		if m, ok := matchPath(p, pol); ok {
			f.sensitive = append(f.sensitive, m)
		}
	}
}

// namedPaths reads the named paths with this rule. A list item (`-`, `*`, `+`,
// `1.` or `1)` marker followed by a space or a tab, stripped with any surrounding
// space) names its leading token: the first code span when the item starts with a
// backtick, else its first whitespace-separated word. That token must be a
// canonical path or the section is unreadable, so a route such as
// `app/(auth)/page.tsx`, a glob, `Makefile` or prose is never skipped. An item
// that is only `None` or `None.` names nothing, and so does an empty section or a
// line of prose with no `/`: none of those is a hold.
//
// Every other text is read for path claims: the whole item (its leading token
// again included) and every non-blank, unfenced line that is not an item (a bare
// path, a table row, a blockquote, a wrapped continuation). A code span that holds
// a `/` is a path when canonical and unreadable otherwise, spaces included. Each
// whitespace-separated word has `,;:()|` and backticks trimmed from its start and
// the same plus `.` from its end (a sentence's full stop must not hide `*.pem`). A
// word with a `/` is a path claim: canonical is a path, anything else is
// unreadable. A word without a `/` is a path only when it looks like a file name
// (looksLikeFile: `.env`, `server.pem`, `auth.go`) and is prose otherwise, so
// "design a role for the signature" and `e.g.` are not holds (only a list item's
// leading token must be a path). A secret-shaped path is unreadable. A fenced
// block is unreadable: paths belong in a list. A path that starts with `-`, `+` or
// `_`, or ends with one of them or `.`, is never canonical: a marker without a
// space or underscore emphasis would otherwise hide the real path.
func namedPaths(d document) (paths []string, unreadable bool) {
	seen := map[string]bool{}
	take := func(p string) {
		switch {
		case secretShaped(p):
			unreadable = true
		case !seen[p]:
			seen[p] = true
			paths = append(paths, p)
		}
	}
	claims := func(text string) {
		for _, sp := range codeSpans(text) {
			switch {
			case canonicalPath(sp):
				take(sp)
			case strings.Contains(sp, "/"):
				unreadable = true
			}
		}
		for _, w := range strings.Fields(text) {
			w = strings.TrimRight(strings.TrimLeft(w, ",;:()|`"), ",;:()|`.")
			switch {
			case strings.Contains(w, "/") && !canonicalPath(w):
				unreadable = true
			case strings.Contains(w, "/"):
				take(w)
			default:
				for _, p := range wordParts(w) {
					switch {
					case strings.ContainsAny(p, "*?{") && strings.Contains(p, "."):
						unreadable = true
					case looksLikeFile(p):
						take(p)
					}
				}
			}
		}
	}
	for _, h := range []string{headingFilesModify, headingFilesCreate} {
		for _, s := range d.find(h) {
			for _, l := range s.body {
				t := strings.TrimSpace(l.text)
				switch item, isItem := listItem(t); {
				case l.fenced:
					unreadable = true
				case !isItem:
					claims(t)
				case item == "None" || item == "None.":
				default:
					token := item
					if strings.HasPrefix(item, "`") {
						if spans := codeSpans(item); len(spans) > 0 {
							token = spans[0]
						}
					} else {
						if i := strings.IndexAny(item, " \t"); i >= 0 {
							token = item[:i]
						}
						token = strings.TrimRight(token, ",;:.")
					}
					if canonicalPath(token) {
						take(token)
					} else {
						unreadable = true
					}
					claims(item)
				}
			}
		}
	}
	return paths, unreadable
}

// listItem strips a list marker, followed by a space or a tab, from a trimmed
// line.
func listItem(t string) (string, bool) {
	isGap := func(c byte) bool { return c == ' ' || c == '\t' }
	if len(t) > 2 && strings.ContainsRune("-*+", rune(t[0])) && isGap(t[1]) {
		return strings.TrimSpace(t[2:]), true
	}
	i := 0
	for i < len(t) && t[i] >= '0' && t[i] <= '9' {
		i++
	}
	if i > 0 && i+1 < len(t) && (t[i] == '.' || t[i] == ')') && isGap(t[i+1]) {
		return strings.TrimSpace(t[i+2:]), true
	}
	return "", false
}

// codeSpans returns the trimmed contents of the code spans of s: a run of k
// backticks, then the next run of k. An unterminated opener yields nothing.
func codeSpans(s string) []string {
	var spans []string
	for i := 0; i < len(s); {
		if s[i] != '`' {
			i++
			continue
		}
		j := i
		for j < len(s) && s[j] == '`' {
			j++
		}
		fence := s[i:j]
		end := strings.Index(s[j:], fence)
		if end < 0 {
			break
		}
		spans = append(spans, strings.TrimSpace(s[j:j+end]))
		i = j + end + len(fence)
	}
	return spans
}

// canonicalPath reports whether p is a repo-relative path the matcher can judge
// as written: only [A-Za-z0-9._@+/-], at least one `/` or `.`, no leading `/` or
// `./`, and no empty, `.` or `..` segment (one trailing `/` for a directory is
// allowed), and no leading `-`, `+` or `_` and no trailing `-`, `+`, `_` or `.`
// (a list marker without a space, underscore emphasis or a sentence's full stop
// that would defeat a `*.pem` match). Anything else, a glob or a bracket or a
// parenthesis included, cannot be compared to the floor prefixes or the patterns
// without normalising it, so the caller holds instead of guessing.
func canonicalPath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || !strings.ContainsAny(p, "/.") ||
		strings.ContainsRune("-+_", rune(p[0])) || strings.ContainsRune("-+_.", rune(p[len(p)-1])) {
		return false
	}
	for i := 0; i < len(p); i++ {
		c := p[i]
		if !isAlnum(c) && !strings.ContainsRune("._@+/-", rune(c)) {
			return false
		}
	}
	for seg := range strings.SplitSeq(strings.TrimSuffix(p, "/"), "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// wordParts unwraps a word without a `/` into the file names it may hold:
// zero-width and other format characters (unicode.Cf) are dropped everywhere, the
// brackets, parentheses, angle brackets, quotes and pipes of markdown links and
// quoting split the word, and each part loses `*_!?{},;:` and backticks from both
// edges and `.` from its end, so `**.env**`, `*server.pem*`, `.env.*`, `'x.pem'`
// and `[.env](.env)` all reduce to the name they wrap. A `*`, `?` or `{` left
// inside a part is the caller's to hold on.
func wordParts(w string) []string {
	w = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, w)
	parts := strings.FieldsFunc(w, func(r rune) bool { return strings.ContainsRune(`[]()<>"'|`, r) })
	for i, p := range parts {
		parts[i] = strings.TrimRight(strings.TrimLeft(p, "*_!?{},;:`"), "*_!?{},;:`.")
	}
	return parts
}

// looksLikeFile reports whether a word without a `/` reads as a file name worth
// matching against the sensitive patterns: canonical, and either a dotfile
// (`.env`, `.env.production`) or a stem with a letter followed by a 1 to 16
// character alphanumeric extension (`server.pem`, `auth.go`,
// `credentials.properties`). Words that fail this stay prose, so a sentence such
// as "design a role for the signature" is never held by `*role*` or `*sign*`.
func looksLikeFile(w string) bool {
	if !canonicalPath(w) || strings.Contains(w, "/") {
		return false
	}
	if w[0] == '.' {
		return true
	}
	i := strings.LastIndex(w, ".") // canonical without a `/` always holds a `.`
	stem, ext := w[:i], w[i+1:]
	if ext == "" || len(ext) > 16 || !strings.ContainsFunc(stem, func(r rune) bool { return r|0x20 >= 'a' && r|0x20 <= 'z' }) {
		return false
	}
	for i := 0; i < len(ext); i++ {
		if !isAlnum(ext[i]) {
			return false
		}
	}
	return true
}

// filesLookalike reports whether a line reads as a heading about files without
// being one of the two accepted headings: up to three leading spaces, one or
// more `#`, a space or a tab, then text that starts with "file" once whitespace
// is collapsed and case is folded (`File to Modify`, `Files`, `Filesystem`). A
// heading that only mentions files later (`New Files`, `Notes on files`) is not
// caught, because `*files*` anywhere would hold ordinary headings. Only the exact `### Files to Modify` and
// `### Files to Create` lines (trailing space, tab and CR tolerated) are not
// lookalikes. It never decides where a section starts; that stays Phase 1's rule.
func filesLookalike(raw string) bool {
	t := strings.TrimLeft(raw, " ")
	if len(raw)-len(t) > 3 {
		return false
	}
	rest := strings.TrimLeft(t, "#")
	if len(t)-len(rest) < 1 || rest == "" || (rest[0] != ' ' && rest[0] != '\t') {
		return false
	}
	if !strings.HasPrefix(collapse(rest), "file") {
		return false
	}
	exact := strings.TrimRight(raw, " \t\r")
	return exact != headingFilesModify && exact != headingFilesCreate
}

func isAlnum(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// secretShaped reports whether a path holds a run of secretRun or more letters
// and digits that mixes both: it looks like a credential and is never recorded.
func secretShaped(p string) bool {
	run, letters, digits := 0, false, false
	for i := 0; i <= len(p); i++ {
		if i < len(p) && isAlnum(p[i]) {
			run++
			if p[i] >= '0' && p[i] <= '9' {
				digits = true
			} else {
				letters = true
			}
			continue
		}
		if run >= secretRun && letters && digits {
			return true
		}
		run, letters, digits = 0, false, false
	}
	return false
}

// matchPath matches one path against the built-in literals and the policy with
// SKILL.md's `### Sensitive-path backstop` semantics: lowercased whole-path
// matching where `*` spans `/` and nothing else is special. A path matching an
// exemption glob and no floor pattern skips the built-in literals only; the
// floor (a `.github/` or `.cenci/` prefix or the bare name, `*.pem`, `*.key`, `*.env*`) is never
// exempt. The match records the first built-in literal in list order, else the
// literal HoldConfigPattern, with the path as its location.
func matchPath(path string, pol SensitivePolicy) (HoldMatch, bool) {
	lp := strings.ToLower(path)
	floor := lp == ".github" || lp == ".cenci" || strings.HasPrefix(lp, ".github/") || strings.HasPrefix(lp, ".cenci/") ||
		globMatch("*.pem", lp) || globMatch("*.key", lp) || globMatch("*.env*", lp)
	if floor || !anyGlob(pol.Exemptions, lp) {
		for _, lit := range HoldSensitivePathLiterals {
			if globMatch(lit, lp) {
				return HoldMatch{Pattern: lit, Location: path}, true
			}
		}
	}
	if anyGlob(pol.Globs, lp) {
		return HoldMatch{Pattern: HoldConfigPattern, Location: path}, true
	}
	return HoldMatch{}, false
}

func anyGlob(globs []string, lowerPath string) bool {
	for _, g := range globs {
		if globMatch(g, lowerPath) {
			return true
		}
	}
	return false
}

// globMatch reports whether pattern matches all of s, case-insensitively (s is
// already lowercase): `*` matches any run of characters including `/`, every
// other character is literal.
func globMatch(pattern, s string) bool {
	pattern = strings.ToLower(pattern)
	p, i, star, mark := 0, 0, -1, 0
	for i < len(s) {
		switch {
		case p < len(pattern) && pattern[p] == '*':
			star, mark = p, i
			p++
		case p < len(pattern) && pattern[p] == s[i]:
			p++
			i++
		case star >= 0:
			mark++
			p, i = star+1, mark
		default:
			return false
		}
	}
	for p < len(pattern) && pattern[p] == '*' {
		p++
	}
	return p == len(pattern)
}
