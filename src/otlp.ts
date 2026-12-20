const REDACTED = { stringValue: '[REDACTED]' };
const EVENT_NAMES = new Set([
  'user_prompt',
  'system_prompt',
  'assistant_response',
  'tool_decision',
  'tool_result',
  'api_request',
  'api_error',
  'api_refusal',
  'api_request_body',
  'api_response_body',
  'api_retries_exhausted',
  'safety_event',
  'permission_mode_changed',
  'auth',
  'mcp_server_connection',
  'internal_error',
  'plugin_loaded',
  'plugin_installed',
  'skill_activated',
  'at_mention',
  'hook_registered',
  'hook_execution_start',
  'hook_execution_complete',
  'hook_plugin_metrics',
  'compaction',
  'subagent_completed',
  'feedback_survey',
  'retention_sweep',
  'managed_settings_resolved',
]);
const TOOL_CONTENT = new Set(['tool_input', 'tool_output', 'tool_result', 'tool_parameters']);
const API_CONTENT = new Set(['body', 'body_ref']);
const CONTENT_EVENTS = new Map([
  ['api_request_body', API_CONTENT],
  ['api_response_body', API_CONTENT],
  ['tool_result', TOOL_CONTENT],
  ['tool_decision', TOOL_CONTENT],
  ['user_prompt', new Set(['prompt', 'prompt_text', 'user_prompt'])],
  ['system_prompt', new Set(['system_prompt'])],
  ['assistant_response', new Set(['response', 'response.model_output'])],
]);
const TRACE_NAMES = new Set([
  'claude_code.interaction',
  'claude_code.llm_request',
  'claude_code.tool',
  'claude_code.tool.blocked_on_user',
  'claude_code.tool.execution',
  'claude_code.hook',
  'gen_ai.request.attempt',
  'tool.output',
  'exception',
]);

const BODY_MEASUREMENTS = new Set([
  'body_length',
  'body_truncated',
  'prompt_length',
  'user_prompt_length',
  'response_length',
  'tool_input_size_bytes',
  'tool_result_size_bytes',
  'duration_ms',
  'retry_count',
  'success',
]);

// Allow metadata, not arbitrary strings: new content fields must be private by default.
const METADATA = new Set([
  ...BODY_MEASUREMENTS,
  'service.version',
  'service.instance.id',
  'deployment.environment',
  'telemetry.sdk.language',
  'telemetry.sdk.name',
  'telemetry.sdk.version',
  'host.name',
  'host.id',
  'host.arch',
  'os.type',
  'os.version',
  'terminal.type',
  'app.version',
  'session.id',
  'ccr.session.id',
  'ccr.environment.id',
  'ccr.runner.id',
  'client.platform',
  'organization.id',
  'user.id',
  'user.email',
  'user.account_id',
  'user.account_uuid',
  'team.id',
  'department',
  'event.timestamp',
  'event.sequence',
  'prompt.id',
  'message.id',
  'message.uuid',
  'request_id',
  'client_request_id',
  'request_body_id',
  'agent_id',
  'parent_agent_id',
  'model',
  'type',
  'start_type',
  'decision',
  'source',
  'decision_type',
  'decision_source',
  'tool_use_id',
  'tool_source',
  'language',
  'speed',
  'effort',
  'status_code',
  'attempt',
  'error_type',
  'error_class',
  'request_status',
  'stop_reason',
  'response.has_tool_call',
  'ttft_ms',
  'first_content_ms',
  'interaction.duration_ms',
  'interaction.sequence',
  'cost_usd',
  'cost_usd_micros',
  'input_tokens',
  'output_tokens',
  'total_tokens',
  'cache_read_tokens',
  'cache_creation_tokens',
  'cache_creation_5m_tokens',
  'cache_creation_1h_tokens',
  'gen_ai.system',
  'gen_ai.request.model',
  'gen_ai.response.model',
  'gen_ai.response.id',
  'gen_ai.usage.input_tokens',
  'gen_ai.usage.output_tokens',
  'gen_ai.usage.cache_read.input_tokens',
  'gen_ai.usage.cache_write.input_tokens',
  'gen_ai.usage.cache_creation.input_tokens',
  'gen_ai.usage.reasoning.output_tokens',
  'gen_ai.tool.call.id',
]);

// Only exact documented names are public. A known prefix can still contain a repository name.
const SERVICES = new Set(['claude-code', 'claude-code-desktop']);
const METRICS = new Set([
  'claude_code.session.count',
  'claude_code.lines_of_code.count',
  'claude_code.pull_request.count',
  'claude_code.commit.count',
  'claude_code.cost.usage',
  'claude_code.token.usage',
  'claude_code.code_edit_tool.decision',
  'claude_code.active_time.total',
  'gen_ai.client.token.usage',
  'gen_ai.client.operation.duration',
  'gen_ai.client.operation.time_to_first_chunk',
  'gen_ai.server.request.duration',
  'gen_ai.server.time_to_first_token',
  'gen_ai.server.time_per_output_token',
]);

const SERIES_NAMES = new Map([
  ['tool_name', 'tool'],
  ['tool_name_safe', 'tool'],
  ['tool.name', 'tool'],
  ['gen_ai.tool.name', 'tool'],
  ['mcp_tool_name', 'tool'],
  ['mcp_tool.name', 'tool'],
  ['mcp_server.name', 'mcp'],
  ['mcp_server_name', 'mcp'],
  ['agent.name', 'agent'],
  ['skill.name', 'skill'],
  ['plugin.name', 'plugin'],
  ['marketplace.name', 'marketplace'],
  ['repository.name', 'repo'],
  ['repository.url', 'repo_url'],
  ['vcs.repository.name', 'repo'],
  ['vcs.repository.url.full', 'repo_url'],
  ['vcs.owner.name', 'owner'],
]);

// These keys describe the schema, not the data. Unknown keys may themselves contain a path.
const CONTENT_KEYS = new Set([
  'prompt',
  'prompt_text',
  'user_prompt',
  'system_prompt',
  'system_prompt_preview',
  'user_system_prompt',
  'system_reminders',
  'reasoning',
  'thinking',
  'response',
  'response.model_output',
  'new_context',
  ...API_CONTENT,
  ...TOOL_CONTENT,
  'content',
  'input',
  'output',
  'gen_ai.system_instructions',
  'gen_ai.input.messages',
  'gen_ai.output.messages',
  'gen_ai.tool.definitions',
  'gen_ai.tool.call.arguments',
  'gen_ai.tool.call.result',
  'gen_ai.prompt',
  'gen_ai.completion',
  'file_path',
  'file.path',
  'project_path',
  'workspace.host_paths',
  'command',
  'full_command',
  'bash_command',
  'diff',
  'error',
  'exception.message',
  'exception.stacktrace',
]);

type Alias = (kind: string, value: string) => string;

const FINISH_REASONS = new Set([
  'stop',
  'end_turn',
  'stop_sequence',
  'length',
  'max_tokens',
  'tool_use',
  'tool_calls',
  'content_filter',
  'refusal',
  'pause_turn',
]);
const DIMENSIONS = new Map([
  ['gen_ai.token.type', new Set(['input', 'output'])],
  [
    'gen_ai.operation.name',
    new Set([
      'chat',
      'generate_content',
      'text_completion',
      'embeddings',
      'execute_tool',
      'create_agent',
      'invoke_agent',
    ]),
  ],
  [
    'query_source',
    new Set(['main', 'subagent', 'auxiliary', 'plugin_model_complete', 'plugin_model_classify']),
  ],
]);

const EMPTY_COUNTS = { input: 0, output: 0, cacheRead: 0, cacheCreation: 0 };

export function isTokenType(key: unknown): key is keyof typeof EMPTY_COUNTS {
  return typeof key === 'string' && Object.hasOwn(EMPTY_COUNTS, key);
}

export function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function children(parent: unknown, key: string): unknown[] {
  if (!isRecord(parent)) throw new TypeError();
  const list = parent[key];
  if (!Array.isArray(list)) throw new TypeError();
  return list;
}

function* tokenPoints(payload: unknown) {
  for (const resource of children(payload, 'resourceMetrics')) {
    for (const scope of children(resource, 'scopeMetrics')) {
      for (const metric of children(scope, 'metrics')) {
        if (isRecord(metric) && metric.name === 'claude_code.token.usage') {
          yield* children(metric.sum, 'dataPoints');
        }
      }
    }
  }
}

export function tokenValue(point: Record<string, unknown>) {
  if ('asInt' in point === 'asDouble' in point) return undefined;
  const raw = point.asInt ?? point.asDouble;
  const count = typeof raw === 'string' && /^[0-9]+$/.test(raw) ? Number(raw) : raw;
  return typeof count === 'number' && count >= 0 && Number.isSafeInteger(count) ? count : undefined;
}

export function tokenCounts(payload: unknown) {
  const counts = { ...EMPTY_COUNTS };
  for (const point of tokenPoints(payload)) {
    if (!isRecord(point)) throw new TypeError();
    const attr = children(point, 'attributes').find((a) => isRecord(a) && a.key === 'type');
    if (!isRecord(attr) || !isRecord(attr.value)) continue;
    const type = attr.value.stringValue;
    if (!isTokenType(type)) continue;

    const count = tokenValue(point);
    if (count === undefined) throw new TypeError();
    counts[type] += count;
    if (!Number.isSafeInteger(counts[type])) throw new RangeError();
  }
  return counts;
}

function isEventName(value: unknown) {
  return typeof value === 'string' && EVENT_NAMES.has(value.replace(/^claude_code\./, ''));
}

// Content is opaque. Even its keys or the length of an array may disclose tool arguments.
function emptyContent(value: unknown) {
  if (!isRecord(value)) return REDACTED;
  if ('kvlistValue' in value) return { kvlistValue: { values: [] } };
  if ('arrayValue' in value) return { arrayValue: { values: [] } };
  if ('bytesValue' in value) return { bytesValue: '' };
  const text = value.stringValue;
  if (typeof text === 'string' && /^\s*[[{]/.test(text)) {
    try {
      const parsed: unknown = JSON.parse(text);
      if (Array.isArray(parsed)) return { stringValue: '[]' };
      if (isRecord(parsed)) return { stringValue: '{}' };
    } catch {
      // Truncated or malformed JSON is still sensitive text.
    }
  }
  return REDACTED;
}

function isMeasurement(value: Record<string, unknown>) {
  return (
    typeof value.boolValue === 'boolean' ||
    typeof value.doubleValue === 'number' ||
    typeof value.intValue === 'number' ||
    (typeof value.intValue === 'string' && /^-?\d+$/.test(value.intValue))
  );
}

function keepValue(key: string, value: unknown) {
  if (!isRecord(value) || Object.keys(value).length !== 1) return false;
  if (key === 'event.name') return isEventName(value.stringValue);
  if (key === 'gen_ai.response.finish_reasons' && isRecord(value.arrayValue)) {
    const { values } = value.arrayValue;
    return (
      Object.keys(value.arrayValue).length === 1 &&
      Array.isArray(values) &&
      values.every(
        (item: unknown) =>
          isRecord(item) &&
          Object.keys(item).length === 1 &&
          typeof item.stringValue === 'string' &&
          FINISH_REASONS.has(item.stringValue),
      )
    );
  }
  const allowed = DIMENSIONS.get(key);
  if (allowed) return typeof value.stringValue === 'string' && allowed.has(value.stringValue);
  if (key === 'span.type') return typeof value.stringValue === 'string' && TRACE_NAMES.has(value.stringValue);
  return METADATA.has(key) && (typeof value.stringValue === 'string' || isMeasurement(value));
}

function supportsRawJSON(json: JSON): json is JSON & { rawJSON(source: string): unknown } {
  return 'rawJSON' in json && typeof json.rawJSON === 'function';
}

// ProtoJSON encodes 64-bit integers as strings but also accepts JSON numbers.
// Recover the original digits before reserializing instead of rounding timestamps and counts.
function preserveInt64(key: string, value: unknown, context?: { source?: string }) {
  if (
    typeof value !== 'number' ||
    !Number.isInteger(value) ||
    Number.isSafeInteger(value) ||
    key === 'doubleValue' ||
    !context?.source
  )
    return value;
  if (key === 'intValue') return context.source;
  if (!supportsRawJSON(JSON)) throw new TypeError();
  return JSON.rawJSON(context.source);
}

const SCHEMA_KEYS = new Set([
  ...METADATA,
  ...DIMENSIONS.keys(),
  ...SERIES_NAMES.keys(),
  ...CONTENT_KEYS,
  'event.name',
  'span.type',
  'service.name',
  'gen_ai.response.finish_reasons',
]);

function maskAttributes(entries: unknown[], alias: Alias, series = false) {
  return entries.map((attr) => {
    if (!isRecord(attr) || typeof attr.key !== 'string') throw new TypeError();
    const { key, value } = attr;
    if (keepValue(key, value)) return { key, value };
    if (isRecord(value) && typeof value.stringValue === 'string') {
      const text = value.stringValue;
      if (key === 'service.name') {
        return { key, value: { stringValue: SERVICES.has(text) ? text : alias('service', text) } };
      }
      const kind = SERIES_NAMES.get(key);
      if (series && kind) return { key, value: { stringValue: alias(kind, text) } };
    }
    return { key: SCHEMA_KEYS.has(key) ? key : alias('attr', key), value: emptyContent(value) };
  });
}

function maskBody(record: Record<string, unknown>, alias: Alias) {
  const { body, attributes } = record;
  if (!isRecord(body)) return emptyContent(body);
  if (keepValue('event.name', body)) return body;
  const event: unknown =
    Array.isArray(attributes) && attributes.find((item) => isRecord(item) && item.key === 'event.name');
  const name = record.eventName ?? (isRecord(event) && isRecord(event.value) && event.value.stringValue);
  if (typeof name !== 'string' || !isRecord(body.kvlistValue) || !Array.isArray(body.kvlistValue.values)) {
    return emptyContent(body);
  }
  const category = name.replace(/^claude_code\./, '');
  if (!EVENT_NAMES.has(category)) return emptyContent(body);
  const fields: unknown[] = body.kvlistValue.values;
  const content = CONTENT_EVENTS.get(category);
  if (!content) return { kvlistValue: { values: maskAttributes(fields, alias) } };

  // A tool result may itself be a map. An event name alone never makes that map trusted.
  const values = [];
  let contentCount = 0;
  for (const field of fields) {
    if (!isRecord(field) || typeof field.key !== 'string') continue;
    const { key, value } = field;
    if (content.has(key)) {
      contentCount++;
      values.push({ key, value: emptyContent(value) });
    } else if (
      BODY_MEASUREMENTS.has(key) &&
      isRecord(value) &&
      Object.keys(value).length === 1 &&
      isMeasurement(value)
    ) {
      values.push({ key, value });
    }
  }
  return contentCount > 0 && contentCount < values.length ? { kvlistValue: { values } } : emptyContent(body);
}

function maskOtlp(node: unknown, field: string, alias: Alias) {
  if (Array.isArray(node)) {
    for (const item of node) maskOtlp(item, field, alias);
  } else if (isRecord(node)) {
    if ('body' in node) node.body = maskBody(node, alias);
    if (
      typeof node.schemaUrl === 'string' &&
      !/^https:\/\/opentelemetry\.io\/schemas\/\d+\.\d+\.\d+$/.test(node.schemaUrl)
    ) {
      node.schemaUrl = '';
    }
    if (
      typeof node.severityText === 'string' &&
      !/^(trace|debug|info|warn(?:ing)?|error|fatal)[2-4]?$/i.test(node.severityText)
    ) {
      node.severityText = '';
    }
    if (
      field === 'scope' &&
      typeof node.version === 'string' &&
      node.version &&
      !/^v?\d+(?:\.\d+)*$/.test(node.version)
    ) {
      node.version = alias('version', node.version);
    }
    if (field === 'metrics') {
      if (typeof node.name === 'string' && !METRICS.has(node.name)) node.name = alias('metric', node.name);
      if (node.description) node.description = REDACTED.stringValue;
    }
    if (
      field === 'scope' &&
      typeof node.name === 'string' &&
      node.name &&
      node.name !== 'com.anthropic.claude_code'
    ) {
      node.name = alias('scope', node.name);
    }
    if ('eventName' in node && !isEventName(node.eventName)) node.eventName = REDACTED.stringValue;
    if (field === 'status' && 'message' in node) node.message = REDACTED.stringValue;
    if (
      (field === 'spans' || field === 'events') &&
      typeof node.name === 'string' &&
      !TRACE_NAMES.has(node.name)
    ) {
      node.name = REDACTED.stringValue;
    }
    for (const [key, child] of Object.entries(node)) {
      if (key === 'attributes' || key === 'filteredAttributes' || key === 'metadata') {
        // Resource and scope identities must match across all three signals.
        const series =
          key === 'attributes' && (field === 'dataPoints' || field === 'resource' || field === 'scope');
        node[key] = maskAttributes(children(node, key), alias, series);
      } else if (key !== 'body') {
        maskOtlp(child, key, alias);
      }
    }
  }
}

export function maskExport(body: string, field: string, alias: Alias) {
  const payload: unknown = JSON.parse(body, preserveInt64);
  if (!isRecord(payload) || (!(field in payload) && Object.keys(payload).length > 0)) {
    throw new TypeError();
  }
  const resources = payload[field] == null ? [] : children(payload, field);
  maskOtlp(resources, field, alias);
  return JSON.stringify({ [field]: resources });
}
