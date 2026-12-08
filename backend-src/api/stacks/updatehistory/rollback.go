package updatehistory

import (
	"slices"
	"strings"

	portainer "github.com/portainer/portainer/api"

	"github.com/opencontainers/go-digest"
	"go.podman.io/image/v5/docker/reference"
)

// RollbackTarget is one service a rollback moves back to the digest it ran
// before its last recorded update.
type RollbackTarget struct {
	// Service is the service name in the stack files, which pins are keyed by
	Service string `json:"service" example:"web"`
	// Workload is the service name in the update history: Swarm prefixes it with the stack name
	Workload    string `json:"workload" example:"web"`
	WorkloadKey string `json:"workloadKey" example:"1/demo/web"`
	// Image is the reference the service returns to, without digest
	Image string `json:"image" example:"nginx:1.27"`
	// FromDigest is the digest the service runs now
	FromDigest string `json:"fromDigest" example:"sha256:9a1b..."`
	// ToDigest is the digest the service ran before its last update
	ToDigest string `json:"toDigest" example:"sha256:4f2c..."`
	// PinnedImage is the reference the service is pinned to
	PinnedImage string `json:"pinnedImage" example:"nginx:1.27@sha256:4f2c..."`
}

// RollbackRefusal tells why a service cannot be rolled back.
type RollbackRefusal struct {
	Workload string `json:"workload" example:"web"`
	Reason   string `json:"reason" example:"No previous digest is recorded for this service"`
}

// Refusal reasons.
const (
	ReasonUnknownService   = "The stack has no such service"
	ReasonAmbiguousService = "The name matches two services; use the service name of the stack file"
	ReasonNoPrevious       = "No previous digest is recorded for this service"
	ReasonSamePrevious     = "The previous digest is the one the service runs now"
	ReasonRunningUnknown   = "The digest the service runs could not be read"
	ReasonReplacing        = "Swarm is still replacing the service's tasks"
	ReasonMismatch         = "The service no longer runs the digest its last update deployed"
	ReasonAlreadyRolled    = "The service already runs the digest a rollback restored"
	ReasonNoImage          = "The image the service runs could not be read"
	ReasonInvalidDigest    = "The recorded previous digest is not valid"
	ReasonNothingToReturn  = "No service has a previous digest to return to"
	ReasonImageChanged     = "The service's image repository changed since its last update and the image it ran before is not recorded"
)

// ServiceName returns the name a stack file gives a workload: Swarm service
// names carry the stack name as prefix.
func ServiceName(stack *portainer.Stack, workload string) string {
	if stack.Type == portainer.DockerSwarmStack {
		return strings.TrimPrefix(workload, stack.Name+"_")
	}

	return workload
}

// PlanRollback picks the digest each service returns to: the previous digest of
// its newest successful or failed update, when the service still runs the digest
// that update deployed. entries are the stack's history, newest first; current
// is what the services run now. services names the services to roll back, by
// stack file or history name; without names it takes every service that has a
// previous digest and skips the others. Any refusal refuses the whole rollback.
func PlanRollback(stack *portainer.Stack, entries []portainer.ImageUpdateHistoryEntry, current []Workload, services []string) ([]RollbackTarget, []RollbackRefusal) {
	selectAll := len(services) == 0

	byService := map[string]Workload{}
	byFullName := map[string]Workload{}
	for _, w := range current {
		byService[ServiceName(stack, w.Name)] = w
		byFullName[w.Name] = w
	}

	var selected []Workload
	var refusals []RollbackRefusal
	if selectAll {
		selected = current
	} else {
		seen := map[string]bool{}
		for _, name := range services {
			// Stack file names first; Swarm service names only when they name no other service
			w, isService := byService[name]
			full, isFullName := byFullName[name]
			switch {
			case isService && isFullName && full.Key != w.Key:
				refusals = append(refusals, RollbackRefusal{Workload: name, Reason: ReasonAmbiguousService})
				continue
			case !isService && isFullName:
				w = full
			case !isService:
				refusals = append(refusals, RollbackRefusal{Workload: name, Reason: ReasonUnknownService})
				continue
			}
			if !seen[w.Key] {
				seen[w.Key] = true
				selected = append(selected, w)
			}
		}
	}

	var targets []RollbackTarget
	for _, w := range selected {
		target, reason := planService(stack, entries, w)
		switch {
		case reason == "":
			targets = append(targets, target)
		case selectAll && (reason == ReasonNoPrevious || reason == ReasonAlreadyRolled):
			// Nothing to return to for this service
		default:
			refusals = append(refusals, RollbackRefusal{Workload: w.Name, Reason: reason})
		}
	}

	if len(refusals) == 0 && len(targets) == 0 {
		refusals = append(refusals, RollbackRefusal{Reason: ReasonNothingToReturn})
	}

	if len(refusals) > 0 {
		return nil, refusals
	}

	return targets, nil
}

// planService returns the rollback target of one service, or why it has none.
func planService(stack *portainer.Stack, entries []portainer.ImageUpdateHistoryEntry, w Workload) (RollbackTarget, string) {
	var last, lastRollback *portainer.ImageUpdateHistoryEntry
	for i := range entries {
		entry := &entries[i]
		if entry.WorkloadKey != w.Key || entry.EnvironmentID != stack.EndpointID {
			continue
		}

		if entry.Trigger == portainer.ImageUpdateTriggerRollback {
			if lastRollback == nil && entry.DeployedDigest != "" {
				lastRollback = entry
			}
			continue
		}

		completed := (entry.Outcome == portainer.ImageUpdateOutcomeSuccess || entry.Outcome == portainer.ImageUpdateOutcomeFailed) && entry.DeployedDigest != ""
		// An update whose result is unknown, e.g. Swarm was still replacing
		// tasks: the digest it left running is unknown, the one before is not
		undetermined := entry.Outcome == portainer.ImageUpdateOutcomeUnknown && entry.PreviousDigest != ""
		if !completed && !undetermined {
			continue
		}

		// Repulls that left the digest as it was are no update to return from
		if entry.PreviousDigest == entry.DeployedDigest {
			continue
		}

		last = entry
		break
	}

	pin, isPinned := stack.ImagePins[ServiceName(stack, w.Name)]

	switch {
	case !w.Converged:
		return RollbackTarget{}, ReasonReplacing
	case w.Digest == "":
		return RollbackTarget{}, ReasonRunningUnknown
	case isPinned && pin.Digest == w.Digest:
		return RollbackTarget{}, ReasonAlreadyRolled
	case last == nil:
		return RollbackTarget{}, ReasonNoPrevious
	case last.DeployedDigest != "" && last.DeployedDigest != w.Digest:
		if lastRollback != nil && lastRollback.DeployedDigest == w.Digest {
			return RollbackTarget{}, ReasonAlreadyRolled
		}

		return RollbackTarget{}, ReasonMismatch
	case last.PreviousDigest == "":
		return RollbackTarget{}, ReasonNoPrevious
	case last.PreviousDigest == w.Digest:
		return RollbackTarget{}, ReasonSamePrevious
	}

	image := last.PreviousImage
	if image == "" {
		// Recorded before previous images were kept: the running image only
		// tells the repository when the update did not change it
		if !sameRepository(last.Image, w.Image) {
			return RollbackTarget{}, ReasonImageChanged
		}
		image = w.Image
	}

	pinned, reason := pinnedReference(image, last.PreviousDigest)
	if reason != "" {
		return RollbackTarget{}, reason
	}

	return RollbackTarget{
		Service:     ServiceName(stack, w.Name),
		Workload:    w.Name,
		WorkloadKey: w.Key,
		Image:       DisplayReference(image),
		FromDigest:  w.Digest,
		ToDigest:    last.PreviousDigest,
		PinnedImage: pinned,
	}, ""
}

// sameRepository tells whether two references name the same repository.
func sameRepository(a, b string) bool {
	namedA, errA := reference.ParseNormalizedNamed(a)
	namedB, errB := reference.ParseNormalizedNamed(b)

	return errA == nil && errB == nil && namedA.Name() == namedB.Name()
}

// pinnedReference returns the image reference with the digest, e.g. nginx:1.27@sha256:...
func pinnedReference(image, previous string) (string, string) {
	if image == "" {
		return "", ReasonNoImage
	}

	d, err := digest.Parse(previous)
	if err != nil {
		return "", ReasonInvalidDigest
	}

	// The reference keeps its tag for readability; a digest it may carry is dropped
	named, err := reference.ParseNormalizedNamed(DisplayReference(image))
	if err != nil {
		return "", ReasonNoImage
	}

	pinned, err := reference.WithDigest(named, d)
	if err != nil {
		return "", ReasonInvalidDigest
	}

	return reference.FamiliarString(pinned), ""
}

// RefusedServices lists the refused services for messages.
func RefusedServices(refusals []RollbackRefusal) string {
	parts := make([]string, 0, len(refusals))
	for _, refusal := range refusals {
		if refusal.Workload == "" {
			parts = append(parts, refusal.Reason)
			continue
		}
		parts = append(parts, refusal.Workload+": "+refusal.Reason)
	}
	slices.Sort(parts)

	return strings.Join(parts, "; ")
}
