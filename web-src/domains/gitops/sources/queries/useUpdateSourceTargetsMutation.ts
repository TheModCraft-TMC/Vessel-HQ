import { useMutation, useQueryClient } from '@tanstack/react-query';
import { type SourcesSourceTargetsUpdatePayload } from '@api/types.gen';
import { gitOpsSourcesUpdateTargets } from '@api/sdk.gen';

import { withError } from '@/core/query';

import { Source } from '../types';

import { sourceQueryKeys } from './query-keys';

export type UpdateSourceTargetsPayload = SourcesSourceTargetsUpdatePayload;

export function useUpdateSourceTargetsMutation(id: Source['id']) {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async (payload: UpdateSourceTargetsPayload) => {
      await gitOpsSourcesUpdateTargets({ path: { id }, body: payload });
    },
    onSuccess: () =>
      queryClient.invalidateQueries({
        queryKey: sourceQueryKeys.detail(id),
      }),
    ...withError('Unable to update deployment targets'),
  });
}
