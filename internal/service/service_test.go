package service

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/phi-friday/otel-privacy-proxy/internal/monitor"
	"github.com/phi-friday/otel-privacy-proxy/internal/otlp"
	"github.com/phi-friday/otel-privacy-proxy/internal/proxy"
	"github.com/phi-friday/otel-privacy-proxy/internal/testkit"
)

func TestEventLogDropsEventsInsteadOfQueueing(t *testing.T) {
	release := make(chan struct{})
	var started atomic.Int32
	events := newEventLog(func(context.Context, command) (result, error) {
		started.Add(1)
		<-release
		return result{}, nil
	})
	for range maxEmitting * 3 {
		events.emit("[INFO] event")
	}
	close(release)
	events.tasks.Wait()
	if got := started.Load(); got != maxEmitting {
		t.Errorf("%d log processes, want %d", got, maxEmitting)
	}
}

// socketFile is a bound socket like those launchd passes to a job.
func socketFile(t *testing.T, network, address string) (*os.File, int) {
	t.Helper()
	if network == "udp" {
		conn, err := new(net.ListenConfig).ListenPacket(t.Context(), network, address)
		testkit.Must(t, err)
		defer conn.Close()
		file, err := conn.(*net.UDPConn).File()
		testkit.Must(t, err)
		return file, conn.LocalAddr().(*net.UDPAddr).Port
	}
	listener, err := new(net.ListenConfig).Listen(t.Context(), network, address)
	testkit.Must(t, err)
	defer listener.Close()
	file, err := listener.(*net.TCPListener).File()
	testkit.Must(t, err)
	return file, listener.Addr().(*net.TCPAddr).Port
}

func TestActivatedSocketsServeBothLoopbacks(t *testing.T) {
	ipv4, port := socketFile(t, "tcp", "127.0.0.1:0")
	ipv6, _ := socketFile(t, "tcp", "[::1]:"+strconv.Itoa(port))
	listeners, err := adoptSockets([]*os.File{ipv6, ipv4}, port)
	testkit.Must(t, err)

	home := testkit.ShortHome(t)
	events := new(testkit.Log)
	p, err := proxy.New(proxy.Config{Port: port}, proxy.Options{Home: home, Dual: true, Monitor: monitor.New(home, events.Add)})
	testkit.Must(t, err)
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- p.Serve(ctx, listeners...) }()
	for _, host := range []string{proxy.Host, proxy.HostIPv6} {
		url := "http://" + net.JoinHostPort(host, strconv.Itoa(port)) + "/preview"
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(`{"resourceMetrics":[]}`))
		testkit.Must(t, err)
		request.Header.Set("Content-Type", "application/json")
		response, err := http.DefaultClient.Do(request)
		testkit.Must(t, err)
		if body := testkit.ReadBody(t, response); response.StatusCode != http.StatusOK || !strings.Contains(body, `"input":0`) {
			t.Errorf("%s = %d %s", host, response.StatusCode, body)
		}
	}
	stop()
	testkit.Must(t, <-done)
}

func TestUnexpectedActivatedSocketsAreClosed(t *testing.T) {
	tests := map[string]func(t *testing.T) ([]*os.File, int){
		"missing IPv6": func(t *testing.T) ([]*os.File, int) {
			ipv4, port := socketFile(t, "tcp", "127.0.0.1:0")
			return []*os.File{ipv4}, port
		},
		"wrong port": func(t *testing.T) ([]*os.File, int) {
			ipv4, port := socketFile(t, "tcp", "127.0.0.1:0")
			ipv6, _ := socketFile(t, "tcp", "[::1]:0")
			return []*os.File{ipv4, ipv6}, port
		},
		"UDP": func(t *testing.T) ([]*os.File, int) {
			ipv4, port := socketFile(t, "tcp", "127.0.0.1:0")
			ipv6, _ := socketFile(t, "udp", "[::1]:"+strconv.Itoa(port))
			return []*os.File{ipv4, ipv6}, port
		},
		"not a socket": func(t *testing.T) ([]*os.File, int) {
			ipv4, port := socketFile(t, "tcp", "127.0.0.1:0")
			file, err := os.Open(os.DevNull)
			testkit.Must(t, err)
			return []*os.File{ipv4, file}, port
		},
	}
	for name, open := range tests {
		t.Run(name, func(t *testing.T) {
			files, port := open(t)
			if listeners, err := adoptSockets(files, port); err == nil || listeners != nil {
				t.Errorf("adoptSockets() = %v, %v", listeners, err)
			}
			listener, err := proxy.Listen(t.Context(), proxy.Host, port)
			testkit.Must(t, err) // The port is free only if every descriptor was closed.
			testkit.Must(t, listener.Close())
		})
	}
}

func TestDebugFiltersTheLiveStream(t *testing.T) {
	home := testkit.ShortHome(t)
	m := monitor.New(home, func(string) {})
	m.Start(t.Context(), 4318)
	defer m.Close()
	var stdout strings.Builder
	connected := make(notifier, 1)
	done := make(chan error, 1)
	go func() {
		done <- Debug(t.Context(), home, DebugOptions{Signal: otlp.Traces, Count: 1}, &stdout, connected)
	}()
	if notice := <-connected; !strings.Contains(notice, "connected") {
		t.Errorf("notice = %q", notice)
	}
	for _, signal := range []otlp.Signal{otlp.Logs, otlp.Traces} {
		m.Begin(signal, []byte(signal), nil)(monitor.Outcome{Status: 200, Completed: true})
	}
	testkit.Must(t, <-done)
	if got := stdout.String(); !strings.Contains(got, "traces\n") || strings.Contains(got, "logs") {
		t.Errorf("stream = %q", got)
	}
}

// notifier passes on what is written to it.
type notifier chan string

func (n notifier) Write(text []byte) (int, error) {
	n <- string(text)
	return len(text), nil
}

func TestHeaderDiagnosticsRefusePayloadStreams(t *testing.T) {
	home := testkit.ShortHome(t)
	directory := filepath.Join(home, ".otel-privacy-proxy-run")
	testkit.Must(t, os.Mkdir(directory, 0o700))
	listener, err := new(net.ListenConfig).Listen(t.Context(), "unix", filepath.Join(directory, "debug.sock"))
	testkit.Must(t, err)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = w.Write([]byte("secret"))
	}))
	testkit.Must(t, server.Listener.Close())
	server.Listener = listener
	server.Start()
	defer server.Close()
	var stdout, stderr strings.Builder
	err = Debug(t.Context(), home, DebugOptions{Headers: true}, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "header diagnostics unavailable") || stdout.Len() > 0 {
		t.Errorf("Debug() = %v, printed %q", err, stdout.String())
	}
}
