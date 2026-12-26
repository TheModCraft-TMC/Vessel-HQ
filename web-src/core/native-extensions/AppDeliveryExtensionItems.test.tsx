import { render, screen } from '@testing-library/react';
import { vi } from 'vitest';
import { TestSidebarProvider } from '@console/layout/SidebarState';

import {
  useNativeExtensions,
  type ExtensionRecord,
} from '@/domains/extensions';
import { withLayoutTestRouter } from '@/ui/layouts/test-utils';

import { AppDeliveryExtensionItems } from './AppDeliveryExtensionItems';

vi.mock('@/domains/extensions', () => ({ useNativeExtensions: vi.fn() }));
vi.mock('./generated/registrations', () => ({
  nativeExtensionRegistrations: [
    {
      id: 'nexcore',
      packageDigest: `sha256:${'a'.repeat(64)}`,
      uiEntry: 'ui/index.tsx',
      slots: [
        { id: 'stacks', title: 'NexCore', slot: 'app-delivery.page' },
        {
          id: 'repos',
          title: 'NexCore repositories',
          slot: 'app-delivery.page',
        },
        { id: 'preview', title: 'Preview', slot: 'extension.page' },
      ],
      load: vi.fn(),
    },
  ],
}));

const approved: ExtensionRecord = {
  id: 1,
  manifest: {
    id: 'nexcore',
    name: 'NexCore',
    version: '0.2.0',
    apiVersion: 'v1',
    packageDigest: `sha256:${'a'.repeat(64)}`,
    permissions: [{ capability: 'ui.native', environmentIds: [] }],
    ui: {
      entry: 'ui/index.tsx',
      slots: [
        { id: 'stacks', title: 'NexCore', slot: 'app-delivery.page' },
        {
          id: 'repos',
          title: 'NexCore repositories',
          slot: 'app-delivery.page',
        },
        { id: 'preview', title: 'Preview', slot: 'extension.page' },
        { id: 'unbuilt', title: 'Unbuilt', slot: 'app-delivery.page' },
      ],
    },
  },
  revision: 1,
  status: 'approved',
  grants: [{ capability: 'ui.native', environmentIds: [] }],
  trustedNativeUI: true,
  updatedAt: 1,
};

function renderItems(records: ExtensionRecord[]) {
  vi.mocked(useNativeExtensions).mockReturnValue({
    data: records,
    isError: false,
  } as ReturnType<typeof useNativeExtensions>);
  const Wrapped = withLayoutTestRouter(() => (
    <ul>
      <AppDeliveryExtensionItems />
    </ul>
  ));
  render(
    <TestSidebarProvider>
      <Wrapped />
    </TestSidebarProvider>
  );
}

it('lists the built app-delivery pages of approved, trusted packages', () => {
  renderItems([approved]);
  expect(screen.getByText('NexCore')).toBeVisible();
  expect(screen.getByText('NexCore repositories')).toBeVisible();
  expect(screen.queryByText('Preview')).not.toBeInTheDocument();
  expect(screen.queryByText('Unbuilt')).not.toBeInTheDocument();
});

it.each([
  ['pending approval', { status: 'pending_approval' }],
  ['untrusted', { trustedNativeUI: false }],
  ['stopped by its guard', { safetyReason: 'render-error' }],
  ['without the native grant', { grants: [] }],
] as const)('lists nothing when %s', (_reason, overrides) => {
  renderItems([{ ...approved, ...(overrides as Partial<ExtensionRecord>) }]);
  expect(screen.queryByText('NexCore')).not.toBeInTheDocument();
});
