# What the proxy redacts and forwards

**English** · [한국어](masking.kr.md)

Once you [connect Claude Code to the proxy](../README.md#quick-start), the proxy processes [Claude Code telemetry](https://code.claude.com/docs/en/monitoring-usage) in standard OTLP JSON one field at a time.
The same rules apply when `OTEL_LOG_RAW_API_BODIES`, `OTEL_LOG_USER_PROMPTS`, `OTEL_LOG_ASSISTANT_RESPONSES`, `OTEL_LOG_TOOL_DETAILS`, or `OTEL_LOG_TOOL_CONTENT` is enabled.

## What reaches the collector

**Redaction is not anonymization.** Email addresses, user and account IDs, `organization.id`, `team.id`, request and session IDs, and model names are forwarded as-is. Personal information in these fields is not redacted separately.

| Item                                                                                                                                               | Value visible to the collector                                                   |
| -------------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------- |
| Prompts and instructions, AI reasoning and responses, API bodies, tool inputs and outputs, commands, file and repository paths, raw error messages | Text becomes `[REDACTED]`; JSON object and array strings become `"{}"` or `"[]"` |
| Token counts, cost, execution time, retries, success status, separately measured input and output sizes                                            | Original measurements                                                            |
| Histograms, trace links, status codes                                                                                                              | Original structure and values                                                    |
| Tool names in logs and spans, unregistered event and span names, unknown attribute values                                                          | Redacted by default                                                              |
| Tool names used to distinguish metrics, repository names and addresses in resources, unregistered attribute keys                                   | The same name is assigned the same alias                                         |

Even if tool input contains allowed keys such as `model` or `user.email`, the entire input is cleared. OTLP objects, arrays, and binary values retain only their respective `kvlistValue`, `arrayValue`, and `bytesValue` types; their contents are cleared.

For tool, prompt, and API body events, the proxy distinguishes content from measurements in the **log body** (`LogRecord.body`). It keeps only measurements recorded as numbers or booleans in separate fields. If it cannot tell the two apart, as with an object returned by a tool, it clears the entire body.

**Log attributes** (`LogRecord.attributes`) are different. A string in an allowed measurement field such as `duration_ms` may be forwarded even if it is not a number. `type` and `gen_ai.token.type`, which distinguish input and output tokens, are also retained.

## Names and dashboards

`claude-code`, `claude-code-desktop`, the official instrumentation scope `com.anthropic.claude_code`, and registered metric names are retained.
Other service, instrumentation-scope, and metric names are replaced with aliases because they may contain repository names. A repository name attached to the same resource or instrumentation scope uses the same alias across all three signals.

For example, tool metrics may show `Read → tool_a81f…`, `Write → tool_b392…`, then `Read → tool_a81f…` (shortened for display).
Per-tool aggregation remains possible, but dashboards that filter by the original names must be updated. Unregistered categories may be redacted so they cannot be distinguished. See [internal/otlp](../internal/otlp) for the complete rules.

## Stable aliases and key management

The first time you start the proxy in forwarding mode or install the service, it generates a random 32-byte key at `~/.config/otel-privacy-proxy/alias.key`.
Preview-only runs do not create a key. Unlike certificate paths, this path does not follow `XDG_CONFIG_HOME`.

- **macOS:** Use the login account’s `HOME` so direct runs and the service use the same key.
- **Linux CLI:** The key path is based on the runtime environment’s `HOME`. A different path may produce a different key and different aliases.

The proxy computes HMAC-SHA-256 over the purpose and original name and uses the first 128 bits as the alias. It does not store a lookup table of original names. With the same key, each tool keeps its alias across restarts, so you can identify repeated use.

Do not share the key or put it in a repository. It must be a regular file owned by the current account, with permissions `0600` or `0400`. The home, `.config`, and app directories must be owned by the current account, must not be symbolic links, and must not be writable by other accounts. The proxy will not start if the key is damaged or cannot be read safely. Check the owner, permissions, and size instead of the key contents.

**Replacing the key breaks continuity with existing time series.** Keep the current key safe if you need that continuity. To rotate the key deliberately, stop the proxy, move the existing key to a secure location, and restart the proxy. If the file is missing, a new key is generated. The key is not reread from disk while the proxy is running.

## Forwarding paths and error responses

Pass only an HTTP(S) base URL to `--forward-to`. Do not include a signal path, credentials, query, or fragment.
For example, with `--forward-to https://collector.example/otlp`, `POST /v1/logs` is sent to `https://collector.example/otlp/v1/logs`. `/v1/metrics` and `/v1/traces` work the same way.

- The collector must also accept **uncompressed OTLP/HTTP JSON**. Requests are limited to 1 MiB each; gRPC and Protobuf are not supported. Original headers, including authentication information, are not forwarded, and redirects are not followed.
- Successful collector responses, including partial success, are returned. Collector errors are returned as an HTTP status code and a generic error message; `Retry-After` is preserved for `429` and `503`. Responses compressed with anything other than gzip become `502`. The original error body is not returned.
- Connection failures, redirects, and timeouts before a response starts (10 seconds) return `502`. If the timeout is exceeded during a response, the connection is closed. The proxy uses the `Via` header to detect forwarding loops and rejects looped requests with `508`. The proxy does not store or retry requests.

An HTTPS proxy that uses the collector’s domain [relays requests other than telemetry to the actual server](https.md#web-pages-and-apis-on-the-same-domain), including authentication headers. Redaction and the limits above do not apply to those requests.

## Console and debug output

When you run the proxy from a terminal, it never prints the bodies or headers of forwarded requests, even with `--log-preview`.
This option applies only to [local preview](preview.md). With the macOS service, you can see redacted request bodies only while subscribed to [live debug output](macos.md#monitor-live-forwarding).
