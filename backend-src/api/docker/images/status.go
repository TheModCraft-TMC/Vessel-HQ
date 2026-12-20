package images

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/moby/moby/client"

	"github.com/moby/moby/api/types/container"
	portainer "github.com/portainer/portainer/api"
	consts "github.com/portainer/portainer/api/docker/consts"

	"github.com/opencontainers/go-digest"
	"github.com/patrickmn/go-cache"
	"github.com/pkg/errors"
	"github.com/rs/zerolog/log"
	"golang.org/x/sync/errgroup"
)

// Status constants
const (
	Processing = Status("processing")
	Outdated   = Status("outdated")
	Updated    = Status("updated")
	Skipped    = Status("skipped")
	Preparing  = Status("preparing")
	Error      = Status("error")
)

const (
	errorStatusCacheTTL       = 5 * time.Minute
	maxConcurrentStatusChecks = 8
)

var (
	statusCache       = cache.New(24*time.Hour, 24*time.Hour)
	remoteDigestCache = cache.New(5*time.Second, 5*time.Second)
	swarmID2NameCache = cache.New(5*time.Second, 5*time.Second)
)

// Status holds Docker image  analysis
type Status string

// ImageCheck is the result of comparing a workload's running image with its registry.
type ImageCheck struct {
	Status Status
	// LocalDigest is the digest of the running image in the repository it was
	// deployed from, when known.
	LocalDigest digest.Digest
	// RemoteDigest is the newest digest the registry reports for the image
	// reference, when known.
	RemoteDigest digest.Digest
}

func (c *DigestClient) ContainersImageStatus(ctx context.Context, containers []container.Summary, endpoint *portainer.Endpoint) Status {
	return c.ContainersImageCheck(ctx, containers, endpoint).Status
}

// ContainersImageCheck checks the containers of one workload. Digests are only
// reported when every checked container agrees on them.
func (c *DigestClient) ContainersImageCheck(ctx context.Context, containers []container.Summary, endpoint *portainer.Endpoint) ImageCheck {
	cli, err := c.clientFactory.CreateClientWithContext(ctx, endpoint, "", nil)
	if err != nil {
		log.Error().Err(err).Msg("cannot create docker client")

		return ImageCheck{Status: Error}
	}

	checks := make([]ImageCheck, len(containers))

	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(maxConcurrentStatusChecks)

	containerCheck := func(ct container.Summary) ImageCheck {
		var nodeName string
		if swarmNodeId := ct.Labels[consts.SwarmNodeIDLabel]; swarmNodeId != "" {
			if swarmNodeName, ok := swarmID2NameCache.Get(swarmNodeId); ok {
				nodeName, _ = swarmNodeName.(string)
			} else {
				nodeResult, err := cli.NodeInspect(ctx, swarmNodeId, client.NodeInspectOptions{})
				node := nodeResult.Node
				if err != nil {
					return ImageCheck{Status: Error}
				}

				nodeName = node.Description.Hostname
				swarmID2NameCache.Set(swarmNodeId, nodeName, 0)
			}
		}

		check, err := c.ContainerImageCheck(ctx, ct.ID, endpoint, nodeName)
		if err != nil {
			log.Warn().Str("containerId", ct.ID).Err(err).Msg("error when fetching image status for container")
			return ImageCheck{Status: Error}
		}

		return check
	}

	for i, ct := range containers {
		g.Go(func() error {
			checks[i] = containerCheck(ct)
			return nil
		})
	}

	_ = g.Wait()

	return AggregateImageCheck(checks)
}

// AggregateImageCheck combines the checks of one workload's containers.
func AggregateImageCheck(checks []ImageCheck) ImageCheck {
	statuses := make([]Status, len(checks))
	locals := make([]digest.Digest, len(checks))
	remotes := make([]digest.Digest, len(checks))
	for i, check := range checks {
		statuses[i] = check.Status
		locals[i] = check.LocalDigest
		remotes[i] = check.RemoteDigest
	}

	return ImageCheck{
		Status:       AggregateImageStatus(statuses),
		LocalDigest:  uniformDigest(locals),
		RemoteDigest: uniformDigest(remotes),
	}
}

// uniformDigest returns the digest shared by all values, or "" when any is unknown or they differ.
func uniformDigest(values []digest.Digest) digest.Digest {
	if len(values) == 0 {
		return ""
	}

	for _, value := range values {
		if value == "" || value != values[0] {
			return ""
		}
	}

	return values[0]
}

func AggregateImageStatus(statuses []Status) Status {
	if allMatch(statuses, Skipped) {
		return Skipped
	}

	if allMatch(statuses, Preparing) {
		return Preparing
	}

	if slices.Contains(statuses, Outdated) {
		return Outdated
	} else if slices.Contains(statuses, Processing) {
		return Processing
	} else if slices.Contains(statuses, Error) {
		return Error
	}

	return Updated
}

func (c *DigestClient) ContainerImageStatus(ctx context.Context, containerID string, endpoint *portainer.Endpoint, nodeName string) (Status, error) {
	check, err := c.ContainerImageCheck(ctx, containerID, endpoint, nodeName)

	return check.Status, err
}

// ContainerImageCheck compares a container's running image with its registry and
// reports the running and newest registry digests where known.
func (c *DigestClient) ContainerImageCheck(ctx context.Context, containerID string, endpoint *portainer.Endpoint, nodeName string) (ImageCheck, error) {
	cli, err := c.clientFactory.CreateClientWithContext(ctx, endpoint, nodeName, nil)
	if err != nil {
		log.Warn().Err(err).Str("swarmNodeId", nodeName).Msg("Cannot create new docker client.")
		return ImageCheck{Status: Error}, err
	}

	containerResult, err := cli.ContainerInspect(ctx, containerID, client.ContainerInspectOptions{})
	container := containerResult.Container
	if err != nil {
		log.Warn().Err(err).Str("containerID", containerID).Msg("Inspect container error.")
		return ImageCheck{Status: Skipped}, nil
	}

	var imageID string
	if strings.Contains(container.Image, "sha256") {
		imageID = container.Image[strings.Index(container.Image, "sha256"):]
	}

	if imageID == "" {
		return ImageCheck{Status: Skipped}, nil
	}

	digs := make([]digest.Digest, 0)
	images := make([]*Image, 0)
	i, err := ParseImage(ParseImageOptions{Name: container.Config.Image})
	configured := err == nil
	if configured {
		images = append(images, &i)
	}

	imageInspectResult, err := cli.ImageInspect(ctx, imageID)
	imageInspect := imageInspectResult.InspectResponse
	if err != nil {
		log.Debug().Str("imageID", imageID).Msg("inspect failed")
		return ImageCheck{Status: Error}, err
	}

	if len(imageInspect.RepoDigests) > 0 {
		digs = append(digs, ParseRepoDigests(imageInspect.RepoDigests)...)
	}

	if len(imageInspect.RepoTags) > 0 {
		images = append(images, ParseRepoTags(imageInspect.RepoTags)...)
	}

	localDigest := LocalRepoDigest(imageInspect.RepoDigests, container.Config.Image)

	s, remoteDigest, err := c.checkStatus(ctx, images, digs)
	if !configured {
		// The newest digest is only reported for the reference the container was created from
		remoteDigest = ""
	}
	if err != nil {
		log.Debug().Str("image", container.Image).Err(err).Msg("fetching a certain image status")
		return ImageCheck{Status: Error, LocalDigest: localDigest}, err
	}

	statusCache.Set(imageID, s, 0)

	return ImageCheck{Status: s, LocalDigest: localDigest, RemoteDigest: remoteDigest}, nil
}

func (c *DigestClient) ServiceImageStatus(ctx context.Context, serviceID string, endpoint *portainer.Endpoint) (Status, error) {
	check, err := c.ServiceImageCheck(ctx, serviceID, endpoint)

	return check.Status, err
}

// ServiceImageCheck checks the running tasks of a Swarm service. Digests are only
// reported when every running task agrees on them.
func (c *DigestClient) ServiceImageCheck(ctx context.Context, serviceID string, endpoint *portainer.Endpoint) (ImageCheck, error) {
	cli, err := c.clientFactory.CreateClientWithContext(ctx, endpoint, "", nil)
	if err != nil {
		return ImageCheck{Status: Error}, err
	}

	containersResult, err := cli.ContainerList(ctx, client.ContainerListOptions{
		All:     true,
		Filters: make(client.Filters).Add("label", consts.SwarmServiceIDLabel+"="+serviceID),
	})
	containers := containersResult.Items
	if err != nil {
		log.Warn().Err(err).Str("serviceID", serviceID).Msg("cannot list container for the service")
		return ImageCheck{Status: Error}, err
	}

	nonExistedOrStoppedContainers := make([]container.Summary, 0)
	for _, container := range containers {
		if container.State == "exited" || container.State == "stopped" {
			continue
		}

		// When there is a container with the state "Created" under the service, it
		// indicates that the Docker Swarm is replacing the existing task with
		// a new task. At the moment, the state of the new task is "Created", and
		// the state of the old task is "Running".
		// Until the new task runs up, the image status should be set "Preparing"
		if container.State == "created" {
			return ImageCheck{Status: Preparing}, nil
		}
		nonExistedOrStoppedContainers = append(nonExistedOrStoppedContainers, container)
	}

	if len(nonExistedOrStoppedContainers) == 0 {
		return ImageCheck{Status: Preparing}, nil
	}

	return c.ContainersImageCheck(ctx, nonExistedOrStoppedContainers, endpoint), nil
}

// checkStatus compares the local digests with the registry. It also returns the
// registry digest of the first image that has one: the configured reference.
func (c *DigestClient) checkStatus(ctx context.Context, images []*Image, digests []digest.Digest) (Status, digest.Digest, error) {
	if digests == nil {
		digests = make([]digest.Digest, 0)
	}

	for _, img := range images {
		if img.Digest != "" && !slices.Contains(digests, img.Digest) {
			log.Info().Str("localDigest", img.Domain).Msg("incoming local digest is not nil")
			digests = append([]digest.Digest{img.Digest}, digests...)
		}
	}

	if len(digests) == 0 {
		return Skipped, "", nil
	}

	var newest digest.Digest

	for _, img := range images {
		var remoteDigest digest.Digest
		var err error
		if rd, ok := remoteDigestCache.Get(img.FullName()); ok {
			remoteDigest, _ = rd.(digest.Digest)
		}
		if remoteDigest == "" {
			if err := PaceRegistry(ctx, img.Domain); err != nil {
				return Error, newest, err
			}
			remoteDigest, err = c.RemoteDigest(ctx, *img)
			if err != nil {
				log.Error().Str("image", img.String()).Msg("error when fetch remote digest for image")
				return Error, newest, err
			}
		}
		remoteDigestCache.Set(img.FullName(), remoteDigest, 0)
		if newest == "" {
			newest = remoteDigest
		}

		log.Debug().Str("image", img.FullName()).
			Stringer("remote_digest", remoteDigest).
			Int("local_digest_size", len(digests)).
			Msg("Digests")

		// final locals vs remote one
		for _, dig := range digests {
			log.Debug().Str("image", img.FullName()).
				Stringer("remote_digest", remoteDigest).
				Stringer("local_digest", dig).
				Msg("Comparing")

			if dig == remoteDigest {
				log.Debug().Str("image", img.FullName()).
					Stringer("remote_digest", remoteDigest).
					Stringer("local_digest", dig).
					Msg("Found a match")
				return Updated, newest, nil
			}
		}
	}

	return Outdated, newest, nil
}

func CachedResourceImageStatus(resourceID string) (Status, error) {
	if s, ok := statusCache.Get(resourceID); ok {
		return s.(Status), nil
	}

	return "", errors.Errorf("no image found in cache: %s", resourceID)
}

func CacheResourceImageStatus(resourceID string, status Status) {
	statusCache.Set(resourceID, status, 0)
}

func CacheErrorImageStatus(resourceID string) {
	statusCache.Set(resourceID, Error, errorStatusCacheTTL)
}

func CachedImageDigest(resourceID string) (Status, error) {
	if s, ok := statusCache.Get(resourceID); ok {
		return s.(Status), nil
	}

	return "", errors.Errorf("no image found in cache: %s", resourceID)
}

func EvictImageStatus(resourceID string) {
	statusCache.Delete(resourceID)
}

func allMatch(statuses []Status, status Status) bool {
	if len(statuses) == 0 {
		return false
	}

	for _, s := range statuses {
		if s != status {
			return false
		}
	}

	return true
}
