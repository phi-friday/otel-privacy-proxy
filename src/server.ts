import { spawnSync } from 'node:child_process';
import { createPrivateKey, X509Certificate } from 'node:crypto';
import type { LookupAddress } from 'node:dns';
import dns from 'node:dns/promises';
import { readdirSync, readFileSync } from 'node:fs';
import {
  createServer,
  request as httpRequest,
  STATUS_CODES,
  type ClientRequest,
  type IncomingMessage,
  type RequestListener,
  type ServerResponse,
} from 'node:http';
import { type Agent, createServer as createHttpsServer, request as httpsRequest } from 'node:https';
import { BlockList, type LookupFunction } from 'node:net';
import { homedir } from 'node:os';
import { pipeline } from 'node:stream/promises';
import { callbackify, parseArgs } from 'node:util';
import { createBrotliDecompress, createUnzip } from 'node:zlib';

import { AliasKeyError, createAlias } from './aliases.ts';
import { Monitor, type Service, type Signal } from './monitor.ts';
import { maskExport, tokenCounts } from './otlp.ts';

export const LISTEN_HOST = '127.0.0.1';
const DEFAULT_PORT = 4318;
export const HTTPS_PORT = 443;
export const LISTEN_PORTS: readonly string[] = [String(HTTPS_PORT), String(DEFAULT_PORT)];
const MAX_BYTES = 1024 * 1024;
const JSON_HEADERS = { 'Content-Type': 'application/json' };
const VIA = '1.1 otel-privacy-proxy';
const OTLP_ROUTES = new Map<string, { name: Signal; field: string }>([
  ['/v1/logs', { name: 'logs', field: 'resourceLogs' }],
  ['/v1/metrics', { name: 'metrics', field: 'resourceMetrics' }],
  ['/v1/traces', { name: 'traces', field: 'resourceSpans' }],
]);

// BlockList also matches IPv4-mapped IPv6 forms of the IPv4 rules.
const LOCAL_ADDRESSES = new BlockList();
LOCAL_ADDRESSES.addSubnet('127.0.0.0', 8);
LOCAL_ADDRESSES.addAddress('0.0.0.0');
LOCAL_ADDRESSES.addAddress('::1', 'ipv6');
LOCAL_ADDRESSES.addAddress('::', 'ipv6');

// Only the collector connection bypasses the OS hosts mapping. Keep the URL hostname for TLS and Host.
type Resolver = {
  lookup(hostname: string, options: { all: true }): Promise<readonly LookupAddress[]>;
  resolve4(hostname: string): Promise<string[]>;
  resolve6(hostname: string): Promise<string[]>;
};

const collectorAddresses = callbackify(async (hostname: string, resolver: Resolver) => {
  const [ipv4, ipv6] = await Promise.all([
    resolver.resolve4(hostname).catch(() => []),
    resolver.resolve6(hostname).catch(() => []),
  ]);
  return [
    ...ipv4.map((address) => ({ address, family: 4 })),
    ...ipv6.map((address) => ({ address, family: 6 })),
  ].filter(({ address, family }) => !LOCAL_ADDRESSES.check(address, family === 4 ? 'ipv4' : 'ipv6'));
});

export function collectorUrl(endpoint: string) {
  const url = URL.parse(endpoint);
  if (
    !url ||
    !['http:', 'https:'].includes(url.protocol) ||
    url.username ||
    url.password ||
    url.search ||
    url.hash
  ) {
    throw new TypeError('--forward-to requires an HTTP(S) base URL without credentials, query or fragment');
  }
  return url;
}

export function isSelfTarget(url: URL, port: number, hosts: readonly string[] = [LISTEN_HOST]) {
  if (Number(url.port || (url.protocol === 'https:' ? HTTPS_PORT : 80)) !== port) return false;
  // A legacy IPv4-only job can use a different HTTPS collector on ::1 at the same port.
  const dual = hosts.includes('::1');
  if (!dual && url.protocol === 'https:') return false;
  if (url.hostname.startsWith('[')) {
    return dual && LOCAL_ADDRESSES.check(url.hostname.slice(1, -1), 'ipv6');
  }
  return ['localhost', LISTEN_HOST, '0.0.0.0'].includes(url.hostname);
}

function collectorTarget(
  endpoint: string,
  port: number,
  { domain, resolver = dns, agent, activatedHosts }: ProxyOptions,
) {
  const url = collectorUrl(endpoint);
  if (isSelfTarget(url, port, activatedHosts)) {
    throw new TypeError('--forward-to cannot point back to this proxy');
  }
  const lookup: LookupFunction = (hostname, options, done) => {
    collectorAddresses(hostname, resolver, (error, addresses) => {
      if (error) return done(error, '');
      const [first] = addresses;
      if (!first) return done(new Error('No collector address'), '');
      if (options.all) return done(null, addresses);
      done(null, first.address, first.family);
    });
  };
  const sameDomain = url.hostname.replace(/\.$/, '') === domain?.toLowerCase();
  return {
    base: url.origin + url.pathname.replace(/\/+$/, ''),
    request: url.protocol === 'https:' ? httpsRequest : httpRequest,
    lookup: sameDomain ? lookup : undefined,
    agent: agent ?? (sameDomain ? false : undefined),
  };
}

function sendError(res: ServerResponse, status: number) {
  if (res.req.url === '/preview') {
    res.writeHead(status).end();
    return;
  }
  const message = STATUS_CODES[status] ?? 'OTLP forwarding failed';
  res.writeHead(status, JSON_HEADERS).end(JSON.stringify({ message }));
}

async function forward(
  target: ReturnType<typeof collectorTarget>,
  body: string,
  res: ServerResponse,
  report?: ReturnType<Monitor['begin']>,
) {
  let request: ClientRequest | undefined;
  let upstream: IncomingMessage | undefined;
  let peer: string | undefined;
  let completed = false;
  try {
    upstream = await new Promise<IncomingMessage>((resolve, reject) => {
      const req = target.request(target.base + res.req.url, {
        method: 'POST',
        headers: { ...JSON_HEADERS, Via: VIA, 'Accept-Encoding': 'gzip, deflate, br' },
        lookup: target.lookup,
        agent: target.agent,
        rejectUnauthorized: true,
        signal: AbortSignal.timeout(10_000),
      });
      request = req;
      // The HTTP client closes unsolicited upgrades without emitting 'response' or 'error'.
      const onClose = () => reject(new Error('Collector closed before responding'));
      req.once('close', onClose);
      req.once('response', (response) => {
        req.off('close', onClose);
        resolve(response);
      });
      req.on('error', reject).end(body);
    });
    peer = upstream.socket?.remoteAddress;
    const status = upstream.statusCode ?? 502;
    if (status < 200 || status >= 300) {
      upstream.destroy();
      const retryAfter = upstream.headers['retry-after'];
      if (retryAfter && (status === 429 || status === 503)) {
        res.setHeader('Retry-After', retryAfter);
      }
      return sendError(res, status >= 400 ? status : 502);
    }
    const encoding = upstream.headers['content-encoding']?.toLowerCase();
    if (!encoding || encoding === 'identity') {
      res.writeHead(status, JSON_HEADERS);
      await pipeline(upstream, res);
    } else if (encoding === 'gzip' || encoding === 'deflate' || encoding === 'br') {
      res.writeHead(status, JSON_HEADERS);
      await pipeline(upstream, encoding === 'br' ? createBrotliDecompress() : createUnzip(), res);
    } else {
      upstream.destroy();
      return sendError(res, 502);
    }
    completed = true;
  } catch {
    if (res.headersSent) res.destroy();
    else sendError(res, 502);
  } finally {
    report?.(upstream, completed, request, peer);
  }
}

export type ProxyOptions = {
  activatedHosts?: readonly string[];
  home?: string;
  resolver?: Resolver;
  agent?: Agent;
  output?: Pick<Console, 'info' | 'warn' | 'log'>;
  service?: Service;
  logPreview?: boolean;
  forwardTo?: string;
  domain?: string;
  cert?: string;
  key?: string;
};

export class HttpsConfigError extends Error {}

async function reportLocalMapping(
  hostname: string,
  { activatedHosts = [LISTEN_HOST], service, output = console, resolver = dns }: ProxyOptions,
) {
  const addresses = await resolver.lookup(hostname, { all: true }).catch(() => []);
  const local = addresses.length && addresses.every(({ address }) => activatedHosts.includes(address));
  if (service) {
    service.log(
      local ? '[INFO] Local mapping verified' : '[WARN] Check local mapping: telemetry may bypass proxy',
    );
  } else if (!addresses.length) {
    output.warn(`[WARN] Cannot verify ${hostname}. Check /etc/hosts before sending telemetry.`);
  } else if (local) {
    output.info(`[OK] ${hostname} → ${addresses.map(({ address }) => address).join(', ')}`);
  } else {
    output.warn(
      `[WARN] ${hostname} is not mapped exclusively to ${activatedHosts.join(', ')}. Telemetry may bypass this proxy.`,
    );
  }
}

function isDnsName(hostname: string) {
  return (
    hostname.length <= 253 &&
    !/^[0-9.]+$/.test(hostname) &&
    hostname.split('.').every((label) => /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/.test(label))
  );
}

export function loadLocalTls({ domain, cert, key }: ProxyOptions) {
  if (domain === undefined && cert === undefined && key === undefined) return undefined;
  if (!domain || !cert || !key) {
    throw new HttpsConfigError('Custom HTTPS configuration requires --domain, --cert and --key');
  }

  const hostname = domain.toLowerCase();
  try {
    const chain = readFileSync(cert);
    const leaf = new X509Certificate(chain);
    if (!isDnsName(hostname) || !leaf.checkHost(hostname, { subject: 'never', partialWildcards: false })) {
      throw new HttpsConfigError('--domain must match a DNS name in the certificate SAN');
    }
    // Bun defers key matching until listen(), but service installation validates without binding.
    const pem = readFileSync(key);
    if (!leaf.checkPrivateKey(createPrivateKey(pem))) throw new TypeError();
    return { hostname, cert: chain, key: pem };
  } catch (error) {
    if (error instanceof HttpsConfigError) throw error;
    throw new HttpsConfigError(
      'Cannot load HTTPS credentials. Check that the certificate and key are readable, matching PEM files.',
    );
  }
}

function localServer(
  port: number,
  options: ProxyOptions,
  handle: (req: IncomingMessage, res: ServerResponse) => Promise<void>,
) {
  const tls = loadLocalTls(options);
  const handler: RequestListener = (req, res) => {
    if (tls) {
      const hosts = req.headersDistinct.host;
      const host = hosts?.length === 1 ? hosts[0]?.toLowerCase() : undefined;
      // The private Unix listener has no TCP port. Its public port belongs to launchd.
      if (host !== tls.hostname && host !== `${tls.hostname}:${req.socket.localPort || port}`) {
        res.writeHead(421).end();
        return;
      }
    }
    void handle(req, res).catch(() => res.destroy());
  };
  if (!tls) return createServer(handler);
  const server = createHttpsServer({ cert: tls.cert, key: tls.key }, handler);
  server.once('listening', () => void reportLocalMapping(tls.hostname, options));
  return server;
}

export function hasLoginHome(home: string) {
  // Bun's homedir() and userInfo().homedir both follow HOME. Ask macOS for the UID's directory instead.
  const account = spawnSync('/usr/bin/dscacheutil', ['-q', 'user', '-a', 'uid', String(process.getuid?.())], {
    encoding: 'utf8',
    timeout: 3000,
  });
  return account.status === 0 && account.stdout.split('\n').includes(`dir: ${home}`);
}

export function createProxy(port: number, options: ProxyOptions) {
  const { logPreview, forwardTo, service, output = console } = options;
  const monitor = service && new Monitor(service);
  const target = forwardTo === undefined ? undefined : collectorTarget(forwardTo, port, options);
  let requestId = 0;
  const server = localServer(port, options, async (req, res) => {
    res.setHeader('Cache-Control', 'no-store');
    const signal = OTLP_ROUTES.get(req.url ?? '');
    if (req.method !== 'POST' || (req.url !== '/preview' && !(target && signal))) {
      res.writeHead(404).end();
      return;
    }
    if (signal && req.headers.via?.includes(VIA)) {
      return sendError(res, 508);
    }
    const contentType = req.headers['content-type']?.split(';', 1)[0]?.trim().toLowerCase();
    if (contentType !== 'application/json' || req.headers['content-encoding']) {
      return sendError(res, 415);
    }
    try {
      const chunks: Buffer[] = [];
      let bytes = 0;
      for await (const chunk of req.iterator({ destroyOnReturn: false })) {
        if (!Buffer.isBuffer(chunk)) throw new TypeError();
        bytes += chunk.length;
        if (bytes > MAX_BYTES) {
          req.resume();
          res.setHeader('Connection', 'close');
          return sendError(res, 413);
        }
        chunks.push(chunk);
      }
      const body = Buffer.concat(chunks).toString('utf8');
      if (target && signal && alias) {
        const { name, field } = signal;
        const outgoing = maskExport(body, field, alias);
        return forward(target, outgoing, res, monitor?.begin(name, outgoing, req.headers));
      }
      const result = JSON.stringify(tokenCounts(JSON.parse(body)));
      if (!service) {
        const prefix = `[${++requestId}]`;
        if (logPreview) output.log(`${prefix} 원문: ${body}`);
        output.log(`${prefix} 필터 결과: ${result}`);
      }
      res.writeHead(200, JSON_HEADERS).end(result);
    } catch {
      sendError(res, 400);
    }
  });
  // Validate the destination and TLS first. Preview-only processes never need a key.
  const home = service?.home ?? options.home ?? homedir();
  if (target && import.meta.main && process.platform === 'darwin' && !hasLoginHome(home)) {
    throw new AliasKeyError();
  }
  const alias = target && createAlias(home);
  if (monitor) {
    server.once('listening', () => monitor.start(port));
    server.once('close', () => monitor.close());
  }
  return server;
}

export function startPreview(port = DEFAULT_PORT, options: ProxyOptions = {}) {
  return createProxy(port, options).listen(port, LISTEN_HOST);
}

function generatedCredentials(env: NodeJS.ProcessEnv, requested?: string) {
  // Match the issuer: let the filesystem resolve symlinks before any following '..'.
  const configHome = env.XDG_CONFIG_HOME?.startsWith('/')
    ? env.XDG_CONFIG_HOME
    : `${env.HOME || homedir()}/.config`;
  const certs = `${configHome}/otel-privacy-proxy/certs`;
  let domains: string[] = [];
  try {
    domains = readdirSync(certs, { withFileTypes: true })
      .filter((entry) => entry.isDirectory() && isDnsName(entry.name))
      .map((entry) => entry.name);
  } catch (error) {
    if (!(error instanceof Error) || !('code' in error) || error.code !== 'ENOENT') {
      throw new HttpsConfigError('Cannot read the generated certificate directory.');
    }
  }
  if (requested === undefined && domains.length > 1) {
    throw new HttpsConfigError('Multiple certificates found. Select one with --domain.');
  }
  const domain = requested?.toLowerCase() ?? domains[0];
  if (domain === undefined) return {};
  if (!domains.includes(domain)) {
    throw new HttpsConfigError(
      'No certificate for --domain. Run ./generate-certs.sh <domain> or supply --cert and --key.',
    );
  }
  const dir = `${certs}/${domain}`;
  return { domain, cert: `${dir}/fullchain.pem`, key: `${dir}/privkey.pem` };
}

export function parseProxyArgs(args: string[]) {
  const { values } = parseArgs({
    args,
    options: {
      port: { type: 'string' },
      'log-preview': { type: 'boolean' },
      'forward-to': { type: 'string' },
      domain: { type: 'string' },
      cert: { type: 'string' },
      key: { type: 'string' },
    },
  });
  if (values.port !== undefined && !LISTEN_PORTS.includes(values.port)) {
    throw new TypeError(`--port must be ${LISTEN_PORTS.join(' or ')}`);
  }
  const { domain, cert, key } = values;
  return {
    port: Number(values.port ?? DEFAULT_PORT),
    portSpecified: values.port !== undefined,
    logPreview: values['log-preview'],
    forwardTo: values['forward-to'],
    domain,
    cert,
    key,
  };
}

export function cliOptions(args: string[], env = process.env) {
  const options = { ...parseProxyArgs(args), home: env.HOME || homedir() };
  const { domain, cert, key } = options;
  if (cert !== undefined || key !== undefined) return options;
  return { ...options, ...generatedCredentials(env, domain) };
}

if (import.meta.main) {
  try {
    const { port, ...options } = cliOptions(process.argv.slice(2));
    startPreview(port, options);
  } catch (error) {
    console.error(
      error instanceof HttpsConfigError || error instanceof AliasKeyError
        ? error.message
        : 'Usage: bun src/server.ts [--port 443|4318] [--log-preview] [--forward-to http(s)://host:port]' +
            ' [--domain hostname [--cert fullchain.pem --key privkey.pem]]',
    );
    process.exitCode = 1;
  }
}
