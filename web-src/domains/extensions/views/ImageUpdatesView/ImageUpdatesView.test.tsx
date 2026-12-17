import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { vi } from 'vitest';

import { withTestQueryProvider } from '@/core/query/test-support/withTestQuery';

import { StackImageSchedules } from './ImageUpdatesView';

const invoke = vi.hoisted(() => vi.fn());

vi.mock('@/core/session/useUser', () => ({ useIsPureAdmin: () => true }));
vi.mock('@/domains/stacks', () => ({
  StackType: { Kubernetes: 3 },
  StackStatus: { Deploying: 4 },
  useStacks: () => ({
    data: [
      { Id: 2, Name: 'Storefront', EndpointId: 1 },
      { Id: 3, Name: 'Unapproved stack', EndpointId: 1 },
      { Id: 4, Name: 'Read only', EndpointId: 1 },
    ],
  }),
}));
vi.mock('../../queries/useExtensions', () => ({
  useExtensions: () => ({
    data: [
      {
        id: 8,
        revision: 2,
        status: 'approved',
        trustedNativeUI: true,
        manifest: { packageDigest: 'digest' },
        grants: [
          'ui.native',
          'stacks.images.read',
          'stacks.images.configure',
          'stacks.images.auto-update',
        ]
          .map((capability) => ({
            capability,
            environmentIds: [1],
            stackIds: [2],
          }))
          .concat({
            capability: 'stacks.images.read',
            environmentIds: [1],
            stackIds: [4],
          }),
      },
    ],
  }),
}));
vi.mock('../../services/slots.service', () => ({
  invokeStackExtension: invoke,
}));

test('saves a monitor-only schedule for the approved stack and binding', async () => {
  const snapshot = {
    environmentId: 1,
    stackId: 2,
    name: 'Storefront',
    images: [],
    version: 'stack-revision',
  };
  const automation = {
    version: 0,
    enabled: true,
    mode: 'monitor-only',
    intervalMinutes: 15,
  };
  invoke
    .mockResolvedValueOnce(snapshot)
    .mockResolvedValueOnce({ ...automation, version: 1 })
    .mockResolvedValueOnce({
      ...snapshot,
      automation: { ...automation, version: 1 },
    });
  const user = userEvent.setup();
  const View = withTestQueryProvider(StackImageSchedules);
  render(<View environmentId={1} />);

  expect(screen.queryByRole('option', { name: 'Unapproved stack' })).toBeNull();
  await user.selectOptions(screen.getByLabelText('Stack'), '2');
  const enabled = await screen.findByRole('checkbox', {
    name: 'Enable scheduled checks',
  });
  expect(
    screen.getByRole('option', { name: 'Automatically redeploy' })
  ).toBeDisabled();
  await user.click(enabled);
  const interval = screen.getByRole('spinbutton', {
    name: 'Interval (minutes)',
  });
  await user.clear(interval);
  await user.type(interval, '15');
  await user.click(screen.getByRole('button', { name: 'Save schedule' }));

  await waitFor(() => {
    expect(invoke).toHaveBeenCalledWith(
      8,
      'stacks.images.configure',
      { environmentId: 1, stackId: 2, automation },
      { revision: 2, packageDigest: 'digest' }
    );
    expect(invoke).toHaveBeenCalledTimes(3);
  });
});

test('sends a new webhook target once and never shows the stored one', async () => {
  invoke.mockReset();
  const snapshot = {
    environmentId: 1,
    stackId: 2,
    name: 'Storefront',
    images: [],
    version: 'stack-revision',
    automation: {
      version: 1,
      enabled: true,
      mode: 'monitor-only',
      intervalMinutes: 15,
      environmentId: 1,
      stackId: 2,
      lastCheck: 0,
      lastOutcome: '',
      notifyConfigured: false,
    },
  };
  invoke
    .mockResolvedValueOnce(snapshot)
    .mockResolvedValueOnce({})
    .mockResolvedValueOnce({
      ...snapshot,
      automation: {
        ...snapshot.automation,
        version: 2,
        notifyConfigured: true,
      },
    });
  const user = userEvent.setup();
  const View = withTestQueryProvider(StackImageSchedules);
  render(<View environmentId={1} />);

  await user.selectOptions(screen.getByLabelText('Stack'), '2');
  await user.type(
    await screen.findByLabelText('Notification webhook'),
    ' https://hooks.example.com/T0KEN '
  );
  await user.click(screen.getByRole('button', { name: 'Save schedule' }));

  await waitFor(() => {
    expect(invoke).toHaveBeenCalledWith(
      8,
      'stacks.images.configure',
      {
        environmentId: 1,
        stackId: 2,
        automation: {
          version: 1,
          enabled: true,
          mode: 'monitor-only',
          intervalMinutes: 15,
          notifyWebhookUrl: 'https://hooks.example.com/T0KEN',
        },
      },
      { revision: 2, packageDigest: 'digest' }
    );
    expect(invoke).toHaveBeenCalledTimes(3);
  });
  expect(await screen.findByLabelText('Notification webhook')).toHaveValue('');
  expect(screen.getByLabelText('Notification webhook')).toHaveAttribute(
    'placeholder',
    'Configured. Enter a new URL to replace it'
  );
  expect(screen.queryByDisplayValue(/T0KEN/)).toBeNull();
});

test('removes a stored webhook target', async () => {
  invoke.mockReset();
  const automation = {
    version: 3,
    enabled: true,
    mode: 'monitor-only',
    intervalMinutes: 30,
    environmentId: 1,
    stackId: 2,
    lastCheck: 0,
    lastOutcome: '',
    notifyConfigured: true,
  };
  const snapshot = {
    environmentId: 1,
    stackId: 2,
    name: 'Storefront',
    images: [],
    version: 'stack-revision',
    automation,
  };
  invoke
    .mockResolvedValueOnce(snapshot)
    .mockResolvedValueOnce({})
    .mockResolvedValueOnce(snapshot);
  const user = userEvent.setup();
  const View = withTestQueryProvider(StackImageSchedules);
  render(<View environmentId={1} />);

  await user.selectOptions(screen.getByLabelText('Stack'), '2');
  await user.click(
    await screen.findByRole('checkbox', { name: 'Remove webhook' })
  );
  expect(screen.getByLabelText('Notification webhook')).toBeDisabled();
  await user.click(screen.getByRole('button', { name: 'Save schedule' }));

  await waitFor(() =>
    expect(invoke).toHaveBeenCalledWith(
      8,
      'stacks.images.configure',
      {
        environmentId: 1,
        stackId: 2,
        automation: {
          version: 3,
          enabled: true,
          mode: 'monitor-only',
          intervalMinutes: 30,
          notifyWebhookUrl: '',
        },
      },
      { revision: 2, packageDigest: 'digest' }
    )
  );
});

test('asks for the webhook URL again after a restore', async () => {
  invoke.mockReset();
  const automation = {
    version: 4,
    enabled: true,
    mode: 'monitor-only',
    intervalMinutes: 30,
    environmentId: 1,
    stackId: 2,
    lastCheck: 0,
    lastOutcome: '',
    notifyConfigured: false,
    notifyNeedsConfiguration: true,
  };
  const snapshot = {
    environmentId: 1,
    stackId: 2,
    name: 'Storefront',
    images: [],
    version: 'stack-revision',
    automation,
  };
  invoke
    .mockResolvedValueOnce(snapshot)
    .mockResolvedValueOnce({})
    .mockResolvedValueOnce({
      ...snapshot,
      automation: {
        ...automation,
        version: 5,
        notifyConfigured: true,
        notifyNeedsConfiguration: false,
      },
    });
  const user = userEvent.setup();
  const View = withTestQueryProvider(StackImageSchedules);
  render(<View environmentId={1} />);

  await user.selectOptions(screen.getByLabelText('Stack'), '2');
  const warning = await screen.findByRole('alert');
  expect(warning).toHaveTextContent('Alerts need configuration');
  expect(warning).toHaveTextContent('not kept in backups');
  const webhook = screen.getByLabelText('Notification webhook');
  expect(webhook).toHaveAttribute('placeholder', 'Enter the webhook URL again');
  expect(
    screen.getByRole('checkbox', { name: 'Remove webhook' })
  ).toBeInTheDocument();

  await user.type(webhook, 'https://hooks.example.com/T0KEN');
  await user.click(screen.getByRole('button', { name: 'Save schedule' }));

  await waitFor(() =>
    expect(invoke).toHaveBeenCalledWith(
      8,
      'stacks.images.configure',
      {
        environmentId: 1,
        stackId: 2,
        automation: {
          version: 4,
          enabled: true,
          mode: 'monitor-only',
          intervalMinutes: 30,
          notifyWebhookUrl: 'https://hooks.example.com/T0KEN',
        },
      },
      { revision: 2, packageDigest: 'digest' }
    )
  );
  await waitFor(() =>
    expect(screen.getByLabelText('Notification webhook')).toHaveAttribute(
      'placeholder',
      'Configured. Enter a new URL to replace it'
    )
  );
  expect(screen.queryByText('Alerts need configuration')).toBeNull();
});

test('shows that alerts need configuration without the configure grant', async () => {
  invoke.mockReset();
  invoke.mockResolvedValueOnce({
    environmentId: 1,
    stackId: 4,
    name: 'Read only',
    images: [],
    version: 'stack-revision',
    automation: {
      version: 2,
      enabled: true,
      mode: 'monitor-only',
      intervalMinutes: 30,
      environmentId: 1,
      stackId: 4,
      lastCheck: 0,
      lastOutcome: '',
      notifyConfigured: false,
      notifyNeedsConfiguration: true,
    },
  });
  const user = userEvent.setup();
  const View = withTestQueryProvider(StackImageSchedules);
  render(<View environmentId={1} />);

  await user.selectOptions(screen.getByLabelText('Stack'), '4');
  expect(await screen.findByRole('alert')).toHaveTextContent(
    'Alerts need configuration'
  );
  expect(screen.queryByLabelText('Notification webhook')).toBeNull();
});

test('explains a rejected webhook URL', async () => {
  // React Query reports failed mutations on the console.
  const consoleError = vi.spyOn(console, 'error').mockImplementation(() => {});
  invoke.mockReset();
  const snapshot = {
    environmentId: 1,
    stackId: 2,
    name: 'Storefront',
    images: [],
    version: 'stack-revision',
  };
  invoke
    .mockResolvedValueOnce(snapshot)
    .mockRejectedValueOnce(
      Object.assign(new Error('Extension operation failed.'), { status: 400 })
    )
    .mockRejectedValueOnce(
      Object.assign(new Error('Extension operation failed.'), { status: 400 })
    );
  const user = userEvent.setup();
  const View = withTestQueryProvider(StackImageSchedules);
  render(<View environmentId={1} />);

  await user.selectOptions(screen.getByLabelText('Stack'), '2');
  const webhook = await screen.findByLabelText('Notification webhook');
  await user.type(webhook, 'http://192.168.1.20/hook');
  await user.click(screen.getByRole('button', { name: 'Save schedule' }));
  expect(await screen.findByRole('alert')).toHaveTextContent(
    'The webhook URL was not accepted.'
  );
  expect(screen.getByRole('alert')).not.toHaveTextContent('192.168');

  await user.clear(webhook);
  await user.click(screen.getByRole('button', { name: 'Save schedule' }));
  await waitFor(() =>
    expect(screen.getByRole('alert')).toHaveTextContent(
      'Schedule could not be saved.'
    )
  );
  expect(consoleError).toHaveBeenCalled();
  consoleError.mockRestore();
});
