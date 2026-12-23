package jspurge

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Reconciler purges the JetStream data of accounts that are no longer in the resolver.
// An account is purged only when all of these hold:
//   - it has a directory in the JetStream store but no JWT file in the resolver directory;
//   - the running nats-server does not hold its JWT either ($SYS.REQ.CLAIMS.LIST), so a
//     resolver directory that differs from JWTDir never causes a purge;
//   - it has been missing for at least Grace, across restarts (see Pending).
//
// Purging is not reversible, so every doubt (an unreadable directory or state file, no
// answer from the server) skips the purge and logs an error.
type Reconciler struct {
	StoreDir func() string // JetStream store_dir, read on each run; "" when unknown
	JWTDir   string        // resolver directory
	Enabled  bool          // false: report missing accounts, never purge
	Grace    time.Duration // 0 purges at once
	MaxStep  time.Duration // most missing time one run adds (see Pending); 0 means no limit

	// ServerAccounts returns the accounts the running nats-server's resolver holds.
	ServerAccounts func(ctx context.Context) (map[string]struct{}, error)
	// Purge starts the JetStream purge of one account.
	Purge func(ctx context.Context, account string) error
	// Now returns the current time; nil means time.Now.
	Now func() time.Time

	mu      sync.Mutex
	lastErr string // last error logged by a quiet run, to log a repeating error once
}

// Run reconciles once. Runs never overlap. With quiet set, a run that finds no missing
// account logs nothing.
func (r *Reconciler) Run(ctx context.Context, quiet bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	storeDir := r.StoreDir()
	if storeDir == "" {
		if quiet {
			return
		}
		log.Print("ERROR: JetStream store dir not set or unreadable, skipping account purge reconciliation")
		return
	}
	accountsWithJS, err := AccountsFromJetStreamStore(storeDir)
	if err != nil {
		log.Printf("ERROR: JetStream account reconciliation failed to list store: %v", err)
		return
	}
	resolver, err := AccountsFromJWTDir(r.JWTDir)
	if err != nil {
		log.Printf("ERROR: JetStream account reconciliation failed to list JWT dir: %v", err)
		return
	}
	missing := ToPurge(accountsWithJS, resolver)
	pending := &Pending{Path: filepath.Join(storeDir, PendingFileName), Grace: r.Grace, MaxStep: r.MaxStep}

	if !quiet || len(missing) > 0 {
		log.Printf("JetStream account reconciliation: store_dir=%s, resolver_accounts=%d, without_jwt=%d", storeDir, len(resolver), len(missing))
	}
	if len(missing) == 0 {
		// Forget accounts that came back.
		if _, err := pending.Observe(nil, r.now()); err != nil {
			log.Printf("ERROR: JetStream purge state: %v", err)
		}
		return
	}
	if !r.Enabled {
		log.Printf("JetStream purge is off: not purging %s", strings.Join(missing, ", "))
		return
	}
	if r.ServerAccounts == nil || r.Purge == nil {
		log.Print("No system user credentials, not purging")
		return
	}

	held, err := r.ServerAccounts(ctx)
	if err != nil {
		r.logError(quiet, fmt.Sprintf("ERROR: JetStream purge skipped, nats-server did not list its accounts ($SYS.REQ.CLAIMS.LIST needs the full or cache resolver): %v", err))
		return
	}
	var confirmed, listed []string
	for _, acc := range missing {
		if _, ok := held[acc]; ok {
			listed = append(listed, acc)
			continue
		}
		confirmed = append(confirmed, acc)
	}
	if len(listed) > 0 {
		r.logError(quiet, fmt.Sprintf("ERROR: the nats-server resolver lists %s, but %s has no JWT file for it; not purging (check that the resolver dir is %s)", strings.Join(listed, ", "), r.JWTDir, r.JWTDir))
	}

	var due []string
	if r.Grace <= 0 {
		due = confirmed
		if _, err := pending.Observe(nil, r.now()); err != nil {
			log.Printf("ERROR: JetStream purge state: %v", err)
		}
	} else {
		obs, err := pending.Observe(confirmed, r.now())
		if err != nil {
			r.logError(quiet, fmt.Sprintf("ERROR: JetStream purge skipped, cannot use its state file: %v (delete the file to start the grace period again)", err))
			return
		}
		for _, acc := range obs.New {
			log.Printf("JetStream account %s has no JWT, purging its data in %s unless it comes back", acc, r.Grace)
		}
		due = obs.Due
	}
	for _, acc := range due {
		if err := r.Purge(ctx, acc); err != nil {
			log.Printf("ERROR: JetStream account purge failed for %s: %v", acc, err)
			continue
		}
		// The account stays in the state file until its store directory is gone, so a
		// purge that did not finish is retried on the next run. A clustered nats-server
		// leaves the directory of an account that had no streams any more.
		removed, err := removeEmptyTree(filepath.Join(storeDir, "jetstream", acc))
		if err != nil {
			log.Printf("ERROR: JetStream account %s: removing its empty directory: %v", acc, err)
		}
		if removed {
			log.Printf("JetStream account %s has no data left, removed its empty directory", acc)
			continue
		}
		log.Printf("JetStream account purge initiated for %s", acc)
	}
}

// logError logs msg, except in a quiet run that repeats the error logged last.
func (r *Reconciler) logError(quiet bool, msg string) {
	if quiet && msg == r.lastErr {
		return
	}
	r.lastErr = msg
	log.Print(msg)
}

func (r *Reconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// removeEmptyTree removes dir when there are only directories in it, and reports whether
// it did. It never removes a file: os.Remove refuses a directory that got one meanwhile.
func removeEmptyTree(dir string) (bool, error) {
	var dirs []string
	hasFile := false
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			hasFile = true
			return filepath.SkipAll
		}
		dirs = append(dirs, path)
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil // nats-server is deleting it, or has done so
	}
	if err != nil || hasFile {
		return false, err
	}
	for _, d := range slices.Backward(dirs) { // children first
		if err := os.Remove(d); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
	}
	return true, nil
}
