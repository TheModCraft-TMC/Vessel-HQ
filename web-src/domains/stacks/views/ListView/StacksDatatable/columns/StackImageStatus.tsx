import { useQuery } from '@tanstack/react-query';
import { Loader2 } from 'lucide-react';

import { Badge, type BadgeType } from '@/ui/components/status/Badge';
import { Icon } from '@/ui/components/icons/Icon';

import { getStackImagesStatus } from './getStackImagesStatus';

export interface Props {
  stackId: number;
  environmentId: number;
}

const statuses = {
  updated: { text: 'Up to date', label: 'Images up to date', tone: 'success' },
  outdated: {
    text: 'Update available',
    label: 'Image update available',
    tone: 'warn',
  },
  unknown: { text: 'Unknown', label: 'Image status unknown', tone: 'muted' },
} satisfies Record<string, { text: string; label: string; tone: BadgeType }>;

export function StackImageStatus({ stackId, environmentId }: Props) {
  const { data, isFetching, isError, refetch } = useQuery(
    ['stacks', environmentId, stackId, 'images', 'status'],
    () => getStackImagesStatus(stackId),
    { enabled: false, retry: false }
  );
  const result = isError ? undefined : data?.Status;
  const status =
    statuses[
      result === 'updated' || result === 'outdated' ? result : 'unknown'
    ];
  const label = isFetching
    ? 'Checking stack images'
    : `${status.label}. Recheck stack images`;

  return (
    <button
      type="button"
      className="inline-flex rounded-full focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2"
      title={label}
      aria-label={label}
      disabled={isFetching}
      onClick={() => void refetch()}
    >
      <Badge type={isFetching ? 'muted' : status.tone} bordered>
        {isFetching && (
          <Icon icon={Loader2} size="sm" className="motion-safe:animate-spin" />
        )}
        {isFetching ? 'Checking…' : status.text}
      </Badge>
    </button>
  );
}
