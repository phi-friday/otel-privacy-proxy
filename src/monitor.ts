import { chmodSync, lstatSync, mkdirSync, unlinkSync } from 'node:fs';
import {
  createServer,
  type ClientRequest,
  type IncomingHttpHeaders,
  type IncomingMessage,
  type OutgoingHttpHeaders,
  type ServerResponse,
} from 'node:http';
import { connect, isIP } from 'node:net';
import { dirname, join } from 'node:path';

export const SIGNALS = ['logs', 'metrics', 'traces'] as const;
export const HEADER_STREAM = {
  path: '/headers',
  type: 'application/vnd.otel-privacy-proxy.headers.v1+ndjson',
} as const;
export const PROXY_PID_HEADER = 'x-proxy-pid';
export type Signal = (typeof SIGNALS)[number];
type Schedule = (callback: () => void, ms: number) => Timer;
export type Service = {
  home: string;
  log: (message: string) => void;
  timers?: {
    setInterval: Schedule;
    setTimeout: Schedule;
    clearInterval(timer: Timer): void;
    clearTimeout(timer: Timer): void;
  };
};

type Viewer = {
  response: ServerResponse;
  path: string;
  headersOnly: boolean;
  remaining: number;
  pending: number;
};

// Only fixed field names, booleans and known classifications cross the debug socket.
function requestSummary(headers: IncomingHttpHeaders | OutgoingHttpHeaders) {
  const type = headers['content-type'];
  return {
    authorization: headers.authorization !== undefined,
    apiKey:
      headers['x-api-key'] !== undefined ||
      headers['api-key'] !== undefined ||
      headers['x-functions-key'] !== undefined,
    userAgent: headers['user-agent'] !== undefined,
    via: headers.via !== undefined,
    contentType:
      typeof type === 'string' && type.split(';', 1)[0]?.trim().toLowerCase() === 'application/json'
        ? 'json'
        : 'other',
    contentEncoding: headers['content-encoding'] !== undefined,
  };
}

export function debugPath(home: string, create = false) {
  const path = join(home, '.otel-privacy-proxy-run/debug.sock');
  // Darwin truncates long Unix socket names. Never bind outside the private directory.
  if (Buffer.byteLength(path) > 103) throw new Error('Debug socket path too long');
  const dir = dirname(path);
  if (create) mkdirSync(dir, { recursive: true, mode: 0o700 });
  const info = lstatSync(dir);
  if (!info.isDirectory() || info.uid !== process.getuid?.() || info.mode & 0o077) {
    throw new Error('Unsafe debug directory');
  }
  return path;
}

export class Monitor {
  private readonly service: Service;
  private readonly timers;
  private readonly viewers = new Set<Viewer>();
  private readonly warnings = new Set<string>();
  private counts = { logs: 0, metrics: 0, traces: 0 };
  private timer?: Timer;

  constructor(service: Service) {
    this.service = service;
    this.timers = service.timers ?? globalThis;
  }

  private readonly socket = createServer((req, response) => {
    if (req.method === 'HEAD' && req.url === '/') {
      response.writeHead(204, { [PROXY_PID_HEADER]: String(process.pid), 'Cache-Control': 'no-store' }).end();
      return;
    }
    const [route = '', query] = (req.url ?? '').split('?');
    const headersOnly = route.startsWith(HEADER_STREAM.path + '/');
    const pathname = headersOnly ? route.slice(HEADER_STREAM.path.length) : route;
    const count = new URLSearchParams(query).get('count');
    const remaining = count === null ? Infinity : Number(count);
    if (
      req.method !== 'GET' ||
      (pathname !== '/' && !SIGNALS.some((name) => pathname === `/${name}`)) ||
      (count !== null && (!Number.isSafeInteger(remaining) || remaining < 1))
    ) {
      response.writeHead(400).end();
      return;
    }
    const viewer = { response, path: pathname, headersOnly, remaining, pending: 0 };
    this.viewers.add(viewer);
    response.once('close', () => this.viewers.delete(viewer));
    response.writeHead(200, {
      'Content-Type': headersOnly ? HEADER_STREAM.type : 'text/plain; charset=utf-8',
      'Cache-Control': 'no-store',
    });
    response.flushHeaders();
  });

  start(port: number) {
    this.service.log(`[INFO] Proxy started port=${port}`);
    this.timer = this.timers.setInterval(() => {
      this.warnings.clear();
      const { logs, metrics, traces } = this.counts;
      if (!logs && !metrics && !traces) return;
      this.counts = { logs: 0, metrics: 0, traces: 0 };
      this.service.log(`[INFO] 60s HTTP 2xx: logs=${logs} metrics=${metrics} traces=${traces}`);
    }, 60_000);
    const unavailable = () => this.service.log('[WARN] Live debug unavailable');
    this.socket.on('error', unavailable);
    try {
      const path = debugPath(this.service.home, true);
      const old = lstatSync(path, { throwIfNoEntry: false });
      const listen = () =>
        this.socket.listen(path, () => {
          try {
            chmodSync(path, 0o600);
            if (old) this.service.log('[INFO] Live debug restored');
          } catch {
            this.socket.close();
            unavailable();
          }
        });
      if (!old) {
        listen();
        return;
      }
      // Only reclaim a dead socket owned by this account, never replace a running service.
      if (!old.isSocket() || old.uid !== process.getuid?.()) return unavailable();
      const probe = connect(path);
      probe.once('connect', () => {
        probe.destroy();
        unavailable();
      });
      probe.once('error', (error) => {
        if (!this.timer) return;
        try {
          if (!('code' in error) || error.code !== 'ECONNREFUSED' || lstatSync(path).ino !== old.ino) {
            return unavailable();
          }
          unlinkSync(path);
          listen();
        } catch {
          unavailable();
        }
      });
    } catch {
      unavailable();
    }
  }

  close() {
    if (this.timer) this.timers.clearInterval(this.timer);
    this.timer = undefined;
    this.socket.close();
    this.socket.closeAllConnections();
  }

  begin(signal: Signal, body: string, headers: IncomingHttpHeaders) {
    const started = performance.now();
    // Reserve a count at dispatch, not at response time. Late subscribers see no in-flight data.
    const viewers = [...this.viewers].filter((viewer) => {
      if (viewer.path !== '/' && viewer.path !== `/${signal}`) return false;
      viewer.pending++;
      if (--viewer.remaining === 0) this.viewers.delete(viewer);
      return true;
    });
    const inbound = viewers.some((viewer) => viewer.headersOnly) ? requestSummary(headers) : undefined;
    return (
      upstream: IncomingMessage | undefined,
      completed: boolean,
      request: ClientRequest | undefined,
      peer: string | undefined,
    ) => {
      const status = upstream?.statusCode;
      const result =
        status === undefined
          ? 'no response'
          : status < 300 && !completed
            ? `${status} interrupted`
            : String(status);
      if (completed) {
        this.counts[signal]++;
      } else {
        const level = status && status >= 300 && status < 500 ? 'WARN' : 'ERROR';
        const message = `[${level}] POST /v1/${signal} → ${result}`;
        if (!this.warnings.has(message)) {
          this.warnings.add(message);
          this.service.log(message);
        }
      }
      const ms = Math.round(performance.now() - started);
      const summary =
        inbound &&
        JSON.stringify({
          signal,
          result,
          ms,
          inbound,
          outbound: request ? requestSummary(request.getHeaders()) : null,
          peer: peer && isIP(peer) ? peer : null,
          response: upstream
            ? {
                wwwAuthenticate: upstream.headers['www-authenticate'] !== undefined,
                forbiddenIp: upstream.headers['x-ms-forbidden-ip'] !== undefined,
              }
            : null,
        });
      for (const viewer of viewers) {
        const { response } = viewer;
        viewer.pending--;
        if (response.destroyed) continue;
        if (response.writableNeedDrain) {
          response.destroy();
          continue;
        }
        const frame = viewer.headersOnly
          ? `${summary}\n`
          : `[DEBUG] POST /v1/${signal} → ${result} (${ms}ms)\n${body}\n`;
        if (!response.write(frame)) {
          // Even a final --count 1 write can stall forever without another export to evict it.
          const deadline = this.timers.setTimeout(() => response.destroy(), 3000);
          const clear = () => {
            this.timers.clearTimeout(deadline);
            response.off('drain', clear);
            response.off('close', clear);
          };
          response.once('drain', clear);
          response.once('close', clear);
        }
        if (!viewer.remaining && !viewer.pending) response.end();
      }
    };
  }
}
