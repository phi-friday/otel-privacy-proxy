package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"

	"github.com/phi-friday/otel-privacy-proxy/internal/monitor"
	"github.com/phi-friday/otel-privacy-proxy/internal/otlp"
)

// DebugOptions select what a debug subscription shows.
type DebugOptions struct {
	Signal  otlp.Signal // Empty for all signals.
	Headers bool        // Show header diagnostics instead of payloads.
	Count   int         // Zero for no limit.
}

// Debug copies the live debug stream of the running service below home to stdout.
func Debug(ctx context.Context, home string, options DebugOptions, stdout, stderr io.Writer) error {
	errUnavailable := errors.New(`live debug unavailable; check "status" and "logs"`)
	socket, err := monitor.SocketPath(home)
	if err != nil {
		return errUnavailable
	}
	target := url.URL{Scheme: "http", Host: "debug", Path: "/" + string(options.Signal)}
	if options.Headers {
		target.Path = "/headers" + target.Path
	}
	if options.Count > 0 {
		target.RawQuery = url.Values{"count": {strconv.Itoa(options.Count)}}.Encode()
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), http.NoBody)
	if err != nil {
		return errUnavailable
	}
	response, err := monitor.NewClient(socket).Do(request)
	if err != nil {
		return errUnavailable
	}
	defer response.Body.Close()
	if options.Headers {
		// Another version of the service could answer with payloads.
		if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != monitor.HeaderStreamType {
			return errors.New("header diagnostics unavailable; check the running service version; no payload displayed")
		}
		fmt.Fprintln(stderr, "Live header diagnostics connected. Includes collector IP, no bodies or header values. Ctrl+C to disconnect.")
	} else {
		if response.StatusCode != http.StatusOK {
			return errUnavailable
		}
		fmt.Fprintln(stderr, "Live debug connected. Masked JSON may contain identifiers. Ctrl+C to disconnect.")
	}
	if _, err := io.Copy(stdout, response.Body); err != nil {
		return errUnavailable
	}
	return nil
}
