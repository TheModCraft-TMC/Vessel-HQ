// Package gitopsrun stores the bounded history of GitOps runs.
package gitopsrun

import (
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
)

const (
	// BucketName represents the name of the bucket where this service stores data.
	BucketName = "gitops_runs"
	// Retained is the number of runs kept
	Retained = 500
	// RetainedFor is how long runs are kept
	RetainedFor = 90 * 24 * time.Hour
)

// Service persists GitOps runs.
type Service struct {
	dataservices.BaseDataService[portainer.GitOpsRun, portainer.GitOpsRunID]
}

// NewService creates a new instance of a service.
func NewService(connection portainer.Connection) (*Service, error) {
	if err := connection.SetServiceName(BucketName); err != nil {
		return nil, err
	}

	return &Service{
		BaseDataService: dataservices.BaseDataService[portainer.GitOpsRun, portainer.GitOpsRunID]{
			Bucket:     BucketName,
			Connection: connection,
		},
	}, nil
}

func (service *Service) Tx(tx portainer.Transaction) ServiceTx {
	return ServiceTx{
		BaseDataServiceTx: dataservices.BaseDataServiceTx[portainer.GitOpsRun, portainer.GitOpsRunID]{
			Bucket:     BucketName,
			Connection: service.Connection,
			Tx:         tx,
		},
		now: time.Now,
	}
}

// Create stores a new run; see ServiceTx.Create for retention.
func (service *Service) Create(run *portainer.GitOpsRun) error {
	return service.Connection.UpdateTx(func(tx portainer.Transaction) error {
		return service.Tx(tx).Create(run)
	})
}
