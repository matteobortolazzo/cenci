# Release hygiene — repo-settings runbook (Part 2 of #150)

This is the maintainer runbook for **Part 2** of
[#150](https://github.com/matteobortolazzo/cenci/issues/150) — the repo-settings
half that can't be expressed as a file in a PR. Part 1 (this PR) ships the docs/config
half: `SECURITY.md`, `CONTRIBUTING.md`, issue/PR templates, and `.github/dependabot.yml`.
Run Part 2 manually, once, after Part 1 merges.

Commands below use `gh api` and assume you're authenticated as the repo owner. Replace
`{owner}/{repo}` with `matteobortolazzo/cenci` where a concrete example is useful;
elsewhere the placeholder form is used since these commands are otherwise generic.

## 1. Repo topics

Note: this repo's own `.claude/settings.json` denies `gh api -X PUT`, so run this
outside a permission-enforcing Claude Code session (e.g. plain `gh` in a regular
terminal).

```bash
gh api -X PUT repos/matteobortolazzo/cenci/topics \
  -H "Accept: application/vnd.github+json" \
  -f names[]=claude-code \
  -f names[]=codex \
  -f names[]=ai-agents \
  -f names[]=docker \
  -f names[]=podman \
  -f names[]=tmux \
  -f names[]=developer-tools \
  -f names[]=claude-plugins
```

## 2. Auto-merge and delete-branch-on-merge

`allow_auto_merge` is a hard prerequisite for #149's `deps-bump.yml` auto-merge flow —
sequence this before that flow goes live.

```bash
gh api -X PATCH repos/{owner}/{repo} \
  -f allow_auto_merge=true \
  -f delete_branch_on_merge=true
```

## 3. Private vulnerability reporting

Enables the reporting channel that `SECURITY.md` references as "preferred, once
enabled."

Note: this repo's own `.claude/settings.json` denies `gh api -X PUT`, so run this
outside a permission-enforcing Claude Code session (e.g. plain `gh` in a regular
terminal).

```bash
gh api -X PUT repos/{owner}/{repo}/private-vulnerability-reporting \
  -H "Accept: application/vnd.github+json"
```

After this succeeds, update `SECURITY.md`'s reporting section to name GitHub private
vulnerability reporting as the preferred channel (email remains a valid fallback).

## 4. Branch protection ruleset on `main`

Require PRs (0 required approvals — solo maintainer), block force pushes and branch
deletion. **This must bypass the GitHub Actions app**, or every automated
version-bump/release commit (a direct push to `main`) and the deps-bump auto-merge break
silently.

> **MUST VERIFY before applying**: the GitHub Actions app's integration id below (`15368`)
> is the id used at the time this runbook was written. Confirm it's still correct for
> this installation before creating the ruleset — a wrong id creates a ruleset that
> *looks* like it has a bypass but doesn't, and the first version-bump push after
> merging will fail with no obvious warning until you check the Actions log (step 5).
> Look it up with:
> ```bash
> gh api repos/{owner}/{repo}/installations 2>/dev/null || true
> # or, from an existing successful bot commit/run, cross-check the actor:
> gh api repos/{owner}/{repo}/actions/runs --jq '.workflow_runs[0].actor'
> ```

```bash
gh api -X POST repos/matteobortolazzo/cenci/rulesets \
  -H "Accept: application/vnd.github+json" \
  -f name="main" \
  -f target="branch" \
  -f enforcement="active" \
  -f 'conditions[ref_name][include][]=~DEFAULT_BRANCH' \
  -f 'conditions[ref_name][exclude][]=' \
  -f 'rules[][type]=pull_request' \
  -F 'rules[][parameters][required_approving_review_count]=0' \
  -f 'rules[][type]=deletion' \
  -f 'rules[][type]=non_fast_forward' \
  -f 'bypass_actors[][actor_id]=15368' \
  -f 'bypass_actors[][actor_type]=Integration' \
  -f 'bypass_actors[][bypass_mode]=always'
```

(Adjust the JSON shape as needed — `gh api` field flattening for nested arrays can be
finicky; a raw JSON body via `--input -` is a reasonable alternative if the flattened
form above is rejected. Verify the created ruleset's `bypass_actors` in the response
before moving on.)

> **CODEOWNERS interaction:** [`.github/CODEOWNERS`](../.github/CODEOWNERS) assigns
> `@matteobortolazzo` as owner of the least-privilege gate script
> (`check-workflow-permissions.sh`) and its test. That file is
> **informational-only** until this ruleset adds a `require_code_owner_review`
> rule — GitHub does not let a PR author approve their own PR, so enabling it
> today would block the sole collaborator's own merges to those two files.
> Add `require_code_owner_review` here only once a second collaborator exists.
> CODEOWNERS path drift (entries pointing at files that no longer exist) is
> caught on every push/PR by the `check-codeowners` job in `workflow-lint.yml`.

## 5. Mandatory post-ruleset verification

**Not optional.** A misconfigured bypass actor silently blocks every future automated
release commit — the version-bump workflows push directly to `main`, and if the
ruleset's PR-required rule applies to them, that push fails.

After creating the ruleset:

1. Merge (or wait for) the next PR that touches a plugin path (`flow/**`,
   `watch/**`, or `sandbox/**`).
2. Open the Actions tab and find the resulting `*-version-bump.yml` run (e.g.
   `flow — Version Bump`).
3. Confirm the run **succeeds end-to-end** — specifically the `git push` step that lands
   the `chore(release): <plugin>/vX.Y.Z` commit on `main`, and (for watch) the
   follow-on `watch-release.yml` dispatch.
4. If the push fails with a branch-protection error, the bypass actor is misconfigured —
   fix the ruleset's `bypass_actors` entry immediately, before any other plugin-touching
   PR merges.

Only consider Part 2 complete once this verification step has passed on a real merge.

## 6. Mandatory post-merge verification of reusable version-bump permissions (#193)

**Not optional.** #193 removed the elevating `permissions:` block from the reusable
`plugin-version-bump.yml` workflow (it now inherits whatever permissions the caller job
grants) and reverted `flow-version-bump.yml` / `sandbox-version-bump.yml` to
`contents: write` only, dropping the `actions: write` stopgap. This is only fully proven
on a real plugin-touching push — a misconfigured caller permission would silently break
the next release the same way it did before #189/#190/#192.

After this fix merges to `main`:

1. Wait for the next real push that touches a plugin path (`flow/**`,
   `watch/**`, or `sandbox/**`).
2. Open the Actions tab and find the resulting `*-version-bump.yml` run.
3. Confirm the run **succeeds end-to-end** with no `startup_failure` — specifically:
   - `flow` / `cenci-sandbox`: the run starts and the `git push` step lands the
     `chore(release): <plugin>/vX.Y.Z` commit on `main`, under a `contents: write`-only
     token.
   - `watch`: the run succeeds under `contents: write` + `actions: write`, tags the
     release, and dispatches `watch-release.yml` via `gh workflow run`.
4. Confirm the release-commit skip guard still works: on the push that follows the
   `chore(release): <plugin>/v...` commit, the version-bump workflow's HEAD check exits
   early (no recursive bump).
5. If any run fails validation before a job starts (`startup_failure`), a caller is
   missing a required permission — check it against `.github/scripts/check-workflow-permissions.sh`'s
   rules and fix the caller's `permissions:` block.

Only consider #193 complete once this verification step has passed on a real merge for
at least one plugin.

## 7. Mandatory post-merge verification: build provenance (#593)

**Not optional.** #593 added an `actions/attest-build-provenance` step to
`watch-release.yml` (gated by the new `id-token: write` / `attestations: write`
permissions), publishing a SLSA build provenance attestation covering all release
tarballs. This can only be proven end-to-end on a real release — the workflow needs
a genuine OIDC token minted on a tag/dispatch run, which isn't available inside a PR.

After the next `watch` release lands:

1. Download one of the release tarballs, e.g.
   `gh release download watch/v<ver> -p 'cenci_<ver>_linux_amd64.tar.gz'`.
2. Run `gh attestation verify cenci_<ver>_linux_amd64.tar.gz --owner matteobortolazzo`
   (or `--repo matteobortolazzo/cenci` for a tighter, repo-scoped check).
3. Confirm the command reports a verified provenance attestation tying the tarball to
   the `watch-release.yml` run and commit that built it.
4. If verification fails, check that the `Attest build provenance for release
   tarballs` step actually ran and succeeded in that release's workflow run, and that
   the workflow's `permissions:` block still grants `id-token: write` and
   `attestations: write`.

Only consider #593 complete once this verification step has passed on a real release.

## 8. Mandatory post-merge verification: installer release trust (#626, #736, #1947)

**Not optional, but no longer the only guard.** #626 hardened `install.sh`'s
release-pin path to require `cosign verify-blob` against a `watch-release.yml`-signed
`install.sh.bundle` before executing any release-pinned installer bytes. AC8 of #626
asked for this to be proven end-to-end on a real release — the workflow needs a
genuine OIDC token minted on a tag/dispatch run, which isn't available inside a PR —
but that manual check evidently never ran: every automated release is actually
published via `workflow_dispatch --ref main` (from `plugin-version-bump.yml`), whose
Fulcio certificate binds `refs/heads/main`, not the release tag. The
`--certificate-identity-regexp` pinned by #626 only ever matched the tag-push identity
(`refs/tags/watch/v<version>`), so `install.sh`'s own verification — and this runbook's
manual check, had anyone run it against an automated release — would have failed
closed on every automated `watch` release since #626 landed. #736 fixed the regexp to
accept both canonical identities (tag push and dispatch-from-main) and, since a manual
runbook step is easy to forget or skip, also added an automated
"Verify the published installer signature" step to `watch-release.yml` itself: it
re-downloads the just-published `install.sh`/`install.sh.bundle` and runs the same
`cosign verify-blob` check in CI, failing the release job if it doesn't verify. That
step is now the primary guard against this class of regression; the manual steps
below are a backstop for validating the released artifact by hand, not the only check.

After the next `watch` release lands:

1. Confirm the release workflow run's own "Verify the published installer signature"
   step passed — that's the automated version of everything below, and it runs on
   every release, not just when someone remembers this runbook.
2. Download the published installer asset and its bundle, e.g.:
   ```bash
   curl -fsSL -o install.sh https://github.com/matteobortolazzo/cenci/releases/download/watch/v<ver>/install.sh
   curl -fsSL -o install.sh.bundle https://github.com/matteobortolazzo/cenci/releases/download/watch/v<ver>/install.sh.bundle
   ```
3. Verify with `cosign` against the pinned identity, the same command
   `verify_installer_asset()` in `install.sh` runs internally:
   ```bash
   cosign verify-blob --bundle install.sh.bundle \
     --certificate-identity-regexp '^https://github\.com/matteobortolazzo/cenci/\.github/workflows/watch-release\.yml@refs/(heads/main|tags/watch/v[0-9]+\.[0-9]+\.[0-9]+)$' \
     --certificate-oidc-issuer 'https://token.actions.githubusercontent.com' \
     install.sh
   ```
4. Confirm `cosign` reports a verified signature tying `install.sh` to the
   `watch-release.yml` run and whichever trigger (tag push or dispatch-from-main)
   built it.
5. Run the verified script (`bash install.sh`) and confirm it executes normally —
   proving sign → publish → download → verify → execute end to end.
6. If verification fails, check that the "sign install.sh" step actually ran and
   uploaded both `install.sh` and `install.sh.bundle` as release assets in that
   release's workflow run, and that the workflow's `permissions:` block still grants
   `id-token: write`.

Only consider #626's AC8 complete once this verification step has passed on a real
release.

### Delivery model: library modules beside `install.sh` (#1947)

**Decision.** Single-file delivery of `install.sh` is **not** a hard requirement.
Pieces of the installer may live in `install/lib/<name>.sh` modules. `load_install_libs`
loads the ordered list `INSTALL_LIB_MODULES` in `install.sh` (#1978, #1979), in this order:

| Module | Defines |
|---|---|
| `output` | the line printers `say`, `ok`, `detail_ok`, `warn` and `fail` |
| `client-detect` | `detect_clients`, `have_supported_client`, `codex_may_replace_hooks`, `codex_scan_processes`, `codex_term_listed`, `codex_listed_ancestor`, `require_idle_codex` and `preflight_codex_hooks` |
| `tmux-defaults` | the managed tmux defaults copy: `tmux_defaults_*`, `check_stale_tmux_vars`, `check_tmux_defaults` and `step_tmux_defaults_setup` |
| `lazyboards` | the optional lazyboards layer: `detect_lazyboards`, `install_lazyboards_binary`, `refresh_lazyboards`, `step_lazyboards_setup` and their helpers |
| `uninstall` | the uninstall mode: `collect_uninstall_targets` through `run_uninstall` (24 functions, including the sandbox, widget and OpenCode cleanup) |

The loader holds each module's expected-function list (`install_lib_expected_fns`), and
`sandbox/tests/installer-lib.test.sh` asserts the list equals the set of files under
`install/lib` and that no function a module defines is called at the top level of
`install.sh` above the loader call. Every module comes from **one source and one ref**:
the sibling state of all of them is checked before any is sourced, a tree is used whole
or not at all (one untrusted module makes the whole sibling untrusted), and a fetch or
re-exec path never mixes a sibling module with a fetched one. Each
module is signed per file by `watch-release.yml` (its `install/lib/*.sh` glob covers a
new module with no workflow edit) and published as `install-lib-<name>.sh` plus
`install-lib-<name>.sh.bundle`, and the installer loads it from the **same ref** it
runs from, so a module can never come from a different ref than the installer that
needs it. The output state, the colours, `terminal_size`, `clear_progress`, `step`,
`die` and `usage_die` stay in `install.sh`: they run before the release pin and before
any module can load, and sourcing a module must never reset them. The globals the
moved functions use (`HAS_CLAUDE`, `HAS_CODEX`, `HAS_OPENCODE`, `BOARD_SOURCE`,
`BOARD_BIN`, `TMUX_DEFAULTS`, `LAZYBOARDS_REPO`, `TMUX_DEFAULTS_ASSET_REL` and
`TMUX_DEFAULTS_HEADER_PREFIX`) keep their initialisation in `install.sh`, and a module
holds function definitions only, with no assignment or `declare` outside a function
body.

**Trust model.** A library gets the same trust as the script that loads it, never
more. `load_install_libs` runs once, after argument parsing and after the immutable
release pin. A script and its module always share one verified ref, so a run with no
trusted sibling that is not already the pinned child of its ref loads nothing itself:
a piped run (`curl ... | bash`) or a lone downloaded `install.sh` takes the newest
release (no ref) or the explicit release ref (`CENCI_REF` or `--ref` is exactly
`watch/vX.Y.Z`), verifies that release's own `install.sh` and re-execs it, and that
child loads its module at that tag. A release that predates modules (the latest, or an
older explicit tag) simply runs as its own standalone installer, so it needs no module
at all. A script loads modules only in three cases, and in each one the module comes
from the ref that governs the rest of that run: a pinned child (`CENCI_REF` is its
exact `watch/vX.Y.Z` tag and `CENCI_PINNED_CHILD` names the same tag), a trusted
sibling checkout (module and script sit in one tree), and an explicit non-release ref
such as `main`. Version skew between a script and its module exists only across an
`update` re-exec between two releases, and module changes stay additive for one
release for that reason.

| Situation | What the installer does |
|---|---|
| Trusted sibling `install/lib` beside the script, when the script is the regular file named `install.sh` in that directory (a checkout, the installed `cenci-installer`, which execs `<checkout>/install.sh`) | Sources it offline, no network call |
| A script that is not that file: the pin re-exec's `mktemp` staging file, a differently named copy, or any symlink (whatever its name, in any directory) | Not a sibling, whatever sits beside it, so no note. It takes the same path as a run with no sibling: with `CENCI_REF` unset it re-execs the latest release's verified installer, with an explicit release ref it re-execs that release's, and with a non-release ref it takes the raw module fetch below |
| Untrusted, unreadable or empty sibling (foreign owner, world-writable, a symlink, a module that is not a regular file such as a directory or FIFO, a module file or `install/` that is world-writable or a symlink, no usable `find`, an `install/lib` you cannot both read and search, or no entries at all) | One-line stderr note (naming which, so an unreadable directory is never reported as empty; it ends "re-executing the latest release installer instead" with `CENCI_REF` unset, "re-executing the watch/vX.Y.Z release installer instead" with an explicit release ref, or "fetching install/lib/{output,client-detect,...}.sh instead" with a non-release ref or in a pinned child; one note for the whole tree, however many modules it holds), then the same path as with no sibling |
| Trusted, non-empty sibling in which any module is absent, or is a trusted regular file that is empty or unreadable | Exit 1 before any change and before any module is sourced. An untrusted tree (including one symlinked module) outranks a missing module: it is ignored as a whole instead |
| Trusted sibling with an explicit release ref | Unchanged: the module beside the script is sourced offline, because module and script are one tree |
| No trusted sibling, `CENCI_REF` unset (piped, or a lone downloaded file) | Loads nothing itself; resolves the latest release tag, verifies and re-execs that release's installer (any latest tag that is not exactly `watch/vX.Y.Z` exits 1 before any download), whose pinned child loads its own module |
| No trusted sibling, `CENCI_REF` (or `--ref`) is exactly `watch/vX.Y.Z`, and this run is not the pinned child of that ref | Loads nothing itself; downloads that release's `install.sh` and bundle, verifies them and re-execs it with `CENCI_REF` and `CENCI_PINNED_CHILD` set to the tag, so the script and its module are always the one verified ref. A release that predates modules has no module asset and runs its own standalone installer, so it succeeds |
| Pinned release child (`CENCI_REF` is exactly `watch/vX.Y.Z` and `CENCI_PINNED_CHILD` names the same tag) | Downloads `install-lib-<name>.sh` and its bundle, verifies them with `verify_installer_asset` (the same pinned identity, no second regexp), then sources it; any failure exits 1 before any change |
| Explicit non-release ref (for example `--ref main`) | Unverified raw fetch of `install/lib/<name>.sh` after `validate_ref_format`, the same explicit opt-in to unverified code that `--ref main` already is; a one-line stderr note says the module is fetched unverified from that ref |

After loading, the installer checks, module by module in list order, that every helper
each module owns is defined and exits 1 if one is not. A pinned child verifies its
installer once and then each of its modules once, so the `verify-blob` count of such a
run is one plus the module count.

**Re-exec loop guards.** A new installer re-execs at most once per run, enforced three
ways. One exception, bounded: an already-released (pre-marker) installer acting as the
`update` parent sets `CENCI_REF` for its pinned child but not `CENCI_PINNED_CHILD`, so
the new child re-verifies and re-execs the same release once more (two verified
downloads of that release's `install.sh`); that re-exec sets the marker, so the
grandchild loads its module and the run proceeds. The
child gets `CENCI_REF=<tag>`, so it skips every re-exec site, and the module loader
treats a child whose marker equals its ref as the pinned child that fetches the module
rather than re-execing again. An empty `--ref` or
`--ref=` is a usage error (exit 2, before any network call), because it would reset
`CENCI_REF` to empty in the child, which re-parses the same arguments. And the re-exec
also sets `CENCI_PINNED_CHILD=<tag>`: a run that is about to re-exec while that marker
is exactly a `watch/vX.Y.Z` tag exits 1 with "refusing to re-exec the pinned installer
twice", which includes a marker that names a different release than the run's ref (a
`--ref other` handed to a child cannot start a second re-exec). Any other marker value (a stale `1` in your shell, say) is ignored, so it
never locks a normal run out; if you really exported a release tag there, `unset
CENCI_PINNED_CHILD` or pass an explicit `--ref`. The installer unsets the marker once it
is past every re-exec site, so it does not reach the commands the install runs.

**Sibling rule and its reason.** Sibling mode applies only to the regular file named
`install.sh` in its own resolved directory (the same file as `<dir>/install.sh`, by
inode, and not itself a symlink), never to a script staged by the pin re-exec: that is a bare `mktemp` file
directly in `$TMPDIR`, and a `$TMPDIR` the user owns that is not world-writable (the
macOS default, `pam_tmpdir`) would otherwise pass the trust check below and let an
unrelated or planted `$TMPDIR/install/lib` either stop every piped install and
`cenci update` or be sourced unverified. A script that is not that file is not a
sibling and gets no note, since nothing beside it was ignored. That includes every
symlink: the directory that counts is the one the script is found in, which you must
own, and a symlink named `install.sh` in another directory would otherwise pass the
same-file check against itself and trust that directory's `install/lib` instead of the
target's, so a symlinked `install.sh` is never a sibling and takes the safe path (the
verified re-exec of the latest release with `CENCI_REF` unset, of the named release
with an explicit release ref, the raw fetch for a non-release ref). The installed `cenci-installer` is unaffected: it resolves its own links
and execs the regular `<checkout>/install.sh`. For an `install.sh`, a sibling
`install/lib` is sourced only when the
script's resolved directory, `install/`, `install/lib/` and the module are each owned
by the current user, not world-writable and not symlinks, and the module is a regular
file; a module that is a directory, FIFO or other non-regular file fails the same trust
check. The reason: a sibling is code run with the installer's privileges, so it must be
no easier to plant than the script itself. A script staged in a shared sticky
directory (`/tmp`) must not pick up a module another user planted beside it, and a
world-writable `install/lib` under a trusted directory must not be believed. The
permission bits are read with `find -prune ! -perm -002` (Bash has no builtin for
them, and `stat` flags differ between GNU and BSD), so without a working `find` the
check fails closed: the sibling is ignored with the note, and the module is fetched or
the latest release's installer is re-exec'd, as the note says. An
untrusted sibling is never a reason to stop, only a reason not to trust it; an empty
`install/lib` is ignored the same way, and so is one that is not both readable and
searchable (a directory that cannot be listed cannot be shown to be trusted and empty,
so it gets its own "not readable" note instead of being called empty). Exit 1 is kept for a tree that passed every
check yet has no usable module: the module is absent from a non-empty `install/lib`, or
is a trusted regular file that is empty or unreadable.

**Limits (accepted).**
- Only the script's own directory, `install/`, `install/lib/` and the module are
  checked. Ancestor directories are not, so a world-writable, non-sticky ancestor is a
  residual risk. Group-writable directories are accepted (a client-created checkout
  can be group-writable), unlike the stricter `hook_health_dir_ok` rule.
- The manual verify-then-run sequence runs a lone `install.sh`, so it must run in a
  directory with no `install/lib` you own. A lone `install.sh` beside such a directory
  is a sibling: it sources every module without verifying it (or exits 1 if the tree
  lacks one of them), and the cosign check covered only `install.sh`. The five
  published blocks (`docs/getting-started.md`, `docs/migrating-to-cenci.md`,
  `flow/README.md`, `sandbox/README.md`, `watch/README.md`) therefore do not rely on
  the reader's working directory: each runs in a `( set -e; dir="$(mktemp -d)"; cd
  "$dir"; ... )` subshell, so they create and enter a fresh empty directory first
  (a failed `mktemp` aborts the subshell instead of leaving the run in the current
  directory, which `cd "$(mktemp -d)"` would not), and in that directory there is no
  sibling, so the run first re-execs the latest release's verified installer, which
  verifies its own module. Steps 2 to 5 above are the maintainer's own check of one
  release: run them in a new, empty directory too.
- An explicit `--ref` to a `watch/v*` tag that predates modules has no
  `install-lib-<name>.sh` asset, and **succeeds**: with no trusted sibling the run
  re-execs that tag's own verified `install.sh`, which is a standalone installer that
  needs no module. An untrusted or absent sibling is therefore never combined with an
  older tag's module. Tags predating modules are skipped by the module signing step,
  and a tag whose installer has the loader but whose release lacks the module asset
  fails the pinned child's fetch closed (exit 1) before any change.
- The keyless signature binds neither the asset name nor the tag. An attacker able to
  substitute a different validly signed blob from this same workflow (for example a
  genuine, older module served under the new module's URL) is **not** detected by file
  identity alone. This is an accepted limit, shared with `install.sh` itself.

**Release atomicity.** A release is never "latest" while an asset or bundle is missing,
because installs resolve the newest release through the `releases/latest` redirect and
take everything they download from that one release. The `release` job creates the
release with `--latest=false`, uploads every asset (`install.sh`, each
`install-lib-<name>.sh`, every bundle and the release bundles), then re-downloads the
published copies and verifies them. `install.sh` and every module are each checked with
`cosign verify-blob` against their own bundle. The byte comparison against the tagged
checkout (`install/lib/<name>.sh`) covers the **modules** only: `install.sh` is not
byte-compared, its signature check against its bundle is the proof. Only then does the
separate `promote` job run
`gh release edit --latest`. A failed or partial run therefore leaves either no release
or a non-latest one, and installs keep resolving the previous latest, which is complete.
The module steps sign, publish and verify every `install/lib/*.sh` the tagged checkout
has. They skip only a tag that predates modules: no `install/lib/*.sh` in its checkout
**and** an `install.sh` with no `load_install_libs` loader, so a re-dispatch of an old
release still works. A tag whose `install.sh` has the loader but whose checkout has no
module fails the sign, publish and verify steps.

The `release` job's last step uploads a `release-verified.txt` marker (the tag and run id)
to the release once every asset has been signed, uploaded and verified. `promote` is
convergent: it does not promote the tag that triggered it, it promotes the **highest
published, non-draft, non-prerelease `watch/vX.Y.Z` release that carries the marker**
(`sort -V`, newest first, from the newest 300 releases), and only when that release is
**newer than the current latest**, which it reads from `releases/latest` at promote time
(a 404 means none yet). A re-dispatch removes the release's old marker before replacing
its assets, so the marker only ever vouches for the assets currently on the release.
Promotions are serialised by the job-level `watch-release-promote` group, so two
overlapping releases never regress latest. After the edit it re-reads latest (up to three
tries, a couple of seconds apart, so a briefly stale API read does not fail a good
promotion) and fails the job unless the promoted tag, or a strictly newer one, is now
latest. When latest exists and no verified release is newer than it, for example when
re-dispatching an old tag to repair its assets, the tag is published but left non-latest.
That is the **only** green skip: it does not fail the run, and is shown by a
`::warning::`, a "`<tag>` published but NOT latest" section in the run summary and the job
output `promoted=false`. Every other outcome where a release newer than latest does not
become latest fails the job with an `::error::`: an edit that did not take effect, this
run's own tag being newer than latest without being a verified candidate, a first release
with nothing verified to promote, and a latest that cannot be read. An unreadable latest
includes a successful answer with an empty tag; a `404` from `releases/latest` is the one
legitimate "no latest release yet" (a latest that is not a `watch/v*` tag is treated as
none, before and after the edit alike).

Release runs are keyed by tag (`watch-release-<tag>`, never cancelled in progress), so a
newer merge never cancels an older tag's release and several merges inside one release
run each get their own. The tag key relies on a bare `X.Y.Z` dispatch input: the
version-bump dispatcher always sends one, and the release job's first step rejects any
other dispatch value (a leading `v` would land in a different concurrency group than the
tag push for the same release). GitHub replaces a *waiting* `promote` job when another
one arrives, by arrival order and not tag order, so a newer tag's waiting promote can be
cancelled by an older tag's or a repair re-dispatch's arriving. The replaced promote shows
as cancelled in the run, and nothing is lost, because the next promote run converges on
the highest verified release, including the cancelled one's tag.

The one case that is **not** atomic: re-dispatching the tag that is currently `latest`
replaces its assets in place (`gh release upload --clobber`) before they are verified,
so an interrupted re-run can leave the live `latest` briefly incomplete. Installs fail
closed during that window (a missing asset or bundle stops them before any change), and
recovery is to re-dispatch until the run completes. Prefer cutting a new patch release
over re-dispatching the live `latest`.

**Dispatch only from `main`.** The `release` job's first step fails any
`workflow_dispatch` whose `github.ref` is not `refs/heads/main` (a script check on
`GITHUB_EVENT_NAME`/`GITHUB_REF`, not a step condition), before anything is signed or
uploaded. The signing identity is the workflow file at the ref that ran it, and the
installers' `--certificate-identity-regexp` accepts only `refs/heads/main` and
`refs/tags/watch/vX.Y.Z`. A run dispatched from any other branch would sign under
`.../watch-release.yml@refs/heads/<that-branch>`, and since the publish step replaces an
existing release's assets with `--clobber` before verifying them, dispatching it for the
tag that is currently `latest` would overwrite that live release with bundles every
installer rejects. A tag push is the `push` event on a `refs/tags/watch/vX.Y.Z` ref, not a
dispatch, and is unaffected. The workflow also has no step or job `if:` and no
`continue-on-error` at all: every condition lives in a script that
`.github/scripts/watch-release-workflow.test.sh` runs, so none of them can be weakened
without a test failing.

The guard protects only refs that **contain** it. A `workflow_dispatch` runs the workflow
file of the ref it is dispatched on, so a branch cut before the guard landed, or one that
edits the guard out, runs without it. The protection is therefore two things, not a barrier
on what any ref can run: the workflow on `main` refuses to release from any other ref, and
the installers' identity regexp refuses any bundle signed under another ref, so what such a
run publishes fails closed at install time instead of being trusted.

**Module layout.** The module globs (`install/lib/*.sh`) are not recursive, while the path
filters (`install/**`) are. A `.sh` file in a nested directory under `install/lib` would
be released without being signed, so the sign, publish and verify steps fail with an
`::error::` when they find one. Keep modules directly in `install/lib/`.

**Rolling back `latest`.** Because `promote` is convergent, moving `latest` back by hand is
not enough: the next promote run would promote the highest marked release newer than the
rolled-back `latest`, which is the release you just withdrew. So first delete the
`release-verified.txt` asset from the withdrawn release (`gh release delete-asset <tag>
release-verified.txt --yes`), then make the earlier release latest (`gh release edit
<earlier-tag> --latest`). A release without its marker is never a promotion candidate, so
the next promote run converges on the highest release that still carries one and is newer
than the new `latest`: normally nothing (a green skip), or a later release if one was
published and verified meanwhile. A re-dispatch of the withdrawn tag re-adds its marker
once its assets verify, which makes it promotable again.

**Skew.** An unpinned run with no trusted sibling (piped, or a lone downloaded file)
loads no module, so a `main` installer never needs a module the latest release lacks:
the parent verifies only the latest release's installer, and the child it re-execs
verifies and loads its own tag's module. A latest release that predates modules runs
as its own standalone installer, so the run still succeeds between a merge and the
first release that carries modules.
Keep changes to `install/lib/*.sh` additive for one release (add helpers first; remove
or rename one only in a later release), and keep every helper the loader checks
defined, because the post-load check fails closed on a missing one.

**Runbook for modules.** After the next release that touches `install/lib/`, repeat
steps 2 and 3 above for each `install-lib-<name>.sh` and its `.bundle` (download the
module and bundle from the same release, then run the same `cosign verify-blob`
command from step 3 against the module). Do not copy the identity regexp into any new
place: `install.sh` holds the single canonical literal, and
`.github/scripts/installer-identity-drift.test.sh` pins the number of documented
copies.
