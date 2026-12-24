package proxy

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/miekg/dns"
)

const connectTimeout = 3 * time.Second

type (
	lookupFunc func(ctx context.Context, hostname string) ([]netip.Addr, error)
	dialFunc   func(ctx context.Context, network, address string) (net.Conn, error)
)

// ParseCollector validates a collector base URL. Errors never repeat it, because it may hold credentials.
func ParseCollector(endpoint string) (*url.URL, error) {
	errInvalid := errors.New("--forward-to requires an HTTP(S) base URL without credentials, query or fragment")
	target, err := url.Parse(endpoint)
	if err != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Hostname() == "" ||
		target.User != nil || target.RawQuery != "" || target.ForceQuery || strings.Contains(endpoint, "#") {
		return nil, errInvalid
	}
	if port := target.Port(); port != "" {
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			return nil, errInvalid
		}
	}
	target.Host = strings.ToLower(target.Host)
	return target, nil
}

// CollectorPort returns the explicit or default port of a parsed collector URL.
func CollectorPort(target *url.URL) int {
	if port, err := strconv.Atoi(target.Port()); err == nil {
		return port
	}
	if target.Scheme == "https" {
		return HTTPSPort
	}
	return 80
}

// IsSelf reports whether the collector URL points back to a proxy on the port.
// dual means that the proxy listens on both loopback addresses.
func IsSelf(target *url.URL, port int, dual bool) bool {
	if CollectorPort(target) != port {
		return false
	}
	// A different HTTPS collector can use the same port on ::1 next to an IPv4-only proxy.
	if !dual && target.Scheme == "https" {
		return false
	}
	hostname := target.Hostname()
	if address, err := netip.ParseAddr(hostname); err == nil && address.Is6() {
		return dual && isLocal(address)
	}
	return hostname == "localhost" || hostname == Host || hostname == "0.0.0.0"
}

func isLocal(address netip.Addr) bool {
	address = address.Unmap()
	return address.IsLoopback() || address.IsUnspecified()
}

// sharesDomain reports whether the collector has the domain of the local HTTPS server, which is empty for HTTP.
func sharesDomain(base *url.URL, domain string) bool {
	return domain != "" && strings.TrimSuffix(base.Hostname(), ".") == domain
}

type collector struct {
	base   *url.URL
	client *http.Client
}

// newCollector connects to the collector of a parsed URL. If the collector shares the domain
// of the local HTTPS server, a direct DNS query replaces the OS mapping, which points to this proxy.
func newCollector(base *url.URL, domain string, options Options) *collector {
	// HTTP/1 only: after sleep or a network change, a timed-out HTTP/1 connection is closed,
	// while a dead HTTP/2 connection stays in the pool and fails further exports.
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	transport := &http.Transport{
		Protocols:           protocols,
		DialContext:         options.dial,
		TLSClientConfig:     &tls.Config{RootCAs: options.roots, MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout: forwardTimeout,
		IdleConnTimeout:     30 * time.Second,
	}
	if sharesDomain(base, domain) {
		transport.DialContext = dialResolved(options.lookupDNS, options.dial)
	}
	return &collector{
		base: base,
		client: &http.Client{
			Transport:     transport,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

func dialResolved(lookup lookupFunc, dial dialFunc) dialFunc {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		hostname, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		addresses, err := lookup(ctx, hostname)
		if err != nil {
			return nil, err
		}
		failure := errors.New("no collector address")
		for _, address := range addresses {
			if isLocal(address) {
				continue
			}
			conn, err := dial(ctx, network, net.JoinHostPort(address.String(), port))
			if err == nil {
				return conn, nil
			}
			failure = err
		}
		return nil, failure
	}
}

// lookupDNS asks the configured name servers directly.
// The resolver of package net cannot do this: it always reads /etc/hosts first.
func lookupDNS(ctx context.Context, hostname string) ([]netip.Addr, error) {
	config, err := dns.ClientConfigFromFile("/etc/resolv.conf")
	if err != nil {
		return nil, err
	}
	var addresses []netip.Addr
	var failures []error
	for _, recordType := range []uint16{dns.TypeA, dns.TypeAAAA} {
		found, err := queryServers(ctx, config, new(dns.Msg).SetQuestion(dns.Fqdn(hostname), recordType))
		addresses = append(addresses, found...)
		failures = append(failures, err)
	}
	// One record type is enough. Many networks have no working AAAA lookup.
	if len(addresses) > 0 {
		return addresses, nil
	}
	return nil, errors.Join(failures...)
}

func queryServers(ctx context.Context, config *dns.ClientConfig, question *dns.Msg) ([]netip.Addr, error) {
	failure := errors.New("no name server")
	for _, server := range config.Servers {
		reply, err := exchange(ctx, question, net.JoinHostPort(server, config.Port))
		if err != nil {
			failure = err
			continue
		}
		if reply.Rcode != dns.RcodeSuccess && reply.Rcode != dns.RcodeNameError {
			failure = errors.New("name server failure")
			continue
		}
		return recordAddresses(reply), nil
	}
	return nil, failure
}

func exchange(ctx context.Context, question *dns.Msg, server string) (*dns.Msg, error) {
	reply, _, err := new(dns.Client).ExchangeContext(ctx, question, server)
	if err == nil && reply.Truncated {
		reply, _, err = (&dns.Client{Net: "tcp"}).ExchangeContext(ctx, question, server)
	}
	return reply, err
}

func recordAddresses(reply *dns.Msg) []netip.Addr {
	var addresses []netip.Addr
	for _, record := range reply.Answer {
		var ip net.IP
		switch record := record.(type) {
		case *dns.A:
			ip = record.A
		case *dns.AAAA:
			ip = record.AAAA
		}
		if address, ok := netip.AddrFromSlice(ip); ok {
			addresses = append(addresses, address.Unmap())
		}
	}
	return addresses
}
