// Bind the Core-owned fields and process incarnation, as in watch's
// refinerun host probes. A terminal name or mutable label alone never suffices.
import fs from 'node:fs';
import path from 'node:path';
import { createHash } from 'node:crypto';
import { command, createRecord, plans, readRecord, requireValid } from '../../../codex/handoff.mjs';

export function core(...args) {
  const env = { ...process.env };
  if (env.HC_TERMINAL_ID) {
    const socket = env.HC_TERMINAL_SOCKET;
    requireValid(/^t[a-z0-9]+$/.test(env.HC_TERMINAL_ID) && socket && path.isAbsolute(socket)
      && (!env.HC_SOCKET || env.HC_SOCKET === socket));
    env.HC_SOCKET = socket;
    // Core prefixes messages from other terminals with <hc from=...>.
    // Only slash commands need to start at column one. Keep attribution on answers.
    if (args[0] === 'send' && args.at(-1).startsWith('/')) delete env.HC_TERMINAL_ID;
  }
  return command('herdr-core', args, undefined, env);
}

export function tabArgs() {
  const caller = process.env.HC_TERMINAL_ID;
  if (!caller) return [];
  const terminal = JSON.parse(core('get', caller, '--json'));
  requireValid(terminal.address === caller && terminal.state === 'live');
  // Match watch/internal/herdr.ValidSpace. Placement never proves ownership.
  const space = terminal.labels?.['herdr.space'];
  if (typeof space !== 'string' || !space.trim() || Buffer.byteLength(space) > 256
      || /[\p{Cc}\p{Cs}]/u.test(space)) return [];
  return ['--label', 'herdr.space=' + space];
}
export const prStages = ['address-review', 'review', 'ci-repair', 'merge-repair'];
export const terminalName = r => 'cenci-' + r.run.slice(0, 20);
const recordPath = (main, handle) => path.join(plans(main), '.terminal-' + handle);
const handleFor = rec => createHash('sha256').update(JSON.stringify(rec)).digest('hex').slice(0, 32);

function hostProcess(pid) {
  requireValid(Number.isSafeInteger(pid) && pid > 0);
  if (process.platform === 'linux') {
    const stat = fs.readFileSync('/proc/' + pid + '/stat', 'utf8');
    // comm can contain spaces and closing parentheses. Fields 3, 4 and 22
    // are the state, parent PID and start ticks.
    const fields = stat.slice(stat.lastIndexOf(') ') + 2).split(' ');
    requireValid(/^[A-WY]$/.test(fields[0]) && /^\d+$/.test(fields[19]));
    const boot = fs.readFileSync('/proc/sys/kernel/random/boot_id', 'utf8').trim();
    requireValid(/^[a-f0-9-]{36}$/.test(boot));
    return { parent: Number(fields[1]), start: fields[19] + '@' + boot };
  }
  requireValid(process.platform === 'darwin');
  const ps = command('/bin/ps', ['-p', String(pid), '-o', 'ppid=,state=,lstart=']);
  const match = /^(\d+)\s+([^\s]+)\s+(.+)$/.exec(ps);
  requireValid(match && !/^[XZ]/.test(match[2]));
  return { parent: Number(match[1]), start: match[3] };
}

export function inspect(r, stage, target) {
  const name = terminalName(r);
  requireValid(['refine', 'implement', ...prStages].includes(stage));
  requireValid(target === name || /^t[a-z0-9]+$/.test(target));
  const { address, state, pid, created_ms: created, name: actual } = JSON.parse(core('get', target, '--json'));
  requireValid(/^t[a-z0-9]+$/.test(address) && (target === name || address === target) && name === actual);
  requireValid(state === 'live' && Number.isSafeInteger(created) && created > 0);
  const { parent, start } = hostProcess(pid);
  const instance = parent + ':' + hostProcess(parent).start;
  return { id: r.id, stage, run: r.run, name, address, pid, created, start, instance };
}

export function saveTerminal(main, rec) {
  const handle = handleFor(rec);
  createRecord(recordPath(main, handle), rec);
  return handle;
}

export function loadTerminal(main, id, handle) {
  requireValid(!process.env.CENCI_SANDBOX && /^[a-f0-9]{32}$/.test(handle));
  const rec = readRecord(recordPath(main, handle));
  requireValid(rec && rec.id === id && handleFor(rec) === handle);
  return rec;
}

export function recover(main, r, stage) {
  const handle = handleFor(inspect(r, stage, terminalName(r)));
  loadTerminal(main, r.id, handle);
  return handle;
}

// The terminal can exist before open.sh has audited and selected a client.
// Only its post-audit registration makes that incarnation eligible for input.
export function registerTerminal(main, r, stage, fingerprint) {
  const rec = inspect(r, stage, process.env.HC_TERMINAL_ID);
  createRecord(recordPath(main, handleFor(rec)) + '.ready', { fingerprint });
}

export function finished(main, r, handle) {
  const rec = loadTerminal(main, r.id, handle);
  requireValid(r.run === rec.run && /^t[a-z0-9]+$/.test(rec.address));
  const t = JSON.parse(core('get', rec.address, '--json'));
  requireValid(t.address === rec.address && t.name === rec.name
    && t.created_ms === rec.created && t.state === 'finished');
  return 'finished';
}

export function registered(main, r, stage, client, handle) {
  const rec = loadTerminal(main, r.id, handle);
  requireValid(rec.run === r.run && rec.stage === stage);
  const { fingerprint } = readRecord(recordPath(main, handle) + '.ready');
  requireValid(/^[a-f0-9]{64}$/.test(fingerprint));
  const registration = readRecord(path.join(plans(main), '.worker-' + fingerprint));
  requireValid(registration.id === r.id && registration.run === r.run
    && registration.agent === client && registration.stage === stage);
  return rec;
}

export function send(main, r, stage, client, handle, exit = false) {
  const rec = registered(main, r, stage, client, handle);
  // One literal line. No terminal escapes, pasted line breaks, forced sends,
  // human-only persist/apply commands or plain attended Claude implementation.
  const text = exit ? '/exit' : fs.readFileSync(0, 'utf8').replace(/\r?\n$/, '');
  requireValid(text.trim() && text.length <= 2048 && !/[\p{Cc}\p{Zl}\p{Zp}]/u.test(text));
  if (!exit && /^\s*[/!$]|cenci:/i.test(text)) {
    const planning = ['refine', 'implement', 'address-review'].includes(stage);
    const prefix = client === 'codex' ? (planning ? '/plan $cenci:' : '$cenci:') : '/cenci:';
    const command = prefix + stage + ' ' + r.id;
    requireValid(text === command || text.startsWith(command + ' '));
    const args = text.slice(command.length);
    requireValid(!/cenci:|--plan-only/i.test(args));
    if (client === 'claude' && stage === 'implement') {
      requireValid(/^ --orchestrated=(new|[a-f0-9]{64})( |$)/.test(args));
    }
  }
  requireValid(handleFor(inspect(r, stage, rec.address)) === handle);
  core('send', '--if', 'idle', '--', rec.address, text);
  return 'submitted';
}
