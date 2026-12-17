package checkoutlock

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestTryLockFailsWhileLocked(t *testing.T) {
	t.Parallel()

	unlock := Lock(1)

	_, ok := TryLock(1, 0)
	require.False(t, ok, "the checkout is being replaced")

	start := time.Now()
	_, ok = TryLock(1, 50*time.Millisecond)
	require.False(t, ok)
	require.GreaterOrEqual(t, time.Since(start), 50*time.Millisecond, "it waits before it gives up")

	other, ok := TryLock(2, 0)
	require.True(t, ok, "other stacks are not locked")
	other()

	unlock()
	unlock() // a second call does nothing

	again, ok := TryLock(1, 0)
	require.True(t, ok)
	again()
}

func TestTryLockWaitsForAShortHolder(t *testing.T) {
	t.Parallel()

	unlock := Lock(3)
	go func() {
		time.Sleep(20 * time.Millisecond)
		unlock()
	}()

	got, ok := TryLock(3, time.Second)
	require.True(t, ok)
	got()
}
