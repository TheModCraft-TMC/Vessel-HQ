package libstack

import "errors"

// ErrNotSubmitted marks a deployment error that happened before anything was submitted to the engine.
var ErrNotSubmitted = errors.New("stack was not submitted")

type notSubmittedError struct {
	err error
}

func (e notSubmittedError) Error() string {
	return e.err.Error()
}

func (e notSubmittedError) Unwrap() []error {
	return []error{e.err, ErrNotSubmitted}
}

// NotSubmitted marks err as happening before anything was submitted to the engine. It keeps the error message.
func NotSubmitted(err error) error {
	if err == nil {
		return nil
	}

	return notSubmittedError{err: err}
}
