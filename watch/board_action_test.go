package main_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox/launcher"
)

// --- #1647: the board's `M` (Refine in Claude) action, run against the built binary ---

// boardActionSource is one place the generated `M` action lives: the repo's own
// board file and the yaml fence of configure's example. Paths are relative to
// watch/, where `go test` runs.
type boardActionSource struct {
	name, path string
	fenced     bool
}

var boardActionSources = []boardActionSource{
	{"repo .lazyboards.yml", "../.lazyboards.yml", false},
	{"configure example", "../flow/skills/configure/references/lazyboards-example.md", true},
}

// boardActionChild returns the lines nested under the first line of lines equal
// to indent spaces plus key and a colon: every following line that is blank or
// indented deeper than indent, up to the next line that is not.
func boardActionChild(lines []string, key string, indent int) []string {
	head := strings.Repeat(" ", indent) + key + ":"
	for i, line := range lines {
		if strings.TrimRight(line, " \t") != head {
			continue
		}
		var body []string
		for _, next := range lines[i+1:] {
			trimmed := strings.TrimLeft(next, " ")
			if trimmed != "" && len(next)-len(trimmed) <= indent {
				break
			}
			body = append(body, next)
		}
		return body
	}
	return nil
}

// boardActionCommand reads the `keymaps` -> `columns` -> `New` -> <key> ->
// `command` scalar of a board file (or of the first yaml fence of a Markdown
// file when fenced). It accepts a single-quoted scalar, returned with each
// doubled single quote unescaped to one, or a double-quoted scalar with no
// escapes, returned as written. The module has no YAML library, so this is a
// line walk over the exact indentation the generated files use.
func boardActionCommand(t *testing.T, path string, fenced bool, key string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(data), "\n")
	if fenced {
		start := slices.Index(lines, "```yaml")
		if start < 0 {
			t.Fatalf("%s has no yaml fence", path)
		}
		rest := lines[start+1:]
		end := slices.Index(rest, "```")
		if end < 0 {
			t.Fatalf("%s: the yaml fence never closes", path)
		}
		lines = rest[:end]
	}
	block := boardActionChild(lines, "keymaps", 0)
	block = boardActionChild(block, "columns", 2)
	block = boardActionChild(block, "New", 4)
	block = boardActionChild(block, key, 6)
	if len(block) == 0 {
		t.Fatalf("%s: no keymaps.columns.New.%s block", path, key)
	}
	const prefix = "        command: "
	for _, line := range block {
		value, ok := strings.CutPrefix(line, prefix)
		if !ok {
			continue
		}
		value = strings.TrimRight(value, " \t")
		if len(value) < 2 || value[0] != value[len(value)-1] || (value[0] != '\'' && value[0] != '"') {
			t.Fatalf("%s: the %s command is not a quoted scalar: %s", path, key, value)
		}
		inner := value[1 : len(value)-1]
		if value[0] == '"' {
			if strings.ContainsAny(inner, `"\`) {
				t.Fatalf("%s: the %s command has an escape or an inner double quote: %s", path, key, value)
			}
			return inner
		}
		if strings.Contains(strings.ReplaceAll(inner, "''", ""), "'") {
			t.Fatalf("%s: the %s command has an unescaped single quote: %s", path, key, value)
		}
		return strings.ReplaceAll(inner, "''", "'")
	}
	t.Fatalf("%s: the %s block has no command line", path, key)
	return ""
}

// boardActionRepo is the widgets checkout (origin acme/widgets) at its
// canonical path: `cenci` reads os.Getwd() while w.repo computes the sandbox
// container scope from the TempDir path, so a symlinked temp root would
// otherwise name a container the fake runtime never lists.
func boardActionRepo(t *testing.T, w *refineWorld) string {
	t.Helper()
	repo := w.repo("widgets", "acme/widgets")
	canonical, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	if canonical != repo {
		w.containers = append(w.containers, launcher.ComputeScope("claude", "", canonical, w.home).ContainerName)
		w.writeCtl("containers", strings.Join(w.containers, "\n")+"\n")
	}
	return canonical
}

// boardActionConfig writes the world's run config at its default location,
// $XDG_CONFIG_HOME/cenci/config.json (openTestEnv pins XDG_CONFIG_HOME to
// <home>/.config).
func boardActionConfig(t *testing.T, w *refineWorld, body string) {
	t.Helper()
	dir := filepath.Join(w.home, ".config", "cenci")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// boardActionRunner runs a board command the way lazyboards does for a
// terminal action: `sh -c` in the checkout, stdin at EOF, with the built binary
// reachable as `cenci` after the world's fakes.
type boardActionRunner struct {
	t       *testing.T
	w       *refineWorld
	command string
	repo    string
	cenci   string // a directory holding only a `cenci` link to the built binary
}

func newBoardActionRunner(t *testing.T, w *refineWorld, command, repo string) *boardActionRunner {
	t.Helper()
	dir := t.TempDir()
	if err := os.Symlink(binaryPath, filepath.Join(dir, "cenci")); err != nil {
		t.Fatal(err)
	}
	return &boardActionRunner{t: t, w: w, command: strings.ReplaceAll(command, "{number}", "42"), repo: repo, cenci: dir}
}

// run executes the action once and returns its combined output and exit code.
func (r *boardActionRunner) run() (string, int) {
	r.t.Helper()
	cmd := exec.Command("sh", "-c", r.command)
	cmd.Dir = r.repo
	// The `cenci` link comes first: a Herdr world's own fake `cenci` must not shadow it.
	cmd.Env = append(slices.Clone(r.w.env), "PATH="+r.cenci+":"+r.w.binDir+":/usr/bin:/bin", "PWD="+r.repo)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return string(out), 0
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		r.t.Fatalf("running the board action: %v", err)
	}
	return string(out), ee.ExitCode()
}

// requireOneRefineLaunch asserts exactly one Herdr Core terminal was created, named
// for the repository's refine #42 (a board action runs `cenci run` with no backend
// flag, so it launches on Core, #1800), and returns the agent command it runs.
func requireOneRefineLaunch(t *testing.T, w *refineWorld, repo string) string {
	t.Helper()
	return strings.Join(requireOneHerdrRunCall(t, w, repo, w.terminalName(42), ""), " ")
}

func requireOutputContains(t *testing.T, out string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

// #1703 P8: the board's `R` (Refine) command stays `cenci run refine {number}` in
// both sources, and on a host whose run config has remoteControl.refine true it
// launches with the same session name `M` requests; without the key it launches
// plain. `R` has no terminal, so no result line or Enter prompt is printed.
func TestBoardActionRefineFollowsTheRemoteControlKey(t *testing.T) {
	const (
		session   = `acme/widgets #42`
		windowArg = `--remote-control=` + session
	)
	for _, src := range boardActionSources {
		command := boardActionCommand(t, src.path, src.fenced, "R")
		t.Run(src.name, func(t *testing.T) {
			if command != "cenci run refine {number}" {
				t.Fatalf("the R command = %q, want it unchanged: cenci run refine {number}", command)
			}

			t.Run("key on requests Remote Control", func(t *testing.T) {
				w := newRefineWorld(t, "herdr")
				boardActionConfig(t, w, hostKeyOn)

				repo := boardActionRepo(t, w)
				out, code := newBoardActionRunner(t, w, command, repo).run()

				if code != 0 {
					t.Errorf("exit = %d, want 0\n%s", code, out)
				}
				requireOutputContains(t, out, `remote-control: requested as "`+session+`"`)
				requireOutputContains(t, requireOneRefineLaunch(t, w, repo), windowArg, "/cenci:refine 42")
				if strings.Contains(out, "Press Enter") {
					t.Errorf("R printed an Enter prompt, want none: it has no terminal\n%s", out)
				}
				if n := len(w.records()); n != 1 {
					t.Errorf("records = %d, want the one reserved run", n)
				}
			})

			t.Run("key absent launches plain", func(t *testing.T) {
				w := newRefineWorld(t, "herdr")

				repo := boardActionRepo(t, w)
				out, code := newBoardActionRunner(t, w, command, repo).run()

				if code != 0 || strings.Contains(out, "remote-control") {
					t.Errorf("exit = %d, output %q, want exit 0 and no remote-control text", code, out)
				}
				windowCmd := requireOneRefineLaunch(t, w, repo)
				if strings.Contains(windowCmd, "--remote-control") || !strings.Contains(windowCmd, "/cenci:refine 42") {
					t.Errorf("agent command = %q, want the plain refine launch", windowCmd)
				}
				w.requirePlainRecords(true)
			})
		})
	}
}

// #1743: tapping the board's refine actions twice for one issue, `R` (an ordinary
// launch) or `M` (Remote Control) in any order, starts one Herdr Core terminal: the
// second tap finds the run the first one launched and describes it by the first
// tap's request (#1901), so `M` after `R` names no Claude app session.
func TestBoardActionDoubleTapLaunchesOnce(t *testing.T) {
	src := boardActionSources[0]
	commands := map[string]string{"R": boardActionCommand(t, src.path, src.fenced, "R"), "M": boardActionCommand(t, src.path, src.fenced, "M")}
	for _, taps := range [][2]string{{"R", "R"}, {"M", "M"}, {"R", "M"}, {"M", "R"}} {
		t.Run(taps[0]+" then "+taps[1], func(t *testing.T) {
			w := newRefineWorld(t, "herdr")
			repo := boardActionRepo(t, w)
			var second string
			for i, key := range taps {
				out, code := newBoardActionRunner(t, w, commands[key], repo).run()
				if code != 0 {
					t.Fatalf("tap %d (%s) = exit %d, want 0\n%s", i+1, key, code, out)
				}
				second = out
			}
			if n := w.launches(); n != 1 || len(w.records()) != 1 {
				t.Errorf("launches = %d, records = %d after two taps, want exactly one terminal and one record", n, len(w.records()))
			}
			switch taps {
			case [2]string{"R", "M"}:
				requireOutputContains(t, second, "active: "+w.terminalName(42))
				if strings.Contains(second, "Claude app") {
					t.Errorf("M after R names a Claude app session that was never requested:\n%s", second)
				}
			case [2]string{"M", "R"}:
				requireOutputContains(t, second, "active: acme/widgets #42")
				if !slices.ContainsFunc(strings.Split(second, "\n"), func(line string) bool {
					return strings.HasPrefix(line, "reopen: ") && strings.Contains(line, "Claude app")
				}) {
					t.Errorf("R after M has no reopen line naming the Claude app:\n%s", second)
				}
			}
		})
	}
}

func TestBoardAction(t *testing.T) {
	const (
		session      = `acme/widgets #42`
		pressEnter   = "Press Enter to return to the board"
		requestedMsg = `remote-control: requested as "` + session + `"`
		windowArg    = `--remote-control=` + session
	)

	commands := make(map[string]string, len(boardActionSources))
	for _, src := range boardActionSources {
		commands[src.name] = boardActionCommand(t, src.path, src.fenced, "M")
		if commands[src.name] == "" {
			t.Fatalf("%s: extracted an empty M command", src.name)
		}
	}

	t.Run("sources yield the same command", func(t *testing.T) {
		first := boardActionSources[0]
		for _, src := range boardActionSources[1:] {
			if commands[src.name] != commands[first.name] {
				t.Errorf("%s and %s disagree:\n%s\n%s", first.name, src.name, commands[first.name], commands[src.name])
			}
		}
	})

	for _, src := range boardActionSources {
		command := commands[src.name]
		t.Run(src.name, func(t *testing.T) {
			t.Run("launched", func(t *testing.T) {
				w := newRefineWorld(t, "herdr")
				repo := boardActionRepo(t, w)
				out, code := newBoardActionRunner(t, w, command, repo).run()

				if code != 0 {
					t.Errorf("exit = %d, want 0\n%s", code, out)
				}
				requireOutputContains(t, out, requestedMsg, pressEnter)
				windowCmd := requireOneRefineLaunch(t, w, repo)
				requireOutputContains(t, windowCmd, windowArg, "/cenci:refine 42")
			})

			t.Run("active", func(t *testing.T) {
				w := newRefineWorld(t, "herdr")
				runner := newBoardActionRunner(t, w, command, boardActionRepo(t, w))
				if _, code := runner.run(); code != 0 {
					t.Fatalf("first run exit = %d, want 0", code)
				}

				out, code := runner.run()

				if code != 0 {
					t.Errorf("exit = %d, want 0\n%s", code, out)
				}
				requireOutputContains(t, out, "active: "+session)
				reopen := slices.IndexFunc(strings.Split(out, "\n"), func(line string) bool {
					return strings.HasPrefix(line, "reopen: ") && strings.Contains(line, session) && strings.Contains(line, "Claude app")
				})
				if reopen < 0 {
					t.Errorf("no reopen line naming %q in the Claude app:\n%s", session, out)
				}
				if n := w.launches(); n != 1 {
					t.Errorf("launches = %d after the second run, want still 1", n)
				}
			})

			t.Run("unknown", func(t *testing.T) {
				w := newRefineWorld(t, "herdr")
				runner := newBoardActionRunner(t, w, command, boardActionRepo(t, w))
				if _, code := runner.run(); code != 0 {
					t.Fatalf("first run exit = %d, want 0", code)
				}
				w.backendDown()

				out, code := runner.run()

				if code != 1 {
					t.Errorf("exit = %d, want 1 preserved through the Enter prompt\n%s", code, out)
				}
				requireOutputContains(t, out, "cenci run: unknown: ", "recovery:", pressEnter)
				if n := w.launches(); n != 1 {
					t.Errorf("launches = %d after the unknown run, want still 1", n)
				}
			})

			t.Run("default agent codex still launches claude", func(t *testing.T) {
				w := newRefineWorld(t, "herdr")
				boardActionConfig(t, w, `{"defaultAgent":"codex"}`)
				repo := boardActionRepo(t, w)

				// Negative control: the same world without --agent claude is
				// refused, proving the Codex default is live.
				bare := newBoardActionRunner(t, w, "cenci run refine {number} --remote-control", repo)
				bareOut, bareCode := bare.run()
				if bareCode == 0 {
					t.Errorf("bare --remote-control exit = 0, want a refusal under defaultAgent codex\n%s", bareOut)
				}
				requireOutputContains(t, bareOut, `with agent "codex" (Claude only)`)
				if n := w.launches(); n != 0 {
					t.Fatalf("launches = %d after the refused bare run, want 0", n)
				}

				out, code := newBoardActionRunner(t, w, command, repo).run()

				if code != 0 {
					t.Errorf("exit = %d, want 0\n%s", code, out)
				}
				requireOutputContains(t, out, requestedMsg)
				requireOutputContains(t, requireOneRefineLaunch(t, w, repo), windowArg, "/cenci:refine 42")
			})

			t.Run("sandbox false exits 2", func(t *testing.T) {
				w := newRefineWorld(t, "herdr")
				boardActionConfig(t, w, `{"sandbox":false}`)
				out, code := newBoardActionRunner(t, w, command, boardActionRepo(t, w)).run()

				if code != 2 {
					t.Errorf("exit = %d, want 2\n%s", code, out)
				}
				requireOutputContains(t, out, "not supported without the sandbox", pressEnter)
				if n := w.launches(); n != 0 {
					t.Errorf("launches = %d, want 0", n)
				}
			})

			t.Run("no GitHub origin exits 1", func(t *testing.T) {
				w := newRefineWorld(t, "herdr")
				repo, err := filepath.EvalSymlinks(remoteControlRepo(t, "widgets", ""))
				if err != nil {
					t.Fatal(err)
				}
				out, code := newBoardActionRunner(t, w, command, repo).run()

				if code != 1 {
					t.Errorf("exit = %d, want 1\n%s", code, out)
				}
				requireOutputContains(t, out, "--remote-control needs the repository's GitHub origin remote", pressEnter)
				if n := w.launches(); n != 0 {
					t.Errorf("launches = %d, want 0: no window without an origin", n)
				}
			})
		})
	}
}
