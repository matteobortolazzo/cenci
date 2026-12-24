package herdr

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

// classifySocket answers who owns a socket path without connecting to it: only a
// socket owned by another uid is foreign, and only an absent path is missing.
func TestClassifySocket(t *testing.T) {
	root, err := os.MkdirTemp("", "hc-") // short: unix socket path limit
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	at := func(name string) string { return filepath.Join(root, name) }
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: at("live.sock"), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	if err := os.WriteFile(at("file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(at("live.sock"), at("link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(at("dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	uid := uint32(os.Getuid())

	for _, tc := range []struct {
		name, path string
		uid        uint32
		want       socketClass
	}{
		{"own socket", at("live.sock"), uid, socketOurs},
		{"another account's socket", at("live.sock"), uid + 1, socketForeign},
		{"missing", at("none.sock"), uid, socketMissing},
		{"missing parent", at("none/hc.sock"), uid, socketMissing},
		{"empty path", "", uid, socketUnusable},
		{"regular file", at("file"), uid, socketUnusable},
		{"another account's regular file", at("file"), uid + 1, socketUnusable},
		{"symlink to a socket", at("link"), uid, socketUnusable},
		{"directory", at("dir"), uid, socketUnusable},
		{"parent is not a directory", at("file/hc.sock"), uid, socketUnusable},
	} {
		if got := classifySocket(tc.path, tc.uid); got != tc.want {
			t.Errorf("%s: classifySocket = %d; want %d", tc.name, got, tc.want)
		}
	}
}

func TestClassifySocket_PermissionErrorIsUnusable(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can search any directory")
	}
	dir := filepath.Join(t.TempDir(), "locked")
	if err := os.Mkdir(dir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if got := classifySocket(filepath.Join(dir, "hc.sock"), uint32(os.Getuid())); got != socketUnusable {
		t.Errorf("classifySocket = %d; want unusable", got)
	}
}

func TestEndpointUsesDesktopSession(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HC_SOCKET", "")
	t.Setenv("HC_SESSION", " desktop ")
	t.Setenv("XDG_RUNTIME_DIR", root)
	t.Setenv("XDG_STATE_HOME", root+"/state")
	t.Setenv("XDG_CONFIG_HOME", root+"/config")
	t.Setenv("HOME", root)
	if got := Endpoint(); got != root+"/herdr-core/desktop.sock" {
		t.Fatalf("runtime endpoint = %q", got)
	}
	session := filepath.Join(root, "state", "herdr-core", "desktop")
	if err := os.MkdirAll(session, 0o700); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(session, "core.lock")
	if err := os.WriteFile(lock, []byte(root+"/configured.sock"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := Endpoint(); got != root+"/configured.sock" {
		t.Fatalf("endpoint published by Core = %q", got)
	}
	t.Setenv("HC_SOCKET", root+"/explicit.sock")
	if got := Endpoint(); got != root+"/explicit.sock" {
		t.Fatalf("explicit endpoint = %q", got)
	}
	t.Setenv("HC_SOCKET", "relative.sock")
	if got := Endpoint(); got != "" {
		t.Fatalf("relative override fell through: %q", got)
	}
	t.Setenv("HC_SOCKET", "")
	t.Setenv("HC_SESSION", "../other")
	if got := Endpoint(); got != "" {
		t.Fatalf("invalid session resolved to %q", got)
	}
	t.Setenv("HC_SESSION", "other")
	if err := os.Mkdir(filepath.Join(filepath.Dir(session), "other"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(lock, filepath.Join(filepath.Dir(session), "other", "core.lock")); err != nil {
		t.Fatal(err)
	}
	if got := Endpoint(); got == root+"/configured.sock" {
		t.Fatal("followed symlink to another session")
	}
}
