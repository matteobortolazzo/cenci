# Cenci — macOS menu bar (SwiftBar)

> A [cenci-watch](../../README.md) status surface for SwiftBar.

See which agents need attention on this Mac and on the machines connected
to Herdr Desktop. The [SwiftBar](https://swiftbar.app) plugin reads
`cenci widget-json` every five seconds. Local Watch sessions, budget and
dispatch details stay in their own section.

## Requirements

- [SwiftBar](https://swiftbar.app) — `brew install swiftbar`
- [cenci](https://github.com/matteobortolazzo/cenci/tree/main/watch) daemon running
- The `cenci` binary reachable from SwiftBar (see the PATH note below)
- For machine groups, use the same macOS account and Herdr Core session as
  Desktop. Add machines in Desktop. Watch uses those connections, including
  for agents started outside cenci and agents without a visible pane. The
  viewer can run without tmux, a local checkout, runner enrollment, Docker
  or a cenci installation on remote machines.

### The GUI-PATH gotcha

SwiftBar is a GUI app and runs plugins with a minimal `PATH` that does **not**
include `/opt/homebrew/bin`, `/usr/local/bin`, or the plugin `bin/` dir. The plugin
resolves the binary in this order:

1. `$CENCI_BIN` (env var, or a SwiftBar variable — set this if the item never appears)
2. `~/.local/bin/cenci` (the installer's stable link)
3. `/opt/homebrew/bin/cenci`, `/usr/local/bin/cenci`
4. `~/.claude/plugins/cache/*/cenci-watch/*/bin/cenci` or
   `~/.claude/plugins/marketplaces/*/watch/plugin/bin/cenci`
5. bare `cenci` on `PATH`

If none resolve, the plugin emits nothing (the menu bar item stays hidden).

## Install

First get the daemon + binary, then wire up SwiftBar.

### 1. cenci daemon + binary

If you installed the [cenci attention layer](../../README.md#installation), the
macOS binary and daemon auto-bootstrap on your first session — nothing else to do:

```sh
claude plugin marketplace add matteobortolazzo/cenci
claude plugin install cenci-watch   # or: claude plugin update cenci-watch
```

For a viewer that starts at login, install the
[launchd service](../../README.md#login-service-cenci-daemon-install-serviceuninstall-serviceservice-status).
Use the account that runs Desktop.

```sh
cenci daemon install-service
cenci daemon service-status
cenci widget-json
```

With Core connected, look for a `herdr` object in the JSON even when
all agents run elsewhere. If you already use a login service, restart the
daemon after updating the binary with `cenci daemon restart`.

Codex-only or hacking on the source? Install the binary by hand and start the daemon
per the [main README](../../README.md#advanced--development).

### 2. SwiftBar

```sh
brew install swiftbar
open -a SwiftBar   # first launch, so its app bundle + defaults domain exist
```

### 3. Wire up the plugin

```sh
~/.claude/plugins/marketplaces/cenci/watch/plugin/macos/install.sh
```

(From a **repo checkout**, run `./plugin/macos/install.sh` inside `watch/` instead.)

This sets SwiftBar's **Plugin Folder** (a plain `defaults` key — `PluginDirectory`
under `com.ameba.SwiftBar` — no need to click through SwiftBar's own folder picker)
to `~/SwiftBarPlugins`, or wherever `PluginDirectory` already points, or
`$SWIFTBAR_PLUGIN_DIR` / `install.sh <dir>` if you want somewhere else — symlinks
`cenci.5s.sh` in, and restarts SwiftBar so it takes effect immediately.

Re-run it any time (e.g. after a `cenci` update) — it's idempotent, and never
overwrites a Plugin Folder you've already customized.

The `.5s.` in the filename is the refresh interval — rename the segment
(`.2s.`, `.10s.`) to change the cadence.

<details>
<summary>Doing it manually instead</summary>

On first launch SwiftBar asks for a **Plugin Folder**. It can be *any* directory —
SwiftBar's default suggestion lives under `~/Library`, which the macOS open panel
hides and won't let you navigate to normally. Two easy ways around it:

- Pick (or make) an ordinary visible folder, e.g. `mkdir -p ~/SwiftBarPlugins` and
  choose that.
- Or, in the folder picker, press `⌘⇧G` and paste a path (e.g.
  `~/Library/Application Support/SwiftBar/Plugins`).

You can see/change it later in SwiftBar → **Preferences** → *Plugin Folder*, or via
`defaults write com.ameba.SwiftBar PluginDirectory -string "/path"`.

Then symlink the script into whatever Plugin Folder you chose, and **Refresh All**
(or restart SwiftBar):

```sh
PLUGIN_DIR="$HOME/SwiftBarPlugins"   # the folder you picked above
ln -sf "$HOME"/.claude/plugins/marketplaces/*/watch/plugin/macos/cenci.5s.sh \
  "$PLUGIN_DIR/cenci.5s.sh"
```

</details>

### Menu bar icon not showing at all?

SwiftBar (Cocoa's `NSStatusItem`) remembers per-item visibility across launches. If
the icon was ever dragged off the menu bar, it stays hidden on relaunch even with a
live session. Check for a key like `NSStatusItem Visible<something> = 0`:

```sh
defaults read com.ameba.SwiftBar | grep 'NSStatusItem Visible'
defaults write com.ameba.SwiftBar "<the key from above>" -bool true
killall SwiftBar; open -a SwiftBar
```

## Uninstall

`cenci-installer uninstall` removes this widget as part of removing the whole
attention layer. To do it directly:

```sh
~/.claude/plugins/marketplaces/cenci/watch/plugin/macos/uninstall.sh
```

(From a **repo checkout**, run `./plugin/macos/uninstall.sh` inside `watch/`
instead.)

It removes the `cenci.5s.sh` symlink from the resolved Plugin Folder (if it's
still the one this plugin created) and restarts SwiftBar so the change takes
effect immediately. The `PluginDirectory` default itself is left untouched.

## Read the Herdr menu

The menu bar uses the same `text` and `class` as the Linux widgets.
`▶ 4  ✓ 1` means four terminals are working and one finished its turn.
Two offline peers leave that line unchanged. Open the menu to see their
names and the last refresh. Each fresh terminal counts once, even with
multiple helpers. A failure (`✗`) takes priority over a blocked helper
or an input request (`!`).

`▶ 4  ✓ 1 · Local ! 1` adds an unmatched local session waiting for input.
An escalation such as `Local ? 1` means the planner has a question.
Find the ticket under **Local Watch**. A request paired to an existing
terminal appears under that terminal’s machine.

- Open the menu to see the last refresh in UTC. Machines needing attention
  come first. Open a machine to see blocked and failed agents first,
  followed by its other agents. Helpers carry a `(helper)` tag.
- **This Mac** shows bare addresses such as `t3`. Each remote row includes
  its full locator, such as `box/t3`. **Turn complete** says nothing about
  a ticket's completion or merge.
  `Unknown` means Core has no usable status. A matching local input request
  appears as `Local input needed`. When Core is idle or unknown, Watch can
  add `Locally running`, `Local turn complete` or `Locally stopped` beside it.
  A paired owned run can show both its own progress and Core's report.
- Each machine shows its attention count and total, or a connection,
  login, update or stale message. **Herdr partial** flags a truncated
  snapshot. The **Partial list** row shows known attention totals.
  **Herdr offline** means Watch lost Core. **Herdr 0** means Core is
  connected with no fresh agent terminals.
  Retained agents show **Unknown (stale)** until Watch receives fresh data.
  Fix login or connection problems in Desktop. The menu recovers on refresh.
- With [Herdr Desktop's focus command](https://github.com/herdrdev/herdr-app/blob/master/docs/commands.md#agentfocus)
  installed at `~/.local/bin/herdr-app`, click a live row to show that
  agent's terminal. The click reads Watch again and checks the record ID
  and machine before requesting focus. If a row is stale, the terminal
  changed, the app cannot focus it or the plugin path contains unsupported
  characters, use the displayed address in Desktop. Both root and helper
  rows point to their terminal.

A regular refresh only reads the local snapshot. The plugin never opens
an SSH connection, sends terminal input or launches work. It displays the
limited Herdr metadata supplied by Watch and ignores terminal content,
command lines and paths.

## Local Watch and older versions

- Polls on SwiftBar's filename interval (`cenci widget-json` is a cheap socket read).
- With older widget JSON or no Herdr view, the item **hides** when `alt=none`
  (no live sessions and no dispatch loop) or the daemon is down. With a
  dispatch loop and zero sessions, `alt=dispatch-only` keeps the item visible.
- Menu bar line shows the counts (`text`), tinted by the highest-priority status.
- The dropdown lists one row per session (`session:index - name`, or `name` for
  paneless sessions), each colored by *its own* status — so a `need-input` row is
  red with an alert symbol even when other sessions are just running.
- The menu bar uses the configured count symbols. Dropdown rows use SF Symbols.

  | class | SF Symbol | color |
  |---|---|---|
  | `failed` | `xmark.circle.fill` | red |
  | `escalated` | `questionmark.circle.fill` | yellow |
  | `need-input` | `exclamationmark.triangle.fill` | red |
  | `running` | `play.fill` | blue |
  | `done` | `checkmark.circle.fill` | green |
  | `stopped` | `pause.circle.fill` | orange |
  | `idle` | (no icon) | — |

- When per-agent-type budget headroom is available, the dropdown also gets one row
  per agent (e.g. `claude 73%`), read from the numeric `headroom` field (not by
  re-parsing `text`/`tooltip`) and sorted by agent name for a stable order. Each row
  is colored by its own threshold band, independent of session status colors:

  | headroom | color |
  |---|---|
  | `>25%` | green |
  | `10–25%` (inclusive) | orange |
  | `<10%` | red |

  When no headroom data is available (budget loop disabled/unconfigured), no
  headroom rows are rendered — same "nothing shown" fallback as waybar.
- When the daemon's fleet dispatch loop is enabled, the menu bar text gets a
  compact `⟳` glyph and the dropdown gets a dedicated summary row, e.g.
  `dispatch: on (5m) — last run 12:04, 2 dispatched / 3 skipped`, or
  `dispatch: on (5m) — last run failed: <err>` after a failed pass. No SF
  Symbol/color is applied to this row. It is read from the structured
  `dispatch` field (not by re-parsing `tooltip`) and is omitted entirely when
  the loop is disabled/absent.

## Settings

| Knob | Default | Notes |
|---|---|---|
| Filename interval (`.5s.`) | `5s` | Polling cadence; rename the segment |
| `CENCI_BIN` | (auto-resolved) | Env var / SwiftBar variable overriding the binary path |

## Troubleshooting

- **If the item never appears**, confirm `cenci widget-json` prints JSON in a shell. If it
  prints nothing, check the daemon and the Core connection. An older daemon
  can also hide the item when there are no sessions or dispatch loop. If it works in a
  shell but not in SwiftBar, set `CENCI_BIN` to the absolute path shown by
  `command -v cenci`.
- **If the daemon is down**, check `cenci daemon status` and
  `cenci daemon service-status`. Install the login service above or run
  `cenci daemon start` in a dedicated terminal.
- **Verify the plugin directly** from the `watch/` directory.
  ```sh
  ./plugin/macos/cenci.5s.sh
  ```
- **Run the smoke test** with `./plugin/macos/test.sh` or `make test-macos`.
  macOS exercises the native JavaScript for Automation interpreter. On
  other platforms, Node can run the embedded JavaScript with a simulated
  Foundation bridge. Both paths use fixture agents and fake application
  commands for the install, upgrade, removal and focus checks.
  [Installed Mac verification](#installed-mac-verification) records the
  live menu, machine connections, sleep and login checks.

## Installed Mac verification

The owner ran this installed check for
[#1749](https://github.com/matteobortolazzo/cenci/issues/1749) on 2026-12-15,
attended, on their own Mac with Herdr Desktop connected to other machines.
An agent session on the same Mac read `cenci status`, `cenci widget-json`,
`cenci dispatch status`, the plugin output and launchd. The owner compared
the live menu with Desktop. They reported the transition and login checks
as one summary, without per-step notes. A row says which source it relies
on, and a step nobody recorded is `not observed`.

- macOS: 27.2.1 (arm64)
- Herdr Core: 0.1.23
- Herdr Desktop: 0.1.21
- SwiftBar: 2.1.1
- cenci: cenci-watch 2.101.2, a release (`cenci-watch/v2.101.2`)
- Install: an upgrade from cenci-watch 0.57.0. The daemon previously ran
  unsupervised. This run installed the launchd service.

Fixture legend:

- **This Mac**: the Mac that runs Desktop, Watch and SwiftBar.
- `box-a`: a connected machine running Claude Code and Codex agents.
- `box-b`: a second connected machine.

Hostnames, account names, repository names, terminal content, screenshots
of work, credentials and transcripts are excluded from this record.

| Scenario | Outcome |
|---|---|
| Startup after install or upgrade | pass — after the upgrade, `cenci version` printed `cenci 2.101.2`, `cenci daemon service-status` printed `service: enabled`, and SwiftBar showed the item after `install.sh` |
| Watch reads the same Core instance as Desktop | pass — `cenci widget-json` contained a `herdr` object with no `HC_SESSION` or `HC_SOCKET` set, and the owner confirmed the machines matched Desktop |
| Persistence across a login or restart through the launchd service | pass — the owner reported the menu returned after a login; the service is loaded under launchd as `io.github.matteobortolazzo.cenci-watch` |
| A local agent | pass — **This Mac** listed `Working · t4 · claude-code`, matching `cenci status` |
| Agents on two connected machines, with totals and attention per machine | pass — the menu read `H 0/7`, with **This Mac** at `0/1` and `box-a` at `0/6 need attention`; the owner reported `box-b` connected and listed too, but its totals were not recorded |
| A non-cenci agent started directly by Herdr | pass — a Codex agent appeared on `box-a` as `codex` (idle), and the owner confirmed it |
| A remote-only view | not observed (This Mac always had a local agent during the run) |
| Colliding short terminal addresses on different machines | not observed (no two machines used the same short address during the run) |
| `(helper)` tags and unrelated shells | pass — helper rows on `box-a` carried `(helper)` next to their root agent on the same terminal, and no plain shell appeared as an agent row (no shell was compared with Desktop) |
| Blocked, working and `Done` states compared with Desktop | pass — `Working` and `Done` rows appeared on This Mac and `box-a`; the owner reported a blocked agent matched Desktop during the blocked-to-running check |
| A remote agent going from blocked to running | pass — the owner reported the menu followed Desktop (summary report, no per-step notes) |
| Disconnecting one machine while another is still used | pass — the owner reported the menu followed Desktop (summary report, no per-step notes) |
| Reconnecting | pass — the owner reported the menu followed Desktop (summary report, no per-step notes) |
| Sleep and wake | pass — the owner reported the menu followed Desktop (summary report, no per-step notes) |
| Core restart | pass — the owner reported the menu recovered; whether it showed `H ?` while Core was offline was not recorded |
| Machine removal | pass — the owner reported the menu followed Desktop; whether the removed machine was added back afterward was not recorded |
| Stale markers (`Unknown (stale)`, trailing `?`, `H ?`) | not observed (the owner's summary did not name the markers seen) |
| Recovery without duplicate rows | not observed (the owner's summary did not itemize a duplicate check) |
| Focus or locator on a local row and on a remote row | not observed (`~/.local/bin/herdr-app` is installed, but no click was recorded) |
| No cenci on a remote host | not observed (whether `box-a` or `box-b` runs cenci was not recorded) |
| No local delivery runner | pass — `cenci dispatch status` printed `Not enrolled` for the repository, and no `cenci run`, `dispatch` or `babysit` process ran on This Mac |
| No tmux or Docker-in-Docker on the Mac | not observed (Docker is not installed, but tmux is installed on This Mac) |
| No remote work signaled or controlled | pass — `cenci status` showed `Dispatch loop: disabled` and `babysit: none`, with nothing dispatched |
| Observed remote agents add no slots to `cenci dispatch status`'s capacity line | pass — with 9 Herdr agents observed, the line read `capacity: 0/3 slots` |

### Differences

None observed.
