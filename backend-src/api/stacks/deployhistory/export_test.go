package deployhistory

import (
	"context"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/stacks/projectfiles"
)

func readRevision(stack *portainer.Stack) ([]projectfiles.Content, string, error) {
	return projectfiles.ReadAll(context.Background(), stack.ProjectPath, stack.EntryPoint, stack.AdditionalFiles)
}
