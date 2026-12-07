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
