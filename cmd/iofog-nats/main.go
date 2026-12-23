package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/eclipse-iofog/nats-server/internal/claimsync"
	"github.com/eclipse-iofog/nats-server/internal/config"
	"github.com/eclipse-iofog/nats-server/internal/jspurge"
	"github.com/eclipse-iofog/nats-server/internal/jsstore"
	"github.com/eclipse-iofog/nats-server/internal/nats"
	"github.com/eclipse-iofog/nats-server/internal/natsclient"
	"github.com/eclipse-iofog/nats-server/internal/reload"
	"github.com/eclipse-iofog/nats-server/internal/watch"
	"github.com/eclipse-iofog/nats-server/internal/watchdog"
)

const (
	configWaitAttempts   = 30
	configWaitInterval   = time.Second
	reconcileStartDelay  = 3 * time.Second
	reconcileAfterReload = 3 * time.Second
	reconcileInterval    = 10 * time.Minute
	watchdogStartGrace   = 30 * time.Second
	watchdogKillAfter    = 15 * time.Second
	// resyncInterval is how often the wrapper compares the watched files with what it
	// last applied, so a change a watcher missed is still applied.
	resyncInterval = time.Minute
	claimsTimeout  = 10 * time.Second
)

func main() {
	natsConf := config.GetNatsConf()
	natsAccounts := config.GetNatsAccounts()
	natsTLSDir := config.GetNatsTLSDir()
	natsJWTDir := config.GetNatsJWTDir()
	natsJWTMountDir := config.GetNatsJWTMountDir()
	natsCredsDir := config.GetNatsCredsDir()

	// Wait for server config file to exist (e.g. volume-mounted by K8s or ioFog agent)
	for i := 0; i < configWaitAttempts; i++ {
		if watch.FileExists(natsConf) {
			break
		}
		if i == configWaitAttempts-1 {
			log.Fatalf("NATS config file not found at %s after %d attempts", natsConf, configWaitAttempts)
		}
		log.Printf("Waiting for NATS config at %s...", natsConf)
		time.Sleep(configWaitInterval)
	}

	// The claims syncer mirrors the JWT mount into the resolver dir before each start of
	// nats-server, and sends account JWTs and delete claims to the running server.
	syncer := &claimsync.Syncer{MountDir: natsJWTMountDir, JWTDir: natsJWTDir}
	if credsPath := config.GetNatsSysUserCredPath(); credsPath != "" {
		client := &claimsync.NATSClient{Server: natsClient(), Timeout: claimsTimeout}
		defer client.Close()
		syncer.Client = client
	} else {
		log.Printf("%s unset: account JWT updates and delete claims are applied only at the next start of nats-server", config.EnvNatsSysUserCredPath)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	server := new(nats.Server)
	applier := newConfigApplier(natsConf, natsAccounts, server)
	exitCh := make(chan error, 1)
	// restartMu guards restartRequested, shuttingDown and lastStart, and is held while the
	// child is started, so a shutdown signal never misses a child that is starting.
	var (
		restartMu        sync.Mutex
		restartRequested bool
		shuttingDown     bool
		lastStart        time.Time
	)

	// startServerLocked starts nats-server; the caller holds restartMu.
	startServerLocked := func() {
		// Set before Start, so the watchdog never sees a running child with an old start time.
		lastStart = time.Now()
		if err := syncer.Prepare(); err != nil {
			log.Printf("ERROR: Claims: preparing %s from %s failed: %v", natsJWTDir, natsJWTMountDir, err)
		}
		conf, workDir := applier.startConfig(ctx)
		prepareStore(conf, filepath.Dir(natsConf))
		if err := server.Start(conf, workDir, exitCh); err != nil {
			log.Fatalf("Failed to start NATS server: %v", err)
		}
	}
	// requestRestart stops nats-server so the exit loop starts it again. It does nothing
	// while the wrapper shuts down or a restart is already under way.
	requestRestart := func(reason string) bool {
		restartMu.Lock()
		defer restartMu.Unlock()
		if shuttingDown {
			return false
		}
		if restartRequested {
			return true
		}
		log.Printf("Restarting nats-server: %s", reason)
		restartRequested = true
		if err := server.Stop(); err != nil {
			log.Printf("Stop for restart after change: %v", err)
			restartRequested = false
		}
		return restartRequested
	}
	applier.requestRestart = requestRestart

	// Forward SIGTERM and SIGINT (container stop) to nats-server, so it shuts down cleanly
	// and the wrapper exits with its status. Registered before the child starts.
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	go handleShutdown(sigCh, server, cancel, func() int {
		restartMu.Lock()
		defer restartMu.Unlock()
		shuttingDown = true
		return server.PID()
	})

	restartMu.Lock()
	if shuttingDown {
		// A signal arrived before the first start.
		restartMu.Unlock()
		log.Print("Shutdown requested before nats-server started, exiting")
		os.Exit(0)
	}
	startServerLocked()
	restartMu.Unlock()

	// JetStream account reconciliation: once after startup (accounts removed while the
	// wrapper was down), after each JWT change, and every reconcileInterval so a purge
	// grace period ends without another change.
	reconciler := newReconciler(ctx, natsConf, natsJWTDir)
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(reconcileStartDelay):
		}
		reconciler.Run(ctx, false)
		t := time.NewTicker(reconcileInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				reconciler.Run(ctx, true)
			}
		}
	}()

	debounce := 500 * time.Millisecond

	// tlsHash is the TLS dir content last handled; only the coalescer uses it.
	var tlsHash [32]byte
	if h, err := reload.TreeHash(natsTLSDir); err == nil {
		tlsHash = h
	}

	// syncClaims sends the JWT mount to the running server as claims. Runs never overlap,
	// and one waiting run is enough. A leaf restarts when the server could not apply a
	// delete claim; the restart prepares the resolver dir first, so the account is gone
	// after it. A server (hub) logs instead; it must run with allow_delete: true. An
	// account that leaves the mount with no delete claim was not deleted (for example its
	// last workload moved off this node): nats-server keeps it until its next start.
	var (
		claimsMu        sync.Mutex
		claimsReconcile bool
	)
	claimsCh := make(chan struct{}, 1)
	syncClaims := func(reconcile bool) {
		claimsMu.Lock()
		claimsReconcile = claimsReconcile || reconcile
		claimsMu.Unlock()
		select {
		case claimsCh <- struct{}{}:
		default:
		}
	}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-claimsCh:
			}
			claimsMu.Lock()
			reconcile := claimsReconcile
			claimsReconcile = false
			claimsMu.Unlock()
			res, err := syncer.Sync(ctx)
			if err != nil {
				log.Printf("ERROR: Claims: reading %s failed: %v", natsJWTMountDir, err)
			}
			leaf := config.GetNatsServerMode() == "leaf"
			switch {
			case leaf && len(res.NotApplied) > 0:
				requestRestart("delete claim not applied: " + strings.Join(res.NotApplied, ", "))
			case len(res.NotApplied) > 0:
				log.Printf("ERROR: Claims: nats-server keeps account %s: its delete claim was not applied", strings.Join(res.NotApplied, ", "))
			}
			if len(res.Removed) > 0 {
				log.Printf("Claims: account %s left %s without a delete claim; nats-server keeps it until a delete claim arrives or it restarts", strings.Join(res.Removed, ", "), natsJWTMountDir)
			}
			if reconcile {
				select {
				case <-ctx.Done():
					return
				case <-time.After(reconcileAfterReload):
				}
				reconciler.Run(ctx, false)
			}
		}
	}()

	// Coalescer: multiple watchers report a cause; one debounced reload runs, with reconcile+claims push only when jwt was a cause.
	var (
		coalescerMu     sync.Mutex
		coalescerCauses map[string]bool
		coalescerTimer  *time.Timer
		// handleMu keeps handler runs apart: a timer that fired while the next one was
		// set would otherwise run beside it.
		handleMu sync.Mutex
	)
	scheduleReload := func(cause string) {
		coalescerMu.Lock()
		defer coalescerMu.Unlock()
		if coalescerCauses == nil {
			coalescerCauses = make(map[string]bool)
		}
		coalescerCauses[cause] = true
		if coalescerTimer != nil {
			coalescerTimer.Stop()
		}
		coalescerTimer = time.AfterFunc(debounce, func() {
			handleMu.Lock()
			defer handleMu.Unlock()
			coalescerMu.Lock()
			causes := coalescerCauses
			coalescerCauses = nil
			coalescerTimer = nil
			coalescerMu.Unlock()
			// Only treat config as changed if file content actually changed (avoids unnecessary
			// reload/restart on ConfigMap re-render). A periodic resync checks every watched
			// path, but acts only on content that changed and can be read.
			jwtChanged := causes["jwt"]
			if causes["resync"] {
				if applier.filesChanged() {
					causes["config"] = true
				}
				if h, err := reload.TreeHash(natsTLSDir); err == nil && h != tlsHash {
					causes["tls"] = true
				}
				causes["jwt"] = true
			}
			if causes["config"] || causes["accounts"] {
				changed := applier.changed()
				causes["config"], causes["accounts"] = changed, changed
			}
			if causes["tls"] {
				if h, err := reload.TreeHash(natsTLSDir); err == nil {
					tlsHash = h
				}
			}
			restartMu.Lock()
			stopping := shuttingDown
			restartMu.Unlock()
			if stopping {
				return
			}
			// A config or accounts change is checked against the loaded config and then
			// reloaded, restarted or, when invalid, not applied. TLS files are reloaded with
			// SIGHUP unless a reload or restart already loaded them. nats-server reads
			// credentials files at each connect, so a creds change needs no signal. JWT
			// changes go to the running server as claims (syncClaims).
			leaf := config.GetNatsServerMode() == "leaf"
			applied := false
			if causes["config"] || causes["accounts"] {
				applied = applier.apply(ctx, leaf)
			}
			if !applied && causes["tls"] {
				if err := server.Reload(); err != nil {
					log.Printf("Reload after change: %v", err)
				}
			}
			if causes["creds"] && !causes["config"] && !causes["accounts"] && !causes["tls"] && !causes["jwt"] {
				log.Print("Credentials changed: nats-server reads them at the next connect, no reload needed")
			}
			if causes["jwt"] {
				// The JetStream reconcile follows a JWT change; the resync only re-sends claims.
				syncClaims(jwtChanged)
			}
		})
	}

	// Watchdog: restart nats-server, with a goroutine dump, when it stops routing messages.
	if interval := config.GetWatchdogInterval(); interval <= 0 {
		log.Printf("Watchdog: off (%s=0)", config.EnvNatsWatchdogInterval)
	} else if credsPath := config.GetNatsSysUserCredPath(); credsPath == "" {
		log.Printf("Watchdog: off, %s is unset", config.EnvNatsSysUserCredPath)
	} else {
		cfg := watchdog.Config{Interval: interval, Timeout: config.GetWatchdogTimeout(), Failures: config.GetWatchdogFailures()}
		prober := &watchdog.NATSProber{Server: natsClient()}
		limiter := &watchdog.RestartLimiter{Max: config.GetWatchdogMaxRestarts(), Window: config.GetWatchdogRestartWindow()}
		// probedPID is the child the current probe ran against. ready and onStall run
		// one after the other on the watchdog goroutine only.
		var probedPID int
		ready := func() bool {
			restartMu.Lock()
			defer restartMu.Unlock()
			probedPID = server.PID()
			return !restartRequested && !shuttingDown && probedPID != 0 && time.Since(lastStart) >= watchdogStartGrace
		}
		onStall := func(lastErr error) {
			pid := probedPID
			restartMu.Lock()
			defer restartMu.Unlock()
			// Check, flag and signal in one step, so the main loop can't restart the child in between.
			if shuttingDown {
				return
			}
			if restartRequested || server.PID() != pid {
				log.Print("Watchdog: nats-server is already restarting, not stopping it")
				return
			}
			if !limiter.Allow(time.Now()) {
				log.Printf("ERROR: Watchdog: nats-server not responding after %d probes (last error: %v), but it was already restarted %d times in %s; not restarting it again", cfg.Failures, lastErr, limiter.Max, limiter.Window)
				return
			}
			log.Printf("Watchdog: nats-server not responding after %d probes (last error: %v), restarting it", cfg.Failures, lastErr)
			restartRequested = true
			if err := server.DumpAndStop(pid); err != nil {
				log.Printf("Watchdog: %v", err)
				restartRequested = false
				return
			}
			// A child that doesn't exit after SIGQUIT (stuck in I/O, or a build that handles it) is killed.
			time.AfterFunc(watchdogKillAfter, func() {
				if server.PID() == pid {
					log.Printf("Watchdog: nats-server did not exit %s after SIGQUIT", watchdogKillAfter)
					if err := server.Kill(pid); err != nil {
						log.Printf("Watchdog: %v", err)
					}
				}
			})
		}
		log.Printf("Watchdog: probing %s every %s (timeout %s, restart after %d failures, at most %d restarts in %s)", prober.Server.URL, cfg.Interval, cfg.Timeout, cfg.Failures, limiter.Max, limiter.Window)
		go watchdog.Run(ctx, cfg, prober, ready, onStall)
	}

	// Watchers run under a supervisor that starts them when their path appears and again
	// after a failure. A periodic resync catches what a watcher missed.
	resync := func() { scheduleReload("resync") }
	confDir := filepath.Dir(natsConf)
	go watch.Supervise(ctx, "config", confDir, func(ctx context.Context) error {
		return watch.ConfigFile(ctx, natsConf, debounce, func() { scheduleReload("config") })
	}, resync)
	go watch.Supervise(ctx, "accounts", filepath.Dir(natsAccounts), func(ctx context.Context) error {
		return watch.ConfigFile(ctx, natsAccounts, debounce, func() { scheduleReload("accounts") })
	}, resync)
	go watch.Supervise(ctx, "tls", natsTLSDir, func(ctx context.Context) error {
		return watch.Dir(ctx, natsTLSDir, debounce, func() { scheduleReload("tls") })
	}, resync)
	go watch.Supervise(ctx, "jwt", natsJWTMountDir, func(ctx context.Context) error {
		return watch.Dir(ctx, natsJWTMountDir, debounce, func() { scheduleReload("jwt") })
	}, resync)
	go watch.Supervise(ctx, "creds", natsCredsDir, func(ctx context.Context) error {
		return watch.Dir(ctx, natsCredsDir, debounce, func() { scheduleReload("creds") })
	}, func() {})
	// Send the delete claims of the mount once the server runs.
	time.AfterFunc(reconcileStartDelay, func() { syncClaims(false) })
	go func() {
		t := time.NewTicker(resyncInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				resync()
			}
		}
	}()

	for {
		err := <-exitCh
		restartMu.Lock()
		if shuttingDown {
			code := exitCode(err)
			if restartRequested {
				// The child stopped for a restart we asked for, not because it failed.
				code = 0
			}
			restartMu.Unlock()
			log.Printf("NATS server stopped, wrapper exiting with status %d", code)
			os.Exit(code)
		}
		if restartRequested {
			restartRequested = false
			log.Print("NATS server stopped for restart, starting again")
			startServerLocked()
			restartMu.Unlock()
			continue
		}
		restartMu.Unlock()
		if err != nil {
			log.Printf("NATS server exited: %v", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
}

// handleShutdown waits for SIGTERM or SIGINT, then marks the wrapper as shutting down
// (begin returns the PID of the running child, or 0), stops the watchdog and the
// reconciler, and asks nats-server to shut down. If nats-server is still running after
// NATS_SHUTDOWN_TIMEOUT, or a second signal arrives, it sends SIGKILL. The exit loop in
// main exits once the child is gone.
func handleShutdown(sigCh <-chan os.Signal, server *nats.Server, cancel context.CancelFunc, begin func() int) {
	sig := <-sigCh
	pid := begin()
	cancel()
	timeout := config.GetShutdownTimeout()
	log.Printf("Received %s, stopping nats-server (timeout %s)", sig, timeout)
	if pid == 0 {
		// Between a stop and the next start: the exit loop sees the flag and exits.
		return
	}
	if err := server.Shutdown(pid, config.GetShutdownLameDuck()); err != nil {
		log.Printf("Shutdown: %v", err)
	}
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case sig := <-sigCh:
		log.Printf("Received %s again, killing nats-server", sig)
	case <-t.C:
		log.Printf("ERROR: nats-server still running %s after the shutdown signal, killing it", timeout)
	}
	if err := server.Kill(pid); err != nil {
		log.Printf("Shutdown: %v", err)
	}
}

// exitCode maps the child's exit to the wrapper's exit status: 0 for a clean exit, the
// child's status when it exited with one, and 1 otherwise (for example when killed).
func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() > 0 {
		return ee.ExitCode()
	}
	return 1
}

// fileSHA256 returns the SHA256 hash of the file at path, or an error if the file cannot be read.
func fileSHA256(path string) ([32]byte, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- config path from NATS_CONF contract
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(data), nil
}

// natsClient returns how the wrapper's own clients reach the local nats-server.
func natsClient() natsclient.Config {
	url, isDefault := config.GetNatsClientURL()
	return natsclient.Config{
		URL:       url,
		CAPath:    config.GetNatsCAPath(),
		CredsPath: config.GetNatsSysUserCredPath(),
		// The default URL is the loopback address, where plain text never leaves the host.
		PlainFallback: isDefault,
	}
}

// prepareStore moves the JetStream store aside when the server mode or the JetStream domain
// changed since the store was written, and deletes the stores that are no longer needed. In
// an encrypted store it also moves broken key files aside (see jsstore.RepairKeys). conf is
// the config nats-server starts with, workDir its working directory. An error is logged
// and nats-server starts with the store as it is.
func prepareStore(conf, workDir string) {
	store, ok := config.ReadJetStreamStore(conf, workDir)
	if !ok {
		return
	}
	mode := "server"
	if config.GetNatsServerMode() == "leaf" {
		mode = "leaf"
	}
	if store.Encrypted {
		// Last, on the store nats-server starts with.
		defer repairStoreKeys(store.Dir, store.Keys)
	}
	res, err := jsstore.Prepare(store.Dir, jsstore.State{Mode: mode, Domain: store.Domain}, time.Now())
	if err != nil {
		log.Printf("ERROR: JetStream store: checking %s for a mode or domain change: %v; starting with the store as it is", store.Dir, err)
		return
	}
	switch {
	case res.Discarded:
		log.Printf("JetStream store: changed from %s, starting with an empty store; the old one had no streams and is deleted", res.Reason)
	case res.MovedTo != "":
		log.Printf("JetStream store: changed from %s, starting with an empty store; the old one is kept in %s", res.Reason, res.MovedTo)
	}
	if len(res.Stale) == 0 {
		return
	}
	// In the background: a large store takes a while, and the start must not wait for it.
	go func() {
		for _, dir := range res.Stale {
			if err := os.RemoveAll(dir); err != nil {
				log.Printf("ERROR: JetStream store: deleting %s: %v", dir, err)
				continue
			}
			log.Printf("JetStream store: deleted %s", dir)
		}
	}()
}

// repairStoreKeys repairs the encryption key files that a power cut left empty and logs
// what it did.
func repairStoreKeys(storeDir string, keys []string) {
	repaired, err := jsstore.RepairKeys(storeDir, keys, time.Now())
	for _, dir := range repaired {
		log.Printf("WARNING: JetStream store: the encryption key file in %s was empty or cut short, probably by a power cut; moved it aside so that nats-server can start. Messages were not touched", dir)
	}
	if err != nil {
		log.Printf("ERROR: JetStream store: repairing encryption key files: %v", err)
	}
}

// newReconciler builds the JetStream account reconciler from the environment.
func newReconciler(ctx context.Context, serverConfPath, jwtDir string) *jspurge.Reconciler {
	r := &jspurge.Reconciler{
		StoreDir: func() string { return jetStreamStoreDir(ctx, serverConfPath) },
		JWTDir:   jwtDir,
		Enabled:  config.GetJetStreamPurge(),
		Grace:    config.GetJetStreamPurgeGrace(),
		// A long gap between checks (downtime, a clock jump) adds at most two intervals.
		MaxStep: 2 * reconcileInterval,
	}
	credsPath := config.GetNatsSysUserCredPath()
	if credsPath == "" {
		log.Printf("%s unset, JetStream data of removed accounts will not be purged", config.EnvNatsSysUserCredPath)
		return r
	}
	client := natsClient()
	r.ServerAccounts = func(ctx context.Context) (map[string]struct{}, error) {
		return jspurge.ServerAccounts(ctx, client)
	}
	r.Purge = func(ctx context.Context, account string) error {
		return jspurge.PurgeAccount(ctx, client, account)
	}
	log.Printf("JetStream purge: enabled=%t, grace=%s", r.Enabled, r.Grace)
	return r
}

// jetStreamStoreDir returns the JetStream store directory: NATS_JETSTREAM_STORE_DIR when
// set, else what the running nats-server reports on /varz, else the store_dir parsed
// from the server config.
func jetStreamStoreDir(ctx context.Context, serverConfPath string) string {
	if os.Getenv(config.EnvNatsJetStreamStoreDir) == "" {
		if port := config.GetNatsMonitorPort(); port > 0 {
			if v, err := reload.GetVarz(ctx, port); err == nil {
				if dir := v.JetStreamStoreDir(); dir != "" {
					return dir
				}
			}
		}
	}
	return config.GetJetStreamStoreDir(serverConfPath)
}
