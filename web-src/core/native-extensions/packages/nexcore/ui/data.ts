'use client';
import { useCallback, useEffect, useState } from 'react';

import type {
  NativeExtensionCompose,
  OwnedStacks,
  StackLabels,
} from '@/core/native-extensions/sdk';

import { LABEL_PREFIX, parseConfigLabel, type StackConfig } from './compose';

export type OwnedStack = OwnedStacks['stacks'][number];

export interface StackRow {
  stack: OwnedStack;
  workloads?: StackLabels['workloads'];
  config?: StackConfig;
  error?: string;
}

/** Docker Compose stacks have type 2 in Vessel. */
const COMPOSE_STACK_TYPE = 2;

/** Vessel's own page for a stack. */
export function stackHref(stack: OwnedStack) {
  const query = new URLSearchParams({
    id: String(stack.id),
    type: String(COMPOSE_STACK_TYPE),
    regular: 'true',
  });
  return `/${stack.environmentId}/docker/stacks/${encodeURIComponent(stack.name)}?${query}`;
}

/** The environment's name, or its ID when the host did not return one. */
export function environmentName(owned: OwnedStacks | undefined, id: number) {
  const name = owned?.environments?.find((item) => item.id === id)?.name;
  return name ? `${name} (${id})` : `Environment ${id}`;
}

/** Host operation errors carry only the HTTP status, never request or response data. */
export function errorStatus(error: unknown) {
  return typeof error === 'object' &&
    error !== null &&
    'status' in error &&
    typeof error.status === 'number'
    ? error.status
    : undefined;
}

export function deployError(error: unknown, publishesPorts: boolean) {
  switch (errorStatus(error)) {
    case 400:
      return 'Vessel refused the file or a variable. Check the values (no quotes, $, # or backslashes) and try again.';
    case 403:
      return publishesPorts
        ? 'Not allowed. The approval may not cover this environment or publishing ports. Clear the port fields or ask for an approval with publishPorts.'
        : 'Not allowed. The approval may not cover this environment, or the stack was not created by this extension.';
    case 409:
      return 'Conflict: the name, a volume or a network is already in use, the stack changed, or a deployment is running. Reload and try again.';
    case 429:
      return 'Too many deployments in the last minute. Wait a moment and try again.';
    default:
      return error instanceof Error ? error.message : 'Deployment failed.';
  }
}

/** Loads the stacks this extension created with their NexCore labels. */
export function useNexCoreStacks(compose: NativeExtensionCompose | undefined) {
  const [owned, setOwned] = useState<OwnedStacks>();
  const [rows, setRows] = useState<StackRow[]>([]);
  const [loaded, setLoaded] = useState(false);
  const [error, setError] = useState('');
  const [attempt, setAttempt] = useState(0);

  const load = useCallback(async () => {
    if (!compose) return;
    const result = await compose.ownedStacks();
    const next = await Promise.all(
      result.stacks.map(async (stack): Promise<StackRow> => {
        try {
          const labels = await compose.readLabels({
            environmentId: stack.environmentId,
            stackId: stack.id,
          });
          const config = labels.workloads
            .map((w) => parseConfigLabel(w.labels[`${LABEL_PREFIX}config`]))
            .find(Boolean);
          return { stack, workloads: labels.workloads, config };
        } catch (cause) {
          return {
            stack,
            error:
              cause instanceof Error ? cause.message : 'Unable to read labels.',
          };
        }
      })
    );
    setOwned(result);
    setRows(next);
    setError('');
    setLoaded(true);
  }, [compose]);

  useEffect(() => {
    let disposed = false;
    load().catch((cause: unknown) => {
      if (!disposed)
        setError(
          cause instanceof Error ? cause.message : 'Unable to load stacks.'
        );
    });
    return () => {
      disposed = true;
    };
  }, [load, attempt]);

  const reload = useCallback(() => setAttempt((value) => value + 1), []);
  return { owned, rows, loaded, error, reload };
}
