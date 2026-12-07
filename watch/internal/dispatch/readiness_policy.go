package dispatch

import (
	"fmt"
	"strings"
)

// ReadinessPolicy describes only the policy on the confirmed remote default
// tip. BaseIssue is separate because a checkout on a feature branch can
// still supply a valid remote policy when previewing a fleet switch.
type ReadinessPolicy struct {
	Lean, Merge      bool
	Error, BaseIssue string
}

func InspectDefaultPolicy(id RepoIdentity) ReadinessPolicy {
	if id.Dir == "" {
		return ReadinessPolicy{Error: "no checkout directory"}
	}
	actual, err := SetupIdentity(id.Dir)
	if err != nil || !strings.EqualFold(actual.Repo, id.Repo) {
		return ReadinessPolicy{Error: "checkout origin does not match enrolled repository"}
	}
	branch, err := defaultBranchFn(id.Repo)
	if err != nil || invalidDefaultBranchReason(id.Dir, branch) != "" {
		return ReadinessPolicy{Error: "default branch unreadable"}
	}
	track := remoteTrackingRef(branch)
	oid, _ := readTrackingRefOID(id.Dir, track)
	if oid == "" {
		return ReadinessPolicy{Error: "default branch not fetched"}
	}
	confirmed, _ := confirmRemoteOID(id.Dir, branch, oid)
	if confirmed == "" {
		return ReadinessPolicy{Error: "fetched default branch could not be confirmed"}
	}
	p := ReadinessPolicy{BaseIssue: readinessBaseIssue(id.Dir, branch, confirmed)}
	switch probeRepoAutonomy(id.Dir, confirmed) {
	case RepoAutonomyMissing:
		return p
	case RepoAutonomyLean:
		p.Lean = true
	case RepoAutonomyInteractive:
	default:
		p.Error = "committed policy unreadable"
		return p
	}
	content, _, err := execGitSeparate(id.Dir, "show", confirmed+":"+repoConfigPath)
	if err != nil {
		p.Error = "committed policy unreadable"
		return p
	}
	summary, err := summarizePolicyBytes([]byte(content), RepoPolicySummary{})
	if err != nil {
		p.Error = "committed policy malformed"
		return p
	}
	for _, scope := range summary.Scopes {
		if scope.Present && !scope.Malformed && scope.MergeMethod == "squash" {
			p.Merge = true
			break
		}
	}
	return p
}

func readinessBaseIssue(dir, branch, oid string) string {
	current, err := execGit(dir, "symbolic-ref", "--short", "HEAD")
	if err != nil || current != branch {
		return fmt.Sprintf("checkout is not on default branch %s", branch)
	}
	ahead, err := isAncestor(dir, oid, "HEAD")
	if err != nil {
		return "base ancestry unreadable"
	}
	if ahead {
		return ""
	}
	behind, err := isAncestor(dir, "HEAD", oid)
	if err != nil {
		return "base ancestry unreadable"
	}
	if !behind {
		return "base checkout diverged"
	}
	if _, dirty := dirtyFastForwardDetail(dir, branch, oid); dirty {
		return "base checkout dirty; inspect git status"
	}
	return "base checkout awaiting fast-forward"
}
