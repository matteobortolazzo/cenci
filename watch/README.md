# cenci-watch

> **OpenCode is temporarily disabled.** New sessions, workflows (including custom
> templates), dispatch, babysit, and agent/plugin updates refuse. Bulk updates skip it.
> Existing OpenCode resources remain discoverable for diagnosis, stopping, and cleanup.
> Retained OpenCode details describe the previous implementation. Development resumes
> only after owner opt-in in the [deferred milestone](https://github.com/matteobortolazzo/cenci/milestone/18).

> Part of [cenci](../README.md) — the **attention layer**. See the root README for
> the one-command install and how the isolation, workflow, and attention layers fit together.

Stop hunting through terminals to find the session that needs you. cenci-watch turns
Claude Code and Codex hooks into shared live state for tmux and optional desktop
surfaces.

![A lazyboards board in a tmux window; in the tmux window list below, cenci-watch marks one agent window blue and running, one red and needing input, and one green and done](../docs/assets/cenci-tmux.png)

*Live agent state in the tmux window list: `▶ 6-implement` running (blue), `! 12-refine`
needs input (red), `✓ 9-refine` done (green). cenci-watch supplies the symbols and state
colors; the board is [lazyboards](https://github.com/matteobortolazzo/lazyboards) and the
surrounding status line (transparent bar, `● name` tabs, session name on the right) is
the tmux defaults the installer ships, described under
[tmux appearance](#tmux-appearance).*

The same four states appear everywhere:

- **▶ blue** — running (generating, tool use, thinking)
- **✓ green** — done (finished, waiting for next prompt)
- **! red** — need input (permission dialog)
- **~ dim** — idle (fresh prompt, no task yet)

When the agent exits or cenci stops, the original window name is restored.

![The Cenci DMS widget showing aggregate status counts and a popout with five agent sessions](../docs/assets/cenci-dms-widget.png)

*Optional [DankMaterialShell](plugin/dms/README.md) integration: the bar pill
summarizes every live agent session; click it to find work that is running, done,
or waiting for input.*

Other integrations are available for [Waybar](#waybar-config),
[noctalia-shell](plugin/noctalia/README.md), [GNOME Shell](plugin/gnome/README.md),
[KDE Plasma](plugin/plasma/README.md), and the
[macOS menu bar](plugin/macos/README.md).

## tmux appearance

The installer ships an opinionated
default tmux experience for a dedicated tmux server named `cenci`: a transparent bottom
status bar, `● name` tabs that carry the state symbol and color, your remaining agent
budget and the session name on the right, plus `mouse on`, `base-index 1`,
`renumber-windows on`, a short `escape-time` and `focus-events on`. The prefix stays
`C-b`. It never runs on your default tmux server, so your own tmux sessions and tmux
config are never touched or restyled. Start it with:

```bash
cenci up
```

[`cenci up`](#starting-the-cenci-session-cenci-up) creates the server and its `cenci`
session when they are missing and attaches you to it. The raw equivalent, which the
installer prints when it installs the config, is:

```bash
tmux -L cenci -f "${XDG_CONFIG_HOME:-$HOME/.config}/cenci/tmux.conf" new-session -A -s cenci
```

The installer keeps a managed copy of the shipped config at that path (the installer
prints that start command when the copy is installed). It is installed by default; pass
`--no-tmux-defaults` to `cenci-installer` to skip it. To install only that copy on an
existing host, run `cenci-installer tmux-defaults`: it runs no other installer step,
needs no client and, run from a checkout or as the installed `cenci-installer` (both sit
beside a trusted `install/lib`), makes no network call; a lone downloaded `install.sh` or
a piped run first verifies and re-runs the latest release's installer (see
[Installer integration](#installer-integration-cenci-doctor-cenci-update-cenci-uninstall)).
Updates refresh the copy only while it is unmodified; a copy you edited, or a file that
is not cenci-managed, is never overwritten or removed. Updated defaults apply the next
time the cenci server starts.

No personal tmux config line is needed on the cenci server: the shipped formats already
read `@cenci-symbol`, `@cenci-style` and `@cenci-headroom-<agent>`. If you run your own
tmux server, keep your theme and wire those variables in yourself; see
[Custom status-format integration](#custom-status-format-integration).

The daemon writes the `@cenci-*` markers on each window's own recorded tmux server: a
window that `cenci run` opened on the `cenci` server is badged there, and a window on
your default server is badged on your default server, wherever the daemon itself was
started. Windows are never moved between servers.

## Set up automatic implementation on this host

Run `cenci autonomy setup` from the checkout. The preview shows the local enrollment, selected client, repo capacity, session and any fleet switches the change would enable. Choose Claude Code and `pr-only` for implementation through PR creation. Choose `eligible-automerge` to allow eligible PRs to proceed through babysit's merge checks. Select `off` to suspend new automated work in this repo. A legacy enrollment keeps its existing behavior until you select a mode. Setup never resumes a paused dispatch loop for other enrolled repos: if `dispatch.loopEnabled` is off and other repos would start dispatching, it stays off, the preview names them and `cenci dispatch loop on` turns it on deliberately. An active mode (`pr-only` or `eligible-automerge`) starts the repo's session on the dedicated cenci tmux server, so setup first checks that the tmux config exists. When it is missing, or cannot be checked, setup prints the same message as `cenci up` (it names `cenci-installer tmux-defaults`) and exits 1 before the preview, the apply prompt or any config write. `off`, a stages-only change, `--decline` and a sandbox run start no session and skip the check.

```sh
cenci autonomy setup --mode pr-only --agent claude --capacity 2 --yes
cenci autonomy status
cenci autonomy status --json
```

Set defaults for all projects on this host, including LazyBoards actions that call `cenci run`:

```bash
cenci autonomy agents --refine codex --plan codex --implement claude --babysit claude
```

The command updates only the named keys in `workflowAgents` in the host config.
Pass `inherit` for any key to remove it. Direct runs use `--agent`, then the
workflow setting, then `defaultAgent`. Dispatch uses each repository's
`planAgent` or `implementAgent` first, then the global `plan` or `implement`
setting, then its usual client selection. Planning here means the separate
dispatch planning stage. Interactive implementation stays with its selected client.
The babysit setting covers `cenci run babysit`. The supervisor command still
requires an explicit agent, which the implementation skill supplies.
After installing a build that first supports these settings, restart an older
daemon before using background dispatch. No dispatch or merge switch is changed.

For an enrolled repo, change the clients without changing its mode, capacity, or fleet switches:

```bash
cenci autonomy setup --plan-agent codex --implement-agent claude --yes
```

With `--yes` this needs an enrolled repo that already records a valid mode; with none recorded (a legacy entry or an invalid mode) setup exits 2, so pass `--mode` (and `--capacity` or `--agent` as needed).

Either override can be set independently. Use `inherit` to remove one and fall back to the existing agent selection. Without overrides, `--agent` still selects the shared client as before. Status shows the effective planning and implementation defaults (before any per-ticket selection or budget fallback used by legacy dispatch). Codex can plan or implement a split run. See [client selection](../docs/autonomous-loop.md#choose-the-planning-and-implementation-clients) for the base-only Codex hold and authorization requirements. Client selection grants no permission to merge.

The setup command, dispatch config, readiness, local mode policy and `cenci run` (including its built-in default agent) take their defaults from `internal/setupdefaults`; a test fails when any of those files spells a mode, client or stage-client default as a literal of its own. The [setup controls inventory](../docs/configuration-defaults.md) lists every control with its owner, default and disposition. An omitted value takes that default, an explicit denial is kept, and a legacy alias keeps its existing behavior. `dispatch.repos[].session` (and the legacy top-level `dispatch.session`) is never back-filled by these defaults.

Local choices live in the host's cenci config under `dispatch.repos[]`. Shared planning and merge policy come from the remote-confirmed default branch. The status report identifies which prerequisite held the runner. `cenci autonomy status` runs only on the host; inside the sandbox it prints the host command and exits 1. `cenci up` and `cenci dispatch status` print one `<repo> mode:` line per enrolled repo from local config alone (no GitHub, container-runtime, Herdr Core or daemon probe): a local hold reads `not ready (<reason>)`, and anything else reads `not checked (<mode> configured; run cenci autonomy status)` until `cenci autonomy status` verifies the prerequisites. [Setup and pilot evidence](../docs/autonomous-loop.md#claude-code-quick-start)

`cenci autonomy status` also prints these lines, each carried by `--json` in `checks`:

- `filters:` for an enrolled repo, its machine-local `dispatch.repos[].filters`, or `none`.
- `tmux runs:` for an enrolled repo, how many unfinished runs are still recorded on tmux (tmux run records plus capacity-ledger entries of tmux workers; Herdr Core entries are not counted). They keep their original identity. A finished worker counts until dispatch reconciles it. The line reads `unknown` when the count cannot be read, and it never holds work.
- `core:` the Herdr Core state, the reason and the next action. The tested version is 0.1.23, and the older of the installed and the running version decides:

| State | When | Holds automated work | Next action |
| --- | --- | --- | --- |
| `unavailable` | `herdr-core` is not on PATH | yes | install Herdr Core |
| `unavailable` | no Core is running | yes | `herdr-core server start` |
| `unavailable` | Core does not answer, or its socket address or path is unusable | yes | `herdr-core server status` |
| `unavailable` | another account owns the Core socket | yes | run cenci as the account that owns Herdr Core |
| `unverified` | the version is older than 0.1.23, a pre-release or unreadable | yes | `herdr-core update --version 0.1.23` |
| `unverified` | the version is newer than 0.1.23 | no | no action needed |
| `ready` | the version is 0.1.23 | no | no action needed |

If the hold remains after the update (a pre-release build of 0.1.23 can stay in place), reinstall Herdr Core. A `ready` Core grants nothing on its own. Status is read-only: until dispatch moves to Core ([#1681](https://github.com/matteobortolazzo/cenci/issues/1681)), it still launches on tmux while status may report a Core hold.

`cenci autonomy core` prints the same Core verdict on its own. It needs no repository checkout, writes nothing, takes no flags, and never starts Core or runs tmux. The output is four lines, with the state (`ready`, `unverified` or `unavailable`) first:

```text
core: unverified
reason: Herdr Core 0.1.22 is older than the tested 0.1.23
holds work: yes
next: herdr-core update --version 0.1.23
```

It exits `0` for all three states, and `1` if the output cannot be written. A usage error exits `2`. Inside a sandbox it probes nothing, prints the command to run on the host with no `core:` line, and exits `1`. [`cenci doctor`](#installer-integration-cenci-doctor-cenci-update-cenci-uninstall) reads this output.

## Starting the cenci session (`cenci up`)

```bash
cenci up
```

`cenci up` takes no flags (`-h`/`--help` prints the usage and exits 0). It makes sure
the dedicated cenci tmux server (socket `${TMUX_TMPDIR:-/tmp}/tmux-<uid>/cenci`, the
`tmux -L cenci` server) and its `cenci` session exist, then hands you over to it. Every
tmux call it makes targets that server only; it never touches your own tmux server.

What it does, in order:

1. Checks for the tmux config the installer ships, `tmux.conf` beside `config.json`
   (default `${XDG_CONFIG_HOME:-$HOME/.config}/cenci/tmux.conf`). When it is missing,
   `cenci up` exits 1 and tells you to run `cenci-installer tmux-defaults`, which
   installs only that file.
2. Ensures the daemon is running. A daemon that does not become reachable only prints a
   warning, and `cenci up` continues without it.
3. Creates the `cenci` session on the cenci server when it is absent. Only a session
   this run created gets a `board` window running `lazyboards` (skipped when
   `lazyboards` is not installed; a failed window creation only warns). An existing
   session is left as it is.
4. When run from the checkout of an enrolled repo (see below), also ensures that repo's
   configured dispatch session on the same server.
5. Enters the `cenci` session, depending on where you ran it:
   - outside tmux: attaches to the `cenci` session;
   - inside the cenci server (`$TMUX` names the cenci socket): switches the current
     client to the `cenci` session;
   - inside any other tmux server: refuses with exit 1 and prints how to attach from
     another terminal (`tmux -L cenci attach -t cenci`). It never nests tmux.

Exit codes: `0` success, `1` any failure (missing config, no `tmux` binary, a failed
tmux call) or the personal-server refusal, `2` usage error (an unknown flag or extra
argument).

**Recovering a repo's dispatch session (#1710).** Dispatch and the daemon never create a
tmux session or start a tmux server; `cenci up` (and `cenci autonomy setup`) do. Run from
inside the checkout of an enrolled repo (the working directory, symlinks resolved, equals
or sits under that repo's `repos[].dir`; the longest match wins) whose mode is not
`legacy`, that has no local work hold and whose `repos[].session` is set to a name other
than `cenci`, `cenci up` also creates that session, detached, on the cenci server when it
is missing, and prints `created session "<session>" for <owner/repo> on <socket>`. Like
the `cenci` session it has no `board` window, and it has no start directory. An existing
session is left untouched, and a lost create race re-probes and continues as existing
with exit 0. A failure to create it prints one `cenci up: warning:` line on stderr and
`cenci up` still ensures and enters the `cenci` session. From any other directory, an
unenrolled repo, or a `legacy`-mode repo (whose session lives on the server its caller
selects, not the cenci server), `cenci up` behaves as before and creates only the `cenci`
session: start the legacy session on its server, or re-point it with
`cenci dispatch enroll --session <name>`.

## How live status reaches you

![cenci-watch routes Claude Code and Codex hook events to tmux and desktop status surfaces](../docs/assets/cenci-surfaces.svg)

1. **The agent reports a lifecycle event.** Native Claude Code and Codex hooks send
   session start, activity, input, completion, and exit events over a local Unix socket.
2. **One daemon turns events into shared state.** It keys status by agent session,
   coalesces updates, and removes stale sessions when a pane or paneless run disappears.
3. **Every surface reads the same answer.** tmux updates interactively; desktop widgets
   consume the read-only `cenci widget-json` snapshot.

Normal state changes are push-driven—there is no polling loop watching agent processes.
Only stale-session cleanup runs periodically.

**Herdr Core launches still use Watch for agent status.** The marketplace
hooks stay enabled for both clients until the Core feed and its native
observations cover the affected sessions. There is no status-source setting
to choose. Install the marketplace plugin once and leave personal hooks
separate. See the [publisher inventory](docs/status-hook-cutover.md) and
[native verification record](docs/status-hook-evidence.md).

### Architecture details

The core daemon keys state by agent session id, maps hook events to statuses, and owns
the paneless TTL sweep. All window work is delegated to an injected frontend:

- **tmux frontend** (`internal/frontend/tmux/`): the one interactive frontend — window rename, style, pane-based stale sweep, renumber migration.
- **status JSON** (`internal/frontend/status/`): read-only broadcast in the [Waybar custom module protocol](https://github.com/Alexays/Waybar/wiki/Module:-Custom); consumed by `cenci widget-json` (hidden alias `waybar`) and the Waybar, noctalia, [DMS](plugin/dms/README.md), [GNOME Shell](plugin/gnome/README.md), [KDE Plasma](plugin/plasma/README.md), and macOS menu bar ([SwiftBar](https://swiftbar.app), [setup](plugin/macos/README.md)) display widgets.

### See agents from Herdr Desktop

Run Watch under the same OS account and Core session as Herdr Desktop. Connect
other machines in Desktop as usual. Check `cenci status` for their agents, or
run `cenci widget-json` for the data used by the desktop plugins. No tmux
pane, per-machine Watch install, separate SSH configuration or agent hook is
required to display a Core report.

The daemon discovers a running Core automatically. If Desktop uses another
session, give the daemon that `HC_SESSION` or its absolute `HC_SOCKET` path
and restart the daemon. Setting either variable only in the widget's environment
cannot change what the daemon observes. A machine waiting for login needs to
be reconnected in Desktop.

Watch keeps `t3` and `box/t3` separate. A blocked or failed helper raises
attention for its terminal once. A quiet, recognized client appears as
`unknown`. Plain shells and finished programs are omitted. An offline
machine can keep stale locators, excluded from current counts. A `done`
report describes one turn. It never authorizes close, cleanup or dispatch.
See the [desktop bar legend](#herdr-in-widget-json) for examples.
The [observation guide](docs/herdr-observation.md) covers recovery and limits.
A [tracked launch on Herdr Core](#tracked-launches-on-herdr-core) also gets its
own status, with no agent hook. See its
[signals](docs/herdr-observation.md#signals) and
[degraded cases](docs/herdr-observation.md#degraded-cases-and-recovery).

## Installation

The [installer](../docs/getting-started.md#review-your-setup) lets you choose
desktop widgets alongside the other setup options.

```bash
(
  set -e
  dir="$(mktemp -d)"
  cd "$dir"
  curl -fsSL -o install.sh https://github.com/matteobortolazzo/cenci/releases/latest/download/install.sh
  curl -fsSL -o install.sh.bundle https://github.com/matteobortolazzo/cenci/releases/latest/download/install.sh.bundle
  cosign verify-blob --bundle install.sh.bundle \
    --certificate-identity-regexp '^https://github\.com/matteobortolazzo/cenci/\.github/workflows/watch-release\.yml@refs/(heads/main|tags/watch/v[0-9]+\.[0-9]+\.[0-9]+)$' \
    --certificate-oidc-issuer 'https://token.actions.githubusercontent.com' \
    install.sh
  bash install.sh
)
```

The block works in a fresh temporary directory (a subshell, so a failed step leaves your
shell where it was): the installer loads its library module from a sibling `install/lib`
only when you own it, it is not world-writable and it is not a symlink (group-writable
is accepted) and the script is the file named `install.sh` beside it; a lone downloaded
file otherwise verifies and re-execs the latest release's installer, which verifies its
own module.

Requires [cosign](https://docs.sigstore.dev/system_config/installation/) — the installer
verifies its own bytes against the release before running, and fails closed with no
fallback to an unverified ref. The legacy one-liner still works and re-execs itself
through this same verified path:

```bash
curl -fsSL https://raw.githubusercontent.com/matteobortolazzo/cenci/main/install.sh | bash
```

Set `CENCI_REF=main` (or pass `--ref main`) to explicitly opt into bleeding-edge,
unverified main instead (unsafe; development use only).

The installer handles Claude Code, Codex, or both. The binary and daemon
self-bootstrap from the active client's plugin cache on the first session.

The setup screen lists detected bars (GNOME Shell, KDE Plasma, DankMaterialShell,
noctalia and macOS SwiftBar). New widgets start unchecked because installation
can restart a running panel. Select the widgets to install or refresh with
**Space**, then press **Enter** to apply your choices. The scripted `--yes`
install keeps its existing behavior and installs all detected widgets.
`cenci update` refreshes only existing cenci widgets, without asking about new
bars or requesting `sudo`.

Manage [Waybar config](#waybar-config) by hand. The installer prints the
`pkill -SIGUSR2 waybar` reload hint and leaves the file alone. GNOME first installs of a
brand-new extension dir still need a Shell reload (X11 `Alt+F2`, `r`) or relogin
(Wayland); update reloads live via the extension's disable→enable toggle.

### Advanced / development: standalone client installation

```bash
# Register the repo as a marketplace (works with private repos too)
claude plugin marketplace add matteobortolazzo/cenci

# Install the plugin (persists across sessions)
claude plugin install cenci-watch

codex plugin marketplace add matteobortolazzo/cenci
codex plugin add cenci-watch@cenci
```

On the first `SessionStart` after install, the plugin downloads the `cenci`
binary matching the plugin version (with checksum verification), symlinks it
onto your writable `$PATH` (`~/.local/bin`), and
starts the daemon. Bootstrap runs detached and never blocks the agent, so the
very first session may take a moment before status appears; the daemon then
persists for all later sessions.

Claude Code stores the binary in the plugin's `bin/` directory. Codex stores it
outside the approved plugin contents, under `$PLUGIN_DATA/<version>/bin/` or
the [manual-bootstrap cache](plugin/codex/README.md#binary-and-daemon-self-bootstrapping),
so installing the binary does not invalidate hook approval.

The on-`$PATH` symlink is re-pointed on a session only when it is missing or
broken, or when that plugin's binary is the same version or newer than the one
the link already points at (so it follows version bumps but an older plugin
never downgrades it). A version is read from the `.cenci-version` marker beside
the binary, else from `cenci --version`; when either side cannot be parsed, a
working link is kept. Concurrent sessions are serialized by a per-user link
lock, and each kept link logs one `kept cenci …` line in
`${TMPDIR:-/tmp}/cenci-bootstrap.log`. The link lets bare `cenci` invocations
resolve — shell, tmux `run-shell`,
Codex hooks, and waybar-from-shell. **GUI/compositor bars** (DMS, noctalia) are
different: they inherit the *login* PATH, which usually lacks `~/.local/bin`. To
make them find the binary, `install.sh` offers a one-time `sudo` link into
`/usr/local/bin` (which every GUI login PATH includes) chained through the
`~/.local/bin` link, so it too survives version bumps. Decline it and the bar
widgets fall back to their `cenciPath` / `CENCI_BIN` overrides.

Use `cenci update` for normal updates. Standalone development installs can use
the corresponding client marketplace update command; the next session re-bootstraps
the matching binary.

Codex will ask you to review/trust new hooks. Use `/hooks` in Codex if the hooks are listed as pending review.

**Trust model:** Codex approves the current hook definitions and plugin contents.
**Trust all and continue** applies to those contents; a plugin update can require
another `/hooks` review even when `hooks.json` is unchanged. Startup keeps mutable
binaries and markers outside the Codex plugin bundle. See the
[Codex trust model](plugin/codex/README.md#trust-model) for recovery from older
bootstrap errors. cenci never changes persisted hook approval.

The marketplace plugin includes a native Codex manifest at
`plugin/.codex-plugin/plugin.json`, which loads the Codex-specific hooks from
`plugin/codex/hooks.json`.
Plugins and their bundled hooks are stable and enabled by default in current Codex
releases — no feature flag is required.

The Codex hooks self-bootstrap the binary and shared daemon on `SessionStart` even in
a Codex-only installation—see the
[Codex plugin README](plugin/codex/README.md#binary-and-daemon-self-bootstrapping).

## Dispatching workflows (`cenci run`)

`cenci run` launches a coding-agent workflow in a new Herdr Core terminal. Herdr
Core is the default backend wherever you run the command, with no tmux or backend
configuration; `--backend tmux` is the explicit legacy option, retired by #1748,
and `--session` or `--tmux-socket` without `--backend` also selects tmux (that is
how `cenci babysit` launches on a tmux target; a Core-armed one launches on Core). Automated dispatch keeps
its tmux windows until #1681. A numbered `refine`, `implement`, `ci-repair`,
`merge-repair` or `babysit-review` launch on Core is tracked: it reserves its run
under a repo-scoped terminal name, so a repeat finds the run instead of
duplicating it (see [Tracked launches](#tracked-launches-on-herdr-core)). A tracked
launch is declined while legacy tmux work may still hold the ticket (see
[Draining legacy tmux runs](#draining-legacy-tmux-runs)).

```bash
# Refine/implement ticket 40 with Claude in a new Herdr Core terminal
cenci run implement 40

# Inspect the resolution without spawning anything
cenci run implement 40 --dry-run
# backend: herdr
# terminal: 40-implement-d782c874
# command: herdr-core --json run --bg --no-parent --cwd /path/to/widgets --label cenci=40-implement-d782c874 ...
# template: built-in
```

Positional args are `<workflow> [ticket-id | task description] [additional context]`;
flags may follow them. Everything after the workflow is forwarded verbatim as the
skill argument (`/cenci:<workflow> $ARGUMENTS`), so the same free-text forms the skills
accept work here too — no quoting needed:

```bash
# Ticket id plus additional context → window 40-implement (context still reaches the skill)
cenci run implement 40 focus on the API layer

# Ticketless task description → window add-dark-mode-toggle
cenci run implement add dark mode toggle
```

For a numbered ticket, tmux windows and new [Herdr app tabs](#runs-started-from-a-herdr-app-terminal-open-as-a-tab)
use the short name `<number>-<workflow>`, such as `40-implement`. A tracked
Herdr Core terminal also includes a repository suffix in its underlying name
(see [Tracked launches](#tracked-launches-on-herdr-core)).
`--slug` and trailing context do not change a numbered window's name. A
non-numeric first token (a free-text task description) has no ticket number and keeps a
descriptive slug: `--slug` if given, else the whole description slugified.

| Flag | Purpose |
|------|---------|
| `--backend herdr` / `--backend tmux` | Select the terminal for this launch. The default is `herdr` (a direct Herdr Core terminal), whatever terminal the command runs in and with or without `--unattended`. `--backend tmux` is the explicit legacy option, retired by #1748. An explicit `--session` or `--tmux-socket` without `--backend` selects tmux; either one together with `--backend herdr` exits `2` |
| `--agent <name>` | Agent to launch (`claude`, `codex`, …); default from config, else `claude` |
| `--sandbox` / `--no-sandbox` | Sandbox is the default (`claude`→`cenci open`, the container being the mandatory runtime); `--no-sandbox` is the host opt-out. Both override the config default. A sandbox request for an agent with no `sandboxCommand` fails before spawn (no host fallback) — see [Configuration](#configuration) |
| `--model <model>` | Model override passed to the agent (substituted into `{model}`, else appended as `--model`) |
| `--session <name>` | Target tmux session (default: the current session). Without `--backend` it selects the tmux backend |
| `--tmux-socket <path>` | tmux server socket to launch on, an absolute path with no tab or newline (default: the first field of `$TMUX`, else the `cenci` socket). Without `--backend` it selects the tmux backend. Without the flag every tmux call goes to that one resolved socket, so a headless or outside-tmux run, and `cenci dispatch`, use the `cenci` socket rather than the default server. A shape-invalid value, or an explicit socket that is not `$TMUX`'s first field while `--session` is empty, exits `2` (see the exit statuses below) |
| `--dir <path>` | Working directory for the new terminal (default: current). Herdr receives an absolute directory and tmux uses a `cd` prefix. |
| `--repo <owner/name>` | The GitHub repository this run belongs to; `cenci babysit` passes the one it was armed for on every worker launch. With it, no launch step reads the checkout's `origin` remote, not even to compare: the run record, the session and terminal names and the board label use this value, and the worker receives it as `CENCI_RUN_REPO` and `GH_REPO`. Without it the repository is read from `origin` where one is needed, and a Herdr Core launch clears an inherited `CENCI_RUN_REPO`, clears `GH_REPO` when it holds the same value, and keeps any other `GH_REPO`. A malformed or empty value exits `2` with `cenci run: --repo needs a GitHub repository written <owner>/<name>`, which never repeats the value |
| `--unattended` | Pin `CENCI_ATTENDED=0` on the launched agent command (a `CENCI_ATTENDED=0 ` assignment scoped to the agent argv, after any `--dir` `cd` prefix), so the session counts as unattended (see **Who is unattended**). `cenci babysit` sets it on every launch; an interactive `cenci run` without it leaves the variable unset. Place it after the positionals like the other flags |
| `--remote-control` | Opt in to Claude's native Remote Control for a sandboxed `refine` or `implement` launch, so the session shows up by name in the Claude app (see [Refine from the Claude app](#refine-from-the-claude-app) and [Implement from the Claude app](#implement-from-the-claude-app)). Supported only with `--agent claude`, the `refine` or `implement` workflow, the sandbox, an attended launch, a numeric ticket and the built-in template for that workflow. Every other combination exits `2` before anything spawns with one stderr line `cenci run: --remote-control is not supported <detail>`: with `--unattended`, without the sandbox (`--no-sandbox` or `"sandbox": false`), with Codex, with a workflow other than `refine` or `implement` (`with workflow "<wf>" (refine and implement only)`), without a ticket whose first word is a positive integer, with a config file that overrides `agents.claude.workflows.<wf>` (`refine` or `implement`) or `agents.claude.sandboxCommand`, or with an inherited `CENCI_ATTENDED` set to anything but `1`. Without `--repo`, a repository with no GitHub `origin` remote (`owner/repo`) exits `1`, also under `--dry-run`. The flag stays strict whatever `remoteControl.refine` or `remoteControl.implement` says. Without it, a `refine` or `implement` launch can still request Remote Control from the host config (see [Requesting Remote Control from the host config](#requesting-remote-control-from-the-host-config)). A Remote Control `implement` launch also forwards `CENCI_ATTENDED=1`. Place it after the positionals like the other flags |
| `--no-remote-control` | `refine` and `implement` only: launch without Remote Control even when `remoteControl.refine` (for `refine`) or `remoteControl.implement` (for `implement`) is `true` in the run config. Prints no `remote-control:` line and writes no Remote Control record; on Herdr Core a numbered launch is still tracked like any other (see [Tracked launches](#tracked-launches-on-herdr-core)). Together with `--remote-control` it exits `2` before anything spawns with one stderr line `cenci run: --remote-control conflicts with --no-remote-control`. Place it after the positionals like the other flags |
| `--reservation <holder-id>` | Set by cenci, not by hand: the 24-hex holder ID of the [admission ledger](#shared-worker-limit-and-the-admission-ledger) entry a babysit supervisor reserved for this repair. That one entry then does not block the launch, and the run takes its launch ID. The entry must be a `reserved` Herdr Core entry of the same repository, number and workflow (an entry of kind `implement`, `plan`, `replan` or `resume` is one of the `implement` workflow) whose `coreEndpoint` is empty or the Core this launch would use, or the result is `unknown` (exit `1`) and nothing launches; it is read again just before the spawn. Any other entry for the number still blocks. A malformed value, the tmux backend or an untracked launch exits `2`. The value is never echoed or passed to the launched terminal |
| `--json` | For a tracked run: print exactly one JSON result object on stdout (`state`, `previous`, `runner`, `terminal`, `reopen`, `recovery`, `requestedBy`, `verdict`, ...; see [Reopening an existing run](#reopening-an-existing-run)) and exit `1` when the state is `unknown`. On Herdr Core that is every tracked `refine`, `implement`, `ci-repair`, `merge-repair` and `babysit-review` launch (see [Tracked launches](#tracked-launches-on-herdr-core)), with or without Remote Control: `requestedBy` is `none` when nothing requested it, including `--no-remote-control` and a config request the launch declines (`--agent codex`, `--unattended`), which prints its `remote-control: off: <reason>` line on stderr and still launches. On tmux only `refine` and `implement` qualify, with Remote Control requested by `--remote-control` or by `remoteControl.refine` / `remoteControl.implement`. Exit `2` before anything spawns, with nothing on stdout, together with `--dry-run` (a dry run has no run state), for an untracked Herdr launch, and for a tmux launch with no Remote Control request or whose config request is ineligible. The stderr line starts `cenci run: --json needs a tracked run:` and then says why (`--json reports refine, implement, ci-repair, merge-repair and babysit-review runs only`; `this Herdr Core launch is untracked (tracking needs a ticket whose first word is a positive integer, --repo or a GitHub origin remote, and the host or the built-in sandboxCommand)`; or on tmux what to pass or set) |
| `--slug <slug>` | Window-name slug for free-text runs; ignored for numeric tickets (named `<number>-<skill>`) |
| `--config <path>` | Config file (default: `$XDG_CONFIG_HOME/cenci/config.json`) |
| `--dry-run` | Print the resolved session, window name, command, and template provenance without spawning; refusals (missing template, unsatisfied sandbox, disabled agent) still fail, but the host Codex adapter check does not run (the installed plugin is not inspected) |

**After updating to the release that added `--repo`.** A babysit supervisor armed
before the update is still the old process. It passes no `--repo`, so its workers'
repository is still left to the checkout, until you re-arm it (`cenci babysit stop
<pr>`, then arm again). The reverse skew fails instead: a supervisor runs `cenci
run` from the path or name it was started as, so if that now holds an older
release (a downgrade, or an older `cenci` found first on `PATH`), every launch
exits `2` on the unknown flag and starts nothing.

A board column action shrinks to a single line:

```yaml
command: "cenci run implement {number}"
```

### Run agents on other hosts

Use **one controller** to submit numbered `refine` and `implement` workflows
to connected Herdr Core machines. The controller picks a worker each time you
submit a new ticket. You can close the controller's terminal after launch.
The worker owns the agent, sandbox, Git checkout and worktrees.

1. Connect the workers to the controller's Herdr Core session. Use trusted
   peers, since a Core connection permits remote execution. Run the same
   version of cenci on each host. The remote Core process needs `cenci`,
   `herdr-core`, Git and the worker's container runtime on its `PATH`.
   Core can import its login shell's path. To check the worker's executables,
   substitute its name for `build-a` and run the following command.

   ```sh
   herdr-core exec --on build-a -- /bin/sh -ec 'command -v cenci; command -v herdr-core; command -v git; command -v podman || command -v docker'
   ```

2. On each worker, prepare a GitHub clone with the correct `origin`, its
   sandbox image, GitHub access and the client credentials you intend to use.
   Give each checkout on a worker a distinct directory name. For example,
   `/srv/team-a/tools` and `/srv/team-b/tools` would share a sandbox name.
   Cenci lowercases names and replaces characters outside `a-z0-9_.-`
   with dashes. A tracked launch also checks the running container's
   `/workspace` mount before attaching. Keep the checkout current.
   The controller sends a ticket request over
   Core, with no transfer of files, credentials or local changes.
3. Use a single submission path per repository. Keep automatic pickup for
   those repositories disabled on the controller and workers. A detected
   overlapping dispatch loop, tracked ticket or reserved dispatch job blocks
   placement. An offline peer's independent work and untracked sessions
   cannot be discovered.
4. On the controller, run `cenci fleet machines` in the desired Core session.
   Copy each worker's name and Core ID into
   `$XDG_CONFIG_HOME/cenci/fleet.json` (default `~/.config/cenci/fleet.json`).
   Create this file on the controller only. Use a regular file owned by you
   (mode `0600` recommended), with no group or other write access to the file
   or its containing directories. Substitute your own IDs and checkout roots
   for these examples.

```json
{
  "workers": [
    {
      "name": "build-a",
      "id": "0123456789abcdef0123456789abcdef",
      "slots": 2,
      "agents": ["claude", "codex"],
      "repos": {"acme/widgets": "/srv/widgets"}
    },
    {
      "name": "build-b",
      "id": "fedcba9876543210fedcba9876543210",
      "slots": 1,
      "agents": ["codex"],
      "repos": {"acme/widgets": "/home/dev/src/widgets"}
    }
  ]
}
```

Run from the controller's clone to infer the GitHub repository, or use
`--repo owner/name` anywhere. The agent defaults to the controller's
`defaultAgent` (built-in `claude`). All public commands accept `--json`.

```sh
cenci fleet status
cenci fleet run refine 42 --repo acme/widgets --agent codex --dry-run
cenci fleet run refine 42 --repo acme/widgets --agent codex
cenci fleet run implement 57 --repo acme/widgets --agent codex --on build-b
cenci fleet status --json
```

The dry run contacts workers and checks placement without reserving a slot
or starting an agent. The controller considers connected workers with the
registered Core ID, repository and agent. It takes the most free slots,
breaking ties by machine name. `--on` restricts placement to one machine.
Workers check their GitHub origin and tracked sandbox launch template. A
real launch runs the workflow with the worker's built-in sandbox command
through Herdr Core. A configured model is supported. A template that
changes the sandbox command or arguments makes the worker ineligible.
Fleet has no host-launch or Remote Control override.

The registry accepts 1–32 workers. Each worker's `slots` (1–1024) is a
ceiling. Worker limits in `config.json` also apply, including
`dispatch.concurrencyCap` (default 3), `repairReserve` and per-repository
caps. Tracked runs, outstanding reservations and waiting repairs consume
capacity. Status shows host usage. Use a job's dry run to check its
repository-specific eligibility. A full fleet returns an error so you can
retry later. There is no background queue or automatic fleet pickup.
The inventory stops admitting work at 1,024 retained run records per worker,
including exited records. Individual tickets can still be reconciled.

#### Reconnect or start the next stage

An `active` result includes the verified terminal, for example
`herdr-core attach build-a/t1`. Repeating a live request returns its existing
assignment. `pending` means startup is unconfirmed. Keep the same controller
and state directory across invocations. It records the assignment **before**
sending the launch in `$XDG_STATE_HOME/cenci/fleet/assignments.json`
(default `~/.local/state/cenci/fleet/assignments.json`).

```sh
cenci fleet reconcile
cenci fleet run implement 42 --repo acme/widgets --agent codex
cenci fleet release 42 --repo acme/widgets
```

Use `status` for a read-only view. `reconcile` saves confirmed launches
and exits. A real `run` also refreshes assignments. After a confirmed exit,
the ticket becomes `idle` and frees its slot. A subsequent `run` starts a
new attempt on the same worker and checkout, including a change from
refinement to implementation. Finish any required planning and approval on
that checkout first. `release` forgets the pin only when idle or after
verifying exit. It leaves the worker's checkout and worktrees intact.
Core can retain a finished terminal in its history. Fleet frees that slot
under the same finished-terminal rule as `cenci run` (see **Herdr evidence**
below): the terminal identity matches, the recorded host process is gone and
no process of the launch remains. This also covers a host launch, where the
recorded process being gone is that proof. A kept shell or an unreadable
process check leaves the assignment in place.

If a connection drops or a launch reply is lost, the controller retains
the assignment. A worker it cannot verify appears unavailable or unknown.
Other tickets can still use healthy workers. Restore the original Core
identity, checkout and local run records, then use `reconcile`. A missing
receipt or record alone never proves exit. An interrupted launch with no
recoverable evidence requires manual investigation on that worker. There
is no automatic migration, restart on another host or timeout that drops
a claim. Keep the controller ledger intact while investigating.

### Tracked launches on Herdr Core

A Herdr Core launch is tracked (reserved, then confirmed or released) when its
workflow is `refine`, `implement`, `ci-repair`, `merge-repair` or `babysit-review`,
the first word of the ticket is a positive integer, it has a repository (from
`--repo`, else a GitHub `origin` remote), and it is a host launch or a sandbox
launch of `claude` or `codex` with the built-in `sandboxCommand`. A tracked terminal, its `cenci=` label,
its `--name` and its record share one repo-scoped name,
`<number>-<workflow>-<first 8 hex of the SHA-256 of the lowercased owner/repo>`
such as `42-refine-d782c874`, because Core keeps `--name` unique among live
terminals: the same issue number in two repositories launches in both, each with
its own record. A repeat call finds the run: it launches nothing and prints
`active: <name>` or `starting: <name>` with a
`reopen:` line and exits `0` (on Herdr the line names the terminal to open in Herdr
Mobile and ends with `herdr-core attach <address>`). The name is the terminal name
for a run launched without Remote Control and the Claude app session name for one
launched with it, whatever the repeat call asks for; a run it cannot
prove (a backend that cannot be read, a process it cannot see) exits `1` with
`cenci run: unknown: <reason>` and a recovery line on stderr, and launches
nothing. A timeout, a launcher killed by a signal or an unreadable launch receipt
keeps the reservation, so the next call never duplicates the run. `--json` reports
every tracked launch (`refine`, `implement`, `ci-repair`, `merge-repair` and
`babysit-review`), with or without Remote Control (see
[Reopening an existing run](#reopening-an-existing-run)).

Every other Herdr launch stays untracked and keeps today's launch: free-text
tickets, `review`, `address-review`, `configure` and other workflows, a repository
with no GitHub `origin` and no `--repo`, and a custom `sandboxCommand`. They pass no `--name`, write
no record and print only the terminal address, so repeating one launches again. An
untracked launch that fails after its terminal may already exist exits `3` (see the
`cenci run` exit statuses under [Dispatching workflows](#dispatching-workflows-cenci-run)). An
origin that is not confirmed absent is not an absent origin: only git saying there is
no repository here or above, or that it has no `origin` remote, or an origin that is
not GitHub, is confirmed. A linked worktree whose git directory is missing (as for
one created in the other environment, host or sandbox) counts as an unconfirmed
origin. Git missing, timed out, failing to start, killed by a signal or failing
with any other error (such as dubious ownership), a `GIT_DIR`, `GIT_WORK_TREE` or
`GIT_COMMON_DIR` override, an `origin` with several URLs and a checkout path ending
in whitespace are all unconfirmed, so a numbered built-in launch refuses with `cenci run: the repository's
origin remote could not be read, so this run cannot be tracked; try again` before
anything spawns, and a dry run does too. When git failed to look up the
repository root, `: ` and git's own stderr follow that message, and when the
shared config holds `core.worktree` so does the command that removes it (see
[Troubleshooting](#troubleshooting)). A failed `origin` read adds only its exit
status and that command, never git's stderr, which can carry the remote URL. A
failure with nothing to show prints the message alone. A `--dry-run` prints `backend: herdr` and
the tracked terminal's repo-scoped name (the `terminal:` line and the `cenci=`
label) from a local-git-only origin read, without reserving anything or calling
`herdr-core`.

The identity rules behind a tracked run (record schema, verdicts, what consumers
must do) are in [Herdr run identity](docs/herdr-run-identity.md).

### Draining legacy tmux runs

`cenci run` needs no tmux. So that it never starts a second session beside work tmux
still holds, a tracked Herdr Core launch is declined, before any `herdr-core` or
`tmux` call, while one of these may hold the ticket. They are checked in this order,
and the first one found is reported:

| What may hold the ticket | Reason | What the `recovery:` line says |
|---|---|---|
| A dispatch capacity ledger that cannot be read | `the dispatch capacity ledger cannot be read` | Run `cenci dispatch status` for the cause, follow the manual recovery under [Shared worker limit and the admission ledger](#shared-worker-limit-and-the-admission-ledger), then retry |
| A tmux dispatch capacity ledger entry for the repository and number (a Herdr Core entry is left to the launch's own [ledger check](#reopening-an-existing-run)) | `a legacy tmux worker still holds this ticket in the dispatch capacity ledger` | Let the worker finish or close its window, run `cenci dispatch --reconcile`, then retry; if tmux is gone, follow this section |
| A tmux run record of the requested workflow not proven over: a confirmed one until its launch processes are proven gone, a reservation until its launching process is gone | `a legacy tmux run record may still hold this ticket` | Let the run finish or close its tmux window, then retry; if tmux is gone, follow this section |
| For `refine` and `implement`: a `cenci babysit` repair worker in the capacity ledger, running or not yet reconciled, whose PR closes the issue, even after its supervisor stopped. With no babysit state for the PR, `cenci run` checks the PR on GitHub with `gh`, and the entry holds the issue only when the PR closes it or the read fails. A state that is unreadable or was never read still holds every issue | `a legacy tmux repair worker that may be working on this issue is still in the dispatch capacity ledger` | Let the repair worker finish or close its window, run `cenci dispatch --reconcile`, then retry; if tmux is gone, follow this section |
| An armed `cenci babysit` supervisor with a tmux target. `ci-repair`, `merge-repair` and `babysit-review` match the supervised PR number; `refine` and `implement` match the issues the PR closes (the latest read plus the first one babysit pinned), and every issue while the PR has not been read yet. A supervisor that is still arming counts before it records its target | `an armed babysit supervisor with a tmux target may launch work for this ticket` | Let the PR finish, or run `cenci babysit stop <pr>`, then retry. A repair worker it already started keeps holding the ticket (row above) |
| A babysit state file of this repository (of this PR, for the PR workflows) that cannot be read, or whose PR is not a number | `a babysit state file of this repository cannot be read` | Run `cenci babysit list`, confirm no supervisor is running for that PR, then fix or remove its state and retry |
| A babysit state directory, or a record of a `--state-dir`, that cannot be read | `the babysit state cannot be read` | Run `cenci babysit list`, fix what it reports, check that those directories and records can be read, then retry |

The check reads the default babysit state directory and every `--state-dir` a
supervisor has been run with. Each is recorded in `state-dirs/` under the default
directory. A recorded directory that no longer exists is skipped and does not
refuse the launch. For a supervisor in a recorded directory, add
`--state-dir <dir>` to the `cenci babysit` commands above.

To list each record file with the directory it names:

```bash
grep -H "" "${XDG_STATE_HOME:-$HOME/.local/state}"/cenci/babysit/state-dirs/*
```

Each line is the record file's full path, a `:`, then the directory it names. To
delete one stale record file, give only its file name, the last part of that path:

```bash
rm "${XDG_STATE_HOME:-$HOME/.local/state}/cenci/babysit/state-dirs/<record file>"
```

Delete a record only when its directory is gone for good and no supervisor uses
it. When the directory is only temporarily missing (an unmounted disk, for
example), mount or restore it instead.

A refusal is an ordinary `unknown` result: exit `1`, the reason and `recovery:` line
on stderr, or with `--json` the same 16 keys as any other result (`runner` is
`worker` for a ledger entry, a repair worker included). It changes nothing: no record, ledger entry, supervisor
or config is modified, migrated, retargeted or deleted. A tmux-armed babysit
launches in tmux, so every armed supervisor with a tmux target counts; a
Core-armed one (no tmux target) does not. A repair worker on Herdr Core whose PR
closes the issue is refused like the repair row above, with the reason `a repair
worker on Herdr Core that may be working on this issue is still in the dispatch
capacity ledger` and its terminal named in the recovery line.

Two limits of the check. A supervisor whose process has crashed, and that the daemon
has not yet restarted, does not count as armed (one left in `needs-input` still
does). Run records are read for the requested workflow only, so a live tmux
`implement` record does not by itself refuse a `refine` of the same number.

Not checked: `--dry-run`, untracked launches (see above), `--backend tmux`, and the
launches dispatch, babysit and fleet make themselves. Schema 1 and 2 Herdr records
are not refused. A tmux record proven over goes on to the ordinary lookup, which may
delete it.

Known gaps:

- A plain tmux run without Remote Control (`--backend tmux` or `--session`) writes
  no record, so a live `<number>-implement` window started that way is not seen.
- A supervisor armed with `--state-dir` before this version is not recorded, so it
  is not seen until it is armed again.
- A stopped supervisor keeps only the closing issues of its first PR read, so an
  issue linked to the PR later is not held by a repair worker it left behind.
- A supervisor whose recorded state directory no longer exists is not seen, so a
  launch can start beside its work.
- A recorded state directory that is itself the root of an unmounted disk still
  exists as an empty directory, so it reads as holding nothing.
- A supervisor run under a different `XDG_STATE_HOME` is not seen.
- A live repair worker does not refuse the launch when its PR has no babysit state
  and GitHub does not list the ticket among the issues the PR closes. The state can
  be gone while the worker still runs: babysit removes it when the PR is merged or
  closed, a stop removes a state it cannot read, and a custom state directory can
  vanish.
- The ledger and the babysit state are read before GitHub is asked, which can take
  about a minute per PR. A supervisor armed in that time is not seen. The launch's
  second ledger read matches only the ticket's own number, so it does not see a
  repair entry, which is held under its PR's number.

**Changed for scripts:** a Herdr `cenci run` that meets a dispatch worker used to
report `active` and exit `0`; it now reports `unknown` and exits `1`. One narrow gap
remains: a worker admitted between this check and the launch's own ledger read is
still reported `active` (exit `0`), and nothing launches.

**Explicit tmux launches.** `--backend tmux`, `--session` and `--tmux-socket` keep
working until #1748. On a host with no `tmux` on `PATH`, a real launch with any of
them exits `1` with `cenci run: the tmux backend was selected but tmux is not on
PATH; drop --backend tmux, --session and --tmux-socket to launch on Herdr Core`, and
prints no JSON.

**How to drain.**

1. **Find the work.** The `recovery:` line names the window or PR when it can.
   `cenci runs ls` lists the run records with their repository, number, workflow and
   terminal name; a tmux run never reads `active` there.
2. **Let it finish in tmux** when tmux is still installed, or can be reinstalled for
   the drain: finish or close the `<number>-<workflow>` window, then run your command
   again. cenci removes the record itself once it can prove the run exited.
3. **Remove a record by hand** when tmux is gone, or cenci still cannot prove the
   exit (without tmux it cannot check a window). First confirm that no agent process
   of the run is left on the host or in its sandbox container. Then delete that one
   file with the commands under **Recovering an unreadable record file** in
   [Reopening an existing run](#reopening-an-existing-run), and run your command
   again. Deleting the record of a live run lets a second session start.
4. **A ledger entry** is released only after a complete tmux window listing, so
   without tmux `cenci dispatch --reconcile` cannot free it. Use the manual recovery
   under [Shared worker limit and the admission
   ledger](#shared-worker-limit-and-the-admission-ledger), only after confirming no
   worker is live.
5. **A supervisor** is disarmed with `cenci babysit stop <pr>`. That does not end a
   repair worker it already started: drain that window too (steps 2 and 4).

### Inspecting tracked runs (`cenci runs`)

`cenci runs` reads the host's refine-run store, the one source of which runs this
host owns. A Core terminal whose name, labels, title or status merely look like a
cenci run is never listed. It is host-only (exit `1` inside a sandbox). `ls`,
`inspect` and `probe` are read-only, and `stop` ends a run: no verb ever modifies,
deletes or rewrites a record, and an `exited` record is left in place. Each verb
takes `--json`.

- `cenci runs ls` lists every record file in the store: one row per run, in
  directory order. An absent or empty store is an empty list (`[]` with `--json`,
  nothing otherwise) and creates nothing.
- `cenci runs inspect <handle>` prints one run's fields as `key: value` lines (`-`
  for a null).
- `cenci runs probe <handle>` re-classifies one run and prints
  `<state>: <reason>`.
- `cenci runs stop <handle>` stops one run and prints `<outcome>: <reason>`, as
  described below.

A run is addressed by its handle, 16 lowercase hex characters (no prefix, no upper
case). It is derived from the record's host-private generation without revealing it,
so it changes with every new reservation of the same run: a handle never resolves to
a newer run. The launch ID, the generation, the container name, the store path and
anything from the environment or Core never appear in any output.

`--json` prints, for `ls` an array (`[]`, never `null`) and for `inspect` one object,
these keys, always all present: `handle` (null for a run with no handle or an
unreadable record), `repository`, `subject` (`issue` or `pr`), `number`, `workflow`,
`state`, `reason`, `terminal` (the recorded terminal name), `address` (null unless
recorded) and `attach` (null unless the run is a Herdr run with an address:
`herdr-core attach <address>`, the same command `reopen` prints; it names no Core,
so for a run on another Core than your environment's, set `HC_SOCKET` yourself; the same
goes for the `herdr-core rm <address>` a `cenci run` recovery line names). `probe --json` has
the keys `handle`, `state` and `reason`; `stop --json` has the keys `handle`,
`outcome` and `reason`.

`state` is one of `starting`, `active`, `exited` or `unknown`. `active` means the
run was verified: one Core read matched the recorded terminal, its process and the
launch. A tmux run, a run whose evidence could not be read and any run Core or the
host cannot confirm are `unknown`, never `active`. Records written by older
releases (schemas 1 and 2) are listed `unknown` with a fixed legacy reason and are
never probed; a record file that cannot be read is still one `unknown` row with empty
fields and no handle.

`cenci runs stop <handle>` ends one run, and only a verified one. It resolves the
handle, takes the Core endpoint the run's record stores (for a record with none,
it resolves your own environment's Core once) and re-verifies the run before the
kill, in this order: the classifier's Core read pinned to that endpoint must match
the recorded terminal, the terminal process must still have its recorded start and a
process must carry the launch; then a final Core read, pinned to the same endpoint,
must match again (two Core reads in all); then a last check under the store lock
must find the same record and generation. Only then does it run one bounded
`herdr-core kill <address>` against that same endpoint, and for a sandbox run one
launch-ID kill inside the container. The `outcome` is `stopped` (the Core kill and,
for a sandbox run, the launch kill returned success; this does not prove the process
exited), `refused` (the handle or the run is not one `stop` acts on: a tmux run, a
run written by an older release, a run with no confirmed terminal, or an `exited` or
`starting` run, which includes the case where Core shows another terminal at the
address and the launch processes are proven gone, and the case where the run's own
terminal is `finished` with a proven exit; nothing was signaled) or
`unknown` (the run could not be verified, for example because the Core endpoint
cannot be resolved, Core is unreachable, Core shows another terminal at the
address while the launch processes are not proven gone, or the run's own terminal
is `finished` but its exit is not proven; or more than
500ms passed from the start of the final Core read to the end of the last check, so
the observation was too old; or the
kill failed or timed out, or the launch kill failed after the terminal kill; the run
may still be running). Nothing is signaled before every check passes. `stop` never
deletes the record and never touches the capacity ledger: the next `cenci run` or
lookup deletes the record once a later check proves the exit. Core keeps a killed
terminal listed as `finished`. Once its exit is proven (see **Herdr evidence**
below), the run reads `exited` and the same `cenci run` launches a new one; until
then it reads `unknown` (see **`unknown`: close the terminal or wait, then
re-run** below). If
the launch kill fails or Core ended the terminal anyway, the launch watchdog and
`cenci sandbox reap-orphans` remain the backstop. If the output cannot be written
after a `stopped` outcome, the exit is still `1` and the one stderr line says the
run was stopped. One race stays open. The window runs from the final Core read to
the kill, and is capped by that 500ms bound plus the time to issue the kill. Within
it, a Core restart or a terminal exit that lets the address be reused is not
detected, and `stop` cannot close it.

Exit codes: `0` on success, including a `ls` where Core is down (the rows are
`unknown`: an unknown row is a successful listing), an `inspect` of an `unknown`
run and a `stop` whose outcome is `stopped`; `1` for an unknown handle, a handle two
records share, an unreadable or untrusted store, a failed listing, a held lock, a
`ls` with any unreadable record file (its rows still print first), a `probe` whose
state is `unknown`, including `herdr-core` being unreachable, and a `stop` whose
outcome is `refused` or `unknown` (an unknown, ambiguous or unreadable handle is one
stderr line instead, with nothing on stdout); `2` for every usage error: a missing
or unknown verb, an unknown flag, a missing or extra argument or a malformed
handle, with one stderr line and nothing probed or signaled. Every stderr line is a
fixed reason.

Each verb takes the store's lock, which recreates a deleted `.lock` (empty, 0600) and
makes a concurrent `cenci run` reservation or confirmation wait briefly. A listing
probes the Herdr runs one after another, each bounded to a few seconds.

### Refine and implement from Herdr Mobile

Install Herdr Core on the machine that runs cenci and add that machine over
SSH in Herdr Mobile. Use the same host account for both. The mobile app
connects to Core, which also ships with Herdr Desktop. Herdr TUI has a
separate server. [Herdr Mobile setup](https://herdr.dev/mobile/)

From the repository on that machine, start a sandboxed workflow:

```bash
cenci run refine 42 --agent claude
cenci run implement 42 --agent codex
```

Each command prints a terminal address such as `t3`. Open the agent in the
phone's Inbox or search for the terminal. Answer questions in that terminal.
Closing the mobile viewer leaves the agent running. To reconnect from the
host, run `herdr-core attach t3` with the address you received.
[Herdr Core commands](https://github.com/herdrdev/herdr-core/blob/v0.1.23/docs/commands.md)

**Closing the terminal stops its sandboxed agent.** Closing the tab, running
`herdr-core kill t3`, or the agent exiting ends the terminal's program, the
`docker exec`/`podman exec` client. Docker does not pass that hangup to the
process inside the container. Before attaching, the launcher therefore starts
a small detached watchdog (`cenci sandbox watch-launch`, not meant to be run by
hand). When the client is gone, the watchdog stops that launch's processes in
the container: `SIGTERM`, then `SIGKILL` after `CENCI_SANDBOX_REAP_GRACE_SECS`
(default 5s). It matches them by their `CENCI_LAUNCH_ID`, so other agents in
the same container keep running. Background processes the agent left behind
when it exited normally are stopped the same way. Closing a viewer, on the
phone or the desktop, does not end the program, so nothing is stopped. Several
launches from one terminal (one suspended with Ctrl-Z, then `cn` again) are
each tracked on their own. A failed stop is retried twice with backoff. The
watchdog has no terminal, so it writes its messages to
`~/.local/state/cenci/launch-watch/<launch id>.log` (under `$XDG_STATE_HOME`
when set), kept only when the stop failed. A failure also leaves a marker that
`cenci sandbox reap-orphans` reports as a `Note:` naming that log; both are
removed after 7 days. If the watchdog could not run, the orphan reaper stops
the launch later (see **Sandbox orphan reap** below).

In an existing Herdr Core shell, `cn` opens sandboxed Claude in the current
terminal. Enter `/cenci:refine 42` there. For Codex, start
`cenci open --agent codex` and enter `$cenci:refine 42` or
`$cenci:implement 42` in Default mode for standalone work. If you choose
explicit Plan mode, follow the [Codex plan handoff](../flow/docs/codex.md#plan-persist-and-apply).

To resume a sandboxed session in the current Core terminal, run
`cn -- --resume` for the Claude picker or `cn --agent codex -- resume --last`
for the most recent Codex session. Both announce the agent to the mobile Inbox.
For a built-in Codex workflow launched with `--no-sandbox`,
cenci checks the plugin in the target directory and opens Codex with the same
profile (`CODEX_HOME`, or `~/.codex` by default).

The existing Lazyboards Refine and Implement bindings use `cenci run`, so
they launch on Herdr Core wherever the board runs. Automated dispatch,
tmux-armed babysit and window cleanup use tmux (dispatch until #1681). Exit the
agent in its terminal when finished. Herdr's terminal list does not protect
a clean, stale worktree from `cenci worktrees prune`. Use a Git worktree
lock if that checkout must stay available between sessions.

**If a sandboxed agent is missing from the Inbox**, open the terminal from
Search. On the host, `herdr-core get t3 --json` shows `reported` and
`status.app` for that terminal. The default `cn` attach and interactive
cenci workflow prompts register Claude Code or Codex at startup with
OSC 7501, and so does the `--remote-control` refine or implement launch. Subsequent states such as
`blocked` on a question come from the client over the same PTY. Shell-only
and batch commands do not register an interactive agent. If the agent
appears but its status stays idle while it is working, check the **sandbox's**
client version. The startup report alone only identifies the agent.
Claude Code's native reporting requires 2.1.295 or later and is disabled by
`CLAUDE_CODE_DISABLE_TERMINAL_TITLE=1`. Run the client directly in the Core
terminal to let its status updates reach Core.
[Claude Code terminal status](https://code.claude.com/docs/en/terminal-config#see-session-status-in-your-terminal)

### Runs started from a Herdr app terminal open as a tab

A terminal that `herdr-core run --bg --no-parent` starts has no Herdr window
labels, so the Herdr app never shows it. When `cenci run refine` or
`cenci run implement` is started from a **terminal of the Herdr app** (the
terminal's `HC_TERMINAL_ID` is set), cenci reads that terminal's labels from
Herdr Core (`herdr-core get "$HC_TERMINAL_ID" --json`, bounded to 5 seconds)
and, when it carries `herdr.space=<id>`, adds `--label herdr.space=<id>` to the
`herdr-core run` call. Herdr shows a Core terminal that carries a space label
without `herdr.tab` as a new tab at the end of that space. The terminal's
name, `cenci=` label, attended pin,
Remote Control reservation and reopen line are unchanged, and a Remote Control
launch carries the same label.

For a numbered launch, cenci names the new tab in place, for example
`42-implement`. The name stays put as the agent updates its title. To see the
live title, use `herdr-core get t3 --json | jq -r .title` with the address
printed at launch. In the **Agents** sidebar, choose **Grouped by space** to
follow the tab order. **Priority** sorts agents by activity independently.

On the host, cenci waits up to 1.5 seconds for Desktop to save the tab in the
caller's Core session. It updates only an unnamed, single-pane tab for the new
address. If the layout changed, cenci reads it again and respects any rename,
move or split. A timeout or failed update prints a warning and leaves the
launch successful. Free-text runs, existing tabs and dry runs keep their names.

The label lives in the Core on the machine that runs cenci, so this works when
the app runs on the same machine and when it runs on another one connected to
this host's Core (for example a laptop over SSH). Nothing is called on the
app's machine, and `herdr-app` need not be installed on the host. The space id
is read from Core and passed to `herdr-core` verbatim as one argument
(`--label herdr.space=<id>`), never through a shell, so quotes, spaces, `$()`,
`/` or non-ASCII text in an id are carried as they are. Only an id that is
empty, whitespace only, not valid UTF-8, longer than 256 bytes or contains a
control character is treated as no space.

Outside the app nothing changes: a terminal from `herdr-core attach`, Herdr
Mobile, or a plain shell has no
`herdr.space` label, so the run launches exactly as before and prints nothing
extra. The same holds when the lookup fails or times out; it never blocks or
fails the launch. `--dry-run` performs the same read-only lookup and prints the
command with the label when there is one.

The app turns on Core's `keep` for a terminal it adopts. When the agent exits,
the tab therefore stays open as a shell in the run's last folder, at the same
terminal address, instead of closing. Close the tab in the app when the run is
over. Until you do, the terminal still holds its name, so a repeated
`--remote-control` launch for the same issue reports `unknown` and its recovery
line says to close the terminal (a shell is not the agent: no process in the
sandbox carries the run's launch ID, so such a tab is never reported `active`).

### Refine from the Claude app

`cenci run refine <number> --remote-control` carries a refinement interview on
to the Claude app on your phone. It starts the same sandboxed interactive
Claude session that plain `cenci run refine <number>` starts (same `cenci open`
launcher, plugin, sandbox posture, working directory and `/cenci:refine <number>`
prompt) and adds one thing: Claude's native interactive Remote Control flag, with
a session name. Run it from the repository, on the host that holds your Claude
login:

```bash
cenci run refine 42 --remote-control --dry-run
# backend: herdr
# terminal: 42-refine-d782c874
# command: herdr-core --json run --bg --no-parent --cwd /path/to/widgets --label cenci=42-refine-d782c874 ... cenci open -- '--remote-control=acme/widgets #42' '/cenci:refine 42'
# template: built-in
# remote-control: requested as "acme/widgets #42" (not a confirmed mobile connection)
# remote-control source: flag
```

The `command: herdr-core ...` vector ends with `cenci open -- --remote-control=acme/widgets #42 /cenci:refine 42`
as separate positional elements. With `--backend tmux` (or `--session`) the dry run
prints `session:` and `window:` lines and a `cenci open -- ...` command instead,
and `--dir <path>` starts that `command:` line with `cd <path> && `. Drop
`--dry-run` to launch. A Herdr launch prints the `remote-control:` line on stderr
after the terminal address, and stdout stays only the address; a tmux launch prints
it right after the window is created.

- **Session name.** The name is `<owner>/<repo> #<number>`, read from the
  repository's GitHub `origin` remote, such as `acme/widgets #42`. In the Claude
  app, open the Code list and select that name. Two repositories that both
  refine ticket 42 get different in-app names. The tmux window keeps its bare
  `42-refine` name, so the board join key and `cenci close` are unchanged; the
  Herdr terminal is named `42-refine-<8 hex>` (see **Herdr terminal name**).
  Without a GitHub `origin` remote the command exits `1` and names no
  URL; it never falls back to the directory name.
- **Herdr terminal name.** The Herdr terminal name must be
  unique among live Herdr Core terminals, as documented in
  [Herdr Core commands](https://github.com/herdrdev/herdr-core/blob/v0.1.23/docs/commands.md).
  CI exercises this rule against the pinned herdr-core 0.1.23 with
  `TestHerdrCoreDuplicateRefineName`. So a Herdr launch is named
  `<number>-refine-<8 hex>` (`<number>-implement-<8 hex>` for an implement run),
  the 8 hex being the first 8 hex of the SHA-256 of the lowercased `owner/repo`,
  for example `42-refine-d782c874`. The same issue number in two repositories
  therefore launches in both at once, each in its own terminal with its own
  record. The tmux window name has no such rule and stays `<number>-refine`.
- **Returning after closing the app.** The session keeps running in the sandbox
  when you close the phone app. Reopen the app and select the same name, or run
  the command again to be told where the run lives (see
  [Reopening an existing run](#reopening-an-existing-run)).
- **Answering locally too.** The terminal that runs the session can answer the
  same question: on tmux, `tmux attach` to the window `42-refine`, or on Herdr run
  `herdr-core attach <address>` with the address the command printed. Phone and
  terminal share one conversation.
- **Where Claude shows the real status.** Claude owns the connection state.
  When Remote Control is connected, Claude's terminal UI shows an `/rc active`
  indicator (hidden when the terminal is too narrow) and its `/remote-control`
  command opens a status panel for the session. In a local-only launch, where
  Remote Control did not connect, there is no `/rc active` indicator. Read both
  in the session's own terminal.
- **Requested, not connected.** cenci cannot observe whether a phone connected.
  Its dry-run line and stderr note say Remote Control was *requested*, never
  *connected*. Treat Claude's own status as the truth.
- **First use, trust and login.** Remote Control's one-time consent, folder
  trust and the claude.ai login are handled natively by Claude in the local
  terminal. Accept them there on first use. cenci adds no permission flag and
  removes none: the container boundary and `--dangerously-skip-permissions`
  posture of a normal sandboxed launch are unchanged. A login without Remote
  Control eligibility (an API key, an ineligible plan, the organization toggle
  off) starts the interactive session with Remote Control off, and the terminal
  interview continues.
- **From the board.** `cenci run refine {number}` stays the generated Refine
  binding; with `remoteControl.refine` on it requests Remote Control too (see
  [Requesting Remote Control from the host config](#requesting-remote-control-from-the-host-config)).
  `/cenci:configure` also generates an `M` (Refine in Claude) action on
  the `New` column that runs this opt-in in a terminal and waits for Enter, so you
  see the result. After the board file changes, review its `type: shell` actions
  and `cleanup:` (for example with `git diff`) before re-trusting it with
  `lazyboards trust`. Setup, reading the result and reopening from the phone are in the
  [Refine in Claude from the board guide](../docs/claude-mobile-refine.md).
- **Never paste session links, QR codes or credentials.** A Remote Control
  session link or QR code grants access to the session. Do not paste them, or any
  login material, into GitHub tickets, pull requests or shared logs. cenci's own
  output for this option contains no URL and no credential.

#### Requesting Remote Control from the host config

Instead of passing the flag every time, a host can opt in once. Set
`remoteControl.refine` (and, for implement runs, `remoteControl.implement`) to `true`
in the run config (`$XDG_CONFIG_HOME/cenci/config.json`, or the file named by
`--config`; see [Configuration](#configuration)):

```json
{ "remoteControl": { "refine": true, "implement": true } }
```

With `remoteControl.refine` on, `cenci run refine <number>` requests Remote Control
without `--remote-control`, so the board's `R` action (`cenci run refine {number}`,
command unchanged) does too. With `remoteControl.implement` on, `cenci run implement
<number>` does, so the board's `I` action (`cenci run implement {number}`, command
unchanged) does too. The top-level `remoteControl` object has two keys, `refine`
and `implement`, both booleans, and each is read only by its own workflow. Absent or
`false` means off. A malformed value, such as `"remoteControl": true`, fails
`cenci run` with `parsing config <path>`, like a malformed `"sandbox"`, and launches
nothing. Dispatch and babysit launches go through the same loader, so they fail the
same way, but neither ever requests Remote Control from it.

Precedence is `--remote-control`, then `--no-remote-control`, then the key.
Only the `refine` and `implement` workflows read it: `cenci run review <number>` and
every other workflow print no `remote-control:` line and reserve nothing.

- **A config request is soft.** When the launch is ineligible for Remote Control,
  it still runs without it, reserves no Remote Control record (a tracked Herdr
  launch is still reserved like any ordinary one), exits with the plain
  run's status and prints exactly one stderr line `remote-control: off: <reason>`.
  The reasons are fixed, URL-free strings: `not supported with --unattended`,
  `not supported without the sandbox (--no-sandbox)`,
  `not supported without the sandbox ("sandbox": false in <config path>)`,
  `not supported with agent "codex" (Claude only)`,
  `not supported without a ticket whose first word is a positive integer`,
  `not supported with a config file that overrides agents.claude.workflows.refine or agents.claude.sandboxCommand`
  (for an `implement` launch, `agents.claude.workflows.implement` in place of the
  `refine` template),
  `not supported with an inherited CENCI_ATTENDED other than 1` and
  `no GitHub origin remote (owner/repo) to name the session`. An explicit
  `--remote-control` stays strict: the same conditions exit `2` (or `1` for a
  missing `origin`) before anything spawns. When the `origin` could not be read,
  that strict error ends with the same detail as a [tracked
  launch](#tracked-launches-on-herdr-core); the `remote-control: off:` line does
  not.
- **Where the request came from.** A `--dry-run` of a `refine` or `implement` launch prints
  `remote-control source: flag`, `remote-control source: config` or
  `remote-control source: off` on stdout, after the `remote-control: requested as`
  line, which is unchanged. `off` covers every `cenci run` refine or implement dry
  run that requests nothing (key absent or `false`, `--no-remote-control`, or a
  config request the launch cannot honor), so a plain `cenci run implement --dry-run`
  now ends with `remote-control source: off`. Other workflows, dispatch and babysit
  print no source line. A dry run reserves nothing in any case. The `--json` object carries
  the requester as `requestedBy` (`flag`, `config` or `none`); for a run found through
  its record it names who requested that run (see
  [Reopening an existing run](#reopening-an-existing-run)).
- **`--json` follows the tracked run, not the request.** On Herdr Core `--json`
  is accepted for every tracked launch, whether or not Remote
  Control was requested, and `requestedBy` is `none` for a run that did not request it (see
  [Reopening an existing run](#reopening-an-existing-run)). A config request the
  launch declines (`--agent codex`, `--unattended` with the key on) used to exit `2`
  under `--json`; it now launches, prints the `remote-control: off: <reason>` line on
  stderr and reports one object with `requestedBy` `none`, and `--json
  --no-remote-control` is accepted the same way. On tmux `--json` still needs
  Remote Control requested by the flag or the key: when nothing requests it, or the
  config request is ineligible, it exits `2` with one stderr line
  `cenci run: --json needs a tracked run: ...` and starts nothing.
- **`R` shows no result lines.** The board's `R` action has no terminal, so with
  the key on it requests Remote Control but its `launched`, `active:`, `starting:`
  and `reopen:` lines and any `remote-control: off:` line are discarded. Use `M`
  (which has a terminal) or run the command in a terminal to see `reopen:`. The
  session still appears by name in the Claude app.

Nothing here prints a session link, QR code or login material: the source line,
the `off:` line and `requestedBy` carry only the session name, the source and
the reason.

Plain `cenci run refine` or `cenci run implement` without the key, Codex, dispatch
and babysit workers, custom launch templates and `cenci remote` keep their current
behavior; the option is off unless you pass the flag or set the workflow's key
(`remoteControl.refine` or `remoteControl.implement`).

#### Implement from the Claude app

`cenci run implement <number> --remote-control` carries an attended implement run
on to the Claude app the same way `refine` does: the same sandboxed interactive
Claude session that plain `cenci run implement <number>` starts (the same `cenci
open` launcher and `/cenci:implement <number>` prompt), plus Claude's native
Remote Control flag. The eligibility checks, the strict flag and the soft config
request are the refine ones, described above and in
[Requesting Remote Control from the host config](#requesting-remote-control-from-the-host-config);
only the names differ:

```bash
cenci run implement 42 --remote-control --dry-run
# backend: herdr
# terminal: 42-implement-d782c874
# command: herdr-core --json run --bg --no-parent --cwd /path/to/widgets ... cenci-run 1 '' cenci open -- '--remote-control=acme/widgets #42 implement' '/cenci:implement 42'
# template: built-in
# remote-control: requested as "acme/widgets #42 implement" (not a confirmed mobile connection)
# remote-control source: flag
```

- **Session name and run name.** The in-app name is `<owner>/<repo> #<number> implement`,
  such as `acme/widgets #42 implement`, so it never collides with the refine
  session `acme/widgets #42`. The Herdr terminal is named
  `<number>-implement-<8 hex>`, such as `42-implement-d782c874`, and the tmux
  window `<number>-implement`, such as `42-implement`. The Herdr dry run passes the
  `CENCI_ATTENDED` value as the launch pin `1` (the `cenci-run 1` above); a
  `--backend tmux` dry run prints it as a `CENCI_ATTENDED=1` command prefix instead.
- **`CENCI_ATTENDED=1`.** Only a Remote Control implement launch forwards it, so
  planning asks its questions in the session and stops for plan review even when
  the host's `planning.attended` is `0`. Phone and terminal share one
  conversation. A refine launch, with or without Remote Control, and an implement
  launch without Remote Control leave `CENCI_ATTENDED` unset. `--unattended` with
  `--remote-control` still exits `2`, and an inherited `CENCI_ATTENDED` other than `1`
  makes the launch ineligible.
- **Remote Control stays on for the whole run.** It is set once in the launch
  command. There is no mid-run toggle, and it is not switched off after plan
  approval.
- **A separate run from the refine run.** An implement run has its own record file,
  run name and session name, so an active refine of the same ticket does not block
  an implement launch, and the reverse; neither launch reports the other as
  `active` or `starting`. A second implement launch for the ticket reports
  `active:` or `starting:` with its `reopen:` line and starts nothing (see
  [Reopening an existing run](#reopening-an-existing-run)). The state directory
  stays `refine-runs/` and the record schema is 3 for both workflows.
- **Dispatch and babysit.** A dispatch-launched implement session never gets
  Remote Control or `CENCI_ATTENDED=1`, whatever `remoteControl.implement` says,
  and babysit never launches implement. What an unattended run does with a stop
  question is unchanged, and a dispatched `stopQuestions: "pane"` session is not
  reachable through Remote Control.
- **Why the board has no implement action.** The board's `I` action already runs
  `cenci run implement {number}` and follows `remoteControl.implement`, so a host
  that sets the key gets Remote Control from the existing binding. Like `R`, `I` is
  a plain shell action with no terminal, so its result lines are discarded; run the
  command in a terminal to see `reopen:`. The operator guide is
  [Refine in Claude from the board](../docs/claude-mobile-refine.md#implementing-from-the-claude-app).
- **No link or login material.** cenci prints and stores no session link, QR code or
  login material for an implement launch either.

#### Reopening an existing run

Running `cenci run refine <number> --remote-control` again, or plain
`cenci run refine <number>` when `remoteControl.refine` is `true`, for an issue
that already has a refinement does not start a second interview. The same holds for
`cenci run implement <number> --remote-control`, or plain `cenci run implement <number>`
when `remoteControl.implement` is `true`, for an issue that already has an implement
run: it does not start a second one. On Herdr Core the same holds for an ordinary
launch with no Remote Control, which is tracked too (see
[Tracked launches](#tracked-launches-on-herdr-core)). This section describes all of
them; the examples show a refine run, and an implement run differs only in the names given below. Before it
spawns anything the command reserves the run in a record under
`$XDG_STATE_HOME/cenci/refine-runs/` (default `~/.local/state/cenci/refine-runs/`),
one file per repository, number and workflow (the directory name and record schema 3
are the same for both workflows), so two callers on one host never both launch. A
refine run and an implement run for the same issue use different record files, so
neither blocks nor reports the other. The store's closed workflow set is five
(`refine`, `implement`, `ci-repair`, `merge-repair` and `babysit-review`; the last
three are keyed by a pull request number, and `cenci run` launches only the first
two), so the same number used as an issue and as a pull request, or in two
repositories, never shares a record file. It reports one of four states:

| `state` | Meaning | Launched anything? | Exit |
|---|---|---|---|
| `launched` | This call started a new run | yes | `0` |
| `active` | A run is already working on the issue. On tmux: a process carries the recorded launch ID and the recorded tmux pane is the one that carries it. On Herdr: the run is verified, so Herdr Core's own record of the terminal (its address, name, creation time and process id, and a live state) still matches what was recorded when the launch was confirmed, that terminal process still has its recorded start time and still runs under the same Core instance (the instance is derived from the terminal process's parent), and a process carries the launch ID. Terminal labels, titles and status are never read as evidence | no | `0` |
| `starting` | A run was reserved or launched but is not provably working yet (for example the launching command is still running, or the agent has not registered) | no | `0` |
| `unknown` | cenci cannot prove either way (tmux or Herdr Core cannot be read, the container probe failed, the dispatch capacity ledger cannot be read, the evidence disagrees, the record file is unreadable, the record changed while it was being checked, a launch generation could not be created, or the reservation was no longer held when the launch was confirmed, for example because another launch replaced it). On Herdr it is also `unknown` whenever the evidence behind `active` is missing or does not all match (see **Herdr evidence** below), and when legacy tmux work may still hold the ticket (see [Draining legacy tmux runs](#draining-legacy-tmux-runs)) | not proven: a terminal may or may not exist, and the record is kept | `1` |

**Herdr evidence.** When a Herdr launch is confirmed, cenci makes one `herdr-core get`
of the new terminal and reads the terminal process (the Core-owned `pid` of the
reply) on the host: its start time (on Linux the process start ticks together with
the kernel boot id, so a reboot never matches; on macOS the process start time from a
bounded `ps`) and a Core instance, the terminal process's parent pid with that
parent's start time (Herdr Core's reply has no instance id of its own; if the
terminal is not a direct child of the Core server this proves only that the parent it
runs under is unchanged; a terminal reparented to a per-user subreaper such as
`systemd --user` makes the derived instance prove little about Core, while the
address, creation time and process id still verify). These are stored in the record, which a caller cannot
supply. Every later call makes one `herdr-core get` and one host read and reports
`active` only when everything matches. If any of those reads fails when the launch is
confirmed, the run is still recorded but with no evidence, and cenci never reports it
`active` afterwards: a repeat call reports `unknown` (exit `1`) instead, and it is
`finished` only when its terminal is gone (Core reports no such terminal; with no
evidence, a replaced terminal cannot be told apart) and its sandbox container
proves nothing of the launch remains. A
record is judged `finished` (deleted) on Herdr only when the terminal is proven gone
(Core reports no such terminal, or the recorded address now names a terminal with
another name or creation time, which is read from Core's reply alone and so holds
even when the recorded terminal process is gone) and no process carries the launch ID: for a sandboxed launch the container probe finds
none, and for a launch with no container (a host launch) the recorded terminal
process is itself gone, for example after a host restart changed the boot. The
one other case is a finished terminal that Core still lists: the record is judged
`finished` when that terminal's state is `finished`, its address, name, creation
time and process id are the recorded ones, the recorded terminal process is proven
gone and no process of the launch remains, by the same two checks. As above, child
processes of a host launch that outlive the recorded process are not detected. The
`finished` terminal state alone never proves an exit. A reading
that cannot be completed never proves an exit, and a host launch whose evidence is
empty can never prove one: it stays `unknown` until you close its terminal and remove
its record as described under **Recovering an unreadable record file**. A recycled
process id alone never revokes or confirms anything. On macOS the launch ID cannot be
read from a host process, so a host launch there is never `active`; sandboxed
launches verify through their container.

`previous` is `finished` when this call found an earlier run of the same issue
that had provably ended (see **Retry after a run ended** below) and `none`
otherwise. `runner` is the run's workflow for a run this command started or
recorded, and `worker` when another worker for the same repository and number
holds a slot in the dispatch capacity ledger. That result launches nothing and has
no terminal handle to attach to. For a tmux worker it is `unknown` (exit `1`) on
Herdr Core, with a recovery line (see
[Draining legacy tmux runs](#draining-legacy-tmux-runs)), and `active` (exit `0`)
with `--backend tmux`; for a Herdr Core worker it is `active` (exit `0`).

Without `--json`, a `launched` run prints what it always printed. An `active` or
`starting` run prints `<state>: <session name>` and a `reopen:` line on stdout (an
ordinary run, with no Remote Control, has no session name, so it prints
`active: <terminal name>` or `starting: <terminal name>` and then its reopen line).
An `unknown` run prints `cenci run: unknown: <reason>` and a `recovery:` line on
stderr. With `--json`, stdout carries exactly one object and nothing else, with
the same 16 keys in every state. A key that does not apply is JSON `null`, except
`sessionName` and `nativeUrlNote`, which are empty strings for an ordinary run:

```json
{
  "state": "active",
  "previous": "none",
  "runner": "refine",
  "repo": "acme/widgets",
  "issue": 42,
  "workflow": "refine",
  "sessionName": "acme/widgets #42",
  "terminal": {
    "backend": "herdr",
    "name": "42-refine-d782c874",
    "socket": "",
    "session": "",
    "windowId": "",
    "paneId": "",
    "address": "t3"
  },
  "ticketState": null,
  "reopen": "open \"acme/widgets #42\" in the Claude app, or open the terminal \"42-refine-d782c874\" at t3 in Herdr Mobile (Inbox or Search), or attach the terminal: herdr-core attach t3",
  "recovery": null,
  "nativeUrl": null,
  "nativeUrlNote": "no native URL is captured: the installed client exposes only the in-app name and the terminal handle (open \"acme/widgets #42\" in the Claude app, or attach the terminal)",
  "launchId": "0123456789abcdef0123456789abcdef",
  "requestedBy": "flag",
  "verdict": "verified"
}
```

(The command prints it on one line.) For an ordinary Herdr run, `sessionName` and
`nativeUrlNote` are `""`, `requestedBy` is `none` and `reopen` names the terminal
only:

```json
{ "state": "active", "sessionName": "", "nativeUrlNote": "", "requestedBy": "none", "verdict": "verified",
  "reopen": "open the terminal \"42-refine-d782c874\" at t3 in Herdr Mobile (Inbox or Search), or attach the terminal: herdr-core attach t3" }
```

(Every other key is as above.) The fields:

- `state`, `previous`, `runner`: as above.
- `repo`, `issue`, `workflow`, `sessionName`: the GitHub `origin` repository as
  `owner/name`, the ticket or PR number, the workflow, and the
  in-app name `<owner>/<repo> #<number>` for refine or
  `<owner>/<repo> #<number> implement` for implement; `sessionName` is `""` for a
  run with no Remote Control, which has no Claude app session. See **Which request a
  result describes** below.
- `terminal`: always the same seven keys, an empty string when one does not
  apply: `backend` (`tmux` or `herdr`), `name` (`<number>-refine` or
  `<number>-implement` on tmux, `<number>-refine-<8 hex>` or `<number>-implement-<8 hex>`
  on Herdr), and for tmux
  the `socket`, bare `session`, `windowId` and `paneId`, or for Herdr the
  `address`. `launchId` is the run's launch ID, the value the session's
  `CENCI_RUN_LAUNCH_ID` carries so cenci can tell its own live process from a
  reused terminal; it is an empty string when there is no record to name.
- `requestedBy`: who asked for Remote Control, `flag` for `--remote-control`,
  `config` for `remoteControl.refine` or `remoteControl.implement`, or `none` for a
  tracked launch that requested none. See **Which request a result describes** below.
- `verdict`: what the evidence behind the result proves, one of `pending`,
  `verified`, `exited` and `unknown`. It is derived from the run's evidence when the
  result is built and never stored, so the record stays at schema 3. `pending` is a
  `launched` or `starting` run, `verified` a Herdr `active` run whose evidence all
  matched, and `unknown` an `unknown` result, a tmux `active` run and an `active`
  dispatch worker. `exited` is part of the set but `cenci run` never prints it: a run
  with a proven exit is relaunched and reported `launched`, with `previous`
  `finished`.
- `ticketState`: `open` or `closed`, read again from GitHub only when
  `previous` is `finished`; otherwise `null`.
- `reopen`: how to get back into the run (see below), `null` for `unknown` and for a
  `worker`.
- `recovery`: the instruction for an `unknown` result, `null` for every other state.
- `nativeUrl` and `nativeUrlNote`: always `null` and a fixed sentence (see
  **No native URL** below), the sentence `""` for a run with no Remote Control.

**Which request a result describes.** `sessionName`, `requestedBy`, `nativeUrlNote`
and the Claude app clause of `reopen` describe the recorded run when the result is built
from its run record, and this call's request otherwise. So a plain `cenci run refine <number>` that
finds a run launched with `--remote-control` still names its Claude app session, and a
`--remote-control` call that finds an ordinary run names none; that call does not turn
Remote Control on for the running run. This call's request is what a result describes
when it launched the run itself, for a `worker`, for an `unknown` with no readable
record (including when the recorded run has ended and the issue's state cannot be read),
and for a record an earlier release wrote without the requester.

**Exit codes.** `0` for `launched`, `active` and `starting`; `1` for `unknown`,
and for any failure before a window or terminal exists (a refusal such as a
missing template, no GitHub `origin`, a `new-window` or `herdr-core run` error,
an unresolvable sandbox container); `2` for a usage error, including
`--remote-control` together with `--no-remote-control`, and `--json` together with
`--dry-run`, for an untracked Herdr launch, or on tmux when nothing requests Remote
Control (or the config request is ineligible), and a `--reservation` that is malformed
or not on a tracked Herdr Core launch, always before anything spawns and with nothing on stdout
(the stderr line starts `cenci run: --json needs a tracked run:`); `3` for a partial launch, where the window or terminal exists
but a later step failed. A failure other than the four states prints its usual
stderr line with its exit code and **no JSON**. After a failure before anything
exists the reservation is released, so the next call launches. After exit `3`
the record is kept, and the next call reports `starting` or `unknown` without a
second launch. An exit `1` from an unconfirmed spawn (unexpected tmux output, a
timeout, an unreadable Herdr receipt, or a launcher killed by a signal) keeps the
record the same way, because the window or terminal may already exist.

**Reopening.** For `active` and `starting`, the `reopen` line names where to get
back into the run. A Remote Control run (as recorded, see **Which request a result
describes**) starts with the in-app session: open
`<owner>/<repo> #<number>` (for implement, `<owner>/<repo> #<number> implement`) in
the Claude app, or use the terminal text. On Herdr the terminal text names the Core
terminal to open in Herdr Mobile, Inbox or Search: `open the terminal "<name>" at
<address> in Herdr Mobile (Inbox or Search), or attach the terminal: herdr-core attach
<address>`. No Claude app is needed for an ordinary run, whose line is only that
terminal text. A `starting` run
with no recorded address yet gets `open the terminal "<name>" in Herdr Mobile (Inbox
or Search)` with no attach command, so `reopen` can be non-null there. On tmux it
attaches with `tmux -S <socket> attach -t =<session>:<window id>` (the socket and
window id are the recorded ones; the target is shell-quoted only when it needs it,
for example a session name with a space, so an ordinary name prints as in the
`reopen` example above). CI runs that exact printed line against a real tmux in
`TestReopenLineAttachesOnRealTmux`. Phone and terminal share one conversation, as
above. A repeat call against an `active` run spawns nothing and reads no ticket
outcome, so it makes no model turn and loads no context again
(see [the first-launch vs reopen comparison](../docs/claude-pilot-evidence.md#first-launch-vs-reopen)).

**`unknown`: close the terminal or wait, then re-run.** An unknown result means the
run's state was not proven, so a terminal may or may not exist. It starts no further
run and keeps the record, because starting another session could race the
interview this command exists to prevent. The `recovery` line says what to do:
close the terminal named `<number>-refine` or `<number>-implement` (the tmux
window), or `<number>-refine-<8 hex>` or `<number>-implement-<8 hex>` (the Herdr
terminal), or wait for the backend that could not be read to answer, then run
the command again. There is deliberately no release flag. A refusal for legacy tmux
work has its own recovery line: see
[Draining legacy tmux runs](#draining-legacy-tmux-runs). So does a reservation held
because its launcher died and its program may still run: see
[Recovering a held reservation](docs/herdr-run-identity.md#recovering-a-held-reservation).

When Herdr Core still lists the run's own terminal as `finished` but its exit is
not proven, there is nothing to close. The reason is `the run's Herdr terminal
finished but its exit cannot be proven` or `the terminal finished but launch
processes may remain`, and the `recovery` line reads: `the terminal named
"<terminal name>" has finished but its run is not proven over: run this command
again, and if it is still unknown remove the finished terminal with herdr-core rm
<address>, then run this command again`. A first repeat often succeeds, because
the launch watchdog stops leftover sandbox processes within seconds. `herdr-core
rm <address>` removes the terminal, not the processes, so it does not help while
launch processes remain or cannot be read; for a sandbox launch, `cenci sandbox
reap-orphans` clears leftover processes. It also does not help for a host launch
that recorded no evidence when it was confirmed, which can never prove an exit:
see **Recovering an unreadable record file** below. cenci never removes the
terminal itself.

When this run's reservation was no longer held before this call could confirm it
(for example another launch replaced it; the store refuses a confirm that does not
present the record's host-private generation), the terminal this call opened is
still running but no record tracks it. The result is `unknown` with the reason `this
run's reservation was no longer held when its launch was confirmed`, no address or window id is printed
(a Herdr launch prints nothing on stdout), and the `remote-control:` note still prints
because the terminal exists. The `recovery` line is fixed and names only the
terminal: `the launch was refused after its terminal opened, so the terminal named
"<terminal name>" (the tmux window or the Herdr terminal) is still running but no
record tracks it: close that terminal, then run this command again`. A tmux launch
whose later window-option step then fails still exits 3, and its error carries the
same fixed point: the reservation was no longer held and the terminal is running but
untracked.

**Retry after a run ended.** When the recorded run is gone (its pane or terminal
is gone or carries a different launch ID, and no process carries the recorded
launch ID), or Herdr Core still lists its terminal as `finished` and its exit is
proven (see **Herdr evidence** above), the next call deletes the record, reads the
issue's open or closed state from GitHub and launches a new run. A finished
terminal stays listed in Core and does not block the new one. The call reports
`state: launched`,
`previous: finished` and `ticketState: open` or `closed`. For a refine run, the
new session's refine pre-flight then applies the normal re-refinement confirmation, so a closed
or already refined ticket is confirmed with you there. If the issue's state
cannot be read, the result is `unknown` and nothing launches; the old record is
already gone, so running the command again launches normally.

**Recovering an unreadable record file.** cenci reads a record only when it is a
regular file owned by you with no group or other write permission, and decodes
it strictly. Anything else (corrupt, an unknown schema, foreign-owned or
writable by others) makes the result `unknown` with that reason, and cenci never
rewrites or deletes such a file itself. Every new reservation is written as schema 3,
which keys the run by repository, number and workflow, records the subject (`issue` or
`pr`, derived from the workflow), and holds the Herdr evidence described under **Herdr
evidence** next to the host-private launch generation that only the record holds (the
generation is never printed and never exported to the agent, unlike the launch ID); a
schema 1 or schema 2 record from an earlier cenci is still read and classified by its
own rules, deleted only when its run provably ended, and never confirmed, released or
rewritten. An older cenci reads a schema 3 record as `unknown`: recover it as described
here. A schema 3 record also holds who requested Remote Control (`requestedBy`: `flag`,
`config` or `none`). A record written by an earlier release has no `requestedBy` and is
still read; its result uses the current call's request. A release from before the
requester was stored reads a record that carries it as `unknown` and launches nothing:
update cenci, or recover the record as described here. For that older binary one such
record affects other runs too: while the file exists, it refuses every lookup by
launch ID (so `cenci babysit stop` and `status` forwarded from a sandbox are rejected),
`cenci runs inspect`, `probe` and `stop` fail for every handle, a Herdr Core capacity
slot with no readable record stays held, and no worktree is removed. A process started
before an update keeps running the old binary, so **after updating, restart the daemon**
(`cenci daemon restart`), re-arm each babysit supervisor still on the old binary (`cenci
babysit list`, then `cenci babysit stop <pr>` and arm again) and restart any `cenci
dispatch --interval` loop. The generation and the evidence
protect the record from sandboxed agents and other
launch holders; a process running as the same user outside the sandbox can still read
`refine-runs/*.json`, so it is not a defence against that user. The record file is named
by the run, not readable by eye: `<sha256-hex>.json`, where the hash covers the
lowercased `owner/name`, the issue or pull request number and the workflow word
(`refine`, `implement`, `ci-repair`, `merge-repair` or `babysit-review`), each followed
by a NUL separator except the last. Compute the name (the command lowercases the
repository for you, so `Acme/Widgets` and `acme/widgets` give the same name), then
delete that one file only after you have confirmed the run is gone (no
`<number>-refine` or `<number>-implement` tmux window or Herdr terminal, and no
sandbox process for it; a Herdr terminal of a schema 3 record may also carry the
repo-scoped name `<number>-<workflow>-<8 hex digits>`, the first 8 hex digits of the
SHA-256 of the lowercased repository). The example is for a refine run; use
`implement` in place of `refine` for an implement run:

```bash
printf '%s\0%s\0%s' "$(printf '%s' Acme/Widgets | tr '[:upper:]' '[:lower:]')" 42 refine | sha256sum
rm "${XDG_STATE_HOME:-$HOME/.local/state}/cenci/refine-runs/<sha256-hex>.json"
```

If the file is owned by another user or writable by others, first check that the
`refine-runs/` directory and its parent are mode `0700` and owned by you before
deleting anything, and treat a mismatch as a host-integrity problem rather than
ordinary corruption.

Delete no other file in that directory (the `.lock` file and other issues'
records belong to cenci). Deleting the record while its terminal still exists
lets the next call start a second interview on the same issue.

**No native URL.** cenci does not capture Claude's native Remote Control URL, and
no URL appears in stdout, stderr or the record file in any state.
`nativeUrl` is always `null` and `nativeUrlNote` says the installed client
exposes only the in-app name and the terminal handle. Capturing the native URL
is deferred to a follow-up ticket.

**What this does not see.**

- A phone disconnect, or a lost Remote Control connection, is invisible to
  cenci: while a process carries the recorded launch ID the result stays
  `active`. Check Claude's own `/remote-control` status in the terminal.
- Runs are serialized per host. A refinement started on another machine is
  caught only by the refine skill's existing `Working` label and ticket
  ownership checks, not by this command.
- On tmux only a `cenci run refine <number>` or `cenci run implement <number>`
  that requests Remote Control, by `--remote-control` or by `remoteControl.refine` /
  `remoteControl.implement` (and is eligible), reserves or reuses a run; a tmux
  launch that requests nothing (`--no-remote-control`, the key off, or a declined
  config request) is not blocked by an existing record. On Herdr Core every tracked
  launch reserves or reuses a run, Remote Control or not (see
  [Tracked launches](#tracked-launches-on-herdr-core)); an untracked one (free text,
  `review`, `address-review`, `configure`, no GitHub `origin`, a custom
  `sandboxCommand`) never touches the record. Dispatch, babysit and `cenci remote`
  never touch the record. `--dry-run` writes no record and prints no launch ID.

**Installed-client smoke procedure.** Run this once on a real host to check the
`--remote-control=<name>` argument form and the phone path end to end:

1. From a repository whose `origin` is a GitHub remote, run
   `cenci run refine <number> --remote-control` (add `--backend tmux` to check
   tmux). Attach to the terminal.
2. Accept the first-use Remote Control consent and trust prompts locally in that
   terminal.
3. Confirm the session appears in the Claude app's Code list under
   `<owner>/<repo> #<number>`.
4. Answer one interview question from the phone and the next one from the
   terminal, and check both answers land in the same conversation.
5. Repeat with an ineligible or unavailable connection (for example a login with
   no claude.ai subscription, or the network off) and confirm the local terminal
   session still starts and continues the interview.

### The join key survives the daemon

`run` creates the window with `automatic-rename off`. When the daemon later tracks it,
it sees the window is manually named and preserves `<number>-<skill>` instead of
overwriting it with the detected task name — so the join key flows through to the
status snapshot's `window_name`.

### Grouped-session guard

New windows propagate to every session in a tmux session group, so `run` refuses to
spawn into a grouped session (non-zero exit, no window created). Pass an ungrouped
`--session` to target a specific session.

### Configuration

The built-in defaults for the client and the sandbox launch come from `internal/setupdefaults`; [`docs/configuration-defaults.md`](../docs/configuration-defaults.md) lists each control with its owner and default. `dispatch.repos[].session` is never back-filled by them.

Every Codex workflow launches in Default mode, on both the host and in the
sandbox. `cenci run <workflow> <target> --agent codex` sends the bare prompt
`$cenci:<workflow> <target>` and never stages Plan mode. Standalone ticket
implementation and refinement run directly in verified Default mode.
Implementation follows the repository planning policy, attended override
and pipeline authorization. Refinement still honors
`refinement.confirmBeforeApply: true`. Explicit Plan mode remains read-only
and retains the persist and apply handoff. Other planning workflows
can still ask you to type `/plan` and resend.
Babysit's `babysit-review` (the `address-review` skill's finite receipt
branch, run through `codex exec` with `CENCI_ATTENDED=0` and a
`--receipt-nonce` argument) needs no Plan-mode turn.

Built-in Go templates cover the Claude and Codex workflows below with zero config. An
optional `config.json` (respecting `$XDG_CONFIG_HOME`, or `--config`) overrides the
defaults and adds agents or workflows — the tokens `{ticket}` and `{model}` are
substituted at launch. Launches run inside the cenci-sandbox container by default; the
`"sandbox"` field below is optional and, when set to `false`, opts every launch out to
the host (the same as passing `--no-sandbox`). A top-level `"remoteControl": {"refine":
true, "implement": true}` object makes `cenci run refine` and `cenci run implement`
request Claude's Remote Control by default, each by its own key (see
[Requesting Remote Control from the host config](#requesting-remote-control-from-the-host-config)).
The table is generated from the built-in
templates and checked by a test (`go test ./internal/run -run
TestReadmeCapabilityTableInSync -update-readme` regenerates it):

<!-- cenci:capability-table:begin -->
| Workflow | claude | codex |
|---|---|---|
| `address-review` | yes | yes |
| `babysit` | yes | yes |
| `babysit-attention` | yes | yes |
| `babysit-review` | yes | yes |
| `ci-repair` | yes | yes |
| `configure` | — | yes |
| `implement` | yes | yes |
| `maintain` | — | yes |
| `merge-repair` | yes | — |
| `refactor` | — | yes |
| `refine` | yes | yes |
| `review` | — | yes |
| `sync` | — | yes |
| sandbox command | `cenci open` | `cenci open` |

`opencode`: OpenCode is temporarily disabled; development resumes only after owner opt-in (https://github.com/matteobortolazzo/cenci/milestone/18)
<!-- cenci:capability-table:end -->

```json
{
  "defaultAgent": "claude",
  "sandbox": false,
  "agents": {
    "claude": {
      "command": "claude",
      "sandboxCommand": "cenci open",
      "workflows": {
        "implement": { "args": ["--", "/cenci:implement {ticket}"] }
      }
    },
    "codex": {
      "command": "codex",
      "model": "gpt-6.2-sol"
    }
  }
}
```

A launch that cannot succeed is refused **before** any tmux window is created (exit 1,
no resolved command). The first three refusals below also apply in `--dry-run`; the
Codex adapter check does not (see its entry):

- **Missing template:** an unknown agent, or an agent without the requested workflow,
  fails naming the agent, the workflow, and the remedy (`define
  agents.<agent>.workflows.<workflow> in <config path>`). Only the pairs in the table
  above ship built in; anything else needs a `config.json` entry.
- **Unsatisfied sandbox:** the sandbox is requested by `--sandbox`, by `"sandbox": true`
  in the config, or by default. An agent without a `sandboxCommand` (an empty or
  whitespace-only value counts as unset) cannot satisfy it, and `run` does **not** fall
  back to the host command. Either configure `agents.<agent>.sandboxCommand`, or opt out
  explicitly with `--no-sandbox` / `"sandbox": false`. Both built-in agents already
  define `sandboxCommand`, so only custom agents are affected.
- **Disabled agent:** OpenCode is temporarily disabled; adding a `config.json` entry
  does not bypass the pause (see the OpenCode note below).
- **Codex adapter unavailable (host only):** a real host launch (`--no-sandbox` or
  `"sandbox": false`) of a built-in Codex workflow asks the Codex it would run
  (`agents.codex.command`, `codex` by default) `plugin list --json` and refuses
  unless `cenci@cenci` is installed, explicitly enabled, and its installed plugin root
  (`${CODEX_HOME:-$HOME/.codex}/plugins/cache/cenci/cenci/<version>`) holds the
  workflow's declared adapter (`skills/<workflow>/codex.md`, or the portable
  `skills/<workflow>/SKILL.md` for Codex `babysit`) as a non-empty file. The refusal
  names the plugin, the workflow and the remedy. Built-in host Implement
  prompts for a ticket number or its saved plan also require nonempty
  `skills/implement/direct.md` and `codex/direct-implement.mjs` in the same
  installation. Update Flow to 1.69.21 or later if either file is missing.
  Plan-only dispatch, explicit persist and apply, ticketless requests and
  custom host arguments keep the ordinary adapter check.
  Cases: `cenci@cenci` is not
  installed; it is disabled; the installed plugin lacks the declared adapter; or the
  probe cannot resolve these facts (Codex missing, failing or timing out, unparseable
  or ambiguous output, an unsafe version, a relative `CODEX_HOME`) — it fails closed.
  Remedy: `codex plugin add cenci@cenci`, set `plugins."cenci@cenci".enabled = true`
  in the Codex config, or launch in the sandbox. The same refusal reaches `cenci
  dispatch` and `cenci babysit` launches before any window is spawned, so a babysit
  launch refused this way does not advance ci-repair attempts or mark feedback as
  launched, and never switches agents. Sandbox launches skip the probe and rely on
  boot-time provisioning of the configured plugins (`provision_codex_plugins` in
  `sandbox/lib/migrate-settings.sh`; the `sandbox.plugins` setting, default both).
  Claude launches and user-defined (config-only) workflows are not probed, and
  `--dry-run` does not check the installed plugin. For a real launch, tmux and
  Herdr use the Codex executable and `CODEX_HOME` that passed the probe even
  when the server inherited a different environment. The probe runs in the
  requested directory using the first word of the configured host command.
  Additional `--profile` or `-c` flags can still change which settings Codex loads.

`cenci run` exit statuses: `0` launched (a failure to record `@cenci-repo-dir` on the
new window only prints a warning); `1` refused or failed before the window was
spawned; `2` usage error; `3` the window or terminal exists, or may exist, although
`run` reports an error. On tmux, `3` means the window was spawned but a post-spawn step
(setting `automatic-rename off`) failed, so an agent session is starting. On an untracked
Herdr Core launch, `3` means `herdr-core` was ended by a signal, ran past the 30-second
launch timeout or left its pipes open, returned an unreadable receipt, or the terminal
address could not be written; check `herdr-core ls` before launching again. An untracked
launch that Core refuses with `herdr-core`'s own exit status, or whose `herdr-core` never
started, exits `1`. Tracked launches do not exit `3` for those five failures, because the
run record decides (see [Tracked launches](#tracked-launches-on-herdr-core)).
`cenci babysit` counts a `3` from a `ci-repair` or `babysit-review`
launch as dispatched instead of launching a second worker, and a `3` from a Core
`babysit-attention` launch as sent.

The `2` cases for `--tmux-socket` (ticket #1431) both print one stderr line and
create no window: a value that is not an absolute path, or that holds a tab or newline
(the value is never echoed); and an explicit socket that is not the first field of
`$TMUX` while `--session` is empty, because without `--session` the target is
`$TMUX_PANE`'s session and a `%N` pane id only means something on the invoking pane's
own server. The hint says to pass `--session <name>` to launch on another server.

Unattended paths — `cenci dispatch` and `cenci babysit` arming — are stricter than
`run`: they accept only built-in (agent, workflow) pairs from the table above, and a
`config.json` entry never counts. A custom agent, or one defined only in the config
file, is skipped by dispatch and refused at babysit arming.

`--dry-run` also prints a `template:` line saying where the template came from:
`built-in`, or `user-defined (<config path>)` for a pair that exists only in the config
file. Overriding only the `args` of a built-in workflow still counts as `built-in`.

A workflow can optionally define `sandboxArgs` to replace its host `args` when
`sandboxCommand` is selected. Both support the same placeholders and merge
independently; an empty array keeps the built-in value. For example, one-shot
Claude uses host `args: ["--print", "--output-format", "stream-json", "--verbose", "--",
"<prompt>"]`, but needs `sandboxArgs: ["--", "--print", "--output-format", "stream-json",
"--verbose", "<prompt>"]` to forward print mode through `cenci open` rather than
treating it as a launcher flag.

The built-in Codex workflows use the same mechanism so the sandbox launch names its
agent: host `args` are `["<prompt>"]`, and `sandboxArgs` are `["--agent", "codex",
"--", "<prompt>"]`, i.e. `cenci open [--model <m>] --agent codex -- <prompt>` with the
prompt one verbatim argument after `--` (without `--agent codex`, `cenci open`
would default to Claude). Because `args` and `sandboxArgs` merge independently,
overriding only a built-in Codex workflow's `args` in `config.json` changes host
launches (`--no-sandbox`) only; sandbox launches keep the built-in `sandboxArgs`. To
change a sandbox launch, set `sandboxArgs` too. A workflow you define yourself with no
`sandboxArgs` runs as `cenci open <its args>`, with no injected `--agent`.

`ci-repair` (and `babysit-review`, below) is a one-shot exception among the built-in
workflows, so a finished repair never leaves an interactive prompt behind:

- Claude host: `claude --print --output-format stream-json --verbose --
  "/cenci:ci-repair {ticket}"` (`args: ["--print", "--output-format", "stream-json",
  "--verbose", "--", "<prompt>"]`); sandbox: `cenci open -- --print --output-format
  stream-json --verbose "/cenci:ci-repair {ticket}"` (`sandboxArgs: ["--", "--print",
  "--output-format", "stream-json", "--verbose", "<prompt>"]`). `cenci run` launches
  each wrapped in [`cenci format-stream`](#readable-progress-and-self-closing-windows-cenci-format-stream)
  (#1604): host `cenci format-stream -- claude [--model <m>] --print --output-format
  stream-json --verbose -- <prompt>`, sandbox `cenci format-stream --sandbox -- cenci
  open [--model <m>] -- --print --output-format stream-json --verbose <prompt>`. The
  prefix is added at launch, not stored in `args`/`sandboxArgs`.
- Codex host: `codex exec --json "$cenci:ci-repair {ticket}"` (`args: ["exec", "--json",
  "<prompt>"]`); sandbox: `cenci open --agent codex -- exec --json "$cenci:ci-repair
  {ticket}"` (`sandboxArgs: ["--agent", "codex", "--", "exec", "--json", "<prompt>"]`).
  `cenci run` launches each wrapped in `cenci format-stream --agent codex` (#2101): host
  `cenci format-stream --agent codex -- codex exec [--model <m>] --json <prompt>`, sandbox
  `cenci format-stream --agent codex --sandbox -- cenci open [--model <m>] --agent codex --
  exec --json <prompt>`.

When a Codex passthrough starts with `exec`, the sandbox launcher places its agent flags
(`--dangerously-bypass-approvals-and-sandbox`, `--dangerously-bypass-hook-trust`,
`--model <m>`, any `--add-dir=`) after `exec`, and a host Codex `--model` likewise goes
after a leading `exec`; the flag set is unchanged. Host launches add no
permission-bypass flags, so a denied tool ends the run with a reported failure.
`cenci babysit` names the window `<PR>-ci-repair`: its argument leads with the PR
number. A custom `agents.<agent>.workflows.ci-repair` template is used verbatim, never
rewritten to `--print` or `exec`, and must itself be finite, because babysit reads a
live `<PR>-ci-repair` pane as a repair still running. Overriding only its `args` keeps
the built-in finite `sandboxArgs` for sandbox launches, formatter included. Verbatim
also means per side for the formatter: a file that sets `args` runs the host argv exactly
as configured, with no `cenci format-stream` prefix and no added flags, and one that sets
`sandboxArgs` does the same for the sandbox argv; the side it leaves alone keeps its
built-in argv and its formatter. Overriding only `command`, `sandboxCommand` or `model`,
or setting an empty array, keeps the formatter. The same applies to `merge-repair`
(Claude only) and, per side, to the Codex `ci-repair` and `babysit-review` templates.
Every other built-in workflow is never wrapped.

The sandbox attach flag follows the passthrough (#1604, #2101):

- A Claude print passthrough (agent `claude`, no `--shell`, and `--print` or `-p` before any
  `--` in the forwarded arguments) runs `docker exec -i`, with no pseudo-terminal, because
  print-mode Claude never reads the TTY and the formatter's piped stdin is not one.
- A Codex `exec` passthrough (agent `codex`, no `--shell`, and `exec` as the first
  forwarded argument) follows the launcher's own stdin, because `codex exec` waits for an
  open stdin to close before it starts:
  - a terminal runs `docker exec -it`, so Ctrl+C reaches a hand-typed
    `cenci open --agent codex -- exec ...`;
  - a pipe or a regular file runs `docker exec -i`, so `git diff | cenci open --agent codex
    -- exec "review"` delivers the diff;
  - anything else, the `/dev/null` that `cenci format-stream` gives its child included, and
    a stdin that cannot be read run `docker exec` with neither `-i` nor `-t`.
- Everything else runs `docker exec -it`: interactive Claude and Codex, a Claude
  passthrough of `exec x`, `--shell`, and a `-p` that appears only after the `--` (inside
  the prompt section).

`babysit-review` (#1472) is the supervisor-only review worker, one-shot the same way as
`ci-repair`: Claude `--print` (with `--output-format stream-json --verbose`, under
`cenci format-stream`) and `codex exec --json` (under `cenci format-stream --agent codex`),
host and sandbox argv built like the `ci-repair` rows above, but running the `address-review` skill's finite receipt branch
(the template key, not the skill, names the `<PR>-babysit-review` window). Its argument is
`<PR> --receipt-nonce <nonce> discussion:<id>=<sha256>[:untrusted] …` (the suffix marks a
comment whose author lacks write permission, which the worker never acts on and a receipt
can never mark `addressed`; inline and review feedback from non-write authors is likewise never
acted on) and `cenci babysit` launches it
with `--unattended`. The `address-review` template itself is unchanged, so a human-launched
interactive review keeps its behavior. A live `<PR>-babysit-review` pane is read as a branch
writer, like `<PR>-ci-repair` (see Automerge below).

**OpenCode (paused):** the retained adapter targets OpenCode 1.18.3 or newer. Doctor
reports the pause and inspects legacy integration state (see
[Installer integration](#installer-integration-cenci-doctor-cenci-update-cenci-uninstall)
below). Model/provider resolution follows the same override chain as the
`--model` flag above: an explicit `--model` flag on the command line overrides
the agent's `model` in `config.json`, which in turn overrides whatever
provider/model OpenCode itself would default to when neither is set.

Known limitations: no `TokenReader` is wired for OpenCode yet, so it has no
usage-budget headroom tracking (see [Budget headroom](#budget-headroom)
below); and it has no one-token `open` shortcut yet (see the shortcut table
below). `--agent opencode` currently refuses.

### Readable progress and self-closing windows (`cenci format-stream`)

`cenci run` wraps the built-in Claude `ci-repair`, `babysit-review` and `merge-repair`
workers (#1604) and the built-in Codex `ci-repair` and `babysit-review` workers (#2101) in
`cenci format-stream`, so their tmux window shows live progress instead of staying blank
until the run ends, ignores keys typed into it, and closes by itself shortly after the
agent reports its result. You normally never type it; it appears in the `command:` line of
`cenci run --dry-run`.

```text
cenci format-stream [--sandbox] [--agent claude|codex] -- <command> [args...]
```

Flags are read only before the first `--`; everything after it is the agent's argv.
`--agent` names the client whose stream the command prints and defaults to `claude`; an
empty or other value is a usage error. The agent runs as a child with stdin on `/dev/null`, stdout piped through the formatter and
stderr passed straight to the pane. `--sandbox` (added only to the sandbox argv) also
stops the in-container agent, with `sandbox.KillLaunch`, before signaling the host
`docker exec` client. Where the launch comes from depends on the terminal:

- With `$TMUX` or `$TMUX_PANE` set, from the `@cenci-launch-id`, `@cenci-container` and
  `@cenci-runtime` options of the formatter's own `$TMUX_PANE`.
- With neither set (a Herdr Core terminal), from the run record of
  `CENCI_RUN_LAUNCH_ID`. Only a verified Herdr Core run is stopped, verified on the Core
  in the record's `socket`. A record without one is verified on the Core at
  `$HC_TERMINAL_SOCKET`, or on the default Core when that variable is unset; the
  record's identity check still applies.

A missing or invalid tag, a missing or malformed launch ID, or a run that cannot be
verified prints `[cenci] in-container agent not stopped: <reason>` and the host child is
still stopped. A source that fails never falls back to the other. When the Herdr terminal
is already gone the run no longer verifies, and the launch watchdog stops the agent
instead. Without `--sandbox` no pane option or run record is read.

Each stream line is printed as text with control characters, ESC and DEL removed:

| Prefix | Printed for |
|---|---|
| (none) | assistant text, as its text lines |
| `[start] session <id>, model <model>` | the `system` `init` event |
| `[tool] <name>: <summary>` | a `tool_use` block; the summary is the tool's main input (`command` for Bash, `file_path`, `pattern`, `description`, `url`, `query`, `skill`; otherwise the first string field) cut to 120 runes |
| `[tool error] <first line>` | a `tool_result` with `is_error: true`, cut to 200 runes; other tool results print nothing |
| `[result] <subtype>` | the `result` event, with `(error)`, turns, duration and cost when present; an error result adds an `[error] <first line>` line |
| `[raw] <line>` | a line that is not a recognized event (plain text from `cenci open`, malformed JSON), capped at 2,000 bytes; a line over 8 MiB is cut there and printed once as `[raw] … [truncated]` |
| `[cenci] <note>` | the formatter's own notes: `run ended without a result (<status>)`, `could not start <argv0>: <error>`, `in-container agent not stopped: <reason>`, `in-container agent stop failed: <err>`, `stream read failed: <err>` |

With `--agent codex` the lines come from the `codex exec --json` events. The `[raw]` and
`[cenci]` rows above apply unchanged.

| Prefix | Printed for |
|---|---|
| (none) | a completed `agent_message` item, as its text lines |
| `[start] session <id>` | `thread.started` |
| `[tool] <item type>: <summary>` | a started tool call, or a completed `file_change` with its paths |
| `[tool error] <item type> failed` or `declined` | a completed item with that status, followed by `, exit <n>` and `: <detail>` when the item has them |
| `[error] <message>` | a top-level `error` event or an `error` item, with the whole message on one line of at most 500 characters; neither ends the run, because Codex also prints one for each reconnect attempt |
| `[result] completed` | `turn.completed`, a success result |
| `[result] failed (error)` | `turn.failed`, an error result, with an `[error] <message>` line when it has a message |

For Codex, `result` below means `turn.completed` or `turn.failed`.

After the first `result` the agent has 3 seconds to exit on its own. If it is still
running the formatter sends SIGTERM, then SIGKILL after `CENCI_SANDBOX_REAP_GRACE_SECS`
(default 5s), and exits, which closes the window; `cenci run` sets no `remain-on-exit`.
A stream that ends without a `result`, or a SIGINT, SIGTERM or SIGHUP before one, stops
the agent the same way and prints the `run ended without a result` note. When stdin is a
terminal the formatter runs `stty -echo` for its lifetime and restores the saved state on
exit; with any other stdin it runs no `stty`.

In a Herdr Core terminal the formatter also reports the run's status to Core (OSC 7501,
client name `claude-code`, or `codex` with `--agent codex`): `working` once the agent has started, then `done` for a
success `result` or `error` for an error `result`, a run that ends without one, or an
agent that cannot start. A report holds only the state and the client name. It is sent
only when stdout itself is a terminal outside tmux, so a tmux window or a pipe gets none,
and a failed write changes neither the output nor the exit code. The formatter exits no
sooner than 500ms after its last report, so the outcome can be read before Core clears it.

Exit codes: `0` the result was not an error; `1` an error result, no result, or the
command could not start; `2` usage error (no `--`, no command after it, or an unknown
flag; one stderr line). `-h`/`--help` prints usage to stdout and exits `0`. Babysit does
not read the exit code. A Claude run can emit an early `result` per background-task
notification, which would stop a run still working on one; see
[docs/babysit.md](docs/babysit.md).

## Local incident worker (`cenci incident`)

The optional incident worker consumes Azure Monitor common-schema alerts from
Service Bus, persists/deduplicates incident jobs, investigates with read-only
telemetry, and produces a draft fix PR or a report for human review. It runs
separately from the attention daemon and is disabled until explicitly configured.
For an end-to-end walk-through (preview, identity and roles, service account,
verification, staging smoke test, migration, renewal and undo) follow the
[seven-step tutorial](docs/incident-worker.md#tutorial-a-worker-identity-on-a-local-host);
a worker on an Azure host with a managed or workload identity uses
[Azure-hosted worker identity](docs/incident-worker.md#azure-hosted-worker-identity).

```bash
cenci incident setup --config /absolute/path/incidents.json [--apply [--yes]] [--replace-auth]
cenci incident run --config /absolute/path/incidents.json
cenci incident verify --config /absolute/path/incidents.json [--propagation-wait 5m]
cenci incident status --state-dir /absolute/path/incident-state
cenci incident cancel --state-dir /absolute/path/incident-state --id INCIDENT_KEY
```

`run` stays in the foreground for a service manager to supervise. It requires an
explicit `auth` worker identity in its config (a certificate, managed identity or
workload identity; there is no ambient Azure fallback) and refuses to start
without one; see [Worker identity](docs/incident-worker.md#worker-identity).
`verify` authenticates as that same identity without starting the worker, prints
the tenant, application and principal IDs from the token claims, and runs bounded
read-only probes: each resource's configured `query` over a 5-minute timespan and
a one-message broker peek. It prints one line per probe (`ok`, or one of
`authentication-failed`, `identity-mismatch`, `authorization-denied`,
`rbac-propagation-timeout`, `resource-not-found`, `unreachable`), never the token,
certificate, rows or message bodies, and writes no files. It exits 0 when every
probe is `ok`, 1 when any fails, and 2 on a usage error. With
`--propagation-wait D` (30s to 15m, `verify` only) it retries only
`authorization-denied` probes every 30 seconds until the window ends, for RBAC
that has just been granted; see
[Verifying the identity](docs/incident-worker.md#verifying-the-identity).

Without `--apply`, `setup` is a read-only preview that explains the worker identity and prints the
commands to create it. It writes no file, changes nothing in Azure, and needs
neither `enabled: true` nor an `auth` section in the config. It discovers values
with read-only `az` calls when `az` is usable, and otherwise still renders every
step with `<placeholder>` tokens. Example with a certificate identity:

```bash
cenci incident setup --config /absolute/path/incidents.json \
  --tenant TENANT_UUID --subscription SUBSCRIPTION_UUID \
  --certificate-path /home/incident/.config/cenci/worker.pem
```

Flags (`--config` is required; every other flag is optional):

- `--config PATH` — the incident worker JSON config to preview against.
- `--tenant UUID` — Entra tenant the worker authenticates in (default: the `az` login tenant).
- `--subscription UUID` — subscription searched for the namespace and workspaces (default: the `az` default, shown only as a discovered candidate).
- `--identity new|existing|managed` — which worker identity to plan for (default `new`).
- `--client-id UUID` — client ID of the identity (required for `existing`; optional for `managed`; with `new` only together with `--apply`, where it adopts nothing but the application this setup's own journal recorded, otherwise exit 2).
- `--principal-object-id UUID` — object ID of a managed identity's principal (`managed` only; a placeholder is shown when absent).
- `--display-name NAME` — display name for a `new` identity (default `cenci-incident-worker`).
- `--certificate-path PATH` — absolute path of the worker's certificate and key PEM (not allowed with `managed`). With `--apply --identity new` a missing file is generated there (created exclusively, mode 0600, never overwritten) and an existing file is used read-only.
- `--service-bus-namespace-id ID` — Service Bus namespace resource ID, when it cannot be discovered.
- `--workspace-resource-id UUID=ID` — resource ID for a configured workspace UUID that cannot be discovered (repeatable; each UUID once, a repeated UUID is refused with exit 2).
- `--apply` — carry the plan out instead of previewing it (`--identity new`, `existing` or `managed`; see below).
- `--yes` — with `--apply`, confirm without the prompt; required when stdin is not a terminal.
- `--replace-auth` — with `--apply`, replace a config `auth` section that differs from the plan.

Exit codes of the preview: `0` a preview was rendered (including a guidance-only one when `az` is
missing or not signed in); `1` the config is unusable or a discovery step failed
(malformed, oversized or timed-out `az` output, or a value that contradicts your
input); `2` a usage error such as a bad flag value or conflicting identity flags.
See [Setup preview](docs/incident-worker.md#setup-preview) for what it runs and
prints.

`cenci incident setup --apply` carries the plan out after you confirm it. It
prints the full plan (tenant, subscription, identity, every role and scope, every
local file) and asks `Apply this plan? [y/N]`; only `y` or `Y` continues. Without a
terminal on stdin you must pass `--yes` and supply every input as a flag
(`--tenant`, `--subscription`, `--identity`, `--service-bus-namespace-id`, a
`--workspace-resource-id` for each configured workspace, `--certificate-path` for
`new` and `existing`, `--principal-object-id` for `managed`), or it exits 2 naming
the missing flag. With `--identity existing` or `managed` it creates only the
missing role assignments. With `--identity new` it also creates the identity: it
generates the certificate and private key into `--certificate-path` (only when the
file is absent; an existing file is validated and used, never overwritten), creates
the app registration under a nonce-suffixed display name
(`<display-name>-<16 hex>`, journaled before the app is created), creates its
service principal and uploads only the public certificate with `az ad app
credential reset --append`, so the private key never reaches `az` and no existing
credential is replaced. It writes only the config's `auth` section (for `managed`,
pinned to the principal with `principalObjectId`), runs the checks of `verify`
(waiting up to 10 minutes for propagation when this run created an application,
service principal, credential or role assignment, or when this run or a run in the
last 10 minutes attempted a role assignment) and records progress in
`setup-journal.json` in the config's state directory, so a rerun creates nothing
twice, adopts what already exists and resumes where a failure stopped. It never
deletes anything and never starts the worker. Apply exits `0` when complete, `1` on
a runtime failure, a declined prompt or a failed verify probe, and `2` on a usage
error (`--yes` or `--replace-auth` without `--apply`, an omitted `--identity`, a
missing input with `--yes`, a non-terminal stdin without `--yes`). On a
terminal without `--yes` any other missing input is not a usage error: setup
discovers what it can and shows it in the plan, and only a value discovery cannot
resolve or confirm (for example `--certificate-path`) exits `1` naming the flag
before the prompt. See
[Setup apply](docs/incident-worker.md#setup-apply).

`status` prints persistent JSON without Azure or agent access, and `cancel` needs
no Azure identity either. `cancel` stops queued/active work;
it preserves reports, branches, and existing PRs. Merge, deployment, and production
changes require human review. See [setup, policy, limits, and recovery](docs/incident-worker.md)
before opting in. The initial adapter uses Claude Code in an isolated container.

## Auto-dispatch (`cenci dispatch`)

Once planning is human-gated and a planned plan shows up on the board as the
`Planned` state, *picking it up* is pure policy — no LLM in the dispatcher.
`cenci dispatch` walks the configured repos, matches each `Planned` ticket to
its planned `.plans/<id>-*.md` file, requires the ticket's sole assignee to match
the active account returned by `gh api user`, checks capacity/budget gates, and —
for every ticket that clears them — runs exactly what a human would press:
`cenci run implement .plans/<file> --agent <chosen>`. The intelligence stays
inside the dispatched sessions; the dispatcher is config plus a pure decision
function.

Unassigned tickets, tickets owned by another GitHub user, and tickets with multiple
assignees are logged as explicit skips. Git commit `user.name` and `user.email` are
not used for ownership. If the active GitHub login cannot be resolved, the pass fails
closed and launches nothing.

```bash
# Print the decision table without spawning anything (a single preview pass)
cenci dispatch --dry-run
# owner/name#45 skip: not Planned
# owner/name#80 skip: awaiting human plan review (sensitive-path: src/auth/session.go [*auth*])
# owner/name#78 dispatch (claude, 78-add-cache.md, session "work"): dispatch; session not probed (dry-run)

# Run a single pass
cenci dispatch --once

# Run continuously, re-evaluating every 5 minutes
cenci dispatch --interval 5m

# Run a single failure-reconciliation pass (recover stranded dispatched work)
cenci dispatch --reconcile

# Release a plan held for human review, after reading it (attended sessions only)
cenci dispatch approve 80
# hold reason: sensitive-path (src/auth/session.go [*auth*])
# approved #80: .plans/80-add-retry.md (sha256 3f9a1c0b7e42)
```

| Flag | Purpose |
|------|---------|
| `--once` | Run a single dispatch pass then exit (the default when neither `--once` nor `--interval` is given) |
| `--interval <dur>` | Re-run on this interval (e.g. `5m`); mutually exclusive with `--once` |
| `--reconcile` | Run one failure-reconciliation pass instead of a dispatch pass (see [Failure reconciliation](#failure-reconciliation)); pair with a cron entry |
| `--dry-run` | Print the decision (or reconciliation) table and never spawn, edit a label or merge; it still runs the default-branch sync's `git fetch` for real (updates each enrolled repo's remote-tracking refs only, so the decision table reflects an accurate gate) but never the `merge --ff-only`; plan staleness then reads `refs/remotes/origin/<default>` where the real pass reads `HEAD` after its fast-forward, giving the same verdict (see [Local main sync](#local-main-sync)) — see [Pickup rules and gates](#pickup-rules-and-gates). For each decision that would launch, the preview also prints the command a launch would run for that decision's options (the `session:`, `window:`, `command:` and `template:` lines of `cenci run --dry-run`, so a `pane` repo's Claude launch shows `CENCI_ATTENDED=0 CENCI_STOP_QUESTIONS=pane`), still without spawning, claiming or editing anything. It shows the posture variables only: it does not verify that the client executable exists or that the session is eligible, and a preview that cannot be built is logged as `launch preview unavailable` without failing the pass. A dry run never probes tmux: a repo with no `repos[].session` shows `session unconfigured`, and a dispatch into a configured session is noted `session not probed (dry-run)`. **`--dry-run` cannot be combined with `--interval`** (ticket #1464): `cenci dispatch --dry-run --interval 5m` (in any flag spelling) exits `2` before loading config, with `cenci dispatch: --dry-run cannot be combined with --interval (continuous dry-run is not supported); use --dry-run --once for a single preview pass`. `--dry-run --interval 5m --once`, `--reconcile --dry-run --interval 5m` and `--interval 0 --dry-run` each still run a single preview pass |
| `--config <path>` | Config file (default: `$XDG_CONFIG_HOME/cenci/config.json`) |
| `--model <model>` | Model override for every session dispatched this pass — overrides `dispatch.model` and `agents.*.model` in `config.json`. With `--interval`, re-applied on every tick (a config reload can't drop it). |

Every ticket yields exactly one logged decision — dispatched or skipped, always with
a reason — so nothing fails silently. When a model is pinned (via `--model` or
`dispatch.model`), the resolved value is logged once per pass
(`dispatch: model override "..."`), so a dispatched session's model is never a
silent surprise — without a pin, it falls back to `agents.*.model`, or otherwise
whatever ambient default the agent CLI itself resolves.

A decision can carry a note after its reason, separated by `; `: a dry-run dispatch
reads `...: dispatch; session not probed (dry-run)`, and an in-flight legacy execution
reads `...: dispatch; legacy approval (unrecorded provenance)`. A note never turns a
dispatch into a skip, and the ` skip:`/` dispatch ` substrings stay as they were.

### Approving a held plan (`cenci dispatch approve`)

A plan saved for human review (Phase 1's `## New Plan` fallback, front matter
`approval: pending-human`) is recorded as `held` in `.cenci/pipeline/<id>.json` and
skipped with `awaiting human plan review (<reason>)` on every pass until a human releases
it (ticket #1464; see [Plan authorization](#plan-authorization) below). The suffix says
why the plan was held (ticket #1695): the condition codes in stored order, then at most
three matches as `<location> [<pattern>]` and `+<n> more`, or `(reason unrecorded)` for a
hold written without one. Read the plan, then release exactly those bytes from an
attended session:

```bash
cenci dispatch approve <id> [--repo PATH]
```

- On release it exits `0` and prints `approved #<id>: <plan path> (sha256 <first 12 hex>)`,
  plus `replaced authorization record: <kind>` when it replaced a record (`held`, an
  earlier `human` approval for other bytes, or an unreadable one). When the record it
  replaced was a readable `held` one, a `hold reason: <full reason>` line comes first: every
  stored condition and match plus the omitted count, or `hold reason: reason unrecorded`
  for a hold recorded without one. Any other replaced record prints no `hold reason:` line. It records
  `authorization.kind: human` (source `cli`) bound to the plan file's SHA-256, and the
  next pass launches the ticket with its `.plans/<file>` argument.
- A plan that is not held (`lean`, `trivial`, `lean-resumed`, `lean-decided` or an
  approval for these same bytes) exits `0` with `#<id> is not awaiting human review
  (<kind>)` and leaves the state file byte-identical.
- Exit `1`, writing nothing, for: an unattended session (`approval requires an attended
  session`), no plan file (`no plan file for #<id>`), several plan files (both paths
  named), an awaiting-input draft (answer the escalation on the ticket instead; if the
  ticket already carries a gate stop, a reply no longer resumes it, so also re-run
  `/cenci:implement <id>` attended), or an unreadable state file or symlinked
  `.cenci/pipeline` level.
- No id or an extra positional exits `2` with usage. `--repo` overrides the repo root
  (default: the git repo containing the current directory).
- A release does not restart a ticket that carries `Input Needed` (ticket #2081): dispatch
  leaves it there, and an attended re-run (`/cenci:implement <id>`) is the way forward.
  After a release, or when the plan is already authorized for these bytes, the command
  reads the ticket's labels with `gh`, naming the repository (the enrolled
  `dispatch.repos[]` entry holding the checkout, else its GitHub `origin`), and, for such a
  ticket, adds `note: #<id> carries
  the Input Needed label, so dispatch will not relaunch it; re-run /cenci:implement <id>
  attended`. When the labels cannot be read it says so and names the same re-run. The
  release and the exit code are the same either way. Approve only after the label is gone
  and `Planned` is back if you want dispatch to launch it.

Approval is bound to content: if the plan file changes afterwards, the next pass skips
the ticket with `plan changed since approval`, and running `cenci dispatch approve`
again releases the new bytes. The release is local by design: no GitHub comment, label
or answered question can release a held plan. Launching `/cenci:implement .plans/<file>`
yourself (attended) is the other release channel: its Phase 2 `cenci pipeline plan
<id> --approve` records the same `human` approval (source `attended-launch`).

### Enrollment (`cenci dispatch enroll|unenroll|status`)

The `dispatch.repos` list (below) is normally managed with these verbs instead of
hand-editing `config.json` — this is how lazyboards (and humans) register a repo for
dispatch:

```bash
cenci dispatch enroll   [--dir <path>] [--config <path>] [--session <name>]
cenci dispatch unenroll [--dir <path>] [--config <path>] [--repo owner/name]
cenci dispatch status   [--dir <path>] [--config <path>] [--json]
```

| Verb | Flags | Behavior |
|------|-------|----------|
| `enroll` | `--dir` (default cwd), `--config`, `--session` | Detects `owner/name` and the absolute dir from `--dir`'s git `origin` remote, then adds/updates the `repos` entry. Idempotent: a second run prints `Already enrolled owner/name (dir)` instead of duplicating the entry. `--session <name>` is optional and sets `repos[].session` — the tmux session that repo's dispatches target (see [Configuration](#configuration)). Omitting it preserves any existing session unchanged (this is how lazyboards' `d`-panel toggle, which never passes `--session`, avoids blanking an already-configured repo). An empty or whitespace-only `--session` is a usage error (exit `2`) rather than a silent clear — there is no un-set verb; unenrolling is how a repo leaves dispatch. Whenever the resulting entry's session is empty — on a fresh enrollment or a no-flag re-enrollment of an already session-less repo — the result line names the consequence and the fix: `Enrolled owner/name (dir); no tmux session set -- dispatch will skip this repo until you run: cenci dispatch enroll --session <name> (config: /abs/path)`. When the resulting entry has a session, the line instead ends `→ session <name>`. |
| `unenroll` | `--dir`, `--config`, `--repo owner/name` | Removes the `repos` entry. Idempotent: unenrolling a repo that isn't enrolled exits `0` with `Not enrolled: owner/name`. `--repo` unenrolls by name without touching git — use it when the repo's directory has moved or been deleted. `--repo` and an explicitly-passed `--dir` are mutually exclusive (exit `2`) since only one can identify the target. |
| `status` | `--dir`, `--config`, `--json` | Prints the current enrollment state without mutating anything. `--json` emits a single pinned line: `{"repo":"owner/name","dir":"/abs/path","enrolled":true,"session":"a-work","loop":{...}}`; when not enrolled, `dir` is still the **detected** absolute dir (not empty) and `session` is empty, even if the config file doesn't exist yet. Human output likewise names the session: `Enrolled owner/name (dir) → session a-work`, or `Enrolled owner/name (dir); no tmux session set` when unset. It then prints `Memory headroom: <N>%`, then `dailyQuota: off` or `dailyQuota: N per local day (used X)` (the unreadable variant is `dailyQuota: N per local day (daily quota state unreadable: <reason>)`), the repo's effective [machine-local filters](#machine-local-filters), a `Default holds:` line and `Config: <path>`, the config file actually loaded. The `Default holds:` line names the [default-held labels](#machine-local-filters) still held for the repo after positive-filter releases, plus the fixed parent rule: `Default holds: labels ["Manual" "Host" "Followup" "epic"], parents with sub-issues`, or `Default holds: parents with sub-issues` when every label is released. The filter lines are `Filters: unrestricted`, or one `Filters: <dimension> <values>` line per configured dimension in the order `milestones`, `labelsAll`, `labelsAny`, `labelsNone` (labels quoted, e.g. `Filters: labelsAny ["bug" "enhancement"]`). `--json` adds `"configPath":"/abs/config.json"` and `"filters":{"restricted":true,"milestones":[3],"labelsAll":[],"labelsAny":[],"labelsNone":[],"defaultHolds":["Manual","Host","Followup","epic"]}` — the five lists are always arrays, never `null`, and a repo with no filters, or that is not enrolled, reports `restricted:false` with empty arrays. `filters.defaultHolds` is the held label names only (default spelling, in the order `Manual`, `Host`, `Followup`, `epic`); the parent rule appears only in the human line. Duplicates are already collapsed. Filters are read from the selected user config only; an invalid `filters` block makes `status` exit `1`. |

An enrollment also holds `cenci babysit` to its repository: forwarded requests and
host commands from inside `dir` are bound to it (see
[`docs/babysit.md`](docs/babysit.md#forwarded-acknowledgement-1786)). Enroll the
primary checkout, so that the worktrees under it are covered, and check the
`owner/name` that `enroll` prints, because enrollment reads `origin` once.

Exit codes are consistent across all three verbs: `0` when the verb ran successfully
(enrolled/not-enrolled is a result, not a failure), `1` on a detection/IO error
(`cenci dispatch <verb>: <reason>` on stderr), `2` on bad flags (including the
`--repo`/`--dir` conflict above).

### Loop toggle (`cenci dispatch loop on|off|status`)

Toggles and reports the embedded fleet dispatch loop (`dispatch.loopEnabled`,
see [Configuration](#configuration)) without hand-editing `config.json`:

```bash
cenci dispatch loop on     [--config <path>] [--json]
cenci dispatch loop off    [--config <path>] [--json]
cenci dispatch loop status [--config <path>] [--json]
```

| Verb | Behavior |
|------|----------|
| `on` | Sets `dispatch.loopEnabled: true` (defaulting `dispatch.daemonInterval` to `"5m"` if unset), then prints the resolved state. |
| `off` | Sets `dispatch.loopEnabled: false`, then prints the resolved state. |
| `status` | Prints the resolved state without mutating anything. |

All three print the same resolved `DispatchState` — human-readable by default, or the
raw JSON object with `--json` (e.g. `{"enabled":true,"daemon_running":false,"interval":"5m",...}`).
When the daemon was reached but its snapshot couldn't be read for a reason other than
plain unreachability (permission-denied socket, corrupt/truncated snapshot), the
resolved state carries a `resolve_error` field with the real error text (rendered as a
`resolve_error: <text>` line in human output) — distinct from the loop's own redacted
`last_error`, and distinct from a daemon that simply isn't running, which stays silent.

**Breaking change:** the loop no longer auto-enables from a bare `daemonInterval`. It
now defaults to disabled and only dispatches once `loopEnabled` is explicitly set to
`true`. Existing installs that relied on `daemonInterval` alone must run `cenci
dispatch loop on` (or set `loopEnabled: true` directly) after upgrading, or dispatch
will silently stop.

A running `cenci daemon` always starts the embedded dispatch supervisor loop at
startup — `dispatch.loopEnabled` purely controls whether it *performs* passes, not
whether it runs. The loop reloads its config on a hardcoded 60s check interval (not
configurable) to pick up `loopEnabled` changes, so `dispatch loop on`/`off` take effect
within ≤60s of a running daemon, with no daemon restart and no new inbound IPC. While
disabled, the loop still wakes every 60s — it skips the dispatch/reconcile passes but
clears any stale failed-window badges and headroom overlays within that same window.
While enabled, configuration is still polled at least every 60 seconds, but the
dispatch/reconcile pair runs only at the configured `daemonInterval` deadline (and
immediately after enabling). Interval edits recalculate that deadline from the prior
pass completion without creating an extra pass. The loop publishes live state so that
`cenci dispatch status --json`'s `"loop"` object (`enabled`, `pass_running`,
`last_run_at`, `last_dispatched`, `last_skipped`, `last_error`) now reflects the live
daemon end-to-end, not just a config fallback. The same JSON carries a top-level
`memoryHeadroom` (the configured `dispatch.memoryHeadroom`), and the human output
adds a `Memory headroom: <N>%` line (`disabled` when `0`). `last_dispatched` counts successful
spawns (not merely dispatch decisions), and `last_error` is intentionally redacted to
`dispatch_pass_failed`, `reconcile_pass_failed`, `reconcile_state_unreadable`
(ticket #883, a persistent reconciliation-state corruption hold — see "Corrupt
reconciliation state" below), `dispatch_session_unconfigured`,
`dispatch_session_missing` (ticket #927: at least one enrolled repo's `session` is
unset, or names a tmux session absent from the server), or
`dispatch_session_probe_failed` (ticket #1464: the `tmux has-session` probe for a
repo's configured session itself failed), ranked in that order after
`reconcile_state_unreadable` and ahead of `dispatch_pass_failed`; detailed errors stay in
daemon logs.

**Stalled repos (#1710).** When a repo's configured session is found absent on
`dispatch.sessionMissingPasses` consecutive probed passes (the dispatch
`sessionMissingPasses` key, default `3`), the state gains a `stalled` array (omitted from the
JSON when empty) with one `{repo, session, socket, recover}` record per stalled repo, and
the human output prints one line per record, after the loop fields:

```console
  stalled: acme/widgets session "widgets" missing on /tmp/tmux-1000/cenci; recover: cd /home/me/widgets && cenci up
```

The recovery is `cenci up` run from the repo's `repos[].dir` for a configured-mode repo,
and `start session "<s>" on <socket>, or re-point it with cenci dispatch enroll --session <name>`
for a legacy-mode one. A `dir` containing anything outside `[A-Za-z0-9_./~+-]` is
`%q`-quoted, so config text cannot forge a line. The same condition raises one synthetic
`failed` attention entry named `<owner/repo> dispatch stalled` and one
`dispatch: loop stalled for <owner/repo>: session "<s>" missing on <socket>; recover: <command>`
log line. Both, and the `stalled:` line, clear on the first probed pass that finds the
session. The loop counts in memory only. A pass that skipped the repo's probe or whose
probe failed leaves the count unchanged. A deliberate work hold (for example mode
`off`) clears the repo's stall immediately. A daemon restart resets the count to
zero, and turning off the loop clears every count and stall. Only the daemon tracks
stalls. `cenci dispatch --once`, `--dry-run` and the foreground `--interval` loop
never raise one. `cenci status` prints the same line through the shared renderer.

This daemon-embedded path (`dispatch loop on` alongside a running `cenci daemon`)
is the canonical way to run dispatch continuously. `cenci dispatch --interval
<duration>` (see [Auto-dispatch](#auto-dispatch-cenci-dispatch)) remains a
separate, standalone loop for running dispatch directly from the CLI without a daemon.
It stops and exits nonzero on its first pass error, except a per-repo
session skip (`ErrSessionUnconfigured`, `ErrSessionMissing` or `ErrSessionProbeFailed`,
tickets #927 and #1464): that is logged and the loop keeps ticking, since it names a single
misconfigured repo rather than a fleet-wide failure. A failed config *reload*
(for example a bad edit to a [machine-local filter](#machine-local-filters)) behaves
the same way: the pass is skipped, nothing is dispatched, `dispatch: loading config: …`
is logged and the loop keeps ticking, so correcting the file restores dispatch on the
next pass. Only the initial load at startup exits nonzero. One-shot and reconcile
invocations still exit nonzero on any pass error, including a session skip — so the
misconfiguration is loud interactively. A dry run probes no session and returns no
session sentinel, so its exit code never depends on tmux. There is no continuous
dry run: `--dry-run` with `--interval` is rejected with exit `2`.

### Planning-pickup toggle (`cenci dispatch plan-refined on|off|status`)

Toggles and reports the fleet-wide `dispatch.planRefined` switch (see
[Planning pickup and autonomous re-plan](#planning-pickup-and-autonomous-re-plan))
without hand-editing `config.json`, mirroring the loop toggle above:

```bash
cenci dispatch plan-refined on     [--config <path>] [--json]
cenci dispatch plan-refined off    [--config <path>] [--json]
cenci dispatch plan-refined status [--config <path>] [--dir <path>] [--json]
```

`on`/`off` persist the toggle with the same atomic, key-preserving write as
`enroll` and `loop`, creating the config file (and parent directory) when none
exists yet. All three verbs then print the resolved state; `--json` emits a
single pinned object, e.g.
`{"enabled":true,"config":"/abs/path","repo":"owner/name","repo_autonomy":"lean","authorized":true,"attended":false}`.

Because the fleet flag alone never authorizes a planning pickup (#851/#877),
`status` run inside a git repository (or with `--dir`) also reports that repo's
half of the grant chain: `repo_autonomy` is the committed `planning.autonomy`
verdict read at `refs/remotes/origin/<default>` **as of the last fetch** (`<default>` is
the repository's `default_branch` from remote metadata, #1475, and a failed or invalid
metadata read reports `unreadable`, never a guess from a local branch or `origin/HEAD`; the
command never fetches and, unlike a dispatch pass, does not confirm that
ref against the remote's current default-branch tip, so after a deleted or renamed remote
default branch it can still
read a stale ref; a dispatch pass always fetches and confirms first, so its live
decision can be fresher and is the only one that authorizes a pickup), and `authorized`
is the combined verdict — `true` only when the fleet
flag is on, the fleet-wide [attended mode](#attended-mode-cenci-planning-attended-onoffstatus)
switch is off, **and** the tracking-ref value is exactly `"lean"`. A directory
that isn't a git repo omits the repo fields; a repo with no fetched
`origin/<default>` ref reports `unreadable`, the same fail-closed verdict the
dispatch gate itself uses. A malformed fleet `planning` block makes `status`
exit 1 with the error on stderr, same as a malformed `dispatch` block — never a
silent, confidently-wrong verdict.

### Attended mode (`cenci planning attended on|off|status`)

Toggles and reports the fleet-wide `planning.attended` narrowing switch — "a
human is at the keyboard on this machine right now" — without hand-editing
`config.json`:

```bash
cenci planning attended on     [--config <path>] [--json]
cenci planning attended off    [--config <path>] [--json]
cenci planning attended status [--config <path>] [--dir <path>] [--json]
```

`planning.attended` lives in its own top-level `planning` block in
`~/.config/cenci/config.json` — **fleet-scoped**, and distinct from the
repo-committed `planning.autonomy` key in each repo's own `.cenci/config.json`;
the two files silently ignore each other's key of the same parent-block name.
When on, every dispatch pass on this machine narrows any repo whose committed
`planning.autonomy` resolves `"lean"` to a deny for that pass, suppressing
unattended `Refined` planning pickups and autonomous re-plans there — it can
only ever *reduce* what a repo already opted into, never grant lean to a repo
that hasn't. `on`/`off` persist the toggle with the same atomic,
key-preserving write every fleet switch here uses, creating the config file
(and parent directory) when none exists yet.

`status` prints the fleet flag, and — inside a git repository or with `--dir`
— that repo's `planning.autonomy` verdict as of the last fetch, not confirmed
against the remote (`repo_autonomy`, unnarrowed: this probe always reports the repo's true
committed value, never the attended-narrowed one; like `dispatch plan-refined
status` it can lag the dispatch gate; the verdict is read at `refs/remotes/origin/<default>`,
the remote-metadata default branch, #1475, and the human output labels it `repo autonomy
(planning.autonomy @ origin/<default>, as of last fetch)` and, when not authorized, asks for
`planning.autonomy "lean" committed on origin/<default>`), `dispatch.planRefined`
(`plan_refined`), and the same three-factor combined `authorized` verdict
`cenci dispatch plan-refined status` prints — the two commands can never
disagree about whether a repo's pickups would actually fire. `--json` emits
`{"attended":true,"config":"/abs/path","repo":"owner/name","repo_autonomy":"lean","authorized":false,"plan_refined":true}`.
A malformed `planning` block makes `status` exit 1 with the error on stderr,
never a silent "off".

### Sensitive-path exemptions (`cenci planning sensitive-exemptions`)

Reports a repo's `security.sensitivePathExemptions` — the globs the flow
planning phase may subtract from its built-in sensitive-path set — as committed
on the **remote-confirmed** default branch, so a repo's own branch can never
exempt its own changes:

```bash
cenci planning sensitive-exemptions [--dir <path>] --json
```

`--dir` defaults to the current directory and must be a repository root with an
`origin` remote naming `owner/name`. `--json` is required: without it the verb
exits 2 with a one-line hint, as it does for an unknown flag or an extra
argument.

The read uses the same trust anchor as the `planning.autonomy` dispatch gate
(#903). The default branch name is the repository metadata `default_branch`
(through `gh`, like `dispatch` and `planning attended status`). The verb then
runs `git ls-remote --exit-code origin refs/heads/<default>` and reads
`.cenci/config.json` only with `git show <oid>:.cenci/config.json` at the tip
that call reported. A working-tree edit, a local unpushed commit and a stale or
moved tracking ref therefore never count. When the confirmed commit is missing
locally the verb runs one bounded `git fetch --no-tags origin
refs/heads/<default>` (repo hooks disabled) and checks again; the read is by
commit ID, so any remote-tracking ref the fetch updates is irrelevant. Every
git call is bounded by a timeout and runs with `--no-replace-objects`, so a
`refs/replace/*` entry can never redirect the confirmed-commit read.

The output is one JSON object:

```json
{"status":"ok","exemptions":["docs/lessons/*"],"ignored":0,"ref":"<commit id>","detail":""}
```

| Field | Meaning |
|---|---|
| `status` | `ok`, `absent`, `malformed`, `unconfirmed` or `unreadable` (below) |
| `exemptions` | The validated exemption globs, always an array (`[]` for every status but `ok`, and for an empty list) |
| `ignored` | How many entries were dropped for being empty or made only of `*` (they would exempt every path); `0` unless `status` is `ok` |
| `ref` | The confirmed default-branch commit the key was read at; empty when no commit was confirmed and readable (`unconfirmed`, and `unreadable` before a commit was read) |
| `detail` | The failure class for `malformed`, `unconfirmed` and `unreadable`, empty otherwise. Git error text only: never `.cenci/config.json` content, and never a network call's stderr, which can echo a remote URL |

| `status` | When |
|---|---|
| `ok` | The key is a well-formed array of strings (an empty array is `ok` with no exemptions) |
| `absent` | The confirmed tip has no `.cenci/config.json`, or no `security.sensitivePathExemptions` key. Key lookup is exact, so a wrong-case key such as `SensitivePathExemptions` is `absent` |
| `malformed` | The file is not a JSON object, `security` is not an object, or the key is not an array of strings (an explicit `null` and one non-string element included) |
| `unconfirmed` | The remote tip could not be confirmed: `git ls-remote` failed or timed out, the default branch is not advertised, the output was malformed, or the commit is still missing after one fetch |
| `unreadable` | Not a git repository, no usable `origin`, a failed or invalid default-branch metadata read, or a failed `git ls-tree`/`git show` |

Only `ok` carries exemptions. Every other status means **no exemption applies**
and the full built-in sensitive-path set stays in force — the read fails
closed. Exit status: `0` whenever the JSON was written (a failed read is a
`status`, not a CLI failure), `1` when the JSON could not be written, `2` on a
usage error.

### Generated paths (`cenci planning generated-paths`)

Reports a repo's `sizing.generatedPaths` — the globs the flow planning phase,
the refine skill and the PR size line use to budget generated files (lockfiles,
snapshots, vendored output) separately from hand-written change — as committed
on the **remote-confirmed** default branch, so a repo's own branch can never
reclassify its own changes as generated:

```bash
cenci planning generated-paths [--dir <path>] --json
```

`--dir` defaults to the current directory and must be a repository root with an
`origin` remote naming `owner/name`. `--json` is required: without it the verb
exits 2 with a one-line hint, as it does for an unknown flag or an extra
argument.

The trust anchor is the one `cenci planning sensitive-exemptions` uses (both
read through the same code): the default branch name is the repository metadata
`default_branch` (through `gh`); the verb runs `git ls-remote --exit-code origin
refs/heads/<default>` and reads `.cenci/config.json` only with `git show
<oid>:.cenci/config.json` at the tip that call reported. A working-tree edit, a
local unpushed commit and a stale or moved tracking ref therefore never count.
When the confirmed commit is missing locally the verb runs one bounded `git
fetch --no-tags origin refs/heads/<default>` (repo hooks disabled) and checks
again. Every git call is bounded by a timeout and runs with
`--no-replace-objects`.

The key is a top-level `sizing` object holding a `generatedPaths` array of glob
strings. Lookup is exact: a wrong-case key such as `GeneratedPaths` reads as
`absent`.

The output is one JSON object:

```json
{"status":"ok","globs":["go.sum","docs/api/"],"ignored":0,"ref":"<commit id>","detail":""}
```

| Field | Meaning |
|---|---|
| `status` | `ok`, `absent`, `malformed`, `unconfirmed` or `unreadable` (below) |
| `globs` | The validated globs, always an array (`[]` for every status but `ok`, and for an empty list) |
| `ignored` | How many entries were dropped for being empty or made only of `*` (they would match every path); `0` unless `status` is `ok` |
| `ref` | The confirmed default-branch commit the key was read at; empty when no commit was confirmed and readable (`unconfirmed`, and `unreadable` before a commit was read) |
| `detail` | The failure class for `malformed`, `unconfirmed` and `unreadable`, empty otherwise. Git error text only: never `.cenci/config.json` content, and never a network call's stderr, which can echo a remote URL |

| `status` | When |
|---|---|
| `ok` | The key is a well-formed array of strings (an empty array is `ok` with no globs) |
| `absent` | The confirmed tip has no `.cenci/config.json`, no `sizing` object, or no `sizing.generatedPaths` key |
| `malformed` | The file is not a JSON object, `sizing` is not an object, or the key is not an array of strings (an explicit `null` and one non-string element included); no partial list is returned |
| `unconfirmed` | The remote tip could not be confirmed: `git ls-remote` failed or timed out, the default branch is not advertised, the output was malformed, or the commit is still missing after one fetch |
| `unreadable` | Not a git repository, no usable `origin`, a failed or invalid default-branch metadata read, or a failed `git ls-tree`/`git show` |

Only `ok` carries globs. Every other status means **no path is generated**:
every changed path counts as hand-written, which is today's stricter sizing, so
the read fails closed. Exit status: `0` whenever the JSON was written (a failed
read is a `status`, not a CLI failure), `1` when the JSON could not be written,
`2` on a usage error (a missing `--json`, an unknown flag or an extra
argument). The glob semantics (`automerge.protectedPaths` rules) and how the
globs change sizing are documented with the flow plugin, not here.

### Plan eligibility preview (`cenci planning eligibility`)

Reports the verdict [`cenci pipeline plan <id> --authorization <kind>`](#plan-authorization)
would compute for one saved plan, before anything is recorded, so the flow planning
phase can write its front matter first. It writes no state or plan file and takes no
ticket lock. The later `plan --authorization` call still owns the verdict.

```bash
cenci planning eligibility <id> --authorization lean|trivial|lean-resumed|lean-decided --plan-file .plans/<name> --json [--repo <path>] [--state-dir <dir>]
```

The id comes first and `--json` is required. `--plan-file` is a path relative to the
repository root: `.plans/<id>-<slug>.md`, or the resume candidate
`.plans/.<id>-<slug>.candidate.md`, for that same id. It must be a regular file of at
most 1 MiB directly inside a plain (not symlinked) `.plans` directory. An absolute
path, any `..`, a nested path and a symlink are refused.

The kinds, the checks per kind, the attended order and the confirmed-tip policy are
those of [the computed verdict](#plan-authorization), judged from the ticket's
persisted stage (nothing recorded reads as `new`). Two inputs differ: front matter is
ignored, `status` included, and no escalation state applies.

The output is one JSON object:

```json
{"decision":"held","reasons":[{"code":"sensitive-path","matches":[{"pattern":"*auth*","location":"src/auth/login.go"}]},{"code":"size"}],"summary":"sensitive-path (src/auth/login.go [*auth*]); size"}
```

| Field | Meaning |
|---|---|
| `decision` | The requested kind when eligible, else `held` |
| `reasons` | Always an array, `[]` when eligible. Each entry has a `code`, in the stored hold-reason order, and optionally `matches` (`pattern`, `location`) and `omitted` |
| `summary` | The reasons as one line, the text `cenci dispatch approve` prints; empty when eligible |

Exit status: `0` whenever the verdict was written, `held` included (a failed policy or
`planning.attended` read holds or counts as not attended, and is named on stderr). `1`
on a path or read failure, an unreadable state file included, and `2` on a usage error,
both with nothing on stdout. A binary without this command also exits `2`. A caller
must treat anything but exit `0` with a decodable object and a known `decision` as a
hold.

### Machine-local filters

An optional `filters` object on a `dispatch.repos[]` entry narrows which tickets
*this machine* picks up, so two machines on the same GitHub account and repository can
serve different queues. It lives only in the user config this machine's dispatcher loads
(`--config`, else `$XDG_CONFIG_HOME/cenci/config.json`) and is edited by hand — a
`dispatch.repos[].filters` block in a repo's committed `.cenci/config.json` is never
read, in pickup or in `cenci dispatch status`. A match only makes a ticket a
*candidate*: ownership, `Blocked`, dependencies, planning authorization, sibling
serialization, capacity, quota and budgets all still apply.

```json
{
  "dispatch": {
    "repos": [
      {
        "repo": "owner/name",
        "dir": "/path/to/repo",
        "session": "a-work",
        "filters": {
          "milestones": [3, 7],
          "labelsAll": ["area:watch"],
          "labelsAny": ["bug", "enhancement"],
          "labelsNone": ["manual-only"]
        }
      }
    ]
  }
}
```

| Field | Meaning |
|-------|---------|
| `milestones` | The ticket's milestone number is any listed number (OR). A nonempty list excludes tickets with no milestone. Numbers are repo-local milestone numbers, not titles or global IDs, so renaming a milestone changes nothing; a number no ticket carries matches nothing. |
| `labelsAll` | The ticket carries every listed label. |
| `labelsAny` | The ticket carries at least one listed label (OR). |
| `labelsNone` | The ticket carries none of these labels. An exclusion wins over an inclusion: a label in both `labelsAll` and `labelsNone` loads, and no ticket can satisfy it. |

Dimensions combine with AND. An omitted `filters`, `{}`, omitted lists and empty lists
impose no restriction, so existing configs behave as before. Labels are literal full
names compared case-insensitively after trimming surrounding whitespace (`"  Area:Watch "`
matches `area:watch`; `area` does not match `area:watch`); duplicates collapse. There is
no selector for unmilestoned tickets — omit the milestone constraint to allow them.

**Strict validation.** `LoadConfig` rejects, with the config path, repo and full field
path (e.g. `dispatch.repos[0] (owner/name).filters.milestones[1]`): `filters` or any list
set to `null` or the wrong JSON type, an unknown key inside `filters` (a typo such as
`milestone` is an error, never an unrestricted repo), a milestone that is not a positive
integer (`0`, negatives, fractions including `3.0`, strings, `null`), and a label that is
blank, whitespace-only or not a string. Validation covers the whole file: **one bad
filter on any repo stops every repo for that pass** (the one-off `cenci dispatch`,
`status` and `--reconcile` exit `1`; the loops skip the pass), and unrestricted defaults
are never substituted.

**Two machines, one queue each.** Machine A's config selects milestone 3 and machine B's
selects milestone 7; each ignores the other's tickets, yet both still see them as
blockers, active siblings and stranded `Working` tickets.

```json
{ "dispatch": { "repos": [ { "repo": "owner/name", "dir": "/a/repo", "session": "work",
    "filters": { "milestones": [3] } } ] } }
```

```json
{ "dispatch": { "repos": [ { "repo": "owner/name", "dir": "/b/repo", "session": "work",
    "filters": { "milestones": [7] } } ] } }
```

List a repo's milestone numbers (open and closed) with:

```bash
gh api --paginate 'repos/<owner>/<repo>/milestones?state=all' --jq '.[] | {number, title, state}'
```

**Skip reasons.** An excluded ticket gets one logged skip whose reason starts with
`filter:` and names the first failing dimension, checked in the order milestones,
`labelsAll`, `labelsAny`, `labelsNone`. Only configured label names are echoed (quoted,
one line, bounded):

| Reason | Meaning |
|--------|---------|
| `filter: milestone 7 not in [3]` | The ticket's milestone is not listed |
| `filter: no milestone assigned (milestones [3])` | The ticket has no milestone and `milestones` is set |
| `filter: milestone metadata unavailable` | `milestones` is set but the milestone could not be read (missing or malformed in the `gh` payload); never counted as a match |
| `filter: required label "area:watch" missing` | A `labelsAll` label is absent |
| `filter: no labelsAny match among ["bug" "enhancement"]` | None of the `labelsAny` labels is present |
| `filter: excluded label "manual-only" present` | A `labelsNone` label is present |

The gate runs right after the plan-inventory gate ([rule 1.75](#pickup-rules-and-gates)),
so a repo that failed local-main sync or plan inventory keeps that earlier reason, and a
filtered ticket is skipped on every pickup path (Planned, Refined planning, autonomous
re-plan, answered `Input Needed`). `--dry-run` prints exactly the decisions a real pass
records. Excluded tickets claim no `Working` label, post no attempt comment, open no
window and use no concurrency or quota.

**Default holds (#1783).** Every enrolled repo, with or without a `filters` block, also
holds work that is a human's, another machine's or a finished parent's. No config key
turns this on or off:

- A ticket carrying `Manual`, `Host`, `Followup` or `epic` (any letter case) is skipped on
  every unattended pickup path (Refined planning, stale re-plan, `Planned` dispatch and an
  answered `Input Needed` resume) with `default hold: label "<Label>"`. The reason names
  the first held label in the order `Manual`, `Host`, `Followup`, `epic`, in that default
  spelling, never the issue's own.
- A parent whose native sub-issues are all closed is skipped with
  `default hold: parent with only closed sub-issues`. A parent with an open sub-issue keeps
  `parent with open sub-issues`. Neither parent hold can be released.
- **Releasing a label.** A positive `labelsAll` or `labelsAny` entry naming a held label
  (case-insensitive) releases that label for this repo and the ticket continues to the
  remaining gates; the other three labels stay held. A `labelsNone` entry never releases
  one.
- **Removing the label** clears the hold on the next pass; who removed it is not checked.
- The hold is evaluated right after the machine-local filter ([rule 1.8](#pickup-rules-and-gates)),
  so a ticket a `filter:` reason already excludes keeps that reason. A held ticket claims
  no `Working` label, takes no capacity, quota or window and gets no comment, and a held
  `Input Needed` ticket keeps its label. A held ticket is not a planning trust
  candidate, so it never takes a trust probe.
- Attended `cenci run implement` and `/cenci:implement` runs, babysit and the reconciler
  are not affected, and a `Working` ticket that gains one of these labels keeps running.
- **Seeing it.** `cenci dispatch --dry-run --once` prints each hold as
  `<owner/repo>#<n> skip: default hold: …`, and `cenci dispatch status` prints a
  `Default holds:` line and `filters.defaultHolds` (see
  [Enrollment](#enrollment-cenci-dispatch-enrollunenrollstatus)).
- **Older binaries.** A binary whose dry run prints no `default hold:` reason has no
  built-in hold. Get the same effect with `"filters": { "labelsNone": ["Manual", "Host", "Followup", "epic"] }`
  and keep any stricter limits.

**What filters do not touch.**

- Filters decide launch eligibility only. Collection stays unfiltered, so an excluded
  open dependency still blocks an included ticket, an excluded active sibling still
  serializes an included child, and the reconciler still recovers an excluded stranded
  `Working` ticket (which then stays filtered out of pickup, retry state intact).
- Manual `cenci run implement` / `/cenci:implement` and babysit's PR supervision and
  repair ignore filters.
- Tightening filters never cancels a running session, edits its ticket, resets retry
  counters or stops babysit.
- **Collection window.** Dispatch still reads at most 200 open issues per repo in one
  `gh issue list` call (`--limit 200`). Filtering runs over those; a matching ticket
  outside that window is not found. This is not a full backlog scan.

**Editing and persistence.** Both loops re-read the config every pass (the daemon-embedded
loop at least every 60 seconds), so a valid edit takes effect on the next pass without a
restart. An invalid edit skips that pass — nothing is dispatched, `dispatch: loading config: …`
is logged, and `cenci dispatch --interval` keeps looping instead of exiting — and the
corrected file dispatches on the following pass. `cenci dispatch enroll`/`unenroll`,
`dispatch loop`, `dispatch plan-refined` and `cenci automerge on|off` preserve every
`filters` object, but like every config write they rewrite the whole file re-indented,
and `&`, `<` and `>` inside a label come back escaped as `\u0026`, `\u003c`, `\u003e`
(the same label to JSON readers). `cenci dispatch status` shows the current repo's
effective filters and the config path in use (see [Enrollment](#enrollment-cenci-dispatch-enrollunenrollstatus)).

### Pickup rules and gates

A ticket is dispatched only when **all** of these hold, evaluated in order (the first
failing gate is the logged skip reason):

1. **local default-branch sync** — the ticket's repo's local checkout of its default branch
   (the remote-metadata `default_branch`, usually `main`) synced cleanly with
   `refs/remotes/origin/<default>` this pass (see [Local main sync](#local-main-sync) below);
1.5. **plan inventory** — the repo's whole `.plans` directory was proven completely
   readable this pass (see [Plan inventory](#plan-inventory) below); an unreadable or
   partially-read directory holds **every** ticket in the repo, ordinary/resume/
   planning pickup alike, since a partial enumeration can never prove no second file
   claims any given ticket;
1.75. **machine-local filters** — the ticket passes its repo's `filters` from this
   machine's user config (see [Machine-local filters](#machine-local-filters)); a
   failing ticket is skipped with a `filter:` reason on every pickup path, before the
   `Planned`/`Refined`/`Input Needed` checks below. No filters means no restriction;
1.8. **default hold** (#1783) — the ticket carries none of `Manual`, `Host`, `Followup`
   or `epic` (any letter case), else `default hold: label "<Label>"` naming the first one
   in that order, on every pickup path. A positive `labelsAll`/`labelsAny` entry naming a
   label releases it; `labelsNone` does not. It runs right after gate 1.75, so an
   existing `filter:` reason wins, and before every later gate (see [Machine-local
   filters](#machine-local-filters));
2. carries `Planned`, **or** carries `Refined` (and not yet `Planned`) in a
   lean-planning repo with `dispatch.planRefined: true` — a *planning pickup* (see
   [Planning pickup and autonomous re-plan](#planning-pickup-and-autonomous-re-plan)
   below; a planning pickup or re-plan is held unless the ticket author and every
   commenter currently hold `write`/`admin`, #847) — **or** carries `Input Needed`
   with a human answer newer than the escalation anchor (see [Escalation
   auto-resume](#escalation-auto-resume) below);
   not `Blocked`, has a provably-complete open-PR inventory with no open linked PR
   (see [Open-PR inventory completeness](#open-pr-inventory-completeness) below),
   and its persisted pipeline stage is not `finalized`;
3. a matching plan for the ticket exists with `status: planned` (or, on the resume
   path, `status: awaiting-input`) — **skipped for a planning pickup**, which by
   definition has no plan file matched yet;
3.5. **parent gate** (#1616, #1783) — the ticket has no open native GitHub sub-issue,
   else `parent with open sub-issues` on every pickup path (planning pickup, re-plan,
   `Planned` launch, `Input Needed` resume), and is not a parent whose sub-issues are all
   closed, else `default hold: parent with only closed sub-issues` (a finished parent
   that ships no PR of its own; no filter releases it); a ticket with no sub-issues is
   unaffected. It runs after gates 2–3, so a non-candidate parent keeps
   its usual reason, and before the resume answer probe, the re-plan trust gate and every
   slot gate, so a parent never takes a trust probe or a concurrency slot. The count
   rides the collector's single `gh issue list` call (the `subIssuesSummary` field, gh
   >= 2.94.0 like `blockedBy`), so it costs no per-ticket call. Fail-closed: a summary
   `gh` returns but the collector cannot read (null, wrong type, inconsistent counts)
   holds that ticket with `sub-issue state unreadable`; an old `gh` that does not know
   the field fails the repo's collection with the same upgrade error as `blockedBy`;
4. the plan is fresh — default-branch commits since its `planCommitSha` are within
   `planStalenessTolerance` (else, with `dispatch.planRefined: false`, terminal
   `plan stale, re-plan`; with it `true`, an autonomous *re-plan* dispatch instead
   — see [Planning pickup and autonomous
   re-plan](#planning-pickup-and-autonomous-re-plan) below; every re-plan also needs a
   [plan authorization](#plan-authorization) that releases the current plan, else `plan
   stale, re-plan blocked: <reason>`); when the plan's front
   matter lists `stalenessPaths`, only commits touching those paths are counted
   (see [Path-aware staleness](#path-aware-staleness) below). **Deliberately
   skipped on the resume and planning-pickup paths** — a draft that waited on a
   human is almost always commits-behind, and applying this gate there would mean
   it could never re-resume; a planning pickup has no plan file to measure
   staleness against in the first place;
5. **ticket dependency gate** — every issue the ticket is blocked by is closed
   (else `waiting on dependency #N`, or `dependency #N unresolved` when
   that issue's state couldn't be determined; see
   [Ticket dependency gate](#ticket-dependency-gate) below);
6. **siblings serialize** — if the plan is a child (`isChild: true`), it waits while
   any sibling (same `parentId`) is active (`Working`, an open PR, or a running
   window) or was already dispatched this pass, so at most one child per parent runs
   at a time;
7. **OOM backoff** — a ticket the reconciler just recovered as an out-of-memory kill
   (see [Failure reconciliation](#failure-reconciliation)) waits `dispatch.oomBackoff`
   (default `10m`; `0` disables) before it is picked up again, else `oom backoff (<N>m
   left)` (whole minutes, rounded up, minimum 1). It runs ahead of `daemon unreachable`
   and every fleet-wide gate below, so `--dry-run` shows it first, and it applies to
   every pickup type that reaches it. Dispatch reads the retry time the reconciler
   persisted in `reconcile.json`, so the backoff exists only when dispatch and
   reconcile share a host and state path (the combined loop does; a split cron setup
   on different hosts gets none). It fails open: an unreadable state file logs one
   `dispatch:` line and no ticket is skipped for backoff that pass. A ticket
   recovered the ordinary way is never gated;
8. the daemon is reachable (else `daemon unreachable` — never dispatch on unknown
   state);
9. fewer than `needInputThreshold` windows are awaiting input;
10. **memory headroom** — the ticket's repo has at least `dispatch.memoryHeadroom`
   percent (integer 0–100, default `25`; `0` disables the gate) of its container
   memory limit free, else `memory headroom below <N>% (<owner/name> container at
   <U>%)`. The gate reads `memory.current`/`memory.max` once per pass for every
   running `<agent>-cenci-<slug>` container of the repo and judges the most-loaded
   *limited* one. An unlimited container (`memory.max` of `max`) never causes a skip
   and logs one `dispatch:` line per pass; a repo with no running container passes
   without any exec. The probe is fail-closed: a failed, timed-out, over-long or
   malformed read skips that repo's candidates with `memory probe failed` (cgroup
   v2 only — a cgroup v1 host fails this way), and a runtime `ps` failure fails
   every repo with candidates; a `container session probe failed` skip takes
   precedence over it. This gate does not stop two pickups in one pass: the reading
   does not change until the new session allocates memory, and bounding that is
   `concurrencyCap`'s job;
10.5. **session eligibility** — the ticket's repo has a configured `repos[].session`
   that exists in tmux this pass (ticket #1464), else `session unconfigured` (empty or
   whitespace-only `session`), `session absent` (`tmux has-session` reports it
   missing) or `session probe failed` (the probe itself errored). The verdict is
   resolved once per pass, before any decision, for every repo holding a `Planned`,
   `Input Needed` or `Refined` ticket. The daemon also checks repos with a nonterminal
   `Working` ticket assigned solely to the current GitHub user so it can recover work
   when nothing is queued for pickup. Repos sharing a session on the same server
   share one probe. Each ineligible repo logs one
   `dispatch:` line naming its remedy: an absent session names the probed tmux server and
   a per-mode recovery (a configured-mode repo: `cd <dir> && cenci up`, which creates the
   repo's session; a legacy-mode repo: start the session on that server, or re-point it
   with `cenci dispatch enroll --session <name>`), and an unreachable one names the
   probed server and `cenci up`, which starts the cenci server. A `session absent` skip
   also carries absence notes and, after `dispatch.sessionMissingPasses` absent passes,
   the daemon loop raises a `stalled:` notice (see `dispatch.sessionMissingPasses` in the
   dispatch configuration table and "Stalled repos" under the loop toggle).
   It applies to every pickup type, and because it
   sits ahead of the cap a misconfigured repo's ticket never takes a slot a healthy
   repo could use. The probe and the spawn both use the trimmed configured name;
   the ambient/current tmux session is never consulted. The probe runs on the one tmux
   socket `cenci run` will spawn on (ticket #1431: the first field of `$TMUX`, else the
   `cenci` socket), resolved once per real pass, so the gate and the spawn cannot name
   different servers (a headless `cenci dispatch` therefore reads a session that lives
   only on the default server as `session absent`); a socket that cannot be resolved
   makes every probed repo `session probe failed`. A dry run probes nothing: it
   still reports `session unconfigured` from config, and notes a dispatch into a
   configured session `session not probed (dry-run)`;
10.75. **plan authorization** — an ordinary `Planned` dispatch (never a resume or
   planning pickup; an autonomous re-plan passes the same check at gate 4) needs a
   plan-authorization record that releases these exact plan bytes, else `awaiting human plan review (<reason>)`, `plan changed since approval`,
   `plan authorization unrecorded (legacy plan; run cenci dispatch approve)` or
   `plan authorization unreadable` (see [Plan authorization](#plan-authorization)
   below). It runs regardless of `dispatch.pipelineStageGate` and, sitting ahead of
   the cap, a held ticket never takes a slot either;
11. **concurrency cap** — first, when the ticket's repo sets a
   [`repos[].concurrencyCap`](#configuration), this pass's dispatches into that repo are
   below its effective cap (the lower of that value and `concurrencyCap`; `0` admits
   nothing for the repo), else `repo concurrency cap reached`; then
   `running + orphaned container sessions + dispatched-this-pass` is below
   `concurrencyCap`. This gate is a pre-filter: gate 15 holds the authoritative,
   cross-process count. Orphaned container sessions are the distinct (tmux socket,
   launch ID) pairs — (tmux socket, pane) for processes that carry no launch
   ID — that `cenci sandbox reap-orphans` would classify as dead reap targets,
   across every sandbox container on every available runtime;
   counting them is read-only and never signals a process. When orphans
   contribute, the skip reason reads `concurrency cap reached (N orphaned
   container sessions)`. The scan runs at most once per pass, and only when the
   pass collected a ticket. If the scan fails (runtime `ps`/`exec` error, tmux
   query error, or timeout) every candidate is skipped with `container session
   probe failed` (fail-closed); with no docker or podman on PATH the count is 0
   and dispatch proceeds;
12. when [`dailyQuota`](#configuration) is set, the units already taken on the
    current local day plus this pass's dispatches are below it, else `daily quota
    reached`. This gate is a pre-check that reads the count without a lock; gate 15
    takes the unit. The quota is off by default, so without it this gate never fires
    and the count is never read. When it is set, a count that cannot be read with
    certainty (an unreadable, corrupt, unknown-schema, symlinked or untrusted
    `ledger.json`, or `daily-quota.json` before the quota import) admits no
    dispatch: every candidate is skipped with `daily quota state unreadable:
    <reason>`, and the pass logs `dispatch: daily quota state unreadable: <reason>`
    once;
13. the current local time is outside `quietHours`;
14. the resolved agent still has estimated token budget (see [Usage
    budgets](#usage-budgets) — when `agentLimits` is set this is computed from local
    token usage estimates, otherwise from the static `agentBudgetFloors`); when no
    agent does, the skip reason is `estimated token budget exhausted`;
15. **admission** — in a real pass, each dispatching decision is first re-read (see
    [Pre-launch re-read](#shared-worker-limit-and-the-admission-ledger) below), then the
    launch reserves a slot in the shared admission ledger (see
    [Shared worker limit](#shared-worker-limit-and-the-admission-ledger) below) just
    before it spawns (with a quota set, the same write takes its daily-quota unit),
    else one of `worker already reserved`, `branch writer active`,
    `repo concurrency cap reached`, `concurrency cap reached`, `daily quota reached`,
    or a fail-closed
    `capacity ledger unreadable: <path>: <reason>`, `capacity limits unreadable:
    <reason>` or `capacity observation unavailable: <what>`. Only a ticket every gate
    above let through is ever admitted, so its single `<owner/repo>#<n> skip: <reason>`
    line is unchanged.

Gate 9's `needInputThreshold` reads only `StatusSummary.NeedInput` — a live
session waiting mid-turn for a permission prompt or similar, or a verified owned
Herdr run waiting for input (#1907), which takes no worker slot. An owned run
waits for input when its program or a helper reports `blocked`, or its linked,
current hook session needs input. While Watch's Core view is stale the run has no
row and stops counting, so the pause lifts; only `herdr.stale` signals that (see
[degraded cases](docs/herdr-observation.md#degraded-cases-and-recovery)). The gate
deliberately never reads `StatusSummary.Escalated` (ticket #826: a ticket the unattended
planner escalated, `Input Needed`). The two are different concepts and must
never be conflated: a single planner escalation must never freeze dispatch
for the whole fleet the way `needInputThreshold` windows-awaiting-input can.

**A waiting pane session pauses pickups and keeps its slot (#1630).** A dispatched
session for a [`repos[].stopQuestions: "pane"`](#configuration) repo that is waiting on an
`AskUserQuestion` prompt in its pane is a live `need-input` window, so it counts toward
`StatusSummary.NeedInput`. At the default `needInputThreshold` of `1` that makes every
pickup, in every repo, skip with `need-input pause` until the question is answered. The
session also keeps its capacity-ledger slot, because its window is alive: it counts toward
`concurrencyCap` and a pickup that would exceed the cap skips with `concurrency cap
reached`. Nothing times the question out. The ways out are to answer it in the pane, to
run `cenci close <ticket>` (which closes the window and frees the slot; once the grace
period passes the reconciler restores `Input Needed` for the unanswered draft, see
[Failure reconciliation](#failure-reconciliation)), or to raise
`dispatch.needInputThreshold` above the number of waiting sessions you want to tolerate.

#### Shared worker limit and the admission ledger

`dispatch.concurrencyCap` (default `3`) is one limit on the workers of the whole host. It
covers planning, implementation, resume and re-plan launches **and** every automated
`cenci babysit` repair (`ci-repair`, `merge-repair`, `babysit-review`). It is enforced
across processes: a one-shot `cenci dispatch --once`, the daemon's interval pass and every
babysit supervisor reserve their slot in one admission ledger,
`$XDG_STATE_HOME/cenci/capacity/ledger.json`, under the capacity store's whole-store lock, so
two of them racing for the last slot start exactly one worker and the other logs
`concurrency cap reached` (babysit records a capacity wait). `babysit-attention` prompts are
not charged, and nested LLM subagents inside a worker are governed by their own bounded
fan-out, not by this cap.

- **Counting.** A slot is a ledger entry, plus a running daemon session no entry accounts
  for (a manual worker), plus an orphaned container session. A worker the ledger holds that
  also shows up as a running session counts once. Babysit supervisor processes and sessions
  in a non-running status count zero. Per-repo usage is that repo's ledger entries.
- **Caps.** Each admission re-reads `dispatch.concurrencyCap` and
  `dispatch.repos[].concurrencyCap` from the config file, so an edit applies to the next
  admission. A repo cap above the machine cap is clamped to it. Machine cap `0` pauses
  dispatch and babysit repairs. Lowering a cap never kills a worker: nothing is admitted
  until used slots drop below the new cap. Babysit always reads the default fleet config
  (`$XDG_CONFIG_HOME/cenci/config.json`), and a supervisor the daemon armed cannot learn a
  dispatch process's `--config` flag, so a dispatch process whose config path is not the
  default admits under the **stricter of both files**: the lower machine cap, the larger
  repair reserve, and per repo the lower cap, where a cap present in only one file applies as it stands (a pause, `0`, in
  either file wins). An alternate file can therefore never raise dispatch above what babysit
  enforces. The default file is read at every admission too: an absent one is the default
  machine cap (3), and an unreadable or invalid one refuses every admission with `capacity
  limits unreadable: <reason>`, the reason babysit records for the same file. A `--config`
  that names the default path reads that one file once. Documented residual: a repo cap set
  only in the alternate file binds that dispatch process's launches but not babysit's
  repairs, because babysit reads only the default path.
  `dispatch.repairReserve` (default `0`, below the machine cap) keeps that many machine
  slots free for babysit repairs: after the machine-cap check, a dispatch launch is refused
  with `capacity reserved for repairs` unless used slots + 1 + live waits stay within
  `concurrencyCap - repairReserve`, while a repair keeps needing one free slot under the
  plain cap. Running repairs count in usage, a full machine keeps `concurrency cap
  reached`, a repo cap still refuses first with its own reason, and raising the reserve
  never kills a running worker. An invalid value fails the limits read, so dispatch and
  babysit repairs admit nothing until it is fixed; under `--config <alt>` the stricter
  rule takes the larger reserve.
- **Priority.** A babysit repair that finds the host full records a wait, which holds no
  slot and expires after 3 of its poll intervals unless refreshed. Dispatch admits only when
  free slots exceed the live waits; a repair needs one free slot. A wait records its owner,
  the process that wrote or last refreshed it (`ownerPid`, `ownerStart`), so a supervisor
  killed without cleaning up does not keep one slot free until the wait expires: a wait
  whose owner process is dead, or whose pid now has a different start time (a reused pid),
  is dropped by the next `Admit`, `Reconcile` or `Wait`. Where the start time cannot be
  read, a wait is dropped only when its owner pid is not alive. A wait written by schema 1
  has no owner and expires by time alone.
- **Herdr Core entries.** A worker on Herdr Core has no tmux window: its entry carries
  `"socket": "herdr-core"`, the launch ID of its run and `coreEndpoint`, the socket path of
  the Core its terminal is on (empty when that was not known), and `cenci run --reservation`
  launches under it. A launch on another Core than the entry names, or one that cannot
  resolve its own endpoint while the entry names one, is refused before anything is spawned.
  The entry is freed by the run record and Core, never by a tmux inventory: kept
  while the run is active, starting or unknown, and freed once after a proven exit, or when
  there is no record and Core says no terminal has its name. An unreadable run store or a
  silent Core keeps it, and a restarted supervisor never adopts it. A `cenci run` that ended
  without an exit code (killed or timed out) keeps the slot: a confirmed entry with no
  confirmed run record is kept for a 2-minute grace from its confirmation, whatever Core
  answers; so is a launch-marked reservation whose launcher has died, from its last
  change. The grace is a heuristic: an orphaned `herdr-core` child slower than that can
  still create a terminal that is not counted. One entry absorbs at most one
  joined daemon session, so the agent's own session is not counted twice. The
  finished-worker release below never frees a Core entry; the handoff below does. Reading the
  run evidence takes no lock. A run is read through the Core its record stores; an entry with
  no record is read through the Core its `coreEndpoint` names, and only one that names none
  is asked of the reader's own Core. The exception: a confirmed record of another launch in
  the same repository with the same terminal name and an empty `socket` frees the slot
  without a probe. Either probe (`herdr-core get`) can start Core, another than the reader's
  included, from `cenci dispatch status` too.
- **Finished Herdr Core workers (#2053).** Inert until dispatch launches on Core (#1681): no
  production path creates a dispatch Core entry yet. Once a worker's run is verified `done`
  and its ticket carries `In Review`, `Input Needed` or `Planned` without `Working` (or the run
  reads `workflow complete`), its slot is freed once, and its terminal stays open. When the
  next launch of that ticket passes every other gate, dispatch re-reads the issue (open,
  yours alone, `Input Needed` for a resume or `Planned` otherwise, no `Working` or default
  hold) and the run (`done`), stops the terminal and launches only once the old run is proven
  gone. A pass that tried to stop a terminal, successfully or not, re-reads every ticket it
  still holds after its last admission and before it launches any of them (see
  **Pre-launch re-read** below). **It kills an idle finished terminal even if
  you are attached to it and have typed text without sending it; that text is lost.**
  A terminal that resumed (Core no longer reports it done or idle) is not killed.
  Otherwise nothing is launched, labels stay, the slot and quota unit are returned and the
  ticket is skipped with one of these reasons:

  ```
  capacity held: the earlier worker's terminal is not proven finished; see the logged cause and check `cenci runs ls`: if it still lists the run as active and its terminal is not working, `cenci runs stop <handle>`
  capacity held: the earlier worker resumed and is working, or does not report done; held until that run finishes; see `cenci runs ls`, and only to end it on purpose, `cenci runs stop <handle>`
  capacity held: the earlier worker's terminal was stopped but is not proven gone; check `cenci runs ls`: if it still lists the run as active, `cenci runs stop <handle>`, otherwise `cenci sandbox reap-orphans`
  ```

  Dispatch closes no other terminal: not a run you started, not a babysit worker. See
  [`docs/dispatch-reconcile.md`](docs/dispatch-reconcile.md).
- **Branch writer.** Inside the same locked section, a dispatch launch is refused with
  `branch writer active` when a babysit repair holds the ticket's recorded pipeline branch,
  and a babysit repair is deferred with the same reason when a dispatch worker holds the
  PR's branch. A pickup with no recorded branch skips this check; ticket exclusivity
  (`worker already reserved`) still applies.
- **Pre-launch re-read (#1783).** `Decide` works from what the pass collected, which can be
  a minute old when a launch is next in line. In a real pass, after `Decide` and before
  capacity admission, any label edit and the spawn, dispatch re-reads each dispatching
  decision's issue (labels, assignees, state) and, for a decision with a plan, the plan
  file's fingerprint. Only decisions admission would consider are read (a session-eligible
  repo's dispatching decisions). A decision that no longer qualifies becomes one skip line
  and takes no slot, quota unit, label edit or window. It fails closed: an unreadable,
  truncated, timed-out or unrecognized read skips the ticket for this pass and the next
  pass reads it again. The checks run in this order and the first failing one names the
  skip:

  | Reason | Meaning |
  |--------|---------|
  | `pre-launch: issue re-read failed` | The re-read failed, timed out, was truncated or returned an unrecognized state |
  | `pre-launch: issue closed` | The issue is no longer open |
  | `pre-launch: default hold: label "<Label>"` | A held label (see [Machine-local filters](#machine-local-filters)) is now on the issue and the repo's positive filters do not release it |
  | `pre-launch: already Working` | The issue now carries `Working`: someone claimed it during the pass |
  | `pre-launch: assignees changed` | The assignees are no longer exactly the current user |
  | `pre-launch: plan re-read failed` | The plan file's fingerprint could not be proven |
  | `pre-launch: plan changed` | The plan file's fingerprint differs from the one `Decide` approved |

  A pass that tried to stop a terminal (**Finished Herdr Core workers** above) re-reads
  every ticket it still holds once more, after its last admission. A ticket that no longer
  qualifies then launches nothing, gets no label edit and returns its slot and quota unit.

  A dry run does no re-read and prints only what `Decide` decided. The read is never
  cached or shared with another read in the same pass.
- **Release.** A launch that failed before any window existed is released at once. A launch
  that succeeded, or exited `3` (window spawned, setup failed), holds its slot until a
  complete tmux inventory shows no such window (a dead launcher process is also required
  while the entry is still only reserved). A failed or malformed inventory keeps every
  reservation. Each dispatch reconcile pass and each babysit tick applies these rules.
  A worker that finished for now also gives its slot back, though its window stays open at
  its prompt (the finished-worker release, #1637). Every non-dry-run dispatch pass (before
  admission) and every non-dry-run reconcile pass releases a confirmed `implement`, `plan`,
  `replan` or `resume` entry when all four conditions hold: the entry last changed before
  the pass took the time just ahead of its daemon snapshot read; its ticket is among the
  pass's open tickets, carries `In Review` or `Input Needed` (`In Review` is named when both
  are present) and does not carry `Working`; at least one daemon session joins the entry
  (same socket, plus its window name or a pane inside its window); and every such session
  has status `done` (`running`, `idle`, `stopped` or `need-input` keeps it). A babysit repair
  entry (`ci-repair`, `merge-repair`, `babysit-review`), a `reserved` entry, a `Planned`-only
  ticket and anything that cannot be read (a missing ticket, an absent snapshot, an
  unreadable or incomplete tmux listing) keep their slot. The pass logs `dispatch: capacity:
  released the <kind> reservation of "<owner/repo>#<n>" (finished at In Review; window
  "<name>" stays open)` (`reconcile:` in the reconcile pass, and `finished at Input Needed`
  for that label). For a tmux entry nothing is closed or killed: a human who types into the released window
  turns its session `running`, and it counts as one unaccounted slot again. A crashed run
  is unchanged: a window whose every pane is dead is released by the rule above with its
  `(no worker window ...)` line, and a live pane whose ticket still carries `Working` keeps
  its slot. See `docs/dispatch-reconcile.md`.
- **Daily quota and launch mark.** With `dailyQuota` set, a dispatch launch reserves its
  ticket, slot and quota unit in one ledger write before anything is launched. That write
  decides: it can refuse with `daily quota reached` after the pre-check passed. Just before
  it asks tmux for the window, dispatch writes a launch mark on the reservation. If that
  write fails, tmux is not asked, the slot and unit are returned and the run failure ends in
  `writing the launch mark: <reason>`. A launch that failed before tmux was asked returns its
  unit too. From the mark on the unit is kept, even when window creation fails, so **a tmux
  error that repeats on every pass uses one unit per retry until the daily limit is
  reached**. A launcher that dies before the mark returns the unit when its entry is freed;
  one that dies after it does not. With the quota off no unit is taken and no mark written.
- **Fail closed.** An unreadable limits file, an unavailable daemon snapshot or orphan count,
  or an unreadable ledger admits nothing and says why. A ledger that fails to parse, has an
  unknown schema, is symlinked, is replaced by a writer on every read attempt (`a capacity
  file kept changing while it was read`) or cannot be locked within 5s is never reset
  automatically. When one entry or wait is malformed the error names its position (counted
  from 1) and the failing check, never a value (`a capacity file is corrupt: entry 3:
  launcher pid out of range`), so the entry to fix by hand is easy to find. A `ledger.json`
  that another user owns, or that is group- or world-writable, is untrusted and admits
  nothing too. Every ledger write syncs the capacity directory; a failed sync of it is
  reported as a failed write although the file was already replaced.
  Manual recovery: confirm no workers are live (`cenci dispatch status`, `tmux list-windows`
  on the dispatch session), then remove `ledger.json` from the capacity directory by hand.
  Removing it while workers are live forgets their reservations, so the cap can be exceeded
  until they exit (a worker the daemon sees as running still counts). Removing `ledger.json`
  after the quota import (below) also drops today's count, which restarts from the count
  `daily-quota.json` held at import, or from 0 if that file is from another day.
  A `Release` or `Confirm` write that failed with a transient error (a busy lock, a brief
  I/O failure) is retried
  once, then logged; if it still fails the entry stays `reserved` (conservative) and holds
  its slot until the next pass or tick of that process retries it (below). A `Confirm` whose
  entry is gone says the entry is missing from the ledger (removed or reset): the worker is
  live but counted only while the daemon sees it running.
  A `reserved` entry is freed by an inventory only when its launcher process is dead, and
  the launcher is the process that made it (the dispatch pass, or the babysit supervisor),
  so an inventory alone never frees it while that process runs. Each launcher therefore
  heals its own failed settles. Dispatch does it at the start of every non-dry-run pass (the
  daemon's combined loop, `cenci dispatch loop` and `cenci dispatch --once`), before the
  pass reads the quota count and before its first admission. It takes each `reserved`
  dispatch entry this process launched. One that holds a quota unit and no launch mark is
  released without looking at tmux, and its unit is returned (`dispatch: capacity: released
  the <kind> reservation left reserved by an earlier failed settle; no launch mark was
  written, so nothing was spawned and its quota unit is returned`). The others are judged
  from one tmux inventory: it confirms one whose worker window is running (`dispatch:
  capacity: confirmed the <kind> reservation left reserved by an earlier failed settle; its
  worker window is running`) and releases one a complete inventory, read after the entry last
  changed, shows has no worker window (`dispatch: capacity: released the <kind> reservation
  left reserved by an earlier failed settle; no worker window exists`; a tmux server that is
  not running is such an inventory). A marked entry released this way keeps its unit, and the
  line ends `; no worker window exists, and its launch stays counted against the daily
  quota`. An inventory that cannot say (a socket not read, an incomplete listing) leaves the
  entry for a later pass. The retry never settles a babysit repair's entry, another process's
  entry or a launch still in flight in this process. When another process left a reservation
  with a unit and no mark, the pass also applies the reconcile release rules once (a freed
  entry logs `reconcile: capacity: released the <kind> reservation of "<owner/repo>#<n>" (no
  worker window "<name>")`), so a launcher that died holding the last unit does not block
  every later pass, `cenci dispatch --once` included. A dry run writes nothing. A babysit
  supervisor settles its own stranded entry the same way on its next tick (a running worker
  window confirms it, a complete inventory with none releases it). Once the launcher process
  has exited (for the daemon, after a restart), the first complete inventory with no worker
  window frees an entry nobody retried; the same manual removal applies.
- **Schema 4 and upgrading (#2051, #2130).** `ledger.json` is schema 4. Each entry also holds
  the day of its daily-quota unit, a launch mark (a launch may have happened), a Herdr Core
  run handle and `coreEndpoint` (the Core a Core worker is on), and the file holds the quota
  (`imported`, `day`, `used`) and the handoff marks of released Core workers, which keep their
  entry's `coreEndpoint`. Schemas 1, 2 and 3 are still read as they are (a schema 1 wait
  expires by time alone) and a read never rewrites them; the next write stores schema 4, with
  an empty `coreEndpoint` on what it read, and a schema 1 or 2 quota marked as not imported.
  Any other schema is unreadable.
  **An older binary, or an older supervisor that is still running, admits nothing while the
  schema 4 file exists**, starting with the new binary's first write. After an upgrade,
  restart the daemon (`cenci daemon restart`), re-arm each babysit supervisor (`cenci babysit
  list` shows them; `cenci babysit stop <pr>`, then arm again) and restart any `cenci
  dispatch --interval` loop. The file needs no repair.
  A stale older process logs `capacity ledger unreadable: <path>: a capacity file has an
  unknown schema`, but `cenci dispatch status` run from the upgraded binary reads the new
  schema and looks healthy, so check the running processes.
- **Quota import and recovery.** Until the first dispatch launch with
  [`dailyQuota`](#configuration) set, the day's count is in `daily-quota.json` under the
  capacity directory, and the pre-check and `dispatch status` read it there. The first
  admission that asks for a unit imports today's count from that file (0 if it is absent or
  dated another day) into `ledger.json` in the write that admits it. From then on the count is
  in `ledger.json`: `daily-quota.json` stays in place, no longer read or updated, and the old
  counter refuses to read or record (`the daily quota now lives in the capacity ledger`). A
  dry run and `dispatch status` import nothing. A count that cannot be read blocks every
  dispatch (`daily quota state unreadable: <reason>`) and is never reset. To recover a
  `daily-quota.json` before the import, make it a regular file you own with no group or world
  write, or remove it, which restarts today's count at 0. An unreadable `ledger.json` blocks
  both before and after the import; recover it as under **Fail closed**. A dispatch pass of an
  older binary that is already running can still launch workers that are not counted.
- **Rollback.** To go back to an older version, let every worker finish and close its window,
  stop the daemon (`cenci daemon stop`), each babysit supervisor (`cenci babysit stop <pr>`)
  and any `cenci dispatch --interval` loop, remove `ledger.json` from the capacity directory,
  then install the older version. With the file left in place the older version admits
  nothing. Removing `ledger.json` after the import also drops today's count, which restarts
  from the count `daily-quota.json` held at import, or from 0 if that file is from another
  day, so launches counted only in the ledger are forgotten.
- **Status.** `cenci dispatch status` prints `capacity: <used>/<total> slots` and, for each
  repo with a `concurrencyCap`, `capacity <owner/repo>: <used>/<cap> slots` (the effective
  cap, the lower of the repo's and the machine's; under `--config <alt>` both come from the
  stricter-of-both limits above). With `dispatch.repairReserve` above `0` the first line
  reads `capacity: <used>/<total> slots, <K> reserved for repairs` (the suffix also follows
  `?/<total> slots` when the count is unknown, and `cenci autonomy status` adds it to its
  `capacity:` detail); at `0` it is unchanged. It reads without a lock and creates no
  ledger file; when the daemon snapshot, the orphan count, the limits or the ledger cannot
  be read, the count is `?` and the concrete reason follows in parentheses
  (`capacity: ?/3 slots (capacity observation unavailable: daemon snapshot)`). It always
  exits 0 and `--json` is unchanged. `cenci babysit status <pr>` carries an `activity` key
  (`monitoring`, `waiting-for-capacity`, `repairing` or `needs-input`; see
  [Automerge](#automerge-cenci-babysit)).

#### Plan authorization

A `Planned` ticket's plan launches unattended only if a plan-authorization record says
who released it, for which exact bytes (ticket #1464). The record is the `authorization`
field of `.cenci/pipeline/<id>.json`: `kind`, `planSha256` (SHA-256 of the plan file's
exact bytes), `recordedAt` and, for `human` only, `source` (`cli` or `attended-launch`).
A `held` record may also carry `reason` (ticket #1695): an array of 1 to 8 conditions,
each `{"code": ..., "matches": [{"pattern": ..., "location": ...}], "omitted": <n>}`.
`code` is one of `sensitive-path`, `destructive-signal`, `open-question`, `size`,
`attended`, `interactive`, `escalated` or `inconclusive`; `matches` appears only on the
two pattern codes (at most 20 stored, with `omitted` counting the rest, set only beside
exactly 20), and a stored pattern is a built-in sensitive-path literal, the literal
`security.sensitivePaths` (never a configured glob) or a destructive-signal pattern, each
at its scanned heading. `reason` is valid on `held` only and optional there: a `held`
record without it reads `reason unrecorded` (a hold written before #1695, or one saved
with no reason flags). A `reason`
on any other kind, an empty or `null` one, or one that fails the write-time rules
(unknown or repeated code, a pattern outside `A-Za-z0-9 _.*/-` up to 64 characters, a
location that is empty, over 256 bytes or holds a control character) makes the whole
record `unreadable`. The `planSha256` covers the plan bytes alone, never the reason.
No username or hostname is stored.

| Kind | Written by |
|------|------------|
| `held` | `cenci pipeline plan <id> --authorization held [--hold-reason <code> ...] [--hold-match <code>:<pattern>=<location> ...]`: Phase 1's `## New Plan` fallback (sensitive-path and destructive-signal backstops, unresolved Open Questions, size, an attended or interactive session, an escalation or an inconclusive check); front matter `approval: pending-human` (or `lean-decided` when it carries decisions) |
| `lean`, `lean-decided`, `trivial`, `lean-resumed` | `cenci pipeline plan <id> --authorization <kind>` on the Lean Approval Path, the Trivial Fast Path and Resume From Draft, only when the plan is eligible (below); otherwise the call records `held` |
| `human` | only `cenci dispatch approve <id>` (source `cli`) or an attended `cenci pipeline plan <id> --approve` (source `attended-launch`) |

**The computed verdict (ticket #1846).** A `plan --authorization` call for one of the four
autonomous kinds judges the exact plan bytes it hashes, under the ticket lock. Front matter never
promotes a plan, and the requested kind selects which checks run.

| Requested kind | What is checked |
|----------------|-----------------|
| `lean`, `lean-decided` | attended, `planning.autonomy`, escalation, sensitive paths, destructive signals, open questions and size (every `L` is held, a reasoned no-split verdict included) |
| `lean-resumed` | sensitive paths and destructive signals, only from `waiting_for_input` (from any other stage it holds `inconclusive`) |
| `trivial` | a well-formed size estimate and escalation only, not sensitive paths, destructive signals or autonomy; from `waiting_for_input` it holds `escalated` |

Every kind also requires a well-formed plan structure: any front matter is closed and has no `#`
line, no fence is left open, and `## Ticket Details`, `## Implementation Plan` and
`## Architectural Context` each appear exactly once. Otherwise the plan holds `inconclusive`.

The plan's `status` must be `planned` under every autonomous kind: `awaiting-input` holds
`escalated`, and a missing, empty or any other value holds `inconclusive`. The attended
input follows Phase 1's order, not the unattended test below: `CENCI_ATTENDED=1` is attended,
`0` is not, an unset variable asks `planning.attended` (a failed query prints one line and counts
as not attended) and any other value is not attended. `planning.autonomy` and
`security.sensitivePaths` come from the confirmed default-branch tip, so a tip that cannot be
confirmed or read holds `inconclusive` for lean and resumed plans: a transient network failure
needs a human release. That read runs under the ticket lock and each `git` or `gh` call in it
may take 60 s, so a slow remote can hold the lock for minutes while other commands on the
ticket give up after 7.5 s with a `lock contention` error.

An ineligible plan is recorded `held` with the computed `reason`. That is an outcome, not an
error: the call exits `0`, `decision` is `held`, `warnings` carries the full reason and
`next_actions` names [`cenci dispatch approve <id>`](#approving-a-held-plan-cenci-dispatch-approve).
Existing records for the same bytes are preserved: a `held` one is returned unchanged in either
mode, a `human` one is kept with a warning, and one of the requested kind is a no-op. The planning
skills preview this verdict with
[`cenci planning eligibility`](#plan-eligibility-preview-cenci-planning-eligibility) and
stop on `decision: held` (#1847): they neither call `--approve` nor start implementing, in
attended and unattended sessions alike. Because `security.sensitivePaths` is read from the
confirmed default-branch tip, an entry present only in the working tree or on an unmerged
branch holds nothing.

**The re-check at use (ticket #2056).** The table above is what runs when the record is
written. An unattended `plan --approve` that moves a ticket out of `waiting_for_plan_approval`
over a matching `lean`, `lean-decided`, `lean-resumed` or `trivial` record runs the
sensitive-path and destructive-signal checks again, on the current plan bytes, under policy
read afresh from the confirmed default-branch tip. `trivial` gets both checks too: only the
scanned headings its plan has are scanned, with no missing-heading match, while a repeated
heading or an open fence under one still holds. A failed check refuses the call (exit `1`,
the reason in `errors[]`) and, although the call is refused, saves a `held` record with the
computed reason. Only the record changes, not the stage. A malformed, unconfirmed or
unreadable policy, or a plan without exactly one `## Implementation Plan`, holds
`inconclusive`, so a transient network failure here needs a human release too. The policy read
runs under the ticket lock. `human` records, no-op approves and attended sessions are not
re-checked.

**Execute and worktree (ticket #2056).** An unattended `cenci pipeline execute <id>` or
`cenci pipeline worktree <id>` (`--slug` or `--attach`) refuses a `held` or unreadable record
and names `cenci dispatch approve <id>`. A ticket with no record still runs. Neither command
re-runs the two checks or the hash check, and an attended session is not gated. When the state
file itself cannot be read, `dispatch approve` cannot load it either: run
`cenci pipeline reset <id>` first.

What is not re-checked at use:

- the coordinated `plan` and `execute` calls with `--use-authorization`, so a coordinated
  launch can run a plan that tip policy would now hold;
- an eligible record written by a re-plan of a ticket already at or past `plan_approved`.

A `trivial` record never had the two checks when it was written, so in both of these cases
neither check runs on it in Go.

What dispatch does with it, for an ordinary `Planned` dispatch and for every autonomous
re-plan (whose skip reads `plan stale, re-plan blocked: <reason>`):

| Record | Decision |
|--------|----------|
| `held` | skip `awaiting human plan review (<reason>)`: the codes in stored order, at most three matches as `<location> [<pattern>]`, then `+<n> more`; `(reason unrecorded)` for a hold recorded without one. The `plan stale, re-plan blocked: ` line carries the same suffix |
| `held` with a reason that fails validation | skip `plan authorization unreadable`, the reason text never printed |
| none, below `plan_approved` | skip `plan authorization unrecorded (legacy plan; run cenci dispatch approve)` |
| none, at or past `plan_approved` | dispatch, noted `legacy approval (unrecorded provenance)` (an in-flight execution) |
| undecodable, unknown kind, malformed hash, or an unreadable state file | skip `plan authorization unreadable` |
| any other kind, below `plan_approved`, plan bytes changed | skip `plan changed since approval` |
| any other kind, matching bytes, or at or past `plan_approved` | dispatch (no hash re-check once execution has started) |

Every skip launches nothing and edits no label. Release a held plan with
[`cenci dispatch approve`](#approving-a-held-plan-cenci-dispatch-approve), or by
launching `/cenci:implement .plans/<file>` yourself. The same rules are enforced again
at the execution boundary by `cenci pipeline plan <id> --approve` (see
[Pipeline stage commands](#pipeline-stage-commands-cenci-pipeline)). Limits and the
content-exact binding are documented in `watch/docs/dispatch-reconcile.md`. Unattended
`execute` and `worktree` apply only the held-or-unreadable rule above.

**Who is unattended.** A session counts as unattended when `CENCI_ATTENDED` is exactly
`0` and `CENCI_ATTENDED_ORIGIN` is not `host-config`. Every dispatched session pins
`CENCI_ATTENDED=0`, and so does every session `cenci babysit` launches (it passes
`cenci run --unattended`). Unattended host workers also get
`CENCI_ATTENDED_ORIGIN=pinned`. The sandbox launcher forwards `CENCI_ATTENDED_ORIGIN` beside it:
`pinned` when the value came from its own environment (the dispatcher's or babysit's pin),
`host-config` when it read the fleet's `planning.attended` (a human `cenci open` or a
`cenci run` session launched without `--unattended`), and `config-unreadable` when it could not read the fleet config and fell
back to `CENCI_ATTENDED=0`. Only the exact `host-config` is attended; `pinned`,
`config-unreadable`, any other value and a missing marker all count as unattended. A
launch that cannot read the config prints one `Warning: cannot read planning.attended
...` line. The marker is launcher-owned and cannot be set through
`sandboxEnv.forward`, which reserves the `CENCI_` prefix.

**Pane mode is still unattended (#1630).** A dispatched Claude session for a
`repos[].stopQuestions: "pane"` repo carries `CENCI_STOP_QUESTIONS=pane` beside the unchanged
`CENCI_ATTENDED=0` pin, and the sandbox launcher forwards it only when its own environment
holds exactly `pane` and the resolved attended value is `0`. A Herdr Core launch clears an
inherited value and sets it only when the launch is unattended and pane mode is set
(#2053). The variable changes nothing
in the rules above: a session answering a stop question in its pane is never counted as a
human. `cenci pipeline plan --approve` still refuses an unrecorded, held or changed plan,
`cenci dispatch approve` still refuses (releasing a held plan from the pane is not
supported), and `cenci babysit resolve` still refuses to record feedback as addressed. No
launch sets `CENCI_ATTENDED=1` or a third attended value.

**Version skew.** Upgrade the binary and the flow plugin together. A new plugin calling an
old binary fails `cenci pipeline plan --authorization` with exit `2`, and the pipeline
stops. A binary without `cenci planning eligibility` exits `2` on it, and the planning
skills then hold the plan `inconclusive`. An old plugin calling a new binary records no authorization, so its plans are
held visibly as `plan authorization unrecorded`. A sandbox started by an older launcher
forwards no origin marker, so it counts as unattended until it is relaunched.

#### Local main sync

Before evaluating any ticket, each dispatch pass runs `git fetch origin` and a
fast-forward-only merge of `refs/remotes/origin/<default>` into the default branch,
once per enrolled repo — but only when the repo's checkout is currently on that
branch. This runs unconditionally, even on a pass with zero collected tickets, and
only ever touches the default branch — never `--reset`, `--force`, `git stash`, a
checkout, or a branch other than the default. Git hooks stay disabled
(`core.hooksPath=/dev/null`) and every git call is bounded.

**Where `<default>` comes from (#1475).** The default branch is the repository
metadata `default_branch` (`gh api repos/<owner>/<repo> --jq '{default_branch:.default_branch}'`,
decoded as JSON, so a null, missing or empty value is `default_branch_unreadable`), read
once per repo per pass and only for a repo that has a `dir`; this is the same identity
babysit's merge policy uses. It is never read from the local `origin/HEAD`, a local
branch name or local config, so a rename of the default branch on the remote
(`main` to `trunk`) is followed on the next pass. The name is validated before any
ref is built from it (non-empty, not option-shaped, and `git check-ref-format --branch`
must accept it and echo it back unchanged). Every sync, staleness and policy read uses
the **fully qualified** `refs/remotes/origin/<default>`, including the fast-forward
itself, so a local branch literally named `origin/<default>` can never shadow it.
`main`, `master` and `trunk` repos are all supported; a repo whose default is `main`
keeps the exact `not_main`, `detached` and `diverged` statuses and detail strings it
had before.

Each repo's sync lands in one of eleven outcomes (the status is the `dispatch: main
sync <repo>: <status> (<detail>)` log line's second field):

- **`MainSyncSkipped`** — no `dir` is configured for the repo at all
  (`dispatch.repos[].dir` is empty). The zero value: "no sync attempted," distinct
  from every state below. Ungated: every ticket in the repo proceeds to the next
  gate.
- **`MainSyncSynced`** (`synced`) — the default branch is now caught up with (or was
  already at or ahead of) `refs/remotes/origin/<default>`. Ungated: every ticket in
  the repo proceeds to the next gate. A fast-forward that ran logs `fast-forwarded to
  refs/remotes/origin/<default>`. A fast-forward that succeeds with local edits it does
  not touch is `synced` and keeps those edits.
- **`MainSyncFetchFailed`** (`fetch_failed`) — `git fetch origin` itself failed
  (network, auth, unresolvable remote), **or** it succeeded but the tracking ref
  `refs/remotes/origin/<default>` is absent or malformed afterwards (the remote lacks
  the branch; the detail is `tracking ref refs/remotes/origin/<d> absent or malformed
  after git fetch origin`). **Gated** since #1475, retryable: the skip reason is
  `default branch fetch failed (retryable)`, and the next pass fetches again. This
  reverses the earlier behavior (#822), which left a fetch failure ungated for
  ordinary `Planned` pickup. A network blip now pauses every pickup in that repo for
  one pass; it self-heals on the next. Planning pickup and autonomous re-plan keep
  their own distinct retryable reason — see [Planning pickup and autonomous
  re-plan](#planning-pickup-and-autonomous-re-plan)'s "Remote-confirmed
  authorization" note.
- **`MainSyncNotMain`** (`not_main`) — the repo's default is `main` and the checkout is
  currently on another branch. **Gated** (skip reason `local main not on main`).
- **`MainSyncNotDefault`** (`not_default`) — the repo's default is not `main` and the
  checkout is on another branch, or on the old default after a rename. The detail names
  both: `checked-out branch "<b>" is not the default branch "<d>"`. **Gated** (skip
  reason `local checkout not on the default branch`). The checkout is never switched or
  renamed. A branch change between the fetch and the fast-forward reports `not_default`
  (`not_main` for a `main` default) with the detail `checked-out branch changed before
  merge` and runs no merge.
- **`MainSyncDetached`** (`detached`) — the checkout's `HEAD` is detached (on no branch
  at all). **Gated.**
- **`MainSyncMissing`** (`missing`) — a `dir` is configured but that directory does not
  exist on disk. **Gated.** Distinct from `MainSyncSkipped` (no `dir` configured at
  all) and from the pre-existing "not a git repository"/diverged/merge-failed
  `MainSyncFailed`/`MainSyncDiverged` states (also gated, unchanged from before).
- **`MainSyncDirty`** (`dirty`) — `git merge --ff-only` failed **and** the tracked or
  untracked changes in the working tree overlap the files the fast-forward would rewrite. The
  detail is `git merge --ff-only origin/<d> blocked by local changes: <up to 10 XY
  "path" entries, ... (+N more)>` (a one-line `git status --porcelain` listing; each
  path is Go-quoted, so a control byte or newline in a file name appears as an escape,
  and a rename lists both quoted paths joined by ` <- `). **Gated**
  (skip reason `local default branch has conflicting local changes`). It is classified
  only after the failed merge, so a fast-forward with non-overlapping edits still
  succeeds; every other merge failure (a lock file, for one) stays `failed`. Nothing is
  stashed, reset or discarded: every edited file is byte-identical afterwards.
- **`MainSyncDefaultBranchUnreadable`** (`default_branch_unreadable`) — the remote
  default branch name cannot be used: the detail is `remote default branch name is
  empty`, `remote default branch name "<name>" is not a valid branch name`, or
  `default branch metadata read failed: <err>`. No fetch runs and nothing is authorized.
  **Gated** (skip reason `remote default branch unreadable`). The order of checks is
  dir/stat/repo, then `detached`, then this one, so a missing directory or a detached
  `HEAD` keeps its own status.

`MainSyncDiverged` (`diverged`) and `MainSyncFailed` (`failed`) remain gated, as
before.

**User-visible behavior change:** `MainSyncNotMain`, `MainSyncNotDefault`,
`MainSyncDetached`, `MainSyncMissing`, `MainSyncDirty`,
`MainSyncDefaultBranchUnreadable` and `MainSyncFetchFailed` gate **every ticket in that
repo this pass** — ordinary `Planned` pickups included, not only planning pickups or
autonomous re-plan. An enrolled repo parked on a feature branch, left detached, with a
dirty fast-forward, or whose configured directory has gone missing from disk used to
keep dispatching ordinary `Planned` tickets normally; it no longer does — it is skipped
exactly like the pre-existing `MainSyncDiverged`/`MainSyncFailed` gated states.
Rationale: plan freshness and the pipeline-stage gate below are both computed against
the local tree, so a checkout state that isn't trustworthy for the sync itself isn't
trustworthy for any other pickup either — see gate 1 in [Pickup rules and
gates](#pickup-rules-and-gates). Only `MainSyncSkipped` and `MainSyncSynced` are
ungated.

**Unsupported: non-`main` defaults past the dispatcher-to-plan-check boundary.** The
dispatcher resolves one default branch and uses it for the sync, plan staleness and the
autonomy policy read, so a `master` or `trunk` repo is picked up and checked correctly
through the plan check. That is as far as non-`main` support goes: this is not general
non-`main` pipeline support. The flow implement phases that run after a pickup still
assume `main` and are not changed here: `flow/skills/implement/phases/phase-6-7-review.md`,
`phase-8-docs.md` and `phase-9-pr.md` diff and compare against `origin/main`, and
`flow/skills/review/SKILL.md` falls back to `git diff main...HEAD`. On a repo whose
default branch has another name those steps fail or compare against the wrong base. Local-mode wiring and its
end-to-end tests belong to #1026. `--dry-run` still performs the real `git fetch` and
classification (an accurate decision table needs it) but never runs the merge itself.

**Dry-run staleness parity.** When a fast-forward is pending (the local default branch
is strictly behind `refs/remotes/origin/<default>`), dry-run and the subsequent real
pass share one resolved `FreshRef` per repo per pass, and reach the same freshness
verdict: the dry run reads the fetched `refs/remotes/origin/<default>` (its detail is
`would fast-forward origin/<d> (dry-run, not merged)`), and the real pass reads local
`HEAD` after its fast-forward, the same commit. Both plan staleness (gate 4 in [Pickup
rules and gates](#pickup-rules-and-gates)) and the repo-local lean-authorization config
read (below) are evaluated against that same `FreshRef`, so a dry-run's rendered
decision table matches exactly what the subsequent real (fast-forwarded) pass would
produce. In every other outcome — already up to date, local default branch ahead, or
any gated state — `FreshRef` is `HEAD`.

**Authorization-ref parity (#877, #903).** `AutonomyRef` is a separate per-repo value
from `FreshRef`, resolved once per pass alongside it: the **confirmed object ID** of the
remote's default-branch tip, non-empty if and only if this pass's `git fetch origin`
succeeded **and** `refs/remotes/origin/<default>` equals what `git ls-remote
--exit-code origin refs/heads/<default>` reports (a successful fetch alone does not
prove the tracking ref moved: a deleted or renamed remote default branch leaves it
stale, and a non-standard `remote.origin.fetch` may never update it). It is empty on
every pre-fetch or fetch-failed path and whenever the remote tip cannot be confirmed —
`ls-remote` failing, the remote not advertising the branch, zero or several lines or a
malformed object ID, a mismatch, or a push landing between the fetch and the
`ls-remote` (a one-pass denial; the next pass confirms) — and the repo
then resolves `fetch_unconfirmed`, with the reason in its `repo autonomy` log line (the
sync status itself is unaffected by an unconfirmed tip).
Unlike `FreshRef`, `AutonomyRef` never falls back to local `HEAD` — the repo-local
lean-authorization config read (below) always reads at `AutonomyRef`, so it is
identical between a dry-run pass and its subsequent real pass (the fetch and the
confirmation run in both; only the merge doesn't), giving the same authorization
decision either way.

Gate 2's pipeline-stage check reads the ticket's persisted `cenci pipeline` state
(`.cenci/pipeline/<id>.json`) and skips only on `finalized` — deliberately not "at or
past `executed`": `cenci pipeline execute` fires at the *start* of Phase 2, so an
`executed`-based threshold would also swallow every agent that crashed
mid-implementation, exactly the population the reconciler's crash-recovery retry
flips back to `Planned` to be re-dispatched. Three read outcomes:

- **no state file → dispatch.** `.cenci/pipeline/` is gitignored and expendable; "no
  pipeline run here" is the normal case and must not block dispatch. This is a
  deliberate, documented permissive exception — the only one in this gate chain.
- **readable, known stage → gate on it.** Only `finalized` skips; every other known
  stage (`prepared`, `waiting_for_input`, `waiting_for_plan_approval`, `plan_approved`,
  `executed`, `reviewed`) dispatches normally.
- **unreadable, undecodable, or an unrecognized stage value → skip.** Default-deny:
  broken input is treated as blocking, not as absent input.

The two operator-visible skip reasons are `pipeline finalized (reset to
re-dispatch)` and `pipeline state unreadable`. `cenci pipeline reset <id>` (see
[Mechanics verbs](#mechanics-verbs-label-worktree-worktree-cleanup-artifact-plan-check-reset-followup))
is the remedy for both — it deletes the ticket's state file, so a `finalized` ticket
with no PR (or a corrupted state file) becomes dispatchable again. Set
`dispatch.pipelineStageGate` to `false` to disable the gate entirely (see
[Configuration](#configuration)).

**Limitation:** the probe reads `dispatch.repos[].dir` verbatim. If `dir` points at a
linked worktree rather than the ticket's main checkout, the probe will not see the
main checkout's pipeline state (the state file lives at the main checkout's git
root) and the gate fails open there — matching pre-#732 behavior.

#### Plan inventory

Every dispatch pass enumerates each enrolled repo's `.plans` directory exactly once
per repo, sharing one authoritative contract (`internal/planfile`) with manual
`cenci pipeline plan-check`, resume-answer probing, and reconciliation, so all four
consumers select the same plan file or report the same failure — never disagree about
which plan belongs to a ticket. The directory read resolves to one of five states:

- **absent** — `.plans` does not exist at all. Verified absence.
- **empty** — `.plans` exists but holds zero entries. Verified absence.
- **complete** — the directory was fully enumerated; every entry's health and
  identity is known.
- **unreadable** — `.plans` could not be opened at all (permission denied, or the
  path is not a directory). **Holds every ticket in the repo.**
- **partial** — enumeration started but failed partway through. The entries read
  before the failure are known, but completeness is not proven. **Holds every
  ticket in the repo,** exactly like unreadable.

Only `absent` and `empty` are verified absence — the only two states that permit a
fresh `Refined` planning pickup (see [Planning pickup and autonomous
re-plan](#planning-pickup-and-autonomous-re-plan) below). `unreadable` and `partial`
gate rule 1.5 in [Pickup rules and gates](#pickup-rules-and-gates): a directory that
could not be fully read can never prove that no second file also claims a given
ticket, so it holds ordinary `Planned` dispatch, resume, and planning pickup alike,
for every ticket in that repo — not merely the ticket whose own plan file happened to
be unreadable.

Within a `complete` (or `partial`) read, each entry's identity requires the file's
numeric filename prefix (`.plans/<id>-<slug>.md`) and its front-matter `ticketId` to
agree — front matter alone is no longer authoritative. A file whose filename and front
matter disagree (or whose front matter carries no `ticketId` at all — a legacy plan
pre-dating the field is no longer exempt) holds **both** the filename's claimed ticket
and the front matter's claimed ticket, with the same "plan file ticket identity
mismatch" reason. Two or more claims on one ticket — any mix of healthy and broken
files — are an ambiguity hold, never resolved first-wins and never silently collapsed
into a healthy single, regardless of directory sort order. A file with no numeric
filename prefix at all (a legitimate ticketless plan, `.plans/<slug>.md`) is logged as
a bounded anomaly but holds nothing — it never gates a real ticket.

#### Open-PR inventory completeness

Ticket #881 replaces the pre-#881 single capped `gh pr list --limit 200` call
(which silently treated a hit cap as complete) with a bounded, cursor-paginated
`gh api graphql` traversal of the repo's open PRs' `closingIssuesReferences`,
100 PRs per page, up to 20 pages (2,000 PRs total) per repo per dispatch/reconcile
pass. In a repo with more than 200 open PRs, a linked PR outside the old
capped window could be misclassified as "no open PR" and dispatched again,
creating duplicate implementation work — this traversal walks every page
instead of stopping at the first one.

`pageInfo.hasNextPage` — not the cheaper `totalCount` pre-flight check — is the
authoritative completeness signal: `totalCount` only short-circuits a
pathologically large repo to one call without wasting the full page budget
proving what a single number already answered. Explicit `orderBy: {field:
CREATED_AT, direction: ASC}` cursor paging keeps the traversal deterministic;
correctness never depends on that order. A partial inventory (the traversal
stopped early) still counts every PR actually seen toward `HasOpenPR` — strictly
safer than discarding partial results — while the completeness gate below fires
regardless, so an incomplete read never quietly reads as "no PR".

When completeness cannot be proven, gate 2 holds **every** ticket in the
affected repo (never just the tickets a problem PR happens to reference) with
one of five distinct reasons:

- `open PR state incomplete: pagination cap exhausted` — either the `totalCount`
  pre-flight exceeded the 2,000-record bound, or the 20-page bound was reached
  while the server still reported more pages remaining. The repo legitimately
  has more open PRs than this probe is bounded to traverse.
- `open PR state incomplete: closing-issue references truncated` — at least one
  PR's own `closingIssuesReferences` connection (bounded at 50 per PR) itself
  overflowed. One pathological PR closing more than 50 issues holds the whole
  repo, not just its own linked issues — an operator-visible hold, not silent
  truncation.
- `open PR state unreadable: malformed page` — a non-JSON response body, a
  GraphQL `errors[]` payload, a response exceeding the probe's bounded stdout
  cap, or a page reporting more results are available but with no cursor to
  advance on.
- `open PR state unreadable: probe timed out` — a `gh api graphql` call was
  killed by its bound before completing.
- `open PR state unreadable: pagination failed` — an ordinary `gh` command
  failure partway through pagination (e.g. a rate limit) — the traversal broke,
  not merely hit a bound.

The reconciler defers identically: at both the crash-cleanup and ordinary
failure label-mutation sites, a non-complete probe blocks the label mutation
entirely (preserving, never dropping, the grace-period clock) rather than
trusting an unverified `HasOpenPR` — see [Open-PR-inventory-completeness defer
in `watch/docs/dispatch-reconcile.md`](docs/dispatch-reconcile.md#open-pr-inventory-completeness-defer-ticket-881).

**Remedy for a repo legitimately above the pagination bound:** there is no
config knob to raise it — a repo with more than 2,000 open PRs (or a single PR
closing more than 50 issues) needs its open-PR count or linkage brought back
under the bound (e.g. by closing/merging stale PRs) before this gate clears.
Dry-run and real dispatch consume the exact same completeness verdict, so
`--dry-run` surfaces the same hold an operator would otherwise only discover
mid-pass.

#### Escalation auto-resume

Ticket #827 teaches dispatch to auto-resume an `Input Needed` ticket (the unattended
planner's escalation label, ticket #826) once a human answers its question, rather
than waiting for a fresh `/cenci:implement` run to pick the draft back up manually.
Ticket #849 hardens the anchor identity this resume depends on: rather than scanning
the comment thread for the last comment that *looks like* an anchor, each `Input
Needed` ticket's persisted plan front matter carries the exact identity of its own
escalation comment — a per-escalation nonce (`escalationNonce`) plus the immutable
numeric comment ID the REST comments API returned when the question was posted
(`escalationCommentId`).

Each pass runs a targeted, per-ticket REST probe for every `Input Needed` ticket —
`gh api "repos/<owner>/<repo>/issues/<n>/comments?per_page=100" --paginate`, never a
bulk fleet-wide read — and classifies the comment thread by exact ID: the anchor is
the comment whose numeric `id` equals the plan's stored `escalationCommentId`, and it
is verified by confirming its blockquote-stripped body contains the exact marker
`<!-- cenci-planner-escalation:<escalationNonce> -->` (blockquote lines stripped
first, so GitHub's "Quote reply" copying the marker verbatim into a reply is never
misread as a second anchor). A comment counts as a human answer iff it is positioned
after that verified anchor, its own body — also blockquote-stripped — contains no
`<!-- cenci-` marker, its author login is neither `*[bot]` nor `app/*` and its
`user.type` is not `"Bot"` (the REST API's first-class bot flag, replacing the
pre-#849 login-shape-only heuristic), its author association is one of `OWNER`,
`MEMBER`, or `COLLABORATOR`, AND (#882) the replying login currently holds `admin`
or `write` permission on this repository, resolved via the authoritative
`gh api repos/<owner>/<repo>/collaborators/<login>/permission` endpoint (its
top-level `permission` field is the sole accepted signal — `role_name` is never
consulted, since custom organization roles would make it an open set). The
association check alone is now a coarse, cheap prefilter — load-bearing only in
that it gates whether the write-permission probe is even called, never final
authorization on its own: `CONTRIBUTOR`, `FIRST_TIME_CONTRIBUTOR`, and `NONE`
associations are still never authorized, but an `OWNER`/`MEMBER`/`COLLABORATOR`
association no longer suffices by itself either. A read/triage collaborator, a
removed collaborator, or an organization member without this repository's current
write access is denied even with a qualifying association — this closes the gap
where `MEMBER` meant organization membership without repo access, and
`COLLABORATOR` association did not itself prove current `push`/`maintain`/`admin`.
Permission is resolved fresh from the authoritative endpoint every pass, cached
only within that one pass (deduplicating repeat answers from the same login,
bounded per repository), and never carried across passes — a login's earlier
authorization is never treated as still current. Any permission-probe failure —
an API error, a timeout, truncated output, malformed JSON, a missing `permission`
field, or an unrecognized value — fails closed with its own distinct reason (see
the reason list below), exactly like an unresolved comments probe. This requires
the dispatch daemon's own `gh` token to itself have push access to every enrolled
repository, since the collaborator-permission endpoint requires it. See
[Cenci-authored comment markers in
`watch/docs/dispatch-reconcile.md`](docs/dispatch-reconcile.md#cenci-authored-comment-markers)
for why every comment cenci posts must carry one of these markers.

When answered, gate 2 dispatches the ticket exactly like an ordinary `Planned` pickup
— every other gate (assignee, dependency, sibling, capacity, budget, quiet hours)
applies identically — except: gate 2 accepts `Input Needed` in place of `Planned`,
gate 3 requires the matched plan's `status: awaiting-input` (the persisted draft the
unattended planner stopped on) rather than `status: planned`, and gate 4 (plan
freshness) is skipped entirely, mirroring `CheckPlan`'s own
awaiting-input-before-staleness short-circuit — a draft that waited days on a human
is almost always commits-behind, and gating on that would mean it could never
re-resume. `applyDispatch` swaps the `Input Needed` label for `Working` **before**
relaunching (not after, the way an ordinary dispatch claims its label) — a failed
swap skips the spawn entirely, since a failed *post*-spawn claim on the ordinary path
is safely recovered by the reconciler next pass, but here it would leave the ticket at
`Input Needed` forever and re-resume it every subsequent pass.

The relaunched session re-delegates to the `planner` agent against the same draft
(its `## Architectural Context` is treated as prior exploration — no re-exploration),
appends the human's answers to the ticket's `### Decisions`, and either finalizes the
plan (`status: planned`, back onto the ordinary dispatch rail next pass) or
re-escalates on an incomplete answer rather than guessing. A resumed decision renders
in the log/`--dry-run` table exactly like any other dispatch:

```
owner/name#42 dispatch (claude, 42-slug.md): resume — human answered
```

The resume launch argument is `.plans/<file> answer-comment=<id>` (#910): the `<id>` is
the one authorized answer comment the probe found, and the relaunched session re-checks
it against GitHub and reads only that comment's body, never the rest of the thread.
Ordinary and re-plan launch arguments are unchanged.

**A gate stop ends auto-resume (ticket #2081).** An unattended run that stops at a menu
gate posts a comment marked `<!-- cenci-gate-stop -->`. A comment after the verified anchor
that carries that marker on an unquoted line, from an author who passes the same bot,
association and write-permission checks as an answer, ends auto-resume for that anchor,
whatever reply comes before or after it: `escalation resume ended by a gate stop`. A stop
before the current anchor has no effect, and an unresolved permission check on a stop's
author blocks the resume with that permission reason. A manual `/cenci:implement <id>`
re-run still reads the original reply. A stop posted by a bot or by a login without write
access is ignored, so that case is not bounded. A flow plugin with this change needs a
watch binary with it too, because an older binary resumes a stopped draft again.

A ticket still at `Input Needed` whose ready plan dispatch would launch (for example one
approved with `cenci dispatch approve` before the label was cleared) skips as `plan ready
but stopped at Input Needed; re-run /cenci:implement attended`.

Every other probe outcome skips with its own distinct reason: `escalation still
awaiting a human answer` (no qualifying comment yet), `escalation answer probe
failed` (the `gh` call itself errored, returned malformed JSON, or its
`--paginate` payload exceeded the probe's stdout cap), and `escalation answer
probe unrecognized` (an internal default-deny case). Two reasons are specific to
the anchor itself (#849): `escalation anchor missing or malformed` fires when the
matched plan never recorded a usable `escalationNonce`/`escalationCommentId` pair
at all (nonce failing its `^[0-9a-f]{32}$` format, or a comment ID that is absent
or not a positive integer); `escalation anchor comment not found or nonce
mismatch` fires when the pair is well-formed but the stored comment ID can't be
found in the thread, or the comment at that ID doesn't carry the exact nonce
marker. Both are fail-closed exactly like every other probe outcome — dispatch
never repairs an anchor itself, it only reports the gap; repair is exclusively a
human-triggered `/cenci:implement <id>` run (see `## Repair Escalation Anchor` in
`flow/skills/implement/phases/phase-1-plan.md`). `draft not awaiting input` fires
when the matched plan's `status` isn't `awaiting-input` (e.g. it was already
finalized). `escalation answer comment id missing` (#910) fires when the probe
answered but carried no positive answer-comment ID to name in the launch argument;
the ticket is skipped with no label edit and no spawn.

**Write-permission reasons (#882).** Once a candidate reply passes the cheap
association prefilter, its author's CURRENT repository write permission must also
positively resolve `admin` or `write`; every other outcome fails closed with its
own distinct reason, never collapsed into a single generic denial: `replying login
lacks current repository write permission` (the endpoint positively returned
`read`, `triage`, or `none`), `replying login shape invalid` (the login failed
GitHub's own login grammar before ever reaching the endpoint — a path-injection
guard), `write-permission probe failed` (the `gh api .../permission` call itself
errored), `write-permission probe timed out`, `write-permission probe response
truncated` (the response exceeded its bounded stdout cap), `write-permission probe
response malformed` (undecodable JSON), `write-permission probe response missing
permission field` (e.g. a response carrying only `role_name`, never consulted as a
substitute), `write-permission probe returned unrecognized value` (a future/unknown
GitHub permission value, or the internal default-deny case), and `write-permission
lookup cap reached` (the per-pass, per-repository lookup budget was exhausted).
When several post-anchor candidates produce different non-authorized outcomes, an
unresolved/error class is reported over a positively-denied one — both still deny
resume, only the operator-facing reason differs, since an unreliable verdict is not
the same as a resolved deny.

**Bot detection now has a real flag, not just a login-shape guess** (#849): the REST
comments API's `user.type == "Bot"` field is checked alongside the pre-existing
`*[bot]`/`app/*` login-shape heuristic (`gh issue view --json comments`, the
pre-#849 call, exposed only `author.login`, no dedicated bot flag). A self-hosted
automation posting under a plain user login with `user.type` still `"User"` would
still be misread as a human reply and trigger a resume — bounded impact, same as
before: the flow side then finds no answers to the open questions and re-escalates
rather than guessing.

#### Planning pickup and autonomous re-plan

> Turning this on, and what it combines with: [The autonomous
> loop](../docs/autonomous-loop.md). This section is the exhaustive gate reference.

Ticket #828 makes gate 2 stage-aware: with `dispatch.planRefined: true` (default
`false`), a `Refined` ticket with no matched plan file becomes a *planning pickup*
instead of a terminal `not Planned` skip, and a stale `Planned` plan becomes an
autonomous *re-plan* instead of a terminal `plan stale, re-plan` skip. Both launch
`cenci run implement`; every other gate (assignee, dependency, sibling
serialization, capacity, budget, quiet hours) applies identically to an ordinary
`Planned` pickup, because it is literally the same gate chain — see [Ticket
dependency gate](#ticket-dependency-gate) above.

**Lean-planning repos only.** `dispatch.planRefined` remains the fleet-wide kill
switch, but it is no longer sufficient authorization on its own (#851): after the
local main sync above, dispatch also reads the repo's own committed
`.cenci/config.json` at the remote-confirmed `AutonomyRef` (via `git show
<confirmed-oid>:.cenci/config.json`, where the OID is the remote default branch's tip confirmed
this pass; never local `HEAD` and never the working tree) and requires the literal value `planning.autonomy == "lean"`
before treating a planning pickup or autonomous re-plan as authorized. A
missing, unreadable, malformed, or non-`"lean"` repo config denies both with its
own distinct skip reason — exactly as if `dispatch.planRefined` were `false` for
that repo. Enabling `dispatch.planRefined` fleet-wide can no longer override a
repo that hasn't itself opted into lean planning.

A machine can additionally narrow its own lean repos further with the
fleet-wide [`planning.attended` switch](#attended-mode-cenci-planning-attended-onoffstatus)
(#1086): when on, a lean repo's planning pickups and autonomous re-plans are
suppressed on that machine specifically, with their own distinct skip reason
naming attended mode as the cause — for when a human is sitting at this
machine's keyboard and could just answer a clarifying question instead.

**Remote-confirmed authorization (#877, #903).** The config read above requires a
successful `git fetch origin` in *this pass* and a remote default-branch tip confirmed
against `git ls-remote` (see "Authorization-ref parity (#877, #903)" above) — it is never read from local
`HEAD`, and a repo whose local default-branch checkout is ahead of
`origin/<default>` with
unpushed commits cannot use its own unpushed config to grant (or revoke)
authorization; only the fetched remote object counts. Symmetrically, a lean
grant that was revoked on the remote (`origin/<default>`'s config no longer says
`"lean"`) is honored immediately, even if the local checkout's last successful
pass still has `"lean"` cached in its working tree or `HEAD`. **User-visible
behavior change:** when `git fetch origin` fails this pass
(`MainSyncFetchFailed` above), or the remote's default branch was deleted, renamed or
otherwise cannot be confirmed (#903, see the Authorization-ref parity paragraph
above), planning pickup and autonomous re-plan are held
with a distinct retryable reason (`remote main not fetched this pass (retryable)`; the
literal still says `main` whichever branch is the default) and launch nothing for that
repo — where they
previously fell back to whatever `planning.autonomy` local `HEAD` last had
committed. Since #1475 a failed fetch also gates ordinary `Planned` pickup in the same
repo with its own reason, `default branch fetch failed (retryable)` (see [Local main
sync](#local-main-sync)); an unconfirmed remote tip alone (the fetch succeeded, the
`ls-remote` confirmation did not) leaves ordinary `Planned` pickup unaffected, and
only freshness-dependent planning/re-plan authorization is gated by it.

**Trust boundary (#847).** A planning pickup or autonomous re-plan launches an
unattended session whose primary input is the ticket's own body/comment text, so
the `Refined` label (plus the assignee-ownership gate) is not enough on its own.
Dispatch also requires that the issue author and every commenter currently hold
`admin` or `write` repository permission, resolved through the authoritative
collaborator-permission endpoint (`repos/<o>/<r>/collaborators/<login>/permission`,
the same rule as the [escalation auto-resume](#escalation-auto-resume) path,
#827/#882). Bots never count, and a commenter whose `author_association` is not
`OWNER`/`MEMBER`/`COLLABORATOR` is refused without a lookup. Any failure holds the
ticket with a `planning held: ...` reason (`plan stale, re-plan blocked: planning
held: ...` for a re-plan), re-evaluated from scratch every pass with nothing
carried over: delete the untrusted comment, grant the author or commenter write
access, or plan the ticket attended (`/cenci:implement <id>`) to release it. The
check runs only for real candidates, so with `dispatch.planRefined` off, a
non-lean repo or no candidate it makes zero `gh` calls. Gate order, failure
classes and budgets are in [`docs/dispatch-reconcile.md`](docs/dispatch-reconcile.md#planning-trust-gate-847).
**Residual gap:** a comment posted between the gate and the launched session's own
read of the ticket is not caught; closing it needs flow-side filtering inside the
session. Still avoid enabling this flag on a repo that accepts issues from
untrusted parties.

**A re-plan needs a released plan (ticket #2081).** Every autonomous re-plan, with or
without split clients, passes the [plan authorization](#plan-authorization) check first. A
stale plan that is held, or changed or unrecorded below `plan_approved`, waits for a human
instead of being re-planned, and reads `plan stale, re-plan blocked: <authorization reason>`. That includes
a re-plan that crashed after `cenci pipeline reset` deleted the state file and its
authorization: it is held as `plan authorization unrecorded`. An attended re-run or
`cenci dispatch approve <id>` releases it.

**Launch shapes.** A planning pickup launches with the bare ticket number
(`cenci run implement <n>`) since there is no plan file yet for the implement
session's Phase 1 to discover. An autonomous re-plan appends the
`--replan-requested` escape hatch (`cenci run implement "<n> replan"`) so the
unattended session's stale-plan branch skips Phase 1's human-confirmation gate
instead of hanging as a `Working` ticket waiting on a prompt that will never
come. Both claim `Working` synchronously after a successful spawn, exactly like
an ordinary dispatch.

**Sibling-serialization limitation (accepted, documented).** Gate 6 (sibling
serialization) is derived entirely from the plan file's `isChild`/`parentId`
front matter, which doesn't exist yet for a `Refined`-with-no-plan ticket, so it
is inert for a planning pickup. A parent with several `Refined` children can have
planning sessions launched for multiple siblings in the same pass, up to
`concurrencyCap`. The existing ticket dependency gate still serializes
any chain the refiner actually declared, and `concurrencyCap`/`dailyQuota` bound
the rest — there is no new sibling-detection logic for this case.

**Unbounded re-plan (accepted, documented).** Nothing caps how many times a
ticket can be autonomously re-planned; a successful re-plan rewrites
`planCommitSha`, which self-limits the common case, but a repo with an
over-broad `stalenessPaths` value can re-plan repeatedly. `concurrencyCap` is the
rate limiter (plus `dailyQuota` when you opt into one), and raising
`planStalenessTolerance` raises the trigger threshold.

A crashed planning pickup (a `Working` ticket that still carries `Refined`, not
`Planned`, with no plan file) is recovered by the reconciler back to plain
`Refined` rather than `Planned` — see [Failure
reconciliation](#failure-reconciliation) below.

#### Path-aware staleness

In a monorepo, unrelated commits elsewhere in the tree shouldn't invalidate a plan
scoped to one project. A plan's front matter may set an optional flat key
`stalenessPaths` — comma-separated, repo-relative paths (e.g.
`stalenessPaths: watch` or `stalenessPaths: watch, flow`). When
present, gate 3 above counts only default-branch commits that touch those paths
(`git rev-list --count <planCommitSha>..HEAD -- <paths...>`); when absent, it falls
back to whole-repo commit counting as before. The `cenci` plan template (see its
`/implement` plan phase) records this field from the project directories the plan
touches.

#### Ticket dependency gate

A ticket declares its blockers using **GitHub's native issue dependencies** — the
"Blocked by" relationship in the issue sidebar's Relationships section. This is the
preferred form and the one `/cenci:refine` writes:

```bash
gh issue edit <ticket> --repo <owner>/<repo> --add-blocked-by <blocker>
```

Native links cost nothing extra to read: each blocker's state arrives inline with
the ticket in the collector's single `gh issue list --json ...,blockedBy` call, so
no follow-up API call is made per dependency. This requires **gh >= 2.94.0**; an
older gh does not know the `blockedBy` (or `subIssuesSummary`, see the parent gate above) JSON field and the collector fails the pass
with an explicit upgrade message rather than silently ignoring every native link.

For **in-flight tickets refined before native links existed**, the legacy body-text
form is still read: a line-anchored `Depends on #N` reference — case-insensitive,
tolerant of an optional leading `- `/`* ` list marker and arbitrary trailing text
(e.g. `- Depends on #822 (local main sync) since ...`). `Related to #N` and
`Parallel with #N` never match — only the literal `Depends on` phrase gates
dispatch. Only bare same-repo `#N` syntax is recognized; cross-repo `owner/repo#N`
references are out of scope. A ticket is gated on the **union** of both sources.

For a legacy prose reference, the issue's openness resolves against the pass's own
collected open-issue set first (no extra API call); a number outside that set falls
back to a `gh issue view` call, memoized once per repo per pass so N tickets
depending on the same out-of-window issue cost exactly one call, not N (bounded by
a per-pass call cap to protect against a ticket body listing an unbounded number of
dependencies). A number declared both natively and in prose is never resolved
twice — the native state wins and no fallback call is made.

Gate 5 above blocks the ticket while any dependency is still open
(`waiting on dependency #N`) and fails closed with a distinct reason
(`dependency #N unresolved`) when a state can't be determined at all.

Because `DependsOn` is keyed by bare issue number, a native link is only usable
when it points into the **same repo**. GitHub permits blocked-by links to other
repos in the same organization, but such a link's number would collide with a
same-numbered local issue, so it is refused rather than mis-keyed: the ticket is
gated with `native dependency unusable: "..."` naming the offending URL. The same
fail-closed reason covers a blocker list GitHub returned only partially.

This gate blocks both planning pickup and implementation pickup (see [Planning
pickup and autonomous re-plan](#planning-pickup-and-autonomous-re-plan) above,
ticket #828) — a plan written before its dependency merges is considered stale on
arrival by gate 4's path-aware staleness check in the common case (a same-repo
dependency touching shared files), so there's little practical benefit to
planning before a dependency resolves.

### Configuration

The defaults below for the mode, client and host capacity come from `internal/setupdefaults`; [`docs/configuration-defaults.md`](../docs/configuration-defaults.md) lists each control with its owner and default. `dispatch.repos[].session` (and the legacy `dispatch.session`) is never back-filled by them.

Dispatch reads the same `config.json` as `run`, under a top-level `"dispatch"` block
(defaults apply when it is absent):

```json
{
  "dispatch": {
    "repos": [
      { "repo": "owner/name", "dir": "/path/to/repo", "session": "a-work" }
    ],
    "concurrencyCap": 3,
    "needInputThreshold": 1,
    "memoryHeadroom": 25,
    "quietHours": { "startHour": 22, "endHour": 7 },
    "planStalenessTolerance": 5,
    "pipelineStageGate": true,
    "planRefined": false,
    "gracePeriod": "5m",
    "retryBudget": 2,
    "sessionMissingPasses": 3,
    "daemonInterval": "5m",
    "defaultAgent": "claude",
    "model": "claude-sonnet-5",
    "agentPreference": ["claude", "codex"],
    "agentBudgetFloors": { "claude": 0.1, "codex": 0.1 },
    "agentLimits": {
      "claude": { "fiveHourTokens": 20000000, "weeklyTokens": 300000000 },
      "codex":  { "fiveHourTokens": 15000000, "weeklyTokens": 200000000 }
    }
  }
}
```

| Key | Default | Purpose |
|-----|---------|---------|
| `repos` | — | Repos to scan; each entry requires `repo`, `dir` (holds that repo's `.plans/` and git tree), and `session` (the tmux session that repo's dispatched windows target — never an ambient/current session). Normally managed via `cenci dispatch enroll`/`unenroll` (see [Enrollment](#enrollment-cenci-dispatch-enrollunenrollstatus)) rather than hand-edited, though hand-editing remains supported. A repo whose `session` is empty, names a tmux session that doesn't exist on the probed server, or whose session probe fails has its tickets skipped for that pass with `session unconfigured`, `session absent` or `session probe failed` (each logged once: `dispatch: no target tmux session for <repo>; set repos[].session in <config path>`, the "not found on tmux server <socket>" line, whose `recover:` text for a configured-mode repo is `cd <dir> && cenci up` (run from the repo's checkout, which [creates that repo's session](#starting-the-cenci-session-cenci-up)) and for a legacy-mode repo is to start the session on that server; both also offer `cenci dispatch enroll --session <name>` to point at another existing session, or the "probing configured session ... failed" line, which names the probed server and `cenci up`). A `session absent` skip also carries `; no tmux server on <socket>` or `; server running, no session "<s>"`, plus `; a session "<s>" exists on the default tmux server <socket>` when the same name lives on the default server, and the daemon loop raises a `stalled:` notice after `sessionMissingPasses` absent passes. Explicit autonomy modes use the dedicated cenci server for both the probe and launch. Legacy enrollment uses the first field of `$TMUX` when dispatch runs inside tmux, else the cenci server. The check runs before the concurrency cap, so every other enrolled repo still dispatches normally in the same pass and never loses a slot to it (see [Pickup rules and gates](#pickup-rules-and-gates)). |
| `repos[].filters` | none | Optional machine-local pickup filter on a `repos` entry: `milestones` (repo-local numbers), `labelsAll`, `labelsAny`, `labelsNone`. Dimensions AND together; omitted, `{}` and empty lists mean no restriction; an unknown key, `null`, wrong type or invalid entry is a config error that stops every repo for that pass. Read only from this user config, never a committed `.cenci/config.json`. See [Machine-local filters](#machine-local-filters) |
| `repos[].concurrencyCap` | none | Optional lower worker limit for one `repos` entry: an integer `>= 0`, counting that repo's held workers (dispatch launches and babysit repairs). The effective cap is the lower of this and `concurrencyCap`, so a value above the machine cap is clamped to it; `0` admits nothing for that repo (`repo concurrency cap reached`) while other repos still admit. `null`, a negative number, a non-integer or any other type is a config error naming `dispatch.repos[].concurrencyCap`. `cenci dispatch status` prints a `capacity <owner/repo>: <used>/<cap> slots` line for each repo with a cap. See [Shared worker limit](#shared-worker-limit-and-the-admission-ledger) |
| `repos[].stopQuestions` | `"ticket"` | Optional per-repo choice of where a dispatched Claude session asks its stop questions (#1630): `"ticket"` (the default: the question goes to the ticket as an `Input Needed` escalation) or `"pane"` (the session asks it in its own tmux pane and waits). An absent key or `null` means `"ticket"`; any other value (`""`, `"PANE"`, `"pane "`, a number, a boolean, an object) is a config error naming `dispatch.repos[<i>] (<owner/repo>).stopQuestions`, and the pass is skipped. For a `"pane"` repo, every Claude session `cenci dispatch` launches (planning, re-plan, resume and implement) carries `CENCI_STOP_QUESTIONS=pane` beside `CENCI_ATTENDED=0`, and the sandbox launcher forwards it into the agent's exec environment; a Codex launch never carries it. Pane mode never makes a session attended (see **Who is unattended**), and a waiting pane session pauses pickups and keeps its slot (see [Pickup rules and gates](#pickup-rules-and-gates)). Read only from this user config |
| `concurrencyCap` | `3` | Max concurrent workers on the host. Counts the shared admission ledger's held workers (dispatch launches **and** babysit `ci-repair`, `merge-repair` and `babysit-review` repair workers, across every process), running sessions the ledger does not account for (manual workers included), and orphaned container sessions still alive after their pane closed, plus this pass's dispatches. `0` pauses dispatch and babysit repairs; lowering it never kills a worker. `cenci dispatch status` prints `capacity: <used>/<total> slots`. See [Shared worker limit](#shared-worker-limit-and-the-admission-ledger) |
| `repairReserve` | `0` | Machine slots kept free for babysit repairs (`ci-repair`, `merge-repair`, `babysit-review`), so a red or conflicting PR is not starved by long implement runs. An integer `>= 0` below `concurrencyCap`: a dispatch launch (`implement`, `plan`, `replan`, `resume`) is admitted only while used slots + 1 + live repair waits `<= concurrencyCap - repairReserve`, otherwise it skips with `capacity reserved for repairs`; a repair still needs one free slot under `concurrencyCap`. Running repairs count toward the cap, and the reserve never kills or stops a running worker. `0` (the default) reserves nothing, for every repo mode. A `null`, negative, fractional or non-numeric value is a config error naming `dispatch.repairReserve`, and a value above `0` that is at least `concurrencyCap` (including any value above `0` with a cap of `0`) is a config error naming both keys. An invalid value makes the limits unreadable, so dispatch **and** babysit repairs admit nothing (`capacity limits unreadable: <reason>`) until the config is fixed. Under `--config <alt>` the larger of the two files' reserves applies. `cenci dispatch status` and `cenci autonomy status` print `, <K> reserved for repairs` after the slot count. See [Shared worker limit](#shared-worker-limit-and-the-admission-ledger) |
| `needInputThreshold` | `1` | Pause dispatch when at least this many windows await input |
| `memoryHeadroom` | `25` | Minimum percent of a repo's container memory limit that must be free before dispatch picks up into it (integer 0–100; `0` disables the gate; see [Pickup rules and gates](#pickup-rules-and-gates)); a non-integer, `null`, negative or >100 value is a config error |
| `dailyQuota` | `off` | Max dispatch launches per real local calendar day, persisted under `$XDG_STATE_HOME/cenci/capacity/` so the count carries across restarts and processes and starts at 0 on the next local date. Off by default: absent and the string `"off"` both mean no limit, and while off the quota is never read or written. An integer `N` counts `N` launches per day and skips further pickups with `daily quota reached`; `0` pauses every dispatch; `null`, a negative number, a non-integer or any other string (`"OFF"` and `"5"` included) is a config error naming `dispatch.dailyQuota`. Each launch reserves its unit with its worker slot before anything is spawned; one that never reached tmux returns it and one that did keeps it, even if the window then fails (see [Daily quota and launch mark](#shared-worker-limit-and-the-admission-ledger)). The count is in `daily-quota.json` until the first launch imports it and in `ledger.json` after that. An unreadable count blocks every dispatch (`daily quota state unreadable: <reason>`) and is never auto-reset; recovery is under [Quota import and recovery](#shared-worker-limit-and-the-admission-ledger). `cenci dispatch status` prints `dailyQuota: off` or `dailyQuota: N per local day (used X)` |
| `quietHours` | none | Local-clock window to suppress dispatch; `startHour > endHour` wraps midnight, `start == end` disables |
| `planStalenessTolerance` | `5` | Max commits a plan may fall behind before it is skipped as stale (see [Path-aware staleness](#path-aware-staleness) for scoping the count via `stalenessPaths`) |
| `pipelineStageGate` | `true` | Skip tickets whose persisted `cenci pipeline` stage is `finalized` (see [Pickup rules and gates](#pickup-rules-and-gates)); set `false` to disable the gate entirely |
| `planRefined` | `false` | Enable stage-aware planning pickup of `Refined` tickets and autonomous re-plan of stale plans, in lean-planning repos only (see [Planning pickup and autonomous re-plan](#planning-pickup-and-autonomous-re-plan)); the fleet-wide kill switch, gated per-repo against that repo's own remote-confirmed `planning.autonomy` config (#877); managed via `cenci dispatch plan-refined on\|off\|status` (see [Planning-pickup toggle](#planning-pickup-toggle-cenci-dispatch-plan-refined-onoffstatus)) |
| `gracePeriod` | `5m` | How long the failure signal must hold continuously before the reconciler recovers a stranded ticket (Go duration string) |
| `retryBudget` | `2` | Retries (`Working` → `Planned`) a stranded ticket gets before it is marked `dispatch-failed`; an explicit `0` disables retries |
| `oomRetryBudget` | `3` | OOM-classified recoveries (the session was killed by the out-of-memory killer; see [Failure reconciliation](#failure-reconciliation)) a ticket gets before it is marked `dispatch-failed`, counted separately from `retryBudget`; an explicit `0` sends the first OOM recovery straight to `dispatch-failed` (integer; a non-integer, `null` or negative value is a config error) |
| `sessionMissingPasses` | `3` | Consecutive probed daemon-loop passes that must find a repo's configured `session` absent before the loop raises one `<owner/repo> dispatch stalled` attention entry, one `loop stalled` log line and a `stalled:` line in `cenci status` / `cenci dispatch loop status` (see [Loop toggle](#loop-toggle-cenci-dispatch-loop-onoffstatus)). Integer ≥ 1; `null`, a non-integer or a value below `1` is a config error naming `dispatch.sessionMissingPasses`. In-memory only, so a daemon restart counts again from 0 |
| `oomBackoff` | `10m` | How long an OOM-recovered ticket waits before dispatch picks it up again (Go duration string; `"0"` disables the wait; see [Pickup rules and gates](#pickup-rules-and-gates)); a malformed, `null` or negative value is a config error |
| `daemonInterval` | none | Dispatch cadence once the embedded loop is enabled (Go duration string); setting this alone does **not** start dispatch — see `loopEnabled`. Configuration is independently polled at least every 60 seconds; nonpositive values use a 60s internal fallback but are not reported as a configured interval |
| `loopEnabled` | `false` | Explicitly toggles the embedded fleet dispatch loop; managed via `cenci dispatch loop on\|off` (see [Loop toggle](#loop-toggle-cenci-dispatch-loop-onoffstatus)). Defaults to disabled — a bare `daemonInterval` no longer auto-enables the loop; run `dispatch loop on` (or set `loopEnabled: true` directly) to start dispatching |
| `defaultAgent` | `claude` | Agent used when a ticket has no `agent:<name>` label. It must have a built-in `implement` workflow: a ticket whose primary agent (label or `defaultAgent`) lacks one is skipped with `agent "<name>" has no built-in "implement" workflow` and never falls through to another agent (a disabled agent such as OpenCode keeps its own disabled reason, the #1219 text, instead of the "no built-in implement workflow" reason) |
| `model` | none | Model override for every dispatched session (overrides `agents.*.model`); the `--model` CLI flag overrides this. Pin this to avoid a dispatched session silently inheriting whatever ambient/account-level default model is active at spawn time |
| `agentPreference` | none | Fallback agent order tried when the primary agent (label or `defaultAgent`) is out of budget; first agent with budget wins; entries without a built-in `implement` workflow are passed over |
| `agentBudgetFloors` | none | Per-agent budget floor (see [Usage budgets](#usage-budgets)); with `agentLimits` it is a headroom safety margin, without it a static `Remaining` where `0` pins the agent to "estimated token budget exhausted" |
| `agentLimits` | none | Per-agent token caps enabling local usage estimates (never provider entitlement); each agent takes `fiveHourTokens` and/or `weeklyTokens` (omit or `0` to disable that window) |
| `claudeSessionDir` | `~/.claude/projects` | Override for the Claude session-JSONL directory scanned for output-token usage |
| `codexDBPath` | `~/.codex/state_5.sqlite` | Override for the Codex SQLite DB queried for per-thread token usage (requires the `sqlite3` CLI) |

An agent is routed per ticket from an `agent:<name>` label, falling back to
`defaultAgent`, then to the `agentPreference` list. Only agents with a built-in
`implement` workflow are dispatchable; `config.json` templates and custom agent names
never make a ticket dispatchable.

A separate top-level `"planning"` block (sibling to `"dispatch"`, not nested
inside it) carries the fleet-scoped [attended mode](#attended-mode-cenci-planning-attended-onoffstatus)
switch:

```json
{
  "planning": {
    "attended": false
  }
}
```

| Key | Default | Purpose |
|-----|---------|---------|
| `attended` | `false` | Fleet-wide narrowing switch: when `true`, suppresses unattended `Refined` planning pickups and autonomous re-plans for every lean-planning repo on this machine (see [Planning pickup and autonomous re-plan](#planning-pickup-and-autonomous-re-plan)); managed via `cenci planning attended on\|off\|status` (see [Attended mode](#attended-mode-cenci-planning-attended-onoffstatus)). **Distinct from** the repo-committed `planning.autonomy` key in each repo's own `.cenci/config.json` — same parent block name, different file, different purpose; each file silently ignores the other's key |

A third top-level `"babysit"` block carries the host's settings for how long a
[`cenci babysit`](#automerge-cenci-babysit) supervisor waits between ticks (#1712). Both keys are
optional, and both are read once when a supervisor starts, so a change takes effect on re-arm
(`cenci babysit stop <pr>`, then arm again, or `cenci babysit reset <pr>`):

```json
{
  "babysit": {
    "maxInterval": "60m",
    "probeInterval": "2m"
  }
}
```

| Key | Default | Purpose |
|-----|---------|---------|
| `maxInterval` | `60m` | Backoff ceiling: the longest a quiet or failing supervisor waits between ticks. A Go duration string of at least `1m` (`"2h"` lets the delay reach 7,200 seconds, `"30m"` caps it at 1,800). A value below the PR's own `babysitInterval` makes that interval the ceiling and logs one `babysit.maxInterval … is below this PR's babysitInterval …` line; an unparseable value or one under `1m` falls back to `60m` with one line naming the key |
| `probeInterval` | `2m` | How often a sleeping supervisor asks GitHub (one `gh api graphql` call) whether the PR's head, check rollup, mergeability or comment count changed, and ends the wait for a full tick when one did. A Go duration string of at least `1m`, or `"off"` for no probe; an unparseable value or one under `1m` turns the probe off with one line naming the key. The probe costs about 30 `gh` calls per supervisor-hour per PR at the default, and `"off"` is the escape hatch. See [Waiting between ticks](docs/babysit.md#waiting-between-ticks-ceiling-probe-and-wake-1712) |

A missing file, block or key keeps the default; a config that cannot be read, is not valid JSON or
has a `babysit` value that is not an object falls back to the `60m` ceiling with the probe off, with
one line on the supervisor's stderr.

### Usage budgets

Each candidate agent must clear a budget gate before it can be dispatched. The limits
and floors are **local estimates** — token counts cenci reads from the agent's own
session data against caps you configure — and never a measure of the provider's
entitlement or remaining quota; an agent with neither a limit nor a floor is
unlimited, so by default nothing here restricts dispatch. A skip from this gate reads
`estimated token budget exhausted`. There are two modes, chosen per agent by whether
`agentLimits` is configured:

- **Estimated usage accounting** (when `agentLimits[agent]` is set) — cenci reads the
  agent's own local session data to compute how much of each rolling window remains:
  Claude from output-token counts in its session JSONL (`claudeSessionDir`), Codex from
  per-thread `tokens_used` in its SQLite DB (`codexDBPath`, via the `sqlite3` CLI). The
  tightest window's headroom (`0.0`–`1.0`) minus the agent's `agentBudgetFloors` value
  is the remaining budget; a positive value passes. Set the floor as a safety margin to
  stop dispatching before the true cap. A missing/unreadable data source is treated as
  the safe direction (no budget) rather than dispatching blind.
- **Static floor** (no `agentLimits[agent]`) — the `agentBudgetFloors` value is used
  directly as the remaining budget, so `0` pins the agent to "estimated token budget exhausted" and any
  positive value lets it dispatch. An agent with neither a limit nor a floor is
  unlimited.

**OpenCode:** no `TokenReader` is wired for OpenCode yet — `buildBudgetProvider`
only builds one for `claude` and `codex`. So once any agent's `agentLimits` is
configured, OpenCode falls into the no-reader path: it uses its
`agentBudgetFloors.opencode` value if set, otherwise it is always `Unlimited`.
Real usage-based accounting for OpenCode is future work. The same gap means
OpenCode is always omitted from the per-agent headroom map, so `cenci
widget-json`'s headroom percentage (see [Budget headroom](#budget-headroom))
never includes it — OpenCode shows no headroom until a provider-specific
reader is added in a future ticket.

### Failure reconciliation

Auto-pickup alone stalls silently on failure: a dispatched session that dies mid-flight
leaves its ticket in `Working`, and pickup requires `Planned`, so the ticket is stranded
forever. Reconciliation is the recovery half — a pass that detects stranded work and
either re-queues or surfaces it.

After a reboot, the daemon can start before tmux. **Automatic recovery waits for a
live configured session** on the repository's tmux server, starting with the first
pass. The `sessionMissingPasses` threshold controls when Watch reports a stall.
A stall describes the repository's missing session. Existing failure and
`Input Needed` labels on GitHub can also reappear in Watch after a restart.

The daemon only repairs tickets assigned solely to the active `gh` login. It
rechecks the issue before each edit and skips it if the read failed, the issue
closed, or the assignees or labels changed. While recovery is on hold, Watch
preserves pending retry state without starting a new grace period. Recovery
resumes on an eligible pass. A missing local plan cannot trigger `plan-invalid`
while a matching worker window is live, a linked PR is open, or Watch cannot
verify the PR inventory.

A `Working` ticket is treated as stranded only when **all** hold: it has no live tmux
window (gone, or `stopped`; or, when the ticket has a recorded sandbox launch, no live
launch — see "Launch-ID liveness" below), no open linked PR,
and that signal has held continuously for `gracePeriod`. A window counts for a ticket unless
it is positively another enrolled repository's (#2053). With no window visible, recovery also
waits while the capacity ledger holds a Herdr Core entry or handoff mark for the ticket, or
the daemon reports owned runs incomplete; a dead recorded launch still recovers. The
reconciler logs `reconcile: recovery deferred for ...`. When it strands:

- **under `retryBudget`** → `Working` → `Planned` plus an attempt comment; the plan file
  still exists, so the ticket re-enters the dispatch queue naturally;
- **at `retryBudget`** → `Working` → `dispatch-failed`, surfaced for a human and never
  touched again.

Only attempt comments posted by the active `gh` login (compared ignoring case), with the
marker outside `>`-quoted lines, count toward `retryBudget` and `oomRetryBudget` (ticket
#868): another user's forged or quoted comment cannot spend either budget, and switching
`gh` accounts starts the count afresh. When a pass has a `Working` ticket but cannot
resolve the active login, it defers every `Working` ticket and reports the error.

**OOM classification (ticket #1291).** Before the budget split, the reconciler asks
whether the kernel's out-of-memory killer ended the session. Each pass it reads the
`oom_kill` counter in `memory.events` of the container the ticket ran in (its recorded
launch container, else the repo's running workload containers), and compares it with a
baseline: the last value seen before the pass that first noticed the ticket dead. A
counter that rose means an OOM death, and the recovery changes in three ways:

- **Separate budget.** The retry is the ordinary `Working` → `Planned` re-queue, but its
  comment carries the `<!-- cenci-dispatch-oom-retry -->` marker, is bounded by
  `oomRetryBudget` (default `3`) and is never charged against `retryBudget`. When
  `oomRetryBudget` is spent the ticket goes to `dispatch-failed` with a comment naming the
  out-of-memory killer and the three remedies: raise `sandbox.memoryLimit`, lower
  `dispatch.concurrencyCap`, or raise `dispatch.memoryHeadroom`. An interrupted resume
  (a plan still at `awaiting-input`) keeps its own recovery whatever the counter says.
- **Backoff.** The recovered ticket waits `oomBackoff` (default `10m`) before dispatch
  picks it up again (pickup rule 7 in [Pickup rules and gates](#pickup-rules-and-gates)),
  so tickets killed together do not relaunch together.
- **Fail open.** An unreadable counter, a missing baseline or a recreated container never
  blocks or defers anything: the ticket recovers on the ordinary budgeted path, and the
  reconciler logs one `reconcile: ` line per unreadable container per pass. Losing OOM
  state can therefore never allow unbounded retries.

Ticket comments never name the container, the runtime or the launch ID. The counter is
per container, so another session's OOM in the same container during the grace window
can be misattributed; `oomRetryBudget` bounds that. See [`watch/docs/dispatch-reconcile.md`](docs/dispatch-reconcile.md#oom-classification-1291)
for the baseline, recreate and backoff rules and their limits.

**Launch-ID liveness (ticket #1292).** "Has no live tmux window" is the fallback rule, not
the whole story. When a `Working` ticket has a *recorded sandbox launch*, the reconciler
asks whether that launch still has a process instead of looking at window names, in two
steps:

- **Recorded launch → probe it.** Any process carrying the launch ID in its container
  means live, whatever the window is named (a session opened by hand with `cn` is no
  longer re-dispatched in parallel); no process means dead, whatever the window says
  (an agent the kernel OOM-killed inside a surviving pane is finally recovered). The
  probe is read-only, bounded, and runs at most once per ticket per pass.
- **No usable recorded launch → the window-name rule, unchanged.** A window named
  `<number>` or `<number>-…` that is not `stopped` is live. A recorded launch that
  fails re-validation (a malformed or incomplete triple) falls back to this rule and
  logs one line naming the ticket, as does a ticket whose pipeline state file cannot be
  read; neither defers the ticket on its own.

Further rules:

- **A failed probe defers, it does not decide.** A probe error or timeout leaves the
  ticket's grace clock untouched and makes no label write, exactly like an unreachable
  daemon snapshot. Unreadable processes beside at least one match still count as live;
  unreadable processes with no match cannot prove death, so they defer.
- **A container that is gone counts as dead.** After a failed probe the reconciler lists
  the runtime's running containers once per pass; a recorded container missing from a
  *successful* listing (removed, or stopped) is dead, while a failed listing defers.
- **Dead in a surviving pane.** When the launch is dead but a window named for the
  ticket is still open, the recovery comment names that window and says its "agent
  process was gone". The reconciler never closes the window or signals anything; the
  finished-ticket window cleanup owns that.
- **The dispatcher clears the record at spawn.** Before it spawns a session for a
  ticket, the dispatcher removes any recorded launch from that ticket's
  `.cenci/pipeline/<id>.json` (other `session` keys are kept), so a freshly dispatched
  session starts on the window-name rule until its own claim records its launch. If the
  clear fails on a readable but corrupt state file, that ticket is skipped for the pass
  (logged); a missing file is not a failure.
- **Where the record comes from.** `cenci pipeline label <id> --transition working` run
  *inside a sandbox* records the launch (ID, container, runtime) from the environment the
  launcher exported. A manually opened session is therefore protected only once its run
  has claimed the ticket through that call; before then, and for any run outside a
  sandbox, the window-name rule applies.
- **Limits.** A process that scrubs its environment (`env -i`) is invisible to the probe
  and reads as dead, the same limit the orphan reaper and `cenci close` have. The
  recorded values live in the repo-mounted state file, so the agent can write them: a
  hostile agent can at most keep its own ticket looking live by recording a long-lived
  process's ID, and every recorded value is re-validated (launch-ID grammar, sandbox
  container name, runtime `docker`/`podman`) before it reaches an exec argument.

**Crashed planning pickup (ticket #828).** A `Working` ticket that still carries
`Refined` with no matched plan file is a crashed *planning*
pickup (`Planned` may or may not also be present — see
[Planning pickup and autonomous
re-plan](#planning-pickup-and-autonomous-re-plan) above), not a crashed
implementation run. Recovering it with the ordinary `Working` → `Planned` retry
above would dead-end it at `plan-invalid` next pass (`Planned` added, still no
plan file). Instead, under `retryBudget` it recovers with only `Working` removed
— no label added — so it returns to plain `Refined` and is re-picked as a
planning candidate next pass. At `retryBudget` it still escalates to
`dispatch-failed` exactly like any other stranded `Working` ticket; only the
retry branch's label payload is stage-aware.

A `Planned` ticket with a verified missing plan becomes `plan-invalid` after
the grace period. A live window or an open linked PR clears the timer.
An unreadable plan or incomplete PR inventory defers the decision. Watch
only logs an orphan `.plans/` file whose ticket is no longer open.

`dispatch-failed` and `plan-invalid` tickets have no tmux window, so the reconciler feeds
the daemon synthetic `failed` entries that the status output and the noctalia/dms widgets
render loud (`failed` outranks every other state). Attempt counts are stored as durable
hidden-marker comments on the ticket, so recovery survives cron invocations and daemon
restarts. A pass never acts blind: if the daemon snapshot or a ticket's attempt count
cannot be read, it defers rather than guess.

**Escalated tickets (ticket #826).** A ticket labeled `Input Needed` (the unattended
planner's escalation label, applied by `cenci pipeline label <id> --transition
input-needed`) is recorded separately and not crash-recovered: it is never retried,
and it is never counted into the `Failed` list above. The only exceptions are the
stray-`Working` cleanup and the plan-driven heal below, both narrow and plan-file-driven.
This is deliberate —
the escalating run stopped cleanly (it is not a stranded/crashed session), so treating
it as a dispatch failure or retrying it would be wrong. The reconciler feeds the
daemon a synthetic `escalated` entry (distinct status from `failed`), which the status
output counts into `StatusSummary.Escalated`, never `StatusSummary.Failed` or
`StatusSummary.NeedInput`.

`Input Needed` is no longer only a reconciler no-op, though (ticket #827): it is also
now a *dispatch* input. The reconciler's own handling above is unchanged — it still
never crash-recovers an `Input Needed` ticket — but each dispatch pass separately probes it
for a human answer and auto-resumes it once one arrives; see [Escalation
auto-resume](#escalation-auto-resume) above.

**Plan-driven heal (ticket #926).** A ready plan on disk with the wrong board labels is
healed from the plan file rather than left stranded. Three shapes are healed. Two
converge to `Planned`:
a `Refined` ticket with neither `Planned` nor `Working` whose matched plan reads
`status: planned` gets `+Planned`; an `Input Needed` ticket whose matched plan reads
`status: planned` (a stale escalation left when the draft's promoting `mv` had in fact
landed) gets `+Planned`, with `Working` and `Input Needed` removed. That `Input Needed`
heal is skipped when the ticket's recorded pipeline stage is `waiting_for_plan_approval`
or later (#1639: an unattended review-stage stop; #2044: an unattended gate stop). Both
also read `planned` and must keep `Input Needed`; an unreadable stage defers the heal.
Below that stage it is also skipped when the plan's
[authorization](#plan-authorization) would let dispatch launch the plan again (#2081),
because healing it would relaunch a stopped run; an unreadable authorization record defers
the heal.
The third (#1241)
converges to the escalated state: a `Planned` ticket with neither `Working` nor
`Input Needed` whose matched plan reads `status: awaiting-input` gets `+Input Needed`
(`Planned` kept) and rejoins the escalated view and auto-resume. All three use the same
never-act-blind guards as the failure path (verified plan inventory, readable daemon
snapshot, complete open-PR probe, no live window, no open PR, elapsed `gracePeriod`),
post a marked comment that never counts as a dispatch attempt, and do not consume
`retryBudget`. A `Refined` + `Working` ticket keeps the budgeted failure path above, a
`Planned` + `Working` ticket with an `awaiting-input` plan keeps the budgeted
interrupted-resume path, and an `Input Needed` ticket whose plan reads `awaiting-input`
is untouched. See
[`docs/dispatch-reconcile.md`](docs/dispatch-reconcile.md#plan-driven-heal-ticket-926).

Run it two ways:

```bash
# Cron path: one recovery pass per invocation
cenci dispatch --reconcile

# Daemon-embedded: set dispatch.daemonInterval and the daemon runs the combined
# dispatch + reconcile loop itself, on that interval
```

> **Run recovery on the host that stores the plans.** The explicit
> `cenci dispatch --reconcile` command, including cron invocations, runs independently
> of the daemon's session and assignee checks. Two hosts with live sessions sharing
> one GitHub account can still mistake each other's local plans for missing files
> and mark a ticket `plan-invalid` after the grace period.

**Corrupt reconciliation state (ticket #883).** Reconciliation's grace-observation and
apply-retry-counter state lives at
`$XDG_STATE_HOME/cenci/reconcile.json` (falling back to `$HOME/.local/state/cenci/reconcile.json`
when `XDG_STATE_HOME` is unset or not an absolute path). It is safety state, not disposable
cache — resetting it resets every ticket's grace clock and apply-retry budget, which can
trigger premature or indefinitely repeated recovery decisions. When neither `XDG_STATE_HOME`
nor `HOME` is an absolute path the location cannot be resolved, and that is a hold too — the
reconcile pass holds with `last_error` `reconcile_state_unreadable`, exactly as for an
unreadable file below, and never reads or writes a state file relative to the daemon's
working directory.

Every save is crash-safe: a same-directory randomized temp file is written, fsynced, and
atomically renamed over the final path (fsyncing the directory too), so a crash mid-save
always leaves either the previous complete state or the new complete state, never
truncated JSON.

Any non-absence read failure — unreadable (permission/IO), malformed/truncated JSON,
unknown/unsupported schema version, or integrity-invalid (empty ticket key, zero-value
observation timestamp, or a negative apply-failures counter) — holds the **entire
reconcile pass**: no GitHub label edits or comments are applied, the corrupt file is
never overwritten by a later save in the same pass, `last_error` reads
`reconcile_state_unreadable`, and the failed/escalated badges from the last successful
pass are retained rather than cleared (a held reconciler must never render as "all
healthy" in `cenci status`/waybar/noctalia). A missing state file is **not** corruption —
it is valid empty initial state, so a first run still reconciles normally. The **dispatch
pass continues independently**: reconciliation's hold never blocks new ticket pickup.

**Manual recovery:** inspect `reconcile.json`, then either restore a known-good backup or
delete the file. Deleting it resets grace clocks and apply-retry counters, but durable
attempt counts survive as hidden-marker ticket comments, so the retry budget itself is
not lost. `cenci dispatch --reconcile` exits nonzero the entire time the hold is active.

## Closing agent windows (`cenci close`)

`cenci close` closes the tmux windows of a ticket, described first, and stops its
finished [Herdr runs](#herdr-runs). External tools that clean up finished agent windows (for example a kanban board's
"column cleanup" hook) need to kill the *exact* tmux window an agent is running in —
not just a same-named window in whatever session the caller happens to be in. A
bare `tmux kill-window -t =<window-name>` only resolves within the caller's own
tmux session, so it silently no-ops against windows running elsewhere, or — if you
run one tool instance per session — ends up reaping only that instance's own
session's windows instead of the intended target.

`cenci close` fixes this by resolving the target from the daemon's live window
registry instead of guessing a tmux target:

```bash
# Close every window for ticket 42 (matches "42" or "42-<skill>"), skipping any
# that are currently running or waiting for input
cenci close 42

# Close a free-text/slug window by its exact name
cenci close add-dark-mode-toggle

# Preview what would happen without killing anything
cenci close 42 --dry-run

# Close running/need-input windows and Herdr runs that are not idle too.
# This ends agents that are still working, and their unsent work is lost.
cenci close 42 --force
```

Behavior:
- Reads a single snapshot from the daemon; if the daemon is unreachable, it exits 1
  and kills nothing (fail-safe).
- Carries the snapshot's stable `pane_id` (`%N`) through process shutdown and
  window termination, including deferred closes and babysit retries. Renumbering
  windows or reusing an index cannot redirect a close to another agent. The
  pending-close message and daemon registry retain that same identity;
  `session` and `window_index` remain display locations. Missing or malformed
  identity fails closed with a diagnostic (exit 1 for `cenci close`, a logged
  rejection for pending-close registrations). Upgrade both the daemon and
  `cenci close` clients, restart the daemon, and retry using a fresh snapshot;
  older direct-close clients still use indexes even with an upgraded daemon.
  `--force` cannot bypass this
  identity requirement; `--dry-run` never registers or kills a window.
- Closes, deferred closes and the automatic finished-ticket cleanup act on the
  window's own recorded tmux server (its `socket`), never on a same-numbered pane
  (`%N`) of another tmux server. A window with no recorded socket is closed on the
  default server, as before.
- A numeric target matches every window named exactly that number or prefixed
  `<number>-` (e.g. `42` matches `42` and `42-refine`, but not `420-anything`).
  A non-numeric target matches windows by exact name.
- Windows whose status is `running` or `need-input` are skipped (and reported)
  unless `--force` is given. The daemon remembers the skip and closes the window
  itself once it observes that session end, so a caller never needs to retry —
  no second `cenci close` invocation is required.
- Windows whose ticket is still owned by a live `cenci babysit` supervisor whose
  PR's CI is not green are skipped too, again unless `--force` is given:

  ```
  skip 782-implement (main:3): babysit supervising PR #790, CI not green — will close once CI passes (or use --force now)
  ```

  This covers the window `/cenci:implement` leaves behind — Phase 9 arms the
  supervisor *before* relabeling the ticket to `In Review` (which fires a
  board's cleanup hook), so the guard is already live before the label swap
  can move the card, and the session is already idle while CI is still
  running. The daemon applies the same guard to a deferred pending-close,
  re-checking it on its sweep instead of killing at session end, and closes
  the window on its own once the guard clears.
- No matching window or Herdr run is not an error — it exits 0 with no output, so
  it's safe to run unconditionally after a window may already be gone.

Caveats on the babysit guard for tmux windows:
- The guard is default-deny: a close is allowed only once CI reads fully
  green. Any other verdict — failing, pending, unknown, or "never polled" —
  blocks, subject to the settle-grace escape below.
- It reads `cenci babysit`'s state files (`$XDG_STATE_HOME/cenci/babysit`) and
  makes **no** network calls — a board refresh may run `cenci close` constantly.
  That state is refreshed once per supervision interval (default `15m`), so a
  window can stay closable-but-open for up to one interval after CI turns green.
- Every *state-file* read failure (no state directory, unreadable or corrupt
  file) fails *open*: the window closes. The one exception is a *refused* state
  file (a symlink, another user's, group- or other-writable or over 4 MiB, #1985):
  it may belong to a live supervisor, so it holds every ticket's close with
  `babysit state refused: ... remove it by hand` (no path; `cenci babysit list`
  names the file on stderr) until you remove it; its skip line ends `use --force to close it now`
  (no promise of a later close), and `--force` bypasses it. A
  readable state that blocks the ticket is still the reason shown. A machine that never runs
  `cenci babysit` behaves exactly as it did before. This is distinct from a
  *live* supervisor recording CI status `unknown` in the state file — because
  the PR has zero checks configured yet, because the supervisor's own
  `gh pr view`/`gh pr checks` call is genuinely failing (not a benign "checks
  still pending" or "no checks reported" shape), or because the checks that do
  exist are all in an unusable bucket (`cancel`, an empty bucket string, or a
  value the guard doesn't recognize). All three causes hold the window closed
  for up to `checksSettleGrace` (10 minutes) from when `unknown` was first
  observed for the current commit — not unbounded — after which the guard
  stops blocking even if the supervisor's polls keep failing, so a lost
  network connection, bad `gh` auth, or a stray unrecognized check bucket
  cannot wedge the window open forever with no self-heal. The unusable-bucket
  cause is new behavior: such a PR used to read as green and close
  immediately, and now instead blocks for up to that same 10-minute window.
  Use `cenci close --force` to close anyway, or `cenci babysit stop <pr>` to
  stop the supervisor sooner.
- `cenci close` scopes the match to the current checkout's repo root, but the
  daemon's deferred re-check has no repo context (a registered pending-close
  carries none) and matches on ticket number alone. Two repos babysitting PRs
  that close the same issue number concurrently cross-match; the only effect is
  a window staying open longer, and `--force` overrides.
- Arming from inside a sandboxed `/cenci:implement` run forwards to the host
  daemon instead of forking a supervisor locally; since #1786 the daemon
  answers `confirmed` only after the spawned supervisor has recorded itself as
  the PR's owner (see the arm outcomes above), no longer as soon as the
  host-side process has started. The arming child writes the `arming` state
  file the close guard reads, with the PR's closing issues, before it starts
  that supervisor, so `confirmed` never precedes the file. The one residual gap
  is best-effort: when the arming child's own `gh pr view` fails it still writes
  the file but without the closing issues (and says `could not resolve closing
  issues yet` on its stderr), so the guard joins on the ticket only from the
  supervisor's first tick.

This is the recommended cleanup command for any tool driving cenci-managed
agents, e.g. a kanban board's column-cleanup hook:

```yaml
cleanup: 'cenci close {number}'
```

### Herdr runs

After the tmux windows, `cenci close` handles the Herdr runs recorded by
[`cenci run`](#tracked-launches-on-herdr-core). It reads the launch records, so a
run is found even when the daemon publishes no row for it.

- **Which runs.** Only those of the repository that contains the working
  directory, found from its GitHub `origin`: issue numbers repeat across
  repositories. A number matches every workflow recorded under it (for a pull
  request workflow, the pull request number), **including runs you started
  yourself with `cenci run`**; any other target matches the exact
  terminal name. Outside a repository nothing is stopped, and the matching runs
  of every repository are reported with their handles. A record from an older
  release has no handle, because `cenci runs stop` refuses it, so its line names
  `cenci runs ls`. A record that cannot be read there may be the run asked for,
  so a target that starts with a number also gets one `unverified unknown run`
  line. Outside a repository means git confirms there is none, or no GitHub
  `origin`. When git cannot read it, no Herdr run is stopped either, and the
  matching runs are listed the same way, with git's failure on stderr. That
  failure alone does not make the command exit 1: the exit codes below apply.
  With no matching run, nothing is printed about it.
- **What is stopped.** A verified run whose published status is `turn complete`,
  `workflow complete`, `interrupted` or `failed`, with no babysit supervisor on
  it. The stop is the one `cenci runs stop` makes, which re-reads the terminal's
  identity right before the kill. The status and babysit checks run before the
  stop and, without `--force`, again after the stop's slower probes, just before
  that last identity read. The published status can be up to 60 seconds old, so
  without `--force` that read must also find the terminal reporting `done`,
  `idle` or `error` to Herdr Core, with its helper records readable and none
  busy. A run whose last turn ended in an error (published as `failed`) is
  therefore closed. Anything else keeps the run: `working`, `blocked`, an unknown
  or unreadable status, or no status at all, so a run whose program never reports
  to Core is kept without `--force`. `closed` is printed only once the exit is
  proven, after a wait of at most 10 seconds.
- **Babysit.** A pull request run is held by any live supervisor of that pull
  request. An issue run is held by a supervisor, of any checkout, whose pull
  request closes the issue and is not green. A babysit state that cannot be read
  makes the run `unverified`; `cenci babysit list` shows the state.
- **`--force` ends an agent that is still working, and its unsent work is
  lost.** It skips the status guard, the babysit guard and the `done`, `idle` or
  `error` check, for every matching run, the ones you started yourself included. It
  never overrides an identity check.
- **`--dry-run`** prints the same lines with `would be` before the outcome, stops
  nothing and exits 0. It applies the published status and babysit guards but not
  the `done`, `idle` or `error` check, so a run can preview as `would be closed`
  and still be `retained` by a real run: one that resumed work or reports nothing.
- **Pipeline state files** are never read as proof that a run may be closed.

Each matching run gets one line:

```
closed 42-implement-1a2b3c4d (t7): the run's terminal was stopped and its exit is proven; still listed, remove it with herdr-core rm t7
retained 42-refine-1a2b3c4d (t9): the run is waiting for input — cenci runs stop 0123456789abcdef, or use --force
unverified 42-ci-repair: <reason> — cenci runs ls
```

| Outcome | Meaning | What the line names |
|---|---|---|
| `closed` | the exit is proven, by this command or before it | `herdr-core rm <address>` while the terminal is still listed |
| `retained` | left open on purpose: busy, not reporting `done`, `idle` or `error` to Core, of unknown status or with no published status, under babysit, still starting, a kept shell, or run from outside a repository | `cenci runs stop <handle>`, with `--force` when it would help. A kept shell's line names its handle without that command: end one running another process by hand; one with no agent process may still be starting, so run `cenci close` again and end it by hand only if it stays that way |
| `unverified` | the run's identity or exit is not proven, for example Core is unreachable, a record cannot be read or an older release wrote it | `cenci runs stop <handle>`, or `cenci runs ls` when there is no handle: an older release's record, a record that cannot be read or changed during the check, or a published row with no readable record (also outside a repository) |

`cenci runs stop` refuses a run with no confirmed terminal, and every run while
any record cannot be read. The line then names the command with what it waits
for: `once the run has a confirmed terminal`, `once the unreadable record is
repaired or removed`, or both.

**Exit codes.** A real run that leaves a matching Herdr run `retained` or
`unverified` exits 1 and ends with `cenci close: <n> Herdr runs left open` on
stderr. An unreachable daemon exits 1 and stops nothing, tmux or Herdr, with or
without `--force`. A record store that cannot be read at all exits 1 too.
Nothing retries a busy Herdr run yet, unlike a busy tmux window: run
`cenci close` again once it has finished. A run that will not report `done` or
`idle` stays `retained` until you end it yourself, for example with
`cenci runs stop <handle>`, which does not make that check.

**What stays listed.** cenci never removes a terminal from Herdr's list: a
stopped or ended run's terminal stays there, on the phone too, until you run
`herdr-core rm <address>`. An ended run whose terminal is gone prints nothing.
An older release's ended run prints nothing only when Core says its terminal is
absent; otherwise it is `closed` with its address and no `rm` command, because
the address may now name another terminal.
The launch record is kept until a later launch or lookup replaces or deletes it.

The records live on the host, so run this from a host shell: inside a sandbox a
published run is reported `unverified`, with no record. Checking a matching run
can start a stopped Core, as `cenci runs ls` does.

### Automatic cleanup of finished tickets

The daemon also closes the windows of finished tickets on its own, so a window does
not linger when no board is running a `cleanup:` hook. The pass runs on its own timer,
`-window-cleanup-interval` (default `2m`; `0` or any non-positive value disables it),
and never on the 1-second sweep, because it reads GitHub.

It is additive to a board's `cleanup: 'cenci close {number}'` hook: both paths use the
same guards and both are idempotent, so whichever fires first closes the window and the
other finds nothing to do.

A ticket counts as *finished* when its issue is closed, or when the issue is still open
but has a closing PR merged into the default branch after the issue's last reopen (the
verdict comes from `internal/ticketstate`). An open issue whose merged closing PRs do
not qualify, or cannot be checked, reads as `Unknown`. An `Unknown` verdict or a read
error counts as *not* finished.

Only windows whose name starts with a ticket number are considered. Before each kill the
daemon re-checks, on its event loop, that the window is still the one that was evaluated
and:
- never closes a window whose status is `running` or `need-input`;
- holds the window while a `cenci babysit` supervisor owns the ticket (the same guard
  as `cenci close`).

The pass is fail-open: a failed read, a repo that cannot be resolved, a malformed
`.cenci/config.json`, or an unknown verdict closes nothing for that scope. Each is
logged.

To opt a repo out, set this in its `.cenci/config.json`; the pass then makes no GitHub
reads for that repo's windows:

```json
{ "windowCleanup": { "enabled": false } }
```

The config is read from the checkout the window was launched in (recorded by `cenci run`
as the `@cenci-repo-dir` window option).

The same pass also reads the tickets of Herdr runs whose turn is complete. When one is
*finished*, the run's `owned_status` becomes `workflow complete`, which can lag by one
`-window-cleanup-interval`. This read closes nothing and removes nothing.
`windowCleanup.enabled: false` does not stop it; `-window-cleanup-interval 0` does.

The kill targets the window's tracked tmux pane id (`%N`), not `session:index`, because
it runs after the close grace wait; renumbering or index reuse in between cannot
redirect it to another window.

#### Retained windows after SessionEnd or a restart

A window can outlive the session that launched it: when the agent exits, tmux keeps the
dead pane (`remain-on-exit`), the `SessionEnd` hook deletes the session, and the pass above
no longer sees a tracked window. A daemon restart loses the tracked windows the same way.
So each pass also reads tmux's own window inventory, independently of agent-session
tracking, on the daemon's own tmux server and on every socket a tracked session recorded, and treats
a window as a candidate when:
- its name starts with a ticket number, by the same rule as above;
- `@cenci-repo-dir` is set;
- every one of its panes is dead (`pane_dead`), so a live agent is never a candidate;
- no tracked session owns one of its panes (a window that is both tracked and in the
  inventory is closed once, by the tracked path).

A retained window goes through the same evaluation as a tracked one, so it is closed only
on a terminal verdict: the ticket is *finished*. A clean session end is not evidence that
the work is done, so an open PR, an unfinished issue, an `Unknown` verdict, a read error
and an opted-out repo all keep the window. Live windows, windows whose name is not a
ticket number (a legacy prose slug such as `pr-1455-has-failing-ci-checks`, older than the
`<PR>-ci-repair` naming) and windows with no `@cenci-repo-dir` are kept too, because the
daemon cannot tell what they belong to. A window with a malformed or ambiguous inventory
row is kept and the row is logged.

Having no session is never a reason to hold a window, but the babysit guard still applies.
The kill is by the window's lowest pane id (`%N`) on its own socket, and the window is
re-read from tmux twice, right before the process cleanup and again right before
`kill-window`: a respawned pane, a rename, a changed `@cenci-repo-dir` or any other
difference keeps the window open and is logged. A dead pane of the host is never sent a
signal (its recorded `pane_pid` is stale and may have been reused; the skip is logged), while
a dead sandbox pane still gets the launch-ID kill.

Limitations:
- Windows launched before `@cenci-repo-dir` was recorded (or where recording it failed)
  are skipped.
- After a daemon restart a still-running window is not tracked again until its next hook
  event, so it is not a tracked candidate until then (see
  [Daemon restart](#daemon-restart)); a retained window with all panes dead is found from
  tmux at once. Only the daemon's own server and the sockets of tracked sessions are read,
  so a retained window on another socket waits until a session records that socket. The
  daemon's own (`""`) server is the first field of its `$TMUX` when set (a daemon started
  from a pane of another tmux server is on that server), else `<trusted dir>/default`; a
  session that records that socket is on the same server and it is read once, not as a
  second socket. Any other recorded socket, the real default server's path included while
  the daemon is on another server, is a different server and is read on its own. When
  `$TMUX` does not name the server and the trusted socket directory cannot be resolved
  (for example a `TMUX_TMPDIR` that does not exist), the path cannot be folded: each pass
  logs `tmux socket directory unresolved`, and a window of a tracked session is kept
  open rather than risk a second kill.
- The repo is identified from the checkout's `origin` remote. A fork checkout looks the
  ticket number up in the fork, not the upstream.

### Automatic worktree cleanup

The daemon also reclaims the disk of finished and stale `.worktrees/*` checkouts, so they
do not pile up when nobody runs `/cenci:sync` or `cenci worktrees prune`. The pass runs on
its own timer, `-worktree-cleanup-interval` (default `10m`; `0` or any non-positive value
disables it), never on the 1-second sweep, because it reads GitHub and runs git. At most
one pass is in flight, and the git and GitHub work runs off the daemon's event loop. Each
step of a pass is bounded at 5 minutes; on expiry the rest of the step is skipped and
logged.

A worktree is removed when it is either:
- *finished*: its ticket's issue is closed, or its closing PR was merged (or closed
  unmerged), and the worktree has been idle for at least 1 hour, has a clean tree and
  holds no unpushed work (the verdict comes from `internal/worktreeclean`, which is also
  behind [`cenci worktrees`](#manual-worktree-cleanup-cenci-worktrees)); or
- *stale*: it has been idle for longer than `staleAfter` (default `7d`) and holds no
  uncommitted, untracked or unpushed work.

Every doubt keeps the worktree. A worktree is kept while a tmux window runs in it (by
ticket name or by pane directory), while the daemon reports its ticket `running` or
`need-input`, while a `cenci babysit` supervisor owns its ticket, while its pipeline
state is mid-stage, while it is locked, and while a Herdr run may be working on its
ticket (below). The daemon state and the babysit check are re-run on the loop right before
the removal step starts; immediately before each removal the Herdr run records, tmux
windows and pane directories are read again and the worktree is re-judged with strict
guards.

##### Herdr runs

A [tracked run on Herdr Core](#tracked-launches-on-herdr-core) keeps its ticket's
worktree until the run is proven exited. A finished turn, `workflow complete`, an idle
shell, a closed viewer or an unreachable Core frees nothing. The run records are read
directly, so this also holds for `cenci worktrees prune` with the daemon down. The
worktree is reported as `in use`, with the run behind it, for example
`in use (implement run on #42; see cenci runs ls)`. `cenci worktrees prune` prints that
on the worktree's line, and the daemon logs it without `-verbose`, once while it lasts.

A finished terminal that Core still lists no longer holds its worktree once the exit is
proven. The daemon keeps publishing the run's row, so status still shows how the run
ended, but the row holds nothing when the record that proved the exit names that same
terminal (name and address). The row still holds while it is `running` or `need-input`,
until the daemon updates it, and any other row does: a newer run of the ticket, a row
with no matching record or a row with no address. `herdr-core rm <address>` only removes
the terminal from Core's list. See
[degraded cases and recovery](docs/herdr-observation.md#degraded-cases-and-recovery).

- A `refine` or `implement` run holds the worktrees of its issue number, also when
  another repository has the same number.
- A `ci-repair`, `merge-repair` or `babysit-review` run holds the worktrees of the issues
  its pull request may close, according to babysit state. When no state says what it
  closes, it holds every ticketed worktree, in every repository.
- A run recorded by an older release (record schema 1 or 2) holds the worktrees of its
  issue number until no process in its recorded container carries its launch ID, or the
  container is not running. A container or process listing that cannot be read keeps the
  hold. `cenci runs ls` lists it as `unknown` with the older-release reason. Such a
  record that was never confirmed names no container, so it holds until a later
  `cenci run` of the same ticket and workflow proves it exited and replaces it.

To opt a repo out, or to change the stale threshold, set this in its `.cenci/config.json`:

```json
{ "worktreeCleanup": { "enabled": false, "staleAfter": "14d" } }
```

`enabled: false` means no GitHub reads and no removals for that repo in the automatic
pass (the manual `cenci worktrees` commands still work there). `staleAfter` is a positive
Go duration (`"36h"`) or whole days (`"7d"`). A malformed block, including a
non-positive `staleAfter`, skips that repo for the pass and is logged; other repos still
run. It is never swapped for the default.

#### Which repos are covered

The daemon keeps a registry of repos at `$XDG_STATE_HOME/cenci/worktree-repos.json`
(falling back to `~/.local/state/cenci/worktree-repos.json`, also when `$XDG_STATE_HOME` is
relative), so a repo stays covered after its windows close and across daemon restarts. Each pass adds:
- every `dispatch.repos[].dir` from the user config (`$XDG_CONFIG_HOME/cenci/config.json`);
- the checkout of every tracked window, from its `@cenci-repo-dir` window option.

A candidate is registered, as its main-checkout root, only after it passes the same
`origin`-based resolution the window-cleanup pass uses. Entries are validated again each
time they are read back from disk, and an entry is dropped only when its directory no
longer exists.

#### Logging

Every removal is logged, regardless of `-v`, with its reason and the bytes freed:

```
worktree-cleanup: removed "/path/to/repo/.worktrees/42-add-thing": finished, freed 183402496 bytes
```

The reason is `finished` or `stale`. A worktree kept by policy (dirty, recently active,
open ticket) is logged only with `-v`; one kept because a read failed (git inspection,
in-use check, pipeline state), and every skipped repo and malformed config, is always
logged. A worktree kept by a Herdr run is logged without `-v`, and again only when the run
behind it changes or the hold comes back after a finished pass that did not see it (one that
skipped the repo included). Every line starts with
`worktree-cleanup:`, and none includes a remote URL.

#### Fail-closed behavior

The "is anything using this worktree" check reads the Herdr run records and the live tmux
window list. The pass removes nothing, and logs `worktree-cleanup: in-use status unknown,
keeping every worktree this pass`, when:
- the daemon runs inside the sandbox (`CENCI_SANDBOX=1`), where the host's tmux windows
  cannot be read; or
- tmux cannot be read for any reason other than `no server running` (a missing binary
  and a timeout included), or a pane reports an empty, relative or unclean directory.
  Only `no server running` is benign: with no tmux server there are no windows to
  protect; or
- the Herdr run records cannot be read: the store, any one record, or a record that
  changed while it was checked.

#### Limitations

- A Herdr run is matched to a worktree by ticket number, never by directory. A run
  started from inside a worktree with no ticket number is not tied to it.
- An agent running in a window that is not named for a ticket is covered only by the
  1-hour grace and the pane-directory check. A long-idle agent working in a worktree of
  an already finished ticket, from a window with no recognizable name or a different
  working directory, is not protected beyond that.
- A worktree with a submodule, or in a repo that configures a clean or process filter,
  is never reclaimed (#1264).
- A repo whose checkout has no parseable `origin` remote is skipped and logged.
- A daemon killed in the middle of a removal can leave a leftover git admin entry for
  the half-removed worktree; later passes keep it rather than guess.

### Manual worktree cleanup (`cenci worktrees`)

`cenci worktrees` is the manual front end of the same classification, for the repo that
contains the current directory. `/cenci:sync` remains the manual fallback inside an agent
session, and removes worktrees only through
`cenci worktrees prune --keep-other-environment`; the daemon pass above normally makes both
unnecessary.

A sync therefore reclaims every finished or stale local worktree, not only those on
`[gone]` branches. It does so even when `worktreeCleanup.enabled` is `false`: that key
only switches off the daemon's pass, and `cenci worktrees prune` prints a note and
carries on.

- A stale worktree (idle past `staleAfter`, nothing unsaved) is removed with its branch
  kept.
- A finished worktree (issue closed, or PR merged or closed) is removed after one hour
  without activity, when its tree is clean and its HEAD is pushed or, for a merged PR,
  covered by the PR's merged head. Its local branch is then deleted, `[gone]` or not, if
  the tip has not moved.

Git-ignored files, such as local settings and build output, are deleted with the worktree
and never count as activity. A worktree with modified, untracked or unpushed work, or a
locked one, is kept. A person counts as using a worktree only through a tmux pane inside
it (ticket windows, Herdr runs and babysit supervisors also hold it). Work in an editor or
a shell outside tmux is protected only by the clean-tree check and the idle time: one hour
for a finished worktree, `staleAfter` for a stale one.

```bash
cenci worktrees ls                # every worktree with its verdict, reason and size
cenci worktrees prune             # remove the finished and stale worktrees
cenci worktrees prune --dry-run   # print what prune would remove, change nothing
cenci worktrees prune --keep-other-environment   # the same, but keep the other environment's worktrees
```

- `ls` prints `NAME`, `VERDICT` (`finished`, `stale` or `keep`), `REASON` (the keep
  reason, such as `dirty`, `unpushed`, `recently active`, `in use`, `babysit armed`) and
  `SIZE`, judged exactly as `prune` would judge it, and changes nothing.
- `prune` classifies every worktree, then, right before each removal, reads the live state
  again and re-judges it with the in-use and babysit guards. It prints
  `removed <name>: <finished|stale>, freed <size> (<n> bytes)` or `kept <name>: <reason>`.
- `--dry-run` prints `would remove <name>: ...` or `keep <name>: ...` lines and removes
  nothing.
- `--keep-other-environment` (`prune` only, also with `--dry-run`) keeps every worktree
  registered in the other environment (created in the sandbox and seen from the host, or
  the reverse), even a finished or stale one, as
  `kept <name>: registered in the other environment (host or sandbox)`. `/cenci:sync` always
  passes it. Without it, `prune` and the daemon pass judge such a worktree like a local one
  when its directory is present here, and may remove it. One whose directory is not present
  here is always kept, as `unmapped`.
- `ls` does not accept `--keep-other-environment`. To preview what a sync would remove,
  run `cenci worktrees prune --dry-run --keep-other-environment`.
- Unlike the daemon pass, the manual commands run even when `worktreeCleanup.enabled` is
  `false` (they print a note), but a malformed `worktreeCleanup` block is an error.
- A [Herdr run](#herdr-runs) not proven exited keeps its ticket's worktree, with or
  without the daemon. The `kept` and `keep` lines name the run; `cenci runs ls` shows it.
  After a proven exit, the daemon's row of that run can hold the worktree only while it is
  `running` or `need-input`, or when it does not match that terminal's record
  (see [Herdr runs](#herdr-runs)).
- When tmux cannot be read (including inside the sandbox) or a Herdr run record cannot be
  read, `prune` keeps every worktree as `in-use status unknown`; `ls` and `--dry-run`
  still show the real verdict, marked
  `(in-use status unknown: prune will keep it here)`.
- Exit code: `0` on success, `1` on a runtime failure, a removal error, a half-done
  removal or an interrupt, and `2` on a usage error.

### Automerge (`cenci babysit`)

> Turning this on, and what it combines with: [The autonomous
> loop](../docs/autonomous-loop.md). This section is the exhaustive condition
> reference.

The same `cenci babysit` supervisor that watches CI and review feedback can also
merge a PR itself, once every one of these holds on a given tick:

Arming requires the agent to have the built-in `babysit-attention`, `babysit-review`
and `ci-repair` workflows, since those are what the supervisor launches (it no longer
launches the interactive `address-review`); an agent
without them (OpenCode, or any custom agent) is refused before any state is written,
with exit code 2 from `cenci babysit` and a nack from the host daemon for a forwarded
request. `merge-repair` is not required: it stays pinned to Claude.

Arming (`cenci babysit <pr> --agent <agent>`) records a launch backend and start
directory (`git rev-parse --show-toplevel`, or `--dir`) in the state file *before*
the first poll. From a tmux pane, or with `--session`, it records tmux and that
session; otherwise it records Herdr Core, so no tmux is needed (#1682).
`--backend herdr|tmux` picks explicitly. A Core-armed supervisor starts `ci-repair`,
`merge-repair`, `babysit-review` and `babysit-attention` on Herdr Core, the last one
once per hold episode; see
[Launch target](docs/babysit.md#launch-target-1711). With tmux, every later
`ci-repair`/`merge-repair`/`babysit-attention`/
`babysit-review` launch targets that recorded session explicitly, rather than
whatever tmux pane happens to be live by the time a much-later tick actually
fires; if the recorded session is gone, the launch fails loudly (retried next
tick) instead of silently falling back to another session or creating one.
The detached supervisor's
stdout/stderr are written to a `0600` append-mode log file under the state
directory (one per repo/PR, printed on arming), so a failed repair launch is
readable there instead of being silently discarded.

Arming also records the tmux server socket that session lives on (ticket #1431) as
`launchSocket`, beside `launchSession`. `cenci babysit` takes `--tmux-socket <path>`
for it (the same shape check as `cenci run`; a bad value exits `2`). Without the flag
the recorded socket is the first field of `$TMUX` when the session was resolved from
the arming pane, and empty when `--session` was passed explicitly, since nothing then
says which server holds it. The deferred launch probes `has-session` on that socket
and starts `cenci run ... --session <name> --tmux-socket <path>`, so the window is
created on the server the session was found on; so do the `ci-repair`/`merge-repair`
live-worker probes. A state file without `launchSocket` (armed before this change, or
an empty recorded socket) keeps probing bare `tmux` and passes no flag. A recorded
socket that fails the shape or trusted-directory check fails the launch with an error:
it never falls back to the default server, `cenci run` is not called and no attempt is
spent. A recorded session (or the server on its socket) that is gone is bounded rather than
retried forever: after 3 consecutive failed launches the supervisor holds as `needs-input`
with the reason `launch target missing`, moves to the repo's enrolled session when that one
is live on the dedicated socket, and resumes by itself when its own session returns. See
[Launch target](docs/babysit.md#launch-target-1711) for the mechanics and `cenci babysit
reset <pr> --session <name> --tmux-socket <path>` for the manual recovery.

CI repair launches as `cenci run ci-repair "<PR> PR #<PR> (<branch>) has failing CI
checks: …"`: the leading PR number names the window `<PR>-ci-repair`, which the
supervisor's liveness probe and the daemon's window cleanup both match on. The built-in
template is one-shot (Claude `--print --output-format stream-json --verbose`, or `codex
exec --json`, both under `cenci format-stream`), so the worker exits when the repair ends
and the window closes with it. A live `<PR>-ci-repair`, `<PR>-merge-repair` or `<PR>-babysit-review` pane
of this repository in the recorded session (one pane inventory per tick, matched on its
`@cenci-repo-dir`) suppresses another launch without consuming an attempt, and so does a live
human-launched `<PR>-address-review` pane (it never exits by itself, so the hold note says to
close it once its edits are preserved). An unreadable pane inventory,
or a recorded session that no longer exists, fails the tick without launching. An ended
worker (dead pane or no window) is retried at the same head until the budget is used.
A `cenci run` exit status 3 (window spawned, post-spawn setup failed) counts as a
dispatched attempt, and on Herdr Core a `babysit-attention` launch that exits 3 counts as
sent. Every one of these launches (`ci-repair`, `merge-repair` and
`babysit-review`, not `babysit-attention`) first reserves a slot against `dispatch.concurrencyCap`
in the shared admission ledger (see [Shared worker limit](#shared-worker-limit-and-the-admission-ledger)):
with the host full, or the ledger, the limits or the daemon snapshot unreadable, the
supervisor prints the reason (`concurrency cap reached`, `capacity ledger unreadable: <path>:
<reason>`, …), opens no window, spends no attempt and retries on the next poll. Details:
`watch/docs/babysit.md`.

Running `cenci babysit` from inside a `cenci sandbox`-launched
container (`CENCI_SANDBOX=1`) never supervises locally — the container has no host
tmux to arm against. Instead it forwards the request to the host daemon over the
event socket (#1786). The daemon writes the supervision record first, starts the
supervisor, waits up to 4s for it to confirm that it owns the PR, and replies within
the 5s deadline. The client reports one of five outcomes:

- **`confirmed`** — the supervisor recorded itself owner on the host. Only this
  prints `…the supervisor now runs on the host`.
- **`duplicate`** — a live confirmed supervisor already holds the PR; nothing was
  started. An error starting `supervisor already running for PR #`.
- **`pending`** — the supervisor had not confirmed within the budget, another arm of
  the PR is in flight, or an older daemon acknowledged without an outcome. The arm
  stays in flight on the host, so a repeated request starts no second one.
- **`unknown`** — no usable reply: silence, a write failure, an undecodable or
  contradictory reply, or the daemon closing after it read the request.
- **`refused`** — the host rejected the request, the spawned process exited before it
  confirmed, or the record was unreadable, moved on or stopped; the reason is relayed
  verbatim as `not armed: <reason>`.

`pending` and `unknown` print `arm status unknown: …; check with cenci babysit status
<pr>` and never claim the PR is watched; the `supervision` key of that command shows the
record's state and generation. The daemon records the pid and start time of the child
it started in the record before it waits, and only the child the daemon started can
take the record over (#1888): another child of the same daemon for the same repo and
PR, or a daemon that could not record its child, leaves the record untaken.
The child takes its repository from the daemon (#2111): the one the daemon verified,
against the container's `origin` and with its own `gh repo view <repo>` on the host, which
must report the requested spelling exactly. The child runs no `gh repo view`, so an `upstream` remote or a `gh repo set-default` in the
container's checkout cannot point the supervisor at another repository. A child marked
by an older daemon that names no repository is refused until the daemon is restarted:
the arm ends with `the spawned process exited without taking over the arm`, and
`cenci daemon restart` on the host fixes it. An older sandbox client sees `not armed: …`
for `pending`, because the daemon's `ok` is true only for `confirmed` and `duplicate`.
When upgrading, two mixed versions still let the child look the repository up in the
checkout: a new daemon whose installed `cenci` binary is older (update `cenci` on the
host, then `cenci daemon restart`), and a daemon older than the generation marker
(`cenci daemon restart`). Separately, commands you run on the host (arm, `status`,
`stop`, `reset`, `resolve`, `wake`) use the repository
[enrolled](#enrollment-cenci-dispatch-enrollunenrollstatus) for the current directory
(#2112). In a checkout that is not enrolled they refuse a repository enrolled at another
directory and name that directory: run the command there. A host config that exists but
cannot be read or parsed fails them all, `stop` included, with an error naming the file.
The advice not to trust them inside a sandbox-writable checkout still applies to
unenrolled checkouts; see "Remaining gaps" in [`docs/tmux.md`](docs/tmux.md). Enroll
the primary checkout and check the repository name that `cenci dispatch enroll` prints,
because enrollment reads `origin` once.
The wait, the reaper and the cost comparison with the previous flow are in
[`docs/babysit.md`](docs/babysit.md#forwarded-acknowledgement-1786).

The forwarded arm request also carries `tmux_socket`, taken from the
`CENCI_TMUX_SOCKET` the sandbox launcher exports (omitted when unset). The daemon
validates it on receipt like the pane id: a rejected value becomes empty (the daemon's
own server and today's supervisor command line; logged only under verbose, never
echoing a malformed value) and is never a nack. A valid socket is the one the pane id
is resolved on, so a `%5` that exists on two servers resolves to the right session, and
the spawned supervisor gets `--tmux-socket <socket>` only when one is set.

`cenci babysit stop <pr>` and `cenci babysit status <pr>` forward the same way from
inside a sandbox, so an agent there can stop a supervisor and read its attempt
counts without access to the host state directory. A forwarded stop reports one of
three outcomes:

- **stopped** — prints `Stopped babysitting PR #<pr> on the host.` and exits 0; no
  supervisor is left running and none can start from the stopped arm, but the host state
  file is kept as a `stopped` state (see below). A state PID that is no longer running is
  treated as gone: nothing is signalled for it. With no live PID in the state, stop finds
  the supervisor through its supervision record (a child confirms the record before it
  saves its PID) and terminates that owner too. A stale lock, one naming a process that
  is gone or unrelated, is removed.
- **not stopped** — the host rejected the request, the stop failed, or no daemon is
  reachable on the host event socket. Exit 1 with `not stopped: <reason>` and the host
  command to run, `cenci babysit stop <pr>`. The reason is relayed verbatim for
  rejections such as `no supervisor found for PR #<pr>`. Stop refuses, signalling and
  changing nothing, when it cannot prove which supervisor to end: the state PID is live
  but is not this PR's babysit process (its command line does not name this PR's supervisor
  or cannot be read, on every host), its start time differs from the recorded `pidStart`, or
  the recorded start time cannot be read now (a state with no `pidStart`, as an older
  supervisor writes, is judged by the command line); or there is no live state PID and the
  record names a live PID that is not this PR's babysit process or whose start time cannot
  be read now, the lock names a supervisor other than the record's owner or is empty or
  unparseable, or the record is unreadable.
  Stop checks again just before the signal.
  From a sandbox each of these arrives as the same fixed reason, that the recorded
  supervisor process could not be verified. When the state PID was verified and the
  record names a different live PID that cannot be verified, the state's supervisor has
  already been terminated and stop reports a failed stop. `failed
  to stop the host supervisor` means a supervisor may still run or start, for example
  because the record store was busy, an owner did not exit after SIGTERM, or an owner found
  through the record failed the check repeated just before the signal; re-running
  the stop is safe. The literal `refusing to signal pid <n>` and `supervisor already
  running for PR #<pr>` texts appear only when running `cenci babysit stop <pr>` or
  `cenci babysit reset <pr>` on the host (an empty lock reads `supervisor already running
  for PR #<pr> (the lock file is empty)`). On the host, stop follows them, and the
  unreadable-record, unreadable-lock (`the lock for PR #<pr> could not be read`, or `could
  not be read or removed` once the stop has passed its checks) and SIGTERM-timeout texts,
  with what to do next. The exception: when removing the lock fails right after stop has
  signalled the state file's own supervisor, it prints only the OS error; running stop
  again finds that PID gone, and gives the next step only if the lock still cannot be read
  or removed.
- **stop status unknown** — the daemon sent no reply within 5s, or closed the
  connection without one (which is what a host daemon that predates the request
  does). Exit 1, with the same host command; the supervisor may or may not have been
  stopped, and re-running the stop is safe.

A stop leaves a `stopped` state rather than deleting the file (#1472): the supervisor is
terminated and awaited as `reset` does (SIGTERM, up to 10s, lock removed) and its supervision
record is marked `stopped`, then the state is
rewritten with status `stopped`, PID 0 and only the feedback bookkeeping kept (pending,
addressed and launched keys, the comment watermarks, discussion revisions and receipts, the
outstanding review launch and consumed nonces, plus `heldUntrustedKeys`, `untrustedLaunchCounts`,
`headMoveHold`, `actorHeldKeys` and `actorAttestations`) and the automerge pin (`automergePin`, so
a stop and re-arm can never re-pin a widened grant). The agent, retry budgets, CI status and
closing issues are cleared, so a re-arm adopts a fresh agent, budgets restart, and unresolved
feedback keeps its automerge hold. A stopped state does not block closing the ticket's window.
Stale `stopped` files of abandoned PRs persist until a re-armed supervisor sees the PR merged
or closed. The one exception is a state file that cannot be read or decoded: a host
`cenci babysit stop <pr>` removes it (the documented recovery for `babysit state
unreadable`, below), while a forwarded stop refuses it and keeps the file.

A state with a live PID is signalled first; otherwise the record is marked first and its owner
terminated after. A forwarded arm stopped before its supervisor is adopted does not start, even
when the daemon had not yet recorded the child it started: the arm ends `refused` with `the arm
was stopped before the supervisor confirmed`. A later arm of the PR starts as usual.

An unreadable supervision record (not yours, writable by group or other, or not decoding, a
group-writable `--state-dir` included) makes a stop with no live state PID refuse. To recover,
on the host make sure no `cenci babysit <pr>` process is running, then fix the owner and mode
of, or move aside, `<babysit state dir>/supervision/<sha256(repo)[:6]>-<pr>.json` (the state
dir is `$XDG_STATE_HOME/cenci/babysit`, by default `~/.local/state/cenci/babysit`) and run
`cenci babysit stop <pr>` again.

`cenci babysit <pr> --agent <agent> --json` (#1739) arms the same way and prints exactly one object with the keys `outcome`, `pr`, `repo`, `generation`, `where` (`host` or `forwarded`) and `reason` (empty for `confirmed` and `duplicate`). `outcome` is `confirmed` or `duplicate` (exit 0), or `pending`, `unknown` or `refused` (exit 1); `--json` with `--once`, or a malformed call, exits 2. A forwarded arm reports the `generation` the daemon's reply carries (0 when the daemon wrote no record) and maps a bare daemon ack, from a daemon that predates `outcome`, to `pending`. The human literals are unchanged, but only `confirmed` prints the watched line. See [Supervision handoff](docs/babysit.md#supervision-handoff-1739).

`cenci babysit status <pr>` prints exactly one JSON object and exits 0:

```json
{"pr":42,"repo":"owner/repo","status":"needs-input","ciFixAttempts":3,"conflictFixAttempts":0,"fixCap":3,"supervisorLive":true,"activity":"needs-input"}
```

When the host has a supervision record for the PR, the object also carries `"supervision":{"state":"confirmed","generation":1}`: `state` is `requested`, `pending`, `confirmed`, `refused`, `stopped`, `unreadable` (generation 0) or `stale`, and `reason` appears only for `refused`, `unreadable` and `stale`. `stale` (#1798) is reported only, never stored: a `confirmed` record whose owner is gone, a `requested` one whose requester is gone or past the arming grace, or a `pending` one whose child is gone, with the record's generation and a fixed `reason` (`owner no longer running`, `requester gone or arming grace expired` or `child no longer running`). The key is omitted with no record.

Without a state file, a live `requested` or `pending` arm reports `status` `arming`.
A refused or stale record, including a confirmed owner that went away, reports
`status` `stopped` and preserves the refusal or staleness in `supervision.state`.
A live confirmed owner or an unreadable record with missing state makes
status exit 1 because ownership cannot be verified. A remaining supervisor
lock also prevents reporting absence or accepting a stopped state file.
Status leaves all records and locks untouched.

`activity` is what the supervisor is doing now, derived from the persisted state with this
precedence: `needs-input` (the status is `needs-input`), then `repairing` (the last tick saw
or launched a live repair worker), then `waiting-for-capacity` (a repair is refused for
capacity and the wait was refreshed within 3 poll intervals), then `monitoring`. A tick that
needs no decision reads no pane inventory; it keeps `repairing` for as long as the shared
ledger still holds a repair entry of this PR, and drops to `monitoring` once the tick's
release frees it (the worker is gone). Every other key is unchanged.

While the supervisor is held (#1711, #1713), the object also carries `holdReason` and
`holdDetail`, both omitted otherwise, so the output of a state with no hold is byte-identical to
what it was. The first hold is the recorded tmux target being gone ([Launch
target](docs/babysit.md#launch-target-1711); the `status` key reads `needs-input`, as in the
example above):

```json
{"pr":42,"repo":"owner/repo","status":"needs-input","ciFixAttempts":0,"conflictFixAttempts":0,"fixCap":3,"supervisorLive":true,"activity":"needs-input","holdReason":"launch target missing","holdDetail":"session \"work\" on /tmp/tmux-1000/cenci is gone; recreating it resumes the supervisor by itself, or run cenci babysit reset 42 --session <name> --tmux-socket <path>"}
```

`holdReason` is `launch target missing` for that hold, and otherwise the words the supervisor logs
for what it is waiting on (#1713): one of the eight merge-repair causes, a capacity refusal, or the
cause of a `needs-input` status (see [Listing supervisors and hold
reasons](docs/babysit.md#listing-supervisors-and-hold-reasons-1713)). `holdDetail` is the hold's
detail, for a merge-repair cause `merge-repair attempts: <n>/<cap>`. For `launch target missing` it
names the recorded session, its socket and the recovery command. That is a host path, so it is
**host only**: a status the host daemon relays into a sandbox carries `holdReason` but never that
detail. Every other hold's detail is a path-free template and is relayed. A state with no hold
(a tick that ended with none clears the record) omits both keys. A state written by a supervisor
that predates hold reasons omits them too; only `cenci babysit list` shows `not recorded`.

`nextCheckAt` (RFC 3339, #1713) is when the supervisor's next full check runs, present only while
`supervisorLive` is `true` and the state recorded one (a stopped or dead supervisor has no schedule).
It is a time, never a duration, and it follows [Waiting between
ticks](docs/babysit.md#waiting-between-ticks-ceiling-probe-and-wake-1712).

On a hold, stderr also gets one `hold: <reason> — <detail>` line (just `hold: <reason>` when
there is no detail, as in a sandbox), so a person running the command sees the hold without
reading JSON. stdout stays exactly one JSON object. `cenci babysit status <pr> --json` prints
the same stdout and leaves the stderr line out, for a caller that decodes stdout and wants a
quiet stderr.

`status` is the persisted supervisor status; `ciFixAttempts` and
`conflictFixAttempts` count CI-repair and merge-repair launches against `fixCap`.
`supervisorLive` is `true` only when the state records a PID that is verified to be
this PR's babysit process (by its command line on Linux, by liveness elsewhere). A
supervisor paused as `needs-input` after a CI or merge-repair retry cap keeps polling
under its own PID, so it reports `true`, as in the example. A state file written before
the CI cap kept the supervisor running (`needs-input` with PID 0 and no process) reports
`false` until it is armed again, and still blocks closing the window. The output contains no filesystem path. On the host it is read from
the state file; in a sandbox it comes from the host daemon. A stopped PR prints
`"status":"stopped"` with `"supervisorLive":false`. On the host, with no state
file, no lock and an absent or explicitly stopped supervision record, it
exits 1 with `no supervisor found for PR #<pr>`. A state file that cannot be read or
decoded exits 1 with `babysit state unreadable: <path>: <cause>` on stderr (a daemon-relayed
status keeps the reason path-free); recover with a host `cenci babysit stop <pr>`, then
re-arm. In a sandbox a rejection or a
missing reply exits 1 and prints the host command `cenci babysit status <pr>`. A
malformed invocation (no PR, a PR that is not a positive integer, extra arguments)
exits 2. `--state-dir` is honored on the host and accepted but ignored in a sandbox,
where the host uses its own state directory.

`cenci babysit status <pr> --require-idle --json` checks the current repository
and PR against the host's default state directory for a draft handoff. Exit 0
prints exactly one object with these four fields.

```json
{"repo":"owner/repo","pr":42,"status":"absent","supervisorLive":false}
```

`absent` means both the state file and the supervision record are missing.
`stopped` requires an explicit stopped supervision record. Any state file must
also record a stop for this repository and PR with no PID or live repair worker.
Both outcomes require the supervisor lock to be absent. A remaining lock, an
active, stale or refused arm, unreadable or inconsistent records, or running
inside a sandbox yields exit 1 and no stdout. Supplying `--state-dir` or omitting
`--json` yields exit 2. This snapshot checks supervision only. Check for separate
repair sessions before a handoff.

`cenci babysit list [--json] [--state-dir <dir>]` (#1713) shows on one screen what every
supervised PR is waiting for and when it is checked next. It prints one row per state file in the
state directory (default `$XDG_STATE_HOME/cenci/babysit`), sorted by repo then PR:

```console
$ cenci babysit list
owner/repo #42 | needs-input | hold: merge repair retry cap reached — merge-repair attempts: 3/3 | clear: cenci babysit reset 42 | automerge: held (label: ticket lacks automerge:ok) | last tick: 2026-12-13T09:30:00Z | next check: 2026-12-13T09:45:00Z probe every 2m
```

Each row carries the supervisor status (`arming`, `running`, `retrying`, `needs-input`, `not running`
or `state unreadable`), the hold reason in the words the supervisor logs plus its detail, the command
that clears a `needs-input` hold (`cenci babysit reset <pr>`, `cenci babysit resolve <pr> <key>`, or
`merge by hand` when none does), the automerge decision with its first failing stage key, the last
tick time and the next check (`-` when the supervisor is not running). A state written by a
supervisor that predates hold reasons shows `not recorded`. `--json` prints one JSON array on one
line with the fixed keys `repo`, `pr` (a string), `status`, `holdReason`, `holdDetail`,
`clearCommand`, `automergeDecision`, `automergeStage`, `automergeReason`, `lastTickAt`,
`nextCheckAt` and `probeIntervalSeconds`, all always present, and `[]` when nothing is armed. It
makes no `gh` call and writes nothing. It is **host-only**, like `reset`: inside a sandbox it exits 1
with one line saying so, and there is no daemon relay. A missing or empty directory prints
`No armed babysit supervisors.` and exits 0. An unreadable, malformed, refused (a symlink, another user's,
group- or other-writable or over 4 MiB), FIFO or empty (`{}` or `null`) state
file is listed with status `state unreadable` (the PR from the file name, else `?`), the other rows
still print, and the command exits 1; a usage error (an unknown flag or an extra argument) exits 2. See [Listing
supervisors and hold
reasons](docs/babysit.md#listing-supervisors-and-hold-reasons-1713) for each status and hold reason.

`cenci babysit reset <pr> [--backend herdr|tmux] [--session <name>] [--tmux-socket <path>] [--state-dir <dir>]`
gives a paused PR a fresh retry budget
and is **host-only**: a reset lifts `fixCap`, the bound on automated repair launches,
so inside a sandbox it exits 1 (`not reset: the babysit supervisor runs on the host…`,
naming the exact host command) and sends nothing over the event socket; no socket kind
or daemon handler carries it. On the host it zeroes `ciFixAttempts`, `ciRepairPending`,
`lastRepairedCiHeadSha`, `conflictFixAttempts` and `conflictNotifiedHeadSha` (for both
budgets, whatever the launch reason) and clears the CI-cap markers `ciRepairPaused` and
`ciCapNotified`, the launch-tracking marker `ciRepairTracked`, the behind-branch update
record `branchUpdate` (#1475), which re-arms an exhausted or unsupported update, and the
three launch-target hold fields `targetGoneTicks`, `holdReason` and `holdDetail` (#1711;
twelve fields in all). It keeps the feedback bookkeeping
(`addressedCommentKeys`, `pendingCommentKeys`, `launchedFeedbackKeys`,
`lastCommentTimestamp`) and `conflictRepairHeadSha`. A live supervisor is verified, verified
again just before the signal, sent SIGTERM, awaited for up to 10s and its lock removed first. A recorded PID that is no longer
running (for example after a reboot) is treated as gone: nothing is signalled, its
stale lock is cleared before the reset re-arms and a note goes to stderr. The reset then
re-arms through the normal arming path with the recorded agent, interval (15m when none
was recorded), launch session and launch directory, and prints
`Reset the retry budget for PR #<pr>.`.

A reset also settles the launch target (#1711), before anything is signalled or written, and
prints which target the supervisor was re-armed on and why, right after that line:
`launch target: session "<s>" on <socket> (<source>)`. `--session` and `--tmux-socket` (the arm
flags' names and shape check) pick the target yourself: `(from flags)`, taken as given and not
probed. Either flag may be given alone, and the other keeps its recorded value (a socket alone
needs a recorded session). `--backend herdr` takes Herdr Core (`launch target: Herdr Core
(from flags)`), and is how a supervisor with no recorded target moves there. With no flag a
recorded Core target is kept (`(recorded)`), and so is a live recorded tmux target;
when the recorded target is gone and the repo is enrolled in a configured mode with its
`repos[].session` live on the dedicated `-L cenci` socket, that session is taken
(`(from enrollment)`); otherwise the reset exits 1, changing nothing and signalling nothing,
with a message naming `--session` and `--tmux-socket`. A state with neither a backend nor a
session takes the reset with no probe, and the re-arm applies the arming rule. A
`--tmux-socket` that is not an absolute path (or contains a tab or newline), an empty value
for either flag and an unknown flag exit 2 with the usage line, before any state is read.

It refuses, changing nothing and exiting 1, when no supervisor exists
(`no supervisor found for PR #<pr>`), the state cannot be read or decoded, the state is
`stopped` (no agent or budget to reset; the message gives the `cenci babysit <pr> --agent
<agent>` re-arm command), the recorded
PID is a live process that is not this PR's babysit process (its command line does not name
this PR's supervisor or cannot be read, on every host), its start time differs from the
recorded `pidStart`, or the recorded start time cannot be read now (each `refusing to signal
pid <n>`; a state with no `pidStart` is judged by the command line), the supervisor did not
exit in time (`supervisor for PR #<pr> did not exit`), a lock exists with no recorded PID
(`supervisor already running for PR #<pr> (…)`, where the parentheses hold the lock's
content, `the lock file is empty`, or `the lock file could not be read: <OS error>`), or the
command runs inside a supervisor (`CENCI_BABYSIT_SUPERVISOR` set). With a gone
recorded PID it also refuses, with the same `supervisor already running for PR #<pr>`
text, when the lock names a live supervisor for the PR or is empty or unparseable.
An empty or unparseable lock is refused because an arm may be writing its PID; to
recover, confirm no supervisor is running for the PR and delete the lock file (next
to the state file, with a `.lock` suffix). A recorded agent that arming would refuse
(for example OpenCode, or an agent missing an arm-time workflow) exits 2 before any
write or signal; a malformed invocation (no PR, a PR that is not a positive integer,
extra arguments) also exits 2. If the budget was zeroed but re-arming failed, it exits
1 with `budget reset for PR #<pr> but not re-armed: …` and the `cenci babysit <pr>
--agent <agent>` command to re-arm with.

`cenci babysit wake <pr> [--state-dir <dir>]` (#1712) ends a sleeping supervisor's wait now and
runs a full check, instead of waiting out a backoff of up to `babysit.maxInterval`. It is
**host-only**, like `reset`: inside a sandbox it exits 1 (`not woken: cenci babysit wake <pr> is
host-only, …`, naming the exact host command) and sends nothing over the event socket. On the host
it writes one wake marker (`<state>.json.wake`, mode 0600) beside the state file and changes no
gate, budget or state field; the supervisor polls for it every 5 seconds, removes it, prints `PR
#<pr>: woken by cenci babysit wake; checking now.` and runs the tick, and prints `Wake requested
for PR #<pr>: the supervisor ends its wait within 5s and runs a full check; a check already
running counts.` A marker written while a tick is already running is served by that tick and causes
no second one. It refuses, exiting 1 and writing no marker, when no supervisor exists (`no
supervisor found for PR #<pr>`), the state cannot be read, the supervisor is not running (`nothing
to wake`, with the `cenci babysit <pr> --agent <agent>` re-arm command), or it predates the verb
(`predates cenci babysit wake; it checks at its next scheduled tick`); a malformed invocation (no
PR, a PR that is not a positive integer, extra arguments) exits 2. The quiet line each backed-off
tick prints names the verb and, with the probe on, the probe interval. See [Waiting between
ticks](docs/babysit.md#waiting-between-ticks-ceiling-probe-and-wake-1712) for the probe, the
ceiling and the `nextCheckAt`, `probeIntervalSeconds` and `wakeSupport` state fields.

`cenci babysit resolve <pr> discussion:<id>|comment:<id>|review:<id>|head:<sha> [--state-dir <dir>]`
(#1472, #1539, #862) is how a human records one pending PR conversation comment as addressed,
attests a `comment:`/`review:` key held under `review resolution actor not authorized` (below),
or clears the `head moved during untrusted review launch` hold (the `head:<sha>` target,
below). It is **host-only and
attended-only**: it exits 1 and leaves the state file byte-identical inside a sandbox
(`CENCI_SANDBOX=1`), when `CENCI_ATTENDED=0` is set (whatever set it, so a
supervisor-launched worker, which is always unattended, can never use it), or inside a
supervisor (`CENCI_BABYSIT_SUPERVISOR` set); no socket kind carries it. It accepts only a
`discussion:<id>` key that is in `pendingCommentKeys`, a `comment:<id>`/`review:<id>` key that is
pending and in `actorHeldKeys`, or a `head:<sha>`; any other `comment:`/`review:` key exits 1 with
the state byte-identical and a message to resolve it on GitHub, and a key that is not pending
(addressed or unknown) exits 1. For a `discussion:` key, success records it under
`addressedCommentKeys` with a receipt whose source is `human-cli` (no receipt comment id) at the
revision the supervisor last saw, so a later edit of the comment still reopens it, and prints
`Resolved discussion:<id> for PR #<pr>.`; the key also leaves `heldUntrustedKeys`. For a
`comment:`/`review:` key (#862), success records an attestation in `actorAttestations` for the
key and the actor the supervisor saw, removes it from `actorHeldKeys` and `heldUntrustedKeys`,
prints `Resolved <key> for PR #<pr>.`, and leaves GitHub authoritative: the next tick moves the
key to `addressedCommentKeys` while GitHub still reports it resolved by that actor. `actorAttestations` only ever holds pending or addressed keys: each successful feedback pass drops an entry whose key is in neither list, with no numeric cap, and a failed read drops nothing. The
`head:<sha>` target (#1539) names the
head the hold records: `<sha>` is 40 or 64 lowercase hex characters, and the command exits 1
with the state file byte-identical when no head-move hold is recorded or `<sha>` is not the
recorded head (a second raise replaces the recorded head with the newer one, so only the newest
resolves); otherwise it clears `headMoveHold` and prints `Resolved the head-move hold at <sha>
for PR #<pr>.`. It then follows `reset`: a live owned supervisor is sent SIGTERM and awaited, the
state written, and the supervisor re-armed with its recorded settings; a `stopped` state is
written but not re-armed (the output says so and gives the arm command), so it never restarts
a supervisor you stopped. A state that cannot be read exits 1 with `babysit state
unreadable: <path>: <cause>` and nothing changed. Exit codes: `0` resolved, `1` any refusal
or runtime failure (including a failed re-arm, which still leaves the key resolved), `2` a
usage error (no PR or key, a PR that is not a positive integer, a key that is not
`discussion:<id>`, `head:<sha>`, `comment:<id>` or `review:<id>`-shaped, a `head:` value that
is not 40 or 64 lowercase hex characters, extra arguments) or a recorded
agent that arming would refuse. It is the recovery for `review worker ended without
receipt`, for a `blocked` or `failed` receipt, for a held untrusted discussion key, for the
`head moved during untrusted review launch` hold, for `review resolution actor not authorized`
on a `comment:`/`review:` key and for `review feedback state unknown` on a deleted pending
comment.

A forwarded arm request is bound to the sandbox launch that sent it (ticket #1135).
It carries the launch's `CENCI_LAUNCH_ID` as `launch_id`, and the host daemon reads
the forwarded pane's session and the launch options the host launcher recorded on it
(`@cenci-launch-id`, `@cenci-container`, `@cenci-runtime`) in one tmux call. A request
with a pane goes ahead only when the pane's launch ID equals the request's. The daemon then
resolves the target checkout from that pane's own container only: the `/workspace`
bind source of the recorded container under the recorded runtime, provided its
`origin` remote matches the request's `owner/repo`. The container never supplies a
host path, and no other container is inspected, so a second running sandbox of the
same repo (e.g. two worktrees), or another sandbox's rewritten `origin`, can neither
block nor redirect the arm; an arm is never nacked **ambiguous**. A
malformed or mismatched launch ID, a pane with no launch options and a bad recorded
container or runtime all nack **arm request could not be matched to its sandbox
launch**. A bound container that is gone
(sandbox containers run with `--rm`, so a stopped one is removed and inspect reports
it missing; the daemon does not read the container's running state), has no
`/workspace` mount or whose `origin` does not match nacks **host repo could not be
resolved**, and
a failed or unparsable container inspect nacks **host repo resolution failed** rather than
being treated as "no match". An unresolvable pane nacks separately.

The resolved checkout must then pass the
[enrollment rule](docs/babysit.md#forwarded-acknowledgement-1786) (#2112), for paned and
paneless arms alike. An enrolled checkout is held to its repository, and a repository
enrolled at another directory is refused from an unenrolled one, both with **host repo
could not be resolved**. A host config that exists but cannot be read or parsed, or two
repositories enrolled at one directory, nacks **host repo resolution failed**. The check
takes effect once `cenci` is updated on the host and the daemon restarted.

A missing identity has its own refusal, sent before any tmux, container or process
work (ticket #1601):

- **No launch ID**: *arm request carried no sandbox launch identity; run cenci update
  on the host, relaunch this sandbox, then arm again*. Launch-bound arming needs
  cenci-watch 2.60.7 or later. The daemon's evidence is the presence of a launch ID,
  not a version: an arm request carries no version. A current launch whose pane
  tagging failed has no launch ID either, so it gets the same text. To recover, run
  `cenci update` on the host, relaunch the sandbox and arm again. A sandbox launched
  outside both tmux and Herdr Core gets no launch ID on any version, so relaunch it
  from a tmux pane or arm on the host.

The recovery steps are the same on Linux and macOS. A host arm outside tmux records
Herdr Core, which starts the repair, review and attention workers. A request with neither a pane nor a launch ID gets the missing-identity
text, and a non-empty pane that is not `%<digits>` is refused with
`tmux pane must match %<digits>` whatever its launch ID.

**A launch ID but no tmux pane**, for example from a tracked Herdr Core terminal, is
admitted (#1682) when an active Herdr Core `cenci run` record of the requested
repository carries that ID, and is armed on Herdr Core. A paneless arm needs that Core
run record (#2111): the record of a tracked tmux run that omits its pane is refused with
**arm request could not be matched to its sandbox launch**. Workers started with `cenci
open` have no record, so arm their PRs on the host.

The host also caps live supervisors: a new (repo, PR) is refused with **arm supervisor
limit reached** once that repo has 8 live supervisors or the host has 24, counting the
host babysit state directory plus arms still spawning. The per-repo count is keyed by
the repo the daemon verified against the container's `origin` and the host enrollment of
its checkout, which the spawned
supervisor takes from the daemon and records, so a container in an unenrolled checkout
that rewrites its `origin` can still consume slots under another unenrolled repo's name
and fill the shared host-wide limit.
A forwarded arm is admitted only for the spelling GitHub itself reports, so a re-cased
`origin` cannot start a second supervisor. Another spelling is refused with **host repo
could not be resolved** (a failed or slow host lookup with **host repo resolution failed**
or **host repo resolution timed out**). So is a new letter case while the PR's supervisor
is still live under the old one, which happens only after the repository is re-cased on
GitHub. `cenci babysit stop` looks a supervisor up by the spelling `gh repo view` reports
and does not find one recorded under an old spelling; see
[`docs/babysit.md`](docs/babysit.md#forwarded-acknowledgement-1786). The caps bound
resource use; they do not isolate repos or containers from one another. A re-arm of a PR that already
has a live supervisor is never refused by the cap (the running supervisor's lock
refuses it instead), and a state file that cannot be read counts toward the host
total and, when its name is `<12 hex>-<pr>.json`, toward the per-repo count of the
repo that name hashes to (it is never a live supervisor, #1985). A state directory that cannot be listed nacks **supervisor count
unavailable**, and the daemon logs that failure (with the state-directory error)
whether or not `-verbose` is set. A supervisor that is no longer wanted, including one armed for a PR
that does not exist, keeps its slot until `cenci babysit stop <pr>`. All of these,
plus a resolution that runs past its time budget, are relayed to the container as
their own distinguishable reason, the same way an ordinary "not armed" reason is; no
reason and no host log line carries the launch ID. The host also bounds the rate of
forwarded arm requests — a burst past that bound nacks with its own distinguishable
reason and is safe to retry once the rate has settled.

Forwarded stop and status requests are bound to the sandbox launch that sent them
too (ticket #1835). Like an arm request they carry the launch's `CENCI_LAUNCH_ID` as
`launch_id`, its pane as `tmux_pane` (always sent; empty for a launch with no pane)
and the pane's server as `tmux_socket`. The host checks them in this order: a
positive integer PR, an `owner/repo`-shaped repo, their own rate bound (a burst of 5,
one more request every 30s, separate from the arm one, and taken before any pane
read, record lookup or container inspect), the launch, then the repo. A request with
a pane is judged by the pane binding alone, exactly as an arm is: the pane's
`@cenci-launch-id` must equal the request's, and a failed pane check never falls back
to anything else. A request without a pane (a Remote Control `cenci run refine` or
`implement` launch, for example a Herdr Core terminal) needs an **Active** refine-run
record carrying its launch ID, and that record's own repository must be the
requested one. The repo is then resolved from that launch's own container only, and
its `origin` must name the requested repo; no other container is inspected, so the
request can only reach its own repository's supervisor, and a second running
sandbox of the same repo neither blocks nor redirects it. Every launch failure — a
missing launch ID (an older client), a malformed or mismatched one, a pane that is
gone, untagged or now carries a newer launch's ID, a bad recorded container or
runtime, and a record that is missing, not Active (for example Exited) or cannot be
checked because Herdr Core is unreachable — nacks **babysit control request could
not be matched to its sandbox launch**, so the caller cannot tell which check failed.
A container or record that does not resolve to the requested repo nacks **host repo
could not be resolved**, and a check that runs past its time budget nacks with the timeout
reason. The arm's [enrollment rule](docs/babysit.md#forwarded-acknowledgement-1786)
applies here too (#2112): a checkout enrolled for another repository, or an unenrolled
one naming a repository enrolled elsewhere, nacks **host repo could not be resolved**,
and a broken host config or an ambiguous directory nacks **host repo resolution failed**,
so a broken config blocks forwarded stop and status as well. Neither reply carries a host
path or the enrolled repository's name. Finally the host acts only on a state file whose recorded repository is the
verified one (compared case-insensitively): a state file recorded for another
repository is answered as **no supervisor found** and is left untouched, with
nothing signalled and no status returned. The host CLI `cenci babysit stop` and
`status` do not apply this check. Before signalling, the host checks the state's recorded
PID: the process command line must be this PR's babysit process (from `/proc`, or through
a bounded `ps` read where there is no procfs) and, when the state records `pidStart`, the
start time must match it. The check is repeated after the process handle is opened, just
before the signal. Every reply carries only a fixed reason:
never a host path, a PID, the launch ID or command output, and the host's verbose
log names only the PR, the repo, the reason and the step that refused it. A state
file that cannot be read or decoded is never treated as an empty state: the stop is
refused with a fixed reason and the file is kept.

- The fleet-wide kill switch `automerge.enabled` is `true` in
  `~/.config/cenci/config.json` (default `false` — off everywhere until set).
  Managed via `cenci automerge on|off|status` — the same atomic,
  key-preserving config write as `cenci dispatch loop`, creating the file
  when none exists. `status` (and every toggle) also prints an informational
  per-scope summary of the current repo's `.cenci/config.json` policy blocks
  (working tree; enforcement below always reads the PR's base branch), plus
  `--json` for scripting. A project without its own block prints
  `<project>: inherits top-level` (the same fallback enforcement applies,
  resolved by the same code; `--json` marks it `"inherits": true`), or
  `inherits top-level — denies (…)` when that top-level block is malformed, and
  `absent — denies (policy absent)` only when there is no top-level block either.
  A valid scope prints its caps and size on one line,
  `<scope>: files<=N lines<=N maxSize=<S|M> method=… protected=N` (`maxSize=S` when the
  block sets none; `--json` adds `max_size`). A malformed scope prints
  `<scope>: malformed — denies (<reason>)` with babysit's own reason (for example
  `automerge policy malformed` or `automerge policy caps exceed the maxSize bound (see
  flow/docs/ticket-sizing.md)`), and `--json` adds that reason as `malformed_reason`.
- The grant inputs match the pin and the PR is not a fork. At arm (or on the first
  tick whose `gh pr view` succeeds, when arming's read failed) babysit pins the PR's
  closing issues in its own repository (sorted, de-duplicated) and its base ref as
  `automergePin`, and never overwrites it. A closing reference is local only when its
  `url` and the PR's own `url` name the same repository. Every evaluation, the pre-merge
  recheck included, holds a PR with any other closing reference, and a human merges it:
  `PR closes an issue in another repository`, or `closing issue repository unknown` when a
  `url` is missing or unreadable (with both, the first). The detail starts with `merge by
  hand` and lists the issue numbers, no label or body of any closing issue is read, and the
  hold ends if the reference is removed. For a pin taken by this version, a local issue
  that replaces another repository's same-numbered one therefore reads as a change from
  the pin. A pin an older version took may still hold the foreign number, so no drift is
  reported then (the live repository check still holds the PR while the foreign reference
  is present). Every later evaluation
  holds when the closing issues differ (`closing issues changed since arm`) or the base
  ref differs (`base branch changed since arm`); the detail names the pinned and observed
  values and says to merge by hand. No command clears the hold; the comparison is
  stateless, so it ends only if the PR returns to the pinned values. A state with no pin holds under
  `automerge grant pin missing`. A PR whose head is in another repository
  (`isCrossRepository` true) holds under `PR head is in a different repository`, and one
  whose view carries no `isCrossRepository` holds under `PR cross-repository state
  unknown`: fork PRs never automerge. All of these are `label`-stage holds and cost no
  label fetch.
- Every issue the PR closes carries the `automerge:ok` label. Refinement grants it
  per ticket only when `refinement.automerge: "eligible"` is configured and that
  ticket passes its eligibility checks; the default is `"off"`. Planning autonomy,
  planning pickup and attended mode do not gate automerge. Configure offers these
  choices independently; the merge policy and the checks below still apply.
- CI is green, no CI repair is in flight, no CI, merge or review worker for the PR
  (`<PR>-ci-repair`, `<PR>-merge-repair`, `<PR>-babysit-review`, or a human-launched
  `<PR>-address-review` window) is still running (held under `branch repair worker still
  running`), and no review feedback is pending —
  resolution is GitHub-authoritative, not push-based: a pushed commit no longer
  clears feedback by itself. An inline comment thread clears only when GitHub
  reports it `isResolved`; a `CHANGES_REQUESTED` review clears only when it's
  `DISMISSED` or the reviewer's latest effective review is `APPROVED` — and in both
  cases only when the resolving, dismissing or approving actor passes the resolution
  actor check (not the automation login, and the item's own author or a login with
  `admin`/`write` access; otherwise it holds under `review resolution actor not
  authorized`, see below). An ordinary PR
  comment has no resolved state on GitHub, so it follows the discussion bullets
  below. "Green"
  requires at least one check to exist and be `pass`; every other check may be
  `pass` or `skipping` — a paths-filtered monorepo's unaffected-project checks
  (routinely `skipping`) no longer hold automerge on their own. `fail`,
  `pending`, `cancel`, an empty bucket string (malformed), and any
  future/unrecognized bucket value each still hold under their own distinct
  reason rather than being folded into a generic "not green"; an all-`skipping`
  set with zero `pass` holds too, under its own distinct reason. The check set
  must also have settled (#1622): the pre-merge recheck reads `gh pr checks` 3
  times (`checkSettleReads`), 20 seconds apart (`checkSettleInterval`) — about 40
  seconds, below the 1-minute minimum tick interval — and the last read is the one
  evaluated. If the sorted check names differ between consecutive reads (order
  is ignored, a duplicated name counts, a bucket moving from `pending` to `pass`
  alone is not a change), the merge holds under `CI check set changed while
  settling`, naming the read and the added and removed checks, and retries on the
  next tick. It is evaluated before the bucket check, so a changed set with a
  `pending` check still reports the settle reason. A failed settle read holds under
  `CI checks unreadable`. This matters on repositories that cannot mark status
  checks as required, where GitHub gives no backstop; a check that registers more
  than about 40 seconds after the first read is still missed. The merge-queue
  probe's head commit is also compared with the head the recheck read, and a
  non-empty mismatch holds under `PR head commit changed since evaluation`.
- Comment and review detection reads are fully paginated, with an explicit
  completeness signal — pagination stopping short (page cap hit, mid-read
  failure) never gets silently treated as a complete read. Detection still
  fires normally for any feedback key actually found on the pages read; a
  truncated read additionally forces its own hold reason on top of that, since
  babysit can't yet rule out a fresher offstage item. An inline comment whose
  first line is the cenci attribution banner is excluded from detection
  entirely — cenci's own address-review replies never count as new feedback
  and never re-trigger a dispatch.
- Ordinary PR discussion (`issues/<pr>/comments`, #1472) is read in every tick and again in
  the final pre-merge recheck, with the same pagination and completeness signal. Each comment
  by a non-`[bot]` login whose first line is not the cenci banner is a `discussion:<id>` key
  bound to a body revision (the SHA-256 of the body); it holds automerge under `review
  feedback pending` and launches one finite `babysit-review` worker. It clears only through a
  receipt comment bound to a nonce minted for that launch (accepted when the nonce matches,
  the author has `admin`/`write` permission, the receipt is unedited and created after the
  launch, and each listed revision still equals the comment's body hash), or through `cenci
  babysit resolve`. A worker launching, exiting or pushing never counts, and neither does a
  banner. Editing an addressed comment reopens it (`review feedback reopened`). A receipt
  with a wrong, unknown or already-used nonce, an unauthorized author or an early timestamp
  addresses nothing and is noted in the decision detail. The unattended worker only acts on
  feedback from write-access authors, and the supervisor enforces it in Go for every key type
  (#1539): the author of each `discussion:`, `comment:` and `review:` candidate is looked up
  once per login per tick. A discussion comment whose author is definitely denied (not
  `admin`/`write`) is launched marked `:untrusted` only alongside a trusted key, and a receipt
  can never mark it `addressed` (it stays pending for a human to handle and `resolve`; trust is
  default-deny, so a launch with no trust record, recorded in `reviewLaunch.trustedKeys`, reads
  as untrusted). A failed permission lookup is not a denial: that key is skipped for the launch
  and retried on the next tick. When no candidate is trusted, no worker is launched and no
  nonce is minted: the untrusted keys are held in `heldUntrustedKeys` for a write-access human
  (`cenci babysit resolve <pr> discussion:<id>`, or resolve the `comment:`/`review:` key on
  GitHub, then run `cenci babysit resolve <pr> <key>` if it was resolved as the automation
  login), with status `needs-input`. An untrusted discussion key rides in at most 3 launches
  across all its edits (`untrustedLaunchCounts`), then is held too. If a launch that carried
  untrusted input leaves the PR head moved by the time its window ends, the PR holds under
  `head moved during untrusted review launch` until a human runs `cenci babysit resolve <pr>
  head:<sha>`. A live review window holds automerge
  even after a valid receipt. On a complete discussion read, `consumedReviewNonces` keeps only
  nonces a current receipt comment still carries plus the outstanding launch's. Details and the
  receipt grammar: `watch/docs/babysit.md`.
- Any review-feedback state babysit can't positively confirm holds automerge
  under its own reason: unreadable (API/parse failure), truncated (incomplete
  pagination), unknown (GitHub stopped reporting the item, or reported an
  unrecognized review state), or unsupported (a feedback key type babysit
  doesn't recognize). An item GitHub stops reporting at all — deleted comment,
  purged thread — holds indefinitely, whether it was still pending or already
  addressed; merge it manually. The discussion exceptions: a deleted pending PR comment
  holds under `review feedback state unknown` until `cenci babysit resolve` clears it,
  and an already-addressed discussion comment that a complete read no longer reports is pruned
  from state with no hold. That covers a deleted comment and one edited so it no longer
  qualifies; if it is restored or reported again it is a new pending key and launches one more
  review. An addressed
  `comment:`/`review:` key GitHub stops reporting is never pruned and still holds (#885).
- A `comment:`/`review:` resolution on GitHub (a resolved thread, a dismissed review, a newer
  approval) counts only when its actor passes the actor rule (#862): not the automation login
  (the login the supervisor's `gh api user` reports), and either the thread's or review's own
  author or a login with `admin`/`write` permission. Otherwise the key stays pending in
  `actorHeldKeys` and automerge holds under `review resolution actor not authorized` with status
  `needs-input`; the recovery is an attended host `cenci babysit resolve <pr> <key>`, which
  records an attestation for the actor seen. A failed lookup (`automation identity lookup
  failed`, a permission or dismissal-timeline read) is not a denial: it holds under `review
  feedback state unreadable` (or `truncated`) and the next tick retries. Rule, residuals and the
  upgrade wave: `watch/docs/babysit.md`.
- The discussion read adds four hold reasons, each with its recovery. `PR discussion
  unreadable` (a `gh` failure, a page that does not decode, or a comment missing `id`,
  `user.login` or `body`): every key is left byte-identical, never an empty set, and the
  next tick retries. `PR discussion detection read truncated` (page cap reached with a
  full last page): that tick makes no discussion mutation, consumes no receipt and launches
  no worker, and it clears on the first tick whose read is proven complete. `review worker
  ended without receipt` (a launched key is still pending and its `<PR>-babysit-review`
  window has ended): there is no relaunch for the same revision, the detail names `cenci
  babysit resolve <pr> <key>`, and editing the comment starts a new launch. `babysit state
  unreadable` (the state file cannot be read or decoded): arming exits 1 with the path and
  starts nothing, `cenci babysit status` prints it, and a host `cenci babysit stop <pr>`
  removes the file so a re-arm can start fresh. A receipt that lists `blocked` or `failed`
  keeps the key pending, sets status `needs-input` and names `resolve` in the detail.
- Immediately before merge, babysit revalidates every known feedback key —
  still-pending and previously-addressed alike — against fresh GitHub thread
  and review state, rather than reusing the tick's earlier verdict. If a
  previously-addressed inline comment's thread now comes back unresolved, it
  moves back to pending and holds the merge under its own reason, distinct
  from ordinary pending feedback, since GitHub revoked a resolution babysit
  had already relied on. The recheck re-reads the PR discussion read-only (it never
  consumes a receipt): a new or edited comment holds the merge, and an unreadable or
  truncated read holds it under the reasons above.
- The PR is not a draft and GitHub reports it `MERGEABLE`. A conflicting PR
  (`mergeStateStatus` `DIRTY`) holds under `PR has merge conflicts`; a branch
  behind its base (`mergeStateStatus` `BEHIND`) holds under `PR branch is
  behind base`, even when `mergeable` is `MERGEABLE` (#1475; a green behind PR used
  to reach `gh pr merge`); any other non-`MERGEABLE`/unrecognized state falls back to
  the generic `PR not mergeable`. The hold does not wait for a human: the supervisor
  updates a clean `BEHIND` PR itself (see "Behind-branch update" below) and the hold
  clears when the new head settles.
- The PR doesn't require a merge queue or other deferred-merge handling — a
  GraphQL probe (`isInMergeQueue`/`isMergeQueueEnabled`) checked as the final
  gate before mutation. Required, already-queued, or unreadable/unknown queue
  state all hold; babysit never enqueues a PR as a side effect.
- The PR's base is the repository's current `default_branch`. Before the policy is read,
  in the first pass and again in the pre-merge recheck, babysit reads `default_branch`
  and holds unless it equals the PR's `baseRefName` exactly: `PR base is not the
  default branch`, or `default branch unreadable` when the read fails or returns an
  empty value (a `gh` failure also carries its `class=`). A non-default base's policy
  is never read. Branch protection is not checked.
- The diff stays within the supervised repo's `.cenci/config.json` `automerge`
  policy block (`protectedPaths`, `maxChangedFiles`, `maxDiffLines`, `maxSize`,
  `mergeMethod`) — read from the PR's **base branch**, never its own head branch,
  so a PR can never widen its own policy to self-approve. An unreadable, malformed,
  or absent block denies automerge outright; there is no built-in fallback threshold.
  `maxSize` is exactly `"S"` or `"M"` and an absent key means `S`; any other value
  (`"L"`, `null`, a non-string) makes the block malformed (`automerge policy
  malformed`). A block whose caps exceed the bound of its own `maxSize` (S: 10 files /
  400 lines; M: 30 files / 2,000 lines, from `flow/docs/ticket-sizing.md`) is malformed
  too and holds under `automerge policy caps exceed the maxSize bound (see
  flow/docs/ticket-sizing.md)`; repos with caps above S and no `maxSize` are denied, not
  grandfathered. Across the blocks a monorepo PR touches, the effective `maxSize` is
  the most restrictive. `maxSize: "M"` adds no merge condition beyond this chain, so an
  `M` opt-in merges M PRs with bot review only. `mergeMethod` stays readable for
  configuration compatibility, but only `squash` is ever executed: a `merge` or
  `rebase` policy holds under its own reason instead of being validated or executed.
- Every closing issue's size is within the effective `maxSize` (the `size` stage, which
  follows `policy`). Each closing issue's body must carry exactly one line
  `### Size Estimate: <S|M|L>` with an exact letter. A body with none holds under
  `ticket size missing`; two or more such lines, or any other letter, hold under
  `ticket size ambiguous`; a letter above the effective `maxSize` holds under `ticket
  size exceeds automerge maxSize`, even when the diff is within the caps. The detail
  names only the issue number and the validated letters (for example `#12 is M; maxSize
  S`), never body text. An issue whose `Bound:` line, on the line right after the
  heading, carries `split parent: a tracking epic that ships no PR of its own` is exempt
  from the letter check, so a PR closing a split child and its parent is judged by the
  child; a PR whose every closing issue is exempt holds under `no sized closing issue`.
  The `filecap` and `lines` stages then compare against the smaller of the policy caps
  and the bound of the smallest closing-ticket letter, naming it in the detail (for
  example `S ticket bound: <= 10 changed files`) when that was binding. The issue
  bodies come from the same `gh issue view --json labels,body` read as the labels, in
  the first pass and in the pre-merge recheck.

A conflicting PR (`mergeStateStatus` `DIRTY`) is repaired by `cenci babysit`
independently of `automerge.enabled` — this fires whether or not automerge is on.
The supervisor launches `merge-repair` with `--agent claude --model opus`, including
when its selected client is Codex or OpenCode and whatever the repo's `dispatch.repos[]`
`agent`, `planAgent` and `implementAgent` say (CI repair, review and attention still use the
repo `agent`). When Claude's `merge-repair` workflow is unavailable, the PR holds before
admission with `merge-repair needs claude` (no launch, no capacity permit, no attempt counted,
`needs-input`), rechecked every tick: enable Claude or update cenci. The one-shot Claude print-mode
worker (`--print --output-format stream-json --verbose`, run under `cenci format-stream`)
exits after completion or failure, closing its window, so retries cannot stall at an
interactive prompt. Host tool permissions remain in effect. Opus fetches the actual PR base from
origin, resolves conflicts in the PR worktree, runs the affected local gates and
build/test/lint checks, and updates that branch with a SHA-pinned `--force-with-lease`.
It preserves both branches' intent and stops for a concrete unresolved decision.
The supervisor stays `running` while the repair window has a live worker and
keeps polling, without launching duplicates even if the head changes. If the worker
exits while conflicts remain, it retries at the same head SHA. A GitHub read that
reports no conflict while that worker still runs keeps the episode until it ends. It
defers CI and review repair dispatch during the conflict episode. After three repair launches,
an unresolved conflict opens a deduplicated `babysit-attention` session (once per head on
tmux, once per conflict episode on Herdr Core) and sets
`Status = "needs-input"`; polling continues so a later confirmed conflict-free state
releases the hold and resets the budget. Unknown mergeability never resets that budget.

**Behind-branch update (#1475).** A clean `BEHIND` PR (`mergeable` `MERGEABLE`,
`mergeStateStatus` `BEHIND`) with no live branch writer is caught up by `cenci babysit`
once per observed (head, base) pair, with one server-side, non-force update: the GraphQL
`updatePullRequestBranch` mutation with `updateMethod: MERGE` and `expectedHeadOid` set to
the head the tick observed, so a push by someone else in between is rejected by the
server and never merged over. It is never a rebase, a force-push, a reset or a stash, and
it never writes `automerge:ok` or any other merge grant; it runs with `automerge.enabled`
on or off (a PR updated with automerge off is never merged). The PR then waits on the
checks and feedback of the new head (no merge while any check is `pending`), and the
pre-merge recheck re-reads the head (`--match-head-commit` pin), CI buckets, feedback,
policy and the per-ticket grant on that new head. Around it:

- **Conflicts** (`DIRTY`) get zero update calls and go to the bounded `merge-repair`
  episode above, whether the conflict was there first or appeared after an update.
- **Writers.** A live `<PR>-ci-repair`, `<PR>-merge-repair`, `<PR>-babysit-review` or
  `<PR>-address-review` window, or a capacity-ledger branch-writer entry for the
  PR's branch, defers the update (`PR #<pr>: branch update deferred: <writer> active`).
  It consumes nothing and is retried on the next tick.
- **Failures.** A rejected update, a `gh` or API error or a timeout is one failed
  attempt (`branch update failed (attempt N of 3): <reason>`). There is no retry at the
  same (head, base) pair, across polls or restarts; a new base starts one new attempt.
  `UNKNOWN` mergeability, a failed read and an update whose re-read head is unchanged
  record no `updated` and consume no attempt. After three consecutive failed attempts
  the PR holds with `input needed: branch update attempts exhausted`.
- **Unsupported.** A cross-repository (fork) PR, a PR in a merge queue and an update
  refused by branch protection (a GraphQL `FORBIDDEN`) make no further attempt and hold
  with `input needed: branch update unsupported (<reason>)`, where `<reason>` is
  `cross-repository PR`, `merge queue` or `branch protection`.
- **Recovery.** Both holds set status `needs-input`, open one `babysit-attention`
  notice and are sticky across restarts and `cenci babysit stop`. The detail ends
  `; update the PR branch yourself, then cenci babysit reset <pr> re-arms the branch
  update`: update the branch yourself, then run `cenci babysit reset <pr>`, which
  clears the record (a ninth field beside the repair budgets) and re-arms the
  update. Full rules: `watch/docs/babysit.md` ("Behind-branch update").

CI repair has its own, separate budget, also capped at `fixCap` (3). A worker that
ended without the checks going green is retried at the same head, one launch per tick,
while a live CI, merge or review worker suppresses every other repair launch. After three
`ci-repair` launches, the next failing, non-conflicting tick with no live worker records `ciRepairPaused`,
sets `Status = "needs-input"` and opens one `babysit-attention` session for that
episode (`ciCapNotified` marks it sent, so later failing heads and supervisor restarts
do not reopen it; a launch that opened nothing is retried with backoff, see
[Launch target](docs/babysit.md#launch-target-1711) for Herdr Core). The supervisor does not
exit: it keeps its PID and keeps polling, reconciling review feedback, repairing
conflicts on the merge-repair budget and detecting MERGED or CLOSED. Only a fresh green
read of the current head on a tick with no conflict hold and no live CI, merge or review worker
ends the episode, including a rerun that goes green at the same head: it resets `ciFixAttempts` and
`ciRepairPending`, clears both markers and returns the status to `running`. Pending,
unknown or zero checks, read errors and a head change alone never reset it, and
automerge stays held while the CI repair is pending or a repair worker is still running.
At most one branch writer launches per tick, in the priority conflict repair, then CI
repair, then review (`babysit-review`); review feedback waits, unlaunched, until none is
live.

A denied or held tick is logged once, e.g.:

```
babysit: automerge PR #42 held: ticket lacks automerge:ok [enabled=yes label=no ci=- review=- mergeable=- headsha=- policy=- size=- files=- filecap=- lines=- protected=- method=- queue=-]
```

The bracket renders every condition-chain stage in evaluation order: `yes` passed,
`no` is the stage that failed, `-` was never reached because an earlier stage
short-circuited. Once the `ci` stage is reached, a non-zero count of `skipping`
checks renders as a suffix, e.g. `ci=yes(skipped=6)` or `ci=no(skipped=9)` —
diagnostic only, it never changes the verdict; a zero count renders the plain
`ci=yes`/`ci=no`, and an unreached `ci` stage still renders the plain `-`. A trailing
`class=<class>` appears when the hold stemmed from a `gh` failure. See
[The autonomous loop](../docs/autonomous-loop.md#reading-a-decision) for a per-key
legend.

When every condition passes, babysit merges with `gh pr merge --squash` (never
`--delete-branch` — a PR worktree still references the branch) after confirming
squash is an allowed merge method on the repo. A merge rejected by branch
protection is logged and retried on the next tick, never bypassed. A zero-exit
`gh pr merge` doesn't by itself prove the merge landed, so babysit refetches
the PR exactly once afterward and requires it to report `MERGED` **at the
head commit babysit pinned** (the same SHA `--match-head-commit` validated):
a refetch reporting `MERGED` at a *different* head commit, or with an empty
head commit, holds under its own distinct reason instead of being read as
confirmed success — another actor could have merged a different commit in
the narrow race between babysit's own validation and this refetch. A
zero-exit result that isn't `MERGED` at all on that single refetch is treated
as indeterminate, never as success. See `flow/skills/configure/references/config-schema.md`'s
`automerge` schema section for the full field reference.

Once that refetch confirms `MERGED`, babysit posts one comment to the PR
recording that the merge was automatic — the cenci attribution banner, the head
commit `--match-head-commit` pinned the merge to, and the same condition-chain
bracket the log line above renders, so the durable record on the PR and the
supervisor log agree verbatim:

```markdown
> 🤖 **cenci** — merged automatically by `cenci babysit` (automerge policy). No human approved this merge.

Squash-merged, pinned to head commit `abc1234`. Every automerge policy condition below passed on a full re-evaluation immediately before the merge was issued:

    [enabled=yes label=yes ci=yes review=yes mergeable=yes headsha=yes policy=yes size=yes files=yes filecap=yes lines=yes protected=yes method=yes queue=yes]
```

`gh` merges and comments under the operator's own GitHub account, so without
this comment an automerged PR is indistinguishable from a human clicking
"Squash and merge". For the same reason the comment is **attribution, never
proof** — it records what babysit did, it does not authenticate it (see
`flow/docs/comment-attribution.md`).

The comment is strictly post-hoc: it is posted only after the merge is already
confirmed, exactly once (a later tick short-circuits on `MERGED` before
automerge is evaluated at all), and a failed `gh pr comment` is reported in the
tick's decision detail without ever downgrading the merge or retrying it. Held,
indeterminate, and unverifiable ticks post nothing.

## Pipeline stage commands (`cenci pipeline`)

`cenci pipeline <stage> <id>` drives the implement pipeline's state machine —
the deterministic "what stage is ticket `<id>` in, what's next" logic that
used to live in the flow skill's prose now lives here instead, exercised by
Go tests rather than prompt interpretation:

```bash
cenci pipeline prepare 42            # new -> prepared (confirms the ticket exists via `gh issue view`)
cenci pipeline plan 42               # prepared -> waiting_for_plan_approval (or waiting_for_input -> waiting_for_plan_approval on resume)
cenci pipeline plan 42 --authorization held   # the same, recording who may release the plan (ticket #1464)
cenci pipeline plan 42 --authorization held --hold-reason sensitive-path --hold-match 'sensitive-path:*auth*=src/auth/x.go'   # the same, recording why it is held (ticket #1695)
cenci pipeline await-input 42        # prepared -> waiting_for_input (unattended planner escalation; ticket #826)
cenci pipeline plan 42 --approve     # waiting_for_plan_approval -> plan_approved, through the authorization gate
cenci pipeline execute 42            # plan_approved -> executed (blocked before a plan is approved)
cenci pipeline review 42             # executed -> reviewed
cenci pipeline finalize 42           # reviewed -> finalized
```

Every stage prints a structured JSON contract to stdout:

```json
{ "state": "waiting_for_plan_approval", "next_actions": [], "artifacts": [], "warnings": [], "errors": [] }
```

`next_actions`, `artifacts`, `warnings`, and `errors` are always present
(empty arrays, never `null`, when there's nothing to report). `artifacts`
currently holds only the pipeline state file's path; richer artifact
tracking is a follow-up.

Behavior:
- State persists per-repo at `.cenci/pipeline/<id>.json`, resolved from the
  **main checkout's** git root — not the current working directory's own
  `git rev-parse --show-toplevel` — so the same file is reachable whether the
  command runs from the main checkout (`prepare`/`plan`/`execute`) or from a
  linked worktree created for the ticket (`review`/`finalize`). Concurrent
  invocations for the same ticket serialize through a file lock, retried
  with deterministic backoff on contention.
- Every stage command is a monotonic no-op once the ticket's persisted stage
  is already at or past that command's target: it returns the persisted
  stage unchanged (never rewound, never jumped to the target), a
  `warnings[]` entry reading `already at stage "<current>"; <command> is a
  no-op` (`<command>` renders as `plan --approve` for the approve variant),
  empty `errors[]`, and exits `0`. The stage machine never moves backward —
  a domain error now means strictly "too early" (the persisted stage is
  before the command's required predecessor) or a corrupt/unrecognized
  persisted stage value.
- `execute` is blocked until the plan has been explicitly approved
  (`plan --approve`); running it any earlier is a domain error, not a
  transition. An unattended `execute` also refuses a held or unreadable plan
  authorization and leaves the state file unchanged (see
  [Plan authorization](#plan-authorization)).
- `plan --authorization <held|lean|trivial|lean-resumed|lean-decided>`
  (ticket #1464) records the plan-authorization record described in
  [Plan authorization](#plan-authorization), bound to the SHA-256 of the plan
  file as it stands at the call. It records even when the stage step is a
  no-op. `held` always overwrites. An autonomous kind is recorded only when the
  plan is eligible, else `held` (see [Plan authorization](#plan-authorization));
  `decision` in the output then names the effective kind (the requested one,
  `held` or a kept `human`). Over a `held` record for the same plan bytes it
  returns that record unchanged and exits `0`, and over one of the same kind it
  is a no-op. An autonomous kind over a `human` approval of the same
  bytes keeps it and adds a warning. An unattended autonomous kind (`lean`,
  `trivial`, `lean-resumed`, `lean-decided`) over an `unreadable` record is
  refused with `errors[]` and nothing is saved (recover with `cenci dispatch
  approve`); `held` still overwrites it, and an attended persist overwrites it
  and warns, naming the replaced kind. Omitting the flag leaves the recorded
  authorization unchanged, which is how a re-record of an existing plan stays
  held or approved. `human` is never accepted here.
- `plan --authorization held --hold-reason <code> [--hold-match
  <code>:<pattern>=<location>]` (ticket #1695) records why the plan is held in the
  `held` record's `reason` (see [Plan authorization](#plan-authorization)). Both flags
  repeat; `<code>` is one of `sensitive-path`, `destructive-signal`, `open-question`,
  `size`, `attended`, `interactive`, `escalated`, `inconclusive`, and a repeated code is
  kept once at its first position. A `--hold-match` is split at the first `:` and then
  the first `=`, its code must also be given as `--hold-reason` and be `sensitive-path` or
  `destructive-signal`, and it stores at most 20 matches per condition (the rest are
  counted in `omitted`). A sensitive-path pattern must be a built-in pattern literal or
  `security.sensitivePaths` and a destructive-signal location one of the four scanned
  headings, so a configured glob is never stored; the CLI checks what is stored and never
  matches a path itself. A re-plan that saves a new `held` record replaces the previous
  reason, and a bare `--authorization held` records no `reason` field. An autonomous
  kind over a reasoned `held` record for the same bytes returns it unchanged, with its
  stored reason.
- `plan --approve` is the execution-boundary authorization gate (ticket
  #1464). In an **unattended** session (`CENCI_ATTENDED=0`, see
  [Plan authorization](#plan-authorization)) a transition from
  `waiting_for_plan_approval` is admitted only for a recorded, non-held
  authorization whose hash matches the plan's current bytes; a held, changed,
  unrecorded or unreadable record returns `errors[]`, exits `1` and leaves the
  stage at `waiting_for_plan_approval`. An autonomous record must then also pass
  the [re-check at use](#plan-authorization): a failure saves a `held` record although
  the call is refused. At or past `plan_approved` (the no-op)
  it refuses only a held or unreadable record. In an **attended** session it
  records `human` (source `attended-launch`) for the current hash over a held,
  absent or changed record, keeps a matching autonomous or human one, and
  refuses an unreadable one, pointing to `cenci dispatch approve`. Adoption
  (below) goes through the same gate: an unattended adoption with no record is
  refused, an attended one records `human`.
- For a new coordinated plan, add `--new-plan-sha256 <sha256>` to the
  first `plan 42 --authorization <kind>` call. Use the digest computed
  from the worker's private candidate. The call requires the prepared
  stage, no prior authorization, no worktree or PR and one complete plan
  with those exact bytes. A competing hold or different plan stops the
  write. The ordinary persist rules above still apply to other launches.
- Coordinators use `cenci pipeline plan 42 --use-authorization <sha256>`
  followed by `cenci pipeline execute 42 --use-authorization <sha256>`.
  Both check the exact SHA-256 from the authorized handoff below against
  the plan and the existing release under the ticket lock, even on a no-op.
  Neither can record approval. A changed plan, a missing or invalid record
  or a hold stops the transition with exit 1 and leaves state untouched.
  Use the full 64 lowercase hex characters. An invalid digest, another
  stage or combining this flag with `--approve` or `--authorization` exits 2.
- `await-input` (ticket #826) is the unattended planner-escalation stage:
  `prepared -> waiting_for_input`, reusing bare `plan`'s own "too early"
  sentinel (a ticket that never reached `prepared` cannot escalate either).
  Bare `plan` accepts **either** `prepared` or `waiting_for_input` as its
  predecessor and always lands at `waiting_for_plan_approval` — the
  escalation-resume path (a human answers the open questions on the ticket,
  then planning continues) and the never-escalated path converge on the
  same target. Re-escalating a ticket already at or past
  `waiting_for_plan_approval` is the ordinary monotonic no-op (never a
  rewind): the persisted stage is returned unchanged with the usual
  `already at stage "<current>"; await-input is a no-op` warning.
- `plan --approve` self-adopts a pre-stage-tracking plan (ticket #688,
  closing #718): when the persisted stage is `new` or `prepared` — strictly
  below `waiting_for_input` (ticket #826 retargeted this gate from
  `waiting_for_plan_approval`, so a ticket already parked at
  `waiting_for_input` — escalated, blocked on a human — is never silently
  adopted) — and exactly one healthy claim resolves for `<id>` under the
  shared plan-inventory identity contract (see [Plan
  inventory](#plan-inventory) above; front matter's `status` also must NOT be
  `awaiting-input`), the persisted stage is treated as if it were already
  `waiting_for_plan_approval` before the transition runs, landing directly at
  `plan_approved` instead of failing with "invalid pipeline transition". The
  `status: awaiting-input` check (ticket #826) closes a hole the stage
  retarget alone cannot: if the `.cenci/pipeline/<id>.json` state file itself
  was deleted, the persisted stage reads as `new`/`prepared` regardless of
  what the draft on disk says, so a still-awaiting-input draft must be
  checked directly. This is purely local/offline evidence — no `gh`/`git`
  freshness re-check — and surfaces a `warnings[]` entry reading `adopted
  plan file <path> as stage "waiting_for_plan_approval" (persisted stage was
  "<old-stage>"; no prior plan approval was recorded)`; it is informational,
  not a failure. **Unified identity rule (ticket #884):** a plan file whose
  front matter carries no `ticketId` at all (a legacy plan pre-dating the
  field) is no longer exempt from adoption — it needs a `ticketId` line
  added, or a re-plan (`plan --replan`), to become adoptable again. Bare
  `plan` (no `--approve`) is unaffected and keeps its own strict
  precondition (an ambiguous/missing/malformed plan file, or a `ticketId`
  mismatch, falls back to today's unmodified error, unchanged).
- A transition that's invalid for the ticket's current stage (e.g. `execute`
  before `plan --approve`, or a ticket `gh issue view` can't find) is a
  **domain error**: the full JSON contract still prints on stdout with
  `errors` populated, and the process exits `1`.
- Malformed CLI usage (unknown/missing stage, missing or non-numeric `<id>`,
  an unrecognized flag, `--approve` on any stage but `plan`,
  `--authorization` on any stage but `plan`, together with `--approve`, or with
  a value outside its closed set (including `human`), `--hold-reason` or
  `--hold-match` with any authorization other than `held`, with `--approve` or off the
  `plan` stage, an unknown code, a `--hold-match` whose code is missing from
  `--hold-reason` or is not a pattern code, a pattern outside `A-Za-z0-9 _.*/-` (1 to 64
  characters) or off the allowlist, a location that is empty, over 256 bytes or holds a
  control character, or a trailing unexpected argument) prints a one-line hint to
  stderr and exits `2` — no JSON is printed for these, the hint never echoes the rejected
  value, and the state file stays byte-identical.

### Mechanics verbs (`label`, `worktree`, `worktree-cleanup`, `artifact`, `plan-check`, `reset`, `followup`)

Alongside the six stage transitions, `cenci pipeline` also exposes the
deterministic side-effect mechanics that used to live in flow's skill prose:
label lifecycle, worktree create/cleanup, artifact tracking, read-only
plan-file discovery/validation/freshness, and deferred-item (`Followup`)
bookkeeping. Each verb renders the same JSON contract as the stage commands,
except `followup`, which has its own `{followup, warnings, errors}` result
(see below). In an unattended session `worktree` refuses a held or unreadable plan
authorization before any git write (see [Plan authorization](#plan-authorization)).

```bash
cenci pipeline label 42 --transition working                     # verifies/claims exclusive gh assignee ownership, applies "Working"
cenci pipeline label 42 --transition input-needed                 # applies "Input Needed", removes "Working" (ticket #826 escalation swap; no ownership check)
cenci pipeline label 42 --transition planned [--trivial]          # applies "Planned", removes "Working" unless --trivial
cenci pipeline label 42 --transition in-review [--parent 10]      # applies "In Review", removes "Working"; --parent cascades to the parent ticket
cenci pipeline worktree 42 --slug add-thing                       # git worktree add .worktrees/42-add-thing -b feature/42-add-thing; reuses the recorded worktree when resuming a crashed run
cenci pipeline worktree 42 --attach /path/to/existing-worktree     # reuse mode: validates against `git worktree list --porcelain`, records Branch+WorktreePath, creates nothing
cenci pipeline worktree-cleanup 42 --slug add-thing               # removes both the worktree dir and the branch (creation-failure rollback only)
cenci pipeline artifact 42 --plan .plans/42-add-thing.md --branch feature/42-add-thing --session runId=abc123
cenci pipeline artifact 42 --get                                  # read-only fetch of the current artifacts
cenci pipeline plan-check 42 [--replan-requested|--dispatch-replan|--require-authorized] [--repo-slug OWNER/REPO]
                                                                   # discovers/validates .plans/42-*.md and classifies it
cenci pipeline reset 42   # deletes .cenci/pipeline/42.json: stage returns to "new", all recorded artifacts dropped from tracking
cenci pipeline followup 42|--ticketless --source implement|address-review --items-file PATH --pr-url URL \
    [--title-file PATH] [--area TOKEN] [--append-to N | --create] [--possibly-related N,...] [--repo-slug OWNER/REPO]
                                                                   # records deferred items on an open Followup issue: lineage dedup, guarded append, or create
```

Behavior:
- `label`'s four transitions each require the ticket's persisted pipeline
  stage to be at or past a minimum (`working` requires `prepared` or later,
  `input-needed` requires `waiting_for_input` or later, `planned` requires
  `waiting_for_plan_approval` or later, `in-review` requires `finalized`); a
  stage short of the minimum is a domain error. Unlike the stage commands,
  label transitions are never no-ops — they always perform their `gh` work
  when the minimum is met, even when reapplied from a later stage (e.g. a
  resume, a re-escalation, or a re-plan over an already-executed ticket).
  `working` additionally mirrors the `ticket-ownership` skill: verify
  exclusive gh-assignee ownership, auto-claiming only when the ticket is
  unassigned, never replacing an existing assignee. `input-needed` carries
  no ownership check (the ticket is being handed *back* to a human, not
  claimed).
- Before recording or reusing a worktree, Cenci asks Git inside the checkout
  for its top level, common directory and branch. It checks both directions
  of the `.git` link. A stale host or sandbox path can still appear in
  `git worktree list`. If verification fails after creation, Cenci leaves
  the checkout for inspection without handing it to a worker. Remove inherited
  `GIT_DIR`, `GIT_WORK_TREE` or `GIT_COMMON_DIR` overrides before starting.
  An empty repository can create its first worktree on an unborn branch.
  Attaching or resuming requires an existing branch.
- `worktree` rolls back partial worktree/branch state on add or recording
  failure. `worktree-cleanup` removes both the worktree and its branch and
  is used only on that rollback path. A failed baseline gate keeps both for retry.
- `worktree --slug` is idempotent for a crashed run (ticket #1293): when
  the target `.worktrees/<id>-<slug>` directory already exists **and** the
  pipeline state records exactly that path and the `feature/<id>-<slug>`
  branch **and** `git worktree list --porcelain` lists it as a linked,
  non-detached worktree on that branch, it reuses the worktree instead of
  failing. It creates nothing (no `git worktree add`, no branch), goes
  through the same checks as `--attach`, exits `0`, and emits the
  `warnings[]` entry `reusing existing worktree` (followed by any attach
  warning). Anything else that already exists — a directory or branch the
  state does not record, or one it records but git no longer lists on the
  recorded branch — still fails with the unchanged `worktree dir <dir>
  already exists` / `branch <branch> already exists` error, so a foreign
  worktree is never adopted. Paths are compared after symlink resolution;
  a path that cannot be resolved never matches.
- `worktree --attach PATH` (ticket #688, closing #718) is the reuse-mode
  counterpart to `--slug`: exactly one of `--slug`/`--attach` is required
  (neither or both is a usage error, exit `2` — conflicting inputs are
  never silently resolved). `PATH` (relative paths resolve against the
  main checkout root) must already be a registered worktree of this repo
  per `git worktree list --porcelain`; it never creates a worktree or
  branch, and it never attaches the **main checkout**. A path that isn't a
  registered worktree of this repo (missing, a plain directory, or a
  worktree of a *different* repo) is a domain error naming `--slug` as the
  remedy; the main checkout or a detached-HEAD worktree are domain errors
  naming the specific reason. On success it records `Branch` (derived from
  git, never trusted from a flag) and the resolved `WorktreePath` exactly
  like `--slug` does; re-attaching the same path is an idempotent no-op,
  while attaching a *different* path than what was previously recorded
  emits a `warnings[]` entry reading `replaced tracked worktree <old> with
  <new>`. `worktree-cleanup` does **not** remove an attached worktree —
  it is documented as a creation-failure rollback path only, and attach
  creates nothing to roll back.
- `artifact` records/reads `PlanPath`, `Branch`, `WorktreePath`, `PRURL`,
  `PRNumber`, and `--session KEY=VALUE` metadata (repeatable; merges into the
  persisted map without clobbering keys from earlier calls) on the pipeline
  state file.
- `plan-check` discovers the ticket's plan via the same shared plan-inventory
  contract dispatch uses (see [Plan inventory](#plan-inventory) above),
  validates the single healthy match's front matter/required sections/slug,
  and then — in order — checks `--replan-requested` first, then the front
  matter's `status` for `awaiting-input` (ticket #826: a draft persisted by
  the unattended escalation path, blocked on a human answering the open
  questions on the ticket), and only then (unless either short-circuits)
  computes a deterministic freshness verdict from git commits-behind (scoped
  to the plan's `stalenessPaths`) and the ticket's `gh issue view`
  state/`updatedAt`. The `awaiting-input` check runs with zero `git`/`gh`
  calls, same as `--replan-requested`. This read-only command leaves the
  persisted pipeline stage untouched. Its JSON
  output adds three fields beyond the shared contract: `decision` (one of
  `resume` | `stale` | `replan` | `awaiting-input` | `none` | `multiple`),
  `plan` (the validated front-matter metadata, present on every
  decision except `none` and `multiple`), and `pipeline` (ticket #1293,
  below).
  - **Authorized handoff.** Ordinary discovery reports freshness alone.
    `--require-authorized` requires readable state, a single valid plan with
    `status: planned` and an existing release for its exact bytes. Only a
    successful `resume` or `stale` includes `plan.authorizedSha256`. A stale
    plan still needs a premise check. Any other outcome, including no file
    or multiple files, exits 1 without a decision or digest. The flag is
    mutually exclusive with both replan options.
  - **`pipeline` object** (present on *every* decision, including the
    hard-stop empty one): the persisted state the implement skill routes a
    resumed run on — `stage`, `worktreePath`, `branch`, `prUrl`, `prNumber`
    (each omitted when empty/zero) and `worktreeRegistered` (always
    present). With no state file the object is exactly
    `{"stage":"new","worktreeRegistered":false}`. `worktreeRegistered` is
    `true` only when all of these hold: the recorded `worktreePath` is a
    record in `git worktree list --porcelain`, it is not the first record
    (the main checkout), it is not on a detached HEAD, its branch equals
    the recorded `branch`, and that branch still exists as a local ref
    (`refs/heads/<branch>`). The checkout must also pass the link, root and
    branch checks above. A broken checkout yields one warning and `false`.
    It is `false` without any git call when the state
    records no path or no branch. The object is purely additive: decisions,
    exit codes and every other key are unchanged. A git failure while
    listing worktrees yields `worktreeRegistered: false` plus exactly one
    `warnings[]` entry naming the failure; an unreadable or corrupt state
    file yields an object with no `stage` and `worktreeRegistered: false`
    plus one `could not read pipeline state for <id>: …` warning. A stage
    value outside the known set is echoed verbatim in `stage`.
  - **Ordinary discovery's exit-code framing deliberately deviates from the other mechanics
    verbs' blanket "errors[] non-empty → exit 1"**: `none` (no plan file
    yet — the everyday first-run outcome) and `multiple` (ambiguous — ask
    the human which file; now also covers two or more identity-based claims
    on the same ticket, not just literal duplicate filenames) both carry a
    populated `errors[]` for observability but exit `0`, since both are
    normal continuation branches, not failures. Only an empty/unrecognized
    `decision` — the plan file exists but is malformed; its freshness
    genuinely could not be determined (an invalid/unreachable
    `planCommitSha`, a git failure, or a `gh issue view` failure); the
    repo's `.plans` directory itself could not be fully read (unreadable or
    partially enumerated — see [Plan inventory](#plan-inventory) above); or
    a plan file's numeric filename prefix and front-matter `ticketId`
    disagree — is a hard-stop domain error and exits `1`. Each of these four
    sources is detectable via `errors.Is` and carries a content-distinct
    message. Usage errors (missing/non-numeric `<id>`, unrecognized flag,
    trailing positional) still exit `2` with a one-line stderr hint, same as
    every other verb.
- `--repo-slug OWNER/REPO` (`label` and `plan-check`) and `--slug SLUG`
  (worktree-cleanup, required; worktree, required unless `--attach PATH` is
  given instead) are additional flags on top of the stage commands'
  `--state-dir`/`--repo` test hooks.
- `reset` deletes the ticket's persisted state file outright — delete-everything
  semantics, not a stage rewrite: stage returns to `new` and every recorded
  artifact (branch, worktree path, PR URL/number, plan path) is dropped from
  tracking. It never refuses based on the current stage — including
  `finalized`, and including mid-run, since a human may need to rewind a
  ticket while an agent is still working — and it never calls `gh` and never
  touches labels. The branch, worktree, PR, and plan file the dropped
  artifacts pointed at all survive on disk/GitHub; they are merely untracked,
  and `reset`'s warnings enumerate exactly which ones were dropped. A
  surviving worktree is the practical consequence to watch for: a subsequent
  `cenci pipeline worktree <id> --slug <slug>` against it fails with
  "worktree or branch already exists" until the operator cleans it up.
  `reset` is idempotent — when no state file exists it is a no-op that still
  exits `0` with the warning `no pipeline state for <id>; nothing to reset`.
  It also recovers a corrupt/undecodable state file (deletes it, exits `0`
  with a decode warning), which makes it the documented remedy for the
  dispatcher's `pipeline state unreadable` skip (see
  [Pickup rules and gates](#pickup-rules-and-gates)). A delete failure (e.g.
  permissions) reports the full `{state, next_actions, artifacts, warnings,
  errors}` contract with `errors[]` populated and `state` set to whatever
  stage is genuinely still on disk, and exits `1`.
- `followup` (ticket #1339) is the deterministic bookkeeping behind implement
  Phase 9 and address-review for deferred (out-of-scope) items. It is
  stateless — it never reads or writes `.cenci/pipeline/<id>.json`, so it has
  no `--state-dir`/`--repo` hooks — and it never removes a label, adds
  `Refined` or `automerge:ok`, closes an issue, or merges two issues. Items
  and the title arrive by file only, never as command-line text:
  `--items-file` is a JSON array of `{"context": "...", "area": "..."}`
  (both non-empty, no `\n`/`\r`; an empty file or `[]` is the domain error
  `no deferred items`), and `--title-file` holds one non-empty line.
  - **Modes.** Exactly one of `<id>` (ticket mode: the origin issue number, a
    positive integer) or `--ticketless` is required; both together, or
    neither, exits `2`. Ticket mode reads the origin's milestone and labels
    (one `gh issue view <id> --json milestone,labels`), matches lineage by the
    whole body line `Related to #<id>`, and writes that line into a created
    body. `--ticketless` makes no origin read, creates with labels exactly
    `["Followup"]`, no milestone and no `Related to #` line, and matches
    lineage by the `PR:` line only (`address-review` only).
  - **Sources.** `--source` is required and each caller keeps its own
    semantics. `implement` (Phase 9) is fail-closed: an origin that already
    carries `Followup` is `skipped`/`origin-is-followup` (exit `0`, no
    mutation, so a Followup never spawns a Followup), and an unreadable origin
    is `skipped`/`origin-unreadable` (exit `1`, items echoed). `address-review`
    appends to a `Followup` origin through the guarded append, and degrades on
    an unreadable origin: it continues to lookup and create with labels exactly
    `["Followup"]` plus the warning `milestone/label inheritance skipped:
    origin metadata unreadable`.
  - **Lookup and lineage.** One `gh issue list --label Followup --state open
    --limit 200 --json number,title,body,labels,assignees` call (the same
    response also supplies cross-ticket eligibility, so no further `gh` call
    is made for it). A body line matches only when it equals `Related to
    #<id>` (or `PR: <pr-url>` for `address-review`, preferred over the
    `Related to` fallback) after removing one trailing `\r`; substrings,
    surrounding whitespace and near-misses (`Related to #70`) never match.
    With several matches the lowest number is the target and the rest are
    listed in `followup.also_matched`. A lineage (or `address-review`
    Followup-origin) match is appended to without any eligibility gate; an
    explicit `--append-to`/`--create` is then ignored with a warning, so a
    retry can never silently duplicate.
  - **Guarded append.** The target body is re-read, only items whose line is
    not already present are added (a whole line equal to `- [ ] X`,
    `- [x] X` or `- [X] X` counts as present), inserted after the last
    checklist line of `## Deferred Items` (a missing section is appended at
    the end of the body), every pre-existing line is left unchanged, and the
    edit passes `--body-file` only — never a label or milestone flag. Nothing
    missing is `noop` with zero `gh issue edit` calls.
  - **Cross-ticket gates and the two-step interface.** With no lineage match
    and `--area TOKEN`, an open `Followup` issue is an eligible candidate when
    it has no assignee, none of `Refined`, `Planned`, `Working`, `In Review`,
    `Implemented`, `Input Needed`, `Design`, `Designed`, and either its title's
    leading token before the first `:` or `(` equals `TOKEN`
    case-insensitively or one of its labels equals `TOKEN` exactly. A
    candidate with no readable area is ineligible; the origin issue and the
    lineage match are never candidates. Without `--area` no candidate is
    evaluated and the warning `cross-ticket candidates skipped: no --area` is
    emitted. If at least one candidate is eligible, the first call returns
    `needs-judgment` with the `candidates` and mutates nothing (exit `0`);
    similarity judgment stays with the caller. The caller then re-invokes
    with `--append-to N` (N must be an eligible candidate: it is re-read and
    every gate re-applied on the fresh read, and a failure is exit `1`,
    `append-target-ineligible`, zero edits) or `--create` (creates a new
    issue; never appends to a candidate). With no eligible candidate the first
    call creates directly. `--append-to` requires `--area` and cannot be
    combined with `--create`; `--possibly-related 12,15` requires `--create`
    and adds a `Possibly related: #12, #15` line to the created body.
  - **Create.** Reached only with a `--title-file` (otherwise
    `skipped`/`missing-title`, exit `1`, zero POSTs). It self-heals the label
    first (`gh label create Followup --color C5DEF5` with the
    `flow/docs/board-labels.md` description; "already exists" is success, any
    other failure is `label-create-failed` with zero creates), then POSTs
    `repos/{owner}/{repo}/issues` (or `repos/<--repo-slug>/issues`) with a
    payload of the title, the body, the inherited labels and the origin's
    milestone number (key omitted when the origin has none). Labels are
    `Followup` plus every origin label except the lifecycle, grant and
    transient labels `Refined`, `Working`, `Planned`, `In Review`,
    `Implemented`, `Input Needed`, `Design`, `Designed`, `automerge:ok`,
    `Browser`, `ui:visual-check`, `dispatch-failed`, `plan-invalid`,
    `reconcile-stuck`; when nothing is inherited the warning `milestone/label
    inheritance empty` is emitted. The body is exactly `## Deferred Items`,
    one `- [ ] <context> — `<area>`` line per item, a blank line, an optional
    `Possibly related:` line, `Related to #<id>` (ticket mode only), a blank
    line and `PR: <pr-url>` (with no `Possibly related:` or `Related to #`
    line the middle block and its blank line are omitted). After the create
    the new issue's title is re-fetched; a mismatch with the title file is
    `skipped`/`title-mismatch`, exit `1`, with the issue number in `errors`
    and no `number` reported.
  - **Retry recovery.** The create POST is a single call, never a blind retry.
    When it fails the lookup runs again (`Related to #<id>` in ticket mode,
    `PR: <pr-url>` otherwise): an issue found there is returned as `created`
    with the warning `recovered: create had already succeeded` (items it
    lacks are added through the guarded append) and no second POST; no match
    allows exactly one retry; if the recovery lookup itself fails there is no
    retry and the run fails closed (`create-failed`, exit `1`).
  - **Exit codes.** `0` for every success, including `needs-judgment` and
    `skipped`/`origin-is-followup`; `1` whenever `errors` is non-empty (any
    `gh` read or write failure, an invalid or empty items/title file, an
    unreadable `implement` origin, an ineligible `--append-to`, a title
    mismatch), with the full result still printed on stdout; `2` with a
    one-line `cenci pipeline followup: usage: ...` stderr hint and no JSON
    for malformed CLI input: a missing `<id>` without `--ticketless`, `<id>`
    together with `--ticketless`, a missing or unknown `--source`, a missing
    `--items-file`/`--pr-url`, `--append-to` together with `--create` or
    without `--area`, `--create` without `--title-file`, `--possibly-related`
    without `--create`, a malformed `--pr-url` (`https://…/pull/<n>`, no
    whitespace), `--repo-slug` (`OWNER/REPO`), `--possibly-related`
    (comma-separated numbers) or non-positive-integer `<id>`/`--append-to`,
    an empty `--area`, an unknown flag, or a trailing positional.
  - **Result object.** Every run prints one JSON object; `warnings` and
    `errors` are always arrays (never `null`):

    ```json
    {"followup":{"action":"created","number":99,"reason":"no-lineage-match",
                 "items":[{"context":"extract the retry helper","area":"watch"}],
                 "candidates":[],"also_matched":[]},
     "warnings":[],"errors":[]}
    ```

    `followup.action` is one of `created`, `appended`, `noop`, `skipped` or
    `needs-judgment`. `number` is present only for `created`, `appended` and
    `noop` (never for a mutation that did not succeed). `items` echoes the
    deduplicated deferred items (`[]` when the items file could not be
    read), `candidates` is the `needs-judgment` list of `{"number","title"}`
    (otherwise `[]`), and `also_matched` lists the extra lineage matches
    (otherwise `[]`). `reason` is a closed set:

    | `action` | `reason` | Meaning |
    |---|---|---|
    | `created` | `no-lineage-match` | no lineage match, no eligible candidate (or `--area` unset): new issue |
    | `created` | `create-flag` | `--create` after `needs-judgment` |
    | `created` | `recovered` | the POST failed but a lookup found the issue it had already created |
    | `appended` / `noop` | `lineage-match` | appended to (or already complete on) the lineage match |
    | `appended` / `noop` | `origin-followup` | `address-review` origin is itself a Followup |
    | `appended` / `noop` | `append-to` | `--append-to N` passed the gates on a fresh read |
    | `needs-judgment` | `eligible-candidates` | at least one eligible candidate; nothing was mutated |
    | `skipped` | `origin-is-followup` | `implement` origin is a Followup (exit `0`) |
    | `skipped` | `origin-unreadable` | `implement` could not read the origin (exit `1`) |
    | `skipped` | `no-deferred-items` | empty or `[]` items file (exit `1`) |
    | `skipped` | `invalid-input` | malformed options, unreadable or malformed items/title file, line break in an item or title (exit `1`) |
    | `skipped` | `missing-title` | a create was needed but no `--title-file` was given (exit `1`) |
    | `skipped` | `lookup-failed` | the open-Followup search failed (exit `1`) |
    | `skipped` | `append-target-ineligible` | `--append-to` target absent from the eligible set or failing a gate (exit `1`) |
    | `skipped` | `append-failed` | reading or editing the append target failed (exit `1`) |
    | `skipped` | `label-create-failed` | the `Followup` label self-heal failed; zero creates (exit `1`) |
    | `skipped` | `create-failed` | the POST (after its single recovery-gated retry) or the title re-fetch failed (exit `1`) |
    | `skipped` | `title-mismatch` | the created issue's title differs from the title file (exit `1`) |

    Warnings: `cross-ticket candidates skipped: no --area`, `followup search
    may be truncated at 200 results`, `milestone/label inheritance skipped:
    origin metadata unreadable`, `milestone/label inheritance empty`,
    `recovered: create had already succeeded`, and `--append-to ignored: <why>`
    / `--create ignored: <why>` when a lineage or origin route overrides the
    flag.
  - **Limits.** Dedup is best-effort beyond 200 open `Followup` issues: the
    search is capped at 200 results and a result that hits the cap only adds
    the truncation warning (it does not fail closed), so a match past the cap
    can be missed. An ambiguous POST failure (the create succeeded server-side
    but the request errored) combined with an eventually-consistent issue list
    can miss the recovery lookup, leaving a residual duplicate window that the
    single retry may turn into a duplicate; duplicates are cheap to
    consolidate later (`flow/docs/followup-triage.md`).

## Sandbox management and session launching (`cenci sandbox`, `cenci open`)

This section is the CLI reference for the sandbox surface (per
[docs/cli-conventions.md](../docs/cli-conventions.md), the shortcut table below
is the single documented copy). The launcher is implemented natively in this
binary (`internal/sandbox/launcher`); the container image and runtime assets it
launches ship with the [cenci-sandbox](../sandbox/README.md) plugin, resolved
from the installed plugin automatically (`CENCI_SANDBOX_ASSETS=<dir>` overrides
the resolution for development).

On a host with both Docker and Podman installed, every management/diagnostic
command below spans both engines instead of collapsing to one preferred
runtime: `ls`, `stop`, `prune`, `update-agent`, `update-plugins` (scoped and
`--all`), `diagnose`, and `support-bundle` all enumerate every installed
runtime and act on whichever one(s) actually own the target, so a
Docker-backed container is never invisible merely because Podman is also on
PATH. `ls` tags every row with a `RUNTIME` column, and `stop` tags every
stopped-container line as `stopped <name> (<runtime>)`; a same-name container
existing independently under both engines shows up as two distinct,
runtime-tagged entries rather than being silently deduplicated. Bare
`update-agent` and `update-agent --unpin` update the shared agent-CLI volume
in every runtime that already has it, bootstrapping it in the preferred
(Podman-first) runtime only when it exists nowhere; `update-agent --all`
instead sweeps every supported agent, refreshing its volume in every runtime
that already owns it, but never bootstraps a volume for an (agent, runtime)
pair that has none. With `update-agent --all --no-build`, runtimes whose
shared image needs a build are skipped with a recovery command. Other
runtimes still refresh. A failed per-runtime query still lets the healthy
runtime's output through, plus a stderr error and a non-zero exit — never a
silently empty result. (Launch-time runtime selection — Docker-first for
`dind` mode, Podman-first otherwise — is unaffected; see
`resolveLaunchContext` in `launch.go`.)

A bare `cenci sandbox update-agent` against a volume pinned to an exact
version (via a prior `--version`) now refuses and exits 2, naming `--unpin`
and `--version` as the ways forward, instead of silently updating past the
pin — a deliberate behavior change from earlier versions of this command.

```bash
# One-shot maintenance verbs
cenci sandbox build             # build cenci-sandbox:latest (or the repo image if <repo>/.cenci/Dockerfile exists); builds the base first if missing;
                                 # names any running sandboxes still on the superseded image
cenci sandbox build --check     # report freshness only, build nothing (0 = current, non-zero = rebuild needed or error);
                                 # used to skip unnecessary builds and flag a stale image after an update
cenci sandbox build-base        # build cenci-sandbox-base:<content-hash> + :latest alias
cenci sandbox prune             # remove superseded base tags, dangling images, stopped *-cenci-* containers
cenci sandbox prune --images    # …and prompt ([y/N], default deny) for per-repo images (cenci-sandbox-<slug>:latest)
cenci sandbox prune --volumes   # …and prompt ([y/N], default deny) for home and shared CLI volumes
                                # --images and --volumes are independent; combine them for both prompts
cenci sandbox update-agent [--agent claude|codex] [--version <exact-semver>]
                                # atomically update the host-global, workload-read-only CLI volume;
                                # refuses (exit 2) if the volume is pinned, naming --unpin/--version
cenci sandbox update-agent --unpin
                                # clear the volume's version pin (if any), then update to latest;
                                # usage error if combined with --version
cenci sandbox update-agent --all
                                # refresh every agent-CLI volume that already exists, across every
                                # supported agent and every runtime that owns it; never bootstraps a
                                # volume that doesn't exist; ignores TTL/backoff; skips a pinned
                                # volume with a notice instead of refusing; usage error if combined
                                # with an explicit --agent, --version, or --unpin
cenci sandbox update-plugins [--agent claude|codex] [--name <n>]
                                # force-refresh the plugins inside the container/volume (ttl 0)
cenci sandbox update-plugins --all
                                # refresh running sandboxes, deferring those with active Codex hooks
                                # usage error if combined with an explicit --agent or --name
cenci sandbox reseed-creds      # alias for: cenci open --reseed-creds
cenci sandbox reap-orphans      # kill container-side agent processes whose tmux pane or Herdr terminal is gone

# List / stop sandbox containers
cenci sandbox ls                # NAME/STATUS/IMAGE/RUNTIME table across every installed runtime
cenci sandbox stop              # stops every claude-cenci-*/codex-cenci-*/opencode-cenci-* container
                                 # across every installed runtime; prints "stopped <name> (<runtime>)"
cenci sandbox stop agentstack   # only containers whose name contains "agentstack"

# Launch or attach an interactive session
cenci open ch                   # claude + haiku
cenci open xs                   # codex + gpt-6.2-sol
cenci open xa                   # codex + gpt-6.3-astra
# OpenCode launches are temporarily disabled.
cenci open ch -- --resume       # forward flags after -- straight to the agent CLI
cenci open ch --dry-run -- --resume
                                 # print the exact launch commands (and posture) without creating anything
cenci open --dind                # force-enable nested Docker (Sysbox-isolated), overriding a repo's sandbox.dind config
cenci open --no-dind             # force-disable nested Docker, overriding a repo's sandbox.dind config
cenci open --add-dir ../other    # also mount ../other read-write at /repos/other and tell the agent about it
cenci open --name multi --add-dir ../a --add-dir ../b
                                 # a separate multi-repo container, leaving the default one untouched
```

Nested Docker is a **Linux-only host capability**: Sysbox must be installed on
the machine running `dockerd`, and macOS runs it inside Docker Desktop's
unmodifiable VM. On macOS a dind request — from `--dind` or from the repo's
`sandbox.dind` config — therefore does not fail the launch: the sandbox starts
without nested Docker and prints a warning naming `CENCI-SANDBOX-DIND-002`
(pass `--no-dind`, or set `"dind": false`, to silence it). Only work that
actually needs an in-container Docker daemon (Testcontainers, `docker
build`/`docker run` in tests) is affected. On Linux, an unregistered
`sysbox-runc` remains a hard launch failure with host install pointers, since
there it is a fixable setup gap. See
[the failure atlas](../docs/failure-atlas.md#cenci-sandbox-dind-002).

Claude and Codex can follow their host version across repositories with
`sandboxHostProfiles.<agent>.version.mode` set to `follow-host` and an absolute
`version.executable` in the OS account's cenci config. Each new agent process
checks the host version, including attaches to a running container. Bare updates,
`--all` and the installer refresh honor the same policy, and `--unpin` resumes
it. A failed match leaves the verified release available. See the setup example
and failure behavior in the [sandbox update guide](../sandbox/README.md#update-an-agent-cli).

Under the default managed policy, every `cenci open` launch also
best-effort refreshes an already-populated shared agent-CLI volume when it is
stale: the default TTL is 24h (override with
`CENCI_SANDBOX_AGENT_CLI_TTL_HOURS=<hours>`; `0` disables auto-refresh
entirely), and a refresh attempt is throttled to at most once per hour via a
1h `last_attempt` backoff so an offline/captive-portal host doesn't eat the
`npm` timeout cost on every launch. The refresh runs **in the background**: the
launcher starts the isolated updater detached (a short-lived container named
`cenci-agent-cli-refresh-<agent>`, auto-removed on exit) and the launch
proceeds immediately on the existing version — the next launch picks up the
refreshed CLI. This keeps a full-download refresh (the codex platform binary
is ~130MB on the wire) from stalling `cenci open` for minutes on a slow
connection; only the first-ever bootstrap of a missing/empty volume still
waits, since there is nothing to launch with until it finishes. A volume
pinned via `cenci sandbox update-agent --version <exact-semver>` skips the
refresh entirely while stale, printing a one-line notice naming the pinned
version and the `cenci sandbox update-agent <agent> --unpin` remedy to resume
automatic updates; a pinned volume still inside the TTL launches silently. A
refresh that fails to start only warns to stderr — the launch still proceeds
on the existing (already-populated) version, and a refresh that fails after
starting simply leaves the volume on its current version until the backoff
allows a retry. The staleness check (and any refresh) is skipped entirely
when attaching to an already-running scoped container, so attach stays
instant. Security note: because the shared agent-CLI updater has network
access, this makes an automatic, network-enabled CLI update happen every TTL
period on any host that keeps launching sandboxes — set
`CENCI_SANDBOX_AGENT_CLI_TTL_HOURS=0` or pin the agent's version
(`cenci sandbox update-agent --version <exact-semver>`) to opt out.

`open`'s one-token shortcuts (recognized only as the first argument):

| Shortcut | Agent | Model |
|---|---|---|
| `ch` / `cs` / `co` / `cf` | claude | haiku / sonnet / opus / fable |
| `xl` / `xt` / `xa` / `xs` | codex | gpt-6-luna / gpt-6.1-terra / gpt-6.3-astra / gpt-6.2-sol |

OpenCode is temporarily disabled; `--agent opencode` refuses, including dry runs.

Without a shortcut or `--model`, the model defaults per agent (claude→`sonnet`,
codex→`gpt-6.1-terra`, opencode→ no default, config-driven). A shortcut and a
conflicting explicit `--agent` (e.g. `open ch --agent codex`) is a usage error
rather than silently picking one; all usage errors (unknown flag, unknown
verb, stray positional, conflicts) exit 2.
Supported flags: `--agent`, `--model`, `--name`, `--shell`, `--dind`,
`--no-dind`, `--host-network`, `--add-dir`, `--reseed-creds`, `--dry-run`;
anything after a
bare `--` is forwarded to the agent CLI verbatim (this is also how
single-dash agent flags like `-p "prompt"` are passed:
`cenci open -- -p "prompt"`). For the final attach, `open` execs the
container runtime (replacing the `cenci` process) so the interactive session
owns the TTY and its exit code propagates.

**`--add-dir <path>`** (repeatable; also `cn --add-dir <path>`) mounts an
additional host directory into the sandbox so one session can work across
repositories. A container otherwise sees one repo: the git toplevel of the
launch directory, at `/workspace`. Each added directory is resolved on the
host (a relative path resolves against the current directory, and a symlink
resolves to its target), then bind-mounted **read-write** at `/repos/<slug>`,
where `<slug>` is the slugified base name of the resolved path. cenci then
forwards one single token, `--add-dir=/repos/<slug>`, per directory to Claude
Code or Codex, after the per-agent flags and before any `--` passthrough
args. (A single token, not `--add-dir /repos/<slug>`, because Claude Code's
`--add-dir` takes several values and would otherwise swallow a positional
prompt that follows.) With `--shell` the directories are still mounted, but no
flag is forwarded, since there is no agent process to receive it. The same
directory passed twice, by any spelling that resolves to one path, is mounted
once. Added directories are mounts only: the primary repo still decides the
container name, home volume and image. The mount is outside the repo scope and
read-write, so the agent can modify or delete anything in it — see
[SECURITY.md](../SECURITY.md#opt-in-weakenings).

Each of these is a usage error (exit 2, a one-line hint naming the path, no
container created and no runtime call): an empty value; a path that does not
exist or is not a directory; a path containing `:` or any non-printable
character, including a newline, other control characters and non-ASCII spaces
such as U+00A0 or U+202F (it would break the `-v src:dst` syntax or the
line-based container-state parsing); two directories whose `/repos/<slug>`
collide; a
directory that overlaps the primary workspace in either direction (the repo
root, a subdirectory of it, or a parent of it — in a non-git directory this is
the `~/Repos` workspace mount); a linked git worktree (its `.git` file points
at a host path that does not exist in the container, so the hint names the
main checkout to pass instead); and a sensitive host location, with no
override: `/`, `$HOME` or a parent of it, `~/.ssh`, `~/.gnupg`, a directory
holding or inside one that holds a credential file cenci stages (for example
`~/.claude`), cenci's own control paths (`~/.config/cenci`,
`~/.local/state/cenci`, the daemon socket directory and `~/.local/bin`), the
system directories (`/etc`, `/boot`, `/usr`, `/bin`, `/sbin`, `/lib`, `/lib64`,
`/proc`, `/sys`, `/dev`, `/run`, and on macOS `/private/etc`, `/Library` and
`/System`; `/root` too, unless `$HOME` is `/root` or inside it. With `$HOME=/root`, `/root` itself stays
refused as a parent of `$HOME` and a project directory inside it is accepted.
With `$HOME` strictly inside `/root` (for example `/root/me`), `/root`,
`/root/.ssh`, `/root/.gnupg`, `/root/.config/systemd`, `/root/.docker`,
`/root/.local/bin` and the rest of `/root`'s own credential and control
directories are refused exactly as for a home of `/root`, while `/root/me/code/x`
and other non-sensitive `/root/...` directories are accepted), the root-run host
state directories (`/var/spool`,
`/var/lib`, `/var/db`, `/nix`, `/opt/homebrew`, `/snap`), the shared parent
directories `/tmp`, `/private/tmp`, `/var/tmp`, `$TMPDIR`, `/var`,
`/private/var` and `/opt` (refused when named directly or as a parent of
another refused location, but a directory inside them, such as `/tmp/app`,
`/var/www/app` or `/opt/app`, is accepted), the runtime, tmux and agent socket
directories (`$XDG_RUNTIME_DIR`, `~/.docker`, `~/.colima`, `~/.orbstack`, the
host tmux server's `/tmp/tmux-<uid>` (or `tmux-<uid>` under `$TMUX_TMPDIR`) and
the directory of the socket named by `$TMUX`, the directory of `$SSH_AUTH_SOCK`,
`/tmp/.X11-unix` and the host emacs server's `/tmp/emacs<uid>`; the agent is
root with sudo, so a tmux socket is host code execution), and the directories whose contents run at login
(`~/.config/systemd`, `~/.local/share/systemd`, `$XDG_CONFIG_HOME/systemd`,
`$XDG_CONFIG_HOME/autostart`, `$XDG_DATA_HOME/systemd`, `~/.config/autostart`
and `~/Library/LaunchAgents`, where cenci's own autostart unit lives).
Three more classes are refused the same way, each with everything inside it:
the per-session socket directories under the temp roots (a direct child of
`/tmp`, `/private/tmp`, `/var/tmp` or an absolute `$TMPDIR` named `ssh-*`,
`tmux-*`, `emacs*`, `.ICE-unix`, `.XIM-unix`, `.font-unix` or
`com.apple.launchd.*`, matched on the start of the name only and
case-insensitively, so another session's `/tmp/ssh-XXXX` or another user's
`/tmp/tmux-<uid>` is refused while `/tmp/app`, `/tmp/sshfoo`,
`/tmp/my-tmux-notes` and `/var/tmp/build` are accepted); the directories the
host runs programs from, which are every absolute `$PATH` entry of the
launching process (the refusal names `$PATH`; an empty or relative entry such as
`.` or `bin` adds no guard, and an entry only an interactive shell adds is not
covered when `cenci` or `cn` is launched from a minimal environment)
and the developer tool homes `~/go/bin`, `$GOBIN`, the `bin` of each absolute
`$GOPATH` entry, `~/.cargo` / `$CARGO_HOME`, `~/.rustup` / `$RUSTUP_HOME`,
`~/.nvm` / `$NVM_DIR`, `~/.pyenv` / `$PYENV_ROOT`, `~/.volta`, `~/.bun`,
`~/.deno`, `~/.rbenv`, `~/.asdf`, `~/.local/share/mise`, `~/.sdkman` and
`~/.npm-global` (a relative `$GOBIN` or `$GOPATH` entry is ignored, as Go
ignores it; a relative `$CARGO_HOME`, `$RUSTUP_HOME`, `$NVM_DIR` or
`$PYENV_ROOT` resolves against the current directory); and the tool config
directories whose contents the host executes, `~/.config/git`,
`~/.config/fish`, `~/.config/tmux`, `~/.tmux`, `~/.oh-my-zsh`,
`~/.config/nvim`, `~/.vim`, `~/.emacs.d`, `~/.config/emacs`,
`~/.config/direnv`, `~/.config/environment.d`, `~/.config/containers`,
`~/.aws` and `~/.kube`, plus the `git`, `fish`, `tmux`, `nvim`, `emacs`,
`direnv`, `environment.d` and `containers` directories under an absolute
`$XDG_CONFIG_HOME` (`~/.config` as a whole is not refused, so
`~/.config/other-tool` is accepted). Each `$PATH` entry, tool home and config
directory is refused as a parent too, so a project whose own `bin` directory
is on `$PATH` (a direnv `PATH_add`, a nix dev shell, `node_modules/.bin`) is
refused as a parent of that `$PATH` entry unless you take that `bin` off
`$PATH` for the launch. A tool home or config directory that does not exist on
this host adds a harmless guard.
The directory of a socket (`$TMUX`, `$SSH_AUTH_SOCK`) is refused together with
its parents but not its children, since a socket is exposed only by mounting its
directory or an ancestor: a socket directly in `$HOME` refuses `$HOME`, not the
projects inside it. A relative `$SSH_AUTH_SOCK` or `$TMUX_TMPDIR` is resolved
against the current directory, the way ssh and tmux resolve it, and an empty one
adds no guard; a relative `$TMPDIR` or `XDG_*` value is ignored, since its
meaning depends on the directory of the tool that reads it (a documented gap:
git, for one, does use a relative `$XDG_CONFIG_HOME`). `/run` is refused as a whole, including `/run/media` where
removable drives automount, so copy such a repository elsewhere first. `/srv`,
`/mnt`, `/home` and the other directories inside `/var`, `/opt` and `/tmp`
(apart from the socket directories named above) are not refused, since
repositories live there. The list is a denylist, not exhaustive: it refuses
only the locations named above, so it does not cover other command-running
config elsewhere in `$HOME`, sockets outside the temp roots, relative `$PATH`
entries, sandboxes on the other container runtime or on another daemon or
connection of the same runtime (another `DOCKER_HOST` or `DOCKER_CONTEXT`,
rootful against rootless podman, a `podman --connection`; the other-sandbox
check below scans only the runtime connection the launch uses), or the residual window between the
pre-create re-check below and the runtime's own bind resolution (that check also cannot detect a
running sandbox's source renamed and then recreated at the old name: the old path exists again). Mount only
directories you would hand to the agent anyway. The denylist and the primary-workspace check run on
both the as-typed absolute path and the symlink-resolved path, on every
spelling of a repeated directory (so acceptance never depends on argument
order), compare path components (never string prefixes) and also match by file
identity, so a spelling such as `~/.SSH` on a case-insensitive filesystem is
refused too; a guard path whose identity cannot be read (any error other than
"does not exist" or "not a directory") counts as a match. The check fails closed: with
`--add-dir`, a non-absolute `$HOME` or a daemon socket directory that cannot be
resolved is itself a usage error, and so is a directory whose `.git` entry
cannot be read. An added directory whose slug equals the primary repo's slug
is allowed, since the primary repo lives at `/workspace`, not under `/repos/`.

Mounts are fixed for a container's lifetime, so cenci never recreates a
running container. When a scoped container is already running and its
`/repos/` mounts differ from the requested `--add-dir` set, in either
direction, the launch fails with exit 1 and no attach: `running container
'<name>' was created with a different --add-dir set; run 'cenci sandbox stop
<name>', then relaunch`. That includes a plain `cenci open` (or a dispatched
`cenci run` session) aimed at a repo whose running container was created with
added directories. The same set in a different argument order attaches
normally, and a container created before this flag existed (no `/repos/`
mounts) attaches normally when no `--add-dir` is passed. Keep multi-repo work
in its own container with `--name` (`cenci open --name multi --add-dir <path>`
uses the separate `<agent>-cenci-<slug>-multi` container) so the default one
stays unaffected. A user-supplied passthrough `cenci open -- --add-dir /x` is
still forwarded verbatim, with no translation and no mount. `--dry-run`
prints the `-v <host>:/repos/<slug>` pair and the forwarded
`--add-dir=/repos/<slug>` token without creating anything. OpenCode stays
blocked.

Two more checks guard the gap between validating a path and the runtime
binding it, in which a path component can be swapped for a symlink only by the
agent of another running cenci sandbox that mounts a parent of the target
read-write. Both apply only to a launch that creates a container with
`--add-dir`, and both fail closed. First, the launch lists the running sandboxes
on the launch runtime and reads each one's `/workspace` and `/repos/<slug>` bind
sources; a directory strictly inside one of those sources is refused with
exit 1 and nothing created, by one line naming the target, the source and the
container (`--add-dir "<target>" is inside "<source>", which running sandbox
<name> mounts read-write: …`). A directory equal to such a source, or a parent
of it, is accepted, since the other agent cannot rename its own mount point; the
source is compared as the runtime reports it, symlink-resolved and by file
identity. `cenci open --dry-run` refuses identically. A listing or inspect
failure, a mount source that is not an absolute path, or a running sandbox
whose `/workspace` or `/repos/*` source no longer exists at the path the runtime
reports, or cannot be examined on the host (stop that sandbox first), exits 1
with
`--add-dir cannot be checked against other running sandboxes: …`; the only
skipped case is a container that vanished between the listing and its inspect
(`no such container` or `no such object`). Second, after the stopped
same-name container is removed and immediately before the create, the launch
re-resolves the `--add-dir` values, which must equal the validated set (host
paths, mount points and order), and repeats the scan. Any difference exits 1
with `--add-dir directories changed between validation and container create
(validated …, now …); nothing was created`, and nothing is created; a
re-resolution failure, such as a directory deleted in between, is returned
unchanged as a usage error (exit 2, `does not exist`). Attaching to a running
container with the same set runs neither check, a launch without `--add-dir`
makes no extra runtime call, and `cenci audit --add-dir` runs neither (it
creates nothing; it does apply the denylist).

`--dry-run` renders the branch a real launch would actually take, followed by
the full `cenci audit` posture breakdown (see below), without creating any
container, volume, network, or daemon, and without attaching. It performs
read-only container-disposition probes (`ps`/`inspect`) to decide which
branch a real launch would take, then prints one of: an attach-only report
(no create argv) when a compatible container is already scoped and running;
the same hard error a real launch would return when the running container
predates the shared read-only agent CLIs; or the detached container-create
command plus the interactive agent-attach command, each clearly labeled, when
no compatible container is running. The branch decision and both argvs come
from the exact same construction helpers the real launch path calls, so they
can never drift from what a real `open` would actually run, and `--dry-run`
faithfully mirrors a real launch's own failure modes (unknown agent,
`--dind`/`--no-dind` conflicts, missing container runtime, failed dind
preflight, missing codex/opencode auth) instead of always printing a
best-effort argv. When creating a new container, whether the launch would
include cenci's wiring mounts can depend on a side effect a real launch
performs (starting the events daemon on demand) that the read-only preview
never performs itself; when that outcome can't be determined read-only, the
create argv omits the wiring mounts and the report says so explicitly instead
of claiming to be exact. Any forwarded secret env var (`OPENAI_API_KEY`,
`ANTHROPIC_API_KEY`, `CONTEXT7_API_KEY`, or a name you configured in
[`sandboxEnv.forward`](#forwarding-extra-host-env-vars-sandboxenvforward)) renders as a bare `-e NAME` — no
`=value` at all, since the runtime CLI (docker/podman) resolves `NAME`
client-side from its own inherited environment rather than from argv. This
also means the value never appears in `ps` output while an attached session
is running (the exec handoff replaces the process image via `syscall.Exec`,
so the assembled argv is what `ps` shows for the rest of the session); as
with `audit` (below), mounted host *paths* are shown in full, so review the
output before sharing it. Trailing `--` forwarded args (e.g. `cenci open -- --api-key
sk-...`) are echoed verbatim in the attach argv and are **not** redacted, so a
secret passed as a forwarded flag appears in clear — review those too before
sharing. Works with agent+model shortcuts, `--dind`, `--host-network`, and a
trailing `--` forwarded-args section.

**`cn` alias:** a copy or symlink of the `cenci` binary named `cn` defaults to
`cenci open <args>` — `cn xs` is exactly `cenci open xs`. The reserved first
argument `remote` routes to `cenci remote` instead; `cn -- remote` still forwards
`remote` to the sandboxed agent. It is the one alias binary; the retired
`cenci-sand` name is a tombstone that prints a migration map and exits 2.

### Forwarding extra host env vars (`sandboxEnv.forward`)

By default `cenci open` forwards only a built-in set of secret env var names
(`CONTEXT7_API_KEY` to every agent, `ANTHROPIC_API_KEY` to opencode,
`OPENAI_API_KEY` to codex and opencode). To forward more — a `TAVILY_API_KEY`
for an MCP server, a private-registry `NPM_TOKEN` — list their **names** in a
`sandboxEnv` block of your user fleet config, `$XDG_CONFIG_HOME/cenci/config.json`
(else `~/.config/cenci/config.json`):

```json
{ "sandboxEnv": { "forward": ["TAVILY_API_KEY", "NPM_TOKEN"] } }
```

This is a new top-level block, separate from the fleet config's `"sandbox"`
boolean (`cenci run`'s default), which is unchanged.

- **Names only, never values.** The config stores names; each value is read
  from the environment of the `cenci open` process at exec time and handed to
  the runtime as a bare `-e NAME`, so it never enters argv or `ps` output. List
  names only: a token pasted into the list is not a valid use, and a value made
  only of letters, digits and `_` would pass the name check and be echoed in
  the unset-name warning below.
- **Name rules.** Each entry must match `^[A-Za-z_][A-Za-z0-9_]*$`. `TMUX_PANE`
  and every `CENCI_*` name are reserved for the launcher and rejected. A name
  listed twice is rejected. Naming a built-in (for example `OPENAI_API_KEY`)
  is accepted: it is forwarded once, in the built-in's position, and to every
  agent rather than only the agents it is scoped to by default.
- **Per-exec, every agent.** Configured names are never on the container
  create argv; they ride only on the attach (`exec`) argv, for every agent. The
  file is re-read on every `cenci open`, so an edit takes effect on the next
  attach to an already-running container without recreating it, and a name that
  is unset or empty at that moment is simply not forwarded.
- **Always secret.** Every configured name is classified secret whatever its
  suffix: `--dry-run` renders it as a bare `-e NAME` with no value, and
  `cenci audit --json` lists it under `forwardedEnv` with `"secret": true`.
  Each name that is actually forwarded and that the built-in set would not
  already forward to the audited agent is also reported as a boundary
  weakening (see [`cenci audit`](#effective-security-posture-cenci-audit)).
- **Unset names warn, never fail.** A configured name that is unset or empty
  in the launcher's environment prints one line per name to stderr on
  `cenci open` and `cenci open --dry-run`, and the launch proceeds without it:
  `Warning: <NAME> is listed in sandboxEnv.forward but is unset or empty in this environment; not forwarding it`.
  `cenci audit` lists only what would actually be forwarded, so it stays silent.
- **`GH_REPO` is not forwarded.** A configured `GH_REPO` is skipped with one
  stderr line on `cenci open` and `cenci open --dry-run`
  (`Warning: GH_REPO is listed in sandboxEnv.forward but is never forwarded; ...`),
  and your shell's `GH_REPO` never reaches the container. The container's `GH_REPO`
  comes only from `CENCI_RUN_REPO` (set by [`cenci run --repo`](#dispatching-workflows-cenci-run)):
  both are forwarded per exec with that one value. A `CENCI_RUN_REPO` that is not
  `<owner>/<name>` exits 1 before any container-runtime call. `cenci audit` lists
  neither.
- **Fail-closed config errors.** A malformed list never launches without it.
  `cenci open`, `cenci open --dry-run` and `cenci audit` exit 1 before any
  container-runtime call, with an error naming the config path, for an
  unreadable file, unparsable JSON, a non-object top level or `sandboxEnv`, a
  non-array `forward`, a non-string element, or an invalid, reserved or
  duplicate name. The entry-level errors read
  `<path>: sandboxEnv.forward entry "--privileged" is not a valid environment variable name (must match ^[A-Za-z_][A-Za-z0-9_]*$)`,
  `<path>: sandboxEnv.forward entry "CENCI_ATTENDED" is reserved for the launcher` and
  `<path>: sandboxEnv.forward names "NPM_TOKEN" as a duplicate`. An entry
  containing `=` is a mistake that would otherwise leak a value, so it is
  reported with everything after the first `=` redacted:
  `<path>: sandboxEnv.forward entry "FOO=<redacted>" must be an environment variable name, not NAME=value; the config stores names only`.
  An absent file, an absent `sandboxEnv` or `forward` key, `null`, and `[]` all
  mean "built-in set only", with no error and no warning.
- **Any unreadable or unparsable fleet config now fails `open` and `audit`.**
  `cenci open` and `cenci audit` read this file on every run and exit 1 when it
  cannot be read or is not valid JSON, even if the broken part has nothing to do
  with `sandboxEnv`. Previously `cenci open` ignored an unparsable fleet
  config; fix or remove the file to proceed.
- **User scope only.** The list is read from the user fleet config alone,
  never from the repo's `.cenci/config.json`: a repo-committed list would arrive
  via a pull request and could forward your own credentials to an agent. It is
  honored in every workspace scope, including outside a git repo.
- **Names that override the container.** Names such as `PATH`, `HOME` or
  `LD_PRELOAD` are allowed, and a forwarded value replaces the container's own
  value for that exec session. Forward only variables you intend the agent to
  see.

See [SECURITY.md](../SECURITY.md#opt-in-weakenings) for the threat-model
rationale.

## Native remote control (`cenci remote`, `cn remote`)

Run these commands **on the development machine**, with the agent CLI installed
and signed in. They invoke the agent directly in the selected directory, without
launching a cenci container. They preserve the agent's permissions and sandbox
settings; they do not enable permission bypasses or connect to another host over SSH.
Running them inside a container still runs the agent inside that container.

`cenci remote` starts the agent without `CENCI_RUN_REPO`, and without `GH_REPO`
when it holds the same value; any other `GH_REPO` is kept. A Codex remote server
already running with these variables keeps them until you stop and start it again.

```bash
# Claude: expose this repo under its name in the app (e.g. cenci)
cn remote claude

# Serve a project, with new remote sessions created in separate git worktrees
cn remote claude --dir /path/to/repo -- --spawn worktree

# Codex: enable its background remote server, then print a pairing code
cn remote codex start
cn remote codex pair

# Stop the Codex remote server
cn remote codex stop

# Inspect the launch without requiring an installed agent or starting anything
cenci remote claude --dry-run
```

| Form / flag | Behavior |
|---|---|
| `remote claude` | Runs `claude remote-control --name <repo-name>` in the current terminal. |
| `remote codex` | Runs `codex remote-control`; its native daemon/foreground behavior applies. |
| `remote codex start\|pair\|stop` | Runs the corresponding native Codex remote-control subcommand. `pair` prints its short-lived pairing code; it does not start the daemon. |
| `--name NAME` | Optional override for Claude's remote name. Defaults to the repo directory name, including from subdirectories and linked worktrees. Uses the selected directory's name outside Git or if Git cannot be queried. Explicit empty names and use with Codex are rejected. |
| `--dir PATH` | Working directory, default current directory; supports relative paths. |
| `--dry-run` | Prints the directory and quoted argument vector without launching or requiring the agent executable. Forwarded arguments are printed verbatim, so avoid including secrets. |
| `-- agent-args...` | Forwards subsequent arguments verbatim, e.g. `cn remote codex pair -- --json` or `cn remote codex -- --no-daemon`. |

Both `cenci remote` and `cn remote` accept the same grammar. Unknown agents,
actions, flags, and extra positional arguments fail with exit 2 before launch;
missing executables or unusable directories fail with exit 1. The native agent's
output, interactive prompts, signals, and exit status pass through unchanged.
An older CLI that lacks remote control reports its own error; cenci does not
upgrade the agent or fall back to a different launch mode.

**Connecting from your phone:** select the repo-named Remote Control environment
in the Claude app's Code section to start work there. Claude also prints its session
URL and offers a QR code. `cn remote claude` from a repo named `cenci` supplies
`--name cenci` automatically; a manual label is unnecessary. Keep
the host and server running (use a persistent terminal such as tmux when starting
over SSH). Claude handles first-use consent, workspace trust, and subscription
eligibility. See the [Claude Remote Control guide](https://code.claude.com/docs/en/remote-control).

For Codex, `start` followed by `pair` exposes the native CLI pairing flow for a
compatible remote client. The feature is experimental and requires a supporting
Codex version and account. The mobile setup guide currently directs users to
enable Remote Control in the desktop app; a CLI pairing code alone is not a
guarantee that a given mobile client can connect. Follow the client's connection
flow. Codex's documented remote CLI has no equivalent session-name flag, so name
chats in the client. See the [Codex CLI reference](https://learn.chatgpt.com/docs/cli/reference#codex-remote-control)
and [remote connection setup](https://learn.chatgpt.com/docs/remote-connections).

## Diagnosing a sandbox session (`cenci diagnose`)

```bash
cenci diagnose                              # read-only report on the default (bare `cenci open`) session
cenci diagnose --name mysession             # read-only report on the claude-cenci-mysession session
cenci diagnose --name mysession --agent codex      # same, for codex-cenci-mysession
cenci diagnose --name mysession --verify           # re-run the diagnostic probes and report pass/fail instead of the full report
```

`cenci diagnose [--name <session>] [--agent claude|codex|opencode]` prints a
read-only report on a sandbox session: container status/exit, the timestamped
startup marker (surfaced verbatim, same precedence as `open`'s launch-failure
diagnostics), recent container logs, mounted volumes, daemon/event-socket
reachability, and the image base + plugin manifest versions ("unknown" when a
best-effort read fails). Omitting `--name` diagnoses the default session,
using the same scope resolution as `sandbox update-plugins`. Every failure is
annotated with a registered [error code](../docs/error-codes.md) — see the
[failure atlas](../docs/failure-atlas.md) for its recovery procedure — and a
fatal/degraded/warning severity.

`--verify` re-runs the same read-only probes behind the recovery commands
diagnose surfaces (daemon reachability, container existence) and prints a
`[pass]`/`[fail]` line per check instead of the full report, so after running
a suggested recovery command you can confirm it actually worked. Like the
full report, `--verify` never launches, attaches, or executes a recovery
command itself — only the existing read-only dial/inspect probes.

Unlike `open`, `diagnose` never launches, attaches, or wires the daemon — it
only reads. It is also a report, not a pass/fail gate: a successful render
exits 0 even when it finds fatal or degraded issues; only usage errors
(leftover positional argument, unknown flag, invalid `--agent`) and
cwd/home/runtime resolution failures exit non-zero (2 for usage errors, 1
otherwise).

Note: recent logs and mount paths in the report may contain sensitive data
(secrets, credentials, host paths) — review before sharing this output.

## Effective security posture (`cenci audit`)

```bash
cenci audit                                 # text report for the current repo/session context
cenci audit --agent codex                   # audit as codex instead of claude
cenci audit --dind                          # audit as if launched with nested Docker (sysbox-runc) enabled
cenci audit --host-network                  # audit as if launched with host network mode
cenci audit --add-dir ../other              # audit as if ../other were mounted read-write at /repos/other
cenci audit --json                          # same report as stable JSON, for scripting/CI
```

`cenci audit [--agent claude|codex|opencode] [--name NAME] [--dind] [--no-dind]
[--host-network] [--add-dir PATH]... [--reseed-creds] [--json]` reports the effective security
posture the sandbox launcher **would apply** for the current repo/agent/flags:
mounted host paths and whether each is read-only or read-write, forwarded
environment variable NAMES only (never values), network mode, credential
sources staged into the session (`~/.claude/.credentials.json`,
`~/.codex/auth.json`, `~/.config/gh/hosts.yml`, and opencode's auth file) and
whether each is present, named persistent volumes, and whether a
repository-specific image or the shared monolith image is in play.

Posture is **running when possible, planned otherwise** — a stable `basis`
discriminator (`"running"` or `"planned"`) tells you which. When the
current repo/agent's scoped container is actually running, `audit` inspects
it read-only (`ps`/`inspect` only — never a mutating call) and reports its
*real, current* mounts (ro/rw), image, network mode, nested-Docker state,
and any detectable boundary weakening (e.g. a container that was actually
launched with `--host-network`, one with a host Docker/Podman socket
mounted into it, or one with `--add-dir` mounts) — even if the current
`cenci audit` invocation didn't pass that flag. When no scoped container is running (never launched, stopped, or
stale), `audit` falls back to the same hypothetical next-launch derivation
it has always used: it reuses the same construction logic `open`/`Launch`
uses to assemble mounts, env, and network flags, and classifies the result
— no running container, built image, or container runtime is required, and
the daemon is never started. `forwardedEnv` and `reseedCreds` have no
inspect source (they only apply to the *next* exec into a container), so a
running-basis text report labels them `(next-exec — not observed from the
running container)` rather than presenting them as observed facts.

If a container IS running but its actual posture could **not** be verified
(a `ps`/daemon failure, or an unreadable/malformed `inspect` response),
`audit` still renders a full report — `basis:"planned"` plus a prominent,
non-empty `inspectWarning` — rather than either failing hard or silently
printing the reassuring default-safe baseline line. Exit stays 0 in this
case: `audit` degrades to a visible warning, never a hard failure, and never
a false "nothing to see here."

This is also the difference from `diagnose` (above): `diagnose` reports an
already-running session's raw inspected state (logs, exit code, mount paths)
as a diagnostic tool, while `audit` reports the *security posture* — running
when a container exists, otherwise the same "what would a launch apply
right now" planned answer it has always given — which is also what
[`cenci security explain`](#explain-the-security-posture-cenci-security-explain)
builds on.

Nested Docker (`--dind`, or a repo's `sandbox.dind` config) gets its own
"Nested Docker (sysbox-isolated)" section, separate from boundary
weakenings — it runs under its own sysbox-isolated OCI runtime, never
touching the host's own container runtime, so it is not an equivalent risk.
On a host that can never register `sysbox-runc` (macOS), that section
reports `source: platform-unsupported` with a note explaining why — an off
state deliberately distinct from the plain `off` a repo that never asked for
dind reports.
`--host-network`, `--add-dir`, each
[`sandboxEnv.forward`](#forwarding-extra-host-env-vars-sandboxenvforward) name
that would actually be forwarded and that the built-in set alone would not
forward to the audited agent (`option: "sandboxEnv.forward"`, one entry per
name, in both `basis:"planned"` and `basis:"running"`), and, for a running
container only, a mounted host Docker/Podman socket are reported as
**boundary weakenings**, and the text report visually marks them (`⚠`) instead of
burying them in a flat list; the default-safe baseline (no weakenings active)
is reported explicitly, not just omitted. `cenci audit --add-dir <path>` (repeatable, same validation
and usage errors as `cenci open --add-dir`) lists one weakening per added
directory in the planned posture, as
`--add-dir active=true: <host path> -> /repos/<slug>: <effect>`; its mount
appears in `mounts` with kind `added-dir`, read-write. For a running container,
every mount under `/repos/` is reported the same way with `basis:"running"`,
even if the current invocation passed no `--add-dir`. Planned and observed
entries come from the same classified mounts, so they agree.

`cenci audit --json` emits the same data with stable field names
(`basis`, `agent`, `scope`, `image`, `workspace`, `network`, `dind`,
`mounts`, `volumes`, `env`, `forwardedEnv`, `credentialSources`,
`boundaryWeakenings`, `azureCredentials`, `azureContainerStaging`, `reseedCreds`,
`inspectWarning`) suitable for
scripting or CI checks. An `--add-dir` entry in `boundaryWeakenings` carries
`"option":"--add-dir"`, `active`, `effect`, and the structured `hostPath` and
`containerPath` of the mount it describes; those two fields are omitted from
every other entry (`--host-network`, `sandboxEnv.forward`, the host-socket
mount), whose JSON is
unchanged. With nothing weakened the field is `"boundaryWeakenings":[]`, never
`null`. As with the text report, no field ever carries a
secret or credential *value* — only names, paths, and presence/status
booleans. `basis` is always present (`"running"` or `"planned"`, never a
third value). `inspectWarning` is present with a non-empty string only
when a running container's actual posture could not be verified (see
above); it is omitted entirely otherwise, so `jq 'select(.inspectWarning)'`
is a reliable "flag me if inspection failed" check. Each `credentialSources`
entry carries `type`, `hostPath`, `present` (host file is a readable regular
file), `probe` (`"present"` | `"missing"` | `"error"` — distinguishes a
missing file from an unreadable/stat-error one), `applicable` (whether this
credential type applies to the selected `--agent`), and `staged` (whether it
is actually staged into this session by the real mount plan). The
`azureCredentials` object (always present, #1803) is the launcher's one Azure
staging decision, shared with #1751 and #1754: `staged` (boolean), `reason` and
`remedy` (a one-line fix, empty when staged). `reason` is `staged` or the first
check that fails, in order `not-requested`, `denied`, `no-grant`,
`capability-unsupported`, `capability-unverifiable` or `capability-stale`. It is the
decision the **next** launch will take, also on a `running` basis; it says nothing
about what a home volume already holds, so `staged:false` does not mean no Azure
login is present there (copies seeded under a host grant are kept in the home
volume, which repositories with the same directory name share, and `cenci open`
warns about them before attach; see
[sandbox/README.md](../sandbox/README.md#withdraw-the-grant)).
`azureContainerStaging` is what the running container was created with, taken
from its inspected mounts (#1894): `staged` when an Azure staging file is mounted,
`none` when none is. It is present only on a `running` basis and omitted on a
`planned` one. `none` does not mean the home volume holds no Azure copies. On a
`running` basis the text report prints it as
`azure staging (running container): <value>`, directly above the decision, which
it labels `azure staging (next launch):`; on a `planned` basis the decision is
labelled `azure staging:`. Each `env`
entry carries `name` and `secret` (whether the name is classified
secret-bearing; no built-in secret is a create-time name today, so this is a
guard that still flags one if it ever appears there), matching how
`forwardedEnv` is already classified.

**Migration notes (additive, backward compatible):** `basis` and
`inspectWarning` are new top-level fields (ticket #627) — existing
consumers that don't check them keep working unchanged, since a
runtime-less environment (no container runtime installed) always reports
`basis:"planned"` with `inspectWarning` omitted, matching `audit`'s
behavior before this change. Scripts that want to distinguish an inspected
running container's real posture from a hypothetical plan should start
checking `basis`. `present` keeps its original meaning and does not by
itself tell you whether a credential is mounted — a credential can be
`present:true` but `staged:false` (e.g. Codex auth is present on host but
the selected agent is Claude). Scripts and tools that need "is this
credential actually mounted" must check `staged`, not `present`. `probe`
distinguishes a genuinely missing file (`"missing"`) from an
unreadable/stat-error one (`"error"`); both previously collapsed into
`present:false`. Create-time `env` entries now mark secret-bearing names
with `secret:true`, the same classification forwarded exec env already had.
`CONTEXT7_API_KEY` is no longer a create-time variable, so it is reported
under `forwardedEnv`, not `env`; the key shapes are unchanged.

Like `diagnose`, `audit` is read-only and exits 0 on a successful render;
usage errors (e.g. `--dind` with `--no-dind`, `--dind` outside a
repo-scoped session, or a rejected `--add-dir` path) exit 2, and a config
error exits 1 before any container-runtime call: a malformed
`sandboxEnv.forward` list, or any unreadable or unparsable user fleet config
(see
[Forwarding extra host env vars](#forwarding-extra-host-env-vars-sandboxenvforward)).

## Explain the security posture (`cenci security explain`)

```bash
cenci security explain                      # plain-language report for the current repo/session context
cenci security explain --agent codex        # explain as codex instead of claude
cenci security explain --dind               # explain as if launched with nested Docker (sysbox-runc) enabled
cenci security explain --host-network       # explain as if launched with host network mode
```

`cenci security explain [--agent claude|codex|opencode] [--name NAME]
[--dind] [--no-dind] [--host-network] [--reseed-creds]` renders the same
posture `cenci audit` derives as a plain-language "why this is/isn't safe"
narrative instead of a tabular report: it reuses `audit`'s posture-detection
logic verbatim, adding no new detection, only prose. It explicitly states
whether it is narrating the scoped container's **observed running state**
(inspected directly) or a **plan** for the next launch (no running scoped
container was found, or its state could not be verified) — the same
`basis`/`inspectWarning` distinction `cenci audit` reports as JSON fields,
narrated instead of tabulated. The narrative opens with the threat-model
framing from [SECURITY.md](../SECURITY.md) — the container, not the agent's
own permissions, is the isolation boundary, since the agent runs unattended
with no per-command approval — then walks through one paragraph per posture
element (workspace/home mounts, other mounts such as the cenci
socket/binary/gitconfig and named volumes, network mode, credential
sources, and forwarded env var names — labeled `(next-exec — not observed
from the running container)` when the basis is running, since forwarded env
only applies to the *next* exec), a dedicated "Nested Docker
(sysbox-isolated)" section explaining why dind is not a boundary weakening,
and a closing boundary-weakenings block that visually marks any opt-in
weakening (`⚠`) or states the default-safe baseline explicitly when none
apply (suppressed in favor of a prominent inspect-failure warning when the
running container's actual posture could not be verified).

The network paragraph states the same guarantee [SECURITY.md](../SECURITY.md)
does: the default bridge network uses a separate network namespace and
publishes no inbound ports, but outbound connections initiated from inside
the container may still reach routable host, LAN, or internet services,
depending on your container runtime and firewall configuration — this is
*not* a claim of complete host isolation or universal outbound-only
enforcement. `--host-network` additionally states what changes: a *shared*
host network namespace, loss of network namespace separation, and
host-`localhost` exposure, with the blast-radius warning kept front and
center.

`cenci security explain` has no `--add-dir` flag, but when the scoped
container is running with `/repos/` mounts it narrates them from the shared
observed posture: the workspace paragraph says the repo is bind-mounted
together with the additional host directories listed under boundary
weakenings (instead of claiming only the repo is mounted), and each
`--add-dir` entry is followed by a blast-radius note — the agent can read,
modify and delete everything in that directory, outside the repo scope, for as
long as the container runs.

```
cenci security explain: agent=claude scope=my-repo basis=planned

This report describes a plan for the next launch: no running scoped
container was found (or its state could not be verified), so nothing below
reflects observed state — it is what the launcher WOULD apply.

Threat model:
The container is the security boundary, not the agent's own permissions.
The agent runs unattended, with no per-command approval prompts, so isolation
relies entirely on the container standing between the agent and the host — see
SECURITY.md for the full threat model this narrative paraphrases.

Workspace and home:
Only the current repo (/home/me/my-repo) is bind-mounted into the container at
/workspace — not your whole host filesystem. ...

...

Boundary weakenings: none (default-safe baseline)
```

Like `audit`, `explain` is read-only — it never launches, attaches, or wires
the daemon — and it never prints a credential or secret *value*, only names,
paths, and presence/status, the same as `audit`'s text and JSON reports.

## Support bundle (`cenci support-bundle`)

```bash
cenci support-bundle                        # write ./cenci-support-bundle-<UTCstamp>.tar.gz
cenci support-bundle -o /tmp/bundle.tar.gz  # write to a specific path
cenci support-bundle --yes                  # skip the confirmation prompt
```

`cenci support-bundle [--output|-o PATH] [--yes|-y]` collects a single
sanitized diagnostic archive covering the whole host + sandbox fleet, for
attaching to a bug report: cenci and container-runtime versions, host
environment variable NAMES only (never values), daemon reachability,
config.json (or a "(not found ...)" placeholder), and, for every known
sandbox container, a read-only `cenci diagnose`-style report plus its tailed
boot log (`<runtime> logs --tail 500`).

Before writing anything, it prints a manifest to stdout — every entry's name
and byte size, the container count, and a review-before-sharing caveat — then
asks for confirmation (`Write bundle to <path>? [y/N]`, prompted on stderr;
default-deny unless `--yes`). Collection is entirely in-memory: nothing
touches disk until the archive itself, which refuses to clobber an existing
file at the target path and defaults to
`./cenci-support-bundle-<UTCstamp>.tar.gz` in the current directory.

Only the environment variable NAMES collected in `environment.txt` are a hard
sanitization guarantee. Everything else — `logs/boot-*.log`, `config.json`,
and each container's `diagnose-*.txt` — is collected verbatim and may contain
secrets (API keys, tokens echoed at container boot, credentials stored in
config) or host paths. Review the archive before sharing it.

## Installer integration (`cenci doctor`, `cenci update`, `cenci uninstall`)

```bash
cenci doctor      # check prerequisites and installed stack components, change nothing
cenci update      # update installed plugins and restart the daemon
cenci uninstall   # remove installed plugins, PATH links, daemon, and config
```

All three shell out to the `cenci-installer` wrapper script installed on `PATH` (see
the [root README](../README.md)), forwarding the mode — `cenci doctor` runs
`cenci-installer doctor`, `cenci update` runs `cenci-installer update`, `cenci
uninstall` runs `cenci-installer uninstall` — with stdio inherited and the wrapper's
exit code propagated. This gives you a single entry point (`cenci
doctor`/`update`/`uninstall`) that reaches the same installer logic as running
`cenci-installer doctor`/`update`/`uninstall` directly. `cenci doctor` and `cenci
uninstall` take no flags or extra arguments (exit 2 if given any); `cenci update`
forwards a fixed set of flags (`--yes`/`-y`, `--build`/`--no-build`,
`--lazyboards`/`--no-lazyboards`, `--host-ccline`/`--no-host-ccline`, and
`--host-permissions`/`--no-host-permissions`). The host flags opt into a Claude
status line and persistent GitHub command grants; see
[optional host setup](../docs/getting-started.md#optional-host-status-line-and-github-permissions).
Destructive flags like `--yes` and `--lazyboards`
are not forwarded by `cenci uninstall` — invoke `cenci-installer uninstall` directly
if you need them. The tmux defaults flags are the same: `--tmux-defaults` and
`--no-tmux-defaults` go to `cenci-installer` directly (for example
`cenci-installer update --tmux-defaults` or
`cenci-installer uninstall --yes --no-tmux-defaults`), not through `cenci update`.
To install only the tmux defaults, without the rest of an install or update, run
`cenci-installer tmux-defaults`. `--only` and `--no-tmux-defaults` are usage
errors with it (exit 2); other flags have no effect.

`cenci doctor` reports the tmux defaults state (`tmux defaults installed`, modified
locally, present but not cenci-managed, or not installed) and never fails on it. If `cenci-installer` isn't on `PATH`, all three exit 1 with a clear
error instead of silently doing nothing — re-run the [installer](#installation) to
create it.

`cenci doctor` also prints one `Herdr Core:` line from
[`cenci autonomy core`](#set-up-automatic-implementation-on-this-host). The line is
informational and never changes doctor's exit status. `ready` is ok, with the
reason. `unverified` is a warning with the reason, whether it holds work and the
next action, including for a newer Core that holds nothing. `unavailable` is the
same warning and adds that Core is needed only on a host that runs agents. A
`cenci` binary that lacks the command gets a warning naming `cenci update`. When
the report fails or times out, or no `cenci` binary is found, doctor warns that
Core was not checked. Inside a sandbox it says to check Core on the host. Only
standalone `cenci doctor` prints this line; the check that runs before an install
does not.

The host binary is selected from the active cenci-watch installation records;
old cache timestamps cannot override the installed version. With both clients
installed, the newer active version supplies the shared binary. If provisioning
fails, the installer preserves an available older binary but exits nonzero with
an incomplete-update message. See [update recovery](../docs/getting-started.md#troubleshooting-cenci-update-reports-success-but-the-version-never-changes).

Before updating existing Codex plugins, close Codex and any shared app-server.
The installer checks for running Codex processes before marketplace changes
and again before replacing Flow or Watch. Keep Codex closed until the update
finishes so that a session cannot lose its trusted hook paths. See the
[update and trust instructions](../docs/getting-started.md#update).

`cenci update` also best-effort refreshes plugins in every currently running
sandbox container (`cenci sandbox update-plugins --all`, after the image
build/daemon-restart steps), so an already-running sandbox doesn't stay on a
stale plugin cache until you manually run `cenci sandbox update-plugins`. A
per-container refresh failure warns and leaves the rest of the update running.
If a container cannot confirm that Codex is idle, the refresh skips it.
Close Codex there and rerun `cenci sandbox update-plugins --all`.
The installer passes `--require-idle-codex` to prevent older binaries
from refreshing hooks without this check. Direct invocations always
enforce the same check. It cannot be disabled.

After refreshing plugins, `cenci update` runs
`cenci sandbox update-agent --all --no-build` to refresh existing agent CLI
volumes. It defers a runtime's refresh if its shared image needs a build.
Run `cenci sandbox update-agent --all` to finish later, or pass `--build` to
`cenci update` to allow builds during the update. A refresh failure warns
and lets the rest of the update continue.

## Advanced / development

The marketplace install above provisions the binary and daemon automatically. You
only need this section to install the binary by hand (e.g. Codex-only setups),
hack on cenci-watch, or run against a local plugin directory.

### Install the binary manually

```bash
go install github.com/matteobortolazzo/cenci/watch/v2@latest
```

Or build from source:

```bash
git clone https://github.com/matteobortolazzo/cenci.git
cd cenci/watch
make build
```

### Verifying release provenance

Every `watch/vX.Y.Z` release publishes a [SLSA build provenance
attestation](https://slsa.dev/spec/v1.0/provenance) covering all release
tarballs, generated in CI by `actions/attest-build-provenance` from
`.github/workflows/watch-release.yml`. This lets you confirm a downloaded
tarball was actually built by this repo's CI from the tagged commit, not
tampered with or substituted post-build. It complements — and is independent
of — the installer's existing `checksums.txt` verification, which only proves
the file matches what CI uploaded, not who built it.

Verify a downloaded tarball with the [GitHub CLI](https://cli.github.com):

```bash
gh attestation verify cenci_<ver>_<os>_<arch>.tar.gz --owner matteobortolazzo
```

For example, for the `1.6.0` Linux amd64 tarball:

```bash
gh attestation verify cenci_1.6.0_linux_amd64.tar.gz --owner matteobortolazzo
```

For a tighter guarantee that binds verification to this exact repo (rather
than any repo owned by `matteobortolazzo`), pass `--repo` instead:

```bash
gh attestation verify cenci_1.6.0_linux_amd64.tar.gz --repo matteobortolazzo/cenci
```

A successful verification reports the workflow run and commit that produced
the artifact.

### Run against a local plugin directory

`make plugin-bin` builds the current source into `plugin/bin/cenci` and stamps
the version marker, so `claude --plugin-dir ./plugin` uses your local build instead
of downloading a released artifact:

```bash
make plugin-bin
claude --plugin-dir /path/to/watch/plugin
```

### Daemon lifecycle (`cenci daemon start|stop|restart|status|hook-health|model-switches`)

When you install the binary by hand, start the daemon once (the marketplace plugin
does this for you via `EnsureRunning`, which spawns `cenci daemon start` detached
on demand):

```bash
cenci daemon start            # foreground; run in background or a dedicated pane
cenci daemon start -v         # verbose logging
cenci daemon start -v --json  # verbose logging, structured JSON lines instead of plain text
cenci daemon                  # bare "daemon" acts as "start"
```

**BREAKING**: bare `cenci` (no subcommand) and unrecognized top-level
flags/subcommands used to fall through to running the daemon in the foreground. They
now print usage and exit 2 instead — the daemon only starts via the explicit `daemon`
subcommand group. Update any script or shortcut that ran bare `cenci` to run
`cenci daemon start` (or `cenci daemon`) instead.

`daemon start` writes a PID file at `<socket dir>/cenci.pid`
once it has become the one live daemon (never on the "already running" no-op path
below), and removes it on clean shutdown (SIGINT/SIGTERM). A second `cenci
daemon start` against a socket that's already bound is a safe no-op — it detects the
running daemon, logs "daemon already running", and exits without disturbing it or
touching the PID file.

The socket dir resolves through a three-tier chain: `$CENCI_SOCKET_DIR` (used
verbatim, if set), then `$XDG_STATE_HOME/cenci/run` (default
`~/.local/state/cenci/run`), and only when that state tier is itself
unresolvable does it fall back to `/tmp/cenci-<uid>/cenci`. Run `cenci
socket-dir` to print the resolved path for the current environment.
Resolution now hard-errors (no silent fall-through) when the state root or
the tmp base is a symlink, a non-directory, foreign-owned, or
group/other-writable — a pre-planted directory there is treated as hostile,
not merely unusable. `CENCI_SOCKET_DIR` bypasses the tier chain, not the
hardening: point it at a real (non-symlink), self-owned directory at mode
`0700`. If you deliberately symlink `$XDG_STATE_HOME/cenci` (e.g. a dotfile
manager), set `CENCI_SOCKET_DIR` to a real directory instead — pointing it at
that same symlink still hard-errors.

```bash
cenci daemon stop      # SIGTERM, then SIGKILL if still alive after a few seconds; exits 0 whether or not anything was running
cenci daemon restart   # stop (if running), then spawn a fresh detached daemon and wait for it to come up (with the login service enabled: restart through the service manager instead; exit 1 without touching the daemon when the service state cannot be read)
cenci daemon status    # running/not-running + PID; exits 1 when not running
cenci daemon hook-health  # read-only hook-delivery diagnostics; exits 0 whenever it renders
cenci daemon install-service    # start the daemon at login and restart it if it crashes (see "Login service" below)
cenci daemon uninstall-service  # remove that login service
cenci daemon service-status     # read-only: first line is service: enabled|disabled|not-installed|unsupported
cenci daemon model-switches [--session <id>]  # read-only Claude Code model switches of a session; exit 0/1/2
```

`daemon stop` determines liveness via the same event-socket dial `EnsureRunning`
uses, then reads the PID file, sends `SIGTERM`, and polls (bounded, a few seconds)
before escalating to `SIGKILL`. If the PID file is missing or stale but the socket
reports a live daemon, it falls back to a `pgrep -f` process-table scan. The PID
file is always removed once it's known stale.

| Flag | Default | Description |
|------|---------|-------------|
| `-v` | `false` | Verbose logging |
| `-json` | `false` (or `CENCI_LOG_JSON`, see below) | Emit `-v` start/signal lines as structured JSON (`{timestamp, severity, code, message}`) instead of plain text |
| `-event-socket` | `<socket dir>/cenci-events.sock` (see the socket-dir chain above) | Event socket for hook notifications |
| `-socket` | `<socket dir>/cenci.sock` (see the socket-dir chain above) | Broadcast socket for widget clients |
| `-sweep` | `1` | Stale session reconciliation interval in seconds |
| `-session-ttl` | `2h` | Idle TTL for paneless sessions (Go duration); sessions without a pane are expired after this duration if no `SessionEnd` fires |
| `-reap-interval` | `5m` | Period of the sandbox orphan-reap backstop (Go duration); `0` disables it, leaving only the startup and pane-gone triggers |
| `-window-cleanup-interval` | `2m` | Period of the finished-ticket window-cleanup pass (Go duration; see [Automatic cleanup of finished tickets](#automatic-cleanup-of-finished-tickets)); `0` (or any non-positive value) disables it |
| `-worktree-cleanup-interval` | `10m` | Period of the finished/stale worktree-cleanup pass (Go duration; see [Automatic worktree cleanup](#automatic-worktree-cleanup)); `0` (or any non-positive value) disables it |
| `-style-running` | `fg=blue,dim` | tmux style for running state (inactive windows) |
| `-style-done` | `fg=green,dim` | tmux style for done state (inactive windows) |
| `-style-input` | `fg=red,dim` | tmux style for need-input state (inactive windows) |
| `-style-idle` | `dim` | tmux style for idle state (inactive windows) |
| `-symbol-running` | `▶` | Symbol shown in status bar indicator |
| `-symbol-done` | `✓` | Symbol shown in status bar indicator |
| `-symbol-input` | `!` | Symbol shown in status bar indicator |
| `-symbol-idle` | `~` | Symbol shown in status bar indicator |

(Flags above apply to `daemon start`; `stop`/`restart`/`status`/`hook-health`/
`service-status` take no flags — they always resolve the default socket/PID/state
paths — `model-switches` takes only `--session`, and `install-service`/
`uninstall-service` take only `--force`. An extra argument or an unknown flag is a
usage error, exit 2.)

`CENCI_LOG_JSON=1` sets `-json`'s default without passing the flag; an
explicit `-json`/`-json=false` on the command line always overrides the
environment variable. Only `daemon_cmd.go`'s own
`-v` start/signal lines (the startup announcement, the shutdown-signal line,
and the PID-file warning) go through the JSON seam — the daemon's own
internal event/sweep/attention `-v` logging is unaffected and stays plain
text.

#### Login service (`cenci daemon install-service|uninstall-service|service-status`)

Without a login service the daemon only starts when the first agent session's
`SessionStart` hook spawns it, so after every login nothing listens until then
(`cenci widget-json` consumers have no daemon, tmux windows get no
`@cenci-symbol`), and a crashed daemon is never restarted. The login service
closes both gaps with a systemd user unit on Linux and a launchd agent on macOS.
Both run the stable launcher `~/.local/bin/cenci daemon start`, which the bootstrap
relinks on every version bump, so the service survives updates.

```bash
cenci daemon install-service              # write, enable and start the service
cenci daemon install-service --force      # also replace a file cenci did not write
cenci daemon uninstall-service [--force]  # disable, stop and remove it
cenci daemon service-status               # read-only; always exits 0
```

| | Linux (systemd user unit) | macOS (launchd agent) |
|---|---|---|
| File | `cenci-watch.service` in `$XDG_CONFIG_HOME/systemd/user/` (default `~/.config/systemd/user/`) | `~/Library/LaunchAgents/io.github.matteobortolazzo.cenci-watch.plist` |
| Start | `systemctl --user daemon-reload`, then `systemctl --user enable --now cenci-watch.service` | `launchctl bootstrap gui/<uid> <plist>` |
| Remove | `systemctl --user disable --now cenci-watch.service`, delete the file, `daemon-reload` | `launchctl bootout gui/<uid>/io.github.matteobortolazzo.cenci-watch`, delete the plist |
| Restart | `systemctl --user restart cenci-watch.service` | `launchctl kickstart -k gui/<uid>/io.github.matteobortolazzo.cenci-watch` |
| Crash restart | `Restart=on-failure` (a `daemon stop` exits 0 and is not restarted) | `KeepAlive` → `SuccessfulExit` false |
| Child processes | `KillMode=process`: a service restart leaves host babysit supervisors and a daemon-started tmux server running | `AbandonProcessGroup` |
| Log | journald: `journalctl --user -u cenci-watch.service` | the daemon's stderr only, when the launchd agent started the daemon, to `~/Library/Logs/cenci-watch.log` (the directory must exist, cenci does not create it; not rotated, no stdout); re-run `cenci daemon install-service` to add it to an existing agent |

`install-service` prints `service installed and started`, or `service already
installed` when an identical file was already there (it still runs `enable --now`
or `bootstrap`, which is harmless). `uninstall-service` prints `service removed;
the daemon starts again on your next agent session or with: cenci daemon start`,
or `service not installed` (with no service-manager calls) when there is nothing to
remove; it does not respawn the daemon.

`service-status` prints the token `service: <state>` as its first line:

| Token | Meaning |
|---|---|
| `service: enabled` | A file is at the cenci path and the manager reports it enabled (systemd) or loaded (launchd). |
| `service: disabled` | A file is at the cenci path but the manager does not have it enabled or loaded. |
| `service: not-installed` | No file at the cenci path. |
| `service: unsupported` | No usable service manager: inside the cenci sandbox, `systemctl` missing or `systemctl --user show-environment` failing (WSL without systemd, a container), `launchctl` missing or no `gui/<uid>` domain (an SSH-only session), another OS, or the manager could not be read (a timeout). |

A file at the cenci path counts as installed whoever wrote it. `cenci doctor` turns the
token into one extra line after the running/not-running line (and stays silent on a
binary that predates `service-status`).

- **Captured environment.** The service runs with a minimal environment, so
  `install-service` copies `PATH` (the daemon shells out to `tmux`, `gh` and
  docker/podman) and, only when set in the invoking shell, `CENCI_SOCKET_DIR`,
  `XDG_STATE_HOME` and `XDG_CONFIG_HOME` (the socket directory resolves from them). Re-run
  `cenci daemon install-service` after your `PATH` changes to rewrite the captured values (a marked
  file whose content differs is rewritten), then `cenci daemon restart` so the running daemon picks
  them up. A value containing a newline, `"` or `\` is rejected (exit 1, naming the variable, nothing written); in
  the unit a `%` is written as `%%`, in the plist values are XML-escaped.
- **The marker and `--force`.** A written unit starts with `# Managed by cenci daemon install-service`
  (the plist carries the same text as an XML comment on the line after the XML declaration).
  `install-service` and `uninstall-service` refuse, with exit 1 naming the path and `--force`, to
  touch an existing file without that marker, such as a hand-written `cenci-watch.service`, and leave it
  byte-identical. `--force` replaces or removes it.
- **Handover.** If a daemon is already running without supervision, `install-service`
  stops it before enabling the service (otherwise the service's own start would hit the
  already-running path, exit 0 and go inactive) and waits up to 3s for the event
  socket. On systemd this happens on every run; on launchd, when the agent is already loaded and
  the plist is unchanged, `install-service` does not hand over, so use `cenci daemon restart`,
  which does. A daemon the active unit already owns is left alone. The `SessionStart`
  bootstrap hook is unchanged: with the service running, its `cenci daemon start`
  takes the already-running path and exits 0.
- **Service-aware `restart`.** With the service enabled, `cenci daemon restart` (and so the
  installer's update path) restarts through the service manager and never spawns an unsupervised
  daemon. It hands over like `install-service`: when a daemon is already running but the unit is
  inactive (systemd: `is-active` fails; launchd: the agent's job is not `state = running`), it stops
  that daemon first, so the manager's own start does not hit the already-running path. A daemon the
  active unit owns is not stopped. With no service installed it behaves exactly as before.
  `restart` refuses to bypass a login service whose state it cannot read. When a cenci unit file or
  plist exists but the manager did not answer cleanly (a service-manager command timed out, or
  `systemctl --user show-environment` failed on a systemd-booted host with no user bus, such as an
  SSH shell), it exits 1 and leaves the running daemon, and the PID file, alone, because stopping the
  supervised daemon to spawn another would leave an unsupervised daemon next to an enabled service.
  Stderr is one line, `cenci daemon restart: cannot read the login service state (<reason>); not
  restarting outside the service — retry, or run: <command>`, where the command is the manual
  restart: `systemctl --user restart cenci-watch.service` on Linux, or
  `launchctl kickstart -k gui/<uid>/io.github.matteobortolazzo.cenci-watch` on macOS. A host with no
  cenci unit file or plist, no `systemctl`/`launchctl`, no systemd boot, or a clean `disabled` read
  is not doubtful and takes the stop-then-spawn path. The installer's update path shows that
  error and ends with a failed update; it falls back to `pkill`+`nohup` only when `daemon restart`
  exits 2, a binary that predates the `restart` subverb.
- **Failure modes.** Inside the sandbox (`CENCI_SANDBOX=1`) `install-service` and `uninstall-service` exit 1 with
  `not supported inside the cenci sandbox` and write nothing. A missing `~/.local/bin/cenci` exits 1
  naming that path, with nothing written. Without a systemd user manager, `install-service` exits 1 with
  `no systemd user manager available`. A failing `systemctl`/`launchctl` call exits 1 naming the command.
  A crash-restart race is possible: a hook can spawn an unsupervised daemon in the 1s before
  the manager restarts the crashed one, and the unit's start then goes inactive; run
  `cenci daemon restart`, which hands over from that daemon on both platforms.
- **Installer.** The **Start daemon at login** option defaults to on. The
  installer enables a service only when `service-status` reports `not-installed`.
  Clear the option or pass `--no-login-service` to skip it, including with `--yes`.
  Update mode leaves the service alone. `cenci-installer uninstall` removes it
  before the binary goes away. If the binary is already gone, remove it by hand:
  `systemctl --user disable --now cenci-watch.service` and delete the unit file
  (macOS: `launchctl bootout gui/$(id -u)/io.github.matteobortolazzo.cenci-watch`, then delete the plist).
- **Lingering (optional).** The service starts at login. To start it at boot, before you log in, enable
  user lingering yourself with `loginctl enable-linger $USER`; cenci never changes system-level settings.

#### Hook health (`cenci daemon hook-health`)

Standalone `cenci doctor` checks the installed Watch registrations separately
from delivery. It checks the active user-level bundle for each installed
client and warns about a possible second copy in personal hook settings.
It never edits those settings. A matching bundle cannot prove hook trust,
live delivery or the status of an individual terminal.

To inspect an individual marketplace manifest offline, run the matching
command from `watch/`.

```sh
cenci daemon hook-health --registrations claude < plugin/hooks/hooks.json
cenci daemon hook-health --registrations codex < plugin/codex/hooks.json
```

This mode prints `registrations: watch` for the current publisher or
`registrations: core` for a release with verified Core coverage. A
[pilot bundle](docs/status-hook-cutover.md#pilot-without-status-hooks)
without status hooks gives `registrations: pilot`. A bundle
that needs reconciliation gives `registrations: drift`. Missing, malformed,
ambiguous or oversized input gives `registrations: unknown`. Each rendered
state exits 0. Check the state itself. An invalid client is a usage error
(exit 2). The [cutover inventory](docs/status-hook-cutover.md) lists the
remaining integrations and required evidence.

With no flags, the command reports delivery.

Hooks always exit 0 and print nothing, so a wrapper that cannot find the binary, a
bootstrap that cannot install it, an unparseable hook payload or an unreachable
event socket would otherwise leave no trace. Each such failure leaves one tiny
record, and `cenci daemon hook-health` reads them back. The first line is always
`hook health: <state>`, one of four states:

| State | Meaning |
|-------|---------|
| `current-failure` | A failure is not yet superseded by a later successful delivery. Each detail line names the category, the client, the time (UTC) and a recovery hint. |
| `recovered` | A successful delivery happened after the last failure. The superseded failure is still listed. |
| `healthy` | A successful delivery was recorded and no failure is on record. |
| `no-evidence` | No record newer than 24 hours exists, the store is absent, or the store is untrusted (second line `  untrusted store:`, see below). This is **not proof of health**: hooks may simply not have run. |

The categories are a closed set: `missing-binary` (no `cenci` binary resolved by the
`notify.sh` wrapper), `bootstrap-failure` (installing the binary failed),
`malformed-input` (`cenci notify` could not read or parse the hook JSON, or a
`Notification` had no string `notification_type`; that event is still delivered),
`socket-unavailable` (nothing is listening on the event socket, after the default
socket's one on-demand retry) and `delivery-failure` (the socket exists but the
send failed, for example a permission error). Only the Claude and Codex wrappers
record; OpenCode stays disabled.

Records live in `$XDG_STATE_HOME/cenci/hook-health/` (default
`~/.local/state/cenci/hook-health/`; a relative `$XDG_STATE_HOME` falls back to the default), a
`0700` directory of `0600` files named after the category, plus `last-ok`. Each
file holds one line, `<unix-epoch> <client>`, and nothing else: never a prompt,
transcript, tool argument, secret or environment value. The store is bounded to one
file per category: a failure is not rewritten while its record is younger than 60
seconds, and `last-ok` is only rewritten when it is older than 10 minutes or a
failure is newer than it. A record older than 24 hours is ignored. A directory that
is a symlink, foreign-owned or group/other-writable is never trusted, and the
reporter never creates, repairs or removes anything. Because of the 60-second rule,
a failure right after a recovery keeps its old timestamp and can still read
`recovered` for up to a minute.

An untrusted store (the `cenci` state directory or the `hook-health` directory is a
symlink, not a directory, foreign-owned — for example left root-owned by a `sudo` run —
or group/other-writable) is reported as `no-evidence` with a second line starting
`  untrusted store:` instead of the generic no-records line. Hooks cannot record until
its owner and permissions are fixed, and the records inside are never read.

Records are also written inside a sandbox. `cenci doctor` runs this reporter and
shows `healthy` and `recovered` as ok, `current-failure` and `no-evidence` as a
warning (an untrusted store gets its own warning naming that cause); hook health never
fails `cenci doctor`. With no binary at all, doctor reports an untrusted store, else
reads both the `missing-binary` and the `bootstrap-failure` records directly. A
`reporter unavailable` warning names the binary it ran and its `cenci version`
(`version unknown` when that fails); standalone `cenci doctor` resolves `cenci` from
`PATH` first and ends it with `run: cenci update`.

The installer's own preflight does not check hook health, because it runs before the
plugin cache binary exists; it prints one line saying hook health is checked after
setup. After the "Setting up cenci" step of an install or update run it checks the
binary that step just provisioned, so a stale `cenci` earlier on `PATH` cannot
produce a misleading result, and it never suggests `cenci update`; a provisioned
binary that predates the reporter gets a warning saying so. A second warning,
`cenci on PATH is <path> (<version>) but the active plugin binary is <path>
(<version>)`, names a `cenci` earlier on `PATH` that is older than the plugin binary or whose
version cannot be read (`cenci doctor` runs the same check when both exist). Its fix depends on the location: inside a sandbox, a stale
`/usr/local/bin/cenci` is the host binary mounted when the container was created, so
update cenci on the host, run `cenci sandbox stop <name>` there and relaunch; for a
symlink it gives an `ln -sf` command (with `sudo` for `/usr/local/bin/cenci`); for a
regular file it says to remove it or replace it with a link to `~/.local/bin/cenci`.
The installer never removes or overwrites that file, and none of these warnings fail
the install or `cenci doctor`.

#### Model switches (`cenci daemon model-switches`)

Claude Code fires a `PostModelSwitch` hook whenever the session model changes,
including the automatic fallback it applies to a flagged request (the payload's
`source` is `auto`). `cenci notify -agent claude` records each switch, and
`cenci daemon model-switches` reads them back, so an unattended run's model change
is visible without reading the transcript. Codex and OpenCode do not register the
hook and never record.

```bash
cenci daemon model-switches                  # the session in $CLAUDE_CODE_SESSION_ID
cenci daemon model-switches --session <id>   # an explicit session (wins over the environment)
```

| Exit | Stdout | Meaning |
|------|--------|---------|
| `0` | one line per switch, then `Model switch: +<n> more` past the cap | The session's switches. A valid session with no record prints nothing and still exits 0. |
| `1` | exactly `Model switch status unknown` | The store cannot answer: no or invalid session id, an untrusted store directory, a corrupt record or a leftover `.incomplete` marker. A reason with no path goes to stderr. Unknown is never "no switch". A failed stdout write also exits `1` with a stderr reason and no guaranteed stdout, so a caller writes the literal line itself. |
| `2` | | Usage error (an extra argument, an unknown flag, `--session` without a value). |

Line forms: `Model switch: <from> → <to> (main session)` or `(subagent <agent_type>)`,
with ` — fallback` appended only when the payload's `source` is `auto` (any other or
missing source keeps the neutral label; an explicit `/model` switch is not labelled a
fallback). An invalid model id (empty, longer than 128 characters or with a character
outside `[A-Za-z0-9._:\[\]-]`) is never stored or printed: the switch is kept with the
placeholder `(invalid model id)`, and an invalid subagent type prints `subagent unknown`.

Records live in `$XDG_STATE_HOME/cenci/model-switch/` (default
`~/.local/state/cenci/model-switch/`; a relative `$XDG_STATE_HOME` falls back to the
default), a `0700` directory with one `0600` file per session id. A file holds up to 8
lines `<epoch> <source> <from> <to> <main|subagent:<type>>` and an optional `more <n>`
overflow line. Writers hold a whole-store lock on `.lock`, replace each file through a
temp file and rename, drop files older than 14 days and keep at most 256 sessions. A
write that fails leaves `<session>.incomplete`, which the reader reports as unknown.
Like hook health, a symlinked, foreign-owned or group/other-writable directory is never
trusted, and the reader creates, repairs and removes nothing. The record is kept per
filesystem: inside a sandbox it lives in the container's own state directory, the same
place the implement pipeline's Phase 9 reads it from, and it survives a daemon restart
and the paneless-session TTL because the daemon is not involved.

The daemon keeps its own in-memory copy (the last 8 per session, plus a count) for
display only. A `PostModelSwitch` event never changes a session's status. `cenci
status` prints the switches indented under their session, and `cenci widget-json`
carries a top-level `model_switches` array (one entry per session with switches:
`session`, `window_index`, `window_name`, `switches[]` of `{from_model, to_model,
source, subagent, agent_type, fallback}` and `more`), omitted when empty; the tooltip is
unchanged.

### Human status overview (`cenci status`)

`cenci status` prints a human-readable overview: whether the daemon is running
(with its PID), the active sessions from the daemon's broadcast state snapshot (the
same data `widget-json` reads), and the embedded fleet dispatch loop's state (the
same renderer `cenci dispatch loop status` uses). It degrades gracefully when
the daemon is down — it still prints a report and always exits 0. This is distinct
from `cenci daemon status` above, which is a narrower running/not-running + PID
check that exits 1 when not running (for scripting).

The `sessions` count includes agent sessions, even when they have no tmux pane.
Ticket failures, planning escalations, missing dispatch sessions and missing
babysit targets appear under `alerts`. Those rows have no agent process to
stop. Watch can reconstruct them from GitHub and local checks after a reboot.

An owned Herdr run (launched by `cenci run` and verified by the daemon) is shown once, in its own
form:

```text
  Herdr t3 - 42-implement-d782c874 (claude) · owned implement, waiting for input (need-input)
```

It gives the run's name (never a prompt-derived task), agent, workflow,
[owned status](docs/herdr-observation.md#owned-runs-in-the-daemon) and, last, the status. A run
with no terminal starts `(no session)`. A run paired with a fresh Core terminal on this computer
takes that terminal's row in the `Herdr` section and is not counted in `sessions (N)`. Any other
owned run is listed under `sessions`.

When the daemon could not read every launch record of its Herdr runs (the
snapshot's [`ownedIncomplete`](#consuming-status-from-your-own-tool)), this line
follows the session rows and their hints:

```text
owned Herdr runs: some may be missing (launch records could not be read)
```

With no session to list, the report then has no `sessions: none` line, because
there may be runs it cannot see. The exit code stays 0. The daemon log has the
reason.

```console
$ cenci status
daemon: running (pid 12345)
sessions (1):
  main:0 - implement thing (claude) (running)
    context: percent 23.5%, tokens 47000, window 200000 — source: claude session.measure, measured 3m ago
    plan quota (native, session-scoped): five_hour 41% used, resets in 2h, weekly 12.5% used, resets in 3d — source: claude session.measure, measured 3m ago
budget headroom (configured estimate): claude 73%  codex 15%
Dispatch loop: enabled
  daemon:   running
  interval: 5m
  pass_running: false
  last_dispatched: 2
  last_skipped: 0
```

While a repo's configured tmux session is stalled (missing for `dispatch.sessionMissingPasses`
consecutive probed passes), the dispatch loop block also prints one
`  stalled: <owner/repo> session "<s>" missing on <socket>; recover: <command>` line per
repo, and none after the session is found again (see
[Loop toggle](#loop-toggle-cenci-dispatch-loop-onoffstatus)).

Right before the last section, the host prints the `babysit recovery:` summary (#1850) of the daemon's
scan for supervisors that died (it restarts them at daemon start and then every 60 seconds):

```console
babysit recovery: 1 pending, 2 recovered, 1 blocked
  owner/repo#42 blocked: launch target missing; next: cenci babysit reset 42 --session <name> --tmux-socket <path>
```

The counts are the latest scan's, and each blocked PR gets one indented line with its reason and next
action (a pending PR is only counted). The blocked lines come from the owner-only host file
`$XDG_STATE_HOME/cenci/babysit-recovery/summary.json` (falling back to
`~/.local/state/cenci/babysit-recovery/summary.json`), not from the socket. `cenci status` prints
them only when that file's counts and stale flag match the snapshot's and it lists as many blocked
entries as the blocked count; otherwise it prints one
`  host summary: unavailable (missing|unreadable|out of date)` note after the counts line and no PR
lines, whatever the counts are. `(stale)` is
appended to the counts line when the last scan failed, timed out or is overdue, so the counts are the
ones before it. The line is `babysit recovery: unknown (daemon not running)` with no daemon,
`unknown (snapshot unreadable)` when the snapshot cannot be read and `unknown (not reported)` while no
scan has finished or for an older daemon. Inside a sandbox there is no recovery line, because the scan
runs on the host only.

The last section is `babysit:` (#1713), read from the babysit state files and nothing else, so it
needs no daemon and makes no `gh` call. It prints one compact line per armed supervisor, the same
rows [`cenci babysit list`](#automerge-cenci-babysit) shows:

```console
babysit:
  #42 owner/repo needs-input; hold: merge repair retry cap reached; next: 2026-12-13T09:45:00Z
  #57 owner/repo running; next: 2026-12-13T09:40:00Z
```

Each line is `#<pr> <repo> <status>[; hold: <reason>]; next: <time or ->`. The `hold:` part is left out
when the row has no hold, and `next:` is `-` for a supervisor that is not running. The section is a
single line when there is nothing to list: `babysit: none` when nothing is armed,
`babysit: unavailable (<reason>)` when the state directory cannot be listed, and `babysit: host only`
inside a sandbox, where the supervisors' state is not visible. An unreadable state file shows as
`#<pr> ? state unreadable; next: -`. The section never changes the exit code, which stays 0.

The two indented `context:` and `plan quota (native, session-scoped):` lines appear
only under a session that has sent a native measurement (see
[Native measurements in Claude Code](#native-measurements-in-claude-code-nativemeasurements));
a session without one prints exactly what it always did. They follow the session's
model-switch lines. Both are display-only: nothing in them is read by dispatch.

- **Source and age**: each line ends `source: claude <source>, measured <age> ago`,
  where the age is one compact unit rounded down (`45s`, `3m`, `2h`, then days from
  48 hours). A sample older than 15 minutes adds ` (stale)` after the age.
- **`context:`** shows `percent`, `tokens` and `window`. A percentage above 100 reads
  `(over window)`. Percentages show at most one decimal, so a real 0.4% is never printed
  as `0%`.
- **`plan quota (native, session-scoped):`** lists each rate-limit window as
  `<kind> <p>% used, resets in <age>`, where `<kind>` is `five_hour`, `weekly` or
  `unknown:<label>`. A window whose reset time has passed reads
  `<kind> expired (reset passed)` and shows no percentage. A sample that reported an
  empty rate-limit list reads `none reported`.
- **Missing values**: a field the sample did not report reads `unknown (not reported)`,
  and a field the daemon rejected (or that fails the check again at render time) reads
  `unknown (invalid)`. A missing or invalid value is never printed as `0%` or `100%`. A
  sample whose time is unreadable, or more than 5 minutes ahead of the clock `cenci
  status` runs on, reads `measured unknown (invalid)`; a time at most 5 minutes ahead
  reads `measured 0s ago`.
- **Quota is not context, and neither is headroom**: the context line never carries the
  word quota, and no native line ever carries a headroom value.

A Codex session whose hooks arrive but whose tmux pane could not be proven (a stale pane
from a shared app-server, a server pid that does not match, an older `notify` binary
that sends no pid, or no process-ancestry proof that a single-client Codex runs in that
pane) stays listed without a window and carries a hint line under it.

```console
  (no session) - implement thing (codex) (running)
    hint: hooks were delivered but no tmux association is proven; run 'cenci bind <id>' in the session's tmux pane
```

`<id>` is the session id. The line appears only for such sessions, never for Claude
sessions or a Codex session outside tmux. See [`cenci bind`](#pinning-a-codex-session-to-a-tmux-pane-cenci-bind).

The snapshot behind it carries two additive keys. `association` (`bound`, `proven` or
`unproven`) is set on Codex entries that have an association and omitted otherwise.
`session_id` is present only on `unproven` entries: it feeds the hint above, and since
the broadcast socket is mounted into sandboxes, `proven` and `bound` entries keep host
session ids off it. `cenci widget-json` is unchanged and carries neither.

The `budget headroom (configured estimate):` line is a separate line printed after the
sessions block and before the `Dispatch loop:` section, one `<agent> <percent>` pair per
configured agent type (`claude 73%  codex 15%`). It appears only when the daemon reports
headroom, so a snapshot without it prints no such line. This configured estimate, the
same one the [`widget-json`](#budget-headroom) widget shows, stays the input dispatch
decides on; the native lines above never change a dispatch decision.

#### JSON output (`cenci status --json`)

`cenci status --json` is read-only and prints one JSON object. Like the text form, it exits 0 when
the daemon is down.

| Key | Content |
|-----|---------|
| `daemon` | `running` and, when known, `pid` |
| `sessions_error` | Present only when the snapshot could not be read: `daemon not reachable` or `error reading snapshot` (fixed text, so it names no path). `session_count` is then `0` and the lists are empty |
| `session_count` | Each session and fresh terminal once, including retained outcomes for finished runs. Excludes alerts, helpers and stale Core rows |
| `sessions` | Sessions that are neither owned runs nor paired with a Core terminal: `session`, `window_index`, `name`, `agent`, `status` |
| `alerts` | Alert rows, with the same fields |
| `owned_runs` | Every owned run in the snapshot, paired or not, with the fields listed under [Herdr in widget JSON](#herdr-in-widget-json). Empty during a Core outage (see below) |
| `herdr` | The full Core view, in the widget JSON shape. Omitted when Core is not available |
| `owned_incomplete` | `true` when owned runs may be missing (the snapshot's [`ownedIncomplete`](#consuming-status-from-your-own-tool)). Omitted when false |

During a Core outage the daemon drops owned rows once its view is stale. `owned_runs` is then empty
and `owned_incomplete` does not report it; only `herdr.stale` signals it, so an empty list does not
mean there are no owned runs.

The object carries no socket path, session id or repository key. It leaves out budget headroom, the
dispatch loop and babysit.

#### `/cenci-status` in Claude Code

The Claude Code plugin can show the same `cenci status` report from inside a
session with `/cenci-status`, without leaving the conversation and without
starting a model turn. The command is `immediate`, so it also runs while Claude is
working.

- **Release**: first shipped in cenci-watch v2.47.0 (the next minor after v2.46.1; a
  `feat` commit bumps the minor version).
- **Minimum Claude Code**: v2.1.287, for mods (the plugin's `hooks/register.js`
  module). The settings hooks in `hooks.json` do not depend on the module.
- **Enable or disable**: the plugin option `statusCommand` (a boolean, default
  `false`, so the command is off until you opt in). Set it to `true` in the cenci-watch
  plugin's configuration to register `/cenci-status` when a session starts; set it back
  to `false` to turn it off. While it is not exactly `true` the module adds no hooks and
  starts no process.
- **Surfaces**: the interactive terminal. Headless (`claude -p`): not yet verified — to
  be filled in from the manual run recorded in the PR.
- **Read-only**: the command runs `cenci status` and shows its output. It does not restart
  the daemon, enroll dispatch, change tickets, approve permissions, submit prompts, call
  the model or make network requests.

How it works: the module runs the plugin's own `hooks/status.sh` with
`/bin/sh` (an argument array, working directory set to the plugin root), which resolves
the binary in the same order as `hooks/notify.sh`: the plugin-local `bin/cenci`, then
`CENCI_BIN` and the other known locations. The module never runs a bare `cenci` itself:
it always runs `hooks/status.sh`, which resolves the binary through the same trusted
chain as `notify.sh`. That chain's last step is a `PATH` lookup, and it only accepts a
binary that passes the self-adoption and liveness checks. Each outcome maps to a fixed
message:

| Result | Shown |
|---|---|
| Exit 0, stdout starts with `daemon: ` | the stdout, verbatim (`sessions: none` and `sessions: unavailable (...)` stay distinct) |
| Exit 127 | `cenci status unavailable: cenci binary not found (install cenci-watch or set CENCI_BIN)` |
| Other non-zero exit N | `cenci status failed (exit N)` plus the first stderr line, control characters stripped, cut to 200 characters |
| Timeout | `cenci status did not finish within 10s` |
| Any other start failure | `could not start cenci status:` plus the failure message |
| Exit 0, any other stdout | `cenci status returned unexpected output; run cenci status in a terminal` |

If another command already owns the name, a toast says `/cenci-status` is not available
because the name is taken; the session continues unaffected.

Limits: the command is bounded to 10 seconds. Mods are not sandboxed, so enable the
option only if you accept that; see
[Claude Code mods and plugin guards](../SECURITY.md#claude-code-mods-and-plugin-guards).
Maintainers run the module's `claude plugin test` and `claude plugin validate` checks
with `make -C watch test-claude-plugin`; the target prints `SKIP: claude not installed`
when `claude` is missing.

#### Native measurements in Claude Code (nativeMeasurements)

The same mods module can send Claude Code's own context-window and rate-limit
figures to the cenci daemon, which stores them display-only on the matching session
(#1450). Nothing is read from the transcript and no credentials are touched.

- **Enable or disable**: the plugin option `nativeMeasurements` (a boolean, default
  `false`, so it is off until you opt in), independent of `statusCommand`. While it is
  not exactly `true` the module registers no `session.measure` hook and starts no
  process for measurements.
- **Minimum Claude Code**: v2.1.319, the version the `session.measure` event and
  `$.session.usage()` were verified against (see the evidence document).
- **What is sent**: per `session.measure` event, the session id, the read time, the
  context figures (`tokens`, `window`, `percent`) and each rate limit's `kind`,
  `percent_used` and `resets_at`. No `cost` and nothing else leaves the module.
- **No daemon autostart**: delivery goes through `hooks/measure.sh`, which runs the
  hidden `cenci notify -agent claude -measurement` mode. With no daemon running the
  sample is dropped and no daemon is started.
- **`watch.excludeCwd`**: a sample from a session whose working directory is listed
  there (see [Excluding headless probe sessions](#excluding-headless-probe-sessions-watchexcludecwd))
  is not sent.
- **Bounded and silent**: each send is bounded at 5 seconds, at most one send per
  session is in flight and a newer sample replaces the one queued behind it. Failures
  never show a toast, an error or a hook-health record, and never delay the session.
- **Where it shows**: `cenci status` prints a stored sample as the `context:` and
  `plan quota (native, session-scoped):` lines under its session, with the source, the
  age and a `(stale)` label; see
  [Human status overview](#human-status-overview-cenci-status). It is not in
  `cenci widget-json`.

Verified API facts, the producer contract and the evidence still required before native
quota may control dispatch are in
[claude-native-measurements.md](docs/claude-native-measurements.md).

### Pinning a Codex session to a tmux pane (`cenci bind`)

Codex's shared app-server can keep the tmux pane of the terminal that first started
it, so a session's hooks can name a stale pane or one from another tmux server. The
daemon only attaches a Codex hook pane when the pane is listed on its socket under the
same tmux server pid and the hook's process ancestry proves a single-client Codex in
that pane (`cenci notify` sends only the ancestry's pids and one boolean); otherwise the
session stays listed without a window (see
[Human status overview](#human-status-overview-cenci-status)).
On Linux, launch `codex --no-daemon` in the pane for automatic association.
For an existing shared-server session, run `cenci bind` from its own pane.

```bash
# In the tmux pane that shows the Codex session
cenci bind 0198a3c4-example-session-id
# bound Codex session 0198a3c4-example-session-id to tmux pane %7
```

```text
cenci bind <session-id>
```

The session id is the one `cenci status` prints in the hint. The pane, socket and
server pid are the caller's own `$TMUX_PANE` and `$TMUX`; the command dials the default
event socket and has no `--event-socket` flag. Only Codex sessions can be bound.

Exit codes: `0` bound (one `bound Codex session <id> to tmux pane <pane>` line on
stdout); `1` refused or no daemon (one `cenci bind: <reason>` line on stderr: not inside
a tmux pane, with nothing sent; the daemon's reason; the daemon is not reachable; or the
daemon did not answer, so the binding status is unknown); `2` usage error. `-h`/`--help`
prints usage to stdout and exits `0`.

Bindings live in memory and are dropped on daemon restart. A second bind to a bound pane
detaches the earlier session (it stays listed, paneless), and re-binding a session to
another pane restores the previous window. The refusal reasons, limits, accepted risks
and the native verification record are in
[codex-tmux-association.md](docs/codex-tmux-association.md).

### Machine-readable status for widgets (`cenci widget-json`)

`cenci widget-json` connects to the daemon's broadcast socket, reads the current state, prints a single line of JSON in the [Waybar custom module protocol](https://github.com/Alexays/Waybar/wiki/Module:-Custom), and exits. This is the hidden plumbing subcommand every bar widget (Waybar itself, noctalia, DMS, GNOME Shell, KDE Plasma, macOS/SwiftBar) polls — it used to be named `cenci status` before `status` became the human-readable overview above. (`cenci waybar` remains a backwards-compatible hidden alias for `widget-json`.)

```bash
cenci widget-json
```

| Flag | Default | Description |
|------|---------|-------------|
| `-socket` | `<socket dir>/cenci.sock` (see the socket-dir chain in `daemon start` above) | Broadcast socket path |
| `-symbol-running` | `▶` | Symbol for running count |
| `-symbol-done` | `✓` | Symbol for done count |
| `-symbol-input` | `!` | Symbol for need-input count |
| `-symbol-escalated` | `?` | Symbol for a planner-escalated (`Input Needed` label) ticket count (ticket #826) — a different concept from need-input above (a live session waiting mid-turn) and deliberately a different glyph from both `-symbol-input`'s `!` and the failed-count symbol `✗` |
| `-symbol-dispatch` | `⟳` | Symbol for the fleet dispatch loop indicator (idle/enabled state) |
| `-symbol-dispatch-running` | `⚙` | Symbol for a fleet dispatch pass actively running |

Widget tooltips mark operational alerts with `Alert ·`. When alerts are present,
`session_count` excludes them and can be zero. The failure and escalation
symbols still show how many items need attention.

#### Herdr in widget JSON

Waybar, Noctalia, DMS, GNOME Shell, KDE Plasma and SwiftBar display the same
`text`. Each fresh agent terminal contributes once. A blocked or failed helper
raises its terminal's state, with failure taking precedence. Open the menu or
tooltip for the responsible terminal or helper, machine attention totals,
connection states and the last refresh when available.

| Default headline | Meaning |
|---|---|
| `▶ 4  ✓ 1` | Four working, one completed turn. Two offline peers would leave this unchanged. Their names and stale status appear in details. |
| `▶ 3  ! 1  ✓ 1` | One terminal needs input, three are working and one finished a turn. |
| `▶ 4  ✓ 1 · Local ! 1` | A separate local Watch session needs input. |
| `✗ 1 · Local ? 1` | One terminal failed and a local planner question awaits an answer on the board. Only a genuine escalation uses `? N`. |
| `Herdr 0` | Core is connected with no agents. |
| `Herdr offline` | The Core view is stale. Local activity stays visible. |
| `Herdr partial !` | The snapshot is incomplete and needs attention. Check details for the known totals. |

An `unknown 1` count means one fresh terminal lacks a usable state. A stale
terminal can still appear in details but contributes nothing to current counts.
An unreachable peer, a reconnect in progress or a required login or update
appears beside the machine name in details.

When Core is available, `herdr` adds `refreshed_at`, `stale`, `total`,
`attention` and a `machines` array. Each machine carries its alias, local
flag, connection state, counts and `agents`. Each agent has an opaque ID,
full terminal address, client, safe name, status, helper flag and freshness.
Very large views set `truncated`. Core's total and attention counts still
describe the full view. The bar uses `Herdr partial` when the retained rows
cannot establish the full breakdown by state.
If a helper alert would be cut off, its terminal's retained root shows
the strongest missing alert (`failed` before `blocked`). A visible helper
with that alert keeps the root's original status intact. A hook whose
entire terminal is absent remains separate because it cannot be matched.

`text` and `tooltip` combine local activity and Herdr for existing plugins.
`local_text` and `local_tooltip` let plugins render those groups separately.
`session_count` counts each fresh terminal once. A unique paneless hook
from the same Core session, or an owned run in that terminal, can supply a
stronger `local_status` without changing Core's own report. An escalated
owned run sets it to `escalated`, which counts as attention like `need-input`.
The raw socket keeps its operational `windows` and `summary` separate from
`herdr`.

Once Core reports a terminal as `finished`, the widget drops its `done` run
from the counts, tooltip and `owned_runs`. A completed turn stays visible
while the terminal is open. Lost terminals, failures and interruptions keep
their usual behavior. Use `cenci status` to see retained outcomes.

The top-level `owned_runs` array lists the owned Herdr runs shown in the widget
and is omitted when there are none. During a Core outage the daemon drops owned
rows once its view is stale, so the array is omitted then too; only
`herdr.stale` signals it. Each entry has `terminal` (omitted
when unknown), `name`, `agent`, `status`, `owned` (`herdr`), `owned_status`,
`workflow` and `model` (omitted when unknown). Widget JSON has no
`owned_incomplete` key, so an absent or short `owned_runs` is not proof that
there are no other runs. [`cenci status --json`](#json-output-cenci-status---json)
carries that flag.

An owned run paired with a fresh Core terminal on this computer replaces that
terminal's Core row in `text` and `tooltip`. A higher-priority Core failure or
input request can still raise its state. `herdr` keeps the full Core view. Helper rows and other
sessions on the terminal stay visible. Remote terminals are never paired.
When the terminal is lost, or the view has expired, the run gets its own
local row and the terminal's stale Core rows leave `text` and `tooltip`.
An expired view also makes `status` and `owned_status` read `unknown`. This
covers only a snapshot that still carries the run: once the daemon has seen
the stale view, it drops the row.
As with hooks, a truncated view that cuts off an owned terminal's row can
count that terminal twice.

The macOS menu groups rows by machine and displays `local_status: escalated`
as a planner question. A lost or expired run can appear as a stale Core row
and as its separate entry under **Local Watch**.

#### Waybar config

```jsonc
"custom/cenci": {
    "exec": "cenci widget-json",
    "return-type": "json",
    "interval": 1
}
```

Then add `"custom/cenci"` to your bar's modules. Leave the default format to
show the [shared headline](#herdr-in-widget-json) and hover for details.

#### Waybar styling

The module sets a `class` based on the highest-priority status: `failed` >
`escalated` > `need-input` > `running` > `done` > `stopped` > `idle` (ticket
#826 inserted `escalated` between `failed` and `need-input` — a
planner-escalated ticket outranks a live need-input session but never a
genuine dispatch failure).

```css
#custom-cenci {
    padding: 0 8px;
}

#custom-cenci.escalated {
    color: #f9e2af;
}

#custom-cenci.failed,
#custom-cenci.need-input {
    color: #f38ba8;
}

#custom-cenci.running {
    color: #89b4fa;
}

#custom-cenci.done {
    color: #a6e3a1;
}

#custom-cenci.idle {
    color: #6c7086;
}
```

#### Budget headroom

When per-agent-type budget headroom is available (see [Usage budgets](#usage-budgets)),
the module appends a compact percentage per agent to `text` and `tooltip`, sorted by
agent name (e.g. `▶ 1  claude 73%  codex 15%`). This is plain text with no Pango
markup — Waybar has no built-in way to color a substring within `text`, so per-agent
threshold coloring is left to frontends that read the raw numeric `headroom` field
directly (see [macOS menu bar](#macos-menu-bar-swiftbar) below). The thresholds
(`>25%` normal, `10–25%` warning, `<10%` critical) are consistent across frontends
even though only SwiftBar currently renders them as color. When no headroom data is
available (budget loop disabled/unconfigured), the `headroom` field and the
percentage text are both omitted entirely — output is unchanged from before this
field existed.

#### Babysit needs-input count

The raw JSON carries a top-level `babysit_needs_input` integer (#1713): how many
[`cenci babysit`](#automerge-cenci-babysit) supervisors are waiting for a human, counted from the
`needs-input` rows of `cenci babysit list`. It is `0` when none waits (nothing armed included), and
a missing key means unknown: the key is omitted inside a sandbox (the supervisors' state is on the
host), when the state directory cannot be listed, when any state file is unreadable (the count could under-count), when the daemon snapshot could not be read, and
for a hidden module (`alt` is `none`); the count is read only after a snapshot was and only for a
module that is shown. `text`, `tooltip`, `class` and `alt` are unchanged, so
a frontend that wants a badge reads the key directly. The widget polls this command, so each
refresh adds one directory read plus `/proc` reads and no `gh` call.

#### Fleet dispatch indicator

When the daemon's fleet dispatch loop is enabled, the module surfaces a `dispatch`
object passed through verbatim from the broadcast snapshot:

```jsonc
{
    "enabled": true,
    "daemon_running": true,
    "interval": "5m",
    "pass_running": false,
    "last_run_at": "2026-07-13T12:04:00Z",
    "last_dispatched": 2,
    "last_skipped": 3
    // "last_error": "..." — present instead of last_run_at/last_dispatched/
    // last_skipped context on a failed run
}
```

At most one dispatch glyph is ever appended to `text`, chosen by priority: while a
pass is actively running (`pass_running: true`) the module shows a distinct
`⚙` glyph (default; override with `-symbol-dispatch-running`); otherwise, if the
loop is enabled but idle, it falls back to the `⟳` glyph (default; override with
`-symbol-dispatch`); if the loop isn't enabled, no dispatch glyph is shown at all.
`tooltip` gets a summary line regardless of which glyph is chosen, e.g. `dispatch:
on (5m) — last run 12:04, 2 dispatched / 3 skipped`, or `dispatch: on (5m) — last
run failed: <err>` after a failed pass — tooltip wording is unaffected by the
running/idle glyph choice. Both `text` and `tooltip` are omitted entirely when the
loop is disabled/absent — byte-compatible with output from before this field
existed.

The `enabled` and `pass_running` fields in the raw `dispatch` JSON object remain
independently available regardless of the max-one-icon rule above — that rule only
governs which single glyph the default Waybar `text`/`tooltip` rendering picks. Any
consumer (GNOME/Plasma/DMS/noctalia widgets) that wants to render both states
independently (e.g. a spinning icon plus a separate enabled indicator) can do so
from the raw fields directly. Dispatch leaves `class` unchanged. The widget
stays visible with `alt: "dispatch-only"` when only the loop is enabled.
A Herdr view, even an empty or offline one, keeps `alt: "active"`. All six
bars use `alt` to decide visibility, via the exit code for Waybar.

Since `alt` isn't a stylable CSS class in Waybar (only `class` is — Waybar exposes
`alt` as the `{alt}` text substitution for `format-alt`, not as a `#custom-cenci.<alt>`
selector), the dispatch-only glyph inherits whatever `.none` is already styled as:

```css
#custom-cenci.none {
    color: #6c7086;
}
```

If you want the dispatch glyph to stand out from the plain "no sessions" case, key
off `format-alt` / `{alt}` instead of CSS — e.g. `"format-alt": "{alt}"` with
`"format-alt-click": "click"` toggles between the compact glyph and the literal
`dispatch-only` alt text on click.

#### macOS menu bar (SwiftBar)

macOS users get the same status surface via a [SwiftBar](https://swiftbar.app)
plugin that consumes the identical `cenci widget-json` JSON — no daemon changes. It
shows the shared counts and a grouped dropdown. See
[`plugin/macos/README.md`](plugin/macos/README.md) for install and settings.

#### GNOME Shell (Ubuntu)

Ubuntu's default desktop gets the same status surface via a GNOME Shell 45+
extension that polls `cenci widget-json` and adds a top-bar indicator with a
click-through menu listing each session. See
[`plugin/gnome/README.md`](plugin/gnome/README.md) for install and settings.

#### KDE Plasma (Kubuntu)

KDE Plasma 6 users get a native panel widget that consumes the identical
`cenci widget-json` JSON and shows compact counts with an expandable per-session
list. See
[`plugin/plasma/README.md`](plugin/plasma/README.md) for install and settings.

#### Remote host over SSH

Nothing above needs any change to work over SSH: the daemon, sockets, tmux, and
the agent hooks all run on whichever host you're actually working on, so
`ssh`ing in and running `tmux` + `claude`/`codex` there behaves exactly like a
local session — window renaming/coloring shows up the moment you attach.

The one piece that doesn't cross the SSH boundary on its own is a **desktop bar
widget on your local machine** pointed at a **daemon on a remote host**: every
widget above reads the broadcast socket via `cenci widget-json -socket <path>`,
and a Unix socket is host-local IPC, not something reachable over the network.
Bridge it explicitly with OpenSSH's Unix-socket forwarding (OpenSSH 6.7+):

```bash
# Find the remote socket path:
ssh myhost cenci socket-dir
# /home/you/.local/state/cenci/run

# Forward it to a local path and leave the tunnel running:
ssh -N -L "$HOME/.cenci-myhost.sock:/home/you/.local/state/cenci/run/cenci.sock" myhost &

# Read it locally exactly like a local daemon:
cenci widget-json -socket "$HOME/.cenci-myhost.sock"
```

Then point your widget at the forwarded socket:

- **Waybar** manages its own config, so just add the flag to the module's `exec`:
  `"exec": "cenci widget-json -socket /home/you/.cenci-myhost.sock"`.
- **DMS, KDE Plasma, GNOME Shell, macOS (SwiftBar)** invoke `<cenciPath>
  widget-json` (or `waybar`) without room for extra flags in their `cenciPath`/
  `cenci-path`/`CENCI_BIN` setting, so point it at a small wrapper instead:
  ```bash
  #!/bin/sh
  # ~/.local/bin/cenci-myhost — chmod +x, then set cenciPath/CENCI_BIN to this path
  exec cenci "$1" -socket "$HOME/.cenci-myhost.sock" "${@:2}"
  ```

The forwarded socket reflects one remote host at a time; to watch sessions on
more than one host from the same local bar, run one tunnel per host to a
distinct local path and switch which wrapper the widget's `cenciPath` points
at (or run separate widget instances where the surface supports more than one).

## Consuming status from your own tool

The daemon broadcasts live status as newline-delimited JSON over a Unix socket.
The public `pkg/watch` package lets any Go tool subscribe to that stream — for
example to badge kanban cards or dashboards with per-window agent status.

```bash
go get github.com/matteobortolazzo/cenci/watch/v2
```

It versions via the existing `watch/v*` submodule tags.

```go
import "github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"

c, err := watch.Dial(watch.DefaultSocketPath())
// ... handle err; defer c.Close()
for {
    snap, err := c.ReadSnapshot()
    if err != nil {
        break // net.ErrClosed on daemon shutdown
    }
    for _, w := range snap.Windows {
        fmt.Printf("%s: %s\n", w.WindowName, w.Status) // join your cards on WindowName
    }
}
```

The JSON schema is a stable, additive-only contract: fields are only ever added,
never renamed, removed, or repurposed, and unknown fields must be ignored (Go's
`encoding/json` does this by default).

The optional `babysitRecovery` object (#1850) is the host daemon's latest scan for
babysit supervisors that died. It is absent until the first scan finishes, from a
daemon inside a sandbox and from an older daemon. It carries `pending`, `recovered` and
`blocked` counts of that scan's PRs and an `entries` array that is never `null`. On the
socket `entries` is always `[]` for every subscriber (#1937): the socket directory is mounted
into every sandbox, so the broadcast carries the counts and the stale flag only. This
narrows the earlier additive-only wording for this one field, which the owner approved. The
full entries are host-only, in the owner-only file
`$XDG_STATE_HOME/cenci/babysit-recovery/summary.json` (falling back to
`~/.local/state/cenci/babysit-recovery/summary.json`), which `cenci status` reads. The file has
one entry for each pending or blocked PR (a recovered PR is only counted) with `repo`,
`pr` (a string), `outcome` (`pending` or `blocked`), a fixed `reason` and a `nextAction`.
`stale` is `true` only when the last scan failed, timed out or has run past its
five-minute bound, and the rest of the object is then the scan before it.

The optional top-level boolean `ownedIncomplete` is `true` when a check of the daemon's
Herdr launch records could not read all of them: the store failed, the check timed out, or
a record was unreadable or changed while it was checked. It normally stays until a complete
check of a new Core epoch. Owned runs may be missing from `windows` meanwhile, so do not
read the list as "no other runs". An absent key does not prove the list is complete: it is
also absent before the first check, from an older daemon and from a daemon inside a
sandbox.
[Observing Herdr Core](docs/herdr-observation.md#owned-runs-in-the-daemon) lists when it
clears and what else it does not cover.

## How it works

### Hook-to-status mapping

#### Claude Code

| Hook Event | Status | Notes |
|------------|--------|-------|
| `SessionStart` | Idle | Fresh session, no task yet |
| `UserPromptSubmit` | Running | User just submitted a prompt |
| `Notification` | NeedInput or Done | The kind is the top-level `notification_type`. `permission_prompt`, `agent_needs_input`, `elicitation_dialog`, `elicitation_url_dialog` and `quota_auto_resume_stale` request attention. A main-agent `agent_completed` finishes the turn. `idle_prompt` and every other kind leave status alone. During an input-tool wait, the `input-tool:<name>` attention source is kept. |
| `PreToolUse` | NeedInput or Running | `AskUserQuestion`, `request_user_input`, `EnterPlanMode` and `ExitPlanMode` wait for input. Other tools indicate work. |
| `PermissionRequest` | NeedInput | Approval prompt shown. A request for an input tool uses the `input-tool:<name>` attention source. |
| `PermissionDenied` | Running | The classifier denied the call and the agent can continue |
| `PostToolUse` | Running | Work continues. Late completions from other tools cannot clear an input question. |
| `PostToolUseFailure` | Stopped or Running | An explicit interruption stops the turn. A tool failure alone allows another attempt. |
| `Stop` | Done | Claude finished responding |
| `Stop` (background work in flight) | Running | Turn ended, but a backgrounded task or a pending wakeup can still resume it |
| `StopFailure` | Stopped | The turn ended on an API error |
| `PostModelSwitch` | (unchanged) | The model changed, possibly by Claude Code's own fallback; recorded for display and in the hook-side store, never a status change (see [Model switches](#model-switches-cenci-daemon-model-switches)) |
| `SessionEnd` | Remove | Restore window, clean up |

A `Stop` that reports in-flight background work — a backgrounded subagent or
shell task, a `ScheduleWakeup`/`/loop` timer — holds the window at `running`
rather than `done`, since the session is paused waiting to be woken rather than
finished. Explicitly reported active tasks keep that hold even when they emit
no hooks for several minutes: silence does not mean a shell or subagent has
finished. The next applied main-agent event resolves the hold; a subsequent
`Stop` with no background work marks the session `done`. A background server or
`tail` therefore also keeps the session `running` while it remains registered
as active. Stop those tasks when they are no longer needed.

Holds for scheduled wakeups alone, or events from an older notifier that does
not distinguish tasks from timers, still expire after two minutes of complete
event silence. A later wake moves the session back to `running`. Session-end,
missing-pane cleanup, and the paneless session TTL still apply to every hold.

#### OpenAI Codex

| Hook Event | Status | Notes |
|------------|--------|-------|
| `SessionStart` | Idle | Fresh session, no task yet |
| `UserPromptSubmit` | Running | User just submitted a prompt |
| `PermissionRequest` | NeedInput | Approval prompt shown |
| `PreToolUse` | Running or NeedInput | A normal tool indicates activity. An explicit input tool, when reported, requests attention. |
| `PostToolUse` | Running | Codex completed a tool call and is still working |
| `Stop` | Done | Codex finished responding |
| `Interrupt` | Stopped | The turn was interrupted (for example with ESC) |
| `SessionEnd` | Remove | Restore window, clean up |

Codex 0.166.0 or newer sends `Interrupt` and `SessionEnd`; older clients skip those manifest entries. The stale sweep that restores tracked Codex windows once the pane returns to a non-Codex command after a completed/idle turn remains the backstop for older clients and abrupt exits.

For Codex, the first non-empty line of the first submitted prompt becomes the
session's task label. Control characters are removed, whitespace is collapsed,
and the label is capped at 30 characters. The first label stays pinned across
later prompts and native pane-title changes; manually named windows, including
dispatched `<number>-<skill>` windows, remain unchanged.

Only that compact `task_name` is sent over cenci's internal hook-event IPC.
The raw prompt and its remaining lines are never transmitted or persisted by
cenci.

Codex currently does not emit `PreToolUse` for non-shell/non-MCP tools such as
`request_user_input`. During reconciliation, cenci therefore recognizes
Codex's native `[ ! ] Action Required | project` pane title as `need-input`,
keeps the pinned prompt label (or falls back to `project` after a daemon
restart), and recognizes a later braille-spinner title as `running` again.

`need-input` is a cenci-owned status: the window receives the configured red/dim
foreground style and a literal `!` symbol. A red tmux background without `!` is normally
tmux's native bell style, often triggered by Codex terminal notifications using BEL; it
is not evidence that a cenci hook classified a question. `cenci doctor` reports the
effective notification settings it can inspect and recommends `notification_method =
"osc9"` when BEL overlays are unwanted, but never rewrites them.

With daemon verbose logging enabled, attention transitions identify
`permission-request`, `input-tool:<name>`, `notification:<type>`, or
`action-required-title`. A bell with none of those records is an unclassified native
alert owned by tmux/terminal notification behavior.

### Stale session sweep

The daemon has two sweep mechanisms:

**Pane-based sweep (tmux-backed sessions)**: Every 1s (configurable with `-sweep`), the tmux frontend reconciles native agent titles and checks if tracked pane IDs still exist in tmux. If a pane is gone (e.g. an agent crashed without firing a cleanup hook), the window is restored. For Codex, the sweep also detects native input prompts and restores the window after a completed session exits back to the user's shell.

**Paneless TTL sweep**: Sessions without a tmux pane (plain terminals, cenci-sandbox without a pane) are tracked by session id only. They are removed on `SessionEnd`; if no `SessionEnd` fires (e.g. a crash, a Codex client that predates native `SessionEnd`, or an abrupt exit), the daemon expires them after the idle TTL (default `2h`, configurable with `-session-ttl`).

**Sandbox orphan reap**: When the pane-based sweep detects one or more tmux-backed sessions whose pane no longer exists, the daemon triggers a single `cenci sandbox reap-orphans` pass (coalesced — not one per stale window, self-exec'd via the daemon's own binary) to kill any orphaned container-side agent processes for those sessions. The daemon also runs one reap pass at startup, covering panes that closed while it was down or restarting, and one on a periodic backstop tick (default `5m`, configurable with `-reap-interval`, `0` to disable). The backstop exists because the pane-gone trigger only fires while the daemon still holds a pane binding at the moment the pane dies: every path that drops that binding earlier — a `SessionEnd` teardown, a `clear`/`resume` handoff whose successor never reports, tracking that never succeeded — leaves that pane's death unobservable, stranding a live container process until the next daemon restart. A `SessionEnd` teardown of a pane-bound session triggers a pass for the same reason, covering the process left behind when cenci's own pending-close kill destroys the window. The reap is fire-and-forget, non-blocking for the event loop, and self-no-ops when there's nothing to reap. A tmux sandbox attach records its unique `CENCI_LAUNCH_ID` on the pane and in the agent process. The reaper keeps that process while a live pane on the same socket carries its ID. This also handles a pane number reused after a tmux restart. Older tmux launches and failed pane tags use the `(CENCI_TMUX_SOCKET, TMUX_PANE)` pair. A direct Herdr Core attach also receives a unique launch ID, used by the dispatcher's process probe and by the Herdr rule here. A Herdr attach records its launch ID as a `cenci.launch.<id>=1` label on its own Core terminal (one key per launch, so a second launch from the same terminal never replaces the first one's), and only when that write succeeds does the agent also carry `CENCI_SANDBOX_HERDR_SCOPE`, the scope of that Core's endpoint. The reaper takes one snapshot of that Core per sweep (`herdr-core ls --json`, then `herdr-core get <address> --json` for each live terminal, at most 256), keeps such a process while a live terminal carries its key, and reaps it once a clean snapshot shows none does. A terminal kept with `--keep` stays live after its program dies, so its launches are kept (fail open). The reaper trusts the Core socket it finds through `$HC_SOCKET` or Core's `core.lock`; checking that socket's owner is a known hardening gap. It never judges a paneless process without the marker (a failed label write, an older launcher), one whose marker names another Core than the one the reaper reaches (`$HC_SOCKET`, `$HC_SESSION` or the default session), or any when Core cannot answer: those are kept, with one `Note:` per container, and the pass does not report a clean sweep. A label is writable by the terminal's own program, so it can only keep a launch alive, never get one reaped. The detached watchdog described under "Refine and implement from Herdr Mobile" normally stops a closed terminal's agent within seconds; this rule covers a watchdog that could not start or was killed. A tmux error, stall, or malformed `list-panes` output on one socket fails open for that socket only: its processes are never signaled and an `Error:` line is printed, but the pass keeps reaping dead processes on the other sockets, containers and runtimes and exits non-zero at the end.

Before attaching Codex to an existing sandbox, `cenci open` also completes a
bounded orphan sweep of that container, so an immediate resume does not race the
daemon's next sweep. Cleanup errors warn and leave the launch available. Shell
attachments and new containers do not need this sweep.

Codex's native process can make its environment unreadable. Both the orphan
reaper and `cenci close` then recover ownership through a still-running launcher
of the same user, rechecking the ancestor chain's parent IDs and start times.
The child keeps its own PID and start time for termination and escalation.
The orphan reaper also supports older launchers with only socket/pane metadata.
If no readable, tagged ancestor remains, ownership is unknown: the process is
not signaled, and an explicit `cenci sandbox reap-orphans` reports it as
unreadable. An unreadable-process note can also
come from container services; it does not by itself identify an orphan.

### Paneless sessions

`cenci notify` accepts events even when `$TMUX_PANE` is unset. Sessions running in plain terminals or cenci-sandbox without a tmux pane appear in `cenci widget-json` output with empty `session` and `window_index` fields; their tooltip line reads `(no session) - name (agent) (status)` rather than the tmux-backed `session:index - name (agent) (status)`.

**Caveat**: for paneless sessions the task name comes only from the hook payload's `task_name` field — there is no pane title to read. Codex `UserPromptSubmit` hooks provide the compact first-prompt label, but native action-required title detection is only available for tmux-backed sessions.

#### Excluding headless probe sessions (`watch.excludeCwd`)

Paneless work stays visible by default, including headless health probes that some tools run from a fixed directory (for example a `/tmp` probe). To hide such a probe, list its working directory under `watch.excludeCwd` in `~/.config/cenci/config.json` (`$XDG_CONFIG_HOME/cenci/config.json` when set):

```json
{
  "watch": {
    "excludeCwd": ["/tmp"]
  }
}
```

`cenci notify` compares the hook payload's `cwd` against the list and drops the event before delivery, for both Claude Code and Codex. An excluded session never gets a daemon session or a row in `cenci status` / `cenci widget-json`. The list is empty by default, so nothing is excluded unless you add an entry.

Matching rules:

- `cwd` and each entry are cleaned with `filepath.Clean` (a trailing slash is dropped, `..` is resolved lexically).
- An event is excluded when its `cwd` equals an entry or sits under it at a path-segment boundary: `/tmp` excludes `/tmp` and `/tmp/probe`, but not `/tmpfoo`.
- An entry of `/` excludes every absolute `cwd`, so only list it if you mean to hide everything.
- Empty and relative entries are ignored; the absolute entries in the same list still apply.
- An empty, missing or relative `cwd` is never excluded.
- Symlinks are not resolved and case is not folded.

The exclusion fails open to visibility, silently. A missing config file, malformed JSON, a `watch` value that is not an object, an `excludeCwd` that is not an array, or any non-string element excludes nothing (a list with one bad element is discarded entirely), and nothing is written to stderr.

The decision is made per event, so a later event from the same session with a `cwd` that is not listed is delivered. An excluded event does not start a missing daemon. Sandbox sessions do not see the host's list, because the fleet config is not mounted into sandboxes and probes run on the host.

**Limitation**: cenci performs no automatic probe detection. Codex exposes no supported discriminator for a headless probe, and cenci does not infer one from a missing pane, a missing project config, transcript contents or prompt text. The list is the only mechanism.

### Custom status-format integration

cenci exposes two per-window user variables for custom `status-format` configs:

- `@cenci-symbol` — the status symbol (`~`, `▶`, `✓`, `!`)
- `@cenci-style` — the status style (e.g. `fg=blue,dim`)

Use them in your `status-format` to replace the default indicator and color:

```
# Replace ● with cenci symbol when active, keep ● otherwise
#{?#{@cenci-symbol},#{@cenci-symbol},●}

# Use cenci style when active, fall back to default color
#{?#{@cenci-style},#[#{@cenci-style}],#[fg=brightblack]}
```

The dedicated `cenci` tmux server needs none of this: its shipped defaults
(see [tmux appearance](#tmux-appearance)) already render these variables, so no
personal tmux config line is needed there. The snippets above stay useful on your
own tmux servers, where your theme remains responsible for layout, spacing,
separators, and the active-window treatment. For users with the default tmux status
format, cenci-watch automatically prepends `#{@cenci-symbol}` to
`window-status-format` and `window-status-current-format` during tracking, and
restores them on cleanup. Themes that fully replace those formats should reference
the variables above. The shipped config sets those formats only globally, never
window-local, so the prepend cannot double the marker on the cenci server.

### Budget headroom in status-line

For agent-types with budget tracking configured (see [Usage budgets](#usage-budgets)), cenci sets a session-wide (not per-window) tmux user variable per agent-type carrying the remaining budget headroom as an integer percent:

- `@cenci-headroom-<agent>` — remaining headroom, `0`–`100` (e.g. `@cenci-headroom-claude` → `73`)

Unlike `@cenci-symbol`/`@cenci-style`, this is a global option (`set-option -g`), not scoped to any one window, since headroom is a per-agent-type fact rather than a per-session/window one. It is set on the default tmux server and, when a tracked window lives on another tmux server (a different `-L`/`-S` socket), on that server too, so the same `status-line` works there. Reference it once in your own `status-line`:

```
set -g status-right "claude: #{@cenci-headroom-claude}% | codex: #{@cenci-headroom-codex}%"
```

The variable is cleared (absent) when the daemon has no headroom data for that agent-type (budget tracking disabled or unconfigured).

### Manual window names

cenci respects manually set window names:

- If a window has `automatic-rename` set to `off` (i.e. you renamed it with `Ctrl+b ,`), cenci will show status indicators but keep your window name.
- If you rename a window while an agent is running, cenci detects the change and stops overriding your name.
- When the agent exits, manually-named windows keep their name (indicators are removed).

### Daemon restart

If the daemon is absent after a login or restart, the next installed Claude or Codex
hook starts it on demand (spawning `cenci daemon start` detached), waits briefly,
and retries that same event. The daemon then re-discovers the session — a `ListPanes`
call maps the `$TMUX_PANE` to the correct window — and status consumers such as DMS
see it on their next poll. Custom `-event-socket` instances are never started
automatically. To restart deliberately (e.g. after a config change), use `cenci
daemon restart` instead of waiting for the next hook — see
[Daemon lifecycle](#daemon-lifecycle-cenci-daemon-startstoprestartstatushook-healthmodel-switches) above.
Until a window's next hook event the daemon does not track it, so the
[finished-ticket window cleanup](#automatic-cleanup-of-finished-tickets) skips a window that
is still running. A retained window whose panes are all dead is the exception: it is found
from tmux's own inventory without waiting for a hook event (see
[Retained windows after SessionEnd or a restart](#retained-windows-after-sessionend-or-a-restart)).

**Upgrading past the socket-directory nesting change**: sockets moved from
`$XDG_RUNTIME_DIR/cenci*.sock` to `$XDG_RUNTIME_DIR/cenci/cenci*.sock`
(nested under a dedicated `cenci/` subdirectory — see `cenci socket-dir`). An
already-running pre-upgrade daemon stays bound to its old path and keeps running there,
harmlessly orphaned. A client on the upgraded binary computes the new nested path,
can't reach that old daemon, and the existing `EnsureRunning()` self-heal spawns a fresh
daemon at the new location on the next call — the same self-heal already documented
above for any other daemon-absent case. No special migration steps are needed.

**Upgrading past the socket-dir chain change (#1143)**: the socket dir moved off
`$XDG_RUNTIME_DIR` entirely, onto the three-tier `$CENCI_SOCKET_DIR` →
`$XDG_STATE_HOME/cenci/run` → `/tmp/cenci-<uid>/cenci` chain described above. The
cutover happens at the daemon's next start — automatically via `cenci update`, or
by hand via `cenci daemon restart` — the same `EnsureRunning()` self-heal moves any
still-connecting client onto the new path with no separate migration step. One
exception: a long-lived sandbox container created before this change has its
`CENCI_SOCKET_DIR` mount baked in for its whole lifetime (mounts can't be
repointed on a running container — see `cenci open`'s stale-socket-mount
warning), so it must be stopped and relaunched, not just have the host daemon
restarted. If you previously ran `loginctl enable-linger` as a workaround to keep
`$XDG_RUNTIME_DIR` (and its socket) alive across logout — needed because that
directory was tied to your login session — it is no longer required for cenci:
the state-tier default survives logout. Treat it as a pre-fix mitigation you can
remove, not a supported configuration to keep maintaining.

## Verifying release artifacts

Every `watch/dist/checksums.txt` published with a `cenci-watch` release is signed
keylessly by the `watch-release.yml` GitHub Actions workflow via
[cosign](https://docs.sigstore.dev/cosign/overview/) and [Sigstore](https://www.sigstore.dev/):
a self-contained Sigstore bundle (`checksums.txt.bundle`, carrying both the signature
and the signing certificate) is uploaded as a release asset alongside the tarballs,
and the signing event is recorded
in the public [Rekor](https://docs.sigstore.dev/logging/overview/) transparency log.
This lets you confirm a downloaded checksums file — and therefore every tarball it
covers — really was produced by this repository's release workflow, not tampered
with in transit or on a mirror.

Download `checksums.txt` and `checksums.txt.bundle` from the
release, then verify the signature. This workflow runs on both a `watch/v*` tag push
and a `workflow_dispatch` from `plugin-version-bump.yml` (dispatched with `--ref main`),
and the Fulcio-issued certificate's SAN identity differs between those two trigger
paths — a tag push binds `refs/tags/watch/v<version>`, while the dispatch path binds
`refs/heads/main` (the ref that *triggered* the run, not the release tag the job
resolves and publishes to later) — so verification matches the workflow file by an
identity regexp naming exactly those two alternatives, rather than a single fixed
identity:

```bash
cosign verify-blob \
  --certificate-identity-regexp '^https://github\.com/matteobortolazzo/cenci/\.github/workflows/watch-release\.yml@refs/(heads/main|tags/watch/v[0-9]+\.[0-9]+\.[0-9]+)$' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --bundle checksums.txt.bundle \
  checksums.txt
```

Once `checksums.txt` itself is verified, use it to verify the downloaded tarball(s):

```bash
sha256sum -c checksums.txt
```

## Troubleshooting

For meaning, common causes, diagnostic commands, a recovery procedure, and
known platform-specific issues per registered error code (the
`CENCI-<AREA>-<SUBAREA>-<NNN>` identifiers `cenci diagnose` attaches to its
findings), see the [failure atlas](../docs/failure-atlas.md). After running a
suggested recovery command, `cenci diagnose --name <session> --verify` re-runs the
same read-only probe and reports `[pass]`/`[fail]` to confirm it worked.

**No status updates**: Ensure the hook/plugin is loaded (`claude plugin list`, `claude --plugin-dir ./plugin`, or Codex `/hooks`). Check `cenci daemon status` (running/not-running + PID) and that `cenci notify` can reach the event socket (`cenci daemon start -v` shows the socket path). Hooks fail silently, so run `cenci daemon hook-health` to see which category (missing binary, bootstrap, malformed input, unavailable socket, delivery failure) was recorded and its recovery hint — see [Hook health](#hook-health-cenci-daemon-hook-health). `no-evidence` there is not proof that hooks work.

**Binary/daemon didn't bootstrap**: The SessionStart bootstrap fails silently so it
never blocks the agent. Check the bootstrap log at
`${TMPDIR:-/tmp}/cenci-bootstrap.log` — it records download, checksum, arch,
and network failures (e.g. no release published yet, or an unsupported OS/arch), and
two more outcomes: a fallback binary was adopted from another known location
(`/usr/local/bin/cenci`, a sibling plugin-cache version, `$PATH`, …) when the release
download failed, naming the source path; or no binary could be resolved anywhere,
naming that too. Either line still means the download itself failed — the log
records it as the reason regardless of whether a fallback was found. A
`kept cenci …` line means `~/.local/bin/cenci` was deliberately left alone
because it points at a newer (or unparseable) version, and `could not acquire
link lock; left … unchanged` means the bootstrap did not get the link lock within
its wait (about 5 s), so the link was not touched: another bootstrap held it for
the whole wait, or a lock whose owner record disappeared after the bootstrap had
read it was left in place. The same line is logged at once when the lock could not
be created at all (an unsafe state directory, a failed owner write). `reclaimed a stale link lock` means the bootstrap removed a lock whose
owner had died, whose record was over 30 s old or more than 5 s in the future
(a record can be dated well beyond 5 s ahead), or which had no valid owner record
for its whole wait. It is followed by a new lock attempt, which can still end in
`could not acquire link lock`. If bootstrap
can't run, install the binary manually and start the daemon (see
[Advanced / development](#advanced--development)). A failed install also leaves a
`bootstrap-failure` record that `cenci daemon hook-health` reports (and that
`cenci doctor` reports directly when no binary resolves).

**Git stops working in the main checkout** (`fatal: Invalid path ...`, or
`cenci run` / `cenci pipeline` naming `core.worktree`): a `GIT_DIR` or
`GIT_WORK_TREE` override, for example in a sandbox session, can leave
`core.worktree` in the shared `.git/config`, pointing at a path that does not
exist on this host. `cenci run` and `cenci pipeline` print the key's value and the
removal command; cenci never edits the config itself. Run it yourself, with the
path of your checkout:

```bash
git -C / config --file '/path/to/repo/.git/config' --unset core.worktree
```

A key that points at an existing path is not detected by `cenci run` or
`cenci pipeline`: git succeeds and silently uses that path as the main checkout's
root. When that path does not contain the current directory, the flow Bash guard
uses the checkout around the current directory instead, if it has a cenci config,
and keeps its checks on there. A key that names a parent of the checkout is still
not covered.

**Names not restoring**: cenci restores names on clean exit (Ctrl+C / SIGTERM) and via the stale sweep. If it was killed with SIGKILL, manually rename windows or restart tmux.

**Daemon not running**: for the default event socket, `cenci notify` starts the
daemon and retries once. Recovery failures remain silent (exit 0), so the agent is
never blocked. Custom event sockets fail silently without starting another instance.

### Verbose mode

When running with `-v`, cenci logs compact task names derived from prompt labels or pane titles to stderr. Pane titles may reflect file paths, command output, or other workspace context. Raw prompts are never logged, transmitted, or persisted; task names and window names are truncated to 50 characters in log output to limit exposure.

If verbose logs are persisted (e.g. by a process supervisor), direct output to a user-owned file with restricted permissions:

```bash
cenci -v 2>~/.local/state/cenci.log
```

## License

MIT
