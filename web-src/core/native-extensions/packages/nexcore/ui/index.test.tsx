import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { vi } from 'vitest';

import type {
  ComposeDeployInput,
  NativeExtensionCompose,
  NativeExtensionPageProps,
} from '@/core/native-extensions/sdk';

import NexCorePage from './index';

const replicaConfig = {
  role: 'replica',
  channel: 'edge',
  masterUrl: 'https://nexcore.example.com',
  repository: 'owner/site',
  branch: 'main',
  publicKey: 'MCowBQYDK2VwAyEAabcdefghijklmnopqrstuvwxyz0=',
  port: 8081,
};

function fixture() {
  const compose = {
    plan: vi.fn(),
    deploy: vi.fn().mockResolvedValue({
      accepted: true,
      mode: 'create',
      environmentId: 3,
      stackId: 9,
    }),
    ownedStacks: vi.fn().mockResolvedValue({
      environmentIds: [3],
      stacks: [
        {
          id: 7,
          name: 'shop-site',
          environmentId: 3,
          status: 1,
          updatedAt: 0,
        },
      ],
    }),
    readLabels: vi.fn().mockResolvedValue({
      environmentId: 3,
      stackId: 7,
      workloads: [
        {
          name: 'shop-site-site-1',
          service: 'site',
          kind: 'container',
          state: 'running',
          labels: {
            'nexcore.role': 'replica',
            'nexcore.config': JSON.stringify(replicaConfig),
          },
        },
      ],
    }),
    readImages: vi.fn(),
  } satisfies NativeExtensionCompose;
  const props: NativeExtensionPageProps = {
    compose,
    storage: { read: vi.fn(), write: vi.fn() },
  };
  return { compose, props };
}

it('lists owned stacks with their role and container states', async () => {
  const { compose, props } = fixture();
  render(<NexCorePage {...props} />);
  expect(await screen.findByText('1 NexCore stack.')).toBeVisible();
  const row = screen.getByRole('row', { name: /shop-site/ });
  expect(within(row).getByText('Replica')).toBeVisible();
  expect(within(row).getByText('owner/site@main')).toBeVisible();
  expect(within(row).getByText('site: running')).toBeVisible();
  expect(compose.readLabels).toHaveBeenCalledWith({
    environmentId: 3,
    stackId: 7,
  });
});

it('deploys a master through the host review with secrets left to Vessel', async () => {
  const user = userEvent.setup();
  const { compose, props } = fixture();
  render(<NexCorePage {...props} />);
  await screen.findByText('1 NexCore stack.');

  const submit = screen.getByRole('button', { name: 'Review and deploy' });
  expect(submit).toBeDisabled();
  await user.type(screen.getByLabelText('Stack name'), 'nexcore-master');
  await user.type(screen.getByLabelText(/Build targets/), 'Owner/Site@main');
  await user.click(submit);

  await waitFor(() => expect(compose.deploy).toHaveBeenCalledTimes(1));
  const input = compose.deploy.mock.calls[0][0] as ComposeDeployInput;
  expect(input).toMatchObject({
    environmentId: 3,
    stackId: undefined,
    name: 'nexcore-master',
  });
  expect(input.stackFileContent).toContain('builder-node:');
  expect(input.env).toContainEqual({
    name: 'BUILD_TARGETS',
    value: 'owner/site@main',
  });
  for (const entry of input.env.filter((e) => e.secret))
    expect(entry.value).toBeUndefined();
  expect(
    await screen.findByText(/Creating stack nexcore-master/)
  ).toBeVisible();
  expect(compose.ownedStacks).toHaveBeenCalledTimes(2);
});

it('edits a stack from its stored settings and updates it in place', async () => {
  const user = userEvent.setup();
  const { compose, props } = fixture();
  compose.deploy.mockResolvedValue({
    accepted: true,
    mode: 'update',
    environmentId: 3,
    stackId: 7,
  });
  render(<NexCorePage {...props} />);
  await user.click(
    await screen.findByRole('button', { name: 'Edit shop-site' })
  );
  expect(screen.getByLabelText('Repository')).toHaveValue('owner/site');
  const branch = screen.getByLabelText('Branch');
  await user.clear(branch);
  await user.type(branch, 'release');
  await user.click(screen.getByRole('button', { name: 'Review and update' }));

  await waitFor(() => expect(compose.deploy).toHaveBeenCalledTimes(1));
  const input = compose.deploy.mock.calls[0][0] as ComposeDeployInput;
  expect(input).toMatchObject({
    environmentId: 3,
    stackId: 7,
    name: 'shop-site',
  });
  expect(input.env).toContainEqual({ name: 'GITHUB_BRANCH', value: 'release' });
  expect(await screen.findByText(/Updating stack shop-site/)).toBeVisible();
});

it('explains a refused port grant without losing the form', async () => {
  const user = userEvent.setup();
  const { compose, props } = fixture();
  compose.deploy.mockRejectedValue(
    Object.assign(new Error('Forbidden'), { status: 403 })
  );
  render(<NexCorePage {...props} />);
  await screen.findByText('1 NexCore stack.');
  await user.type(screen.getByLabelText('Stack name'), 'nexcore-master');
  await user.type(screen.getByLabelText(/Build targets/), 'owner/site');
  await user.click(screen.getByRole('button', { name: 'Review and deploy' }));
  expect(await screen.findByText(/publishing ports/)).toBeVisible();
  expect(screen.getByLabelText('Stack name')).toHaveValue('nexcore-master');
});

it('reports a cancelled review and invalid build targets', async () => {
  const user = userEvent.setup();
  const { compose, props } = fixture();
  compose.deploy.mockResolvedValue(undefined);
  render(<NexCorePage {...props} />);
  await screen.findByText('1 NexCore stack.');
  await user.type(screen.getByLabelText('Stack name'), 'nexcore-master');
  await user.type(screen.getByLabelText(/Build targets/), 'not a target');
  expect(
    screen.getByRole('button', { name: 'Review and deploy' })
  ).toBeDisabled();
  expect(screen.getByText('Build target not is invalid.')).toBeVisible();
  await user.clear(screen.getByLabelText(/Build targets/));
  await user.type(screen.getByLabelText(/Build targets/), 'owner/site');
  await user.click(screen.getByRole('button', { name: 'Review and deploy' }));
  expect(
    await screen.findByText('Cancelled. Nothing was deployed.')
  ).toBeVisible();
});

it('asks for the grants when the host provides no Compose API', () => {
  render(<NexCorePage storage={{ read: vi.fn(), write: vi.fn() }} />);
  expect(screen.getByRole('status')).toHaveTextContent(
    'needs the Compose deployment and label read grants'
  );
});

const masterConfig = {
  role: 'master',
  channel: 'edge',
  buildTargets: ['owner/site@main', 'owner/docs@main'],
  platforms: ['linux-x64'],
  port: 8080,
  builders: ['node'],
};

/** A master on environment 3 and the shop-site replica on environment 5. */
function withMaster() {
  const { compose, props } = fixture();
  compose.ownedStacks.mockResolvedValue({
    environmentIds: [3, 5],
    environments: [
      { id: 3, name: 'control' },
      { id: 5, name: 'edge' },
    ],
    stacks: [
      { id: 6, name: 'nexcore', environmentId: 3, status: 1, updatedAt: 0 },
      { id: 7, name: 'shop-site', environmentId: 5, status: 1, updatedAt: 0 },
    ],
  });
  compose.readLabels.mockImplementation(async ({ stackId }) => ({
    environmentId: stackId === 6 ? 3 : 5,
    stackId,
    workloads: [
      {
        name: `stack-${stackId}`,
        service: stackId === 6 ? 'master' : 'site',
        kind: 'container',
        state: 'running',
        labels: {
          'nexcore.role': stackId === 6 ? 'master' : 'replica',
          'nexcore.config': JSON.stringify(
            stackId === 6 ? masterConfig : replicaConfig
          ),
        },
      },
    ],
  }));
  return { compose, props };
}

it('runs a new master and its builders on different environments', async () => {
  const user = userEvent.setup();
  const { compose, props } = withMaster();
  render(<NexCorePage {...props} />);
  await screen.findByText('2 NexCore stacks.');
  expect(
    within(screen.getByRole('row', { name: /shop-site/ })).getByText('edge (5)')
  ).toBeVisible();

  await user.type(screen.getByLabelText('Stack name'), 'nexcore-b');
  await user.type(screen.getByLabelText(/Build targets/), 'owner/site');
  await user.selectOptions(
    screen.getByLabelText('Where builders run'),
    'other'
  );
  await user.selectOptions(screen.getByLabelText('Builders environment'), '5');
  await user.type(
    screen.getByLabelText(/Master URL for builders/),
    'https://nexcore.example.com'
  );
  await user.click(screen.getByRole('button', { name: 'Review and deploy' }));

  await waitFor(() => expect(compose.deploy).toHaveBeenCalledTimes(2));
  const [master, builders] = compose.deploy.mock.calls.map(
    (call) => call[0] as ComposeDeployInput
  );
  expect(master).toMatchObject({ environmentId: 3, name: 'nexcore-b' });
  expect(master.stackFileContent).not.toContain('builder-');
  expect(builders).toMatchObject({
    environmentId: 5,
    name: 'nexcore-b-builders',
  });
  expect(builders.stackFileContent).toContain('builder-node-1:');
  expect(builders.env).toContainEqual({
    name: 'MASTER_URL',
    value: 'https://nexcore.example.com',
  });
  expect(
    await screen.findByText(/Creating builders stack nexcore-b-builders/)
  ).toBeVisible();
});

it('deploys a builders stack picked from the role dropdown', async () => {
  const user = userEvent.setup();
  const { props } = withMaster();
  render(<NexCorePage {...props} />);
  await screen.findByText('2 NexCore stacks.');

  await user.selectOptions(screen.getByLabelText('Role'), 'builders');
  expect(screen.getByLabelText('Stack name')).toHaveAttribute(
    'placeholder',
    'nexcore-builders'
  );
  expect(screen.getByLabelText('node')).toBeChecked();
  expect(screen.getByLabelText('Builders per kind')).toBeVisible();
  expect(screen.getByLabelText('Master URL')).toBeVisible();
  expect(screen.queryByLabelText('Where builders run')).not.toBeInTheDocument();
});

describe('repositories page', () => {
  it('lists build targets with the replica stacks that serve them', async () => {
    const { props } = withMaster();
    render(<NexCorePage {...props} slot="repositories" />);
    const site = await screen.findByRole('row', { name: /owner\/site@main/ });
    expect(
      within(site).getByRole('link', { name: 'shop-site' })
    ).toHaveAttribute(
      'href',
      '/5/docker/stacks/shop-site?id=7&type=2&regular=true'
    );
    const docs = screen.getByRole('row', { name: /owner\/docs@main/ });
    expect(within(docs).getByText('No replica serves it yet.')).toBeVisible();
    expect(
      within(docs).getByRole('link', {
        name: 'Deploy a replica for owner/docs@main',
      })
    ).toHaveAttribute(
      'href',
      '/apps/nexcore/stacks?role=replica&repository=owner%2Fdocs&branch=main&masterUrl=https%3A%2F%2Fnexcore.example.com'
    );
  });

  it('adds a repository by updating the master through the review', async () => {
    const user = userEvent.setup();
    const { compose, props } = withMaster();
    compose.deploy.mockResolvedValue({
      accepted: true,
      mode: 'update',
      environmentId: 3,
      stackId: 6,
    });
    render(<NexCorePage {...props} slot="repositories" />);
    await user.type(
      await screen.findByLabelText(/^Repository/),
      'https://github.com/Owner/API'
    );
    await user.click(screen.getByRole('button', { name: 'Review and add' }));

    await waitFor(() => expect(compose.deploy).toHaveBeenCalledTimes(1));
    const input = compose.deploy.mock.calls[0][0] as ComposeDeployInput;
    expect(input).toMatchObject({
      environmentId: 3,
      stackId: 6,
      name: 'nexcore',
    });
    expect(input.env).toContainEqual({
      name: 'BUILD_TARGETS',
      value: 'owner/site@main,owner/docs@main,owner/api@main',
    });
    for (const entry of input.env.filter((e) => e.secret))
      expect(entry.value).toBeUndefined();
    expect(await screen.findByText(/Added owner\/api@main/)).toBeVisible();
  });

  it('removes a repository from the master', async () => {
    const user = userEvent.setup();
    const { compose, props } = withMaster();
    render(<NexCorePage {...props} slot="repositories" />);
    await user.click(
      await screen.findByRole('button', { name: 'Remove owner/docs@main' })
    );
    await waitFor(() => expect(compose.deploy).toHaveBeenCalledTimes(1));
    expect(
      (compose.deploy.mock.calls[0][0] as ComposeDeployInput).env
    ).toContainEqual({ name: 'BUILD_TARGETS', value: 'owner/site@main' });
  });

  it('points to the stacks page when there is no master', async () => {
    const { props } = fixture();
    render(<NexCorePage {...props} slot="repositories" />);
    expect(
      await screen.findByRole('link', { name: 'Deploy a master' })
    ).toHaveAttribute('href', '/apps/nexcore/stacks');
  });
});

it('prefills a replica from the repositories page link', async () => {
  window.history.pushState(
    {},
    '',
    '/apps/nexcore/stacks?role=replica&repository=owner%2Fdocs&branch=main&masterUrl=https%3A%2F%2Fnexcore.example.com'
  );
  const { props } = fixture();
  render(<NexCorePage {...props} slot="stacks" />);
  await screen.findByText('1 NexCore stack.');
  expect(screen.getByLabelText('Role')).toHaveValue('replica');
  expect(screen.getByLabelText('Repository')).toHaveValue('owner/docs');
  expect(screen.getByLabelText('Master URL')).toHaveValue(
    'https://nexcore.example.com'
  );
  window.history.pushState({}, '', '/');
});
