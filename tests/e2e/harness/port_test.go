// SPDX-License-Identifier: Apache-2.0
package harness

import (
	"errors"
	"net"
	"strconv"
	"syscall"
	"testing"
)

// TestReservePort checks that a daemon can listen on a reserved port, again
// after a restart, and that the kernel gives the port to nobody else meanwhile.
func TestReservePort(t *testing.T) {
	addr, err := reservePort(t)
	if err != nil {
		t.Fatal(err)
	}
	_, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatal(err)
	}

	for _, start := range []string{"first start", "restart"} {
		requireNotHandedOut(t, port)
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			t.Fatalf("%s: listen on the reserved port: %v", start, err)
		}
		conn, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatalf("%s: dial: %v", start, err)
		}
		conn.Close()
		ln.Close()
	}
	requireNotHandedOut(t, port)
}

// requireNotHandedOut asks the kernel for any free port, as net.Listen on port
// 0 does, with port as the only candidate.
func requireNotHandedOut(t *testing.T, port int) {
	t.Helper()
	const ipLocalPortRange = 51 // IP_LOCAL_PORT_RANGE, Linux 6.3+
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	if err := syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1); err != nil {
		t.Fatal(err)
	}
	err = syscall.SetsockoptInt(fd, syscall.IPPROTO_IP, ipLocalPortRange, port<<16|port)
	if errors.Is(err, syscall.ENOPROTOOPT) {
		t.Skip("kernel has no IP_LOCAL_PORT_RANGE")
	}
	if err != nil {
		t.Fatal(err)
	}
	err = syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}})
	if !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("bind to any free port = %v, want EADDRINUSE: the reserved port was handed out", err)
	}
}
