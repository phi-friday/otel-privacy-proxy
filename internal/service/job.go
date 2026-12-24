package service

import (
	"context"
	"encoding/json/v2"
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/phi-friday/otel-privacy-proxy/internal/proxy"
)

// CommandRun and CommandRunActivated are the subcommands that launchd starts.
const (
	CommandRun          = "run"
	CommandRunActivated = "run-activated"
)

const (
	label      = "local.otel-privacy-proxy"
	socketName = "OTLP"

	launchctl = "/bin/launchctl"
	plutil    = "/usr/bin/plutil"

	// notLoaded is launchctl's exit status for a job that is already unloaded.
	notLoaded = 113
)

var jobSummary = regexp.MustCompile(`^\s*(state|pid|last exit code) = `)

// job is a launchd.plist(5).
type job struct {
	Label                string
	ProgramArguments     []string
	RunAtLoad            bool
	KeepAlive            keepAlive
	ThrottleInterval     int
	Umask                int
	UserName             string                 `json:",omitzero"`
	EnvironmentVariables map[string]string      `json:",omitzero"`
	Sockets              map[string][]jobSocket `json:",omitzero"`
}

type keepAlive struct {
	SuccessfulExit bool
}

type jobSocket struct {
	SockFamily      string
	SockType        string
	SockNodeName    string
	SockServiceName int
}

func newJob(name string, program []string) job {
	return job{
		Label:            name,
		ProgramArguments: program,
		RunAtLoad:        true,
		KeepAlive:        keepAlive{SuccessfulExit: false},
		ThrottleInterval: 30,
		Umask:            0o077,
	}
}

func loopbackSockets() map[string][]jobSocket {
	socket := func(family, host string) jobSocket {
		return jobSocket{SockFamily: family, SockType: "stream", SockNodeName: host, SockServiceName: proxy.HTTPSPort}
	}
	return map[string][]jobSocket{socketName: {socket("IPv4", proxy.Host), socket("IPv6", proxy.HostIPv6)}}
}

func (m *Manager) encodeJob(ctx context.Context, j job) ([]byte, error) {
	data, err := json.Marshal(j)
	if err != nil {
		return nil, err
	}
	converted, err := m.run(ctx, command{
		name: plutil, args: []string{"-convert", "xml1", "-o", "-", "--", "-"}, stdin: data,
	})
	if err != nil || converted.code != 0 {
		return nil, errors.New("cannot create the launchd property list")
	}
	return []byte(converted.stdout), nil
}

// isOwnJob guards against changing a registration that this program did not create.
func isOwnJob(data, name, subcommand string) (job, bool) {
	var j job
	if err := json.Unmarshal([]byte(data), &j); err != nil {
		return j, false
	}
	return j, j.Label == name && slices.Index(j.ProgramArguments, subcommand) == 1
}

// jobInfo returns nil if the job is not loaded.
// The full output is never printed, because it has the environment and the collector URL.
func (m *Manager) jobInfo(ctx context.Context, target string) []string {
	printed, err := m.run(ctx, command{name: launchctl, args: []string{"print", target}})
	if err != nil || printed.code != 0 {
		return nil
	}
	lines := []string{}
	for line := range strings.Lines(printed.stdout) {
		if jobSummary.MatchString(line) {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	return lines
}
