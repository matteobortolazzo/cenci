package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"testing"
	"time"
)

func TestReleaseCommand(t *testing.T) {
	if os.Getenv("CENCI_TEST_MANIFEST_COMMAND") == "1" {
		i := slices.Index(os.Args, "--")
		if i < 0 {
			t.Fatal("missing test argument separator")
		}
		os.Args = os.Args[i:]
		main()
		os.Exit(0)
	}
	testbin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
		path string
		exit int
	}{
		{"claude", []string{"claude"}, "../../../plugin/hooks/hooks.json", 0},
		{"codex", []string{"codex"}, "../../../plugin/codex/hooks.json", 0},
		{"no flags or switches", []string{"codex", "--core"}, "", 2},
		{"no client", nil, "", 2},
		{"unknown client", []string{"opencode"}, "", 2},
		{"bad input", []string{"claude"}, "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var data []byte
			if tc.path != "" {
				var err error
				data, err = os.ReadFile(tc.path)
				if err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, testbin, append([]string{"-test.run=^TestReleaseCommand$", "--"}, tc.args...)...)
			cmd.WaitDelay = time.Second
			cmd.Env = []string{"CENCI_TEST_MANIFEST_COMMAND=1", "HOME=" + t.TempDir(), "GOCOVERDIR=" + t.TempDir()}
			var out, diagnostic bytes.Buffer
			cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(data), &out, &diagnostic
			err := cmd.Run()
			var exit *exec.ExitError
			if err != nil && !errors.As(err, &exit) {
				t.Fatal(err)
			}
			if cmd.ProcessState.ExitCode() != tc.exit || !bytes.Equal(data, out.Bytes()) || (diagnostic.Len() == 0) != (tc.exit == 0) {
				t.Fatalf("exit %d, %d output bytes, stderr %q", cmd.ProcessState.ExitCode(), out.Len(), diagnostic.String())
			}
		})
	}
}
