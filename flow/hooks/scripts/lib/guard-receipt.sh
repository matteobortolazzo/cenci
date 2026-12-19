#!/bin/sh
# Called in an isolated subshell only for a denied canary-shaped path.
# A receipt records the actual tool for guard-canary.sh check. Only success
# means this denial deserves the expected-probe message and classification.
# On success it also prints one line, "<n> <total> <tool>" (probe number,
# manifest guard count, Bash or apply_patch), after the tool check and nothing
# before it. The guards turn that label into the numbered first line "probe <n>
# of <total> (<tool>)" only when it matches their strict shape; anything else,
# and an unreadable total, keeps the unnumbered text (#2011).
guard_canary_record() {
  _cr_guard=$1 _cr_run=$2 _cr_hex=$3 _cr_n=$4 _cr_target=$5
  { [ -d "$_cr_run" ] && [ ! -L "$_cr_run" ] && [ -O "$_cr_run" ]; } || return 1
  _cr_mode=$(ls -ld "$_cr_run") || return 1
  case "$_cr_mode" in
    ?????w* | ????????w*) return 1 ;;
  esac
  _cr_pf="$_cr_run/probes.tsv"
  { [ -f "$_cr_pf" ] && [ ! -L "$_cr_pf" ]; } || return 1
  # A same-user session can plant a huge or sparse record. Bound both the
  # file size and the actual read, including a file grown after the check.
  # As before, a same-user FIFO swap at open can hang a guard.
  _cr_cap=16384
  _cr_size=$(wc -c < "$_cr_pf") || return 1
  _cr_size="${_cr_size#"${_cr_size%%[0-9]*}"}"
  _cr_size="${_cr_size%"${_cr_size##*[0-9]}"}"
  case "$_cr_size" in
    "" | *[!0-9]* | ??????*) return 1 ;;
  esac
  [ "$_cr_size" -le "$_cr_cap" ] || return 1
  # Keep final newlines for the byte-count check, including a shell that
  # silently dropped a NUL in command substitution.
  _cr_data=$(head -c "$_cr_cap" "$_cr_pf" && printf .) || return 1

  # Compare every row with the ordered manifest, as in guard-canary.sh plan.
  # A plausible tool/group pair copied to another ordinal is still invalid.
  # '#' padding is allowed by the bounded-record contract (#1411).
  _cr_expected=$(printf '%s' "${_cr_data%.}" | jq -Rrse \
      --slurpfile manifest "$LIB_DIR/../../codex/hooks.json" \
      --arg bytes "$_cr_size" --arg hex "$_cr_hex" --arg run "$_cr_run" \
      --arg n "$_cr_n" --arg guard "$_cr_guard" --arg target "$_cr_target" '
    select(utf8bytelength == ($bytes | tonumber))
    | rtrimstr("\n") | split("\n") | map(select(test("^#+$") | not) | split("\t")) as $rows
    | $rows[2][1] as $main
    | select(($main | startswith("/")) and
        $rows[:3] == [["V1"], ["HEX", $hex], ["MAIN", $main]])
    | [$manifest[0].hooks.PreToolUse[] as $group | $group.hooks[]
        | {matcher:$group.matcher, cmd:.command}] | to_entries
    | map(
        (.key + 1 | tostring) as $i
        | .value.matcher as $m
        | (if $m == "Bash" then ["shell", "bash"]
           elif $m == "Write|Edit" then ["apply_patch", "write-edit"]
           else error("matcher") end) as $tool
        | (if .value.cmd == "\"${PLUGIN_ROOT}/hooks/scripts/check-sensitive-files.sh\"" then
             ["check-sensitive-files", "\($run)/\($tool[1])-\($i).env"]
           elif .value.cmd == "\"${PLUGIN_ROOT}/hooks/scripts/guard-main-worktree.sh\"" then
             ["guard-main-worktree", "\($main)/cenci-guard-canary-\($hex)-\($i).txt"]
           else error("guard") end) as $probe
        | ["PROBE", $i, $tool[0], $probe[0], $m, $probe[1]])
    | select(. == $rows[3:]) | .[]
    | select(.[1] == $n and .[3] == $guard and .[5] == $target)
    | if .[2] == "shell" then "Bash" else "apply_patch" end
  ') || return 1

  # Never persist arbitrary tool labels. A wrong known tool is evidence for
  # the checker, but its denial is an ordinary policy denial.
  _cr_tool=$(printf '%s' "$INPUT" | jq -er '
    .tool_name | select(. == "Bash" or . == "apply_patch" or . == "Write" or . == "Edit")
  ') || return 1
  case "$_cr_tool" in
    Bash|apply_patch|Write|Edit) ;;
    *) return 1 ;;
  esac
  # A label alone cannot turn Edit, the wrong command shape, or a call
  # with additional targets into a single registered canary probe.
  if [ "$_cr_tool" = "$_cr_expected" ]; then
    [ -z "$FILE_PATH" ] && [ "${BWT_TARGETS:-}" = "$_cr_target" ] || return 1
    case "$_cr_tool:${BWT_APPLY_PATCH:-}" in
      Bash:0|apply_patch:1) ;;
      *) return 1 ;;
    esac
  fi
  _cr_file=$(mktemp "$_cr_run/receipt-$_cr_guard-$_cr_n.XXXXXX") || return 1
  printf 'V1\t%s\t%s\t%s\t%s\n' "$_cr_guard" "$_cr_hex" "$_cr_n" "$_cr_tool" > "$_cr_file" || return 1
  [ "$_cr_tool" = "$_cr_expected" ] || return 1

  # Only now is this denial a validated planned probe. Print its label
  # "<n> <total> <tool>" on stdout (#2011) so the caller can number the
  # expected-check line. The total is the guard count of the manifest, read
  # by its own checked jq, apart from the validation program above. An
  # unreadable total prints nothing: the denial stays a planned probe and the
  # caller falls back to the fixed unnumbered line.
  _cr_total=$(jq -er '[.hooks.PreToolUse[].hooks[]] | length' "$LIB_DIR/../../codex/hooks.json") || return 0
  printf '%s %s %s\n' "$_cr_n" "$_cr_total" "$_cr_tool"
}
