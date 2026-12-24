// SPDX-License-Identifier: Apache-2.0
package harness

import (
	"fmt"
	"net"
	"strconv"
	"syscall"
	"testing"
)

// reservePort picks a free loopback port for a daemon and keeps it until the
// test ends, so that no other process gets it before the daemon listens or
// while the daemon restarts.
//
// The harness holds the port with a socket that is bound but never listens.
// Linux lets a second socket listen on such a port when both set SO_REUSEADDR,
// which Go's net.Listen does, but never hands the port out as a free one.
func reservePort(t testing.TB) (string, error) {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return "", fmt.Errorf("reserve port: socket: %w", err)
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })

	// Bind before setting SO_REUSEADDR: a host with net.ipv4.ip_autobind_reuse
	// on may otherwise pick a port that another harness has reserved.
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		return "", fmt.Errorf("reserve port: bind: %w", err)
	}
	if err := syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1); err != nil {
		return "", fmt.Errorf("reserve port: SO_REUSEADDR: %w", err)
	}
	sa, err := syscall.Getsockname(fd)
	if err != nil {
		return "", fmt.Errorf("reserve port: getsockname: %w", err)
	}
	in4, ok := sa.(*syscall.SockaddrInet4)
	if !ok {
		return "", fmt.Errorf("reserve port: unexpected address %T", sa)
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(in4.Port)), nil
}
