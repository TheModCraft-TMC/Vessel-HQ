package runs

import (
	"testing"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/dataservices/source"
	"github.com/portainer/portainer/api/datastore"
	gittypes "github.com/portainer/portainer/api/git/types"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSync(t *testing.T) {
	t.Parallel()

	_, store := datastore.MustNewTestStore(t, true, false)
	src := &portainer.Source{Name: "infra", Type: portainer.SourceTypeGit, Git: &gittypes.GitSource{
		URL:            "https://github.com/org/infra",
		Authentication: &gittypes.GitAuthentication{Username: "bot", Password: "secret"},
	}}
	require.NoError(t, store.Source().Create(source.InsecureNewAdminContext(), src))

	started := time.Now().Add(-time.Hour).Truncate(time.Second)
	require.NoError(t, store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		for _, entry := range []portainer.StackDeployment{
			{StackID: 1, StackName: "web", EnvironmentID: 4, Trigger: portainer.StackDeploymentTriggerGitOps, StartedAt: started.Unix() + 1, Outcome: portainer.StackDeploymentOutcomeSuccess, Commit: "c2", EntryPoint: "apps/web/compose.yaml", ReferenceName: "refs/heads/main"},
			{StackID: 2, StackName: "api", EnvironmentID: 4, Trigger: portainer.StackDeploymentTriggerGitOps, StartedAt: started.Unix() + 2, Outcome: portainer.StackDeploymentOutcomeFailed, Message: "image not found", Commit: "c2"},
			{StackID: 3, StackName: "old", EnvironmentID: 4, Trigger: portainer.StackDeploymentTriggerGitOps, StartedAt: started.Unix() - 10, Outcome: portainer.StackDeploymentOutcomeSuccess},
			{StackID: 3, StackName: "old", EnvironmentID: 4, Trigger: portainer.StackDeploymentTriggerManual, StartedAt: started.Unix() + 3, Outcome: portainer.StackDeploymentOutcomeSuccess},
		} {
			if err := tx.StackDeployment().Create(&entry); err != nil {
				return err
			}
		}

		return nil
	}))

	recorder := NewRecorder(store)
	recorder.now = func() time.Time { return started.Add(time.Minute) }

	require.NoError(t, recorder.Sync(src.ID, started, []portainer.StackID{1, 2, 3}))

	runs, err := store.GitOpsRun().ReadAll()
	require.NoError(t, err)
	require.Len(t, runs, 1)

	run := runs[0]
	assert.Equal(t, portainer.GitOpsRunSync, run.Kind)
	assert.Equal(t, "https://github.com/org/infra", run.RepositoryURL, "no credentials")
	assert.Equal(t, "c2", run.Commit)
	assert.Equal(t, "refs/heads/main", run.ReferenceName)
	require.Len(t, run.Items, 2, "a stack the poll did not redeploy is not an item")
	assert.Equal(t, portainer.GitOpsRunItemSuccess, run.Items[0].Status)
	assert.Equal(t, "apps/web/compose.yaml", run.Items[0].Path)
	assert.Equal(t, portainer.GitOpsRunItemFailed, run.Items[1].Status)
	assert.Equal(t, "image not found", run.Items[1].Error)
	assert.Equal(t, StatusPartial, RunStatus(run))

	require.NoError(t, recorder.Sync(src.ID, started.Add(30*time.Minute), []portainer.StackID{1, 2}))
	runs, err = store.GitOpsRun().ReadAll()
	require.NoError(t, err)
	assert.Len(t, runs, 1, "a poll that deployed nothing is not recorded")
}

func TestDiscoveryResolve(t *testing.T) {
	t.Parallel()

	_, store := datastore.MustNewTestStore(t, true, false)
	src := &portainer.Source{
		ID:        3,
		Name:      "infra",
		Type:      portainer.SourceTypeGit,
		Git:       &gittypes.GitSource{URL: "https://github.com/org/infra"},
		Discovery: &portainer.GitOpsDiscovery{ReferenceName: "refs/heads/main"},
	}
	started := time.Now().Add(-time.Hour).Truncate(time.Second)

	recorder := NewRecorder(store)
	require.NoError(t, recorder.Discovery(src, portainer.StackDeploymentTriggerWebhook, "c3", started, []portainer.GitOpsRunItem{
		{Path: "apps/web", EnvironmentID: 4, StackID: 7, Status: portainer.GitOpsRunItemPending},
		{Path: "apps/bad", Status: portainer.GitOpsRunItemInvalid, Error: "unknown target"},
	}, nil))

	runs, err := store.GitOpsRun().ReadAll()
	require.NoError(t, err)
	require.Len(t, runs, 1)
	run := runs[0]
	assert.Equal(t, StatusRunning, RunStatus(run), "the stack is still deploying")

	// The stack's deployment finishes
	require.NoError(t, store.StackDeployment().Create(&portainer.StackDeployment{StackID: 7, StackName: "apps-web", Action: portainer.StackDeploymentActionCreate, StartedAt: started.Unix() + 5, Outcome: portainer.StackDeploymentOutcomeSuccess}))

	require.NoError(t, store.ViewTx(func(tx dataservices.DataStoreTx) error {
		return Resolve(tx, &run)
	}))
	assert.Equal(t, portainer.GitOpsRunItemSuccess, run.Items[0].Status)
	assert.Equal(t, "apps-web", run.Items[0].StackName)
	assert.NotZero(t, run.Items[0].DeploymentID)
	assert.Equal(t, StatusPartial, RunStatus(run))
}

func TestRetention(t *testing.T) {
	t.Parallel()

	_, store := datastore.MustNewTestStore(t, true, false)
	now := time.Now()

	require.NoError(t, store.GitOpsRun().Create(&portainer.GitOpsRun{StartedAt: now.Add(-100 * 24 * time.Hour).Unix(), Items: []portainer.GitOpsRunItem{}}))
	require.NoError(t, store.GitOpsRun().Create(&portainer.GitOpsRun{StartedAt: now.Unix(), Items: []portainer.GitOpsRunItem{}}))

	runs, err := store.GitOpsRun().ReadAll()
	require.NoError(t, err)
	require.Len(t, runs, 1, "a run older than 90 days is dropped")
	assert.Equal(t, now.Unix(), runs[0].StartedAt)
}
