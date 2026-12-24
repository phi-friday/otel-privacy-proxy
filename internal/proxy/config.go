package proxy

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
)

const (
	// Host is the only address a directly started proxy listens on.
	Host = "127.0.0.1"
	// HostIPv6 is the second address of a proxy that launchd activates.
	HostIPv6 = "::1"
	// DefaultPort is the standard OTLP/HTTP port.
	DefaultPort = 4318
	// HTTPSPort is the port of an endpoint URL without a port.
	HTTPSPort = 443
)

// Config holds the user's settings. Empty fields are unset.
type Config struct {
	Port       int
	ForwardTo  string
	Domain     string
	Cert       string
	Key        string
	LogPreview bool
}

// IsListenPort reports whether the proxy supports the port.
func IsListenPort(port int) bool {
	return port == HTTPSPort || port == DefaultPort
}

// WithGeneratedCertificate selects a certificate issued by generate-certs.sh,
// unless the settings already name certificate files.
func (c Config) WithGeneratedCertificate() (Config, error) {
	if c.Cert != "" || c.Key != "" {
		return c, nil
	}
	configHome := os.Getenv("XDG_CONFIG_HOME")
	if !strings.HasPrefix(configHome, "/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return c, errors.New("cannot find the home directory")
		}
		configHome = home + "/.config"
	}
	// Do not clean the path. Like the issuer, let the filesystem resolve symlinks before any following '..'.
	certs := configHome + "/otel-privacy-proxy/certs"
	domains, err := generatedDomains(certs)
	if err != nil {
		return c, err
	}
	domain := strings.ToLower(c.Domain)
	if domain == "" {
		switch len(domains) {
		case 0:
			return c, nil
		case 1:
			domain = domains[0]
		default:
			return c, errors.New("multiple certificates found; select one with --domain")
		}
	}
	if !slices.Contains(domains, domain) {
		return c, errors.New("no certificate for --domain; run ./generate-certs.sh <domain> or supply --cert and --key")
	}
	c.Domain = domain
	c.Cert = fmt.Sprintf("%s/%s/fullchain.pem", certs, domain)
	c.Key = fmt.Sprintf("%s/%s/privkey.pem", certs, domain)
	return c, nil
}

// GeneratedCA returns the path of the CA that signed the certificate selected by [Config.WithGeneratedCertificate].
func (c Config) GeneratedCA() string {
	base := strings.TrimSuffix(c.Cert, fmt.Sprintf("/certs/%s/fullchain.pem", c.Domain))
	return fmt.Sprintf("%s/ca/%s/root-ca.pem", base, c.Domain)
}

func generatedDomains(directory string) ([]string, error) {
	entries, err := os.ReadDir(directory)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, errors.New("cannot read the generated certificate directory")
	}
	var domains []string
	for _, entry := range entries {
		if entry.IsDir() && isDNSName(entry.Name()) {
			domains = append(domains, entry.Name())
		}
	}
	return domains, nil
}
