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

// Create stores a new entry. Finished entries drop the oldest finished entries of
// their workload beyond RetainedPerWorkload; pending entries never do, so an
// update that turns out to change nothing cannot push out a real one.
func (service ServiceTx) Create(entry *portainer.ImageUpdateHistoryEntry) error {
	if err := service.Tx.CreateObject(BucketName, func(id uint64) (int, any) {
		entry.ID = portainer.ImageUpdateHistoryID(id)

		return int(entry.ID), entry
	}); err != nil {
		return err
	}

	return service.prune(entry)
}

// Update stores an entry and, once it is finished, applies the retention limit.
func (service ServiceTx) Update(ID portainer.ImageUpdateHistoryID, entry *portainer.ImageUpdateHistoryEntry) error {
	if err := service.BaseDataServiceTx.Update(ID, entry); err != nil {
		return err
	}

	return service.prune(entry)
}

// prune keeps the newest RetainedPerWorkload finished entries of the entry's workload.
func (service ServiceTx) prune(entry *portainer.ImageUpdateHistoryEntry) error {
	if entry.Outcome == portainer.ImageUpdateOutcomePending {
		return nil
	}

	entries, err := service.ReadByWorkload(entry.WorkloadKey)
	if err != nil {
		return err
	}

	finished := slices.DeleteFunc(entries, func(e portainer.ImageUpdateHistoryEntry) bool {
		return e.Outcome == portainer.ImageUpdateOutcomePending
	})
	for _, old := range finished[min(len(finished), RetainedPerWorkload):] {
		if err := service.Delete(old.ID); err != nil {
			return err
		}
	}

	return nil
}

// DeleteByStack removes the history of a deleted stack, so a stack re-created
// under the same name starts without it.
func (service ServiceTx) DeleteByStack(stackID portainer.StackID) error {
	return service.deleteWhere(func(entry portainer.ImageUpdateHistoryEntry) bool {
		return entry.StackID == stackID
	})
}

// DeleteByEnvironment removes the history of a deleted environment.
func (service ServiceTx) DeleteByEnvironment(environmentID portainer.EndpointID) error {
	return service.deleteWhere(func(entry portainer.ImageUpdateHistoryEntry) bool {
		return entry.EnvironmentID == environmentID
	})
}

func (service ServiceTx) deleteWhere(predicate func(portainer.ImageUpdateHistoryEntry) bool) error {
	entries, err := service.ReadAll(predicate)
	if err != nil {
		return err
	}

	for _, entry := range entries {
		if err := service.Delete(entry.ID); err != nil {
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
