export {
  ADMIN_INIT_TIMEOUT_REASON,
  administratorExists,
  getAdministratorStatus,
  isAdminInitTimeoutError,
} from './services/auth.service';
export type { AdministratorStatus } from './services/auth.service';
export { prepareOAuthLogin } from './oauth';
export {
  getAuthenticatedUser,
  getSessionUser,
  initializeAuthentication,
  isAdministrator,
  isAuthenticated,
  isEdgeAdministrator,
  login,
  loginWithOAuth,
  logout,
  restoreSession,
} from '@/core/session';
export { authStorage } from '@/core/session';
export type {
  AuthenticatedPrincipal,
  Credentials,
  SessionResult,
} from './models';
