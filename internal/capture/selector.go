package capture

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/phi-friday/otel-privacy-proxy/internal/otlp"
)

// fileMarker is in the file that the captured session reads. It must never reach a sample.
const fileMarker = "OTLP_FIXTURE_FILE_73AE"

// sampleEpoch replaces the time of the first captured event.
const sampleEpoch = 1_700_000_000_000_000_000

var (
	errUnmasked = errors.New("unmasked tool content")

	toolFields = []string{
		"tool_name", "tool_name_safe", "gen_ai.tool.name", "tool_input", "tool_output", "tool_result",
		"tool_parameters", "gen_ai.tool.call.arguments", "gen_ai.tool.call.result", "file_path", "file.path",
		"content", "error",
	}
	sizeFields = []string{"duration_ms", "tool_input_size_bytes", "tool_result_size_bytes"}
	toolSpans  = []string{"claude_code.tool", "claude_code.tool.execution", "claude_code.tool.blocked_on_user"}

	smallInteger = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})$`)
	timestamp    = regexp.MustCompile(`^[0-9]{16,20}$`)
)

type (
	object    = map[string]any
	attribute struct {
		Key   string `json:"key"`
		Value object `json:"value"`
	}
	metric struct {
		Name string `json:"name"`
		Sum  sum    `json:"sum"`
	}
	sum struct {
		AggregationTemporality any     `json:"aggregationTemporality"`
		IsMonotonic            bool    `json:"isMonotonic"`
		DataPoints             []point `json:"dataPoints"`
	}
	point struct {
		AsInt             string      `json:"asInt,omitzero"`
		AsDouble          *int64      `json:"asDouble,omitzero"`
		StartTimeUnixNano string      `json:"startTimeUnixNano,omitzero"`
		TimeUnixNano      string      `json:"timeUnixNano,omitzero"`
		Attributes        []attribute `json:"attributes"`
	}
	span struct {
		Name              string      `json:"name"`
		TraceID           string      `json:"traceId,omitzero"`
		SpanID            string      `json:"spanId,omitzero"`
		ParentSpanID      string      `json:"parentSpanId,omitzero"`
		StartTimeUnixNano string      `json:"startTimeUnixNano,omitzero"`
		EndTimeUnixNano   string      `json:"endTimeUnixNano,omitzero"`
		Attributes        []attribute `json:"attributes"`
		Events            []spanEvent `json:"events"`
		Status            *spanStatus `json:"status,omitzero"`
	}
	spanEvent struct {
		Name         string      `json:"name"`
		TimeUnixNano string      `json:"timeUnixNano,omitzero"`
		Attributes   []attribute `json:"attributes"`
	}
	spanStatus struct {
		Code    any    `json:"code"`
		Message string `json:"message,omitzero"`
	}
	logRecord struct {
		TimeUnixNano         string      `json:"timeUnixNano,omitzero"`
		ObservedTimeUnixNano string      `json:"observedTimeUnixNano,omitzero"`
		TraceID              string      `json:"traceId,omitzero"`
		SpanID               string      `json:"spanId,omitzero"`
		Body                 object      `json:"body,omitzero"`
		Attributes           []attribute `json:"attributes"`
	}
)

// Selector rebuilds the tool calls of one session from masked exports.
// The original identifiers exist only in its memory.
type Selector struct {
	session string
	ids     map[string]int
	epoch   int64
}

// NewSelector returns a selector for a session created only for the capture.
func NewSelector(session string) *Selector {
	return &Selector{session: session, ids: map[string]int{}}
}

// Select returns the selected part of an export request, or nil if there is none.
func (s *Selector) Select(signal otlp.Signal, payload any) (any, error) {
	switch signal {
	case otlp.Metrics:
		metrics, err := s.metrics(payload)
		return wrap("resourceMetrics", "scopeMetrics", "metrics", metrics), err
	case otlp.Traces:
		spans, err := s.spans(payload)
		return wrap("resourceSpans", "scopeSpans", "spans", spans), err
	case otlp.Logs:
		records, err := s.logs(payload)
		return wrap("resourceLogs", "scopeLogs", "logRecords", records), err
	default:
		return nil, fmt.Errorf("unknown signal %q", signal)
	}
}

func wrap[T any](resources, scopes, items string, selected []T) any {
	if len(selected) == 0 {
		return nil
	}
	return object{resources: []object{{scopes: []object{{items: selected}}}}}
}

func objects(parent any, key string) []object {
	items, _ := otlp.Field(parent, key).([]any)
	var result []object
	for _, item := range items {
		if item, ok := item.(object); ok {
			result = append(result, item)
		}
	}
	return result
}

type entry struct {
	item            object
	resource, scope any
}

func entries(payload any, resources, scopes, items string) []entry {
	var result []entry
	for _, resource := range objects(payload, resources) {
		for _, scope := range objects(resource, scopes) {
			for _, item := range objects(scope, items) {
				result = append(result, entry{item, resource["resource"], scope["scope"]})
			}
		}
	}
	return result
}

// uniqueText returns the string value of a key that occurs exactly once.
func uniqueText(attributes []object, key string) string {
	var values []any
	for _, attribute := range attributes {
		if attribute["key"] == key {
			values = append(values, attribute["value"])
		}
	}
	if len(values) != 1 {
		return ""
	}
	value, _ := values[0].(object)
	text, _ := value["stringValue"].(string)
	if len(value) != 1 {
		return ""
	}
	return text
}

func hasSession(attributes []object) bool {
	return slices.ContainsFunc(attributes, func(attribute object) bool { return attribute["key"] == "session.id" })
}

func text(value string) object {
	return object{"stringValue": value}
}

// sessionAttributes returns false for an item of another session.
func (s *Selector) sessionAttributes(item object) ([]object, bool, error) {
	attributes := objects(item, "attributes")
	if uniqueText(attributes, "session.id") != s.session {
		return nil, false, nil
	}
	data, err := json.Marshal(item)
	if err != nil {
		return nil, false, err
	}
	if bytes.Contains(data, []byte(fileMarker)) {
		return nil, false, errUnmasked
	}
	return attributes, true, nil
}

// id numbers the distinct values in order of appearance.
func (s *Selector) id(value any, width int) string {
	original, _ := value.(string)
	if original == "" {
		return ""
	}
	index, ok := s.ids[original]
	if !ok {
		index = len(s.ids) + 1
		s.ids[original] = index
	}
	return fmt.Sprintf("%0*x", width, index)
}

// time moves a timestamp, keeping its distance to the first one.
func (s *Selector) time(value any) string {
	var digits string
	switch value := value.(type) {
	case string:
		digits = value
	case jsontext.Value:
		digits = string(value)
	}
	if !timestamp.MatchString(digits) {
		return ""
	}
	nanoseconds, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return ""
	}
	if s.epoch == 0 {
		s.epoch = nanoseconds
	}
	offset := nanoseconds - s.epoch
	if offset < -int64(time.Hour) || offset > int64(time.Hour) {
		return ""
	}
	return strconv.FormatInt(sampleEpoch+offset, 10)
}

func (s *Selector) fields(attributes []object) ([]attribute, error) {
	selected := []attribute{}
	for _, field := range attributes {
		key, _ := field["key"].(string)
		value, _ := field["value"].(object)
		switch {
		case slices.Contains(toolFields, key):
			if !isEmptied(value) {
				return nil, errUnmasked
			}
			selected = append(selected, attribute{key, value})
		case len(value) != 1:
		case key == "tool_use_id" || key == "gen_ai.tool.call.id":
			if id := s.id(value["stringValue"], 4); id != "" {
				selected = append(selected, attribute{key, text("call-" + id)})
			}
		case isMeasurement(key, value):
			selected = append(selected, attribute{key, value})
		}
	}
	return selected, nil
}

// isEmptied accepts only the values the proxy leaves behind.
// Anything else is a leak, which must stop the capture rather than be cleaned up.
func isEmptied(value object) bool {
	if len(value) != 1 {
		return false
	}
	if value["bytesValue"] == "" {
		return true
	}
	if text, ok := value["stringValue"].(string); ok {
		return text == otlp.Redacted || text == "{}" || text == "[]"
	}
	for _, kind := range []string{"arrayValue", "kvlistValue"} {
		list, _ := value[kind].(object)
		if values, ok := list["values"].([]any); ok && len(list) == 1 && len(values) == 0 {
			return true
		}
	}
	return false
}

func isMeasurement(key string, value object) bool {
	if key == "success" {
		_, isBool := value["boolValue"].(bool)
		return isBool || value["stringValue"] == "true" || value["stringValue"] == "false"
	}
	if !slices.Contains(sizeFields, key) {
		return false
	}
	for _, kind := range []string{"stringValue", "intValue"} {
		if text, ok := value[kind].(string); ok && smallInteger.MatchString(text) {
			return true
		}
	}
	if raw, ok := value["intValue"].(jsontext.Value); ok {
		return smallInteger.Match(raw)
	}
	raw, _ := value["doubleValue"].(jsontext.Value)
	number, err := strconv.ParseFloat(string(raw), 64)
	return err == nil && !math.Signbit(number) && number < 1e9
}

func isOneOf(value any, numbers ...string) bool {
	raw, ok := value.(jsontext.Value)
	return ok && slices.Contains(numbers, string(raw))
}

func (s *Selector) metrics(payload any) ([]metric, error) {
	var selected []metric
	for _, entry := range entries(payload, "resourceMetrics", "scopeMetrics", "metrics") {
		counter := entry.item["sum"]
		temporality := otlp.Field(counter, "aggregationTemporality")
		monotonic, ok := otlp.Field(counter, "isMonotonic").(bool)
		if entry.item["name"] != otlp.TokenMetric || !ok || !isOneOf(temporality, "1", "2") {
			continue
		}
		var points []point
		for _, item := range objects(counter, "dataPoints") {
			selectedPoint, ok, err := s.point(entry, item)
			if err != nil {
				return nil, err
			}
			if ok {
				points = append(points, selectedPoint)
			}
		}
		if len(points) > 0 {
			selected = append(selected, metric{otlp.TokenMetric, sum{temporality, monotonic, points}})
		}
	}
	return selected, nil
}

func (s *Selector) point(parent entry, item object) (point, bool, error) {
	attributes, ok, err := s.sessionAttributes(item)
	if err != nil || !ok {
		return point{}, false, err
	}
	tokenType := uniqueText(attributes, "type")
	count, ok := otlp.TokenValue(item)
	if !ok || !otlp.IsTokenType(tokenType) {
		return point{}, false, nil
	}
	series, err := seriesKey(parent, attributes)
	if err != nil {
		return point{}, false, err
	}
	selected := point{
		StartTimeUnixNano: s.time(item["startTimeUnixNano"]),
		TimeUnixNano:      s.time(item["timeUnixNano"]),
		Attributes: []attribute{
			{"type", text(tokenType)},
			{"capture.series", text("series-" + s.id(series, 4))},
		},
	}
	if _, isInt := item["asInt"]; isInt {
		selected.AsInt = strconv.FormatInt(count, 10)
	} else {
		selected.AsDouble = new(count)
	}
	return selected, true, nil
}

// seriesKey identifies a time series. It only serves as a key for id and is never exported.
func seriesKey(parent entry, attributes []object) (string, error) {
	dimensions := make([]string, 0, len(attributes))
	for _, attribute := range attributes {
		data, err := json.Marshal(attribute, json.Deterministic(true))
		if err != nil {
			return "", err
		}
		dimensions = append(dimensions, string(data))
	}
	slices.Sort(dimensions)
	data, err := json.Marshal([]any{parent.resource, parent.scope, parent.item["unit"], dimensions}, json.Deterministic(true))
	return string(data), err
}

func (s *Selector) spans(payload any) ([]span, error) {
	var selected []span
	for _, entry := range entries(payload, "resourceSpans", "scopeSpans", "spans") {
		item := entry.item
		attributes, ok, err := s.sessionAttributes(item)
		if err != nil {
			return nil, err
		}
		name, _ := item["name"].(string)
		if !ok || !slices.Contains(toolSpans, name) {
			continue
		}
		fields, err := s.fields(attributes)
		if err != nil {
			return nil, err
		}
		events, err := s.events(item)
		if err != nil {
			return nil, err
		}
		status, err := selectStatus(item["status"])
		if err != nil {
			return nil, err
		}
		selected = append(selected, span{
			Name:              name,
			TraceID:           s.id(item["traceId"], 32),
			SpanID:            s.id(item["spanId"], 16),
			ParentSpanID:      s.id(item["parentSpanId"], 16),
			StartTimeUnixNano: s.time(item["startTimeUnixNano"]),
			EndTimeUnixNano:   s.time(item["endTimeUnixNano"]),
			Attributes:        fields,
			Events:            events,
			Status:            status,
		})
	}
	return selected, nil
}

func (s *Selector) events(item object) ([]spanEvent, error) {
	selected := []spanEvent{}
	for _, event := range objects(item, "events") {
		attributes := objects(event, "attributes")
		// An event inherits the session of its span but may not name another one.
		if event["name"] != "tool.output" || (hasSession(attributes) && uniqueText(attributes, "session.id") != s.session) {
			continue
		}
		fields, err := s.fields(attributes)
		if err != nil {
			return nil, err
		}
		selected = append(selected, spanEvent{"tool.output", s.time(event["timeUnixNano"]), fields})
	}
	return selected, nil
}

func selectStatus(value any) (*spanStatus, error) {
	message := otlp.Field(value, "message")
	if message != nil && message != otlp.Redacted {
		return nil, errUnmasked
	}
	code := otlp.Field(value, "code")
	if !isOneOf(code, "0", "1", "2") {
		return nil, nil
	}
	status := &spanStatus{Code: code}
	if message != nil {
		status.Message = otlp.Redacted
	}
	return status, nil
}

func (s *Selector) logs(payload any) ([]logRecord, error) {
	var selected []logRecord
	for _, entry := range entries(payload, "resourceLogs", "scopeLogs", "logRecords") {
		item := entry.item
		attributes, ok, err := s.sessionAttributes(item)
		if err != nil {
			return nil, err
		}
		name, named := item["eventName"].(string)
		if !named {
			name = uniqueText(attributes, "event.name")
		}
		event := strings.TrimPrefix(name, "claude_code.")
		if !ok || (event != "tool_decision" && event != "tool_result") {
			continue
		}
		body, ok, err := s.body(item["body"], event)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		fields, err := s.fields(attributes)
		if err != nil {
			return nil, err
		}
		selected = append(selected, logRecord{
			TimeUnixNano:         s.time(item["timeUnixNano"]),
			ObservedTimeUnixNano: s.time(item["observedTimeUnixNano"]),
			TraceID:              s.id(item["traceId"], 32),
			SpanID:               s.id(item["spanId"], 16),
			Body:                 body,
			Attributes:           slices.Concat([]attribute{{"event.name", text(event)}}, fields),
		})
	}
	return selected, nil
}

// body returns false if the body belongs to another session.
func (s *Selector) body(value any, event string) (object, bool, error) {
	body, ok := value.(object)
	if !ok {
		return nil, true, nil
	}
	if name := body["stringValue"]; name == event || name == "claude_code."+event {
		return object{"stringValue": name}, true, nil
	}
	list, ok := body["kvlistValue"].(object)
	if !ok {
		if !isEmptied(body) {
			return nil, false, errUnmasked
		}
		return body, true, nil
	}
	values := objects(list, "values")
	if hasSession(values) && uniqueText(values, "session.id") != s.session {
		return nil, false, nil
	}
	fields, err := s.fields(values)
	if err != nil {
		return nil, false, err
	}
	return object{"kvlistValue": object{"values": fields}}, true, nil
}
