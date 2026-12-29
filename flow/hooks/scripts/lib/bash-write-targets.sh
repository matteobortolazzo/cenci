#!/bin/sh
# bash-write-targets.sh -- shared POSIX-sh library backing the PreToolUse
# Bash arms of check-sensitive-files.sh and guard-main-worktree.sh (#795).
# Meant to be `.`-sourced, never executed directly -- it defines functions
# only, has no side effects of its own, and depends on nothing but plain
# POSIX shell builtins (no jq, no external tools, no bash-isms).
#
# Extraction surface (deliberately narrow, matching the ticket's stated
# detection surface): output redirections (`>`, `>>`, `>|`), fd-prefixed and
# combined forms of the same operators (`1>`, `2>`, `&>`, `&>>`, `>&`), and
# every `tee`/`tee -a` operand. Explicitly NOT `cp`, `mv`, `dd of=`, `sed -i`,
# `truncate`, input redirection (`<`), or "any unquoted `>` unless
# allowlisted" -- see the "Named residuals" block below for why those verbs
# are excluded.
#
# Known limitation: a `cat <<EOF` heredoc body containing an unquoted `>` is
# tokenized as a real redirect operator and can produce a spurious
# unresolved-target block, since this tokenizer has no concept of heredoc
# bodies. flow's own conventions already route body text through
# `--body-file` (flow/skills/shell-rules/SKILL.md) rather than heredocs, so
# the documented pipeline is unaffected; callers fail closed (block, naming
# the target) rather than silently misparsing. Heredoc bodies remain
# unmodelled EXCEPT for the bare apply_patch envelope (#1036): a command that
# is the whole, strictly-shaped apply_patch envelope (bare `*** Begin Patch`
# text, or `apply_patch <<'DELIM'`/`<<-"DELIM"`/`<<\DELIM` with a
# non-expanding -- quoted or backslash-escaped -- delimiter) is
# recognized directly by bwt_is_apply_patch_payload/bwt_apply_patch_targets
# below, before the diff body ever reaches this tokenizer.
#
# Threat model and accepted residuals (#795 — read before "fixing" a missing
# construct; this is not an exhaustive bypass list, only the known ones):
#
#   The tokenizer is a PRECISION layer, not a completeness proof. Full shell
#   grammar is deliberately not modelled: heredoc bodies and arbitrary
#   metacharacter gluing tokenize to something that is not a recognized write
#   construct. For those, the guarantee is made by the callers' empty-parse
#   backstop (bwt_zero_parse_suspicious below): when a command looked like it
#   might write (a `>` anywhere, or a delimited `tee` token) but the tokenizer
#   extracted ZERO targets, both guards fall back to scanning the RAW command
#   text for their own sensitive markers and block on a hit. An unmodelled
#   construct therefore costs a false positive (an over-block the agent can
#   rephrase around), never a silent permit. Do not add per-construct parser
#   fixes to chase completeness — that loop does not converge (#795 review
#   rounds 1-5); the backstop is the terminating design.
#
#   Before extraction, bwt_is_read_only recognizes complete read-only
#   commands. This is where a quoted "tee" can be proven to be a pattern,
#   or a Python comparison distinguished from a shell redirect.
#
#   Unquoted brace expansion in WRITE-TARGET position (`tee f{1,2}`,
#   `> f{1..3}`) is no longer a backstop-only case (#810): it is caught
#   directly at extraction and fails the whole call closed with exit code 6
#   (see bwt_extract_targets below), since silently handing back the raw
#   un-expanded literal as "the" target would misreport what bash would
#   actually write to (one word, multiplexed by the shell into several real
#   targets). The remaining residual is brace expansion in COMMAND position
#   for a non-tee verb (e.g. `{cp,x} f` expanding to a `cp`/`x` invocation) —
#   that shape is still out of scope here (tracked separately, #808; do not
#   implement it in this file).
#
#   Named residuals, accepted by settled #795 refinement decisions:
#   - `cp`, `mv`, `dd of=`, `sed -i`, and `truncate` sit entirely outside
#     this detection surface: these hooks do not inspect their write
#     targets at all, so those targets are not protected by these hooks
#     under --dangerously-skip-permissions. Each verb has a distinct
#     target grammar with ambiguous target positions, and supporting them
#     safely would materially expand parser complexity and false-positive
#     risk without justifying the added maintenance cost. Where normal
#     client permission rules are active they may add defense in depth,
#     but they are never the sandbox boundary -- the container itself is.
#     (#808) Modelling `mv` targets would break /cenci:configure's
#     settings.json bootstrap (`mv ~/.claude/settings.json.tmp
#     ~/.claude/settings.json`, skills/configure/phases/guidance-settings.md)
#     unless that flow migrates in the same change; the exact commands are
#     pinned by guard-main-worktree.test.sh (#1074).
#   - Out-of-repo-root targets are allowed by guard-main-worktree.sh's Bash
#     arm outright (Q1a, deliberate — see that script's header).
#   - A command that evades even bwt_has_write_candidate (e.g. an
#     escape-split `t\ee` with no `>` anywhere) never reaches extraction or
#     the backstop and is silently allowed. Closing that would require
#     treating every backslash as suspicious, which was rejected on
#     false-positive grounds; it is a known, documented residual.
#   - apply_patch is modelled ONLY for the bare, strictly-shaped envelope
#     (#1036): the whole command is nothing but `*** Begin Patch ... *** End
#     Patch`, optionally wrapped in a bare `apply_patch <<'DELIM'`/
#     `<<-"DELIM"`/`<<\DELIM` heredoc invocation with a non-expanding (quoted
#     or backslash-escaped) delimiter and nothing else on that line. An
#     apply_patch invocation whose payload is not a readable heredoc at all
#     (`apply_patch < f.patch`, `apply_patch f.patch`) is out of scope and
#     falls back to the tokenizer; a here-STRING form (`apply_patch <<<"$p"`)
#     is recognized-but-unreadable and fails closed (#1045).
#     A SHELL-COMPOSED apply_patch invocation (a `cd`/
#     `&&`/`;`/pipe/subshell/assignment prefix, or any trailing content after
#     the envelope) is an accepted residual: bwt_apply_patch_targets returns
#     9 for that shape and callers fall back unchanged to this tokenizer,
#     which then sees the diff body's own `>`/`tee` text exactly as before
#     -- an arrow-free declared-write body in that shape is silently allowed
#     (documented, unchanged from pre-#1036 behavior), while an arrow-bearing
#     body still blocks (over-block, never a new bypass).
#   - A recognized apply_patch envelope's RELATIVE declared targets are
#     resolved against this hook's own process `$(pwd)` (guard-main-
#     worktree.sh's checked BWT_CWD) ONLY when the call's effective working
#     directory can be shown to equal it (#1212, closing the #1036 Q9
#     residual): tool_name must be exactly "apply_patch" and the payload
#     `cwd` must be an absolute, control-character-free path whose canonical
#     form equals the canonical form of the hook's cwd. Codex's PreToolUse
#     payload omits the per-call `workdir`, so a Bash-routed apply_patch
#     heredoc (tool_name "Bash") or any payload whose cwd differs, is
#     missing, or is malformed exits 2 ("effective working directory cannot
#     be determined; use an absolute feature-worktree path") instead of being
#     joined. What remains: a DIRECT apply_patch call is trusted to run in
#     the session cwd the payload reports, and check-sensitive-files.sh keeps
#     joining relative targets to its own cwd (#1212 Q5), so a symlink that
#     exists only in an invisible workdir is a documented, narrow residual
#     there. Absolute declared targets never needed a cwd.
#   - (#816) The variable/cwd-change scan (bwt_changed_vars) is lexical: a
#     variable name assembled from strings or expansions (for example
#     `declare "${a}OME=/x"`), or an escape- or quote-split name or verb
#     (`H\OME=/x` handed to `export`, escape-split `c\d`, `'c'd`), is not
#     recognized as a change. `~-` (bash reads OLDPWD) and an `OLDPWD=`
#     assignment are not modelled either: `~-` is never expanded and falls to
#     each guard's relative-target policy.
#   - (#816) An ANSI-C-quoted COMMAND word (`$'tee' <path>`) keeps its `$'`
#     and so never matches the basename-"tee" check; it does not arm tee
#     detection, exactly as before #816.
#   - (#816) The command-position `.` rule recognizes only the prefixes
#     listed at bwt_changed_vars: a `.` after a redirection word
#     (`2>/dev/null . f`) or after an option word of `time`/`command`
#     (`time -p . f`), and a `.` built by expansion (`$d f`), are not seen as
#     a source. An assignment prefix is modelled only as NAME=, NAME+=, or
#     NAME[sub]= whose value the previous-word walk reads as ONE word: plain
#     text, single/double/ANSI-C quoted text, a paren-balanced `$( )` (which
#     may hold blanks), a `${ }` with no whitespace or parenthesis inside it
#     (`FOO=${x}`, `FOO=${x:-y}`), or a brace list (`X={a,b}`); a value with
#     an unquoted backtick fails closed. Any other prefix shape is not
#     modelled, including the `${ }` values named in the next entry. A
#     `"$( )"` assignment value with nested quotes is read with the
#     outer-quote rules: when that leaves the paren depth unbalanced the scan
#     fails closed, but a balanced misread is not detected. The continuation
#     join is not escape-aware (`\\<newline>` is joined too), so the second
#     pass can misread text around an escaped backslash at a line end. The
#     gap-1 tee test reads raw span text, so a quote-split `tee` name inside
#     a double-quoted command substitution (`"$(t""ee x)"`) does not count as
#     quoted write-shaped text; dequoting the whole command instead would
#     block `echo "$(date)" | tee /tmp/x`. These checks fail closed on what
#     they detect and never chase per-construct completeness (#795/#810).
#   - (#816) An assignment-prefix word whose unquoted `${ }` value holds
#     whitespace or a parenthesis (`FOO=${x:-a b} . ./env.sh`,
#     `FOO=${x%% *} . f`, `FOO=${x// /_} . f`, `FOO=${x:-(} . f`) hides the
#     command-position `.` after it: the previous-word walk treats the space
#     or paren inside the braces as a word boundary, so it sees only the tail
#     (`b}`, `*}`, `/_}`, `}`), which is not an assignment word, and
#     bwt_changed_vars reports nothing although bash sources the file in this
#     shell. The same value written inside double quotes (`FOO="${x:-a b}"`)
#     is a quoted piece and is caught. Accepted rather than chased: the
#     detection fails closed on what it can see and never chases
#     per-construct completeness (#795/#810), and exploiting this needs a
#     script written by an earlier Bash call for the `.` to source.
#
#   Comparison-context recognition is intentionally narrow, PERMANENTLY
#   (#810, round-3 stabilization review — this is a settled design choice,
#   not a residual gap to keep chasing): a `[[`/`((` is only ever treated as
#   a suppressible comparison-region opener when the character immediately
#   preceding it (skipping only spaces/tabs, never newlines) is
#   start-of-string, `;`, `&`, `|`, or a newline — plus a literal `$`
#   directly before `((`, for `$(( ))` arithmetic expansion specifically.
#   Two prior review rounds tried to widen this to also accept a preceding
#   `)`/`{`/`}` or bare reserved word (`if`, `then`, `do`, ...) on the theory
#   that those positions are "also command position" — each attempt required
#   recursively checking THAT token's own position in turn, an open-ended
#   amount of shell-grammar replication with no natural stopping point (the
#   same "general adversarial shell-grammar sweep" this ticket's scope guard
#   already says not to chase), and each one left a residual gap (confirmed
#   bypasses via `)`-preceded, `do`/`!`-preceded, and brace-preceded `[[`).
#   The fix is to never widen past the minimal, non-recursible set above.
#   The deliberate, permanent consequence: `[[`/`((` used in an embedded or
#   compound-statement position — after `if`/`while`/`do`/`elif`/`else`/`!`,
#   inside `$(...)`, right after a `)`/`{`/`}`, etc. — is NOT recognized as a
#   comparison region at all; the tokenizer falls through to ordinary
#   redirect handling and extracts any `>` inside it as a real write target.
#   This can only ever over-block a legitimate embedded comparison (the
#   agent rephrases, e.g. hoists the `[[ ]]` to its own statement) — it can
#   never under-block, since narrowing the accepted-opener set only shrinks
#   the suppressed span, never grows it. NOTE: this "narrowing can only
#   shrink, never grow, the suppressed span" claim covers the region's
#   BOUNDARY (which openers are even recognized) — it does not, on its own,
#   cover the region's INTERIOR; see the round-5 paragraph below for the
#   interior-specific guarantee that closes that gap.
#
#   (#810 round-5 security review [CRITICAL]): bash performs command
#   substitution (`` `...` ``, `$(...)`) and process substitution (`<(...)`,
#   `>(...)`) INSIDE both `[[ ... ]]` and `(( ... ))` — a redirect or `tee`
#   invocation nested inside such a substitution is a real, executing write,
#   but mark_regions()'s marking loops used to suppress every character
#   position between a recognized opener and its matched closer
#   unconditionally, including the substitution's own contents, so a write
#   hidden inside one was never extracted and never blocked (e.g. `[[
#   $(printf x > /repo/.env) ]]`, `(( $(printf x > /repo/.env; echo 1) > 0
#   ))`, `[[ $(echo p | tee /repo/.env) ]]`). Fixed by re-scanning a
#   candidate region's INTERIOR (the span strictly between the opener and
#   closer) for any unquoted, unescaped substitution marker — a backtick, a
#   `$` immediately followed by `(`, a `<` immediately followed by `(`, or a
#   `>` immediately followed by `(` — before committing to suppress it: a
#   region whose interior contains ANY such marker is not suppressed at all
#   (nothing marked, exactly like the existing unclosed/malformed-closer
#   abandon path), and every character in it falls through to ordinary
#   redirect/tee handling instead. Regions containing a nested
#   command/process substitution are therefore NEVER suppressed — this is
#   the interior-specific guarantee correcting the note above: narrowing the
#   accepted-opener set alone was never sufficient to guarantee no
#   under-blocking, since a region's interior can itself hide a real write
#   regardless of how narrowly its opener is recognized. See
#   has_nested_substitution() below.
#
#   (#810 stabilization): the interior marker described above can appear in
#   two different contexts, and they are handled differently. A marker found
#   in UNQUOTED interior text needs no special mechanism at all: `(`, `)`,
#   and a backtick are already unconditional word-boundary characters in the
#   main tokenizer's ordinary unquoted dispatch, so a bare
#   `$(printf x > /repo/.env)`, `` `printf x > /repo/.env` ``, or
#   `${ printf x > /repo/.env; }` in unquoted position is already tokenized
#   correctly by simply not suppressing the region — the existing unquoted
#   handling takes over and extracts the real target. A marker found INSIDE a
#   double-quoted span within the region's interior is different: bash lets
#   the substitution escape the enclosing double quote for its own real
#   syntax, but this tokenizer's own double-quote handling treats all
#   double-quoted content as opaque and has no safe way to "escape into" the
#   substitution's real syntax mid-scan. Rather than build a precise
#   resume-parsing mechanism for that case (tried and reverted after
#   repeatedly introducing new bugs), this is instead treated as a
#   deliberately blunt, maximally conservative unsupported construct: the
#   WHOLE extraction fails closed with a new distinct exit code, 7 (see
#   bwt_extract_targets), blocking the whole command rather than attempting
#   to precisely resolve what is inside it. See has_nested_substitution()'s
#   return-value convention below for how these two cases are distinguished.
#
#   (#810 round-4 security review): the accepted preceding-char set itself
#   is unchanged (still exactly start-of-string/`;`/`&`/`|`/newline, plus
#   `$` before `((`), but HOW it is determined moved from a stateless
#   backward `substr()` re-scan of the raw command text into mark_regions()'s
#   own single forward pass, which already tracks quote/escape state. Two
#   bugs in the old backward re-scan are fixed by this move: (1) it had no
#   quote/escape awareness, so a backslash-escaped or quoted `;`/`&`/`|`
#   (e.g. `\;`, a literal argument character, never a real separator) was
#   wrongly accepted as a valid boundary; (2) it treated a bare `&`/`|`
#   preceding char as always sufficient, without checking whether that
#   `&`/`|` was itself the tail of a compound redirect operator (`>&`, `<&`,
#   `>|`) rather than a real separator/pipe — `echo hi >| [[ x > /repo/.env
#   ]]` is real bash where `>|` redirects to a file literally named `[[`, so
#   `[[` there is an ordinary WORD, not the reserved conditional token, and
#   the `>` inside is a genuine redirect that must not be suppressed. See
#   mark_regions(), is_boundary_char(), is_opener_boundary(), and
#   is_bracket_command_position() below.
#
#   (#816, gap 1 -- double-quoted substitution outside a comparison region):
#   the exit 7 above covered a double-quoted substitution only INSIDE a
#   `[[ ]]`/`(( ))` interior. Everywhere else the main loop treated
#   double-quoted text as opaque, so `echo ok > /tmp/ok; echo "$(printf x >
#   <root>/AGENTS.md)"` extracted only the decoy, the non-empty result
#   skipped the empty-parse backstop, and the inner write was allowed. The
#   main loop now records two facts as it scans: a substitution marker inside
#   a double-quoted span (a backtick, `$(`, a `${ `/`${|` funsub, `<(`, `>(`),
#   and write-shaped text inside ANY quoted span (single, double, or ANSI-C: a
#   `>` or a delimited `tee`). When both hold, the whole extraction fails
#   closed with exit 7, the same blunt code as the in-region case -- there is
#   still no attempt to resume precise parsing inside the substitution. A
#   substitution with no quoted write-shaped text (`echo "$(date)" >>
#   /tmp/x.log`, `git commit -m "$(printf msg)"`) is unaffected.
#
#   (#816, gap 2 -- ANSI-C quoting): `$'...'` is its own quote state in all
#   five quote-tracking passes (the main loop, mark_regions(),
#   has_nested_substitution(), find_close(), find_close_bracket()). It opens
#   only on an unquoted, unescaped `$` whose logical next character is a
#   single quote; inside it a backslash escapes the next character and an
#   unescaped single quote closes it. Read as plain single quoting, `\'`
#   closed the span early, the quote state drifted from bash's, and a real
#   redirect later in the command looked quoted (`echo $'a\'b' > <path> #'`
#   extracted nothing for <path>). A target word keeps its `$'`, so it stays
#   unresolved (bwt_is_unresolved's `$` test) and blocks. `$'` inside double
#   quotes or after a backslash is not ANSI-C quoting and is unaffected.
#
#   (#816, gap 3 -- variables or cwd changed by the command itself): both
#   guards expand `~`/`$HOME`/`${HOME}`, `$PWD`/`${PWD}`, and
#   `$TMPDIR`/`${TMPDIR}`/`${TMPDIR:-/tmp}` against the HOOK process
#   environment, and check-sensitive-files.sh joins relative targets to its
#   own cwd -- both wrong when the command reassigns that variable or changes
#   directory before the write (`HOME=<root>; echo x > ~/AGENTS.md`,
#   `cd $HOME/.ssh && echo k >> authorized_keys`). bwt_changed_vars scans the
#   raw command once for anything that can change HOME, PWD, TMPDIR, or the
#   cwd (see its header for the exact rule), and the guards consult
#   bwt_target_changed_var per target BEFORE bwt_expand_safe_vars: an
#   allowlisted expansion is honoured only when the same command does not
#   change that variable (or, for `$PWD`, the directory); otherwise the
#   target is blocked. check-sensitive-files.sh also blocks a relative target
#   when the cwd may change. A literal absolute target is never affected, and
#   apply_patch declared targets (never shell-expanded) are outside this
#   check. The same change closed a bare-prefix bug (#816 Q1): an unbraced
#   `$HOMEX`/`$PWDX`/`$TMPDIRX` used to expand as the safe variable plus a
#   suffix while bash reads a different, unset variable; an unbraced name now
#   expands only at a variable-name boundary, so those stay unresolved.
#
#   Recorded over-blocks of the #816 changes (accepted; each only fails
#   closed):
#   - Any bare HOME/PWD/TMPDIR word, or cd/pushd/popd/eval/source text,
#     anywhere in the command (`echo HOME > $HOME/x`) blocks every target
#     that uses the matching expansion.
#   - check-sensitive-files.sh blocks every relative target after a possible
#     cwd change (`cd /x && echo y > out.txt`) in every repo, since the #795
#     sensitive-file arm is unconditional by design. guard-main-worktree.sh
#     already blocks every relative Bash target (#810), so where that guard
#     is active the pair gains no new over-block; in a repo without
#     .cenci/config.json (where it exits 0) the block is new.
#   - `<(`/`>(` inside double quotes counts as a gap-1 marker although bash
#     leaves it inert there, and any quoted `>` counts as write-shaped, so a
#     message built as `-m "$(cat <<EOF ... a -> b ... EOF)"` exits 7. The
#     remedy is a message file (`git commit -F <abs-file>`, `--body-file`).
#   - In a command holding an unquoted `case` word, any unquoted `)` before a
#     standalone `.` counts as a case-pattern terminator (`cp $(pwd) .`).
#   - A subscripted read (`${TMPDIR[0]}`) counts as a change, like the
#     subscripted default assignment (`${TMPDIR[0]:=x}`) it cannot be told
#     apart from cheaply.
#   - A standalone `.` marks all four changed when it follows a reserved
#     word used as an ordinary argument (`grep -rn exec .`, `grep if .`), a
#     closing backtick, or an escaped `\;`, or when a stray unclosed quote
#     (an apostrophe in a comment or heredoc body) appears anywhere in the
#     command.
#   - A standalone `.` marks all four changed when the previous word or
#     argument is longer than the previous-word walk cap of 400 characters,
#     even when it is an ordinary argument (`grep "<450 chars>" . > /tmp/o`):
#     the walk stops at the cap and fails closed instead of reading on.
#
# Functions:
#   bwt_has_write_candidate <command>    -- cheap early-exit predicate
#   bwt_is_read_only <command> <lib-dir> -- complete read-only command
#   bwt_extract_targets <command>        -- emits one target per line
#   bwt_zero_parse_suspicious <command>  -- empty-parse backstop trigger
#   bwt_has_delimited_tee <command>      -- delimited-tee raw-text scan (#810)
#   bwt_is_exempt_device <target>        -- true for /dev/null etc.
#   bwt_expand_safe_vars <target>        -- internal expansion, never eval
#   bwt_changed_vars <command>           -- HOME/PWD/TMPDIR/CWD the command may change (#816)
#   bwt_target_changed_var <target> <set> -- changed variable a target's leading expansion uses (#816)
#   bwt_is_unresolved <expanded-target>  -- true if still unresolved
#   bwt_is_unresolved_literal <target>   -- unresolved test for apply_patch's
#                                           never-expanded literal paths (#1045)
#   bwt_is_apply_patch_payload <command> -- cheap apply_patch pre-filter (#1036)
#   bwt_apply_patch_targets <command>    -- strict apply_patch envelope parser (#1036)
#   bwt_ap_first_line <command>          -- first line only, for safe BLOCKED messages (#1036)
#   bwt_mentions_git_location <command>  -- cheap git location pre-filter (#2073)
#   bwt_has_git_location_override <command> -- GIT_DIR/GIT_WORK_TREE/core.worktree override (#2073)

# ---------------------------------------------------------------------------
# bwt_has_write_candidate <command>
#
# Cheap `case` predicate: returns non-zero (false) when the command contains
# no unquoted-or-not `>` character and no `tee` substring at all, so callers
# can exit 0 before any resolution work. This is deliberately loose (it does
# not attempt quote-awareness) -- a false positive here only costs a full
# bwt_extract_targets parse that then correctly finds no real target; a false
# negative would incorrectly skip a real write target, which this predicate
# is designed never to do (any command containing `tee` or `>` anywhere,
# quoted or not, passes through to the real tokenizer).
bwt_has_write_candidate() {
  case "$1" in
    *'>'* | *tee*) return 0 ;;
    *) return 1 ;;
  esac
}

# Both the literal-search proof and the general tokenizer pass the entire
# string through ENVIRON. Keep #795's dependency and byte limits on BOTH
# paths, below Linux's 128 KiB per-string limit. Check wc's own status
# before trimming its optional leading padding (a pipeline ending in tr
# would mask a failed count). Preserve the tokenizer's distinct exit codes.
bwt_check_input() {
  command -v awk >/dev/null 2>&1 || return 3
  command -v wc >/dev/null 2>&1 || return 5
  _bwt_cmd_len=$(printf '%s' "$1" | wc -c) || return 8
  _bwt_cmd_len=${_bwt_cmd_len#"${_bwt_cmd_len%%[![:space:]]*}"}
  case "$_bwt_cmd_len" in
    '' | *[!0-9]*) return 8 ;;
  esac
  [ "$_bwt_cmd_len" -le 100000 ] || return 4
}

# The shell tokenizer cannot prove targets inside Python source. Only
# inspect a bare python3 heredoc with a quoted delimiter and a possible
# redirect. The helper checks the entire envelope and parses, never runs,
# its body. A missing parser, a crash or unexpected output cannot grant
# permission. Avoid importing from the repository, user site or PYTHONPATH.
# Keep the tokenizer statuses, with 10 for missing Python and 11 for an
# unverified script. Status 9 belongs to the apply_patch parser.
bwt_is_read_only() {
  case "$1" in
    "python3 - <<'"*[!=-]'>'*|'python3 - <<"'*[!=-]'>'*)
      # The sign must be in the body, not a redirect on the command
      # line. Leave arrows (=> and ->) to the usual shell checks.
      _bwt_nl='
'
      case "${1%%"$_bwt_nl"*}" in *'>'*) return 1 ;; esac
      bwt_check_input "$1" || return $?
      command -v python3 >/dev/null 2>&1 || return 10
      _bwt_py=$(BWT_CMD="$1" python3 -I -S -B "$2/python-read.py" 2>/dev/null) || return 8
      case "$_bwt_py" in
        read) return 0 ;;
        unsupported) return 11 ;;
        *) return 8 ;;
      esac
      ;;
    *) bwt_is_literal_search "$1" ;;
  esac
}

# #1765. Prove the whole command before extracting targets. A single-quoted
# argument alone proves nothing: a shell or interpreter can parse it again,
# and even rg can launch a --pre command. Require an exact bare verb, only
# search flags, one literal pattern, and non-option input paths. Consume
# every stage, including the end of the last one. Only the exact stderr
# forms below and filters without output operands may follow a search.
# No quote concatenation, expansions, wrappers or other shell operators.
# Return 0 for a proven search, 1 for a shape requiring ordinary extraction,
# and 3/4/5/8 for a failed inspection. A failure must never become a retry.
bwt_is_literal_search() {
  # Inherited options may change the meaning of the visible arguments
  # (including an rg preprocessor). Never load the config here.
  case "$1" in
    'grep '*|'rg '*) ;;
    *) return 1 ;;
  esac
  bwt_check_input "$1" || return $?
  _bwt_search=$(LC_ALL=C BWT_CMD="$1" awk '
    function boundary() {
      return rest == "" || sub(/^ +/, "", rest) || rest ~ /^(;|&&|[|]|\n)/
    }
    # Consume one whole argument from rest. No escapes in double quotes.
    function argument(   q, n) {
      q = substr(rest, 1, 1)
      if (q == sprintf("%c", 39) || q == "\"") {
        n = index(substr(rest, 2), q)
        if (n <= 1) return 0
        value = substr(rest, 2, n - 1)
        if (value ~ /\n/) return 0
        if (q == "\"" && value ~ /[$`\\!]/) return 0
        rest = substr(rest, n + 2)
      } else {
        if (!match(rest, /^[A-Za-z0-9_.\/][A-Za-z0-9_.\/-]*/)) return 0
        value = substr(rest, 1, RLENGTH)
        rest = substr(rest, RLENGTH + 1)
      }
      return boundary()
    }
    function search(first,   rg, flags, files) {
      rg = sub(/^rg +/, "", rest)
      if (!rg && !sub(/^grep +/, "", rest)) return 0
      if (ENVIRON[rg ? "RIPGREP_CONFIG_PATH" : "GREP_OPTIONS"] != "") return 0
      while (substr(rest, 1, 1) == "-") {
        if (++flags > 16) return 0
        if (sub(/^(-[nFiIvH]+|--fixed-strings|--line-number|--ignore-case|--invert-match) +/, "", rest)) continue
        if (sub(/^-[mABC] *[0-9]+ +/, "", rest)) continue
        if (rg && sub(/^(-g|--glob) +/, "", rest) && argument() &&
            value ~ /^[a-zA-Z0-9_.*!][a-zA-Z0-9_.*!\/-]*$/) continue
        return 0
      }
      if (!argument() || value ~ /^-/) return 0
      while (rest != "" && rest !~ /^(;|&&|[|]|\n)/) {
        if (sub(/^2>([&]1|\/dev\/null)/, "", rest)) {
          if (!boundary()) return 0
          break
        }
        if (++files > 64 || !argument() || value !~ /^[A-Za-z0-9_.\/][ A-Za-z0-9_.\/-]*$/) return 0
      }
      return !first || files > 0
    }
    function literal(cmd,   stages) {
      if (cmd ~ /[^ -~\n]/) return 0
      rest = cmd
      if (!search(1)) return 0
      while (rest != "") {
        if (++stages > 8) return 0
        if (sub(/^(;|&&|\n) */, "", rest)) {
          if (!search(1)) return 0
          continue
        }
        if (!sub(/^[|] +/, "", rest)) return 0
        if (sub(/^(cat|wc +-l|(head|tail)( +-(n +)?[0-9]+)?)/, "", rest)) {
          if (!boundary()) return 0
          continue
        }
        if (!search(0)) return 0
      }
      return 1
    }
    BEGIN { print (literal(ENVIRON["BWT_CMD"]) ? "literal-search" : "extract") }
  ') || return 8
  case "$_bwt_search" in
    literal-search) return 0 ;;
    extract) return 1 ;;
    *) return 8 ;;
  esac
}

# ---------------------------------------------------------------------------
# bwt_zero_parse_suspicious <command>
#
# Empty-parse backstop trigger (#795): callers invoke this ONLY after
# bwt_extract_targets succeeded (exit 0) yet emitted zero targets. Zero
# targets is byte-identical for "this command genuinely writes nothing" and
# "the tokenizer met a construct it does not model" -- this predicate is the
# observable proxy separating the two. True (suspicious -- the caller should
# scan the raw command text for its own sensitive markers and block on a
# hit) when the command contains any `>` character at all, or a DELIMITED
# `tee` token (a literal `tee` not embedded inside a longer
# alphanumeric/underscore word).
#
# The tee half is deliberately narrower than bwt_has_write_candidate's
# `*tee*` substring match: an alnum-embedded "tee" (`sixteen`, `steel`,
# `committee`, `guarantee`) can never invoke tee under any shell parse -- no
# expansion mechanism splits a plain alphanumeric word -- so treating those
# as suspicious would turn every `grep guarantee <abs-path>` into a block.
# Every construct that CAN actually execute tee keeps the literal substring
# "tee" adjacent to a non-word character (`{tee,cat}`, `$(tee ...)`,
# `\tee`, `''tee`), all of which this delimited match still catches. (An
# escape-SPLIT `t\ee` contains no contiguous "tee" substring at all and
# already evades bwt_has_write_candidate upstream -- a documented residual,
# see the header; it is not reachable here.)
#
# The `>` half stays a plain substring check: a quoted `>` with zero parsed
# targets only costs a raw-marker scan, and only blocks when that scan hits
# a sensitive marker -- an accepted, narrow false-positive surface.
#
# The tee half delegates to bwt_has_delimited_tee (below), which runs the
# delimited-tee scan in awk (already a hard dependency of
# bwt_extract_targets, which necessarily ran before any caller reaches this
# predicate) and fails closed (reports a delimited tee -- "suspicious") if
# awk vanished from PATH in between.
bwt_zero_parse_suspicious() {
  case "$1" in
    *'>'*) return 0 ;;
  esac
  bwt_has_delimited_tee "$1"
}

# ---------------------------------------------------------------------------
# bwt_has_delimited_tee <command>
#
# True when <command>'s raw text contains a DELIMITED `tee` token (a literal
# `tee` not embedded inside a longer alphanumeric/underscore word) -- e.g.
# `{tee,cat}`, `$(tee ...)`, `` `tee ...` ``, `\tee`, `''tee`. False for an
# alnum-embedded "tee" (`sixteen`, `steel`, `committee`, `guarantee`): no
# expansion mechanism splits a plain alphanumeric word, so those can never
# invoke tee under any shell parse -- treating them as suspicious would turn
# every `grep guarantee <abs-path>` into a block. (An escape-SPLIT `t\ee`
# contains no contiguous "tee" substring at all and already evades
# bwt_has_write_candidate upstream -- a documented residual, see the file
# header; it is not reachable here.)
#
# Extracted from bwt_zero_parse_suspicious's original tee-detection logic
# (#810) so guard-main-worktree.sh's zero-parse backstop can invoke this
# signal directly: a zero-parse command containing a delimited tee token must
# block unconditionally there, since the tee's target may be RELATIVE to the
# main worktree -- with no repo-root string anywhere in the raw text for the
# root-mention scan to find (the "absence of a root string" backstop is
# necessary but not sufficient evidence of an out-of-root write).
#
# If `awk` is missing from PATH, fails closed: reports a delimited tee found
# (true) rather than silently reporting none.
bwt_has_delimited_tee() {
  case "$1" in
    *tee*) ;;
    *) return 1 ;;
  esac
  command -v awk >/dev/null 2>&1 || return 0
  BWT_CMD="$1" awk 'BEGIN {
    if (ENVIRON["BWT_CMD"] ~ /(^|[^A-Za-z0-9_])tee([^A-Za-z0-9_]|$)/) exit 0
    exit 1
  }'
}

# ---------------------------------------------------------------------------
# bwt_has_reparse_verb <command>
#
# True (0) when <command>'s raw text contains a DELIMITED token naming a verb
# that hands text to a SECOND parse -- another shell (`eval`, `sh -c`), an
# embedded interpreter with its own write primitives (`awk 'print > f'`,
# `perl`, `python`), or a wrapper that executes a command string assembled
# from its own arguments (`xargs`, `find -exec`, `ssh`, `sudo`).
#
# This exists for exactly one purpose: bounding bwt_zero_parse_inert below.
# "Every `>` in this command is quoted" can NEVER mean "this command writes
# nothing" while a re-parse verb is present, because quoted text handed to a
# second parse is precisely what the callers empty-parse backstop exists to
# catch -- `eval "echo x > <root>/AGENTS.md"` has no path-write syntax at
# THIS parse level and really does write.
#
# Deliberately a DENYLIST, and deliberately NOT exhaustive: it is the guard
# on a widening (a case that would otherwise be blocked becoming allowed), so
# a verb missing from it costs one layer of defense in depth on a path that
# already has documented holes -- never a change to the load-bearing parsed-
# target path, which is unaffected by any of this. Fail-closed in the same
# direction as bwt_has_delimited_tee: awk missing -> return 0 (assume a verb
# is present -> not inert -> the caller keeps its pre-#1084 behavior).
#
# Word boundaries exclude [A-Za-z0-9_-] on both sides, so `node_modules`,
# `sh-utils`, and `findme` do not match, while `/bin/sh` and `$(eval ...)`
# do -- `/`, `.`, `$`, and quotes are all boundaries.
#
# NOT included, as a deliberate FP/coverage trade: `git`, `npm`, `make`, and
# similar VCS/build wrappers. Each has some re-parsing corner (`git submodule
# foreach`, an npm script), but including them would keep blocking the very
# commands agents issue most (`git -C <root> diff 2>&1`), and this guard
# already does not model git's write verbs (`checkout`, `stash`) at all --
# see the "Named residuals" block in this file's header.
bwt_has_reparse_verb() {
  command -v awk >/dev/null 2>&1 || return 0
  BWT_CMD="$1" awk 'BEGIN {
    verbs = "eval|exec|source|sh|bash|zsh|ksh|dash|ash|csh|tcsh|fish"
    verbs = verbs "|xargs|env|nohup|timeout|watch|sudo|su|doas|setsid"
    verbs = verbs "|unshare|chroot|stdbuf|nice|ionice"
    verbs = verbs "|ssh|docker|podman|kubectl"
    verbs = verbs "|awk|gawk|mawk|nawk|sed|perl|python|python2|python3"
    verbs = verbs "|ruby|node|deno|bun|php|lua|tclsh|Rscript"
    verbs = verbs "|find|parallel"
    if (ENVIRON["BWT_CMD"] ~ "(^|[^A-Za-z0-9_-])(" verbs ")([^A-Za-z0-9_-]|$)") exit 0
    exit 1
  }'
}

# ---------------------------------------------------------------------------
# bwt_has_unmodelled_write_verb <command>
#
# True (0) when <command>'s raw text contains a DELIMITED token naming a verb
# that writes files WITHOUT any redirect or `tee` syntax -- `cp`, `mv`,
# `dd`, `sed -i`-style in-place editors, `rm`, `mkdir`, `patch`, and friends.
# This tokenizer deliberately does not model any of them (see the "Named
# residuals" block in this file's header, and #808).
#
# The second bound on bwt_zero_parse_inert below, and the reason it never
# REMOVES coverage that exists today. A command like
# `cp <root>/x <root>/AGENTS.md` contains no `>` and no `tee`, so
# bwt_has_write_candidate rejects it upstream and the callers backstop is
# never reached at all -- but the same command with a stray `2>&1` appended
# does reach it, and blocks on the root-mention scan. That coverage is
# incidental (it depends on an unrelated fd-dup being present), yet it is
# real, and #1084's widening must not silently drop it: an inert command
# must name no write verb either.
#
# Same fail-closed direction and word-boundary rules as
# bwt_has_reparse_verb above.
bwt_has_unmodelled_write_verb() {
  command -v awk >/dev/null 2>&1 || return 0
  BWT_CMD="$1" awk 'BEGIN {
    verbs = "cp|mv|dd|truncate|install|rsync|ln|patch"
    verbs = verbs "|rm|rmdir|mkdir|touch|chmod|chown|chgrp"
    verbs = verbs "|tar|unzip|gzip|gunzip|zip"
    if (ENVIRON["BWT_CMD"] ~ "(^|[^A-Za-z0-9_-])(" verbs ")([^A-Za-z0-9_-]|$)") exit 0
    exit 1
  }'
}

# ---------------------------------------------------------------------------
# bwt_zero_parse_inert <command>
#
# True (0) only when <command> is PROVABLY inert: the tokenizer completed a
# clean scan, recognized no path-writing syntax at all (see the "writesyntax"
# output mode of bwt_extract_targets), and the raw text names neither a
# re-parse verb nor an unmodelled write verb. A caller may then skip its
# empty-parse backstop entirely.
#
# PRECONDITION: call this ONLY after bwt_extract_targets returned 0 with zero
# targets -- it is the refinement of that ambiguous state (#1084), not a
# standalone write test. On any other input the answer is meaningless.
#
# WHY THIS IS NEEDED: zero targets is byte-identical for "this command
# genuinely writes nothing" and "the tokenizer met a construct it does not
# model", and bwt_zero_parse_suspicious separates them with a quoting-blind
# `*'>'*` substring test. That test matches a PCRE lookaround
# (`grep -oP '(?<=>)...'`), an HTML tag in a search pattern (`grep '<div>'`),
# and an fd-dup (`2>&1`) -- so a read-only command naming the repo root was
# blocked with remediation text instructing the agent to "rewrite using a
# plain, directly-parseable redirect", i.e. to invent a write it never
# intended. The tokenizer already tracks quote state and region suppression
# precisely enough to answer this; it simply never reported it.
#
# FAIL-CLOSED IN EVERY DIRECTION: awk or wc missing, a command too long to
# inspect, a brace-expansion or nested-substitution fail-closed exit, or any
# unexpected output all yield 1 (not inert), which restores the caller's
# exact pre-#1084 behavior. Proving inertness is the only path to 0.
bwt_zero_parse_inert() {
  # Ordered cheapest-first: each raw-text verb scan needs one awk exec, the
  # tokenizer needs a full re-scan of the command.
  if bwt_has_reparse_verb "$1"; then
    return 1
  fi
  if bwt_has_unmodelled_write_verb "$1"; then
    return 1
  fi
  # Explicitly checked, never unchecked command substitution on this
  # security-critical path (root AGENTS.md): bwt_extract_targets fails closed
  # with 3/4/5/6/7/8 and emits nothing, and an empty or unexpected value can
  # never equal "0" below, so both failure shapes land on "not inert".
  if ! _bwt_inert_ws=$(bwt_extract_targets "$1" writesyntax); then
    return 1
  fi
  [ "$_bwt_inert_ws" = "0" ] || return 1
  return 0
}

# ---------------------------------------------------------------------------
# bwt_is_exempt_device <target>
#
# True for /dev/null, /dev/stdout, /dev/stderr, and /dev/fd/* -- flow's own
# documented commands redirect stderr through these pervasively (e.g.
# `2>/dev/null`) and must never be blocked.
# /dev/fd/* is matched only when the suffix after "/dev/fd/" is purely
# numeric (real /dev/fd/N targets are always all-digits) -- a raw prefix-glob
# match against the un-canonicalized target would let a traversal payload
# like `/dev/fd/../../../etc/passwd` masquerade as an exempt device and skip
# every downstream check.
bwt_is_exempt_device() {
  case "$1" in
    /dev/null | /dev/stdout | /dev/stderr) return 0 ;;
    /dev/fd/*)
      _bwt_fdnum="${1#/dev/fd/}"
      case "${_bwt_fdnum}" in
        '' | *[!0-9]*) return 1 ;;
        *) return 0 ;;
      esac
      ;;
    *) return 1 ;;
  esac
}

# ---------------------------------------------------------------------------
# bwt_expand_safe_vars <target>
#
# Internal (never `eval`) expansion of a fixed safe-var allowlist:
# `${TMPDIR:-/tmp}`, `$TMPDIR`, `${TMPDIR}`, `$HOME`, `${HOME}`, `$PWD`,
# `${PWD}`. `$TMPDIR`/`${TMPDIR}` (and the `$TMPDIR` half of the `:-/tmp}`
# fallback form) expand only when TMPDIR is set, absolute, and resolves to an
# existing directory -- the same checks guard-main-worktree.sh applies to
# $TMPDIR today (#749). `${TMPDIR:-/tmp}` uses $TMPDIR when it passes those
# checks, falls back to the literal `/tmp` when TMPDIR is unset/empty, and is
# left UNRESOLVED (unexpanded) when TMPDIR is set but fails the checks --
# never silently substitutes a wrong value. $HOME/$PWD need only be set and
# absolute (no existing-directory requirement). Any other value (including
# an unrecognized $VAR) is returned unchanged; bwt_is_unresolved is
# responsible for deciding whether the (possibly still-unexpanded) result is
# safe to use.
bwt_expand_safe_vars() {
  _bwt_in="$1"

  # Tilde expansion (#795): a leading unquoted `~` mirrors the $HOME branch
  # below -- expand only when HOME is set and absolute, else return the
  # input unchanged. Without this, a literal `~/.claude/settings.json`
  # target mis-canonicalizes to an in-root relative path and over-blocks,
  # breaking the /cenci:configure pattern that guard-main-worktree.sh's Q1a
  # out-of-root allowance exists for. Only the bare `~` / `~/...` forms are
  # handled (`~user/...` stays literal, same as any unrecognized form). A
  # QUOTED or escaped leading tilde never reaches this branch: the tokenizer
  # emits it as `./~...` (see the wtilde note in bwt_extract_targets), since
  # real shells do not tilde-expand a quoted `~` and expanding it here would
  # misclassify an in-root literal-`~` write as out-of-root.
  case "${_bwt_in}" in
    '~' | '~/'*)
      if [ -n "${HOME:-}" ]; then
        case "${HOME}" in
          /*)
            if [ "${_bwt_in}" = '~' ]; then
              printf '%s\n' "${HOME%/}"
            else
              printf '%s%s\n' "${HOME%/}" "${_bwt_in#'~'}"
            fi
            return 0
            ;;
        esac
      fi
      printf '%s\n' "${_bwt_in}"
      return 0
      ;;
  esac

  case "${_bwt_in}" in
    '${TMPDIR:-/tmp}'*)
      _bwt_suffix="${_bwt_in#'${TMPDIR:-/tmp}'}"
      if [ -n "${TMPDIR:-}" ]; then
        case "${TMPDIR}" in
          /*)
            if [ -d "${TMPDIR}" ]; then
              printf '%s%s\n' "${TMPDIR%/}" "${_bwt_suffix}"
              return 0
            fi
            ;;
        esac
        printf '%s\n' "${_bwt_in}"
        return 0
      fi
      printf '/tmp%s\n' "${_bwt_suffix}"
      return 0
      ;;
  esac

  case "${_bwt_in}" in
    '${TMPDIR}'*)
      _bwt_suffix="${_bwt_in#'${TMPDIR}'}"
      if [ -n "${TMPDIR:-}" ]; then
        case "${TMPDIR}" in
          /*)
            if [ -d "${TMPDIR}" ]; then
              printf '%s%s\n' "${TMPDIR%/}" "${_bwt_suffix}"
              return 0
            fi
            ;;
        esac
      fi
      printf '%s\n' "${_bwt_in}"
      return 0
      ;;
    # Unbraced forms expand only at a variable-name boundary (#816 Q1): bash
    # reads `$TMPDIRX` as the different, unset variable TMPDIRX, so a name
    # character after the bare name leaves the target unexpanded (and
    # unresolved) instead of being misread as `$TMPDIR` plus a suffix.
    '$TMPDIR' | '$TMPDIR'[!A-Za-z0-9_]*)
      _bwt_suffix="${_bwt_in#'$TMPDIR'}"
      if [ -n "${TMPDIR:-}" ]; then
        case "${TMPDIR}" in
          /*)
            if [ -d "${TMPDIR}" ]; then
              printf '%s%s\n' "${TMPDIR%/}" "${_bwt_suffix}"
              return 0
            fi
            ;;
        esac
      fi
      printf '%s\n' "${_bwt_in}"
      return 0
      ;;
    '${HOME}'*)
      _bwt_suffix="${_bwt_in#'${HOME}'}"
      if [ -n "${HOME:-}" ]; then
        case "${HOME}" in
          /*)
            printf '%s%s\n' "${HOME%/}" "${_bwt_suffix}"
            return 0
            ;;
        esac
      fi
      printf '%s\n' "${_bwt_in}"
      return 0
      ;;
    '$HOME' | '$HOME'[!A-Za-z0-9_]*)
      _bwt_suffix="${_bwt_in#'$HOME'}"
      if [ -n "${HOME:-}" ]; then
        case "${HOME}" in
          /*)
            printf '%s%s\n' "${HOME%/}" "${_bwt_suffix}"
            return 0
            ;;
        esac
      fi
      printf '%s\n' "${_bwt_in}"
      return 0
      ;;
    '${PWD}'*)
      _bwt_suffix="${_bwt_in#'${PWD}'}"
      if [ -n "${PWD:-}" ]; then
        case "${PWD}" in
          /*)
            printf '%s%s\n' "${PWD%/}" "${_bwt_suffix}"
            return 0
            ;;
        esac
      fi
      printf '%s\n' "${_bwt_in}"
      return 0
      ;;
    '$PWD' | '$PWD'[!A-Za-z0-9_]*)
      _bwt_suffix="${_bwt_in#'$PWD'}"
      if [ -n "${PWD:-}" ]; then
        case "${PWD}" in
          /*)
            printf '%s%s\n' "${PWD%/}" "${_bwt_suffix}"
            return 0
            ;;
        esac
      fi
      printf '%s\n' "${_bwt_in}"
      return 0
      ;;
  esac

  printf '%s\n' "${_bwt_in}"
}

# ---------------------------------------------------------------------------
# bwt_changed_vars <command>
#
# Raw-text scan (#816 gap 3) for anything in <command> that can change, before
# a write, one of the values bwt_expand_safe_vars resolves against the HOOK
# process environment. Prints zero or more of HOME, PWD, TMPDIR, CWD, one per
# line, always in that order. CWD means the working directory itself may
# change, which matters to a caller that joins relative targets to its own
# cwd. Callers run it once per hook call with the checked `if ! X=$(...)`
# pattern and, per target, ask bwt_target_changed_var whether that target
# depends on a changed value.
#
# Detection rules, all lexical and all deliberately over-matching:
#   - A bare HOME/PWD/TMPDIR word, delimited by [^A-Za-z0-9_] on both sides,
#     marks that variable changed. This covers assignment, export, declare,
#     typeset, local, readonly, unset, read, printf -v, and for-in. A read is
#     skipped: the name preceded by `$`, or by `{` with a `$` before it --
#     except that `${NAME=` and `${NAME:=` assign defaults and count as a
#     change, as does `${NAME[` (a subscripted default such as
#     `${NAME[0]:=x}` assigns the scalar; a subscripted read is an accepted
#     over-block). Any other occurrence (`echo HOME`, `${#HOME}`) is an
#     accepted over-block.
#   - cd, pushd, and popd (delimited by [^A-Za-z0-9_-]) mark PWD and CWD.
#   - eval, source, and a command-position `.` hand text to a second parse in
#     THIS shell, so they mark all four. A `.` counts when it is a standalone
#     word (optionally wrapped in quotes or a backslash, which bash removes)
#     followed by whitespace or end of string, and the token before it
#     (spaces/tabs skipped) is start of string, one of ; & | ( { a backtick
#     ! or a newline, a reserved/prefix word (then do else elif if while
#     until command builtin exec time; command and builtin also after quote
#     removal, as in `\command` or `"builtin"`), or an assignment word
#     (NAME=, NAME+=, NAME[sub]=) read quote- and paren-aware. Its value is
#     recognized when it is plain text, quoted text (`FOO="a b"`), a
#     paren-balanced `$( )` (`FOO=$(x y)`), a `${ }` with no whitespace or
#     parenthesis inside it (`FOO=${x}`, `FOO=${x:-y}`), or a brace list
#     (`X={a,b}`). An unquoted `${ }` value that holds whitespace or a paren
#     (`FOO=${x:-a b}`, `FOO=${x%% *}`, `FOO=${x:-(}`) is NOT: the walk stops
#     at that space or paren, and the dot after it is missed (a named
#     residual in the file header). That previous-word walk fails closed on
#     an unquoted backtick, on a paren depth still open at the start of the
#     string, or past 400 characters (so a long ordinary argument before a
#     standalone `.` over-blocks). A backslash-newline is a blank, not a
#     separator.
#     A standalone `.` anywhere also fails closed when a quote span is still
#     open at end of string. An unquoted `)`
#     counts only when the command also holds an unquoted `case` word (a
#     case-pattern terminator). `find . -name x`, `git add .`, `grep "x" .`,
#     and `cp $(pwd) .` do not match. A `.` inside quoted or escaped text
#     counts only when it is the whole quoted unit (`\.`, or `.` alone in
#     single, double, or ANSI-C quotes), which bash dequotes into the dot
#     builtin; a `.` within longer quoted text (`jq 'if .a then . else .
#     end'`, `echo "then . y"`) cannot source anything in this shell --
#     re-parsing that text needs eval (already a verb here) or a child shell
#     (`sh -c`), which cannot change this shell anyway.
#   - Other re-parse verbs (timeout, env, xargs, sh -c, ...) run a CHILD
#     process, which cannot change this shell's variables or cwd, so they are
#     deliberately not included.
#   - Every rule runs on the raw text and, when it holds any, again on the
#     text with each backslash-newline pair removed (bash removes an
#     unescaped one before it tokenizes), so `HO\<newline>ME=`,
#     `c\<newline>d`, and `.\<newline> f` are caught. That join is not
#     escape-aware: it also removes an escaped backslash followed by a real
#     newline (`\\<newline>`), so the second pass can misread such text
#     (a named residual in the file header). The results are OR-ed: the
#     second pass can only add detections.
#
# Fails closed: if awk is missing it prints all four (and returns 0), the
# same direction as bwt_has_reparse_verb. Any other awk failure returns
# non-zero, which callers treat as a block.
bwt_changed_vars() {
  if ! command -v awk >/dev/null 2>&1; then
    printf '%s\n' HOME PWD TMPDIR CWD
    return 0
  fi
  BWT_CMD="$1" awk '
    BEGIN {
      sq = sprintf("%c", 39)
      dq = sprintf("%c", 34)
      bsl = sprintf("%c", 92)
      nl = sprintf("%c", 10)
      # Separator characters that put the following word in command position.
      # A `)` is handled on its own in has_dot_command (case patterns only).
      sep = ";&|({`!" nl
      all = chhome = chpwd = chtmp = chcwd = 0

      # Scan the raw text, then (when it has any) the text with every
      # backslash-newline removed, as bash does before it tokenizes. The
      # results are OR-ed, so the second pass can only add detections.
      cmd = ENVIRON["BWT_CMD"]
      scan()
      joined = join_lines(cmd)
      if (joined != cmd) {
        cmd = joined
        split("", qclose)
        scan()
      }

      if (all) chhome = chpwd = chtmp = chcwd = 1
      if (chhome) print "HOME"
      if (chpwd) print "PWD"
      if (chtmp) print "TMPDIR"
      if (chcwd) print "CWD"
      exit 0
    }

    # scan(): one pass of every rule over the current cmd, OR-ing the flags.
    function scan() {
      n = length(cmd)
      if (cmd ~ /(^|[^A-Za-z0-9_-])(eval|source)([^A-Za-z0-9_-]|$)/) all = 1
      if (!all && has_dot_command()) all = 1
      if (name_changed("HOME")) chhome = 1
      if (name_changed("PWD")) chpwd = 1
      if (name_changed("TMPDIR")) chtmp = 1
      if (cmd ~ /(^|[^A-Za-z0-9_-])(cd|pushd|popd)([^A-Za-z0-9_-]|$)/) chpwd = chcwd = 1
    }

    # join_lines(s): s with every backslash-newline pair removed. Naive about
    # quoting, which is safe here: its result only ever adds detections.
    function join_lines(s,   out, p) {
      out = ""
      while ((p = index(s, bsl nl)) > 0) {
        out = out substr(s, 1, p - 1)
        s = substr(s, p + 2)
      }
      return out s
    }

    # name_changed(name): 1 when any delimited occurrence of name is not a
    # plain read (see the function header above for the rule).
    function name_changed(name,   start, pos, at, len, before, before2, after, after2) {
      len = length(name)
      start = 1
      while ((pos = index(substr(cmd, start), name)) > 0) {
        at = start + pos - 1
        start = at + 1
        before = (at > 1) ? substr(cmd, at - 1, 1) : ""
        after = (at + len <= n) ? substr(cmd, at + len, 1) : ""
        if (before ~ /[A-Za-z0-9_]/ || after ~ /[A-Za-z0-9_]/) continue
        if (before == "$") continue
        before2 = (at > 2) ? substr(cmd, at - 2, 1) : ""
        if (before == "{" && before2 == "$") {
          after2 = (at + len + 1 <= n) ? substr(cmd, at + len + 1, 1) : ""
          # A subscript (`${NAME[0]:=x}`) may assign the scalar: a change.
          if (after == "=" || after == "[" || (after == ":" && after2 == "=")) return 1
          continue
        }
        return 1
      }
      return 0
    }

    # mark_quotes(): records, per position, whether the character is quoted.
    # qin[k] is 1 for a character inside a single, double, or ANSI-C span,
    # or escaped by a backslash anywhere; qopen[k] is the position of the
    # opening quote of the span holding k (0 when unquoted); qclose[o] is
    # the position of the quote that closes the span opened at o. Same quote
    # rules as the bwt_extract_targets passes, including a `$` separated from
    # its ANSI-C quote by backslash-newline pairs (see dollar_before()).
    # Returns the quote state at end of string (non-zero: a span is open).
    function mark_quotes(   k, c, q, o, esc) {
      q = 0
      o = 0
      esc = 0
      for (k = 1; k <= n; k++) {
        c = substr(cmd, k, 1)
        qin[k] = 0
        qopen[k] = 0
        if (esc) { qin[k] = 1; qopen[k] = o; esc = 0; continue }
        if (q == 1) {
          if (c == sq) { qclose[o] = k; q = 0; o = 0 }
          else { qin[k] = 1; qopen[k] = o }
          continue
        }
        if (q == 2 || q == 3) {
          if ((q == 2 && c == dq) || (q == 3 && c == sq)) { qclose[o] = k; q = 0; o = 0; continue }
          qin[k] = 1
          qopen[k] = o
          if (c == bsl) esc = 1
          continue
        }
        if (c == bsl) { esc = 1; continue }
        if (c == sq) { q = dollar_before(k) ? 3 : 1; o = k; continue }
        if (c == dq) { q = 2; o = k; continue }
      }
      return q
    }

    # dollar_before(k): 1 when the character before position k, skipping
    # backslash-newline pairs (removed by bash before tokenizing), is an
    # unquoted, unescaped `$` -- so the quote at k opens an ANSI-C span.
    function dollar_before(k,   p) {
      p = k - 1
      while (p >= 2 && substr(cmd, p, 1) == nl && substr(cmd, p - 1, 1) == bsl) p -= 2
      return (p >= 1 && substr(cmd, p, 1) == "$" && !qin[p])
    }

    # has_dot_command(): 1 when some `.` word sits in command position. A
    # quoted or escaped `.` counts only when it is the WHOLE quoted unit --
    # `\.` from unquoted text, or a span holding nothing but the dot (`.`
    # in single, double, or ANSI-C quotes) -- since bash removes those
    # quotes and runs the dot builtin. A `.` that is part of longer quoted
    # text (a jq filter, an echo message) cannot source anything in THIS
    # shell. The previous word is read quote- and paren-aware, so a quoted
    # or `$( )` piece stays inside it: only a reserved/prefix word or a
    # NAME=value assignment (`FOO="a b"`, `FOO=$(x y)`) qualifies, never an
    # ordinary argument (`grep "x" .`, `cp $(pwd) .`). An unquoted `)` right
    # before the dot counts only when the command has an unquoted `case`
    # word, as a case-pattern terminator.
    function has_dot_command(   k, r, l, j, e, rc, lc, pc, w, o, c, d, casectx, wb) {
      # A quote span still open at end of string (a stray apostrophe in a
      # comment or heredoc) may hide a standalone dot: fail closed.
      if (mark_quotes() && cmd ~ /(^|[ \t\n;&|(){`!])[.]([ \t\n]|$)/) return 1
      casectx = unquoted_case()
      # Word boundaries for the previous-word walk-back; `{`, `!`, and `(`
      # are ordinary characters inside a word (`X={a,b}`, `FOO=${x}`).
      wb = " \t;&|<>" nl
      for (k = 1; k <= n; k++) {
        if (substr(cmd, k, 1) != ".") continue
        if (qin[k]) {
          o = qopen[k]
          if (o == 0) {
            if (!(k > 1 && substr(cmd, k - 1, 1) == bsl && !qin[k - 1])) continue
          } else if (o != k - 1 || qclose[o] != k + 1) {
            continue
          }
        }
        r = k + 1
        while (r <= n && (substr(cmd, r, 1) == sq || substr(cmd, r, 1) == dq)) r++
        rc = (r <= n) ? substr(cmd, r, 1) : ""
        if (rc != "" && rc != " " && rc != "\t" && rc != nl) continue
        l = k - 1
        while (l >= 1 && index(sq dq bsl "$", substr(cmd, l, 1)) > 0) l--
        if (l < 1) return 1
        lc = substr(cmd, l, 1)
        if (lc == ")") { if (casectx && !qin[l]) return 1; continue }
        # An escaped newline (a continuation) is whitespace, not a separator.
        if (index(sep, lc) > 0 && !is_blank(l)) return 1
        if (!is_blank(l)) continue
        j = l
        while (j >= 1 && (is_blank(j) || (substr(cmd, j, 1) == bsl && is_blank(j + 1)))) j--
        if (j < 1) return 1
        pc = substr(cmd, j, 1)
        if (pc == ")" && casectx && !qin[j]) return 1
        if (index(sep, pc) > 0) return 1
        # Walk back over the previous word, quote- and paren-aware. A
        # backtick, a depth still open at the start, or a walk longer than
        # the cap fails closed (the cap keeps the scan linear in practice).
        e = j
        d = 0
        while (j >= 1) {
          if (e - j > 400) return 1
          c = substr(cmd, j, 1)
          if (!qin[j]) {
            if (c == "`") return 1
            if (c == ")") d++
            else if (c == "(") { if (d == 0) break; d-- }
            else if (d == 0 && index(wb, c) > 0) break
          }
          j--
        }
        if (d > 0) return 1
        w = substr(cmd, j + 1, e - j)
        if (w ~ /^(then|do|else|elif|if|while|until|command|builtin|exec|time)$/) return 1
        if (w ~ /^[A-Za-z_][A-Za-z0-9_]*(\[[^]]*\])?\+?=/) return 1
        # Quote removal turns `\command`, `"command"`, or a single-quoted
        # builtin into the builtin itself (not so for the reserved word time).
        gsub("[" sq dq bsl bsl "]", "", w)
        if (w ~ /^(command|builtin)$/) return 1
      }
      return 0
    }

    # is_blank(p): 1 for a space or tab, or a backslash-escaped newline (a
    # continuation, which bash removes).
    function is_blank(p,   c) {
      c = substr(cmd, p, 1)
      return (c == " " || c == "\t" || (c == nl && qin[p] && p > 1 && substr(cmd, p - 1, 1) == bsl))
    }

    # unquoted_case(): 1 when cmd holds a delimited, unquoted `case` word.
    function unquoted_case(   s, off, p) {
      s = cmd
      off = 0
      while (match(s, /(^|[^A-Za-z0-9_-])case([^A-Za-z0-9_-]|$)/)) {
        p = off + RSTART + (substr(s, RSTART, 4) == "case" ? 0 : 1)
        if (!qin[p]) return 1
        off = p
        s = substr(cmd, p + 1)
      }
      return 0
    }
  '
}

# ---------------------------------------------------------------------------
# bwt_target_changed_var <raw-target> <changed-set>
#
# Pure `case` companion of bwt_changed_vars (#816 gap 3): prints the variable
# that <raw-target>'s LEADING expansion depends on when that variable is in
# <changed-set> (bwt_changed_vars output, newline-separated), else nothing.
# Always returns 0. Recognized leading forms are exactly the ones
# bwt_expand_safe_vars expands -- `~`/`~/...` (HOME), `${HOME}`/`$HOME`,
# `${PWD}`/`$PWD`, `${TMPDIR:-/tmp}`/`${TMPDIR}`/`$TMPDIR` -- plus `~+`/`~+/...`
# (bash reads it from PWD). An unbraced name needs a variable-name boundary
# after it (#816 Q1): `$HOMEX` is a different variable and maps to nothing
# (it stays unresolved downstream anyway). `~user` is never expanded, so it
# maps to nothing and falls to each caller's relative-target policy.
bwt_target_changed_var() {
  case "$1" in
    '~' | '~/'*) _bwt_tcv_var=HOME ;;
    '~+' | '~+/'*) _bwt_tcv_var=PWD ;;
    '${HOME}'* | '$HOME' | '$HOME'[!A-Za-z0-9_]*) _bwt_tcv_var=HOME ;;
    '${PWD}'* | '$PWD' | '$PWD'[!A-Za-z0-9_]*) _bwt_tcv_var=PWD ;;
    '${TMPDIR:-/tmp}'* | '${TMPDIR}'* | '$TMPDIR' | '$TMPDIR'[!A-Za-z0-9_]*) _bwt_tcv_var=TMPDIR ;;
    *) return 0 ;;
  esac
  case "
$2
" in
    *"
${_bwt_tcv_var}
"*)
      printf '%s\n' "${_bwt_tcv_var}"
      ;;
  esac
  return 0
}

# ---------------------------------------------------------------------------
# bwt_is_unresolved <expanded-target>
#
# True when the (already safe-var-expanded) target still contains `$`, a
# backtick, or `(` -- covers `$(...)` command substitution, backticks,
# `>(...)` process substitution, and any unrecognized `$VAR` left unexpanded
# by bwt_expand_safe_vars. Also true when the target is empty or contains a
# newline (a newline-containing "path" is never a legitimate literal
# filesystem path here and must fail closed).
bwt_is_unresolved() {
  _bwt_u="$1"
  [ -z "${_bwt_u}" ] && return 0
  case "${_bwt_u}" in
    *'$'* | *'`'* | *'('*) return 0 ;;
  esac
  case "${_bwt_u}" in
    *"
"*)
      return 0
      ;;
  esac
  return 1
}

# ---------------------------------------------------------------------------
# bwt_is_unresolved_literal <target>
#
# The apply_patch counterpart of bwt_is_unresolved (Fix 9, #1045 review).
#
# bwt_is_unresolved's `$`/backtick/`(` test models SHELL-EXPANSION RESIDUE: on
# the tokenizer path those characters survived bwt_expand_safe_vars, so the
# target text is not what bash would actually write to and must fail closed.
# An apply_patch declared path has no such residue to model. Only a
# non-expanding delimiter is ever accepted (bwt_apply_patch_targets), so the
# heredoc body is never shell-expanded and `$`, a backtick, or `(` in a
# declared path are ordinary filename characters -- `reports/summary (1).csv`
# is a real, resolvable file, and running the shell-residue test on it blocked
# a legitimate write with "Use a literal absolute path", which it already was.
#
# What DOES remain fail-closed here is the pair of degenerate values no real
# path can take: empty, or containing a newline. Both are unreachable from
# bwt_apply_patch_targets today (it exits 8 on an empty declared payload, and
# its output is line-oriented so a target can never contain a newline) -- this
# is a deliberate invariant backstop, kept so that a future widening of the
# parser cannot quietly hand a degenerate value to the callers' path-joining
# and canonicalization code.
bwt_is_unresolved_literal() {
  _bwt_ul="$1"
  [ -z "${_bwt_ul}" ] && return 0
  case "${_bwt_ul}" in
    *"
"*)
      return 0
      ;;
  esac
  return 1
}

# ---------------------------------------------------------------------------
# bwt_extract_targets <command>
#
# Quote-state-aware tokenizer (single quotes, double quotes, ANSI-C `$'...'`
# quotes (#816), backslash escapes -- operators are recognized only when
# unquoted and unescaped).
# Emits one raw (dequoted, un-expanded) target per line, in command order,
# for `>`, `>>`, `>|`, fd-prefixed `N>`/`N>>`, `&>`, `&>>`, `>&`, and for
# every `tee`/`tee -a` operand. Option words are skipped either until a
# literal `--`, or implicitly, on the first word that does not start with
# `-` (there need not be a `--` present at all -- e.g. `tee -a <target>` ends
# its options phase on `<target>` itself, with no explicit `--`); every
# remaining word up to the next unquoted `|`, `&`, or `;` is an operand,
# matched by basename so `/usr/bin/tee`/`./tee` are detected too.
#
# One exception to raw output is a loop such as
# `for app in coach client; do (build "$app") > /tmp/$app.log; done`.
# expand_loop_logs emits each absolute log path for normal policy checks.
# Limit the grammar to short commands and 16 literal values to bound the
# extra filesystem checks. Unsupported forms retain the unresolved target.
#
# Tee-detection design decision (#795, round 3): a flushed plain word whose
# basename equals `tee` sets `tee = 1` UNCONDITIONALLY -- regardless of its
# position in the command -- deliberately including non-command-position
# occurrences (e.g. `grep tee /repo/.env` is treated as a possible tee
# invocation and its next word is checked against the blocklist too). A
# prior round added `expect_cmd`, a command-position tracker meant to narrow
# this to only genuine invocations; it was reverted after review found it
# silently disabled detection for `sudo tee ...`, `{ tee ...; }`,
# `if ...; then tee ...; fi`, and other ordinary constructs, because
# re-arming `expect_cmd` correctly after every shell reserved word (`if`,
# `then`, `while`, `case`, `{`, ...) and every wrapper/prefix command
# (`sudo`, `env`, `VAR=val`, `xargs`, `nice`, ...) cannot be done safely or
# completely by lexical means alone -- the latter set is open-ended. A false
# positive here only costs a harmless extra target check; a false negative
# would silently skip a real write target, which this predicate is designed
# never to do.
#
# For `>&` an operand that is purely numeric or `-` is an fd dup and is
# skipped, not treated as a path; bare `&>`/`&>>` are NEVER fd dups (real
# shell semantics: `&>word` always redirects to a literal file named `word`)
# and always extract their operand as a target. A literal embedded newline is
# treated as a statement separator, same as `|`/`;`, so a multi-line
# command's tee/redirect detection is not defeated by `tee` landing as the
# first token on a new line. Unquoted `(` and `)` are treated as
# operator/boundary characters (mirroring `;`/`|`), since real shell grammar
# separates words on them with no whitespace required (e.g. `(tee /path)`,
# `(echo hi>/repo/.env)`); unquoted `<` is treated the same way purely as a
# boundary (no target extraction -- input redirection stays out of scope) so
# it cannot be glued onto an adjacent word undetected (e.g. `tee<file`).
# Unquoted `{` and `}` are deliberately NOT treated as boundary characters
# (reverted, #795 round 4) -- see the dispatch comment below for why. An
# unquoted backtick IS treated exactly like `(`/`)` (added, #795 round 4): it
# is an unconditional shell metacharacter (always triggers command
# substitution, regardless of surrounding whitespace, unlike `{`/`}`), so
# `` `tee /repo/.env` `` must not tokenize its first word as the glued
# 4-character literal `` `tee ``, which would never match the basename "tee"
# check. A backslash immediately followed by an unquoted newline is a true
# shell line continuation: both characters are consumed and the two
# physical-line fragments join into one word with no newline in between
# (never emitted as two separate physical lines to the caller).
#
# Implementation note: the quote/escape state machine runs as a single `awk`
# subprocess invocation (one process per bwt_extract_targets call) rather
# than the shell one-character-at-a-time `${var#?}` idiom this function used
# previously -- that idiom is quadratic in command length under this shell's
# `${var#pattern}` implementation (a 5000-char command measured ~33s), a
# DoS/timeout risk given this hook runs unconditionally on every Bash call.
# `awk` is POSIX-guaranteed present, matching this codebase's existing
# pattern of depending on a well-known external tool (`jq`) with fail-closed
# behavior if missing: if `awk` is not on PATH, this function returns 3
# (emitting nothing) instead of silently reporting "no targets found". A
# command whose length exceeds a safe threshold under the OS's
# MAX_ARG_STRLEN ceiling (128 KiB on Linux) is rejected before ever invoking
# awk, returning 4 (also emitting nothing) -- distinct from 3, since an
# oversized command failing the `awk` exec itself (E2BIG) is not the same
# fault as awk being missing, and callers should report an accurate message
# for each. The length pre-check itself depends on `wc`; if `wc` is missing
# from PATH this function returns 5 (also emitting nothing) -- a third,
# distinct fail-closed signal for diagnostic accuracy, mirroring the `awk`-
# missing check (a `wc` failure must never silently collapse to a length of
# 0, which would be misread as "under threshold"). A present counter that
# fails or produces an invalid length returns 8. An unquoted brace
# expansion (`{a,b}`, `{1..3}`) reaching write-target position (a redirect
# target, a `>&` non-fd operand, or a `tee`/`tee -a` operand) is a fourth
# distinct fail-closed signal, returning 6 (#810): handing back the raw
# un-expanded word as "the" target would misreport what bash actually writes
# to (one word the shell itself multiplexes into several real targets), so
# the whole call fails closed instead of emitting a bogus literal. A
# command/process/function substitution marker discovered INSIDE a
# double-quoted string within a `[[ ]]`/`(( ))` comparison region's interior
# (see has_nested_substitution() and mark_regions() below) is a fifth
# distinct fail-closed signal, returning 7 (#810 stabilization): this
# tokenizer's own double-quote handling has no safe way to resume precise
# parsing through such a marker's real syntax, so rather than attempt that
# (and risk the class of bugs a precise-resume mechanism kept introducing),
# the whole call fails closed instead -- deliberately blunt and maximally
# conservative, but never silently wrong. Since #816 the same exit 7 also
# covers such a marker in a double-quoted string ANYWHERE in the command,
# whenever the command also carries write-shaped text (a `>` or a delimited
# `tee`) that the tokenizer saw as quoted -- single, double, or ANSI-C (see
# the gap-1 paragraph in the file header). The same substitution appearing in
# UNQUOTED text is unaffected by this and is still precisely handled: the
# existing unquoted-path tokenizing already extracts the real write inside
# it, no special mechanism needed. All extracted-target output is buffered
# internally and only printed once the whole scan completes successfully, so
# a non-zero exit (3, 4, 5, 6, or 7) is guaranteed to emit nothing,
# preserving this function's "non-zero -> emits nothing" contract. Callers
# must treat ANY non-zero exit from this function as fail-closed (block),
# never as an empty-result allow. The command string is
# handed to awk via ENVIRON (an environment variable), never via `-v` (which
# applies string-escape processing to its value and would corrupt a command
# containing backslashes) and never via stdin (which would require a
# non-portable record-separator trick to preserve embedded newlines
# faithfully) -- ENVIRON values are passed through unprocessed, embedded
# newlines included.
#
# Output mode (#1084): an optional second argument selects what a SUCCESSFUL
# scan prints. Empty/absent (every pre-#1084 caller) prints the extracted
# targets, one per line, unchanged. "writesyntax" instead prints a single
# line -- `1` when the scan recognized PATH-WRITING syntax (a redirect
# operator taking a filename target, or an armed `tee` invocation), `0` when
# it did not. Deliberately NOT counted as path-writing: an fd-dup (`2>&1`,
# `>&2`), which writes to an already-open descriptor and never to a path,
# and a `>` inside a closed `[[ ]]`/`(( ))` comparison region, which is a
# comparison operator and never a redirect. The flag is set at exactly the
# points the scan commits to those interpretations, so it reuses this
# tokenizer's existing quote/escape/region state rather than re-deriving it
# with a second parser. Every fail-closed exit (3, 4, 5, 6, 7) applies to
# this mode identically and still emits nothing, so a caller that treats
# non-zero as "assume write syntax present" stays fail-closed.
bwt_extract_targets() {
  bwt_check_input "$1" || return $?

  _bwt_cmd="$1"
  # `${2-}`, not `$2`: this library is sourced by test suites running under
  # `set -u`, where a bare `$2` on a one-argument call would abort the caller.
  _bwt_mode="${2-}"

  BWT_CMD="$_bwt_cmd" BWT_MODE="$_bwt_mode" awk '
    BEGIN {
      sq = sprintf("%c", 39)  # single quote
      dq = sprintf("%c", 34)  # double quote
      bsl = sprintf("%c", 92) # backslash
      nl = sprintf("%c", 10)  # newline (used by emit()s print-time backstop)

      cmd = ENVIRON["BWT_CMD"]
      n = length(cmd)

      quote = 0 # 0=none 1=single 2=double 3=ANSI-C $-single (#816)
      esc = 0
      # #816 gap 1: dqsub latches when a double-quoted span holds a
      # command/process/function substitution marker (a backtick, `$(`, a
      # `${` funsub, `<(`, `>(`); quotedwrite latches when any quoted span
      # (single, double, or ANSI-C) holds a `>` or a delimited tee. Both
      # together fail the whole scan closed with exit 7 just before the print
      # block: bash runs that substitution, so its quoted-looking write is
      # real. qspan collects the text of the quoted span currently open, for
      # the per-span delimited-tee test in closespan().
      dqsub = 0
      quotedwrite = 0
      qspan = ""
      word = ""
      wordhas = 0
      mode = "" # "" | "target" | "fddup"
      tee = 0   # 0=not-in-tee 1=tee-options-phase 2=tee-operand-phase
      # pathwrite (#1084): latched to 1 the moment this scan commits to
      # interpreting something as syntax that writes to a FILENAME -- a
      # redirect operator entering mode="target", or a basename-"tee" word
      # arming the tee operand scan. Never set for mode="fddup" (`2>&1`
      # writes to an already-open descriptor, never a path) and never
      # reachable from a suppressed `[[ ]]`/`(( ))` region (that `>` is a
      # comparison operator and returns to the word accumulator before any
      # redirect dispatch runs). Reported only in "writesyntax" output mode;
      # it never affects extraction itself.
      pathwrite = 0
      # wtilde: 1 when the current word began with a PLAIN UNQUOTED tilde --
      # the only form a real shell tilde-expands. A word whose leading ~
      # arrived via quotes or a backslash escape is a literal filename
      # character; flush() prefixes such a word with "./" so the callers
      # safe-var expander cannot mistake it for an expandable ~/... target
      # (which would misclassify an in-root literal-~ write as out-of-root,
      # a fail-open). "./" preserves the paths meaning exactly: it stays a
      # cwd-relative path and lexical collapse later removes the "." segment.
      wtilde = 0

      # Brace-expansion tracking (#810): per-word flags mirroring the
      # wtilde idiom above. bracedepth counts unquoted, unescaped `{` not
      # yet closed by a matching unquoted `}` (reaching this code only in
      # unquoted, unescaped context -- quoted/escaped braces never reach
      # these checks, see the dispatch site below). bracehasdelim latches
      # true once an unquoted `,` or unquoted `..` (range form) is seen
      # while bracedepth > 0. wordbrace latches true (for the CURRENT word
      # only -- reset every flush()) once a `}` closes with bracehasdelim
      # true: a bare `{x}` with no comma/range inside never sets it, since
      # real bash does not brace-expand that shape (see the
      # bwt_extract_targets header comment).
      bracedepth = 0
      bracehasdelim = 0
      wordbrace = 0

      # curregion: 1 when any character consumed into the CURRENT word fell
      # inside a closed [[ ... ]] / (( ... )) region (see mark_regions()
      # below), reset every flush(). Used only to suppress tee-ARMING for a
      # word entirely inside such a region (#810 Fix 3) -- the `>`
      # suppression itself is handled inline at the dispatch site via the
      # suppress[] array directly, not via this flag.
      curregion = 0

      # outbuf/outn: emit() buffers every extracted target here instead of
      # printing directly, so a brace-expansion failure (exit 6, detected
      # mid-scan) can discard everything already "emitted" simply by never
      # reaching the print loop at the end of this BEGIN block -- preserving
      # the documented "non-zero exit -> emits nothing" contract.
      outn = 0

      # Pre-pass (#810 Fix 3): populate suppress[] with every character
      # position that falls inside a CLOSED, unquoted, standalone
      # [[ ... ]] or (( ... )) region, so the main loop below can treat a
      # `>` inside one as an ordinary literal character (a comparison, never
      # a redirect) instead of a redirect operator. An UNCLOSED opener (e.g.
      # `echo [[ > /repo/out`, never closed) leaves suppress[] untouched for
      # that span -- deliberately anti-fail-open: a construct this scan
      # cannot prove closed must never suppress a real redirect.
      mark_regions()

      i = 1
      while (i <= n) {
        c = substr(cmd, i, 1)
        p = i
        i++

        if (suppress[p]) curregion = 1

        if (esc == 1) {
          if (c == "\n") {
            # True shell line continuation: backslash-newline deletes BOTH
            # characters and joins the two physical-line fragments into one
            # word with no newline in between (Fix A / #795 round 2) --
            # nothing is appended to word, just clear the escape flag and
            # keep accumulating onto the same word.
            esc = 0
            continue
          }
          word = word c
          wordhas = 1
          esc = 0
          if (quote) {
            qspan = qspan c
            if (c == ">") quotedwrite = 1
          }
          continue
        }

        if (quote == 1) {
          if (c == sq) {
            quote = 0
            closespan()
          } else {
            word = word c
            wordhas = 1
            qspan = qspan c
            if (c == ">") quotedwrite = 1
          }
          continue
        }

        # #816 gap 2: ANSI-C quoting. The opening `$` and quote were already
        # appended when the span opened, so the word keeps its `$` and stays
        # unresolved downstream (bwt_is_unresolved). Inside, a backslash
        # escapes the next character (so an escaped quote does not close the
        # span) and an unescaped single quote closes it. The raw text is kept
        # in the word verbatim, escapes included.
        if (quote == 3) {
          word = word c
          wordhas = 1
          if (c == bsl) {
            if (i <= n) {
              c = substr(cmd, i, 1)
              i++
              word = word c
              qspan = qspan c
              if (c == ">") quotedwrite = 1
            }
            continue
          }
          if (c == sq) {
            quote = 0
            closespan()
            continue
          }
          qspan = qspan c
          if (c == ">") quotedwrite = 1
          continue
        }

        if (quote == 2) {
          # Double-quoted content is opaque/literal, full stop -- no attempt
          # is made here to detect or "escape into" the internal syntax of a
          # nested substitution from this main loop. A `[[ ]]`/`(( ))` region
          # whose interior contains a command/process/function substitution
          # marker INSIDE a double-quoted span is instead caught upstream by
          # has_nested_substitution() / mark_regions() and fails the whole
          # extraction closed (exit 7) before this loop ever runs on it --
          # see the file header and the bwt_extract_targets comment. A marker in
          # UNQUOTED text needs no special handling at all here either: `(`,
          # `)`, and backtick are already unconditional word-boundary
          # characters in the unquoted dispatch below, so that case is
          # already correctly tokenized without this branch doing anything
          # special.
          #
          # #816 gap 1: this branch still never resumes parsing inside a
          # substitution; it only RECORDS that one is present (dqsub) and that
          # the quoted text is write-shaped (quotedwrite), so the end of the
          # scan can fail closed with exit 7 when both hold. `<(`/`>(` count
          # here too (an accepted over-block: bash leaves them inert inside
          # double quotes), unlike the in-region has_nested_substitution().
          if (c == dq) { quote = 0; closespan(); continue }
          if (c == bsl) { esc = 1; continue }
          if (c == "`") {
            dqsub = 1
          } else if (c == "$") {
            ncpos = logical_next_pos(i, n)
            nc = (ncpos <= n) ? substr(cmd, ncpos, 1) : ""
            if (nc == "(") {
              dqsub = 1
            } else if (nc == "{") {
              nc2pos = logical_next_pos(ncpos + 1, n)
              nc2 = (nc2pos <= n) ? substr(cmd, nc2pos, 1) : ""
              if (nc2 == " " || nc2 == "\t" || nc2 == "\n" || nc2 == "|") dqsub = 1
            }
          } else if (c == "<" || c == ">") {
            ncpos = logical_next_pos(i, n)
            nc = (ncpos <= n) ? substr(cmd, ncpos, 1) : ""
            if (nc == "(") dqsub = 1
          }
          if (c == ">") quotedwrite = 1
          word = word c
          wordhas = 1
          qspan = qspan c
          continue
        }

        # Unquoted context from here on.
        if (c == sq) { quote = 1; qspan = ""; wordhas = 1; continue }
        if (c == dq) { quote = 2; qspan = ""; wordhas = 1; continue }
        # #816 gap 2: an unquoted, unescaped `$` whose logical next character
        # (backslash-newline pairs removed, as bash does first) is a single
        # quote opens an ANSI-C span. Both characters go into the word.
        if (c == "$") {
          ncpos = logical_next_pos(i, n)
          if (ncpos <= n && substr(cmd, ncpos, 1) == sq) {
            word = word "$" sq
            wordhas = 1
            quote = 3
            qspan = ""
            i = ncpos + 1
            continue
          }
        }
        if (c == bsl) { esc = 1; continue }
        if (c == " " || c == "\t") { flush(); continue }
        if (c == "\n") { flush(); tee = 0; continue }

        # Unquoted ( and ) are POSIX operator/metacharacters that always
        # separate words, with no whitespace required (Fix B / #795 round 2)
        # -- e.g. `(tee /path)`, `(echo hi>/repo/.env)` glue directly onto an
        # adjacent word without this, defeating both basename matching and
        # target-suffix matching. `<` needs no target extraction (input
        # redirection is out of scope for this ticket) but must still act as
        # a boundary so a following word (e.g. `tee<file`) is not glued onto
        # it undetected.
        if (c == "(") { flush(); tee = 0; continue }
        if (c == ")") { flush(); tee = 0; continue }
        if (c == "<") { flush(); tee = 0; continue }

        # Unquoted { and } are deliberately NOT given this same boundary
        # treatment (reverted, #795 round 4 -- Fix 1). A prior round added
        # them on the theory that a glued `{tee ...;}` needed the same
        # treatment as glued `(tee ...)`; that premise was wrong. Unlike (/),
        # which are unconditionally shell metacharacters (mid-word or not,
        # they always break tokenization -- `(tee` is never a valid single
        # word), { and } are reserved words only when they appear as their
        # own whitespace-delimited token. A bare {/} glued into a word with no
        # surrounding whitespace is just an ordinary literal character to
        # the bash lexer: `{tee /path; }` and `{tee /path}` are real bash syntax
        # errors -- that "glued brace" construct never actually executes as
        # tee in the first place, so there was never a real bypass to fix.
        # Meanwhile real bash does NOT brace-expand a bare `{x}` with no
        # comma/range inside -- `/repo/{x}.env` is a perfectly ordinary, valid,
        # literal filename -- and special-casing { and } here truncated that
        # literal filename at the first `{` (a real, verified bypass: `tee
        # /repo/{x}credentials.txt` produced only `/repo/` as the "target").
        # { and } are therefore left as ordinary word characters (the default
        # `word = word c` fallthrough at the bottom of this dispatch). Real
        # `{ tee ...; }` command-grouping already gets correct word separation
        # for free from its mandatory surrounding whitespace (a space before
        # `tee`, a space/`;` before `}`) -- no special boundary handling is
        # needed for genuine `{ }` grouping syntax.

        # Unquoted backtick IS an unconditional shell metacharacter (Fix 2,
        # #795 round 4), unlike { and } above: it always triggers
        # command-substitution parsing regardless of adjacent whitespace, with
        # the content between backticks itself parsed and executed as a nested
        # command. Treated exactly like ( and ) -- flush the current word,
        # reset tee-scan state, and emit nothing for the backtick character
        # itself -- so `` `tee /repo/.env` `` does not tokenize its first word
        # as the glued literal `` `tee ``, which would never equal "tee" in
        # the basename check and would silently produce zero targets for the
        # whole command even though real bash genuinely executes `tee
        # /repo/.env` as a subprocess. A backtick inside single or double
        # quotes never reaches this branch (the quote-state checks above run
        # first and unconditionally continue), so a quoted backtick remains an
        # ordinary literal character.
        if (c == "`") { flush(); tee = 0; continue }

        # Redirect operators do NOT clear tee state (#795 final round): a
        # redirect between a commands operands does not end its argument
        # list -- `tee /tmp/decoy >/dev/null /repo/.env` keeps /repo/.env as
        # a tee operand in real shells, and clearing tee here silently
        # dropped it (a wrong-but-non-empty parse the empty-parse backstop
        # can never catch). Only genuine command separators reset tee:
        # `;`, `|`, newline, `(`, `)`, backtick, and plain job-control `&`.
        if (c == ">") {
          # #810 Fix 3: a `>` at a position inside a CLOSED, unquoted [[ ... ]]
          # / (( ... )) region (see mark_regions()) is a comparison operator
          # in that context, never a redirect -- treat it as an ordinary
          # literal word character instead of dispatching redirect-operator
          # handling. An unclosed opener never populates suppress[], so this
          # can never suppress a real redirect (anti-fail-open).
          if (suppress[p]) {
            word = word c
            wordhas = 1
            continue
          }
          # A digits-only word glued immediately before > is an fd number
          # (POSIX IO_NUMBER: `2>>log`, `1>out`) -- discard it rather than
          # flushing it as a word. Flushing it mattered once tee state
          # started surviving redirects (#795 final round): mid-tee, the
          # glued "2" of `tee f1 2>/dev/null` would otherwise be emitted as
          # a tee operand named "2" (an in-root relative path -- a new
          # over-block on a pervasive construct). A SPACED digits word
          # (`tee f1 2 > x`) is a real operand in POSIX too, and stays one
          # here: the space already flushed it before this branch runs.
          if (wordhas && word ~ /^[0-9]+$/) {
            word = ""
            wordhas = 0
            wtilde = 0
          }
          flush()
          nc = (i <= n) ? substr(cmd, i, 1) : ""
          if (nc == ">") {
            i++
            mode = "target"
            pathwrite = 1
          } else if (nc == "|") {
            i++
            mode = "target"
            pathwrite = 1
          } else if (nc == "&") {
            i++
            mode = "fddup"
          } else {
            mode = "target"
            pathwrite = 1
          }
          continue
        }

        if (c == "&") {
          nc = (i <= n) ? substr(cmd, i, 1) : ""
          if (nc == ">") {
            flush()
            i++
            nc2 = (i <= n) ? substr(cmd, i, 1) : ""
            if (nc2 == ">") {
              i++
            }
            # Bare &> and &>> are both real-target forms, never fd dups.
            mode = "target"
            pathwrite = 1
          } else {
            # Plain job-control `&` is a statement/command-boundary
            # separator, same as `;`/`|`.
            flush()
            tee = 0
          }
          continue
        }

        if (c == "|" || c == ";") { flush(); tee = 0; continue }

        # Unquoted brace-expansion tracking (#810 Fix 1): `{`, an in-between
        # unquoted `,` or unquoted `..` (range form), and a matching `}` mark
        # the CURRENT word as an unresolved brace-expansion word (see the
        # bracedepth/bracehasdelim/wordbrace comment in BEGIN above). These
        # checks deliberately do NOT `continue`: the brace/comma/dot
        # characters themselves are still ordinary literal word characters
        # in bash (whether or not the pair ends up expanding) and must still
        # reach the default append at the bottom of this dispatch.
        if (c == "{") { bracedepth++ }
        if (c == "," && bracedepth > 0) { bracehasdelim = 1 }
        if (c == "." && bracedepth > 0) {
          # Bash removes backslash-newline before recognizing the two-dot
          # range delimiter, just as it does for substitution markers.
          ncpos = logical_next_pos(i, n)
          nc = (ncpos <= n) ? substr(cmd, ncpos, 1) : ""
          if (nc == ".") bracehasdelim = 1
        }
        if (c == "}" && bracedepth > 0) {
          bracedepth--
          if (bracehasdelim) wordbrace = 1
        }

        # A plain unquoted tilde opening a word is the only tilde a real
        # shell expands -- record it so flush() can tell it apart from a
        # quoted/escaped literal ~ (see the wtilde comment in BEGIN).
        if (c == "~" && !wordhas && word == "") wtilde = 1
        word = word c
        wordhas = 1
      }
      flush()
      # #816 gap 1: an unterminated quoted span still gets its tee test, then
      # a double-quoted substitution plus quoted write-shaped text anywhere
      # in the command fails the whole scan closed, before anything prints.
      if (quote) closespan()
      if (dqsub && quotedwrite) exit 7

      # #810: only print buffered targets once the whole scan completes
      # successfully -- any exit 6 above (brace-expansion fail-closed) exits
      # immediately from inside flush(), before this loop ever runs, so the
      # buffer is silently discarded rather than partially printed. An exit 7
      # (double-quoted nested-substitution fail-closed) exits even earlier,
      # from inside mark_regions() itself (called once, before this loop
      # starts at all -- see mark_regions()), so outn is guaranteed to still
      # be 0 at that point regardless. The out-of-region exit 7 (#816 gap 1)
      # fires just above, after the scan but still before this print block.
      #
      # #1084: "writesyntax" mode reports the pathwrite flag INSTEAD of the
      # targets, and only from here -- the same "printed only on a fully
      # successful scan" guarantee the target output has, so every
      # fail-closed exit above still emits nothing in this mode too.
      if (ENVIRON["BWT_MODE"] == "writesyntax") {
        print pathwrite
      } else {
        if (outn == 1 && index(outbuf[1], "/$")) expand_loop_logs(cmd, outbuf[1])
        for (k = 1; k <= outn; k++) print outbuf[k]
      }
    }

    # Prove a single redirect against the entire raw command. The tokenizer
    # has removed quotes and escapes, so its target alone cannot distinguish
    # a literal dollar sign or establish which loop owns the redirect.
    # Leave outbuf unchanged on any mismatch. Both guards must still check
    # every concrete path, including symlinks on later iterations.
    function expand_loop_logs(s, target,   parts, last, pre, p, hdr, count, name, dir, leaf, body, j) {
      if (length(s) > 4096 || target !~ /^\/[-A-Za-z0-9_.\/]*\/[$]/) return
      sub(/^[ \t]+/, "", s)
      sub(/[ \t\n]+$/, "", s)
      last = split(s, parts, /[ \t]*;[ \t\n]*/)
      if (last < 3 || parts[last] != "done") return

      # Only literal cd and executable paths may precede the loop. In
      # particular, no declarations, shell options or variable assignments.
      p = split(parts[1], pre, /[ \t]*&&[ \t\n]*/)
      for (j = 1; j < p; j++)
        if (pre[j] !~ /^(cd|[.]?\/[-A-Za-z0-9_.\/]+)([ \t]+[-A-Za-z0-9_.\/]+)+$/) return
      count = split(pre[p], hdr, /[ \t]+/)
      if (count < 4 || count - 3 > 16 || hdr[1] != "for" || hdr[3] != "in") return
      name = hdr[2]
      if (name !~ /^[a-z][a-z0-9_]*$/) return
      for (j = 4; j <= count; j++)
        if (hdr[j] !~ /^[A-Za-z0-9_][-A-Za-z0-9_]*$/) return

      dir = substr(target, 1, index(target, "$") - 1)
      leaf = substr(target, length(dir) + 1)
      if (leaf != "$" name ".log" && leaf != "${" name "}.log") return

      # The redirect belongs to the first subshell, before its commands
      # execute. No earlier body command can change the binding. Match the
      # original word exactly, either bare or double quoted as a whole.
      body = parts[2]
      if (!sub(/^do[ \t\n]*\(([-A-Za-z0-9_.\/:$ \t&]|"[-A-Za-z0-9_.\/:$ \t]+")+\)[ \t]*>>?[ \t]*/, "", body)) return
      sub(/[ \t]+2>&1$/, "", body)
      if (body != target && body != dq target dq) return

      # Permit status reporting and reading the log between iterations.
      for (j = 3; j < last; j++)
        if (parts[j] !~ /^[a-z][a-z0-9_]*=[$][?]$/ &&
            parts[j] !~ /^(echo|tail)[ \t]+([-A-Za-z0-9_.\/:$ \t]|"[-A-Za-z0-9_.\/:$ \t]+")+$/) return

      outn = count - 3
      for (j = 1; j <= outn; j++) outbuf[j] = dir hdr[j + 3] ".log"
    }

    # is_boundary_char(lastsig, beforesig) (#810 round-4 security review):
    # the actual boundary-determination logic, consuming state that the
    # mark_regions() forward scan maintains as it goes (see mark_regions()
    # below) rather than re-deriving it via a separate stateless backward
    # `substr()` re-scan of the raw command text. `lastsig` is the last
    # UNQUOTED, UNESCAPED, non-space/tab character mark_regions() has seen
    # so far (the empty string "" means start-of-string / nothing
    # significant seen yet); `beforesig` is the character mark_regions() saw
    # immediately before THAT one (also unquoted/unescaped-tracked, never a
    # raw re-derivation). This is the exact same minimal, non-recursible
    # allowlist as before -- start-of-string, `;`, `&`, `|`, or a newline --
    # plus one added refinement (round-4 Finding, was the missing piece):
    # a preceding `&`/`|` is accepted ONLY IF the character immediately
    # before THAT `&`/`|` is not `>` and not `<` -- i.e. rejected when the
    # real preceding token is the compound redirect operator `>&`, `<&`, or
    # `>|` (bash parses what follows one of those as an ordinary WORD, not a
    # reserved conditional/arithmetic opener) rather than a bare `&`/`|`/
    # `&&`/`||`/`|&`/`;&`. Confirmed exploit this closes: `echo hi >| [[ x >
    # /repo/.env ]]` is real bash where `>|` redirects to a file literally
    # named `[[` and the `>` inside is a genuine, unsuppressed redirect.
    # Because `lastsig`/`beforesig` are only ever updated by mark_regions()
    # for characters reaching its truly unquoted/unescaped dispatch (see
    # below), a backslash-escaped or quoted `;`/`&`/`|` never updates them
    # and therefore can never count as a boundary -- the second bug this
    # move fixes, since the old raw-text re-scan had no quote/escape
    # awareness at all.
    function is_boundary_char(lastsig, beforesig) {
      if (lastsig == "") return 1 # start-of-string
      if (lastsig == ";" || lastsig == "\n") return 1
      if (lastsig == "&" || lastsig == "|") {
        if (beforesig == ">" || beforesig == "<") return 0
        return 1
      }
      return 0
    }

    # is_opener_boundary(pos, allow_dollar, lastsig, beforesig) (#810 Fix 5,
    # re-narrowed by the #810 round-3 review, Finding 1; restructured to
    # consume the mark_regions() forward-scan state by the round-4 review):
    # true when "((" starting at `pos` is a real arithmetic-expansion/
    # standalone-construct opener. `allow_dollar` additionally permits a
    # preceding `$` with NO intervening whitespace (checked via a direct,
    # single-character, position-based lookback -- unchanged by the round-4
    # move, since `$((` is only ever a single glued token) -- needed for
    # `$(( ... ))` arithmetic expansion. Otherwise delegates to
    # is_boundary_char (above) using `lastsig`/`beforesig` as maintained by
    # the mark_regions() single forward pass, never a separate backward
    # re-scan. See the file-header "Comparison-context recognition" note for
    # why the accepted set itself stays minimal and non-recursible.
    function is_opener_boundary(pos, allow_dollar, lastsig, beforesig) {
      if (allow_dollar && pos > 1 && substr(cmd, pos - 1, 1) == "$") return 1
      return is_boundary_char(lastsig, beforesig)
    }

    # is_bracket_command_position(lastsig, beforesig) (#810 stabilization
    # review, Bug 3 Vector 2; re-narrowed by round-3 Finding 1; restructured
    # by round-4): "[[" has no `$`-before-`((`-style exception, so this
    # simply delegates to is_boundary_char (above) using the mark_regions()
    # forward-scan state.
    function is_bracket_command_position(lastsig, beforesig) {
      return is_boundary_char(lastsig, beforesig)
    }

    # is_opener_followed_by_ws(pos) (#810 Fix 5): true when the character
    # immediately AFTER a two-char opener starting at `pos` (i.e. at
    # pos+2) is whitespace. Real bash requires a space after "[["; this
    # tokenizer applies the same requirement to "((" for simplicity/
    # precision (a deliberately conservative choice: an unspaced "((x>0))"
    # is treated as NOT a region, costing only a false-positive over-block,
    # never a silent permit). Without this check, `[[z > path ]]` (no space
    # after "[[") wrongly opened a suppressed region even though real bash
    # does not parse a glued "[[z" as the reserved conditional token at
    # all -- the `>` there is a genuine redirect.
    function is_opener_followed_by_ws(pos,   nc2) {
      nc2 = (pos + 2 <= n) ? substr(cmd, pos + 2, 1) : ""
      return (nc2 == " " || nc2 == "\t" || nc2 == "\n")
    }

    # find_close(open_pos, ochar, cchar) (#810 Fix 5): scans forward from
    # just after a two-char opener (ochar repeated twice) at `open_pos`,
    # tracking quote/escape state AND single-character nesting depth of
    # ochar/cchar, looking for the well-formed, properly nested matching
    # double-close (cchar repeated twice). Returns the index of the SECOND
    # cchar of that matching pair on success. Returns -1 (abandon -- mark
    # nothing) when: the region runs off the end of the command unclosed
    # (existing anti-fail-open behavior), OR a lone/unbalanced cchar is hit
    # with no pending nested depth to unwind (well-formedness broken by a
    # mismatched close before any valid match is found) -- e.g.
    # `((printf x > f); (true))` is not a real `(( ))` arithmetic construct
    # (bash arithmetic parse fails and this actually runs as nested
    # subshells); "cannot prove a well-formed region" is treated exactly
    # like "unclosed", per the same anti-fail-open principle already
    # applied there. Depth tracking also correctly balances legitimate
    # nested content that reuses the same characters, e.g. a POSIX
    # character class inside `[[ $x =~ [[:alpha:]] ]]` ("[[:alpha:]]"
    # contains one extra "[" and one extra "]", which balance to net zero).
    #
    # #816 gap 2: fquote 3 models ANSI-C quoting exactly like the main loop
    # (see quote 3 there): it opens on an unquoted, unescaped `$` whose
    # logical next character is a single quote, a backslash skips the next
    # character, and an unescaped single quote closes it. find_close_bracket,
    # has_nested_substitution, and mark_regions carry the same state.
    function find_close(open_pos, ochar, cchar,   fi, fc, fquote, fesc, fdepth, fnc, fnpos) {
      fquote = 0
      fesc = 0
      fdepth = 0
      fi = open_pos + 2
      while (fi <= n) {
        fc = substr(cmd, fi, 1)

        if (fesc == 1) { fesc = 0; fi++; continue }
        if (fquote == 1) {
          if (fc == sq) fquote = 0
          fi++
          continue
        }
        if (fquote == 2) {
          if (fc == dq) fquote = 0
          else if (fc == bsl) fesc = 1
          fi++
          continue
        }
        if (fquote == 3) {
          if (fc == bsl) fesc = 1
          else if (fc == sq) fquote = 0
          fi++
          continue
        }
        if (fc == sq) { fquote = 1; fi++; continue }
        if (fc == dq) { fquote = 2; fi++; continue }
        if (fc == bsl) { fesc = 1; fi++; continue }
        if (fc == "$") {
          fnpos = logical_next_pos(fi + 1, n)
          if (fnpos <= n && substr(cmd, fnpos, 1) == sq) { fquote = 3; fi = fnpos + 1; continue }
        }

        if (fc == ochar) { fdepth++; fi++; continue }
        if (fc == cchar) {
          if (fdepth > 0) {
            fdepth--
            fi++
            continue
          }
          fnc = (fi + 1 <= n) ? substr(cmd, fi + 1, 1) : ""
          if (fnc == cchar) return fi + 1
          return -1
        }
        fi++
      }
      return -1
    }

    # find_close_bracket(open_pos) (#810 stabilization review, Bug 3 Vector
    # 3): scans forward from just after a "[[" opener at `open_pos` for the
    # FIRST standalone "]]" token, matching the REAL termination rule bash
    # applies for a conditional expression -- bash closes "[[ ... ]]" at the
    # first "]]" that is its own whitespace-delimited token; it does NOT
    # balance nested "["/"]" characters the way the generic depth-counting
    # in find_close models real arithmetic/subshell nesting for "(( ))".
    # Confirmed exploit: `[[ [[ ]] ; echo x > AGENTS.md ]]` is valid bash
    # where `[[ [[ ]]` is itself a complete (if degenerate) conditional and
    # `echo x > AGENTS.md` afterward really executes the write -- but the
    # depth-counting in find_close incorrectly consumed the inner "]]" as a
    # nesting decrement and paired the opener with the FAR TRAILING "]]"
    # instead, suppressing the real redirect in between.
    #
    # A candidate "]]" (two consecutive, unquoted, unescaped "]" characters)
    # is the real standalone closer only when: the character immediately
    # before it is whitespace (space/tab/newline -- always true for a
    # well-formed "[[ ... ]]", since is_opener_followed_by_ws already
    # requires whitespace right after the opener, so there is always at
    # least one whitespace char somewhere before any candidate closer), AND
    # the character immediately after it is whitespace, `;`, `|`, `&`, `)`,
    # `>`, `<`, or end-of-string. `>`/`<` are included (round-3 stabilization
    # review, Finding 2): real bash terminates the "]]" word at ANY unquoted
    # metacharacter, including a glued redirect (`]]>file`, `]]<file`) --
    # the prior set omitted them, so a "]]" immediately glued to a real
    # redirect was wrongly rejected as the closer and the scan continued
    # past it looking for a later standalone "]]", extending the suppressed
    # region over the real redirect in between. Widening this set can only
    # ever SHORTEN a recognized region (a candidate now accepted was
    # previously rejected, never the reverse), so this is a safe,
    # one-directional fix with no new ambiguity. A glued "]]" that fails
    # either check (e.g. the "]]" ending a POSIX character class like
    # "[[:alpha:]]", glued to the preceding ":" with no whitespace) is left
    # as ordinary content and the scan continues past it looking for the
    # next candidate. Quote/escape state is tracked exactly like find_close,
    # so a quoted/escaped "]]" never counts. Returns -1 (abandon -- mark
    # nothing, same anti-fail-open principle as find_close) when the command
    # ends with no standalone "]]" ever found.
    function find_close_bracket(open_pos,   fi, fc, fquote, fesc, fnc, fafter, prevc, fnpos) {
      fquote = 0
      fesc = 0
      prevc = substr(cmd, open_pos + 1, 1) # second "[" of the opener -- never "]"/whitespace, a safe seed
      fi = open_pos + 2
      while (fi <= n) {
        fc = substr(cmd, fi, 1)

        if (fesc == 1) { fesc = 0; prevc = fc; fi++; continue }
        if (fquote == 1) {
          if (fc == sq) fquote = 0
          prevc = fc; fi++; continue
        }
        if (fquote == 2) {
          if (fc == dq) fquote = 0
          else if (fc == bsl) fesc = 1
          prevc = fc; fi++; continue
        }
        # #816 gap 2: ANSI-C span, same state as find_close (see there).
        if (fquote == 3) {
          if (fc == bsl) fesc = 1
          else if (fc == sq) fquote = 0
          prevc = fc; fi++; continue
        }
        if (fc == sq) { fquote = 1; prevc = fc; fi++; continue }
        if (fc == dq) { fquote = 2; prevc = fc; fi++; continue }
        if (fc == bsl) { fesc = 1; prevc = fc; fi++; continue }
        if (fc == "$") {
          fnpos = logical_next_pos(fi + 1, n)
          if (fnpos <= n && substr(cmd, fnpos, 1) == sq) { fquote = 3; prevc = sq; fi = fnpos + 1; continue }
        }

        if (fc == "]") {
          fnc = (fi + 1 <= n) ? substr(cmd, fi + 1, 1) : ""
          if (fnc == "]" && (prevc == " " || prevc == "\t" || prevc == "\n")) {
            fafter = (fi + 2 <= n) ? substr(cmd, fi + 2, 1) : ""
            if (fafter == "" || fafter == " " || fafter == "\t" || fafter == "\n" || fafter == ";" || fafter == "|" || fafter == "&" || fafter == ")" || fafter == ">" || fafter == "<") {
              return fi + 1
            }
          }
        }
        prevc = fc
        fi++
      }
      return -1
    }

    # has_nested_substitution(start_pos, end_pos) (#810 round-5 security
    # review [CRITICAL]; return-value convention split by #810
    # stabilization): scans cmd[start_pos..end_pos] -- the INTERIOR of a
    # candidate [[ ... ]] / (( ... )) region, i.e. everything strictly
    # between the two-char opener and its matched two-char closer -- for any
    # unquoted, unescaped command/process-substitution marker: a backtick, a
    # `$` immediately followed by `(`, a `<` immediately followed by `(`, or
    # a `>` immediately followed by `(`. Uses the same quote/escape state
    # machine as find_close/find_close_bracket, started fresh (quote=0,
    # esc=0) since the interior always begins immediately after a two-char
    # opener that is never itself a quote-opening or escape character, so no
    # state needs to carry over the boundary. Returns 0 (false) when the
    # interior is clean, including when start_pos > end_pos (an empty
    # interior, e.g. "[[]]" with no opener/closer gap); 1 when the FIRST
    # marker found was in UNQUOTED interior text; 2 when the FIRST marker
    # found was INSIDE a double-quoted span within the interior. This is a
    # single-pass, non-recursive check either way: it never evaluates what is
    # INSIDE the substitution as a nested command, it only detects that one
    # might be present at all (and where) and reports that fact upward so
    # the caller (mark_regions()) can decide what to do with it -- return 1
    # means "do not suppress the region, fall through to ordinary tokenizing"
    # (already correctly handled there with no special mechanism, since `(`,
    # `)`, and backtick are already unconditional word-boundary characters in
    # the main tokenizer unquoted dispatch); return 2 means "fail the whole
    # extraction closed" (exit 7), since this tokenizer own double-quote
    # handling has no safe way to resume precise parsing through a nested
    # substitution real syntax mid-scan (see the bwt_extract_targets and
    # file header comments for why a precise-resume mechanism was tried and
    # reverted rather than pursued further).
    #
    # Root cause this closes: bash performs command/process substitution
    # INSIDE both [[ ... ]] and (( ... )) -- a redirect or `tee` invocation
    # nested inside such a substitution is a real, executing write, but the
    # mark_regions marking loops previously suppressed every character
    # position between the opener and closer unconditionally, including the
    # substitution content itself, so the real write inside was never
    # extracted and never blocked. Confirmed exploits: `[[ $(printf x >
    # /repo/.env) ]]`, `(( $(printf x > /repo/.env; echo 1) > 0 ))`,
    # `[[ $(echo p | tee /repo/.env) ]]` (tee-arming, not just `>`
    # suppression), a backtick variant, and a `<(...)` process-substitution
    # variant -- all in UNQUOTED interior text, so all return 1 here.
    #
    # Later addition: bash 5.3+ also introduces function substitution forms
    # `${ cmd; }` and `${| cmd; }`, which execute a real command from inside
    # a `[[ ]]`/`(( ))` construct just like `$(...)`. These are distinguished
    # from an ordinary parameter expansion (`${var}`, `${x:-default}`, which
    # never execute arbitrary commands) by requiring whitespace or `|`
    # immediately after the `${`. Confirmed exploit: `[[ -n ${ printf x >
    # /repo/.env; } ]]`.
    #
    # Deliberately over-blocks in the safe direction: `(( $((1+1)) > 0 ))`
    # now leaves its whole region unsuppressed too (an arithmetic expansion
    # is a substitution marker, same as command/process substitution), so
    # "0" is extracted as an apparent write target even though this specific
    # case is actually benign -- accepted per the anti-fail-open philosophy
    # already established in this file: erring toward extraction, never
    # suppression, whenever a substitution might be present.
    #
    # The hquote==2 (double-quote) branch below ALSO checks for a backtick /
    # `$(`/`${`-funsub marker before skipping past a double-quoted character,
    # returning 2 on a hit (distinct from the unquoted path return of 1).
    # Bash double-quote state does not extend into a nested
    # `$(...)`/backtick command substitution or `${ ...; }`/`${| ...; }`
    # function substitution -- those still parse and execute as real
    # commands, real redirects included, even wrapped in outer double
    # quotes -- but this tokenizer own quote state cannot safely resume
    # precise parsing through one, so these are reported as the
    # fail-closed-eligible case rather than the fall-through case. Confirmed
    # exploits that must return 2 here: `[[ -n "$(printf x > /repo/.env)" ]]`,
    # the `(( ))` variant, a double-quoted backtick variant, and a
    # double-quoted `${ ...; }` funsub variant. The hquote==1 (single-quote)
    # branch is intentionally left unchanged -- single quotes genuinely
    # suppress everything in real bash, including command substitution.
    # Process substitution (`<(`/`>(`) is intentionally NOT added to the
    # hquote==2 branch -- it IS genuinely inert inside double quotes in real
    # bash (bash performs no special handling of `<(`/`>(` inside "..."), so
    # excluding it there is correct.
    # Return the first raw position at or after pos that survives Bash
    # pre-tokenization removal of backslash-newline pairs.
    function logical_next_pos(pos, end_pos,   lp) {
      lp = pos
      while (lp + 1 <= end_pos && substr(cmd, lp, 1) == bsl && substr(cmd, lp + 1, 1) == nl)
        lp += 2
      return lp
    }

    function has_nested_substitution(start_pos, end_pos,   hi, hc, hquote, hesc, hnc, hn2, hnpos, hn2pos) {
      hquote = 0
      hesc = 0
      hi = start_pos
      while (hi <= end_pos) {
        hc = substr(cmd, hi, 1)

        if (hesc == 1) { hesc = 0; hi++; continue }
        if (hquote == 1) {
          if (hc == sq) hquote = 0
          hi++
          continue
        }
        if (hquote == 2) {
          if (hc == dq) { hquote = 0; hi++; continue }
          if (hc == bsl) { hesc = 1; hi++; continue }
          # Bash double-quote state does NOT extend into the internal syntax
          # of a nested command substitution (backtick or `$(...)`) or
          # function substitution (`${ ...; }` / `${| ...; }`) -- those still
          # parse and execute their contents as real commands, with real
          # redirects, regardless of being wrapped in outer double quotes. So
          # these markers must be checked here too, but -- unlike the
          # unquoted path below -- a marker found here means this tokenizer
          # cannot safely resume precise parsing through it, so this returns
          # 2 (fail closed), not 1. Only genuinely inert markers inside
          # double quotes -- process substitution `<(...)`/`>(...)`, which
          # bash does NOT treat specially inside "..." -- are deliberately
          # excluded here; that exclusion must stay.
          if (hc == "`") return 2
          if (hc == "$") {
            hnpos = logical_next_pos(hi + 1, end_pos)
            hnc = (hnpos <= end_pos) ? substr(cmd, hnpos, 1) : ""
            if (hnc == "(") return 2
            if (hnc == "{") {
              hn2pos = logical_next_pos(hnpos + 1, end_pos)
              hn2 = (hn2pos <= end_pos) ? substr(cmd, hn2pos, 1) : ""
              if (hn2 == " " || hn2 == "\t" || hn2 == "\n" || hn2 == "|") return 2
            }
          }
          hi++
          continue
        }
        # #816 gap 2: ANSI-C span, same state as find_close (see there) --
        # inert like a single-quoted span, so no marker is looked for inside.
        if (hquote == 3) {
          if (hc == bsl) hesc = 1
          else if (hc == sq) hquote = 0
          hi++
          continue
        }
        if (hc == sq) { hquote = 1; hi++; continue }
        if (hc == dq) { hquote = 2; hi++; continue }
        if (hc == bsl) { hesc = 1; hi++; continue }
        if (hc == "$") {
          hnpos = logical_next_pos(hi + 1, end_pos)
          if (hnpos <= end_pos && substr(cmd, hnpos, 1) == sq) { hquote = 3; hi = hnpos + 1; continue }
        }

        if (hc == "`") return 1
        if (hc == "$" || hc == "<" || hc == ">") {
          hnpos = logical_next_pos(hi + 1, end_pos)
          hnc = (hnpos <= end_pos) ? substr(cmd, hnpos, 1) : ""
          if (hnc == "(") return 1
          if (hc == "$" && hnc == "{") {
            hn2pos = logical_next_pos(hnpos + 1, end_pos)
            hn2 = (hn2pos <= end_pos) ? substr(cmd, hn2pos, 1) : ""
            if (hn2 == " " || hn2 == "\t" || hn2 == "\n" || hn2 == "|") return 1
          }
        }
        hi++
      }
      return 0
    }

    # mark_regions() (#810 Fix 3, hardened by Fix 5; restructured by the
    # round-4 security review): a self-contained quote/escape-aware pre-pass
    # over `cmd`, run once before the main tokenizer loop, that populates
    # suppress[] with every character position falling inside a CLOSED,
    # unquoted, standalone [[ ... ]] or (( ... )) region. Uses its own local
    # quote/escape state (never the main tokenizer loop) so it can run to
    # completion independently beforehand. A region opens on an unquoted,
    # unescaped "[[" or "((" -- for "((", ONLY when it is its own token
    # (is_opener_boundary) followed by whitespace (is_opener_followed_by_ws),
    # per Fix 5, and closes on the next well-formed, properly nested "))"
    # found by find_close() (depth-counting genuinely models real
    # arithmetic/subshell nesting here, per the #810 stabilization review
    # Bug 3 confirmation -- left unchanged). For "[[" (#810 stabilization
    # review, Bug 3 Vectors 2-3; re-narrowed by the round-3 review,
    # Finding 1), ONLY when it is preceded by the same minimal,
    # non-recursible boundary rule as "((" (is_bracket_command_position)
    # followed by whitespace (is_opener_followed_by_ws), and closes on the
    # FIRST standalone "]]" token found by find_close_bracket() -- the real
    # termination rule bash applies for a conditional expression, which does
    # NOT balance nested "["/"]" characters the way the arithmetic/subshell
    # nesting for "(( ))" genuinely does. An opener that fails either
    # boundary/position check is left completely alone (not even a
    # candidate); an opener that passes both but has no matching closer is
    # also left unmarked (anti-fail-open in both cases -- a construct this
    # scan cannot prove is a real, closed conditional/arithmetic region must
    # never suppress a real redirect). A quoted "[[" (e.g. inside a
    # single-quoted echo argument) never opens a region at all, since the
    # quote-state checks below consume it first.
    #
    # Round-4 addition: this SAME forward pass now also maintains the
    # rolling `lastsig`/`beforesig` state consumed by is_opener_boundary /
    # is_bracket_command_position (via is_boundary_char), replacing what was
    # previously a separate, stateless backward `substr()` re-scan of the
    # raw command text (is_opener_boundary used to walk backward from each
    # candidate position itself). `lastsig` is the last character seen so
    # far that reached this functions truly unquoted, unescaped dispatch
    # (the branches below this comment, never the rquote==1/rquote==2/
    # resc==1 early-continue branches above) AND was not a space/tab;
    # `beforesig` is whatever `lastsig` -- via the also-forward-scan-derived
    # `prevunq` (every unquoted/unescaped character, space/tab included) --
    # held immediately before that update. Both start at "" (start-of-
    # string). This single O(1)-extra-state-per-character forward pass gets
    # both round-4 fixes for free: (1) a backslash-escaped or quoted
    # `;`/`&`/`|` never reaches the dispatch that updates lastsig/beforesig,
    # so it can never count as a boundary; (2) `beforesig` lets
    # is_boundary_char reject a `&`/`|` that is really the tail of `>&`/
    # `<&`/`>|` rather than a bare separator. Updating lastsig/beforesig/
    # prevunq happens AFTER a candidate "[["/"((" is checked (so the check
    # sees state as of just before the candidate, exactly mirroring the old
    # backward scans intent of looking at what precedes this position) but
    # for EVERY character that reaches the dispatch, including "["/"("
    # themselves when they do not end up matching as a real, closed region
    # (so a later candidate correctly sees them as ordinary preceding
    # content), and including the quote-opening/escape-starting characters
    # themselves (a single quote, a double quote, a backslash) -- none of
    # which can ever equal the recognized separator or `>`/`<` values, so
    # including them in the rolling state is harmless. When a region IS
    # matched and suppressed, lastsig/beforesig/prevunq are advanced to
    # reflect the closing tokens own last two characters (e.g. the second
    # `]` of `]]`) before `ri` jumps past it, so a construct immediately
    # following the region still sees accurate preceding-character state.
    #
    # Round-5 addition (#810, CRITICAL; routing split by #810 stabilization):
    # once a candidate region is found closed (a matching, well-formed
    # "))"/"]]"), its INTERIOR (the span strictly between the two-char opener
    # and the two-char closer) is re-scanned by has_nested_substitution()
    # (above) before the suppress[] marking loop runs, and its return value
    # routed one of three ways:
    #   0 (no marker) -- suppress the region as an ordinary comparison,
    #     exactly as before.
    #   1 (marker found in UNQUOTED interior text) -- the region is NOT
    #     suppressed at all: nothing is marked for it, and every character in
    #     the span falls through to ordinary redirect/tee handling in the
    #     main tokenizer loop, exactly as an unclosed/malformed region already
    #     does. This is unaffected by the stabilization split -- the existing
    #     unquoted-path tokenizing already correctly extracts a real write
    #     nested this way, no special mechanism needed.
    #   2 (marker found INSIDE a double-quoted span within the interior) --
    #     this tokenizer cannot safely resume precise parsing through the
    #     real syntax of the substitution from inside the main loop own
    #     double-quote handling, so rather than attempt that, the WHOLE
    #     extraction fails closed immediately: `exit 7`. This exits the
    #     entire awk program right here, before the main tokenizing loop
    #     (which has not even started yet -- mark_regions() is a pre-pass) and
    #     before any emit() call, so the "non-zero exit -> emits nothing"
    #     contract holds trivially (see the bwt_extract_targets comment).
    # In cases 0 and 1, `ri` still advances past the whole matched region and
    # lastsig/beforesig/prevunq still update as if it were recognized (it WAS
    # a real, well-formed [[ ]]/(( )) as far as real bash grammar is
    # concerned -- only case 1 interior is deliberately left unsuppressed),
    # so a construct immediately following it still sees accurate boundary
    # state.
    #
    # #816 gap 2: rquote 3 is the ANSI-C span (same state as find_close, see
    # there). Its opening `$` updates lastsig/beforesig/prevunq exactly like
    # any other quote opener, and the scan then resumes just past the quote.
    function mark_regions(   ri, rc, rquote, resc, rnc, rk, close_pos, lastsig, beforesig, prevunq, nsub, rnpos, rskip) {
      rquote = 0
      resc = 0
      lastsig = ""
      beforesig = ""
      prevunq = ""
      ri = 1
      while (ri <= n) {
        rc = substr(cmd, ri, 1)

        if (resc == 1) {
          resc = 0
          ri++
          continue
        }
        if (rquote == 1) {
          if (rc == sq) rquote = 0
          ri++
          continue
        }
        if (rquote == 2) {
          if (rc == dq) rquote = 0
          else if (rc == bsl) resc = 1
          ri++
          continue
        }
        if (rquote == 3) {
          if (rc == bsl) resc = 1
          else if (rc == sq) rquote = 0
          ri++
          continue
        }

        # Unquoted, unescaped dispatch: `rc` is a real character bash itself
        # would see unquoted and unescaped at this exact position.

        if (rc == "[") {
          rnc = (ri + 1 <= n) ? substr(cmd, ri + 1, 1) : ""
          if (rnc == "[" && is_bracket_command_position(lastsig, beforesig) && is_opener_followed_by_ws(ri)) {
            close_pos = find_close_bracket(ri)
            if (close_pos > 0) {
              nsub = has_nested_substitution(ri + 2, close_pos - 2)
              if (nsub == 2) exit 7
              if (nsub == 0) {
                for (rk = ri; rk <= close_pos; rk++) suppress[rk] = 1
              }
              beforesig = (close_pos - 1 >= 1) ? substr(cmd, close_pos - 1, 1) : ""
              lastsig = substr(cmd, close_pos, 1)
              prevunq = lastsig
              ri = close_pos + 1
              continue
            }
          }
        }
        if (rc == "(") {
          rnc = (ri + 1 <= n) ? substr(cmd, ri + 1, 1) : ""
          if (rnc == "(" && is_opener_boundary(ri, 1, lastsig, beforesig) && is_opener_followed_by_ws(ri)) {
            close_pos = find_close(ri, "(", ")")
            if (close_pos > 0) {
              nsub = has_nested_substitution(ri + 2, close_pos - 2)
              if (nsub == 2) exit 7
              if (nsub == 0) {
                for (rk = ri; rk <= close_pos; rk++) suppress[rk] = 1
              }
              beforesig = (close_pos - 1 >= 1) ? substr(cmd, close_pos - 1, 1) : ""
              lastsig = substr(cmd, close_pos, 1)
              prevunq = lastsig
              ri = close_pos + 1
              continue
            }
          }
        }

        rskip = 0
        if (rc == sq) { rquote = 1 }
        else if (rc == dq) { rquote = 2 }
        else if (rc == bsl) { resc = 1 }
        else if (rc == "$") {
          rnpos = logical_next_pos(ri + 1, n)
          if (rnpos <= n && substr(cmd, rnpos, 1) == sq) { rquote = 3; rskip = rnpos }
        }

        if (rc != " " && rc != "\t") {
          beforesig = prevunq
          lastsig = rc
        }
        prevunq = rc
        if (rskip) ri = rskip + 1
        else ri++
      }
    }

    function flush(   wb, wregion) {
      # #810 Fix 4 (critical): capture-then-reset every PER-WORD flag
      # (wordbrace/bracedepth/bracehasdelim/curregion) unconditionally, at
      # the very top of flush(), BEFORE the `if (!wordhas) return` early
      # exit below. A `(( ... ))` / `$(( ... ))` region always ends by
      # dispatching a flush() call with no pending word (the region-closing
      # `)` characters are boundary characters, not word content) -- if the
      # early return ran first, curregion (and these brace flags) would
      # never be cleared for that no-op flush and would leak into the
      # state for the NEXT word instead. A leaked curregion=1 silently
      # suppressed tee-ARMING for a following `tee` word that was never
      # actually inside any region (e.g. `echo $((1+1)) | tee /repo/.env`),
      # a fail-open confirmed against real bash. Every word boundary must
      # clear the previous words leftover per-word flags regardless of
      # whether the new word turns out to be empty.
      wb = wordbrace
      wordbrace = 0
      bracedepth = 0
      bracehasdelim = 0
      wregion = curregion
      curregion = 0
      if (!wordhas) return
      w = word
      word = ""
      wordhas = 0
      # Literal-tilde neutralization: this word starts with ~ but did NOT
      # begin as a plain unquoted tilde (it was quoted, escaped, or preceded
      # by an empty quoted string) -- real shells treat it as a literal
      # filename character, so prefix "./" to keep the downstream safe-var
      # expander from tilde-expanding it (see the wtilde comment in BEGIN).
      if (substr(w, 1, 1) == "~" && !wtilde) w = "./" w
      wtilde = 0

      if (mode == "target") {
        # #810 Fix 1: an unresolved brace-expansion word reaching
        # write-target position fails the WHOLE extraction closed (exit 6)
        # rather than emitting the raw, un-expanded literal -- see the
        # bwt_extract_targets header comment.
        if (wb) exit 6
        emit(w)
        mode = ""
        return
      }
      if (mode == "fddup") {
        if (w !~ /^[0-9]+$/) {
          if (w != "-") {
            if (wb) exit 6
            emit(w)
          }
        }
        mode = ""
        return
      }

      if (tee == 1) {
        if (w == "--") {
          tee = 2
        } else if (substr(w, 1, 1) == "-") {
          # option word (e.g. -a) -- consumed, nothing to do
        } else {
          if (wb) exit 6
          emit(w)
          tee = 2
        }
        return
      }
      if (tee == 2) {
        if (wb) exit 6
        emit(w)
        return
      }

      # Plain (non-target, non-fddup, not-mid-tee-scan) word: a basename-"tee"
      # match is ALWAYS treated as a tee invocation, unconditionally,
      # regardless of position (#795 round 3 -- see the function-level
      # header comment for why command-position tracking was reverted).
      # #810 Fix 3: a word entirely inside a closed [[ ... ]] / (( ... ))
      # region never arms tee (defense-in-depth alongside the `>`
      # suppression above).
      bn = w
      sub(/.*\//, "", bn) # basename, so /usr/bin/tee and ./tee are matched too
      if (bn == "tee" && !wregion) { tee = 1; pathwrite = 1 }
    }

    # closespan() (#816 gap 1): called when a quoted span closes (or the
    # command ends inside one). A delimited tee in the span text -- the same
    # word-boundary rule as bwt_has_delimited_tee -- marks the command as
    # carrying quoted write-shaped text; qspan is reset for the next span.
    function closespan() {
      if (qspan ~ /(^|[^A-Za-z0-9_])tee([^A-Za-z0-9_]|$)/) quotedwrite = 1
      qspan = ""
    }

    # emit(w) -- buffer an extracted target into outbuf[] (printed only once
    # the whole scan completes successfully, see the print loop above), with
    # a buffer-time backstop (Fix A / #795 round 2 defense-in-depth) against
    # ever emitting a raw embedded newline: the caller side reads targets one
    # per physical line, so a word containing an embedded newline would
    # otherwise silently fragment into two separate (individually innocuous-
    # looking) lines. In practice this should no longer occur after the
    # esc==1 line-continuation fix above, but if it ever does, replace the
    # embedded newline with a character ("$") that bwt_is_unresolved already
    # treats as unresolved -- so a future edge case fails closed (block)
    # rather than silently fragmenting again.
    function emit(w2,   e) {
      outn++
      if (index(w2, nl) > 0) {
        e = w2
        gsub(nl, "$", e)
        outbuf[outn] = e
        return
      }
      outbuf[outn] = w2
    }
  '
}

# ---------------------------------------------------------------------------
# bwt_ap_first_line <command>
#
# Prints only the FIRST LINE of <command> (#1036 Fix 6). Callers use this
# exclusively when building an apply_patch exit-8 BLOCKED message: the raw
# command text for a recognized apply_patch envelope IS the diff body, which
# may itself contain the exact secret material (e.g. the contents of a
# `.env` file, an API key) that a caller like check-sensitive-files.sh just
# correctly refused to write. Interpolating the WHOLE command into a BLOCKED
# stderr message would surface that secret into hook transcripts/logs,
# defeating the guard's own purpose (flow/AGENTS.md: no secrets in error
# responses). The first line alone -- always either the bare
# `*** Begin Patch` sentinel or the `apply_patch <<'DELIM'`/`<<-"DELIM"`
# wrapper line -- is envelope syntax, never body content, and is enough for
# a human to identify which command was blocked without reprinting arbitrary
# diff text. Uses a POSIX `${var%%pattern}` split on a literal newline
# (never a subprocess) so this stays as cheap as the other pre-filters here.
bwt_ap_first_line() {
  _bwt_afl_nl='
'
  printf '%s\n' "${1%%"${_bwt_afl_nl}"*}"
}

# ---------------------------------------------------------------------------
# bwt_is_apply_patch_payload <command>
#
# Cheap, subprocess-free `case` pre-filter (#1036): true when <command> either
# is line-anchored on the sentinel `*** Begin Patch` -- the literal text
# appears at the very start of <command> or immediately after a newline
# character -- or mentions the `apply_patch` verb anywhere at all. Leading
# blank/whitespace-only lines before the sentinel are tolerated for free:
# whatever precedes a newline does not change that the sentinel line itself is
# still immediately preceded by a newline character.
#
# This is ONLY a pre-filter, same tier as bwt_has_write_candidate -- it never
# decides the branch outcome on its own; bwt_apply_patch_targets (below) does
# the real strict-shape/parse decision. Because both callers use it as a GATE
# in front of that parser, the pre-filter must admit EVERY shape the parser
# accepts, or the parser's own handling of a shape becomes unreachable and the
# command silently falls through to the tokenizer instead.
#
# Fix 7 (#1045 review): the previous column-0-only sentinel test did exactly
# that to `<<-` heredocs. A `<<-'EOF'` body is written specifically so it CAN
# be tab-indented, and the natural spelling indents the `*** Begin Patch`
# sentinel along with everything else -- so the very shape Fix 1 taught the
# parser to tab-strip could never reach the parser. It fell through to
# bwt_has_write_candidate, which is false for an arrow-free diff body, and the
# hook exited 0: a full guard bypass that the parser-level Fix 1 tests could
# not see, because they call the parser directly. The verb test below closes
# it structurally (matching the WRAPPER line, which is never indented) rather
# than by enumerating indentation spellings the parser might later widen
# again.
#
# Over-admission here is free and deliberate: any command whose first non-blank
# line is not the strict envelope shape gets exit 9 from the parser and falls
# back to the tokenizer exactly as before. A sentinel appearing mid-line in a
# command that never says `apply_patch` (e.g.
# `echo "*** Begin Patch" > /dev/null`) is still correctly NOT recognized.
#
# Every `*` in the quoted pattern literals below is matched literally (quoting
# strips its glob meaning in a POSIX case pattern) -- only the UNQUOTED `*`
# characters surrounding the literals (the leading/trailing wildcard spans)
# are real glob operators.
bwt_is_apply_patch_payload() {
  case "$1" in
    '*** Begin Patch'*) return 0 ;;
  esac
  case "$1" in
    *'
*** Begin Patch'*) return 0 ;;
  esac
  case "$1" in
    *apply_patch*) return 0 ;;
  esac
  return 1
}

# ---------------------------------------------------------------------------
# bwt_apply_patch_targets <command>
#
# Strict-shape apply_patch envelope parser (#1036). Recognizes a command ONLY
# when the WHOLE command is a bare apply_patch envelope: either literal
# `*** Begin Patch ... *** End Patch` text with nothing else in the command,
# or that same text wrapped in a bare `apply_patch <<DELIM`/`apply_patch
# <<-DELIM` heredoc invocation (any delimiter spelling; only the
# non-expanding ones parse through to exit 0) with nothing else on the
# wrapper line and nothing else in the command. Emits one
# declared target per line (the payload of `*** Add File:`, `*** Update
# File:`, `*** Delete File:`, and `*** Move to:`, each recorded verbatim
# minus a trailing CR) on success.
#
# Exit codes (mirroring bwt_extract_targets' own fail-closed convention --
# "non-zero exit -> emits nothing" is a hard invariant here too):
#   0 -- recognized, well-formed envelope; declared targets printed.
#   3 -- awk is missing from PATH (fail closed, emits nothing).
#   8 -- RECOGNIZED but malformed: the wrapper/bare line IS the strict shape,
#        but the envelope itself does not parse (an EXPANDING heredoc
#        delimiter -- only the non-expanding `<<'D'`/`<<"D"`/`<<\D` spellings
#        and their `<<-` variants are accepted, with any amount of whitespace
#        around the operator, since a bare unquoted delimiter lets the shell
#        expand the heredoc body so the declared paths in the raw text would
#        not be what actually gets written; a delimiter spelling this parser
#        cannot classify either way (`<<E'OF'`); a here-STRING payload
#        (`<<<"$p"`), whose text this parser cannot see at all; a missing
#        `*** Begin Patch`; a missing `*** End
#        Patch`; no line exactly matching the heredoc delimiter -- bash's
#        real termination rule, checked on the `<<-`-tab-stripped text when
#        applicable, and against the line's RAW (never CR-stripped) bytes --
#        see the Fix 1/2/B notes on the function body below;
#        non-blank content between `*** End Patch` and the heredoc
#        terminator; zero declared paths; an empty declared path; or a
#        declared path whose payload needed more than the single
#        conventional separator-space trim, i.e. still had leading/trailing
#        whitespace after it). Callers MUST block on this.
#   9 -- NOT the strict shape at all (anything before the verb, extra tokens
#        after the delimiter word on the wrapper line, an assignment prefix, a
#        `&&`/`;`/`|`/subshell operator, an apply_patch invocation with no
#        heredoc redirect at all, or non-whitespace content after the closing
#        sentinel/terminator). This is the ONLY non-zero code that is NOT a
#        block instruction -- callers fall back unchanged to the ordinary
#        bwt_extract_targets tokenizer path. It means "the tokenizer can do
#        better with this command", never "this parser did not recognize a
#        spelling of its own shape" (#1045 Fix 7).
#
# A column-0 `***`-looking line inside the body that is not one of the four
# recognized directive prefixes, and is not the `*** End of File` chunk
# marker (#1045 Fix 8), is extracted as a target too, verbatim: real hunk
# content is always prefixed with ` `/`+`/`-`/`@@`, so a genuine unknown
# column-0 `***` line really does terminate the hunk as far as the real
# parser is concerned -- over-extraction of an UNKNOWN line only ever costs
# an over-block, never a silent under-extraction (which would be a bypass).
# That trade does not extend to markers the grammar defines: those are
# skipped by name, because over-extracting one is an unconditional block of
# an entirely legitimate patch shape.
#
# Implementation note: a single `awk` pass over stdin (`printf | awk`, never
# `ENVIRON`) sidesteps bwt_extract_targets' 100000-byte MAX_ARG_STRLEN
# pre-check, which would otherwise over-block a large but legitimate patch --
# an apply_patch envelope routinely exceeds that threshold for a
# multi-hundred-line diff.
bwt_apply_patch_targets() {
  command -v awk >/dev/null 2>&1 || return 3

  printf '%s\n' "$1" | awk '
    { lines[NR] = $0 }
    END {
      n = NR
      sq = sprintf("%c", 39)  # single quote
      dq = sprintf("%c", 34)  # double quote

      # Fix B (#1036 second review): `lines[]` stays RAW here -- CR is never
      # stripped globally up front. Real bashs heredoc-terminator matching
      # is byte-exact against the raw line and does NOT strip a trailing CR
      # before comparing a candidate line to the delimiter, so a line like
      # "EOF\r" is NOT a valid terminator to bash (bash keeps reading) even
      # though `sub(/\r$/, "", ...)` would make it look like an exact match
      # for delimiter "EOF". Stripping CR upfront over the whole array (the
      # prior approach) let a decoy CR-suffixed line further up masquerade as
      # the terminator, making the parser find its boundary EARLIER than
      # bashs real one -- content genuinely still inside the real heredoc
      # body then read as "trailing" and could fall back to exit 9 (tokenizer
      # path), smuggling body content past this parsers own extraction. CR is
      # instead stripped locally, per line, at every site below that performs
      # a SENTINEL/blank/directive-payload comparison (never at the
      # heredoc-terminator scan, Fix 2 below, which must see the raw bytes).
      # `<<-` tab-stripping (below) still mutates `lines[]` in place and runs
      # before the terminator scan, matching bashs own `<<-` semantics of
      # stripping leading tabs from both the body AND the terminator line
      # itself before the comparison.

      first = 0
      for (i = 1; i <= n; i++) {
        t = lines[i]
        gsub(/[ \t\r]/, "", t)
        if (t != "") { first = i; break }
      }
      if (first == 0) exit 9

      L = lines[first]
      Lclean = L
      sub(/\r$/, "", Lclean)

      if (Lclean == "*** Begin Patch") {
        shape = "bare"
        beginIdx = first
      } else {
        trimmed = Lclean
        gsub(/^[ \t]+/, "", trimmed)
        gsub(/[ \t]+$/, "", trimmed)

        # Fix 7 (#1045 review): parse the wrapper line STRUCTURALLY -- verb,
        # then redirect operator, then delimiter word -- instead of requiring
        # exactly two whitespace-separated tokens. The token-count shape
        # rejected spellings bash accepts for a bare, non-expanding heredoc on
        # an otherwise-identical invocation:
        #   `apply_patch << 'EOF'`  (space after `<<`  -> 3 tokens)
        #   `apply_patch <<\EOF`    (backslash-escaped -> matched no pattern)
        #   `apply_patch<<'EOF'`    (no space at all   -> 1 token)
        # Each returned 9, which is the PERMISSIVE bucket: callers fall back
        # to the tokenizer, an arrow-free diff body yields no write candidate,
        # and the write is silently allowed. Exit 9 must mean "shell-composed,
        # the tokenizer can do better", never "this parser did not recognize a
        # spelling of its own shape".
        #
        # Consequently, once the first non-blank line IS an `apply_patch`
        # invocation with a heredoc-ish redirect, every remaining failure is
        # exit 8 (block) rather than exit 9 -- the tokenizer has nothing
        # better to offer for an apply_patch envelope it also cannot read.
        # The one exception is genuine trailing shell composition on the
        # wrapper line (`after` non-empty below), which is exactly the case
        # the tokenizer DOES model and which keeps its pre-existing exit 9.
        if (trimmed !~ /^apply_patch([ \t]|<)/) exit 9
        rest = substr(trimmed, length("apply_patch") + 1)
        gsub(/^[ \t]+/, "", rest)
        # Not a heredoc redirect at all (`apply_patch f.patch`,
        # `apply_patch < f.patch`): the envelope text is not in the command,
        # so there is nothing here to parse -- unchanged fall-back.
        if (rest !~ /^<</) exit 9

        if (rest ~ /^<<-/) {
          op = "<<-"
        } else {
          op = "<<"
        }
        rest = substr(rest, length(op) + 1)
        # A third `<` is a here-STRING (`apply_patch <<<"$patch"`), not a
        # heredoc: the payload is a shell word this parser cannot see, so its
        # declared targets are unknowable. Recognized invocation, unverifiable
        # payload -> fail closed.
        if (substr(rest, 1, 1) == "<") exit 8
        gsub(/^[ \t]+/, "", rest)
        if (rest == "") exit 8

        # Split the delimiter word from any trailing content. A quoted
        # delimiter ends at its closing quote (it may legally contain spaces);
        # an unquoted one ends at the first whitespace.
        c = substr(rest, 1, 1)
        if (c == sq || c == dq) {
          e = index(substr(rest, 2), c)
          if (e == 0) exit 8
          delim = substr(rest, 2, e - 1)
          after = substr(rest, e + 2)
          quoted = 1
        } else {
          word = rest
          sub(/[ \t].*$/, "", word)
          after = substr(rest, length(word) + 1)
          if (word ~ /^\\[A-Za-z_][A-Za-z0-9_]*$/) {
            # `<<\EOF` -- backslash-escaping the delimiter suppresses body
            # expansion exactly like quoting it does, so the declared paths in
            # the raw text ARE what apply_patch receives. Accept as quoted.
            delim = substr(word, 2)
            quoted = 1
          } else if (word ~ /^[A-Za-z_][A-Za-z0-9_]*$/) {
            quoted = 0
            delim = word
          } else {
            # A partially-quoted or otherwise unmodelled delimiter spelling
            # (`<<E'OF'`, `<<"A`). Whether the body expands cannot be decided
            # here -> fail closed.
            exit 8
          }
        }

        gsub(/^[ \t]+/, "", after)
        gsub(/[ \t]+$/, "", after)
        # Extra tokens after the delimiter word (`apply_patch <<'EOF' && rm x`)
        # are real shell composition, which the tokenizer models better than
        # this parser does -- unchanged fall-back.
        if (after != "") exit 9
        if (delim == "") exit 8
        if (!quoted) exit 8

        shape = "wrapper"
        wrapperIdx = first

        # Fix 1 (#1036 review): a `<<-` heredoc strips ALL leading tab
        # characters from every line of its body before the real shell (and
        # thus the real apply_patch invocation) ever sees it -- including
        # the delimiter/terminator line itself, which is why `<<-` alone
        # permits an indented closing line. Replicate that stripping here as
        # a single early pass over every remaining RAW line, BEFORE any
        # comparison (including the Fix B terminator scan below) runs, so
        # terminator matching (Fix 2 below), sentinel matching (`*** Begin
        # Patch` below), and directive-prefix matching (the extraction loop
        # further down) all operate on the exact tab-stripped text bash
        # itself would parse -- never ad hoc at each comparison site, which
        # risks missing one. Without this, a tab-indented `*** Add File: ...`
        # line inside a quoted-delimiter `<<-` body fails the directive
        # loops exact `***`-prefix check and its target is silently dropped
        # -- a full guard bypass.
        if (op == "<<-") {
          for (i = wrapperIdx + 1; i <= n; i++) sub(/^\t+/, "", lines[i])
        }

        beginIdx = 0
        for (i = wrapperIdx + 1; i <= n; i++) {
          t = lines[i]
          gsub(/[ \t\r]/, "", t)
          if (t != "") { beginIdx = i; break }
        }
        if (beginIdx == 0) exit 8
        Bclean = lines[beginIdx]
        sub(/\r$/, "", Bclean)
        if (Bclean != "*** Begin Patch") exit 8

        # Fix 2 (#1036 review): bash terminates a heredoc ONLY on a line
        # that is EXACTLY equal to the delimiter (after any `<<-`
        # tab-stripping above) -- never on a line that merely starts with,
        # or is otherwise glued to, the delimiter. If no line anywhere in
        # the remaining input exactly matches, real bash treats the ENTIRE
        # REST OF INPUT as heredoc body (emitting only a
        # "delimited by end-of-file" warning, still executing the command
        # with that full body) -- so a missing exact terminator is
        # envelope-parse territory within the recognized wrapper shape, not
        # shell composition: fail closed (exit 8), matching this functions
        # existing missing-`*** Begin/End Patch` precedent, rather than
        # falling back to the tokenizer (exit 9) the way a since-removed
        # "glued delimiter" heuristic previously (and wrongly) did.
        #
        # Fix B (#1036 second review): this comparison is against
        # lines[i] -- the RAW, never-CR-stripped (but `<<-`-tab-stripped, if
        # applicable) line text -- deliberately, matching bashs own
        # byte-exact terminator comparison. A decoy line that merely LOOKS
        # like the delimiter once CR-stripped (e.g. "EOF\r" for delimiter
        # "EOF") must never match here; only the true, later, byte-exact
        # terminator line may.
        termIdx = 0
        for (i = beginIdx + 1; i <= n; i++) {
          if (lines[i] == delim) { termIdx = i; break }
        }
        if (termIdx == 0) exit 8
      }

      if (shape == "bare") {
        endIdx = 0
        for (i = beginIdx + 1; i <= n; i++) {
          Eclean = lines[i]
          sub(/\r$/, "", Eclean)
          if (Eclean == "*** End Patch") { endIdx = i; break }
        }
        if (endIdx == 0) exit 8
        bodyLast = endIdx - 1
        for (i = endIdx + 1; i <= n; i++) {
          t = lines[i]
          gsub(/[ \t\r]/, "", t)
          if (t != "") exit 9
        }
      } else {
        endIdx = 0
        for (i = beginIdx + 1; i < termIdx; i++) {
          Eclean = lines[i]
          sub(/\r$/, "", Eclean)
          if (Eclean == "*** End Patch") { endIdx = i; break }
        }
        if (endIdx == 0) exit 8
        bodyLast = endIdx - 1

        # Fix 3 (#1036 review): content strictly between `*** End Patch` and
        # the heredoc terminator line is still inside the heredoc body --
        # real apply_patch would see it too -- so it must be validated
        # exactly like the region below already validates content trailing
        # the terminator, and exactly like the bare-shape branch above
        # already validates its own equivalent trailing region. Any
        # non-blank line here means the recognized wrapper shapes body does
        # not parse as a clean envelope: fail closed (exit 8), consistent
        # with this functions other envelope-parse-failure-within-
        # recognized-shape cases (missing `*** Begin/End Patch`, missing
        # terminator, empty/malformed declared path) -- never silently
        # dropped as it was before this fix.
        for (i = endIdx + 1; i < termIdx; i++) {
          t = lines[i]
          gsub(/[ \t\r]/, "", t)
          if (t != "") exit 8
        }

        for (i = termIdx + 1; i <= n; i++) {
          t = lines[i]
          gsub(/[ \t\r]/, "", t)
          if (t != "") exit 9
        }
      }

      outn = 0
      for (i = beginIdx + 1; i <= bodyLast; i++) {
        ln = lines[i]
        sub(/\r$/, "", ln)
        if (substr(ln, 1, 3) != "***") continue
        # Fix 8 (#1045 review): `*** End of File` belongs to the apply_patch
        # chunk grammar -- it marks a hunk that runs to the end of the file --
        # and is not a path. The non-directive fallback below emitted it
        # verbatim as a "declared target", which guard-main-worktree.sh then
        # joined to cwd, canonicalized inside the repo root, and hard-blocked
        # with a nonsensical `BLOCKED: Bash write to <root>/*** End of File`
        # message -- so EVERY `*** Update File:` patch whose last chunk
        # reached EOF was rejected. The "over-extraction only ever costs an
        # over-block" rationale in the header block above holds for UNKNOWN
        # `***` lines; it does not hold for a marker the grammar defines,
        # where the over-block is unconditional.
        # NOTE (apostrophes): this awk program is a single-quoted shell
        # string, so no comment in it may contain a literal apostrophe.
        if (ln == "*** End of File") continue
        isDirective = 1
        if (index(ln, "*** Add File:") == 1) {
          p = substr(ln, length("*** Add File:") + 1)
        } else if (index(ln, "*** Update File:") == 1) {
          p = substr(ln, length("*** Update File:") + 1)
        } else if (index(ln, "*** Delete File:") == 1) {
          p = substr(ln, length("*** Delete File:") + 1)
        } else if (index(ln, "*** Move to:") == 1) {
          p = substr(ln, length("*** Move to:") + 1)
        } else {
          isDirective = 0
          p = ln
        }
        if (isDirective) {
          # Fix 4 (#1036 review): the directive convention is exactly ONE
          # separator space after the colon -- strip that single
          # conventional space, then fail closed (exit 8) if trimming ALL
          # remaining leading/trailing whitespace still changes the string.
          # This rejects a double-space (`*** Add File:  /etc/passwd`,
          # which without this check would misclassify the still-space-
          # prefixed payload as a RELATIVE path even though it is meant to
          # be absolute) and a trailing space (`*** Add File: .env `, which
          # would evade check-sensitive-files.sh anchored globs) rather
          # than silently emitting either as if it were a clean path. A
          # non-directive column-0 `***` line (the fallback branch above)
          # is unaffected -- it is extracted verbatim, unchanged.
          sub(/^ /, "", p)
          if (p == "") exit 8
          trimmed = p
          gsub(/^[ \t]+/, "", trimmed)
          gsub(/[ \t]+$/, "", trimmed)
          if (trimmed != p) exit 8
        }
        outn++
        outbuf[outn] = p
      }

      if (outn == 0) exit 8

      for (k = 1; k <= outn; k++) print outbuf[k]
    }
  '
}

# ---------------------------------------------------------------------------
# bwt_mentions_git_location <command>
#
# Pre-filter for the detector below (#2073), in shell builtins only so that an
# unrelated command never needs awk. It deletes quotes, backslashes, `$` and
# newlines first, so `GIT_D""IR=` or a continued name cannot slip past. The
# subshell body keeps the `set -f` and IFS changes local.
bwt_mentions_git_location() (
  set -f
  IFS="\"'\\\$
"
  # shellcheck disable=SC2086 # splitting on these characters deletes them
  set -- $1
  IFS=
  case "$*" in
    *GIT_DIR*=* | *GIT_WORK_TREE*=* | *[Cc][Oo][Rr][Ee].[Ww][Oo][Rr][Kk][Tt][Rr][Ee][Ee]*) exit 0 ;;
  esac
  exit 1
)

# ---------------------------------------------------------------------------
# bwt_has_git_location_override <command>
#
# Detects what can leave core.worktree in a shared git config (#2073):
#   - GIT_DIR=/GIT_WORK_TREE= (and +=) at command position, after a
#     declaration builtin, after env, or before the command of an env -S
#     string;
#   - a `git config` write of core.worktree, also when xargs supplies the
#     value. Reads and --unset are allowed.
# Returns 0 found, 1 none. Anything else means the command was not inspected
# and the caller must block: 3/4/5 as in bwt_check_input, 8 for an awk failure,
# a scan that ends inside a quote, substitution or unquoted ${ }, a ${ cmd; }
# substitution, or a quote inside a double-quoted ${ }.
#
# Substitutions are scanned even inside double quotes. A heredoc body is
# skipped only when its terminator line exists. Words are compared after quote
# removal, but a command-position assignment needs an unquoted name, as in bash.
#
# Accepted residuals: --git-dir/--work-tree flags, script files, eval or
# `bash -c` text, heredoc text fed to a shell, a substitution inside an
# unquoted-delimiter heredoc body, read, printf -v or a for-loop variable, a
# default assignment (`${GIT_DIR:=x}`) followed by export, names built by
# expansion or ANSI-C escapes, a `git config` write inside an env -S string,
# a key supplied through xargs, a value piped to parallel, git --shallow-file
# before config, and these before an assignment: an argument of `sudo -c` or
# --login-class, BSD `env -P dir`, an empty variable after env or inside an
# env -S string, an empty first split string, an escaped tab or newline in an
# ANSI-C split string, and a split string ending in an option whose argument
# follows it.
#
# Blocked by decision although it is a read: `git config core.worktree` without
# --get run through xargs (`xargs -I{} git -C {} config core.worktree`).
bwt_has_git_location_override() {
  bwt_check_input "$1" || return $?
  _bwt_gl=$(LC_ALL=C BWT_CMD="$1" awk '
    # State is kept per substitution depth d: the word being read, and the
    # facts about the simple command it belongs to. cmdpos: the next word can
    # be a command. decl, envm and gitm (1 after git, 2 after config) say which
    # rules apply. wskip: the next word is an option argument. sarg: it is the
    # string of env -S. xa: xargs runs in this command. skip: it is a redirect
    # target. cread: this git config call writes no value. np, p1 and p2: its
    # positional words. pe: unquoted ${ } still open in the word. dqpe: ${ }
    # opened inside the current double-quoted span and still open.
    function reset_word() { word[d] = ""; has[d] = 0; lit[d] = 1; plain[d] = 0 }
    function new_command() {
      cmdpos[d] = 1; decl[d] = 0; envm[d] = 0; gitm[d] = 0; wrap[d] = ""
      wskip[d] = 0; skip[d] = 0; cread[d] = 0; np[d] = 0; p1[d] = ""; p2[d] = ""
      sarg[d] = 0; xa[d] = 0
    }
    # True when w is a long option of list, or a prefix of one, as getopt reads it.
    function longopt(w, list) { return w ~ /^--[a-z][a-z0-9-]*$/ && index(list, " " w) }
    # True when the env option w takes the next word as its argument.
    function env_takes_arg(w) {
      return w ~ /^-[i0v]*[uCa]$/ || longopt(w, " --unset --chdir --argv0")
    }
    # True when the word w, an option of the wrapper by, takes the next word.
    function wrapper_takes_arg(by, w) {
      if (by == "exec") return w == "-a"
      if (by == "sudo" && longopt(w, sudoopts)) return 1
      return by ~ /^(sudo|doas)$/ && w ~ /^-[A-Za-z]*[ugCDhprRtTU]$/
    }
    # env -S splits its string into words itself. Look for an assignment before
    # the command those words name. Uses only local state, so the caller goes on
    # to read the same word as before. Of the escapes only \_ separates words;
    # \t, \n and the others stay inside one. An escaped backslash is replaced
    # first, so that the _ after it does not read as a separator.
    function split_string(s,   a, m, j, k, c, w, inq, inside, arg) {
      gsub(/\\\\/, "x", s)
      gsub(/\\_/, " ", s)
      m = split(s, a, /[ \t\n\r\f\v]+/)
      inq = ""
      arg = 0
      for (j = 1; j <= m; j++) {
        if (a[j] == "") continue
        inside = inq
        w = ""
        for (k = 1; k <= length(a[j]); k++) {
          c = substr(a[j], k, 1)
          if (c == bsl) { k++; w = w substr(a[j], k, 1) }
          else if (inq == "" && (c == sq || c == dq)) inq = c
          else if (c == inq) inq = ""
          else w = w c
        }
        if (inside != "") continue
        if (arg) { arg = 0; continue }
        if (w ~ /^-/) { arg = env_takes_arg(w); continue }
        if (w ~ name) { found = 1; return }
        if (!index(w, "=")) return
      }
    }
    # -S alone, in a cluster such as -iS, with attached text, or --split-string
    # and its prefixes.
    function env_split_option(w,   eq, opt) {
      if (match(w, /^-[i0v]*S/)) {
        if (length(w) > RLENGTH) split_string(substr(w, RLENGTH + 1))
        else sarg[d] = 1
        return
      }
      eq = index(w, "=")
      opt = eq ? substr(w, 1, eq - 1) : w
      if (longopt(opt, " --split-string")) {
        if (eq) split_string(substr(w, eq + 1))
        else sarg[d] = 1
      }
    }
    function open_ctx(x) { d++; closer[d] = x; q[d] = 0; pe[d] = 0; dqpe[d] = 0; incase[d] = 0; reset_word(); new_command() }
    function close_ctx(   t) {
      if (pe[d] > 0) torn = 1
      end_command()
      t = closer[d]
      d--
      # Only a command boundary or `{` can follow a subshell or `name()`.
      if (t == "(") cmdpos[d] = 1
    }
    # plain[d] counts the unquoted prefix; lit[d] says the whole word is unquoted.
    function add(c, quoted) {
      word[d] = word[d] c
      has[d] = 1
      if (quoted) lit[d] = 0
      else if (lit[d]) plain[d]++
    }
    function mark() { has[d] = 1; lit[d] = 0 }
    function end_word() {
      if (!has[d]) return
      if (skip[d]) skip[d] = 0
      else take(word[d])
      reset_word()
    }
    function end_command(   key, need) {
      end_word()
      if (gitm[d] == 2 && !cread[d]) {
        key = p1[d]
        need = 2
        if (key == "set") { key = p2[d]; need = 3 }
        # xargs appends the value, so the command text is one word short.
        if (xa[d]) need--
        if (np[d] >= need && tolower(key) == "core.worktree") found = 1
      }
      new_command()
    }
    function take(w,   base, key) {
      base = w
      sub(/.*\//, "", base)
      if (base == "xargs") xa[d] = 1
      if (envm[d]) {
        if (wskip[d]) { wskip[d] = 0; return }
        if (sarg[d]) { sarg[d] = 0; split_string(w) }
        if (w ~ /^-/) {
          env_split_option(w)
          if (env_takes_arg(w)) wskip[d] = 1
          return
        }
        if (w ~ name) { found = 1; return }
        if (index(w, "=")) return
        # The command env runs.
        envm[d] = 0; cmdpos[d] = 1; wrap[d] = ""
      }
      if (decl[d]) { if (w ~ name) found = 1; return }
      if (gitm[d] == 1) {
        if (wskip[d]) { wskip[d] = 0; return }
        if (w ~ /^(-C|-c|--git-dir|--work-tree|--namespace|--config-env|--attr-source)$/) wskip[d] = 1
        else if (w !~ /^-/) gitm[d] = (w == "config") ? 2 : 0
        return
      }
      if (gitm[d] == 2) {
        if (wskip[d]) { wskip[d] = 0; return }
        # git stops reading options at the key: a later word is a value.
        key = (p1[d] == "set") ? p2[d] : p1[d]
        if (tolower(key) == "core.worktree") { np[d]++; return }
        if (w ~ /^(--get|--unset|--list|--edit|--remove-section|--rename-section)/ || w == "-l" || w == "-e") {
          if (np[d] == 0) cread[d] = 1
        }
        # -f or -t last in a short bundle, or a long option or its prefix,
        # takes the next word. In -tint the argument is attached.
        else if (w ~ /^-[^-ft]*[ft]$/ || longopt(w, argopts)) wskip[d] = 1
        else if (w !~ /^-/) {
          np[d]++
          if (np[d] == 1) p1[d] = w
          if (np[d] == 2) p2[d] = w
        }
        return
      }
      if (cmdpos[d]) {
        if (wskip[d]) { wskip[d] = 0; return }
        if (match(w, /^[A-Za-z_][A-Za-z0-9_]*(\[[^]]*\])?[+]?=/) && plain[d] >= RLENGTH) {
          if (w ~ name) found = 1
          return
        }
        if (lit[d] && w ~ /^(if|then|elif|else|while|until|do|!|[{]|coproc)$/) return
        if (base ~ /^(command|builtin|exec|time|nohup|sudo|doas)$/) { wrap[d] = base; return }
        if (wrap[d] != "" && w ~ /^-/) {
          if (wrapper_takes_arg(wrap[d], w)) wskip[d] = 1
          return
        }
        cmdpos[d] = 0
        if (lit[d] && w == "case") incase[d]++
        if (lit[d] && w == "esac") incase[d]--
        if (w ~ /^(export|declare|typeset|local|readonly)$/) decl[d] = 1
        if (base == "env") envm[d] = 1
      } else if (lit[d] && w == "{") cmdpos[d] = 1
      if (base == "env" && lit[d]) envm[d] = 1
      else if (base == "git") gitm[d] = 1
    }
    function read_delimiter(   c, t, dash) {
      dash = 0
      if (substr(cmd, i, 1) == "-") { dash = 1; i++ }
      while (substr(cmd, i, 1) == " " || substr(cmd, i, 1) == "\t") i++
      t = ""
      while (i <= n) {
        c = substr(cmd, i, 1)
        if (index(" \t;&|<>()`" nl, c) > 0) break
        i++
        if (c != sq && c != dq && c != bsl) t = t c
      }
      if (t != "") { hn++; hd[hn] = t; hdash[hn] = dash }
    }
    # Called at the start of a line: move past each pending heredoc body whose
    # terminator exists. Without one the text stays in the scan.
    function skip_heredocs(   k, j, e, line) {
      for (k = 1; k <= hn; k++) {
        j = i
        while (j <= n) {
          e = j
          while (e <= n && substr(cmd, e, 1) != nl) e++
          line = substr(cmd, j, e - j)
          if (hdash[k]) sub(/^\t+/, "", line)
          j = e + 1
          if (line == hd[k]) { i = j; break }
        }
      }
      hn = 0
    }
    BEGIN {
      sq = sprintf("%c", 39)
      dq = sprintf("%c", 34)
      bsl = sprintf("%c", 92)
      nl = sprintf("%c", 10)
      name = "^(GIT_DIR|GIT_WORK_TREE)[+]?="
      argopts = " --file --blob --type --default --comment --value --url"
      # --login-class stays out: the flag --login is a prefix of it.
      sudoopts = " --user --group --close-from --chdir --host --prompt --chroot --role --type --other-user --command-timeout"
      cmd = ENVIRON["BWT_CMD"]
      n = length(cmd)
      found = 0
      torn = 0
      hn = 0
      d = 0
      open_ctx("")
      i = 1
      while (i <= n) {
        c = substr(cmd, i, 1)
        i++
        nc = (i <= n) ? substr(cmd, i, 1) : ""
        if (q[d] == 1) { if (c == sq) q[d] = 0; else add(c, 1); continue }
        if (q[d] == 3) {
          if (c == sq) q[d] = 0
          else if (c == bsl) { add(nc, 1); i++ }
          else add(c, 1)
          continue
        }
        if (c == bsl) {
          i++
          if (nc == nl) continue
          if (q[d] == 2 && index("$`" dq bsl, nc) == 0) add(c, 1)
          add(nc, 1)
          continue
        }
        # $$ is the shell PID: its second $ opens nothing.
        if (c == "$" && nc == "$") { i++; add(c, q[d] == 2); add(nc, q[d] == 2); continue }
        if (c == "$" && nc == "(") { i++; mark(); open_ctx(")"); continue }
        if (c == "`") {
          if (closer[d] == "`") close_ctx()
          else { mark(); open_ctx("`") }
          continue
        }
        # ${ followed by a blank or | is a command substitution. Its commands
        # would be read as part of the word, quoted or not: fail closed.
        funsub = (c == "$" && nc == "{" && substr(cmd, i + 1, 1) ~ /^[ \t\n|]$/)
        if (funsub) torn = 1
        if (q[d] == 2) {
          if (c == "$" && nc == "{" && !funsub) dqpe[d]++
          else if (dqpe[d] > 0) {
            # A quote inside ${ } does not pair the way this scan reads it.
            if (c == dq || c == sq) torn = 1
            else if (c == "}") dqpe[d]--
          }
          if (c == dq) { q[d] = 0; dqpe[d] = 0 }
          else add(c, 1)
          continue
        }
        if (c == "$" && nc == sq) { i++; q[d] = 3; mark(); continue }
        if (c == "$" && nc == dq) continue
        if (c == sq) { q[d] = 1; mark(); continue }
        if (c == dq) { q[d] = 2; mark(); continue }
        if (c == "$" && nc == "{" && !funsub) {
          i++
          pe[d]++
          add(c, 0)
          add(nc, 0)
          continue
        }
        if (pe[d] > 0) {
          # Blanks, # and operators stay in the word until the closing brace.
          if ((c == "<" || c == ">") && nc == "(") { i++; mark(); open_ctx(")"); continue }
          if (c == "}") pe[d]--
          add(c, 0)
          continue
        }
        if (c == " " || c == "\t") { end_word(); continue }
        if (c == "#" && !has[d]) {
          while (i <= n && substr(cmd, i, 1) != nl && !(closer[d] == "`" && substr(cmd, i, 1) == "`")) i++
          continue
        }
        if (c == nl) { end_command(); skip_heredocs(); continue }
        if (c == "<" && nc == "<" && substr(cmd, i + 1, 1) != "<") { i++; end_word(); read_delimiter(); continue }
        if (c == "<" || c == ">" || (c == "&" && nc == ">")) {
          # A redirect and its target are not command words.
          if (has[d] && word[d] ~ /^[0-9]+$/) reset_word()
          else end_word()
          while (i <= n && index("<>&|", substr(cmd, i, 1)) > 0) i++
          if (substr(cmd, i, 1) == "(") { i++; mark(); open_ctx(")") }
          else skip[d] = 1
          continue
        }
        if (c == "(") { end_word(); open_ctx("("); continue }
        if (c == ")") {
          end_word()
          # Inside an open case statement this ends a pattern.
          if (incase[d] <= 0 && (closer[d] == "(" || closer[d] == ")")) close_ctx()
          else end_command()
          continue
        }
        if (c == ";" || c == "&" || c == "|") { end_command(); continue }
        add(c, 0)
      }
      unfinished = (d > 1 || q[d] != 0 || pe[d] > 0)
      while (d > 1) close_ctx()
      end_command()
      print (found ? "found" : ((unfinished || torn) ? "open" : "none"))
    }
  ') || return 8
  case "$_bwt_gl" in
    found) return 0 ;;
    none) return 1 ;;
    *) return 8 ;;
  esac
}
