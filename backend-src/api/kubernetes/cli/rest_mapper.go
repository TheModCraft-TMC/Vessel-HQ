package cli

import (
	"fmt"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/client-go/restmapper"
)

// RESTMapper returns a REST mapper built from the cluster's API discovery, the way deployments
// resolve resource scope, so it also knows the scope of custom resources.
func (kcl *KubeClient) RESTMapper() (meta.RESTMapper, error) {
	groupResources, err := restmapper.GetAPIGroupResources(kcl.cli.Discovery())
	if err != nil {
		return nil, fmt.Errorf("unable to discover the cluster's API resources: %w", err)
	}

	return restmapper.NewDiscoveryRESTMapper(groupResources), nil
}
