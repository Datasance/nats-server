package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/eclipse-iofog/nats-server/internal/claimspush"
	"github.com/eclipse-iofog/nats-server/internal/config"
	"github.com/eclipse-iofog/nats-server/internal/jspurge"
	"github.com/eclipse-iofog/nats-server/internal/jwtcopy"
	"github.com/eclipse-iofog/nats-server/internal/nats"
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

	// Serialize JWT sync so startup and watcher never run SyncMountToJWT concurrently.
	// mountAccounts is the set of account JWTs in the mount after the last sync; an
	// account that leaves it was removed by the Controller.
	var (
		jwtSyncMu     sync.Mutex
		mountAccounts map[string]struct{}
	)
	// syncJWTs syncs the mount into the resolver dir and returns the accounts that left the
	// mount since the last sync. An empty or unreadable mount changes nothing.
	syncJWTs := func(when string) (removedAccounts []string) {
		jwtSyncMu.Lock()
		defer jwtSyncMu.Unlock()
		copied, removed, err := jwtcopy.SyncMountToJWT(natsJWTMountDir, natsJWTDir)
		if err != nil {
			log.Printf("JWT sync %s failed: %v", when, err)
			return nil
		}
		log.Printf("JWT sync %s: copied=%d removed=%d (mount=%s -> jwt=%s)", when, copied, removed, natsJWTMountDir, natsJWTDir)
		names, err := jwtcopy.ListJWTNames(natsJWTMountDir)
		if err != nil || len(names) == 0 {
			return nil
		}
		now := make(map[string]struct{}, len(names))
		for _, n := range names {
			now[n] = struct{}{}
		}
		for n := range mountAccounts {
			if _, ok := now[n]; !ok {
				removedAccounts = append(removedAccounts, strings.TrimSuffix(n, ".jwt"))
			}
		}
		mountAccounts = now
		return removedAccounts
	}
	// Sync JWT mount dir to JWT dir before starting nats-server (so writable dir is populated).
	if info, err := os.Stat(natsJWTMountDir); err == nil && info.IsDir() {
		syncJWTs("at startup")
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
		conf, workDir := applier.startConfig(ctx)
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
	reconciler := newReconciler(natsConf, natsJWTDir)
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

	// Coalescer: multiple watchers report a cause; one debounced reload runs, with reconcile+claims push only when jwt was a cause.
	var (
		coalescerMu     sync.Mutex
		coalescerCauses map[string]bool
		coalescerTimer  *time.Timer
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
			coalescerMu.Lock()
			causes := coalescerCauses
			coalescerCauses = nil
			coalescerTimer = nil
			coalescerMu.Unlock()
			// Only treat config as changed if file content actually changed (avoids unnecessary reload/restart on ConfigMap re-render).
			if causes["config"] || causes["accounts"] {
				changed := applier.changed()
				causes["config"], causes["accounts"] = changed, changed
			}
			var removedAccounts []string
			if causes["jwt"] {
				removedAccounts = syncJWTs("after change")
			}
			restartMu.Lock()
			stopping := shuttingDown
			restartMu.Unlock()
			if stopping {
				return
			}
			// A config or accounts change is checked against the loaded config and then
			// reloaded, restarted or, when invalid, not applied. A leaf also restarts when an
			// account left the JWT mount: nats-server keeps a removed account loaded until it
			// restarts. TLS files are reloaded with SIGHUP unless a reload or restart already
			// loaded them. nats-server reads credentials files at each connect, so a creds
			// change needs no signal.
			leaf := config.GetNatsServerMode() == "leaf"
			applied := false
			if causes["config"] || causes["accounts"] {
				applied = applier.apply(ctx, leaf)
			}
			if leaf && len(removedAccounts) > 0 {
				applied = requestRestart("account removed: "+strings.Join(removedAccounts, ", ")) || applied
			}
			if !applied && (causes["tls"] || (!leaf && causes["jwt"])) {
				if err := server.Reload(); err != nil {
					log.Printf("Reload after change: %v", err)
				}
			}
			if causes["creds"] && !causes["config"] && !causes["accounts"] && !causes["tls"] && !causes["jwt"] {
				log.Print("Credentials changed: nats-server reads them at the next connect, no reload needed")
			}
			if causes["jwt"] {
				go func() {
					time.Sleep(reconcileAfterReload)
					reconciler.Run(ctx, false)
					credsPath := config.GetNatsSysUserCredPath()
					clientURL := config.GetNatsClientURL()
					claimspush.PushAccountJWTs(ctx, natsJWTDir, clientURL, credsPath, 10*time.Second)
				}()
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
		prober := &watchdog.NATSProber{URL: config.GetNatsClientURL(), CredsPath: credsPath}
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
		log.Printf("Watchdog: probing %s every %s (timeout %s, restart after %d failures, at most %d restarts in %s)", prober.URL, cfg.Interval, cfg.Timeout, cfg.Failures, limiter.Max, limiter.Window)
		go watchdog.Run(ctx, cfg, prober, ready, onStall)
	}

	// Watch server config file; on change trigger coalesced reload
	go watch.ConfigFile(ctx, natsConf, debounce, func() { scheduleReload("config") })

	// Watch account config file if it exists
	if watch.FileExists(natsAccounts) {
		go watch.ConfigFile(ctx, natsAccounts, debounce, func() { scheduleReload("accounts") })
	}

	// Watch TLS directory if it exists
	if info, err := os.Stat(natsTLSDir); err == nil && info.IsDir() {
		go watch.Dir(ctx, natsTLSDir, debounce, func() { scheduleReload("tls") })
	}

	// Watch JWT mount directory if it exists; on change sync to JWT dir, coalesced reload/restart, then reconcile and claims push
	if info, err := os.Stat(natsJWTMountDir); err == nil && info.IsDir() {
		go watch.Dir(ctx, natsJWTMountDir, debounce, func() { scheduleReload("jwt") })
	}

	// Watch creds directory if it exists
	if info, err := os.Stat(natsCredsDir); err == nil && info.IsDir() {
		go watch.Dir(ctx, natsCredsDir, debounce, func() { scheduleReload("creds") })
	}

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

// newReconciler builds the JetStream account reconciler from the environment.
func newReconciler(serverConfPath, jwtDir string) *jspurge.Reconciler {
	r := &jspurge.Reconciler{
		StoreDir: func() string { return config.GetJetStreamStoreDir(serverConfPath) },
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
	clientURL := config.GetNatsClientURL()
	r.ServerAccounts = func(ctx context.Context) (map[string]struct{}, error) {
		return jspurge.ServerAccounts(ctx, clientURL, credsPath)
	}
	r.Purge = func(ctx context.Context, account string) error {
		return jspurge.PurgeAccount(ctx, clientURL, credsPath, account)
	}
	log.Printf("JetStream purge: enabled=%t, grace=%s", r.Enabled, r.Grace)
	return r
}
