// One generation-1 viewer. Only RPC on channel zero, then FOCUS and CLOSE
// on the attach stream. Never send program DATA, keys, a resize or a command.
// https://github.com/herdrdev/herdr-core/blob/master/schema/README.md
import { spawn } from 'node:child_process';
import { setTimeout as sleep } from 'node:timers/promises';
import { readRecord, requireValid } from '../../../codex/handoff.mjs';
import { channel, core, coreEnv } from './herdr.mjs';
import { inbox } from './questions.mjs';

function frame(id, kind, payload = Buffer.alloc(0)) {
  const header = Buffer.alloc(9);
  header.writeUInt32LE(id);
  header[4] = kind;
  header.writeUInt32LE(payload.length, 5);
  return Buffer.concat([header, payload]);
}

function connection(viewer) {
  const stream = viewer.stdout[Symbol.asyncIterator]();
  let bytes = Buffer.alloc(0);
  async function fill(ready) {
    while (!ready()) {
      const part = await stream.next();
      requireValid(!part.done && bytes.length + part.value.length <= (1 << 20));
      bytes = Buffer.concat([bytes, part.value]);
    }
  }
  return async (id, method, params) => {
    const request = Buffer.from(JSON.stringify({ jsonrpc: '2.0', id, method, params }));
    let response;
    if (method === 'hello') {
      viewer.stdin.write(Buffer.concat([request, Buffer.from('\n')]));
      await fill(() => bytes.includes(10));
      const end = bytes.indexOf(10);
      response = JSON.parse(bytes.subarray(0, end));
      bytes = bytes.subarray(end + 1);
    } else {
      viewer.stdin.write(frame(0, 0, request));
      await fill(() => bytes.length >= 9);
      requireValid(bytes.readUInt32LE() === 0 && bytes[4] === 0);
      const end = 9 + bytes.readUInt32LE(5);
      await fill(() => bytes.length >= end);
      response = JSON.parse(bytes.subarray(9, end));
      bytes = bytes.subarray(end);
    }
    requireValid(response.id === id && response.result && !response.error);
    return response.result;
  };
}

export async function focus(main, r, client, rec, handle) {
  const inspect = () => channel(main, r, rec.stage, client, handle);
  const live = inspect();
  const verify = current => {
    requireValid(live?.status?.app && live.turn > 0 && current?.turn === live.turn
      && current.status?.app === live.status.app && !current.status.kind
      && current.ready.fingerprint === live.ready.fingerprint
      && current.records && typeof current.records === 'object' && !Array.isArray(current.records)
      && Object.values(current.records).every(item => ['done', 'idle'].includes(item?.state))
      && !readRecord(inbox(main, live.ready.fingerprint))?.question);
  };
  const blank = () => {
    const lines = core('read', rec.address).split('\n').map(line => line.trim());
    const prompt = client === 'claude' ? '❯' : '›';
    const index = lines.map(line => line.startsWith(prompt)).lastIndexOf(true);
    requireValid(index >= 0 && lines[index] === prompt);
  };
  verify(live);
  requireValid(live.status.state === 'done');
  blank();
  const viewer = spawn('herdr-core', ['connect'], {
    env: coreEnv(), stdio: ['pipe', 'pipe', 'ignore'], timeout: 5000,
  });
  const closed = new Promise(resolve => {
    viewer.once('exit', resolve);
    viewer.once('error', () => resolve(null));
  });
  viewer.stdin.on('error', () => viewer.kill());
  try {
    const rpc = connection(viewer);
    const hello = await rpc(1, 'hello', { generation: 1, framed: true });
    requireValid(hello.generation === 1 && hello.framed === true);
    const params = { terminal: rec.address, caller: process.env.HC_TERMINAL_ID };
    const t = await rpc(2, 'terminal.get', params);
    requireValid(t.address === rec.address && t.pid === rec.pid && t.created_ms === rec.created
      && t.name === rec.name && t.state === 'live' && t.turn === live.turn
      && t.status?.app === live.status.app && t.status.state === 'done'
      && [t.cols, t.rows].every(n => Number.isInteger(n) && n > 0 && n <= 65535));
    const attached = await rpc(3, 'terminal.attach', { ...params, cols: t.cols, rows: t.rows });
    requireValid(Number.isInteger(attached.channel) && attached.channel > 0);
    // Nothing else on this stream is RPC. Drain the first paint and any
    // subsequent display bytes so the bridge can finish on a full screen.
    viewer.stdout.resume();
    blank();
    const current = inspect();
    verify(current);
    requireValid(current.status.state === 'done');
    viewer.stdin.write(frame(attached.channel, 4, Buffer.from([1])));
    for (let i = 0; i < 10; i++) {
      await sleep(100);
      const after = inspect();
      verify(after);
      if (after.status.state === 'idle') {
        blank();
        viewer.stdin.end(frame(attached.channel, 2));
        requireValid(await closed === 0);
        return 'idle';
      }
      requireValid(after.status.state === 'done');
    }
    throw new Error('client did not report idle');
  } finally {
    if (viewer.exitCode === null) viewer.kill();
  }
}
