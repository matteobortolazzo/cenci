// Exercise the actual DMS and Plasma poll handlers and bindings without Qt.
import assert from 'node:assert/strict'
import {readFileSync} from 'node:fs'
import {runInNewContext} from 'node:vm'

const source = readFileSync(process.argv[2], 'utf8')
const poll = source.match(/const j = JSON\.parse\(out\)[\s\S]*?(?=\s*\} catch)/)[0]
const count = source.match(/readonly property int sessionCount: (.+)/)[1]
const placeholder = source.match(/visible: (.+)\n\s*text: (?:i18n\()?"No active sessions\."/)[1]
const status = source.match(/function statusOf\(line\) \{[^}]+\}/)[0]
const root = {}

function check(payload, expected, empty = false) {
    const out = JSON.stringify({alt: 'active', ...payload})
    runInNewContext(poll, {root, out})
    root.tooltipLines = root.tooltipText.split('\n').filter(Boolean)
    root.sessionCount = runInNewContext(count, root)
    assert.equal(root.hasOutput, true)
    assert.equal(root.sessionCount, expected)
    assert.equal(runInNewContext(placeholder, {root}), empty)
    return root.tooltipLines.map(line => runInNewContext(status + '\nstatusOf(line)', {line}))
}

const rows = 'Herdr box/t3 - 42-refine (codex) (running)\nHerdr box/t3 - review (codex) helper (need-input)'
assert.deepEqual(check({session_count: 1, tooltip: rows}, 1), ['running', 'need-input'])
assert.deepEqual(check({session_count: 0, tooltip: 'Herdr lab/t3 · stale (unknown)'}, 0), ['unknown'])
check({session_count: 0, tooltip: 'Herdr · no agents'}, 0)
check({session_count: 27, tooltip: 'Herdr · truncated (unknown)'}, 27)
// An owned run's row keeps the status as its last token.
const owned = 'Herdr t3 - 42-implement-d782c874 (claude) · owned implement, waiting for input (need-input)'
assert.deepEqual(check({session_count: 1, tooltip: owned}, 1), ['need-input'])
// An older binary can take over between two polls. Revert to the old count.
check({tooltip: 'work:1 (running)\nwork:2 (done)'}, 2)
check({session_count: '0', tooltip: 'work:1 (running)'}, 1)
check({session_count: -1, tooltip: 'work:1 (running)'}, 1)
check({tooltip: ''}, 0, true)
console.log('ok   - session count, Herdr rows and legacy fallback')
