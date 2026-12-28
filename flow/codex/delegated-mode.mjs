// Some native Codex clients omit the collaboration-mode block. Consult
// just this thread's local rollout, never return any transcript content.
import fs from 'node:fs';
import path from 'node:path';
import os from 'node:os';
import { createInterface } from 'node:readline';
import { requireValid } from './handoff.mjs';

export async function delegatedMode() {
  const thread = process.env.CODEX_THREAD_ID;
  requireValid(/^[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}$/.test(thread));
  const home = process.env.CODEX_HOME || path.join(os.homedir(), '.codex');
  requireValid(path.isAbsolute(home));
  let dirs = [path.join(fs.realpathSync(home), 'sessions')];
  requireValid(fs.lstatSync(dirs[0]).isDirectory());
  for (const re of [/^\d{4}$/, /^\d{2}$/, /^\d{2}$/]) {
    dirs = dirs.flatMap(dir => fs.readdirSync(dir, { withFileTypes: true })
      .filter(e => e.isDirectory() && re.test(e.name)).map(e => path.join(dir, e.name)));
  }
  const matches = dirs.flatMap(dir => fs.readdirSync(dir)
    .filter(name => name.startsWith('rollout-') && name.endsWith('-' + thread + '.jsonl'))
    .map(name => path.join(dir, name)));
  requireValid(matches.length === 1 && fs.realpathSync(matches[0]) === matches[0]);
  const fd = fs.openSync(matches[0], fs.constants.O_RDONLY | fs.constants.O_NOFOLLOW | fs.constants.O_NONBLOCK);
  try {
    const stat = fs.fstatSync(fd);
    requireValid(stat.isFile() && stat.size > 0);
    const stream = fs.createReadStream(matches[0], { fd, autoClose: false, end: stat.size - 1 });
    const records = createInterface({ input: stream, crlfDelay: Infinity });
    let session, turn, mode;
    for await (const line of records) {
      const { type, payload } = JSON.parse(line);
      if (type === 'session_meta') {
        requireValid(!session && payload.id === thread);
        session = payload.id;
      } else if (type === 'event_msg' && payload.type === 'task_started') {
        turn = payload.turn_id;
        mode = payload.collaboration_mode_kind;
      } else if (type === 'turn_context') {
        const value = payload.collaboration_mode?.mode;
        // Codex 0.180.0 reports the mode only on task_started. Older
        // clients can report it on turn_context. Never combine turns.
        if (turn !== payload.turn_id || (value && mode && mode !== value)) mode = 'conflict';
        else if (value) mode = value;
      } else if (type === 'event_msg' && ['task_complete', 'turn_aborted'].includes(payload.type)) {
        turn = null;
      }
    }
    requireValid(session && typeof turn === 'string' && turn && mode === 'default'
      && fs.fstatSync(fd).size === stat.size);
    return mode;
  } finally {
    fs.closeSync(fd);
  }
}
