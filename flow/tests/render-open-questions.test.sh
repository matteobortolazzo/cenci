#!/usr/bin/env bash
set -euo pipefail

case_dir="$(mktemp -d)" || exit 1
[[ -d "$case_dir" ]] || exit 1
trap 'rm -rf -- "$case_dir"' EXIT

renderer="${BASH_SOURCE[0]%/*}/../skills/implement/scripts/render-open-questions.jq"

assert_renders() {
    local input=$1 expected=$2
    printf '%s' "$input" | jq -Rrse -f "$renderer" > "$case_dir/out" 2> "$case_dir/err"
    printf '%s' "$expected" > "$case_dir/expected"
    diff -u "$case_dir/expected" "$case_dir/out"
    [[ ! -s "$case_dir/err" ]]
}

assert_rejects() {
    local input=$1
    if printf '%s' "$input" | jq -Rrse -f "$renderer" > "$case_dir/out" 2> "$case_dir/err"; then
        printf 'Expected the renderer to reject malformed input.\n' >&2
        exit 1
    fi
    [[ ! -s "$case_dir/out" ]]
    [[ -s "$case_dir/err" ]]
}

assert_renders '[]' $'### Open Questions\n\nNone.\n'
assert_renders '[" Which path? ", "### Which heading?"]' \
    $'### Open Questions\n\n- Which path?\n- ### Which heading?\n'

assert_rejects ''
assert_rejects '['
assert_rejects '[] []'
assert_rejects '{}'
assert_rejects 'null'
assert_rejects '["Which path?", 1]'
assert_rejects '["  "]'
assert_rejects '["Which path?\n## Architecture"]'
assert_rejects '["Which path?\r## Architecture"]'

printf 'Open Questions renderer tests passed.\n'
