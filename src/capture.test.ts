import { test } from 'bun:test'; // noqa: MNT104 -- Bun discovers this test file without exports.
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { mkdtempDisposableSync, readFileSync, readdirSync, statSync } from 'node:fs';
import { join } from 'node:path';
import { createInterface } from 'node:readline';
import { text } from 'node:stream/consumers';

import { ToolCapture } from './capture.ts';
import { fetchLocal, origin, startCollector } from './fixtures.ts';
import { startPreview } from './server.ts';

test('capture CLI keeps only private, session-scoped masked exports even when the upstream rejects them', async () => {
  await using scope = new AsyncDisposableStack();
  const home = scope.use(mkdtempDisposableSync('/tmp/otel-watch-')).path;
  const { forwardTo } = await startCollector(scope, 403);
  const proxy = scope.use(startPreview(0, { forwardTo, service: { home, log() {} } }));
  const url = await origin(proxy);
  const child = scope.use(
    spawn(process.execPath, [join(import.meta.dirname, 'capture.ts')], {
      cwd: home,
      env: { HOME: home, TMPDIR: home, PATH: process.env.PATH, BUN_TELEMETRY_DISABLE: '1' },
      timeout: 3500,
    }),
  );
  const errors = text(child.stderr);
  const lines = createInterface({ input: child.stdout })[Symbol.asyncIterator]();
  const first = await lines.next();
  assert.equal(first.done, false, 'missing ready message');
  const ready = /^Ready: ([a-f0-9-]{36}) (.+)$/.exec(first.value);
  assert.ok(ready && ready[1] && ready[2]);
  const dir = ready[2];
  assert.equal(statSync(dir).mode & 0o777, 0o700);
  const res = await fetchLocal(url + '/v1/logs', {
    method: 'POST',
    headers: { 'content-type': 'application/json' },
    body: JSON.stringify(
      logs(
        toolLog(session, attr('tool_input', 'other-private-secret'), attr('duration_ms', '999')),
        toolLog(
          attr('session.id', ready[1]),
          attr('user.email', 'private@example.invalid'),
          attr('tool_input', '{"private-key":42}'),
          attr('duration_ms', '42'),
        ),
      ),
    ).replaceAll(JSON.stringify(start), start),
  });
  assert.equal(res.status, 403);
  await res.text();
  assert.equal((await lines.next()).value, 'Saved: logs 403');
  const exited = once(child, 'exit');
  child.kill('SIGINT');
  await exited;
  const files = readdirSync(dir).filter((f) => f.endsWith('.json'));
  assert.equal(files.length, 1);
  const file = join(dir, files[0] ?? '');
  assert.equal(statSync(file).mode & 0o777, 0o600);
  const saved = readFileSync(file, 'utf8');
  const sample: unknown = JSON.parse(saved);
  assert.ok(sample && typeof sample === 'object' && 'source' in sample && sample.source === 'masked-debug');
  assert.ok(saved.includes('"42"') && !saved.includes(ready[1]));
  assert.match(saved, /"timeUnixNano":\s*"1700000000000000000"/);
  assert.doesNotMatch(saved + (await errors), /private|999|@|other-/);
});

function attr(key: string, stringValue: string) {
  return { key, value: { stringValue } };
}

const session = attr('session.id', 'private-session');
const traceId = '1234567890abcdef1234567890abcdef';
const spanId = 'abcdabcdabcdabcd';
const start = '1899999999123456789';

function toolLog(...attributes: unknown[]) {
  return {
    body: { stringValue: 'claude_code.tool_result' },
    traceId,
    spanId,
    timeUnixNano: start,
    attributes: [attr('event.name', 'tool_result'), attr('tool_use_id', 'private-call'), ...attributes],
  };
}

function logs(...logRecords: unknown[]) {
  return { resourceLogs: [{ resource: { name: 'private-host' }, scopeLogs: [{ logRecords }] }] };
}

test('capture selects only this session, rebuilding tool attributes without identifiers or extra fields', () => {
  const capture = new ToolCapture('private-session');
  const foreign = toolLog(attr('session.id', 'private-other'), attr('tool_input', 'private-input'));
  assert.equal(capture.select('logs', logs(foreign, toolLog(), toolLog(session, session))), undefined);
  const result = capture.select(
    'logs',
    logs(
      foreign,
      toolLog(
        session,
        attr('user.email', 'private@example.invalid'),
        attr('private-key', 'private-value'),
        attr('tool_input', '{}'),
        attr('tool_name', '[REDACTED]'),
        attr('tool_result_size_bytes', '42'),
        attr('duration_ms', 'private-time'),
        attr('success', 'true'),
        { key: 'tool_input_size_bytes', value: { intValue: '11', extra: 'private-extra' } },
      ),
    ),
  );
  assert.ok(result);
  const json = JSON.stringify(result);
  assert.doesNotMatch(json, /private|@|1234567890abcdef|abcdabcd|1899999999/);
  assert.match(json, /"tool_input"/);
  assert.match(json, /"stringValue":"42"/);
  assert.match(json, /"stringValue":"true"/);
});

test('tool spans retain relative time, status and call linkage but not output content', () => {
  const capture = new ToolCapture('private-session');
  const calls = logs(toolLog(session));
  const log = JSON.stringify(capture.select('logs', calls));
  const selected = (content: string) =>
    capture.select('traces', {
      resourceSpans: [
        {
          scopeSpans: [
            {
              spans: [
                {
                  name: 'claude_code.tool',
                  traceId,
                  spanId,
                  startTimeUnixNano: start,
                  endTimeUnixNano: '1899999999123456810',
                  attributes: [session, attr('gen_ai.tool.call.id', 'private-call')],
                  status: { code: 2, message: '[REDACTED]' },
                  events: [{ name: 'tool.output', attributes: [attr('content', content)] }],
                },
                { name: 'private-span', attributes: [session] },
              ],
            },
          ],
        },
      ],
    });
  const trace = JSON.stringify(selected('[REDACTED]'));
  assert.doesNotMatch(trace, /private|abcdabcd|1899999999/);
  assert.match(trace, /1700000000000000021/);
  assert.match(trace, /"code":2/);
  assert.match(trace, /tool.output/);
  for (const pattern of [/"spanId":"[a-f0-9]+"/, /call-[a-f0-9]+/]) {
    const match = log.match(pattern);
    assert.ok(match && trace.includes(match[0]));
  }
  assert.throws(() => selected('private-content'), { message: 'Unmasked tool content' });
});

test('nested tool.output can inherit but cannot override the selected session', () => {
  const capture = new ToolCapture('private-session');
  const events = [[], [session], [session, session], [attr('session.id', 'other')]].map((tags, i) => ({
    name: 'tool.output',
    attributes: [...tags, attr('duration_ms', String(90 + i))],
  }));
  const spans = [{ name: 'claude_code.tool', attributes: [session], events }];
  const result = JSON.stringify(capture.select('traces', { resourceSpans: [{ scopeSpans: [{ spans }] }] }));
  assert.match(result, /"90"/);
  assert.match(result, /"91"/);
  assert.doesNotMatch(result, /"9[23]"/);
});

test('tool logs accept OTLP eventName and masked structured bodies, never arbitrary text', () => {
  const capture = new ToolCapture('private-session');
  const values = [attr('tool_input', '{}'), { key: 'duration_ms', value: { intValue: '7' } }];
  const event = { eventName: 'tool_result', attributes: [session], body: { kvlistValue: { values } } };
  const data = capture.select(
    'logs',
    logs(event, {
      attributes: [session, attr('event.name', 'claude_code.tool_decision')],
      body: { stringValue: 'tool_decision' },
    }),
  );
  const json = JSON.stringify(data);
  assert.match(json, /tool_decision/);
  assert.match(json, /tool_input/);
  assert.match(json, /"intValue":"7"/);
  assert.throws(() => capture.select('logs', logs({ ...event, body: { stringValue: 'private-text' } })));
});

test('token points keep typed counts for the chosen session only', () => {
  const capture = new ToolCapture('private-session');
  const point = {
    attributes: [session, attr('type', 'input'), attr('user.id', 'private-user')],
    asDouble: 213,
    startTimeUnixNano: start,
    timeUnixNano: '1899999999123456810',
    exemplars: [{ private: true }],
  };
  const metrics = [
    {
      name: 'claude_code.token.usage',
      sum: {
        aggregationTemporality: 1,
        isMonotonic: true,
        dataPoints: [
          point,
          { ...point, attributes: [session, attr('type', 'private-type')] },
          { ...point, attributes: [attr('session.id', 'other'), attr('type', 'input')] },
          { ...point, asDouble: 'private-text' },
          { ...point, asInt: 12 },
        ],
      },
    },
  ];
  const out = capture.select('metrics', { resourceMetrics: [{ scopeMetrics: [{ metrics }] }] });
  assert.ok(out && 'resourceMetrics' in out);
  const saved = out.resourceMetrics.flatMap((r) =>
    r.scopeMetrics.flatMap((s) => s.metrics.flatMap((m) => m.sum.dataPoints)),
  );
  assert.equal(saved.length, 1);
  assert.ok(saved[0] && 'asDouble' in saved[0] && saved[0].asDouble === 213);
  assert.deepEqual(
    saved[0].attributes.find((a) => a.key === 'type'),
    attr('type', 'input'),
  );
  assert.doesNotMatch(JSON.stringify(saved), /private|exemplars/);
});

test('model dimensions stay distinct without keeping actual names; numeric asInt remains exact', () => {
  const capture = new ToolCapture('private-session');
  const dataPoints = ['private-a', 'private-b', 'private-a'].map((model) => ({
    asInt: 213,
    attributes: [session, attr('type', 'input'), attr('model', model)],
  }));
  const metrics = [
    { name: 'claude_code.token.usage', sum: { aggregationTemporality: 1, isMonotonic: true, dataPoints } },
  ];
  const result = capture.select('metrics', { resourceMetrics: [{ scopeMetrics: [{ metrics }] }] });
  assert.ok(result && 'resourceMetrics' in result);
  const points = result.resourceMetrics.flatMap((r) =>
    r.scopeMetrics.flatMap((s) => s.metrics.flatMap((m) => m.sum.dataPoints)),
  );
  assert.equal(points.length, 3);
  assert.ok(points.every((p) => 'asInt' in p && p.asInt === '213'));
  assert.notDeepEqual(points[0]?.attributes, points[1]?.attributes);
  assert.deepEqual(points[0]?.attributes, points[2]?.attributes);
  assert.doesNotMatch(JSON.stringify(result), /private/);
});

test('the file canary must not survive in another field of a matching session', () => {
  const capture = new ToolCapture('private-session');
  const marker = attr('model', 'prefix: OTLP_FIXTURE_FILE_73AE');
  assert.equal(capture.select('logs', logs(toolLog(attr('session.id', 'other'), marker))), undefined);
  assert.throws(() => capture.select('logs', logs(toolLog(session, marker))), {
    message: 'Unmasked tool content',
  });
});

test('a leaked tool value rejects the whole batch without echoing its contents', () => {
  const capture = new ToolCapture('private-session');
  for (const value of [
    attr('tool_input', '{"private-key":42}'),
    attr('tool_name', 'private-name'),
    { key: 'tool_output', value: { kvlistValue: { values: [{ key: 'private-key' }] } } },
    { key: 'tool_input', value: { stringValue: '{}', extra: 'private-extra' } },
  ]) {
    assert.throws(() => capture.select('logs', logs(toolLog(session), toolLog(session, value))), {
      message: 'Unmasked tool content',
    });
  }
});
