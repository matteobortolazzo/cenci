# Cenci — KDE Plasma widget

> A [cenci-watch](../../README.md) status surface for KDE Plasma.

The KDE Plasma panel shows local Claude Code and Codex sessions alongside
Herdr terminals on this computer and connected machines. This read-only
widget polls `cenci widget-json`.

## Requirements

- **KDE Plasma 6** (Qt 6). Plasma 5 is not supported.
- A running [cenci](https://github.com/matteobortolazzo/cenci/tree/main/watch) daemon.
- The `cenci` binary reachable by the widget — either on the Plasma session
  `PATH`, or set its absolute path in the widget's settings.

## Install

Select **KDE Plasma widget** in the [installer](../../README.md#installation).
New widgets start unchecked. Widgets managed by cenci start checked.
An install with `--yes` includes all detected widgets. `cenci update` refreshes
only existing cenci widgets without requesting `sudo`.

You can also run the widget installer directly.

```sh
~/.claude/plugins/marketplaces/cenci/watch/plugin/plasma/install.sh
# from a repo checkout, inside watch/: ./plugin/plasma/install.sh
```

It symlinks this plasmoid into
`~/.local/share/plasma/plasmoids/com.github.matteobortolazzo.cenci` and
restarts plasmashell. Add the widget to a panel once (below).

### Install (manual / local dev)

Install the package with `kpackagetool6`:

```sh
kpackagetool6 --type Plasma/Applet --install plugin/plasma
# update in place after edits:
kpackagetool6 --type Plasma/Applet --upgrade plugin/plasma
```

Then right-click the panel → **Add Widgets…** → search **Cenci** → add it.
Right-click the widget → **Configure Cenci…** to set the binary path.

For a quick edit loop without reinstalling, symlink into the local plasmoid dir
and restart Plasma:

```sh
ln -s "$PWD/plugin/plasma" \
  ~/.local/share/plasma/plasmoids/com.github.matteobortolazzo.cenci
kquitapp6 plasmashell && kstart plasmashell
```

## Uninstall

`cenci-installer uninstall` removes this widget as part of removing the whole
attention layer. To do it directly — from the marketplace checkout or a repo
checkout:

```sh
~/.claude/plugins/marketplaces/cenci/watch/plugin/plasma/uninstall.sh
# from a repo checkout, inside watch/: ./plugin/plasma/uninstall.sh
```

It removes the
`~/.local/share/plasma/plasmoids/com.github.matteobortolazzo.cenci` symlink
(if it's still the one this plugin created) and restarts plasmashell so the
change takes effect immediately.

## Behavior

- Polls every `pollIntervalMs` (default 2000 ms).
- Hides from the panel when cenci reports `alt: "none"` or the daemon is down.
- The panel colors the Herdr counts or local status icon by priority.
  `failed` (negative) > `escalated` (neutral) > `need-input` (negative) >
  `running` (highlight) > `done` (positive) > `stopped` (neutral) >
  `idle` (disabled).
- When the daemon's fleet dispatch loop is enabled, a compact `⟳` glyph appears
  in the panel text. The widget no longer hides from the panel when there are
  zero live sessions but the loop is enabled (`alt: "dispatch-only"`) — only
  `alt: "none"` hides it.
- Click to expand a list of each session (`session:index - name`) with a
  per-session status icon and badge, colored independently.
- With Herdr enabled, look for a local terminal like `t3` or a remote one
  like `box/t3`. The header counts each fresh terminal once, alongside local
  sessions that Watch could not match to a Herdr terminal. Helpers and stale
  rows remain visible without increasing the count.
- `▶ 4  ✓ 1 · Local ! 1` means four working, one completed turn and a separate
  local input request. Offline peers appear in the expanded view. `? 1` means
  one planner question. See the [bar legend](../../README.md#herdr-in-widget-json).
- The expanded view also shows a **Budget headroom** section (hidden when the
  status JSON carries no `headroom` data) with one `<agent> <pct>%` row per
  agent. Row color reflects the remaining budget: >25% positive (normal),
  10–25% neutral (warning), <10% negative (critical) — the same thresholds as
  `headroomClass` in `status.go` and the macOS menu. The headroom summary line
  that `cenci widget-json` appends to the tooltip is excluded from the session
  list by exact match, so it neither renders as a bogus session row nor inflates
  the session count.
- The status JSON also carries an additive `owned_runs` array, which this widget does not read.

## Settings

| Key | Default | Notes |
|---|---|---|
| `pollIntervalMs` | `2000` | How often to run `cenci widget-json` (250–60000). |
| `cenciPath` | `cenci` | Path or command name for the binary. Use an **absolute path** if it is not on the Plasma session PATH. |

## Troubleshooting

- **Widget never appears / stays hidden**: run `cenci widget-json` in a terminal.
  If it prints JSON, set the absolute binary path in the widget settings (the
  Plasma session PATH may not include it). If it prints nothing, check that
  the daemon is running. For `"alt": "none"`, start a local agent or check the
  Herdr connection.
- **Errors**: run `plasmashell --replace` from a terminal and watch its output,
  or check `journalctl --user -f`.

## Test

Run `./test.sh` to check status mappings, headroom and visibility. When
Node.js is available, it also exercises the QML JavaScript for Herdr counts,
status badges and older snapshots without launching Plasma.
