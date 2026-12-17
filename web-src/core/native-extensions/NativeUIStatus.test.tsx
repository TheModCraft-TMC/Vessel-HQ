import { render, screen } from '@testing-library/react';
import { beforeEach, vi } from 'vitest';

import {
  useNativeExtensions,
  type ExtensionRecord,
} from '@/domains/extensions';

import { nativeExtensionRegistrations } from './generated/registrations';
import { NativeUIStatus } from './NativeUIStatus';

vi.mock('@/domains/extensions', () => ({ useNativeExtensions: vi.fn() }));
vi.mock('./generated/registrations', () => ({
  nativeExtensionRegistrations: [],
}));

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

function setRecords(data: ExtensionRecord[]) {
  vi.mocked(useNativeExtensions).mockReturnValue({ data } as ReturnType<
    typeof useNativeExtensions
  >);
}

beforeEach(() => {
  nativeExtensionRegistrations.splice(0, nativeExtensionRegistrations.length, {
    id: record.manifest.id,
    packageDigest: digest,
    uiEntry: 'ui/index.tsx',
    slots: [slot],
    load: () => Promise.reject(new Error('not loaded in this test')),
  });
  setRecords([record]);
});

it('shows the active state and the stacks the card is limited to', () => {
  render(<NativeUIStatus extensionId="stack-network-overview" />);
  expect(screen.getByText('Console UI active')).toBeVisible();
  expect(
    screen.getByText('The stack card is limited to stack 1 in environment 1.')
  ).toBeVisible();
});

it('shows only the reasons when the console UI is not active', () => {
  nativeExtensionRegistrations[0].packageDigest = `sha256:${'b'.repeat(64)}`;
  render(<NativeUIStatus extensionId="stack-network-overview" />);
  expect(screen.getByText('Console UI not active')).toBeVisible();
  expect(screen.getByText(/Package digest mismatch/)).toBeVisible();
  expect(screen.queryByText(/stack card is limited/)).not.toBeInTheDocument();
});

it('renders nothing for a package without console UI', () => {
  setRecords([{ ...record, manifest: { ...record.manifest, ui: undefined } }]);
  const { container } = render(
    <NativeUIStatus extensionId="stack-network-overview" />
  );
  expect(container).toBeEmptyDOMElement();
});
