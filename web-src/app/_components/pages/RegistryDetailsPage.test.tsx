import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';

import { server } from '@/core/test-support/setup/server';
import { withTestQueryProvider } from '@/core/query/test-support/withTestQuery';
import { withUserProvider } from '@/core/test-support/withUserProvider';
import { withTestRouter } from '@/core/test-support/withRouter';
import { createMockUser } from '@/core/test-support/test-mocks';
import { RegistryTypes } from '@/domains/registries';
import { Role, UserViewModel } from '@/domains/users';

import { RegistryDetailsContent } from './RegistryDetailsPage';

const push = vi.fn();

vi.mock('next/navigation', () => ({
  useParams: () => ({}),
  usePathname: () => '/',
  useRouter: () => ({ push }),
  useSearchParams: () => new URLSearchParams(),
}));

const offline = {
  EndpointId: 3,
  EndpointName: 'cluster-offline',
  Namespaces: ['apps'],
  RetriesAutomatically: true,
};

function registry(pending: (typeof offline)[] = []) {
  return {
    Id: 1,
    Type: RegistryTypes.DOCKERHUB,
    Name: 'hub',
    URL: 'docker.io',
    BaseURL: '',
    Authentication: true,
    Username: 'user',
    RegistryAccesses: null,
    Gitlab: { ProjectId: 0, InstanceURL: '', ProjectPath: '' },
    Quay: { OrganisationName: '' },
    Github: { UseOrganisation: false, OrganisationName: '' },
    Ecr: { Region: '' },
    ...(pending.length > 0 ? { PendingKubernetesSecretSync: pending } : {}),
  };
}

beforeEach(() => {
  push.mockReset();
  server.use(http.get('/api/registries', () => HttpResponse.json([])));
});

it('lists the pending environments and clears the list after a successful retry', async () => {
  let pending = [offline];
  server.use(
    http.get('/api/registries/1', () => HttpResponse.json(registry(pending))),
    http.post('/api/registries/1/kubernetes-secret-sync', () => {
      pending = [];
      return HttpResponse.json([]);
    })
  );

  renderDetails();

  expect(await screen.findByText('cluster-offline')).toBeVisible();

  await userEvent.click(screen.getByRole('button', { name: /Retry now/ }));

  await vi.waitFor(() =>
    expect(screen.queryByText('cluster-offline')).not.toBeInTheDocument()
  );
});

it('stays on the page after a save that left environments pending', async () => {
  let saved = false;
  server.use(
    http.get('/api/registries/1', () =>
      HttpResponse.json(registry(saved ? [offline] : []))
    ),
    http.put('/api/registries/1', () => {
      saved = true;
      return HttpResponse.json(
        registry([{ ...offline, Error: 'connect: no route to host' } as never])
      );
    })
  );

  renderDetails();

  const password = await screen.findByTestId('registry-password-input');
  await userEvent.type(password, 'new-token');
  await userEvent.click(
    screen.getByRole('button', { name: 'Update registry' })
  );

  expect(await screen.findByText('connect: no route to host')).toBeVisible();
  expect(push).not.toHaveBeenCalled();
  expect(password).toHaveValue('');
});

function renderDetails() {
  const Wrapped = withTestQueryProvider(
    withUserProvider(
      withTestRouter(() => <RegistryDetailsContent registryId={1} />),
      new UserViewModel(createMockUser({ Id: 1, Role: Role.Admin }))
    )
  );

  return render(<Wrapped />);
}
