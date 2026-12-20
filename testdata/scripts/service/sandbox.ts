import { mock } from 'bun:test'; // noqa: MNT104 -- Bun runs this preload for its side effects.
import assert from 'node:assert/strict';
import cp from 'node:child_process';
import fs from 'node:fs';
import { Server as HttpServer } from 'node:http';
import { Server as TcpServer } from 'node:net';
import { join } from 'node:path';

const SYSTEM = '/Library/LaunchDaemons/';
const TEMPORARY = '/Library/.local.otel-privacy-proxy.';
const SANDBOX_HOME = process.env.HOME;
assert.ok(SANDBOX_HOME);
const PAUSED = join(SANDBOX_HOME, 'paused');

if (process.env.TEST_TTY) Object.defineProperty(process.stdin, 'isTTY', { value: true });

function sandboxPath(path: string | undefined) {
  if (!path || path.includes('..')) throw new Error('not a test plist');
  if (path.startsWith(TEMPORARY)) return SANDBOX_HOME + path.slice('/Library'.length);
  if (!path.startsWith(SYSTEM) || path.slice(SYSTEM.length).includes('/'))
    throw new Error('not a test plist');
  return `${SANDBOX_HOME}/${path.slice(SYSTEM.length)}`;
}

const { lstatSync, writeFileSync } = fs;
await mock.module('node:fs', () => ({
  ...fs,
  lstatSync(path: string, options?: fs.StatOptions) {
    if (!path.startsWith(SYSTEM) && !path.startsWith(TEMPORARY)) return lstatSync(path, options);
    const info = lstatSync(sandboxPath(path), options);
    if (info) info.uid = 0;
    return info;
  },
  writeFileSync(path: string, bytes: string | Buffer, options?: fs.WriteFileOptions) {
    if (process.env.FAIL_WRITE && path.endsWith('.plist')) {
      writeFileSync(path, bytes.slice(0, 12), options);
      throw new Error('simulated disk full');
    }
    writeFileSync(path, bytes, options);
  },
}));

function mockSudo(args: string[], options: cp.SpawnSyncOptions) {
  const [separator, command, ...params] = args;
  assert.equal(separator, '--');
  assert.ok(command);
  fs.appendFileSync(`${SANDBOX_HOME}/admin`, args.join(' ') + '\n');
  let stdout = '';
  let status = 0;
  switch (command) {
    case '/usr/bin/mktemp':
      assert.ok(params[0] === '-d' && params[1]);
      stdout = params[1].replace(/X+$/, '12345678');
      fs.mkdirSync(sandboxPath(stdout), { mode: 0o700 });
      break;
    case '/usr/bin/tee':
      assert.ok(options.input);
      writeFileSync(sandboxPath(params[0]), options.input);
      break;
    case '/bin/chmod':
      assert.ok(params[0]);
      fs.chmodSync(sandboxPath(params[1]), parseInt(params[0], 8));
      break;
    case '/bin/rmdir':
      fs.rmdirSync(sandboxPath(params[0]));
      break;
    case '/bin/ln':
      status = Number(process.env.PUBLISH_STATUS);
      if (!status) fs.linkSync(sandboxPath(params.at(-2)), sandboxPath(params.at(-1)));
      break;
    case '/bin/rm':
      status = Number(process.env.REMOVE_STATUS);
      if (!status) fs.unlinkSync(sandboxPath(params.at(-1)));
      break;
    case '/usr/bin/plutil':
      stdout = cp.execFileSync(command, [...params.slice(0, -1), sandboxPath(params.at(-1))], {
        encoding: 'utf8',
      });
      break;
    case '/bin/launchctl':
      if (params[0] === 'bootstrap') {
        assert.ok(fs.existsSync(sandboxPath(params[2])));
        status = Number(process.env.BOOTSTRAP_STATUS);
      } else if (params[0] === 'bootout') status = Number(process.env.BOOTOUT_STATUS);
      else assert.equal(params[0], 'kickstart');
      break;
    default:
      throw new Error('unrecognized privileged command');
  }
  return { status, stdout, stderr: '' };
}

const { spawnSync, execFile } = cp;
await mock.module('node:child_process', () => ({
  ...cp,
  spawnSync(file: string, args: string[], options: cp.SpawnSyncOptions) {
    if (file === '/usr/bin/sudo') return mockSudo(args, options);
    if (file === '/bin/launchctl') {
      const pid = process.env.DAEMON_PID;
      const stdout = pid
        ? `  state = running\n  pid = ${pid}\n  environment = secret\n`
        : '  state = spawn scheduled\n  last exit code = 1\n';
      return { status: 0, stdout };
    }
    if (file === '/usr/bin/dscacheutil') return spawnSync('account-home', args, options);
    if (file === '/usr/bin/log') return spawnSync('system-log', args, options);
    return spawnSync(file, args, options);
  },
  execFile(...args: Parameters<typeof execFile>) {
    assert.equal(args[0], '/usr/bin/log');
    if (fs.existsSync(PAUSED)) {
      fs.appendFileSync(PAUSED, 'x');
      return undefined; // No callbacks until the simulated log process exits.
    }
    const [, params, options, callback] = args;
    return execFile('system-log', params, options, callback);
  },
}));

// Keep the real loopback bind, but never reserve the user's 4318 or 443 in tests.
for (const Server of [TcpServer, HttpServer]) {
  // oxlint-disable-next-line typescript/unbound-method -- Reflect.apply supplies the original server as this.
  const listen = Server.prototype.listen;
  Server.prototype.listen = function (...args: unknown[]) {
    const [port, host] = args;
    if (typeof port === 'number') {
      assert.ok(host === '127.0.0.1' || host === '::1');
      if (String(port) === process.env.DENY_PORT && host === '127.0.0.1') {
        // Bun 1.4.5 maps even a permission failure to EADDRINUSE/0 on the HTTP listener.
        const detail =
          Server === HttpServer ? { code: 'EADDRINUSE', errno: 0 } : { code: 'EACCES', errno: 13 };
        const error = Object.assign(new Error('secret OS message'), detail);
        process.nextTick(() => this.emit('error', error));
        return this;
      }
      if (process.env.PRINT_PORT) {
        this.once('listening', () => {
          const address = this.address();
          assert.ok(address && typeof address !== 'string');
          console.log(address.port);
        });
      }
      args[0] = Number(process.env.BIND_PORT);
    }
    Reflect.apply(listen, this, args);
    return this;
  };
}
