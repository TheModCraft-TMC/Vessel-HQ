// Package discovery deploys folders that are added to a Git repository with a portainer.yml.
//
// A Git source opts a branch into discovery. Each check reads the newest commit of the branch;
// when it changed, discovery clones it and lists the folders that hold a portainer.yml. The
// first check only records them. Later checks deploy each folder that was not there before, to
// the environment that its portainer.yml names or to the source's default target, and record
// the outcome by folder. A folder whose stack was created is never deployed again by discovery:
// the stack follows the repository through its own GitOps workflow. Folders that failed or
// were invalid are tried again on the next commit. Discovery never removes a stack.
package discovery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/dataservices/source"
	"github.com/portainer/portainer/api/filesystem"
	"github.com/portainer/portainer/api/gitops/targets"
	"github.com/portainer/portainer/api/stacks/stackutils"
	"github.com/portainer/portainer/pkg/endpoints"

	"github.com/rs/zerolog/log"
)

// MaxDeployments limits the folder records kept for a source; the oldest are dropped
const MaxDeployments = 500

// Workload is the kind of stack a folder becomes
type Workload string

const (
	// WorkloadDocker is a Compose stack, or a Swarm stack on a Swarm environment
	WorkloadDocker Workload = "docker"
	// WorkloadKubernetes is a Kubernetes stack of manifests
	WorkloadKubernetes Workload = "kubernetes"
)

// StackRequest is a stack that discovery creates for a folder
type StackRequest struct {
	SourceID      portainer.SourceID
	ReferenceName string
	Endpoint      *portainer.Endpoint
	Workload      Workload
	// Name is the stack name, derived from the folder path
	Name string
	// EntryPoint and AdditionalFiles are repository paths
	EntryPoint      string
	AdditionalFiles []string
	// Namespace is the Kubernetes namespace of a Kubernetes stack
	Namespace string
	Trigger   portainer.StackDeploymentTrigger
}

// StackCreator creates and deploys the stack of a discovered folder. The stack is only for
// administrators.
type StackCreator interface {
	CreateDiscoveredStack(ctx context.Context, request StackRequest) (portainer.StackID, error)
}

// RunRecorder records discovery checks as GitOps runs
type RunRecorder interface {
	Discovery(src *portainer.Source, trigger portainer.StackDeploymentTrigger, commit string, startedAt time.Time, items []portainer.GitOpsRunItem, checkErr error) error
}

// Service runs discovery for Git sources
type Service struct {
	dataStore dataservices.DataStore
	git       portainer.GitService
	creator   StackCreator
	// Runs records each check that deployed folders or failed; nil records nothing
	Runs RunRecorder
	now  func() time.Time

	mu      sync.Mutex
	running map[portainer.SourceID]bool
	pending map[portainer.SourceID]portainer.StackDeploymentTrigger
}

// NewService returns a discovery service
func NewService(dataStore dataservices.DataStore, git portainer.GitService, creator StackCreator) *Service {
	return &Service{
		dataStore: dataStore,
		git:       git,
		creator:   creator,
		now:       time.Now,
		running:   map[portainer.SourceID]bool{},
		pending:   map[portainer.SourceID]portainer.StackDeploymentTrigger{},
	}
}

// Run checks the source once. A check that is asked for while one runs for the same source
// runs after it, once, so a push that lands during a check is not missed.
func (s *Service) Run(ctx context.Context, sourceID portainer.SourceID, trigger portainer.StackDeploymentTrigger) error {
	if s == nil {
		return nil
	}

	s.mu.Lock()
	if s.running[sourceID] {
		s.pending[sourceID] = trigger
		s.mu.Unlock()

		return nil
	}
	s.running[sourceID] = true
	s.mu.Unlock()

	var errs []error
	for {
		if err := s.check(ctx, sourceID, trigger); err != nil {
			errs = append(errs, err)
		}

		s.mu.Lock()
		next, ok := s.pending[sourceID]
		delete(s.pending, sourceID)
		if !ok {
			delete(s.running, sourceID)
			s.mu.Unlock()

			return errors.Join(errs...)
		}
		s.mu.Unlock()

		trigger = next
	}
}

// Enabled reports whether discovery is on for src
func Enabled(src *portainer.Source) bool {
	return src != nil && src.Type == portainer.SourceTypeGit && src.Git != nil && src.Discovery != nil && src.Discovery.Enabled && src.Discovery.ReferenceName != ""
}

func (s *Service) check(ctx context.Context, sourceID portainer.SourceID, trigger portainer.StackDeploymentTrigger) error {
	admin := source.InsecureNewAdminContext()
	startedAt := s.now()

	src, err := s.dataStore.Source().Read(admin, sourceID)
	if dataservices.IsErrObjectNotFound(err) {
		return nil
	} else if err != nil {
		return fmt.Errorf("failed to read source %d: %w", sourceID, err)
	}

	if !Enabled(src) {
		return nil
	}

	state := *src.Discovery
	username, password := credentials(src)

	latest, err := s.git.LatestCommitID(ctx, src.Git.URL, state.ReferenceName, username, password, src.Git.TLSSkipVerify)
	if err != nil {
		return s.fail(src, trigger, "", startedAt, fmt.Errorf("cannot read the branch %s: %w", state.ReferenceName, err))
	}

	if latest == state.Commit {
		return nil
	}

	checkout, err := os.MkdirTemp("", "vessel-discovery-*")
	if err != nil {
		return fmt.Errorf("failed to create a folder for the checkout: %w", err)
	}
	defer func() {
		if err := os.RemoveAll(checkout); err != nil {
			log.Warn().Err(err).Str("folder", checkout).Msg("unable to remove the discovery checkout")
		}
	}()

	commit, err := s.git.CloneRepositoryWithCommit(ctx, checkout, src.Git.URL, state.ReferenceName, username, password, src.Git.TLSSkipVerify)
	if err != nil {
		return s.fail(src, trigger, latest, startedAt, fmt.Errorf("cannot clone the branch %s: %w", state.ReferenceName, err))
	}
	commit = cmp.Or(commit, latest)

	folders, err := Scan(checkout)
	if err != nil {
		return s.fail(src, trigger, commit, startedAt, err)
	}

	candidates := Plan(&state, folders)
	var items []portainer.GitOpsRunItem
	if state.Commit != "" {
		for _, folder := range candidates {
			record := s.deployFolder(ctx, src, checkout, folder, commit, trigger)
			state.Deployments = setRecord(state.Deployments, record)
			items = append(items, runItem(record))
		}
	}

	if len(items) > 0 && s.Runs != nil {
		if err := s.Runs.Discovery(src, trigger, commit, startedAt, items, nil); err != nil {
			log.Warn().Err(err).Int("source_id", int(src.ID)).Msg("unable to record the discovery run")
		}
	}

	state.Commit = commit
	state.KnownPaths = folders
	state.CheckedAt = s.now().Unix()
	state.Error = ""

	return s.save(sourceID, state)
}

// Plan returns the folders of a check that discovery deploys, and marks the records of
// folders that are gone as orphaned. Folders known at the last check are not new. A folder
// whose stack was created is not deployed again, even when it comes back.
func Plan(state *portainer.GitOpsDiscovery, folders []string) []string {
	for i, record := range state.Deployments {
		if record.ReferenceName != state.ReferenceName {
			continue
		}

		present := slices.Contains(folders, record.Path)
		switch {
		case record.Status == portainer.GitOpsDiscoveryDeployed && !present:
			state.Deployments[i].Status = portainer.GitOpsDiscoveryOrphaned
		case record.Status == portainer.GitOpsDiscoveryOrphaned && present:
			state.Deployments[i].Status = portainer.GitOpsDiscoveryDeployed
		}
	}

	if state.Commit == "" {
		return nil
	}

	var candidates []string
	for _, folder := range folders {
		record, found := findRecord(state.Deployments, state.ReferenceName, folder)
		switch {
		case found && (record.Status == portainer.GitOpsDiscoveryDeployed || record.Status == portainer.GitOpsDiscoveryOrphaned):
			continue
		case found:
			// Failed and invalid folders are tried again on each new commit
			candidates = append(candidates, folder)
		case !slices.Contains(state.KnownPaths, folder):
			candidates = append(candidates, folder)
		}
	}

	return candidates
}

func (s *Service) deployFolder(ctx context.Context, src *portainer.Source, checkout, folder, commit string, trigger portainer.StackDeploymentTrigger) portainer.GitOpsDiscoveredDeployment {
	record := portainer.GitOpsDiscoveredDeployment{
		Path:          folder,
		ReferenceName: src.Discovery.ReferenceName,
		Commit:        commit,
		UpdatedAt:     s.now().Unix(),
	}

	invalid := func(err error) portainer.GitOpsDiscoveredDeployment {
		record.Status = portainer.GitOpsDiscoveryInvalid
		record.Error = redactPassword(err.Error(), src)

		return record
	}

	request, err := s.stackRequest(src, checkout, folder, trigger)
	if request != nil && request.Endpoint != nil {
		record.EnvironmentID = request.Endpoint.ID
	}
	if err != nil {
		return invalid(err)
	}

	stackID, err := s.creator.CreateDiscoveredStack(ctx, *request)
	record.StackID = stackID
	if err != nil {
		record.Status = portainer.GitOpsDiscoveryFailed
		record.Error = redactPassword(err.Error(), src)

		log.Warn().Err(err).Int("source_id", int(src.ID)).Str("folder", folder).Msg("discovery could not deploy a folder")

		return record
	}

	record.Status = portainer.GitOpsDiscoveryDeployed

	return record
}

func (s *Service) stackRequest(src *portainer.Source, checkout, folder string, trigger portainer.StackDeploymentTrigger) (*StackRequest, error) {
	config, found, err := stackutils.LoadPortainerStackConfig(filesystem.JoinPaths(checkout, filepath.FromSlash(folder)))
	if err != nil {
		return nil, err
	} else if !found {
		return nil, errors.New("the portainer.yml is gone")
	}

	target, err := targets.Resolve(src, config.Deploy.Environment)
	if err != nil {
		return nil, err
	} else if target == nil {
		return nil, errors.New("the portainer.yml names no deploy.environment and the source has no default target")
	}

	request := &StackRequest{
		SourceID:      src.ID,
		ReferenceName: src.Discovery.ReferenceName,
		Name:          StackName(folder),
		Trigger:       trigger,
	}

	request.Endpoint, err = s.dataStore.Endpoint().Endpoint(target.EnvironmentID)
	if dataservices.IsErrObjectNotFound(err) {
		return nil, fmt.Errorf("target %q names environment %d, which does not exist", target.Name, target.EnvironmentID)
	} else if err != nil {
		return nil, err
	}

	var files []string
	switch {
	case endpoints.IsKubernetesEndpoint(request.Endpoint):
		request.Workload = WorkloadKubernetes
		if files, err = manifestFiles(checkout, folder, config.Compose.Files); err != nil {
			return request, err
		}
		if request.Namespace, err = manifestNamespace(checkout, files); err != nil {
			return request, err
		}
	case endpoints.IsDockerEndpoint(request.Endpoint):
		request.Workload = WorkloadDocker
		if files, err = composeFiles(checkout, folder, config.Compose.Files); err != nil {
			return request, err
		}
	default:
		return request, fmt.Errorf("target %q is the environment %q, which runs neither Docker nor Kubernetes", target.Name, request.Endpoint.Name)
	}

	request.EntryPoint = files[0]
	request.AdditionalFiles = files[1:]

	return request, nil
}

var stackNameInvalid = regexp.MustCompile(`[^a-z0-9-]+`)

// StackName is the stack name of a folder: its path in lowercase, with every other character
// than a letter, digit or '-' replaced by '-'. It fits Compose projects and Kubernetes names.
func StackName(folder string) string {
	name := stackNameInvalid.ReplaceAllString(strings.ToLower(folder), "-")
	name = strings.Trim(name, "-")
	if len(name) > 63 {
		name = strings.Trim(name[len(name)-63:], "-")
	}

	return name
}

func findRecord(records []portainer.GitOpsDiscoveredDeployment, referenceName, folder string) (portainer.GitOpsDiscoveredDeployment, bool) {
	for _, record := range records {
		if record.ReferenceName == referenceName && record.Path == folder {
			return record, true
		}
	}

	return portainer.GitOpsDiscoveredDeployment{}, false
}

// setRecord replaces the record of the same branch and folder, or adds it, keeping at most
// MaxDeployments records
func setRecord(records []portainer.GitOpsDiscoveredDeployment, record portainer.GitOpsDiscoveredDeployment) []portainer.GitOpsDiscoveredDeployment {
	records = slices.DeleteFunc(records, func(other portainer.GitOpsDiscoveredDeployment) bool {
		return other.ReferenceName == record.ReferenceName && other.Path == record.Path
	})
	records = append(records, record)

	if len(records) > MaxDeployments {
		records = records[len(records)-MaxDeployments:]
	}

	return records
}

func credentials(src *portainer.Source) (string, string) {
	if src.Git.Authentication == nil {
		return "", ""
	}

	return src.Git.Authentication.Username, src.Git.Authentication.Password
}

// save stores the result of a check, unless discovery was turned off or moved to another
// branch meanwhile: the settings of the source decide, not the check that started before
func (s *Service) save(sourceID portainer.SourceID, state portainer.GitOpsDiscovery) error {
	admin := source.InsecureNewAdminContext()

	return s.dataStore.UpdateTx(func(tx dataservices.DataStoreTx) error {
		stored, err := tx.Source().Read(admin, sourceID)
		if tx.IsErrObjectNotFound(err) {
			return nil
		} else if err != nil {
			return err
		}

		if !Enabled(stored) || stored.Discovery.ReferenceName != state.ReferenceName {
			// The deployments happened: keep their records
			if stored.Discovery != nil {
				stored.Discovery.Deployments = state.Deployments

				return tx.Source().Update(admin, sourceID, stored)
			}

			return nil
		}

		state.Enabled = stored.Discovery.Enabled
		state.WebhookID = stored.Discovery.WebhookID
		stored.Discovery = &state

		return tx.Source().Update(admin, sourceID, stored)
	})
}

// fail stores why a check could not inspect the repository. It records a run when the reason
// changed, so a branch that keeps failing on each poll gives one job, not one per poll.
func (s *Service) fail(src *portainer.Source, trigger portainer.StackDeploymentTrigger, commit string, startedAt time.Time, checkErr error) error {
	message := redactPassword(checkErr.Error(), src)
	if s.Runs != nil && message != src.Discovery.Error {
		if err := s.Runs.Discovery(src, trigger, commit, startedAt, nil, errors.New(message)); err != nil {
			log.Warn().Err(err).Int("source_id", int(src.ID)).Msg("unable to record the discovery run")
		}
	}

	return s.saveError(src, src.Discovery.ReferenceName, checkErr)
}

// runItem is the run item of a folder outcome; a created stack's item takes the outcome of
// its deployment when the run is read
func runItem(record portainer.GitOpsDiscoveredDeployment) portainer.GitOpsRunItem {
	item := portainer.GitOpsRunItem{
		Path:          record.Path,
		EnvironmentID: record.EnvironmentID,
		StackID:       record.StackID,
		Error:         record.Error,
	}

	switch record.Status {
	case portainer.GitOpsDiscoveryDeployed:
		item.Status = portainer.GitOpsRunItemPending
	case portainer.GitOpsDiscoveryInvalid:
		item.Status = portainer.GitOpsRunItemInvalid
	default:
		item.Status = portainer.GitOpsRunItemFailed
	}

	return item
}

func (s *Service) saveError(src *portainer.Source, referenceName string, checkErr error) error {
	admin := source.InsecureNewAdminContext()

	if err := s.dataStore.UpdateTx(func(tx dataservices.DataStoreTx) error {
		stored, err := tx.Source().Read(admin, src.ID)
		if err != nil {
			return err
		}

		if !Enabled(stored) || stored.Discovery.ReferenceName != referenceName {
			return nil
		}

		stored.Discovery.Error = redactPassword(checkErr.Error(), src)
		stored.Discovery.CheckedAt = s.now().Unix()

		return tx.Source().Update(admin, src.ID, stored)
	}); err != nil {
		return errors.Join(checkErr, err)
	}

	return checkErr
}

// redactPassword removes the password of the source from an error message
func redactPassword(message string, src *portainer.Source) string {
	if _, password := credentials(src); password != "" {
		message = strings.ReplaceAll(message, password, "********")
	}

	return message
}
