// Bind the Core-owned fields and process incarnation, as in watch's
// refinerun host probes. A terminal name or mutable label alone never suffices.
import fs from 'node:fs';
import path from 'node:path';
import { createHash } from 'node:crypto';
import { setTimeout as sleep } from 'node:timers/promises';
import { delegatedPickup, invocationStatus, registerInvocation } from './invocation.mjs';
import { command, createRecord, delegatedHeader, fingerprint, nonce, plans, readRecord, refinementGrant, requireValid } from '../../../codex/handoff.mjs';

export function coreEnv(literal = false) {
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
    // Core 0.1.20 wraps inter-terminal messages in <hc>. Only the audited
    // literal path below may use the protocol's local framing. Never use
    // this for answers, Claude workflows or general Core calls.
    if (literal) delete env.HC_TERMINAL_ID;
  }
  return env;
}

export function core(...args) {
  return runCore(args);
}

function runCore(args, literal = false) {
  // The first row's padding identifies the indentation of a wrapped draft.
  return command('herdr-core', args, undefined, coreEnv(literal), { trim: args[0] !== 'read' });
}

export function actor() {
  const terminal = process.env.HC_TERMINAL_ID || null;
  const session = process.env.CODEX_THREAD_ID || process.env.CLAUDE_CODE_SESSION_ID;
  return { role: 'coordinator', terminal, session: !terminal && session ? fingerprint(session) : undefined };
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

function snapshot(r, stage, target, detail) {
  const name = terminalName(r);
  requireValid(['refine', 'implement', ...prStages].includes(stage));
  requireValid(target === name || /^t[a-z0-9]+$/.test(target));
  const { address, state, pid, created_ms: created, name: actual, status, status_ms: changed, turn = 0, records = {} } =
    detail ?? lookup(target);
  requireValid(/^t[a-z0-9]+$/.test(address) && (target === name || address === target) && name === actual);
  requireValid(state === 'live' && Number.isSafeInteger(created) && created > 0);
  const { parent, start } = hostProcess(pid);
  const instance = parent + ':' + hostProcess(parent).start;
  const record = { id: r.id, stage, run: r.run, name, address, pid, created, start, instance };
  return { record, status, changed, turn, records };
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

// A lost Core launch response can precede saveTerminal. The independent
// post-audit worker registration must already bind this exact incarnation.
export function reclaim(main, r, stage, milestone, reservation) {
  const receipt = reservation && readRecord(path.join(plans(main), '.reservation-' + reservation));
  if (reservation) requireValid(receipt);
  const rec = receipt ? receipt.record : inspect(r, stage, terminalName(r));
  requireValid(rec.id === r.id && rec.run === r.run && rec.stage === stage && rec.name === terminalName(r));
  const handle = handleFor(rec);
  const file = recordPath(main, handle);
  const ready = readRecord(file + '.ready');
  requireValid(/^[a-f0-9]{64}$/.test(ready?.fingerprint));
  const workerFile = path.join(plans(main), '.worker-' + ready.fingerprint);
  const registration = readRecord(workerFile);
  const client = stage === 'refine' ? r.refiner : r.implementer;
  requireValid(registration?.run === r.run && registration.id === r.id &&
    registration.stage === stage && registration.agent === client && registration.invocation === ready.invocation);
  if (receipt) requireValid(receipt.fingerprint === ready.fingerprint &&
    registration.milestone === milestone && registration.reservation === reservation);
  else requireValid(!registration.milestone);
  if (!readRecord(file)) saveTerminal(main, rec);
  if (receipt && lookup(rec.address).state === 'finished') finished(main,r,handle);
  else requireValid(channel(main, r, stage, client, handle)?.ready.fingerprint === ready.fingerprint);
  if (!receipt) {
    const file = workerFile + '.adoption';
    const adoption = { milestone, registration:fingerprint(JSON.stringify(registration)) };
    if (!readRecord(file)) createRecord(file, adoption);
    requireValid(JSON.stringify(readRecord(file)) === JSON.stringify(adoption));
  }
  return handle;
}

export function recover(main, r, stage) {
  const handle = handleFor(inspect(r, stage, terminalName(r)));
  loadTerminal(main, r.id, handle);
  return handle;
}

// The terminal can exist before open.sh has audited and selected a client.
// Only its post-audit registration makes that incarnation eligible for input.
export function registerTerminal(main, r, stage, fingerprint, access, invocation, scope) {
  const rec = inspect(r, stage, process.env.HC_TERMINAL_ID);
  const handle = handleFor(rec);
  const prompt = invocation && registerInvocation(main, r, stage, access, invocation, handle, fingerprint);
  if (scope) createRecord(path.join(plans(main), '.reservation-' + scope.reservation), { record:rec, fingerprint });
  createRecord(recordPath(main, handle) + '.ready', { fingerprint, delivery: prompt ? 2 : 1, invocation });
  return prompt;
}

function verifyExit(rec, t) {
  requireValid(t.address === rec.address && t.name === rec.name
    && t.created_ms === rec.created && t.state === 'finished');
}

export function finished(main, r, handle) {
  const rec = loadTerminal(main, r.id, handle);
  requireValid(r.run === rec.run && /^t[a-z0-9]+$/.test(rec.address));
  verifyExit(rec, lookup(rec.address));
  return 'finished';
}

// A Core status is a hint to inspect this worker, never proof of pickup,
// workflow completion or authority to send input. No screen data is needed.
export function workerAttention(r, rec, detail) {
  requireValid(rec.run === r.run && rec.name === terminalName(r) && /^t[a-z0-9]+$/.test(rec.address));
  const tab = detail ?? lookup(rec.address);
  if (tab.state === 'finished') {
    verifyExit(rec, tab);
    return 'handoff';
  }
  const { record, status, records } = snapshot(r, rec.stage, rec.address, tab);
  requireValid(handleFor(record) === handleFor(rec));
  const client = rec.stage === 'refine' ? r.refiner : r.implementer;
  if (status?.app) requireValid(status.app === client || (client === 'claude' && status.app === 'claude-code'));
  requireValid(records && typeof records === 'object' && !Array.isArray(records));
  const helpers = Object.values(records);
  if (status?.state === 'blocked' || helpers.some(h => h?.state === 'blocked')) return 'question';
  if (status?.state === 'done') return 'question';
  if (status?.state === 'working' && helpers.every(h => ['idle','done','working'].includes(h?.state))) return null;
  return 'inspect';
}

// A Core terminal can be live before the audit or client has started. Keep
// changing activity out of its identity and never infer delivery from idle.
export function channel(main, r, stage, client, handle) {
  const rec = loadTerminal(main, r.id, handle);
  const file = recordPath(main, handle);
  const ready = readRecord(file + '.ready');
  const { record, status, changed, turn, records } = snapshot(r, stage, rec.address);
  requireValid(handleFor(record) === handle && Number.isSafeInteger(turn) && turn >= 0);
  if (!ready) return null;
  const { fingerprint } = ready;
  requireValid(/^[a-f0-9]{64}$/.test(fingerprint));
  const registration = readRecord(path.join(plans(main), '.worker-' + fingerprint));
  requireValid(registration.id === r.id && registration.run === r.run
    && registration.agent === client && registration.stage === stage
    && registration.invocation === ready.invocation);
  if (status?.app) requireValid(status.app === client || (client === 'claude' && status.app === 'claude-code'));
  return { address: rec.address, ready, status, changed, turn, records, attempt: file + '.dispatch' };
}

export function delivery(main, r, stage, client, handle) {
  const live = channel(main, r, stage, client, handle);
  if (!live) return 'waiting';
  const { ready, status, turn, attempt } = live;
  if (ready.delivery === 2) return invocationStatus(main, r, stage, handle, ready);
  // Older helpers did not record sends. A missing receipt on those workers
  // says nothing about whether the original workflow was delivered.
  if (ready.delivery !== 1) return 'unconfirmed';
  const sent = readRecord(attempt);
  if (!sent) return status?.app && status.state === 'idle' ? 'unsent' : 'waiting';
  requireValid(sent.fingerprint === ready.fingerprint && Number.isSafeInteger(sent.turn)
    && sent.turn >= 0 && turn >= sent.turn);
  if (delegatedPickup(attempt, sent)) return 'picked-up';
  if (turn > sent.turn) return 'turn-advanced';
  return status?.state === 'working' ? 'working' : 'unconfirmed';
}

// A release is the worker's explicit surrender of an interactive session.
// Core 0.1.20 only supports an atomic status filter for idle and working.
// Keep its normal draft and dialog protections. No arbitrary text or keys.
export async function release(main, r, stage, handle) {
  const inspect = () => channel(main, r, stage, 'claude', handle);
  const live = inspect();
  requireValid(live && live.turn > 0 && live.address !== process.env.HC_TERMINAL_ID &&
    Number.isSafeInteger(live.changed));
  tabArgs();
  function verifyTurn(current) {
    requireValid(current?.status?.state === 'done' && current.status.app === 'claude-code' &&
      !current.status.kind && current.turn === live.turn && current.changed === live.changed &&
      current.ready.fingerprint === live.ready.fingerprint &&
      current.records && !Array.isArray(current.records) && typeof current.records === 'object' &&
      Object.values(current.records).every(item => ['done','idle'].includes(item?.state)));
  }
  verifyTurn(live);
  const file = path.join(plans(main), '.question-' + live.ready.fingerprint);
  function canAwaitStop(record) {
    if (record === null || (record.closed === true && Object.keys(record).length === 1)) return true;
    if (typeof record.question !== 'string' || typeof record.id !== 'string' || !/^[a-f0-9]{32}$/.test(record.id) ||
        record.launch !== live.ready.fingerprint || record.run !== r.run || record.stage !== stage) return false;
    const answer = readRecord(file + '.' + record.id + '.answer');
    return answer?.actor === 'coordinator' && Number.isSafeInteger(answer.turn) &&
      answer.turn > 0 && answer.turn < live.turn;
  }
  let proof = readRecord(file);
  if (canAwaitStop(proof)) {
    // Core can report done before the asynchronous Stop hook replaces the
    // previous inbox. Wait for one change only. Never retry a reservation or send.
    const previous = JSON.stringify(proof);
    for (let i = 0; i < 20; i++) {
      await sleep(100);
      proof = readRecord(file);
      if (JSON.stringify(proof) !== previous) break;
    }
    verifyTurn(inspect());
  }
  requireValid(/^[a-f0-9]{32}$/.test(proof?.release) && proof.launch === live.ready.fingerprint &&
    Math.abs(live.changed - proof.issued) <= 5000 &&
    proof.run === r.run && proof.stage === stage && /^[a-f0-9]{64}$/.test(proof.session));
  if (live.ready.delivery === 2)
    requireValid(['picked-up','rejected'].includes(invocationStatus(main,r,stage,handle,live.ready)));
  function verifyReceipt() {
    requireValid(proof.expires > Date.now() && JSON.stringify(readRecord(file)) === JSON.stringify(proof));
  }
  function blank() {
    const lines = core('read', live.address).trimEnd().split('\n').map(line => line.trim());
    const i = lines.findLastIndex(line => line.startsWith('❯'));
    const marker = lines.lastIndexOf('CENCI-RELEASE', i-1);
    const footer = lines.slice(i+2).filter(Boolean);
    const mode = /^(?:\? for shortcuts|⏸ manual mode on|⏵⏵ (?:don't ask|bypass permissions|accept edits|auto mode) on \(shift\+tab to cycle\))(?:$| · )/;
    requireValid(i > 1 && lines[i] === '❯' && /^─{5,}$/.test(lines[i-1]) && /^─{5,}$/.test(lines[i+1]) &&
      marker >= 0 && lines.slice(marker+1,i-1).every(line => !line ||
        /^[✻✶✳✢✽·✼✷✵✹✺✴✸✦✧❋*] .*\bdone\b/.test(line) || line.endsWith('/effort')) &&
      (!footer.length || (footer.length <= 3 && mode.test(footer.at(-1)) &&
        footer.every(line => !/^(?:\d+[.)]|[❯›])/.test(line)))));
  }
  verifyReceipt();
  blank();
  await sleep(500);
  blank();
  verifyTurn(inspect());
  verifyReceipt();
  createRecord(recordPath(main, handle) + '.exit', { fingerprint:proof.launch, turn:live.turn,
    actor:actor(), command:fingerprint('/exit'), assignment:fingerprint(JSON.stringify(r)), release:proof.release });
  runCore(['send', '--', live.address, '/exit'], true);
  return 'submitted';
}

// Codex can stay done even after receiving focus. The worker explicitly
// yields one reply or release. Screen text alone never opens this path.
function pickedUp(main, handle) {
  const file = recordPath(main, handle) + '.dispatch';
  const sent = readRecord(file);
  requireValid(sent && delegatedPickup(file, sent));
  return sent;
}

export function yieldRefinement(main, r, handle, action) {
  requireValid(['reply','release'].includes(action));
  delegatedHeader(main, r.id, handle);
  const sent = pickedUp(main, handle);
  const token = nonce();
  createRecord(recordPath(main, handle) + '.yield-' + token,
    { action, launch:sent.fingerprint, issued:Date.now() });
  return 'CENCI-' + action.toUpperCase() + ' ' + token;
}

function codexPrompt(screen, marker) {
  const lines = screen.trimEnd().split('\n').map(line => line.trim());
  const i = lines.findLastIndex(line => line.startsWith('›'));
  requireValid(i > 0 && ['›','› Ask Codex to do anything'].includes(lines[i]) && !lines[i+1]);
  const before = lines.slice(0,i).filter(Boolean);
  const end = before.findLastIndex(line => line === marker || line === '• ' + marker);
  requireValid(end >= 0);
  // The installed Stop hook can appear between the answer and composer.
  // Accept its exact message even when wrapped across display lines.
  const trail = before.slice(end+1).filter(line => !/^Worked for [\d<smh ]+ • \d+:\d\d(?: [AP]M)?$/.test(line));
  requireValid(!trail.length || trail.join(' ') === '↳ Hook · Capture only specific non-obvious lessons during ' +
    'implementation. Shared guidance belongs in AGENTS.md; otherwise propose the lesson without editing main.');
  const footer = lines.slice(i+1).filter(Boolean);
  if (/^(?:← for agents · )?\? for shortcuts(?: +⚠ \d+ warnings? · f2 to view)?$/.test(footer.at(-1))) footer.pop();
  requireValid(!footer.length || (footer.length === 1 && /^[^›❯]+ · [~/][^›❯]*$/.test(footer[0])));
}

export async function respondRefinement(main, r, handle, token, action, checkActive) {
  requireValid(/^[a-f0-9]{32}$/.test(token));
  const exit = action === 'release';
  const text = exit ? '/exit' : fs.readFileSync(0,'utf8').replace(/\r?\n$/, '');
  if (!exit) requireValid(text.trim() && text.length <= 2048 &&
    !/[\p{Cc}\p{Zl}\p{Zp}]|^\s*[/!$]|cenci:/iu.test(text));
  const file = recordPath(main, handle);
  const request = file + '.yield-' + token;
  const proof = readRecord(request);
  requireValid(proof?.action === action && Number.isSafeInteger(proof.issued));
  function verify() {
    delegatedHeader(main,r.id,handle,true);
    const grant = refinementGrant(main,r,handle);
    const sent = pickedUp(main,handle);
    const live = channel(main,r,'refine','codex',handle);
    requireValid(live?.status?.state === 'done' && live.status.app === 'codex' && !live.status.kind
      && live.address !== process.env.HC_TERMINAL_ID && live.turn > sent.turn
      && live.ready.fingerprint === grant.fingerprint && proof.launch === grant.fingerprint
      && Number.isSafeInteger(live.changed) && live.changed >= proof.issued && live.changed - proof.issued < 120000
      && live.records && typeof live.records === 'object' && !Array.isArray(live.records)
      && Object.values(live.records).every(item => ['done','idle'].includes(item?.state))
      && !readRecord(file + '.exit') && !readRecord(request + '.used')
      && JSON.stringify(readRecord(request)) === JSON.stringify(proof));
    const screen = core('read', live.address);
    codexPrompt(screen, 'CENCI-' + action.toUpperCase() + ' ' + token);
    return { address:live.address, turn:live.turn, changed:live.changed, screen:fingerprint(screen) };
  }
  tabArgs();
  const live = verify();
  await sleep(500);
  checkActive();
  requireValid(JSON.stringify(verify()) === JSON.stringify(live));
  const receipt = { fingerprint:proof.launch, turn:live.turn, actor:actor(), command:fingerprint(text),
    assignment:fingerprint(JSON.stringify(r)), token };
  createRecord(file + '.response-' + live.turn, receipt);
  createRecord(request + '.used', receipt);
  if (exit) createRecord(file + '.exit', receipt);
  runCore(['send', '--', live.address, text], exit);
  return 'submitted';
}

export function send(main, r, stage, client, handle, exit = false, beforeDelegation) {
  // One literal line. No terminal escapes, pasted line breaks, forced sends,
  // human-only persist/apply commands or plain attended Claude implementation.
  const text = exit ? '/exit' : fs.readFileSync(0, 'utf8').replace(/\r?\n$/, '');
  requireValid(text.trim() && text.length <= 2048 && !/[\p{Cc}\p{Zl}\p{Zp}]/u.test(text));
  const workflow = !exit && /^\s*[/!$]|cenci:/i.test(text);
  const delegated = stage === 'refine' && client === 'codex' && text.startsWith('$cenci:refine ');
  let grant;
  if (workflow) {
    // Claude workflow entry requires direct invocation through open.sh.
    requireValid(client === 'codex');
    const planning = ['refine', 'implement', 'address-review'].includes(stage);
    const prefix = planning ? '/plan $cenci:' : '$cenci:';
    const command = delegated ? '$cenci:refine ' + r.id + ' --delegated=' + handle + ' Apply orchestrate L stories.'
      : prefix + stage + ' ' + r.id;
    requireValid(text === command || text.startsWith(command + ' '));
    const args = text.slice(command.length);
    requireValid(!/cenci:|--plan-only|--delegated/i.test(args));
    if (delegated) {
      requireValid(process.cwd() === main);
      grant = refinementGrant(main, r, handle);
      beforeDelegation(grant);
    }
  }
  const live = channel(main, r, stage, client, handle);
  requireValid(live?.status?.state === 'idle' && live.status.app);
  if (grant) requireValid(grant.fingerprint === live.ready.fingerprint);
  if (workflow || exit) {
    if (workflow) requireValid(live.ready.delivery === 1);
    // Revalidate the caller and record attribution in the worker's shared
    // checkout *before* any literal framing. No arbitrary text here.
    tabArgs();
    requireValid(process.env.HC_TERMINAL_ID !== live.address);
    // Reserve once *before* calling Core. A crash or lost response can
    // never turn into a second workflow submission on the same terminal.
    const file = exit ? recordPath(main, handle) + '.exit' : live.attempt;
    createRecord(file, { fingerprint: live.ready.fingerprint, turn: live.turn, actor: actor(),
      command: fingerprint(text), assignment: fingerprint(JSON.stringify(r)) });
    const current = channel(main, r, stage, client, handle);
    requireValid(current?.status?.state === 'idle' && current.status.app === live.status.app
      && current.turn === live.turn && current.ready.fingerprint === live.ready.fingerprint);
  }
  runCore(['send', '--if', 'idle', '--', live.address, text], workflow || exit);
  if (delegated) {
    createRecord(live.attempt + '.delegated', {
      grant: fingerprint(JSON.stringify(grant)),
      fingerprint: live.ready.fingerprint, turn: live.turn, assignment: fingerprint(JSON.stringify(r)),
    });
  }
  return 'submitted';
}
