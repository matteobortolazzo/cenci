// The proposal, approved attachment and digest-covered artifact use the same
// literal line. No field in a plan can override the coordinator's assignment.
import fs from 'node:fs';
import path from 'node:path';
import { execFileSync } from 'node:child_process';
import { createHash, randomBytes } from 'node:crypto';

export function requireValid(condition) {
  if (!condition) throw new Error('invalid handoff');
}

export function command(bin, args, cwd, env = process.env, { trim = true } = {}) {
  const output = execFileSync(bin, args, {
    cwd, env, stdio: ['ignore', 'pipe', 'ignore'], encoding: 'utf8',
    timeout: 10000, maxBuffer: 1024 * 1024,
  });
  return trim ? output.trim() : output;
}

function origin(main) {
  const url = command('git', ['remote', 'get-url', 'origin'], main);
  const match = /^(?:https:\/\/github\.com\/|git@github\.com:|ssh:\/\/git@github\.com\/)([\w-]+\/[\w.-]+?)(?:\.git)?$/i.exec(url);
  requireValid(match && !match[1].includes('..') && !match[1].endsWith('/.'));
  return match[1].toLowerCase();
}

export const agent = value => ['claude', 'codex'].includes(value);
export const ticket = id => typeof id === 'string' && /^[1-9]\d{0,14}$/.test(id);
export const nonce = () => randomBytes(16).toString('hex');
export const fingerprint = value => createHash('sha256').update(value).digest('hex');

export function plans(main, create = false) {
  const dir = path.join(main, '.plans');
  if (create && !fs.lstatSync(dir, { throwIfNoEntry: false })) fs.mkdirSync(dir, { mode: 0o700 });
  const stat = fs.lstatSync(dir, { throwIfNoEntry: false });
  requireValid(!stat || stat.isDirectory());
  return dir;
}

export function readRecord(file) {
  const stat = fs.lstatSync(file, { throwIfNoEntry: false });
  if (!stat) return null;
  requireValid(stat.isFile() && stat.size <= 4096);
  const raw = fs.readFileSync(file, 'utf8');
  const data = JSON.parse(raw);
  requireValid(data && JSON.stringify(data) === raw);
  return data;
}

export function createRecord(file, value) {
  fs.writeFileSync(file, JSON.stringify(value), { flag: 'wx', mode: 0o600 });
  requireValid(JSON.stringify(readRecord(file)) === JSON.stringify(value));
}

function validate(r, main, id) {
  requireValid(r.id === id && r.repo === origin(main) && /^[a-f0-9]{32}$/.test(r.run)
    && ['refine', 'implement', 'refine-only', 'address-review'].includes(r.first)
    && agent(r.refiner) && agent(r.implementer) && Object.keys(r).length === 6);
  return r;
}

export function assignment(main, id, kind = 'issue', required = true) {
  requireValid(ticket(id) && ['issue', 'pr'].includes(kind));
  const r = readRecord(path.join(plans(main), '.orchestrate-' + kind + '-' + id + '.json'));
  if (!required && !r) return null;
  requireValid(r && (r.first === 'address-review') === (kind === 'pr'));
  return validate(r, main, id);
}

export function bind(main, id, first, refiner, implementer) {
  const kind = first === 'address-review' ? 'pr' : 'issue';
  const existing = assignment(main, id, kind, false);
  const r = validate({ id, first, refiner, implementer, repo: origin(main), run: existing?.run ?? nonce() }, main, id);
  if (existing) requireValid(JSON.stringify(existing) === JSON.stringify(r));
  else createRecord(path.join(plans(main, true), '.orchestrate-' + kind + '-' + id + '.json'), r);
  return r;
}

export class BoundLaunchError extends Error {
  constructor() {
    super('orchestrate: target is bound. Recover or launch through the coordinator using route.mjs, never cenci run.');
  }
}

export function checkLaunch(main, r, stage, client) {
  const launch = process.env.CENCI_LAUNCH_ID;
  const marker = launch && readRecord(path.join(plans(main), '.worker-' + fingerprint(launch)));
  if (r && !marker) throw new BoundLaunchError();
  if (marker || r) {
    // A matching assignment on the host is not a worker launch. Standalone
    // sessions (no binding and no registered launch) still work on either side.
    requireValid(process.env.CENCI_SANDBOX === '1' && /^[a-f0-9]{32}$/.test(launch));
    requireValid(r && marker && marker.stage === stage && marker.agent === client
      && marker.id === r.id && marker.run === r.run);
    const adoption = readRecord(path.join(plans(main), '.worker-' + fingerprint(launch) + '.adoption'));
    if (adoption) requireValid(!marker.milestone && adoption.registration === fingerprint(JSON.stringify(marker)));
    const milestone = adoption ? adoption.milestone : marker.milestone;
    if (adoption || milestone !== undefined) {
      requireValid(/^[a-f0-9]{32}$/.test(milestone)
        && !readRecord(path.join(plans(main), '.milestone-stopped-' + milestone)));
    }
  }
}

// Only an explicit repository opt-in permits skipping the attended handoff.
// The ordinary refinement policy's missing-key default is not delegation.
export function requireDelegationPolicy(main) {
  const dir = path.join(main, '.cenci');
  requireValid(fs.lstatSync(dir).isDirectory());
  const fd = fs.openSync(path.join(dir, 'config.json'),
    fs.constants.O_RDONLY | fs.constants.O_NOFOLLOW | fs.constants.O_NONBLOCK);
  try {
    const stat = fs.fstatSync(fd);
    requireValid(stat.isFile() && stat.size <= (1 << 20));
    const raw = new TextDecoder('utf-8', { fatal: true }).decode(fs.readFileSync(fd));
    requireValid(JSON.parse(raw)?.refinement?.confirmBeforeApply === false);
  } finally {
    fs.closeSync(fd);
  }
}

// The grant and dispatch are separate. A coordinator can withdraw authority
// even after Core has accepted the command or the terminal has disappeared.
export function refinementGrant(main, r, handle, monitor = false) {
  requireValid(/^[a-f0-9]{32}$/.test(handle));
  const file = path.join(plans(main), '.terminal-' + handle + '.grant');
  const grant = readRecord(file);
  requireValid(grant?.scope === 'refinement-only' && grant.handle === handle
    && grant.assignment === fingerprint(JSON.stringify(r))
    && /^(?:new|[a-f0-9]{64})$/.test(grant.pin) && /^[a-f0-9]{64}$/.test(grant.basis)
    && /^[a-f0-9]{64}$/.test(grant.fingerprint) && grant.actor);
  if (!monitor) {
    requireValid(!readRecord(file + '.revoked'));
    requireDelegationPolicy(main);
  }
  return grant;
}

// A reservation alone cannot prove Core accepted the delegated invocation.
// Keep the receipt bound to this terminal, launch and complete assignment.
export function delegatedHeader(main, id, handle, monitor = false) {
  requireValid(/^[a-f0-9]{32}$/.test(handle));
  const r = assignment(main, id);
  requireValid(r.refiner === 'codex' && r.first !== 'implement');
  const file = path.join(plans(main), '.terminal-' + handle);
  const terminal = readRecord(file);
  const ready = readRecord(file + '.ready');
  const attempt = readRecord(file + '.dispatch');
  const sent = readRecord(file + '.dispatch.delegated');
  requireValid(terminal?.id === id && terminal.stage === 'refine' && terminal.run === r.run
    && fingerprint(JSON.stringify(terminal)).slice(0, 32) === handle);
  requireValid(ready?.delivery === 1 && /^[a-f0-9]{64}$/.test(ready.fingerprint)
    && attempt?.fingerprint === ready.fingerprint && Number.isSafeInteger(attempt.turn)
    && attempt.turn >= 0 && sent?.turn === attempt.turn
    && sent?.fingerprint === ready.fingerprint && sent.assignment === fingerprint(JSON.stringify(r)));
  // Monitor-only access to pre-grant receipts preserves old evidence for
  // explicit adoption. A legacy receipt can never authorize new writes.
  if (!monitor || Object.hasOwn(sent, 'grant')) {
    const grant = refinementGrant(main, r, handle, monitor);
    requireValid(grant.fingerprint === ready.fingerprint && sent.grant === fingerprint(JSON.stringify(grant)));
  }
  if (!monitor) {
    checkLaunch(main, r, 'refine', 'codex');
    requireValid(fingerprint(process.env.CENCI_LAUNCH_ID) === ready.fingerprint);
  }
  return 'CENCI-HANDOFF workflow=refine target=' + id + ' phase=delegated agent=codex'
    + ' handle=' + handle + ' run=' + r.run + ' repo=' + r.repo + ' writes=refinement-only';
}

export function header(main, workflow, target, monitor = false) {
  requireValid(['refine', 'implement', 'address-review', 'configure', 'maintain', 'refactor'].includes(workflow));
  requireValid(typeof target === 'string' && /^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$/.test(target) && !target.includes('..'));
  const r = ticket(target) && ['refine', 'implement', 'address-review'].includes(workflow)
    ? assignment(main, target, workflow === 'address-review' ? 'pr' : 'issue', false) : null;
  const refining = workflow === 'refine';
  if (!monitor) checkLaunch(main, r, workflow, 'codex');
  if (r) {
    requireValid((refining ? r.refiner : r.implementer) === 'codex');
    requireValid(refining ? r.first !== 'implement' : r.first !== 'refine-only');
  }
  const next = refining && r?.first === 'refine' ? r.implementer : 'none';
  return [
    'CENCI-HANDOFF', 'workflow=' + workflow, 'target=' + target, 'phase=persist',
    'agent=codex', 'writes=artifact,checkpoint', 'apply=human-only',
    'refiner=' + (r?.refiner ?? (refining ? 'codex' : 'none')),
    'implementer=' + (r?.implementer ?? (workflow === 'implement' ? 'codex' : 'none')),
    'nextAgent=' + next, 'run=' + (r?.run ?? 'standalone'),
    'Persist only. Never implement from this attachment. Follow codex-runtime or stop.',
  ].join(' ');
}

export function validatePlan(main, workflow, target, text, { monitor = false, checkpoint = false } = {}) {
  const lines = text.split(/\r?\n/);
  const markers = lines.filter(line => /^\s*CENCI-HANDOFF\b/.test(line));
  requireValid(markers.length === 1);
  const delegated = checkpoint && workflow === 'refine' && markers[0].match(/ handle=([a-f0-9]{32}) /);
  requireValid(markers[0] === (delegated ? delegatedHeader(main, target, delegated[1], monitor)
    : header(main, workflow, target, monitor)));
  let start = 0;
  if (workflow === 'implement' && lines[0] === '---') {
    start = lines.indexOf('---', 1) + 1;
    requireValid(start > 1);
  }
  requireValid(lines.slice(start).find(line => line.trim()) === markers[0]);
  requireValid(lines.slice(lines.indexOf(markers[0]) + 1).some(line => line.trim()));
  return Boolean(delegated);
}
