# cenci-sandbox

> **OpenCode is temporarily disabled.** New sessions and agent/plugin updates refuse;
> bulk updates skip it. Existing resources can still be inspected, stopped, and cleaned
> up. OpenCode implementation details below are retained for future work in the
> [owner-opt-in milestone](https://github.com/matteobortolazzo/cenci/milestone/18).

> Part of [cenci](../README.md) — the **isolation layer**. See the root README for
> the one-command install and how the isolation, workflow, and attention layers fit together.

Container images and runtime for cenci: run Claude Code or Codex at full permissions
without giving the agent your whole host. Each launch mounts only the current
repository into an isolated Docker or Podman container.

The `cenci` binary is the entry point — `cenci open` (alias `cn`) launches or attaches
sessions, and `cenci sandbox <verb>` handles builds and maintenance. This project ships
the image and runtime assets it runs (Dockerfiles, fragments, `entrypoint.sh`,
container-side scripts). The full CLI reference — every verb, flag, and the one-token
shortcut table — lives in
[cenci-watch's README](../watch/README.md#sandbox-management-and-session-launching-cenci-sandbox-cenci-open).

![cenci-sandbox mounts the current repository into a deliberately small container boundary for a full-permission coding agent](../docs/assets/cenci-sandbox-boundary.svg)

## How a session starts

1. **Resolve the scope.** `cenci open` detects the current git root, selected agent,
   and available container runtime.
2. **Prepare trusted runtime assets.** It builds or reuses the sandbox image and, on
   first use, bootstraps the selected official agent CLI into a shared volume that
   workloads mount read-only.
3. **Start or reuse the repository container.** The repository is mounted at
   `/workspace`; agent configuration lives in an agent- and repository-specific home
   volume so later sessions can resume.
4. **Enter at full permissions.** The launcher execs the agent inside the container.
   No inbound ports are published by default; `--host-network` and `--dind` are explicit
   boundary-widening choices.

The container limits host exposure; it does not make code inside the repository
trusted. The agent can still modify the mounted repository and use outbound network
access. See the [security model](../SECURITY.md) for guarantees and non-goals.

## Prerequisites

- Docker or Podman installed on the host
- Neither agent CLI needs to be installed on the host for container execution: first launch
  bootstraps the selected CLI at its verified official `latest` release into a host-global,
  read-only-at-workload volume (see
  [Choosing an agent](#choosing-an-agent)). You still need each agent's **auth** on the host
  so credentials can be staged into the container.
- Claude auth on the host when using `--agent claude` (the default) — the usual `claude`
  login on the host writes `~/.claude/.credentials.json`, which is staged in read-only.
- Codex auth on the host when using `--agent codex` — run `codex login` to create
  `~/.codex/auth.json`, or export `OPENAI_API_KEY`.
- OpenCode auth on the host when using `--agent opencode` — run `opencode auth login` to
  create `~/.local/share/opencode/auth.json` (staged read-only, mode 600, mirrors Codex), or
  export `ANTHROPIC_API_KEY` / `OPENAI_API_KEY`.

## Installation

The easiest path is the [one-command installer](../docs/getting-started.md), which
installs the plugin, puts the `cenci` binary (and its `cn` launch alias) on your PATH,
and offers to build the image:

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

### Advanced / development: standalone setup

Install the plugin from the marketplace, then run the setup skill—it verifies the
`cenci` binary resolves on your PATH and builds the container image:

```bash
claude plugin marketplace add matteobortolazzo/cenci
claude plugin install cenci-sandbox
/cenci-sandbox:setup
```

`/cenci-sandbox:setup` accepts `--check-only` (verify only, skip the build) or `--build-only`
(rebuild the image, skip the verification). Update later with `claude plugin update cenci-sandbox`,
then re-run `/cenci-sandbox:setup --build-only` if the Dockerfile changed.

The `setup` skill is Claude Code-only because it relies on Claude's interactive and
plugin-root extensions. Codex users should use the cenci installer, which
installs the same cenci-sandbox plugin for Codex and sets up the `cenci` binary outside the
agent session.

<details>
<summary>Manual setup (without the plugin)</summary>

Install the `cenci` binary by hand (see
[Install the binary manually](../watch/README.md#install-the-binary-manually) in
cenci-watch's README) and make sure it resolves on your PATH — optionally with a
`cn` symlink next to it for the short launch alias. Then build the image:

```bash
cenci sandbox build
```

Without the installed plugin, point the launcher at a local checkout's assets:
`CENCI_SANDBOX_ASSETS=/path/to/cenci/sandbox cenci sandbox build`.

</details>

## Usage

```bash
# Launch or attach a session (full permissions — the container is the security boundary)
cn                    # Claude Code (`cn <args>` is exactly `cenci open <args>`)
cn xa                 # Codex, gpt-6.3-astra
cn ch                 # Claude, haiku (shortcuts: ch/cs/co/cf, xl/xt/xa/xs)
cenci open --agent codex --model gpt-6.2-sol --name mybox
# OpenCode launches are temporarily disabled.

# Pass args through to the agent CLI — everything after a bare -- is forwarded verbatim
cn -- -p "fix the tests"
cn cs -- --resume

# Open a bash shell for manual setup / troubleshooting
cenci open --shell

# Build / maintain the images
cenci sandbox build   # (re)build the image
cenci sandbox prune             # clean up superseded base tags, dangling images, stopped sandbox containers
cenci sandbox prune --images    # …and prompt ([y/N], default deny) to remove per-repo images too
```

A rebuild never touches already-running containers — a container's image is
fixed at create time — so an existing session keeps running the old image
until it's stopped and relaunched. `cenci sandbox build` names any running
sandboxes still on the old image so you know which ones need it.

This is deliberately just a taste: the full launcher reference — every `cenci open`
flag (`--agent`, `--model`, `--name`, `--shell`, `--dind`, `--no-dind`, `--host-network`,
`--add-dir`, `--reseed-creds`), the `cenci sandbox` verbs (`build`, `build-base`, `prune`,
`update-agent`, `update-plugins`, `reseed-creds`, `reap-orphans`, `ls`, `stop`), the shortcut table,
and the flag-parsing rules (unknown long flags are usage errors and exit 2; agent
flags go after `--`) — lives in
[cenci-watch's README](../watch/README.md#sandbox-management-and-session-launching-cenci-sandbox-cenci-open).

### Per-repo containers

Run the launcher (`cn` / `cenci open`) from inside a git repo (or any subdirectory of
one) and it mounts **only that repo's root** at `/workspace` — not your whole `~/Repos`.
The container `WORKDIR` mirrors your host `$PWD` relative to the repo root, so launching
from a subdirectory starts the shell/agent in the matching `/workspace/<subpath>`.
`--add-dir <path>` is the one opt-in exception: it also mounts that host directory
read-write at `/repos/<slug>` (see the
[`cenci open` reference](../watch/README.md#sandbox-management-and-session-launching-cenci-sandbox-cenci-open)).

The container name and home volume are derived from the repo directory name (slugified):
`<agent>-cenci-<repo-slug>` / `<agent>-cenci-home-<repo-slug>`. Pass `--name` to append an
extra suffix (`<agent>-cenci-<repo-slug>-<name>`) when you need more than one sandbox for
the same repo in parallel — e.g. one per git worktree.

If a repo's directory contains `.cenci/Dockerfile`, that repo gets its own thin
image (`cenci-sandbox-<repo-slug>:latest`, built `FROM` the shared base image) instead of
the monolith — see [Per-repo images](#per-repo-images) below. Repos without that file
still get single-repo mounting, just using the shared `cenci-sandbox:latest` image.

**Clean break:** per-repo launches always start from a fresh `<agent>-cenci-home-<repo-slug>`
volume — there is no automatic migration from an existing `<agent>-cenci-home-default`
volume created by an older whole-`~/Repos` launch. Re-authenticate (or delete the old
volume once you've confirmed you don't need it — see
[Reset an instance](#reset-an-instance)).

**Caveat:** two different repos that share the same directory basename (e.g.
`~/Repos/foo/api` and `~/work/foo/api`, both named `api`) slugify to the same name and
would collide on the same container/volume. So do directory names that differ only in
case or in replaced characters (anything outside `a-z`, `0-9`, `_`, `.` and `-` becomes
`-`), such as `My App` and `my-app`. Use `--name` to disambiguate if you work with such
repos side by side. The shared home volume also shares what is stored in it: a repository
without a grant can read an Azure login seeded for the other one (see
[Withdraw the grant](#withdraw-the-grant)). `--name` separates the two only when the
other repository does not use the same name, and only when the resulting volume name is
otherwise unused (`--name web` in `api` uses the same volume as a directory named
`api-web`).

Running `cenci open` **outside** any git repo falls back to the legacy scheme: the whole
`~/Repos` directory is mounted at `/workspace`, and the container/volume are named
`<agent>-cenci-<name>` / `<agent>-cenci-home-<name>` (default name `default`) — unchanged
from previous versions, so existing `<agent>-cenci-home-default`-style volumes keep
working untouched.

The repository container runs detached, and every shell or agent is launched as an
independent `exec` session inside it. Closing any terminal or tmux window therefore
ends only that shell or agent; it cannot terminate the other windows sharing the
container. If a container with the same name is already running, the launcher reuses
it.

### Choosing an agent

`cenci open` launches Claude Code by default. Pass `--agent codex` (or use an
`xl`/`xt`/`xa`/`xs` shortcut) to launch Codex instead. `--agent opencode` currently refuses
because OpenCode is temporarily disabled. Enabled agents run at full permission
inside the container — Claude with `--dangerously-skip-permissions`, Codex with
`--dangerously-bypass-approvals-and-sandbox --dangerously-bypass-hook-trust`. OpenCode has no
equivalent CLI flag; its permissions are config-driven via a seeded `opencode.json` instead —
see [Permission model](#permission-model).

Containers and home volumes are **namespaced by agent**, so the three never collide:
the **Claude agent** uses the `claude-cenci-` prefix; the **Codex agent** (`--agent
codex` / `cn xt`) uses `codex-cenci-`; the **OpenCode agent** (`--agent opencode`) uses
`opencode-cenci-`. The rest of the name is the repo slug (or the legacy `<name>`
outside a git repo — see [Per-repo containers](#per-repo-containers) above), e.g.
`claude-cenci-my-project` / `claude-cenci-home-my-project`. The executable itself is shared
across every repository and named instance on the host in `cenci-agent-cli-claude`,
`cenci-agent-cli-codex`, or `cenci-agent-cli-opencode`, mounted read-only at
`/opt/cenci-agent`. Sessions invoke its absolute path, so an old or tampered executable in a
home volume cannot shadow it.

When the shared volume is absent, the launcher resolves an exact official version and SHA-512
integrity, then installs it in a short-lived updater with no repository, home, credentials,
API keys, host network, or container socket. Registry signatures and available npm provenance
are verified before required postinstall code runs there. Codex provenance must identify
`openai/codex`; Claude Code and OpenCode currently publish registry signatures but no npm
provenance, so their remaining trust boundary is the vendor's legitimate npm release
authority. A malicious release legitimately published by a vendor cannot be prevented by
package integrity alone.

Updates use a volume-scoped `flock`, versioned staging, a `--version` health check, and an
atomic `current` symlink. The previous release is retained; a failed or interrupted update
leaves the active release untouched. Launches do no network or version check after bootstrap.
Native update flows are disabled because workload mounts cannot modify the CLI. Explicit
updates are global across repositories. Running containers from the older writable-home
lifecycle must be stopped and relaunched before attachment.

**`update-agent` mutates a host-global volume shared by every sandbox** — not just this
repo's — including pinning or downgrading via `--version`. Every repository and named
instance on the host resolves the same `current` symlink.

`--version` writes a persistent pin. A bare `update-agent` reports the pin.
Run `cenci sandbox update-agent --agent <agent> --unpin` to clear it and
resume the configured update policy.

**Managed updates** keep only the current and previous releases on disk. An
already-running sandbox holds its agent CLI open from the release directory it started
with, so two `update-agent` calls in a row (while that session is still running) can prune
the release out from under it — the version currently executing is neither "current" nor
"previous" once two newer updates have landed. `update-agent`'s own output notes this:
already-running sandboxes keep using the version they started with and must be relaunched
to pick up an update, but a session spanning two or more updates can hit this race. This
is a known limitation, not a bug to work around by widening retention.

## First-Run Setup

If `~/.claude/.credentials.json` and `~/.config/gh/hosts.yml` exist on the host, they are automatically injected into the container. **No manual auth needed** — with one exception for the GitHub CLI, see [GitHub CLI auth](#github-cli-auth) below.

Claude (and Codex) OAuth uses rotating refresh tokens: after the sandbox's first
token refresh, the volume's credentials become an independent login from the
host's — like being signed in on two machines. Claude and Codex credentials are
therefore **seeded only when the volume has none yet** and never overwritten on
later starts: each instance stays logged in indefinitely, and using the sandbox
all day can no longer log your host session out (you may see one final host
re-login right after a volume is first seeded, then both sides are stable). The
GitHub CLI has no such refresh cycle, so its copies never fork this way and
`hosts.yml` is still refreshed from the host on every start — as long as it
actually carries the token, see [GitHub CLI auth](#github-cli-auth).
OpenCode's `auth.json` (when present) goes
through the same seed-once staging path — see
[OpenCode auth](#opencode-auth) below.

The "independent login" and "stays logged in indefinitely" statements above describe the
intended design, not verified provider behavior: whether either provider rotates refresh
tokens, detects their reuse or tolerates several holders of one login is listed under
[Unresolved](./docs/host-auth-lifecycle.md#unresolved) in the login lifecycle report.

If an instance's login does die (e.g. you revoked all sessions on claude.ai),
force a one-time re-copy from the host:

```bash
cenci open --reseed-creds
# or the maintenance-verb alias:
cenci sandbox reseed-creds
```

### Login lifecycle and limits

Claude and Codex credentials are copied from the host into a sandbox's home volume once,
when the volume has none, and are not overwritten on later starts. Two consequences follow:

- **A volume copy can go stale.** If the host refreshes or replaces its login after the
  volume was seeded, the volume keeps its older copy. With rotating refresh tokens that copy
  may no longer work. `cenci open --reseed-creds` (or `cenci sandbox reseed-creds`) re-copies
  the host's current login over the volume's, and is the recovery path. The re-copy only
  helps if the host login itself is still valid.
- **Several sandboxes and the host holding one login is unverified.** Whether the host and
  more than one sandbox can safely keep the same account's login at once, who wins a
  simultaneous refresh, and what a refresh interrupted by a crash leaves behind have not been
  established for either provider. Nothing here claims they are safe.

Any credential the agent CLI reads inside the container is readable by any process running
as the same user there, repository code included. Seamless shared login across the host and
sandboxes is currently unsupported; the investigation, its evidence tiers, the modeled
failure cases and the manual verification matrix are in
[`docs/host-auth-lifecycle.md`](./docs/host-auth-lifecycle.md). The matching failure cases
run credential-free in `sandbox/tests/auth-lifecycle.test.sh`.

### GitHub CLI auth

`gh auth login` defaults to **secure storage**: the token goes into the host OS
keyring and `~/.config/gh/hosts.yml` records only the account name. The
container has no access to a host keyring — there is no secret-service provider
in the image, and starting a session bus doesn't supply one.

A token-less `hosts.yml` is worse than none at all: gh's multi-account config
migration finds an account whose token it can't resolve and aborts, so **every**
gh command fails — including `gh --version`, and including runs with `GH_TOKEN`
set, because the migration happens on config load, before auth resolution. The
error names dbus and reads like a missing package, which it isn't:

```
failed to migrate config: cowardly refusing to continue with multi account
migration: couldn't find oauth token for "github.com": dbus: couldn't determine
address of session bus
```

So the sandbox **skips** a token-less `hosts.yml` rather than copying it in, and
warns on startup. gh then starts clean and honours `GH_TOKEN`. To get a real
login, either store the token in the file on the host and re-open the sandbox:

```bash
gh auth login --insecure-storage   # on the host; writes oauth_token into hosts.yml
```

…or log in inside the container:

```bash
gh auth login                      # inside the sandbox
```

An in-container login persists in the home volume and is no longer overwritten
by a token-less host file on the next start. A host file that *does* carry a
token still wins, so host re-auths keep propagating as before.

**One login invalidates the others.** GitHub issues one OAuth token per user
per app, so a fresh `gh auth login` anywhere — host or another container —
invalidates the token every other copy is holding. The symptom is a sandbox
that was working suddenly failing with:

```
The token in /home/dev/.config/gh/hosts.yml is invalid.
```

…or `git push` rejected with `Invalid username or token`. This is not the
token-less case above and no warning fires for it — gh's config is well-formed,
the token in it is simply dead. Re-open the sandbox to re-copy the current host
token, or log in again inside the container.

**Which to pick.** Home volumes are per agent *and* per repo
(`<agent>-cenci-home-<slug>`), so an in-container login covers exactly one
sandbox — you repeat it for every repo and every agent. The host file is
bind-mounted read-only into every container the launcher starts, so
`--insecure-storage` is the only way to log in once and have it reach them all,
including repos you haven't opened yet.

#### Security tradeoff of `--insecure-storage`

`--insecure-storage` writes the token in plaintext to `~/.config/gh/hosts.yml`
on the host (mode 600). This repo accepts that tradeoff deliberately, for the
sharing above. What it actually costs:

- **You lose at-rest encryption.** A locked keyring (machine off, or you logged
  out) keeps the token encrypted; a file doesn't. Full-disk encryption covers
  most of this while the machine is off.
- **You lose accident resistance.** The file travels with anything that sweeps
  up `~/.config` — backups, dotfile repos, `cp -r`, support bundles. This is the
  likeliest real leak path, and the strongest reason to prefer the keyring.
- **You do not lose runtime isolation, because there wasn't any.** The keyring
  is unlocked by PAM at login, so any process running as you can read the token
  over D-Bus while your session is active. It is encryption at rest, not a
  sandbox.
- **The delta is one plaintext copy, not zero-to-one.** Any container with a
  working `gh` already holds the token in plaintext in its home volume — a
  container can't reach a host keyring, so every path that makes `gh` work
  inside one materializes it on disk somewhere. `--insecure-storage` adds a
  second copy, in the more backup-exposed location.

**Scope the token — it matters more than where it's stored.** A default
`gh auth login` token carries `repo`, which is read/write across every private
repo you can see, handed to agents running with `--dangerously-skip-permissions`.
Prefer a fine-grained PAT limited to the repos the sandbox touches, with an
expiry set. That bounds the blast radius far more than the storage choice does.

If you'd rather not have the token on the host filesystem at all, use the
per-repo in-container login instead and accept repeating it per sandbox.

### Onboarding prompts

Claude Code's first-run wizard — the theme picker, the terminal "anti-flicker"
setup, and the account/login step — is driven by `/home/dev/.claude.json`, which
lives in the persistent home volume. The entrypoint seeds
`hasCompletedOnboarding` on start, so a fresh instance jumps straight to a usable
session and you won't see those prompts. If an older volume still shows them
once, completing the wizard is recorded in the volume and won't recur for that
instance. They only reappear for a **new `--name` instance** (its own fresh
volume) or after you reset/delete a volume.

### Status lines

Both agents get a status line out of the box:

- **Claude Code** — [CCometixLine](https://github.com/Haleclipse/CCometixLine) (`ccline`)
  is baked into the base image at `/usr/local/bin/ccline`, and the entrypoint seeds a
  `statusLine` entry into the volume's `settings.json` **only if none is set** — customize
  it inside the container and your version wins.
- **Codex** — uses its native status line: the entrypoint seeds `[tui] status_line`
  (model, cwd, context usage, tokens, 5-hour/weekly rate limits) into
  `/home/dev/.codex/config.toml`. An existing `[tui]` table or `status_line` key is left
  untouched; tweak it with Codex's `/statusline` command.

### Personal skills and instructions

To use a personal Claude Code or Codex skill in a sandbox, select its directory
in your host cenci configuration at `$XDG_CONFIG_HOME/cenci/config.json`
(default `~/.config/cenci/config.json`). Each selection applies to one agent
and an explicit list of repository roots. Use absolute canonical paths. For
example, this configuration shares one skill and one personal instruction file
with each client in the same repository.

```json
{
  "sandboxHostProfiles": {
    "claude": {
      "repositories": ["/home/alex/code/example"],
      "content": {
        "skillDirectories": ["/home/alex/.claude/skills/review"],
        "instructionFile": "/home/alex/.claude/CLAUDE.md"
      }
    },
    "codex": {
      "repositories": ["/home/alex/code/example"],
      "content": {
        "skillDirectories": ["/home/alex/.agents/skills/review"],
        "instructionFile": "/home/alex/.codex/AGENTS.md"
      }
    }
  }
}
```

Select each skill by its directory containing `SKILL.md`. Every file under
that directory becomes readable in the container. For Codex, use the absolute
path to your personal `AGENTS.md` or `AGENTS.override.md` when you use a custom
Codex home. Claude accepts `CLAUDE.md`. Use local files owned by you or root,
under your home and outside a Git checkout, with write access limited to their
owner. Within skills, a relative symlink can point to a regular file within
the selected directory. The launcher rejects hard-linked files, broken or
escaping links, special files, and ambiguous mount delimiters in paths. The
launcher stages the selected sources read-only under `/opt/cenci-host-content`
and makes them available through the client's personal discovery paths. Project
instructions keep their usual scope. If a sandbox-local personal skill or
instruction already occupies a selected name, choose a different skill name or
move the conflicting file in the sandbox home before opening the agent.

The launcher refuses a source in a sensitive host location and exits 1 before
any runtime call. The error names the fleet config file, the key
(`sandboxHostProfiles.<agent>.content.skillDirectories[<index>]` or
`sandboxHostProfiles.<agent>.content.instructionFile`), the entry and the
reason. A source cannot be `$HOME`, `~/.claude`, `~/.codex`, the host
`$CODEX_HOME` or a parent of any of them, and cannot overlap
`~/.claude/.credentials.json` or the `auth.json` in `~/.codex` or `$CODEX_HOME`.
It also cannot overlap the other locations `--add-dir` refuses: SSH and GnuPG
keys, cenci's fleet config and state, runtime and session sockets, the
directories on your `$PATH` and the tool homes the host runs programs from.
A skill below one of those homes, such as `~/.claude/skills/review` or a skill
inside `$CODEX_HOME/skills`, is still accepted. The source must also stay under
your home, so a `$CODEX_HOME` outside it cannot supply content.

A host profile supports `repositories`, `content`, `preferences` and `version`
only. `sandboxHostProfiles.<agent>.plugins` is rejected as not yet supported,
and so is any `sandboxHostProfiles` key other than `claude` and `codex`, such as
`opencode`. Both refusals name the key. An unsupported agent key is refused on
every Claude Code and Codex launch, while `plugins` under an agent's profile is
refused on that agent's launches, so a config that holds one must remove it
first.

Edit a skill on the host and open another agent session to use the change.
Adding or removing selected sources, replacing an entire skill directory, or
atomically replacing the selected instruction file can require recreating the
container. Check `cenci audit --agent claude` or `cenci audit --agent codex` for
the configured paths, observed mounts, and whether recreation is required.
Stop the scoped container and run `cenci open` again when prompted. The
per-scope home volume retains local content and session history.

Remove the host selection to disable sharing. A repository can also opt out
with `{"sandbox":{"hostProfile":false}}` in its `.cenci/config.json`. On the
next activation cenci cleans up its discovery links. A repository can never
grant access to a host source.

### Personal agent preferences

Add a `preferences` object beside `repositories` in a Claude or Codex host
profile to inherit settings on every `cenci open`. Give `source` the absolute
path to the personal settings file. It follows the same repository authorization,
path ownership and repository opt-out rules as personal skills. For example:

```json
{
  "sandboxHostProfiles": {
    "claude": {
      "repositories": ["/home/alex/code/example"],
      "preferences": {"source": "/home/alex/.claude/settings.json"}
    },
    "codex": {
      "repositories": ["/home/alex/code/example"],
      "preferences": {"source": "/home/alex/.codex/config.toml"}
    }
  }
}
```

| Client | Top-level keys accepted |
| --- | --- |
| Claude Code | `model` (model ID or alias), `effortLevel` (low, medium, high, xhigh, max), `showTurnDuration` (boolean) |
| Codex | `model` (model ID), `model_reasoning_effort` (none, minimal, low, medium, high, xhigh, max, ultra), `model_verbosity` (low, medium, high) |

Model IDs may contain letters, numbers, underscores, hyphens and periods, with
an optional `[1m]` suffix. Available effort levels depend on the chosen model
and client version. Cenci reads the file on the host and sends only these
validated values to the sandbox. Unknown settings appear as skipped key names.
See the [Claude settings reference](https://code.claude.com/docs/en/settings-reference)
and [Codex configuration reference](https://developers.openai.com/codex/config-reference).

Inherited values become defaults in the sandbox's personal configuration.
Existing sandbox-local settings take precedence. If you edit or remove an
inherited value inside the sandbox, cenci preserves that local override on
later opens. Project settings, profiles, and explicit `--model` flags or cenci
model shortcuts retain their native precedence. When preference inheritance is
enabled, bare `cenci open` lets the client resolve its model, including when
the selected source only contains display settings. Cenci's required sandbox
permission, hook and status integration remain in effect.

Updates and removals apply before starting the next agent process, including
when attaching to a running container. Removing the host's `preferences`
object cleans up unchanged imports on the next open. So does a repository
opt-out (`{"sandbox":{"hostProfile":false}}` in `.cenci/config.json`): it
removes unchanged imported values on the next open and keeps sandbox-local
overrides. The sandbox tracks field
ownership in `.cenci-preferences.json` beside its native settings. A malformed
source stops the launch before reconciliation. Correct the indicated file and
reopen. If a sandbox built before this feature reports a missing helper, stop
its container, rebuild the sandbox image and reopen it.

Concurrent cenci opens serialize preference changes. Cenci checks for a
concurrent client or editor save immediately before replacing the settings file.
Other programs can still save between that check and the replacement. Finish
manual edits to the sandbox settings before opening another session.

`cenci audit --agent claude` or `cenci audit --agent codex` reports the source
path and selected/skipped key names. When auditing a running container, imported
and locally overridden keys describe its last recorded activation. An absent or
unreadable record is reported as unavailable. The report omits preference values.

### Codex auth

When launching Codex (`--agent codex` / `cn xt`), auth is staged from the host:

- `~/.codex/auth.json` — the ChatGPT sign-in credentials created by `codex login` on the
  host. Injected read-only and seeded to `/home/dev/.codex/auth.json` (mode 600) only when
  the volume has none yet (rotating refresh tokens — see First-Run Setup; `--reseed-creds`
  forces a re-copy).
- `OPENAI_API_KEY` — forwarded per agent session (`exec`) when set in your host
  environment; never baked into the container's create-time environment.

At least one of these must be present. If neither is, `cenci open --agent codex` fails
hard with a clear message and does **not** create a container:

```
Error: --agent codex requires Codex auth. Run 'codex login' on the host
(creates ~/.codex/auth.json) or export OPENAI_API_KEY.
```

### OpenCode auth

When launching OpenCode (`--agent opencode`), auth is staged from the host:

- `~/.local/share/opencode/auth.json` — the subscription/OAuth sign-in credentials created
  by `opencode auth login` on the host. Injected read-only and seeded to
  `/home/dev/.local/share/opencode/auth.json` (mode 600) only when the volume has none yet
  (same seed-once staging as Codex — see First-Run Setup; `--reseed-creds` forces a
  re-copy).
- `ANTHROPIC_API_KEY` / `OPENAI_API_KEY` — forwarded into the container when set in your
  host environment (OpenCode reads these natively; like Codex's `OPENAI_API_KEY`, neither is
  baked into the container's create-time environment, only passed per-`exec`).

At least one of these must be present. If neither is, `cenci open --agent opencode` fails
hard with a clear message and does **not** create a container:

```
Error: --agent opencode requires OpenCode auth. Run 'opencode auth login' on the host
(creates ~/.local/share/opencode/auth.json) or export ANTHROPIC_API_KEY/OPENAI_API_KEY.
```

The launcher itself makes no assumption about the host OpenCode version — see
[cenci-watch's OpenCode adapter section](../watch/README.md#dispatching-workflows-cenci-run)
for the pinned minimum version (`cenci-installer doctor` enforces it) and its known
limitations.

If host credentials are not available, open a shell for manual setup:

```bash
cenci open --shell

# Inside the container:
gh auth login              # GitHub CLI auth
claude                     # Claude Code auth (first launch)
claude plugin install ...  # Install any plugins you need
```

For OAuth flows that require a browser callback, use host network mode. Note: this
weakens the container's isolation boundary (the container is the security boundary),
so only use it for the manual OAuth callback:

```bash
cenci open --host-network --shell
# Inside the container, run: claude
```

Everything persists in the home volume — only needs to happen once per instance.

## What's Included

| Tool | Version | Override / update |
|------|---------|-------------------|
| .NET SDK | 11.0.100 | `DOTNET_SDK_VERSION` |
| Node.js | 26.x | `NODE_MAJOR` |
| Go | 1.24.1 | `GO_VERSION` |
| Playwright | 1.62.1 | `PLAYWRIGHT_VERSION` |
| Codex CLI | verified latest in shared volume | `cenci sandbox update-agent --agent codex [--version X.Y.Z]` |
| Claude Code CLI | verified latest in shared volume | `cenci sandbox update-agent [--version X.Y.Z]` |
| OpenCode CLI | verified latest in shared volume | `cenci sandbox update-agent --agent opencode [--version X.Y.Z]` |
| CCometixLine (ccline) | 1.1.2 | `CCLINE_VERSION` |
| GitHub CLI | latest | — |
| git, ripgrep, jq, curl | latest | — |
| build-essential | latest | — |
| Python 3 | latest | — |
| uv | latest | `UV_VERSION` |
| Docker CLI + engine | latest | — (monolith and `dind`-enabled per-repo images only) |
| typescript-language-server (+ typescript) | 6.1.0 (6.0.3) | `TYPESCRIPT_LANGUAGE_SERVER_VERSION`, `TYPESCRIPT_VERSION` (monolith and `lspServers.typescript` repos) |
| pyright | 1.1.414 | `PYRIGHT_VERSION` (monolith and `lspServers.pyright` repos) |
| gopls | 0.24.0 | `GOPLS_VERSION` (monolith and `lspServers.gopls` Go repos) |
| csharp-ls | 0.29.0 | `CSHARP_LS_VERSION` (monolith and `lspServers.csharp-ls` .NET repos) |
| rust-analyzer | follows `RUST_VERSION` | — (`lspServers.rust-analyzer` Rust repos only) |

The baked `PLAYWRIGHT_VERSION` fixes a Chromium *build revision*, and a repo pinning a
different `@playwright/test` needs a different one. That drift is recoverable rather than
fatal: `PLAYWRIGHT_BROWSERS_PATH=/ms-playwright` is owned by `dev` (and re-owned to your
host user by the UID/GID remap), so a project-local `npx playwright install chromium` adds
the missing build itself instead of failing against a root-owned path (#1096). Note it
recovers *per session*: `/ms-playwright` lives in the container's writable layer, not a
volume, and workload containers run `--rm` — so a build fetched that way is gone when the
session ends and is re-downloaded on the next one. Keeping this pin current is what avoids
the download; the ownership only guarantees a drifted repo still works.

Override versions at build time. The monolith `Dockerfile` builds `FROM
cenci-sandbox-base:${BASE_VERSION}`, so build (or pull) the base image first and pass
the matching `BASE_VERSION` — `cenci sandbox build` does both steps for you
automatically, using a stable toolchain base and adding current startup scripts last
for supported recipes (see [Two-image model](#two-image-model-base--monolith)
below). For a manual build, `cenci sandbox build-base` always additionally tags
`cenci-sandbox-base:latest`, so a bare `--build-arg BASE_VERSION=latest` works once
any base has been built:

```bash
cenci sandbox build-base   # tags both the content-hash tag and cenci-sandbox-base:latest

docker build --build-arg BASE_VERSION=latest \
             --build-arg DOTNET_SDK_VERSION=10.0.200 \
             --build-arg GO_VERSION=1.25.0 \
             -t cenci-sandbox:latest sandbox/
```

A generated per-repo `.cenci/Dockerfile` (see [Per-repo images](#per-repo-images) below)
carries that same `ARG BASE_VERSION=latest` default, so a bare `docker build -f
.cenci/Dockerfile .cenci` also works once `cenci sandbox build-base` has run.

## Architecture

### Two-image model: base + monolith

The image is built in two layers:

- **`Dockerfile.base`** → `cenci-sandbox-base:<content-hash>`, plus an `cenci-sandbox-base:latest`
  alias tag. The hash is a 12-char digest of `Dockerfile.base` + `entrypoint.sh` + `lib/`
  (all its `COPY` inputs), so the base only rebuilds when those actually change — not on
  every plugin.json version bump. Stack-agnostic: Ubuntu 24.04, system packages, locale,
  `uv`, GitHub CLI, the non-root `dev` user, and the entrypoint. The base also
  includes `file`, `shellcheck`, `pstree` and `strace` with their runtime libraries.
  Running `strace` still depends on the container's existing tracing permissions. No language
  runtimes, and — since #831 — no Docker CLI or engine either: those moved to the
  config-selected `fragments/docker.dockerfile` so only images that actually run nested
  Docker carry them. `cenci sandbox build-base` builds this complete base explicitly;
  custom repo builds also build it when its content-hash tag is missing locally.
  Run `cenci sandbox prune` to clean up superseded hash tags left
  behind by earlier `Dockerfile.base` changes.
- **`Dockerfile`** → `cenci-sandbox:latest`, `FROM cenci-sandbox-base:${BASE_VERSION}`
  (default `latest`). Layers the runtime stacks on top: .NET SDK, Node.js, Playwright, and
  Go. This is the image `cenci open` actually runs; agent CLIs live in shared volumes.

**Reusing dependency installations.** The launcher builds the monolith and supported
generated repo images in two steps. First, it builds their dependencies on the
`Dockerfile.base` **`toolchain` target**, tagged
`cenci-sandbox-base:toolchain-<12-char Dockerfile.base hash>`. This target contains the
system packages and image configuration but no cenci startup scripts. Second, a small
overlay copies the current `entrypoint.sh` and `lib/` into the finished image and stamps
the full `cenci.base-version` hash. Updating a startup script therefore refreshes the
image without reinstalling .NET, Node, Playwright, Go, Docker, or Azure. The shared
agent updater's monolith benefits from the same caching.

The first build after adopting this layout populates a new dependency cache. Changes
to the toolchain recipe or dependency instructions still invalidate the affected layers;
an empty or pruned builder cache still requires installations. `cenci sandbox prune`
keeps the current toolchain base tag. Direct `docker build` commands continue to use
the complete base and its original caching behavior.

For compatibility, the optimized repo path requires a recognized single-stage
Dockerfile whose instructions are all inside the generated managed block. Custom
instructions outside that block, explicit startup-script references, complex syntax,
and older installed sandbox assets retain the complete-base build path. Existing
supported Dockerfiles need no edits: their original path, build context, and ignore
files are used unchanged. The final overlay preserves their image configuration.

Run the real build-cache regression from `watch/` with a working container runtime:

```bash
CENCI_TEST_BUILD_CACHE_RUNTIME=docker go test ./internal/sandbox/launcher -run '^TestBuildCacheContainer$' -v
```

It builds small isolated test images, verifies dependency reuse after script changes
and invalidation after a toolchain change, and removes its temporary image tags.

`sandbox/fragments/*.dockerfile` holds the same composable blocks (`dotnet`, `node`,
`playwright`, `go`, `python`, `rust`, `docker`, `azure`, and the `lsp-*` language
servers) used for per-project image composition. Each monolith-backed fragment and its corresponding block in `Dockerfile`
are kept byte-identical by hand; when you change one, change the other the same way.

### Per-repo images

A repo can opt into its own thin image instead of the shared monolith by adding
`.cenci/Dockerfile` (and any files it needs, e.g. a fragment copy) under
`.cenci/` at the repo root. When present, the launcher builds
`cenci-sandbox-<repo-slug>:latest` `FROM cenci-sandbox-base:${BASE_VERSION}` — the
same toolchain base as the monolith for supported managed recipes, or the complete
base for custom recipes — using
`.cenci/` as the build context, and runs that instead of `cenci-sandbox:latest`. The
built image records the base it was built against in a `cenci.base-version` label, so
if the base later drifts, `cenci open` / `cenci sandbox build` detect the mismatch and
self-heal by rebuilding automatically. Repos without `.cenci/Dockerfile` keep using
the shared monolith image, just with single-repo mounting (see [Per-repo
containers](#per-repo-containers)). Rebuild a repo's own image the same way as the
monolith: `cenci sandbox build` (run from inside that repo). Per-repo images have no
automatic expiry, so they accumulate on the host
as repos come and go — run `cenci sandbox prune --images` to prompt ([y/N], default
deny) for removal of every `cenci-sandbox-<slug>:latest` image found; each repo's
image is removed individually (best-effort), so one repo's sandbox holding its image
open never blocks cleanup of another repo's image. `prune` has no repo/cwd scope of
its own, so it always lists every candidate on the host rather than trying to detect
which repos still exist on disk.

`/cenci:configure` generates and maintains `.cenci/Dockerfile` automatically
from the repo's detected stack (question 9) — you normally don't hand-write this file.
The generated `ARG BASE_VERSION` always defaults to `latest` — never a
plugin-version-derived pin — since `cenci-sandbox-base` is never tagged with a semver;
`cenci sandbox build` always overrides it at build time with the content-hash tag
described above.
Every generated image includes the Node fragment so the isolated updater can install either
npm-distributed agent; it adds the remaining fragments required by the detected stack.
The fragments are wrapped in
`# cenci:managed-begin` / `# cenci:managed-end` markers so re-running configure
regenerates just that block and preserves anything the team appends around it. Within that
block, each individual fragment is further wrapped in `# cenci:fragment-begin <name>` /
`# cenci:fragment-end <name>` markers (`<name>` is the fragment file's basename without
`.dockerfile`), so tooling can identify exactly which installed fragment a given region of
the block came from. Blocks generated before this markers change have none — those are
identified instead by matching each installed fragment's `# ── <title> ──…` banner line
against the block (see "Stale managed block" below).

**Sync obligation**: `sandbox/fragments/*.dockerfile` is the source of truth for the
per-stack blocks configure assembles into `.cenci/Dockerfile`; the cenci
`configure` skill's stack-to-fragment mapping table mirrors this directory. If a fragment
is added, removed, or renamed here, that table needs a matching manual update — low risk
in practice, since both live in this same monorepo and are maintained together, but
currently unenforced by tooling.

**Trust / security note**: a committed `.cenci/Dockerfile` is reviewed code, like
any other file in the PR that adds or changes it. It only runs `docker build` steps
assembled from `sandbox/fragments/*.dockerfile` by configure's templates — no
arbitrary runtime hooks execute during generation or during the build it produces.

**Stale managed block:** a repo whose committed `.cenci/Dockerfile` still contains an
older `cenci:managed-begin`/`cenci:managed-end` block from before agent CLIs moved to
shared volumes keeps baking a stale, root-owned `codex` (or `claude`) binary into
`/usr/local/bin` on every image build. `cenci open` launches are unaffected — the
launcher always execs the shared volume's absolute path — but an interactive shell in
that repo's container may still see the frozen, image-baked version if it shadows the
shared one on `PATH`. Rerun `/cenci:configure` to regenerate the managed block and drop
the stale binary.

**Fragment drift warning:** because a per-repo `.cenci/Dockerfile` is generated once by
`/cenci:configure` and never recomposed by `cenci sandbox build`, a fragment fix landing in
this plugin (`fragments/*.dockerfile`) does not reach an already-committed repo Dockerfile
on its own. `cenci open` and `cenci sandbox build` detect that silently-stale case: if the
repo's committed managed block still selects a fragment whose installed content has since
changed, they print a non-fatal stderr warning naming the drifted fragment and
`/cenci:configure` as the remedy. The warning never blocks a launch or a build, and a
rebuild alone does not clear it — the repair order is always re-run `/cenci:configure`
first to regenerate `.cenci/Dockerfile`, then `cenci sandbox build` to rebuild the image
from the regenerated file.

Project-specific `NODE_MAJOR` and `DOTNET_SDK_VERSION` defaults are ignored by
this comparison, so a repo can pin its required runtime without a false warning.
Changes to installation commands, unrelated arguments, and missing version
declarations still produce drift warnings.

### Permission model

Claude Code runs with `--dangerously-skip-permissions` inside the container: no permission prompts, no tool allowlists. Isolation comes from the container itself, not from Claude Code's permission system. This is the supported use of the flag (it refuses to run as root; the container user is `dev`, UID 1000). Human-in-the-loop control moves up a layer — to workflow gates (plan approval, `AskUserQuestion`) rather than per-command approval.

Codex (`--agent codex`) runs with the direct analog, `--dangerously-bypass-approvals-and-sandbox`: it skips all confirmation prompts and runs commands without Codex's own sandbox, since the flag is intended for externally-sandboxed environments. It is container-safe by the same reasoning as Claude's flag — the container is the security boundary, and we run as `dev`, UID 1000. Unlike Claude's bypass mode there is no persisted "accept" dialog to seed, so the entrypoint does no Codex settings-seeding. The launcher also passes `--dangerously-bypass-hook-trust`: Codex pins hook trust in the user config layer and offers no non-interactive way to seed it, so without the flag the provisioned cenci-watch hooks would sit "pending review" forever and sandbox sessions would never report to the watch daemon. Container-safe for the same reason — the only hooks in the volume are the ones the sandbox itself provisions.

Bypass mode is **fully unattended**. The entrypoint seeds `/home/dev/.claude/settings.json` with `skipDangerousModePermissionPrompt: true` and `permissions.defaultMode: bypassPermissions` (and the image sets `IS_SANDBOX=1`), so even a brand-new `--name` instance on a fresh home volume reaches the prompt with no "Yes, I accept" bypass dialog, and headless `claude -p` runs report `bypassPermissions` instead of silently downgrading to `default`. The settings are deep-merged into any existing file, so unrelated keys survive.

**Security invariant — container-only.** The `skipDangerousModePermissionPrompt` / `defaultMode: bypassPermissions` pair lives *only* in the container home volume (`/home/dev/.claude/settings.json`). It must **never** be added to the host `~/.claude/settings.json`, and the launcher never mounts the host `~/.claude` config dir (staging `.credentials.json` read-only is the single exception). The container boundary is the only thing that makes bypass mode safe — if a dialog ever shows where it shouldn't, the fix is always container-side, never host-side.

Claude Code mods, which are plugin code running inside the Claude client, run inside the container as the `dev` user (remapped to your host UID/GID), and the container remains the boundary: a process a mod starts is outside Claude Code's own Bash sandbox but not outside the container, and its reach is set by the mounts, forwarded credentials and opt-in options below. Writes under `/workspace` still persist on the host. cenci's plugin guards are ordinary hooks that a mod can approve past, so they are workflow safeguards, not a defense against other installed mods. See [Claude Code mods and plugin guards](../SECURITY.md#claude-code-mods-and-plugin-guards) and the official [mods overview](https://code.claude.com/docs/en/plugins/mods/overview).

OpenCode (`--agent opencode`) has no per-flag "skip permissions" equivalent to bypass with — the CLI has no `--dangerously-*` flag of its own. Instead the entrypoint seeds `/home/dev/.config/opencode/opencode.json` with a `permission: {"*": "allow"}` block, plus `autoupdate: false` (workload mounts are read-only, so native update checks would only fail). Both are seeded **only when the corresponding key is absent** — a user who already set a `permission` block (possibly stricter than the container-boundary default) or explicitly opted back into `autoupdate` keeps their own choice; any other existing key in the file is left untouched.

**Security invariant — container-only.** Exactly like Claude's bypass settings above, the seeded `permission: {"*": "allow"}` block lives *only* in the container home volume (`/home/dev/.config/opencode/opencode.json`). It must **never** be added to a host `~/.config/opencode/opencode.json`, and the launcher never mounts a host OpenCode config dir. The container boundary is what makes the allow-all permission block safe. The host installer never writes host OpenCode config (setup is paused, and a contract test fails if `install.sh` references the seeding helper). Hosts that ran an older installer may still carry the block, and cenci cannot prove it added those keys, so `cenci doctor` and `cenci uninstall` only flag a legacy global allow-all `permission` and print a manual `jq 'del(.permission, .autoupdate)'` command; they never change the file.

### Isolation

- Container has its **own home directory** (`/home/dev`) backed by a named Docker volume
- Only the current repo's root (not the whole `~/Repos`) is mounted at `/workspace`, unless
  `--add-dir` is passed (extra host directories, read-write at `/repos/<slug>`) — see
  [Per-repo containers](#per-repo-containers)
- Outbound network only (no inbound ports published)

### Resource limits

Every newly created workload container (the long-lived `claude-cenci-…` / `codex-cenci-…` container, with or without nested Docker) is created with a memory and a pids limit, so a runaway build or fork bomb in one sandbox cannot take the host down. The short-lived updater, build and home-volume-read containers are not limited.

| Limit | Default | Flags |
|-------|---------|-------|
| Memory | 50% of the container engine host's total RAM, rounded down to whole MiB | `--memory <N>m --memory-swap <N>m` |
| Pids | 4096 | `--pids-limit 4096` |

"Total RAM" is what `docker info` (`.MemTotal`) or `podman info` (`.Host.MemTotal`) reports, so under Docker Desktop or `podman machine` it is the VM's memory, not the Mac's. `--memory-swap` equals `--memory`, so the container gets **no swap**. Everything inside the container counts against the one limit, including containers started by [nested Docker](#nested-docker-sysbox).

Override or disable either limit per repo in `.cenci/config.json` (repo scope is the only place to override; outside a repo the defaults apply):

```json
{ "sandbox": { "memoryLimit": "16g", "pidsLimit": 2048 } }
```

| Key | Values | Effect |
|-----|--------|--------|
| `sandbox.memoryLimit` | a size matching `^[1-9][0-9]*[mg]$` (binary units: `m` = MiB, `g` = GiB), or `"none"` | A size is used verbatim for `--memory` and `--memory-swap` and skips the host-memory query; `"none"` omits both flags. |
| `sandbox.pidsLimit` | an integer >= 1, or `0` | The value is used for `--pids-limit`; `0` omits the flag. On podman, an omitted flag falls back to the engine's `containers.conf` `pids_limit` (normally 2048), so `0` is not "unlimited" there. |

Both keys are independent. They are read on every `cenci open`, create or attach, and fail closed like the other `sandbox.*` keys: a malformed value (wrong JSON type including `null`, `"16G"`, `"16gb"`, a negative or fractional pids limit, a size too large for int64 bytes) is a plain error naming the key, never a silent default. If the default memory limit cannot be derived because the runtime's total memory cannot be read, the launch fails before creating anything with `CENCI-SANDBOX-LIMITS-001`; if the runtime rejects the create because of a limit (for example an undelegated memory or pids cgroup controller), the launch fails with `CENCI-SANDBOX-LIMITS-002` and the runtime's own stderr is still shown. Both errors name the opt-outs, `"memoryLimit": "none"` and `"pidsLimit": 0`. Note that Docker may instead silently discard a limit it cannot enforce rather than reject it; `cenci diagnose` then shows the container as unlimited.

Limits are fixed when a container is created and running containers are never recreated automatically. If you change a key, or attach to a container created before limits existed (unlimited), `cenci open` prints one warning, naming which of the memory and pids limits differs (with the container's value and the configured one), when the running container's limit differs from the resolved config; run `cenci sandbox stop <name>` and relaunch to apply it. The check is best-effort: if the runtime cannot be inspected in time, no warning is printed and the attach continues. A configured `pidsLimit` of `0` is never reported as pids drift.

`cenci diagnose` prints the container's `Memory limit:`, `Memory swap:` (the memory+swap total, equal to the memory limit when the container has no swap), `Pids limit:` and `OOM kills (cgroup):` (the `oom_kill` counter of the container's `memory.events`). A count above 0 is reported as `CENCI-SANDBOX-LIMITS-003`; a count that cannot be read shows as `unknown` with a warning, never `0`.

### What persists (home volume)

| Path | Contents |
|------|----------|
| `/home/dev/.claude/` | Claude Code config, plugins, session data |
| `/home/dev/.codex/` | Codex config, auth, session data |
| `/home/dev/.local/share/opencode/` | OpenCode auth |
| `/home/dev/.config/opencode/` | OpenCode config (`opencode.json`), plugins |
| `/home/dev/.npm/` | npm package cache |
| `/home/dev/.nuget/` | NuGet package cache |
| `/home/dev/.dotnet/` | .NET user-level config |
| `/home/dev/go/` | Go modules and build cache |
| `/home/dev/.config/gh/` | GitHub CLI auth token |
| `/home/dev/.bash_history` | Shell history |

### What's bind-mounted read-only

| Host path | Container path | Purpose |
|-----------|---------------|---------|
| `~/.config/git/config` or `~/.gitconfig` | `/home/dev/.gitconfig` | Git identity |
| `~/.claude/.credentials.json` | `/tmp/host-claude-creds/` (staging) | Claude OAuth tokens (copied to home on start) |
| `~/.codex/auth.json` (Codex only) | `/tmp/host-codex-creds/` (staging) | Codex OAuth tokens (copied to home on start) |
| `~/.local/share/opencode/auth.json` (OpenCode only) | `/tmp/host-opencode-creds/` (staging) | OpenCode OAuth tokens (copied to home on start) |
| `~/.config/gh/hosts.yml` | `/tmp/host-gh-config/` (staging) | GitHub CLI tokens (copied to home on start, only when the file carries an `oauth_token` — see [GitHub CLI auth](#github-cli-auth)) |
| `~/.azure/{azureProfile,msal_token_cache,service_principal_entries}.json` (granted repos only) | `/tmp/host-azure-creds/` (staging) | Azure CLI login (copied to home on start — see [Azure CLI](#azure-cli)) |

### MCP servers

MCP servers are picked up from project-scoped `.mcp.json` files inside the workspace (e.g. `./.mcp.json` under the project you're working on). The launcher forwards `CONTEXT7_API_KEY` from the host when set, once per agent session (`exec`) at each `cenci open` and never at container creation, so `.mcp.json` entries referencing `${CONTEXT7_API_KEY}` resolve correctly inside the agent session. A container created before this change keeps a stale create-time copy of the key until you run `cenci sandbox stop <name>` and relaunch.

### Language servers

`.lsp.json` (written by `/cenci:configure` from `lspServers`), and Claude Code's own
`*-lsp` plugins, only name the command to start. The binary has to be in the image. Each
LSP catalog entry has its own fragment, `fragments/lsp-<server>.dockerfile` (`typescript`,
`pyright`, `gopls`, `rust-analyzer`, `csharp-ls`), which installs a pinned build under
`/usr/local`. It cannot go under `/home/dev`, because the home volume replaces that
directory at runtime. `/cenci:configure` adds a server's fragment to `.cenci/Dockerfile`
when `lspServers.<server>` is `true` and the runtime the server needs is in the image.
Node is always in the image; gopls needs Go, rust-analyzer needs Rust, csharp-ls needs
.NET. The monolith carries `typescript`, `pyright`, `gopls` and `csharp-ls`. If a server
reports that its program "wasn't found", re-run `/cenci:configure`, merge its PR, and
run `cenci sandbox build`.

### Azure CLI

Repos that work with Azure can bake `az` into their per-repo image by setting
`sandbox.azure: true` in `.cenci/config.json` (`/cenci:configure` question 9c), which
selects `fragments/azure.dockerfile`. Without it an agent has no way to check a
command's real syntax — `az <group> <cmd> --help` is what turns a guessed command into
a verified one.

`sandbox.azure` is a **tool request only**: it installs `az` and never stages a login by
itself. Staging the host's Azure login needs a host grant and an image that provides the
CLI (see below).

Azure staging is unrelated to the incident worker's identity tracked in #1210. The worker
(`cenci incident run`) authenticates only from the `auth` section of its own config,
on the worker host, and incident agent containers get no Azure credentials. See
[watch/docs/incident-worker.md](../watch/docs/incident-worker.md). The
staging below is for an interactive agent session's own `az` use.

Two things to know:

- **There is no monolith fallback.** Unlike dind, the shared `cenci-sandbox:latest`
  image carries no `az`, so `sandbox.azure` only takes effect together with a per-repo
  `.cenci/Dockerfile` (question 9). Setting it alone leaves the image without a CLI to
  use it, and the shared image is never granted a login.
- **Login is staged, not shared.** The launcher stages the host's
  `~/.azure/azureProfile.json`, `msal_token_cache.json` and
  `service_principal_entries.json` only when all three hold: the repository sets
  `sandbox.azure`, the host config grants it, and the selected image is `supported`. It
  bind-mounts them read-only under `/tmp/host-azure-creds`, and `entrypoint.sh` seeds
  them into `/home/dev/.azure` (mode 600, directory 700). Nothing else from `~/.azure`
  — telemetry, command caches, logs — crosses the boundary, and no credential is ever
  baked into an image layer.

The set is seeded **atomically and only once**: if the volume already holds any Azure
credential, none are copied. MSAL refresh tokens rotate, so a container that has
refreshed its own tokens must never be overwritten by the diverged host copy — and a
per-file copy could pair the host's profile with the container's token cache, producing
a login that fails in a confusing way. With no host login, `az login` inside the
container works normally and persists in the home volume.

#### Grant the host login

The grant is a host config key, not a CLI verb, and a repository's own config can never
grant itself. Add the repository root (a canonical absolute path) to the host config's
`sandboxAzure.repositories`:

```json
{ "sandboxAzure": { "repositories": ["/home/me/src/widgets"] } }
```

`sandboxAzure.deniedRepositories` takes the same list and **wins over a grant**: a
denied repository stages nothing and `cenci open` prints no note for it, so a repository
that only wants the `az` tool can silence the not-staged line. A relative or
non-canonical entry, a non-array value or an unknown `sandboxAzure` key is a hard error
for `cenci open` and `cenci audit`.

The image must also be `supported`. The per-repo image is stamped with the
`cenci.tool.azure-cli` label (`present`, `absent` or `unverified`). It is `supported` only
when the label is `present` and the image was built against the current sandbox base; the
shared image, an `absent` label, an `unverified` or unreadable one and a stale base each
give their own reason (`capability-unsupported`, `capability-unverifiable`,
`capability-stale`). After upgrading, run `cenci sandbox build` once so the image carries
the label. When nothing is staged
and `sandbox.azure` is set, `cenci open` prints one line with the reason and remedy
before attach, and `cenci audit --json` reports the same decision as `azureCredentials`
(see the watch README's
[audit section](../watch/README.md#effective-security-posture-cenci-audit)).

#### Withdraw the grant

Removing a repository from `sandboxAzure.repositories`, or adding it to
`sandboxAzure.deniedRepositories`, stops the next staging. Three things follow:

- **A running container is not reused.** The container carries a
  `cenci-sand.azure-staging=staged|none` label from create time, and `cenci open`
  refuses to reuse one whose label differs from the current decision, naming
  `cenci sandbox stop <container>`.
- **Copies already in the home volume are kept.** Cenci deletes nothing on withdrawal.
  The entrypoint records `~/.azure/.cenci-host-seeded` (mode 600) after it seeds the host
  login. While that marker exists and the launch does not stage Azure credentials,
  `cenci open` prints one warning before attach (one extra short-lived container run per
  such launch, including repositories that never requested Azure):

  ```
  Warning: host Azure copies seeded under a host grant were kept in the home volume; the grant may have been for another repository with the same directory name, because both use this volume. To remove them, run `az logout` inside the sandbox, then remove ~/.azure/.cenci-host-seeded; or run `cenci sandbox prune --volumes`. To use a separate volume instead, run `cenci open --name <name>`.
  ```

  If the marker cannot be read, a different warning says so and the launch still attaches.
  A launch that stages the login never prints it.
- **Recovery.** Use one of these routes:
  - Run `az logout` inside the sandbox and then remove `~/.azure/.cenci-host-seeded` by
    hand. This can leave tokens behind: an image without the Azure CLI (for example one
    built without `sandbox.azure`) has no `az`, and `az logout` may not remove every
    account or service principal. (What `az logout` removes is azure-cli behaviour, not
    verified in this repository.)
  - Without the CLI, delete `azureProfile.json`, `msal_token_cache.json` and
    `service_principal_entries.json` from `~/.azure` inside the sandbox and leave the
    marker alone. The entrypoint drops it at the next container start that stages nothing,
    once none of the three files remains.
  - Remove the home volume with `cenci sandbox prune --volumes`.

  Removing only the marker removes no credentials and silences the warning. Removing the
  copies also removes them for the other repository sharing the volume (see
  [Per-repo containers](#per-repo-containers)). A later launch of a still-granted
  repository seeds the volume again, so a distinct `--name` is the lasting separation.

The marker is writable from inside the container, so treat the warning as informational:
code in the sandbox could delete it, though it could equally delete the credentials.

`cenci open --reseed-creds` forces a re-copy for recovery. It only acts while the
repository is granted and the image is `supported`: the whole set is replaced, the marker
is rewritten, and any Azure auth file in the container that the host did not stage (for
example a container-only `service_principal_entries.json`) is removed, so the volume
holds exactly the host's set. This happens only after every copy succeeded, and never on
withdrawal or an ordinary launch.

#### Migrate from `sandbox.azure` alone

Before the grant existed, `sandbox.azure: true` also staged the host login. After
upgrading, such a repository keeps the `az` tool but loses credential staging, and
`cenci open` prints a one-line remedy. To restore it: add the repository root to
`sandboxAzure.repositories` in the host config, run `cenci sandbox build`, then relaunch
(`cenci sandbox stop <container>` first if the container is running). Copies already
seeded into home volumes are kept. Volumes seeded before this release carry no marker,
so withdrawing after upgrading gives no kept-copies warning for them, not to a same-named
repository sharing the volume either; remove those copies with `az logout` inside the
sandbox or `cenci sandbox prune --volumes`.

### Nested Docker (sysbox)

Repos that need Docker inside the sandbox — Testcontainers, `docker build`/`docker run`
in tests, or any Docker SDK client — can enable **dind mode**: an inner `dockerd` runs
*inside* the sandbox container, isolated by the [sysbox](https://github.com/nestybox/sysbox)
OCI runtime (`sysbox-runc`). This replaces the retired `--docker` flag's
Docker-outside-of-Docker (DooD) socket mount, which gave the sandbox direct access to the
host's Docker daemon.

**How it works**: the launcher starts the outer sandbox container with
`--runtime=sysbox-runc` and `-e CENCI_SANDBOX_DIND=1`. Sysbox gives that container its own
kernel-level container/VM nesting capability, so `entrypoint.sh` starts a private `dockerd`
inside it, backed by a dedicated volume — never the host's Docker daemon or socket. This
isolation relies on sysbox's user-namespace separation between the inner and outer
daemons, and the inner `dockerd` is itself an additional daemon and attack surface versus a
sandbox with no Docker at all — enable dind only for repos that genuinely need
in-container Docker; `--no-dind` remains the escape hatch (below) when they don't.

**Host install** (one-time, per machine): dind mode requires a **Linux** host running
**Docker** as the outer runtime (not Podman — sysbox-runc is a Docker-only OCI runtime)
with `sysbox-runc` registered. `cenci doctor` reports whether it's registered.
- **Arch Linux**: AUR package `sysbox-ce`, e.g. `yay -S sysbox-ce`
- **Ubuntu**: download the nestybox `sysbox-ce` `.deb` from
  [github.com/nestybox/sysbox/releases](https://github.com/nestybox/sysbox/releases) and
  install it with `sudo apt install ./sysbox-ce_*.deb`
- Docs: [github.com/nestybox/sysbox](https://github.com/nestybox/sysbox)

**Enabling it**: set `"sandbox": { "dind": true }` in `.cenci/config.json` (written by
`/cenci:configure`'s dind question) to enable it by default for a repo, or override per
launch with `cenci open --dind` (force on) / `cenci open --no-dind` (force off — always
works as an escape hatch, even if the repo config has `dind: true`). Combining `--dind` and
`--no-dind` is a usage error.

**Image requirement**: the inner daemon needs the Docker CLI, `docker-ce` and
`containerd.io` *in the image*. These are not in `Dockerfile.base` — since #831 they live
in the config-selected `fragments/docker.dockerfile`, so images that never run nested
Docker do not carry the engine. Two cases:
- **No `.cenci/Dockerfile`** — the repo launches the shared `cenci-sandbox:latest`
  monolith, which includes the Docker block. Nothing to do.
- **A per-repo `.cenci/Dockerfile`** — it must include the docker fragment.
  `/cenci:configure` adds it whenever `sandbox.dind` is true. A repo whose Dockerfile was
  generated before #831 (or without the fragment) still boots and stays usable, but has no
  `dockerd`: `entrypoint.sh` writes `~/.cenci-dockerd-startup-error` naming the cause.
  Fix it by re-running `/cenci:configure` and then `cenci sandbox build`.

The fragment also bakes `dev`'s membership of the `docker` group into the image, and that
placement is load-bearing rather than incidental. sysbox-runc clones the container's
rootfs, so `/etc/group` edits made *inside* a running container are invisible to the Docker
daemon's `docker exec -u dev` user resolution — and `docker exec -u dev` is exactly how the
launcher attaches every agent session. An image built before this was baked in therefore
starts a healthy inner `dockerd` that the agent still cannot reach: every `docker` call
fails with `permission denied while trying to connect to the docker API at
unix:///var/run/docker.sock`, even though `docker` works when run as root in the same
container and `getent group docker` lists `dev`. The fix for a per-repo image is to
re-run `/cenci:configure` (to regenerate `.cenci/Dockerfile` with the fragment that bakes
the group membership) and then `cenci sandbox build` — not a runtime `usermod`, which
cannot escape the clone, and not a rebuild alone, since `cenci sandbox build` never
recomposes `.cenci/Dockerfile` from the installed fragments.

**Volume lifecycle**: each repo gets its own persistent Docker storage volume, named
`<agent>-cenci-dind-<slug>[-<name>]` and mounted at `/var/lib/docker` inside the container —
so image layers and containers built inside the sandbox survive across sessions for that
repo. `cenci sandbox prune --volumes` includes dind volumes in its stale-volume cleanup
alongside home and agent-CLI volumes.

**Limitations**:
- **Linux-only host**: sysbox is a Linux-only OCI runtime that must be installed on the
  machine running `dockerd`. On macOS `dockerd` lives inside Docker Desktop's LinuxKit VM,
  which cannot be modified, so `sysbox-runc` can never be registered there. Rather than
  refusing to launch (which left macOS unable to open a sandbox at all for a dind repo),
  the launcher **degrades**: it prints a warning naming `CENCI-SANDBOX-DIND-002` and starts
  the session without nested Docker, so everything that doesn't need Docker still works.
  `cenci audit` reports the dind source as `platform-unsupported` on such a host. Pass
  `--no-dind`, or set `"dind": false`, to silence the warning. Getting real nested Docker
  on a Mac means running Docker Engine inside a Linux VM you control (Lima, Multipass) with
  `sysbox-ce` installed there and `DOCKER_HOST` pointed at it — cenci does not manage that
  VM. On Linux, an unregistered `sysbox-runc` is a fixable setup gap and still hard-fails
  the launch with the install pointers above.
- **Docker-outer-only**: dind requires the host's resolved container runtime to be Docker; it is not supported when the outer runtime is Podman.
- **Repo-scope-only**: dind is only available when launching from inside a git repo (repo scope) — not in legacy/default scope.
- **Self-skips in CI**: installing sysbox on a CI runner is out of scope for cenci; CI environments simply don't have it registered, so dind-dependent tests should not assume it's available there.

### Plugin selection (sandbox.plugins)

By default every Claude or Codex sandbox provisions both pipeline plugins, `cenci` (the
flow workflow layer) and `cenci-watch`. A repo can narrow that in `.cenci/config.json`:

```json
{ "sandbox": { "plugins": ["cenci-watch"] } }
```

- **Allowed values**: `cenci` and `cenci-watch`, each at most once. The order is not
  significant.
- **Default**: both plugins, when the file, the `sandbox` key or the `plugins` key is absent,
  and always outside repo scope (legacy/default scope never reads the file).
- **Empty array** (`"plugins": []`): provision nothing. The entrypoint skips the install,
  the TTL refresh and the registration of the `cenci` marketplace, which makes `cenci
  sandbox update-plugins` a no-op for Claude and Codex. This is different from leaving the
  key out, which keeps both.
- **Unset compatibility**: the launcher passes the list to the container as
  `CENCI_SANDBOX_PLUGINS` at creation. A container created before this existed has no such
  variable, and an unset variable means the default pair, so it keeps provisioning both.
- **Malformed values fail closed**: unreadable or invalid JSON, a non-object top level, a
  `sandbox` or `plugins` of the wrong type, a non-string element, an unknown name (for
  example `cenci-sandbox`) or a duplicate aborts the launch with an error naming the file.
  Nothing falls back to the default.
- **When a change takes effect**: at container creation only, because a container's
  environment is fixed for its lifetime. Launching prints a one-line `Note:` whenever the
  list differs from the default. Attaching to a running container whose list differs from the
  resolved one prints `Warning: running container '<name>' has a different sandbox plugin
  list than the resolved config …; run 'cenci sandbox stop <name>' and relaunch to apply the
  new list.` and attaches anyway; it never recreates the container. A changed
  `sandbox.plugins` therefore applies only after `cenci sandbox stop <name>` and a relaunch;
  `cenci sandbox update-plugins` on a still-running container uses that container's
  create-time list, not the current config (only attaching warns about the difference).
- **Existing home volumes**: a narrowed list never removes installed plugin files, and a
  marketplace that is already registered is kept.
  - *Claude*: `migrate_settings` runs on every boot, so the `enabledPlugins` entry
    (`cenci@cenci` or `cenci-watch@cenci`) of an excluded plugin is deleted from the
    volume's user-scope `settings.json` (when `enabledPlugins` is an object or absent; a
    wrong-typed value such as a string or array has nothing to delete and is left as it is).
    The plugin stays installed on disk but is no longer enabled or refreshed. Other
    `enabledPlugins` keys and every other setting are untouched.
  - *Codex*: there is no equivalent disable step. An excluded plugin that is already
    installed stays installed and active, it just stops being refreshed. Only resetting the
    home volume (see [Reset an instance](#reset-an-instance)) removes it.
- **Scope**: the list governs Claude and Codex provisioning. OpenCode provisioning is a
  separate path and ignores it.

**Dispatch caveat.** Fleet dispatch (`cenci dispatch`) and the implement pipeline run
`cenci run implement` inside the session, which needs the `cenci` flow plugin there. A
dispatch-enrolled repo whose `sandbox.plugins` excludes `cenci` therefore dispatches
sessions that cannot run the pipeline. The launcher does not link the two settings, so keep
`cenci` in the list for any enrolled repo (see also
[Selective adoption](../docs/selective-adoption.md)). Excluding `cenci` also drops the
plugin's `check-sensitive-files.sh` secret-file guard from those sessions, one of the few
things standing between a `bypassPermissions` session and files like `.env`; replace it with
a project-scope `permissions.deny` block, see [Security: what you lose, and how to replace
it](../docs/selective-adoption.md#security-what-you-lose-and-how-to-replace-it).

### cenci-watch (optional)

The launcher automatically:
- Starts the host daemon when its events socket is missing (it normally starts
  lazily on the first host session, which used to leave containers created
  right after boot without any wiring) and warns if the socket never appears
- Bind-mounts the `cenci` binary (read-only)
- Bind-mounts the events socket directory (read-only) so hooks can reach the
  host daemon — mounting the directory rather than the socket file means the
  wiring survives a host daemon restart, since the container follows the host
  path to the daemon's fresh socket instead of pinning the inode that existed
  at container creation
- Passes `$TMUX_PANE` per exec session (never at container creation, where it
  would land in PID 1's environment and go stale once the creating pane
  closes — #356) for tmux window status updates, and `CENCI_TMUX_SOCKET`
  (the absolute host tmux socket path) alongside it, per exec session only,
  so `cenci sandbox reap-orphans` can tell which tmux server owns the pane

The same events socket also carries `cenci babysit` arm requests: a container
running `cenci babysit` forwards the request to the host daemon, which resolves
the target checkout and tmux session itself and spawns a detached host
`cenci babysit` supervisor — see `watch/README.md`'s Automerge section for the
host-side resolution and nack behavior.

A container's mounts are fixed for its whole lifetime. If the shared container
was created while the events socket directory was unavailable, later launches
warn that its sessions won't report to the host status bars; stop the container
(`docker stop <name>`) and relaunch to restore the wiring.

No manual install is needed inside the container. The launcher bootstraps an absent shared
CLI volume before creating the long-lived workload and passes the selected agent through the
internal `CENCI_SANDBOX_AGENT` contract. Updater diagnostics stream directly; failure stops
before credentials or a workload container are involved. Claude then
provisions `~/.claude/plugins` and Codex provisions `~/.codex` through the writable CLI.
Both paths register the `cenci` marketplace,
install the configured plugins (default both `cenci-watch` and `cenci`, see
[Plugin selection](#plugin-selection-sandboxplugins)) when missing, and refresh them on a
30-minute TTL. Rapid stop/start cycles therefore make zero network calls; `cenci sandbox
update-plugins` forces provisioning plus refresh of the container's configured plugins
through the selected agent's CLI (a no-op for an empty list; see
[Plugin selection](#plugin-selection-sandboxplugins)). Plugin network failures warn but never block container startup. Existing
Claude home volumes are migrated off the old `muxwatch`/`ccflow` plugins and the
renamed `claude-tools` marketplace at the same time.

Claude plugins are installed at `--scope user`, because user scope is the only scope that
applies to every project path, `/workspace` and every worktree under it included. A
`local`/`project` record (for example from an interactive `/plugin install` in
`/workspace`) applies to that one project path only; it is refreshed per scope alongside
the user record and never replaces it, and a volume holding only such a record still gets
the user-scope install. `managed` records are never touched.

Codex validates plugin hook files by hash. A new Codex session loads newly installed
plugins, but if an update changes `hooks.json`, open `/hooks` in Codex and trust the
pending cenci-watch hooks again. This trust decision is intentionally interactive and
is not bypassed by sandbox provisioning.

OpenCode has no marketplace CLI like `claude plugin marketplace add` / `codex plugin
marketplace add`, so provisioning uses the analogous mechanism instead: a plain `git clone`
of `matteobortolazzo/cenci` into `/home/dev/.cenci-src`, giving
`PLUGIN_ROOT=/home/dev/.cenci-src/flow` for `flow/opencode/install-skills.sh` (the primitive
that symlinks the portable skills into `~/.config/opencode/skills/`). The clone happens once;
`cenci sandbox update-plugins --agent opencode` (or the 30-minute TTL) instead `git pull`s the
existing clone and re-runs `install-skills.sh` to link anything newly portable. Every step
warns and never blocks container start if `git` is missing or the clone/pull fails offline.

### Container lifecycle

- Repository containers run detached so no agent window owns their lifetime
- Containers remain available for later launches until stopped or the container runtime restarts
- Containers are created with `--rm` and are removed automatically when stopped
- The home volume survives container removal
- Each `--name` instance gets its own container and volume

Stop a repository container explicitly when you no longer need it, for example:

```bash
docker stop claude-cenci-my-repo
```

## Maintenance

### Update SDK versions

Edit the `ARG` line for the stack you want to bump:

- `DOTNET_SDK_VERSION`, `NODE_MAJOR`, `GO_VERSION` live in `Dockerfile`
  (the monolith layers on top of the base). Stack fragments mirror their corresponding
  pins.
- `UV_VERSION` lives in `Dockerfile.base` — bump it and run `cenci sandbox build-base`
  first, then rebuild the monolith.
- Agent CLIs are not image dependencies and have no build args; update them separately as
  described below.

Then rebuild:

```bash
cenci sandbox build
```

**Per-repo images too:** a `Dockerfile.base` bump changes `BASE_VERSION` (its content
hash), which every repo's own `.cenci/Dockerfile` image also builds `FROM`. `cenci
sandbox build` only rebuilds the image for the repo you run it in, so you still need to
run it from inside each repo that has opted into `.cenci/Dockerfile` (see [Per-repo
images](#per-repo-images)) to trigger that repo's rebuild. You no longer have to
remember to do this proactively, though: the built-in `cenci.base-version` label lets
`cenci open` / `cenci sandbox build` detect that a repo's image was built against an
older base, print a notice, and rebuild it automatically on the next run.

### Update an agent CLI

By default, the sandbox manages its own Linux client. To follow a host client,
add a per-agent version policy to `.config/cenci/config.json` in your OS account's
home directory. Use absolute paths appropriate to your installation.

```json
{
  "sandboxHostProfiles": {
    "claude": {"version": {"mode": "follow-host", "executable": "/home/alice/.local/bin/claude"}},
    "codex": {"version": {"mode": "follow-host", "executable": "/usr/local/bin/codex"}}
  }
}
```

Version selection applies across repositories for each runtime's shared store.
An alternate `XDG_CONFIG_HOME` can select other preferences. The OS account's
config file controls host program execution. The configured path must resolve
to a trusted native executable or the standard Codex npm platform installation.
Personal script wrappers and executables inside repositories are unsupported.
Before probing, cenci checks writable sandbox mounts on available runtimes.
A failed runtime check uses the same recovery path as a failed version probe.

After a host upgrade or downgrade, `cenci open` checks the host version before
starting a new agent, including inside a reused container. A matching
installation starts immediately. Otherwise the credential-free updater
verifies and activates the matching Linux release or reuses a previously
verified matching release. Follow-host retains those releases for active
processes and later rollbacks. A subsequent managed update that installs a new
release can prune older releases. Explicit pins take precedence.

If the host probe or download fails, launch warns and uses the existing verified
release. An empty store fails with a recovery message. Check the configured
path, Linux package availability and registry access, then launch again.
`cenci audit` reports the policy and can read the version from a running
sandbox. `cenci diagnose` can also inspect an existing stopped sandbox's
store. Omit `version` or select `{"mode":"managed"}` to resume managed updates.

To update or pin the host-global agent volume explicitly:

```bash
cenci sandbox update-agent                                  # refresh Claude under its configured policy
cenci sandbox update-agent --agent codex                    # refresh Codex under its configured policy
cenci sandbox update-agent --agent codex --version 1.2.3    # exact rollback/rollout
cenci sandbox update-agent --agent opencode                 # OpenCode, official latest
```

`--version` accepts only an exact semantic version; ranges and tags are rejected. The command
uses the same isolated verification and atomic activation path as bootstrap. It is global:
new and existing sessions in every repository see the activated version through their shared
read-only mount. The normal `cenci update` installer also refreshes existing
unpinned stores through `cenci sandbox update-agent --all` using each agent's policy.

### Update sandbox plugins

Nothing to do normally: on each container start the entrypoint uses the selected
agent's native CLI to refresh the `cenci` marketplace and update the configured plugins
(default both `cenci` and `cenci-watch`, see
[Plugin selection](#plugin-selection-sandboxplugins)) in that agent's home volume
(TTL-gated to 30 minutes). For Claude, every install record of a plugin is checked
against the marketplace version on its own: each stale `user`, `project` or `local` record
gets one `claude plugin update <plugin> --scope <scope>` (a `local`/`project` update runs
from the record's `projectPath` and is skipped with a warning if that directory is gone),
so a stale `user` record is refreshed even when a `local` record is current. `managed`
records are never touched.
To force provisioning of anything missing and refresh immediately — e.g. right
after merging a plugin change — run the following (it acts on the container's configured
plugin list, so an empty list makes it a no-op for Claude and Codex):

```bash
cenci sandbox update-plugins                  # Claude home / Claude CLI
cenci sandbox update-plugins --agent codex    # Codex home / writable Codex CLI
cenci sandbox update-plugins --agent opencode # OpenCode home / cenci-src git clone
```

It updates the running container in place, or starts a one-shot container
against the home volume if none is running. Codex and OpenCode updates do
not require Claude Code on the host.

Close Codex in the sandbox before refreshing its plugins. A running session
uses versioned paths for trusted hooks. If the refresh detects Codex or cannot
verify that it is idle, it leaves those files in place and reports the affected
container. `cenci sandbox update-plugins --all` continues with other containers
and returns a failure for the skipped refresh. The host installer reports this
as a warning. Rerun the command after closing Codex, then review pending trust
in `/hooks` in the next Codex session.

### Clean up superseded images and containers

```bash
cenci sandbox prune
```

removes superseded base image tags, dangling images, and stopped sandbox containers —
it keeps the current base tag, `cenci-sandbox-base:latest`, and all per-repo images
untouched. To also list credential-bearing `*-cenci-home-*` volumes and non-credential
`cenci-agent-cli-*` volumes, clearly separated, and interactively confirm their removal:

```bash
cenci sandbox prune --volumes
```

Volume deletion defaults to **no** because home volumes hold copied credentials and
your full session history. Shared CLI volumes hold no credentials, but deleting one makes the
next launch bootstrap it again. `--volumes` only means something combined with `prune`; on
its own it errors instead of silently doing nothing.

### Reap orphaned agent processes

```bash
cenci sandbox reap-orphans
CENCI_SANDBOX_REAP_GRACE_SECS=0 cenci sandbox reap-orphans
```

retroactively kills container-side agent processes whose owning tmux pane no longer
exists on the host (SIGTERM, then SIGKILL after a grace period — 5 seconds by default,
override with `CENCI_SANDBOX_REAP_GRACE_SECS`, e.g. `=0` for fast/CI runs). It scans
every running `*-cenci-*` container across all installed runtimes (docker and podman).
Liveness is matched on the `(socket, pane)` pair, not on pane alone: for each distinct
`CENCI_TMUX_SOCKET` a container's processes reference, the reaper queries that socket's
own tmux server for its live pane set — so a pane id shared by two different tmux servers
never causes a false "still live" match, and an agent pane on a non-default tmux server is
never mistaken for orphaned just because the default server doesn't know about it. If a
referenced socket's tmux server is gone, every pane on that socket is treated as orphaned
and the output says so explicitly ("No tmux server detected"). A process carrying no
`CENCI_TMUX_SOCKET` (a container launched by a pre-#1007 launcher) or a malformed one
fails open — it is never signaled, and is counted into an aggregated per-container note
instead. Processes with a missing/empty `TMUX_PANE` (manual non-tmux launches) are never
signaled, and neither is PID 1 (the container's init, which carries a stale creation-time
`TMUX_PANE` on containers created by older launchers — killing it would destroy the whole
shared container, #356).
Prints one `reaped\t<container>\t<pid>\t<pane>`
line per reaped process plus a final count, and exits non-zero on a genuine runtime
error (e.g. exec failure) rather than swallowing it.

### Reset an instance

Delete the home volume to start fresh (caches, auth, config all cleared). Claude Code
instances use `claude-cenci-home-<repo-slug>`; Codex instances use
`codex-cenci-home-<repo-slug>`; OpenCode instances use `opencode-cenci-home-<repo-slug>`
(or `-<name>` outside a git repo — see
[Per-repo containers](#per-repo-containers)):

```bash
docker volume rm claude-cenci-home-cenci
# or for a --name instance:
docker volume rm claude-cenci-home-cenci-myproject
# outside a git repo (legacy scheme):
docker volume rm claude-cenci-home-default
# Codex instances:
docker volume rm codex-cenci-home-cenci
# OpenCode instances:
docker volume rm opencode-cenci-home-cenci
```

### List instances

```bash
docker volume ls --filter name=cenci-home
```

### Clean up everything

```bash
# Remove all sandbox volumes (Claude Code, Codex, and OpenCode instances)
docker volume ls --filter name=cenci-home -q | xargs docker volume rm

# Remove the image
docker rmi cenci-sandbox:latest
```

## Sharing the Image

### Via container registry

```bash
docker tag cenci-sandbox:latest ghcr.io/YOUR_ORG/cenci-sandbox:latest
docker push ghcr.io/YOUR_ORG/cenci-sandbox:latest
```

Recipients pull the image and only need the `cenci` binary.

### Via file export

```bash
# Export
docker save cenci-sandbox:latest | gzip > cenci-sandbox.tar.gz

# Import on another machine
docker load < cenci-sandbox.tar.gz
```

## Known limitations

**Legacy `~/Repos` mount and pre-existing files.** The container's `dev` user is baked
in at UID/GID 1000, but `entrypoint.sh` auto-remaps it to your host `HOST_UID`/`HOST_GID`
on every launch (the launcher passes them in), so files newly written into the per-repo
`/workspace` mount always come out owned by your host user—no manual `chown` needed.
Renumbering a live account requires no process running under it yet, so the container
briefly starts as `root` for this remap step before `entrypoint.sh` unconditionally drops
privileges to the host-remapped `dev` user.

The remaining caveat is the legacy whole-`~/Repos` mount used outside a git repo. The
remap does not retroactively `chown` that tree because rewriting ownership across the
entire directory is too large a blast radius to automate. If it contains stale,
mis-owned files from an older cenci version, run
`chown -R $(id -u):$(id -g) ~/Repos` on the host.

## Troubleshooting

**Permission errors on `/workspace` files**
`entrypoint.sh` auto-remaps the container's `dev` user to your host UID/GID on every
launch, so this should no longer happen for the per-repo mount. If you're on the legacy
whole-`~/Repos` mount (outside a git repo) and see stale mis-owned files from before this
fix, run `chown -R $(id -u):$(id -g) ~/Repos` on the host — see
[Known limitations](#known-limitations).

**`claude`, `codex`, or `opencode` not found inside the container**
The selected CLI is executed from `/opt/cenci-agent/current`. Check bootstrap diagnostics for
registry, signature, provenance, or network errors. To repair or refresh the shared global
volume, run `cenci sandbox update-agent --agent claude|codex|opencode`. If the volume is still
bootstrapping or a previous update left it broken, the entrypoint now fails the container
startup itself with a one-line diagnostic (rather than a raw `exec: no such file` error);
`cenci open` surfaces that diagnostic directly.

**Interactive shell runs an old/frozen `claude` or `codex`**
If `~/Repos/<repo>/.cenci/Dockerfile` still has an old managed block from before agent CLIs
moved to shared volumes, its image build bakes a stale, root-owned copy into
`/usr/local/bin`. See [Per-repo images](#per-repo-images) — rerun `/cenci:configure` to
regenerate the managed block and remove it.

**Container runtime**
The launcher auto-detects `podman` first, then falls back to `docker`.

**Claude Code says "request not found" during OAuth**
The OAuth callback can't reach the container. Either:
1. Ensure `~/.claude/.credentials.json` exists on the host (run `claude` on the host first to authenticate), or
2. Use `cenci open --host-network --shell` and run `claude` to complete the OAuth flow with host networking. This weakens the container's isolation boundary, so use it only for this manual OAuth callback.
