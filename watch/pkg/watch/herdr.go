package watch

// HerdrView is a display-only observation from the daemon's Core subscription.
// Counts include fresh agent terminals once each. A blocked or failed helper
// can put its terminal in Attention without increasing Total.
type HerdrView struct {
	Stale       bool           `json:"stale"`
	RefreshedAt string         `json:"refreshed_at"` // last successful refresh, UTC RFC 3339
	Truncated   bool           `json:"truncated,omitempty"`
	Total       int            `json:"total"`
	Attention   int            `json:"attention"`
	Machines    []HerdrMachine `json:"machines"`
}

// HerdrMachine identifies a Core connection by its local alias. State is
// connected, connecting, needs_login, needs_update, unreachable or unknown.
// A stale machine can still have last-known agent locators.
type HerdrMachine struct {
	Name      string       `json:"name"`
	Local     bool         `json:"local"`
	State     string       `json:"state"`
	Stale     bool         `json:"stale"`
	Total     int          `json:"total"`
	Attention int          `json:"attention"`
	Agents    []HerdrAgent `json:"agents"`
}

// HerdrAgent describes a program or one of its helper records. ID is an
// opaque display key. Terminal is a full Core address (t3 locally, box/t3
// remotely). Status is working, idle, blocked, done, failed or unknown.
// In a truncated view a root can carry the strongest alert from omitted
// helpers on its terminal so clients still see the need for attention.
// A done turn makes no claim about the workflow or process having finished.
type HerdrAgent struct {
	// RepoKey is a board display hint for numbered cenci runs. It is the
	// first 16 bytes of SHA-256(lowercase owner/repo), in hex. No path,
	// origin, credential or authority accompanies this tag.
	RepoKey string `json:"repo_key,omitempty"`
	ID       string `json:"id"`
	Terminal string `json:"terminal"`
	Agent    string `json:"agent"`
	Name     string `json:"name"`
	Status   string `json:"status"`
	Helper   bool   `json:"helper"`
	Stale    bool   `json:"stale"`
	// LocalStatus is an optional additional local signal, set in the widget
	// JSON and in `cenci status --json`: a hook's status, or `escalated` for
	// an owned run waiting on an escalation. It leaves the Core status and
	// counts unchanged.
	LocalStatus string `json:"local_status,omitempty"`
}
