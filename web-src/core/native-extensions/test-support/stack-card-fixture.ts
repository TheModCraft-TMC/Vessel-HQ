import type { ExtensionRecord } from '@/domains/extensions';

import type { NativeExtensionRegistration } from '../types';

/** An approved Stack network overview record and its matching console build. */
export const digest = `sha256:${'a'.repeat(64)}`;
export const slot = {
  id: 'network-overview',
  title: 'Network overview',
  slot: 'docker.stack.detail.action' as const,
};
export const record: ExtensionRecord = {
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
export const built: NativeExtensionRegistration = {
  id: 'stack-network-overview',
  packageDigest: digest,
  uiEntry: 'ui/index.tsx',
  slots: [slot],
  load: () => Promise.reject(new Error('not loaded in this test')),
};
