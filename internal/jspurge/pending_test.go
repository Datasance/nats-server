package jspurge

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestPending_purgesOnlyAfterGrace(t *testing.T) {
	p := &Pending{Path: filepath.Join(t.TempDir(), PendingFileName), Grace: time.Hour}
	t0 := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

	obs, err := p.Observe([]string{"B", "A"}, t0)
	if err != nil || len(obs.Due) != 0 || obs.Waiting != 2 || !reflect.DeepEqual(obs.New, []string{"A", "B"}) {
		t.Fatalf("first sight: %+v err=%v, want none due, A and B new and waiting", obs, err)
	}
	obs, _ = p.Observe([]string{"A", "B"}, t0.Add(59*time.Minute))
	if len(obs.Due) != 0 || len(obs.New) != 0 || obs.Waiting != 2 {
		t.Fatalf("inside grace: %+v, want none due or new, 2 waiting", obs)
	}
	obs, _ = p.Observe([]string{"B", "A"}, t0.Add(time.Hour))
	if !reflect.DeepEqual(obs.Due, []string{"A", "B"}) || obs.Waiting != 0 {
		t.Fatalf("after grace: %+v, want [A B] due", obs)
	}
}

func TestPending_accountThatComesBackIsForgotten(t *testing.T) {
	p := &Pending{Path: filepath.Join(t.TempDir(), PendingFileName), Grace: time.Hour}
	t0 := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	mustObserve(t, p, []string{"A"}, t0)
	// A is back in the resolver, then missing again: the grace period starts again.
	mustObserve(t, p, nil, t0.Add(30*time.Minute))
	obs, _ := p.Observe([]string{"A"}, t0.Add(90*time.Minute))
	if len(obs.Due) != 0 || obs.Waiting != 1 {
		t.Fatalf("%+v, want A waiting again", obs)
	}
	if _, err := os.Stat(p.Path); err != nil {
		t.Fatalf("state file missing: %v", err)
	}
}

func TestPending_survivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), PendingFileName)
	t0 := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	mustObserve(t, &Pending{Path: path, Grace: time.Hour}, []string{"A"}, t0)
	obs, err := (&Pending{Path: path, Grace: time.Hour}).Observe([]string{"A"}, t0.Add(2*time.Hour))
	if err != nil || !reflect.DeepEqual(obs.Due, []string{"A"}) {
		t.Fatalf("%+v err=%v, want [A] due from the saved first-seen time", obs, err)
	}
}

func TestPending_emptyStateRemovesFile(t *testing.T) {
	p := &Pending{Path: filepath.Join(t.TempDir(), PendingFileName), Grace: time.Hour}
	t0 := time.Now()
	mustObserve(t, p, []string{"A"}, t0)
	if _, err := p.Observe(nil, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p.Path); !os.IsNotExist(err) {
		t.Fatalf("state file still there with no missing account: %v", err)
	}
}

func TestPending_corruptFileIsAnError(t *testing.T) {
	path := filepath.Join(t.TempDir(), PendingFileName)
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := (&Pending{Path: path, Grace: time.Hour}).Observe([]string{"A"}, time.Now()); err == nil {
		t.Fatal("Observe() with a corrupt state file = nil error, want an error so nothing is purged")
	}
}

func mustObserve(t *testing.T, p *Pending, missing []string, now time.Time) {
	t.Helper()
	if _, err := p.Observe(missing, now); err != nil {
		t.Fatal(err)
	}
}

func TestPending_clockJumpDoesNotShortenGrace(t *testing.T) {
	p := &Pending{Path: filepath.Join(t.TempDir(), PendingFileName), Grace: time.Hour, MaxStep: 20 * time.Minute}
	// Booted with a stale clock, then NTP moves it forward by years.
	stale := time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)
	mustObserve(t, p, []string{"A"}, stale)
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	obs, err := p.Observe([]string{"A"}, now)
	if err != nil || len(obs.Due) != 0 {
		t.Fatalf("after a clock jump: %+v err=%v, want A still waiting", obs, err)
	}
	// The clock moves back: no time is added, and nothing breaks.
	obs, _ = p.Observe([]string{"A"}, now.Add(-time.Hour))
	if len(obs.Due) != 0 {
		t.Fatalf("after the clock moved back: %+v, want A still waiting", obs)
	}
	// Two more regular checks reach the hour: 20m (jump) + 0 + 20m + 20m.
	mustObserve(t, p, []string{"A"}, now.Add(-40*time.Minute))
	obs, _ = p.Observe([]string{"A"}, now.Add(-20*time.Minute))
	if !reflect.DeepEqual(obs.Due, []string{"A"}) {
		t.Fatalf("after 1h of counted time: %+v, want A due", obs)
	}
}
