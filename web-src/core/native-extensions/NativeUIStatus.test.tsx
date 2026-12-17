import { render, screen } from '@testing-library/react';
import { beforeEach, vi } from 'vitest';

import {
  useNativeExtensions,
  type ExtensionRecord,
} from '@/domains/extensions';

import { nativeExtensionRegistrations } from './generated/registrations';
import { NativeUIStatus } from './NativeUIStatus';
import { built, record } from './test-support/stack-card-fixture';

vi.mock('@/domains/extensions', () => ({ useNativeExtensions: vi.fn() }));
vi.mock('./generated/registrations', () => ({
  nativeExtensionRegistrations: [],
}));

function setRecords(data: ExtensionRecord[]) {
  vi.mocked(useNativeExtensions).mockReturnValue({ data } as ReturnType<
    typeof useNativeExtensions
  >);
}

beforeEach(() => {
  nativeExtensionRegistrations.splice(0, nativeExtensionRegistrations.length, {
    ...built,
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
