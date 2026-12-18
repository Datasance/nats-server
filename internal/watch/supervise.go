package watch

import (
	"context"
	"errors"
	"log"
	"os"
	"time"
)

// Timings of Supervise; tests shorten them.
var (
	pollInterval = 2 * time.Second
	minBackoff   = time.Second
	maxBackoff   = 30 * time.Second
	// stableAfter is how long a watcher must run before its backoff starts over.
	stableAfter = time.Minute
)

// Supervise keeps a watcher running until ctx is canceled. It waits until path exists,
// then runs run. When run returns (the path was removed, or the watcher failed), it
// logs why and starts run again, waiting longer after each quick failure (up to 30s).
// Events can be lost while no watcher runs, so onResync is called each time a watcher
// starts after a gap: when path appeared after the wrapper started, and after each
// restart of the watcher.
func Supervise(ctx context.Context, name, path string, run func(ctx context.Context) error, onResync func()) {
	backoff := minBackoff
	first := true
	waited := false
	for {
		for !exists(path) {
			if !waited {
				log.Printf("Watch %s: waiting for %s", name, path)
			}
			waited = true
			if !sleep(ctx, pollInterval) {
				return
			}
		}
		if waited {
			log.Printf("Watch %s: watching %s", name, path)
		}
		if !first || waited {
			onResync()
		}
		first, waited = false, false
		started := time.Now()
		err := run(ctx)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) >= stableAfter {
			backoff = minBackoff
		}
		if errors.Is(err, ErrGone) {
			log.Printf("Watch %s: %s is gone, watching again when it is back", name, path)
		} else {
			log.Printf("ERROR: Watch %s: watcher stopped (%v), starting it again in %s", name, err, backoff)
		}
		if !sleep(ctx, backoff) {
			return
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// sleep waits for d and reports false when ctx ended first.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
