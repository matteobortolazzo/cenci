// Read-only entry checks. The pipeline alone grants or consumes authorization.
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import { readArtifact } from './checkpoint.mjs';
import { requireValid } from './handoff.mjs';

const read = (command, ...args) => execFileSync(command, args, {
  encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'],
}).trim();

function policy(main) {
  let raw;
  for (const dir of ['.cenci', '.claude']) {
    const layer = fs.lstatSync(path.join(main, dir), { throwIfNoEntry: false });
    if (!layer) continue;
    requireValid(layer.isDirectory());
    const file = path.join(main, dir, 'config.json');
    try {
      requireValid(fs.realpathSync(file) === file && fs.statSync(file).isFile());
      raw = fs.readFileSync(file, 'utf8');
      break;
    } catch (error) {
      if (error.code !== 'ENOENT' || fs.lstatSync(file, { throwIfNoEntry: false })) throw error;
    }
  }
  const config = JSON.parse(raw);
  requireValid(config && typeof config === 'object' && !Array.isArray(config));
  const pin = process.env.CENCI_ATTENDED;
  let attended = pin === '1', warning;
  if (pin === undefined) {
    try {
      const status = JSON.parse(read('cenci', 'planning', 'attended', 'status', '--json'));
      requireValid(typeof status.attended === 'boolean');
      attended = status.attended;
    } catch {
      warning = "Attended check failed (status unavailable) — using this repo's `planning.autonomy` instead.";
    }
  }
  return {
    resolvedAutonomy: !attended && config.planning?.autonomy === 'lean' ? 'lean' : 'interactive',
    unattended: pin === '0' && process.env.CENCI_ATTENDED_ORIGIN !== 'host-config',
    warning,
  };
}

function inspect(main, id, file) {
  requireValid(/^[1-9][0-9]{0,14}$/.test(id));
  requireValid(file.startsWith('.plans/' + id + '-') && /^\.plans\/\d+-[A-Za-z0-9._-]+\.md$/.test(file)
    && !file.includes('..'));
  const { digest, content } = readArtifact(main, file, file);
  requireValid(!/^\s*CENCI-HANDOFF\b/m.test(content.toString()));
  return digest;
}

function pinPlan(main, id, file, digest) {
  requireValid(/^[a-f0-9]{64}$/.test(digest));
  requireValid(inspect(main, id, file) === digest);
  const check = JSON.parse(read('cenci', 'pipeline', 'plan-check', id, '--require-authorized'));
  // Authorization survives publication. Recheck lifecycle independently
  // because another session can finish between discovery and this call.
  const stage = check.pipeline?.stage;
  requireValid(['waiting_for_plan_approval', 'plan_approved', 'executed', 'reviewed', 'finalized'].includes(stage)
    && check.pipeline.prUrl === undefined && check.pipeline.prNumber === undefined);
  requireValid(['resume', 'stale'].includes(check.decision) && String(check.plan.ticketId) === id
    && check.plan.authorizedSha256 === digest && Array.isArray(check.errors) && !check.errors.length
    && Array.isArray(check.warnings) && !check.warnings.length
    && Array.isArray(check.artifacts) && check.artifacts.length === 1
    && check.artifacts[0] === path.join(main, file));
  requireValid(inspect(main, id, file) === digest);
  return check;
}

try {
  const [op, ...args] = process.argv.slice(2);
  const main = path.dirname(fs.realpathSync(read('git', 'rev-parse', '--path-format=absolute', '--git-common-dir')));
  requireValid(process.cwd() === main);
  if (op === 'inspect' && args.length === 2) {
    console.log(inspect(main, ...args));
  } else {
    requireValid((op === 'policy' && !args.length) || (op === 'pin' && args.length === 3));
    console.log(JSON.stringify(op === 'policy' ? policy(main) : pinPlan(main, ...args)));
  }
} catch {
  console.error('Cannot verify implementation policy or authorized plan. Check the main checkout, configuration and pipeline plan-check --require-authorized result.');
  process.exitCode = 1;
}
