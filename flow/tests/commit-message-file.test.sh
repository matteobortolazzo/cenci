#!/usr/bin/env bash
# Keep the tested argv out of Claude's keyword-spanning -C deny rules.
set -euo pipefail
unset "${!GIT_@}" CDPATH
test_dir=$(dirname -- "$0") || exit 1
flow=$(cd -- "$test_dir/.." && pwd -P) || exit 1
fixture=$(mktemp -d "${TMPDIR:-/tmp}/cenci-commit-test.XXXXXXXX") || exit 1
trap 'rm -rf -- "$fixture"' EXIT

repo="$fixture/repo"
worktree="$fixture/linked checkout"
git init -q "$repo"
git -C "$repo" config user.name Fixture
git -C "$repo" config user.email fixture@example.invalid
git -C "$repo" config commit.gpgsign false
git -C "$repo" config core.hooksPath /dev/null
git -C "$repo" commit --allow-empty -qm initial
git -C "$repo" worktree add -q -b review "$worktree"
printf 'change\n' > "$worktree/change.txt"
git -C "$worktree" add -- change.txt
TMPDIR="$fixture/message files"
mkdir -m 700 -- "$TMPDIR"
message_dir=$(mktemp -d "${TMPDIR:-/tmp}/cenci-commit.XXXXXXXX") || exit 1
[[ -d "$message_dir" && "$message_dir" == "$TMPDIR"/cenci-commit.???????? ]]
message_file="$message_dir/message.txt"
# shellcheck disable=SC2016 # Literal backticks and substitutions must survive Git.
body='fix(ui): restore pane focus and clean up notes

Leave "quotes", `code` and $(text) intact.

Fixes #123
Related to #120'
printf '%s\n' "$body" > "$message_file"
git -C "$worktree" commit -F "$message_file"
got=$(git -C "$worktree" log -1 --format=%B) || exit 1
[[ "$got" == "$body" ]]
files=$(git -C "$worktree" ls-tree --name-only HEAD) || exit 1
[[ "$files" == change.txt ]]

# All commit-producing procedures must send the body through a file.
for step in shell-rules/SKILL implement/phases/phase-9-pr configure/phases/commit-pr \
            address-review/SKILL ci-repair/SKILL maintain/SKILL sync/SKILL \
            implement/codex configure/codex address-review/codex ci-repair/codex maintain/codex; do
    grep -F 'commit -F "<message-file>"' "$flow/skills/$step.md" >/dev/null || {
        printf 'missing file-based commit in %s\n' "$step" >&2
        exit 1
    }
done
for step in configure/SKILL implement/phases/phase-2-worktree; do
    grep -F 'commit --allow-empty -F "<message-file>"' "$flow/skills/$step.md" >/dev/null
done
for step in implement/phases/phase-9-pr configure/phases/commit-pr address-review/SKILL; do
    if [[ "$step" == address-review/SKILL ]]; then
        grep -Fx 'git commit -F "<message-file>"' "$flow/skills/$step.md" >/dev/null
    else
        grep -E '^[[:space:]]*git -C "<worktree-path>" commit -F "<message-file>"$' "$flow/skills/$step.md" >/dev/null
    fi
    if grep -E '^[[:space:]]*git .*commit .*(-m |--message[= ])' "$flow/skills/$step.md"; then
        printf 'inline message in %s\n' "$step" >&2
        exit 1
    else
        [[ $? -eq 1 ]] || exit 1
    fi
done
