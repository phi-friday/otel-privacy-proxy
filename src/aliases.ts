import { createHmac, randomBytes } from 'node:crypto';
import {
  chmodSync,
  closeSync,
  constants,
  fstatSync,
  linkSync,
  lstatSync,
  mkdirSync,
  mkdtempDisposableSync,
  openSync,
  readFileSync,
  type Stats,
  writeFileSync,
} from 'node:fs';
import { dirname, isAbsolute, join, resolve, sep } from 'node:path';

const KEY_BYTES = 32;
const KEY_MODE = 0o600;

export class AliasKeyError extends Error {
  constructor() {
    super('Cannot safely load the installation alias key. Check the login HOME and key permissions.');
  }
}

function isAlreadyExists(error: unknown) {
  return error instanceof Error && 'code' in error && error.code === 'EEXIST';
}

function checkAliasDirectory(info: Stats, uid: number) {
  if (!info.isDirectory() || info.uid !== uid || (info.mode & 0o022) !== 0) throw new AliasKeyError();
}

function ensureAliasDirectory(path: string, uid: number) {
  let info = lstatSync(path, { throwIfNoEntry: false });
  if (!info) {
    try {
      mkdirSync(path, { mode: 0o700 });
    } catch (error) {
      if (!isAlreadyExists(error)) throw error;
    }
    info = lstatSync(path);
  }
  checkAliasDirectory(info, uid);
}

function publishAliasKey(path: string) {
  using staging = mkdtempDisposableSync(join(dirname(path), '.alias-'));
  // A restrictive umask can remove owner access needed to use and clean up staging.
  chmodSync(staging.path, 0o700);
  const file = join(staging.path, 'key');
  writeFileSync(file, randomBytes(KEY_BYTES), { mode: KEY_MODE, flag: 'wx' });
  chmodSync(file, KEY_MODE);
  // Publish only complete keys; a concurrent winner's key must never be replaced.
  try {
    linkSync(file, path);
  } catch (error) {
    if (!isAlreadyExists(error)) throw error;
  }
}

function readAliasKey(path: string, uid: number) {
  const fd = openSync(path, constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK);
  try {
    const info = fstatSync(fd);
    const mode = info.mode & 0o7777;
    if (
      !info.isFile() ||
      info.uid !== uid ||
      (mode !== KEY_MODE && mode !== 0o400) ||
      info.size !== KEY_BYTES
    ) {
      throw new AliasKeyError();
    }
    const key = readFileSync(fd);
    if (key.length !== KEY_BYTES) throw new AliasKeyError();
    return key;
  } finally {
    closeSync(fd);
  }
}

export function createAlias(home: string): (kind: string, value: string) => string {
  try {
    const uid = process.getuid?.();
    if (uid === undefined || !isAbsolute(home) || home.split(sep).includes('..')) throw new AliasKeyError();
    const homeDirectory = resolve(home);
    checkAliasDirectory(lstatSync(homeDirectory), uid);
    const config = join(homeDirectory, '.config');
    const directory = join(config, 'otel-privacy-proxy');
    ensureAliasDirectory(config, uid);
    ensureAliasDirectory(directory, uid);
    const path = join(directory, 'alias.key');
    if (!lstatSync(path, { throwIfNoEntry: false })) publishAliasKey(path);
    const key = readAliasKey(path, uid);
    return (kind, value) => {
      const digest = createHmac('sha256', key).update(`${kind}\0${value}`).digest('hex');
      return `${kind}_${digest.slice(0, 32)}`;
    };
  } catch {
    throw new AliasKeyError();
  }
}
