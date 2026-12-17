package stackdeployment

import (
	"cmp"
	"slices"
	"strconv"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
)

type ServiceTx struct {
	dataservices.BaseDataServiceTx[portainer.StackDeployment, portainer.StackDeploymentID]
}

// Create stores a new entry. Finished entries drop the oldest finished entries of
// their stack beyond RetainedPerStack; pending entries never do.
func (service ServiceTx) Create(entry *portainer.StackDeployment) error {
	if err := service.Tx.CreateObject(BucketName, func(id uint64) (int, any) {
		entry.ID = portainer.StackDeploymentID(id)

		return int(entry.ID), entry
	}); err != nil {
		return err
	}

	return service.prune(entry)
}

// Update stores an entry and, once it is finished, applies the retention limit.
func (service ServiceTx) Update(ID portainer.StackDeploymentID, entry *portainer.StackDeployment) error {
	if err := service.BaseDataServiceTx.Update(ID, entry); err != nil {
		return err
	}

	return service.prune(entry)
}

// Delete removes an entry, and its file copy when no other entry of the stack uses it.
func (service ServiceTx) Delete(ID portainer.StackDeploymentID) error {
	entry, err := service.Read(ID)
	if err != nil {
		return err
	}

	if err := service.BaseDataServiceTx.Delete(ID); err != nil {
		return err
	}

	if !entry.FilesStored {
		return nil
	}

	users, err := service.ReadAll(func(e portainer.StackDeployment) bool {
		return e.StackID == entry.StackID && e.FilesStored && e.FilesHash == entry.FilesHash
	})
	if err != nil || len(users) > 0 {
		return err
	}

	return service.deleteFiles(entry.StackID, entry.FilesHash)
}

func filesKey(stackID portainer.StackID, filesHash string) []byte {
	return []byte(strconv.Itoa(int(stackID)) + "/" + filesHash)
}

// SaveFiles stores a copy of a stack's files under their hash.
func (service ServiceTx) SaveFiles(files *portainer.StackDeploymentFiles) error {
	return service.Tx.UpdateObject(FilesBucketName, filesKey(files.StackID, files.FilesHash), files)
}

// ReadFiles returns the stored copy of a stack's files with the given hash.
func (service ServiceTx) ReadFiles(stackID portainer.StackID, filesHash string) (*portainer.StackDeploymentFiles, error) {
	return dataservices.Read[portainer.StackDeploymentFiles](service.Tx, FilesBucketName, filesKey(stackID, filesHash))
}

// HasFiles tells whether a copy of a stack's files with the given hash is stored.
func (service ServiceTx) HasFiles(stackID portainer.StackID, filesHash string) (bool, error) {
	return service.Tx.KeyExists(FilesBucketName, filesKey(stackID, filesHash))
}

func (service ServiceTx) deleteFiles(stackID portainer.StackID, filesHash string) error {
	exists, err := service.HasFiles(stackID, filesHash)
	if err != nil || !exists {
		return err
	}

	return service.Tx.DeleteObject(FilesBucketName, filesKey(stackID, filesHash))
}

// ReadAllFiles returns every stored file copy.
func (service ServiceTx) ReadAllFiles() ([]portainer.StackDeploymentFiles, error) {
	files := make([]portainer.StackDeploymentFiles, 0)

	return files, service.Tx.GetAll(FilesBucketName, new(portainer.StackDeploymentFiles), dataservices.AppendFn(&files))
}

// prune keeps the newest RetainedPerStack finished entries of the entry's stack.
func (service ServiceTx) prune(entry *portainer.StackDeployment) error {
	if entry.Outcome == portainer.StackDeploymentOutcomePending {
		return nil
	}

	entries, err := service.ReadByStack(entry.StackID)
	if err != nil {
		return err
	}

	finished := slices.DeleteFunc(entries, func(e portainer.StackDeployment) bool {
		return e.Outcome == portainer.StackDeploymentOutcomePending
	})
	for _, old := range finished[min(len(finished), RetainedPerStack):] {
		if err := service.Delete(old.ID); err != nil {
			return err
		}
	}

	return nil
}

// DeleteByStack removes the history of a deleted stack and its file copies, so a
// stack re-created under the same name starts without it.
func (service ServiceTx) DeleteByStack(stackID portainer.StackID) error {
	entries, err := service.ReadAll(func(entry portainer.StackDeployment) bool {
		return entry.StackID == stackID
	})
	if err != nil {
		return err
	}

	hashes := map[string]bool{}
	for _, entry := range entries {
		if err := service.BaseDataServiceTx.Delete(entry.ID); err != nil {
			return err
		}

		if entry.FilesStored {
			hashes[entry.FilesHash] = true
		}
	}

	for hash := range hashes {
		if err := service.deleteFiles(stackID, hash); err != nil {
			return err
		}
	}

	return nil
}

// ReadByStack returns the entries of one stack, newest first.
func (service ServiceTx) ReadByStack(stackID portainer.StackID) ([]portainer.StackDeployment, error) {
	entries, err := service.ReadAll(func(entry portainer.StackDeployment) bool {
		return entry.StackID == stackID && stackID != 0
	})
	if err != nil {
		return nil, err
	}

	slices.SortFunc(entries, func(a, b portainer.StackDeployment) int {
		return cmp.Or(cmp.Compare(b.StartedAt, a.StartedAt), cmp.Compare(b.ID, a.ID))
	})

	return entries, nil
}
