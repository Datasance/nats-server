package jspurge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
)

// PendingFileName is the file, in the JetStream store directory, that records since when
// each account has been missing from the resolver. It survives restarts, so the grace
// period does not start again after each one.
const PendingFileName = ".iofog-nats-purge-pending.json"

const claimsListSubject = "$SYS.REQ.CLAIMS.LIST"

// Pending tracks accounts that have JetStream data but are missing from the resolver,
// and reports those missing for at least Grace as due for a purge.
//
// The missing time is counted between checks, not from a stored start time: each check
// adds the time since the previous one, at most MaxStep and never a negative value. A
// wall clock that jumps (an edge device that boots with a stale clock and is then
// corrected by NTP) or a long downtime therefore never shortens the grace period.
type Pending struct {
	Path    string        // state file
	Grace   time.Duration // time an account must stay missing before it is purged
	MaxStep time.Duration // most time one check adds; 0 means no limit

	mu sync.Mutex
}

type pendingState struct {
	Accounts map[string]*pendingAccount `json:"accounts"`
}

type pendingAccount struct {
	FirstSeen  time.Time     `json:"first_seen"` // for operators; not used for the decision
	LastSeen   time.Time     `json:"last_seen"`  // time of the previous check
	MissingFor time.Duration `json:"missing_ns"` // counted missing time, in nanoseconds
}

// Observation is the result of Pending.Observe. All lists are sorted.
type Observation struct {
	Due     []string // missing for at least Grace: purge these
	New     []string // seen missing for the first time
	Waiting int      // missing, but for less than Grace (New included)
}

// Observe records the accounts that are missing now and forgets accounts that are no
// longer missing. It never reports an account seen missing for the first time as due.
func (p *Pending) Observe(missing []string, now time.Time) (Observation, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var obs Observation
	st, err := p.load()
	if err != nil {
		return obs, err
	}
	next := make(map[string]*pendingAccount, len(missing))
	for _, acc := range missing {
		pa, ok := st.Accounts[acc]
		if !ok || pa == nil {
			next[acc] = &pendingAccount{FirstSeen: now, LastSeen: now}
			obs.New = append(obs.New, acc)
			obs.Waiting++
			continue
		}
		step := max(now.Sub(pa.LastSeen), 0)
		if p.MaxStep > 0 {
			step = min(step, p.MaxStep)
		}
		pa.MissingFor += step
		pa.LastSeen = now
		next[acc] = pa
		if pa.MissingFor >= p.Grace {
			obs.Due = append(obs.Due, acc)
		} else {
			obs.Waiting++
		}
	}
	slices.Sort(obs.Due)
	slices.Sort(obs.New)
	st.Accounts = next
	return obs, p.save(st)
}

func (p *Pending) load() (*pendingState, error) {
	st := &pendingState{Accounts: map[string]*pendingAccount{}}
	data, err := os.ReadFile(p.Path) // #nosec G304 -- fixed file name under the JetStream store dir
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, st); err != nil {
		return nil, fmt.Errorf("read %s: %w", p.Path, err)
	}
	if st.Accounts == nil {
		st.Accounts = map[string]*pendingAccount{}
	}
	return st, nil
}

// save writes the state through a temporary file and a rename, so a crash never
// leaves a half-written file. An empty state removes the file.
func (p *Pending) save(st *pendingState) error {
	if len(st.Accounts) == 0 {
		if err := os.Remove(p.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p.Path), PendingFileName+".tmp-*")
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
	return os.Rename(tmp.Name(), p.Path)
}

// ServerAccounts asks the running server for the accounts its resolver holds
// ($SYS.REQ.CLAIMS.LIST), with the system user credentials.
func ServerAccounts(ctx context.Context, natsURL, credsPath string) (map[string]struct{}, error) {
	var opts []nats.Option
	if credsPath != "" {
		opts = append(opts, nats.UserCredentials(credsPath))
	}
	nc, err := nats.Connect(natsURL, opts...)
	if err != nil {
		return nil, err
	}
	defer nc.Close()
	reqCtx, cancel := context.WithTimeout(ctx, purgeRequestTimeout)
	defer cancel()
	msg, err := nc.RequestWithContext(reqCtx, claimsListSubject, nil)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Data  []string  `json:"data"`
		Error *APIError `json:"error,omitempty"`
	}
	if err := json.Unmarshal(msg.Data, &resp); err != nil {
		return nil, err
	}
	if resp.Error != nil {
		return nil, resp.Error
	}
	out := make(map[string]struct{}, len(resp.Data))
	for _, a := range resp.Data {
		out[a] = struct{}{}
	}
	return out, nil
}
