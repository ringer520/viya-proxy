package main

import (
	"context"
	"log/slog"
	"time"
)

// For a reload with no preceding edit. Writers of engine configuration take
// mu before the change and call applyLocked after committing, so no other
// revision can enter cleanup or the recovery point while /load is in flight.
func (a *App) apply(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.applyLocked(ctx)
}

// The buffered signal represents all changes not yet picked up by the worker.
// Manual edits apply synchronously and do not share this throttle.
func (a *App) scheduleAutoBanApply() {
	select {
	case a.applyKick <- struct{}{}:
	default:
	}
}

func (a *App) applyWorker() {
	a.runAutoBanApplies(a.apply)
}

func (a *App) runAutoBanApplies(apply func(context.Context) error) {
	var next time.Time
	for {
		select {
		case <-a.ctx.Done():
			return
		case <-a.applyKick:
		}
		// Keep the first change during cooldown pending even if no more arrive.
		// More changes coalesce without moving the deadline.
		if !waitContext(a.ctx, max(500*time.Millisecond, time.Until(next))) {
			return
		}
		select {
		case <-a.applyKick:
		default:
		}
		if err := apply(a.ctx); err != nil && a.ctx.Err() == nil {
			slog.Warn("deferred Caddy apply failed", "error", err)
		}
		next = time.Now().Add(15 * time.Second)
	}
}
