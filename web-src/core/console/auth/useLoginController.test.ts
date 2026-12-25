import { act, renderHook, waitFor } from '@testing-library/react';
import type { FormEvent } from 'react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { getPublicSettings, getReturnUrl, storeReturnUrl } from '@/core/auth';
import {
  authStorage,
  getAdministratorStatus,
  initializeAuthentication,
  login,
  logout,
  prepareOAuthLogin,
} from '@/domains/auth';

import { useLoginController } from './useLoginController';

const routerPush = vi.hoisted(() => vi.fn());

vi.mock('next/navigation', () => ({
  usePathname: () => '/login',
  useRouter: () => ({ push: routerPush }),
}));

vi.mock('@/core/auth', async () => {
  const { isSameDocumentUrl } = await import('@/shared/helpers/url-utils');
  return {
    cleanReturnUrl: vi.fn(),
    getAppState: () => ({ application: { logo: '/logo.svg' } }),
    getEnvironments: vi.fn().mockResolvedValue({ value: [{ Id: 1 }] }),
    getPublicSettings: vi.fn(),
    getReturnUrl: vi.fn(),
    initializeAppState: vi.fn(),
    isSameDocumentUrl,
    isValidReturnUrl: () => true,
    notifyError: vi.fn(),
    storeReturnUrl: vi.fn(),
  };
});

vi.mock('@/core/query', () => ({
  clearQueryCache: vi.fn(),
  queryClient: {},
}));

vi.mock('@/domains/auth', () => ({
  getAdministratorStatus: vi.fn().mockResolvedValue('exists'),
  authStorage: {
    getLoginState: () => '',
    setLoginState: vi.fn(),
    getLogoutReason: () => sessionStorage.getItem('test-logout-reason') ?? '',
    setLogoutReason: (reason: string) =>
      sessionStorage.setItem('test-logout-reason', reason),
    clearLogoutReason: () => sessionStorage.removeItem('test-logout-reason'),
  },
  getAuthenticatedUser: () => undefined,
  initializeAuthentication: vi.fn().mockResolvedValue(false),
  isAdministrator: () => false,
  isAuthenticated: () => false,
  login: vi.fn().mockResolvedValue(undefined),
  logout: vi.fn().mockResolvedValue(undefined),
  prepareOAuthLogin: vi.fn(),
}));

describe('login logout and error links', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    sessionStorage.clear();
    vi.mocked(getPublicSettings).mockResolvedValue({
      AuthenticationMethod: 1,
      OAuthLoginURI: '',
    } as Awaited<ReturnType<typeof getPublicSettings>>);
  });

  it.each([
    ['/login?logout&returnTo=%2Fhome', ''],
    ['/login?error=Session%20expired&returnTo=%2Fhome', 'Session expired'],
  ])('consumes %s and leaves the login form usable', async (url, reason) => {
    window.history.replaceState(null, '', url);

    const { result } = renderHook(useLoginController);

    await waitFor(() =>
      expect(result.current.formProps.loginInProgress).toBe(false)
    );
    expect(window.location.pathname).toBe('/login');
    expect(window.location.search).toBe('');
    expect(logout).toHaveBeenCalledOnce();
    expect(initializeAuthentication).not.toHaveBeenCalled();
    expect(storeReturnUrl).toHaveBeenCalledWith('/home');
    expect(result.current.formProps.authenticationError).toBe(reason);
  });

  it('creates a fresh OAuth login state after clearing the session', async () => {
    window.history.replaceState(null, '', '/login?logout');
    const authorizationUri = 'https://identity.example/authorize';
    vi.mocked(getPublicSettings).mockResolvedValue({
      AuthenticationMethod: 3,
      OAuthLoginURI: authorizationUri,
    } as Awaited<ReturnType<typeof getPublicSettings>>);
    vi.mocked(prepareOAuthLogin).mockReturnValue({
      kind: 'login',
      loginUri: `${authorizationUri}?state=new-state`,
      state: 'new-state',
    });

    const { result } = renderHook(useLoginController);

    await waitFor(() =>
      expect(result.current.formProps.loginInProgress).toBe(false)
    );
    expect(logout).toHaveBeenCalledBefore(vi.mocked(authStorage.setLoginState));
    expect(authStorage.setLoginState).toHaveBeenCalledWith('new-state');
    expect(initializeAuthentication).not.toHaveBeenCalled();
    expect(result.current.formProps.oAuthLoginUri).toBe(
      `${authorizationUri}?state=new-state`
    );
  });

  it('falls back to the home route when the return URL only changes the hash', async () => {
    window.history.replaceState(null, '', '/login');
    vi.mocked(getReturnUrl).mockReturnValue('/login#settings');

    const { result } = renderHook(useLoginController);
    await waitFor(() =>
      expect(result.current.formProps.loginInProgress).toBe(false)
    );

    await act(async () => {
      await result.current.formProps.onSubmit({
        preventDefault: vi.fn(),
      } as unknown as FormEvent<HTMLFormElement>);
    });

    expect(login).toHaveBeenCalledOnce();
    expect(routerPush).toHaveBeenCalledWith('/');
    expect(window.location.pathname).toBe('/login');
  });

  it.each(['missing', 'setup-timed-out'] as const)(
    'sends an instance whose administrator status is %s to first-run setup',
    async (status) => {
      window.history.replaceState(null, '', '/login');
      vi.mocked(getAdministratorStatus).mockResolvedValueOnce(status);

      renderHook(useLoginController);

      await waitFor(() =>
        expect(routerPush).toHaveBeenCalledWith('/init/admin')
      );
    }
  );

  it('shows the sign-in form once an administrator exists', async () => {
    window.history.replaceState(null, '', '/login');

    const { result } = renderHook(useLoginController);

    await waitFor(() =>
      expect(result.current.formProps.loginInProgress).toBe(false)
    );
    expect(routerPush).not.toHaveBeenCalled();
  });
});
