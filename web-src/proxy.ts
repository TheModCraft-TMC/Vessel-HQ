import { type NextRequest, NextResponse } from 'next/server';
import { v4 as uuidv4 } from 'uuid';

const AUTH_COOKIE = 'portainer_api_key';
export const HTML_CACHE_CONTROL =
  'private, no-cache, no-store, max-age=0, must-revalidate, no-transform';
const OAUTH_CALLBACK_PARAMETERS = [
  'code',
  'state',
  'error',
  'error_description',
] as const;
const LOGROCKET_SCRIPT_ORIGINS = [
  'https://cdn.logrocket.io',
  'https://cdn.lr-ingest.io',
  'https://cdn.lr-in.com',
  'https://cdn.lr-in-prod.com',
  'https://cdn.lr-ingest.com',
  'https://cdn.ingest-lr.com',
  'https://cdn.lr-intake.com',
  'https://cdn.intake-lr.com',
  'https://cdn.logr-ingest.com',
  'https://cdn.lrkt-in.com',
  'https://cdn.lgrckt-in.com',
  'https://cdn.logr-in.com',
].join(' ');
const LOGROCKET_CONNECT_ORIGINS = [
  'https://*.logrocket.io',
  'https://*.lr-ingest.io',
  'https://*.logrocket.com',
  'https://*.lr-in.com',
  'https://*.lr-in-prod.com',
  'https://*.lr-ingest.com',
  'https://*.ingest-lr.com',
  'https://*.lr-intake.com',
  'https://*.intake-lr.com',
  'https://*.logr-ingest.com',
  'https://*.lrkt-in.com',
  'https://*.lgrckt-in.com',
  'https://*.logr-in.com',
].join(' ');

export function buildContentSecurityPolicy(
  nonce: string,
  development = process.env.NODE_ENV === 'development'
) {
  const developmentScriptPolicy = development ? " 'unsafe-eval'" : '';
  const logRocketScriptPolicy = development
    ? ` ${LOGROCKET_SCRIPT_ORIGINS}`
    : '';
  const logRocketConnectPolicy = development
    ? ` ${LOGROCKET_CONNECT_ORIGINS}`
    : '';

  return [
    `default-src 'self'`,
    `script-src 'self' 'nonce-${nonce}' 'strict-dynamic'${developmentScriptPolicy}${logRocketScriptPolicy}`,
    // React style attributes and runtime-injected <style> elements (editors, selects) carry no nonce
    `style-src 'self' 'unsafe-inline'`,
    // Administrators set custom logos, and templates and extensions use remote icons
    `img-src 'self' data: blob: https: http:`,
    `font-src 'self'`,
    `connect-src 'self'${logRocketConnectPolicy}`,
    ...(development
      ? [`child-src 'self' blob:`, `worker-src 'self' blob:`]
      : []),
    `object-src 'none'`,
    `base-uri 'self'`,
    `form-action 'self'`,
    `frame-ancestors 'none'`,
    `frame-src 'none'`,
  ].join('; ');
}

export function buildLoginRedirectUrl(requestUrl: string) {
  const currentUrl = new URL(requestUrl);
  const loginUrl = new URL('/login', currentUrl);
  const isOAuthCallback = ['code', 'state', 'error'].some((parameter) =>
    currentUrl.searchParams.has(parameter)
  );

  if (isOAuthCallback) {
    for (const parameter of OAUTH_CALLBACK_PARAMETERS) {
      const value = currentUrl.searchParams.get(parameter);
      if (value !== null) {
        loginUrl.searchParams.set(parameter, value);
      }
    }

    return loginUrl;
  }

  loginUrl.searchParams.set(
    'returnTo',
    `${currentUrl.pathname}${currentUrl.search}`
  );
  return loginUrl;
}

const LOGIN_PATH = '/login';
const INIT_ADMIN_PATH = '/init/admin';
// Upstream Portainer served a static timeout page; Vessel HQ shows the
// expired-setup state on the first-run page instead.
const LEGACY_TIMEOUT_PATH = '/timeout.html';
const ADMIN_CHECK_TIMEOUT_MS = 3000;

export type SetupState = 'initialized' | 'setup-required' | 'unknown';

/**
 * Asks the backend whether an administrator exists. 404 means a fresh
 * datastore, and 303 means first-run setup has timed out (the setup page
 * explains how to re-enable it). Any other answer is unknown, and routing
 * falls back to the sign-in page, which performs its own checks.
 */
export async function fetchSetupState(
  apiOrigin = process.env.PORTAINER_API_ORIGIN || 'http://localhost:9000',
  fetchImpl: typeof fetch = fetch
): Promise<SetupState> {
  try {
    const response = await fetchImpl(`${apiOrigin}/api/users/admin/check`, {
      cache: 'no-store',
      redirect: 'manual',
      signal: AbortSignal.timeout(ADMIN_CHECK_TIMEOUT_MS),
    });

    if (response.ok) {
      return 'initialized';
    }

    if (response.status === 404 || response.status === 303) {
      return 'setup-required';
    }
  } catch {
    // The backend may still be starting; the sign-in page retries in the browser.
  }

  return 'unknown';
}

/**
 * Decides where an HTML request goes before it is rendered. Returns the URL
 * to redirect to, or undefined to render the requested route.
 */
export async function resolveRedirect(
  request: NextRequest,
  getSetupState: () => Promise<SetupState> = () => fetchSetupState()
): Promise<URL | undefined> {
  const { pathname } = request.nextUrl;

  if (pathname === LEGACY_TIMEOUT_PATH) {
    return new URL(INIT_ADMIN_PATH, request.url);
  }

  if (pathname === INIT_ADMIN_PATH) {
    // Once an administrator exists, the first-run flow is closed for good.
    return (await getSetupState()) === 'initialized'
      ? new URL(LOGIN_PATH, request.url)
      : undefined;
  }

  if (request.cookies.has(AUTH_COOKIE)) {
    return undefined;
  }

  const setupState = await getSetupState();
  if (setupState === 'setup-required') {
    return new URL(INIT_ADMIN_PATH, request.url);
  }

  return pathname === LOGIN_PATH
    ? undefined
    : buildLoginRedirectUrl(request.url);
}

export async function proxy(request: NextRequest) {
  const nonce = Buffer.from(uuidv4()).toString('base64');
  const contentSecurityPolicy = buildContentSecurityPolicy(nonce);
  const requestHeaders = new Headers(request.headers);
  requestHeaders.set('x-nonce', nonce);
  requestHeaders.set('Content-Security-Policy', contentSecurityPolicy);

  const redirectUrl = await resolveRedirect(request);
  if (redirectUrl) {
    const response = NextResponse.redirect(redirectUrl);
    response.headers.set('Content-Security-Policy', contentSecurityPolicy);
    response.headers.set('Cache-Control', HTML_CACHE_CONTROL);
    return response;
  }

  const response = NextResponse.next({
    request: {
      headers: requestHeaders,
    },
  });
  response.headers.set('Content-Security-Policy', contentSecurityPolicy);
  response.headers.set('Cache-Control', HTML_CACHE_CONTROL);

  return response;
}

export const config = {
  matcher: ['/((?!api|images|_next/static|_next/image|favicon.ico).*)'],
};
