package monitor

import (
	"net/http"

	"github.com/phi-friday/otel-privacy-proxy/internal/otlp"
)

// HeaderStreamType identifies streams that never carry payloads, only [headerReport] lines.
const HeaderStreamType = "application/vnd.otel-privacy-proxy.headers.v1+ndjson"

// Only fixed field names, booleans and known classifications cross the debug socket.
type headerReport struct {
	Signal   otlp.Signal      `json:"signal"`
	Result   string           `json:"result"`
	Ms       int64            `json:"ms"`
	Inbound  requestSummary   `json:"inbound"`
	Outbound requestSummary   `json:"outbound"`
	Peer     *string          `json:"peer"`
	Response *responseSummary `json:"response"`
}

type requestSummary struct {
	Authorization   bool   `json:"authorization"`
	APIKey          bool   `json:"apiKey"`
	UserAgent       bool   `json:"userAgent"`
	Via             bool   `json:"via"`
	ContentType     string `json:"contentType"`
	ContentEncoding bool   `json:"contentEncoding"`
}

type responseSummary struct {
	WWWAuthenticate bool `json:"wwwAuthenticate"`
	ForbiddenIP     bool `json:"forbiddenIp"`
}

func summarizeRequest(header http.Header) requestSummary {
	contentType := "other"
	if otlp.IsJSON(header) {
		contentType = "json"
	}
	return requestSummary{
		Authorization:   header.Get("Authorization") != "",
		APIKey:          header.Get("X-Api-Key") != "" || header.Get("Api-Key") != "" || header.Get("X-Functions-Key") != "",
		UserAgent:       header.Get("User-Agent") != "",
		Via:             header.Get("Via") != "",
		ContentType:     contentType,
		ContentEncoding: header.Get("Content-Encoding") != "",
	}
}

func summarizeResponse(header http.Header) *responseSummary {
	if header == nil {
		return nil
	}
	return &responseSummary{
		WWWAuthenticate: header.Get("WWW-Authenticate") != "",
		ForbiddenIP:     header.Get("X-Ms-Forbidden-Ip") != "",
	}
}
