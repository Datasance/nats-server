package jsstore

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// keyFile holds the encryption key of one stream, consumer or cluster group. A staged
	// copy (stagedKeyFile) is moved over it by nats-server after a crash.
	keyFile       = "meta.key"
	stagedKeyFile = keyFile + ".tmp"
	// minKeySize is the smallest valid key file: nonce, key and tag of the AES cipher
	// (nats-server minMetaKeySize).
	minKeySize = 64
	// badInfix starts the suffix of a file that RepairKeys moved aside.
	badInfix = ".bad-"
)

// RepairKeys moves aside the encryption key files that a power cut left empty or cut
// short. nats-server writes them without a sync, and it crashes on one at every start
// (clustered) or can't use the stream or consumer (standalone).
//
// Nothing is deleted, and messages stay in place: each message block has its own key
// file, so nats-server reads them again and writes a new meta.key. Only the files
// encrypted with the lost key can't be read any more: the message index, which
// nats-server rebuilds, and the state of a consumer. They are moved aside as well.
//
// A meta.key also stops nats-server from opening messages with a wrong key; without it,
// nats-server deletes the message blocks it can't decrypt. So a directory is repaired only
// when keys, the encryption keys in the server config, open all its message blocks.
//
// Call it only while nats-server is stopped and when its config sets an encryption key.
// It returns the directories it repaired. After an error it goes on with the next one.
func RepairKeys(storeDir string, keys []string, now time.Time) ([]string, error) {
	r := repairer{keys: keys, suffix: badInfix + now.UTC().Format("20060102-150405")}
	data := filepath.Join(storeDir, dataDir)
	for _, acc := range r.subdirs(data) {
		for _, stream := range r.subdirs(filepath.Join(acc, "streams")) {
			r.repairStream(stream, filepath.Base(acc))
			for _, consumer := range r.subdirs(filepath.Join(stream, "obs")) {
				r.repair(consumer, "o.dat")
			}
		}
		// The state of the cluster groups, in the folder of the system account.
		for _, group := range r.subdirs(filepath.Join(acc, "_js_")) {
			r.repairStream(group, filepath.Base(group))
		}
	}
	return r.repaired, errors.Join(r.errs...)
}

type repairer struct {
	keys     []string
	suffix   string
	repaired []string
	errs     []error
}

// repairStream repairs a stream or cluster group. info is what nats-server derives its keys
// from, next to the name: the account of a stream, the name of a group.
func (r *repairer) repairStream(dir, info string) {
	if !r.short(filepath.Join(dir, keyFile)) && !r.short(filepath.Join(dir, stagedKeyFile)) {
		return
	}
	if err := checkBlockKeys(dir, info, r.keys); err != nil {
		r.fail(fmt.Errorf("%s has a broken %s, not repaired: %w", dir, keyFile, err))
		return
	}
	r.repair(dir, filepath.Join("msgs", "index.db"))
}

// repair moves the key files of dir aside when they are too short, with the file that
// only the lost key can read.
func (r *repairer) repair(dir, dependent string) {
	bad := false
	if r.short(filepath.Join(dir, stagedKeyFile)) {
		bad = r.moveAside(filepath.Join(dir, stagedKeyFile))
	}
	key := filepath.Join(dir, keyFile)
	// The key goes last: after a crash in between, the next start repairs the rest.
	if r.short(key) && r.moveAside(filepath.Join(dir, dependent)) {
		syncDir(filepath.Dir(filepath.Join(dir, dependent)))
		bad = r.moveAside(key) || bad
	}
	if bad {
		syncDir(dir)
		r.repaired = append(r.repaired, dir)
	}
}

// short reports whether path is a file that is too small for a key.
func (r *repairer) short(path string) bool {
	fi, err := os.Lstat(path)
	if err != nil {
		r.fail(err)
		return false
	}
	return fi.Mode().IsRegular() && fi.Size() < minKeySize
}

// moveAside renames path within its directory. A missing file is fine.
func (r *repairer) moveAside(path string) bool {
	if err := os.Rename(path, path+r.suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
		r.fail(err)
		return false
	}
	return true
}

// subdirs lists the directories in dir. nats-server deletes those that start with a dot.
func (r *repairer) subdirs(dir string) []string {
	entries, err := os.ReadDir(dir)
	r.fail(err)
	var out []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out
}

// fail records err, except for a missing file or directory.
func (r *repairer) fail(err error) {
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		r.errs = append(r.errs, err)
	}
}
