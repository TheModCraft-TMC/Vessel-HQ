import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { vi } from 'vitest';

import { withTestQueryProvider } from '@/core/query/test-support/withTestQuery';
import { withTestRouter } from '@/core/test-support/withRouter';

import { ImageUpdatesView } from './ImageUpdatesView';

const { check, usage, useImages } = vi.hoisted(() => ({
  check: vi.fn(),
  usage: vi.fn(),
  useImages: vi.fn(),
}));

vi.mock('@api/sdk.gen', () => ({
  dockerImageUpdateStatus: check,
  dockerImagesUsage: usage,
}));
vi.mock('@/core/session/useUser', () => ({ useIsPureAdmin: () => true }));
vi.mock('@/ui/layouts/view-layout', () => ({
  PageHeader: ({ title }: { title: string }) => <h1>{title}</h1>,
}));
vi.mock('../../queries/useImages', () => ({ useImages }));

beforeEach(() => {
  // The table search is kept in session storage.
  sessionStorage.clear();
  useImages.mockReturnValue({
    data: [
      {
        id: 'sha256:tagged',
        tags: ['nginx:latest', 'nginx:stable'],
        nodeName: 'worker',
      },
      { id: 'sha256:tagged', tags: ['nginx:latest'], nodeName: 'edge' },
      { id: 'sha256:untagged', tags: ['nginx:<none>'], nodeName: 'worker' },
      { id: 'sha256:unused', tags: ['redis:7'], nodeName: 'worker' },
    ],
  });
  usage.mockResolvedValue({ data: [] });
});

function renderView() {
  const View = withTestQueryProvider(withTestRouter(ImageUpdatesView));
  render(<View environmentId={7} />);
  return screen.getByRole('table', { name: 'Image updates table' });
}

function rowOf(inventory: HTMLElement, tag: string, nodeName = 'worker') {
  const row = within(inventory)
    .getAllByText(tag)
    .map((cell) => cell.closest('tr'))
    .find((tr) => tr && within(tr).queryByText(nodeName));
  if (!row) {
    throw new Error(`No row for ${tag} on ${nodeName}`);
  }
  return within(row);
}

const sharedUsage = {
  imageId: 'sha256:tagged',
  nodeName: 'worker',
  hiddenCount: 0,
  workloads: [
    { type: 'container', id: 'c-tools', name: 'tools', nodeName: 'worker' },
    { type: 'stack', name: 'blog', services: ['app'] },
    {
      type: 'stack',
      name: 'web',
      stackId: 5,
      stackType: 2,
      services: ['app', 'worker'],
    },
    { type: 'service', id: 'svc1', name: 'edge_proxy' },
  ],
};

test('shows every workload using a shared image with links to their details', async () => {
  usage.mockResolvedValue({ data: [sharedUsage] });
  const user = userEvent.setup();
  const inventory = renderView();

  const row = rowOf(inventory, 'nginx:latest');
  const tools = await row.findByRole('link', { name: 'tools' });
  expect(tools).toHaveAttribute(
    'href',
    '/7/docker/containers/c-tools?nodeName=worker'
  );
  expect(row.getByRole('link', { name: 'blog' })).toHaveAttribute(
    'href',
    '/7/docker/stacks/blog?type=2&external=true'
  );
  expect(row.getByRole('link', { name: 'web' })).toHaveAttribute(
    'href',
    '/7/docker/stacks/web?id=5&type=2&regular=true&orphaned=false&orphanedRunning=false'
  );
  expect(row.getByText('(app, worker)')).toBeVisible();
  // The fourth workload waits behind the toggle.
  expect(row.queryByRole('link', { name: 'edge_proxy' })).toBeNull();
  await user.click(row.getByRole('button', { name: '+1 more' }));
  expect(row.getByRole('link', { name: 'edge_proxy' })).toHaveAttribute(
    'href',
    '/7/docker/services/svc1'
  );
  expect(row.getByRole('button', { name: 'Show less' })).toBeVisible();
  expect(row.queryByText(/hidden/)).not.toBeInTheDocument();

  // Both tags of the image list the same workloads; the same image on another node does not.
  expect(
    rowOf(inventory, 'nginx:stable').getByRole('link', { name: 'web' })
  ).toBeVisible();
  expect(
    rowOf(inventory, 'nginx:latest', 'edge').getByText('Unused')
  ).toBeVisible();
  expect(usage).toHaveBeenCalledExactlyOnceWith(
    expect.objectContaining({ path: { environmentId: 7 } })
  );
  expect(useImages).toHaveBeenCalledWith(7);
});

test('marks images without workloads as unused', async () => {
  const inventory = renderView();

  expect(await rowOf(inventory, 'redis:7').findByText('Unused')).toBeVisible();
  expect(rowOf(inventory, 'nginx:latest').getByText('Unused')).toBeVisible();
});

test('only counts workloads the user cannot access', async () => {
  usage.mockResolvedValue({
    data: [
      {
        imageId: 'sha256:tagged',
        nodeName: 'worker',
        hiddenCount: 2,
        workloads: [{ type: 'stack', name: 'web', stackId: 5, stackType: 2 }],
      },
      {
        imageId: 'sha256:unused',
        nodeName: 'worker',
        hiddenCount: 1,
        workloads: [],
      },
    ],
  });
  const inventory = renderView();

  const row = rowOf(inventory, 'nginx:latest');
  expect(await row.findByText('2 hidden workloads')).toBeVisible();
  expect(row.getAllByRole('link')).toHaveLength(2);
  const hiddenOnly = rowOf(inventory, 'redis:7');
  expect(hiddenOnly.getByText('1 hidden workload')).toBeVisible();
  expect(hiddenOnly.queryByText('Unused')).not.toBeInTheDocument();
});

test('says when usage cannot be loaded instead of marking images unused', async () => {
  const failure = new Error('engine unavailable');
  usage.mockRejectedValue(failure);
  const logged = vi.spyOn(console, 'error').mockImplementation(() => {});
  const inventory = renderView();

  expect(
    await rowOf(inventory, 'redis:7').findByText('Usage unavailable')
  ).toBeVisible();
  expect(within(inventory).queryByText('Unused')).not.toBeInTheDocument();
  expect(logged).toHaveBeenCalledWith(failure);
  logged.mockRestore();
});

test('searches images by the workloads that use them', async () => {
  usage.mockResolvedValue({ data: [sharedUsage] });
  const user = userEvent.setup();
  const inventory = renderView();
  await rowOf(inventory, 'nginx:latest').findByRole('link', { name: 'web' });

  const search = screen.getByPlaceholderText('Search...');

  // Workloads behind the "+N more" toggle are searchable too.
  await user.type(search, 'edge_proxy');
  await waitFor(() =>
    expect(within(inventory).getAllByText('nginx:latest')).toHaveLength(1)
  );
  expect(within(inventory).getByText('nginx:stable')).toBeVisible();
  expect(within(inventory).queryByText('redis:7')).not.toBeInTheDocument();

  await user.clear(search);
  await user.type(search, 'unused');
  await waitFor(() =>
    expect(
      within(inventory).queryByText('nginx:stable')
    ).not.toBeInTheDocument()
  );
  expect(within(inventory).getByText('redis:7')).toBeVisible();
});

test('lists all local images and checks tags independently', async () => {
  check.mockResolvedValue({ data: { status: 'outdated' } });
  const user = userEvent.setup();
  const inventory = renderView();

  expect(within(inventory).getAllByText('nginx:latest')).toHaveLength(2);
  expect(within(inventory).getByText('nginx:stable')).toBeVisible();
  expect(within(inventory).getByText('No registry tag')).toBeVisible();
  expect(check).not.toHaveBeenCalled();

  await user.click(
    within(inventory).getByRole('button', { name: /check nginx:stable/i })
  );
  expect(await within(inventory).findByText('Update available')).toBeVisible();
  expect(check).toHaveBeenCalledExactlyOnceWith(
    expect.objectContaining({
      path: { environmentId: 7 },
      query: { imageId: 'sha256:tagged', tag: 'nginx:stable' },
      headers: { 'X-PortainerAgent-Target': 'worker' },
    })
  );
});
