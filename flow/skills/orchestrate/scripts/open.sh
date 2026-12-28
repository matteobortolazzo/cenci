#!/usr/bin/env bash
# Host only. Check the same checkout, client and environment that open will
# use. Never put credentials or untrusted task text on a command line.
set -euo pipefail

refuse() {
  printf 'orchestrate: %s\n' "$1" >&2
  exit 1
}

reservation=
if [[ $# -ge 5 && ${!#} =~ ^--reservation=([a-f0-9]{32})$ ]]; then
  reservation=${BASH_REMATCH[1]}
  set -- "${@:1:$#-1}"
fi
[[ $# == 4 || ( $# == 5 && $1 == claude && $5 =~ ^[0-9a-f]{64}$ ) ]] ||
  refuse "use route.mjs open or invoke with a bound target and stage"
case $1 in
  claude) launch=(cf) ;;
  codex) launch=(--agent codex) ;;
  *) refuse "expected claude or codex" ;;
esac
[[ -z ${CENCI_SANDBOX:-} ]] || refuse "already in a sandbox"
[[ ${HC_TERMINAL_ID:-} =~ ^t[a-z0-9]+$ && ${HC_TERMINAL_SOCKET:-} == /* ]] ||
  refuse "missing Herdr Core terminal"
# Core supplies the PTY environment. Discard a previous launch's identity
# before the audit so it sees the same runtime selection as cenci open.
unset TMUX TMUX_PANE CENCI_TMUX_SOCKET CENCI_RUN_LAUNCH_ID CENCI_LAUNCH_ID
# Core may hold another run's repository pin, which cenci open would hand to the
# container. Same rule as WithoutRepoPin in watch/internal/herdr/terminal.go.
if [[ -n ${CENCI_RUN_REPO:-} && ${GH_REPO:-} == "$CENCI_RUN_REPO" ]]; then unset GH_REPO; fi
unset CENCI_RUN_REPO
# A desktop Core server can start with only the system PATH.
if ! command -v herdr-core >/dev/null && [[ ${HOME:-} == /* && -x $HOME/.local/bin/herdr-core ]]; then
  export PATH="$PATH:$HOME/.local/bin"
fi
root="$(pwd -P)" || refuse "cannot resolve checkout"
common="$(git rev-parse --path-format=absolute --git-common-dir)" || refuse "cannot resolve repository"
[[ $common == "$root/.git" ]] || refuse "start at the main checkout root"

key=false
azure=false
case $2 in
  standard) ;;
  openai) key=true ;;
  azure) azure=true ;;
  both) key=true; azure=true ;;
  *) refuse "unknown access choice" ;;
esac
# Cenci forwards this ambient key to every client when present.
unset CONTEXT7_API_KEY
if [[ $key == true ]]; then
  [[ -n ${OPENAI_API_KEY:+present} ]] || refuse "OpenAI key unavailable on this host"
else
  unset OPENAI_API_KEY
fi
if [[ $azure == true ]]; then
  # A running container may still have the mount after the repo opted out.
  [[ ! -L .cenci && -f .cenci/config.json && ! -L .cenci/config.json ]] ||
    refuse "missing or linked repository configuration"
  jq -se 'length == 1 and .[0].sandbox.azure == true' .cenci/config.json >/dev/null 2>&1 ||
    refuse "no verified sandbox.azure request"
fi

# Read only the launcher's public posture. A failed inspect can still exit 0.
# Keep raw diagnostics (including paths and malformed config entries) private.
verdict="$(
  cenci audit --agent "$1" --json 2>/dev/null |
    jq -ser --arg root "$root" --arg agent "$1" --argjson key "$key" --argjson azure "$azure" '
      if length != 1 then error("audit count") else .[0] end |
      [.credentialSources[] | select(.type == "azure")] as $az |
      [.mounts[] | select(.kind == "azure-creds")] as $mounts |
      if (.basis != "running" and .basis != "planned") or .inspectWarning != null or
         .agent != $agent or .scope != "repo" or .repoRoot != $root or
         .workspace.hostPath != $root or .workspace.containerPath != "/workspace" or
         .workspace.readOnly != false or
         ([.credentialSources, .mounts, .boundaryWeakenings, .env, .forwardedEnv] | any(type != "array"))
      then "cannot verify sandbox identity or posture"
      # On a running container the workspace summary can fall back to the plan.
      elif [.mounts[] | select(.kind == "workspace") | [.source, .destination, .readOnly]] !=
           [[$root, "/workspace", false]] or any(.mounts[]; .kind == "unknown" or .kind == null)
      then "unexpected or missing sandbox mount"
      elif (.boundaryWeakenings | map([.option, .active])) !=
           (if $agent == "claude" and $key then [["sandboxEnv.forward", true]] else [] end) or
           any(.env[]; .secret != false) or
           any(.forwardedEnv[]; .secret != false and (.secret != true or .name != "OPENAI_API_KEY"))
      then "unexpected sandbox access"
      elif ([.forwardedEnv[] | select(.name == "OPENAI_API_KEY")] | map(.secret)) !=
           (if $key then [true] else [] end)
      then "OpenAI forwarding differs from the requested access"
      # open can rebuild the image before deciding whether to stage Azure.
      # Only policy blocks survive a rebuild. Check the next-launch decision
      # separately from the planned or observed files on both audit bases.
      elif .azureCredentials.staged != $azure or
           (.azureCredentials.reason |
             if $azure then . != "staged"
             else IN("not-requested", "denied", "no-grant") | not end)
      then "cannot verify the requested Azure access for the next launch"
      elif ($az | length) != 1 or $az[0].staged != $azure or
           ($azure and (.image.type != "repo" or $az[0].probe != "present" or
             ($mounts | length) == 0 or any($mounts[]; .readOnly != true))) or
           (($azure | not) and ($mounts | length) != 0)
      then "Azure staging differs from the requested access"
      else "ready" end
    ' 2>/dev/null
)" || refuse "sandbox audit failed"
[[ $verdict == ready ]] || refuse "$verdict"

# A direct invocation passes one validated, bounded initial prompt to the
# interactive sandbox. No task text from the terminal becomes a flag.
registration=(register "$3" "$4" "$1" herdr)
if [[ $# == 5 ]]; then registration+=("$2" "$5"); fi
reply="$(CENCI_RESERVATION="$reservation" HC_SOCKET="$HC_TERMINAL_SOCKET" node "${BASH_SOURCE[0]%/*}/route.mjs" "${registration[@]}")" ||
  refuse "worker assignment refused"
CENCI_RUN_LAUNCH_ID="${reply%%$'\n'*}"
[[ $CENCI_RUN_LAUNCH_ID =~ ^[0-9a-f]{32}$ ]] || refuse "invalid launch identity"
if [[ $# == 5 ]]; then
  prompt="${reply#*$'\n'}"
  [[ $prompt == "/cenci:$4 $3 "*"--invocation=$5" && $prompt != *$'\n'* ]] ||
    refuse "invalid workflow command"
  # A suggested next prompt can look like an unsent draft at handoff.
  launch+=(-- --prompt-suggestions off "$prompt")
fi
export CENCI_RUN_LAUNCH_ID
exec cenci open "${launch[@]}"
