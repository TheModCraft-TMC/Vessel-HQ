import assert from 'node:assert/strict';
import { promises as fs } from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { test } from 'node:test';

import { inspectPackage } from './builder.mjs';
import { syncReleasePackages } from './sync-release-packages.mjs';

const packages = 'web-src/core/native-extensions/packages';
const registration = 'web-src/core/native-extensions/generated/registrations.ts';

async function writePackage(extensions, id) {
  const dir = path.join(extensions, 'extensions', id);
  await fs.mkdir(path.join(dir, 'ui'), { recursive: true });
  await fs.writeFile(path.join(dir, 'ui/index.tsx'), 'export default function Page() {\n  return null;\n}\n');
  await fs.writeFile(path.join(dir, 'ui/index.test.tsx'), 'it.todo("left out");\n');
  const manifest = {
    id,
    name: id,
    version: '1.0.0',
    apiVersion: 'v1',
    packageDigest: `sha256:${'0'.repeat(64)}`,
    permissions: [{ capability: 'ui.native', environmentIds: [] }],
    ui: { entry: 'ui/index.tsx', slots: [{ id: 'page', title: id, slot: 'extension.page' }] },
  };
  await fs.writeFile(path.join(dir, 'manifest.json'), JSON.stringify(manifest));
  manifest.packageDigest = (await inspectPackage(dir, { verifyDigest: false })).computedPackageDigest;
  await fs.writeFile(path.join(dir, 'manifest.json'), JSON.stringify(manifest));
  return manifest;
}

async function fixture() {
  const base = await fs.mkdtemp(path.join(os.tmpdir(), 'vessel-sync-'));
  const extensions = path.join(base, 'extensions-repo');
  const target = path.join(base, 'vessel');
  await fs.mkdir(path.join(target, packages, 'stale/ui'), { recursive: true });
  await fs.writeFile(path.join(target, packages, 'stale/ui/index.tsx'), 'old\n');
  await fs.mkdir(path.dirname(path.join(target, registration)), { recursive: true });
  return { base, extensions, target };
}

test('replaces the compiled package set and registers each UI package', async (t) => {
  const { base, extensions, target } = await fixture();
  t.after(() => fs.rm(base, { recursive: true, force: true }));
  const first = await writePackage(extensions, 'alpha');
  await writePackage(extensions, 'beta');

  const result = await syncReleasePackages(extensions, ['alpha', 'beta'], target);

  assert.deepEqual(result.map((item) => item.id), ['alpha', 'beta']);
  await assert.rejects(fs.stat(path.join(target, packages, 'stale')));
  await assert.rejects(fs.stat(path.join(target, packages, 'alpha/ui/index.test.tsx')));
  const source = await fs.readFile(path.join(target, packages, 'alpha/ui/index.tsx'), 'utf8');
  assert.ok(source.startsWith("'use client';\nexport default function Page()"));
  const generated = await fs.readFile(path.join(target, registration), 'utf8');
  assert.ok(generated.includes(JSON.stringify(first.packageDigest)));
  assert.ok(generated.includes('import("../packages/beta/ui/index")'));
});

test('refuses a package whose declared digest does not match', async (t) => {
  const { base, extensions, target } = await fixture();
  t.after(() => fs.rm(base, { recursive: true, force: true }));
  await writePackage(extensions, 'alpha');
  await fs.appendFile(path.join(extensions, 'extensions/alpha/ui/index.tsx'), '// changed\n');

  await assert.rejects(syncReleasePackages(extensions, ['alpha'], target), /digest mismatch/);
  assert.equal(await fs.readFile(path.join(target, packages, 'stale/ui/index.tsx'), 'utf8'), 'old\n');
});

test('refuses duplicate and invalid IDs', async (t) => {
  const { base, extensions, target } = await fixture();
  t.after(() => fs.rm(base, { recursive: true, force: true }));
  await writePackage(extensions, 'alpha');

  await assert.rejects(syncReleasePackages(extensions, ['alpha', 'alpha'], target), /once/);
  await assert.rejects(syncReleasePackages(extensions, ['../alpha'], target), /Invalid package ID/);
});
