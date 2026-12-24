// Command otel-privacy-proxy masks Claude Code telemetry on this computer before it reaches a collector.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/term"

	"github.com/phi-friday/otel-privacy-proxy/internal/capture"
	"github.com/phi-friday/otel-privacy-proxy/internal/proxy"
	"github.com/phi-friday/otel-privacy-proxy/internal/service"
)

const usage = `Usage:
  otel-privacy-proxy serve [--forward-to URL] [--port 443|4318] [--domain NAME [--cert FILE --key FILE]] [--log-preview]
  otel-privacy-proxy install --forward-to URL [--port 443|4318] [--domain NAME [--cert FILE --key FILE]]
  otel-privacy-proxy trust | untrust [--domain NAME]
  otel-privacy-proxy status | restart | logs [-f] | uninstall
  otel-privacy-proxy debug [--headers] [--logs | --metrics | --traces] [--count N]
  otel-privacy-proxy capture
`

func main() {
	err := run(context.Background(), os.Args[1:])
	switch {
	case err == nil:
	case errors.Is(err, errUsage):
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	default:
		fmt.Fprintf(os.Stderr, "otel-privacy-proxy: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errUsage
	}
	name, args := args[0], args[1:]
	switch name {
	case "serve":
		return serve(ctx, args)
	case "debug":
		return debug(ctx, args)
	case "capture":
		return captureSamples(ctx, args)
	case "trust", "untrust":
		return trust(ctx, name, args)
	case "install", "logs", "status", "restart", "uninstall", service.CommandRun, service.CommandRunActivated:
		return manage(ctx, name, args)
	default:
		return errUsage
	}
}

func serve(ctx context.Context, args []string) error {
	config, err := parseConfig(args)
	if err != nil {
		return err
	}
	if config.Port == 0 {
		config.Port = proxy.DefaultPort
	}
	config, err = config.WithGeneratedCertificate()
	if err != nil {
		return err
	}
	options := proxy.Options{Console: log.New(os.Stdout, "", 0)}
	if config.ForwardTo != "" {
		if options.Home, err = service.Home(); err != nil {
			return err
		}
	}
	p, err := proxy.New(config, options)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	listener, err := proxy.Listen(ctx, proxy.Host, config.Port)
	if err != nil {
		return err
	}
	return p.Serve(ctx, listener)
}

func debug(ctx context.Context, args []string) error {
	options, err := parseDebug(args)
	if err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	return service.Debug(ctx, home, options, os.Stdout, os.Stderr)
}

func captureSamples(ctx context.Context, args []string) error {
	if len(args) > 0 {
		return errUsage
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return capture.Run(ctx, home, os.Stdout)
}

func trust(ctx context.Context, name string, args []string) error {
	domain, err := parseDomain(args)
	if err != nil {
		return err
	}
	manager, err := newManager()
	if err != nil {
		return err
	}
	if name == "untrust" {
		return manager.Untrust(ctx, domain)
	}
	return manager.Trust(ctx, domain)
}

func newManager() (*service.Manager, error) {
	return service.NewManager(os.Stdin, os.Stdout, os.Stderr, term.IsTerminal(int(os.Stdin.Fd())))
}

func manage(ctx context.Context, name string, args []string) error {
	manager, err := newManager()
	if err != nil {
		return err
	}
	switch name {
	case "install", service.CommandRun, service.CommandRunActivated:
		config, err := parseConfig(args)
		if err != nil {
			return err
		}
		if name == "install" {
			return manager.Install(ctx, config)
		}
		return manager.Run(ctx, config, name == service.CommandRunActivated)
	case "logs":
		follow := len(args) == 1 && args[0] == "-f"
		if len(args) > 0 && !follow {
			return errUsage
		}
		return manager.Logs(ctx, follow)
	}
	if len(args) > 0 {
		return errUsage
	}
	switch name {
	case "status":
		return manager.Status(ctx)
	case "restart":
		return manager.Restart(ctx)
	default:
		return manager.Uninstall(ctx)
	}
}
