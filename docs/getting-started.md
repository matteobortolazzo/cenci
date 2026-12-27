# Getting started

This is the detailed companion to the [README quickstart](../README.md#quickstart) —
use it for prerequisite detail, verification, troubleshooting, and
recovery/standalone installs. Start with the outcome you want, then follow the shared
install → verify → launch path. By default, the installer manages all three
components for every supported client it detects.

![cenci combines isolation, workflow, and attention into a safe path from issue to reviewed pull request](assets/cenci-overview.svg)

## Choose an outcome

![Four cenci adoption profiles build from agent visibility to a guarded unattended delivery loop](assets/cenci-profiles.svg)

| Outcome | Layers | Continue with |
|---|---|---|
| Observe agent sessions | Watch | [Launch](#4-launch), then the [status surfaces](../watch/README.md) |
| Observe and isolate | Watch + Sandbox | [Launch](#4-launch), then the [sandbox guide](../sandbox/README.md) |
| Take a GitHub ticket to a reviewed PR | All three | [Configure](#5-configure-a-project), then [run a ticket](#7-run-a-ticket) |
| Run dispatch through conditional automerge | All three | [Set up Claude Code on this host](#claude-first-local-setup-on-a-new-pc) |

The installer sets up all three components by default. To limit an installation or
update, pass `--only` to `cenci-installer`, for example `cenci-installer --only
cenci-watch,cenci-sandbox`. The Watch component supplies the `cenci` binary and is
required. A regular [update](#update) without `--only` still reconciles all three. The
[sandbox and installation milestone](https://github.com/matteobortolazzo/cenci/milestone/21)
tracks [preserving installed subsets](https://github.com/matteobortolazzo/cenci/issues/1005)
and [the setup handoff](https://github.com/matteobortolazzo/cenci/issues/1006).

## 1. Prerequisites

Install:

- Linux, macOS, or WSL2
- git
- curl
- jq
- [cosign](https://docs.sigstore.dev/system_config/installation/)
- Docker or Podman
- Claude Code, Codex, or both

Claude Code is required for the complete interactive ticket-to-PR workflow. A
Codex-only installation still provides container isolation, monitoring, portable
engineering conventions, and the [Codex implementation recipe](../flow/docs/codex.md).

[OpenCode](../flow/docs/opencode.md) is temporarily disabled. See
[OpenCode support](#opencode-support-additional-opt-in-agent) below.

Optional features have separate dependencies:

| Feature | Dependency |
|---|---|
| GitHub issues and PRs | [GitHub CLI](https://cli.github.com) authenticated with `gh auth login` |
| tmux status | tmux |
| macOS menu-bar status | [SwiftBar](https://swiftbar.app) |
| desktop status | One of the documented cenci display widgets |

## 2. Install

Run one command:

```bash
curl -fsSL https://raw.githubusercontent.com/matteobortolazzo/cenci/main/install.sh | bash
```

The bootstrap downloads the latest release's installer and signature bundle,
verifies them with cosign, then runs the verified installer. That installer then
downloads its library module from the same release and verifies it the same way
before sourcing it. Verification failure stops installation. The initial bootstrap
itself is fetched over HTTPS from main.

### Review your setup

The installer shows the release, detected clients and plugins before it changes
your setup. Move with **↑/↓** or **j/k**, press **Space** to toggle an option and
**Enter** to install. **q** or **Esc** cancels. In a basic terminal or a very small
pane, enter an option number to toggle it, then press Enter on an empty line to
install. Set `NO_COLOR=1` to turn off color.

| Option | Interactive default |
|---|---|
| Sandbox image | Build only if the installed assets need it. Clear this to run `cenci sandbox build` later. |
| tmux defaults and login service | Set up missing defaults and start the daemon at login where supported. |
| lazyboards | Leave a separate install alone. A first install is optional. |
| Desktop widgets | Select only widgets already set up by cenci. Enable a new one to install it and reload its bar. |
| Host customizations | Leave the Claude status line, GitHub command grants and optional system-wide Linux link off. The link needs `sudo`. |

Explicit flags take precedence over the review. With `--yes` or without a terminal,
the installer prints a plain log and skips the review. These runs skip the image
build unless you pass `--build`. For compatibility, `--yes` on **install** also
installs all detected desktop widgets. No unattended run creates the system-wide link.

### Optional: verify before executing any downloaded script

If you prefer to verify the installer before running even the bootstrap, run the
block below as written. It first creates and enters a fresh empty temporary directory
(inside a subshell, so a failed `mktemp` or any failed step stops it and leaves your
shell where it was), because a sibling `install/lib` that you own would be sourced
without being verified. The installer trusts such a sibling only when it is owned by
you, is not world-writable and is not a symlink (group-writable is accepted), and an
empty directory guarantees there is none to trust; a lone downloaded `install.sh`
first resolves the latest release, verifies that release's installer with cosign and
re-runs it, and that installer then downloads and verifies its own library module.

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

Requires [cosign](https://docs.sigstore.dev/system_config/installation/) — the last
`cosign verify-blob` step checks the downloaded `install.sh` against cenci's pinned
release identity before it runs; verification fails closed, with no fallback to an
unverified ref.

### Optional host status line and GitHub permissions

The review has separate options for these settings. Both default to **No**,
including with `--yes`. You can also enable either during install or update.

```bash
cenci update --host-ccline --host-permissions
```

With an older cenci binary, use `cenci-installer update --host-ccline
--host-permissions` directly. `--no-host-ccline` and `--no-host-permissions` skip
the corresponding step; they do not revoke previously installed settings.

`--host-ccline` configures Claude Code's host status line. It uses an existing
`ccline` on PATH, or downloads CCometixLine 1.1.2 for Linux/macOS x64/arm64,
verifies a pinned SHA-256 digest, and installs it to `~/.local/bin/ccline`.
An existing `statusLine` is preserved. Settings use `CLAUDE_CONFIG_DIR` when set,
otherwise `~/.claude`; changed settings receive a uniquely named backup.

`--host-permissions` grants **all `gh` commands**, including issue/PR creation
and arbitrary GitHub API writes, in both detected clients. It adds `Bash(gh:*)`
to Claude's user allowlist and writes Codex's separate managed
`${CODEX_HOME:-~/.codex}/rules/cenci-host.rules`. Existing deny/prompt rules remain
effective. Restart the host clients to load the changes. These command grants do
not change filesystem/network policy, trust hooks, or approve MCP tools. Commands
wrapped in complex shell scripts can still require approval.

These host customizations persist through cenci uninstall. To revoke them, remove
only `Bash(gh:*)` from Claude's allowlist and Codex's `cenci-host.rules`; restore a
Claude settings backup to undo its status-line change, and remove the downloaded
`~/.local/bin/ccline` if it is no longer wanted.

Resolves to the latest release tag by default. That resolved ref pins the client
marketplace manifests and all three plugins' content — not just which install.sh
runs — for install, update, and repair runs, subject to the preserved Claude
settings declarations described below. Set `CENCI_REF=main` (or pass
`--ref main`) to explicitly opt into bleeding-edge, unverified main instead (unsafe;
development use only) — it is the only path that intentionally tracks main.

If Claude user settings contain the default, unpinned cenci declaration under
`extraKnownMarketplaces`, the installer backs up `~/.claude/settings.json` to a
unique `settings.json.cenci-backup.*` file, removes just that declaration, and
registers the selected release through Claude's marketplace CLI. The backup path
is printed. Removing the redundant declaration lets future updates select newer
releases without leaving a fixed settings pin behind; other settings are preserved.
If Claude's CLI recreates the declaration during registration, the installer also
backs up and removes that generated declaration at the selected ref.

Explicit refs, managed settings, customized declarations, and symlinked settings
files are preserved. These declarations can override the installer's selected ref.
When they do, the installer prints the exact settings file and key to change. To
let cenci select releases, remove only `extraKnownMarketplaces.cenci` from that
file, then run `cenci update`. For managed settings, ask the administrator to make
the change. To keep an intentional pin, leave the declaration as it is.

From a clone, run `./install.sh`. See `./install.sh --help` for all flags. The
installer registers the marketplace for each detected client and adds or refreshes
the selected components. It puts the `cenci` binary and its `cn` launch alias in
`~/.local/bin`.

### tmux defaults

When `cenci-watch` is installed, the installer also offers cenci's tmux defaults
(default yes; `--yes` and non-interactive runs accept it). They are a status-line theme
for a dedicated tmux server named `cenci`, installed as a managed copy at
`${XDG_CONFIG_HOME:-$HOME/.config}/cenci/tmux.conf`. Your own tmux server, sessions and
tmux config are never touched. Pass `--tmux-defaults` to force the step or
`--no-tmux-defaults` to skip it (the last flag given wins). Start the cenci server, or
enter it when it is already running, with:

```bash
cenci up
```

See [`cenci up`](../watch/README.md#starting-the-cenci-session-cenci-up) for what it
does and its exit codes. `cenci doctor` reports the copy's state. A copy you edited, or a file at that path that is not cenci-managed,
is never overwritten or removed, even with `--tmux-defaults`: remove the file and
re-run `cenci-installer tmux-defaults` to get the shipped defaults back.

To install only the tmux defaults, without running the rest of the install or repair
chain, use the `tmux-defaults` mode:

```bash
cenci-installer tmux-defaults
```

Run from a checkout or as the installed `cenci-installer`, it makes no network call,
because both sit beside a trusted `install/lib`. A lone downloaded `install.sh` and a
piped run (`curl ... | bash -s tmux-defaults`) first verify and re-run the latest
release's installer, which verifies its own library module. It needs neither Claude Code nor Codex, and it follows the
same rules as above: only a missing copy, or an unmodified managed one, is written.
`--only` and `--no-tmux-defaults` are usage errors with it; other flags have no effect. `cenci up` and
`cenci autonomy setup` (for an active mode) point at this command when the file is
missing.

## 3. Verify

`doctor` changes nothing and separates required platform dependencies, detected
clients, optional feature dependencies, installed components, launchers, and image
readiness:

```bash
cenci doctor
```

Warnings for optional features are safe to defer. Fix any required item marked with
`✗` before continuing.

## 4. Launch

```bash
cn           # Claude Code
cn xt        # Codex (or: cn --agent codex)
```

Run this from a git repository — only that repository root is mounted at
`/workspace`. cenci-watch needs no separate binary install: the first supported
client session provisions it and starts the shared host daemon.

To refine from your phone, run `cenci run refine 42` in the repository on your
Herdr Core host. Open that agent in Herdr Mobile to answer its questions.
[Herdr Mobile setup and workflow](../watch/README.md#refine-and-implement-from-herdr-mobile)

`cenci run` uses Herdr Core and needs no tmux installation (dispatch still uses
tmux, as does babysit when armed from it). If it answers `unknown:` because legacy tmux work may still hold
the ticket, follow the `recovery:` line: let that work finish or close its window.
Stopping a babysit supervisor does not end a repair worker it started. See
[Draining legacy tmux runs](../watch/README.md#draining-legacy-tmux-runs).

Claude Code and Codex both read the repository's canonical `AGENTS.md` guidance natively,
and `/cenci:configure` generates no `CLAUDE.md`. A `CLAUDE.md` is an optional fallback
adapter you opt in to, and an existing `CLAUDE.md` or `CLAUDE.local.md` at or above the
working directory makes Claude Code skip native `AGENTS.md` loading. See
[`flow/docs/claude-instruction-files.md`](../flow/docs/claude-instruction-files.md) for the
version floor, that suppression trap and the fallback.

If Codex reports updated plugin hooks as pending, review them with `/hooks`: pending hooks are
inactive protection, and every mutating Codex workflow (implement, address-review, refactor,
ci-repair, babysit-attention, refine, configure, maintain, orchestrate, sync, and babysit's Codex step) runs a
guard canary first and refuses to start until it passes (a passing check is reused for the same Codex
thread for up to 4 hours and cleared by any refusal). `cn xt`
sessions pass the trust-bypass flag, so they are labelled
"hook trust bypassed by launcher (explicit flag)"; cenci never changes hook trust, and
`cenci doctor` does not verify it.

## 5. Configure a project

In a sandboxed Claude Code session, run once:

```text
/cenci:configure
```

This detects the stack, writes project guidance, configures workflow metadata, and can
generate a reviewed per-repository sandbox image definition. Codex-only users follow
the [portable project and implementation guidance](../flow/docs/codex.md); the
interactive configure skill is Claude Code-only. See
[flow/README.md's "What `/cenci:configure` creates"](../flow/README.md#what-cenciconfigure-creates)
for the generated file layout, including the monorepo progressive-disclosure structure.
[Configuration defaults](configuration-defaults.md) lists every setup control with its
default, and the rollback path for each deprecated choice.

## 6. Keep the project healthy

cenci's maintenance checks are a core workflow feature, not a lazyboards add-on — they
work the same whether or not you ever set up a board.

Every `/cenci:implement` run already automatically checks documentation and generated
indexes affected by the files it changes, and repairs or reports what it finds — no
setup required. Optional `.cenci/config.json` controls change the policy without
disabling correctness: `checkDuringImplement: false` keeps the check report-only,
including CI-blocking `fail` results, which disables the Phase 9 push gate,
`generatedDocs: false` skips marker-bounded generated-section maintenance, and
`maintenance.enabled` controls only scheduled/reminder UX.

To limit implement runs to required documentation work, see [flow/README.md's documentation policy](../flow/README.md#documentation-policy).

For a full, on-demand audit of the whole project — workflow structure, docs, client
adapters (Claude Code, Codex, OpenCode), and accumulated rules — run:

```text
/cenci:maintain
```

It reports findings with proposed repairs and opens a PR with the cleanup once you
approve. See [flow/README.md's maintenance section](../flow/README.md#maintaining-the-project)
for each mode (`structure`, `docs`, `clients`, `rules`).

## 7. Run a ticket

```text
/cenci:refine 42
/cenci:implement 42
/cenci:babysit <pr-number>
```

After implementation opens the PR, `babysit` checks CI and review feedback
immediately, then schedules progressively quieter checks until the PR merges or
closes. It can fix actionable failures and comments while preserving approval gates;
on merge it performs the final `In Review → Implemented` transition. The persistent
supervisor supports both Claude Code and Codex. See
[Babysitting a PR](../flow/README.md#babysitting-a-pr) for pacing and safety details.

The lifecycle is always:

![A ticket moves through human-gated refinement and planning, an autonomous engineering run, and PR follow-through](assets/cenci-pipeline.svg)

For UI work, refinement can branch through a dedicated design ticket. Planning saves
an approved `.plans/` file and applies `Planned`; implementation or automated dispatch
(`cenci dispatch`) picks it up and applies the transient `Working` state. PR creation
applies `In Review`, and merge completion applies `Implemented`.

## Claude-first local setup on a new PC

Install cenci, Claude Code and the project plugins, then authenticate GitHub and Claude Code. From a host checkout run `cenci autonomy setup`, choose Claude and set the maximum number of workers this repo may use. Each PC stores its own choices. Use one active runner per repository.

Choose **PR-only** to have refined tickets implemented and opened for human review. **Eligible-automerge** adds gated merges for tickets explicitly granted `automerge:ok`. Run `cenci autonomy status` for the effective mode and prerequisite failures, then `cenci up` to open the runner workspace. For revocation run setup again and select **off**. [Autonomy guide](autonomous-loop.md)

## 8. Optional: remove the gates

![The guarded autonomy chain requires explicit planning, dispatch, repository policy, fleet, and per-ticket grants before conditional automerge](assets/cenci-autonomous-loop.svg)

Refinement, plan review and merging have independent controls. In PR-only mode, the loop stops at an open PR. For eligible merges, review the shared policy and confirm the per-ticket grant. The guide explains each merge hold and how to resume. [Autonomy controls](autonomous-loop.md) · [Installed pilot status](claude-pilot-evidence.md)

## Selective adoption

Want the isolation and attention layers on a repo that doesn't use the gated pipeline?
[Selective adoption](selective-adoption.md) covers the per-repo disable recipe, what you
lose and how to replace it, and the residual gaps that have no mitigation.

## OpenCode support (additional, opt-in agent)

OpenCode is temporarily disabled. Install and update skip it silently. Direct sessions,
workflow runs (including user templates), dispatch, babysit, and explicit agent/plugin
updates refuse; bulk updates skip OpenCode.

Existing host settings, credentials, containers, and volumes remain intact.
`cenci doctor` reports the pause and can inspect legacy registration/authentication.
Diagnosis, stopping, and cleanup remain available; `cenci uninstall` can remove
cenci-owned skill symlinks and plugin registration while preserving other settings.

Older cenci versions may have added `permission` (global allow-all) and `autoupdate`
to the host `opencode.json`. If that file still grants global allow-all permissions,
`cenci doctor` warns and `cenci uninstall` prints a one-line hint, both with a manual
`jq 'del(.permission, .autoupdate)'` command to run if you did not set those keys
yourself. cenci never edits the file, and its sandbox permission seeding stays
container-only.

OpenCode-only fixes and re-enablement proposals are archived as not planned in the
[historical owner-opt-in milestone](https://github.com/matteobortolazzo/cenci/milestone/18).
The original re-enablement scope remains in
[#1222](https://github.com/matteobortolazzo/cenci/issues/1222); reopening it requires
an explicit owner decision. Shared Claude/Codex work follows the
[current roadmap](roadmap.md).

## Update

If you use Codex, finish your sessions and close Codex, including any shared
app-server, before updating. Run the command from a separate terminal. Keep
Codex closed until it finishes.

```bash
cenci update
```

`cenci update` runs without setup questions. It refreshes the marketplace, adds
missing components and updates existing ones for each detected client. A terminal
shows the result for each plugin and client. The updater refreshes launchers,
restarts the daemon and refreshes existing cenci desktop widgets. It skips new
widgets, login-service setup and the system-wide link.

The host receives Flow and Sandbox updates through the latest verified Watch
release. After either plugin version changes, a Watch patch ships the updated
marketplace if needed. A sandbox can see a change on `main` while that release
is building. If a worker reports an incompatible version, wait for the
[Watch release](https://github.com/matteobortolazzo/cenci/releases/latest)
to include the new plugin, then update and reopen the host client.

Codex sessions remember the exact versioned paths to trusted hooks. Replacing
an installed plugin can remove those paths even when the version is unchanged.
Before refreshing an existing Flow or Watch plugin, the installer checks for
Codex processes owned by your user. If it sees one or cannot check, it stops.
The first check precedes marketplace changes. A second check before each
replacement can stop an update partway through if you reopened Codex.
Close Codex, check that `ps` works, then rerun the update. The installer
never redirects an old hook path or accepts new hook trust for you.
Review pending changes in `/hooks` after reopening Codex.

On Linux, a Codex process in a container can appear in the host process list
under your user ID and stop the host update too. Close those sessions first.
For containers with separate process lists, the installer also checks inside
each running sandbox. If a sandbox cannot confirm that Codex is idle, its
refresh warns and the rest of the update continues. Close Codex there and
rerun `cenci sandbox update-plugins --all`. If the selected Watch binary
predates this check, the installer defers the sandbox refresh until you
update Watch.

By default a terminal update checks image freshness after refreshing the plugins.
If the image may be stale, run `cenci sandbox build` when convenient. Use
`cenci update --build` to force the build during the update, or `--no-build` to
skip the selected image check.

Existing agent volumes refresh using a separate shared image on each runtime.
If that image needs a build, the updater defers that runtime's refresh unless
you passed `--build`. Run `cenci sandbox update-agent --all` when ready to
build the shared image and refresh those volumes.

If you installed `lazyboards` separately, including with
`go install github.com/matteobortolazzo/lazyboards@latest`, keep using that
method to update it. `cenci doctor` reports the path as externally managed.
If the command is missing, `cenci update --lazyboards` installs a cenci-managed
release. Normal updates refresh that copy with checksum verification.
`--no-lazyboards` skips it. An existing external command satisfies
`--lazyboards` without creating a second copy. The installer also checks
`GOBIN`, the first `GOPATH` entry's `bin` directory and `~/go/bin` when the
command is missing from `PATH`. In that case, `cenci doctor` and an explicit
`--lazyboards` request tell you which directory to add to `PATH`.

If you have both copies, cenci still verifies and updates its own copy.
When the external one comes first on `PATH`, the updater identifies it as
active and leaves it alone. Run `cenci doctor` to see both paths.

A normal update also refreshes an existing, unmodified tmux defaults copy (the new
defaults apply the next time the cenci tmux server starts) but never creates one. To
create a missing copy, run the installer directly: `cenci-installer tmux-defaults`
installs only the copy (`cenci update` does not forward the tmux flags), and
`cenci-installer update --tmux-defaults` creates it as part of an update.

The host binary follows the active installed cenci-watch version, ignoring older
cache timestamps. If both clients are installed, it uses the newer active version.
If that binary cannot be provisioned, an available older binary remains usable,
but the update exits nonzero and reports that the binary update is incomplete.
Check the bootstrap log (`${TMPDIR:-/tmp}/cenci-bootstrap.log`) and retry
`cenci update`. Restart agent sessions to load updated plugins.

The components version independently. Compare the release tag with the **Watch**
row (`cenci-watch` in plain logs). **Flow** is the `cenci` workflow plugin.

`cenci update` now requires `cosign` to be installed — it downloads and verifies a
fresh installer before applying it, the same fail-closed check that piped installs have
always used. If cosign is missing, `cenci update` stops with an actionable message
instead of silently falling back to the currently-installed (possibly stale) installer;
`cenci doctor` reports this as a hard failure rather than a warning.

### Troubleshooting: `cenci update` reports success but the version never changes

Older installations can run a stale local updater or select an old cached binary.
Rerun the current installer to repair the installation using the latest release:

```bash
curl -fsSL https://raw.githubusercontent.com/matteobortolazzo/cenci/main/install.sh | bash
cenci --version
cenci doctor
```

This detects Claude Code and Codex automatically. Compare `cenci --version` with
the installer's **cenci-watch** version; the workflow and sandbox components have
independent version numbers. An unchanged version can also mean you already have
the latest published release. Updates use that release's snapshot of all three
components; changes on main reach this channel when a new Watch release is published.

## Uninstall

```bash
cenci uninstall
```

The command removes installed plugins, `PATH` links, the daemon, and config by
delegating to the managed `cenci-installer uninstall` wrapper. `cenci uninstall`
takes no flags or arguments; destructive flags like `--yes` and `--lazyboards`
require invoking `cenci-installer uninstall` directly. Adding `--lazyboards`
removes the cenci-managed binary and legacy global config. If cenci detects an
external installation, it keeps that binary and the shared config, even when
it removes a separate cenci-managed copy.

Uninstall also removes an unmodified tmux defaults copy and lists it in the "This will
remove:" preview; a modified or non-cenci-managed file is kept and its path reported.
To keep an unmodified copy too, run `cenci-installer uninstall --yes
--no-tmux-defaults`.

## Troubleshooting

| Symptom | Resolution |
|---|---|
| Neither client is detected | Install Claude Code, Codex, or both, then rerun the installer |
| `cenci` or `cn` is not found | Add `~/.local/bin` to `PATH`, then rerun the install command |
| cenci status has not appeared | Start a new agent session and inspect `${TMPDIR:-/tmp}/cenci-bootstrap.log` |
| Codex skills are missing | Confirm `codex plugin list`, then restart Codex after installation |
| Claude commands are missing | Confirm `claude plugin list`, then restart Claude Code after installation |
| Sandbox image is absent | Run `cenci sandbox build` |
| GitHub operations fail | Install `gh` and run `gh auth login` |

Platform and display-specific troubleshooting lives in the internal layer references:
[cenci-sandbox](../sandbox/README.md) and [cenci-watch](../watch/README.md).

## Advanced and recovery: standalone installation

Use this only when developing a component or recovering a broken installer run. Run
the commands for each client you actually use:

```bash
claude plugin marketplace add matteobortolazzo/cenci
claude plugin install cenci@cenci
claude plugin install cenci-watch@cenci
claude plugin install cenci-sandbox@cenci

codex plugin marketplace add matteobortolazzo/cenci
codex plugin add cenci@cenci
codex plugin add cenci-watch@cenci
codex plugin add cenci-sandbox@cenci
```

Then rerun `./install.sh` to restore launchers, cenci-watch wiring, and image setup.
Optional desktop/menu-bar widgets are configured from the relevant
[cenci-watch display documentation](../watch/README.md); they are not another
cenci install.
