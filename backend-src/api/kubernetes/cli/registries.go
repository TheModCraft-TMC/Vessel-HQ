package cli

import (
	"context"
	"slices"
	"strconv"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/internal/registryutils"

	"github.com/pkg/errors"
	"github.com/segmentio/encoding/json"
	v1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
)

const (
	secretDockerConfigKey = ".dockerconfigjson"
	labelRegistryType     = "io.portainer.kubernetes.registry.type"
	annotationRegistryID  = "portainer.io/registry.id"
)

type (
	dockerConfig struct {
		Auths map[string]registryDockerConfig `json:"auths"`
	}

	registryDockerConfig struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Email    string `json:"email"`
	}
)

func (kcl *KubeClient) DeleteRegistrySecret(registry portainer.RegistryID, namespace string) error {
	if err := kcl.cli.CoreV1().Secrets(namespace).Delete(context.TODO(), registryutils.RegistrySecretName(registry), metav1.DeleteOptions{}); err != nil && !k8serrors.IsNotFound(err) {
		return errors.Wrap(err, "failed removing secret")
	}

	return nil
}

func (kcl *KubeClient) CreateRegistrySecret(registry *portainer.Registry, namespace string) error {
	secret, err := buildRegistrySecret(registry)
	if err != nil {
		return err
	}

	if _, err := kcl.cli.CoreV1().Secrets(namespace).Create(context.TODO(), secret, metav1.CreateOptions{}); err != nil && !k8serrors.IsAlreadyExists(err) {
		return errors.Wrap(err, "failed saving secret")
	}

	return nil
}

// UpsertRegistrySecret writes the registry pull secret in the namespace with the
// registry's current credentials. It updates an existing secret in place, so the
// namespace is never left without one when a call fails. A namespace that no
// longer exists is skipped.
func (kcl *KubeClient) UpsertRegistrySecret(ctx context.Context, registry *portainer.Registry, namespace string) error {
	secret, err := buildRegistrySecret(registry)
	if err != nil {
		return err
	}

	secrets := kcl.cli.CoreV1().Secrets(namespace)

	_, err = secrets.Update(ctx, secret, metav1.UpdateOptions{})
	if k8serrors.IsNotFound(err) {
		_, err = secrets.Create(ctx, secret, metav1.CreateOptions{})
	}

	if k8serrors.IsNotFound(err) {
		gone, listErr := kcl.namespaceIsGone(ctx, namespace)
		if listErr != nil {
			return errors.Wrap(listErr, "failed checking namespace")
		}

		if gone {
			// A namespace removed outside Vessel HQ has no secret left to update
			return nil
		}
	}

	if err != nil {
		return errors.Wrap(err, "failed saving secret")
	}

	return nil
}

// namespaceIsGone reports whether the cluster answered a namespace list
// without the namespace. A 404 from something in front of the cluster, which
// can answer every path that way, does not count.
func (kcl *KubeClient) namespaceIsGone(ctx context.Context, namespace string) (bool, error) {
	list, err := kcl.cli.CoreV1().Namespaces().List(ctx, metav1.ListOptions{
		FieldSelector: fields.OneTermEqualSelector("metadata.name", namespace).String(),
	})
	if err != nil {
		return false, err
	}

	return !slices.ContainsFunc(list.Items, func(ns v1.Namespace) bool { return ns.Name == namespace }), nil
}

func buildRegistrySecret(registry *portainer.Registry) (*v1.Secret, error) {
	username, password, err := registryutils.GetRegEffectiveCredential(registry)
	if err != nil {
		return nil, err
	}

	config := dockerConfig{
		Auths: map[string]registryDockerConfig{
			registry.URL: {
				Username: username,
				Password: password,
			},
		},
	}

	configByte, err := json.Marshal(config)
	if err != nil {
		return nil, errors.Wrap(err, "failed marshal config")
	}

	return &v1.Secret{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "v1",
			Kind:       "Secret",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: registryutils.RegistrySecretName(registry.ID),
			Labels: map[string]string{
				labelRegistryType:              strconv.Itoa(int(registry.Type)),
				"app.kubernetes.io/managed-by": "portainer",
			},
			Annotations: map[string]string{
				annotationRegistryID: strconv.Itoa(int(registry.ID)),
			},
		},
		Data: map[string][]byte{
			secretDockerConfigKey: configByte,
		},
		Type: v1.SecretTypeDockerConfigJson,
	}, nil
}

func (cli *KubeClient) IsRegistrySecret(namespace, secretName string) (bool, error) {
	secret, err := cli.cli.CoreV1().Secrets(namespace).Get(context.TODO(), secretName, metav1.GetOptions{})
	if err != nil {
		if k8serrors.IsNotFound(err) {
			return false, nil
		}

		return false, err
	}

	isSecret := secret.Type == v1.SecretTypeDockerConfigJson

	return isSecret, nil
}
