// Replay Waybar payloads through the desktop poll handlers without a running shell.
import assert from 'node:assert/strict'
import {readFileSync} from 'node:fs'
import {runInNewContext} from 'node:vm'

const read = path => readFileSync(new URL(path, import.meta.url), 'utf8')
const plugin = path => read('../../../../plugin/' + path)

// Keep the real indicator, label updates and menu construction. Stub only Shell APIs.
class Actor {
    constructor(props) { Object.assign(this, {visible: true}, props) }
    _init() {}
    add_child() {}
    add_style_class_name() {}
}
class MenuItem {
    constructor(text) {
        this.label = new Actor({text})
        this._icon = new Actor()
    }
}
const extension = plugin('gnome/extension.js').replace(/^import .*$/gm, '').split('export default')[0]
const indicator = runInNewContext(extension + '\nnew CenciIndicator()', {
    St: {BoxLayout: Actor, Icon: Actor, Label: Actor}, Clutter: {ActorAlign: {}},
    PanelMenu: {Button: Actor}, GObject: {registerClass: cls => cls},
    PopupMenu: {PopupImageMenuItem: MenuItem, PopupMenuItem: MenuItem},
})
indicator._init()
const rows = []
indicator.menu = {
    removeAll() { rows.length = 0 },
    addMenuItem(item) { rows.push(item.label.text) },
}

function qml(path, bar = path) {
    const poll = plugin(path).match(/const j = JSON\.parse\(out\)[\s\S]*?(?=\s*\} catch)/)[0]
    const source = plugin(bar)
    const icons = [...source.matchAll(/(?:NIcon|DankIcon|Kirigami\.Icon) \{([^}]*?root\.iconForClass\(root\.cssClass\)[^}]*)\}/g)]
    const labels = [...source.matchAll(/text: (root\.(?:statusText|text))\n[^}]*?color: (.+)/g)]
    assert.ok(labels.length && labels.length === icons.length, path)
    // Theme constants stand in for the desktop's actual palette.
    const theme = new Proxy({}, {get: (_, name) => name})
    const scope = {Color: theme, Theme: theme, Kirigami: {Theme: theme}}
    const palette = source.match(/function colorForClass\(c\) \{[\s\S]*?\n +\}\n +\}/)[0]
    const colorForClass = runInNewContext('(' + palette + ')', scope)
    const main = {}
    return widget => {
        runInNewContext(poll, {root: main, out: JSON.stringify(widget)})
        const root = {...main, colorForClass}
        if (path !== bar) { // Noctalia's BarWidget reads Main through pluginApi.
            for (const [, name, binding] of source.matchAll(/property (?:bool|string) (cssClass|text|hasHerdr): (.+)/g))
                root[name] = runInNewContext(binding, {pluginApi: {mainInstance: main}})
        }
        assert.equal(root.hasOutput, true, path)
        assert.equal(root.tooltip ?? root.tooltipText, widget.tooltip, path)
        assert.equal(root.cssClass, widget.class, path)
        for (const [, text, color] of labels) {
            assert.equal(runInNewContext(text, {root}), widget.text, path)
            if (widget.herdr) {
                const tint = runInNewContext(color, {root, ...scope})
                assert.equal(tint, colorForClass(widget.class), path)
                assert.equal(/error|negative/i.test(tint), ['failed', 'need-input'].includes(widget.class), path)
            }
        }
        for (const [, icon] of icons) {
            const visible = icon.match(/visible: (.+)/)?.[1] ?? 'true'
            assert.equal(runInNewContext(visible, {root}), !widget.herdr, path + ' decorative icon')
        }
    }
}
const bars = [qml('noctalia/Main.qml', 'noctalia/BarWidget.qml'), qml('dms/CenciWidget.qml'), qml('plasma/contents/ui/main.qml')]

function check(widget) {
    indicator.updateFromJSON(JSON.stringify(widget))
    assert.equal(indicator.visible, true)
    assert.equal(indicator._label.text, widget.text)
    assert.equal(indicator._icon.visible, !widget.herdr, 'GNOME decorative icon')
    if (widget.herdr) {
        assert.ok(indicator._label.style_class.includes('cenci-' + widget.class))
        assert.deepEqual(rows, widget.tooltip.split('\n').filter(Boolean))
    }
    for (const render of bars) render(widget)
}

check({text: 'unknown 1', tooltip: 'Herdr box/t1 (unknown)', class: 'none', alt: 'active', herdr: {}})
check({text: 'Herdr 0 · Local ? 1', tooltip: 'Alert · Ticket #42 (escalated)', class: 'escalated', alt: 'active', herdr: {}})
const fixtures = JSON.parse(read('herdr-widgets.json'))
// Waybar uses the JSON fields directly. Empty and offline views must both stay visible.
assert.equal(fixtures.empty.text, 'Herdr 0')
assert.equal(fixtures.offline.text, 'Herdr offline')
assert.equal(fixtures.peers.text, fixtures.mixed.text)
assert.match(fixtures.peers.tooltip, /lab.*unreachable/)
assert.match(fixtures.peers.tooltip, /desk.*unreachable/)
for (const name of ['mixed', 'peers', 'local', 'blocked', 'offline', 'empty', 'alerts', 'partial', 'mixed']) {
    check(fixtures[name])
}
// Revert to a local-only, older payload after a Core report.
check({text: '⟳', tooltip: 'dispatch: on', class: 'none', alt: 'dispatch-only'})
console.log('ok   - shared Waybar snapshots in GNOME, Noctalia, DMS and Plasma')
