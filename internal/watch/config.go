package watch

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

const defaultDebounce = 500 * time.Millisecond

// ConfigFile watches the config file at configPath for changes. On write/create
// (after debounce), it calls onReload. Runs until ctx is canceled.
// It also reloads when a Kubernetes ConfigMap volume swaps its ..data link.
// The parent directory of configPath must exist (e.g. volume-mounted).
func ConfigFile(ctx context.Context, configPath string, debounce time.Duration, onReload func()) {
	if debounce <= 0 {
		debounce = defaultDebounce
	}
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		log.Printf("ERROR: Failed to create fsnotify watcher for config file: %v", err)
		return
	}
	defer watcher.Close()

	dir := filepath.Dir(configPath)
	if err := watcher.Add(dir); err != nil {
		log.Printf("ERROR: Failed to add watch on %s: %v", dir, err)
		return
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
			return
		case event, ok := <-watcher.Events:
			if !ok {
				return
			}
			if !isConfigEvent(event, configPath) {
				continue
			}
			if event.Op&(fsnotify.Create|fsnotify.Write) != 0 {
				scheduleReload()
			}
		case err, ok := <-watcher.Errors:
			if !ok {
				return
			}
			log.Printf("ERROR: Config file watcher error: %v", err)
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
