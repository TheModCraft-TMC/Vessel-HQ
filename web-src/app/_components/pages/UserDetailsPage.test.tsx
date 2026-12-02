import { render, screen } from '@testing-library/react';
import { http, HttpResponse } from 'msw';

import { server } from '@/core/test-support/setup/server';
import { withTestQueryProvider } from '@/core/query/test-support/withTestQuery';
import { withUserProvider } from '@/core/test-support/withUserProvider';
import { withTestRouter } from '@/core/test-support/withRouter';
import { createMockUser } from '@/core/test-support/test-mocks';
import { AuthenticationMethod } from '@/domains/settings';
import { Role, UserViewModel } from '@/domains/users';

import { UserDetailsContent } from './UserDetailsPage';

vi.mock('next/navigation', () => ({
  usePathname: () => '/',
  useRouter: () => ({ push: vi.fn() }),
  useSearchParams: () => new URLSearchParams(),
}));

const admin = createMockUser({ Id: 1, Username: 'admin', Role: Role.Admin });
const secondAdmin = createMockUser({
  Id: 2,
  Username: 'second',
  Role: Role.Admin,
});
const standard = createMockUser({
  Id: 3,
  Username: 'standard',
  Role: Role.Standard,
});

beforeEach(() => {
  server.use(
    http.get('/api/settings/public', () =>
      HttpResponse.json({
        AuthenticationMethod: AuthenticationMethod.LDAP,
        RequiredPasswordLength: 12,
      })
    ),
    http.get('/api/users/:id', ({ params }) =>
      HttpResponse.json(
        [admin, secondAdmin, standard].find(
          (user) => user.Id === Number(params.id)
        )
      )
    )
  );
});

it('locks the administrator switch on the only administrator', async () => {
  server.use(
    http.get('/api/users', () => HttpResponse.json([admin, standard]))
  );

  renderDetails(admin.Id);

  await screen.findByTestId('user-administrator-switch');
  await vi.waitFor(() => expect(screen.getByRole('checkbox')).toBeDisabled());
});

it('keeps the administrator switch editable when another administrator exists', async () => {
  let listedUsers = false;
  server.use(
    http.get('/api/users', () => {
      listedUsers = true;
      return HttpResponse.json([admin, secondAdmin, standard]);
    })
  );

  renderDetails(admin.Id);

  await screen.findByTestId('user-administrator-switch');
  await vi.waitFor(() => expect(listedUsers).toBe(true));
  expect(screen.getByRole('checkbox')).toBeEnabled();
});

function renderDetails(userId: number) {
  const Wrapped = withTestQueryProvider(
    withUserProvider(
      withTestRouter(() => <UserDetailsContent userId={userId} />),
      new UserViewModel(admin)
    )
  );

  return render(<Wrapped />);
}
