// Package service manages the proxy as a macOS launchd job.
package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"syscall"

	"github.com/phi-friday/otel-privacy-proxy/internal/proxy"
)

// Manager installs and controls the launchd job of one account.
type Manager struct {
	stdin       io.Reader
	stdout      io.Writer
	stderr      io.Writer
	interactive bool

	home       string
	userName   string
	uid        int
	executable string

	// Tests replace the system.
	run         runner
	listen      func(ctx context.Context, host string, port int) (net.Listener, error)
	library     string // Holds LaunchDaemons and its staging directory.
	systemOwner int    // Owner of files created with sudo.
}

// Home returns the login account's home directory.
// It rejects a different HOME, which would create a second alias key.
func Home() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", errors.New("cannot find the home directory")
	}
	if runtime.GOOS != "darwin" {
		return home, nil
	}
	account, err := user.Current()
	if err != nil || account.HomeDir != home {
		return "", errors.New("HOME must be the login account's home directory")
	}
	return home, nil
}

// NewManager returns a manager for the current account.
// Install asks for missing settings and confirmation only if interactive is set.
func NewManager(stdin io.Reader, stdout, stderr io.Writer, interactive bool) (*Manager, error) {
	if runtime.GOOS != "darwin" {
		return nil, errors.New("service management requires macOS")
	}
	home, err := Home()
	if err != nil {
		return nil, err
	}
	account, err := user.Current()
	if err != nil {
		return nil, errors.New("cannot identify the login account")
	}
	if os.Getuid() == 0 {
		return nil, errors.New("run as the login user, not with sudo")
	}
	executable, err := os.Executable()
	if err != nil {
		return nil, errors.New("cannot find the proxy executable")
	}
	return &Manager{
		stdin:       stdin,
		stdout:      stdout,
		stderr:      stderr,
		interactive: interactive,
		home:        home,
		userName:    account.Username,
		uid:         os.Getuid(),
		executable:  executable,
		run:         execute,
		listen:      proxy.Listen,
		library:     "/Library",
	}, nil
}

// lock prevents concurrent service changes by this account. Closing the file releases it.
// The file itself stays, because removing it would let two processes lock different files.
func (m *Manager) lock() (io.Closer, error) {
	path := filepath.Join(m.home, "."+label+".lock")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, errors.New("cannot lock service settings; check home directory permissions")
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errors.New("another service change is in progress; retry when it finishes")
		}
		return nil, errors.New("cannot lock service settings")
	}
	return file, nil
}

// Status prints the state of the registered job.
func (m *Manager) Status(ctx context.Context) error {
	installed, err := m.daemonInstalled()
	if err != nil {
		return err
	}
	target := m.agentTarget()
	if installed {
		target = m.daemonTarget()
	}
	lines := m.jobInfo(ctx, target)
	if lines == nil {
		return errors.New("the proxy service is not loaded")
	}
	if installed {
		fmt.Fprintf(m.stdout, "LaunchDaemon (HTTPS %d)\n", proxy.HTTPSPort)
	}
	for _, line := range lines {
		fmt.Fprintln(m.stdout, line)
	}
	return nil
}

// Restart restarts the registered job.
func (m *Manager) Restart(ctx context.Context) error {
	return m.change(ctx, m.restartAgent, m.restartDaemon)
}

// Uninstall stops the registered job and removes its registration.
func (m *Manager) Uninstall(ctx context.Context) error {
	return m.change(ctx, m.uninstallAgent, m.uninstallDaemon)
}

func (m *Manager) change(ctx context.Context, agent, daemon func(context.Context) error) (err error) {
	lock, err := m.lock()
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	installed, err := m.daemonInstalled()
	if err != nil {
		return err
	}
	if installed {
		return daemon(ctx)
	}
	return agent(ctx)
}

// Logs prints recent service events, or follows new ones.
func (m *Manager) Logs(ctx context.Context, follow bool) error {
	args := []string{"show", "--last", "15m"}
	if follow {
		args = []string{"stream"}
	}
	args = append(args, "--style", "compact", "--predicate", fmt.Sprintf("subsystem == %q", label))
	shown, err := m.run(ctx, command{name: systemLog, args: args, stdout: m.stdout, stderr: m.stderr})
	if err != nil || shown.code != 0 {
		return errors.New("cannot read the system log")
	}
	return nil
}

func ownedBy(info fs.FileInfo, uid int) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == uid
}
