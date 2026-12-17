import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { expect, it, vi } from 'vitest';

import type { ComposePlan } from '../sdk';

import { ComposeReviewDialog } from './ComposeReviewDialog';

const plan: ComposePlan = {
  mode: 'update',
  environmentId: 1,
  stackId: 9,
  stackName: 'shop',
  version: 'v1',
  fileDigest: `sha256:${'c'.repeat(64)}`,
  summary: {
    services: [
      {
        name: 'web',
        image: 'registry.example/shop@sha256:' + 'd'.repeat(64),
        ports: [],
        volumes: ['data:/data'],
        labels: ['example.release.version'],
      },
    ],
    volumes: ['shop_data'],
    networks: [],
    variables: ['API_TOKEN', 'DB_PASSWORD'],
    required: ['API_TOKEN', 'DB_PASSWORD'],
  },
  variables: [],
  missing: [],
};
const secrets = [
  { name: 'API_TOKEN', stored: false, required: true },
  { name: 'DB_PASSWORD', stored: true, required: false },
];

it('shows the host summary and needs every new secret before confirming', async () => {
  const onSubmit = vi.fn();
  const user = userEvent.setup();
  render(
    <ComposeReviewDialog
      extensionName="Release deployer"
      plan={plan}
      secrets={secrets}
      onSubmit={onSubmit}
    />
  );

  expect(
    screen.getByText('Release deployer wants to update stack shop')
  ).toBeVisible();
  expect(screen.getByText('data:/data')).toBeVisible();
  const confirm = screen.getByRole('button', { name: /deploy/i });
  expect(confirm).toBeDisabled();
  await user.type(screen.getByLabelText('API_TOKEN'), 'secret-1');
  expect(confirm).toBeEnabled();
  await user.click(confirm);

  // The stored secret left empty is omitted, so the host keeps it.
  expect(onSubmit).toHaveBeenCalledWith({ API_TOKEN: 'secret-1' });
});

it('lets a variable with a default stay empty', async () => {
  const onSubmit = vi.fn();
  const user = userEvent.setup();
  render(
    <ComposeReviewDialog
      extensionName="Release deployer"
      plan={plan}
      secrets={[{ name: 'LOG_LEVEL', stored: false, required: false }]}
      onSubmit={onSubmit}
    />
  );
  expect(screen.getByLabelText('LOG_LEVEL')).toHaveAttribute(
    'placeholder',
    "Optional: leave empty to use the file's default"
  );
  await user.click(screen.getByRole('button', { name: /deploy/i }));
  expect(onSubmit).toHaveBeenCalledWith({});
});

it('cancels without values', async () => {
  const onSubmit = vi.fn();
  const user = userEvent.setup();
  render(
    <ComposeReviewDialog
      extensionName="Release deployer"
      plan={plan}
      secrets={[]}
      onSubmit={onSubmit}
    />
  );
  await user.click(screen.getByRole('button', { name: 'Cancel' }));
  expect(onSubmit).toHaveBeenCalledWith();
});

it('renders a summary whose lists are missing', () => {
  render(
    <ComposeReviewDialog
      extensionName="Release deployer"
      plan={{
        ...plan,
        summary: {
          ...plan.summary,
          volumes: null as unknown as string[],
          services: [
            {
              ...plan.summary.services[0],
              volumes: null as unknown as string[],
            },
          ],
        },
      }}
      secrets={[]}
      onSubmit={vi.fn()}
    />
  );
  expect(screen.getByText(/Docker volumes: none/)).toBeVisible();
});
