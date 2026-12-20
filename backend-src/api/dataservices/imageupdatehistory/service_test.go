package imageupdatehistory

import (
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/database"

	"github.com/stretchr/testify/require"
)

func newTestService(t *testing.T) *Service {
	t.Helper()

	connection, err := database.NewDatabase("boltdb", t.TempDir(), nil, false)
	require.NoError(t, err)
	require.NoError(t, connection.Open())
	t.Cleanup(func() { require.NoError(t, connection.Close()) })

	service, err := NewService(connection)
	require.NoError(t, err)

	return service
}

func TestCreateKeepsTheNewestEntriesPerWorkload(t *testing.T) {
	t.Parallel()

	service := newTestService(t)

	for i := range RetainedPerWorkload + 5 {
		require.NoError(t, service.Create(&portainer.ImageUpdateHistoryEntry{WorkloadKey: "1/web/app", StackID: 1, StartedAt: int64(1000 + i)}))
	}
	require.NoError(t, service.Create(&portainer.ImageUpdateHistoryEntry{WorkloadKey: "1/web/db", StackID: 1, StartedAt: 1}))

	app, err := service.ReadByWorkload("1/web/app")
	require.NoError(t, err)
	require.Len(t, app, RetainedPerWorkload)
	require.Equal(t, int64(1000+RetainedPerWorkload+4), app[0].StartedAt, "newest first")
	require.Equal(t, int64(1005), app[len(app)-1].StartedAt, "the oldest entries were dropped")

	db, err := service.ReadByWorkload("1/web/db")
	require.NoError(t, err)
	require.Len(t, db, 1, "other workloads keep their history")

	stack, err := service.ReadByStack(1)
	require.NoError(t, err)
	require.Len(t, stack, RetainedPerWorkload+1)

	none, err := service.ReadByStack(0)
	require.NoError(t, err)
	require.Empty(t, none)
}

func TestEntriesStartedInTheSameSecondKeepCreationOrder(t *testing.T) {
	t.Parallel()

	service := newTestService(t)

	first := &portainer.ImageUpdateHistoryEntry{WorkloadKey: "1/web/app", StartedAt: 5}
	second := &portainer.ImageUpdateHistoryEntry{WorkloadKey: "1/web/app", StartedAt: 5}
	require.NoError(t, service.Create(first))
	require.NoError(t, service.Create(second))

	entries, err := service.ReadByWorkload("1/web/app")
	require.NoError(t, err)
	require.Equal(t, []portainer.ImageUpdateHistoryID{second.ID, first.ID}, []portainer.ImageUpdateHistoryID{entries[0].ID, entries[1].ID})
}

func TestPendingEntriesNeitherPruneNorArePruned(t *testing.T) {
	t.Parallel()

	service := newTestService(t)

	for i := range RetainedPerWorkload {
		require.NoError(t, service.Create(&portainer.ImageUpdateHistoryEntry{WorkloadKey: "1/web/app", StartedAt: int64(i), Outcome: portainer.ImageUpdateOutcomeSuccess}))
	}

	// A new update starts: the 20 finished entries stay
	pending := &portainer.ImageUpdateHistoryEntry{WorkloadKey: "1/web/app", StartedAt: 100, Outcome: portainer.ImageUpdateOutcomePending}
	require.NoError(t, service.Create(pending))
	entries, err := service.ReadByWorkload("1/web/app")
	require.NoError(t, err)
	require.Len(t, entries, RetainedPerWorkload+1)

	// It changed nothing and is dropped: still 20 real entries
	require.NoError(t, service.Delete(pending.ID))
	entries, err = service.ReadByWorkload("1/web/app")
	require.NoError(t, err)
	require.Len(t, entries, RetainedPerWorkload)

	// Another one finishes and is kept: the oldest finished entry goes
	kept := &portainer.ImageUpdateHistoryEntry{WorkloadKey: "1/web/app", StartedAt: 101, Outcome: portainer.ImageUpdateOutcomePending}
	require.NoError(t, service.Create(kept))
	kept.Outcome = portainer.ImageUpdateOutcomeSuccess
	require.NoError(t, service.Update(kept.ID, kept))
	entries, err = service.ReadByWorkload("1/web/app")
	require.NoError(t, err)
	require.Len(t, entries, RetainedPerWorkload)
	require.Equal(t, kept.ID, entries[0].ID)
	require.Equal(t, int64(1), entries[len(entries)-1].StartedAt)
}

func TestDeleteByStackAndEnvironment(t *testing.T) {
	t.Parallel()

	service := newTestService(t)

	for _, entry := range []portainer.ImageUpdateHistoryEntry{
		{WorkloadKey: "1/web/app", EnvironmentID: 1, StackID: 1},
		{WorkloadKey: "1/web/db", EnvironmentID: 1, StackID: 1},
		{WorkloadKey: "1/api/app", EnvironmentID: 1, StackID: 2},
		{WorkloadKey: "2/web/app", EnvironmentID: 2, StackID: 3},
	} {
		require.NoError(t, service.Create(&entry))
	}

	require.NoError(t, service.DeleteByStack(1))
	all, err := service.ReadAll()
	require.NoError(t, err)
	require.Len(t, all, 2)

	require.NoError(t, service.DeleteByEnvironment(2))
	all, err = service.ReadAll()
	require.NoError(t, err)
	require.Len(t, all, 1)
	require.Equal(t, portainer.StackID(2), all[0].StackID)
}
