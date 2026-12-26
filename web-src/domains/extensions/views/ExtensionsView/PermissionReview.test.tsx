import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { vi } from 'vitest';

import type { ExtensionRecord } from '../../models/types';

import { PermissionReview } from './PermissionReview';

const environmentList = vi.hoisted(() => ({
  isLoading: false,
  environments: [] as { Id: number; Name: string }[],
}));
vi.mock('@/domains/environments', () => ({
  useEnvironmentList: () => environmentList,
}));

const extension: ExtensionRecord = {
  id: 1,
  manifest: {
    id: 'org.example.inspector',
    name: 'Inspector',
    version: '1.0.0',
    apiVersion: 'v1',
    packageDigest: `sha256:${'a'.repeat(64)}`,
    permissions: [
      { capability: 'ui.native', environmentIds: [] },
      { capability: 'containers.read', environmentIds: [1, 2] },
    ],
  },
  revision: 3,
  status: 'pending_approval',
  grants: [],
  trustedNativeUI: false,
  updatedAt: 1,
};

it('requires a separate trust acknowledgement before approving native UI', async () => {
  const onApprove = vi.fn().mockResolvedValue(undefined);
  const user = userEvent.setup();
  render(
    <PermissionReview
      extension={extension}
      busy={false}
      onCancel={vi.fn()}
      onApprove={onApprove}
    />
  );

  expect(
    screen
      .getAllByRole('checkbox')
      .every((checkbox) => !(checkbox as HTMLInputElement).checked)
  ).toBe(true);
  await user.click(screen.getByLabelText('Run native UI code'));
  expect(
    screen.getByRole('button', { name: 'Save permission approval' })
  ).toBeDisabled();
  expect(onApprove).not.toHaveBeenCalled();
  await user.click(
    screen.getByLabelText(
      'I trust this package to run code inside the Vessel console.'
    )
  );
  await user.click(
    screen.getByRole('button', { name: 'Save permission approval' })
  );

  expect(onApprove).toHaveBeenCalledWith({
    revision: 3,
    trustedNativeUI: true,
    serviceReadEnabled: false,
    grants: [{ capability: 'ui.native', environmentIds: [] }],
  });
});

it('approves only selected environment scopes and includes the reviewed revision', async () => {
  const onApprove = vi.fn().mockResolvedValue(undefined);
  const user = userEvent.setup();
  render(
    <PermissionReview
      extension={extension}
      busy={false}
      onCancel={vi.fn()}
      onApprove={onApprove}
    />
  );

  await user.click(screen.getByLabelText('containers.read — environment 2'));
  await user.click(
    screen.getByRole('button', { name: 'Save permission approval' })
  );

  await waitFor(() =>
    expect(onApprove).toHaveBeenCalledWith({
      revision: 3,
      trustedNativeUI: false,
      serviceReadEnabled: false,
      grants: [{ capability: 'containers.read', environmentIds: [2] }],
    })
  );
});

it('does not reuse native trust when the native permission is deselected', async () => {
  const onApprove = vi.fn().mockResolvedValue(undefined);
  const user = userEvent.setup();
  render(
    <PermissionReview
      extension={extension}
      busy={false}
      onCancel={vi.fn()}
      onApprove={onApprove}
    />
  );
  await user.click(screen.getByLabelText('Run native UI code'));
  await user.click(
    screen.getByLabelText(
      'I trust this package to run code inside the Vessel console.'
    )
  );
  await user.click(screen.getByLabelText('Run native UI code'));
  await user.click(
    screen.getByRole('button', { name: 'Save permission approval' })
  );
  expect(onApprove).toHaveBeenCalledWith({
    revision: 3,
    trustedNativeUI: false,
    serviceReadEnabled: false,
    grants: [],
  });
});

const serviceExtension: ExtensionRecord = {
  ...extension,
  serviceReadEnabled: true,
  manifest: {
    ...extension.manifest,
    permissions: [{ capability: 'environments.read', environmentIds: [1, 2] }],
  },
};
const serviceLabel =
  'Allow unattended read-only gRPC access to selected environments';

it('requires a new unchecked service access acknowledgement after selecting environment reads', async () => {
  const onApprove = vi.fn().mockResolvedValue(undefined);
  const user = userEvent.setup();
  render(
    <PermissionReview
      extension={serviceExtension}
      busy={false}
      onCancel={vi.fn()}
      onApprove={onApprove}
    />
  );
  expect(screen.queryByLabelText(serviceLabel)).not.toBeInTheDocument();
  await user.click(screen.getByLabelText('environments.read — environment 2'));
  expect(screen.getByLabelText(serviceLabel)).not.toBeChecked();
  await user.click(screen.getByLabelText(serviceLabel));
  await user.click(
    screen.getByRole('button', { name: 'Save permission approval' })
  );
  expect(onApprove).toHaveBeenCalledWith({
    revision: 3,
    trustedNativeUI: false,
    serviceReadEnabled: true,
    grants: [{ capability: 'environments.read', environmentIds: [2] }],
  });
});

it('clears unattended service approval when the environment scopes change', async () => {
  const onApprove = vi.fn().mockResolvedValue(undefined);
  const user = userEvent.setup();
  render(
    <PermissionReview
      extension={serviceExtension}
      busy={false}
      onCancel={vi.fn()}
      onApprove={onApprove}
    />
  );
  await user.click(screen.getByLabelText('environments.read — environment 1'));
  await user.click(screen.getByLabelText('environments.read — environment 2'));
  await user.click(screen.getByLabelText(serviceLabel));
  await user.click(screen.getByLabelText('environments.read — environment 1'));
  expect(screen.getByLabelText(serviceLabel)).not.toBeChecked();
  await user.click(
    screen.getByRole('button', { name: 'Save permission approval' })
  );
  expect(onApprove).toHaveBeenCalledWith({
    revision: 3,
    trustedNativeUI: false,
    serviceReadEnabled: false,
    grants: [{ capability: 'environments.read', environmentIds: [2] }],
  });
});

it('does not retain unattended access after all environment scopes are removed and reselected', async () => {
  const onApprove = vi.fn().mockResolvedValue(undefined);
  const user = userEvent.setup();
  render(
    <PermissionReview
      extension={serviceExtension}
      busy={false}
      onCancel={vi.fn()}
      onApprove={onApprove}
    />
  );
  await user.click(screen.getByLabelText('environments.read — environment 1'));
  await user.click(screen.getByLabelText(serviceLabel));
  await user.click(screen.getByLabelText('environments.read — environment 1'));
  expect(screen.queryByLabelText(serviceLabel)).not.toBeInTheDocument();
  await user.click(screen.getByLabelText('environments.read — environment 1'));
  expect(screen.getByLabelText(serviceLabel)).not.toBeChecked();
  await user.click(
    screen.getByRole('button', { name: 'Save permission approval' })
  );
  expect(onApprove).toHaveBeenCalledWith({
    revision: 3,
    trustedNativeUI: false,
    serviceReadEnabled: false,
    grants: [{ capability: 'environments.read', environmentIds: [1] }],
  });
});

const networkExtension: ExtensionRecord = {
  ...extension,
  manifest: {
    ...extension.manifest,
    permissions: [
      {
        capability: 'stacks.network.read',
        environmentIds: [1, 2],
        stackIds: [5, 6],
      },
    ],
  },
};

it('requires both explicit stack and environment selection for stack network access', async () => {
  const onApprove = vi.fn().mockResolvedValue(undefined);
  const user = userEvent.setup();
  render(
    <PermissionReview
      extension={networkExtension}
      busy={false}
      onCancel={vi.fn()}
      onApprove={onApprove}
    />
  );
  expect(
    screen
      .getAllByRole('checkbox')
      .every((checkbox) => !(checkbox as HTMLInputElement).checked)
  ).toBe(true);
  await user.click(
    screen.getByLabelText('stacks.network.read — environment 2')
  );
  await user.click(
    screen.getByRole('button', { name: 'Save permission approval' })
  );
  expect(onApprove).toHaveBeenLastCalledWith({
    revision: 3,
    trustedNativeUI: false,
    serviceReadEnabled: false,
    grants: [],
  });
  await user.click(screen.getByLabelText('stacks.network.read — stack 6'));
  await user.click(
    screen.getByRole('button', { name: 'Save permission approval' })
  );
  expect(onApprove).toHaveBeenLastCalledWith({
    revision: 3,
    trustedNativeUI: false,
    serviceReadEnabled: false,
    grants: [
      { capability: 'stacks.network.read', environmentIds: [2], stackIds: [6] },
    ],
  });
});

it('does not approve a stack network scope without an environment', async () => {
  const onApprove = vi.fn().mockResolvedValue(undefined);
  const user = userEvent.setup();
  render(
    <PermissionReview
      extension={networkExtension}
      busy={false}
      onCancel={vi.fn()}
      onApprove={onApprove}
    />
  );
  await user.click(screen.getByLabelText('stacks.network.read — stack 5'));
  await user.click(
    screen.getByRole('button', { name: 'Save permission approval' })
  );
  expect(onApprove).toHaveBeenCalledWith({
    revision: 3,
    trustedNativeUI: false,
    serviceReadEnabled: false,
    grants: [],
  });
});

it('requires independent selection of extension storage read and write grants', async () => {
  const user = userEvent.setup();
  const onApprove = vi.fn().mockResolvedValue(undefined);
  const extension: ExtensionRecord = {
    id: 11,
    revision: 1,
    status: 'pending_approval',
    grants: [],
    trustedNativeUI: false,
    updatedAt: 1,
    manifest: {
      id: 'notes-demo',
      name: 'Notes',
      version: '1',
      apiVersion: 'v1',
      packageDigest: `sha256:${'a'.repeat(64)}`,
      permissions: [
        { capability: 'storage.read', environmentIds: [] },
        { capability: 'storage.write', environmentIds: [] },
      ],
    },
  };
  render(
    <PermissionReview
      extension={extension}
      busy={false}
      onCancel={vi.fn()}
      onApprove={onApprove}
    />
  );
  expect(
    screen.getByLabelText('Write this extension’s saved notes')
  ).not.toBeChecked();
  await user.click(screen.getByLabelText('Read this extension’s saved notes'));
  await user.click(
    screen.getByRole('button', { name: 'Save permission approval' })
  );
  expect(onApprove).toHaveBeenCalledWith({
    revision: 1,
    trustedNativeUI: false,
    serviceReadEnabled: false,
    grants: [{ capability: 'storage.read', environmentIds: [] }],
  });
});

it('requires explicit independent machine storage grants without native browser trust', async () => {
  const onApprove = vi.fn().mockResolvedValue(undefined);
  const extension: ExtensionRecord = {
    id: 12,
    revision: 1,
    status: 'pending_approval',
    grants: [],
    trustedNativeUI: false,
    updatedAt: 1,
    manifest: {
      id: 'service-notes',
      name: 'Service notes',
      version: '1',
      apiVersion: 'v1',
      packageDigest: `sha256:${'a'.repeat(64)}`,
      permissions: [
        { capability: 'storage.service.read', environmentIds: [] },
        { capability: 'storage.service.write', environmentIds: [] },
      ],
    },
  };
  render(
    <PermissionReview
      extension={extension}
      busy={false}
      onCancel={vi.fn()}
      onApprove={onApprove}
    />
  );
  const user = userEvent.setup();
  expect(
    screen.getByLabelText(
      'Allow the service to write its saved notes without a user session'
    )
  ).not.toBeChecked();
  await user.click(
    screen.getByLabelText(
      'Allow the service to read its saved notes without a user session'
    )
  );
  await user.click(
    screen.getByRole('button', { name: 'Save permission approval' })
  );
  expect(onApprove).toHaveBeenCalledWith({
    revision: 1,
    trustedNativeUI: false,
    serviceReadEnabled: false,
    grants: [{ capability: 'storage.service.read', environmentIds: [] }],
  });
});

it('keeps settings secrets separate from public configuration approval', async () => {
  const onApprove = vi.fn().mockResolvedValue(undefined);
  const extension: ExtensionRecord = {
    id: 9,
    revision: 1,
    status: 'pending_approval',
    grants: [],
    trustedNativeUI: false,
    updatedAt: 1,
    manifest: {
      id: 'service-settings',
      name: 'Service settings',
      version: '1',
      apiVersion: 'v1',
      packageDigest: `sha256:${'a'.repeat(64)}`,
      permissions: [
        { capability: 'settings.service.read', environmentIds: [] },
        { capability: 'settings.service.secrets.read', environmentIds: [] },
      ],
    },
  };
  render(
    <PermissionReview
      extension={extension}
      busy={false}
      onCancel={vi.fn()}
      onApprove={onApprove}
    />
  );
  const user = userEvent.setup();
  expect(
    screen.getByLabelText('Allow the service to read its secret settings')
  ).not.toBeChecked();
  await user.click(
    screen.getByLabelText('Allow the service to read its public settings')
  );
  await user.click(
    screen.getByRole('button', { name: 'Save permission approval' })
  );
  expect(onApprove).toHaveBeenCalledWith({
    revision: 1,
    trustedNativeUI: false,
    serviceReadEnabled: false,
    grants: [{ capability: 'settings.service.read', environmentIds: [] }],
  });
});

it('grants Compose deploy only after the root warning is acknowledged, with owned-stack scopes', async () => {
  const onApprove = vi.fn().mockResolvedValue(undefined);
  const user = userEvent.setup();
  render(
    <PermissionReview
      extension={{
        ...extension,
        manifest: {
          ...extension.manifest,
          permissions: [
            {
              capability: 'stacks.compose.deploy',
              environmentIds: [1],
              labelPrefixes: ['example.'],
              publishPorts: true,
            },
            {
              capability: 'stacks.labels.read',
              environmentIds: [1],
              ownedStacks: true,
              labelPrefixes: ['example.'],
            },
          ],
        },
      }}
      busy={false}
      onCancel={vi.fn()}
      onApprove={onApprove}
    />
  );

  expect(
    screen.getByText('Compose deploy is close to root on the host')
  ).toBeVisible();
  await user.click(
    screen.getByLabelText('stacks.compose.deploy — environment 1')
  );
  const save = screen.getByRole('button', { name: 'Save permission approval' });
  expect(save).toBeDisabled();
  await user.click(
    screen.getByLabelText(
      'I understand Compose deploy is close to root on these hosts.'
    )
  );
  await user.click(screen.getByLabelText('stacks.labels.read — environment 1'));
  await user.click(
    screen.getByLabelText('stacks.labels.read — stacks this extension created')
  );
  await user.click(save);

  // Publishing ports was not selected, so it is not granted.
  expect(onApprove).toHaveBeenCalledWith(
    expect.objectContaining({
      grants: [
        {
          capability: 'stacks.compose.deploy',
          environmentIds: [1],
          labelPrefixes: ['example.'],
        },
        {
          capability: 'stacks.labels.read',
          environmentIds: [1],
          ownedStacks: true,
          labelPrefixes: ['example.'],
        },
      ],
    })
  );
});

it('does not block saving when only the publish ports option is checked', async () => {
  const onApprove = vi.fn().mockResolvedValue(undefined);
  const user = userEvent.setup();
  render(
    <PermissionReview
      extension={{
        ...extension,
        manifest: {
          ...extension.manifest,
          permissions: [
            {
              capability: 'stacks.compose.deploy',
              environmentIds: [1],
              publishPorts: true,
            },
          ],
        },
      }}
      busy={false}
      onCancel={vi.fn()}
      onApprove={onApprove}
    />
  );

  await user.click(screen.getByLabelText('Allow publishing ports on the host'));
  const save = screen.getByRole('button', { name: 'Save permission approval' });
  expect(save).toBeEnabled();
  await user.click(save);

  // Without an environment, nothing about Compose is granted.
  expect(onApprove).toHaveBeenCalledWith(
    expect.objectContaining({ grants: [] })
  );
});

const networkOverview: ExtensionRecord = {
  ...extension,
  manifest: {
    ...extension.manifest,
    permissions: [
      { capability: 'ui.native', environmentIds: [] },
      { capability: 'stacks.network.read', environmentIds: [1], stackIds: [1] },
      { capability: 'stacks.traffic.read', environmentIds: [1], stackIds: [1] },
    ],
  },
};
const savedGrants: ExtensionRecord['grants'] = [
  { capability: 'ui.native', environmentIds: [] },
  { capability: 'stacks.network.read', environmentIds: [1], stackIds: [1] },
];

it('shows the saved grants and native trust of the approved revision', async () => {
  const onApprove = vi.fn().mockResolvedValue(undefined);
  const user = userEvent.setup();
  render(
    <PermissionReview
      extension={{
        ...networkOverview,
        status: 'approved',
        grants: savedGrants,
        trustedNativeUI: true,
      }}
      busy={false}
      onCancel={vi.fn()}
      onApprove={onApprove}
    />
  );

  expect(screen.getByLabelText('Run native UI code')).toBeChecked();
  expect(
    screen.getByLabelText(
      'I trust this package to run code inside the Vessel console.'
    )
  ).toBeChecked();
  expect(
    screen.getByLabelText('stacks.network.read — environment 1')
  ).toBeChecked();
  expect(screen.getByLabelText('stacks.network.read — stack 1')).toBeChecked();
  expect(
    screen.getByLabelText('stacks.traffic.read — environment 1')
  ).not.toBeChecked();
  expect(
    screen.getByLabelText('stacks.traffic.read — stack 1')
  ).not.toBeChecked();
  expect(screen.getByText(/The saved approval is selected/)).toBeVisible();

  // Saving without changes keeps the same approval.
  await user.click(
    screen.getByRole('button', { name: 'Save permission approval' })
  );
  expect(onApprove).toHaveBeenCalledWith({
    revision: 3,
    trustedNativeUI: true,
    serviceReadEnabled: false,
    grants: savedGrants,
  });
});

it('reads back saved Compose, owned-stack, storage and unattended read grants', () => {
  render(
    <PermissionReview
      extension={{
        ...extension,
        status: 'approved',
        serviceReadEnabled: true,
        manifest: {
          ...extension.manifest,
          permissions: [
            { capability: 'storage.read', environmentIds: [] },
            { capability: 'environments.read', environmentIds: [1, 2] },
            {
              capability: 'stacks.compose.deploy',
              environmentIds: [1],
              publishPorts: true,
            },
            {
              capability: 'stacks.images.read',
              environmentIds: [1],
              ownedStacks: true,
            },
          ],
        },
        grants: [
          { capability: 'storage.read', environmentIds: [] },
          { capability: 'environments.read', environmentIds: [2] },
          {
            capability: 'stacks.compose.deploy',
            environmentIds: [1],
            publishPorts: true,
          },
          {
            capability: 'stacks.images.read',
            environmentIds: [1],
            ownedStacks: true,
          },
        ],
      }}
      busy={false}
      onCancel={vi.fn()}
      onApprove={vi.fn()}
    />
  );

  expect(
    screen.getByLabelText('Read this extension’s saved notes')
  ).toBeChecked();
  expect(
    screen.getByLabelText('environments.read — environment 1')
  ).not.toBeChecked();
  expect(
    screen.getByLabelText('environments.read — environment 2')
  ).toBeChecked();
  expect(screen.getByLabelText(serviceLabel)).toBeChecked();
  expect(
    screen.getByLabelText('stacks.compose.deploy — environment 1')
  ).toBeChecked();
  expect(
    screen.getByLabelText('Allow publishing ports on the host')
  ).toBeChecked();
  expect(
    screen.getByLabelText(
      'I understand Compose deploy is close to root on these hosts.'
    )
  ).toBeChecked();
  expect(
    screen.getByLabelText('stacks.images.read — stacks this extension created')
  ).toBeChecked();
});

it.each(['pending_approval', 'disabled'] as const)(
  'starts a %s revision with nothing selected',
  (status) => {
    render(
      <PermissionReview
        extension={{
          ...networkOverview,
          status,
          // Defensive: a stale record must not preselect grants.
          grants: savedGrants,
          trustedNativeUI: true,
        }}
        busy={false}
        onCancel={vi.fn()}
        onApprove={vi.fn()}
      />
    );
    for (const checkbox of screen.getAllByRole('checkbox'))
      expect(checkbox).not.toBeChecked();
    expect(screen.getByText(/Nothing is selected automatically/)).toBeVisible();
  }
);

it('does not preselect a grant saved with fewer label prefixes than requested', async () => {
  const onApprove = vi.fn().mockResolvedValue(undefined);
  const user = userEvent.setup();
  render(
    <PermissionReview
      extension={{
        ...extension,
        status: 'approved',
        manifest: {
          ...extension.manifest,
          permissions: [
            {
              capability: 'stacks.labels.read',
              environmentIds: [1],
              stackIds: [1],
              labelPrefixes: ['team.', 'billing.'],
            },
            {
              capability: 'stacks.compose.deploy',
              environmentIds: [1],
              labelPrefixes: ['team.'],
            },
          ],
        },
        grants: [
          {
            capability: 'stacks.labels.read',
            environmentIds: [1],
            stackIds: [1],
            labelPrefixes: ['team.'],
          },
          { capability: 'stacks.compose.deploy', environmentIds: [1] },
        ],
      }}
      busy={false}
      onCancel={vi.fn()}
      onApprove={onApprove}
    />
  );

  for (const checkbox of screen.getAllByRole('checkbox'))
    expect(checkbox).not.toBeChecked();
  expect(
    screen.getByText(
      /not selected: stacks\.labels\.read, stacks\.compose\.deploy\./
    )
  ).toBeVisible();
  await user.click(
    screen.getByRole('button', { name: 'Save permission approval' })
  );
  expect(onApprove).toHaveBeenCalledWith(
    expect.objectContaining({ grants: [] })
  );
});

it('asks for the Compose acknowledgement again when saved Compose access widens', async () => {
  const onApprove = vi.fn().mockResolvedValue(undefined);
  const user = userEvent.setup();
  render(
    <PermissionReview
      extension={{
        ...extension,
        status: 'approved',
        manifest: {
          ...extension.manifest,
          permissions: [
            {
              capability: 'stacks.compose.deploy',
              environmentIds: [1, 2],
              publishPorts: true,
            },
          ],
        },
        grants: [{ capability: 'stacks.compose.deploy', environmentIds: [1] }],
      }}
      busy={false}
      onCancel={vi.fn()}
      onApprove={onApprove}
    />
  );
  const acknowledgement = screen.getByLabelText(
    'I understand Compose deploy is close to root on these hosts.'
  );
  expect(acknowledgement).toBeChecked();
  await user.click(
    screen.getByLabelText('stacks.compose.deploy — environment 2')
  );
  expect(acknowledgement).not.toBeChecked();
  const save = screen.getByRole('button', { name: 'Save permission approval' });
  expect(save).toBeDisabled();
  await user.click(acknowledgement);
  await user.click(screen.getByLabelText('Allow publishing ports on the host'));
  expect(acknowledgement).not.toBeChecked();
  expect(save).toBeDisabled();
  expect(onApprove).not.toHaveBeenCalled();
});

it('lets the administrator choose environments for an any-environment request', async () => {
  environmentList.environments = [
    { Id: 2, Name: 'builders' },
    { Id: 5, Name: 'edge-site' },
  ];
  const onApprove = vi.fn().mockResolvedValue(undefined);
  const user = userEvent.setup();
  render(
    <PermissionReview
      extension={{
        ...extension,
        manifest: {
          ...extension.manifest,
          permissions: [
            { capability: 'ui.native', environmentIds: [] },
            {
              capability: 'stacks.compose.deploy',
              environmentIds: [],
              anyEnvironment: true,
              labelPrefixes: ['nexcore.'],
            },
          ],
        },
      }}
      busy={false}
      onCancel={vi.fn()}
      onApprove={onApprove}
    />
  );

  await user.click(
    screen.getByLabelText('stacks.compose.deploy — environment edge-site (5)')
  );
  await user.click(
    screen.getByLabelText(
      'I understand Compose deploy is close to root on these hosts.'
    )
  );
  await user.click(
    screen.getByRole('button', { name: 'Save permission approval' })
  );

  expect(onApprove).toHaveBeenCalledWith(
    expect.objectContaining({
      grants: [
        {
          capability: 'stacks.compose.deploy',
          environmentIds: [5],
          labelPrefixes: ['nexcore.'],
        },
      ],
    })
  );
  environmentList.environments = [];
});
