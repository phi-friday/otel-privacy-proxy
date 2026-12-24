package capture

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/phi-friday/otel-privacy-proxy/internal/monitor"
	"github.com/phi-friday/otel-privacy-proxy/internal/otlp"
	"github.com/phi-friday/otel-privacy-proxy/internal/testkit"
)

const (
	privateIDs = `"traceId":"1234567890abcdef1234567890abcdef","spanId":"abcdabcdabcdabcd"`
	private    = `private|@|1234567890abcdef|abcdabcd|1899999999`
)

func attr(key, value string) string {
	return fmt.Sprintf(`{"key":%q,"value":{"stringValue":%q}}`, key, value)
}

var session = attr("session.id", "private-session")

func toolLog(attributes ...string) string {
	attributes = append([]string{attr("event.name", "tool_result"), attr("tool_use_id", "private-call")}, attributes...)
	return `{"body":{"stringValue":"claude_code.tool_result"},` + privateIDs +
		`,"timeUnixNano":"1899999999123456789","attributes":[` + strings.Join(attributes, ",") + `]}`
}

func logs(records ...string) string {
	return `{"resourceLogs":[{"resource":{"name":"private-host"},"scopeLogs":[{"logRecords":[` + strings.Join(records, ",") + `]}]}]}`
}

func traces(span string) string {
	return `{"resourceSpans":[{"scopeSpans":[{"spans":[` + span + `,{"name":"private-span","attributes":[` + session + `]}]}]}]}`
}

func metrics(points ...string) string {
	return `{"resourceMetrics":[{"scopeMetrics":[{"metrics":[{"name":"claude_code.token.usage","sum":{` +
		`"aggregationTemporality":1,"isMonotonic":true,"dataPoints":[` + strings.Join(points, ",") + `]}}]}]}]}`
}

// selectJSON returns the selection as JSON, or an empty string if nothing was selected.
func selectJSON(t *testing.T, s *Selector, signal otlp.Signal, payload string) (string, error) {
	t.Helper()
	value, err := otlp.Decode([]byte(payload))
	testkit.Must(t, err)
	selected, err := s.Select(signal, value)
	if err != nil || selected == nil {
		return "", err
	}
	data, err := json.Marshal(selected, json.Deterministic(true))
	testkit.Must(t, err)
	if match := regexp.MustCompile(private).Find(data); match != nil {
		t.Errorf("sample contains %q: %s", match, data)
	}
	return string(data), nil
}

func mustSelect(t *testing.T, s *Selector, signal otlp.Signal, payload string) string {
	t.Helper()
	selected, err := selectJSON(t, s, signal, payload)
	testkit.Must(t, err)
	return selected
}

func assertContains(t *testing.T, text string, wanted ...string) {
	t.Helper()
	for _, want := range wanted {
		if !strings.Contains(text, want) {
			t.Errorf("missing %s in %s", want, text)
		}
	}
}

func TestSelectOnlyTheCapturedSession(t *testing.T) {
	s := NewSelector("private-session")
	foreign := toolLog(attr("session.id", "private-other"), attr("tool_input", "private-input"))
	if got := mustSelect(t, s, otlp.Logs, logs(foreign, toolLog(), toolLog(session, session))); got != "" {
		t.Errorf("selected %s", got)
	}
	got := mustSelect(t, s, otlp.Logs, logs(foreign, toolLog(
		session, attr("user.email", "private@example.invalid"), attr("private-key", "private-value"),
		attr("tool_input", "{}"), attr("tool_name", "[REDACTED]"), attr("tool_result_size_bytes", "42"),
		attr("duration_ms", "private-time"), attr("success", "true"),
		`{"key":"tool_input_size_bytes","value":{"intValue":"11","extra":"private-extra"}}`,
	)))
	assertContains(t, got, `"tool_input"`, `"stringValue":"42"`, `"stringValue":"true"`)
	if strings.Contains(got, `"11"`) {
		t.Errorf("kept a value with an unknown member: %s", got)
	}
}

func TestSpansKeepRelativeTimeStatusAndLinks(t *testing.T) {
	s := NewSelector("private-session")
	log := mustSelect(t, s, otlp.Logs, logs(toolLog(session)))
	trace := func(content string) string {
		return traces(`{"name":"claude_code.tool",` + privateIDs +
			`,"startTimeUnixNano":"1899999999123456789","endTimeUnixNano":1899999999123456810,"attributes":[` +
			session + `,` + attr("gen_ai.tool.call.id", "private-call") + `],"status":{"code":2,"message":"[REDACTED]"},` +
			`"events":[{"name":"tool.output","attributes":[` + attr("content", content) + `]}]}`)
	}
	got := mustSelect(t, s, otlp.Traces, trace("[REDACTED]"))
	assertContains(t, got, "1700000000000000021", `"code":2`, "tool.output")
	for _, pattern := range []string{`"spanId":"[0-9a-f]+"`, `call-[0-9a-f]+`} {
		link := regexp.MustCompile(pattern).FindString(log)
		if link == "" {
			t.Errorf("log lacks %s", pattern)
		}
		assertContains(t, got, link)
	}
	if _, err := selectJSON(t, s, otlp.Traces, trace("private-content")); !errors.Is(err, errUnmasked) {
		t.Errorf("leaked output: %v", err)
	}
}

func TestEventsInheritButCannotOverrideTheSession(t *testing.T) {
	var events []string
	for i, tags := range [][]string{{}, {session}, {session, session}, {attr("session.id", "other")}} {
		tags = append(tags, attr("duration_ms", fmt.Sprint(90+i)))
		events = append(events, `{"name":"tool.output","attributes":[`+strings.Join(tags, ",")+`]}`)
	}
	got := mustSelect(t, NewSelector("private-session"), otlp.Traces, traces(
		`{"name":"claude_code.tool","attributes":[`+session+`],"events":[`+strings.Join(events, ",")+`]}`,
	))
	assertContains(t, got, `"90"`, `"91"`)
	if strings.Contains(got, `"92"`) || strings.Contains(got, `"93"`) {
		t.Errorf("selected an event of another session: %s", got)
	}
}

func TestStructuredLogBodies(t *testing.T) {
	s := NewSelector("private-session")
	event := func(body string) string {
		return logs(`{"eventName":"tool_result","attributes":[` + session + `],"body":` + body + `}`)
	}
	got := mustSelect(t, s, otlp.Logs, event(`{"kvlistValue":{"values":[`+attr("tool_input", "{}")+`,{"key":"duration_ms","value":{"intValue":"7"}}]}}`))
	assertContains(t, got, "tool_input", `"intValue":"7"`)
	if _, err := selectJSON(t, s, otlp.Logs, event(`{"stringValue":"private-text"}`)); !errors.Is(err, errUnmasked) {
		t.Errorf("arbitrary body: %v", err)
	}
}

func TestTokenPoints(t *testing.T) {
	point := func(value, session string, attributes ...string) string {
		return `{` + value + `,"startTimeUnixNano":"1899999999123456789","exemplars":[{"private":true}],"attributes":[` +
			strings.Join(append(attributes, session), ",") + `]}`
	}
	input := attr("type", "input")
	got := mustSelect(t, NewSelector("private-session"), otlp.Metrics, metrics(
		point(`"asDouble":213`, session, input, attr("model", "private-a")),
		point(`"asInt":214`, session, input, attr("model", "private-b")),
		point(`"asInt":"215"`, session, input, attr("model", "private-a")),
		point(`"asInt":1`, session, attr("type", "private-type")),
		point(`"asInt":2`, attr("session.id", "other"), input),
		point(`"asDouble":"private-text"`, session, input),
		point(`"asDouble":3,"asInt":3`, session, input),
	))
	assertContains(t, got, `"asDouble":213`, `"asInt":"214"`, `"asInt":"215"`)
	series := regexp.MustCompile(`series-[0-9a-f]+`).FindAllString(got, -1)
	if len(series) != 3 || series[0] == series[1] || series[0] != series[2] {
		t.Errorf("series = %q", series)
	}
}

func TestLeaksRejectTheWholeExport(t *testing.T) {
	for _, value := range []string{
		attr("tool_input", `{"private-key":42}`),
		attr("tool_name", "private-name"),
		`{"key":"tool_output","value":{"kvlistValue":{"values":[{"key":"private-key"}]}}}`,
		`{"key":"tool_input","value":{"stringValue":"{}","extra":"private-extra"}}`,
		attr("model", "prefix: "+fileMarker),
	} {
		_, err := selectJSON(t, NewSelector("private-session"), otlp.Logs, logs(toolLog(session), toolLog(session, value)))
		if !errors.Is(err, errUnmasked) {
			t.Errorf("%s: %v", value, err)
		}
	}
	other := logs(toolLog(attr("session.id", "other"), attr("model", fileMarker)))
	if got := mustSelect(t, NewSelector("private-session"), otlp.Logs, other); got != "" {
		t.Errorf("selected %s", got)
	}
}

// startCapture runs a capture against a monitor and returns the announced session and directory.
func startCapture(t *testing.T) (m *monitor.Monitor, session, directory string, output *testkit.Log, stop func() error) {
	t.Helper()
	home := testkit.ShortHome(t)
	t.Setenv("TMPDIR", home)
	m = monitor.New(home, func(string) {})
	m.Start(t.Context(), 4318)
	output = new(testkit.Log)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, home, output) }()
	output.WaitFor(t, "Ready: ")
	ready := regexp.MustCompile(`^Ready: ([0-9a-f-]{36}) (.+)$`).FindStringSubmatch(output.Text())
	if ready == nil {
		t.Fatalf("output = %q", output.Text())
	}
	return m, ready[1], ready[2], output, func() error {
		cancel()
		return <-done
	}
}

func TestCaptureSavesPrivateSamples(t *testing.T) {
	m, id, directory, output, stop := startCapture(t)
	defer m.Close()
	export := logs(
		toolLog(attr("session.id", "private-other"), attr("tool_input", "other-private")),
		toolLog(attr("session.id", id), attr("tool_input", "{}"), attr("duration_ms", "42")),
	)
	m.Begin(otlp.Metrics, []byte(`{"resourceMetrics":[]}`), nil)(monitor.Outcome{Status: 200, Completed: true})
	m.Begin(otlp.Logs, []byte(export), nil)(monitor.Outcome{Status: 403})
	output.WaitFor(t, "Saved: logs 403")
	testkit.Must(t, stop())

	samples, err := filepath.Glob(filepath.Join(directory, "*.json"))
	testkit.Must(t, err)
	if len(samples) != 1 || filepath.Base(samples[0]) != "001-logs.json" {
		t.Fatalf("samples = %q", samples)
	}
	for path, want := range map[string]os.FileMode{directory: 0o700, samples[0]: 0o600} {
		info, err := os.Stat(path)
		testkit.Must(t, err)
		if info.Mode().Perm() != want {
			t.Errorf("%s mode = %v", path, info.Mode())
		}
	}
	data, err := os.ReadFile(samples[0])
	testkit.Must(t, err)
	assertContains(t, string(data), `"source": "masked-debug"`, `"status": "403"`, `"42"`, `"timeUnixNano": "1700000000000000000"`)
	if regexp.MustCompile(private + "|" + id).Match(data) {
		t.Errorf("sample discloses private text: %s", data)
	}
}

func TestCaptureStopsAtALeak(t *testing.T) {
	m, id, directory, _, stop := startCapture(t)
	defer m.Close()
	leak := logs(toolLog(attr("session.id", id), attr("tool_input", "private")))
	m.Begin(otlp.Logs, []byte(leak), nil)(monitor.Outcome{Status: 200, Completed: true})
	testkit.Eventually(t, "the capture to end", func() bool {
		entries, err := os.ReadDir(directory)
		return err == nil && len(entries) == 1
	})
	if err := stop(); err == nil || strings.Contains(err.Error(), "private") {
		t.Errorf("Run() = %v", err)
	}
	if samples, _ := filepath.Glob(filepath.Join(directory, "*.json")); len(samples) != 0 {
		t.Errorf("saved a leak: %q", samples)
	}
}
