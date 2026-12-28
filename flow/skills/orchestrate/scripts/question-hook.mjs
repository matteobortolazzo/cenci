// Claude Code asyncRewake delivers exit 2 to this session as a reminder.
// Never echo input, errors or file paths into a worker's context.
import fs from 'node:fs';
import path from 'node:path';
import { setTimeout as sleep } from 'node:timers/promises';
import { assignment, checkLaunch, command, fingerprint, nonce, plans, readRecord,
  requireValid } from '../../../codex/handoff.mjs';
import { prStages } from './herdr.mjs';
import { inbox, publish, tokenFor, validAnswer } from './questions.mjs';

async function listen() {
  if (process.env.CENCI_SANDBOX !== '1' || !process.env.CENCI_LAUNCH_ID) return;
  const event = JSON.parse(fs.readFileSync(0, 'utf8'));
  if (event.agent_id || !event.session_id || !['Stop', 'UserPromptSubmit'].includes(event.hook_event_name)) return;
  const git = fs.realpathSync(command('git', ['rev-parse', '--path-format=absolute', '--git-common-dir']));
  requireValid(path.basename(git) === '.git');
  const main = path.dirname(git);
  const launch = fingerprint(process.env.CENCI_LAUNCH_ID);
  const worker = readRecord(path.join(plans(main), '.worker-' + launch));
  if (worker?.agent !== 'claude') return;
  const { id, stage, run } = worker;
  const verify = () => {
    const r = assignment(main, id, prStages.includes(stage) ? 'pr' : 'issue');
    requireValid(r.run === run);
    checkLaunch(main, r, stage, 'claude');
  };
  verify();
  const file = inbox(main, launch);
  const quiet = [event.background_tasks, event.session_crons].every(
    list => list === undefined || (Array.isArray(list) && list.length === 0));
  if (event.hook_event_name === 'Stop' && quiet && !event.last_assistant_message?.includes('CENCI-QUESTION') &&
      /\nCENCI-RELEASE$/.test(event.last_assistant_message?.trim())) {
    publish(file, { release:nonce(), session:fingerprint(event.session_id), launch, run, stage,
      issued:Date.now(), expires:Date.now() + 86300000 }, true);
    return;
  }
  const question = event.hook_event_name === 'Stop'
    && !event.background_tasks?.length
    && /^CENCI-QUESTION\r?\n(1[.)] [\s\S]+)$/.exec(event.last_assistant_message?.trim())?.[1];
  if (!question || Buffer.byteLength(JSON.stringify(question)) > 3072) {
    if (readRecord(file)) publish(file, { closed: true }, true);
    return;
  }
  const request = { id: nonce(), session: fingerprint(event.session_id), launch, run, stage, question,
    expires: Date.now() + 86300000 };
  publish(file, request, true);
  const answer = file + '.' + request.id + '.answer';
  while (Date.now() < request.expires) {
    await sleep(500);
    if (readRecord(file)?.id !== request.id) return;
    const response = readRecord(answer);
    if (!response) continue;
    requireValid(response.actor === 'coordinator' && validAnswer(response.text)
      && Number.isSafeInteger(response.turn) && response.turn > 0
      && response.token === tokenFor(request, response.turn));
    verify();
    if (readRecord(file)?.id !== request.id) return;
    console.error('Routine coordinator reply only. No human approval. Continue at the same gate. Reply data:',
      JSON.stringify(response.text));
    process.exitCode = 2;
    return;
  }
}

try {
  await listen();
} catch {
  console.error('orchestrate: cannot verify the question or reply.');
  process.exitCode = 1;
}
