package herdr

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
)

// Observation contains only display evidence. The empty machine key denotes
// this Core. Terminal addresses are qualified relative to it, e.g. "box/t3".
// Published maps and their values are immutable. Nothing here proves ownership.
type Observation struct {
	Endpoint string `json:"-"`
	// Epoch counts this observer's successful events.subscribe replies, from
	// 1. Zero means it never subscribed. A new epoch means every earlier
	// verification of a terminal must be repeated. A missed notification, a
	// stale republish and a machine check leave it alone. It is meaningful
	// only within one observer: never persist it or compare it across daemon
	// restarts.
	Epoch     uint64 `json:"-"`
	Stats     Stats  `json:"-"`
	Updated   time.Time
	Stale     bool
	Machines  map[string]Machine
	Terminals map[string]ObservedTerminal
	seq       uint64
	helpers   int
}

// Stats measures what the event path costs. It holds counts and one duration
// only, never an address, path or Core identity. Every field is maintained by
// the observer goroutine and stamped onto each published view.
type Stats struct {
	// Wakeups counts notifications accepted as liveness evidence. Replays,
	// meaning events and missed notifications below the current sequence,
	// are not counted.
	Wakeups uint64
	// SnapshotRequests counts events.subscribe requests sent.
	SnapshotRequests uint64
	// MachineLists counts machine.list requests sent, by the subscription
	// and by each periodic machine check.
	MachineLists uint64
	// TerminalLists counts terminal.list peer mirror checks started.
	TerminalLists uint64
	// Missed counts missed notifications at or above the current sequence.
	Missed uint64
	// Duplicates counts event notifications at or below the current sequence.
	Duplicates uint64
	// Reconnects counts subscription dials after the observer's first,
	// whatever ended the previous session.
	Reconnects uint64
	// Converge is the time from the end of the last connected session, or
	// from the observer's start, to the latest fresh snapshot published.
	Converge time.Duration
}

// Machine omits the SSH target, account, host, command and connection errors.
type Machine struct {
	Name  string `json:"name"`
	ID    string `json:"id"`
	State string `json:"state"`
}

// ObservedTerminal keeps program status independent of both turn and process lifetime.
// A cleared report has nil Status even if Reported is true. Records are keyed
// by opaque digests, never the program's free-form record identifiers.
type ObservedTerminal struct {
	Address    string   `json:"address"`
	CreatedMS  uint64   `json:"created_ms"`
	PID        uint32   `json:"pid"`
	State      string   `json:"state"`
	Name       string   `json:"name"`
	Template   string   `json:"template"`
	Turn       uint64   `json:"turn"`
	Reported   bool     `json:"reported"`
	Labels     Labels   `json:"labels"`
	Foreground *Process `json:"foreground"`
	Status     *Report  `json:"status"`
	Records    Records  `json:"records"`

	// What is kept about the root program of a local terminal (#2099), all empty
	// for a remote one. StatusMS is when its state last changed and WorkingMS the
	// StatusMS of its latest work, both on Core's clock and 0 when Core sent no
	// time. TurnEnd says how the last turn ended: "" while working or unseen,
	// "idle" when working went straight to idle, else the state that ended it.
	StatusMS  uint64 `json:"status_ms"`
	WorkingMS uint64 `json:"-"`
	TurnEnd   string `json:"-"`
}

func (t *ObservedTerminal) rootState() string {
	if t.Status == nil {
		return ""
	}
	return t.Status.State
}

// note updates the kept facts for the root's current report, which followed
// prev. Core's turn count cannot replace them: it rises on every exit from
// working.
func (t *ObservedTerminal) note(prev string) {
	if strings.Contains(t.Address, "/") {
		// confirmMirrors compares a peer's rows whole, and no peer run is owned.
		t.StatusMS, t.WorkingMS, t.TurnEnd = 0, 0, ""
		return
	}
	switch state := t.rootState(); state {
	case "working":
		if t.StatusMS != 0 {
			t.WorkingMS = t.StatusMS
		}
		t.TurnEnd = ""
	case "idle":
		if prev == "working" {
			t.TurnEnd = "idle"
		}
	default:
		t.TurnEnd = state
	}
}

// Labels is the display-only subset of the terminal labels.
type Labels struct {
	Cenci string `json:"cenci"`
	Repo  string `json:"cenci.repo"`
	Agent string `json:"cenci.agent"`
}

// RepoKey is the cenci.repo label value of an "owner/name" repository: a digest,
// so that no plain name is published.
func RepoKey(repo string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(repo)))
	return hex.EncodeToString(sum[:16])
}

// Process retains the foreground PID to distinguish successive reporters in
// one shell. Only known client names survive, never command lines.
type Process struct {
	Name string `json:"name"`
	PID  uint32 `json:"pid"`
}

func (t *ObservedTerminal) sanitizeForeground() {
	if p := t.Foreground; p != nil {
		p.Name = client(p.Name)
		if p.Name == "" && p.PID == 0 {
			t.Foreground = nil
		}
	}
}

// Report is the non-content part of one OSC 7501 program report.
type Report struct {
	App   string `json:"app"`
	State string `json:"state"`
}

const (
	maxTerminals = 4096
	maxHelpers   = 8192
)

var (
	aliasPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}$`)
	idShaped     = regexp.MustCompile(`^t[1-9][0123456789bcdfghjkmnpqrstvwxyz]*$`)
	digest       = regexp.MustCompile(`^[a-f0-9]{32}$`)
	// Tracked launches write the repo-scoped form of refinerun.Key.TerminalName,
	// so only those five workflows take a suffix. The number rule stays stricter
	// than scopedRunName's.
	workflow   = regexp.MustCompile(`^[1-9][0-9]{0,17}-((refine|implement|ci-repair|merge-repair|babysit-review)(-[0-9a-f]{8})?|design|plan|review)$`)
	appPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,31}$`)
)

func validLocator(address string) bool {
	m, id, remote := strings.Cut(address, "/")
	if !remote {
		id = m
	} else if !aliasPattern.MatchString(m) || idShaped.MatchString(m) {
		return false
	}
	// Core v0.1.23 uses a u32 counter. Its base-30 symbols are ordered
	// like ASCII. Even an overflowing ID shape is reserved as a name.
	const last = "t6kf3jk5"
	return (len(id) < len(last) || len(id) == len(last) && id <= last) && idShaped.MatchString(id)
}

// Silent programs can be identified only from a known client name. In
// particular, an arbitrary foreground process or a shell isn't an agent.
func client(s string) string {
	switch s {
	case "claude-code", "claude", "codex", "gemini", "opencode", "aider", "pi", "goose", "copilot", "cursor-agent", "amp", "kimi":
		return s
	}
	return ""
}

func (l *Labels) sanitize() {
	if !workflow.MatchString(l.Cenci) {
		*l = Labels{}
		return
	}
	if !digest.MatchString(l.Repo) {
		l.Repo = ""
	}
	l.Agent = client(l.Agent)
}

func (r *Report) sanitize() {
	if !appPattern.MatchString(r.App) {
		r.App = ""
	}
	switch r.State {
	case "working", "idle", "done", "blocked":
	case "error":
		r.State = "failed"
	default:
		r.State = "unknown"
	}
}

// Records bounds the number of decoded helpers before allocating the map.
// The line size limit alone would allow millions of tiny object entries.
type Records map[string]Report

func (r *Records) UnmarshalJSON(raw []byte) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return errors.New("invalid Herdr records")
	}
	children := make(Records)
	for d.More() {
		tok, err := d.Token()
		key, ok := tok.(string)
		var child Report
		if err != nil || !ok || key == "" || len(children) >= 256 || d.Decode(&child) != nil {
			return errors.New("invalid Herdr helper")
		}
		child.sanitize()
		sum := sha256.Sum256([]byte(key))
		children[hex.EncodeToString(sum[:16])] = child
	}
	*r = children
	return nil
}

// canonical stores an empty helper set as nil. Core's event stream can send
// "records":{} for a row that terminal.list sends without the field, and
// confirmMirrors compares stored rows with reflect.DeepEqual.
func (r Records) canonical() Records {
	if len(r) == 0 {
		return nil
	}
	return r
}

// decodeList consumes a validated JSON field without first allocating an
// unbounded typed slice. Each element must be accepted before reading on.
func decodeList[T any](raw json.RawMessage, limit int, accept func(T) bool) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := d.Token(); err != nil || tok != json.Delim('[') {
		return false
	}
	for i := 0; d.More(); i++ {
		var item T
		if i >= limit || d.Decode(&item) != nil || !accept(item) {
			return false
		}
	}
	return true
}

func (t *ObservedTerminal) end(state string) {
	t.State, t.Status, t.Records, t.Foreground = state, nil, nil, nil
	t.PID = 0
}

func (t *ObservedTerminal) normalize() bool {
	if !validLocator(t.Address) || t.CreatedMS == 0 {
		return false
	}
	t.Labels.sanitize()
	if !aliasPattern.MatchString(t.Name) {
		t.Name = ""
	}
	t.Template = client(t.Template)
	t.Records = t.Records.canonical()
	t.sanitizeForeground()
	switch t.State {
	case "finished":
		t.end("finished")
	case "live":
		if t.PID == 0 {
			t.end("lost")
		}
	default:
		return false
	}
	if t.Status != nil {
		t.Status.sanitize()
	}
	t.note("")
	return true
}

// replace installs a whole subscription or missed snapshot, never a partial
// set. A new connection starts with a new Observation so seq may reset.
func (v *Observation) replace(raw []byte) bool {
	var snap struct {
		Seq       *uint64
		Terminals json.RawMessage
	}
	if json.Unmarshal(raw, &snap) != nil || snap.Seq == nil || !v.decodeTerminals(snap.Terminals) {
		return false
	}
	v.seq = *snap.Seq
	return true
}

func (v *Observation) decodeTerminals(raw []byte) bool {
	rows := make(map[string]ObservedTerminal)
	helpers := 0
	if !decodeList(raw, maxTerminals, func(row ObservedTerminal) bool {
		if _, duplicate := rows[row.Address]; duplicate || !row.normalize() {
			return false
		}
		rows[row.Address] = row
		helpers += len(row.Records)
		return helpers <= maxHelpers
	}) {
		return false
	}
	v.Terminals, v.helpers = rows, helpers
	return true
}

// carry keeps, on each row of a new snapshot, what was seen of the same process
// before it. A turn ending holds only while the state has not changed since,
// which only an equal, known StatusMS shows.
func (v *Observation) carry(previous map[string]ObservedTerminal) {
	for address, row := range v.Terminals {
		old, ok := previous[address]
		if !ok || old.CreatedMS != row.CreatedMS || old.PID != row.PID {
			continue
		}
		if row.WorkingMS == 0 {
			row.WorkingMS = old.WorkingMS
		}
		if row.StatusMS != 0 && row.StatusMS == old.StatusMS {
			row.TurnEnd = old.TurnEnd
		}
		v.Terminals[address] = row
	}
}

// apply returns (visible change, stream still in sync). An unfiltered Core
// subscription advances by one even for facts we intentionally discard.
func (v *Observation) apply(method string, raw []byte) (bool, bool) {
	var e struct {
		Seq            *uint64
		Type, Terminal string
		Data           json.RawMessage
	}
	if json.Unmarshal(raw, &e) != nil || e.Seq == nil {
		return false, false
	}
	if method == "heartbeat" {
		return true, *e.Seq == v.seq
	}
	if method == "missed" {
		if *e.Seq < v.seq {
			return false, true
		}
		previous := v.Terminals
		if !v.replace(raw) {
			return true, false
		}
		v.carry(previous)
		return true, true
	}
	if method != "event" {
		return false, false
	}
	if *e.Seq <= v.seq {
		return false, true
	}
	if *e.Seq != v.seq+1 || len(e.Data) == 0 {
		return false, false
	}
	changed, ok := v.update(e.Type, e.Terminal, e.Data)
	if ok {
		v.seq = *e.Seq
	}
	return changed, ok
}

func (v *Observation) update(kind, address string, raw []byte) (bool, bool) {
	switch kind {
	case "size", "title", "keep", "doc":
		return false, true
	case "removed":
		v.helpers -= len(v.Terminals[address].Records)
		delete(v.Terminals, address)
		return true, true
	case "created", "restarted":
		var t ObservedTerminal
		if json.Unmarshal(raw, &t) != nil || t.Address != address || !t.normalize() {
			return false, false
		}
		if _, exists := v.Terminals[address]; !exists && len(v.Terminals) >= maxTerminals {
			return false, false
		}
		return true, v.put(t)
	}
	t, ok := v.Terminals[address]
	if !ok {
		return false, false
	}
	switch kind {
	case "lost":
		t.end("lost")
	case "finished":
		t.end("finished")
	case "turn":
		var d struct{ Turn *uint64 }
		if json.Unmarshal(raw, &d) != nil || d.Turn == nil || *d.Turn < t.Turn {
			return false, false
		}
		t.Turn = *d.Turn
	case "status":
		var d struct {
			Status   json.RawMessage
			Records  Records
			Reported *bool
			StatusMS *uint64 `json:"status_ms"`
		}
		if json.Unmarshal(raw, &d) != nil || (d.Status == nil && d.Records == nil && d.Reported == nil) || t.State != "live" {
			return false, false
		}
		prev := t.rootState()
		if d.StatusMS != nil {
			t.StatusMS = *d.StatusMS
		}
		if d.Status != nil {
			t.Status = nil
			if json.Unmarshal(d.Status, &t.Status) != nil {
				return false, false
			}
			if t.Status != nil {
				t.Status.sanitize()
			}
		}
		if d.Records != nil {
			t.Records = d.Records
		}
		if d.Reported != nil {
			t.Reported = *d.Reported
		}
		t.note(prev)
	case "labels":
		var d struct{ Labels *Labels }
		if json.Unmarshal(raw, &d) != nil || d.Labels == nil {
			return false, false
		}
		t.Labels = *d.Labels
		t.Labels.sanitize()
	case "foreground":
		t.Foreground = nil
		if json.Unmarshal(raw, &t.Foreground) != nil {
			return false, false
		}
		t.sanitizeForeground()
	default:
		return false, false
	}
	return true, v.put(t)
}

func (v *Observation) put(t ObservedTerminal) bool {
	t.Records = t.Records.canonical()
	next := v.helpers + len(t.Records) - len(v.Terminals[t.Address].Records)
	if next > maxHelpers {
		return false
	}
	v.Terminals[t.Address], v.helpers = t, next
	return true
}

// A restarted local Core can answer before it has rebuilt a disconnected
// peer's mirror. Only carry locators across that gap for the same two Core
// identities. A connected peer's next snapshot is authoritative, even empty.
func (v *Observation) retainOffline(previous Observation) {
	if v.Machines[""].ID == "" || v.Machines[""].ID != previous.Machines[""].ID {
		return
	}
	for address, row := range previous.Terminals {
		alias, _, remote := strings.Cut(address, "/")
		m, ok := v.Machines[alias]
		if !remote || !ok || m.State == "connected" || previous.Machines[alias].ID != m.ID || row.State == "finished" {
			continue
		}
		if _, exists := v.Terminals[address]; !exists && len(v.Terminals) < maxTerminals {
			v.put(row)
		}
	}
}
