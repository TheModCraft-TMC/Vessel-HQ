import { useMutation, useQueryClient } from '@tanstack/react-query';
import { type SourcesSourceDiscoveryUpdatePayload } from '@api/types.gen';
import {
  gitOpsSourcesCheckDiscovery,
  gitOpsSourcesUpdateDiscovery,
} from '@api/sdk.gen';

import { withError } from '@/core/query';

import { Source } from '../types';

import { sourceQueryKeys } from './query-keys';

export type UpdateSourceDiscoveryPayload = SourcesSourceDiscoveryUpdatePayload;

export function useUpdateSourceDiscoveryMutation(id: Source['id']) {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async (payload: UpdateSourceDiscoveryPayload) => {
      await gitOpsSourcesUpdateDiscovery({ path: { id }, body: payload });
    },
    onSuccess: () =>
      queryClient.invalidateQueries({
        queryKey: sourceQueryKeys.detail(id),
      }),
    ...withError('Unable to update repository discovery'),
  });
}

export function useCheckSourceDiscoveryMutation(id: Source['id']) {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async () => {
      await gitOpsSourcesCheckDiscovery({ path: { id } });
    },
    onSuccess: () =>
      queryClient.invalidateQueries({
        queryKey: sourceQueryKeys.detail(id),
      }),
    ...withError('Unable to start a discovery check'),
  });
}
