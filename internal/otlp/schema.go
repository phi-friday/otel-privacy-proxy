package otlp

import (
	"maps"
	"slices"
)

type set map[string]struct{}

func newSet(names ...string) set {
	result := make(set, len(names))
	for _, name := range names {
		result[name] = struct{}{}
	}
	return result
}

func union(sets ...set) set {
	result := set{}
	for _, names := range sets {
		maps.Copy(result, names)
	}
	return result
}

func (s set) has(name string) bool {
	_, ok := s[name]
	return ok
}

var eventNames = newSet(
	"user_prompt",
	"system_prompt",
	"assistant_response",
	"tool_decision",
	"tool_result",
	"api_request",
	"api_error",
	"api_refusal",
	"api_request_body",
	"api_response_body",
	"api_retries_exhausted",
	"safety_event",
	"permission_mode_changed",
	"auth",
	"mcp_server_connection",
	"internal_error",
	"plugin_loaded",
	"plugin_installed",
	"skill_activated",
	"at_mention",
	"hook_registered",
	"hook_execution_start",
	"hook_execution_complete",
	"hook_plugin_metrics",
	"compaction",
	"subagent_completed",
	"feedback_survey",
	"retention_sweep",
	"managed_settings_resolved",
)

var toolContent = newSet("tool_input", "tool_output", "tool_result", "tool_parameters")

var apiContent = newSet("body", "body_ref")

// contentEvents names the body fields that hold content, for each event that carries any.
var contentEvents = map[string]set{
	"api_request_body":   apiContent,
	"api_response_body":  apiContent,
	"tool_result":        toolContent,
	"tool_decision":      toolContent,
	"user_prompt":        newSet("prompt", "prompt_text", "user_prompt"),
	"system_prompt":      newSet("system_prompt"),
	"assistant_response": newSet("response", "response.model_output"),
}

var traceNames = newSet(
	"claude_code.interaction",
	"claude_code.llm_request",
	"claude_code.tool",
	"claude_code.tool.blocked_on_user",
	"claude_code.tool.execution",
	"claude_code.hook",
	"gen_ai.request.attempt",
	"tool.output",
	"exception",
)

var bodyMeasurements = newSet(
	"body_length",
	"body_truncated",
	"prompt_length",
	"user_prompt_length",
	"response_length",
	"tool_input_size_bytes",
	"tool_result_size_bytes",
	"duration_ms",
	"retry_count",
	"success",
)

// metadataKeys allows metadata, not arbitrary strings: new content fields must be private by default.
var metadataKeys = union(bodyMeasurements, newSet(
	"service.version",
	"service.instance.id",
	"deployment.environment",
	"telemetry.sdk.language",
	"telemetry.sdk.name",
	"telemetry.sdk.version",
	"host.name",
	"host.id",
	"host.arch",
	"os.type",
	"os.version",
	"terminal.type",
	"app.version",
	"session.id",
	"ccr.session.id",
	"ccr.environment.id",
	"ccr.runner.id",
	"client.platform",
	"organization.id",
	"user.id",
	"user.email",
	"user.account_id",
	"user.account_uuid",
	"team.id",
	"department",
	"event.timestamp",
	"event.sequence",
	"prompt.id",
	"message.id",
	"message.uuid",
	"request_id",
	"client_request_id",
	"request_body_id",
	"agent_id",
	"parent_agent_id",
	"model",
	"type",
	"start_type",
	"decision",
	"source",
	"decision_type",
	"decision_source",
	"tool_use_id",
	"tool_source",
	"language",
	"speed",
	"effort",
	"status_code",
	"attempt",
	"error_type",
	"error_class",
	"request_status",
	"stop_reason",
	"response.has_tool_call",
	"ttft_ms",
	"first_content_ms",
	"interaction.duration_ms",
	"interaction.sequence",
	"cost_usd",
	"cost_usd_micros",
	"input_tokens",
	"output_tokens",
	"total_tokens",
	"cache_read_tokens",
	"cache_creation_tokens",
	"cache_creation_5m_tokens",
	"cache_creation_1h_tokens",
	"gen_ai.system",
	"gen_ai.request.model",
	"gen_ai.response.model",
	"gen_ai.response.id",
	"gen_ai.usage.input_tokens",
	"gen_ai.usage.output_tokens",
	"gen_ai.usage.cache_read.input_tokens",
	"gen_ai.usage.cache_write.input_tokens",
	"gen_ai.usage.cache_creation.input_tokens",
	"gen_ai.usage.reasoning.output_tokens",
	"gen_ai.tool.call.id",
))

// serviceNames and metricNames hold exact documented names only.
// A known prefix can still contain a repository name.
var serviceNames = newSet("claude-code", "claude-code-desktop")

var metricNames = newSet(
	"claude_code.session.count",
	"claude_code.lines_of_code.count",
	"claude_code.pull_request.count",
	"claude_code.commit.count",
	"claude_code.cost.usage",
	"claude_code.token.usage",
	"claude_code.code_edit_tool.decision",
	"claude_code.active_time.total",
	"gen_ai.client.token.usage",
	"gen_ai.client.operation.duration",
	"gen_ai.client.operation.time_to_first_chunk",
	"gen_ai.server.request.duration",
	"gen_ai.server.time_to_first_token",
	"gen_ai.server.time_per_output_token",
)

// seriesNames maps attributes that separate time series to the kind of alias replacing their value.
var seriesNames = map[string]string{
	"tool_name":               "tool",
	"tool_name_safe":          "tool",
	"tool.name":               "tool",
	"gen_ai.tool.name":        "tool",
	"mcp_tool_name":           "tool",
	"mcp_tool.name":           "tool",
	"mcp_server.name":         "mcp",
	"mcp_server_name":         "mcp",
	"agent.name":              "agent",
	"skill.name":              "skill",
	"plugin.name":             "plugin",
	"marketplace.name":        "marketplace",
	"repository.name":         "repo",
	"repository.url":          "repo_url",
	"vcs.repository.name":     "repo",
	"vcs.repository.url.full": "repo_url",
	"vcs.owner.name":          "owner",
}

// contentKeys describe the schema, not the data. Unknown keys may themselves contain a path.
var contentKeys = union(apiContent, toolContent, newSet(
	"prompt",
	"prompt_text",
	"user_prompt",
	"system_prompt",
	"system_prompt_preview",
	"user_system_prompt",
	"system_reminders",
	"reasoning",
	"thinking",
	"response",
	"response.model_output",
	"new_context",
	"content",
	"input",
	"output",
	"gen_ai.system_instructions",
	"gen_ai.input.messages",
	"gen_ai.output.messages",
	"gen_ai.tool.definitions",
	"gen_ai.tool.call.arguments",
	"gen_ai.tool.call.result",
	"gen_ai.prompt",
	"gen_ai.completion",
	"file_path",
	"file.path",
	"project_path",
	"workspace.host_paths",
	"command",
	"full_command",
	"bash_command",
	"diff",
	"error",
	"exception.message",
	"exception.stacktrace",
))

var finishReasons = newSet(
	"stop",
	"end_turn",
	"stop_sequence",
	"length",
	"max_tokens",
	"tool_use",
	"tool_calls",
	"content_filter",
	"refusal",
	"pause_turn",
)

// dimensions lists attributes whose values are public only when they are documented.
var dimensions = map[string]set{
	"gen_ai.token.type": newSet("input", "output"),
	"gen_ai.operation.name": newSet(
		"chat",
		"generate_content",
		"text_completion",
		"embeddings",
		"execute_tool",
		"create_agent",
		"invoke_agent",
	),
	"query_source": newSet("main", "subagent", "auxiliary", "plugin_model_complete", "plugin_model_classify"),
}

var schemaKeys = union(
	metadataKeys,
	contentKeys,
	newSet(slices.Collect(maps.Keys(dimensions))...),
	newSet(slices.Collect(maps.Keys(seriesNames))...),
	newSet("event.name", "span.type", "service.name", "gen_ai.response.finish_reasons"),
)
