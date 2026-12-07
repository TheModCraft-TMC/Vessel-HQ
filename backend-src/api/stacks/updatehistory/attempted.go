package updatehistory

import (
	"os"
	"strings"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/stacks/stackutils"

	"go.yaml.in/yaml/v3"
)

const maxStackFileSize = 1 << 20

// attemptedImages reads the image references the stack files ask for, by Compose
// service name, so a failed update can show what it tried to deploy. It is best
// effort: interpolated references, unreadable or unusual files are skipped.
// Later files override earlier ones, as in Compose.
func attemptedImages(stack *portainer.Stack) map[string]string {
	images := map[string]string{}
	if stack.ProjectPath == "" || stack.EntryPoint == "" {
		return images
	}

	for _, path := range stackutils.GetStackFilePaths(stack, true) {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() > maxStackFileSize {
			continue
		}

		content, err := os.ReadFile(path)
		if err != nil {
			continue
		}

		var project struct {
			Services map[string]struct {
				Image string `yaml:"image"`
			} `yaml:"services"`
		}
		if err := yaml.Unmarshal(content, &project); err != nil {
			continue
		}

		for name, service := range project.Services {
			if service.Image != "" && !strings.Contains(service.Image, "$") {
				images[name] = DisplayReference(service.Image)
			}
		}
	}

	return images
}
