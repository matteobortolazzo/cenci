package ticketstate

// Explaining a repository that git can no longer resolve (#2073): git's own
// stderr for the root lookup and, when the shared config holds core.worktree,
// the command that removes it. Everything here runs only after a lookup already
// failed, never changes the config, and on any failure of its own adds nothing.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode"
)

// explainedError is a resolution failure with text for the person running cenci.
type explainedError struct {
	err error
	// added follows err's own text.
	added string
	// detail is what FailureDetail returns.
	detail string
}

func (e *explainedError) Error() string { return joinDetail(e.err.Error(), e.added) }

func (e *explainedError) Unwrap() error { return e.err }

// ExplainRootFailure wraps err, the failure of a git call that looks up the
// repository root from dir, with that call's stderr and, when one is found, the
// core.worktree cause. Never pass the stderr of a call that reads a remote.
func ExplainRootFailure(ctx context.Context, dir string, err error, stderr string) error {
	added := joinDetail(safeStderr(stderr), coreWorktreeCause(ctx, dir))
	return &explainedError{err: err, added: added, detail: added}
}

// explainOriginFailure wraps the failure of an origin read launched from dir.
// Its stderr can carry the remote URL, so the detail is git's exit status (only
// when git exited) and the core.worktree cause.
func explainOriginFailure(ctx context.Context, dir string, err error) error {
	var status string
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() >= 0 {
		status = fmt.Sprintf("exit status %d", exitErr.ExitCode())
	}
	cause := coreWorktreeCause(ctx, dir)
	return &explainedError{err: err, added: cause, detail: joinDetail(status, cause)}
}

// FailureDetail returns the one-line text of a resolution failure that a caller
// may append to a fixed message: git's root-lookup stderr or its origin-read
// exit status, and the core.worktree cause. It never holds a remote URL's
// credentials, and is "" when there is nothing to add.
func FailureDetail(err error) string {
	var explained *explainedError
	if errors.As(err, &explained) {
		return explained.detail
	}
	return ""
}

func joinDetail(first, second string) string {
	if first == "" || second == "" {
		return first + second
	}
	return first + ": " + second
}

// safeStderr is git's stderr as one bounded line, with URL userinfo masked and
// unprintable characters replaced. Masking comes before the length cap, so a cut
// cannot separate a credential from the "@" that marks it.
func safeStderr(stderr string) string {
	words := strings.Fields(stderr)
	for i, word := range words {
		if strings.Contains(word, "@") || strings.Contains(word, "://") {
			words[i] = redactURL(word)
		}
	}
	return strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return '?'
	}, collapse(strings.Join(words, " ")))
}

// coreWorktreeCause names a core.worktree set in the shared config of the
// non-bare repository holding dir, with the command that removes it. It returns
// "" when there is none or when anything cannot be read. Only a real .git
// directory counts: a linked worktree and a submodule have a .git file, and a
// submodule sets the key legitimately.
func coreWorktreeCause(ctx context.Context, dir string) string {
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return ""
	}
	root, err := filepath.Abs(resolved)
	if err != nil {
		return ""
	}
	for {
		info, err := os.Lstat(filepath.Join(root, ".git"))
		if err == nil {
			if !info.IsDir() {
				return ""
			}
			break
		}
		parent := filepath.Dir(root)
		if !errors.Is(err, fs.ErrNotExist) || parent == root {
			return ""
		}
		root = parent
	}

	config := filepath.Join(root, ".git", "config")
	// The command must be printable exactly as it has to be pasted.
	if strings.ContainsFunc(config, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return ""
	}
	// Read from "/": git refuses to work inside the broken checkout.
	value, _, err := execGit(ctx, "/", "config", "--file", config, "--get", "core.worktree")
	if err != nil {
		return ""
	}
	bare, stderr, err := execGit(ctx, "/", "config", "--file", config, "--type=bool", "--get", "core.bare")
	// Exit 1 is git's answer for an unset key, which means non-bare.
	if err != nil && !gitAnswered(err, 1, stderr, "") {
		return ""
	}
	if err == nil && strings.TrimSpace(bare) != "false" {
		return ""
	}
	quoted := "'" + strings.ReplaceAll(config, "'", `'\''`) + "'"
	return fmt.Sprintf("the shared config sets core.worktree to %q; to remove it run: git -C / config --file %s --unset core.worktree",
		collapse(strings.TrimSuffix(value, "\n")), quoted)
}
