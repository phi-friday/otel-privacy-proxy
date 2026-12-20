import { randomUUID } from 'node:crypto';
import { linkSync, mkdirSync, mkdtempDisposableSync, mkdtempSync, writeFileSync } from 'node:fs';
import { get, type IncomingMessage } from 'node:http';
import { homedir, tmpdir } from 'node:os';
import { join } from 'node:path';
import { createInterface } from 'node:readline';

import { debugPath, SIGNALS, type Signal } from './monitor.ts';
import { isRecord, isTokenType, tokenValue } from './otlp.ts';

type Row = Record<string, unknown>;
const FILE_MARKER = 'OTLP_FIXTURE_FILE_73AE';
const toolFields = new Set([
  'tool_name',
  'tool_name_safe',
  'gen_ai.tool.name',
  'tool_input',
  'tool_output',
  'tool_result',
  'tool_parameters',
  'gen_ai.tool.call.arguments',
  'gen_ai.tool.call.result',
  'file_path',
  'file.path',
  'content',
  'error',
]);
const sizes = new Set(['duration_ms', 'tool_input_size_bytes', 'tool_result_size_bytes']);

function rows(parent: unknown, key: string): Row[] {
  if (!isRecord(parent)) return [];
  const list = parent[key];
  return Array.isArray(list) ? list.filter(isRecord) : [];
}

function* entries(data: unknown, resources: string, scopes: string, items: string) {
  for (const resource of rows(data, resources)) {
    for (const scope of rows(resource, scopes)) {
      for (const item of rows(scope, items)) yield { item, resource: resource.resource, scope: scope.scope };
    }
  }
}

function timestampDigits(key: string, value: unknown, context?: { source?: string }) {
  if (key.endsWith('TimeUnixNano') || key === 'timeUnixNano') {
    if (typeof value === 'number' && Number.isInteger(value))
      return context?.source ?? (Number.isSafeInteger(value) ? String(value) : undefined);
  }
  return value;
}

function singleValue(attributes: Row[], key: string) {
  const matches = attributes.filter((a) => a.key === key);
  const value = matches[0]?.value;
  return matches.length === 1 && isRecord(value) && Object.keys(value).length === 1
    ? value.stringValue
    : undefined;
}

// Only accept the proxy's empty OTLP values. Never sanitize a leak into a passing sample.
function emptyToolValue(value: unknown) {
  if (isRecord(value) && Object.keys(value).length === 1) {
    const text = value.stringValue;
    if (text === '[REDACTED]' || text === '{}' || text === '[]') return { stringValue: text };
    if (value.bytesValue === '') return { bytesValue: '' };
    for (const field of ['arrayValue', 'kvlistValue']) {
      const list = value[field];
      if (
        isRecord(list) &&
        Object.keys(list).length === 1 &&
        Array.isArray(list.values) &&
        !list.values.length
      )
        return { [field]: { values: [] } };
    }
  }
  throw new Error('Unmasked tool content');
}

function measurement(key: string, value: Row) {
  const text = value.stringValue;
  if (key === 'success') {
    if (typeof value.boolValue === 'boolean') return { boolValue: value.boolValue };
    if (text === 'true' || text === 'false') return { stringValue: text };
  } else if (sizes.has(key)) {
    for (const field of ['stringValue', 'intValue', 'doubleValue']) {
      const n = value[field];
      if (typeof n === 'string' && field !== 'doubleValue' && /^(0|[1-9]\d{0,8})$/.test(n))
        return { [field]: n };
      if (
        typeof n === 'number' &&
        field !== 'stringValue' &&
        n >= 0 &&
        n < 1e9 &&
        (field === 'doubleValue' || Number.isInteger(n))
      )
        return { [field]: n };
    }
  }
  return undefined;
}

// A capture is scoped to one fresh CLI session. Original IDs exist only in this process.
export class ToolCapture {
  private readonly ids = new Map<string, number>();
  private epoch?: bigint;
  constructor(private readonly session: string) {}

  private sessionAttributes(row: Row) {
    const attrs = rows(row, 'attributes');
    if (singleValue(attrs, 'session.id') !== this.session) return undefined;
    if (JSON.stringify(row).includes(FILE_MARKER)) throw new Error('Unmasked tool content');
    return attrs;
  }

  private id(value: unknown, width: number) {
    if (typeof value !== 'string' || !value) return undefined;
    const index = this.ids.get(value) ?? this.ids.size + 1;
    this.ids.set(value, index);
    return index.toString(16).padStart(width, '0');
  }

  private time(value: unknown) {
    if (typeof value !== 'string' || !/^\d{16,20}$/.test(value)) return undefined;
    const stamp = BigInt(value);
    this.epoch ??= stamp;
    const offset = stamp - this.epoch;
    if (offset < -3_600_000_000_000n || offset > 3_600_000_000_000n) return undefined;
    return String(1_700_000_000_000_000_000n + offset);
  }

  private fields(attributes: Row[]) {
    const selected = [];
    for (const { key, value } of attributes) {
      if (typeof key !== 'string') continue;
      if (toolFields.has(key)) {
        selected.push({ key, value: emptyToolValue(value) });
      } else if (isRecord(value) && Object.keys(value).length === 1) {
        if (key === 'tool_use_id' || key === 'gen_ai.tool.call.id') {
          const id = this.id(value.stringValue, 4);
          if (id) selected.push({ key, value: { stringValue: 'call-' + id } });
        } else {
          const count = measurement(key, value);
          if (count) selected.push({ key, value: count });
        }
      }
    }
    return selected;
  }

  private tokens(data: unknown) {
    const metrics = [];
    for (const { item: metric, resource, scope } of entries(
      data,
      'resourceMetrics',
      'scopeMetrics',
      'metrics',
    )) {
      if (metric.name !== 'claude_code.token.usage' || !isRecord(metric.sum)) continue;
      const { aggregationTemporality, isMonotonic } = metric.sum;
      if ((aggregationTemporality !== 1 && aggregationTemporality !== 2) || typeof isMonotonic !== 'boolean')
        continue;
      const dataPoints = [];
      for (const point of rows(metric.sum, 'dataPoints')) {
        const attrs = this.sessionAttributes(point);
        if (!attrs) continue;
        const type = singleValue(attrs, 'type');
        if (!isTokenType(type)) continue;
        const count = tokenValue(point);
        if (count === undefined) continue;
        // Keep series distinct without exporting the original resource, scope or attribute labels.
        const dimensions = attrs.map((a) => JSON.stringify(a)).toSorted();
        const series = this.id(JSON.stringify([resource, scope, metric.unit, dimensions]), 4);
        dataPoints.push({
          ...('asInt' in point ? { asInt: String(count) } : { asDouble: count }),
          startTimeUnixNano: this.time(point.startTimeUnixNano),
          timeUnixNano: this.time(point.timeUnixNano),
          attributes: [
            { key: 'type', value: { stringValue: type } },
            { key: 'capture.series', value: { stringValue: 'series-' + series } },
          ],
        });
      }
      if (dataPoints.length)
        metrics.push({ name: metric.name, sum: { aggregationTemporality, isMonotonic, dataPoints } });
    }
    return metrics.length ? { resourceMetrics: [{ scopeMetrics: [{ metrics }] }] } : undefined;
  }

  private traces(data: unknown) {
    const spans = [];
    for (const { item: span } of entries(data, 'resourceSpans', 'scopeSpans', 'spans')) {
      const attrs = this.sessionAttributes(span);
      if (!attrs) continue;
      const name = span.name;
      if (
        name !== 'claude_code.tool' &&
        name !== 'claude_code.tool.execution' &&
        name !== 'claude_code.tool.blocked_on_user'
      )
        continue;
      const events = rows(span, 'events')
        .filter((e) => {
          if (e.name !== 'tool.output') return false;
          const tags = rows(e, 'attributes');
          return (
            !tags.some((a) => a.key === 'session.id') || singleValue(tags, 'session.id') === this.session
          );
        })
        .map((e) => ({
          name: 'tool.output',
          timeUnixNano: this.time(e.timeUnixNano),
          attributes: this.fields(rows(e, 'attributes')),
        }));
      const status = isRecord(span.status) ? span.status : {};
      const { code, message } = status;
      if (message !== undefined && message !== '[REDACTED]') throw new Error('Unmasked tool content');
      spans.push({
        name,
        traceId: this.id(span.traceId, 32),
        spanId: this.id(span.spanId, 16),
        parentSpanId: this.id(span.parentSpanId, 16),
        startTimeUnixNano: this.time(span.startTimeUnixNano),
        endTimeUnixNano: this.time(span.endTimeUnixNano),
        attributes: this.fields(attrs),
        events,
        status: code === 0 || code === 1 || code === 2 ? { code, message } : undefined,
      });
    }
    return spans.length ? { resourceSpans: [{ scopeSpans: [{ spans }] }] } : undefined;
  }

  select(signal: Signal, data: unknown) {
    if (signal === 'metrics') return this.tokens(data);
    if (signal === 'traces') return this.traces(data);
    const logRecords = [];
    for (const { item: log } of entries(data, 'resourceLogs', 'scopeLogs', 'logRecords')) {
      const attrs = this.sessionAttributes(log);
      if (!attrs) continue;
      const raw = log.eventName ?? singleValue(attrs, 'event.name');
      if (typeof raw !== 'string') continue;
      const event = raw.replace(/^claude_code\./, '');
      if (event !== 'tool_decision' && event !== 'tool_result') continue;
      const name = 'claude_code.' + event;
      let body;
      if (isRecord(log.body)) {
        const text = log.body.stringValue;
        if (text === event || text === name) body = { stringValue: text };
        else if (isRecord(log.body.kvlistValue)) {
          const values = rows(log.body.kvlistValue, 'values');
          if (
            values.some((a) => a.key === 'session.id') &&
            singleValue(values, 'session.id') !== this.session
          )
            continue;
          body = { kvlistValue: { values: this.fields(values) } };
        } else body = emptyToolValue(log.body);
      }
      logRecords.push({
        timeUnixNano: this.time(log.timeUnixNano),
        observedTimeUnixNano: this.time(log.observedTimeUnixNano),
        traceId: this.id(log.traceId, 32),
        spanId: this.id(log.spanId, 16),
        body,
        attributes: [{ key: 'event.name', value: { stringValue: event } }, ...this.fields(attrs)],
      });
    }
    return logRecords.length ? { resourceLogs: [{ scopeLogs: [{ logRecords }] }] } : undefined;
  }
}

class StorageError extends Error {}

function publish(dir: string, name: string, data: string) {
  try {
    using staging = mkdtempDisposableSync(join(dir, '.writing-'));
    const file = join(staging.path, 'sample');
    writeFileSync(file, data, { mode: 0o600, flag: 'wx' });
    linkSync(file, join(dir, name));
  } catch {
    throw new StorageError();
  }
}

// No CLI subprocess, network listener, or pre-mask hook. Only the existing private debug stream.
async function captureLive() {
  const deadline = performance.now() + 10 * 60_000;
  const socketPath = debugPath(homedir());
  const response = await new Promise<IncomingMessage>((resolve, reject) => {
    const request = get({ socketPath, path: '/?count=100', agent: false });
    const startup = setTimeout(() => request.destroy(new Error('Debug unavailable')), 5000);
    request.once('response', (res) => {
      clearTimeout(startup);
      resolve(res);
    });
    request.once('error', (error) => {
      clearTimeout(startup);
      reject(error);
    });
  });
  if (response.statusCode !== 200) {
    response.destroy();
    throw new Error('Debug unavailable');
  }
  const stream = createInterface({ input: response, crlfDelay: Infinity });
  let stopped = false;
  const stop = () => {
    stopped = true;
    stream.close();
  };
  const timer = setTimeout(stop, Math.max(0, deadline - performance.now()));
  process.once('SIGINT', stop);
  process.once('SIGTERM', stop);
  let saved = 0;
  try {
    const session = randomUUID();
    const capture = new ToolCapture(session);
    const dir = mkdtempSync(join(tmpdir(), 'otel-tool-'));
    mkdirSync(join(dir, 'probe'), { mode: 0o700 });
    writeFileSync(join(dir, 'probe', 'sample.txt'), `amber\nindigo\n${FILE_MARKER}\n`, {
      mode: 0o600,
      flag: 'wx',
    });
    console.log(`Ready: ${session} ${dir}`);
    let header: RegExpExecArray | null = null;
    for await (const line of stream) {
      if (!header) {
        header = /^\[DEBUG\] POST \/v1\/(\w+) → ([1-5]\d\d(?: interrupted)?|no response) \(\d+ms\)$/.exec(
          line,
        );
        if (!header) throw new Error('Invalid frame');
        continue;
      }
      const signal = SIGNALS.find((name) => name === header?.[1]);
      const status = header[2];
      header = null;
      if (!signal) throw new Error('Invalid signal');
      const data: unknown = JSON.parse(line, timestampDigits);
      const payload = capture.select(signal, data);
      if (!payload) continue;
      const name = `${String(++saved).padStart(3, '0')}-${signal}.json`;
      publish(dir, name, JSON.stringify({ source: 'masked-debug', signal, status, payload }, null, 2) + '\n');
      console.log(`Saved: ${signal} ${status}`);
    }
    if (!stopped && (header || !response.complete)) throw new Error('Truncated debug stream');
  } finally {
    clearTimeout(timer);
    process.off('SIGINT', stop);
    process.off('SIGTERM', stop);
    stream.close();
    response.destroy();
  }
  if (!saved) {
    console.error('No matching samples.');
    process.exitCode = 1;
  }
}

if (import.meta.main) {
  try {
    await captureLive();
  } catch (error) {
    // Never print raw parser errors, untrusted debug text or identifiers.
    console.error(
      error instanceof StorageError
        ? 'Capture stopped: cannot store sample. Check disk space and permissions.'
        : 'Capture stopped: check the debug connection and masking. No rejected frame was saved.',
    );
    process.exitCode = 1;
  }
}
