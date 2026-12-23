// Opt-in local comparison for #1765. Pass an earlier flow/hooks/scripts/
// directory to interleave that revision with the current one.
// Guard commands are JSON data only. Emit aggregate counts and timings only.
import { execFileSync, spawnSync } from 'node:child_process'
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

const revisions = [{ name: 'current', scripts: fileURLToPath(new URL('../hooks/scripts/', import.meta.url)) }]
if (process.argv[2]) revisions.unshift({ name: 'before', scripts: resolve(process.argv[2]) })
const env = { ...process.env }
for (const key of Object.keys(env)) {
  if (key.startsWith('GIT_')) delete env[key]
}
delete env.GREP_OPTIONS
delete env.RIPGREP_CONFIG_PATH
delete env.TMPDIR
delete env.CENCI_CODEX_HOOK_CAPTURE_DIR
const root = mkdtempSync('/var/tmp/guard-search-bench-') // Outside the /tmp allowlist.
const linked = join(root, '.worktrees/topic')
const git = (...args) => execFileSync('git', ['-c', 'core.hooksPath=/dev/null', ...args],
  { cwd: root, env, stdio: 'ignore' })

function measure(guard, reads, pairs, target, policyMarker) {
  const fixtures = []
  for (const cwd of [root, linked]) {
    function add(category, command) {
      const input = JSON.stringify({ cwd, hook_event_name: 'PreToolUse', tool_name: 'Bash',
        tool_input: { command } })
      fixtures.push({ category, cwd, input })
    }
    for (const command of reads) add('read', command)
    for (const command of pairs) add('pair', command)
    add('write', 'printf x > ' + target)
    add('write', 'printf x | tee ' + target)
  }

  const run = ({ category, cwd, input }, { scripts }) => {
    const start = performance.now()
    const { status, stderr } = spawnSync('sh', [join(scripts, guard + '.sh')], {
      input, cwd, env, stdio: ['pipe', 'ignore', 'pipe'], encoding: 'utf8',
    })
    const ms = performance.now() - start
    // Exit 2 can also mean broken infrastructure. A genuine policy denial
    // must carry the policy marker, and ordinary controls must still pass.
    if ((status !== 0 && status !== 2) ||
        (category === 'write' && (status !== 2 || !stderr.includes(policyMarker))) ||
        (category === 'pair' && status !== 0)) {
      throw new Error(guard + ' failed ' + category + ' control')
    }
    return { category, denied: status === 2, ms }
  }
  for (const fixture of fixtures) {
    for (const revision of revisions) run(fixture, revision) // One warm-up per form and location.
  }
  const attempts = Array.from({ length: 20 }, () => fixtures).flat()
  let seed = 1765
  for (let i = attempts.length - 1; i > 0; --i) {
    seed = (1664525 * seed + 1013904223) >>> 0
    const j = Math.floor(seed / 2 ** 32 * (i + 1))
    ;[attempts[i], attempts[j]] = [attempts[j], attempts[i]]
  }
  // Alternate which revision goes first in each pair to limit load bias.
  // Never run two guards concurrently.
  const samples = revisions.map(() => [])
  for (const [i, fixture] of attempts.entries()) {
    for (let j = 0; j < revisions.length; ++j) {
      const index = (i + j) % revisions.length
      samples[index].push(run(fixture, revisions[index]))
    }
  }
  revisions.forEach(({ name }, i) => report(name, guard, samples[i]))
}

function report(revision, guard, results) {
  results.sort((a, b) => a.ms - b.ms)
  function count(category, denied) {
    const rows = results.filter(r => r.category === category)
    return rows.filter(r => r.denied === denied).length + '/' + rows.length
  }
  const n = results.length
  console.log(JSON.stringify({
    revision, guard, attempts: n, readDenials: count('read', true),
    requiredDenials: count('write', true), pairedReadsAllowed: count('pair', false),
    medianMs: +((results[n / 2 - 1].ms + results[n / 2].ms) / 2).toFixed(1),
    p95Ms: +results[Math.ceil(n * 0.95) - 1].ms.toFixed(1),
  }))
}

try {
  git('init', '-q')
  mkdirSync(join(root, '.cenci'))
  writeFileSync(join(root, '.cenci/config.json'), '{}')
  writeFileSync(join(root, 'README.md'), '')
  writeFileSync(join(root, '.env.example'), '')
  git('add', '-f', '.cenci/config.json', 'README.md', '.env.example')
  git('-c', 'user.name=Fixture', '-c', 'user.email=fixture@example.invalid',
    '-c', 'commit.gpgsign=false', 'commit', '-qm', 'fixture')
  git('worktree', 'add', '-q', '--detach', linked)
  measure('check-sensitive-files', [
    "rg '.env' README.md 2>&1", "grep -n 'export PATH > .env' README.md",
    "grep -n 'tee' .env.example", "rg 'example' README.md 2>&1",
  ], ["rg '.env' README.md"], join(root, '.env'), 'Refusing to write')
  const readme = join(root, 'README.md')
  measure('guard-main-worktree', [
    "grep -n 'tee' " + readme, "rg 'find' " + readme + ' 2>&1',
    "rg 'awk' " + readme + ' 2>&1', "rg 'example' " + readme + ' 2>&1',
  ], ["rg 'find' " + readme, "rg 'awk' " + readme], readme, 'targets the main worktree')
} finally {
  rmSync(root, { recursive: true, force: true })
}
