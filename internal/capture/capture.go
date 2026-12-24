// Package capture saves samples of tool calls from the masked live debug stream.
package capture

import (
	"bufio"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"uuid"

	"github.com/phi-friday/otel-privacy-proxy/internal/monitor"
	"github.com/phi-friday/otel-privacy-proxy/internal/otlp"
)

const (
	maxDuration = 10 * time.Minute
	maxFrames   = 100
)

var (
	// Errors never contain debug text, which may have identifiers.
	errStream  = errors.New("capture stopped: check the debug connection and masking; no rejected frame was saved")
	errStorage = errors.New("capture stopped: cannot store sample; check disk space and permissions")

	frameHeader = regexp.MustCompile(`^\[DEBUG\] POST /v1/(\w+) → ([1-5][0-9]{2}(?: interrupted)?|no response) \([0-9]+ms\)\n$`)
)

type sample struct {
	Source  string      `json:"source"`
	Signal  otlp.Signal `json:"signal"`
	Status  string      `json:"status"`
	Payload any         `json:"payload"`
}

// Run saves samples of a new session until ctx is done or a limit is reached.
// It only reads the debug stream of the running service below home.
func Run(ctx context.Context, home string, stdout io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, maxDuration)
	defer cancel()
	stream, err := connect(ctx, home)
	if err != nil {
		return errStream
	}
	defer stream.Close()

	session := uuid.New().String()
	directory, err := createDirectory()
	if err != nil {
		return errStorage
	}
	fmt.Fprintf(stdout, "Ready: %s %s\n", session, directory)

	selector := NewSelector(session)
	reader := bufio.NewReader(stream)
	saved := 0
	for {
		selected, err := readFrame(reader, selector)
		if errors.Is(err, io.EOF) || ctx.Err() != nil {
			break
		}
		if err != nil {
			return errStream
		}
		if selected == nil {
			continue
		}
		saved++
		if err := store(directory, fmt.Sprintf("%03d-%s.json", saved, selected.Signal), selected); err != nil {
			return errStorage
		}
		fmt.Fprintf(stdout, "Saved: %s %s\n", selected.Signal, selected.Status)
	}
	if saved == 0 {
		return errors.New("no matching samples")
	}
	return nil
}

func connect(ctx context.Context, home string) (io.ReadCloser, error) {
	socket, err := monitor.SocketPath(home)
	if err != nil {
		return nil, err
	}
	target := fmt.Sprintf("http://debug/?count=%d", maxFrames)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, http.NoBody)
	if err != nil {
		return nil, err
	}
	response, err := monitor.NewClient(socket).Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		return nil, errors.Join(errStream, response.Body.Close())
	}
	return response.Body, nil
}

func createDirectory() (string, error) {
	directory, err := os.MkdirTemp("", "otel-tool-")
	if err != nil {
		return "", err
	}
	probe := filepath.Join(directory, "probe")
	if err := os.Mkdir(probe, 0o700); err != nil {
		return "", err
	}
	content := "amber\nindigo\n" + fileMarker + "\n"
	return directory, os.WriteFile(filepath.Join(probe, "sample.txt"), []byte(content), 0o600)
}

// readFrame returns nil for a valid frame without tool calls of the session.
// It returns [io.EOF] only if the stream ends between frames.
func readFrame(reader *bufio.Reader, selector *Selector) (*sample, error) {
	line, err := reader.ReadString('\n')
	if err != nil {
		if line == "" {
			return nil, err
		}
		return nil, io.ErrUnexpectedEOF
	}
	header := frameHeader.FindStringSubmatch(line)
	if header == nil {
		return nil, errStream
	}
	signal, ok := otlp.ParseSignal(header[1])
	if !ok {
		return nil, errStream
	}
	body, err := reader.ReadString('\n')
	if err != nil {
		return nil, io.ErrUnexpectedEOF
	}
	payload, err := otlp.Decode([]byte(strings.TrimSuffix(body, "\n")))
	if err != nil {
		return nil, err
	}
	selected, err := selector.Select(signal, payload)
	if err != nil || selected == nil {
		return nil, err
	}
	return &sample{Source: "masked-debug", Signal: signal, Status: header[2], Payload: selected}, nil
}

// store links a complete file into place, so that readers never see a partial sample.
func store(directory, name string, selected *sample) (err error) {
	data, err := json.Marshal(selected, json.Deterministic(true), jsontext.WithIndent("  "))
	if err != nil {
		return err
	}
	staging, err := os.MkdirTemp(directory, ".writing-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(staging)) }()
	file := filepath.Join(staging, name)
	if err := os.WriteFile(file, append(data, '\n'), 0o600); err != nil {
		return err
	}
	return os.Link(file, filepath.Join(directory, name))
}
