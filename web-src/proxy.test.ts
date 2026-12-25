import { describe, expect, it, vi } from 'vitest';
import { NextRequest } from 'next/server';

import {
  buildContentSecurityPolicy,
  buildLoginRedirectUrl,
  fetchSetupState,
  HTML_CACHE_CONTROL,
  proxy,
  resolveRedirect,
  type SetupState,
} from './proxy';

describe('HTML_CACHE_CONTROL', () => {
  it('prevents intermediaries from rewriting streamed Next.js HTML', () => {
    expect(HTML_CACHE_CONTROL).toContain('no-store');
    expect(HTML_CACHE_CONTROL).toContain('no-transform');
  });
});

describe('proxy authentication routing', () => {
  it('allows the login page to validate and recover a stale auth cookie', async () => {
    const request = new NextRequest('https://vessel.example/login', {
      headers: { cookie: 'portainer_api_key=expired-token' },
    });

    const response = await proxy(request);

    expect(response.status).toBe(200);
    expect(response.headers.get('location')).toBeNull();
  });
});

describe('first-run setup routing', () => {
  function request(path: string, cookie?: string) {
    return new NextRequest(`https://vessel.example${path}`, {
      headers: cookie ? { cookie } : {},
    });
  }

  function state(value: SetupState) {
    return vi.fn<() => Promise<SetupState>>().mockResolvedValue(value);
  }

  it.each(['/', '/login', '/settings', '/environments/new?x=1'])(
    'sends %s to first-run setup on a fresh datastore',
    async (path) => {
      const redirect = await resolveRedirect(
        request(path),
        state('setup-required')
      );

      expect(redirect?.pathname).toBe('/init/admin');
    }
  );

  it('renders first-run setup while no administrator exists', async () => {
    expect(
      await resolveRedirect(request('/init/admin'), state('setup-required'))
    ).toBeUndefined();
  });

  it.each([undefined, 'portainer_api_key=token'])(
    'closes first-run setup once an administrator exists (cookie: %s)',
    async (cookie) => {
      const redirect = await resolveRedirect(
        request('/init/admin', cookie),
        state('initialized')
      );

      expect(redirect?.pathname).toBe('/login');
    }
  );

  it('sends signed-out users of an initialized instance to sign-in', async () => {
    const redirect = await resolveRedirect(
      request('/settings'),
      state('initialized')
    );

    expect(redirect?.pathname).toBe('/login');
    expect(redirect?.searchParams.get('returnTo')).toBe('/settings');
    expect(
      await resolveRedirect(request('/login'), state('initialized'))
    ).toBeUndefined();
  });

  it('falls back to sign-in when the backend cannot be asked', async () => {
    const redirect = await resolveRedirect(request('/'), state('unknown'));

    expect(redirect?.pathname).toBe('/login');
    expect(
      await resolveRedirect(request('/login'), state('unknown'))
    ).toBeUndefined();
  });

  it('does not ask the backend for authenticated console routes', async () => {
    const getSetupState = state('setup-required');

    expect(
      await resolveRedirect(
        request('/settings', 'portainer_api_key=token'),
        getSetupState
      )
    ).toBeUndefined();
    expect(getSetupState).not.toHaveBeenCalled();
  });

  it('replaces the upstream static timeout page with the setup page', async () => {
    const redirect = await resolveRedirect(
      request('/timeout.html'),
      state('initialized')
    );

    expect(redirect?.pathname).toBe('/init/admin');
  });
});

describe('fetchSetupState', () => {
  function respond(status: number) {
    return vi
      .fn<typeof fetch>()
      .mockResolvedValue(new Response(null, { status }));
  }

  it('asks the backend admin check endpoint', async () => {
    const fetchImpl = respond(204);

    await expect(
      fetchSetupState('http://backend:9000', fetchImpl)
    ).resolves.toBe('initialized');
    expect(fetchImpl).toHaveBeenCalledWith(
      'http://backend:9000/api/users/admin/check',
      expect.objectContaining({ cache: 'no-store', redirect: 'manual' })
    );
  });

  it.each([
    [404, 'setup-required'],
    [303, 'setup-required'],
    [500, 'unknown'],
  ] as const)('maps status %i to %s', async (status, expected) => {
    await expect(
      fetchSetupState('http://backend:9000', respond(status))
    ).resolves.toBe(expected);
  });

  it('reports unknown when the backend is unreachable', async () => {
    const fetchImpl = vi
      .fn<typeof fetch>()
      .mockRejectedValue(new TypeError('fetch failed'));

    await expect(
      fetchSetupState('http://backend:9000', fetchImpl)
    ).resolves.toBe('unknown');
  });
});

function parseDirectives(policy: string) {
  return new Map(
    policy.split('; ').map((directive) => {
      const [name, ...sources] = directive.split(' ');
      return [name, sources];
    })
  );
}

describe('buildContentSecurityPolicy', () => {
  it('keeps the production script policy nonce-only', () => {
    const policy = buildContentSecurityPolicy('test-nonce', false);

    expect(parseDirectives(policy).get('script-src')).toEqual([
      "'self'",
      "'nonce-test-nonce'",
      "'strict-dynamic'",
    ]);
    expect(policy).not.toContain("'unsafe-eval'");
    expect(policy).not.toContain('logrocket');
    expect(policy).not.toContain('lr-ingest');
    expect(policy).toContain("object-src 'none'");
    expect(policy).toContain("frame-ancestors 'none'");
    expect(policy).toContain("base-uri 'self'");
    expect(policy).toContain("form-action 'self'");
  });

  it('allows no third-party script, connect or frame origins', () => {
    const policy = buildContentSecurityPolicy('test-nonce', false);

    expect(policy).not.toContain('hsforms');
    expect(policy).not.toContain('recaptcha');
    expect(policy).not.toContain('cloudflareinsights');
    expect(policy).toContain("connect-src 'self'");
    expect(policy).toContain("frame-src 'none'");
  });

  it.each([false, true])(
    'restricts unlisted resource types to the console origin (development: %s)',
    (development) => {
      const directives = parseDirectives(
        buildContentSecurityPolicy('test-nonce', development)
      );

      expect(directives.get('default-src')).toEqual(["'self'"]);
      expect(directives.get('font-src')).toEqual(["'self'"]);
      expect(directives.get('style-src')).toEqual([
        "'self'",
        "'unsafe-inline'",
      ]);
      expect(directives.get('img-src')).toEqual([
        "'self'",
        'data:',
        'blob:',
        'https:',
        'http:',
      ]);
    }
  );

  it('sends the policy on console and login redirect responses', async () => {
    vi.stubGlobal(
      'fetch',
      vi
        .fn<typeof fetch>()
        .mockResolvedValue(new Response(null, { status: 204 }))
    );
    const consoleResponse = await proxy(
      new NextRequest('https://vessel.example/stacks', {
        headers: { cookie: 'portainer_api_key=token' },
      })
    );
    const redirectResponse = await proxy(
      new NextRequest('https://vessel.example/stacks')
    );
    vi.unstubAllGlobals();

    expect(redirectResponse.headers.get('location')).toContain('/login');

    for (const response of [consoleResponse, redirectResponse]) {
      const directives = parseDirectives(
        response.headers.get('Content-Security-Policy') ?? ''
      );
      expect(directives.get('default-src')).toEqual(["'self'"]);
      expect(directives.get('object-src')).toEqual(["'none'"]);
    }
  });

  it('allows the Next.js evaluation runtime only in development', () => {
    const policy = buildContentSecurityPolicy('test-nonce', true);

    expect(policy).toContain("'unsafe-eval'");
    expect(policy).toContain('https://cdn.logrocket.io');
    expect(policy).toContain('https://*.lr-ingest.io');
    expect(policy).toContain("worker-src 'self' blob:");
  });
});

describe('buildLoginRedirectUrl', () => {
  it('preserves OAuth callback parameters at the login route', () => {
    const redirect = buildLoginRedirectUrl(
      'https://vessel.example/?code=authorization-code&state=expected-state'
    );

    expect(redirect.pathname).toBe('/login');
    expect(redirect.searchParams.get('code')).toBe('authorization-code');
    expect(redirect.searchParams.get('state')).toBe('expected-state');
    expect(redirect.searchParams.has('returnTo')).toBe(false);
  });

  it('preserves OAuth provider errors at the login route', () => {
    const redirect = buildLoginRedirectUrl(
      'https://vessel.example/?error=access_denied&error_description=Login%20cancelled&state=expected-state'
    );

    expect(redirect.pathname).toBe('/login');
    expect(redirect.searchParams.get('error')).toBe('access_denied');
    expect(redirect.searchParams.get('error_description')).toBe(
      'Login cancelled'
    );
    expect(redirect.searchParams.get('state')).toBe('expected-state');
  });

  it('keeps the original destination for ordinary unauthenticated visits', () => {
    const redirect = buildLoginRedirectUrl(
      'https://vessel.example/environments/4?tab=stacks'
    );

    expect(redirect.pathname).toBe('/login');
    expect(redirect.searchParams.get('returnTo')).toBe(
      '/environments/4?tab=stacks'
    );
  });
});
