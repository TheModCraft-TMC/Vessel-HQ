// Package stacksecretsync stores the background sync status of stacks' secret mappings: Vault
// versions and states, never secret values.
package stacksecretsync

import (
	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
)

// BucketName is the bucket of the sync status records, keyed by stack ID
const BucketName = "stack_secret_sync"

// Service persists the sync status of stacks' secret mappings
type Service struct {
	dataservices.BaseDataService[portainer.StackSecretSync, portainer.StackID]
}

// NewService creates a new instance of a service
func NewService(connection portainer.Connection) (*Service, error) {
	if err := connection.SetServiceName(BucketName); err != nil {
		return nil, err
	}

	return &Service{
		BaseDataService: dataservices.BaseDataService[portainer.StackSecretSync, portainer.StackID]{
			Bucket:     BucketName,
			Connection: connection,
		},
	}, nil
}

func (service *Service) Tx(tx portainer.Transaction) ServiceTx {
	return ServiceTx{
		BaseDataServiceTx: dataservices.BaseDataServiceTx[portainer.StackSecretSync, portainer.StackID]{
			Bucket:     BucketName,
			Connection: service.Connection,
			Tx:         tx,
		},
	}
}

// Create stores the record of a stack, replacing an existing one
func (service *Service) Create(record *portainer.StackSecretSync) error {
	return service.Connection.UpdateTx(func(tx portainer.Transaction) error {
		return service.Tx(tx).Create(record)
	})
}
