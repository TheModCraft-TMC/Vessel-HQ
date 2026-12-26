import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { stackSecretSyncNow, stackSecretSyncStatus } from '@api/sdk.gen';

import { withError } from '@/core/query';
import type {
  PortainerStackSecretSync,
  PortainerStackSecretSyncPath,
} from '@/core/generated-api/portainer/types.gen';
import { queryKeys } from '@/domains/stacks/queries/common/query-keys';
import type { StackId } from '@/domains/stacks/models/types';

export type StackSecretSync = PortainerStackSecretSync;
export type StackSecretSyncPath = PortainerStackSecretSyncPath;

/** Refetch while the page is open, so a check the server runs shows up */
const REFRESH_INTERVAL_MS = 60_000;

/** The Vault sync status of a stack's secret mappings. It holds no secret values. */
export function useStackSecretSync(
  stackId: StackId | undefined,
  { enabled = true }: { enabled?: boolean } = {}
) {
  return useQuery({
    queryKey: queryKeys.secretSync(stackId),
    queryFn: async () => {
      if (!stackId) {
        throw new Error('Stack ID is required');
      }

      const { data } = await stackSecretSyncStatus({ path: { id: stackId } });
      return data;
    },
    enabled: enabled && !!stackId,
    refetchInterval: REFRESH_INTERVAL_MS,
    ...withError('Unable to retrieve the Vault sync status'),
  });
}

/** Checks the stack's secret mappings against Vault now. Nothing is redeployed. */
export function useStackSecretSyncNowMutation(stackId: StackId) {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async () => {
      const { data } = await stackSecretSyncNow({ path: { id: stackId } });
      return data;
    },
    onSuccess: (data) => {
      queryClient.setQueryData(queryKeys.secretSync(stackId), data);
    },
    ...withError('Unable to check the Vault secrets'),
  });
}
