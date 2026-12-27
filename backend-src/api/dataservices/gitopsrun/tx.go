package gitopsrun

import (
	"cmp"
	"slices"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
)

type ServiceTx struct {
	dataservices.BaseDataServiceTx[portainer.GitOpsRun, portainer.GitOpsRunID]
	now func() time.Time
}

// Create stores a new run, then drops runs older than RetainedFor and the oldest beyond
// Retained.
func (service ServiceTx) Create(run *portainer.GitOpsRun) error {
	if err := service.Tx.CreateObject(BucketName, func(id uint64) (int, any) {
		run.ID = portainer.GitOpsRunID(id)

		return int(run.ID), run
	}); err != nil {
		return err
	}

	return service.prune()
}

func (service ServiceTx) prune() error {
	runs, err := service.ReadAll()
	if err != nil {
		return err
	}

	// Newest first
	slices.SortFunc(runs, func(a, b portainer.GitOpsRun) int { return cmp.Compare(b.ID, a.ID) })

	now := time.Now
	if service.now != nil {
		now = service.now
	}
	cutoff := now().Add(-RetainedFor).Unix()

	for i, run := range runs {
		if i < Retained && run.StartedAt >= cutoff {
			continue
		}

		if err := service.Delete(run.ID); err != nil {
			return err
		}
	}

	return nil
}
