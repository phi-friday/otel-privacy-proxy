// Package proxy receives OTLP/HTTP JSON on the loopback interface, masks it and forwards it.
package proxy

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/phi-friday/otel-privacy-proxy/internal/alias"
	"github.com/phi-friday/otel-privacy-proxy/internal/monitor"
	"github.com/phi-friday/otel-privacy-proxy/internal/otlp"
)

const (
	previewPath     = "/preview"
	via             = "1.1 otel-privacy-proxy"
	maxBodyBytes    = 1 << 20
	forwardTimeout  = 10 * time.Second
	shutdownTimeout = forwardTimeout + time.Second
)

// Options connect a proxy to its environment.
type Options struct {
	// Home holds the installation alias key. It is unused without a collector.
	Home string
	// Dual means that Serve gets listeners on both loopback addresses.
	Dual bool
	// Console receives preview results and startup checks. It is unused with a Monitor.
	Console *log.Logger
	// Monitor is set only for the background service.
	Monitor *monitor.Monitor

	// Tests replace the network and its trust. The zero values use the real ones.
	lookupOS  lookupFunc
	lookupDNS lookupFunc
	dial      dialFunc
	roots     *x509.CertPool
}

// Proxy is a local OTLP/HTTP server.
type Proxy struct {
	config      Config
	options     Options
	credentials *Credentials
	collector   *collector   // nil in preview-only mode.
	relay       http.Handler // nil unless the collector shares the domain of this proxy.
	alias       otlp.Alias
	server      *http.Server
	previews    atomic.Int64
}

// New validates the settings without listening or contacting the collector.
func New(config Config, options Options) (*Proxy, error) {
	if options.lookupOS == nil {
		options.lookupOS = func(ctx context.Context, hostname string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", hostname)
		}
	}
	if options.lookupDNS == nil {
		options.lookupDNS = lookupDNS
	}
	if options.dial == nil {
		options.dial = (&net.Dialer{Timeout: connectTimeout}).DialContext
	}
	credentials, err := LoadCredentials(config)
	if err != nil {
		return nil, err
	}
	p := &Proxy{config: config, options: options, credentials: credentials}
	if config.ForwardTo != "" {
		if err := p.connect(); err != nil {
			return nil, err
		}
	}
	p.server = &http.Server{
		Handler:           p,
		ReadHeaderTimeout: 10 * time.Second,
		// The default logger would write remote input to the console.
		ErrorLog: log.New(io.Discard, "", 0),
	}
	if credentials != nil {
		p.server.TLSConfig = &tls.Config{
			Certificates: []tls.Certificate{credentials.certificate},
			MinVersion:   tls.VersionTLS12,
		}
	}
	return p, nil
}

func (p *Proxy) connect() error {
	target, err := ParseCollector(p.config.ForwardTo)
	if err != nil {
		return err
	}
	if IsSelf(target, p.config.Port, p.options.Dual) {
		return errors.New("--forward-to cannot point back to this proxy")
	}
	domain := ""
	if p.credentials != nil {
		domain = p.credentials.Hostname
	}
	// Create the alias key last. Invalid settings and preview-only processes never need one.
	p.alias, err = alias.Load(p.options.Home)
	if err != nil {
		return err
	}
	p.collector = newCollector(target, domain, p.options)
	// Never relay credentials that a client sent over HTTPS to a plain HTTP server.
	if target.Scheme == "https" && sharesDomain(target, domain) {
		p.relay = newRelay(p.collector)
	}
	return nil
}

// Serve handles requests until ctx is done or a listener fails. It closes the listeners.
func (p *Proxy) Serve(ctx context.Context, listeners ...net.Listener) error {
	if p.options.Monitor != nil {
		p.options.Monitor.Start(ctx, p.config.Port)
	}
	stopped := make(chan error, len(listeners))
	for _, listener := range listeners {
		go func() {
			if p.credentials != nil {
				stopped <- p.server.ServeTLS(listener, "", "")
			} else {
				stopped <- p.server.Serve(listener)
			}
		}()
	}
	if p.credentials != nil {
		go p.reportMapping(ctx)
	}

	var failure error
	select {
	case failure = <-stopped:
	case <-ctx.Done():
	}
	// Let requests in flight finish, within the time a forward can take.
	shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	if p.server.Shutdown(shutdown) != nil {
		failure = errors.Join(failure, p.server.Close())
	}
	if p.options.Monitor != nil {
		failure = errors.Join(failure, p.options.Monitor.Close())
	}
	return failure
}

// reportMapping checks once whether clients that use the domain reach this proxy.
func (p *Proxy) reportMapping(ctx context.Context) {
	hostname := p.credentials.Hostname
	hosts := []string{Host}
	if p.options.Dual {
		hosts = append(hosts, HostIPv6)
	}
	// A failed lookup is reported like an empty one.
	addresses, _ := p.options.lookupOS(ctx, hostname)
	var names []string
	for _, address := range addresses {
		names = append(names, address.Unmap().String())
	}
	local := len(names) > 0 && !slices.ContainsFunc(names, func(name string) bool { return !slices.Contains(hosts, name) })
	switch {
	case p.options.Monitor != nil && local:
		p.options.Monitor.Log("[INFO] Local mapping verified")
	case p.options.Monitor != nil:
		p.options.Monitor.Log("[WARN] Check local mapping: telemetry may bypass proxy")
	case local:
		p.options.Console.Printf("[OK] %s → %s", hostname, strings.Join(names, ", "))
	case len(names) == 0:
		p.options.Console.Printf("[WARN] Cannot verify %s. Check /etc/hosts before sending telemetry.", hostname)
	default:
		p.options.Console.Printf(
			"[WARN] %s is not mapped exclusively to %s. Telemetry may bypass this proxy.",
			hostname, strings.Join(hosts, ", "),
		)
	}
}

// ServeHTTP implements [http.Handler].
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if p.credentials != nil && !p.isExpectedHost(r) {
		w.WriteHeader(http.StatusMisdirectedRequest)
		return
	}
	if p.relay != nil && !isReserved(r) {
		if isLooped(r) {
			w.WriteHeader(http.StatusLoopDetected)
			return
		}
		p.relay.ServeHTTP(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	name, isSignal := strings.CutPrefix(r.URL.Path, "/v1/")
	signal, known := otlp.ParseSignal(name)
	switch {
	case r.Method != http.MethodPost:
		w.WriteHeader(http.StatusNotFound)
	case r.URL.Path == previewPath:
		p.preview(w, r)
	case isSignal && known && p.collector != nil:
		p.export(w, r, signal)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (p *Proxy) isExpectedHost(r *http.Request) bool {
	host := strings.ToLower(r.Host)
	if host == p.credentials.Hostname {
		return true
	}
	local, ok := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	return ok && host == fmt.Sprintf("%s:%d", p.credentials.Hostname, local.Port)
}

func isLooped(r *http.Request) bool {
	return strings.Contains(strings.Join(r.Header.Values("Via"), ","), via)
}

func readJSON(w http.ResponseWriter, r *http.Request) (body []byte, status int) {
	if !otlp.IsJSON(r.Header) || r.Header.Get("Content-Encoding") != "" {
		return nil, http.StatusUnsupportedMediaType
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
		return nil, http.StatusRequestEntityTooLarge
	}
	if err != nil {
		return nil, http.StatusBadRequest
	}
	return body, http.StatusOK
}

func (p *Proxy) preview(w http.ResponseWriter, r *http.Request) {
	body, status := readJSON(w, r)
	if status != http.StatusOK {
		w.WriteHeader(status)
		return
	}
	counts, err := otlp.CountTokens(body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	result, err := json.Marshal(counts)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if p.options.Monitor == nil {
		id := p.previews.Add(1)
		original := ""
		if p.config.LogPreview {
			original = fmt.Sprintf("[%d] 원문: %s\n", id, body)
		}
		p.options.Console.Printf("%s[%d] 필터 결과: %s", original, id, result)
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(result) // The client left. There is nobody to tell.
}

func (p *Proxy) export(w http.ResponseWriter, r *http.Request, signal otlp.Signal) {
	if isLooped(r) {
		writeError(w, http.StatusLoopDetected)
		return
	}
	body, status := readJSON(w, r)
	if status != http.StatusOK {
		writeError(w, status)
		return
	}
	masked, err := otlp.Mask(body, signal, p.alias)
	if err != nil {
		writeError(w, http.StatusBadRequest)
		return
	}
	p.forward(w, r, signal, masked)
}

func writeError(w http.ResponseWriter, status int) {
	message := http.StatusText(status)
	if message == "" {
		message = "OTLP forwarding failed"
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.MarshalWrite(w, map[string]string{"message": message}) // The client left.
}

func (p *Proxy) forward(w http.ResponseWriter, r *http.Request, signal otlp.Signal, body []byte) {
	var outcome monitor.Outcome
	if p.options.Monitor != nil {
		report := p.options.Monitor.Begin(signal, body, r.Header)
		defer func() { report(outcome) }()
	}
	// Finish delivery even if the client exits right after sending its last export.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), forwardTimeout)
	defer cancel()
	var peer net.Addr
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) { peer = info.Conn.RemoteAddr() },
	})
	target := p.collector.base.JoinPath(signal.Path()).String()                                     //nolint:gosec // One of three fixed paths.
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body)) //nolint:gosec // The user configured the collector.
	if err != nil {
		writeError(w, http.StatusBadGateway)
		return
	}
	// The inbound headers stay here. An empty User-Agent omits Go's default.
	request.Header = http.Header{"Content-Type": {"application/json"}, "Via": {via}, "User-Agent": {""}}
	outcome.Request = request.Header

	response, err := p.collector.client.Do(request) //nolint:gosec // The user configured the collector.
	if err != nil {
		writeError(w, http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	outcome.Status = response.StatusCode
	outcome.Response = response.Header
	if address, ok := peer.(*net.TCPAddr); ok {
		outcome.Peer = address.AddrPort().Addr().Unmap()
	}
	switch encoding := response.Header.Get("Content-Encoding"); {
	case response.StatusCode < 200 || response.StatusCode >= 300:
		writeFailure(w, response)
	case encoding != "" && !strings.EqualFold(encoding, "identity"):
		// The transport requests and decodes gzip itself. No other encoding was asked for.
		writeError(w, http.StatusBadGateway)
	default:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(response.StatusCode)
		if _, err := io.Copy(w, response.Body); err != nil {
			// The status is already sent. Abort, so that the client does not accept a partial response.
			panic(http.ErrAbortHandler)
		}
		outcome.Completed = true
	}
}

// writeFailure returns only the status, because error bodies may repeat private input.
func writeFailure(w http.ResponseWriter, response *http.Response) {
	status := response.StatusCode
	if status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable {
		if retryAfter := response.Header.Get("Retry-After"); retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
	}
	if status < 400 {
		status = http.StatusBadGateway
	}
	writeError(w, status)
}
