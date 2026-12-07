import { useRouteParams } from '@console/routing/useRouteParams';
import { useQueryClient } from '@tanstack/react-query';
import { useCallback, useEffect, useMemo } from 'react';

import { StackContainersDatatable } from '@/domains/stacks/views/ItemView/StackContainersDatatable';
import { AccessControlPanel } from '@/core/access-control';
import { StackDetailExtensionActions } from '@/core/native-extensions/StackDetailExtensionActions';
import { useStack } from '@/domains/stacks/queries/common/useStack';
import { Stack, StackType } from '@/domains/stacks/models/types';
import { ResourceControlViewModel } from '@/domains/access-control';
import { ResourceControlType } from '@/domains/access-control';
import { queryKeys } from '@/domains/stacks/queries/common/query-keys';
import { notifyError } from '@/ui/components/toast/notifications';
import { useUpdateStackResourcesOnDeployment } from '@/domains/stacks/views/ItemView/useUpdateStackResourcesOnDeployment';
import { PageHeader } from '@/ui/layouts/view-layout';

import { StackDetails } from './StackDetails';
import { StackServicesDatatable } from './StackServicesDatatable';
import { StackUpdateHistory } from './StackUpdateHistory/StackUpdateHistory';

export function ItemView() {
  return (
    <>
      <PageHeader title="Stack details" breadcrumbs="Stacks" />
      <StackDetailsContent />
    </>
  );
}

export function StackDetailsContent() {
  const {
    isExternal,
    isOrphaned,
    isOrphanedRunning,
    isRegular,
    stackName,
    stackId,
    stackType,
  } = useParams();

  const queryClient = useQueryClient();
  const stackQuery = useStack(stackId, {
    enabled: isRegular || isOrphaned,
  });

  const stack = stackQuery.data;

  useUpdateStackResourcesOnDeployment(stack);

  const resourceControl = useMemo(
    () =>
      stack?.ResourceControl
        ? new ResourceControlViewModel(stack.ResourceControl)
        : undefined,
    [stack]
  );
  const handleAccessUpdate = useCallback(
    () => queryClient.invalidateQueries(queryKeys.stack(stackId)),
    [queryClient, stackId]
  );

  useEffect(() => {
    if (
      isInvalidStackType({
        isExternal,
        isOrphaned,
        isOrphanedRunning,
        stackType,
      })
    ) {
      notifyError('Failure', undefined, 'Invalid type URL parameter.');
    }
  }, [isExternal, isOrphaned, isOrphanedRunning, stackType]);

  return (
    <>
      <StackDetails
        isExternal={isExternal}
        isOrphaned={isOrphaned}
        isOrphanedRunning={isOrphanedRunning}
        isRegular={isRegular}
        stackName={stackName}
        stack={stack}
      />
      {stack &&
        !isOrphaned &&
        (stack.Type === StackType.DockerCompose ||
          stack.Type === StackType.DockerSwarm) && (
          <StackDetailExtensionActions
            context={{
              environmentId: stack.EndpointId,
              stackId: stack.Id,
              stackName: stack.Name,
            }}
          />
        )}
      <div className="space-y-4">
        {(!isOrphaned || isOrphanedRunning) && (
          <>
            {stackType === StackType.DockerCompose && (
              <StackContainersDatatable stackName={stackName} />
            )}
            {stackType === StackType.DockerSwarm && (
              <StackServicesDatatable name={stackName} />
            )}
          </>
        )}
        {stack &&
          !isOrphaned &&
          (stack.Type === StackType.DockerCompose ||
            stack.Type === StackType.DockerSwarm) && (
            <StackUpdateHistory stackId={stack.Id} />
          )}
        {stack && !isOrphaned && (
          <AccessControlPanel
            environmentId={stack.EndpointId}
            resourceId={`${stack.EndpointId}_${stack.Name}`}
            resourceControl={resourceControl}
            resourceType={ResourceControlType.Stack}
            disableOwnershipChange={stack.ReadOnly}
            onUpdateSuccess={handleAccessUpdate}
          />
        )}
      </div>
    </>
  );
}

function isInvalidStackType({
  isExternal,
  isOrphaned,
  isOrphanedRunning,
  stackType,
}: {
  isExternal: boolean;
  isOrphaned: boolean;
  isOrphanedRunning: boolean;
  stackType: StackType | undefined;
}) {
  return (
    (isExternal || (isOrphaned && isOrphanedRunning)) &&
    (!stackType ||
      (stackType !== StackType.DockerSwarm &&
        stackType !== StackType.DockerCompose))
  );
}

function useParams() {
  /*
TODO Check:
why use stack.Name or params.stackName?
why use booleans from params instead of figuring out by name/id
why stack.EndpointID and not params.envId?
*/
  const params = useRouteParams();
  const isRegular = params.regular === 'true';
  const isExternal = params.external === 'true';
  const isOrphaned = params.orphaned === 'true';
  const isOrphanedRunning = params.orphanedRunning === 'true';
  const stackName = params.name || ('' as string);
  const id = params.id
    ? (Number.parseInt(params.id, 10) as Stack['Id'])
    : undefined;
  const type = ['1', '2', '3'].includes(params.type)
    ? (Number.parseInt(params.type, 10) as StackType)
    : undefined;

  return {
    isExternal,
    isRegular,
    isOrphaned,
    isOrphanedRunning,
    stackName,
    stackId: id,
    stackType: type,
  };
}
