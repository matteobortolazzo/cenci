package herdr

import (
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unicode"
)

// Endpoint locates the already running Desktop/Core session. Core writes its
// actual listener path to core.lock, including custom config and launchd
// environments where the consumer's runtime directory may differ. Never start
// Core, read a profile or create directories just to look for it.
func Endpoint() string {
	if s := os.Getenv("HC_SOCKET"); s != "" {
		return absoluteSocket(s)
	}
	session := strings.TrimSpace(os.Getenv("HC_SESSION"))
	if session == "" {
		session = "default"
	}
	if session == "." || session == ".." || strings.ContainsAny(session, `/\:*?"<>|`) || strings.IndexFunc(session, unicode.IsControl) >= 0 {
		return ""
	}
	stateHome := os.Getenv("XDG_STATE_HOME")
	if stateHome == "" {
		if home, err := os.UserHomeDir(); err == nil {
			stateHome = filepath.Join(home, ".local", "state")
		}
	}
	state := filepath.Join(stateHome, "herdr-core", session)
	if filepath.IsAbs(state) {
		if path := publishedSocket(state); path != "" {
			return path
		}
	}
	run := os.Getenv("XDG_RUNTIME_DIR")
	if run == "" {
		dir := "/run/user/" + strconv.Itoa(os.Getuid())
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			run = dir
		}
	}
	if run != "" {
		return absoluteSocket(filepath.Join(run, "herdr-core", session+".sock"))
	}
	return absoluteSocket(filepath.Join(state, session+".sock"))
}

func absoluteSocket(path string) string {
	if !filepath.IsAbs(path) || strings.IndexFunc(path, unicode.IsControl) >= 0 {
		return ""
	}
	return path
}

func owned(st os.FileInfo) bool {
	stat, ok := st.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Getuid())
}

func publishedSocket(dir string) string {
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || !owned(st) || st.Mode().Perm()&0o022 != 0 {
		return ""
	}
	f, err := os.OpenFile(filepath.Join(dir, "core.lock"), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	st, err = f.Stat()
	if err != nil || !st.Mode().IsRegular() || !owned(st) || st.Mode().Perm()&0o022 != 0 {
		return ""
	}
	path, err := io.ReadAll(io.LimitReader(f, 256))
	if err != nil || len(path) == 256 {
		return ""
	}
	return absoluteSocket(string(path))
}
