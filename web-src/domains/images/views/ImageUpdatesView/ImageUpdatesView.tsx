'use client';

import { useMemo, useState, type PropsWithChildren } from 'react';
import { createColumnHelper } from '@tanstack/react-table';
import { useQuery } from '@tanstack/react-query';
import { List, Loader2, RefreshCw } from 'lucide-react';
import { Link } from '@console/navigation/Link';
import { PageContent } from '@console/layout/PageContent';
import { dockerImageUpdateStatus } from '@api/sdk.gen';

import { useIsPureAdmin } from '@/core/session/useUser';
import { StackType } from '@/domains/stacks';
import { truncate } from '@/shared/formatters';
import { Button } from '@/ui/components/buttons';
import { Datatable } from '@/ui/components/data-table';
import { createPersistedStore } from '@/ui/components/data-table/types';
import { useTableState } from '@/ui/components/data-table/useTableState';
import { Icon } from '@/ui/components/icons/Icon';
import { Badge } from '@/ui/components/status/Badge';
import { UnusedBadge } from '@/ui/components/status/Badge/UnusedBadge';
import { Widget, WidgetBody } from '@/ui/components/layout/Widget';
import { PageHeader } from '@/ui/layouts/view-layout';

import { useImages } from '../../queries/useImages';
import {
  imageUsageKey,
  useImagesUsage,
  type ImageUsage,
} from '../../queries/useImagesUsage';

type UsageState =
  | { status: 'loading' }
  | { status: 'error' }
  | { status: 'loaded'; usage?: ImageUsage };

type ImageRow = {
  id: string;
  environmentId: number;
  tag?: string;
  nodeName?: string;
  usage: UsageState;
};

type Workload = ImageUsage['workloads'][number];

const workloadLabels: Record<Workload['type'], string> = {
  container: 'Container',
  stack: 'Stack',
  service: 'Service',
};

/** Workloads shown before the "+N more" toggle. */
const visibleWorkloadLimit = 3;

const tableKey = 'docker-image-updates';
const settings = createPersistedStore(tableKey, 'tag');
const column = createColumnHelper<ImageRow>();
const hostColumn = column.accessor('nodeName', {
  header: 'Host',
  cell: ({ getValue }) => getValue() || '—',
});
const columns = [
  column.accessor('tag', {
    header: 'Tag',
    cell: ({ getValue }) => getValue() || <Badge type="muted">Untagged</Badge>,
  }),
  column.accessor('id', {
    header: 'Image ID',
    cell: ({ row: { original: image } }) => (
      <Link
        to="/:endpointId/docker/images/:id"
        params={{
          endpointId: image.environmentId,
          id: image.id,
          nodeName: image.nodeName,
        }}
        title={image.id}
      >
        {truncate(image.id, 24)}
      </Link>
    ),
  }),
  column.accessor(usageSearchText, {
    id: 'usedBy',
    header: 'Used by',
    enableSorting: false,
    cell: ({ row: { original } }) => <UsedBy image={original} />,
  }),
  column.display({
    id: 'status',
    header: 'Update status',
    cell: ({ row: { original } }) =>
      original.tag ? (
        <TagStatus image={original} tag={original.tag} />
      ) : (
        <Badge type="muted">No registry tag</Badge>
      ),
  }),
];
const columnsWithHost = [...columns, hostColumn];

export function ImageUpdatesView({
  environmentId,
  showSchedules = false,
  children,
}: PropsWithChildren<{ environmentId: number; showSchedules?: boolean }>) {
  const isAdmin = useIsPureAdmin();
  return (
    <>
      <PageHeader title="Image updates" breadcrumbs="Image updates" reload />
      <PageContent>
        {isAdmin ? (
          <>
            <ImageInventory key={environmentId} environmentId={environmentId} />
            <Widget>
              <WidgetBody>
                <details open={showSchedules}>
                  <summary className="cursor-pointer font-semibold">
                    Stack schedules and redeployment
                  </summary>
                  <div className="mt-4">{children}</div>
                </details>
              </WidgetBody>
            </Widget>
          </>
        ) : (
          <p>
            Only administrators can check image updates and manage schedules.
          </p>
        )}
      </PageContent>
    </>
  );
}

function ImageInventory({ environmentId }: { environmentId: number }) {
  const images = useImages(environmentId);
  const usage = useImagesUsage(environmentId);
  const tableState = useTableState(settings, tableKey);
  const rows = useMemo(
    () =>
      (images.data ?? []).flatMap(({ id, tags, nodeName }) => {
        const image = {
          id,
          nodeName,
          environmentId,
          usage: usageState(usage.data, usage.isError, id, nodeName),
        };
        const repoTags = (tags ?? []).filter((tag) => !tag.endsWith(':<none>'));
        return repoTags.length
          ? repoTags.map((tag) => ({ ...image, tag }))
          : [image];
      }),
    [images.data, environmentId, usage.data, usage.isError]
  );

  if (images.isError && !images.data) {
    return <p role="alert">Unable to load images for this environment.</p>;
  }
  return (
    <Datatable<ImageRow>
      flush
      disableSelect
      title="Images"
      titleIcon={List}
      ariaLabel="Image updates"
      data-cy="docker-image-updates-datatable"
      dataset={rows}
      columns={
        rows.some(({ nodeName }) => nodeName) ? columnsWithHost : columns
      }
      settingsManager={tableState}
      isLoading={images.isLoading}
      emptyContentLabel="No images found"
      getRowId={({ id, nodeName, tag }) => JSON.stringify([id, nodeName, tag])}
    />
  );
}

function usageState(
  usage: Map<string, ImageUsage> | undefined,
  isError: boolean,
  imageId: string,
  nodeName?: string
): UsageState {
  if (usage) {
    return {
      status: 'loaded',
      usage: usage.get(imageUsageKey(imageId, nodeName)),
    };
  }
  return isError ? { status: 'error' } : { status: 'loading' };
}

function usageSearchText({ usage }: ImageRow) {
  if (usage.status !== 'loaded') {
    return '';
  }
  if (!usage.usage) {
    return 'Unused';
  }
  return usage.usage.workloads
    .flatMap(({ name, services = [] }) => [name, ...services])
    .join(' ');
}

function UsedBy({ image }: { image: ImageRow }) {
  const [expanded, setExpanded] = useState(false);
  const { usage } = image;
  if (usage.status === 'loading') {
    return <span className="text-muted">Loading…</span>;
  }
  if (usage.status === 'error') {
    return <span className="text-muted">Usage unavailable</span>;
  }
  if (!usage.usage) {
    return <UnusedBadge />;
  }

  const { workloads, hiddenCount } = usage.usage;
  const shown = expanded ? workloads : workloads.slice(0, visibleWorkloadLimit);
  const more = workloads.length - visibleWorkloadLimit;
  return (
    <ul className="m-0 flex list-none flex-col gap-1 p-0 whitespace-normal">
      {shown.map((workload) => (
        <li
          key={`${workload.type}:${workload.id ?? workload.name}`}
          className="flex items-start gap-2"
        >
          <Badge type="muted" className="shrink-0">
            {workloadLabels[workload.type]}
          </Badge>
          <span className="min-w-0">
            <WorkloadLink
              workload={workload}
              environmentId={image.environmentId}
            />
            {!!workload.services?.length && (
              <span className="text-muted">
                {' '}
                ({workload.services.join(', ')})
              </span>
            )}
          </span>
        </li>
      ))}
      {more > 0 && (
        <li>
          <Button
            color="link"
            size="xsmall"
            className="!ml-0 !p-0"
            aria-expanded={expanded}
            data-cy={`image-usage-toggle-${image.id}`}
            onClick={() => setExpanded((value) => !value)}
          >
            {expanded ? 'Show less' : `+${more} more`}
          </Button>
        </li>
      )}
      {hiddenCount > 0 && (
        <li>
          <Badge type="muted">
            {hiddenCount} hidden {hiddenCount === 1 ? 'workload' : 'workloads'}
          </Badge>
        </li>
      )}
    </ul>
  );
}

function WorkloadLink({
  workload,
  environmentId,
}: {
  workload: Workload;
  environmentId: number;
}) {
  const { name } = workload;
  const dataCy = `image-usage-${workload.type}-${name}`;
  switch (workload.type) {
    case 'container':
      return (
        <Link
          to="/:endpointId/docker/containers/:id"
          params={{
            endpointId: environmentId,
            id: workload.id,
            nodeName: workload.nodeName,
          }}
          title={name}
          data-cy={dataCy}
        >
          {name}
        </Link>
      );
    case 'service':
      return (
        <Link
          to="/:endpointId/docker/services/:id"
          params={{ endpointId: environmentId, id: workload.id }}
          title={name}
          data-cy={dataCy}
        >
          {name}
        </Link>
      );
    case 'stack':
      return (
        <Link
          to="/:endpointId/docker/stacks/:name"
          params={
            workload.stackId
              ? {
                  endpointId: environmentId,
                  name,
                  id: workload.stackId,
                  type: workload.stackType,
                  regular: true,
                  orphaned: false,
                  orphanedRunning: false,
                }
              : {
                  endpointId: environmentId,
                  name,
                  type: StackType.DockerCompose,
                  external: true,
                }
          }
          title={name}
          data-cy={dataCy}
        >
          {name}
        </Link>
      );
  }
}

function TagStatus({ image, tag }: { image: ImageRow; tag: string }) {
  const check = useQuery(
    ['docker-image-update', image.environmentId, image.id, image.nodeName, tag],
    async ({ signal }) => {
      const { data } = await dockerImageUpdateStatus({
        path: { environmentId: image.environmentId },
        query: { imageId: image.id, tag },
        headers: image.nodeName
          ? { 'X-PortainerAgent-Target': image.nodeName }
          : undefined,
        signal,
        throwOnError: true,
      });
      return data.status;
    },
    { enabled: false, retry: false }
  );

  const [text, tone] = check.isFetching
    ? (['Checking…', 'muted'] as const)
    : describeStatus(check.isError ? 'error' : check.data);

  return (
    <button
      type="button"
      className="inline-flex rounded-full focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2"
      aria-label={`${text}. Check ${tag} for updates`}
      disabled={check.isFetching}
      onClick={() => void check.refetch()}
    >
      <Badge type={tone} bordered>
        <Icon
          icon={check.isFetching ? Loader2 : RefreshCw}
          size="sm"
          className={check.isFetching ? 'motion-safe:animate-spin' : undefined}
        />
        {text}
      </Badge>
    </button>
  );
}

function describeStatus(status?: string) {
  switch (status) {
    case 'updated':
      return ['Up to date', 'success'] as const;
    case 'outdated':
      return ['Update available', 'warn'] as const;
    case 'skipped':
      return ['No registry digest', 'muted'] as const;
    case 'error':
      return ['Check failed', 'danger'] as const;
    case undefined:
    default:
      return ['Check for update', 'muted'] as const;
  }
}
