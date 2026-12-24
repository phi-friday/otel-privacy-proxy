// Package otlp masks and summarizes OTLP/HTTP JSON payloads.
package otlp

import (
	"mime"
	"net/http"
	"slices"
)

// Signal is an OTLP signal, named as in its HTTP path.
type Signal string

// The signals Claude Code exports.
const (
	Logs    Signal = "logs"
	Metrics Signal = "metrics"
	Traces  Signal = "traces"
)

// ParseSignal returns the signal with the given name.
func ParseSignal(name string) (Signal, bool) {
	signal := Signal(name)
	return signal, slices.Contains([]Signal{Logs, Metrics, Traces}, signal)
}

// Path is the standard OTLP/HTTP path of the signal.
func (s Signal) Path() string {
	return "/v1/" + string(s)
}

// resourceField is the only top-level field of the signal's export request.
func (s Signal) resourceField() string {
	switch s {
	case Logs:
		return "resourceLogs"
	case Metrics:
		return "resourceMetrics"
	case Traces:
		return "resourceSpans"
	default:
		return ""
	}
}

// IsJSON reports whether the headers declare a JSON body, with or without parameters.
func IsJSON(header http.Header) bool {
	// The media type is usable even when only a parameter is malformed.
	mediaType, _, _ := mime.ParseMediaType(header.Get("Content-Type"))
	return mediaType == "application/json"
}
