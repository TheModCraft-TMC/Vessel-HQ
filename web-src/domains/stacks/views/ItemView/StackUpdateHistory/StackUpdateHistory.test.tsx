import { render, screen, within } from '@testing-library/react';
import { http, HttpResponse } from 'msw';

import { server } from '@/core/test-support/setup/server';
import { withTestQueryProvider } from '@/core/query/test-support/withTestQuery';
import type { ImageUpdateHistoryEntry } from '@/domains/stacks/queries/common/useStackImageUpdateHistory';

import { StackUpdateHistory } from './StackUpdateHistory';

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
    message: 'Swarm did not converge within 5 minutes',
  },
];

function renderComponent(response: ImageUpdateHistoryEntry[] = entries) {
  let requestedPath = '';
  server.use(
    http.get('/api/stacks/:id/image_update_history', ({ request }) => {
      requestedPath = new URL(request.url).pathname;
      return HttpResponse.json(response);
    })
  );

  const Wrapped = withTestQueryProvider(StackUpdateHistory);
  render(<Wrapped stackId={7} />);

  return { requestedPath: () => requestedPath };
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
      within(unknownRow).getByText('Swarm did not converge within 5 minutes')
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
});
