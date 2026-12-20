import { afterAll, expect, test } from 'bun:test';
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { existsSync } from 'node:fs';
import { createServer } from 'node:http';
import { join, relative } from 'node:path';
import { brotliCompressSync, deflateSync, gzipSync } from 'node:zlib';

import { certificateHome, collect, fetchLocal, origin, startCollector, TEST_SCRIPTS } from './fixtures.ts';
import { cliOptions, createProxy, startPreview } from './server.ts';

const server = startPreview(0);
afterAll(() => server[Symbol.asyncDispose]());
const ORIGIN = await origin(server);

test('CLI rejects unsupported ports', () => {
  for (const value of ['0', '80', '443x', '65536']) {
    assert.throws(() => cliOptions(['--port', value]), /--port/);
  }
});

function sample(points: unknown[]) {
  return JSON.stringify({
    resourceMetrics: [
      {
        resource: { attributes: [{ key: 'user.email', value: { stringValue: 'sample@example.invalid' } }] },
        scopeMetrics: [
          {
            scope: { name: 'private-scope' },
            metrics: [
              { name: 'claude_code.cost.usage', sum: { dataPoints: [{ asDouble: 99 }] } },
              { name: 'claude_code.token.usage', sum: { aggregationTemporality: 1, dataPoints: points } },
            ],
          },
        ],
      },
    ],
  });
}

function post(body: string, path = '/preview', type = 'application/json') {
  return fetchLocal(ORIGIN + path, { method: 'POST', body, headers: { 'Content-Type': type } });
}

async function forwarding(
  scope: AsyncDisposableStack,
  status = 200,
  reply = '{}',
  output: Pick<Console, 'log' | 'warn' | 'info'> = console,
) {
  const { forwardTo, received } = await startCollector(scope, status, reply);
  const { options } = certificateHome(scope);
  const proxy = startPreview(0, { forwardTo, home: options.env.HOME, logPreview: true, output });
  scope.use(proxy);
  return { url: await origin(proxy), received };
}

test('forwards masked Claude Code logs without logging raw bodies', async () => {
  await using scope = new AsyncDisposableStack();
  const lines: string[] = [];
  const output = { ...console, log: (line: string) => lines.push(line) };
  const { url, received } = await forwarding(scope, 200, '{}', output);
  const logRecords = [
    {
      body: { stringValue: 'secret log text' },
      attributes: [
        { key: 'event.name', value: { stringValue: 'user_prompt' } },
        { key: 'model', value: { stringValue: 'opus' } },
        { key: 'prompt_length', value: { intValue: '42' } },
        ...[
          'prompt',
          'prompt_text',
          'response',
          'body',
          'tool_name',
          'tool_input',
          'tool_parameters',
          'error',
          'mcp_tool_name',
          'gen_ai.output.messages',
        ].map((key) => ({
          key,
          value: { stringValue: `secret ${key}` },
        })),
      ],
    },
  ];
  const response = await fetchLocal(url + '/v1/logs', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', Authorization: 'Bearer secret-header' },
    body: JSON.stringify({ resourceLogs: [{ scopeLogs: [{ logRecords }] }] }),
  });
  assert.equal(response.status, 200);
  assert.deepEqual(await response.json(), {});
  assert.equal(received.length, 1);
  assert.ok(received[0]);
  assert.equal(received[0].path, '/otlp/v1/logs');
  assert.equal(received[0].authorization, undefined);
  assert.doesNotMatch(received[0].body + lines.join(''), /secret/);
  const payload: unknown = JSON.parse(received[0].body);
  expect(payload).toHaveProperty('resourceLogs[0].scopeLogs[0].logRecords[0].body', {
    stringValue: '[REDACTED]',
  });
  const expected = [
    { key: 'event.name', value: { stringValue: 'user_prompt' } },
    { key: 'model', value: { stringValue: 'opus' } },
    { key: 'prompt_length', value: { intValue: '42' } },
    { key: 'prompt', value: { stringValue: '[REDACTED]' } },
  ];
  for (const [i, attribute] of expected.entries()) {
    expect(payload).toHaveProperty(`resourceLogs[0].scopeLogs[0].logRecords[0].attributes[${i}]`, attribute);
  }
});

test('keeps stable, distinct tool series over restarts without exposing names', async () => {
  await using scope = new AsyncDisposableStack();
  const { forwardTo, received } = await startCollector(scope);
  const { options } = certificateHome(scope);
  async function afterRestart(name: string) {
    await using proxy = startPreview(0, cliOptions(['--forward-to', forwardTo], options.env));
    const res = await fetchLocal((await origin(proxy)) + '/v1/metrics', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: sample([{ attributes: [{ key: 'tool_name', value: { stringValue: name } }], asInt: '3' }]),
    });
    assert.equal(res.status, 200);
    const record = received.at(-1);
    assert.ok(record);
    assert.doesNotMatch(record.body, /Read|Write/);
    const alias = record.body.match(/"(tool_[0-9a-f]{32})"/)?.[1];
    assert.ok(alias);
    return alias;
  }
  const read = await afterRestart('Read');
  assert.notEqual(await afterRestart('Write'), read);
  assert.equal(await afterRestart('Read'), read);
});

test('keeps metric series, token counts and resource metadata, but not tool labels', async () => {
  await using scope = new AsyncDisposableStack();
  const { url, received } = await forwarding(scope);
  const response = await fetchLocal(url + '/v1/metrics', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: sample([
      {
        asInt: '12',
        attributes: [
          { key: 'type', value: { stringValue: 'input' } },
          { key: 'session.id', value: { stringValue: 'session-1' } },
          { key: 'mcp_tool.name', value: { stringValue: 'secret-tool' } },
        ],
      },
    ]),
  });
  assert.equal(response.status, 200);
  assert.ok(received[0]);
  assert.equal(received[0].path, '/otlp/v1/metrics');
  assert.doesNotMatch(received[0].body, /secret/);
  const payload: unknown = JSON.parse(received[0].body);
  expect(payload).toHaveProperty(
    'resourceMetrics[0].resource.attributes[0].value.stringValue',
    'sample@example.invalid',
  );
  const metrics = 'resourceMetrics[0].scopeMetrics[0].metrics';
  expect(payload).toHaveProperty(`${metrics}[0].name`, 'claude_code.cost.usage');
  expect(payload).toHaveProperty(`${metrics}[0].sum.dataPoints[0].asDouble`, 99);
  expect(payload).toHaveProperty(`${metrics}[1].name`, 'claude_code.token.usage');
  const toolAlias: unknown = expect.stringMatching(/^tool_[a-f0-9]{32}$/);
  expect(payload).toHaveProperty(`${metrics}[1].sum.dataPoints`, [
    {
      asInt: '12',
      attributes: [
        { key: 'type', value: { stringValue: 'input' } },
        { key: 'session.id', value: { stringValue: 'session-1' } },
        { key: 'mcp_tool.name', value: { stringValue: toolAlias } },
      ],
    },
  ]);
});

test('preserves separate GenAI input and output series, including exact counts', async () => {
  await using scope = new AsyncDisposableStack();
  const { url, received } = await forwarding(scope);
  const response = await fetchLocal(url + '/v1/metrics', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: sample(
      ['input', 'output'].map((type, index) => ({
        timeUnixNano: '1777777777777777777',
        asInt: index === 0 ? '9007199254740993' : '3',
        attributes: [
          { key: 'gen_ai.token.type', value: { stringValue: type } },
          { key: 'gen_ai.operation.name', value: { stringValue: 'chat' } },
          { key: 'query_source', value: { stringValue: 'subagent' } },
        ],
      })),
    ),
  });
  assert.equal(response.status, 200);
  assert.ok(received[0]);
  const payload: unknown = JSON.parse(received[0].body);
  const sum = 'resourceMetrics[0].scopeMetrics[0].metrics[1].sum';
  expect(payload).toHaveProperty(`${sum}.aggregationTemporality`, 1);
  for (const [i, type, count] of [
    [0, 'input', '9007199254740993'],
    [1, 'output', '3'],
  ] as const) {
    expect(payload).toHaveProperty(`${sum}.dataPoints[${i}]`, {
      timeUnixNano: '1777777777777777777',
      asInt: count,
      attributes: [
        { key: 'gen_ai.token.type', value: { stringValue: type } },
        { key: 'gen_ai.operation.name', value: { stringValue: 'chat' } },
        { key: 'query_source', value: { stringValue: 'subagent' } },
      ],
    });
  }
});

test('masks tool calls, nested contents, span names and error messages in traces', async () => {
  await using scope = new AsyncDisposableStack();
  const { url, received } = await forwarding(scope);
  const spans = [
    {
      name: 'claude_code.tool',
      attributes: [
        { key: 'duration_ms', value: { intValue: '34' } },
        { key: 'gen_ai.usage.input_tokens', value: { intValue: '15' } },
        ...[
          'tool_name',
          'tool_name_safe',
          'tool_input',
          'new_context',
          'file_path',
          'full_command',
          'user_prompt',
          'response.model_output',
          'system_prompt_preview',
          'gen_ai.tool.name',
          'gen_ai.tool.call.result',
          'unknown_content',
        ].map((key) => ({
          key,
          value: { stringValue: `secret ${key}` },
        })),
      ],
      events: [
        {
          name: 'tool.output',
          attributes: [
            { key: 'content', value: { stringValue: 'secret file' } },
            {
              key: 'tool_input',
              value: {
                kvlistValue: {
                  values: [
                    { key: 'model', value: { stringValue: 'secret model' } },
                    { key: 'user.email', value: { stringValue: 'secret email' } },
                    { key: 'secret-custom-parameter', value: { boolValue: true } },
                  ],
                },
              },
            },
            { key: 'output', value: { arrayValue: { values: [{ stringValue: 'secret result' }] } } },
            { key: 'diff', value: { bytesValue: 'c2VjcmV0' } },
            { key: 'tool_output', value: { stringValue: '{"secret-key": 42}' } },
            { key: 'tool_parameters', value: { stringValue: ' ["secret"]' } },
            { key: 'tool_result_size_bytes', value: { intValue: '123' } },
          ],
        },
        {
          name: 'exception',
          attributes: [
            { key: 'exception.message', value: { stringValue: 'secret command' } },
            { key: 'exception.stacktrace', value: { stringValue: 'secret stack' } },
          ],
        },
      ],
      status: { code: 2, message: 'secret failure' },
    },
    { name: 'execute_tool secret-tool' },
  ];
  const response = await fetchLocal(url + '/v1/traces', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ resourceSpans: [{ scopeSpans: [{ spans }] }] }),
  });
  assert.equal(response.status, 200);
  assert.ok(received[0]);
  assert.equal(received[0].path, '/otlp/v1/traces');
  assert.doesNotMatch(received[0].body, /secret|c2VjcmV0/);
  const payload: unknown = JSON.parse(received[0].body);
  const path = 'resourceSpans[0].scopeSpans[0].spans';
  expect(payload).toHaveProperty(`${path}[0].name`, 'claude_code.tool');
  expect(payload).toHaveProperty(`${path}[0].events[0].name`, 'tool.output');
  expect(payload).toHaveProperty(`${path}[0].events[0].attributes`, [
    { key: 'content', value: { stringValue: '[REDACTED]' } },
    { key: 'tool_input', value: { kvlistValue: { values: [] } } },
    { key: 'output', value: { arrayValue: { values: [] } } },
    { key: 'diff', value: { bytesValue: '' } },
    { key: 'tool_output', value: { stringValue: '{}' } },
    { key: 'tool_parameters', value: { stringValue: '[]' } },
    { key: 'tool_result_size_bytes', value: { intValue: '123' } },
  ]);
  expect(payload).toHaveProperty(`${path}[0].events[1].name`, 'exception');
  expect(payload).toHaveProperty(`${path}[0].events[1].attributes[0].value.stringValue`, '[REDACTED]');
  expect(payload).toHaveProperty(`${path}[0].status`, { code: 2, message: '[REDACTED]' });
  expect(payload).toHaveProperty(`${path}[0].attributes[0].value.intValue`, '34');
  expect(payload).toHaveProperty(`${path}[0].attributes[1].value.intValue`, '15');
  expect(payload).toHaveProperty(`${path}[1].name`, '[REDACTED]');
});

test('keeps typed log measurements beside opaque tool arguments, not inside them', async () => {
  await using scope = new AsyncDisposableStack();
  const { url, received } = await forwarding(scope);
  const logRecords = [
    {
      eventName: 'claude_code.tool_result',
      severityNumber: 9,
      severityText: 'INFO',
      body: {
        kvlistValue: {
          values: [
            { key: 'retry_count', value: { intValue: '2' } },
            { key: 'success', value: { boolValue: true } },
            {
              key: 'tool_input',
              value: { kvlistValue: { values: [{ key: 'model', value: { stringValue: 'secret' } }] } },
            },
          ],
        },
      },
    },
    {
      eventName: 'claude_code.api_request_body',
      body: { kvlistValue: { values: [{ key: 'model', value: { stringValue: 'secret' } }] } },
    },
    {
      eventName: 'claude_code.tool_result',
      body: {
        kvlistValue: {
          values: [
            { key: 'model', value: { stringValue: 'secret-repo' } },
            { key: 'user.email', value: { stringValue: 'secret-here' } },
          ],
        },
      },
    },
    {
      eventName: 'claude_code.api_request_body',
      body: {
        kvlistValue: {
          values: [
            { key: 'body_length', value: { intValue: '85' } },
            { key: 'body_truncated', value: { boolValue: false } },
            { key: 'body', value: { stringValue: '{"model":"secret"}' } },
          ],
        },
      },
    },
    { body: { stringValue: '{broken secret' } },
  ];
  const response = await fetchLocal(url + '/v1/logs', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ resourceLogs: [{ scopeLogs: [{ logRecords }] }] }),
  });
  assert.equal(response.status, 200);
  assert.ok(received[0]);
  assert.doesNotMatch(received[0].body, /secret/);
  const payload: unknown = JSON.parse(received[0].body);
  expect(payload).toHaveProperty('resourceLogs[0].scopeLogs[0].logRecords', [
    {
      eventName: 'claude_code.tool_result',
      severityNumber: 9,
      severityText: 'INFO',
      body: {
        kvlistValue: {
          values: [
            { key: 'retry_count', value: { intValue: '2' } },
            { key: 'success', value: { boolValue: true } },
            { key: 'tool_input', value: { kvlistValue: { values: [] } } },
          ],
        },
      },
    },
    { eventName: 'claude_code.api_request_body', body: { kvlistValue: { values: [] } } },
    { eventName: 'claude_code.tool_result', body: { kvlistValue: { values: [] } } },
    {
      eventName: 'claude_code.api_request_body',
      body: {
        kvlistValue: {
          values: [
            { key: 'body_length', value: { intValue: '85' } },
            { key: 'body_truncated', value: { boolValue: false } },
            { key: 'body', value: { stringValue: '{}' } },
          ],
        },
      },
    },
    { body: { stringValue: '[REDACTED]' } },
  ]);
});

test('keeps event categories and usage metadata, not dynamic names or structured content', async () => {
  await using scope = new AsyncDisposableStack();
  const { url, received } = await forwarding(scope);
  const logRecords = [
    {
      eventName: 'claude_code.api_request',
      body: { stringValue: 'claude_code.api_request' },
      attributes: [
        { key: 'input_tokens', value: { intValue: '100' } },
        { key: 'cost_usd', value: { doubleValue: 0.04 } },
        { key: 'prompt.id', value: { stringValue: 'prompt-id' } },
        { key: 'tool_input_size_bytes', value: { intValue: '55' } },
        { key: 'event.name', value: { stringValue: 'tool secret-name' } },
        {
          key: 'model',
          value: { kvlistValue: { values: [{ key: 'type', value: { stringValue: 'secret text' } }] } },
        },
      ],
    },
    {
      eventName: 'secret dynamic name',
      body: { kvlistValue: { values: [{ key: 'text', value: { stringValue: 'secret body' } }] } },
    },
  ];
  await fetchLocal(url + '/v1/logs', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ resourceLogs: [{ scopeLogs: [{ logRecords }] }] }),
  });
  assert.ok(received[0]);
  assert.doesNotMatch(received[0].body, /secret/);
  const payload: unknown = JSON.parse(received[0].body);
  const log = 'resourceLogs[0].scopeLogs[0].logRecords[0]';
  expect(payload).toHaveProperty(`${log}.eventName`, 'claude_code.api_request');
  expect(payload).toHaveProperty(`${log}.body.stringValue`, 'claude_code.api_request');
  const values = [
    { intValue: '100' },
    { doubleValue: 0.04 },
    { stringValue: 'prompt-id' },
    { intValue: '55' },
  ];
  for (const [i, value] of values.entries()) {
    expect(payload).toHaveProperty(`${log}.attributes[${i}].value`, value);
  }
});

test.if(process.platform === 'darwin')(
  'forwarding CLI rejects redirected HOME before creating a second key',
  () => {
    using scope = new DisposableStack();
    const { options, base } = certificateHome(scope);
    const preload = join(TEST_SCRIPTS, 'no-bind.ts');
    const result = spawnSync(
      process.execPath,
      ['--preload', preload, 'src/server.ts', '--forward-to', 'http://127.0.0.1:14318'],
      {
        ...options,
        encoding: 'utf8',
        timeout: 3000,
      },
    );
    assert.equal(result.status, 1);
    assert.match(result.stderr, /HOME/);
    assert.equal(existsSync(join(base, 'alias.key')), false);
  },
);

test('forwarding requires an absolute key home but preview does not', () => {
  using scope = new DisposableStack();
  const { options } = certificateHome(scope);
  const home = relative(process.cwd(), options.env.HOME);
  const preview = createProxy(0, { home });
  assert.equal(preview.listening, false);
  assert.throws(() => createProxy(0, { home, forwardTo: 'http://127.0.0.1:14318' }), /alias key/i);
});

test('bun run start rejects credentials without echoing the collector URL', () => {
  using scope = new DisposableStack();
  const { options } = certificateHome(scope);
  const result = spawnSync(process.execPath, ['run', 'start', '--forward-to', 'http://user:secret@host'], {
    ...options,
    encoding: 'utf8',
    timeout: 2000,
  });
  assert.equal(result.status, 1);
  assert.match(result.stderr, /Usage: bun src\/server\.ts/);
  assert.doesNotMatch(result.stdout + result.stderr, /secret/);
});

test('invalid --forward-to fails at startup without printing credentials', () => {
  using scope = new DisposableStack();
  const { options } = certificateHome(scope);
  for (const args of [
    [],
    ['bad'],
    ['ftp://host'],
    ['http://host/?secret'],
    ['http://user:secret@host'],
    ['http://localhost:4318'],
    ['http://127.0.0.1:4318/'],
  ]) {
    const result = spawnSync(process.execPath, ['src/server.ts', '--forward-to', ...args], {
      ...options,
      encoding: 'utf8',
      timeout: 2000,
    });
    assert.equal(result.status, 1);
    assert.match(result.stderr, /Usage: bun src\/server\.ts .*--forward-to/);
    assert.doesNotMatch(result.stderr, /secret/);
  }
});

test('does not relay invalid or unsupported requests or local previews', async () => {
  await using scope = new AsyncDisposableStack();
  const { url, received } = await forwarding(scope);
  const headers = { 'Content-Type': 'application/json' };
  const logs = url + '/v1/logs';
  await Promise.all(
    [
      '{',
      'null',
      '[]',
      '{"resourceMetrics":[]}',
      '{"resourceLogs":"invalid"}',
      '{"resourceLogs":[{"resource":{"attributes":{"prompt":"secret"}}}]}',
      '{"resourceLogs":[{"resource":{"attributes":[{"value":{"stringValue":"secret"}}]}}]}',
    ].map(async (body) => {
      const response = await fetchLocal(logs, { method: 'POST', headers, body });
      assert.equal(response.status, 400);
      assert.deepEqual(await response.json(), { message: 'Bad Request' });
    }),
  );
  const compressed = await fetchLocal(logs, {
    method: 'POST',
    headers: { ...headers, 'Content-Encoding': 'gzip' },
    body: '{"resourceLogs":[]}',
  });
  assert.equal(compressed.status, 415);
  const preview = await fetchLocal(url + '/preview', {
    method: 'POST',
    headers,
    body: '{"resourceMetrics":[]}',
  });
  assert.equal(preview.status, 200);
  assert.deepEqual(received, []);
});

test('preserves OTLP partial success instead of acknowledging all records', async () => {
  await using scope = new AsyncDisposableStack();
  const { url } = await forwarding(scope, 200, '{"partialSuccess":{"rejectedLogRecords":"1"}}');
  const response = await fetchLocal(url + '/v1/logs', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: '{"resourceLogs":[]}',
  });
  assert.equal(response.status, 200);
  assert.deepEqual(await response.json(), { partialSuccess: { rejectedLogRecords: '1' } });
});

for (const [encoding, compress] of [
  ['gzip', gzipSync],
  ['deflate', deflateSync],
  ['br', brotliCompressSync],
] as const) {
  test(`returns readable partial success when the collector compresses its response: ${encoding}`, async () => {
    await using scope = new AsyncDisposableStack();
    const reply = '{"partialSuccess":{"rejectedLogRecords":"2"}}';
    const collector = createServer((req, res) => {
      req.resume();
      res.writeHead(200, { 'Content-Encoding': encoding }).end(compress(reply));
    }).listen(0, '127.0.0.1');
    scope.use(collector);
    const proxy = startPreview(0, {
      forwardTo: await origin(collector),
      home: certificateHome(scope).options.env.HOME,
    });
    scope.use(proxy);
    const response = await fetchLocal(`${await origin(proxy)}/v1/logs`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: '{}',
    });
    assert.equal(await response.text(), reply, encoding);
  });
}

test('refuses a collector protocol upgrade without leaving the client waiting', async () => {
  await using scope = new AsyncDisposableStack();
  const collector = createServer((req, res) => {
    req.resume();
    res.writeHead(101, { Connection: 'Upgrade', Upgrade: 'websocket' }).end();
  }).listen(0, '127.0.0.1');
  scope.use(collector);
  const proxy = startPreview(0, {
    forwardTo: await origin(collector),
    home: certificateHome(scope).options.env.HOME,
  });
  scope.use(proxy);
  const response = await fetchLocal(`${await origin(proxy)}/v1/logs`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: '{}',
    signal: AbortSignal.timeout(2000),
  });
  assert.equal(response.status, 502);
});

for (const [status, expected] of [
  [307, 502],
  [503, 503],
  [429, 429],
] as const) {
  test(`reports collector failures without following redirects or returning upstream errors: ${status}`, async () => {
    await using scope = new AsyncDisposableStack();
    const { url, received } = await forwarding(scope, status, 'secret upstream error');
    const response = await fetchLocal(url + '/v1/logs', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: '{"resourceLogs":[]}',
    });
    assert.equal(response.status, expected);
    assert.equal(response.headers.get('retry-after'), status === 307 ? null : '60');
    assert.equal(response.headers.get('location'), null);
    assert.equal(response.headers.get('content-type'), 'application/json');
    const error = await response.json();
    assert.ok(
      typeof error === 'object' && error !== null && 'message' in error && typeof error.message === 'string',
    );
    assert.match(error.message, /\S/);
    assert.doesNotMatch(JSON.stringify(error), /secret/);
    assert.equal(received.length, 1);
  });
}

test('stops a relay loop when an upstream routes back to the same proxy', async () => {
  await using scope = new AsyncDisposableStack();
  let hops = 0;
  const relay = createServer(
    collect(async (req, res, body) => {
      if (++hops > 1) {
        res.writeHead(500).end();
        return;
      }
      const response = await fetchLocal(url + '/v1/logs', {
        method: 'POST',
        body,
        headers: { 'Content-Type': 'application/json', Via: req.headers.via ?? '' },
      });
      res.writeHead(response.status).end(await response.text());
    }),
  ).listen(0, '127.0.0.1');
  scope.use(relay);
  const proxy = startPreview(0, {
    forwardTo: await origin(relay),
    home: certificateHome(scope).options.env.HOME,
  });
  scope.use(proxy);
  const url = await origin(proxy);
  const response = await fetchLocal(url + '/v1/logs', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: '{"resourceLogs":[]}',
  });
  assert.equal(hops, 1);
  assert.equal(response.status, 508);
});

test('preserves unquoted 64-bit timestamps and measurements exactly', async () => {
  await using scope = new AsyncDisposableStack();
  const { url, received } = await forwarding(scope);
  const body = `{"resourceMetrics":[{"scopeMetrics":[{"metrics":[{
    "name":"claude_code.token.usage","sum":{"dataPoints":[{
      "timeUnixNano":1764567890123456789,"asInt":9007199254740993,
      "attributes":[{"key":"input_tokens","value":{"intValue":9007199254740995}}]
    }]}
  },{
    "name":"latency","histogram":{"dataPoints":[{
      "count":9007199254740997,"bucketCounts":[9007199254740997]
    }]}
  }]}]}]}`;
  const response = await fetchLocal(url + '/v1/metrics', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body,
  });
  assert.equal(response.status, 200);
  assert.ok(received[0]);
  assert.match(received[0].body, /1764567890123456789/);
  assert.match(received[0].body, /9007199254740993/);
  assert.match(received[0].body, /9007199254740995/);
  assert.match(received[0].body, /"bucketCounts":\["?9007199254740997"?\]/);
});

for (const body of ['{}', '{"resourceLogs":null}']) {
  test(`accepts an empty OTLP export with omitted or null resource lists: ${body}`, async () => {
    await using scope = new AsyncDisposableStack();
    const { url, received } = await forwarding(scope);
    const response = await fetchLocal(url + '/v1/logs', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body,
    });
    assert.equal(response.status, 200);
    assert.deepEqual(JSON.parse(received.at(-1)?.body ?? 'null'), { resourceLogs: [] });
  });
}

test('masks tool names in metric metadata and exemplar attributes', async () => {
  await using scope = new AsyncDisposableStack();
  const { url, received } = await forwarding(scope);
  const metric = {
    name: 'claude_code.code_edit_tool.decision',
    metadata: [{ key: 'tool_name', value: { stringValue: 'secret-tool' } }],
    sum: {
      dataPoints: [
        {
          asInt: '1',
          exemplars: [
            {
              asInt: '1',
              filteredAttributes: [{ key: 'mcp_tool.name', value: { stringValue: 'secret-mcp' } }],
            },
          ],
        },
      ],
    },
  };
  const response = await fetchLocal(url + '/v1/metrics', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ resourceMetrics: [{ scopeMetrics: [{ metrics: [metric] }] }] }),
  });
  assert.equal(response.status, 200);
  assert.ok(received[0]);
  assert.doesNotMatch(received[0].body, /secret/);
  const payload: unknown = JSON.parse(received[0].body);
  const path = 'resourceMetrics[0].scopeMetrics[0].metrics[0]';
  expect(payload).toHaveProperty(`${path}.metadata[0].value.stringValue`, '[REDACTED]');
  expect(payload).toHaveProperty(
    `${path}.sum.dataPoints[0].exemplars[0].filteredAttributes[0].value.stringValue`,
    '[REDACTED]',
  );
});

test('returns just four token counts, without attributes, exemplars or unrelated metrics', async () => {
  const response = await post(
    sample([
      {
        asInt: '12',
        attributes: [
          { key: 'session.id', value: { stringValue: 'private-session' } },
          { key: 'type', value: { stringValue: 'input' } },
        ],
        exemplars: [{ traceId: 'private-trace' }],
      },
      { asDouble: 3, attributes: [{ key: 'type', value: { stringValue: 'input' } }] },
      { asInt: 5, attributes: [{ key: 'type', value: { stringValue: 'output' } }] },
      { asInt: '7', attributes: [{ key: 'type', value: { stringValue: 'cacheRead' } }] },
      { asInt: '2', attributes: [{ key: 'type', value: { stringValue: 'cacheCreation' } }] },
      { asInt: '50', attributes: [{ key: 'type', value: { stringValue: 'unknown' } }] },
    ]),
  );
  assert.equal(response.status, 200);
  assert.deepEqual(await response.json(), { input: 15, output: 5, cacheRead: 7, cacheCreation: 2 });
});

test('rejects ambiguous, invalid or unsafe token counts without reflecting input', async () => {
  const attributes = [{ key: 'type', value: { stringValue: 'input' } }];
  await Promise.all(
    [
      { asInt: 'secret' },
      { asInt: -1 },
      { asInt: true },
      { asDouble: 0.25 },
      { asDouble: 4, asInt: '5' },
      { asInt: '9007199254740992' },
      {},
    ].map(async (point) => {
      const response = await post(sample([{ attributes, ...point }]));
      assert.equal(response.status, 400);
      assert.equal(await response.text(), '');
    }),
  );
  const overflow = await post(
    sample([
      { attributes, asInt: '9007199254740991' },
      { attributes, asInt: '1' },
    ]),
  );
  assert.equal(overflow.status, 400);
});

test('only accepts uncompressed JSON sent directly to POST /preview', async () => {
  const body = sample([]);
  assert.equal((await post(body, '/preview', 'text/plain')).status, 415);
  assert.equal((await post(body, '/preview', 'application/json; charset=utf-8')).status, 200);
  const compressed = await fetchLocal(ORIGIN + '/preview', {
    method: 'POST',
    body,
    headers: { 'Content-Type': 'application/json', 'Content-Encoding': 'gzip' },
  });
  assert.equal(compressed.status, 415);
  assert.equal((await fetchLocal(ORIGIN + '/preview')).status, 404);
  await Promise.all(
    ['/v1/logs', '/v1/metrics', '/v1/traces'].map(async (path) => {
      assert.equal((await post(body, path)).status, 404);
    }),
  );
});

test('does not accept bodies larger than 1 MiB', async () => {
  const response = await post(sample([]) + ' '.repeat(1024 * 1024));
  assert.equal(response.status, 413);
});

test('does not retain counts across requests or return malformed input', async () => {
  await Promise.all(
    ['{"secret":', '{"resourceMetrics":"secret"}'].map(async (bad) => {
      const response = await post(bad);
      assert.equal(response.status, 400);
      assert.equal(await response.text(), '');
    }),
  );
  const response = await post(sample([]));
  assert.equal(response.headers.get('cache-control'), 'no-store');
  assert.deepEqual(await response.json(), { input: 0, output: 0, cacheRead: 0, cacheCreation: 0 });
});

test('logs only the filtered response by default, never a body or header', async () => {
  const lines: string[] = [];
  const output = { ...console, log: (line: string) => lines.push(line) };
  await using preview = startPreview(0, { output });
  const response = await fetchLocal((await origin(preview)) + '/preview', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'X-Test': 'secret-header' },
    body: sample([{ asInt: '42', attributes: [{ key: 'type', value: { stringValue: 'input' } }] }]),
  });
  assert.equal(response.status, 200);
  assert.equal(lines.length, 1);
  assert.ok(lines[0]);
  assert.match(lines[0], /^\[\d+\] 필터 결과: \{"input":42,"output":0,"cacheRead":0,"cacheCreation":0\}$/);
  assert.ok(lines[0].endsWith(await response.text()));
});

test('opt-in logs pair the original JSON with each result, excluding rejected requests', async () => {
  await using scope = new AsyncDisposableStack();
  const lines: string[] = [];
  const output = { ...console, log: (line: string) => lines.push(line) };
  const preview = startPreview(0, { logPreview: true, output });
  scope.use(preview);
  const url = `${await origin(preview)}/preview`;
  const headers = { 'Content-Type': 'application/json', 'X-Test': 'secret-header' };
  const rejected = await fetchLocal(url, { method: 'POST', headers, body: '{"private":' });
  assert.equal(rejected.status, 400);
  assert.deepEqual(lines, []);

  const first = ' {\n  "resourceMetrics": []\n} ';
  const second = sample([{ asInt: '8', attributes: [{ key: 'type', value: { stringValue: 'output' } }] }]);
  const submit = (body: string) => fetchLocal(url, { method: 'POST', headers, body });
  assert.equal((await submit(first)).status, 200);
  assert.equal((await submit(second)).status, 200);
  assert.equal(
    lines.join('\n'),
    [
      `[1] 원문: ${first}`,
      '[1] 필터 결과: {"input":0,"output":0,"cacheRead":0,"cacheCreation":0}',
      `[2] 원문: ${second}`,
      '[2] 필터 결과: {"input":0,"output":8,"cacheRead":0,"cacheCreation":0}',
    ].join('\n'),
  );
});
