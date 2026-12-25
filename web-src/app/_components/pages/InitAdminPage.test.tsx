import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';

import { server } from '@/core/test-support/setup/server';
import { login } from '@/domains/auth';

import InitAdminLayout from '../../init/admin/layout';
import Page from '../../init/admin/page';

const routerReplace = vi.hoisted(() => vi.fn());

vi.mock('next/navigation', () => ({
  usePathname: () => '/init/admin',
  useRouter: () => ({ push: vi.fn(), replace: routerReplace }),
  useSearchParams: () => new URLSearchParams(),
}));

vi.mock('@/domains/auth', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/domains/auth')>()),
  login: vi.fn().mockResolvedValue({ Id: 1 }),
}));

vi.mock('@/core/session/app-state', () => ({
  getAppState: () => ({ application: {} }),
  initializeAppState: vi.fn().mockResolvedValue(undefined),
}));

vi.mock('@/domains/environments', () => ({
  getEnvironments: vi.fn().mockResolvedValue({ value: [] }),
}));

vi.mock(
  '@/domains/settings/services/settings.service',
  async (importOriginal) => ({
    ...(await importOriginal<
      typeof import('@/domains/settings/services/settings.service')
    >()),
    getSettings: vi.fn().mockResolvedValue({ EnableEdgeComputeFeatures: true }),
  })
);

const PASSWORD = 'correct-horse-battery';

function timeoutResponse() {
  return new HttpResponse(
    JSON.stringify({ message: 'Administrator initialization timeout' }),
    {
      status: 303,
      headers: {
        'Content-Type': 'application/json',
        'redirect-reason': 'AdminInitTimeout',
      },
    }
  );
}

beforeEach(() => {
  vi.clearAllMocks();
  server.use(
    http.get('/api/settings/public', () =>
      HttpResponse.json({ RequiredPasswordLength: 12 })
    ),
    http.get('/api/users/admin/check', () =>
      HttpResponse.json({ message: 'not found' }, { status: 404 })
    )
  );
});

it('creates the first administrator and signs them in', async () => {
  const user = userEvent.setup();
  let initBody: unknown;
  server.use(
    http.post('/api/users/admin/init', async ({ request }) => {
      initBody = await request.json();
      return HttpResponse.json({ Id: 1, Username: 'owner', Role: 1 });
    })
  );

  renderPage();

  const username = await screen.findByLabelText('Username');
  await user.clear(username);
  await user.type(username, 'owner');
  await user.type(screen.getByLabelText('Password'), PASSWORD);
  await user.type(screen.getByLabelText('Confirm password'), PASSWORD);
  await user.click(screen.getByRole('button', { name: 'Create user' }));

  await waitFor(() =>
    expect(routerReplace).toHaveBeenCalledWith('/environments/new')
  );
  expect(initBody).toEqual({ Username: 'owner', Password: PASSWORD });
  expect(login).toHaveBeenCalledWith({ username: 'owner', password: PASSWORD });
});

it('keeps the create button disabled until the password meets the length rule', async () => {
  const user = userEvent.setup();
  renderPage();

  await user.type(await screen.findByLabelText('Password'), 'short');
  await user.type(screen.getByLabelText('Confirm password'), 'short');

  expect(screen.getByRole('button', { name: 'Create user' })).toBeDisabled();
});

it('sends an initialized instance to sign-in', async () => {
  server.use(
    http.get(
      '/api/users/admin/check',
      () => new HttpResponse(null, { status: 204 })
    )
  );

  renderPage();

  await waitFor(() => expect(routerReplace).toHaveBeenCalledWith('/login'));
});

it('explains an expired setup window instead of showing the form', async () => {
  server.use(http.get('/api/users/admin/check', timeoutResponse));

  renderPage();

  expect(await screen.findByText('First-run setup has expired')).toBeVisible();
  expect(screen.queryByLabelText('Username')).not.toBeInTheDocument();
});

it('explains an expired setup window when creation is refused', async () => {
  const user = userEvent.setup();
  server.use(http.post('/api/users/admin/init', timeoutResponse));

  renderPage();

  await user.type(await screen.findByLabelText('Password'), PASSWORD);
  await user.type(screen.getByLabelText('Confirm password'), PASSWORD);
  await user.click(screen.getByRole('button', { name: 'Create user' }));

  expect(await screen.findByText('First-run setup has expired')).toBeVisible();
  expect(login).not.toHaveBeenCalled();
});

// Render through the route layout: setup must work with no signed-in user.
function renderPage() {
  return render(
    <InitAdminLayout>
      <Page />
    </InitAdminLayout>
  );
}
