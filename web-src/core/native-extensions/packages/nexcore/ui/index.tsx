'use client';
import type { NativeExtensionPageProps } from '@/core/native-extensions/sdk';

import { RepositoriesPage } from './RepositoriesPage';
import { StacksPage } from './StacksPage';

/**
 * Both App Delivery pages render this export; the host passes the slot ID.
 * `repositories` manages build targets, every other slot shows the stacks.
 */
export default function NexCorePage({
  compose,
  slot,
}: NativeExtensionPageProps) {
  return slot === 'repositories' ? (
    <RepositoriesPage compose={compose} />
  ) : (
    <StacksPage compose={compose} />
  );
}
