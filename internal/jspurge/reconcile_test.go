package jspurge

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

type fakeServer struct {
	held    map[string]struct{}
	listErr error
	purged  []string
}

func (f *fakeServer) accounts(context.Context) (map[string]struct{}, error) {
	return f.held, f.listErr
}

func (f *fakeServer) purge(_ context.Context, account string) error {
	f.purged = append(f.purged, account)
	return nil
}

// newReconcileDirs makes a store with JetStream data for jsAccounts and a JWT dir with files for jwtAccounts.
func newReconcileDirs(t *testing.T, jsAccounts, jwtAccounts []string) (storeDir, jwtDir string) {
	t.Helper()
	storeDir, jwtDir = t.TempDir(), t.TempDir()
	for _, a := range jsAccounts {
		if err := os.MkdirAll(filepath.Join(storeDir, "jetstream", a), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	for _, a := range jwtAccounts {
		if err := os.WriteFile(filepath.Join(jwtDir, a+".jwt"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return storeDir, jwtDir
}

func newReconciler(storeDir, jwtDir string, grace time.Duration, srv *fakeServer, now *time.Time) *Reconciler {
	return &Reconciler{
		StoreDir: func() string { return storeDir }, JWTDir: jwtDir, Enabled: true, Grace: grace,
		ServerAccounts: srv.accounts, Purge: srv.purge,
		Now: func() time.Time { return *now },
	}
}

func TestReconciler_purgesAfterGraceOnly(t *testing.T) {
	storeDir, jwtDir := newReconcileDirs(t, []string{"A", "B"}, []string{"A"})
	srv := &fakeServer{held: map[string]struct{}{"A": {}}}
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	r := newReconciler(storeDir, jwtDir, time.Hour, srv, &now)

	r.Run(context.Background(), false)
	if len(srv.purged) != 0 {
		t.Fatalf("first run purged %v, want nothing inside the grace period", srv.purged)
	}
	now = now.Add(time.Hour)
	r.Run(context.Background(), true)
	if !reflect.DeepEqual(srv.purged, []string{"B"}) {
		t.Fatalf("purged %v after the grace period, want [B]", srv.purged)
	}
}

func TestReconciler_accountBackInsideGraceIsKept(t *testing.T) {
	storeDir, jwtDir := newReconcileDirs(t, []string{"B"}, nil)
	srv := &fakeServer{}
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	r := newReconciler(storeDir, jwtDir, time.Hour, srv, &now)

	r.Run(context.Background(), false)
	// The JWT comes back, for example after a Controller rollback.
	if err := os.WriteFile(filepath.Join(jwtDir, "B.jwt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	now = now.Add(30 * time.Minute)
	r.Run(context.Background(), false)
	if err := os.Remove(filepath.Join(jwtDir, "B.jwt")); err != nil {
		t.Fatal(err)
	}
	now = now.Add(45 * time.Minute)
	r.Run(context.Background(), false)
	if len(srv.purged) != 0 {
		t.Fatalf("purged %v, want nothing: the grace period started again when B went missing again", srv.purged)
	}
}

func TestReconciler_neverPurgesWhatTheServerHolds(t *testing.T) {
	// The JWT dir the wrapper reads is empty (for example a wrong NATS_JWT_DIR), but the server holds B.
	storeDir, jwtDir := newReconcileDirs(t, []string{"B"}, nil)
	srv := &fakeServer{held: map[string]struct{}{"B": {}}}
	now := time.Now()
	r := newReconciler(storeDir, jwtDir, 0, srv, &now)

	r.Run(context.Background(), false)
	if len(srv.purged) != 0 {
		t.Fatalf("purged %v, want nothing while the server holds the account", srv.purged)
	}
}

func TestReconciler_noServerAnswerNoPurge(t *testing.T) {
	storeDir, jwtDir := newReconcileDirs(t, []string{"B"}, nil)
	srv := &fakeServer{listErr: errors.New("nats: timeout")}
	now := time.Now()
	r := newReconciler(storeDir, jwtDir, 0, srv, &now)

	r.Run(context.Background(), false)
	if len(srv.purged) != 0 {
		t.Fatalf("purged %v, want nothing without an answer from the server", srv.purged)
	}
}

func TestReconciler_graceZeroPurgesAtOnce(t *testing.T) {
	storeDir, jwtDir := newReconcileDirs(t, []string{"B"}, nil)
	srv := &fakeServer{}
	now := time.Now()
	r := newReconciler(storeDir, jwtDir, 0, srv, &now)

	r.Run(context.Background(), false)
	if !reflect.DeepEqual(srv.purged, []string{"B"}) {
		t.Fatalf("purged %v, want [B] at once with grace 0", srv.purged)
	}
	if _, err := os.Stat(filepath.Join(storeDir, PendingFileName)); !os.IsNotExist(err) {
		t.Fatalf("state file written with grace 0: %v", err)
	}
}

func TestReconciler_disabledNeverPurges(t *testing.T) {
	storeDir, jwtDir := newReconcileDirs(t, []string{"B"}, nil)
	srv := &fakeServer{}
	now := time.Now()
	r := newReconciler(storeDir, jwtDir, 0, srv, &now)
	r.Enabled = false

	r.Run(context.Background(), false)
	if len(srv.purged) != 0 {
		t.Fatalf("purged %v with the purge off", srv.purged)
	}
}

func TestReconciler_corruptStateNoPurge(t *testing.T) {
	storeDir, jwtDir := newReconcileDirs(t, []string{"B"}, nil)
	if err := os.WriteFile(filepath.Join(storeDir, PendingFileName), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := &fakeServer{}
	now := time.Now()
	r := newReconciler(storeDir, jwtDir, time.Nanosecond, srv, &now)

	r.Run(context.Background(), false)
	if len(srv.purged) != 0 {
		t.Fatalf("purged %v with an unreadable state file", srv.purged)
	}
}

// A clustered nats-server keeps the directory of a purged account that had no streams.
func TestReconciler_removesTheEmptyDirectoryAfterThePurge(t *testing.T) {
	storeDir, jwtDir := newReconcileDirs(t, []string{"A", "B", "C"}, []string{"A"})
	streams := func(acc string) string { return filepath.Join(storeDir, "jetstream", acc, "streams") }
	for _, dir := range []string{streams("A"), streams("B"), filepath.Join(streams("C"), "S", "msgs")} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(streams("C"), "S", "meta.inf")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := &fakeServer{held: map[string]struct{}{"A": {}}}
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	r := newReconciler(storeDir, jwtDir, time.Hour, srv, &now)
	exists := func(p string) bool { _, err := os.Stat(p); return err == nil }
	run := func(wantPurged ...string) {
		t.Helper()
		srv.purged = nil
		r.Run(context.Background(), true)
		if !reflect.DeepEqual(srv.purged, wantPurged) {
			t.Fatalf("purged %v, want %v", srv.purged, wantPurged)
		}
	}

	run()
	if !exists(streams("B")) {
		t.Fatal("removed a directory inside the grace period")
	}
	now = now.Add(time.Hour)
	run("B", "C")
	if exists(filepath.Dir(streams("B"))) || !exists(file) || !exists(streams("A")) {
		t.Fatal("want only the empty directory of B removed")
	}
	// The server has finished deleting the stream of C.
	if err := os.RemoveAll(filepath.Join(streams("C"), "S")); err != nil {
		t.Fatal(err)
	}
	now = now.Add(10 * time.Minute)
	run("C")
	now = now.Add(10 * time.Minute)
	run()
	if exists(filepath.Dir(streams("C"))) {
		t.Fatal("the empty directory of C is still there")
	}
}
