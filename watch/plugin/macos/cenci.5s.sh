#!/usr/bin/env bash
#
# Cenci — SwiftBar menu bar plugin for macOS.
#
# <swiftbar.title>Cenci</swiftbar.title>
# <swiftbar.version>1.1</swiftbar.version>
# <swiftbar.author>Matteo Bortolazzo</swiftbar.author>
# <swiftbar.author.github>matteobortolazzo</swiftbar.author.github>
# <swiftbar.desc>Herdr agents across machines and local Watch sessions in the macOS menu bar.</swiftbar.desc>
# <swiftbar.dependencies>cenci</swiftbar.dependencies>
# <swiftbar.abouturl>https://github.com/matteobortolazzo/cenci/tree/main/watch</swiftbar.abouturl>
# <swiftbar.hideAbout>false</swiftbar.hideAbout>
# <swiftbar.hideRunInTerminal>true</swiftbar.hideRunInTerminal>
# <swiftbar.hideLastUpdated>true</swiftbar.hideLastUpdated>
# <swiftbar.hideDisablePlugin>false</swiftbar.hideDisablePlugin>
#
# The `.5s.` in the filename is SwiftBar's refresh interval. `cenci widget-json`
# is a cheap one-shot socket read, so a short interval is fine. Rename the segment
# (e.g. `.2s.`, `.10s.`) to change the polling cadence.
#
# Reading the menu never contacts remote machines. A click can ask the local
# Herdr Desktop app to show the selected terminal.

# No arrays, no `set -o pipefail`, no other bashisms below: SwiftBar may run a
# plugin under whatever /bin/sh resolves to (or without honoring the shebang),
# and a non-bash Bourne shell aborts on the first `(` of a bash array literal
# ("syntax error near unexpected token `('") before any output is produced.
# Keeping this script POSIX-portable avoids that whole failure class.
set -u

# --- 1. Resolve the cenci binary -------------------------------------
#
# SwiftBar is a GUI app and runs plugins with a minimal PATH that excludes
# /opt/homebrew/bin, /usr/local/bin, and the plugin bin/ dir. Resolve the binary
# explicitly. Override with the CENCI_BIN env var / SwiftBar variable.
resolve_bin() {
  if [ -n "${CENCI_BIN:-}" ] && [ -x "${CENCI_BIN}" ]; then
    printf '%s\n' "${CENCI_BIN}"
    return 0
  fi

  # The installer maintains ~/.local/bin/cenci across updates. GUI apps
  # often lack that directory on PATH.
  # Plugin bootstrap installs the binary at <plugin-root>/bin/cenci. An
  # installed plugin lives at ~/.claude/plugins/cache/<marketplace>/cenci-watch/<version>/,
  # and the marketplace checkout keeps the repo's watch/plugin/ layout — cover both.
  #
  # POSIX sh has no arrays, so walk the candidates in one loop. The unquoted
  # glob segments expand to their matches here; a glob that matches nothing
  # stays literal and simply fails the -x guard, so it is skipped.
  for c in \
    "$HOME"/.local/bin/cenci \
    /opt/homebrew/bin/cenci \
    /usr/local/bin/cenci \
    "$HOME"/.claude/plugins/cache/*/cenci-watch/*/bin/cenci \
    "$HOME"/.claude/plugins/marketplaces/*/watch/plugin/bin/cenci; do
    if [ -x "$c" ]; then
      printf '%s\n' "$c"
      return 0
    fi
  done

  if command -v cenci >/dev/null 2>&1; then
    command -v cenci
    return 0
  fi

  return 1
}

BIN="$(resolve_bin)" || exit 0
APP="$HOME/.local/bin/herdr-app"
PLUGIN=''
if [ -f "$APP" ] && [ -x "$APP" ]; then PLUGIN="$0"; fi
FOCUS=''
if [ "${1:-}" = focus ]; then
  [ "$#" -eq 2 ] && [ -n "$PLUGIN" ] || exit 1
  FOCUS="$2"
  [ "${#FOCUS}" -eq 32 ] || exit 1
  case "$FOCUS" in *[!0-9a-f]*) exit 1 ;; esac
fi

# --- 2. Poll the daemon ---------------------------------------------------
#
# Empty stdout / non-zero exit covers both "daemon down" and "no sessions with
# dispatch off" (alt=none, which status.go already renders as exit 1 / no
# output).
JSON="$("$BIN" widget-json 2>/dev/null)" || exit 0
[ -z "$JSON" ] && exit 0   # nothing live — hide the item

# --- 3. Format as SwiftBar output via JXA ---------------------------------
#
# JavaScript for Automation ships with every macOS (native JSON.parse, no
# jq/python/brew). Send JSON on stdin so a large fleet cannot exhaust the
# macOS argument/environment space. Only the fixed program goes in -e.
#
# The heredoc MUST stay at the top level of a function body — never inline inside
# a `$( ... )` command substitution. SwiftBar's minimal PATH makes the
# `#!/usr/bin/env bash` shebang resolve to /bin/bash, which on macOS is bash
# 3.2.57, and bash 3.2 applies shell quote rules while scanning a
# command-substitution body without exempting a quoted heredoc inside it. One
# apostrophe in the JXA source (a possessive in a comment is enough) then opens a
# single-quoted string that swallows the rest of the file, and the plugin dies at
# parse time — "unexpected EOF while looking for matching `"'" on the last line —
# before producing any output. Calling the function from a small `$( ... )` keeps
# the JXA body out of that scanner. test.sh pins it with a /bin/bash -n check.
render_program() {
  cat <<'JXA'
function run() {
  ObjC.import('Foundation')
  var input = $.NSFileHandle.fileHandleWithStandardInput.readDataToEndOfFile
  var json = ObjC.unwrap($.NSString.alloc.initWithDataEncoding(input, $.NSUTF8StringEncoding))
  if (!json) return ''

  var data
  try { data = JSON.parse(json) } catch (e) { return '' }
  if (!data) return ''

  var env = $.NSProcessInfo.processInfo.environment
  var plugin = ObjC.unwrap(env.objectForKey('CENCI_SWIFTBAR_PLUGIN'))
  var focus = ObjC.unwrap(env.objectForKey('CENCI_SWIFTBAR_FOCUS'))
  var herdr = data.herdr
  if (herdr && !Array.isArray(herdr.machines)) herdr = {stale: true, machines: []}
  var coreOffline = !herdr || herdr.stale !== false
  var cls = data['class'] || 'none'
  var alt = data['alt'] || 'none'
  if (!herdr && alt === 'none') return ''

  // SwiftBar splits lines at the first pipe. Never let a display value
  // supply a parameter, a second line or a submenu prefix.
  function plain(s) {
    if (typeof s !== 'string') return ''
    return s.replace(/[|]/g, '¦')
      .replace(/[\x00-\x1f\x7f-\x9f\u061c\u200b-\u200f\u2028-\u202e\u2060-\u206f\ufeff]/g, ' ')
      .replace(/^\s*--/, '—')
  }
  var text = plain(data.text)
  var localText = plain(data.local_text)
  var tooltip = herdr ? data.local_tooltip : data.tooltip
  if (typeof tooltip !== 'string') tooltip = ''
  var headroom = data.headroom || {}

  // The headline already has symbols. Only dropdown rows need SF Symbols.
  function styleFor(c) {
    switch (c) {
      case 'need-input': return ['exclamationmark.triangle.fill', 'red']
      case 'failed':     return ['xmark.circle.fill', 'red']
      case 'escalated':  return ['questionmark.circle.fill', 'yellow']
      case 'running':    return ['play.fill', 'blue']
      case 'done':       return ['checkmark.circle.fill', 'green']
      case 'stopped':    return ['pause.circle.fill', 'orange']
      default:           return [null, null] // idle / none — hidden icon
    }
  }

  function paramsFor(c) {
    var s = styleFor(c)
    var p = ''
    if (s[0]) p += ' sfimage=' + s[0]
    if (s[1]) p += ' sfcolor=' + s[1]
    return p
  }

  // Same thresholds as headroomClass in status.go: >25% normal, 10-25%
  // (inclusive both ends) warning, <10% critical.
  function colorForHeadroom(pct) {
    if (pct > 25) return 'green'
    if (pct >= 10) return 'orange'
    return 'red'
  }

  // The Core address, never the friendly label, selects the terminal.
  function address(machine, agent) {
    var t = agent.terminal
    if (typeof t !== 'string') return ''
    var match = t.match(/^(?:([a-z0-9][a-z0-9._-]{0,31})\/)?(t[1-9][0-9bcdfghjkmnpqrstvwxyz]{0,6})$/)
    if (!match) return ''
    // Core v0.1.23 terminals.rs::parse_id uses a u32 counter. Its
    // base-30 symbols sort in ASCII order within a fixed ID length.
    if (match[2].length === 8 && match[2] > 't6kf3jk5') return ''
    if (machine.local === true) return !match[1] && machine.name === 'local' ? t : ''
    // Core forbids id-shaped machine names, even overlong ones.
    if (/^t[1-9][0-9bcdfghjkmnpqrstvwxyz]*$/.test(match[1])) return ''
    return machine.local === false && match[1] && match[1] === machine.name ? t : ''
  }

  function live(machine) {
    return !coreOffline && machine.stale === false && machine.state === 'connected'
  }

  // Click handling comes before menu rendering. Re-resolve the opaque ID
  // in this invocation's new snapshot. A reused address, stale observation,
  // missing record or ambiguous match cannot select a different terminal.
  var targets = Object.create(null)
  if (herdr && /^\/[a-zA-Z0-9_./ -]+$/.test(plugin)) {
    herdr.machines.forEach(function (machine) {
      if (!machine || !Array.isArray(machine.agents)) return
      machine.agents.forEach(function (a) {
        if (!a || typeof a.id !== 'string' || !/^[0-9a-f]{32}$/.test(a.id)) return
        targets[a.id] = a.id in targets || !live(machine) || a.stale !== false ? '' : address(machine, a)
      })
    })
  }
  if (focus) return targets[focus] || ''

  // Display only short labels, without paths, command arguments, escapes
  // or markup. Keep Unicode names from the widget's display projection.
  function label(s) {
    if (!s || typeof s !== 'string' || s.length > 128 || plain(s) !== s ||
        !/^[a-zA-Z0-9._\u00a0-\uffff-]+$/.test(s)) return ''
    var chars = Array.from(s)
    return chars.length > 48 ? chars.slice(0, 47).join('') + '…' : s
  }
  function count(n) {
    return Number.isSafeInteger(n) && n >= 0 ? n : 0
  }

  // Only an unambiguous owned run can explain a local root's state.
  // It never supplies a focus target or a count.
  var owned = Object.create(null)
  if (Array.isArray(data.owned_runs)) data.owned_runs.forEach(function (run) {
    if (!run || run.owned !== 'herdr' || typeof run.terminal !== 'string') return
    owned[run.terminal] = run.terminal in owned ? null : run
  })

  function machineGroup(m) {
    var alerts = [], other = []
    var coreInput = {}, localInput = {}
    var degraded = !live(m)
    var agents = Array.isArray(m.agents) ? m.agents : []
    agents.forEach(function (a) {
      if (!a) return
      var locator = address(m, a)
      var stale = !live(m) || a.stale !== false
      var status = stale ? 'unknown' : a.status
      var desc = 'Unknown', style = 'none'
      switch (status) {
        case 'blocked': desc = 'Blocked'; style = 'need-input'; break
        case 'failed':  desc = 'Failed';  style = 'failed'; break
        case 'working': desc = 'Working'; style = 'running'; break
        case 'idle':    desc = 'Idle'; break
        case 'done':    desc = 'Turn complete'; style = 'done'; break
      }
      var urgent = status === 'blocked' || status === 'failed'
      if (urgent && locator) coreInput[locator] = true
      if (stale) {
        degraded = true
        desc += ' (stale)'
      } else if (m.local === true && !a.helper && locator) {
        var local = a.local_status
        var run = owned[locator]
        if (local === 'failed' || local === 'escalated' || (local === 'need-input' && !urgent)) {
          desc += local === 'failed' ? ' · Local failure' :
            local === 'escalated' ? ' · Planner question' : ' · Local input needed'
          if (style !== 'failed') style = local
          urgent = true
          localInput[locator] = true
        } else if (!urgent && run && typeof run.owned_status === 'string' &&
                   /^(working|turn complete|workflow complete|interrupted|unknown)$/.test(run.owned_status)) {
          var uncertain = run.owned_status === 'interrupted' && run.status === 'unknown'
          desc = 'Owned ' + run.owned_status + (uncertain ? ' (unknown)' : '') + ' · Core ' + desc
          style = run.owned_status === 'interrupted' ? 'stopped' : run.status
        } else if ((status === 'idle' || status === 'unknown') &&
                   (local === 'running' || local === 'done' || local === 'stopped')) {
          desc += local === 'done' ? ' · Local turn complete' : ' · Locally ' + local
          style = local
        }
      }
      var app = label(a.agent) || 'agent'
      var name = label(a.name)
      var row = '--' + desc + ' · ' + (locator || 'unknown terminal') + ' · ' + app
      if (a.helper === true) row += ' (helper)'
      if (name && name !== app) row += ' · ' + name
      row += ' |' + paramsFor(style) + ' emojize=false'
      // Only a validated local script path and a fixed-size opaque token
      // enter SwiftBar's action syntax. The locator is display text here.
      if (typeof a.id === 'string' && targets[a.id]) {
        row += ' bash="' + plugin + '" param1=focus param2=' + a.id + ' terminal=false'
      }
      if (urgent) alerts.push(row)
      else other.push(row)
    })
    var extra = Object.keys(localInput).filter(function (t) { return !coreInput[t] }).length
    // Older partial responses can hide an alerting helper on the same
    // terminal as a local hook. Attention counts distinct terminals.
    extra = Math.min(extra, Math.max(0, count(m.total) - count(m.attention)))
    var attention = live(m) ? count(m.attention) + extra : 0
    var summary = attention + '/' + count(m.total) + ' need attention'
    if (!live(m)) {
      // Stale machines have zero *live* terminals. The retained records
      // can include helpers and can be truncated, so show no last-seen count.
      summary = 'Offline'
      switch (m.state) {
        case 'connected':    summary = 'Stale'; break
        case 'needs_login':  summary = 'Login required'; break
        case 'needs_update': summary = 'Update required'; break
        case 'connecting':   summary = 'Connecting'; break
        case 'unknown':      summary = 'Unknown'; break
      }
    }
    var machineName = m.local === true ? 'This Mac' : label(m.name) || 'Unknown machine'
    return {
      rows: [machineName + ' · ' + summary].concat(alerts, other),
      urgent: attention > 0, extra: extra, degraded: degraded
    }
  }

  var groups = herdr ? herdr.machines.filter(Boolean).map(machineGroup) : []
  var attention = coreOffline ? 0 : count(herdr.attention)
  groups.forEach(function (g) { attention += g.extra })
  // Keep the shared headline intact, except when absent or contradicted
  // by a Core outage. Never infer state counts from a bounded agent list.
  if (herdr && (!text || (coreOffline && text.indexOf('Herdr offline') !== 0))) {
    text = coreOffline ? 'Herdr offline' : herdr.truncated ? 'Herdr partial' : 'Herdr ' + count(herdr.total)
    if (attention) text += ' !'
    if (localText) text += ' · Local ' + localText
  }
  var color = styleFor(cls)[1]
  var lines = [(text || 'agents') + ' |' + (color ? ' color=' + color : '') + ' emojize=false', '---']
  if (herdr) {
    lines.push(coreOffline ? 'Herdr · Core offline' : 'Herdr')
    var updated = new Date(typeof herdr.refreshed_at === 'string' ? herdr.refreshed_at : '')
    lines.push(isNaN(updated.getTime()) ? 'Last refresh unknown' :
      'Updated ' + updated.toISOString().slice(0, 19).replace('T', ' ') + ' UTC')
    if (herdr.truncated) lines.push('Partial list' + (attention ? ' · ' + attention + ' need attention' : ''))
    else if (!herdr.total && !coreOffline && !groups.some(function (g) { return g.degraded })) lines.push('No Herdr agents')
    groups.sort(function (a, b) { return Number(b.urgent) - Number(a.urgent) })
    groups.forEach(function (g) { g.rows.forEach(function (row) { lines.push(row) }) })
    if (localText || tooltip || Object.keys(headroom).length || (data.dispatch && data.dispatch.enabled)) {
      lines.push('---', 'Local Watch')
    }
  }

  // Agent keys with budget headroom data, sorted for deterministic order
  // (object key order is otherwise unreliable). Also used below to compute
  // the exact compact headroom summary line status.go appends to tooltip
  // (e.g. "claude 73%  codex 15%"), mirroring formatHeadroom in status.go, so
  // that specific line can be recognized and skipped when parsing session
  // rows below (it's rendered separately from the numeric `headroom` field
  // instead). Empty string when there's no headroom data — never matches a
  // real tooltip line, since tips are pre-filtered to non-empty lines.
  var hKeys = Object.keys(headroom).sort()
  var headroomLine = hKeys.map(function (agent) {
    var pct = Math.floor(headroom[agent] * 100 + 0.5)
    return agent + ' ' + pct + '%'
  }).join('  ')

  // Fleet dispatch loop summary. `dispatch` is passed through the status JSON
  // verbatim from status.go (only enabled/interval/last_run_at/
  // last_dispatched/last_skipped/last_error are used here — pass_running/
  // daemon_running are intentionally not surfaced, per the ticket's scope
  // note). dispatchLine mirrors the exact text formatDispatch/
  // formatLastRunTime append to the Go tooltip, so it can be recognized and
  // skipped by exact match in the tooltip-line loop below and rendered
  // instead as its own dedicated row (no SF Symbol/color, per the accepted
  // default treatment).
  var dispatch = data.dispatch || null
  var dispatchLine = ''
  if (dispatch && dispatch.enabled) {
    dispatchLine = dispatch.interval ? 'dispatch: on (' + dispatch.interval + ')' : 'dispatch: on'
    if (dispatch.last_error) {
      dispatchLine += ' — last run failed: ' + dispatch.last_error
    } else if (dispatch.last_run_at) {
      // Guard against an unparseable/malformed last_run_at: new Date() never
      // throws, it silently yields an Invalid Date whose getHours()/
      // getMinutes() are NaN. Fall back to the raw string, mirroring
      // formatLastRunTime's fallback to the raw RFC3339 string in status.go,
      // so a bad timestamp stays visible instead of rendering "NaN:NaN".
      var runDate = new Date(dispatch.last_run_at)
      var lastRun
      if (isNaN(runDate.getTime())) {
        lastRun = dispatch.last_run_at
      } else {
        var hh = ('0' + runDate.getHours()).slice(-2)
        var mm = ('0' + runDate.getMinutes()).slice(-2)
        lastRun = hh + ':' + mm
      }
      dispatchLine += ' — last run ' + lastRun + ', ' +
        dispatch.last_dispatched + ' dispatched / ' + dispatch.last_skipped + ' skipped'
    }
  }

  // One dropdown row per session, colored by its OWN status so a need-input row
  // stays loud even when other sessions are merely running. Lines ending in
  // "(status)" are session rows. The known headroom summary line and the known
  // dispatch summary line (both computed above) are each skipped by exact
  // match. Any OTHER non-matching line (unexpected status.go output, encoding
  // glitch, future format change, etc.) still renders with the 'none' status
  // fallback instead of being silently dropped, so a real regression stays
  // visible rather than vanishing.
  var tips = tooltip.split('\n').filter(function (l) { return l.length > 0 })
  tips.forEach(function (line) {
    if (headroomLine !== '' && line === headroomLine) return
    if (dispatchLine !== '' && line === dispatchLine) return
    var m = line.match(/\(([a-z-]+)\)\s*$/)
    var status = m ? m[1] : 'none'
    var body = m && status !== 'unknown' ? line.replace(/\s*\([a-z-]+\)\s*$/, '') : line
    if (status === 'done' && !/· owned [^,]+, (turn|workflow) complete$/.test(body)) body += ' · Turn complete'
    lines.push(plain(body) + ' |' + paramsFor(status))
  })

  // One dropdown row per agent with budget headroom data. Omitted entirely
  // when the field is absent/empty — no headroom leaked into the menu.
  // Invariant: `agent` keys are currently a fixed claude/codex whitelist from
  // local config, not attacker/session-controllable — if that ever becomes
  // dynamic/user-derived, re-check this for injection into the sfcolor= param
  // string or Pango markup.
  hKeys.forEach(function (agent) {
    var pct = Math.floor(headroom[agent] * 100 + 0.5)
    lines.push(plain(agent) + ' ' + pct + '% | sfcolor=' + colorForHeadroom(pct))
  })

  // Dedicated dispatch summary row, rendered from the structured `dispatch`
  // field rather than the generic tooltip-line loop above. Omitted entirely
  // when the loop is disabled/absent — no dispatch noise leaked into the menu.
  if (dispatchLine !== '') {
    lines.push(plain(dispatchLine))
  }

  lines.push('---')
  lines.push('Refresh | refresh=true')

  return lines.join('\n')
}
JXA
}

PROGRAM="$(render_program)" || exit 1
OUTPUT="$(printf '%s' "$JSON" | CENCI_SWIFTBAR_PLUGIN="$PLUGIN" CENCI_SWIFTBAR_FOCUS="$FOCUS" \
  /usr/bin/osascript -l JavaScript -e "$PROGRAM")" || exit 1
if [ -n "$FOCUS" ]; then
  # The renderer returns only an exact, freshly resolved terminal for a
  # click. Use one literal argument, never a shell or keyboard automation.
  case "$OUTPUT" in ''|-*|*[!a-z0-9._/-]*) exit 1 ;; esac
  exec "$APP" do agent.focus --terminal "$OUTPUT"
fi
[ -z "$OUTPUT" ] && exit 0
printf '%s\n' "$OUTPUT"
