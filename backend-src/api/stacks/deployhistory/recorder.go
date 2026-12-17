// Package deployhistory records one history entry per deployment attempt of a
// stack, with the Git commit, a hash and a bounded copy of the stack files it
// deployed, what started it and how it ended.
package deployhistory

import (
	"cmp"
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/dataservices/source"
	"github.com/portainer/portainer/api/gitops/workflows"
	"github.com/portainer/portainer/api/stacks/checkoutlock"
	"github.com/portainer/portainer/api/stacks/projectfiles"

	"github.com/rs/zerolog/log"
)

const (
	// SystemActor names deployments no user started.
	SystemActor = "system"
	// MaxStoredBytes bounds the stored copy of one entry's files.
	MaxStoredBytes = 256 << 10
	// generatedEnvFile is written into the project folder with resolved values,
	// Vault secrets included, and must never be copied.
	generatedEnvFile = "stack.env"

	failedMessage      = "The deployment failed; see the stack status for details"
	interruptedMessage = "Interrupted by a server restart"
	unreadableNote     = "The stack files could not be read, so no copy was kept"
	tooLargeNote       = "The stack files are larger than 256 KiB, so no copy was kept"
	generatedNote      = "The stack declares a file Vessel generates, so no copy was kept"
	changedNote        = "The Git checkout changed while the files were read, so no copy was kept"
	fetchingNote       = "A Git fetch was replacing the files, so no copy was kept"
	notFetchedNote     = "The repository could not be fetched, so no files were deployed"
	readTimeout        = 30 * time.Second
	// checkoutWait covers a GitOps run that holds the checkout only to see that
	// the stack is deploying; a fetch takes longer
	checkoutWait = time.Second
)

// Actor is who started a deployment.
type Actor struct {
	UserID portainer.UserID
	Name   string
}

// System is the actor of deployments no user started directly.
var System = Actor{Name: SystemActor}

// Attempt describes a deployment being recorded.
type Attempt struct {
	Action  portainer.StackDeploymentAction
	Trigger portainer.StackDeploymentTrigger
	Actor   Actor
}

// Recorder writes stack deployment history entries. A nil Recorder records nothing.
type Recorder struct {
	store dataservices.DataStore
	now   func() time.Time
}

// NewRecorder returns a recorder.
func NewRecorder(store dataservices.DataStore) *Recorder {
	return &Recorder{store: store, now: time.Now}
}

type contextValue struct {
	recorder *Recorder
	attempt  *Attempt
}

type contextKey struct{}

// WithRecorder passes the recorder to deployments started outside HTTP handlers,
// which name their attempt themselves.
func WithRecorder(ctx context.Context, r *Recorder) context.Context {
	return context.WithValue(ctx, contextKey{}, contextValue{recorder: r})
}

// WithAttempt passes the recorder and the attempt to code that deploys later,
// such as the stack builders.
func WithAttempt(ctx context.Context, r *Recorder, attempt Attempt) context.Context {
	return context.WithValue(ctx, contextKey{}, contextValue{recorder: r, attempt: &attempt})
}

// FromContext returns the recorder passed with WithRecorder or WithAttempt, or nil.
func FromContext(ctx context.Context) *Recorder {
	value, _ := ctx.Value(contextKey{}).(contextValue)

	return value.recorder
}

// AttemptFromContext returns the recorder and the attempt passed with WithAttempt.
func AttemptFromContext(ctx context.Context) (*Recorder, Attempt, bool) {
	value, _ := ctx.Value(contextKey{}).(contextValue)
	if value.recorder == nil || value.attempt == nil {
		return nil, Attempt{}, false
	}

	return value.recorder, *value.attempt, true
}

// Run is one deployment attempt being recorded. A nil Run records nothing.
type Run struct {
	recorder *Recorder

	mu    sync.Mutex
	entry portainer.StackDeployment
	files *portainer.StackDeploymentFiles
	// checkout is the stored checkout commit when the files were read
	checkout string
	// written is set once the entry is stored; an attempt for a stack that is not
	// saved yet, such as a Kubernetes stack being created, is stored when it ends
	written  bool
	finished bool
}

// Begin captures the stack files and writes a pending entry. Read the files
// before anything changes them: a failed update restores them afterwards.
// Every Begin must be followed by Finish; defer Release right after Begin so a
// panic ends the entry too.
func (r *Recorder) Begin(ctx context.Context, stack *portainer.Stack, attempt Attempt) *Run {
	if r == nil || r.store == nil || r.store.StackDeployment() == nil || stack == nil {
		return nil
	}

	run := r.newRun(stack, attempt)
	run.capture(ctx, stack)
	run.begin(stack)

	return run
}

// begin writes the pending entry, unless the stack is not saved yet.
func (run *Run) begin(stack *portainer.Stack) {
	if err := run.recorder.store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		stored, err := tx.Stack().Read(stack.ID)
		if tx.IsErrObjectNotFound(err) {
			return nil
		} else if err != nil {
			return err
		}

		if stack.WorkflowID != 0 && stored.GitCheckoutCommit != run.checkout {
			// A fetch replaced the checkout while the files were read: they may
			// belong to either commit, so keep neither the copy nor the hash
			run.dropFiles(changedNote)
			run.entry.Commit = cmp.Or(stored.GitCheckoutCommit, run.entry.Commit)
		}

		if err := run.saveFilesTx(tx); err != nil {
			return err
		}

		if err := tx.StackDeployment().Create(&run.entry); err != nil {
			return err
		}
		run.written = true

		return nil
	}); err != nil {
		log.Warn().Err(err).Int("stack_id", int(stack.ID)).Msg("unable to record the stack deployment")
	}
}

// newRun starts an entry for the attempt without reading anything.
func (r *Recorder) newRun(stack *portainer.Stack, attempt Attempt) *Run {
	if attempt.Action == "" {
		attempt.Action = portainer.StackDeploymentActionDeploy
	}
	if attempt.Trigger == "" {
		attempt.Trigger = portainer.StackDeploymentTriggerUnknown
	}
	if attempt.Actor.Name == "" && attempt.Actor.UserID == 0 {
		attempt.Actor = System
	}

	run := &Run{
		recorder: r,
		entry: portainer.StackDeployment{
			StackID:       stack.ID,
			StackName:     stack.Name,
			StackType:     stack.Type,
			EnvironmentID: stack.EndpointID,
			Action:        attempt.Action,
			Trigger:       attempt.Trigger,
			ActorUserID:   attempt.Actor.UserID,
			Actor:         attempt.Actor.Name,
			StartedAt:     r.now().Unix(),
			Outcome:       portainer.StackDeploymentOutcomePending,
			EntryPoint:    stack.EntryPoint,
		},
	}

	return run
}

// Failed records an attempt that failed before it deployed anything, such as a
// redeploy whose repository could not be fetched. No files are read or stored.
func (r *Recorder) Failed(stack *portainer.Stack, attempt Attempt, repositoryURL, referenceName string) {
	if r == nil || r.store == nil || r.store.StackDeployment() == nil || stack == nil {
		return
	}

	run := r.newRun(stack, attempt)
	run.entry.RepositoryURL = RedactURL(repositoryURL)
	run.entry.ReferenceName = referenceName
	run.entry.FilesNote = notFetchedNote
	run.Finish(errNotFetched)
}

var errNotFetched = errors.New("the repository could not be fetched")

// capture reads the Git details and the declared stack files. Failing to read them
// never fails the deployment: the entry then says why it has no copy.
func (run *Run) capture(ctx context.Context, stack *portainer.Stack) {
	if stack.WorkflowID != 0 {
		// The stored commit and the files must come from the same checkout. A
		// deployment never waits for a fetch: it then keeps no copy.
		unlock, ok := checkoutlock.TryLock(ctx, stack.ID, checkoutWait)
		defer unlock()

		run.captureGit(stack)
		if !ok {
			run.entry.FilesNote = fetchingNote

			return
		}
	}

	if slices.ContainsFunc(append([]string{stack.EntryPoint}, stack.AdditionalFiles...), declaresGeneratedFile) {
		run.entry.FilesNote = generatedNote
		return
	}

	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), readTimeout)
	defer cancel()

	contents, revision, err := projectfiles.ReadAll(readCtx, stack.ProjectPath, stack.EntryPoint, stack.AdditionalFiles)
	if err != nil {
		log.Debug().Err(err).Int("stack_id", int(stack.ID)).Msg("unable to read the stack files for the deployment history")
		run.entry.FilesNote = unreadableNote

		return
	}

	run.entry.FilesHash = revision
	total := 0
	files := make([]portainer.StackDeploymentFile, 0, len(contents))
	for _, content := range contents {
		run.entry.Files = append(run.entry.Files, portainer.StackDeploymentFileInfo{
			Path:   content.Path,
			SHA256: content.SHA256,
			Size:   int64(len(content.Content)),
		})
		files = append(files, portainer.StackDeploymentFile{Path: content.Path, Content: content.Content})
		total += len(content.Content)
	}

	if total > MaxStoredBytes {
		run.entry.FilesNote = tooLargeNote
		return
	}

	run.files = &portainer.StackDeploymentFiles{StackID: stack.ID, FilesHash: revision, Files: files}
}

// captureGit records the repository, reference and commit of a Git stack. The
// deployment record of the stack names what is being deployed, such as a new
// reference a redeploy saves only afterwards; the Git source names it otherwise.
// The commit falls back like the remote deployer's: checkout, deployment, source.
func (run *Run) captureGit(stack *portainer.Stack) {
	deployment := stack.CurrentDeploymentInfo
	if deployment == nil {
		deployment = &portainer.StackDeploymentInfo{}
	}

	run.entry.Commit = cmp.Or(stack.GitCheckoutCommit, deployment.ConfigHash)
	run.entry.RepositoryURL = RedactURL(deployment.RepositoryURL)
	run.entry.ReferenceName = deployment.ReferenceName

	_ = run.recorder.store.ViewTx(func(tx dataservices.DataStoreTx) error {
		if stored, err := tx.Stack().Read(stack.ID); err == nil {
			// The commit recorded with the checkout, which a fetch updates with the
			// files. The stored stack decides even when it has none: a restored legacy
			// checkout clears it while a copy read earlier may still name the clone.
			run.checkout = stored.GitCheckoutCommit
			storedHash := ""
			if stored.CurrentDeploymentInfo != nil {
				storedHash = stored.CurrentDeploymentInfo.ConfigHash
			}
			run.entry.Commit = cmp.Or(stored.GitCheckoutCommit, storedHash)
		}

		recorded := deployment.RepositoryURL != ""
		if run.checkout != "" && deployment.ConfigHash != "" && !strings.EqualFold(deployment.ConfigHash, run.checkout) {
			// A failed GitOps deployment keeps the previous deployment record but the
			// new checkout, which the Git source fetched
			run.entry.RepositoryURL = ""
			run.entry.ReferenceName = ""
			recorded = false
		}

		src, file, err := workflows.GitSourceAndArtifactForStack(tx, source.InsecureNewAdminContext(), stack.WorkflowID, stack.ID)
		if err != nil || src == nil || src.Git == nil {
			return err
		}

		if file != nil {
			run.entry.Commit = cmp.Or(run.entry.Commit, file.Hash)
		}
		if recorded {
			// An empty reference there is the default branch; the source may name a
			// branch that was saved but not fetched yet
			return nil
		}

		run.entry.RepositoryURL = RedactURL(src.Git.URL)
		if file != nil {
			run.entry.ReferenceName = file.Ref
		}

		return nil
	})
}

// declaresGeneratedFile tells a declared path that names the env file Vessel
// writes into the project folder, whatever its case on case-insensitive disks.
func declaresGeneratedFile(name string) bool {
	return strings.EqualFold(strings.TrimPrefix(name, "./"), generatedEnvFile)
}

// dropFiles forgets the files read for the entry.
func (run *Run) dropFiles(note string) {
	run.files = nil
	run.entry.Files = nil
	run.entry.FilesHash = ""
	run.entry.FilesNote = note
}

// saveFilesTx stores the run's file copy unless the stack already has one with that hash.
func (run *Run) saveFilesTx(tx dataservices.DataStoreTx) error {
	if run.files == nil {
		return nil
	}

	exists, err := tx.StackDeployment().HasFiles(run.files.StackID, run.files.FilesHash)
	if err != nil {
		return err
	}

	if !exists {
		if err := tx.StackDeployment().SaveFiles(run.files); err != nil {
			return err
		}
	}

	run.entry.FilesStored = true

	return nil
}

var errPanicked = errors.New("the deployment panicked")

// Release ends a run whose deployment did not reach Finish, for example because
// it panicked, and then lets the panic continue. Defer it right after Begin.
func (run *Run) Release() {
	if run == nil {
		return
	}

	if p := recover(); p != nil {
		run.Finish(errPanicked)
		panic(p)
	}

	run.Finish(errPanicked)
}

// Finish records how the attempt ended. Only the first call counts. Nothing is
// written once the stack was deleted: its history went with it.
func (run *Run) Finish(deployErr error) {
	if run == nil {
		return
	}

	run.mu.Lock()
	defer run.mu.Unlock()

	if run.finished {
		return
	}
	run.finished = true

	run.entry.FinishedAt = run.recorder.now().Unix()
	run.entry.Outcome = portainer.StackDeploymentOutcomeSuccess
	if deployErr != nil {
		run.entry.Outcome = portainer.StackDeploymentOutcomeFailed
		run.entry.Message = failedMessage
	}

	if err := run.recorder.store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		exists, err := tx.Stack().Exists(run.entry.StackID)
		if err != nil || !exists {
			return err
		}

		if merged, err := run.mergeRepeatTx(tx); err != nil || merged {
			return err
		}

		if !run.written {
			if err := run.saveFilesTx(tx); err != nil {
				return err
			}
		}

		if run.written {
			return tx.StackDeployment().Update(run.entry.ID, &run.entry)
		}

		return tx.StackDeployment().Create(&run.entry)
	}); err != nil {
		log.Warn().Err(err).Int("stack_id", int(run.entry.StackID)).Msg("unable to record the end of a stack deployment")
	}
}

// mergeRepeatTx folds an automated deployment into the newest entry of the stack
// when that one ran the same way on the same commit and files and ended the same,
// success or failure. Polling with forced redeploys would otherwise push every
// real change out of the bounded history within hours, also while it keeps failing.
func (run *Run) mergeRepeatTx(tx dataservices.DataStoreTx) (bool, error) {
	entry := &run.entry
	if !automated(entry.Trigger) {
		return false, nil
	}

	entries, err := tx.StackDeployment().ReadByStack(entry.StackID)
	if err != nil {
		return false, err
	}

	for _, previous := range entries {
		if previous.ID == entry.ID || previous.Outcome == portainer.StackDeploymentOutcomePending {
			continue
		}

		if !sameRun(previous, *entry) {
			return false, nil
		}

		previous.Repeats++
		previous.LastFinishedAt = entry.FinishedAt
		if err := tx.StackDeployment().Update(previous.ID, &previous); err != nil {
			return false, err
		}

		if run.written {
			if err := tx.StackDeployment().Delete(entry.ID); err != nil {
				return false, err
			}
		}

		return true, nil
	}

	return false, nil
}

// sameRun tells two finished entries apart only by when they ran.
func sameRun(a, b portainer.StackDeployment) bool {
	return a.Outcome == b.Outcome && a.Message == b.Message && a.Action == b.Action && a.Trigger == b.Trigger &&
		a.Commit == b.Commit && a.FilesHash == b.FilesHash && a.FilesStored == b.FilesStored && a.FilesNote == b.FilesNote &&
		a.EnvironmentID == b.EnvironmentID && a.RepositoryURL == b.RepositoryURL && a.ReferenceName == b.ReferenceName &&
		a.EntryPoint == b.EntryPoint
}

func automated(trigger portainer.StackDeploymentTrigger) bool {
	switch trigger {
	case portainer.StackDeploymentTriggerGitOps, portainer.StackDeploymentTriggerWebhook, portainer.StackDeploymentTriggerSchedule:
		return true
	}

	return false
}

// Deployment matches deployments.StackDeploymentConfiger without importing it.
type Deployment interface {
	Deploy(ctx context.Context) error
	Undeploy(ctx context.Context) error
	GetResponse() string
}

type recordedDeployment struct {
	Deployment
	recorder *Recorder
	stack    *portainer.Stack
	attempt  Attempt
}

// Deploy records the attempt around the whole deployment, so failures before
// the engine runs, such as validation, are recorded as well.
func (d *recordedDeployment) Deploy(ctx context.Context) error {
	run := d.recorder.Begin(ctx, d.stack, d.attempt)
	defer run.Release()

	err := d.Deployment.Deploy(ctx)
	run.Finish(err)

	return err
}

// Deployment wraps a stack deployment so that running it records a history entry.
// The stack files are read when the deployment starts, not when it is wrapped.
func (r *Recorder) Deployment(inner Deployment, stack *portainer.Stack, attempt Attempt) Deployment {
	if r == nil || inner == nil || stack == nil {
		return inner
	}

	return &recordedDeployment{Deployment: inner, recorder: r, stack: stack, attempt: attempt}
}

// FinalizeInterruptedTx ends the entries a previous server process left pending
// as "unknown": it stopped before it could tell how the deployment ended.
func FinalizeInterruptedTx(tx dataservices.DataStoreTx, now time.Time) error {
	entries, err := tx.StackDeployment().ReadAll(func(entry portainer.StackDeployment) bool {
		return entry.Outcome == portainer.StackDeploymentOutcomePending
	})
	if err != nil {
		return err
	}

	for _, entry := range entries {
		entry.Outcome = portainer.StackDeploymentOutcomeUnknown
		entry.Message = interruptedMessage
		entry.FinishedAt = now.Unix()
		if err := tx.StackDeployment().Update(entry.ID, &entry); err != nil {
			return err
		}
	}

	return nil
}

// RedactURL removes credentials, query and fragment from a repository URL. For
// scp-like addresses (user@host:path) it keeps the part after the user.
func RedactURL(raw string) string {
	if parsed, err := url.Parse(raw); err == nil && parsed.Scheme != "" && parsed.Host != "" {
		parsed.User = nil
		parsed.RawQuery = ""
		parsed.ForceQuery = false
		parsed.Fragment = ""
		parsed.RawFragment = ""

		return parsed.String()
	}

	if i := strings.LastIndex(raw, "@"); i >= 0 {
		raw = raw[i+1:]
	}
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		raw = raw[:i]
	}

	return raw
}

// TriggerFromImageUpdate maps the trigger the image update history uses for the
// same request to a deployment trigger.
func TriggerFromImageUpdate(trigger portainer.ImageUpdateTrigger) portainer.StackDeploymentTrigger {
	switch trigger {
	case portainer.ImageUpdateTriggerManual, portainer.ImageUpdateTriggerRollback:
		return portainer.StackDeploymentTriggerManual
	case portainer.ImageUpdateTriggerGitOps:
		return portainer.StackDeploymentTriggerGitOps
	case portainer.ImageUpdateTriggerWebhook:
		return portainer.StackDeploymentTriggerWebhook
	case portainer.ImageUpdateTriggerExtension:
		return portainer.StackDeploymentTriggerExtension
	case portainer.ImageUpdateTriggerSchedule:
		return portainer.StackDeploymentTriggerSchedule
	}

	return portainer.StackDeploymentTriggerUnknown
}
