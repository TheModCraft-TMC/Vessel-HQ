package updatehistory

import (
	"context"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
)

const (
	observedMessage = "The running digest changed without an update started by Vessel"
	// stalePendingAfter lets a pending entry that was never finalized stop hiding changes.
	stalePendingAfter = 30 * time.Minute
)

// ObserveStack reads the stack's workloads and records the changes Vessel did not start.
func ObserveStack(ctx context.Context, store dataservices.DataStore, inspector Inspector, endpoint *portainer.Endpoint, stack *portainer.Stack) error {
	if inspector == nil {
		return nil
	}

	workloads, err := inspector.Workloads(ctx, endpoint, stack)
	if err != nil {
		return err
	}

	_, err = Observe(store, stack, workloads, time.Now())

	return err
}

// Observe records an "observed" entry for every workload whose running digest
// differs from the last digest recorded for it while no update started by Vessel
// is in progress. Workloads without recorded history have no baseline and are skipped.
func Observe(store dataservices.DataStore, stack *portainer.Stack, workloads []Workload, now time.Time) ([]portainer.ImageUpdateHistoryEntry, error) {
	if store == nil || store.ImageUpdateHistory() == nil || stack == nil {
		return nil, nil
	}

	var observed []portainer.ImageUpdateHistoryEntry
	err := store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		observed = nil
		for _, w := range workloads {
			if w.Digest == "" || !w.Converged || w.Failure != "" {
				continue
			}

			entries, err := tx.ImageUpdateHistory().ReadByWorkload(w.Key)
			if err != nil {
				return err
			}

			last, ok := lastKnownDigest(entries, now)
			if !ok || last == w.Digest {
				continue
			}

			entry := portainer.ImageUpdateHistoryEntry{
				WorkloadKey:    w.Key,
				EnvironmentID:  stack.EndpointID,
				StackID:        stack.ID,
				StackName:      stack.Name,
				Workload:       w.Name,
				WorkloadKind:   w.Kind,
				Image:          w.Image,
				PreviousDigest: last,
				DeployedDigest: w.Digest,
				Trigger:        portainer.ImageUpdateTriggerObserved,
				Actor:          SystemActor,
				StartedAt:      now.Unix(),
				FinishedAt:     now.Unix(),
				Outcome:        portainer.ImageUpdateOutcomeObserved,
				Message:        observedMessage,
			}
			if err := tx.ImageUpdateHistory().Create(&entry); err != nil {
				return err
			}
			observed = append(observed, entry)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	writeActivity(store, now, SystemActor, observed)

	return observed, nil
}

// lastKnownDigest returns the newest digest recorded for a workload. ok is false
// without a baseline, or while an update started by Vessel is still pending.
func lastKnownDigest(entries []portainer.ImageUpdateHistoryEntry, now time.Time) (string, bool) {
	for _, entry := range entries {
		if entry.Outcome == portainer.ImageUpdateOutcomePending {
			if now.Sub(time.Unix(entry.StartedAt, 0)) < stalePendingAfter {
				return "", false
			}

			continue
		}

		if entry.DeployedDigest != "" {
			return entry.DeployedDigest, true
		}
	}

	return "", false
}
