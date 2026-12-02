package libkubectl

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
)

// RESTMappingResolver resolves a kind's REST mapping, which carries its scope. A meta.RESTMapper
// satisfies it.
type RESTMappingResolver interface {
	RESTMapping(gk schema.GroupKind, versions ...string) (*meta.RESTMapping, error)
}

// PrepareObjects reads manifests and resolves the namespace of every namespaced object the way
// ApplyDynamic does. Each object's scope comes from mapper, the cluster's REST mapping, so a
// cluster-scoped object is returned without a namespace and a kind the cluster does not serve is an
// error.
func PrepareObjects(manifests []string, namespace string, mapper RESTMappingResolver) ([]*unstructured.Unstructured, error) {
	objects, err := readManifestObjects(manifests)
	if err != nil {
		return nil, err
	}

	if len(objects) == 0 {
		return nil, errors.New("no Kubernetes objects found in the manifests")
	}

	for _, object := range objects {
		gvk := object.GroupVersionKind()
		if gvk.Empty() {
			return nil, errors.New("unable to determine resource type")
		}

		mapping, err := mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
		if err != nil {
			return nil, fmt.Errorf("failed to map resource type %s: %w", gvk.String(), err)
		}

		if mapping.Scope.Name() != meta.RESTScopeNameNamespace {
			object.SetNamespace("")
			continue
		}

		resolved, err := resolveNamespace(namespace, object.GetNamespace())
		if err != nil {
			return nil, fmt.Errorf("namespace conflict for %s %q: %w", object.GetKind(), object.GetName(), err)
		}

		object.SetNamespace(resolved)
	}

	return objects, nil
}

func readManifestObjects(manifests []string) ([]*unstructured.Unstructured, error) {
	objects := make([]*unstructured.Unstructured, 0)

	for _, manifest := range manifests {
		manifest = strings.TrimSpace(manifest)
		if manifest == "" {
			continue
		}

		content := manifest
		if isManifestFile(manifest) {
			data, err := os.ReadFile(manifest)
			if err != nil {
				return nil, fmt.Errorf("failed to read manifest file %s: %w", manifest, err)
			}

			content = string(data)
		}

		documents, err := splitManifestDocuments(content)
		if err != nil {
			return nil, err
		}

		for _, document := range documents {
			object := &unstructured.Unstructured{}
			if err := utilyaml.NewYAMLOrJSONDecoder(strings.NewReader(document), len(document)).Decode(object); err != nil {
				return nil, fmt.Errorf("failed to decode YAML: %w", err)
			}

			if object.Object == nil {
				continue
			}

			if !object.IsList() {
				objects = append(objects, object)
				continue
			}

			if err := object.EachListItem(func(item runtime.Object) error {
				listItem, ok := item.(*unstructured.Unstructured)
				if !ok {
					return fmt.Errorf("unexpected list item type %T", item)
				}

				objects = append(objects, listItem)

				return nil
			}); err != nil {
				return nil, fmt.Errorf("failed to read list items: %w", err)
			}
		}
	}

	return objects, nil
}
