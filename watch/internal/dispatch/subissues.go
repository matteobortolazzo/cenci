package dispatch

import (
	"bytes"
	"encoding/json"
)

// Sub-issue gate skip reasons (#1616). reasonSubIssueStateUnreadable is
// content-distinct from reasonParentOpenSubIssues (#446/#598): a ticket whose
// sub-issue state could not be read is held, but it is not claimed to be a
// parent.
const (
	reasonParentOpenSubIssues     = "parent with open sub-issues"
	reasonSubIssueStateUnreadable = "sub-issue state unreadable"
	// reasonParentClosedSubIssues (#1783) holds a parent whose sub-issues are all
	// closed: its work shipped through its children, so it is never picked up
	// unattended. It is not releasable by a positive filter.
	reasonParentClosedSubIssues = "default hold: parent with only closed sub-issues"
)

// classifySubIssues reads one issue's raw `subIssuesSummary` JSON, the
// {"completed":N,"percentCompleted":P,"total":T} object `gh issue list --json
// subIssuesSummary` emits for GitHub's native sub-issue relationship (gh >=
// 2.94.0, the same release that added `blockedBy`). It returns the number of
// sub-issues still open (total - completed), the total number of sub-issues
// (#1783: a total above zero with none open is a finished parent) and whether
// the value could not be read. An unreadable value reports zero for both counts.
//
// The summary carries the counts inline in the single list call, so there is no
// per-ticket gh call and no budget to track. A missing key is "no sub-issues"
// (nil raw): a gh that knows the field always sends it and a gh that does not
// fails the whole repo's collection with the upgrade error, exactly like
// `blockedBy`, so an absent key is never a degraded read. Any other value that
// is not an object with integer `total` >= `completed` >= 0 -- null, a string,
// an array, a fractional or string count, a negative or inconsistent count -- is
// unreadable for this one ticket and never fails the decode of the whole
// inventory (mirrors classifyMilestone): the gate holds that ticket rather than
// dispatching it as though it had no children.
func classifySubIssues(raw json.RawMessage) (open, total int, unreadable bool) {
	if len(raw) == 0 {
		return 0, 0, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	var s struct {
		Completed *int `json:"completed"`
		Total     *int `json:"total"`
	}
	if err := dec.Decode(&s); err != nil || s.Completed == nil || s.Total == nil {
		return 0, 0, true
	}
	if *s.Completed < 0 || *s.Total < *s.Completed {
		return 0, 0, true
	}
	return *s.Total - *s.Completed, *s.Total, false
}

// parentGateSkip evaluates the parent gate (#1616, #1783) for t, with zero I/O.
// Checked in this order, the first match wins: a ticket whose sub-issue state
// could not be read is held on the same fail-closed principle as a partial
// blocked-by list; a ticket with at least one open native sub-issue is a split
// or tracking parent whose work lives in its children, so no pickup path may
// launch it; a ticket whose sub-issues are all closed (a total above zero, none
// open) is a finished parent that ships no PR of its own, held by default with a
// reason that no positive filter releases. Zero value (no sub-issues, state
// readable) is the ungated case.
func parentGateSkip(t Ticket) (string, bool) {
	if t.SubIssueStateUnreadable {
		return reasonSubIssueStateUnreadable, true
	}
	if t.OpenSubIssues > 0 {
		return reasonParentOpenSubIssues, true
	}
	if t.SubIssueTotal > 0 {
		return reasonParentClosedSubIssues, true
	}
	return "", false
}
