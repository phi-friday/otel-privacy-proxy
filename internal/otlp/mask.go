package otlp

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"regexp"
	"slices"
	"strings"
)

// Redacted replaces private text.
const Redacted = "[REDACTED]"

const eventPrefix = "claude_code."

var (
	integerText   = regexp.MustCompile(`^-?[0-9]+$`)
	schemaURL     = regexp.MustCompile(`^https://opentelemetry\.io/schemas/[0-9]+\.[0-9]+\.[0-9]+$`)
	severityText  = regexp.MustCompile(`(?i)^(trace|debug|info|warn(?:ing)?|error|fatal)[2-4]?$`)
	numericalText = regexp.MustCompile(`^v?[0-9]+(?:\.[0-9]+)*$`)
)

// Alias replaces a name with a stable pseudonym. Equal names of one kind share it.
type Alias func(kind, name string) string

// Mask removes private content from an export request and returns the request to forward.
func Mask(body []byte, signal Signal, alias Alias) ([]byte, error) {
	payload, err := Decode(body)
	if err != nil {
		return nil, err
	}
	object, ok := payload.(map[string]any)
	if !ok {
		return nil, errInvalid
	}
	field := signal.resourceField()
	value, present := object[field]
	if !present && len(object) > 0 {
		return nil, errInvalid
	}
	resources := []any{}
	if value != nil {
		if resources, err = list(object, field); err != nil {
			return nil, err
		}
	}
	if err := (masker{alias}).mask(resources, field); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{field: resources}, json.Deterministic(true))
}

type masker struct {
	alias Alias
}

// mask edits node in place. field names the member that holds node, or the list that contains it.
func (m masker) mask(node any, field string) error {
	switch node := node.(type) {
	case []any:
		for _, item := range node {
			if err := m.mask(item, field); err != nil {
				return err
			}
		}
	case map[string]any:
		return m.maskObject(node, field)
	}
	return nil
}

func (m masker) maskObject(node map[string]any, field string) error {
	// The body depends on the event name, so read it before masking the name.
	if _, ok := node["body"]; ok {
		body, err := m.maskBody(node)
		if err != nil {
			return err
		}
		node["body"] = body
	}
	clearUnless(node, "schemaUrl", schemaURL)
	clearUnless(node, "severityText", severityText)
	m.maskNames(node, field)

	for key, child := range node {
		switch key {
		case "body":
		case "attributes", "filteredAttributes", "metadata":
			// Resource and scope identities must match across all three signals.
			series := key == "attributes" && (field == "dataPoints" || field == "resource" || field == "scope")
			attributes, ok := child.([]any)
			if !ok {
				return errInvalid
			}
			masked, err := m.maskAttributes(attributes, series)
			if err != nil {
				return err
			}
			node[key] = masked
		default:
			if err := m.mask(child, key); err != nil {
				return err
			}
		}
	}
	return nil
}

func clearUnless(node map[string]any, key string, public *regexp.Regexp) {
	if text, ok := node[key].(string); ok && !public.MatchString(text) {
		node[key] = ""
	}
}

func (m masker) maskNames(node map[string]any, field string) {
	name, named := node["name"].(string)
	switch field {
	case "scope":
		if version, ok := node["version"].(string); ok && version != "" && !numericalText.MatchString(version) {
			node["version"] = m.alias("version", version)
		}
		if named && name != "" && name != "com.anthropic.claude_code" {
			node["name"] = m.alias("scope", name)
		}
	case "metrics":
		if named && !metricNames.has(name) {
			node["name"] = m.alias("metric", name)
		}
		if description := node["description"]; description != nil && description != "" {
			node["description"] = Redacted
		}
	case "spans", "events":
		if named && !traceNames.has(name) {
			node["name"] = Redacted
		}
	case "status":
		if _, ok := node["message"]; ok {
			node["message"] = Redacted
		}
	}
	if event, ok := node["eventName"]; ok && !isEventName(event) {
		node["eventName"] = Redacted
	}
}

func (m masker) maskAttributes(attributes []any, series bool) ([]any, error) {
	masked := make([]any, 0, len(attributes))
	for _, attribute := range attributes {
		key, ok := Field(attribute, "key").(string)
		if !ok {
			return nil, errInvalid
		}
		masked = append(masked, m.maskAttribute(key, Field(attribute, "value"), series))
	}
	return masked, nil
}

func (m masker) maskAttribute(key string, value any, series bool) map[string]any {
	if isPublic(key, value) {
		return keyValue(key, value)
	}
	if text, ok := Field(value, "stringValue").(string); ok {
		if key == "service.name" {
			if !serviceNames.has(text) {
				text = m.alias("service", text)
			}
			return keyValue(key, stringValue(text))
		}
		if kind, ok := seriesNames[key]; ok && series {
			return keyValue(key, stringValue(m.alias(kind, text)))
		}
	}
	if !schemaKeys.has(key) {
		key = m.alias("attr", key)
	}
	return keyValue(key, emptyContent(value))
}

func (m masker) maskBody(record map[string]any) (any, error) {
	body := record["body"]
	if isPublic("event.name", body) {
		return body, nil
	}
	fields, ok := Field(Field(body, "kvlistValue"), "values").([]any)
	category := eventCategory(record)
	if !ok || !eventNames.has(category) {
		return emptyContent(body), nil
	}
	content, ok := contentEvents[category]
	if !ok {
		values, err := m.maskAttributes(fields, false)
		if err != nil {
			return nil, err
		}
		return keyValueList(values), nil
	}

	// A tool result may itself be a map. An event name alone never makes that map trusted.
	var values []any
	contents := 0
	for _, field := range fields {
		key, ok := Field(field, "key").(string)
		if !ok {
			continue
		}
		value := Field(field, "value")
		if content.has(key) {
			contents++
			values = append(values, keyValue(key, emptyContent(value)))
		} else if bodyMeasurements.has(key) && isMeasurement(value) {
			values = append(values, keyValue(key, value))
		}
	}
	if contents == 0 || contents == len(values) {
		return emptyContent(body), nil
	}
	return keyValueList(values), nil
}

func eventCategory(record map[string]any) string {
	name := record["eventName"]
	if name == nil {
		attributes, _ := record["attributes"].([]any)
		index := slices.IndexFunc(attributes, func(attribute any) bool { return hasKey(attribute, "event.name") })
		if index >= 0 {
			name = Field(Field(attributes[index], "value"), "stringValue")
		}
	}
	text, _ := name.(string)
	return strings.TrimPrefix(text, eventPrefix)
}

func isEventName(value any) bool {
	name, ok := value.(string)
	return ok && eventNames.has(strings.TrimPrefix(name, eventPrefix))
}

func isPublic(key string, value any) bool {
	object, ok := value.(map[string]any)
	if !ok || len(object) != 1 {
		return false
	}
	text, isText := object["stringValue"].(string)
	switch key {
	case "event.name":
		return isEventName(object["stringValue"])
	case "span.type":
		return isText && traceNames.has(text)
	case "gen_ai.response.finish_reasons":
		return hasFinishReasons(object["arrayValue"])
	}
	if allowed, ok := dimensions[key]; ok {
		return isText && allowed.has(text)
	}
	return metadataKeys.has(key) && (isText || isMeasurement(value))
}

func hasFinishReasons(array any) bool {
	object, ok := array.(map[string]any)
	values, isList := object["values"].([]any)
	if !ok || !isList || len(object) != 1 {
		return false
	}
	return !slices.ContainsFunc(values, func(item any) bool {
		value, _ := item.(map[string]any)
		reason, ok := value["stringValue"].(string)
		return !ok || len(value) != 1 || !finishReasons.has(reason)
	})
}

func isMeasurement(value any) bool {
	object, _ := value.(map[string]any)
	if len(object) != 1 {
		return false
	}
	if _, ok := object["boolValue"].(bool); ok {
		return true
	}
	if _, ok := object["doubleValue"].(jsontext.Value); ok {
		return true
	}
	switch number := object["intValue"].(type) {
	case jsontext.Value:
		return true
	case string:
		return integerText.MatchString(number)
	default:
		return false
	}
}

// emptyContent keeps only the type of a value.
// Even the keys of an object or the length of an array may disclose tool arguments.
func emptyContent(value any) map[string]any {
	object, _ := value.(map[string]any)
	if _, ok := object["kvlistValue"]; ok {
		return keyValueList([]any{})
	}
	if _, ok := object["arrayValue"]; ok {
		return map[string]any{"arrayValue": map[string]any{"values": []any{}}}
	}
	if _, ok := object["bytesValue"]; ok {
		return map[string]any{"bytesValue": ""}
	}
	// Truncated or malformed JSON is still sensitive text.
	text, _ := object["stringValue"].(string)
	if jsontext.Value(text).IsValid() {
		switch strings.TrimLeft(text, " \t\r\n")[0] {
		case '[':
			return stringValue("[]")
		case '{':
			return stringValue("{}")
		}
	}
	return stringValue(Redacted)
}

func stringValue(text string) map[string]any {
	return map[string]any{"stringValue": text}
}

func keyValueList(values []any) map[string]any {
	return map[string]any{"kvlistValue": map[string]any{"values": values}}
}

func keyValue(key string, value any) map[string]any {
	return map[string]any{"key": key, "value": value}
}
