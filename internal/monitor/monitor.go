// Package monitor reports forwarding results to the service log and to live debug subscribers.
package monitor

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/phi-friday/otel-privacy-proxy/internal/otlp"
)

const (
	// PIDHeader identifies the process that answers a readiness check.
	PIDHeader = "X-Proxy-Pid"

	summaryInterval = time.Minute
	writeTimeout    = 3 * time.Second
	// maxQueued bounds the memory a slow subscriber can hold.
	maxQueued = 8
)

// Outcome describes what happened to one forwarded request.
type Outcome struct {
	// Request holds the headers set on the outgoing request.
	Request http.Header
	// Status is zero when the collector did not respond.
	Status   int
	Response http.Header
	Peer     netip.Addr
	// Completed means a 2xx response was relayed in full.
	Completed bool
}

func (o Outcome) result() string {
	switch {
	case o.Status == 0:
		return "no response"
	case o.Status < 300 && !o.Completed:
		return fmt.Sprintf("%d interrupted", o.Status)
	default:
		return strconv.Itoa(o.Status)
	}
}

type viewer struct {
	signal      otlp.Signal // Empty for all signals.
	headersOnly bool
	limited     bool
	remaining   int // Requests still to reserve, if limited.
	pending     int // Reserved requests without a result.
	frames      chan []byte
	dropped     bool
}

// Monitor observes forwarded requests without delaying them.
type Monitor struct {
	home   string
	log    func(message string)
	server *http.Server
	stop   context.CancelFunc
	tasks  sync.WaitGroup

	mu       sync.Mutex
	viewers  map[*viewer]struct{}
	counts   map[otlp.Signal]int
	warnings map[string]struct{}
}

// New returns a monitor that writes sanitized events to log, which must not block.
func New(home string, logEvent func(message string)) *Monitor {
	m := &Monitor{
		home:     home,
		log:      logEvent,
		stop:     func() {},
		viewers:  map[*viewer]struct{}{},
		counts:   map[otlp.Signal]int{},
		warnings: map[string]struct{}{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("HEAD /{$}", identify)
	mux.HandleFunc("GET /{$}", m.subscribe)
	mux.HandleFunc("GET /{signal}", m.subscribe)
	mux.HandleFunc("GET /headers/{$}", m.subscribeHeaders)
	mux.HandleFunc("GET /headers/{signal}", m.subscribeHeaders)
	m.server = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	return m
}

// Log writes a sanitized event to the service log.
func (m *Monitor) Log(message string) {
	m.log(message)
}

// Start announces the proxy and opens the debug socket.
// Forwarding must not depend on observation, so failures are only logged.
func (m *Monitor) Start(ctx context.Context, port int) {
	ctx, m.stop = context.WithCancel(ctx)
	m.log(fmt.Sprintf("[INFO] Proxy started port=%d", port))
	m.tasks.Go(func() {
		ticker := time.NewTicker(summaryInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				m.summarize()
			case <-ctx.Done():
				return
			}
		}
	})
	listener, restored, err := listen(ctx, m.home)
	if err != nil {
		m.log("[WARN] Live debug unavailable")
		return
	}
	if restored {
		m.log("[INFO] Live debug restored")
	}
	m.tasks.Go(func() {
		_ = m.server.Serve(listener) // The error may contain the socket path.
		if ctx.Err() == nil {
			m.log("[WARN] Live debug unavailable")
		}
	})
}

// Close disconnects all subscribers and waits for background work to stop.
func (m *Monitor) Close() error {
	m.stop()
	err := m.server.Close()
	m.tasks.Wait()
	return err
}

func (m *Monitor) summarize() {
	m.mu.Lock()
	defer m.mu.Unlock()
	clear(m.warnings)
	if len(m.counts) == 0 {
		return
	}
	m.log(fmt.Sprintf(
		"[INFO] 60s HTTP 2xx: logs=%d metrics=%d traces=%d",
		m.counts[otlp.Logs], m.counts[otlp.Metrics], m.counts[otlp.Traces],
	))
	clear(m.counts)
}

// Begin records the dispatch of a request. Call the returned function once with its outcome.
func (m *Monitor) Begin(signal otlp.Signal, body []byte, inbound http.Header) func(Outcome) {
	started := time.Now()
	viewers := m.reserve(signal)
	return func(outcome Outcome) {
		elapsed := time.Since(started).Round(time.Millisecond).Milliseconds()
		result := outcome.result()

		m.mu.Lock()
		defer m.mu.Unlock()
		m.record(signal, outcome, result)
		for _, v := range viewers {
			var frame []byte
			if v.headersOnly {
				frame = headerFrame(headerReport{
					Signal:   signal,
					Result:   result,
					Ms:       elapsed,
					Inbound:  summarizeRequest(inbound),
					Outbound: summarizeRequest(outcome.Request),
					Response: summarizeResponse(outcome.Response),
				}, outcome.Peer)
			} else {
				frame = fmt.Appendf(nil, "[DEBUG] POST %s → %s (%dms)\n%s\n", signal.Path(), result, elapsed, body)
			}
			m.deliver(v, frame)
		}
	}
}

// reserve counts a request when it is dispatched, not when it finishes.
// Later subscribers never see requests that were already in flight.
func (m *Monitor) reserve(signal otlp.Signal) []*viewer {
	m.mu.Lock()
	defer m.mu.Unlock()
	var reserved []*viewer
	for v := range m.viewers {
		if v.signal != "" && v.signal != signal {
			continue
		}
		v.pending++
		if v.limited {
			v.remaining--
			if v.remaining == 0 {
				delete(m.viewers, v)
			}
		}
		reserved = append(reserved, v)
	}
	return reserved
}

func (m *Monitor) record(signal otlp.Signal, outcome Outcome, result string) {
	if outcome.Completed {
		m.counts[signal]++
		return
	}
	level := "ERROR"
	if outcome.Status >= 300 && outcome.Status < 500 {
		level = "WARN"
	}
	message := fmt.Sprintf("[%s] POST %s → %s", level, signal.Path(), result)
	if _, repeated := m.warnings[message]; !repeated {
		m.warnings[message] = struct{}{}
		m.log(message)
	}
}

func (m *Monitor) deliver(v *viewer, frame []byte) {
	v.pending--
	if v.dropped {
		return
	}
	select {
	case v.frames <- frame:
	default:
		m.drop(v)
		return
	}
	if v.limited && v.remaining == 0 && v.pending == 0 {
		close(v.frames)
	}
}

// drop ends a stream that cannot keep up. The caller holds the lock.
func (m *Monitor) drop(v *viewer) {
	v.dropped = true
	delete(m.viewers, v)
	close(v.frames)
}

func headerFrame(report headerReport, peer netip.Addr) []byte {
	if peer.IsValid() {
		report.Peer = new(peer.String())
	}
	frame, err := json.Marshal(report)
	if err != nil {
		return nil // Unreachable: the report has only strings, numbers and booleans.
	}
	return append(frame, '\n')
}

func identify(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set(PIDHeader, strconv.Itoa(os.Getpid()))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

func (m *Monitor) subscribe(w http.ResponseWriter, r *http.Request) {
	m.stream(w, r, &viewer{}, "text/plain; charset=utf-8")
}

func (m *Monitor) subscribeHeaders(w http.ResponseWriter, r *http.Request) {
	m.stream(w, r, &viewer{headersOnly: true}, HeaderStreamType)
}

func (m *Monitor) stream(w http.ResponseWriter, r *http.Request, v *viewer, contentType string) {
	if name := r.PathValue("signal"); name != "" {
		signal, ok := otlp.ParseSignal(name)
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		v.signal = signal
	}
	if r.URL.Query().Has("count") {
		count, err := strconv.Atoi(r.URL.Query().Get("count"))
		if err != nil || count < 1 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		v.limited, v.remaining = true, count
	}
	v.frames = make(chan []byte, maxQueued)

	m.mu.Lock()
	m.viewers[v] = struct{}{}
	m.mu.Unlock()
	defer m.unsubscribe(v)

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	controller := http.NewResponseController(w)
	if err := controller.Flush(); err != nil {
		return
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case frame, open := <-v.frames:
			if !open {
				if m.wasDropped(v) {
					// Abort, so that the subscriber can tell a dropped stream from a finished one.
					panic(http.ErrAbortHandler)
				}
				return
			}
			if err := write(w, controller, frame); err != nil {
				panic(http.ErrAbortHandler)
			}
		}
	}
}

func write(w io.Writer, controller *http.ResponseController, frame []byte) error {
	if err := controller.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil {
		return err
	}
	if _, err := w.Write(frame); err != nil {
		return err
	}
	return controller.Flush()
}

func (m *Monitor) unsubscribe(v *viewer) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.viewers, v)
	// In-flight requests may still hold the viewer. Their results are discarded.
	v.dropped = true
}

func (m *Monitor) wasDropped(v *viewer) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return v.dropped
}
