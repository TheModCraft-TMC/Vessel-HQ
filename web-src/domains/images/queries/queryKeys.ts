import { EnvironmentId } from '@/domains/environments';
import { queryKeys as dockerQueryKeys } from '@/core/docker/queries/utils';

export const queryKeys = {
  base: (environmentId: EnvironmentId) =>
    [...dockerQueryKeys.root(environmentId), 'images'] as const,
  list: (environmentId: EnvironmentId, options: { withUsage?: boolean } = {}) =>
    [...queryKeys.base(environmentId), options] as const,
  usage: (environmentId: EnvironmentId) =>
    [...queryKeys.base(environmentId), 'usage'] as const,
};
