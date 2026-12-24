# Capture Claude Code tool call samples

**English** · [한국어](fixtures.kr.md)

[Replaying existing samples](../testdata/otlp/README.md) does not require a real account. Capturing new samples counts toward your Claude Code usage.

The [capture tool](../internal/capture) selects samples from redacted data. Forwarding to the existing collector continues.

## 1. Check the proxy connection

From the repository root, check that the [macOS service](macos.md) is running with `bin/otel-privacy-proxy status`.
The collector domain must resolve only to loopback addresses on which the proxy listens.

[Check the local CA and `/preview` response on the actual listening port](macos.md#check-ipv4-and-ipv6-listeners).
For IPv4-only, check `127.0.0.1` only; for dual-stack, check `::1` too.

## 2. Start capture in the first terminal

```sh
bin/otel-privacy-proxy capture
```

When `Ready: <new UUID> <temporary directory>` appears, leave this terminal open. No model has been called yet.
The capture tool creates `probe/sample.txt` in the temporary directory and selects only events matching the new UUID.

## 3. Run the test in the second terminal

Replace `<temporary directory>` and `<new UUID>` with the values shown in the first terminal.
Set `NODE_EXTRA_CA_CERTS` to the `Root CA` path shown when [generating a certificate](https.md#generate-a-local-certificate).

```sh
(
  cd '<temporary directory>/probe' || exit 1
  NODE_EXTRA_CA_CERTS="$HOME/.config/otel-privacy-proxy/ca/<domain>/root-ca.pem" \
    claude -p --session-id '<new UUID>' --no-session-persistence --restricted --safe-mode \
    --strict-mcp-config --tools Read --max-turns 3 -- \
    'Use Read once on sample.txt in the current directory. Report only the line count. Do not read any other files.'
)
```

### Capture both successful and failed calls

Change the command above to run interactively. Interactive sessions may be saved in local history.

1. Remove `-p`, `--no-session-persistence`, and `--max-turns 3` from the command above.
2. For this command only, add `OTEL_LOGS_EXPORT_INTERVAL=5000 OTEL_METRIC_EXPORT_INTERVAL=10000` before `NODE_EXTRA_CA_CERTS`.
3. Change the prompt to `Use Read once each on sample.txt and missing.txt in the current directory. Read no other files. Report only the line count of the first file and whether the second file exists.`
4. After the response, wait 60 seconds, then exit with `/exit`.

## 4. Check saved results

When `Saved: logs …` or similar appears in the first terminal, wait for the final export, then stop the subscription with `Ctrl+C`.
Capture stops automatically after 10 minutes or 100 debug exports across all sessions, whichever comes first.

- Numbered files such as `001-logs.json` are created in the temporary directory (`0700`) with permissions `0600`. They record only the source (`masked-debug`), signal, forwarding response status, and selected `payload`. A file may be created even if forwarding fails.
- Items without a session ID or with a different session ID are excluded. Only tool decision/result logs, tool spans, output events, and token points are retained. If tracing is disabled, there may be no output events.
- The tool shifts absolute timestamps and reassigns IDs that link records. `capture.series` is a per-capture synthetic value used to distinguish token series; it does not store actual model names or attributes.

**Saved files show what the proxy produced after redaction.** Do not treat them as original input or expected test results.
Do not share the temporary directory or `Ready` output. Commit only synthetic inputs and independently written expectations. Leave out details of the capture environment and forwarding records.
