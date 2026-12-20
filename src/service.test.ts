import { expect, mock, test } from 'bun:test';
import assert from 'node:assert/strict';
import { execFileSync, spawn, spawnSync } from 'node:child_process';
import { once } from 'node:events';
import {
  existsSync,
  mkdirSync,
  mkdtempDisposableSync,
  readFileSync,
  statSync,
  symlinkSync,
  writeFileSync,
} from 'node:fs';
import { createServer, get, request, type IncomingMessage } from 'node:http';
import { join } from 'node:path';
import { text } from 'node:stream/consumers';

import {
  collect,
  fetchLocal,
  loopbackPort,
  origin,
  PROJECT_ROOT,
  readAgent,
  sandbox,
  SERVICE_SCRIPT,
  startCollector,
} from './fixtures.ts';
import { debugPath } from './monitor.ts';
import { startPreview } from './server.ts';

// Capture this monitor's callbacks only. Other concurrent proxies keep their own clocks.
function monitorTimers() {
  return {
    setInterval: mock((fn: () => void, ms: number) => setInterval(fn, ms)),
    setTimeout: mock((fn: () => void, ms: number) => setTimeout(fn, ms)),
    clearInterval: mock((timer: Timer) => clearInterval(timer)),
    clearTimeout,
  };
}

function tickMinute(timers: ReturnType<typeof monitorTimers>) {
  const [interval] = timers.setInterval.mock.calls;
  assert.ok(interval);
  const [tick, ms] = interval;
  assert.equal(ms, 60_000);
  tick();
}

function subscribe(socketPath: string, path: string) {
  return new Promise<IncomingMessage>((resolve, reject) => {
    get({ socketPath, path, agent: false }, resolve).on('error', reject);
  });
}

async function monitoredProxy(scope: AsyncDisposableStack, status = 200) {
  const home = mkdtempDisposableSync('/tmp/otel-live-');
  scope.use(home);
  const { forwardTo, received } = await startCollector(scope, status, 'secret reply');
  const logs: string[] = [];
  const timers = monitorTimers();
  const consoleLines: string[] = [];
  const output = { ...console, log: (line: string) => consoleLines.push(line) };
  const service = {
    home: home.path,
    timers,
    log: (message: string) => {
      logs.push(message);
    },
  };
  const proxy = startPreview(0, { forwardTo, service, output });
  scope.use(proxy);
  const url = await origin(proxy);
  const socketPath = join(home.path, '.otel-privacy-proxy-run/debug.sock');
  const watch = subscribe.bind(null, socketPath);
  async function send(signal: string, body = '{}') {
    const response = await fetchLocal(`${url}/v1/${signal}`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Authorization: 'secret header' },
      body,
    });
    await response.text();
    return response.status;
  }
  return { watch, send, logs, timers, consoleLines, received, home: home.path, socketPath, url };
}

test('a private readiness check identifies the listening process without subscribing to telemetry', async () => {
  await using scope = new AsyncDisposableStack();
  const { socketPath, send } = await monitoredProxy(scope);
  const response = await new Promise<IncomingMessage>((resolve, reject) => {
    request({ socketPath, path: '/', method: 'HEAD', agent: false }, resolve).once('error', reject).end();
  });
  assert.equal(response.statusCode, 204);
  assert.equal(response.headers['x-proxy-pid'], String(process.pid));
  assert.equal(await text(response), '');
  assert.equal(await send('logs'), 200);
});

test('live debug shows only the next matching outbound JSON, not history, headers or raw payloads', async () => {
  await using scope = new AsyncDisposableStack();
  const { watch, send, received, logs, socketPath } = await monitoredProxy(scope);
  await send('logs');
  const stream = await watch('/logs?count=1');
  assert.equal(statSync(join(socketPath, '..')).mode & 0o777, 0o700);
  assert.equal(statSync(socketPath).mode & 0o777, 0o600);
  const output = text(stream);
  await send('metrics');
  await send(
    'logs',
    '{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"body":{"stringValue":"secret text"},"timeUnixNano":1700000000000000001}]}]}]}',
  );
  const [line, json, end] = (await output).split('\n');
  assert.ok(line && json && received[2]);
  assert.match(line, /POST \/v1\/logs.*200.*ms/);
  assert.equal(json, received[2].body);
  assert.match(json, /\[REDACTED\].*1700000000000000001/);
  assert.equal(end, '');
  assert.doesNotMatch([line, json, ...logs].join(''), /secret/);
  assert.doesNotMatch(logs.join(''), /resourceLogs|REDACTED/);
  assert.equal(await send('traces'), 200);
});

test('debug and collector agree on masked names, empty content and unmodified severity', async () => {
  await using scope = new AsyncDisposableStack();
  const { watch, send, received, logs } = await monitoredProxy(scope);
  const output = text(await watch('/logs?count=1'));
  const records = [
    {
      eventName: 'claude_code.tool_result',
      severityNumber: 9,
      severityText: 'INFO',
      body: { kvlistValue: {} },
    },
    {
      eventName: 'claude_code.user_prompt',
      body: { kvlistValue: { values: [{ key: 'model', value: { stringValue: 'secret-input' } }] } },
    },
    { body: { stringValue: 'secret-output' }, severityText: 'secret-repo', severityNumber: 17 },
  ];
  const resourceLogs = [
    {
      schemaUrl: 'https://example.invalid/secret-repo',
      resource: { attributes: [{ key: 'service.name', value: { stringValue: 'secret-repo' } }] },
      scopeLogs: [{ scope: { name: 'secret-repo', version: 'secret-repo' }, logRecords: records }],
    },
  ];
  assert.equal(await send('logs', JSON.stringify({ resourceLogs })), 200);
  const [, json] = (await output).split('\n');
  assert.ok(json && received[0]);
  assert.equal(json, received[0].body);
  assert.doesNotMatch(json + logs.join(''), /secret/);
  const payload: unknown = JSON.parse(json);
  const path = 'resourceLogs[0].scopeLogs[0].logRecords';
  expect(payload).toHaveProperty(`${path}[0].body.kvlistValue.values`, []);
  expect(payload).toHaveProperty(`${path}[0].severityText`, 'INFO');
  expect(payload).toHaveProperty(`${path}[1].body.kvlistValue.values`, []);
  expect(payload).toHaveProperty(`${path}[2].severityNumber`, 17);
});

test('a paused final debug response is dropped without blocking the next export', async () => {
  await using scope = new AsyncDisposableStack();
  const { send, watch, timers } = await monitoredProxy(scope);
  const stream = await watch('/?count=1');
  stream.socket.pause();
  const large = JSON.stringify({
    resourceLogs: [{ attributes: [{ key: 'model', value: { stringValue: 'x'.repeat(950_000) } }] }],
  });
  assert.equal(await send('logs', large), 200);
  assert.equal(await send('metrics'), 200);
  const [deadline] = timers.setTimeout.mock.calls;
  assert.ok(deadline);
  assert.equal(deadline[1], 3000);
  deadline[0]();
  stream.socket.resume();
  await assert.rejects(text(stream), { code: 'ECONNRESET' });
});

async function debugClient(scope: AsyncDisposableStack, home: string, ...args: string[]) {
  const env = { HOME: home, PATH: process.env.PATH };
  const child = spawn(SERVICE_SCRIPT, ['debug', ...args], { cwd: home, env });
  scope.use(child);
  const ready = await Promise.race([
    once(child.stderr, 'data'),
    once(child, 'exit').then(() => assert.fail('debug stopped before connecting')),
  ]);
  assert.match(String(ready[0]), /connected/i);
  return child;
}

test('service.sh debug without --count streams multiple signals until Ctrl+C', async () => {
  await using scope = new AsyncDisposableStack();
  const { home, send } = await monitoredProxy(scope);
  const child = await debugClient(scope, home);
  let output = '';
  const streamed = Promise.withResolvers<void>();
  child.stdout.setEncoding('utf8').on('data', (chunk: string) => {
    output += chunk;
    if (output.includes('resourceMetrics')) streamed.resolve();
  });
  await send('logs');
  await send('metrics');
  await streamed.promise;
  assert.match(output, /resourceLogs[\s\S]*resourceMetrics/);
  const closed = once(child, 'exit');
  child.kill('SIGINT');
  await closed;
  assert.equal(await send('traces'), 200);
});

test('service.sh debug attaches without a restart, filters live requests and disconnects independently', async () => {
  await using scope = new AsyncDisposableStack();
  const { home, send, received } = await monitoredProxy(scope);
  const child = await debugClient(scope, home, '--traces', '--count', '1');
  const output = text(child.stdout);
  const closed = once(child, 'exit');
  await send('logs');
  await send('traces');
  assert.equal((await closed)[0], 0);
  const lines = await output;
  assert.match(lines, /\/v1\/traces/);
  assert.ok(received[1]);
  assert.ok(lines.includes(received[1].body));
  assert.doesNotMatch(lines, /resourceLogs/);
  assert.equal(await send('metrics'), 200);
  const env = { HOME: home, PATH: process.env.PATH };
  for (const args of [['--count', '0'], ['--count', '1.4'], ['--metrics', '--logs'], ['--unknown']]) {
    const result = spawnSync(SERVICE_SCRIPT, ['debug', ...args], { env, timeout: 2000 });
    assert.equal(result.status, 2);
    assert.doesNotMatch(result.stderr.toString(), /\\n/);
  }
});

test('debug --headers compares one live export with the actual collector request, never its content', async () => {
  await using scope = new AsyncDisposableStack();
  const { home, url, logs, received, send, watch } = await monitoredProxy(scope, 403);
  await send('logs');
  const child = await debugClient(scope, home, '--headers', '--logs', '--count', '1');
  const output = text(child.stdout);
  const closed = once(child, 'exit');
  const ordinary = text(await watch('/logs?count=1'));
  await send('metrics');
  const response = await fetchLocal(`${url}/v1/logs`, {
    method: 'POST',
    headers: {
      'Content-Type': 'application/json; secret=parameter',
      Authorization: 'Bearer secret-token',
      'X-Api-Key': 'secret-key',
      'User-Agent': 'secret-tool',
      'x-secret-header': 'secret-value',
    },
    body: '{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"body":{"stringValue":"secret-body"}}]}]}]}',
  });
  assert.equal(response.status, 403);
  await response.text();
  assert.equal((await closed)[0], 0);
  const line = await output;
  assert.doesNotMatch(line + logs.join(''), /secret|REDACTED|resourceLogs|Bearer/i);
  const report: unknown = JSON.parse(line);
  expect(report).toMatchObject({
    signal: 'logs',
    result: '403',
    peer: '127.0.0.1',
    inbound: {
      authorization: true,
      apiKey: true,
      userAgent: true,
      via: false,
      contentType: 'json',
      contentEncoding: false,
    },
    outbound: {
      authorization: false,
      apiKey: false,
      userAgent: false,
      via: true,
      contentType: 'json',
      contentEncoding: false,
    },
    response: { wwwAuthenticate: false, forbiddenIp: false },
  });
  assert.equal(received.length, 3);
  assert.equal(received[2]?.authorization, undefined);
  const debug = await ordinary;
  assert.equal(debug.split('\n')[1], received[2]?.body);
  assert.match(debug, /REDACTED/);
  assert.doesNotMatch(debug + logs.join(''), /secret|inbound|outbound|127\.0\.0\.1/);
});

test('header diagnostics surface rejection hints but no values, reason phrase or response body', async () => {
  await using scope = new AsyncDisposableStack();
  const home = scope.use(mkdtempDisposableSync('/tmp/otel-hints-')).path;
  let observed;
  const collector = scope.use(
    createServer(
      collect(({ headers }, res) => {
        observed = {
          authorization: 'authorization' in headers,
          apiKey: ['x-api-key', 'api-key', 'x-functions-key'].some((name) => name in headers),
          userAgent: 'user-agent' in headers,
          via: 'via' in headers,
          contentType: headers['content-type'] === 'application/json' ? 'json' : 'other',
          contentEncoding: 'content-encoding' in headers,
        };
        res
          .writeHead(403, 'secret-reason', {
            'WWW-Authenticate': 'Bearer realm=secret',
            'X-Ms-Forbidden-Ip': '192.0.2.55',
            'Set-Cookie': 'secret-cookie',
          })
          .end('secret-reply');
      }),
    ).listen(0, '127.0.0.1'),
  );
  const logs: string[] = [];
  const proxy = scope.use(
    startPreview(0, {
      forwardTo: await origin(collector),
      service: { home, log: (line) => logs.push(line) },
    }),
  );
  const url = await origin(proxy);
  const output = text(await subscribe(debugPath(home), '/headers/?count=1'));
  const response = await fetchLocal(url + '/v1/metrics', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', Via: 'secret-proxy' },
    body: '{}',
  });
  assert.equal(response.status, 403);
  const line = await output;
  assert.doesNotMatch(
    line + logs.join('') + (await response.text()),
    /secret|192\.0\.2\.55|resourceMetrics/i,
  );
  assert.ok(observed);
  expect(JSON.parse(line)).toMatchObject({
    signal: 'metrics',
    outbound: observed,
    inbound: { authorization: false, via: true },
    response: { wwwAuthenticate: true, forbiddenIp: true },
  });
});

for (const type of ['text/plain; charset=utf-8', 'application/x-ndjson']) {
  test(`debug --headers refuses ${type} payload streams even on HTTP 200`, async () => {
    await using scope = new AsyncDisposableStack();
    const home = scope.use(mkdtempDisposableSync('/tmp/otel-legacy-')).path;
    const legacy = scope.use(
      createServer((_req, res) => {
        res.writeHead(200, { 'Content-Type': type }).end('{"resourceLogs":["secret-identifier"]}\n');
      }),
    );
    await once(legacy.listen(debugPath(home, true)), 'listening');
    const child = scope.use(
      spawn(SERVICE_SCRIPT, ['debug', '--headers'], { env: { HOME: home, PATH: process.env.PATH } }),
    );
    const [code, stdout, stderr] = await Promise.all([
      once(child, 'exit'),
      text(child.stdout),
      text(child.stderr),
    ]);
    assert.equal(code[0], 1);
    assert.equal(stdout, '');
    assert.match(stderr, /Header diagnostics unavailable/);
    assert.doesNotMatch(stderr, /secret/);
  });
}

test('a count includes concurrent dispatches even if they finish out of order', async () => {
  await using scope = new AsyncDisposableStack();
  const home = mkdtempDisposableSync('/tmp/otel-overlap-');
  scope.use(home);
  const hold = Promise.withResolvers<void>();
  const started = Promise.withResolvers<void>();
  const collector = createServer(
    collect(async (req, res) => {
      if (req.url === '/v1/logs') {
        started.resolve();
        await hold.promise;
      }
      res.writeHead(202).end('{}');
    }),
  ).listen(0, '127.0.0.1');
  scope.use(collector);
  const proxy = startPreview(0, {
    forwardTo: await origin(collector),
    service: { home: home.path, log() {} },
  });
  scope.use(proxy);
  const url = await origin(proxy);
  const socketPath = join(home.path, '.otel-privacy-proxy-run/debug.sock');
  const open = subscribe.bind(null, socketPath);
  const both = text(await open('/?count=2'));
  const send = (name: string) =>
    fetchLocal(`${url}/v1/${name}`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: '{}',
    });
  const first = send('logs');
  await started.promise;
  const late = text(await open('/?count=1'));
  await send('metrics');
  hold.resolve();
  await first;
  assert.match(await both, /resourceMetrics[\s\S]*resourceLogs/);
  assert.doesNotMatch(await late, /resourceLogs/);
});

test('service logs only completed HTTP 2xx counts per active minute, never preview or payload data', async () => {
  await using scope = new AsyncDisposableStack();
  const { logs, send, url, timers, consoleLines } = await monitoredProxy(scope);
  const preview = await fetchLocal(url + '/preview', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: '{"resourceMetrics":[]}',
  });
  assert.equal(preview.status, 200);
  await send('metrics', '{"resourceMetrics":[{"scopeMetrics":[{"scope":{"name":"private-scope"}}]}]}');
  await send('traces');
  await send('metrics');
  assert.equal(logs.length, 1);
  assert.match(logs[0] ?? '', /started.*port=/);
  tickMinute(timers);
  assert.match(logs[1] ?? '', /2xx.*logs=0 metrics=2 traces=1/);
  tickMinute(timers);
  assert.equal(logs.length, 2);
  assert.doesNotMatch(logs.join(''), /secret|sample@example|resourceMetrics|private-scope/);
  assert.deepEqual(consoleLines, []);
  await scope.disposeAsync();
  expect(timers.clearInterval).toHaveBeenCalledWith(timers.setInterval.mock.results[0]?.value);
});

test('service reports collector errors immediately, suppressing repeats only for the current minute', async () => {
  await using scope = new AsyncDisposableStack();
  const { logs, watch, send, timers } = await monitoredProxy(scope, 429);
  const debug = text(await watch('/?count=1'));
  assert.equal(await send('logs'), 429);
  assert.match(await debug, /429/);
  assert.match(logs[1] ?? '', /WARN.*429/);
  await send('logs');
  assert.equal(logs.length, 2);
  tickMinute(timers);
  await send('logs');
  assert.equal(logs.filter((line) => line.includes('429')).length, 2);
  assert.doesNotMatch(logs.join(''), /secret|resourceLogs|2xx/);
});

test('absent or truncated collector responses are not counted as completed HTTP 2xx', async () => {
  await using scope = new AsyncDisposableStack();
  const timers = monitorTimers();
  const home = mkdtempDisposableSync('/tmp/otel-interrupted-');
  scope.use(home);
  const collector = createServer(
    collect((req, res) => {
      if (req.url === '/v1/logs') res.destroy();
      else res.writeHead(200, { 'Content-Length': 100, Connection: 'close' }).end('truncated');
    }),
  ).listen(0, '127.0.0.1');
  scope.use(collector);
  const logs: string[] = [];
  const proxy = startPreview(0, {
    forwardTo: await origin(collector),
    service: { home: home.path, timers, log: (line) => logs.push(line) },
  });
  scope.use(proxy);
  const url = await origin(proxy);
  const output = text(await subscribe(debugPath(home.path), '/?count=2'));
  const diagnostics = text(await subscribe(debugPath(home.path), '/headers/?count=2'));
  const send = (signal: string) =>
    fetchLocal(`${url}/v1/${signal}`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: '{}',
    });
  assert.equal((await send('logs')).status, 502);
  await assert.rejects(send('metrics').then((response) => response.text()));
  assert.match(await output, /logs → no response[\s\S]*metrics → 200 interrupted/);
  const lines = (await diagnostics).trim().split('\n');
  assert.equal(lines.length, 2);
  expect(JSON.parse(lines[0] ?? '')).toMatchObject({ signal: 'logs', result: 'no response', response: null });
  expect(JSON.parse(lines[1] ?? '')).toMatchObject({ signal: 'metrics', result: '200 interrupted' });
  tickMinute(timers);
  assert.doesNotMatch(logs.join(''), /2xx|truncated/);
});

test('an unsafe debug directory disables observation without changing forwarding or touching its target', async () => {
  await using scope = new AsyncDisposableStack();
  const home = mkdtempDisposableSync('/tmp/otel-private-');
  scope.use(home);
  const other = join(home.path, 'untrusted');
  mkdirSync(other);
  symlinkSync(other, join(home.path, '.otel-privacy-proxy-run'));
  const { forwardTo, received } = await startCollector(scope);
  const logs: string[] = [];
  const proxy = startPreview(0, { forwardTo, service: { home: home.path, log: (line) => logs.push(line) } });
  scope.use(proxy);
  const res = await fetchLocal((await origin(proxy)) + '/v1/logs', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: '{}',
  });
  assert.equal(res.status, 200);
  assert.equal(received.length, 1);
  assert.match(logs.join(''), /WARN.*debug/i);
  assert.equal(existsSync(join(other, 'debug.sock')), false);
});

// Synchronous CLI subprocesses must not starve the concurrent debug socket tests above.
const macTest = process.platform === 'darwin' ? test.serial : test.skip;

macTest('an activated service never falls back to binding a port when launchd supplied no socket', () => {
  using scope = new DisposableStack();
  const { env, run } = sandbox(scope);
  const dir = join(env.HOME, '.config/otel-privacy-proxy/certs/local.test');
  const activate = () =>
    run(
      'run-activated',
      '--port',
      '443',
      '--domain',
      'local.test',
      '--cert',
      join(dir, 'fullchain.pem'),
      '--key',
      join(dir, 'privkey.pem'),
      '--forward-to',
      'https://secret.invalid',
    );
  const invalid = activate();
  assert.equal(invalid.status, 1);
  assert.match(readFileSync(join(env.HOME, 'events'), 'utf8'), /ERROR.*certificates/);
  execFileSync('./generate-certs.sh', ['local.test'], {
    cwd: PROJECT_ROOT,
    env: { HOME: env.HOME, PATH: process.env.PATH },
    stdio: 'pipe',
  });
  const result = activate();
  assert.equal(result.status, 1);
  const log = readFileSync(join(env.HOME, 'events'), 'utf8');
  assert.match(log, /ERROR.*launchd.*socket/i);
  assert.doesNotMatch(log + result.stderr, /Proxy started|secret|\.pem/);
  assert.equal(existsSync(join(env.HOME, '.otel-privacy-proxy-run/debug.sock')), false);
});

macTest('Bun refuses a redirected HOME without a mocked account lookup', () => {
  using scope = new DisposableStack();
  const { env } = sandbox(scope);
  // Skip the preload, but keep the fake launchctl on PATH.
  const result = spawnSync(process.execPath, [join(import.meta.dirname, 'service.ts'), 'status'], {
    cwd: env.HOME,
    env,
    encoding: 'utf8',
    timeout: 3000,
  });
  assert.equal(result.status, 1);
  assert.match(result.stderr, /HOME/);
  assert.equal(result.stdout, '');
});

macTest('install refuses a redirected HOME and never publishes a partial plist on disk failure', () => {
  using scope = new DisposableStack();
  const { env, run, plist } = sandbox(scope);
  const args = ['install', '--forward-to', 'http://127.0.0.1:14318'];
  env.ACCOUNT_HOME = join(env.HOME, 'account');
  const redirected = run(...args);
  assert.notEqual(redirected.status, 0);
  assert.match(redirected.stderr, /HOME/);
  assert.equal(existsSync(plist), false);
  env.ACCOUNT_HOME = env.HOME;
  env.FAIL_WRITE = '1';
  assert.notEqual(run(...args).status, 0);
  assert.equal(existsSync(plist), false);
  env.FAIL_WRITE = '';
  assert.equal(run(...args).status, 0);
});

macTest(
  'interactive install offers HTTPS port 443 but shows the actual HTTP listener without a certificate',
  async () => {
    using scope = new DisposableStack();
    const { interactive, plist } = sandbox(scope);
    const result = await interactive('https://collector.invalid/secret\n\ny\n');
    assert.equal(result.status, 0, result.stderr);
    assert.match(result.stderr, /\[443\]/);
    assert.match(result.stderr, /http:\/\/127\.0\.0\.1:443.*no TLS/i);
    assert.match(result.stderr, /https:\/\/collector\.invalid/);
    assert.doesNotMatch(result.stderr + result.stdout, /secret/);
    const { args } = readAgent(plist);
    assert.equal(args[args.indexOf('--port') + 1], '443');
    assert.ok(args.includes('https://collector.invalid/secret'));
  },
);

macTest(
  'interactive install can override a suggested listener without changing the collector port',
  async () => {
    using scope = new DisposableStack();
    const { interactive, plist } = sandbox(scope);
    const result = await interactive('443\ny\n', '--forward-to', 'https://collector.invalid:4318');
    assert.equal(result.status, 0, result.stderr);
    assert.match(result.stderr, /\[4318\]/);
    const { args } = readAgent(plist);
    assert.equal(args[args.indexOf('--port') + 1], '443');
    assert.ok(args.includes('https://collector.invalid:4318'));
  },
);

macTest(
  'interactive install honors an explicit port and allows cancellation before registration',
  async () => {
    using scope = new DisposableStack();
    const { env, interactive, plist } = sandbox(scope);
    const result = await interactive('https://collector.invalid\nn\n', '--port=4318');
    assert.equal(result.status, 0);
    assert.match(result.stderr, /127\.0\.0\.1:4318/);
    assert.doesNotMatch(result.stdout, /bootstrap/);
    assert.equal(existsSync(plist), false);
    assert.equal(existsSync(join(env.HOME, '.config/otel-privacy-proxy/alias.key')), false);
  },
);

macTest(
  'TTY install reviews both explicit flags before registration without asking for them again',
  async () => {
    using scope = new DisposableStack();
    const { interactive, plist } = sandbox(scope);
    const result = await interactive('n\n', '--port=4318', '--forward-to=https://collector.invalid/secret');
    assert.equal(result.status, 0);
    assert.match(result.stderr, /collector\.invalid[\s\S]*127\.0\.0\.1:4318[\s\S]*\[y\/N\]/);
    assert.doesNotMatch(result.stderr, /secret|base URL:|Local port/);
    assert.equal(existsSync(plist), false);
  },
);

macTest(
  'interactive install never suggests or confirms a port that would loop back to the proxy',
  async () => {
    using scope = new DisposableStack();
    const { interactive, plist } = sandbox(scope);
    const result = await interactive('4318\ny\n', '--forward-to', 'http://localhost:4318');
    assert.notEqual(result.status, 0);
    assert.doesNotMatch(result.stderr, /\[4318\]|\[y\/N\]/);
    assert.match(result.stderr, /different.*port/i);
    assert.equal(existsSync(plist), false);
  },
);

macTest('interactive install rejects missing TLS files before displaying a confirmation', async () => {
  using scope = new DisposableStack();
  const { interactive, plist } = sandbox(scope);
  const result = await interactive(
    '4318\ny\n',
    '--forward-to',
    'https://collector.invalid',
    '--domain',
    'local.test',
    '--key',
    'secret-key.pem',
    '--cert',
    'missing.pem',
  );
  assert.equal(result.status, 1);
  assert.match(result.stderr, /PEM/);
  assert.doesNotMatch(result.stderr, /\[y\/N\]|secret-key|TLS certificate configured/);
  assert.equal(existsSync(plist), false);
});

macTest('interactive install shows local TLS independently of the upstream protocol', async () => {
  using scope = new DisposableStack();
  const { env, interactive, plist } = sandbox(scope);
  execFileSync('./generate-certs.sh', ['local.test'], {
    cwd: PROJECT_ROOT,
    env: { HOME: env.HOME, PATH: process.env.PATH },
    stdio: 'pipe',
  });
  const result = await interactive('http://collector.invalid:14318\n4318\ny\n');
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stderr, /127\.0\.0\.1:4318/);
  assert.match(result.stderr, /https:\/\/local\.test:4318.*TLS certificate/);
  assert.doesNotMatch(result.stderr, /https:\/\/127\.0\.0\.1/);
  const { args } = readAgent(plist);
  assert.ok(args.includes('local.test'));
  assert.ok(args.includes('http://collector.invalid:14318'));
});

macTest('unsupported port or missing confirmation never silently installs a default', async () => {
  using scope = new DisposableStack();
  const { interactive, plist } = sandbox(scope);
  const unsupported = await interactive('http://collector.invalid:14318\n\ny\n');
  assert.notEqual(unsupported.status, 0);
  assert.match(unsupported.stderr, /443.*4318/);
  assert.equal(existsSync(plist), false);
  const cancelled = await interactive('https://collector.invalid\n4318\n');
  assert.equal(cancelled.status, 1);
  assert.doesNotMatch(cancelled.stdout, /bootstrap/);
  assert.equal(existsSync(plist), false);
});

macTest('install stops before registration when the requested port is occupied', async () => {
  await using scope = new AsyncDisposableStack();
  const { env, run, plist } = sandbox(scope);
  const occupied = scope.use(createServer().listen(0, '127.0.0.1'));
  env.BIND_PORT = String(await loopbackPort(occupied));
  const result = run('install', '--forward-to', 'http://collector.invalid/secret');
  assert.equal(result.status, 1);
  assert.match(result.stderr, /4318.*EADDRINUSE.*in use/i);
  assert.doesNotMatch(result.stdout + result.stderr, /bootstrap|secret|collector\.invalid/);
  assert.equal(existsSync(plist), false);
});

macTest('install reports permission denial on 443 without falling back or publishing an agent', () => {
  using scope = new DisposableStack();
  const { env, run, plist } = sandbox(scope);
  env.DENY_PORT = '443';
  const result = run('install', '--forward-to', 'https://collector.invalid/secret', '--port', '443');
  assert.equal(result.status, 1);
  assert.match(result.stderr, /443.*EACCES.*permission/i);
  assert.doesNotMatch(result.stdout + result.stderr, /bootstrap|secret|collector\.invalid/);
  assert.equal(existsSync(plist), false);
});

macTest('a bind failure after registration logs the port and reason, not raw errors or arguments', () => {
  using scope = new DisposableStack();
  const { env, run, plist } = sandbox(scope);
  const installed = run('install', '--forward-to', 'https://collector.invalid/secret');
  assert.equal(installed.status, 0, installed.stderr);
  const { args } = readAgent(plist);
  env.DENY_PORT = '4318';
  const result = run(...args.slice(2));
  assert.equal(result.status, 1);
  const events = readFileSync(join(env.HOME, 'events'), 'utf8');
  assert.match(events, /--type error.*4318.*EACCES/);
  assert.doesNotMatch(events + result.stderr, /secret|collector\.invalid|Proxy started/);
});

macTest(
  'another listener can take the port after registration and the real HTTP startup logs EADDRINUSE',
  async () => {
    await using scope = new AsyncDisposableStack();
    const { env, run, plist } = sandbox(scope);
    const installed = run('install', '--forward-to', 'http://collector.invalid/secret');
    assert.equal(installed.status, 0, installed.stderr);
    const occupied = scope.use(createServer().listen(0, '127.0.0.1'));
    env.BIND_PORT = String(await loopbackPort(occupied));
    const result = run(...readAgent(plist).args.slice(2));
    assert.equal(result.status, 1);
    const events = readFileSync(join(env.HOME, 'events'), 'utf8');
    assert.match(events, /--type error.*4318.*EADDRINUSE/);
    assert.doesNotMatch(events + result.stderr, /secret|collector\.invalid|Proxy started/);
  },
);

macTest('install registers an owner-only user agent with absolute paths and safe arguments', () => {
  using scope = new DisposableStack();
  const { plist, run } = sandbox(scope);
  const result = run('install', '--forward-to', 'https://example.invalid/a&b', '--port', '443');
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stdout, /bootstrap gui\/\d+ /);
  assert.match(result.stdout, /registered.*listening not confirmed.*service\.sh logs/i);
  assert.doesNotMatch(result.stdout, /example\.invalid/);
  assert.equal(statSync(plist).mode & 0o777, 0o600);
  const { agent, args } = readAgent(plist);
  expect(agent).toMatchObject({
    Label: 'local.otel-privacy-proxy',
    RunAtLoad: true,
    KeepAlive: { SuccessfulExit: false },
  });
  assert.ok(
    'ThrottleInterval' in agent && typeof agent.ThrottleInterval === 'number' && agent.ThrottleInterval >= 10,
  );
  assert.deepEqual(args.slice(0, 3), [process.execPath, join(import.meta.dirname, 'service.ts'), 'run']);
  assert.ok(args.includes('https://example.invalid/a&b'));
  assert.ok(args.includes('443'));
  expect(agent).not.toHaveProperty('StandardOutPath');
  expect(agent).not.toHaveProperty('StandardErrorPath');
  assert.notEqual(run('install', '--forward-to', 'http://example.invalid').status, 0);
  assert.ok(existsSync(plist));
});

macTest('status and restart target the registered user job without printing its environment', () => {
  using scope = new DisposableStack();
  const { run } = sandbox(scope);
  assert.equal(run('install', '--forward-to', 'http://127.0.0.1:14318').status, 0);
  const status = run('status');
  assert.equal(status.status, 0);
  assert.match(status.stdout, /state = running/);
  assert.doesNotMatch(status.stdout, /secret/);
  assert.match(run('restart').stdout, /kickstart -k gui\/\d+\/local\.otel-privacy-proxy/);
});

macTest('logs only shows or streams the proxy subsystem', () => {
  using scope = new DisposableStack();
  const { run } = sandbox(scope);
  assert.match(run('logs').stdout, /show --last 15m.*subsystem == "local\.otel-privacy-proxy"/);
  assert.match(run('logs', '-f').stdout, /stream .*subsystem == "local\.otel-privacy-proxy"/);
  assert.notEqual(run('logs', '--all').status, 0);
});

macTest('service management targets the user job and only deletes its registration after bootout', () => {
  using scope = new DisposableStack();
  const { env, run, plist } = sandbox(scope);
  assert.equal(run('install', '--forward-to', 'http://127.0.0.1:14318').status, 0);
  env.BOOTOUT_STATUS = '1';
  assert.notEqual(run('uninstall').status, 0);
  assert.ok(existsSync(plist));
  env.BOOTOUT_STATUS = '0';
  assert.match(run('uninstall').stdout, /bootout gui\/\d+\/local\.otel-privacy-proxy/);
  assert.equal(existsSync(plist), false);
});

macTest('invalid settings never register a user agent', () => {
  using scope = new DisposableStack();
  const { run, plist } = sandbox(scope);
  const destination = ['--forward-to', 'http://127.0.0.1:14318'];
  for (const args of [
    [],
    ['--forward-to', 'https://secret@example.invalid'],
    [...destination, '--log-preview'],
    [...destination, '--domain', 'missing.test'],
  ]) {
    const result = run('install', ...args);
    assert.notEqual(result.status, 0);
    assert.doesNotMatch(result.stderr, /secret/);
    if (args.includes('--domain')) assert.match(result.stderr, /No certificate for --domain/);
    assert.equal(existsSync(plist), false);
  }
});

macTest('no registration survives missing log support or bootstrap failure', () => {
  using scope = new DisposableStack();
  const { env, run, plist } = sandbox(scope);
  const destination = ['--forward-to', 'http://127.0.0.1:14318'];
  env.BOOTSTRAP_STATUS = '5';
  assert.notEqual(run('install', ...destination).status, 0);
  assert.equal(existsSync(plist), false);
  env.BOOTSTRAP_STATUS = '0';
  env.LOG_HELP = 'no support';
  assert.notEqual(run('install', ...destination).status, 0);
  assert.equal(existsSync(plist), false);
});

macTest(
  'the installed command forwards even when Unified Logging fails and emits only sanitized events',
  async () => {
    await using scope = new AsyncDisposableStack();
    const { env, run, plist } = sandbox(scope);
    let status = 503;
    const collector = createServer(
      collect((_req, res) => {
        res.writeHead(status === 503 ? 503 : status++).end('secret reply');
      }),
    ).listen(0, '127.0.0.1');
    scope.use(collector);
    await once(collector, 'listening');
    const address = collector.address();
    assert.ok(address && typeof address !== 'string');
    assert.equal(run('install', '--forward-to', `http://127.0.0.1:${address.port}/secret`).status, 0);
    const {
      args: [bun, ...args],
    } = readAgent(plist);
    assert.equal(bun, process.execPath);
    // An HTTP installation must not change protocols or fail if new certificates appear later.
    mkdirSync(join(env.HOME, '.config/otel-privacy-proxy/certs/later.test'), { recursive: true });
    const child = spawn(bun, ['--preload', env.SANDBOX_PRELOAD, ...args], {
      env: { ...env, PRINT_PORT: '1' },
    });
    scope.use(child);
    const ready: unknown[] = await Promise.race([
      once(child.stdout, 'data'),
      once(child, 'exit').then(() => assert.fail('agent exited before listening')),
    ]);
    const port = Number(ready[0]);
    await Promise.all(
      ['logs', 'metrics'].map(async (signal) => {
        const response = await fetchLocal(`http://127.0.0.1:${port}/v1/${signal}`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json', Authorization: 'secret header' },
          body: '{}',
        });
        assert.equal(response.status, 503);
      }),
    );
    const output = () => readFileSync(join(env.HOME, 'events'), 'utf8');
    const deadline = performance.now() + 2000;
    while (
      performance.now() < deadline &&
      (!existsSync(join(env.HOME, 'events')) || output().trim().split('\n').length < 3)
    ) {
      // oxlint-disable-next-line no-await-in-loop -- Each poll depends on the preceding log write.
      await Bun.sleep(10);
    }
    assert.match(output(), /metrics.*503/);
    assert.match(output(), /--public.*started/);
    assert.match(output(), /--type error.*logs.*503/);
    assert.match(output(), /emit .*--subsystem local\.otel-privacy-proxy/);
    assert.doesNotMatch(output(), /secret|resourceLogs|resourceMetrics/);

    const paused = join(env.HOME, 'paused');
    writeFileSync(paused, '');
    status = 510;
    const statuses = await Promise.all(
      Array.from({ length: 10 }, async () => {
        const response = await fetchLocal(`http://127.0.0.1:${port}/v1/logs`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: '{}',
        });
        await response.text();
        return response.status;
      }),
    );
    assert.deepEqual(
      statuses.toSorted((a, b) => a - b),
      [510, 511, 512, 513, 514, 515, 516, 517, 518, 519],
    );
    const processes = statSync(paused).size;
    assert.ok(processes > 0 && processes <= 4, `${processes} simultaneous log processes`);
  },
);
