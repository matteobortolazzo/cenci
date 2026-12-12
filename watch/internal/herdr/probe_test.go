package herdr

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
)

// fakeCore installs a fake herdr-core first on PATH (the real PATH stays behind
// it, so the script can use sleep and friends). The script logs its argv one
// element per line to the returned path before running body.
func fakeCore(t *testing.T, body string) (argvLog string) {
	t.Helper()
	dir := t.TempDir()
	argvLog = filepath.Join(dir, "argv.log")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + exectest.ShellQuote(argvLog) + "\n" + body + "\n"
	exectest.WriteExecutable(t, filepath.Join(dir, "herdr-core"), script)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return argvLog
}

func TestProbe_PresentRunsGetJsonOnTheAddress(t *testing.T) {
	argvLog := fakeCore(t, `printf '{"address":"t1a2b","label":"7-refine"}'`)

	if got := Probe(context.Background(), "t1a2b"); got != Present {
		t.Fatalf("Probe = %v, want Present", got)
	}
	data, err := os.ReadFile(argvLog)
	if err != nil {
		t.Fatalf("the fake herdr-core never ran: %v", err)
	}
	want := []string{"get", "t1a2b", "--json"}
	if got := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n"); !reflect.DeepEqual(got, want) {
		t.Fatalf("argv = %q, want %q", got, want)
	}
}

func TestProbe_NameTargetResolvesToAnAddress(t *testing.T) {
	fakeCore(t, `printf '{"address":"t9z"}'`)

	if got := Probe(context.Background(), "12-refine"); got != Present {
		t.Fatalf("Probe = %v, want Present", got)
	}
}

func TestProbe_ExitThreeIsAbsent(t *testing.T) {
	fakeCore(t, `printf '{"error":{"code":"not_found"}}' >&2; exit 3`)

	if got := Probe(context.Background(), "t1a2b"); got != Absent {
		t.Fatalf("Probe = %v, want Absent", got)
	}
}

func TestProbe_AnythingElseIsUnreachable(t *testing.T) {
	cases := []struct{ name, body string }{
		{"other exit status", `exit 1`},
		{"exit two", `exit 2`},
		{"killed by a signal", `kill -9 $$`},
		{"malformed JSON", `printf 'not json'`},
		{"empty output", `exit 0`},
		{"no address field", `printf '{"label":"7-refine"}'`},
		{"null address", `printf '{"address":null}'`},
		{"address of the wrong shape", `printf '{"address":"../etc"}'`},
		{"address is not a string", `printf '{"address":7}'`},
		{"address of another terminal", `printf '{"address":"t9z"}'`},
		{"oversize stdout", `i=0; while [ $i -lt 3000 ]; do printf '%080d' 0; i=$((i+1)); done`},
		{"oversize stdout then not_found", `i=0; while [ $i -lt 3000 ]; do printf '%080d' 0; i=$((i+1)); done; exit 3`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fakeCore(t, tc.body)
			if got := Probe(context.Background(), "t1a2b"); got != Unreachable {
				t.Fatalf("Probe = %v, want Unreachable", got)
			}
		})
	}
}

func TestProbe_TimeoutIsUnreachable(t *testing.T) {
	fakeCore(t, `exec sleep 30`)

	start := time.Now()
	got := probe(context.Background(), "t1a2b", 200*time.Millisecond)
	if got != Unreachable {
		t.Fatalf("probe = %v, want Unreachable", got)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("probe took %v, want it bounded by the timeout", elapsed)
	}
}

func TestProbe_CancelledContextIsUnreachable(t *testing.T) {
	fakeCore(t, `printf '{"address":"t1a2b"}'`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if got := Probe(ctx, "t1a2b"); got != Unreachable {
		t.Fatalf("Probe = %v, want Unreachable", got)
	}
}

func TestProbe_PipeHoldingGrandchildIsBoundedAndUnreachable(t *testing.T) {
	// A grandchild that inherits stdout keeps the pipe open after herdr-core
	// exits 0; WaitDelay must bound the wait and the result must not be Present.
	fakeCore(t, `sleep 4 &
printf '{"address":"t1a2b"}'`)

	start := time.Now()
	got := probe(context.Background(), "t1a2b", 200*time.Millisecond)
	if got != Unreachable {
		t.Fatalf("probe = %v, want Unreachable", got)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("probe took %v, want it bounded by the wait delay", elapsed)
	}
}

func TestProbe_MissingBinaryIsUnreachable(t *testing.T) {
	t.Setenv("PATH", t.TempDir())

	if got := Probe(context.Background(), "t1a2b"); got != Unreachable {
		t.Fatalf("Probe = %v, want Unreachable", got)
	}
}

func TestProbe_InvalidTargetMakesNoExec(t *testing.T) {
	argvLog := fakeCore(t, `printf '{"address":"t1a2b"}'`)

	for _, target := range []string{
		"", "-x", "--json", "t1a2b ", " t1a2b", "T1A2B", "t", "../t1", "t1/../x", "abc", "7-refine-x", "-7-refine", "7-plan", "-refine", "t1;rm", "t1\n", "7-refine\n",
		"42-review", "implement", "42-implement-x", "-42-implement", "42-implement\n", "42-Implement",
	} {
		if got := Probe(context.Background(), target); got != Unreachable {
			t.Errorf("Probe(%q) = %v, want Unreachable", target, got)
		}
		if ValidTarget(target) {
			t.Errorf("ValidTarget(%q) = true, want false", target)
		}
	}
	if _, err := os.Stat(argvLog); !os.IsNotExist(err) {
		t.Fatalf("herdr-core ran for an invalid target (stat err = %v)", err)
	}
}

func TestValidTarget_AcceptsAddressesAndRunNames(t *testing.T) {
	for _, target := range []string{"t1", "t1a2b", "tabc123", "7-refine", "1658-refine", "42-implement"} {
		if !ValidTarget(target) {
			t.Errorf("ValidTarget(%q) = false, want true", target)
		}
	}
}

func TestResult_ZeroValueIsUnreachable(t *testing.T) {
	var r Result
	if r != Unreachable {
		t.Fatalf("zero Result = %v, want Unreachable (fail closed)", r)
	}
}
