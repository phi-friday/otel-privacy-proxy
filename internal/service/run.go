package service

import (
	"context"
	"errors"
	"net"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/phi-friday/otel-privacy-proxy/internal/alias"
	"github.com/phi-friday/otel-privacy-proxy/internal/monitor"
	"github.com/phi-friday/otel-privacy-proxy/internal/proxy"
)

const (
	systemLog = "/usr/bin/log"
	// maxEmitting bounds the log processes. More events are dropped rather than delay forwarding.
	maxEmitting = 4
)

// eventLog writes sanitized events to the public system log.
type eventLog struct {
	run   runner
	slots chan struct{}
	tasks sync.WaitGroup
}

func newEventLog(run runner) *eventLog {
	return &eventLog{run: run, slots: make(chan struct{}, maxEmitting)}
}

func (l *eventLog) emit(message string) {
	select {
	case l.slots <- struct{}{}:
	default:
		return
	}
	level := "default"
	if strings.HasPrefix(message, "[ERROR]") {
		level = "error"
	}
	l.tasks.Go(func() {
		defer func() { <-l.slots }()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		// Forwarding continues without a working log, and there is nowhere else to report it.
		_, _ = l.run(ctx, command{name: systemLog, args: []string{
			"emit", "--subsystem", label, "--type", level, "--public", message,
		}})
	})
}

// Run is the process that launchd starts. It reports failures to the system log,
// so the returned error only has to set the exit status.
func (m *Manager) Run(ctx context.Context, config proxy.Config, activated bool) error {
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	events := newEventLog(m.run)
	defer events.tasks.Wait()
	err := m.serve(ctx, config, activated, events)
	if err != nil {
		events.emit("[ERROR] " + err.Error())
	}
	return err
}

// serve returns only errors that are safe for the public log.
func (m *Manager) serve(ctx context.Context, config proxy.Config, activated bool, events *eventLog) error {
	errConfig := errors.New("cannot start proxy; check configuration and certificates")
	if config.ForwardTo == "" || config.LogPreview || (activated && (config.Port != proxy.HTTPSPort || config.Domain == "")) {
		return errConfig
	}
	p, err := proxy.New(config, proxy.Options{
		Home:    m.home,
		Dual:    activated,
		Monitor: monitor.New(m.home, events.emit),
	})
	if errors.Is(err, alias.ErrKey) {
		return err
	}
	if err != nil {
		return errConfig
	}
	listeners, err := m.openListeners(ctx, config.Port, activated)
	if err != nil {
		return err
	}
	if p.Serve(ctx, listeners...) != nil {
		return errors.New("proxy stopped unexpectedly")
	}
	return nil
}

func (m *Manager) openListeners(ctx context.Context, port int, activated bool) ([]net.Listener, error) {
	if !activated {
		listener, err := m.listen(ctx, proxy.Host, port)
		return []net.Listener{listener}, err
	}
	files, err := launchdSockets(socketName)
	if err == nil {
		var listeners []net.Listener
		if listeners, err = adoptSockets(files, port); err == nil {
			return listeners, nil
		}
	}
	return nil, errors.New("cannot start proxy with the launchd sockets")
}
