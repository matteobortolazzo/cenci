package daemon

// #2111: the canonical-name check of a forwarded arm. Babysit state is keyed on the
// exact repository spelling and the arming child looks none up, so the daemon asks
// GitHub itself before it admits the request's spelling.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
)

// armGhStdoutMax and armGhStderrMax cap what ghCanonicalRepo keeps of gh's output.
const (
	armGhStdoutMax = 4 << 10
	armGhStderrMax = 4 << 10
)

var (
	errArmGhTruncated = errors.New("gh output exceeded the cap")
	errArmGhAnswer    = errors.New("gh repo view did not answer one owner/name")
)

// armCappedBuffer keeps at most max bytes and records that it dropped the rest. It
// never returns a short write, which exec.Cmd would report as its own failure.
type armCappedBuffer struct {
	max       int
	buf       bytes.Buffer
	truncated bool
}

func (w *armCappedBuffer) Write(p []byte) (int, error) {
	keep := min(len(p), w.max-w.buf.Len())
	w.buf.Write(p[:keep])
	w.truncated = w.truncated || keep < len(p)
	return len(p), nil
}

// ghCanonicalRepo asks GitHub for repo's own spelling with `gh repo view <repo>`,
// bounded by ctx. It runs from the filesystem root and without GH_REPO, so neither a
// container-writable checkout nor an inherited variable takes part in the answer. A
// deadline or a lingering grandchild is joined with context.DeadlineExceeded, as in
// execArmTmux.
func ghCanonicalRepo(ctx context.Context, repo string) (string, error) {
	cmd := exec.CommandContext(ctx, "gh", "repo", "view", repo, "--json", "nameWithOwner")
	cmd.Dir = "/"
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "GH_REPO=") })
	cmd.WaitDelay = armExecWaitDelay
	stdout := armCappedBuffer{max: armGhStdoutMax}
	stderr := armCappedBuffer{max: armGhStderrMax}
	cmd.Stdout, cmd.Stderr = &stdout, &stderr

	err := cmd.Run()
	if err != nil && (ctx.Err() == context.DeadlineExceeded || errors.Is(err, exec.ErrWaitDelay)) {
		err = errors.Join(err, context.DeadlineExceeded)
	}
	if err == nil && stdout.truncated {
		err = errArmGhTruncated
	}
	if err != nil {
		return "", fmt.Errorf("gh repo view: %q: %w", strings.TrimSpace(stderr.buf.String()), err)
	}

	var view struct {
		NameWithOwner string `json:"nameWithOwner"`
	}
	if err := json.Unmarshal(stdout.buf.Bytes(), &view); err != nil {
		return "", fmt.Errorf("%w: %w", errArmGhAnswer, err)
	}
	if !armRepoPattern.MatchString(view.NameWithOwner) || isArmRepoDotSegment(view.NameWithOwner) {
		return "", errArmGhAnswer
	}
	return view.NameWithOwner, nil
}
