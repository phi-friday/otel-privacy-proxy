import { dlopen } from 'bun:ffi'; // noqa: MNT104 -- Bun discovers this test file without exports.
import { test } from 'bun:test';
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { closeSync, existsSync, mkdtempDisposableSync, readFileSync } from 'node:fs';
import { get, type IncomingMessage } from 'node:http';
import { request } from 'node:https';
import { join } from 'node:path';
import { text } from 'node:stream/consumers';
import { setImmediate } from 'node:timers/promises';

import * as activation from './activation.ts';
import { startCollector } from './fixtures.ts';
import { debugPath } from './monitor.ts';

// Real listening descriptor, allocated by the kernel without touching launchd or reserved ports.
function listener(ipv6 = false, port = 0, datagram = false) {
  const lib = dlopen('/usr/lib/libSystem.B.dylib', {
    socket: { args: ['i32', 'i32', 'i32'], returns: 'i32' },
    bind: { args: ['i32', 'ptr', 'i32'], returns: 'i32' },
    listen: { args: ['i32', 'i32'], returns: 'i32' },
    getsockname: { args: ['i32', 'ptr', 'ptr'], returns: 'i32' },
  });
  try {
    // Darwin sockaddr_in / sockaddr_in6. IPv6 address bytes start at offset 8.
    const family = ipv6 ? 30 : 2;
    const address = Buffer.alloc(ipv6 ? 28 : 16);
    address.set([address.length, family]);
    address.writeUInt16BE(port, 2);
    if (ipv6) address[23] = 1;
    else address.set([127, 0, 0, 1], 4);
    const fd = lib.symbols.socket(family, datagram ? 2 : 1, 0);
    assert.ok(fd >= 3);
    try {
      assert.equal(lib.symbols.bind(fd, address, address.length), 0);
      if (!datagram) assert.equal(lib.symbols.listen(fd, 8), 0);
      assert.equal(lib.symbols.getsockname(fd, address, new Uint32Array([address.length])), 0);
      return { fd, port: address.readUInt16BE(2) };
    } catch (error) {
      closeSync(fd);
      throw error;
    }
  } finally {
    lib.close();
  }
}

const macTest = test.skipIf(process.platform !== 'darwin');

macTest(
  'both inherited loopbacks deliver verified TLS, preview and masked live debug with IPv6 first',
  async () => {
    await using scope = new AsyncDisposableStack();
    const home = scope.use(mkdtempDisposableSync('/tmp/otel-fd-')).path;
    const domain = 'handoff.test';
    execFileSync('./generate-certs.sh', [domain], {
      env: { HOME: home, PATH: process.env.PATH },
      stdio: 'pipe',
    });
    const base = join(home, '.config/otel-privacy-proxy');
    const reply = JSON.stringify({ message: 'x'.repeat(2 * 1024 * 1024) });
    const { forwardTo, received } = await startCollector(scope, 200, reply);
    const { fd, port } = listener();
    const events: string[] = [];
    const ipv6 = listener(true, port);
    const { proxy, stop } = await activation.serveActivated(
      port,
      {
        domain,
        forwardTo,
        cert: join(base, 'certs', domain, 'fullchain.pem'),
        key: join(base, 'certs', domain, 'privkey.pem'),
        service: { home, log: (line) => events.push(line) },
        resolver: {
          lookup: () =>
            Promise.resolve([
              { address: '::1', family: 6 },
              { address: '127.0.0.1', family: 4 },
            ]),
          resolve4: () => Promise.resolve([]),
          resolve6: () => Promise.resolve([]),
        },
      },
      true,
      () => [ipv6.fd, fd],
    );
    scope.defer(stop);
    const ca = readFileSync(join(base, 'ca/root-ca.pem'));
    await Promise.all(
      ['127.0.0.1', '::1'].map(async (hostname) => {
        const result = await new Promise<IncomingMessage>((resolve, reject) => {
          request(
            {
              hostname,
              port,
              ca,
              servername: domain,
              method: 'POST',
              path: '/preview',
              agent: false,
              headers: { Host: domain, 'Content-Type': 'application/json' },
            },
            resolve,
          )
            .once('error', reject)
            .end('{"resourceMetrics":[]}');
        });
        assert.equal(result.statusCode, 200);
        assert.equal(result.socket.remoteAddress, hostname);
        assert.deepEqual(JSON.parse(await text(result)), {
          input: 0,
          output: 0,
          cacheRead: 0,
          cacheCreation: 0,
        });
      }),
    );
    assert.match(events.join(''), /Local mapping verified/);
    const debug = await new Promise<IncomingMessage>((resolve, reject) => {
      get({ socketPath: debugPath(home), path: '/logs?count=1', agent: false }, resolve).once(
        'error',
        reject,
      );
    });
    const output = text(debug);
    const response = await new Promise<IncomingMessage>((resolve, reject) => {
      request(
        {
          hostname: '::1',
          port,
          servername: domain,
          ca,
          path: '/v1/logs',
          method: 'POST',
          headers: { Host: `${domain}:${port}`, 'Content-Type': 'application/json', Connection: 'close' },
        },
        resolve,
      )
        .once('error', reject)
        .end(
          '{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"body":{"stringValue":"secret"},"severityNumber":9}]}]}]}',
        );
    });
    assert.equal(response.statusCode, 200);
    // Let TLS and the relay fill their write buffers before the client starts consuming.
    response.pause();
    await setImmediate();
    assert.equal((await text(response)) === reply, true, 'complete collector response after backpressure');
    const frames = await output;
    assert.equal(received.length, 1);
    assert.equal(frames.split('\n')[1], received[0]?.body);
    assert.match(frames, /REDACTED.*severityNumber":9/);
    assert.doesNotMatch(frames + events.join(''), /secret/);
    assert.match(events.join(''), new RegExp(`started port=${port}`));
    const path = proxy.address();
    assert.ok(typeof path === 'string' && existsSync(path));
    stop();
    assert.equal(existsSync(path), false);
    assert.doesNotThrow(stop);
  },
);

macTest(
  'dual activation rejects partial and repeated sockets and releases unclaimed descriptors',
  async () => {
    using home = mkdtempDisposableSync('/tmp/otel-fd-');
    const events: string[] = [];
    const service = { home: home.path, log: (line: string) => events.push(line) };
    const first = listener();
    await assert.rejects(
      activation.serveActivated(first.port, { service }, true, () => [first.fd]),
      /socket count/,
    );
    closeSync(listener(false, first.port).fd);
    const second = listener(true);
    await assert.rejects(
      activation.serveActivated(second.port, { service }, true, () => [second.fd, second.fd]),
      /socket count/,
    );
    closeSync(listener(true, second.port).fd);
    const v4 = listener();
    const v6 = listener(true, v4.port);
    await assert.rejects(
      activation.serveActivated(v4.port, { service }, false, () => [v4.fd, v6.fd]),
      /socket count/,
    );
    closeSync(listener(false, v4.port).fd);
    closeSync(listener(true, v6.port).fd);
    assert.deepEqual(events, []);
  },
);

macTest('a bad second listener releases both ports without starting debug', async () => {
  using home = mkdtempDisposableSync('/tmp/otel-fd-');
  const events: string[] = [];
  const service = { home: home.path, log: (line: string) => events.push(line) };
  const v4 = listener();
  const v6 = listener(true, v4.port);
  // Supply both real sockets, but the expected port must still match on each.
  const other = listener(true);
  await assert.rejects(
    activation.serveActivated(v4.port, { service }, true, () => [v4.fd, other.fd]),
    /listener/,
  );
  assert.deepEqual(events, []);
  closeSync(listener(false, v4.port).fd);
  closeSync(listener(true, other.port).fd);
  await assert.rejects(
    activation.serveActivated(v4.port, { service }, false, () => [v6.fd]),
    /listener/,
  );
  assert.deepEqual(events, []);
});

macTest('a UDP second descriptor fails activation and releases both bindings before debug', async () => {
  using home = mkdtempDisposableSync('/tmp/otel-fd-');
  const events: string[] = [];
  const service = { home: home.path, log: (line: string) => events.push(line) };
  const v4 = listener();
  const udp = listener(true, v4.port, true);
  await assert.rejects(activation.serveActivated(v4.port, { service }, true, () => [v4.fd, udp.fd]));
  assert.deepEqual(events, []);
  closeSync(listener(false, v4.port).fd);
  closeSync(listener(true, udp.port, true).fd);
});

macTest('a legacy IPv4-only plist still starts without the dual-stack flag', async () => {
  using home = mkdtempDisposableSync('/tmp/otel-fd-');
  const { fd, port } = listener();
  const { stop, proxy } = await activation.serveActivated(
    port,
    { service: { home: home.path, log() {} }, forwardTo: `https://localhost:${port}` },
    false,
    () => [fd],
  );
  try {
    assert.equal(proxy.listening, true);
    const response = await new Promise<IncomingMessage>((resolve, reject) => {
      get({ socketPath: debugPath(home.path), path: '/headers/?count=1', agent: false }, resolve).once(
        'error',
        reject,
      );
    });
    assert.equal(response.statusCode, 200);
    response.destroy();
  } finally {
    stop();
  }
});

macTest('a descriptor on the wrong port fails before advertising readiness', async () => {
  using home = mkdtempDisposableSync('/tmp/otel-fd-');
  const { fd } = listener();
  const events: string[] = [];
  const service = { home: home.path, log: (line: string) => events.push(line) };
  await assert.rejects(
    activation.serveActivated(443, { service }, false, () => [fd]),
    /listener/,
  );
  assert.deepEqual(events, []);
});
