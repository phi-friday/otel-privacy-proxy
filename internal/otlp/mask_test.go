package otlp_test

import (
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/phi-friday/otel-privacy-proxy/internal/otlp"
)

// fakeAlias keeps expectations readable. The alias package tests the real pseudonyms.
func fakeAlias(kind, name string) string {
	return fmt.Sprintf("%s_%d", kind, len(name))
}

func assertMasked(t *testing.T, signal otlp.Signal, input, want string) {
	t.Helper()
	got, err := otlp.Mask([]byte(input), signal, fakeAlias)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got), "secret") {
		t.Errorf("leaked private text: %s", got)
	}
	if !reflect.DeepEqual(decode(t, got), decode(t, []byte(want))) {
		t.Errorf("Mask()\n got %s\nwant %s", got, want)
	}
}

func logs(records string) string {
	return `{"resourceLogs":[{"scopeLogs":[{"logRecords":[` + records + `]}]}]}`
}

func attribute(key, value string) string {
	return fmt.Sprintf(`{"key":%q,"value":%s}`, key, value)
}

func TestMaskLogAttributes(t *testing.T) {
	tests := []struct{ name, key, value, wantKey, want string }{
		{"known event", "event.name", `{"stringValue":"user_prompt"}`, "", ""},
		{"unknown event", "event.name", `{"stringValue":"tool secret"}`, "", `{"stringValue":"[REDACTED]"}`},
		{"metadata", "model", `{"stringValue":"opus"}`, "", ""},
		{"identifier", "user.email", `{"stringValue":"a@example.invalid"}`, "", ""},
		{"integer", "prompt_length", `{"intValue":"42"}`, "", ""},
		{"double", "cost_usd", `{"doubleValue":0.04}`, "", ""},
		{"structured metadata", "model", `{"kvlistValue":{"values":[{"key":"secret"}]}}`, "", `{"kvlistValue":{"values":[]}}`},
		{"metadata with a second member", "model", `{"stringValue":"opus","x":"secret"}`, "", `{"stringValue":"[REDACTED]"}`},
		{"invalid integer", "prompt_length", `{"intValue":"secret"}`, "", `{"stringValue":"[REDACTED]"}`},
		{"prompt", "prompt", `{"stringValue":"secret"}`, "", `{"stringValue":"[REDACTED]"}`},
		{"tool name in a log", "tool_name", `{"stringValue":"secret"}`, "", `{"stringValue":"[REDACTED]"}`},
		{"JSON object", "tool_input", `{"stringValue":" {\"secret\":1}"}`, "", `{"stringValue":"{}"}`},
		{"JSON array", "tool_parameters", `{"stringValue":" [\"secret\"]"}`, "", `{"stringValue":"[]"}`},
		{"JSON scalar", "tool_input", `{"stringValue":"42"}`, "", `{"stringValue":"[REDACTED]"}`},
		{"empty text", "tool_input", `{"stringValue":""}`, "", `{"stringValue":"[REDACTED]"}`},
		{"truncated JSON", "body", `{"stringValue":"{\"secret"}`, "", `{"stringValue":"[REDACTED]"}`},
		{"array", "output", `{"arrayValue":{"values":[{"stringValue":"secret"}]}}`, "", `{"arrayValue":{"values":[]}}`},
		{"bytes", "diff", `{"bytesValue":"c2VjcmV0"}`, "", `{"bytesValue":""}`},
		{"unknown key", "secret-key", `{"boolValue":true}`, "attr_10", `{"stringValue":"[REDACTED]"}`},
		{"known dimension", "gen_ai.operation.name", `{"stringValue":"chat"}`, "", ""},
		{"unknown dimension", "gen_ai.operation.name", `{"stringValue":"secret"}`, "", `{"stringValue":"[REDACTED]"}`},
		{"finish reason", "gen_ai.response.finish_reasons", `{"arrayValue":{"values":[{"stringValue":"stop"}]}}`, "", ""},
		{
			"unknown finish reason", "gen_ai.response.finish_reasons",
			`{"arrayValue":{"values":[{"stringValue":"stop"},{"stringValue":"secret"}]}}`, "", `{"arrayValue":{"values":[]}}`,
		},
		{"public service", "service.name", `{"stringValue":"claude-code-desktop"}`, "", ""},
		{"private service", "service.name", `{"stringValue":"secret"}`, "", `{"stringValue":"service_6"}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			wantKey, want := test.wantKey, test.want
			if wantKey == "" {
				wantKey = test.key
			}
			if want == "" {
				want = test.value
			}
			assertMasked(
				t, otlp.Logs,
				logs(`{"attributes":[`+attribute(test.key, test.value)+`]}`),
				logs(`{"attributes":[`+attribute(wantKey, want)+`]}`),
			)
		})
	}
}

func TestMaskLogBody(t *testing.T) {
	const emptyMap = `{"kvlistValue":{"values":[]}}`
	tests := []struct{ name, record, want string }{
		{
			"text", `{"body":{"stringValue":"secret"}}`,
			`{"body":{"stringValue":"[REDACTED]"}}`,
		},
		{"null", `{"body":null}`, `{"body":{"stringValue":"[REDACTED]"}}`},
		{
			"event name", `{"body":{"stringValue":"claude_code.api_request"}}`,
			`{"body":{"stringValue":"claude_code.api_request"}}`,
		},
		{
			"measurements beside opaque arguments",
			`{"eventName":"claude_code.tool_result","severityNumber":9,"severityText":"INFO","body":{"kvlistValue":{"values":[
				{"key":"retry_count","value":{"intValue":"2"}},{"key":"success","value":{"boolValue":true}},
				{"key":"duration_ms","value":{"stringValue":"secret"}},{"key":"model","value":{"stringValue":"secret"}},
				{"key":"tool_input","value":{"kvlistValue":{"values":[{"key":"model","value":{"stringValue":"secret"}}]}}}]}}}`,
			`{"eventName":"claude_code.tool_result","severityNumber":9,"severityText":"INFO","body":{"kvlistValue":{"values":[
				{"key":"retry_count","value":{"intValue":"2"}},{"key":"success","value":{"boolValue":true}},
				{"key":"tool_input","value":{"kvlistValue":{"values":[]}}}]}}}`,
		},
		{
			"ambiguous tool result",
			`{"eventName":"tool_result","body":{"kvlistValue":{"values":[{"key":"model","value":{"stringValue":"secret"}}]}}}`,
			`{"eventName":"tool_result","body":` + emptyMap + `}`,
		},
		{
			"measurements only",
			`{"eventName":"tool_result","body":{"kvlistValue":{"values":[{"key":"success","value":{"boolValue":true}}]}}}`,
			`{"eventName":"tool_result","body":` + emptyMap + `}`,
		},
		{
			"event named by an attribute",
			`{"attributes":[{"key":"event.name","value":{"stringValue":"api_request"}}],
				"body":{"kvlistValue":{"values":[{"key":"model","value":{"stringValue":"opus"}},{"key":"error","value":{"stringValue":"secret"}}]}}}`,
			`{"attributes":[{"key":"event.name","value":{"stringValue":"api_request"}}],
				"body":{"kvlistValue":{"values":[{"key":"model","value":{"stringValue":"opus"}},{"key":"error","value":{"stringValue":"[REDACTED]"}}]}}}`,
		},
		{
			"unknown event",
			`{"eventName":"secret","body":{"kvlistValue":{"values":[{"key":"model","value":{"stringValue":"secret"}}]}}}`,
			`{"eventName":"[REDACTED]","body":` + emptyMap + `}`,
		},
		{"private severity", `{"severityText":"secret","severityNumber":17}`, `{"severityText":"","severityNumber":17}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assertMasked(t, otlp.Logs, logs(test.record), logs(test.want))
		})
	}
}

func TestMaskMetrics(t *testing.T) {
	assertMasked(
		t, otlp.Metrics,
		`{"resourceMetrics":[{
			"schemaUrl":"https://example.invalid/secret",
			"resource":{"attributes":[{"key":"vcs.repository.name","value":{"stringValue":"secret"}}]},
			"scopeMetrics":[{
				"schemaUrl":"https://opentelemetry.io/schemas/1.27.0",
				"scope":{"name":"secret","version":"secret","attributes":[{"key":"repository.url","value":{"stringValue":"secret"}}]},
				"metrics":[
					{"name":"claude_code.token.usage","description":"secret","unit":"tokens",
						"metadata":[{"key":"tool_name","value":{"stringValue":"secret"}}],
						"sum":{"aggregationTemporality":1,"dataPoints":[{"asInt":"1",
							"attributes":[{"key":"tool_name","value":{"stringValue":"secret"}},{"key":"type","value":{"stringValue":"input"}}],
							"exemplars":[{"filteredAttributes":[{"key":"mcp_tool.name","value":{"stringValue":"secret"}}]}]}]}},
					{"name":"secret.metric","description":""}]},
				{"scope":{"name":"com.anthropic.claude_code","version":"2.1.351"}}]}]}`,
		`{"resourceMetrics":[{
			"schemaUrl":"",
			"resource":{"attributes":[{"key":"vcs.repository.name","value":{"stringValue":"repo_6"}}]},
			"scopeMetrics":[{
				"schemaUrl":"https://opentelemetry.io/schemas/1.27.0",
				"scope":{"name":"scope_6","version":"version_6","attributes":[{"key":"repository.url","value":{"stringValue":"repo_url_6"}}]},
				"metrics":[
					{"name":"claude_code.token.usage","description":"[REDACTED]","unit":"tokens",
						"metadata":[{"key":"tool_name","value":{"stringValue":"[REDACTED]"}}],
						"sum":{"aggregationTemporality":1,"dataPoints":[{"asInt":"1",
							"attributes":[{"key":"tool_name","value":{"stringValue":"tool_6"}},{"key":"type","value":{"stringValue":"input"}}],
							"exemplars":[{"filteredAttributes":[{"key":"mcp_tool.name","value":{"stringValue":"[REDACTED]"}}]}]}]}},
					{"name":"metric_13","description":""}]},
				{"scope":{"name":"com.anthropic.claude_code","version":"2.1.351"}}]}]}`,
	)
}

func TestMaskTraces(t *testing.T) {
	const topology = `"traceId":"11111111111111111111111111111111","spanId":"2222222222222222","parentSpanId":"3333333333333333","kind":3`
	trace := func(spans string) string {
		return `{"resourceSpans":[{"scopeSpans":[{"spans":[` + spans + `]}]}]}`
	}
	assertMasked(
		t, otlp.Traces,
		trace(`{"name":"claude_code.tool",`+topology+`,
			"attributes":[{"key":"gen_ai.usage.input_tokens","value":{"intValue":"15"}},{"key":"file_path","value":{"stringValue":"secret"}}],
			"events":[{"name":"tool.output","attributes":[{"key":"content","value":{"stringValue":"secret"}}]},{"name":"secret"}],
			"links":[{"spanId":"5555555555555555","attributes":[{"key":"file_path","value":{"stringValue":"secret"}}]}],
			"status":{"code":2,"message":"secret"}},{"name":"execute_tool secret"}`),
		trace(`{"name":"claude_code.tool",`+topology+`,
			"attributes":[{"key":"gen_ai.usage.input_tokens","value":{"intValue":"15"}},{"key":"file_path","value":{"stringValue":"[REDACTED]"}}],
			"events":[{"name":"tool.output","attributes":[{"key":"content","value":{"stringValue":"[REDACTED]"}}]},{"name":"[REDACTED]"}],
			"links":[{"spanId":"5555555555555555","attributes":[{"key":"file_path","value":{"stringValue":"[REDACTED]"}}]}],
			"status":{"code":2,"message":"[REDACTED]"}},{"name":"[REDACTED]"}`),
	)
}

func TestMaskKeepsOneResourceIdentityAcrossSignals(t *testing.T) {
	pseudonym := newAlias(t)
	service := regexp.MustCompile(`service_[0-9a-f]{32}.*repo_[0-9a-f]{32}`)
	seen := map[string]bool{}
	for signal, field := range map[otlp.Signal]string{
		otlp.Logs: "resourceLogs", otlp.Metrics: "resourceMetrics", otlp.Traces: "resourceSpans",
	} {
		got, err := otlp.Mask([]byte(`{"`+field+`":[{"resource":{"attributes":[
			{"key":"service.name","value":{"stringValue":"secret"}},
			{"key":"repository.name","value":{"stringValue":"secret"}}]}}]}`), signal, pseudonym)
		if err != nil {
			t.Fatal(err)
		}
		identity := service.FindString(string(got))
		if identity == "" {
			t.Fatalf("no aliases in %s", got)
		}
		seen[identity] = true
	}
	if len(seen) != 1 {
		t.Errorf("resource has %d identities, want 1", len(seen))
	}
}

func TestMaskKeepsExactIntegers(t *testing.T) {
	const export = `{"resourceMetrics":[{"scopeMetrics":[{"metrics":[{"name":"claude_code.token.usage",` +
		`"histogram":{"dataPoints":[{"timeUnixNano":1764567890123456789,"count":9007199254740997,` +
		`"bucketCounts":[9007199254740993],"attributes":[{"key":"input_tokens","value":{"intValue":9007199254740995}}]}]}}]}]}]}`
	assertMasked(t, otlp.Metrics, export, export)
}

func TestMaskEmptyExports(t *testing.T) {
	for _, body := range []string{`{}`, `{"resourceLogs":null}`, `{"resourceLogs":[]}`} {
		got, err := otlp.Mask([]byte(body), otlp.Logs, fakeAlias)
		if err != nil || string(got) != `{"resourceLogs":[]}` {
			t.Errorf("Mask(%s) = %s, %v", body, got, err)
		}
	}
}

func TestMaskRejectsInvalidExports(t *testing.T) {
	for _, body := range []string{
		`{`,
		`null`,
		`[]`,
		`{"resourceMetrics":[]}`,
		`{"resourceLogs":"secret"}`,
		`{"resourceLogs":[],"resourceLogs":[]}`,
		`{"resourceLogs":[{"resource":{"attributes":{"prompt":"secret"}}}]}`,
		`{"resourceLogs":[{"resource":{"attributes":[{"value":{"stringValue":"secret"}}]}}]}`,
	} {
		got, err := otlp.Mask([]byte(body), otlp.Logs, fakeAlias)
		if err == nil {
			t.Errorf("Mask(%s) = %s, want an error", body, got)
		} else if strings.Contains(err.Error(), "secret") {
			t.Errorf("error discloses the input: %v", err)
		}
	}
}
