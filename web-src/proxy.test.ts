import { describe, expect, it } from 'vitest';
import { NextRequest } from 'next/server';

import {
  buildContentSecurityPolicy,
  buildLoginRedirectUrl,
  HTML_CACHE_CONTROL,
  proxy,
} from './proxy';

describe('HTML_CACHE_CONTROL', () => {
  it('prevents intermediaries from rewriting streamed Next.js HTML', () => {
    expect(HTML_CACHE_CONTROL).toContain('no-store');
    expect(HTML_CACHE_CONTROL).toContain('no-transform');
  });
});

describe('proxy authentication routing', () => {
  it('allows the login page to validate and recover a stale auth cookie', () => {
    const request = new NextRequest('https://vessel.example/login', {
      headers: { cookie: 'portainer_api_key=expired-token' },
    });

    const response = proxy(request);

    expect(response.status).toBe(200);
    expect(response.headers.get('location')).toBeNull();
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

  it('sends the policy on console and login redirect responses', () => {
    const consoleResponse = proxy(
      new NextRequest('https://vessel.example/stacks', {
        headers: { cookie: 'portainer_api_key=token' },
      })
    );
    const redirectResponse = proxy(
      new NextRequest('https://vessel.example/stacks')
    );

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
