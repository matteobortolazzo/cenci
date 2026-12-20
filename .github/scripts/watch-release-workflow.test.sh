#!/usr/bin/env bash
# Static regression tests for watch-release.yml's supply-chain hardening
# (#626): the release's install.sh must be cosign-signed into a bundle, and
# both install.sh and install.sh.bundle must actually ship as release
# assets. Follows the maintenance-workflows.test.sh precedent: plain bash,
# no framework, grep -F/contains-based static checks directly against the
# real workflow YAML (no fixture tree — this asserts on the actual file
# that runs in CI, not a stand-in).
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
SELF="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/$(basename "${BASH_SOURCE[0]}")"
# Every assertion below runs against $RELEASE, so the whole suite is
# parametrised on the workflow path: WF=<file> re-runs it against another copy.
# The mutation table at the end uses that to prove the assertions bite.
RELEASE="${WF:-${ROOT}/.github/workflows/watch-release.yml}"
failures=0

fail() { echo "FAIL: $1" >&2; failures=$((failures + 1)); }
contains() { grep -qF -- "$2" "$1" || fail "$3"; }
block_contains() { [[ "$1" == *"$2"* ]] || fail "$3"; }
# line_of <block> <fixed string> — the 1-based line of the first match, or empty.
line_of() { grep -nF -- "$2" <<<"$1" | sed -n 1p | cut -d: -f1; }

echo "watch-release-workflow.test.sh"

# ── the "Sign install.sh with cosign" step must run cosign sign-blob
# against install.sh and produce install.sh.bundle (#626 AC1: the installer
# asset actually gets signed, not just checksums.txt) ──
SIGN_BLOCK="$(sed -n '/name: Sign install\.sh with cosign/,/^      - name:/p' "$RELEASE")"
if [[ -z "$SIGN_BLOCK" ]]; then
  fail "watch-release.yml missing a 'Sign install.sh with cosign' step"
else
  block_contains "$SIGN_BLOCK" "cosign sign-blob" "install.sh signing step must run cosign sign-blob"
  block_contains "$SIGN_BLOCK" "--bundle install.sh.bundle" "install.sh signing step must produce install.sh.bundle via --bundle"
  echo "$SIGN_BLOCK" | grep -Eq '^[[:space:]]+install\.sh$' ||
    fail "install.sh signing step must pass install.sh (bare, on its own line) as the cosign sign-blob target"
fi

# ── the release's assets=( ... ) array must ship both install.sh and
# install.sh.bundle (#626 AC2: the signed bundle must actually be uploaded
# alongside install.sh, or verification has nothing to check against) ──
ASSETS_BLOCK="$(sed -n '/assets=(/,/^[[:space:]]*)$/p' "$RELEASE")"
if [[ -z "$ASSETS_BLOCK" ]]; then
  fail "watch-release.yml missing an assets=( ... ) array"
else
  block_contains "$ASSETS_BLOCK" $'\n            install.sh\n' "release assets array missing install.sh"
  block_contains "$ASSETS_BLOCK" $'\n            install.sh.bundle\n' "release assets array missing install.sh.bundle"
fi

# ── a module-only change must cut a release: the version-bump workflow's push
# trigger lists install/** next to install.sh. It is a native `on.push.paths`
# trigger, not a dorny/paths-filter step, so paths-filter-cases.yml cannot model
# it; pin the exact line here. ──
VERSION_BUMP="${ROOT}/.github/workflows/watch-version-bump.yml"
contains "$VERSION_BUMP" "paths: ['watch/**', 'install.sh', 'install/**']" \
  "watch-version-bump.yml's push paths must list watch/**, install.sh and install/** so a module-only change cuts a release"

# Only Watch ships a signed installer. Listen for both actual caller names,
# after their manifest commits land, even for a plugin-only push.
for layer in flow sandbox; do
  caller="$(yq -er '.name' "${ROOT}/.github/workflows/${layer}-version-bump.yml")" || exit 1
  CALLER="$caller" yq -e '.on.workflow_run.workflows[] | select(. == strenv(CALLER))' "$VERSION_BUMP" >/dev/null ||
    fail "Watch must follow successful $layer version bumps"
done
yq -e '(.on.workflow_run.types | join(",")) == "completed" and (.on.workflow_run.branches | join(",")) == "main"' "$VERSION_BUMP" >/dev/null ||
  fail "Watch must wait for completed main bumps"
for gate in "conclusion == 'success'" "head_repository.full_name == github.repository"; do
  block_contains "$(yq '.jobs.bump.if' "$VERSION_BUMP")" "$gate" "Watch requires $gate"
done
contains "${ROOT}/.github/workflows/plugin-version-bump.yml" \
  "BUNDLE_ONLY: \${{ github.event_name == 'workflow_run' }}" "Only downstream runs may skip an unchanged bundle"

# ── every `run: bash .github/scripts/...` step must be preceded by an
# actions/checkout, or the script isn't on disk yet and the step dies with
# exit 127 (#690). #677 extracted the "Resolve version and tag" step's
# inline shell into .github/scripts/resolve-release-version.sh but left the
# step first in the job, ahead of the checkout at refs/tags/watch/v<version>
# — which silently broke every watch release from v0.28.0 on. Asserted
# positionally by line number rather than by step name so any future
# script-invoking step added above the checkout fails here too. ──
FIRST_CHECKOUT_LINE="$(grep -n 'uses: actions/checkout@' "$RELEASE" | sed -n 1p | cut -d: -f1)"
if [[ -z "$FIRST_CHECKOUT_LINE" ]]; then
  fail "watch-release.yml has no actions/checkout step"
else
  while IFS=: read -r line _; do
    [[ -n "$line" ]] || continue
    (( line > FIRST_CHECKOUT_LINE )) ||
      fail "watch-release.yml line ${line} runs a .github/scripts/ script before the first actions/checkout (line ${FIRST_CHECKOUT_LINE}) — the repo isn't on disk yet, so the step fails with exit 127"
  done < <(grep -n 'bash \.github/scripts/' "$RELEASE")
fi

# ── that first checkout must be the cheap script-only one, not a full
# clone: it exists solely to make .github/scripts available to the resolve
# step, and the authoritative build checkout is the later tagged one. ──
PRE_CHECKOUT_BLOCK="$(sed -n "${FIRST_CHECKOUT_LINE:-1},/^      - name:/p" "$RELEASE")"
block_contains "$PRE_CHECKOUT_BLOCK" "sparse-checkout: .github/scripts" \
  "the pre-resolve checkout must sparse-checkout .github/scripts"

# ── the release must still BUILD from the tag's commit: the resolve step's
# output has to drive a later checkout, so the signed/published bytes come
# from refs/tags/watch/v<version> and never from a mutable branch (#626). ──
contains "$RELEASE" 'ref: refs/tags/watch/v${{ steps.v.outputs.version }}' \
  "watch-release.yml must check out refs/tags/watch/v<version> for the build"
TAGGED_CHECKOUT_LINE="$(grep -n 'ref: refs/tags/watch/v' "$RELEASE" | sed -n 1p | cut -d: -f1)"
RESOLVE_LINE="$(grep -n 'bash \.github/scripts/resolve-release-version\.sh' "$RELEASE" | sed -n 1p | cut -d: -f1)"
if [[ -n "$TAGGED_CHECKOUT_LINE" && -n "$RESOLVE_LINE" ]]; then
  (( TAGGED_CHECKOUT_LINE > RESOLVE_LINE )) ||
    fail "the tagged checkout (line ${TAGGED_CHECKOUT_LINE}) must come after the resolve step (line ${RESOLVE_LINE}) that produces its version output"
else
  fail "watch-release.yml missing either the tagged checkout or the resolve step"
fi

# ── the release must verify its own published installer signature after
# publishing (#736): a regression to the wrong --certificate-identity-regexp
# (or any other drift) must fail the release job itself, not rely solely on
# the manual runbook step in docs/release-hygiene.md#8 — the step that
# evidently never actually ran against a real automated release. ──
VERIFY_LINE="$(grep -n 'name: Verify the published installer signature' "$RELEASE" | sed -n 1p | cut -d: -f1)"
PUBLISH_LINE="$(grep -n 'name: Publish release to the watch/v\* tag' "$RELEASE" | sed -n 1p | cut -d: -f1)"
if [[ -z "$VERIFY_LINE" ]]; then
  fail "watch-release.yml missing a 'Verify the published installer signature' step"
else
  if [[ -n "$PUBLISH_LINE" ]]; then
    (( VERIFY_LINE > PUBLISH_LINE )) ||
      fail "the installer-signature verification step (line ${VERIFY_LINE}) must run after the publish step (line ${PUBLISH_LINE}) — it verifies the just-published release asset"
  else
    fail "watch-release.yml missing the 'Publish release to the watch/v* tag' step to compare against"
  fi

  VERIFY_BLOCK="$(sed -n "${VERIFY_LINE},/^      - name:/p" "$RELEASE")"
  block_contains "$VERIFY_BLOCK" "gh release download" \
    "the verification step must re-download the published install.sh/install.sh.bundle via gh release download, not reuse the local checkout copy"
  block_contains "$VERIFY_BLOCK" "cosign verify-blob" \
    "the verification step must run cosign verify-blob against the re-downloaded assets"
  block_contains "$VERIFY_BLOCK" "grep" \
    "the verification step must derive --certificate-identity-regexp from install.sh via grep, not a hardcoded literal"
  block_contains "$VERIFY_BLOCK" "install.sh" \
    "the verification step must read the identity regexp out of install.sh"
  # Must NOT hardcode the actual regexp value in the workflow — only ever
  # extract it from the checked-out install.sh, so this step can't itself
  # drift from what install.sh enforces (the same drift #736 exists to fix).
  [[ "$VERIFY_BLOCK" != *'--certificate-identity-regexp '"'"'^https'* ]] ||
    fail "the verification step must not hardcode a --certificate-identity-regexp literal — it must grep the value out of install.sh"
fi

# ── the GoReleaser *binary* must be pinned to an exact version, never a
# floating range (#1139). '~> v2' silently adopted goreleaser v2.18.1, whose
# stricter current-tag handling aborted the release for watch/v2.2.1 with no
# change on our side; because sandbox containers always resolve the newest
# plugin version, the resulting missing release artifact silently killed the
# watch attention layer in every container. Mirrors the cosign-release pin,
# which exists for the same class of upstream drift. ──
GORELEASER_LINE="$(grep -n 'uses: goreleaser/goreleaser-action@' "$RELEASE" | sed -n 1p | cut -d: -f1)"
if [[ -z "$GORELEASER_LINE" ]]; then
  fail "watch-release.yml missing a goreleaser/goreleaser-action step"
else
  GORELEASER_BLOCK="$(sed -n "${GORELEASER_LINE},/^      - /p" "$RELEASE")"
  GORELEASER_VERSION="$(echo "$GORELEASER_BLOCK" | sed -n "s/^[[:space:]]*version:[[:space:]]*'\{0,1\}\([^'#]*\)'\{0,1\}[[:space:]]*$/\1/p" | head -n1)"
  if [[ -z "$GORELEASER_VERSION" ]]; then
    fail "the goreleaser-action step must declare an explicit 'version:' input"
  elif [[ ! "$GORELEASER_VERSION" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
    fail "the goreleaser binary must be pinned to an exact vX.Y.Z (got '${GORELEASER_VERSION}') — a floating range adopts upstream breakage on the next release run (#1139)"
  fi
fi

# ── GORELEASER_CURRENT_TAG names a clean semver that is NOT a real tag in
# this repo (tags are the monorepo-prefixed watch/vX.Y.Z). goreleaser v2.18.1
# reads that tag's contents and aborts when the lookup returns empty, so the
# alias has to be materialised as a real annotated tag before goreleaser runs
# (#1139). Ordering is asserted by line number: an alias created after the
# build step would be useless. ──
ALIAS_LINE="$(grep -n 'name: Materialise the clean-semver alias tag for GoReleaser' "$RELEASE" | sed -n 1p | cut -d: -f1)"
if [[ -z "$ALIAS_LINE" ]]; then
  fail "watch-release.yml missing the step that materialises the clean-semver alias tag GORELEASER_CURRENT_TAG points at (#1139)"
else
  if [[ -n "$GORELEASER_LINE" ]]; then
    (( ALIAS_LINE < GORELEASER_LINE )) ||
      fail "the alias-tag step (line ${ALIAS_LINE}) must run before the goreleaser build step (line ${GORELEASER_LINE}) — goreleaser resolves GORELEASER_CURRENT_TAG at build time"
  fi
  if [[ -n "$TAGGED_CHECKOUT_LINE" ]]; then
    (( ALIAS_LINE > TAGGED_CHECKOUT_LINE )) ||
      fail "the alias-tag step (line ${ALIAS_LINE}) must run after the tagged checkout (line ${TAGGED_CHECKOUT_LINE}) — the watch/v<version> tag it aliases isn't on disk before it"
  fi

  ALIAS_BLOCK="$(sed -n "${ALIAS_LINE},/^      - /p" "$RELEASE")"
  # Annotated, so `git tag -l --format='%(contents)'` returns the tag message.
  # A lightweight alias would leave the contents lookup dependent on the
  # underlying commit message, which is exactly the fragility being fixed.
  block_contains "$ALIAS_BLOCK" "git tag -f -a" \
    "the alias tag must be annotated so goreleaser's tag-contents lookup returns a non-empty value"
  # The alias must be built from the real prefixed tag, not from HEAD, or it
  # can silently pin the release to the wrong commit.
  block_contains "$ALIAS_BLOCK" 'refs/tags/${TAG}' \
    "the alias tag must be created from refs/tags/\${TAG} (the real watch/v<version> tag), never from HEAD"
  # The alias must stay local. Pushing it would publish a second, competing
  # tag namespace for every release.
  [[ "$ALIAS_BLOCK" != *"git push"* ]] ||
    fail "the alias tag must never be pushed — it exists only for this runner's goreleaser invocation"
  # It must not land in the watch/v* namespace, which the publish step's
  # previous-tag lookup globs over for release notes.
  [[ "$ALIAS_BLOCK" != *'"watch/v${VERSION}"'* ]] ||
    fail "the alias tag must not be created inside the watch/v* namespace — the publish step's previous-tag glob would pick it up"

  # An *annotated* tag is a real git object, so git demands a committer
  # identity to write it. A GitHub runner's checkout has none, so `git tag -a`
  # dies with "fatal: empty ident name ... not allowed" (exit 128) — which is
  # exactly how the #1139 fix shipped, failing every release from watch/v2.2.1
  # through v2.4.2 and leaving sandbox containers with no downloadable binary
  # for the plugin version the marketplace serves them. The identity must be
  # configured in this same step (each `run:` block is its own shell, and no
  # earlier step sets one) and before the tag is written.
  ALIAS_NAME_LINE="$(echo "$ALIAS_BLOCK" | grep -n 'git config user\.name' | sed -n 1p | cut -d: -f1)"
  ALIAS_EMAIL_LINE="$(echo "$ALIAS_BLOCK" | grep -n 'git config user\.email' | sed -n 1p | cut -d: -f1)"
  ALIAS_TAG_LINE="$(echo "$ALIAS_BLOCK" | grep -n 'git tag -f -a' | sed -n 1p | cut -d: -f1)"
  if [[ -z "$ALIAS_NAME_LINE" || -z "$ALIAS_EMAIL_LINE" ]]; then
    fail "the alias-tag step must configure git user.name and user.email — an annotated tag without a committer identity fails with 'fatal: empty ident name' (exit 128)"
  elif [[ -n "$ALIAS_TAG_LINE" ]]; then
    (( ALIAS_NAME_LINE < ALIAS_TAG_LINE && ALIAS_EMAIL_LINE < ALIAS_TAG_LINE )) ||
      fail "the alias-tag step must configure the committer identity before it runs 'git tag -f -a'"
  fi
fi

# ── installer library modules (#1947): install.sh loads install/lib/<name>.sh
# from the same ref and verifies it as install-lib-<name>.sh plus
# install-lib-<name>.sh.bundle, so the release must sign, upload and verify
# every module — and must never be "latest" while one is missing. ──
MODSIGN_LINE="$(grep -n 'name: Sign installer library modules with cosign' "$RELEASE" | sed -n 1p | cut -d: -f1)"
if [[ -z "$MODSIGN_LINE" ]]; then
  fail "watch-release.yml missing a 'Sign installer library modules with cosign' step (#1947)"
else
  MODSIGN_BLOCK="$(sed -n "${MODSIGN_LINE},/^      - name:/p" "$RELEASE")"
  block_contains "$MODSIGN_BLOCK" 'modules=(install/lib/*.sh)' \
    "the module signing step must sign every install/lib/*.sh from the tagged checkout"
  block_contains "$MODSIGN_BLOCK" 'cosign sign-blob' "the module signing step must run cosign sign-blob"
  block_contains "$MODSIGN_BLOCK" '--bundle "${asset}.bundle"' \
    "the module signing step must write install-lib-<name>.sh.bundle via --bundle"
  block_contains "$MODSIGN_BLOCK" 'asset="install-lib-$(basename "$module")"' \
    "the signed module asset must be named install-lib-<name>.sh, the name install.sh downloads"
  # A tag that predates install/lib (a re-dispatch of an old release) has no
  # modules: the step must skip, not fail the whole release.
  block_contains "$MODSIGN_BLOCK" 'if [ "${#modules[@]}" -eq 0 ]; then' \
    "the module signing step must detect a tag without install/lib modules"
  block_contains "$MODSIGN_BLOCK" 'skipping module signing' \
    "the module signing step must skip, not fail, when the tag has no install/lib modules"
  block_contains "$MODSIGN_BLOCK" 'exit 0' \
    "the module signing step must exit 0 when the tag has no install/lib modules"
  # ...but only a tag whose install.sh lacks the loader may skip: a tag that
  # loads modules and finds none in the checkout is a real failure (a broken
  # checkout or a deleted install/lib), and skipping it would publish an
  # install.sh whose module download 404s for every user.
  block_contains "$MODSIGN_BLOCK" "grep -q 'load_install_libs' install.sh" \
    "the module signing step must check whether the tagged install.sh loads install/lib modules before skipping"
  block_contains "$MODSIGN_BLOCK" '::error::install.sh loads install/lib modules' \
    "the module signing step must fail with ::error:: when install.sh loads modules but install/lib has none"
  block_contains "$MODSIGN_BLOCK" 'exit 1' \
    "the module signing step must exit non-zero when install.sh loads modules but install/lib has none"
  SIGN_ERR_LINE="$(line_of "$MODSIGN_BLOCK" '::error::install.sh loads install/lib modules')"
  SIGN_SKIP_LINE="$(line_of "$MODSIGN_BLOCK" 'skipping module signing')"
  if [[ -n "$SIGN_ERR_LINE" && -n "$SIGN_SKIP_LINE" ]]; then
    (( SIGN_ERR_LINE < SIGN_SKIP_LINE )) ||
      fail "the module signing step's loader-present error (line ${SIGN_ERR_LINE}) must come before the pre-module-tag skip (line ${SIGN_SKIP_LINE})"
  fi
  [[ -z "$PUBLISH_LINE" ]] || (( MODSIGN_LINE < PUBLISH_LINE )) ||
    fail "the module signing step (line ${MODSIGN_LINE}) must run before the publish step (line ${PUBLISH_LINE})"
fi

if [[ -n "$PUBLISH_LINE" ]]; then
  PUBLISH_BLOCK="$(sed -n "${PUBLISH_LINE},/^      - name:/p" "$RELEASE")"
  block_contains "$PUBLISH_BLOCK" 'modules=(install-lib-*.sh install-lib-*.sh.bundle)' \
    "the publish step must glob install-lib-*.sh and install-lib-*.sh.bundle into the release assets"
  block_contains "$PUBLISH_BLOCK" 'assets+=("${modules[@]}")' \
    "the publish step must add the module assets to the assets array"
  block_contains "$PUBLISH_BLOCK" 'shopt -s nullglob' \
    "the module globs must expand under nullglob so a tag without modules adds nothing instead of failing"
  block_contains "$PUBLISH_BLOCK" "grep -q 'load_install_libs' install.sh" \
    "the publish step must refuse to publish a loader-bearing install.sh without any module assets"
  block_contains "$PUBLISH_BLOCK" '::error::install.sh loads install/lib modules' \
    "the publish step must fail with ::error:: when install.sh loads modules but no module asset was staged"
  # The atomicity comment must state the one non-atomic case honestly:
  # re-dispatching the tag that is currently latest replaces its assets in
  # place, before verification.
  block_contains "$(sed -n '/A release must never be "latest"/,/name: Publish release/p' "$RELEASE")" 'fail closed' \
    "the release atomicity comment must say installs fail closed while a re-dispatched latest release is being replaced in place"
  # Release atomicity: a new release is created non-latest, so installs keep
  # resolving the previous (complete) latest until it is verified and promoted.
  CREATE_COUNT="$(grep -c 'gh release create' <<<"$PUBLISH_BLOCK")"
  NOT_LATEST_COUNT="$(grep -c -- '--latest=false' <<<"$PUBLISH_BLOCK")"
  [[ "$CREATE_COUNT" -ge 1 && "$CREATE_COUNT" -eq "$NOT_LATEST_COUNT" ]] ||
    fail "every 'gh release create' in the publish step must pass --latest=false (${CREATE_COUNT} create calls, ${NOT_LATEST_COUNT} --latest=false) — a release must not be latest before it is verified"
  PUBLISH_WITHOUT_NOT_LATEST="${PUBLISH_BLOCK//--latest=false/}"
  [[ "$PUBLISH_WITHOUT_NOT_LATEST" != *"--latest"* ]] ||
    fail "the publish step must never mark a release latest — only the final promote step does, after verification"
fi

if [[ -n "$VERIFY_LINE" ]]; then
  VERIFY_BLOCK="$(sed -n "${VERIFY_LINE},/^      - name:/p" "$RELEASE")"
  block_contains "$VERIFY_BLOCK" 'modules=(install/lib/*.sh)' \
    "the verification step must derive the expected modules from install/lib in the tagged checkout"
  block_contains "$VERIFY_BLOCK" "-p 'install-lib-*'" \
    "the verification step must download the published install-lib-* assets"
  block_contains "$VERIFY_BLOCK" 'for module in "${modules[@]}"; do' \
    "the verification step must verify every module in a loop"
  block_contains "$VERIFY_BLOCK" '--bundle "$verify_dir/${asset}.bundle"' \
    "the verification step must verify each module against its own re-downloaded bundle"
  block_contains "$VERIFY_BLOCK" 'cmp -s "$module" "$verify_dir/$asset"' \
    "the verification step must prove the published module is byte-identical to the tagged one"
  block_contains "$VERIFY_BLOCK" 'if [ "${#modules[@]}" -gt 0 ]; then' \
    "the verification step must skip the module download when the tag has no install/lib modules"
  block_contains "$VERIFY_BLOCK" "grep -q 'load_install_libs' install.sh" \
    "the verification step must check whether the tagged install.sh loads install/lib modules"
  block_contains "$VERIFY_BLOCK" '::error::install.sh loads install/lib modules' \
    "the verification step must fail with ::error:: when install.sh loads modules but install/lib has none, instead of verifying install.sh alone"
  # Both verify-blob calls (install.sh and the modules) must use the extracted
  # regexp, never a second hardcoded literal.
  [[ "$(grep -c 'certificate-identity-regexp "\$identity_regexp"' <<<"$VERIFY_BLOCK")" -ge 2 ]] ||
    fail "the verification step must pass the extracted \$identity_regexp to both the install.sh and the module verify-blob calls"
fi

# ── promotion: the verified release becomes latest only at the very end, and
# only when this tag is the highest watch/v* tag, so a re-dispatch of an old
# tag can never steal "latest" from a newer release. ──
PROMOTE_LINE="$(grep -n 'name: Mark the verified release as latest' "$RELEASE" | sed -n 1p | cut -d: -f1)"
if [[ -z "$PROMOTE_LINE" ]]; then
  fail "watch-release.yml missing a 'Mark the verified release as latest' step (#1947)"
else
  if [[ -n "$VERIFY_LINE" ]]; then
    (( PROMOTE_LINE > VERIFY_LINE )) ||
      fail "the promote step (line ${PROMOTE_LINE}) must run after the verification step (line ${VERIFY_LINE})"
  fi
  LAST_STEP_LINE="$(grep -n '^      - ' "$RELEASE" | tail -n 1 | cut -d: -f1)"
  [[ "$PROMOTE_LINE" -eq "$LAST_STEP_LINE" ]] ||
    fail "the promote step (line ${PROMOTE_LINE}) must be the last step of the job (last step starts at line ${LAST_STEP_LINE})"
  # Promotion lives in its own `promote` job (below), so the release job must
  # never touch the latest pointer, and the promote step is the only step of
  # that job.
  RELEASE_JOB_BLOCK="$(sed -n '/^  release:$/,/^  promote:$/p' "$RELEASE")"
  [[ "$RELEASE_JOB_BLOCK" != *'gh release edit'* ]] ||
    fail "the release job must not run gh release edit — promotion belongs to the separate promote job"
  block_contains "$RELEASE_JOB_BLOCK" $'    outputs:\n      tag: ${{ steps.v.outputs.tag }}' \
    "the release job must expose the resolved tag as a job output for the promote job"
fi

# ── the promote job: serialised compare-and-edit of the latest pointer. A
# release becomes latest only when its tag is NEWER than the current latest
# release (read at promote time), so overlapping releases and old-tag
# re-dispatches can never regress latest. ──
PROMOTE_JOB="$(sed -n '/^  promote:$/,$p' "$RELEASE")"
if [[ -z "$PROMOTE_JOB" ]]; then
  fail "watch-release.yml missing a 'promote' job (#1947)"
else
  block_contains "$PROMOTE_JOB" $'    needs: release\n' \
    "the promote job must declare needs: release so it only runs after the release job verified the assets"
  block_contains "$PROMOTE_JOB" $'    permissions:\n      contents: write\n' \
    "the promote job must request exactly contents: write for gh release edit"
  block_contains "$PROMOTE_JOB" $'    concurrency:\n      group: watch-release-promote\n      cancel-in-progress: false\n' \
    "the promote job must serialise promotions with a job-level watch-release-promote group (cancel-in-progress: false) so compare-and-edit never interleaves"
  block_contains "$PROMOTE_JOB" 'promoted: ${{ steps.promote.outputs.promoted }}' \
    "the promote job must expose a promoted output"
  block_contains "$PROMOTE_JOB" 'TAG: ${{ needs.release.outputs.tag }}' \
    "the promote job must take the tag from the release job's output"
  # Read the current latest at promote time, never a tag-list snapshot.
  block_contains "$PROMOTE_JOB" 'gh api "repos/${GITHUB_REPOSITORY}/releases/latest" --jq .tag_name' \
    "the promote job must read the current latest release tag via the releases/latest API"
  block_contains "$PROMOTE_JOB" 'HTTP 404' \
    "the promote job must treat a 404 from releases/latest as 'no latest release yet' and fail on any other error"
  block_contains "$PROMOTE_JOB" 'sort -V' \
    "the promote job must compare versions with sort -V"
  [[ "$PROMOTE_JOB" != *"git tag -l"* ]] ||
    fail "the promote job must select from published releases, not a tag list computed from a git snapshot"
  # Convergent selection: whichever run promotes, it picks the highest published,
  # verified release newer than the current latest — never just its own tag.
  block_contains "$PROMOTE_JOB" 'gh release list --limit 300 --json tagName,isDraft,isPrerelease' \
    "the promote job must list published releases (bounded by --limit 300) with their draft/prerelease flags"
  block_contains "$PROMOTE_JOB" '.isDraft | not' \
    "the promote job must exclude draft releases from the candidates"
  block_contains "$PROMOTE_JOB" '.isPrerelease | not' \
    "the promote job must exclude prereleases from the candidates"
  block_contains "$PROMOTE_JOB" '^watch/v[0-9]+\.[0-9]+\.[0-9]+$' \
    "the promote job must only consider watch/vX.Y.Z tags"
  block_contains "$PROMOTE_JOB" 'sort -V -r' \
    "the promote job must order the candidates newest first with sort -V -r"
  block_contains "$PROMOTE_JOB" 'gh release view "$cand" --json assets' \
    "the promote job must read each candidate's assets to find the verified marker"
  block_contains "$PROMOTE_JOB" 'release-verified.txt' \
    "the promote job must only promote a release carrying the release-verified.txt marker"
  block_contains "$PROMOTE_JOB" 'TARGET="$cand"' \
    "the promote job must promote the selected candidate (TARGET), not blindly its own tag"
  block_contains "$PROMOTE_JOB" 'if [ "$own_unverified" -eq 1 ]; then' \
    "the promote job must re-read the selection once when this run's own tag is a candidate whose marker is not visible yet"
  block_contains "$PROMOTE_JOB" 'gh release edit "$TARGET" --latest' \
    "the promote job must mark the selected release latest with gh release edit --latest"
  [[ "$PROMOTE_JOB" != *'gh release edit "$TAG"'* ]] ||
    fail "the promote job must never promote its own TAG directly — it promotes the selected verified TARGET"
  # Read-back after the edit: the job must not go green on an edit that did not
  # take effect.
  EDIT_LINE="$(line_of "$PROMOTE_JOB" 'gh release edit "$TARGET" --latest')"
  AFTER_LINE="$(line_of "$PROMOTE_JOB" 'after="$(latest_tag)"')"
  if [[ -z "$AFTER_LINE" ]]; then
    fail "the promote job must re-read the latest tag after gh release edit (after=\"\$(latest_tag)\")"
  elif [[ -n "$EDIT_LINE" ]]; then
    (( AFTER_LINE > EDIT_LINE )) ||
      fail "the promote job's post-edit re-read (line ${AFTER_LINE}) must come after gh release edit (line ${EDIT_LINE})"
  fi
  block_contains "$PROMOTE_JOB" 'is_newer "$after" "$TARGET"' \
    "after the edit the job may accept only a strictly newer latest tag in place of the promoted one"
  block_contains "$PROMOTE_JOB" '::error::${TARGET} is newer than the previous latest release' \
    "the promote job must fail with ::error:: when the target is newer than the previous latest yet is not latest after the edit"
  # A briefly stale releases/latest read must not fail a successful promotion:
  # the post-edit read is retried a few times, with a sleep between tries, before
  # the job fails.
  block_contains "$PROMOTE_JOB" 'for attempt in 1 2 3; do' \
    "the post-edit latest re-read must be retried (3 attempts) so a briefly stale API read does not fail a successful promotion"
  block_contains "$PROMOTE_JOB" 'sleep 2' \
    "the post-edit re-read retry must sleep between attempts"
  RETRY_LINE="$(line_of "$PROMOTE_JOB" 'for attempt in 1 2 3; do')"
  if [[ -n "$RETRY_LINE" && -n "$AFTER_LINE" && -n "$EDIT_LINE" ]]; then
    (( RETRY_LINE > EDIT_LINE && AFTER_LINE > RETRY_LINE )) ||
      fail "the post-edit read (line ${AFTER_LINE}) must sit inside the retry loop (line ${RETRY_LINE}), after gh release edit (line ${EDIT_LINE})"
  fi
  # A skipped promotion (no verified release newer than the current latest) must
  # stay loud on the run page, not just a warning annotation: a step-summary
  # section, a warning and promoted=false.
  block_contains "$PROMOTE_JOB" '::warning::no verified release is newer than the current latest release (${latest:-none})' \
    "the promote job's skip must emit a ::warning:: saying no verified release is newer than the current latest"
  block_contains "$PROMOTE_JOB" '## ${TAG} published but NOT latest' \
    "the promote job's skip must write a '## <tag> published but NOT latest' section to the step summary"
  block_contains "$PROMOTE_JOB" '>> "$GITHUB_STEP_SUMMARY"' \
    "the promote job must append its skip explanation to \$GITHUB_STEP_SUMMARY"
  block_contains "$PROMOTE_JOB" 'echo "promoted=false" >> "$GITHUB_OUTPUT"' \
    "the promote job must set promoted=false when it skips promotion"
  block_contains "$PROMOTE_JOB" 'echo "promoted=true" >> "$GITHUB_OUTPUT"' \
    "the promote job must set promoted=true once the tag is verified to be latest"
  ! grep -qE '::notice::.*is not newer than' <<<"$PROMOTE_JOB" ||
    fail "the promote job's 'not newer than latest' skip must not be a quiet ::notice::"
  # GitHub cancels a WAITING promote when another one arrives, by ARRIVAL order,
  # not tag order, so a newer tag's promote can be dropped. The comment must
  # state the convergent rule that makes that safe, and that the replaced run
  # shows as cancelled, not green.
  PROMOTE_COMMENT="$(sed -n '/Promote only a verified release/,/^  promote:$/p' "$RELEASE")"
  block_contains "$PROMOTE_COMMENT" 'convergent' \
    "the promote job's comment must state that every promote run is convergent (it promotes the highest verified release, not its own tag)"
  block_contains "$PROMOTE_COMMENT" 'arrival' \
    "the promote job's comment must say a waiting promote is replaced by arrival order, not tag order"
  block_contains "$PROMOTE_COMMENT" 'cancelled' \
    "the promote job's comment must explain that a replaced pending promote is cancelled (and visible as such)"
  block_contains "$PROMOTE_COMMENT" 'next promote run' \
    "the promote job's comment must say the next promote run converges on a cancelled one's tag"
  [[ "$PROMOTE_COMMENT" != *"the newer tag's own promote covers it"* ]] ||
    fail "the promote job's comment must not claim the newer tag's own promote covers a cancelled one — that promote can itself be the cancelled one"
fi

# ── verified marker: the release job's LAST step, after verification, uploads
# release-verified.txt. The promote job promotes only releases carrying it, so a
# release whose assets were never fully verified can never become latest, and a
# later promote run can converge on a release whose own promote was cancelled. ──
MARKER_LINE="$(grep -n 'name: Mark the release as verified' "$RELEASE" | sed -n 1p | cut -d: -f1)"
PROMOTE_JOB_LINE="$(grep -n '^  promote:$' "$RELEASE" | sed -n 1p | cut -d: -f1)"
if [[ -z "$MARKER_LINE" ]]; then
  fail "watch-release.yml missing a 'Mark the release as verified' step in the release job"
else
  [[ -z "$VERIFY_LINE" ]] || (( MARKER_LINE > VERIFY_LINE )) ||
    fail "the verified-marker step (line ${MARKER_LINE}) must run after the verification step (line ${VERIFY_LINE})"
  RELEASE_LAST_STEP_LINE="$(grep -n '^      - ' "$RELEASE" | cut -d: -f1 | awk -v p="${PROMOTE_JOB_LINE:-999999}" '$1 < p' | tail -n 1)"
  [[ "$MARKER_LINE" -eq "$RELEASE_LAST_STEP_LINE" ]] ||
    fail "the verified-marker step (line ${MARKER_LINE}) must be the LAST step of the release job (last step starts at line ${RELEASE_LAST_STEP_LINE}) — nothing may follow verification"
  MARKER_BLOCK="$(sed -n "${MARKER_LINE},/^  # Promote only a verified release/p" "$RELEASE")"
  block_contains "$MARKER_BLOCK" 'release-verified.txt' "the verified-marker step must upload release-verified.txt"
  block_contains "$MARKER_BLOCK" 'GITHUB_RUN_ID' "the verified-marker file must record the run id"
  block_contains "$MARKER_BLOCK" 'gh release upload "$TAG"' "the verified-marker step must upload the marker to the tag's release"
  block_contains "$MARKER_BLOCK" '--clobber' "the verified-marker upload must use --clobber so a re-dispatched release's marker is replaced"
  [[ "$MARKER_BLOCK" != *'gh release edit'* ]] ||
    fail "the verified-marker step must not touch the latest pointer — only the promote job does"
fi
# A re-dispatch replaces an existing release's assets in place before they are
# re-verified, so the previous run's marker must be removed first: the marker
# must only ever vouch for the assets currently on the release.
if [[ -n "$PUBLISH_LINE" ]]; then
  PUBLISH_BLOCK="$(sed -n "${PUBLISH_LINE},/^      - name:/p" "$RELEASE")"
  block_contains "$PUBLISH_BLOCK" 'gh release delete-asset "$TAG" release-verified.txt --yes' \
    "the publish step must delete a stale release-verified.txt before replacing an existing release's assets"
  DELETE_LINE="$(line_of "$PUBLISH_BLOCK" 'gh release delete-asset "$TAG" release-verified.txt --yes')"
  UPLOAD_LINE="$(line_of "$PUBLISH_BLOCK" 'gh release upload "$TAG" "${assets[@]}" --clobber')"
  if [[ -n "$DELETE_LINE" && -n "$UPLOAD_LINE" ]]; then
    (( DELETE_LINE < UPLOAD_LINE )) ||
      fail "the stale marker must be deleted (line ${DELETE_LINE}) before the existing release's assets are replaced (line ${UPLOAD_LINE})"
  fi
  # The publish step names the marker only to remove a stale one: it must never
  # be an asset of this step (an unverified release would then look promotable).
  # Outside comments, the only lines naming it are the stale-marker listing check
  # and the delete itself.
  MARKER_NAMERS="$(grep -vE '^[[:space:]]*#' <<<"$PUBLISH_BLOCK" | grep -F 'release-verified.txt' |
    grep -vF "grep -qxF 'release-verified.txt' <<<\"\$existing\"" | grep -vF 'gh release delete-asset "$TAG" release-verified.txt --yes' || true)"
  [[ -z "$MARKER_NAMERS" ]] ||
    fail "the publish step must not upload or create with release-verified.txt — only the final step of the release job adds it (offending: ${MARKER_NAMERS//$'\n'/|})"
  block_contains "$PUBLISH_BLOCK" "grep -qxF 'release-verified.txt' <<<\"\$existing\"" \
    "the publish step must delete the stale marker only on an exact (-x) name match in the release's asset listing"
fi

# ── dispatch input shape: the concurrency group is computed from the raw
# dispatch input before any step runs, so "v1.2.3" would land in
# watch-release-watch/vv1.2.3 — a different group from the tag push for the same
# release — and two runs for one tag could clobber each other. The version-bump
# dispatcher always sends a bare X.Y.Z, so the very first step rejects anything
# else. ──
GUARD_NAME='Reject a dispatch that is not from main with a bare X.Y.Z version'
GUARD_LINE="$(grep -n "name: ${GUARD_NAME}" "$RELEASE" | sed -n 1p | cut -d: -f1)"
FIRST_STEP_LINE="$(sed -n '/^    steps:$/,$p' "$RELEASE" | grep -n -m1 '^      - ' | cut -d: -f1)"
STEPS_LINE="$(grep -n -m1 '^    steps:$' "$RELEASE" | cut -d: -f1)"
[[ -z "$FIRST_STEP_LINE" || -z "$STEPS_LINE" ]] || FIRST_STEP_LINE=$(( FIRST_STEP_LINE + STEPS_LINE - 1 ))
if [[ -z "$GUARD_LINE" ]]; then
  fail "watch-release.yml missing the '${GUARD_NAME}' step"
else
  [[ "$GUARD_LINE" -eq "$FIRST_STEP_LINE" ]] ||
    fail "the dispatch guard (line ${GUARD_LINE}) must be the very first step of the release job (first step starts at line ${FIRST_STEP_LINE})"
  GUARD_BLOCK="$(sed -n "${GUARD_LINE},/^      - /p" "$RELEASE")"
  # The guard is a script check, never a step `if:` (the no-conditions rule
  # below covers the `if:` itself): a step condition is exactly what a later
  # edit could weaken without any test noticing.
  block_contains "$GUARD_BLOCK" '"${GITHUB_EVENT_NAME:-}" = "workflow_dispatch"' \
    "the dispatch guard must decide on GITHUB_EVENT_NAME in its script"
  block_contains "$GUARD_BLOCK" '"${GITHUB_REF:-}" != "refs/heads/main"' \
    "the dispatch guard must reject a dispatch whose GITHUB_REF is not refs/heads/main (the installers accept only that and refs/tags/watch/vX.Y.Z)"
  block_contains "$GUARD_BLOCK" 'VERSION_INPUT: ${{ github.event.inputs.version }}' \
    "the dispatch guard must read the input through an env var, never interpolate it into the script"
fi

# ── the workflow has no conditional steps or jobs and nothing that lets a step
# fail without failing the job. A step `if:` (always(), a branch test) or a
# `continue-on-error` can make verification, the verified marker or the promote
# job run or pass when it should not, and nothing else here would notice.
# ALLOWED_IF_LINES is the explicit allow-list of whole `if:` lines (trimmed);
# it is empty because every condition lives in a script. ──
ALLOWED_IF_LINES=()
WORKFLOW_KEYS="$(grep -vE '^[[:space:]]*#' "$RELEASE" || true)"
if grep -qE '(^|[[:space:]])continue-on-error[[:space:]]*:' <<<"$WORKFLOW_KEYS"; then
  fail "watch-release.yml must not use continue-on-error anywhere — a step allowed to fail lets the release go on unverified"
fi
while IFS= read -r if_line; do
  [[ -n "$if_line" ]] || continue
  if_allowed=0
  for allowed in ${ALLOWED_IF_LINES[@]+"${ALLOWED_IF_LINES[@]}"}; do
    [[ "$if_line" == "$allowed" ]] && if_allowed=1
  done
  (( if_allowed )) ||
    fail "watch-release.yml has a step or job condition that is not on the allow-list: '${if_line}' — keep conditions in scripts, where the behavioural tests cover them"
done < <(sed -E 's/^[[:space:]]+//; s/^-[[:space:]]+//' <<<"$WORKFLOW_KEYS" | grep -E '^if[[:space:]]*:' || true)
block_contains "$(sed -n '/^# Runs are keyed by the tag/,/^jobs:$/p' "$RELEASE")" 'leading' \
  "the workflow-level concurrency comment must document why a leading v is rejected (it would land in a different group than the tag)"

# ── behavioural tests: run the REAL step bodies extracted from the workflow
# (no logic duplicated here) against a stubbed gh/sleep on PATH. ──
HARNESS_DIR="$(mktemp -d)" || { echo "failed to create harness temp directory" >&2; exit 1; }
trap 'rm -rf "$HARNESS_DIR"' EXIT
mkdir -p "$HARNESS_DIR/bin"

# extract_run <file> <step-name-line fragment>: the dedented run: body of that step.
extract_run() {
  awk -v start="$2" '
    index($0, start) { on = 1; next }
    on && /^        run: \|$/ { run = 1; next }
    run {
      if ($0 ~ /^          / || $0 == "") { sub(/^          /, ""); print } else { exit }
    }
  ' "$1"
}

cat > "$HARNESS_DIR/bin/sleep" <<'STUB'
#!/usr/bin/env bash
echo "sleep $*" >> "$FX/calls.log"
STUB

cat > "$HARNESS_DIR/bin/gh" <<'STUB'
#!/usr/bin/env bash
# Stub gh driven by fixture files in $FX (see the harness in
# watch-release-workflow.test.sh). Honors --jq by running real jq on a fixture.
echo "gh $*" >> "$FX/calls.log"
jqexpr=""
args=("$@")
for ((i = 0; i < ${#args[@]}; i++)); do
  [[ "${args[i]}" == "--jq" ]] && jqexpr="${args[i + 1]}"
done
if [[ "$1" == "api" ]]; then
  if [[ -f "$FX/read-fail" ]]; then echo "gh: Server Error (HTTP 500)" >&2; exit 1; fi
  # A successful read whose tag_name is empty (not a 404).
  if [[ -f "$FX/latest-empty-200" ]]; then exit 0; fi
  value=""
  if [[ -f "$FX/stale-left" && "$(<"$FX/stale-left")" -gt 0 ]]; then
    echo $(( $(<"$FX/stale-left") - 1 )) > "$FX/stale-left"
    value="$(<"$FX/stale-value")"
  elif [[ -f "$FX/latest" ]]; then
    value="$(<"$FX/latest")"
  fi
  if [[ -z "$value" ]]; then echo "gh: Not Found (HTTP 404)" >&2; exit 1; fi
  printf '%s' "$value"
  exit 0
fi
case "$1 $2" in
  "release list")
    jq -r "$jqexpr" "$FX/list.json"
    ;;
  "release view")
    f="$FX/view-${3//\//_}.json"
    # view-first-<tag>.json answers the FIRST read of that release only (a stale
    # read right after the marker upload), then the regular view file takes over.
    first="$FX/view-first-${3//\//_}.json"
    if [[ -f "$first" ]]; then mv "$first" "$first.used"; f="$first.used"; fi
    [[ -f "$f" ]] || { echo "release not found" >&2; exit 1; }
    jq -r "$jqexpr" "$f"
    ;;
  "release edit")
    if [[ -f "$FX/edit-fail" ]]; then echo "gh: edit failed" >&2; exit 1; fi
    if [[ ! -f "$FX/edit-noop" ]]; then
      if [[ -f "$FX/stale-reads" ]]; then
        if [[ -f "$FX/latest" ]]; then cp "$FX/latest" "$FX/stale-value"; else : > "$FX/stale-value"; fi
        cp "$FX/stale-reads" "$FX/stale-left"
      fi
      if [[ -f "$FX/after-edit-latest" ]]; then cp "$FX/after-edit-latest" "$FX/latest"; else printf '%s' "$3" > "$FX/latest"; fi
    fi
    ;;
  *) echo "unexpected gh call: $*" >&2; exit 2 ;;
esac
STUB
chmod +x "$HARNESS_DIR/bin/gh" "$HARNESS_DIR/bin/sleep"

PROMOTE_SCRIPT="$HARNESS_DIR/promote.sh"
extract_run "$RELEASE" '- name: Mark the verified release as latest' > "$PROMOTE_SCRIPT"
GUARD_SCRIPT="$HARNESS_DIR/guard.sh"
extract_run "$RELEASE" "- name: ${GUARD_NAME}" > "$GUARD_SCRIPT"

new_fx() { FX="$HARNESS_DIR/fx-$1"; rm -rf "$FX"; mkdir -p "$FX"; : > "$FX/calls.log"; : > "$FX/out"; : > "$FX/summary"; export FX; }
# add_release <tag> <isDraft> <isPrerelease> <verified yes|no>
add_release() {
  [[ -f "$FX/list.json" ]] || echo '[]' > "$FX/list.json"
  jq --arg t "$1" --argjson d "$2" --argjson p "$3" '. + [{tagName: $t, isDraft: $d, isPrerelease: $p}]' "$FX/list.json" > "$FX/list.new" && mv "$FX/list.new" "$FX/list.json"
  if [[ "$4" == yes ]]; then
    echo '{"assets":[{"name":"install.sh"},{"name":"release-verified.txt"}]}' > "$FX/view-${1//\//_}.json"
  else
    echo '{"assets":[{"name":"install.sh"}]}' > "$FX/view-${1//\//_}.json"
  fi
}
set_latest() { printf '%s' "$1" > "$FX/latest"; }
# run_promote <tag>: sets PROMOTE_RC; output lands in $FX/stdout.
run_promote() {
  FX="$FX" PATH="$HARNESS_DIR/bin:$PATH" GH_TOKEN=x GH_REPO=o/r GITHUB_REPOSITORY=o/r TAG="$1" \
    GITHUB_OUTPUT="$FX/out" GITHUB_STEP_SUMMARY="$FX/summary" \
    bash "$PROMOTE_SCRIPT" > "$FX/stdout" 2>&1
  PROMOTE_RC=$?
}
edits() { grep -c '^gh release edit ' "$FX/calls.log"; }
expect_edit() { grep -qxF "gh release edit $1 --latest" "$FX/calls.log" || fail "$2"; }
expect_no_edit() { [[ "$(edits)" -eq 0 ]] || fail "$1"; }
expect_out() { grep -qxF "$1" "$FX/out" || fail "$2"; }
expect_no_out() { ! grep -qxF "$1" "$FX/out" || fail "$2"; }
# expect_stdout <fixed string> <message>: the run's combined output names it.
expect_stdout() { grep -qF -- "$1" "$FX/stdout" || fail "$2 (output: $(tr '\n' '|' < "$FX/stdout"))"; }
# expect_failed <message>: the job failed (non-zero) with an ::error:: annotation.
expect_failed() {
  [[ "$PROMOTE_RC" -ne 0 ]] || fail "$1: the job must fail, not go green"
  grep -qF '::error::' "$FX/stdout" || fail "$1: the failure must carry an ::error:: annotation (output: $(tr '\n' '|' < "$FX/stdout"))"
}
expect_rc() { [[ "$PROMOTE_RC" -eq "$1" ]] || fail "$2 (exit ${PROMOTE_RC}; output: $(tr '\n' '|' < "$FX/stdout"))"; }

if [[ ! -s "$PROMOTE_SCRIPT" ]]; then
  fail "could not extract the promote step's run body for the behavioural tests"
else
  # The reported scenario: v11 is latest, v13 and v12 are both published and
  # verified, and v13's waiting promote was cancelled by v12's arrival. v12's run
  # must converge on v13, not on its own tag. The list order is deliberately not
  # version order.
  new_fx cancelled-newer
  add_release watch/v2.12.0 false false yes
  add_release watch/v2.13.0 false false yes
  add_release watch/v2.11.0 false false yes
  set_latest watch/v2.11.0
  run_promote watch/v2.12.0
  expect_rc 0 "converge: a promote run for v2.12.0 must succeed"
  expect_edit watch/v2.13.0 "converge: the run for v2.12.0 must promote the highest verified release v2.13.0, covering v2.13.0's cancelled promote"
  [[ "$(edits)" -eq 1 ]] || fail "converge: exactly one gh release edit expected"
  expect_out "promoted=true" "converge: promoted=true expected"

  # Highest by version, not lexically: 2.10.0 beats 2.9.0.
  new_fx sort-v
  add_release watch/v2.9.0 false false yes
  add_release watch/v2.10.0 false false yes
  add_release watch/v2.2.0 false false yes
  set_latest watch/v2.2.0
  run_promote watch/v2.9.0
  expect_rc 0 "sort -V: run must succeed"
  expect_edit watch/v2.10.0 "sort -V: v2.10.0 must beat v2.9.0 (version order, not lexical)"

  # A newer release that never got the verified marker (failed or still
  # verifying) is skipped in favour of the highest VERIFIED one.
  new_fx unverified-newer
  add_release watch/v2.13.0 false false no
  add_release watch/v2.12.0 false false yes
  add_release watch/v2.11.0 false false yes
  set_latest watch/v2.11.0
  run_promote watch/v2.12.0
  expect_rc 0 "unverified: run must succeed"
  expect_edit watch/v2.12.0 "unverified: the unverified v2.13.0 must be skipped for the highest verified v2.12.0"

  # Drafts, prereleases and non-watch tags are never candidates, even when
  # they carry the marker.
  new_fx ineligible
  add_release watch/v2.20.0 true false yes
  add_release watch/v2.19.0 false true yes
  add_release flow/v9.0.0 false false yes
  add_release watch/v2.12.0-rc.1 false false yes
  add_release watch/v2.12.0 false false yes
  add_release watch/v2.11.0 false false yes
  set_latest watch/v2.11.0
  run_promote watch/v2.12.0
  expect_rc 0 "ineligible: run must succeed"
  expect_edit watch/v2.12.0 "ineligible: drafts, prereleases, rc tags and non-watch tags must not be promoted"
  [[ "$(edits)" -eq 1 ]] || fail "ineligible: exactly one gh release edit expected"

  # A repair re-dispatch of an old tag, with a newer release already latest:
  # nothing to promote, and the skip stays loud.
  new_fx repair-old-tag
  add_release watch/v2.5.0 false false yes
  add_release watch/v2.13.0 false false yes
  set_latest watch/v2.13.0
  run_promote watch/v2.5.0
  expect_rc 0 "repair: a skipped promotion must not fail the job"
  expect_no_edit "repair: latest must not move backwards to an old tag"
  expect_out "promoted=false" "repair: promoted=false expected on a skip"
  grep -qF '::warning::no verified release is newer than the current latest release (watch/v2.13.0)' "$FX/stdout" ||
    fail "repair: the skip must emit a ::warning:: naming the current latest"
  grep -qF '## watch/v2.5.0 published but NOT latest' "$FX/summary" ||
    fail "repair: the skip must write the step-summary section"

  # The run's own tag is already latest: nothing to do, not a skip.
  new_fx already-latest
  add_release watch/v2.13.0 false false yes
  add_release watch/v2.12.0 false false yes
  set_latest watch/v2.13.0
  run_promote watch/v2.13.0
  expect_rc 0 "already latest: run must succeed"
  expect_no_edit "already latest: no edit expected"
  expect_out "promoted=true" "already latest: promoted=true expected"

  # A repair re-dispatch of a release below the latest one is a loud skip too.
  new_fx repair-below-latest
  add_release watch/v2.13.0 false false yes
  add_release watch/v2.12.0 false false yes
  set_latest watch/v2.13.0
  run_promote watch/v2.12.0
  expect_rc 0 "repair below latest: a skipped promotion must not fail the job"
  expect_no_edit "repair below latest: nothing newer than latest to promote"
  expect_out "promoted=false" "repair below latest: promoted=false expected"
  expect_no_out "promoted=true" "repair below latest: a skip must never also report promoted=true"
  grep -qF '## watch/v2.12.0 published but NOT latest' "$FX/summary" ||
    fail "repair below latest: the skip must write the step-summary section"

  # A candidate that is not newer than latest and an unverified newer one: still
  # a loud skip. Only a VERIFIED release newer than latest makes a skip a failure.
  new_fx unverified-newer-not-promotable
  add_release watch/v2.14.0 false false no
  add_release watch/v2.12.0 false false yes
  set_latest watch/v2.13.0
  run_promote watch/v2.12.0
  expect_rc 0 "unverified newer: a run for a tag below latest must skip, not fail, while the newer release is still verifying"
  expect_no_edit "unverified newer: an unverified release must not be promoted"
  expect_out "promoted=false" "unverified newer: promoted=false expected"

  # No latest release yet (404): the highest verified release is promoted.
  new_fx first-release
  add_release watch/v1.0.0 false false yes
  run_promote watch/v1.0.0
  expect_rc 0 "first release: run must succeed"
  expect_edit watch/v1.0.0 "first release: with no latest (404) the verified release must be promoted"

  # A failed edit fails the job.
  new_fx edit-fails
  add_release watch/v2.12.0 false false yes
  set_latest watch/v2.11.0
  : > "$FX/edit-fail"
  run_promote watch/v2.12.0
  [[ "$PROMOTE_RC" -ne 0 ]] || fail "edit failure: a failed gh release edit must fail the job"

  # A verified release newer than latest that is NOT promoted (the edit is a
  # no-op, so the promotion did not take effect) fails the job, never a green
  # skip. Run it for a first release too: with no latest the same holds.
  new_fx edit-noop-first-release
  add_release watch/v1.0.0 false false yes
  : > "$FX/edit-noop"
  run_promote watch/v1.0.0
  expect_failed "noop edit, no previous latest"
  expect_no_out "promoted=true" "noop edit, no previous latest: promoted=true must not be reported for a promotion that did not take effect"

  # An edit that does not take effect fails the job — after the bounded retries.
  new_fx edit-noop
  add_release watch/v2.12.0 false false yes
  set_latest watch/v2.11.0
  : > "$FX/edit-noop"
  run_promote watch/v2.12.0
  [[ "$PROMOTE_RC" -ne 0 ]] || fail "noop edit: an edit that left latest unchanged must fail the job"
  expect_no_out "promoted=true" "noop edit: promoted=true must not be reported for a promotion that did not take effect"
  expect_no_out "promoted=false" "noop edit: a failure must not also be reported as a quiet skip"
  [[ "$(grep -c '^sleep ' "$FX/calls.log")" -eq 2 ]] ||
    fail "noop edit: the post-edit read must be tried 3 times with a sleep between tries (got $(grep -c '^sleep ' "$FX/calls.log") sleeps)"
  grep -qF '::error::watch/v2.12.0 is newer than the previous latest release' "$FX/stdout" ||
    fail "noop edit: the failure must be a ::error:: naming the unpromoted release"

  # A briefly stale read after a successful edit must not fail the promotion.
  new_fx stale-read
  add_release watch/v2.12.0 false false yes
  set_latest watch/v2.11.0
  echo 2 > "$FX/stale-reads"
  run_promote watch/v2.12.0
  expect_rc 0 "stale read: a briefly stale releases/latest read must not fail a successful promotion"
  expect_out "promoted=true" "stale read: promoted=true expected once the read catches up"

  # Promoted, then superseded by a strictly newer release: still success.
  new_fx superseded
  add_release watch/v2.12.0 false false yes
  set_latest watch/v2.11.0
  # simulate a newer release's promote landing right after this edit
  printf '%s' watch/v2.13.0 > "$FX/after-edit-latest"
  run_promote watch/v2.12.0
  expect_rc 0 "superseded: a promotion superseded by a strictly newer latest must still succeed"
  expect_out "promoted=true" "superseded: promoted=true expected"

  # An unreadable latest (not a 404) must fail, never be treated as "none".
  new_fx latest-unreadable
  add_release watch/v2.12.0 false false yes
  : > "$FX/read-fail"
  run_promote watch/v2.12.0
  [[ "$PROMOTE_RC" -ne 0 ]] || fail "unreadable latest: a non-404 read failure must fail the job"
  expect_no_edit "unreadable latest: nothing may be promoted when latest cannot be read"

  # A successful read that answers with an EMPTY tag is not "no latest yet" (that
  # is a 404): it is an unreadable latest and fails the job, even with a verified
  # candidate on hand.
  new_fx latest-empty-answer
  add_release watch/v2.12.0 false false yes
  : > "$FX/latest-empty-200"
  run_promote watch/v2.12.0
  expect_failed "empty latest answer"
  expect_no_edit "empty latest answer: nothing may be promoted when latest reads empty"
  expect_no_out "promoted=false" "empty latest answer: a failure must not be reported as a quiet skip"

  # No latest yet (404) AND nothing verified to promote, not even this run's own
  # tag: the first release did not become latest, so the job fails (the 404 is
  # the one legitimate "none", but only a release that then gets promoted is green).
  new_fx no-latest-no-candidate
  add_release watch/v1.0.0 false false no
  run_promote watch/v1.0.0
  expect_failed "no latest and no verified candidate"
  expect_no_edit "no latest and no verified candidate: nothing verified to promote"
  expect_no_out "promoted=false" "no latest and no verified candidate: a failure must not be reported as a quiet skip"
  expect_no_out "promoted=true" "no latest and no verified candidate: promoted=true must not be reported"

  # This run's own tag is newer than latest but is not a verified candidate (its
  # marker is not on the release): latest stays behind it, so the job fails.
  new_fx own-tag-newer-unverified
  add_release watch/v2.12.0 false false no
  add_release watch/v2.11.0 false false yes
  set_latest watch/v2.11.0
  run_promote watch/v2.12.0
  expect_failed "own tag newer than latest but unverified"
  expect_no_edit "own tag newer than latest but unverified: an unverified release must not be promoted"
  expect_no_out "promoted=false" "own tag newer than latest but unverified: a failure must not be reported as a quiet skip"
  # The own-tag marker read is retried exactly once (one sleep, two reads of the
  # own release) before the tag is treated as unverified.
  [[ "$(grep -c '^sleep ' "$FX/calls.log")" -eq 1 ]] ||
    fail "own tag unverified: the marker must be re-read once after one sleep (got $(grep -c '^sleep ' "$FX/calls.log") sleeps)"
  [[ "$(grep -c '^gh release view watch/v2.12.0 ' "$FX/calls.log")" -eq 2 ]] ||
    fail "own tag unverified: the own release must be read exactly twice (got $(grep -c '^gh release view watch/v2.12.0 ' "$FX/calls.log"))"

  # The own tag's marker is not visible on the first read (a stale read right
  # after the release job uploaded it) but is on the second: promote, not fail.
  new_fx own-marker-stale-read
  add_release watch/v2.12.0 false false yes
  set_latest watch/v2.11.0
  echo '{"assets":[{"name":"install.sh"}]}' > "$FX/view-first-watch_v2.12.0.json"
  run_promote watch/v2.12.0
  expect_rc 0 "own marker stale: a marker visible on the re-read must promote, not turn the run red"
  expect_edit watch/v2.12.0 "own marker stale: the release whose marker appeared on the re-read must be promoted"
  expect_out "promoted=true" "own marker stale: promoted=true expected"
  [[ "$(grep -c '^gh release view watch/v2.12.0 ' "$FX/calls.log")" -eq 2 ]] ||
    fail "own marker stale: the own release must be read exactly twice"

  # A tag that is verified on the first read pays no retry at all.
  new_fx own-marker-visible
  add_release watch/v2.12.0 false false yes
  set_latest watch/v2.11.0
  run_promote watch/v2.12.0
  expect_rc 0 "own marker visible: run must succeed"
  [[ "$(grep -c '^sleep ' "$FX/calls.log")" -eq 0 ]] || fail "own marker visible: a marker seen on the first read must not sleep"

  # A latest release that is not a watch/v* tag is not comparable: it counts as
  # none (read before the edit and after it alike).
  new_fx latest-not-watch
  add_release watch/v2.12.0 false false yes
  set_latest flow/v1.0.0
  run_promote watch/v2.12.0
  expect_rc 0 "non-watch latest: a non-comparable latest must be treated as none and the verified release promoted"
  expect_edit watch/v2.12.0 "non-watch latest: the verified release must be promoted"
  new_fx readback-not-watch
  add_release watch/v2.12.0 false false yes
  set_latest watch/v2.11.0
  printf '%s' flow/v9.9.9 > "$FX/after-edit-latest"
  run_promote watch/v2.12.0
  expect_failed "non-watch read-back"
  expect_no_out "promoted=true" "non-watch read-back: a non-watch latest must not count as the promoted release or as newer than it"
fi

# The dispatch-version guard rejects anything but a bare X.Y.Z.
if [[ ! -s "$GUARD_SCRIPT" ]]; then
  fail "could not extract the dispatch-version guard's run body for the behavioural tests"
else
  # guard_rc <version> [event] [ref]: the step's exit code for a stubbed
  # runner environment (a dispatch from main by default).
  guard_rc() {
    VERSION_INPUT="$1" GITHUB_EVENT_NAME="${2-workflow_dispatch}" GITHUB_REF="${3-refs/heads/main}" \
      bash "$GUARD_SCRIPT" >/dev/null 2>&1
    echo $?
  }
  [[ "$(guard_rc '1.2.3')" -eq 0 ]] || fail "guard: a bare 1.2.3 must be accepted"
  # The signing identity is refs/heads/main or refs/tags/watch/vX.Y.Z only, so a
  # dispatch from any other ref would replace a live release's bundles with ones
  # every installer rejects: it must fail early, with a clear annotation.
  [[ "$(guard_rc '1.2.3' workflow_dispatch refs/heads/main)" -eq 0 ]] || fail "guard: a dispatch from refs/heads/main must pass"
  [[ "$(guard_rc '1.2.3' workflow_dispatch refs/heads/feature/x)" -ne 0 ]] ||
    fail "guard: a dispatch from refs/heads/feature/x must be rejected (its Sigstore identity is not accepted by any installer)"
  [[ "$(guard_rc '1.2.3' workflow_dispatch refs/tags/watch/v1.2.3)" -ne 0 ]] ||
    fail "guard: a dispatch from a tag ref must be rejected (only refs/heads/main may dispatch)"
  [[ "$(guard_rc '1.2.3' workflow_dispatch '')" -ne 0 ]] || fail "guard: a dispatch with no ref must be rejected"
  [[ "$(guard_rc '1.2.3' workflow_dispatch refs/heads/main-evil)" -ne 0 ]] || fail "guard: refs/heads/main-evil must not pass for refs/heads/main"
  guard_branch_out="$(VERSION_INPUT=1.2.3 GITHUB_EVENT_NAME=workflow_dispatch GITHUB_REF=refs/heads/feature/x bash "$GUARD_SCRIPT" 2>&1 || true)"
  [[ "$guard_branch_out" == *'::error::a release dispatch must run from refs/heads/main'*'refs/heads/feature/x'* ]] ||
    fail "guard: the rejection must be an ::error:: naming refs/heads/main and the offending ref (got: ${guard_branch_out})"
  # A tag push is the push event on a refs/tags ref with no version input.
  [[ "$(guard_rc '' push refs/tags/watch/v1.2.3)" -eq 0 ]] || fail "guard: a tag push (push event, refs/tags/watch/vX.Y.Z, no version input) must pass"
  [[ "$(guard_rc '12.0.345')" -eq 0 ]] || fail "guard: a bare 12.0.345 must be accepted"
  [[ "$(guard_rc 'v1.2.3')" -ne 0 ]] || fail "guard: a leading v (a different concurrency group than the tag) must be rejected"
  [[ "$(guard_rc 'watch/v1.2.3')" -ne 0 ]] || fail "guard: the full tag must be rejected"
  [[ "$(guard_rc '1.2')" -ne 0 ]] || fail "guard: a two-part version must be rejected"
  [[ "$(guard_rc '')" -ne 0 ]] || fail "guard: an empty version must be rejected"
  [[ "$(guard_rc $'1.2.3\nfoo')" -ne 0 ]] || fail "guard: a multi-line value must be rejected"
  [[ "$(guard_rc '1.2.3; echo pwned')" -ne 0 ]] || fail "guard: a shell-injection payload must be rejected"
fi

# ── installer library modules, behaviourally (#1947 / #1976): run the REAL
# sign, publish and verify step bodies against throwaway checkouts with a
# stubbed gh and cosign on PATH (real jq/grep/cmp). The steps must skip modules
# for a tag that predates install/lib, handle a module-bearing tag, and fail
# when install.sh loads modules but the checkout has none. ──
REL_BIN="$HARNESS_DIR/bin-release"
mkdir -p "$REL_BIN"

cat > "$REL_BIN/cosign" <<'STUB'
#!/usr/bin/env bash
# Records every call and, for sign-blob, writes the --bundle file the way real
# cosign does so later steps find the staged module bundles.
echo "cosign $*" >> "$CALLS"
# COSIGN_VERIFY_FAIL=<suffix>: verify-blob fails for a blob whose path ends so.
if [[ "$1" == "verify-blob" && -n "${COSIGN_VERIFY_FAIL:-}" && "${*: -1}" == *"$COSIGN_VERIFY_FAIL" ]]; then
  echo "cosign: verification failed" >&2
  exit 1
fi
if [[ "$1" == "sign-blob" ]]; then
  args=("$@")
  for ((i = 0; i < ${#args[@]}; i++)); do
    [[ "${args[i]}" == "--bundle" ]] && echo bundle > "${args[i + 1]}"
  done
fi
exit 0
STUB

cat > "$REL_BIN/gh" <<'STUB'
#!/usr/bin/env bash
# Records every call. The release "exists" (so publish takes the upload path);
# download copies the checkout's install.sh, and its install/lib modules only
# when the install-lib-* pattern was requested, into the -D directory.
echo "gh $*" >> "$CALLS"
case "$1 $2" in
  "release delete-asset" | "release upload" | "release create") exit 0 ;;
  "release view")
    # GH_NO_RELEASE=1: the release does not exist (publish takes the create path).
    # GH_EXISTING_ASSETS=<newline-separated names>: the release's asset listing,
    # served through the real --jq expression the step passes.
    [[ -z "${GH_NO_RELEASE:-}" ]] || { echo "release not found" >&2; exit 1; }
    jqexpr="."
    args=("$@")
    for ((i = 0; i < ${#args[@]}; i++)); do
      [[ "${args[i]}" == "--jq" ]] && jqexpr="${args[i + 1]}"
    done
    jq -Rn --arg names "${GH_EXISTING_ASSETS:-}" '{assets: [$names | split("\n")[] | select(. != "") | {name: .}]}' | jq -r "$jqexpr"
    ;;
  "release download")
    dir=""
    patterns=""
    args=("$@")
    for ((i = 0; i < ${#args[@]}; i++)); do
      case "${args[i]}" in
        -D) dir="${args[i + 1]}" ;;
        -p) patterns+=" ${args[i + 1]}" ;;
      esac
    done
    cp install.sh "$dir/install.sh"
    echo bundle > "$dir/install.sh.bundle"
    # GH_OMIT_MODULES=1: the release lacks its module assets. GH_TAMPER_MODULE=1:
    # the published module's bytes differ from the tagged checkout's.
    if [[ "$patterns" == *"install-lib-*"* && -z "${GH_OMIT_MODULES:-}" ]]; then
      for m in install/lib/*.sh; do
        cp "$m" "$dir/install-lib-$(basename "$m")"
        if [[ -n "${GH_TAMPER_MODULE:-}" ]]; then echo "# tampered" >> "$dir/install-lib-$(basename "$m")"; fi
        echo bundle > "$dir/install-lib-$(basename "$m").bundle"
      done
    fi
    ;;
  *) echo "unexpected gh call: $*" >&2; exit 2 ;;
esac
STUB
cat > "$REL_BIN/git" <<'STUB'
#!/usr/bin/env bash
# The publish step's only git call is the previous-tag lookup for the release
# notes; GIT_TAGS is what `git tag -l 'watch/v*' --sort=-v:refname` prints.
echo "git $*" >> "$CALLS"
if [[ "$1 $2" == "tag -l" ]]; then printf '%s' "${GIT_TAGS:-}"; exit 0; fi
echo "unexpected git call: $*" >&2
exit 2
STUB
chmod +x "$REL_BIN/cosign" "$REL_BIN/gh" "$REL_BIN/git"

SIGN_INSTALL_SCRIPT="$HARNESS_DIR/sign-install.sh"
extract_run "$RELEASE" '- name: Sign install.sh with cosign' > "$SIGN_INSTALL_SCRIPT"
SIGN_MODULES_SCRIPT="$HARNESS_DIR/sign-modules.sh"
extract_run "$RELEASE" '- name: Sign installer library modules with cosign' > "$SIGN_MODULES_SCRIPT"
PUBLISH_SCRIPT="$HARNESS_DIR/publish.sh"
extract_run "$RELEASE" '- name: Publish release to the watch/v* tag' > "$PUBLISH_SCRIPT"
VERIFY_SCRIPT="$HARNESS_DIR/verify.sh"
extract_run "$RELEASE" '- name: Verify the published installer signature' > "$VERIFY_SCRIPT"

# new_checkout <name> <loader yes|no> [module name...]: a throwaway tagged
# checkout whose install.sh does or does not contain the loader marker and
# whose install/lib holds the named modules (no install/lib when none).
new_checkout() {
  CK="$HARNESS_DIR/ck-$1"
  rm -rf "$CK"
  mkdir -p "$CK"
  CALLS="$CK/calls.log"
  : > "$CALLS"
  {
    echo '#!/usr/bin/env bash'
    echo "cosign verify-blob --certificate-identity-regexp '^https://example.test/.*\$' x"
    if [[ "$2" == yes ]]; then echo 'load_install_libs() { :; }'; fi
  } > "$CK/install.sh"
  local m
  shift 2
  if (( $# > 0 )); then
    mkdir -p "$CK/install/lib"
    for m in "$@"; do echo "# module ${m}" > "$CK/install/lib/${m}.sh"; done
  fi
}
# run_rstep <script>: runs one extracted step body in the checkout; sets STEP_RC.
run_rstep() {
  (cd "$CK" && CALLS="$CALLS" PATH="$REL_BIN:$PATH" GH_TOKEN=x TAG=watch/v9.9.9 VERSION=9.9.9 bash "$1") > "$CK/stdout" 2>&1
  STEP_RC=$?
}
step_ok() { [[ "$STEP_RC" -eq 0 ]] || fail "$1 (exit ${STEP_RC}; output: $(tr '\n' '|' < "$CK/stdout"))"; }
step_loader_error() {
  [[ "$STEP_RC" -ne 0 ]] || fail "$1: must exit non-zero"
  grep -qF '::error::install.sh loads install/lib modules' "$CK/stdout" ||
    fail "$1: must emit the '::error::install.sh loads install/lib modules' annotation (output: $(tr '\n' '|' < "$CK/stdout"))"
}
count_calls() { grep -c -- "$1" "$CALLS" || true; }
# gh_upload_has <asset>: the publish step's `gh release upload` asset list names it.
gh_upload_has() { local line; line="$(grep '^gh release upload ' "$CALLS")"; [[ " ${line} " == *" $1 "* ]]; }
gh_upload_has_lib() { local line; line="$(grep '^gh release upload ' "$CALLS")"; [[ "$line" == *" install-lib-"* ]]; }
# call_line <exact call>: the 1-based line of that call in the call log, or empty.
call_line() { grep -nxF -- "$1" "$CALLS" | sed -n 1p | cut -d: -f1; }
# stage_dist: the GoReleaser output the publish step globs into the asset list.
EXPECTED_DIST="watch/dist/cenci_darwin_arm64.tar.gz watch/dist/cenci_linux_amd64.tar.gz watch/dist/checksums.txt watch/dist/checksums.txt.bundle"
stage_dist() {
  mkdir -p "$CK/watch/dist"
  local f
  for f in cenci_linux_amd64.tar.gz cenci_darwin_arm64.tar.gz checksums.txt checksums.txt.bundle; do echo "$f" > "$CK/watch/dist/$f"; done
}
# expect_marker_not_published <label>: neither a create nor an upload names the
# verified marker — only the final step of the release job may upload it.
expect_marker_not_published() {
  ! grep -E '^gh release (upload|create) ' "$CALLS" | grep -qF 'release-verified.txt' ||
    fail "$1: the publish step must never upload or create with release-verified.txt — the marker is added only after verification"
}
# expect_installer_verified_from_download <label>: the install.sh verify-blob
# targets the file `gh release download` fetched into -D <dir> (with its bundle
# from the same dir), never the checked-out local install.sh.
expect_installer_verified_from_download() {
  local d
  d="$(grep '^gh release download ' "$CALLS" | sed -n 's/.* -D \([^ ]*\) .*/\1/p' | sed -n 1p)"
  [[ "$d" == /* ]] || { fail "$1: could not find the verify step's download directory in the call log"; return; }
  grep -qxF -- "cosign verify-blob --bundle ${d}/install.sh.bundle --certificate-identity-regexp ^https://example.test/.*\$ --certificate-oidc-issuer https://token.actions.githubusercontent.com ${d}/install.sh" "$CALLS" ||
    fail "$1: cosign must verify the DOWNLOADED ${d}/install.sh against ${d}/install.sh.bundle (calls: $(grep '^cosign verify-blob' "$CALLS" | tr '\n' '|'))"
  ! grep -qE '^cosign verify-blob .* (\./)?install\.sh$' "$CALLS" ||
    fail "$1: cosign must not verify the local checkout's install.sh — it verifies the published copy"
}

for s in "$SIGN_INSTALL_SCRIPT" "$SIGN_MODULES_SCRIPT" "$PUBLISH_SCRIPT" "$VERIFY_SCRIPT"; do
  [[ -s "$s" ]] || fail "could not extract $(basename "$s") from the workflow for the module behavioural tests"
done

if [[ -s "$SIGN_INSTALL_SCRIPT" && -s "$SIGN_MODULES_SCRIPT" && -s "$PUBLISH_SCRIPT" && -s "$VERIFY_SCRIPT" ]]; then
  # A re-dispatch for a tag that predates modules: install.sh without the
  # loader, no install/lib. Every step succeeds and nothing module-related is
  # signed, published or verified.
  new_checkout pre-module no
  run_rstep "$SIGN_INSTALL_SCRIPT"; step_ok "pre-module: the install.sh signing step must succeed"
  run_rstep "$SIGN_MODULES_SCRIPT"; step_ok "pre-module: the module signing step must skip, not fail, a tag without install/lib"
  [[ "$(count_calls '^cosign sign-blob ')" -eq 1 ]] ||
    fail "pre-module: cosign must sign exactly one blob (install.sh), got $(count_calls '^cosign sign-blob ')"
  grep -qE '^cosign sign-blob .* install\.sh$' "$CALLS" || fail "pre-module: the one signed blob must be install.sh"
  [[ "$(count_calls 'install-lib-')" -eq 0 ]] || fail "pre-module: cosign must never be called for a module"
  run_rstep "$PUBLISH_SCRIPT"; step_ok "pre-module: the publish step must succeed"
  gh_upload_has install.sh || fail "pre-module: the publish asset list must contain install.sh"
  gh_upload_has install.sh.bundle || fail "pre-module: the publish asset list must contain install.sh.bundle"
  ! gh_upload_has_lib || fail "pre-module: the publish asset list must contain no install-lib-* names"
  run_rstep "$VERIFY_SCRIPT"; step_ok "pre-module: the verify step must succeed with install.sh alone"
  grep -q '^gh release download ' "$CALLS" || fail "pre-module: the verify step must download the published install.sh"
  [[ "$(count_calls '^gh release download .*install-lib-')" -eq 0 ]] || fail "pre-module: the verify step must not download any module"
  [[ "$(count_calls '^cosign verify-blob ')" -eq 1 ]] ||
    fail "pre-module: cosign must verify exactly one blob (install.sh), got $(count_calls '^cosign verify-blob ')"
  [[ "$(count_calls '^cosign verify-blob .*install-lib-')" -eq 0 ]] || fail "pre-module: cosign must not verify any module"
  expect_installer_verified_from_download "pre-module"
  expect_marker_not_published "pre-module"

  # install/lib present but no loader in install.sh (this PR's shape): the
  # module is signed, published and verified like any other.
  new_checkout modules-no-loader no output
  run_rstep "$SIGN_INSTALL_SCRIPT"; step_ok "modules without loader: the install.sh signing step must succeed"
  run_rstep "$SIGN_MODULES_SCRIPT"; step_ok "modules without loader: the module signing step must succeed"
  grep -qE '^cosign sign-blob .*--bundle install-lib-output\.sh\.bundle install-lib-output\.sh$' "$CALLS" ||
    fail "modules without loader: cosign must sign install-lib-output.sh into install-lib-output.sh.bundle"
  [[ -f "$CK/install-lib-output.sh" && -f "$CK/install-lib-output.sh.bundle" ]] ||
    fail "modules without loader: the signed module and its bundle must be staged in the checkout"
  # The signed bytes must be the module's, not install.sh's or anything else.
  cmp -s "$CK/install/lib/output.sh" "$CK/install-lib-output.sh" ||
    fail "modules without loader: the staged install-lib-output.sh must be byte-identical to install/lib/output.sh (the module bundle must be produced from the module)"
  [[ "$(count_calls '^cosign sign-blob ')" -eq 2 ]] ||
    fail "modules without loader: cosign must sign exactly two blobs (install.sh and the one module), got $(count_calls '^cosign sign-blob ')"
  [[ "$(count_calls '^cosign sign-blob .* install\.sh$')" -eq 1 ]] ||
    fail "modules without loader: install.sh must be signed exactly once — the module step must sign the module asset, never install.sh again"
  run_rstep "$PUBLISH_SCRIPT"; step_ok "modules without loader: the publish step must succeed"
  gh_upload_has install-lib-output.sh || fail "modules without loader: the publish asset list must contain install-lib-output.sh"
  gh_upload_has install-lib-output.sh.bundle || fail "modules without loader: the publish asset list must contain install-lib-output.sh.bundle"
  run_rstep "$VERIFY_SCRIPT"; step_ok "modules without loader: the verify step must succeed"
  [[ "$(count_calls "^gh release download .*-p install-lib-\\*")" -eq 1 ]] ||
    fail "modules without loader: the verify step must download the published install-lib-* assets"
  expect_installer_verified_from_download "modules without loader"
  grep -qE '^cosign verify-blob .*install-lib-output\.sh\.bundle .*install-lib-output\.sh$' "$CALLS" ||
    fail "modules without loader: the verify step must cosign-verify install-lib-output.sh against its bundle"
  # Each module is verified against its OWN re-downloaded bundle, with the
  # identity regexp extracted from the tagged install.sh (the stub checkout's
  # is ^https://example.test/.*$) and the Actions OIDC issuer, from one directory.
  grep -qE '^cosign verify-blob --bundle (/[^ ]+)/install-lib-output\.sh\.bundle --certificate-identity-regexp \^https://example\.test/\.\*\$ --certificate-oidc-issuer https://token\.actions\.githubusercontent\.com \1/install-lib-output\.sh$' "$CALLS" ||
    fail "modules without loader: the module must be verified against its own bundle with the extracted identity regexp and the Actions issuer (calls: $(grep '^cosign verify-blob' "$CALLS" | tr '\n' '|'))"

  # A tag whose install.sh has the loader but whose checkout has no
  # install/lib/*.sh is a real failure in every step, never a skip.
  new_checkout loader-no-modules yes
  run_rstep "$SIGN_MODULES_SCRIPT"; step_loader_error "loader without modules: the module signing step"
  new_checkout loader-no-modules-publish yes
  run_rstep "$PUBLISH_SCRIPT"; step_loader_error "loader without modules: the publish step"
  [[ "$(count_calls '^gh release \(upload\|create\)')" -eq 0 ]] ||
    fail "loader without modules: the publish step must not upload or create anything"
  new_checkout loader-no-modules-verify yes
  run_rstep "$VERIFY_SCRIPT"; step_loader_error "loader without modules: the verify step"
  [[ "$(count_calls '^gh release download ')" -eq 0 ]] ||
    fail "loader without modules: the verify step must fail before downloading anything"

  # Counter-case: the loader AND a module present succeeds end to end.
  new_checkout loader-and-module yes output
  run_rstep "$SIGN_MODULES_SCRIPT"; step_ok "loader with a module: the module signing step must succeed"
  run_rstep "$PUBLISH_SCRIPT"; step_ok "loader with a module: the publish step must succeed"
  gh_upload_has install-lib-output.sh || fail "loader with a module: the publish asset list must contain install-lib-output.sh"
  run_rstep "$VERIFY_SCRIPT"; step_ok "loader with a module: the verify step must succeed"
  expect_installer_verified_from_download "loader with a module"

  # The publish step's two paths, run for real with two modules and staged
  # GoReleaser output. EXPECTED_ASSETS is the asset list in the workflow's own
  # order: release tarballs, checksums and its bundle, install.sh and its bundle,
  # then the modules, then their bundles. The verified marker is on none of them.
  EXPECTED_ASSETS="${EXPECTED_DIST} install.sh install.sh.bundle install-lib-output.sh install-lib-retry.sh install-lib-output.sh.bundle install-lib-retry.sh.bundle"
  stage_publish() { new_checkout "$1" yes output retry; stage_dist; run_rstep "$SIGN_MODULES_SCRIPT"; step_ok "$1: the module signing step must succeed"; }

  # The release does NOT exist: it is created non-latest, with generated notes
  # from the previous watch tag, and every asset on the one create call.
  stage_publish publish-create-prev
  GH_NO_RELEASE=1 GIT_TAGS=$'watch/v9.9.9\nwatch/v9.9.8\n' run_rstep "$PUBLISH_SCRIPT"; step_ok "create with a previous tag: the publish step must succeed"
  [[ "$(count_calls '^gh release create ')" -eq 1 ]] || fail "create with a previous tag: exactly one gh release create expected"
  grep -qxF -- "gh release create watch/v9.9.9 ${EXPECTED_ASSETS} --title cenci-watch v9.9.9 --latest=false --generate-notes --notes-start-tag watch/v9.9.8" "$CALLS" ||
    fail "create with a previous tag: gh release create must pass the tag, every asset (tarballs, checksums, install.sh, every module and bundle), --title, --latest=false, --generate-notes and --notes-start-tag (calls: $(grep '^gh release create' "$CALLS"))"
  [[ "$(count_calls '^gh release \(upload\|delete-asset\)')" -eq 0 ]] || fail "create with a previous tag: a new release has nothing to upload to or delete from"
  expect_marker_not_published "create with a previous tag"

  stage_publish publish-create-first
  GH_NO_RELEASE=1 GIT_TAGS=$'watch/v9.9.9\n' run_rstep "$PUBLISH_SCRIPT"; step_ok "first release: the publish step must succeed"
  grep -qxF -- "gh release create watch/v9.9.9 ${EXPECTED_ASSETS} --title cenci-watch v9.9.9 --latest=false --generate-notes" "$CALLS" ||
    fail "first release: gh release create must pass every asset, --title, --latest=false and --generate-notes, without --notes-start-tag (calls: $(grep '^gh release create' "$CALLS"))"
  expect_marker_not_published "first release"

  # The release ALREADY EXISTS and still carries a previous run's marker: the
  # marker is deleted BEFORE the assets are replaced in place, so it never
  # vouches for assets that are mid-replacement.
  stage_publish publish-existing-marked
  GH_EXISTING_ASSETS=$'install.sh\nrelease-verified.txt\ninstall.sh.bundle' run_rstep "$PUBLISH_SCRIPT"; step_ok "existing release with a stale marker: the publish step must succeed"
  DELETE_CALL_LINE="$(call_line 'gh release delete-asset watch/v9.9.9 release-verified.txt --yes')"
  UPLOAD_CALL_LINE="$(call_line "gh release upload watch/v9.9.9 ${EXPECTED_ASSETS} --clobber")"
  [[ -n "$DELETE_CALL_LINE" ]] || fail "existing release with a stale marker: gh release delete-asset <tag> release-verified.txt --yes must run (calls: $(tr '\n' '|' < "$CALLS"))"
  [[ -n "$UPLOAD_CALL_LINE" ]] || fail "existing release with a stale marker: gh release upload must replace every asset with --clobber (calls: $(grep '^gh release upload' "$CALLS"))"
  if [[ -n "$DELETE_CALL_LINE" && -n "$UPLOAD_CALL_LINE" ]]; then
    (( DELETE_CALL_LINE < UPLOAD_CALL_LINE )) ||
      fail "existing release with a stale marker: the delete (call ${DELETE_CALL_LINE}) must happen before the upload (call ${UPLOAD_CALL_LINE})"
  fi
  [[ "$(count_calls '^gh release delete-asset ')" -eq 1 ]] || fail "existing release with a stale marker: exactly one gh release delete-asset expected"
  [[ "$(count_calls '^gh release create ')" -eq 0 ]] || fail "existing release with a stale marker: an existing release must be updated, never created again"
  expect_marker_not_published "existing release with a stale marker"

  # No marker on the existing release (a near-miss name is not the marker):
  # nothing to delete, the assets are still replaced.
  stage_publish publish-existing-unmarked
  GH_EXISTING_ASSETS=$'install.sh\nrelease-verified.txt.bak' run_rstep "$PUBLISH_SCRIPT"; step_ok "existing release without a marker: the publish step must succeed"
  [[ "$(count_calls '^gh release delete-asset ')" -eq 0 ]] || fail "existing release without a marker: there is no marker to delete"
  [[ -n "$(call_line "gh release upload watch/v9.9.9 ${EXPECTED_ASSETS} --clobber")" ]] ||
    fail "existing release without a marker: gh release upload must still replace every asset with --clobber"
  expect_marker_not_published "existing release without a marker"

  # The verify step must FAIL — not warn, not continue — whenever the published
  # release cannot be proven good. Each case starts from a module-bearing checkout
  # whose full verify run succeeds (above) and breaks exactly one thing.
  step_must_fail() {
    [[ "$STEP_RC" -ne 0 ]] || fail "$1: must exit non-zero (output: $(tr '\n' '|' < "$CK/stdout"))"
    grep -qF '::error::' "$CK/stdout" || [[ "$2" == quiet ]] ||
      fail "$1: must carry an ::error:: annotation (output: $(tr '\n' '|' < "$CK/stdout"))"
  }
  new_checkout verify-module-signature-bad no output
  COSIGN_VERIFY_FAIL=install-lib-output.sh run_rstep "$VERIFY_SCRIPT"
  step_must_fail "verify: a module whose signature does not verify" quiet
  [[ "$(count_calls '^cosign verify-blob .*install-lib-output\.sh$')" -eq 1 ]] ||
    fail "verify: the failing module must actually have been handed to cosign verify-blob"

  new_checkout verify-installer-signature-bad no output
  COSIGN_VERIFY_FAIL=install.sh run_rstep "$VERIFY_SCRIPT"
  step_must_fail "verify: an install.sh whose signature does not verify" quiet

  new_checkout verify-module-bytes-differ no output
  GH_TAMPER_MODULE=1 run_rstep "$VERIFY_SCRIPT"
  step_must_fail "verify: a published module that differs from the tagged file" loud
  grep -qF '::error::the published install-lib-output.sh differs from install/lib/output.sh' "$CK/stdout" ||
    fail "verify: a byte mismatch must name the module in its ::error:: (output: $(tr '\n' '|' < "$CK/stdout"))"

  new_checkout verify-module-missing no output
  GH_OMIT_MODULES=1 run_rstep "$VERIFY_SCRIPT"
  step_must_fail "verify: a module missing from the published release" loud

  # A module in a NESTED directory is never matched by the non-recursive
  # install/lib/*.sh globs but IS covered by the install/** path filters: it
  # would be released unsigned, so every step fails instead.
  for nested_step in sign-modules publish verify; do
    case "$nested_step" in
      sign-modules) nested_script="$SIGN_MODULES_SCRIPT" ;;
      publish) nested_script="$PUBLISH_SCRIPT" ;;
      verify) nested_script="$VERIFY_SCRIPT" ;;
    esac
    new_checkout "nested-${nested_step}" no output
    mkdir -p "$CK/install/lib/vendor"
    echo '# nested module' > "$CK/install/lib/vendor/extra.sh"
    run_rstep "$nested_script"
    step_must_fail "nested module: the ${nested_step} step" loud
    grep -qF '::error::install/lib holds a .sh file in a nested directory' "$CK/stdout" ||
      fail "nested module: the ${nested_step} step must say a nested install/lib file cannot be released"
    [[ "$(count_calls '^gh release \(upload\|create\|download\)')" -eq 0 && "$(count_calls '^cosign ')" -eq 0 ]] ||
      fail "nested module: the ${nested_step} step must fail before signing, uploading or downloading anything"
  done
fi

# ── release runs must never cancel each other: GitHub keeps only the newest
# PENDING run of a concurrency group, so a workflow-level static group would
# silently drop a middle tag when several merges land in one release run. Any
# workflow-level concurrency must be keyed by the tag being released, with
# cancel-in-progress: false, so only repeat runs of the same tag queue. ──
#
# The expression is pinned verbatim: any edit of it (dropping the tag, the
# dispatch arm, the rebuilt watch/v prefix) changes which runs share a group, and
# the substring checks below would let several such edits through.
EXPECTED_CONCURRENCY_GROUP="  group: watch-release-\${{ github.event_name == 'workflow_dispatch' && format('watch/v{0}', github.event.inputs.version) || github.ref_name }}"
[[ "$(grep -c '^  group:' "$RELEASE")" -eq 1 ]] && grep -qxF -- "$EXPECTED_CONCURRENCY_GROUP" "$RELEASE" ||
  fail "the workflow-level concurrency group must be exactly: ${EXPECTED_CONCURRENCY_GROUP# }"
grep -qx 'concurrency:' "$RELEASE" || fail "watch-release.yml missing the workflow-level concurrency block"
if grep -qx 'concurrency:' "$RELEASE"; then
  CONCURRENCY_BLOCK="$(sed -n '/^concurrency:$/,/^[^[:space:]]/p' "$RELEASE")"
  [[ "$CONCURRENCY_BLOCK" != *$'group: watch-release\n'* ]] ||
    fail "the workflow-level concurrency group must not be the static watch-release group — a newer pending tag run would cancel an older pending one"
  block_contains "$CONCURRENCY_BLOCK" 'github.event.inputs.version' \
    "the workflow-level concurrency group must be keyed by the dispatched version"
  block_contains "$CONCURRENCY_BLOCK" 'github.ref_name' \
    "the workflow-level concurrency group must be keyed by the pushed tag (github.ref_name)"
  block_contains "$CONCURRENCY_BLOCK" 'cancel-in-progress: false' \
    "the workflow-level concurrency block must queue (cancel-in-progress: false), never cancel a release in flight"
fi

# Sanity-check the file is actually being read (a typo'd $RELEASE path
# would otherwise make every check above vacuously pass on an empty var).
contains "$RELEASE" "name: watch — Release" "unexpected watch-release.yml content — wrong file resolved?"

# ── mutation test: every row below is a plausible regression of the workflow,
# as `name|sed -E script`. Each is applied to a TEMP COPY, the whole suite above
# is re-run against that copy (WF=<copy>) and must FAIL: a mutation that still
# passes means the suite would not notice that regression. A row whose script
# changes nothing fails too, so a stale row cannot pass vacuously. Skipped when
# WF is set (this is then the child run of a mutation, or a manual run against
# another file). ──
MUTATIONS=(
  'verify step may fail without failing the job|s/^(      - name: Verify the published installer signature)$/\1\n        continue-on-error: true/'
  'verify step is conditional|s/^(      - name: Verify the published installer signature)$/\1\n        if: success()/'
  'mark-verified step runs always|s/^(      - name: Mark the release as verified)$/\1\n        if: always()/'
  'module verify-blob result swallowed|s/^(              "\$verify_dir\/\$asset")$/\1 || true/'
  'installer verify-blob result swallowed|s/^(            "\$verify_dir\/install\.sh")$/\1 || true/'
  'promote job runs always|s/^(  promote:)$/\1\n    if: always()/'
  'concurrency group without the tag|s/^  group: watch-release-\$\{\{.*$/  group: watch-release/'
  'concurrency group without the dispatch arm|s/ \|\| github\.ref_name \}\}$/ }}/'
  'concurrency group keyed by sha not ref name|s/\|\| github\.ref_name/|| github.sha/'
  'module signing step signs install.sh|s/^(              )"\$asset"$/\1install.sh/'
  'module asset staged from install.sh|s/cp "\$module" "\$asset"/cp install.sh "$asset"/'
  'cmp mismatch no longer exits|/cmp -s "\$module" "\$verify_dir\/\$asset"/,/^            fi$/{/^              exit 1$/d}'
  'cmp comparison skipped|s/if ! cmp -s "\$module" "\$verify_dir\/\$asset"; then/if false; then/'
  'promote swallows a promotion that did not take effect|/::error::\$\{TARGET\} is newer than the previous latest/{n;s/exit 1/exit 0/}'
  'promote goes green with no latest and no candidate|/::error::there is no latest release yet/{n;s/exit 1/exit 0/}'
  'promote treats an empty latest answer as none|/answered without a tag_name/{n;s/return 1/return 0/}'
  'dispatch guard accepts any ref|s/\[ "\$\{GITHUB_REF:-\}" != "refs\/heads\/main" \]/false/'
  'dispatch guard reports another ref but lets it through|/::error::a release dispatch must run from refs\/heads\/main/{n;s/exit 1/exit 0/}'
  'nested install/lib modules no longer detected|s/-mindepth 2/-mindepth 9/'
  'publish uploads the verified marker before verification|s/^(            install\.sh\.bundle)$/\1\n            release-verified.txt/'
  'stale marker delete never matches|s/grep -qxF '"'"'release-verified\.txt'"'"' <<<"\$existing"/grep -qxF '"'"'release-verified.txt.stale'"'"' <<<"$existing"/'
  'verify step checks the local install.sh, not the download|s/^            "\$verify_dir\/install\.sh"$/            install.sh/'
  'gh release create drops the module assets|s/(gh release create "\$TAG") "\$\{assets\[@\]\}"/\1 install.sh install.sh.bundle/'
  'promote does not re-read an own tag whose marker is not visible|/^          if \[ "\$own_unverified" -eq 1 \]; then$/,/^          fi$/d'
)
if [[ -z "${WF:-}" ]]; then
  mutant_dir="$HARNESS_DIR/mutants"
  mkdir -p "$mutant_dir"
  mutant_index=0
  killed=0
  for row in "${MUTATIONS[@]}"; do
    mutant_index=$((mutant_index + 1))
    mutant_name="${row%%|*}"
    mutant_script="${row#*|}"
    mutant="$mutant_dir/mutant-${mutant_index}.yml"
    if ! sed -E -e "$mutant_script" "$RELEASE" > "$mutant"; then
      fail "mutation '${mutant_name}': its sed script is invalid"
      continue
    fi
    if cmp -s "$RELEASE" "$mutant"; then
      fail "mutation '${mutant_name}' did not change the workflow — the row is stale"
      continue
    fi
    mutant_out="$(WF="$mutant" bash "$SELF" 2>&1)" && mutant_rc=0 || mutant_rc=$?
    if [[ "$mutant_rc" -eq 0 ]]; then
      fail "mutation '${mutant_name}' SURVIVED: the suite still passes against the mutated workflow"
    elif ! grep -q '^FAIL: ' <<<"$mutant_out"; then
      fail "mutation '${mutant_name}' crashed the suite (exit ${mutant_rc}) without a failed assertion: $(tail -n 3 <<<"$mutant_out" | tr '\n' '|')"
    else
      killed=$((killed + 1))
      echo "  killed: ${mutant_name} — $(grep -m1 '^FAIL: ' <<<"$mutant_out" | cut -c7-150)"
    fi
  done
  echo "mutations killed: ${killed}/${#MUTATIONS[@]}"
fi

echo "watch-release-workflow.test.sh: failures=${failures}"
[[ "$failures" -eq 0 ]]
