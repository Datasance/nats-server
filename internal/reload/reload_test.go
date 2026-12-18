package reload

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeNATS writes a script that prints its arguments, then extra, and exits with code.
func fakeNATS(t *testing.T, code int, extra string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "nats-server")
	script := fmt.Sprintf("#!/bin/sh\necho \"$@\"\necho %q\nexit %d\n", extra, code)
	if err := os.WriteFile(p, []byte(script), 0o700); err != nil { // #nosec G306 -- test script must be executable
		t.Fatal(err)
	}
	return p
}

func TestCheck_exitCodes(t *testing.T) {
	tests := []struct {
		code  int
		extra string
		want  Verdict
	}{
		{0, "configuration file x can be reloaded", Reload},
		{0, "Usage: nats-server [options]", Unknown}, // an older nats-server without --test_reload
		{3, "config reload not supported", Restart},
		{1, "Parse error", Invalid},
		{2, "", Unknown},
	}
	dir := t.TempDir()
	oldConf, newConf := filepath.Join(dir, "old.conf"), filepath.Join(dir, "server.conf")
	for _, tt := range tests {
		v, out := Check(context.Background(), fakeNATS(t, tt.code, tt.extra), []string{"-m", "8222"}, oldConf, newConf)
		if v != tt.want {
			t.Errorf("exit %d: verdict %v, want %v", tt.code, v, tt.want)
		}
		if want := "-c " + oldConf + " -m 8222 -t --test_reload " + newConf; !strings.HasPrefix(out, want) {
			t.Errorf("exit %d: args %q, want %q", tt.code, out, want)
		}
	}
}

func TestCheck_missingBinaryIsUnknown(t *testing.T) {
	v, out := Check(context.Background(), filepath.Join(t.TempDir(), "none"), nil, "a", "b")
	if v != Unknown || out == "" {
		t.Fatalf("verdict %v, output %q; want Unknown with the error", v, out)
	}
}

func TestSnapshot_copiesConfigDir(t *testing.T) {
	// A ConfigMap-like volume: files are links into a ..data directory.
	src := t.TempDir()
	data := filepath.Join(src, "..2026_12_18")
	if err := os.MkdirAll(data, 0o750); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"server.conf": "include accounts.conf\n", "accounts.conf": "accounts {}\n"} {
		if err := os.WriteFile(filepath.Join(data, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(data, name), filepath.Join(src, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(data, filepath.Join(src, "..data")); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(src, "server.conf")
	s := &Snapshot{Dir: t.TempDir()}
	if s.Exists(conf) {
		t.Fatal("snapshot exists before Save")
	}
	if err := s.Save(conf); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(filepath.Dir(s.ConfPath(conf)), "accounts.conf"))
	if err != nil || string(got) != "accounts {}\n" {
		t.Fatalf("accounts.conf in snapshot = %q, %v", got, err)
	}
	entries, _ := os.ReadDir(filepath.Dir(s.ConfPath(conf)))
	if len(entries) != 2 {
		t.Fatalf("snapshot has %d entries, want 2 (no ..data)", len(entries))
	}

	// A second save replaces the first.
	if err := os.WriteFile(filepath.Join(data, "server.conf"), []byte("port: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(conf); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(s.ConfPath(conf)); string(got) != "port: 1\n" {
		t.Fatalf("server.conf after second save = %q", got)
	}
}

func TestRestartNeeded(t *testing.T) {
	notSupported := &ServerError{Code: 500, Description: "config reload not supported for ServerName: old=a, new=b"}
	if !RestartNeeded(notSupported) {
		t.Error("RestartNeeded(not supported) = false")
	}
	if !RestartNeeded(fmt.Errorf("wrapped: %w", notSupported)) {
		t.Error("RestartNeeded(wrapped) = false")
	}
	if RestartNeeded(&ServerError{Code: 500, Description: "open tls.key: no such file"}) {
		t.Error("RestartNeeded(other server error) = true")
	}
	if RestartNeeded(errors.New("config reload not supported")) {
		t.Error("RestartNeeded(non-server error) = true")
	}
	if !strings.Contains(notSupported.Error(), "ServerName") {
		t.Error("ServerError.Error() lost the description")
	}
}

func TestValidate(t *testing.T) {
	conf := filepath.Join(t.TempDir(), "server.conf")
	if err := Validate(context.Background(), fakeNATS(t, 0, "configuration file x is valid"), nil, conf); err != nil {
		t.Errorf("valid config: %v", err)
	}
	if err := Validate(context.Background(), fakeNATS(t, 1, "Parse error"), nil, conf); err == nil || !strings.Contains(err.Error(), "Parse error") {
		t.Errorf("invalid config: %v, want the parse error", err)
	}
	if err := Validate(context.Background(), fakeNATS(t, 0, "Usage: nats-server"), nil, conf); err == nil {
		t.Error("usage output counted as valid")
	}
}

func TestSnapshot_copiesSubfoldersAndCheckNeedsSnapshot(t *testing.T) {
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "inc"), 0o750); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"server.conf": "include inc/a.conf\n", "inc/a.conf": "port: 1\n"} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	conf := filepath.Join(src, "server.conf")
	s := &Snapshot{Dir: t.TempDir()}
	if v, _ := s.Check(context.Background(), fakeNATS(t, 0, "can be reloaded"), nil, conf); v != Unknown {
		t.Fatalf("Check without a snapshot = %v, want Unknown", v)
	}
	if err := s.Save(conf); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(s.Dir, "current", "inc", "a.conf")); err != nil || string(got) != "port: 1\n" {
		t.Fatalf("inc/a.conf in snapshot = %q, %v", got, err)
	}
	if v, _ := s.Check(context.Background(), fakeNATS(t, 0, "can be reloaded"), nil, conf); v != Reload {
		t.Fatalf("Check with a snapshot = %v, want Reload", v)
	}
}

func TestTreeHash(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("server.conf", "include inc/a.conf\n")
	write("inc/a.conf", "port: 1\n")
	h1, err := TreeHash(dir)
	if err != nil {
		t.Fatal(err)
	}
	write("..2026_12_18/ignored", "x") // ConfigMap internals don't count
	if h, _ := TreeHash(dir); h != h1 {
		t.Error("hash changed for a dot folder")
	}
	write("inc/a.conf", "port: 2\n")
	if h, _ := TreeHash(dir); h == h1 {
		t.Error("hash unchanged after an included file changed")
	}
}

func TestVarzJetStreamStoreDir(t *testing.T) {
	cases := []struct{ body, want string }{
		{`{"server_id":"N","jetstream":{"config":{"store_dir":"/home/runner/data/jetstream"}}}`, "/home/runner/data"},
		{`{"server_id":"N","jetstream":{"config":{"store_dir":"/tmp/other"}}}`, "/tmp/other"},
		{`{"server_id":"N","jetstream":{}}`, ""},
		{`{"server_id":"N"}`, ""},
	}
	for _, c := range cases {
		var v Varz
		if err := json.Unmarshal([]byte(c.body), &v); err != nil {
			t.Fatal(err)
		}
		if got := v.JetStreamStoreDir(); got != c.want {
			t.Errorf("JetStreamStoreDir(%s) = %q, want %q", c.body, got, c.want)
		}
	}
	var nilVarz *Varz
	if nilVarz.JetStreamStoreDir() != "" {
		t.Error("nil Varz returned a store dir")
	}
}
