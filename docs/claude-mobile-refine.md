# Refine in Claude from the board

Pick a story in the `New` column of the Lazyboards board, start its attended refinement, and answer the questions from the Claude app on your phone. The board action runs `cenci run refine {number} --agent claude --remote-control` in a terminal. The CLI contract, the four result states and the JSON form are in [Refine from the Claude app](../watch/README.md#refine-from-the-claude-app) and [Reopening an existing run](../watch/README.md#reopening-an-existing-run). The board recipe is in [Orchestration](orchestration.md). An attended implement run can use the same handoff: see [Implementing from the Claude app](#implementing-from-the-claude-app).

`cenci run` launches on Herdr Core and needs no tmux installation on the host. If tmux work from an earlier setup may still hold the story, the launch is refused: see [Refused for legacy tmux work](#refused-for-legacy-tmux-work).

The action is named `Refine in Claude` and bound to `M`. The existing `R` (Refine) action keeps its command, `cenci run refine {number}`, and works for either agent; it requests Remote Control only on a host that opts in (see [Making `R` request Remote Control](#making-r-request-remote-control)). The configured `defaultAgent` (in `$XDG_CONFIG_HOME/cenci/config.json`) may be Codex: `M` still starts Claude, because the command passes `--agent claude` and `--remote-control` is Claude-only.

Never paste a Remote Control session link, a QR code or any login material into a ticket, a pull request, a chat or a log. This guide needs none of them and never shows one.

## One-time setup

Do these once, on the host that holds your Claude login.

1. **claude.ai login.** Log in to Claude with a claude.ai account. A login without Remote Control eligibility (an API key, an ineligible plan, the organization toggle off) still starts the local interview with Remote Control off. See [Falling back to the terminal](#falling-back-to-the-terminal).
2. **Remote Control consent and folder trust.** Claude asks for both natively, in the local terminal, the first time it starts a Remote Control session in a folder. Accept them there. cenci adds no permission flag and removes none.
3. **Claude app notification permission.** On the phone, allow notifications for the Claude app so a question waiting for you can reach a locked phone.
4. **`lazyboards trust`.** Lazyboards strips every shell action from a board file it does not trust. After `/cenci:configure` adds the `M` action, or after any other change to `.lazyboards.yml`, first review the file's `type: shell` actions and `cleanup:` (for example with `git diff` or `git log -p -- .lazyboards.yml`), because a repo-local board file is attacker-controlled for a cloned repository, then run `lazyboards trust` once. Until you do, the file is untrusted: the `M` key does nothing and the compact menu does not list `Refine in Claude`, like every other shell action.

The checkout lazyboards runs in must have a GitHub `origin` remote. The in-app session name comes from it.

## Starting a story

1. Open the board in the repository's checkout and select a card in the `New` column.
2. On a wide terminal press `M`. In the compact phone layout open the action menu and choose `Refine in Claude` under Custom actions.
3. The action opens a terminal and runs the command there. When it finishes it prints `Press Enter to return to the board` and waits. Press Enter. The action exits with `cenci run`'s own exit status, so a failure still shows as lazyboards' one-line error after you press Enter.

Cards in Refined, Planned and In Review do not offer `Refine in Claude`. Only `New` does.

## Reading the result

The terminal shows one of these before the Enter prompt:

- **Launched.** The run started. stderr carries `remote-control: requested as "<owner>/<repo> #<n>"` and the prompt line. This says Remote Control was requested, not that a phone connected: Claude's own `/rc active` indicator in the session terminal is the truth. Exit status 0.
- **`active: <owner>/<repo> #<n>` or `starting: <owner>/<repo> #<n>`.** A run for this story already exists, or is about to be proven working. Nothing new was launched. A `reopen:` line names the session in the Claude app and the terminal. On Herdr that is the terminal to open in Herdr Mobile and the `herdr-core attach <address>` command, and on `--backend tmux` the `tmux ... attach` command. Exit status 0. A run started without Remote Control has no Claude app session, so the line reads `active: <terminal name>` or `starting: <terminal name>` and `reopen:` names only the terminal.
- **`unknown: <reason>`** (printed after the prefix "cenci run:"). cenci cannot prove the state of the run and kept its record, so a terminal may or may not exist. A `recovery:` line says what to do: close the terminal named `<n>-refine`, or wait for the backend that could not be read, then press `M` again. When a launch was refused after its terminal opened (the reservation was no longer held when the launch was confirmed), the terminal is still running but no record tracks it, and the `recovery:` line says to close it before pressing `M` again. A Herdr reservation held because its launcher died cannot be cleared by closing or waiting: follow [Recovering a held reservation](../watch/docs/herdr-run-identity.md#recovering-a-held-reservation). Exit status 1.

A run config (`$XDG_CONFIG_HOME/cenci/config.json`) that sets `"sandbox": false` is refused with a line that starts with "cenci run:" and says `not supported without the sandbox`, and exit status 2. A checkout with no GitHub `origin` shows the refusal line, exits 1 and creates no window.

### Refused for legacy tmux work

This is an `unknown:` result (exit status 1) that starts nothing and changes nothing. Its `recovery:` line says which of these applies:

- **A dispatch worker holds the story.** Let it finish or close its window, run `cenci dispatch --reconcile`, then press `M` again. If tmux is gone, follow [Draining legacy tmux runs](../watch/README.md#draining-legacy-tmux-runs).
- **An earlier tmux run may still be live.** Let it finish or close its tmux window, then press `M` again. If tmux is gone, follow [Draining legacy tmux runs](../watch/README.md#draining-legacy-tmux-runs).
- **A babysit supervisor with a tmux target watches a PR that closes the story.** Let the PR finish, or run `cenci babysit stop <pr>`, then press `M` again. A repair worker it already started still holds the story (next item).
- **A babysit repair worker may be working on the story.** Let it finish or close its window, run `cenci dispatch --reconcile`, then press `M` again.
- **Babysit state cannot be read.** Run `cenci babysit list`. When the line names a PR, confirm no supervisor is running for it before you fix or remove its state. Otherwise fix what the list reports. Then press `M` again.
- **The dispatch capacity ledger cannot be read.** Run `cenci dispatch status` for the cause, follow the manual recovery under [Shared worker limit and the admission ledger](../watch/README.md#shared-worker-limit-and-the-admission-ledger), then press `M` again.

A recorded babysit state directory that no longer exists does not refuse the launch, and a supervisor there is not seen. To list the records and delete a stale one, follow [Draining legacy tmux runs](../watch/README.md#draining-legacy-tmux-runs).

## Finding the session in the Claude app

Open the Claude app on the phone and go to the Code list. Select the session named `<owner>/<repo> #<n>`, for example `acme/widgets #42`. Two repositories that both refine story 42 get different names.

cenci does not capture a native link today, so selecting the name in the list is the only way in from the app.

## Answering

The interview is the normal `/cenci:refine` session, so its questions arrive in the app as they do in a terminal.

- **A choice.** Tap one of the offered options.
- **Free text.** Type the answer and send it.

Phone and terminal share one conversation. Both answers go to the same interview, and you can answer from either.

## Reopening and returning to a pending interview

The session keeps running in the sandbox when you switch apps or close the Claude app. To get back:

- Select the same `<owner>/<repo> #<n>` session in the app's Code list.
- Or rerun `M` on the story from a terminal. An already running interview is not started twice: the action prints `active: ...` and its `reopen:` line.

When the card leaves `New` while the interview is still waiting for an answer, the board no longer offers `M` for it. The window is not closed under you: `cleanup`'s `cenci close` refuses a running or awaiting-input window. Reopen the interview from the app by name, or rerun `M` from a terminal for its `reopen:` line (from a terminal, because the card no longer shows the action on the board).

## Falling back to the terminal

If remote access drops, or the login is not eligible for Remote Control, the interview is still running locally. Copy the attach command from the `reopen:` line (`herdr-core attach <address>` on Herdr, the `tmux ... attach` command with `--backend tmux`) and run it on the host to answer in the same terminal. A login without Remote Control eligibility still starts the local interview; only the phone handoff is missing.

A phone disconnect is invisible to cenci. While the run is alive the result stays `active`. Check Claude's `/remote-control` status in the session terminal.

## Reopen an ordinary refinement from Herdr Mobile

A refinement started without Remote Control (plain `cenci run refine <n>` with the key off, `--no-remote-control`, or a launch that declined the request) has no Claude app session, and none is needed. It runs in a Herdr Core terminal, and running the same command again gets you back into it instead of starting a second interview. On Herdr every numbered `refine` and `implement` launch in a GitHub repository is tracked this way.

Run `cenci run refine <n>` again from a terminal. It prints a state line and a `reopen:` line:

```
active: 42-refine-d782c874
reopen: open the terminal "42-refine-d782c874" at t3 in Herdr Mobile (Inbox or Search), or attach the terminal: herdr-core attach t3
```

Open the terminal named in the `reopen:` line in Herdr Mobile, from the Inbox or by searching for its name, and answer there. On the host, `herdr-core attach <address>` reaches the same terminal. A Remote Control run adds `open "<owner>/<repo> #<n>" in the Claude app, or` in front of the same text.

What the state line means:

- **`active`.** The run is working: Herdr Core still has the recorded terminal, its process is unchanged and the agent process carries the run's launch ID. Nothing was launched and no ticket outcome was read. Closing the phone viewer leaves it `active`. Exit status 0.
- **`starting`.** The run is reserved or launched but not proven working yet. Nothing new was launched. Until its terminal address is recorded, the `reopen:` line gives only `open the terminal "<name>" in Herdr Mobile (Inbox or Search)`, with no attach command. Exit status 0.
- **`unknown`.** cenci cannot prove the state (Core unreachable, the address now names another terminal, the Core instance changed, or a host launch with no process evidence). Nothing is launched and the record is kept, so a second interview cannot start. The `recovery:` line on stderr says which terminal to close or to wait for, then run the command again. When the run's own terminal has finished but its exit is not proven, that line says to run the command again and, if it is still `unknown`, to remove the finished terminal with `herdr-core rm <address>`. A reservation whose launcher died is held until no process carries its launch ID, and the line then points to [Recovering a held reservation](../watch/docs/herdr-run-identity.md#recovering-a-held-reservation). Exit status 1.

A new terminal starts once the old one is gone or finished and every process of its launch is proven gone.

The same facts are available as one JSON object with `cenci run refine <n> --json` (`requestedBy` is `none` and `sessionName` is empty for an ordinary run, even when the call that found it passed `--remote-control`, and `verdict` says what the evidence proves). See [Reopening an existing run](../watch/README.md#reopening-an-existing-run). The first launch spawns one terminal and a reopen of an active run spawns none; see [first launch vs reopen](claude-pilot-evidence.md#first-launch-vs-reopen).

- **`R` shows no result lines yet.** The board's `R` action has no terminal of its own, so its `launched`, `active:`, `starting:` and `reopen:` lines are discarded until #1747. Pressing `R` twice still creates one terminal. Use `M`, or run the command in a terminal, to see the lines.
- **`M` after an ordinary `R`.** `M` on a run started by an ordinary `R` prints only the Herdr terminal to open, because that run has no Claude app session. `M` does not turn Remote Control on for it. This does not cover a run already live when you upgrade. Its record has no requester, so `M` on an ordinary run started before the upgrade still names a Claude app session that does not exist, until that run ends.

## Making `R` request Remote Control

`M` always asks for Remote Control. To make plain `cenci run refine <n>`, and so the board's `R`, ask for it too, set the opt-in in the host run config (`$XDG_CONFIG_HOME/cenci/config.json`):

```json
{ "remoteControl": { "refine": true } }
```

Absent or `false` means off, which is today's behavior. The object also accepts an `implement` key, which `cenci run implement <n>` reads the same way (see [Implementing from the Claude app](#implementing-from-the-claude-app)). A malformed value, such as `"remoteControl": true`, makes `cenci run` fail with `parsing config <path>` and launch nothing. Only `cenci run` reads the keys. Dispatch, babysit, other workflows and `cenci remote` ignore them.

- **Same launch as `M`.** With the key on and an eligible launch (agent `claude`, the sandbox, an attended run, a numeric ticket, the built-in refine template, a GitHub `origin`), `R` launches with the same `<owner>/<repo> #<n>` session name `M` uses, and a second press starts nothing while that run is `active` or `starting` (see the last point for where its `reopen:` line shows). `R` runs the host's `defaultAgent`: with Codex it starts a plain run (see the next point), so use `M` to get Claude.
- **A launch that cannot request it still runs.** With the key on, an ineligible launch (Codex, `--unattended`, no sandbox, a non-numeric ticket, a config that overrides the Claude refine template or `sandboxCommand`, an inherited `CENCI_ATTENDED` other than `1`, or no GitHub `origin`) starts without Remote Control, writes no Remote Control record (on Herdr it is still tracked like any ordinary launch, see [Reopen an ordinary refinement from Herdr Mobile](#reopen-an-ordinary-refinement-from-herdr-mobile)) and prints one stderr line, `remote-control: off: <reason>`. The exit status is the plain run's. An explicit `--remote-control` stays strict: an unsupported combination exits 2 and a missing `origin` exits 1, whatever the key says.
- **`--no-remote-control`** (refine and implement only) turns the request off for one run when the matching key is on. Combined with `--remote-control` it exits 2 with one usage line saying `--remote-control` conflicts with `--no-remote-control`.
- **Where the request came from.** `--dry-run` prints `remote-control source: flag`, `config` or `off` after the unchanged `remote-control: requested as ...` line. With `--json`, the result object carries `requestedBy` (`flag`, `config`, or `none` for a tracked run that requested no Remote Control); for a run found through its record it names who requested that run, not this call.
- **`R` shows no result lines.** The key makes `R` request Remote Control, but `R` has no terminal, so the `launched`, `active:` and `starting:` lines, the `reopen:` line and any `remote-control: off:` line are discarded. Use `M`, or run `cenci run refine <n>` in a terminal, to see them. The session still appears by name in the Claude app.

The source line, the `off:` line and `requestedBy` carry only the session name, the source and the reason, never a session link or login material. The README has the full contract: [Refine from the Claude app](../watch/README.md#refine-from-the-claude-app).

## Implementing from the Claude app

An attended implement run can use the phone handoff too. Run it from the repository's checkout, in a terminal, on the host that holds your Claude login:

```bash
cenci run implement 42 --agent claude --remote-control
```

The one-time setup above applies unchanged. The launch is the same sandboxed interactive Claude session that plain `cenci run implement 42` starts, plus Claude's native Remote Control flag.

- **Session name and run name.** The session appears in the Claude app's Code list as `<owner>/<repo> #<n> implement`, for example `acme/widgets #42 implement`. The tmux window or new [Herdr Desktop tab](../watch/README.md#runs-started-from-a-herdr-app-terminal-open-as-a-tab) uses `42-implement`. Herdr Mobile and the reopen command use the repository-specific Core terminal name, such as `42-implement-d782c874`. The refine session `acme/widgets #42` and the implement session never share a name.
- **Questions arrive in the session.** A Remote Control implement launch forwards `CENCI_ATTENDED=1`, so planning asks its questions in the session and stops for plan review, even when the host's `planning.attended` is `0`. Answer from the phone or the terminal: both share one conversation. Only a Remote Control implement launch sets it. A refine launch, with or without Remote Control, and an implement launch without Remote Control leave `CENCI_ATTENDED` unset.
- **On for the whole run.** Remote Control is set once in the launch command and stays on until the run ends. There is no mid-run toggle, and cenci does not switch it off after plan approval.
- **A separate run from the refine run.** The implement run has its own record and names. A running refine of story 42 does not block an implement of story 42, and the reverse, and neither launch reports the other as `active` or `starting`. A repeat of `cenci run implement 42 --agent claude --remote-control` while its own run is `active` or `starting` starts nothing and prints the `reopen:` line, as for refine. The result states, the `--json` object (its `runner` and `workflow` are `implement`) and the recovery steps are in [Reopening an existing run](../watch/README.md#reopening-an-existing-run).
- **Make plain `cenci run implement` request it.** Set `remoteControl.implement` in the host run config. Absent or `false` means off:

  ```json
  { "remoteControl": { "implement": true } }
  ```

  It behaves like `remoteControl.refine`: an ineligible launch still runs without Remote Control and prints one `remote-control: off: <reason>` line, `--no-remote-control` turns it off for one run, an explicit `--remote-control` stays strict, and `--unattended --remote-control` exits 2. A config file that overrides `agents.claude.workflows.implement` or `agents.claude.sandboxCommand` makes the launch ineligible. `--dry-run` prints `remote-control source: flag`, `config` or `off` for implement too.
- **Dispatch and babysit never get it.** A dispatched or babysat session gets no Remote Control and no `CENCI_ATTENDED=1`, whatever the key says, and what an unattended run does with a stop question is unchanged. A dispatched `stopQuestions: "pane"` session is not reachable through Remote Control.
- **Why the board has no implement action.** The board's `I` action already runs `cenci run implement {number}`, so with `remoteControl.implement` on it requests Remote Control with no new binding. Like `R`, it is a plain shell action with no terminal of its own, so its result lines are discarded: run the command in a terminal to see `reopen:`. The session still appears by name in the Claude app.

No session link, QR code or login material is printed or stored by an implement launch either.

## When the issue is written

Refine writes the agreed criteria to the GitHub issue body and adds the `Refined` label as follows:

- **`refinement.confirmBeforeApply` false or missing.** Right after the questions and validation finish.
- **`refinement.confirmBeforeApply` true.** Only after you answer the final Confirm. Until then the issue and its labels are unchanged.

Refresh the board afterwards to see the card in the Refined column.
