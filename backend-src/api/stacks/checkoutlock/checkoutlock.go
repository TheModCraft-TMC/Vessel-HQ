// Package checkoutlock serializes replacing the Git checkout of a stack with
// reading it, so a reader never sees the files of one commit next to the stored
// commit of another.
package checkoutlock

import (
	"context"
	"sync"
	"time"

	portainer "github.com/portainer/portainer/api"
)

var locks sync.Map // portainer.StackID -> chan struct{} with room for one holder

func slot(stackID portainer.StackID) chan struct{} {
	s, _ := locks.LoadOrStore(stackID, make(chan struct{}, 1))

	return s.(chan struct{})
}

func unlocker(s chan struct{}) func() {
	return sync.OnceFunc(func() { <-s })
}

// Lock waits as long as it takes for the checkout of the stack. The returned
// function unlocks it; calling it again does nothing.
func Lock(stackID portainer.StackID) (unlock func()) {
	s := slot(stackID)
	s <- struct{}{}

	return unlocker(s)
}

// TryLock waits at most for wait, or until ctx ends, for the checkout of the
// stack. It reports false, with nothing locked, when the checkout stays busy,
// such as while a fetch replaces it.
func TryLock(ctx context.Context, stackID portainer.StackID, wait time.Duration) (unlock func(), ok bool) {
	s := slot(stackID)

	select {
	case s <- struct{}{}:
		return unlocker(s), true
	default:
	}

	if wait <= 0 {
		return func() {}, false
	}

	timer := time.NewTimer(wait)
	defer timer.Stop()

	select {
	case s <- struct{}{}:
		return unlocker(s), true
	case <-timer.C:
	case <-ctx.Done():
	}

	return func() {}, false
}
