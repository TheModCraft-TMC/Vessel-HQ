package deployments

import "errors"

// ErrDeployRejected marks a deployment that was refused before the stack was submitted to the runtime.
var ErrDeployRejected = errors.New("stack deployment rejected before submission")

type rejectedError struct {
	err error
}

func (e rejectedError) Error() string {
	return e.err.Error()
}

func (e rejectedError) Unwrap() []error {
	return []error{e.err, ErrDeployRejected}
}

func rejected(err error) error {
	if err == nil {
		return nil
	}

	return rejectedError{err: err}
}
