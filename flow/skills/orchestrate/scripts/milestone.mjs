// The foreground coordinator owns the decisions. Recheck external facts at
// admission and serialize contenders with an immutable, repository-wide log.
import fs from 'node:fs';
import path from 'node:path';
import { assignment, command, createRecord, fingerprint, nonce, plans, readRecord, requireValid, ticket }
  from '../../../codex/handoff.mjs';
import { core, finished, loadTerminal, prStages, reclaim, terminalName, workerAttention } from './herdr.mjs';
import { resumeDigest } from './invocation.mjs';

const actions = ['refine', 'implement', 'human', 'done', 'removed', 'resume', 'supervise', ...prStages];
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
      else if (event.op === 'note') rows.get(event.issue).note = event.note;
      else if (event.op === 'reuse') rows.get(event.issue).reuse = event.reuse;
      else {
        const row = rows.get(event.issue);
        if (event.op === 'abort') {
          requireValid(row.pending);
          row.pending = false;
          row.aborted = event.address;
        } else if (event.op === 'reserve') {
          row.pending = true;
          row.reservation = event.reservation;
          row.command = event.command;
        }
        else {
          requireValid((event.op === 'opened' && row.pending) ||
            (event.op === 'recover' && !row.handle));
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
  if (grant && readRecord(stopFile(main,grant.run))) grant.revoked = true;
  return { grant, rows, append };
}

const stopFile = (main,run) => path.join(plans(main), '.milestone-stopped-' + run);

export function activeRun(main, r, stage, handle) {
  const { grant, rows } = history(main);
  if (!grant) return;
  const row = [...rows.values()].find(item => item.assignment === r.run);
  requireValid(!grant.revoked && grant.repo === r.repo && row?.stage === stage &&
    (handle ? row.handle === handle : row.reservation && (row.pending || row.handle)) &&
    members(grant).get(row.issue)?.state === 'open');
  return { milestone:grant.run, reservation:row.reservation };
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
  // Filter on each page so bodies and unrelated fields never consume the
  // helper's bounded stdout buffer. gh disallows --slurp with --jq.
  const filter = endpoint.startsWith('?')
    ? 'map(select(.pull_request==null)|{number,state,sub_issues_summary,milestone:{number:.milestone.number},labels:[.labels[]|{name}]})'
    : 'map({state})';
  const result = command('gh', ['api', 'repos/' + repo + '/issues' + endpoint,
    '--paginate', '--jq', filter + '|tojson']).split('\n').map(line => JSON.parse(line));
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
    '--limit','1000','--json','number,headRefName,closingIssuesReferences']));
  requireValid(Array.isArray(prs) && prs.length < 1000);
  const map = new Map();
  for (const pr of prs) {
    requireValid(ticket(String(pr.number)) && Array.isArray(pr.closingIssuesReferences));
    const ids = new Set();
    const branch = /^feature\/([1-9]\d*)-/.exec(pr.headRefName);
    if (branch) ids.add(branch[1]);
    for (const issue of pr.closingIssuesReferences) {
      requireValid(ticket(String(issue.number)));
      requireValid(typeof issue.url === 'string');
      if (issue.url.toLowerCase() === 'https://github.com/' + repo + '/issues/' + issue.number)
        ids.add(String(issue.number));
    }
    for (const id of ids) {
      map.set(id, map.has(id) ? 'multiple' : String(pr.number));
    }
  }
  return map;
}

function checkouts(main) {
  return command('git', ['worktree','list','--porcelain','-z'], main).split('\0\0').map(row => row.split('\0'));
}

function matching(trees, issue) {
  return trees.filter(fields => fields.some(s => s.startsWith('branch refs/heads/feature/' + issue + '-')
    || (s.startsWith('worktree ') && s.includes('/.worktrees/' + issue + '-'))));
}

// A plan may be authorized before Phase 2 ever ran. Pin the absence of a
// checkout too, so a newly arrived writer cannot turn this into an attach.
function beforeFirstCheckout(main, issue) {
  const check = JSON.parse(command('cenci', ['pipeline','plan-check',issue,'--require-authorized'], main));
  const p = check.pipeline;
  const digest = check.plan?.authorizedSha256;
  requireValid(['resume','stale'].includes(check.decision) && check.plan?.ticketId === Number(issue)
    && typeof digest === 'string' && /^[a-f0-9]{64}$/.test(digest)
    && Array.isArray(check.artifacts) && check.artifacts.length === 1
    && typeof check.artifacts[0] === 'string' && check.artifacts[0].trim()
    && Array.isArray(check.warnings) && !check.warnings.length
    && Array.isArray(check.errors) && !check.errors.length
    && ['waiting_for_plan_approval','plan_approved'].includes(p?.stage) && p.worktreeRegistered === false
    && p.worktreePath === undefined && p.branch === undefined && p.prUrl === undefined && p.prNumber === undefined);
  return digest;
}

function snapshot(main, log) {
  const { grant, rows } = log;
  const issues = members(grant);
  const prs = pullRequests(grant.repo);
  const trees = checkouts(main);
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
    // Core ls is a summary. Only get carries the PID and creation time.
    requireValid(/^t[a-z0-9]+$/.test(tab.address));
    const detail = JSON.parse(core('get',tab.address,'--json'));
    requireValid(detail.address === tab.address && detail.name === tab.name && detail.state === 'live');
    live.set(r.id, detail);
    open++;
  }
  const add = (row, action, extra) => attention.push({ id: row.id, issue: row.issue, stage: row.stage,
    handle: row.handle, action, ...extra });
  for (const row of rows.values()) {
    const tab = live.get(row.id);
    live.delete(row.id);
    if (row.pending || tab || row.handle) {
      let action;
      if (tab) {
        try {
          const rec = loadTerminal(main,row.id,row.handle);
          requireValid(rec.stage === row.stage && rec.run === row.assignment);
          action = workerAttention(tracked.get(tab.name), rec, tab);
        } catch {
          busy.push([]);
          writers++;
          add(row,'reconcile');
          continue;
        }
      }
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
      } else if (action) add(row,action);
      continue;
    }
    if (row.aborted) { add(row,'reconcile'); continue; }
    const issue = issues.get(row.issue);
    if (row.stage === 'removed' || row.stage === 'done') {
      if (row.stage === 'removed' ? issue : !issue || issue.state === 'open' && grant.through !== 'review')
        add(row,'reconcile');
      continue;
    }
    if (!issue || issue.state !== 'open') { add(row,'reconcile'); continue; }
    const pr = prs.get(row.issue);
    const matches = matching(trees,row.issue);
    const tree = matches.length > 0;
    if (row.reuse && row.reuse.tree !== fingerprint(JSON.stringify(matches))) {
      busy.push(row.paths);
      add(row,'reconcile');
      continue;
    }
    if (row.stage === 'human' || row.stage === 'resume' || row.stage === 'supervise'
        || (pr && !prStages.includes(row.stage)) || (tree && !row.reuse && !prStages.includes(row.stage))) {
      const repairing = pr && [...rows.values()].some(other => other.id === pr && prStages.includes(other.stage));
      if (!repairing && (tree || pr || row.stage === 'resume')) busy.push(row.paths);
      if (!pr && (tree || row.stage === 'resume')) writers++;
      add(row,row.stage === 'human' ? 'human' : pr ? 'supervise' : 'resume');
      continue;
    }
    if (prStages.includes(row.stage) && pr !== row.id) { add(row,'reconcile'); continue; }
    const labels = new Set(issue.labels.map(l => l.name.toLowerCase()));
    if (!prStages.includes(row.stage)) {
      const heldLabels = ['input needed','in review','implemented','dispatch-failed','plan-invalid','reconcile-stuck'];
      if (!row.reuse || row.reuse.first) heldLabels.push('working');
      if (heldLabels.some(label => labels.has(label)) || (row.reuse?.first && !labels.has('planned'))) {
        busy.push(row.paths);
        if (labels.has('working')) writers++;
        add(row,'reconcile');
        continue;
      }
      if (!row.reuse && labels.has('planned')) {
        // A Planned label alone says nothing about authorization. Offer a
        // verified resume, keeping the reservation and admission checks.
        busy.push(row.paths);
        try {
          const r = assignment(main, row.id);
          requireValid(!grant.revoked && row.stage === 'implement' && row.assignment === r.run
            && r.implementer === 'claude' && issue.sub_issues_summary?.total === 0);
          add(row,'resume',{ authorizedSha256:beforeFirstCheckout(main,row.issue) });
        } catch {
          add(row,'reconcile');
        }
        continue;
      }
      if (row.stage === 'implement' && (issue.sub_issues_summary?.total !== 0 ||
          !(labels.has('refined') || (row.reuse && labels.has('planned'))))) {
        held.push(row.issue);
        continue;
      }
    }
    candidates.push(row);
  }
  for (const id of live.keys()) {
    busy.push([]);
    writers++;
    attention.push({ id, action:'reconcile' });
  }
  const priority = ['question','resume','handoff','reconcile','inspect','supervise','human'];
  attention.sort((a,b) => priority.indexOf(a.action) - priority.indexOf(b.action) || Number(a.id)-Number(b.id));
  const drain = open > grant.workers || writers > grant.implementations;
  let launch = null;
  candidates.sort((a,b) => Number(!!b.reuse) - Number(!!a.reuse) ||
    actions.indexOf(b.stage) - actions.indexOf(a.stage) || Number(a.issue)-Number(b.issue));
  if (!grant.revoked && open < grant.workers && !drain) for (const row of candidates) {
    if (writer(row.stage) && (writers >= grant.implementations || busy.some(p => overlap(row.paths,p)))) continue;
    const deps = pages(grant.repo, '/' + row.issue + '/dependencies/blocked_by?per_page=100');
    if (!deps.every(d => d.state === 'closed')) { held.push(row.issue); continue; }
    launch = { id: row.id, stage: row.stage, issue: row.issue };
    break;
  }
  return { grant, open, writers, drain, attention, held, launch, progress:Object.fromEntries(rows),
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
    const state = snapshot(main,log);
    requireValid(!args.length && !state.open && (grant.revoked ||
      (!state.unclassified.length && !state.attention.length &&
       [...rows.values()].every(row => ['done','removed'].includes(row.stage)))));
    if (!grant.revoked) createRecord(stopFile(main,grant.run),{ ended:true });
    append({ op });
    return { ended:true };
  }
  if (op === 'next' && !args.length) return snapshot(main,log);
  if (op === 'recover' && args.length === 1) {
    const row = rows.get(a);
    requireValid(row && !row.handle && !row.aborted && (writer(row.stage) || row.stage === 'refine'));
    const r = assignment(main,row.id,prStages.includes(row.stage) ? 'pr' : 'issue');
    requireValid(r.run === row.assignment);
    if (row.pending && !readRecord(path.join(plans(main), '.reservation-' + row.reservation))) {
      // An audit can exit before registration. Only an immutable match of the
      // exact reserved argv (including its nonce) can retire the reservation.
      const { terminals } = JSON.parse(core('ls','--all','--json'));
      const matching = terminals.filter(tab => tab.name === terminalName(r));
      requireValid(matching.every(tab => tab.state === 'finished'));
      const failed = matching.filter(tab => {
        requireValid(/^t[a-z0-9]+$/.test(tab.address));
        const detail = JSON.parse(core('get',tab.address,'--json'));
        return detail.address === tab.address && detail.name === tab.name && detail.state === 'finished'
          && detail.reason === 'exited' && Number.isInteger(detail.exit_code) && detail.exit_code !== 0
          && Array.isArray(detail.argv) && fingerprint(JSON.stringify(detail.argv)) === row.command;
      });
      requireValid(failed.length === 1 && !readRecord(path.join(plans(main), '.reservation-' + row.reservation)));
      append({ op:'abort', issue:a, address:failed[0].address });
      return { status:'exited-before-registration' };
    }
    const handle = reclaim(main,r,row.stage,grant.run,row.reservation);
    append({ op, issue:a, handle });
    return { handle };
  }
  requireValid(!grant.revoked);
  if (op === 'revoke' && !args.length) {
    createRecord(stopFile(main,grant.run),{ revoked:true, at:new Date().toISOString() });
    append({op});
    return grant;
  }
  if (op === 'limits' && args.length === 2) { append({op,limits:limits(a,b)}); return grant; }
  if (op === 'note' && args.length === 1) {
    const note = fs.readFileSync(0,'utf8').trim();
    requireValid(rows.has(a) && note && !/[\p{C}]/u.test(note) && Buffer.byteLength(note) <= 1024);
    append({ op, issue:a, note });
    return { recorded:true };
  }
  if (op === 'authority' && args.length === 2) {
    const row = rows.get(a);
    requireValid(row && !row.pending && !row.aborted && !['human','resume','refine','removed'].includes(row.stage)
      && members(grant).has(a) && (grant.through === 'pull' || grant.through === 'merge' && b === 'merge')
      && ['merge','pull'].includes(b));
    if (row.handle) finished(main,assignment(main,row.id,prStages.includes(row.stage) ? 'pr' : 'issue'),row.handle);
    return grant;
  }
  if (op === 'reuse' && args.length === 2) {
    const row = rows.get(a);
    requireValid(row?.stage === 'implement' && !row.pending && !row.handle && /^[a-f0-9]{64}$/.test(b));
    const trees = matching(checkouts(main),a);
    if (!trees.length) {
      requireValid(assignment(main,a).implementer === 'claude');
      requireValid(beforeFirstCheckout(main,a) === b);
      append({ op, issue:a, reuse:{ tree:fingerprint(JSON.stringify(trees)), plan:b, first:true } });
      return { pinned:true };
    }
    requireValid(trees.length === 1 && trees[0].length === 3);
    const [where,head,branch] = trees[0];
    const dir = where.slice('worktree '.length);
    requireValid(where.startsWith('worktree ' + main + '/.worktrees/' + a + '-') &&
      fs.realpathSync(dir) === dir && /^HEAD [a-f0-9]{40,64}$/.test(head)
      && branch === 'branch refs/heads/feature/' + path.basename(dir));
    append({ op, issue:a, reuse:{ tree:fingerprint(JSON.stringify(trees)), plan:b } });
    return { pinned:true };
  }
  requireValid(op === 'set' && ticket(a) && actions.includes(b) && args.length === (prStages.includes(b) ? 3 : 2));
  const old = rows.get(a);
  const id = c ?? a;
  const r = assignment(main,id,c ? 'pr' : 'issue');
  const member = members(grant).has(a);
  requireValid(!old?.pending && (b === 'removed' ? old && !member : member) &&
    ![...rows.values()].some(other => other.issue !== a && other.id === id));
  if (old?.handle) finished(main,assignment(main,old.id,prStages.includes(old.stage) ? 'pr' : 'issue'),old.handle);
  const row = { issue:a, id, stage:b, paths:pathsFromInput(), assignment:r.run };
  append({ op, row });
  return row;
}

// Legacy single-target coordination has no active milestone. With an active
// grant even a direct open must win the same reservation as the next pass.
export function admit(main, r, stage, invocation, argv) {
  const log = history(main);
  if (!log.grant) return handle => handle;
  host(main);
  requireValid(!log.grant.revoked && log.grant.repo === r.repo);
  const reuse = log.rows.get(r.id)?.reuse;
  if (stage === 'implement' && reuse?.first) requireValid(beforeFirstCheckout(main,r.id) === reuse.plan);
  const next = snapshot(main,log).launch;
  requireValid(next?.id === r.id && next.stage === stage && log.rows.get(next.issue).assignment === r.run);
  if (stage === 'implement' && reuse) requireValid(resumeDigest(main,r,invocation) === reuse.plan);
  const reservation = nonce();
  argv.push('--reservation=' + reservation);
  log.append({ op:'reserve', issue:next.issue, reservation, command:fingerprint(JSON.stringify(argv)) });
  return handle => {
    const latest = history(main);
    const row = latest.rows.get(next.issue);
    requireValid(latest.grant?.run === log.grant.run && row?.pending && row.reservation === reservation);
    latest.append({ op:'opened', issue:next.issue, handle });
    return handle;
  };
}
