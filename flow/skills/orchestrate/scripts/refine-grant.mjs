// Refinement delegation is host authority, never a human approval. Keep the
// source artifact and creation ledger intact through a change of authority.
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { refinementEvidence, replaceRefinement, revisionPath, readArtifact } from '../../../codex/checkpoint.mjs';
import { createRecord, delegatedHeader, fingerprint, plans, readRecord, refinementGrant,
  requireDelegationPolicy, requireValid } from '../../../codex/handoff.mjs';
import { channel } from './herdr.mjs';
import { publish, resumeRefinement, sourceBasis } from './refinement.mjs';

export function inspectRefinement(main, r) {
  requireValid(r.refiner === 'codex');
  const current = refinementEvidence(main, r.id);
  if (current) {
    const { state, delegated, artifact } = current;
    const owner = delegated ? artifact.content.toString().match(/ handle=([a-f0-9]{32}) /)[1] : null;
    return { status: state.status, pin: state.planDigest, planPath: state.planPath, owner };
  }
  const { status, digest, uncheckpointed } = resumeRefinement(main, r);
  // A stale predecessor is evidence only. packRefinement requires all
  // fields afresh when its basis differs, and never inherits stale notes.
  requireValid(!uncheckpointed);
  return { status, pin: digest ?? 'new' };
}

function actor() {
  const { HC_TERMINAL_ID: terminal, CODEX_THREAD_ID: thread, CLAUDE_CODE_SESSION_ID: session } = process.env;
  if (terminal) {
    requireValid(/^t[a-z0-9]+$/.test(terminal));
    return 'core-' + terminal;
  }
  const id = thread || session;
  requireValid(typeof id === 'string' && /^[a-zA-Z0-9-]{8,64}$/.test(id));
  return (thread ? 'codex-' : 'claude-') + fingerprint(id);
}

export function checkSource(main, r, grant) {
  const evidence = inspectRefinement(main, r);
  requireValid(evidence.pin === grant.pin && evidence.status === grant.status
    && sourceBasis(main, r) === grant.basis);
}

export function grantRefinement(main, r, handle, pin) {
  requireDelegationPolicy(main);
  const { status, pin: expected, owner } = inspectRefinement(main, r);
  requireValid(pin === expected && ['empty', 'draft', 'stale', 'planned', 'needs-input'].includes(status));
  if (owner) {
    const prior = path.join(plans(main), '.terminal-' + owner + '.grant');
    // Pre-grant artifacts are already read-only to current workers.
    requireValid(owner !== handle && (!readRecord(prior) || readRecord(prior + '.revoked')));
  }
  const basis = sourceBasis(main, r);
  const live = channel(main, r, 'refine', 'codex', handle);
  requireValid(live?.status?.state === 'idle' && live.status.app === 'codex'
    && live.ready.delivery === 1 && !readRecord(live.attempt));
  const file = path.join(plans(main), '.terminal-' + handle + '.grant');
  const current = readRecord(file);
  const value = { scope: 'refinement-only', assignment: fingerprint(JSON.stringify(r)),
    handle, fingerprint: live.ready.fingerprint, actor: actor(), at: current?.at ?? new Date().toISOString(),
    status, pin, basis };
  if (!current) createRecord(file, value);
  const grant = refinementGrant(main, r, handle);
  requireValid(JSON.stringify(grant) === JSON.stringify(value));
  return { status, pin, actor: grant.actor, at: grant.at };
}

export function revokeRefinement(main, r, handle) {
  const grant = refinementGrant(main, r, handle, true);
  const file = path.join(plans(main), '.terminal-' + handle + '.grant.revoked');
  const pin = fingerprint(JSON.stringify(grant));
  if (!readRecord(file)) createRecord(file, { grant: pin, actor: actor(), at: new Date().toISOString() });
  requireValid(readRecord(file).grant === pin);
  return 'revoked';
}

function template(size) {
  const doc = fs.readFileSync(fileURLToPath(new URL('../../../docs/ticket-sizing.md', import.meta.url)), 'utf8');
  const bound = doc.split('### The bound lines, verbatim')[1].split('### Size Estimate: ' + size + '\n')[1].split('\n')[0];
  requireValid(bound.startsWith('Bound: '));
  return { doc, bound };
}

// Use the original digest and one numbered child as the edit specification.
// No free-form replacement text, inferred sibling order or size change.
function repairChild(text, k) {
  const lines = text.split('\n');
  const indices = re => lines.flatMap((line, i) => re.test(line) ? [i] : []);
  const split = indices(/^### Suggested Split\r?$/);
  const choices = indices(/^## Choices\r?$/);
  requireValid(split.length === 1 && choices.length === 1 && split[0] < choices[0]);
  const slots = indices(/^\*\*Ticket /).filter(i => i > split[0] && i < choices[0]);
  requireValid(slots.length >= 2 && k <= slots.length && slots.every((i, j) =>
    lines[i].startsWith('**Ticket ' + (j + 1) + ' (' + (j + 1) + '/' + slots.length + '): ')));
  const start = slots[k - 1], end = slots[k] ?? choices[0];
  const sizes = indices(/^### Size\r?$/).filter(i => i > start && i < end);
  const series = indices(/^Series: /).filter(i => i > start && i < end);
  requireValid(sizes.length === 1 && series.length === 1 && series[0] === start + 1);
  const s = series[0], b = sizes[0] + 1;
  const prefix = 'Series: (' + k + '/' + slots.length + ') ';
  requireValid(lines[s].startsWith(prefix) && /^[-–—] (?:independent|previous: .+ \| next: .+)\r?$/.test(lines[s].slice(prefix.length)));
  requireValid(b + 1 < end && /^### Sizing Evidence\r?$/.test(lines[b + 1]));
  const match = /^([SM]) [-–—] Bound: (.+?)( Rationale: \S.*\r?)$/.exec(lines[b]);
  requireValid(match && !/Rationale:|\(P\d+\)|#|depends on|ticket \d/i.test(match[2]));
  lines[b] = match[1] + ' — ' + template(match[1]).bound + match[3];
  lines[s] = prefix + '—' + lines[s].slice(prefix.length + 1);
  const revised = lines.join('\n');
  requireValid(revised !== text);
  return revised;
}

// Only replace a size template. Never take a replacement body from stdin:
// dependency lists, child identities, nonces, criteria and ownership cannot
// silently change during a mechanical repair.
function repair(text) {
  const lines = text.split('\n');
  const heading = lines.findIndex(line => /^### Size Estimate: [SML]\r?$/.test(line));
  requireValid(heading >= 0 && /^Bound: /.test(lines[heading + 1])
    && /^Rationale: /.test(lines[heading + 2]));
  const size = lines[heading].trimEnd().at(-1);
  let { doc, bound } = template(size);
  if (size === 'L') {
    const children = text.split(/^### Suggested Split\r?$/m);
    requireValid(children.length === 2);
    const slots = children[1].split(/^\*\*Ticket /m).slice(1);
    requireValid(slots.length >= 2 && slots.every((slot, index) => {
      const positions = slot.split(/^### Size\r?\n/m);
      const k = index + 1;
      return slot.startsWith(k + ' (' + k + '/' + slots.length + '): ')
        && positions.length === 2 && /^[SM] — Bound: /.test(positions[1]);
    }));
    const sentence = doc.split('## Split parents')[1].match(/^split parent: .+$/m)?.[0];
    requireValid(sentence && bound.includes('<reason>'));
    bound = bound.replace('<reason>', sentence);
  }
  requireValid(lines[heading + 1].trimEnd() !== bound);
  lines[heading + 1] = bound + (lines[heading + 1].endsWith('\r') ? '\r' : '');
  return lines.join('\n');
}

function immutable(main, rel, raw) {
  try {
    publish(main, path.join(main, rel), raw);
  } catch (error) {
    if (error.code !== 'EEXIST') throw error;
  }
  requireValid(readArtifact(main, rel, 'revision').digest === fingerprint(raw));
}

export function reviseRefinement(main, r, handle, pin, kind) {
  const child = /^repair-child-([1-9]\d{0,5})$/.exec(kind);
  requireValid(/^[a-f0-9]{64}$/.test(pin) && (child || ['adopt', 'repair'].includes(kind)));
  const header = delegatedHeader(main, r.id, handle);
  const grant = refinementGrant(main, r, handle);
  const { state, raw, artifact } = refinementEvidence(main, r.id);
  const file = path.join(plans(main), '.refine-' + r.run + '-' + pin + '.revision');
  const prior = readRecord(file);
  const record = { handle, kind, from: pin, to: state.planDigest, grant: fingerprint(JSON.stringify(grant)) };
  const result = digest => ({ planPath: revisionPath(r.id, digest), planDigest: digest });
  if (prior && state.planDigest !== pin) {
    requireValid(state.planPath === revisionPath(r.id, state.planDigest)
      && JSON.stringify(record) === JSON.stringify(prior));
    return result(state.planDigest);
  }
  requireValid(state.planDigest === pin && ['planned', 'needs-input'].includes(state.status) && !state.lastCompletedGate);
  const original = new TextDecoder('utf-8', { fatal: true, ignoreBOM: true }).decode(artifact.content);
  const sameWorker = original.startsWith(header + '\n') || original.startsWith(header + '\r\n');
  if (sameWorker) requireValid(kind !== 'adopt');
  else checkSource(main, r, grant);
  const revised = original.replace(/^CENCI-HANDOFF [^\r\n]+/m, header);
  const proposal = child ? repairChild(revised, Number(child[1])) : kind === 'repair' ? repair(revised) : revised;
  // Even a pending creation nonce may have reached GitHub. Keep the child
  // bytes fixed once the creation ledger exists, including across retries.
  const checkLedger = () => {
    if (child) requireValid(!fs.lstatSync(path.join(plans(main), '.refine-' + r.id + '.checkpoint.json'),
      { throwIfNoEntry: false }));
  };
  checkLedger();
  const next = result(fingerprint(proposal));
  immutable(main, '.plans/.refine-' + r.run + '-' + fingerprint(raw) + '.snapshot', raw);
  immutable(main, next.planPath, proposal);
  record.to = next.planDigest;
  if (!prior) createRecord(file, record);
  requireValid(JSON.stringify(readRecord(file)) === JSON.stringify(record));
  replaceRefinement(main, r.id, raw, next.planDigest, () => {
    requireValid(header === delegatedHeader(main, r.id, handle));
    checkLedger();
  });
  return next;
}
