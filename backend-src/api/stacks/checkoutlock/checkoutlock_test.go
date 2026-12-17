package checkoutlock

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestTryLockFailsWhileLocked(t *testing.T) {
	t.Parallel()

	unlock := Lock(1)

	_, ok := TryLock(t.Context(), 1, 0)
	require.False(t, ok, "the checkout is being replaced")

	start := time.Now()
	_, ok = TryLock(t.Context(), 1, 50*time.Millisecond)
	require.False(t, ok)
	require.GreaterOrEqual(t, time.Since(start), 50*time.Millisecond, "it waits before it gives up")

	other, ok := TryLock(t.Context(), 2, 0)
	require.True(t, ok, "other stacks are not locked")
	other()

	unlock()
	unlock() // a second call does nothing

	again, ok := TryLock(t.Context(), 1, 0)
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

	got, ok := TryLock(t.Context(), 3, time.Second)
	require.True(t, ok)
	got()
}

func TestTryLockStopsWhenTheContextEnds(t *testing.T) {
	t.Parallel()

	unlock := Lock(4)
	defer unlock()

	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()

	start := time.Now()
	_, ok := TryLock(ctx, 4, time.Minute)
	require.False(t, ok)
	require.Less(t, time.Since(start), 10*time.Second)
}
