//go:build !darwin || !cgo

package service

import (
	"errors"
	"os"
)

func launchdSockets(string) ([]*os.File, error) {
	return nil, errors.ErrUnsupported
}
