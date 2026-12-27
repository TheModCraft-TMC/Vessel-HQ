import { Fragment, useState } from 'react';
import { ChevronDown, ChevronRight, ListChecks } from 'lucide-react';
import { Link } from '@console/navigation/Link';
import { type PortainerGitOpsRunItem } from '@api/types.gen';

import {
  isDockerEnvironment,
  useEnvironmentList,
} from '@/domains/environments';
import { Button } from '@/ui/components/buttons';
import { Select } from '@/ui/components/forms/Input/Select';
import { Badge } from '@/ui/components/status/Badge';
import { Widget } from '@/ui/components/Widget';

import { getSourceLink } from '../workflows/utils';

import { GitOpsRun, GitOpsRunsQuery, useGitOpsRuns } from './useGitOpsRuns';

const PAGE_SIZE = 25;

type RunStatus = NonNullable<GitOpsRun['status']>;

const STATUS: Record<
  RunStatus,
  { label: string; type: 'success' | 'warn' | 'danger' | 'info' }
> = {
  running: { label: 'Running', type: 'info' },
  success: { label: 'Succeeded', type: 'success' },
  partial: { label: 'Partly failed', type: 'warn' },
  failed: { label: 'Failed', type: 'danger' },
};

const ITEM_STATUS: Record<string, string> = {
  pending: 'Deploying',
  success: 'Deployed',
  failed: 'Failed',
  invalid: 'Invalid',
};

const TRIGGERS: Record<string, string> = {
  gitops: 'Poll',
  webhook: 'Push webhook',
  manual: 'Administrator',
};

const KINDS: Record<string, string> = {
  sync: 'Redeploy',
  discovery: 'Discovery',
};

const STATUS_OPTIONS = [
  { value: '', label: 'All statuses' },
  ...Object.entries(STATUS).map(([value, { label }]) => ({ value, label })),
];

export function JobsTab() {
  const [status, setStatus] = useState('');
  const [page, setPage] = useState(0);
  const query: GitOpsRunsQuery = {
    start: page * PAGE_SIZE,
    limit: PAGE_SIZE,
    ...(status ? { status: status as RunStatus } : {}),
  };
  const runsQuery = useGitOpsRuns(query);
  const { environments } = useEnvironmentList({ pageLimit: 0 });
  const totalCount = runsQuery.data?.totalCount ?? 0;
  const runs = runsQuery.data?.runs ?? [];

  function environmentName(id?: number) {
    if (!id) {
      return '-';
    }

    return (
      environments.find((environment) => environment.Id === id)?.Name ??
      `Environment ${id}`
    );
  }

  function isDocker(id?: number) {
    const environment = environments.find((candidate) => candidate.Id === id);

    return Boolean(environment && isDockerEnvironment(environment.Type));
  }

  return (
    <Widget>
      <Widget.Title title="GitOps jobs" icon={ListChecks}>
        <div className="w-48">
          <Select
            aria-label="Status"
            value={status}
            options={STATUS_OPTIONS}
            onChange={(event) => {
              setStatus(event.target.value);
              setPage(0);
            }}
            data-cy="gitops-jobs-status"
          />
        </div>
      </Widget.Title>
      <Widget.Body>
        <p className="text-muted">
          A job is a poll of a GitOps source that redeployed stacks, or a
          repository discovery check of a new commit. You see the workloads of
          the environments you can access.
        </p>
        {runsQuery.isLoading ? (
          <p className="mb-0">Loading...</p>
        ) : runs.length === 0 ? (
          <p className="text-muted mb-0" data-cy="gitops-jobs-empty">
            No GitOps jobs yet.
          </p>
        ) : (
          <JobsTable
            runs={runs}
            environmentName={environmentName}
            isDocker={isDocker}
          />
        )}
        {totalCount > PAGE_SIZE && (
          <div className="mt-4 flex items-center gap-2">
            <Button
              color="default"
              disabled={page === 0}
              onClick={() => setPage(page - 1)}
              data-cy="gitops-jobs-previous"
            >
              Previous
            </Button>
            <span>
              Page {page + 1} of {Math.ceil(totalCount / PAGE_SIZE)}
            </span>
            <Button
              color="default"
              disabled={(page + 1) * PAGE_SIZE >= totalCount}
              onClick={() => setPage(page + 1)}
              data-cy="gitops-jobs-next"
            >
              Next
            </Button>
          </div>
        )}
      </Widget.Body>
    </Widget>
  );
}

interface EnvironmentLookup {
  environmentName: (id?: number) => string;
  isDocker: (id?: number) => boolean;
}

function JobsTable({
  runs,
  environmentName,
  isDocker,
}: { runs: Array<GitOpsRun> } & EnvironmentLookup) {
  const [open, setOpen] = useState<Set<number>>(new Set());

  function toggle(id: number) {
    setOpen((current) => {
      const next = new Set(current);
      if (next.has(id)) {
        next.delete(id);
      } else {
        next.add(id);
      }
      return next;
    });
  }

  return (
    <div className="overflow-x-auto">
      <table className="table" data-cy="gitops-jobs-table">
        <thead>
          <tr>
            <th aria-label="Details" />
            <th>Status</th>
            <th>Job</th>
            <th>Trigger</th>
            <th>Source</th>
            <th>Commit</th>
            <th>Workloads</th>
            <th>Started</th>
            <th>Duration</th>
          </tr>
        </thead>
        <tbody>
          {runs.map((run) => {
            const id = run.id ?? 0;
            const isOpen = open.has(id);
            const items = run.items ?? [];
            const done = items.filter(
              (item) => item.status === 'success'
            ).length;

            return (
              <Fragment key={id}>
                <tr>
                  <td>
                    <button
                      type="button"
                      className="border-0 bg-transparent p-0"
                      aria-expanded={isOpen}
                      aria-label={`Details of job ${id}`}
                      onClick={() => toggle(id)}
                      data-cy={`gitops-job-toggle-${id}`}
                    >
                      {isOpen ? (
                        <ChevronDown size={16} />
                      ) : (
                        <ChevronRight size={16} />
                      )}
                    </button>
                  </td>
                  <td>
                    {run.status && (
                      <Badge type={STATUS[run.status].type}>
                        {STATUS[run.status].label}
                      </Badge>
                    )}
                  </td>
                  <td>{KINDS[run.kind ?? ''] ?? run.kind}</td>
                  <td>{TRIGGERS[run.trigger ?? ''] ?? run.trigger}</td>
                  <td>
                    {run.sourceId ? (
                      <Link
                        to={getSourceLink(run.sourceId).to}
                        params={getSourceLink(run.sourceId).params}
                        data-cy={`gitops-job-source-${id}`}
                      >
                        {run.sourceName || `Source ${run.sourceId}`}
                      </Link>
                    ) : (
                      '-'
                    )}
                    <div className="text-muted text-xs break-all">
                      {run.repositoryUrl}
                      {run.referenceName &&
                        ` @ ${run.referenceName.replace('refs/heads/', '')}`}
                    </div>
                  </td>
                  <td>
                    <code>{run.commit ? run.commit.slice(0, 7) : '-'}</code>
                  </td>
                  <td>
                    {items.length === 0 ? '-' : `${done} of ${items.length}`}
                  </td>
                  <td>{formatTime(run.startedAt)}</td>
                  <td>{formatDuration(run.startedAt, run.finishedAt)}</td>
                </tr>
                {isOpen && (
                  <tr>
                    <td />
                    <td colSpan={8}>
                      <JobDetails
                        run={run}
                        environmentName={environmentName}
                        isDocker={isDocker}
                      />
                    </td>
                  </tr>
                )}
              </Fragment>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}

function JobDetails({
  run,
  environmentName,
  isDocker,
}: { run: GitOpsRun } & EnvironmentLookup) {
  const items = run.items ?? [];

  return (
    <div data-cy={`gitops-job-details-${run.id}`}>
      {run.error && (
        <p className="text-error" role="alert">
          {run.error}
        </p>
      )}
      {items.length > 0 && (
        <table className="mb-0 table">
          <thead>
            <tr>
              <th>Workload</th>
              <th>Environment</th>
              <th>Stack</th>
              <th>Outcome</th>
            </tr>
          </thead>
          <tbody>
            {items.map((item, index) => (
              <tr key={`${item.path}-${index}`}>
                <td>
                  <code>{item.path}</code>
                </td>
                <td>{environmentName(item.environmentId)}</td>
                <td>
                  <StackCell
                    item={item}
                    linked={isDocker(item.environmentId)}
                  />
                </td>
                <td>
                  {ITEM_STATUS[item.status ?? ''] ?? item.status}
                  {item.error && <div className="text-error">{item.error}</div>}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </div>
  );
}

function StackCell({
  item,
  linked,
}: {
  item: PortainerGitOpsRunItem;
  linked: boolean;
}) {
  if (!item.stackId) {
    return <>-</>;
  }

  const label = item.stackName || `Stack ${item.stackId}`;
  const history = item.deploymentId ? (
    <div className="text-muted text-xs">
      Deployment history entry {item.deploymentId}
    </div>
  ) : null;

  if (!linked || !item.stackName || !item.environmentId) {
    return (
      <>
        {label}
        {history}
      </>
    );
  }

  return (
    <>
      <Link
        to="/:endpointId/docker/stacks/:name"
        params={{
          endpointId: item.environmentId,
          name: item.stackName,
          id: item.stackId,
          regular: true,
        }}
        data-cy={`gitops-job-stack-${item.stackId}`}
      >
        {label}
      </Link>
      {history}
    </>
  );
}

function formatTime(seconds?: number) {
  return seconds ? new Date(seconds * 1000).toLocaleString() : '-';
}

function formatDuration(startedAt?: number, finishedAt?: number) {
  if (!startedAt || !finishedAt || finishedAt < startedAt) {
    return '-';
  }

  const seconds = finishedAt - startedAt;
  if (seconds < 60) {
    return `${seconds}s`;
  }

  return `${Math.floor(seconds / 60)}m ${seconds % 60}s`;
}
