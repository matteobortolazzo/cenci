// A direct Claude command travels as the sandbox launcher's initial argv.
// Only its fixed controls and the digest travel through Core. Constraints are
// data in the shared checkout, never shell syntax or a second agent argument.
import fs from 'node:fs';
import path from 'node:path';
import { createRecord, delegatedHeader, fingerprint, nonce, plans, readRecord, requireValid }
  from '../../../codex/handoff.mjs';

const hash = value => fingerprint(JSON.stringify(value));
const digest = value => /^[a-f0-9]{64}$/.test(value);
const terminal = (main, handle) => path.join(plans(main), '.terminal-' + handle);
const limit = 64 * 1024;

function requestFile(main, pin) {
  requireValid(digest(pin));
  return path.join(plans(main), '.invocation-' + pin);
}

function splitCommand(text, r, stage) {
  const prefix = '/cenci:' + stage + ' ' + r.id;
  requireValid(text === prefix || text.startsWith(prefix + ' '));
  let command = prefix;
  if (stage === 'implement') {
    const controls = /^ --orchestrated=(?:new|[a-f0-9]{64})(?: --draft-handoff)?(?= |$)/.exec(text.slice(prefix.length));
    requireValid(controls);
    command += controls[0];
  }
  const constraints = text.slice(command.length + 1);
  requireValid(!/[\p{Cc}\p{Cs}\p{Zl}\p{Zp}]|cenci:|--(?:plan-only|delegated|orchestrated|draft-handoff|invocation|unattended)/iu.test(constraints));
  return { command, constraints };
}

function request(main, r, stage, pin) {
  const file = requestFile(main, pin);
  const fd = fs.openSync(file, fs.constants.O_RDONLY | fs.constants.O_NOFOLLOW | fs.constants.O_NONBLOCK);
  try {
    const stat = fs.fstatSync(fd);
    requireValid(stat.isFile() && stat.size <= limit);
    const raw = fs.readFileSync(fd);
    const p = JSON.parse(raw);
    requireValid(fingerprint(raw) === pin && hash(p) === pin && p.assignment === hash(r) && p.stage === stage);
    const parsed = splitCommand(p.command + ' ' + p.constraints, r, stage);
    requireValid(parsed.command === p.command && parsed.constraints === p.constraints);
    return p;
  } finally {
    fs.closeSync(fd);
  }
}

export function resumeDigest(main, r, pin) {
  return request(main, r, 'implement', pin).command.match(/ --orchestrated=([a-f0-9]{64})(?: |$)/)?.[1];
}

export function stageInvocation(main, r, stage, access, actor, previous) {
  let input;
  if (previous) {
    const ready = readRecord(terminal(main, previous) + '.ready');
    requireValid(ready?.delivery === 2 && invocationStatus(main, r, stage, previous, ready) === 'rejected');
    const old = request(main, r, stage, ready.invocation);
    requireValid(old.access === access);
    input = { command: old.command, constraints: old.constraints };
  } else {
    const text = new TextDecoder('utf-8', { fatal: true }).decode(fs.readFileSync(0)).replace(/\r?\n$/, '');
    input = splitCommand(text, r, stage);
  }
  const p = { assignment: hash(r), nonce: nonce(), stage, access, actor, previous, ...input };
  const pin = hash(p);
  const raw = JSON.stringify(p);
  requireValid(Buffer.byteLength(raw) <= limit);
  fs.writeFileSync(requestFile(main, pin), raw, { mode: 0o600, flag: 'wx' });
  request(main, r, stage, pin);
  // The caller reserves the retry only after winning milestone admission.
  if (previous) requireValid(!readRecord(terminal(main, previous) + '.retry'));
  return pin;
}

export function registerInvocation(main, r, stage, access, pin, handle, launch) {
  const p = request(main, r, stage, pin);
  requireValid(p.access === access);
  createRecord(requestFile(main, pin) + '.launch', { handle, launch });
  return p.command + ' --invocation=' + pin;
}

function receipt(main, r, stage, handle, ready) {
  const pin = ready.invocation;
  const p = request(main, r, stage, pin);
  const file = requestFile(main, pin);
  const registration = readRecord(file + '.launch');
  requireValid(ready.delivery === 2 && registration?.handle === handle
    && registration.launch === ready.fingerprint && digest(ready.fingerprint));
  return { file: file + '.outcome', p, evidence: { ...registration, pin } };
}

export function invocationStatus(main, r, stage, handle, ready) {
  const { file, evidence } = receipt(main, r, stage, handle, ready);
  const result = readRecord(file);
  if (!result) return 'unconfirmed';
  requireValid(['picked-up', 'rejected'].includes(result.status)
    && hash(result) === hash({ ...evidence, status: result.status }));
  return result.status;
}

// A worker checking its assignment after startup must still be the same
// launch that entered the workflow. A rejected launch cannot do work.
export function requirePickup(main, r, stage) {
  const launch = fingerprint(process.env.CENCI_LAUNCH_ID);
  const marker = readRecord(path.join(plans(main), '.worker-' + launch));
  if (!Object.hasOwn(marker, 'invocation')) return;
  const pin = marker.invocation;
  const reg = readRecord(requestFile(main, pin) + '.launch');
  requireValid(reg?.launch === launch && /^[a-f0-9]{32}$/.test(reg.handle));
  const ready = readRecord(terminal(main, reg.handle) + '.ready');
  requireValid(ready?.invocation === pin && invocationStatus(main, r, stage, reg.handle, ready) === 'picked-up');
}

// Only the registered sandbox can run this gate, after worker() revalidates
// the assignment. Rejection and pickup compete for the same exclusive file.
export function pickup(main, r, stage, pin, reject) {
  const launch = fingerprint(process.env.CENCI_LAUNCH_ID);
  requireValid(readRecord(path.join(plans(main), '.worker-' + launch))?.invocation === pin);
  const reg = readRecord(requestFile(main, pin) + '.launch');
  requireValid(reg?.launch === launch && /^[a-f0-9]{32}$/.test(reg.handle));
  const ready = readRecord(terminal(main, reg.handle) + '.ready');
  requireValid(ready?.invocation === pin);
  const { file, p, evidence } = receipt(main, r, stage, reg.handle, ready);
  const status = reject ? 'rejected' : 'picked-up';
  createRecord(file, { ...evidence, status });
  return reject ? status : { command: p.command, constraints: p.constraints, actor: p.actor };
}

export function pickupDelegation(main, id, handle) {
  delegatedHeader(main, id, handle);
  const file = terminal(main, handle) + '.dispatch';
  const sent = readRecord(file);
  createRecord(file + '.pickup', { dispatch: hash(sent), launch: fingerprint(process.env.CENCI_LAUNCH_ID) });
  return { status: 'picked-up', actor: sent.actor };
}

export function delegatedPickup(attempt, sent) {
  const result = readRecord(attempt + '.pickup');
  if (!result) return false;
  requireValid(result.dispatch === hash(sent) && result.launch === sent.fingerprint);
  return true;
}
