# Configuration defaults

> One table of every setup control: who reads it, its default, what happens to it,
> and how to undo a deprecated choice.

This page is the inventory that the setup consolidation of #1750 implements against.
It describes today's behavior and the target disposition of each control. It changes no
code, default or prompt. Later slices read their default values from here
(#1807 and #1809), add the sandbox decision rows (#1808), and extend or close the page
(#1817 and #1755).

It does not restate the product renames. For `agentwatch`, `agent-sand` and similar old
names, read [Migrating from agent-stack to cenci](migrating-to-cenci.md).

## Settled facts

These are fixed by #1750 and its children. No row below may contradict them.

| Fact | Meaning |
|---|---|
| `sandbox.enabled` controls Dockerfile generation only | The key decides whether configure generates `.cenci/Dockerfile`. It never selects an image at launch. |
| The launcher selects the image by `.cenci/Dockerfile` presence | A repository with the file builds its own image. A repository without it uses the shared base image. |
| `--yes` still needs `--mode` | Autonomy setup with `--yes` and no valid recorded mode is refused. `--yes` skips the apply prompt, never the mode choice. |
| An unverifiable capability is never granted | A proposal that cannot verify a capability leaves it off and says so. |

Any control that stages host credentials or adds container privileges is never `derived`
without explicit consent. `sandbox.azure` requests the Azure CLI tool, and staging the host
Azure login files needs the separate host grant `sandboxAzure.repositories`, so both stay
`advanced`.

## Sandbox decision table

Setup resolves the sandbox choices in `watch/internal/setupdefaults/sandbox.go` (#1808). The
flag decides only whether setup proposes generating `.cenci/Dockerfile`. The image it reports
follows the file, the same presence-only choice the launcher makes, and never the flag.

| `sandbox.enabled` | `.cenci/Dockerfile` | Proposal | Image | Note |
|---|---|---|---|---|
| absent | missing | none | shared | No generation is proposed for an absent flag. Starter adoption belongs to #1773 |
| absent | present | keep | repo | |
| `false` | missing | none | shared | |
| `false` | present | keep | repo | Reported: the flag disagrees with the file, the launcher uses the file and setup keeps it |
| `true` | missing | generate | shared | The shared image is used until the generated file merges |
| `true` | present | keep | repo | |

- A present file is always kept, whatever the flag says and whoever maintains it. There is no
  overwrite proposal, so an owner-maintained Dockerfile is never replaced. Refreshing managed
  content belongs to #1773.
- When the caller cannot say whether the file exists, setup proposes nothing, leaves the image
  empty and unverified, and reports a note. An unknown fact is never read as `missing`.
- The legacy `sandboxEnabled` alias and a malformed flag follow the same rows: neither can
  turn a present file into a `generate` proposal.

| Capability | Requested by | Effective when | Otherwise |
|---|---|---|---|
| Nested Docker | `sandbox.dind` | The request is set, the host is Linux, the sysbox runtime is registered and Docker is verified | Off and unverified, with a note naming what could not be verified. Linux with sysbox but Docker unverified is off, and so is darwin, an observer host and an untrusted host configuration |
| Azure credentials | `sandbox.azure` (a tool request only) | The request is set, the host config lists the repository root in `sandboxAzure.repositories` and not in `sandboxAzure.deniedRepositories`, and the selected image provides the Azure CLI (the launcher's `azureCredentials` decision is `staged`) | Nothing is staged, with one closed-set reason and a one-line remedy: `not-requested`, `denied`, `no-grant`, `capability-unsupported`, `capability-unverifiable` or `capability-stale` |

`sandbox.azure` is carried as the project's tool request. Setup does not read the host grant yet:
host consent (`Sandbox.AzureConsent`, off) and the resolved access (`Sandbox.AzureEffective`)
stay off with a reported limitation. `Grants.CloudAccess` is unchanged: it still reports the
existing or explicit value and is never wider.

The launcher decides on its own, from three inputs, and `sandbox.azure` alone stages nothing
(#1803). The reason is the first check that fails, in this order: `not-requested` (the request
is off, or the launch is outside a repository, where the host config is not read), `denied` (the
root is in `sandboxAzure.deniedRepositories`, which wins over a grant), `no-grant` (the root is
not in `sandboxAzure.repositories`), then the image's capability from its build labels. The
shared image is always `capability-unsupported`. A repository image whose Azure CLI label is
`absent` is `capability-unsupported`, one that is `unverified`, unreadable or built without a
managed block is `capability-unverifiable`, and one built against an older sandbox base is
`capability-stale`. Audit, container create, reuse, `--reseed-creds` and the `cenci open` note
all read this one decision. `cenci audit --json` carries it as `azureCredentials` (`staged`,
`reason`, `remedy`), and a container is created with the label `cenci-sand.azure-staging`
set to `staged` or `none`: `cenci open` refuses to reuse a running container whose label
differs from the current decision and names `cenci sandbox stop <container>`. When the request
is set and nothing is staged for any reason but `denied`, `cenci open` prints one stderr line
with the reason and remedy before attach. Withdrawing a grant keeps the Azure copies already
in a home volume: while the `.cenci-host-seeded` marker exists and the launch does not stage,
`cenci open` warns before attach (#1804), and cenci never deletes the copies itself. An off in `Sandbox.AzureConsent` or
`Sandbox.AzureEffective` must still not be read as launch behavior.

## Reading the tables

Every inventory table has the columns Control, Owner, Default, Disposition and
Replacement.

| Column | Meaning |
|---|---|
| Control | One control per row. A field that exists at the top level and per `projects[]` entry is one row. |
| Owner | The repo-relative path of the component that reads the control, or of the doc that owns its schema when the reader is an agent skill. A path marked planned does not exist yet. |
| Default | The value used when the control is absent, taken from the owner. |
| Disposition | One word from the legend below. It is the #1750 target. |
| Replacement | What replaces a removed or derived control, or the ticket that owns the change. |

Dispositions:

| Disposition | Meaning |
|---|---|
| `keep` | Public, routine default. The user may see and change it in the normal flow. |
| `advanced` | Explicit input only. Never prompted, and the value comes from the existing preference or the documented default. |
| `derived` | The resolver derives it from detection or existing preferences. |
| `deprecated` | Has a migration and a rollback in [Deprecated and obsolete choices](#deprecated-and-obsolete-choices). |
| `remove` | A duplicate. It is assigned to a child ticket or a Followup in [Duplicate removals](#duplicate-removals). |
| `internal` | Not a setup control: cenci sets it for itself or a test hook reads it. Never counted. |

## Before and after

The count rule:

- Public options before counts every inventoried supported control. That is each row of
  the six inventory tables Repository keys, Host keys, Environment overrides, Installer
  choices, Run and setup flags and Client templates, except rows marked `deprecated` or
  `internal`. A template row is one file, and the built-in run templates are one row per
  agent.
- Public options after counts only the rows marked `keep` or `advanced` in the same six
  tables. A `derived` or `remove` row counts before and not after.
- A duplicate named in [Duplicate removals](#duplicate-removals) whose owner has not yet
  decided its removal stays `advanced` and counts in after until the owner removes it. That
  covers the host `sandbox` boolean, `defaultAgent`, `dispatch.defaultAgent`,
  `remoteControl.refine`, `remoteControl.implement`, `--backend`, `--remote-control` and
  `--no-remote-control` (#1677, #1898 and the default-source duplicates of #1809).
- A row whose first cell lacks a leading backtick is not counted.
- Required prompts before counts the prompts a fresh first run on a single-repo host asks
  without any flag and without a condition, summed over the three entry points: the
  configure interview, the installer review screen and the autonomy setup prompts.
  Conditional questions are listed in the prompt table but not counted.
- Required prompts after counts the rows of the target prompt table. The #1750 target is
  one delivery choice plus accept or cancel.

Reproduce the counts from this file, run from the repository root:

```sh
awk -F'|' '/^## /{s=""} /^### /{s=$0} s ~ /^### (Repository keys|Host keys|Environment overrides|Installer choices|Run and setup flags|Client templates)/ && /^\| `/ {d=$5; gsub(/ /,"",d); if (d!="deprecated" && d!="internal") b++; if (d=="keep" || d=="advanced") a++} s ~ /^### Prompts/ && /^\| `/ && $2 ~ /\(required\)/ {pb++} s ~ /^### Target required prompts/ && /^\| `/ {pa++} END{if (b=="" || a=="" || pb=="" || pa=="") {print "error: a counter is empty" > "/dev/stderr"; exit 1} print "public-before=" b, "public-after=" a, "prompts-before=" pb, "prompts-after=" pa}' docs/configuration-defaults.md
```

The command prints `public-before=199 public-after=153 prompts-before=24 prompts-after=2`,
which are the numbers in this table. Change a disposition or add a row and update both.

| Measure | Before | After |
|---|---|---|
| Required prompts | 24 | 2 |
| Public options | 199 | 153 |

The after values are the design target that #1807 to #1816 implement against. They are not
measured values.

Required prompts before, by entry point:

| Entry point | Required prompts |
|---|---|
| Configure interview (17) | Questions 1, 2, 3, 5, 7, 7b, 8, 9, 9b, 9c, 11, 12, 13, 14, 15, 16 and 17 |
| Installer review screen (1) | One review screen with up to eight kinds of option, each shown only when its condition holds: sandbox build, tmux defaults, login service, lazyboards, one per detected desktop widget, the desktop PATH link, the Claude status line and the host `gh` grants. The getting-started table groups them into five rows |
| Autonomy setup (6) | Mode, client, planning client, implementation client, repository capacity, and the apply confirmation |

## Setup control inventory

### Repository keys

Read from the committed `.cenci/config.json`. The schema reference is
[config-schema.md](../flow/skills/configure/references/config-schema.md), and #1820 moves it.
The set of schema paths is the one `flow/skills/maintain/scripts/check.sh` validates, plus
the keys that script does not list yet (`sandbox.azure`, `sandbox.plugins`,
`sandbox.memoryLimit`, `sandbox.pidsLimit`, `worktreeBootstrap`, `docs.policy`,
`windowCleanup`, `worktreeCleanup`, `configureOffered`).

| Control | Owner | Default | Disposition | Replacement |
|---|---|---|---|---|
| `configVersion` | `flow/skills/configure/references/config-schema.md` | stamped with the current plugin version | derived | Setup-schema version from the CLI (#1753) |
| `branchPattern` | `flow/skills/configure/references/config-schema.md` | `feature/<id>-<description>` | advanced | Prompt removed by #1824 |
| `isMonorepo` | `flow/skills/configure/references/config-schema.md` | detected | derived | Detection without an agent (#1752) |
| `guidanceLocation` | `flow/skills/configure/references/config-schema.md` | `AGENTS.md` | derived | Rendered guidance (#1811) |
| `babysitInterval`, `projects[].babysitInterval` | `flow/skills/implement/phases/phase-9-pr.md` | `15m` | advanced | None: hand-edited, no prompt today |
| `buildCommand`, `projects[].buildCommand` | `flow/skills/configure/references/config-schema.md` | detected from the stack | derived | Detection (#1752) |
| `testCommand`, `projects[].testCommand` | `flow/skills/configure/references/config-schema.md` | detected from the stack | derived | Detection (#1752) |
| `lintCommand`, `projects[].lintCommand` | `flow/skills/configure/references/config-schema.md` | detected from the stack, omitted when the stack has no lint row | derived | Detection (#1752) |
| `gateCommand`, `projects[].gateCommand` | `flow/hooks/scripts/run-gate.sh` | omitted | advanced | None: see [health gates](health-gates.md) |
| `serveCommand`, `projects[].serveCommand` | `flow/skills/configure/references/config-schema.md` | detected from the stack | derived | Board actions rendering (#1813) |
| `stack.backend` | `flow/skills/configure/references/config-schema.md` | detected | derived | Detection (#1752) |
| `stack.frontend` | `flow/skills/configure/references/config-schema.md` | detected | derived | Detection (#1752) |
| `stack.testing` | `flow/skills/configure/references/config-schema.md` | detected | derived | Detection (#1752) |
| `projects` | `flow/skills/configure/references/config-schema.md` | detected for a monorepo | derived | Detection (#1752) |
| `projects[].slug` | `flow/skills/configure/references/config-schema.md` | derived from the path | derived | Rendering (#1811) |
| `projects[].path` | `flow/skills/configure/references/config-schema.md` | detected | derived | Detection (#1752) |
| `projects[].name` | `flow/skills/configure/references/config-schema.md` | detected | derived | Rendering (#1811) |
| `projects[].description` | `flow/skills/configure/references/config-schema.md` | detected | derived | Rendering (#1811) |
| `projects[].stack.framework` | `flow/skills/configure/references/config-schema.md` | detected | derived | Detection (#1752) |
| `projects[].stack.testing` | `flow/skills/configure/references/config-schema.md` | detected | derived | Detection (#1752) |
| `projects[].boardKey` | `flow/skills/configure/phases/lazyboards.md` | derived per project | derived | Board actions rendering (#1813) |
| `projects[].testKey` | `flow/skills/configure/phases/lazyboards.md` | derived per project | derived | Board actions rendering (#1813) |
| `mcpServers` | `flow/skills/configure/references/config-schema.md` | detected servers, each `true` or `false` | advanced | Prompt removed by #1826 |
| `lspServers` | `flow/skills/configure/references/config-schema.md` | detected servers, omitted when none | advanced | Prompt removed by #1826 |
| `playwrightCli` | `flow/skills/configure/phases/mcp-lsp-ui-questions.md` | asked only with a frontend and Playwright detected | advanced | Prompt removed by #1826 |
| `autoCompactDisabled` | `flow/skills/configure/phases/runtime-ci-sandbox-questions.md` | recommended `true` | advanced | Prompt removed by #1825 |
| `pinSubagents200K` | `flow/skills/configure/phases/runtime-ci-sandbox-questions.md` | recommended by context tier | advanced | Prompt removed by #1825 |
| `cenci.compactImplementation` | `flow/skills/configure/references/config-schema.md` | `false` | advanced | None: hand-edited |
| `cenci.reviewConcurrency` | `flow/skills/configure/references/config-schema.md` | `parallel` | advanced | None: hand-edited |
| `cenci.implementerConcurrency` | `flow/skills/configure/references/config-schema.md` | `parallel` | advanced | None: hand-edited |
| `cenci.implementerMaxConcurrency` | `flow/skills/configure/references/config-schema.md` | `2` | advanced | None: hand-edited |
| `cenci.diffContextMode` | `flow/skills/configure/references/config-schema.md` | `inline` | advanced | None: hand-edited |
| `cenci.liteReviewEnabled` | `flow/skills/configure/references/config-schema.md` | `true` | advanced | None: hand-edited |
| `cenci.planComment` | `flow/skills/configure/references/config-schema.md` | `false` | advanced | None: hand-edited |
| `cenci.gateOutputLines` | `flow/skills/configure/references/config-schema.md` | `120` | advanced | None: hand-edited |
| `cicd.enabled` | `flow/skills/configure/phases/runtime-ci-sandbox-questions.md` | omitted when declined | advanced | Prompt removed by #1825 |
| `cicd.platform` | `flow/skills/configure/phases/runtime-ci-sandbox-questions.md` | `github-actions` | derived | Rendering (#1813) |
| `sandbox.enabled` | `flow/skills/configure/phases/ci-dockerfile.md` | omitted when declined | derived | Controls Dockerfile generation only, see [Sandbox decision table](#sandbox-decision-table) |
| `sandbox.baseVersion` | `flow/skills/maintain/scripts/check.sh` | retired, tolerated when present | deprecated | See [Deprecated and obsolete choices](#deprecated-and-obsolete-choices) |
| `sandbox.dind` | `watch/internal/sandbox/launcher/dind.go` | `true` when a Testcontainers or Docker SDK trigger is detected, else `false` | derived | Proposed only with explicit consent. The [decision table](#sandbox-decision-table) keeps it fail-closed: it is effective only when requested, with a registered sysbox runtime and verified Docker, and is off otherwise |
| `sandbox.azure` | `watch/internal/sandbox/launcher/azure.go` | `false` when absent, with no dependency scan | advanced | Explicit input only. Yes installs the Azure CLI, and staging the host Azure login files read-only is a separate host grant, so both need deliberate consent. Detection (#1752) and the decision table must never turn it on. It is the project's tool request only: the launcher stages nothing without the host grant `sandboxAzure.repositories` and an image that provides the Azure CLI (#1803), see the [decision table](#sandbox-decision-table). Setup records host consent separately and keeps resolved access off |
| `sandbox.plugins` | `watch/internal/sandbox/launcher/plugins.go` | both `cenci` and `cenci-watch` | advanced | None: hand-edited |
| `sandbox.memoryLimit` | `watch/internal/sandbox/launcher/limits.go` | 50 percent of the runtime's host memory | advanced | None: hand-edited |
| `sandbox.pidsLimit` | `watch/internal/sandbox/launcher/limits.go` | `4096` | advanced | None: hand-edited |
| `lazyboards.enabled` | `flow/skills/configure/phases/lazyboards.md` | set when a board config exists | derived | Board actions rendering (#1813) |
| `lazyboards.serveCommand` | `flow/skills/configure/phases/lazyboards.md` | derived from the stack | derived | Board actions rendering (#1813) |
| `lazyboards.boardKey` | `flow/skills/configure/phases/lazyboards.md` | derived | derived | Board actions rendering (#1813) |
| `lazyboards.testCommand` | `flow/skills/configure/phases/lazyboards.md` | derived from the stack | derived | Board actions rendering (#1813) |
| `lazyboards.testKey` | `flow/skills/configure/phases/lazyboards.md` | derived | derived | Board actions rendering (#1813) |
| `planning.autonomy` | `watch/internal/dispatch/autonomy.go` | `interactive` | keep | Delivery choice (#1810) |
| `refinement.autonomy` | `flow/skills/refine/SKILL.md` | `interactive` | keep | Delivery choice (#1810) |
| `refinement.contextBudget` | `flow/skills/orchestrate/scripts/refinement.mjs` | `400000` tokens | advanced | Optional estimate only. A hand-edited positive safe integer overrides the default. Coordinated refinement has no numeric context gate. |
| `refinement.confirmBeforeApply` | `flow/skills/refine/SKILL.md` | `false` | advanced | Prompt removed by #1823 |
| `refinement.automerge` | `flow/skills/refine/SKILL.md` | `off` | advanced | Prompt removed by #1823 |
| `security.sensitivePaths` | `flow/skills/configure/references/config-schema.md` | none, added to the built-in set | advanced | None: hand-edited |
| `security.sensitivePathExemptions` | `flow/skills/configure/references/config-schema.md` | none | advanced | None: hand-edited |
| `sizing.generatedPaths` | `flow/skills/configure/references/config-schema.md` | none | advanced | None: hand-edited |
| `uiEvidence.sources` | `flow/skills/review/scripts/acceptance-verdict.sh` | `["gist"]` | advanced | None: hand-edited |
| `uiEvidence.locales` | `flow/skills/review/scripts/acceptance-verdict.sh` | none | advanced | None: hand-edited |
| `maintenance.enabled` | `flow/skills/configure/references/config-schema.md` | `true` | advanced | None: hand-edited |
| `maintenance.checkDuringImplement` | `flow/skills/configure/references/config-schema.md` | `true` | advanced | None: hand-edited |
| `maintenance.remindAfterDays` | `flow/skills/configure/references/config-schema.md` | `30` | advanced | None: hand-edited |
| `maintenance.generatedDocs` | `flow/skills/configure/references/config-schema.md` | `true` | advanced | None: hand-edited |
| `automerge.protectedPaths`, `projects[].automerge.protectedPaths` | `watch/internal/babysit/automerge.go` | absent block denies every merge | advanced | Scaffold prompt removed by #1823 |
| `automerge.maxChangedFiles`, `projects[].automerge.maxChangedFiles` | `watch/internal/babysit/automerge.go` | required when the block exists | advanced | Scaffold prompt removed by #1823 |
| `automerge.maxDiffLines`, `projects[].automerge.maxDiffLines` | `watch/internal/babysit/automerge.go` | required when the block exists | advanced | Scaffold prompt removed by #1823 |
| `automerge.maxSize`, `projects[].automerge.maxSize` | `watch/internal/babysit/automerge.go` | `S` | advanced | Scaffold prompt removed by #1823 |
| `automerge.mergeMethod`, `projects[].automerge.mergeMethod` | `watch/internal/babysit/automerge.go` | `squash` | deprecated | See [Deprecated and obsolete choices](#deprecated-and-obsolete-choices) |
| `worktreeBootstrap.copy` | `flow/hooks/scripts/bootstrap-worktree.sh` | none | advanced | None: hand-edited |
| `worktreeBootstrap.setupCommand` | `flow/hooks/scripts/bootstrap-worktree.sh` | none | advanced | None: hand-edited |
| `worktreeBootstrap.setupTimeoutSeconds` | `flow/hooks/scripts/bootstrap-worktree.sh` | `600` | advanced | None: hand-edited |
| `worktreeBootstrap.maxFiles` | `flow/hooks/scripts/bootstrap-worktree.sh` | `1000` | advanced | None: hand-edited |
| `worktreeBootstrap.maxBytes` | `flow/hooks/scripts/bootstrap-worktree.sh` | `104857600` | advanced | None: hand-edited |
| `docs.policy` | `flow/skills/configure/references/config-schema.md` | default policy, `minimal` is opt-in | advanced | None: hand-edited |
| `windowCleanup.enabled` | `watch/internal/ticketstate/optout.go` | `true` | advanced | None: hand-edited |
| `worktreeCleanup.enabled` | `watch/internal/ticketstate/optout.go` | `true` | advanced | None: hand-edited |
| `worktreeCleanup.staleAfter` | `watch/internal/ticketstate/optout.go` | `7d` | advanced | None: hand-edited |
| `configureOffered` | `flow/skills/configure/phases/write-config.md` | empty ledger | deprecated | See [Deprecated and obsolete choices](#deprecated-and-obsolete-choices) |
| `dispatchEnroll` (offered until #1823 deletes the offer) | `flow/skills/configure/phases/fleet-enrollment.md` | absent | deprecated | See [Deprecated and obsolete choices](#deprecated-and-obsolete-choices) |

Container and element paths that the rows above cover: `stack`, `stack.testing[]`,
`projects[]`, `projects[].stack`, `projects[].stack.testing[]`, `mcpServers.*`,
`lspServers.*`, `cenci`, `cicd`, `sandbox`, `lazyboards`, `planning`, `refinement`,
`security`, `security.sensitivePaths[]`, `security.sensitivePathExemptions[]`, `sizing`,
`sizing.generatedPaths[]`, `uiEvidence`, `uiEvidence.sources[]`, `uiEvidence.locales[]`,
`maintenance`, `automerge`, `automerge.protectedPaths[]`,
`projects[].automerge`, `projects[].automerge.protectedPaths[]` and `worktreeBootstrap`.

### Host keys

Read from the host `config.json` (`$XDG_CONFIG_HOME/cenci/config.json`, normally
`~/.config/cenci/config.json`), never from the repository. The reader for most keys is
`watch/internal/dispatch/config.go`. The top-level blocks it reads are `dispatch` and
`planning`. The launcher and run readers add `sandboxEnv`, `sandboxAzure`, `watch`, `babysit`,
`agents`, `remoteControl`, `sandbox`, `defaultAgent` and `automerge`. See the
[cenci-watch README run configuration](../watch/README.md#configuration) and
[its dispatch and planning configuration](../watch/README.md#configuration-1) for the full
field text.

`watch/internal/config/config.go` and `watch/internal/config/fleet.go` define no host keys.

| Control | Owner | Default | Disposition | Replacement |
|---|---|---|---|---|
| `dispatch.repos[].repo` | `watch/internal/dispatch/config.go` | required | derived | Recorded by enrollment from the checkout |
| `dispatch.repos[].dir` | `watch/internal/dispatch/config.go` | required | derived | Recorded by enrollment from the checkout |
| `dispatch.repos[].session` | `watch/internal/dispatch/config.go` | required, no fallback to the current session | keep | None |
| `dispatch.repos[].mode` | `watch/internal/localmode/policy.go` | absent means legacy | keep | The delivery choice (#1810, #1816) |
| `dispatch.repos[].agent` | `watch/internal/localmode/policy.go` | `claude` | keep | The base client choice (#1816) |
| `dispatch.repos[].planAgent` | `watch/internal/localmode/policy.go` | inherits the base client | advanced | None: explicit flag only |
| `dispatch.repos[].implementAgent` | `watch/internal/localmode/policy.go` | inherits the base client | advanced | None: explicit flag only |
| `dispatch.repos[].filters` | `watch/internal/dispatch/config.go` | none | advanced | None: see the [machine-local filters](../watch/README.md#machine-local-filters) |
| `dispatch.repos[].concurrencyCap` | `watch/internal/dispatch/config.go` | none, no repository ceiling | advanced | Documented default through #1807 and #1898 |
| `dispatch.repos[].stopQuestions` | `watch/internal/dispatch/config.go` | `ticket` | advanced | None: see [Pane questions](autonomous-loop.md#pane-questions) |
| `dispatch.concurrencyCap` | `watch/internal/dispatch/config.go` | `3` | advanced | Documented default through #1807 and #1898 |
| `dispatch.memoryHeadroom` | `watch/internal/dispatch/config.go` | `25` | advanced | None |
| `dispatch.oomRetryBudget` | `watch/internal/dispatch/config.go` | `3` | advanced | None |
| `dispatch.oomBackoff` | `watch/internal/dispatch/config.go` | `10m` | advanced | None |
| `dispatch.sessionMissingPasses` | `watch/internal/dispatch/config.go` | `3` | advanced | None |
| `dispatch.needInputThreshold` | `watch/internal/dispatch/config.go` | `1` | advanced | None |
| `dispatch.dailyQuota` | `watch/internal/dispatch/config.go` | off | advanced | None |
| `dispatch.repairReserve` | `watch/internal/dispatch/config.go` | `0` | advanced | None |
| `dispatch.quietHours.startHour` | `watch/internal/dispatch/config.go` | none | advanced | None |
| `dispatch.quietHours.endHour` | `watch/internal/dispatch/config.go` | none | advanced | None |
| `dispatch.planStalenessTolerance` | `watch/internal/dispatch/config.go` | `5` | advanced | None |
| `dispatch.defaultAgent` | `watch/internal/dispatch/config.go` | `claude` | advanced | One default source through #1809 |
| `dispatch.model` | `watch/internal/dispatch/config.go` | none | advanced | None |
| `dispatch.agentBudgetFloors` | `watch/internal/dispatch/config.go` | none | advanced | None |
| `dispatch.agentLimits` | `watch/internal/dispatch/config.go` | none | advanced | None: each agent takes `fiveHourTokens` and `weeklyTokens` |
| `dispatch.agentPreference` | `watch/internal/dispatch/config.go` | none | advanced | None |
| `dispatch.claudeSessionDir` | `watch/internal/dispatch/config.go` | `~/.claude/projects` | advanced | None |
| `dispatch.codexDBPath` | `watch/internal/dispatch/config.go` | `~/.codex/state_5.sqlite` | advanced | None |
| `dispatch.session` | `watch/internal/dispatch/config.go` | none | deprecated | See [Deprecated and obsolete choices](#deprecated-and-obsolete-choices) |
| `dispatch.gracePeriod` | `watch/internal/dispatch/config.go` | `5m` | advanced | None |
| `dispatch.retryBudget` | `watch/internal/dispatch/config.go` | `2` | advanced | None |
| `dispatch.daemonInterval` | `watch/internal/dispatch/config.go` | none | deprecated | See [Deprecated and obsolete choices](#deprecated-and-obsolete-choices) |
| `dispatch.loopEnabled` | `watch/internal/dispatch/config.go` | `false` | advanced | None: the dispatch loop verbs write it |
| `dispatch.applyRetryBudget` | `watch/internal/dispatch/config.go` | `3` | advanced | None |
| `dispatch.pipelineStageGate` | `watch/internal/dispatch/config.go` | `true` | advanced | None |
| `dispatch.planRefined` | `watch/internal/dispatch/config.go` | `false` | advanced | Prompt removed by #1823 |
| `planning.attended` | `watch/internal/dispatch/config.go` | `false` | advanced | Prompt removed by #1823 |
| `automerge.enabled` | `watch/internal/babysit/automerge.go` | `false` | advanced | Prompt removed by #1823 |
| `babysit.maxInterval` | `watch/internal/babysit/hostconfig.go` | `60m` | advanced | None |
| `babysit.probeInterval` | `watch/internal/babysit/hostconfig.go` | `2m` | advanced | None |
| `watch.excludeCwd` | `watch/notify_cmd.go` | none | advanced | None |
| `sandboxEnv.forward` | `watch/internal/sandbox/launcher/forwardenv.go` | none | advanced | None |
| `sandboxAzure.repositories` | `watch/internal/sandbox/launcher/azure.go` | none, so no repository is granted | advanced | None: hand-edited, never derived. A list of canonical absolute repository roots whose `sandbox.azure` request may stage the host Azure login files; a repository's own config can never grant itself. A relative or non-canonical entry, a non-array value or an unknown `sandboxAzure` key is a hard error naming this file. See the [decision table](#sandbox-decision-table) |
| `sandboxAzure.deniedRepositories` | `watch/internal/sandbox/launcher/azure.go` | none, so no repository is denied | advanced | None: hand-edited, never derived. The same list shape, and it wins over a grant: a listed repository is `denied`, and `cenci open` prints no note for it |
| `sandbox` (host boolean) | `watch/internal/run/template.go` | unset, launches run in the sandbox | advanced | Duplicate of the run flag, see [Duplicate removals](#duplicate-removals) |
| `defaultAgent` (host run config) | `watch/internal/run/template.go` | `claude` | advanced | One default source through #1809 |
| `workflowAgents.{refine,plan,implement,babysit}` | `watch/internal/setupdefaults/workflow_agents.go` | absent, inherit existing selection | advanced | `cenci autonomy agents` sets host defaults. Explicit run flags and repository stage overrides take priority. Pass `inherit` to remove a key. |
| `remoteControl.refine` | `watch/internal/run/template.go` | `false` | advanced | Duplicate of the run flag, assigned to #1677 |
| `remoteControl.implement` | `watch/internal/run/template.go` | `false` | advanced | Duplicate of the run flag, assigned to #1677 |
| `agents.<name>.command` | `watch/internal/run/template.go` | built-in per agent | advanced | None |
| `agents.<name>.sandboxCommand` | `watch/internal/run/template.go` | `cenci open` | advanced | None |
| `agents.<name>.model` | `watch/internal/run/template.go` | none | advanced | None |
| `agents.<name>.workflows.<workflow>.args` | `watch/internal/run/template.go` | built-in per workflow | advanced | None |
| `agents.<name>.workflows.<workflow>.sandboxArgs` | `watch/internal/run/template.go` | built-in per workflow | advanced | None |
| `incident` worker settings | `watch/docs/incident-worker.md` | worker is optional and off | internal | Not a setup control: own optional worker with its own configuration |

### Environment overrides

Variables a user may set, taken from the [CLI conventions](cli-conventions.md#environment-variables),
[getting started](getting-started.md), `sandbox/README.md` and `watch/README.md`.
Variables cenci sets for itself and test hooks are `internal` and share one row per prefix
group.

| Control | Owner | Default | Disposition | Replacement |
|---|---|---|---|---|
| `CENCI_REF` | `install.sh` | unset, the latest release tag | advanced | Same effect as the installer `--ref` flag |
| `CENCI_SOCKET_DIR` | `watch/internal/daemon/daemon.go` | unset, the state tier | advanced | None |
| `CENCI_BIN` | `watch/plugin/lib/resolve-bin.sh` | unset, resolved from the install | advanced | None |
| `CENCI_LOG_JSON` | `watch/daemon_cmd.go` | unset, plain text | advanced | The daemon `--json` flag |
| `CENCI_SANDBOX_ASSETS` | `watch/internal/sandbox/launcher/assets.go` | unset, marketplace then plugin cache | advanced | None |
| `CENCI_SANDBOX_AGENT_CLI_TTL_HOURS` | `watch/internal/sandbox/launcher/engine.go` | unset, built-in refresh interval | advanced | None |
| `CENCI_SANDBOX_REAP_GRACE_SECS` | `watch/internal/sandbox/escalate.go` | `5` | advanced | None |
| `CENCI_SANDBOX_RESEED_CREDS` | `watch/internal/sandbox/launcher/launch.go` | unset | advanced | The `--reseed-creds` open flag |
| `CENCI_CLAUDE_MANAGED_SETTINGS` | `install.sh` | unset | advanced | None |
| `CENCI_INSTALLER_SYSTEM_LINK` | `install.sh` | `/usr/local/bin/cenci` | advanced | None |
| `NO_COLOR` | `install.sh` | unset | advanced | None |
| `CLAUDE_CONFIG_DIR` | `watch/internal/readiness/probes.go` | unset, `~/.claude` | advanced | None |
| `CODEX_HOME` | `watch/internal/run/adapter_probe.go` | unset, `~/.codex` | advanced | None |
| `XDG_CONFIG_HOME` | `watch/dispatch_cmd.go` | `~/.config` | advanced | None |
| `XDG_STATE_HOME` | `watch/babysit_cmd.go` | `~/.local/state` | advanced | None |
| `CENCI_*` set by cenci | `watch/internal/sandbox/launchid.go` | set per launch: attended pins, launch ids, stop-question mode, the run's repository (`CENCI_RUN_REPO`), the tmux socket, the in-container gate, the supervisor marker and the original installer arguments | internal | Not a setup control: cenci sets them for itself, and a hand-set value is overridden or ignored, except that `cenci open` accepts a valid hand-set `CENCI_RUN_REPO` and sets the container's `GH_REPO` from it |
| `CENCI_SANDBOX_*` set by the launcher | `watch/internal/sandbox/launcher/engine.go` | set at container creation from `sandbox.dind` and `sandbox.plugins`, plus the agent contract | internal | Not a setup control: the repository keys above are the inputs |
| `CENCI_TEST_*` and capture directories | `watch/docs/test-isolation.md` | unset | internal | Not a setup control: test hooks only |

### Installer choices

The installer review screen and its flags. A review option and its flags are one control.
The review screen as a prompt is counted under [Prompts](#prompts), and #1822 owns removing
it. #1755 verifies the removal after the fact.

| Control | Owner | Default | Disposition | Replacement |
|---|---|---|---|---|
| `--build`, `--no-build` (sandbox image) | `install.sh` | build only when the installed assets need it | advanced | None: flag only after #1822 |
| `--tmux-defaults`, `--no-tmux-defaults` (tmux defaults) | `install.sh` | installed by default | advanced | None: flag only after #1822 |
| `--no-login-service` (login service) | `install.sh` | started where supported | advanced | None: flag only after #1822 |
| `--lazyboards`, `--no-lazyboards` (lazyboards) | `install.sh` | external installs left alone, a first install is optional | advanced | None: flag only after #1822 |
| `Desktop widgets` (review screen only) | `install.sh` | select only widgets already set up | advanced | #1822 names the flag or widget installer that replaces the screen option |
| `--host-ccline`, `--no-host-ccline` (host status line) | `install.sh` | off | advanced | None: flag only after #1822 |
| `--host-permissions`, `--no-host-permissions` (host permissions) | `install.sh` | off | advanced | None: flag only after #1822 |
| `System-wide Linux link` (review screen only) | `install.sh` | off, needs `sudo` | advanced | #1822 names the flag that replaces the screen option |
| `--yes` (skip the review) | `install.sh` | review shown on a terminal | advanced | None |
| `--ref` (release ref) | `install.sh` | the resolved latest release tag | advanced | None |
| `--only` (plugin subset) | `install.sh` | all three plugins | advanced | None |
| `update` (mode) | `install.sh` | not selected | keep | None |
| `doctor` (mode) | `install.sh` | not selected | keep | None |
| `uninstall` (mode) | `install.sh` | not selected | keep | None |
| `tmux-defaults` (mode) | `install.sh` | not selected | keep | None |

### Run and setup flags

The foreground orchestrator also accepts per-milestone concurrency limits
in the delegation. `flow/skills/orchestrate/scripts/milestone.mjs` stores
them with the grant. The defaults are five open workers and two concurrent
implementations, including repair workers. These are independent of
dispatch capacity and the implementer's subagent limits. See
[Milestone scheduling](../flow/skills/orchestrate/references/coordinate.md#milestone-scheduling).

The `cenci run` flags in `watch/run_cmd.go`, the autonomy setup flags in
`watch/autonomy_cmd.go`, and the configure invocation arguments in
`flow/skills/configure/SKILL.md`.

| Control | Owner | Default | Disposition | Replacement |
|---|---|---|---|---|
| `--backend` (run) | `watch/run_cmd.go` | `herdr` (`--session` or `--tmux-socket` alone selects `tmux`, the legacy option retired by #1748) | advanced | Terminal backend duplicate assigned to #1677 |
| `--agent` (run) | `watch/run_cmd.go` | from the config or `claude` | advanced | One default source through #1809 |
| `--sandbox` (run) | `watch/run_cmd.go` | `false`, and launches already run in the sandbox | remove | Assigned to #1898 (the Followup of #1809) as a no-op duplicate of the default |
| `--no-sandbox` (run) | `watch/run_cmd.go` | `false` | advanced | None |
| `--model` (run) | `watch/run_cmd.go` | none | advanced | None |
| `--session` (run) | `watch/run_cmd.go` | the current session | advanced | None |
| `--dir` (run) | `watch/run_cmd.go` | the current directory | advanced | None |
| `--repo` (run) | `watch/run_cmd.go` | none, read from the checkout's `origin` remote | advanced | None: `cenci babysit` sets it to the repository the supervisor was armed for |
| `--slug` (run) | `watch/run_cmd.go` | none | advanced | None |
| `--config` (run) | `watch/run_cmd.go` | `$XDG_CONFIG_HOME/cenci/config.json` | advanced | None |
| `--dry-run` (run) | `watch/run_cmd.go` | `false` | advanced | None |
| `--unattended` (run) | `watch/run_cmd.go` | `false` | advanced | None |
| `--remote-control` (run) | `watch/run_cmd.go` | `false` | advanced | Remote Control duplicate assigned to #1677 |
| `--no-remote-control` (run) | `watch/run_cmd.go` | `false` | advanced | Remote Control duplicate assigned to #1677 |
| `--tmux-socket` (run) | `watch/run_cmd.go` | the invoking pane's server, else the cenci socket | advanced | None |
| `--json` (run) | `watch/run_cmd.go` | `false` | advanced | None. Reports a tracked `refine`, `implement`, `ci-repair`, `merge-repair` or `babysit-review` run on Herdr Core, and `refine` or `implement` with Remote Control on tmux |
| `--reservation` (run) | `watch/run_cmd.go` | none | advanced | None: set by cenci (the babysit supervisor's capacity holder ID), not by a user |
| `--mode` (autonomy setup) | `watch/autonomy_cmd.go` | none, required with `--yes` when no valid mode is recorded | keep | The delivery choice (#1816) |
| `--agent` (autonomy setup) | `watch/autonomy_cmd.go` | the recorded client, else `claude` | keep | The base client choice (#1816) |
| `--plan-agent` (autonomy setup) | `watch/autonomy_cmd.go` | none, inherits the base client | advanced | None |
| `--implement-agent` (autonomy setup) | `watch/autonomy_cmd.go` | none, inherits the base client | advanced | None |
| `--capacity` (autonomy setup) | `watch/autonomy_cmd.go` | none, the recorded capacity | advanced | Documented default through #1807 and #1898 |
| `--yes` (autonomy setup) | `watch/autonomy_cmd.go` | `false` | advanced | None: still needs `--mode` |
| `--decline` (autonomy setup) | `watch/autonomy_cmd.go` | `false` | advanced | None |
| `--all` (configure) | `flow/skills/configure/SKILL.md` | absent, a delta run | deprecated | See [Deprecated and obsolete choices](#deprecated-and-obsolete-choices) |
| `full` (configure) | `flow/skills/configure/SKILL.md` | the fallback when the delta resolver fails | deprecated | See [Deprecated and obsolete choices](#deprecated-and-obsolete-choices) |

### Client templates

Files that configure writes for the clients, and the built-in run templates. Dispositions
use the same legend. Versioned embedded copies are planned under `watch/internal/configure/render/templates/`
(a #1750 decision, built by #1811, #1812 and #1813). `flow/templates/settings-permissions.test.sh` is a test
of the settings template and is not a template.

| Control | Owner | Default | Disposition | Replacement |
|---|---|---|---|---|
| `flow/templates/agents-md-root.md` | `flow/skills/configure/phases/guidance-settings.md` | written for a single repository | derived | Rendering (#1811) |
| `flow/templates/agents-md-root-monorepo.md` | `flow/skills/configure/phases/guidance-settings.md` | written for a monorepo root | derived | Rendering (#1811) |
| `flow/templates/agents-md-project.md` | `flow/skills/configure/phases/guidance-settings.md` | written per project | derived | Rendering (#1811) |
| `flow/templates/agents-md-codex.md` | `flow/skills/configure/phases/guidance-settings.md` | written for Codex guidance | derived | Rendering (#1811) |
| `flow/templates/docs/git-workflow.md` | `flow/skills/configure/phases/guidance-settings.md` | written when absent | derived | Rendering (#1811) |
| `flow/templates/settings.json` | `flow/skills/configure/phases/guidance-settings.md` | base permissions and the sandbox block off | derived | Guard settings rendering (#1812) |
| `flow/templates/claudeignore` | `flow/skills/configure/phases/guidance-settings.md` | written when absent | derived | Rendering (#1812) |
| `flow/templates/claude-md-adapter.md` | `flow/skills/configure/phases/guidance-settings.md` | not written, opt-in fallback only | advanced | Rendering (#1812) |
| `flow/templates/cenci-codex-config.json` | `flow/skills/configure/phases/guidance-settings.md` | written for Codex | derived | Rendering (#1812) |
| `flow/templates/codex/agent-roles/acceptance-reviewer.toml` | `flow/skills/configure/phases/guidance-settings.md` | inherits the parent model | derived | One table file (#1812) |
| `flow/templates/codex/agent-roles/context-gatherer.toml` | `flow/skills/configure/phases/guidance-settings.md` | inherits the parent model | derived | One table file (#1812) |
| `flow/templates/codex/agent-roles/critical-reviewer.toml` | `flow/skills/configure/phases/guidance-settings.md` | inherits the parent model | derived | One table file (#1812) |
| `flow/templates/codex/agent-roles/domain-specialist.toml` | `flow/skills/configure/phases/guidance-settings.md` | inherits the parent model | derived | One table file (#1812) |
| `flow/templates/codex/agent-roles/implementer.toml` | `flow/skills/configure/phases/guidance-settings.md` | inherits the parent model | derived | One table file (#1812) |
| `flow/templates/codex/agent-roles/planner.toml` | `flow/skills/configure/phases/guidance-settings.md` | inherits the parent model | derived | One table file (#1812) |
| `flow/templates/codex/agent-roles/structure-analyzer.toml` | `flow/skills/configure/phases/guidance-settings.md` | inherits the parent model | derived | One table file (#1812) |
| `flow/skills/configure/references/settings-template.md` | `flow/skills/configure/phases/guidance-settings.md` | the base `permissions.deny` list | derived | Guard settings rendering (#1812), reference moves with #1820 |
| `Built-in Claude run templates` (refine, implement, address-review, babysit, babysit-attention, ci-repair, babysit-review, merge-repair) | `watch/internal/run/template.go` | built in, no config needed | keep | None |
| `Built-in Codex run templates` (configure, refine, implement, review, address-review, refactor, sync, maintain, babysit, babysit-attention, ci-repair, babysit-review) | `watch/internal/run/template.go` | built in, no config needed | keep | None |

### Prompts

The questions in `### Run Order` of `flow/skills/configure/SKILL.md`, the installer review
screen, and the autonomy setup prompts. A row marked required is asked on a fresh first run
on a single-repo host with no flag. Conditional rows depend on detection, a host run, or an
existing file, and are not counted. The table's Replacement column names the child that
removes or replaces the prompt.

| Control | Owner | Default | Disposition | Replacement |
|---|---|---|---|---|
| `Question 1` tech stack (required) | `flow/skills/configure/phases/project-questions.md` | detected | derived | Detection (#1752), phase deleted by #1824 |
| `Question 2` project structure (required) | `flow/skills/configure/phases/project-questions.md` | detected | derived | Detection (#1752), phase deleted by #1824 |
| `Question 3` branching strategy (required) | `flow/skills/configure/phases/project-questions.md` | `feature/<id>-<description>` | advanced | Phase deleted by #1824 |
| `Question 5` MCP servers (required) | `flow/skills/configure/phases/mcp-lsp-ui-questions.md` | detected servers | advanced | Phase deleted by #1826 |
| `Question 5c` UI conventions (conditional) | `flow/skills/configure/phases/mcp-lsp-ui-questions.md` | asked only with a detected frontend, tracked by the ledger ID `uiConventions` | derived | Phase deleted by #1826 |
| `Question Playwright CLI setup` (conditional) | `flow/skills/configure/phases/mcp-lsp-ui-questions.md` | asked only with a frontend and Playwright detected | advanced | Phase deleted by #1826 |
| `Question 6` LSP servers (conditional) | `flow/skills/configure/phases/mcp-lsp-ui-questions.md` | asked only when a server is detected | advanced | Phase deleted by #1826 |
| `Question 7` auto-compact (required) | `flow/skills/configure/phases/runtime-ci-sandbox-questions.md` | recommended yes | advanced | Phase deleted by #1825 |
| `Question 7b` subagent pin (required) | `flow/skills/configure/phases/runtime-ci-sandbox-questions.md` | recommended by context tier | advanced | Phase deleted by #1825 |
| `Question 8` CI/CD pipeline (required) | `flow/skills/configure/phases/runtime-ci-sandbox-questions.md` | none | advanced | Phase deleted by #1825 |
| `Question 9` sandbox Dockerfile (required) | `flow/skills/configure/phases/runtime-ci-sandbox-questions.md` | none | derived | Decision table (#1808), phase deleted by #1825 |
| `Question 9b` nested Docker (required) | `flow/skills/configure/phases/runtime-ci-sandbox-questions.md` | yes with a detected trigger, else no | derived | Decision table (#1808) keeps it fail-closed, phase deleted by #1825 |
| `Question 9c` Azure CLI (required) | `flow/skills/configure/phases/runtime-ci-sandbox-questions.md` | no, with no dependency scan | advanced | Explicit input only, never derived: it requests the Azure CLI, and staging host Azure login files needs the host grant `sandboxAzure.repositories`. Phase deleted by #1825 |
| `Question 10` board config (conditional) | `flow/skills/configure/phases/lazyboards.md` | asked only without a `.lazyboards.yml` | derived | Board actions rendering (#1813), phase deleted by #1826 |
| `Question 11` host autonomy offer (required) | `flow/skills/configure/phases/fleet-enrollment.md` | the machine-local onboarding decision | remove | Delivery choice (#1816), phase deleted by #1823 |
| `Question 12` apply confirmation (required) | `flow/skills/configure/phases/fleet-enrollment.md` | none | remove | Accept or cancel (#1816), phase deleted by #1823 |
| `Question 13` plan approval autonomy (required) | `flow/skills/configure/phases/autonomy-settings.md` | `interactive` | remove | Delivery choice (#1816), phase deleted by #1823 |
| `Question 14` automerge policy block (required) | `flow/skills/configure/phases/autonomy-settings.md` | skip, deny by default | remove | Delivery choice (#1816), phase deleted by #1823 |
| `Question 15` refinement autonomy (required) | `flow/skills/configure/phases/autonomy-settings.md` | recommended `lean` | remove | Delivery choice (#1816), phase deleted by #1823 |
| `Question 16` refinement confirmation (required) | `flow/skills/configure/phases/autonomy-settings.md` | apply immediately | remove | Documented default (#1807), phase deleted by #1823 |
| `Question 17` refinement merge grants (required) | `flow/skills/configure/phases/autonomy-settings.md` | off | remove | Documented default (#1807), phase deleted by #1823 |
| `Question 18` dispatch planning switch (conditional) | `flow/skills/configure/phases/fleet-enrollment.md` | keep current | remove | Explicit CLI verb only, phase deleted by #1823 |
| `Question 19` fleet automerge switch (conditional) | `flow/skills/configure/phases/fleet-enrollment.md` | keep current | remove | Explicit CLI verb only, phase deleted by #1823 |
| `Question 20` attended planning switch (conditional) | `flow/skills/configure/phases/fleet-enrollment.md` | keep current | remove | Explicit CLI verb only, phase deleted by #1823 |
| `Installer review screen` (required) | `install.sh` | up to eight kinds of option, shown on a terminal (see the entry-point table above) | remove | No questionnaire after #1822, verified by #1755 |
| `Autonomy setup mode` (required) | `watch/autonomy_cmd.go` | the recorded mode | keep | The delivery choice (#1816) |
| `Autonomy setup client` (required) | `watch/autonomy_cmd.go` | the recorded client, else `claude` | advanced | Flag only (#1898) |
| `Autonomy setup planning client` (required) | `watch/autonomy_cmd.go` | inherit | advanced | Flag only (#1898) |
| `Autonomy setup implementation client` (required) | `watch/autonomy_cmd.go` | inherit | advanced | Flag only (#1898) |
| `Autonomy setup repository capacity` (required) | `watch/autonomy_cmd.go` | the recorded capacity | advanced | Documented default (#1807, #1898) |
| `Autonomy setup apply confirmation` (required) | `watch/autonomy_cmd.go` | no | keep | Accept or cancel (#1816) |

### Target required prompts

The #1750 target. Both prompts are planned.

| Control | Owner | Default | Disposition | Replacement |
|---|---|---|---|---|
| `Delivery choice` | planned in `watch/internal/configure/` (#1816) | PR-only, eligible automerge needs deliberate consent | keep | None |
| `Accept or cancel` | planned in `watch/internal/configure/` (#1816) | cancel | keep | None |

## Duplicate removals

Each remaining duplicate is assigned to a child of #1750, to #1677 or to #1898, the
Followup of #1809 for the rows it deferred (the `--sandbox` run flag, the flag-only
autonomy client prompts and the documented capacity default). #1809 does the consumer
wiring itself. The configure entry points are retired in the order #1750 fixes:
relocate shared resources, trim router assertions, redirect stubs, move the schema,
redirect docs and runtime messages, then four deletion batches.

| Duplicate | Sites | Done by |
|---|---|---|
| Mode, client and capacity defaults repeated per consumer | `watch/autonomy_cmd.go`, `watch/internal/dispatch/config.go`, `watch/internal/localmode/policy.go`, `watch/internal/readiness/report.go`, `watch/internal/run/run.go` | #1809 |
| `--sandbox` as a no-op beside the sandbox default and the `--no-sandbox` opt-out | `watch/run_cmd.go`, host `sandbox` boolean | #1898 |
| Two default agent sources (`dispatch.defaultAgent`, host `defaultAgent`) and `--agent` | `watch/internal/dispatch/config.go`, `watch/internal/run/template.go` | #1809 |
| Autonomy and enrollment questions 11 to 20 that repeat host CLI verbs | `flow/skills/configure/phases/autonomy-settings.md`, `flow/skills/configure/phases/fleet-enrollment.md` | #1823 |
| Delta and project questions 1 to 3, delta resolution and `question-keys.json` | `flow/skills/configure/phases/detection-and-delta.md`, `flow/skills/configure/phases/project-questions.md`, `flow/skills/configure/question-keys.json` | #1824 |
| Sandbox, CI/CD, auto-compact and subagent questions, the config write, the ledger and the commit step | `flow/skills/configure/phases/runtime-ci-sandbox-questions.md`, `flow/skills/configure/phases/ci-dockerfile.md`, `flow/skills/configure/phases/write-config.md`, `flow/skills/configure/phases/commit-pr.md` | #1825 |
| Guidance, MCP, LSP, UI, board and detection | `flow/skills/configure/phases/guidance-settings.md`, `flow/skills/configure/phases/mcp-lsp-ui-questions.md`, `flow/skills/configure/phases/lazyboards.md`, `flow/skills/configure/scripts/detect-project.sh` | #1826 |
| The Claude and Codex configure entry points and the `--all` and `full` arguments | `flow/skills/configure/SKILL.md`, `flow/skills/configure/codex.md` | #1819 |
| The schema reference inside the skill | `flow/skills/configure/references/config-schema.md` | #1820 |
| User-facing setup docs that name the configure skill | `docs/getting-started.md`, `docs/autonomous-loop.md`, `flow/README.md`, `watch/README.md` | #1821 |
| Runtime and script setup messages that name the configure skill | `watch/internal/sandbox/launcher/fragmentdrift.go`, `flow/hooks/scripts/check-config-staleness.sh`, `flow/skills/maintain/scripts/check.sh` | #1822 |
| The installer review screen as a questionnaire | `install.sh` | #1822, verified by #1755 |
| Terminal backend selection beside the run default | `watch/run_cmd.go` (`--backend`) | #1677 |
| Remote Control requested by flag and by host key | `watch/run_cmd.go` (`--remote-control`, `--no-remote-control`), host `remoteControl.refine` and `remoteControl.implement` | #1677 |

`sandbox.enabled` and `.cenci/Dockerfile` are not duplicates and no row above removes
either. The key decides whether configure generates the file. The file's presence decides
which image the launcher uses. The [sandbox decision table](#sandbox-decision-table) lists
their combinations and removes no key.

## Deprecated and obsolete choices

Status is `shipped` when the behavior is in the code today, and `planned in #N` when a child
ticket will change it. Rollback for a repository change is reverting the configure PR.
Rollback for a host change is the existing off verb of that control, or restoring the host
config key. Product renames are in [migrating-to-cenci.md](migrating-to-cenci.md) and are
not restated here.

| Choice | Status | Migration | Rollback |
|---|---|---|---|
| `ticketSystem`, `prSystem`, `ticketPrefix`, `adoOrg`, `adoProject`, `adoRepo`, `profile` | shipped | Configure removes them during the merge, per the migration-removal list in the schema reference | Revert the configure PR |
| `sandboxEnabled`, stripped today | shipped | Configure removes it during the merge and does not map its value, so the value is lost. The earlier config file or git history is the only copy. The schema reference still says stripped until #1820 and #1807 land | Revert the configure PR, or restore the key from git history |
| `sandboxEnabled`, mapped to `sandbox.enabled` | planned in #1807 | After #1807 the resolver maps the legacy value to `sandbox.enabled`. An omitted `sandbox.enabled` cannot be told apart from a legacy `false`, so #1807 must define that case | The reverse mapping from `sandbox.enabled` back to `sandboxEnabled` is not available until #1807 ships |
| `sandbox.baseVersion` | shipped | Retired by #1115. Configure deletes it when it finds one, and the schema check tolerates a committed copy | Revert the configure PR, or re-add the key by hand: nothing reads it |
| `claudeMdLocation` | shipped | No longer written. It is not in the canonical schema and is left in place as an unknown key by the migration in [migrations.md](../flow/skills/configure/references/migrations.md). `flow/agents/context-gatherer.md` still lists it among its config facts | None needed: the key is left in place |
| The legacy `.claude/config.json` | shipped | Read as a fallback and migrated by the preview and apply script in [migrations.md](../flow/skills/configure/references/migrations.md). The file is never rewritten or deleted | Delete `.cenci/config.json` and keep using `.claude/config.json`, or revert the configure PR. #1826 replaces the migrations pointer with this page |
| `CLAUDE.md` adapters and `CLAUDE.local.md` | shipped | Configure writes `AGENTS.md` only, removes an inert adapter, keeps a substantive or fallback adapter, and never touches `CLAUDE.local.md` | Revert the configure PR, or opt in to the fallback adapter, see [claude-instruction-files.md](../flow/docs/claude-instruction-files.md) |
| Legacy `[agents.<role>]` tables in `.codex/config.toml` | shipped | Configure previews them with `flow/codex/clean-legacy-config.sh`, asks Remove (Recommended) or Keep unchanged, and removes only the exact legacy shape, deleting the file when only comments remain. Any other `[agents.*]` form is reported for review and left in place | Revert the configure PR |
| Legacy `settings.json` entries: the forms `Bash(git push --force:*)` and `Bash(git reset --hard:*)`, an older hook path, older permissions and the older Context7 scope | shipped | Configure heals them when it re-runs, per the legacy cleanup steps in `flow/skills/configure/phases/guidance-settings.md` | Reverting the configure PR also restores the older, narrower deny list and drops the base deny entries. Re-add them from `flow/skills/configure/references/settings-template.md` or re-run configure. Guard settings rendering moves to #1812 |
| `.claude/rules/lessons-learned*.md` and `.claude/rules/git-workflow.md` | shipped | Read as a legacy fallback and never deleted or migrated | None needed: nothing is changed |
| `dispatchEnroll` in a committed config | shipped | Historical entries are preserved in `configureOffered`. A new machine still gets the enrollment offer | None needed: nothing is changed |
| The legacy `dispatch.session` | shipped | Detected read-only and never back-filled. Set the per-repository `dispatch.repos[].session` instead | Remove the per-repository key to fall back to the old detection notice |
| A repository enrollment with no `dispatch.repos[].mode` (legacy mode) | shipped | Keeps its legacy behavior. Pick a mode through autonomy setup | Setup with the off mode, or the existing off verb |
| A bare `dispatch.daemonInterval` | shipped | It no longer starts the loop alone. Run the dispatch loop on verb or set `dispatch.loopEnabled` | Run the dispatch loop off verb |
| `automerge.mergeMethod` set to `merge` or `rebase` | shipped | Still read for compatibility, but only `squash` is executed and any other value is a logged hold | Set it back to `squash` or remove the key |
| The retired sandbox `--docker` flag | shipped | Nested Docker is the `sandbox.dind` key, which uses the sysbox runtime. It needs Docker, not Podman, with a registered sysbox runtime, and fails otherwise | Turn nested Docker off with `sandbox.dind` set to `false`. This does not restore the flag |
| The legacy sandbox launch scope outside a git repository, with its whole-checkouts mount and `--name` | shipped | Launch from inside a git repository to get the per-repository scope | Launch outside a repository to use the legacy scope again. That scope mounts every checkout under `~/Repos` writable, so prefer the per-repository scope, see `sandbox/README.md` |
| The legacy install one-liner | shipped | It re-execs through the verified installer, so no action is needed | None needed: it keeps working |
| The legacy lazyboards config | shipped | Uninstall removes the legacy lazyboards config and the managed copy, and keeps external installs | Rerun the installer with `--lazyboards`, which restores the binary only |
| The live host `config.json` on uninstall | shipped | Uninstall deletes `~/.config/cenci/config.json`, the live host config with the enrollments, modes, capacity and `automerge.enabled`. This is not a legacy file, and the installer does not restore it | Back the file up before uninstalling, or re-enroll through autonomy setup |
| The Claude and Codex configure entry points, current behavior | shipped | Both run the full interview | Not applicable |
| The Claude and Codex configure entry points, redirect stubs | planned in #1819 | Both entry points redirect to the configure command | Revert the #1819 PR to restore the interview |
| `--all` and `full`, current behavior | shipped | `--all` replays every question and `full` is the resolver-failure fallback | Not applicable |
| `--all` and `full`, retirement | planned in #1819 | The argument parsing goes with the entry points. The delta resolution it feeds is deleted by #1824 | Revert the #1819 and #1824 PRs |
| `configureOffered`, current behavior | shipped | The ledger records which question IDs were offered, so a delta run asks only new ones | Not applicable |
| `configureOffered`, retirement | planned in #1825 | The ledger is deleted with the write step. Existing ledgers stay in committed configs as unknown keys | Revert the #1825 PR |
| The marketplace and plugin pin | shipped | The installer resolves the latest release tag by default and pins the client marketplace and all three plugins to it. `CENCI_REF=main` or `--ref main` opts into unverified main | Rerun the installer without `--ref` and with `CENCI_REF` unset |
| The installer review screen as a questionnaire | planned in #1822 | The screen is removed and every option becomes a flag. #1755 verifies the removal | Revert the #1822 PR |

## Where the details live

| For… | Read… |
|---|---|
| Product renames and old names | [Migrating from agent-stack to cenci](migrating-to-cenci.md) |
| The repository config schema, field by field | [configure schema reference](../flow/skills/configure/references/config-schema.md) |
| Legacy config migration and board migration notes | [configure migrations](../flow/skills/configure/references/migrations.md) |
| Host configuration fields | [cenci-watch README — run configuration](../watch/README.md#configuration) and [dispatch and planning configuration](../watch/README.md#configuration-1) |
| Optional Herdr workers | [Controller registry and placement](../watch/README.md#run-agents-on-other-hosts). No workers by default. Only `cenci fleet` reads `fleet.json`. The operator supplies each name, Core ID, slot ceiling, agent list and checkout map. The installer and repository setup never create it. |
| The autonomy controls and their order | [The autonomous loop](autonomous-loop.md) |
| CLI grammar and environment-variable naming | [CLI conventions](cli-conventions.md) |
| Installing and the review screen | [Getting started](getting-started.md#review-your-setup) |
| Local health gates | [Health gates](health-gates.md) |
