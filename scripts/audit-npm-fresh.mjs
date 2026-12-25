import fs from 'node:fs';
import path from 'node:path';
import { spawnSync } from 'node:child_process';
import { pathToFileURL } from 'node:url';
import { readBunLockInventory } from './bun-lockfile.mjs';

const SEVERITIES = ['info', 'low', 'moderate', 'high', 'critical'];

// `bun audit --json` prints the npm bulk advisory response: an object keyed by
// package name, each value a list of advisories with a severity. It carries no
// dependency total, so the caller supplies the scanned lockfile inventory size.
export function evaluateAudit(report, totalDependencies) {
  if (
    !Number.isSafeInteger(totalDependencies) ||
    totalDependencies <= 0 ||
    !report ||
    typeof report !== 'object' ||
    Array.isArray(report) ||
    report.error
  )
    throw new Error('Advisory service returned an unavailable or incomplete audit report');
  const counts = Object.fromEntries(SEVERITIES.map((level) => [level, 0]));
  for (const advisories of Object.values(report)) {
    if (!Array.isArray(advisories) || advisories.length === 0)
      throw new Error('Advisory service returned an unavailable or incomplete audit report');
    for (const advisory of advisories) {
      if (!SEVERITIES.includes(advisory?.severity))
        throw new Error('Advisory service returned an unavailable or incomplete audit report');
      counts[advisory.severity] += 1;
    }
  }
  return { counts, blocking: counts.moderate + counts.high + counts.critical };
}

export function validateBunEntry(entry) {
  if (typeof entry !== 'string' || !path.isAbsolute(entry) || !['bun', 'bun.exe'].includes(path.basename(entry))) {
    throw new Error('Run bun run check:npm-security:fresh so Bun supplies its absolute executable path');
  }
  return entry;
}

export function evaluateAuditResult(report, totalDependencies, status, signal) {
  const result = evaluateAudit(report, totalDependencies);
  // bun audit exits 1 when it reports any finding. Accept that documented
  // finding status only for a complete scan that actually lists findings.
  const findings = SEVERITIES.reduce((sum, level) => sum + result.counts[level], 0);
  if (signal || ![0, 1].includes(status) || (status === 1 && findings === 0)) {
    throw new Error(`Advisory process failed (status ${status}, signal ${signal ?? 'none'})`);
  }
  return result;
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const output = 'dist/security/npm-audit.json';
  fs.mkdirSync(path.dirname(output), { recursive: true });
  fs.writeFileSync(output, JSON.stringify({ error: 'Advisory scan did not complete' }));
  try {
    const entry = validateBunEntry(process.env.npm_execpath);
    const totalDependencies = Object.keys(readBunLockInventory('bun.lock').packages).length;
    // Reuse the invoking, pinned Bun executable by absolute path. Do not search
    // PATH for another executable after the scan has started. Every severity
    // is requested so low findings stay visible in the retained report.
    const result = spawnSync(entry, ['audit', '--json'], {
      encoding: 'utf8',
      timeout: 180_000,
      maxBuffer: 20 * 1024 * 1024,
    });
    if (result.stdout) fs.writeFileSync(output, result.stdout);
    if (result.error) throw result.error;
    const { counts, blocking } = evaluateAuditResult(JSON.parse(result.stdout), totalDependencies, result.status, result.signal);
    console.log(`Fresh npm advisory counts: ${JSON.stringify(counts)} across ${totalDependencies} locked packages; report: ${output}`);
    if (blocking) process.exitCode = 1;
  } catch (error) {
    console.error(`Fresh advisory scan failed: ${error.message}`);
    process.exitCode = 1;
  }
}
