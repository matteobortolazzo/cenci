// Host coordinator and worker gates. Dispatchers never infer consent from
// process state. All decisions are re-derived from the shared checkout.
import { BoundLaunchError } from '../../../codex/handoff.mjs';
import { activeRun, admit, milestone } from './milestone.mjs';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { setTimeout as sleep } from 'node:timers/promises';
import { refinementStatus } from '../../../codex/checkpoint.mjs';
import { exchange } from './questions.mjs';
import { attention } from './attention.mjs';
import { focus } from './focus.mjs';
import { delegatedMode } from '../../../codex/delegated-mode.mjs';
import { checkSource, grantRefinement, inspectRefinement, reviseRefinement, revokeRefinement } from './refine-grant.mjs';
import { encodePacket, packRefinement, refinementBudget, resumeRefinement, saveRefinement, stageRefinement,
  stagedPacket } from './refinement.mjs';
import { actor, channel, core, CoreLookupError, delivery, finished, inspect, loadTerminal, prStages, recover, registerTerminal,
  release, respondRefinement, saveTerminal, send, tabArgs, terminalName, workerAttention, yieldRefinement } from './herdr.mjs';
import { pickup, pickupDelegation, requirePickup, stageInvocation } from './invocation.mjs';
import { agent, assignment, bind, checkLaunch, command, createRecord, delegatedHeader, fingerprint, header, nonce, plans,
  readRecord, requireDelegationPolicy, requireValid, ticket, validatePlan } from '../../../codex/handoff.mjs';

const here = path.dirname(fileURLToPath(import.meta.url));
const workerAgent = (r, stage) => stage === 'refine' ? r.refiner : r.implementer;
const kind = stage => prStages.includes(stage) ? 'pr' : 'issue';
let main;

function savedRefinement(r) {
  if (r.refiner === 'codex') return refinementStatus(main, r.id);
  // Claude has no Codex checkpoint. The coordinator records read-back
  // only after checking the exact saved proposal and its native links.
  const receipt = readRecord(path.join(plans(main), '.refined-' + r.run));
  if (!receipt) return 'missing';
  requireValid(receipt.run === r.run);
  return 'complete';
}

function checkRefinement(r) {
  const status = savedRefinement(r);
  if (status === 'planned') {
    // An attended checkpoint can be adopted under a fresh grant. This is
    // a routing hint only. The grant and worker recheck policy and identity.
    try { requireDelegationPolicy(main); }
    catch { return 'await-human-apply'; }
    return 'delegate-refine';
  }
  if (status === 'needs-input') return 'needs-input';
  if (status !== 'complete') return 'wait';
  const issue = JSON.parse(command('gh', ['issue', 'view', r.id, '--repo', r.repo, '--json', 'number,state,labels'], main));
  requireValid(issue.number === Number(r.id) && issue.state === 'OPEN'
    && issue.labels.some(label => label.name === 'Refined'));
  return r.first === 'refine-only' ? 'done' : 'implement';
}

function poll(id) {
  try {
    const r = assignment(main, id);
    const action = r.first === 'implement' ? 'implement' : checkRefinement(r);
    return { id, action, agent: workerAgent(r, action === 'implement' ? 'implement' : 'refine') };
  } catch {
    return { id, action: 'hold' };
  }
}

// Checkpoint waits are for rows without a live worker to follow through Core.
// Both pending states remain live. A blocked or ready sibling wakes the batch.
async function wait(ids, pending) {
  const deadline = Date.now() + 30000;
  while (true) {
    const rows = ids.map(poll);
    if (Date.now() >= deadline || rows.some(row => row.action !== pending)) return rows;
    await sleep(2000);
  }
}

function checkStage(r, stage, client) {
  requireValid(['refine', 'implement', ...prStages].includes(stage) && agent(client));
  if (stage === 'merge-repair') requireValid(client === 'claude');
  if (!r) return 'standalone';
  requireValid(client === workerAgent(r, stage));
  if (stage === 'refine') requireValid(r.first !== 'implement');
  if (stage === 'implement') requireValid(r.first === 'implement' || checkRefinement(r) === 'implement');
  return r;
}

// The coordinator checks eligibility before a worker even exists. Only the
// worker can establish its sandbox identity with checkLaunch.
function coordinatorAssignment(id, stage, client) {
  requireValid(!process.env.CENCI_SANDBOX && !process.env.CENCI_LAUNCH_ID);
  const r = assignment(main, id, kind(stage));
  return checkStage(r, stage, client ?? workerAgent(r, stage));
}

function worker(id, stage, client, required = true, starting = false) {
  const r = assignment(main, id, kind(stage), required);
  checkLaunch(main, r, stage, client);
  if (r && client === 'claude' && !starting) requirePickup(main, r, stage);
  return checkStage(r, stage, client);
}

function open(id, stage, access, invoke = false, previous) {
  requireValid(process.cwd() === main);
  requireValid(['standard', 'openai', 'azure', 'both'].includes(access));
  const r = coordinatorAssignment(id, stage);
  const client = workerAgent(r, stage);
  const placement = tabArgs();
  const extra = [];
  if (invoke) {
    requireValid(client === 'claude');
    if (previous) finished(main, r, previous);
    extra.push(stageInvocation(main, r, stage, access, actor(), previous));
  }
  // One live terminal per assignment. A lost response must be reconciled
  // by name, never retried with a fresh name.
  const name = terminalName(r);
  const argv = ['bash', path.join(here, 'open.sh'), client, access, id, stage, ...extra];
  const opened = admit(main, r, stage, extra[0], argv);
  if (previous) createRecord(path.join(plans(main), '.terminal-' + previous + '.retry'),
    { pin:extra[0], actor:actor() });
  const result = JSON.parse(core('run', '--json', '--bg', '--no-parent', '--cwd', main, '--name', name,
    ...placement, '--', ...argv));
  requireValid(/^t[a-z0-9]+$/.test(result.address));
  return opened(saveTerminal(main, inspect(r, stage, result.address)));
}

function terminal(id, handle, checking = () => {}) {
  checking('record');
  const rec = loadTerminal(main, id, handle);
  const r = assignment(main, id, kind(rec.stage));
  checking('identity comparison');
  const action = workerAttention(r, rec);
  requireValid(action !== 'handoff');
  return { address: rec.address, action };
}

class ReadFailure extends Error {}

function readScreen(id, handle) {
  // Avoid scrolling a booting full-screen client. An empty screen is valid,
  // but says nothing about readiness. Never release output after a failed check.
  let step;
  let after = '';
  const verify = () => terminal(id, handle, name => { step = name; });
  try {
    const { address, action } = verify();
    // A worker can resume between notification and inspection. Don't read
    // a running tab or return stale prompt text if it resumed during read.
    if (!action) return { state: 'working' };
    step = 'Core read';
    const screen = core('read', address);
    after = 'post-read ';
    const current = verify();
    requireValid(current.address === address);
    if (!current.action) return { state: 'working' };
    return screen.trim();
  } catch (error) {
    throw new ReadFailure(after + (error instanceof CoreLookupError ? 'Core lookup' : step));
  }
}

function checkProposal(workflow, target, attachment) {
  const proposal = fs.readFileSync(0);
  requireValid(proposal.length <= (1 << 20));
  validatePlan(main, workflow, target, proposal.toString());
  if (attachment !== undefined) {
    requireValid(path.isAbsolute(attachment) && fs.realpathSync(attachment) === attachment);
    const fd = fs.openSync(attachment, fs.constants.O_RDONLY | fs.constants.O_NOFOLLOW | fs.constants.O_NONBLOCK);
    try {
      const stat = fs.fstatSync(fd);
      requireValid(stat.isFile() && stat.size === proposal.length && fs.readFileSync(fd).equals(proposal));
    } finally {
      fs.closeSync(fd);
    }
  }
  return 'persist-only';
}

function cli([op, ...args]) {
  const [a, b, c, d] = args;
  const count = n => requireValid(args.length === n);
  if (op === 'budget' && a !== 'refine') {
    count(3);
    const limits = { plan: 32000, implement: 48000, review: 24000, repair: 16000 };
    requireValid(Object.hasOwn(limits, a) && /^\d{1,9}$/.test(b) && /^[1-9]\d{0,8}$/.test(c));
    return Number(b) >= Math.min(limits[a], Number(c) / 2) * 0.8 ? 'handoff' : 'continue';
  }
  const git = fs.realpathSync(command('git', ['rev-parse', '--path-format=absolute', '--git-common-dir']));
  requireValid(path.basename(git) === '.git');
  main = path.dirname(git);
  switch (op) {
    case 'milestone':
      return milestone(main, args);
    case 'budget':
      return refinementBudget(main, args.slice(1));
    case 'resume-refine': {
      requireValid(args.length >= 2 && args.length <= 4);
      const r = worker(a, 'refine', b);
      const status = savedRefinement(r);
      if (status !== 'missing') return { status };
      const result = resumeRefinement(main, r, c, d);
      // Persist or launch revocation can race the live source read.
      const current = savedRefinement(r);
      checkLaunch(main, r, 'refine', b);
      return current === 'missing' ? result : { status: current };
    }
    case 'inspect-refine':
      count(1);
      return inspectRefinement(main, coordinatorAssignment(a, 'refine', 'codex'));
    case 'grant-refine':
    case 'revoke-refine': {
      count(op === 'grant-refine' ? 3 : 2);
      requireValid(process.cwd() === main);
      const r = coordinatorAssignment(a, 'refine', 'codex');
      if (op === 'grant-refine') activeRun(main,r,'refine',b);
      return op === 'grant-refine' ? grantRefinement(main, r, b, c) : revokeRefinement(main, r, b);
    }
    case 'resume-delegated':
      count(2);
      delegatedHeader(main, a, b);
      return inspectRefinement(main, worker(a, 'refine', 'codex'));
    case 'revise-refine':
      count(4);
      return reviseRefinement(main, worker(a, 'refine', 'codex'), b, c, d);
    case 'implement-mode':
      count(1);
      requireValid(worker(a, 'implement', 'codex', false) === 'standalone');
      return delegatedMode();
    case 'standalone-mode':
      count(1);
      requireValid(worker(a, 'refine', 'codex', false) === 'standalone');
      return delegatedMode();
    case 'delegated-mode':
      count(2);
      delegatedHeader(main, a, b);
      return delegatedMode();
    case 'delegated-refine': {
      count(2);
      return delegatedHeader(main, a, b);
    }
    case 'encode-refine':
    case 'stage-refine':
    case 'pack-refine': {
      count(4);
      const staging = op === 'stage-refine';
      const client = staging ? 'codex' : b;
      const r = worker(a, 'refine', client);
      if (staging) delegatedHeader(main, a, b);
      requireValid(savedRefinement(r) === 'missing');
      const packet = packRefinement(main, r, c, d);
      requireValid(savedRefinement(r) === 'missing');
      checkLaunch(main, r, 'refine', client);
      if (staging) {
        delegatedHeader(main, a, b);
        return stageRefinement(main, b, packet);
      }
      return op === 'encode-refine' ? encodePacket(packet) : packet;
    }
    case 'save-refine': {
      requireValid(args.length === 2 || args.length === 3 || (args.length === 4 && ['staged', 'encoded'].includes(d)));
      requireValid(process.cwd() === main);
      const r = coordinatorAssignment(a, 'refine');
      const verifyWorker = () => {
        const live = channel(main, r, 'refine', r.refiner, b);
        requireValid(live?.status?.app && ['idle', 'working', 'done'].includes(live.status.state));
        requireValid(JSON.stringify(assignment(main, a)) === JSON.stringify(r));
        requireValid(savedRefinement(r) === 'missing');
        return live;
      };
      const first = verifyWorker();
      let raw;
      if (d === 'staged') {
        delegatedHeader(main, a, b, true);
        raw = stagedPacket(main, b, c);
      } else if (c !== undefined) {
        raw = core('read', first.address, '--lines', '2000');
      }
      const recheck = () => requireValid(verifyWorker().ready.fingerprint === first.ready.fingerprint);
      return saveRefinement(main, r, recheck, raw, c, d);
    }
    case 'bind':
      requireValid(args.length === 2 || args.length === 4);
      requireValid(!process.env.CENCI_SANDBOX && process.cwd() === main);
      return bind(main, a, b, c ?? 'codex', d ?? 'claude');
    case 'header':
      count(2);
      return header(main, a, b);
    case 'check':
      requireValid(args.length === 2 || args.length === 3);
      return checkProposal(a, b, c);
    case 'attention':
      return attention(main, args);
    case 'poll':
      requireValid(args.length > 0 && args.every(ticket));
      return args.map(poll);
    case 'wait':
    case 'wait-apply':
      requireValid(args.length > 0 && args.every(ticket));
      return wait(args, op === 'wait' ? 'wait' : 'await-human-apply');
    case 'refined': {
      count(1);
      const r = coordinatorAssignment(a, 'refine', 'claude');
      createRecord(path.join(plans(main), '.refined-' + r.run), { run: r.run });
      return poll(a);
    }
    case 'worker': {
      count(3);
      return worker(a, b, c, false);
    }
    case 'register': {
      requireValid(args.length === 3 || (d === 'herdr' &&
        (args.length === 4 || (args.length === 6 && c === 'claude'))));
      requireValid(process.cwd() === main);
      const r = coordinatorAssignment(a, b, c);
      const launch = nonce();
      const scope = activeRun(main,r,b);
      requireValid((process.env.CENCI_RESERVATION || undefined) === scope?.reservation);
      requireValid(!scope || d === 'herdr');
      createRecord(path.join(plans(main), '.worker-' + fingerprint(launch)),
        { stage: b, run: r.run, id: a, agent: c, invocation: args[5], ...scope });
      if (d === 'herdr') {
        const prompt = registerTerminal(main, r, b, fingerprint(launch), args[4], args[5], scope);
        if (prompt) return launch + '\n' + prompt;
      }
      return launch; // captured only by open.sh, never included in the terminal receipt
    }
    case 'invoke':
      count(3);
      return open(a, b, c, true);
    case 'retry':
      count(3);
      return open(a, loadTerminal(main, a, b).stage, c, true, b);
    case 'pickup':
    case 'reject-invocation': {
      count(3);
      if (op === 'pickup' && b === 'refine' && /^[a-f0-9]{32}$/.test(c)) {
        return pickupDelegation(main, a, c);
      }
      return pickup(main, worker(a, b, 'claude', true, true), b, c, op === 'reject-invocation');
    }
    case 'open':
      count(3);
      return open(a, b, c);
    case 'inspect':
      count(2);
      return terminal(a, b).address;
    case 'recover':
      count(2);
      requireValid(!process.env.CENCI_SANDBOX);
      return recover(main, assignment(main, a, kind(b)), b);
    case 'yield-refine':
      count(3);
      return yieldRefinement(main, worker(a,'refine','codex'), b, c);
    case 'reply-refine':
    case 'release-refine': {
      count(3);
      requireValid(process.cwd() === main);
      const r = coordinatorAssignment(a,'refine','codex');
      return respondRefinement(main,r,b,c,op === 'reply-refine' ? 'reply' : 'release',
        () => activeRun(main,r,'refine',b));
    }
    case 'release': {
      count(2);
      requireValid(process.cwd() === main && !process.env.CENCI_SANDBOX && !process.env.CENCI_LAUNCH_ID);
      const { stage } = loadTerminal(main,a,b);
      const r = assignment(main,a,kind(stage));
      requireValid(workerAgent(r,stage) === 'claude');
      return release(main,r,stage,b);
    }
    case 'focus': {
      count(2);
      const rec = loadTerminal(main, a, b);
      requireValid(!process.env.CENCI_SANDBOX && !process.env.CENCI_LAUNCH_ID);
      const r = assignment(main,a,kind(rec.stage));
      return focus(main, r, workerAgent(r, rec.stage), rec, b);
    }
    case 'question':
    case 'answer': {
      count(op === 'question' ? 2 : 3);
      const { stage } = loadTerminal(main, a, b);
      const r = coordinatorAssignment(a, stage, 'claude');
      if (op === 'answer') activeRun(main,r,stage,b);
      return exchange(main, r, stage, b, c);
    }
    case 'finished':
    case 'delivery':
    case 'exit':
    case 'send': {
      count(2);
      const { stage } = loadTerminal(main, a, b);
      const r = assignment(main, a, kind(stage));
      if (op === 'finished') return finished(main, r, b);
      if (op === 'delivery') return delivery(main, r, stage, workerAgent(r, stage), b);
      if (op === 'send') activeRun(main,r,stage,b);
      return send(main, r, stage, workerAgent(r, stage), b, op === 'exit', grant => checkSource(main, r, grant));
    }
    case 'read': {
      count(2);
      return readScreen(a, b);
    }
    default: throw new Error('unknown action');
  }
}

try {
  const result = await cli(process.argv.slice(2));
  console.log(typeof result === 'string' ? result : JSON.stringify(result));
} catch (error) {
  const reason = error instanceof ReadFailure ? 'read failed at ' + error.message
    : 'cannot verify assignment, approval or worker';
  console.error(error instanceof BoundLaunchError ? error.message : 'orchestrate: ' + reason + '. Reconcile before retrying.');
  process.exitCode = 2;
}
