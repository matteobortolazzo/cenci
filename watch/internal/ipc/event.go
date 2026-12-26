package ipc

import (
	"encoding/json"
	"time"
)

// HookEvent represents an agent hook event delivered via cenci notify.
type HookEvent struct {
	EventType        string `json:"event_type"`                   // hook_event_name from stdin
	SessionID        string `json:"session_id"`                   // agent session ID
	Agent            string `json:"agent,omitempty"`              // claude, codex, opencode, or empty when unknown
	TmuxPane         string `json:"tmux_pane"`                    // $TMUX_PANE (e.g. %5)
	TmuxSocket       string `json:"tmux_socket,omitempty"`        // first field of $TMUX; the daemon validates it at ingest
	TmuxServerPID    string `json:"tmux_server_pid,omitempty"`    // second field of $TMUX, the tmux server pid; the daemon validates its shape at ingest (#1529)
	NotificationType string `json:"notification_type,omitempty"`  // Notification events only
	ToolName         string `json:"tool_name,omitempty"`          // PreToolUse, PermissionRequest, PostToolUse events
	TaskName         string `json:"task_name,omitempty"`          // compact first-prompt label; raw prompt is never sent
	IsInterrupt      bool   `json:"is_interrupt,omitempty"`       // PostToolUseFailure: true if user pressed ESC
	AgentID          string `json:"agent_id,omitempty"`           // set when the hook fires inside a subagent (Task tool) call; empty for the main agent
	BackgroundWork   bool   `json:"background_work,omitempty"`    // Stop events: the turn ended with in-flight background work still registered (#698)
	SessionEndReason string `json:"session_end_reason,omitempty"` // SessionEnd events: reason enum (clear, resume, logout, prompt_input_exit, bypass_permissions_disabled, other) (#707)
	// BackgroundTasksActive means Stop reported active tasks, not just
	// scheduled wakeups. Silence cannot prove that these tasks completed.
	BackgroundTasksActive bool `json:"background_tasks_active,omitempty"`
	// Optional display hint for paneless main-agent hooks. The daemon checks
	// the pair at ingest and never broadcasts the endpoint fingerprint.
	HerdrTerminal string `json:"herdr_terminal,omitempty"`
	HerdrScope    string `json:"herdr_scope,omitempty"`
	// PostModelSwitch fields (#1179). Models, source and agent type are
	// validated by `cenci notify` and again by the daemon (the event socket also
	// receives events from containers); an invalid value is replaced by a
	// placeholder, never forwarded. ModelSwitchSource is set only for
	// PostModelSwitch, because SessionStart's own `source` means something else.
	FromModel         string `json:"from_model,omitempty"`
	ToModel           string `json:"to_model,omitempty"`
	ModelSwitchSource string `json:"model_switch_source,omitempty"` // "auto" marks Claude Code's own automatic switch (the flag fallback)
	AgentType         string `json:"agent_type,omitempty"`          // subagent type, only with AgentID on PostModelSwitch
	// AncestryPIDs is the hook's process chain, nearest first, as decimal pids
	// (#1530). AncestrySingleClient is true only when the nearest Codex ancestor
	// is not the shared app-server. Only pids and this one boolean cross IPC: no
	// command line ever does. The daemon validates both at ingest.
	AncestryPIDs         []string `json:"ancestry_pids,omitempty"`
	AncestrySingleClient bool     `json:"ancestry_single_client,omitempty"`
	Timestamp            string   `json:"timestamp"`
}

// SetHerdrHint adds a display hint to a fully assembled hook only when the
// event and its trailing newline still fit in the receiver's one-line frame.
func (e *HookEvent) SetHerdrHint(terminal, scope string) {
	e.HerdrTerminal, e.HerdrScope = terminal, scope
	if terminal != "" {
		if data, err := json.Marshal(e); err != nil || len(data) >= eventMaxBytes {
			e.HerdrTerminal, e.HerdrScope = "", ""
		}
	}
}

// pendingCloseKind is the "kind" discriminator value for a PendingClose
// message sent over the event socket (#522). Plain HookEvent lines carry no
// "kind" field at all, so an envelope with an empty/absent "kind" always
// routes to the pre-existing Events() channel — see event_receiver.go.
const pendingCloseKind = "pending-close"

// PendingClose is a fire-and-forget message `cenci close` sends to the
// daemon's event socket when it skips a matched window as busy
// (running/need-input, no --force). The daemon records it and kills the
// window itself once it observes the owning session's SessionEnd (#522).
type PendingClose struct {
	// PaneID identifies the original window throughout deferred shutdown.
	// Missing or malformed identities are rejected; indexes are display only.
	PaneID      string `json:"pane_id"`
	Session     string `json:"session"`
	WindowIndex string `json:"window_index"`
	WindowName  string `json:"window_name"`
	// Socket is the tmux server socket the window lives on (the window's
	// recorded WindowState.Socket). The daemon checks it at ingest with the same
	// trusted-socket check as a hook event's socket and treats a rejected value as
	// empty (the ambient server); it keys the registration by (socket, pane)
	// because pane ids repeat across servers (#1430). An older client sends none.
	Socket string `json:"socket,omitempty"`
}

// nativeMeasurementKind is the "kind" discriminator value for a native Claude
// measurement sent over the event socket (#1450). An older daemon routes the
// line to Events() as a HookEvent with no session_id and drops it.
const nativeMeasurementKind = "native-measurement"

// NativeMeasurement carries one measurement body, unvalidated: the per-field
// validation lives in internal/measurement so that a single bad field cannot
// fail the whole decode. Measurement is a JSON object.
type NativeMeasurement struct {
	Measurement json.RawMessage `json:"measurement"`
}

// armRequestKind is the "kind" discriminator value for a babysit-arm request
// sent over the event socket (#1094). It follows the pending-close precedent
// exactly: an absent/unknown "kind" still routes to the pre-existing
// Events() channel unchanged — see event_receiver.go.
const armRequestKind = "babysit-arm"

// ArmRequest is the in-container `cenci babysit`/`babysit stop` client's
// request to have the host daemon spawn (or verify) a supervisor on its
// behalf (#1094). PR/Repo are validated daemon-side before the request ever
// reaches the injectable spawn seam; Agent is validated against the same
// closed set `parseBabysitArgs` accepts. Interval and TmuxPane carry the
// arguments the host-side spawn (#1095's hostArmSpawn) needs. TmuxSocket is the
// tmux server socket TmuxPane lives on (#1431), omitted when empty so an
// unset socket keeps today's wire form; the daemon validates it on receipt.
//
// LaunchID is the sandbox launch's own CENCI_LAUNCH_ID (#1135), the identity the
// request is bound to. With a TmuxPane, the daemon accepts it only when it equals
// that pane's host-written @cenci-launch-id; with an empty one (a paneless
// launch, #1682), only when an Active refine-run record of Repo carries it. The
// host repo is resolved only from the container recorded on that pane or record.
// It is omitted when empty (a client outside a launched sandbox), which the
// daemon refuses. It is a bearer value inside the launch: the daemon never echoes
// it in a reply or a log line.
type ArmRequest struct {
	PR         string        `json:"pr"`
	Repo       string        `json:"repo"`
	Agent      string        `json:"agent"`
	Interval   time.Duration `json:"interval"`
	TmuxPane   string        `json:"tmux_pane"`
	TmuxSocket string        `json:"tmux_socket,omitempty"`
	LaunchID   string        `json:"launch_id,omitempty"`
}

// The structured outcomes of a forwarded arm (#1786), carried in
// ArmResponse.Outcome. "unknown" is deliberately not one of them: it is what the
// client concludes when no usable reply arrived, never something the daemon says.
const (
	ArmOutcomeConfirmed = "confirmed"
	ArmOutcomeDuplicate = "duplicate"
	ArmOutcomePending   = "pending"
	ArmOutcomeRefused   = "refused"
)

// ArmResponse is the daemon's single reply to an ArmRequest, written on the same
// connection before it closes (#1094). Reason is only meaningful when OK is
// false; the client relays it verbatim and never re-derives or re-words it.
//
// Outcome and Generation (#1786) say what became of the arm and which supervision
// record generation the daemon wrote for it. OK is true only for ArmOutcomeConfirmed
// and ArmOutcomeDuplicate, so a client that predates the outcome never reads a
// pending or refused arm as success. Both keys are omitted when empty: an old
// daemon sends neither, and a reply with OK true and no Outcome is read by a new
// client as pending, never as success. Generation is omitted when the daemon wrote
// no record.
type ArmResponse struct {
	OK         bool   `json:"ok"`
	Reason     string `json:"reason,omitempty"`
	Outcome    string `json:"outcome,omitempty"`
	Generation int64  `json:"generation,omitempty"`
}

// bindKind is the "kind" discriminator value for the `cenci bind` request to the
// host daemon (#1529). It reuses the babysit-arm envelope: one request line,
// exactly one reply line, then the daemon closes. An absent/unknown "kind"
// still routes to Events() unchanged -- see event_receiver.go. A daemon that
// predates the kind decodes the line as a HookEvent with no event_type, routes
// it to Events() and closes without a reply, which the client sees as no
// response.
const bindKind = "codex-bind"

// BindRequest asks the host daemon to pin the Codex session SessionID to the
// tmux pane the caller runs in (#1529). Every field crosses the container->host
// trust boundary and is validated daemon-side before it is used. TmuxSocket and
// TmuxServerPID are the first two fields of the caller's own $TMUX, omitted when
// empty; the daemon decides what a missing or untrusted value means.
type BindRequest struct {
	SessionID     string `json:"session_id"`
	TmuxPane      string `json:"tmux_pane"`
	TmuxSocket    string `json:"tmux_socket,omitempty"`
	TmuxServerPID string `json:"tmux_server_pid,omitempty"`
}

// BindResponse is the daemon's single ack-or-nack reply to a BindRequest.
// Reason is only meaningful when OK is false; the client relays it verbatim and
// never re-derives or re-words it. Pane is the pane id the daemon recorded, set
// on an ack only.
type BindResponse struct {
	OK     bool   `json:"ok"`
	Reason string `json:"reason,omitempty"`
	Pane   string `json:"pane,omitempty"`
}

// babysitStopKind and babysitStatusKind are the "kind" discriminator values
// for the in-container `cenci babysit stop` / `cenci babysit status` requests
// to the host daemon (#1390). They reuse the babysit-arm envelope: one request
// line, exactly one reply line, then the daemon closes. An absent/unknown
// "kind" still routes to Events() unchanged -- see event_receiver.go.
const (
	babysitStopKind   = "babysit-stop"
	babysitStatusKind = "babysit-status"
)

// BabysitStopRequest asks the host daemon to stop the supervisor for PR in
// Repo (#1390). PR and Repo cross the container->host trust boundary and are
// validated daemon-side before any host state is read or any process is
// signalled.
//
// TmuxPane, TmuxSocket and LaunchID are the launch identity the request is bound
// to (#1835), with ArmRequest's exact JSON tags and meaning: the sandbox launch's
// own CENCI_LAUNCH_ID, the pane it runs in and the tmux server socket that pane
// lives on. TmuxPane is always sent (an empty pane is "" on the wire, which the
// daemon reads as a paneless launch); TmuxSocket and LaunchID are omitted when
// empty. They are bearer values inside the launch: the daemon never echoes the
// launch ID in a reply or a log line.
type BabysitStopRequest struct {
	PR         string `json:"pr"`
	Repo       string `json:"repo"`
	TmuxPane   string `json:"tmux_pane"`
	TmuxSocket string `json:"tmux_socket,omitempty"`
	LaunchID   string `json:"launch_id,omitempty"`
}

// BabysitStopResponse is the daemon's single ack-or-nack reply to a
// BabysitStopRequest. Reason is only meaningful when OK is false; it carries
// no host path, PID or captured command output, and the client relays it
// verbatim.
type BabysitStopResponse struct {
	OK     bool   `json:"ok"`
	Reason string `json:"reason,omitempty"`
}

// BabysitStatusRequest asks the host daemon for the supervisor state of PR in
// Repo (#1390); the same trust-boundary rules and the same launch identity
// fields (#1835) as BabysitStopRequest apply.
type BabysitStatusRequest struct {
	PR         string `json:"pr"`
	Repo       string `json:"repo"`
	TmuxPane   string `json:"tmux_pane"`
	TmuxSocket string `json:"tmux_socket,omitempty"`
	LaunchID   string `json:"launch_id,omitempty"`
}

// BabysitStatus is the machine-readable supervisor summary `cenci babysit
// status <pr>` prints as one JSON object (#1390). It deliberately carries no
// filesystem path. SupervisorLive is true only for a recorded, verified
// supervisor process (PID > 0 and owned) -- a needs-input or arming state
// with no process is not live.
//
// Activity (#1469) is what the supervisor is doing right now, derived from its
// persisted state with this precedence: "needs-input" (the status needs-input),
// then "repairing" (a live repair worker), then "waiting-for-capacity" (a live
// capacity wait), then "monitoring". The existing keys keep their meaning.
//
// HoldReason and HoldDetail (#1711, #1713) are set only while the supervisor records
// a hold -- the `launch target missing` hold, or the reason it is waiting (a
// merge-repair cause, a capacity refusal, a needs-input cause) -- and are omitted
// otherwise, so the JSON of a state with no hold is byte-identical to what it was.
// The launch-target HoldDetail names the recorded tmux session, its socket path and
// the recovery command; it is a host path, so the daemon clears that one before
// relaying a status into a sandbox (HoldReason stays) and only the host CLI prints
// it. Every other hold's detail is path-free text and is relayed.
//
// NextCheckAt (#1713) is when the supervisor's next scheduled check runs. It is set
// only while SupervisorLive (a state with no live supervisor has no schedule) and
// omitted otherwise: omitzero, because omitempty never omits a zero time.Time.
//
// Supervision (#1739) is the host supervision record's state for the PR: the
// arm's outcome so far, kept apart from the supervisor's own state file so a
// requested, pending or refused arm is reported before any state file exists; a
// requested, pending or confirmed record that is no longer live reads "stale". It
// is omitted when there is no record, so the JSON of a status with no record is
// byte-identical to what it was. Like every other key it carries no path.
type BabysitStatus struct {
	PR                  int       `json:"pr"`
	Repo                string    `json:"repo"`
	Status              string    `json:"status"`
	CIFixAttempts       int       `json:"ciFixAttempts"`
	ConflictFixAttempts int       `json:"conflictFixAttempts"`
	FixCap              int       `json:"fixCap"`
	SupervisorLive      bool      `json:"supervisorLive"`
	Activity            string    `json:"activity"`
	HoldReason          string    `json:"holdReason,omitempty"`
	HoldDetail          string    `json:"holdDetail,omitempty"`
	NextCheckAt         time.Time `json:"nextCheckAt,omitzero"`

	Supervision *BabysitSupervision `json:"supervision,omitempty"`
}

// BabysitSupervision is the `supervision` key of BabysitStatus (#1739). State is
// one of the record's five states (requested, pending, confirmed, refused,
// stopped) or one of two reported-only values: "unreadable" for a record that
// could not be read (generation 0), and "stale" (#1798) for a requested, pending
// or confirmed record whose process is gone or whose arming grace expired (the
// generation is kept). Reason is a fixed, path-free explanation, set only for
// refused, unreadable and stale.
type BabysitSupervision struct {
	State      string `json:"state"`
	Generation int64  `json:"generation"`
	Reason     string `json:"reason,omitempty"`
}

// BabysitStatusResponse is the daemon's single reply to a
// BabysitStatusRequest: Status is set on an ack and nil on a nack.
type BabysitStatusResponse struct {
	OK     bool           `json:"ok"`
	Reason string         `json:"reason,omitempty"`
	Status *BabysitStatus `json:"status,omitempty"`
}
