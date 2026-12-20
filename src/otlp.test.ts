import { expect, test } from 'bun:test'; // noqa: MNT104 -- Bun discovers tests without exports.
import assert from 'node:assert/strict';

import linkedCall from '../testdata/otlp/logs/linked-call.json';
import mixedOutcomes from '../testdata/otlp/logs/mixed-outcomes.json';
import toolLogs from '../testdata/otlp/logs/tool-calls.json';
import multiSeries from '../testdata/otlp/metrics/multi-series.json';
import tokenTypes from '../testdata/otlp/metrics/token-types.json';
import toolMetrics from '../testdata/otlp/metrics/tool-calls.json';
import toolTraces from '../testdata/otlp/traces/tool-calls.json';
import { createAlias } from './aliases.ts';
import { certificateHome } from './fixtures.ts';
import { maskExport, tokenCounts } from './otlp.ts';

// Only these fictional values may change. Never derive the expected export from a proxy capture.
const toolArgument = '{"private_argument":"fixture-input"}';
const privateValues = new Map([
  ['fixture-tool-1', '[REDACTED]'],
  ['fixture-tool-2', '[REDACTED]'],
  ['fixture-path', '[REDACTED]'],
  ['fixture-output', '[REDACTED]'],
  ['fixture-error', '[REDACTED]'],
  [toolArgument, '{}'],
  ['[{"private_definition":"fixture-tool-1"}]', '[]'],
]);

function replayToolCalls(field: string, data: unknown) {
  using scope = new DisposableStack();
  const alias = createAlias(certificateHome(scope).options.env.HOME);
  const input = JSON.stringify(data);
  const expected: unknown = JSON.parse(input, (_key, value: unknown) =>
    typeof value === 'string' ? (privateValues.get(value) ?? value) : value,
  );
  const outgoing = maskExport(input, field, alias);
  assert.doesNotMatch(outgoing, /private_argument|private_definition|fixture-/);
  const actual: unknown = JSON.parse(outgoing);
  assert.deepEqual(actual, expected);
  return actual;
}

// Check that the input still exercises the sensitive fields before replaying it.
test('Claude Code tool calls: logs erase arguments and preserve sizes on success and failure', () => {
  const results = toolLogs.resourceLogs
    .flatMap((r) => r.scopeLogs.flatMap((s) => s.logRecords))
    .filter((log) => log.body.stringValue === 'claude_code.tool_result');
  assert.equal(results.length, 3);
  for (const result of results) {
    const input = result.attributes.find((a) => a.key === 'tool_input');
    assert.equal(input?.value.stringValue, toolArgument);
  }
  replayToolCalls('resourceLogs', toolLogs);
});

test('Claude Code tool calls: traces hide output and errors without breaking span links', () => {
  const spans = toolTraces.resourceSpans.flatMap((r) => r.scopeSpans.flatMap((s) => s.spans));
  const output = spans.flatMap((s) => s.events ?? []).find((e) => e.name === 'tool.output');
  assert.equal(output?.attributes.find((a) => a.key === 'file_path')?.value.stringValue, 'fixture-path');
  assert.equal(output?.attributes.find((a) => a.key === 'content')?.value.stringValue, 'fixture-output');
  const failure = spans.find((s) => s.name === 'claude_code.tool.execution' && s.status.code === 2);
  assert.equal(failure?.status.message, 'fixture-error');
  assert.equal(failure?.attributes?.find((a) => a.key === 'error')?.value.stringValue, 'fixture-error');
  replayToolCalls('resourceSpans', toolTraces);
});

test('Claude Code tool calls: metrics preserve the four model requests’ token totals', () => {
  const actual = replayToolCalls('resourceMetrics', toolMetrics);
  assert.deepEqual(tokenCounts(actual), { input: 852, output: 36, cacheRead: 0, cacheCreation: 0 });
});

test('Claude Code tool calls: preserve call links and string measurements without trace IDs', () => {
  const logs = linkedCall.resourceLogs.flatMap((r) => r.scopeLogs.flatMap((s) => s.logRecords));
  assert.equal(logs.length, 2);
  const attributes = (name: string) => {
    const record = logs.find((log) => log.body.stringValue === name);
    assert.ok(record);
    assert.equal('traceId' in record, false);
    assert.equal('spanId' in record, false);
    return new Map(record.attributes.map((a) => [a.key, a.value.stringValue]));
  };
  const decision = attributes('claude_code.tool_decision');
  const result = attributes('claude_code.tool_result');
  assert.ok(decision.get('tool_use_id'));
  assert.equal(result.get('tool_use_id'), decision.get('tool_use_id'));
  assert.equal(result.get('tool_name'), 'fixture-tool-1');
  assert.equal(result.get('tool_input'), toolArgument);
  assert.equal(result.get('success'), 'true');
  assert.equal(result.get('duration_ms'), '7');
  assert.equal(result.get('tool_input_size_bytes'), '62');
  assert.equal(result.get('tool_result_size_bytes'), '44');
  replayToolCalls('resourceLogs', linkedCall);
});

test('Claude Code tool calls: separate cache reads and writes from input and output', () => {
  const actual = replayToolCalls('resourceMetrics', tokenTypes);
  assert.deepEqual(tokenCounts(actual), { input: 4, output: 332, cacheRead: 4901, cacheCreation: 1679 });
});

test('Claude Code tool calls: mask errors while preserving successful and failed outcomes', () => {
  const results = mixedOutcomes.resourceLogs
    .flatMap((r) => r.scopeLogs.flatMap((s) => s.logRecords))
    .filter((log) => log.body.stringValue === 'claude_code.tool_result')
    .map((log) => new Map(log.attributes.map((a) => [a.key, a.value.stringValue])));
  const success = results.find((attrs) => attrs.get('success') === 'true');
  const failure = results.find((attrs) => attrs.get('success') === 'false');
  assert.ok(success && failure);
  assert.equal(success.get('tool_result_size_bytes'), '44');
  assert.equal(failure.has('tool_result_size_bytes'), false);
  assert.equal(failure.get('error'), 'fixture-error');
  assert.equal(failure.get('tool_input'), toolArgument);
  replayToolCalls('resourceLogs', mixedOutcomes);
});

test('Claude Code tool calls: sum multiple series for each token type', () => {
  const actual = replayToolCalls('resourceMetrics', multiSeries);
  assert.deepEqual(tokenCounts(actual), { input: 1287, output: 696, cacheRead: 3407, cacheCreation: 3768 });
});

function metricResource(service: string, name: string) {
  return {
    resource: {
      attributes: [
        { key: 'service.name', value: { stringValue: service } },
        { key: 'user.email', value: { stringValue: 'user@example.invalid' } },
        { key: 'user.id', value: { stringValue: 'user-42' } },
        { key: 'organization.id', value: { stringValue: 'org-7' } },
        { key: 'vcs.repository.name', value: { stringValue: 'private-repo' } },
        {
          key: 'vcs.repository.url.full',
          value: { stringValue: 'git@example.invalid:secret/private-repo.git' },
        },
      ],
    },
    scopeMetrics: [
      {
        scope: { name, attributes: [{ key: 'custom.private-repo', value: { stringValue: 'secret' } }] },
        metrics: [
          'claude_code.token.usage',
          'gen_ai.client.token.usage',
          'private-repo.a',
          'private-repo.b',
        ].map((metric) => ({
          name: metric,
          description: 'Tokens in private-repo',
          unit: 'tokens',
          sum: {
            aggregationTemporality: 1,
            isMonotonic: true,
            dataPoints: [
              {
                asInt: '1',
                attributes: [
                  { key: 'agent.name', value: { stringValue: 'secret-agent' } },
                  { key: 'skill.name', value: { stringValue: 'secret-skill' } },
                ],
              },
            ],
          },
        })),
      },
    ],
  };
}

test('hides repository names in identifiers and dynamic keys without merging services or metrics', () => {
  using scope = new DisposableStack();
  const alias = createAlias(certificateHome(scope).options.env.HOME);
  const resourceMetrics = [
    metricResource('claude-code', 'com.anthropic.claude_code'),
    metricResource('claude-code-desktop', 'com.anthropic.claude_code'),
    metricResource('private-repo.a', 'private-repo'),
    metricResource('private-repo.b', 'private-repo'),
  ];
  const outgoing = maskExport(JSON.stringify({ resourceMetrics }), 'resourceMetrics', alias);
  assert.doesNotMatch(outgoing, /private-repo|secret/);
  assert.equal(new Set(outgoing.match(/service_[a-f0-9]{32}/g)).size, 2);
  assert.equal(new Set(outgoing.match(/metric_[a-f0-9]{32}/g)).size, 2);
  assert.match(outgoing, /scope_[a-f0-9]{32}/);
  assert.match(outgoing, /attr_[a-f0-9]{32}/);
  assert.match(outgoing, /agent_[a-f0-9]{32}/);
  assert.match(outgoing, /skill_[a-f0-9]{32}/);
  const payload: unknown = JSON.parse(outgoing);
  const path = 'resourceMetrics[0].scopeMetrics[0]';
  expect(payload).toHaveProperty(`${path}.scope.name`, 'com.anthropic.claude_code');
  expect(payload).toHaveProperty(`${path}.metrics[0].name`, 'claude_code.token.usage');
  expect(payload).toHaveProperty(`${path}.metrics[1].name`, 'gen_ai.client.token.usage');
  expect(payload).toHaveProperty(`${path}.metrics[0].unit`, 'tokens');
  expect(payload).toHaveProperty(
    'resourceMetrics[1].resource.attributes[0].value.stringValue',
    'claude-code-desktop',
  );
  for (const [i, value] of ['claude-code', 'user@example.invalid', 'user-42', 'org-7'].entries()) {
    expect(payload).toHaveProperty(`resourceMetrics[0].resource.attributes[${i}].value.stringValue`, value);
  }
});

test('retains one resource identity across logs, metrics and traces', () => {
  using scope = new DisposableStack();
  const alias = createAlias(certificateHome(scope).options.env.HOME);
  const resource = {
    attributes: [
      { key: 'service.name', value: { stringValue: 'private-repo' } },
      { key: 'vcs.repository.name', value: { stringValue: 'private-repo' } },
      { key: 'vcs.repository.url.full', value: { stringValue: 'https://example.invalid/private-repo.git' } },
    ],
  };
  const versions = ['resourceLogs', 'resourceMetrics', 'resourceSpans'].map((field) => {
    const out = maskExport(JSON.stringify({ [field]: [{ resource }] }), field, alias);
    assert.doesNotMatch(out, /private-repo/);
    const parsed: unknown = JSON.parse(out);
    assert.ok(parsed && typeof parsed === 'object');
    const groups: unknown[] = Object.values(parsed);
    return groups;
  });
  assert.deepEqual(versions[0], versions[1]);
  assert.deepEqual(versions[1], versions[2]);
});

test('keeps same-time repository dimensions distinct without publishing their names or URLs', () => {
  using scope = new DisposableStack();
  const alias = createAlias(certificateHome(scope).options.env.HOME);
  const metrics = [
    {
      name: 'claude_code.session.count',
      sum: {
        dataPoints: ['alpha', 'beta'].map((repo) => ({
          timeUnixNano: '1777777777777777777',
          asInt: '1',
          attributes: [
            { key: 'repository.name', value: { stringValue: repo } },
            { key: 'repository.url', value: { stringValue: 'https://example.invalid/' + repo } },
          ],
        })),
      },
    },
  ];
  const payload = { resourceMetrics: [{ scopeMetrics: [{ metrics }] }] };
  const out = maskExport(JSON.stringify(payload), 'resourceMetrics', alias);
  assert.doesNotMatch(out, /alpha|beta|example\.invalid/);
  assert.equal(new Set(out.match(/repo_[a-f0-9]{32}/g)).size, 2);
  assert.equal(new Set(out.match(/repo_url_[a-f0-9]{32}/g)).size, 2);
});

test('preserves trace topology and GenAI usage, not arbitrary dimension values or link content', () => {
  const spans = [
    {
      name: 'claude_code.llm_request',
      traceId: '11111111111111111111111111111111',
      spanId: '2222222222222222',
      parentSpanId: '3333333333333333',
      startTimeUnixNano: '1777777777777777777',
      endTimeUnixNano: '1777777777777777888',
      kind: 3,
      attributes: [
        { key: 'gen_ai.usage.cache_read.input_tokens', value: { intValue: '85' } },
        { key: 'gen_ai.usage.reasoning.output_tokens', value: { intValue: '7' } },
        { key: 'gen_ai.operation.name', value: { stringValue: 'secret-tool' } },
        {
          key: 'gen_ai.response.finish_reasons',
          value: { arrayValue: { values: [{ stringValue: 'stop' }] } },
        },
      ],
      links: [
        {
          traceId: '44444444444444444444444444444444',
          spanId: '5555555555555555',
          attributes: [{ key: 'file_path', value: { stringValue: 'secret-path' } }],
        },
      ],
      events: [{ name: 'gen_ai.request.attempt', timeUnixNano: '1777777777777777800' }],
    },
  ];
  using scope = new DisposableStack();
  const alias = createAlias(certificateHome(scope).options.env.HOME);
  const outgoing = maskExport(
    JSON.stringify({ resourceSpans: [{ scopeSpans: [{ spans }] }] }),
    'resourceSpans',
    alias,
  );
  assert.doesNotMatch(outgoing, /secret/);
  const payload: unknown = JSON.parse(outgoing);
  expect(payload).toHaveProperty(
    'resourceSpans[0].scopeSpans[0].spans[0]',
    expect.objectContaining({
      name: 'claude_code.llm_request',
      traceId: '11111111111111111111111111111111',
      spanId: '2222222222222222',
      parentSpanId: '3333333333333333',
      startTimeUnixNano: '1777777777777777777',
      endTimeUnixNano: '1777777777777777888',
      kind: 3,
      attributes: [
        { key: 'gen_ai.usage.cache_read.input_tokens', value: { intValue: '85' } },
        { key: 'gen_ai.usage.reasoning.output_tokens', value: { intValue: '7' } },
        { key: 'gen_ai.operation.name', value: { stringValue: '[REDACTED]' } },
        {
          key: 'gen_ai.response.finish_reasons',
          value: { arrayValue: { values: [{ stringValue: 'stop' }] } },
        },
      ],
      links: [
        {
          traceId: '44444444444444444444444444444444',
          spanId: '5555555555555555',
          attributes: [{ key: 'file_path', value: { stringValue: '[REDACTED]' } }],
        },
      ],
      events: [{ name: 'gen_ai.request.attempt', timeUnixNano: '1777777777777777800' }],
    }),
  );
});
