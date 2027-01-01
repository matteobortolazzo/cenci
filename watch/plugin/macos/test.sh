#!/usr/bin/env bash
#
# Dependency-free smoke test for the SwiftBar plugin. Points CENCI_BIN at a
# stub that prints canned `cenci widget-json` JSON and asserts the SwiftBar output.
# macOS runs /usr/bin/osascript. Elsewhere Node can exercise the embedded JS.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)" || exit 1
PLUGIN="$DIR/cenci.5s.sh"

TMP="$(mktemp -d)" || exit 1
[ -n "$TMP" ] && [ -d "$TMP" ] || exit 1
trap 'rm -rf "$TMP"' EXIT
export HOME="$TMP/home" TZ=UTC
export CENCI_SOCKET_DIR="$TMP/socket" XDG_STATE_HOME="$HOME/state" XDG_CONFIG_HOME="$HOME/config"
mkdir -p "$HOME/.local/bin" "$TMP/bin" || exit 1
mkdir -m 700 "$CENCI_SOCKET_DIR" || exit 1

if [ ! -x /usr/bin/osascript ]; then
  if ! command -v node >/dev/null 2>&1; then
    echo "SKIP - neither osascript nor Node found"
    exit 0
  fi
  echo "Using Node for the embedded JavaScript (native JXA requires macOS)"
  # Substitute only the interpreter in a private copy. Keep the real shell
  # wrapper, stdin and JavaScript. Never search PATH for osascript at runtime.
  export TEST_JXA="$TMP/jxa.js"
  cat > "$TEST_JXA" <<'NODE'
const vm = require('node:vm')
const input = require('node:fs').readFileSync(0, 'utf8')
const flag = process.argv.indexOf('-e')
if (flag < 0) throw new Error('Expected an inline JXA program')
const source = process.argv[flag + 1]
const $ = {
  NSProcessInfo: {processInfo: {environment: {objectForKey: key => process.env[key]}}},
  NSFileHandle: {fileHandleWithStandardInput: {readDataToEndOfFile: input}},
  NSString: {alloc: {initWithDataEncoding: text => text}}
}
const ObjC = {import() {}, unwrap: value => value}
console.log(vm.runInNewContext(source + '\nrun()', {$, ObjC}))
NODE
  sed 's@/usr/bin/osascript@node "$TEST_JXA"@g' "$PLUGIN" > "$TMP/cenci.5s.sh" || exit 1
  PLUGIN="$TMP/cenci.5s.sh"
  chmod +x "$PLUGIN" || exit 1
fi

pass=0
fail=0

check() {
  local name="$1" haystack="$2" needle="$3"
  if printf '%s' "$haystack" | grep -qF -- "$needle"; then
    echo "ok   - $name"
    pass=$((pass + 1))
  else
    echo "FAIL - $name"
    echo "         wanted substring: $needle"
    echo "         in output:"
    printf '%s\n' "$haystack" | sed 's/^/           /'
    fail=$((fail + 1))
  fi
}

check_empty() {
  local name="$1" haystack="$2"
  if [ -z "$haystack" ]; then
    echo "ok   - $name"
    pass=$((pass + 1))
  else
    echo "FAIL - $name (expected empty output)"
    printf '%s\n' "$haystack" | sed 's/^/           /'
    fail=$((fail + 1))
  fi
}

check_not_empty() {
  local name="$1" haystack="$2"
  if [ -n "$haystack" ]; then
    echo "ok   - $name"
    pass=$((pass + 1))
  else
    echo "FAIL - $name (expected non-empty output)"
    fail=$((fail + 1))
  fi
}

# check_not <name> <haystack> <needle-that-must-be-absent>
check_not() {
  local name="$1" haystack="$2" needle="$3"
  if printf '%s' "$haystack" | grep -qF -- "$needle"; then
    echo "FAIL - $name (expected substring absent: $needle)"
    printf '%s\n' "$haystack" | sed 's/^/           /'
    fail=$((fail + 1))
  else
    echo "ok   - $name"
    pass=$((pass + 1))
  fi
}

# check_order <name> <haystack> <first-substring> <second-substring>
# Asserts <first-substring> appears on an earlier line than <second-substring>.
check_order() {
  local name="$1" haystack="$2" first="$3" second="$4"
  local n1 n2
  n1="$(printf '%s\n' "$haystack" | grep -nF -- "$first" | head -1 | cut -d: -f1)"
  n2="$(printf '%s\n' "$haystack" | grep -nF -- "$second" | head -1 | cut -d: -f1)"
  if [ -n "$n1" ] && [ -n "$n2" ] && [ "$n1" -lt "$n2" ]; then
    echo "ok   - $name"
    pass=$((pass + 1))
  else
    echo "FAIL - $name (expected '$first' before '$second')"
    printf '%s\n' "$haystack" | sed 's/^/           /'
    fail=$((fail + 1))
  fi
}

# check_count <name> <haystack> <needle> <expected-count>
# Asserts <needle> appears on exactly <expected-count> lines of output.
# Catches JS/Go dispatch-row formatting drift that renders a duplicate row.
check_count() {
  local name="$1" haystack="$2" needle="$3" want="$4" got
  got="$(printf '%s\n' "$haystack" | grep -cF -- "$needle")"
  if [ "$got" -eq "$want" ]; then
    echo "ok   - $name"
    pass=$((pass + 1))
  else
    echo "FAIL - $name (wanted $want occurrence(s) of: $needle; got $got)"
    printf '%s\n' "$haystack" | sed 's/^/           /'
    fail=$((fail + 1))
  fi
}

# run_plugin <fixture-file-or-empty> <exit-code> [action...]
# Builds a stub that prints the fixture (if any) and exits with the given code,
# then runs the plugin with CENCI_BIN pointed at it.
run_plugin() {
  local fixture="$1" code="$2"
  cat > "$TMP/stub" <<'STUB'
#!/usr/bin/env bash
[ "$#" -eq 1 ] && [ "$1" = widget-json ] || exit 2
[ -f "$TEST_FIXTURE" ] && cat "$TEST_FIXTURE"
exit "$TEST_CODE"
STUB
  chmod +x "$TMP/stub"
  shift 2
  TEST_FIXTURE="$fixture" TEST_CODE="$code" CENCI_BIN="$TMP/stub" "$PLUGIN" "$@"
}

# --- Case 0: runs under macOS system bash (SwiftBar's real interpreter) ----
#
# SwiftBar runs plugins with a minimal PATH, so `#!/usr/bin/env bash` resolves to
# /bin/bash — bash 3.2.57 on macOS, never a Homebrew bash 5. Every other case
# below invokes the plugin through the dev shell's PATH, so none of them exercise
# that interpreter. bash 3.2 applies shell quote rules while scanning a `$( ... )`
# body without exempting a quoted heredoc inside it: with the JXA heredoc inline
# in a command substitution, one apostrophe in its source (a possessive in a
# comment) opened a single-quoted string that swallowed the rest of the file, and
# the plugin died at parse time with "unexpected EOF while looking for matching"
# on the last line — SwiftBar showed an error and no menu item ever rendered.
# Assert the real interpreter both parses AND runs the plugin end to end.
if [ -x /bin/bash ]; then
  if /bin/bash -n "$PLUGIN" 2>"$TMP/system-bash.err"; then
    echo "ok   - plugin parses under system bash (/bin/bash)"
    pass=$((pass + 1))
  else
    echo "FAIL - plugin parses under system bash (/bin/bash)"
    sed 's/^/           /' "$TMP/system-bash.err"
    fail=$((fail + 1))
  fi

  cat > "$TMP/system-bash.json" <<'JSON'
{"text":"▶ 1","tooltip":"work:1 - build (running)","class":"running","alt":"active"}
JSON
  cat > "$TMP/system-bash-stub" <<STUB
#!/usr/bin/env bash
cat "$TMP/system-bash.json"
STUB
  chmod +x "$TMP/system-bash-stub"
  out="$(CENCI_BIN="$TMP/system-bash-stub" /bin/bash "$PLUGIN" 2>/dev/null)"
  check "plugin renders rows when run by system bash (/bin/bash)" \
    "$out" "work:1 - build | sfimage=play.fill sfcolor=blue"
else
  echo "skip - /bin/bash not present (system-bash compatibility case)"
fi

# --- Case 1: need-input present -------------------------------------------
cat > "$TMP/need-input.json" <<'JSON'
{"text":"▶ 1  ! 1","tooltip":"work:1 - build (running)\nwork:2 - deploy (need-input)","class":"need-input","alt":"active"}
JSON
out="$(run_plugin "$TMP/need-input.json" 0)"
check "menu bar uses the count without a second symbol" "$out" "▶ 1  ! 1 | color=white"
check "need-input row is red/alert"      "$out" "work:2 - deploy | sfimage=exclamationmark.triangle.fill sfcolor=red"
check "running row is blue/play"         "$out" "work:1 - build | sfimage=play.fill sfcolor=blue"

# --- Case 2a: daemon down / no output -> hidden ---------------------------
out="$(run_plugin "" 1)"
check_empty "hidden when status exits non-zero with no output" "$out"

# --- Case 2b: class=none -> hidden ----------------------------------------
cat > "$TMP/none.json" <<'JSON'
{"text":"","tooltip":"no agent sessions","class":"none","alt":"none"}
JSON
out="$(run_plugin "$TMP/none.json" 0)"
check_empty "hidden when class is none" "$out"

# --- Case 3: running + done mix (incl. paneless row) ----------------------
cat > "$TMP/mix.json" <<'JSON'
{"text":"▶ 1  ✓ 1","tooltip":"work:1 - build (running)\nsolo (done)","class":"running","alt":"active"}
JSON
out="$(run_plugin "$TMP/mix.json" 0)"
check "menu bar text stays white while running" "$out" "▶ 1  ✓ 1 | color=white"
check "running row is blue/play"                        "$out" "work:1 - build | sfimage=play.fill sfcolor=blue"
check "done paneless row is green/check"                "$out" "solo · Turn complete | sfimage=checkmark.circle.fill sfcolor=green"
cat > "$TMP/owned.json" <<'JSON'
{"text":"✓ 1","tooltip":"Herdr t3 - task (codex) · owned implement, turn complete (done)","class":"done","alt":"active"}
JSON
out="$(run_plugin "$TMP/owned.json" 0)"
check "owned turn is labeled once" "$out" "owned implement, turn complete | sfimage=checkmark.circle.fill"
cat > "$TMP/owned-unknown.json" <<'JSON'
{"alt":"active","class":"stopped","text":"Herdr 0 · Local ⏸ 1","local_tooltip":"Herdr t3 - task (codex) · owned implement, interrupted (unknown)","herdr":{"stale":false,"total":0,"attention":0,"machines":[]}}
JSON
out="$(run_plugin "$TMP/owned-unknown.json" 0)"
check "interrupted local run keeps its unknown status" "$out" "owned implement, interrupted (unknown) |"
cat > "$TMP/owned-fleet.json" <<'JSON'
{"alt":"active","class":"running","text":"▶ 1  ✓ 1","owned_runs":[
  {"owned":"herdr","terminal":"t3","status":"done","owned_status":"turn complete"}
],"herdr":{"stale":false,"total":2,"attention":0,"machines":[
  {"name":"local","local":true,"state":"connected","stale":false,"total":1,"attention":0,"agents":[
    {"terminal":"t3","status":"working","stale":false},
    {"terminal":"t3","status":"working","helper":true,"stale":false}
  ]},
  {"name":"box","local":false,"state":"connected","stale":false,"total":1,"attention":0,"agents":[
    {"terminal":"box/t3","status":"working","stale":false}
  ]}
]}}
JSON
out="$(run_plugin "$TMP/owned-fleet.json" 0)"
check "owned status explains turn even if Core differs" "$out" "--Owned turn complete · Core Working · t3"
check_count "owned status applies only to the local root" "$out" "--Owned" 1
sed 's/"status":"done","owned_status":"turn complete"/"status":"unknown","owned_status":"interrupted"/' "$TMP/owned-fleet.json" > "$TMP/interrupted.json"
out="$(run_plugin "$TMP/interrupted.json" 0)"
check "paired interrupted run keeps its unknown status" "$out" "--Owned interrupted (unknown) · Core Working · t3"
sed '/"owned":"herdr"/i\
  {"owned":"herdr","terminal":"t3","status":"unknown","owned_status":"unknown"},
' "$TMP/owned-fleet.json" > "$TMP/ambiguous-owned.json"
out="$(run_plugin "$TMP/ambiguous-owned.json" 0)"
check "ambiguous owned address keeps the original row" "$out" "--Working · t3"
check_not "no guessed ownership" "$out" "--Owned"

# --- Case 4: budget headroom present, multiple agents, mixed thresholds ---
#
# claude=73% (>25% -> normal/green), codex=15% (10-25% inclusive -> warning/
# orange), gpt=5% (<10% -> critical/red). Keys are intentionally out of
# alphabetical order in the fixture to assert the plugin sorts by agent name
# rather than relying on JS object key iteration order.
cat > "$TMP/headroom-mixed.json" <<'JSON'
{"text":"▶ 1  claude 73%  codex 15%  gpt 5%","tooltip":"work:1 - build (running)\nclaude 73%  codex 15%  gpt 5%","class":"running","alt":"active","headroom":{"gpt":0.05,"claude":0.73,"codex":0.15}}
JSON
out="$(run_plugin "$TMP/headroom-mixed.json" 0)"
check "normal-band headroom row (>25%) is green"   "$out" "claude 73% | sfcolor=green"
check "warning-band headroom row (10-25%) is orange" "$out" "codex 15% | sfcolor=orange"
check "critical-band headroom row (<10%) is red"    "$out" "gpt 5% | sfcolor=red"
check_order "headroom rows sorted by agent name (claude before codex)" "$out" "claude 73% | sfcolor=green" "codex 15% | sfcolor=orange"
check_order "headroom rows sorted by agent name (codex before gpt)"    "$out" "codex 15% | sfcolor=orange" "gpt 5% | sfcolor=red"
check "session status row still colored by its own status, unaffected by headroom" \
  "$out" "work:1 - build | sfimage=play.fill sfcolor=blue"
# The title intentionally includes these counts. Check the dropdown only.
check_not "headroom summary tooltip line not rendered as a garbled session row" \
  "$(printf '%s\n' "$out" | sed '1d')" "claude 73%  codex 15%  gpt 5% |"

# --- Case 5: budget headroom absent -> no headroom rows, parity with waybar --
#
# No "headroom" key in the JSON at all (loop disabled/unconfigured, per #169).
# The dropdown must render exactly as it does for a status payload with no
# budget data: no headroom rows, and no bare percentage text anywhere in the
# output (percentages only ever appear via headroom rendering).
cat > "$TMP/no-headroom.json" <<'JSON'
{"text":"▶ 1","tooltip":"work:1 - build (running)","class":"running","alt":"active"}
JSON
out="$(run_plugin "$TMP/no-headroom.json" 0)"
check "session row still renders normally when headroom is absent" "$out" "work:1 - build | sfimage=play.fill sfcolor=blue"
check_not "no headroom percentage text when field is absent" "$out" "%"

# --- Case 6: non-matching, non-headroom tooltip line -> 'none' fallback ---
#
# A tooltip line with no trailing "(status)" suffix that is also NOT the
# compact headroom summary line (no "headroom" field here) must still render
# — with the 'none' status fallback (no sfimage/sfcolor params) — rather than
# being silently dropped. Pins the narrowed skip condition against future
# regressions of the old "drop any non-matching line" behavior.
cat > "$TMP/garbled-line.json" <<'JSON'
{"text":"▶ 1","tooltip":"work:1 - build (running)\ngarbled line with no status suffix","class":"running","alt":"active"}
JSON
out="$(run_plugin "$TMP/garbled-line.json" 0)"
check "non-matching, non-headroom line still renders via 'none' fallback (not silently dropped)" \
  "$out" "garbled line with no status suffix |"
check "session row still renders normally alongside the garbled line" \
  "$out" "work:1 - build | sfimage=play.fill sfcolor=blue"

# --- Case 7: dispatch enabled, no runs yet, zero sessions ------------------
#
# Zero sessions but the fleet dispatch loop is enabled: class stays "none"
# (session-status semantics unchanged) but alt is "dispatch-only", so the item
# must NOT hide (this is the one case in this file where "class":"none" must
# NOT produce empty output — it's the narrow exception to Case 2b above,
# distinguished by "alt":"dispatch-only" rather than "alt":"none"). Also
# asserts the dedicated dispatch dropdown row renders (no last-run summary
# yet, since last_run_at is absent).
cat > "$TMP/dispatch-only.json" <<'JSON'
{"text":"⟳","tooltip":"dispatch: on (5m)","class":"none","alt":"dispatch-only","dispatch":{"enabled":true,"daemon_running":true,"interval":"5m","pass_running":false,"last_dispatched":0,"last_skipped":0}}
JSON
out="$(run_plugin "$TMP/dispatch-only.json" 0)"
check_not_empty "not hidden when alt is dispatch-only (class stays none)" "$out"
check "dispatch-only menu bar line shows the glyph" "$out" "⟳ |"
check "dispatch-only dropdown row shown, no runs yet" "$out" "dispatch: on (5m)"

# --- Case 8: dispatch enabled, success counts ------------------------------
#
# Note: the exact HH:MM in the dedicated dropdown row depends on the local
# timezone the JXA interpreter runs under (mirrors formatLastRunTime's
# t.Local() in status.go), so this only asserts the timezone-independent
# parts of the summary, not a specific clock time.
cat > "$TMP/dispatch-success.json" <<'JSON'
{"text":"▶ 1  ⟳","tooltip":"work:1 - build (running)\ndispatch: on (5m) — last run 12:04, 2 dispatched / 3 skipped","class":"running","alt":"active","dispatch":{"enabled":true,"daemon_running":true,"interval":"5m","pass_running":false,"last_run_at":"2026-07-13T12:04:00Z","last_dispatched":2,"last_skipped":3}}
JSON
out="$(run_plugin "$TMP/dispatch-success.json" 0)"
check_count "dispatch success summary row rendered exactly once (no JS/Go drift duplicate)" "$out" "dispatch: on (5m) — last run" 1
check "dispatch success dropdown row shows the counts" "$out" "2 dispatched / 3 skipped"
check "session row still renders normally alongside the dispatch row" \
  "$out" "work:1 - build | sfimage=play.fill sfcolor=blue"

# --- Case 9: dispatch enabled, last run failed -----------------------------
cat > "$TMP/dispatch-error.json" <<'JSON'
{"text":"▶ 1  ⟳","tooltip":"work:1 - build (running)\ndispatch: on (5m) — last run failed: boom","class":"running","alt":"active","dispatch":{"enabled":true,"daemon_running":true,"interval":"5m","pass_running":false,"last_dispatched":0,"last_skipped":0,"last_error":"boom"}}
JSON
out="$(run_plugin "$TMP/dispatch-error.json" 0)"
check_count "dispatch error summary row rendered exactly once (no JS/Go drift duplicate)" "$out" "dispatch: on (5m) — last run failed: boom" 1

# --- Case 10: dispatch success with malformed last_run_at ------------------
#
# A malformed/unparseable last_run_at must not silently degrade to "NaN:NaN"
# (new Date() never throws). The JXA mirror must fall back to rendering the
# raw string, mirroring formatLastRunTime's raw-string fallback in status.go.
cat > "$TMP/dispatch-malformed-timestamp.json" <<'JSON'
{"text":"▶ 1  ⟳","tooltip":"work:1 - build (running)\ndispatch: on (5m) — last run not-a-timestamp, 2 dispatched / 3 skipped","class":"running","alt":"active","dispatch":{"enabled":true,"daemon_running":true,"interval":"5m","pass_running":false,"last_run_at":"not-a-timestamp","last_dispatched":2,"last_skipped":3}}
JSON
out="$(run_plugin "$TMP/dispatch-malformed-timestamp.json" 0)"
check "malformed last_run_at falls back to the raw string" "$out" "last run not-a-timestamp,"
check_not "malformed last_run_at never renders NaN:NaN" "$out" "NaN:NaN"

# --- Case 11: dispatch enabled with empty Interval --------------------------
#
# Enabled=true with an empty Interval is a reachable config state (LoopEnabled
# can be explicitly true while DaemonInterval is unset/0). The dedicated
# dropdown row must omit the parenthetical ("dispatch: on") instead of
# rendering the cosmetically broken "dispatch: on ()".
cat > "$TMP/dispatch-empty-interval.json" <<'JSON'
{"text":"⟳","tooltip":"dispatch: on","class":"none","alt":"dispatch-only","dispatch":{"enabled":true,"daemon_running":true,"interval":"","pass_running":false,"last_dispatched":0,"last_skipped":0}}
JSON
out="$(run_plugin "$TMP/dispatch-empty-interval.json" 0)"
check "empty interval renders without empty parens" "$out" "dispatch: on"
check_not "empty interval never renders empty parens" "$out" "dispatch: on ()"

# --- Case 12: Herdr machine groups and local Watch data -------------------
# The first two records share t3 across machines. A blocked helper gives
# its terminal one attention count without increasing the agent total.
cat > "$TMP/fleet.json" <<'JSON'
{
  "alt":"active","class":"failed","text":"✗ 1  ! 1  ✓ 1  ○ 1 · Local ▶ 1  claude 73%","tooltip":"combined tooltip",
  "local_text":"▶ 1","local_tooltip":"work:1 - local-task (running)\nclaude 73%",
  "headroom":{"claude":0.73},
  "herdr":{"refreshed_at":"2026-12-14T08:11:12Z","stale":false,"total":4,"attention":2,"machines":[
    {"name":"local","local":true,"state":"connected","stale":false,"total":1,"attention":0,"agents":[
      {"id":"11111111111111111111111111111111","terminal":"t3","agent":"claude","status":"done","name":"42-refine","helper":false,"stale":false}
    ]},
    {"name":"box","local":false,"state":"connected","stale":false,"total":3,"attention":2,"agents":[
      {"id":"22222222222222222222222222222222","terminal":"box/t3","agent":"codex","status":"working","name":"開発","helper":false,"stale":false},
      {"id":"33333333333333333333333333333333","terminal":"box/t4","agent":"codex","status":"idle","helper":false,"stale":false},
      {"id":"44444444444444444444444444444444","terminal":"box/t5","agent":"claude","status":"failed","helper":false,"stale":false},
      {"id":"55555555555555555555555555555555","terminal":"box/t3","agent":"codex","status":"blocked","helper":true,"stale":false}
    ]}
  ]}
}
JSON
out="$(run_plugin "$TMP/fleet.json" 0)"
check "shared counts, order, local activity and headroom" "$out" "✗ 1  ! 1  ✓ 1  ○ 1 · Local ▶ 1  claude 73% | color=white"
check "Herdr last refresh" "$out" "Updated 2026-12-14 08:11:12 UTC"
check_order "machines needing attention come first" "$out" "box · 2/3 need attention" "This Mac · 0/1 need attention"
check_order "failed before working" "$out" "--Failed · box/t5" "--Working · box/t3 · codex · 開発"
check_order "blocked helpers before idle" "$out" "--Blocked · box/t3 · codex (helper)" "--Idle · box/t4"
check_order "local header before its row" "$out" "This Mac" "--Turn complete · t3 · claude · 42-refine"
check_order "local Watch details separate" "$out" "Local Watch" "work:1 - local-task | sfimage=play.fill sfcolor=blue"
check_count "local budget once" "$out" "claude 73% | sfcolor=green" 1
check_not "no repeated aggregate text or tooltip" "$out" "combined"
check_not "locator only without Desktop executable" "$out" "bash="

# --- Case 13: normal refresh is read only, focus rereads the snapshot ------
cat > "$HOME/.local/bin/herdr-app" <<'STUB'
#!/bin/sh
printf '%s <%s> <%s> <%s> <%s>\n' "$#" "$1" "$2" "$3" "$4" >> "$HOME/focus.log"
STUB
chmod +x "$HOME/.local/bin/herdr-app" || exit 1
out="$(run_plugin "$TMP/fleet.json" 0)"
check "menu targets the plugin with only an opaque id" "$out" \
  "bash=\"$PLUGIN\" param1=focus param2=22222222222222222222222222222222 terminal=false"
check_not "refresh never invokes Herdr" "$(cat "$HOME/focus.log" 2>/dev/null)" "agent.focus"
run_plugin "$TMP/fleet.json" 0 focus 22222222222222222222222222222222 >/dev/null
run_plugin "$TMP/fleet.json" 0 focus 11111111111111111111111111111111 >/dev/null
check "remote click passes a single qualified address" "$(cat "$HOME/focus.log")" "4 <do> <agent.focus> <--terminal> <box/t3>"
check "local click uses bare address" "$(cat "$HOME/focus.log")" "4 <do> <agent.focus> <--terminal> <t3>"
sed 's/22222222222222222222222222222222/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/' "$TMP/fleet.json" > "$TMP/reused.json"
sed 's/33333333333333333333333333333333/22222222222222222222222222222222/' "$TMP/fleet.json" > "$TMP/ambiguous.json"
sed '/22222222222222222222222222222222/s/"stale":false/"stale":true/' "$TMP/fleet.json" > "$TMP/stale-agent.json"
sed 's/box/t7/g' "$TMP/fleet.json" > "$TMP/bad-alias.json"
sed 's/box\/t3/box\/t6kf3jk6/g' "$TMP/fleet.json" > "$TMP/overflow.json"
sed 's/box\/t3/box\/t3\/t4/g' "$TMP/fleet.json" > "$TMP/extra-component.json"
sed 's/box\/t3/t3/g' "$TMP/fleet.json" > "$TMP/unqualified.json"
sed 's/box\/t3/lab\/t3/g' "$TMP/fleet.json" > "$TMP/different-machine.json"
sed 's/box/--option/g' "$TMP/fleet.json" > "$TMP/option-alias.json"
for fixture in reused ambiguous stale-agent bad-alias overflow extra-component unqualified different-machine option-alias; do
  run_plugin "$TMP/$fixture.json" 0 focus 22222222222222222222222222222222 >/dev/null
  out="$(run_plugin "$TMP/$fixture.json" 0)"
  check_not "no focus action after $fixture" "$out" "param2=22222222222222222222222222222222"
done
run_plugin "$TMP/fleet.json" 0 focus ffffffffffffffffffffffffffffffff >/dev/null
run_plugin "$TMP/fleet.json" 0 focus 22222222222222222222222222222222 extra >/dev/null
run_plugin "$TMP/fleet.json" 0 focus >/dev/null
run_plugin "$TMP/fleet.json" 0 focus '--terminal=t3' >/dev/null
run_plugin "$TMP/none.json" 0 focus 22222222222222222222222222222222 >/dev/null
check_count "reused addresses, bad ids, older snapshots cannot redirect a click" "$(cat "$HOME/focus.log")" "agent.focus" 2

# --- Case 14: remote only, partial and whole outages, then recovery --------
cat > "$TMP/remote.json" <<'JSON'
{"alt":"active","local_text":"","local_tooltip":"","herdr":{"total":1,"attention":0,"stale":false,"truncated":true,"refreshed_at":"invalid","machines":[
  {"name":"box","state":"unreachable","local":false,"total":0,"attention":0,"stale":true,"agents":[
    {"terminal":"box/t3","id":"22222222222222222222222222222222","agent":"codex","status":"unknown","stale":true},
    {"terminal":"box/t3","id":"55555555555555555555555555555555","agent":"codex","status":"unknown","helper":true,"stale":true}
  ]},
  {"name":"cloud","state":"needs_login","local":false,"total":0,"attention":0,"stale":true,"agents":[]},
  {"name":"lab","state":"connecting","local":false,"total":0,"attention":0,"stale":true,"agents":[]},
  {"name":"desk","state":"unknown","local":false,"total":0,"attention":0,"stale":true,"agents":[]},
  {"name":"server","state":"needs_update","local":false,"total":0,"attention":0,"stale":true,"agents":[]},
  {"name":"east","state":"connected","local":false,"total":1,"attention":0,"stale":false,"agents":[{"terminal":"east/t5","agent":"codex","status":"unknown","stale":false}]}
]}}
JSON
out="$(run_plugin "$TMP/remote.json" 0)"
check "no exact counts invented for a partial legacy payload" "$out" "Herdr partial |"
check "remote offline" "$out" "box · Offline"
check_not "a stale machine's zero live count cannot describe retained records" "$out" "last seen"
check "machine login" "$out" "cloud · Login required"
check "machine reconnect" "$out" "lab · Connecting"
check "unknown machine state without rows" "$out" "desk · Unknown"
check "machine update" "$out" "server · Update required"
check "partial results explicit" "$out" "Partial list"
check_count "offline retains both stale root and helper" "$out" "--Unknown (stale) · box/t3" 2
check_not "no misleading completion" "$out" "Done"
check "unknown status on connected machine" "$out" "--Unknown · east/t5"
check_not "no local Watch placeholder for remote-only" "$out" "Local Watch"
check_not "malformed refresh never produces NaN" "$out" "NaN"
run_plugin "$TMP/remote.json" 0 focus 22222222222222222222222222222222 >/dev/null
sed 's/"stale":false,"total":[0-9],"attention":[0-9]/"stale":true,"total":0,"attention":0/g' "$TMP/fleet.json" > "$TMP/offline.json"
out="$(run_plugin "$TMP/offline.json" 0)"
check "Core outage overrides a cached connected state" "$out" "Herdr · Core offline"
check "no misleading zero denominator during Core outage" "$out" "Herdr offline · Local ▶ 1"
check "cached done status is stale when Core goes offline" "$out" "--Unknown (stale) · t3"
check_not "no focus while Core is offline" "$out" "bash="
run_plugin "$TMP/offline.json" 0 focus 22222222222222222222222222222222 >/dev/null
check_count "outages block stale clicks" "$(cat "$HOME/focus.log")" "agent.focus" 2
out="$(run_plugin "$TMP/fleet.json" 0)"
check_count "refresh recovers without duplicates" "$out" "--Working · box/t3" 1
cat > "$TMP/empty-fleet.json" <<'JSON'
{"alt":"active","local_text":"","local_tooltip":"","herdr":{"total":0,"attention":0,"stale":false,"refreshed_at":"2026-12-14T08:11:12Z","machines":[]}}
JSON
out="$(run_plugin "$TMP/empty-fleet.json" 0)"
check "empty view is distinct from an outage" "$out" "No Herdr agents"
check_not "connected empty view is not marked stale" "$out" "offline"
cat > "$TMP/broken-fleet.json" <<'JSON'
{"alt":"active","text":"mixed","tooltip":"private/path","local_text":"▶ 1","local_tooltip":"task (running)","herdr":{"machines":null}}
JSON
out="$(run_plugin "$TMP/broken-fleet.json" 0)"
check "malformed fleet is visible, keeping local data" "$out" "Herdr offline · Local ▶ 1"
check_not "no raw fallback on malformed fleet" "$out" "private/path"

# --- Case 15: untrusted display data and large snapshots ------------------
cat > "$TMP/hostile.json" <<'JSON'
{"alt":"active","text":"--A | bash=bad\nX","tooltip":"/private/path","local_text":"A | bash=bad\nX","local_tooltip":"local | href=bad (running)",
 "herdr":{"total":1,"attention":0,"stale":false,"refreshed_at":"not a date | shell=bad","machines":[
   {"name":"bad|\n---\r\u001b\u009b\u2028\u2029\u202e","local":false,"state":"connected","stale":false,"total":1,"attention":0,"agents":[
     {"id":"22222222222222222222222222222222","terminal":"box/t3","agent":"codex | bash=bad","name":"/private/path","status":"done\n---\n|shell=bad","stale":false},
     {"id":"33333333333333333333333333333333","terminal":"--help","agent":"codex","name":"token=abc","status":"idle","stale":false},
     {"id":"|shell=bad","terminal":"box/t3\n|href=bad","agent":"claude","name":"secret\n---\n| href=bad","status":"working","msg":"secret transcript","argv":["badcmd"],"stale":false}
   ]}
 ]}}
JSON
out="$(run_plugin "$TMP/hostile.json" 0)"
check "safe text in shared headline" "$out" "—A ¦ bash=bad X |"
check "hostile status degrades visibly" "$out" "--Unknown"
check_not "invalid address or identity has no action" "$out" "bash=\"$PLUGIN\""
check_empty "no injected SwiftBar actions, control characters, secrets or output" \
  "$(printf '%s\n' "$out" | LC_ALL=C grep -E '[[:cntrl:]]|[|].*(shell|bash|href)=|private/path|token=abc|secret|badcmd|--help')"
check_count "no injected sections or lines" "$out" "---" 3
run_plugin "$TMP/hostile.json" 0 focus 22222222222222222222222222222222 >/dev/null
run_plugin "$TMP/hostile.json" 0 focus 33333333333333333333333333333333 >/dev/null
check_count "address mismatch and option injection are inert" "$(cat "$HOME/focus.log")" "agent.focus" 2
sed 's/box\/t3/box\/t6kf3jk5/g' "$TMP/fleet.json" > "$TMP/max-id.json"
run_plugin "$TMP/max-id.json" 0 focus 22222222222222222222222222222222 >/dev/null
check "highest valid Core terminal ID is focusable" "$(cat "$HOME/focus.log")" "4 <do> <agent.focus> <--terminal> <box/t6kf3jk5>"
cp "$PLUGIN" "$TMP/a b.5s.sh" || exit 1
cp "$PLUGIN" "$TMP/unsafe|path.5s.sh" || exit 1
out="$(TEST_FIXTURE="$TMP/fleet.json" TEST_CODE=0 CENCI_BIN="$TMP/stub" "$TMP/a b.5s.sh")"
check "plugin paths with spaces stay quoted" "$out" "bash=\"$TMP/a b.5s.sh\""
out="$(TEST_FIXTURE="$TMP/fleet.json" TEST_CODE=0 CENCI_BIN="$TMP/stub" "$TMP/unsafe|path.5s.sh")"
check_not "unsafe plugin path never becomes an action" "$out" "bash="
check "safe locator remains on unsafe path" "$out" "--Working · box/t3"
awk 'BEGIN {
  printf "{\"alt\":\"active\",\"herdr\":{\"stale\":false,\"refreshed_at\":\"2026-12-14T08:11:12Z\",\"total\":100,\"attention\":0,\"machines\":["
  for (i=1; i<=100; i++) {
    if (i>1) printf ","
    printf "{\"name\":\"vm%d\",\"local\":false,\"state\":\"connected\",\"stale\":false,\"total\":1,\"attention\":0,\"agents\":[{\"terminal\":\"vm%d/t3\",\"agent\":\"codex\",\"name\":\"%01500d\",\"status\":\"idle\",\"stale\":false}]}", i,i,0
  }
  print "]}}"
}' > "$TMP/large.json"
out="$(run_plugin "$TMP/large.json" 0)"
check_count "many machines in one snapshot above the environment size limit" "$out" "--Idle · vm" 100
check_not "extreme labels are bounded" "$out" "00000000000000000000000000000000000000000000000000000000000000000000000000000000000"

# --- Case 16: local hook enrichment without duplicate terminal counts -----
cat > "$TMP/enriched.json" <<'JSON'
{"alt":"active","class":"escalated","text":"RUN 1  ASK 2 · Local ? 1","local_text":"? 1","local_tooltip":"Alert · Ticket #42 (escalated)","herdr":{"total":3,"attention":1,"stale":false,"refreshed_at":"2026-12-14T08:11:12Z","machines":[
  {"name":"local","local":true,"state":"connected","stale":false,"total":3,"attention":1,"agents":[
    {"terminal":"t3","agent":"claude","status":"unknown","local_status":"need-input","stale":false},
    {"terminal":"t4","agent":"codex","status":"idle","local_status":"running","stale":false},
    {"terminal":"t5","agent":"codex","status":"working","local_status":"need-input","stale":false},
    {"terminal":"t5","agent":"codex","status":"blocked","helper":true,"stale":false}
  ]}
]}}
JSON
out="$(run_plugin "$TMP/enriched.json" 0)"
check "custom symbols and planner count survive live input" "$out" "RUN 1  ASK 2 · Local ? 1 | color=white"
check "planner source remains visible" "$out" "Alert · Ticket #42 | sfimage=questionmark.circle.fill sfcolor=yellow"
check "local machine count includes local signal" "$out" "This Mac · 2/3 need attention"
check "stronger local signal distinguished from Core's view" "$out" "--Unknown · Local input needed · t3"
check "local running message keeps Core status" "$out" "--Idle · Locally running · t4"
cat > "$TMP/local-status.json" <<'JSON'
{"alt":"active","herdr":{"total":6,"attention":2,"stale":false,"refreshed_at":"2026-12-14T08:11:12Z","machines":[
  {"name":"local","local":true,"state":"connected","stale":false,"total":6,"attention":2,"agents":[
    {"terminal":"t1","agent":"codex","status":"idle","local_status":"done","stale":false},
    {"terminal":"t2","agent":"claude","status":"unknown","local_status":"stopped","stale":false},
    {"terminal":"t3","agent":"claude","status":"blocked","local_status":"done","stale":false},
    {"terminal":"t4","agent":"codex","status":"failed","local_status":"stopped","stale":false},
    {"terminal":"t5","agent":"codex","status":"working","local_status":"done","stale":false},
    {"terminal":"t6","agent":"codex","status":"done","local_status":"stopped","stale":false},
    {"terminal":"t6","agent":"codex","status":"unknown","local_status":"stopped","helper":true,"stale":false}
  ]}
]}}
JSON
out="$(run_plugin "$TMP/local-status.json" 0)"
check "local completion supplements idle Core" "$out" "--Idle · Local turn complete · t1 · codex | sfimage=checkmark.circle.fill sfcolor=green"
check "local stop supplements unknown Core" "$out" "--Unknown · Locally stopped · t2 · claude | sfimage=pause.circle.fill sfcolor=orange"
check "blocked status retains priority over local completion" "$out" "--Blocked · t3 · claude | sfimage=exclamationmark.triangle.fill sfcolor=red"
check "failed status retains priority over local stop" "$out" "--Failed · t4 · codex | sfimage=xmark.circle.fill sfcolor=red"
check_count "local completion never overrides working" "$out" "Local turn complete" 1
check_count "local stop never overrides done or enriches a helper" "$out" "Locally stopped" 1

# An older, partial widget response may omit the helper responsible for
# attention on a terminal whose local hook is also waiting for input.
cat > "$TMP/partial-helper.json" <<'JSON'
{"alt":"active","herdr":{"total":1,"attention":1,"truncated":true,"stale":false,"machines":[
  {"name":"local","local":true,"state":"connected","stale":false,"total":1,"attention":1,"agents":[
    {"terminal":"t3","agent":"claude","status":"working","local_status":"need-input","stale":false}
  ]}
]}}
JSON
out="$(run_plugin "$TMP/partial-helper.json" 0)"
check "visible alert in a partial legacy snapshot" "$out" "Herdr partial ! |"
check "partial machine attention stays within total" "$out" "This Mac · 1/1 need attention"
check "local alert remains visible" "$out" "--Working · Local input needed · t3"
sed 's/"working","local_status":"need-input"/"failed"/' "$TMP/partial-helper.json" > "$TMP/folded-helper.json"
out="$(run_plugin "$TMP/folded-helper.json" 0)"
check "retained root shows the omitted helper alert" "$out" "--Failed · t3 · claude"
check "retained alert and full counts agree" "$out" "Herdr partial ! |"

cat > "$TMP/paired.json" <<'JSON'
{"alt":"active","class":"escalated","text":"? 1","herdr":{"total":1,"attention":0,"stale":false,"machines":[
  {"name":"local","local":true,"state":"connected","stale":false,"total":1,"attention":0,"agents":[
    {"terminal":"t3","agent":"claude","status":"working","local_status":"escalated","stale":false}
  ]},
  {"name":"box","state":"connected","local":false,"total":0,"attention":0,"stale":true,"agents":[]}
]}}
JSON
out="$(run_plugin "$TMP/paired.json" 0)"
check "paired planner request visible" "$out" "--Working · Planner question · t3"
check "paired request counts once in local group" "$out" "This Mac · 1/1 need attention"
check "stale peer with no rows" "$out" "box · Stale"
check_not "no Local Watch header for a paired request" "$out" "Local Watch"
cat > "$TMP/legacy.json" <<'JSON'
{"alt":"active","class":"escalated","text":"ASK 1  Herdr 2 INPUT 1","local_text":"ASK 1","local_tooltip":"Alert · Ticket #42 (escalated)","herdr":{"stale":false,"total":2,"attention":1,"machines":[]}}
JSON
out="$(run_plugin "$TMP/legacy.json" 0)"
check "legacy aggregate with custom symbols preserved" "$out" "ASK 1  Herdr 2 INPUT 1 | color=white"
cat > "$TMP/custom-local.json" <<'JSON'
{"alt":"active","text":"ASK 1","class":"escalated","tooltip":"Alert · Ticket #42 (escalated)"}
JSON
out="$(run_plugin "$TMP/custom-local.json" 0)"
check "local-only custom symbol preserved" "$out" "ASK 1 | color=white"

# Replay the same Go widget outputs as the Linux widgets through the real
# shell entry point. Use only system tools on macOS and the Node shim elsewhere.
widgets="$DIR/../../internal/frontend/status/testdata/herdr-widgets.json"
for example in mixed peers local blocked offline empty alerts partial; do
  if [ -x /usr/bin/osascript ]; then
    /usr/bin/plutil -extract "$example" json -o - "$widgets" > "$TMP/shared.json" || exit 1
  else
    node -e 'console.log(JSON.stringify(require(process.argv[1])[process.argv[2]]))' \
      "$widgets" "$example" > "$TMP/shared.json" || exit 1
  fi
  out="$(run_plugin "$TMP/shared.json" 0)" || exit 1
  case "$example" in
    mixed|peers) want='▶ 4  ✓ 1'; detail='--Turn complete' ;;
    local)   want='▶ 4  ✓ 1 · Local ! 1'; detail='approval (claude) | sfimage=exclamationmark.triangle.fill' ;;
    blocked) want='▶ 3  ! 1  ✓ 1'; detail='--Blocked' ;;
    offline) want='Herdr offline'; detail='Core offline' ;;
    empty)   want='Herdr 0'; detail='No Herdr agents' ;;
    alerts)  want='✗ 1 · Local ? 1'; detail='--Failed' ;;
    partial) want='Herdr partial !'; detail='Partial list · 1 need attention' ;;
  esac
  headline="${out%%$'\n'*}"
  check "$example shared headline" "$headline" "$want | color=white emojize=false"
  check_not "$example uses the system font" "$headline" "font="
  check_not "$example needs no duplicate icon" "$headline" "sfimage="
  check "$example details" "$out" "$detail"
  if [ "$example" = peers ]; then
    check "first disconnected peer" "$out" "lab · Offline"
    check "second disconnected peer" "$out" "desk · Offline"
  fi
done

# --- Case 17: GUI PATH, install, upgrade, ownership and uninstall -----------
cp "$TMP/stub" "$HOME/.local/bin/cenci" || exit 1
# The fallback is a failing shim, never the tester's installed binary.
printf '#!/bin/sh\nexit 1\n' > "$TMP/bin/cenci"
chmod +x "$TMP/bin/cenci" || exit 1
sed -e 's@/opt/homebrew/bin/cenci@/nonexistent/cenci@' \
    -e 's@/usr/local/bin/cenci@/nonexistent/cenci@' "$PLUGIN" > "$TMP/gui.sh" || exit 1
out="$(PATH="$TMP/bin:$PATH" CENCI_BIN='' TEST_FIXTURE="$TMP/empty-fleet.json" TEST_CODE=0 /bin/bash "$TMP/gui.sh")"
check "find the installed user binary on a GUI PATH" "$out" "No Herdr agents"
# Make a pair of disposable releases. Redirect only the hard-coded app
# existence probe and supply fake Darwin commands so no real app is touched.
check_install() (
  set -e
  export PATH="$TMP/bin:$PATH" SWIFTBAR_PLUGIN_DIR="$HOME/SwiftBar Plugins"
  mkdir -p "$HOME/SwiftBar.app"
  cat > "$TMP/bin/uname" <<'STUB'
#!/bin/sh
echo Darwin
STUB
  cat > "$TMP/bin/defaults" <<'STUB'
#!/bin/sh
case "$1" in
  read) cat "$HOME/folder" ;;
  write) printf '%s\n' "$5" > "$HOME/folder" ;;
  *) exit 2 ;;
esac
STUB
  cat > "$TMP/bin/open" <<'STUB'
#!/bin/sh
printf '%s\n' "$*" >> "$HOME/opens"
STUB
  printf '#!/bin/sh\nexit 1\n' > "$TMP/bin/pgrep"
  printf '#!/bin/sh\nexit 1\n' > "$TMP/bin/killall"
  chmod +x "$TMP/bin/"*
  for cmd in uname defaults open pgrep killall; do
    [ "$(command -v "$cmd")" = "$TMP/bin/$cmd" ] || exit 1
  done
  for version in one two; do
    mkdir -p "$TMP/$version"
    for action in install uninstall; do
      sed 's@/Applications/SwiftBar.app@"$HOME/SwiftBar.app"@' "$DIR/$action.sh" > "$TMP/$version/$action.sh"
    done
    cp "$PLUGIN" "$TMP/$version/cenci.5s.sh"
    bash "$TMP/$version/install.sh"
    dest="$SWIFTBAR_PLUGIN_DIR/cenci.5s.sh"
    [ -x "$dest" ] && [ -L "$dest" ] || exit 1
    [ "$(readlink "$dest")" = "$TMP/$version/cenci.5s.sh" ]
    [ "$(cat "$HOME/folder")" = "$SWIFTBAR_PLUGIN_DIR" ]
  done
  bash "$TMP/one/uninstall.sh" && exit 1
  [ "$?" -eq 2 ]
  [ "$(readlink "$dest")" = "$TMP/two/cenci.5s.sh" ]
  bash "$TMP/two/uninstall.sh"
  [ ! -L "$dest" ]
  [ "$(cat "$HOME/folder")" = "$SWIFTBAR_PLUGIN_DIR" ]
  [ "$(grep -cF -- '-a SwiftBar' "$HOME/opens")" -eq 4 ]
)
check_install > "$TMP/install.log" 2>&1
rc=$?
if [ "$rc" -ne 0 ]; then cat "$TMP/install.log"; fi
check "install, update, preserve another release's link, uninstall" "exit=$rc" "exit=0"

echo
echo "passed: $pass  failed: $fail"
[ "$fail" -eq 0 ]
