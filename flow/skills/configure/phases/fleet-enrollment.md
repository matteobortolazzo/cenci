# Fleet Enrollment and Fleet Autonomy Controls

Read this file on every configure run (see `### Step Map` in `SKILL.md`). Handle host onboarding before the repo autonomy questions, then return for the independent fleet controls.

### Fleet Dispatch Enrollment

**Container guard (runs first).** Use `detection.inContainer`. In a sandbox print
`host-only: run cenci autonomy setup on the host` and skip this section. Run no host config commands there.
For an already-enrolled checkout, show this example to select Codex planning and
Claude Code implementation: `cenci autonomy setup --plan-agent codex --implement-agent claude --yes`.

On each host run execute `cenci autonomy status --json` from the checkout. The command can return a report even when a readiness probe fails. Pass a valid report to `jq -er --argjson all false -f "${CLAUDE_PLUGIN_ROOT}/skills/configure/scripts/onboarding-offer.jq"` on stdin, using `true` for `--all`. If status or the filter yields no usable decision, report the error and continue configure. An older binary needs a host update.

11. On `offer`, use `AskUserQuestion` for this machine's mode (off, PR-only, eligible automerge), base client (Claude Code by default) and positive integer repo capacity, or an explicit decline. A new machine gets the offer even with a legacy committed `dispatchEnroll` entry. A configured enrollment missing its session is offered repair. Respect a recorded decline on a delta run. On `skip`, continue to the repo questions. Explain that `/cenci:configure --all` reopens client selection for an enrolled checkout.
    - Independently offer a planning client and an implementation client. Report the effective clients from `planAgent` and `implementAgent` in the status JSON before asking. For each stage offer "Keep current (Recommended)", "Codex" (`codex`), "Claude Code" (`claude`) and "Use base client" (`inherit`). Explain that Codex implementation requires an updated workflow plugin and worker CLI plus a matching authorization for the saved plan. A base-only Codex enrollment remains held. A stage override lifts that hold for dispatch and babysit, subject to the selected mode and all other gates. On a new enrollment, keeping means no override. Choosing another client never grants automerge permission or changes planning policy. If the status report lacks either field, skip the stage questions and explain that they require a host update.

12. Summarize the selections and their host effects with `AskUserQuestion` before applying. With explicit confirmation, run `cenci autonomy setup --mode <mode> --agent <agent> --capacity <n> --yes` with the selected enumerated values, appending `--plan-agent <client>` and `--implement-agent <client>` for explicit stage choices only. If only stage choices changed on an enrolled checkout and no repair is needed, pass only those stage flags and `--yes` so mode and capacity are preserved. For each stage, omit its flag on Keep and pass `inherit` to clear the override. If nothing changed and no setup or repair is needed, do not run setup. Record an explicit decline through `cenci autonomy setup --decline`. If setup fails, report its applied and pending steps. Never mark a failed setup configured. Machine choices, session names, checkout paths and offer history stay out of the configure PR. Preserve any historical entries already in `configureOffered`.

### Fleet Autonomy Controls

Questions 18 to 20 are asked after `phases/autonomy-settings.md` (questions 13 to 17), so the question order stays 10, 11/12, 13–17, 18–20. They are user-level host choices, not repo config.

18–20. **Fleet autonomy controls**: independently offer `dispatch.planRefined`,
    `automerge.enabled`, and `planning.attended` via `AskUserQuestion`, only for IDs in
    `delta.ask` on a delta run (all three on `--all`, first run, or fallback full run). These keyless IDs track offers in
    `configureOffered`; existing repo `planning`, `automerge`, or `refinement` keys
    and ledger entries never suppress them. Each question offers "Keep current
    (Recommended)", "On", and "Off"; a first run with no known state defaults to keep.
    Explain each scope: automatic dispatch planning, hands-off fleet merging, and the
    machine's interactive planning override. Never infer one answer from another.
    On the host, probe each current value separately through `cenci dispatch plan-refined
    status`, `cenci automerge status`, and `cenci planning attended status --json`;
    report probe failures without inventing a current value. Collect keep/on/off
    answers separately; explicit on/off is still available if a probe fails.

    **Container guard and apply timing.** Use Scripted Detection's existing container
    guard from Fleet Dispatch Enrollment. In a sandbox, collect the desired choices
    alongside the repo choices, but run no fleet status or mutation commands and never
    read or write `~/.config/cenci/config.json`. Print each concrete host command for
    an explicit on/off answer: `cenci dispatch plan-refined on` or `off`,
    `cenci automerge on` or `off`, `cenci planning attended on` or `off`. Tell the user
    to run them on the host; never claim deferred fleet choices were applied. Deferred
    choices are not stamped in the ledger, so they remain available on a later run.
    On the host, apply explicit answers only after configuration choices are gathered,
    one standalone CLI call per selected setting; never edit the host config directly.
    Record a fleet ID only after its CLI call succeeds or an explicit keep choice;
    a failed CLI call is reported and not recorded, and never blocks the repo config
    write. Its setting may already have persisted before a later status query failed:
    report the outcome as unknown or potentially partially applied, never unchanged.
    Re-probe through the matching status command when possible, report only what it
    verifies, and leave the failed call's ledger ID unstamped.
    Fleet controls never land as repo config fields. No host mutations run in Codex
    Plan mode; carry answers through the approved-plan artifact and execute during apply only.

**Next step.** Report the actual results of the fleet choices above and any deferred
host commands. The independent fleet-side verbs are:
- `cenci dispatch plan-refined on|off|status` to let dispatch pick up unattended planning
  once `planning.autonomy` is `lean` on the confirmed remote default branch.
- `cenci automerge on|off|status` to arm the fleet-wide automerge kill switch once a
  policy block exists.
- `refinement.autonomy` is read from the local checkout and has no fleet verb.
- See `docs/autonomous-loop.md` for the full walkthrough of the switches.
