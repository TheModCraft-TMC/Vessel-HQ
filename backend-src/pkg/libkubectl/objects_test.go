package libkubectl

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// testRESTMapper maps ConfigMaps as namespaced and ClusterRoles and the example.com Widget custom
// resource as cluster-scoped.
func testRESTMapper() meta.RESTMapper {
	mapper := meta.NewDefaultRESTMapper(nil)
	mapper.Add(schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"}, meta.RESTScopeNamespace)
	mapper.Add(schema.GroupVersionKind{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRole"}, meta.RESTScopeRoot)
	mapper.Add(schema.GroupVersionKind{Group: "example.com", Version: "v1", Kind: "Widget"}, meta.RESTScopeRoot)

	return mapper
}

const objectsManifest = `apiVersion: v1
kind: ConfigMap
metadata:
  name: unscoped
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: scoped
  namespace: legacy
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: reader
  namespace: legacy
`

func TestPrepareObjects(t *testing.T) {
	path := t.TempDir() + "/stack.yaml"
	require.NoError(t, os.WriteFile(path, []byte(objectsManifest), 0o600))

	objects, err := PrepareObjects([]string{path}, "", testRESTMapper())
	require.NoError(t, err)
	require.Len(t, objects, 3)

	require.Equal(t, "default", objects[0].GetNamespace())
	require.Equal(t, "legacy", objects[1].GetNamespace())
	require.Empty(t, objects[2].GetNamespace())
}

func TestPrepareObjects_ClusterScopedCustomResource(t *testing.T) {
	manifest := "apiVersion: example.com/v1\nkind: Widget\nmetadata:\n  name: w\n  namespace: team\n"

	objects, err := PrepareObjects([]string{manifest}, "team", testRESTMapper())
	require.NoError(t, err)
	require.Len(t, objects, 1)
	require.Empty(t, objects[0].GetNamespace())
}

func TestPrepareObjects_UnknownKind(t *testing.T) {
	manifest := "apiVersion: example.com/v1\nkind: Gadget\nmetadata:\n  name: g\n"

	_, err := PrepareObjects([]string{manifest}, "team", testRESTMapper())
	require.True(t, meta.IsNoMatchError(err), err)
}

func TestPrepareObjects_ConfiguredNamespace(t *testing.T) {
	objects, err := PrepareObjects([]string{"apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm\n"}, "team", testRESTMapper())
	require.NoError(t, err)
	require.Equal(t, "team", objects[0].GetNamespace())

	_, err = PrepareObjects([]string{objectsManifest}, "team", testRESTMapper())
	require.ErrorContains(t, err, "namespace conflict")
}

func TestPrepareObjects_List(t *testing.T) {
	manifest := `apiVersion: v1
kind: List
items:
- apiVersion: v1
  kind: ConfigMap
  metadata:
    name: first
- apiVersion: v1
  kind: ConfigMap
  metadata:
    name: second
    namespace: legacy
`

	objects, err := PrepareObjects([]string{manifest}, "", testRESTMapper())
	require.NoError(t, err)
	require.Len(t, objects, 2)
	require.Equal(t, "default", objects[0].GetNamespace())
	require.Equal(t, "legacy", objects[1].GetNamespace())
}

func TestPrepareObjects_Empty(t *testing.T) {
	_, err := PrepareObjects([]string{"# comment only\n"}, "", testRESTMapper())
	require.Error(t, err)
}
