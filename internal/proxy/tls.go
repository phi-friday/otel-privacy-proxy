package proxy

import (
	"crypto/tls"
	"errors"
	"regexp"
	"strings"
)

var (
	dnsLabels  = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)*$`)
	numericDNS = regexp.MustCompile(`^[0-9.]+$`)
)

func isDNSName(hostname string) bool {
	return len(hostname) <= 253 && dnsLabels.MatchString(hostname) && !numericDNS.MatchString(hostname)
}

// Credentials identify the local HTTPS server.
type Credentials struct {
	Hostname    string
	certificate tls.Certificate
}

// LoadCredentials returns nil if the settings do not enable HTTPS.
func LoadCredentials(config Config) (*Credentials, error) {
	if config.Domain == "" && config.Cert == "" && config.Key == "" {
		return nil, nil
	}
	if config.Domain == "" || config.Cert == "" || config.Key == "" {
		return nil, errors.New("custom HTTPS configuration requires --domain, --cert and --key")
	}
	certificate, err := tls.LoadX509KeyPair(config.Cert, config.Key)
	if err != nil {
		// The cause may contain the paths.
		return nil, errors.New("cannot load HTTPS credentials; check that the certificate and key are readable, matching PEM files")
	}
	hostname := strings.ToLower(config.Domain)
	if !isDNSName(hostname) || certificate.Leaf.VerifyHostname(hostname) != nil {
		return nil, errors.New("--domain must match a DNS name in the certificate SAN")
	}
	return &Credentials{Hostname: hostname, certificate: certificate}, nil
}
