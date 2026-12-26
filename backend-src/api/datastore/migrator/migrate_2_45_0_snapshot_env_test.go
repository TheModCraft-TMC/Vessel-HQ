package migrator

import (
	"encoding/json"
	"testing"

	"github.com/portainer/portainer/api/database/boltdb"
	"github.com/portainer/portainer/api/dataservices/snapshot"
	"github.com/portainer/portainer/api/logs"

	"github.com/stretchr/testify/require"
)

func TestStripSnapshotContainerEnv_2_45_0(t *testing.T) {
	t.Parallel()

	const secretValue = "synthetic-vault-value-408"

	conn := &boltdb.DbConnection{Path: t.TempDir()}
	require.NoError(t, conn.Open())
	defer logs.CloseAndLogErr(conn)

	snapshotSvc, err := snapshot.NewService(conn)
	require.NoError(t, err)

	// A snapshot as older versions stored it: container Env included
	legacy := map[string]any{
		"EndpointId": 1,
		"Docker": map[string]any{
			"ContainerCount": 1,
			"DockerSnapshotRaw": map[string]any{
				"Containers": []any{map[string]any{
					"Id":    "abc",
					"Names": []string{"/app"},
					"Env":   []string{"DATABASE_PASSWORD=" + secretValue, "PATH=/usr/bin"},
				}},
			},
		},
	}
	require.NoError(t, conn.CreateObjectWithId(snapshot.BucketName, 1, legacy))
	require.NoError(t, conn.CreateObjectWithId(snapshot.BucketName, 2, map[string]any{"EndpointId": 2, "Kubernetes": map[string]any{"NodeCount": 3}}))

	require.Contains(t, storedSnapshotJSON(t, conn, 1), secretValue, "fixture must hold the value before the migration")

	m := NewMigrator(&MigratorParameters{SnapshotService: snapshotSvc})
	require.NoError(t, m.stripSnapshotContainerEnv_2_45_0())

	stored := storedSnapshotJSON(t, conn, 1)
	require.NotContains(t, stored, secretValue)
	require.NotContains(t, stored, `"Env"`)

	migrated, err := snapshotSvc.Read(1)
	require.NoError(t, err)
	require.Len(t, migrated.Docker.SnapshotRaw.Containers, 1)
	require.Equal(t, "abc", migrated.Docker.SnapshotRaw.Containers[0].ID)
	require.Equal(t, []string{"/app"}, migrated.Docker.SnapshotRaw.Containers[0].Names)
	require.Equal(t, 1, migrated.Docker.ContainerCount)

	k8s, err := snapshotSvc.Read(2)
	require.NoError(t, err)
	require.Equal(t, 3, k8s.Kubernetes.NodeCount)

	// Running it again changes nothing
	require.NoError(t, m.stripSnapshotContainerEnv_2_45_0())
	require.Equal(t, stored, storedSnapshotJSON(t, conn, 1))
}

func storedSnapshotJSON(t *testing.T, conn *boltdb.DbConnection, id int) string {
	t.Helper()

	var raw map[string]any
	require.NoError(t, conn.GetObject(snapshot.BucketName, conn.ConvertToKey(id), &raw))

	data, err := json.Marshal(raw)
	require.NoError(t, err)

	return string(data)
}
