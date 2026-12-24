package service

import (
	"errors"
	"net"
	"net/netip"
	"os"
	"slices"

	"github.com/phi-friday/otel-privacy-proxy/internal/proxy"
)

// adoptSockets turns inherited descriptors into listeners. It accepts exactly one TCP listener on
// the port for each loopback address, and closes everything if there is any other socket.
func adoptSockets(files []*os.File, port int) (listeners []net.Listener, err error) {
	defer func() {
		// net.FileListener duplicates the descriptors.
		for _, file := range files {
			_ = file.Close()
		}
		if err != nil {
			for _, listener := range listeners {
				_ = listener.Close()
			}
			listeners = nil
		}
	}()
	want := []netip.Addr{netip.MustParseAddr(proxy.Host), netip.MustParseAddr(proxy.HostIPv6)}
	if len(files) != len(want) {
		return nil, errors.New("unexpected launchd socket count")
	}
	for _, file := range files {
		listener, err := net.FileListener(file)
		if err != nil {
			return listeners, errors.New("invalid launchd socket")
		}
		listeners = append(listeners, listener)
		address, ok := listener.Addr().(*net.TCPAddr)
		if !ok || address.Port != port {
			return listeners, errors.New("unexpected launchd socket address")
		}
		index := slices.Index(want, address.AddrPort().Addr())
		if index < 0 {
			return listeners, errors.New("unexpected launchd socket address")
		}
		want = slices.Delete(want, index, index+1)
	}
	return listeners, nil
}
