// Emit or compare the exact final bundle, including CRLF and any missing
// final newline. The caller owns candidate assembly and atomic replacement.
import fs from 'node:fs';
import path from 'node:path';

function tail(file) {
  const fd = fs.openSync(file, fs.constants.O_RDONLY | fs.constants.O_NOFOLLOW | fs.constants.O_NONBLOCK);
  try {
    const stat = fs.fstatSync(fd);
    if (!stat.isFile() || stat.nlink !== 1 || stat.size > 1048576) throw Error();
    const data = fs.readFileSync(fd);
    if (data.length !== stat.size) throw Error();
    // latin1 preserves a one-to-one mapping between string and byte offsets.
    let start, fence, offset = 0;
    for (const line of data.toString('latin1').split('\n')) {
      const marker = /^ *(`{3,}|~{3,})(.*)$/s.exec(line);
      if (marker) {
        const [, run, rest] = marker;
        if (!fence) fence = run;
        else if (run.startsWith(fence) && /^[ \t\r]*$/.test(rest)) fence = undefined;
      } else if (!fence && /^## Ticket Details[ \t\r]*$/.test(line)) {
        if (start !== undefined) throw Error();
        start = offset;
      }
      offset += line.length + 1;
    }
    if (start === undefined || fence) throw Error();
    return data.subarray(start);
  } finally {
    fs.closeSync(fd);
  }
}

try {
  const [action, draft, candidate] = process.argv.slice(2);
  const main = fs.realpathSync(process.cwd());
  const plans = path.join(main, '.plans');
  const name = path.basename(draft, '.md');
  if (!fs.lstatSync(path.join(main, '.git')).isDirectory() || fs.realpathSync(plans) !== plans ||
      !/^[1-9][0-9]*-[A-Za-z0-9._-]+$/.test(name) || name.includes('..') ||
      draft !== path.join(plans, name + '.md')) throw Error();

  if (action === 'copy' && process.argv.length === 4) {
    process.stdout.write(tail(draft));
  } else if (action !== 'verify' || process.argv.length !== 5 ||
             candidate !== path.join(plans, '.' + name + '.candidate.md') ||
             !tail(draft).equals(tail(candidate))) {
    throw Error();
  }
} catch {
  console.error('Cannot verify the draft bundle. Keep the original draft and restore awaiting-input.');
  process.exitCode = 2;
}
