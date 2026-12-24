# Preview token counts without forwarding data

**English** · [한국어](preview.kr.md)

`POST /preview` totals `claude_code.token.usage` by type for one request.
**It does not show the redacted body.** To inspect redaction results, [verify with a test log](../README.md#2-verify-redaction-with-a-test-log).

## 1. Start the preview server

If the proxy is already running, leave it running and go to step 2. The proxy never forwards `/preview` requests, even in forwarding mode.

Start from the repository root. The default address is `http://127.0.0.1:4318`; press `Ctrl+C` to stop the server.

```sh
bin/otel-privacy-proxy serve
```

Without `--forward-to`, the server accepts only `/preview`; standard OTLP paths return `404`.

If you have issued a [local certificate](https.md), the server runs over HTTPS. If you have multiple domains, specify one in the command, for example `--domain otel.example.test`.

## 2. Test with synthetic data

From another terminal, append `/preview` to the **running proxy’s address** and send a request. Use the protocol and port from the actual configuration.
For HTTPS, use the domain on the certificate, as in `https://otel.example.test:4318/preview` or `https://otel.example.test/preview` (port 443). Pass the CA file to `curl` with `--cacert`.

```sh
curl --noproxy '*' -sS http://127.0.0.1:4318/preview \
  -H 'Content-Type: application/json' --data-binary @- <<'JSON'
{"resourceMetrics":[{"scopeMetrics":[{"metrics":[{
  "name":"claude_code.token.usage",
  "sum":{"dataPoints":[
    {"attributes":[{"key":"type","value":{"stringValue":"input"}}],"asInt":"12"},
    {"attributes":[{"key":"type","value":{"stringValue":"output"}}],"asDouble":3}
  ]}
}]}]}]}
JSON
```

Expected response: `{"input":12,"output":3,"cacheRead":0,"cacheCreation":0}`

When you start the server from a terminal, the console shows only the totals for successful requests. The console labels are in Korean:

```text
[1] 필터 결과: {"input":12,"output":3,"cacheRead":0,"cacheCreation":0}
```

## View the original request body

The original request may expose sensitive information. Use this option **only with synthetic data**. The example below is for preview-only mode. Replacing a running forwarding service or proxy with this command stops OTLP forwarding.

If you started the preview server from a terminal, restart it with the same options, including any `--domain` and `--port` values, and add only `--log-preview`.

```sh
bin/otel-privacy-proxy serve --log-preview
```

For example, sending an empty metric list produces the following output:

```text
[1] 원문: {"resourceMetrics":[]}
[1] 필터 결과: {"input":0,"output":0,"cacheRead":0,"cacheCreation":0}
```

Request numbering starts at 1 each time the server starts. For successful requests, the server prints the original UTF-8 body, including whitespace and line breaks. It never prints headers or the bodies of rejected requests.

Console output may remain in terminal history or in redirected files. The server does not create its own log file and has no local authentication.

## Aggregation and errors

- The proxy counts only tokens in the current request whose `type` is `input`, `output`, `cacheRead`, or `cacheCreation`. It ignores other metrics and unknown types. It does not convert cumulative counts to deltas or combine counts across requests.
- `400`: Invalid JSON or token count, duplicate keys, or a value exceeds the safe integer range.
- `413`: The body exceeds 1 MiB.
- `415`: Only uncompressed `application/json` requests are supported.
