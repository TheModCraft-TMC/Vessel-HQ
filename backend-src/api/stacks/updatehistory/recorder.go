package updatehistory

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"sync"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"

	"github.com/rs/zerolog/log"
	"github.com/segmentio/encoding/json"
)

const (
	// ActivityContext is the Activity log context of image update entries.
	ActivityContext = "image-updates"
	// SystemActor names updates no user started.
	SystemActor = "system"

	failedMessage       = "Deployment failed; see the stack status for details"
	notConvergedMessage = "Swarm has not finished replacing tasks"
	unknownMessage      = "The running digest could not be read"
	maxActivityItems    = 50
)

// Actor is who started an update.
type Actor struct {
	UserID portainer.UserID
	Name   string
}

// System is the actor of updates no user started directly.
var System = Actor{Name: SystemActor}

// Recorder writes image update history entries for stack deployments.
type Recorder struct {
	store     dataservices.DataStore
	inspector Inspector
	now       func() time.Time

	// Swarm convergence follow-up after a deployment returned
	convergeInterval time.Duration
	convergeTimeout  time.Duration
	followUps        sync.WaitGroup
}

// NewRecorder returns a recorder. A nil inspector records outcomes without digests.
func NewRecorder(store dataservices.DataStore, inspector Inspector) *Recorder {
	return &Recorder{
		store:            store,
		inspector:        inspector,
		now:              time.Now,
		convergeInterval: 10 * time.Second,
		convergeTimeout:  5 * time.Minute,
	}
}

// Run is one stack deployment being recorded. A nil Run records nothing.
type Run struct {
	recorder *Recorder
	id       string
	endpoint *portainer.Endpoint
	stack    portainer.Stack
	trigger  portainer.ImageUpdateTrigger
	actor    Actor
	repull   bool
	entries  map[string]*portainer.ImageUpdateHistoryEntry
}

// Begin writes a pending entry for every workload the stack runs before the
// deployment. Only Compose and Swarm stacks are recorded. repull marks updates
// that were asked to pull images: they keep entries whose digest did not change.
func (r *Recorder) Begin(ctx context.Context, endpoint *portainer.Endpoint, stack *portainer.Stack, trigger portainer.ImageUpdateTrigger, actor Actor, repull bool) *Run {
	if r == nil || r.store == nil || r.store.ImageUpdateHistory() == nil || stack == nil || endpoint == nil ||
		(stack.Type != portainer.DockerComposeStack && stack.Type != portainer.DockerSwarmStack) {
		return nil
	}

	run := &Run{
		recorder: r,
		id:       newRunID(),
		endpoint: endpoint,
		stack:    portainer.Stack{ID: stack.ID, Name: stack.Name, EndpointID: stack.EndpointID, Type: stack.Type},
		trigger:  trigger,
		actor:    actor,
		repull:   repull,
		entries:  map[string]*portainer.ImageUpdateHistoryEntry{},
	}

	workloads, _ := r.workloads(ctx, endpoint, &run.stack)
	if len(workloads) == 0 {
		workloads = []Workload{{Key: StackWorkloadKey(stack.EndpointID, stack.Name, ""), Kind: KindStack}}
	}

	for _, w := range workloads {
		entry := run.newEntry(w)
		entry.PreviousDigest = w.Digest
		entry.Outcome = portainer.ImageUpdateOutcomePending
		if err := r.store.ImageUpdateHistory().Create(entry); err != nil {
			log.Warn().Err(err).Int("stack_id", int(stack.ID)).Msg("unable to record a pending image update")
			continue
		}
		run.entries[entry.WorkloadKey] = entry
	}

	return run
}

// Finish records the outcome of the deployment with the digests running afterwards.
// Swarm services that still replace tasks stay pending and are followed up in the background.
func (run *Run) Finish(ctx context.Context, deployErr error) {
	if run == nil {
		return
	}

	ctx = context.WithoutCancel(ctx)
	after, ok := run.recorder.workloads(ctx, run.endpoint, &run.stack)
	if ok {
		run.apply(after, deployErr, false)
	} else {
		run.applyUnknown(deployErr, run.recorder.inspector == nil || run.stack.Type != portainer.DockerSwarmStack)
	}

	if run.pending() {
		run.recorder.followUps.Go(func() { run.followUp(ctx) })
		return
	}

	run.audit()
}

// apply updates the run's entries from the workloads found after the deployment.
// final gives up on Swarm convergence and keeps unconverged services pending.
func (run *Run) apply(after []Workload, deployErr error, final bool) {
	store := run.recorder.store.ImageUpdateHistory()
	now := run.recorder.now().Unix()
	found := make(map[string]bool, len(after))

	for _, w := range after {
		found[w.Key] = true

		entry, ok := run.entries[w.Key]
		if ok && entry.Outcome != portainer.ImageUpdateOutcomePending {
			continue
		}

		created := !ok
		if created {
			// The deployment added this service
			entry = run.newEntry(w)
		}

		if w.Image != "" {
			entry.Image = w.Image
		}
		entry.DeployedDigest = w.Digest

		switch {
		case deployErr != nil:
			entry.Outcome = portainer.ImageUpdateOutcomeFailed
			entry.Message = failedMessage
		case w.Failure != "":
			entry.Outcome = portainer.ImageUpdateOutcomeFailed
			entry.Message = w.Failure
		case !w.Converged:
			entry.Outcome = portainer.ImageUpdateOutcomePending
			entry.Message = notConvergedMessage
		default:
			entry.Outcome = portainer.ImageUpdateOutcomeSuccess
			entry.Message = ""
		}

		if entry.Outcome != portainer.ImageUpdateOutcomePending {
			entry.FinishedAt = now
		}

		// A redeploy that left the image as it was is not an image update unless pulling was asked for
		if entry.Outcome == portainer.ImageUpdateOutcomeSuccess && !run.repull && !created &&
			entry.PreviousDigest != "" && entry.PreviousDigest == entry.DeployedDigest {
			run.remove(entry)
			continue
		}

		if created {
			if err := store.Create(entry); err != nil {
				log.Warn().Err(err).Int("stack_id", int(run.stack.ID)).Msg("unable to record an image update")
				continue
			}
			run.entries[entry.WorkloadKey] = entry

			continue
		}

		run.save(entry)
	}

	for key, entry := range run.entries {
		if found[key] || entry.Outcome != portainer.ImageUpdateOutcomePending {
			continue
		}

		switch {
		case deployErr != nil:
			entry.Outcome = portainer.ImageUpdateOutcomeFailed
			entry.Message = failedMessage
			entry.FinishedAt = now
			run.save(entry)
		case entry.WorkloadKind == KindStack && len(after) == 0:
			entry.Outcome = portainer.ImageUpdateOutcomeSuccess
			entry.FinishedAt = now
			run.save(entry)
		default:
			// The deployment removed this service, or the stack-wide placeholder
			// was replaced by per-service entries
			run.remove(entry)
		}
	}

	if final {
		run.keepPending()
	}
}

// keepPending gives up following a run: what Swarm runs is not known yet.
func (run *Run) keepPending() {
	for _, entry := range run.entries {
		if entry.Outcome == portainer.ImageUpdateOutcomePending {
			entry.Message = notConvergedMessage
			run.save(entry)
		}
	}
}

func (run *Run) followUp(ctx context.Context) {
	deadline := run.recorder.now().Add(run.recorder.convergeTimeout)
	ticker := time.NewTicker(run.recorder.convergeInterval)
	defer ticker.Stop()

	for range ticker.C {
		final := !run.recorder.now().Before(deadline)
		if after, ok := run.recorder.workloads(ctx, run.endpoint, &run.stack); ok {
			run.apply(after, nil, final)
		} else if final {
			run.keepPending()
		}

		if final || !run.pending() {
			break
		}
	}

	run.audit()
}

// applyUnknown records outcomes when the workloads could not be read after the
// deployment. Without final, successful entries stay pending for a later read.
func (run *Run) applyUnknown(deployErr error, final bool) {
	now := run.recorder.now().Unix()
	for _, entry := range run.entries {
		if entry.Outcome != portainer.ImageUpdateOutcomePending {
			continue
		}

		switch {
		case deployErr != nil:
			entry.Outcome = portainer.ImageUpdateOutcomeFailed
			entry.Message = failedMessage
			entry.FinishedAt = now
		case final:
			entry.Outcome = portainer.ImageUpdateOutcomeSuccess
			entry.FinishedAt = now
			if run.recorder.inspector != nil {
				entry.Message = unknownMessage
			}
		default:
			continue
		}

		run.save(entry)
	}
}

func (run *Run) pending() bool {
	for _, entry := range run.entries {
		if entry.Outcome == portainer.ImageUpdateOutcomePending {
			return true
		}
	}

	return false
}

func (run *Run) newEntry(w Workload) *portainer.ImageUpdateHistoryEntry {
	return &portainer.ImageUpdateHistoryEntry{
		RunID:         run.id,
		WorkloadKey:   w.Key,
		EnvironmentID: run.stack.EndpointID,
		StackID:       run.stack.ID,
		StackName:     run.stack.Name,
		Workload:      w.Name,
		WorkloadKind:  w.Kind,
		Image:         w.Image,
		Trigger:       run.trigger,
		ActorUserID:   run.actor.UserID,
		Actor:         run.actor.Name,
		StartedAt:     run.recorder.now().Unix(),
	}
}

func (run *Run) save(entry *portainer.ImageUpdateHistoryEntry) {
	if err := run.recorder.store.ImageUpdateHistory().Update(entry.ID, entry); err != nil {
		log.Warn().Err(err).Int("stack_id", int(run.stack.ID)).Msg("unable to record an image update outcome")
	}
}

func (run *Run) remove(entry *portainer.ImageUpdateHistoryEntry) {
	if entry.ID != 0 {
		if err := run.recorder.store.ImageUpdateHistory().Delete(entry.ID); err != nil {
			log.Warn().Err(err).Int("stack_id", int(run.stack.ID)).Msg("unable to remove an unchanged image update entry")
		}
	}

	delete(run.entries, entry.WorkloadKey)
}

// audit writes one compact Activity log entry for the run. It holds no secrets:
// only names, image references, digests, the trigger and outcomes.
func (run *Run) audit() {
	if len(run.entries) == 0 {
		return
	}

	entries := make([]portainer.ImageUpdateHistoryEntry, 0, len(run.entries))
	for _, entry := range run.entries {
		entries = append(entries, *entry)
	}

	writeActivity(run.recorder.store, run.recorder.now(), run.actor.Name, entries)
}

// workloads reads the stack's workloads; ok is false when they could not be read.
func (r *Recorder) workloads(ctx context.Context, endpoint *portainer.Endpoint, stack *portainer.Stack) ([]Workload, bool) {
	if r.inspector == nil {
		return nil, false
	}

	workloads, err := r.inspector.Workloads(ctx, endpoint, stack)
	if err != nil {
		log.Debug().Err(err).Int("stack_id", int(stack.ID)).Msg("unable to read stack workloads for image update history")
		return nil, false
	}

	return workloads, true
}

// Wait blocks until background Swarm follow-ups finished. Tests use it.
func (r *Recorder) Wait() {
	r.followUps.Wait()
}

type activityItem struct {
	Workload       string `json:"workload,omitempty"`
	Image          string `json:"image,omitempty"`
	PreviousDigest string `json:"previousDigest,omitempty"`
	DeployedDigest string `json:"deployedDigest,omitempty"`
	Outcome        string `json:"outcome"`
}

type activityPayload struct {
	RunID         string         `json:"runId,omitempty"`
	EnvironmentID int            `json:"environmentId"`
	StackID       int            `json:"stackId,omitempty"`
	Stack         string         `json:"stack,omitempty"`
	Trigger       string         `json:"trigger"`
	Outcome       string         `json:"outcome"`
	Workloads     []activityItem `json:"workloads"`
}

func writeActivity(store dataservices.DataStore, now time.Time, username string, entries []portainer.ImageUpdateHistoryEntry) {
	if store.ActivityLog() == nil || len(entries) == 0 {
		return
	}

	first := entries[0]
	payload := activityPayload{
		RunID:         first.RunID,
		EnvironmentID: int(first.EnvironmentID),
		StackID:       int(first.StackID),
		Stack:         first.StackName,
		Trigger:       string(first.Trigger),
		Outcome:       string(summaryOutcome(entries)),
	}

	for _, entry := range entries[:min(len(entries), maxActivityItems)] {
		payload.Workloads = append(payload.Workloads, activityItem{
			Workload:       entry.Workload,
			Image:          entry.Image,
			PreviousDigest: entry.PreviousDigest,
			DeployedDigest: entry.DeployedDigest,
			Outcome:        string(entry.Outcome),
		})
	}

	bytes, err := json.Marshal(payload)
	if err != nil {
		return
	}

	if err := store.ActivityLog().Create(&portainer.ActivityLog{
		Timestamp: now.Unix(),
		Username:  username,
		Action:    "image.update." + payload.Outcome,
		Context:   ActivityContext,
		Payload:   base64.StdEncoding.EncodeToString(bytes),
	}); err != nil {
		log.Warn().Err(err).Int("stack_id", payload.StackID).Msg("unable to write the image update activity entry")
	}
}

func summaryOutcome(entries []portainer.ImageUpdateHistoryEntry) portainer.ImageUpdateOutcome {
	outcome := portainer.ImageUpdateOutcomeSuccess
	for _, entry := range entries {
		switch entry.Outcome {
		case portainer.ImageUpdateOutcomeFailed:
			return portainer.ImageUpdateOutcomeFailed
		case portainer.ImageUpdateOutcomePending:
			outcome = portainer.ImageUpdateOutcomePending
		case portainer.ImageUpdateOutcomeObserved:
			if outcome == portainer.ImageUpdateOutcomeSuccess {
				outcome = portainer.ImageUpdateOutcomeObserved
			}
		}
	}

	return outcome
}

func newRunID() string {
	bytes := make([]byte, 8)
	_, _ = rand.Read(bytes)

	return hex.EncodeToString(bytes)
}
