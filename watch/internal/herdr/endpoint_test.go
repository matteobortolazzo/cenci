package herdr

import (
	"os"
	"path/filepath"
	"testing"
)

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
