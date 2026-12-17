'use client';

import { useState } from 'react';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { useRouter } from 'next/navigation';
import { PageContent } from '@console/layout/PageContent';

import { withError } from '@/core/query';
import {
  RegistryForm,
  RegistryFormValues,
  valuesFromRegistry,
} from '@/domains/registries/components/RegistryForm';
import { KubernetesSecretSyncAlert } from '@/domains/registries/components/KubernetesSecretSyncAlert';
import { KubernetesSecretSync } from '@/domains/registries/models/registry';
import { queryKeys } from '@/domains/registries/queries/query-keys';
import { useRegistries } from '@/domains/registries/queries/useRegistries';
import { useRegistry } from '@/domains/registries/queries/useRegistry';
import {
  retryKubernetesSecretSync,
  updateRegistry,
} from '@/domains/registries/services/registry.service';
import { pluralize } from '@/shared/strings';
import {
  notifySuccess,
  notifyWarning,
} from '@/ui/components/toast/notifications';
import { PageHeader } from '@/ui/layouts/view-layout';
import { Widget, WidgetBody } from '@/ui/components/Widget';

import { toRegistryPayload } from './registryPayload';

export function RegistryDetailsHeader({ registryId }: { registryId: number }) {
  const registryQuery = useRegistry(registryId);

  return (
    <PageHeader
      title="Registry details"
      breadcrumbs={[
        { label: 'Registries', link: '/registries' },
        registryQuery.data?.Name || 'Registry',
      ]}
      reload
    />
  );
}

export function RegistryDetailsContent({ registryId }: { registryId: number }) {
  const registryQuery = useRegistry(registryId);
  const registriesQuery = useRegistries({ hideDefault: true });

  if (!registryQuery.data) return null;

  return (
    <EditRegistry
      key={registryQuery.data.Id}
      registryId={registryId}
      initialValues={valuesFromRegistry(registryQuery.data)}
      existingNames={(registriesQuery.data || [])
        .filter((registry) => registry.Id !== registryId)
        .map((registry) => registry.Name)}
      pendingSecretSync={registryQuery.data.PendingKubernetesSecretSync || []}
    />
  );
}

function EditRegistry({
  registryId,
  initialValues,
  existingNames,
  pendingSecretSync,
}: {
  registryId: number;
  initialValues: RegistryFormValues;
  existingNames: string[];
  pendingSecretSync: KubernetesSecretSync[];
}) {
  const router = useRouter();
  const queryClient = useQueryClient();
  const [values, setValues] = useState(initialValues);
  // The latest save or retry result carries the failure reasons, which the
  // registry details do not keep. The list itself always comes from the
  // registry details, so a background retry that succeeds clears it.
  const [lastSyncResult, setLastSyncResult] = useState<
    KubernetesSecretSync[] | undefined
  >();

  const updateRegistryMutation = useMutation(
    () => updateRegistry(registryId, toRegistryPayload(values)),
    {
      ...withError('Unable to update registry'),
      onSuccess: async (registry) => {
        await queryClient.invalidateQueries(queryKeys.base());

        const pending = registry.PendingKubernetesSecretSync || [];
        if (pending.length === 0) {
          notifySuccess('Success', 'Registry successfully updated');
          router.push('/registries');
          return;
        }

        // Stay here so the administrator sees what still needs updating
        setLastSyncResult(pending);
        setValues((current) => ({ ...current, Password: '' }));
        notifyWarning(
          'Registry saved',
          `${pending.length} Kubernetes ${pluralize(pending.length, 'environment')} still ${pluralize(pending.length, 'has', 'have')} the old pull secret`
        );
      },
    }
  );

  const retryMutation = useMutation(
    () => retryKubernetesSecretSync(registryId),
    {
      ...withError('Unable to update the Kubernetes pull secrets'),
      onSuccess: async (pending) => {
        setLastSyncResult(pending);
        await queryClient.invalidateQueries(queryKeys.item(registryId));

        if (pending.length === 0) {
          notifySuccess('Success', 'Kubernetes pull secrets updated');
        } else {
          notifyWarning(
            'Not updated yet',
            `${pending.length} Kubernetes ${pluralize(pending.length, 'environment')} still ${pluralize(pending.length, 'needs', 'need')} the new pull secret`
          );
        }
      },
    }
  );

  return (
    <PageContent>
      <KubernetesSecretSyncAlert
        pending={withLastErrors(pendingSecretSync, lastSyncResult)}
        onRetry={() => retryMutation.mutate()}
        isRetrying={retryMutation.isLoading}
      />
      <Widget>
        <WidgetBody>
          <RegistryForm
            values={values}
            onChange={setValues}
            onSubmit={() => updateRegistryMutation.mutate()}
            onCancel={() => router.push('/registries')}
            isLoading={updateRegistryMutation.isLoading}
            existingNames={existingNames}
            isEdit
          />
        </WidgetBody>
      </Widget>
    </PageContent>
  );
}

function withLastErrors(
  pending: KubernetesSecretSync[],
  lastResult: KubernetesSecretSync[] = []
) {
  return pending.map((item) => ({
    ...item,
    Error: lastResult.find((last) => last.EndpointId === item.EndpointId)
      ?.Error,
  }));
}
