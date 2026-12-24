package babysit

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// stateDirsName is the registry, under the default state directory, of the
// --state-dir directories supervisors were run with (#1802): one file per
// directory, holding its absolute path. It is a directory with no .json suffix,
// so every state listing skips it.
const stateDirsName = "state-dirs"

// recordStateDir adds dir to the registry, so a reader that knows only the
// default state directory reads its states too. The default one is not recorded.
func recordStateDir(dir string) error {
	def, err := stateDir("")
	if err != nil {
		return err
	}
	if def, err = filepath.Abs(def); err != nil {
		return err
	}
	abs, err := filepath.Abs(dir)
	if err != nil || abs == def {
		return err
	}
	registry := filepath.Join(def, stateDirsName)
	if err := os.MkdirAll(registry, 0o700); err != nil {
		return err
	}
	// Written aside (0600) and renamed, so a reader never sees half a path.
	tmp, err := os.CreateTemp(registry, ".tmp-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.WriteString(abs)
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(abs))
	return os.Rename(tmp.Name(), filepath.Join(registry, hex.EncodeToString(sum[:])))
}

// stateDirs is dir followed by the directories recorded under it. A record is
// trusted like a state file; a registry or record that cannot be read is an
// error, never "none".
func stateDirs(dir string) ([]string, error) {
	registry := filepath.Join(dir, stateDirsName)
	entries, err := os.ReadDir(registry)
	if errors.Is(err, fs.ErrNotExist) {
		return []string{dir}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list babysit state directory records: %w", err)
	}
	dirs := []string{dir}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			continue // a write in progress
		}
		data, err := readStateBytesStrict(filepath.Join(registry, e.Name()))
		if err != nil {
			return nil, err
		}
		if !filepath.IsAbs(string(data)) {
			return nil, fmt.Errorf("babysit state directory record %s is not an absolute path", e.Name())
		}
		dirs = append(dirs, string(data))
	}
	return dirs, nil
}
