// The foreground coordinator owns the decisions. Recheck external facts at
// admission and serialize contenders with an immutable, repository-wide log.
import fs from 'node:fs';
import path from 'node:path';
import { assignment, command, createRecord, fingerprint, nonce, plans, readRecord, requireValid, ticket }
  from '../../../codex/handoff.mjs';
import { core, finished, loadTerminal, prStages, terminalName } from './herdr.mjs';

const actions = ['refine', 'implement', 'human', 'done', 'resume', 'supervise', ...prStages];
const writer = stage => stage === 'implement' || prStages.includes(stage);
const host = main => requireValid(process.cwd() === main && !process.env.CENCI_SANDBOX && !process.env.CENCI_LAUNCH_ID);

function history(main) {
  const dir = plans(main);
  const files = fs.existsSync(dir) ? fs.readdirSync(dir).filter(f => /^\.milestone-\d+$/.test(f)) : [];
  const file = n => path.join(dir, '.milestone-' + n);
  const rows = new Map();
  let grant, prior = null;
  function apply(event) {
    requireValid(event.prior === prior);
    prior = fingerprint(JSON.stringify(event));
    if (event.op === 'start') {
      rows.clear();
      grant = event.grant;
    } else {
      requireValid(event.run === grant.run);
      if (event.op === 'limits') Object.assign(grant, event.limits);
      else if (event.op === 'revoke') grant.revoked = true;
      else if (event.op === 'end') grant = null;
      else if (event.op === 'set') rows.set(event.row.issue, event.row);
      else {
        const row = rows.get(event.issue);
        if (event.op === 'reserve') row.pending = true;
        else {
          requireValid(event.op === 'opened' && row.pending);
          row.handle = event.handle;
          row.pending = false;
        }
      }
    }
  }
  for (let n = 0; n < files.length; n++) apply(readRecord(file(n)));
  let index = files.length;
  function append(change) {
    host(main);
    const { HC_TERMINAL_ID: terminal, CODEX_THREAD_ID: thread, CLAUDE_CODE_SESSION_ID: session } = process.env;
    const actor = thread || session || terminal;
    requireValid(actor);
    const event = { prior, actor: fingerprint(actor), at: new Date().toISOString(), run: grant?.run, ...change };
    const tmp = path.join(plans(main, true), '.pending-' + nonce());
    createRecord(tmp, event);
    // Link is create-only. A competing writer, revocation or limit change
    // invalidates this decision before it can call Core.
    try { fs.linkSync(tmp, file(index++)); } finally { fs.unlinkSync(tmp); }
    apply(event);
  }
  return { grant, rows, append };
}

function limits(workers = '5', implementations = '2') {
  requireValid(ticket(workers) && ticket(implementations) && Number(implementations) <= Number(workers));
  return { workers: Number(workers), implementations: Number(implementations) };
}

function repository(main) {
  const url = command('git', ['remote', 'get-url', 'origin'], main);
  const match = /^(?:https:\/\/github\.com\/|git@github\.com:|ssh:\/\/git@github\.com\/)([\w-]+\/[\w.-]+?)(?:\.git)?$/i.exec(url);
  requireValid(match && !match[1].includes('..') && !match[1].endsWith('/.'));
  return match[1].toLowerCase();
}

function pages(repo, endpoint) {
  const result = JSON.parse(command('gh', ['api', 'repos/' + repo + '/issues' + endpoint,
    '--paginate', '--slurp']));
  requireValid(Array.isArray(result) && result.length && result.every(Array.isArray));
  return result.flat();
}

function members(grant) {
  const issues = new Map();
  for (const issue of pages(grant.repo, '?state=all&per_page=100&milestone=' + grant.number)) {
    if (issue.pull_request) continue;
    const id = String(issue.number);
    requireValid(ticket(id) && !issues.has(id) && issue.milestone?.number === Number(grant.number)
      && ['open','closed'].includes(issue.state) && Array.isArray(issue.labels));
    issues.set(id, issue);
  }
  return issues;
}

function pathsFromInput() {
  const paths = JSON.parse(fs.readFileSync(0,'utf8'));
  requireValid(Array.isArray(paths) && paths.every(p => typeof p === 'string' &&
    !/[\\*?\[\]\p{C}]/u.test(p) && p.split('/').every(part => part && part !== '.' && part !== '..')));
  return paths.map(p => p.normalize().toLowerCase());
}

function overlap(left, right) {
  return !left.length || !right.length || left.some(a => right.some(b =>
    (a + '/').startsWith(b + '/') || (b + '/').startsWith(a + '/')));
}

function pullRequests(repo) {
  const prs = JSON.parse(command('gh', ['pr', 'list', '--repo', repo, '--state', 'open',
    '--limit','1000','--json','number,closingIssuesReferences']));
  requireValid(Array.isArray(prs) && prs.length < 1000);
  const map = new Map();
  for (const pr of prs) {
    requireValid(ticket(String(pr.number)) && Array.isArray(pr.closingIssuesReferences));
    for (const issue of pr.closingIssuesReferences) {
      requireValid(ticket(String(issue.number)));
      const id = String(issue.number);
      map.set(id, map.has(id) ? 'multiple' : String(pr.number));
    }
  }
  return map;
}

function snapshot(main, log) {
  const { grant, rows } = log;
  const issues = members(grant);
  const prs = pullRequests(grant.repo);
  const trees = command('git', ['worktree','list','--porcelain','-z'], main).split('\0');
  const tracked = new Map();
  for (const file of fs.readdirSync(plans(main))) {
    const m = /^\.orchestrate-(issue|pr)-(\d+)\.json$/.exec(file);
    if (!m) continue;
    const r = assignment(main, m[2], m[1]);
    tracked.set(terminalName(r), r);
  }
  const { terminals } = JSON.parse(core('ls','--json'));
  requireValid(Array.isArray(terminals));
  const live = new Map(), attention = [], busy = [], held = [], candidates = [];
  let open = 0, writers = 0;
  for (const tab of terminals) {
    const r = tracked.get(tab.name);
    if (!r || tab.state === 'finished') continue;
    requireValid(tab.state === 'live' && !live.has(r.id));
    live.set(r.id, tab);
    open++;
  }
  const add = (row, action) => attention.push({ id: row.id, issue: row.issue, stage: row.stage, handle: row.handle, action });
  for (const row of rows.values()) {
    const tab = live.get(row.id);
    live.delete(row.id);
    if (row.pending || tab || row.handle) {
      if (writer(row.stage)) {
        busy.push(row.paths);
        writers++;
      }
      if (!tab) {
        if (row.handle) {
          const r = assignment(main,row.id,prStages.includes(row.stage) ? 'pr' : 'issue');
          finished(main,r,row.handle);
          add(row,'handoff');
        } else { open++; add(row,'reconcile'); }
      } else if (!row.handle || loadTerminal(main,row.id,row.handle).address !== tab.address) {
        add(row,'reconcile');
      } else {
        const state = tab.status?.state;
        add(row, state === 'done' || state === 'blocked' ? 'question' :
          state === 'working' ? 'monitor' : 'inspect');
      }
      continue;
    }
    const issue = issues.get(row.issue);
    if (row.stage === 'done') continue;
    if (!issue || issue.state !== 'open') { add(row,'reconcile'); continue; }
    const pr = prs.get(row.issue);
    const tree = trees.some(s => s.startsWith('branch refs/heads/feature/' + row.issue + '-')
      || (s.startsWith('worktree ') && s.includes('/.worktrees/' + row.issue + '-')));
    if (row.stage === 'human' || row.stage === 'resume' || row.stage === 'supervise'
        || (pr && !prStages.includes(row.stage)) || (tree && !prStages.includes(row.stage))) {
      if (tree || pr || row.stage === 'resume') busy.push(row.paths);
      if (!pr && (tree || row.stage === 'resume')) writers++;
      add(row,row.stage === 'human' ? 'human' : pr ? 'supervise' : 'resume');
      continue;
    }
    if (prStages.includes(row.stage)) requireValid(pr === row.id);
    if (row.stage === 'implement' && (issue.sub_issues_summary?.total !== 0 ||
        !issue.labels.some(l => l.name === 'Refined'))) { held.push(row.issue); continue; }
    candidates.push(row);
  }
  for (const id of live.keys()) {
    busy.push([]);
    writers++;
    attention.push({ id, action:'reconcile' });
  }
  const priority = ['question','resume','handoff','reconcile','inspect','supervise','human','monitor'];
  attention.sort((a,b) => priority.indexOf(a.action) - priority.indexOf(b.action) || Number(a.id)-Number(b.id));
  const drain = open > grant.workers || writers > grant.implementations;
  let launch = null;
  candidates.sort((a,b) => actions.indexOf(b.stage) - actions.indexOf(a.stage) || Number(a.issue)-Number(b.issue));
  if (open < grant.workers && !drain) for (const row of candidates) {
    if (writer(row.stage) && (writers >= grant.implementations || busy.some(p => overlap(row.paths,p)))) continue;
    const deps = pages(grant.repo, '/' + row.issue + '/dependencies/blocked_by?per_page=100');
    if (!deps.every(d => d.state === 'closed')) { held.push(row.issue); continue; }
    launch = { id: row.id, stage: row.stage, issue: row.issue };
    break;
  }
  return { grant, open, writers, drain, attention, held, launch,
    unclassified: [...issues].filter(([id,i]) => i.state === 'open' && !rows.has(id)).map(([id]) => id) };
}

export function milestone(main, [op, number, ...args]) {
  host(main);
  requireValid(ticket(number));
  const log = history(main);
  const { grant, rows, append } = log;
  const [a,b,c] = args;
  const repo = repository(main);
  if (op === 'start') {
    requireValid(!grant && [1,3].includes(args.length) && ['review','merge','pull'].includes(a));
    const value = { number, repo, through:a, run:nonce(), ...limits(b,c) };
    members(value);
    append({ op, grant:value });
    return value;
  }
  requireValid(grant?.repo === repo && grant.number === number);
  if (op === 'end') {
    requireValid(!args.length && !snapshot(main,log).open && [...rows.values()].every(row =>
      grant.revoked || row.stage === 'done'));
    append({ op });
    return { ended:true };
  }
  requireValid(!grant.revoked);
  if (op === 'next' && !args.length) return snapshot(main,log);
  if (op === 'revoke' && !args.length) { append({op}); return grant; }
  if (op === 'limits' && args.length === 2) { append({op,limits:limits(a,b)}); return grant; }
  requireValid(op === 'set' && ticket(a) && actions.includes(b) && args.length === (prStages.includes(b) ? 3 : 2));
  const old = rows.get(a);
  const id = c ?? a;
  const r = assignment(main,id,c ? 'pr' : 'issue');
  requireValid(!old?.pending && members(grant).has(a));
  if (old?.handle) finished(main,assignment(main,old.id,prStages.includes(old.stage) ? 'pr' : 'issue'),old.handle);
  const row = { issue:a, id, stage:b, paths:pathsFromInput(), assignment:r.run };
  append({ op, row });
  return row;
}

// Legacy single-target coordination has no active milestone. With an active
// grant even a direct open must win the same reservation as the next pass.
export function admit(main, r, stage) {
  const log = history(main);
  if (!log.grant) return handle => handle;
  host(main);
  requireValid(!log.grant.revoked && log.grant.repo === r.repo);
  const next = snapshot(main,log).launch;
  requireValid(next?.id === r.id && next.stage === stage && log.rows.get(next.issue).assignment === r.run);
  log.append({ op:'reserve', issue:next.issue });
  return handle => {
    log.append({ op:'opened', issue:next.issue, handle });
    return handle;
  };
}
