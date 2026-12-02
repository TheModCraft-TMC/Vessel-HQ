import { useQuery } from '@tanstack/react-query';

import { EnvironmentId } from '@/domains/environments';
import { buildAgentUrl } from '@/core/docker/agent/queries/build-url';
import axios, { isAxiosError, parseAxiosError } from '@/shared/http';

export function useApiVersion(
  environmentId: EnvironmentId,
  { enabled = true }: { enabled?: boolean } = {}
) {
  return useQuery(
    ['environment', environmentId, 'agent', 'api-version'],
    () => getApiVersion(environmentId),
    { enabled }
  );
}

async function getApiVersion(environmentId: EnvironmentId) {
  try {
    const { headers } = await axios.get(
      buildAgentUrl(environmentId, 1, 'ping')
    );
    return Number.parseInt(headers['portainer-agent-api-version'], 10) || 1;
  } catch (error) {
    // 404 - agent is up - set version to 1
    if (isAxiosError(error) && error.response?.status === 404) {
      return 1;
    }

    throw parseAxiosError(error as Error, 'Unable to ping agent');
  }
}
