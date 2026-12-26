package datastore

import (
	"os"
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/database"
	"github.com/portainer/portainer/api/database/models"
	"github.com/portainer/portainer/api/filesystem"

	"github.com/stretchr/testify/require"
)

// reopen closes store and opens its files again as a new process would.
func reopen(t *testing.T, store *Store) (*Store, error) {
	t.Helper()
	path := store.connection.GetStorePath()
	require.NoError(t, store.Close())

	fileService, err := filesystem.NewService(path, "")
	require.NoError(t, err)
	connection, err := database.NewDatabase("boltdb", path, nil, false)
	require.NoError(t, err)

	reopened := NewStore(store.flags, fileService, connection)
	_, err = reopened.Open()
	t.Cleanup(func() { _ = reopened.Close() })

	return reopened, err
}

func writeSchema(t *testing.T, store *Store, schema string) {
	t.Helper()
	require.NoError(t, store.VersionService.UpdateVersion(&models.Version{
		SchemaVersion: schema,
		Edition:       int(portainer.PortainerCE),
	}))
}

func TestOpenRefusesANewerSchemaWithoutWriting(t *testing.T) {
	_, store, _, err := NewTestStore(t, true, false)
	require.NoError(t, err)
	writeSchema(t, store, "2.45.6")
	dbFile := store.connection.GetDatabaseFilePath()

	path := store.connection.GetStorePath()
	require.NoError(t, store.Close())
	before, err := os.ReadFile(dbFile)
	require.NoError(t, err)

	fileService, err := filesystem.NewService(path, "")
	require.NoError(t, err)
	connection, err := database.NewDatabase("boltdb", path, nil, false)
	require.NoError(t, err)
	_, err = NewStore(store.flags, fileService, connection).Open()

	var newer ErrNewerSchema
	require.ErrorAs(t, err, &newer)
	require.Equal(t, "2.45.6", newer.Found)
	require.Equal(t, portainer.APIVersion, newer.Supported)
	require.ErrorContains(t, err, "Nothing was changed")
	require.NoError(t, connection.Close())

	after, err := os.ReadFile(dbFile)
	require.NoError(t, err)
	require.Equal(t, before, after)
}

func TestOpenAcceptsTheCurrentAndOlderSchemas(t *testing.T) {
	for _, schema := range []string{portainer.APIVersion, "2.39.0", "not-a-version"} {
		t.Run(schema, func(t *testing.T) {
			_, store, _, err := NewTestStore(t, true, false)
			require.NoError(t, err)
			writeSchema(t, store, schema)

			_, err = reopen(t, store)
			require.NoError(t, err)
		})
	}
}

func TestOpenAcceptsANewDatabase(t *testing.T) {
	isNew, store, teardown, err := NewTestStore(t, false, false)
	require.NoError(t, err)
	t.Cleanup(teardown)
	require.True(t, isNew)
	require.NotNil(t, store)
}
