import { readFileSync } from 'node:fs';

let questions;
try {
  questions = JSON.parse(readFileSync(0, 'utf8'));
} catch {
  console.error('Open Questions input must be a JSON array.');
  process.exit(1);
}

if (!Array.isArray(questions) || questions.some(
  (question) => typeof question !== 'string' || !question.trim() || /[\r\n\u2028\u2029]/.test(question),
)) {
  console.error('Open Questions input must be an array of nonblank, single-line strings.');
  process.exit(1);
}

const body = questions.length === 0
  ? 'None.'
  : questions.map((question) => `- ${question.trim()}`).join('\n');

process.stdout.write(`### Open Questions\n\n${body}\n`);
