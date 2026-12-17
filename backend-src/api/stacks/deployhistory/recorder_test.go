package deployhistory

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/dataservices/source"
	"github.com/portainer/portainer/api/dataservices/stackdeployment"
	"github.com/portainer/portainer/api/datastore"
	"github.com/portainer/portainer/api/filesystem"
	gittypes "github.com/portainer/portainer/api/git/types"
	"github.com/portainer/portainer/api/stacks/checkoutlock"

	"github.com/stretchr/testify/require"
)

const composeFile = "services:\n  web:\n    image: nginx:1.27\n"

var (
	manual = Attempt{Action: portainer.StackDeploymentActionUpdate, Trigger: portainer.StackDeploymentTriggerManual, Actor: Actor{UserID: 1, Name: "admin"}}
	gitOps = Attempt{Action: portainer.StackDeploymentActionRedeploy, Trigger: portainer.StackDeploymentTriggerGitOps, Actor: System}
)

type fixture struct {
	store    *datastore.Store
	recorder *Recorder
	stack    *portainer.Stack
	now      int64
}

func newFixture(t *testing.T) *fixture {
	t.Helper()

	_, store := datastore.MustNewTestStore(t, true, false)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filesystem.JoinPaths(dir, "docker-compose.yml"), []byte(composeFile), 0o600))

	stack := &portainer.Stack{ID: 3, Name: "web", EndpointID: 1, Type: portainer.DockerComposeStack, ProjectPath: dir, EntryPoint: "docker-compose.yml"}
	require.NoError(t, store.Stack().Create(stack))

	f := &fixture{store: store, recorder: NewRecorder(store), stack: stack, now: 1000}
	f.recorder.now = func() time.Time {
		f.now++
		return time.Unix(f.now, 0)
	}

	return f
}

func (f *fixture) entries(t *testing.T) []portainer.StackDeployment {
	t.Helper()

	entries, err := f.store.StackDeployment().ReadByStack(f.stack.ID)
	require.NoError(t, err)

	return entries
}

func (f *fixture) deploy(t *testing.T, attempt Attempt, deployErr error) {
	t.Helper()

	run := f.recorder.Begin(context.Background(), f.stack, attempt)
	defer run.Release()
	run.Finish(deployErr)
}

func TestRunRecordsAPendingEntryThenTheOutcome(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	run := f.recorder.Begin(context.Background(), f.stack, manual)
	pending := f.entries(t)
	require.Len(t, pending, 1)
	require.Equal(t, portainer.StackDeploymentOutcomePending, pending[0].Outcome)
	require.Equal(t, "admin", pending[0].Actor)
	require.Equal(t, portainer.StackDeploymentActionUpdate, pending[0].Action)

	run.Finish(nil)
	run.Finish(errors.New("ignored: only the first call counts"))

	entry := f.entries(t)[0]
	require.Equal(t, portainer.StackDeploymentOutcomeSuccess, entry.Outcome)
	require.NotZero(t, entry.FinishedAt)
	require.True(t, strings.HasPrefix(entry.FilesHash, "sha256:"))
	require.True(t, entry.FilesStored)
	require.Equal(t, []portainer.StackDeploymentFileInfo{{Path: "docker-compose.yml", SHA256: entry.Files[0].SHA256, Size: int64(len(composeFile))}}, entry.Files)

	files, err := f.store.StackDeployment().ReadFiles(f.stack.ID, entry.FilesHash)
	require.NoError(t, err)
	require.Equal(t, composeFile, string(files.Files[0].Content))
}

func TestFailedDeploymentsKeepNoErrorText(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.deploy(t, manual, errors.New("vault value s3cr3t leaked into the error"))

	entry := f.entries(t)[0]
	require.Equal(t, portainer.StackDeploymentOutcomeFailed, entry.Outcome)
	require.Equal(t, failedMessage, entry.Message)
	require.NotContains(t, entry.Message, "s3cr3t")
}

func TestTheFilesHashMatchesTheStackFileRevision(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.deploy(t, manual, nil)

	files, revision, err := readRevision(f.stack)
	require.NoError(t, err)
	require.NotEmpty(t, files)
	require.Equal(t, revision, f.entries(t)[0].FilesHash)
}

func TestTheGeneratedEnvFileIsNeverCopied(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"stack.env", "Stack.ENV", "./stack.env"} {
		f := newFixture(t)
		require.NoError(t, os.WriteFile(filesystem.JoinPaths(f.stack.ProjectPath, "stack.env"), []byte("TOKEN=s3cr3t\n"), 0o600))
		f.stack.AdditionalFiles = []string{name}

		f.deploy(t, manual, nil)

		entry := f.entries(t)[0]
		require.False(t, entry.FilesStored, name)
		require.Empty(t, entry.FilesHash, name)
		require.Empty(t, entry.Files, name)
		require.Equal(t, generatedNote, entry.FilesNote, name)

		all, err := f.store.StackDeployment().ReadAllFiles()
		require.NoError(t, err)
		require.Empty(t, all, name)
	}
}

func TestLargeFilesAreHashedButNotStored(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	require.NoError(t, os.WriteFile(filesystem.JoinPaths(f.stack.ProjectPath, "docker-compose.yml"), []byte(strings.Repeat("#", MaxStoredBytes+1)), 0o600))

	f.deploy(t, manual, nil)

	entry := f.entries(t)[0]
	require.NotEmpty(t, entry.FilesHash)
	require.False(t, entry.FilesStored)
	require.Equal(t, tooLargeNote, entry.FilesNote)
	require.Len(t, entry.Files, 1)
}

func TestUnreadableFilesDoNotStopTheRecord(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.stack.AdditionalFiles = []string{"missing.yml"}

	f.deploy(t, manual, nil)

	entry := f.entries(t)[0]
	require.Equal(t, portainer.StackDeploymentOutcomeSuccess, entry.Outcome)
	require.Empty(t, entry.FilesHash)
	require.Equal(t, unreadableNote, entry.FilesNote)
}

func TestNothingIsWrittenBackForADeletedStack(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	run := f.recorder.Begin(context.Background(), f.stack, manual)
	require.NoError(t, f.store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		if err := tx.Stack().Delete(f.stack.ID); err != nil {
			return err
		}

		return tx.StackDeployment().DeleteByStack(f.stack.ID)
	}))
	run.Finish(nil)

	require.Empty(t, f.entries(t))
	all, err := f.store.StackDeployment().ReadAllFiles()
	require.NoError(t, err)
	require.Empty(t, all)
}

func TestAStackSavedAfterItsDeploymentIsRecordedWhenItEnds(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	unsaved := *f.stack
	unsaved.ID = 9
	unsaved.Type = portainer.KubernetesStack

	run := f.recorder.Begin(context.Background(), &unsaved, Attempt{Action: portainer.StackDeploymentActionCreate})
	entries, err := f.store.StackDeployment().ReadByStack(9)
	require.NoError(t, err)
	require.Empty(t, entries, "nothing is written before the stack exists")

	require.NoError(t, f.store.Stack().Create(&unsaved))
	run.Finish(nil)

	entries, err = f.store.StackDeployment().ReadByStack(9)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, portainer.StackDeploymentOutcomeSuccess, entries[0].Outcome)
	require.Equal(t, portainer.StackDeploymentTriggerUnknown, entries[0].Trigger)
	require.Equal(t, SystemActor, entries[0].Actor)
	require.True(t, entries[0].FilesStored)

	failed := unsaved
	failed.ID = 10
	run = f.recorder.Begin(context.Background(), &failed, Attempt{Action: portainer.StackDeploymentActionCreate})
	run.Finish(errors.New("the stack was never saved"))
	entries, err = f.store.StackDeployment().ReadByStack(10)
	require.NoError(t, err)
	require.Empty(t, entries)
}

func TestRepeatedAutomatedDeploymentsFoldIntoTheNewestEntry(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	for range 3 {
		f.deploy(t, gitOps, nil)
	}

	entries := f.entries(t)
	require.Len(t, entries, 1)
	require.Equal(t, 2, entries[0].Repeats)
	require.NotZero(t, entries[0].LastFinishedAt)

	// A user's deployment is always its own entry, and a failure too
	f.deploy(t, manual, nil)
	f.deploy(t, gitOps, nil)
	f.deploy(t, gitOps, errors.New("failed"))
	f.deploy(t, gitOps, nil)

	entries = f.entries(t)
	require.Len(t, entries, 5)

	// New files end the repetition
	require.NoError(t, os.WriteFile(filesystem.JoinPaths(f.stack.ProjectPath, "docker-compose.yml"), []byte(composeFile+"# change\n"), 0o600))
	f.deploy(t, gitOps, nil)
	require.Len(t, f.entries(t), 6)

	all, err := f.store.StackDeployment().ReadAllFiles()
	require.NoError(t, err)
	require.Len(t, all, 2, "entries with the same files share one copy")
}

func TestReleaseEndsARunThatNeverFinished(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	require.Panics(t, func() {
		run := f.recorder.Begin(context.Background(), f.stack, manual)
		defer run.Release()
		panic("deploy")
	})

	require.Equal(t, portainer.StackDeploymentOutcomeFailed, f.entries(t)[0].Outcome)
}

func TestFinalizeInterruptedEndsPendingEntries(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	_ = f.recorder.Begin(context.Background(), f.stack, manual)
	f.deploy(t, manual, nil)

	require.NoError(t, f.store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		return FinalizeInterruptedTx(tx, time.Unix(5000, 0))
	}))

	entries := f.entries(t)
	require.Len(t, entries, 2)
	require.Equal(t, portainer.StackDeploymentOutcomeSuccess, entries[0].Outcome)
	require.Equal(t, portainer.StackDeploymentOutcomeUnknown, entries[1].Outcome)
	require.Equal(t, interruptedMessage, entries[1].Message)
	require.Equal(t, int64(5000), entries[1].FinishedAt)
}

func TestGitDetailsComeFromTheSourceAndTheStoredCheckout(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	src := &portainer.Source{Type: portainer.SourceTypeGit, Git: &gittypes.GitSource{URL: "https://user:token@git.example.com/org/stacks.git?private=1#frag"}}
	require.NoError(t, f.store.Source().Create(source.InsecureNewAdminContext(), src))
	workflow := &portainer.Workflow{Artifacts: []portainer.Artifact{{StackID: f.stack.ID, Files: []portainer.ArtifactFile{{SourceID: src.ID, Path: "docker-compose.yml", Ref: "refs/heads/main"}}}}}
	require.NoError(t, f.store.Workflow().Create(workflow))

	f.stack.WorkflowID = workflow.ID
	f.stack.GitCheckoutCommit = strings.Repeat("a", 40)
	stored := *f.stack
	stored.GitCheckoutCommit = strings.Repeat("b", 40)
	require.NoError(t, f.store.Stack().Update(f.stack.ID, &stored))

	f.deploy(t, gitOps, nil)

	entry := f.entries(t)[0]
	// The source service stores the URL without ".git"; credentials, query and fragment never reach the entry
	require.Equal(t, "https://git.example.com/org/stacks", entry.RepositoryURL)
	require.Equal(t, "refs/heads/main", entry.ReferenceName)
	require.Equal(t, strings.Repeat("b", 40), entry.Commit, "the commit recorded with the checkout wins")
}

func TestRedactURL(t *testing.T) {
	t.Parallel()

	for raw, want := range map[string]string{
		"https://github.com/org/repo.git":              "https://github.com/org/repo.git",
		"https://user:pass@github.com/org/repo.git":    "https://github.com/org/repo.git",
		"https://github.com/org/repo.git?token=x#main": "https://github.com/org/repo.git",
		"git@github.com:org/repo.git":                  "github.com:org/repo.git",
		"ssh://git@github.com/org/repo.git":            "ssh://github.com/org/repo.git",
	} {
		require.Equal(t, want, RedactURL(raw), raw)
	}
}

func TestDeploymentWrapperRecordsTheWholeDeployment(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	inner := &fakeDeployment{err: errors.New("validation failed")}

	err := f.recorder.Deployment(inner, f.stack, manual).Deploy(context.Background())
	require.Error(t, err)
	require.Equal(t, portainer.StackDeploymentOutcomeFailed, f.entries(t)[0].Outcome)

	var nilRecorder *Recorder
	require.Equal(t, Deployment(inner), nilRecorder.Deployment(inner, f.stack, manual))
}

type fakeDeployment struct{ err error }

func (d *fakeDeployment) Deploy(context.Context) error   { return d.err }
func (d *fakeDeployment) Undeploy(context.Context) error { return nil }
func (d *fakeDeployment) GetResponse() string            { return "" }

func TestFilesKeepTheirDeclaredOrder(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	for _, name := range []string{"b.yml", "a.yml"} {
		require.NoError(t, os.WriteFile(filesystem.JoinPaths(f.stack.ProjectPath, name), []byte("services: {}\n"), 0o600))
	}

	f.stack.AdditionalFiles = []string{"b.yml", "a.yml"}
	f.deploy(t, manual, nil)
	f.stack.AdditionalFiles = []string{"a.yml", "b.yml"}
	f.deploy(t, manual, nil)

	entries := f.entries(t)
	require.Equal(t, []string{"docker-compose.yml", "a.yml", "b.yml"}, filePaths(entries[0].Files))
	require.Equal(t, []string{"docker-compose.yml", "b.yml", "a.yml"}, filePaths(entries[1].Files))
	require.NotEqual(t, entries[0].FilesHash, entries[1].FilesHash, "the order is part of the hash")

	files, err := f.store.StackDeployment().ReadFiles(f.stack.ID, entries[1].FilesHash)
	require.NoError(t, err)
	require.Equal(t, "b.yml", files.Files[1].Path)
}

func filePaths(files []portainer.StackDeploymentFileInfo) []string {
	paths := make([]string, 0, len(files))
	for _, file := range files {
		paths = append(paths, file.Path)
	}

	return paths
}

func gitFixture(t *testing.T, artifactHash string) *fixture {
	t.Helper()

	f := newFixture(t)
	src := &portainer.Source{Type: portainer.SourceTypeGit, Git: &gittypes.GitSource{URL: "https://git.example.com/org/stacks"}}
	require.NoError(t, f.store.Source().Create(source.InsecureNewAdminContext(), src))
	workflow := &portainer.Workflow{Artifacts: []portainer.Artifact{{StackID: f.stack.ID, Files: []portainer.ArtifactFile{{SourceID: src.ID, Path: "docker-compose.yml", Ref: "refs/heads/main", Hash: artifactHash}}}}}
	require.NoError(t, f.store.Workflow().Create(workflow))
	f.stack.WorkflowID = workflow.ID
	require.NoError(t, f.store.Stack().Update(f.stack.ID, f.stack))

	return f
}

func TestTheDeploymentRecordNamesTheAttemptedReference(t *testing.T) {
	t.Parallel()

	f := gitFixture(t, "")
	f.stack.CurrentDeploymentInfo = &portainer.StackDeploymentInfo{RepositoryURL: "https://git.example.com/org/stacks", ReferenceName: "refs/heads/changed"}

	f.deploy(t, manual, nil)

	require.Equal(t, "refs/heads/changed", f.entries(t)[0].ReferenceName)
}

func TestLegacyGitStacksFallBackToTheSourceCommit(t *testing.T) {
	t.Parallel()

	f := gitFixture(t, strings.Repeat("c", 40))

	f.deploy(t, Attempt{Action: portainer.StackDeploymentActionStart}, nil)

	require.Equal(t, strings.Repeat("c", 40), f.entries(t)[0].Commit)
}

func TestAFetchDuringTheReadKeepsNoCopy(t *testing.T) {
	t.Parallel()

	f := gitFixture(t, "")

	run := f.recorder.newRun(f.stack, manual)
	run.capture(context.Background(), f.stack)
	require.NotEmpty(t, run.entry.FilesHash)

	// A fetch replaces the checkout after the files were read
	stored := *f.stack
	stored.GitCheckoutCommit = strings.Repeat("d", 40)
	require.NoError(t, f.store.Stack().Update(f.stack.ID, &stored))

	run.begin(f.stack)
	run.Finish(nil)

	entry := f.entries(t)[0]
	require.False(t, entry.FilesStored)
	require.Empty(t, entry.FilesHash)
	require.Equal(t, changedNote, entry.FilesNote)
	require.Equal(t, strings.Repeat("d", 40), entry.Commit)

	f.deploy(t, manual, nil)
	require.True(t, f.entries(t)[0].FilesStored, "an unchanged checkout keeps its copy")
}

func TestFailedFetchesAreRecordedWithoutFiles(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.recorder.Failed(f.stack, manual, "https://user:token@git.example.com/org/stacks.git", "refs/heads/next")

	entry := f.entries(t)[0]
	require.Equal(t, portainer.StackDeploymentOutcomeFailed, entry.Outcome)
	require.Equal(t, "https://git.example.com/org/stacks.git", entry.RepositoryURL)
	require.Equal(t, "refs/heads/next", entry.ReferenceName)
	require.Empty(t, entry.FilesHash)
	require.Equal(t, notFetchedNote, entry.FilesNote)
}

func TestRepeatedAutomatedFailuresAndUnreadableFilesFoldToo(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.deploy(t, manual, nil)
	for range stackdeployment.RetainedPerStack + 5 {
		f.deploy(t, gitOps, errors.New("pull access denied"))
	}

	entries := f.entries(t)
	require.Len(t, entries, 2, "the user's deployment stays")
	require.Equal(t, portainer.StackDeploymentOutcomeFailed, entries[0].Outcome)
	require.Equal(t, stackdeployment.RetainedPerStack+4, entries[0].Repeats)

	f.stack.AdditionalFiles = []string{"missing.yml"}
	for range 3 {
		f.deploy(t, gitOps, nil)
	}

	entries = f.entries(t)
	require.Len(t, entries, 3)
	require.Equal(t, unreadableNote, entries[0].FilesNote)
	require.Equal(t, 2, entries[0].Repeats)
}

// Not parallel: the checkout lock is shared by every test of stack 3
func TestADeploymentDuringAFetchKeepsNoCopy(t *testing.T) {
	f := gitFixture(t, "")
	stored := *f.stack
	stored.GitCheckoutCommit = strings.Repeat("a", 40)
	require.NoError(t, f.store.Stack().Update(f.stack.ID, &stored))

	unlock := checkoutlock.Lock(f.stack.ID)
	f.deploy(t, manual, nil)
	unlock()

	entry := f.entries(t)[0]
	require.False(t, entry.FilesStored)
	require.Empty(t, entry.FilesHash)
	require.Equal(t, fetchingNote, entry.FilesNote)
	require.Equal(t, strings.Repeat("a", 40), entry.Commit, "the commit is still known")

	f.deploy(t, manual, nil)
	require.True(t, f.entries(t)[0].FilesStored, "the copy is kept once the fetch is done")
}

func TestAnOlderDeploymentRecordDoesNotNameTheCheckout(t *testing.T) {
	t.Parallel()

	f := gitFixture(t, "")
	stored := *f.stack
	stored.GitCheckoutCommit = strings.Repeat("b", 40)
	require.NoError(t, f.store.Stack().Update(f.stack.ID, &stored))

	// A failed GitOps deployment put back the record of commit A, but the checkout
	// holds commit B, which the Git source fetched
	f.stack.CurrentDeploymentInfo = &portainer.StackDeploymentInfo{
		RepositoryURL: "https://git.example.com/org/old",
		ReferenceName: "refs/heads/old",
		ConfigHash:    strings.Repeat("a", 40),
	}

	f.deploy(t, Attempt{Action: portainer.StackDeploymentActionMigrate}, nil)

	entry := f.entries(t)[0]
	require.Equal(t, strings.Repeat("b", 40), entry.Commit)
	require.Equal(t, "https://git.example.com/org/stacks", entry.RepositoryURL)
	require.Equal(t, "refs/heads/main", entry.ReferenceName)
}

func TestRunsFromOtherRepositoriesOrEntryPointsDoNotFold(t *testing.T) {
	t.Parallel()

	f := gitFixture(t, "")
	stored := *f.stack
	stored.GitCheckoutCommit = strings.Repeat("c", 40)
	require.NoError(t, f.store.Stack().Update(f.stack.ID, &stored))

	for _, url := range []string{"https://git.example.com/org/one", "https://git.example.com/org/two"} {
		f.stack.CurrentDeploymentInfo = &portainer.StackDeploymentInfo{RepositoryURL: url, ReferenceName: "refs/heads/main", ConfigHash: strings.Repeat("c", 40)}
		f.deploy(t, gitOps, errors.New("failed"))
	}
	require.Len(t, f.entries(t), 2)

	for _, entryPoint := range []string{"missing-one.yml", "missing-two.yml"} {
		f.stack.EntryPoint = entryPoint
		f.deploy(t, gitOps, errors.New("failed"))
	}
	require.Len(t, f.entries(t), 4)
}

func TestTheDefaultBranchOfTheDeploymentRecordIsKept(t *testing.T) {
	t.Parallel()

	// The source names a branch saved without a redeploy; the checkout is still
	// the default branch the deployment record names
	f := gitFixture(t, "")
	f.stack.CurrentDeploymentInfo = &portainer.StackDeploymentInfo{RepositoryURL: "https://git.example.com/org/stacks"}

	f.deploy(t, Attempt{Action: portainer.StackDeploymentActionStart}, nil)

	require.Empty(t, f.entries(t)[0].ReferenceName)
}

func TestTheStoredStackDecidesTheCommitWhenItHasNoCheckout(t *testing.T) {
	t.Parallel()

	// A redeploy cloned commit B, then put the legacy checkout back and cleared
	// the stored commit; a rollback read the stack while B was stored
	f := gitFixture(t, "")
	stored := *f.stack
	stored.GitCheckoutCommit = ""
	stored.CurrentDeploymentInfo = &portainer.StackDeploymentInfo{ConfigHash: strings.Repeat("a", 40)}
	require.NoError(t, f.store.Stack().Update(f.stack.ID, &stored))
	f.stack.GitCheckoutCommit = strings.Repeat("b", 40)

	f.deploy(t, Attempt{Action: portainer.StackDeploymentActionRollback}, nil)

	require.Equal(t, strings.Repeat("a", 40), f.entries(t)[0].Commit)
}
