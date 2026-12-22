package jsstore

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

func state(mode, domain string) State { return State{Mode: mode, Domain: &domain} }

// addData adds an account named content with one stream to the JetStream store.
func addData(t *testing.T, dir, content string) {
	t.Helper()
	p := filepath.Join(dir, "jetstream", content, "streams", "S")
	if err := os.MkdirAll(p, 0o750); err != nil {
		t.Fatal(err)
	}
}

func prepare(t *testing.T, dir string, s State, now time.Time) Result {
	t.Helper()
	res, err := Prepare(dir, s, now)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func has(path ...string) bool {
	_, err := os.Stat(filepath.Join(path...))
	return err == nil
}

func TestPrepare_firstStartAdoptsTheStore(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data") // not there yet
	if res := prepare(t, dir, state("leaf", "edge-1"), t0); res.MovedTo != "" {
		t.Fatalf("moved an empty store: %+v", res)
	}
	addData(t, dir, "A")
	if res := prepare(t, dir, state("leaf", "edge-1"), t0); res.MovedTo != "" || !has(dir, "jetstream", "A") {
		t.Fatalf("same state moved the store: %+v", res)
	}
}

func TestPrepare_existingStoreWithoutMarkerIsKept(t *testing.T) {
	dir := t.TempDir()
	addData(t, dir, "A")
	if res := prepare(t, dir, state("server", "iofog"), t0); res.MovedTo != "" || !has(dir, "jetstream", "A") {
		t.Fatalf("a store with no marker was moved: %+v", res)
	}
}

func TestPrepare_movesAsideAndKeepsOnlyTheLatest(t *testing.T) {
	dir := t.TempDir()
	prepare(t, dir, state("leaf", "edge-1"), t0)
	addData(t, dir, "A")

	first := prepare(t, dir, state("server", "iofog"), t0)
	want := filepath.Join(dir, "jetstream.prev-leaf-20261222-100000")
	if first.MovedTo != want || !has(want, "A") || has(dir, "jetstream") || len(first.Stale) != 0 {
		t.Fatalf("mode change: %+v, want the store in %s", first, want)
	}
	addData(t, dir, "B")
	// The clock went back; the latest copy is still the one moved last.
	second := prepare(t, dir, state("server", "other"), t0.Add(-time.Hour))
	if !has(second.MovedTo, "B") || len(second.Stale) != 1 || second.Stale[0] != first.MovedTo {
		t.Fatalf("domain change: %+v, want B moved and %s stale", second, first.MovedTo)
	}
	// Not deleted by the caller: listed again at the next start.
	third := prepare(t, dir, state("server", "other"), t0)
	if third.MovedTo != "" || len(third.Stale) != 1 || third.Stale[0] != first.MovedTo {
		t.Fatalf("next start: %+v, want only %s stale", third, first.MovedTo)
	}
}

func TestPrepare_emptyStoreIsNotMoved(t *testing.T) {
	dir := t.TempDir()
	prepare(t, dir, state("leaf", "edge-1"), t0)
	if res := prepare(t, dir, state("server", "iofog"), t0); res.MovedTo != "" {
		t.Fatalf("%+v, want nothing moved", res)
	}
	addData(t, dir, "A")
	if res := prepare(t, dir, state("server", "iofog"), t0); res.MovedTo != "" {
		t.Fatalf("%+v, want the new state recorded by the start before", res)
	}
}

func TestPrepare_unknownDomainIsNoChange(t *testing.T) {
	dir := t.TempDir()
	prepare(t, dir, state("server", "iofog"), t0)
	addData(t, dir, "A")
	if res := prepare(t, dir, State{Mode: "server"}, t0); res.MovedTo != "" {
		t.Fatalf("unknown domain moved the store: %+v", res)
	}
	// The known domain is still on record.
	if res := prepare(t, dir, state("server", "other"), t0); res.MovedTo == "" {
		t.Fatal("a domain change after an unreadable domain was missed")
	}
}

func TestPrepare_errorsKeepTheStore(t *testing.T) {
	t.Run("corrupt marker", func(t *testing.T) {
		dir := t.TempDir()
		addData(t, dir, "A")
		if err := os.WriteFile(filepath.Join(dir, MarkerFileName), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Prepare(dir, state("leaf", "x"), t0); err == nil || !has(dir, "jetstream", "A") {
			t.Fatalf("err = %v, want an error and the store in place", err)
		}
	})
	t.Run("copy name taken", func(t *testing.T) {
		dir := t.TempDir()
		prepare(t, dir, state("leaf", "x"), t0)
		addData(t, dir, "A")
		if err := os.Mkdir(filepath.Join(dir, "jetstream.prev-leaf-20261222-100000"), 0o750); err != nil {
			t.Fatal(err)
		}
		if _, err := Prepare(dir, state("server", "x"), t0); err == nil || !has(dir, "jetstream", "A") {
			t.Fatalf("err = %v, want an error and the store in place", err)
		}
		// The change is still pending: a later start moves the store.
		if res := prepare(t, dir, state("server", "x"), t0.Add(time.Second)); !has(res.MovedTo, "A") {
			t.Fatalf("%+v, want the store moved", res)
		}
	})
}

// A role change that arrives as a new config first and a new mode after: the store made in
// between has only cluster state and must not push out the copy with the streams.
func TestPrepare_changeInTwoStepsKeepsTheData(t *testing.T) {
	dir := t.TempDir()
	prepare(t, dir, state("leaf", "edge-1"), t0)
	addData(t, dir, "A")
	first := prepare(t, dir, state("leaf", "iofog"), t0)
	if err := os.MkdirAll(filepath.Join(dir, "jetstream", "$SYS", "_js_", "_meta_"), 0o750); err != nil {
		t.Fatal(err)
	}
	second := prepare(t, dir, state("server", "iofog"), t0.Add(time.Minute))
	if !second.Discarded || second.MovedTo != "" || has(dir, "jetstream") {
		t.Fatalf("second step: %+v, want the store in between discarded", second)
	}
	if len(second.Stale) != 1 || second.Stale[0] == first.MovedTo {
		t.Fatalf("stale = %v, want only the discarded store, not %s", second.Stale, first.MovedTo)
	}
}

// A crash after the store was renamed and before the marker has the new state.
func TestPrepare_crashAfterRenameKeepsTheCopy(t *testing.T) {
	dir := t.TempDir()
	prepare(t, dir, state("leaf", "a"), t0)
	addData(t, dir, "A")
	older := prepare(t, dir, state("leaf", "b"), t0)
	addData(t, dir, "B")

	const name = "jetstream.prev-leaf-20261222-110000"
	b := "b"
	if err := writeMarker(filepath.Join(dir, MarkerFileName), marker{State: State{Mode: "leaf", Domain: &b}, Previous: name}); err != nil {
		t.Fatal(err)
	}
	// A crash even before the rename: the older copy is the only one and stays.
	if res := prepare(t, dir, state("leaf", "b"), t0); len(res.Stale) != 0 {
		t.Fatalf("stale = %v, want none while the named copy is missing", res.Stale)
	}
	if err := os.Rename(filepath.Join(dir, "jetstream"), filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
	res := prepare(t, dir, state("leaf", "c"), t0.Add(2*time.Hour))
	if len(res.Stale) != 1 || res.Stale[0] != older.MovedTo || !has(dir, name, "B") {
		t.Fatalf("%+v, want %s kept and only %s stale", res, name, older.MovedTo)
	}
}
