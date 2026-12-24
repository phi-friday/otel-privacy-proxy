package service

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/phi-friday/otel-privacy-proxy/internal/proxy"
)

const security = "/usr/bin/security"

// Trust makes this account's browsers accept the generated certificate. macOS asks the user to confirm.
// An empty domain selects the only generated certificate.
func (m *Manager) Trust(ctx context.Context, domain string) error {
	path, _, err := generatedCA(domain)
	if err != nil {
		return err
	}
	if !m.security(ctx, "add-trusted-cert", "-r", "trustRoot", "-p", "ssl", "-k", m.keychain(), path) {
		return errors.New("the CA is not trusted; confirm the macOS prompt, or ask your administrator if a policy blocks it")
	}
	fmt.Fprintln(m.stdout, "Trusted the local CA. Quit and reopen the browser.")
	return nil
}

// Untrust removes the CA and its trust settings from this account's keychain. The certificate files stay.
func (m *Manager) Untrust(ctx context.Context, domain string) error {
	_, ca, err := generatedCA(domain)
	if err != nil {
		return err
	}
	fingerprint := fmt.Sprintf("%X", sha256.Sum256(ca.Raw))
	if !m.security(ctx, "delete-certificate", "-Z", fingerprint, "-t", m.keychain()) {
		return errors.New("cannot remove the CA from the login keychain; it may not be installed")
	}
	fmt.Fprintln(m.stdout, "Removed the local CA from the login keychain.")
	return nil
}

func (m *Manager) keychain() string {
	return filepath.Join(m.home, "Library/Keychains/login.keychain-db")
}

func (m *Manager) security(ctx context.Context, args ...string) bool {
	done, err := m.run(ctx, command{name: security, args: args, stdout: m.stdout, stderr: m.stderr})
	return err == nil && done.code == 0
}

// generatedCA returns the CA of a generated certificate only if it cannot sign other domains.
func generatedCA(domain string) (string, *x509.Certificate, error) {
	config, err := proxy.Config{Domain: domain}.WithGeneratedCertificate()
	if err != nil {
		return "", nil, err
	}
	if config.Domain == "" {
		return "", nil, errors.New("no certificate found; run ./generate-certs.sh <domain>")
	}
	errReissue := errors.New("the certificate has no CA limited to its domain; " +
		"move its directory out of certs/ and reissue it with ./generate-certs.sh <domain>")
	data, err := os.ReadFile(config.GeneratedCA())
	if err != nil {
		return "", nil, errReissue
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return "", nil, errReissue
	}
	ca, err := x509.ParseCertificate(block.Bytes)
	// The names do not limit IP addresses. The issuer excludes both address families.
	if err != nil || !ca.IsCA || !ca.PermittedDNSDomainsCritical ||
		!slices.Equal(ca.PermittedDNSDomains, []string{config.Domain}) || len(ca.ExcludedIPRanges) != 2 {
		return "", nil, errReissue
	}
	return config.GeneratedCA(), ca, nil
}
