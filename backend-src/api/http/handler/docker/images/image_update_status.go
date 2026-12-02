package images

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/image"
	"github.com/moby/moby/client"
	"github.com/opencontainers/go-digest"

	"github.com/portainer/portainer/api/docker/images"
	"github.com/portainer/portainer/api/http/handler/docker/utils"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
	"github.com/portainer/portainer/pkg/libhttp/response"
	"go.podman.io/image/v5/docker/reference"
)

type ImageUpdateStatusResponse struct {
	Status images.Status `json:"status"`
}

// @id dockerImageUpdateStatus
// @summary Check an installed image tag for updates
// @description **Access policy**: administrator with access to the Docker environment
// @tags docker
// @security jwt
// @param environmentId path int true "Environment identifier"
// @param imageId query string true "Installed image identifier"
// @param tag query string true "Repository tag currently attached to the image"
// @param X-PortainerAgent-Target header string false "Agent node hosting the image"
// @produce json
// @success 200 {object} ImageUpdateStatusResponse
// @failure 400 "Bad request"
// @failure 403 "Forbidden"
// @failure 404 "Image or tag not found"
// @failure 500 "Internal server error"
// @router /docker/{environmentId}/images/status [get]
func (handler *Handler) imageUpdateStatus(w http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	imageID, tag := r.URL.Query().Get("imageId"), r.URL.Query().Get("tag")
	if _, err := digest.Parse(imageID); err != nil || tag == "" || len(tag) > 512 {
		return httperror.BadRequest("An image ID and repository tag are required", nil)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	cli, httpErr := utils.GetClient(r.WithContext(ctx), handler.dockerClientFactory)
	if httpErr != nil {
		return httpErr
	}
	defer cli.Close()
	result, err := cli.ImageInspect(ctx, imageID)
	if errdefs.IsNotFound(err) {
		return httperror.NotFound("Image not found", nil)
	}
	if err != nil {
		return httperror.InternalServerError("Unable to inspect image", err)
	}
	if !slices.Contains(result.RepoTags, tag) {
		return httperror.NotFound("Repository tag is no longer attached to this image", nil)
	}

	status := images.Skipped
	if ref, digests := repositoryDigests(result.InspectResponse, tag); len(digests) > 0 {
		auth, err := handler.registryAuth(reference.Domain(ref))
		if err != nil {
			status = images.Error
		} else {
			remote, err := cli.DistributionInspect(ctx, ref.String(), client.DistributionInspectOptions{EncodedRegistryAuth: auth})
			switch {
			case err != nil || remote.Descriptor.Digest.Validate() != nil:
				status = images.Error
			case slices.Contains(digests, remote.Descriptor.Digest):
				status = images.Updated
			default:
				status = images.Outdated
			}
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	return response.JSON(w, ImageUpdateStatusResponse{Status: status})
}

// Resolve only credentials configured for the exact registry host passed to the Docker daemon.
func (handler *Handler) registryAuth(host string) (string, error) {
	registries, err := handler.store.Registry().ReadAll()
	if err != nil {
		return "", err
	}
	for _, registry := range registries {
		if !registry.Authentication {
			continue
		}
		address := registry.URL
		if !strings.Contains(address, "://") {
			address = "https://" + address
		}
		parsed, err := url.Parse(address)
		if err == nil && strings.EqualFold(parsed.Host, host) {
			return images.NewRegistryClient(handler.store).EncodedCertainRegistryAuth(&registry)
		}
	}
	return "", nil
}

func repositoryDigests(installed image.InspectResponse, tag string) (reference.Named, []digest.Digest) {
	ref, err := reference.ParseNormalizedNamed(tag)
	if err != nil {
		return nil, nil
	}
	if _, ok := ref.(reference.NamedTagged); !ok {
		return nil, nil
	}
	if _, ok := ref.(reference.Digested); ok {
		return nil, nil
	}
	var digests []digest.Digest
	for _, raw := range installed.RepoDigests {
		local, err := reference.ParseNormalizedNamed(raw)
		if err == nil && local.Name() == ref.Name() {
			if canonical, ok := local.(reference.Canonical); ok {
				digests = append(digests, canonical.Digest())
			}
		}
	}
	return ref, digests
}
