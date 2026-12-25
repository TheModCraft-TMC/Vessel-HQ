import fs from 'node:fs';

// bun.lock is JSON with trailing commas (JSONC without comments). Remove only
// commas that directly precede a closing bracket outside string literals, then
// hand the result to the strict JSON parser so anything else still fails.
export function parseBunLock(text) {
  let output = '';
  let inString = false;
  for (let index = 0; index < text.length; index += 1) {
    const char = text[index];
    if (inString) {
      output += char;
      if (char === '\\') {
        output += text[index + 1] ?? '';
        index += 1;
      } else if (char === '"') {
        inString = false;
      }
      continue;
    }
    if (char === '"') {
      inString = true;
    } else if (char === ',') {
      const next = text.slice(index + 1).match(/^\s*(.)/s)?.[1];
      if (next === '}' || next === ']') continue;
    }
    output += char;
  }
  return JSON.parse(output);
}

// Convert bun.lock's package table into the `{ packages: { "name@version": {} } }`
// inventory the security checks consume. Each entry's first element is the
// resolved "name@version" (or "name@github:owner/repo#sha" for git sources).
export function lockfileInventory(lockfile) {
  if (!lockfile?.packages || typeof lockfile.packages !== 'object' || Array.isArray(lockfile.packages)) {
    throw new Error('Invalid lockfile package inventory');
  }
  const packages = {};
  for (const [key, entry] of Object.entries(lockfile.packages)) {
    if (!Array.isArray(entry) || typeof entry[0] !== 'string' || entry[0].lastIndexOf('@') <= 0) {
      throw new Error(`Invalid lockfile entry: ${key}`);
    }
    if (entry[0].includes('@workspace:')) continue;
    packages[entry[0]] = {};
  }
  return { packages };
}

export function readBunLockInventory(file = 'bun.lock') {
  return lockfileInventory(parseBunLock(fs.readFileSync(file, 'utf8')));
}
