import { expect, test } from 'bun:test'; // noqa: MNT104 -- Bun discovers tests without exports.
import assert from 'node:assert/strict';
import {
  chmodSync,
  lstatSync,
  mkdirSync,
  mkdtempDisposableSync,
  readdirSync,
  renameSync,
  symlinkSync,
  writeFileSync,
} from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

import { AliasKeyError, createAlias } from './aliases.ts';
import { TEST_SCRIPTS } from './fixtures.ts';

function assertUnsafeAliasKey(home: string) {
  assert.throws(
    () => createAlias(home),
    (error: unknown) => {
      assert.ok(error instanceof AliasKeyError);
      assert.ok(error.message.length > 0);
      assert.ok(!error.message.includes(home));
      assert.equal(error.cause, undefined);
      return true;
    },
  );
}

test('aliases separate names and kinds using the stored key', () => {
  using home = mkdtempDisposableSync(join(tmpdir(), 'otel-alias-'));
  const directory = join(home.path, '.config', 'otel-privacy-proxy');
  const key = join(directory, 'alias.key');
  mkdirSync(directory, { recursive: true, mode: 0o700 });
  writeFileSync(key, Buffer.alloc(32), { mode: 0o400 });

  const alias = createAlias(home.path);
  expect(alias('tool', 'Read')).toBe('tool_813f3f807de9a628bc50d6c63bc63a2f');
  expect(alias('service', 'Read')).toBe('service_2309ff47a013753582dd4bdbfabe53a2');
  expect(alias('tool', 'Write')).toBe('tool_afd548d716721800233c3374a0a4e4a8');
  expect(lstatSync(key).mode & 0o7777).toBe(0o400);
});

test.each(['symlink', 'directory', 'group-readable file', '31-byte file', '33-byte file'])(
  'rejects an alias key that is a %s without leaking its path',
  (kind) => {
    using home = mkdtempDisposableSync(join(tmpdir(), 'otel-alias-'));
    const directory = join(home.path, '.config', 'otel-privacy-proxy');
    const key = join(directory, 'alias.key');
    mkdirSync(directory, { recursive: true, mode: 0o700 });
    if (kind === 'symlink') {
      const target = join(home.path, 'target');
      writeFileSync(target, Buffer.alloc(32), { mode: 0o600 });
      symlinkSync(target, key);
    } else if (kind === 'directory') {
      mkdirSync(key, { mode: 0o700 });
    } else {
      const length = kind === '31-byte file' ? 31 : kind === '33-byte file' ? 33 : 32;
      writeFileSync(key, Buffer.alloc(length), { mode: 0o600 });
      if (kind === 'group-readable file') chmodSync(key, 0o640);
    }

    assertUnsafeAliasKey(home.path);
  },
);

test.each(['symlinked home', 'symlinked .config', 'symlinked app directory', 'writable app directory'])(
  'rejects a %s before using its key',
  (kind) => {
    using scope = mkdtempDisposableSync(join(tmpdir(), 'otel-alias-'));
    const home = join(scope.path, 'home');
    const config = join(home, '.config');
    const app = join(config, 'otel-privacy-proxy');
    const target = join(scope.path, 'target');
    const directory = kind === 'symlinked home' ? home : kind === 'symlinked .config' ? config : app;
    if (kind === 'writable app directory') {
      mkdirSync(directory, { recursive: true, mode: 0o700 });
      chmodSync(directory, 0o770);
    } else {
      mkdirSync(join(directory, '..'), { recursive: true, mode: 0o700 });
      mkdirSync(target, { mode: 0o700 });
      symlinkSync(target, directory);
    }
    mkdirSync(app, { recursive: true, mode: 0o700 });
    writeFileSync(join(app, 'alias.key'), Buffer.alloc(32), { mode: 0o600 });

    assertUnsafeAliasKey(home);
  },
);

test('rejects parent traversal in the home path before creating key storage', () => {
  using scope = mkdtempDisposableSync(join(tmpdir(), 'otel-alias-'));
  const home = join(scope.path, 'home');
  const target = join(scope.path, 'target', 'nested');
  mkdirSync(home, { mode: 0o700 });
  mkdirSync(target, { recursive: true, mode: 0o700 });
  symlinkSync(target, join(home, 'jump'));

  assertUnsafeAliasKey(`${home}/jump/..`);
  expect(readdirSync(home)).toEqual(['jump']);
});

test('rejects a symlinked home with a trailing slash before creating key storage', () => {
  using scope = mkdtempDisposableSync(join(tmpdir(), 'otel-alias-'));
  const home = join(scope.path, 'home');
  const target = join(scope.path, 'target');
  mkdirSync(target, { mode: 0o700 });
  symlinkSync(target, home);

  assertUnsafeAliasKey(`${home}/`);
  expect(readdirSync(target)).toEqual([]);
});

test('concurrent first starts and a restart share one private key', async () => {
  using home = mkdtempDisposableSync(join(tmpdir(), 'otel-alias-'));
  const start = String(Date.now() + 150);
  const script = join(TEST_SCRIPTS, 'aliases', 'concurrent.ts');
  const attempts = Array.from({ length: 6 }, () =>
    Bun.spawn([process.execPath, script, home.path, start], {
      env: { HOME: home.path, XDG_CONFIG_HOME: join(home.path, 'xdg') },
      stdout: 'pipe',
      stderr: 'ignore',
    }),
  );
  const results = await Promise.all(
    attempts.map((child) => Promise.all([child.exited, new Response(child.stdout).text()])),
  );
  expect(results.map(([code]) => code)).toEqual([0, 0, 0, 0, 0, 0]);
  const directory = join(home.path, '.config', 'otel-privacy-proxy');
  expect(readdirSync(directory)).toEqual(['alias.key']);
  const key = lstatSync(join(directory, 'alias.key'));
  expect(key.isFile()).toBe(true);
  expect(key.mode & 0o777).toBe(0o600);
  assert.equal(key.uid, process.getuid?.());
  expect(key.size).toBe(32);
  const restarted = createAlias(home.path)('tool', 'Read');
  expect(restarted).toMatch(/^tool_[a-f0-9]{32}$/);
  for (const [, alias] of results) expect(alias.trim()).toBe(restarted);
});

test('first start under a restrictive umask publishes a usable 0600 key', () => {
  using home = mkdtempDisposableSync(join(tmpdir(), 'otel-alias-'));
  const directory = join(home.path, '.config', 'otel-privacy-proxy');
  mkdirSync(directory, { recursive: true, mode: 0o700 });
  const script = join(TEST_SCRIPTS, 'aliases', 'umask.ts');
  const child = Bun.spawnSync([process.execPath, script, home.path], {
    env: { HOME: home.path, XDG_CONFIG_HOME: join(home.path, 'xdg') },
  });

  const entries = readdirSync(directory, { withFileTypes: true });
  // Let the disposable fixture clean up even if the child left an unreadable staging directory.
  for (const entry of entries) {
    if (entry.isDirectory()) chmodSync(join(directory, entry.name), 0o700);
  }
  const key = lstatSync(join(directory, 'alias.key'));
  expect(key.mode & 0o7777).toBe(0o600);
  assert.equal(child.exitCode, 0, child.stderr.toString());
  expect(entries.map((entry) => entry.name)).toEqual(['alias.key']);
  expect(child.stdout.toString().trim()).toBe(createAlias(home.path)('tool', 'Read'));
});

test('rotating the installation key changes aliases on restart', () => {
  using home = mkdtempDisposableSync(join(tmpdir(), 'otel-alias-'));
  const original = createAlias(home.path);
  const before = original('tool', 'Read');
  renameSync(join(home.path, '.config', 'otel-privacy-proxy', 'alias.key'), join(home.path, 'retired.key'));

  const after = createAlias(home.path)('tool', 'Read');
  expect(after).not.toBe(before);
  expect(createAlias(home.path)('tool', 'Read')).toBe(after);
  expect(original('tool', 'Read')).toBe(before);
});
