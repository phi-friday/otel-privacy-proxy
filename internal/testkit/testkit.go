// Package testkit has helpers shared by the tests of several packages.
package testkit

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Must fails the test immediately on an error.
func Must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// ShortHome returns a home short enough for a Unix socket path, which t.TempDir often is not.
func ShortHome(t *testing.T) string {
	t.Helper()
	home, err := os.MkdirTemp("/tmp", "otel-") //nolint:usetesting // t.TempDir exceeds the socket path limit.
	Must(t, err)
	t.Cleanup(func() { Must(t, os.RemoveAll(home)) })
	return home
}

// Listen opens an ephemeral port on the IPv4 loopback address.
func Listen(t *testing.T) net.Listener {
	t.Helper()
	listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	Must(t, err)
	return listener
}

// ReadBody reads and closes a response body.
func ReadBody(t *testing.T, response *http.Response) string {
	t.Helper()
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	Must(t, err)
	return string(body)
}

// Log collects lines from concurrent writers.
type Log struct {
	mu    sync.Mutex
	lines []string
}

// Add appends a line.
func (l *Log) Add(line string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, line)
}

// Write implements [io.Writer] for loggers.
func (l *Log) Write(line []byte) (int, error) {
	l.Add(strings.TrimSuffix(string(line), "\n"))
	return len(line), nil
}

// Text returns all lines so far.
func (l *Log) Text() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

// WaitFor returns once a line contains text.
func (l *Log) WaitFor(t *testing.T, text string) {
	t.Helper()
	Eventually(t, "log line "+text, func() bool { return strings.Contains(l.Text(), text) })
}

// Eventually waits for a condition that has no event to wait for.
func Eventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	timeout := time.After(5 * time.Second)
	for !done() {
		select {
		case <-ticker.C:
		case <-timeout:
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// Certificate writes a self-signed certificate for the DNS names and its key.
func Certificate(t *testing.T, commonName string, dnsNames ...string) (cert, key string) {
	t.Helper()
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	Must(t, err)
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: commonName},
		DNSNames:              dnsNames,
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, private.Public(), private)
	Must(t, err)
	pkcs8, err := x509.MarshalPKCS8PrivateKey(private)
	Must(t, err)
	directory := t.TempDir()
	cert = filepath.Join(directory, "fullchain.pem")
	key = filepath.Join(directory, "privkey.pem")
	Must(t, os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600))
	Must(t, os.WriteFile(key, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}), 0o600))
	return cert, key
}

// Pool returns a pool that trusts only the certificate in the file.
func Pool(t *testing.T, cert string) *x509.CertPool {
	t.Helper()
	data, err := os.ReadFile(cert)
	Must(t, err)
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(data) {
		t.Fatal("no certificate in file")
	}
	return pool
}
