package cli

import (
	"context"
	"fmt"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/restmapper"
)

const (
	// restMapperTTL is how long the cluster's discovered API resources are reused.
	restMapperTTL = time.Minute
	// restMapperRetryInterval is the minimum time between discoveries triggered by an unknown kind
	// or by a failed discovery.
	restMapperRetryInterval = 10 * time.Second
	// discoveryTimeout bounds a single discovery of the cluster's API resources.
	discoveryTimeout = 10 * time.Second
)

// restMapperCache holds the REST mapper last discovered from the cluster. Its zero value is ready
// to use.
type restMapperCache struct {
	mu           sync.Mutex
	mapper       meta.RESTMapper
	discoveredAt time.Time
	attemptedAt  time.Time
	err          error

	now     func() time.Time
	timeout time.Duration
}

// RESTMapping returns gk's REST mapping on the cluster, as its API discovery reports it, so it also
// knows the scope of custom resources. Discovery is reused for restMapperTTL and rerun early, at
// most once per restMapperRetryInterval, when gk is unknown so newly installed custom resources are
// found. A failed discovery is an error, never a stale answer.
func (kcl *KubeClient) RESTMapping(gk schema.GroupKind, versions ...string) (*meta.RESTMapping, error) {
	return kcl.restMapper.restMapping(kcl.cli.Discovery(), gk, versions...)
}

func (c *restMapperCache) restMapping(client discovery.DiscoveryInterface, gk schema.GroupKind, versions ...string) (*meta.RESTMapping, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := time.Now()
	if c.now != nil {
		now = c.now()
	}

	if c.mapper == nil || c.err != nil || now.Sub(c.discoveredAt) >= restMapperTTL {
		if c.err != nil && now.Sub(c.attemptedAt) < restMapperRetryInterval {
			return nil, c.err
		}

		if err := c.discover(client, now); err != nil {
			return nil, err
		}
	}

	mapping, err := c.mapper.RESTMapping(gk, versions...)
	if !meta.IsNoMatchError(err) || now.Sub(c.attemptedAt) < restMapperRetryInterval {
		return mapping, err
	}

	if err := c.discover(client, now); err != nil {
		return nil, err
	}

	return c.mapper.RESTMapping(gk, versions...)
}

func (c *restMapperCache) discover(client discovery.DiscoveryInterface, now time.Time) error {
	timeout := discoveryTimeout
	if c.timeout > 0 {
		timeout = c.timeout
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	c.attemptedAt = now

	groupResources, err := restmapper.GetAPIGroupResourcesWithContext(ctx, discovery.ToDiscoveryInterfaceWithContext(client))
	if err != nil {
		c.err = fmt.Errorf("unable to discover the cluster's API resources: %w", err)
		return c.err
	}

	c.mapper, c.discoveredAt, c.err = restmapper.NewDiscoveryRESTMapper(groupResources), now, nil

	return nil
}
