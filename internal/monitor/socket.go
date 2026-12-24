package monitor

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

var errUnsafe = errors.New("unsafe debug socket")

// SocketPath returns the debug socket below home after checking that its directory is private.
func SocketPath(home string) (string, error) {
	directory := filepath.Join(home, ".otel-privacy-proxy-run")
	info, err := os.Lstat(directory)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || !ownedByUser(info) || info.Mode().Perm()&0o077 != 0 {
		return "", errUnsafe
	}
	return filepath.Join(directory, "debug.sock"), nil
}

// NewClient returns an HTTP client that connects only to the debug socket. The URL host is ignored.
func NewClient(socketPath string) *http.Client {
	return &http.Client{Transport: &http.Transport{
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: 5 * time.Second,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", socketPath)
		},
	}}
}

func ownedByUser(info fs.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Getuid()
}

// listen opens the debug socket and reports whether it replaced one left by a dead process.
func listen(ctx context.Context, home string) (listener net.Listener, restored bool, err error) {
	if err := os.Mkdir(filepath.Join(home, ".otel-privacy-proxy-run"), 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, false, err
	}
	path, err := SocketPath(home)
	if err != nil {
		return nil, false, err
	}
	old, err := os.Lstat(path)
	switch {
	case err == nil:
		if err := removeStale(ctx, path, old); err != nil {
			return nil, false, err
		}
		restored = true
	case !errors.Is(err, fs.ErrNotExist):
		return nil, false, err
	}
	listener, err = new(net.ListenConfig).Listen(ctx, "unix", path)
	if err != nil {
		return nil, false, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, false, errors.Join(err, listener.Close())
	}
	return listener, restored, nil
}

// removeStale only removes a dead socket owned by this account, never that of a running service.
func removeStale(ctx context.Context, path string, old fs.FileInfo) error {
	if old.Mode().Type() != fs.ModeSocket || !ownedByUser(old) {
		return errUnsafe
	}
	conn, err := new(net.Dialer).DialContext(ctx, "unix", path)
	if err == nil {
		return errors.Join(errUnsafe, conn.Close())
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return err
	}
	current, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !os.SameFile(old, current) {
		return errUnsafe
	}
	return os.Remove(path)
}
