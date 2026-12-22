package watchdog

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eclipse-iofog/nats-server/internal/natsclient"
)

// fakeProber returns the errors in results in order, then nil.
type fakeProber struct {
	mu      sync.Mutex
	results []error
	calls   int
}

func (f *fakeProber) Probe(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if len(f.results) == 0 {
		return nil
	}
	err := f.results[0]
	f.results = f.results[1:]
	return err
}

func (f *fakeProber) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

var errStall = errors.New("timeout")

func runFor(t *testing.T, p Prober, ready func() bool, d time.Duration) (stalls int32) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	var n atomic.Int32
	Run(ctx, Config{Interval: 5 * time.Millisecond, Timeout: time.Second, Failures: 3}, p, ready,
		func(error) { n.Add(1) })
	return n.Load()
}

func always() bool { return true }

func TestRun_reportsStallAfterFailuresInARow(t *testing.T) {
	p := &fakeProber{results: []error{nil, errStall, errStall, errStall}}
	if got := runFor(t, p, always, 200*time.Millisecond); got != 1 {
		t.Fatalf("stalls = %d, want 1", got)
	}
}

func TestRun_successResetsCount(t *testing.T) {
	p := &fakeProber{results: []error{nil, errStall, errStall, nil, errStall, errStall, nil}}
	if got := runFor(t, p, always, 200*time.Millisecond); got != 0 {
		t.Fatalf("stalls = %d, want 0", got)
	}
}

func TestRun_rearmsAfterAStall(t *testing.T) {
	// After a stall the watchdog needs a passing probe again before it counts failures.
	p := &fakeProber{results: []error{nil, errStall, errStall, errStall, errStall, errStall, errStall, nil, errStall, errStall, errStall}}
	if got := runFor(t, p, always, 300*time.Millisecond); got != 2 {
		t.Fatalf("stalls = %d, want 2", got)
	}
}

func TestRun_neverArmedNeverStalls(t *testing.T) {
	// A probe that never passes (wrong credentials, wrong URL) must not restart a healthy server.
	results := make([]error, 30)
	for i := range results {
		results[i] = errStall
	}
	p := &fakeProber{results: results}
	if got := runFor(t, p, always, 150*time.Millisecond); got != 0 {
		t.Fatalf("stalls = %d, want 0", got)
	}
}

func TestRun_skipsProbesWhileNotReady(t *testing.T) {
	p := &fakeProber{results: []error{errStall, errStall, errStall}}
	if got := runFor(t, p, func() bool { return false }, 100*time.Millisecond); got != 0 {
		t.Fatalf("stalls = %d, want 0", got)
	}
	if c := p.callCount(); c != 0 {
		t.Fatalf("probes = %d, want 0 while not ready", c)
	}
}

func TestRun_notReadyResetsCount(t *testing.T) {
	// Armed, two failures, then the server restarts (not ready once), then a pass and two more failures: no stall.
	p := &fakeProber{results: []error{nil, errStall, errStall, nil, errStall, errStall}}
	var ticks atomic.Int32
	ready := func() bool { return ticks.Add(1) != 4 }
	if got := runFor(t, p, ready, 200*time.Millisecond); got != 0 {
		t.Fatalf("stalls = %d, want 0", got)
	}
}

func TestNATSProber_failsWithoutServer(t *testing.T) {
	p := &NATSProber{Server: natsclient.Config{URL: "nats://127.0.0.1:1"}}
	defer p.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := p.Probe(ctx); err == nil {
		t.Fatal("Probe() = nil with no server, want an error")
	}
}

func TestRestartLimiter(t *testing.T) {
	l := &RestartLimiter{Max: 3, Window: 30 * time.Minute}
	t0 := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		if !l.Allow(t0.Add(time.Duration(i*10) * time.Minute)) {
			t.Fatalf("restart %d refused, want allowed", i+1)
		}
	}
	if l.Allow(t0.Add(25 * time.Minute)) {
		t.Fatal("4th restart within 30 minutes allowed, want refused")
	}
	// 31 minutes after the first restart, one slot is free again.
	if !l.Allow(t0.Add(31 * time.Minute)) {
		t.Fatal("restart after the window refused, want allowed")
	}
	if l.Allow(t0.Add(32 * time.Minute)) {
		t.Fatal("restart with a full window allowed, want refused")
	}
}

func TestRestartLimiter_noLimit(t *testing.T) {
	l := &RestartLimiter{}
	for i := 0; i < 100; i++ {
		if !l.Allow(time.Now()) {
			t.Fatal("Max 0 refused a restart, want no limit")
		}
	}
}
