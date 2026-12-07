package updatehistory

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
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
	timeoutMessage      = "Swarm did not converge within 5 minutes"
	supersededMessage   = "A later update replaced this one before it finished"
	removedMessage      = "The service was removed before the update finished"
	unknownMessage      = "The running digest could not be read"
	interruptedMessage  = "Interrupted by a server restart"
	maxActivityItems    = 50
)

// Actor is who started an update.
type Actor struct {
	UserID portainer.UserID
	Name   string
}

// System is the actor of updates no user started directly.
var System = Actor{Name: SystemActor}

// Options describe an update being recorded.
type Options struct {
	Trigger portainer.ImageUpdateTrigger
	Actor   Actor
	// Repull is set when the update was asked to pull images
	Repull bool
	// Workload limits the run to one Compose or Swarm service of the stack
	Workload string
}

// Recorder writes image update history entries for stack deployments. One
// recorder serves the whole server and stops Swarm follow-ups when its context
// ends. It never holds a stack's lock while a deployment runs: only while it
// reads digests and writes records.
type Recorder struct {
	ctx       context.Context
	store     dataservices.DataStore
	inspector Inspector
	now       func() time.Time

	// Swarm convergence follow-up after a deployment returned
	convergeInterval time.Duration
	convergeTimeout  time.Duration
	followUps        sync.WaitGroup

	mu     sync.Mutex
	stacks map[portainer.StackID]*stackState
	// runs numbers runs in the order they began
	runs uint64
}

type stackState struct {
	// mu serializes reading digests and writing records for the stack; every
	// access to a run's entries holds it
	mu sync.Mutex

	// guarded by Recorder.mu
	refs   int
	active int
	owners map[string]*Run
	// claimed is the number of the newest run that took each workload
	claimed map[string]uint64
}

// NewRecorder returns a recorder whose background work ends with ctx. A nil
// inspector records outcomes without digests.
func NewRecorder(ctx context.Context, store dataservices.DataStore, inspector Inspector) *Recorder {
	return &Recorder{
		ctx:              ctx,
		store:            store,
		inspector:        inspector,
		now:              time.Now,
		convergeInterval: 10 * time.Second,
		convergeTimeout:  5 * time.Minute,
		stacks:           map[portainer.StackID]*stackState{},
	}
}

type recorderKey struct{}

// WithRecorder passes the recorder to deployments started outside HTTP handlers.
func WithRecorder(ctx context.Context, r *Recorder) context.Context {
	return context.WithValue(ctx, recorderKey{}, r)
}

// FromContext returns the recorder passed with WithRecorder, or nil.
func FromContext(ctx context.Context) *Recorder {
	r, _ := ctx.Value(recorderKey{}).(*Recorder)

	return r
}

// acquire returns the stack's state; release it when done.
func (r *Recorder) acquire(stackID portainer.StackID) *stackState {
	r.mu.Lock()
	defer r.mu.Unlock()

	state, ok := r.stacks[stackID]
	if !ok {
		state = &stackState{owners: map[string]*Run{}, claimed: map[string]uint64{}}
		r.stacks[stackID] = state
	}
	state.refs++

	return state
}

// release forgets a stack's state once nothing uses it and no update is running or pending.
func (r *Recorder) release(stackID portainer.StackID, state *stackState) {
	r.mu.Lock()
	defer r.mu.Unlock()

	state.refs--
	if state.refs == 0 && state.active == 0 && len(state.owners) == 0 && r.stacks[stackID] == state {
		delete(r.stacks, stackID)
	}
}

// Run is one stack deployment being recorded. A nil Run records nothing.
type Run struct {
	recorder *Recorder
	state    *stackState
	id       string
	seq      uint64
	endpoint *portainer.Endpoint
	stack    portainer.Stack
	opts     Options
	// entries is guarded by state.mu
	entries map[string]*portainer.ImageUpdateHistoryEntry

	beforeImages   map[string]string
	beforeVersions map[string]uint64
	beforeSpecs    map[string]string
	// finishSpecs is the Swarm spec image each service was left at: the rollout
	// a follow-up waits for
	finishSpecs map[string]string
	attempted   map[string]string

	// guarded by state.mu
	finished bool
	audited  bool
	gone     bool
	// guarded by Recorder.mu
	cancel context.CancelFunc
}

// Begin writes a pending entry for every workload the stack runs before the
// deployment. Only Compose and Swarm stacks are recorded. Every Begin must be
// followed by Finish; defer Release right after Begin so a panic ends it too.
func (r *Recorder) Begin(ctx context.Context, endpoint *portainer.Endpoint, stack *portainer.Stack, opts Options) *Run {
	return r.begin(ctx, endpoint, stack, opts, nil)
}

// begin uses before as the workloads running before the deployment when it is
// not nil, for deployments that tear the stack down first.
func (r *Recorder) begin(ctx context.Context, endpoint *portainer.Endpoint, stack *portainer.Stack, opts Options, before []Workload) *Run {
	if r == nil || r.store == nil || r.store.ImageUpdateHistory() == nil || stack == nil || endpoint == nil ||
		(stack.Type != portainer.DockerComposeStack && stack.Type != portainer.DockerSwarmStack) {
		return nil
	}

	state := r.acquire(stack.ID)
	run := &Run{
		recorder:       r,
		state:          state,
		id:             newRunID(),
		endpoint:       endpoint,
		stack:          portainer.Stack{ID: stack.ID, Name: stack.Name, EndpointID: stack.EndpointID, Type: stack.Type},
		opts:           opts,
		entries:        map[string]*portainer.ImageUpdateHistoryEntry{},
		beforeImages:   map[string]string{},
		beforeVersions: map[string]uint64{},
		beforeSpecs:    map[string]string{},
		finishSpecs:    map[string]string{},
		attempted:      attemptedImages(stack),
	}

	r.mu.Lock()
	r.runs++
	run.seq = r.runs
	r.mu.Unlock()

	state.mu.Lock()
	defer state.mu.Unlock()

	begun := false
	defer func() {
		// A panic while reading the stack must not leave the run behind
		if !begun {
			run.end()
		}
	}()

	if before == nil {
		before, _ = r.workloads(ctx, endpoint, &run.stack)
	}
	before = run.scope(before)

	if len(before) == 0 && opts.Workload == "" {
		before = []Workload{{Key: StackWorkloadKey(stack.EndpointID, stack.Name, ""), Kind: KindStack}}
	}

	keys := make([]string, 0, len(before))
	for _, w := range before {
		keys = append(keys, w.Key)
	}
	r.supersede(state, run, keys)

	for _, w := range before {
		run.beforeImages[w.Key] = w.Image
		run.beforeVersions[w.Key] = w.Version
		run.beforeSpecs[w.Key] = w.Spec

		entry := run.newEntry(w)
		entry.PreviousDigest = w.Digest
		entry.Outcome = portainer.ImageUpdateOutcomePending
		if run.create(entry) {
			run.entries[entry.WorkloadKey] = entry
		}
	}

	r.mu.Lock()
	state.active++
	r.mu.Unlock()
	begun = true

	return run
}

// supersede makes run the owner of the given workloads. An older run whose entry
// for one of them is still pending ends that entry: what the workload ends up
// running is no longer its result. Its other workloads are not touched. The
// caller holds the stack's lock.
func (r *Recorder) supersede(state *stackState, run *Run, keys []string) {
	var older []*Run
	r.mu.Lock()
	for _, key := range keys {
		if old := state.owners[key]; old != nil && old != run {
			older = append(older, old)
		}
		state.owners[key] = run
		state.claimed[key] = max(state.claimed[key], run.seq)
	}
	r.mu.Unlock()

	for _, old := range older {
		for _, key := range keys {
			if entry, ok := old.entries[key]; ok && entry.Outcome == portainer.ImageUpdateOutcomePending {
				old.finalize(entry, portainer.ImageUpdateOutcomeUnknown, supersededMessage)
			}
		}

		if !old.pending() && old.finished {
			// Nothing left to follow: stop its follow-up and report it
			r.mu.Lock()
			if old.cancel != nil {
				old.cancel()
			}
			r.mu.Unlock()
			old.audit()
		}
	}
}

// scope keeps the workloads of the run's service, if it is limited to one.
func (run *Run) scope(workloads []Workload) []Workload {
	if run.opts.Workload == "" {
		return workloads
	}

	key := StackWorkloadKey(run.stack.EndpointID, run.stack.Name, run.opts.Workload)
	scoped := make([]Workload, 0, 1)
	for _, w := range workloads {
		if w.Key == key {
			scoped = append(scoped, w)
		}
	}

	return scoped
}

var errPanicked = errors.New("the deployment panicked")

// Release ends a run whose deployment did not reach Finish, for example because
// it panicked, and then lets the panic continue. Defer it right after Begin.
func (run *Run) Release(ctx context.Context) {
	if run == nil {
		return
	}

	if p := recover(); p != nil {
		run.Finish(ctx, errPanicked)
		panic(p)
	}

	run.Finish(ctx, errPanicked)
}

// Finish records the outcome of the deployment with the digests running
// afterwards. Swarm services that still replace tasks stay pending and are
// followed up in the background. Only the first call counts.
func (run *Run) Finish(ctx context.Context, deployErr error) {
	if run == nil {
		return
	}

	r := run.recorder
	run.state.mu.Lock()
	if run.finished {
		run.state.mu.Unlock()
		return
	}
	run.finished = true

	followingUp := false
	defer func() {
		// Also on panic: the deployment is over, and so is the run unless it is followed up
		r.mu.Lock()
		run.state.active--
		r.mu.Unlock()
		run.state.mu.Unlock()

		if !followingUp {
			run.end()
		}
	}()

	after, ok := r.workloads(context.WithoutCancel(ctx), run.endpoint, &run.stack)
	after = run.scope(after)
	if ok {
		run.apply(after, deployErr, false)
		for _, w := range after {
			run.finishSpecs[w.Key] = w.Spec
		}
	} else {
		run.applyUnknown(deployErr, r.inspector == nil || run.stack.Type != portainer.DockerSwarmStack)
	}

	if run.gone || !run.pending() {
		run.audit()
		return
	}

	followCtx, cancel := context.WithCancel(r.ctx)
	r.mu.Lock()
	run.cancel = cancel
	r.mu.Unlock()

	followingUp = true
	r.followUps.Go(func() {
		defer cancel()
		defer run.end()
		run.followUp(followCtx)
	})
}

// end gives up the run's workloads and its use of the stack's state.
func (run *Run) end() {
	r := run.recorder
	r.mu.Lock()
	for key, owner := range run.state.owners {
		if owner == run {
			delete(run.state.owners, key)
		}
	}
	r.mu.Unlock()

	r.release(run.stack.ID, run.state)
}

// apply updates the run's entries from the workloads found after the deployment.
// A follow-up only settles entries still pending, and only while the service is
// at the version the deployment left it at.
func (run *Run) apply(after []Workload, deployErr error, followUp bool) {
	now := run.recorder.now().Unix()
	found := make(map[string]bool, len(after))

	for _, w := range after {
		found[w.Key] = true

		entry, existed := run.entries[w.Key]
		if existed && entry.Outcome != portainer.ImageUpdateOutcomePending {
			continue
		}

		if followUp {
			if !existed {
				continue
			}

			spec, seeded := run.finishSpecs[w.Key]
			if !seeded {
				// Finish could not read the service: this is the rollout to follow
				run.finishSpecs[w.Key] = w.Spec
			} else if w.Spec != spec {
				// The service was set to another image since: what it runs is not this update's result.
				// Swarm's own progress updates change the version, not the image.
				run.finalize(entry, portainer.ImageUpdateOutcomeUnknown, supersededMessage)
				continue
			}
		}

		if !existed && !run.claim(w.Key) {
			// Another run that is still going added it
			continue
		}

		created := !existed
		if created {
			// The deployment added this service
			entry = run.newEntry(w)
		}

		if w.Image != "" {
			entry.Image = w.Image
		}
		entry.DeployedDigest = w.Digest

		failure := w.Failure
		if !created && run.beforeVersions[w.Key] == w.Version {
			// The deployment did not touch this service: an old update status is not its result
			failure = ""
		}

		switch {
		case deployErr != nil:
			entry.Outcome = portainer.ImageUpdateOutcomeFailed
			entry.Message = failedMessage
		case failure != "":
			entry.Outcome = portainer.ImageUpdateOutcomeFailed
			entry.Message = failure
		case !w.Converged:
			entry.Outcome = portainer.ImageUpdateOutcomePending
			entry.Message = notConvergedMessage
		default:
			entry.Outcome = portainer.ImageUpdateOutcomeSuccess
			entry.Message = ""
		}

		if entry.Outcome == portainer.ImageUpdateOutcomeFailed {
			if attempted := run.attemptedImage(w.Name); attempted != entry.Image {
				entry.AttemptedImage = attempted
			}
		}

		if entry.Outcome != portainer.ImageUpdateOutcomePending {
			entry.FinishedAt = now
		}

		if run.unchanged(entry, created, w) {
			run.remove(entry)
			continue
		}

		if created {
			if run.create(entry) {
				run.entries[entry.WorkloadKey] = entry
			}

			continue
		}

		run.save(entry)
	}

	for key, entry := range run.entries {
		if found[key] || entry.Outcome != portainer.ImageUpdateOutcomePending {
			continue
		}

		switch {
		case followUp:
			run.finalize(entry, portainer.ImageUpdateOutcomeUnknown, removedMessage)
		case deployErr != nil:
			// The failed deployment left the service stopped or removed
			entry.Outcome = portainer.ImageUpdateOutcomeFailed
			entry.Message = failedMessage
			entry.FinishedAt = now
			if attempted := run.attemptedImage(entry.Workload); attempted != entry.Image {
				entry.AttemptedImage = attempted
			}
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
}

// claim makes the run the owner of a workload it found added, unless another run
// owns it or a later run already took it: overlapping runs do not take credit
// for each other's services.
func (run *Run) claim(key string) bool {
	run.recorder.mu.Lock()
	defer run.recorder.mu.Unlock()

	if owner, owned := run.state.owners[key]; owned && owner != run {
		return false
	}
	if run.state.claimed[key] > run.seq {
		return false
	}
	run.state.owners[key] = run
	run.state.claimed[key] = run.seq

	return true
}

// unchanged tells a deployment that left a service's image as it was. Only users
// asking for a pull keep such an entry: periodic GitOps, webhook and scheduled
// runs would otherwise push real updates out of the bounded history.
func (run *Run) unchanged(entry *portainer.ImageUpdateHistoryEntry, created bool, w Workload) bool {
	if created || entry.Outcome != portainer.ImageUpdateOutcomeSuccess {
		return false
	}

	keep := run.opts.Repull && (run.opts.Trigger == portainer.ImageUpdateTriggerManual || run.opts.Trigger == portainer.ImageUpdateTriggerExtension)

	if entry.PreviousDigest != "" && entry.PreviousDigest == entry.DeployedDigest {
		return !keep
	}

	if entry.PreviousDigest != "" || entry.DeployedDigest != "" || entry.WorkloadKind == KindStack {
		return false
	}

	// Digests unknown both times
	if w.ScaledToZero && w.Spec == run.beforeSpecs[entry.WorkloadKey] {
		// Nothing runs and the service is set to the same image as before
		return !keep
	}

	// Without a pull or a new reference nothing changed
	return !run.opts.Repull && run.beforeImages[entry.WorkloadKey] == entry.Image
}

func (run *Run) followUp(ctx context.Context) {
	deadline := run.recorder.now().Add(run.recorder.convergeTimeout)
	ticker := time.NewTicker(run.recorder.convergeInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			// Server shutdown, or later runs took over every workload
			return
		case <-ticker.C:
		}

		if done := run.followUpTick(ctx, deadline); done {
			return
		}
	}
}

// followUpTick settles what converged and reports whether nothing is left to follow.
func (run *Run) followUpTick(ctx context.Context, deadline time.Time) bool {
	run.state.mu.Lock()
	defer run.state.mu.Unlock()

	if !run.pending() {
		return true
	}

	if !run.recorder.now().Before(deadline) {
		// Too late: whatever runs now is not known to be this update's result
		run.finalizePending(portainer.ImageUpdateOutcomeUnknown, timeoutMessage)
	} else if after, ok := run.recorder.workloads(ctx, run.endpoint, &run.stack); ok {
		run.apply(run.scope(after), nil, true)
	}

	if run.pending() && !run.gone {
		return false
	}

	run.audit()

	return true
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

// finalizePending ends the entries still pending without a known result.
func (run *Run) finalizePending(outcome portainer.ImageUpdateOutcome, message string) {
	for _, entry := range run.entries {
		if entry.Outcome == portainer.ImageUpdateOutcomePending {
			run.finalize(entry, outcome, message)
		}
	}
}

// finalize ends an entry without a known result: the digest it left running is not known either.
func (run *Run) finalize(entry *portainer.ImageUpdateHistoryEntry, outcome portainer.ImageUpdateOutcome, message string) {
	entry.Outcome = outcome
	entry.Message = message
	entry.DeployedDigest = ""
	entry.FinishedAt = run.recorder.now().Unix()
	run.save(entry)
}

func (run *Run) pending() bool {
	for _, entry := range run.entries {
		if entry.Outcome == portainer.ImageUpdateOutcomePending {
			return true
		}
	}

	return false
}

// attemptedImage returns the reference the stack files ask for, for Compose service
// names and for Swarm service names, which carry the stack name as prefix.
func (run *Run) attemptedImage(service string) string {
	if image, ok := run.attempted[service]; ok {
		return image
	}

	return run.attempted[strings.TrimPrefix(service, run.stack.Name+"_")]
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
		Trigger:       run.opts.Trigger,
		ActorUserID:   run.opts.Actor.UserID,
		Actor:         run.opts.Actor.Name,
		StartedAt:     run.recorder.now().Unix(),
	}
}

var errStackGone = errors.New("the stack or its environment no longer exists")

// stackExistsTx tells whether a stack and its environment still exist: their
// history is deleted with them and must not be written back.
func stackExistsTx(tx dataservices.DataStoreTx, stack *portainer.Stack) (bool, error) {
	exists, err := tx.Stack().Exists(stack.ID)
	if err != nil || !exists {
		return false, err
	}

	if _, err := tx.Endpoint().Endpoint(stack.EndpointID); err != nil {
		if tx.IsErrObjectNotFound(err) {
			return false, nil
		}

		return false, err
	}

	return true, nil
}

// write stores changes unless the stack or its environment was deleted meanwhile.
func (run *Run) write(change func(history dataservices.ImageUpdateHistoryService) error) bool {
	if run.gone {
		return false
	}

	err := run.recorder.store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		exists, err := stackExistsTx(tx, &run.stack)
		if err != nil {
			return err
		}
		if !exists {
			return errStackGone
		}

		return change(tx.ImageUpdateHistory())
	})
	if errors.Is(err, errStackGone) {
		run.gone = true
		return false
	}
	if err != nil {
		log.Warn().Err(err).Int("stack_id", int(run.stack.ID)).Msg("unable to record an image update")
		return false
	}

	return true
}

func (run *Run) create(entry *portainer.ImageUpdateHistoryEntry) bool {
	return run.write(func(history dataservices.ImageUpdateHistoryService) error {
		return history.Create(entry)
	})
}

func (run *Run) save(entry *portainer.ImageUpdateHistoryEntry) {
	run.write(func(history dataservices.ImageUpdateHistoryService) error {
		return history.Update(entry.ID, entry)
	})
}

func (run *Run) remove(entry *portainer.ImageUpdateHistoryEntry) {
	if entry.ID != 0 {
		run.write(func(history dataservices.ImageUpdateHistoryService) error {
			return history.Delete(entry.ID)
		})
	}

	delete(run.entries, entry.WorkloadKey)
}

// audit writes one compact Activity log entry for the run, once, unless it
// recorded nothing or its stack was deleted. It holds no secrets: only names,
// image references, digests, the trigger and outcomes. The caller holds the
// stack's lock.
func (run *Run) audit() {
	if run.audited || run.gone || len(run.entries) == 0 {
		return
	}
	run.audited = true

	entries := make([]portainer.ImageUpdateHistoryEntry, 0, len(run.entries))
	for _, entry := range run.entries {
		entries = append(entries, *entry)
	}

	writeActivity(run.recorder.store, run.recorder.now(), run.opts.Actor.Name, entries)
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

// FinalizeInterruptedTx ends the entries a previous server process left pending
// as "unknown": it stopped before it could tell what the update did.
func FinalizeInterruptedTx(tx dataservices.DataStoreTx, now time.Time) error {
	entries, err := tx.ImageUpdateHistory().ReadAll(func(entry portainer.ImageUpdateHistoryEntry) bool {
		return entry.Outcome == portainer.ImageUpdateOutcomePending
	})
	if err != nil {
		return err
	}

	for _, entry := range entries {
		entry.Outcome = portainer.ImageUpdateOutcomeUnknown
		entry.Message = interruptedMessage
		entry.DeployedDigest = ""
		entry.FinishedAt = now.Unix()
		if err := tx.ImageUpdateHistory().Update(entry.ID, &entry); err != nil {
			return err
		}
	}

	return nil
}

type activityItem struct {
	Workload       string `json:"workload,omitempty"`
	Image          string `json:"image,omitempty"`
	AttemptedImage string `json:"attemptedImage,omitempty"`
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
			AttemptedImage: entry.AttemptedImage,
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
		case portainer.ImageUpdateOutcomePending, portainer.ImageUpdateOutcomeUnknown:
			outcome = entry.Outcome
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

// BeginWorkload records an update Vessel applies to one service outside a stack
// deployment, such as a service force update, a service webhook or a container
// recreate. It records nothing unless the service belongs to a Compose or Swarm
// stack Vessel manages in that environment. Every Begin must be followed by Finish.
func (r *Recorder) BeginWorkload(ctx context.Context, endpoint *portainer.Endpoint, stackType portainer.StackType, stackName, workload string, opts Options) *Run {
	if r == nil || r.store == nil || endpoint == nil || stackName == "" || workload == "" {
		return nil
	}

	var stack *portainer.Stack
	if err := r.store.ViewTx(func(tx dataservices.DataStoreTx) error {
		stacks, err := tx.Stack().ReadAll(func(s portainer.Stack) bool {
			return s.EndpointID == endpoint.ID && s.Type == stackType && s.Name == stackName
		})
		if err == nil && len(stacks) > 0 {
			stack = &stacks[0]
		}

		return err
	}); err != nil || stack == nil {
		return nil
	}

	opts.Workload = workload

	return r.Begin(ctx, endpoint, stack, opts)
}

// UserActor returns the actor for a signed-in user, or System without one.
func UserActor(user *portainer.User) Actor {
	if user == nil {
		return System
	}

	return Actor{UserID: user.ID, Name: user.Username}
}
