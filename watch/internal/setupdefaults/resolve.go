package setupdefaults

import (
	"bytes"
	"cmp"
	"encoding/json"
	"math"
	"slices"
	"strings"
)

// DiagnosticCode is the closed set of diagnostic classes.
type DiagnosticCode string

const (
	// Blocking: apply must not proceed.
	DiagMalformed    DiagnosticCode = "malformed"
	DiagUnreadable   DiagnosticCode = "unreadable"
	DiagDuplicate    DiagnosticCode = "duplicate-enrollment"
	DiagInvalidInput DiagnosticCode = "invalid-input"
	// Non-blocking.
	DiagScopeConflict        DiagnosticCode = "scope-conflict"
	DiagLegacyRedundant      DiagnosticCode = "legacy-redundant"
	DiagLegacyConflict       DiagnosticCode = "legacy-conflict"
	DiagDefaultAgentConflict DiagnosticCode = "default-agent-conflict"
)

// Diagnostic reports one finding. Its fields are fixed text: it never carries a
// path or a config value.
type Diagnostic struct {
	Code     DiagnosticCode `json:"code"`
	Key      string         `json:"key"`
	Scope    Scope          `json:"scope"`
	Blocking bool           `json:"blocking"`
}

// Setting is one resolved value with its provenance.
type Setting[T any] struct {
	Value    T      `json:"value"`
	Source   Source `json:"source"`
	Verified bool   `json:"verified"`
	Note     string `json:"note"`
}

// RepoPolicy is the merge policy fact read from the confirmed default branch.
// It is echoed, never acted on.
type RepoPolicy struct {
	Lean              bool `json:"lean"`
	AutomergeEligible bool `json:"automergeEligible"`
}

// Facts are detection results the caller gathers. A fact can only narrow a
// setting, never widen one.
type Facts struct {
	OS             string
	Herdr          bool
	SwiftBarPlugin bool
	Sysbox         bool
	Docker         bool
	DindTrigger    bool
	// Dockerfile is whether .cenci/Dockerfile exists. The zero value is unknown,
	// not missing: it proposes nothing and leaves the image choice unverified.
	Dockerfile DockerfileState
	RepoPolicy RepoPolicy
}

// Detection carries the detected local gates.
type Detection struct {
	Gates []string
}

// Overrides are the explicit advanced inputs. They are never prompted.
type Overrides struct {
	Runtime            string
	Session            string
	Agent              string
	PlanAgent          string
	ImplementAgent     string
	Model              string
	Mode               string
	RepoCapacity       *int
	Components         []string
	AgentLimits        string
	Enroll             bool
	NoSandbox          bool
	InheritHostPlugins bool
}

// Inputs are the decoded sources. A nil slice means the file is absent.
type Inputs struct {
	// Repo is .cenci/config.json. RepoLegacy is .claude/config.json, read only
	// when Repo is absent.
	Repo       []byte
	RepoLegacy []byte
	// Host is the host config.json.
	Host []byte
	// HostUnreadable reports a host config that exists but could not be read.
	HostUnreadable bool
	// RepoName is the owner/name identity, matched case-insensitively.
	RepoName  string
	Facts     Facts
	Detection Detection
	Overrides Overrides
}

// Sandbox is the sandbox part of a resolution.
type Sandbox struct {
	// Enabled controls only whether setup proposes generating .cenci/Dockerfile.
	Enabled       Setting[Tri]  `json:"enabled"`
	Launch        Setting[bool] `json:"launch"`
	DindRequested Setting[bool] `json:"dindRequested"`
	DindEffective Setting[bool] `json:"dindEffective"`
	// Azure is the project's tool request only (`sandbox.azure`). It is neither
	// host consent nor resolved access: the launcher decides on its own whether to
	// stage credentials, and needs the host grant for that.
	Azure Setting[bool] `json:"azure"`
	// AzureConsent is the host's consent, recorded apart from the request. It is
	// always off, because setup does not read the host grant yet.
	AzureConsent Setting[bool] `json:"azureConsent"`
	// AzureEffective is the resolved access: off whatever the request says, with
	// the limitation reported. Off here is not launch behaviour.
	AzureEffective Setting[bool] `json:"azureEffective"`
	// Dockerfile is the proposed action for .cenci/Dockerfile and Image the image
	// the launcher selects: by whether the file exists, never by Enabled.
	Dockerfile Setting[DockerfileAction] `json:"dockerfile"`
	Image      Setting[ImageChoice]      `json:"image"`
}

// Activation is local runner activation.
type Activation struct {
	Loop Setting[bool] `json:"loop"`
}

// Grants are the access categories a setup could widen. Each equals the
// existing or explicit value and is never wider.
type Grants struct {
	CloudAccess          Setting[bool] `json:"cloudAccess"`
	PrivilegedContainers Setting[bool] `json:"privilegedContainers"`
	SharedCredentials    Setting[bool] `json:"sharedCredentials"`
	ExternalPlugins      Setting[bool] `json:"externalPlugins"`
	UnattendedWrites     Setting[bool] `json:"unattendedWrites"`
	BroaderTrust         Setting[bool] `json:"broaderTrust"`
}

// Refinement is the refinement part of a resolution.
type Refinement struct {
	ConfirmBeforeApply Setting[bool]   `json:"confirmBeforeApply"`
	Automerge          Setting[string] `json:"automerge"`
}

// Resolution is the recommended setup.
type Resolution struct {
	Role           Setting[string]   `json:"role"`
	Enrolled       bool              `json:"enrolled"`
	ProposeEnroll  bool              `json:"proposeEnroll"`
	Mode           Setting[string]   `json:"mode"`
	Agent          Setting[string]   `json:"agent"`
	PlanAgent      Setting[string]   `json:"planAgent"`
	ImplementAgent Setting[string]   `json:"implementAgent"`
	Runtime        Setting[string]   `json:"runtime"`
	Session        Setting[string]   `json:"session"`
	Model          Setting[string]   `json:"model"`
	HostCapacity   Setting[int]      `json:"hostCapacity"`
	RepoCapacity   Setting[*int]     `json:"repoCapacity"`
	Components     Setting[[]string] `json:"components"`
	AgentLimits    Setting[string]   `json:"agentLimits"`
	BudgetFloors   Setting[string]   `json:"budgetFloors"`
	Gates          Setting[[]string] `json:"gates"`
	Sandbox        Sandbox           `json:"sandbox"`
	Activation     Activation        `json:"activation"`
	RepoPolicy     RepoPolicy        `json:"repoPolicy"`
	TicketGrants   string            `json:"ticketGrants"`
	PRChecks       string            `json:"prChecks"`
	Grants         Grants            `json:"grants"`
	Automerge      Setting[bool]     `json:"automerge"`
	Refinement     Refinement        `json:"refinement"`
	Diagnostics    []Diagnostic      `json:"diagnostics"`
}

// Blocked reports whether any diagnostic blocks apply.
func (r Resolution) Blocked() bool {
	for _, d := range r.Diagnostics {
		if d.Blocking {
			return true
		}
	}
	return false
}

// newDiagnostic builds a diagnostic whose blocking flag follows its code.
func newDiagnostic(code DiagnosticCode, key string, scope Scope) Diagnostic {
	return Diagnostic{Code: code, Key: key, Scope: scope, Blocking: blocksApply(code)}
}

// blocksApply is default-deny: only the codes named here let apply proceed.
func blocksApply(code DiagnosticCode) bool {
	switch code {
	case DiagScopeConflict, DiagLegacyRedundant, DiagLegacyConflict, DiagDefaultAgentConflict:
		return false
	case DiagMalformed, DiagUnreadable, DiagDuplicate, DiagInvalidInput:
		return true
	default:
		return true
	}
}

// variantDiags reports each key of obj that matches a known key only after case
// folding. encoding/json would accept such a key for a struct field, and a reader
// that looks the exact key up would miss it, so it is malformed, never absent.
func variantDiags(obj map[string]json.RawMessage, scope Scope, prefix string, known ...string) []Diagnostic {
	out := make([]Diagnostic, 0)
	for key := range obj {
		for _, k := range known {
			if key != k && strings.EqualFold(key, k) {
				out = append(out, newDiagnostic(DiagMalformed, prefix+k, scope))
			}
		}
	}
	return out
}

// asObject decodes a JSON object. A null, array or scalar is not an object.
func asObject(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, false
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return nil, false
	}
	return obj, true
}

func asArray(raw json.RawMessage) ([]json.RawMessage, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, false
	}
	var list []json.RawMessage
	if err := json.Unmarshal(trimmed, &list); err != nil {
		return nil, false
	}
	return list, true
}

// asBool reads a boolean. A null is not a boolean: json.Unmarshal would leave a
// bool at false for it without an error.
func asBool(raw json.RawMessage) (bool, bool) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return false, false
	}
	b, ok := v.(bool)
	return b, ok
}

func asString(raw json.RawMessage) (string, bool) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

// asCount reads an integer >= 0.
func asCount(raw json.RawMessage) (int, bool) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return 0, false
	}
	f, ok := v.(float64)
	if !ok || f < 0 || f > math.MaxInt32 || f != math.Trunc(f) {
		return 0, false
	}
	return int(f), true
}

func asStringList(raw json.RawMessage) ([]string, bool) {
	items, ok := asArray(raw)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		s, ok := asString(item)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

// canonicalObject re-encodes a JSON object with sorted keys and no spacing, so
// member order and whitespace in the input never change the resolution.
func canonicalObject(raw []byte) (string, bool) {
	if _, ok := asObject(raw); !ok {
		return "", false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v map[string]any
	if err := dec.Decode(&v); err != nil {
		return "", false
	}
	out, err := json.Marshal(v)
	if err != nil {
		return "", false
	}
	return string(out), true
}

func setting[T any](value T, source Source) Setting[T] {
	return Setting[T]{Value: value, Source: source}
}

func sortedCopy(in []string) []string {
	out := make([]string, 0, len(in))
	out = append(out, in...)
	slices.Sort(out)
	return out
}

// Top-level keys the repository and host files may hold, for the case-variant
// check. A key in the other scope's list is a scope conflict, not unknown.
var (
	repoTopKeys = []string{
		"sandbox", "sandboxEnabled", "gateCommand", "buildCommand", "testCommand", "lintCommand",
		"refinement", "planning", "automerge", "dispatch", "defaultAgent", "sandboxEnv", "remoteControl", "agents",
	}
	hostTopKeys = []string{
		"dispatch", "automerge", "sandboxEnv", "defaultAgent", "agents", "sandbox", "planning", "remoteControl",
		"gateCommand", "refinement", "workflowAgents",
	}
	hostDispatchKeys = []string{
		"model", "concurrencyCap", "loopEnabled", "planRefined", "agentLimits", "agentBudgetFloors", "defaultAgent",
	}
	// gateKeys are the repository commands that count as existing gates, in the
	// order they run.
	gateKeys = []string{"gateCommand", "buildCommand", "testCommand", "lintCommand"}
)

type resolver struct {
	in    Inputs
	diags []Diagnostic
}

func (r *resolver) add(code DiagnosticCode, key string, scope Scope) {
	r.diags = append(r.diags, newDiagnostic(code, key, scope))
}

func (r *resolver) addAll(ds []Diagnostic) { r.diags = append(r.diags, ds...) }

// object reads a nested object member. A missing member is an empty object; a
// member of another type is malformed and also reads as empty, with ok false.
func (r *resolver) object(parent map[string]json.RawMessage, name, diagKey string, scope Scope) (map[string]json.RawMessage, bool) {
	raw, has := parent[name]
	if !has {
		return nil, true
	}
	obj, ok := asObject(raw)
	if !ok {
		r.add(DiagMalformed, diagKey, scope)
		return nil, false
	}
	return obj, true
}

// boolMember reads a boolean member. Absent reads as false from the default; a
// malformed member (a null included) reads as false from the default too, with
// ok false, and is never taken for an explicit value.
func (r *resolver) boolMember(obj map[string]json.RawMessage, name, diagKey string, scope Scope) (Setting[bool], bool) {
	raw, has := obj[name]
	if !has {
		return setting(false, SourceDefault), true
	}
	v, ok := asBool(raw)
	if !ok {
		r.add(DiagMalformed, diagKey, scope)
		return setting(false, SourceDefault), false
	}
	return setting(v, SourceExisting), true
}

// choice reads a string member that must be one of allowed. The value is empty for
// an absent or a malformed member; ok is false only for a malformed one.
func (r *resolver) choice(obj map[string]json.RawMessage, name, diagKey string, scope Scope, allowed func(string) bool) (value string, ok bool) {
	raw, has := obj[name]
	if !has {
		return "", true
	}
	s, isString := asString(raw)
	if !isString || !allowed(s) {
		r.add(DiagMalformed, diagKey, scope)
		return "", false
	}
	return s, true
}

// enrollment is the host's record for the repository, or why it cannot be read.
type enrollment struct {
	dispatch  map[string]json.RawMessage
	entry     map[string]json.RawMessage // set only when exactly one entry matches
	count     int
	untrusted bool
	mode      string // empty: the entry has no mode
	agent     string
	plan      string
	implement string
}

// isNull reports a JSON null, which localmode.Load accepts and skips wherever an
// enrollment entry or its repo name is expected.
func isNull(raw json.RawMessage) bool { return string(bytes.TrimSpace(raw)) == "null" }

// entryMatches reports whether an enrollment entry names the repository, through
// its exact `repo` key or a case-variant of it. malformed reports a `repo` member
// that is neither a string nor null: localmode.Load refuses the whole file for it.
func entryMatches(obj map[string]json.RawMessage, want string) (match, malformed bool) {
	for key, raw := range obj {
		if !strings.EqualFold(key, "repo") || isNull(raw) {
			continue
		}
		s, ok := asString(raw)
		if !ok {
			malformed = true
			continue
		}
		if strings.EqualFold(strings.TrimSpace(s), want) {
			match = true
		}
	}
	return match, malformed
}

func (r *resolver) enroll(host map[string]json.RawMessage, hostOK bool) enrollment {
	e := enrollment{untrusted: !hostOK}
	// A caller that cannot name the repository cannot tell whether it is enrolled.
	want := strings.TrimSpace(r.in.RepoName)
	if want == "" {
		r.add(DiagInvalidInput, "repoName", ScopeExplicit)
		e.untrusted = true
	}
	if vs := variantDiags(host, ScopeHost, "", "dispatch"); len(vs) > 0 {
		r.addAll(vs)
		e.untrusted = true
	}
	disp, ok := r.object(host, "dispatch", "dispatch", ScopeHost)
	if !ok {
		e.untrusted = true
	}
	e.dispatch = disp
	r.addAll(variantDiags(disp, ScopeHost, "dispatch.", hostDispatchKeys...))
	if vs := variantDiags(disp, ScopeHost, "dispatch.", "repos"); len(vs) > 0 {
		r.addAll(vs)
		e.untrusted = true
	}

	reposRaw, has := disp["repos"]
	if !has {
		return e
	}
	repos, isArray := asArray(reposRaw)
	if !isArray {
		r.add(DiagMalformed, "dispatch.repos", ScopeHost)
		e.untrusted = true
		return e
	}

	var last map[string]json.RawMessage
	for _, item := range repos {
		if isNull(item) {
			continue
		}
		obj, ok := asObject(item)
		if !ok {
			r.add(DiagMalformed, "dispatch.repos[]", ScopeHost)
			e.untrusted = true
			continue
		}
		match, malformed := entryMatches(obj, want)
		if vs := variantDiags(obj, ScopeHost, "dispatch.repos[].", "repo"); len(vs) > 0 {
			r.addAll(vs)
			e.untrusted = true
		}
		if malformed {
			r.add(DiagMalformed, "dispatch.repos[].repo", ScopeHost)
			e.untrusted = true
		}
		if !match || want == "" {
			continue
		}
		e.count++
		last = obj
	}
	switch {
	case e.count > 1:
		r.add(DiagDuplicate, "dispatch.repos[]", ScopeHost)
		e.untrusted = true
	case e.count == 1:
		e.entry = last
		r.readEntry(&e)
	}
	return e
}

// readEntry reads the one matching entry. A field that decides delivery and is
// malformed makes the whole enrollment untrusted.
func (r *resolver) readEntry(e *enrollment) {
	const prefix = "dispatch.repos[]."
	r.addAll(variantDiags(e.entry, ScopeHost, prefix, "session", "concurrencyCap"))
	if vs := variantDiags(e.entry, ScopeHost, prefix, "mode", "agent", "planAgent", "implementAgent"); len(vs) > 0 {
		r.addAll(vs)
		e.untrusted = true
	}
	var ok bool
	if e.mode, ok = r.choice(e.entry, "mode", prefix+"mode", ScopeHost, ValidMode); !ok {
		e.untrusted = true
	}
	if e.agent, ok = r.choice(e.entry, "agent", prefix+"agent", ScopeHost, ValidAgent); !ok {
		e.untrusted = true
	}
	if e.plan, ok = r.choice(e.entry, "planAgent", prefix+"planAgent", ScopeHost, ValidAgent); !ok {
		e.untrusted = true
	}
	if e.implement, ok = r.choice(e.entry, "implementAgent", prefix+"implementAgent", ScopeHost, ValidAgent); !ok {
		e.untrusted = true
	}
}

// loadDocument decodes one config file. An absent file (nil) is an empty object.
func (r *resolver) loadDocument(raw []byte, diagKey string, scope Scope) (map[string]json.RawMessage, bool) {
	if raw == nil {
		return map[string]json.RawMessage{}, true
	}
	obj, ok := asObject(raw)
	if !ok {
		r.add(DiagMalformed, diagKey, scope)
		return map[string]json.RawMessage{}, false
	}
	return obj, true
}

func (r *resolver) loadRepo() map[string]json.RawMessage {
	if r.in.Repo == nil && r.in.RepoLegacy != nil {
		obj, _ := r.loadDocument(r.in.RepoLegacy, "legacyRepo", ScopeRepo)
		return obj
	}
	obj, _ := r.loadDocument(r.in.Repo, "repo", ScopeRepo)
	return obj
}

func (r *resolver) loadHost() (map[string]json.RawMessage, bool) {
	if r.in.HostUnreadable {
		r.add(DiagUnreadable, "host", ScopeHost)
		return map[string]json.RawMessage{}, false
	}
	return r.loadDocument(r.in.Host, "host", ScopeHost)
}

// checkRepoScope reports host-owned keys found in the repository config. They
// are never read, so they cannot take effect.
func (r *resolver) checkRepoScope(repo map[string]json.RawMessage) {
	r.addAll(variantDiags(repo, ScopeRepo, "", repoTopKeys...))
	conflict := func(key string) { r.add(DiagScopeConflict, key, ScopeRepo) }
	for _, key := range []string{"dispatch", "defaultAgent", "sandboxEnv", "remoteControl"} {
		if _, has := repo[key]; has {
			conflict(key)
		}
	}
	for _, member := range [][2]string{{"automerge", "enabled"}, {"planning", "attended"}} {
		if raw, has := repo[member[0]]; has {
			if obj, ok := asObject(raw); ok {
				if _, has := obj[member[1]]; has {
					conflict(member[0] + "." + member[1])
				}
			}
		}
	}
}

// checkHostScope reports repository-owned keys found in the host config.
func (r *resolver) checkHostScope(host map[string]json.RawMessage) {
	r.addAll(variantDiags(host, ScopeHost, "", hostTopKeys...))
	for _, key := range []string{"gateCommand", "buildCommand", "testCommand", "lintCommand", "stack", "refinement"} {
		if _, has := host[key]; has {
			r.add(DiagScopeConflict, key, ScopeHost)
		}
	}
	if raw, has := host["planning"]; has {
		if obj, ok := asObject(raw); ok {
			if _, has := obj["autonomy"]; has {
				r.add(DiagScopeConflict, "planning.autonomy", ScopeHost)
			}
		}
	}
	// The host `sandbox` key is the run default, a boolean. The repository's
	// sandbox block never takes effect from here.
	if raw, has := host["sandbox"]; has {
		if _, ok := asBool(raw); !ok {
			r.add(DiagMalformed, "sandbox", ScopeHost)
		}
	}
}

func (r *resolver) mode(e enrollment) Setting[string] {
	o := r.in.Overrides.Mode
	switch {
	case o != "" && !ValidMode(o):
		r.add(DiagInvalidInput, "mode", ScopeExplicit)
		return Setting[string]{Value: ModeOff, Source: SourceExplicit, Note: "invalid mode: delivery stays off"}
	case e.untrusted:
		source := SourceDefault
		if e.count > 0 {
			source = SourceExisting
		}
		return Setting[string]{Value: ModeOff, Source: source, Note: "enrollment cannot be trusted: delivery stays off"}
	case o != "":
		return setting(o, SourceExplicit)
	case e.count == 1 && e.mode != "":
		return setting(e.mode, SourceExisting)
	case e.count == 1:
		return Setting[string]{Value: UnsetEnrollmentMode, Source: SourceExisting, Note: "enrollment has no mode: kept as it is"}
	default:
		return setting(ModePROnly, SourceDefault)
	}
}

// stageAgent resolves the plan or implement agent: explicit, then the entry,
// then inherit. An invalid explicit value is reported and ignored.
func (r *resolver) stageAgent(explicit, existing, diagKey string) Setting[string] {
	if explicit != "" {
		if ValidStageAgent(explicit) {
			return setting(explicit, SourceExplicit)
		}
		r.add(DiagInvalidInput, diagKey, ScopeExplicit)
	}
	if existing != "" {
		return setting(existing, SourceExisting)
	}
	return setting(DefaultStageAgent, SourceDefault)
}

// agent resolves the client: explicit, the enrollment, dispatch.defaultAgent, the
// host defaultAgent, then claude. The host run config's defaultAgent is read here
// although dispatch reads only its own key.
func (r *resolver) agent(host map[string]json.RawMessage, e enrollment) Setting[string] {
	dispatchAgent, _ := r.choice(e.dispatch, "defaultAgent", "dispatch.defaultAgent", ScopeHost, ValidAgent)
	hostAgent, _ := r.choice(host, "defaultAgent", "defaultAgent", ScopeHost, ValidAgent)
	if dispatchAgent != "" && hostAgent != "" && dispatchAgent != hostAgent {
		r.add(DiagDefaultAgentConflict, "defaultAgent", ScopeHost)
	}

	if o := r.in.Overrides.Agent; o != "" {
		if ValidAgent(o) {
			return setting(o, SourceExplicit)
		}
		r.add(DiagInvalidInput, "agent", ScopeExplicit)
	}
	switch {
	case e.agent != "":
		return setting(e.agent, SourceExisting)
	case dispatchAgent != "":
		return setting(dispatchAgent, SourceExisting)
	case hostAgent != "":
		return setting(hostAgent, SourceExisting)
	default:
		return setting(DefaultAgent, SourceDefault)
	}
}

func (r *resolver) runtime() Setting[string] {
	herdr := r.in.Facts.Herdr
	if o := r.in.Overrides.Runtime; o != "" {
		if o == RuntimeTmux || o == RuntimeHerdr {
			return Setting[string]{Value: o, Source: SourceExplicit, Verified: o == RuntimeHerdr && herdr}
		}
		r.add(DiagInvalidInput, "runtime", ScopeExplicit)
	}
	if herdr {
		return Setting[string]{
			Value: RuntimeHerdr, Source: SourceDefault, Verified: true,
			Note: "recommended; `cenci run --backend` defaults to herdr",
		}
	}
	return Setting[string]{
		Value: RuntimeTmux, Source: SourceDefault,
		Note: "the recommended runtime could not be verified",
	}
}

func (r *resolver) session(e enrollment) Setting[string] {
	existing := ""
	if raw, has := e.entry["session"]; has {
		if s, ok := asString(raw); ok {
			existing = strings.TrimSpace(s)
		} else {
			r.add(DiagMalformed, "dispatch.repos[].session", ScopeHost)
		}
	}
	switch o := strings.TrimSpace(r.in.Overrides.Session); {
	case o != "":
		return setting(o, SourceExplicit)
	case existing != "":
		return setting(existing, SourceExisting)
	default:
		return setting(DefaultSession, SourceDefault)
	}
}

func (r *resolver) model(host map[string]json.RawMessage, e enrollment, agent string) Setting[string] {
	fromDispatch := ""
	if raw, has := e.dispatch["model"]; has {
		if s, ok := asString(raw); ok {
			fromDispatch = strings.TrimSpace(s)
		} else {
			r.add(DiagMalformed, "dispatch.model", ScopeHost)
		}
	}
	fromAgent := ""
	if agents, ok := r.object(host, "agents", "agents", ScopeHost); ok {
		r.addAll(variantDiags(agents, ScopeHost, "agents.", AgentClaude, AgentCodex))
		if raw, has := agents[agent]; has {
			block, isObject := asObject(raw)
			r.addAll(variantDiags(block, ScopeHost, "agents.", "model"))
			if !isObject {
				r.add(DiagMalformed, "agents.model", ScopeHost)
			} else if member, has := block["model"]; has {
				if s, ok := asString(member); ok {
					fromAgent = strings.TrimSpace(s)
				} else {
					r.add(DiagMalformed, "agents.model", ScopeHost)
				}
			}
		}
	}
	switch o := strings.TrimSpace(r.in.Overrides.Model); {
	case o != "":
		return setting(o, SourceExplicit)
	case fromDispatch != "":
		return setting(fromDispatch, SourceExisting)
	case fromAgent != "":
		return setting(fromAgent, SourceExisting)
	default:
		return setting("", SourceDefault)
	}
}

// objectMember reads a host object member as canonical JSON text.
func (r *resolver) objectMember(parent map[string]json.RawMessage, name, diagKey string) Setting[string] {
	raw, has := parent[name]
	if !has {
		return setting("", SourceDefault)
	}
	text, ok := canonicalObject(raw)
	if !ok {
		r.add(DiagMalformed, diagKey, ScopeHost)
		return setting("", SourceDefault)
	}
	return setting(text, SourceExisting)
}

func (r *resolver) agentLimits(e enrollment) Setting[string] {
	existing := r.objectMember(e.dispatch, "agentLimits", "dispatch.agentLimits")
	if o := r.in.Overrides.AgentLimits; o != "" {
		if text, ok := canonicalObject([]byte(o)); ok {
			return setting(text, SourceExplicit)
		}
		r.add(DiagInvalidInput, "agentLimits", ScopeExplicit)
	}
	return existing
}

func (r *resolver) hostCapacity(e enrollment) Setting[int] {
	if raw, has := e.dispatch["concurrencyCap"]; has {
		if n, ok := asCount(raw); ok {
			return setting(n, SourceExisting)
		}
		r.add(DiagMalformed, "dispatch.concurrencyCap", ScopeHost)
	}
	return setting(DefaultHostCapacity, SourceDefault)
}

func (r *resolver) repoCapacity(e enrollment) Setting[*int] {
	existing := setting[*int](nil, SourceDefault)
	if raw, has := e.entry["concurrencyCap"]; has {
		if n, ok := asCount(raw); ok {
			existing = setting(&n, SourceExisting)
		} else {
			r.add(DiagMalformed, "dispatch.repos[].concurrencyCap", ScopeHost)
		}
	}
	if o := r.in.Overrides.RepoCapacity; o != nil {
		if *o >= 0 {
			n := *o
			return setting(&n, SourceExplicit)
		}
		r.add(DiagInvalidInput, "repoCapacity", ScopeExplicit)
	}
	return existing
}

func (r *resolver) components(sandbox map[string]json.RawMessage) Setting[[]string] {
	existing := setting(sortedCopy(defaultComponents), SourceDefault)
	if raw, has := sandbox["plugins"]; has {
		if list, ok := asStringList(raw); ok {
			existing = setting(sortedCopy(list), SourceExisting)
		} else {
			r.add(DiagMalformed, "sandbox.plugins", ScopeRepo)
		}
	}
	if o := r.in.Overrides.Components; o != nil {
		return setting(sortedCopy(o), SourceExplicit)
	}
	return existing
}

// gates prefers the repository's existing commands, then the detected gates. The
// order is the order they run, so it is not sorted.
func (r *resolver) gates(repo map[string]json.RawMessage) Setting[[]string] {
	existing := make([]string, 0, len(gateKeys))
	for _, key := range gateKeys {
		raw, has := repo[key]
		if !has {
			continue
		}
		s, ok := asString(raw)
		if !ok {
			r.add(DiagMalformed, key, ScopeRepo)
			continue
		}
		if s = strings.TrimSpace(s); s != "" {
			existing = append(existing, s)
		}
	}
	if len(existing) > 0 {
		return setting(existing, SourceExisting)
	}
	detected := make([]string, 0, len(r.in.Detection.Gates))
	for _, gate := range r.in.Detection.Gates {
		if gate = strings.TrimSpace(gate); gate != "" {
			detected = append(detected, gate)
		}
	}
	if len(detected) > 0 {
		return setting(detected, SourceDetected)
	}
	return setting(detected, SourceDefault)
}

// dindEffective is the host-effective nested Docker value. Detection can only
// turn the requested value off: nothing detected ever turns it on. It needs the
// sysbox runtime and Docker both verified; an unverified Docker is reported in the
// note, not read as a verified host.
//
// held is a fixed note when the host cannot be trusted to run it (an observer, an
// unreadable or malformed host config, an enrollment that cannot be trusted); it
// is empty otherwise.
func dindEffective(requested Setting[bool], f Facts, held string) Setting[bool] {
	eff := Setting[bool]{Source: requested.Source}
	if !requested.Value {
		return eff
	}
	switch {
	case held != "":
		eff.Note = held
	case f.OS == OSDarwin:
		eff.Note = "nested Docker is off on darwin"
	case f.OS != OSLinux:
		eff.Note = "the host OS could not be verified: nested Docker stays off"
	case !f.Sysbox:
		eff.Note = "the sysbox runtime could not be verified: nested Docker stays off"
	case !f.Docker:
		eff.Note = "Docker could not be verified: nested Docker stays off"
	default:
		eff.Value, eff.Verified = true, true
		return eff
	}
	eff.Source = SourceDetected
	return eff
}

func (r *resolver) sharedCredentials(host map[string]json.RawMessage) Setting[bool] {
	env, ok := r.object(host, "sandboxEnv", "sandboxEnv", ScopeHost)
	if !ok {
		return setting(false, SourceDefault)
	}
	r.addAll(variantDiags(env, ScopeHost, "sandboxEnv.", "forward"))
	raw, has := env["forward"]
	if !has {
		return setting(false, SourceDefault)
	}
	list, ok := asStringList(raw)
	if !ok {
		r.add(DiagMalformed, "sandboxEnv.forward", ScopeHost)
		return setting(false, SourceDefault)
	}
	return setting(len(list) > 0, SourceExisting)
}

func (r *resolver) resolve() Resolution {
	in := r.in
	repo := r.loadRepo()
	host, hostOK := r.loadHost()
	r.checkRepoScope(repo)
	r.checkHostScope(host)
	e := r.enroll(host, hostOK)
	if raw, ok := host["workflowAgents"]; ok {
		var agents WorkflowAgents
		if err := json.Unmarshal(raw, &agents); err != nil {
			r.add(DiagMalformed, "workflowAgents", ScopeHost)
		} else {
			if e.plan == "" {
				e.plan = agents["plan"]
			}
			if e.implement == "" {
				e.implement = agents["implement"]
			}
		}
	}

	out := Resolution{
		Enrolled:     e.count > 0,
		RepoPolicy:   in.Facts.RepoPolicy,
		TicketGrants: TicketGrantRequired,
		PRChecks:     PRChecksRequired,
	}
	observer := !e.untrusted && !out.Enrolled && in.Facts.SwiftBarPlugin && !in.Overrides.Enroll
	out.ProposeEnroll = !e.untrusted && !out.Enrolled && !observer
	switch {
	case out.Enrolled:
		out.Role = setting(RoleRunner, SourceExisting)
	case in.Overrides.Enroll:
		out.Role = setting(RoleRunner, SourceExplicit)
	case observer:
		out.Role = Setting[string]{Value: RoleObserver, Source: SourceDetected, Note: "SwiftBar plugin detected and the repository is not enrolled"}
	default:
		out.Role = setting(RoleRunner, SourceDefault)
	}

	out.Mode = r.mode(e)
	out.Agent = r.agent(host, e)
	out.PlanAgent = r.stageAgent(in.Overrides.PlanAgent, e.plan, "planAgent")
	out.ImplementAgent = r.stageAgent(in.Overrides.ImplementAgent, e.implement, "implementAgent")
	out.Runtime = r.runtime()
	out.Session = r.session(e)
	out.Model = r.model(host, e, out.Agent.Value)
	out.HostCapacity = r.hostCapacity(e)
	out.RepoCapacity = r.repoCapacity(e)
	out.AgentLimits = r.agentLimits(e)
	out.BudgetFloors = r.objectMember(e.dispatch, "agentBudgetFloors", "dispatch.agentBudgetFloors")
	out.Gates = r.gates(repo)

	sandbox, _ := r.object(repo, "sandbox", "sandbox", ScopeRepo)
	r.addAll(variantDiags(sandbox, ScopeRepo, "sandbox.", "enabled", "dind", "azure", "plugins"))
	enabled, legacyDiags := MapLegacy(repo)
	r.addAll(legacyDiags)
	out.Sandbox.Enabled = setting(enabled, SourceDefault)
	if enabled != TriAbsent {
		out.Sandbox.Enabled.Source = SourceExisting
	}
	out.Sandbox.Launch = setting(LaunchInSandbox(nil), SourceDefault)
	if in.Overrides.NoSandbox {
		out.Sandbox.Launch = setting(false, SourceExplicit)
	}
	out.Sandbox.DindRequested, _ = r.boolMember(sandbox, "dind", "sandbox.dind", ScopeRepo)
	dindHeld := ""
	switch {
	case observer:
		dindHeld = "observer host: nested Docker stays off"
	case e.untrusted:
		dindHeld = "host configuration cannot be trusted: nested Docker stays off"
	}
	out.Sandbox.DindEffective = dindEffective(out.Sandbox.DindRequested, in.Facts, dindHeld)
	out.Sandbox.Azure, _ = r.boolMember(sandbox, "azure", "sandbox.azure", ScopeRepo)
	out.Sandbox.AzureConsent, out.Sandbox.AzureEffective = azureAccess(out.Sandbox.Azure)
	out.Sandbox.Dockerfile, out.Sandbox.Image = decideDockerfile(out.Sandbox.Enabled, in.Facts.Dockerfile)
	out.Components = r.components(sandbox)

	dispatch := e.dispatch
	out.Activation.Loop, _ = r.boolMember(dispatch, "loopEnabled", "dispatch.loopEnabled", ScopeHost)
	automerge, _ := r.object(host, "automerge", "automerge", ScopeHost)
	r.addAll(variantDiags(automerge, ScopeHost, "automerge.", "enabled"))
	out.Automerge, _ = r.boolMember(automerge, "enabled", "automerge.enabled", ScopeHost)

	refinement, _ := r.object(repo, "refinement", "refinement", ScopeRepo)
	r.addAll(variantDiags(refinement, ScopeRepo, "refinement.", "autonomy", "confirmBeforeApply", "automerge"))
	var confirmOK bool
	out.Refinement.ConfirmBeforeApply, confirmOK = r.boolMember(refinement, "confirmBeforeApply", "refinement.confirmBeforeApply", ScopeRepo)
	if !confirmOK {
		out.Refinement.ConfirmBeforeApply = Setting[bool]{Value: true, Source: SourceDefault, Note: "malformed: confirmation stays on"}
	}
	refineAutomerge, _ := r.choice(refinement, "automerge", "refinement.automerge", ScopeRepo, func(s string) bool {
		return s == RefinementAutomergeOff || s == RefinementAutomergeEligible
	})
	out.Refinement.Automerge = setting(RefinementAutomergeOff, SourceDefault)
	if refineAutomerge != "" {
		out.Refinement.Automerge = setting(refineAutomerge, SourceExisting)
	}

	out.Grants.CloudAccess = out.Sandbox.Azure
	out.Grants.PrivilegedContainers = out.Sandbox.DindRequested
	out.Grants.SharedCredentials = r.sharedCredentials(host)
	out.Grants.ExternalPlugins = setting(false, SourceDefault)
	if in.Overrides.InheritHostPlugins {
		out.Grants.ExternalPlugins = setting(true, SourceExplicit)
	}
	out.Grants.UnattendedWrites, _ = r.boolMember(dispatch, "planRefined", "dispatch.planRefined", ScopeHost)
	out.Grants.BroaderTrust = setting(out.Refinement.Automerge.Value == RefinementAutomergeEligible, out.Refinement.Automerge.Source)

	// Narrowing only: an enrollment that cannot be trusted, or an observer host,
	// never runs the loop or writes unattended.
	off := func(s *Setting[bool], note string) {
		if s.Value {
			*s = Setting[bool]{Source: SourceDetected, Note: note}
		}
	}
	if e.untrusted {
		off(&out.Activation.Loop, "enrollment cannot be trusted")
		off(&out.Grants.UnattendedWrites, "enrollment cannot be trusted")
		off(&out.Automerge, "enrollment cannot be trusted")
	}
	if observer {
		off(&out.Activation.Loop, "observer host")
	}

	out.Diagnostics = r.sortedDiagnostics()
	return out
}

func (r *resolver) sortedDiagnostics() []Diagnostic {
	out := make([]Diagnostic, 0, len(r.diags))
	out = append(out, r.diags...)
	slices.SortFunc(out, func(a, b Diagnostic) int {
		return cmp.Or(cmp.Compare(a.Key, b.Key), cmp.Compare(a.Scope, b.Scope), cmp.Compare(a.Code, b.Code))
	})
	return slices.Compact(out)
}

// Resolve returns the recommended setup for the inputs. It is pure: it reads no
// file and starts nothing, and the same inputs always give the same resolution.
func Resolve(in Inputs) Resolution {
	r := resolver{in: in, diags: make([]Diagnostic, 0)}
	return r.resolve()
}
