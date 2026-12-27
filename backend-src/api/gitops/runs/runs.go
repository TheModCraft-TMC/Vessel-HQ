// Package runs records GitOps runs, the jobs of the Workflows > Jobs tab: polls of a source
// that deployed stacks, and repository discovery checks of new commits. A run lists its
// workloads; their deployments stay in the stack deployment history, which the run links to.
package runs

import (
	"cmp"
	"slices"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/dataservices/source"
	gittypes "github.com/portainer/portainer/api/git/types"
)

// Status is the overall state of a run
type Status string

const (
	StatusRunning Status = "running"
	StatusSuccess Status = "success"
	// StatusPartial is a run where some workloads failed
	StatusPartial Status = "partial"
	StatusFailed  Status = "failed"
)

// Recorder writes GitOps runs. A nil Recorder records nothing.
type Recorder struct {
	store dataservices.DataStore
	now   func() time.Time
}

// NewRecorder returns a recorder
func NewRecorder(store dataservices.DataStore) *Recorder {
	return &Recorder{store: store, now: time.Now}
}

// Sync records a poll of a source that started at startedAt and redeployed stacks: one item
// for each GitOps deployment of those stacks that the poll started. A poll that deployed
// nothing is not recorded.
func (r *Recorder) Sync(sourceID portainer.SourceID, startedAt time.Time, stackIDs []portainer.StackID) error {
	if r == nil || len(stackIDs) == 0 {
		return nil
	}

	return r.store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		run := &portainer.GitOpsRun{
			SourceID:   sourceID,
			Kind:       portainer.GitOpsRunSync,
			Trigger:    portainer.StackDeploymentTriggerGitOps,
			StartedAt:  startedAt.Unix(),
			FinishedAt: r.now().Unix(),
			Items:      []portainer.GitOpsRunItem{},
		}

		commits := map[string]bool{}
		for _, stackID := range stackIDs {
			entries, err := tx.StackDeployment().ReadByStack(stackID)
			if err != nil {
				return err
			}

			for _, entry := range entries {
				if entry.Trigger != portainer.StackDeploymentTriggerGitOps || max(entry.StartedAt, entry.LastFinishedAt) < run.StartedAt {
					continue
				}

				run.Items = append(run.Items, itemFromDeployment(entry))
				run.ReferenceName = cmp.Or(run.ReferenceName, entry.ReferenceName)
				commits[entry.Commit] = true

				break
			}
		}

		if len(run.Items) == 0 {
			return nil
		}

		if len(commits) == 1 {
			for commit := range commits {
				run.Commit = commit
			}
		}

		run.RepositoryURL = repositoryURL(tx, sourceID)

		return tx.GitOpsRun().Create(run)
	})
}

// Discovery records a discovery check of a commit
func (r *Recorder) Discovery(src *portainer.Source, trigger portainer.StackDeploymentTrigger, commit string, startedAt time.Time, items []portainer.GitOpsRunItem, checkErr error) error {
	if r == nil || src == nil {
		return nil
	}

	run := &portainer.GitOpsRun{
		SourceID:   src.ID,
		Kind:       portainer.GitOpsRunDiscovery,
		Trigger:    trigger,
		Commit:     commit,
		StartedAt:  startedAt.Unix(),
		FinishedAt: r.now().Unix(),
		Items:      items,
	}
	if run.Items == nil {
		run.Items = []portainer.GitOpsRunItem{}
	}
	if src.Git != nil {
		run.RepositoryURL = gittypes.SanitizeURL(src.Git.URL)
	}
	if src.Discovery != nil {
		run.ReferenceName = src.Discovery.ReferenceName
	}
	if checkErr != nil {
		run.Error = checkErr.Error()
	}

	return r.store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		return tx.GitOpsRun().Create(run)
	})
}

func repositoryURL(tx dataservices.DataStoreTx, sourceID portainer.SourceID) string {
	src, err := tx.Source().Read(source.InsecureNewAdminContext(), sourceID)
	if err != nil || src.Git == nil {
		return ""
	}

	return gittypes.SanitizeURL(src.Git.URL)
}

func itemFromDeployment(entry portainer.StackDeployment) portainer.GitOpsRunItem {
	return portainer.GitOpsRunItem{
		Path:          entry.EntryPoint,
		EnvironmentID: entry.EnvironmentID,
		StackID:       entry.StackID,
		StackName:     entry.StackName,
		DeploymentID:  entry.ID,
		Status:        statusFromOutcome(entry.Outcome),
		Error:         failureMessage(entry),
	}
}

func statusFromOutcome(outcome portainer.StackDeploymentOutcome) portainer.GitOpsRunItemStatus {
	switch outcome {
	case portainer.StackDeploymentOutcomePending:
		return portainer.GitOpsRunItemPending
	case portainer.StackDeploymentOutcomeSuccess:
		return portainer.GitOpsRunItemSuccess
	default:
		return portainer.GitOpsRunItemFailed
	}
}

func failureMessage(entry portainer.StackDeployment) string {
	if entry.Outcome == portainer.StackDeploymentOutcomeSuccess || entry.Outcome == portainer.StackDeploymentOutcomePending {
		return ""
	}

	return cmp.Or(entry.Message, "The deployment failed; see the stack's deployment history")
}

// Resolve fills in the pending items of run from the stack deployment history: their
// deployment entry once it exists, and its outcome
func Resolve(tx dataservices.DataStoreTx, run *portainer.GitOpsRun) error {
	for i := range run.Items {
		item := &run.Items[i]
		if item.Status != portainer.GitOpsRunItemPending || item.StackID == 0 {
			continue
		}

		var entry *portainer.StackDeployment
		if item.DeploymentID != 0 {
			stored, err := tx.StackDeployment().Read(item.DeploymentID)
			if err != nil && !tx.IsErrObjectNotFound(err) {
				return err
			}
			entry = stored
		} else {
			entries, err := tx.StackDeployment().ReadByStack(item.StackID)
			if err != nil {
				return err
			}

			// The first deployment of the stack that started with the run
			slices.SortFunc(entries, func(a, b portainer.StackDeployment) int { return cmp.Compare(a.StartedAt, b.StartedAt) })
			for j := range entries {
				if entries[j].StartedAt >= run.StartedAt {
					entry = &entries[j]

					break
				}
			}
		}

		if entry == nil {
			continue
		}

		item.DeploymentID = entry.ID
		item.StackName = cmp.Or(item.StackName, entry.StackName)
		item.Status = statusFromOutcome(entry.Outcome)
		item.Error = cmp.Or(item.Error, failureMessage(*entry))
	}

	return nil
}

// RunStatus is the overall state of run
func RunStatus(run portainer.GitOpsRun) Status {
	if run.Error != "" {
		return StatusFailed
	}

	failed := 0
	for _, item := range run.Items {
		switch item.Status {
		case portainer.GitOpsRunItemPending:
			return StatusRunning
		case portainer.GitOpsRunItemFailed, portainer.GitOpsRunItemInvalid:
			failed++
		}
	}

	switch {
	case failed == 0:
		return StatusSuccess
	case failed == len(run.Items):
		return StatusFailed
	default:
		return StatusPartial
	}
}
