package datastore

import (
	"fmt"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/database/models"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/dataservices/version"

	"github.com/Masterminds/semver/v3"
)

// ErrNewerSchema is returned when the database was written by a newer
// Portainer than the schema this build supports.
type ErrNewerSchema struct {
	Found     string
	Supported string
}

func (e ErrNewerSchema) Error() string {
	return fmt.Sprintf(
		"the database was written by Portainer %s, newer than the Portainer %s schema this Vessel HQ build supports. "+
			"Nothing was changed. Start the newer Portainer again, or restore a backup taken with Portainer %s or older",
		e.Found, e.Supported, e.Supported,
	)
}

// checkSchemaVersion refuses a database from a newer Portainer before any
// service, default or migration writes to it. A database without a version
// record (new, or from a very old release) passes, as does an unparsable one,
// which the migrator reports as before.
func checkSchemaVersion(connection portainer.Connection) error {
	var v models.Version
	if err := connection.GetObject(version.BucketName, []byte("VERSION"), &v); err != nil {
		if dataservices.IsErrObjectNotFound(err) {
			return nil
		}

		return err
	}

	found, err := semver.NewVersion(v.SchemaVersion)
	if err != nil {
		return nil
	}

	if found.GreaterThan(semver.MustParse(portainer.APIVersion)) {
		return ErrNewerSchema{Found: v.SchemaVersion, Supported: portainer.APIVersion}
	}

	return nil
}
