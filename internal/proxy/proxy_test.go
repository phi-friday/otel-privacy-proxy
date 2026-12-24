package proxy

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/phi-friday/otel-privacy-proxy/internal/monitor"
	"github.com/phi-friday/otel-privacy-proxy/internal/testkit"
)

const privateLog = `{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"body":{"stringValue":"secret"},"severityNumber":9}]}]}]}`

// serve runs a proxy on an ephemeral port and returns its base URL.
func serve(t *testing.T, config Config, options Options) string {
	t.Helper()
	if options.Home == "" {
		options.Home = t.TempDir()
	}
	if options.Console == nil {
		options.Console = log.New(io.Discard, "", 0)
	}
	p, err := New(config, options)
	testkit.Must(t, err)
	listener := testkit.Listen(t)
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Serve(ctx, listener) }()
	t.Cleanup(func() {
		stop()
		testkit.Must(t, <-done)
	})
	scheme := "http://"
	if config.Cert != "" {
		scheme = "https://"
	}
	return scheme + listener.Addr().String()
}

func post(t *testing.T, url, body string, header http.Header) *http.Response {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(body))
	testkit.Must(t, err)
	request.Header.Set("Content-Type", "application/json")
	maps.Copy(request.Header, header)
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, CheckRedirect: noRedirect}
	response, err := client.Do(request)
	testkit.Must(t, err)
	t.Cleanup(func() { _ = response.Body.Close() })
	return response
}

func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

type received struct {
	mu       sync.Mutex
	requests []*http.Request
	bodies   []string
}

func (r *received) all() ([]*http.Request, []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.requests, r.bodies
}

// startCollector records requests before respond answers them.
func startCollector(t *testing.T, respond http.HandlerFunc) (string, *received) {
	t.Helper()
	record := new(received)
	server := httptest.NewServer(record.handler(respond))
	t.Cleanup(server.Close)
	return server.URL + "/otlp/", record
}

func (r *received) handler(respond http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, request *http.Request) {
		body, _ := io.ReadAll(request.Body)
		r.mu.Lock()
		r.requests = append(r.requests, request)
		r.bodies = append(r.bodies, string(body))
		r.mu.Unlock()
		respond(w, request)
	}
}

func respondWith(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "60")
		w.Header().Set("Location", "/redirect")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func TestForwardMasksEverySignalAndDropsHeaders(t *testing.T) {
	collector, record := startCollector(t, respondWith(200, `{"partialSuccess":{"rejectedLogRecords":"1"}}`))
	console := new(testkit.Log)
	url := serve(t, Config{Port: 4318, ForwardTo: collector, LogPreview: true}, Options{Console: log.New(console, "", 0)})
	bodies := map[string]string{
		"/v1/logs":    privateLog,
		"/v1/metrics": `{"resourceMetrics":[{"resource":{"attributes":[{"key":"x","value":{"stringValue":"secret"}}]}}]}`,
		"/v1/traces":  `{"resourceSpans":[{"scopeSpans":[{"spans":[{"name":"secret"}]}]}]}`,
	}
	for path, body := range bodies {
		response := post(t, url+path, body, http.Header{"Authorization": {"Bearer secret"}, "User-Agent": {"secret"}})
		if got := testkit.ReadBody(t, response); response.StatusCode != http.StatusOK || !strings.Contains(got, "rejectedLogRecords") {
			t.Errorf("%s = %d %s", path, response.StatusCode, got)
		}
		if response.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("%s response is cacheable", path)
		}
	}
	requests, sent := record.all()
	if len(requests) != len(bodies) {
		t.Fatalf("collector received %d requests", len(requests))
	}
	for i, request := range requests {
		if _, ok := bodies[strings.TrimPrefix(request.URL.Path, "/otlp")]; !ok {
			t.Errorf("path = %s", request.URL.Path)
		}
		if strings.Contains(sent[i], "secret") {
			t.Errorf("forwarded private text: %s", sent[i])
		}
		for _, name := range []string{"Authorization", "User-Agent"} {
			if _, ok := request.Header[name]; ok {
				t.Errorf("forwarded %s", name)
			}
		}
	}
	if console.Text() != "" {
		t.Errorf("console shows forwarded requests: %s", console.Text())
	}
}

func TestForwardReportsCollectorFailures(t *testing.T) {
	for status, want := range map[int]int{307: 502, 404: 404, 429: 429, 500: 500, 503: 503, 599: 599} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			collector, record := startCollector(t, respondWith(status, "secret"))
			response := post(t, serve(t, Config{ForwardTo: collector}, Options{})+"/v1/logs", `{}`, nil)
			body := testkit.ReadBody(t, response)
			if response.StatusCode != want {
				t.Errorf("status = %d, want %d", response.StatusCode, want)
			}
			if strings.Contains(body, "secret") || !strings.Contains(body, `{"message":"`) {
				t.Errorf("body = %s", body)
			}
			if got := response.Header.Get("Retry-After"); (got == "60") != (status == 429 || status == 503) {
				t.Errorf("Retry-After = %q", got)
			}
			if response.Header.Get("Location") != "" {
				t.Error("relayed Location")
			}
			if requests, _ := record.all(); len(requests) != 1 {
				t.Errorf("collector received %d requests", len(requests))
			}
		})
	}
}

func TestForwardDecodesGzipButRefusesOtherEncodings(t *testing.T) {
	const reply = `{"partialSuccess":{"rejectedLogRecords":"2"}}`
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	_, err := io.WriteString(writer, reply)
	testkit.Must(t, err)
	testkit.Must(t, writer.Close())
	for encoding, want := range map[string]int{"gzip": 200, "identity": 200, "br": 502} {
		collector, _ := startCollector(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Encoding", encoding)
			if encoding == "gzip" {
				_, _ = w.Write(compressed.Bytes())
			} else {
				_, _ = io.WriteString(w, reply)
			}
		})
		response := post(t, serve(t, Config{ForwardTo: collector}, Options{})+"/v1/logs", `{}`, nil)
		body := testkit.ReadBody(t, response)
		if response.StatusCode != want || (want == 200 && body != reply) {
			t.Errorf("%s: %d %q", encoding, response.StatusCode, body)
		}
	}
}

func TestForwardHandlesBrokenCollectors(t *testing.T) {
	collector, _ := startCollector(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/otlp/v1/logs":
			panic(http.ErrAbortHandler)
		case "/otlp/v1/traces":
			w.Header().Set("Connection", "Upgrade")
			w.Header().Set("Upgrade", "websocket")
			w.WriteHeader(http.StatusSwitchingProtocols)
		default:
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, "truncated")
		}
	})
	home := testkit.ShortHome(t)
	events := new(testkit.Log)
	url := serve(t, Config{ForwardTo: collector}, Options{Home: home, Monitor: monitor.New(home, events.Add)})
	for _, path := range []string{"/v1/logs", "/v1/traces"} {
		if got := post(t, url+path, `{}`, nil).StatusCode; got != http.StatusBadGateway {
			t.Errorf("%s = %d, want 502", path, got)
		}
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url+"/v1/metrics", strings.NewReader(`{}`))
	testkit.Must(t, err)
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultTransport.RoundTrip(request)
	if err == nil {
		_, err = io.ReadAll(response.Body)
		_ = response.Body.Close()
	}
	if err == nil {
		t.Error("the client accepted a truncated response")
	}
	for _, want := range []string{"[ERROR] POST /v1/logs → no response", "[ERROR] POST /v1/metrics → 200 interrupted"} {
		if !strings.Contains(events.Text(), want) {
			t.Errorf("events lack %q:\n%s", want, events.Text())
		}
	}
}

func TestForwardStopsLoops(t *testing.T) {
	collector, record := startCollector(t, respondWith(200, `{}`))
	url := serve(t, Config{ForwardTo: collector}, Options{})
	post(t, url+"/v1/logs", `{}`, nil)
	requests, _ := record.all()
	looped := post(t, url+"/v1/logs", `{}`, http.Header{"Via": {"1.1 other", requests[0].Header.Get("Via")}})
	if looped.StatusCode != http.StatusLoopDetected {
		t.Errorf("status = %d, want 508", looped.StatusCode)
	}
	if requests, _ := record.all(); len(requests) != 1 {
		t.Error("forwarded a looped request")
	}
}

func TestRejectedRequestsAreNeverForwarded(t *testing.T) {
	collector, record := startCollector(t, respondWith(200, `{}`))
	url := serve(t, Config{ForwardTo: collector}, Options{})
	tests := []struct {
		name, path, body string
		header           http.Header
		want             int
	}{
		{"malformed", "/v1/logs", `{"secret`, nil, 400},
		{"wrong signal", "/v1/logs", `{"resourceMetrics":[]}`, nil, 400},
		{"compressed", "/v1/logs", `{}`, http.Header{"Content-Encoding": {"gzip"}}, 415},
		{"not JSON", "/v1/logs", `{}`, http.Header{"Content-Type": {"text/plain"}}, 415},
		{"too large", "/v1/logs", `{}` + strings.Repeat(" ", maxBodyBytes), nil, 413},
		{"unknown path", "/v1/profiles", `{}`, nil, 404},
		{"unversioned path", "/logs", `{}`, nil, 404},
		{"preview", "/preview", `{"resourceMetrics":[]}`, nil, 200},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			response := post(t, url+test.path, test.body, test.header)
			if body := testkit.ReadBody(t, response); response.StatusCode != test.want || strings.Contains(body, "secret") {
				t.Errorf("response = %d %s, want %d", response.StatusCode, body, test.want)
			}
		})
	}
	if requests, _ := record.all(); len(requests) != 0 {
		t.Errorf("collector received %d requests", len(requests))
	}
}

func TestPreviewOnlyMode(t *testing.T) {
	console := new(testkit.Log)
	home := t.TempDir()
	url := serve(t, Config{}, Options{Home: home, Console: log.New(console, "", 0)})
	response := post(t, url+"/preview", `{"resourceMetrics":[]}`, http.Header{"Content-Type": {"application/json; charset=utf-8"}})
	const counts = `{"input":0,"output":0,"cacheRead":0,"cacheCreation":0}`
	if got := testkit.ReadBody(t, response); got != counts {
		t.Errorf("preview = %s", got)
	}
	if rejected := post(t, url+"/preview", `{"secret`, nil); rejected.StatusCode != http.StatusBadRequest || testkit.ReadBody(t, rejected) != "" {
		t.Errorf("malformed preview = %d", rejected.StatusCode)
	}
	if got := console.Text(); got != "[1] 필터 결과: "+counts {
		t.Errorf("console = %q", got)
	}
	if got := post(t, url+"/v1/logs", `{}`, nil).StatusCode; got != http.StatusNotFound {
		t.Errorf("forwarding path = %d, want 404", got)
	}
	if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
		t.Errorf("preview-only mode created %v, %v", entries, err)
	}
}

func TestLogPreviewPairsOriginalsWithResults(t *testing.T) {
	console := new(testkit.Log)
	url := serve(t, Config{LogPreview: true}, Options{Console: log.New(console, "", 0)})
	const body = " {\n \"resourceMetrics\": []\n} "
	post(t, url+"/preview", `{"private":`, nil)
	post(t, url+"/preview", body, nil)
	want := "[1] 원문: " + body + "\n[1] 필터 결과: " + `{"input":0,"output":0,"cacheRead":0,"cacheCreation":0}`
	if got := console.Text(); got != want {
		t.Errorf("console = %q, want %q", got, want)
	}
}

func TestDebugShowsExactlyWhatTheCollectorReceives(t *testing.T) {
	collector, record := startCollector(t, respondWith(403, "secret"))
	home := testkit.ShortHome(t)
	events := new(testkit.Log)
	url := serve(t, Config{ForwardTo: collector}, Options{Home: home, Monitor: monitor.New(home, events.Add)})
	events.WaitFor(t, "Proxy started")
	open := func(path string) *http.Response {
		var response *http.Response
		testkit.Eventually(t, "debug socket", func() bool {
			socket, err := monitor.SocketPath(home)
			if err != nil {
				return false
			}
			request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://debug"+path, http.NoBody)
			testkit.Must(t, err)
			response, err = monitor.NewClient(socket).Do(request)
			return err == nil
		})
		t.Cleanup(func() { _ = response.Body.Close() })
		return response
	}
	payloads, headers := open("/logs?count=1"), open("/headers/?count=1")
	post(t, url+"/v1/logs", privateLog, http.Header{"Authorization": {"secret"}})
	_, sent := record.all()
	frame := testkit.ReadBody(t, payloads)
	if lines := strings.Split(frame, "\n"); len(lines) != 3 || lines[1] != sent[0] {
		t.Errorf("debug frame differs from the forwarded body %s:\n%s", sent[0], frame)
	}
	report := testkit.ReadBody(t, headers)
	for _, want := range []string{`"peer":"127.0.0.1"`, `"inbound":{"authorization":true`, `"outbound":{"authorization":false`, `"userAgent":false,"via":true`} {
		if !strings.Contains(report, want) {
			t.Errorf("header report lacks %s: %s", want, report)
		}
	}
	if all := frame + report + events.Text(); strings.Contains(all, "secret") {
		t.Errorf("observation discloses private text: %s", all)
	}
}

func TestInvalidCollectors(t *testing.T) {
	for _, endpoint := range []string{
		"bad", "ftp://host", "http://", "http://host/?secret", "http://host/#secret", "http://host:99999",
		"http://user:secret@host", "http://host:secret", "http://localhost:4318", "http://127.0.0.1:4318/", "http://0.0.0.0:4318",
	} {
		_, err := New(Config{Port: 4318, ForwardTo: endpoint}, Options{Home: t.TempDir()})
		if err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("New(%s) error = %v", endpoint, err)
		}
	}
}

func TestIsSelf(t *testing.T) {
	tests := []struct {
		endpoint   string
		port       int
		dual, want bool
	}{
		{"http://LOCALHOST:4318", 4318, false, true},
		{"http://localhost", 80, false, true},
		{"http://localhost:14318", 4318, false, false},
		{"http://collector.invalid:4318", 4318, false, false},
		{"http://[::1]:4318", 4318, false, false},
		{"https://localhost", 443, false, false},
		{"https://localhost", 443, true, true},
		{"https://[::1]", 443, true, true},
		{"https://[::ffff:127.0.0.1]", 443, true, true},
		{"https://[2001:db8::1]", 443, true, false},
	}
	for _, test := range tests {
		target, err := ParseCollector(test.endpoint)
		testkit.Must(t, err)
		if got := IsSelf(target, test.port, test.dual); got != test.want {
			t.Errorf("IsSelf(%s, %d, %t) = %t", test.endpoint, test.port, test.dual, got)
		}
	}
}

func TestForwardingNeedsASafeHome(t *testing.T) {
	if _, err := New(Config{ForwardTo: "http://127.0.0.1:14318"}, Options{Home: "relative"}); err == nil {
		t.Error("accepted a relative key home")
	}
}

func TestGeneratedCertificateSelection(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	selectDomain := func(domain string) (Config, error) { return Config{Domain: domain}.WithGeneratedCertificate() }
	if config, err := selectDomain(""); err != nil || config != (Config{}) {
		t.Errorf("without certificates: %+v, %v", config, err)
	}
	certs := filepath.Join(home, ".config/otel-privacy-proxy/certs")
	testkit.Must(t, os.MkdirAll(filepath.Join(certs, "first.test"), 0o700))
	testkit.Must(t, os.MkdirAll(filepath.Join(certs, ".backup"), 0o700))
	want := Config{Domain: "first.test", Cert: certs + "/first.test/fullchain.pem", Key: certs + "/first.test/privkey.pem"}
	for _, domain := range []string{"", "FIRST.test"} {
		if config, err := selectDomain(domain); err != nil || config != want {
			t.Errorf("select %q: %+v, %v", domain, config, err)
		}
	}
	for _, domain := range []string{"missing.test", "../first.test"} {
		if _, err := selectDomain(domain); err == nil {
			t.Errorf("selected %q", domain)
		}
	}
	testkit.Must(t, os.Mkdir(filepath.Join(certs, "second.test"), 0o700))
	if _, err := selectDomain(""); err == nil || !strings.Contains(err.Error(), "--domain") {
		t.Errorf("ambiguous selection: %v", err)
	}
	manual := Config{Domain: "x.test", Cert: "cert", Key: "key"}
	if config, err := manual.WithGeneratedCertificate(); err != nil || config != manual {
		t.Errorf("manual certificate: %+v, %v", config, err)
	}
}
