import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';

import { withTestQueryProvider } from '@/core/query/test-support/withTestQuery';
import { withTestRouter } from '@/core/test-support/withRouter';
import { withUserProvider } from '@/core/test-support/withUserProvider';
import { server } from '@/core/test-support/setup/server';
import { createMockEnvironment } from '@/core/test-support/test-mocks';

import { SourceDetail } from '../queries/useSource';

import { TargetsTab, validateTargets } from './TargetsTab';

const source = {
  id: 3,
  name: 'infra',
  type: 'git',
  url: 'https://github.com/org/infra',
  status: 'healthy',
  lastSync: 0,
  connection: {},
  access: {},
  targets: [{ name: 'node4', aliases: ['edge'], environmentId: 4 }],
  defaultTarget: 'node4',
} as unknown as SourceDetail;

function renderTab(isEditing: boolean) {
  server.use(
    http.get('/api/endpoints', () =>
      HttpResponse.json(
        [
          createMockEnvironment({ Id: 4, Name: 'Node 4' }),
          createMockEnvironment({ Id: 7, Name: 'Cluster' }),
        ],
        { headers: { 'x-total-count': '2', 'x-total-available': '2' } }
      )
    )
  );

  const Wrapped = withTestQueryProvider(
    withUserProvider(
      withTestRouter(() => (
        <TargetsTab
          source={source}
          isEditing={isEditing}
          onEditingChange={vi.fn()}
        />
      ))
    )
  );

  return render(<Wrapped />);
}

describe('TargetsTab', () => {
  it('lists the targets with their environment and the default', async () => {
    renderTab(false);

    expect(await screen.findByText('Node 4')).toBeVisible();
    expect(screen.getByText('(default)')).toBeVisible();
    expect(screen.getByText('edge')).toBeVisible();
  });

  it('saves a new target', async () => {
    let saved: unknown;
    server.use(
      http.put('/api/gitops/sources/3/targets', async ({ request }) => {
        saved = await request.json();
        return HttpResponse.json({});
      })
    );
    const user = userEvent.setup();
    renderTab(true);

    await user.click(screen.getByRole('button', { name: 'Add target' }));
    await user.type(screen.getByLabelText('Name of target 2'), 'Cluster');
    await screen.findAllByRole('option', { name: 'Cluster' });
    await user.selectOptions(
      screen.getByLabelText('Environment of target 2'),
      '7'
    );
    await user.click(screen.getByRole('button', { name: 'Save Changes' }));

    await waitFor(() =>
      expect(saved).toEqual({
        targets: [
          { name: 'node4', aliases: ['edge'], environmentId: 4 },
          { name: 'cluster', aliases: [], environmentId: 7 },
        ],
        defaultTarget: 'node4',
      })
    );
  });
});

describe('validateTargets', () => {
  it('refuses a name used twice and a target without an environment', () => {
    expect(
      validateTargets([
        { key: 0, name: 'node4', aliases: '', environmentId: 4 },
        { key: 1, name: 'other', aliases: 'NODE4', environmentId: 7 },
      ])
    ).toBe('"node4" is used twice');
    expect(
      validateTargets([
        { key: 0, name: 'node4', aliases: '', environmentId: 0 },
      ])
    ).toBe('Choose an environment for "node4"');
    expect(
      validateTargets([
        { key: 0, name: 'node 4', aliases: '', environmentId: 4 },
      ])
    ).toMatch(/must be lowercase/);
  });
});
