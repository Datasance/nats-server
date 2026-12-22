package claimsync

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/eclipse-iofog/nats-server/internal/natsclient"
)

const (
	claimsUpdateSubject = "$SYS.REQ.CLAIMS.UPDATE"
	claimsDeleteSubject = "$SYS.REQ.CLAIMS.DELETE"
)

// NATSClient sends claims to nats-server as the system user. It connects on first use,
// keeps the connection, and connects again once it is closed.
type NATSClient struct {
	Server  natsclient.Config
	Timeout time.Duration

	mu sync.Mutex
	nc *nats.Conn
}

// Update sends an account JWT to $SYS.REQ.CLAIMS.UPDATE.
func (c *NATSClient) Update(ctx context.Context, accountJWT []byte) (*Reply, error) {
	return c.request(ctx, claimsUpdateSubject, accountJWT)
}

// Delete sends an operator-signed delete claim to $SYS.REQ.CLAIMS.DELETE.
func (c *NATSClient) Delete(ctx context.Context, deleteClaim []byte) (*Reply, error) {
	return c.request(ctx, claimsDeleteSubject, deleteClaim)
}

// Close closes the connection.
func (c *NATSClient) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.nc != nil {
		c.nc.Close()
		c.nc = nil
	}
}

func (c *NATSClient) conn() (*nats.Conn, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.nc != nil && !c.nc.IsClosed() {
		return c.nc, nil
	}
	// The connection closes when nats-server restarts, so a request fails at once instead
	// of waiting for its timeout, and a sync never holds up the restart.
	nc, err := c.Server.Connect(nats.Name("iofog-nats claims"))
	if err != nil {
		return nil, err
	}
	c.nc = nc
	return nc, nil
}

func (c *NATSClient) request(ctx context.Context, subject string, payload []byte) (*Reply, error) {
	nc, err := c.conn()
	if err != nil {
		return nil, err
	}
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	msg, err := nc.RequestWithContext(ctx, subject, payload)
	if err != nil {
		return nil, err
	}
	var r Reply
	if err := json.Unmarshal(msg.Data, &r); err != nil {
		return nil, fmt.Errorf("unreadable answer: %w", err)
	}
	return &r, nil
}
