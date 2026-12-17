package launcher

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
)

// buildEngine wires an Engine to a fake docker whose image listing is either
// empty or contains the current base and monolith image. The `image inspect`
// branch emits the combined agent-cli/base-version label format
// (`<agent-cli>|<base-version>`); tests can override either half via
// FAKE_IMAGE_AGENT_LIFECYCLE / FAKE_IMAGE_BASE_VERSION (t.Setenv) to drive the
// staleness gate without a real container runtime. The defaults
// (shared-v2/abc123def456) match the Engine's own BaseTag below, so an
// unmodified call reports "current". FAKE_IMAGE_BASE_VERSION is read with the
// `${VAR+x}` set-check (not `${VAR:-default}`) so a test can t.Setenv it to
// the empty string to simulate a legacy image whose base-version label was
// never baked at all, distinct from simply not setting it. FAKE_IMAGE_INSPECT_RAW,
// when set, replaces the whole `image inspect` line verbatim (no `|`
// separator enforced), to simulate unparsable inspect output.
//
// printStaleContainerNotice's three probes (ticket #947) are also scripted:
//
//	FAKE_IMAGE_ID       — the freshly built image's ID, answered by the
//	                      `image inspect --format '{{.Id}}'` probe. Checked
//	                      BEFORE the label-format branch above, keyed on the
//	                      distinctive `{{.Id}}` format-string token, so it
//	                      never intercepts the agent-cli/base-version probe.
//	                      Defaults to "sha256:fresh".
//	FAKE_IMAGE_ID_EXIT  — that probe's exit code (default 0); nonzero
//	                      simulates the image-ID probe itself failing.
//	FAKE_PS             — `ps --format {{.Names}}` stdout (running
//	                      containers only); consumed by
//	                      sandbox.RunningSandboxContainers. Defaults to
//	                      empty (no running containers).
//	FAKE_PS_EXIT        — the plain running-only `ps` invocation's exit code
//	                      (default 0); nonzero simulates the `ps` probe
//	                      itself failing. Never applied to `ps -a`, which
//	                      always exits 0.
//	FAKE_PS_ALL         — `ps -a ...` stdout; returned ONLY for a `ps -a`
//	                      invocation, never for the plain running-only `ps`
//	                      above, so a test can script a stopped container
//	                      here to prove the probe never widens to `-a`.
//	FAKE_CONTAINER_IMAGES — space-separated `name=<ref>|<id>` pairs, one per
//	                      container, answering the combined per-container
//	                      probe `inspect --format
//	                      '{{.Config.Image}}|{{.Image}}'` (keyed on the
//	                      distinctive `{{.Image}}` token). The fake looks up
//	                      the requested container's name and emits
//	                      `${pair#*=}` verbatim as the probe's stdout —
//	                      shell builtins only (`for`/`case`/`${var#...}`),
//	                      since PATH contains only this fake. A pair written
//	                      without a `|` (e.g. `name=garbage`) or as
//	                      `name=` naturally produces unparsable/empty probe
//	                      output with no extra knob. A container absent from
//	                      the list defaults to
//	                      "cenci-sandbox:latest|<FAKE_IMAGE_ID default>" —
//	                      the monolith tag at the fresh ID — so it is silent
//	                      either way (monolith rebuild: ref matches, ID
//	                      equal, not stale; per-repo rebuild: ref doesn't
//	                      match, skipped) and never produces a spurious
//	                      warning in an existing test.
//	FAKE_INSPECT_IMAGE_EXIT — the per-container combined probe's exit code
//	                      (default 0); nonzero simulates that probe failing
//	                      for whichever container was requested.
func buildEngine(t *testing.T, imagesMissing bool) (*Engine, string) {
	t.Helper()
	dir := t.TempDir()
	callLog := filepath.Join(dir, "calls.txt")
	images := "cenci-sandbox-base:abc123def456\\ncenci-sandbox:latest\\n"
	if imagesMissing {
		images = ""
	}
	body := `#!/bin/sh
printf '%s\n' "$*" >> ` + exectest.ShellQuote(callLog) + `
if [ "$1" = images ]; then
  printf '` + images + `'
  exit 0
fi
if [ "$1" = image ] && [ "$2" = inspect ]; then
  case "$*" in
  *'{{.Id}}'*)
    printf '%s\n' "${FAKE_IMAGE_ID:-sha256:fresh}"
    exit "${FAKE_IMAGE_ID_EXIT:-0}"
    ;;
  esac
  if [ -n "${FAKE_IMAGE_INSPECT_RAW+x}" ]; then
    printf '%s\n' "$FAKE_IMAGE_INSPECT_RAW"
    exit 0
  fi
  if [ -n "${FAKE_IMAGE_BASE_VERSION+x}" ]; then
    base="$FAKE_IMAGE_BASE_VERSION"
  else
    base="abc123def456"
  fi
  printf '%s|%s\n' "${FAKE_IMAGE_AGENT_LIFECYCLE:-shared-v2}" "$base"
  exit 0
fi
if [ "$1" = ps ]; then
  if [ "$2" = "-a" ]; then
    printf '%s' "$FAKE_PS_ALL"
    exit 0
  fi
  printf '%s' "$FAKE_PS"
  exit "${FAKE_PS_EXIT:-0}"
fi
if [ "$1" = inspect ]; then
  case "$*" in
  *'{{.Image}}'*)
    name="$4"
    result=""
    found=0
    for pair in $FAKE_CONTAINER_IMAGES; do
      case "$pair" in
      "$name="*)
        result="${pair#*=}"
        found=1
        ;;
      esac
    done
    if [ "$found" = 0 ]; then
      result="cenci-sandbox:latest|${FAKE_IMAGE_ID:-sha256:fresh}"
    fi
    printf '%s\n' "$result"
    exit "${FAKE_INSPECT_IMAGE_EXIT:-0}"
    ;;
  esac
  exit 0
fi
exit 0
`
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
	}, callLog
}
