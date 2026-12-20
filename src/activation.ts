import { dlopen, read } from 'bun:ffi';
import { once } from 'node:events';
import { closeSync, fstatSync, mkdtempDisposableSync } from 'node:fs';
import { connect, createServer, type Socket } from 'node:net';
import { join } from 'node:path';

import { createProxy, HTTPS_PORT, LISTEN_HOST, type ProxyOptions } from './server.ts';

export const SOCKET_NAME = 'OTLP';
export const ACTIVATED_HOSTS = [LISTEN_HOST, '::1'] as const;
export const ACTIVATED_BIND = `${LISTEN_HOST}:${HTTPS_PORT}, [${ACTIVATED_HOSTS[1]}]:${HTTPS_PORT}`;

// launch_activate_socket(3) transfers the descriptors and a separately allocated int array.
function launchSockets() {
  const lib = dlopen('/usr/lib/libSystem.B.dylib', {
    launch_activate_socket: { args: ['ptr', 'ptr', 'ptr'], returns: 'i32' },
    free: { args: ['ptr'], returns: 'void' },
  });
  const pointer = new BigUint64Array(1);
  const count = new BigUint64Array(1);
  try {
    const result = lib.symbols.launch_activate_socket(Buffer.from(`${SOCKET_NAME}\0`), pointer, count);
    const [fds] = pointer;
    if (result || !fds) throw new Error('Missing launchd socket');
    try {
      return Array.from({ length: Number(count[0]) }, (_, i) => read.i32(fds, i * 4));
    } finally {
      lib.symbols.free(fds);
    }
  } finally {
    lib.close();
  }
}

function relay(client: Socket, path: string) {
  const peer = connect({ path, allowHalfOpen: true });
  peer.once('error', () => client.destroy());
  // Clean EOF is propagated by pipe(), allowing pending writes to drain.
  peer.once('close', () => {
    if (!peer.readableEnded) client.destroy();
  });
  client.once('close', () => {
    if (!client.readableEnded) peer.destroy();
  });
  client.pipe(peer).pipe(client);
}

// Bun's HTTP listener opens a different port for { fd }. Only node:net adopts the socket.
// Keep the TLS stream opaque here and feed it to the existing HTTPS listener over a private path.
export async function serveActivated(
  port: number,
  options: ProxyOptions,
  dualStack: boolean,
  acquire = launchSockets,
) {
  const expected: readonly string[] = dualStack ? ACTIVATED_HOSTS : [LISTEN_HOST];
  // Check credentials before taking FD ownership. Neither debug nor mapping starts until listen().
  const proxy = createProxy(port, { ...options, activatedHosts: expected });
  const fds = acquire();
  const pending = new Set(fds);
  const lifetime = new AbortController();
  const clients = new Set<Socket>();
  const fronts: ReturnType<typeof createServer>[] = [];
  let dir: ReturnType<typeof mkdtempDisposableSync> | undefined;
  let readyPath: string | undefined;

  function stop() {
    if (lifetime.signal.aborted) return;
    lifetime.abort();
    process.off('SIGTERM', stop);
    for (const front of fronts) front.close();
    for (const client of clients) client.destroy();
    if (proxy.listening) proxy.close();
    dir?.remove();
  }
  process.once('SIGTERM', stop);
  try {
    if (fds.length !== expected.length || pending.size !== fds.length)
      throw new Error('Unexpected launchd socket count');
    const remaining = new Set(expected);
    for (const fd of fds) {
      if (fd < 3 || !fstatSync(fd).isSocket()) throw new Error('Invalid launchd descriptor');
      const front = createServer({ pauseOnConnect: true, allowHalfOpen: true }, (client) => {
        clients.add(client);
        client.once('error', () => client.destroy());
        client.once('close', () => clients.delete(client));
        if (readyPath) relay(client, readyPath);
      });
      front.listen({ fd });
      // Bun can return without adopting the FD and emit EINVAL on the next tick (e.g. UDP).
      if (!front.listening) {
        // oxlint-disable-next-line no-await-in-loop -- Establish ownership before adopting the next descriptor.
        await once(front, 'listening', { signal: lifetime.signal });
      }
      pending.delete(fd);
      fronts.push(front);
      const address = front.address();
      if (
        !address ||
        typeof address === 'string' ||
        address.port !== port ||
        !remaining.delete(address.address)
      ) {
        throw new Error('Unexpected launchd listener');
      }
      front.on('error', (error) => {
        if (readyPath) proxy.emit('error', error);
        else stop();
      });
    }
    lifetime.signal.throwIfAborted();
    dir = mkdtempDisposableSync('/tmp/otel-tls-');
    const path = join(dir.path, 'proxy.sock');
    await once(proxy.listen(path), 'listening', { signal: lifetime.signal });
    readyPath = path;
    for (const client of clients) relay(client, path);
    return { proxy, stop };
  } catch (error) {
    stop();
    throw error;
  } finally {
    for (const fd of pending) {
      if (fd < 3) continue;
      try {
        closeSync(fd);
      } catch {
        // A malformed descriptor must not prevent closing the rest of the array.
      }
    }
  }
}
