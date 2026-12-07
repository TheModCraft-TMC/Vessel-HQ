package updatehistory

import (
	"context"
	"errors"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"

	"github.com/rs/zerolog/log"
)

const observedMessage = "The running digest changed without an update started by Vessel"

// Observe records an "observed" entry for every workload whose running digest
// differs from the digest the stack's last finished update left running. It
// skips the stack while an update by Vessel runs, workloads whose last update is
// pending or ended without a known digest, and workloads updated after
// checkedAt, the time their digests were read. Workloads without history have
// no baseline. It only writes when it found a change.
func (r *Recorder) Observe(stack *portainer.Stack, workloads []Workload, checkedAt time.Time) ([]portainer.ImageUpdateHistoryEntry, error) {
	if r == nil || r.store == nil || r.store.ImageUpdateHistory() == nil || stack == nil || len(workloads) == 0 {
		return nil, nil
	}

	state := r.acquire(stack.ID)
	defer r.release(stack.ID, state)

	if !state.mu.TryLock() {
		return nil, nil
	}
	defer state.mu.Unlock()

	r.mu.Lock()
	running := state.active > 0
	owned := make(map[string]bool, len(state.owners))
	for key := range state.owners {
		owned[key] = true
	}
	r.mu.Unlock()
	if running {
		// A deployment of the stack is in progress: what runs now may be its doing
		return nil, nil
	}

	newest := map[string]portainer.ImageUpdateHistoryEntry{}
	if err := r.store.ViewTx(func(tx dataservices.DataStoreTx) error {
		entries, err := tx.ImageUpdateHistory().ReadByStack(stack.ID)
		if err != nil {
			return err
		}

		for _, entry := range entries {
			if _, seen := newest[entry.WorkloadKey]; !seen && entry.EnvironmentID == stack.EndpointID {
				newest[entry.WorkloadKey] = entry
			}
		}

		return nil
	}); err != nil {
		return nil, err
	}

	now := r.now()
	var observed []portainer.ImageUpdateHistoryEntry
	for _, w := range workloads {
		if w.Digest == "" || !w.Converged || w.Failure != "" {
			continue
		}

		if owned[w.Key] {
			// An update by Vessel of this workload has not finished
			continue
		}

		last, ok := newest[w.Key]
		if !ok || last.Outcome == portainer.ImageUpdateOutcomePending || last.DeployedDigest == "" ||
			last.DeployedDigest == w.Digest ||
			last.StartedAt >= checkedAt.Unix() || last.FinishedAt >= checkedAt.Unix() {
			continue
		}

		observed = append(observed, portainer.ImageUpdateHistoryEntry{
			WorkloadKey:    w.Key,
			EnvironmentID:  stack.EndpointID,
			StackID:        stack.ID,
			StackName:      stack.Name,
			Workload:       w.Name,
			WorkloadKind:   w.Kind,
			Image:          w.Image,
			PreviousDigest: last.DeployedDigest,
			DeployedDigest: w.Digest,
			Trigger:        portainer.ImageUpdateTriggerObserved,
			Actor:          SystemActor,
			StartedAt:      now.Unix(),
			FinishedAt:     now.Unix(),
			Outcome:        portainer.ImageUpdateOutcomeObserved,
			Message:        observedMessage,
		})
	}

	if len(observed) == 0 {
		return nil, nil
	}

	err := r.store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		exists, err := stackExistsTx(tx, stack)
		if err != nil {
			return err
		}
		if !exists {
			// Deleted meanwhile, with its history
			return errStackGone
		}

		for i := range observed {
			if err := tx.ImageUpdateHistory().Create(&observed[i]); err != nil {
				return err
			}
		}

		return nil
	})
	if errors.Is(err, errStackGone) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	writeActivity(r.store, now, SystemActor, observed)
	log.Debug().Int("stack_id", int(stack.ID)).Int("count", len(observed)).Msg("recorded image changes not started by Vessel")

	return observed, nil
}

// ObserveRunning reads what a stack's services run across the cluster and
// records the changes Vessel did not start. Swarm stacks use it: the image check
// only sees the containers of the node it talks to, while the task list covers
// every node, and a service whose running tasks disagree is not observed.
func (r *Recorder) ObserveRunning(ctx context.Context, endpoint *portainer.Endpoint, stack *portainer.Stack) ([]portainer.ImageUpdateHistoryEntry, error) {
	if r == nil || r.inspector == nil || stack == nil {
		return nil, nil
	}

	checkedAt := r.now()
	workloads, err := r.inspector.Workloads(ctx, endpoint, stack)
	if err != nil {
		return nil, err
	}

	return r.Observe(stack, workloads, checkedAt)
}
