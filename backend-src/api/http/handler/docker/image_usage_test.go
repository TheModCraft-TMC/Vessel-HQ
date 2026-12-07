package docker

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/internal/authorization"
	"github.com/portainer/portainer/api/internal/testhelpers"
	"github.com/portainer/portainer/api/stacks/stackutils"
	"github.com/stretchr/testify/require"
)

func TestImagesUsageFiltersWorkloadsByAccess(t *testing.T) {
	handler, jwtService, store := newDashboardAuthTestHandler(t)
	admin := &portainer.User{Username: "usage-admin", Role: portainer.AdministratorRole}
	require.NoError(t, store.User().Create(admin))
	reader := &portainer.User{Username: "usage-reader", Role: portainer.StandardUserRole}
	require.NoError(t, store.User().Create(reader))
	outsider := &portainer.User{Username: "usage-outsider", Role: portainer.StandardUserRole}
	require.NoError(t, store.User().Create(outsider))

	// sha256:shared is used by a Vessel stack (two Compose services), an external stack and a
	// standalone container; sha256:swarm by a Swarm service with two tasks; sha256:unused by nothing.
	containers := `[
		{"Id":"c-web-app","Names":["/web-app-1"],"ImageID":"sha256:shared","Labels":{"com.docker.compose.project":"web","com.docker.compose.service":"app"}},
		{"Id":"c-web-worker","Names":["/web-worker-1"],"ImageID":"sha256:shared","Labels":{"com.docker.compose.project":"web","com.docker.compose.service":"worker"}},
		{"Id":"c-blog","Names":["/blog-app-1"],"ImageID":"sha256:shared","Labels":{"com.docker.compose.project":"blog","com.docker.compose.service":"app"}},
		{"Id":"c-tools","Names":["/tools"],"ImageID":"sha256:shared","Labels":{}},
		{"Id":"c-task-1","Names":["/edge_proxy.1.x"],"ImageID":"sha256:swarm","Labels":{"com.docker.swarm.service.id":"svc1","com.docker.swarm.service.name":"edge_proxy","com.docker.stack.namespace":"edge"}},
		{"Id":"c-task-2","Names":["/edge_proxy.2.y"],"ImageID":"sha256:swarm","Labels":{"com.docker.swarm.service.id":"svc1","com.docker.swarm.service.name":"edge_proxy","com.docker.stack.namespace":"edge"}}
	]`
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/_ping":
			w.Header().Set("API-Version", "1.44")
			_, _ = io.WriteString(w, "OK")
		case strings.HasSuffix(r.URL.Path, "/containers/json"):
			if r.URL.Query().Get("all") != "1" {
				t.Errorf("expected all containers to be listed, got query %q", r.URL.RawQuery)
			}
			_, _ = io.WriteString(w, containers)
		default:
			t.Errorf("unexpected Docker API request: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(engine.Close)

	endpoint := &portainer.Endpoint{
		Name: "usage", Type: portainer.DockerEnvironment, URL: engine.URL, GroupID: 1,
		UserAccessPolicies: portainer.UserAccessPolicies{reader.ID: {}},
		SecuritySettings:   portainer.EndpointSecuritySettings{AllowStackManagementForRegularUsers: true},
	}
	require.NoError(t, store.Endpoint().Create(endpoint))
	require.NoError(t, store.Stack().Create(&portainer.Stack{ID: 5, Name: "web", EndpointID: endpoint.ID, Type: portainer.DockerComposeStack}))
	require.NoError(t, store.ResourceControl().Create(authorization.NewRestrictedResourceControl(
		stackutils.ResourceControlID(endpoint.ID, "web"), portainer.StackResourceControl, []portainer.UserID{reader.ID}, nil)))
	require.NoError(t, store.ResourceControl().Create(authorization.NewPublicResourceControl("svc1", portainer.ServiceResourceControl)))

	request := func(user *portainer.User) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/docker/%d/images/usage", endpoint.ID), nil)
		token, _, err := jwtService.GenerateToken(&portainer.TokenData{ID: user.ID, Username: user.Username, Role: user.Role})
		require.NoError(t, err)
		testhelpers.AddTestSecurityCookie(r, token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}

	require.Equal(t, http.StatusForbidden, request(outsider).Code)

	result := request(admin)
	require.Equal(t, http.StatusOK, result.Code, result.Body.String())
	require.JSONEq(t, `[
		{"imageId":"sha256:shared","hiddenCount":0,"workloads":[
			{"type":"container","id":"c-tools","name":"tools"},
			{"type":"stack","name":"blog","services":["app"]},
			{"type":"stack","name":"web","stackId":5,"services":["app","worker"]}
		]},
		{"imageId":"sha256:swarm","hiddenCount":0,"workloads":[
			{"type":"service","id":"svc1","name":"edge_proxy"}
		]}
	]`, result.Body.String())

	result = request(reader)
	require.Equal(t, http.StatusOK, result.Code, result.Body.String())
	require.JSONEq(t, `[
		{"imageId":"sha256:shared","hiddenCount":2,"workloads":[
			{"type":"stack","name":"web","stackId":5,"services":["app","worker"]}
		]},
		{"imageId":"sha256:swarm","hiddenCount":0,"workloads":[
			{"type":"service","id":"svc1","name":"edge_proxy"}
		]}
	]`, result.Body.String())
}
