package stacksecretsync

import (
	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
)

type ServiceTx struct {
	dataservices.BaseDataServiceTx[portainer.StackSecretSync, portainer.StackID]
}

// Create stores the record of a stack, replacing an existing one
func (service ServiceTx) Create(record *portainer.StackSecretSync) error {
	return service.Tx.CreateObjectWithId(BucketName, int(record.StackID), record)
}
