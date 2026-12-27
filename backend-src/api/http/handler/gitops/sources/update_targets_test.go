package sources

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/datastore"
	gittypes "github.com/portainer/portainer/api/git/types"

	"github.com/segmentio/encoding/json"
	"github.com/stretchr/testify/require"
)

func putTargets(t *testing.T, h *Handler, srcID portainer.SourceID, payload SourceTargetsUpdatePayload) *httptest.ResponseRecorder {
	t.Helper()

	body, err := json.Marshal(payload)
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/gitops/sources/%d/targets", srcID), bytes.NewReader(body))
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, withSecurityContext(req, 1))

	return rr
}

func TestGitSourceUpdateTargets(t *testing.T) {
	t.Parallel()
	_, store := datastore.MustNewTestStore(t, false, true)

	var srcID portainer.SourceID
	require.NoError(t, store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		src := &portainer.Source{Name: "infra", Type: portainer.SourceTypeGit, Git: &gittypes.GitSource{
			URL:            "https://github.com/org/infra",
			Authentication: &gittypes.GitAuthentication{Username: "bot", Password: "secret"},
		}}
		require.NoError(t, tx.Source().Create(adminUserContext, src))
		srcID = src.ID

		require.NoError(t, tx.Endpoint().Create(&portainer.Endpoint{ID: 4, Name: "node4", Type: portainer.AgentOnDockerEnvironment}))

		return tx.User().Create(&portainer.User{ID: 1, Role: portainer.AdministratorRole})
	}))

	h := newTestHandler(t, store)

	rr := putTargets(t, h, srcID, SourceTargetsUpdatePayload{
		Targets:       []portainer.GitOpsTarget{{Name: "Node4", Aliases: []string{"edge"}, EnvironmentID: 4}},
		DefaultTarget: "edge",
	})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())

	var src portainer.Source
	require.NoError(t, json.NewDecoder(rr.Body).Decode(&src))
	require.Equal(t, []portainer.GitOpsTarget{{Name: "node4", Aliases: []string{"edge"}, EnvironmentID: 4}}, src.Targets)
	require.Equal(t, "node4", src.DefaultTarget)
	require.Empty(t, src.Git.Authentication.Password, "the response carries no password")

	stored, err := store.Source().Read(adminUserContext, srcID)
	require.NoError(t, err)
	require.Equal(t, "node4", stored.DefaultTarget)
	require.Equal(t, "secret", stored.Git.Authentication.Password, "saving targets keeps the credentials")

	rr = putTargets(t, h, srcID, SourceTargetsUpdatePayload{Targets: []portainer.GitOpsTarget{{Name: "gone", EnvironmentID: 9}}})
	require.Equal(t, http.StatusBadRequest, rr.Code, "an environment that does not exist")

	stored, err = store.Source().Read(adminUserContext, srcID)
	require.NoError(t, err)
	require.Len(t, stored.Targets, 1, "a refused update changes nothing")

	rr = putTargets(t, h, srcID, SourceTargetsUpdatePayload{})
	require.Equal(t, http.StatusOK, rr.Code)

	stored, err = store.Source().Read(adminUserContext, srcID)
	require.NoError(t, err)
	require.Empty(t, stored.Targets)
	require.Empty(t, stored.DefaultTarget)
}
