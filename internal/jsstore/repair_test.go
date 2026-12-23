package jsstore

import (
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/crypto/chacha20poly1305"
)

const badSuffix = ".bad-20261222-100000"

func writeFiles(t *testing.T, root string, files map[string]int) {
	t.Helper()
	for name, size := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(strings.Repeat("x", size)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func listFiles(t *testing.T, root string) map[string]int {
	t.Helper()
	out := map[string]int{}
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		out[rel] = int(fi.Size())
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestRepairKeys(t *testing.T) {
	const (
		stream = "jetstream/A/streams/S/"
		cons   = stream + "obs/C/"
		meta   = "jetstream/SYS/_js_/_meta_/"
	)
	tests := []struct {
		name     string
		files    map[string]int
		moved    []string // files that get the suffix; every other file stays
		repaired []string
	}{
		{name: "no store"},
		{
			name: "valid keys stay, also with an empty meta.inf",
			files: map[string]int{
				stream + "meta.key": 64, stream + "meta.inf": 0, stream + "msgs/index.db": 90, stream + "msgs/1.blk": 50,
				cons + "meta.key": 72, cons + "o.dat": 9, meta + "meta.key": 72, meta + "msgs/index.db": 90,
			},
		},
		{name: "store without encryption", files: map[string]int{stream + "meta.inf": 100, stream + "msgs/1.blk": 50}},
		{
			name: "stream: messages and their keys stay",
			files: map[string]int{
				stream + "meta.key": 0, stream + "meta.inf": 200, stream + "meta.sum": 16,
				stream + "msgs/index.db": 90, stream + "msgs/1.blk": 50, stream + "msgs/1.key": 0,
				cons + "meta.key": 64, cons + "o.dat": 9, "jetstream/A/streams/T/meta.key": 64,
			},
			moved:    []string{stream + "meta.key", stream + "msgs/index.db"},
			repaired: []string{stream},
		},
		{
			name:     "cut short, no index yet",
			files:    map[string]int{stream + "meta.key": 63},
			moved:    []string{stream + "meta.key"},
			repaired: []string{stream},
		},
		{
			name:     "consumer",
			files:    map[string]int{stream + "meta.key": 64, stream + "msgs/index.db": 90, cons + "meta.key": 0, cons + "o.dat": 9},
			moved:    []string{cons + "meta.key", cons + "o.dat"},
			repaired: []string{cons},
		},
		{
			name:     "cluster group: votes and peers stay",
			files:    map[string]int{meta + "meta.key": 0, meta + "tav.idx": 16, meta + "peers.idx": 40, meta + "msgs/index.db": 90, meta + "msgs/1.blk": 9},
			moved:    []string{meta + "meta.key", meta + "msgs/index.db"},
			repaired: []string{meta},
		},
		{
			name:     "staged key: a good key keeps its index",
			files:    map[string]int{stream + "meta.key.tmp": 0, stream + "meta.key": 64, stream + "msgs/index.db": 90},
			moved:    []string{stream + "meta.key.tmp"},
			repaired: []string{stream},
		},
		{
			name:     "a good staged key stays",
			files:    map[string]int{stream + "meta.key.tmp": 64, stream + "meta.key": 0},
			moved:    []string{stream + "meta.key"},
			repaired: []string{stream},
		},
		{
			name:  "other folders stay",
			files: map[string]int{"jetstream/A/streams/.S/meta.key": 0, "jetstream.prev-leaf-x/A/streams/S/meta.key": 0, stream + "msgs/meta.key": 0},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, tt.files)
			want := map[string]int{}
			for name, size := range tt.files {
				want[name] = size
			}
			for _, name := range tt.moved {
				want[name+badSuffix] = want[name]
				delete(want, name)
			}
			var repaired []string
			for _, d := range tt.repaired {
				repaired = append(repaired, filepath.Join(dir, d))
			}
			got, err := RepairKeys(dir, nil, t0)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, repaired) {
				t.Errorf("repaired %v, want %v", got, repaired)
			}
			if files := listFiles(t, dir); !reflect.DeepEqual(files, want) {
				t.Errorf("files %v, want %v", files, want)
			}
			if got, err := RepairKeys(dir, nil, t0); err != nil || got != nil {
				t.Errorf("second run repaired %v, %v", got, err)
			}
		})
	}
}

func TestRepairKeys_goesOnAfterAnError(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]int{
		"jetstream/A/streams/S/meta.key": 0,
		// The new name is taken by a folder, so the rename fails.
		"jetstream/A/streams/S/meta.key" + badSuffix + "/x": 1,
		"jetstream/A/streams/T/meta.key":                    0,
	})
	got, err := RepairKeys(dir, nil, t0)
	if err == nil || !reflect.DeepEqual(got, []string{filepath.Join(dir, "jetstream/A/streams/T")}) {
		t.Fatalf("repaired %v, err %v; want T repaired and an error for S", got, err)
	}
}

// sealBlockKey returns a block key file as nats-server writes it.
func sealBlockKey(t *testing.T, key, info, context string, newAEAD func([]byte) (cipher.AEAD, error)) string {
	t.Helper()
	mac := hmac.New(sha256.New, []byte(key))
	_, _ = mac.Write([]byte(info + context))
	aead, err := newAEAD(mac.Sum(nil))
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, aead.NonceSize())
	return string(aead.Seal(nonce, nonce, make([]byte, 32), nil))
}

// Without meta.key, nats-server deletes the messages that the configured key can't open.
func TestRepairKeys_onlyWithTheRightKey(t *testing.T) {
	const (
		stream = "jetstream/A/streams/S"
		group  = "jetstream/SYS/_js_/G"
	)
	for _, tt := range []struct {
		name string
		keys []string
		want bool
	}{
		{"right key", []string{"new", "old"}, true},
		{"previous key missing", []string{"new"}, false},
		{"wrong key", []string{"other"}, false},
		{"key unknown", nil, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, map[string]int{stream + "/meta.key": 0, group + "/meta.key": 0, stream + "/msgs/3.key": 10})
			for name, data := range map[string]string{
				stream + "/msgs/1.key": sealBlockKey(t, "old", "A", "S:1", chacha20poly1305.NewX),
				stream + "/msgs/2.key": sealBlockKey(t, "new", "A", "S:2", newAES),
				group + "/msgs/1.key":  sealBlockKey(t, "old", "G", "G:1", newAES),
			} {
				p := filepath.Join(dir, name)
				if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			before := listFiles(t, dir)
			got, err := RepairKeys(dir, tt.keys, t0)
			if tt.want {
				if err != nil || len(got) != 2 {
					t.Fatalf("repaired %v, err %v; want both", got, err)
				}
				return
			}
			if err == nil || got != nil || !reflect.DeepEqual(listFiles(t, dir), before) {
				t.Fatalf("repaired %v, err %v; want an error and no change", got, err)
			}
		})
	}
}
