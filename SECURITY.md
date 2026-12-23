# Security

## Threat model

**The container is the security boundary.** [`cenci-sandbox`](./sandbox) runs Claude
Code with `--dangerously-skip-permissions` and Codex with
`--dangerously-bypass-approvals-and-sandbox` — both agents run fully unattended, with no
per-command approval prompts. That's only safe because isolation moves from the agent's
own permission system to the container: the agent can do anything *inside* the
container, but the container is what stands between it and your host. See
[`sandbox/AGENTS.md`](./sandbox/AGENTS.md) and
[`sandbox/README.md`](./sandbox/README.md#permission-model) for the full model.

![The current repository is mounted into a container where the coding agent has full permissions, while the host stays outside the default boundary](docs/assets/cenci-sandbox-boundary.svg)

### What the sandbox protects against

- Arbitrary file writes/deletes outside the mounted repo — by default only the current
  repo's root is mounted at `/workspace` (not your whole `~/Repos`; `--add-dir` below is
  the explicit opt-in to mount more), and the container has its own home directory
  backed by a named volume, not your host `~/`.
- Host process/credential access — the agent cannot see host processes, host
  environment variables (beyond what's explicitly forwarded), or host files outside the
  mount points documented in the [sandbox README](./sandbox/README.md#what-persists-home-volume).
- Inbound network exposure — by default the container runs in its own separate network
  namespace (bridge mode) and publishes no inbound ports, so nothing on your host or
  network can initiate a connection into the container. This is a "no published inbound
  ports" guarantee, not a claim of complete outbound-only isolation: outbound connections
  initiated from inside the container may still reach routable host, LAN, or internet
  services, depending on your container runtime and firewall configuration.

### What it does NOT protect against

- **Anything the mounted repo's build/test/tooling can do on your behalf inside the
  container** — e.g. a malicious `package.json` script or Makefile target run by the
  agent still executes with full container privileges. The container boundary limits
  *blast radius to the container*, not what happens within it.
- **Supply-chain risk in what you mount or install** — the sandbox doesn't vet
  dependencies, MCP servers, or plugins you add. `watch` release tarballs themselves
  carry a SLSA build provenance attestation you can verify — see
  [watch/README.md#verifying-release-provenance](./watch/README.md#verifying-release-provenance).
- **The opt-in weakenings below**, which deliberately widen the boundary.

### Opt-in weakenings

Off by default and must be explicitly requested: either per-launch, with a flag, or
persistently, in your own user config:

- **Personal skills and instructions**. A `sandboxHostProfiles` selection in
  your user config lets the specified agent read selected host content in the
  authorized repository's sandbox. Every file in a selected skill directory
  crosses that boundary, including scripts and reference material. Select only
  content you trust the agent to read and act on. The launcher uses read-only
  bind mounts and checks the running container against the selection before
  reuse. Review the configured and observed paths with `cenci audit`.
  [Configuration and recovery](./sandbox/README.md#personal-skills-and-instructions).
- **`--host-network`** — switches the container to host networking, needed for OAuth
  flows that require a browser callback to `localhost`. The container joins a *shared*
  host network namespace instead of its own isolated bridge namespace: it loses network
  namespace separation from the host for the life of that session, and any port the
  container binds to `localhost` is reachable exactly as if that process were running
  directly on your host — the increased blast radius is the same for the life of the
  session regardless of which process inside the container opens the port. Prefer the
  default (bridged) network and only reach for `--host-network` when a login flow fails
  without it. `cenci audit`/`cenci security explain` report this weakening automatically
  whenever a running scoped container was actually launched with host networking — even
  if the current invocation didn't pass `--host-network` — see
  [watch/README.md](./watch/README.md#effective-security-posture-cenci-audit). A louder, more visible
  warning when this flag is used is tracked in
  [#148](https://github.com/matteobortolazzo/cenci/issues/148) (not yet landed).
- **`sandboxEnv.forward`** — a list of extra host environment variable *names* in your
  user fleet config (`$XDG_CONFIG_HOME/cenci/config.json`, else
  `~/.config/cenci/config.json`) that `cenci open` forwards into every agent exec
  session, for secrets the built-in set does not cover (a second host's token, an MCP
  server's key, a registry credential). Each listed variable that is set on the host
  crosses the container boundary, so anything the agent runs can read and send it.
  The key is deliberately **user-scoped, never read from the repo's
  `.cenci/config.json`**: a repo-committed list arrives via a pull request, so a
  contributor could add a name such as `AWS_SECRET_ACCESS_KEY` and hand the
  maintainer's own credential to an agent running with `--dangerously-skip-permissions`.
  The repo must not be able to widen what crosses the boundary on its own. The key
  holds names only (an entry containing `=` is refused, and its value redacted from
  the error), values are read from the launcher's environment at exec time and never
  enter argv, names are never forwarded at container-create time, every configured
  name is classified secret whatever its suffix, and `cenci audit`/`cenci security explain`
  report each name that widens the default forward set as a boundary weakening — see
  [watch/README.md](./watch/README.md#forwarding-extra-host-env-vars-sandboxenvforward).
  List only variables you intend the agent to see.
- **`--add-dir <path>`** (repeatable) — bind-mounts an additional host directory
  **read-write** at `/repos/<slug>` and forwards it to the agent as
  `--add-dir=/repos/<slug>`. The directory sits outside the repo scope, so the agent
  (running unattended) can read, modify and delete everything in it, and a
  build/test/tooling hook in any file there runs with the same container privileges
  as in the repo. It is opt-in because a writable bind is exactly the access the
  default boundary withholds; the default mounts only the current repo. A writable
  `.git/` under an added directory (hooks, `core.fsmonitor`) runs code on the host
  the next time you use git there. cenci refuses, with a usage error and no
  override, these host locations, whose read-write exposure would defeat the rest
  of the model: `/`, `$HOME` and any parent of it, `~/.ssh`, `~/.gnupg`, any
  directory that holds (or sits inside one that holds) a credential file cenci
  stages read-only into the container (such as `~/.claude`), cenci's own control
  paths (`~/.config/cenci`, `~/.local/state/cenci`, the daemon socket directory and
  `~/.local/bin`), the system directories (`/etc`, `/boot`, `/usr`, `/bin`,
  `/sbin`, `/lib`, `/lib64`, `/proc`, `/sys`, `/dev`, `/run`, and on macOS
  `/private/etc`, `/Library`, `/System`; also `/root`, except that when `$HOME` is
  `/root` `/root` itself stays refused as a parent of `$HOME` while a project
  directory inside it is accepted, and when `$HOME` is strictly inside `/root`
  (such as `/root/me`) `/root`, `/root/.ssh`, `/root/.gnupg`,
  `/root/.config/systemd` and the rest of `/root`'s own credential and control
  directories stay refused while non-sensitive directories under `/root` are
  accepted), the root-run host state directories
  (`/var/spool`, `/var/lib`, `/var/db`, `/nix`, `/opt/homebrew`, `/snap`), the
  shared parent directories `/tmp`, `/private/tmp`, `/var/tmp`, `$TMPDIR`, `/var`,
  `/private/var` and `/opt` (refused as such or as a parent of a refused location,
  while a directory inside them such as `/tmp/app` or `/opt/app` is accepted), the
  runtime, tmux and agent socket directories (`$XDG_RUNTIME_DIR`, `~/.docker`,
  `~/.colima`, `~/.orbstack`, the host tmux server's `/tmp/tmux-<uid>` (or
  `tmux-<uid>` under `$TMUX_TMPDIR`), the directory of the `$TMUX` socket and of
  `$SSH_AUTH_SOCK` (refused together with their parents, not their children, so a
  socket directly in `$HOME` refuses `$HOME` and not the projects inside it; a
  relative `$SSH_AUTH_SOCK` or `$TMUX_TMPDIR` is resolved against the current
  directory), `/tmp/.X11-unix` and the host emacs server's `/tmp/emacs<uid>`; the
  agent is root with sudo, so a writable tmux socket would run code on the host),
  the directories whose contents run at
  login (`~/.config/systemd`, `~/.local/share/systemd`, `$XDG_CONFIG_HOME/systemd`,
  `$XDG_CONFIG_HOME/autostart`, `$XDG_DATA_HOME/systemd`, `~/.config/autostart`,
  `~/Library/LaunchAgents`, where cenci's autostart unit lives), the per-session
  socket directories under the temp roots (a direct child of `/tmp`,
  `/private/tmp`, `/var/tmp` or an absolute `$TMPDIR` named `ssh-*`, `tmux-*`,
  `emacs*`, `.ICE-unix`, `.XIM-unix`, `.font-unix` or `com.apple.launchd.*`,
  matched on the start of the name only and case-insensitively, so another
  session's `/tmp/ssh-XXXX` is refused and `/tmp/app` is accepted), every absolute
  `$PATH` entry of the launching process (relative and empty entries add no guard,
  and an entry only an interactive shell adds is not covered when `cenci` is launched
  from a minimal environment), the developer tool homes
  `~/go/bin`, `$GOBIN`, the `bin` of each absolute `$GOPATH` entry,
  `~/.cargo` / `$CARGO_HOME`, `~/.rustup` / `$RUSTUP_HOME`, `~/.nvm` / `$NVM_DIR`,
  `~/.pyenv` / `$PYENV_ROOT`, `~/.volta`, `~/.bun`, `~/.deno`, `~/.rbenv`,
  `~/.asdf`, `~/.local/share/mise`, `~/.sdkman` and `~/.npm-global`, the
  command-running config directories `~/.config/git`, `~/.config/fish`,
  `~/.config/tmux`, `~/.tmux`, `~/.oh-my-zsh`, `~/.config/nvim`, `~/.vim`,
  `~/.emacs.d`, `~/.config/emacs`, `~/.config/direnv`, `~/.config/environment.d`,
  `~/.config/containers`, `~/.aws`, `~/.kube` and the same eight children
  (`git`, `fish`, `tmux`, `nvim`, `emacs`, `direnv`, `environment.d`,
  `containers`) of an absolute `$XDG_CONFIG_HOME`, and a linked git worktree.
  Each `$PATH` entry, tool home and config directory is refused with everything
  inside it and as a parent too, so a project whose own `bin` is on `$PATH` (direnv,
  a nix dev shell, `node_modules/.bin`) is refused as a parent of that entry. Two
  more checks cover the gap between validating a path and the runtime binding it,
  where another running cenci sandbox's agent could swap a path component for a
  symlink to a refused location, and both fail closed: a directory strictly inside
  the `/workspace` or `/repos/<slug>` bind source of another running sandbox on the
  launch runtime is refused (exit 1, nothing created, the error names the target,
  the source and that sandbox and says it `mounts read-write`; a directory equal to
  such a source, or a parent of it, is accepted; `cenci open --dry-run` refuses
  identically; a listing or inspect failure refuses with `--add-dir cannot be
  checked against other running sandboxes`, skipping only a container that vanished
  in between; a running sandbox whose `/workspace` or `/repos/*` source no longer
  exists at the path the runtime reports, or cannot be examined on the host, refuses
  the launch, so stop that sandbox first), and after the stopped same-name container is removed and right before
  the create the `--add-dir` values are re-resolved and must equal the validated set,
  or the launch exits 1 with `changed between validation and container create` and
  creates nothing (a directory deleted in between is still a usage error, exit 2).
  Attaching to a running container with the same set, and `cenci audit --add-dir`,
  run neither check, and a launch without `--add-dir` makes no extra runtime call.
  The list is not exhaustive: it does not cover other command-running config
  elsewhere in `$HOME`, sockets outside the temp roots, relative `$PATH` entries,
  sandboxes on the other container runtime or on another daemon or connection of
  the same runtime (another `DOCKER_HOST`/`DOCKER_CONTEXT`, rootful against rootless
  podman, a `podman --connection`), or the residual window between the
  re-check and the runtime's own bind resolution (that check also cannot detect a
  running sandbox's source renamed and then recreated at the old name: the old path
  exists again), so only mount directories you
  would hand to the agent. `/run` is refused as a
  whole, including `/run/media` where removable drives automount, so copy such a
  repository elsewhere. The denylist runs on both the
  as-typed absolute path and the symlink-resolved path, on every spelling of a
  repeated directory, and also matches by file identity (a guard path whose
  identity cannot be read, meaning any error other than "does not exist" or "not
  a directory", counts as a match). Mounts are fixed for a container's lifetime: a
  running container created with a different `--add-dir` set is never recreated
  automatically, the launch fails with a `cenci sandbox stop` hint. Use
  `--name` to keep multi-repo work in its own container. `cenci audit` (planned and
  running) and `cenci security explain` (running containers) list every added
  directory as a boundary weakening — see
  [watch/README.md](./watch/README.md#effective-security-posture-cenci-audit).

### Nested Docker (`--dind`) preserves the boundary

`--dind` (or a repo's `sandbox.dind` config) — nested Docker for TestContainers,
`docker build`, and similar — is opt-in but, unlike the retired `--docker`
Docker-outside-of-Docker flag it replaces, does **not** weaken the container boundary. The
inner `dockerd` runs *inside* the sandbox container, isolated by the sysbox-runc OCI
runtime, backed by its own dedicated `*-cenci-dind-*` storage volume — it never talks to
the host's Docker daemon or socket. A container started with `docker` inside a dind
sandbox stays inside that sandbox; it does not run on the host. This guarantee relies on
sysbox's user-namespace isolation, not on a separately virtualized kernel: the inner
daemon still shares the same host kernel as the rest of the sandbox, so dind adds an
inner daemon and a shared-kernel attack surface compared to a sandbox with no Docker at
all — which is why dind stays opt-in; only enable it for repos that genuinely need
in-container Docker. See
[sandbox/README.md#nested-docker-sysbox](./sandbox/README.md#nested-docker-sysbox).

The dedicated `*-cenci-dind-*` storage volume backing a dind session holds the inner
Docker's own image/container layers, build caches, and any data those in-container images
or containers write — potentially sensitive application/build state, the same way the
credential-bearing home volume is. Remove it the same way credentials are removed above
once you no longer need it:

```bash
docker volume rm claude-cenci-dind-<repo-slug>
# or, for Codex sessions:
docker volume rm codex-cenci-dind-<repo-slug>
```

`cenci sandbox prune --volumes` and full `install.sh uninstall` both inventory and offer
to remove these volumes alongside the credential-bearing home volumes.

### Credentials

Host credentials (`~/.claude/.credentials.json`, `~/.codex/auth.json`,
`~/.config/gh/hosts.yml`) are bind-mounted read-only into a staging path and copied into
the container's **named home volume** on first start — not baked into any image layer.
That volume persists across container restarts (by design, so you don't re-auth every
session) but also means copied credentials live on disk in the volume until you remove
it.

Azure CLI credentials (`~/.azure`'s `azureProfile.json`, `msal_token_cache.json`,
`service_principal_entries.json`) are staged only with a host grant for that repository
(`sandboxAzure.repositories`, never settable from the repository's own config) and an
image whose Azure CLI capability is `supported`; `sandbox.azure` alone only installs `az`.
Withdrawing the grant deletes nothing: copies already in a home volume are kept, and
`cenci open` warns before attach while the `~/.azure/.cenci-host-seeded` marker exists.
Remove them with `az logout` inside the sandbox plus removing the marker, or with
`cenci sandbox prune --volumes`. `az logout` can leave tokens behind; sandbox/README.md
also gives a route that deletes the auth files. The home volume name comes from the repository's
directory name, so repositories with the same directory name share a home volume, and one
without a grant can read the Azure copies seeded for a granted one. Directory names that
differ only in case or in replaced characters share it too. Removing the copies, or using
a distinct `--name` that the other repository does not use and that gives an otherwise
unused volume name, ends that access; a later launch of the still-granted repository
seeds the shared volume again, so the distinct `--name` is the lasting separation.
Withdrawing the grant or deleting the copies does not revoke tokens that container code
may already have read: real exposure needs revocation on the host or in Entra ID, or
rotating the service-principal secret. See
[sandbox/README.md#azure-cli](./sandbox/README.md#azure-cli).

The native Claude Code and Codex CLIs need a readable credential inside the container, so
any process running as the sandbox user, repository code included, can read the login in
the home volume, the staged host files (`/tmp/host-claude-creds/.credentials.json`,
`/tmp/host-codex-creds/auth.json`, mounted for the container's whole lifetime) and any
token forwarded to the agent's environment. The read-only staging prevents container code
from modifying the host file but does not prevent it from reading it. A process that reads
the staged host file could redeem its refresh token, which may fork or revoke the host
login if the provider rotates tokens and detects reuse (unverified; see the report's
Unresolved items). Whether a copied
login becomes an independent token chain is unverified for both providers; see
[sandbox/docs/host-auth-lifecycle.md](./sandbox/docs/host-auth-lifecycle.md) for the
evidence, the remaining-access finding and the open questions.

To remove a volume and everything copied into it:

```bash
docker volume rm claude-cenci-home-<repo-slug>
# or, for Codex sessions:
docker volume rm codex-cenci-home-<repo-slug>
```

See [sandbox/README.md#reset-an-instance](./sandbox/README.md#reset-an-instance)
for the full naming scheme (per-repo slug, `--name` suffix, legacy `-default` volumes).
`cenci sandbox prune` removes superseded base tags, dangling images, and stopped sandbox
containers. Add `--volumes` to list credential-bearing home volumes separately from
the shared `cenci-agent-cli-claude` / `cenci-agent-cli-codex` executable volumes and
interactively confirm their removal. Volume deletion defaults to no because removing a
home destroys copied credentials and session history; shared CLI volumes contain no
credentials and are recreated by verified bootstrap on the next launch.

The shared `cenci-agent-cli-*` volumes are host-global, not per-repo or per-instance:
`cenci sandbox update-agent` (including a pinned or downgraded `--version`) mutates the
one volume every sandbox on the host mounts read-only, so an update or rollback in one
repo's context affects every other repository's sessions too. See [sandbox/README.md
under Update an agent
CLI](./sandbox/README.md#update-an-agent-cli) for the activation and retention model.

### Claude Code mods and plugin guards

This subsection applies to **Claude Code mods only**. It makes no claim about Codex or
OpenCode. A Claude Code mod is a plugin made of JavaScript or TypeScript event handlers
that run inside the Claude Code client with your OS permissions; mods are not sandboxed
([overview](https://code.claude.com/docs/en/plugins/mods/overview)). cenci's own guards are
ordinary plugin hooks, so how they relate to an installed mod depends on three layers:

1. **Ordinary plugin and settings `PreToolUse` hooks** — cenci's
   `flow/hooks/scripts/check-sensitive-files.sh` and
   `flow/hooks/scripts/guard-main-worktree.sh`. They constrain Claude's own tool calls
   (`Write`, `Edit`, Bash) as workflow safeguards. They do not constrain another installed
   mod: a mod can approve past them or answer the call before they run, as described below.
2. **Managed-settings hooks and the built-in `sec-default@builtin` guard policy** —
   administrator-controlled, and cenci deploys none of it. The guard loads under managed
   settings, or by default on a Team or Enterprise login (see below). Managed hooks run
   before any mod, and where the guard loads it stops a user's mod from approving calls
   that a deny rule or a `PreToolUse` hook refused. It constrains mods only while it is loaded and
   configured as described below. It does not constrain a mod's own file or process calls,
   and the official documentation does not describe it as stopping a mod from answering a
   call itself (see (b) below).
3. **The outer Docker/Podman container** — the isolation boundary for a Claude process
   launched inside it. It constrains everything that runs in that process, mods included,
   to what the container can reach. It does not constrain what is reachable inside the
   container.

**Ordering** ([events](https://code.claude.com/docs/en/plugins/mods/events#the-order-mods-run-in)):

- Managed-settings `PreToolUse` hooks run before any mod's `tool.call` hook.
- When a managed hook blocks a call, no mod `tool.call` hook runs for it.
- If a mod rewrites a call that then goes ahead, the managed hooks run again on the
  rewritten call. The official documentation does not describe a second, separate check by
  plugin hooks, and this page does not claim one.
- `PreToolUse` hooks from other settings files and from plugins, where cenci's guards
  live, run after the last mod.
- `tool.check` runs after `tool.call` and `PreToolUse` and can return `allow`, `ask` or
  `deny`.

**What a mod can do to the cenci guards:**

- (a) A mod's `tool.call` hook can approve a call that a non-managed `PreToolUse` hook
  blocked, when the built-in guard is not loaded or when managed
  `allowModsToOverrideDenyRules` is `true`.
- (b) A mod that answers a tool call itself, by returning a result or a denial without
  passing the call on, stops the tool and keeps the plugin and settings `PreToolUse` hooks
  from running at all.
- (c) A mod's own `$.fs` and `$.process` calls are not checked by tool permission rules or
  by `PreToolUse` hooks. A deny rule that holds for a Claude tool call does not constrain
  them: with `Read(.env)` denied, a mod can still read that file with `$.fs.read`, or start
  a program that does
  ([overview](https://code.claude.com/docs/en/plugins/mods/overview)).

**When `sec-default@builtin` loads**
([admin](https://code.claude.com/docs/en/plugins/mods/admin#know-what-happens-by-default)):

- It loads when the machine has managed settings, or when the session runs on `/login`
  credentials for a Team or Enterprise plan.
- API-key, Bedrock, Google Cloud Agent Platform and Microsoft Foundry sessions get it only
  on a machine with managed settings. A session using `CLAUDE_CODE_OAUTH_TOKEN` does not
  count as that login.
- If managed `prependPlugins` is set, it loads only when the list names the guard. A list
  that leaves it out, including `"prependPlugins": []`, removes the guard, and its
  precedence for deny rules and `PreToolUse` hooks is then absent.
- While it is loaded, a user's mod cannot approve a call that a deny rule refused or an
  `ask` rule prompts for, nor one that a `PreToolUse` hook blocked, unless managed
  `allowModsToOverrideDenyRules` is `true`. With that option set, deny rules no longer
  take precedence over a user's mod.
- cenci containers ship no managed settings. Inside `cn`, the guard is therefore present
  only when the login copied into the container is a Team or Enterprise plan; with an API
  key or any other credential it is absent, and the cenci guards are ordinary hooks a mod
  can approve past.
- The official documentation does not describe the guard as stopping a mod from answering
  a call itself, so this page does not assume it does. Treat the cenci plugin hooks as
  skippable by a mod even where the guard is loaded, as in (b) above.

**Container-run Claude.** `cn`, `cenci open`, and `cenci open --shell` running plain
`claude` inside the container are all container-run. A process that a mod starts is
outside Claude Code's built-in Bash sandbox, which is already disabled inside `cn` (see
[`sandbox/AGENTS.md`](./sandbox/AGENTS.md)), but it is inside cenci's container, running as
the `dev` user (remapped to your host UID/GID). What it can reach is defined by the
sections above and below, not by Claude Code's permission system: the `/workspace` mount
and the home volume
([sandbox README](./sandbox/README.md#what-persists-home-volume), including the
[read-only mounts](./sandbox/README.md#whats-bind-mounted-read-only)), the forwarded
credentials (the `/tmp/host-claude-creds` staging path, its copy in the home volume that
Claude uses, the `gh` hosts file, and environment-forwarded keys such as
`ANTHROPIC_API_KEY` and `OPENAI_API_KEY` when set, `CONTEXT7_API_KEY`, and any names in
`sandboxEnv.forward`; see
[Credentials](#credentials) and the
[sandbox README](./sandbox/README.md#what-persists-home-volume) for the full list), and the
network mode and opt-in options. The default bridge network still allows outbound
connections, so a mod can send any credential it can read off the machine. `--host-network`
widens what a mod-started process can reach on the network
([Opt-in weakenings](#opt-in-weakenings)); `--dind` adds an inner daemon and shared-kernel
attack surface but keeps the boundary
([Nested Docker preserves the boundary](#nested-docker---dind-preserves-the-boundary)).
Writes a mod makes under `/workspace` persist on the host and can run there later, outside
the container: `.git/hooks`, `.git/config` (for example `core.hooksPath`),
`.claude/settings.json`, `.mcp.json` and build scripts. `git diff` shows the tracked files
but not `.git/` contents, so after a session that ran an untrusted mod, inspect `.git/hooks`
and `.git/config` directly, or re-clone, before running git or Claude on the host. Writes
to the home volume persist across later `cn` sessions for that repo, so remove the volume
to reset it (see [Credentials](#credentials)).

**Host-run Claude.** When cenci's plugins are installed in Claude Code running directly
on the host, a mod runs with the host user's OS permissions and no cenci container applies.
The two guards are the same ordinary plugin hooks described above.

**Trusted-mod guidance:**

- Install mods only from authors and marketplaces you trust
  ([overview](https://code.claude.com/docs/en/plugins/mods/overview#decide-whether-to-trust-a-mod)).
- Treat mod code as code running with your permissions, and review a mod's declared
  hooks and calls before you install it.
- Prefer running mod-using sessions inside `cn`, so the container bounds what they can
  reach (writes under `/workspace` still land on the host).
- An administrator can stop user-installed mods from loading with the guard's
  `allowManagedModsOnly` option
  ([admin](https://code.claude.com/docs/en/plugins/mods/admin#stop-user-installed-mods-from-loading));
  it is set in managed settings and has no effect from a user, project or local settings file.
- cenci deploys no managed settings, no `disableAllHooks` and no mod allowlist.

For the full event and API surface see the official
[reference](https://code.claude.com/docs/en/plugins/mods/reference).

Observed as of November 2026 (documentation read, nothing tested), in a `cn` session
running Claude Code 2.1.319. That version
comes from the session's `AI_AGENT` environment marker, because the `claude` binary was
not on the shell's `PATH` and `claude --version` could not be run. The behavior described
here comes from the official pages, which say mods require Claude Code v2.1.287 or later and
document behavior as of v2.1.290. No mod was installed in that session to test whether the
guard is present, so its load conditions inside `cn` are read from those pages, not tested.
Re-verify after any Claude Code upgrade.

## Release artifact integrity

`cenci-watch` release checksums are signed keylessly via Sigstore/cosign (GitHub
Actions OIDC, published to the public Rekor transparency log) — see
[Verifying release artifacts](./watch/README.md#verifying-release-artifacts) for the
`cosign verify-blob` command and the follow-through `sha256sum -c` check.

## Reporting a vulnerability

Email **matteobortolazzo@pm.me** with details — this is the reliable channel today.
Please include:

- Which layer/plugin is affected (cenci, cenci-watch, cenci-sandbox)
- Steps to reproduce, and the impact you believe it has
- Whether the issue is exploitable from outside the container boundary described above,
  or only from within an already-fully-privileged agent session

GitHub's private vulnerability reporting will be enabled for this repository as part of
ongoing public-release hygiene work; once it is, that becomes the preferred channel and
this section will be updated accordingly. Until then, email is the dependable path — please
do not open a public issue for a suspected vulnerability.
