// Compare the installer-owned shape, not the TOML schema or model availability.
// Run in the configured repo root. Never print consumer-supplied instructions.
import { lstatSync, readFileSync } from 'node:fs';
import { createHash } from 'node:crypto';

function present(path, directory) {
  const entry = lstatSync(path, { throwIfNoEntry: false });
  if (!entry) return false;
  if (directory ? !entry.isDirectory() : !entry.isFile()) throw new Error();
  return true;
}

function classify(role) {
  const file = '.codex/agents/' + role + '.toml';
  if (!present('.codex', true) || !present('.codex/agents', true) || !present(file, false)) {
    return 'absent';
  }
  const template = new URL('../templates/codex/agent-roles/' + role + '.toml', import.meta.url);
  const contents = readFileSync(file, 'utf8').replaceAll('\r\n', '\n');
  // Stock unpinned acceptance-reviewer.toml before #1642. Check BEFORE
  // stripping overrides. A pin, even on this old role, must be honored.
  if (role === 'acceptance-reviewer' && createHash('sha256').update(contents).digest('hex') ===
      '9739d12ae9fa4cf35903862b82c8412dd5dee2a109f69a39666e1b5217bdb152') return 'legacy';
  // install-agents.sh inserts overrides between description and instructions.
  const local = contents
    .replace(/^model = "[A-Za-z0-9._-]+"\n/m, '')
    .replace(/^model_reasoning_effort = "[a-z]+"\n/m, '');
  return local === readFileSync(template, 'utf8').replaceAll('\r\n', '\n') ? 'current' : 'different';
}

try {
  const args = process.argv.slice(2);
  if (args.length && (args.length !== 1 || args[0] !== 'acceptance-reviewer')) throw new Error();
  const roles = args.length ? args : ['context-gatherer', 'planner'];
  console.log(roles.map(role => role + '=' + classify(role)).join('\n'));
} catch {
  console.error('Cannot compare Codex roles. Check the installed templates and repository role paths for links or read failures.');
  process.exitCode = 1;
}
