# Run the proxy automatically and verify forwarding on macOS

**English** · [한국어](macos.kr.md)

Once you’ve [run the proxy from a terminal](../README.md#quick-start) and verified the connection, install it as a service to keep it running when you close the terminal.
If the service is already installed, see [Service logs and management](#service-logs-and-management), [Monitor live forwarding](#monitor-live-forwarding), or [Troubleshoot HTTP 403 without request bodies](#troubleshoot-http-403-without-request-bodies).

## Install

Use your login account’s `HOME`. Your version of macOS must support `/usr/bin/log emit --public`.
**Run as a regular user.** Do not use `sudo bin/otel-privacy-proxy install`. If you need HTTPS, prepare [the certificate and domain](https.md) before installation.

If you started the proxy in a terminal, stop it with `Ctrl+C`. Run the following command from the repository root, replacing the example URL with your collector’s base URL:

```sh
bin/otel-privacy-proxy install --port 4318 --forward-to http://127.0.0.1:14318
```

1. Check `Forward to` (collector), `Local bind` (local listening address), and `Client endpoint` (address to enter in Claude Code). For HTTPS, use the certificate domain, not an IP address.
2. Enter `y` to register, or press Enter to cancel. The terminal asks for final confirmation even if you specify all arguments. If you do not have permission to listen on HTTPS port 443, follow [the system registration procedure](#https-socket-activation-on-port-443).
3. Run `bin/otel-privacy-proxy status` and look for `state = running`. In `bin/otel-privacy-proxy logs`, check for `Proxy started port=4318` **from the current run**. For HTTPS, also check for `Local mapping verified`. If there is an address warning, fix name resolution before sending real data.

If your account can open the port, the installer creates `~/Library/LaunchAgents/local.otel-privacy-proxy.plist` and registers the service immediately.
The service starts at login and `launchd` restarts it if it exits unexpectedly. Registration alone doesn’t confirm that the proxy is listening or can reach the collector.
The installer does not change `/etc/hosts`, the trust store, or Claude Code settings.

### Port selection and automation

Running `bin/otel-privacy-proxy install` without arguments prompts for the collector address and local listening port. The installer skips prompts for values you supply with `--forward-to` or `--port`.
**The local listening port is the port Claude Code connects to.** It can differ from the collector port.

- For `https://otel.example.com`, the installer suggests `443`; for `https://otel.example.com:4318`, it suggests `4318`. Press Enter to accept the suggestion or enter another supported port. You must choose a port yourself if the collector port is outside the supported range, such as `14318`, or if forwarding to that port would send traffic back to the proxy itself.
- Without a certificate, the proxy uses HTTP even on port `443`. If you need HTTPS, prepare the certificate **before installation**. The installer selects a certificate the same way as the command-line proxy. The service keeps the same protocol and certificate path across logins and restarts. `--log-preview` cannot be used during installation.
- For automation, make sure input does not come from a terminal (for example, `bin/otel-privacy-proxy install --port 4318 --forward-to http://127.0.0.1:14318 </dev/null`). In this case, `--forward-to` is required. If you omit `--port`, the default is `4318`.

### If the port cannot be opened

The installer validates the settings and certificate, briefly opens the selected port on `127.0.0.1`, then closes it. It also checks `::1` when suggesting system socket activation. Because insufficient permissions can hide whether a port is occupied, the installer also verifies the handoff of both actual sockets. It does not send requests to the collector during these checks and does not automatically switch to another port.

- `permission denied`: The current account does not have permission to listen. The installer offers [system registration](#https-socket-activation-on-port-443) only for interactive HTTPS installations on port `443`. Otherwise, the service is not registered.
- `port already in use`: Another process is already using the port. Check that process or change the ports used by both the proxy and Claude Code.

## Service logs and management

| Command                            | Action                                                                                               |
| ---------------------------------- | ---------------------------------------------------------------------------------------------------- |
| `bin/otel-privacy-proxy logs`      | Show the last 15 minutes of macOS unified logs                                                       |
| `bin/otel-privacy-proxy logs -f`   | Show live operational logs                                                                           |
| `bin/otel-privacy-proxy status`    | Show the status and PID of the current user’s service                                                |
| `bin/otel-privacy-proxy restart`   | Restart the service (ends existing debug subscriptions)                                              |
| `bin/otel-privacy-proxy uninstall` | Stop the service and disable automatic startup without removing certificates or Claude Code settings |

The service logs startup status, name resolution checks, and forwarding failures. Every 60 seconds it reports the number of completed HTTP 2xx requests per signal, omitting zero counts. For each signal and failure result, it logs the first failure immediately and suppresses repeats until the next interval.

Up to four processes can write log entries at once. The service skips new entries while all four are busy. Logging failures do not interrupt forwarding. macOS manages log retention.

### Change settings or switch from an existing service

The service stores the absolute paths of the executable and the certificate. If either moves or you need to change collector settings, check the existing options, remove the service with `bin/otel-privacy-proxy uninstall`, and install it again. Existing registration files are not overwritten. After rebuilding in the same location, just run `bin/otel-privacy-proxy restart`. Do not install with `go run`, which would register the path of a temporary executable.

The program does not manage services that it did not register. Remove a service installed by the earlier Node.js or Bun version with that version’s `service.sh uninstall` first.

## Monitor live forwarding

**Redacted bodies may still contain email addresses and session IDs.** If you do not need the body, [check headers only](#troubleshoot-http-403-without-request-bodies).

```sh
bin/otel-privacy-proxy debug
```

When you see `Live debug connected`, send a test message with no sensitive data from Claude Code. The command **continuously displays** the result and redacted JSON for each log, metric, or trace request that starts forwarding after you connect. `Ctrl+C` ends only the debug session; the proxy keeps running.

```text
[DEBUG] POST /v1/logs → 200 (32ms)
{"resourceLogs":[]}
```

- **`--count` is optional.** Choose a signal with one of `--logs`, `--metrics`, or `--traces`. To exit automatically, add `--count N`. For example, `bin/otel-privacy-proxy debug --logs --count 1` shows only the next log request. A single request may contain multiple events.
- The command connects to the running service for the same account over a Unix socket (`~/.otel-privacy-proxy-run/debug.sock`). It does not open a TCP port for debugging or restart the server. It cannot connect to a process started with `bin/otel-privacy-proxy serve`.
- It shows the exact JSON string used for forwarding. If there is no response, it shows `no response`; if processing a 2xx response fails, it shows `interrupted`. Each entry represents a **forwarding attempt**. Even an HTTP 2xx response does not guarantee that the collector accepted every record. Past requests, headers, pre-redaction bodies, collector response bodies, and `/preview` are not shown.
- The proxy does not retain request bodies or write them to system logs, but they may remain in terminal history or files created by redirection. A slow subscriber may be disconnected when the next result arrives or when a write takes more than 3 seconds.

## Troubleshoot HTTP 403 without request bodies

```sh
bin/otel-privacy-proxy debug --headers --count 2
```

After `connected`, the command shows one line of JSON per **forwarding attempt**. You can narrow it to one signal with `--logs`, `--metrics`, or `--traces`. It uses a dedicated path separate from regular `debug` and refuses connections to older service versions.

- Compare `inbound` (received) with `outbound` (headers set on the forwarding request). `authorization`, `apiKey` (one of `X-Api-Key`, `Api-Key`, or `X-Functions-Key`), `userAgent`, `via`, and `contentEncoding` indicate **presence only**. `contentType` indicates only whether the content is JSON. `true → false` means a header is missing; it does not prove that the missing header caused the 403.
- `signal`, `result`, and `ms` give the signal, upstream HTTP result, and elapsed time. `peer` is the response socket’s peer IP, or `null` if it cannot be determined. `response.wwwAuthenticate` and `response.forbiddenIp` indicate whether the `WWW-Authenticate` and `X-Ms-Forbidden-Ip` headers are present, respectively. If there is no response, `response` is `null`.
- Response reason text, raw headers, domains, and bodies are not shown. The summary is not written to operational logs, but IP addresses may appear in the terminal. Requests rejected locally (for example, compressed requests rejected with 415) and `/preview` are not included. Check the collector’s records to see whether it also rejected requests before you installed the proxy.

## HTTPS socket activation on port 443

First [generate a certificate for the domain and map it to a local address](https.md#use-the-same-domain-as-the-collector).

```sh
bin/otel-privacy-proxy install --port 443 --domain otel.example.com --forward-to https://otel.example.com
```

1. Run as a regular user and check `Forward to`, `Local bind`, and `Client endpoint`. If you cannot open HTTPS port `443` directly, the installer asks whether to install a `LaunchDaemon`. Enter `y` to run only the system registration command with `sudo`. Press Enter or enter `n` to cancel. A non-interactive installation does not request `sudo`.
2. `launchd` opens only `127.0.0.1:443` and `[::1]:443`, then runs the proxy with the installing account’s permissions. The proxy takes over both TCP sockets directly and handles TLS and redaction. Unexpected addresses or ports, or missing sockets, are rejected.
3. The installer starts the service with temporary settings. It registers **automatic startup after reboot** only if the service PID from `launchctl` matches the PID responding on the private debug socket. If you cancel with `Ctrl+C` during the readiness check or startup fails, the installer tries to stop the new service. If `cannot unload` appears, the service may still be running even though automatic startup registration failed.
4. Check for `state = running` in `bin/otel-privacy-proxy status` and this run’s `Proxy started port=443` and `Local mapping verified` in `bin/otel-privacy-proxy logs`. These checks do not guarantee that the client trusts the CA or that the collector connection works.

### Check IPv4 and IPv6 listeners

You can check the local HTTPS connection with `/preview` without changing address mappings. It does not forward to the collector.

- Replace `host` and `port` with the certificate domain and actual listening port. Set the `--cacert` path to the `Root CA` path printed during certificate issuance.
- A proxy started from a terminal or as a LaunchAgent listens on IPv4 only. In that case, remove `'[::1]'` from the `for` line and check only `127.0.0.1`.

```sh
host=otel.example.com
port=443
for ip in 127.0.0.1 '[::1]'; do
  curl --noproxy '*' --cacert "$HOME/.config/otel-privacy-proxy/ca/${host}/root-ca.pem" \
    --resolve "${host}:${port}:${ip}" -fsS -w ' %{remote_ip} HTTP %{http_code}\n' \
    -H 'Content-Type: application/json' -d '{"resourceMetrics":[]}' "https://${host}:${port}/preview"
done
```

Check for HTTP 200 from each IP. The address mapping check passes only if every address returned by the OS is a loopback address on which the proxy is listening.

### Manage the system service

Only one install, restart, or uninstall operation can run at a time for the same account. The installer registers `/Library/LaunchDaemons/local.otel-privacy-proxy.https.<UID>.plist` system-wide, so the service can keep running after logout and starts at boot. The account must be able to access its home directory, the executable, and the certificate. All users share local port 443.

Use `status`, `logs`, and `debug` as a regular user; `restart` and `uninstall` may request `sudo` authentication. Uninstalling leaves the certificate and address mapping in place.
