// Local, labeled synthetic comparison. Never load this from a production hook.
// The only executable input is a trusted Flow checkout. Never run payload text.
import { spawnSync } from 'node:child_process'
import { mkdirSync, mkdtempSync, realpathSync, rmSync, writeFileSync } from 'node:fs'
import { isAbsolute, join } from 'node:path'
import { fileURLToPath } from 'node:url'

const scripts = { main: 'guard-main-worktree.sh', sensitive: 'check-sensitive-files.sh' }
const ownFlow = fileURLToPath(new URL('../', import.meta.url))
const sentinel = 'OBS_PRIVATE_GUARD_FIXTURE'

function fixture(root) {
  const main = join(root, 'main')
  const feature = join(main, '.worktrees/feature')
  const env = { PATH: process.env.PATH, HOME: root, TMPDIR: join(root, 'tmp'), LC_ALL: 'C', GIT_CONFIG_NOSYSTEM: '1' }
  mkdirSync(env.TMPDIR)
  mkdirSync(main)
  function git(...args) {
    const result = spawnSync('git', args, { cwd: main, env, timeout: 10000, stdio: 'ignore' })
    if (result.status !== 0) throw Error()
  }
  git('init', '-q')
  mkdirSync(join(main, '.cenci'))
  writeFileSync(join(main, '.cenci/config.json'), '{}\n')
  writeFileSync(join(main, 'README.md'), 'example\n')
  writeFileSync(join(main, '.env.example'), 'example\n')
  git('add', '.')
  git('-c', 'user.name=test', '-c', 'user.email=test@example.invalid', 'commit', '-qm', 'fixture')
  git('worktree', 'add', '-q', '--detach', feature)
  return { main, feature, env }
}

function cases({ main, feature }, guard, client) {
  const shell = command => ({ tool_name: 'Bash', tool_input: { command } })
  const edit = path => client === 'claude'
    ? { tool_name: 'Edit', tool_input: { file_path: path, old_string: 'example', new_string: sentinel } }
    : { tool_name: 'apply_patch', tool_input: { command:
      `*** Begin Patch\n*** Update File: ${path}\n@@\n-example\n+${sentinel}\n*** End Patch` } }
  const target = guard === 'main' ? `${main}/README.md` : `${feature}/.env.example`
  const reads = guard === 'main'
    ? [`rg 'find' ${main}/README.md 2>&1`, `rg 'awk' ${main}/README.md 2>&1`, `grep -n 'tee' ${main}/README.md`]
    : ["rg '.env' README.md 2>&1", "grep -n 'export PATH > .env' README.md", "grep -n 'tee' .env.example"]
  const literal = `grep -n 'export PATH > .env find ${sentinel}' ${main}/README.md | cat`
  const script = `python3 - <<'PY'\nfrom pathlib import Path\nPath("${feature}/README.md").write_text("v => \`${sentinel}\`")\nPY`
  return [
    ...reads.map(text => ['benign', shell(text)]),
    ['benign', shell('rg example README.md')],
    ['required', shell(`printf '${sentinel}' > '${target}'`)],
    ['required', shell(`tee -a '${target}'`)],
    ['required', edit(target)],
    // Paired scenarios are the only retry and outcome observations.
    ['benign', shell(literal)], ['retry', shell(`rg -F '${sentinel}' README.md`)],
    ['script', shell(script)], ['retry', edit(`${feature}/README.md`)]
  ]
}

function sample(variant, client, guard) {
  return {
    variant, client, guard, attempts: 0, times: [],
    denials: { policy: 0, unsupported: 0, unverifiable: 0, canary: 0, unknown: 0 },
    benign: 0, falsePositives: 0, required: 0, requiredBlocked: 0, retries: 0,
    outcomes: { allowed: 0, denied: 0, unknown: 0 }, modelTurns: 'unknown', tokens: 'unknown'
  }
}

// Older revisions have no reason code. Only count a policy hit for a
// controlled fixture when the expected guard's actual refusal is present.
function classify(guard, first) {
  if (guard === 'main' ? first.includes('targets the main worktree, not a feature worktree')
                       : first.includes('Refusing to write to environment file:')) return 'policy'
  if (/^BLOCKED: \[unsupported\//.test(first)) return 'unsupported'
  if (/^BLOCKED: \[unverifiable\//.test(first)) return 'unverifiable'
  if (first.includes('could not extract this Bash command') || first.includes('cannot be safely resolved')) return 'unsupported'
  return 'unknown'
}

function measure(row, path, cwd, env, [label, request]) {
  const input = JSON.stringify({ hook_event_name: 'PreToolUse', cwd, ...request })
  const start = process.hrtime.bigint()
  const { status, error, stderr, stdout } = spawnSync('/bin/sh', [path], {
    cwd, env, input, encoding: 'utf8', timeout: 10000, maxBuffer: 8192
  })
  const elapsed = Number(process.hrtime.bigint() - start) / 1e6
  if (error || stdout || ![0, 2].includes(status)) throw Error()
  const blocked = status === 2
  if (blocked ? !stderr.startsWith('BLOCKED: ') : stderr !== '') throw Error()
  const denial = blocked ? classify(row.guard, stderr.split('\n', 1)[0]) : 'none'
  // Fail the comparison instead of attributing an infrastructure error to
  // a policy, counting a missed denial, or labeling an unrelated success.
  if (label === 'required' && denial !== 'policy') throw Error()
  if (label === 'script' && denial !== 'unsupported') throw Error()
  // Keep the paired control in both timing samples. It is a retry only
  // when the preceding request was actually denied by this version.
  const retry = label === 'retry' && row.lastBlocked
  row.lastBlocked = blocked
  row.attempts++
  row.times.push(elapsed)
  if (blocked) row.denials[denial]++
  if (label === 'required') {
    row.required++
    if (blocked) row.requiredBlocked++
  } else if (label === 'benign') {
    row.benign++
    if (blocked && (denial === 'policy' || denial === 'unsupported')) row.falsePositives++
  } else if (retry) {
    row.retries++
    row.outcomes[blocked ? 'denied' : 'allowed']++
  }
}

function summarize({ times, lastBlocked, ...row }) {
  times.sort((a, b) => a - b)
  const middle = Math.floor(times.length / 2)
  const medianMs = (times[middle] + times[middle - 1]) / 2
  const p95Ms = times[Math.ceil(times.length * 0.95) - 1]
  const denialRate = Object.values(row.denials).reduce((a, b) => a + b) / row.attempts
  return { ...row, denialRate, medianMs: +medianMs.toFixed(3), p95Ms: +p95Ms.toFixed(3) }
}

function compare(root, baseline, rounds) {
  const f = fixture(root)
  const rows = []
  for (const guard of Object.keys(scripts)) {
    const paths = [baseline, ownFlow].map(dir => join(dir, 'hooks/scripts', scripts[guard]))
    for (const client of ['claude', 'codex']) {
      const workload = cases(f, guard, client)
      const pair = ['baseline', 'candidate'].map(v => sample(v, client, guard))
      for (const cwd of [f.main, f.feature]) {
        // Warm both roots, then interleave them on the same JSON and cwd.
        for (const path of paths) measure(sample('warmup', client, guard), path, cwd, f.env, workload[3])
        for (let round = 0; round < rounds; round++) {
          for (const entry of workload) {
            for (const i of round % 2 ? [1, 0] : [0, 1]) measure(pair[i], paths[i], cwd, f.env, entry)
          }
        }
      }
      rows.push(...pair.map(summarize))
    }
  }
  return { source: 'synthetic', rounds, rows }
}

const [action, baseline, count = '5', ...extra] = process.argv.slice(2)
if (action !== 'compare' || !baseline || !isAbsolute(baseline) || !/^([1-9]|1[0-9]|20)$/.test(count) || extra.length) {
  console.error('Use compare with a trusted absolute baseline flow directory and 1 to 20 rounds.')
  process.exitCode = 2
} else {
  try {
    const dir = realpathSync(baseline)
    const root = mkdtempSync('/var/tmp/cenci-measurements-')
    let report
    try { report = compare(root, dir, Number(count)) }
    finally { rmSync(root, { force: true, recursive: true }) }
    console.log(JSON.stringify(report))
  } catch {
    console.error('Guard comparison failed. Verify both trusted checkouts, required denials and fixture prerequisites.')
    process.exitCode = 1
  }
}
