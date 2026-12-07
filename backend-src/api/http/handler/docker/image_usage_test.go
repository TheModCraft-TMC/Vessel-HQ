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
	"github.com/portainer/portainer/api/jwt"
	"github.com/portainer/portainer/api/stacks/stackutils"
	"github.com/stretchr/testify/require"
)

const standaloneInfo = `{"Swarm":{"NodeID":"","ControlAvailable":false}}`

// fakeDockerEngine serves fixed JSON bodies by path suffix.
func fakeDockerEngine(t *testing.T, bodies map[string]string) string {
	t.Helper()
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/_ping" {
			w.Header().Set("API-Version", "1.44")
			_, _ = io.WriteString(w, "OK")
			return
		}
		for suffix, body := range bodies {
			if strings.HasSuffix(r.URL.Path, suffix) {
				_, _ = io.WriteString(w, body)
				return
			}
		}
		t.Errorf("unexpected Docker API request: %s", r.URL.Path)
		http.NotFound(w, r)
	}))
	t.Cleanup(engine.Close)
	return engine.URL
}

func imagesUsageRequest(t *testing.T, handler *Handler, jwtService *jwt.Service, endpointID portainer.EndpointID, user *portainer.User) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/docker/%d/images/usage", endpointID), nil)
	token, _, err := jwtService.GenerateToken(&portainer.TokenData{ID: user.ID, Username: user.Username, Role: user.Role})
	require.NoError(t, err)
	testhelpers.AddTestSecurityCookie(r, token)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}

func TestImagesUsageFiltersWorkloadsByAccess(t *testing.T) {
	handler, jwtService, store := newDashboardAuthTestHandler(t)
	admin := &portainer.User{Username: "usage-admin", Role: portainer.AdministratorRole}
	require.NoError(t, store.User().Create(admin))
	reader := &portainer.User{Username: "usage-reader", Role: portainer.StandardUserRole}
	require.NoError(t, store.User().Create(reader))
	outsider := &portainer.User{Username: "usage-outsider", Role: portainer.StandardUserRole}
	require.NoError(t, store.User().Create(outsider))

	// sha256:shared is used by two Vessel stacks ("Web" was created before names were normalised,
	// "docs" is shared read-only), an external stack and a standalone container.
	// sha256:infra is used by an external stack whose containers have different access.
	// sha256:hidden is only used by a container carrying a globally hidden label.
	containers := `[
		{"Id":"c-web-app","Names":["/web-app-1"],"ImageID":"sha256:shared","Labels":{"com.docker.compose.project":"web","com.docker.compose.service":"app"}},
		{"Id":"c-web-worker","Names":["/web-worker-1"],"ImageID":"sha256:shared","Labels":{"com.docker.compose.project":"web","com.docker.compose.service":"worker"}},
		{"Id":"c-docs","Names":["/docs-site-1"],"ImageID":"sha256:shared","Labels":{"com.docker.compose.project":"docs","com.docker.compose.service":"site"}},
		{"Id":"c-blog","Names":["/blog-app-1"],"ImageID":"sha256:shared","Labels":{"com.docker.compose.project":"blog","com.docker.compose.service":"app"}},
		{"Id":"c-tools","Names":["/tools"],"ImageID":"sha256:shared","Labels":{}},
		{"Id":"c-secret","Names":["/infra-secretworker-1"],"ImageID":"sha256:infra","Labels":{"com.docker.compose.project":"infra","com.docker.compose.service":"secretworker"}},
		{"Id":"c-whoami","Names":["/infra-whoami-1"],"ImageID":"sha256:infra","Labels":{"com.docker.compose.project":"infra","com.docker.compose.service":"whoami","io.portainer.accesscontrol.public":""}},
		{"Id":"c-cron","Names":["/infra-cron-1"],"ImageID":"sha256:infra","Labels":{"com.docker.compose.project":"infra","com.docker.compose.service":"cron"}},
		{"Id":"c-hidden","Names":["/internal"],"ImageID":"sha256:hidden","Labels":{"vessel.hidden":"yes"}}
	]`
	url := fakeDockerEngine(t, map[string]string{"/containers/json": containers, "/info": standaloneInfo})

	endpoint := &portainer.Endpoint{
		Name: "usage", Type: portainer.DockerEnvironment, URL: url, GroupID: 1,
		UserAccessPolicies: portainer.UserAccessPolicies{reader.ID: {}},
		SecuritySettings:   portainer.EndpointSecuritySettings{AllowStackManagementForRegularUsers: true},
	}
	require.NoError(t, store.Endpoint().Create(endpoint))
	settings, err := store.Settings().Settings()
	require.NoError(t, err)
	settings.BlackListedLabels = []portainer.Pair{{Name: "vessel.hidden", Value: "yes"}}
	require.NoError(t, store.Settings().UpdateSettings(settings))

	require.NoError(t, store.Stack().Create(&portainer.Stack{ID: 5, Name: "Web", EndpointID: endpoint.ID, Type: portainer.DockerComposeStack}))
	require.NoError(t, store.ResourceControl().Create(authorization.NewRestrictedResourceControl(
		stackutils.ResourceControlID(endpoint.ID, "Web"), portainer.StackResourceControl, []portainer.UserID{reader.ID}, nil)))
	require.NoError(t, store.Stack().Create(&portainer.Stack{ID: 6, Name: "docs", EndpointID: endpoint.ID, Type: portainer.DockerComposeStack}))
	require.NoError(t, store.ResourceControl().Create(&portainer.ResourceControl{
		ResourceID: stackutils.ResourceControlID(endpoint.ID, "docs"), Type: portainer.StackResourceControl,
		UserAccesses: []portainer.UserResourceAccess{{UserID: reader.ID, AccessLevel: portainer.ReadOnlyAccessLevel}},
	}))
	require.NoError(t, store.ResourceControl().Create(authorization.NewPublicResourceControl("c-cron", portainer.ContainerResourceControl)))

	require.Equal(t, http.StatusForbidden, imagesUsageRequest(t, handler, jwtService, endpoint.ID, outsider).Code)

	result := imagesUsageRequest(t, handler, jwtService, endpoint.ID, admin)
	require.Equal(t, http.StatusOK, result.Code, result.Body.String())
	require.JSONEq(t, `[
		{"imageId":"sha256:infra","hiddenCount":0,"workloads":[
			{"type":"stack","name":"infra","services":["cron","secretworker","whoami"]}
		]},
		{"imageId":"sha256:shared","hiddenCount":0,"workloads":[
			{"type":"container","id":"c-tools","name":"tools"},
			{"type":"stack","name":"Web","stackId":5,"stackType":2,"services":["app","worker"]},
			{"type":"stack","name":"blog","services":["app"]},
			{"type":"stack","name":"docs","stackId":6,"stackType":2,"services":["site"]}
		]}
	]`, result.Body.String())

	result = imagesUsageRequest(t, handler, jwtService, endpoint.ID, reader)
	require.Equal(t, http.StatusOK, result.Code, result.Body.String())
	require.JSONEq(t, `[
		{"imageId":"sha256:infra","hiddenCount":1,"workloads":[
			{"type":"stack","name":"infra","services":["cron","whoami"]}
		]},
		{"imageId":"sha256:shared","hiddenCount":2,"workloads":[
			{"type":"stack","name":"Web","stackId":5,"stackType":2,"services":["app","worker"]},
			{"type":"stack","name":"docs","stackId":6,"stackType":2,"services":["site"]}
		]}
	]`, result.Body.String())
}

func TestImagesUsageSwarmServicesAndAgentNodes(t *testing.T) {
	handler, jwtService, store := newDashboardAuthTestHandler(t)
	admin := &portainer.User{Username: "swarm-admin", Role: portainer.AdministratorRole}
	require.NoError(t, store.User().Create(admin))
	reader := &portainer.User{Username: "swarm-reader", Role: portainer.StandardUserRole}
	require.NoError(t, store.User().Create(reader))

	v2 := "sha256:" + strings.Repeat("2", 64)
	// "web" was rolled out from v1 to v2: its exited v1 task must not attribute v1 to it.
	// "cache" has no tasks and is matched through its spec. "tools" runs on node-b only.
	services := fmt.Sprintf(`[
		{"ID":"svc-web","Spec":{"Name":"edge_web","Labels":{"io.portainer.accesscontrol.public":""},
			"TaskTemplate":{"ContainerSpec":{"Image":"nginx:2@%s"}}}},
		{"ID":"svc-cache","Spec":{"Name":"edge_cache","Labels":{},
			"TaskTemplate":{"ContainerSpec":{"Image":"redis:7"}}}}
	]`, v2)
	containers := `[
		{"Id":"t-web-old","ImageID":"sha256:v1","State":"exited","Labels":{"com.docker.swarm.service.id":"svc-web"},"Portainer":{"Agent":{"NodeName":"node-a"}}},
		{"Id":"t-web-new","ImageID":"sha256:v2","State":"running","Labels":{"com.docker.swarm.service.id":"svc-web"},"Portainer":{"Agent":{"NodeName":"node-a"}}},
		{"Id":"c-tools","Names":["/tools"],"ImageID":"sha256:v2","State":"running","Labels":{"io.portainer.accesscontrol.public":""},"Portainer":{"Agent":{"NodeName":"node-b"}}}
	]`
	images := fmt.Sprintf(`[
		{"Id":"sha256:v1","RepoTags":[],"RepoDigests":["nginx@sha256:%[1]s"],"Portainer":{"Agent":{"NodeName":"node-a"}}},
		{"Id":"sha256:v2","RepoTags":["nginx:2"],"RepoDigests":["nginx@%[2]s"],"Portainer":{"Agent":{"NodeName":"node-a"}}},
		{"Id":"sha256:v2","RepoTags":["nginx:2"],"RepoDigests":["nginx@%[2]s"],"Portainer":{"Agent":{"NodeName":"node-b"}}},
		{"Id":"sha256:redis","RepoTags":["redis:7"],"RepoDigests":[],"Portainer":{"Agent":{"NodeName":"node-b"}}}
	]`, strings.Repeat("1", 64), v2)
	url := fakeDockerEngine(t, map[string]string{
		"/containers/json": containers,
		"/info":            `{"Swarm":{"NodeID":"manager","ControlAvailable":true}}`,
		"/services":        services,
		"/images/json":     images,
	})
	endpoint := &portainer.Endpoint{
		// The Agent node decoration is handled by the transport shared with plain Docker clients.
		Name: "swarm", Type: portainer.DockerEnvironment, URL: url, GroupID: 1,
		UserAccessPolicies: portainer.UserAccessPolicies{reader.ID: {}},
	}
	require.NoError(t, store.Endpoint().Create(endpoint))

	result := imagesUsageRequest(t, handler, jwtService, endpoint.ID, admin)
	require.Equal(t, http.StatusOK, result.Code, result.Body.String())
	require.JSONEq(t, `[
		{"imageId":"sha256:redis","nodeName":"node-b","hiddenCount":0,"workloads":[
			{"type":"service","id":"svc-cache","name":"edge_cache"}
		]},
		{"imageId":"sha256:v2","nodeName":"node-a","hiddenCount":0,"workloads":[
			{"type":"service","id":"svc-web","name":"edge_web"}
		]},
		{"imageId":"sha256:v2","nodeName":"node-b","hiddenCount":0,"workloads":[
			{"type":"container","id":"c-tools","name":"tools","nodeName":"node-b"},
			{"type":"service","id":"svc-web","name":"edge_web"}
		]}
	]`, result.Body.String())

	result = imagesUsageRequest(t, handler, jwtService, endpoint.ID, reader)
	require.Equal(t, http.StatusOK, result.Code, result.Body.String())
	require.JSONEq(t, `[
		{"imageId":"sha256:redis","nodeName":"node-b","hiddenCount":1,"workloads":[]},
		{"imageId":"sha256:v2","nodeName":"node-a","hiddenCount":0,"workloads":[
			{"type":"service","id":"svc-web","name":"edge_web"}
		]},
		{"imageId":"sha256:v2","nodeName":"node-b","hiddenCount":0,"workloads":[
			{"type":"container","id":"c-tools","name":"tools","nodeName":"node-b"},
			{"type":"service","id":"svc-web","name":"edge_web"}
		]}
	]`, result.Body.String())
}
