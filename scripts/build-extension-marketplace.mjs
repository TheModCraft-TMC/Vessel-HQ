import { execFileSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { cp, mkdir, mkdtemp, readFile, rename, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const root = fileURLToPath(new URL('..', import.meta.url));
const output = path.join(root, 'dist/extension-marketplace');
const sources = [
  ['stack-network-overview', 'Networking'],
  ['stack-gitops', 'GitOps'],
  ['stack-image-updates', 'Images'],
];
const scratch = await mkdtemp(path.join(tmpdir(), 'vessel-marketplace-'));

try {
  await mkdir(path.join(output, 'packages'), { recursive: true });
  const entries = [];
  for (const [id, category] of sources) {
    const relative = `examples/native-extensions/${id}`;
    const source = path.join(root, relative);
    const manifest = JSON.parse(await readFile(path.join(source, 'manifest.json'), 'utf8'));
    if (manifest.id !== id || !/^[0-9]+\.[0-9]+\.[0-9]+(?:-[a-zA-Z0-9.-]+)?$/.test(manifest.version)) {
      throw new Error(`Invalid release identity for ${id}`);
    }
    const basename = `${id}-${manifest.version}.vesselhq`;
    const packagePath = path.join(scratch, basename);
    execFileSync(process.execPath, [path.join(root, 'scripts/native-extensions/builder.mjs'), 'pack', source, packagePath], { stdio: 'inherit' });
    const bytes = await readFile(packagePath);
    const sha256 = createHash('sha256').update(bytes).digest('hex');
    const archive = `packages/${id}-${manifest.version}-${sha256.slice(0, 12)}.vesselhq`;
    await writeFile(path.join(output, archive), bytes);
    entries.push({
      id,
      category,
      name: manifest.name,
      version: manifest.version,
      description: manifest.description,
      apiVersion: manifest.apiVersion,
      archive,
      sha256,
      source: `https://github.com/TheModCraft-TMC/Vessel-HQ/blob/develop/${relative}/README.md`,
    });
  }
  for (const file of ['index.html', 'marketplace.css', 'marketplace.js']) {
    await cp(path.join(root, 'marketplace', file), path.join(output, file));
  }
  await cp(path.join(root, 'web-src/public/images/vessel-hq-logo-dark.svg'), path.join(output, 'vessel.svg'));
  await writeFile(path.join(output, '.nojekyll'), '');
  const catalog = path.join(output, 'catalog.json.next');
  await writeFile(catalog, JSON.stringify({ schemaVersion: 1, entries }, null, 2) + '\n');
  await rename(catalog, path.join(output, 'catalog.json'));
  console.log(`Built ${entries.length} downloads in ${output}`);
} finally {
  await rm(scratch, { recursive: true, force: true });
}
