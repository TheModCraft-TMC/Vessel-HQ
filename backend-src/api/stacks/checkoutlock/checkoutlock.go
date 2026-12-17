// Package checkoutlock serializes replacing the Git checkout of a stack with
// reading it, so a reader never sees the files of one commit next to the stored
// commit of another.
package checkoutlock

import (
	"sync"

	portainer "github.com/portainer/portainer/api"
)

var locks sync.Map // portainer.StackID -> *sync.Mutex

func mutex(stackID portainer.StackID) *sync.Mutex {
	m, _ := locks.LoadOrStore(stackID, &sync.Mutex{})

	return m.(*sync.Mutex)
}

// Lock is held while the checkout of the stack is replaced or restored, until the
// commit it now holds is stored. The returned function unlocks it; calling it again
// does nothing.
func Lock(stackID portainer.StackID) (unlock func()) {
	m := mutex(stackID)
	m.Lock()

	return sync.OnceFunc(m.Unlock)
}

// TryLock is Lock for readers that must not wait for a fetch. It reports false,
// with nothing locked, while the checkout is being replaced.
func TryLock(stackID portainer.StackID) (unlock func(), ok bool) {
	m := mutex(stackID)
	if !m.TryLock() {
		return func() {}, false
	}

	return sync.OnceFunc(m.Unlock), true
}
