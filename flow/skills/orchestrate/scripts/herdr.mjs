// Bind the Core-owned fields and process incarnation, as in watch's
// refinerun host probes. A terminal name or mutable label alone never suffices.
import fs from 'node:fs';
import path from 'node:path';
import { createHash } from 'node:crypto';
import { command, createRecord, fingerprint, plans, readRecord, requireDelegationPolicy, requireValid } from '../../../codex/handoff.mjs';

export function coreEnv(...args) {
  const env = { ...process.env };
  // A herdr-core call can start Core, which must not keep this run's repository
  // pin. Same rule as WithoutRepoPin in watch/internal/herdr/terminal.go.
  if (env.CENCI_RUN_REPO && env.GH_REPO === env.CENCI_RUN_REPO) delete env.GH_REPO;
  delete env.CENCI_RUN_REPO;
  if (env.HC_TERMINAL_ID) {
    const socket = env.HC_TERMINAL_SOCKET;
    requireValid(/^t[a-z0-9]+$/.test(env.HC_TERMINAL_ID) && socket && path.isAbsolute(socket)
      && (!env.HC_SOCKET || env.HC_SOCKET === socket));
    env.HC_SOCKET = socket;
    // Core prefixes messages from other terminals with <hc from=...>.
    // Keep commands literal for both clients and preserve attribution on answers.
    if (args[0] === 'send' && /^(?:\/|\$cenci:)/.test(args.at(-1))) delete env.HC_TERMINAL_ID;
  }
  return env;
}

export function core(...args) {
  // The first row's padding identifies the indentation of a wrapped draft.
  return command('herdr-core', args, undefined, coreEnv(...args), { trim: args[0] !== 'read' });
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

export class CoreLookupError extends Error {}

function lookup(target) {
  try {
    return JSON.parse(core('get', target, '--json'));
  } catch {
    throw new CoreLookupError();
  }
}

function snapshot(r, stage, target) {
  const name = terminalName(r);
  requireValid(['refine', 'implement', ...prStages].includes(stage));
  requireValid(target === name || /^t[a-z0-9]+$/.test(target));
  const { address, state, pid, created_ms: created, name: actual, status, turn = 0, records = {} } =
    lookup(target);
  requireValid(/^t[a-z0-9]+$/.test(address) && (target === name || address === target) && name === actual);
  requireValid(state === 'live' && Number.isSafeInteger(created) && created > 0);
  const { parent, start } = hostProcess(pid);
  const instance = parent + ':' + hostProcess(parent).start;
  const record = { id: r.id, stage, run: r.run, name, address, pid, created, start, instance };
  return { record, status, turn, records };
}

export function inspect(r, stage, target) {
  return snapshot(r, stage, target).record;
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
  createRecord(recordPath(main, handleFor(rec)) + '.ready', { fingerprint, delivery: 1 });
}

export function finished(main, r, handle) {
  const rec = loadTerminal(main, r.id, handle);
  requireValid(r.run === rec.run && /^t[a-z0-9]+$/.test(rec.address));
  const t = JSON.parse(core('get', rec.address, '--json'));
  requireValid(t.address === rec.address && t.name === rec.name
    && t.created_ms === rec.created && t.state === 'finished');
  return 'finished';
}

// A Core terminal can be live before the audit or client has started. Keep
// changing activity out of its identity and never infer delivery from idle.
export function channel(main, r, stage, client, handle) {
  const rec = loadTerminal(main, r.id, handle);
  const file = recordPath(main, handle);
  const ready = readRecord(file + '.ready');
  const { record, status, turn, records } = snapshot(r, stage, rec.address);
  requireValid(handleFor(record) === handle && Number.isSafeInteger(turn) && turn >= 0);
  if (!ready) return null;
  const { fingerprint } = ready;
  requireValid(/^[a-f0-9]{64}$/.test(fingerprint));
  const registration = readRecord(path.join(plans(main), '.worker-' + fingerprint));
  requireValid(registration.id === r.id && registration.run === r.run
    && registration.agent === client && registration.stage === stage);
  if (status?.app) requireValid(status.app === client || (client === 'claude' && status.app === 'claude-code'));
  return { address: rec.address, ready, status, turn, records, attempt: file + '.dispatch' };
}

export function delivery(main, r, stage, client, handle) {
  const live = channel(main, r, stage, client, handle);
  if (!live) return 'waiting';
  const { ready, status, turn, attempt } = live;
  // Older helpers did not record sends. A missing receipt on those workers
  // says nothing about whether the original workflow was delivered.
  if (ready.delivery !== 1) return 'unconfirmed';
  const sent = readRecord(attempt);
  if (!sent) return status?.app && status.state === 'idle' ? 'unsent' : 'waiting';
  requireValid(sent.fingerprint === ready.fingerprint && Number.isSafeInteger(sent.turn)
    && sent.turn >= 0 && turn >= sent.turn);
  if (turn > sent.turn) return 'turn-advanced';
  return status?.state === 'working' ? 'working' : 'unconfirmed';
}

export function send(main, r, stage, client, handle, exit = false, beforeDelegation) {
  // One literal line. No terminal escapes, pasted line breaks, forced sends,
  // human-only persist/apply commands or plain attended Claude implementation.
  const text = exit ? '/exit' : fs.readFileSync(0, 'utf8').replace(/\r?\n$/, '');
  requireValid(text.trim() && text.length <= 2048 && !/[\p{Cc}\p{Zl}\p{Zp}]/u.test(text));
  const workflow = !exit && /^\s*[/!$]|cenci:/i.test(text);
  const delegated = stage === 'refine' && client === 'codex' && text.startsWith('$cenci:refine ');
  if (workflow) {
    const planning = ['refine', 'implement', 'address-review'].includes(stage);
    const prefix = client === 'codex' ? (planning ? '/plan $cenci:' : '$cenci:') : '/cenci:';
    const command = delegated ? '$cenci:refine ' + r.id + ' --delegated=' + handle + ' Apply orchestrate L stories.'
      : prefix + stage + ' ' + r.id;
    requireValid(text === command || text.startsWith(command + ' '));
    const args = text.slice(command.length);
    requireValid(!/cenci:|--plan-only|--delegated/i.test(args));
    if (delegated) {
      requireValid(process.cwd() === main);
      requireDelegationPolicy(main);
      beforeDelegation();
    }
    if (client === 'claude' && stage === 'implement') {
      requireValid(/^ --orchestrated=(new|[a-f0-9]{64})( |$)/.test(args));
    }
  }
  const live = channel(main, r, stage, client, handle);
  requireValid(live?.status?.state === 'idle' && live.status.app);
  if (workflow) {
    requireValid(live.ready.delivery === 1);
    // Reserve once *before* calling Core. A crash or lost response can
    // never turn into a second workflow submission on the same terminal.
    createRecord(live.attempt, { fingerprint: live.ready.fingerprint, turn: live.turn });
    const current = channel(main, r, stage, client, handle);
    requireValid(current?.status?.state === 'idle' && current.status.app === live.status.app
      && current.turn === live.turn && current.ready.fingerprint === live.ready.fingerprint);
  }
  core('send', '--if', 'idle', '--', live.address, text);
  if (delegated) {
    createRecord(live.attempt + '.delegated', {
      fingerprint: live.ready.fingerprint, turn: live.turn, assignment: fingerprint(JSON.stringify(r)),
    });
  }
  return 'submitted';
}
