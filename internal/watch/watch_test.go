package watch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFileExists(t *testing.T) {
	dir := t.TempDir()
	filePath := filepath.Join(dir, "config.conf")
	if FileExists(filePath) {
		t.Fatal("FileExists() = true for missing file")
	}
	if err := os.WriteFile(filePath, []byte("conf"), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if !FileExists(filePath) {
		t.Fatal("FileExists() = false for existing file")
	}
	if err := os.Mkdir(filepath.Join(dir, "subdir"), 0o755); err != nil {
		t.Fatalf("mkdir subdir: %v", err)
	}
	if FileExists(filepath.Join(dir, "subdir")) {
		t.Fatal("FileExists() = true for directory")
	}
}

func TestDir_missingBasePathIsGone(t *testing.T) {
	err := Dir(context.Background(), filepath.Join(t.TempDir(), "missing"), 10*time.Millisecond, func() {})
	if !errors.Is(err, ErrGone) {
		t.Fatalf("Dir on a missing path = %v, want ErrGone", err)
	}
}

func TestConfigFile_missingParentIsGone(t *testing.T) {
	err := ConfigFile(context.Background(), filepath.Join(t.TempDir(), "missing", "server.conf"), 10*time.Millisecond, func() {})
	if !errors.Is(err, ErrGone) {
		t.Fatalf("ConfigFile on a missing dir = %v, want ErrGone", err)
	}
}

func TestDir_returnsWhenBaseRemoved(t *testing.T) {
	base := filepath.Join(t.TempDir(), "jwt")
	mustDo(t, os.Mkdir(base, 0o755))
	done := make(chan error, 1)
	go func() { done <- Dir(context.Background(), base, 10*time.Millisecond, func() {}) }()
	time.Sleep(50 * time.Millisecond)
	mustDo(t, os.RemoveAll(base))
	select {
	case err := <-done:
		if !errors.Is(err, ErrGone) {
			t.Fatalf("Dir = %v, want ErrGone", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Dir did not return after its directory was removed")
	}
}

func TestDir_cancelReturnsNil(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Dir(ctx, t.TempDir(), 10*time.Millisecond, func() {}) }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Dir = %v after cancel, want nil", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Dir did not return after cancel")
	}
}

// fastSupervise shortens the supervisor timings for one test.
func fastSupervise(t *testing.T) {
	t.Helper()
	p, mn, mx := pollInterval, minBackoff, maxBackoff
	pollInterval, minBackoff, maxBackoff = 10*time.Millisecond, 10*time.Millisecond, 40*time.Millisecond
	t.Cleanup(func() { pollInterval, minBackoff, maxBackoff = p, mn, mx })
}

func TestSupervise_waitsForPathAndRecoversFromRecreate(t *testing.T) {
	fastSupervise(t)
	base := filepath.Join(t.TempDir(), "jwt")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reloads := make(chan struct{}, 16)
	resyncs := make(chan struct{}, 16)
	done := make(chan struct{})
	go func() {
		Supervise(ctx, "jwt", base, func(ctx context.Context) error {
			return Dir(ctx, base, 10*time.Millisecond, func() { reloads <- struct{}{} })
		}, func() { resyncs <- struct{}{} })
		close(done)
	}()
	wait := func(ch chan struct{}, what string) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(3 * time.Second):
			t.Fatalf("no %s", what)
		}
	}
	// The path appears after start: the supervisor starts watching and resyncs.
	time.Sleep(30 * time.Millisecond)
	mustDo(t, os.Mkdir(base, 0o755))
	wait(resyncs, "resync after the path appeared")
	time.Sleep(30 * time.Millisecond)
	mustDo(t, os.WriteFile(filepath.Join(base, "a.jwt"), []byte("x"), 0o600))
	wait(reloads, "reload for a file in the new dir")

	// The directory is recreated: the old watcher is blind, the supervisor watches again.
	mustDo(t, os.RemoveAll(base))
	time.Sleep(30 * time.Millisecond)
	mustDo(t, os.Mkdir(base, 0o755))
	wait(resyncs, "resync after the dir was recreated")
	for len(reloads) > 0 {
		<-reloads
	}
	time.Sleep(30 * time.Millisecond)
	mustDo(t, os.WriteFile(filepath.Join(base, "b.jwt"), []byte("y"), 0o600))
	wait(reloads, "reload after the dir was recreated")

	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Supervise did not return after cancel")
	}
}

func TestSupervise_restartsFailedWatcher(t *testing.T) {
	fastSupervise(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runs := make(chan struct{}, 8)
	resyncs := 0
	done := make(chan struct{})
	go func() {
		Supervise(ctx, "tls", t.TempDir(), func(ctx context.Context) error {
			runs <- struct{}{}
			return errors.New("inotify overflow")
		}, func() { resyncs++ })
		close(done)
	}()
	for i := 0; i < 3; i++ {
		select {
		case <-runs:
		case <-time.After(2 * time.Second):
			t.Fatalf("watcher started %d times, want 3", i)
		}
	}
	cancel()
	<-done
	if resyncs < 2 {
		t.Fatalf("resyncs = %d, want one per restart", resyncs)
	}
}

// mustDo fails the test when a filesystem step returns an error.
func mustDo(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// newConfigMapVolume lays out a folder the way the kubelet writes a ConfigMap
// volume: a timestamped folder, a ..data link to it and server.conf linked
// through ..data.
func newConfigMapVolume(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	mustDo(t, os.Mkdir(filepath.Join(dir, "..v1"), 0o755))
	mustDo(t, os.WriteFile(filepath.Join(dir, "..v1", "server.conf"), []byte("port: 4222\n"), 0o644))
	mustDo(t, os.Symlink("..v1", filepath.Join(dir, "..data")))
	mustDo(t, os.Symlink(filepath.Join("..data", "server.conf"), filepath.Join(dir, "server.conf")))
	return dir
}

// startConfigWatcher runs ConfigFile on configPath and returns a channel that
// receives one value per reload.
func startConfigWatcher(t *testing.T, configPath string) <-chan struct{} {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	reloads := make(chan struct{}, 8)
	go func() { _ = ConfigFile(ctx, configPath, 20*time.Millisecond, func() { reloads <- struct{}{} }) }()
	time.Sleep(100 * time.Millisecond) // let the watcher register
	return reloads
}

func TestConfigFile_reloadsOnConfigMapUpdate(t *testing.T) {
	dir := newConfigMapVolume(t)
	reloads := startConfigWatcher(t, filepath.Join(dir, "server.conf"))

	// The kubelet's atomic update: new folder, new ..data_tmp link, rename over ..data.
	mustDo(t, os.Mkdir(filepath.Join(dir, "..v2"), 0o755))
	mustDo(t, os.WriteFile(filepath.Join(dir, "..v2", "server.conf"), []byte("port: 4223\n"), 0o644))
	mustDo(t, os.Symlink("..v2", filepath.Join(dir, "..data_tmp")))
	mustDo(t, os.Rename(filepath.Join(dir, "..data_tmp"), filepath.Join(dir, "..data")))
	mustDo(t, os.RemoveAll(filepath.Join(dir, "..v1")))

	select {
	case <-reloads:
	case <-time.After(2 * time.Second):
		t.Fatal("ConfigFile did not reload after the ConfigMap ..data swap")
	}
}

func TestConfigFile_reloadsOnDirectWrite(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.conf")
	mustDo(t, os.WriteFile(configPath, []byte("port: 4222\n"), 0o644))
	reloads := startConfigWatcher(t, configPath)

	mustDo(t, os.WriteFile(configPath, []byte("port: 4223\n"), 0o644))

	select {
	case <-reloads:
	case <-time.After(2 * time.Second):
		t.Fatal("ConfigFile did not reload after a write to the config file")
	}
}

func TestConfigFile_ignoresOtherFiles(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "server.conf")
	mustDo(t, os.WriteFile(configPath, []byte("port: 4222\n"), 0o644))
	reloads := startConfigWatcher(t, configPath)

	mustDo(t, os.WriteFile(filepath.Join(dir, "other.conf"), []byte("x"), 0o644))
	mustDo(t, os.Mkdir(filepath.Join(dir, "sub"), 0o755))
	mustDo(t, os.WriteFile(filepath.Join(dir, "sub", "..data"), []byte("x"), 0o644))

	select {
	case <-reloads:
		t.Fatal("ConfigFile reloaded for a file that is not the config file")
	case <-time.After(300 * time.Millisecond):
	}
}
