import { History } from 'lucide-react';
import { createColumnHelper } from '@tanstack/react-table';

import {
  useStackImageUpdateHistory,
  type ImageUpdateHistoryEntry,
} from '@/domains/stacks/queries/common/useStackImageUpdateHistory';
import type { StackId } from '@/domains/stacks/models/types';
import { isoDateFromTimestamp } from '@/shared/formatters';
import { Datatable } from '@/ui/components/data-table';
import { useTableStateWithoutStorage } from '@/ui/components/data-table/useTableState';
import { Badge, type BadgeType } from '@/ui/components/status/Badge';

type Trigger = NonNullable<ImageUpdateHistoryEntry['trigger']>;
type Outcome = NonNullable<ImageUpdateHistoryEntry['outcome']>;

const triggerLabels: Record<Trigger, string> = {
  manual: 'Manual',
  schedule: 'Schedule',
  gitops: 'GitOps',
  webhook: 'Webhook',
  extension: 'Extension',
  observed: 'Outside Vessel',
};

const outcomes: Record<Outcome, { label: string; type: BadgeType }> = {
  pending: { label: 'Pending', type: 'warn' },
  success: { label: 'Success', type: 'success' },
  failed: { label: 'Failed', type: 'danger' },
  observed: { label: 'Observed', type: 'info' },
  unknown: { label: 'Unknown', type: 'muted' },
};

const SHORT_DIGEST_LENGTH = 12;

const columns = getColumns();

export function StackUpdateHistory({ stackId }: { stackId: StackId }) {
  const tableState = useTableStateWithoutStorage('startedAt', true);
  const historyQuery = useStackImageUpdateHistory(stackId);

  return (
    <Datatable
      title="Update history"
      titleIcon={History}
      description={
        <p className="text-muted small mb-2 px-5">
          Image updates of this stack&apos;s services: the digest each service
          ran before and after, what started the update and how it ended. The
          last 20 entries are kept per service.
        </p>
      }
      columns={columns}
      dataset={historyQuery.data ?? []}
      isLoading={historyQuery.isLoading}
      settingsManager={tableState}
      getRowId={(entry) => String(entry.id)}
      emptyContentLabel="No image updates recorded yet"
      disableSelect
      data-cy="stack-update-history-datatable"
    />
  );
}

function getColumns() {
  const helper = createColumnHelper<ImageUpdateHistoryEntry>();

  return [
    helper.accessor('startedAt', {
      header: 'Time',
      cell: ({ getValue }) => isoDateFromTimestamp(getValue()),
    }),
    helper.accessor((entry) => entry.workload || 'Whole stack', {
      id: 'workload',
      header: 'Service',
    }),
    helper.accessor('image', {
      header: 'Image',
      cell: ({ row: { original: entry } }) => <ImageCell entry={entry} />,
    }),
    helper.display({
      id: 'digests',
      header: 'Digest',
      cell: ({ row: { original: entry } }) => <DigestChange entry={entry} />,
    }),
    helper.accessor((entry) => triggerLabel(entry.trigger), {
      id: 'trigger',
      header: 'Trigger',
    }),
    helper.accessor((entry) => actorLabel(entry.actor), {
      id: 'actor',
      header: 'By',
    }),
    helper.accessor('outcome', {
      header: 'Outcome',
      cell: ({ row: { original: entry } }) => <OutcomeCell entry={entry} />,
    }),
  ];
}

function DigestChange({ entry }: { entry: ImageUpdateHistoryEntry }) {
  const { previousDigest, deployedDigest } = entry;

  if (previousDigest && previousDigest === deployedDigest) {
    return (
      <span>
        <Digest value={deployedDigest} />{' '}
        <span className="text-muted">(unchanged)</span>
      </span>
    );
  }

  return (
    <span className="whitespace-nowrap">
      <Digest value={previousDigest} /> → <Digest value={deployedDigest} />
    </span>
  );
}

function Digest({ value }: { value?: string }) {
  if (!value) {
    return <span className="text-muted">unknown</span>;
  }

  return (
    <code title={value}>
      {value.replace(/^sha256:/, '').slice(0, SHORT_DIGEST_LENGTH)}
    </code>
  );
}

function OutcomeCell({ entry }: { entry: ImageUpdateHistoryEntry }) {
  const outcome = entry.outcome ? outcomes[entry.outcome] : undefined;

  return (
    <div className="flex max-w-xs flex-col gap-1 whitespace-normal">
      {outcome ? <Badge type={outcome.type}>{outcome.label}</Badge> : '-'}
      {entry.message && (
        <span className="text-muted small">{entry.message}</span>
      )}
    </div>
  );
}

function ImageCell({ entry }: { entry: ImageUpdateHistoryEntry }) {
  if (!entry.attemptedImage) {
    return <>{entry.image || '-'}</>;
  }

  return (
    <div className="flex flex-col gap-1">
      <span>{entry.image || '-'}</span>
      <span className="text-muted small">attempted {entry.attemptedImage}</span>
    </div>
  );
}

function triggerLabel(trigger?: Trigger) {
  return trigger ? triggerLabels[trigger] : '-';
}

function actorLabel(actor?: string) {
  if (!actor) {
    return '-';
  }

  return actor === 'system' ? 'System' : actor;
}
