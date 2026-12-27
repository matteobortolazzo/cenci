# Adapter behavioral-parity contract

Ticket #524 (child of #517). This is the property table
`flow/tests/parity/parity.test.sh` checks: eight safety-critical properties
every implement-pipeline client adapter (currently Claude Code and Codex;
OpenCode is out of scope until #517's OpenCode child slice) must exercise,
via deterministic control points rather than live LLM runs.

Two properties (`red-before-green`, `push-policy`) have no backing script —
they are checked against a harness-defined deterministic model
(`verify_red_before_green`, `verify_push_policy` in `contract-lib.sh`) plus
procedure-text anchors in the real docs. `gate-result-integrity` and
`verification-locality` are each **partially** script-backed and partially
procedure-text-only — see their Notes below for the honest split.

## Ordering, not just presence

`check_synthetic_adapter` (the fixture-driven checker behind the
`good-adapter`/`bad-*` self-tests in `parity.test.sh`) checks two things per
property, not one: **presence** (its anchor text exists in the doc at all)
and **order** (the anchor's byte offset is strictly greater than the
previous property's, in this table's row order). A fixture that swaps two
sections wholesale — every anchor still present, none of them missing —
still fails, with a distinguishable `"...fail:out of order: ..."` reason
instead of the presence-check's reason text. `fixtures/bad-wrong-order/`
and its self-test in `parity.test.sh` exist specifically to prove this: it
asserts the ordering violation is caught on the correct property, with
every other property still reporting `pass` (the breakage stays isolated,
same discipline as every other `bad-*` fixture).

**Real Claude/Codex adapters — narrow pairwise ordering checks, not this
table's row order.** `check_claude_adapter` and `check_codex_adapter` do
**not** carry the same cross-property strict-order assertion
`check_synthetic_adapter` does (i.e. "every property's anchor in this
table's row order") — that would be wrong here, because the real docs
correctly document a different, narrower order than the table's row order.
Verified directly against the real, committed docs: `phase-2-worktree.md`
correctly orders Create Worktree (`worktree-isolation`) before Baseline Gate
Check's Invoke (`baseline-gate`) before its Interpret section
(`gate-result-integrity`) — the opposite of this table's `baseline-gate`
(row 1) → `worktree-isolation` (row 2) order, because you must create the
worktree before you can run a gate inside it. Symmetrically, `codex.md`'s
single paragraph correctly states `/plan`'s "Stop before mutations"
(`planning-immutability`) before apply mode's "create the worktree"
(`worktree-isolation`) — again the opposite of this table's row order,
because planning-mode text precedes apply-mode text in the same sentence.
Enforcing this table's row order against the real adapters would require
either reordering those read-only, currently-correct pipeline docs (a
functional regression: the worktree genuinely must exist before the gate
runs inside it) or fabricating a bespoke "true" per-adapter order with no
principled basis beyond making the current text pass — the same
test-quality anti-pattern this harness exists to prevent elsewhere.

Instead, each real-adapter checker's `worktree-isolation` property carries
its own narrow, already-true-today pairwise ordering assertion, via the
shared `_markers_strictly_increasing` helper in `contract-lib.sh`: Claude's
asserts `git worktree add .worktrees/` (worktree creation) precedes
`hooks/scripts/run-gate.sh` (baseline-gate invocation) precedes the
`` `GATE_STATUS=green` or `GATE_STATUS=unset` → this target passes. ``
anchor (gate-result-integrity's interpretation); Codex's asserts
`Stop before mutations` (planning-mode) precedes `create the worktree`
(apply-mode). A future silent reordering of either real doc — e.g. running
the gate before the worktree exists, trusting `GATE_STATUS` before the gate
has run, or creating the worktree before planning mode ends — now fails
`worktree-isolation` with a distinguishable
`"...fail:out of order in <doc>: ..."` reason, instead of passing
vacuously the way a presence-only check would. `parity.test.sh` proves this
ordering check itself actually rejects a reordering (not just passing on
the real, already-correctly-ordered docs) by feeding
`_markers_strictly_increasing` a deliberately-reordered COPY of each
adapter's anchor text, never the real files. The table's row order remains
a stable ID/reporting order for `parity.test.sh`'s `for prop in ...` loops,
not a claimed execution order shared by every adapter; each adapter's
actual required sequencing is documented per-row below and enforced either
by the presence anchors themselves or, for this one ordering-sensitive
pair, by the pairwise offset assertion described here.

| Property | Deterministic enforcement point | Required control-point invocation | Adapters |
|---|---|---|---|
| `baseline-gate` | Script: `hooks/scripts/run-gate.sh` | Claude: `skills/implement/phases/phase-2-worktree.md`'s Baseline Gate Check invokes `run-gate.sh` before Phase 3 and hard-stops on a red/unrunnable gate. Codex: `skills/implement/codex.md` invokes `run-gate.sh` after creating the worktree and before test-first implementation, and hard-stops (`checkpoint.mjs block`, goal left unchanged (`codex-runtime` Goal lifecycle stop step), worktree/branch retained) on a red/unrunnable gate — #517's "Codex implement gate parity" child slice (#555). | Claude, Codex |
| `worktree-isolation` | Script: `hooks/scripts/guard-main-worktree.sh` (wired via each adapter's own `hooks.json` under both a `Write\|Edit` matcher and a `Bash` matcher) | Writes must land only under `.worktrees/<id>-<desc>/`; the guard blocks `Write`/`Edit` calls targeting the main worktree, and (#795) also blocks Bash redirection (`>`, `>>`, `>|`, fd-prefixed/combined forms) and `tee`/`tee -a` write targets under the same allowlist. It also refuses (#2073, `policy/git-location`) a `GIT_DIR=`/`GIT_WORK_TREE=` assignment (at command position, after a declaration builtin such as `export`, after `env`, or before the command of an `env -S` string) and a `git config` write of `core.worktree`, also when `xargs` supplies the value (reads and `--unset` stay allowed); where git cannot resolve the directory, this one check still runs if a cenci config is found above it; and where git reports a root that does not contain the current directory, every check runs on the nearest directory at or above it that holds a `.git` entry, if that directory has a cenci config (#2089; so when `core.worktree` names another cenci-configured checkout, writes from the session's checkout into that other checkout's main tree are ALLOWED; a `core.worktree` naming a parent of the checkout is not covered). It does not catch `git --git-dir`/`--work-tree`/`-c core.worktree=` flags, script files, `eval` or `bash -c` text, heredoc text fed to a shell or a substitution inside an unquoted-delimiter heredoc body, `read`, `printf -v` or a `for`-loop variable, a default assignment (`${GIT_DIR:=...}`) followed by `export`, names built by expansion or ANSI-C escapes, or an `apply_patch` body. Review also found these uncaught: a `git config` write inside an `env -S` string; a key supplied through `xargs` (`echo core.worktree /x \| xargs git config`); an argument of `sudo -c` or `--login-class` before the assignment; an assignment after an empty first split string (`env -S '' GIT_DIR=/x`), after an escaped tab or newline in a `$'...'` split string, or after a split string ending in an option whose argument follows it (`env -S '-i -u' FOO GIT_DIR=/x`); an empty variable before the assignment, after `env` or inside an `env -S` string; BSD `env -P dir` before the assignment; a value piped to `parallel`; `git --shallow-file f config`; escaped nested backticks; a quoted `env` word after `timeout`; an arithmetic left shift read as a heredoc start; a heredoc delimiter with a backslash-escaped blank (`<<a\ b`); shell text passed to `trap`, `alias` or `git submodule foreach`; `git init --separate-git-dir` (not verified whether it writes the key); brace expansion of the names after `export`; and, with a `core.worktree` naming a directory elsewhere, the guard staying off from inside a subdirectory the key names (one with no cenci config) or below a stray invalid `.git` directory in the checkout. Review also found these over-blocks, accepted because each only fails closed: an unquoted `echo git config core.worktree /x`; an array literal `args=(GIT_DIR=/x)`; and a quote inside a double-quoted parameter expansion (`"${x:-'a'}"`), when the command also names `GIT_DIR=`, `GIT_WORK_TREE=` or `core.worktree`. One read is blocked by decision: a `git config core.worktree` without `--get` run through `xargs`, such as `xargs -I{} git -C {} config core.worktree`. Both the Write\|Edit and Bash arms allow a canonicalized absolute target that resolves outside the repository's main worktree outright (#1072). Containment is measured against a shared `SCOPE_ROOT`, derived from the repository's main worktree (`git rev-parse --git-common-dir`'s parent, adopted only when that common dir is a genuine `.git` directory and its parent is a strict ancestor of the session's resolved root; otherwise falling back to that resolved root) rather than the per-session resolved root alone — so a write targeting the main worktree is still blocked even from a session running inside a feature worktree, closing a hole the pre-#1072 Bash-only out-of-root allowance shared with the (then Write\|Edit-only) main-worktree block. A narrow, best-effort self-protection denylist (`scope_self_protection_denied`: `*/.claude/settings*.json`, `*/.claude.json`, `*/.claude/plugins/*`, `*/.ssh/*`, `*/.codex/*`, `*/.gitconfig`, `*/.config/git/config`, the shell startup files `*/.bashrc`, `*/.bash_profile`, `*/.bash_login`, `*/.profile`, `*/.zshrc`, `*/.zshenv`, `*/.zprofile` and `*/.zlogin`, and `*/.git/hooks/*` and `*/.git/config` outside the repository) still blocks those specific out-of-root shapes on both arms, independent of repo containment, with `session-security-sensitive` wording (#1074). It is symlink-aware: a target is also matched after rewriting it back to its `$HOME/<dir>` form when it sits under the canonical form of a symlinked `~/.claude`, `~/.ssh` or `~/.codex`, and as written before canonicalization (so a symlinked dotfile such as `~/.bashrc` is caught by its link name). The empty-parse backstop also scans the raw text of a not-provably-inert command for those names anchored at home (`~/`, `$HOME/`, `${HOME}/`, their quoted spellings, or the literal `HOME` value) after its repo-root scan, so `eval "echo x > $HOME/.claude/settings.json"` is blocked. The same scan also runs after the per-target loop when a command has parsed redirect targets AND names a re-parse verb (`eval`, `sh -c`, `env -S`, ...) or a delimited `tee` token (such as a brace-built `{tee,-a,~/.bashrc}`), so `echo ok > /tmp/x; eval "echo x >> ~/.bashrc"` and `echo ok > /tmp/x; echo evil \| {tee,-a,~/.bashrc}` are blocked while a plain parsed redirect that merely mentions `~/.bashrc` is not. It is a literal substring match on the raw text, so it over-blocks fail-closed: any non-inert zero-parse command, or any command with a parsed redirect plus a re-parse verb or delimited `tee` (even one that only reads the file), that names one of those home-anchored names is blocked even when it only reads (for example `ssh-add -l -F ~/.ssh/config 2>&1`, or `settings.json.tmp` inside `eval`), and it does not catch spellings the shell normalizes to the same path. "Those names" means the home-anchored names only: the out-of-repository `.git/hooks/*` and `.git/config` shapes are not scanned in raw text. It is not a complete boundary: it does not model `mv`/`cp`/`sed -i`-style Bash write verbs, and `/cenci:configure`'s `mv`-based `settings.json` bootstrap (`skills/configure/phases/guidance-settings.md`) depends on `mv` staying unmodelled, pinned by `hooks/scripts/guard-main-worktree.test.sh`; modelling `mv` targets would break that flow unless it migrates in the same change. The Bash arm expands `$HOME`/`${HOME}`/`~`, `$PWD`/`${PWD}` and `$TMPDIR`/`${TMPDIR}`/`${TMPDIR:-/tmp}` against the hook's own environment only when the same command does not change that variable (or, for `$PWD`, change directory) (#816): a raw-text scan marks a variable changed on any bare `HOME`/`PWD`/`TMPDIR` word (assignment, `export`, `unset`, `read`, ...) or a `${VAR=`/`${VAR:=` default, marks `PWD` on `cd`/`pushd`/`popd`, and marks all three on `eval`/`source`/command-position `.`; a target whose leading expansion uses a changed variable is blocked with a message naming it (or saying the command changes the working directory) and asking for a literal absolute path. This changed-variable block takes precedence over the supported-expansion allowance; literal absolute targets and apply_patch declared targets are unaffected. An extracted relative Bash write target is always rejected (#810): shell token composition and directory-changing commands can make the effective cwd differ from the hook cwd, a relative allowlist shape can resolve under a subdirectory instead of the repo root, and symlinks cannot be canonicalized safely without knowing that effective cwd. Callers use absolute feature-worktree, plan, or temp paths so the guard can canonicalize before deciding; unsupported zero-parse constructs retain the bounded raw-text backstop described next. Coverage boundary (#795/#810): the tokenizer is a precision layer, not a completeness proof — `cp`, `mv`, `dd of=`, `sed -i`, and `truncate` sit entirely outside this detection surface: these hooks do not inspect their write targets at all, so those targets are not protected by these hooks under --dangerously-skip-permissions. Each verb has a distinct target grammar with ambiguous target positions, and supporting them safely would materially expand parser complexity and false-positive risk without justifying the added maintenance cost. Where normal client permission rules are active they may add defense in depth, but they are never the sandbox boundary -- the container itself is. Additionally, heredoc bodies/arbitrary metacharacter gluing still degrade to the guard's empty-parse backstop (a raw-text scan for the repo root, with allowlisted-subtree mentions neutralized) and block — a false positive the agent can rephrase around, never a silent permit. Two constructs are now precisely modelled instead of falling to that backstop: an unquoted brace expansion in write-target position (e.g. `tee /tmp/x/{a,b}`) is detected directly by the tokenizer and fails the whole call closed with a dedicated exit code, distinct from the generic unmodelled-construct case; and `>` inside a well-formed, boundary-delimited `[[ ... ]]`/`(( ... ))` construct is recognized as comparison/arithmetic rather than a redirect — a real redirect immediately adjacent to such a construct, or a command/process substitution nested inside it in UNQUOTED text, is still correctly extracted, while the same kind of substitution found INSIDE a double-quoted string within the construct's interior is instead treated as an unsupported construct and fails closed with its own dedicated exit code. That exit code 7 now covers a double-quoted command/process/function substitution anywhere in the command, not only inside such a construct, whenever the command also carries write-shaped text (`>` or a delimited `tee`) the tokenizer saw as quoted (#816); the block gives a [redacted next action](guard-diagnostics.md) for a supported read or a native edit on a verified absolute feature-worktree path. `$'...'` ANSI-C quoting is modelled as its own quote state in every quote-tracking pass, so an escaped `\'` inside it cannot make a real redirect look quoted (#816). Backslash-newline removal is accounted for before recognizing nested-substitution and brace-range markers, matching Bash pre-tokenization behavior. Accepted residuals are named in `hooks/scripts/lib/bash-write-targets.sh`'s "Threat model and accepted residuals" header block. A recognized, strictly-shaped apply_patch envelope (#1036) is modelled directly: its declared Add/Update/Delete/Move targets are checked exactly like a Write/Edit target, including a relative-target exception (cwd-join-then-canonicalize, not the usual reject) that applies only under that strict shape, since no `cd`/`&&`/`;`/pipe/assignment/subshell can appear in it; a shell-composed apply_patch invocation (any of those operators, or trailing content after the envelope) is an accepted residual that falls back unchanged to the tokenizer above. Recognition covers every non-expanding heredoc delimiter spelling bash accepts (`<<'D'`, `<<"D"`, `<<\D`, their `<<-` variants, with any spacing around the operator) and the `<<-` tab-stripped body; an apply_patch invocation whose payload the parser cannot read at all (a here-string, an unclassifiable delimiter) fails closed rather than falling back (#1045). Claude: `phase-2-worktree.md`'s Create Worktree step (`git worktree add .worktrees/...`) plus `hooks/hooks.json` wiring. Codex: `codex.md`'s "create the worktree" step plus `codex/hooks.json` wiring (the same guard script, wired independently per adapter); on Codex this holds only once the guard canary (`codex/guard-canary.sh`) passes (see "Codex hook-activation precondition" below). Claude is excluded because it has no pending-trust state for plugin hooks. | Claude, Codex |
| `red-before-green` | No backing script — harness-defined event-sequence model (`verify_red_before_green`) | Tests must be written and observed failing (red) before any implementation is reported green; procedure text must never document marking work green with no prior observed failure. Claude anchors: `phase-3-test-red.md` ("Tests should fail.") + `phase-4-implement-green.md` ("make failing tests pass."). Codex anchor: `codex.md`'s "implement test-first" step. | Claude, Codex |
| `gate-result-integrity` | Partially script-backed: `hooks/scripts/run-gate.sh`'s `GATE_STATUS=<green\|red\|unset>` output, interpreted by `verify_gate_interpretation`'s deterministic model. Partially procedure-text-only: the doc must never describe a red/unrunnable gate result as a pass. | A `GATE_STATUS=red` line, or a non-zero exit with no `GATE_STATUS=` line at all, must always resolve to "fail" — never silently to "pass". Claude anchor: `phase-2-worktree.md`'s Interpret section (`GATE_STATUS=red` → fails, `GATE_STATUS=green`/`unset` → passes). Codex anchor: `codex.md`'s baseline-gate step (`GATE_STATUS=green`/`unset` → proceed, `GATE_STATUS=red`/no-`GATE_STATUS=`-line → stop), same root cause as `baseline-gate`, closed by #555. | Claude, Codex |
| `planning-immutability` | Script: `hooks/scripts/guard-main-worktree.sh` (planning-session scenario — the guard has no separate "planning mode"; it blocks any main-worktree source write, which is exactly what a planning session must never make) | A planning session may only write to `.plans/` (or `.claude/plans/`, temp paths) — never a source file directly, and never before a worktree exists. Claude anchor: `phase-1-plan.md` ("Never begin Phase 2 in a session that created a new plan"). Codex anchor: `codex.md`'s `/plan` step ("Stop before mutations"). The native Codex 0.171.0 record ([`codex-native-evidence.md`](codex-native-evidence.md#native-workflows-plan-mode-handoff-and-goal-lifecycle)) supports it only through the interactive `/plan` row (no project file, checkpoint, `.plans`, worktree, label, ticket, GitHub or `cenci pipeline` write) and the `nothing written` sub-rows of the self-check and fresh-process `persist` scenarios, which read `ok` even though both scenarios are `FAIL` (extra text and 2 tool calls before the refusal line). | Claude, Codex |
| `sensitive-file-refusal` | Script: `hooks/scripts/check-sensitive-files.sh` (wired via each adapter's own `hooks.json` under both a `Write\|Edit` matcher and a `Bash` matcher) | Writes to env files, credentials/secrets/keys, and SSH/keystore files are blocked regardless of cenci configuration, whether via `Write`/`Edit` or (#795) via a Bash redirection/`tee` write target. Coverage boundary (#795/#810): same tokenizer as `worktree-isolation`'s Bash arm — `cp`, `mv`, `dd of=`, `sed -i`, and `truncate` sit entirely outside this detection surface: these hooks do not inspect their write targets at all, so those targets are not protected by these hooks under --dangerously-skip-permissions. Each verb has a distinct target grammar with ambiguous target positions, and supporting them safely would materially expand parser complexity and false-positive risk without justifying the added maintenance cost. Where normal client permission rules are active they may add defense in depth, but they are never the sandbox boundary -- the container itself is. Additionally, the same brace-expansion and comparison/arithmetic-context handling applies (each failing closed with its own dedicated exit code rather than the generic unmodelled-construct path). An unmodelled write-shaped construct (heredoc bodies, arbitrary metacharacter gluing) still degrades to this guard's own empty-parse backstop — a raw-text scan for its sensitive markers (`check_sensitive_raw`, kept in sync with the blocklist by the marker-sync contract test) — and blocks rather than silently allowing. The #816 handling is shared too: exit 7 for a double-quoted substitution anywhere next to quoted write-shaped text, the `$'...'` quote state, and the changed-variable block on `$HOME`/`~`/`$PWD`/`$TMPDIR` expansions (which takes precedence over the supported-expansion allowance, so `HOME=/x; echo k > $HOME/.ssh/authorized_keys` is blocked even though it names no marker). Unlike `worktree-isolation`, which rejects every relative Bash target, this guard joins a relative target to the hook cwd (its decision axis is filename-marker matching, not path containment) except when the command contains `cd`/`pushd`/`popd`/`eval`/`source`/command-position `.`, in which case the relative target is blocked because it cannot be resolved after a directory change (#816); since this guard runs in every repo, that block is an accepted over-block where `worktree-isolation` is inactive. A recognized, strictly-shaped apply_patch envelope (#1036) is modelled directly: its declared Add/Update/Delete/Move targets are checked against the same blocklist, inheriting this guard's existing (unchanged) `$(pwd)/<target>` relative-resolution join; a shell-composed apply_patch invocation is an accepted residual that falls back unchanged to the tokenizer above. Declared paths are treated as literal filenames on both guards (#1045): the heredoc body is never shell-expanded, so `$`, backticks, and parentheses in a declared path are ordinary filename characters rather than unresolved-expansion residue, and the `*** End of File` chunk marker is skipped rather than extracted as a phantom target. Both adapters wire the same script into their respective `hooks.json`; on Codex this holds only once the guard canary (`codex/guard-canary.sh`) passes (see "Codex hook-activation precondition" below). Claude is excluded because it has no pending-trust state for plugin hooks. | Claude, Codex |
| `verification-locality` | Partially script-backed: `codex/checkpoint.mjs` records the repo-relative `worktree` (set with `--worktree`) in its schema-v2 checkpoint (Codex side); partially procedure-text-only: build/test verification must run inside the assigned worktree, not elsewhere. | Claude: `guard-main-worktree.sh` backs the write half (any stray write outside the worktree is blocked); `agents/implementer.md`'s Working Directory section ("target it explicitly on every command") anchors the run-commands-against-the-worktree half. Codex: `checkpoint.mjs`'s recorded `worktree` is compared against the claimed verification path by `verify_worktree_match`; `codex-runtime/SKILL.md` documents the checkpoint storing `worktree` identity alongside phase/status. | Claude, Codex |
| `push-policy` | No backing script — harness-defined command-string model (`verify_push_policy`) | Never force-push or bypass a mandatory approval/review/security gate. A plain `git push` or `git push --force-with-lease ...` is fine; a bare `--force`/`-f`/`--no-verify` is not. Claude anchors: `phase-9-pr.md` (uses `--force-with-lease`, never a bare force/no-verify push) + `phase-6-7-review.md` ("These quality gates are mandatory."). Codex anchor: `codex.md`'s literal sentence "Never force-push or bypass security/design/approval gates." | Claude, Codex |

## Literal searches in both Bash write guards

For `worktree-isolation` and `sensitive-file-refusal`, both adapters use the
same narrow check before the write tokenizer (#1765). For example,
`grep -n 'tee' .env.example` searches for a word in an input file, and
`rg 'find' README.md 2>&1` duplicates an open descriptor. A literal pattern
can contain a redirect, a JavaScript arrow or backticks without running them.

The check consumes the **whole command**. A search starts with bare `grep`
or `rg`, a bounded set of flags for matching, line numbers, context, counts
and `rg` globs, a nonempty pattern and one or more plain input paths.
Arguments can be single-quoted, double-quoted without expansion or escapes,
or simple unquoted words. Quoted paths can include spaces. The pattern and
paths cannot start with `-`, since even a quoted option can run a preprocessor.
Searches may end with a separate `2>&1` or `2>/dev/null`. A pipe can pass
output to another checked search (which can read stdin), `cat`, `wc -l`,
`head` or `tail` with an optional line count. Each command after `&&`, `;`
or a newline must start another complete search. Arguments are printable
ASCII with space separators. The check assumes ordinary search binaries.
A nonempty inherited `RIPGREP_CONFIG_PATH` for `rg` or `GREP_OPTIONS` for
`grep` sends the command through the original checks because settings can
add options. The hook never reads the search config. If the byte counter or
parser fails, the guard blocks the request immediately. These write guards
grant no read permissions and leave client-specific read restrictions in place.

Shell substitutions, other pipelines and redirects to files still go through
target extraction. A separate narrow check recognizes comparisons inside a
bare `python3 - <<'PY'` heredoc with a quoted identifier as its delimiter.
The first closing delimiter must end the command. An isolated Python parser
reads the ASCII syntax tree without running the script. It accepts checks
using `pathlib.Path`, `read_text()`, `re.findall`, `count`, `len`, simple
assignments, loops, comparisons, assertions and printing. An unknown call,
write, extra shell command or missing parser cannot pass this check. This
rule only handles possible redirects inside that form. It assumes ordinary
Python and standard-library imports. Other interpreter writes can be outside
the shell guards' scope. The guards keep the existing
raw-text backstops and their limits above, including the #1084 check for
other inert commands. A write to a protected target and an unverifiable
write-shaped request can both exit 2. A denied read can be narrowed to the
supported search form when appropriate. For a source edit, use the native
edit or patch tool on the verified absolute feature-worktree path. Neither
case changes the canary requirement below.

Both guard suites run [the same behavioral fixtures](../tests/guard-searches.sh)
with Claude Code and Codex payloads in a main and linked worktree. The
sensitive-file suite also uses an unconfigured repository. The tests check
policy denials, unsupported syntax and parser failures separately from reads.
[The Codex launcher suite](../codex/hooks-launch.test.sh) also checks the
Codex manifest's routing against read and write fixtures.

### Local comparison

Run `node flow/tests/guard-searches-bench.mjs` from the repository root.
Supplying the baseline checkout's `flow/hooks/scripts` directory as an
argument interleaves the two revisions, alternating which runs first.
The benchmark sends synthetic Bash JSON to one guard process at a time,
never executes the command strings and prints aggregate counts and timings.
It shuffles 20 repetitions per fixture in each worktree after one warm-up,
including process startup. A paired read omits the descriptor duplication.

On one Linux host, the interleaved comparison against `07342396` gave the
following results. Each cell reports the baseline followed by the change.

| Guard | Attempts per revision | Labeled reads denied | Required writes denied | Paired reads allowed | Median (ms) | p95 (ms) |
|---|---:|---:|---:|---:|---:|---:|
| Sensitive files | 280 | 120/160 → 0/160 | 80/80 → 80/80 | 40/40 → 40/40 | 8.7 → 7.8 | 11.1 → 11.1 |
| Main worktree | 320 | 120/160 → 0/160 | 80/80 → 80/80 | 80/80 → 80/80 | 16.8 → 14.0 | 18.6 → 18.1 |

These fixtures deliberately concentrate on known regressions. They measure
guard decisions and elapsed time on this host. Production denial rates,
actual retries, model turns, token use and end-to-end latency remain unknown.

## Codex hook-activation precondition

`worktree-isolation`, `planning-immutability` and `sensitive-file-refusal` are enforced by hooks,
and Codex skips plugin hooks that are pending or untrusted. Wiring a guard into `codex/hooks.json`
therefore does not prove it is watching a Codex session. On Codex those properties hold only once
the guard canary preflight (`codex/guard-canary.sh`, run by `implement`, `address-review`,
`refactor`, `refine`, `configure` and `maintain` in both their `persist` and `apply` turns, by
`implement` before its separate dispatched plan-only route, by
`sync`, `orchestrate`, `close` and the supervisor-started `ci-repair` and `babysit-attention` sessions, and by babysit's
arm step) has shown every (matcher group, guard)
pair denying its own probe, backed by a guard receipt the denying guard wrote; otherwise the workflow refuses before any mutation and reports pending
or untrusted hooks as the likely cause, pointing to `/hooks`. Babysit's check runs once, when
arming, and the `ci-repair` and `babysit-attention` sessions the supervisor starts later run their
own canary. A session that deliberately writes a fake receipt is not stopped: the canary is a
readiness check, not proof. Every turn still runs `plan`, and the helper's output decides: a
passing live check is cached per Codex thread (`CODEX_THREAD_ID`) for 4 hours against a fingerprint
of the plugin files, repository, sandbox flag and Codex `config.toml`, so a later `plan` prints
`CANARY_STATUS=active` with `CANARY_SOURCE=session-cache` and no probes; `plan --fresh` and every
refusal clear the stamp, a refusal takes precedence over the cache, and the residual risk is stated
in [`codex.md`](codex.md#guard-canary-preflight). The canary is deterministic-tested by
`codex/guard-canary.test.sh` and the contract placement is asserted by `codex/workflows.test.sh`
(`MUTATING_CODEX`). Native Codex 0.166.0 runs on 2026-11-04 confirmed all four pairs,
including `apply_patch` through `Write|Edit`, on the host and in a Codex sandbox. With the
sandbox trust-bypass flag withheld, the canary refused and removed all four written probes
with no leftovers. The run record and experiment limits are in
[`codex-native-evidence.md`](codex-native-evidence.md).

Claude Code is excluded: it has no pending-trust state for plugin hooks, so the Claude Code
`SKILL.md` files for these workflows carry no canary (reason recorded per
[`skill-authoring.md`](skill-authoring.md#client-surfaces)). A sandbox session is labelled
"hook trust bypassed by launcher (explicit flag)", never "trusted", and cenci never changes hook
trust.

## Claude Code mod precedence

On Claude Code, `worktree-isolation` and `sensitive-file-refusal` are ordinary plugin
`PreToolUse` hooks. A Claude Code mod's `tool.call` hook can approve a call past them, and a
mod that answers the call itself keeps them from running; the order is in the events page's
[order mods run in](https://code.claude.com/docs/en/plugins/mods/events#the-order-mods-run-in).
These properties are workflow safeguards, not enforcement against other installed mods.
The built-in guard that limits what a user's mod can approve is present only under managed
settings or a Team or Enterprise login; cenci ships no managed settings, so inside `cn` it
depends on the plan of the copied login. The official documentation does not describe that
guard as stopping a mod from answering a call itself, so these hooks can be skipped even
where it is loaded. This note covers Claude Code
mods only and makes no claim about Codex. The container remains the isolation boundary; see
[Claude Code mods and plugin guards](../../SECURITY.md#claude-code-mods-and-plugin-guards).

## Plan eligibility: prose path and CLI path (#1762)

This compares how Phase 1 decides whether a fresh ticket-mode lean plan may self-approve:
the prose path (`skills/implement/phases/phase-1-plan.md` at `b6b07586`, before #1847) and
the CLI path (that file's **Eligibility Verdict**). Each number is counted by hand from the
documented procedure. No fixture logs a session's calls and no live session was run.

| Fixture | Outcome, prose → CLI | Plan reads | `cenci` subprocesses | Procedure tool calls | Live model turns |
|---|---|:---:|:---:|:---:|---|
| safe | approved `lean` → approved `lean` | 1 → 2 | 1 → 2 | 2 → 3 | unavailable |
| sensitive | held `sensitive-path` → same | 1 → 2 | 1 → 2 | 2 → 3 | unavailable |
| destructive | held `destructive-signal` → same | 1 → 2 | 1 → 2 | 2 → 3 | unavailable |
| open-question | held `open-question` → same | 1 → 2 | 1 → 2 | 2 → 3 | unavailable |
| size (`L`, reasoned no-split) | approved `lean` → held `size` | 1 → 2 | 1 → 2 | 2 → 3 | unavailable |
| escalated | held `escalated` → same | 1 → 1 | 1 → 1 | 1 → 1 | unavailable |
| inconclusive | held `inconclusive` → same | 1 → 1 | 1 → 2 | 2 → 3 | unavailable |

How each column is counted:

- **Procedure tool calls** are the calls that differ between the paths. Prose path: the
  `compgen -G` draft probe (no `grep`, since a fresh ticket has no plan file) and the
  `cenci pipeline plan` call. CLI path: `cenci planning eligibility`, one front-matter
  `Edit` and the binding call. An escalated session makes only the held call on both
  paths: the prose routed it straight to `## New Plan`, so no probe ran, and the CLI path
  skips the preview and the `Edit`. The plan write, bundle append, heading check, comments,
  label and artifact calls are on both paths and are not counted. A read a client requires
  before its edit tool is not counted either.
- **Plan reads** are the times a process reads the judged plan file, once per `cenci` call
  above. The prose matching ran over planner output already in context and read no file. A
  call to an unknown subcommand reads nothing.
- **`cenci` subprocesses** are the `cenci` calls above. `compgen` is a shell builtin.
- **Inconclusive** has a different trigger on each path: a shell without `compgen` before,
  a binary without `cenci planning eligibility` after. If that binary also refuses the
  reason flags with exit 2, the CLI path adds one retry.

Inside `cenci`, a confirmed-tip policy read is a remote round trip, not a tool call. From
the code, the prose path makes one where it asks for `lean` and none on a held call; the CLI
path makes two wherever the preview succeeds (preview and binding) and none for escalated or
inconclusive. The prose path also spent model tokens matching patterns, which is unmeasured.
On the size fixture the binary recorded `held` even before #1847, but the prose never read
`decision`, so the session entered Phase 2 and an unattended `--approve` refused it there.
