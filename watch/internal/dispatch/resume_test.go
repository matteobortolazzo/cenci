package dispatch

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// -- #849: classifyComments (pure, ID+nonce anchor matching) -----------------

// TestClassifyComments covers the Test Strategy table's answer-classification
// matrix under the #849 ID+nonce anchor contract: exact-ID+nonce match
// recognizes an ordinary-user-authored anchor (AC1); a later forged/
// duplicate marker-shaped comment (any login) never disqualifies the exact-ID
// match (AC2); a quoted marker inside a candidate answer does not disqualify
// a genuine answer, and an anchor whose only marker occurrence is inside a
// quoted line is not verified (AC3); bot-login forms, `user.type == "Bot"`,
// cenci-marker forms, and every unauthorized authorAssociation after a valid
// anchor all yield Waiting, never Answered (AC4); missing nonce, malformed
// nonce, missing ID, ID absent from the thread, and ID present but nonce
// absent from its body each yield their own distinct probe class (the
// fail-closed matrix, #446/#598 distinct-default discipline).
func TestClassifyComments(t *testing.T) {
	const nonce = "0123456789abcdef0123456789abcdef"
	marker := func(n string) string { return escalationAnchorPrefix + n + " -->" }
	user := func(login, typ string) restCommentAuthor { return restCommentAuthor{Login: login, Type: typ} }
	// grantAllPermission is passed to every table case below: this table's
	// scope is the pre-permission scanning/prefilter behavior (marker/bot/
	// association), so every candidate that reaches the permission seam is
	// granted -- unaffected. #882's own permission-specific scanning/
	// precedence behavior (continue-past-denied, unresolved-outranks-denied,
	// prefilters never reaching the seam) is covered by the dedicated tests
	// below this function.

	tests := []struct {
		name     string
		comments []restIssueComment
		anchorID int64
		nonce    string
		want     AnswerProbe
		// wantID is the answering comment's ID (#910): the granted comment's
		// ID for an Answered verdict, and 0 for every other class -- left at
		// its zero value on every non-answered row, so each of those rows
		// asserts the "no answer, no ID" half of the contract.
		wantID int64
	}{
		{
			name:     "empty comment thread with a well-formed anchor is a mismatch (nothing to match against)",
			comments: nil,
			anchorID: 100, nonce: nonce,
			want: AnswerProbeAnchorMismatch,
		},
		{
			name: "ordinary user-authored anchor, exact ID+nonce match, authorized reply answers (#849 AC1)",
			comments: []restIssueComment{
				{ID: 100, Body: "Question text.\n" + marker(nonce), Author: user("matteobortolazzo", "User")},
				{ID: 101, Body: "Here's my answer.", Author: user("octocat", "User"), AuthorAssociation: "COLLABORATOR"},
			},
			anchorID: 100, nonce: nonce,
			want: AnswerProbeAnswered, wantID: 101,
		},
		{
			name: "a later forged/duplicate marker comment (any login) never disqualifies the exact-ID match (#849 AC2)",
			comments: []restIssueComment{
				{ID: 100, Body: "Question text.\n" + marker(nonce), Author: user("cenci-bot", "Bot")},
				{ID: 101, Body: "Here's my answer.", Author: user("octocat", "User"), AuthorAssociation: "COLLABORATOR"},
				{ID: 102, Body: "forged\n" + marker(nonce), Author: user("randomuser", "User")},
			},
			anchorID: 100, nonce: nonce,
			want: AnswerProbeAnswered, wantID: 101,
		},
		{
			name: "a quoted marker inside a candidate answer does not disqualify a genuine answer (#849 AC3)",
			comments: []restIssueComment{
				{ID: 100, Body: "Question text.\n" + marker(nonce), Author: user("cenci-bot", "Bot")},
				{ID: 101, Body: "> Question text.\n> " + marker(nonce) + "\n\nHere is my real answer.", Author: user("octocat", "User"), AuthorAssociation: "COLLABORATOR"},
			},
			anchorID: 100, nonce: nonce,
			want: AnswerProbeAnswered, wantID: 101,
		},
		{
			name: "anchor's own marker occurring only inside a quoted line is not a genuine anchor (#849 AC3)",
			comments: []restIssueComment{
				{ID: 100, Body: "> Original question.\n> " + marker(nonce), Author: user("cenci-bot", "Bot")},
			},
			anchorID: 100, nonce: nonce,
			want: AnswerProbeAnchorMismatch,
		},
		{
			name: "author.Type == Bot excludes a candidate reply even with a non-bot-shaped login (#849 AC4)",
			comments: []restIssueComment{
				{ID: 100, Body: "Question text.\n" + marker(nonce), Author: user("cenci-bot", "Bot")},
				{ID: 101, Body: "an automated follow-up", Author: user("plainlogin", "Bot"), AuthorAssociation: "COLLABORATOR"},
			},
			anchorID: 100, nonce: nonce,
			want: AnswerProbeWaiting,
		},
		{
			name: "bot-login form [bot] suffix excludes a candidate reply even with Type User",
			comments: []restIssueComment{
				{ID: 100, Body: "Question text.\n" + marker(nonce), Author: user("cenci-bot", "Bot")},
				{ID: 101, Body: "an automated follow-up", Author: user("renovate[bot]", "User"), AuthorAssociation: "COLLABORATOR"},
			},
			anchorID: 100, nonce: nonce,
			want: AnswerProbeWaiting,
		},
		{
			name: "bot-login form app/ prefix excludes a candidate reply even with Type User",
			comments: []restIssueComment{
				{ID: 100, Body: "Question text.\n" + marker(nonce), Author: user("cenci-bot", "Bot")},
				{ID: 101, Body: "an automated follow-up", Author: user("app/github-actions", "User"), AuthorAssociation: "COLLABORATOR"},
			},
			anchorID: 100, nonce: nonce,
			want: AnswerProbeWaiting,
		},
		{
			name: "cenci-marker form (any <!-- cenci- marker) is not a human answer",
			comments: []restIssueComment{
				{ID: 100, Body: "Question text.\n" + marker(nonce), Author: user("cenci-bot", "Bot")},
				{ID: 101, Body: "cenci's own follow-up\n<!-- cenci-dispatch-attempt -->", Author: user("octocat", "User"), AuthorAssociation: "COLLABORATOR"},
			},
			anchorID: 100, nonce: nonce,
			want: AnswerProbeWaiting,
		},
		{
			name: "OWNER association answers (#849 AC4)",
			comments: []restIssueComment{
				{ID: 100, Body: "Question text.\n" + marker(nonce), Author: user("cenci-bot", "Bot")},
				{ID: 101, Body: "Here's my answer.", Author: user("octocat", "User"), AuthorAssociation: "OWNER"},
			},
			anchorID: 100, nonce: nonce,
			want: AnswerProbeAnswered, wantID: 101,
		},
		{
			name: "MEMBER association answers (#849 AC4)",
			comments: []restIssueComment{
				{ID: 100, Body: "Question text.\n" + marker(nonce), Author: user("cenci-bot", "Bot")},
				{ID: 101, Body: "Here's my answer.", Author: user("octocat", "User"), AuthorAssociation: "MEMBER"},
			},
			anchorID: 100, nonce: nonce,
			want: AnswerProbeAnswered, wantID: 101,
		},
		{
			name: "CONTRIBUTOR association after a valid anchor is not authorized (#849 AC4)",
			comments: []restIssueComment{
				{ID: 100, Body: "Question text.\n" + marker(nonce), Author: user("cenci-bot", "Bot")},
				{ID: 101, Body: "Here's my answer.", Author: user("randomuser", "User"), AuthorAssociation: "CONTRIBUTOR"},
			},
			anchorID: 100, nonce: nonce,
			want: AnswerProbeWaiting,
		},
		{
			name: "NONE association after a valid anchor is not authorized (#849 AC4)",
			comments: []restIssueComment{
				{ID: 100, Body: "Question text.\n" + marker(nonce), Author: user("cenci-bot", "Bot")},
				{ID: 101, Body: "Here's my answer.", Author: user("randomuser", "User"), AuthorAssociation: "NONE"},
			},
			anchorID: 100, nonce: nonce,
			want: AnswerProbeWaiting,
		},
		{
			name: "nothing after the anchor -> waiting",
			comments: []restIssueComment{
				{ID: 100, Body: "Question text.\n" + marker(nonce), Author: user("cenci-bot", "Bot")},
			},
			anchorID: 100, nonce: nonce,
			want: AnswerProbeWaiting,
		},
		{
			name: "missing nonce (empty) fails closed distinctly from a content mismatch",
			comments: []restIssueComment{
				{ID: 100, Body: "Question text.\n" + marker(nonce), Author: user("cenci-bot", "Bot")},
				{ID: 101, Body: "Here's my answer.", Author: user("octocat", "User"), AuthorAssociation: "COLLABORATOR"},
			},
			anchorID: 100, nonce: "",
			want: AnswerProbeAnchorUnset,
		},
		{
			name: "malformed nonce (fails escalationNoncePattern) fails closed as anchor-unset",
			comments: []restIssueComment{
				{ID: 100, Body: "Question text.\n" + marker(nonce), Author: user("cenci-bot", "Bot")},
				{ID: 101, Body: "Here's my answer.", Author: user("octocat", "User"), AuthorAssociation: "COLLABORATOR"},
			},
			anchorID: 100, nonce: "not-hex-and-wrong-length",
			want: AnswerProbeAnchorUnset,
		},
		{
			name: "missing ID (anchorID <= 0) fails closed as anchor-unset",
			comments: []restIssueComment{
				{ID: 100, Body: "Question text.\n" + marker(nonce), Author: user("cenci-bot", "Bot")},
				{ID: 101, Body: "Here's my answer.", Author: user("octocat", "User"), AuthorAssociation: "COLLABORATOR"},
			},
			anchorID: 0, nonce: nonce,
			want: AnswerProbeAnchorUnset,
		},
		{
			name: "negative ID fails closed as anchor-unset",
			comments: []restIssueComment{
				{ID: 100, Body: "Question text.\n" + marker(nonce), Author: user("cenci-bot", "Bot")},
			},
			anchorID: -1, nonce: nonce,
			want: AnswerProbeAnchorUnset,
		},
		{
			name: "ID absent from the thread fails closed as anchor-mismatch, distinct from anchor-unset",
			comments: []restIssueComment{
				{ID: 100, Body: "Question text.\n" + marker(nonce), Author: user("cenci-bot", "Bot")},
				{ID: 101, Body: "Here's my answer.", Author: user("octocat", "User"), AuthorAssociation: "COLLABORATOR"},
			},
			anchorID: 999, nonce: nonce,
			want: AnswerProbeAnchorMismatch,
		},
		{
			name: "ID present but the nonce is absent from that comment's body fails closed as anchor-mismatch",
			comments: []restIssueComment{
				{ID: 100, Body: "Question text with no marker at all.", Author: user("cenci-bot", "Bot")},
				{ID: 101, Body: "Here's my answer.", Author: user("octocat", "User"), AuthorAssociation: "COLLABORATOR"},
			},
			anchorID: 100, nonce: nonce,
			want: AnswerProbeAnchorMismatch,
		},
		{
			name: "comments supplied out of ID order are sorted before locating the anchor and scanning after it",
			comments: []restIssueComment{
				{ID: 101, Body: "Here's my answer.", Author: user("octocat", "User"), AuthorAssociation: "COLLABORATOR"},
				{ID: 100, Body: "Question text.\n" + marker(nonce), Author: user("cenci-bot", "Bot")},
			},
			anchorID: 100, nonce: nonce,
			want: AnswerProbeAnswered, wantID: 101,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, gotID := classifyComments(tc.comments, tc.anchorID, tc.nonce, grantAllPermission)
			if got != tc.want {
				t.Errorf("classifyComments(...) = %q, want %q", got, tc.want)
			}
			if gotID != tc.wantID {
				t.Errorf("classifyComments(...) answer comment ID = %d, want %d", gotID, tc.wantID)
			}
		})
	}
}

// TestClassifyComments_PaneAnswerAuditComment_IsNeverTheReply (#1630 P12): a
// pane-mode session that records the answer it collected in the pane posts it
// as an audit comment from the owner's own account, carrying
// `<!-- cenci-pane-answer -->` on its own line. If the session then crashes
// before finalizing the draft, the ticket is restored to Input Needed and
// dispatch's resume path scans the thread again: that audit comment must not
// count as the ticket reply, because the `<!-- cenci-` prefix marks it
// cenci-authored. A genuine owner reply posted after it still answers.
func TestClassifyComments_PaneAnswerAuditComment_IsNeverTheReply(t *testing.T) {
	const paneMarker = "<!-- cenci-pane-answer -->"
	anchor := restIssueComment{ID: 100, Body: "Question text.\n" + escalationAnchorPrefix + testNonce + " -->", Author: restCommentAuthor{Login: "cenci-bot", Type: "Bot"}}
	owner := restCommentAuthor{Login: "octocat", Type: "User"}
	audit := restIssueComment{ID: 101, Body: "Answered in the pane: use the second option.\n" + paneMarker, Author: owner, AuthorAssociation: "OWNER"}
	plain := restIssueComment{ID: 102, Body: "Actually, use the third option.", Author: owner, AuthorAssociation: "OWNER"}

	tests := []struct {
		name     string
		comments []restIssueComment
		want     AnswerProbe
		wantID   int64
	}{
		{"the audit comment alone is not an answer", []restIssueComment{anchor, audit}, AnswerProbeWaiting, 0},
		{"a later plain owner reply is the answer, not the audit comment", []restIssueComment{anchor, audit, plain}, AnswerProbeAnswered, 102},
		{"control: the same text without the marker would have answered", []restIssueComment{anchor, {ID: 101, Body: "Answered in the pane: use the second option.", Author: owner, AuthorAssociation: "OWNER"}}, AnswerProbeAnswered, 101},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, gotID := classifyComments(tc.comments, 100, testNonce, grantAllPermission)
			if got != tc.want || gotID != tc.wantID {
				t.Errorf("classifyComments = (%q, %d), want (%q, %d)", got, gotID, tc.want, tc.wantID)
			}
		})
	}
}

// The exclusion itself: the audit comment is cenci-authored by its marker, and
// a human reply that merely quotes it is not.
func TestIsCenciAuthored_PaneAnswerMarker(t *testing.T) {
	if !isCenciAuthored("Answered in the pane: use the second option.\n<!-- cenci-pane-answer -->") {
		t.Error("a comment carrying <!-- cenci-pane-answer --> must read as cenci-authored")
	}
	if isCenciAuthored("> Answered in the pane: use the second option.\n> <!-- cenci-pane-answer -->\nno, use the third") {
		t.Error("a human reply that only quotes the audit comment must not read as cenci-authored")
	}
}

// TestClassifyComments_AnswerCommentID_FirstGrantedAfterDenied (#910 AC1):
// the carried ID is the FIRST comment permOf grants -- a denied OWNER comment
// before it is never the ID, and a later granted comment never replaces it.
// Thread: [10 anchor, 11 OWNER denied, 12 OWNER granted, 13 granted].
func TestClassifyComments_AnswerCommentID_FirstGrantedAfterDenied(t *testing.T) {
	marker := escalationAnchorPrefix + testNonce + " -->"
	comments := []restIssueComment{
		{ID: 10, Body: "Question.\n" + marker, Author: restCommentAuthor{Login: "cenci-bot", Type: "Bot"}},
		{ID: 11, Body: "no write access", Author: restCommentAuthor{Login: "denied-owner", Type: "User"}, AuthorAssociation: "OWNER"},
		{ID: 12, Body: "go with A", Author: restCommentAuthor{Login: "granted-owner", Type: "User"}, AuthorAssociation: "OWNER"},
		{ID: 13, Body: "also A", Author: restCommentAuthor{Login: "granted-collab", Type: "User"}, AuthorAssociation: "COLLABORATOR"},
	}
	permOf := func(login string) WritePermission {
		if login == "denied-owner" {
			return WritePermissionDenied
		}
		return WritePermissionGranted
	}
	got, gotID := classifyComments(comments, 10, testNonce, permOf)
	if got != AnswerProbeAnswered {
		t.Fatalf("classifyComments verdict = %q, want AnswerProbeAnswered", got)
	}
	if gotID != 12 {
		t.Fatalf("classifyComments answer comment ID = %d, want 12 (first granted comment, not the denied 11 or the later 13)", gotID)
	}
}

// TestClassifyComments_PermissionClassesCarryZeroID (#910 AC2): every
// permission-failure class (and the positively-denied class) is a
// non-answered verdict, so none of them may leak a comment ID -- even though
// a candidate comment (101) reached the permission seam.
func TestClassifyComments_PermissionClassesCarryZeroID(t *testing.T) {
	marker := escalationAnchorPrefix + testNonce + " -->"
	comments := []restIssueComment{
		{ID: 100, Body: "Question.\n" + marker, Author: restCommentAuthor{Login: "cenci-bot", Type: "Bot"}},
		{ID: 101, Body: "an answer", Author: restCommentAuthor{Login: "octocat", Type: "User"}, AuthorAssociation: "OWNER"},
	}
	tests := []struct {
		perm WritePermission
		want AnswerProbe
	}{
		{WritePermissionDenied, AnswerProbeUnauthorized},
		{WritePermissionLoginInvalid, AnswerProbeLoginInvalid},
		{WritePermissionAPIError, AnswerProbePermissionAPIError},
		{WritePermissionTimeout, AnswerProbePermissionTimeout},
		{WritePermissionTruncated, AnswerProbePermissionTruncated},
		{WritePermissionMalformed, AnswerProbePermissionMalformed},
		{WritePermissionMissingField, AnswerProbePermissionMissingField},
		{WritePermissionCapExhausted, AnswerProbePermissionCapExhausted},
		{WritePermissionUnknownValue, AnswerProbePermissionUnknownValue},
	}
	for _, tc := range tests {
		t.Run(string(tc.want), func(t *testing.T) {
			permOf := func(string) WritePermission { return tc.perm }
			got, gotID := classifyComments(comments, 100, testNonce, permOf)
			if got != tc.want {
				t.Fatalf("classifyComments verdict = %q, want %q", got, tc.want)
			}
			if gotID != 0 {
				t.Fatalf("classifyComments answer comment ID = %d, want 0 for non-answered verdict %q", gotID, got)
			}
		})
	}
}

// TestClassifyComments_GateStop (#2081): a gate stop after the anchor, from an
// author who passes the same checks as an answer, ends auto-resume for that
// anchor. Anything less leaves the authorized reply (101) as the answer.
func TestClassifyComments_GateStop(t *testing.T) {
	const stop = "Stopped at a gate.\n<!-- cenci-gate-stop -->"
	comment := func(id int64, body, login, typ, assoc string) restIssueComment {
		return restIssueComment{ID: id, Body: body, Author: restCommentAuthor{Login: login, Type: typ}, AuthorAssociation: assoc}
	}
	anchor := comment(100, "Question.\n"+escalationAnchorPrefix+testNonce+" -->", "cenci-bot", "Bot", "NONE")
	reply := comment(101, "go with A", "octocat", "User", "OWNER")
	stopBy := func(id int64, login, typ, assoc string) restIssueComment { return comment(id, stop, login, typ, assoc) }
	trusted := stopBy(102, "maintainer", "User", "OWNER")

	tests := []struct {
		name     string
		comments []restIssueComment
		perms    map[string]WritePermission // logins not listed are granted
		want     AnswerProbe
		wantID   int64
	}{
		{"trusted stop after an authorized reply", []restIssueComment{anchor, reply, trusted}, nil, AnswerProbeGateStopped, 0},
		{"authorized reply after a trusted stop", []restIssueComment{anchor, stopBy(101, "maintainer", "User", "OWNER"), comment(102, "go with A", "octocat", "User", "OWNER")}, nil, AnswerProbeGateStopped, 0},
		{"trusted stop with no reply", []restIssueComment{anchor, trusted}, nil, AnswerProbeGateStopped, 0},
		{"stop before the current anchor has no effect", []restIssueComment{stopBy(99, "maintainer", "User", "OWNER"), anchor, reply}, nil, AnswerProbeAnswered, 101},
		{"marker only on quoted lines of an authorized reply", []restIssueComment{anchor, comment(101, "> <!-- cenci-gate-stop -->\ngo with A", "octocat", "User", "OWNER")}, nil, AnswerProbeAnswered, 101},
		{"user-type bot", []restIssueComment{anchor, reply, stopBy(102, "helper", "Bot", "OWNER")}, nil, AnswerProbeAnswered, 101},
		{"bot-shaped login", []restIssueComment{anchor, reply, stopBy(102, "helper[bot]", "User", "OWNER")}, nil, AnswerProbeAnswered, 101},
		{"unauthorized association", []restIssueComment{anchor, reply, stopBy(102, "stranger", "User", "CONTRIBUTOR")}, nil, AnswerProbeAnswered, 101},
		{"no current write permission", []restIssueComment{anchor, reply, trusted}, map[string]WritePermission{"maintainer": WritePermissionDenied}, AnswerProbeAnswered, 101},
		{"unresolved stop author outranks an earlier granted reply", []restIssueComment{anchor, reply, trusted}, map[string]WritePermission{"maintainer": WritePermissionTimeout}, AnswerProbePermissionTimeout, 0},
		{"first unresolved class is reported", []restIssueComment{anchor, reply, trusted, stopBy(103, "other", "User", "MEMBER")},
			map[string]WritePermission{"maintainer": WritePermissionAPIError, "other": WritePermissionTimeout}, AnswerProbePermissionAPIError, 0},
		{"trusted stop after an unresolved one", []restIssueComment{anchor, reply, stopBy(102, "flaky", "User", "OWNER"), stopBy(103, "maintainer", "User", "OWNER")},
			map[string]WritePermission{"flaky": WritePermissionTimeout}, AnswerProbeGateStopped, 0},
		{"a different cenci marker does not end the resume", []restIssueComment{anchor, reply, comment(102, "healed\n<!-- cenci-plan-heal -->", "maintainer", "User", "OWNER")}, nil, AnswerProbeAnswered, 101},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			permOf := func(login string) WritePermission {
				if p, ok := tc.perms[login]; ok {
					return p
				}
				return WritePermissionGranted
			}
			got, gotID := classifyComments(tc.comments, 100, testNonce, permOf)
			if got != tc.want || gotID != tc.wantID {
				t.Errorf("classifyComments = (%q, %d), want (%q, %d)", got, gotID, tc.want, tc.wantID)
			}
		})
	}
}

// grantAllPermission is a no-op permission resolver: every candidate is
// granted current write permission. Used by every classifyComments/
// probeEscalationAnswer test above and below whose own scope is NOT the
// permission seam itself (marker/bot/association prefilters, the comments-
// probe gh call classification, or the resume-gate reason mapping) --
// direct permission-classification coverage lives in permission_test.go, and
// resolveAnswerProbes' real permission-cache wiring is covered by the
// dedicated tests near the bottom of this file.
func grantAllPermission(string) WritePermission { return WritePermissionGranted }

// -- #882: classifyComments' permission seam ---------------------------------

// TestClassifyComments_ContinuesScanningPastDeniedCommenter covers the plan's
// Assumptions: the scan no longer stops at the first comment passing the
// cheap filters -- it continues past a permission-denied commenter so that a
// genuinely authorized reply later in the thread still resumes (AC1 + AC2
// read together).
func TestClassifyComments_ContinuesScanningPastDeniedCommenter(t *testing.T) {
	marker := escalationAnchorPrefix + testNonce + " -->"
	comments := []restIssueComment{
		{ID: 100, Body: "Question.\n" + marker, Author: restCommentAuthor{Login: "cenci-bot", Type: "Bot"}},
		{ID: 101, Body: "no write access", Author: restCommentAuthor{Login: "denied-user", Type: "User"}, AuthorAssociation: "COLLABORATOR"},
		{ID: 102, Body: "go with A", Author: restCommentAuthor{Login: "octocat", Type: "User"}, AuthorAssociation: "OWNER"},
	}
	permOf := func(login string) WritePermission {
		if login == "octocat" {
			return WritePermissionGranted
		}
		return WritePermissionDenied
	}
	got, gotID := classifyComments(comments, 100, testNonce, permOf)
	if got != AnswerProbeAnswered {
		t.Fatalf("classifyComments = %q, want AnswerProbeAnswered (a later authorized reply must still resume past an earlier denied commenter)", got)
	}
	if gotID != 102 {
		t.Fatalf("classifyComments answer comment ID = %d, want 102 (the authorized reply, not the denied 101)", gotID)
	}
}

// TestClassifyComments_AllCandidatesDenied_Unauthorized covers the terminal
// verdict when every post-anchor candidate that passes the cheap prefilters
// is positively denied write permission: AC2/AC3 (read/triage collaborators,
// former collaborators, unrelated org members).
func TestClassifyComments_AllCandidatesDenied_Unauthorized(t *testing.T) {
	marker := escalationAnchorPrefix + testNonce + " -->"
	comments := []restIssueComment{
		{ID: 100, Body: "Question.\n" + marker, Author: restCommentAuthor{Login: "cenci-bot", Type: "Bot"}},
		{ID: 101, Body: "no write access", Author: restCommentAuthor{Login: "octocat", Type: "User"}, AuthorAssociation: "COLLABORATOR"},
	}
	permOf := func(string) WritePermission { return WritePermissionDenied }
	got, _ := classifyComments(comments, 100, testNonce, permOf)
	if got != AnswerProbeUnauthorized {
		t.Fatalf("classifyComments = %q, want AnswerProbeUnauthorized", got)
	}
}

// TestClassifyComments_UnresolvedPermissionOutranksDeniedForReportedReason
// pins the plan's Assumptions precedence rule (watch/docs/error-handling.md
// #850's "unreliable verdict is not the same as resolved deny"): when several
// post-anchor candidates produce different non-authorized outcomes, an
// unresolved/error class wins over a positively-denied class for the
// reported reason -- regardless of scan order. Both deny; only the
// operator-facing reason differs.
func TestClassifyComments_UnresolvedPermissionOutranksDeniedForReportedReason(t *testing.T) {
	marker := escalationAnchorPrefix + testNonce + " -->"
	permOf := func(login string) WritePermission {
		if login == "denied-first" {
			return WritePermissionDenied
		}
		return WritePermissionAPIError
	}

	comments := []restIssueComment{
		{ID: 100, Body: "Question.\n" + marker, Author: restCommentAuthor{Login: "cenci-bot", Type: "Bot"}},
		{ID: 101, Body: "reply 1", Author: restCommentAuthor{Login: "denied-first", Type: "User"}, AuthorAssociation: "COLLABORATOR"},
		{ID: 102, Body: "reply 2", Author: restCommentAuthor{Login: "error-second", Type: "User"}, AuthorAssociation: "COLLABORATOR"},
	}
	got, _ := classifyComments(comments, 100, testNonce, permOf)
	if got != AnswerProbePermissionAPIError {
		t.Fatalf("classifyComments = %q, want AnswerProbePermissionAPIError (unresolved must outrank a positive denial for the reported reason)", got)
	}

	// Reverse the scan order -- the outcome must be identical, proving this
	// is a precedence rule, not a first/last-wins artifact of scan order.
	commentsReversed := []restIssueComment{
		{ID: 100, Body: "Question.\n" + marker, Author: restCommentAuthor{Login: "cenci-bot", Type: "Bot"}},
		{ID: 101, Body: "reply 1", Author: restCommentAuthor{Login: "error-second", Type: "User"}, AuthorAssociation: "COLLABORATOR"},
		{ID: 102, Body: "reply 2", Author: restCommentAuthor{Login: "denied-first", Type: "User"}, AuthorAssociation: "COLLABORATOR"},
	}
	got2, _ := classifyComments(commentsReversed, 100, testNonce, permOf)
	if got2 != AnswerProbePermissionAPIError {
		t.Fatalf("classifyComments (reversed scan order) = %q, want AnswerProbePermissionAPIError", got2)
	}
}

// TestClassifyComments_AssociationPrefilterSkipsBeforeAnyPermissionCall
// proves author_association stays a cheap prefilter run BEFORE the
// permission seam (the plan's Risks section: "the cheap prefilters run first
// so a bot/cenci/unassociated comment never triggers a call") -- an
// unauthorized-association candidate must never even reach permOf.
func TestClassifyComments_AssociationPrefilterSkipsBeforeAnyPermissionCall(t *testing.T) {
	marker := escalationAnchorPrefix + testNonce + " -->"
	comments := []restIssueComment{
		{ID: 100, Body: "Question.\n" + marker, Author: restCommentAuthor{Login: "cenci-bot", Type: "Bot"}},
		{ID: 101, Body: "reply", Author: restCommentAuthor{Login: "randomuser", Type: "User"}, AuthorAssociation: "CONTRIBUTOR"},
	}
	permOf := func(login string) WritePermission {
		t.Fatalf("permOf must not be called for a commenter failing the coarse author-association prefilter, got login %q", login)
		return WritePermissionDenied
	}
	got, _ := classifyComments(comments, 100, testNonce, permOf)
	if got != AnswerProbeWaiting {
		t.Fatalf("classifyComments = %q, want AnswerProbeWaiting", got)
	}
}

// TestClassifyComments_BotAndCenciMarkedCommentsSkipPermissionCall extends
// the prefilter-before-permission-seam proof to the bot-shape and
// cenci-marker exclusions.
func TestClassifyComments_BotAndCenciMarkedCommentsSkipPermissionCall(t *testing.T) {
	marker := escalationAnchorPrefix + testNonce + " -->"
	comments := []restIssueComment{
		{ID: 100, Body: "Question.\n" + marker, Author: restCommentAuthor{Login: "cenci-bot", Type: "Bot"}},
		{ID: 101, Body: "an automated follow-up", Author: restCommentAuthor{Login: "renovate[bot]", Type: "User"}, AuthorAssociation: "COLLABORATOR"},
		{ID: 102, Body: "cenci's own follow-up\n<!-- cenci-dispatch-attempt -->", Author: restCommentAuthor{Login: "octocat", Type: "User"}, AuthorAssociation: "OWNER"},
	}
	permOf := func(login string) WritePermission {
		t.Fatalf("permOf must not be called for a bot-shaped or cenci-marked commenter, got login %q", login)
		return WritePermissionDenied
	}
	got, _ := classifyComments(comments, 100, testNonce, permOf)
	if got != AnswerProbeWaiting {
		t.Fatalf("classifyComments = %q, want AnswerProbeWaiting", got)
	}
}

func TestIsBotLogin(t *testing.T) {
	tests := []struct {
		login string
		want  bool
	}{
		{"octocat", false},
		{"renovate[bot]", true},
		{"app/github-actions", true},
		{"", false},
		{"[bot]", true},
		{"appleseed", false}, // must not false-positive on a login merely starting with "app"
	}
	for _, tc := range tests {
		if got := isBotLogin(tc.login); got != tc.want {
			t.Errorf("isBotLogin(%q) = %v, want %v", tc.login, got, tc.want)
		}
	}
}

// TestIsAuthorizedAssociation pins the #827 review fix #1 closed set: only
// OWNER, MEMBER, and COLLABORATOR are trusted to answer an escalation on
// behalf of the repo. CONTRIBUTOR, FIRST_TIME_CONTRIBUTOR, NONE, and an
// empty/unrecognized value must all be rejected -- default-deny, not an
// enumerated allow-list with a permissive fallback.
func TestIsAuthorizedAssociation(t *testing.T) {
	tests := []struct {
		assoc string
		want  bool
	}{
		{"OWNER", true},
		{"MEMBER", true},
		{"COLLABORATOR", true},
		{"CONTRIBUTOR", false},
		{"FIRST_TIME_CONTRIBUTOR", false},
		{"NONE", false},
		{"", false},
		{"owner", false}, // gh's live schema returns uppercase; must not case-fold
	}
	for _, tc := range tests {
		if got := isAuthorizedAssociation(tc.assoc); got != tc.want {
			t.Errorf("isAuthorizedAssociation(%q) = %v, want %v", tc.assoc, got, tc.want)
		}
	}
}

func TestIsCenciAuthored(t *testing.T) {
	tests := []struct {
		name string
		body string
		want bool
	}{
		{"plain human body", "sounds good, ship it", false},
		{"carries a cenci marker", "text\n<!-- cenci-dispatch-attempt -->", true},
		{"marker only inside a quoted blockquote line is stripped", "> <!-- cenci-planner-escalation:0123456789abcdef0123456789abcdef -->\nmy real reply", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := isCenciAuthored(tc.body); got != tc.want {
				t.Errorf("isCenciAuthored(%q) = %v, want %v", tc.body, got, tc.want)
			}
		})
	}
}

// -- #849: probeEscalationAnswer (impure REST adapter) -----------------------

const testNonce = "0123456789abcdef0123456789abcdef"

func TestProbeEscalationAnswer_AnchorUnset_NeverCallsGh(t *testing.T) {
	installFakeGH(t, "echo 'gh must not be invoked for an unset anchor' >&2\nexit 1\n")

	var buf bytes.Buffer
	got, gotID := probeEscalationAnswer("o/r", 99, 0, "", &answerProbeBudget{}, grantAllPermission, &buf)
	if got != AnswerProbeAnchorUnset {
		t.Fatalf("probe = %q, want AnswerProbeAnchorUnset", got)
	}
	if gotID != 0 {
		t.Fatalf("probe answer comment ID = %d, want 0 for an unset anchor", gotID)
	}
	if buf.Len() != 0 {
		t.Fatalf("expected no log output (no gh call attempted), got: %q", buf.String())
	}
}

func TestProbeEscalationAnswer_NonzeroExit_UnresolvedWithOneCollapsedLogLine(t *testing.T) {
	installFakeGH(t, "printf 'boom\\nmore boom\\n' >&2\nexit 1\n")

	var buf bytes.Buffer
	got, _ := probeEscalationAnswer("o/r", 99, 100, testNonce, &answerProbeBudget{}, grantAllPermission, &buf)
	if got != AnswerProbeUnresolved {
		t.Fatalf("probe = %q, want AnswerProbeUnresolved", got)
	}
	if strings.Count(buf.String(), "o/r#99") != 1 {
		t.Fatalf("expected exactly one log line naming o/r#99, got: %q", buf.String())
	}
	if strings.Count(buf.String(), "\n") != 1 {
		t.Fatalf("expected a single collapsed log line (one trailing newline), got: %q", buf.String())
	}
}

// TestProbeEscalationAnswer_LargeGhOutputOnFailure_LogLineBounded pins #827
// review fix #3: unlike dependency.go's small `{"state":...}` payload this
// logging pattern was copied from, the comments endpoint's stdout/stderr can
// carry an entire comment thread, so the logged failure detail must be
// bounded even when the fake `gh` fixture returns a large payload.
func TestProbeEscalationAnswer_LargeGhOutputOnFailure_LogLineBounded(t *testing.T) {
	installFakeGHOnPath(t, `yes x | tr -d '\n' | head -c 5000 >&2
exit 1
`)

	var buf bytes.Buffer
	got, _ := probeEscalationAnswer("o/r", 99, 100, testNonce, &answerProbeBudget{}, grantAllPermission, &buf)
	if got != AnswerProbeUnresolved {
		t.Fatalf("probe = %q, want AnswerProbeUnresolved", got)
	}
	if got := buf.Len(); got > maxProbeLogDetailBytes+200 {
		t.Fatalf("log line not bounded: got %d bytes (want roughly <= %d), first 200 bytes: %q",
			got, maxProbeLogDetailBytes, buf.String()[:200])
	}
}

func TestProbeEscalationAnswer_MalformedJSON_Unresolved(t *testing.T) {
	installFakeGH(t, "printf 'not valid json'\n")

	var buf bytes.Buffer
	got, _ := probeEscalationAnswer("o/r", 99, 100, testNonce, &answerProbeBudget{}, grantAllPermission, &buf)
	if got != AnswerProbeUnresolved {
		t.Fatalf("probe = %q, want AnswerProbeUnresolved", got)
	}
	if !strings.Contains(buf.String(), "o/r#99") {
		t.Fatalf("expected a logged failure detail naming o/r#99, got: %q", buf.String())
	}
}

// restCommentsJSON renders a minimal REST-shaped comments array JSON body: an
// anchor comment (bot-authored) followed by a qualifying human reply.
func restCommentsJSON(nonce string) string {
	return fmt.Sprintf(
		`[{"id":100,"body":%q,"user":{"login":"cenci-bot","type":"Bot"}},`+
			`{"id":101,"body":"my real answer","user":{"login":"octocat","type":"User"},"author_association":"COLLABORATOR"}]`,
		"Question text. "+escalationAnchorPrefix+nonce+" -->")
}

// TestProbeEscalationAnswer_ExitZeroWithStderrNoise_StillDecodesStdout pins
// the separate-stdout/stderr-buffer requirement (#825 review round 2 fix #2):
// a benign stderr diagnostic on an otherwise-successful (exit 0) call must
// never get merged into the bytes decoded as JSON.
func TestProbeEscalationAnswer_ExitZeroWithStderrNoise_StillDecodesStdout(t *testing.T) {
	installFakeGH(t, fmt.Sprintf(`
printf 'a benign warning on stderr\n' >&2
printf '%s'
`, restCommentsJSON(testNonce)))

	var buf bytes.Buffer
	got, gotID := probeEscalationAnswer("o/r", 99, 100, testNonce, &answerProbeBudget{}, grantAllPermission, &buf)
	if got != AnswerProbeAnswered {
		t.Fatalf("probe = %q, want AnswerProbeAnswered (stderr noise must not corrupt the decoded stdout JSON)", got)
	}
	if gotID != 101 {
		t.Fatalf("probe answer comment ID = %d, want 101 (the decoded answering comment)", gotID)
	}
}

// TestProbeEscalationAnswer_OversizedPaginatePayload_Unresolved covers the
// Test Strategy table's deferred gap (#849 Phase 3 note): a `--paginate`
// payload exceeding maxProbeStdoutBytes must fail closed to
// AnswerProbeUnresolved rather than decoding a truncated/corrupted partial
// JSON payload.
func TestProbeEscalationAnswer_OversizedPaginatePayload_Unresolved(t *testing.T) {
	installFakeGHOnPath(t, fmt.Sprintf("yes x | tr -d '\\n' | head -c %d\n", maxProbeStdoutBytes+1000))

	var buf bytes.Buffer
	got, _ := probeEscalationAnswer("o/r", 99, 100, testNonce, &answerProbeBudget{}, grantAllPermission, &buf)
	if got != AnswerProbeUnresolved {
		t.Fatalf("probe = %q, want AnswerProbeUnresolved (oversized --paginate payload must fail closed)", got)
	}
	if !strings.Contains(buf.String(), "o/r#99") {
		t.Fatalf("expected a logged detail naming o/r#99, got: %q", buf.String())
	}
}

// TestProbeEscalationAnswer_OversizedStdout_LogsCapLine pins the exact cap
// line (#944): a stdout payload over maxProbeStdoutBytes classifies through
// execGhBounded's errGhOutputTruncated sentinel, logs the byte-cap line as
// one record, and fails closed.
func TestProbeEscalationAnswer_OversizedStdout_LogsCapLine(t *testing.T) {
	installFakeGHOnPath(t, fmt.Sprintf("yes x | tr -d '\\n' | head -c %d\n", maxProbeStdoutBytes+1000))

	var buf bytes.Buffer
	got, _ := probeEscalationAnswer("o/r", 99, 100, testNonce, &answerProbeBudget{}, grantAllPermission, &buf)
	if got != AnswerProbeUnresolved {
		t.Fatalf("probe = %q, want AnswerProbeUnresolved", got)
	}
	const want = "exceeded the 1048576-byte stdout cap"
	if !strings.Contains(buf.String(), want) {
		t.Fatalf("log = %q, want it to contain %q", buf.String(), want)
	}
	if strings.Count(buf.String(), "\n") != 1 {
		t.Fatalf("expected exactly one log line, got: %q", buf.String())
	}
}

// TestProbeEscalationAnswer_ExactlyCapStdout_Decoded pins the overflow
// threshold (#944): a payload of exactly maxProbeStdoutBytes valid JSON bytes
// is decoded, never reported as truncated (overflow only when total > max).
// The empty array has no anchor comment, so the decoded verdict is
// AnswerProbeAnchorMismatch.
func TestProbeEscalationAnswer_ExactlyCapStdout_Decoded(t *testing.T) {
	installFakeGHOnPath(t, fmt.Sprintf("printf '['\nhead -c %d /dev/zero | tr '\\0' ' '\nprintf ']'\n", maxProbeStdoutBytes-2))

	var buf bytes.Buffer
	got, _ := probeEscalationAnswer("o/r", 99, 100, testNonce, &answerProbeBudget{}, grantAllPermission, &buf)
	if got != AnswerProbeAnchorMismatch {
		t.Fatalf("probe = %q, want AnswerProbeAnchorMismatch (exactly-max payload must decode); log: %q", got, buf.String())
	}
	if strings.Contains(buf.String(), "exceeded") {
		t.Fatalf("exactly-max payload must not be reported as truncated, got: %q", buf.String())
	}
}

// TestProbeEscalationAnswer_LingeringGrandchild_TimedOutSingleLine pins the
// timeout classification (#944): a gh that exits 0 but leaves a backgrounded
// child holding stdout open is released by ghWaitDelay, classifies as
// errGhTimeout, and logs one `timed out` record (never the multi-line
// errors.Join text of the generic failure line). Takes about ghCallWaitDelay,
// shortened here so the test does not wait out the production 5s.
func TestProbeEscalationAnswer_LingeringGrandchild_TimedOutSingleLine(t *testing.T) {
	setGhCallBounds(t, ghTimeout, shortGhWaitDelay)
	installFakeGHOnPath(t, "(sleep 10 &)\nexit 0\n")

	var buf bytes.Buffer
	start := time.Now()
	got, _ := probeEscalationAnswer("o/r", 99, 100, testNonce, &answerProbeBudget{}, grantAllPermission, &buf)
	elapsed := time.Since(start)
	if got != AnswerProbeUnresolved {
		t.Fatalf("probe = %q, want AnswerProbeUnresolved", got)
	}
	if elapsed < ghCallWaitDelay {
		t.Fatalf("probe returned after %v, want >= the WaitDelay (%v): the lingering grandchild should hold the pipe until WaitDelay", elapsed, ghCallWaitDelay)
	}
	log := buf.String()
	if strings.Count(log, "\n") != 1 {
		t.Fatalf("expected exactly one log line, got: %q", log)
	}
	if !strings.Contains(log, "timed out") {
		t.Fatalf("log = %q, want it to contain %q", log, "timed out")
	}
	if strings.Contains(log, "probe failed") {
		t.Fatalf("log = %q, must not use the generic `probe failed` line for a timeout", log)
	}
}

// TestProbeEscalationAnswer_CapBoundsGhCalls covers the 51st-probe case: past
// maxAnswerProbes, no further gh call is made and every call after the cap
// resolves AnswerProbeUnresolved, with the cap-hit line logged exactly once.
func TestProbeEscalationAnswer_CapBoundsGhCalls(t *testing.T) {
	dir := t.TempDir()
	countFile := filepath.Join(dir, "calls.count")
	body := restCommentsJSON(testNonce)
	installFakeGH(t, fmt.Sprintf(`
printf 'x' >> "%s"
printf '%s'
`, countFile, body))

	const extra = 5
	var buf bytes.Buffer
	budget := &answerProbeBudget{}
	for i := 0; i < maxAnswerProbes+extra; i++ {
		got, gotID := probeEscalationAnswer("o/r", 1000+i, 100, testNonce, budget, grantAllPermission, &buf)
		want, wantID := AnswerProbeAnswered, int64(101)
		if i >= maxAnswerProbes {
			want, wantID = AnswerProbeUnresolved, 0
		}
		if got != want {
			t.Fatalf("probe[%d] = %q, want %q", i, got, want)
		}
		if gotID != wantID {
			t.Fatalf("probe[%d] answer comment ID = %d, want %d", i, gotID, wantID)
		}
	}

	data, err := os.ReadFile(countFile)
	if err != nil {
		t.Fatalf("reading call-count file: %v", err)
	}
	if len(data) != maxAnswerProbes {
		t.Fatalf("gh invoked %d time(s), want exactly maxAnswerProbes (%d)", len(data), maxAnswerProbes)
	}

	capMsg := fmt.Sprintf("escalation answer probe cap (%d) reached", maxAnswerProbes)
	if got := strings.Count(buf.String(), capMsg); got != 1 {
		t.Fatalf("cap-hit line naming %q logged %d time(s), want exactly 1: %q", capMsg, got, buf.String())
	}
}

// -- #827/#849: resolveAnswerProbes (label-scoped per-pass loop) -------------

// TestResolveAnswerProbes_OnlyProbesInputNeededTickets mirrors
// countAttempts' loop precedent (reconcile_run.go's RunReconcileOnce): only
// tickets carrying labelInputNeeded are ever probed; a Planned/Working ticket
// never causes a gh call at all. Ticket #2 has no matching plan in
// planByTicket, so its anchor is unset and it resolves without ever shelling
// out to gh (proving the anchor-unset short-circuit is wired through
// resolveAnswerProbes, not just probeEscalationAnswer in isolation).
func TestResolveAnswerProbes_OnlyProbesInputNeededTickets(t *testing.T) {
	installFakeGH(t, "echo 'gh must not be invoked' >&2\nexit 1\n")

	tickets := []Ticket{
		{Repo: "o/r", Number: 1, Labels: []string{"Planned"}},
		{Repo: "o/r", Number: 2, Labels: []string{"Input Needed"}},
	}
	got, ids := resolveAnswerProbes(tickets, map[string]*Plan{}, nil)
	if _, ok := got[planKey("o/r", 1)]; ok {
		t.Errorf("a Planned ticket must never be probed, got entry: %+v", got)
	}
	if got[planKey("o/r", 2)] != AnswerProbeAnchorUnset {
		t.Errorf("Input Needed ticket with no matched plan probe = %q, want AnswerProbeAnchorUnset", got[planKey("o/r", 2)])
	}
	if len(ids) != 0 {
		t.Errorf("no ticket was answered, so the answer-comment-ID map must be empty, got: %+v", ids)
	}
}

// permissionRoutingGhScript builds a fake `gh` shell script that discriminates
// the write-permission endpoint (`.../collaborators/<login>/permission`) from
// every other call (routed to commentsBody, e.g. the comments-thread probe),
// so a single fixture can serve resolveAnswerProbes' real, unmocked
// permission-cache wiring end to end (#882) -- unlike probeEscalationAnswer's
// own direct-call tests above, which inject grantAllPermission and never
// reach a real permission gh call at all.
func permissionRoutingGhScript(commentsBody, permission string) string {
	return fmt.Sprintf(`
case "$*" in
  */permission) printf '{"permission":%q}' ;;
  *) printf '%s' ;;
esac
`, permission, commentsBody)
}

// TestResolveAnswerProbes_UsesMatchedPlanAnchorFields covers the plan index
// wiring end to end: a matched Plan's EscalationCommentID/EscalationNonce
// are threaded into the REST probe, and a real gh call is made when the
// anchor is well-formed. The qualifying commenter (octocat) is additionally
// seeded with write permission via permissionRoutingGhScript (#882): without
// it, the real (unmocked) permission gate would deny the answer.
func TestResolveAnswerProbes_UsesMatchedPlanAnchorFields(t *testing.T) {
	installFakeGH(t, permissionRoutingGhScript(restCommentsJSON(testNonce), "write"))

	tickets := []Ticket{
		{Repo: "o/r", Number: 2, Labels: []string{"Input Needed"}},
		{Repo: "o/r", Number: 3, Labels: []string{"Input Needed"}},
	}
	planByTicket := map[string]*Plan{
		planKey("o/r", 2): {Repo: "o/r", TicketID: 2, EscalationCommentID: 100, EscalationNonce: testNonce},
	}
	got, ids := resolveAnswerProbes(tickets, planByTicket, nil)
	if got[planKey("o/r", 2)] != AnswerProbeAnswered {
		t.Errorf("probe = %q, want AnswerProbeAnswered", got[planKey("o/r", 2)])
	}
	// #910: the ID map carries the answering comment for an Answered ticket
	// and has no entry at all for a ticket that was not answered (ticket 3
	// has no matched plan, so its anchor is unset).
	if ids[planKey("o/r", 2)] != 101 {
		t.Errorf("answer comment ID for the answered ticket = %d, want 101", ids[planKey("o/r", 2)])
	}
	if _, ok := ids[planKey("o/r", 3)]; ok {
		t.Errorf("a non-answered ticket must have no answer-comment-ID entry, got: %+v", ids)
	}
}

// -- #882: resolveAnswerProbes' real per-pass permission-cache wiring -------

// TestResolveAnswerProbes_PermissionCacheDedupesSameLoginAcrossTickets covers
// the Test Strategy table's resolveAnswerProbes cache/dedup row: one login
// (octocat) answering two different tickets' escalations in the SAME repo,
// within a single resolveAnswerProbes pass, must cost exactly one
// write-permission gh call, not two -- the plan's Assumptions ("cache is
// constructed inside resolveAnswerProbes").
func TestResolveAnswerProbes_PermissionCacheDedupesSameLoginAcrossTickets(t *testing.T) {
	dir := t.TempDir()
	permCountFile := filepath.Join(dir, "perm.count")
	script := fmt.Sprintf(`
case "$*" in
  */permission)
    printf 'x' >> %q
    printf '{"permission":"write"}'
    ;;
  *)
    printf '%s'
    ;;
esac
`, permCountFile, restCommentsJSON(testNonce))
	installFakeGH(t, script)

	tickets := []Ticket{
		{Repo: "o/r", Number: 1, Labels: []string{"Input Needed"}},
		{Repo: "o/r", Number: 2, Labels: []string{"Input Needed"}},
	}
	planByTicket := map[string]*Plan{
		planKey("o/r", 1): {Repo: "o/r", TicketID: 1, EscalationCommentID: 100, EscalationNonce: testNonce},
		planKey("o/r", 2): {Repo: "o/r", TicketID: 2, EscalationCommentID: 100, EscalationNonce: testNonce},
	}
	got, ids := resolveAnswerProbes(tickets, planByTicket, nil)
	if got[planKey("o/r", 1)] != AnswerProbeAnswered || got[planKey("o/r", 2)] != AnswerProbeAnswered {
		t.Fatalf("got = %+v, want both tickets AnswerProbeAnswered", got)
	}
	if ids[planKey("o/r", 1)] != 101 || ids[planKey("o/r", 2)] != 101 {
		t.Fatalf("answer comment IDs = %+v, want 101 for both tickets", ids)
	}

	data, err := os.ReadFile(permCountFile)
	if err != nil {
		t.Fatalf("reading permission call-count file: %v", err)
	}
	if len(data) != 1 {
		t.Fatalf("write-permission gh calls = %d, want exactly 1 (same repo+login answering two tickets in one pass must dedupe, #882)", len(data))
	}
}

// TestResolveAnswerProbes_PermissionCacheDoesNotPersistAcrossPasses covers
// the plan's Assumptions: the cache is constructed inside resolveAnswerProbes
// and dies with the pass -- never persisted, never carried across passes.
// Two independent resolveAnswerProbes calls for the same ticket/login must
// each make their own gh call.
func TestResolveAnswerProbes_PermissionCacheDoesNotPersistAcrossPasses(t *testing.T) {
	dir := t.TempDir()
	permCountFile := filepath.Join(dir, "perm.count")
	script := fmt.Sprintf(`
case "$*" in
  */permission)
    printf 'x' >> %q
    printf '{"permission":"write"}'
    ;;
  *)
    printf '%s'
    ;;
esac
`, permCountFile, restCommentsJSON(testNonce))
	installFakeGH(t, script)

	tickets := []Ticket{{Repo: "o/r", Number: 1, Labels: []string{"Input Needed"}}}
	planByTicket := map[string]*Plan{
		planKey("o/r", 1): {Repo: "o/r", TicketID: 1, EscalationCommentID: 100, EscalationNonce: testNonce},
	}
	resolveAnswerProbes(tickets, planByTicket, nil)
	resolveAnswerProbes(tickets, planByTicket, nil)

	data, err := os.ReadFile(permCountFile)
	if err != nil {
		t.Fatalf("reading permission call-count file: %v", err)
	}
	if len(data) != 2 {
		t.Fatalf("write-permission gh calls across two independent resolveAnswerProbes passes = %d, want exactly 2 (the cache must not persist across passes, #882)", len(data))
	}
}
