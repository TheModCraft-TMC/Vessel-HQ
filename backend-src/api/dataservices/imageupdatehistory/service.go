// Package imageupdatehistory stores the bounded image update history of workloads.
package imageupdatehistory

import (
	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
)

const (
	// BucketName represents the name of the bucket where this service stores data.
	BucketName = "image_update_history"
	// RetainedPerWorkload is the number of entries kept for each workload key.
	RetainedPerWorkload = 20
)

// Service persists image update history entries.
type Service struct {
	dataservices.BaseDataService[portainer.ImageUpdateHistoryEntry, portainer.ImageUpdateHistoryID]
}

// NewService creates a new instance of a service.
func NewService(connection portainer.Connection) (*Service, error) {
	if err := connection.SetServiceName(BucketName); err != nil {
		return nil, err
	}

	return &Service{
		BaseDataService: dataservices.BaseDataService[portainer.ImageUpdateHistoryEntry, portainer.ImageUpdateHistoryID]{
			Bucket:     BucketName,
			Connection: connection,
		},
	}, nil
}

func (service *Service) Tx(tx portainer.Transaction) ServiceTx {
	return ServiceTx{
		BaseDataServiceTx: dataservices.BaseDataServiceTx[portainer.ImageUpdateHistoryEntry, portainer.ImageUpdateHistoryID]{
			Bucket:     BucketName,
			Connection: service.Connection,
			Tx:         tx,
		},
	}
}

// Create stores a new entry; see ServiceTx.Create for retention.
func (service *Service) Create(entry *portainer.ImageUpdateHistoryEntry) error {
	return service.Connection.UpdateTx(func(tx portainer.Transaction) error {
		return service.Tx(tx).Create(entry)
	})
}

// Update stores an entry; see ServiceTx.Update for retention.
func (service *Service) Update(ID portainer.ImageUpdateHistoryID, entry *portainer.ImageUpdateHistoryEntry) error {
	return service.Connection.UpdateTx(func(tx portainer.Transaction) error {
		return service.Tx(tx).Update(ID, entry)
	})
}

// DeleteByStack removes the history of a stack.
func (service *Service) DeleteByStack(stackID portainer.StackID) error {
	return service.Connection.UpdateTx(func(tx portainer.Transaction) error {
		return service.Tx(tx).DeleteByStack(stackID)
	})
}

// DeleteByEnvironment removes the history of an environment.
func (service *Service) DeleteByEnvironment(environmentID portainer.EndpointID) error {
	return service.Connection.UpdateTx(func(tx portainer.Transaction) error {
		return service.Tx(tx).DeleteByEnvironment(environmentID)
	})
}

// ReadByWorkload returns the entries of one workload, newest first.
func (service *Service) ReadByWorkload(workloadKey string) ([]portainer.ImageUpdateHistoryEntry, error) {
	var entries []portainer.ImageUpdateHistoryEntry

	err := service.Connection.ViewTx(func(tx portainer.Transaction) error {
		var err error
		entries, err = service.Tx(tx).ReadByWorkload(workloadKey)

		return err
	})

	return entries, err
}

// ReadByStack returns the entries of one stack, newest first.
func (service *Service) ReadByStack(stackID portainer.StackID) ([]portainer.ImageUpdateHistoryEntry, error) {
	var entries []portainer.ImageUpdateHistoryEntry

	err := service.Connection.ViewTx(func(tx portainer.Transaction) error {
		var err error
		entries, err = service.Tx(tx).ReadByStack(stackID)

		return err
	})

	return entries, err
}
