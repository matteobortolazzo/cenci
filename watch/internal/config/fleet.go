package config

import (
	"errors"
	"io"
	"os"
	"syscall"
)

// MaxFleetBytes bounds the fleet config read; a larger file is unreadable.
const MaxFleetBytes = 1 << 20

// ReadFleet reads a regular file of at most MaxFleetBytes. A symlink is
// followed (config files are often linked from a dotfiles repo), but the open
// handle is checked, so a FIFO or device cannot block or exhaust memory.
func ReadFleet(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, os.ErrNotExist
	}
	if err != nil {
		return nil, errors.New("the config file cannot be opened")
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("the config file is not a regular file")
	}
	buf, err := io.ReadAll(io.LimitReader(f, MaxFleetBytes+1))
	if err != nil {
		return nil, errors.New("the config file cannot be read")
	}
	if len(buf) > MaxFleetBytes {
		return nil, errors.New("the config file is over the size bound")
	}
	return buf, nil
}
