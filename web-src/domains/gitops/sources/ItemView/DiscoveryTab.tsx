import { useState } from 'react';
import { FolderSearch, RefreshCw } from 'lucide-react';
import {
  type PortainerGitOpsDiscoveredDeployment,
  type PortainerGitOpsDiscovery,
} from '@api/types.gen';

import { useCurrentUser } from '@/core/session/useUser';
import { useEnvironmentList } from '@/domains/environments';
import { Button } from '@/ui/components/buttons';
import { LoadingButton } from '@/ui/components/buttons/LoadingButton';
import { Checkbox } from '@/ui/components/forms/Checkbox';
import { Input } from '@/ui/components/forms/Input/Input';
import { usePreventFormExit } from '@/ui/components/forms/usePreventFormExit';
import { StickyFooter } from '@/ui/components/StickyFooter/StickyFooter';
import { Widget } from '@/ui/components/Widget';
import { notifySuccess } from '@/ui/components/toast/notifications';

import { SourceDetail } from '../queries/useSource';
import {
  useCheckSourceDiscoveryMutation,
  useUpdateSourceDiscoveryMutation,
} from '../queries/useSourceDiscoveryMutations';

interface Props {
  source: SourceDetail;
  isEditing: boolean;
  onEditingChange: (isEditing: boolean) => void;
}

const STATUS_LABELS: Record<string, string> = {
  deployed: 'Stack created',
  failed: 'Failed',
  invalid: 'Invalid',
  orphaned: 'Folder removed, stack kept',
};

export function DiscoveryTab({ source, isEditing, onEditingChange }: Props) {
  const { isPureAdmin } = useCurrentUser();
  const discovery = source.discovery;

  if (isEditing && isPureAdmin) {
    return (
      <DiscoveryForm source={source} onClose={() => onEditingChange(false)} />
    );
  }

  return (
    <div className="space-y-4">
      <Widget>
        <Widget.Title title="Repository discovery" icon={FolderSearch}>
          {isPureAdmin && discovery?.enabled && (
            <CheckNowButton sourceId={source.id} />
          )}
        </Widget.Title>
        <Widget.Body>
          <DiscoveryHelp />
          <DiscoveryStatus discovery={discovery} />
        </Widget.Body>
      </Widget>
      <DeploymentsWidget deployments={discovery?.deployments ?? []} />
    </div>
  );
}

function DiscoveryHelp() {
  return (
    <p className="text-muted">
      When a push adds a folder with a <code>portainer.yml</code> to the branch,
      Vessel HQ creates a stack for it on the environment the file names in{' '}
      <code>deploy.environment</code>, or on the default deployment target. The
      first check after you turn discovery on only records the folders that are
      there. Discovered stacks are only visible to administrators until you give
      access, and discovery never removes a stack.
    </p>
  );
}

function DiscoveryStatus({
  discovery,
}: {
  discovery?: PortainerGitOpsDiscovery;
}) {
  if (!discovery?.enabled) {
    return (
      <p className="mb-0" data-cy="source-discovery-off">
        Discovery is off.
      </p>
    );
  }

  const webhookUrl = discovery.webhookId
    ? `${window.location.origin}/api/gitops/discovery/webhooks/${discovery.webhookId}`
    : '';

  return (
    <dl className="mb-0 grid grid-cols-[max-content_1fr] gap-x-4 gap-y-2">
      <dt>Branch</dt>
      <dd data-cy="source-discovery-branch">{discovery.referenceName}</dd>
      <dt>Last check</dt>
      <dd>
        {discovery.checkedAt
          ? new Date(discovery.checkedAt * 1000).toLocaleString()
          : 'Not yet'}
        {discovery.commit && (
          <span className="text-muted"> at {discovery.commit.slice(0, 7)}</span>
        )}
      </dd>
      {discovery.error && (
        <>
          <dt>Error</dt>
          <dd className="text-error" role="alert">
            {discovery.error}
          </dd>
        </>
      )}
      {webhookUrl && (
        <>
          <dt>Push webhook</dt>
          <dd>
            <code className="break-all" data-cy="source-discovery-webhook">
              {webhookUrl}
            </code>
            <p className="text-muted mt-1 mb-0">
              Add it as a push webhook in the repository settings. It only
              starts a check of the branch.
            </p>
          </dd>
        </>
      )}
    </dl>
  );
}

function CheckNowButton({ sourceId }: { sourceId: number }) {
  const check = useCheckSourceDiscoveryMutation(sourceId);

  return (
    <LoadingButton
      type="button"
      color="light"
      icon={RefreshCw}
      isLoading={check.isLoading}
      loadingText="Starting..."
      onClick={() =>
        check.mutate(undefined, {
          onSuccess: () => notifySuccess('Discovery check started', ''),
        })
      }
      data-cy="source-discovery-check"
    >
      Check now
    </LoadingButton>
  );
}

function DeploymentsWidget({
  deployments,
}: {
  deployments: Array<PortainerGitOpsDiscoveredDeployment>;
}) {
  const { environments } = useEnvironmentList({ pageLimit: 0 });

  function environmentName(id?: number) {
    if (!id) {
      return '-';
    }

    return (
      environments.find((environment) => environment.Id === id)?.Name ??
      `Environment ${id}`
    );
  }

  const sorted = [...deployments].sort(
    (a, b) => (b.updatedAt ?? 0) - (a.updatedAt ?? 0)
  );

  return (
    <Widget>
      <Widget.Title title="Discovered folders" icon={FolderSearch} />
      <Widget.Body>
        {sorted.length === 0 ? (
          <p className="text-muted mb-0" data-cy="source-discovery-empty">
            No folder was deployed yet.
          </p>
        ) : (
          <table className="table" data-cy="source-discovery-deployments">
            <thead>
              <tr>
                <th>Folder</th>
                <th>Environment</th>
                <th>Outcome</th>
                <th>Commit</th>
                <th>Updated</th>
              </tr>
            </thead>
            <tbody>
              {sorted.map((deployment) => (
                <tr key={`${deployment.referenceName}:${deployment.path}`}>
                  <td>
                    {deployment.path}
                    {deployment.stackId ? (
                      <span className="text-muted">
                        {' '}
                        (stack {deployment.stackId})
                      </span>
                    ) : null}
                  </td>
                  <td>{environmentName(deployment.environmentId)}</td>
                  <td>
                    {STATUS_LABELS[deployment.status ?? ''] ??
                      deployment.status}
                    {deployment.error && (
                      <div className="text-error">{deployment.error}</div>
                    )}
                  </td>
                  <td>
                    <code>{deployment.commit?.slice(0, 7)}</code>
                  </td>
                  <td>
                    {deployment.updatedAt
                      ? new Date(deployment.updatedAt * 1000).toLocaleString()
                      : '-'}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </Widget.Body>
    </Widget>
  );
}

function DiscoveryForm({
  source,
  onClose,
}: {
  source: SourceDetail;
  onClose: () => void;
}) {
  const initialEnabled = Boolean(source.discovery?.enabled);
  const initialBranch = source.discovery?.referenceName || 'refs/heads/main';
  const [enabled, setEnabled] = useState(initialEnabled);
  const [branch, setBranch] = useState(initialBranch);
  const update = useUpdateSourceDiscoveryMutation(source.id);

  const dirty = enabled !== initialEnabled || branch !== initialBranch;
  usePreventFormExit(() => dirty && !update.isSuccess);
  const invalid = enabled && branch.trim() === '';

  return (
    <StickyFooter.Container>
      <form
        className="space-y-4"
        noValidate
        onSubmit={(event) => {
          event.preventDefault();
          update.mutate(
            { enabled, referenceName: branch.trim() },
            {
              onSuccess: () => {
                notifySuccess('Repository discovery updated', '');
                onClose();
              },
            }
          );
        }}
      >
        <Widget>
          <Widget.Title title="Repository discovery" icon={FolderSearch} />
          <Widget.Body>
            <DiscoveryHelp />
            <Checkbox
              id="source-discovery-enabled"
              label="Deploy folders that are added to the branch"
              checked={enabled}
              onChange={(event) => setEnabled(event.target.checked)}
              data-cy="source-discovery-enabled"
            />
            <div className="mt-4 max-w-md">
              <label htmlFor="source-discovery-branch">Branch</label>
              <Input
                id="source-discovery-branch"
                value={branch}
                placeholder="refs/heads/main"
                onChange={(event) => setBranch(event.target.value)}
                data-cy="source-discovery-branch-input"
              />
              <p className="text-muted mt-1 mb-0">
                Changing the branch starts over: the next check records the
                folders of the new branch without deploying them.
              </p>
            </div>
            {invalid && (
              <p className="text-error mt-2 mb-0" role="alert">
                Enter the branch to inspect.
              </p>
            )}
          </Widget.Body>
        </Widget>

        <StickyFooter className="gap-4">
          <Button
            type="button"
            color="default"
            onClick={onClose}
            data-cy="cancel-source-discovery-button"
          >
            Cancel
          </Button>
          <LoadingButton
            isLoading={update.isLoading}
            loadingText="Saving..."
            disabled={!dirty || invalid}
            data-cy="save-source-discovery-button"
          >
            Save Changes
          </LoadingButton>
        </StickyFooter>
      </form>
    </StickyFooter.Container>
  );
}
