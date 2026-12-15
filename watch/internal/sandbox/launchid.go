package sandbox

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"regexp"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
)

// LaunchIDEnvName is the per-exec env var carrying a sandbox launch's unique
// ID into the container (#1252). The process probe reads the ID from the
// agent's environment on both tmux and Herdr. In tmux the launcher first
// records the ID on the pane so the orphan reaper can check pane liveness.
// The ID is scoped to the exec because the container survives each launch.
const LaunchIDEnvName = "CENCI_LAUNCH_ID"

// RunLaunchIDEnvName is the variable a caller (`cenci run`) sets to hand
// `cenci open` a launch ID it generated itself (#1658), so the caller can record
// the ID before the launch exists. When set and non-empty it must satisfy
// ValidLaunchID; `cenci open` then records it as the pane's @cenci-launch-id and
// forwards it as the exec's LaunchIDEnvName instead of generating one, and a
// malformed value refuses the launch before any runtime call. It is a separate
// name from LaunchIDEnvName on purpose: that variable can be inherited from an
// enclosing sandbox session, and an inherited ID must never become a new
// launch's identity.
const RunLaunchIDEnvName = "CENCI_RUN_LAUNCH_ID"

// HerdrScopeEnvName is the per-exec env var a launch from a direct Herdr Core
// terminal carries once the launcher has recorded its launch ID as that
// terminal's cenci.launch.<id>=1 label (#1884). Its value is the Core endpoint's scope
// (herdr.TerminalScope, 32 lowercase hex). The orphan scanner judges a paneless
// row by Core's label state only when this marker is present and names the Core
// the scanner talks to; a launch whose label write failed never carries it, so
// it is never judged (fail open).
const HerdrScopeEnvName = "CENCI_SANDBOX_HERDR_SCOPE"

// SandboxContainerEnvName and SandboxRuntimeEnvName are the per-exec env vars
// that carry the container a launch lives in and the runtime that runs it,
// next to LaunchIDEnvName (#1292). The launcher exports all three together
// on each tracked attach. `cenci pipeline label --transition working` reads them
// to record the launch on the ticket's pipeline state; the CENCI_SANDBOX_
// prefix is the launcher-variable convention (docs/cli-conventions.md).
const (
	SandboxContainerEnvName = "CENCI_SANDBOX_CONTAINER"
	SandboxRuntimeEnvName   = "CENCI_SANDBOX_RUNTIME"
)

// ValidLaunchRuntime reports whether rt is a runtime a launch may record: the
// closed set docker/podman. Anything else (including "") is rejected, so a
// recorded runtime can never reach an exec argv as a command name of the
// writer's choosing.
func ValidLaunchRuntime(rt string) bool {
	return rt == "docker" || rt == "podman"
}

// The tmux pane user options a launch records on its own pane (#1252). The
// launch ID is the identity the reaper matches; the container and runtime
// let a later consumer (#1253) find the container a pane's launch lives in.
const (
	PaneOptionLaunchID  = "@cenci-launch-id"
	PaneOptionContainer = "@cenci-container"
	PaneOptionRuntime   = "@cenci-runtime"
)

// launchIDBytes is the entropy of one launch ID (hex-encoded to twice as many
// characters).
const launchIDBytes = 16

// launchIDPattern is the launch-ID contract: 32 lowercase hex characters.
var launchIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// NewLaunchID returns a fresh launch ID: launchIDBytes from crypto/rand,
// lowercase hex. It always satisfies ValidLaunchID.
func NewLaunchID() (string, error) {
	b := make([]byte, launchIDBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate launch id: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// ValidLaunchID reports whether s is a well-formed launch ID. Anything else
// (including the scan's malformedFieldMarker) is malformed and never signaled.
func ValidLaunchID(s string) bool {
	return launchIDPattern.MatchString(s)
}

// ValidPaneID reports whether s is a real tmux pane id (`%<digits>`).
func ValidPaneID(s string) bool {
	return panePattern.MatchString(s)
}

// ValidSocketPath reports whether s is a usable tmux socket path: absolute,
// no tab or newline, length-bounded (see tmux.ValidSocket, the one definition).
func ValidSocketPath(s string) bool {
	return tmux.ValidSocket(s)
}

// malformedFieldMarker is the fixed value the in-container scan prints in place
// of a TMUX_PANE, CENCI_TMUX_SOCKET or CENCI_LAUNCH_ID value that is not a
// well-formed field (so it can neither forge nor shift scan rows). It matches
// none of panePattern, tmux.ValidSocket or the launch-ID shape, so a sanitized
// field always fails open host-side. tests/reap-orphans.test.sh hard-codes the
// same string.
const malformedFieldMarker = "__MALFORMED__"
