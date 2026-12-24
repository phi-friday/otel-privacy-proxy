package otlp

import (
	"encoding/json/jsontext"
	"math"
	"regexp"
	"slices"
	"strconv"
)

// TokenMetric is the name of Claude Code's token counter.
const TokenMetric = "claude_code.token.usage"

// JSON readers commonly hold numbers as float64, so larger counts would not survive the preview.
const maxSafeInteger = 1<<53 - 1

var digits = regexp.MustCompile(`^[0-9]+$`)

// TokenCounts holds the sums of one request by token type.
type TokenCounts struct {
	Input         int64 `json:"input"`
	Output        int64 `json:"output"`
	CacheRead     int64 `json:"cacheRead"`
	CacheCreation int64 `json:"cacheCreation"`
}

func (c *TokenCounts) counter(tokenType string) *int64 {
	switch tokenType {
	case "input":
		return &c.Input
	case "output":
		return &c.Output
	case "cacheRead":
		return &c.CacheRead
	case "cacheCreation":
		return &c.CacheCreation
	default:
		return nil
	}
}

// IsTokenType reports whether the preview counts tokens of this type.
func IsTokenType(name string) bool {
	return new(TokenCounts).counter(name) != nil
}

// TokenValue returns the count of a data point that has exactly one valid value.
func TokenValue(point map[string]any) (int64, bool) {
	raw, isInt := point["asInt"]
	double, isDouble := point["asDouble"]
	if isInt == isDouble {
		return 0, false
	}
	if isDouble {
		raw = double
	}
	var text string
	switch raw := raw.(type) {
	case jsontext.Value:
		text = string(raw)
	case string:
		if !digits.MatchString(raw) {
			return 0, false
		}
		text = raw
	default:
		return 0, false
	}
	count, err := strconv.ParseFloat(text, 64)
	if err != nil || count < 0 || count > maxSafeInteger || count != math.Trunc(count) {
		return 0, false
	}
	return int64(count), true
}

// CountTokens sums the token usage in a metrics export request by type.
func CountTokens(body []byte) (TokenCounts, error) {
	var counts TokenCounts
	payload, err := Decode(body)
	if err != nil {
		return counts, err
	}
	points, err := tokenPoints(payload)
	if err != nil {
		return counts, err
	}
	for _, point := range points {
		if err := counts.add(point); err != nil {
			return counts, err
		}
	}
	return counts, nil
}

func (c *TokenCounts) add(point any) error {
	attributes, err := list(point, "attributes")
	if err != nil {
		return err
	}
	index := slices.IndexFunc(attributes, func(attribute any) bool { return hasKey(attribute, "type") })
	if index < 0 {
		return nil
	}
	tokenType, _ := Field(Field(attributes[index], "value"), "stringValue").(string)
	counter := c.counter(tokenType)
	if counter == nil {
		return nil
	}
	object, _ := point.(map[string]any)
	count, ok := TokenValue(object)
	if !ok || *counter > maxSafeInteger-count {
		return errInvalid
	}
	*counter += count
	return nil
}

func tokenPoints(payload any) ([]any, error) {
	resources, err := list(payload, "resourceMetrics")
	if err != nil {
		return nil, err
	}
	scopes, err := flatten(resources, "scopeMetrics")
	if err != nil {
		return nil, err
	}
	metrics, err := flatten(scopes, "metrics")
	if err != nil {
		return nil, err
	}
	var points []any
	for _, metric := range metrics {
		if Field(metric, "name") != TokenMetric {
			continue
		}
		items, err := list(Field(metric, "sum"), "dataPoints")
		if err != nil {
			return nil, err
		}
		points = append(points, items...)
	}
	return points, nil
}

func flatten(parents []any, key string) ([]any, error) {
	var children []any
	for _, parent := range parents {
		items, err := list(parent, key)
		if err != nil {
			return nil, err
		}
		children = append(children, items...)
	}
	return children, nil
}
