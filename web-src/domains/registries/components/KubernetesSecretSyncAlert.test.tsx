import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';

import { KubernetesSecretSyncAlert } from './KubernetesSecretSyncAlert';

it('renders nothing when every environment is up to date', () => {
  const { container } = render(
    <KubernetesSecretSyncAlert
      pending={[]}
      onRetry={vi.fn()}
      isRetrying={false}
    />
  );

  expect(container).toBeEmptyDOMElement();
});

it('lists the environments that still need the pull secret and retries on request', async () => {
  const onRetry = vi.fn();

  render(
    <KubernetesSecretSyncAlert
      pending={[
        {
          EndpointId: 3,
          EndpointName: 'cluster-offline',
          Namespaces: ['apps', 'jobs'],
          RetriesAutomatically: true,
          Error: 'connect: no route to host',
        },
        {
          EndpointId: 4,
          EndpointName: 'edge-cluster',
          Namespaces: ['apps'],
          RetriesAutomatically: false,
        },
      ]}
      onRetry={onRetry}
      isRetrying={false}
    />
  );

  expect(
    screen.getByText('Kubernetes pull secrets not updated yet')
  ).toBeVisible();
  expect(screen.getByText('cluster-offline')).toBeVisible();
  expect(screen.getByText(/namespaces apps, jobs/)).toBeVisible();
  expect(
    screen.getByText(/Retried automatically when it reconnects/)
  ).toBeVisible();
  expect(screen.getByText('connect: no route to host')).toBeVisible();
  expect(screen.getByText(/Edge environment: use Retry now/)).toBeVisible();

  await userEvent.click(screen.getByRole('button', { name: /Retry now/ }));
  expect(onRetry).toHaveBeenCalledTimes(1);
});
