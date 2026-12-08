import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { vi } from 'vitest';

import { server } from '@/core/test-support/setup/server';
import { withTestQueryProvider } from '@/core/query/test-support/withTestQuery';
import type { ImageUpdateHistoryEntry } from '@/domains/stacks/queries/common/useStackImageUpdateHistory';
import { StackStatus, StackType } from '@/domains/stacks/models/types';
import { openConfirm } from '@/ui/components/dialog/confirm';

import {
  StackUpdateHistory,
  type StackUpdateHistoryStack,
} from './StackUpdateHistory';

const authorization = vi.hoisted(() => ({ authorized: true }));

vi.mock('@/core/session/useUser', () => ({
  useAuthorizations: () => ({ authorized: authorization.authorized }),
}));

vi.mock('@/ui/components/dialog/confirm', () => ({
  openConfirm: vi.fn().mockResolvedValue(true),
}));

const digestA = `sha256:${'a'.repeat(64)}`;
const digestB = `sha256:${'b'.repeat(64)}`;

const entries: ImageUpdateHistoryEntry[] = [
  {
    id: 3,
    workloadKey: '1/web/nginx',
    workload: 'nginx',
    workloadKind: 'compose-service',
    image: 'nginx:1.27',
    previousDigest: digestB,
    deployedDigest: digestA,
    trigger: 'observed',
    actor: 'system',
    startedAt: 1765100300,
    outcome: 'observed',
    message: 'The running digest changed without an update started by Vessel',
  },
  {
    id: 2,
    workloadKey: '1/web/nginx',
    workload: 'nginx',
    workloadKind: 'compose-service',
    image: 'nginx:1.27',
    previousDigest: digestA,
    deployedDigest: digestB,
    trigger: 'manual',
    actor: 'admin',
    actorUserId: 1,
    startedAt: 1765100200,
    outcome: 'success',
  },
  {
    id: 1,
    workloadKey: '1/web/',
    workload: '',
    workloadKind: 'stack',
    trigger: 'webhook',
    actor: 'system',
    startedAt: 1765100100,
    outcome: 'failed',
    message: 'Deployment failed; see the stack status for details',
  },
  {
    id: 4,
    workloadKey: '1/web/api',
    workload: 'api',
    workloadKind: 'compose-service',
    image: 'nginx:1.29',
    attemptedImage: 'nginx:does-not-exist',
    previousDigest: digestA,
    deployedDigest: digestA,
    trigger: 'gitops',
    actor: 'system',
    startedAt: 1765100050,
    outcome: 'failed',
    message: 'Deployment failed; see the stack status for details',
  },
  {
    id: 5,
    workloadKey: '1/web/edge',
    workload: 'edge',
    workloadKind: 'swarm-service',
    image: 'nginx:1.29',
    previousDigest: digestA,
    trigger: 'manual',
    actor: 'admin',
    startedAt: 1765100000,
    outcome: 'unknown',
    message: 'Swarm was still replacing tasks',
  },
];

const composeStack: StackUpdateHistoryStack = {
  Id: 7,
  Name: 'web',
  Type: StackType.DockerCompose,
};

function renderComponent(
  response: ImageUpdateHistoryEntry[] = entries,
  stack: StackUpdateHistoryStack = composeStack,
  stackFile = 'services:\n  nginx:\n    image: nginx:1.27\n  api:\n    image: nginx:1.29\n'
) {
  let requestedPath = '';
  const rollbackBodies: unknown[] = [];
  const unpinned: string[] = [];
  server.use(
    http.get('/api/stacks/:id/image_update_history', ({ request }) => {
      requestedPath = new URL(request.url).pathname;
      return HttpResponse.json(response);
    }),
    http.post('/api/stacks/:id/image_rollback', async ({ request }) => {
      rollbackBodies.push(await request.json());
      return HttpResponse.json({ targets: [], imagePins: {} });
    }),
    http.delete('/api/stacks/:id/image_pins', ({ request }) => {
      unpinned.push(new URL(request.url).searchParams.get('service') ?? '');
      return HttpResponse.json({ imagePins: {} });
    }),
    http.get('/api/stacks/:id/file', () =>
      HttpResponse.json({ StackFileContent: stackFile })
    ),
    http.get('/api/stacks/:id', () => HttpResponse.json(stack))
  );

  const Wrapped = withTestQueryProvider(StackUpdateHistory);
  render(<Wrapped stack={stack} />);

  return { requestedPath: () => requestedPath, rollbackBodies, unpinned };
}

describe('StackUpdateHistory', () => {
  it('lists recorded updates with digests, trigger, actor and outcome', async () => {
    const { requestedPath } = renderComponent();

    const observedRow = (await screen.findByText('Outside Vessel')).closest(
      'tr'
    )!;
    expect(requestedPath()).toBe('/api/stacks/7/image_update_history');
    expect(within(observedRow).getByText('nginx')).toBeVisible();
    expect(within(observedRow).getByText('nginx:1.27')).toBeVisible();
    expect(within(observedRow).getByText('bbbbbbbbbbbb')).toHaveAttribute(
      'title',
      digestB
    );
    expect(within(observedRow).getByText('aaaaaaaaaaaa')).toBeVisible();
    expect(within(observedRow).getByText('System')).toBeVisible();
    expect(within(observedRow).getByText('Observed')).toBeVisible();

    const manualRow = screen.getByText('Success').closest('tr')!;
    expect(within(manualRow).getByText('Manual')).toBeVisible();
    expect(within(manualRow).getByText('admin')).toBeVisible();

    const failedRow = screen.getByText('Webhook').closest('tr')!;
    expect(within(failedRow).getByText('Whole stack')).toBeVisible();
    expect(within(failedRow).getByText('Failed')).toBeVisible();
    expect(within(failedRow).getAllByText('unknown')).toHaveLength(2);
    expect(
      within(failedRow).getByText(
        'Deployment failed; see the stack status for details'
      )
    ).toBeVisible();
  });

  it('shows the image a failed update attempted and unknown outcomes', async () => {
    renderComponent();

    const failedRow = (await screen.findByText('GitOps')).closest('tr')!;
    expect(within(failedRow).getByText('nginx:1.29')).toBeVisible();
    expect(
      within(failedRow).getByText('attempted nginx:does-not-exist')
    ).toBeVisible();

    const unknownRow = screen.getByText('edge').closest('tr')!;
    expect(within(unknownRow).getByText('Unknown')).toBeVisible();
    expect(
      within(unknownRow).getByText('Swarm was still replacing tasks')
    ).toBeVisible();
  });

  it('marks repulls that kept the same digest as unchanged', async () => {
    renderComponent([
      {
        ...entries[1],
        previousDigest: digestA,
        deployedDigest: digestA,
        trigger: 'schedule',
      },
    ]);

    const row = (await screen.findByText('Schedule')).closest('tr')!;
    expect(within(row).getByText('(unchanged)')).toBeVisible();
  });

  it('explains when nothing was recorded', async () => {
    renderComponent([]);

    expect(
      await screen.findByText('No image updates recorded yet')
    ).toBeVisible();
  });

  it('rolls a service back to the previous digest of its last update after confirmation', async () => {
    const { rollbackBodies } = renderComponent(entries.slice(1, 4));

    const button = await screen.findByRole('button', { name: /Roll back/ });
    // Only the newest completed update of nginx offers a rollback
    expect(button.closest('tr')).toHaveTextContent('Manual');
    expect(
      screen.queryByRole('button', { name: /Roll back all/ })
    ).not.toBeInTheDocument();

    await userEvent.click(button);

    expect(openConfirm).toHaveBeenCalled();
    await waitFor(() =>
      expect(rollbackBodies).toEqual([
        {
          services: ['nginx'],
          expected: [
            { service: 'nginx', fromDigest: digestB, toDigest: digestA },
          ],
        },
      ])
    );
  });

  it('offers rolling back every service and uses stack file names for Swarm', async () => {
    const { rollbackBodies } = renderComponent(
      [
        {
          ...entries[1],
          id: 10,
          workloadKey: '1/web/web_nginx',
          workload: 'web_nginx',
        },
        {
          ...entries[1],
          id: 11,
          workloadKey: '1/web/web_api',
          workload: 'web_api',
        },
      ],
      { ...composeStack, Type: StackType.DockerSwarm }
    );

    await userEvent.click(
      await screen.findByRole('button', { name: /Roll back all/ })
    );

    await waitFor(() =>
      expect(rollbackBodies).toEqual([
        {
          services: ['nginx', 'api'],
          expected: [
            { service: 'nginx', fromDigest: digestB, toDigest: digestA },
            { service: 'api', fromDigest: digestB, toDigest: digestA },
          ],
        },
      ])
    );
  });

  it('shows pinned services with an unpin action instead of a rollback', async () => {
    const { unpinned } = renderComponent(entries, {
      ...composeStack,
      ImagePins: {
        nginx: {
          image: `nginx:1.27@${digestA}`,
          digest: digestA,
          pinnedAt: 1765100400,
          pinnedBy: 'admin',
        },
      },
    });

    const pin = await screen.findByText(/nginx pinned to/);
    expect(within(pin).getByText('aaaaaaaaaaaa')).toHaveAttribute(
      'title',
      digestA
    );
    expect(
      screen.getByText(/Automatic updates are paused for this service/)
    ).toBeVisible();
    expect(
      screen.queryByRole('button', { name: /Roll back/ })
    ).not.toBeInTheDocument();

    await userEvent.click(screen.getByRole('button', { name: 'Unpin' }));
    await waitFor(() => expect(unpinned).toEqual(['nginx']));
  });

  it('offers no rollback or unpin to users who can only read the stack', async () => {
    renderComponent(entries, {
      ...composeStack,
      ReadOnly: true,
      ImagePins: {
        api: {
          image: `nginx@${digestA}`,
          digest: digestA,
          pinnedAt: 1,
          pinnedBy: 'admin',
        },
      },
    });

    expect(await screen.findByText(/api pinned to/)).toBeVisible();
    expect(await screen.findByText('Success')).toBeVisible();
    expect(
      screen.queryByRole('button', { name: /Roll back/ })
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole('button', { name: 'Unpin' })
    ).not.toBeInTheDocument();
  });

  it('offers no rollback when the service changed outside Vessel since its last update', async () => {
    renderComponent(entries.slice(0, 4));

    expect(await screen.findByText('Outside Vessel')).toBeVisible();
    expect(
      screen.queryByRole('button', { name: /Roll back/ })
    ).not.toBeInTheDocument();
  });

  it('labels rollbacks in the history', async () => {
    renderComponent([{ ...entries[1], trigger: 'rollback' }]);

    expect(await screen.findByText('Rollback')).toBeVisible();
    expect(
      screen.queryByRole('button', { name: /Roll back/ })
    ).not.toBeInTheDocument();
  });

  it('offers a rollback from an update whose result is unknown', async () => {
    const { rollbackBodies } = renderComponent([entries[4]], {
      ...composeStack,
      Name: 'web',
      Type: StackType.DockerSwarm,
    });

    await userEvent.click(
      await screen.findByRole('button', { name: /Roll back/ })
    );
    await waitFor(() =>
      expect(rollbackBodies).toEqual([
        {
          services: ['edge'],
          expected: [{ service: 'edge', toDigest: digestA }],
        },
      ])
    );
  });

  it.each([
    ['users without stack update rights', { authorized: false }, {}],
    [
      'stacks deployed from a relative path',
      { authorized: true },
      { SupportRelativePath: true },
    ],
    ['stopped stacks', { authorized: true }, { Status: StackStatus.Inactive }],
    ['stacks in error', { authorized: true }, { Status: StackStatus.Error }],
  ])('offers no rollback for %s', async (_, auth, stackProps) => {
    authorization.authorized = auth.authorized;
    try {
      renderComponent(entries.slice(1, 4), { ...composeStack, ...stackProps });

      expect(await screen.findByText('Success')).toBeVisible();
      expect(
        screen.queryByRole('button', { name: /Roll back/ })
      ).not.toBeInTheDocument();
    } finally {
      authorization.authorized = true;
    }
  });

  it('disables the rollback while the stack deploys', async () => {
    renderComponent(entries.slice(1, 4), {
      ...composeStack,
      Status: StackStatus.Deploying,
    });

    expect(
      await screen.findByRole('button', { name: /Roll back/ })
    ).toBeDisabled();
  });

  it('marks only the newest entry that deployed the pinned digest', async () => {
    renderComponent(
      [
        {
          ...entries[1],
          id: 20,
          trigger: 'rollback',
          previousDigest: digestB,
          deployedDigest: digestA,
          startedAt: 1765100400,
        },
        {
          ...entries[1],
          id: 21,
          trigger: 'manual',
          previousDigest: digestB,
          deployedDigest: digestA,
          startedAt: 1765100100,
        },
      ],
      {
        ...composeStack,
        ImagePins: {
          nginx: {
            image: `nginx@${digestA}`,
            digest: digestA,
            pinnedAt: 1,
            pinnedBy: 'admin',
          },
        },
      }
    );

    const rollbackRow = (await screen.findByText('Rollback')).closest('tr')!;
    expect(within(rollbackRow).getByText('Pinned')).toBeVisible();
    expect(screen.getAllByText('Pinned')).toHaveLength(1);
  });

  it('flags pins of services the stack file no longer has', async () => {
    renderComponent(entries, {
      ...composeStack,
      ImagePins: {
        gone: {
          image: `nginx@${digestA}`,
          digest: digestA,
          pinnedAt: 1,
          pinnedBy: 'admin',
        },
        nginx: {
          image: `nginx@${digestA}`,
          digest: digestA,
          pinnedAt: 1,
          pinnedBy: 'admin',
        },
      },
    });

    const gone = await screen.findByText(/gone pinned to/);
    await waitFor(() =>
      expect(
        within(gone.closest('li')!).getByText('service not in stack')
      ).toBeVisible()
    );
    expect(
      within(screen.getByText(/nginx pinned to/).closest('li')!).queryByText(
        'service not in stack'
      )
    ).not.toBeInTheDocument();
  });
});
