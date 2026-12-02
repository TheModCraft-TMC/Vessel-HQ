import { useMutation, useQueryClient } from '@tanstack/react-query';

import { EnvironmentId } from '@/domains/environments';
import axios, { parseAxiosError } from '@/shared/http';
import { withError } from '@/core/query';
import { StackId } from '@/domains/stacks/models/types';

import { queryKeys } from './query-keys';

interface DeleteStackParams {
  stackId: StackId;
  stackName: string;
  environmentId: EnvironmentId;
  namespace: string;
}

export function useDeleteStackByNameMutation() {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: deleteStackByName,
    onSuccess: (_, variables) => {
      // cancelQueries, not invalidateQueries: invalidating would refetch the
      // deleted stack while its detail view is still mounted, and error out
      queryClient.cancelQueries(queryKeys.stack(variables.stackId));
      return queryClient.invalidateQueries(queryKeys.lists());
    },
    ...withError('Unable to delete stack'),
  });
}

async function deleteStackByName({
  environmentId,
  namespace,
  stackName,
}: DeleteStackParams) {
  try {
    await axios.delete(`/stacks/name/${stackName}`, {
      params: {
        external: false,
        name: stackName,
        endpointId: environmentId,
        namespace,
      },
    });
  } catch (error) {
    throw parseAxiosError(error, 'Unable to delete stack');
  }
}
