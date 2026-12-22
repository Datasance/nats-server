// Package natsclient connects the wrapper's own clients (claims, purge, reload request,
// watchdog) to the local nats-server, with TLS when a CA is configured.
package natsclient

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"

	"github.com/nats-io/nats.go"
)

const (
	tlsScheme   = "tls://"
	plainScheme = "nats://"
)

// Config says how to reach the server.
type Config struct {
	// URL is the server URL. tls:// accepts nothing but TLS. nats:// uses TLS only when
	// the server requires it.
	URL string
	// CAPath is a PEM file with the CA certificates that sign the server certificate. It
	// is read again at every TLS handshake. Empty means the system CAs.
	CAPath string
	// CredsPath is the user credentials file; empty means none.
	CredsPath string
	// PlainFallback connects without TLS when URL is tls:// and the server offers no TLS
	// at all. A failed TLS handshake or an untrusted certificate never falls back. Set it
	// only for a server on the same host.
	PlainFallback bool
}

var logPlainOnce sync.Once

// Connect connects with c and opts, only to the server in c.URL: never to a cluster peer
// the server advertises. The connection closes when it is lost and doesn't reconnect,
// because the server may have gained or lost TLS in a restart; call Connect again.
func (c Config) Connect(opts ...nats.Option) (*nats.Conn, error) {
	all := append([]nats.Option{nats.IgnoreDiscoveredServers(), nats.NoReconnect()}, opts...)
	if c.CredsPath != "" {
		all = append(all, nats.UserCredentials(c.CredsPath))
	}
	if c.CAPath != "" {
		all = append(all, rootCA(c.CAPath))
	}
	nc, err := nats.Connect(c.URL, all...)
	if !c.PlainFallback || !errors.Is(err, nats.ErrSecureConnWanted) {
		return nc, err
	}
	logPlainOnce.Do(func() {
		log.Printf("The local nats-server offers no TLS on %s, connecting without it", strings.TrimPrefix(c.URL, tlsScheme))
	})
	return nats.Connect(plainScheme+strings.TrimPrefix(c.URL, tlsScheme), all...)
}

// rootCA trusts the CA certificates in path. Unlike nats.RootCAs it doesn't force TLS, so
// a nats:// URL still works with a server that has none, and a missing file is an error
// only when a TLS handshake needs it.
func rootCA(path string) nats.Option {
	return func(o *nats.Options) error {
		if o.TLSConfig == nil {
			o.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		}
		o.RootCAsCB = func() (*x509.CertPool, error) {
			pem, err := os.ReadFile(path) // #nosec G304 -- NATS_CA_PATH contract path
			if err != nil {
				return nil, fmt.Errorf("read CA: %w", err)
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(pem) {
				return nil, fmt.Errorf("no CA certificate in %s", path)
			}
			return pool, nil
		}
		return nil
	}
}
