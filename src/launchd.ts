import { execFileSync, spawnSync } from 'node:child_process';
import { lstatSync } from 'node:fs';
import { request } from 'node:http';
import { homedir } from 'node:os';
import { setTimeout as delay } from 'node:timers/promises';

import { ACTIVATED_BIND, ACTIVATED_HOSTS, SOCKET_NAME } from './activation.ts';
import { debugPath, PROXY_PID_HEADER } from './monitor.ts';
import { HTTPS_PORT, LISTEN_HOST } from './server.ts';

export const LABEL = 'local.otel-privacy-proxy';
const DAEMON = `${LABEL}.https.${process.getuid?.()}`;
const DAEMON_JOB = `system/${DAEMON}`;
const DIRECTORY = '/Library/LaunchDaemons';
const DAEMON_PLIST = `${DIRECTORY}/${DAEMON}.plist`;
export const JOB_DEFAULTS = {
  RunAtLoad: true,
  KeepAlive: { SuccessfulExit: false },
  ThrottleInterval: 30,
  Umask: 0o077,
};
const LAUNCHCTL = '/bin/launchctl';
const PLUTIL = '/usr/bin/plutil';

export class ServiceError extends Error {}

export function daemonInstalled() {
  const info = lstatSync(DAEMON_PLIST, { throwIfNoEntry: false });
  if (!info) return false;
  if (!info.isFile() || info.uid !== 0 || (info.mode & 0o022) !== 0) {
    throw new ServiceError('Unsafe LaunchDaemon registration; check ownership and permissions.');
  }
  return true;
}

function accountName() {
  const uid = process.getuid?.();
  if (!uid) throw new ServiceError('Use the login account, not sudo ./service.sh.');
  const name = execFileSync('/usr/bin/id', ['-un', String(uid)], { encoding: 'utf8' }).trim();
  if (!name || name === 'root') throw new ServiceError('Cannot identify the login account.');
  return name;
}

// Only fixed system tools run under sudo. Neither the checkout nor Bun ever runs as root.
function admin(command: string, args: string[], input?: Buffer) {
  const result = spawnSync('/usr/bin/sudo', ['--', command, ...args], {
    env: { PATH: '/usr/bin:/bin:/usr/sbin:/sbin' },
    stdio: [input ? 'pipe' : 'ignore', input ? 'ignore' : 'pipe', 'inherit'],
    encoding: 'utf8',
    input,
  });
  if (result.status !== 0 && !(args[0] === 'bootout' && result.status === 113)) {
    throw new ServiceError(
      'LaunchDaemon operation failed. Check administrator authorization and service logs.',
    );
  }
  return result.stdout;
}

// Outside LaunchDaemons: an interrupted bootstrap must never enable a job at boot.
function stageDirectory() {
  const prefix = `/Library/.${DAEMON}.`;
  const dir = admin('/usr/bin/mktemp', ['-d', prefix + 'XXXXXXXX']).trim();
  if (!dir.startsWith(prefix) || !/^[a-zA-Z0-9]{8}$/.test(dir.slice(prefix.length))) {
    throw new ServiceError('Invalid LaunchDaemon staging path.');
  }
  const info = lstatSync(dir);
  if (!info.isDirectory() || info.uid !== 0 || info.mode & 0o077) {
    throw new ServiceError('Unsafe LaunchDaemon staging directory.');
  }
  return dir;
}

export function jobInfo(agent?: string) {
  const result = spawnSync(agent ? 'launchctl' : LAUNCHCTL, ['print', agent ?? DAEMON_JOB], {
    encoding: 'utf8',
    timeout: 2000,
  });
  if (result.status !== 0) return undefined;
  // Never print the full launch environment or collector URL.
  return result.stdout.split('\n').filter((line) => /^\s*(state|pid|last exit code) = /.test(line));
}

function debugReady(pid: string, cancelled: AbortSignal) {
  const socketPath = debugPath(homedir());
  return new Promise<boolean>((resolve) => {
    const req = request(
      {
        socketPath,
        path: '/',
        method: 'HEAD',
        agent: false,
        signal: AbortSignal.any([cancelled, AbortSignal.timeout(500)]),
      },
      (response) => {
        response.resume();
        resolve(response.statusCode === 204 && response.headers[PROXY_PID_HEADER] === pid);
      },
    );
    req.once('error', () => resolve(false));
    req.end();
  });
}

async function waitForDaemon(cancelled: AbortSignal) {
  const deadline = performance.now() + 8000;
  while (performance.now() < deadline) {
    cancelled.throwIfAborted();
    const lines = jobInfo() ?? [];
    const pid = lines.join('\n').match(/^\s*pid = (\d+)\s*$/m)?.[1];
    if (!pid && lines.some((line) => /last exit code = [1-9]/.test(line))) break;
    try {
      // oxlint-disable-next-line no-await-in-loop -- The private listener can appear after launchd assigns a PID.
      if (pid && (await debugReady(pid, cancelled))) return;
    } catch {
      // The private socket directory may not exist on the first attempt.
    }
    // oxlint-disable-next-line no-await-in-loop -- Retry only while the job is starting.
    await delay(100);
  }
  throw new ServiceError(
    `LaunchDaemon did not confirm ${HTTPS_PORT} and debug readiness. Check ./service.sh logs.`,
  );
}

async function bootstrapDaemon(staging: string, cancelled: AbortSignal) {
  try {
    admin(LAUNCHCTL, ['bootstrap', 'system', staging]);
  } catch {
    throw new ServiceError(
      `LaunchDaemon registration failed. Check port ${HTTPS_PORT} and administrator authorization.`,
    );
  }
  try {
    await waitForDaemon(cancelled);
    cancelled.throwIfAborted();
    // Atomic, no replacement. Only this link makes the verified job persistent.
    admin('/bin/ln', ['-h', staging, DAEMON_PLIST]);
  } catch (error) {
    try {
      admin(LAUNCHCTL, ['bootout', DAEMON_JOB]);
    } catch {
      throw new ServiceError(
        `Installation failed. Cannot unload ${DAEMON_JOB}; ask an administrator to stop it.`,
      );
    }
    throw error;
  }
}

export async function installDaemon(program: string[]) {
  const xml = execFileSync(PLUTIL, ['-convert', 'xml1', '-o', '-', '--', '-'], {
    input: JSON.stringify({
      ...JOB_DEFAULTS,
      Label: DAEMON,
      ProgramArguments: program,
      UserName: accountName(),
      EnvironmentVariables: { HOME: homedir(), BUN_TELEMETRY_DISABLE: '1' },
      Sockets: {
        [SOCKET_NAME]: ACTIVATED_HOSTS.map((address) => ({
          SockFamily: address === LISTEN_HOST ? 'IPv4' : 'IPv6',
          SockType: 'stream',
          SockNodeName: address,
          SockServiceName: HTTPS_PORT,
        })),
      },
    }),
    stdio: 'pipe',
  });
  const dir = stageDirectory();
  const staging = `${dir}/job.plist`;
  const cancellation = new AbortController();
  const cancel = () => cancellation.abort(new ServiceError('Installation cancelled.'));
  const signals = ['SIGINT', 'SIGTERM', 'SIGHUP'] as const;
  for (const signal of signals) process.on(signal, cancel);
  try {
    admin('/usr/bin/tee', [staging], xml);
    admin('/bin/chmod', ['600', staging]);
    await bootstrapDaemon(staging, cancellation.signal);
  } finally {
    try {
      admin('/bin/rm', ['-f', staging]);
      admin('/bin/rmdir', [dir]);
    } catch {
      console.error(`Warning: could not remove temporary LaunchDaemon files in ${dir}.`);
    }
    for (const signal of signals) process.off(signal, cancel);
  }
  console.log(`LaunchDaemon ready on ${ACTIVATED_BIND}. Live debug verified.`);
}

export function manageDaemon(command: 'restart' | 'uninstall') {
  const agent: unknown = JSON.parse(admin(PLUTIL, ['-convert', 'json', '-o', '-', '--', DAEMON_PLIST]));
  if (
    !agent ||
    typeof agent !== 'object' ||
    !('Label' in agent) ||
    agent.Label !== DAEMON ||
    !('UserName' in agent) ||
    agent.UserName !== accountName() ||
    !('ProgramArguments' in agent) ||
    !Array.isArray(agent.ProgramArguments) ||
    agent.ProgramArguments[2] !== 'run-activated'
  ) {
    throw new ServiceError('Unrecognized LaunchDaemon; refusing to modify it.');
  }
  if (command === 'restart') {
    admin(LAUNCHCTL, ['kickstart', '-k', DAEMON_JOB]);
    return;
  }
  admin(LAUNCHCTL, ['bootout', DAEMON_JOB]);
  admin('/bin/rm', [DAEMON_PLIST]);
  console.log('Proxy LaunchDaemon removed.');
}
