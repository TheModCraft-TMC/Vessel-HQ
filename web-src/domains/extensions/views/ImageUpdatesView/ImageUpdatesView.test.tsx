import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { vi } from 'vitest';

import { withTestQueryProvider } from '@/core/query/test-support/withTestQuery';

import { ImageUpdatesView } from './ImageUpdatesView';

const invoke = vi.hoisted(() => vi.fn());

vi.mock('@/core/session/useUser', () => ({ useIsPureAdmin: () => true }));
vi.mock('@/ui/layouts/view-layout', () => ({
  PageHeader: ({ title }: { title: string }) => <h1>{title}</h1>,
}));
vi.mock('@/domains/stacks', () => ({
  StackType: { Kubernetes: 3 },
  StackStatus: { Deploying: 4 },
  useStacks: () => ({
    data: [
      { Id: 2, Name: 'Storefront', EndpointId: 1 },
      { Id: 3, Name: 'Unapproved stack', EndpointId: 1 },
    ],
  }),
}));
vi.mock('../../queries/useExtensions', () => ({
  useExtensions: () => ({
    data: [
      {
        id: 8,
        revision: 2,
        status: 'approved',
        trustedNativeUI: true,
        manifest: { packageDigest: 'digest' },
        grants: [
          'ui.native',
          'stacks.images.read',
          'stacks.images.configure',
          'stacks.images.auto-update',
        ].map((capability) => ({
          capability,
          environmentIds: [1],
          stackIds: [2],
        })),
      },
    ],
  }),
}));
vi.mock('../../services/slots.service', () => ({
  invokeStackExtension: invoke,
}));

test('saves a monitor-only schedule for the approved stack and binding', async () => {
  const snapshot = {
    environmentId: 1,
    stackId: 2,
    name: 'Storefront',
    images: [],
    version: 'stack-revision',
  };
  const automation = {
    version: 0,
    enabled: true,
    mode: 'monitor-only',
    intervalMinutes: 15,
  };
  invoke
    .mockResolvedValueOnce(snapshot)
    .mockResolvedValueOnce({ ...automation, version: 1 })
    .mockResolvedValueOnce({
      ...snapshot,
      automation: { ...automation, version: 1 },
    });
  const user = userEvent.setup();
  const View = withTestQueryProvider(ImageUpdatesView);
  render(<View environmentId={1} />);

  expect(screen.queryByRole('option', { name: 'Unapproved stack' })).toBeNull();
  await user.selectOptions(screen.getByLabelText('Stack'), '2');
  const enabled = await screen.findByRole('checkbox', {
    name: 'Enable scheduled checks',
  });
  expect(
    screen.getByRole('option', { name: 'Automatically redeploy' })
  ).toBeDisabled();
  await user.click(enabled);
  const interval = screen.getByRole('spinbutton', {
    name: 'Interval (minutes)',
  });
  await user.clear(interval);
  await user.type(interval, '15');
  await user.click(screen.getByRole('button', { name: 'Save schedule' }));

  await waitFor(() => {
    expect(invoke).toHaveBeenCalledWith(
      8,
      'stacks.images.configure',
      { environmentId: 1, stackId: 2, automation },
      { revision: 2, packageDigest: 'digest' }
    );
    expect(invoke).toHaveBeenCalledTimes(3);
  });
});
