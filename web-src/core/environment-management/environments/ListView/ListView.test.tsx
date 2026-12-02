import { act, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';

import {
  notifyError,
  notifySuccess,
} from '@/ui/components/toast/notifications';
import { createMockEnvironment } from '@/core/test-support/test-mocks';
import { withTestQueryProvider } from '@/core/query/test-support/withTestQuery';
import { withTestRouter } from '@/core/test-support/withRouter';
import { withUserProvider } from '@/core/test-support/withUserProvider';
import { server } from '@/core/test-support/setup/server';
import { Environment } from '@/domains/environments';

import { ListView } from './ListView';

const CALLBACK_SETTLE_MS = 50;

vi.mock('@/ui/components/dialog/confirm', () => ({
  confirmDelete: vi.fn(() => Promise.resolve(true)),
}));

vi.mock('@/ui/components/toast/notifications', () => ({
  notifyError: vi.fn(),
  notifySuccess: vi.fn(),
}));

vi.mock('./EnvironmentsDatatable', () => ({
  EnvironmentsDatatable: ({
    onRemove,
  }: {
    onRemove(environments: Environment[]): void;
  }) => (
    <button
      type="button"
      onClick={() =>
        onRemove([
          createMockEnvironment({ Id: 1, Name: 'env-1' }),
          createMockEnvironment({ Id: 2, Name: 'env-2' }),
        ])
      }
    >
      Remove environments
    </button>
  ),
}));

beforeEach(() => {
  vi.clearAllMocks();
});

it('shows one success toast when every environment is removed', async () => {
  server.use(
    http.post(
      '/api/endpoints/delete',
      () => new HttpResponse(null, { status: 204 })
    )
  );

  await removeEnvironments();

  expect(notifySuccess).toHaveBeenCalledTimes(1);
  expect(notifySuccess).toHaveBeenCalledWith(
    'Environments successfully removed',
    'env-1, env-2'
  );
});

it('names only the removed environments in the success toast when some fail', async () => {
  server.use(
    http.post('/api/endpoints/delete', () =>
      HttpResponse.json({ deleted: [1], errors: [2] }, { status: 206 })
    )
  );

  await removeEnvironments();

  expect(notifySuccess).toHaveBeenCalledTimes(1);
  expect(notifySuccess).toHaveBeenCalledWith(
    'Environment successfully removed',
    'env-1'
  );
  expect(notifyError).toHaveBeenCalledWith(
    'Failed to remove environment env-2',
    undefined
  );
});

async function removeEnvironments() {
  const Wrapped = withTestQueryProvider(
    withUserProvider(withTestRouter(ListView))
  );
  render(<Wrapped />);

  await userEvent.click(
    screen.getByRole('button', { name: 'Remove environments' })
  );

  await waitFor(() => expect(notifySuccess).toHaveBeenCalled());
  await act(
    () =>
      new Promise<void>((resolve) => {
        setTimeout(resolve, CALLBACK_SETTLE_MS);
      })
  );
}
