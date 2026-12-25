package users

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/apikey"
	"github.com/portainer/portainer/api/crypto"
	"github.com/portainer/portainer/api/datastore"
	"github.com/portainer/portainer/api/http/security"
	"github.com/portainer/portainer/api/http/security/setuptoken"
	"github.com/portainer/portainer/api/internal/testhelpers"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newAdminInitHandler(t *testing.T) *Handler {
	t.Helper()
	_, store := datastore.MustNewTestStore(t, true, false)
	rateLimiter := security.NewRateLimiter(10, 1*time.Second, 1*time.Hour, nil)
	apiKeyService := apikey.NewAPIKeyService(store.APIKeyRepository(), store.User())
	h := NewHandler(testhelpers.NewTestRequestBouncer(), rateLimiter, apiKeyService, mockPasswordStrengthChecker{})
	h.DataStore = store
	h.CryptoService = testhelpers.NewCryptoService()
	h.AdminCreationDone = make(chan struct{}, 1)
	return h
}

func Test_adminInit_setupTokenGate(t *testing.T) {
	t.Parallel()

	t.Run("403 without token header", func(t *testing.T) {
		handler := newAdminInitHandler(t)
		handler.SetupToken = "secret-token"
		body := strings.NewReader(`{"Username":"admin","Password":"abcdefgh12"}`)
		r := httptest.NewRequest(http.MethodPost, "/users/admin/init", body)
		err := handler.adminInit(httptest.NewRecorder(), r)
		require.NotNil(t, err)
		assert.Equal(t, http.StatusForbidden, err.StatusCode)
	})

	t.Run("403 with wrong token", func(t *testing.T) {
		handler := newAdminInitHandler(t)
		handler.SetupToken = "secret-token"
		body := strings.NewReader(`{"Username":"admin","Password":"abcdefgh12"}`)
		r := httptest.NewRequest(http.MethodPost, "/users/admin/init", body)
		r.Header.Set(setuptoken.HeaderName, "wrong")
		err := handler.adminInit(httptest.NewRecorder(), r)
		require.NotNil(t, err)
		assert.Equal(t, http.StatusForbidden, err.StatusCode)
	})

	t.Run("succeeds with correct token", func(t *testing.T) {
		handler := newAdminInitHandler(t)
		handler.SetupToken = "secret-token"
		body := strings.NewReader(`{"Username":"admin","Password":"abcdefgh12"}`)
		r := httptest.NewRequest(http.MethodPost, "/users/admin/init", body)
		r.Header.Set(setuptoken.HeaderName, "secret-token")
		err := handler.adminInit(httptest.NewRecorder(), r)
		assert.Nil(t, err)
	})
}

func postAdminInit(handler *Handler, body string) (*httptest.ResponseRecorder, *httperror.HandlerError) {
	r := httptest.NewRequest(http.MethodPost, "/users/admin/init", strings.NewReader(body))
	rr := httptest.NewRecorder()
	return rr, handler.adminInit(rr, r)
}

func Test_adminInit_firstRun(t *testing.T) {
	t.Parallel()

	t.Run("creates the first administrator without exposing the password hash", func(t *testing.T) {
		t.Parallel()
		handler := newAdminInitHandler(t)
		handler.CryptoService = crypto.Service{}

		rr, err := postAdminInit(handler, `{"Username":"owner","Password":"abcdefgh12"}`)
		require.Nil(t, err)

		var created portainer.User
		require.NoError(t, json.NewDecoder(rr.Body).Decode(&created))
		assert.Equal(t, "owner", created.Username)
		assert.Equal(t, portainer.AdministratorRole, created.Role)
		assert.Empty(t, created.Password)

		stored, storeErr := handler.DataStore.User().UserByUsername("owner")
		require.NoError(t, storeErr)
		assert.NotEmpty(t, stored.Password)
		assert.NoError(t, handler.CryptoService.CompareHashAndData(stored.Password, "abcdefgh12"))
	})

	t.Run("refuses a second initialization", func(t *testing.T) {
		t.Parallel()
		handler := newAdminInitHandler(t)

		_, err := postAdminInit(handler, `{"Username":"owner","Password":"abcdefgh12"}`)
		require.Nil(t, err)

		_, err = postAdminInit(handler, `{"Username":"intruder","Password":"abcdefgh12"}`)
		require.NotNil(t, err)
		assert.Equal(t, http.StatusConflict, err.StatusCode)

		_, storeErr := handler.DataStore.User().UserByUsername("intruder")
		require.Error(t, storeErr)
	})

	t.Run("refuses initialization when an administrator already exists", func(t *testing.T) {
		t.Parallel()
		handler := newAdminInitHandler(t)
		require.NoError(t, handler.DataStore.User().Create(&portainer.User{Username: "existing", Role: portainer.AdministratorRole}))

		_, err := postAdminInit(handler, `{"Username":"owner","Password":"abcdefgh12"}`)
		require.NotNil(t, err)
		assert.Equal(t, http.StatusConflict, err.StatusCode)
	})

	t.Run("does not block when the endpoint initializer already consumed its signal", func(t *testing.T) {
		t.Parallel()
		handler := newAdminInitHandler(t)
		done := make(chan struct{})
		handler.AdminCreationDone = done

		_, err := postAdminInit(handler, `{"Username":"owner","Password":"abcdefgh12"}`)
		require.Nil(t, err)
	})

	t.Run("concurrent requests create exactly one administrator", func(t *testing.T) {
		t.Parallel()
		handler := newAdminInitHandler(t)

		const attempts = 8
		results := make(chan *httperror.HandlerError, attempts)
		var wg sync.WaitGroup
		for i := range attempts {
			wg.Go(func() {
				_, err := postAdminInit(handler, fmt.Sprintf(`{"Username":"admin%d","Password":"abcdefgh12"}`, i))
				results <- err
			})
		}
		wg.Wait()
		close(results)

		succeeded := 0
		for err := range results {
			if err == nil {
				succeeded++
				continue
			}
			assert.Equal(t, http.StatusConflict, err.StatusCode)
		}
		assert.Equal(t, 1, succeeded)

		admins, storeErr := handler.DataStore.User().UsersByRole(portainer.AdministratorRole)
		require.NoError(t, storeErr)
		assert.Len(t, admins, 1)
	})
}
