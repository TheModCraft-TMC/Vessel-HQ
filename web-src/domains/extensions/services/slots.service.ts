import axios, { isAxiosError, parseAxiosError } from '@/shared/http';

export interface ExtensionSlotRegistration {
  updatedAt?: number;
  id: number;
  revision: number;
  manifest: {
    id: string;
    name: string;
    packageDigest: string;
    ui: { entry: string; slots: { id: string; title: string; slot: string }[] };
  };
}

export async function getExtensionSlots(
  environmentId: number,
  stackId: number
) {
  try {
    return (
      await axios.get<ExtensionSlotRegistration[]>('/native-extensions/slots', {
        timeout: 10_000,
        params: { environmentId, stackId },
      })
    ).data;
  } catch (error) {
    throw parseAxiosError(error, 'Unable to check extension availability');
  }
}

export async function invokeStackExtension<T>(
  registrationId: number,
  operation:
    | 'stacks.network.read'
    | 'stacks.traffic.read'
    | 'stacks.delivery.read'
    | 'stacks.gitops.sync'
    | 'stacks.images.read'
    | 'stacks.images.update'
    | 'stacks.images.configure'
    | 'stacks.labels.read',
  input: {
    environmentId: number;
    stackId: number;
    version?: string;
    automation?: {
      version: number;
      enabled: boolean;
      mode: 'monitor-only' | 'automatic';
      intervalMinutes: number;
      /** Write-only webhook target. Omit to keep the stored one, `''` removes it. */
      notifyWebhookUrl?: string;
    };
  },
  binding: { revision: number; packageDigest: string }
) {
  try {
    return (
      await axios.post<T>(`/native-extensions/${registrationId}/invoke`, {
        operation,
        environmentId: input.environmentId,
        stackId: input.stackId,
        ...(input.version ? { version: input.version } : {}),
        ...(input.automation ? { automation: input.automation } : {}),
        revision: binding.revision,
        packageDigest: binding.packageDigest,
      })
    ).data;
  } catch (error) {
    // Transport errors can retain request data; return a fixed diagnostic
    // that carries only the HTTP status.
    throw operationError(
      isAxiosError(error) ? error.response?.status : undefined
    );
  }
}

export type ExtensionComposeOperation =
  | 'stacks.compose.owned'
  | 'stacks.compose.validate'
  | 'stacks.compose.deploy'
  | 'stacks.labels.read';

/**
 * Compose and label host operations. Variable values are sent only for the
 * request in flight and are never cached.
 */
export async function invokeExtensionCompose<T>(
  registrationId: number,
  operation: ExtensionComposeOperation,
  input: {
    environmentId?: number;
    stackId?: number;
    version?: string;
    compose?: {
      name: string;
      stackFileContent: string;
      env: { name: string; value?: string }[];
    };
  },
  binding: { revision: number; packageDigest: string }
) {
  try {
    return (
      await axios.post<T>(`/native-extensions/${registrationId}/invoke`, {
        operation,
        ...(input.environmentId ? { environmentId: input.environmentId } : {}),
        ...(input.stackId ? { stackId: input.stackId } : {}),
        ...(input.version ? { version: input.version } : {}),
        ...(input.compose ? { compose: input.compose } : {}),
        revision: binding.revision,
        packageDigest: binding.packageDigest,
      })
    ).data;
  } catch (error) {
    // Only the host's own refusal message is shown. It names keys, never values.
    const status = isAxiosError(error) ? error.response?.status : undefined;
    const data = isAxiosError(error) ? error.response?.data : undefined;
    const message =
      data && typeof data === 'object' && 'message' in data
        ? String((data as { message: unknown }).message).slice(0, 400)
        : undefined;
    throw Object.assign(
      new Error(
        message ||
          'Extension operation failed. Refresh status and check the current grants before retrying.'
      ),
      { status }
    );
  }
}

/** One user-started, bounded session. Closing the drawer aborts its HTTP stream. */
export async function watchStackTraffic<T>(
  registrationId: number,
  input: {
    environmentId: number;
    stackId: number;
    version?: string;
    automation?: {
      version: number;
      enabled: boolean;
      mode: 'monitor-only' | 'automatic';
      intervalMinutes: number;
      /** Write-only webhook target. Omit to keep the stored one, `''` removes it. */
      notifyWebhookUrl?: string;
    };
  },
  binding: { revision: number; packageDigest: string },
  onSnapshot: (snapshot: T) => void,
  signal: AbortSignal
): Promise<void> {
  const response = await fetch(
    `/api/native-extensions/${registrationId}/traffic-stream`,
    {
      method: 'POST',
      credentials: 'same-origin',
      signal,
      headers: {
        'Content-Type': 'application/json',
        Accept: 'text/event-stream',
      },
      body: JSON.stringify({
        operation: 'stacks.traffic.read',
        environmentId: input.environmentId,
        stackId: input.stackId,
        ...(input.version ? { version: input.version } : {}),
        ...(input.automation ? { automation: input.automation } : {}),
        revision: binding.revision,
        packageDigest: binding.packageDigest,
      }),
    }
  );
  if (!response.ok || !response.body)
    throw new Error(
      `Live traffic unavailable (${response.status}). Check the stack traffic grant.`
    );
  const reader = response.body.getReader();
  const decoder = new TextDecoder();
  let pending = '';
  try {
    while (!signal.aborted) {
      const part = await reader.read();
      if (part.done) return;
      pending += decoder
        .decode(part.value, { stream: true })
        .replace(/\r\n/g, '\n');
      if (pending.length > 512 * 1024)
        throw new Error('Live traffic response exceeds its limit.');
      let boundary = pending.indexOf('\n\n');
      while (boundary >= 0) {
        const frame = pending.slice(0, boundary);
        pending = pending.slice(boundary + 2);
        const event = frame
          .split('\n')
          .find((line) => line.startsWith('event:'))
          ?.slice(6)
          .trim();
        const data = frame
          .split('\n')
          .filter((line) => line.startsWith('data:'))
          .map((line) => line.slice(5).trimStart())
          .join('\n');
        if (event === 'snapshot') onSnapshot(JSON.parse(data) as T);
        if (event === 'error')
          throw new Error(
            'Live traffic stopped: access changed or the Docker read failed.'
          );
        if (event === 'end') return;
        boundary = pending.indexOf('\n\n');
      }
    }
  } finally {
    await reader.cancel().catch(() => undefined);
    reader.releaseLock();
  }
}

function operationError(status?: number) {
  return Object.assign(
    new Error(
      'Extension operation failed. Refresh status and check the current grants before retrying.'
    ),
    { status }
  );
}
