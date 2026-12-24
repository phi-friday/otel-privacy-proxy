package main

import (
	"errors"
	"flag"
	"io"

	"github.com/phi-friday/otel-privacy-proxy/internal/otlp"
	"github.com/phi-friday/otel-privacy-proxy/internal/proxy"
	"github.com/phi-friday/otel-privacy-proxy/internal/service"
)

// errUsage replaces the errors of package flag, which repeat the arguments. A URL may hold credentials.
var errUsage = errors.New("invalid arguments")

func parse(flags *flag.FlagSet, args []string) error {
	flags.SetOutput(io.Discard)
	if err := flags.Parse(args); err != nil || flags.NArg() > 0 {
		return errUsage
	}
	// An empty value is most likely an unset shell variable. Never treat it as an omitted flag,
	// because that could, for example, start HTTP instead of HTTPS.
	empty := false
	flags.Visit(func(f *flag.Flag) { empty = empty || f.Value.String() == "" })
	if empty {
		return errUsage
	}
	return nil
}

func parseConfig(args []string) (proxy.Config, error) {
	var config proxy.Config
	flags := flag.NewFlagSet("", flag.ContinueOnError)
	flags.IntVar(&config.Port, "port", 0, "")
	flags.StringVar(&config.ForwardTo, "forward-to", "", "")
	flags.StringVar(&config.Domain, "domain", "", "")
	flags.StringVar(&config.Cert, "cert", "", "")
	flags.StringVar(&config.Key, "key", "", "")
	flags.BoolVar(&config.LogPreview, "log-preview", false, "")
	if err := parse(flags, args); err != nil {
		return config, err
	}
	invalid := false
	flags.Visit(func(f *flag.Flag) { invalid = invalid || (f.Name == "port" && !proxy.IsListenPort(config.Port)) })
	if invalid {
		return config, errors.New("--port must be 443 or 4318")
	}
	return config, nil
}

func parseDomain(args []string) (string, error) {
	flags := flag.NewFlagSet("", flag.ContinueOnError)
	domain := flags.String("domain", "", "")
	err := parse(flags, args)
	return *domain, err
}

func parseDebug(args []string) (service.DebugOptions, error) {
	var options service.DebugOptions
	flags := flag.NewFlagSet("", flag.ContinueOnError)
	flags.BoolVar(&options.Headers, "headers", false, "")
	flags.IntVar(&options.Count, "count", 0, "")
	selected := map[otlp.Signal]*bool{}
	for _, signal := range []otlp.Signal{otlp.Logs, otlp.Metrics, otlp.Traces} {
		selected[signal] = flags.Bool(string(signal), false, "")
	}
	if err := parse(flags, args); err != nil {
		return options, err
	}
	invalid := false
	flags.Visit(func(f *flag.Flag) { invalid = invalid || (f.Name == "count" && options.Count < 1) })
	for signal, on := range selected {
		if *on {
			invalid = invalid || options.Signal != ""
			options.Signal = signal
		}
	}
	if invalid {
		return options, errUsage
	}
	return options, nil
}
