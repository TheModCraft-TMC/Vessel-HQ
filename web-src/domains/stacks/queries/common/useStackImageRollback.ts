import { useMutation, useQueryClient } from '@tanstack/react-query';
import { stackImagePinsClear, stackImageRollback } from '@api/sdk.gen';

import { withError, withInvalidate } from '@/core/query';
import type { StacksStackImageRollbackPayload } from '@/core/generated-api/portainer/types.gen';
import { queryKeys } from '@/domains/stacks/queries/common/query-keys';
import type { StackId } from '@/domains/stacks/models/types';

/**
 * Rolls services back to the digest they ran before their last update and pins
 * them to it. Without services, every service with a previous digest is rolled
 * back. With expected digests, it is refused when they changed.
 */
export function useStackImageRollbackMutation(stackId: StackId) {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async (body: StacksStackImageRollbackPayload) => {
      const { data } = await stackImageRollback({
        path: { id: stackId },
        body,
      });
      return data;
    },
    ...withInvalidate(queryClient, [queryKeys.stack(stackId)]),
    ...withError('Unable to roll back'),
  });
}

/** Clears the digest pin of one service, or of every service without one. */
export function useStackImagePinClearMutation(stackId: StackId) {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async (service?: string) => {
      const { data } = await stackImagePinsClear({
        path: { id: stackId },
        query: service ? { service } : undefined,
      });
      return data;
    },
    ...withInvalidate(queryClient, [queryKeys.stack(stackId)]),
    ...withError('Unable to unpin the service'),
  });
}
