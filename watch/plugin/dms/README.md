# Cenci — DankMaterialShell bar widget

> A [cenci-watch](../../README.md) status surface for DankMaterialShell.

The DankMaterialShell (DMS) bar shows local Claude Code and Codex sessions
alongside Herdr terminals on this computer and connected machines. The widget
polls `cenci waybar`.

![The Cenci DMS widget showing aggregate status counts and a popout with five agent sessions](../../../docs/assets/cenci-dms-widget.png)

*The bar pill summarizes every live agent session; click it to see which work is
running, done, or waiting for input.*

## Requirements

- [DankMaterialShell](https://danklinux.com/docs/dankmaterialshell/) (recent build with the plugin system)
- A running [cenci](https://github.com/matteobortolazzo/cenci/tree/main/watch) daemon
- `cenci` binary on `$PATH`. The plugin bootstrap auto-links it onto your
  writable PATH (`~/.local/bin`) on every session, and `install.sh` sets up
  visibility for GUI bars by offering a one-time `/usr/local/bin` link (see
  below). If your bar still can't find it, set `cenciPath` to the binary's
  full path in plugin settings.

## Install

Select **DankMaterialShell widget** in the [installer](../../README.md#installation).
New widgets start unchecked. Widgets managed by cenci start checked.
An install with `--yes` includes all detected widgets. `cenci update` refreshes
only existing cenci widgets without requesting `sudo`.

You can also run the widget installer directly.

```sh
~/.claude/plugins/marketplaces/cenci/watch/plugin/dms/install.sh
# from a repo checkout, inside watch/: ./plugin/dms/install.sh
```

It symlinks this plugin into `~/.config/DankMaterialShell/plugins/cenci` and
restarts DMS. Enable the widget and add it to a bar section once (below).

### Install (manual / local dev)

Symlink this directory into DMS's plugin folder:

```sh
ln -s "$PWD/plugin/dms" ~/.config/DankMaterialShell/plugins/cenci
```

Restart DMS so it picks the new plugin up:

```sh
systemctl --user restart dms
# or: pkill -f 'qs -c dms'  (niri.service Wants=dms will re-spawn it)
```

Then open Settings (`dms ipc call settings toggle`) → **Plugins** → enable **Cenci** → **DankBar** → add the widget to a section.

## Uninstall

`cenci-installer uninstall` removes this widget as part of removing the whole
attention layer. To do it directly — from the marketplace checkout or a repo
checkout:

```sh
~/.claude/plugins/marketplaces/cenci/watch/plugin/dms/uninstall.sh
# from a repo checkout, inside watch/: ./plugin/dms/uninstall.sh
```

It removes the `~/.config/DankMaterialShell/plugins/cenci` symlink (if it's
still the one this plugin created) and restarts DMS so the change takes
effect immediately.

## Behavior

- Polls every `pollIntervalMs` (default 2000 ms).
- The pill hides when cenci reports `alt: "none"` or the daemon is down.
- The pill color reflects the highest-priority status, from `failed`,
  `escalated` and `need-input` through `running`, `done`, `stopped` and `idle`.
- Click the pill for window names and individual status badges. With Herdr
  enabled, look for a local terminal like `t3` or a remote one like `box/t3`.
  The header counts each fresh terminal once, alongside local sessions that
  Watch could not match to a Herdr terminal. Helpers and stale rows remain
  visible without increasing the count.
- With Herdr, `▶ 4  ✓ 1 · Local ! 1` means four working, one completed turn
  and a separate local input request. Offline peers appear in the popout.
  `? 1` means one planner question. See the [bar legend](../../README.md#herdr-in-widget-json).
- When fleet dispatch is enabled, the pill stays visible even with zero
  sessions and shows `⟳`. The popout includes a `dispatch: on (...)` line.
- Right-click is unused (open plugin settings via Settings → Plugins → Cenci).
- The status JSON also carries an additive `owned_runs` array, which this widget does not read.

## Settings

| Key | Default | Notes |
|---|---|---|
| `pollIntervalMs` | `2000` | How often to call `cenci waybar` |
| `cenciPath` | `cenci` | Path or command name for the cenci binary |

## Troubleshooting

- **Pill never appears**: first confirm the bar can *find* the binary. GUI/compositor bars inherit the **login** PATH, which typically lacks `~/.local/bin` — so a bare `cenci` the daemon set up for your shell may be invisible to DMS. Reproduce the bar's environment with a minimal PATH:
  ```sh
  env -i HOME=$HOME XDG_STATE_HOME=$XDG_STATE_HOME CENCI_SOCKET_DIR=$CENCI_SOCKET_DIR PATH=/usr/local/bin:/usr/bin sh -c 'cenci waybar'
  ```
  Forward `XDG_STATE_HOME`/`CENCI_SOCKET_DIR` (not `XDG_RUNTIME_DIR`, which is
  inert for socket resolution — see `docs/cli-conventions.md`'s Sockets row) so
  this reproduction resolves the SAME socket dir as your actual daemon.
  If that says "command not found", set `cenciPath` to the full binary path
  or re-run `install.sh` and select **Desktop PATH link (sudo)** if available.
  If it prints `"alt": "none"`, start a local agent or check the Herdr
  connection. The pill stays visible for `"alt": "dispatch-only"`.
- **Pill is stuck**: check the cenci daemon (`pgrep -a cenci`). If it is
  absent after a login or restart, the next installed Claude or Codex lifecycle hook
  starts it on demand and retries that event; no tmux startup entry is required.
- **Logs**: `journalctl --user -u dms -f` or wherever your DMS unit writes.

## Test

Run `./test.sh` to check status mappings and visibility. When Node.js is
available, it also exercises the QML JavaScript for Herdr counts, status
badges and older snapshots without launching DMS.
