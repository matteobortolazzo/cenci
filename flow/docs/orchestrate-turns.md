# Core turn checks

The [coordinator guide](../skills/orchestrate/references/coordinate.md#answer-the-live-question)
defines which decisions can be delegated. The host checks a fresh Core
snapshot and the worker registration. A Claude Code worker uses a
[Stop hook with asyncRewake](https://code.claude.com/docs/en/hooks#limitations).
It receives a routine answer as a reminder in its own session. The reply
cannot approve a human-only step. A manual prompt supersedes the pending
question. A lost host response can be reconciled by reading `question`
again. A queued answer is evidence of publication only. Check the subsequent
worker action for consumption.

After pickup, `route.mjs attention <id> <handle> ...` checks the saved
workers using Core metadata. With `--wait <seconds>` before the pairs it
subscribes to [Core events](https://github.com/herdrdev/herdr-core/blob/v0.1.23/schema/README.md#events)
first, so a change during setup is visible.
Only affected workers need a closer look. A healthy working tab stays
out of the results and still occupies its slot. A blocked helper takes
priority over a working parent. A lost or replaced terminal needs
reconciliation. Neither the snapshot nor the wait reads screen content.

The coordinator reviews routine proposals against the user's scope. It
uses the launch grant for delegated refinement and verifies the recorded
plan digest for a Claude resume. A pending question, packet acknowledgement
or Core status grants no authority.

The inbox and single-use answer receipts live beside the private launch
records in `.plans/`. They include question and answer text, assignment
and session fingerprints, the Core turn and coordinator terminal when
available. Keep credentials and sensitive material out. As with other
checkout-local records, a writer with access to the shared filesystem can
modify them. Never use them to grant authority.

## Reproduce the transport checks

Run `python3 flow/tests/orchestrate-core-smoke.py` from the repository root.
It uses a disposable Git repository, an isolated Core session and a synthetic
program that reports Claude Code states via OSC 7501. It uses no account,
external repository, installed agent session or existing Core terminal.

On Core 0.1.23 the wait returned an empty list while the reporter was
working. A second wait woke before its deadline when the reporter
finished its turn with a question. The hook delivered the answer and
the reporter returned to idle after focus.

On Core 0.1.20 a fresh terminal was live at turn 0 with no status. Both the
visible-screen read and a read with 20 lines of history returned success
and empty text. The original intermittent failure did not reproduce. The
route now avoids scrolling and distinguishes the record, Core lookup,
identity comparison, Core read and failing post-read checks.

On turn 1 the synthetic program reported `done`. Core rejected
`send --if idle` with status mismatch (exit 10). The route queued a response
without sending any text to Core. The real hook returned the reply on stderr
with exit 2, the documented wake signal. The automated test drives the hook
command from `hooks/hooks.json`. Claude Code 2.1.358 also validated the plugin
manifest. Checking the wake with an authenticated service remains a separate test.

On turn 2 the test reporter requested terminal focus notifications. The
route attached a same-size viewer using Core's
[generation-1 API](https://github.com/herdrdev/herdr-core/blob/master/schema/README.md).
The program received a focus event, reported `idle` and the viewer detached.
The test double implements that client response. The route requires a real
client to report it independently before the normal guarded release procedure
can continue. An active viewer can take display control, so use this only
after verifying the owner has released the tab. A client that stays in
`done` still occupies its slot until a verified release.

Run `python3 flow/tests/milestone-client-smoke.py` for the interactive
client check. With Claude Code 2.1.358 and Herdr Core 0.1.20 the real
client reported `done`, received the answer through its own Stop hook
and included the exact reply in its second request. The model was local,
with no external account or tools. Focus alone left this client in `done`.
After an explicit worker handoff the release helper verified the prompt,
submitted the literal `/exit` and observed a finished terminal. The
test uses a private Core, a fixture status line and a simulated sandbox.

Core preserves its dialog and draft protections for normal sends. Its
status filter only accepts idle or working. The completed-turn release
therefore requires exclusive control during the gap between the last check
and submission. Never release a shared or ambiguous tab. Regular workflow
input still requires idle. The worker launch disables Claude suggestions
for that session so they cannot be mistaken for an unsent draft.

### Releasing a Claude planner

A coordinated Claude planner ends its [saved-plan report](../skills/implement/phases/phase-1-plan.md#coordinated-planning-handoff)
with `CENCI-RELEASE` when its work is complete and no question or task
remains in that session. Both coordinator clients can then
[release the tab](../skills/orchestrate/references/coordinate.md#recovery-and-release)
while the plan stays on hold. The helper allows up to two seconds for
the asynchronous Stop hook to publish its receipt, even if the inbox
still shows an earlier answered question. An unanswered question, changed
turn, missing proof or nonempty prompt blocks the send.

The coordinator must observe `finished` and independently verify the
authorized plan digest before starting a fresh Claude session. Codex
planning keeps its own approval and apply procedure.

## Completed Codex turns

Codex 0.180.0 stayed in `done` after focus on Core 0.1.20. Run
`python3 flow/tests/codex-focus-smoke.py` to exercise the delegated refiner's
[explicit reply and release](../skills/orchestrate/references/coordinate.md#completed-codex-turns).
The test uses the real interactive client and a private Core with a loopback
model. A fixture simulates GitHub and the worker's pickup and handoff calls.
With the same client on Core 0.1.23 the working tab stayed out of
`attention`. The two completed turns each returned `question`, one
routine reply started the second turn and release returned `handoff`
without manual focus. Core still protects drafts and
dialogs. Only use this procedure with exclusive control of the terminal.

## Reproduce milestone delivery

Run `bash flow/tests/milestone-delivery.test.sh` from the repository root.
It drives the installed entry points from the source tree against a disposable
repository. It transfers an attended checkpoint, repairs the template, checks
delegated pickup, restarts the coordinator and exercises publication, an
implementation question, review repair, CI repair, squash merge and pull.
The routing, checkpoint, hook, Git worktree, commits and fast-forward pull
are real. Fixtures stand in for GitHub, Core, the sandbox and the two agents.
The test checks the final bytes, launch sequence and mutation counts.

`bash flow/tests/milestone.test.sh` adds five occupied tabs, two concurrent
implementations, tighter limits, native blockers, conflicting paths,
revocation and competing coordinators. For a native Claude parser check
with a local model fixture, run
`CENCI_TEST_CLAUDE_CLIENT=1 bash flow/tests/orchestrate-herdr.test.sh`.
These checks do not establish that an authenticated agent completed a
milestone unattended.
