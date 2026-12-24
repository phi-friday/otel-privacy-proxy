# Local OTLP redaction proxy for Claude Code

**English** · [한국어](README.kr.md)

This proxy redacts sensitive data on your machine before Claude Code sends logs, metrics, and traces to an OpenTelemetry collector.
It removes prompts, responses, tool inputs and outputs, and file paths while preserving token counts, costs, durations, and success or failure status.

**Redaction does not guarantee anonymity.** Email addresses, user and session IDs, and model names may still reach the collector unchanged.
See [what the proxy redacts and forwards](docs/masking.md) for details.

## Quick start

You'll need [Go 1.27.5](https://go.dev/dl/) and a collector that accepts **uncompressed OTLP/HTTP JSON**.
On macOS, you also need the Xcode Command Line Tools. If you don't have a collector, you can [preview token counts without forwarding data](docs/preview.md).

The example below uses HTTP without a local certificate. If you already have a certificate, follow the [HTTPS setup guide](docs/https.md) instead.

```text
Claude Code → local proxy (127.0.0.1:4318) → collector (e.g., 127.0.0.1:14318)
```

### 1. Start the proxy

From the repository root, build the program and start it, replacing the example URL with **your collector's base URL**.
The proxy appends paths such as `/v1/logs`. It does not forward authentication headers of telemetry requests to the collector.

```sh
make serve ARGS='--forward-to http://127.0.0.1:14318'
```

Run `make` on its own to list every command, such as `make cert` for certificates and `make install` for the service. Pass options in `ARGS`.
`bin/otel-privacy-proxy <command> <options>` in the guides is the same as `make <command> ARGS='<options>'`. `make build` creates the executable.

### 2. Verify redaction with a test log

Send this request from a second terminal. **The proxy forwards this test log to the collector.**

```sh
curl --noproxy '*' -i http://127.0.0.1:4318/v1/logs \
  -H 'Content-Type: application/json' \
  -d '{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"body":{"stringValue":"test message"}}]}]}]}'
```

Check that the log body at the collector reads `[REDACTED]` instead of `test message`.
An HTTP 2xx response alone doesn't confirm that the collector stored every log. If you get a `502`, check the collector's URL and make sure it's running.

### 3. Connect Claude Code

Add the following entries to the existing `env` object in Claude Code's `settings.json`. Use **the proxy's URL**, not the collector's.

```json
{
  "env": {
    "CLAUDE_CODE_ENABLE_TELEMETRY": "1",
    "OTEL_METRICS_EXPORTER": "otlp",
    "OTEL_LOGS_EXPORTER": "otlp",
    "OTEL_EXPORTER_OTLP_PROTOCOL": "http/json",
    "OTEL_EXPORTER_OTLP_ENDPOINT": "http://127.0.0.1:4318"
  }
}
```

To send traces as well, add `CLAUDE_CODE_ENHANCED_TELEMETRY_BETA=1` and `OTEL_TRACES_EXPORTER=otlp`.

**Before you restart Claude Code**, check for separate endpoint and protocol settings for logs, metrics, and traces.
`OTEL_EXPORTER_OTLP_{LOGS,METRICS,TRACES}_ENDPOINT` and the corresponding `_PROTOCOL` settings override the shared settings above. The proxy cannot redact data that bypasses it, for example via `BETA_TRACING_ENDPOINT`.

Restart Claude Code, send a message that contains no sensitive information, and check the collector for logs and metrics.
To stop the proxy, press `Ctrl+C` in the terminal where you started it.

## Guides

- [Start at login on macOS and verify forwarding](docs/macos.md) · [Troubleshoot HTTP 403 errors](docs/macos.md#troubleshoot-http-403-without-request-bodies)
- [Set up a local HTTPS certificate](docs/https.md) · [Keep your existing collector domain](docs/https.md#use-the-same-domain-as-the-collector) · [Trust the CA in browsers](docs/https.md#trust-the-ca-in-browsers)
- [Redaction rules and alias key management](docs/masking.md) · [Forwarding paths and error responses](docs/masking.md#forwarding-paths-and-error-responses)
- [Preview token counts without forwarding data](docs/preview.md)
- [Development and testing (in Korean)](AGENTS.md) · [Replay test samples](testdata/otlp/README.md) · [Capture new samples](docs/fixtures.md)

## License

[GNU AGPL v3.0 or later](LICENSE)
