package checkoutlock

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTryLockFailsWhileLocked(t *testing.T) {
	t.Parallel()

	unlock := Lock(1)

	_, ok := TryLock(1)
	require.False(t, ok, "the checkout is being replaced")

	other, ok := TryLock(2)
	require.True(t, ok, "other stacks are not locked")
	other()

	unlock()
	unlock() // a second call does nothing

	again, ok := TryLock(1)
	require.True(t, ok)
	again()
}
