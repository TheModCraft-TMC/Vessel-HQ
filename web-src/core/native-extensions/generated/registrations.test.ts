import { readFileSync } from 'node:fs';
import path from 'node:path';

import { nativeExtensionRegistrations } from './registrations';

function stagedManifest(id: string) {
  return JSON.parse(
    readFileSync(
      path.join(__dirname, '..', 'packages', id, 'manifest.json'),
      'utf8'
    )
  );
}

it.each(nativeExtensionRegistrations.map((item) => [item.id, item] as const))(
  'compiles %s from its staged manifest',
  (id, registration) => {
    const manifest = stagedManifest(id);
    expect(registration.packageDigest).toBe(manifest.packageDigest);
    expect(registration.uiEntry).toBe(manifest.ui.entry);
    expect(registration.slots).toEqual(manifest.ui.slots);
  }
);

it('builds the NexCore App Delivery pages', () => {
  const nexcore = nativeExtensionRegistrations.find(
    (item) => item.id === 'nexcore'
  );
  expect(nexcore?.slots?.map((slot) => slot.slot)).toEqual([
    'app-delivery.page',
    'app-delivery.page',
  ]);
});
