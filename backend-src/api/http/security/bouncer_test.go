package security

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/apikey"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/datastore"
	httperrors "github.com/portainer/portainer/api/http/errors"
	"github.com/portainer/portainer/api/internal/testhelpers"
	"github.com/portainer/portainer/api/jwt"

	gojwt "github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testHandler200 is a simple handler which returns HTTP status 200 OK
var testHandler200 = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})

func TestMutationNotificationsForReadOnlyPOST(t *testing.T) {
	for _, test := range []struct {
		name              string
		readOnly          bool
		nested            bool
		status            int
		wantNotifications int
	}{
		{name: "POST query", readOnly: true, status: http.StatusOK},
		{name: "nested POST query", readOnly: true, nested: true, status: http.StatusOK},
		{name: "successful write", status: http.StatusCreated, wantNotifications: 1},
		{name: "nested successful write", nested: true, status: http.StatusCreated, wantNotifications: 1},
		{name: "failed write", status: http.StatusBadRequest},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, store := datastore.MustNewTestStore(t, true, true)
			user := &portainer.User{Username: "admin", Role: portainer.AdministratorRole}
			require.NoError(t, store.User().Create(user))
			notifications := 0
			bouncer := &RequestBouncer{dataStore: store, publishMutation: func() { notifications++ }}
			var handler http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ctx, err := RetrieveRestrictedRequestContext(r)
				require.NoError(t, err)
				require.Equal(t, user.ID, ctx.UserID)
				w.WriteHeader(test.status)
			})
			if test.readOnly {
				handler = ReadOnlyOperation(handler)
			}
			if test.nested {
				handler = bouncer.mwUpgradeToRestrictedRequest(handler)
			}
			handler = bouncer.mwUpgradeToRestrictedRequest(handler)
			r := httptest.NewRequest(http.MethodPost, "/test", nil)
			r = r.WithContext(StoreTokenData(r, &portainer.TokenData{ID: user.ID, Role: user.Role}))
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, r)
			require.Equal(t, test.status, response.Code)
			require.Equal(t, test.wantNotifications, notifications)
		})
	}
}

func TestIsMutationRequest(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		method   string
		path     string
		expected bool
	}{
		{name: "get", method: http.MethodGet, path: "/endpoints/1/docker/containers/json", expected: false},
		{name: "container update", method: http.MethodPost, path: "/endpoints/1/docker/containers/abc/restart", expected: true},
		{name: "self subject access review", method: http.MethodPost, path: "/endpoints/1/kubernetes/apis/authorization.k8s.io/v1/selfsubjectaccessreviews", expected: false},
		{name: "activity query", method: http.MethodPost, path: "/useractivity/query", expected: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(test.method, test.path, nil)
			assert.Equal(t, test.expected, isMutationRequest(request))
		})
	}
}

func TestStatusCapturingResponseWriterWasSuccessful(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		statusCode int
		expected   bool
	}{
		{name: "implicit success", expected: true},
		{name: "created", statusCode: http.StatusCreated, expected: true},
		{name: "redirect", statusCode: http.StatusTemporaryRedirect, expected: true},
		{name: "client failure", statusCode: http.StatusBadRequest, expected: false},
		{name: "server failure", statusCode: http.StatusInternalServerError, expected: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			writer := &statusCapturingResponseWriter{
				ResponseWriter: httptest.NewRecorder(),
				statusCode:     test.statusCode,
			}
			assert.Equal(t, test.expected, writer.wasSuccessful())
		})
	}
}

func tokenLookupSucceed(dataStore dataservices.DataStore, jwtService portainer.JWTService) tokenLookup {
	return func(r *http.Request) (*portainer.ScopedTokenData, error) {
		uid := portainer.UserID(1)
		if err := dataStore.User().Create(&portainer.User{ID: uid}); err != nil {
			return nil, err
		}

		_, _, err := jwtService.GenerateToken(&portainer.TokenData{ID: uid})

		return &portainer.ScopedTokenData{
			TokenData: &portainer.TokenData{ID: 1},
			Scope:     portainer.DefaultTokenScope,
		}, err
	}
}

func tokenLookupFail(r *http.Request) (*portainer.ScopedTokenData, error) {
	return nil, ErrInvalidKey
}

func tokenLookupEmpty(r *http.Request) (*portainer.ScopedTokenData, error) {
	return nil, nil
}

func Test_mwAuthenticateFirst(t *testing.T) {
	t.Parallel()
	_, store := datastore.MustNewTestStore(t, true, true)

	jwtService, err := jwt.NewService("1h", store)
	require.NoError(t, err, "failed to create a copy of service")

	apiKeyService := apikey.NewAPIKeyService(nil, nil)

	bouncer := NewRequestBouncer(t.Context(), store, jwtService, apiKeyService)

	tests := []struct {
		name                   string
		verificationMiddlwares []tokenLookup
		wantStatusCode         int
	}{
		{
			name:                   "mwAuthenticateFirst middleware passes with no middleware",
			verificationMiddlwares: nil,
			wantStatusCode:         http.StatusUnauthorized,
		},
		{
			name: "mwAuthenticateFirst middleware succeeds with passing middleware",
			verificationMiddlwares: []tokenLookup{
				tokenLookupSucceed(store, jwtService),
			},
			wantStatusCode: http.StatusOK,
		},
		{
			name: "mwAuthenticateFirst fails with failing middleware",
			verificationMiddlwares: []tokenLookup{
				tokenLookupFail,
			},
			wantStatusCode: http.StatusUnauthorized,
		},
		{
			name: "mwAuthenticateFirst succeeds if first middleware successfully handles request",
			verificationMiddlwares: []tokenLookup{
				tokenLookupSucceed(store, jwtService),
				tokenLookupFail,
			},
			wantStatusCode: http.StatusOK,
		},
		{
			name: "mwAuthenticateFirst fails if first middleware fails",
			verificationMiddlwares: []tokenLookup{
				tokenLookupFail,
				tokenLookupSucceed(store, jwtService),
			},
			wantStatusCode: http.StatusUnauthorized,
		},
		{
			name: "mwAuthenticateFirst fails if first middleware has no token, but second middleware fails",
			verificationMiddlwares: []tokenLookup{
				tokenLookupEmpty,
				tokenLookupFail,

				tokenLookupSucceed(store, jwtService),
			},
			wantStatusCode: http.StatusUnauthorized,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			is := assert.New(t)
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			rr := httptest.NewRecorder()

			h := bouncer.mwAuthenticateFirst(tt.verificationMiddlwares, testHandler200, sessionTokenScopes)
			h.ServeHTTP(rr, req)

			is.Equal(tt.wantStatusCode, rr.Code, "Status should be %d", tt.wantStatusCode)
		})
	}
}

func TestRecordActivityDoesNotCaptureRequestBody(t *testing.T) {
	t.Parallel()
	_, store := datastore.MustNewTestStore(t, false, true)
	bouncer := &RequestBouncer{dataStore: store}
	request := httptest.NewRequest(http.MethodPost, "/stacks", strings.NewReader(`{"Password":"secret"}`))

	bouncer.recordActivity(request, &RestrictedRequestContext{User: &portainer.User{Username: "admin"}})

	entries, err := store.ActivityLog().ReadAll()
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, "admin", entries[0].Username)
	require.NotContains(t, entries[0].Payload, "secret")
}

func Test_extractKeyFromCookie(t *testing.T) {
	t.Parallel()
	is := assert.New(t)

	tt := []struct {
		name     string
		token    string
		succeeds bool
	}{
		{
			name:     "missing cookie",
			token:    "",
			succeeds: false,
		},

		{
			name:     "valid cookie",
			token:    "abc",
			succeeds: true,
		},
	}

	for _, test := range tt {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		if test.token != "" {
			testhelpers.AddTestSecurityCookie(req, test.token)
		}

		apiKey, err := extractKeyFromCookie(req)
		is.Equal(test.token, apiKey)
		if !test.succeeds {
			require.Error(t, err, "Should return error")
			is.ErrorIs(err, http.ErrNoCookie)
		} else {
			require.NoError(t, err)
		}
	}
}

func Test_extractBearerToken(t *testing.T) {
	t.Parallel()
	tt := []struct {
		name               string
		requestHeader      string
		requestHeaderValue string
		wantToken          string
		succeeds           bool
	}{
		{
			name:               "missing request header",
			requestHeader:      "",
			requestHeaderValue: "",
			wantToken:          "",
			succeeds:           false,
		},
		{
			name:               "invalid authorization request header",
			requestHeader:      "authorisation", // note: `s`
			requestHeaderValue: "abc",
			wantToken:          "",
			succeeds:           false,
		},
		{
			name:               "valid authorization request header",
			requestHeader:      "AUTHORIZATION",
			requestHeaderValue: "abc",
			wantToken:          "abc",
			succeeds:           true,
		},
		{
			name:               "valid authorization request header case-insensitive canonical check",
			requestHeader:      "authorization",
			requestHeaderValue: "def",
			wantToken:          "def",
			succeeds:           true,
		},
	}

	for _, test := range tt {
		t.Run(test.name, func(t *testing.T) {
			is := assert.New(t)
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Header.Set(test.requestHeader, test.requestHeaderValue)
			apiKey, ok := extractBearerToken(req)
			is.Equal(test.wantToken, apiKey)
			is.Equal(test.succeeds, ok)
		})
	}
}

func Test_extractAPIKeyHeader(t *testing.T) {
	t.Parallel()
	is := assert.New(t)

	tt := []struct {
		name               string
		requestHeader      string
		requestHeaderValue string
		wantApiKey         string
		succeeds           bool
	}{
		{
			name:               "missing request header",
			requestHeader:      "",
			requestHeaderValue: "",
			wantApiKey:         "",
			succeeds:           false,
		},
		{
			name:               "invalid api-key request header",
			requestHeader:      "api-key",
			requestHeaderValue: "abc",
			wantApiKey:         "",
			succeeds:           false,
		},
		{
			name:               "valid api-key request header",
			requestHeader:      apiKeyHeader,
			requestHeaderValue: "abc",
			wantApiKey:         "abc",
			succeeds:           true,
		},
		{
			name:               "valid api-key request header case-insensitive canonical check",
			requestHeader:      "x-api-key",
			requestHeaderValue: "def",
			wantApiKey:         "def",
			succeeds:           true,
		},
	}

	for _, test := range tt {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set(test.requestHeader, test.requestHeaderValue)
		apiKey, ok := extractAPIKey(req)
		is.Equal(test.wantApiKey, apiKey)
		is.Equal(test.succeeds, ok)
	}
}

func Test_apiKeyLookup(t *testing.T) {
	t.Parallel()
	is := assert.New(t)

	_, store := datastore.MustNewTestStore(t, true, true)

	// create standard user
	user := &portainer.User{ID: 2, Username: "standard", Role: portainer.StandardUserRole}
	err := store.User().Create(user)
	require.NoError(t, err, "error creating user")

	// setup services
	jwtService, err := jwt.NewService("1h", store)
	require.NoError(t, err, "Error initiating jwt service")
	apiKeyService := apikey.NewAPIKeyService(store.APIKeyRepository(), store.User())
	bouncer := NewRequestBouncer(t.Context(), store, jwtService, apiKeyService)

	t.Run("missing x-api-key header fails api-key lookup", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		// testhelpers.AddTestSecurityCookie(req, jwt)
		token, err := bouncer.apiKeyLookup(req)
		require.NoError(t, err)
		is.Nil(token)
	})

	t.Run("invalid x-api-key header fails api-key lookup", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Add("x-api-key", "random-failing-api-key")
		token, err := bouncer.apiKeyLookup(req)
		is.Nil(token)
		require.Error(t, err)
	})

	t.Run("valid x-api-key header succeeds api-key lookup", func(t *testing.T) {
		rawAPIKey, _, err := apiKeyService.GenerateApiKey(*user, "test")
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Add("x-api-key", rawAPIKey)

		token, err := bouncer.apiKeyLookup(req)
		require.NoError(t, err)

		expectedToken := &portainer.TokenData{ID: user.ID, Username: user.Username, Role: portainer.StandardUserRole}
		is.Equal(expectedToken, token.TokenData)
	})

	t.Run("valid x-api-key header succeeds api-key lookup", func(t *testing.T) {
		rawAPIKey, apiKey, err := apiKeyService.GenerateApiKey(*user, "test")
		require.NoError(t, err)
		defer func() {
			err := apiKeyService.DeleteAPIKey(apiKey.ID)
			require.NoError(t, err)
		}()

		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Add("x-api-key", rawAPIKey)

		token, err := bouncer.apiKeyLookup(req)
		require.NoError(t, err)

		expectedToken := &portainer.TokenData{ID: user.ID, Username: user.Username, Role: portainer.StandardUserRole}
		is.Equal(expectedToken, token.TokenData)
	})

	t.Run("successful api-key lookup updates token last used time", func(t *testing.T) {
		rawAPIKey, apiKey, err := apiKeyService.GenerateApiKey(*user, "test")
		require.NoError(t, err)
		defer func() {
			err := apiKeyService.DeleteAPIKey(apiKey.ID)
			require.NoError(t, err)
		}()

		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Add("x-api-key", rawAPIKey)

		token, err := bouncer.apiKeyLookup(req)
		require.NoError(t, err)

		expectedToken := &portainer.TokenData{ID: user.ID, Username: user.Username, Role: portainer.StandardUserRole}
		is.Equal(expectedToken, token.TokenData)

		_, apiKeyUpdated, err := apiKeyService.GetDigestUserAndKey(apiKey.Digest)
		require.NoError(t, err)

		is.Greater(apiKeyUpdated.LastUsed, apiKey.LastUsed)
	})
}

func Test_mwAuthenticateFirst_rejectsBothAPIKeyAndBearerToken(t *testing.T) {
	t.Parallel()
	_, store := datastore.MustNewTestStore(t, true, true)

	jwtService, err := jwt.NewService("1h", store)
	require.NoError(t, err)

	apiKeyService := apikey.NewAPIKeyService(nil, nil)
	bouncer := NewRequestBouncer(t.Context(), store, jwtService, apiKeyService)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set(apiKeyHeader, "test-api-key")
	req.Header.Set(jwtTokenHeader, "Bearer test-token")

	rr := httptest.NewRecorder()
	h := bouncer.mwAuthenticateFirst(nil, testHandler200, sessionTokenScopes)
	h.ServeHTTP(rr, req)

	require.Equal(t, http.StatusUnauthorized, rr.Code)
}

func Test_mwAuthenticateFirst_removesInvalidBrowserAuthCookie(t *testing.T) {
	t.Parallel()
	_, store := datastore.MustNewTestStore(t, true, true)

	jwtService, err := jwt.NewService("1h", store)
	require.NoError(t, err)

	bouncer := NewRequestBouncer(t.Context(), store, jwtService, apikey.NewAPIKeyService(nil, nil))
	req := httptest.NewRequest(http.MethodGet, "https://portainer.example/api/users/1", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	req.AddCookie(&http.Cookie{Name: portainer.AuthCookieKey, Value: "not-a-jwt"})

	rr := httptest.NewRecorder()
	bouncer.mwAuthenticateFirst([]tokenLookup{bouncer.cookieAuthLookup}, testHandler200, sessionTokenScopes).ServeHTTP(rr, req)

	require.Equal(t, http.StatusUnauthorized, rr.Code)
	cookies := rr.Result().Cookies()
	require.Len(t, cookies, 1)
	require.Equal(t, portainer.AuthCookieKey, cookies[0].Name)
	require.Empty(t, cookies[0].Value)
	require.Equal(t, -1, cookies[0].MaxAge)
	require.True(t, cookies[0].Secure)
}

func Test_mwAuthenticateFirst_doesNotRemoveBrowserCookieForInvalidBearerToken(t *testing.T) {
	t.Parallel()
	_, store := datastore.MustNewTestStore(t, true, true)

	jwtService, err := jwt.NewService("1h", store)
	require.NoError(t, err)

	bouncer := NewRequestBouncer(t.Context(), store, jwtService, apikey.NewAPIKeyService(nil, nil))
	req := httptest.NewRequest(http.MethodGet, "https://portainer.example/api/users/1", nil)
	req.Header.Set(jwtTokenHeader, "Bearer not-a-jwt")
	req.AddCookie(&http.Cookie{Name: portainer.AuthCookieKey, Value: "unrelated-browser-cookie"})

	rr := httptest.NewRecorder()
	bouncer.mwAuthenticateFirst([]tokenLookup{bouncer.jwtAuthLookup}, testHandler200, sessionTokenScopes).ServeHTTP(rr, req)

	require.Equal(t, http.StatusUnauthorized, rr.Code)
	require.Empty(t, rr.Result().Cookies())
}

func TestJWTRevocation(t *testing.T) {
	t.Parallel()
	_, store := datastore.MustNewTestStore(t, true, true)

	jwtService, err := jwt.NewService("1h", store)
	require.NoError(t, err)

	err = store.User().Create(&portainer.User{ID: 1})
	require.NoError(t, err)

	// Revocation, not wall-clock expiry, is the behavior under test. A one-
	// second lifetime can expire during setup because JWT dates use seconds.
	token, _, err := jwtService.GenerateToken(&portainer.TokenData{ID: 1})
	require.NoError(t, err)

	settings, err := store.Settings().Settings()
	require.NoError(t, err)

	settings.KubeconfigExpiry = "0"

	err = store.Settings().UpdateSettings(settings)
	require.NoError(t, err)

	kubeToken, err := jwtService.GenerateTokenForKubeconfig(&portainer.TokenData{ID: 1}, 1)
	require.NoError(t, err)

	apiKeyService := apikey.NewAPIKeyService(nil, nil)

	bouncer := NewRequestBouncer(t.Context(), store, jwtService, apiKeyService)

	r, err := http.NewRequest(http.MethodGet, "url", nil)
	require.NoError(t, err)

	r.Header.Add(jwtTokenHeader, "Bearer "+token)

	r.AddCookie(&http.Cookie{Name: portainer.AuthCookieKey, Value: token})

	_, err = bouncer.JWTAuthLookup(r)
	require.NoError(t, err)

	_, err = bouncer.CookieAuthLookup(r)
	require.NoError(t, err)

	bouncer.RevokeJWT(token)
	bouncer.RevokeJWT(kubeToken)

	revokeLen := func() (l int) {
		bouncer.revokedJWT.Range(func(key, value any) bool {
			l++

			return true
		})

		return l
	}
	require.Equal(t, 2, revokeLen())

	_, err = bouncer.JWTAuthLookup(r)
	require.Error(t, err)

	_, err = bouncer.CookieAuthLookup(r)
	require.Error(t, err)

	bouncer.cleanUpExpiredJWTPass()
	require.Equal(t, 2, revokeLen(), "valid and non-expiring revocations must remain cached")
}

func TestCleanUpExpiredJWTKeepsFutureAndNonExpiringRevocations(t *testing.T) {
	t.Parallel()
	bouncer := &RequestBouncer{}
	bouncer.revokedJWT.Store("expired", time.Now().Add(-time.Hour))
	bouncer.revokedJWT.Store("future", time.Now().Add(time.Hour))
	bouncer.revokedJWT.Store("permanent", time.Time{})

	bouncer.cleanUpExpiredJWTPass()

	_, expired := bouncer.revokedJWT.Load("expired")
	require.False(t, expired)
	_, future := bouncer.revokedJWT.Load("future")
	require.True(t, future)
	_, permanent := bouncer.revokedJWT.Load("permanent")
	require.True(t, permanent)
}

func TestCSPHeaderDefault(t *testing.T) {
	t.Parallel()
	b := NewRequestBouncer(t.Context(), nil, nil, nil)

	srv := httptest.NewServer(
		b.PublicAccess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})),
	)
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/")
	require.NoError(t, err)
	defer func() {
		err := resp.Body.Close()
		require.NoError(t, err)
	}()

	require.Equal(t, ContentSecurityPolicy, resp.Header.Get("Content-Security-Policy"))
	require.Equal(t, "nosniff", resp.Header.Get("X-Content-Type-Options"))
	require.Equal(t, ReferrerPolicy, resp.Header.Get("Referrer-Policy"))
}

func TestContentSecurityPolicyDirectives(t *testing.T) {
	t.Parallel()

	directives := map[string]string{}
	for directive := range strings.SplitSeq(ContentSecurityPolicy, ";") {
		name, value, _ := strings.Cut(strings.TrimSpace(directive), " ")
		directives[name] = value
	}

	tests := []struct {
		directive string
		want      string
	}{
		{"default-src", "'self'"},
		{"script-src", "'self'"},
		{"connect-src", "'self'"},
		{"frame-src", "'none'"},
		{"object-src", "'none'"},
		{"base-uri", "'self'"},
		{"form-action", "'self'"},
		{"frame-ancestors", "'none'"},
	}

	for _, tt := range tests {
		t.Run(tt.directive, func(t *testing.T) {
			require.Equal(t, tt.want, directives[tt.directive])
		})
	}
}

func TestCSPHeaderDisabled(t *testing.T) {
	t.Parallel()
	b := NewRequestBouncer(t.Context(), nil, nil, nil)
	b.DisableCSP()

	srv := httptest.NewServer(
		b.PublicAccess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})),
	)
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/")
	require.NoError(t, err)
	defer func() {
		err := resp.Body.Close()
		require.NoError(t, err)
	}()

	require.NotContains(t, resp.Header, "Content-Security-Policy")
	require.Equal(t, ReferrerPolicy, resp.Header.Get("Referrer-Policy"))
}

func TestAuthCookieHonorsTransportSecurityForSetAndDelete(t *testing.T) {
	t.Parallel()
	for _, secure := range []bool{true, false} {
		for _, remove := range []bool{true, false} {
			rr := httptest.NewRecorder()
			expires := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
			if remove {
				RemoveAuthCookie(rr, secure)
			} else {
				AddAuthCookie(rr, "session-token", expires, secure)
			}
			cookies := rr.Result().Cookies()
			require.Len(t, cookies, 1)
			cookie := cookies[0]
			require.Equal(t, secure, cookie.Secure)
			require.Equal(t, portainer.AuthCookieKey, cookie.Name)
			require.Equal(t, "/", cookie.Path)
			require.True(t, cookie.HttpOnly)
			require.Equal(t, http.SameSiteStrictMode, cookie.SameSite)
			if remove {
				require.Empty(t, cookie.Value)
				require.Equal(t, -1, cookie.MaxAge)
				require.True(t, cookie.Expires.Before(time.Now()))
			} else {
				require.Equal(t, "session-token", cookie.Value)
				require.Equal(t, expires, cookie.Expires)
			}
		}
	}
}

const scopeTestUserID = portainer.UserID(1)

type tokenScopeFixture struct {
	bouncer  *RequestBouncer
	store    dataservices.DataStore
	session  string
	endpoint *portainer.Endpoint
}

func setupTokenScopeFixture(t *testing.T) *tokenScopeFixture {
	t.Helper()

	_, store := datastore.MustNewTestStore(t, true, true)

	jwtService, err := jwt.NewService("1h", store)
	require.NoError(t, err)

	// An administrator, so the binding is exercised on the one role that would
	// otherwise short-circuit every environment check.
	require.NoError(t, store.User().Create(&portainer.User{ID: scopeTestUserID, Role: portainer.AdministratorRole}))

	// A never-expiring kubeconfig token, the shipped default.
	settings, err := store.Settings().Settings()
	require.NoError(t, err)
	settings.KubeconfigExpiry = "0"
	require.NoError(t, store.Settings().UpdateSettings(settings))

	session, _, err := jwtService.GenerateToken(&portainer.TokenData{ID: scopeTestUserID, Role: portainer.AdministratorRole})
	require.NoError(t, err)

	endpoint := &portainer.Endpoint{ID: 1, Type: portainer.KubernetesLocalEnvironment}
	require.NoError(t, store.Endpoint().Create(endpoint))

	return &tokenScopeFixture{
		bouncer:  NewRequestBouncer(t.Context(), store, jwtService, apikey.NewAPIKeyService(nil, nil)),
		store:    store,
		session:  session,
		endpoint: endpoint,
	}
}

func (f *tokenScopeFixture) kubeconfigToken(t *testing.T, endpointID portainer.EndpointID) string {
	t.Helper()

	jwtService, err := jwt.NewService("1h", f.store)
	require.NoError(t, err)

	token, err := jwtService.GenerateTokenForKubeconfig(&portainer.TokenData{ID: scopeTestUserID, Role: portainer.AdministratorRole}, endpointID)
	require.NoError(t, err)

	return token
}

// unscopedKubeconfigToken forges a kubeconfig token carrying no environment claim,
// a shape GenerateTokenForKubeconfig refuses to mint.
func (f *tokenScopeFixture) unscopedKubeconfigToken(t *testing.T) string {
	t.Helper()

	var kubeSecret []byte
	require.NoError(t, f.store.ViewTx(func(tx dataservices.DataStoreTx) error {
		settings, err := tx.Settings().Settings()
		if err != nil {
			return err
		}

		kubeSecret = settings.OAuthSettings.KubeSecretKey

		return nil
	}))

	token := gojwt.NewWithClaims(gojwt.SigningMethodHS256, gojwt.MapClaims{
		"id":    scopeTestUserID,
		"role":  portainer.AdministratorRole,
		"scope": portainer.KubeconfigTokenScope,
		"jti":   "unscoped-kubeconfig",
		"iat":   time.Now().Unix(),
	})

	signed, err := token.SignedString(kubeSecret)
	require.NoError(t, err)

	return signed
}

func (f *tokenScopeFixture) serve(t *testing.T, guard func(http.Handler) http.Handler, bearer string) *httptest.ResponseRecorder {
	t.Helper()

	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set(jwtTokenHeader, "Bearer "+bearer)

	rr := httptest.NewRecorder()
	guard(testHandler200).ServeHTTP(rr, r)

	return rr
}

func TestTokenScope_KubeconfigTokenIsConfinedToTheKubernetesProxy(t *testing.T) {
	t.Parallel()
	f := setupTokenScopeFixture(t)
	kubeconfig := f.kubeconfigToken(t, f.endpoint.ID)

	t.Run("rejected on a session route", func(t *testing.T) {
		require.Equal(t, http.StatusForbidden, f.serve(t, f.bouncer.AuthenticatedAccess, kubeconfig).Code)
	})

	t.Run("accepted on the kubernetes proxy", func(t *testing.T) {
		require.Equal(t, http.StatusOK, f.serve(t, f.bouncer.AuthenticatedAccessAllowingKubeconfig, kubeconfig).Code)
	})
}

func TestTokenScope_SessionTokenReachesBothRoutes(t *testing.T) {
	t.Parallel()
	f := setupTokenScopeFixture(t)

	require.Equal(t, http.StatusOK, f.serve(t, f.bouncer.AuthenticatedAccess, f.session).Code)
	require.Equal(t, http.StatusOK, f.serve(t, f.bouncer.AuthenticatedAccessAllowingKubeconfig, f.session).Code)
}

func TestTokenScope_EnvironmentBinding(t *testing.T) {
	t.Parallel()
	f := setupTokenScopeFixture(t)

	other := &portainer.Endpoint{ID: 2, Type: portainer.KubernetesLocalEnvironment}
	require.NoError(t, f.store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		return tx.Endpoint().Create(other)
	}))

	// The environment check runs inside the proxy route, on the stored token data.
	authorize := func(t *testing.T, bearer string, endpoint *portainer.Endpoint) error {
		t.Helper()

		var authErr error
		guard := func(http.Handler) http.Handler {
			return f.bouncer.AuthenticatedAccessAllowingKubeconfig(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				authErr = f.bouncer.AuthorizedEndpointOperation(r, endpoint)
			}))
		}

		require.Equal(t, http.StatusOK, f.serve(t, guard, bearer).Code)

		return authErr
	}

	t.Run("an admin reaches the environment it was issued for", func(t *testing.T) {
		bound := f.kubeconfigToken(t, f.endpoint.ID)
		require.NoError(t, authorize(t, bound, f.endpoint))
	})

	t.Run("an admin does not reach an environment it was not issued for", func(t *testing.T) {
		bound := f.kubeconfigToken(t, f.endpoint.ID)
		require.ErrorIs(t, authorize(t, bound, other), httperrors.ErrEndpointAccessDenied)
	})

	t.Run("a token carrying no environment claim stays unrestricted", func(t *testing.T) {
		legacy := f.unscopedKubeconfigToken(t)
		require.NoError(t, authorize(t, legacy, other))
	})
}
