package proxy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"syscall"
)

// ListenError describes a failed bind using only the address and a known cause.
type ListenError struct {
	// Denied means that the account may not use the port, even if it is free.
	Denied  bool
	message string
}

func (e *ListenError) Error() string {
	return e.message
}

// Listen opens a TCP port on a loopback address. Its error is always a [*ListenError].
func Listen(ctx context.Context, host string, port int) (net.Listener, error) {
	address := net.JoinHostPort(host, strconv.Itoa(port))
	listener, err := new(net.ListenConfig).Listen(ctx, "tcp", address)
	if err != nil {
		return nil, newListenError(address, err)
	}
	return listener, nil
}

func newListenError(address string, err error) *ListenError {
	switch {
	case errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM):
		return &ListenError{Denied: true, message: fmt.Sprintf(
			"cannot listen on %s: permission denied; choose a permitted port for both client and proxy", address,
		)}
	case errors.Is(err, syscall.EADDRINUSE):
		return &ListenError{message: fmt.Sprintf(
			"cannot listen on %s: port already in use; stop the other listener or select another port", address,
		)}
	default:
		return &ListenError{message: fmt.Sprintf("cannot listen on %s; check the local network configuration", address)}
	}
}
