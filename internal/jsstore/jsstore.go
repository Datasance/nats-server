// Package jsstore moves the JetStream store aside when nats-server starts with another
// server mode or JetStream domain than the one that wrote the store.
package jsstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// MarkerFileName is the file, in the JetStream store_dir, that records the mode and
	// domain the store belongs to.
	MarkerFileName = ".iofog-nats-store.json"

	// dataDir is the folder nats-server keeps its data in, under store_dir.
	dataDir = "jetstream"
	// prevPrefix starts the name of a store that was moved aside. store_dir is usually a
	// mount point, which can't be renamed, so the copy stays inside it.
	prevPrefix = dataDir + ".prev-"
	// discardPrefix starts the name of a store without streams, which is not worth keeping.
	discardPrefix = dataDir + ".discard-"
)

// State is what a store belongs to.
type State struct {
	Mode string `json:"mode"` // "server" or "leaf"
	// Domain is the JetStream domain, "" for none. nil means it could not be read from
	// the config; an unknown domain never counts as a change.
	Domain *string `json:"domain"`
}

type marker struct {
	State
	// Previous is the folder name of the store that was moved aside last.
	Previous string `json:"previous,omitempty"`
}

// Result is what Prepare did.
type Result struct {
	Reason    string   // what changed; "" when nothing did
	MovedTo   string   // where the old store is kept; "" when it was not kept
	Discarded bool     // the old store had no streams and is in Stale
	Stale     []string // stores that are no longer needed and can be deleted
}

// Prepare compares cur with the marker in storeDir and moves the store aside when they
// differ, so nats-server starts with an empty one. Call it only while nats-server is
// stopped. A store with no marker is taken as belonging to cur. On an error the store is
// unchanged and nothing is reported as stale.
//
// A store without streams is not kept and never replaces an earlier copy. A role change
// can arrive in two steps, first the config and then the mode; the store that nats-server
// made in between must not push out the one with the data.
func Prepare(storeDir string, cur State, now time.Time) (Result, error) {
	path := filepath.Join(storeDir, MarkerFileName)
	old, err := readMarker(path)
	if err != nil {
		return Result{}, err
	}
	next := marker{State: cur}
	if old == nil {
		return Result{}, writeMarker(path, next)
	}
	next.Previous = old.Previous
	if cur.Domain == nil && cur.Mode == old.Mode {
		next.Domain = old.Domain
	}
	res := Result{Reason: changed(old.State, cur)}
	data := filepath.Join(storeDir, dataDir)
	moved := "" // where the store went
	if res.Reason != "" {
		entries, err := os.ReadDir(data)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return Result{}, err
		}
		if len(entries) > 0 {
			suffix := old.Mode + "-" + now.UTC().Format("20060102-150405")
			if hasStreams(data, entries) {
				next.Previous = prevPrefix + suffix
				moved = filepath.Join(storeDir, next.Previous)
				res.MovedTo = moved
			} else {
				moved = filepath.Join(storeDir, discardPrefix+suffix)
				res.Discarded = true
			}
			if _, err := os.Lstat(moved); err == nil {
				return Result{}, fmt.Errorf("%s already exists", moved)
			}
			// Name the copy before it exists: after a crash between the rename and the
			// last write, the next start still knows it as the copy to keep.
			if res.MovedTo != "" {
				if err := writeMarker(path, marker{State: old.State, Previous: next.Previous}); err != nil {
					return Result{}, err
				}
			}
			if err := os.Rename(data, moved); err != nil {
				return Result{}, errors.Join(err, writeMarker(path, *old))
			}
			syncDir(storeDir)
		}
	}
	if moved != "" || !same(*old, next) {
		if err := writeMarker(path, next); err != nil {
			// Without the new marker the next start would move the new store aside as well.
			if moved != "" {
				err = errors.Join(err, os.Rename(moved, data))
			}
			return Result{}, err
		}
	}
	res.Stale = stale(storeDir, next.Previous)
	return res, nil
}

// hasStreams reports whether an account in the store has a stream. A folder that can't be
// read counts as one with streams.
func hasStreams(data string, accounts []os.DirEntry) bool {
	for _, acc := range accounts {
		if !acc.IsDir() {
			continue
		}
		streams, err := os.ReadDir(filepath.Join(data, acc.Name(), "streams"))
		if len(streams) > 0 || (err != nil && !errors.Is(err, os.ErrNotExist)) {
			return true
		}
	}
	return false
}

// changed describes the difference between old and cur, or returns "".
func changed(old, cur State) string {
	var out []string
	if old.Mode != cur.Mode {
		out = append(out, fmt.Sprintf("mode %s to %s", old.Mode, cur.Mode))
	}
	if old.Domain != nil && cur.Domain != nil && *old.Domain != *cur.Domain {
		out = append(out, fmt.Sprintf("JetStream domain %q to %q", *old.Domain, *cur.Domain))
	}
	return strings.Join(out, ", ")
}

func same(a, b marker) bool {
	if (a.Domain == nil) != (b.Domain == nil) || (a.Domain != nil && *a.Domain != *b.Domain) {
		return false
	}
	return a.Mode == b.Mode && a.Previous == b.Previous
}

// stale lists the discarded stores, and the copies other than the one named keep. When
// keep isn't there, it lists no copies: one of them may be the only one left.
func stale(storeDir, keep string) []string {
	entries, err := os.ReadDir(storeDir)
	if err != nil {
		return nil
	}
	haveKeep := false
	for _, e := range entries {
		haveKeep = haveKeep || (keep != "" && e.Name() == keep)
	}
	var out []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() && (strings.HasPrefix(name, discardPrefix) ||
			(haveKeep && name != keep && strings.HasPrefix(name, prevPrefix))) {
			out = append(out, filepath.Join(storeDir, name))
		}
	}
	return out
}

// readMarker returns nil when there is no marker.
func readMarker(path string) (*marker, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- fixed file name under the JetStream store dir
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var m marker
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if m.Mode != "server" && m.Mode != "leaf" {
		return nil, fmt.Errorf("read %s: unknown mode %q", path, m.Mode)
	}
	return &m, nil
}

// writeMarker writes through a temporary file and a rename, so a crash never leaves a
// half-written marker.
func writeMarker(path string, m marker) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), MarkerFileName+".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	syncDir(filepath.Dir(path))
	return nil
}

// syncDir flushes renames in dir to disk, so they survive a power cut in order. Not every
// file system supports it, so an error is ignored.
func syncDir(dir string) {
	d, err := os.Open(dir) // #nosec G304 -- the JetStream store dir
	if err != nil {
		return
	}
	_ = d.Sync()
	_ = d.Close()
}
