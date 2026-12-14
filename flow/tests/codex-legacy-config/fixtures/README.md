# Legacy `.codex/config.toml` fixtures

Shared cases for `flow/codex/clean-legacy-config.sh`, driven by `flow/codex/clean-legacy-config.test.sh`
(#1768). Other suites (#1753, #1750) reuse them by path through the manifest below.

A test copies an `*.input.toml` file to `<root>/.codex/config.toml` in a temp root. No fixture is
named `config.toml` and none sits under a `.codex/` directory (#1040), and none is `.json`.

## Manifest

One row per case. The test parses every row whose first cell is not `case` or a `---` rule, and
fails when the manifest has no rows or when a listed input or expected file is missing. A cell is
wrapped in backticks, and `-` means none.

- **expected outcome**: `deleted` (`--apply` with every removable role deletes the file),
  `unchanged` (nothing is removable, the file stays byte-identical), or the name of the file the
  rewritten config must equal byte for byte.
- **removable roles**: the roles `--preview` lists as `remove: [agents.<role>]`, in file order.
- **review subjects**: the subjects `--preview` lists on `review:` lines. A `[agents.<role>]` subject
  also pins that `--apply <role>` exits 2 and leaves the file byte-identical.

| case | input | expected outcome | removable roles | review subjects |
|---|---|---|---|---|
| legacy-only | `legacy-only.input.toml` | `deleted` | `planner implementer critical-reviewer acceptance-reviewer context-gatherer structure-analyzer domain-specialist` | `-` |
| user-settings | `user-settings.input.toml` | `user-settings.expected.toml` | `planner implementer context-gatherer` | `-` |
| valid-user-role | `valid-user-role.input.toml` | `unchanged` | `-` | `-` |
| ambiguous-same-name | `ambiguous-same-name.input.toml` | `unchanged` | `-` | `[agents.planner]` |
| mixed | `mixed.input.toml` | `mixed.expected.toml` | `planner critical-reviewer` | `[agents.implementer]` |

The edge cases that cannot be committed as stable files (a symlink, a CR-only file, a read-only
directory, a FIFO, a missing trailing newline) are built inside the test with `printf` and `ln -s`.
