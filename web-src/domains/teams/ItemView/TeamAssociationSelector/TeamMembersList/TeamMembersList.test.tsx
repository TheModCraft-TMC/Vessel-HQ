import { render, screen } from '@testing-library/react';
import { HttpResponse, http } from 'msw';

import { Role, UserViewModel } from '@/domains/users';
import { createMockUser } from '@/core/test-support/test-mocks';
import { server } from '@/core/test-support/setup/server';
import { withUserProvider } from '@/core/test-support/withUserProvider';
import { withTestQueryProvider } from '@/core/query/test-support/withTestQuery';
import { TeamRole } from '@/domains/teams';

import { TeamMembersList } from './TeamMembersList';

const teamId = 3;
const leader = createMockUser({
  Id: 5,
  Username: 'leader',
  Role: Role.Standard,
});
const member = createMockUser({
  Id: 6,
  Username: 'member',
  Role: Role.Standard,
});
const roles = { [leader.Id]: TeamRole.Leader, [member.Id]: TeamRole.Member };

beforeEach(() => {
  server.use(
    http.get(`/api/teams/${teamId}/memberships`, () => HttpResponse.json([]))
  );
});

test('renders correctly', () => {
  const queries = renderComponent();

  expect(queries).toBeTruthy();
});

test('keeps team role changes enabled when membership changes are disabled', () => {
  renderComponent({
    users: [new UserViewModel({ Id: 7, Username: 'synced-user' })],
    roles: { 7: TeamRole.Member },
    membershipChangesDisabled: true,
  });

  expect(screen.getByRole('button', { name: /remove/i })).toBeDisabled();
  expect(screen.getByRole('button', { name: /leader/i })).toBeEnabled();
});

test('a team leader cannot remove themselves, only the other members', async () => {
  renderComponent(
    { users: [leader, member], roles, teamId },
    new UserViewModel(leader)
  );

  expect(await screen.findByText('member')).toBeVisible();
  expect(screen.getByTestId('remove-member-member')).toBeVisible();
  expect(screen.queryByTestId('remove-member-leader')).not.toBeInTheDocument();
});

test('an administrator can remove anyone, leaders included', async () => {
  renderComponent(
    { users: [leader, member], roles, teamId },
    new UserViewModel({ Id: 1, Username: 'admin', Role: Role.Admin })
  );

  expect(await screen.findByTestId('remove-member-leader')).toBeVisible();
  expect(screen.getByTestId('remove-member-member')).toBeVisible();
});

function renderComponent(
  props: Partial<Parameters<typeof TeamMembersList>[0]> = {},
  user = new UserViewModel({ Username: 'user' })
) {
  const Wrapped = withTestQueryProvider(
    withUserProvider(TeamMembersList, user)
  );

  return render(<Wrapped users={[]} roles={{}} teamId={3} {...props} />);
}

test.todo('when users list is empty, add all users button is disabled');
test.todo('filter displays expected users');
