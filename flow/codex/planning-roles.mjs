// Compare the installer-owned shape, not the TOML schema or model availability.
// Run in the configured repo root. Never print consumer-supplied instructions.
import { lstatSync, readFileSync } from 'node:fs';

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
  // install-agents.sh inserts overrides between description and instructions.
  const local = readFileSync(file, 'utf8').replaceAll('\r\n', '\n')
    .replace(/^model = "[A-Za-z0-9._-]+"\n/m, '')
    .replace(/^model_reasoning_effort = "[a-z]+"\n/m, '');
  return local === readFileSync(template, 'utf8').replaceAll('\r\n', '\n') ? 'current' : 'different';
}

try {
  const roles = ['context-gatherer', 'planner'];
  console.log(roles.map(role => role + '=' + classify(role)).join('\n'));
} catch {
  console.error('Cannot compare planning roles. Check the installed templates and repository role paths for links or read failures.');
  process.exitCode = 1;
}
