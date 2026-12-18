// Package reload decides how nats-server takes a config change: a reload, a restart, or
// nothing at all when the new config is invalid.
package reload

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
)

// Verdict is the result of Check.
type Verdict int

const (
	// Unknown: the check could not run, for example a nats-server without --test_reload.
	Unknown Verdict = iota
	// Reload: the running server can reload the new config.
	Reload
	// Restart: the new config is valid but needs a restart.
	Restart
	// Invalid: the new config is invalid; the server must keep its current config.
	Invalid
)

func (v Verdict) String() string {
	switch v {
	case Reload:
		return "reload"
	case Restart:
		return "restart"
	case Invalid:
		return "invalid"
	default:
		return "unknown"
	}
}

const checkTimeout = 30 * time.Second

// Validate reports whether nats-server accepts conf on its own (`bin -c conf <extraArgs> -t`).
// A Check that reports Invalid can mean that the old snapshot no longer loads (a removed
// certificate file, for example), so the new config is validated alone as well. It
// returns nil when the config is valid, and the output as an error otherwise.
func Validate(ctx context.Context, bin string, extraArgs []string, conf string) error {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	args := append([]string{"-c", conf}, extraArgs...)
	args = append(args, "-t")
	cmd := exec.CommandContext(ctx, bin, args...) // #nosec G204 -- configured nats-server binary and config path
	cmd.Dir = filepath.Dir(conf)
	out, err := cmd.CombinedOutput()
	if err == nil && strings.Contains(string(out), "is valid") {
		return nil
	}
	text := strings.TrimSpace(string(out))
	if text == "" && err != nil {
		text = err.Error()
	}
	return errors.New(text)
}

// Check asks the nats-server binary whether a server running with oldConf can reload
// newConf: `bin -c oldConf <extraArgs> -t --test_reload newConf`. nats-server exits 0 when
// it can, 3 when a restart is needed and 1 when newConf is invalid. Any other result,
// such as a binary without --test_reload, is Unknown. The output is returned for the log.
//
// The check skips what depends on the state of a running server, so a Reload verdict can
// still fail when it is applied.
func Check(ctx context.Context, bin string, extraArgs []string, oldConf, newConf string) (Verdict, string) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	args := append([]string{"-c", oldConf}, extraArgs...)
	args = append(args, "-t", "--test_reload", newConf)
	cmd := exec.CommandContext(ctx, bin, args...) // #nosec G204 -- configured nats-server binary and config paths
	cmd.Dir = filepath.Dir(newConf)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	text := strings.TrimSpace(out.String())
	if err == nil {
		// An older nats-server prints its usage for the unknown flag and exits 0 too.
		if strings.Contains(text, "can be reloaded") {
			return Reload, text
		}
		return Unknown, text
	}
	var ee *exec.ExitError
	if ctx.Err() == nil && errors.As(err, &ee) {
		switch ee.ExitCode() {
		case 3:
			return Restart, text
		case 1:
			return Invalid, text
		}
	}
	if text == "" {
		text = err.Error()
	}
	return Unknown, text
}

// Snapshot keeps a copy of the config the running server loaded, so the next change can
// be checked against it. It copies the config file's directory, following links as in a
// Kubernetes ConfigMap volume and skipping names that start with a dot (such as ..data),
// so a relative include resolves in the copy too.
type Snapshot struct {
	Dir string // a directory owned by the wrapper; "" means no snapshot

	mu sync.Mutex
}

// ConfPath returns the path of the copy of confPath.
func (s *Snapshot) ConfPath(confPath string) string {
	return filepath.Join(s.Dir, "current", filepath.Base(confPath))
}

// Exists reports whether a copy of confPath was saved.
func (s *Snapshot) Exists(confPath string) bool {
	if s.Dir == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := os.Stat(s.ConfPath(confPath))
	return err == nil
}

// Check runs Check with the copy of confPath as the old config. Save waits for it.
func (s *Snapshot) Check(ctx context.Context, bin string, extraArgs []string, confPath string) (Verdict, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := os.Stat(s.ConfPath(confPath)); err != nil {
		return Unknown, "no snapshot of the loaded config"
	}
	return Check(ctx, bin, extraArgs, s.ConfPath(confPath), confPath)
}

// Save copies the config directory of confPath. A failed save leaves no snapshot, so the
// next change is handled without a check.
func (s *Snapshot) Save(confPath string) error {
	if s.Dir == "" {
		return errors.New("no snapshot directory")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	current := filepath.Join(s.Dir, "current")
	staging := filepath.Join(s.Dir, "staging")
	if err := os.RemoveAll(staging); err != nil {
		return err
	}
	if err := copyTree(filepath.Dir(confPath), staging); err != nil {
		_ = os.RemoveAll(staging)
		_ = os.RemoveAll(current)
		return err
	}
	if err := os.RemoveAll(current); err != nil {
		return err
	}
	return os.Rename(staging, current)
}

// copyTree copies the regular files and folders under src into dst, following links and
// skipping names that start with a dot.
func copyTree(src, dst string) error {
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue // ConfigMap internals such as ..data
		}
		from, to := filepath.Join(src, name), filepath.Join(dst, name)
		info, err := os.Stat(from)
		if err != nil {
			continue // a dangling link
		}
		switch {
		case info.IsDir():
			if err := copyTree(from, to); err != nil {
				return err
			}
		case info.Mode().IsRegular():
			data, err := os.ReadFile(from) // #nosec G304 -- files of the mounted config directory
			if err != nil {
				return err
			}
			if err := os.WriteFile(to, data, 0o600); err != nil { // #nosec G703 -- name is a base name from ReadDir of the config directory
				return err
			}
		}
	}
	return nil
}

// TreeHash returns a SHA-256 over the names and content of the files copyTree would copy
// from dir, so a change to any included file in the config directory counts.
func TreeHash(dir string) ([32]byte, error) {
	h := sha256.New()
	err := hashTree(h, dir, "")
	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	return sum, err
}

func hashTree(h io.Writer, dir, rel string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries { // ReadDir sorts by name
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		p := filepath.Join(dir, name)
		info, err := os.Stat(p)
		if err != nil {
			continue
		}
		switch {
		case info.IsDir():
			if err := hashTree(h, p, rel+name+"/"); err != nil {
				return err
			}
		case info.Mode().IsRegular():
			data, err := os.ReadFile(p) // #nosec G304 -- files of the mounted config directory
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintf(h, "%s\x00%d\x00", rel+name, len(data))
			_, _ = h.Write(data)
		}
	}
	return nil
}

// Varz is the part of the monitoring /varz answer the wrapper uses.
type Varz struct {
	ServerID       string        `json:"server_id"`
	ConfigLoadTime time.Time     `json:"config_load_time"`
	JetStream      VarzJetStream `json:"jetstream"`
}

// VarzJetStream is the jetstream part of /varz.
type VarzJetStream struct {
	Config *VarzJetStreamConfig `json:"config"`
}

// VarzJetStreamConfig is the active JetStream config in /varz.
type VarzJetStreamConfig struct {
	// StoreDir is the configured store_dir with "jetstream" appended.
	StoreDir string `json:"store_dir"`
}

// JetStreamStoreDir returns the configured JetStream store_dir (without the "jetstream"
// folder nats-server adds), or "" when JetStream is off.
func (v *Varz) JetStreamStoreDir() string {
	if v == nil || v.JetStream.Config == nil || v.JetStream.Config.StoreDir == "" {
		return ""
	}
	dir := filepath.Clean(v.JetStream.Config.StoreDir)
	if filepath.Base(dir) == "jetstream" {
		return filepath.Dir(dir)
	}
	return dir
}

// GetVarz reads /varz from the local monitoring port.
func GetVarz(ctx context.Context, port int) (*Varz, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/varz", port), nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("/varz: %s", resp.Status)
	}
	var v Varz
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		return nil, err
	}
	return &v, nil
}

// ServerError is an error that nats-server returned for a reload request.
type ServerError struct {
	Code        int    `json:"code"`
	Description string `json:"description"`
}

func (e *ServerError) Error() string { return e.Description }

// RestartNeeded reports whether nats-server refused a reload because the change needs a
// restart (its ErrConfigReloadNotSupported).
func RestartNeeded(err error) bool {
	var se *ServerError
	return errors.As(err, &se) && strings.Contains(se.Description, "config reload not supported")
}

// Request asks the running server to reload its config file over
// $SYS.REQ.SERVER.<id>.RELOAD, with the system user credentials, and returns the
// server's answer: nil when the reload succeeded, a *ServerError when it failed, or
// another error when the request did not reach the server.
//
// When expectID is not empty, a server with another ID (NATS_CLIENT_URL reaching another
// server) is not asked, and an error is returned.
func Request(ctx context.Context, url, credsPath, expectID string, timeout time.Duration) error {
	opts := []nats.Option{nats.Name("iofog-nats-reload"), nats.Timeout(timeout)}
	if credsPath != "" {
		opts = append(opts, nats.UserCredentials(credsPath))
	}
	nc, err := nats.Connect(url, opts...)
	if err != nil {
		return err
	}
	defer nc.Close()
	id := nc.ConnectedServerId()
	if id == "" {
		return errors.New("no server ID")
	}
	if expectID != "" && id != expectID {
		return fmt.Errorf("%s reaches server %s, not the local server %s", url, id, expectID)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	msg, err := nc.RequestWithContext(ctx, fmt.Sprintf("$SYS.REQ.SERVER.%s.RELOAD", id), nil)
	if err != nil {
		return err
	}
	var resp struct {
		Error *ServerError `json:"error,omitempty"`
	}
	if err := json.Unmarshal(msg.Data, &resp); err != nil {
		return fmt.Errorf("reload response: %w", err)
	}
	if resp.Error != nil {
		return resp.Error
	}
	return nil
}
