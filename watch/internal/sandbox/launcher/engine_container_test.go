package launcher

import (
	"bytes"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
)

// -- printStaleContainerNotice (ticket #947) --------------------------------
//
// staleContainerNoticeSubstring is the load-bearing fragment of the
// post-rebuild stale-container notice (watch rule #446: assert exact phrase,
// not a bare non-empty-output check).
const staleContainerNoticeSubstring = "still use the previous image"

// TestBuildRepoImage_RunningContainerOnOldImage_PrintsStaleNotice pins AC #1:
// a running sandbox container created from the just-rebuilt image reference,
// whose create-time image ID differs from the freshly built image's ID,
// produces a one-line stdout notice naming it.
func TestBuildRepoImage_RunningContainerOnOldImage_PrintsStaleNotice(t *testing.T) {
	e, _ := buildEngine(t, false)
	t.Setenv("FAKE_PS", "claude-cenci-myrepo\n")
	t.Setenv("FAKE_CONTAINER_IMAGES", "claude-cenci-myrepo=cenci-sandbox-myrepo:latest|sha256:old")

	if err := e.BuildRepoImage("/repo", "cenci-sandbox-myrepo:latest"); err != nil {
		t.Fatalf("BuildRepoImage: %v", err)
	}

	out := e.Stdout.(*bytes.Buffer).String()
	if !strings.Contains(out, staleContainerNoticeSubstring) {
		t.Errorf("expected a stale-container notice containing %q, got:\n%s", staleContainerNoticeSubstring, out)
	}
	if !strings.Contains(out, "claude-cenci-myrepo") {
		t.Errorf("expected the notice to name claude-cenci-myrepo, got:\n%s", out)
	}
	if !strings.Contains(out, "cenci sandbox stop") {
		t.Errorf("expected the notice to include the `cenci sandbox stop <name>` remedy, got:\n%s", out)
	}
}

// TestBuildRepoImage_RunningContainerOnFreshImage_NoStaleNotice pins AC #3: a
// running container already on the freshly built image ID (cache-hit / no-op
// rebuild) produces no notice.
func TestBuildRepoImage_RunningContainerOnFreshImage_NoStaleNotice(t *testing.T) {
	e, _ := buildEngine(t, false)
	t.Setenv("FAKE_PS", "claude-cenci-myrepo\n")
	t.Setenv("FAKE_CONTAINER_IMAGES", "claude-cenci-myrepo=cenci-sandbox-myrepo:latest|sha256:fresh")

	if err := e.BuildRepoImage("/repo", "cenci-sandbox-myrepo:latest"); err != nil {
		t.Fatalf("BuildRepoImage: %v", err)
	}

	out := e.Stdout.(*bytes.Buffer).String()
	if strings.Contains(out, staleContainerNoticeSubstring) {
		t.Errorf("expected no stale-container notice when the running container is already on the fresh image, got:\n%s", out)
	}
}

// TestBuildMonolith_RunningContainerOnOldImage_PrintsStaleNotice pins AC #2:
// the same notice fires for a monolith rebuild, naming containers still on
// cenci-sandbox:latest's superseded image ID.
func TestBuildMonolith_RunningContainerOnOldImage_PrintsStaleNotice(t *testing.T) {
	e, _ := buildEngine(t, true) // base missing -> built implicitly first
	t.Setenv("FAKE_PS", "codex-cenci-agentstack\n")
	t.Setenv("FAKE_CONTAINER_IMAGES", "codex-cenci-agentstack=cenci-sandbox:latest|sha256:old")

	if err := e.BuildMonolith(); err != nil {
		t.Fatalf("BuildMonolith: %v", err)
	}

	out := e.Stdout.(*bytes.Buffer).String()
	if !strings.Contains(out, staleContainerNoticeSubstring) {
		t.Errorf("expected a stale-container notice containing %q, got:\n%s", staleContainerNoticeSubstring, out)
	}
	if !strings.Contains(out, "codex-cenci-agentstack") {
		t.Errorf("expected the notice to name codex-cenci-agentstack, got:\n%s", out)
	}
}

// TestBuildRepoImage_StoppedContainerOnOldImage_NoStaleNotice pins AC #4: a
// stopped container on the old image produces no notice, because the probe
// uses running-only `ps` (never `ps -a`) — the stopped container is scripted
// into FAKE_PS_ALL, which the fake only answers for a `ps -a` invocation, and
// is deliberately left out of FAKE_PS.
func TestBuildRepoImage_StoppedContainerOnOldImage_NoStaleNotice(t *testing.T) {
	e, callLog := buildEngine(t, false)
	t.Setenv("FAKE_PS_ALL", "claude-cenci-stopped\n")
	t.Setenv("FAKE_CONTAINER_IMAGES", "claude-cenci-stopped=cenci-sandbox-myrepo:latest|sha256:old")

	if err := e.BuildRepoImage("/repo", "cenci-sandbox-myrepo:latest"); err != nil {
		t.Fatalf("BuildRepoImage: %v", err)
	}

	out := e.Stdout.(*bytes.Buffer).String()
	if strings.Contains(out, staleContainerNoticeSubstring) {
		t.Errorf("expected no stale-container notice for a stopped container, got:\n%s", out)
	}

	calls := readCallLog(t, callLog)
	if containsPrefix(calls, "ps -a") {
		t.Errorf("expected the probe to never run `ps -a`; calls:\n%s", strings.Join(calls, "\n"))
	}
	if containsLineWithAll(calls, "{{.Image}}", "claude-cenci-stopped") {
		t.Errorf("expected no per-container inspect for a container the running-only ps never listed; calls:\n%s", strings.Join(calls, "\n"))
	}
}

// TestBuildRepoImage_NonSandboxContainerOnOldImage_NoStaleNotice pins AC #5:
// a running container whose name fails sandbox.IsSandboxContainerName is
// never named — RunningSandboxContainers filters it out before the
// per-container probe ever runs.
func TestBuildRepoImage_NonSandboxContainerOnOldImage_NoStaleNotice(t *testing.T) {
	e, callLog := buildEngine(t, false)
	t.Setenv("FAKE_PS", "some-other-container\n")
	t.Setenv("FAKE_CONTAINER_IMAGES", "some-other-container=cenci-sandbox-myrepo:latest|sha256:old")

	if err := e.BuildRepoImage("/repo", "cenci-sandbox-myrepo:latest"); err != nil {
		t.Fatalf("BuildRepoImage: %v", err)
	}

	out := e.Stdout.(*bytes.Buffer).String()
	if strings.Contains(out, staleContainerNoticeSubstring) {
		t.Errorf("expected no stale-container notice for a non-sandbox container name, got:\n%s", out)
	}

	calls := readCallLog(t, callLog)
	if containsLineWithAll(calls, "{{.Image}}", "some-other-container") {
		t.Errorf("expected no per-container inspect for a name that fails IsSandboxContainerName; calls:\n%s", strings.Join(calls, "\n"))
	}
}

// TestBuildRepoImage_MultipleStaleContainers_OneLineSorted pins AC #6:
// multiple stale containers are reported on a single line, names sorted
// lexicographically regardless of `ps`'s reported order.
func TestBuildRepoImage_MultipleStaleContainers_OneLineSorted(t *testing.T) {
	e, _ := buildEngine(t, false)
	t.Setenv("FAKE_PS", "codex-cenci-myrepo\nclaude-cenci-myrepo\n")
	t.Setenv("FAKE_CONTAINER_IMAGES", "codex-cenci-myrepo=cenci-sandbox-myrepo:latest|sha256:old claude-cenci-myrepo=cenci-sandbox-myrepo:latest|sha256:old2")

	if err := e.BuildRepoImage("/repo", "cenci-sandbox-myrepo:latest"); err != nil {
		t.Fatalf("BuildRepoImage: %v", err)
	}

	out := e.Stdout.(*bytes.Buffer).String()
	if n := strings.Count(out, staleContainerNoticeSubstring); n != 1 {
		t.Errorf("expected exactly one stale-container notice line, got %d; output:\n%s", n, out)
	}
	if !strings.Contains(out, "claude-cenci-myrepo, codex-cenci-myrepo") {
		t.Errorf("expected the notice to name both containers, sorted lexicographically (claude before codex), got:\n%s", out)
	}
}

// TestBuildRepoImage_NoRunningContainers_PrintsNothing pins AC #7: with no
// running containers at all, no stale-container notice is printed.
func TestBuildRepoImage_NoRunningContainers_PrintsNothing(t *testing.T) {
	e, _ := buildEngine(t, false)

	if err := e.BuildRepoImage("/repo", "cenci-sandbox-myrepo:latest"); err != nil {
		t.Fatalf("BuildRepoImage: %v", err)
	}

	out := e.Stdout.(*bytes.Buffer).String()
	if strings.Contains(out, staleContainerNoticeSubstring) {
		t.Errorf("expected no stale-container notice when nothing is running, got:\n%s", out)
	}
}

// TestBuildBase_NeverProbesContainers pins that BuildBase is excluded by
// construction (ticket Decision): no `ps` and no `inspect` call of any shape
// at all — BuildBase never even reaches imageCurrent, since it always runs
// unconditionally.
func TestBuildBase_NeverProbesContainers(t *testing.T) {
	e, callLog := buildEngine(t, true)

	if err := e.BuildBase(); err != nil {
		t.Fatalf("BuildBase: %v", err)
	}

	calls := readCallLog(t, callLog)
	for _, c := range calls {
		if strings.HasPrefix(c, "ps") {
			t.Errorf("BuildBase must never call ps; calls:\n%s", strings.Join(calls, "\n"))
		}
		if strings.Contains(c, "inspect") {
			t.Errorf("BuildBase must never call inspect; calls:\n%s", strings.Join(calls, "\n"))
		}
	}
}

// TestBuildRepoImage_ContainerProbeFails_WarnsOnStderrAndBuildSucceeds pins
// AC #9/#10: a failing ps / image inspect / per-container inspect, or
// unparsable per-container output, prints a warning to stderr naming the
// failing probe and the build still returns nil (exit status stays 0).
func TestBuildRepoImage_ContainerProbeFails_WarnsOnStderrAndBuildSucceeds(t *testing.T) {
	t.Run("exit_nonzero", func(t *testing.T) {
		e, _ := buildEngine(t, false)
		var errOut bytes.Buffer
		e.Stderr = &errOut
		t.Setenv("FAKE_PS", "claude-cenci-myrepo\n")
		t.Setenv("FAKE_INSPECT_IMAGE_EXIT", "1")

		if err := e.BuildRepoImage("/repo", "cenci-sandbox-myrepo:latest"); err != nil {
			t.Fatalf("BuildRepoImage: %v", err)
		}

		warning := errOut.String()
		if !strings.Contains(warning, "claude-cenci-myrepo") {
			t.Errorf("expected the warning to name the failing container, got:\n%s", warning)
		}
		if !strings.Contains(warning, "inspect") {
			t.Errorf("expected the warning to name the failing probe (inspect), got:\n%s", warning)
		}
	})

	t.Run("unparsable_single_field", func(t *testing.T) {
		e, _ := buildEngine(t, false)
		var errOut bytes.Buffer
		e.Stderr = &errOut
		t.Setenv("FAKE_PS", "claude-cenci-myrepo\n")
		t.Setenv("FAKE_CONTAINER_IMAGES", "claude-cenci-myrepo=garbage")

		if err := e.BuildRepoImage("/repo", "cenci-sandbox-myrepo:latest"); err != nil {
			t.Fatalf("BuildRepoImage: %v", err)
		}

		warning := errOut.String()
		if !strings.Contains(warning, "claude-cenci-myrepo") {
			t.Errorf("expected the warning to name the failing container, got:\n%s", warning)
		}
		if !strings.Contains(warning, "unparsable") {
			t.Errorf("expected the warning to describe the output as unparsable, got:\n%s", warning)
		}
	})

	t.Run("unparsable_empty", func(t *testing.T) {
		e, _ := buildEngine(t, false)
		var errOut bytes.Buffer
		e.Stderr = &errOut
		t.Setenv("FAKE_PS", "claude-cenci-myrepo\n")
		t.Setenv("FAKE_CONTAINER_IMAGES", "claude-cenci-myrepo=")

		if err := e.BuildRepoImage("/repo", "cenci-sandbox-myrepo:latest"); err != nil {
			t.Fatalf("BuildRepoImage: %v", err)
		}

		warning := errOut.String()
		if !strings.Contains(warning, "claude-cenci-myrepo") {
			t.Errorf("expected the warning to name the failing container, got:\n%s", warning)
		}
		if !strings.Contains(warning, "unparsable") {
			t.Errorf("expected the warning to describe the output as unparsable, got:\n%s", warning)
		}
	})

	t.Run("image_id_probe_fails", func(t *testing.T) {
		e, _ := buildEngine(t, false)
		var errOut bytes.Buffer
		e.Stderr = &errOut
		t.Setenv("FAKE_PS", "claude-cenci-myrepo\n")
		t.Setenv("FAKE_IMAGE_ID_EXIT", "1")

		if err := e.BuildRepoImage("/repo", "cenci-sandbox-myrepo:latest"); err != nil {
			t.Fatalf("BuildRepoImage: %v", err)
		}

		warning := errOut.String()
		if !strings.Contains(warning, "cenci-sandbox-myrepo:latest") {
			t.Errorf("expected the warning to name the freshly built image, got:\n%s", warning)
		}
		if !strings.Contains(warning, "image inspect") {
			t.Errorf("expected the warning to name the failing probe (image inspect), got:\n%s", warning)
		}
	})

	t.Run("ps_fails", func(t *testing.T) {
		e, _ := buildEngine(t, false)
		var errOut bytes.Buffer
		e.Stderr = &errOut
		t.Setenv("FAKE_PS_EXIT", "1")

		if err := e.BuildRepoImage("/repo", "cenci-sandbox-myrepo:latest"); err != nil {
			t.Fatalf("BuildRepoImage: %v", err)
		}

		warning := errOut.String()
		if !strings.Contains(warning, "docker ps") {
			t.Errorf("expected the warning to name the failing probe (docker ps), got:\n%s", warning)
		}
	})
}

// TestEnsureImage_RebuildWithRunningContainer_PrintsStaleNotice pins AC #11:
// the `cenci open` implicit rebuild through EnsureImage -> BuildSelected
// emits the notice when it attaches to a container on the superseded image.
func TestEnsureImage_RebuildWithRunningContainer_PrintsStaleNotice(t *testing.T) {
	e, _ := buildEngine(t, false) // image present, but forced stale below
	t.Setenv("FAKE_IMAGE_BASE_VERSION", "OLDTAG")
	t.Setenv("FAKE_PS", "claude-cenci-agentstack\n")
	t.Setenv("FAKE_CONTAINER_IMAGES", "claude-cenci-agentstack=cenci-sandbox:latest|sha256:old")

	scope := Scope{Image: MonolithImage}
	if err := e.EnsureImage(scope); err != nil {
		t.Fatalf("EnsureImage: %v", err)
	}

	out := e.Stdout.(*bytes.Buffer).String()
	if !strings.Contains(out, staleContainerNoticeSubstring) {
		t.Errorf("expected the implicit-rebuild path to print a stale-container notice, got:\n%s", out)
	}
	if !strings.Contains(out, "claude-cenci-agentstack") {
		t.Errorf("expected the notice to name claude-cenci-agentstack, got:\n%s", out)
	}
}

// TestCheckSelected_NeverProbesContainers pins AC #12: `--check` never
// builds and never probes containers. It legitimately still runs the
// label-format `image inspect` (imageCurrent's freshness read), so this
// asserts absence of `ps`, of the combined per-container inspect
// (`{{.Config.Image}}|{{.Image}}`), and of the image-ID inspect (`{{.Id}}`)
// specifically — not absence of `image inspect` outright.
func TestCheckSelected_NeverProbesContainers(t *testing.T) {
	e, callLog := buildEngine(t, false) // image present, current

	scope := Scope{Image: MonolithImage}
	current, err := e.CheckSelected(scope)
	if err != nil {
		t.Fatalf("CheckSelected: %v", err)
	}
	if !current {
		t.Errorf("CheckSelected(current image) current = false, want true")
	}

	calls := readCallLog(t, callLog)
	for _, c := range calls {
		if strings.HasPrefix(c, "ps") {
			t.Errorf("CheckSelected must never call ps; calls:\n%s", strings.Join(calls, "\n"))
		}
		if strings.Contains(c, "{{.Image}}") {
			t.Errorf("CheckSelected must never run the per-container inspect probe; calls:\n%s", strings.Join(calls, "\n"))
		}
		if strings.Contains(c, "{{.Id}}") {
			t.Errorf("CheckSelected must never run the image-ID inspect probe; calls:\n%s", strings.Join(calls, "\n"))
		}
	}
}

// TestBuildRepoImage_ContainerOnDifferentRepoImage_NoStaleNotice pins the
// decision (b) guard: a running container whose create-time image reference
// does NOT match the rebuilt tag produces no notice, even though its image
// ID differs — this is the cross-image false positive an ID-only comparison
// would have produced. A filtered-out container is a silent skip, never a
// probe failure, so stderr must stay empty too.
func TestBuildRepoImage_ContainerOnDifferentRepoImage_NoStaleNotice(t *testing.T) {
	e, _ := buildEngine(t, false)
	var errOut bytes.Buffer
	e.Stderr = &errOut
	t.Setenv("FAKE_PS", "claude-cenci-otherrepo\n")
	t.Setenv("FAKE_CONTAINER_IMAGES", "claude-cenci-otherrepo=cenci-sandbox-otherrepo:latest|sha256:old")

	if err := e.BuildRepoImage("/repo", "cenci-sandbox-myrepo:latest"); err != nil {
		t.Fatalf("BuildRepoImage: %v", err)
	}

	out := e.Stdout.(*bytes.Buffer).String()
	if strings.Contains(out, staleContainerNoticeSubstring) {
		t.Errorf("expected no stale-container notice for a container on an unrelated repo image, got:\n%s", out)
	}
	if errOut.String() != "" {
		t.Errorf("expected a filtered-out container to be a silent skip, not a probe-failure warning, got stderr:\n%s", errOut.String())
	}
}

// TestBuildMonolith_ContainerOnRepoImage_NoStaleNotice pins the same guard
// for a monolith rebuild (the update-agent / agent-volume-bootstrap blast
// radius via EnsureMonolithImage), and pins that "cenci-sandbox-velka:latest"
// does not suffix-match "cenci-sandbox:latest" (the leading "/" in
// sameImageRef's suffix check is load-bearing).
func TestBuildMonolith_ContainerOnRepoImage_NoStaleNotice(t *testing.T) {
	e, _ := buildEngine(t, true) // image missing entirely -> EnsureMonolithImage builds it
	t.Setenv("FAKE_PS", "claude-cenci-velka\n")
	t.Setenv("FAKE_CONTAINER_IMAGES", "claude-cenci-velka=cenci-sandbox-velka:latest|sha256:old")

	if err := e.EnsureMonolithImage(); err != nil {
		t.Fatalf("EnsureMonolithImage: %v", err)
	}

	out := e.Stdout.(*bytes.Buffer).String()
	if strings.Contains(out, staleContainerNoticeSubstring) {
		t.Errorf("expected no stale-container notice for a per-repo-image container on a monolith rebuild, got:\n%s", out)
	}
}

// TestBuildRepoImage_PodmanPrefixedImageRef_PrintsStaleNotice guards the
// false-negative regression a strict-equality reference filter would
// introduce: podman normalizes local images with a "localhost/" prefix, so
// sameImageRef must still match "localhost/cenci-sandbox-velka:latest"
// against the rebuilt tag "cenci-sandbox-velka:latest".
func TestBuildRepoImage_PodmanPrefixedImageRef_PrintsStaleNotice(t *testing.T) {
	e, _ := buildEngine(t, false)
	t.Setenv("FAKE_PS", "claude-cenci-velka\n")
	t.Setenv("FAKE_CONTAINER_IMAGES", "claude-cenci-velka=localhost/cenci-sandbox-velka:latest|sha256:old")

	if err := e.BuildRepoImage("/repo", "cenci-sandbox-velka:latest"); err != nil {
		t.Fatalf("BuildRepoImage: %v", err)
	}

	out := e.Stdout.(*bytes.Buffer).String()
	if !strings.Contains(out, staleContainerNoticeSubstring) {
		t.Errorf("expected a stale-container notice for a podman-prefixed matching reference, got:\n%s", out)
	}
	if !strings.Contains(out, "claude-cenci-velka") {
		t.Errorf("expected the notice to name claude-cenci-velka, got:\n%s", out)
	}
}

// -- RefreshRunningPlugins ------------------------------------------------

// wantClaudeRefreshCmd/wantCodexRefreshCmd (#1002, red phase): the trailing
// plugin-list arguments in each provision_*/update_* call now expand
// ${CENCI_SANDBOX_PLUGINS-cenci cenci-watch} in-container instead of the
// literal "cenci cenci-watch" pair, so the same command works for
// RefreshRunningPlugins' repo-less host-wide sweep, the scoped exec path, and
// the one-shot volume update path -- each container resolves its own list
// from its own create-time env (or falls back to the default pair when the
// var is unset, e.g. a legacy container predating this ticket). The THIRD
// positional "cenci" in "provision_plugins <dir> cenci matteobortolazzo/cenci
// ..." is the marketplace name, not a plugin, and stays literal -- only the
// trailing plugin-list portion changes (plan Risks: wrong positional
// replaced).
const wantClaudeRefreshCmd = `source /usr/local/bin/lib/migrate-settings.sh && heal_plugin_installs /home/dev/.claude/plugins && provision_plugins /home/dev/.claude/plugins cenci matteobortolazzo/cenci ${CENCI_SANDBOX_PLUGINS-cenci cenci-watch} && update_plugins /home/dev/.claude/plugins cenci 0 ${CENCI_SANDBOX_PLUGINS-cenci cenci-watch}`

const wantCodexRefreshCmd = codexRefreshGuard + `source /usr/local/bin/lib/migrate-settings.sh && provision_codex_plugins /home/dev/.codex cenci matteobortolazzo/cenci ${CENCI_SANDBOX_PLUGINS-cenci cenci-watch} && update_codex_plugins /home/dev/.codex cenci 0 ${CENCI_SANDBOX_PLUGINS-cenci cenci-watch}`

// refreshRuntimeEngine wires an Engine to a fake docker that answers `ps
// --format {{.Names}}` with psOutput and fails `exec` calls whose target
// container name (argv[4], after `exec -u dev`) is in failNames — so
// RefreshRunningPlugins tests can drive the mixed-container/best-effort
// paths without a real container runtime.
func refreshRuntimeEngine(t *testing.T, psOutput string, failNames ...string) (*Engine, string) {
	t.Helper()
	dir := t.TempDir()
	callLogPath := filepath.Join(dir, "calls.txt")
	body := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %s
if [ "$1" = ps ]; then
  printf '%%s' %s
  exit 0
fi
if [ "$1" = exec ]; then
  target="$4"
  for f in %s; do
    if [ "$target" = "$f" ]; then
      exit 1
    fi
  done
  exit 0
fi
exit 0
`, exectest.ShellQuote(callLogPath), exectest.ShellQuote(psOutput), strings.Join(failNames, " "))
	exectest.WriteExecutable(t, filepath.Join(dir, "docker"), body)
	t.Setenv("PATH", dir)

	var out bytes.Buffer
	return &Engine{
		Runtime:  "docker",
		AssetDir: "/assets",
		BaseTag:  "abc123def456",
		Stdin:    strings.NewReader(""),
		Stdout:   &out,
		Stderr:   &out,
	}, callLogPath
}

// TestRefreshRunningPlugins_RefreshesEachRunningContainerByAgent pins the
// mixed-container happy path: every running claude-cenci-*/codex-cenci-*
// container gets exec'd with -u dev and its agent-specific ttl-0 refresh
// command.
func TestRefreshRunningPlugins_RefreshesEachRunningContainerByAgent(t *testing.T) {
	e, callLog := refreshRuntimeEngine(t, "claude-cenci-agentstack\ncodex-cenci-otherrepo\n")

	if err := e.RefreshRunningPlugins(); err != nil {
		t.Fatalf("RefreshRunningPlugins: %v", err)
	}

	calls := readCallLog(t, callLog)
	wantClaude := "exec -u dev claude-cenci-agentstack /bin/bash -c " + wantClaudeRefreshCmd
	if !containsLine(calls, wantClaude) {
		t.Errorf("expected claude refresh exec %q; calls:\n%s", wantClaude, strings.Join(calls, "\n"))
	}
	wantCodex := "exec -u dev codex-cenci-otherrepo /bin/bash -c " + wantCodexRefreshCmd
	if !containsLine(calls, wantCodex) {
		t.Errorf("expected codex refresh exec %q; calls:\n%s", wantCodex, strings.Join(calls, "\n"))
	}
}

// Execute the actual in-container Bash command with a process table and
// plugin helpers local to the fixture. The fake runtime never contacts Docker.
func TestRefreshRunningPluginsProtectsCodexHooks(t *testing.T) {
	for _, tc := range []struct {
		mode    string
		blocked bool
	}{
		{"active", true}, {"native", true}, {"unreadable", true},
		{"partial", true}, {"during-provision", true}, {"during-update", true},
		{"legacy-active", true}, {"idle", false}, {"legacy-idle", false}, {"disabled", false},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			dir := t.TempDir()
			exectest.WriteExecutable(t, filepath.Join(dir, "docker"), `#!/bin/bash
if [[ $1 == ps ]]; then
    printf 'codex-cenci-project\nclaude-cenci-other\n'
    exit 0
fi
[[ $1 == exec && $2 == -u && $3 == dev ]] || exit 1
if [[ $4 == claude-cenci-other ]]; then echo other-refreshed; exit 0; fi
[[ $4 == codex-cenci-project ]] || exit 1
shift 4
unset CENCI_SANDBOX_PLUGINS
if [[ $MODE == disabled ]]; then export CENCI_SANDBOX_PLUGINS=""; fi
export CENCI_AGENT_CLI=fixture_codex
source() { :; }
provision_codex_plugins() {
    if (( $# > 3 )) && [[ $MODE != during-update ]]; then
        if [[ $MODE == legacy-* ]]; then
            if [[ $MODE == legacy-active ]]; then export MODE=active; fi
            codex plugin add cenci@cenci >/dev/null 2>&1 || :
            return
        fi
        if [[ $MODE == during-provision ]]; then export MODE=active; fi
        "$CENCI_AGENT_CLI" plugin add cenci@cenci >/dev/null 2>&1 || :
    fi
}
update_codex_plugins() {
    if (( $# > 3 )); then
        "$CENCI_AGENT_CLI" plugin marketplace upgrade cenci >/dev/null 2>&1
        if [[ $MODE == during-update ]]; then export MODE=active; fi
        "$CENCI_AGENT_CLI" plugin add cenci-watch@cenci >/dev/null 2>&1 || :
    fi
}
exec 3>&1
export -f source provision_codex_plugins update_codex_plugins
exec "$@"
`)
			exectest.WriteExecutable(t, filepath.Join(dir, "fixture_codex"), `#!/bin/bash
[[ "$CENCI_AGENT_CLI" == fixture_codex ]] || exit 2
if [[ "$1 $2" == "plugin add" ]]; then echo "replaced $3" >&3; fi
`)
			exectest.WriteExecutable(t, filepath.Join(dir, "ps"), `#!/bin/bash
[[ "$*" == "-u $EUID -o pid= -o state= -o comm=" ]] || exit 2
case "$MODE" in
    unreadable) exit 1 ;;
    partial) printf '42 S bash\n'; exit 0 ;;
esac
printf '%s S bash\n' "$PPID"
case "$MODE" in
    active|disabled) printf '19 S codex\n' ;;
    native) printf '19 R codex-aarch64-u\n' ;;
    idle) printf '19 Z codex\n20 S codex-helper\n' ;;
esac
`)
			t.Setenv("PATH", dir)
			t.Setenv("MODE", tc.mode)
			var out bytes.Buffer
			e := &Engine{Runtime: "docker", Stdout: &out, Stderr: &out}
			err := e.RefreshRunningPlugins()
			got := out.String()
			if !strings.Contains(got, "other-refreshed") {
				t.Fatalf("missed independent container: %v, %s", err, got)
			}
			if tc.blocked {
				if err == nil || !strings.Contains(err.Error(), "codex-cenci-project") ||
					!strings.Contains(err.Error(), "hooks") || strings.Contains(got, "replaced") {
					t.Fatalf("expected refusal before any hook replacement: %v, %s", err, got)
				}
				return
			}
			want := tc.mode == "idle" || tc.mode == "legacy-idle"
			if err != nil || strings.Contains(got, "replaced cenci@cenci") != want || strings.Contains(got, "replaced cenci-watch@cenci") != want {
				t.Fatalf("unexpected plugin refresh: %v, %s", err, got)
			}
		})
	}
}

// TestRefreshRunningPlugins_SkipsNonSandboxContainerNames pins that a
// non-sandbox container running alongside sandbox containers never gets
// exec'd.
func TestRefreshRunningPlugins_SkipsNonSandboxContainerNames(t *testing.T) {
	e, callLog := refreshRuntimeEngine(t, "claude-cenci-agentstack\nsome-other-container\n")

	if err := e.RefreshRunningPlugins(); err != nil {
		t.Fatalf("RefreshRunningPlugins: %v", err)
	}

	calls := readCallLog(t, callLog)
	if containsLineWithAll(calls, "exec", "some-other-container") {
		t.Errorf("expected non-sandbox container to be skipped; calls:\n%s", strings.Join(calls, "\n"))
	}
}

// TestRefreshRunningPlugins_NoRunningContainers_PrintsNoteNoExecCalls pins
// the zero-containers case: a note is printed and no exec calls are made
// (and RefreshRunningPlugins returns no error — zero running containers is
// not a failure).
func TestRefreshRunningPlugins_NoRunningContainers_PrintsNoteNoExecCalls(t *testing.T) {
	e, callLog := refreshRuntimeEngine(t, "")

	if err := e.RefreshRunningPlugins(); err != nil {
		t.Fatalf("RefreshRunningPlugins: %v", err)
	}

	if calls := readCallLog(t, callLog); containsPrefix(calls, "exec") {
		t.Errorf("expected no exec calls when no containers are running; calls:\n%s", strings.Join(calls, "\n"))
	}
	if out := e.Stdout.(*bytes.Buffer).String(); !strings.Contains(out, "No running sandbox containers") {
		t.Errorf("expected a note about no running containers, got:\n%s", out)
	}
}

// TestRefreshRunningPlugins_OneContainerFails_OthersStillRefreshedAndErrorAggregated
// pins the best-effort contract: a single container's exec failure must not
// stop the others from being refreshed, and the failure surfaces in the
// aggregated returned error.
func TestRefreshRunningPlugins_OneContainerFails_OthersStillRefreshedAndErrorAggregated(t *testing.T) {
	e, callLog := refreshRuntimeEngine(t, "claude-cenci-agentstack\ncodex-cenci-otherrepo\n", "claude-cenci-agentstack")

	err := e.RefreshRunningPlugins()
	if err == nil {
		t.Fatal("expected an aggregated error when one container's refresh fails")
	}
	if !strings.Contains(err.Error(), "claude-cenci-agentstack") {
		t.Errorf("expected the aggregated error to name the failing container, got: %v", err)
	}

	calls := readCallLog(t, callLog)
	wantCodex := "exec -u dev codex-cenci-otherrepo /bin/bash -c " + wantCodexRefreshCmd
	if !containsLine(calls, wantCodex) {
		t.Errorf("expected the other container to still be refreshed; calls:\n%s", strings.Join(calls, "\n"))
	}
}
