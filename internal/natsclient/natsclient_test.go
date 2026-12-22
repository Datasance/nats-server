package natsclient

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

// newCert returns a self-signed certificate for 127.0.0.1 and the path of its PEM file.
func newCert(t *testing.T) (tls.Certificate, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, path
}

// startServer runs a server that speaks enough of the NATS protocol to connect: info is
// the TLS part of its INFO line. It returns host:port.
func startServer(t *testing.T, info string, cert *tls.Certificate) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go serve(c, info, cert)
		}
	}()
	return l.Addr().String()
}

func serve(c net.Conn, info string, cert *tls.Certificate) {
	defer c.Close()
	_, _ = fmt.Fprintf(c, "INFO {\"server_id\":\"T\",\"max_payload\":1024,\"proto\":1%s}\r\n", info)
	br := bufio.NewReader(c)
	first, err := br.Peek(1)
	if err != nil {
		return
	}
	rw := c
	if first[0] == 0x16 { // a TLS ClientHello
		if cert == nil {
			return
		}
		rw = tls.Server(&peeked{Conn: c, r: br}, &tls.Config{Certificates: []tls.Certificate{*cert}, MinVersion: tls.VersionTLS12})
		br = bufio.NewReader(rw)
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return
		}
		if strings.HasPrefix(line, "PING") {
			_, _ = rw.Write([]byte("PONG\r\n"))
		}
	}
}

type peeked struct {
	net.Conn
	r *bufio.Reader
}

func (p *peeked) Read(b []byte) (int, error) { return p.r.Read(b) }

func TestConnect(t *testing.T) {
	const (
		none      = ""
		available = `,"tls_available":true` // TLS offered, not required
		required  = `,"tls_required":true`
		// A cluster peer that refuses connections, as during a rolling restart.
		peer = `,"cluster":"c","connect_urls":["127.0.0.1:1"]`
	)
	cert, ca := newCert(t)
	_, otherCA := newCert(t)
	missing := filepath.Join(t.TempDir(), "ca.crt")
	tests := []struct {
		name, scheme, info, ca string
		fallback               bool
		wantTLS                bool
		wantErr                bool
		wantErrIs              error
	}{
		{name: "tls offered", scheme: "tls://", info: available, ca: ca, fallback: true, wantTLS: true},
		{name: "tls required", scheme: "tls://", info: required, ca: ca, fallback: true, wantTLS: true},
		{name: "server without TLS, fallback", scheme: "tls://", info: none, ca: ca, fallback: true},
		{name: "server without TLS, fallback, no CA file yet", scheme: "tls://", info: none, ca: missing, fallback: true},
		{name: "server without TLS in a cluster, fallback", scheme: "tls://", info: none + peer, ca: ca, fallback: true},
		{name: "server without TLS, no fallback", scheme: "tls://", info: none, ca: ca, wantErr: true, wantErrIs: nats.ErrSecureConnWanted},
		{name: "untrusted certificate never falls back", scheme: "tls://", info: available, ca: otherCA, fallback: true, wantErr: true},
		{name: "missing CA never falls back", scheme: "tls://", info: available, ca: missing, fallback: true, wantErr: true},
		{name: "nats scheme, server without TLS", scheme: "nats://", info: none, ca: ca},
		{name: "nats scheme, TLS required", scheme: "nats://", info: required, ca: ca, wantTLS: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			addr := startServer(t, tt.info, &cert)
			nc, err := Config{URL: tt.scheme + addr, CAPath: tt.ca, PlainFallback: tt.fallback}.Connect(nats.Timeout(5 * time.Second))
			if tt.wantErr {
				if err == nil {
					nc.Close()
					t.Fatal("connected, want an error")
				}
				if tt.wantErrIs != nil && !errors.Is(err, tt.wantErrIs) {
					t.Fatalf("err = %v, want %v", err, tt.wantErrIs)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer nc.Close()
			if got := nc.Servers(); len(got) != 1 {
				t.Fatalf("server pool = %v, want only the local server", got)
			}
			_, tlsErr := nc.TLSConnectionState()
			if (tlsErr == nil) != tt.wantTLS {
				t.Fatalf("TLS = %t, want %t", tlsErr == nil, tt.wantTLS)
			}
		})
	}
}
