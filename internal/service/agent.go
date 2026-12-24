package service

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

func (m *Manager) agentPlist() string {
	return filepath.Join(m.home, "Library", "LaunchAgents", label+".plist")
}

func (m *Manager) agentDomain() string {
	return fmt.Sprintf("gui/%d", m.uid)
}

func (m *Manager) agentTarget() string {
	return m.agentDomain() + "/" + label
}

func (m *Manager) installAgent(ctx context.Context, program []string) error {
	xml, err := m.encodeJob(ctx, newJob(label, program))
	if err != nil {
		return err
	}
	if err := publishAgent(m.agentPlist(), xml); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return errors.New("a LaunchAgent already exists; not replacing it")
		}
		return errors.New("cannot write the LaunchAgent registration")
	}
	bootstrapped, err := m.run(ctx, command{
		name: launchctl, args: []string{"bootstrap", m.agentDomain(), m.agentPlist()}, stdout: m.stdout, stderr: m.stderr,
	})
	if err != nil || bootstrapped.code != 0 {
		return errors.Join(errors.New("LaunchAgent registration failed"), os.Remove(m.agentPlist()))
	}
	fmt.Fprintln(m.stdout, `LaunchAgent registered. Listening not confirmed. Check "status", and "logs" for a new "Proxy started".`)
	return nil
}

// publishAgent links a complete file into place. It never replaces an existing registration.
func publishAgent(path string, xml []byte) (err error) {
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	staging, err := os.MkdirTemp(directory, "."+label+"-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(staging)) }()
	file := filepath.Join(staging, "agent.plist")
	if err := os.WriteFile(file, xml, 0o600); err != nil {
		return err
	}
	return os.Link(file, path)
}

func (m *Manager) restartAgent(ctx context.Context) error {
	restarted, err := m.run(ctx, command{
		name: launchctl, args: []string{"kickstart", "-k", m.agentTarget()}, stdout: m.stdout, stderr: m.stderr,
	})
	if err != nil || restarted.code != 0 {
		return errors.New("cannot restart the LaunchAgent")
	}
	return nil
}

func (m *Manager) uninstallAgent(ctx context.Context) error {
	path := m.agentPlist()
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || !ownedBy(info, m.uid) {
		return errors.New("no user-owned proxy LaunchAgent found")
	}
	converted, err := m.run(ctx, command{name: plutil, args: []string{"-convert", "json", "-o", "-", "--", path}})
	if err != nil || converted.code != 0 {
		return errors.New("cannot read the LaunchAgent registration")
	}
	if _, ok := isOwnJob(converted.stdout, label, CommandRun); !ok {
		return errors.New("unrecognized LaunchAgent; not removing it")
	}
	unloaded, err := m.run(ctx, command{
		name: launchctl, args: []string{"bootout", m.agentTarget()}, stdout: m.stdout, stderr: m.stderr,
	})
	if err != nil || (unloaded.code != 0 && unloaded.code != notLoaded) {
		return errors.New("cannot unload the LaunchAgent")
	}
	if err := os.Remove(path); err != nil {
		return errors.New("cannot remove the LaunchAgent registration")
	}
	fmt.Fprintln(m.stdout, "Proxy LaunchAgent removed.")
	return nil
}
