package run

import (
	"net"
	"syscall"
	"testing"
)

// peerPid is the pid of the process listening on the Unix socket.
func peerPid(t *testing.T, socket string) int {
	t.Helper()
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	raw, err := conn.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var peer *syscall.Ucred
	var peerErr error
	if err := raw.Control(func(fd uintptr) {
		peer, peerErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil || peerErr != nil || peer.Pid <= 1 {
		t.Fatalf("peer of %s = %+v (%v, %v)", socket, peer, err, peerErr)
	}
	return int(peer.Pid)
}
