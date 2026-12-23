package statushooks

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestSandboxMarketplaceSetup runs the sandbox's real migration, provision
// and refresh helpers. Only the two external marketplace CLIs are simulated.
// Exercise the installed manifests, including the independent Flow guards.
func TestSandboxMarketplaceSetup(t *testing.T) {
	jq, err := exec.LookPath("jq")
	if err != nil {
		if os.Getenv("CI") == "true" {
			t.Fatal(err)
		}
		t.Skip("sandbox settings migration requires jq")
	}
	t.Setenv("CENCI_TEST_SENTINEL", "not-for-child-processes")
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	// As in Flow's own suite, /tmp would exempt the entire checkout.
	project, err := os.MkdirTemp("/var/tmp", "cenci-watch-setup-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(project) })
	for client, dir := range map[string]string{"claude": "hooks", "codex": "codex"} {
		for _, mode := range []string{"released", "simulated"} {
			t.Run(client+"/"+mode, func(t *testing.T) {
				// Match the sandbox's /home/dev even if host TMPDIR has spaces.
				home := filepath.Join(project, client+"-"+mode)
				env := []string{"HOME=" + home, "PATH=/usr/bin:/bin:" + filepath.Dir(jq), "GIT_CONFIG_NOSYSTEM=1"}
				policy, provider, count := reviewed, "watch", 6
				if mode == "simulated" {
					policy, provider, count = simulatedRelease(client), "core", 0
				}
				published := render(t, policy, client, marketplace(t, client))
				// Always prepare earlier stages, even for -run .../repeat.
				for _, stage := range []string{"fresh", "upgrade", "repeat"} {
					ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
					cmd := exec.CommandContext(ctx, "/bin/bash", "-c", sandboxBoot, "sandbox", root, dir, stage)
					cmd.Env, cmd.Dir, cmd.Stdin = env, project, bytes.NewReader(published)
					cmd.WaitDelay = time.Second
					out, err := cmd.CombinedOutput()
					cancel()
					if err != nil || len(out) != 0 {
						t.Fatalf("sandbox %s: %v: %s", stage, err, out)
					}
					t.Run(stage, func(t *testing.T) {
						installed, err := os.ReadFile(filepath.Join(home, "cache/cenci-watch", dir, "hooks.json"))
						if err != nil {
							t.Fatal(err)
						}
						if got := policy.inspect(client, bytes.NewReader(installed)); got != provider {
							t.Fatalf("installed %s registrations, want %s", got, provider)
						}
						got := replay(t, client, installed)
						if got.notifyCalls != count || got.wrapperProcesses != count || got.bootstrapProcesses != 1 {
							t.Fatalf("unexpected delivery from installed bundle: %+v", got)
						}
						checkInstalledGuards(t, project, filepath.Join(home, "cache/cenci"), dir, env)
					})
				}
			})
		}
	}
}

func checkInstalledGuards(t *testing.T, project, plugin, dir string, env []string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(plugin, dir, "hooks.json"))
	if err != nil {
		t.Fatal(err)
	}
	root := "CLAUDE_PLUGIN_ROOT"
	if dir == "codex" {
		root = "PLUGIN_ROOT"
	}
	var guards []string
	for _, entry := range decode(t, raw)["hooks"].(object)["PreToolUse"].([]any) {
		group := entry.(object)
		if group["matcher"] == "Write|Edit" {
			for _, handler := range group["hooks"].([]any) {
				guards = append(guards, handler.(object)["command"].(string))
			}
		}
	}
	if len(guards) != 2 {
		t.Fatalf("expected two installed Write guards, got %v", guards)
	}
	for _, tc := range []struct{ file, guard, reason string }{
		{".plans/.env", "check-sensitive-files.sh", "Refusing to write to environment file"},
		{"source.go", "guard-main-worktree.sh", "targets the main worktree"},
	} {
		denials := 0
		for _, command := range guards {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
			cmd.Dir, cmd.Env, cmd.WaitDelay = project, append(env, root+"="+plugin), time.Second
			cmd.Stdin = bytes.NewReader(encode(t, object{"tool_name": "Write", "tool_input": object{"file_path": filepath.Join(project, tc.file)}}))
			out, err := cmd.CombinedOutput()
			cancel()
			if err != nil {
				if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 2 ||
					!strings.Contains(command, tc.guard) || !strings.Contains(string(out), tc.reason) {
					t.Fatalf("guard %s: %v: %s", command, err, out)
				}
				denials++
			}
		}
		if denials != 1 {
			t.Fatalf("want one independent denial for %s, got %d", tc.file, denials)
		}
	}
}

// Offline marketplace boundary. Populate a local cache from the repository's
// catalog and expose its versions through the native install/list shapes.
const sandboxBoot = `
set -euo pipefail
test -z "${CENCI_TEST_SENTINEL-}"
repo=$1 dir=$2 stage=$3
source "$repo/sandbox/lib/migrate-settings.sh"
source "$repo/sandbox/lib/codex-config.sh"
git init -q
mkdir -p .cenci "$HOME/.claude/plugins" "$HOME/.codex"
echo '{}' > .cenci/config.json
cat > "$HOME/published"
plugins="$HOME/.claude/plugins"
market="$plugins/marketplaces/cenci"
if [[ $dir == codex ]]; then
    plugins="$HOME/.codex"
    market="$plugins/.tmp/marketplaces/cenci"
fi
catalog="$market/.claude-plugin/marketplace.json"
meta="$plugins/installed_plugins.json"
settings="$HOME/.claude/settings.json"
config="$HOME/.codex/config.toml"
if [[ $stage == fresh ]]; then
    echo '{"plugins":{}}' > "$meta"
    echo '{}' > "$settings"
elif [[ $stage == upgrade ]]; then
    jq '.plugins["cenci-watch@cenci"][0].version="0.0.0"' "$meta" > "$meta.new"
    mv "$meta.new" "$meta"
    cp "$repo/watch/plugin/$dir/hooks.json" "$HOME/cache/cenci-watch/$dir/hooks.json"
    echo '{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"mine"}]}]},"enabledPlugins":{"personal@local":true}}' > "$settings"
    printf '[tui]\nstatus_line = ["model"]\n' > "$config"
    jq '{hooks}' "$settings" > "$HOME/.codex/hooks.json"
    cp "$HOME/.codex/hooks.json" "$HOME/personal.json"
fi
: > "$HOME/changes"
CENCI_AGENT_CLI=offline
claude() { exit 88; }
codex() { exit 88; }
offline() {
    local name key dest version src
    case "$dir:$*" in
        codex:plugin\ marketplace\ list) if [[ -f $catalog ]]; then echo "cenci local"; fi; return 0 ;;
        *:"plugin marketplace add matteobortolazzo/cenci"|hooks:"plugin marketplace update cenci"|codex:"plugin marketplace upgrade cenci")
            mkdir -p "$market/.claude-plugin" && cp "$repo/.claude-plugin/marketplace.json" "$catalog"; return ;;
        codex:"plugin list") jq -r '.plugins|keys[] + " installed"' "$meta"; return ;;
        codex:"plugin list --json") jq '{installed:[.plugins|to_entries[]|{pluginId:.key,version:.value[0].version}]}' "$meta"; return ;;
        hooks:"plugin install "*' --scope user'|hooks:"plugin update "*' --scope user'|codex:"plugin add "*) ;;
        *) return 1 ;;
    esac
    key=$3 name=${3%@cenci}
    [[ $key == cenci@cenci || $key == cenci-watch@cenci ]] || return 1
    dest="$HOME/cache/$name"
    version=$(jq -er --arg n "$name" '.plugins[]|select(.name==$n)|.version' "$catalog") || return 1
    src=$(jq -er --arg n "$name" '.plugins[]|select(.name==$n)|.source' "$catalog") || return 1
    [[ -f "$repo/$src/$dir/hooks.json" ]] || return 1
    mkdir -p "$dest/$dir" "$dest/hooks" || return 1
    if [[ $dir == codex ]]; then
        jq -e '.hooks=="./codex/hooks.json"' "$repo/$src/.codex-plugin/plugin.json" >/dev/null || return 1
    fi
    if [[ $name == cenci ]]; then
        cp -R "$repo/$src/hooks/scripts" "$dest/hooks/" && cp "$repo/$src/$dir/hooks.json" "$dest/$dir/" || return 1
    else
        cp "$HOME/published" "$dest/$dir/hooks.json" || return 1
    fi
    jq --arg k "$key" --arg v "$version" --arg d "$dest" '.plugins[$k]=[{scope:"user",version:$v,installPath:$d}]' "$meta" > "$meta.new" &&
        mv "$meta.new" "$meta" && echo "$key" >> "$HOME/changes"
}
if [[ $dir == hooks ]]; then
    migrate_settings < "$settings" > "$settings.new"
    mv "$settings.new" "$settings"
    provision_plugins "$plugins" cenci matteobortolazzo/cenci cenci cenci-watch
    update_plugins "$plugins" cenci 0 cenci cenci-watch
    jq -e '.enabledPlugins["cenci@cenci"] and .enabledPlugins["cenci-watch@cenci"]' "$settings" >/dev/null
    if [[ $stage == fresh ]]; then
        jq -e 'has("hooks")|not' "$settings" >/dev/null
    else
        jq -e --slurpfile before "$HOME/personal.json" '.enabledPlugins["personal@local"] and .hooks==$before[0].hooks' "$settings" >/dev/null
    fi
else
    provision_codex_plugins "$plugins" cenci matteobortolazzo/cenci cenci cenci-watch
    update_codex_plugins "$plugins" cenci 0 cenci cenci-watch
    seed_codex_config "$config"
    if [[ $stage == fresh ]]; then
        test ! -f "$HOME/.codex/hooks.json"
    else
        cmp "$HOME/personal.json" "$HOME/.codex/hooks.json"
        grep -Fxq 'status_line = ["model"]' "$config"
    fi
fi
case "$stage" in
    fresh) printf 'cenci@cenci\ncenci-watch@cenci\n' ;;
    upgrade) echo 'cenci-watch@cenci' ;;
    repeat) : ;;
esac | cmp - "$HOME/changes"
`
