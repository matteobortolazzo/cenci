#!/bin/sh
# Loaded only in a subshell after the guard has decided. Neither parser
# output nor user text is safe to interpolate, including the first patch line
# and jq's own errors. Only literal codes from the guard may reach printf.
guard_message() {
  _code=$1
  _edit='Edit or native patch at the verified absolute feature-worktree path.'
  _main_next="Use $_edit"
  _read='For reads use Grep or plain rg with a shorter literal and no shell operators.'
  _manual='leave it unchanged and request a manual update from the owner.'
  _note=

  # Tailor only advice, never grant permission or infer what a script does.
  # In particular, even a search can be followed by a real protected write.
  if [ -z "${FILE_PATH:-}" ]; then
    _command="${TOOL_COMMAND:-}"
    _command=${_command#"${_command%%[![:space:]]*}"}
    _verb=${_command%%[[:space:]]*}
    case "${_verb##*/}" in
      rg|grep)
        _main_next=$_read _manual=$_read
        case "$_code" in
          unsupported/root|unsupported/marker|unsupported/quoted|unsupported/tee|unsupported/brace) _code=unsupported/search ;;
          unverifiable/cwd|unverifiable/target) _code=unverifiable/search ;;
        esac ;;
      python|python3)
        case "$_code" in
          unsupported/root|unsupported/marker|unsupported/quoted|unsupported/tee) _code=unsupported/script ;;
        esac ;;
    esac
  fi
  case "$_code" in
    policy/main) _text="Write targets the main worktree, not a feature worktree. $_main_next" ;;
    policy/git-location) _text='GIT_DIR, GIT_WORK_TREE and core.worktree overrides can break the host checkout. See the cenci worktrees skill.' ;;
    policy/assignment) _text="Worker assignment forbids implementation. Return to the coordinator for the assigned stage." ;;
    policy/environment) _text="Refusing to write to environment file: $_manual" ;;
    policy/sensitive) _text="Refusing to write to sensitive file: $_manual" ;;
    policy/key) _text="Refusing to write to key file: $_manual" ;;
    policy/session)
      _text='A session-security-sensitive path outside the repository is protected. Request manual review.'
      _note='This includes hook and plugin settings, git config, shell startup files and SSH configuration.' ;;
    unsupported/search|unverifiable/search) _text="Cannot verify search syntax. $_read" ;;
    unsupported/script) _text="Cannot verify inline script targets. For source edits, use $_edit" ;;
    unsupported/root)
      _text="Unverified shell access to the main worktree. $_read"
      _note='NEVER add a redirect to a read.' ;;
    unsupported/marker) _text="Ambiguous shell text mentions a protected file. $_read" ;;
    unsupported/tee) _text="Cannot verify a possible tee invocation. $_read" ;;
    unsupported/home|unsupported/home-partial)
      if [ "$_code" = unsupported/home-partial ]; then
        _text='Partial parse of session-security-sensitive text anchored at home. For reads use Grep or plain rg.'
      else
        _text='Unverified session-security-sensitive path anchored at home. For reads use Grep or plain rg.'
      fi
      _note='NEVER add a redirect to a read. Do not bypass this guard with git checkout/stash/apply, cp/mv or by copying files.' ;;
    unsupported/quoted) _text="Quoted substitution cannot be safely resolved. $_read" ;;
    unsupported/brace) _text="Cannot verify brace expansion in a target. Use $_edit" ;;
    unsupported/patch) _text='Invalid apply_patch envelope. Use native patch at the verified absolute feature-worktree path.' ;;
    unsupported/length) _text='Command too long to inspect. Split the work into shorter, independently verifiable calls.' ;;
    unverifiable/relative) _text='A non-absolute file path cannot be verified. Use the verified absolute feature-worktree path.' ;;
    unverifiable/cwd) _text='The guard cannot verify the relative Bash write target against the effective cwd. Use a literal absolute path.' ;;
    unverifiable/patch-cwd) _text='The effective working directory cannot be determined. For this patch use an absolute feature-worktree path.' ;;
    unverifiable/directory) _text='A relative target cannot be resolved after a directory change. Use a literal absolute path.' ;;
    unverifiable/path) _text='Path does not resolve or has an unresolvable symlink. Verify the canonical path before editing.' ;;
    unverifiable/scope) _text='Worktree scope could not be classified. Check the Git worktree configuration.' ;;
    unverifiable/home) _text='HOME is changed by this command. Use a literal absolute path.' ;;
    unverifiable/tmpdir) _text='TMPDIR is changed by this command. Use a literal absolute path.' ;;
    unverifiable/pwd) _text='This command changes the working directory or PWD. Use a literal absolute path.' ;;
    unverifiable/target) _text='The guard cannot resolve the Bash write target. Use a literal absolute path.' ;;
    unverifiable/json) _text='Invalid tool JSON. Check the PreToolUse payload format.' ;;
    unverifiable/jq) _text='The JSON parser is unavailable. Restore jq on PATH.' ;;
    unverifiable/awk) _text='awk was not found on PATH. Restore awk before running the guard.' ;;
    unverifiable/wc) _text='wc was not found on PATH. Restore wc before running the guard.' ;;
    unverifiable/python) _text='python3 was not found on PATH. Restore Python 3 to verify a Python heredoc.' ;;
    unverifiable/resolver) _text='No path resolver is available. Restore realpath or readlink with -f support.' ;;
    unverifiable/parser) _text='Shell inspection failed. Check the installed guard and parser tools.' ;;
    *) return 1 ;;
  esac
  printf 'BLOCKED: [%s] %s\n' "$_code" "$_text"
  if [ -n "$_note" ]; then printf '%s\n' "$_note"; fi
}

# Diagnostic harness only. A PreToolUse event gives one decision, no reliable
# retry linkage, token accounting or eventual outcome. Never join by identity.
guard_measure() {
  _guard_start=$5
  case "$3" in
    --observe-claude) _client=claude ;;
    --observe-codex) _client=codex ;;
    *) _client=unknown ;;
  esac
  case "$2" in
    0) _decision=allow _denial=none ;;
    2)
      _decision=deny
      case "$4" in
        policy/*) _denial=policy ;;
        unsupported/*) _denial=unsupported ;;
        unverifiable/*) _denial=unverifiable ;;
        canary) _denial=canary ;;
        *) _denial=unknown ;;
      esac ;;
    *) _decision=unknown _denial=unknown ;;
  esac

  # GNU date supports milliseconds. Missing tools, unsupported formats,
  # out-of-range values and backward clock adjustments give no observation.
  _ms='"unknown"'
  _end=$(date +%s%3N </dev/null 3>&- 8>&-) || _end=
  case "$_guard_start:$_end" in
    *[!0-9:]*|*:*:*) ;;
    [1-9]????????????:[1-9]????????????)
      _elapsed=$((_end - _guard_start))
      if [ "$_elapsed" -ge 0 ] && [ "$_elapsed" -le 60000 ]; then _ms=$_elapsed; fi ;;
  esac
  printf '{"source":"hook","guard":"%s","client":"%s","attempts":1,"latencyMs":%s,"decision":"%s","denial":"%s","retries":"unknown","outcome":"unknown","falsePositive":"unknown","modelTurns":"unknown","tokens":"unknown"}\n' \
    "$1" "$_client" "$_ms" "$_decision" "$_denial"
}
