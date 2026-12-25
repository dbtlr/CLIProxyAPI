package registry

import (
	"context"
	"errors"
	"math"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

var errCatalogUnavailable = errors.New("catalog unavailable")

// catalogBackoffSchedule is the full series of waits for an uninterrupted outage.
var catalogBackoffSchedule = []time.Duration{
	15 * time.Second,
	30 * time.Second,
	time.Minute,
	2 * time.Minute,
	4 * time.Minute,
	8 * time.Minute,
	15 * time.Minute,
}

// recordCatalogWaits returns a wait callback that records each delay without
// sleeping, and ends the loop on the wait numbered limit.
func recordCatalogWaits(limit int) (func(context.Context, time.Duration) bool, *[]time.Duration) {
	var delays []time.Duration
	return func(_ context.Context, delay time.Duration) bool {
		delays = append(delays, delay)
		return len(delays) < limit
	}, &delays
}

// captureCatalogNotifications replaces the process-wide refresh callback for one test.
func captureCatalogNotifications(t *testing.T) *[][]string {
	t.Helper()
	var notifications [][]string
	refreshCallbackMu.Lock()
	previousCallback, previousPending := refreshCallback, pendingRefreshChanges
	pendingRefreshChanges = nil
	refreshCallback = func(providers []string) {
		notifications = append(notifications, slices.Clone(providers))
	}
	refreshCallbackMu.Unlock()
	t.Cleanup(func() {
		refreshCallbackMu.Lock()
		refreshCallback, pendingRefreshChanges = previousCallback, previousPending
		refreshCallbackMu.Unlock()
	})
	return &notifications
}

func TestCatalogRetryRecoversFromStartupFailure(t *testing.T) {
	notifications := captureCatalogNotifications(t)
	fetches := 0
	var published []string
	u := &catalogUpdater{
		fetch: func(context.Context, string) ([]byte, error) {
			fetches++
			if fetches == 1 {
				return nil, errCatalogUnavailable
			}
			return []byte("recovered"), nil
		},
		publish: func(data []byte) ([]string, error) {
			published = append(published, string(data))
			return []string{"claude"}, nil
		},
	}
	wait, delays := recordCatalogWaits(2)

	u.runRefreshLoopWithWait(context.Background(), "remote", 0, ModelsRefreshInterval, wait)

	if want := []time.Duration{15 * time.Second, 3 * time.Hour}; !slices.Equal(*delays, want) {
		t.Fatalf("delays = %v, want %v", *delays, want)
	}
	if !slices.Equal(published, []string{"recovered"}) {
		t.Fatalf("published = %v, want the recovered catalog once", published)
	}
	if len(*notifications) != 1 || !slices.Equal((*notifications)[0], []string{"claude"}) {
		t.Fatalf("notifications = %v, want one for claude", *notifications)
	}
}

func TestCatalogRetryBackoffSchedule(t *testing.T) {
	outage := len(catalogBackoffSchedule) + 3
	fetches := 0
	u := &catalogUpdater{
		fetch: func(context.Context, string) ([]byte, error) {
			fetches++
			// One long outage, two good refreshes, then a new outage.
			if fetches == outage+1 || fetches == outage+2 {
				return []byte("catalog"), nil
			}
			return nil, errCatalogUnavailable
		},
		publish: func([]byte) ([]string, error) { return nil, nil },
	}
	want := slices.Concat(
		catalogBackoffSchedule,
		[]time.Duration{15 * time.Minute, 15 * time.Minute, 15 * time.Minute}, // The outage stays at the cap.
		[]time.Duration{3 * time.Hour, 3 * time.Hour},                         // Steady state after each success.
		[]time.Duration{15 * time.Second, 30 * time.Second},                   // The new outage starts fresh.
	)
	wait, delays := recordCatalogWaits(len(want))

	u.runRefreshLoopWithWait(context.Background(), "remote", 0, ModelsRefreshInterval, wait)

	if !slices.Equal(*delays, want) {
		t.Fatalf("delays = %v, want %v", *delays, want)
	}
}

func TestCatalogRetryAfterPublishRejection(t *testing.T) {
	publishes := 0
	u := &catalogUpdater{
		fetch: func(context.Context, string) ([]byte, error) { return []byte("catalog"), nil },
		publish: func([]byte) ([]string, error) {
			publishes++
			if publishes <= 2 {
				return nil, errors.New("rejected")
			}
			return nil, nil
		},
	}
	wait, delays := recordCatalogWaits(3)

	u.runRefreshLoopWithWait(context.Background(), "remote", 0, ModelsRefreshInterval, wait)

	if want := []time.Duration{15 * time.Second, 30 * time.Second, 3 * time.Hour}; !slices.Equal(*delays, want) {
		t.Fatalf("delays = %v, want %v", *delays, want)
	}
}

func TestCatalogRetrySkipsEmbeddedSource(t *testing.T) {
	for name, errFetch := range map[string]error{"success": nil, "failure": errCatalogUnavailable} {
		t.Run(name, func(t *testing.T) {
			fetches := 0
			u := &catalogUpdater{
				fetch: func(context.Context, string) ([]byte, error) {
					fetches++
					return []byte("embedded"), errFetch
				},
				publish: func([]byte) ([]string, error) { return nil, nil },
			}
			wait, delays := recordCatalogWaits(1)

			u.runRefreshLoopWithWait(context.Background(), embeddedCatalogSource, 0, ModelsRefreshInterval, wait)

			if fetches != 1 || len(*delays) != 0 {
				t.Fatalf("fetches = %d, delays = %v, want one fetch and no wait", fetches, *delays)
			}
		})
	}
}

func TestCatalogRetryStopsOnCancellation(t *testing.T) {
	t.Run("during fetch", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		u := &catalogUpdater{
			fetch: func(ctx context.Context, _ string) ([]byte, error) {
				cancel()
				return nil, ctx.Err()
			},
		}
		wait, delays := recordCatalogWaits(1)

		u.runRefreshLoopWithWait(ctx, "remote", 0, ModelsRefreshInterval, wait)

		if len(*delays) != 0 {
			t.Fatalf("cancelled loop waited: %v", *delays)
		}
	})

	t.Run("during wait", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fetches := 0
		u := &catalogUpdater{
			fetch: func(context.Context, string) ([]byte, error) {
				fetches++
				return nil, errCatalogUnavailable
			},
		}
		// The timer can win the race with cancellation, so wait reports true here.
		wait := func(context.Context, time.Duration) bool {
			cancel()
			return true
		}

		u.runRefreshLoopWithWait(ctx, "remote", 0, ModelsRefreshInterval, wait)

		if fetches != 1 {
			t.Fatalf("fetches = %d, want no fetch after cancellation", fetches)
		}
	})
}

func TestWaitCatalogRefreshDelay(t *testing.T) {
	for _, tc := range []struct {
		name        string
		delay       time.Duration
		cancelAfter time.Duration // Negative means never.
		want        bool
		wantElapsed time.Duration
	}{
		{"elapses", 15 * time.Second, -1, true, 15 * time.Second},
		{"already cancelled", 3 * time.Hour, 0, false, 0},
		{"already cancelled without delay", 0, 0, false, 0},
		{"cancelled while waiting", 3 * time.Hour, 5 * time.Second, false, 5 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				switch {
				case tc.cancelAfter == 0:
					cancel()
				case tc.cancelAfter > 0:
					time.AfterFunc(tc.cancelAfter, cancel)
				}
				start := time.Now()
				got := waitCatalogRefreshDelay(ctx, tc.delay)
				if elapsed := time.Since(start); got != tc.want || elapsed != tc.wantElapsed {
					t.Fatalf("wait = %t after %s, want %t after %s", got, elapsed, tc.want, tc.wantElapsed)
				}
			})
		})
	}
}

// TestCatalogConfigureRetriesFailedRefresh covers the wiring from configure to the
// production timer on a virtual clock.
func TestCatalogConfigureRetriesFailedRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		fetchedAt := make(chan time.Duration)
		fetches := 0
		u := &catalogUpdater{
			fetch: func(ctx context.Context, _ string) ([]byte, error) {
				fetches++
				select {
				case fetchedAt <- time.Since(start):
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				if fetches <= 2 {
					return nil, errCatalogUnavailable
				}
				return []byte("catalog"), nil
			},
			publish: func([]byte) ([]string, error) { return nil, nil },
		}
		u.configure(t.Context(), "remote")

		recovered := 45 * time.Second
		for _, want := range []time.Duration{0, 15 * time.Second, recovered, recovered + ModelsRefreshInterval} {
			if got := <-fetchedAt; got != want {
				t.Fatalf("fetched at %s, want %s", got, want)
			}
		}
	})
}

func TestCatalogSourceSwitchStopsRetry(t *testing.T) {
	for _, tc := range []struct {
		name           string
		retryInFlight  bool
		wantOldFetches int
	}{
		{"while waiting to retry", false, 1},
		{"while a retry is in flight", true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				oldFetches := 0
				retryStarted, releaseRetry := make(chan struct{}), make(chan struct{})
				published := make(chan string, 8)
				u := &catalogUpdater{
					fetch: func(_ context.Context, source string) ([]byte, error) {
						if source != "old" {
							return []byte(source), nil
						}
						oldFetches++
						if oldFetches == 1 {
							return nil, errCatalogUnavailable
						}
						// Ignore cancellation, as a local file read does.
						close(retryStarted)
						<-releaseRetry
						return []byte(source), nil
					},
					publish: func(data []byte) ([]string, error) {
						published <- string(data)
						return nil, nil
					},
				}
				u.configure(t.Context(), "old")
				if tc.retryInFlight {
					<-retryStarted
				} else {
					synctest.Wait() // The old loop is now blocked on its retry timer.
				}

				u.configure(t.Context(), "new")
				close(releaseRetry)

				// The second publication arrives one steady interval later, long after
				// any surviving retry of the old source would have run.
				for range 2 {
					if got := <-published; got != "new" {
						t.Fatalf("published %q, want new", got)
					}
				}
				synctest.Wait()
				if oldFetches != tc.wantOldFetches {
					t.Fatalf("old source fetched %d times, want %d", oldFetches, tc.wantOldFetches)
				}
			})
		})
	}
}

func TestCatalogRefreshReportsOutcome(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tc := range []struct {
		name         string
		ctx          context.Context
		generation   uint64
		publishedSeq uint64
		errFetch     error
		errPublish   error
		want         bool
	}{
		{name: "published", ctx: context.Background(), generation: 1, want: true},
		{name: "superseded by newer publication", ctx: context.Background(), generation: 1, publishedSeq: 9, want: true},
		{name: "fetch failed", ctx: context.Background(), generation: 1, errFetch: errCatalogUnavailable},
		{name: "publish rejected", ctx: context.Background(), generation: 1, errPublish: errors.New("rejected")},
		{name: "stale generation", ctx: context.Background(), generation: 0, publishedSeq: 9},
		{name: "cancelled", ctx: cancelled, generation: 1, publishedSeq: 9},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := &catalogUpdater{
				generation:   1,
				publishedSeq: tc.publishedSeq,
				fetch:        func(context.Context, string) ([]byte, error) { return []byte("catalog"), tc.errFetch },
				publish:      func([]byte) ([]string, error) { return nil, tc.errPublish },
			}
			if got := u.refresh(tc.ctx, "remote", tc.generation); got != tc.want {
				t.Fatalf("refresh = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestCatalogRetryResetsWhenOnDemandRefreshWins(t *testing.T) {
	var u *catalogUpdater
	fetches := 0
	var published []string
	u = &catalogUpdater{
		source: "remote",
		fetch: func(ctx context.Context, _ string) ([]byte, error) {
			fetches++
			switch fetches {
			case 3:
				// An on-demand refresh starts later but publishes first.
				if _, errOnDemand := u.refreshOnDemand(ctx, "remote", nil); errOnDemand != nil {
					t.Errorf("on-demand refresh failed: %v", errOnDemand)
				}
				return []byte("stale"), nil
			case 4:
				return []byte("fresh"), nil
			default:
				return nil, errCatalogUnavailable
			}
		},
		publish: func(data []byte) ([]string, error) {
			published = append(published, string(data))
			return nil, nil
		},
	}
	wait, delays := recordCatalogWaits(4)

	u.runRefreshLoopWithWait(context.Background(), "remote", 0, ModelsRefreshInterval, wait)

	want := []time.Duration{15 * time.Second, 30 * time.Second, 3 * time.Hour, 15 * time.Second}
	if !slices.Equal(*delays, want) {
		t.Fatalf("delays = %v, want %v", *delays, want)
	}
	if !slices.Equal(published, []string{"fresh"}) {
		t.Fatalf("published = %v, want only the newer catalog", published)
	}
}

func TestNextCatalogRefreshDelayBounds(t *testing.T) {
	const maxDelay = time.Duration(math.MaxInt64)
	for _, tc := range []struct {
		name       string
		retryDelay time.Duration
		ok         bool
		steady     time.Duration
		wantDelay  time.Duration
		wantRetry  time.Duration
	}{
		{"zero interval after success", 0, true, 0, ModelsRefreshInterval, 0},
		{"negative interval after failure", 0, false, -time.Second, 15 * time.Second, 15 * time.Second},
		{"interval below initial delay", 0, false, time.Second, time.Second, time.Second},
		{"half of retry cap doubles to the cap", 7*time.Minute + 30*time.Second, false, 3 * time.Hour, 15 * time.Minute, 15 * time.Minute},
		{"interval below retry cap bounds retries", 4 * time.Minute, false, 5 * time.Minute, 5 * time.Minute, 5 * time.Minute},
		{"doubling would overflow", maxDelay/2 + 1, false, maxDelay, 15 * time.Minute, 15 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			delay, retry := nextCatalogRefreshDelay(tc.retryDelay, tc.ok, tc.steady)
			if delay != tc.wantDelay || retry != tc.wantRetry {
				t.Fatalf("got delay %s, retry %s; want %s, %s", delay, retry, tc.wantDelay, tc.wantRetry)
			}
		})
	}
}

func TestCatalogRetryResetsAfterOnDemandSuccessDuringWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		at := make(chan time.Duration, 64)
		var down atomic.Bool
		down.Store(true)
		u := &catalogUpdater{
			fetch: func(context.Context, string) ([]byte, error) {
				at <- time.Since(start)
				if down.Load() {
					return nil, errCatalogUnavailable
				}
				return []byte("ok"), nil
			},
			publish: func([]byte) ([]string, error) { return nil, nil },
		}
		u.configure(t.Context(), "remote")

		// Drive the first outage well past the 15m retry cap.
		time.Sleep(40 * time.Minute)
		down.Store(false)
		status, err := u.refreshOnDemand(t.Context(), "remote", nil)
		if err != nil || !status.Refreshed {
			t.Fatalf("on-demand refresh = %+v, err = %v", status, err)
		}

		// A second outage starts before the next scheduled loop attempt.
		down.Store(true)
		for len(at) > 0 {
			<-at
		}
		first, second, third := <-at, <-at, <-at
		if gap1 := second - first; gap1 != catalogInitialRetryDelay {
			t.Fatalf("first retry gap after on-demand success = %s, want %s (attempts at %s, %s)", gap1, catalogInitialRetryDelay, first, second)
		}
		if gap2 := third - second; gap2 != 2*catalogInitialRetryDelay {
			t.Fatalf("second retry gap = %s, want %s (attempts at %s, %s)", gap2, 2*catalogInitialRetryDelay, second, third)
		}
	})
}

func TestCatalogRetryBoundsLongOutageRecovery(t *testing.T) {
	for _, outageEnd := range []time.Duration{
		63 * time.Second,
		60 * time.Minute,
		130 * time.Minute,
		179 * time.Minute,
		5 * time.Hour,
	} {
		t.Run(outageEnd.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				published := make(chan time.Duration, 1)
				u := &catalogUpdater{
					fetch: func(context.Context, string) ([]byte, error) {
						if time.Since(start) < outageEnd {
							return nil, errCatalogUnavailable
						}
						return []byte("ok"), nil
					},
					publish: func([]byte) ([]string, error) {
						select {
						case published <- time.Since(start):
						default:
						}
						return nil, nil
					},
				}
				u.configure(t.Context(), "remote")
				recoveredAt := <-published
				if lag := recoveredAt - outageEnd; lag < 0 || lag > catalogMaxRetryDelay {
					t.Fatalf("outage ended at %s, recovered at %s (lag %s > %s)", outageEnd, recoveredAt, lag, catalogMaxRetryDelay)
				}
			})
		})
	}
}
