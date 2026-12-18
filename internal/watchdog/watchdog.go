// Package watchdog checks that the running nats-server still routes messages and
// reports a stall when several probes in a row fail.
package watchdog

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
)

// Prober runs one liveness probe against the server.
type Prober interface {
	Probe(ctx context.Context) error
}

// Config sets how often the watchdog probes and when it reports a stall.
type Config struct {
	Interval time.Duration // time between probes; must be > 0
	Timeout  time.Duration // limit for one probe
	Failures int           // failed probes in a row that make a stall
}

// Run probes every cfg.Interval while ready returns true. Failures only count once a
// probe has passed since the watchdog was last not ready (armed), so a probe that can
// never pass, such as one with wrong credentials, never restarts a healthy server.
// After cfg.Failures failed probes in a row it calls onStall once and disarms.
// A probe skipped because ready returned false resets the count and disarms.
// Run returns when ctx is canceled.
func Run(ctx context.Context, cfg Config, p Prober, ready func() bool, onStall func(lastErr error)) {
	failures := 0
	armed := false
	warnedUnarmed := false
	t := time.NewTicker(cfg.Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if !ready() {
			failures, armed = 0, false
			continue
		}
		pctx, cancel := context.WithTimeout(ctx, cfg.Timeout)
		err := p.Probe(pctx)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			if failures > 0 {
				log.Printf("Watchdog: nats-server responds again after %d failed probe(s)", failures)
			}
			if !armed {
				log.Print("Watchdog: first probe passed, watching nats-server")
			}
			failures, armed, warnedUnarmed = 0, true, false
			continue
		}
		if !armed {
			if !warnedUnarmed {
				log.Printf("Watchdog: probe failed before any probe passed, not counting it (check the system user credentials and NATS_CLIENT_URL): %v", err)
				warnedUnarmed = true
			}
			continue
		}
		failures++
		log.Printf("Watchdog: probe %d/%d failed: %v", failures, cfg.Failures, err)
		if failures >= cfg.Failures {
			failures, armed = 0, false
			onStall(err)
		}
	}
}

// NATSProber probes a nats-server with one long-lived client connection.
// Each probe publishes to its own subscription and waits for the message, then
// asks the server for CONNZ, which touches every client connection.
type NATSProber struct {
	URL       string
	CredsPath string

	mu    sync.Mutex
	nc    *nats.Conn
	echo  *nats.Subscription
	inbox string
	seq   uint64
}

// Probe implements Prober.
func (p *NATSProber) Probe(ctx context.Context) error {
	nc, echo, inbox, err := p.conn(ctx)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	// A numbered payload, so a late message from an earlier probe doesn't pass this one.
	p.mu.Lock()
	p.seq++
	want := strconv.FormatUint(p.seq, 10)
	p.mu.Unlock()
	if err := nc.Publish(inbox, []byte(want)); err != nil {
		return fmt.Errorf("publish: %w", err)
	}
	for {
		msg, err := echo.NextMsgWithContext(ctx)
		if err != nil {
			return fmt.Errorf("own message not delivered: %w", err)
		}
		if string(msg.Data) == want {
			break
		}
	}
	id := nc.ConnectedServerId()
	if id == "" {
		return errors.New("no server id on the connection")
	}
	if _, err := nc.RequestWithContext(ctx, "$SYS.REQ.SERVER."+id+".CONNZ", []byte(`{"limit":1}`)); err != nil {
		return fmt.Errorf("CONNZ request: %w", err)
	}
	return nil
}

// conn returns the probe connection, connecting first when there is none.
func (p *NATSProber) conn(ctx context.Context) (*nats.Conn, *nats.Subscription, string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.nc != nil && !p.nc.IsClosed() {
		return p.nc, p.echo, p.inbox, nil
	}
	timeout := 5 * time.Second
	if dl, ok := ctx.Deadline(); ok {
		timeout = time.Until(dl)
	}
	opts := []nats.Option{
		nats.Name("iofog-nats-watchdog"),
		nats.Timeout(timeout),
		nats.MaxReconnects(-1),
		nats.ReconnectWait(time.Second),
	}
	if p.CredsPath != "" {
		opts = append(opts, nats.UserCredentials(p.CredsPath))
	}
	nc, err := nats.Connect(p.URL, opts...)
	if err != nil {
		return nil, nil, "", err
	}
	inbox := nats.NewInbox()
	echo, err := nc.SubscribeSync(inbox)
	if err != nil {
		nc.Close()
		return nil, nil, "", err
	}
	p.nc, p.echo, p.inbox = nc, echo, inbox
	return nc, echo, inbox, nil
}

// Close closes the probe connection.
func (p *NATSProber) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.nc != nil {
		p.nc.Close()
		p.nc = nil
	}
}

// RestartLimiter stops watchdog restarts that keep coming back, so a recurring fault
// shows up as an incident instead of a server that restarts every few minutes.
type RestartLimiter struct {
	Max    int           // restarts allowed within Window; 0 means no limit
	Window time.Duration // sliding window

	mu    sync.Mutex
	times []time.Time
}

// Allow records a restart at now and reports whether it is within the limit.
// A refused restart is not recorded.
func (l *RestartLimiter) Allow(now time.Time) bool {
	if l.Max <= 0 {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	kept := l.times[:0]
	for _, t := range l.times {
		if now.Sub(t) < l.Window {
			kept = append(kept, t)
		}
	}
	l.times = kept
	if len(l.times) >= l.Max {
		return false
	}
	l.times = append(l.times, now)
	return true
}
