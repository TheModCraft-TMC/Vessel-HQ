import { useQuery } from '@tanstack/react-query';
import { type GitOpsRunsListData, type RunsRun } from '@api/types.gen';
import { gitOpsRunsList } from '@api/sdk.gen';

import { withError } from '@/core/query';

export type GitOpsRun = RunsRun;
export type GitOpsRunsQuery = NonNullable<GitOpsRunsListData['query']>;

export const gitOpsRunQueryKeys = {
  base: () => ['gitops', 'runs'] as const,
  list: (query: GitOpsRunsQuery) =>
    [...gitOpsRunQueryKeys.base(), 'list', query] as const,
};

export function useGitOpsRuns(query: GitOpsRunsQuery) {
  return useQuery({
    queryKey: gitOpsRunQueryKeys.list(query),
    queryFn: async () => {
      const { data, headers } = await gitOpsRunsList({ query });

      return {
        runs: data ?? [],
        totalCount: Number(headers['x-total-count'] ?? 0),
      };
    },
    keepPreviousData: true,
    ...withError('Unable to retrieve GitOps jobs'),
  });
}
