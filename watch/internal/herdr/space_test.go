package herdr

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
)

// The reply shape these tests fake is the one the pinned herdr-core 0.1.23 prints
// for `get <address> --json`: `labels` is a JSON object of string values (recorded
// from the real binary by TestHerdrCoreSpaceLabel in internal/run).

func TestSpaceOf_ReturnsTheSpaceLabelAndRunsGetJsonOnTheAddress(t *testing.T) {
	argvLog := fakeCore(t, `printf '{"address":"t1a2b","labels":{"cenci":"7-refine","herdr.space":"s3","herdr.tab":"tab9"}}'`)

	got, ok := SpaceOf(context.Background(), "t1a2b")
	if !ok || got != "s3" {
		t.Fatalf("SpaceOf = (%q, %v), want (s3, true)", got, ok)
	}
	data, err := os.ReadFile(argvLog)
	if err != nil {
		t.Fatalf("the fake herdr-core never ran: %v", err)
	}
	want := []string{"get", "t1a2b", "--json"}
	if argv := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n"); !reflect.DeepEqual(argv, want) {
		t.Fatalf("argv = %q, want %q", argv, want)
	}
}

func TestSpaceOf_NoUsableSpaceIsNotOK(t *testing.T) {
	cases := []struct{ name, body string }{
		{"labels without the space key", `printf '{"address":"t1a2b","labels":{"cenci":"7-refine"}}'`},
		{"no labels field", `printf '{"address":"t1a2b"}'`},
		{"null labels", `printf '{"address":"t1a2b","labels":null}'`},
		{"labels as a list", `printf '{"address":"t1a2b","labels":["herdr.space=s3"]}'`},
		{"labels as a string", `printf '{"address":"t1a2b","labels":"herdr.space=s3"}'`},
		{"space is not a string", `printf '{"address":"t1a2b","labels":{"herdr.space":3}}'`},
		{"empty space", `printf '{"address":"t1a2b","labels":{"herdr.space":""}}'`},
		{"space of another key spelling", `printf '{"address":"t1a2b","labels":{"Herdr.Space":"s3"}}'`},
		{"reply for another address", `printf '{"address":"t9z","labels":{"herdr.space":"s3"}}'`},
		{"no address", `printf '{"labels":{"herdr.space":"s3"}}'`},
		{"malformed JSON", `printf 'not json'`},
		{"empty output", `exit 0`},
		{"not found", `exit 3`},
		{"other exit status", `printf '{"address":"t1a2b","labels":{"herdr.space":"s3"}}'; exit 1`},
		{"killed by a signal", `kill -9 $$`},
		{"oversize stdout", `i=0; while [ $i -lt 3000 ]; do printf '%080d' 0; i=$((i+1)); done`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fakeCore(t, tc.body)
			if got, ok := SpaceOf(context.Background(), "t1a2b"); ok || got != "" {
				t.Fatalf("SpaceOf = (%q, %v), want (\"\", false)", got, ok)
			}
		})
	}
}

// The one matrix of space ids: what herdr.ValidSpace forwards and what it drops.
// Everything the id may contain except control characters is carried verbatim, since
// it reaches herdr-core as one argv element and no shell.
func TestValidSpace(t *testing.T) {
	for _, id := range []string{
		"s3", "3", "space-1", "a_b.c", "0f3a9c1e-77aa-4b0e-9d41-2c5d8e1b6a70",
		"a b", `s3"`, "'s3'", "$(touch x)", "`id`", "s3;rm", "-s3", "s/3", "s3=x", " s3", "s3 ", "s3\u00e9", "s3\u202e",
		strings.Repeat("a", maxSpaceBytes),
	} {
		if !ValidSpace(id) {
			t.Errorf("ValidSpace(%q) = false, want true", id)
		}
	}
	for name, id := range map[string]string{
		"empty":             "",
		"spaces only":       "   ",
		"whitespace only":   " \u00a0\u2003 ",
		"newline":           "s3\n",
		"tab":               "s3\tx",
		"NUL":               "s3\x00",
		"escape":            "s3\x1b[2J",
		"DEL":               "s3\x7f",
		"C1 control":        "s3\u0085",
		"invalid UTF-8":     "s3\xff",
		"truncated UTF-8":   "s3\xc3",
		"over the byte cap": strings.Repeat("a", maxSpaceBytes+1),
	} {
		if ValidSpace(id) {
			t.Errorf("%s: ValidSpace(%q) = true, want false", name, id)
		}
	}
}

// SpaceOf hands a plausible id back byte for byte and drops an unusable one.
func TestSpaceOf_ForwardsTheIdVerbatimAndDropsAnUnusableOne(t *testing.T) {
	for id, want := range map[string]bool{"a b": true, `s3"$(x)`: true, "s/3": true, "": false, "s3\n": false, "s3\u0085": false} {
		reply, err := json.Marshal(map[string]any{"address": "t1a2b", "labels": map[string]string{"herdr.space": id}})
		if err != nil {
			t.Fatal(err)
		}
		replyFile := filepath.Join(t.TempDir(), "reply.json")
		if err := os.WriteFile(replyFile, reply, 0o600); err != nil {
			t.Fatal(err)
		}
		fakeCore(t, "cat "+exectest.ShellQuote(replyFile))
		got, ok := SpaceOf(context.Background(), "t1a2b")
		if ok != want || (ok && got != id) || (!ok && got != "") {
			t.Errorf("SpaceOf with space %q = (%q, %v), want ok=%v and the id verbatim", id, got, ok, want)
		}
	}
}

func TestSpaceOf_InvalidAddressMakesNoExec(t *testing.T) {
	argvLog := fakeCore(t, `printf '{"address":"t1a2b","labels":{"herdr.space":"s3"}}'`)

	// A run name is a valid Probe target but not a calling terminal's address.
	for _, addr := range []string{"", "-x", "--json", "t1a2b ", "T1A2B", "../t1", "t1;rm", "t1\n", "7-refine", "42-implement"} {
		if got, ok := SpaceOf(context.Background(), addr); ok || got != "" {
			t.Errorf("SpaceOf(%q) = (%q, %v), want (\"\", false)", addr, got, ok)
		}
	}
	if _, err := os.Stat(argvLog); !os.IsNotExist(err) {
		t.Fatalf("herdr-core ran for an invalid address (stat err = %v)", err)
	}
}

func TestSpaceOf_TimeoutIsBoundedAndNotOK(t *testing.T) {
	fakeCore(t, `exec sleep 30`)

	start := time.Now()
	got, ok := spaceOf(context.Background(), "t1a2b", 200*time.Millisecond)
	if ok || got != "" {
		t.Fatalf("spaceOf = (%q, %v), want (\"\", false)", got, ok)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("spaceOf took %v, want it bounded by the timeout", elapsed)
	}
}

func TestSpaceOf_MissingBinaryIsNotOK(t *testing.T) {
	t.Setenv("PATH", t.TempDir())

	if got, ok := SpaceOf(context.Background(), "t1a2b"); ok || got != "" {
		t.Fatalf("SpaceOf = (%q, %v), want (\"\", false)", got, ok)
	}
}
