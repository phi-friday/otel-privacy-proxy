// Package alias replaces private names with stable pseudonyms derived from an installation key.
package alias

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

const (
	keyBytes = 32
	keyMode  = 0o600
)

// ErrKey deliberately omits the cause, which could disclose the key's path.
var ErrKey = errors.New("cannot safely load the installation alias key; check the login HOME and key permissions")

// Load reads the installation key below home, creating it on first use.
// The returned function maps a name to its pseudonym, separately for each kind.
func Load(home string) (func(kind, name string) string, error) {
	key, err := loadKey(home)
	if err != nil {
		return nil, ErrKey
	}
	return func(kind, name string) string {
		digest := hmac.New(sha256.New, key)
		digest.Write([]byte(kind + "\x00" + name))
		return fmt.Sprintf("%s_%x", kind, digest.Sum(nil)[:16])
	}, nil
}

func loadKey(home string) ([]byte, error) {
	if !filepath.IsAbs(home) || slices.Contains(strings.Split(home, "/"), "..") {
		return nil, errors.New("unsafe home path")
	}
	home = filepath.Clean(home)
	if err := checkDirectory(home); err != nil {
		return nil, err
	}
	directory := home
	for _, name := range []string{".config", "otel-privacy-proxy"} {
		directory = filepath.Join(directory, name)
		if err := os.Mkdir(directory, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		if err := checkDirectory(directory); err != nil {
			return nil, err
		}
	}
	path := filepath.Join(directory, "alias.key")
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		if err := publishKey(path); err != nil {
			return nil, err
		}
	}
	return readKey(path)
}

func ownedByUser(info fs.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Getuid()
}

func checkDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || !ownedByUser(info) || info.Mode().Perm()&0o022 != 0 {
		return errors.New("unsafe key directory")
	}
	return nil
}

// publishKey links a complete key into place. A concurrent winner's key is never replaced.
func publishKey(path string) (err error) {
	staging, err := os.MkdirTemp(filepath.Dir(path), ".alias-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(staging)) }()
	// A restrictive umask can remove the owner access needed to use and clean up staging.
	if err := os.Chmod(staging, 0o700); err != nil { //nolint:gosec // G302: a directory needs the execute bit.
		return err
	}
	key := make([]byte, keyBytes)
	_, _ = rand.Read(key) // Documented never to return an error.
	file := filepath.Join(staging, "key")
	if err := os.WriteFile(file, key, keyMode); err != nil {
		return err
	}
	if err := os.Chmod(file, keyMode); err != nil {
		return err
	}
	if err := os.Link(file, path); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return nil
}

func readKey(path string) ([]byte, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	// Compare the whole mode: it must be a regular file without setuid, setgid or sticky bits.
	if mode := info.Mode(); (mode != keyMode && mode != 0o400) || !ownedByUser(info) || info.Size() != keyBytes {
		return nil, errors.New("unsafe key file")
	}
	key := make([]byte, keyBytes)
	if _, err := io.ReadFull(file, key); err != nil {
		return nil, err
	}
	return key, nil
}
