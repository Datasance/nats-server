package watch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

const defaultDebounce = 500 * time.Millisecond

// ErrGone means the watched path was removed or renamed.
var ErrGone = errors.New("watched path is gone")

var errClosed = errors.New("watcher closed")

// ConfigFile watches the config file at configPath for changes. On write/create
// (after debounce), it calls onReload. Runs until ctx is canceled.
// It also reloads when a Kubernetes ConfigMap volume swaps its ..data link.
// It watches the parent directory of configPath and returns nil when ctx is canceled,
// ErrGone when that directory is removed or renamed, and any other error that stops the
// watch. Run it under Supervise to start it again.
func ConfigFile(ctx context.Context, configPath string, debounce time.Duration, onReload func()) error {
	if debounce <= 0 {
		debounce = defaultDebounce
	}
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return fmt.Errorf("create watcher: %w", err)
	}
	defer watcher.Close()

	dir := filepath.Clean(filepath.Dir(configPath))
	if err := watcher.Add(dir); err != nil {
		if os.IsNotExist(err) {
			return ErrGone
		}
		return fmt.Errorf("watch %s: %w", dir, err)
	}

	var debounceTimer *time.Timer
	var debounceMu sync.Mutex
	scheduleReload := func() {
		debounceMu.Lock()
		if debounceTimer != nil {
			debounceTimer.Stop()
		}
		debounceTimer = time.AfterFunc(debounce, func() {
			onReload()
		})
		debounceMu.Unlock()
	}

	for {
		select {
		case <-ctx.Done():
			return nil
		case event, ok := <-watcher.Events:
			if !ok {
				return errClosed
			}
			if filepath.Clean(event.Name) == dir && event.Op&(fsnotify.Remove|fsnotify.Rename) != 0 {
				return ErrGone
			}
			if !isConfigEvent(event, configPath) {
				continue
			}
			if event.Op&(fsnotify.Create|fsnotify.Write) != 0 {
				scheduleReload()
			}
		case err, ok := <-watcher.Errors:
			if !ok {
				return errClosed
			}
			return err
		}
	}
}

// kubernetesDataLink is the symlink that a Kubernetes ConfigMap or Secret volume
// swaps on every update. The files in the volume are links through it, so their
// own paths see no event when the content changes.
const kubernetesDataLink = "..data"

// isConfigEvent reports whether event changes the config file at configPath:
// either the file itself, or the ..data link of a ConfigMap volume in its folder.
func isConfigEvent(event fsnotify.Event, configPath string) bool {
	name := filepath.Clean(event.Name)
	configPath = filepath.Clean(configPath)
	if name == configPath {
		return true
	}
	return filepath.Dir(name) == filepath.Dir(configPath) && filepath.Base(name) == kubernetesDataLink
}

// FileExists returns true if path exists and is a regular file (or symlink to file).
func FileExists(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return !info.IsDir()
}
