package registry

import (
	"context"
	"time"
)

const (
	// catalogInitialRetryDelay is the wait after the first failed refresh of an outage.
	catalogInitialRetryDelay = 15 * time.Second
	// catalogMaxRetryDelay caps retry backoff during prolonged outages while keeping
	// recovery bounded to 15 minutes after the source returns.
	catalogMaxRetryDelay = 15 * time.Minute
)

// runRefreshLoop refreshes source until ctx is cancelled. It waits
// ModelsRefreshInterval after a success and backs off from
// catalogInitialRetryDelay up to catalogMaxRetryDelay while refreshes fail.
func (u *catalogUpdater) runRefreshLoop(ctx context.Context, source string, generation uint64) {
	u.runRefreshLoopWithWait(ctx, source, generation, ModelsRefreshInterval, waitCatalogRefreshDelay)
}

// runRefreshLoopWithWait is runRefreshLoop with an injectable interval and wait.
// wait reports false when the loop must stop. The embedded source cannot change
// at runtime, so it is read once and never retried.
func (u *catalogUpdater) runRefreshLoopWithWait(ctx context.Context, source string, generation uint64, steadyInterval time.Duration, wait func(context.Context, time.Duration) bool) {
	u.mu.Lock()
	lastPublished := u.publishedSeq
	u.mu.Unlock()
	ok := u.refresh(ctx, source, generation)
	if source == embeddedCatalogSource || ctx.Err() != nil {
		return
	}
	var delay, retryDelay time.Duration
	for {
		u.mu.Lock()
		if u.generation == generation && u.publishedSeq != lastPublished {
			lastPublished = u.publishedSeq
			retryDelay = 0
		}
		u.mu.Unlock()
		delay, retryDelay = nextCatalogRefreshDelay(retryDelay, ok, steadyInterval)
		if !wait(ctx, delay) {
			return
		}
		if ctx.Err() != nil {
			return
		}
		ok = u.refresh(ctx, source, generation)
	}
}

// nextCatalogRefreshDelay returns the wait before the next refresh and the retry
// backoff to carry into the following call. Failed refreshes double from
// catalogInitialRetryDelay up to catalogMaxRetryDelay (bounded by steadyInterval).
// The backoff resets to zero after a success.
func nextCatalogRefreshDelay(retryDelay time.Duration, ok bool, steadyInterval time.Duration) (time.Duration, time.Duration) {
	if steadyInterval <= 0 {
		steadyInterval = ModelsRefreshInterval
	}
	if ok {
		return steadyInterval, 0
	}
	maxRetry := min(catalogMaxRetryDelay, steadyInterval)
	switch {
	case retryDelay <= 0:
		retryDelay = min(catalogInitialRetryDelay, maxRetry)
	case retryDelay > maxRetry/2: // Doubling would pass the cap or overflow.
		retryDelay = maxRetry
	default:
		retryDelay *= 2
	}
	return retryDelay, retryDelay
}

// waitCatalogRefreshDelay blocks for delay and reports whether ctx is still live.
func waitCatalogRefreshDelay(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	select {
	case <-ctx.Done():
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		return false
	case <-timer.C:
		return ctx.Err() == nil
	}
}
