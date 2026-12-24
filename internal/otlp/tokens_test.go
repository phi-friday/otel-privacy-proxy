package otlp_test

import (
	"testing"

	"github.com/phi-friday/otel-privacy-proxy/internal/otlp"
)

func tokenExport(points string) []byte {
	return []byte(`{"resourceMetrics":[{"scopeMetrics":[{"metrics":[
		{"name":"claude_code.cost.usage","sum":{"dataPoints":[{"asDouble":99}]}},
		{"name":"claude_code.token.usage","sum":{"dataPoints":[` + points + `]}}]}]}]}`)
}

func tokenPoint(tokenType, value string) string {
	return `{"attributes":[{"key":"session.id","value":{"stringValue":"s"}},` +
		`{"key":"type","value":{"stringValue":"` + tokenType + `"}}],` + value + `}`
}

func TestCountTokens(t *testing.T) {
	got, err := otlp.CountTokens(tokenExport(
		tokenPoint("input", `"asInt":"12"`) + "," +
			tokenPoint("input", `"asDouble":3.0`) + "," +
			tokenPoint("output", `"asInt":5`) + "," +
			tokenPoint("cacheRead", `"asInt":"7"`) + "," +
			tokenPoint("cacheCreation", `"asInt":"2"`) + "," +
			tokenPoint("unknown", `"asInt":"invalid"`),
	))
	want := otlp.TokenCounts{Input: 15, Output: 5, CacheRead: 7, CacheCreation: 2}
	if err != nil || got != want {
		t.Errorf("CountTokens() = %+v, %v; want %+v", got, err, want)
	}
}

func TestCountTokensRejectsInvalidCounts(t *testing.T) {
	const largest = `"asInt":"9007199254740991"`
	for _, value := range []string{
		`"asInt":"secret"`,
		`"asInt":"+1"`,
		`"asInt":-1`,
		`"asInt":true`,
		`"asInt":null`,
		`"asDouble":0.25`,
		`"asDouble":4,"asInt":"5"`,
		`"asInt":"9007199254740992"`,
		`"asInt":1e400`,
		`"other":1`,
		largest + `},` + `{"attributes":[{"key":"type","value":{"stringValue":"input"}}],"asInt":"1"`,
	} {
		if got, err := otlp.CountTokens(tokenExport(tokenPoint("input", value))); err == nil {
			t.Errorf("CountTokens(%s) = %+v, want an error", value, got)
		}
	}
	for _, body := range []string{`{"secret":`, `{"resourceMetrics":"secret"}`, `{}`} {
		if _, err := otlp.CountTokens([]byte(body)); err == nil {
			t.Errorf("CountTokens(%s) succeeded", body)
		}
	}
}
