import fs from 'node:fs';
import path from 'node:path';
import { readArtifact, readCapped } from '../../../codex/checkpoint.mjs';
import { assignment, command, fingerprint, nonce, plans, requireValid } from '../../../codex/handoff.mjs';

const defaultBudget = 400000;
// Keep any BOM in the decoded string so it cannot hide a changed file.
const utf8 = new TextDecoder('utf-8', { fatal: true, ignoreBOM: true });

function readText(fd) {
  const bytes = readCapped(fd);
  requireValid(bytes !== null);
  return utf8.decode(bytes);
}

function configuredBudget(main) {
  const dir = path.join(main, '.cenci');
  try {
    requireValid(fs.lstatSync(dir).isDirectory());
    const fd = fs.openSync(path.join(dir, 'config.json'),
      fs.constants.O_RDONLY | fs.constants.O_NOFOLLOW | fs.constants.O_NONBLOCK);
    try {
      requireValid(fs.fstatSync(fd).isFile());
      const config = JSON.parse(readText(fd));
      const value = config?.refinement?.contextBudget;
      if (value === undefined) return defaultBudget;
      requireValid(Number.isSafeInteger(value) && value > 0);
      return value;
    } finally {
      fs.closeSync(fd);
    }
  } catch (error) {
    if (error.code !== 'ENOENT') {
      console.error('orchestrate: cannot use refinement.contextBudget, using the ' + defaultBudget + '-token default.');
    }
    return defaultBudget;
  }
}

// The ordinary stop stays at 80%. Only a bounded close-out can use the
// reserve. Leave room for it even if its estimate exceeds the usual 20%.
export function refinementBudget(main, args) {
  const [used, window, next = '0', finish = '0'] = args;
  requireValid((args.length === 2 || args.length === 4) &&
    /^\d{1,9}$/.test(used) && /^[1-9]\d{0,8}$/.test(window) &&
    (args.length === 2 || /^[1-9]\d{0,8}$/.test(finish)));
  const limit = Math.min(configuredBudget(main), Number(window));
  if (next === 'finish') return Number(used) + Number(finish) < limit ? 'finish-only' : 'handoff';
  requireValid(/^\d{1,9}$/.test(next));
  const projected = Number(used) + Number(next);
  return projected >= limit * 0.8 || projected + Number(finish) >= limit ? 'handoff' : 'continue';
}

// Drafts are evidence only. Bind each revision to the checkout and live
// issue the worker investigated, including changes within one timestamp.
export function sourceBasis(main, r) {
  const issue = JSON.parse(command('gh', ['issue', 'view', r.id, '--repo', r.repo,
    '--json', 'number,title,body,state,updatedAt'], main));
  // The remote read can outlive an assignment change, even on the same run.
  requireValid(JSON.stringify(assignment(main, r.id)) === JSON.stringify(r));
  const head = command('git', ['rev-parse', '--verify', 'HEAD'], main);
  requireValid(/^(?:[a-f0-9]{40}|[a-f0-9]{64})$/.test(head) && issue.number === Number(r.id)
    && typeof issue.title === 'string' && typeof issue.body === 'string'
    && ['OPEN', 'CLOSED'].includes(issue.state) && typeof issue.updatedAt === 'string'
    && /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?Z$/.test(issue.updatedAt)
    && Number.isFinite(Date.parse(issue.updatedAt)));
  return fingerprint(JSON.stringify([r, head, issue.title, issue.body, issue.state, issue.updatedAt]));
}

const digest = value => typeof value === 'string' && /^[a-f0-9]{64}$/.test(value);
const text = value => typeof value === 'string' && value.trim().length > 0;
const sections = ['answers', 'decisions', 'assumptions', 'investigation', 'sizing',
  'specialist', 'sources', 'remaining'];

function packet(r, basis, previous, notes) {
  requireValid(digest(basis) && (previous === 'new' || digest(previous)));
  requireValid(Object.keys(notes).length === sections.length + 1
    && sections.every(key => Array.isArray(notes[key]) && notes[key].every(text))
    && notes.sources.length && notes.remaining.length && (notes.proposal === null || text(notes.proposal)));
  const data = { version: 1, status: 'draft', assignment: r, basis, previous, notes };
  const result = { ...data, digest: fingerprint(JSON.stringify(data)) };
  requireValid(Buffer.byteLength(JSON.stringify(result)) < (1 << 20));
  return result;
}

function parsePacket(r, raw) {
  const { basis, previous, notes } = JSON.parse(raw);
  const result = packet(r, basis, previous, notes);
  requireValid(raw === JSON.stringify(result));
  return result;
}

// One immutable successor per digest. Derive every path from checked data.
// Require the chain to account for every revision, including after a gap.
function latest(main, r) {
  const dir = plans(main);
  const prefix = '.refine-' + r.id + '-' + r.run + '.draft-';
  const records = new Set(fs.readdirSync(dir).filter(name => name.startsWith(prefix)));
  let draft;
  for (;;) {
    const previous = draft?.digest ?? 'new';
    const name = prefix + previous + '.json';
    if (!records.size) return { draft, file: path.join(dir, name) };
    requireValid(records.delete(name));
    const { content } = readArtifact(main, '.plans/' + name, 'refinement draft');
    draft = parsePacket(r, utf8.decode(content));
    requireValid(draft.previous === previous);
  }
}

export function uncheckpointed(main, r) {
  if (r.refiner !== 'codex') return false;
  const dir = path.join(plans(main), 'codex');
  const parent = fs.lstatSync(dir, { throwIfNoEntry: false });
  if (!parent) return false;
  requireValid(parent.isDirectory());
  const file = fs.lstatSync(path.join(dir, 'refine-' + r.id + '.md'), { throwIfNoEntry: false });
  requireValid(!file || file.isFile());
  return Boolean(file);
}

export function resumeRefinement(main, r, expected, section) {
  requireValid(expected === undefined || digest(expected));
  requireValid(section === undefined || sections.includes(section) || section === 'proposal');
  const current = { basis: sourceBasis(main, r), uncheckpointed: uncheckpointed(main, r) };
  const { draft } = latest(main, r);
  requireValid(expected === undefined || expected === draft?.digest);
  if (!draft) return { ...current, status: 'empty' };
  // First show the size. Loading evidence costs context and requires a pin.
  const bytes = Buffer.byteLength(JSON.stringify(draft.notes));
  const result = { ...current, digest: draft.digest, bytes };
  if (draft.basis !== current.basis) {
    // A partial issue write can itself make the source stale. Allow a
    // deliberate comparison of one pinned field, never an automatic restore.
    if (expected && section) result.reviewOnly = { [section]: draft.notes[section] };
    return { ...result, status: 'stale' };
  }
  if (expected) result.notes = section ? { [section]: draft.notes[section] } : draft.notes;
  return { ...result, status: 'draft' };
}

// Read-only even in Plan mode. The coordinator transports the complete
// packet as data and independently verifies its digest before publication.
export function packRefinement(main, r, basis, previous) {
  const update = JSON.parse(readText(0));
  requireValid(Object.hasOwn(update, 'remaining'));
  requireValid(basis === sourceBasis(main, r));
  const { draft } = latest(main, r);
  requireValid(previous === (draft?.digest ?? 'new'));
  // Carry only sections covered by the verified predecessor on the same
  // sources. A retry of an acknowledged update needs no new revision.
  const prior = draft?.basis === basis ? draft.notes : undefined;
  const notes = { ...prior, ...update };
  if (prior && JSON.stringify(notes) === JSON.stringify(prior)) return draft;
  return packet(r, basis, previous, notes);
}

// A compact JSON packet has no literal newlines. Undo terminal wrapping
// and the code block's indentation. The exact packet must still verify.
function capturedPacket(screen, expected) {
  requireValid(digest(expected));
  const prefix = '{"version":1,"status":"draft",';
  let indent = '';
  const line = screen.split(/\r?\n/).map(row => {
    // Each snapshot can have different padding. Spaces inside notes are data.
    const start = row.indexOf(prefix);
    if (start >= 0) {
      const padding = row.slice(0, start);
      // The client can render a bullet only on the first row and
      // substitute spaces in the same columns on continuation rows.
      indent = /^[ \t]*[•●][ \t]+$/.test(padding) ? ' '.repeat(start)
        : /^[ \t]*$/.test(padding) ? padding : '';
      return row.slice(start);
    }
    return row.startsWith(indent) ? row.slice(indent.length) : row;
  }).join('');
  const suffix = ',"digest":"' + expected + '"}';
  const end = line.lastIndexOf(suffix);
  const start = line.lastIndexOf(prefix, end);
  requireValid(start >= 0 && end > start);
  return line.slice(start, end + suffix.length);
}

// Plan mode cannot stage a file. Armoring compact JSON removes all
// whitespace from the alphabet, including whitespace within string values.
export function encodePacket(packet) {
  return packet.digest + ':' + Buffer.from(JSON.stringify(packet)).toString('base64') + ':end';
}

function decodePacket(screen, expected) {
  requireValid(digest(expected));
  const normalized = screen.replace(/\s/g, '');
  const marker = expected + ':';
  const start = normalized.lastIndexOf(marker);
  const end = normalized.indexOf(':end', start);
  requireValid(start >= 0 && end > start);
  const encoded = normalized.slice(start + marker.length, end);
  const bytes = Buffer.from(encoded, 'base64');
  requireValid(bytes.toString('base64') === encoded);
  return utf8.decode(bytes);
}

// The delegated Default-mode worker can stage bytes in the shared checkout.
// Only save-refine publishes an acknowledged revision into the draft chain.
function transferFile(handle, pin) {
  requireValid(/^[a-f0-9]{32}$/.test(handle) && digest(pin));
  return '.plans/.transfer-' + handle + '-' + pin + '.json';
}

export function stagedPacket(main, handle, pin) {
  return utf8.decode(readArtifact(main, transferFile(handle, pin), 'staged refinement').content);
}

export function stageRefinement(main, handle, packet) {
  const raw = JSON.stringify(packet);
  const file = path.join(main, transferFile(handle, packet.digest));
  try {
    publish(main, file, raw);
  } catch (error) {
    if (error.code !== 'EEXIST') throw error;
  }
  requireValid(stagedPacket(main, handle, packet.digest) === raw);
  return packet.digest;
}

export function saveRefinement(main, r, verifyWorker, input, expected, mode) {
  const raw = input === undefined ? readText(0).trim()
    : mode === 'staged' ? input : mode === 'encoded' ? decodePacket(input, expected) : capturedPacket(input, expected);
  const next = parsePacket(r, raw);
  requireValid(expected === undefined || next.digest === expected);
  requireValid(next.basis === sourceBasis(main, r));
  const { draft, file } = latest(main, r);
  verifyWorker();
  if (draft?.digest === next.digest) return next.digest;
  requireValid(next.previous === (draft?.digest ?? 'new'));
  publish(main, file, raw);
  requireValid(latest(main, r).draft?.digest === next.digest);
  return next.digest;
}

export function publish(main, file, raw) {
  // Link a complete, synced file without replacing a concurrent winner.
  // A crash before publication leaves only an ignored, unreferenced temp.
  const temp = path.join(plans(main), '.draft-' + nonce() + '.tmp');
  const fd = fs.openSync(temp, 'wx', 0o600);
  try {
    try {
      fs.writeFileSync(fd, raw);
      fs.fsyncSync(fd);
    } finally {
      fs.closeSync(fd);
    }
    requireValid(fs.realpathSync(plans(main)) === path.dirname(file));
    fs.linkSync(temp, file);
  } finally {
    fs.unlinkSync(temp);
  }
}
