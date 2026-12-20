import { expect, mock, test as bunTest } from 'bun:test';
import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { X509Certificate } from 'node:crypto';
import { once } from 'node:events';
import {
  chmodSync,
  existsSync,
  mkdirSync,
  mkdtempDisposableSync,
  readFileSync,
  renameSync,
  statSync,
  symlinkSync,
} from 'node:fs';
import { get, type IncomingMessage } from 'node:http';
import { createServer as createHttpsServer, request, Agent } from 'node:https';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { text } from 'node:stream/consumers';

import {
  certificateHome,
  collect,
  fetchLocal,
  loopbackPort,
  origin,
  startCollector,
  TEST_SCRIPTS,
} from './fixtures.ts';
import { cliOptions, createProxy, startPreview } from './server.ts';

// Each case invokes openssl or the CLI synchronously. Do not block another case's live TLS handshake.
const test = bunTest.serial;

const LOCAL_DNS = {
  lookup: () => Promise.resolve([{ address: '127.0.0.1', family: 4 }]),
  resolve4: () => Promise.resolve<string[]>([]),
  resolve6: () => Promise.resolve<string[]>([]),
};

function testCertificate(
  scope: DisposableStack | AsyncDisposableStack,
  includeSan = true,
  domain = 'otel.example.test',
) {
  const dir = mkdtempDisposableSync(join(tmpdir(), 'otel-https-'));
  scope.defer(() => dir.remove());
  const cert = join(dir.path, 'cert.pem');
  const key = join(dir.path, 'key.pem');
  execFileSync(
    'openssl',
    [
      'req',
      '-x509',
      '-newkey',
      'rsa:2048',
      '-nodes',
      '-days',
      '1',
      '-subj',
      `/CN=${domain}`,
      ...(includeSan ? ['-addext', `subjectAltName=DNS:${domain}`] : []),
      '-out',
      cert,
      '-keyout',
      key,
    ],
    { stdio: 'pipe' },
  );
  return { domain, cert, key };
}

test('certificate generation rejects invalid DNS arguments before creating any keys', () => {
  using scope = new DisposableStack();
  const { options, base } = certificateHome(scope);
  for (const args of [
    [],
    ['a.test', 'b.test'],
    ['https://otel.test'],
    ['otel.test:4318'],
    ['../otel.test'],
    ['otel.test,DNS:other.test'],
    ['127.0.0.1'],
    ['bad..test'],
    ['bad-.test'],
    ['a'.repeat(64)],
    [Array(4).fill('a'.repeat(63)).join('.')],
  ]) {
    const result = spawnSync('./generate-certs.sh', args, options);
    assert.equal(result.status, 2, args.join(' '));
    assert.equal(existsSync(base), false);
  }
});

test('a second domain is signed by the original local CA without replacing existing keys', () => {
  using scope = new DisposableStack();
  const { options, base } = certificateHome(scope);
  execFileSync('./generate-certs.sh', ['first.test'], options);
  const ca = join(base, 'ca', 'root-ca.pem');
  const root = new X509Certificate(readFileSync(ca));
  assert.ok(root.ca);
  const key = join(base, 'certs', 'first.test', 'privkey.pem');
  const original = readFileSync(key);
  for (const file of [key, join(base, 'ca', 'root-ca-key.pem')]) {
    assert.equal(statSync(file).mode & 0o777, 0o600);
  }

  const domain = 'a-very-long-hostname-that-fits-in-the-dns-san.but-not-in-the-common-name.test';
  execFileSync('./generate-certs.sh', [domain], options);
  const leaf = new X509Certificate(readFileSync(join(base, 'certs', domain, 'fullchain.pem')));
  assert.equal(leaf.ca, false);
  assert.equal(leaf.subjectAltName, `DNS:${domain}`);
  assert.ok(leaf.verify(root.publicKey));
  assert.equal(spawnSync('./generate-certs.sh', ['first.test'], options).status, 1);
  assert.ok(readFileSync(key).equals(original));
  assert.equal(new X509Certificate(readFileSync(ca)).fingerprint256, root.fingerprint256);
});

test('issuance and startup share XDG_CONFIG_HOME without writing to the default location', () => {
  using scope = new DisposableStack();
  const { options, base } = certificateHome(scope);
  const parent = join(options.env.HOME, 'other');
  const nested = join(parent, 'nested');
  mkdirSync(nested, { recursive: true });
  const link = join(options.env.HOME, 'link');
  symlinkSync(nested, link);
  const env = { ...options.env, XDG_CONFIG_HOME: `${link}/../custom config` };
  const output = execFileSync('./generate-certs.sh', ['custom.test'], { ...options, env, encoding: 'utf8' });
  assert.match(output, /XDG_CONFIG_HOME/);
  assert.equal(existsSync(base), false);
  const config = cliOptions([], env);
  assert.equal(config.domain, 'custom.test');
  assert.ok(config.cert && config.key);
  const root = new X509Certificate(
    readFileSync(join(parent, 'custom config', 'otel-privacy-proxy', 'ca', 'root-ca.pem')),
  );
  assert.ok(new X509Certificate(readFileSync(config.cert)).verify(root.publicKey));
  assert.equal(statSync(config.key).mode & 0o777, 0o600);
});

test('multiple generated domains require --domain alone to select a matching pair', async () => {
  await using scope = new AsyncDisposableStack();
  const { options, base } = certificateHome(scope);
  execFileSync('./generate-certs.sh', ['first.test'], options);
  const output = execFileSync('./generate-certs.sh', ['second.test'], { ...options, encoding: 'utf8' });
  assert.match(output, /bun src\/server\.ts --domain second\.test\b/);
  assert.throws(() => cliOptions([], options.env), /--domain/);

  await Promise.all(
    ['first.test', 'second.test'].map(async (domain) => {
      const config = cliOptions(['--domain', domain], options.env);
      assert.equal(config.domain, domain);
      const proxy = startPreview(0, { ...config, resolver: LOCAL_DNS });
      scope.use(proxy);
      await assertHttpsPreview(await loopbackPort(proxy), domain, join(base, 'ca', 'root-ca.pem'));
    }),
  );
});

test('non-domain directories do not make a single generated domain ambiguous', () => {
  using scope = new DisposableStack();
  const { options, base } = certificateHome(scope);
  execFileSync('./generate-certs.sh', ['only.test'], options);
  mkdirSync(join(base, 'certs', '.backup'));
  assert.equal(cliOptions([], options.env).domain, 'only.test');
});

test('generated DNS names are case insensitive for selection and overwrite protection', () => {
  using scope = new DisposableStack();
  const { options } = certificateHome(scope);
  execFileSync('./generate-certs.sh', ['OTel.Example.test'], options);
  assert.equal(cliOptions(['--domain', 'OTEL.example.TEST'], options.env).domain, 'otel.example.test');
  assert.equal(spawnSync('./generate-certs.sh', ['otel.example.test'], options).status, 1);
});

test('legacy certificates are not moved or selected for HTTP startup', async () => {
  await using scope = new AsyncDisposableStack();
  const { options, base } = certificateHome(scope);
  execFileSync('./generate-certs.sh', ['legacy.test'], options);
  const legacy = join(options.env.HOME, '.otel-privacy-proxy');
  renameSync(base, legacy);
  const proxy = startPreview(0, cliOptions([], options.env));
  scope.use(proxy);
  const res = await fetchLocal((await origin(proxy)) + '/preview');
  assert.equal(res.status, 404);
  assert.equal(existsSync(base), false);
  assert.ok(existsSync(join(legacy, 'certs', 'legacy.test', 'privkey.pem')));
});

test('missing HTTPS credentials stop startup instead of switching to HTTP', () => {
  using scope = new DisposableStack();
  const { options, base } = certificateHome(scope);
  execFileSync('./generate-certs.sh', ['local.test'], options);
  for (const domain of ['missing.test', '../local.test', '']) {
    assert.throws(() => cliOptions(['--domain', domain], options.env), /--domain/);
  }
  const key = join(base, 'certs', 'local.test', 'privkey.pem');
  renameSync(key, `${key}.offline`);
  assert.throws(() => startPreview(0, cliOptions([], options.env)).close(), /PEM/);
});

test('a missing CA key does not replace the CA or leave a broken domain directory', () => {
  using scope = new DisposableStack();
  const { options, base } = certificateHome(scope);
  execFileSync('./generate-certs.sh', ['first.test'], options);
  const ca = join(base, 'ca', 'root-ca.pem');
  const original = readFileSync(ca);
  const key = join(base, 'ca', 'root-ca-key.pem');
  renameSync(key, `${key}.offline`);
  const result = spawnSync('./generate-certs.sh', ['next.test'], options);
  assert.equal(result.status, 1);
  assert.equal(existsSync(key), false);
  assert.deepEqual(readFileSync(ca), original);
  assert.equal(existsSync(join(base, 'certs', 'next.test')), false);
});

test('refuses to sign with a CA key accessible to others or reached through a symlink', () => {
  using scope = new DisposableStack();
  const { options, base } = certificateHome(scope);
  execFileSync('./generate-certs.sh', ['first.test'], options);
  const key = join(base, 'ca', 'root-ca-key.pem');
  chmodSync(key, 0o640);
  assert.equal(spawnSync('./generate-certs.sh', ['shared.test'], options).status, 1);
  assert.equal(existsSync(join(base, 'certs', 'shared.test')), false);

  chmodSync(key, 0o600);
  renameSync(key, `${key}.original`);
  symlinkSync(`${key}.original`, key);
  assert.equal(spawnSync('./generate-certs.sh', ['link.test'], options).status, 1);
  assert.equal(existsSync(join(base, 'certs', 'link.test')), false);
});

async function assertHttpsPreview(port: number, domain: string, cert: string) {
  const res = await new Promise<IncomingMessage>((resolve, reject) => {
    request(
      {
        hostname: '127.0.0.1',
        port,
        servername: domain,
        ca: readFileSync(cert),
        method: 'POST',
        path: '/preview',
        headers: { Host: domain, 'Content-Type': 'application/json' },
      },
      resolve,
    )
      .on('error', reject)
      .end('{"resourceMetrics":[]}');
  });
  res.resume();
  assert.equal(res.statusCode, 200);
}

const local = { address: '127.0.0.1', family: 4 };
const remote = { address: '192.0.2.10', family: 4 };
for (const [name, addresses, level] of [
  ['local', [local], 'info'],
  ['IPv6 on an IPv4-only listener', [local, { address: '::1', family: 6 }], 'warn'],
  ['external', [remote], 'warn'],
  ['mixed', [local, { address: '2001:db8::1', family: 6 }], 'warn'],
  ['empty', [], 'warn'],
  ['unresolved', null, 'warn'],
] as const) {
  test(`HTTPS startup reports the OS mapping once without refusing to listen: ${name}`, async () => {
    await using scope = new AsyncDisposableStack();
    const credentials = testCertificate(scope);
    const pending = Promise.withResolvers<void>();
    const reported = Promise.withResolvers<void>();
    const messages: { level: string; message: string }[] = [];
    function report(severity: string, message: string) {
      messages.push({ level: severity, message });
      reported.resolve();
    }
    const lookup = mock(async (host: string, options: { all: true }) => {
      await pending.promise;
      if (host !== 'otel.example.test' || !options.all || !addresses) throw new Error('not found');
      return addresses;
    });
    const proxy = startPreview(0, {
      ...credentials,
      resolver: { ...LOCAL_DNS, lookup },
      output: {
        log: console.log,
        info: (message: string) => report('info', message),
        warn: (message: string) => report('warn', message),
      },
    });
    scope.use(proxy);
    const port = await loopbackPort(proxy);
    if (!addresses) await assertHttpsPreview(port, credentials.domain, credentials.cert);
    pending.resolve();
    await reported.promise;
    assert.equal(lookup.mock.calls.length, 1);
    assert.equal(messages.length, 1);
    assert.ok(messages[0]);
    assert.equal(messages[0].level, level);
    assert.match(messages[0].message, /otel\.example\.test/);
    assert.ok(proxy.listening);
  });
}

async function startHttpsProxy(
  scope: AsyncDisposableStack,
  {
    forwardTo,
    listenPort,
    agent,
    resolver = LOCAL_DNS,
    output = console,
  }: {
    forwardTo?: string;
    listenPort?: number;
    agent?: Agent;
    resolver?: typeof LOCAL_DNS;
    output?: Pick<Console, 'info' | 'warn' | 'log'>;
  } = {},
) {
  const mapping = mock(resolver.lookup);
  const { options, base } = certificateHome(scope);
  const domain = 'otel.example.test';
  execFileSync('./generate-certs.sh', [domain], options);
  const args: string[] = [];
  if (forwardTo) args.push('--forward-to', forwardTo);
  if (listenPort !== undefined) args.push('--port', String(listenPort));
  const { port: requested, ...config } = cliOptions(args, options.env);
  assert.equal(config.domain, domain);
  // Validate the requested port but use an ephemeral port for this test's listener.
  const proxy = createProxy(requested, {
    ...config,
    agent,
    resolver: { ...resolver, lookup: mapping },
    output,
  }).listen(0, '127.0.0.1');
  scope.use(proxy);
  const port = await loopbackPort(proxy);
  const ca = readFileSync(join(base, 'ca', 'root-ca.pem'));
  const send = (path: string, body: string, hosts = [domain]) =>
    new Promise<IncomingMessage>((resolve, reject) => {
      request(
        {
          hostname: '127.0.0.1',
          port,
          servername: domain,
          ca,
          rejectUnauthorized: true,
          method: 'POST',
          path,
          headers: [
            ...hosts.flatMap((host) => ['Host', `${host}:${port}`]),
            'Content-Type',
            'application/json',
          ],
        },
        resolve,
      )
        .on('error', reject)
        .end(body);
    });
  return { send, mapping, requested };
}

test('HTTPS CLI binds only loopback on the default or selected port', () => {
  using scope = new DisposableStack();
  const { options } = certificateHome(scope);
  execFileSync('./generate-certs.sh', ['otel.example.test'], options);
  // Observe the real CLI's bind request without reserving 443 or 4318 or patching other tests.
  const preload = join(TEST_SCRIPTS, 'report-bind.ts');
  for (const [args, expected] of [
    [[], 4318],
    [['--port', '443'], 443],
    [['--port', '4318'], 4318],
  ] as const) {
    const result = spawnSync(process.execPath, ['--preload', preload, 'src/server.ts', ...args], {
      ...options,
      encoding: 'utf8',
      timeout: 1000,
    });
    assert.equal(result.status, 0, result.stderr);
    assert.deepEqual(JSON.parse(result.stdout), [expected, '127.0.0.1']);
  }
});

test('HTTPS serves the sole generated domain without TLS flags, trusting only its root CA', async () => {
  await using scope = new AsyncDisposableStack();
  const { send, requested } = await startHttpsProxy(scope);
  assert.equal(requested, 4318);
  const res = await send('/preview', '{"resourceMetrics":[]}');
  assert.equal(res.statusCode, 200);
  assert.deepEqual(JSON.parse(await text(res)), { input: 0, output: 0, cacheRead: 0, cacheCreation: 0 });
});

test('HTTPS CLI options forward masked logs to the selected collector', async () => {
  await using scope = new AsyncDisposableStack();
  const { forwardTo, received } = await startCollector(scope);
  const { send } = await startHttpsProxy(scope, { forwardTo });
  const logRecords = [{ body: { stringValue: 'secret' } }];
  const res = await send('/v1/logs', JSON.stringify({ resourceLogs: [{ scopeLogs: [{ logRecords }] }] }));
  res.resume();
  assert.equal(res.statusCode, 200);
  assert.equal(received.length, 1);
  assert.ok(received[0]);
  assert.equal(received[0].path, '/otlp/v1/logs');
  assert.doesNotMatch(received[0].body, /secret/);
  const payload: unknown = JSON.parse(received[0].body);
  expect(payload).toHaveProperty('resourceLogs[0].scopeLogs[0].logRecords[0].body', {
    stringValue: '[REDACTED]',
  });
});

async function tlsCollector(
  scope: AsyncDisposableStack,
  {
    hostname = 'otel.example.test',
    certificateName = '',
    listenPort = 4318,
    targetPort = 443,
    resolve4 = LOCAL_DNS.resolve4,
    resolve6 = LOCAL_DNS.resolve6,
  } = {},
) {
  const { cert, key } = testCertificate(scope, true, certificateName || hostname);
  const ca = readFileSync(cert);
  const received: { host?: string; path?: string; body: string }[] = [];
  const collector = createHttpsServer(
    { cert: ca, key: readFileSync(key) },
    collect((req, res, body) => {
      received.push({ host: req.headers.host, path: req.url, body });
      res.writeHead(200).end('{"partialSuccess":{"rejectedLogRecords":"1"}}');
    }),
  ).listen(0, '127.0.0.1');
  scope.use(collector);
  const port = await loopbackPort(collector);
  const authority = targetPort === 443 ? hostname : `${hostname}:${targetPort}`;
  // Only this proxy's TLS connections are redirected to the local collector.
  const destinations: string[] = [];
  const agent = new Agent({ ca, keepAlive: false });
  scope.defer(() => agent.destroy());
  const connect = agent.createConnection.bind(agent);
  agent.createConnection = (options) => {
    if (options.host !== hostname || Number(options.port) !== targetPort) {
      destinations.push(`${options.host}:${options.port}`);
      throw new Error('unexpected collector destination');
    }
    const { lookup } = options;
    if (!lookup) {
      destinations.push('OS');
      return connect({ ...options, port, host: '127.0.0.1' });
    }
    return connect({
      ...options,
      port,
      lookup(host, opts, done) {
        lookup(host, opts, (err, result) => {
          if (err) return done(err, '');
          if (typeof result === 'string') destinations.push(result);
          else destinations.push(...result.map((item) => item.address));
          if (opts.all) done(null, [{ address: '127.0.0.1', family: 4 }]);
          else done(null, '127.0.0.1', 4);
        });
      },
    });
  };
  const proxy = await startHttpsProxy(scope, {
    forwardTo: `https://${authority.toUpperCase()}/otlp/`,
    listenPort,
    agent,
    resolver: { ...LOCAL_DNS, resolve4, resolve6 },
  });
  scope.defer(() => assert.equal(proxy.mapping.mock.calls.length, 1));
  return { ...proxy, received, destinations, collector };
}

const PRIVATE_LOG = '{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"body":{"stringValue":"secret"}}]}]}]}';

for (const [listenPort, targetPort] of [
  [443, 443],
  [443, 4318],
  [4318, 443],
  [4318, 4318],
] as const) {
  test(`same-domain HTTPS ${listenPort} → ${targetPort} preserves TLS identity and masks logs`, async () => {
    await using scope = new AsyncDisposableStack();
    const { send, requested, received, destinations, collector } = await tlsCollector(scope, {
      listenPort,
      targetPort,
      resolve4: () => Promise.resolve(['192.0.2.7']),
      resolve6: () => Promise.reject(new Error('no AAAA')),
    });
    const sni: string[] = [];
    collector.on('secureConnection', (socket) => sni.push(socket.servername || ''));
    const res = await send('/v1/logs', PRIVATE_LOG);
    assert.equal(requested, listenPort);
    assert.equal(res.statusCode, 200);
    assert.deepEqual(JSON.parse(await text(res)), { partialSuccess: { rejectedLogRecords: '1' } });
    assert.deepEqual(destinations, ['192.0.2.7']);
    assert.deepEqual(sni, ['otel.example.test']);
    assert.equal(received.length, 1);
    assert.ok(received[0]);
    assert.equal(received[0].host, targetPort === 443 ? 'otel.example.test' : 'otel.example.test:4318');
    assert.equal(received[0].path, '/otlp/v1/logs');
    assert.doesNotMatch(received[0].body, /secret/);
    assert.match(received[0].body, /\[REDACTED\]/);
  });
}

test('different-domain HTTPS uses normal resolution and still masks logs', async () => {
  await using scope = new AsyncDisposableStack();
  const { send, received, destinations } = await tlsCollector(scope, { hostname: 'other.example.test' });
  const res = await send('/v1/logs', PRIVATE_LOG);
  res.resume();
  assert.equal(res.statusCode, 200);
  assert.deepEqual(destinations, ['OS']);
  assert.ok(received[0]);
  assert.equal(received[0].host, 'other.example.test');
  assert.doesNotMatch(received[0].body, /secret/);
  assert.match(received[0].body, /\[REDACTED\]/);
});

test('same-domain DNS excludes loopback and unspecified addresses even in mixed IPv6 answers', async () => {
  await using scope = new AsyncDisposableStack();
  const ipv6 = ['::1', '::', '::ffff:127.0.0.1'];
  const { send, received, destinations } = await tlsCollector(scope, {
    resolve4: () => Promise.resolve(['127.0.0.1', '127.5.1.2', '0.0.0.0']),
    resolve6: () => Promise.resolve(ipv6),
  });
  const blocked = await send('/v1/logs', '{}');
  blocked.resume();
  assert.equal(blocked.statusCode, 502);
  assert.deepEqual(destinations, []);
  assert.deepEqual(received, []);

  ipv6.push('2001:db8::7');
  const valid = await send('/v1/logs', '{}');
  valid.resume();
  assert.equal(valid.statusCode, 200);
  assert.deepEqual(destinations, ['2001:db8::7']);
});

test('same-domain DNS failure returns 502 without a connection or OS fallback', async () => {
  await using scope = new AsyncDisposableStack();
  const unavailable = mock(() => Promise.reject(new Error('DNS unavailable')));
  const { send, received, destinations } = await tlsCollector(scope, {
    resolve4: unavailable,
    resolve6: unavailable,
  });
  const res = await send('/v1/logs', '{}');
  assert.equal(res.statusCode, 502);
  assert.deepEqual(JSON.parse(await text(res)), { message: 'Bad Gateway' });
  assert.deepEqual(destinations, []);
  assert.deepEqual(received, []);
});

test('same-domain HTTPS rejects a trusted certificate for a different name before sending the body', async () => {
  await using scope = new AsyncDisposableStack();
  const { send, received, destinations } = await tlsCollector(scope, {
    certificateName: 'other.example.test',
    resolve4: () => Promise.resolve(['192.0.2.9']),
  });
  const res = await send('/v1/logs', '{}');
  res.resume();
  assert.equal(res.statusCode, 502);
  assert.deepEqual(destinations, ['192.0.2.9']);
  assert.deepEqual(received, []);
});

test('HTTPS rejects a different or duplicate Host before processing the preview', async () => {
  await using scope = new AsyncDisposableStack();
  const lines: string[] = [];
  const output = { ...console, log: (line: string) => lines.push(line) };
  const { send } = await startHttpsProxy(scope, { output });
  await Promise.all(
    [['other.example.test'], ['otel.example.test', 'other.example.test']].map(async (hosts) => {
      const res = await send('/preview', '{"resourceMetrics":[]}', hosts);
      res.resume();
      assert.equal(res.statusCode, 421);
    }),
  );
  assert.deepEqual(lines, []);
});

test('HTTPS behind a private Unix socket accepts only the advertised Host and port', async () => {
  await using scope = new AsyncDisposableStack();
  const dir = scope.use(mkdtempDisposableSync('/tmp/otel-sni-'));
  const socketPath = join(dir.path, 'tls.sock');
  const tls = testCertificate(scope);
  const proxy = scope.use(
    createProxy(443, { ...tls, resolver: LOCAL_DNS, output: { ...console, info() {} } }),
  );
  await once(proxy.listen(socketPath), 'listening');
  const send = (host: string) =>
    new Promise<number | undefined>((resolve, reject) => {
      const req = request(
        {
          socketPath,
          servername: tls.domain,
          ca: readFileSync(tls.cert),
          method: 'POST',
          path: '/preview',
          headers: { Host: host, 'Content-Type': 'application/json', Connection: 'close' },
        },
        (res) => {
          res.resume();
          resolve(res.statusCode);
        },
      );
      req.once('error', reject).end('{"resourceMetrics":[]}');
    });
  assert.equal(await send(`${tls.domain}:443`), 200);
  assert.equal(await send(tls.domain), 200);
  assert.equal(await send(`${tls.domain}:4318`), 421);
  assert.equal(await send('other.test:443'), 421);
});

test('HTTPS fails before listening for a missing or mismatched certificate domain', () => {
  using scope = new DisposableStack();
  const { cert, key } = testCertificate(scope);
  for (const domain of ['another.example.test', '.example.test', 'https://otel.example.test', '']) {
    assert.throws(() => startPreview(0, { domain, cert, key }).close(), /--domain/);
  }
});

test('HTTPS rejects a mismatched key during service validation, before listen', () => {
  using scope = new DisposableStack();
  const { domain, cert } = testCertificate(scope);
  const { key } = testCertificate(scope);
  assert.throws(() => createProxy(0, { domain, cert, key }), /PEM/);
});

test('HTTPS rejects an IP literal as --domain even with a matching DNS SAN', () => {
  using scope = new DisposableStack();
  const credentials = testCertificate(scope, true, '127.0.0.1');
  assert.throws(() => startPreview(0, credentials).close(), /--domain/);
});

test('HTTPS rejects a matching common name when the DNS SAN is absent', () => {
  using scope = new DisposableStack();
  const tls = testCertificate(scope, false);
  assert.throws(() => startPreview(0, tls).close(), /--domain/);
});

test('manual HTTPS credentials take precedence over a generated domain', async () => {
  await using scope = new AsyncDisposableStack();
  const { options } = certificateHome(scope);
  execFileSync('./generate-certs.sh', ['generated.test'], options);
  const { domain, cert, key } = testCertificate(scope);
  const args = ['--domain', domain, '--cert', cert, '--key', key];
  const proxy = startPreview(0, { ...cliOptions(args, options.env), resolver: LOCAL_DNS });
  scope.use(proxy);
  await assertHttpsPreview(await loopbackPort(proxy), domain, cert);
});

test('HTTPS CLI rejects incomplete options or unusable files without leaking arguments', () => {
  using scope = new DisposableStack();
  const { options } = certificateHome(scope);
  const { domain, cert, key } = testCertificate(scope);
  execFileSync('./generate-certs.sh', [domain], options);
  const other = testCertificate(scope);
  const cases: [string[], RegExp][] = [
    [['--cert', cert, '--key', key], /requires.*--domain/],
    [['--domain', domain, '--cert', cert], /requires.*--key/],
    [['--domain', domain, '--key', key], /requires.*--cert/],
    [['--domain', 'secret.example.test', '--cert', cert, '--key', key], /--domain.*DNS/],
    [['--domain', domain, '--cert', cert, '--key', `${key}.secret`], /PEM/],
    [['--domain', domain, '--cert', cert, '--key', cert], /PEM/],
    [['--domain', domain, '--cert', cert, '--key', other.key], /PEM/],
  ];
  for (const [args, expected] of cases) {
    const result = spawnSync(process.execPath, ['src/server.ts', ...args], {
      ...options,
      encoding: 'utf8',
      timeout: 2000,
    });
    assert.equal(result.status, 1);
    assert.match(result.stderr, expected);
    assert.doesNotMatch(result.stdout + result.stderr, /secret|otel-https-|PRIVATE KEY/);
  }
});

test('after a hard exit, monitoring reclaims its stale socket and keeps paths and hostnames out of warnings', async () => {
  await using scope = new AsyncDisposableStack();
  const home = mkdtempDisposableSync('/tmp/otel-restart-');
  scope.use(home);
  const dir = join(home.path, '.otel-privacy-proxy-run');
  mkdirSync(dir, { mode: 0o700 });
  const socketPath = join(dir, 'debug.sock');
  execFileSync(process.execPath, [join(TEST_SCRIPTS, 'stale-socket.ts'), socketPath]);
  assert.ok(statSync(socketPath).isSocket());

  const logs: string[] = [];
  const restored = Promise.withResolvers<void>();
  const proxy = startPreview(0, {
    ...testCertificate(scope),
    resolver: { ...LOCAL_DNS, lookup: () => Promise.resolve([]) },
    service: {
      home: home.path,
      log(line) {
        logs.push(line);
        if (line.includes('restored')) restored.resolve();
      },
    },
  });
  scope.use(proxy);
  await loopbackPort(proxy);
  await restored.promise;
  const stream = await new Promise<IncomingMessage>((resolve, reject) => {
    get({ socketPath, path: '/', agent: false }, resolve).on('error', reject);
  });
  stream.destroy();
  assert.match(logs.join(''), /WARN.*mapping/);
  assert.doesNotMatch(logs.join(''), /otel\.example|\/tmp/);
});
