package cli

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	kfake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"
)

var (
	configMapKind = schema.GroupKind{Kind: "ConfigMap"}
	widgetKind    = schema.GroupKind{Group: "example.com", Kind: "Widget"}
)

// newDiscoveryTestClient returns a KubeClient on a fake cluster serving ConfigMaps, a clock the
// test controls, and the number of discoveries run so far.
func newDiscoveryTestClient() (*KubeClient, *kfake.Clientset, *time.Time, func() int) {
	clientset := kfake.NewSimpleClientset()
	clientset.Resources = []*metav1.APIResourceList{{
		GroupVersion: "v1",
		APIResources: []metav1.APIResource{{Name: "configmaps", Kind: "ConfigMap", Namespaced: true}},
	}}

	now := time.Unix(0, 0)
	kcl := NewTestKubeClient(clientset)
	kcl.restMapper.now = func() time.Time { return now }

	discoveries := func() int {
		count := 0
		for _, action := range clientset.Actions() {
			if action.GetVerb() == "get" && action.GetResource().Resource == "group" {
				count++
			}
		}

		return count
	}

	return kcl, clientset, &now, discoveries
}

func TestRESTMapping_ReusesDiscoveryUntilTTL(t *testing.T) {
	t.Parallel()

	kcl, _, now, discoveries := newDiscoveryTestClient()

	mapping, err := kcl.RESTMapping(configMapKind, "v1")
	require.NoError(t, err)
	require.Equal(t, meta.RESTScopeNameNamespace, mapping.Scope.Name())

	*now = now.Add(restMapperTTL - time.Second)
	_, err = kcl.RESTMapping(configMapKind, "v1")
	require.NoError(t, err)
	require.Equal(t, 1, discoveries())

	*now = now.Add(time.Second)
	_, err = kcl.RESTMapping(configMapKind, "v1")
	require.NoError(t, err)
	require.Equal(t, 2, discoveries())
}

func TestRESTMapping_UnknownKindRediscoversAtMostOncePerInterval(t *testing.T) {
	t.Parallel()

	kcl, clientset, now, discoveries := newDiscoveryTestClient()

	_, err := kcl.RESTMapping(configMapKind, "v1")
	require.NoError(t, err)

	clientset.Resources = append(clientset.Resources, &metav1.APIResourceList{
		GroupVersion: "example.com/v1",
		APIResources: []metav1.APIResource{{Name: "widgets", Kind: "Widget"}},
	})

	*now = now.Add(time.Second)
	_, err = kcl.RESTMapping(widgetKind, "v1")
	require.True(t, meta.IsNoMatchError(err), err)
	require.Equal(t, 1, discoveries())

	*now = now.Add(restMapperRetryInterval)
	mapping, err := kcl.RESTMapping(widgetKind, "v1")
	require.NoError(t, err)
	require.Equal(t, meta.RESTScopeNameRoot, mapping.Scope.Name())
	require.Equal(t, 2, discoveries())

	_, err = kcl.RESTMapping(schema.GroupKind{Group: "example.com", Kind: "Gadget"}, "v1")
	require.True(t, meta.IsNoMatchError(err), err)
	require.Equal(t, 2, discoveries())
}

func TestRESTMapping_FailedDiscoveryFailsClosedAndBacksOff(t *testing.T) {
	t.Parallel()

	kcl, clientset, now, discoveries := newDiscoveryTestClient()

	_, err := kcl.RESTMapping(configMapKind, "v1")
	require.NoError(t, err)

	failing := true
	clientset.PrependReactor("get", "group", func(k8stesting.Action) (bool, runtime.Object, error) {
		if failing {
			return true, nil, errors.New("cluster unreachable")
		}

		return false, nil, nil
	})

	*now = now.Add(restMapperTTL)
	_, err = kcl.RESTMapping(configMapKind, "v1")
	require.ErrorContains(t, err, "cluster unreachable")
	require.Equal(t, 2, discoveries())

	failing = false

	*now = now.Add(time.Second)
	_, err = kcl.RESTMapping(configMapKind, "v1")
	require.ErrorContains(t, err, "cluster unreachable")
	require.Equal(t, 2, discoveries())

	*now = now.Add(restMapperRetryInterval)
	_, err = kcl.RESTMapping(configMapKind, "v1")
	require.NoError(t, err)
	require.Equal(t, 3, discoveries())
}

func TestRESTMapping_DiscoveryTimesOut(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })

	clientset, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	require.NoError(t, err)

	kcl := NewTestKubeClient(clientset)
	kcl.restMapper.timeout = 100 * time.Millisecond

	start := time.Now()
	_, err = kcl.RESTMapping(configMapKind, "v1")
	require.Error(t, err)
	require.Less(t, time.Since(start), 5*time.Second)
}
