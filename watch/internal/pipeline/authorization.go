package pipeline

// The plan-authorization record (#1464): a SHA-256-bound `authorization` field
// in .cenci/pipeline/<id>.json that says who released a saved plan for
// execution, and for which exact bytes.
//
//   - `cenci pipeline plan <id> --authorization <kind>` writes it (persist
//     rules, applyPersistRule); an autonomous kind is recorded only when the
//     hashed plan bytes are eligible (eligibility.go), else `held` (#1846);
//   - `cenci pipeline plan <id> --approve` checks it at the execution boundary
//     (approve rules, applyApproveGate); unattended over an autonomous record it
//     also re-runs the sensitive-path and destructive-signal checks, and a
//     failure saves a `held` record although the call is refused (#2056);
//   - an unattended `pipeline execute` and `pipeline worktree` refuse a held or
//     unreadable record, with no hash check and no re-check (blockedRecord);
//   - `cenci dispatch approve <id>` releases a held plan (ApproveHeldPlan);
//   - internal/dispatch reads it at admission through ParseAuthorization and
//     PlanFingerprint.
//
// A plan is `held` until a human releases it: a `human` record is written only
// by ApproveHeldPlan (source `cli`) or by an attended `plan --approve` (source
// `attended-launch`). No username or hostname is ever stored. A held record may
// carry a `reason` (#1695), why it was held: a closed list of condition codes
// with capped, allowlisted matches, valid on `held` only (HoldReason).
//
// The parser is default-deny: anything that is not a well-formed record of a
// known kind is `unreadable`, never absent and never a kind. The state file
// lives in the agent-writable repo, so the field is kept as raw bytes
// (State.Authorization) and round-trips through every other state writer
// untouched even when this binary cannot parse it.
//
// Unattended() decides which rule set applies: CENCI_ATTENDED=0 AND the
// launcher's origin marker not saying host-config. The sandbox launcher sets
// CENCI_ATTENDED=0 for every sandbox launch while the host's planning.attended
// is off, human `cenci open` sessions included, so the value alone cannot tell
// a dispatcher-pinned session from a human one. The launcher therefore also
// forwards AttendedOriginEnv: host-config when it read the flag from the host
// config, pinned when CENCI_ATTENDED was set in its own environment (the
// dispatcher's pin), and config-unreadable when the host config could not be
// read. Only host-config makes CENCI_ATTENDED=0 a human session; any other
// value (pinned, config-unreadable) or none fails closed as unattended.
//
// Enforcement limit (documented in watch/docs/dispatch-reconcile.md): the
// record closes the bypass by dispatcher launch and by launch argument. It does
// not defend against a session that deliberately rewrites the state file or
// sets the marker itself.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/planfile"
)

// The environment contract of the unattended predicate. The launcher
// (internal/sandbox/launcher) mirrors AttendedOriginEnv and
// AttendedOriginHostConfig; keep the three in sync.
const (
	// AttendedEnv is the planning-posture variable: "0" pins a session
	// unattended, anything else (or unset) is a human at the keyboard.
	AttendedEnv = "CENCI_ATTENDED"
	// AttendedOriginEnv records where a forwarded AttendedEnv value came from.
	AttendedOriginEnv = "CENCI_ATTENDED_ORIGIN"
	// AttendedOriginHostConfig is the one origin value that exempts
	// CENCI_ATTENDED=0 from counting as unattended: the launcher resolved the
	// flag from the host's planning.attended config (a human `cenci open` or
	// `cenci run` session). Any other value (pinned, config-unreadable), or
	// none, counts as unattended.
	AttendedOriginHostConfig = "host-config"
)

// AuthorizationKind is the closed set of record kinds.
type AuthorizationKind string

const (
	// AuthorizationHeld: saved for human review; releases only through
	// `cenci dispatch approve` or an attended `plan --approve`.
	AuthorizationHeld AuthorizationKind = "held"
	// AuthorizationLean, Trivial, LeanResumed and LeanDecided are the
	// autonomous approval paths of flow's Phase 1.
	AuthorizationLean        AuthorizationKind = "lean"
	AuthorizationTrivial     AuthorizationKind = "trivial"
	AuthorizationLeanResumed AuthorizationKind = "lean-resumed"
	AuthorizationLeanDecided AuthorizationKind = "lean-decided"
	// AuthorizationHuman: a human approved these exact plan bytes. It is never
	// accepted from `plan --authorization`.
	AuthorizationHuman AuthorizationKind = "human"
)

// The `source` of a human record: which release channel wrote it.
const (
	AuthorizationSourceCLI            = "cli"
	AuthorizationSourceAttendedLaunch = "attended-launch"
)

// Authorization is the record persisted in State.Authorization.
type Authorization struct {
	Kind       AuthorizationKind `json:"kind"`
	PlanSHA256 string            `json:"planSha256"`
	RecordedAt time.Time         `json:"recordedAt"`
	// Source is set on human records only.
	Source string `json:"source,omitempty"`
	// Reason says why a plan was held (#1695). It is valid on a held record only
	// and optional there: a held record without it reads "reason unrecorded".
	Reason HoldReason `json:"reason,omitempty"`
}

// HoldCode is the closed set of conditions that can hold a plan for human
// review.
type HoldCode string

const (
	// HoldSensitivePath and HoldDestructiveSignal are the two pattern
	// conditions: they alone carry matches.
	HoldSensitivePath     HoldCode = "sensitive-path"
	HoldDestructiveSignal HoldCode = "destructive-signal"
	HoldOpenQuestion      HoldCode = "open-question"
	HoldSize              HoldCode = "size"
	HoldAttended          HoldCode = "attended"
	HoldInteractive       HoldCode = "interactive"
	HoldEscalated         HoldCode = "escalated"
	HoldInconclusive      HoldCode = "inconclusive"
)

// HoldMatch is one pattern match of a pattern condition: the built-in pattern
// literal (or the literal security.sensitivePaths) and where it matched.
type HoldMatch struct {
	Pattern  string `json:"pattern"`
	Location string `json:"location"`
}

// HoldCondition is one failed condition of a held plan. Omitted counts the
// matches dropped past the cap; it is set only when exactly the cap is stored.
type HoldCondition struct {
	Code    HoldCode    `json:"code"`
	Matches []HoldMatch `json:"matches,omitempty"`
	Omitted int         `json:"omitted,omitempty"`
}

// HoldReason is the ordered list of failed conditions recorded on a held
// record.
type HoldReason []HoldCondition

// The reason's write- and read-side limits (#1695). The state file is
// agent-writable and its reason text reaches a terminal (the dispatch log and
// `cenci dispatch approve`), so every stored string is a short plain token.
const (
	// maxHoldMatches caps the matches stored per condition; the rest are counted
	// in Omitted.
	maxHoldMatches = 20
	// maxHoldOmitted is the sanity bound on Omitted: far above any plan's path
	// count, far below an overflow.
	maxHoldOmitted = 100000
	// maxHoldLocationBytes bounds a match location.
	maxHoldLocationBytes = 256
	// holdSummaryMatches is how many matches the dispatch skip line shows.
	holdSummaryMatches = 3
	// holdUnrecorded is what a held record without a reason reads as.
	holdUnrecorded = "reason unrecorded"
	// HoldConfigPattern is the one pattern recorded for a match that came from
	// the project's `security.sensitivePaths`: the key name, never its globs.
	HoldConfigPattern = "security.sensitivePaths"
)

// holdCodes is the closed code set, in documentation order.
var holdCodes = []HoldCode{
	HoldSensitivePath, HoldDestructiveSignal, HoldOpenQuestion, HoldSize,
	HoldAttended, HoldInteractive, HoldEscalated, HoldInconclusive,
}

// holdPatternRe is the character set of a recorded pattern.
var holdPatternRe = regexp.MustCompile(`^[A-Za-z0-9 _.*/-]{1,64}$`)

// HoldSensitivePathLiterals are the built-in sensitive-path patterns of
// flow/skills/implement/SKILL.md `### Sensitive-path backstop (deterministic)`,
// one per line, in that list's order. A sensitive-path match is stored only with
// one of these or HoldConfigPattern, so a `security.sensitivePaths` glob is never
// stored. validateHoldMatch uses this table to check what is stored, and
// eligibility.go (EvaluateEligibility) matches each path a plan names against it
// in this order, recording the first literal that matches. The flow contract test
// resume-approval-backstops-contract.test.sh pins it to the skill list.
var HoldSensitivePathLiterals = []string{
	"*auth*",
	"*login*",
	"*logout*",
	"*session*",
	"*password*",
	"*passwd*",
	"*credential*",
	"*secret*",
	"*secrets*",
	"*token*",
	"*jwt*",
	"*apikey*",
	"*api_key*",
	"*.pem",
	"*.key",
	"*.env*",
	"*oauth*",
	"*sso*",
	"*saml*",
	"*openid*",
	"*permission*",
	"*acl*",
	"*rbac*",
	"*role*",
	"*crypto*",
	"*encrypt*",
	"*decrypt*",
	"*sign*",
	"*hash*",
	"*payment*",
	"*billing*",
	"*invoice*",
	"*checkout*",
	"*stripe*",
	"*migrat*",
	"*schema*",
}

// HoldDestructiveHeadings are the four plan headings the destructive-signal
// backstop scans (flow/skills/implement/phases/phase-1-plan.md `## Lean
// Approval Path`); a destructive-signal match's location is one of them.
var HoldDestructiveHeadings = []string{
	"### Files to Modify",
	"### Files to Create",
	"### Implementation Order",
	"### Risks",
}

// takesMatches reports whether c is one of the two pattern conditions.
func (c HoldCode) takesMatches() bool {
	return c == HoldSensitivePath || c == HoldDestructiveSignal
}

func isHoldCode(c HoldCode) bool {
	return slices.Contains(holdCodes, c)
}

// validHoldLocation reports whether s is a plain printable location of 1 to 256
// bytes: valid UTF-8 with no C0, DEL or C1 control character (and, as
// unicode.IsPrint also excludes them, no bidi or format character).
func validHoldLocation(s string) bool {
	if len(s) == 0 || len(s) > maxHoldLocationBytes || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// validateHoldMatch checks one match of a condition coded code against the
// write-time rules. Errors never carry the rejected value.
func validateHoldMatch(code HoldCode, m HoldMatch) error {
	if !holdPatternRe.MatchString(m.Pattern) {
		return errors.New("a match pattern is not 1 to 64 characters of A-Za-z0-9 space _ . * / -")
	}
	if !validHoldLocation(m.Location) {
		return errors.New("a match location is empty, longer than 256 bytes, not valid UTF-8 or holds a control character")
	}
	switch code {
	case HoldSensitivePath:
		if m.Pattern != HoldConfigPattern && !slices.Contains(HoldSensitivePathLiterals, m.Pattern) {
			return errors.New("a sensitive-path pattern is neither a built-in pattern literal nor " + HoldConfigPattern)
		}
	case HoldDestructiveSignal:
		if !slices.Contains(HoldDestructiveHeadings, m.Location) {
			return errors.New("a destructive-signal location is not one of the four scanned headings")
		}
	}
	return nil
}

// Validate reports whether r is a well-formed reason: 1 to 8 conditions of
// distinct known codes; matches only on the two pattern codes, at most 20 each,
// each passing the write-time rules; Omitted only beside exactly 20 stored
// matches. Its errors never carry stored text.
func (r HoldReason) Validate() error {
	if len(r) == 0 || len(r) > len(holdCodes) {
		return errors.New("a hold reason holds 1 to 8 conditions")
	}
	seen := make(map[HoldCode]bool, len(r))
	for _, c := range r {
		switch {
		case !isHoldCode(c.Code):
			return errors.New("a hold condition has an unknown code")
		case seen[c.Code]:
			return errors.New("a hold condition code is repeated")
		case len(c.Matches) > 0 && !c.Code.takesMatches():
			return errors.New("matches are allowed on sensitive-path and destructive-signal only")
		case len(c.Matches) > maxHoldMatches:
			return errors.New("a hold condition stores more than 20 matches")
		case c.Omitted < 0 || c.Omitted > maxHoldOmitted:
			return errors.New("a hold condition's omitted count is out of range")
		case c.Omitted > 0 && len(c.Matches) != maxHoldMatches:
			return errors.New("omitted is allowed only beside exactly 20 stored matches")
		}
		seen[c.Code] = true
		for _, m := range c.Matches {
			if err := validateHoldMatch(c.Code, m); err != nil {
				return err
			}
		}
	}
	return nil
}

// holdUsage is a refused hold flag: it wraps ErrAuthorizationUsage and names the
// rule, never the rejected value.
func holdUsage(msg string) error {
	return fmt.Errorf("%s: %w", msg, ErrAuthorizationUsage)
}

// BuildHoldReason builds the validated reason for the repeatable --hold-reason
// codes and --hold-match `<code>:<pattern>=<location>` values: one condition per
// distinct code in first-given order (a repeated code is kept once), each match
// split at the first `:` and then the first `=`, the first 20 per condition
// stored and the rest counted in Omitted. No flags is no reason (nil, nil). A
// refusal wraps ErrAuthorizationUsage and never echoes the rejected value.
func BuildHoldReason(codes, matches []string) (HoldReason, error) {
	if len(codes) == 0 && len(matches) == 0 {
		return nil, nil
	}
	var r HoldReason
	index := make(map[HoldCode]int, len(codes))
	for _, raw := range codes {
		c := HoldCode(raw)
		if !isHoldCode(c) {
			return nil, holdUsage("--hold-reason is not one of sensitive-path, destructive-signal, open-question, size, attended, interactive, escalated, inconclusive")
		}
		if _, dup := index[c]; dup {
			continue
		}
		index[c] = len(r)
		r = append(r, HoldCondition{Code: c})
	}
	for _, raw := range matches {
		codeText, rest, ok := strings.Cut(raw, ":")
		if !ok {
			return nil, holdUsage("--hold-match is not <code>:<pattern>=<location>")
		}
		pattern, location, ok := strings.Cut(rest, "=")
		if !ok {
			return nil, holdUsage("--hold-match is not <code>:<pattern>=<location>")
		}
		code := HoldCode(codeText)
		i, ok := index[code]
		switch {
		case !isHoldCode(code):
			return nil, holdUsage("--hold-match names an unknown code")
		case !ok:
			return nil, holdUsage("--hold-match names a code that --hold-reason does not")
		case !code.takesMatches():
			return nil, holdUsage("--hold-match applies to sensitive-path and destructive-signal only")
		}
		m := HoldMatch{Pattern: pattern, Location: location}
		if err := validateHoldMatch(code, m); err != nil {
			return nil, holdUsage("--hold-match: " + err.Error())
		}
		if cond := &r[i]; len(cond.Matches) < maxHoldMatches {
			cond.Matches = append(cond.Matches, m)
		} else {
			cond.Omitted++
		}
	}
	if err := r.Validate(); err != nil {
		return nil, holdUsage("invalid hold reason: " + err.Error())
	}
	return r, nil
}

// holdMatchText renders one match as `<location> [<pattern>]`.
func holdMatchText(m HoldMatch) string {
	return m.Location + " [" + m.Pattern + "]"
}

// HoldSummary renders r for the dispatch skip line: the condition codes in
// stored order, then at most three matches in total, each as `<location>
// [<pattern>]`, then `+<n> more` for every other stored or omitted match. An
// empty reason reads "reason unrecorded". r must have passed Validate.
func HoldSummary(r HoldReason) string {
	if len(r) == 0 {
		return holdUnrecorded
	}
	codes := make([]string, 0, len(r))
	var shown []string
	total := 0
	for _, c := range r {
		codes = append(codes, string(c.Code))
		total += len(c.Matches) + c.Omitted
		for _, m := range c.Matches {
			if len(shown) < holdSummaryMatches {
				shown = append(shown, holdMatchText(m))
			}
		}
	}
	s := strings.Join(codes, ", ")
	if len(shown) > 0 {
		s += ": " + strings.Join(shown, ", ")
	}
	if more := total - len(shown); more > 0 {
		s += fmt.Sprintf(", +%d more", more)
	}
	return s
}

// HoldFull renders r in full for `cenci dispatch approve`: every condition,
// separated by `; `, each code followed by its stored matches and `+<n>
// omitted`. An empty reason reads "reason unrecorded". r must have passed
// Validate.
func HoldFull(r HoldReason) string {
	if len(r) == 0 {
		return holdUnrecorded
	}
	parts := make([]string, 0, len(r))
	for _, c := range r {
		items := make([]string, 0, len(c.Matches)+1)
		for _, m := range c.Matches {
			items = append(items, holdMatchText(m))
		}
		if c.Omitted > 0 {
			items = append(items, fmt.Sprintf("+%d omitted", c.Omitted))
		}
		s := string(c.Code)
		if len(items) > 0 {
			s += " (" + strings.Join(items, ", ") + ")"
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, "; ")
}

// CheckAuthorizationOpts is the CLI's pre-engine form of checkAuthorizationOpts:
// the same refusals, so a bad `--authorization`/`--hold-*` request exits 2
// before the engine and is refused identically inside it.
func CheckAuthorizationOpts(o Opts) error { return checkAuthorizationOpts(o) }

// AuthorizationClass is ParseAuthorization's closed verdict.
type AuthorizationClass string

const (
	// AuthorizationAbsent: the state carries no authorization field.
	AuthorizationAbsent AuthorizationClass = "absent"
	// AuthorizationRecorded: a well-formed record of a known kind.
	AuthorizationRecorded AuthorizationClass = "recorded"
	// AuthorizationUnreadable: anything else.
	AuthorizationUnreadable AuthorizationClass = "unreadable"
)

// Sentinel errors, detectable via errors.Is (rule #412). No CENCI-* error code
// is registered for them (watch/docs/error-handling.md).
var (
	// ErrAuthorizationHeld: the plan is held for human review.
	ErrAuthorizationHeld = errors.New("awaiting human plan review")
	// ErrAuthorizationChanged: the plan's bytes differ from the ones approved.
	ErrAuthorizationChanged = errors.New("plan changed since approval")
	// ErrAuthorizationUnrecorded: no authorization record exists for a plan
	// that has not yet been approved for execution.
	ErrAuthorizationUnrecorded = errors.New("plan authorization unrecorded (legacy plan; run cenci dispatch approve)")
	// ErrAuthorizationUnreadable: the record cannot be classified.
	ErrAuthorizationUnreadable = errors.New("plan authorization unreadable")
	// ErrAuthorizationUsage: `--authorization` was given an unusable value or
	// combination (human, an unknown kind, with --approve, off the plan stage),
	// or a `--hold-reason`/`--hold-match` flag was misused or invalid (#1695).
	ErrAuthorizationUsage = errors.New("invalid plan authorization request")
	// ErrAttendedRequired: approval needs an attended session.
	ErrAttendedRequired = errors.New("approval requires an attended session")
	// ErrPlanAwaitingInput: the plan is an awaiting-input draft, not a plan.
	ErrPlanAwaitingInput = errors.New("plan is an awaiting-input draft")
)

var planSHA256Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// rawKindPattern gates what ApproveHeldPlan echoes of a replaced record's
// kind: the record is agent-writable, so only a short plain token is ever
// printed.
var rawKindPattern = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)

// Unattended reports whether this process is an unattended session:
// CENCI_ATTENDED is exactly "0" and the origin marker does not say the value
// came from the host config. Default-deny: only an explicit host-config marker
// makes CENCI_ATTENDED=0 a human session.
func Unattended() bool {
	return os.Getenv(AttendedEnv) == "0" && os.Getenv(AttendedOriginEnv) != AttendedOriginHostConfig
}

// PlanFingerprint is the lowercase hex SHA-256 of a plan file's exact bytes.
// Dispatch and pipeline both hash planfile.Entry.Content through it, so the
// two always agree.
func PlanFingerprint(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// IsPlanFingerprint reports whether s is a lowercase hex SHA-256, the only
// form PlanFingerprint produces.
func IsPlanFingerprint(s string) bool {
	return planSHA256Pattern.MatchString(s)
}

// IsPersistAuthorizationKind reports whether kind is accepted by
// `plan --authorization`: every kind except human.
func IsPersistAuthorizationKind(kind string) bool {
	switch AuthorizationKind(kind) {
	case AuthorizationHeld, AuthorizationLean, AuthorizationTrivial, AuthorizationLeanResumed, AuthorizationLeanDecided:
		return true
	default:
		return false
	}
}

// ParseAuthorization classifies the raw State.Authorization bytes. Absent means
// no field at all; a well-formed record of a known kind is recorded; everything
// else (undecodable, an unknown kind, a malformed planSha256, a human record
// without a known source, a source on a non-human record, a reason on any kind
// but held, or a reason that is present but null, empty or fails
// HoldReason.Validate) is unreadable. A held record with no reason field is
// recorded: it is a hold written before #1695.
func ParseAuthorization(raw json.RawMessage) (Authorization, AuthorizationClass) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return Authorization{}, AuthorizationAbsent
	}
	var a Authorization
	if err := json.Unmarshal(raw, &a); err != nil {
		return Authorization{}, AuthorizationUnreadable
	}
	// A probe tells a missing reason from a null or empty one, which the typed
	// field cannot: present-but-empty is a malformed reason, not a legacy hold.
	var probe struct {
		Reason json.RawMessage `json:"reason"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return Authorization{}, AuthorizationUnreadable
	}
	reasonPresent := len(probe.Reason) > 0
	if !IsPlanFingerprint(a.PlanSHA256) {
		return Authorization{}, AuthorizationUnreadable
	}
	switch a.Kind {
	case AuthorizationHeld:
		if a.Source != "" {
			return Authorization{}, AuthorizationUnreadable
		}
		if reasonPresent && a.Reason.Validate() != nil {
			return Authorization{}, AuthorizationUnreadable
		}
	case AuthorizationLean, AuthorizationTrivial, AuthorizationLeanResumed, AuthorizationLeanDecided:
		if a.Source != "" || reasonPresent {
			return Authorization{}, AuthorizationUnreadable
		}
	case AuthorizationHuman:
		if (a.Source != AuthorizationSourceCLI && a.Source != AuthorizationSourceAttendedLaunch) || reasonPresent {
			return Authorization{}, AuthorizationUnreadable
		}
	default:
		return Authorization{}, AuthorizationUnreadable
	}
	return a, AuthorizationRecorded
}

// rawAuthorizationKind is the best-effort kind of an unparseable record, for
// the one line that tells the human what was replaced. Anything that is not a
// short plain token reads "unreadable", so hostile record text never reaches
// the terminal.
func rawAuthorizationKind(raw json.RawMessage) string {
	var probe struct {
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil || !rawKindPattern.MatchString(probe.Kind) {
		return "unreadable"
	}
	return probe.Kind
}

// newRecord builds a record bound to hash, stamped now. reason is set on a held
// record only; the hash covers the plan bytes alone, never the reason.
func newRecord(kind AuthorizationKind, hash, source string, reason HoldReason) json.RawMessage {
	raw, err := json.Marshal(Authorization{Kind: kind, PlanSHA256: hash, RecordedAt: time.Now().UTC(), Source: source, Reason: reason})
	if err != nil {
		// Authorization holds only strings and a time.Time: Marshal cannot fail.
		panic("marshal authorization: " + err.Error())
	}
	return raw
}

// planLookupError is a plan-resolution failure whose message is shown to a
// human verbatim while still matching its sentinel through errors.Is.
type planLookupError struct {
	msg string
	err error
}

func (e *planLookupError) Error() string { return e.msg }
func (e *planLookupError) Unwrap() error { return e.err }

// selectPlan resolves the one healthy plan file for ticket id under repoRoot.
// Every other outcome is an error: an incomplete inventory, no plan, several
// plans (all named), or a broken claim.
func selectPlan(repoRoot string, id int) (*planfile.Entry, error) {
	inv := planfile.Read(repoRoot)
	if !inv.Complete() {
		return nil, fmt.Errorf("plan inventory for ticket %d: %s could not be fully read: %v: %w", id, inv.Dir, inv.Err, ErrPlanInventoryUnreadable)
	}
	sel := inv.Select(id)
	switch sel.Result {
	case planfile.SelectSingle:
		return sel.Entry, nil
	case planfile.SelectAbsent:
		return nil, &planLookupError{msg: fmt.Sprintf("no plan file for #%d", id), err: ErrPlanNotFound}
	case planfile.SelectAmbiguous:
		return nil, &planLookupError{msg: fmt.Sprintf("multiple plan files for #%d: %s", id, strings.Join(entryPaths(sel.Entries), ", ")), err: ErrMultiplePlans}
	case planfile.SelectBroken:
		if len(sel.Entries) == 0 {
			return nil, fmt.Errorf("plan inventory for ticket %d: broken selection with no claiming entries: %w", id, ErrPlanInventoryUnreadable)
		}
		e := sel.Entries[0]
		switch e.Health {
		case planfile.HealthIDMismatch:
			return nil, fmt.Errorf("plan file %s: %s: %w", e.Path, e.Reason, ErrPlanIdentityMismatch)
		case planfile.HealthMalformed:
			return nil, fmt.Errorf("plan file %s: missing or unterminated front matter: %w", e.Path, ErrPlanMalformed)
		default:
			return nil, fmt.Errorf("plan file %s: %s", e.Path, e.Reason)
		}
	default:
		return nil, fmt.Errorf("plan inventory for ticket %d: unrecognized selection result %q", id, sel.Result)
	}
}

// currentPlan resolves the one healthy plan file for ticket id, with the plan
// repo root resolved from repoRootOverride (empty: the git repo root).
func currentPlan(id, repoRootOverride string) (*planfile.Entry, error) {
	n, err := strconv.Atoi(id)
	if err != nil {
		return nil, fmt.Errorf("invalid ticket id %q: %w", id, err)
	}
	repoRoot, err := resolvePlanRepoRoot(repoRootOverride)
	if err != nil {
		return nil, err
	}
	return selectPlan(repoRoot, n)
}

// currentPlanHash resolves the plan for o's ticket and fingerprints its exact
// bytes. It returns the entry too, so a caller that evaluates the plan reads the
// very bytes that were hashed.
func currentPlanHash(o Opts) (*planfile.Entry, string, error) {
	entry, err := currentPlan(o.ID, o.RepoRoot)
	if err != nil {
		return nil, "", err
	}
	if o.NewPlanSHA256 != "" {
		fm, _, err := parseAndValidatePlan(entry.Path, entry.Content)
		if err != nil {
			return nil, "", err
		}
		if fm["status"] != "planned" {
			return nil, "", fmt.Errorf("first authorization requires a plan with status planned")
		}
	}
	return entry, PlanFingerprint(entry.Content), nil
}

// checkAuthorizationOpts rejects an unusable --authorization request before
// anything else: only the closed set of persist kinds, only on bare `plan`.
// The hold flags (#1695) come first, as they stand on their own: --hold-reason
// and --hold-match are valid only with `--authorization held` on bare `plan`,
// and their values must build a valid reason. No message echoes a flag value.
func checkAuthorizationOpts(o Opts) error {
	if o.NewPlanSHA256 != "" && (o.Authorization == "" || !IsPlanFingerprint(o.NewPlanSHA256)) {
		return fmt.Errorf("--new-plan-sha256 requires --authorization and a SHA-256: %w", ErrAuthorizationUsage)
	}
	if o.UseAuthorization != "" {
		validStage := (o.Stage == "plan" && o.Approve) || (o.Stage == "execute" && !o.Approve)
		if !validStage || !IsPlanFingerprint(o.UseAuthorization) || o.Authorization != "" {
			return fmt.Errorf("--use-authorization requires plan or execute and a SHA-256: %w", ErrAuthorizationUsage)
		}
	}
	if len(o.HoldReasons) > 0 || len(o.HoldMatches) > 0 {
		switch {
		case o.Stage != "plan":
			return holdUsage("--hold-reason and --hold-match apply to the plan stage only")
		case o.Approve:
			return holdUsage("--hold-reason and --hold-match cannot be combined with --approve")
		case o.Authorization != string(AuthorizationHeld):
			return holdUsage("--hold-reason and --hold-match apply to --authorization held only")
		}
		if _, err := BuildHoldReason(o.HoldReasons, o.HoldMatches); err != nil {
			return err
		}
	}
	switch {
	case o.Authorization == "":
		return nil
	case o.Stage != "plan":
		return fmt.Errorf("--authorization applies to the plan stage only, not %q: %w", o.Stage, ErrAuthorizationUsage)
	case o.Approve:
		return fmt.Errorf("--authorization cannot be combined with --approve: %w", ErrAuthorizationUsage)
	case !IsPersistAuthorizationKind(o.Authorization):
		return fmt.Errorf("--authorization %q is not one of held, lean, trivial, lean-resumed, lean-decided: %w", o.Authorization, ErrAuthorizationUsage)
	}
	return nil
}

// withRelease appends the way out of a refusal.
func withRelease(err error, id string) error {
	return fmt.Errorf("%w; run `cenci dispatch approve %s` from an attended session", err, id)
}

// authorizationOutcome is what applyAuthorization reports besides an error.
// decision is the effective kind of an autonomous request only, empty for every
// other call; reason is set when it is held. recheckHold comes with an error
// only: the `held` record a failed approve re-check computed, which the caller
// saves although the call is refused.
type authorizationOutcome struct {
	warnings    []string
	decision    AuthorizationKind
	reason      HoldReason
	recheckHold json.RawMessage
}

// applyAuthorization runs the rule set that applies to this call after its
// stage transition was accepted: the persist rules for bare `plan
// --authorization K`, the pinned check for plan or execute with --use-authorization,
// the approve gate for `plan --approve`, the held-or-unreadable refusal for an
// unattended `execute`, nothing for every other call. It may rewrite
// s.Authorization in memory (the caller saves) and returns the outcome to
// surface. A non-nil error means the call is refused and s is not to be saved;
// only the outcome's recheckHold may be, and the outcome may be nil.
func applyAuthorization(o Opts, s *State, noop bool) (*authorizationOutcome, error) {
	switch {
	case o.UseAuthorization != "":
		return &authorizationOutcome{}, verifyPlanHandoff(o, *s)
	case o.Stage == "execute" && Unattended():
		if blocked := blockedRecord(s.Authorization); blocked != nil {
			return nil, withRelease(fmt.Errorf("execute for #%s: %w", o.ID, blocked), o.ID)
		}
		return &authorizationOutcome{}, nil
	case o.Authorization != "":
		return applyPersistRule(o, s)
	case o.Stage == "plan" && o.Approve:
		return applyApproveGate(o, s, noop)
	default:
		return &authorizationOutcome{}, nil
	}
}

// blockedRecord is the refusal of a record that blocks use whatever the plan's
// bytes: ErrAuthorizationHeld or ErrAuthorizationUnreadable, else nil. An absent
// record (a legacy in-flight run) and any other one are not blocked here.
func blockedRecord(raw json.RawMessage) error {
	cur, class := ParseAuthorization(raw)
	switch {
	case class == AuthorizationUnreadable:
		return ErrAuthorizationUnreadable
	case class == AuthorizationRecorded && cur.Kind == AuthorizationHeld:
		return ErrAuthorizationHeld
	default:
		return nil
	}
}

// applyPersistRule implements bare `plan --authorization K`. It records even
// when the stage step was a no-op (a re-plan over an executed ticket still
// replaces the record). s.Stage is still the pre-transition stage.
//
//   - the --new-plan-sha256 guards run before any evaluation or policy read;
//   - held is written as passed, always overwriting;
//   - an autonomous K, unattended, over an unreadable record is refused (it
//     may be a held record this binary cannot parse — default-deny); attended,
//     it warns with the replaced raw kind and K is evaluated;
//   - an autonomous K over a record for the same plan bytes: a held one is
//     returned unchanged in either mode, a human one is kept with a warning and
//     one of kind K is a no-op;
//   - otherwise the hashed bytes are evaluated (evaluatePlan): the record is K
//     when eligible, else held with the computed reason.
func applyPersistRule(o Opts, s *State) (*authorizationOutcome, error) {
	out := &authorizationOutcome{}
	if o.NewPlanSHA256 != "" {
		// Once any writer has advanced or recorded a hold, a coordinator
		// must rediscover the plan, even if its own bytes still match.
		if _, class := ParseAuthorization(s.Authorization); class != AuthorizationAbsent || s.Stage != StagePrepared {
			return nil, fmt.Errorf("plan for #%s already has state or authorization, repeat discovery", o.ID)
		}
		if err := CheckDispatchReplanState(*s); err != nil {
			return nil, err
		}
	}
	entry, hash, err := currentPlanHash(o)
	if err != nil {
		return nil, fmt.Errorf("plan --authorization %s for #%s: %w", o.Authorization, o.ID, err)
	}
	if o.NewPlanSHA256 != "" && hash != o.NewPlanSHA256 {
		return nil, fmt.Errorf("plan changed before first authorization for #%s", o.ID)
	}
	kind := AuthorizationKind(o.Authorization)
	if kind == AuthorizationHeld {
		// Already validated by checkAuthorizationOpts; built again here so the
		// record carries the engine's own validated value.
		reason, err := BuildHoldReason(o.HoldReasons, o.HoldMatches)
		if err != nil {
			return nil, fmt.Errorf("plan --authorization held for #%s: %w", o.ID, err)
		}
		s.Authorization = newRecord(kind, hash, "", reason)
		return out, nil
	}

	cur, class := ParseAuthorization(s.Authorization)
	switch {
	case class == AuthorizationUnreadable:
		if Unattended() {
			return nil, withRelease(fmt.Errorf("plan --authorization %s for #%s: %w", kind, o.ID, ErrAuthorizationUnreadable), o.ID)
		}
		out.warnings = append(out.warnings, fmt.Sprintf("replaced an unreadable plan authorization record (kind %s) with --authorization %s", rawAuthorizationKind(s.Authorization), kind))
	case class == AuthorizationRecorded && cur.PlanSHA256 == hash:
		switch cur.Kind {
		case AuthorizationHeld:
			out.decision, out.reason = AuthorizationHeld, cur.Reason
			return out, nil
		case AuthorizationHuman:
			out.decision = AuthorizationHuman
			out.warnings = append(out.warnings, fmt.Sprintf("plan already approved by a human for these exact bytes; --authorization %s ignored", kind))
			return out, nil
		case kind:
			out.decision = kind
			return out, nil
		}
	}

	reason, err := evaluatePlan(o, s.Stage, kind, entry)
	if err != nil {
		return nil, fmt.Errorf("plan --authorization %s for #%s: %w", kind, o.ID, err)
	}
	out.decision = kind
	if len(reason) > 0 {
		out.decision, out.reason = AuthorizationHeld, reason
	}
	s.Authorization = newRecord(out.decision, hash, "", out.reason)
	return out, nil
}

// evaluatePlan judges entry's bytes for an autonomous kind from the
// pre-transition stage: nil when eligible, else why the plan is held.
//
// The plan's `status` must be `planned`, for every autonomous kind, also where
// the rule set ignores escalation: `awaiting-input` adds `escalated`, so an
// otherwise eligible `lean-resumed` verdict BECOMES held on an awaiting-input
// draft, and a missing or any other value adds `inconclusive`.
func evaluatePlan(o Opts, stage Stage, kind AuthorizationKind, entry *planfile.Entry) (HoldReason, error) {
	status := entry.FrontMatter["status"]
	reason, err := judgePlan(o, []byte(entry.Content), kind, stage, status == "awaiting-input")
	if err != nil {
		return nil, err
	}
	switch status {
	case "planned":
	case "awaiting-input":
		reason = withCode(reason, HoldEscalated)
	default:
		reason = withCode(reason, HoldInconclusive)
	}
	return reason, nil
}

// judgePlan is the core evaluatePlan and PreviewEligibility share, so the
// preview cannot drift from the binding verdict: nil when plan is eligible for
// kind from stage, else why it is held. The attended value defaults to attended
// and the policy to the zero PlanPolicy, which both hold.
func judgePlan(o Opts, plan []byte, kind AuthorizationKind, stage Stage, escalated bool) (HoldReason, error) {
	in := EligibilityInput{
		Plan:      plan,
		Kind:      kind,
		Stage:     stage,
		Attended:  o.Attended == nil || *o.Attended,
		Escalated: escalated,
	}
	if rs, _ := selectRuleSet(kind, stage); rs.needsPolicy() {
		policy, err := readPlanPolicy(o)
		if err != nil {
			return nil, err
		}
		in.Autonomy, in.Policy = policy.Autonomy, policy.Sensitive
	}
	verdict := EvaluateEligibility(in)
	if !verdict.Eligible && len(verdict.Reason) == 0 {
		// Default-deny. EvaluateEligibility names a code on every refusal today,
		// so no test reaches this.
		return HoldReason{{Code: HoldInconclusive}}, nil
	}
	return verdict.Reason, nil
}

// readPlanPolicy reads the trusted policy of the plan repo. Without a Policy
// source it is the zero PlanPolicy, which holds.
func readPlanPolicy(o Opts) (PlanPolicy, error) {
	if o.Policy == nil {
		return PlanPolicy{}, nil
	}
	repoRoot, err := resolvePlanRepoRoot(o.RepoRoot)
	if err != nil {
		return PlanPolicy{}, err
	}
	return o.Policy(repoRoot), nil
}

// leadingCodes are the mode and state codes in the evaluator's order, ahead of
// every other code.
var leadingCodes = []HoldCode{HoldAttended, HoldInteractive, HoldEscalated, HoldInconclusive}

// withCode adds code, one of leadingCodes, to r when it is missing, in the
// evaluator's order.
func withCode(r HoldReason, code HoldCode) HoldReason {
	rank := slices.Index(leadingCodes, code)
	at := 0
	for _, c := range r {
		if c.Code == code {
			return r
		}
		if i := slices.Index(leadingCodes, c.Code); i >= 0 && i < rank {
			at++
		}
	}
	return slices.Insert(r, at, HoldCondition{Code: code})
}

// applyApproveGate implements the `plan --approve` authorization gate. noop is
// true when the stage is already at or past plan_approved.
//
// A real transition (from waiting_for_plan_approval, adoption included):
//   - unattended: admitted only for a recorded, non-held kind whose hash
//     matches the plan's current bytes; held, changed, unrecorded and
//     unreadable are refused. An autonomous kind must then also pass
//     recheckBackstops under freshly read policy, on the very bytes that were
//     hashed; a failure is refused as held and returns the `held` record to
//     save as the outcome's recheckHold;
//   - attended: a held, absent or non-matching record becomes human
//     (attended-launch) for the current bytes, a matching autonomous or human
//     record is kept, an unreadable one is refused.
//
// A no-op: no hash re-check and no re-check. Unattended refuses only a held or
// unreadable record (a missing one is a legacy in-flight execution). Attended
// refuses an unreadable record and releases a held one to human.
func applyApproveGate(o Opts, s *State, noop bool) (*authorizationOutcome, error) {
	out := &authorizationOutcome{}
	cur, class := ParseAuthorization(s.Authorization)
	unattended := Unattended()
	// fail names this call in an error; refuse is a refusal that also names the
	// release command as the way out.
	fail := func(err error) error { return fmt.Errorf("plan --approve for #%s: %w", o.ID, err) }
	refuse := func(sentinel error) error { return withRelease(fail(sentinel), o.ID) }

	if noop {
		blocked := blockedRecord(s.Authorization)
		switch {
		case blocked == nil:
			return out, nil
		case unattended || errors.Is(blocked, ErrAuthorizationUnreadable):
			return out, refuse(blocked)
		}
		_, hash, err := currentPlanHash(o)
		if err != nil {
			return out, fail(err)
		}
		s.Authorization = newRecord(AuthorizationHuman, hash, AuthorizationSourceAttendedLaunch, nil)
		return out, nil
	}

	entry, hash, err := currentPlanHash(o)
	if err != nil {
		return out, fail(err)
	}
	if unattended {
		if err := checkCurrentAuthorization(cur, class, hash); err != nil {
			if errors.Is(err, ErrAuthorizationUnrecorded) {
				return out, fail(err)
			}
			return out, refuse(err)
		}
		if cur.Kind == AuthorizationHuman {
			return out, nil
		}
		policy, err := readPlanPolicy(o)
		if err != nil {
			return out, fail(err)
		}
		reason := recheckBackstops([]byte(entry.Content), cur.Kind, policy.Sensitive)
		if len(reason) == 0 {
			return out, nil
		}
		out.recheckHold = newRecord(AuthorizationHeld, hash, "", reason)
		return out, refuse(fmt.Errorf("%w: %s", ErrAuthorizationHeld, HoldFull(reason)))
	}

	switch {
	case class == AuthorizationUnreadable:
		return out, refuse(ErrAuthorizationUnreadable)
	case class == AuthorizationRecorded && cur.Kind != AuthorizationHeld && cur.PlanSHA256 == hash:
		return out, nil
	}
	s.Authorization = newRecord(AuthorizationHuman, hash, AuthorizationSourceAttendedLaunch, nil)
	return out, nil
}

// authorizedPlanSHA uses the same bytes as discovery and validation. A
// coordinated launch may consume an existing approval, never grant one.
func authorizedPlanSHA(s State, fm map[string]string, content string) (string, error) {
	if fm["status"] != "planned" {
		return "", fmt.Errorf("authorization requires a plan with status planned")
	}
	hash := PlanFingerprint(content)
	cur, class := ParseAuthorization(s.Authorization)
	if err := checkCurrentAuthorization(cur, class, hash); err != nil {
		return "", err
	}
	return hash, nil
}

// verifyPlanHandoff runs inside Run's per-ticket lock, even on a no-op.
// A new authorization on different bytes also needs a fresh handoff.
func verifyPlanHandoff(o Opts, s State) error {
	entry, err := currentPlan(o.ID, o.RepoRoot)
	if err != nil {
		return err
	}
	fm, _, err := parseAndValidatePlan(entry.Path, entry.Content)
	if err != nil {
		return err
	}
	hash, err := authorizedPlanSHA(s, fm, entry.Content)
	if err != nil {
		return fmt.Errorf("%s for #%s: %w", o.Stage, o.ID, err)
	}
	if hash != o.UseAuthorization {
		return fmt.Errorf("plan changed since handoff for #%s: repeat plan-check --require-authorized", o.ID)
	}
	return nil
}

// checkCurrentAuthorization is shared by unattended execution, coordinated
// handoffs and dispatched replanning. All require a current release.
func checkCurrentAuthorization(cur Authorization, class AuthorizationClass, hash string) error {
	switch {
	case class == AuthorizationAbsent:
		return ErrAuthorizationUnrecorded
	case class != AuthorizationRecorded:
		return ErrAuthorizationUnreadable
	case cur.Kind == AuthorizationHeld:
		return ErrAuthorizationHeld
	case cur.PlanSHA256 != hash:
		return ErrAuthorizationChanged
	default:
		return nil
	}
}

// ApproveOpts are the resolved inputs to ApproveHeldPlan; RepoRoot and
// StateDir follow Opts' precedence.
type ApproveOpts struct {
	ID       string
	RepoRoot string
	StateDir string
}

// ApproveResult describes what ApproveHeldPlan did.
type ApproveResult struct {
	// PlanPath and Fingerprint identify the plan: its path and the full hex
	// SHA-256 of its bytes.
	PlanPath    string
	Fingerprint string
	// StatePath is the state file consulted.
	StatePath string
	// Released is true when a human record was written. When false the plan
	// was not awaiting review and Kind is the record's kind; nothing was
	// written.
	Released bool
	Kind     AuthorizationKind
	// ReplacedKind is the kind of the record a release replaced (the raw kind
	// of an unreadable one, "unreadable" when it has none), or "" when there
	// was no record.
	ReplacedKind string
	// HeldReplaced is true when the record a release replaced was a readable
	// held one; HoldReason is then its reason (empty for a legacy record).
	HeldReplaced bool
	HoldReason   HoldReason
}

// ApproveHeldPlan is `cenci dispatch approve <id>`: it records a human
// authorization (source cli) bound to the plan's current bytes when the record
// is held, missing, bound to other bytes, or unreadable, and otherwise leaves
// the state file untouched.
//
// It refuses an unattended session before touching anything. The plan checks
// (none, several, an awaiting-input draft) come before any state access, so a
// refused call writes nothing; a state file that cannot be read or reached
// through the os.Root-scoped access fails the call the same way.
func ApproveHeldPlan(o ApproveOpts) (ApproveResult, error) {
	if Unattended() {
		return ApproveResult{}, fmt.Errorf("%w: %s=0 marks this session as unattended", ErrAttendedRequired, AttendedEnv)
	}
	loc, err := resolveStateLocation(Opts{ID: o.ID, RepoRoot: o.RepoRoot, StateDir: o.StateDir})
	if err != nil {
		return ApproveResult{}, err
	}
	entry, err := currentPlan(o.ID, o.RepoRoot)
	if err != nil {
		return ApproveResult{}, err
	}
	if entry.FrontMatter["status"] == "awaiting-input" {
		// Only the ticket thread shows whether a gate stop ended auto-resume
		// (#2081), and this check is local, so the message names both ways out.
		return ApproveResult{}, fmt.Errorf("plan file %s is an awaiting-input draft: answer the escalation on the ticket first; if the ticket already carries a gate stop, a reply no longer resumes it, so also re-run /cenci:implement %s attended: %w", entry.Path, o.ID, ErrPlanAwaitingInput)
	}
	res := ApproveResult{PlanPath: entry.Path, Fingerprint: PlanFingerprint(entry.Content)}

	d, err := openStateDir(loc, true)
	if err != nil {
		return ApproveResult{}, err
	}
	defer func() { _ = d.Close() }()
	res.StatePath = d.displayPath()

	err = withLock(d, defaultRetryConfig(), func() error {
		s, lerr := d.load()
		if lerr != nil {
			return lerr
		}
		cur, class := ParseAuthorization(s.Authorization)
		switch class {
		case AuthorizationRecorded:
			if cur.Kind != AuthorizationHeld && cur.PlanSHA256 == res.Fingerprint {
				res.Kind = cur.Kind
				return nil
			}
			res.ReplacedKind = string(cur.Kind)
			if cur.Kind == AuthorizationHeld {
				res.HeldReplaced, res.HoldReason = true, cur.Reason
			}
		case AuthorizationUnreadable:
			res.ReplacedKind = rawAuthorizationKind(s.Authorization)
		}
		s.ID = o.ID
		s.SchemaVersion = CurrentSchemaVersion
		s.Authorization = newRecord(AuthorizationHuman, res.Fingerprint, AuthorizationSourceCLI, nil)
		s.UpdatedAt = time.Now().UTC()
		if serr := d.save(s); serr != nil {
			return serr
		}
		res.Released = true
		return nil
	})
	if err != nil {
		return ApproveResult{}, err
	}
	return res, nil
}
