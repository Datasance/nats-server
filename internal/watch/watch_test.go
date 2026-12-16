package watch

import (
	"context"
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

func TestDir_missingBasePathReturns(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		Dir(ctx, filepath.Join(t.TempDir(), "missing"), 10*time.Millisecond, func() {})
		close(done)
	}()

	time.Sleep(20 * time.Millisecond)
	cancel()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Dir did not return after cancel")
	}
}

func TestConfigFile_missingParentReturns(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	configPath := filepath.Join(t.TempDir(), "missing", "server.conf")
	go func() {
		ConfigFile(ctx, configPath, 10*time.Millisecond, func() {})
		close(done)
	}()

	time.Sleep(20 * time.Millisecond)
	cancel()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("ConfigFile did not return after cancel")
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
	go ConfigFile(ctx, configPath, 20*time.Millisecond, func() { reloads <- struct{}{} })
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
