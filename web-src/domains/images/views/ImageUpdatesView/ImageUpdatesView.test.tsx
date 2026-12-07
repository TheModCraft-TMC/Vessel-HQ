import { render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { vi } from 'vitest';

import { withTestQueryProvider } from '@/core/query/test-support/withTestQuery';
import { withTestRouter } from '@/core/test-support/withRouter';

import { ImageUpdatesView } from './ImageUpdatesView';

const { check, usage } = vi.hoisted(() => ({
  check: vi.fn(),
  usage: vi.fn(),
}));

vi.mock('@api/sdk.gen', () => ({
  dockerImageUpdateStatus: check,
  dockerImagesUsage: usage,
}));
vi.mock('@/core/session/useUser', () => ({ useIsPureAdmin: () => true }));
vi.mock('@/ui/layouts/view-layout', () => ({
  PageHeader: ({ title }: { title: string }) => <h1>{title}</h1>,
}));
vi.mock('../../queries/useImages', () => ({
  useImages: () => ({
    data: [
      {
        id: 'sha256:tagged',
        tags: ['nginx:latest', 'nginx:stable'],
        nodeName: 'worker',
      },
      { id: 'sha256:untagged', tags: ['nginx:<none>'], used: true },
      { id: 'sha256:unused', tags: ['redis:7'], used: false },
    ],
  }),
}));

beforeEach(() => {
  usage.mockResolvedValue({ data: [] });
});

function renderView() {
  const View = withTestQueryProvider(withTestRouter(ImageUpdatesView));
  render(<View environmentId={7} />);
  return screen.getByRole('table', { name: 'Image updates table' });
}

function rowOf(inventory: HTMLElement, tag: string) {
  const row = within(inventory).getByText(tag).closest('tr');
  if (!row) {
    throw new Error(`No row for ${tag}`);
  }
  return within(row);
}

test('shows every workload using a shared image with links to their details', async () => {
  usage.mockResolvedValue({
    data: [
      {
        imageId: 'sha256:tagged',
        hiddenCount: 0,
        workloads: [
          { type: 'container', id: 'c-tools', name: 'tools' },
          { type: 'stack', name: 'blog', services: ['app'] },
          {
            type: 'stack',
            name: 'web',
            stackId: 5,
            services: ['app', 'worker'],
          },
          { type: 'service', id: 'svc1', name: 'edge_proxy' },
        ],
      },
    ],
  });
  const inventory = renderView();

  const row = rowOf(inventory, 'nginx:latest');
  const web = await row.findByRole('link', { name: 'web' });
  expect(web).toHaveAttribute(
    'href',
    expect.stringMatching(/^\/7\/docker\/stacks\/web\?.*id=5/)
  );
  expect(row.getByText('(app, worker)')).toBeVisible();
  expect(row.getByRole('link', { name: 'blog' })).toHaveAttribute(
    'href',
    expect.stringContaining('external=true')
  );
  expect(row.getByRole('link', { name: 'tools' })).toHaveAttribute(
    'href',
    '/7/docker/containers/c-tools'
  );
  expect(row.getByRole('link', { name: 'edge_proxy' })).toHaveAttribute(
    'href',
    '/7/docker/services/svc1'
  );
  expect(row.queryByText(/hidden/)).not.toBeInTheDocument();
  // Both tags of the image list the same workloads.
  expect(
    rowOf(inventory, 'nginx:stable').getByRole('link', { name: 'web' })
  ).toBeVisible();
  expect(usage).toHaveBeenCalledExactlyOnceWith(
    expect.objectContaining({ path: { environmentId: 7 } })
  );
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
        hiddenCount: 2,
        workloads: [{ type: 'stack', name: 'web', stackId: 5 }],
      },
      { imageId: 'sha256:unused', hiddenCount: 1, workloads: [] },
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

test('lists all local images and checks tags independently', async () => {
  check.mockResolvedValue({ data: { status: 'outdated' } });
  const user = userEvent.setup();
  const inventory = renderView();
  expect(within(inventory).getByText('nginx:latest')).toBeVisible();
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
