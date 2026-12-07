package updatehistory

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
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
// recorder serves the whole server: it serializes the runs of each stack and
// stops Swarm follow-ups when its context ends.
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
}

type stackState struct {
	// lock is held from Begin to Finish, while a follow-up applies and while
	// changes are observed, so they never interleave for one stack
	lock sync.Mutex
	// latest is the newest run of the stack, guarded by Recorder.mu
	latest *Run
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

func (r *Recorder) state(stackID portainer.StackID) *stackState {
	r.mu.Lock()
	defer r.mu.Unlock()

	state, ok := r.stacks[stackID]
	if !ok {
		state = &stackState{}
		r.stacks[stackID] = state
	}

	return state
}

// Run is one stack deployment being recorded. A nil Run records nothing.
type Run struct {
	recorder *Recorder
	state    *stackState
	id       string
	endpoint *portainer.Endpoint
	stack    portainer.Stack
	opts     Options
	entries  map[string]*portainer.ImageUpdateHistoryEntry

	beforeImages   map[string]string
	beforeVersions map[string]uint64
	finishVersions map[string]uint64
	attempted      map[string]string

	unlockOnce sync.Once
	// guarded by Recorder.mu
	superseded bool
	cancel     context.CancelFunc
}

// Begin writes a pending entry for every workload the stack runs before the
// deployment and holds the stack's lock until Finish. Only Compose and Swarm
// stacks are recorded. Every Begin must be followed by Finish.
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

	state := r.state(stack.ID)
	state.lock.Lock()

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
		finishVersions: map[string]uint64{},
		attempted:      attemptedImages(stack),
	}

	r.supersede(state, run)

	if before == nil {
		before, _ = r.workloads(ctx, endpoint, &run.stack)
	}
	before = run.scope(before)

	if len(before) == 0 && opts.Workload == "" {
		before = []Workload{{Key: StackWorkloadKey(stack.EndpointID, stack.Name, ""), Kind: KindStack}}
	}

	for _, w := range before {
		run.beforeImages[w.Key] = w.Image
		run.beforeVersions[w.Key] = w.Version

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

// supersede makes run the stack's newest run. An older run still waiting for
// Swarm stops; what its services ended up running is no longer its own result.
// The caller holds the stack's lock, so no follow-up is applying meanwhile.
func (r *Recorder) supersede(state *stackState, run *Run) {
	r.mu.Lock()
	old := state.latest
	state.latest = run
	if old != nil && old.cancel != nil {
		old.cancel()
	}
	if old != nil {
		old.superseded = true
	}
	r.mu.Unlock()

	if old != nil && old.pending() {
		old.finalizePending(portainer.ImageUpdateOutcomeUnknown, supersededMessage)
		old.audit()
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

// Finish records the outcome of the deployment with the digests running afterwards
// and releases the stack's lock. Swarm services that still replace tasks stay
// pending and are followed up in the background.
func (run *Run) Finish(ctx context.Context, deployErr error) {
	if run == nil {
		return
	}
	defer run.unlock()

	after, ok := run.recorder.workloads(context.WithoutCancel(ctx), run.endpoint, &run.stack)
	after = run.scope(after)
	if ok {
		run.apply(after, deployErr, false)
	} else {
		run.applyUnknown(deployErr, run.recorder.inspector == nil || run.stack.Type != portainer.DockerSwarmStack)
	}

	for _, w := range after {
		run.finishVersions[w.Key] = w.Version
	}

	if !run.pending() {
		run.audit()
		return
	}

	r := run.recorder
	r.mu.Lock()
	if run.superseded {
		r.mu.Unlock()
		return
	}
	followCtx, cancel := context.WithCancel(r.ctx)
	run.cancel = cancel
	r.mu.Unlock()

	r.followUps.Go(func() {
		defer cancel()
		run.followUp(followCtx)
	})
}

func (run *Run) unlock() {
	run.unlockOnce.Do(run.state.lock.Unlock)
}

// apply updates the run's entries from the workloads found after the deployment.
// A follow-up only settles entries still pending, and only while the service is
// at the version the deployment left it at.
func (run *Run) apply(after []Workload, deployErr error, followUp bool) {
	store := run.recorder.store.ImageUpdateHistory()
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

			if w.Version != run.finishVersions[w.Key] {
				// Someone changed the service since: what it runs is not this update's result
				run.finalize(entry, portainer.ImageUpdateOutcomeUnknown, supersededMessage)
				continue
			}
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

		if run.unchanged(entry, created) {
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

// unchanged tells a deployment that left a service's image as it was. Only users
// asking for a pull keep such an entry: periodic GitOps, webhook and scheduled
// runs would otherwise push real updates out of the bounded history.
func (run *Run) unchanged(entry *portainer.ImageUpdateHistoryEntry, created bool) bool {
	if created || entry.Outcome != portainer.ImageUpdateOutcomeSuccess {
		return false
	}

	if entry.PreviousDigest != "" && entry.PreviousDigest == entry.DeployedDigest {
		keep := run.opts.Repull && (run.opts.Trigger == portainer.ImageUpdateTriggerManual || run.opts.Trigger == portainer.ImageUpdateTriggerExtension)
		return !keep
	}

	// Digests unknown both times: without a pull or a new reference nothing changed
	return entry.PreviousDigest == "" && entry.DeployedDigest == "" && !run.opts.Repull &&
		entry.WorkloadKind != KindStack && run.beforeImages[entry.WorkloadKey] == entry.Image
}

func (run *Run) followUp(ctx context.Context) {
	deadline := run.recorder.now().Add(run.recorder.convergeTimeout)
	ticker := time.NewTicker(run.recorder.convergeInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			// Server shutdown or a newer run; leftovers are finalized at the next start
			return
		case <-ticker.C:
		}

		run.state.lock.Lock()
		if run.isSuperseded() {
			run.state.lock.Unlock()
			return
		}

		if after, ok := run.recorder.workloads(ctx, run.endpoint, &run.stack); ok {
			run.apply(run.scope(after), nil, true)
		}

		if !run.recorder.now().Before(deadline) {
			run.finalizePending(portainer.ImageUpdateOutcomeUnknown, timeoutMessage)
		}

		pending := run.pending()
		run.state.lock.Unlock()

		if !pending {
			run.audit()
			return
		}
	}
}

func (run *Run) isSuperseded() bool {
	run.recorder.mu.Lock()
	defer run.recorder.mu.Unlock()

	return run.superseded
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

// audit writes one compact Activity log entry for the run, unless it recorded
// nothing. It holds no secrets: only names, image references, digests, the
// trigger and outcomes.
func (run *Run) audit() {
	if len(run.entries) == 0 {
		return
	}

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

// FinalizeInterruptedTx ends the entries a previous server process left pending:
// it stopped before it could tell what the update did.
func FinalizeInterruptedTx(tx dataservices.DataStoreTx, now time.Time) error {
	entries, err := tx.ImageUpdateHistory().ReadAll(func(entry portainer.ImageUpdateHistoryEntry) bool {
		return entry.Outcome == portainer.ImageUpdateOutcomePending
	})
	if err != nil {
		return err
	}

	for _, entry := range entries {
		entry.Outcome = portainer.ImageUpdateOutcomeFailed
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
