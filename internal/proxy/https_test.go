package proxy

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/phi-friday/otel-privacy-proxy/internal/testkit"
)

const domain = "otel.example.test"

func addresses(values ...string) []netip.Addr {
	var result []netip.Addr
	for _, value := range values {
		result = append(result, netip.MustParseAddr(value))
	}
	return result
}

func resolveTo(values ...string) lookupFunc {
	return func(context.Context, string) ([]netip.Addr, error) { return addresses(values...), nil }
}

// send posts to an HTTPS proxy through its IP address, using the given SNI and Host.
func send(t *testing.T, url, cert, host, body string) *http.Response {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(body))
	testkit.Must(t, err)
	request.Host = host
	request.Header.Set("Content-Type", "application/json")
	client := &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		TLSClientConfig:   &tls.Config{RootCAs: testkit.Pool(t, cert), ServerName: domain, MinVersion: tls.VersionTLS12},
	}}
	response, err := client.Do(request)
	testkit.Must(t, err)
	t.Cleanup(func() { _ = response.Body.Close() })
	return response
}

func TestHTTPSAcceptsOnlyItsOwnHost(t *testing.T) {
	cert, key := testkit.Certificate(t, "", domain)
	url := serve(t, Config{Domain: "OTEL.example.TEST", Cert: cert, Key: key}, Options{lookupOS: resolveTo(Host)})
	_, port, err := net.SplitHostPort(strings.TrimPrefix(url, "https://"))
	testkit.Must(t, err)
	for host, want := range map[string]int{
		domain:                     200,
		"OTEL.EXAMPLE.TEST":        200,
		domain + ":" + port:        200,
		domain + ":1":              421,
		"other.test":               421,
		"127.0.0.1:" + port:        421,
		"x." + domain + ":" + port: 421,
	} {
		if got := send(t, url+"/preview", cert, host, `{"resourceMetrics":[]}`).StatusCode; got != want {
			t.Errorf("Host %s = %d, want %d", host, got, want)
		}
	}
}

func TestInvalidCredentials(t *testing.T) {
	cert, key := testkit.Certificate(t, "", domain)
	_, otherKey := testkit.Certificate(t, "", domain)
	nameOnlyCert, nameOnlyKey := testkit.Certificate(t, domain)
	numericCert, numericKey := testkit.Certificate(t, "", "127.0.0.1")
	tests := map[string]struct {
		config Config
		want   string
	}{
		"no domain":        {Config{Cert: cert, Key: key}, "requires --domain"},
		"no key":           {Config{Domain: domain, Cert: cert}, "requires --domain"},
		"other domain":     {Config{Domain: "secret.test", Cert: cert, Key: key}, "SAN"},
		"URL":              {Config{Domain: "https://" + domain, Cert: cert, Key: key}, "SAN"},
		"common name only": {Config{Domain: domain, Cert: nameOnlyCert, Key: nameOnlyKey}, "SAN"},
		"IP address":       {Config{Domain: "127.0.0.1", Cert: numericCert, Key: numericKey}, "SAN"},
		"mismatched key":   {Config{Domain: domain, Cert: cert, Key: otherKey}, "PEM"},
		"missing file":     {Config{Domain: domain, Cert: cert, Key: key + ".secret"}, "PEM"},
	}
	for name, test := range tests {
		_, err := New(test.config, Options{})
		if err == nil || !strings.Contains(err.Error(), test.want) || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestStartupReportsTheLocalMapping(t *testing.T) {
	cert, key := testkit.Certificate(t, "", domain)
	tests := map[string]struct {
		lookup lookupFunc
		want   string
	}{
		"local":      {resolveTo("127.0.0.1"), "[OK] otel.example.test → 127.0.0.1"},
		"IPv6":       {resolveTo("127.0.0.1", "::1"), "[WARN]"},
		"external":   {resolveTo("192.0.2.10"), "[WARN]"},
		"unresolved": {func(context.Context, string) ([]netip.Addr, error) { return nil, errors.New("not found") }, "[WARN] Cannot verify"},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			console := new(testkit.Log)
			serve(t, Config{Domain: domain, Cert: cert, Key: key}, Options{Console: log.New(console, "", 0), lookupOS: test.lookup})
			console.WaitFor(t, test.want)
		})
	}
}

// tlsCollector is an HTTPS collector that every address leads to.
type tlsCollector struct {
	received

	respond     http.HandlerFunc
	options     Options
	mu          sync.Mutex
	serverNames []string
	dialed      []string
}

func startTLSCollector(t *testing.T, certificateName string, lookup lookupFunc) *tlsCollector {
	t.Helper()
	cert, key := testkit.Certificate(t, "", certificateName)
	certificate, err := tls.LoadX509KeyPair(cert, key)
	testkit.Must(t, err)
	c := &tlsCollector{respond: respondWith(200, `{}`)}
	server := httptest.NewUnstartedServer(c.handler(func(w http.ResponseWriter, r *http.Request) { c.respond(w, r) }))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.TLS = &tls.Config{GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.serverNames = append(c.serverNames, hello.ServerName)
		return &certificate, nil
	}}
	server.StartTLS()
	t.Cleanup(server.Close)
	c.options = Options{
		lookupOS:  resolveTo(Host),
		lookupDNS: lookup,
		roots:     testkit.Pool(t, cert),
		dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			c.mu.Lock()
			c.dialed = append(c.dialed, address)
			c.mu.Unlock()
			return new(net.Dialer).DialContext(ctx, network, server.Listener.Addr().String())
		},
	}
	return c
}

func (c *tlsCollector) assertDialed(t *testing.T, want ...string) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if !slices.Equal(c.dialed, want) {
		t.Errorf("dialed %q, want %q", c.dialed, want)
	}
}

func TestSameDomainForwardingBypassesTheLocalMapping(t *testing.T) {
	cert, key := testkit.Certificate(t, "", domain)
	for authority, port := range map[string]string{domain: "443", domain + ":4318": "4318", "OTEL.Example.test": "443"} {
		t.Run(authority, func(t *testing.T) {
			c := startTLSCollector(t, domain, resolveTo("127.0.0.1", "0.0.0.0", "::1", "::ffff:127.0.0.1", "192.0.2.7"))
			url := serve(t, Config{Port: 443, Domain: domain, Cert: cert, Key: key, ForwardTo: "https://" + authority + "/otlp/"}, c.options)
			if got := send(t, url+"/v1/logs", cert, domain, privateLog).StatusCode; got != 200 {
				t.Fatalf("status = %d", got)
			}
			c.assertDialed(t, "192.0.2.7:"+port)
			requests, bodies := c.all()
			if got := requests[0]; got.URL.Path != "/otlp/v1/logs" || got.Host != strings.ToLower(authority) {
				t.Errorf("request = %s %s", got.Host, got.URL.Path)
			}
			if !slices.Equal(c.serverNames, []string{domain}) {
				t.Errorf("SNI = %q", c.serverNames)
			}
			if strings.Contains(bodies[0], "secret") {
				t.Errorf("forwarded private text: %s", bodies[0])
			}
		})
	}
}

func TestSameDomainForwardingNeverFallsBackToTheOSMapping(t *testing.T) {
	cert, key := testkit.Certificate(t, "", domain)
	failing := func(context.Context, string) ([]netip.Addr, error) { return nil, errors.New("DNS unavailable") }
	for name, lookup := range map[string]lookupFunc{"failure": failing, "only local": resolveTo("127.5.1.2", "::")} {
		t.Run(name, func(t *testing.T) {
			c := startTLSCollector(t, domain, lookup)
			url := serve(t, Config{Domain: domain, Cert: cert, Key: key, ForwardTo: "https://" + domain}, c.options)
			if got := send(t, url+"/v1/logs", cert, domain, `{}`).StatusCode; got != http.StatusBadGateway {
				t.Errorf("status = %d, want 502", got)
			}
			c.assertDialed(t)
		})
	}
}

func TestCollectorCertificateMustMatchBeforeTheBodyIsSent(t *testing.T) {
	cert, key := testkit.Certificate(t, "", domain)
	c := startTLSCollector(t, "other.example.test", resolveTo("192.0.2.9"))
	url := serve(t, Config{Domain: domain, Cert: cert, Key: key, ForwardTo: "https://" + domain}, c.options)
	if got := send(t, url+"/v1/logs", cert, domain, `{}`).StatusCode; got != http.StatusBadGateway {
		t.Errorf("status = %d, want 502", got)
	}
	c.assertDialed(t, "192.0.2.9:443")
	if requests, _ := c.all(); len(requests) != 0 {
		t.Error("the request reached a collector with the wrong name")
	}
}

func TestOtherDomainsUseNormalResolution(t *testing.T) {
	cert, key := testkit.Certificate(t, "", domain)
	c := startTLSCollector(t, "other.example.test", nil)
	url := serve(t, Config{Domain: domain, Cert: cert, Key: key, ForwardTo: "https://other.example.test"}, c.options)
	if got := send(t, url+"/v1/logs", cert, domain, `{}`).StatusCode; got != 200 {
		t.Errorf("status = %d", got)
	}
	c.assertDialed(t, "other.example.test:443")
}

// relay starts a proxy for the collector's own domain and returns its address, client and collector.
func relay(t *testing.T, forwardTo string, respond http.HandlerFunc) (string, *http.Client, *tlsCollector) {
	t.Helper()
	cert, key := testkit.Certificate(t, "", domain)
	c := startTLSCollector(t, domain, resolveTo("192.0.2.7"))
	if respond != nil {
		c.respond = respond
	}
	url := serve(t, Config{Port: 443, Domain: domain, Cert: cert, Key: key, ForwardTo: forwardTo}, c.options)
	client := &http.Client{CheckRedirect: noRedirect, Transport: &http.Transport{
		DisableKeepAlives: true,
		TLSClientConfig:   &tls.Config{RootCAs: testkit.Pool(t, cert), ServerName: domain, MinVersion: tls.VersionTLS12},
	}}
	return url, client, c
}

func do(t *testing.T, client *http.Client, method, url, body string, header http.Header) *http.Response {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	testkit.Must(t, err)
	request.Host = domain
	maps.Copy(request.Header, header)
	response, err := client.Do(request)
	testkit.Must(t, err)
	t.Cleanup(func() { _ = response.Body.Close() })
	return response
}

func TestSameDomainRelaysOtherPathsUnchanged(t *testing.T) {
	url, client, c := relay(t, "https://"+domain+"/otlp", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "/login?next=1")
		w.Header().Set("Set-Cookie", "session=new")
		w.Header().Set("Cache-Control", "max-age=60")
		w.WriteHeader(http.StatusFound)
		_, _ = io.WriteString(w, "original response")
	})
	response := do(t, client, http.MethodPut, url+"/api/a%2Fb?q=1;2&x=%zz", "original body", http.Header{
		"Authorization": {"Bearer token"}, "Cookie": {"session=old"}, "Content-Type": {"text/plain"},
	})
	if body := testkit.ReadBody(t, response); response.StatusCode != http.StatusFound || body != "original response" {
		t.Errorf("response = %d %q", response.StatusCode, body)
	}
	for name, want := range map[string]string{
		"Location": "/login?next=1", "Set-Cookie": "session=new", "Cache-Control": "max-age=60",
	} {
		if got := response.Header.Values(name); !slices.Equal(got, []string{want}) {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	requests, bodies := c.all()
	if len(requests) != 1 {
		t.Fatalf("collector received %d requests", len(requests))
	}
	got := requests[0]
	if got.Method != http.MethodPut || got.RequestURI != "/api/a%2Fb?q=1;2&x=%zz" || got.Host != domain || bodies[0] != "original body" {
		t.Errorf("request = %s %s %s %q", got.Method, got.Host, got.RequestURI, bodies[0])
	}
	if got.Header.Get("Authorization") != "Bearer token" || got.Header.Get("Cookie") != "session=old" {
		t.Errorf("headers = %v", got.Header)
	}
	c.assertDialed(t, "192.0.2.7:443")
}

func TestTelemetryIsNeverRelayedUnmasked(t *testing.T) {
	url, client, c := relay(t, "https://"+domain+"/otlp", nil)
	exporter := http.Header{"User-Agent": {"custom OTel-OTLP-Exporter-JavaScript/0.200.0"}}
	tests := []struct {
		method, path string
		header       http.Header
		want         int
	}{
		{"POST", "/v1/profiles", nil, 404},
		{"PUT", "/v1/logs", nil, 404},
		{"GET", "/v1", nil, 404},
		{"POST", "//v1/logs", nil, 404},
		{"POST", "/./v1/logs", nil, 404},
		{"POST", "/x/../v1/logs", nil, 404},
		{"POST", "/V1/logs", nil, 404},
		{"POST", "/%5Cv1%5Clogs", nil, 404},
		{"POST", "/%2Fv1%2Flogs", nil, 404},
		{"POST", "/v1%252Flogs", nil, 404},
		{"POST", "/%25", nil, 404},
		{"POST", "/otlp/v1/logs", nil, 404},
		{"POST", "/other/v1//traces/", nil, 404},
		{"POST", "/opentelemetry.proto.collector.logs.v1.LogsService/Export", nil, 404},
		{"POST", "/logs", exporter, 404},
		{"POST", "/", http.Header{"Content-Type": {"application/x-protobuf"}}, 404},
		{"GET", "/preview", nil, 404},
		{"POST", "//preview", nil, 404},
		{"POST", "/", http.Header{"Via": {via}}, 508},
	}
	for _, test := range tests {
		response := do(t, client, test.method, url+test.path, privateLog, test.header)
		if response.StatusCode != test.want {
			t.Errorf("%s %s = %d, want %d", test.method, test.path, response.StatusCode, test.want)
		}
	}
	if requests, _ := c.all(); len(requests) != 0 {
		for _, request := range requests {
			t.Errorf("relayed %s", request.RequestURI)
		}
	}
}

func TestPagesNextToTelemetryPathsAreRelayed(t *testing.T) {
	url, client, c := relay(t, "https://"+domain, nil)
	paths := []string{"/", "/v10/logs", "/logs", "/previews", "/api/v1/logs", "/%ED%95%9C"}
	for _, path := range paths {
		if got := do(t, client, http.MethodGet, url+path, "", nil).StatusCode; got != http.StatusOK {
			t.Errorf("%s = %d, want 200", path, got)
		}
	}
	if requests, _ := c.all(); len(requests) != len(paths) {
		t.Errorf("collector received %d requests", len(requests))
	}
}

func TestOnlyTheCollectorsOwnHTTPSDomainIsRelayed(t *testing.T) {
	for _, forwardTo := range []string{"https://other.example.test", "http://" + domain} {
		url, client, c := relay(t, forwardTo, nil)
		if got := do(t, client, http.MethodGet, url+"/", "", nil).StatusCode; got != http.StatusNotFound {
			t.Errorf("%s = %d, want 404", forwardTo, got)
		}
		c.assertDialed(t)
	}
}

func TestRelaySupportsUpgradedConnections(t *testing.T) {
	url, client, _ := relay(t, "https://"+domain, func(w http.ResponseWriter, _ *http.Request) {
		conn, buffer, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
		_, _ = io.CopyN(conn, buffer, 4)
	})
	response := do(t, client, http.MethodGet, url+"/live", "", http.Header{"Connection": {"Upgrade"}, "Upgrade": {"websocket"}})
	stream, ok := response.Body.(io.ReadWriter)
	if response.StatusCode != http.StatusSwitchingProtocols || !ok {
		t.Fatalf("status = %d", response.StatusCode)
	}
	_, err := io.WriteString(stream, "ping")
	testkit.Must(t, err)
	if got := testkit.ReadBody(t, response); got != "ping" {
		t.Errorf("echo = %q", got)
	}
}

func TestRelayHidesConnectionErrors(t *testing.T) {
	cert, key := testkit.Certificate(t, "", domain)
	c := startTLSCollector(t, "other.example.test", resolveTo("192.0.2.9"))
	url := serve(t, Config{Domain: domain, Cert: cert, Key: key, ForwardTo: "https://" + domain}, c.options)
	response := send(t, url+"/secret", cert, domain, "secret")
	if body := testkit.ReadBody(t, response); response.StatusCode != http.StatusBadGateway || body != "" {
		t.Errorf("response = %d %q", response.StatusCode, body)
	}
	if requests, _ := c.all(); len(requests) != 0 {
		t.Error("relayed to a server with the wrong name")
	}
}
