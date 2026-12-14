#!/usr/bin/env bash
#
# Static checks for the DMS bar widget plus optional QML JavaScript tests in Node.
#
# The widget can't be exercised headlessly (it needs a running DMS/Quickshell
# instance), so this asserts the two things that silently rot:
#   1. every session-status `class` the Go formatter's highestClass() can emit
#      is handled by CenciWidget.qml's icon/color mapping
#   2. the widget gates visibility on `alt`, not `class` (status.go can emit
#      `class: "none"` with `alt: "dispatch-only"` when zero sessions but the
#      fleet dispatch loop is enabled — the widget must stay visible then)
#
# Mirrors the pattern used by plugin/gnome/test.sh and plugin/plasma/test.sh.
# Scoped to highestClass()'s classes only (not headroomClass's threshold
# bands) since CenciWidget.qml does not render per-agent budget
# headroom at all (out of scope for this widget).

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
STATUS_GO="$DIR/../../internal/frontend/status/status.go"
WIDGET="$DIR/CenciWidget.qml"

# Every quoted class highestClass() returns, minus "none" (which means hidden).
classes=$(sed -n '/^func highestClass/,/^}/p' "$STATUS_GO" \
    | grep -oE 'return "[a-z-]+"' | sed -E 's/return "([a-z-]+)"/\1/' | sort -u | grep -v '^none$')

if [ -z "$classes" ]; then
    echo "FAIL - could not extract classes from highestClass() in $STATUS_GO"
    exit 1
fi

fail=0
for c in $classes; do
    if grep -qE "case \"${c}\"" "$WIDGET"; then
        echo "ok   - CenciWidget.qml handles class '$c'"
    else
        echo "FAIL - class '$c' not handled in CenciWidget.qml"
        fail=1
    fi
done

echo

# Hide/show is gated on `alt`, not `class`. The widget must read `alt` from
# the poll JSON and derive hasOutput from it, not from cssClass alone.
if grep -qE 'cssAlt\s*=\s*j\["alt"\]' "$WIDGET"; then
    echo "ok   - CenciWidget.qml reads the alt field from poll JSON"
else
    echo "FAIL - CenciWidget.qml does not read the alt field from poll JSON"
    fail=1
fi

if grep -qE 'hasOutput\s*=\s*root\.cssAlt\s*!==\s*"none"' "$WIDGET"; then
    echo "ok   - CenciWidget.qml derives hasOutput from cssAlt (not cssClass)"
else
    echo "FAIL - CenciWidget.qml does not gate hasOutput on cssAlt"
    fail=1
fi

if grep -qE 'hasOutput\s*=\s*root\.cssClass\s*!==\s*"none"' "$WIDGET"; then
    echo "FAIL - CenciWidget.qml still gates hasOutput on cssClass (dispatch-only would be hidden)"
    fail=1
else
    echo "ok   - CenciWidget.qml does not gate hasOutput on cssClass"
fi

if command -v node >/dev/null 2>&1; then
    node "$DIR/../../internal/frontend/status/testdata/session-count.mjs" "$WIDGET" || fail=1
else
    echo "SKIP - Node unavailable for QML session count tests"
fi

echo
if [ "$fail" -eq 0 ]; then
    echo "PASS"
else
    echo "FAIL"
fi
exit $fail
