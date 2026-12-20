import { RefreshCw } from 'lucide-react';

import { KubernetesSecretSync } from '@/domains/registries/models/registry';
import { pluralize } from '@/shared/strings';
import { Alert } from '@/ui/components/feedback/Alert';
import { LoadingButton } from '@/ui/components/buttons/LoadingButton';

interface Props {
  pending: KubernetesSecretSync[];
  onRetry(): void;
  isRetrying: boolean;
}

/**
 * Lists the Kubernetes environments that still have a registry's old pull
 * secret after its credentials were saved.
 */
export function KubernetesSecretSyncAlert({
  pending,
  onRetry,
  isRetrying,
}: Props) {
  if (pending.length === 0) {
    return null;
  }

  return (
    <Alert color="warn" title="Kubernetes pull secrets not updated yet">
      <p className="mb-2">
        The new credentials are saved and used by every other environment.{' '}
        {pending.length === 1
          ? 'This Kubernetes environment still has'
          : 'These Kubernetes environments still have'}{' '}
        the old pull {pluralize(pending.length, 'secret')}:
      </p>
      <ul className="mb-3" data-cy="registry-kubernetes-secret-sync-list">
        {pending.map((item) => (
          <li key={item.EndpointId}>
            <strong>
              {item.EndpointName || `Environment ${item.EndpointId}`}
            </strong>{' '}
            ({pluralize(item.Namespaces.length, 'namespace')}{' '}
            {item.Namespaces.join(', ')}).{' '}
            {item.RetriesAutomatically
              ? 'Retried automatically when it reconnects.'
              : 'Edge environment: use Retry now once it is online.'}
            {item.Error && (
              <div className="small text-muted break-all whitespace-pre-line">
                {item.Error}
              </div>
            )}
          </li>
        ))}
      </ul>
      <LoadingButton
        type="button"
        color="default"
        size="small"
        icon={RefreshCw}
        isLoading={isRetrying}
        loadingText="Retrying..."
        onClick={onRetry}
        data-cy="registry-kubernetes-secret-sync-retry"
      >
        Retry now
      </LoadingButton>
    </Alert>
  );
}
