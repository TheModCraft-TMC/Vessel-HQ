import { render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { vi } from 'vitest';

import { withTestQueryProvider } from '@/core/query/test-support/withTestQuery';
import { withTestRouter } from '@/core/test-support/withRouter';

import { ImageUpdatesView } from './ImageUpdatesView';

const { check } = vi.hoisted(() => ({ check: vi.fn() }));

vi.mock('@api/sdk.gen', () => ({ dockerImageUpdateStatus: check }));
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
    ],
  }),
}));

test('lists all local images and checks tags independently', async () => {
  check.mockResolvedValue({ data: { status: 'outdated' } });
  const user = userEvent.setup();
  const View = withTestQueryProvider(withTestRouter(ImageUpdatesView));
  render(<View environmentId={7} />);

  const inventory = screen.getByRole('table', { name: 'Image updates table' });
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
