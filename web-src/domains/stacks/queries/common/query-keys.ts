import { StackId } from '@/domains/stacks/models/types';

export const queryKeys = {
  base: () => ['stacks'] as const,
  lists: () => [...queryKeys.base(), 'list'] as const,
  stack: (stackId?: StackId) => [...queryKeys.base(), stackId] as const,
  stackFile: (stackId?: StackId, params?: unknown) =>
    [...queryKeys.stack(stackId), 'file', params] as const,
  imageUpdateHistory: (stackId?: StackId) =>
    [...queryKeys.stack(stackId), 'image-update-history'] as const,
  secretSync: (stackId?: StackId) =>
    [...queryKeys.stack(stackId), 'secret-sync'] as const,
};
