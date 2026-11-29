import { useQuery } from '@tanstack/react-query';
import { Loader2 } from 'lucide-react';

import { statusIcon } from '@/core/docker/components/ImageStatus/helpers';
import { Icon } from '@/ui/components/icons/Icon';

import { getStackImagesStatus } from './getStackImagesStatus';

export interface Props {
  stackId: number;
  environmentId: number;
}

export function StackImageStatus({ stackId, environmentId }: Props) {
  const { data, isFetching, isError, refetch } = useQuery(
    ['stacks', environmentId, stackId, 'images', 'status'],
    () => getStackImagesStatus(stackId),
    { enabled: false, retry: false }
  );
  const status = isError || !data ? { Status: 'unknown', Message: '' } : data;
  const descriptions: Record<string, string> = {
    updated: 'Images up to date',
    outdated: 'Image update available',
    unknown: 'Image status unknown',
  };
  const label = isFetching
    ? 'Checking stack images'
    : descriptions[status.Status] || descriptions.unknown;

  return (
    <button
      type="button"
      className="inline-flex items-center rounded-sm p-1"
      title={`${label}. Recheck stack images`}
      aria-label={`${label}. Recheck stack images`}
      disabled={isFetching}
      onClick={() => void refetch()}
    >
      <Icon
        icon={isFetching ? Loader2 : statusIcon(status)}
        size="sm"
        className={isFetching ? 'animate-spin-slow' : undefined}
      />
    </button>
  );
}
