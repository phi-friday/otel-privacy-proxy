package service

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/phi-friday/otel-privacy-proxy/internal/proxy"
)

const activatedAddresses = "127.0.0.1:443, [::1]:443"

var errCancelled = errors.New("installation cancelled")

// Install registers the proxy to start at login. A zero port is unset.
// If the account may not listen on HTTPS port 443, it offers a system job with activated sockets.
func (m *Manager) Install(ctx context.Context, config proxy.Config) (err error) {
	if config.LogPreview {
		return errors.New("--log-preview is not available for a service")
	}
	if err := m.checkUnregistered(); err != nil {
		return err
	}
	config, err = config.WithGeneratedCertificate()
	if err != nil {
		return err
	}
	activated := false
	if m.interactive {
		var confirmed bool
		config, activated, confirmed, err = m.review(ctx, config)
		if err != nil || !confirmed {
			return err
		}
	}
	if config.ForwardTo == "" {
		return errors.New("--forward-to is required")
	}
	if config.Port == 0 {
		config.Port = proxy.DefaultPort
	}

	// The prompts can stay open for long, so check again under the lock.
	lock, err := m.lock()
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	if err := m.checkUnregistered(); err != nil {
		return err
	}
	if _, err := proxy.New(config, proxy.Options{Home: m.home, Dual: activated}); err != nil {
		return err
	}
	help, err := m.run(ctx, command{name: systemLog, args: []string{"help", "emit"}})
	if err != nil || !strings.Contains(help.stdout+help.stderr, "--public") {
		return errors.New("this Mac must support /usr/bin/log emit --public")
	}
	if activated {
		program, err := m.program(CommandRunActivated, config)
		if err != nil {
			return err
		}
		return m.installDaemon(ctx, program)
	}
	if err := m.probe(ctx, proxy.Host, config.Port); err != nil {
		return err
	}
	program, err := m.program(CommandRun, config)
	if err != nil {
		return err
	}
	return m.installAgent(ctx, program)
}

func (m *Manager) checkUnregistered() error {
	installed, err := m.daemonInstalled()
	if err != nil {
		return err
	}
	if _, err := os.Lstat(m.agentPlist()); installed || !errors.Is(err, fs.ErrNotExist) {
		return errors.New("proxy already registered; uninstall it before changing settings")
	}
	return nil
}

// probe tests permission and occupancy without handling requests or contacting the collector.
func (m *Manager) probe(ctx context.Context, host string, port int) error {
	listener, err := m.listen(ctx, host, port)
	if err != nil {
		return err
	}
	return listener.Close()
}

// program returns the job's command line. It has the resolved certificate, so that
// certificates issued later cannot change the protocol of an installed service.
func (m *Manager) program(subcommand string, config proxy.Config) ([]string, error) {
	program := []string{
		m.executable, subcommand,
		"--port", strconv.Itoa(config.Port),
		"--forward-to", config.ForwardTo,
	}
	if config.Domain == "" {
		return program, nil
	}
	cert, err := absolute(config.Cert)
	if err != nil {
		return nil, err
	}
	key, err := absolute(config.Key)
	if err != nil {
		return nil, err
	}
	return append(program, "--domain", config.Domain, "--cert", cert, "--key", key), nil
}

// absolute keeps symlinks that are followed by '..' intact, which filepath.Abs would not.
func absolute(path string) (string, error) {
	if filepath.IsAbs(path) {
		return path, nil
	}
	directory, err := os.Getwd()
	if err != nil {
		return "", errors.New("cannot find the working directory")
	}
	return directory + "/" + path, nil
}

type prompter struct {
	input  *bufio.Reader
	output io.Writer
}

func (p prompter) ask(question string) (string, error) {
	fmt.Fprint(p.output, question)
	line, err := p.input.ReadString('\n')
	if err != nil && line == "" {
		return "", errCancelled
	}
	return strings.TrimSpace(line), nil
}

// review asks for missing settings and shows the result for confirmation.
func (m *Manager) review(ctx context.Context, config proxy.Config) (reviewed proxy.Config, activated, confirmed bool, err error) {
	prompt := prompter{bufio.NewReader(m.stdin), m.stderr}
	if config.ForwardTo == "" {
		if config.ForwardTo, err = prompt.ask("OTLP collector base URL: "); err != nil {
			return config, false, false, err
		}
	}
	target, err := proxy.ParseCollector(config.ForwardTo)
	if err != nil {
		return config, false, false, err
	}
	// A path can identify the tenant, so only show that there is one.
	path := ""
	if target.Path != "" && target.Path != "/" {
		path = "/…"
	}
	fmt.Fprintf(m.stderr, "Forward to: %s://%s%s\n", target.Scheme, target.Host, path)
	if config.Port == 0 {
		if config.Port, err = askPort(prompt, target); err != nil {
			return config, false, false, err
		}
	}
	credentials, err := proxy.LoadCredentials(config)
	if err != nil {
		return config, false, false, err
	}
	if credentials != nil && config.Port == proxy.HTTPSPort {
		if activated, err = m.needsActivation(ctx); err != nil {
			return config, false, false, err
		}
	}
	if proxy.IsSelf(target, config.Port, activated) {
		return config, false, false, errors.New("the collector points back to the proxy; choose a different local port")
	}

	bind := fmt.Sprintf("%s:%d", proxy.Host, config.Port)
	question := "Install this LaunchAgent? [y/N] "
	if activated {
		bind = activatedAddresses
		question = "Port 443 requires macOS socket activation. " +
			"Install a system LaunchDaemon running as your account (sudo required)? [y/N] "
	}
	fmt.Fprintf(m.stderr, "Local bind: %s\n", bind)
	if credentials != nil {
		fmt.Fprintf(m.stderr, "Client endpoint: https://%s:%d (TLS certificate and key checked)\n", credentials.Hostname, config.Port)
	} else {
		fmt.Fprintf(m.stderr, "Client endpoint: http://%s (no TLS certificate)\n", bind)
	}
	answer, err := prompt.ask(question)
	if err != nil {
		return config, false, false, err
	}
	answer = strings.ToLower(answer)
	return config, activated, answer == "y" || answer == "yes", nil
}

func askPort(prompt prompter, target *url.URL) (int, error) {
	question := "Local port (443 or 4318): "
	suggestion := proxy.CollectorPort(target)
	suggested := proxy.IsListenPort(suggestion) && !proxy.IsSelf(target, suggestion, false)
	if suggested {
		question = fmt.Sprintf("Local port (443 or 4318) [%d]: ", suggestion)
	}
	answer, err := prompt.ask(question)
	if err != nil {
		return 0, err
	}
	if answer == "" && suggested {
		return suggestion, nil
	}
	port, err := strconv.Atoi(answer)
	if err != nil || !proxy.IsListenPort(port) {
		return 0, errors.New("choose a local port: 443 or 4318")
	}
	return port, nil
}

// needsActivation reports whether only launchd can open port 443.
// A denied bind can hide that the port is in use, so the installation verifies both sockets later.
func (m *Manager) needsActivation(ctx context.Context) (bool, error) {
	err := m.probe(ctx, proxy.Host, proxy.HTTPSPort)
	if err == nil {
		return false, nil
	}
	if !isDenied(err) {
		return false, err
	}
	if err := m.probe(ctx, proxy.HostIPv6, proxy.HTTPSPort); err != nil && !isDenied(err) {
		return false, err
	}
	return true, nil
}

func isDenied(err error) bool {
	failure, ok := errors.AsType[*proxy.ListenError](err)
	return ok && failure.Denied
}
