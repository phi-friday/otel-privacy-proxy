package service

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/phi-friday/otel-privacy-proxy/internal/monitor"
	"github.com/phi-friday/otel-privacy-proxy/internal/proxy"
	"github.com/phi-friday/otel-privacy-proxy/internal/testkit"
)

const (
	testDomain = "local.test"
	collector  = "https://collector.invalid/secret"
)

// sandbox is an account in a temporary home. Commands for sudo, launchctl and log are fakes.
// The file tools run for real, but without sudo and only below the temporary directory.
type sandbox struct {
	*Manager

	stdout, stderr strings.Builder

	mu       sync.Mutex
	commands []string
	// exit overrides the status of commands that contain the key.
	exit map[string]int
	// pid is what launchctl reports for a loaded job. Empty means that the job exited.
	pid     string
	logHelp string
}

func newSandbox(t *testing.T) *sandbox {
	t.Helper()
	home := testkit.ShortHome(t)
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	s := &sandbox{exit: map[string]int{}, pid: "317", logHelp: "emit --subsystem --public"}
	library := filepath.Join(home, "SystemLibrary")
	testkit.Must(t, os.MkdirAll(filepath.Join(library, "LaunchDaemons"), 0o700))
	s.Manager = &Manager{
		stdout: &s.stdout, stderr: &s.stderr,
		home: home, userName: "tester", uid: os.Getuid(), executable: "/opt/otel-privacy-proxy",
		run:     s.fakeRun,
		listen:  func(ctx context.Context, host string, _ int) (net.Listener, error) { return proxy.Listen(ctx, host, 0) },
		library: library, systemOwner: os.Getuid(),
	}
	return s
}

func (s *sandbox) fakeRun(ctx context.Context, c command) (result, error) {
	line := c.name + " " + strings.Join(c.args, " ")
	s.mu.Lock()
	s.commands = append(s.commands, line)
	code := 0
	for text, status := range s.exit {
		if strings.Contains(line, text) {
			code = status
		}
	}
	s.mu.Unlock()
	if code != 0 {
		return result{code: code}, nil
	}
	if c.name == "/usr/bin/sudo" {
		c.name, c.args = c.args[1], c.args[2:]
	}
	switch c.name {
	case launchctl:
		if c.args[0] != "print" {
			return result{}, nil
		}
		if s.pid == "" {
			return result{stdout: "\tstate = spawn scheduled\n\tlast exit code = 1\n"}, nil
		}
		return result{stdout: "\tstate = running\n\tpid = " + s.pid + "\n\tenvironment = secret\n"}, nil
	case security:
		return result{}, nil // Never touch the real trust settings.
	case systemLog:
		return result{stderr: s.logHelp, code: 64}, nil
	default:
		return execute(ctx, c)
	}
}

func (s *sandbox) ran(text string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.ContainsFunc(s.commands, func(line string) bool { return strings.Contains(line, text) })
}

func (s *sandbox) answer(input string) {
	s.interactive = true
	s.stdin = strings.NewReader(input)
	s.stderr.Reset()
}

func (s *sandbox) certificate(t *testing.T) (cert, key string) {
	t.Helper()
	cert, key = testkit.Certificate(t, "", testDomain)
	directory := filepath.Join(s.home, ".config/otel-privacy-proxy/certs", testDomain)
	testkit.Must(t, os.MkdirAll(directory, 0o700))
	for _, file := range []string{cert, key} {
		testkit.Must(t, os.Rename(file, filepath.Join(directory, filepath.Base(file))))
	}
	return filepath.Join(directory, "fullchain.pem"), filepath.Join(directory, "privkey.pem")
}

func readJob(t *testing.T, path string) job {
	t.Helper()
	data, err := exec.CommandContext(t.Context(), plutil, "-convert", "json", "-o", "-", path).Output()
	testkit.Must(t, err)
	var j job
	testkit.Must(t, json.Unmarshal(data, &j, json.RejectUnknownMembers(true)))
	return j
}

func assertMissing(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s exists (%v)", path, err)
		}
	}
}

func assertError(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("error = %v, want %q", err, want)
	} else if strings.Contains(err.Error(), "secret") {
		t.Errorf("error discloses an argument: %v", err)
	}
}

func deny(hosts ...string) func(context.Context, string, int) (net.Listener, error) {
	return func(ctx context.Context, host string, port int) (net.Listener, error) {
		if slices.Contains(hosts, host) && port == proxy.HTTPSPort {
			return nil, &proxy.ListenError{Denied: true}
		}
		return proxy.Listen(ctx, host, 0)
	}
}

func TestAgentLifecycle(t *testing.T) {
	s := newSandbox(t)
	testkit.Must(t, s.Install(t.Context(), proxy.Config{ForwardTo: "https://example.invalid/a&b"}))
	path := s.agentPlist()
	j := readJob(t, path)
	want := []string{s.executable, "run", "--port", "4318", "--forward-to", "https://example.invalid/a&b"}
	if j.Label != label || !slices.Equal(j.ProgramArguments, want) || !j.RunAtLoad || j.KeepAlive.SuccessfulExit || j.ThrottleInterval < 10 {
		t.Errorf("job = %+v", j)
	}
	if info, err := os.Stat(path); err != nil || info.Mode() != 0o600 {
		t.Errorf("registration = %v, %v", info, err)
	}
	assertError(t, s.Install(t.Context(), proxy.Config{ForwardTo: collector}), "already registered")

	s.stdout.Reset()
	testkit.Must(t, s.Status(t.Context()))
	if got := s.stdout.String(); got != "state = running\npid = 317\n" {
		t.Errorf("status = %q", got)
	}
	testkit.Must(t, s.Restart(t.Context()))
	if !s.ran("kickstart -k " + s.agentTarget()) {
		t.Error("did not restart the agent")
	}
	s.exit["bootout"] = 1
	assertError(t, s.Uninstall(t.Context()), "cannot unload")
	if _, err := os.Stat(path); err != nil {
		t.Error("removed the registration of a running job")
	}
	s.exit["bootout"] = notLoaded
	testkit.Must(t, s.Uninstall(t.Context()))
	assertMissing(t, path)
	if s.ran("sudo") {
		t.Error("used sudo for a user agent")
	}
}

func TestInstallLeavesNothingBehindOnFailure(t *testing.T) {
	config := proxy.Config{ForwardTo: collector}
	tests := map[string]struct {
		prepare func(s *sandbox)
		config  proxy.Config
		want    string
	}{
		"no collector":   {config: proxy.Config{}, want: "--forward-to"},
		"credentials":    {config: proxy.Config{ForwardTo: "https://secret@example.invalid"}, want: "--forward-to"},
		"log preview":    {config: proxy.Config{ForwardTo: collector, LogPreview: true}, want: "--log-preview"},
		"no certificate": {config: proxy.Config{ForwardTo: collector, Domain: "missing.test"}, want: "no certificate"},
		"no log support": {config: config, want: "log emit", prepare: func(s *sandbox) { s.logHelp = "" }},
		"bootstrap":      {config: config, want: "registration failed", prepare: func(s *sandbox) { s.exit["bootstrap"] = 5 }},
		"plutil":         {config: config, want: "property list", prepare: func(s *sandbox) { s.exit["plutil"] = 1 }},
		"denied port": {
			config: proxy.Config{ForwardTo: collector, Port: 443}, want: "",
			prepare: func(s *sandbox) { s.listen = deny(proxy.Host) },
		},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			s := newSandbox(t)
			if test.prepare != nil {
				test.prepare(s)
			}
			assertError(t, s.Install(t.Context(), test.config), test.want)
			assertMissing(t, s.agentPlist(), s.daemonPlist())
			if s.ran("sudo") {
				t.Error("a headless installation used sudo")
			}
		})
	}
}

func TestInstallReportsAnOccupiedPort(t *testing.T) {
	s := newSandbox(t)
	occupied := testkit.Listen(t)
	defer occupied.Close()
	port := occupied.Addr().(*net.TCPAddr).Port
	s.listen = func(ctx context.Context, host string, _ int) (net.Listener, error) {
		return proxy.Listen(ctx, host, port)
	}
	assertError(t, s.Install(t.Context(), proxy.Config{ForwardTo: collector}), "already in use")
	assertMissing(t, s.agentPlist())
}

func TestInteractiveInstall(t *testing.T) {
	tests := map[string]struct {
		input  string
		config proxy.Config
		// shown must appear in the prompts, and hidden must not.
		shown, hidden []string
		port          string // Empty if nothing may be installed.
		failure       string
	}{
		"accepts the suggested port": {
			input: collector + "\n\ny\n", port: "443",
			shown: []string{"[443]", "Forward to: https://collector.invalid/…", "http://127.0.0.1:443 (no TLS certificate)"},
		},
		"overrides the suggested port": {
			input: "443\nyes\n", config: proxy.Config{ForwardTo: "https://collector.invalid:4318"}, port: "443",
			shown: []string{"[4318]"},
		},
		"reviews explicit settings": {
			input: "n\n", config: proxy.Config{ForwardTo: collector, Port: 4318},
			shown: []string{"127.0.0.1:4318", "[y/N]"}, hidden: []string{"base URL:", "Local port"},
		},
		"never suggests a loop": {
			input: "4318\ny\n", config: proxy.Config{ForwardTo: "http://localhost:4318"},
			hidden: []string{"[4318]", "[y/N]"}, failure: "different local port",
		},
		"rejects missing TLS files before confirmation": {
			input:  "y\n",
			config: proxy.Config{ForwardTo: collector, Port: 4318, Domain: testDomain, Cert: "missing.pem", Key: "secret.pem"},
			hidden: []string{"[y/N]"}, failure: "PEM",
		},
		"requires a supported port": {
			input: "http://collector.invalid:14318\n\ny\n", failure: "443 or 4318",
		},
		"treats end of input as cancellation": {
			input: collector + "\n4318\n", failure: "cancelled",
		},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			s := newSandbox(t)
			s.answer(test.input)
			err := s.Install(t.Context(), test.config)
			if test.failure != "" {
				assertError(t, err, test.failure)
			} else {
				testkit.Must(t, err)
			}
			prompts := s.stderr.String()
			for _, text := range test.shown {
				if !strings.Contains(prompts, text) {
					t.Errorf("prompts lack %q:\n%s", text, prompts)
				}
			}
			for _, text := range append(test.hidden, "secret") {
				if strings.Contains(prompts, text) {
					t.Errorf("prompts show %q:\n%s", text, prompts)
				}
			}
			if test.port == "" {
				assertMissing(t, s.agentPlist(), filepath.Join(s.home, ".config/otel-privacy-proxy/alias.key"))
				return
			}
			if j := readJob(t, s.agentPlist()); j.ProgramArguments[3] != test.port {
				t.Errorf("arguments = %q", j.ProgramArguments)
			}
		})
	}
}

func TestInstalledServiceKeepsItsCertificate(t *testing.T) {
	s := newSandbox(t)
	cert, key := s.certificate(t)
	s.answer("http://collector.invalid:14318\n4318\ny\n")
	testkit.Must(t, s.Install(t.Context(), proxy.Config{}))
	if !strings.Contains(s.stderr.String(), "https://local.test:4318 (TLS certificate") {
		t.Errorf("prompts:\n%s", s.stderr.String())
	}
	want := []string{"--domain", testDomain, "--cert", cert, "--key", key}
	if j := readJob(t, s.agentPlist()); !slices.Equal(j.ProgramArguments[6:], want) {
		t.Errorf("arguments = %q", j.ProgramArguments)
	}
}

// newDaemonSandbox is an account that may not listen on port 443 itself.
func newDaemonSandbox(t *testing.T, input string) *sandbox {
	t.Helper()
	s := newSandbox(t)
	s.certificate(t)
	s.listen = deny(proxy.Host, proxy.HostIPv6)
	s.answer(input)
	return s
}

// answerReadiness makes this process look like the started daemon.
func (s *sandbox) answerReadiness(t *testing.T) {
	t.Helper()
	m := monitor.New(s.home, func(string) {})
	m.Start(t.Context(), proxy.HTTPSPort)
	t.Cleanup(func() { testkit.Must(t, m.Close()) })
	s.pid = strconv.Itoa(os.Getpid())
}

func (s *sandbox) assertNoStaging(t *testing.T) {
	t.Helper()
	entries, err := os.ReadDir(s.library)
	if err != nil || len(entries) != 1 {
		t.Errorf("staging files remain: %v, %v", entries, err)
	}
}

func TestDaemonLifecycle(t *testing.T) {
	s := newDaemonSandbox(t, "y\n")
	s.answerReadiness(t)
	config := proxy.Config{ForwardTo: "https://local.test/secret", Port: 443}
	testkit.Must(t, s.Install(t.Context(), config))
	for _, text := range []string{"Local bind: 127.0.0.1:443, [::1]:443", "sudo required"} {
		if !strings.Contains(s.stderr.String(), text) {
			t.Errorf("prompts lack %q:\n%s", text, s.stderr.String())
		}
	}
	j := readJob(t, s.daemonPlist())
	sockets := []jobSocket{{"IPv4", "stream", "127.0.0.1", 443}, {"IPv6", "stream", "::1", 443}}
	if j.Label != s.daemonLabel() || j.UserName != "tester" || j.EnvironmentVariables["HOME"] != s.home ||
		j.ProgramArguments[1] != "run-activated" || !slices.Equal(j.Sockets["OTLP"], sockets) {
		t.Errorf("job = %+v", j)
	}
	assertMissing(t, s.agentPlist())
	s.assertNoStaging(t)
	if s.ran("bootstrap system " + s.daemonPlist()) {
		t.Error("started the job from its boot registration")
	}
	if s.ran("secret") {
		t.Error("the collector path appeared in a command line")
	}

	testkit.Must(t, s.Restart(t.Context()))
	if !s.ran("sudo -- /bin/launchctl kickstart -k " + s.daemonTarget()) {
		t.Error("did not restart the daemon")
	}
	s.exit["bootout"] = 1
	assertError(t, s.Uninstall(t.Context()), "operation failed")
	if _, err := os.Stat(s.daemonPlist()); err != nil {
		t.Error("removed the registration of a running daemon")
	}
	delete(s.exit, "bootout")
	testkit.Must(t, s.Uninstall(t.Context()))
	assertMissing(t, s.daemonPlist())
}

func TestDaemonNeedsConfirmation(t *testing.T) {
	for _, input := range []string{"n\n", "\n", ""} {
		s := newDaemonSandbox(t, input)
		err := s.Install(t.Context(), proxy.Config{ForwardTo: "https://local.test", Port: 443})
		if (err == nil) != (input != "") {
			t.Errorf("answer %q: %v", input, err)
		}
		if s.ran("sudo") {
			t.Errorf("answer %q used sudo", input)
		}
		assertMissing(t, s.agentPlist(), s.daemonPlist())
	}
}

func TestDaemonRejectsUnusableAddressesBeforeConfirmation(t *testing.T) {
	t.Run("loop over IPv6", func(t *testing.T) {
		s := newDaemonSandbox(t, "y\n")
		err := s.Install(t.Context(), proxy.Config{ForwardTo: "https://[::1]", Port: 443})
		assertError(t, err, "points back to the proxy")
		if s.ran("sudo") || strings.Contains(s.stderr.String(), "[y/N]") {
			t.Error("asked to confirm a loop")
		}
	})
	t.Run("occupied IPv6 port", func(t *testing.T) {
		s := newDaemonSandbox(t, "y\n")
		s.listen = func(_ context.Context, host string, _ int) (net.Listener, error) {
			return nil, &proxy.ListenError{Denied: host == proxy.Host}
		}
		if err := s.Install(t.Context(), proxy.Config{ForwardTo: "https://local.test", Port: 443}); err == nil {
			t.Error("accepted an occupied port")
		}
		if s.ran("sudo") {
			t.Error("used sudo")
		}
	})
}

func TestFailedDaemonIsUnloadedAndNeverEnabledAtBoot(t *testing.T) {
	tests := map[string]struct {
		prepare  func(t *testing.T, s *sandbox)
		want     string
		unloaded bool
	}{
		"bootstrap": {
			func(_ *testing.T, s *sandbox) { s.exit["bootstrap"] = 5 }, "registration failed", false,
		},
		"early exit": {
			func(_ *testing.T, s *sandbox) { s.pid = "" }, "did not confirm 443", true,
		},
		"publication": {
			func(t *testing.T, s *sandbox) { s.answerReadiness(t); s.exit["/bin/ln"] = 1 }, "operation failed", true,
		},
		"publication and unload": {
			func(t *testing.T, s *sandbox) { s.answerReadiness(t); s.exit["/bin/ln"] = 1; s.exit["bootout"] = 1 },
			"cannot unload system/", true,
		},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			s := newDaemonSandbox(t, "y\n")
			test.prepare(t, s)
			assertError(t, s.Install(t.Context(), proxy.Config{ForwardTo: "https://local.test", Port: 443}), test.want)
			if s.ran("bootout") != test.unloaded {
				t.Errorf("unloaded = %t, want %t", !test.unloaded, test.unloaded)
			}
			assertMissing(t, s.agentPlist(), s.daemonPlist())
			s.assertNoStaging(t)
		})
	}
}

func TestInterruptDuringReadinessUndoesTheInstallation(t *testing.T) {
	s := newDaemonSandbox(t, "y\n")
	// The job runs but another process answers, so that readiness never succeeds.
	s.answerReadiness(t)
	s.pid = "1"
	run := s.run
	var once sync.Once
	var competing error
	s.run = func(ctx context.Context, c command) (result, error) {
		if c.name == launchctl {
			once.Do(func() {
				competing = s.Restart(t.Context())
				testkit.Must(t, syscall.Kill(os.Getpid(), syscall.SIGINT))
			})
		}
		return run(ctx, c)
	}
	assertError(t, s.Install(t.Context(), proxy.Config{ForwardTo: "https://local.test", Port: 443}), "cancelled")
	assertError(t, competing, "in progress")
	if !s.ran("bootout " + s.daemonTarget()) {
		t.Error("the interrupted job is still loaded")
	}
	assertMissing(t, s.daemonPlist())
	s.assertNoStaging(t)
	s.answer("y\n")
	testkit.Must(t, s.Install(t.Context(), proxy.Config{ForwardTo: "http://127.0.0.1:14318", Port: 4318}))
}

func TestCleanupFailureDoesNotMisreportAVerifiedDaemon(t *testing.T) {
	s := newDaemonSandbox(t, "y\n")
	s.answerReadiness(t)
	s.exit["/bin/rm -f"] = 1
	testkit.Must(t, s.Install(t.Context(), proxy.Config{ForwardTo: "https://local.test", Port: 443}))
	if !strings.Contains(s.stderr.String(), "Warning: could not remove temporary") {
		t.Errorf("stderr = %q", s.stderr.String())
	}
}

func TestForeignRegistrationsAreNotChanged(t *testing.T) {
	s := newSandbox(t)
	foreign, err := s.encodeJob(t.Context(), newJob(label, []string{"/bin/sleep", "60"}))
	testkit.Must(t, err)
	testkit.Must(t, publishAgent(s.agentPlist(), foreign))
	assertError(t, s.Uninstall(t.Context()), "unrecognized")
	testkit.Must(t, os.WriteFile(s.daemonPlist(), foreign, 0o600))
	assertError(t, s.Uninstall(t.Context()), "unrecognized")
	testkit.Must(t, os.Chmod(s.daemonPlist(), 0o666))
	assertError(t, s.Uninstall(t.Context()), "unsafe")
	if s.ran("bootout") {
		t.Error("unloaded a foreign job")
	}
}

func TestLogsShowOnlyTheProxySubsystem(t *testing.T) {
	s := newSandbox(t)
	for follow, mode := range map[bool]string{false: "show --last 15m", true: "stream"} {
		_ = s.Logs(t.Context(), follow) // The fake log command always fails.
		if !s.ran(systemLog + " " + mode + ` --style compact --predicate subsystem == "local.otel-privacy-proxy"`) {
			t.Errorf("commands = %q", s.commands)
		}
	}
}

func TestRunForwardsAndReportsToTheSystemLog(t *testing.T) {
	s := newSandbox(t)
	listener := testkit.Listen(t)
	s.listen = func(context.Context, string, int) (net.Listener, error) { return listener, nil }
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx, proxy.Config{Port: 4318, ForwardTo: "http://127.0.0.1:1/secret"}, false) }()

	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+listener.Addr().String()+"/v1/logs", strings.NewReader(`{}`))
	testkit.Must(t, err)
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	testkit.Must(t, err)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusBadGateway {
		t.Errorf("status = %d", response.StatusCode)
	}
	stop()
	testkit.Must(t, <-done)
	assertError(t, Debug(t.Context(), s.home, DebugOptions{}, io.Discard, io.Discard), "unavailable")
	for _, want := range []string{
		"emit --subsystem local.otel-privacy-proxy --type default --public [INFO] Proxy started port=4318",
		"--type error --public [ERROR] POST /v1/logs → no response",
	} {
		if !s.ran(want) {
			t.Errorf("events lack %q: %q", want, s.commands)
		}
	}
	if s.ran("secret") {
		t.Error("an event discloses the collector")
	}
}

func TestRunFailuresAreSafeForThePublicLog(t *testing.T) {
	cert, key := testkit.Certificate(t, "", testDomain)
	valid := proxy.Config{Port: 443, ForwardTo: collector, Domain: testDomain, Cert: cert, Key: key}
	missing := valid
	missing.Key = "secret.pem"
	tests := map[string]struct {
		config    proxy.Config
		activated bool
		want      string
	}{
		"no collector":       {proxy.Config{Port: 4318}, false, "configuration and certificates"},
		"missing key":        {missing, true, "configuration and certificates"},
		"HTTP on activation": {proxy.Config{Port: 443, ForwardTo: collector}, true, "configuration and certificates"},
		// This process is not a launchd job, so it must fail rather than bind the port itself.
		"no launchd sockets": {valid, true, "launchd sockets"},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			s := newSandbox(t)
			s.listen = func(context.Context, string, int) (net.Listener, error) {
				t.Error("tried to bind a port")
				return nil, io.ErrUnexpectedEOF
			}
			assertError(t, s.Run(t.Context(), test.config, test.activated), test.want)
			if !s.ran("--type error --public [ERROR]") || s.ran("secret") {
				t.Errorf("events = %q", s.commands)
			}
		})
	}
}

// issueCA issues the certificate of the sandbox with the real script and returns its CA.
func (s *sandbox) issueCA(t *testing.T) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "../../generate-certs.sh", testDomain)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("issue: %v: %s", err, output)
	}
	return filepath.Join(s.home, ".config/otel-privacy-proxy/ca", testDomain, "root-ca.pem")
}

func TestTrustRegistersOnlyTheIssuedCAForTLS(t *testing.T) {
	s := newSandbox(t)
	ca := s.issueCA(t)
	keychain := filepath.Join(s.home, "Library/Keychains/login.keychain-db")
	testkit.Must(t, s.Trust(t.Context(), ""))
	if want := "/usr/bin/security add-trusted-cert -r trustRoot -p ssl -k " + keychain + " " + ca; !slices.Equal(s.commands, []string{want}) {
		t.Errorf("commands = %q, want %q", s.commands, want)
	}
	output, err := exec.CommandContext(t.Context(), "openssl", "x509", "-in", ca, "-noout", "-fingerprint", "-sha256").Output()
	testkit.Must(t, err)
	_, fingerprint, _ := strings.Cut(strings.TrimSpace(string(output)), "=")
	s.commands = nil
	testkit.Must(t, s.Untrust(t.Context(), testDomain))
	want := "/usr/bin/security delete-certificate -Z " + strings.ReplaceAll(fingerprint, ":", "") + " -t " + keychain
	if !slices.Equal(s.commands, []string{want}) {
		t.Errorf("commands = %q, want %q", s.commands, want)
	}
}

func TestTrustReportsRefusal(t *testing.T) {
	s := newSandbox(t)
	s.issueCA(t)
	s.exit["/usr/bin/security"] = 1
	assertError(t, s.Trust(t.Context(), testDomain), "not trusted")
	assertError(t, s.Untrust(t.Context(), testDomain), "cannot remove")
}

func TestTrustRefusesOtherCAs(t *testing.T) {
	s := newSandbox(t)
	assertError(t, s.Trust(t.Context(), ""), "no certificate")
	assertError(t, s.Trust(t.Context(), "missing.test"), "no certificate")
	cert, _ := s.certificate(t)
	assertError(t, s.Trust(t.Context(), ""), "reissue") // Issued before each domain had its own CA.
	directory := filepath.Join(s.home, ".config/otel-privacy-proxy/ca", testDomain)
	testkit.Must(t, os.MkdirAll(directory, 0o700))
	data, err := os.ReadFile(cert)
	testkit.Must(t, err)
	testkit.Must(t, os.WriteFile(filepath.Join(directory, "root-ca.pem"), data, 0o600))
	assertError(t, s.Trust(t.Context(), ""), "reissue") // Can sign any domain.
	if s.ran("security") {
		t.Errorf("commands = %q", s.commands)
	}
}
