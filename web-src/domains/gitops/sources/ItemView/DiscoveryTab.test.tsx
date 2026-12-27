import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';

import { withTestQueryProvider } from '@/core/query/test-support/withTestQuery';
import { withTestRouter } from '@/core/test-support/withRouter';
import { withUserProvider } from '@/core/test-support/withUserProvider';
import { server } from '@/core/test-support/setup/server';
import { createMockEnvironment } from '@/core/test-support/test-mocks';

import { SourceDetail } from '../queries/useSource';

import { DiscoveryTab } from './DiscoveryTab';

const source = {
  id: 3,
  name: 'infra',
  type: 'git',
  url: 'https://github.com/org/infra',
  status: 'healthy',
  lastSync: 0,
  connection: {},
  access: {},
  targets: [],
  discovery: {
    enabled: true,
    referenceName: 'refs/heads/main',
    webhookId: 'secret-id',
    commit: '4e2a1f0c9d',
    checkedAt: 1735200000,
    deployments: [
      {
        path: 'apps/web',
        referenceName: 'refs/heads/main',
        environmentId: 4,
        stackId: 12,
        commit: '4e2a1f0c9d',
        status: 'deployed',
        updatedAt: 1735200000,
      },
      {
        path: 'apps/bad',
        referenceName: 'refs/heads/main',
        commit: '4e2a1f0c9d',
        status: 'invalid',
        error: '"node9" is not a deployment target',
        updatedAt: 1735100000,
      },
    ],
  },
} as unknown as SourceDetail;

function renderTab(isEditing: boolean) {
  server.use(
    http.get('/api/endpoints', () =>
      HttpResponse.json([createMockEnvironment({ Id: 4, Name: 'Node 4' })], {
        headers: { 'x-total-count': '1', 'x-total-available': '1' },
      })
    )
  );

  const Wrapped = withTestQueryProvider(
    withUserProvider(
      withTestRouter(() => (
        <DiscoveryTab
          source={source}
          isEditing={isEditing}
          onEditingChange={vi.fn()}
        />
      ))
    )
  );

  return render(<Wrapped />);
}

describe('DiscoveryTab', () => {
  it('shows the branch, the webhook and each folder', async () => {
    renderTab(false);

    expect(screen.getByTestId('source-discovery-branch')).toHaveTextContent(
      'refs/heads/main'
    );
    expect(screen.getByTestId('source-discovery-webhook')).toHaveTextContent(
      '/api/gitops/discovery/webhooks/secret-id'
    );
    expect(await screen.findByText('Node 4')).toBeVisible();
    expect(screen.getByText('Stack created')).toBeVisible();
    expect(
      screen.getByText('"node9" is not a deployment target')
    ).toBeVisible();
  });

  it('turns discovery off', async () => {
    let saved: unknown;
    server.use(
      http.put('/api/gitops/sources/3/discovery', async ({ request }) => {
        saved = await request.json();
        return HttpResponse.json({});
      })
    );
    const user = userEvent.setup();
    renderTab(true);

    await user.click(
      screen.getByLabelText('Deploy folders that are added to the branch')
    );
    await user.click(screen.getByRole('button', { name: 'Save Changes' }));

    await waitFor(() =>
      expect(saved).toEqual({
        enabled: false,
        referenceName: 'refs/heads/main',
      })
    );
  });
});
