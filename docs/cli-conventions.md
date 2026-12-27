# CLI and naming conventions

The single canonical convention doc for every user-facing command, alias,
environment variable, and runtime object name across the three cenci layers
(`flow/`, `watch/`, `sandbox/`). New surface area must follow these rules;
deviations are bugs. Per-project docs link here instead of restating the rules.

## Command grammar

One binary, verb-first:

```
cenci <verb> [subverb] [args] [flags]
```

- Verbs and subverbs are lowercase, hyphenated where multi-word
  (`reap-orphans`, `update-plugins`, `build-base`, `socket-dir`).
- Flag parsing uses Go's stdlib `flag` package — no third-party CLI
  frameworks. Both `--flag value` and `--flag=value` are accepted.
- Everything after a bare `--` is forwarded verbatim to the underlying
  program (agent CLI, container runtime) with no further parsing. This is the
  only way to pass tokens the parser doesn't recognize — unknown flags are
  errors, never silently forwarded.
- Usage errors (unknown verb, unknown flag, missing argument, conflicting
  flags) exit with status 2 and print a one-line hint to stderr.
- Conflicting inputs are errors, never silent precedence — e.g. a model
  shortcut that implies one agent combined with an `--agent` that names
  another is rejected, not resolved.

## Aliases and shortcuts

- Exactly **one** alias binary exists: `cn`, an argv[0] alias defaulting to
  `cenci open`. The reserved first argument `remote` routes to `cenci remote`;
  all other `cn <args>` behave exactly as `cenci open <args>`. A `remote` token
  after `--` remains an agent argument. No other alias binaries, symlinked
  spellings, or wrapper scripts.
- One-token agent+model shortcuts (`ch`/`cs`/`co`/`cf` for Claude,
  `xl`/`xt`/`xa`/`xs` for Codex) are accepted only as the first argument of
  `cenci open`/`cn`, so they can never shadow a later flag or prompt string.
- The shortcut tables are defined in exactly **one place in code**
  (`watch/internal/sandbox`) and documented in exactly **one place in docs**
  (the CLI reference in `watch/README.md`). Everything else — READMEs,
  skills, templates — links to those two homes instead of copying the table.

## Environment variables

- Host-side variables the cenci binary reads or sets are prefixed `CENCI_`
  (e.g. `CENCI_TMUX_SOCKET`, the absolute host tmux socket path injected
  per-exec alongside `TMUX_PANE`; `CENCI_SOCKET_DIR`, the tier-1 override for
  where the daemon's Unix domain socket lives — see the Sockets row below).
- Sandbox-launcher variables are prefixed `CENCI_SANDBOX_`
  (e.g. `CENCI_SANDBOX_AGENT`, `CENCI_SANDBOX_REAP_GRACE_SECS`,
  `CENCI_SANDBOX_RESEED_CREDS`, `CENCI_SANDBOX_ASSETS`, `CENCI_SANDBOX_DIND`,
  `CENCI_SANDBOX_AGENT_CLI_TTL_HOURS`, `CENCI_SANDBOX_PLUGINS`).
- The in-container gate is the bare `CENCI_SANDBOX=1` — set on every sandbox
  container; hooks and the daemon use it to detect "I am inside the sandbox"
  and skip host-only behavior.
- Never introduce un-prefixed names for cenci-owned state; host-standard
  variables (`TERM`, `TMUX_PANE`, `XDG_STATE_HOME`, third-party API keys)
  keep their standard names. `XDG_RUNTIME_DIR` is not load-bearing for socket
  resolution — see the Sockets row below.

## Runtime object naming

| Object | Pattern |
|---|---|
| Container | `${agent}-cenci-<slug>` (e.g. `claude-cenci-my-repo`) |
| Home volume | `${agent}-cenci-home-<slug>` |
| Dind storage volume | `${agent}-cenci-dind-<slug>` |
| Shared agent CLI volume | `cenci-agent-cli-${agent}` |
| Background CLI refresh container | `cenci-agent-cli-refresh-${agent}` (transient, auto-removed) |
| Monolith image | `cenci-sandbox:latest` |
| Per-repo image | `cenci-sandbox-<slug>:latest` |
| Base image | `cenci-sandbox-base:<content-hash>` (+ `:latest` alias) |
| Toolchain base image | `cenci-sandbox-base:toolchain-<Dockerfile.base-hash>` |
| Temporary dependency image | `cenci-sandbox-build:<unique-build-id>` (removed after the runtime overlay) |
| Container hostname | `sandbox-<slug>` |
| Config | `~/.config/cenci/config.json` |
| Sockets | `$CENCI_SOCKET_DIR` (verbatim) → `$XDG_STATE_HOME/cenci/run` (default `~/.local/state/cenci/run`) → `/tmp/cenci-<uid>/cenci` |
| Hook health records | `$XDG_STATE_HOME/cenci/hook-health/` (default `~/.local/state/cenci/hook-health/`): one `<category>` file plus `last-ok`, each `<unix-epoch> <client>`; read by `cenci daemon hook-health` |
| tmux server socket | `cenci` (`tmux -L cenci`), at `${TMUX_TMPDIR:-/tmp}/tmux-<uid>/cenci`, loaded with `-f "${XDG_CONFIG_HOME:-$HOME/.config}/cenci/tmux.conf"` (the installer-managed copy of `watch/plugin/tmux/tmux.conf`). `cenci up` and host autonomy setup start it. Repos with an explicit autonomy mode use it for dispatch. Legacy dispatch and manual `cenci run` use it when `$TMUX` is unset, and the first field of `$TMUX` otherwise |
| tmux session | `cenci` on the cenci server, created by `cenci up` (see [`watch/README.md`](../watch/README.md#starting-the-cenci-session-cenci-up)) |
| Agent window | `<number>-<skill>` (e.g. `40-implement`) when the first token of the run argument is a ticket number, else a slug; the leading number is the join key `cenci close` and the watcher snapshot match on; `cenci close` matches a Herdr run by the number in its launch record, within the current repository (see [`watch/README.md`](../watch/README.md#closing-agent-windows-cenci-close)) |
| Login service (systemd unit) | `cenci-watch.service` at `$XDG_CONFIG_HOME/systemd/user/cenci-watch.service` (default `~/.config/systemd/user/`); written by `cenci daemon install-service`, first line `# Managed by cenci daemon install-service` |
| Login service (launchd label) | `io.github.matteobortolazzo.cenci-watch` (reverse DNS of the GitHub repo), plist at `~/Library/LaunchAgents/io.github.matteobortolazzo.cenci-watch.plist`; written by `cenci daemon install-service`, XML-comment marker on the line after `<?xml ...?>` |
| Model switch records | `$XDG_STATE_HOME/cenci/model-switch/` (default `~/.local/state/cenci/model-switch/`): one `<session-id>` file of up to 8 `<unix-epoch> <source> <from> <to> <main\|subagent:<type>>` lines plus an optional `more <n>` line, and a `<session-id>.incomplete` marker after a failed write; written by `cenci notify` (Claude Code only) on a `PostModelSwitch` hook, read by `cenci daemon model-switches [--session <id>]` (session id defaults to `$CLAUDE_CODE_SESSION_ID`) |
| Herdr fleet registry | `$XDG_CONFIG_HOME/cenci/fleet.json` (default `~/.config/cenci/fleet.json`), an optional controller-owned list of worker names, Core IDs, slots, agents and checkout paths |
| Herdr fleet assignments | `$XDG_STATE_HOME/cenci/fleet/assignments.json` (default `~/.local/state/cenci/fleet/assignments.json`) and `.lock` on the controller. One pin per repository and ticket. See [running agents on other hosts](../watch/README.md#run-agents-on-other-hosts) |
| Tracked run records | `$XDG_STATE_HOME/cenci/refine-runs/` (default `~/.local/state/cenci/refine-runs/`) holds `.lock` and one `<sha256-hex>.json` per lowercased `owner/name`, issue or PR number and workflow joined by NUL. [Tracked Herdr launches](../watch/README.md#tracked-launches-on-herdr-core), including fleet workers, and [Remote Control](../watch/README.md#reopening-an-existing-run) reserve before spawning and confirm afterward |
| Readiness marker | `/tmp/cenci-ready` (inside the container) |
| Per-repo Dockerfile | `<repo-root>/.cenci/Dockerfile` |

`<slug>` is the repo slug (lowercased repo directory name, non-alphanumerics
collapsed to `-`), optionally suffixed `-<name>` when `--name` is given;
outside a git repo it is the legacy `--name` value (default `default`).
`${agent}` is `claude` or `codex`.

## Plugin identities and versioning

- flow is the flagship layer and keeps the bare `cenci` plugin id, so skills
  read as `/cenci:implement`. watch and sandbox are the `cenci-<layer>`
  auxiliaries: `cenci-watch`, `cenci-sandbox`.
- Each plugin versions independently. Tags are `<layer>/v<version>`
  (`flow/v*`, `watch/v*`, `sandbox/v*`), auto-bumped on push to `main`
  scoped by path (`flow/**`, `watch/**`, `sandbox/**`).
- Release commits are `chore(release): <plugin-id>/v<new>`
  (e.g. `chore(release): cenci/v1.2.0`, `chore(release): cenci-watch/v0.2.0`).
- The launcher *code* lives under `watch/**` and therefore versions with
  cenci-watch; the sandbox *assets* (Dockerfiles, fragments, entrypoint,
  container-side lib scripts, skills) live under `sandbox/**` and version
  with cenci-sandbox.

## Canonical doc homes

Each topic has exactly one home; everything else links to it.

| Topic | Home |
|---|---|
| CLI reference (verbs, flags, shortcut table) | `watch/README.md` |
| Image architecture (base/fragments, per-repo images) | `sandbox/README.md` |
| Security boundary (why `--dind`/`--host-network` are opt-in) | `SECURITY.md` |
| Old → new name mappings | `docs/migrating-to-cenci.md` |
| Failure atlas / recovery procedures per error code | `docs/failure-atlas.md` |
