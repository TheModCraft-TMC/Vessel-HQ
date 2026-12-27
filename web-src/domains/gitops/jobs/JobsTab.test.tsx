import { render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';

import { withTestQueryProvider } from '@/core/query/test-support/withTestQuery';
import { withTestRouter } from '@/core/test-support/withRouter';
import { withUserProvider } from '@/core/test-support/withUserProvider';
import { server } from '@/core/test-support/setup/server';
import { createMockEnvironment } from '@/core/test-support/test-mocks';

import { JobsTab } from './JobsTab';

const runs = [
  {
    id: 2,
    sourceId: 3,
    sourceName: 'infra',
    kind: 'discovery',
    trigger: 'webhook',
    repositoryUrl: 'https://github.com/org/infra',
    referenceName: 'refs/heads/main',
    commit: '4e2a1f0c9d',
    startedAt: 1735200000,
    finishedAt: 1735200042,
    status: 'partial',
    items: [
      {
        path: 'apps/web',
        environmentId: 4,
        stackId: 12,
        stackName: 'apps-web',
        deploymentId: 40,
        status: 'success',
      },
      {
        path: 'apps/bad',
        status: 'invalid',
        error: '"node9" is not a deployment target',
      },
    ],
  },
  {
    id: 1,
    sourceId: 3,
    sourceName: 'infra',
    kind: 'discovery',
    trigger: 'gitops',
    repositoryUrl: 'https://github.com/org/infra',
    startedAt: 1735100000,
    finishedAt: 1735100001,
    status: 'failed',
    error: 'cannot clone the branch refs/heads/main',
    items: [],
  },
];

function renderTab() {
  let lastQuery = '';
  server.use(
    http.get('/api/gitops/runs', ({ request }) => {
      lastQuery = new URL(request.url).search;
      return HttpResponse.json(runs, { headers: { 'x-total-count': '2' } });
    }),
    http.get('/api/endpoints', () =>
      HttpResponse.json(
        [createMockEnvironment({ Id: 4, Name: 'Node 4', Type: 1 })],
        { headers: { 'x-total-count': '1', 'x-total-available': '1' } }
      )
    )
  );

  const Wrapped = withTestQueryProvider(
    withUserProvider(withTestRouter(JobsTab))
  );
  render(<Wrapped />);

  return { query: () => lastQuery };
}

describe('JobsTab', () => {
  it('lists the jobs with status, trigger, source and progress', async () => {
    renderTab();

    const table = await screen.findByTestId('gitops-jobs-table');
    expect(within(table).getByText('Partly failed')).toBeVisible();
    expect(within(table).getByText('Push webhook')).toBeVisible();
    expect(within(table).getAllByText('infra')).toHaveLength(2);
    expect(within(table).getByText('4e2a1f0')).toBeVisible();
    expect(within(table).getByText('1 of 2')).toBeVisible();
    expect(within(table).getByText('42s')).toBeVisible();
  });

  it('shows each workload and the failure reasons of a job', async () => {
    const user = userEvent.setup();
    renderTab();

    await user.click(await screen.findByLabelText('Details of job 2'));
    const details = screen.getByTestId('gitops-job-details-2');
    expect(within(details).getByText('apps/web')).toBeVisible();
    expect(await within(details).findByText('Node 4')).toBeVisible();
    expect(
      within(details).getByRole('link', { name: 'apps-web' })
    ).toBeVisible();
    expect(
      within(details).getByText('Deployment history entry 40')
    ).toBeVisible();
    expect(
      within(details).getByText('"node9" is not a deployment target')
    ).toBeVisible();

    await user.click(screen.getByLabelText('Details of job 1'));
    expect(
      screen.getByText('cannot clone the branch refs/heads/main')
    ).toBeVisible();
  });

  it('filters by status', async () => {
    const user = userEvent.setup();
    const { query } = renderTab();

    await screen.findByTestId('gitops-jobs-table');
    await user.selectOptions(screen.getByLabelText('Status'), 'failed');

    await vi.waitFor(() => expect(query()).toContain('status=failed'));
  });
});
