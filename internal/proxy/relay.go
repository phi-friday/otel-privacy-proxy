package proxy

import (
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"path"
	"strings"

	"github.com/phi-friday/otel-privacy-proxy/internal/otlp"
)

// newRelay returns a handler that passes requests to the collector's server unchanged, including credentials.
// It serves the pages and APIs that share the collector's domain, because the OS mapping sends them here too.
func newRelay(c *collector) http.Handler {
	return &httputil.ReverseProxy{
		Transport: c.client.Transport,
		Rewrite: func(r *httputil.ProxyRequest) {
			// Keep the path. The collector's base path applies only to signals.
			r.Out.URL.Scheme = c.base.Scheme
			r.Out.URL.Host = c.base.Host
			r.Out.URL.RawQuery = r.In.URL.RawQuery // Undo the removal of unparsable parameters.
			r.Out.Host = c.base.Host
			r.Out.Header.Add("Via", via)
		},
		// Errors may contain private URLs.
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) { w.WriteHeader(http.StatusBadGateway) },
		ErrorLog:     log.New(io.Discard, "", 0),
	}
}

// isReserved reports whether a request must not be relayed, because it is for this proxy or may hold telemetry.
// The server may read a path less strictly than this proxy, so every spelling of a reserved path counts.
func isReserved(r *http.Request) bool {
	// A remaining '%' is a doubly encoded path. A path without a leading slash is not a page.
	if !strings.HasPrefix(r.URL.Path, "/") || strings.Contains(r.URL.Path, "%") {
		return true
	}
	cleaned := path.Clean(strings.ToLower(strings.ReplaceAll(r.URL.Path, `\`, "/")))
	segments := strings.Split(strings.Trim(cleaned, "/"), "/")
	if segments[0] == "v1" || "/"+segments[0] == previewPath || strings.HasPrefix(segments[0], "opentelemetry.proto.") {
		return true
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return false
	}
	// A client may be configured with a wrong endpoint, such as the collector's base path.
	for i, segment := range segments[1:] {
		if _, known := otlp.ParseSignal(segment); known && segments[i] == "v1" {
			return true
		}
	}
	return strings.Contains(r.UserAgent(), "OTel-OTLP-Exporter") ||
		strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/x-protobuf")
}
