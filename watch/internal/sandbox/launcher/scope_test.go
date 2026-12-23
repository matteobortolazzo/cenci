package launcher

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
)

func TestSlugify(t *testing.T) {
	cases := []struct{ in, want string }{
		{"my-project", "my-project"},
		{"MyProject", "myproject"},
		{"My Project", "my-project"},
		{"a/b", "a-b"},
		{"under_score.dot-dash", "under_score.dot-dash"},
		// One dash per RUNE, not per byte: É (2 bytes) → one dash.
		{"Émoji Repo", "-moji-repo"},
		{"naïve", "na-ve"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := Slugify(tc.in); got != tc.want {
			t.Errorf("Slugify(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestAgentCLIVolumeName_IsGlobalPerAgent(t *testing.T) {
	if got := AgentCLIVolumeName("claude"); got != "cenci-agent-cli-claude" {
		t.Errorf("Claude volume = %q", got)
	}
	if got := AgentCLIVolumeName("codex"); got != "cenci-agent-cli-codex" {
		t.Errorf("Codex volume = %q", got)
	}
}

func TestComputeWorkdir(t *testing.T) {
	if got := ComputeWorkdir("/home/u/repo", "/home/u/repo"); got != "/workspace" {
		t.Errorf("repo root: got %q, want /workspace", got)
	}
	if got := ComputeWorkdir("/home/u/repo", "/home/u/repo/sub/dir"); got != "/workspace/sub/dir" {
		t.Errorf("subdir: got %q, want /workspace/sub/dir", got)
	}
}

func TestComputeLegacyWorkdir(t *testing.T) {
	if got := ComputeLegacyWorkdir("/home/u/Repos", "/home/u/Repos/proj"); got != "/workspace/proj" {
		t.Errorf("inside: got %q, want /workspace/proj", got)
	}
	if got := ComputeLegacyWorkdir("/home/u/Repos", "/somewhere/else"); got != "/workspace" {
		t.Errorf("outside: got %q, want /workspace", got)
	}
	// Sibling directory whose name merely extends workspaceHost as a string
	// (e.g. "Repos-evil") must NOT be treated as inside the workspace: the
	// prefix check needs a path-separator boundary, not a bare HasPrefix.
	if got := ComputeLegacyWorkdir("/home/user/Repos", "/home/user/Repos-evil/x"); got != "/workspace" {
		t.Errorf("sibling dir with extended name: got %q, want /workspace", got)
	}
}

func TestHasRepoImageAndSelectImage(t *testing.T) {
	repo := t.TempDir()
	if HasRepoImage(repo) {
		t.Error("HasRepoImage true without .cenci/Dockerfile")
	}
	if got := SelectImage(repo, "proj"); got != "cenci-sandbox:latest" {
		t.Errorf("SelectImage without repo Dockerfile = %q, want cenci-sandbox:latest", got)
	}

	writeFile(t, filepath.Join(repo, ".cenci", "Dockerfile"), "FROM cenci-sandbox-base:latest\n")
	if !HasRepoImage(repo) {
		t.Error("HasRepoImage false with .cenci/Dockerfile present")
	}
	if got := SelectImage(repo, "proj"); got != "cenci-sandbox-proj:latest" {
		t.Errorf("SelectImage with repo Dockerfile = %q, want cenci-sandbox-proj:latest", got)
	}
}

func TestComputeScope_LegacyMode(t *testing.T) {
	// A bare temp dir is not a git repo, so scope falls back to the legacy
	// shared-workspace scheme.
	cwd := t.TempDir()
	home := t.TempDir()

	scope := ComputeScope("claude", "", cwd, home)
	if scope.WorkspaceScope != "legacy" {
		t.Fatalf("WorkspaceScope = %q, want legacy", scope.WorkspaceScope)
	}
	if scope.ContainerName != "claude-cenci-default" {
		t.Errorf("ContainerName = %q, want claude-cenci-default", scope.ContainerName)
	}
	if scope.VolumeName != "claude-cenci-home-default" {
		t.Errorf("VolumeName = %q, want claude-cenci-home-default", scope.VolumeName)
	}
	if scope.Hostname != "sandbox-default" {
		t.Errorf("Hostname = %q, want sandbox-default", scope.Hostname)
	}
	if scope.Image != "cenci-sandbox:latest" {
		t.Errorf("Image = %q, want cenci-sandbox:latest", scope.Image)
	}
	if want := filepath.Join(home, "Repos"); scope.WorkspaceBindHost != want {
		t.Errorf("WorkspaceBindHost = %q, want %q", scope.WorkspaceBindHost, want)
	}
	if scope.Workdir != "/workspace" {
		t.Errorf("Workdir = %q, want /workspace (cwd outside workspace host)", scope.Workdir)
	}

	named := ComputeScope("codex", "mybox", cwd, home)
	if named.ContainerName != "codex-cenci-mybox" {
		t.Errorf("named ContainerName = %q, want codex-cenci-mybox", named.ContainerName)
	}
	if named.VolumeName != "codex-cenci-home-mybox" {
		t.Errorf("named VolumeName = %q, want codex-cenci-home-mybox", named.VolumeName)
	}
}

func TestComputeScope_RepoMode(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}

	parent := t.TempDir()
	repo := filepath.Join(parent, "My Repo")
	if err := os.MkdirAll(filepath.Join(repo, "sub"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	// macOS TempDir may be a symlink; resolve like git rev-parse does.
	resolved, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatalf("eval symlinks: %v", err)
	}
	home := t.TempDir()

	scope := ComputeScope("claude", "", filepath.Join(resolved, "sub"), home)
	if scope.WorkspaceScope != "repo" {
		t.Fatalf("WorkspaceScope = %q, want repo", scope.WorkspaceScope)
	}
	if scope.ContainerName != "claude-cenci-my-repo" {
		t.Errorf("ContainerName = %q, want claude-cenci-my-repo", scope.ContainerName)
	}
	if scope.VolumeName != "claude-cenci-home-my-repo" {
		t.Errorf("VolumeName = %q, want claude-cenci-home-my-repo", scope.VolumeName)
	}
	if scope.Hostname != "sandbox-my-repo" {
		t.Errorf("Hostname = %q, want sandbox-my-repo", scope.Hostname)
	}
	if scope.RepoRoot != resolved {
		t.Errorf("RepoRoot = %q, want %q", scope.RepoRoot, resolved)
	}
	if scope.WorkspaceBindHost != resolved {
		t.Errorf("WorkspaceBindHost = %q, want %q", scope.WorkspaceBindHost, resolved)
	}
	if scope.Workdir != "/workspace/sub" {
		t.Errorf("Workdir = %q, want /workspace/sub", scope.Workdir)
	}
	if scope.Image != "cenci-sandbox:latest" || scope.UsingRepoImage {
		t.Errorf("Image/UsingRepoImage = %q/%v, want monolith/false", scope.Image, scope.UsingRepoImage)
	}

	named := ComputeScope("claude", "feature", resolved, home)
	if named.ContainerName != "claude-cenci-my-repo-feature" {
		t.Errorf("named ContainerName = %q, want claude-cenci-my-repo-feature", named.ContainerName)
	}
	if named.Workdir != "/workspace" {
		t.Errorf("repo-root Workdir = %q, want /workspace", named.Workdir)
	}

	writeFile(t, filepath.Join(repo, ".cenci", "Dockerfile"), "FROM cenci-sandbox-base:latest\n")
	withImage := ComputeScope("claude", "", resolved, home)
	if !withImage.UsingRepoImage || withImage.Image != "cenci-sandbox-my-repo:latest" {
		t.Errorf("repo image scope = %q/%v, want cenci-sandbox-my-repo:latest/true", withImage.Image, withImage.UsingRepoImage)
	}
}

// TestComputeScope_SameDirectoryNameSharesTheHomeVolume pins the exposure #1894
// documents: the home volume is named after the repository's directory, so two
// repositories with that name share it, and only an instance name the other one
// does not use separates them.
func TestComputeScope_SameDirectoryNameSharesTheHomeVolume(t *testing.T) {
	first, second := newSameNameRepo(t), newSameNameRepo(t)
	if first == second {
		t.Fatalf("fixture repositories are the same directory: %q", first)
	}
	home := t.TempDir()

	a := ComputeScope("claude", "", first, home)
	b := ComputeScope("claude", "", second, home)
	if a.RepoRoot == b.RepoRoot {
		t.Fatalf("RepoRoot = %q for both, want two repositories", a.RepoRoot)
	}
	if a.VolumeName != b.VolumeName {
		t.Errorf("VolumeName = %q and %q, want one shared home volume", a.VolumeName, b.VolumeName)
	}

	named := ComputeScope("claude", "other", second, home)
	if named.VolumeName == a.VolumeName {
		t.Errorf("named VolumeName = %q, want it to differ from the unnamed %q", named.VolumeName, a.VolumeName)
	}
	if same := ComputeScope("claude", "other", first, home); same.VolumeName != named.VolumeName {
		t.Errorf("VolumeName = %q and %q for the same instance name, want one shared home volume", same.VolumeName, named.VolumeName)
	}
}

// newSameNameRepo git-inits a repository called "api" under its own parent
// directory and returns its resolved path.
func newSameNameRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	repo := filepath.Join(t.TempDir(), "api")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	gitIn(t, repo, "init", "-q")
	resolved, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatalf("eval symlinks: %v", err)
	}
	return resolved
}

// TestComputeScope_ImageDependsOnlyOnDockerfilePresence pins the #1808 setting:
// `sandbox.enabled` controls only whether setup generates .cenci/Dockerfile.
// The launcher chooses the image by whether that file exists, whatever the flag
// says (no config file, false, true, the legacy alias or a malformed value).
func TestComputeScope_ImageDependsOnlyOnDockerfilePresence(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}

	configs := []struct {
		name string
		body string // "" means write no config file at all
	}{
		{"no config file", ""},
		{"flag false", `{"sandbox":{"enabled":false}}`},
		{"flag true", `{"sandbox":{"enabled":true}}`},
		{"legacy alias true", `{"sandboxEnabled":true}`},
		{"malformed flag", `{"sandbox":{"enabled":"yes"}}`},
	}
	for _, withFile := range []bool{false, true} {
		for _, cfg := range configs {
			name := cfg.name + "/dockerfile missing"
			if withFile {
				name = cfg.name + "/dockerfile present"
			}
			t.Run(name, func(t *testing.T) {
				repo := filepath.Join(t.TempDir(), "My Repo")
				if err := os.MkdirAll(repo, 0o755); err != nil {
					t.Fatalf("mkdir: %v", err)
				}
				if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
					t.Fatalf("git init: %v\n%s", err, out)
				}
				resolved, err := filepath.EvalSymlinks(repo)
				if err != nil {
					t.Fatalf("eval symlinks: %v", err)
				}
				if cfg.body != "" {
					writeFile(t, filepath.Join(repo, ".cenci", "config.json"), cfg.body)
				}
				if withFile {
					writeFile(t, filepath.Join(repo, ".cenci", "Dockerfile"), "FROM cenci-sandbox-base:latest\n")
				}

				scope := ComputeScope("claude", "", resolved, t.TempDir())
				wantImage, wantRepoImage := MonolithImage, false
				if withFile {
					wantImage, wantRepoImage = "cenci-sandbox-my-repo:latest", true
				}
				if scope.Image != wantImage || scope.UsingRepoImage != wantRepoImage {
					t.Errorf("Image/UsingRepoImage = %q/%v, want %q/%v", scope.Image, scope.UsingRepoImage, wantImage, wantRepoImage)
				}
			})
		}
	}
}

// TestScopeForContainer covers the support-bundle path (ticket #573): unlike
// ComputeScope, which derives scope from the current cwd/repo,
// ScopeForContainer derives it directly from an already-known container name
// (as listed by `cenci sandbox ls` / ListContainers) — support-bundle never
// resolves a repo or workspace for the containers it reports on, so
// Workspace/RepoRoot stay zero.
func TestScopeForContainer(t *testing.T) {
	scope := ScopeForContainer("claude-cenci-myrepo", "cenci-sandbox:latest")
	if scope.ContainerName != "claude-cenci-myrepo" {
		t.Errorf("ContainerName = %q, want claude-cenci-myrepo", scope.ContainerName)
	}
	if scope.VolumeName != "claude-cenci-home-myrepo" {
		t.Errorf("VolumeName = %q, want claude-cenci-home-myrepo", scope.VolumeName)
	}
	if scope.Image != "cenci-sandbox:latest" {
		t.Errorf("Image = %q, want cenci-sandbox:latest", scope.Image)
	}

	multiDash := ScopeForContainer("codex-cenci-x-inst", "cenci-sandbox-x:latest")
	if multiDash.VolumeName != "codex-cenci-home-x-inst" {
		t.Errorf("VolumeName = %q, want codex-cenci-home-x-inst", multiDash.VolumeName)
	}

	// A container name without a "-cenci-" separator can't be re-derived into
	// a home-volume name (there's no reliable split point), so VolumeName
	// stays empty rather than guessing.
	noMarker := ScopeForContainer("some-other-container", "cenci-sandbox:latest")
	if noMarker.VolumeName != "" {
		t.Errorf("VolumeName for a non-cenci container name = %q, want empty", noMarker.VolumeName)
	}

	// Workspace/repo fields are irrelevant for a support-bundle collection
	// pass over an already-known container and must stay zero.
	if scope.WorkspaceBindHost != "" || scope.RepoRoot != "" || scope.Workdir != "" || scope.WorkspaceScope != "" {
		t.Errorf("expected zero workspace/repo fields, got %+v", scope)
	}
}

// TestDindVolumeNameForContainer covers ticket #596: direct coverage of
// dindVolumeNameForContainer, which mirrors volumeNameForContainer but
// inserts "dind-" instead of "home-" right after the shared cenciMarker.
func TestDindVolumeNameForContainer(t *testing.T) {
	if got := dindVolumeNameForContainer("claude-cenci-myrepo"); got != "claude-cenci-dind-myrepo" {
		t.Errorf("dindVolumeNameForContainer(%q) = %q, want %q", "claude-cenci-myrepo", got, "claude-cenci-dind-myrepo")
	}
	// A --name-suffixed container name.
	if got := dindVolumeNameForContainer("claude-cenci-my-repo-feature"); got != "claude-cenci-dind-my-repo-feature" {
		t.Errorf("dindVolumeNameForContainer(%q) = %q, want %q", "claude-cenci-my-repo-feature", got, "claude-cenci-dind-my-repo-feature")
	}
	// No "-cenci-" marker to split on: there is no reliable insertion point,
	// so the function returns empty rather than guessing.
	if got := dindVolumeNameForContainer("some-other-container"); got != "" {
		t.Errorf("dindVolumeNameForContainer(%q) = %q, want empty (no cenciMarker)", "some-other-container", got)
	}
}

// TestComputeScope_DindVolumeName_RepoNamedAndLegacyEmpty covers ticket
// #596: Scope.DindVolumeName is populated (repo-scope, --name-suffixed) in
// repo mode, and stays empty in legacy mode — dind is only ever available in
// repo scope (#585, see scope.go:31-34's DindVolumeName doc comment).
func TestComputeScope_DindVolumeName_RepoNamedAndLegacyEmpty(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}

	parent := t.TempDir()
	repo := filepath.Join(parent, "My Repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	// macOS TempDir may be a symlink; resolve like git rev-parse does.
	resolved, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatalf("eval symlinks: %v", err)
	}
	home := t.TempDir()

	named := ComputeScope("claude", "feature", resolved, home)
	if named.WorkspaceScope != "repo" {
		t.Fatalf("WorkspaceScope = %q, want repo", named.WorkspaceScope)
	}
	wantSlug := Slugify(filepath.Base(resolved))
	wantVolume := "claude-cenci-dind-" + wantSlug + "-feature"
	if named.DindVolumeName != wantVolume {
		t.Errorf("repo-scope DindVolumeName = %q, want %q", named.DindVolumeName, wantVolume)
	}

	// Legacy mode (bare, non-git temp dir): dind is only ever available in
	// repo scope, so DindVolumeName must stay empty rather than pointing at
	// a volume dind can never actually use (#585).
	legacyCwd := t.TempDir()
	legacy := ComputeScope("claude", "", legacyCwd, home)
	if legacy.WorkspaceScope != "legacy" {
		t.Fatalf("WorkspaceScope = %q, want legacy", legacy.WorkspaceScope)
	}
	if legacy.DindVolumeName != "" {
		t.Errorf("legacy-scope DindVolumeName = %q, want empty (dind is only ever available in repo scope, #585)", legacy.DindVolumeName)
	}
}

// TestComputeScope_ContainerNameIsAmongRepoWorkloadContainerNames (#1290)
// pins the naming contract the dispatch memory probe depends on: dispatch
// cannot import this package, so it rebuilds each repo's workload container
// names via sandbox.RepoWorkloadContainerNames. A session started in the repo
// root must land in one of exactly those containers, for every agent, or the
// probe would silently read the wrong (or no) container.
func TestComputeScope_ContainerNameIsAmongRepoWorkloadContainerNames(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}

	repo := filepath.Join(t.TempDir(), "My Repo.v2")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	resolved, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatalf("eval symlinks: %v", err)
	}
	home := t.TempDir()

	workloads := sandbox.RepoWorkloadContainerNames(resolved)
	for _, agent := range sandbox.SupportedAgents {
		got := ComputeScope(agent, "", resolved, home).ContainerName
		if !slices.Contains(workloads, got) {
			t.Errorf("ComputeScope(%q).ContainerName = %q, want it among RepoWorkloadContainerNames(%q) = %v", agent, got, resolved, workloads)
		}
	}
}
