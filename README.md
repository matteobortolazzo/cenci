# cenci

**Run coding agents safely. See when they need you. Automate delivery when you are ready.**

[![Claude Code](https://img.shields.io/badge/Claude_Code-supported-d97757?style=flat-square)](#claude-code-codex-and-opencode)
[![Codex](https://img.shields.io/badge/Codex-supported-10a37f?style=flat-square)](flow/docs/codex.md)
[![OpenCode](https://img.shields.io/badge/OpenCode-paused-grey?style=flat-square)](flow/docs/opencode.md)
[![Platforms](https://img.shields.io/badge/Linux_%C2%B7_macOS_%C2%B7_WSL2-supported-64748b?style=flat-square)](docs/getting-started.md)
[![License](https://img.shields.io/badge/license-MIT-8b5cf6?style=flat-square)](LICENSE)

cenci is one product with an adoption path: start by making agent sessions visible,
add repository-scoped isolation, and opt into a guarded GitHub issue-to-merge workflow
when the project is ready. Agents work at full permissions only inside the container;
you keep the authorization decisions that cross that boundary or merge code.

[Try it](#quickstart) · [See the workflow](#approve-decisions-not-commands) ·
[Read the security model](SECURITY.md) · [Browse the docs](#learn-more)

## Quickstart

On Linux, macOS, or WSL2, install git, curl, jq,
[cosign](https://docs.sigstore.dev/system_config/installation/), Docker or Podman,
and Claude Code or Codex. Then run one command:

```bash
curl -fsSL https://raw.githubusercontent.com/matteobortolazzo/cenci/main/install.sh | bash
```

The script verifies the latest release installer, then shows one setup screen for
your detected clients. Use **↑/↓** to move, **Space** to toggle options and **Enter**
to install. Press **q** to cancel before making changes. The installer puts
`cenci` and `cn` in `~/.local/bin`. Make sure that directory is on your `PATH`.

From a git repository:

```bash
cenci doctor   # check setup
cn             # launch Claude Code
cn xt          # launch Codex
```

Update with the same tool:

```bash
cenci update
```

Updates run without setup questions and show plugin versions by client. Use
`cenci update --build` to rebuild the sandbox image too. Restart your agent
session to load refreshed plugins. If an older installation cannot update itself,
rerun the install command above.

For the GitHub ticket-to-PR workflow, authenticate `gh`, launch Claude Code, and run
`/cenci:configure`, then `/cenci:refine 42` and `/cenci:implement 42`.
The full interactive workflow is currently Claude Code-only; Codex supports
isolation, monitoring, portable conventions, and PR babysitting.

[Prerequisites, manual verification, and troubleshooting →](docs/getting-started.md)

![cenci combines isolation, workflow, and attention into a safe path from issue to reviewed pull request](docs/assets/cenci-overview.svg)

## Choose your starting point

![Four cenci adoption profiles build from agent visibility to a guarded unattended delivery loop](docs/assets/cenci-profiles.svg)

| I want to… | Use | What that gives me |
|---|---|---|
| **Observe agents** | Watch | Board-free tmux and desktop status; lazyboards is optional |
| **Observe + isolate** | Watch + Sandbox | The same attention signals with only the current repository mounted into the agent container |
| **Take a ticket to a PR** | Watch + Sandbox + Flow | Refinement, planning, tested implementation, specialist review, and PR follow-through |
| **Run the full loop** | All three + autonomy switches | Dispatch, implementation, babysitting, and conditional automerge, with explicit policy and per-ticket grants |

The installer selects all three components by default. Its `--only` option accepts
a subset that includes `cenci-watch`. A regular update still reconciles all three.
Preserving each client's installed components is tracked in
[#1005](https://github.com/matteobortolazzo/cenci/issues/1005).

Those outcomes are built from three cooperating layers:

- **[Isolation](sandbox/README.md):** run the agent at full permissions inside a
  repository-scoped Docker or Podman container.
- **[Workflow](flow/README.md):** turn an issue into a tested, specialist-reviewed
  pull request, with human gates for the decisions that matter.
- **[Attention](watch/README.md):** see which sessions are running, done, idle, or
  waiting for you without watching every terminal.

Maintenance spans all three: `/cenci:maintain` audits and repairs workflow structure,
documentation, client adapters, and accumulated rules without requiring lazyboards.

## How the pieces work together

1. **Frame the work.** Start from a GitHub issue and refine its scope.
2. **Approve the handoff.** cenci saves the implementation plan in `.plans/`; that
   file preserves the decisions behind the run and makes it resumable.
3. **Deliver inside the boundary.** The implementation run creates a worktree, writes
   tests first, implements, refactors, runs specialist reviews, and opens the PR—all
   inside the repository-scoped container.
4. **Stay informed while it runs.** Native hooks publish live state to tmux and any
   enabled desktop surface, so attention is pulled only when the agent finishes or
   needs input.
5. **Follow through.** PR babysitting watches CI and review activity until merge while
   preserving approval gates for ambiguous fixes and reviewer feedback.

## See every session without watching every terminal

![Agent hooks send live session state to cenci, which updates tmux and optional desktop status surfaces](docs/assets/cenci-surfaces.svg)

cenci-watch marks each tmux window `▶` running, `!` needing input, or `✓` done.
Native Claude Code and Codex integrations update that state immediately;
the same signal can appear in Linux desktop bars and the macOS menu bar. No board is
required.

[Explore tmux, status commands, and desktop integrations →](watch/README.md)

If you already connect hosts with Herdr Core, [use `cenci fleet`](watch/README.md#run-agents-on-other-hosts)
to place a numbered refinement or implementation on a worker with a free
slot. Later stages of that ticket stay on the same checkout.

## Approve decisions, not commands

![cenci moves a ticket through human-gated refinement and planning, an autonomous engineering run, and PR follow-through](docs/assets/cenci-pipeline.svg)

You keep scope, tradeoffs, design choices, and plan approval. After that handoff,
cenci handles the worktree, tests, implementation, refactoring, specialist reviews,
rebase, and pull request. `/cenci:babysit` can then follow CI and review activity
through to merge while preserving the same human gates. The approved `.plans/` file
is a durable handoff, so the run can be resumed or dispatched without recreating the
decisions behind it. Normal `/cenci:implement` runs already automatically check
documentation and generated indexes affected by their own changes.

`/cenci:maintain` — audit and repair workflow, docs, client adapters, and accumulated
rules — is a separate, on-demand full-repo audit; it runs standalone and needs no
lazyboards setup.

[Explore the workflow and every skill →](flow/README.md)

## Full speed inside a deliberate boundary

![cenci-sandbox mounts the current repository into a deliberately small container boundary for a full-permission coding agent](docs/assets/cenci-sandbox-boundary.svg)

Claude Code runs with `--dangerously-skip-permissions` and Codex with
`--dangerously-bypass-approvals-and-sandbox`, but only inside the container. By
default, cenci mounts the current repository, not your whole host, and publishes no
inbound ports. This limits the host blast radius; you still trust what the agent
installs and runs inside that boundary.

[Understand the sandbox →](sandbox/README.md) ·
[Read its guarantees and limits →](SECURITY.md)

## Optional: use GitHub issues as the cockpit

![A lazyboards board driving cenci: live agent badges on cards, the dispatch panel, one-key refine and implement actions spawning running agents, and the agents overview](docs/assets/cenci-demo.gif)

cenci works from a plain terminal. If you prefer a board, optional lazyboards can
dispatch refinement and implementation with one keypress, show live agent state on
each card, and expose the same session overview. `cenci dispatch` can also pick up an
approved `Planned` ticket by policy. No board or LLM is required for the pickup step.

[Follow the board-orchestration recipe →](docs/orchestration.md) ·
[See the deterministic demo recipe →](demo.tape)

## Optional: go hands-off

![The guarded autonomy chain requires explicit planning, dispatch, repository policy, fleet, and per-ticket grants before conditional automerge](docs/assets/cenci-autonomous-loop.svg)

Independent controls enable plans that approve
themselves, dispatch that starts its own planning sessions, and `cenci babysit`
merging the PR once CI is green and review feedback is clear. Fully armed, the chain
runs refine → plan → implement → PR → merge → next ticket with no human touch between
refinement and merge.

Automatic planning and merging are off by default and independently reversible.
Refinement applies after its questions are settled; optional final review and
eligible per-ticket merge grants are separate configure choices. Merge grants are
off by default and still subject to the repository policy and supervisor checks.
The [roadmap](docs/roadmap.md) connects the Herdr Mobile pilot with the
[delivery reliability milestone](https://github.com/matteobortolazzo/cenci/milestone/23),
including verified publication, supervision and recovery after interruption.

[Read the autonomous loop guide →](docs/autonomous-loop.md)

## Claude Code, Codex, and OpenCode

| Client | Ready today |
|---|---|
| **Claude Code** | Full gated workflow, sandbox isolation, live monitoring, and PR babysitting |
| **Codex** | Sandbox isolation, live monitoring, portable conventions, and PR babysitting; native gated workflow in development |
| **OpenCode** | Temporarily disabled; implementation retained, development deferred until owner opt-in |

Claude Code and Codex can share one install, repository, and status surface. Workflow run,
dispatch, and babysit availability must follow executable client capabilities, not an
`agent:<name>` label.

OpenCode launch, workflow run, dispatch, babysit, and installation paths refuse while
paused. Existing resources remain visible for diagnosis, stopping, and cleanup.

[See current delivery status →](docs/roadmap.md) ·
[Read the Codex implementation guide →](flow/docs/codex.md) ·
[Read the OpenCode implementation guide →](flow/docs/opencode.md)

## Learn more

| I want to… | Read… |
|---|---|
| Install, update, or troubleshoot | [Getting started](docs/getting-started.md) |
| Understand the gated engineering workflow | [Workflow guide](flow/README.md) |
| Use tmux, status surfaces, dispatch, or the CLI | [Attention and CLI reference](watch/README.md) |
| Configure and maintain the container boundary | [Isolation guide](sandbox/README.md) and [security model](SECURITY.md) |
| Drive cenci from a GitHub board | [Orchestration recipe](docs/orchestration.md) |
| Let it plan, implement, and merge unattended | [The autonomous loop](docs/autonomous-loop.md) |
| Use isolation and attention without the workflow layer | [Selective adoption](docs/selective-adoption.md) |
| Check what is available or in development | [Roadmap](docs/roadmap.md) |
| Contribute | [Contributing guide](CONTRIBUTING.md) |
| Upgrade from agent-stack | [Migration guide](docs/migrating-to-cenci.md) |
| Manually verify an OpenCode end-to-end run | [OpenCode smoke matrix](docs/opencode-smoke-matrix.md) |

## License

MIT
