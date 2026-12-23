# shellcheck shell=bash
# cenci installer library module: the line-printing helpers (#1947).
#
# Never run directly. install.sh loads this file once, after argument parsing
# and the immutable-release pin, from the same ref the installer itself runs
# from (load_install_libs in install.sh): a trusted sibling checkout, a
# cosign-verified release asset (install-lib-output.sh), or, for an explicit
# non-release ref, the raw file. docs/release-hygiene.md section 8 records the
# delivery model and its trust limits.
#
# The output state (ANSI, TUI, PROGRESS, TERM_COLUMNS, TERM_ROWS), the colour
# variables, terminal_size, clear_progress, step, die and usage_die stay in
# install.sh: they run before this module can be loaded (the TUI heading, the
# pin block, usage errors) and sourcing a module must never reset them, since
# --yes blanks the colours before the pin block. These helpers only read that
# state, and every name they read is defined by then, so they are safe under
# install.sh's `set -u`.
#
# A script and its module share one verified ref (a pinned child fetches its own
# tag's copy, a sibling checkout holds both). Version skew exists only across an
# `update` re-exec between two releases, so keep changes to this file additive for
# one release.

say()  { clear_progress; printf '%s\n' "$*"; }
ok()   { clear_progress; printf '  %s✓%s %s\n' "$GREEN" "$RESET" "$*"; }
detail_ok() { if [ "$TUI" -eq 0 ]; then ok "$@"; fi; }
warn() { clear_progress; printf '  %s!%s %s\n' "$YELLOW" "$RESET" "$*"; }
fail() { clear_progress; printf '  %s✗%s %s\n' "$RED" "$RESET" "$*"; }
