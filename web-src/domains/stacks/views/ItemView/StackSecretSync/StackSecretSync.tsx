import { RefreshCw } from 'lucide-react';

import {
  useStackSecretSync,
  useStackSecretSyncNowMutation,
  type StackSecretSyncPath,
} from '@/domains/stacks/queries/common/useStackSecretSync';
import type { StackId } from '@/domains/stacks/models/types';
import { isoDateFromTimestamp } from '@/shared/formatters';
import { Button } from '@/ui/components/buttons';
import { FormSection } from '@/ui/components/forms/FormSection';
import { Badge, type BadgeType } from '@/ui/components/status/Badge';

type State = NonNullable<StackSecretSyncPath['state']>;

const states: Record<State, { label: string; type: BadgeType; help: string }> =
  {
    pending: {
      label: 'Pending',
      type: 'muted',
      help: 'Not checked yet',
    },
    synced: {
      label: 'Synced',
      type: 'success',
      help: 'Vault holds the version the stack runs with',
    },
    changed: {
      label: 'Changed in Vault',
      type: 'warn',
      help: 'The secret changed since the stack was deployed. Redeploy the stack to use it.',
    },
    error: {
      label: 'Check failed',
      type: 'danger',
      help: 'Vault could not be read. The last good result is kept and the check is retried.',
    },
    revoked: {
      label: 'Revoked',
      type: 'danger',
      help: 'Vault refuses the path or no longer has it. The next deployment will fail.',
    },
    denied: {
      label: 'Access denied',
      type: 'danger',
      help: 'The user who last changed the stack may no longer use this Vault source.',
    },
  };

/** The Vault sync status of a stack's secret mappings, with a manual check */
export function StackSecretSync({ stackId }: { stackId: StackId }) {
  const query = useStackSecretSync(stackId);
  const syncNow = useStackSecretSyncNowMutation(stackId);

  const paths = query.data?.paths ?? [];

  return (
    <FormSection title="Vault secret sync">
      <p className="text-muted small">
        Vessel compares the Vault secrets this stack maps with the versions its
        last deployment used. It does not redeploy anything.
      </p>

      {query.isLoading && <p className="text-muted">Loading...</p>}

      {paths.length > 0 && (
        <table className="table" aria-label="Vault secret sync">
          <thead>
            <tr>
              <th>Vault path</th>
              <th>State</th>
              <th>Versions</th>
              <th>Last synced</th>
            </tr>
          </thead>
          <tbody>
            {paths.map((entry) => (
              <PathRow key={`${entry.sourceId}:${entry.path}`} entry={entry} />
            ))}
          </tbody>
        </table>
      )}

      <div className="flex items-center gap-3">
        <Button
          color="default"
          size="small"
          icon={RefreshCw}
          disabled={syncNow.isPending}
          onClick={() => syncNow.mutate()}
          data-cy="stack-secret-sync-now"
        >
          {syncNow.isPending ? 'Checking...' : 'Check now'}
        </Button>
        {!!query.data?.lastCheckedAt && (
          <span className="text-muted small">
            Last check {isoDateFromTimestamp(query.data.lastCheckedAt)}
          </span>
        )}
      </div>
    </FormSection>
  );
}

function PathRow({ entry }: { entry: StackSecretSyncPath }) {
  const state = states[entry.state ?? 'pending'] ?? states.pending;

  return (
    <tr>
      <td>
        <code>{entry.path}</code>
      </td>
      <td>
        <span title={state.help}>
          <Badge type={state.type}>{state.label}</Badge>
        </span>
        {entry.error && (
          <div className="text-error small mt-1">{entry.error}</div>
        )}
      </td>
      <td>
        <Versions entry={entry} />
      </td>
      <td>
        {entry.lastSyncedAt ? isoDateFromTimestamp(entry.lastSyncedAt) : '-'}
      </td>
    </tr>
  );
}

function Versions({ entry }: { entry: StackSecretSyncPath }) {
  const deployed = entry.deployedVersions ?? {};
  const observed = entry.observedVersions ?? {};
  const names = Array.from(
    new Set([...Object.keys(deployed), ...Object.keys(observed)])
  ).sort((a, b) => a.localeCompare(b));

  if (names.length === 0) {
    return (
      <span className="text-muted small">
        {entry.state === 'pending' ? '-' : 'No versions (KV v1)'}
      </span>
    );
  }

  return (
    <div className="small">
      {names.map((name) => (
        <div key={name}>
          {names.length > 1 && <span className="text-muted">{name}: </span>}v
          {deployed[name] ?? '-'}
          {observed[name] !== deployed[name] && (
            <> &rarr; v{observed[name] ?? 'removed'} in Vault</>
          )}
        </div>
      ))}
      {entry.baseline === 'first-check' && (
        <div className="text-muted">
          No deployment recorded since sync started: compared with the first
          check
        </div>
      )}
    </div>
  );
}
