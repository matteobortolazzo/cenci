// Foreground, metadata-only observation. Core events wake the coordinator
// but never select a terminal for input. Always check the saved handle again.
import { spawn } from 'node:child_process';
import { assignment, requireValid, ticket } from '../../../codex/handoff.mjs';
import { coreEnv, loadTerminal, prStages, workerAttention } from './herdr.mjs';

function check(main, targets) {
  const rows = [];
  for (const target of targets) {
    const { id, handle } = target;
    try {
      const rec = loadTerminal(main, id, handle);
      const r = assignment(main, id, prStages.includes(rec.stage) ? 'pr' : 'issue');
      const action = workerAttention(r, rec);
      target.address = rec.address;
      if (action) rows.push({ id, handle, action });
    } catch {
      // An unavailable or replaced worker must not hide a sibling's question.
      rows.push({ id, handle, action: 'reconcile' });
    }
  }
  return rows;
}

// Generation 1's unframed JSON-RPC is newline delimited. Bound the partial
// message as well as each complete snapshot. Never return raw Core fields.
async function* messages(stream) {
  let pending = '';
  for await (const chunk of stream.setEncoding('utf8')) {
    pending += chunk;
    let end;
    while ((end = pending.indexOf('\n')) >= 0) {
      requireValid(end <= 1 << 20);
      yield JSON.parse(pending.slice(0, end));
      pending = pending.slice(end + 1);
    }
    requireValid(pending.length <= 1 << 20);
  }
}

async function wait(main, targets, seconds) {
  const client = spawn('herdr-core', ['connect'], { env: coreEnv(), stdio: ['pipe', 'pipe', 'ignore'] });
  const closed = new Promise(resolve => client.once('close', resolve));
  client.once('error', () => client.stdout.destroy());
  client.stdin.on('error', () => client.stdout.destroy());
  const request = (id, method, params) =>
    client.stdin.write(JSON.stringify({ jsonrpc: '2.0', id, method, params }) + '\n');
  let seq, expired = false;
  const timeout = setTimeout(() => { expired = true; client.stdout.destroy(); }, seconds * 1000);
  // Core heartbeats every 15 seconds. A stalled transport is not a quiet worker.
  const idle = setTimeout(() => client.stdout.destroy(), 35000);
  try {
    request(1, 'hello', { generation: 1 });
    const stream = messages(client.stdout);
    const reply = async id => {
      const { value } = await stream.next();
      requireValid(value?.id === id && !value.error && value.result);
      return value.result;
    };
    requireValid((await reply(1)).generation === 1);
    request(2, 'events.subscribe', {});
    const snapshot = await reply(2);
    seq = snapshot.seq;
    requireValid(Number.isSafeInteger(seq) && seq >= 0 && Array.isArray(snapshot.terminals));
    // Subscribe before checking live identities so no transition can be lost
    // between an initial get and the first notification.
    const ready = check(main, targets);
    if (ready.length) return ready;
    for await (const { method, params } of stream) {
      idle.refresh();
      requireValid(Number.isSafeInteger(params?.seq));
      if (method === 'heartbeat' && params.seq === seq) continue;
      if (method === 'missed' || method === 'heartbeat' || params.seq !== seq + 1) return check(main, targets);
      requireValid(method === 'event');
      seq = params.seq;
      if (['size','title','keep','doc','labels','foreground'].includes(params.type)) continue;
      const affected = targets.filter(t => t.address === params.terminal);
      const actions = check(main, affected);
      if (actions.length) return actions;
    }
    requireValid(expired);
  } catch (error) {
    if (!expired || seq === undefined) throw error;
  } finally {
    clearTimeout(timeout);
    clearTimeout(idle);
    client.stdin.end();
    if (client.exitCode === null) client.kill();
    const force = setTimeout(() => client.kill('SIGKILL'), 1000);
    await closed;
    clearTimeout(force);
  }
  return check(main, targets);
}

export function attention(main, args) {
  requireValid(process.cwd() === main && !process.env.CENCI_SANDBOX && !process.env.CENCI_LAUNCH_ID);
  let seconds;
  if (args[0] === '--wait') {
    seconds = args[1];
    requireValid(/^[1-9]\d{0,2}$/.test(seconds) && Number(seconds) <= 300);
    args = args.slice(2);
  }
  requireValid(args.length && args.length % 2 === 0);
  const targets = [];
  for (let i = 0; i < args.length; i += 2) {
    const id = args[i], handle = args[i + 1];
    requireValid(ticket(id) && /^[a-f0-9]{32}$/.test(handle));
    targets.push({ id, handle });
  }
  return seconds ? wait(main, targets, seconds) : check(main, targets);
}
