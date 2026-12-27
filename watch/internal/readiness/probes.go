package readiness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/dispatch"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/pipeline"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox/launcher"
)

const probeTimeout = 8 * time.Second

// readCommand bounds both the time and the bytes retained, including a child
// holding a pipe open after the command exits. Never relay raw subprocess text.
func readCommand(dir string, argv ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1")
	cmd.WaitDelay = time.Second
	var output limitedOutput
	cmd.Stdout = &output
	err := cmd.Run()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return output.buf.Bytes(), err
}

type limitedOutput struct{ buf bytes.Buffer }

func (w *limitedOutput) Write(p []byte) (int, error) {
	if len(p) > 1024*1024-w.buf.Len() {
		return 0, errors.New("probe output too large")
	}
	return w.buf.Write(p)
}

func authStatus() (bool, error) {
	_, err := readCommand("", "gh", "auth", "status", "--hostname", "github.com", "--active")
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return err == nil, err
}

func workingHold(id dispatch.RepoIdentity) (string, error) {
	// At the limit the inventory may have been truncated. Unknown is preferable
	// to an assertion that every assigned Working ticket has a local claim.
	out, err := readCommand("", "gh", "issue", "list", "--repo", id.Repo, "--assignee", "@me", "--label", "Working", "--state", "open", "--limit", "101", "--json", "number")
	var issues []struct {
		Number int `json:"number"`
	}
	if err != nil || json.Unmarshal(out, &issues) != nil || issues == nil || len(issues) >= 101 {
		return "", errors.New("assigned Working inventory unreadable")
	}
	for _, issue := range issues {
		if issue.Number < 1 {
			return "", errors.New("invalid assigned Working ticket")
		}
		key := strconv.Itoa(issue.Number)
		state, err := pipeline.GetArtifacts(pipeline.ArtifactOpts{RepoRoot: id.Dir, ID: key})
		if err != nil {
			return "", errors.New("local pipeline claim unreadable")
		}
		if state.ID != key || !slices.Contains(state.Labels, "Working") {
			return "another runner appears active", nil
		}
	}
	return "", nil
}

type agentTarget struct {
	dir    string
	prefix []string
	cli    string // resolved agent CLI for sandbox commands; "" uses the bare name
}

func (a agentTarget) read(args ...string) ([]byte, error) {
	return readCommand(a.dir, append(slices.Clone(a.prefix), args...)...)
}

type pluginEntry struct {
	ID          string `json:"id"`
	Enabled     bool   `json:"enabled"`
	InstallPath string `json:"installPath"`
	Scope       string `json:"scope"`
	ProjectPath string `json:"projectPath"`
}

// Require a single effective enabled installation of each plugin, excluding
// records scoped to other checkouts. An ambiguous same-scope install holds.
func installedPlugin(rows []pluginEntry, id, dir string) string {
	root := ""
	scopes := map[string]bool{}
	global := false
	for _, p := range rows {
		if p.ID != id {
			continue
		}
		switch p.Scope {
		case "user", "managed":
			global = true
		case "local", "project":
			if p.ProjectPath != "" && filepath.Clean(p.ProjectPath) != filepath.Clean(dir) {
				continue
			}
		default:
			return ""
		}
		if scopes[p.Scope] || !p.Enabled || !filepath.IsAbs(p.InstallPath) || (root != "" && root != p.InstallPath) {
			return ""
		}
		scopes[p.Scope] = true
		root = p.InstallPath
	}
	if !global {
		return ""
	}
	return root
}

func (a agentTarget) hasFile(root, name string) bool {
	if !filepath.IsLocal(name) {
		return false
	}
	file := filepath.Join(root, name)
	if len(a.prefix) == 0 {
		st, err := os.Stat(file)
		return err == nil && st.Mode().IsRegular() && st.Size() > 0
	}
	_, err := a.read("sh", "-c", `test -f "$1" && test -s "$1"`, "sh", file)
	return err == nil
}

func (a agentTarget) hooksTrusted(flow, root, dir string) (bool, string) {
	if !a.hasFile(root, "hooks/hooks.json") || !a.hasFile(root, "hooks/notify.sh") || !a.hasFile(root, "hooks/bootstrap.sh") {
		return false, "watch hook manifest unavailable"
	}
	if !a.hasFile(flow, "hooks/hooks.json") || !a.hasFile(flow, "hooks/scripts/check-sensitive-files.sh") || !a.hasFile(flow, "hooks/scripts/guard-main-worktree.sh") {
		return false, "flow guards unavailable"
	}
	// Read only booleans. The Claude state file may also hold account details.
	const probe = `
set -eu
jq -e '[.hooks.PreToolUse[]?.hooks[]?.command | strings] | any(contains("guard-main-worktree.sh")) and any(contains("check-sensitive-files.sh"))' "$3/hooks/hooks.json" >/dev/null
jq -e '[.hooks.SessionStart[]?.hooks[]?.command | strings] | any(contains("${CLAUDE_PLUGIN_ROOT}/hooks/bootstrap.sh"))' "$4/hooks/hooks.json" >/dev/null
# A pilot or retired bundle has no status hooks. A missing notify handler is
# accepted only when no routine event has one, so a partly stripped one holds.
if ! jq -e '[.hooks.UserPromptSubmit[]?.hooks[]?.command | strings] | any(contains("notify.sh"))' "$4/hooks/hooks.json" >/dev/null; then
 jq -e '[.hooks | del(.PostModelSwitch) | .[]?[]?.hooks[]?.command | strings] | any(contains("${CLAUDE_PLUGIN_ROOT}/hooks/notify.sh")) | not' "$4/hooks/hooks.json" >/dev/null
 echo status-hooks-off
fi
cfg=${CLAUDE_CONFIG_DIR:-"$HOME/.claude"}
for f in /etc/claude-code/managed-settings.json /etc/claude-code/managed-settings.d/*.json "/Library/Application Support/ClaudeCode/managed-settings.json" "/Library/Application Support/ClaudeCode/managed-settings.d/"*.json "$cfg/settings.json" "$1/.claude/settings.json" "$1/.claude/settings.local.json"; do
 [ ! -e "$f" ] || jq -e 'type=="object" and ((.disableAllHooks // false) == false) and ((.allowManagedHooksOnly // false) == false)' "$f" >/dev/null || exit 3
done
if [ "$2" = host ]; then
 f="$HOME/.claude.json"
 [ -z "${CLAUDE_CONFIG_DIR:-}" ] || f="$cfg/.claude.json"
 jq -e --arg dir "$1" '.projects[$dir].hasTrustDialogAccepted == true' "$f" >/dev/null || exit 3
fi`
	location := "host"
	if len(a.prefix) > 0 {
		location = "sandbox"
	}
	out, err := a.read("sh", "-c", probe, "sh", dir, location, flow, root)
	if err != nil {
		return false, "hook settings or workspace trust unverified"
	}
	if strings.TrimSpace(string(out)) == "status-hooks-off" {
		return true, "enabled plugin guards, bootstrap registration and workspace settings verified, status hooks off"
	}
	return true, "enabled plugin guards, hook registrations and workspace settings verified"
}

func (a agentTarget) claudeChecks(r *Report, dir string) {
	out, err := a.read(a.agent("claude"), "plugin", "list", "--json")
	var rows []pluginEntry
	if err != nil || json.Unmarshal(out, &rows) != nil || rows == nil {
		r.check("plugins", "unverified", "claude plugin list", "Claude plugin inventory unreadable", true, true)
		return
	}
	flow := installedPlugin(rows, "cenci@cenci", dir)
	watchPlugin := installedPlugin(rows, "cenci-watch@cenci", dir)
	if flow == "" {
		r.check("adapters", "unsupported", "claude plugin list", "flow plugin unavailable", true, false)
	} else {
		missing := ""
		for _, wf := range requiredAdapters() {
			if !a.hasFile(flow, wf) {
				missing = wf
				break
			}
		}
		if missing != "" {
			r.check("adapters", "unsupported", "installed flow plugin", fmt.Sprintf("adapter unavailable (%s)", missing), true, false)
		} else {
			r.check("adapters", "ready", "installed flow plugin", "implementation and repair adapters present", false, false)
		}
	}
	if watchPlugin == "" {
		r.check("hooks", "unsupported", "claude plugin list", "watch plugin unavailable", true, false)
		return
	}
	ok, detail := a.hooksTrusted(flow, watchPlugin, dir)
	if !ok {
		r.check("hooks", "unverified", "watch plugin / workspace trust", detail, true, false)
	} else {
		r.check("hooks", "configured", "watch plugin / workspace trust", detail, false, false)
	}
}

// Strip no user input into command syntax. exe is resolved in the selected runtime.
// It returns what later commands must invoke: exe itself on the host and when a
// sandbox PATH has it, else the sandbox path the launcher runs the agent at. A
// fresh exec lacks the entrypoint's PATH export, so a sandbox falls back to
// $CENCI_AGENT_CLI (an absolute path whose basename is exe; the value comes from
// the container, so it is only ever quoted) and then the launcher's default.
func (a agentTarget) executable(exe string) (string, bool) {
	if len(a.prefix) == 0 {
		_, err := exec.LookPath(exe)
		return exe, err == nil
	}
	// The script names which candidate it found; only the $CENCI_AGENT_CLI value
	// crosses back, and only on one line.
	const resolve = `
if command -v "$1" >/dev/null; then echo path; exit 0; fi
p=${CENCI_AGENT_CLI:-}
case "$p" in /*) [ "${p##*/}" = "$1" ] && [ -f "$p" ] && [ -x "$p" ] && { printf 'env %s\n' "$p"; exit 0; } ;; esac
[ -f "$2" ] && [ -x "$2" ] && { echo default; exit 0; }
exit 1`
	out, err := a.read("sh", "-c", resolve, "sh", exe, launcher.AgentCLIPath(exe))
	found := strings.TrimSpace(string(out))
	if err != nil || strings.ContainsAny(found, "\r\n") {
		return "", false
	}
	switch found {
	case "path":
		return exe, true
	case "default":
		return launcher.AgentCLIPath(exe), true
	}
	if p, ok := strings.CutPrefix(found, "env "); ok && filepath.IsAbs(p) && filepath.Base(p) == exe {
		return p, true
	}
	return "", false
}

// resolveAgent records the CLI later commands must invoke, as production does
// once the client check passes.
func (a *agentTarget) resolveAgent(exe string) bool {
	cli, found := a.executable(exe)
	if found {
		a.cli = cli
	}
	return found
}

// agent names the agent CLI for a later command: the path executable resolved,
// or the bare name when none was (host targets, which use their own PATH).
func (a agentTarget) agent(name string) string {
	if a.cli != "" {
		return a.cli
	}
	return name
}
