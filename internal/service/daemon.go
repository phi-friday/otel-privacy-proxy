package service

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/phi-friday/otel-privacy-proxy/internal/monitor"
	"github.com/phi-friday/otel-privacy-proxy/internal/proxy"
)

const (
	readyTimeout  = 8 * time.Second
	readyInterval = 100 * time.Millisecond
)

var stagingSuffix = regexp.MustCompile(`^[a-zA-Z0-9]{8}$`)

func (m *Manager) daemonLabel() string {
	return fmt.Sprintf("%s.https.%d", label, m.uid)
}

func (m *Manager) daemonTarget() string {
	return "system/" + m.daemonLabel()
}

func (m *Manager) daemonPlist() string {
	return filepath.Join(m.library, "LaunchDaemons", m.daemonLabel()+".plist")
}

func (m *Manager) daemonInstalled() (bool, error) {
	info, err := os.Lstat(m.daemonPlist())
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil || !info.Mode().IsRegular() || !ownedBy(info, m.systemOwner) || info.Mode().Perm()&0o022 != 0 {
		return false, errors.New("unsafe LaunchDaemon registration; check ownership and permissions")
	}
	return true, nil
}

// admin runs a fixed system tool with sudo. The proxy itself never runs as root.
// It ignores cancellation, because a killed tool would leave the system in an unknown state.
func (m *Manager) admin(ctx context.Context, stdin []byte, name string, args ...string) (string, error) {
	done, err := m.run(context.WithoutCancel(ctx), command{
		name:   "/usr/bin/sudo",
		args:   append([]string{"--", name}, args...),
		env:    []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin"},
		stdin:  stdin,
		stderr: m.stderr,
	})
	unloaded := args[0] == "bootout" && done.code == notLoaded
	if err != nil || (done.code != 0 && !unloaded) {
		return "", errors.New("LaunchDaemon operation failed; check administrator authorization and service logs")
	}
	return done.stdout, nil
}

func (m *Manager) installDaemon(ctx context.Context, program []string) (err error) {
	j := newJob(m.daemonLabel(), program)
	j.UserName = m.userName
	j.EnvironmentVariables = map[string]string{"HOME": m.home}
	j.Sockets = loopbackSockets()
	xml, err := m.encodeJob(ctx, j)
	if err != nil {
		return err
	}

	// From here on, an interrupt must undo the installation instead of ending the process.
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	directory, err := m.stageDirectory(ctx)
	if err != nil {
		return err
	}
	staging := filepath.Join(directory, "job.plist")
	defer func() {
		_, removeFile := m.admin(ctx, nil, "/bin/rm", "-f", staging)
		_, removeDirectory := m.admin(ctx, nil, "/bin/rmdir", directory)
		if removeFile != nil || removeDirectory != nil {
			fmt.Fprintf(m.stderr, "Warning: could not remove temporary LaunchDaemon files in %s.\n", directory)
		}
	}()
	if _, err := m.admin(ctx, xml, "/usr/bin/tee", staging); err != nil {
		return err
	}
	if _, err := m.admin(ctx, nil, "/bin/chmod", "600", staging); err != nil {
		return err
	}
	if err := m.startDaemon(ctx, staging); err != nil {
		return err
	}
	fmt.Fprintf(m.stdout, "LaunchDaemon ready on %s. Live debug verified.\n", activatedAddresses)
	return nil
}

// stageDirectory creates a private directory outside LaunchDaemons.
// An interrupted installation must never enable a job at boot.
func (m *Manager) stageDirectory(ctx context.Context) (string, error) {
	prefix := filepath.Join(m.library, "."+m.daemonLabel()+".")
	output, err := m.admin(ctx, nil, "/usr/bin/mktemp", "-d", prefix+"XXXXXXXX")
	if err != nil {
		return "", err
	}
	directory := strings.TrimSpace(output)
	suffix, ok := strings.CutPrefix(directory, prefix)
	if !ok || !stagingSuffix.MatchString(suffix) {
		return "", errors.New("invalid LaunchDaemon staging path")
	}
	info, err := os.Lstat(directory)
	if err != nil || !info.IsDir() || !ownedBy(info, m.systemOwner) || info.Mode().Perm()&0o077 != 0 {
		return "", errors.New("unsafe LaunchDaemon staging directory")
	}
	return directory, nil
}

// startDaemon enables the job at boot only after the running job proves that it works.
func (m *Manager) startDaemon(ctx context.Context, staging string) error {
	if ctx.Err() != nil {
		return errCancelled
	}
	if _, err := m.admin(ctx, nil, launchctl, "bootstrap", "system", staging); err != nil {
		return fmt.Errorf("LaunchDaemon registration failed; check port %d and administrator authorization", proxy.HTTPSPort)
	}
	err := m.waitForDaemon(ctx)
	if err == nil {
		// A hard link is atomic and never replaces an existing file.
		_, err = m.admin(ctx, nil, "/bin/ln", "-h", staging, m.daemonPlist())
	}
	if err == nil {
		return nil
	}
	if _, unload := m.admin(ctx, nil, launchctl, "bootout", m.daemonTarget()); unload != nil {
		return fmt.Errorf("installation failed; cannot unload %s; ask an administrator to stop it", m.daemonTarget())
	}
	return err
}

func (m *Manager) waitForDaemon(ctx context.Context) error {
	deadline, cancel := context.WithTimeout(ctx, readyTimeout)
	defer cancel()
	// launchd has no readiness event for a job, so poll its state.
	ticker := time.NewTicker(readyInterval)
	defer ticker.Stop()
	for {
		lines := m.jobInfo(deadline, m.daemonTarget())
		if m.isReady(deadline, lines) {
			return nil
		}
		if hasExited(lines) {
			break
		}
		select {
		case <-ticker.C:
			continue
		case <-deadline.Done():
		}
		break
	}
	if ctx.Err() != nil {
		return errCancelled
	}
	return fmt.Errorf(`LaunchDaemon did not confirm %d and debug readiness; check "logs"`, proxy.HTTPSPort)
}

func hasExited(lines []string) bool {
	running := slices.ContainsFunc(lines, func(line string) bool { return strings.HasPrefix(line, "pid = ") })
	return !running && slices.ContainsFunc(lines, func(line string) bool {
		code, ok := strings.CutPrefix(line, "last exit code = ")
		return ok && code != "" && code[0] >= '1' && code[0] <= '9'
	})
}

// isReady reports whether the process that launchd started also answers on the debug socket.
func (m *Manager) isReady(ctx context.Context, lines []string) bool {
	socket, err := monitor.SocketPath(m.home)
	if err != nil {
		return false // The directory may not exist on the first attempts.
	}
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodHead, "http://debug/", http.NoBody)
	if err != nil {
		return false
	}
	response, err := monitor.NewClient(socket).Do(request)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	return response.StatusCode == http.StatusNoContent && slices.Contains(lines, "pid = "+response.Header.Get(monitor.PIDHeader))
}

func (m *Manager) checkDaemon(ctx context.Context) error {
	data, err := m.admin(ctx, nil, plutil, "-convert", "json", "-o", "-", "--", m.daemonPlist())
	if err != nil {
		return err
	}
	if j, ok := isOwnJob(data, m.daemonLabel(), CommandRunActivated); !ok || j.UserName != m.userName {
		return errors.New("unrecognized LaunchDaemon; refusing to modify it")
	}
	return nil
}

func (m *Manager) restartDaemon(ctx context.Context) error {
	if err := m.checkDaemon(ctx); err != nil {
		return err
	}
	_, err := m.admin(ctx, nil, launchctl, "kickstart", "-k", m.daemonTarget())
	return err
}

func (m *Manager) uninstallDaemon(ctx context.Context) error {
	if err := m.checkDaemon(ctx); err != nil {
		return err
	}
	if _, err := m.admin(ctx, nil, launchctl, "bootout", m.daemonTarget()); err != nil {
		return err
	}
	if _, err := m.admin(ctx, nil, "/bin/rm", m.daemonPlist()); err != nil {
		return err
	}
	fmt.Fprintln(m.stdout, "Proxy LaunchDaemon removed.")
	return nil
}
