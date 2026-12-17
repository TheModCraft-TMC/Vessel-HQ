import type { ExtensionRecord } from '@/domains/extensions';

import { nativeUIAvailability } from './availability';
import type { NativeExtensionRegistration } from './types';

const digest = `sha256:${'a'.repeat(64)}`;
const slot = {
  id: 'network-overview',
  title: 'Network overview',
  slot: 'docker.stack.detail.action' as const,
};
const record: ExtensionRecord = {
  id: 1,
  revision: 1,
  updatedAt: 1,
  status: 'approved',
  trustedNativeUI: true,
  manifest: {
    id: 'stack-network-overview',
    name: 'Stack network overview',
    version: '0.4.0',
    apiVersion: 'v1',
    packageDigest: digest,
    permissions: [
      { capability: 'ui.native', environmentIds: [] },
      { capability: 'stacks.network.read', environmentIds: [1], stackIds: [1] },
    ],
    ui: { entry: 'ui/index.tsx', slots: [slot] },
  },
  grants: [
    { capability: 'ui.native', environmentIds: [] },
    { capability: 'stacks.network.read', environmentIds: [1], stackIds: [1] },
  ],
};
const built: NativeExtensionRegistration = {
  id: 'stack-network-overview',
  packageDigest: digest,
  uiEntry: 'ui/index.tsx',
  slots: [slot],
  load: () => Promise.reject(new Error('not loaded in this test')),
};

it('is active when the console build has the approved package and a stack grant', () => {
  expect(nativeUIAvailability(record, [built])).toEqual({
    state: 'active',
    reasons: [],
    stackScopes: ['stack 1 in environment 1'],
    notes: [],
  });
});

it('names a package digest mismatch with both digests', () => {
  const other = `sha256:${'b'.repeat(64)}`;
  const result = nativeUIAvailability(record, [
    { ...built, packageDigest: other },
  ]);
  expect(result.state).toBe('inactive');
  expect(result.reasons).toEqual([
    `Package digest mismatch: this console build contains ${other}, the uploaded package is ${digest}.`,
  ]);
});

it('names a missing build, entry or slot', () => {
  expect(nativeUIAvailability(record, []).reasons).toEqual([
    'This console build does not include this extension.',
  ]);
  expect(
    nativeUIAvailability(record, [{ ...built, uiEntry: 'ui/other.tsx' }])
      .reasons
  ).toEqual([
    'UI entry mismatch: this console build loads ui/other.tsx, the uploaded package declares ui/index.tsx.',
  ]);
  expect(
    nativeUIAvailability(record, [
      { ...built, slots: [{ ...slot, title: 'Other' }] },
    ]).reasons
  ).toEqual(['The “Network overview” slot is not built into this console.']);
});

it('names missing native UI approval, trust and stack grants', () => {
  expect(
    nativeUIAvailability({ ...record, grants: [], trustedNativeUI: false }, [
      built,
    ]).reasons
  ).toEqual([
    'Run native UI code is not approved.',
    'Native UI trust is not granted.',
    'No stack has a stacks.network.read grant, so the stack card shows on no stack.',
  ]);
});

it('names an unapproved, disabled or stopped extension', () => {
  expect(
    nativeUIAvailability({ ...record, status: 'pending_approval' }, [built])
      .reasons
  ).toEqual(['Permissions are not approved for this revision.']);
  expect(
    nativeUIAvailability({ ...record, status: 'disabled' }, [built]).reasons
  ).toEqual(['The extension is disabled.']);
  expect(
    nativeUIAvailability({ ...record, safetyReason: 'render-error' }, [built])
      .reasons
  ).toEqual(['Stopped by its safety guard (render-error).']);
});

it('ignores owned-stack scopes, which the server does not use for stack cards', () => {
  const result = nativeUIAvailability(
    {
      ...record,
      grants: [
        ...record.grants.slice(0, 1),
        {
          capability: 'stacks.network.read',
          environmentIds: [1, 2],
          ownedStacks: true,
        },
      ],
    },
    [built]
  );
  expect(result.stackScopes).toEqual([]);
  expect(result.reasons).toEqual([
    'No stack has a stacks.network.read grant, so the stack card shows on no stack.',
  ]);
});

it('reports packages without console UI', () => {
  expect(
    nativeUIAvailability(
      { ...record, manifest: { ...record.manifest, ui: undefined } },
      [built]
    ).state
  ).toBe('none');
});

it('keeps a package with its own page active without a stack grant', () => {
  const pageSlot = {
    id: 'page',
    title: 'Page',
    slot: 'extension.page' as const,
  };
  const result = nativeUIAvailability(
    {
      ...record,
      manifest: {
        ...record.manifest,
        ui: { entry: 'ui/index.tsx', slots: [pageSlot, slot] },
      },
      grants: record.grants.slice(0, 1),
    },
    [{ ...built, slots: [pageSlot, slot] }]
  );
  expect(result.state).toBe('active');
  expect(result.notes).toEqual([
    'No stack has a stacks.network.read grant, so the stack card shows on no stack.',
  ]);
});
