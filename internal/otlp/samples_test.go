package otlp_test

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/phi-friday/otel-privacy-proxy/internal/alias"
	"github.com/phi-friday/otel-privacy-proxy/internal/otlp"
)

const toolArgument = `{"private_argument":"fixture-input"}`

// Only these fictional values may change. Never derive the expected export from a proxy capture.
var privateValues = map[string]string{
	"fixture-tool-1": "[REDACTED]",
	"fixture-tool-2": "[REDACTED]",
	"fixture-path":   "[REDACTED]",
	"fixture-output": "[REDACTED]",
	"fixture-error":  "[REDACTED]",
	toolArgument:     "{}",
	`[{"private_definition":"fixture-tool-1"}]`: "[]",
}

func newAlias(t *testing.T) otlp.Alias {
	t.Helper()
	pseudonym, err := alias.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return pseudonym
}

func decode(t *testing.T, data []byte) any {
	t.Helper()
	value, err := otlp.Decode(data)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

// expectMasked replaces the private strings and counts the replacements.
func expectMasked(value any, replaced *int) any {
	switch value := value.(type) {
	case map[string]any:
		for key, child := range value {
			value[key] = expectMasked(child, replaced)
		}
	case []any:
		for i, child := range value {
			value[i] = expectMasked(child, replaced)
		}
	case string:
		if masked, ok := privateValues[value]; ok {
			*replaced++
			return masked
		}
	}
	return value
}

func TestToolCallSamples(t *testing.T) {
	leak := regexp.MustCompile(`private_argument|private_definition|fixture-`)
	tests := []struct {
		file   string
		signal otlp.Signal
		// contains lists values without which the sample no longer exercises the masking.
		contains []string
		counts   otlp.TokenCounts
	}{
		{file: "logs/tool-calls.json", signal: otlp.Logs, contains: []string{"tool_input", "private_argument", "tool_result_size_bytes"}},
		{file: "logs/linked-call.json", signal: otlp.Logs, contains: []string{"fixture-tool-1", "private_argument", "tool_use_id"}},
		{file: "logs/mixed-outcomes.json", signal: otlp.Logs, contains: []string{"fixture-error", `"false"`, `"true"`}},
		{file: "traces/tool-calls.json", signal: otlp.Traces, contains: []string{"fixture-path", "fixture-output", "fixture-error"}},
		{file: "metrics/tool-calls.json", signal: otlp.Metrics, counts: otlp.TokenCounts{Input: 852, Output: 36}},
		{
			file: "metrics/token-types.json", signal: otlp.Metrics,
			counts: otlp.TokenCounts{Input: 4, Output: 332, CacheRead: 4901, CacheCreation: 1679},
		},
		{
			file: "metrics/multi-series.json", signal: otlp.Metrics,
			counts: otlp.TokenCounts{Input: 1287, Output: 696, CacheRead: 3407, CacheCreation: 3768},
		},
	}
	for _, test := range tests {
		t.Run(test.file, func(t *testing.T) {
			input, err := os.ReadFile(filepath.Join("../../testdata/otlp", test.file))
			if err != nil {
				t.Fatal(err)
			}
			for _, text := range test.contains {
				if !strings.Contains(string(input), text) {
					t.Errorf("sample no longer contains %q", text)
				}
			}
			outgoing, err := otlp.Mask(input, test.signal, newAlias(t))
			if err != nil {
				t.Fatal(err)
			}
			if match := leak.Find(outgoing); match != nil {
				t.Errorf("leaked %q", match)
			}
			replaced := 0
			want := expectMasked(decode(t, input), &replaced)
			if got := decode(t, outgoing); !reflect.DeepEqual(got, want) {
				t.Errorf("masked export changed more than the private values:\n got %s", outgoing)
			}
			if test.signal != otlp.Metrics {
				if replaced == 0 {
					t.Error("sample holds no private values")
				}
				return
			}
			counts, err := otlp.CountTokens(outgoing)
			if err != nil || counts != test.counts {
				t.Errorf("CountTokens() = %+v, %v; want %+v", counts, err, test.counts)
			}
		})
	}
}
