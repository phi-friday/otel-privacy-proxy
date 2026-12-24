# Set up local HTTPS

**English** · [한국어](https.kr.md)

Connect Claude Code to the proxy over HTTPS. The connection from the proxy to the collector follows the address specified with `--forward-to`.

- If you can use a local-only domain, use `otel.example.test` from the examples below.
- If you cannot change the address configured in Claude Code, read [Use the same domain as the collector](#use-the-same-domain-as-the-collector) first.

## Generate a local certificate

From the repository root, run this once per domain with OpenSSL 3 or later.

```sh
./generate-certs.sh otel.example.test
```

- Make sure `otel.example.test` resolves only to `127.0.0.1` on this computer. On macOS, add `127.0.0.1 otel.example.test` to `/etc/hosts` if needed.
- Check the **`Root CA` path** printed by the script. You do not need to install it in the macOS Keychain for Claude Code alone. If you also use a browser, follow [Trust the CA in browsers](#trust-the-ca-in-browsers). Do not share the private keys (`root-ca-key.pem`, `privkey.pem`).

## Run the proxy

Stop the existing proxy, replace the collector address below with the actual address, and run the command. If you generated a certificate for only one domain, you can omit `--domain`.

```sh
bin/otel-privacy-proxy serve --domain otel.example.test --forward-to http://127.0.0.1:14318
```

Check that the startup log shows `[OK] otel.example.test → 127.0.0.1`. **If you see `[WARN]`**, fix name resolution and restart before sending real data.

To run in [preview-only mode](preview.md), omit `--forward-to` and the collector address, then send requests to `https://otel.example.test:4318/preview`.

## Configure Claude Code to trust the CA

In [Claude Code settings](../README.md#3-connect-claude-code), set `OTEL_EXPORTER_OTLP_ENDPOINT` to the **certificate domain and proxy listening port**. For example: `https://otel.example.test:4318`. If you omit the port, it defaults to `443`.

Keep the existing address only if both the domain and listening port match and it has no path. If the collector requires a path such as `/otlp`, add it only to `--forward-to`.

In another terminal, set `ca` to the `Root CA` path printed when you issued the certificate, then run Claude Code.

```sh
ca="$HOME/.config/otel-privacy-proxy/ca/otel.example.test/root-ca.pem"
NODE_EXTRA_CA_CERTS="$ca" claude
```

**To stop using this CA:** Quit Claude Code and run `claude` by itself. The command above does not change system or shell trust settings. That Claude Code process may trust this CA for HTTPS connections beyond OTLP. Child processes that inherit its environment may also trust it.

### Verify the first export

Run the proxy with `--forward-to` and configure both logs and metrics to send `http/json` to the proxy’s HTTPS address.
Run Claude Code from the shell where you set `ca` above:

```sh
log=$(mktemp "${TMPDIR:-/tmp}/claude-ca.XXXXXX")
OTEL_LOGS_EXPORT_INTERVAL=1000 OTEL_METRIC_EXPORT_INTERVAL=1000 \
  NODE_EXTRA_CA_CERTS="$ca" claude --debug-file "$log"
```

Send one non-sensitive test message and quit with `/exit` after 5 seconds. In the same shell, run this command to check only the results. The debug file may contain sensitive information; do not share it.

```sh
grep -Eo 'CA certs: Appended extra certificates from NODE_EXTRA_CA_CERTS|First (logs|metrics) export: (SUCCESS|FAILED)' "$log"
```

- `CA certs: Appended extra certificates …` means Claude Code read the CA file. Seeing the path in `/status` alone does not confirm that.
- `First logs export: SUCCESS` and `First metrics export: SUCCESS` mean the first export to each configured destination succeeded. To check whether the proxy was used, verify the address for each signal and the redacted result received by the collector.
- `FAILED` means the export failed. If there is no output, you cannot determine whether it succeeded. The log messages are based on Claude Code 2.1.351.

Official documentation: [Additional CA configuration](https://code.claude.com/docs/en/network-config#custom-ca-certificates) · [OTLP export configuration](https://code.claude.com/docs/en/monitoring-usage)

## Use the same domain as the collector

Replace `otel.example.com` in the examples below with the collector’s dedicated domain. If the existing address has a fixed path prefix such as `/otlp`, this method cannot preserve the same address. You do not need `HTTP_PROXY` or `HTTPS_PROXY`.

1. In the [Generate a local certificate](#generate-a-local-certificate) step, use the **actual domain name**, for example `./generate-certs.sh otel.example.com`. You do not need the actual collector’s private key.
2. Add `127.0.0.1 otel.example.com` to `/etc/hosts`. This affects other programs on this computer that use the OS name-resolution settings, regardless of port. The proxy [relays web pages and APIs](#web-pages-and-apis-on-the-same-domain) on the same domain.
3. If Claude Code’s address is `https://otel.example.com`, run the proxy on local port `443`. If you do not have permission to listen on that port, use [HTTPS socket activation on port 443](macos.md#https-socket-activation-on-port-443) on macOS, or change **both** Claude Code’s address and the proxy listening port to `4318`.

```sh
bin/otel-privacy-proxy serve --domain otel.example.com --port 443 --forward-to https://otel.example.com
```

Check that the startup log shows `[OK] otel.example.com → 127.0.0.1`, then [restart Claude Code with the CA applied](#configure-claude-code-to-trust-the-ca). `[WARN]` means other addresses are mixed in or the name cannot be resolved. The proxy continues running, but do not send original data until you fix the configuration, restart the proxy, and verify it.

- **Listening port** must match Claude Code’s address. For `https://otel.example.com:4318`, use `--port 4318`.
- **Forwarding port** is separate. If the actual collector accepts HTTPS on `4318`, specify `--forward-to https://otel.example.com:4318`.

### Web pages and APIs on the same domain

`/etc/hosts` cannot distinguish paths, so requests for web pages and APIs on the collector’s domain also reach the proxy. If the HTTPS proxy’s domain matches the hostname in `--forward-to`, and `--forward-to` also uses `https://`, the proxy **relays requests other than telemetry to the actual server unchanged**.

- The method, path, query, body, **cookies, authentication headers**, and response are preserved. Only a `Via` header is added. WebSocket is supported. Relayed requests never appear in the console, operational logs, or `debug`.
- The path is used as is, without the path prefix from `--forward-to`. The port is the one in `--forward-to`.
- **`/v1`, everything below it, and `/preview` are not relayed.** Except for the masked `POST /v1/{logs,metrics,traces}` and the local preview, they return `404`. If the actual server uses these paths for something else, you cannot reach them.
- To keep original telemetry from leaking, variants such as `//v1/logs`, names containing `%` (`%25`), and OTLP gRPC paths also return `404`. For methods other than `GET` and `HEAD`, so do signal paths with a prefix such as `/otlp/v1/logs`, the `User-Agent` of OTLP exporters, and Protobuf bodies. Data sent to any other path is **not redacted**, so do not include a path in Claude Code’s address.

### Trust the CA in browsers

To open those pages in Safari or Chromium-based browsers on macOS, run this once from the repository root and approve the macOS prompt. Then quit and reopen the browser.

```sh
make trust
```

- If you have certificates for several domains, specify one, for example `make trust DOMAIN=otel.example.com`. To undo this, run `make untrust`.
- The CA is added to the current user’s login keychain for TLS only, without `sudo`. It can sign certificates only for its domain and subdomains. CAs without this limit are refused.
- If Firefox still shows a warning, import the `Root CA` file in its certificate settings. Tools that do not use the Keychain need the CA file specified separately.

### Address verification and protection limits

The proxy checks how the OS resolves the domain only once, at startup. `[OK]` reports the local address found at that time; it does not mean the connection to the actual collector succeeded. The proxy does not monitor changes to `/etc/hosts` while running or prevent clients from sending data directly to the collector. If the configuration changes, original data may be sent to the collector without passing through the proxy.

If a domain selected automatically or specified with `--domain` matches the hostname in `--forward-to`, the proxy queries DNS directly for A and AAAA records **only when forwarding to the collector**, instead of using `/etc/hosts`. Loopback and unspecified addresses are excluded, while the original domain is preserved for HTTPS `Host`, SNI, and certificate validation. If DNS returns no usable address or TLS validation fails, the proxy returns `502` without retrying the OS address.

## Certificate selection and storage

- If you haven’t generated any certificates and don’t supply TLS arguments, the proxy uses HTTP.
- If there are multiple domains, the proxy does not choose one automatically. Specify a domain, for example `bin/otel-privacy-proxy serve --domain otel.example.test`. Add `--forward-to` to enable forwarding.
- A separate certificate takes precedence over automatic selection when all three arguments are provided, for example `--domain otel.example.test --cert /path/fullchain.pem --key /path/privkey.pem`. Set `--cert` to a PEM chain that starts with the server certificate, and `--key` to an unencrypted PEM private key. RSA-PSS-only private keys are not supported. If you use one, reissue the certificate with a supported key, such as the P-256 key used by the certificate script.
- If the selected certificate or key is missing or the pair doesn’t match, the proxy refuses to start rather than falling back to HTTP. The domain must match a DNS SAN in the certificate. Other `Host` values are rejected with `421`.

**Storage location:** The default path is `~/.config/otel-privacy-proxy/`. The certificate script stores the root CA in `ca/<domain>/` and server certificates and keys in `certs/<domain>/`. The server reads only `certs/`. To use another location, set `XDG_CONFIG_HOME` to the same absolute path when issuing the certificate and running the proxy. The base path is `$XDG_CONFIG_HOME/otel-privacy-proxy/`.

For each domain, the script creates a private root CA valid for 3,650 days that can sign only that domain. It uses that CA to sign the server certificate, valid for 365 days. It does not overwrite existing files or change system trust settings. **The proxy does not automatically search or migrate the old `~/.otel-privacy-proxy/` directory.** To keep using a certificate from that directory, specify the certificate and key explicitly as shown above.

When started from a terminal or as a LaunchAgent, the proxy listens only on `127.0.0.1`. A newly registered HTTPS 443 LaunchDaemon listens on both `127.0.0.1` and `::1`. Set `--port` to `4318` (the default) or `443`.

### Reissue a certificate

Before the server certificate expires, move `certs/<domain>/` to a name that **starts with a dot**, such as `certs/.<domain>.old`, issue it again, and restart the proxy. If `ca/<domain>/` exists, the same CA is used and trust settings remain valid.

In earlier versions, all domains shared the unrestricted CA `ca/root-ca.pem`. Reissuing a certificate the same way creates a CA for its domain. Change the `NODE_EXTRA_CA_CERTS` path to `ca/<domain>/root-ca.pem` and restart Claude Code. After reissuing every domain, delete the old `ca/root-ca.pem` and `ca/root-ca-key.pem`.
