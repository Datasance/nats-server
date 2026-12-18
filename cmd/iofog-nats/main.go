package main

import (
	"context"
	"crypto/sha256"
	"log"
	"os"
	"sync"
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

	// Store initial config file hash so we only reload/restart when content actually changes (e.g. avoid ConfigMap re-render with same content).
	var (
		configHashMu   sync.Mutex
		lastConfigHash [32]byte
	)
	if h, err := fileSHA256(natsConf); err == nil {
		lastConfigHash = h
	}

	// Serialize JWT sync so startup and watcher never run SyncMountToJWT concurrently.
	var jwtSyncMu sync.Mutex
	// Sync JWT mount dir to JWT dir before starting nats-server (so writable dir is populated).
	if info, err := os.Stat(natsJWTMountDir); err == nil && info.IsDir() {
		jwtSyncMu.Lock()
		copied, removed, err := jwtcopy.SyncMountToJWT(natsJWTMountDir, natsJWTDir)
		jwtSyncMu.Unlock()
		if err != nil {
			log.Printf("JWT sync at startup failed: %v", err)
		} else {
			log.Printf("JWT sync at startup: copied=%d removed=%d (mount=%s -> jwt=%s)", copied, removed, natsJWTMountDir, natsJWTDir)
		}
	}

	server := new(nats.Server)
	exitCh := make(chan error, 1)
	var (
		restartMu        sync.Mutex
		restartRequested bool
		lastStart        time.Time
	)

	startServer := func() {
		// Set before Start, so the watchdog never sees a running child with an old start time.
		restartMu.Lock()
		lastStart = time.Now()
		restartMu.Unlock()
		if err := server.Start(natsConf, exitCh); err != nil {
			log.Fatalf("Failed to start NATS server: %v", err)
		}
	}
	startServer()

	// One-time JetStream account reconciliation after startup (e.g. purge accounts removed while process was down).
	go func() {
		time.Sleep(reconcileStartDelay)
		runJetStreamReconcile(natsConf, natsJWTDir)
	}()

	ctx := context.Background()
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
			if causes["config"] {
				if h, err := fileSHA256(natsConf); err != nil {
					// Read failed; assume changed so we still react
				} else {
					configHashMu.Lock()
					if h == lastConfigHash {
						causes["config"] = false
					} else {
						lastConfigHash = h
					}
					configHashMu.Unlock()
				}
			}
			if causes["jwt"] {
				jwtSyncMu.Lock()
				copied, removed, err := jwtcopy.SyncMountToJWT(natsJWTMountDir, natsJWTDir)
				jwtSyncMu.Unlock()
				if err != nil {
					log.Printf("JWT sync after mount dir change failed: %v", err)
				} else {
					log.Printf("JWT sync after change: copied=%d removed=%d", copied, removed)
				}
			}
			// Leaf supports reload only for TLS cert changes; server supports full reload.
			// For leaf with non-TLS changes (config, accounts, jwt, creds), SIGINT and restart so new config is loaded.
			if config.GetNatsServerMode() != "leaf" || causes["tls"] {
				if err := server.Reload(); err != nil {
					log.Printf("Reload after change: %v", err)
				}
			} else if config.GetNatsServerMode() == "leaf" && (causes["config"] || causes["accounts"] || causes["creds"]) {
				restartMu.Lock()
				restartRequested = true
				restartMu.Unlock()
				if err := server.Stop(); err != nil {
					log.Printf("Stop for restart after change: %v", err)
				}
			}
			if causes["jwt"] {
				go func() {
					time.Sleep(reconcileAfterReload)
					runJetStreamReconcile(natsConf, natsJWTDir)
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
			return !restartRequested && probedPID != 0 && time.Since(lastStart) >= watchdogStartGrace
		}
		onStall := func(lastErr error) {
			pid := probedPID
			restartMu.Lock()
			defer restartMu.Unlock()
			// Check, flag and signal in one step, so the main loop can't restart the child in between.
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
		r := restartRequested
		if r {
			restartRequested = false
		}
		restartMu.Unlock()
		if r {
			log.Print("NATS server stopped for restart, starting again")
			startServer()
			continue
		}
		if err != nil {
			log.Printf("NATS server exited: %v", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
}

// fileSHA256 returns the SHA256 hash of the file at path, or an error if the file cannot be read.
func fileSHA256(path string) ([32]byte, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- config path from NATS_CONF contract
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(data), nil
}

// runJetStreamReconcile computes accounts with JetStream data but not in the resolver, then purges each via the JetStream Account Purge API.
// Logs reconciliation start/skip and per-account purge result, inline with existing log style.
func runJetStreamReconcile(serverConfPath, jwtDir string) {
	storeDir := config.GetJetStreamStoreDir(serverConfPath)
	if storeDir == "" {
		log.Print("ERROR: JetStream store dir not set or unreadable, skipping account purge reconciliation")
		return
	}
	accountsWithJS, err := jspurge.AccountsFromJetStreamStore(storeDir)
	if err != nil {
		log.Printf("ERROR: JetStream account reconciliation failed to list store: %v", err)
		return
	}
	currentResolver, err := jspurge.AccountsFromJWTDir(jwtDir)
	if err != nil {
		log.Printf("ERROR: JetStream account reconciliation failed to list JWT dir: %v", err)
		return
	}
	toPurge := jspurge.ToPurge(accountsWithJS, currentResolver)
	credsPath := config.GetNatsSysUserCredPath()
	clientURL := config.GetNatsClientURL()

	log.Printf("JetStream account reconciliation: store_dir=%s, resolver_accounts=%d, to_purge=%d", storeDir, len(currentResolver), len(toPurge))
	if credsPath == "" {
		log.Print("NATS_SYS_USER_CRED_PATH unset, skipping purge API calls")
		return
	}
	ctx := context.Background()
	for _, account := range toPurge {
		if err := jspurge.PurgeAccount(ctx, clientURL, credsPath, account); err != nil {
			log.Printf("ERROR: JetStream account purge failed for %s: %v", account, err)
			continue
		}
		log.Printf("JetStream account purge initiated for %s", account)
	}
}
