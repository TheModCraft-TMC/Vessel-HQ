package deployments

import "github.com/portainer/portainer/pkg/libstack"

// ErrDeployRejected marks a deployment that was refused before the stack was submitted to the runtime.
var ErrDeployRejected = libstack.ErrNotSubmitted

func rejected(err error) error {
	return libstack.NotSubmitted(err)
}
