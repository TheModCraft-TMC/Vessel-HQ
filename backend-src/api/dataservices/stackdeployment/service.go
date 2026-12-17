// Package stackdeployment stores the bounded deployment history of stacks and the
// copies of the files each deployment used.
package stackdeployment

import (
	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
)

const (
	// BucketName is the bucket of the history entries.
	BucketName = "stack_deployment_history"
	// FilesBucketName is the bucket of the stored file copies, keyed by stack and
	// files hash, so that listing entries never decodes file contents and entries
	// with the same files share one copy.
	FilesBucketName = "stack_deployment_files"
	// RetainedPerStack is the number of finished entries kept for each stack.
	RetainedPerStack = 20
)

// Service persists stack deployment history entries and their file copies.
type Service struct {
	dataservices.BaseDataService[portainer.StackDeployment, portainer.StackDeploymentID]
}

// NewService creates a new instance of a service.
func NewService(connection portainer.Connection) (*Service, error) {
	if err := connection.SetServiceName(BucketName); err != nil {
		return nil, err
	}

	if err := connection.SetServiceName(FilesBucketName); err != nil {
		return nil, err
	}

	return &Service{
		BaseDataService: dataservices.BaseDataService[portainer.StackDeployment, portainer.StackDeploymentID]{
			Bucket:     BucketName,
			Connection: connection,
		},
	}, nil
}

func (service *Service) Tx(tx portainer.Transaction) ServiceTx {
	return ServiceTx{
		BaseDataServiceTx: dataservices.BaseDataServiceTx[portainer.StackDeployment, portainer.StackDeploymentID]{
			Bucket:     BucketName,
			Connection: service.Connection,
			Tx:         tx,
		},
	}
}

func (service *Service) update(fn func(tx ServiceTx) error) error {
	return service.Connection.UpdateTx(func(tx portainer.Transaction) error {
		return fn(service.Tx(tx))
	})
}

// Create stores a new entry; see ServiceTx.Create for retention.
func (service *Service) Create(entry *portainer.StackDeployment) error {
	return service.update(func(tx ServiceTx) error { return tx.Create(entry) })
}

// Update stores an entry; see ServiceTx.Update for retention.
func (service *Service) Update(ID portainer.StackDeploymentID, entry *portainer.StackDeployment) error {
	return service.update(func(tx ServiceTx) error { return tx.Update(ID, entry) })
}

// Import stores an entry as it is, without applying the retention limit.
func (service *Service) Import(entry *portainer.StackDeployment) error {
	return service.BaseDataService.Update(entry.ID, entry)
}

// Delete removes an entry, and its file copy when no other entry uses it.
func (service *Service) Delete(ID portainer.StackDeploymentID) error {
	return service.update(func(tx ServiceTx) error { return tx.Delete(ID) })
}

// SaveFiles stores a copy of a stack's files.
func (service *Service) SaveFiles(files *portainer.StackDeploymentFiles) error {
	return service.update(func(tx ServiceTx) error { return tx.SaveFiles(files) })
}

// ReadFiles returns the stored copy of a stack's files with the given hash.
func (service *Service) ReadFiles(stackID portainer.StackID, filesHash string) (*portainer.StackDeploymentFiles, error) {
	var files *portainer.StackDeploymentFiles

	err := service.Connection.ViewTx(func(tx portainer.Transaction) error {
		var err error
		files, err = service.Tx(tx).ReadFiles(stackID, filesHash)

		return err
	})

	return files, err
}

// HasFiles tells whether a copy of a stack's files with the given hash is stored.
func (service *Service) HasFiles(stackID portainer.StackID, filesHash string) (bool, error) {
	var exists bool

	err := service.Connection.ViewTx(func(tx portainer.Transaction) error {
		var err error
		exists, err = service.Tx(tx).HasFiles(stackID, filesHash)

		return err
	})

	return exists, err
}

// ReadAllFiles returns every stored file copy, for exports.
func (service *Service) ReadAllFiles() ([]portainer.StackDeploymentFiles, error) {
	var files []portainer.StackDeploymentFiles

	err := service.Connection.ViewTx(func(tx portainer.Transaction) error {
		var err error
		files, err = service.Tx(tx).ReadAllFiles()

		return err
	})

	return files, err
}

// ReadByStack returns the entries of one stack, newest first.
func (service *Service) ReadByStack(stackID portainer.StackID) ([]portainer.StackDeployment, error) {
	var entries []portainer.StackDeployment

	err := service.Connection.ViewTx(func(tx portainer.Transaction) error {
		var err error
		entries, err = service.Tx(tx).ReadByStack(stackID)

		return err
	})

	return entries, err
}

// DeleteByStack removes the history of a stack.
func (service *Service) DeleteByStack(stackID portainer.StackID) error {
	return service.update(func(tx ServiceTx) error { return tx.DeleteByStack(stackID) })
}
