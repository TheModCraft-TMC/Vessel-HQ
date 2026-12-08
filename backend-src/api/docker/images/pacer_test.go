package images

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRegistryPacerSpacesLookupsPerRegistry(t *testing.T) {
	t.Parallel()

	pacer := NewRegistryPacer(50 * time.Millisecond)
	ctx := WithRegistryPacer(t.Context(), pacer)

	start := time.Now()
	require.NoError(t, PaceRegistry(ctx, "registry.example.com"))
	require.NoError(t, PaceRegistry(ctx, "other.example.com"))
	require.Less(t, time.Since(start), 40*time.Millisecond, "different registries do not wait for each other")

	require.NoError(t, PaceRegistry(ctx, "registry.example.com"))
	require.NoError(t, PaceRegistry(ctx, "registry.example.com"))
	require.GreaterOrEqual(t, time.Since(start), 100*time.Millisecond, "three lookups on one registry span two intervals")
}

func TestRegistryPacerIsOptionalAndHonoursCancellation(t *testing.T) {
	t.Parallel()

	require.NoError(t, PaceRegistry(t.Context(), "registry.example.com"), "interactive checks are not paced")

	pacer := NewRegistryPacer(time.Hour)
	ctx, cancel := context.WithCancel(WithRegistryPacer(t.Context(), pacer))
	require.NoError(t, PaceRegistry(ctx, "registry.example.com"))
	cancel()
	require.ErrorIs(t, PaceRegistry(ctx, "registry.example.com"), context.Canceled)
}

func TestRegistryPacerReservesNothingForEndedContexts(t *testing.T) {
	t.Parallel()

	pacer := NewRegistryPacer(time.Hour)
	ctx := WithRegistryPacer(t.Context(), pacer)
	require.NoError(t, PaceRegistry(ctx, "registry.example.com"))
	next := pacer.next["registry.example.com"]

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	require.ErrorIs(t, PaceRegistry(cancelled, "registry.example.com"), context.Canceled)

	short, stop := context.WithTimeout(ctx, time.Minute)
	defer stop()
	require.ErrorIs(t, PaceRegistry(short, "registry.example.com"), context.DeadlineExceeded, "the slot is after the deadline")

	pacer.mu.Lock()
	defer pacer.mu.Unlock()
	require.Equal(t, next, pacer.next["registry.example.com"], "no slot was consumed")
}
