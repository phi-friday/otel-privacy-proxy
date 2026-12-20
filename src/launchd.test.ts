import { expect, test } from 'bun:test'; // noqa: MNT104 -- Bun discovers this test file without exports.
import assert from 'node:assert/strict';
import { execFileSync, spawn } from 'node:child_process';
import { once } from 'node:events';
import { existsSync, readFileSync } from 'node:fs';
import { createServer } from 'node:http';
import { basename, join } from 'node:path';
import { text } from 'node:stream/consumers';

import { PROJECT_ROOT, readAgent, sandbox, SERVICE_SCRIPT } from './fixtures.ts';
import { LABEL } from './launchd.ts';
import { debugPath } from './monitor.ts';
import { startPreview } from './server.ts';

// A waiting confirmation or readiness check must not share its deadline with another test's sync CLI calls.
const macTest = process.platform === 'darwin' ? test.serial : test.skip;

function systemInstall(scope: AsyncDisposableStack) {
  const context = sandbox(scope);
  const { env } = context;
  env.DENY_PORT = '443';
  execFileSync('./generate-certs.sh', ['local.test'], {
    cwd: PROJECT_ROOT,
    env: { HOME: env.HOME, PATH: process.env.PATH },
    stdio: 'pipe',
  });
  const file = join(env.HOME, `${LABEL}.https.${process.getuid?.()}.plist`);
  const admin = join(env.HOME, 'admin');
  const install = (answer: string) =>
    context.interactive(answer, '--port', '443', '--forward-to', 'https://local.test/private');
  return { ...context, file, admin, install };
}

macTest(
  '443 activation requires an explicit interactive decision and never elevates on EOF or denial',
  async () => {
    await using scope = new AsyncDisposableStack();
    const { install, run, admin, file, plist } = systemInstall(scope);
    const result = await install('n\n');
    assert.match(result.stderr, /LaunchDaemon.*sudo/);
    assert.equal(result.status, 0);
    assert.equal((await install('')).status, 1);
    const headless = run('install', '--port', '443', '--forward-to', 'https://local.test');
    assert.equal(headless.status, 1);
    assert.match(headless.stderr, /EACCES/);
    for (const path of [file, plist, admin]) assert.equal(existsSync(path), false);
  },
);

macTest(
  '443 registers both loopbacks and runs as the login user; management targets the same daemon',
  async () => {
    await using scope = new AsyncDisposableStack();
    const { env, install, run, admin, file, plist } = systemInstall(scope);
    const proxy = scope.use(startPreview(0, { service: { home: env.HOME, log() {} } }));
    await once(proxy, 'listening');
    const result = await install('y\n');
    assert.equal(result.status, 0, result.stderr);
    assert.match(result.stdout, /127\.0\.0\.1:443.*\[::1\]:443.*debug/i);
    assert.match(result.stderr, /Local bind: 127\.0\.0\.1:443.*\[::1\]:443/);
    assert.equal(existsSync(plist), false);
    const { agent, args } = readAgent(file);
    const label = basename(file, '.plist');
    assert.equal(label, `local.otel-privacy-proxy.https.${process.getuid?.()}`);
    expect(agent).toMatchObject({
      Label: label,
      UserName: execFileSync('/usr/bin/id', ['-un'], { encoding: 'utf8' }).trim(),
      EnvironmentVariables: { HOME: env.HOME },
      Sockets: {
        OTLP: [
          { SockNodeName: '127.0.0.1', SockServiceName: 443, SockFamily: 'IPv4', SockType: 'stream' },
          { SockNodeName: '::1', SockServiceName: 443, SockFamily: 'IPv6', SockType: 'stream' },
        ],
      },
    });
    assert.deepEqual(args.slice(2, 4), ['run-activated', '--dual-stack']);
    assert.ok(args.includes('https://local.test/private'));
    assert.match(run('status').stdout, /state = running/);
    assert.equal(run('restart').status, 0);
    env.BOOTOUT_STATUS = '1';
    assert.equal(run('uninstall').status, 1);
    assert.ok(existsSync(file));
    env.BOOTOUT_STATUS = '0';
    assert.equal(run('uninstall').status, 0);
    assert.equal(existsSync(file), false);
    const commands = readFileSync(admin, 'utf8');
    assert.match(commands, /bootstrap system \/Library\/\.[^\n]+\.plist/);
    assert.doesNotMatch(commands, /bootstrap system \/Library\/LaunchDaemons\//);
    assert.ok(commands.includes('kickstart -k system/' + label));
    assert.ok(commands.includes('bootout system/' + label));
    assert.doesNotMatch(commands + result.stdout + result.stderr, /\/private\b|service\.ts|\.pem|\/bun\b/);
  },
);

macTest('an occupied IPv6 listener stops dual-stack installation before authorization', async () => {
  await using scope = new AsyncDisposableStack();
  const { env, install, admin, file } = systemInstall(scope);
  const occupied = scope.use(createServer().listen(0, '::1'));
  await once(occupied, 'listening');
  const address = occupied.address();
  assert.ok(address && typeof address !== 'string' && address.address === '::1');
  env.BIND_PORT = String(address.port);
  const result = await install('n\n');
  assert.equal(result.status, 1);
  assert.match(result.stderr, /\[::1\]:443.*EADDRINUSE/);
  assert.doesNotMatch(result.stderr, /sudo/);
  assert.equal(existsSync(file), false);
  assert.equal(existsSync(admin), false);
});

macTest('dual-stack registration refuses its own IPv6 destination before asking for approval', async () => {
  await using scope = new AsyncDisposableStack();
  const { interactive, admin, file } = systemInstall(scope);
  const result = await interactive(
    'y\n',
    '--port',
    '443',
    '--domain',
    'local.test',
    '--forward-to',
    'https://[::1]',
  );
  assert.equal(result.status, 1);
  assert.match(result.stderr, /points back to the proxy/);
  assert.doesNotMatch(result.stderr, /sudo/);
  assert.equal(existsSync(file), false);
  assert.equal(existsSync(admin), false);
});

macTest('a 4318 confirmation cannot supersede a daemon installed while the prompt was open', async () => {
  await using scope = new AsyncDisposableStack();
  const { env, file, plist, install } = systemInstall(scope);
  const proxy = scope.use(startPreview(0, { service: { home: env.HOME, log() {} } }));
  await once(proxy, 'listening');
  const agent = scope.use(
    spawn(SERVICE_SCRIPT, ['install', '--port', '4318', '--forward-to', 'http://127.0.0.1:14318'], {
      cwd: env.HOME,
      env: { ...env, TEST_TTY: '1' },
      timeout: 3000,
    }),
  );
  const exit = once(agent, 'exit');
  await once(agent.stderr, 'data');
  const result = await install('y\n');
  assert.equal(result.status, 0, result.stderr);
  agent.stdin.end('y\n');
  await exit;
  assert.equal(agent.exitCode, 1);
  assert.equal(existsSync(plist), false);
  assert.equal(existsSync(file), true);
});

macTest('Ctrl+C during readiness unloads the job without ever enabling it at boot', async () => {
  await using scope = new AsyncDisposableStack();
  const { env, file, plist, admin, run } = systemInstall(scope);
  const debug = scope.use(createServer());
  await once(debug.listen(debugPath(env.HOME, true)), 'listening');
  const child = scope.use(
    spawn(SERVICE_SCRIPT, ['install', '--port', '443', '--forward-to', 'https://local.test'], {
      cwd: env.HOME,
      env: { ...env, TEST_TTY: '1' },
      timeout: 3000,
    }),
  );
  const exit = once(child, 'exit');
  const stderr = text(child.stderr);
  const request = once(debug, 'request');
  child.stdin.end('y\n');
  await request;
  const published = existsSync(file);
  const agentArgs = ['install', '--port', '4318', '--forward-to', 'http://127.0.0.1:14318'];
  const competing = [run(...agentArgs), run('restart'), run('uninstall')];
  child.kill('SIGINT');
  await exit;
  assert.equal(published, false);
  assert.equal(child.exitCode, 1);
  assert.match(await stderr, /cancelled/i);
  assert.match(readFileSync(admin, 'utf8'), /bootout system\//);
  for (const result of competing) {
    assert.equal(result.status, 1);
    assert.match(result.stderr, /in progress/i);
  }
  assert.equal(existsSync(file) || existsSync(plist), false);
  assert.equal(run(...agentArgs).status, 0);
});

macTest('a failed launch after bootstrap unloads the job before removing its registration', async () => {
  await using scope = new AsyncDisposableStack();
  const { env, install, file, plist, admin } = systemInstall(scope);
  env.DAEMON_PID = '';
  const result = await install('y\n');
  assert.equal(result.status, 1);
  assert.match(result.stderr, /did not confirm 443/);
  assert.doesNotMatch(result.stdout, /ready/);
  assert.match(readFileSync(admin, 'utf8'), /bootout system\/[^\n]+\n.*\/bin\/rm .*\.plist/);
  assert.equal(existsSync(file), false);
  assert.equal(existsSync(plist), false);
});

macTest(
  'unload failure after failed publication identifies the live job but leaves no boot entry',
  async () => {
    await using scope = new AsyncDisposableStack();
    const { env, install, file, plist } = systemInstall(scope);
    const proxy = scope.use(startPreview(0, { service: { home: env.HOME, log() {} } }));
    await once(proxy, 'listening');
    env.PUBLISH_STATUS = '1';
    env.BOOTOUT_STATUS = '1';
    const result = await install('y\n');
    assert.equal(result.status, 1);
    assert.ok(result.stderr.includes('Cannot unload system/' + basename(file, '.plist')));
    assert.equal(existsSync(file) || existsSync(plist), false);
  },
);

macTest('a staging cleanup warning does not misreport a verified and published job as failed', async () => {
  await using scope = new AsyncDisposableStack();
  const { env, install, file, run } = systemInstall(scope);
  const proxy = scope.use(startPreview(0, { service: { home: env.HOME, log() {} } }));
  await once(proxy, 'listening');
  env.REMOVE_STATUS = '1';
  const result = await install('y\n');
  assert.equal(result.status, 0);
  assert.match(result.stderr, /Warning: .*temporary/);
  assert.match(result.stdout, /443.*debug/i);
  assert.ok(existsSync(file));
  env.REMOVE_STATUS = '0';
  assert.equal(run('uninstall').status, 0);
});

macTest('failed daemon bootstrap leaves no system file and no fallback agent', async () => {
  await using scope = new AsyncDisposableStack();
  const { env, install, file, plist, admin } = systemInstall(scope);
  env.BOOTSTRAP_STATUS = '5';
  const result = await install('y\n');
  assert.equal(result.status, 1);
  assert.match(result.stderr, /registration failed/i);
  assert.equal(existsSync(file), false);
  assert.equal(existsSync(plist), false);
  assert.doesNotMatch(readFileSync(admin, 'utf8'), /bootout/);
});
