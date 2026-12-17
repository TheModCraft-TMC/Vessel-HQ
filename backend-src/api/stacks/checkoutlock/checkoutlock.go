// Package checkoutlock serializes replacing the Git checkout of a stack with
// reading it, so a reader never sees the files of one commit next to the stored
// commit of another.
package checkoutlock

import (
	"sync"
	"time"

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

// TryLock is Lock for readers that must not wait for a fetch. It waits at most
// for wait, long enough for a holder that only checks the stack status, and
// reports false, with nothing locked, while the checkout is being replaced.
func TryLock(stackID portainer.StackID, wait time.Duration) (unlock func(), ok bool) {
	m := mutex(stackID)
	deadline := time.Now().Add(wait)
	for !m.TryLock() {
		if !time.Now().Before(deadline) {
			return func() {}, false
		}

		time.Sleep(retryInterval)
	}

	return sync.OnceFunc(m.Unlock), true
}

const retryInterval = 10 * time.Millisecond
