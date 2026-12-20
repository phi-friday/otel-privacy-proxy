import { execFile, execFileSync, spawnSync } from 'node:child_process';
import { once } from 'node:events';
import {
  closeSync,
  constants as flags,
  linkSync,
  lstatSync,
  mkdirSync,
  mkdtempDisposableSync,
  openSync,
  unlinkSync,
  writeFileSync,
} from 'node:fs';
import { get } from 'node:http';
import { createServer } from 'node:net';
import { constants, homedir } from 'node:os';
import { dirname, isAbsolute, join } from 'node:path';
import { createInterface } from 'node:readline/promises';
import { parseArgs } from 'node:util';

import { ACTIVATED_BIND, ACTIVATED_HOSTS, serveActivated } from './activation.ts';
import { AliasKeyError } from './aliases.ts';
import {
  daemonInstalled,
  installDaemon,
  JOB_DEFAULTS,
  jobInfo,
  LABEL,
  manageDaemon,
  ServiceError,
} from './launchd.ts';
import { debugPath, HEADER_STREAM, SIGNALS } from './monitor.ts';
import {
  cliOptions,
  collectorUrl,
  createProxy,
  hasLoginHome,
  HTTPS_PORT,
  HttpsConfigError,
  isSelfTarget,
  LISTEN_HOST,
  LISTEN_PORTS,
  loadLocalTls,
  parseProxyArgs,
  startPreview,
} from './server.ts';

const HOME = homedir();
const LOG = '/usr/bin/log';
const UID = process.getuid?.();
const DOMAIN = `gui/${UID}`;
const PLIST = join(HOME, 'Library', 'LaunchAgents', LABEL + '.plist');
const JOB = `${DOMAIN}/${LABEL}`;

function listenFailure(port: number, error: unknown, host = LISTEN_HOST) {
  const prefix = `Cannot listen on ${host.includes(':') ? '[' + host + ']' : host}:${port}`;
  const code = error instanceof Error && 'code' in error ? error.code : undefined;
  switch (code) {
    case 'EACCES':
    case 'EPERM':
      return {
        permissionDenied: true,
        message: `${prefix} (${code}): permission denied. Choose a permitted port for both client and proxy.`,
      };
    case 'EADDRINUSE':
      return {
        permissionDenied: false,
        message: `${prefix} (${code}): port already in use. Stop the other listener or select another port.`,
      };
    default:
      // Unified Logging is public: only expose known system codes, not arbitrary error text.
      const reason = typeof code === 'string' && Object.hasOwn(constants.errno, code) ? code : 'UNKNOWN';
      return {
        permissionDenied: false,
        message: `${prefix} (${reason}). Check the local network configuration.`,
      };
  }
}

async function probePort(port: number, host = LISTEN_HOST) {
  // A TCP probe can test permission and occupancy without handling OTLP or contacting the collector.
  try {
    await using probe = createServer((socket) => socket.destroy());
    await once(probe.listen(port, host), 'listening');
    return undefined;
  } catch (error) {
    return listenFailure(port, error, host);
  }
}

async function run(args: string[], activated: boolean) {
  let emitting = 0;
  // Only sanitized events reach --public. Drop on overload instead of queueing work on the forwarding path.
  function log(message: string) {
    if (emitting >= 4) return;
    const level = message.startsWith('[ERROR]') ? 'error' : 'default';
    emitting++;
    try {
      execFile(
        LOG,
        ['emit', '--subsystem', LABEL, '--type', level, '--public', message],
        { timeout: 3000 },
        () => {
          emitting--;
        },
      );
    } catch {
      emitting--;
    }
  }

  try {
    // The plist holds the resolved TLS configuration. Never rediscover certificates at login.
    // Existing IPv4-only plists must remain restartable. New jobs require both descriptors.
    const dualStack = activated && args[0] === '--dual-stack';
    const { port, ...options } = parseProxyArgs(dualStack ? args.slice(1) : args);
    if (!options.forwardTo || options.logPreview) throw new TypeError();
    const service = { home: HOME, log };
    if (activated) {
      if (port !== HTTPS_PORT || !options.domain || !options.cert || !options.key || !UID)
        throw new TypeError();
      const { proxy, stop } = await serveActivated(port, { ...options, service }, dualStack);
      proxy.once('error', () => {
        log('[ERROR] Activated listener failed');
        process.exitCode = 1;
        stop();
      });
      return;
    }
    const server = startPreview(port, { ...options, service });
    async function reportFailure(error: NodeJS.ErrnoException) {
      process.exitCode = 1;
      // Bun HTTP(S) reports EADDRINUSE with errno 0 even for a denied bind. TCP preserves errno.
      const ambiguous = error.code === 'EADDRINUSE' && error.errno === 0;
      const issue = ambiguous ? await probePort(port) : undefined;
      log(`[ERROR] ${(issue ?? listenFailure(port, error)).message}`);
    }
    server.on('error', (error) => void reportFailure(error));
    process.once('SIGTERM', () => server.close());
  } catch (error) {
    log(
      error instanceof AliasKeyError
        ? `[ERROR] ${error.message}`
        : activated && !(error instanceof HttpsConfigError)
          ? '[ERROR] Cannot start proxy with the launchd socket'
          : '[ERROR] Cannot start proxy; check configuration and certificates',
    );
    process.exitCode = 1;
  }
}

function absolute(path: string) {
  // Keep symlinks followed by '..' intact, as the certificate issuer does.
  return isAbsolute(path) ? path : process.cwd() + '/' + path;
}

async function installOptions(args: string[]) {
  const { portSpecified, ...options } = cliOptions(args);
  if (options.logPreview) throw new TypeError();
  if (!process.stdin.isTTY) return { ...options, activated: false };

  const terminal = createInterface({ input: process.stdin });
  const lines = terminal[Symbol.asyncIterator]();
  async function ask(prompt: string) {
    process.stderr.write(prompt);
    const line = await lines.next();
    if (line.done) throw new ServiceError('Installation cancelled.');
    return line.value.trim();
  }
  try {
    options.forwardTo ??= await ask('OTLP collector base URL: ');
    const url = collectorUrl(options.forwardTo);
    // Never echo credentials, query parameters or collector paths.
    process.stderr.write(`Forward to: ${url.origin}${url.pathname === '/' ? '' : '/…'}\n`);
    if (!portSpecified) {
      const target = url.port || (url.protocol === 'https:' ? String(HTTPS_PORT) : '80');
      const suggestion = LISTEN_PORTS.includes(target) && !isSelfTarget(url, Number(target)) ? target : '';
      const choices = LISTEN_PORTS.join(' or ');
      const answer = await ask(`Local port (${choices})${suggestion ? ` [${suggestion}]` : ''}: `);
      const selected = answer || suggestion;
      if (!LISTEN_PORTS.includes(selected)) throw new ServiceError(`Choose a local port: ${choices}.`);
      options.port = Number(selected);
    }
    const hostname = loadLocalTls(options)?.hostname;
    const issue = hostname && options.port === HTTPS_PORT ? await probePort(options.port) : undefined;
    if (issue && !issue.permissionDenied) throw new ServiceError(issue.message);
    const activated = issue?.permissionDenied ?? false;
    if (isSelfTarget(url, options.port, activated ? ACTIVATED_HOSTS : undefined)) {
      throw new ServiceError('The collector points back to the proxy. Choose a different local port.');
    }
    if (activated) {
      const ipv6 = await probePort(options.port, ACTIVATED_HOSTS[1]);
      if (ipv6 && !ipv6.permissionDenied) throw new ServiceError(ipv6.message);
    }
    const bind = activated ? ACTIVATED_BIND : `${LISTEN_HOST}:${options.port}`;
    process.stderr.write(`Local bind: ${bind}\n`);
    process.stderr.write(
      hostname
        ? `Client endpoint: https://${hostname}:${options.port} (TLS certificate and key checked)\n`
        : `Client endpoint: http://${bind} (no TLS certificate)\n`,
    );
    const confirmation = activated
      ? `Port ${HTTPS_PORT} requires macOS socket activation. Install a system LaunchDaemon running as your account (sudo required)? [y/N] `
      : 'Install this LaunchAgent? [y/N] ';
    if (/^y(es)?$/i.test(await ask(confirmation))) return { ...options, activated };
    return undefined;
  } finally {
    terminal.close();
  }
}

// Darwin's O_EXLOCK is not exposed by Bun. Keep the inode stable: close (or exit) releases the lock.
const O_EXLOCK = 0x20;
function lockRegistration(scope: DisposableStack) {
  try {
    const fd = openSync(
      join(HOME, `.${LABEL}.lock`),
      flags.O_CREAT | flags.O_RDWR | flags.O_NOFOLLOW | flags.O_NONBLOCK | O_EXLOCK,
      0o600,
    );
    scope.defer(() => closeSync(fd));
  } catch (error) {
    if (error instanceof Error && 'code' in error && error.code === 'EAGAIN') {
      throw new ServiceError('Another service change is in progress. Retry when it finishes.');
    }
    throw new ServiceError('Cannot lock service settings. Check home directory permissions.');
  }
}

function ensureUnregistered() {
  if (daemonInstalled() || lstatSync(PLIST, { throwIfNoEntry: false })) {
    throw new ServiceError('Proxy already registered. Uninstall it before changing settings.');
  }
}

async function install(args: string[]) {
  if (!UID) throw new ServiceError('Run install as the login user, not with sudo.');
  ensureUnregistered();
  const settings = await installOptions(args);
  if (!settings) return;
  using scope = new DisposableStack();
  lockRegistration(scope);
  ensureUnregistered();
  const { port, activated, ...options } = settings;
  if (!options.forwardTo) throw new TypeError();
  createProxy(port, options);
  if (!activated) {
    const issue = await probePort(port);
    if (issue) throw new ServiceError(issue.message);
  }
  const help = spawnSync(LOG, ['help', 'emit'], { encoding: 'utf8' });
  if (help.error || !`${help.stdout}${help.stderr}`.includes('--public')) {
    throw new ServiceError('This Mac must support /usr/bin/log emit --public.');
  }
  const program = [
    process.execPath,
    import.meta.filename,
    ...(activated ? ['run-activated', '--dual-stack'] : ['run']),
    '--port',
    String(port),
    '--forward-to',
    options.forwardTo,
  ];
  if (options.domain && options.cert && options.key) {
    program.push(
      '--domain',
      options.domain,
      '--cert',
      absolute(options.cert),
      '--key',
      absolute(options.key),
    );
  }
  if (activated) {
    await installDaemon(program);
    return;
  }
  const agent = { ...JOB_DEFAULTS, Label: LABEL, ProgramArguments: program };
  const xml = execFileSync('plutil', ['-convert', 'xml1', '-o', '-', '--', '-'], {
    input: JSON.stringify(agent),
    stdio: 'pipe',
  });
  mkdirSync(dirname(PLIST), { recursive: true, mode: 0o700 });
  // link publishes a complete file atomically and cannot replace an existing registration.
  const staging = mkdtempDisposableSync(join(dirname(PLIST), `.${LABEL}-`));
  try {
    const file = join(staging.path, 'agent.plist');
    writeFileSync(file, xml, { mode: 0o600, flag: 'wx' });
    linkSync(file, PLIST);
  } finally {
    staging.remove();
  }
  const result = spawnSync('launchctl', ['bootstrap', DOMAIN, PLIST], { stdio: 'inherit' });
  if (result.status !== 0) {
    unlinkSync(PLIST);
    throw new ServiceError('LaunchAgent registration failed.');
  }
  console.log(
    `LaunchAgent registered. Listening not confirmed. Check ./service.sh status and ./service.sh logs for a new "Proxy started port=${port}".`,
  );
}

function uninstall() {
  const info = lstatSync(PLIST, { throwIfNoEntry: false });
  if (!info?.isFile() || info.uid !== UID) {
    throw new ServiceError('No user-owned proxy LaunchAgent found.');
  }
  const agent: unknown = JSON.parse(
    execFileSync('plutil', ['-convert', 'json', '-o', '-', PLIST], { encoding: 'utf8' }),
  );
  if (
    typeof agent !== 'object' ||
    !agent ||
    !('Label' in agent) ||
    agent.Label !== LABEL ||
    !('ProgramArguments' in agent) ||
    !Array.isArray(agent.ProgramArguments) ||
    agent.ProgramArguments[2] !== 'run'
  ) {
    throw new ServiceError('Unrecognized LaunchAgent; not removing it.');
  }
  const result = spawnSync('launchctl', ['bootout', JOB], { stdio: 'inherit' });
  // launchctl error 113: the job was already unloaded.
  if (result.status !== 0 && result.status !== 113) throw new ServiceError('Cannot unload LaunchAgent.');
  unlinkSync(PLIST);
  console.log('Proxy LaunchAgent removed.');
}

function status() {
  const daemon = daemonInstalled();
  const lines = jobInfo(daemon ? undefined : JOB);
  if (!lines) throw new ServiceError(`Proxy ${daemon ? 'LaunchDaemon' : 'LaunchAgent'} not loaded.`);
  if (daemon) console.log(`LaunchDaemon (HTTPS ${HTTPS_PORT})`);
  for (const line of lines) console.log(line.trim());
}

function disconnected() {
  console.error('Live debug unavailable. Check ./service.sh status and ./service.sh logs.');
  process.exitCode = 1;
}

function debug(args: string[]) {
  const { values } = parseArgs({
    args,
    options: {
      headers: { type: 'boolean' },
      logs: { type: 'boolean' },
      metrics: { type: 'boolean' },
      traces: { type: 'boolean' },
      count: { type: 'string' },
    },
  });
  const filters = SIGNALS.filter((name) => values[name]);
  const count = values.count;
  if (
    filters.length > 1 ||
    (count !== undefined && (!/^[1-9]\d*$/.test(count) || !Number.isSafeInteger(Number(count))))
  ) {
    throw new TypeError();
  }
  const path =
    (values.headers ? HEADER_STREAM.path : '') + '/' + (filters[0] ?? '') + (count ? '?count=' + count : '');
  try {
    const req = get({ socketPath: debugPath(HOME), path, agent: false }, (response) => {
      // Never fall back to the payload stream on an older service.
      if (
        values.headers &&
        (response.statusCode !== 200 || response.headers['content-type'] !== HEADER_STREAM.type)
      ) {
        response.destroy();
        console.error(
          'Header diagnostics unavailable. Check the running service version. No payload displayed.',
        );
        process.exitCode = 1;
        return;
      }
      if (response.statusCode !== 200) {
        response.destroy();
        return disconnected();
      }
      console.error(
        values.headers
          ? 'Live header diagnostics connected. Includes collector IP, no bodies or header values. Ctrl+C to disconnect.'
          : 'Live debug connected. Masked JSON may contain identifiers. Ctrl+C to disconnect.',
      );
      response.on('error', disconnected);
      response.pipe(process.stdout);
    });
    req.once('error', disconnected);
    process.stdout.once('error', () => req.destroy());
  } catch {
    disconnected();
  }
}

if (import.meta.main) {
  const [command, ...args] = process.argv.slice(2);
  try {
    if (command === 'debug') debug(args);
    else if (process.platform !== 'darwin') throw new ServiceError('LaunchAgent management requires macOS.');
    else if (!hasLoginHome(HOME))
      throw new ServiceError('Use the login account’s HOME for LaunchAgent management.');
    else if (command === 'run' || command === 'run-activated') await run(args, command === 'run-activated');
    else if (command === 'install') await install(args);
    else if (command === 'logs' && (!args.length || (args.length === 1 && args[0] === '-f'))) {
      const mode = args.length ? ['stream'] : ['show', '--last', '15m'];
      const result = spawnSync(
        LOG,
        [...mode, '--style', 'compact', '--predicate', `subsystem == "${LABEL}"`],
        { stdio: 'inherit' },
      );
      process.exitCode = result.status ?? 1;
    } else if (args.length) throw new TypeError();
    else if (command === 'status') status();
    else if (command === 'restart' || command === 'uninstall') {
      using scope = new DisposableStack();
      lockRegistration(scope);
      if (daemonInstalled()) manageDaemon(command);
      else if (command === 'uninstall') uninstall();
      else
        process.exitCode = spawnSync('launchctl', ['kickstart', '-k', JOB], { stdio: 'inherit' }).status ?? 1;
    } else throw new TypeError();
  } catch (error) {
    if (
      error instanceof ServiceError ||
      error instanceof HttpsConfigError ||
      error instanceof AliasKeyError
    ) {
      console.error(error.message);
      process.exitCode = 1;
    } else if (error instanceof Error && 'code' in error && error.code === 'EEXIST') {
      console.error('LaunchAgent already exists; not replacing it.');
      process.exitCode = 1;
    } else {
      console.error(
        'Usage: ./service.sh install --forward-to URL [--port 443|4318] [--domain NAME] [--cert FILE --key FILE]\n' +
          '       ./service.sh status | restart | logs [-f] | uninstall\n' +
          '       ./service.sh debug [--headers] [--logs | --metrics | --traces] [--count N]',
      );
      process.exitCode = 2;
    }
  }
}
