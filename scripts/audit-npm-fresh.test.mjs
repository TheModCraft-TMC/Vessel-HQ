import assert from 'node:assert/strict';
import test from 'node:test';
import path from 'node:path';
import fs from 'node:fs';
import os from 'node:os';
import { spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import { evaluateAudit, evaluateAuditResult, validateBunEntry } from './audit-npm-fresh.mjs';

const advisory = (severity) => ({ id: 1, url: 'https://github.com/advisories/GHSA-xxxx-xxxx-xxxx', severity, vulnerable_versions: '<2.0.0' });

test('missing or partial advisory results fail closed', () => {
  for (const report of [null, [], 'offline', { error: 'offline' }, { pkg: [] }, { pkg: {} }, { pkg: [{}] }, { pkg: [advisory('urgent')] }]) {
    assert.throws(() => evaluateAudit(report, 10), /incomplete/);
  }
  for (const total of [0, -1, undefined, NaN, '10']) {
    assert.throws(() => evaluateAudit({}, total), /incomplete/);
  }
});

test('CLI applies severity policy to bun audit JSON finding status and retains the report', (t) => {
  const directory = fs.mkdtempSync(path.join(os.tmpdir(), 'vessel-audit-'));
  t.after(() => fs.rmSync(directory, { recursive: true, force: true }));
  fs.writeFileSync(path.join(directory, 'bun.lock'), '{ "lockfileVersion": 1, "packages": { "pkg": ["pkg@1.0.0", "", {}, "sha512-x"], }, }');
  const entry = path.join(directory, 'bun');
  const script = fileURLToPath(new URL('./audit-npm-fresh.mjs', import.meta.url));
  for (const [severity, expected] of [
    ['low', 0],
    ['moderate', 1],
    ['high', 1],
    ['critical', 1],
  ]) {
    const report = { pkg: [advisory(severity)] };
    fs.writeFileSync(entry, `#!${process.execPath}\nprocess.stdout.write(${JSON.stringify(JSON.stringify(report))}); process.exitCode = 1;\n`, { mode: 0o755 });
    const result = spawnSync(process.execPath, [script], {
      cwd: directory,
      env: { ...process.env, npm_execpath: entry },
      encoding: 'utf8',
    });
    assert.equal(result.status, expected, result.stderr);
    assert.deepEqual(JSON.parse(fs.readFileSync(path.join(directory, 'dist/security/npm-audit.json'), 'utf8')), report);
  }
});

test('unexpected process failures fail closed even with valid-looking counts', () => {
  const report = { pkg: [advisory('low')] };
  for (const [status, signal] of [
    [2, null],
    [null, 'SIGTERM'],
    [1, 'SIGTERM'],
  ]) {
    assert.throws(() => evaluateAuditResult(report, 10, status, signal), /process failed/);
  }
  assert.throws(() => evaluateAuditResult({}, 10, 1, null), /process failed/);
  assert.equal(evaluateAuditResult({}, 10, 0, null).blocking, 0);
});

test('moderate and higher findings block; low findings remain visible', () => {
  const low = evaluateAudit({ pkg: [advisory('low'), advisory('info')] }, 1);
  assert.equal(low.blocking, 0);
  assert.equal(low.counts.low, 1);
  assert.equal(evaluateAudit({ pkg: [advisory('low')], other: [advisory('high')] }, 1).blocking, 1);
});

test('audit entry point rejects PATH commands and unexpected executables', () => {
  for (const entry of [undefined, 'bun', '--eval', path.resolve('npm-cli.js'), path.resolve('pnpm.cjs')]) assert.throws(() => validateBunEntry(entry));
  const entry = path.resolve('bun');
  assert.equal(validateBunEntry(entry), entry);
});
