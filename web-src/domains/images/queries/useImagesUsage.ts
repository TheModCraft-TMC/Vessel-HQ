import { useQuery } from '@tanstack/react-query';
import { dockerImagesUsage } from '@api/sdk.gen';
import type { ImagesImageUsageResponse } from '@api/types.gen';

import { EnvironmentId } from '@/domains/environments';

import { queryKeys } from './queryKeys';

export type ImageUsage = ImagesImageUsageResponse;

/**
 * Workloads using each image, filtered by the user's access.
 *
 * Query /api/docker/{envId}/images/usage
 */
export function useImagesUsage(environmentId: EnvironmentId) {
  return useQuery(queryKeys.usage(environmentId), async ({ signal }) => {
    const { data } = await dockerImagesUsage({
      path: { environmentId },
      signal,
      throwOnError: true,
    });
    return new Map(data.map((usage) => [usage.imageId, usage]));
  });
}
