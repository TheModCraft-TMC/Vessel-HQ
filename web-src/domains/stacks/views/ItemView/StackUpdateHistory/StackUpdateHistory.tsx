import { History, Pin, Undo2 } from 'lucide-react';
import { createColumnHelper } from '@tanstack/react-table';
import { useMemo } from 'react';

import {
  useStackImageUpdateHistory,
  type ImageUpdateHistoryEntry,
} from '@/domains/stacks/queries/common/useStackImageUpdateHistory';
import {
  useStackImagePinClearMutation,
  useStackImageRollbackMutation,
} from '@/domains/stacks/queries/common/useStackImageRollback';
import {
  StackStatus,
  StackType,
  type Stack,
  type StackImagePin,
} from '@/domains/stacks/models/types';
import { useStackFile } from '@/domains/stacks/queries/common/useStackFile';
import { stackFileServiceImages } from '@/domains/stacks/components/common/imagePins';
import { useAuthorizations } from '@/core/session/useUser';
import { isoDateFromTimestamp } from '@/shared/formatters';
import { Button } from '@/ui/components/buttons';
import { Datatable } from '@/ui/components/data-table';
import { useTableStateWithoutStorage } from '@/ui/components/data-table/useTableState';
import { openConfirm } from '@/ui/components/dialog/confirm';
import { ModalType } from '@/ui/components/dialog';
import { buildConfirmButton } from '@/ui/components/dialog/utils';
import { Badge, type BadgeType } from '@/ui/components/status/Badge';
import { notifySuccess } from '@/ui/components/toast/notifications';

type Trigger = NonNullable<ImageUpdateHistoryEntry['trigger']>;
type Outcome = NonNullable<ImageUpdateHistoryEntry['outcome']>;

const triggerLabels: Record<Trigger, string> = {
  manual: 'Manual',
  schedule: 'Schedule',
  gitops: 'GitOps',
  webhook: 'Webhook',
  extension: 'Extension',
  rollback: 'Rollback',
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

export type StackUpdateHistoryStack = Pick<
  Stack,
  'Id' | 'Name' | 'Type' | 'ImagePins' | 'ReadOnly'
> &
  Partial<Pick<Stack, 'Status' | 'SupportRelativePath' | 'AdditionalFiles'>>;

/** A service that can return to the digest it ran before its last update */
interface RollbackCandidate {
  service: string;
  entryId: number;
  toDigest: string;
  /** The digest the update deployed, unknown when its result is */
  fromDigest?: string;
}

export function StackUpdateHistory({
  stack,
}: {
  stack: StackUpdateHistoryStack;
}) {
  const tableState = useTableStateWithoutStorage('startedAt', true);
  const historyQuery = useStackImageUpdateHistory(stack.Id);
  const rollbackMutation = useStackImageRollbackMutation(stack.Id);
  const unpinMutation = useStackImagePinClearMutation(stack.Id);

  const { authorized: canUpdate } = useAuthorizations('PortainerStackUpdate');
  const pins = useMemo(() => stack.ImagePins ?? {}, [stack.ImagePins]);
  const hasPins = Object.keys(pins).length > 0;
  // Services defined in additional files are not read: do not flag their pins
  const fileQuery = useStackFile(
    stack.Id,
    {},
    { enabled: hasPins && !stack.AdditionalFiles?.length }
  );
  const stackServices = useMemo(() => {
    const images = fileQuery.data
      ? stackFileServiceImages(fileQuery.data.StackFileContent)
      : undefined;
    return images ? Object.keys(images) : undefined;
  }, [fileQuery.data]);

  const canManage = canUpdate && !stack.ReadOnly;
  // A rollback needs a running stack deployed by Vessel itself
  const canRollBack =
    canManage &&
    !stack.SupportRelativePath &&
    (stack.Status === undefined ||
      stack.Status === StackStatus.Active ||
      stack.Status === StackStatus.Deploying);
  const isDeploying = stack.Status === StackStatus.Deploying;
  const isBusy =
    rollbackMutation.isLoading || unpinMutation.isLoading || isDeploying;

  const entries = useMemo(() => historyQuery.data ?? [], [historyQuery.data]);
  const candidates = useMemo(
    () => rollbackCandidates(stack, entries, pins),
    [stack, entries, pins]
  );
  const pinnedEntryIds = useMemo(
    () => newestPinnedEntries(stack, entries, pins),
    [stack, entries, pins]
  );

  const columns = getColumns({
    pinnedEntryIds,
    candidates: canRollBack ? candidates : [],
    isBusy,
    onRollback: (candidate) => rollBack([candidate]),
  });

  return (
    <Datatable
      title="Update history"
      titleIcon={History}
      description={
        <div className="mb-2 px-5">
          <p className="text-muted small mb-2">
            Image updates of this stack&apos;s services: the digest each service
            ran before and after, what started the update and how it ended. The
            last 20 entries are kept per service.
          </p>
          <PinnedServices
            pins={pins}
            stackServices={stackServices}
            canManage={canManage}
            isBusy={isBusy}
            onUnpin={unpin}
          />
        </div>
      }
      renderTableActions={() =>
        canRollBack &&
        candidates.length > 1 && (
          <Button
            color="dangerlight"
            icon={Undo2}
            disabled={isBusy}
            onClick={() => rollBack(candidates)}
            data-cy="stack-rollback-all-button"
          >
            Roll back all
          </Button>
        )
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

  async function rollBack(selected: RollbackCandidate[]) {
    const confirmed = await openConfirm({
      title:
        selected.length === 1 ? 'Roll back service?' : 'Roll back services?',
      modalType: ModalType.Warn,
      message: <RollbackMessage candidates={selected} />,
      confirmButton: buildConfirmButton('Roll back', 'danger'),
    });
    if (!confirmed) {
      return;
    }

    const services = selected.map((candidate) => candidate.service);
    rollbackMutation.mutate(
      {
        services,
        // Refused when the digests changed while the confirmation was open
        expected: selected.map(({ service, fromDigest, toDigest }) => ({
          service,
          fromDigest,
          toDigest,
        })),
      },
      {
        onSuccess() {
          notifySuccess(
            'Rollback started',
            `Pinned ${services.join(', ')} to the previous digest`
          );
        },
      }
    );
  }

  async function unpin(service: string) {
    const confirmed = await openConfirm({
      title: 'Unpin service?',
      modalType: ModalType.Warn,
      message: (
        <p>
          Later deployments and image updates use the image of the stack file
          for <strong>{service}</strong> again. Nothing is redeployed now. An
          extension image schedule switched to monitor-only by the rollback
          stays so until you change it.
        </p>
      ),
      confirmButton: buildConfirmButton('Unpin'),
    });
    if (!confirmed) {
      return;
    }

    unpinMutation.mutate(service, {
      onSuccess() {
        notifySuccess('Service unpinned', service);
      },
    });
  }
}

function RollbackMessage({ candidates }: { candidates: RollbackCandidate[] }) {
  return (
    <div className="flex flex-col gap-2">
      <p>The stored stack files are deployed again with:</p>
      <ul className="mb-0">
        {candidates.map((candidate) => (
          <li key={candidate.service}>
            <strong>{candidate.service}</strong> on digest{' '}
            <Digest value={candidate.toDigest} />
          </li>
        ))}
      </ul>
      <p className="mb-0">
        Rolled back services are pinned to that digest: automatic updates are
        paused for them, and later redeploys, Git syncs, webhooks and image
        updates keep them on it until you unpin them. An automatic extension
        image schedule of this stack is switched to monitor-only.
      </p>
    </div>
  );
}

function PinnedServices({
  pins,
  stackServices,
  canManage,
  isBusy,
  onUnpin,
}: {
  pins: Record<string, StackImagePin>;
  /** The services of the stack file, when known */
  stackServices?: string[];
  canManage: boolean;
  isBusy: boolean;
  onUnpin(service: string): void;
}) {
  const services = Object.keys(pins).sort((a, b) => a.localeCompare(b));
  if (services.length === 0) {
    return null;
  }

  return (
    <ul className="mb-0 flex list-none flex-col gap-2 pl-0">
      {services.map((service) => (
        <li
          key={service}
          className="flex flex-wrap items-center gap-2"
          data-cy={`stack-image-pin-${service}`}
        >
          <Badge type="warn">
            <span className="flex items-center gap-1">
              <Pin className="h-3 w-3" aria-hidden="true" />
              {service} pinned to <Digest value={pins[service].digest} />
            </span>
          </Badge>
          {stackServices && !stackServices.includes(service) && (
            <Badge type="danger">service not in stack</Badge>
          )}
          <span className="text-muted small">
            Automatic updates are paused for this service
            {pins[service].pinnedBy && (
              <> (pinned by {pins[service].pinnedBy})</>
            )}
          </span>
          {canManage && (
            <Button
              color="link"
              size="xsmall"
              disabled={isBusy}
              onClick={() => onUnpin(service)}
              data-cy={`stack-image-unpin-${service}`}
            >
              Unpin
            </Button>
          )}
        </li>
      ))}
    </ul>
  );
}

/**
 * Finds, per service, the newest update to return from, as the backend does: it
 * checks again that the service still runs the digest that update deployed.
 */
function rollbackCandidates(
  stack: StackUpdateHistoryStack,
  entries: ImageUpdateHistoryEntry[],
  pins: Record<string, StackImagePin>
): RollbackCandidate[] {
  const seen = new Set<string>();
  // The newest digest recorded per service, observed changes and rollbacks included
  const latestDigests = new Map<string, string>();
  const candidates: RollbackCandidate[] = [];

  newestFirst(entries).forEach((entry) => {
    if (!entry.workload || !entry.workloadKey) {
      return;
    }

    if (entry.deployedDigest && !latestDigests.has(entry.workloadKey)) {
      latestDigests.set(entry.workloadKey, entry.deployedDigest);
    }

    if (seen.has(entry.workloadKey) || entry.trigger === 'rollback') {
      return;
    }

    const completed =
      (entry.outcome === 'success' || entry.outcome === 'failed') &&
      !!entry.deployedDigest;
    // Its result is unknown, e.g. Swarm was still replacing tasks, but the
    // digest the service ran before is known
    const undetermined = entry.outcome === 'unknown' && !!entry.previousDigest;
    if (
      (!completed && !undetermined) ||
      (entry.deployedDigest && entry.previousDigest === entry.deployedDigest)
    ) {
      return;
    }

    seen.add(entry.workloadKey);
    const service = serviceName(stack, entry.workload);
    if (
      !entry.previousDigest ||
      pins[service] ||
      // The service changed since, e.g. outside Vessel
      (entry.deployedDigest &&
        latestDigests.get(entry.workloadKey) !== entry.deployedDigest)
    ) {
      return;
    }

    candidates.push({
      service,
      entryId: entry.id ?? 0,
      toDigest: entry.previousDigest,
      fromDigest: entry.deployedDigest || undefined,
    });
  });

  return candidates;
}

/** The newest entry of each pinned service that deployed its pinned digest */
function newestPinnedEntries(
  stack: StackUpdateHistoryStack,
  entries: ImageUpdateHistoryEntry[],
  pins: Record<string, StackImagePin>
) {
  const ids = new Set<number>();
  const seen = new Set<string>();

  newestFirst(entries).forEach((entry) => {
    if (!entry.workload || !entry.workloadKey || seen.has(entry.workloadKey)) {
      return;
    }

    const pin = pins[serviceName(stack, entry.workload)];
    if (pin && entry.deployedDigest === pin.digest && entry.id) {
      seen.add(entry.workloadKey);
      ids.add(entry.id);
    }
  });

  return ids;
}

function newestFirst(entries: ImageUpdateHistoryEntry[]) {
  return [...entries].sort((a, b) => (b.startedAt ?? 0) - (a.startedAt ?? 0));
}

/** The stack file name of a service: Swarm prefixes it with the stack name */
function serviceName(stack: StackUpdateHistoryStack, workload: string) {
  const prefix = `${stack.Name}_`;
  return stack.Type === StackType.DockerSwarm && workload.startsWith(prefix)
    ? workload.slice(prefix.length)
    : workload;
}

function getColumns({
  pinnedEntryIds,
  candidates,
  isBusy,
  onRollback,
}: {
  pinnedEntryIds: Set<number>;
  candidates: RollbackCandidate[];
  isBusy: boolean;
  onRollback(candidate: RollbackCandidate): void;
}) {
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
    helper.display({
      id: 'actions',
      header: 'Actions',
      cell: ({ row: { original: entry } }) => {
        const candidate = candidates.find((item) => item.entryId === entry.id);
        if (candidate) {
          return (
            <Button
              color="dangerlight"
              size="xsmall"
              icon={Undo2}
              disabled={isBusy}
              onClick={() => onRollback(candidate)}
              data-cy={`stack-rollback-button-${candidate.service}`}
            >
              Roll back
            </Button>
          );
        }

        if (entry.id && pinnedEntryIds.has(entry.id)) {
          return <span className="text-muted small">Pinned</span>;
        }

        return null;
      },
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
