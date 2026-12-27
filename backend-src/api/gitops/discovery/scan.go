package discovery

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/portainer/portainer/api/filesystem"
	"go.yaml.in/yaml/v3"
)

const (
	// MaxDepth is how many folders deep discovery looks for a portainer.yml
	MaxDepth = 4
	// MaxFolders limits the folders with a portainer.yml in one repository
	MaxFolders = 200
	// MaxManifestBytes limits a Kubernetes manifest that discovery reads for its namespace
	MaxManifestBytes = 1 << 20
)

var (
	composeFileNames  = []string{"docker-compose.yml", "docker-compose.yaml", "compose.yml", "compose.yaml"}
	configFileNames   = []string{"portainer.yml", "portainer.yaml"}
	errTooManyFolders = fmt.Errorf("the repository has more than %d folders with a portainer.yml", MaxFolders)
)

// Scan returns the folders below root that hold a portainer.yml, as slash paths relative to
// root and sorted. The root folder itself, hidden folders and folders inside a found folder
// are not included. Symbolic links are not followed.
func Scan(root string) ([]string, error) {
	var folders []string

	err := filepath.WalkDir(root, func(current string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if !entry.IsDir() {
			return nil
		}

		rel, err := filepath.Rel(root, current)
		if err != nil {
			return err
		}

		if rel == "." {
			return nil
		}

		rel = filepath.ToSlash(rel)
		if strings.HasPrefix(entry.Name(), ".") || strings.Count(rel, "/") >= MaxDepth {
			return filepath.SkipDir
		}

		if !hasConfig(current) {
			return nil
		}

		if len(folders) == MaxFolders {
			return errTooManyFolders
		}

		folders = append(folders, rel)

		return filepath.SkipDir
	})
	if err != nil {
		return nil, err
	}

	slices.Sort(folders)

	return folders, nil
}

func hasConfig(folder string) bool {
	for _, name := range configFileNames {
		if info, err := os.Lstat(filesystem.JoinPaths(folder, name)); err == nil && info.Mode().IsRegular() {
			return true
		}
	}

	return false
}

// composeFiles returns the repository paths of the Compose files of folder: those the
// portainer.yml lists, or the first default Compose file name present
func composeFiles(root, folder string, listed []string) ([]string, error) {
	if len(listed) > 0 {
		return repositoryPaths(folder, listed), nil
	}

	for _, name := range composeFileNames {
		if regularFile(filesystem.JoinPaths(root, folder, name)) {
			return []string{path.Join(folder, name)}, nil //nolint:forbidigo // repository slash path
		}
	}

	return nil, fmt.Errorf("%s has no Compose file: add %s or list the files in compose.files", folder, strings.Join(composeFileNames, ", "))
}

// manifestFiles returns the repository paths of the Kubernetes manifests of folder: those the
// portainer.yml lists in compose.files, or every .yml and .yaml file of the folder but the
// portainer.yml
func manifestFiles(root, folder string, listed []string) ([]string, error) {
	if len(listed) > 0 {
		return repositoryPaths(folder, listed), nil
	}

	entries, err := os.ReadDir(filesystem.JoinPaths(root, folder))
	if err != nil {
		return nil, err
	}

	var files []string
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() || slices.Contains(configFileNames, name) {
			continue
		}

		if ext := strings.ToLower(path.Ext(name)); ext == ".yml" || ext == ".yaml" {
			files = append(files, path.Join(folder, name)) //nolint:forbidigo // repository slash path
		}
	}

	if len(files) == 0 {
		return nil, fmt.Errorf("%s has no Kubernetes manifests: add .yaml files or list them in compose.files", folder)
	}

	slices.Sort(files)

	return files, nil
}

func repositoryPaths(folder string, files []string) []string {
	result := make([]string, 0, len(files))
	for _, file := range files {
		result = append(result, path.Join(folder, file)) //nolint:forbidigo // repository slash path
	}

	return result
}

func regularFile(name string) bool {
	info, err := os.Lstat(name)

	return err == nil && info.Mode().IsRegular()
}

type manifestObject struct {
	Kind     string `yaml:"kind"`
	Metadata struct {
		Name      string `yaml:"name"`
		Namespace string `yaml:"namespace"`
	} `yaml:"metadata"`
}

// manifestNamespace returns the namespace the manifests define with a Namespace object, or the
// one their objects name, or default. Manifests that use several namespaces are refused: a
// stack deploys to one.
func manifestNamespace(root string, files []string) (string, error) {
	declared := map[string]bool{}
	used := map[string]bool{}

	for _, file := range files {
		name := filesystem.JoinPaths(root, filepath.FromSlash(file))

		info, err := os.Lstat(name)
		if err != nil {
			return "", fmt.Errorf("cannot read %s: %w", file, err)
		}
		if !info.Mode().IsRegular() || info.Size() > MaxManifestBytes {
			return "", fmt.Errorf("%s must be a regular file of at most %d bytes", file, MaxManifestBytes)
		}

		content, err := os.Open(name)
		if err != nil {
			return "", fmt.Errorf("cannot read %s: %w", file, err)
		}

		decoder := yaml.NewDecoder(content)
		for {
			var object manifestObject
			if err := decoder.Decode(&object); errors.Is(err, io.EOF) {
				break
			} else if err != nil {
				_ = content.Close()

				return "", fmt.Errorf("%s is not valid YAML: %w", file, err)
			}

			if object.Kind == "Namespace" && object.Metadata.Name != "" {
				declared[object.Metadata.Name] = true
			} else if object.Metadata.Namespace != "" {
				used[object.Metadata.Namespace] = true
			}
		}

		_ = content.Close()
	}

	for namespace := range used {
		declared[namespace] = true
	}

	switch len(declared) {
	case 0:
		return "default", nil
	case 1:
		for namespace := range declared {
			return namespace, nil
		}
	}

	names := make([]string, 0, len(declared))
	for namespace := range declared {
		names = append(names, namespace)
	}
	slices.Sort(names)

	return "", fmt.Errorf("the manifests use several namespaces (%s); a stack deploys to one", strings.Join(names, ", "))
}
