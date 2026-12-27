package fleet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
)

// Keep the buffer private so io.Copy cannot bypass Write via ReadFrom.
type reportBuffer struct {
	data bytes.Buffer
	err  error
}

func (b *reportBuffer) Write(p []byte) (int, error) {
	if b.data.Len()+len(p) > 128<<10 {
		b.err = errors.New("worker reply too large")
		return 0, b.err
	}
	return b.data.Write(p)
}

// Exec sends one request over the existing Core connection. An error may
// follow a successful remote launch, so callers must retain its reservation.
func Exec(ctx context.Context, name, dir string, req Request) (Report, error) {
	if !ValidName(name) || !validDir(dir) || !req.Valid() {
		return Report{}, errors.New("invalid worker request")
	}
	socket := herdr.Endpoint()
	if socket == "" {
		return Report{}, errors.New("the Herdr Core socket is unavailable")
	}
	data, err := json.Marshal(req)
	if err != nil {
		return Report{}, errors.New("cannot encode worker request")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "herdr-core", "exec", "--on", name, "--cwd", dir, "-i", "--", "cenci", "fleet", "worker")
	cmd.Env = append(herdr.WithoutRepoPin(os.Environ()), "HC_SOCKET="+socket)
	cmd.WaitDelay = time.Second
	cmd.Stdin = bytes.NewReader(append(data, '\n'))
	var out reportBuffer
	cmd.Stdout = &out
	// Discard stderr. Neither Core's diagnostics nor the worker's environment
	// and paths belong in controller output.
	err = cmd.Run()
	switch {
	case ctx.Err() != nil:
		return Report{}, ctx.Err()
	case out.err != nil:
		return Report{}, out.err
	case err != nil:
		return Report{}, errors.New("the Herdr Core worker command failed")
	}
	var report Report
	if Decode(out.data.Bytes(), &report) != nil || !report.Valid(req) {
		return Report{}, errors.New("invalid worker reply")
	}
	return report, nil
}
