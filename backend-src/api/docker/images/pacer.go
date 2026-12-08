package images

import (
	"context"
	"sync"
	"time"
)

// RegistryPacer spaces background registry lookups per registry host, so that
// many schedules checking images on one registry share a single request rate.
type RegistryPacer struct {
	interval time.Duration
	mu       sync.Mutex
	next     map[string]time.Time
}

const maxPacedRegistries = 1024

// NewRegistryPacer allows one lookup per registry host and interval.
func NewRegistryPacer(interval time.Duration) *RegistryPacer {
	return &RegistryPacer{interval: interval, next: map[string]time.Time{}}
}

// Wait reserves the next lookup slot for registry and waits for it. A context
// that is done, or ends before the slot, reserves nothing.
func (p *RegistryPacer) Wait(ctx context.Context, registry string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	p.mu.Lock()
	now := time.Now()
	if len(p.next) >= maxPacedRegistries {
		for host, at := range p.next {
			if at.Before(now) {
				delete(p.next, host)
			}
		}
	}
	at := p.next[registry]
	if at.Before(now) {
		at = now
	}
	if deadline, ok := ctx.Deadline(); ok && deadline.Before(at) {
		p.mu.Unlock()
		return context.DeadlineExceeded
	}
	p.next[registry] = at.Add(p.interval)
	p.mu.Unlock()

	delay := time.Until(at)
	if delay <= 0 {
		return ctx.Err()
	}

	timer := time.NewTimer(delay)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

type registryPacerKey struct{}

// WithRegistryPacer makes registry lookups made with ctx wait for pacer.
func WithRegistryPacer(ctx context.Context, pacer *RegistryPacer) context.Context {
	return context.WithValue(ctx, registryPacerKey{}, pacer)
}

// PaceRegistry waits for the pacer attached to ctx, if any, before a lookup on registry.
func PaceRegistry(ctx context.Context, registry string) error {
	pacer, _ := ctx.Value(registryPacerKey{}).(*RegistryPacer)
	if pacer == nil {
		return nil
	}

	return pacer.Wait(ctx, registry)
}
