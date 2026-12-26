import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';

import { server } from '@/core/test-support/setup/server';
import { withTestQueryProvider } from '@/core/query/test-support/withTestQuery';
import type { StackSecretSync as Status } from '@/domains/stacks/queries/common/useStackSecretSync';

import { StackSecretSync } from './StackSecretSync';

const status: Status = {
  stackId: 4,
  lastCheckedAt: 1800000000,
  paths: [
    {
      sourceId: 1,
      path: 'kv/app',
      state: 'changed',
      baseline: 'deploy',
      deployedVersions: { 'kv/app': 1 },
      observedVersions: { 'kv/app': 2 },
      lastSyncedAt: 1800000000,
    },
    {
      sourceId: 1,
      path: 'kv/shared',
      state: 'error',
      baseline: 'first-check',
      deployedVersions: { 'kv/shared/a': 3 },
      observedVersions: { 'kv/shared/a': 3 },
      error: 'vault read failed with status 503',
    },
    { sourceId: 2, path: 'kv1/legacy', state: 'synced' },
  ],
};

function renderComponent() {
  const Wrapped = withTestQueryProvider(StackSecretSync);
  return render(<Wrapped stackId={4} />);
}

describe('StackSecretSync', () => {
  it('shows the state, versions and errors of each Vault path', async () => {
    server.use(
      http.get('/api/stacks/:id/secret_sync', () => HttpResponse.json(status))
    );

    renderComponent();

    expect(await screen.findByText('Changed in Vault')).toBeVisible();
    expect(screen.getByRole('row', { name: /kv\/app/ })).toHaveTextContent(
      'v1 → v2 in Vault'
    );
    expect(screen.getByText('Check failed')).toBeVisible();
    expect(screen.getByText('vault read failed with status 503')).toBeVisible();
    expect(screen.getByText(/compared with the first check/)).toBeVisible();
    expect(screen.getByText('No versions (KV v1)')).toBeVisible();
  });

  it('checks now and shows the new result', async () => {
    let posted = 0;
    server.use(
      http.get('/api/stacks/:id/secret_sync', () => HttpResponse.json(status)),
      http.post('/api/stacks/:id/secret_sync', () => {
        posted++;
        return HttpResponse.json({
          ...status,
          paths: [
            {
              ...status.paths![0],
              state: 'synced',
              deployedVersions: { 'kv/app': 2 },
            },
          ],
        });
      })
    );

    renderComponent();
    await screen.findByText('Changed in Vault');

    await userEvent.click(screen.getByRole('button', { name: /Check now/ }));

    await waitFor(() => expect(posted).toBe(1));
    expect(await screen.findByText('Synced')).toBeVisible();
    expect(screen.queryByText('Changed in Vault')).not.toBeInTheDocument();
  });
});
