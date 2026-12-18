package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/eclipse-iofog/nats-server/internal/config"
	"github.com/eclipse-iofog/nats-server/internal/nats"
	"github.com/eclipse-iofog/nats-server/internal/reload"
)

const (
	reloadRequestTimeout = 10 * time.Second
	reloadConfirmTimeout = 5 * time.Second
)

// configApplier applies changes of the server and account config: it checks each change
// against a snapshot of the config the running server loaded, then reloads, restarts or
// leaves the running config in place. An invalid config is never applied.
type configApplier struct {
	natsConf     string
	natsAccounts string
	snapshot     *reload.Snapshot
	server       *nats.Server
	// requestRestart asks the exit loop to restart nats-server and reports whether a
	// restart is now pending.
	requestRestart func(reason string) bool

	// fromSnapshot is set while nats-server runs from the snapshot because the mounted
	// config was invalid at its start.
	fromSnapshot atomic.Bool
	// lastHash is the config state last seen; only the coalescer goroutine uses it.
	lastHash [32]byte
	// lastFiles is the content of NATS_CONF and NATS_ACCOUNTS last seen by the resync.
	lastFiles [32]byte
}

func newConfigApplier(natsConf, natsAccounts string, server *nats.Server) *configApplier {
	a := &configApplier{natsConf: natsConf, natsAccounts: natsAccounts, server: server, snapshot: &reload.Snapshot{}}
	if dir, err := os.MkdirTemp("", "iofog-nats-applied-"); err != nil {
		log.Printf("ERROR: no directory for the loaded config snapshot, config changes are applied without a check: %v", err)
	} else {
		a.snapshot.Dir = dir
	}
	if h, err := a.stateHash(); err == nil {
		a.lastHash = h
	}
	if h, err := a.filesHash(); err == nil {
		a.lastFiles = h
	}
	return a
}

// filesHash hashes NATS_CONF and NATS_ACCOUNTS only. The periodic resync uses it, so
// that other files in the config directory (logs, data) never cause a reload check.
func (a *configApplier) filesHash() ([32]byte, error) {
	var buf []byte
	for _, p := range []string{a.natsConf, a.natsAccounts} {
		data, err := os.ReadFile(p) // #nosec G304 -- NATS_CONF and NATS_ACCOUNTS contract paths
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return [32]byte{}, err
		}
		sum := sha256.Sum256(data)
		buf = append(buf, sum[:]...)
	}
	return sha256.Sum256(buf), nil
}

// filesChanged reports whether NATS_CONF or NATS_ACCOUNTS changed since the last resync.
// Unreadable files count as unchanged: the watchers report real changes.
func (a *configApplier) filesChanged() bool {
	h, err := a.filesHash()
	if err != nil || h == a.lastFiles {
		return false
	}
	a.lastFiles = h
	return true
}

// stateHash hashes every file of the config directory, so a change to an included file
// counts, and NATS_ACCOUNTS when it lives elsewhere.
func (a *configApplier) stateHash() ([32]byte, error) {
	dir := filepath.Dir(a.natsConf)
	h, err := reload.TreeHash(dir)
	if err != nil {
		return h, err
	}
	if rel, err := filepath.Rel(dir, a.natsAccounts); err == nil && !strings.HasPrefix(rel, "..") {
		return h, nil
	}
	data, err := os.ReadFile(a.natsAccounts) // #nosec G304 -- NATS_ACCOUNTS contract path
	if errors.Is(err, os.ErrNotExist) {
		return h, nil
	}
	if err != nil {
		return h, err
	}
	return sha256.Sum256(append(h[:], data...)), nil
}

// changed reports whether the config state differs from the last time it was seen. A
// state that can't be read counts as changed, so the change is still handled.
func (a *configApplier) changed() bool {
	h, err := a.stateHash()
	if err != nil {
		return true
	}
	if bytes.Equal(h[:], a.lastHash[:]) {
		return false
	}
	a.lastHash = h
	return true
}

// startConfig returns the config path and working directory for the next start of
// nats-server. Normally that is NATS_CONF, and the snapshot is taken now. When NATS_CONF
// is invalid and a snapshot exists, nats-server starts from the snapshot instead, so a
// restart (the watchdog's, or one already under way) never ends in a server that can't
// start.
func (a *configApplier) startConfig(ctx context.Context) (conf, workDir string) {
	if a.snapshot.Exists(a.natsConf) {
		if err := reload.Validate(ctx, config.GetNatsServerBin(), nats.FlagArgs(), a.natsConf); err != nil {
			log.Printf("ERROR: %s is invalid (%s); starting nats-server with the last loaded config until it is fixed", a.natsConf, oneLine(err.Error()))
			a.fromSnapshot.Store(true)
			return a.snapshot.ConfPath(a.natsConf), filepath.Dir(a.natsConf)
		}
	}
	a.fromSnapshot.Store(false)
	a.saveSnapshot()
	return a.natsConf, ""
}

func (a *configApplier) saveSnapshot() {
	if a.snapshot.Dir == "" {
		return
	}
	if err := a.snapshot.Save(a.natsConf); err != nil {
		log.Printf("ERROR: saving the loaded config snapshot: %v", err)
	}
}

// apply handles a config change and reports whether nats-server reloaded or is
// restarting, so new TLS files are loaded as well.
//   - invalid: nothing changes; nats-server keeps running with the loaded config;
//   - reloadable: a reload request over $SYS.REQ.SERVER.<id>.RELOAD, which returns the
//     result; SIGHUP when the request can't reach the server; a restart when the server
//     answers that the change needs one;
//   - restart needed: a restart;
//   - valid but not checked (no snapshot, a snapshot that no longer loads, or a
//     nats-server without --test_reload): the reload request; without it a restart for a
//     leaf and SIGHUP for a server.
func (a *configApplier) apply(ctx context.Context, leaf bool) bool {
	bin, flags := config.GetNatsServerBin(), nats.FlagArgs()
	verdict, out := a.snapshot.Check(ctx, bin, flags, a.natsConf)
	log.Printf("Config change check: %s (%s)", verdict, oneLine(out))
	if verdict == reload.Invalid || verdict == reload.Unknown {
		if err := reload.Validate(ctx, bin, flags, a.natsConf); err != nil {
			log.Printf("ERROR: the new config is invalid, nats-server keeps running with the loaded config: %s", oneLine(err.Error()))
			return false
		}
		if verdict == reload.Invalid {
			log.Print("The new config is valid on its own; the loaded config no longer loads (for example a removed file), so the change is applied without a check")
		}
		verdict = reload.Unknown
	}
	if a.fromSnapshot.Load() {
		return a.requestRestart("the mounted config is valid again, leaving the last loaded config")
	}
	switch verdict {
	case reload.Restart:
		return a.requestRestart("the config change needs a restart")
	case reload.Reload:
		return a.reload(ctx, leaf, true)
	default:
		return a.reload(ctx, leaf, false)
	}
}

// reload asks the running server to reload, and records the config as loaded once that
// is confirmed.
func (a *configApplier) reload(ctx context.Context, leaf, checked bool) bool {
	port := config.GetNatsMonitorPort()
	var before *reload.Varz
	if port > 0 {
		before, _ = reload.GetVarz(ctx, port)
	}
	if credsPath := config.GetNatsSysUserCredPath(); credsPath != "" {
		expectID := ""
		if before != nil {
			expectID = before.ServerID
		}
		err := reload.Request(ctx, config.GetNatsClientURL(), credsPath, expectID, reloadRequestTimeout)
		var se *reload.ServerError
		switch {
		case err == nil:
			log.Print("Config reloaded")
			a.saveSnapshot()
			return true
		case reload.RestartNeeded(err):
			return a.requestRestart("nats-server can't reload the change: " + err.Error())
		case errors.As(err, &se):
			log.Printf("ERROR: config reload failed, nats-server keeps running with the loaded config: %v", err)
			return false
		}
		// The request may have reached the server and timed out after the reload.
		if before != nil && a.reloadedSince(ctx, port, before, 0) {
			log.Printf("Config reloaded (the reload request reported: %v)", err)
			a.saveSnapshot()
			return true
		}
		log.Printf("Reload request failed (%v)", err)
	}
	if leaf && !checked {
		return a.requestRestart("config changed and could not be checked")
	}
	if err := a.server.Reload(); err != nil {
		log.Printf("Reload after change: %v", err)
		return false
	}
	if before == nil {
		log.Print("Can't confirm the SIGHUP reload without the monitoring port; see the nats-server log. The next change is checked against the config loaded before it")
		return true
	}
	if a.reloadedSince(ctx, port, before, reloadConfirmTimeout) {
		a.saveSnapshot()
		return true
	}
	log.Print("ERROR: nats-server did not reload after SIGHUP; see its log above. It keeps running with the loaded config")
	return false
}

// reloadedSince reports whether the server's config load time moved past before's,
// polling for up to wait.
func (a *configApplier) reloadedSince(ctx context.Context, port int, before *reload.Varz, wait time.Duration) bool {
	deadline := time.Now().Add(wait)
	for {
		if v, err := reload.GetVarz(ctx, port); err == nil && v.ServerID == before.ServerID && v.ConfigLoadTime.After(before.ConfigLoadTime) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// oneLine joins the lines of s, for one log line.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
