# Claude Code tool call test samples

**English** · [한국어](README.kr.md)

Run this command from the repository root to replay saved OTLP/HTTP JSON. You don’t need an account or a collector.

```sh
go test ./internal/otlp -run TestToolCallSamples -v
```

| Sample                                                | Behavior verified                                                                                                         |
| ----------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------- |
| `logs/tool-calls.json`, `traces/tool-calls.json`      | Redacts tool arguments, output, and errors while preserving call IDs and span relationships.                              |
| `logs/linked-call.json`                               | Links decisions and results with the same call ID even without a trace ID, and preserves measurements encoded as strings. |
| `logs/mixed-outcomes.json`                            | Distinguishes success from failure and redacts the original error text of failed calls.                                   |
| `metrics/tool-calls.json`, `metrics/token-types.json` | Distinguishes input, output, cache-read, and cache-creation tokens.                                                       |
| `metrics/multi-series.json`                           | Aggregates tokens by type across multiple time series.                                                                    |

Samples are test inputs. Expected values are defined separately in the [test code](../../internal/otlp/samples_test.go).

[Capture new samples](../../docs/fixtures.md)
