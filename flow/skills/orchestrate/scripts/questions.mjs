// Shared, one-shot routine replies. No keyboard events, workflow commands or
// approval capabilities. Treat even a correctly bound answer as untrusted data.
import fs from 'node:fs';
import path from 'node:path';
import { createRecord, fingerprint, nonce, plans, readRecord, requireValid } from '../../../codex/handoff.mjs';
import { channel, tabArgs } from './herdr.mjs';

export const inbox = (main, launch) => path.join(plans(main), '.question-' + launch);
export const tokenFor = (request, turn) => fingerprint(JSON.stringify([request, turn]));
export const validAnswer = text => typeof text === 'string' && text.trim()
  && Buffer.byteLength(JSON.stringify(text)) <= 3072 && !/[\p{Cc}\p{Zl}\p{Zp}]|^\s*[/!$]|cenci:/iu.test(text);

// Publish only complete packets. Only a client turn transition replaces the
// current request. A racing coordinator cannot overwrite an existing answer.
export function publish(file, record, replace = false) {
  const tmp = file + '.' + nonce();
  createRecord(tmp, record);
  if (replace) fs.renameSync(tmp, file);
  else {
    try { fs.linkSync(tmp, file); } finally { fs.unlinkSync(tmp); }
  }
}

function current(main, r, stage, handle) {
  const live = channel(main, r, stage, 'claude', handle);
  requireValid(live?.status?.app && !live.status.kind && ['idle', 'done'].includes(live.status.state)
    && live.turn > 0 && live.records && typeof live.records === 'object'
    && !Array.isArray(live.records)
    && Object.values(live.records).every(record => ['done', 'idle'].includes(record?.state)));
  const file = inbox(main, live.ready.fingerprint);
  const request = readRecord(file);
  if (!request?.question) return null;
  requireValid(request.run === r.run && request.stage === stage && request.launch === live.ready.fingerprint
    && /^[a-f0-9]{32}$/.test(request.id) && typeof request.question === 'string'
    && Number.isSafeInteger(request.expires) && request.expires > Date.now());
  const answer = file + '.' + request.id + '.answer';
  return { question: request.question, token: tokenFor(request, live.turn), turn: live.turn, answer };
}

export function exchange(main, r, stage, handle, token) {
  const pending = current(main, r, stage, handle);
  if (token === undefined) {
    if (!pending) return null;
    const { question, token, turn, answer } = pending;
    return { question, token, turn, queued: !!readRecord(answer) };
  }
  requireValid(pending && pending.token === token);
  const text = fs.readFileSync(0, 'utf8').replace(/\r?\n$/, '');
  requireValid(validAnswer(text));
  const sender = process.env.HC_TERMINAL_ID;
  if (sender) tabArgs(); // verify the actual caller on this Core before recording attribution
  requireValid(current(main, r, stage, handle)?.token === token);
  publish(pending.answer, { actor: 'coordinator', sender: sender || null, token, turn: pending.turn, text });
  return 'queued';
}
