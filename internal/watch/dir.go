package watch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

// Dir watches basePath (and immediate subdirs) for changes. On any create/write/remove
// (after debounce), it calls onReload. It returns nil when ctx is canceled, ErrGone when
// basePath is removed or renamed, and any other error that stops the watch. Run it under
// Supervise to start it again.
func Dir(ctx context.Context, basePath string, debounce time.Duration, onReload func()) error {
	if debounce <= 0 {
		debounce = defaultDebounce
	}
	basePath = filepath.Clean(basePath)
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return fmt.Errorf("create watcher: %w", err)
	}
	defer watcher.Close()

	if err := watcher.Add(basePath); err != nil {
		if os.IsNotExist(err) {
			return ErrGone
		}
		return fmt.Errorf("watch %s: %w", basePath, err)
	}

	subdirs := make(map[string]struct{})
	var mu sync.Mutex
	addSubdir := func(path string) {
		if path == basePath {
			return
		}
		rel, err := filepath.Rel(basePath, path)
		if err != nil || rel == "" || rel == ".." || strings.HasPrefix(rel, "..") {
			return
		}
		if filepath.Dir(rel) != "." {
			return
		}
		mu.Lock()
		if _, ok := subdirs[path]; !ok {
			subdirs[path] = struct{}{}
			_ = watcher.Add(path)
		}
		mu.Unlock()
	}

	// Initial scan of subdirs
	if entries, err := os.ReadDir(basePath); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				addSubdir(filepath.Join(basePath, e.Name()))
			}
		}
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
			if filepath.Clean(event.Name) == basePath && event.Op&(fsnotify.Remove|fsnotify.Rename) != 0 {
				return ErrGone
			}
			if event.Op&(fsnotify.Create|fsnotify.Write|fsnotify.Remove|fsnotify.Rename) != 0 {
				if info, err := os.Stat(event.Name); err == nil && info.IsDir() && event.Op == fsnotify.Create {
					addSubdir(event.Name)
				}
				scheduleReload()
			}
		case err, ok := <-watcher.Errors:
			if !ok {
				return errClosed
			}
			// An overflow or a backend error means events were lost: start again.
			return err
		}
	}
}
