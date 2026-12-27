package runs

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/dataservices/source"
	"github.com/portainer/portainer/api/datastore"
	gittypes "github.com/portainer/portainer/api/git/types"
	"github.com/portainer/portainer/api/http/security"

	"github.com/segmentio/encoding/json"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func getAs(t *testing.T, h *Handler, user *portainer.User, path string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequest(http.MethodGet, path, nil)
	req = req.WithContext(security.StoreTokenData(req, &portainer.TokenData{ID: user.ID}))
	req = req.WithContext(security.StoreRestrictedRequestContext(req, &security.RestrictedRequestContext{
		UserID:  user.ID,
		IsAdmin: user.Role == portainer.AdministratorRole,
		User:    user,
	}))

	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)

	return rr
}

func TestListAccess(t *testing.T) {
	t.Parallel()

	_, store := datastore.MustNewTestStore(t, true, false)
	admin := &portainer.User{ID: 1, Username: "admin", Role: portainer.AdministratorRole}
	user := &portainer.User{ID: 2, Username: "dev", Role: portainer.StandardUserRole}

	var publicSource, privateSource portainer.SourceID
	require.NoError(t, store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		require.NoError(t, tx.User().Create(admin))
		require.NoError(t, tx.User().Create(user))
		require.NoError(t, tx.EndpointGroup().Create(&portainer.EndpointGroup{ID: 1, Name: "Unassigned", UserAccessPolicies: portainer.UserAccessPolicies{}, TeamAccessPolicies: portainer.TeamAccessPolicies{}}))
		require.NoError(t, tx.Endpoint().Create(&portainer.Endpoint{ID: 4, Name: "dev", GroupID: 1, UserAccessPolicies: portainer.UserAccessPolicies{2: {}}, TeamAccessPolicies: portainer.TeamAccessPolicies{}}))
		require.NoError(t, tx.Endpoint().Create(&portainer.Endpoint{ID: 5, Name: "prod", GroupID: 1, UserAccessPolicies: portainer.UserAccessPolicies{}, TeamAccessPolicies: portainer.TeamAccessPolicies{}}))

		public := &portainer.Source{Name: "apps", Type: portainer.SourceTypeGit, Git: &gittypes.GitSource{URL: "https://github.com/org/apps"}, Public: true}
		require.NoError(t, tx.Source().Create(source.InsecureNewAdminContext(), public))
		publicSource = public.ID

		private := &portainer.Source{Name: "infra", Type: portainer.SourceTypeGit, Git: &gittypes.GitSource{URL: "https://github.com/org/infra"}, AdministratorsOnly: true}
		require.NoError(t, tx.Source().Create(source.InsecureNewAdminContext(), private))
		privateSource = private.ID

		now := time.Now().Unix()
		for _, run := range []portainer.GitOpsRun{
			{SourceID: publicSource, Kind: portainer.GitOpsRunSync, StartedAt: now, Items: []portainer.GitOpsRunItem{
				{Path: "web", EnvironmentID: 4, Status: portainer.GitOpsRunItemSuccess},
				{Path: "db", EnvironmentID: 5, Status: portainer.GitOpsRunItemFailed, Error: "boom"},
			}},
			{SourceID: publicSource, Kind: portainer.GitOpsRunDiscovery, StartedAt: now, Error: "cannot clone", Items: []portainer.GitOpsRunItem{}},
			{SourceID: privateSource, Kind: portainer.GitOpsRunSync, StartedAt: now, Items: []portainer.GitOpsRunItem{
				{Path: "web", EnvironmentID: 4, Status: portainer.GitOpsRunItemSuccess},
			}},
		} {
			if err := tx.GitOpsRun().Create(&run); err != nil {
				return err
			}
		}

		return nil
	}))

	h := NewHandler(store)

	var runs []Run
	rr := getAs(t, h, admin, "/gitops/runs")
	require.Equal(t, http.StatusOK, rr.Code)
	require.NoError(t, json.NewDecoder(rr.Body).Decode(&runs))
	require.Len(t, runs, 3)
	assert.Equal(t, "3", rr.Header().Get("X-Total-Count"))
	assert.Equal(t, "failed", string(runs[1].Status), "newest first; a run that could not inspect the repository failed")

	rr = getAs(t, h, user, "/gitops/runs")
	require.Equal(t, http.StatusOK, rr.Code)
	runs = nil
	require.NoError(t, json.NewDecoder(rr.Body).Decode(&runs))
	require.Len(t, runs, 1, "not the run of a source the user cannot read, nor a run without a workload they can see")
	require.Len(t, runs[0].Items, 1, "only the workload of an environment the user can access")
	assert.Equal(t, "web", runs[0].Items[0].Path)
	assert.Equal(t, "success", string(runs[0].Status))
	assert.Equal(t, "apps", runs[0].SourceName)

	rr = getAs(t, h, user, fmt.Sprintf("/gitops/runs/%d", 3))
	assert.Equal(t, http.StatusNotFound, rr.Code, "a run the user cannot see looks like one that does not exist")

	rr = getAs(t, h, admin, fmt.Sprintf("/gitops/runs?sourceId=%d&status=partial", publicSource))
	runs = nil
	require.NoError(t, json.NewDecoder(rr.Body).Decode(&runs))
	require.Len(t, runs, 1)
	assert.Equal(t, portainer.GitOpsRunID(1), runs[0].ID)
}
