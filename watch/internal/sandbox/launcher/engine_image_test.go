package launcher

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
)

func TestBuildBase_ArgvMatchesCenciSand(t *testing.T) {
	e, callLog := buildEngine(t, true)

	if err := e.BuildBase(); err != nil {
		t.Fatalf("BuildBase: %v", err)
	}

	want := "build -f /assets/Dockerfile.base -t cenci-sandbox-base:abc123def456 -t cenci-sandbox-base:latest /assets"
	if calls := readCallLog(t, callLog); !containsLine(calls, want) {
		t.Errorf("BuildBase argv missing %q; calls:\n%s", want, strings.Join(calls, "\n"))
	}
}

func TestBuildMonolith_BuildsBaseFirstWhenMissing(t *testing.T) {
	e, callLog := buildEngine(t, true)

	if err := e.BuildMonolith(); err != nil {
		t.Fatalf("BuildMonolith: %v", err)
	}

	calls := readCallLog(t, callLog)
	wantBase := "build -f /assets/Dockerfile.base -t cenci-sandbox-base:abc123def456 -t cenci-sandbox-base:latest /assets"
	if !containsLine(calls, wantBase) {
		t.Errorf("base build missing; calls:\n%s", strings.Join(calls, "\n"))
	}
	wantMonolith := "build --build-arg BASE_VERSION=abc123def456 --label cenci.agent-cli=shared-v2 --label cenci.base-version=abc123def456 --label cenci.tool.azure-cli=absent -t cenci-sandbox:latest -f /assets/Dockerfile /assets"
	if !containsLine(calls, wantMonolith) {
		t.Errorf("monolith build argv missing %q; calls:\n%s", wantMonolith, strings.Join(calls, "\n"))
	}
	for _, removed := range []string{"INSTALL_CLAUDE", "INSTALL_CODEX", "AGENTS_REFRESH"} {
		if containsLineWithAll(calls, removed) {
			t.Errorf("monolith build still passes removed %s argument; calls:\n%s", removed, strings.Join(calls, "\n"))
		}
	}
}

func TestBuildRepoImage_UsesRepoDockerfileContext(t *testing.T) {
	e, callLog := buildEngine(t, false) // base exists, only the repo build runs

	if err := e.BuildRepoImage("/repo", "cenci-sandbox-myrepo:latest"); err != nil {
		t.Fatalf("BuildRepoImage: %v", err)
	}

	calls := readCallLog(t, callLog)
	wantRepo := "build --build-arg BASE_VERSION=abc123def456 --label cenci.agent-cli=shared-v2 --label cenci.base-version=abc123def456 --label cenci.tool.azure-cli=unverified -t cenci-sandbox-myrepo:latest -f /repo/.cenci/Dockerfile /repo/.cenci"
	if !containsLine(calls, wantRepo) {
		t.Errorf("repo build argv missing %q; calls:\n%s", wantRepo, strings.Join(calls, "\n"))
	}
	if containsPrefix(calls, "build -f /assets/Dockerfile.base") {
		t.Errorf("base rebuilt although inspect succeeded; calls:\n%s", strings.Join(calls, "\n"))
	}
}

// capabilityEngine wires an Engine to a fake docker whose `image inspect`
// prints FAKE_LABELS_JSON verbatim (what `{{json .Config.Labels}}` prints) and
// exits FAKE_LABELS_EXIT (default 0). Every argv is logged, one line per call.
func capabilityEngine(t *testing.T, baseTag string) (*Engine, string) {
	t.Helper()
	dir := t.TempDir()
	callLog := filepath.Join(dir, "calls.txt")
	body := `#!/bin/sh
printf '%s\n' "$*" >> ` + exectest.ShellQuote(callLog) + `
if [ "$1" = image ] && [ "$2" = inspect ]; then
  printf '%s\n' "$FAKE_LABELS_JSON"
  exit "${FAKE_LABELS_EXIT:-0}"
fi
exit 0
`
	exectest.WriteExecutable(t, filepath.Join(dir, "docker"), body)
	t.Setenv("PATH", dir)
	t.Setenv("FAKE_LABELS_JSON", "")
	t.Setenv("FAKE_LABELS_EXIT", "")
	var out bytes.Buffer
	return &Engine{Runtime: "docker", AssetDir: "/assets", BaseTag: baseTag, Stdin: strings.NewReader(""), Stdout: &out, Stderr: &out}, callLog
}

// P3: the classifier reads one image's labels and default-denies everything
// it cannot prove. Only an exact "present" with a recorded base-version equal
// to the engine's tag is supported; "present" with no base-version to compare
// is unverifiable (imageCurrent treats an empty base-version as not provable
// drift too), never stale.
func TestAzureCLICapability(t *testing.T) {
	const current = "abc123def456"
	const image = "cenci-sandbox-myrepo:latest"
	labels := func(azure, base string) string {
		return `{"cenci.tool.azure-cli":"` + azure + `","cenci.base-version":"` + base + `"}`
	}
	tests := []struct {
		name        string
		labels      string
		exit        string
		noEngineTag bool
		want        imageCapability
	}{
		{name: "present with the current base tag", labels: labels("present", current), want: imageCapabilitySupported},
		{name: "absent with the current base tag", labels: labels("absent", current), want: imageCapabilityUnsupported},
		{name: "absent with another base tag", labels: labels("absent", "000000000000"), want: imageCapabilityUnsupported},
		{name: "absent with no base-version label", labels: `{"cenci.tool.azure-cli":"absent"}`, want: imageCapabilityUnsupported},
		{name: "unverified", labels: labels("unverified", current), want: imageCapabilityUnverifiable},
		{name: "no azure label", labels: `{"cenci.base-version":"` + current + `"}`, want: imageCapabilityUnverifiable},
		{name: "empty label object", labels: `{}`, want: imageCapabilityUnverifiable},
		{name: "null labels", labels: `null`, want: imageCapabilityUnverifiable},
		{name: "failed inspect", labels: labels("present", current), exit: "1", want: imageCapabilityUnverifiable},
		{name: "present with another base tag", labels: labels("present", "000000000000"), want: imageCapabilityStale},
		{name: "present with an empty base-version", labels: labels("present", ""), want: imageCapabilityUnverifiable},
		{name: "present with no base-version label", labels: `{"cenci.tool.azure-cli":"present"}`, want: imageCapabilityUnverifiable},
		{name: "present while the engine has no base tag", labels: labels("present", current), noEngineTag: true, want: imageCapabilityUnverifiable},
		{name: "capitalized present", labels: labels("Present", current), want: imageCapabilityUnverifiable},
		{name: "yes", labels: labels("yes", current), want: imageCapabilityUnverifiable},
		{name: "present with surrounding space", labels: labels(" present ", current), want: imageCapabilityUnverifiable},
		{name: "empty azure value", labels: labels("", current), want: imageCapabilityUnverifiable},
		{name: "malformed JSON", labels: `{"cenci.tool.azure-cli":"present"`, want: imageCapabilityUnverifiable},
		{name: "not a JSON object", labels: `["present"]`, want: imageCapabilityUnverifiable},
		{name: "empty output", labels: ``, want: imageCapabilityUnverifiable},
		{name: "boolean azure value", labels: `{"cenci.tool.azure-cli":true,"cenci.base-version":"` + current + `"}`, want: imageCapabilityUnverifiable},
		{name: "non-string label elsewhere", labels: `{"cenci.tool.azure-cli":"present","cenci.base-version":"` + current + `","other":1}`, want: imageCapabilityUnverifiable},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tag := current
			if tc.noEngineTag {
				tag = ""
			}
			e, callLog := capabilityEngine(t, tag)
			t.Setenv("FAKE_LABELS_JSON", tc.labels)
			t.Setenv("FAKE_LABELS_EXIT", tc.exit)

			if got := e.azureCLICapability(image); got != tc.want {
				t.Errorf("azureCLICapability(%q) with labels %s = %q, want %q", image, tc.labels, got, tc.want)
			}
			wantArgv := "image inspect --format {{json .Config.Labels}} " + image
			if calls := readCallLog(t, callLog); len(calls) != 1 || calls[0] != wantArgv {
				t.Errorf("runtime calls = %q, want exactly [%q]", calls, wantArgv)
			}
		})
	}
}

func TestEnsureImage_SkipsBuildWhenPresent(t *testing.T) {
	e, callLog := buildEngine(t, false)

	scope := Scope{Image: MonolithImage}
	if err := e.EnsureImage(scope); err != nil {
		t.Fatalf("EnsureImage: %v", err)
	}

	if calls := readCallLog(t, callLog); containsPrefix(calls, "build") {
		t.Errorf("EnsureImage built although the image exists; calls:\n%s", strings.Join(calls, "\n"))
	}
}

// baseDriftNoticeSubstring is the load-bearing fragment of the base-drift
// rebuild notice (per watch rule #446, tests assert this exact phrase rather
// than a bare non-empty-output check, so the drift and missing-image build
// paths stay distinguishable).
const baseDriftNoticeSubstring = "built against an older sandbox base"

// TestEnsureImage_RebuildsWhenBaseVersionStale pins the ticket-#493 fix: an
// image whose agent-cli label is current but whose baked cenci.base-version
// label no longer matches the engine's BaseTag must be treated as stale and
// rebuilt, even though the plain agent-cli check alone would call it current.
func TestEnsureImage_RebuildsWhenBaseVersionStale(t *testing.T) {
	e, callLog := buildEngine(t, false) // image present
	t.Setenv("FAKE_IMAGE_BASE_VERSION", "OLDTAG")

	scope := Scope{Image: MonolithImage}
	if err := e.EnsureImage(scope); err != nil {
		t.Fatalf("EnsureImage: %v", err)
	}

	if calls := readCallLog(t, callLog); !containsPrefix(calls, "build") {
		t.Errorf("expected a rebuild when the baked base-version label is stale; calls:\n%s", strings.Join(calls, "\n"))
	}
}

// TestEnsureImage_SkipsWhenBaseVersionCurrent is the companion positive case:
// an image whose baked base-version label matches the engine's current
// BaseTag must not be rebuilt (no regression to the missing-image-only fast
// path).
func TestEnsureImage_SkipsWhenBaseVersionCurrent(t *testing.T) {
	e, callLog := buildEngine(t, false) // image present
	t.Setenv("FAKE_IMAGE_BASE_VERSION", "abc123def456")

	scope := Scope{Image: MonolithImage}
	if err := e.EnsureImage(scope); err != nil {
		t.Fatalf("EnsureImage: %v", err)
	}

	if calls := readCallLog(t, callLog); containsPrefix(calls, "build") {
		t.Errorf("expected no rebuild when the baked base-version label matches; calls:\n%s", strings.Join(calls, "\n"))
	}
}

// TestEnsureMonolithImage_RebuildsWhenBaseVersionStale is the
// EnsureMonolithImage analogue of TestEnsureImage_RebuildsWhenBaseVersionStale
// — the ticket's "both monolith and per-repo images honor the check"
// acceptance criterion.
func TestEnsureMonolithImage_RebuildsWhenBaseVersionStale(t *testing.T) {
	e, callLog := buildEngine(t, false) // image present
	t.Setenv("FAKE_IMAGE_BASE_VERSION", "OLDTAG")

	if err := e.EnsureMonolithImage(); err != nil {
		t.Fatalf("EnsureMonolithImage: %v", err)
	}

	if calls := readCallLog(t, callLog); !containsPrefix(calls, "build") {
		t.Errorf("expected the monolith to rebuild when its baked base-version label is stale; calls:\n%s", strings.Join(calls, "\n"))
	}
}

// TestEnsureImage_BaseDriftRebuild_PrintsNotice pins the ticket's optional
// follow-up (included in scope per the plan's Q&A): a rebuild triggered
// specifically by base-version drift must print a one-line stdout notice so
// the user understands why the first launch after a base change is slower.
func TestEnsureImage_BaseDriftRebuild_PrintsNotice(t *testing.T) {
	e, _ := buildEngine(t, false) // image present, agent-cli current
	t.Setenv("FAKE_IMAGE_BASE_VERSION", "OLDTAG")

	scope := Scope{Image: MonolithImage}
	if err := e.EnsureImage(scope); err != nil {
		t.Fatalf("EnsureImage: %v", err)
	}

	out := e.Stdout.(*bytes.Buffer).String()
	if !strings.Contains(out, baseDriftNoticeSubstring) {
		t.Errorf("expected a base-drift rebuild notice containing %q, got:\n%s", baseDriftNoticeSubstring, out)
	}
}

// TestEnsureImage_MissingImageBuild_NoDriftNotice is the companion negative
// case: a plain missing-image build (the pre-existing fast path, no baked
// label to compare against at all) must never print the base-drift notice —
// only a provable version mismatch counts as "drift".
func TestEnsureImage_MissingImageBuild_NoDriftNotice(t *testing.T) {
	e, callLog := buildEngine(t, true) // image missing entirely

	scope := Scope{Image: MonolithImage}
	if err := e.EnsureImage(scope); err != nil {
		t.Fatalf("EnsureImage: %v", err)
	}

	if calls := readCallLog(t, callLog); !containsPrefix(calls, "build") {
		t.Errorf("expected a build for the missing image; calls:\n%s", strings.Join(calls, "\n"))
	}
	out := e.Stdout.(*bytes.Buffer).String()
	if strings.Contains(out, baseDriftNoticeSubstring) {
		t.Errorf("expected no base-drift notice for a missing-image build, got:\n%s", out)
	}
}

// TestEnsureImage_MissingBaseVersionLabel_RebuildsWithoutDriftNotice covers a
// legacy image built before the cenci.base-version label existed at all:
// present, agent-cli-current image whose base-version label is absent (empty)
// rather than merely stale. The plan's Assumptions/Risks sections are
// explicit that an absent label can never prove drift — only a present but
// mismatched label can — so this must rebuild (current=false) without
// printing the base-drift notice, distinct from
// TestEnsureImage_MissingImageBuild_NoDriftNotice's "image missing entirely"
// case, which never reaches the inspect branch at all.
func TestEnsureImage_MissingBaseVersionLabel_RebuildsWithoutDriftNotice(t *testing.T) {
	e, callLog := buildEngine(t, false) // image present, agent-cli current
	t.Setenv("FAKE_IMAGE_BASE_VERSION", "")

	scope := Scope{Image: MonolithImage}
	if err := e.EnsureImage(scope); err != nil {
		t.Fatalf("EnsureImage: %v", err)
	}

	if calls := readCallLog(t, callLog); !containsPrefix(calls, "build") {
		t.Errorf("expected a rebuild when the base-version label is absent; calls:\n%s", strings.Join(calls, "\n"))
	}
	out := e.Stdout.(*bytes.Buffer).String()
	if strings.Contains(out, baseDriftNoticeSubstring) {
		t.Errorf("expected no base-drift notice when the base-version label is merely absent (not provably stale), got:\n%s", out)
	}
}

// TestImageCurrent_UnparsableInspectOutput_WarnsOnStderr pins the
// silent-failure fix: when `image inspect` returns output without the
// expected `<agent-cli>|<base-version>` separator (a template/runtime
// incompatibility), imageCurrent must not silently fall back to "not
// current, no error" — it must warn on Stderr so a persistent tooling bug
// doesn't look identical to a normal rebuild-needed case forever.
func TestImageCurrent_UnparsableInspectOutput_WarnsOnStderr(t *testing.T) {
	e, _ := buildEngine(t, false) // image present
	t.Setenv("FAKE_IMAGE_INSPECT_RAW", "shared-v2")

	current, baseDrift, err := e.imageCurrent(MonolithImage)
	if err != nil {
		t.Fatalf("imageCurrent: %v", err)
	}
	if current || baseDrift {
		t.Errorf("imageCurrent(unparsable output) = (%v, %v), want (false, false)", current, baseDrift)
	}

	out := e.Stderr.(*bytes.Buffer).String()
	if !strings.Contains(out, "unparsable") {
		t.Errorf("expected a Stderr warning about unparsable image inspect output, got:\n%s", out)
	}
}

// pluginHintCount returns how many times the plugin-refresh hint appears in
// the engine's captured output.
func pluginHintCount(e *Engine) int {
	return strings.Count(e.Stdout.(*bytes.Buffer).String(), "cenci sandbox update-plugins")
}

// The pipeline plugins live in home volumes, not image layers, so every
// user-invoked build must remind exactly once that existing sandboxes refresh
// via `cenci sandbox update-plugins` (#423).
func TestBuildBase_PrintsPluginRefreshHint(t *testing.T) {
	e, _ := buildEngine(t, true)

	if err := e.BuildBase(); err != nil {
		t.Fatalf("BuildBase: %v", err)
	}

	if n := pluginHintCount(e); n != 1 {
		t.Errorf("plugin refresh hint printed %d times, want 1; output:\n%s", n, e.Stdout.(*bytes.Buffer).String())
	}
}

func TestBuildMonolith_PrintsPluginRefreshHintOnce(t *testing.T) {
	e, _ := buildEngine(t, true) // base missing → built implicitly first

	if err := e.BuildMonolith(); err != nil {
		t.Fatalf("BuildMonolith: %v", err)
	}

	if n := pluginHintCount(e); n != 1 {
		t.Errorf("plugin refresh hint printed %d times, want 1; output:\n%s", n, e.Stdout.(*bytes.Buffer).String())
	}
}

func TestBuildRepoImage_PrintsPluginRefreshHintOnce(t *testing.T) {
	e, _ := buildEngine(t, true) // base missing → built implicitly first

	if err := e.BuildRepoImage("/repo", "cenci-sandbox-myrepo:latest"); err != nil {
		t.Fatalf("BuildRepoImage: %v", err)
	}

	if n := pluginHintCount(e); n != 1 {
		t.Errorf("plugin refresh hint printed %d times, want 1; output:\n%s", n, e.Stdout.(*bytes.Buffer).String())
	}
}

// -- CheckSelected ----------------------------------------------------------

// TestCheckSelected_CurrentImage_ReturnsTrueNoBuild pins the happy path for
// the ticket-#519 `--check` gate: an already-current image reports
// current=true and never triggers a build (CheckSelected must only read
// freshness, never rebuild).
func TestCheckSelected_CurrentImage_ReturnsTrueNoBuild(t *testing.T) {
	e, callLog := buildEngine(t, false) // image present, agent-cli + base-version current

	scope := Scope{Image: MonolithImage}
	current, err := e.CheckSelected(scope)
	if err != nil {
		t.Fatalf("CheckSelected: %v", err)
	}
	if !current {
		t.Errorf("CheckSelected(current image) current = false, want true")
	}

	if calls := readCallLog(t, callLog); containsPrefix(calls, "build") {
		t.Errorf("CheckSelected must never build; calls:\n%s", strings.Join(calls, "\n"))
	}
}

// TestCheckSelected_MissingImage_ReturnsFalseNoBuild pins the missing-image
// case: CheckSelected reports current=false without attempting to build the
// missing image (unlike EnsureImage/BuildSelected).
func TestCheckSelected_MissingImage_ReturnsFalseNoBuild(t *testing.T) {
	e, callLog := buildEngine(t, true) // image missing entirely

	scope := Scope{Image: MonolithImage}
	current, err := e.CheckSelected(scope)
	if err != nil {
		t.Fatalf("CheckSelected: %v", err)
	}
	if current {
		t.Errorf("CheckSelected(missing image) current = true, want false")
	}

	if calls := readCallLog(t, callLog); containsPrefix(calls, "build") {
		t.Errorf("CheckSelected must never build; calls:\n%s", strings.Join(calls, "\n"))
	}
}

// TestCheckSelected_StaleAgentCLILabel_ReturnsFalseNoBuild pins the stale
// agent-cli label case (image present, base-version current, but the baked
// agent-cli label no longer matches imageAgentLifecycleValue).
func TestCheckSelected_StaleAgentCLILabel_ReturnsFalseNoBuild(t *testing.T) {
	e, callLog := buildEngine(t, false) // image present
	t.Setenv("FAKE_IMAGE_AGENT_LIFECYCLE", "shared-v1")

	scope := Scope{Image: MonolithImage}
	current, err := e.CheckSelected(scope)
	if err != nil {
		t.Fatalf("CheckSelected: %v", err)
	}
	if current {
		t.Errorf("CheckSelected(stale agent-cli label) current = true, want false")
	}

	if calls := readCallLog(t, callLog); containsPrefix(calls, "build") {
		t.Errorf("CheckSelected must never build; calls:\n%s", strings.Join(calls, "\n"))
	}
}

// TestCheckSelected_BaseVersionDrift_ReturnsFalseNoBuild pins the
// base-version-drift case (image present, agent-cli label current, but the
// baked cenci.base-version label no longer matches the engine's BaseTag).
func TestCheckSelected_BaseVersionDrift_ReturnsFalseNoBuild(t *testing.T) {
	e, callLog := buildEngine(t, false) // image present
	t.Setenv("FAKE_IMAGE_BASE_VERSION", "OLDTAG")

	scope := Scope{Image: MonolithImage}
	current, err := e.CheckSelected(scope)
	if err != nil {
		t.Fatalf("CheckSelected: %v", err)
	}
	if current {
		t.Errorf("CheckSelected(base-version drift) current = true, want false")
	}

	if calls := readCallLog(t, callLog); containsPrefix(calls, "build") {
		t.Errorf("CheckSelected must never build; calls:\n%s", strings.Join(calls, "\n"))
	}
}
