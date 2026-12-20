import { useQuery } from '@tanstack/react-query';
import { stackImageUpdateHistory } from '@api/sdk.gen';

import { withError } from '@/core/query';
import type { PortainerImageUpdateHistoryEntry } from '@/core/generated-api/portainer/types.gen';
import { queryKeys } from '@/domains/stacks/queries/common/query-keys';
import type { StackId } from '@/domains/stacks/models/types';

export type ImageUpdateHistoryEntry = PortainerImageUpdateHistoryEntry;

export function useStackImageUpdateHistory(
  stackId: StackId | undefined,
  { enabled = true }: { enabled?: boolean } = {}
) {
  return useQuery({
    queryKey: queryKeys.imageUpdateHistory(stackId),
    queryFn: () => getStackImageUpdateHistory(stackId),
    enabled: enabled && !!stackId,
    ...withError('Unable to retrieve the image update history'),
  });
}

async function getStackImageUpdateHistory(stackId?: StackId) {
  if (!stackId) {
    throw new Error('Stack ID is required');
  }

  const { data } = await stackImageUpdateHistory({ path: { id: stackId } });
  return data;
}
