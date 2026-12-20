import { capitalize } from 'lodash';
import { GitMerge } from 'lucide-react';
import { useRouter } from 'next/navigation';

import { Stack, StackType } from '@/domains/stacks/models/types';
import { Authorized } from '@/core/session/useUser';
import { useUpdateGitStack } from '@/domains/gitops';
import {
  notifyError,
  notifySuccess,
} from '@/ui/components/toast/notifications';
import { confirmStackUpdate } from '@/domains/stacks/components/common/confirm-stack-update';
import { pinNotice } from '@/domains/stacks/components/common/imagePins';
import { Button } from '@/ui/components/buttons';
import { Icon } from '@/ui/components/icons/Icon';

export function GitPullButton({ stack }: { stack: Stack }) {
  const router = useRouter();
  const mutation = useUpdateGitStack(stack.Id, stack.EndpointId);

  return (
    <Authorized authorizations="PortainerStackUpdate">
      <Button
        type="button"
        size="small"
        color="light"
        className="ml-0!"
        disabled={mutation.isLoading}
        onClick={handleClick}
        data-cy="git-pull-button"
      >
        <Icon icon={GitMerge} className="mr-1" />
        Pull and redeploy
      </Button>
    </Authorized>
  );

  async function handleClick() {
    const stackLabel =
      stack.Type === StackType.Kubernetes ? 'application' : 'stack';
    // Pinned services keep their digest whatever the repository's files say
    const pinNotices = Object.entries(stack.ImagePins ?? {})
      .sort(([a], [b]) => a.localeCompare(b))
      .map(([service, pin]) => ` ${pinNotice(service, pin)}.`)
      .join('');
    const result = await confirmStackUpdate(
      `Pulling from git will override any local changes to this ${stackLabel} and may cause a service interruption.${pinNotices} Do you wish to continue?`,
      false
    );
    if (!result) {
      return;
    }

    mutation.mutate(
      {
        RepullImageAndRedeploy: result.repullImageAndRedeploy,
        Env: stack.Env || [],
        Prune: stack.Option?.Prune,
      },
      {
        onSuccess: () => {
          notifySuccess(
            'Success',
            `${capitalize(stackLabel)} successfully pulled and redeployed`
          );
          router.refresh();
        },
        onError: (err) => {
          notifyError('Failure', err, 'Unable to pull and redeploy');
        },
      }
    );
  }
}
