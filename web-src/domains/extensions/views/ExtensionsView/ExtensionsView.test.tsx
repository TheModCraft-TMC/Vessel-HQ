import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { beforeEach, vi } from 'vitest';

import { withTestQueryProvider } from '@/core/query/test-support/withTestQuery';
import { useIsPureAdmin } from '@/core/session/useUser';

import {
  getExtensions,
  getExtensionUpdates,
  uploadExtension,
  approveExtension,
  updateExtension,
} from '../../services/extensions.service';

import { ExtensionsView } from './ExtensionsView';

vi.mock('@/core/session/useUser', () => ({ useIsPureAdmin: vi.fn() }));
vi.mock('../../services/extensions.service', () => ({
  getExtensions: vi.fn(),
  registerExtension: vi.fn(),
  approveExtension: vi.fn(),
  disableExtension: vi.fn(),
  removeExtension: vi.fn(),
  uploadExtension: vi.fn(),
  getExtensionUpdates: vi.fn(),
  updateExtension: vi.fn(),
}));

beforeEach(() => {
  vi.clearAllMocks();
  vi.mocked(useIsPureAdmin).mockReturnValue(true);
  vi.mocked(getExtensionUpdates).mockResolvedValue({
    enabled: true,
    updates: [],
  });
  vi.mocked(getExtensions).mockResolvedValue([
    {
      id: 7,
      manifest: {
        id: 'org.example.inspector',
        name: 'Inspector',
        version: '1.0.0',
        apiVersion: 'v1',
        packageDigest: `sha256:${'a'.repeat(64)}`,
        permissions: [],
      },
      revision: 1,
      status: 'approved',
      grants: [],
      trustedNativeUI: false,
      updatedAt: 1,
    },
  ]);
});

function renderView() {
  const View = withTestQueryProvider(ExtensionsView);
  render(<View />);
}

it('blocks administration for non-administrators before fetching manifests', () => {
  vi.mocked(useIsPureAdmin).mockReturnValue(false);
  renderView();
  expect(
    screen.getByText('Only administrators can manage native extensions.')
  ).toBeVisible();
  expect(screen.queryByLabelText('Manifest JSON')).not.toBeInTheDocument();
  expect(getExtensions).not.toHaveBeenCalled();
});

it('links compact extension cards to their dedicated native page', async () => {
  renderView();
  const card = await screen.findByRole('link', { name: 'Open Inspector' });
  expect(card).toHaveAttribute('href', '/extensions/org.example.inspector');
  expect(screen.getByText('1.0.0')).toBeVisible();
  expect(
    screen.queryByRole('button', { name: 'Disable and revoke grants' })
  ).not.toBeInTheDocument();
});

it('opens the package chooser from the add extension tile', async () => {
  renderView();
  expect(screen.queryByText('Upload an extension')).not.toBeInTheDocument();
  expect(
    screen.queryByRole('button', { name: 'Upload package' })
  ).not.toBeInTheDocument();
  const input = screen.getByLabelText('Extension package');
  const click = vi.spyOn(input, 'click');
  await userEvent.click(
    screen.getByRole('button', { name: 'Add extension package' })
  );
  expect(click).toHaveBeenCalledOnce();
});

it('uploads packages without automatically granting any permission', async () => {
  vi.mocked(uploadExtension).mockResolvedValue({
    id: 9,
    manifest: {
      id: 'org.example.uploaded',
      name: 'Uploaded',
      version: '1.0.0',
      apiVersion: 'v1',
      packageDigest: `sha256:${'b'.repeat(64)}`,
      permissions: [],
    },
    revision: 1,
    status: 'pending_approval',
    grants: [],
    trustedNativeUI: false,
    packageAvailable: true,
    updatedAt: 1,
  });
  renderView();
  const file = new File(['archive'], 'uploaded.vesselhq', {
    type: 'application/zip',
  });
  await userEvent.upload(screen.getByLabelText('Extension package'), file);
  expect(screen.getByText('uploaded.vesselhq · 0.0 KiB')).toBeVisible();
  expect(screen.getByRole('button', { name: 'Upload package' })).toBeEnabled();
  await userEvent.click(screen.getByRole('button', { name: 'Upload package' }));
  await waitFor(() =>
    expect(uploadExtension).toHaveBeenCalledWith(file, expect.any(AbortSignal))
  );
  expect(approveExtension).not.toHaveBeenCalled();
  expect(
    await screen.findByText(/Package uploaded. Review its permissions/)
  ).toBeVisible();
});

it('offers a hub update and says the extension waits for approval', async () => {
  vi.mocked(getExtensionUpdates).mockResolvedValue({
    enabled: true,
    updates: [
      {
        id: 7,
        extensionId: 'org.example.inspector',
        name: 'Inspector',
        installedVersion: '1.0.0',
        availableVersion: '1.1.0',
      },
    ],
  });
  vi.mocked(updateExtension).mockResolvedValue({} as never);
  renderView();
  const button = await screen.findByRole('button', {
    name: 'Update Inspector to 1.1.0',
  });
  expect(screen.getByText('1.0.0 → 1.1.0')).toBeVisible();
  await userEvent.click(button);
  expect(updateExtension).toHaveBeenCalledWith(7, '1.1.0');
  expect(await screen.findByText('Inspector updated')).toBeVisible();
  expect(
    screen.getByRole('link', { name: 'Review Inspector' })
  ).toHaveAttribute('href', '/extensions/org.example.inspector');
});

it('shows nothing about updates when every extension is current', async () => {
  renderView();
  await screen.findByRole('link', { name: 'Open Inspector' });
  await waitFor(() => expect(getExtensionUpdates).toHaveBeenCalled());
  expect(screen.queryByText('Updates available')).not.toBeInTheDocument();
});

it('says so when the extension hub cannot be reached', async () => {
  // React Query reports failed queries on the console.
  const consoleError = vi.spyOn(console, 'error').mockImplementation(() => {});
  vi.mocked(getExtensionUpdates).mockRejectedValue(new Error('offline'));
  renderView();
  expect(
    await screen.findByText(
      'Vessel could not reach the extension hub to check for updates.'
    )
  ).toBeVisible();
  consoleError.mockRestore();
});
