package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/phi-friday/otel-privacy-proxy/internal/otlp"
	"github.com/phi-friday/otel-privacy-proxy/internal/proxy"
	"github.com/phi-friday/otel-privacy-proxy/internal/service"
	"github.com/phi-friday/otel-privacy-proxy/internal/testkit"
)

func TestParseConfig(t *testing.T) {
	got, err := parseConfig(strings.Fields("--port=443 --forward-to https://host --domain a.test --cert c --key k --log-preview"))
	want := proxy.Config{Port: 443, ForwardTo: "https://host", Domain: "a.test", Cert: "c", Key: "k", LogPreview: true}
	if err != nil || got != want {
		t.Errorf("parseConfig() = %+v, %v", got, err)
	}
	if got, err := parseConfig(nil); err != nil || got != (proxy.Config{}) {
		t.Errorf("parseConfig(nil) = %+v, %v", got, err)
	}
	for _, args := range [][]string{
		{"--port", "0"},
		{"--port", "80"},
		{"--port", "443x"},
		{"--port", "65536"},
		{"--domain", ""},
		{"--forward-to"},
		{"--unknown", "secret"},
		{"secret"},
	} {
		if _, err := parseConfig(args); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("parseConfig(%q) error = %v", args, err)
		}
	}
}

func TestParseDebug(t *testing.T) {
	got, err := parseDebug([]string{"--headers", "--logs", "--count", "2"})
	if want := (service.DebugOptions{Signal: otlp.Logs, Headers: true, Count: 2}); err != nil || got != want {
		t.Errorf("parseDebug() = %+v, %v", got, err)
	}
	for _, args := range [][]string{{"--count", "0"}, {"--count", "1.4"}, {"--metrics", "--logs"}, {"--unknown"}} {
		if _, err := parseDebug(args); !errors.Is(err, errUsage) {
			t.Errorf("parseDebug(%q) error = %v", args, err)
		}
	}
}

func TestUnknownCommands(t *testing.T) {
	for _, args := range [][]string{nil, {"unknown"}, {"capture", "extra"}} {
		if err := run(t.Context(), args); !errors.Is(err, errUsage) {
			t.Errorf("run(%q) = %v", args, err)
		}
	}
}

// issue runs generate-certs.sh with a private home and returns its exit status.
func issue(t *testing.T, home string, args ...string) int {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "../../generate-certs.sh", args...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + os.Getenv("XDG_CONFIG_HOME")}
	output, err := cmd.CombinedOutput()
	if cmd.ProcessState == nil {
		t.Fatalf("cannot run the script: %v: %s", err, output)
	}
	return cmd.ProcessState.ExitCode()
}

func TestIssuedCertificatesAreSelectedAndLoaded(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	// The issuer and the proxy must both let the filesystem resolve a symlink before '..'.
	testkit.Must(t, os.MkdirAll(filepath.Join(home, "other/nested"), 0o700))
	testkit.Must(t, os.Symlink(filepath.Join(home, "other/nested"), filepath.Join(home, "link")))
	t.Setenv("XDG_CONFIG_HOME", home+"/link/../custom config")

	for _, args := range [][]string{{}, {"a.test", "b.test"}, {"../a.test"}, {"127.0.0.1"}, {"a.test,DNS:b.test"}} {
		if status := issue(t, home, args...); status != 2 {
			t.Errorf("generate-certs.sh %q = %d, want 2", args, status)
		}
	}
	if status := issue(t, home, "First.test"); status != 0 {
		t.Fatalf("issue = %d", status)
	}
	if status := issue(t, home, "first.test"); status != 1 {
		t.Errorf("reissue = %d, want 1", status)
	}
	config, err := proxy.Config{}.WithGeneratedCertificate()
	testkit.Must(t, err)
	credentials, err := proxy.LoadCredentials(config)
	testkit.Must(t, err)
	if credentials == nil || credentials.Hostname != "first.test" {
		t.Errorf("credentials = %+v", credentials)
	}
	info, err := os.Stat(filepath.Join(home, "other/custom config/otel-privacy-proxy/certs/first.test/privkey.pem"))
	testkit.Must(t, err)
	if info.Mode() != 0o600 {
		t.Errorf("key mode = %v", info.Mode())
	}
}
