package docker

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/opencontainers/go-digest"
	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/internal/testhelpers"
	"github.com/stretchr/testify/require"
)

func TestImageUpdateStatusUsesInstalledTag(t *testing.T) {
	handler, jwtService, store := newDashboardAuthTestHandler(t)
	admin := &portainer.User{Username: "image-admin", Role: portainer.AdministratorRole}
	require.NoError(t, store.User().Create(admin))
	reader := &portainer.User{Username: "image-reader", Role: portainer.StandardUserRole}
	require.NoError(t, store.User().Create(reader))
	imageID := digest.FromString("installed image")
	localDigest := digest.FromString("installed manifest")
	remoteDigest := digest.FromString("new manifest")
	var checks atomic.Int32
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/_ping":
			w.Header().Set("API-Version", "1.44")
			_, _ = io.WriteString(w, "OK")
		case strings.HasSuffix(r.URL.Path, "/images/"+imageID.String()+"/json"):
			_, _ = fmt.Fprintf(w, `{"Id":%q,"RepoTags":["nginx:stable"],"RepoDigests":[%q]}`, imageID, "nginx@"+localDigest.String())
		case strings.HasSuffix(r.URL.Path, "/distribution/docker.io/library/nginx:stable/json"):
			checks.Add(1)
			_, _ = fmt.Fprintf(w, `{"Descriptor":{"digest":%q}}`, remoteDigest)
		default:
			t.Errorf("unexpected Docker API request: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(engine.Close)
	endpoint := &portainer.Endpoint{
		Name: "images", Type: portainer.DockerEnvironment, URL: engine.URL,
		UserAccessPolicies: portainer.UserAccessPolicies{reader.ID: {}},
	}
	require.NoError(t, store.Endpoint().Create(endpoint))
	request := func(user *portainer.User, tag string) *httptest.ResponseRecorder {
		t.Helper()
		params := url.Values{"imageId": {imageID.String()}, "tag": {tag}}
		r := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/docker/%d/images/status?%s", endpoint.ID, params.Encode()), nil)
		token, _, err := jwtService.GenerateToken(&portainer.TokenData{ID: user.ID, Username: user.Username, Role: user.Role})
		require.NoError(t, err)
		testhelpers.AddTestSecurityCookie(r, token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}

	require.Equal(t, http.StatusForbidden, request(reader, "nginx:stable").Code)
	require.Equal(t, http.StatusNotFound, request(admin, "nginx:missing").Code)
	require.Zero(t, checks.Load())
	result := request(admin, "nginx:stable")
	require.Equal(t, http.StatusOK, result.Code, result.Body.String())
	require.JSONEq(t, `{"status":"outdated"}`, result.Body.String())
	require.Equal(t, "no-store", result.Header().Get("Cache-Control"))
	require.EqualValues(t, 1, checks.Load())
}
