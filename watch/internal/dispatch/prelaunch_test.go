package dispatch

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/pipeline"
)

// The tests here drive the real pre-launch readers over a fake `gh` on PATH and a
// real `.plans` directory; the applyDispatch tests stub the seams instead.

// installLoggingGH installs a fake `gh` that appends its argv, one argument per
// line, to the returned log file and then runs script. The real PATH stays
// resolvable, so the script may use head, tr and sleep.
func installLoggingGH(t *testing.T, script string) (argvLog string) {
	t.Helper()
	argvLog = filepath.Join(t.TempDir(), "argv.log")
	installFakeGHOnPath(t, "for a in \"$@\"; do printf '%s\\n' \"$a\" >> '"+argvLog+"'; done\n"+script)
	return argvLog
}

func TestPrelaunch_ReadLiveIssue_RunsABoundedIssueViewOfTheNamedIssue(t *testing.T) {
	argvLog := installLoggingGH(t, `printf '{"labels":[],"assignees":[],"state":"OPEN"}'`+"\n")

	if _, err := readLiveIssue("o/r", 42); err != nil {
		t.Fatalf("readLiveIssue: %v", err)
	}

	raw, err := os.ReadFile(argvLog)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"issue", "view", "42", "--repo", "o/r", "--json", "labels,assignees,state"}
	if got := strings.Split(strings.TrimSpace(string(raw)), "\n"); !reflect.DeepEqual(got, want) {
		t.Errorf("gh argv = %q, want %q", got, want)
	}
}

func TestPrelaunch_ReadLiveIssue_DecodesLabelsAssigneesAndState(t *testing.T) {
	tests := []struct {
		name   string
		reply  string
		want   liveIssue
		wantOK bool
	}{
		{
			name:  "an open issue, ignoring the label fields it does not use",
			reply: `{"labels":[{"id":"L1","name":"Planned","color":"ededed","description":"d"},{"name":"manual"}],"assignees":[{"login":"octocat","id":"U1"}],"state":"OPEN"}`,
			want:  liveIssue{Labels: []string{"Planned", "manual"}, Assignees: []string{"octocat"}, State: issueStateOpen},
		},
		{
			name:  "a closed issue with no labels or assignees",
			reply: `{"labels":[],"assignees":[],"state":"CLOSED"}`,
			want:  liveIssue{Labels: []string{}, Assignees: []string{}, State: issueStateClosed},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			installFakeGH(t, "printf '%s' '"+tt.reply+"'\n")
			got, err := readLiveIssue("o/r", 42)
			if err != nil {
				t.Fatalf("readLiveIssue: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("live issue = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// Every reply that is not exactly the shape the re-read depends on is a read
// failure: the closed state set and the required keys default-deny.
func TestPrelaunch_ReadLiveIssue_AnythingUnexpectedIsAReadFailure(t *testing.T) {
	tests := []struct{ name, reply string }{
		{"an unknown state", `{"labels":[],"assignees":[],"state":"MERGED"}`},
		{"a lower-case state", `{"labels":[],"assignees":[],"state":"open"}`},
		{"an empty state", `{"labels":[],"assignees":[],"state":""}`},
		{"a null state", `{"labels":[],"assignees":[],"state":null}`},
		{"a missing state", `{"labels":[],"assignees":[]}`},
		{"a numeric state", `{"labels":[],"assignees":[],"state":1}`},
		{"a null labels array", `{"labels":null,"assignees":[],"state":"OPEN"}`},
		{"a missing labels array", `{"assignees":[],"state":"OPEN"}`},
		{"a null assignees array", `{"labels":[],"assignees":null,"state":"OPEN"}`},
		{"a missing assignees array", `{"labels":[],"state":"OPEN"}`},
		{"a label with no name", `{"labels":[{"color":"ededed"}],"assignees":[],"state":"OPEN"}`},
		{"a label with a null name", `{"labels":[{"name":null}],"assignees":[],"state":"OPEN"}`},
		{"a null label", `{"labels":[null],"assignees":[],"state":"OPEN"}`},
		{"an assignee with no login", `{"labels":[],"assignees":[{"id":"U1"}],"state":"OPEN"}`},
		{"an assignee with a null login", `{"labels":[],"assignees":[{"login":null}],"state":"OPEN"}`},
		{"labels of the wrong type", `{"labels":"Planned","assignees":[],"state":"OPEN"}`},
		{"a JSON null", `null`},
		{"a JSON array", `[]`},
		{"not JSON", `HTTP 502`},
		{"an empty reply", ``},
		{"trailing data after the object", `{"labels":[],"assignees":[],"state":"OPEN"} {}`},
		{"a truncated object", `{"labels":[],"assignees":[],"state":"OP`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			installFakeGH(t, "printf '%s' '"+tt.reply+"'\n")
			got, err := readLiveIssue("o/r", 42)
			if err == nil {
				t.Fatalf("readLiveIssue accepted %q as %+v, want a read failure", tt.reply, got)
			}
		})
	}
}

func TestPrelaunch_ReadLiveIssue_ANonZeroExitIsAReadFailureEvenWithAValidBody(t *testing.T) {
	installFakeGH(t, `printf '{"labels":[],"assignees":[],"state":"OPEN"}'`+"\nexit 1\n")
	if got, err := readLiveIssue("o/r", 42); err == nil {
		t.Fatalf("readLiveIssue = %+v, want an error for a failed gh call", got)
	}
}

// A failed read does not carry gh's stderr: a network call's stderr can echo a
// remote URL, and the error ends up in the log.
func TestPrelaunch_ReadLiveIssue_ErrorCarriesNoGhStderr(t *testing.T) {
	installFakeGH(t, "printf 'https://secret.example/token-1234 refused\\n' >&2\nexit 1\n")
	_, err := readLiveIssue("o/r", 42)
	if err == nil {
		t.Fatal("want an error")
	}
	if strings.Contains(err.Error(), "secret.example") {
		t.Errorf("error %q carries gh's stderr", err)
	}
}

func TestPrelaunch_ReadLiveIssue_OutputOverTheCapIsClassifiedTruncated(t *testing.T) {
	installFakeGHOnPath(t, "head -c 3000000 /dev/zero | tr '\\0' 'a'\n")
	_, err := readLiveIssue("o/r", 42)
	if !errors.Is(err, errGhOutputTruncated) {
		t.Fatalf("error = %v, want errGhOutputTruncated", err)
	}
}

func TestPrelaunch_ReadLiveIssue_AHungGhIsClassifiedTimedOut(t *testing.T) {
	prev := prelaunchReadTimeout
	prelaunchReadTimeout = 100 * time.Millisecond
	t.Cleanup(func() { prelaunchReadTimeout = prev })
	// exec replaces the shell, so the deadline kill reaches the sleeping process.
	installFakeGHOnPath(t, "exec sleep 30\n")

	start := time.Now()
	_, err := readLiveIssue("o/r", 42)

	if !errors.Is(err, errGhTimeout) {
		t.Fatalf("error = %v, want errGhTimeout", err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("the read took %v, want it bounded by the pre-launch timeout", elapsed)
	}
}

// -- the plan fingerprint reader ------------------------------------------------

// writePlanFile writes .plans/<name> under dir with content and returns the
// fingerprint of exactly those bytes.
func writePlanFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	plans := filepath.Join(dir, ".plans")
	if err := os.MkdirAll(plans, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plans, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return pipeline.PlanFingerprint(content)
}

const planBody42 = "---\nticketId: 42\nstatus: planned\n---\nbody\n"

func TestPrelaunch_ReadPlanFingerprint_ReturnsTheCurrentFingerprintOfTheTicketsPlan(t *testing.T) {
	dir := t.TempDir()
	want := writePlanFile(t, dir, "42-x.md", planBody42)
	writePlanFile(t, dir, "43-y.md", strings.Replace(planBody42, "42", "43", 1))

	got, err := readPlanFingerprint(dir)(Plan{TicketID: 42})
	if err != nil {
		t.Fatalf("reader: %v", err)
	}
	if got != want {
		t.Errorf("fingerprint = %q, want %q (the bytes of 42-x.md)", got, want)
	}
}

func TestPrelaunch_ReadPlanFingerprint_FailsClosedUnlessTheTicketHasOneHealthyPlan(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T, dir string)
		dir   func(dir string) string
	}{
		{"no .plans directory", func(*testing.T, string) {}, nil},
		{"no plan for the ticket", func(t *testing.T, dir string) {
			writePlanFile(t, dir, "43-y.md", strings.Replace(planBody42, "42", "43", 1))
		}, nil},
		{"two plans claiming the ticket", func(t *testing.T, dir string) {
			writePlanFile(t, dir, "42-x.md", planBody42)
			writePlanFile(t, dir, "42-y.md", planBody42)
		}, nil},
		{"a plan whose front matter names another ticket", func(t *testing.T, dir string) {
			writePlanFile(t, dir, "42-x.md", strings.Replace(planBody42, "42", "7", 1))
		}, nil},
		{"a plan with malformed front matter", func(t *testing.T, dir string) {
			writePlanFile(t, dir, "42-x.md", "no front matter at all\n")
		}, nil},
		{"an empty repo directory", func(t *testing.T, dir string) {
			writePlanFile(t, dir, "42-x.md", planBody42)
		}, func(string) string { return "" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			tt.setup(t, dir)
			readDir := dir
			if tt.dir != nil {
				readDir = tt.dir(dir)
			}
			if got, err := readPlanFingerprint(readDir)(Plan{TicketID: 42}); err == nil {
				t.Fatalf("reader returned %q, want an error", got)
			}
		})
	}
}

// One reader reads the inventory once: later reads of other plans in the same
// repo answer from it, and a file edited after the reader was opened is not seen.
func TestPrelaunch_ReadPlanFingerprint_ReadsTheInventoryOncePerReader(t *testing.T) {
	dir := t.TempDir()
	first := writePlanFile(t, dir, "42-x.md", planBody42)
	reader := readPlanFingerprint(dir)

	writePlanFile(t, dir, "42-x.md", planBody42+"edited later\n")

	got, err := reader(Plan{TicketID: 42})
	if err != nil {
		t.Fatalf("reader: %v", err)
	}
	if got != first {
		t.Errorf("fingerprint = %q, want the one of the inventory read when the reader was opened (%q)", got, first)
	}
	if fresh, err := readPlanFingerprint(dir)(Plan{TicketID: 42}); err != nil || fresh == first {
		t.Errorf("a new reader returned %q (err %v), want the edited file's fingerprint", fresh, err)
	}
}
