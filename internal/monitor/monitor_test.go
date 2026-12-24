package monitor

import (
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/phi-friday/otel-privacy-proxy/internal/otlp"
	"github.com/phi-friday/otel-privacy-proxy/internal/testkit"
)

func start(t *testing.T, home string) (*Monitor, *testkit.Log) {
	t.Helper()
	events := new(testkit.Log)
	m := New(home, events.Add)
	m.Start(t.Context(), 4318)
	t.Cleanup(func() { testkit.Must(t, m.Close()) })
	return m, events
}

func request(t *testing.T, home, method, path string) *http.Response {
	t.Helper()
	socket, err := SocketPath(home)
	testkit.Must(t, err)
	r, err := http.NewRequestWithContext(t.Context(), method, "http://debug"+path, http.NoBody)
	testkit.Must(t, err)
	response, err := NewClient(socket).Do(r)
	testkit.Must(t, err)
	t.Cleanup(func() { _ = response.Body.Close() })
	return response
}

func TestReadinessCheckIdentifiesTheProcess(t *testing.T) {
	home := testkit.ShortHome(t)
	m, _ := start(t, home)
	response := request(t, home, http.MethodHead, "/")
	if response.StatusCode != http.StatusNoContent || response.Header.Get(PIDHeader) != strconv.Itoa(os.Getpid()) {
		t.Errorf("readiness = %d %v", response.StatusCode, response.Header)
	}
	if len(m.viewers) != 0 {
		t.Error("the readiness check subscribed to telemetry")
	}
}

func TestSocketIsPrivate(t *testing.T) {
	home := testkit.ShortHome(t)
	start(t, home)
	socket, err := SocketPath(home)
	testkit.Must(t, err)
	for path, want := range map[string]os.FileMode{socket: 0o600, filepath.Dir(socket): 0o700} {
		info, err := os.Stat(path)
		testkit.Must(t, err)
		if info.Mode().Perm() != want {
			t.Errorf("%s mode = %v, want %v", path, info.Mode().Perm(), want)
		}
	}
}

func TestStreamShowsOnlyLaterMatchingRequests(t *testing.T) {
	home := testkit.ShortHome(t)
	m, _ := start(t, home)
	early := m.Begin(otlp.Logs, []byte("early"), nil)
	stream := request(t, home, http.MethodGet, "/logs?count=1")
	early(Outcome{Status: 200, Completed: true})
	m.Begin(otlp.Metrics, []byte("other"), nil)(Outcome{Status: 200, Completed: true})
	m.Begin(otlp.Logs, []byte("wanted"), nil)(Outcome{Status: 200, Completed: true})
	m.Begin(otlp.Logs, []byte("late"), nil)(Outcome{Status: 200, Completed: true})
	got := testkit.ReadBody(t, stream)
	if !strings.HasPrefix(got, "[DEBUG] POST /v1/logs → 200 (") || !strings.HasSuffix(got, "ms)\nwanted\n") {
		t.Errorf("stream = %q", got)
	}
}

func TestCountIncludesConcurrentRequestsThatFinishOutOfOrder(t *testing.T) {
	home := testkit.ShortHome(t)
	m, _ := start(t, home)
	both := request(t, home, http.MethodGet, "/?count=2")
	first := m.Begin(otlp.Logs, []byte("first"), nil)
	late := request(t, home, http.MethodGet, "/?count=1")
	m.Begin(otlp.Metrics, []byte("second"), nil)(Outcome{Status: 202, Completed: true})
	first(Outcome{})
	got := testkit.ReadBody(t, both)
	if !strings.Contains(got, "/v1/metrics → 202") || !strings.Contains(got, "/v1/logs → no response") {
		t.Errorf("stream = %q", got)
	}
	if got := testkit.ReadBody(t, late); strings.Contains(got, "first") {
		t.Errorf("late subscriber saw a request in flight: %q", got)
	}
}

func TestHeaderStreamNeverCarriesValues(t *testing.T) {
	home := testkit.ShortHome(t)
	m, _ := start(t, home)
	stream := request(t, home, http.MethodGet, "/headers/logs?count=1")
	if got := stream.Header.Get("Content-Type"); got != HeaderStreamType {
		t.Errorf("Content-Type = %q", got)
	}
	inbound := http.Header{
		"Authorization": {"secret"}, "X-Api-Key": {"secret"}, "User-Agent": {"secret"}, "X-Other": {"secret"},
		"Content-Type": {"application/json; secret=parameter"},
	}
	m.Begin(otlp.Logs, []byte("secret"), inbound)(Outcome{
		Request:  http.Header{"Via": {"secret"}, "User-Agent": {""}, "Content-Type": {"application/json"}},
		Status:   403,
		Response: http.Header{"Www-Authenticate": {"secret"}, "X-Ms-Forbidden-Ip": {"secret"}},
		Peer:     netip.MustParseAddr("127.0.0.1"),
	})
	got := testkit.ReadBody(t, stream)
	const inboundJSON = `"inbound":{"authorization":true,"apiKey":true,"userAgent":true,"via":false,"contentType":"json","contentEncoding":false}`
	const outboundJSON = `"outbound":{"authorization":false,"apiKey":false,"userAgent":false,"via":true,"contentType":"json","contentEncoding":false}`
	for _, want := range []string{
		`"signal":"logs","result":"403"`, inboundJSON, outboundJSON, `"peer":"127.0.0.1"`,
		`"response":{"wwwAuthenticate":true,"forbiddenIp":true}`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("report lacks %s:\n%s", want, got)
		}
	}
	if strings.Contains(got, "secret") {
		t.Errorf("report discloses a value: %s", got)
	}
}

func TestInvalidSubscriptions(t *testing.T) {
	home := testkit.ShortHome(t)
	start(t, home)
	for _, path := range []string{"/unknown", "/headers", "/headers/unknown", "/?count=0", "/?count=1.4", "/?count="} {
		if got := request(t, home, http.MethodGet, path).StatusCode; got != http.StatusBadRequest {
			t.Errorf("GET %s = %d, want 400", path, got)
		}
	}
}

func TestSlowSubscriberIsDroppedWithoutBlocking(t *testing.T) {
	home := testkit.ShortHome(t)
	m, _ := start(t, home)
	stream := request(t, home, http.MethodGet, "/")
	large := []byte(strings.Repeat("x", 1<<20))
	// Socket buffers can absorb some frames, but never this many. None of these calls may wait.
	for range maxQueued * 4 {
		m.Begin(otlp.Logs, large, nil)(Outcome{Status: 200, Completed: true})
	}
	if _, err := io.Copy(io.Discard, stream.Body); err == nil {
		t.Error("a dropped stream ended like a complete one")
	}
}

func TestSummariesCountOnlyCompletedRequests(t *testing.T) {
	m, events := start(t, testkit.ShortHome(t))
	m.Begin(otlp.Metrics, nil, nil)(Outcome{Status: 200, Completed: true})
	m.Begin(otlp.Traces, nil, nil)(Outcome{Status: 202, Completed: true})
	m.Begin(otlp.Logs, nil, nil)(Outcome{Status: 200})
	m.summarize()
	m.summarize()
	want := strings.Join([]string{
		"[INFO] Proxy started port=4318",
		"[ERROR] POST /v1/logs → 200 interrupted",
		"[INFO] 60s HTTP 2xx: logs=0 metrics=1 traces=1",
	}, "\n")
	if got := events.Text(); got != want {
		t.Errorf("events:\n%s\nwant:\n%s", got, want)
	}
}

func TestRepeatedFailuresAreLoggedOncePerInterval(t *testing.T) {
	m, events := start(t, testkit.ShortHome(t))
	fail := func() { m.Begin(otlp.Logs, nil, nil)(Outcome{Status: 429}) }
	fail()
	fail()
	m.summarize()
	fail()
	if got := strings.Count(events.Text(), "[WARN] POST /v1/logs → 429"); got != 2 {
		t.Errorf("%d warnings, want 2:\n%s", got, events.Text())
	}
}

func TestUnsafeDirectoryDisablesOnlyObservation(t *testing.T) {
	home := testkit.ShortHome(t)
	target := filepath.Join(home, "untrusted")
	testkit.Must(t, os.Mkdir(target, 0o700))
	testkit.Must(t, os.Symlink(target, filepath.Join(home, ".otel-privacy-proxy-run")))
	m, events := start(t, home)
	m.Begin(otlp.Logs, nil, nil)(Outcome{Status: 200, Completed: true})
	if !strings.Contains(events.Text(), "[WARN] Live debug unavailable") {
		t.Errorf("events = %q", events.Text())
	}
	if entries, err := os.ReadDir(target); err != nil || len(entries) != 0 {
		t.Errorf("symlink target changed: %v, %v", entries, err)
	}
}

func TestStaleSocketIsReplacedButALiveOneIsNot(t *testing.T) {
	home := testkit.ShortHome(t)
	directory := filepath.Join(home, ".otel-privacy-proxy-run")
	testkit.Must(t, os.Mkdir(directory, 0o700))
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(directory, "debug.sock"), Net: "unix"})
	testkit.Must(t, err)
	listener.SetUnlinkOnClose(false)
	testkit.Must(t, listener.Close())

	_, first := start(t, home)
	if !strings.Contains(first.Text(), "[INFO] Live debug restored") {
		t.Errorf("events = %q", first.Text())
	}
	_, second := start(t, home)
	if !strings.Contains(second.Text(), "[WARN] Live debug unavailable") {
		t.Errorf("events = %q", second.Text())
	}
	if got := request(t, home, http.MethodHead, "/").StatusCode; got != http.StatusNoContent {
		t.Errorf("the first service stopped answering: %d", got)
	}
}
