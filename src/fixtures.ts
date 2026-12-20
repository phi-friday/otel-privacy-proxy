import assert from 'node:assert/strict';
import { execFileSync, spawn, spawnSync } from 'node:child_process';
import { once } from 'node:events';
import { mkdtempDisposableSync, readFileSync, symlinkSync, writeFileSync } from 'node:fs';
import { createServer, type IncomingMessage, type RequestListener, type ServerResponse } from 'node:http';
import type { Server } from 'node:net';
import { tmpdir } from 'node:os';
import { basename, dirname, join } from 'node:path';
import { text } from 'node:stream/consumers';

export const PROJECT_ROOT = dirname(import.meta.dirname);
export const TEST_SCRIPTS = join(PROJECT_ROOT, 'testdata', 'scripts');
export const SERVICE_SCRIPT = join(PROJECT_ROOT, 'service.sh');

export function certificateHome(scope: DisposableStack | AsyncDisposableStack) {
  const home = mkdtempDisposableSync(join(tmpdir(), 'otel certs-'));
  scope.defer(() => home.remove());
  return {
    options: {
      cwd: PROJECT_ROOT,
      env: { PATH: process.env.PATH, HOME: home.path },
      stdio: 'pipe',
    } as const,
    base: join(home.path, '.config', 'otel-privacy-proxy'),
  };
}

export function fetchLocal(url: string, options?: RequestInit) {
  return fetch(url, { ...options, proxy: false });
}

export async function loopbackPort(server: Server) {
  await once(server, 'listening');
  const address = server.address();
  assert.ok(address && typeof address !== 'string');
  assert.equal(address.address, '127.0.0.1');
  return address.port;
}

export async function origin(server: Server) {
  return `http://127.0.0.1:${await loopbackPort(server)}`;
}

export function collect(
  handle: (req: IncomingMessage, res: ServerResponse, body: string) => void | Promise<void>,
): RequestListener {
  return (req, res) => {
    void text(req)
      .then((body) => handle(req, res, body))
      .catch(() => res.destroy());
  };
}

export async function startCollector(scope: AsyncDisposableStack, status = 200, reply = '{}') {
  const received: { path?: string; body: string; authorization?: string }[] = [];
  const collector = createServer(
    collect((req, res, body) => {
      received.push({ path: req.url, body, authorization: req.headers.authorization });
      res
        .writeHead(status, {
          'Content-Type': 'application/json',
          'Retry-After': '60',
          Location: '/redirect',
        })
        .end(reply);
    }),
  ).listen(0, '127.0.0.1');
  scope.use(collector);
  return { forwardTo: `${await origin(collector)}/otlp/`, received };
}

// Each child uses isolated fakes for sudo, launchctl, account lookup and system logs. plutil is real.
export function sandbox(scope: DisposableStack | AsyncDisposableStack) {
  const dir = mkdtempDisposableSync('/tmp/otel service &-');
  scope.defer(() => dir.remove());
  const home = dir.path;
  for (const file of ['/bin/bash', '/usr/bin/dirname', '/usr/bin/plutil']) {
    symlinkSync(file, join(home, basename(file)));
  }
  const scripts = join(TEST_SCRIPTS, 'service');
  for (const command of ['bun', 'launchctl', 'account-home', 'system-log']) {
    const script = readFileSync(join(scripts, `${command}.sh`));
    writeFileSync(join(home, command), script, { mode: 0o700 });
  }
  const env = {
    PATH: home,
    HOME: home,
    ACCOUNT_HOME: home,
    BUN_BIN: process.execPath,
    SANDBOX_PRELOAD: join(scripts, 'sandbox.ts'),
    BOOTSTRAP_STATUS: '0',
    BOOTOUT_STATUS: '0',
    PUBLISH_STATUS: '0',
    REMOVE_STATUS: '0',
    LOG_HELP: 'emit --subsystem --public',
    FAIL_WRITE: '',
    BIND_PORT: '0',
    DENY_PORT: '',
    DAEMON_PID: String(process.pid),
  };
  const run = (...args: string[]) =>
    spawnSync(SERVICE_SCRIPT, args, { cwd: home, env, encoding: 'utf8', timeout: 3000 });
  async function interactive(input: string, ...args: string[]) {
    const child = spawn(SERVICE_SCRIPT, ['install', ...args], {
      cwd: home,
      env: { ...env, TEST_TTY: '1' },
      timeout: 3000,
    });
    const exit = once(child, 'exit');
    child.stdin.end(input);
    const [, stdout, stderr] = await Promise.all([exit, text(child.stdout), text(child.stderr)]);
    return { status: child.exitCode, stdout, stderr };
  }
  return { env, run, interactive, plist: join(home, 'Library/LaunchAgents/local.otel-privacy-proxy.plist') };
}

export function readAgent(plist: string) {
  const agent: unknown = JSON.parse(
    execFileSync('plutil', ['-convert', 'json', '-o', '-', plist], { encoding: 'utf8' }),
  );
  assert.ok(agent && typeof agent === 'object' && 'ProgramArguments' in agent);
  const args = agent.ProgramArguments;
  assert.ok(Array.isArray(args) && args.every((arg: unknown) => typeof arg === 'string'));
  return { agent, args };
}
