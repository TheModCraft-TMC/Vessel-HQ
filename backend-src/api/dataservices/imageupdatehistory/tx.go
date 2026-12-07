package imageupdatehistory

import (
	"cmp"
	"slices"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
)

type ServiceTx struct {
	dataservices.BaseDataServiceTx[portainer.ImageUpdateHistoryEntry, portainer.ImageUpdateHistoryID]
}

// Create stores a new entry and drops the oldest entries of its workload beyond RetainedPerWorkload.
func (service ServiceTx) Create(entry *portainer.ImageUpdateHistoryEntry) error {
	if err := service.Tx.CreateObject(BucketName, func(id uint64) (int, any) {
		entry.ID = portainer.ImageUpdateHistoryID(id)

		return int(entry.ID), entry
	}); err != nil {
		return err
	}

	entries, err := service.ReadByWorkload(entry.WorkloadKey)
	if err != nil {
		return err
	}

	for _, old := range entries[min(len(entries), RetainedPerWorkload):] {
		if err := service.Delete(old.ID); err != nil {
			return err
		}
	}

	return nil
}

// ReadByWorkload returns the entries of one workload, newest first.
func (service ServiceTx) ReadByWorkload(workloadKey string) ([]portainer.ImageUpdateHistoryEntry, error) {
	entries, err := service.ReadAll(func(entry portainer.ImageUpdateHistoryEntry) bool {
		return entry.WorkloadKey == workloadKey
	})
	if err != nil {
		return nil, err
	}

	sortNewestFirst(entries)

	return entries, nil
}

// ReadByStack returns the entries of one stack, newest first. A stack re-created
// under the same name gets a new identifier and does not see the old history.
func (service ServiceTx) ReadByStack(stackID portainer.StackID) ([]portainer.ImageUpdateHistoryEntry, error) {
	entries, err := service.ReadAll(func(entry portainer.ImageUpdateHistoryEntry) bool {
		return entry.StackID == stackID && stackID != 0
	})
	if err != nil {
		return nil, err
	}

	sortNewestFirst(entries)

	return entries, nil
}

// sortNewestFirst orders by start time, then by identifier for entries started in the same second.
func sortNewestFirst(entries []portainer.ImageUpdateHistoryEntry) {
	slices.SortFunc(entries, func(a, b portainer.ImageUpdateHistoryEntry) int {
		return cmp.Or(cmp.Compare(b.StartedAt, a.StartedAt), cmp.Compare(b.ID, a.ID))
	})
}
