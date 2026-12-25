import { userAdminCheck } from '@api/sdk.gen';

/**
 * Reason the backend sends (in the `redirect-reason` header of a 303 response)
 * once first-run administrator setup has been disabled because no
 * administrator was created within the startup window.
 */
export const ADMIN_INIT_TIMEOUT_REASON = 'AdminInitTimeout';

export type AdministratorStatus = 'exists' | 'missing' | 'setup-timed-out';

type ErrorWithResponse = {
  status?: number;
  response?: {
    status?: number;
    headers?: Record<string, unknown> & { get?(name: string): unknown };
  };
};

export function isAdminInitTimeoutError(error: unknown) {
  if (!error || typeof error !== 'object') {
    return false;
  }

  const { status, response } = error as ErrorWithResponse;
  if ((response?.status ?? status) !== 303) {
    return false;
  }

  const headers = response?.headers;
  const reason =
    typeof headers?.get === 'function'
      ? headers.get('redirect-reason')
      : headers?.['redirect-reason'];
  return reason === ADMIN_INIT_TIMEOUT_REASON;
}

export async function getAdministratorStatus(): Promise<AdministratorStatus> {
  const result = await userAdminCheck({ throwOnError: false });

  if ('error' in result && result.error !== undefined) {
    if (result.response?.status === 404) {
      return 'missing';
    }

    if (isAdminInitTimeoutError(result)) {
      return 'setup-timed-out';
    }

    throw result;
  }

  return 'exists';
}

export async function administratorExists() {
  return (await getAdministratorStatus()) === 'exists';
}
