# shellcheck shell=bash
# cenci installer library module: the line-printing helpers (#1947).
#
# Never run directly. This is the first installer library module: the watch
# release signs it and delivers it as the release asset install-lib-output.sh
# (with its cosign bundle). install.sh loads it once the loader ships in
# #1947 part 2; until then this file is delivered and signed but not yet
# sourced.
#
# The output state (ANSI, TUI, PROGRESS, TERM_COLUMNS, TERM_ROWS), the colour
# variables, terminal_size, clear_progress, step, die and usage_die stay in
# install.sh: they run before this module can be loaded (the TUI heading, the
# pin block, usage errors) and sourcing a module must never reset them, since
# --yes blanks the colours before the pin block. These helpers only read that
# state, and every name they read is defined by then, so they are safe under
# install.sh's `set -u`.

say()  { clear_progress; printf '%s\n' "$*"; }
ok()   { clear_progress; printf '  %s✓%s %s\n' "$GREEN" "$RESET" "$*"; }
detail_ok() { if [ "$TUI" -eq 0 ]; then ok "$@"; fi; }
warn() { clear_progress; printf '  %s!%s %s\n' "$YELLOW" "$RESET" "$*"; }
fail() { clear_progress; printf '  %s✗%s %s\n' "$RED" "$RESET" "$*"; }
