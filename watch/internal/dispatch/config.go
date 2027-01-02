package dispatch

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/config"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/run"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/setupdefaults"
)

// QuietHours is a local-clock window in which no dispatch happens. StartHour ==
// EndHour disables it; StartHour > EndHour (e.g. 22..7) wraps past midnight.
type QuietHours struct {
	StartHour int `json:"startHour"`
	EndHour   int `json:"endHour"`
}

// Contains reports whether now (in its own location) falls inside the window.
func (q QuietHours) Contains(now time.Time) bool {
	if q.StartHour == q.EndHour {
		return false
	}
	h := now.Hour()
	if q.StartHour < q.EndHour {
		return h >= q.StartHour && h < q.EndHour
	}
	return h >= q.StartHour || h < q.EndHour
}

// RepoConfig binds an owner/repo to the local directory holding its .plans/ and
// git tree — the directory a dispatched session cd's into — and the tmux
// session its dispatches target (#927). Session has no `omitempty` so an
// enrolled entry always advertises the required key on write-back. An empty
// Session (or one whose configured tmux session is absent) skips every
// ActionDispatch decision for this repo -- see the per-repo gate in
// session.go.
//
// Filters (#1385) is the raw `filters` object, kept verbatim so enroll and the
// config toggles round-trip it unchanged; it is RawMessage (not a typed struct)
// so an explicit null reaches the validator instead of decoding to a zero value.
// Filter is the validated, normalized form LoadConfig fills from it; it is
// never marshaled, so a write-back cannot replace the user's bytes with the
// normalized form. Filters are read only from the user config, never from a
// repo's committed .cenci/config.json.
type RepoConfig struct {
	Repo    string `json:"repo"`
	Dir     string `json:"dir"`
	Session string `json:"session"`

	Mode           json.RawMessage `json:"mode,omitempty"`
	Agent          json.RawMessage `json:"agent,omitempty"`
	PlanAgent      json.RawMessage `json:"planAgent,omitempty"`
	ImplementAgent json.RawMessage `json:"implementAgent,omitempty"`

	Filters json.RawMessage `json:"filters,omitempty"`
	Filter  RepoFilter      `json:"-"`

	// ConcurrencyCapRaw is the raw `concurrencyCap` value (#1469), kept verbatim
	// for the same reasons as Filters: enroll and the config toggles round-trip
	// it unchanged, and an explicit null reaches the validator instead of
	// decoding to "unset". ConcurrencyCap is the validated form LoadConfig fills
	// from it (nil: no repo ceiling, 0: admit nothing for this repo); it is never
	// marshaled.
	ConcurrencyCapRaw json.RawMessage `json:"concurrencyCap,omitempty"`
	ConcurrencyCap    *int            `json:"-"`

	// StopQuestionsRaw is the raw `stopQuestions` value (#1630), kept verbatim
	// for the same reasons as ConcurrencyCapRaw: enroll and the config toggles
	// round-trip it unchanged, and an explicit null reaches the validator.
	// StopQuestions is the validated form LoadConfig fills from it: "ticket"
	// (absent, null or "ticket", today's behavior) or "pane" (a dispatched
	// Claude session asks its stop question in its own pane). It is never
	// marshaled. A RepoConfig built without LoadConfig leaves it "", and the only
	// consumer (applyDispatch) treats exactly "pane" as pane mode, so such a
	// value means ticket.
	StopQuestionsRaw json.RawMessage `json:"stopQuestions,omitempty"`
	StopQuestions    string          `json:"-"`
}

// The closed set of dispatch.repos[].stopQuestions values (#1630).
const (
	stopQuestionsTicket = "ticket"
	stopQuestionsPane   = run.StopQuestionsPaneValue
)

// parseStopQuestions validates dispatch.repos[].stopQuestions (#1630): an
// absent key or a JSON null resolves to "ticket"; a JSON string that is exactly
// "ticket" or "pane" is kept; anything else (any other string, the empty
// string, a differently cased or padded spelling, a number, a boolean, an
// object or an array) is an error rather than a silent default, so a typo can
// never quietly opt a repo in or out of pane questions. The error starts
// mid-sentence so the caller can prefix it with the config path and repo.
func parseStopQuestions(raw json.RawMessage) (string, error) {
	const form = `must be "` + stopQuestionsTicket + `" or "` + stopQuestionsPane + `"`
	if len(raw) == 0 || isJSONNull(raw) {
		return stopQuestionsTicket, nil
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return "", fmt.Errorf("%s: %w", form, err)
	}
	switch text {
	case stopQuestionsTicket, stopQuestionsPane:
		return text, nil
	}
	return "", fmt.Errorf("%s, got the string %q", form, text)
}

// Config is the resolved dispatch policy: built-in defaults with a config.json
// "dispatch" block merged over them.
type Config struct {
	Repos          []RepoConfig
	ConcurrencyCap int
	// RepairReserve (#1714) is dispatch.repairReserve: the machine slots a
	// dispatch launch leaves free for babysit repairs. 0 (the default) reserves
	// nothing. LoadConfig validates it against the resolved ConcurrencyCap, so a
	// loaded value is always below the cap.
	RepairReserve  int
	MemoryHeadroom int           // percent of a container's memory limit that must be free to pick up (#1290); 0 disables
	OOMRetryBudget int           // OOM-classified recoveries per ticket before it is marked dispatch-failed (#1291); 0 fails the first
	OOMBackoff     time.Duration // wait after an OOM retry before the ticket is picked up again (#1291); 0 disables
	// SessionMissingPasses (#1710) is how many consecutive probed passes find a
	// repo's configured session absent before the loop raises its stall notice.
	SessionMissingPasses int
	NeedInputThreshold   int
	// DailyQuota (#1566) is the dispatch launches allowed per local calendar
	// day, counted in the persisted capacity store. nil means off (the default,
	// and the explicit "off"): nothing is counted, read or written. 0 pauses
	// every dispatch.
	DailyQuota             *int
	QuietHours             *QuietHours
	PlanStalenessTolerance int // commits
	DefaultAgent           string
	// Model, when set, overrides agents.*.model for every session this
	// dispatch pass spawns, so dispatched sessions don't silently inherit
	// whatever ambient/account-level default model is active at spawn time.
	Model             string
	AgentBudgetFloors map[string]float64
	AgentLimits       map[string]AgentLimit
	AgentPreference   []string
	ClaudeSessionDir  string
	CodexDBPath       string

	// LegacyTopLevelSession (#927) reports whether the config file still
	// carries a leftover top-level dispatch.session key with a non-empty
	// (post-trim) value -- the pre-#927 fleet-wide session, now replaced by
	// per-repo repos[].session. It is read-only detection: the legacy value
	// is NEVER back-filled onto any repos[] entry, and this field never
	// gates a pass on its own -- it only drives a once-per-pass deprecation
	// log line (RunOnce) naming the repos with no session and the resolved
	// config path. A present-but-empty/whitespace-only legacy value dropped
	// no real configuration, so it does not set this true (Q&A #2).
	LegacyTopLevelSession bool

	// Path is the config file LoadConfig actually resolved and read from
	// (after the run.DefaultConfigPath() fallback), so log lines that name
	// "the resolved config path" (the per-repo session gate, the legacy
	// deprecation line) are naming the file that was actually loaded rather
	// than re-deriving the XDG default and mis-naming it when --config was
	// passed. Empty when no path could be resolved at all.
	Path string

	// Reconciler (#46) policy.
	GracePeriod    time.Duration // how long the failure signal must hold before recovery (default 5m)
	RetryBudget    int           // retries before a ticket is marked dispatch-failed (default 2)
	DaemonInterval time.Duration // embedded dispatch+reconcile loop interval; 0 disables it

	// ApplyRetryBudget (#265) bounds consecutive failed apply-mutation passes
	// (e.g. a gh call failing outright) before a ticket is escalated to the
	// reconcile-stuck terminal label. Separate from RetryBudget, which bounds
	// dispatch attempts, not apply-mutation failures.
	ApplyRetryBudget int

	// LoopEnabled reports whether the embedded fleet dispatch loop (#219) is
	// on. Resolved from an explicit "loopEnabled" when present, else absent
	// means disabled.
	LoopEnabled bool

	// PipelineStageGate is the #732 kill switch for the persisted-pipeline-
	// stage gate: when true (the default), a ticket whose persisted
	// `cenci pipeline` stage is "finalized" (or unreadable) is skipped even
	// if its board state otherwise permits dispatch. It can only ever
	// reduce dispatches, so it defaults on; set false to disable the gate
	// entirely during rollout.
	PipelineStageGate bool

	// PlanRefined (#828) gates two stage-aware dispatch behaviors in
	// lean-planning repos: a Refined ticket with no plan becomes a planning
	// dispatch (`cenci run implement <n>`), and a terminal "plan stale,
	// re-plan" skip becomes an autonomous re-plan dispatch
	// (`cenci run implement "<n> replan"`). Defaults false (default-deny) --
	// a fleet-wide kill switch, not sufficient authorization on its own
	// (#851): Refined pickup and autonomous re-plan additionally require the
	// repo's own committed `planning.autonomy == "lean"`, read from
	// `.cenci/config.json` via the probeRepoAutonomy gate (autonomy.go) --
	// fleet configuration can disable lean planning but can no longer
	// independently authorize it for a repo that hasn't opted in itself.
	PlanRefined bool

	// PlanningAttended (#1086) is the fleet-wide "a human is at the keyboard
	// on this machine" narrowing switch: when true, RunOnce's
	// narrowAutonomiesAttended step maps every RepoAutonomyLean entry in the
	// resolved autonomy map to RepoAutonomyAttended before Decide ever runs,
	// suppressing unattended planning pickups/re-plans for lean repos on
	// this machine specifically. Resolved leniently by LoadConfig (see
	// resolvePlanningAttended below): an unparseable planning.attended value
	// folds to true (the restrictive, safe direction) rather than aborting
	// the whole config load. Default false -- additive only, so a config
	// with no "planning" block is byte-identical to today's behavior.
	PlanningAttended bool

	// PlanningAttendedUnparseable (#1086) reports whether the raw
	// planning.attended value in the loaded config could not be trusted (a
	// non-bool value, or "planning" itself not a JSON object) -- set
	// whenever resolvePlanningAttended had to fold to the restrictive
	// PlanningAttended=true default rather than reading an explicit value.
	// RunOnce logs exactly one line naming planning.attended when this is
	// true, so a broken fleet config is discoverable without ever aborting
	// the dispatch pass (contrast reloadConfig's whole-file-JSON-corruption
	// abort path, which this field must never widen).
	PlanningAttendedUnparseable bool
}

// defaultMemoryHeadroom is the percent of a sandbox container's memory limit
// that must be free for a pickup into its repo (#1290).
const defaultMemoryHeadroom = 25

const (
	// defaultOOMRetryBudget bounds OOM-classified recoveries per ticket (#1291),
	// separate from RetryBudget.
	defaultOOMRetryBudget = 3
	// defaultOOMBackoff is how long an OOM-recovered ticket waits before
	// re-dispatch (#1291).
	defaultOOMBackoff = 10 * time.Minute
	// defaultSessionMissingPasses is how many consecutive probed passes find a
	// repo's session absent before the loop raises its stall notice (#1710).
	defaultSessionMissingPasses = 3
)

// DefaultConfig returns the built-in policy used when no config file (or no
// "dispatch" block) is present.
func DefaultConfig() Config {
	return Config{
		ConcurrencyCap:         setupdefaults.DefaultHostCapacity,
		MemoryHeadroom:         defaultMemoryHeadroom,
		OOMRetryBudget:         defaultOOMRetryBudget,
		OOMBackoff:             defaultOOMBackoff,
		SessionMissingPasses:   defaultSessionMissingPasses,
		NeedInputThreshold:     1,
		PlanStalenessTolerance: 5,
		DefaultAgent:           setupdefaults.DefaultAgent,
		GracePeriod:            5 * time.Minute,
		RetryBudget:            2,
		ApplyRetryBudget:       3,
		PipelineStageGate:      true,
	}
}

// dispatchFile is the on-disk "dispatch" block. Numeric fields are pointers so
// an explicit 0 (e.g. concurrencyCap: 0 to pause) is distinguishable from unset.
type dispatchFile struct {
	Repos          []RepoConfig `json:"repos"`
	ConcurrencyCap *int         `json:"concurrencyCap"`
	// MemoryHeadroom is a non-pointer RawMessage so a JSON null reaches
	// parseMemoryHeadroom as "null" (a *json.RawMessage would decode null to a
	// nil pointer, indistinguishable from an absent key) and is rejected there.
	// omitempty keeps an unset value out of a marshaled dispatchFile (the chain
	// harness writes its config that way); an empty RawMessage would otherwise
	// marshal as a null the loader rejects.
	MemoryHeadroom json.RawMessage `json:"memoryHeadroom,omitempty"`
	// OOMRetryBudget and OOMBackoff (#1291) are RawMessage for the same reason
	// as MemoryHeadroom: a JSON null must reach the parser and be rejected, and
	// an explicit 0 / "0" must stay distinguishable from an unset key.
	OOMRetryBudget json.RawMessage `json:"oomRetryBudget,omitempty"`
	OOMBackoff     json.RawMessage `json:"oomBackoff,omitempty"`
	// SessionMissingPasses (#1710) is a RawMessage for the same reason: a JSON
	// null must reach parseSessionMissingPasses and be rejected.
	SessionMissingPasses json.RawMessage `json:"sessionMissingPasses,omitempty"`
	NeedInputThreshold   *int            `json:"needInputThreshold"`
	// DailyQuota (#1566) is a RawMessage for the same reason as MemoryHeadroom:
	// a JSON null must reach parseDailyQuota and be rejected, and the string
	// "off" must stay distinguishable from an integer.
	DailyQuota json.RawMessage `json:"dailyQuota,omitempty"`
	// RepairReserve (#1714) is a RawMessage so a JSON null reaches
	// capacity.ParseRepairReserve and is rejected, like DailyQuota.
	RepairReserve          json.RawMessage       `json:"repairReserve,omitempty"`
	QuietHours             *QuietHours           `json:"quietHours"`
	PlanStalenessTolerance *int                  `json:"planStalenessTolerance"`
	DefaultAgent           string                `json:"defaultAgent"`
	Model                  string                `json:"model"`
	AgentBudgetFloors      map[string]float64    `json:"agentBudgetFloors"`
	AgentLimits            map[string]AgentLimit `json:"agentLimits"`
	AgentPreference        []string              `json:"agentPreference"`
	ClaudeSessionDir       string                `json:"claudeSessionDir"`
	CodexDBPath            string                `json:"codexDBPath"`
	// LegacySession is detection-only (#927): the old fleet-wide
	// dispatch.session key, replaced by per-repo repos[].session. It is
	// never merged into Config -- no field reads its decoded value, only
	// its presence and (post-trim) emptiness are inspected in LoadConfig --
	// so a legacy config whose value isn't even a JSON string (a shape a
	// typed `string` field would fail the whole parse on) is still
	// tolerated for detection purposes.
	LegacySession     *json.RawMessage `json:"session"`
	GracePeriod       string           `json:"gracePeriod"`       // Go duration string, e.g. "5m"
	RetryBudget       *int             `json:"retryBudget"`       // pointer so an explicit 0 (no retries) is distinguishable from unset
	DaemonInterval    string           `json:"daemonInterval"`    // Go duration string, e.g. "5m"; empty/0 disables the embedded loop
	LoopEnabled       *bool            `json:"loopEnabled"`       // pointer so absence resolves to disabled (not inferred from DaemonInterval)
	ApplyRetryBudget  *int             `json:"applyRetryBudget"`  // pointer so an explicit 0 is distinguishable from unset
	PipelineStageGate *bool            `json:"pipelineStageGate"` // pointer so an explicit false is distinguishable from unset
	PlanRefined       *bool            `json:"planRefined"`       // pointer so an explicit false is distinguishable from unset
}

// LoadConfig returns the default policy with the config.json "dispatch" block
// merged over it. It reads the same file as internal/run (unknown keys ignored).
// A missing file is not an error. An empty path resolves the XDG default.
func LoadConfig(path string) (Config, error) {
	cfg := DefaultConfig()
	if path == "" {
		path = run.DefaultConfigPath()
	}
	cfg.Path = path
	if path == "" {
		return cfg, nil
	}
	data, err := config.ReadFleet(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return cfg, fmt.Errorf("reading config %s: %w", path, err)
	}
	var f struct {
		Dispatch       *dispatchFile                `json:"dispatch"`
		WorkflowAgents setupdefaults.WorkflowAgents `json:"workflowAgents"`
		Planning       *json.RawMessage             `json:"planning"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		return cfg, fmt.Errorf("parsing config %s: %w", path, err)
	}
	if f.Dispatch != nil {
		headroom, err := parseMemoryHeadroom(f.Dispatch.MemoryHeadroom)
		if err != nil {
			return cfg, fmt.Errorf("config %s: dispatch.memoryHeadroom %w", path, err)
		}
		oomBudget, err := parseOOMRetryBudget(f.Dispatch.OOMRetryBudget)
		if err != nil {
			return cfg, fmt.Errorf("config %s: dispatch.oomRetryBudget %w", path, err)
		}
		oomBackoff, err := parseOOMBackoff(f.Dispatch.OOMBackoff)
		if err != nil {
			return cfg, fmt.Errorf("config %s: dispatch.oomBackoff %w", path, err)
		}
		dailyQuota, err := parseDailyQuota(f.Dispatch.DailyQuota)
		if err != nil {
			return cfg, fmt.Errorf("config %s: dispatch.dailyQuota %w", path, err)
		}
		sessionMissingPasses, err := parseSessionMissingPasses(f.Dispatch.SessionMissingPasses)
		if err != nil {
			return cfg, fmt.Errorf("config %s: dispatch.sessionMissingPasses %w", path, err)
		}
		// The reserve is checked against the cap this file resolves to (its own
		// concurrencyCap, else the default), through the validator LoadLimits shares,
		// so both loaders reject the same values with the same text (#1714).
		resolvedCap := cfg.ConcurrencyCap
		if f.Dispatch.ConcurrencyCap != nil {
			resolvedCap = *f.Dispatch.ConcurrencyCap
		}
		repairReserve, err := capacity.ParseRepairReserve(f.Dispatch.RepairReserve, resolvedCap)
		if err != nil {
			return cfg, fmt.Errorf("config %s: %w", path, err)
		}
		// Validate every repo's filters before mergeConfig so an invalid block
		// returns the unmerged defaults, like the errors above: the pass is
		// skipped by the caller, never run with a widened (unrestricted) repo.
		for i := range f.Dispatch.Repos {
			rc := &f.Dispatch.Repos[i]
			f.WorkflowAgents.ApplyStages(&rc.PlanAgent, &rc.ImplementAgent)
			filter, err := parseRepoFilter(rc.Filters)
			if err != nil {
				return cfg, fmt.Errorf("config %s: dispatch.repos[%d] (%s).filters%w", path, i, rc.Repo, err)
			}
			rc.Filter = filter
			// The repo's own ceiling (#1469): the error comes from the one parser
			// internal/capacity shares with the admission's limits read, and names
			// the key.
			repoCap, err := capacity.ParseRepoCap(rc.ConcurrencyCapRaw)
			if err != nil {
				return cfg, fmt.Errorf("config %s: dispatch.repos[%d] (%s): %w", path, i, rc.Repo, err)
			}
			rc.ConcurrencyCap = repoCap
			// The repo's question channel (#1630): a closed set, checked here so an
			// invalid value skips the pass instead of silently meaning ticket.
			stopQuestions, err := parseStopQuestions(rc.StopQuestionsRaw)
			if err != nil {
				return cfg, fmt.Errorf("config %s: dispatch.repos[%d] (%s).stopQuestions %w", path, i, rc.Repo, err)
			}
			rc.StopQuestions = stopQuestions
		}
		cfg = mergeConfig(cfg, *f.Dispatch)
		if headroom != nil {
			cfg.MemoryHeadroom = *headroom
		}
		if oomBudget != nil {
			cfg.OOMRetryBudget = *oomBudget
		}
		if oomBackoff != nil {
			cfg.OOMBackoff = *oomBackoff
		}
		if sessionMissingPasses != nil {
			cfg.SessionMissingPasses = *sessionMissingPasses
		}
		cfg.DailyQuota = dailyQuota
		cfg.RepairReserve = repairReserve
		cfg.LegacyTopLevelSession = legacyTopLevelSessionSet(f.Dispatch.LegacySession)
	}
	cfg.PlanningAttended, cfg.PlanningAttendedUnparseable = resolvePlanningAttended(f.Planning)
	return cfg, nil
}

// parseMemoryHeadroom validates dispatch.memoryHeadroom (#1290): nil when the
// key is absent (the default applies), else an integer percent from 0 to 100.
// A null, non-integer, string, negative or too-large value is an error rather
// than a silent default, so a typo can never quietly disable or loosen the
// gate. The error starts mid-sentence so the caller can prefix it with the
// config path and key.
func parseMemoryHeadroom(raw json.RawMessage) (*int, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	const form = "must be an integer percent from 0 to 100"
	if isJSONNull(raw) {
		return nil, errors.New(form + ", got null")
	}
	var v int
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("%s: %w", form, err)
	}
	if v < 0 || v > 100 {
		return nil, fmt.Errorf("%s, got %d", form, v)
	}
	return &v, nil
}

// isJSONNull reports whether raw is a JSON null, ignoring surrounding space.
func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// parseOOMRetryBudget validates dispatch.oomRetryBudget (#1291): nil when the
// key is absent (the default applies), else an integer >= 0. An explicit 0 is
// valid and sends the first OOM recovery straight to dispatch-failed. A null,
// non-integer, string or negative value is an error, never a silent default.
// The error starts mid-sentence (see parseMemoryHeadroom).
func parseOOMRetryBudget(raw json.RawMessage) (*int, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	const form = "must be an integer >= 0"
	if isJSONNull(raw) {
		return nil, errors.New(form + ", got null")
	}
	var v int
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("%s: %w", form, err)
	}
	if v < 0 {
		return nil, fmt.Errorf("%s, got %d", form, v)
	}
	return &v, nil
}

// parseSessionMissingPasses validates dispatch.sessionMissingPasses (#1710): nil
// when the key is absent (the default applies), else an integer >= 1. A null,
// non-integer, string, zero or negative value is an error, never a silent
// default, so a typo can never quietly make the loop stall on its first absent
// pass or never. The error starts mid-sentence (see parseMemoryHeadroom).
func parseSessionMissingPasses(raw json.RawMessage) (*int, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	const form = "must be an integer >= 1"
	if isJSONNull(raw) {
		return nil, errors.New(form + ", got null")
	}
	var v int
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("%s: %w", form, err)
	}
	if v < 1 {
		return nil, fmt.Errorf("%s, got %d", form, v)
	}
	return &v, nil
}

// parseOOMBackoff validates dispatch.oomBackoff (#1291): nil when the key is
// absent (the default applies), else a non-negative Go duration string. "0"
// disables the backoff. A null, non-string, malformed or negative value is an
// error, never a silent default. The error starts mid-sentence (see
// parseMemoryHeadroom).
func parseOOMBackoff(raw json.RawMessage) (*time.Duration, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	const form = "must be a non-negative Go duration string like \"10m\" (\"0\" disables)"
	if isJSONNull(raw) {
		return nil, errors.New(form + ", got null")
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return nil, fmt.Errorf("%s: %w", form, err)
	}
	d, err := time.ParseDuration(text)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", form, err)
	}
	if d < 0 {
		return nil, fmt.Errorf("%s, got %s", form, text)
	}
	return &d, nil
}

// dailyQuotaOff is the explicit spelling of "no daily quota" (#1566): exactly
// this lowercase string, as in `cenci automerge on|off`.
const dailyQuotaOff = "off"

// parseDailyQuota validates dispatch.dailyQuota (#1566): nil (off) when the key
// is absent or the exact string "off", else an integer >= 0 (0 pauses every
// dispatch). A null, negative, non-integer or any other string (including
// "OFF" and "5") is an error rather than a silent default, so a typo can never
// quietly lift or tighten the limit. The error starts mid-sentence (see
// parseMemoryHeadroom).
func parseDailyQuota(raw json.RawMessage) (*int, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	const form = "must be an integer >= 0 or \"" + dailyQuotaOff + "\""
	if isJSONNull(raw) {
		return nil, errors.New(form + ", got null")
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		if text == dailyQuotaOff {
			return nil, nil
		}
		return nil, fmt.Errorf("%s, got the string %q", form, text)
	}
	var v int
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("%s: %w", form, err)
	}
	if v < 0 {
		return nil, fmt.Errorf("%s, got %d", form, v)
	}
	return &v, nil
}

// resolvePlanningAttended decodes the fleet config's top-level "planning"
// block leniently (#1086): unlike dispatchFile above, this is deliberately
// NOT a typed struct, so a malformed value (a non-bool attended, or
// "planning" itself not even a JSON object) can never fail the whole
// json.Unmarshal in LoadConfig and abort the pass via reloadConfig
// (dispatch.go's whole-file-corruption tick-skip path) -- which would also
// stop ordinary Planned dispatch, an unrelated behavior this key must never
// perturb. raw is nil when the "planning" key is absent entirely, resolving
// to (false, false): additive-only, byte-identical to every pre-#1086
// config. Any decode failure folds to (true, true) -- the restrictive,
// fail-closed direction -- so an operator-visible mistake in this block
// narrows planning rather than silently doing nothing.
func resolvePlanningAttended(raw *json.RawMessage) (attended bool, unparseable bool) {
	if raw == nil {
		return false, false
	}
	var block map[string]json.RawMessage
	if err := json.Unmarshal(*raw, &block); err != nil {
		return true, true
	}
	attendedRaw, ok := block["attended"]
	if !ok {
		return false, false
	}
	// A literal JSON null unmarshals into a non-pointer bool as a silent
	// no-op (err == nil, b left at its zero value false) -- without this
	// explicit check that would resolve to (false, false), identical to no
	// "planning" block at all, contradicting this function's fold-to-true
	// contract. Detected the same way QueryPlanningAttended (fleet.go)
	// detects it for its own strict-error path.
	if isJSONNull(attendedRaw) {
		return true, true
	}
	var b bool
	if err := json.Unmarshal(attendedRaw, &b); err != nil {
		return true, true
	}
	return b, false
}

// legacyTopLevelSessionSet reports whether raw decodes to a non-empty
// (post-trim) string, per Q&A #2: a present-but-empty or whitespace-only
// legacy dispatch.session dropped no real configuration, so it must not
// trigger the deprecation detection. A non-string legacy value (or one that
// fails to decode) is tolerated as "not set" rather than failing the whole
// config parse -- detection is best-effort, never load-bearing.
func legacyTopLevelSessionSet(raw *json.RawMessage) bool {
	if raw == nil {
		return false
	}
	var s string
	if err := json.Unmarshal(*raw, &s); err != nil {
		return false
	}
	return strings.TrimSpace(s) != ""
}

// mergeConfig overlays the file block over base: scalars override when set,
// slices/maps override when non-nil.
func mergeConfig(base Config, o dispatchFile) Config {
	if o.Repos != nil {
		base.Repos = o.Repos
	}
	if o.ConcurrencyCap != nil {
		base.ConcurrencyCap = *o.ConcurrencyCap
	}
	if o.NeedInputThreshold != nil {
		base.NeedInputThreshold = *o.NeedInputThreshold
	}
	if o.QuietHours != nil {
		base.QuietHours = o.QuietHours
	}
	if o.PlanStalenessTolerance != nil {
		base.PlanStalenessTolerance = *o.PlanStalenessTolerance
	}
	if o.DefaultAgent != "" {
		base.DefaultAgent = o.DefaultAgent
	}
	if o.Model != "" {
		base.Model = o.Model
	}
	if o.AgentBudgetFloors != nil {
		base.AgentBudgetFloors = o.AgentBudgetFloors
	}
	if o.AgentLimits != nil {
		base.AgentLimits = o.AgentLimits
	}
	if o.AgentPreference != nil {
		base.AgentPreference = o.AgentPreference
	}
	if o.ClaudeSessionDir != "" {
		base.ClaudeSessionDir = o.ClaudeSessionDir
	}
	if o.CodexDBPath != "" {
		base.CodexDBPath = o.CodexDBPath
	}
	// No back-fill of the legacy top-level dispatch.session, ever (#927):
	// see legacyTopLevelSessionSet for the read-only detection that feeds
	// Config.LegacyTopLevelSession instead.
	if d, err := time.ParseDuration(o.GracePeriod); o.GracePeriod != "" && err == nil {
		base.GracePeriod = d
	}
	if o.RetryBudget != nil {
		base.RetryBudget = *o.RetryBudget
	}
	if d, err := time.ParseDuration(o.DaemonInterval); o.DaemonInterval != "" && err == nil {
		base.DaemonInterval = d
	}
	if o.LoopEnabled != nil {
		base.LoopEnabled = *o.LoopEnabled
	}
	if o.ApplyRetryBudget != nil {
		base.ApplyRetryBudget = *o.ApplyRetryBudget
	}
	if o.PipelineStageGate != nil {
		base.PipelineStageGate = *o.PipelineStageGate
	}
	if o.PlanRefined != nil {
		base.PlanRefined = *o.PlanRefined
	}
	return base
}
