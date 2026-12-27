package main_test

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"debug/elf"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/run"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

// The native runs (#2098) start the pinned Claude Code and Codex on a real Herdr Core with no
// Watch status hooks, against the scripted model, and record what each one reports. A failed check
// is a result, not a test failure: a setup error, no model request or a client crash fails it.

const (
	nativeWait = 90 * time.Second // a failure deadline, never a result
	reportWait = 10 * time.Second // how long before "no report" is recorded
	settleWait = 6 * time.Second  // how long a client may take to change its mind

	observedPass = "observed pass"
	observedFail = "observed fail"
	unavailable  = "unavailable"

	dummyKey   = "sk-ant-dummy-000000000000000000"
	clientsDir = "/opt/cenci-agent/current/node_modules/.bin"
)

// nativeClient is one pinned client. model is the one `cenci open` passes it, so
// the host and container runs differ only in placement.
type nativeClient struct{ agent, label, binary, version, model, batchArg, quit string }

type nativeInput struct {
	core, coreVersion string
	clients           []nativeClient
}

// nativeInputs skips when neither client is named and fails on a partial set.
func nativeInputs(t *testing.T) nativeInput {
	t.Helper()
	core, claude, codex := os.Getenv("CENCI_TEST_HERDR_CORE"), os.Getenv("CENCI_TEST_CLAUDE"), os.Getenv("CENCI_TEST_CODEX")
	if claude == "" && codex == "" {
		t.Skip("set CENCI_TEST_HERDR_CORE, CENCI_TEST_CLAUDE and CENCI_TEST_CODEX to run the native clients")
	}
	if runtime.GOOS != "linux" || !filepath.IsAbs(core) || !filepath.IsAbs(claude) || !filepath.IsAbs(codex) {
		t.Fatal("the native runs require Linux and absolute CENCI_TEST_HERDR_CORE, CENCI_TEST_CLAUDE and CENCI_TEST_CODEX")
	}
	home := t.TempDir()
	version := func(binary string) string {
		t.Helper()
		// A script wrapper would not run in the bare container image.
		file, err := elf.Open(binary)
		if err != nil {
			t.Fatalf("%s is not a native executable: %v", binary, err)
		}
		_ = file.Close()
		out, err := runBounded(nativeWait, home, []string{"PATH=/usr/bin:/bin", "HOME=" + home, "DISABLE_UPDATES=1"}, "", binary, "--version")
		found := regexp.MustCompile(`\d+\.\d+\.\d+`).FindString(out)
		if err != nil || found == "" {
			t.Fatalf("%s --version: %q, %v", binary, out, err)
		}
		return found
	}
	model := func(agent string) string {
		t.Helper()
		_, inner := openAttach(t, false, []string{"--agent", agent, "--"})
		i := slices.Index(inner, "--model")
		if i < 0 || i+1 >= len(inner) {
			t.Fatalf("cenci open passes %s no model: %q", agent, inner)
		}
		return inner[i+1]
	}
	return nativeInput{core: core, coreVersion: version(core), clients: []nativeClient{
		{"claude", "Claude Code", claude, version(claude), model("claude"), "-p", "/exit"},
		{"codex", "Codex", codex, version(codex), model("codex"), "exec", "/quit"},
	}}
}

// coreEvent is one line of `herdr-core events --json`.
type coreEvent struct {
	Terminal, Type string
	Data           struct {
		Status   *struct{ State, App string }
		Records  map[string]struct{ State string }
		ExitCode int `json:"exit_code"`
		Signal   int
	}
	at time.Time
}

// nativeWorld is one isolated Core with its event log and the scripted model.
// Every launch has its own home, checkout and model script.
type nativeWorld struct {
	in                  nativeInput
	dir, homes, sockDir string
	env                 []string // Core's own, which its terminals inherit
	model               *nativeModel
	launches            int
	rows                []string
	// asked is the model each client's turn requests named.
	asked map[string]string
	// docker and container are set for the container runs only.
	docker, container string

	// events keeps every Core event, because short states fall between polls.
	mu     sync.Mutex
	events []coreEvent
}

func (w *nativeWorld) eventsOf(address string) []coreEvent {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(w.events), func(e coreEvent) bool { return e.Terminal != address })
}

func newNativeWorld(t *testing.T, in nativeInput) *nativeWorld {
	t.Helper()
	// Keep every Unix socket comfortably below Linux's path limit.
	dir, err := os.MkdirTemp("/tmp", "cenci-nat-")
	noErr(t, err)
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	// Registered early, so it runs after Core and the daemon have stopped.
	t.Cleanup(func() { killSurvivors(t, dir) })
	w := &nativeWorld{in: in, dir: dir, homes: filepath.Join(dir, "h"), sockDir: filepath.Join(dir, "s"), asked: make(map[string]string)}
	bin, coreHome := filepath.Join(dir, "bin"), filepath.Join(dir, "core-home")
	for _, d := range []string{bin, w.homes, w.sockDir, coreHome} {
		noErr(t, os.Mkdir(d, 0o700))
	}
	for name, target := range map[string]string{
		"herdr-core": in.core, "cenci": binaryPath, in.clients[0].agent: in.clients[0].binary, in.clients[1].agent: in.clients[1].binary,
	} {
		noErr(t, os.Symlink(target, filepath.Join(bin, name)))
	}
	path := bin + ":/usr/bin:/bin"
	writeFile(t, filepath.Join(coreHome, ".profile"), "export PATH="+exectest.ShellQuote(path)+"\n", 0o600)
	// Built from nothing: no inherited credential, CENCI_* or CLAUDE_* value.
	w.env = []string{
		"PATH=" + path, "HOME=" + coreHome, "SHELL=/bin/sh", "TERM=xterm-256color",
		"XDG_RUNTIME_DIR=" + dir, "XDG_DATA_HOME=" + dir + "/data", "XDG_STATE_HOME=" + dir + "/state",
		"XDG_CONFIG_HOME=" + dir + "/config", "XDG_CACHE_HOME=" + dir + "/cache",
		"CENCI_SOCKET_DIR=" + w.sockDir, "HC_SESSION=test", "HC_TEST_ISOLATED=1", "NATIVE_TEST_WORLD=" + dir,
		"DOCKER_HOST=" + os.Getenv("DOCKER_HOST"), // empty means the default
	}
	w.model = newNativeModel(t)
	startIsolatedCore(t, func(args ...string) (string, error) { return w.exec(in.core, args...) })
	w.follow(t)
	return w
}

// killSurvivors ends and reports every process this world started that is still
// there. The marker is in the environment of nothing else.
func killSurvivors(t *testing.T, dir string) {
	marker := []byte("NATIVE_TEST_WORLD=" + dir + "\x00")
	alive := func() map[int]string {
		found := make(map[int]string)
		files, _ := filepath.Glob("/proc/[0-9]*/environ") // only a bad pattern fails
		for _, file := range files {
			// Another user's process cannot be read, and is not ours.
			data, err := os.ReadFile(file)
			if err != nil || !bytes.Contains(data, marker) {
				continue
			}
			if pid, err := strconv.Atoi(filepath.Base(filepath.Dir(file))); err == nil {
				cmdline, _ := os.ReadFile(filepath.Join(filepath.Dir(file), "cmdline"))
				found[pid] = strings.ReplaceAll(string(cmdline), "\x00", " ")
			}
		}
		return found
	}
	left := alive()
	for deadline := time.Now().Add(reportWait); len(left) > 0 && time.Now().Before(deadline); left = alive() {
		time.Sleep(100 * time.Millisecond)
	}
	for pid, cmdline := range left {
		t.Errorf("process %d outlived the test: %s", pid, cmdline)
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}

// noErr ends the test on a setup error.
func noErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	noErr(t, os.MkdirAll(filepath.Dir(path), 0o700))
	noErr(t, os.WriteFile(path, []byte(content), mode))
}

func (w *nativeWorld) exec(exe string, args ...string) (string, error) {
	return runBounded(nativeWait, w.dir, w.env, "", exe, args...)
}

func (w *nativeWorld) must(t *testing.T, exe string, args ...string) string {
	t.Helper()
	out, err := w.exec(exe, args...)
	noErr(t, err)
	return out
}

// follow subscribes to Core's events and waits for the subscription to answer.
func (w *nativeWorld) follow(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, w.in.core, "events", "--json")
	cmd.Dir, cmd.Env, cmd.WaitDelay = w.dir, w.env, time.Second
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	subscribed, ended := newLatch(), make(chan struct{})
	go func() {
		defer close(ended)
		lines := bufio.NewScanner(out)
		lines.Buffer(nil, 16<<20)
		for lines.Scan() {
			var message struct{ Params coreEvent }
			message.Params.Data.ExitCode = -1 // kept when Core names no code
			if err := json.Unmarshal(lines.Bytes(), &message); err != nil {
				// The kill at the end may cut a line short.
				if ctx.Err() == nil {
					t.Errorf("Core event %q: %v", lines.Text(), err)
				}
				continue
			}
			subscribed.raise()
			if message.Params.Terminal != "" {
				message.Params.at = time.Now()
				w.mu.Lock()
				w.events = append(w.events, message.Params)
				w.mu.Unlock()
			}
		}
		if ctx.Err() == nil {
			t.Errorf("Core's events ended early: %v", lines.Err())
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-ended
		_ = cmd.Wait() // the cancel kills it
	})
	select {
	case <-subscribed.Done():
	case <-time.After(nativeWait):
		t.Fatal("Core sent no event subscription reply")
	}
}

// startContainer runs the bare image the client runs inside, with the client
// packages read-only and linked where the sandbox installs them.
func (w *nativeWorld) startContainer(t *testing.T) {
	t.Helper()
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatalf("the container runs need Docker: %v", err)
	}
	w.docker = docker
	claude, codex := w.in.clients[0].binary, w.in.clients[1].binary
	// Codex finds its resources beside its own executable.
	codexRoot := filepath.Dir(filepath.Dir(codex))
	inner, err := filepath.Rel(codexRoot, codex)
	noErr(t, err)
	id := strings.TrimSpace(w.must(t, docker, "run", "--pull=never", "--detach", "--network", "host",
		"--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()), "-v", w.homes+":"+w.homes,
		"-v", filepath.Dir(claude)+":/opt/native/claude:ro", "-v", codexRoot+":/opt/native/codex:ro",
		"ubuntu:24.04", "sleep", "3600"))
	if len(id) != 64 || strings.Trim(id, "0123456789abcdef") != "" {
		t.Fatalf("docker run returned an invalid container ID %q", id)
	}
	w.container = id
	t.Cleanup(func() { w.must(t, docker, "rm", "--force", id) })
	w.must(t, docker, "exec", "--user", "0", id, "/bin/sh", "-ec",
		`mkdir -p "$1"; ln -s "$2" "$1/claude"; ln -s "$3" "$1/codex"`, "link", clientsDir,
		"/opt/native/claude/"+filepath.Base(claude), "/opt/native/codex/"+inner)
}

// openAttach reads the production attach command from `cenci open --dry-run`:
// its TTY flag ("" for none, as a supervised Codex exec run has) and everything after the
// container name. With announce, the dry run sees a Core terminal, so the command
// carries the launcher's status report.
func openAttach(t *testing.T, announce bool, openArgs []string) (tty string, inner []string) {
	t.Helper()
	dir := t.TempDir()
	// Only the dry run talks to these: it asks the runtime for its memory.
	for _, runtimeName := range []string{"docker", "podman"} {
		writeFile(t, filepath.Join(dir, "bin", runtimeName), "#!/bin/sh\n[ \"$1\" != info ] || echo 8000000000\n", 0o700)
	}
	repo, sockets := filepath.Join(dir, "repo"), filepath.Join(dir, "s")
	noErr(t, os.Mkdir(repo, 0o700))
	noErr(t, os.Mkdir(sockets, 0o700))
	env := []string{
		"PATH=" + filepath.Join(dir, "bin") + ":/usr/bin:/bin", "HOME=" + dir, "TERM=xterm-256color",
		"XDG_STATE_HOME=" + dir + "/state", "XDG_CONFIG_HOME=" + dir + "/config", "XDG_CACHE_HOME=" + dir + "/cache",
		"CENCI_SOCKET_DIR=" + sockets, "CENCI_SANDBOX_ASSETS=" + writeAssetFixture(t), "OPENAI_API_KEY=sk-dummy",
	}
	if announce {
		env = append(env, "HC_TERMINAL_ID=t1", "HC_TERMINAL_SOCKET="+dir+"/none.sock")
	}
	_, err := runBounded(nativeWait, repo, env, "", "git", "init", "-q")
	noErr(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), nativeWait)
	defer cancel()
	// Stdin stays nil, so /dev/null, which is what format-stream gives `cenci
	// open`: the attach flags of a Codex exec run follow its stdin.
	dryRun := exec.CommandContext(ctx, binaryPath, append([]string{"open", "--dry-run"}, openArgs...)...)
	dryRun.Dir, dryRun.Env, dryRun.WaitDelay = repo, env, time.Second
	raw, err := dryRun.Output()
	noErr(t, err)
	out := string(raw)
	_, attach, found := strings.Cut(out, "Agent attach (exec):\n")
	// The command ends at a blank line; a quoted script spans lines before it.
	line, _, _ := strings.Cut(strings.TrimSpace(attach), "\n\n")
	_, argv, ran := strings.Cut(line, " exec ")
	if !found || !ran {
		t.Fatalf("the dry run has no attach command:\n%s", out)
	}
	// The line is our own binary's shell quoting, so a shell reads it back.
	words := exectest.ShellArgv(t, "attach "+argv, "attach")[1:]
	i := 0
	if len(words) > 0 && (words[0] == "-it" || words[0] == "-i") {
		tty, i = words[0], 1
	}
	for i < len(words) && strings.HasPrefix(words[i], "-") {
		if words[i] == "-e" || words[i] == "-w" || words[i] == "-u" {
			i++
		}
		i++
	}
	if i+1 >= len(words) {
		t.Fatalf("unexpected attach command %q", words)
	}
	return tty, words[i+1:]
}

// nativeLaunch is one client in one fresh Core terminal.
type nativeLaunch struct {
	t                   *testing.T
	w                   *nativeWorld
	client              nativeClient
	home, work, address string
	model               *modelRun
	env                 []string
	// announces marks a command that carries the launcher's own status report.
	announces bool
	tty       string // the container attach's flag, "" for none and on the host
}

// noTTY says the client runs in the container with no terminal there.
func (l *nativeLaunch) noTTY() bool { return l.w.container != "" && l.tty != "-it" }

// prepare makes the launch's home, checkout, client config and model script.
func (w *nativeWorld) prepare(t *testing.T, client nativeClient, script modelScript, hold bool) *nativeLaunch {
	t.Helper()
	w.launches++
	name := "l" + strconv.Itoa(w.launches)
	home := filepath.Join(w.homes, name)
	l := &nativeLaunch{t: t, w: w, client: client, home: home, work: filepath.Join(home, "work")}
	model, baseURL := w.model.add(name, script, hold)
	l.model = model
	noErr(t, os.MkdirAll(l.work, 0o700))
	w.must(t, "git", "init", "-q", l.work)
	l.env = []string{
		"HOME=" + home, "XDG_CONFIG_HOME=" + home + "/.config", "XDG_CACHE_HOME=" + home + "/.cache",
		"XDG_DATA_HOME=" + home + "/.local/share", "XDG_STATE_HOME=" + home + "/.local/state",
	}
	if client.agent == "claude" {
		l.env = append(l.env, "ANTHROPIC_BASE_URL="+baseURL, "ANTHROPIC_API_KEY="+dummyKey,
			"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "DISABLE_UPDATES=1", "DISABLE_AUTOUPDATER=1",
			// The ci-repair command line names no model, so the environment does.
			"ANTHROPIC_MODEL="+client.model)
		// Onboarding, folder trust and the dummy key, all approved in advance.
		writeFile(t, filepath.Join(home, ".claude.json"), jsonText(map[string]any{
			"hasCompletedOnboarding": true, "theme": "dark",
			"customApiKeyResponses": map[string]any{"approved": []string{dummyKey[len(dummyKey)-20:]}, "rejected": []string{}},
			"projects":              map[string]any{l.work: map[string]any{"hasTrustDialogAccepted": true, "hasCompletedProjectOnboarding": true}},
		}), 0o600)
		writeFile(t, filepath.Join(home, ".claude", "settings.json"), `{"skipDangerousModePermissionPrompt":true}`, 0o600)
		// A stand-in for the Flow skill the ci-repair command line names.
		writeFile(t, filepath.Join(home, ".claude", "commands", "cenci", "ci-repair.md"), "Repair CI for $ARGUMENTS.\n", 0o600)
		return l
	}
	l.env = append(l.env, "CODEX_HOME="+home+"/.codex", "DUMMY_KEY=dummy")
	writeFile(t, filepath.Join(home, ".codex", "config.toml"), fmt.Sprintf(`model = %s
model_provider = "scripted"
approval_policy = "never"
sandbox_mode = "danger-full-access"
check_for_update_on_startup = false
analytics.enabled = false
features.default_mode_request_user_input = true
features.multi_agent = true

[model_providers.scripted]
name = "scripted"
base_url = "%s/v1"
wire_api = "responses"
env_key = "DUMMY_KEY"
request_max_retries = 0
stream_max_retries = 0

[projects.%s]
trust_level = "trusted"
`, jsonText(client.model), baseURL, jsonText(l.work)), 0o600)
	return l
}

// inContainer is the terminal command that runs inner inside the container.
func (l *nativeLaunch) inContainer(tty string, inner []string) []string {
	l.tty = tty
	// The caller's uid has no passwd entry in the image to name a shell.
	argv := []string{l.w.docker, "exec"}
	if tty != "" {
		argv = append(argv, tty)
	}
	argv = append(argv, "-w", l.work, "-e", "TERM=xterm-256color", "-e", "SHELL=/bin/bash")
	for _, kv := range l.env {
		argv = append(argv, "-e", kv)
	}
	return append(append(argv, l.w.container), inner...)
}

func (l *nativeLaunch) onHost(argv []string) []string {
	return append(append([]string{"/usr/bin/env"}, l.env...), argv...)
}

// command is the client's terminal command: on the host the client itself, in
// the container the production attach command.
func (l *nativeLaunch) command(batch bool, prompt string) []string {
	l.t.Helper()
	var args []string
	if batch {
		args = []string{l.client.batchArg}
	}
	if prompt != "" {
		args = append(args, prompt)
	}
	if l.w.container != "" {
		tty, inner := openAttach(l.t, false, append([]string{"--agent", l.client.agent, "--"}, args...))
		return l.inContainer(tty, inner)
	}
	argv := []string{"claude", "--dangerously-skip-permissions", "--model", l.client.model}
	if l.client.agent == "codex" {
		argv = []string{"codex"}
		if !batch {
			// Without it, detached processes outlive the terminal.
			argv = append(argv, "--no-daemon")
		}
	}
	return l.onHost(append(argv, args...))
}

// start opens a Core terminal on argv and ends it with the test.
func (l *nativeLaunch) start(argv []string) {
	l.t.Helper()
	l.announces = slices.ContainsFunc(argv, func(a string) bool { return strings.Contains(a, "]7501;state=idle") })
	out := l.core(append([]string{"--json", "run", "--bg", "--no-parent", "--cwd", l.work, "--"}, argv...)...)
	var receipt struct{ Address string }
	if err := json.Unmarshal([]byte(out), &receipt); err != nil || receipt.Address == "" {
		l.t.Fatalf("invalid Core receipt %q: %v", out, err)
	}
	l.address = receipt.Address
	l.t.Cleanup(func() {
		l.model.release.raise()
		l.model.childRelease.raise()
		writeFile(l.t, filepath.Join(l.home, "release"), "", 0o600)
		// Exit 3 is Core's not_found, and a finished terminal needs no kill.
		var exit *exec.ExitError
		if _, finished := l.finished(); !finished {
			if _, err := l.w.exec(l.w.in.core, "kill", l.address); err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 3) {
				l.t.Error(err)
			}
		}
		state := l.model.now()
		if state.problem != "" {
			l.t.Errorf("scripted model: %s", state.problem)
		}
		// Every launch of a client, ci-repair included, must ask for one model.
		if state.model != "" {
			if first, ok := l.w.asked[l.client.agent]; ok && first != state.model {
				l.t.Errorf("%s asked for model %q, earlier for %q", l.client.label, state.model, first)
			}
			l.w.asked[l.client.agent] = state.model
		}
	})
}

// await polls until ready, the bound passes or the terminal finishes, and says
// whether ready holds.
func (l *nativeLaunch) await(bound time.Duration, ready func() bool) bool {
	for deadline := time.Now().Add(bound); ; time.Sleep(20 * time.Millisecond) {
		if ready() {
			return true
		}
		if _, finished := l.finished(); finished || time.Now().After(deadline) {
			return ready()
		}
	}
}

func (l *nativeLaunch) finished() (exit int, ok bool) {
	for _, e := range l.w.eventsOf(l.address) {
		if e.Type == "finished" {
			// A death by signal has no exit code: name it as a shell does.
			if e.Data.Signal != 0 {
				return 128 + e.Data.Signal, true
			}
			return e.Data.ExitCode, true
		}
	}
	return 0, false
}

// noCrash fails an attended client that has ended any way but cleanly.
func (l *nativeLaunch) noCrash() {
	l.t.Helper()
	if exit, finished := l.finished(); finished && exit != 0 {
		l.t.Errorf("%s crashed: exit %d; screen:\n%s", l.client.label, exit, l.screen())
	}
}

func (l *nativeLaunch) screen() string {
	out, err := l.w.exec(l.w.in.core, "read", l.address, "--lines", "0")
	if err != nil {
		return err.Error()
	}
	return out
}

// linger gives the client time to report something more, unless it has finished.
func (l *nativeLaunch) linger() {
	l.await(settleWait/2, func() bool { return false })
}

// require fails the launch when something the scenario depends on never happens.
func (l *nativeLaunch) require(what string, ready func() bool) {
	l.t.Helper()
	if !l.await(nativeWait, ready) {
		exit, finished := l.finished()
		state := l.model.now()
		l.t.Fatalf("%s %s: %s (finished %t, exit %d); model problem %q, requests %s; screen:\n%s",
			l.client.label, l.client.version, what, finished, exit, state.problem, strings.Join(state.seen, ", "), l.screen())
	}
}

// requireRequest keeps a client that never started from being recorded silent.
func (l *nativeLaunch) requireRequest(n int) {
	l.t.Helper()
	l.require(fmt.Sprintf("never sent model request %d", n), func() bool { return l.model.now().requests >= n })
}

// replied says more than n replies to tool results have been written.
func (l *nativeLaunch) replied(n int) func() bool {
	return func() bool { return l.model.now().replies > n }
}

func (l *nativeLaunch) requireExit(want func(exit int) bool) {
	l.t.Helper()
	l.require("never exited", func() bool { _, ok := l.finished(); return ok })
	if exit, _ := l.finished(); exit < 0 || !want(exit) {
		l.t.Fatalf("%s crashed: exit %d; screen:\n%s", l.client.label, exit, l.screen())
	}
}

func succeeded(exit int) bool { return exit == 0 }

// awaitScreen waits until the client has drawn text.
func (l *nativeLaunch) awaitScreen(text string) {
	l.t.Helper()
	l.require("never showed "+strconv.Quote(text), func() bool { return strings.Contains(l.screen(), text) })
}

// awaitPrompt waits until the client has stopped drawing its first screen.
func (l *nativeLaunch) awaitPrompt() {
	l.t.Helper()
	last, since := "", time.Now()
	l.require("never settled on a first screen", func() bool {
		// A failed read is no settled screen, however often it repeats.
		if now, err := l.w.exec(l.w.in.core, "read", l.address, "--lines", "0"); err != nil || now != last {
			last, since = now, time.Now()
		}
		return strings.TrimSpace(last) != "" && time.Since(since) > 1500*time.Millisecond
	})
}

// core runs a Core command that must succeed.
func (l *nativeLaunch) core(args ...string) string {
	l.t.Helper()
	return l.w.must(l.t, l.w.in.core, args...)
}

func (l *nativeLaunch) exitClient() {
	l.t.Helper()
	l.core("send", "--force", l.address, l.client.quit)
	l.requireExit(succeeded)
}

// status is what Core shows for the terminal now; "" is no status.
func (l *nativeLaunch) status() (state, terminal string) {
	l.t.Helper()
	var got struct {
		State  string
		Status struct{ State string } // a null leaves it empty
	}
	noErr(l.t, json.Unmarshal([]byte(l.core("get", l.address, "--json")), &got))
	return got.Status.State, got.State
}

// nativeReport is one status Core holds after a client's report.
type nativeReport struct {
	state          string
	child, blocked bool // a working or a blocked child record
	at             time.Time
}

func (r nativeReport) working() bool { return r.state == "working" || r.child }

// history is every status change the recorder attributes to the client, a clear
// included. The launcher's own startup idle is never one of them.
func (l *nativeLaunch) history() []nativeReport {
	var history []nativeReport
	announced := l.announces
	for _, e := range l.w.eventsOf(l.address) {
		if e.Type != "status" {
			continue
		}
		r := nativeReport{at: e.at}
		if e.Data.Status != nil {
			r.state = e.Data.Status.State
		}
		if announced && r.state == "idle" {
			announced = false
			continue
		}
		for _, record := range e.Data.Records {
			r.child = r.child || record.State == "working"
			r.blocked = r.blocked || record.State == "blocked"
		}
		history = append(history, r)
	}
	return history
}

// reports are the history without the clears.
func (l *nativeLaunch) reports() []nativeReport {
	return slices.DeleteFunc(l.history(), func(r nativeReport) bool { return r.state == "" && !r.child && !r.blocked })
}

// current is the status now, the zero value once cleared.
func (l *nativeLaunch) current() nativeReport {
	if history := l.history(); len(history) > 0 {
		return history[len(history)-1]
	}
	return nativeReport{}
}

func (l *nativeLaunch) reported(state string) bool {
	return slices.ContainsFunc(l.reports(), func(r nativeReport) bool { return r.state == state })
}

func (l *nativeLaunch) seen() string {
	var states []string
	for _, r := range l.reports() {
		state := r.state
		if r.child {
			state += "+working child"
		}
		if r.blocked {
			state += "+blocked child"
		}
		states = append(states, state)
	}
	return cmp.Or(strings.Join(states, " > "), "no client report")
}

// nativeCase is one client, mode and placement of the matrix.
type nativeCase struct {
	w      *nativeWorld
	client nativeClient
	batch  bool
	// completed is the last report after a completed turn; done, if any said done.
	completed string
	done      bool
}

func (c *nativeCase) mode() string {
	return map[bool]string{true: "batch", false: "attended"}[c.batch]
}

func (c *nativeCase) row(t *testing.T, check, result, detail string) {
	t.Helper()
	t.Logf("%s: %s (%s)", check, result, detail)
	placement := map[bool]string{true: "host", false: "container"}[c.w.container == ""]
	c.w.rows = append(c.w.rows, fmt.Sprintf("| %s | %s | %s | %s | %s %s, Core %s | %s |",
		c.client.label, c.mode(), placement, check, c.client.label, c.client.version, c.w.in.coreVersion, result))
}

// check records a rule's outcome. No client report is always a fail.
func (c *nativeCase) check(t *testing.T, l *nativeLaunch, check string, passed bool) {
	t.Helper()
	results := map[bool]string{true: observedPass, false: observedFail}
	c.row(t, check, results[passed && len(l.reports()) > 0], l.seen())
}

// turn covers session start, activity, the completed turn and session end.
func (c *nativeCase) turn(t *testing.T) {
	l := c.w.prepare(t, c.client, scriptText, true)
	idle := false
	idleDone := func() bool { return len(l.reports()) > 0 && !l.reported("done") }
	if c.batch {
		l.start(l.command(true, l.model.prompt))
	} else {
		// The idle prompt comes first: a turn that has not started.
		l.start(l.command(false, ""))
		l.awaitPrompt()
		l.await(reportWait, func() bool { return len(l.reports()) > 0 })
		l.await(settleWait/2, func() bool { return l.reported("done") })
		idle = idleDone()
		l.core("send", "--force", l.address, l.model.prompt)
	}
	l.requireRequest(1)
	l.require("the reply never started", l.model.streamed.raised)
	l.await(reportWait, func() bool { return l.current().state == "working" })
	c.check(t, l, "session-start", len(l.reports()) > 0)
	c.check(t, l, "active", l.current().state == "working")
	if c.batch {
		idle = idleDone()
	}
	c.check(t, l, "idle-without-completion", idle)

	l.model.release.raise()
	l.await(reportWait, func() bool { return l.reported("done") })
	_, terminal := l.status()
	// In batch the client may be gone by now; the events keep their order, and
	// a report seen in them was made while the terminal was live.
	c.check(t, l, "turn-terminal-live", l.reported("done") && (c.batch || terminal == "live"))
	// Let a client that reports idle after a turn do so.
	l.linger()
	if reports := l.reports(); len(reports) > 0 {
		c.completed, c.done = reports[len(reports)-1].state, l.reported("done")
	}
	if c.batch {
		l.requireExit(succeeded)
	} else {
		l.exitClient()
	}
	state, _ := l.status()
	c.check(t, l, "session-end", state == "")
}

// open starts a fresh launch on its prompt and waits for its model request.
func (c *nativeCase) open(t *testing.T, script modelScript, hold bool) *nativeLaunch {
	t.Helper()
	l := c.w.prepare(t, c.client, script, hold)
	l.start(l.command(c.batch, l.model.prompt))
	l.requireRequest(1)
	return l
}

func (c *nativeCase) interrupt(t *testing.T) {
	l := c.open(t, scriptText, true)
	l.require("the reply never started", l.model.streamed.raised)
	// Interrupt only after the first text has reached the client.
	key := "esc"
	if c.batch {
		key = "ctrl+c"
	} else {
		l.awaitScreen("scripted-reply")
	}
	l.await(reportWait, func() bool { return l.current().state == "working" })
	before := len(l.reports())
	l.core("keys", l.address, key)
	// Without a tty, Ctrl+C ends the attach client and never reaches the client in
	// the container, which keeps its request open: a result, not a failure.
	l.require("the interrupt did not stop the model request", func() bool {
		_, finished := l.finished()
		return l.model.aborted.raised() || finished && l.noTTY()
	})
	// An abort may trail the terminal's end. A client still holding its request
	// after that is killed, and the model must see it go.
	stopped := true
	select {
	case <-l.model.aborted.Done():
	case <-time.After(settleWait):
		stopped = false
		t.Log("no tty: the client in the container kept its model request open")
		l.w.must(t, l.w.docker, "exec", l.w.container, "/bin/sh", "-c",
			`for e in /proc/[0-9]*/environ; do ! grep -qzxF "HOME=$1" "$e" 2>/dev/null || { p=${e%/environ}; kill -9 "${p#/proc/}"; }; done; :`, "kill", l.home)
		select {
		case <-l.model.aborted.Done():
		case <-time.After(reportWait):
			t.Fatal("the client in the container outlived its kill")
		}
	}
	// A report that stays working has not reported the interruption.
	differs := func() bool {
		reports := l.reports()
		if len(reports) <= before {
			return false
		}
		last := reports[len(reports)-1].state
		return last != c.completed && last != "working"
	}
	l.await(settleWait, differs)
	// Judge what the client has settled on, not a state it passed through.
	l.linger()
	// Attended, the comparison means nothing unless the completed turn said done.
	if !c.batch && !c.done && len(l.reports()) > 0 {
		c.row(t, "interrupt", unavailable, "no done report after a completed turn; "+l.seen())
	} else {
		c.check(t, l, "interrupt", stopped && differs())
	}
	t.Logf("interrupt (%s): report after a completed turn %q", key, c.completed)
	if !c.batch {
		l.noCrash()
		return
	}
	// Ctrl+C ends a batch client with its own code. Without a tty it is the
	// attach that gets the signal: Docker may exit 0 or on the signal. An
	// interrupted turn is never a completed one, whatever the exit code.
	want := map[string]int{"claude": 0, "codex": 1}[c.client.agent]
	l.requireExit(func(exit int) bool { return exit == want || l.noTTY() && (exit == 0 || exit == 128+int(syscall.SIGINT)) })
	if l.reported("done") {
		t.Errorf("an interrupted batch turn reported done: %s", l.seen())
	}
}

// heartbeat says whether the background command is still writing.
func heartbeat(path string) bool {
	size := func() int {
		data, _ := os.ReadFile(path) // an absent file reads as empty
		return len(data)
	}
	for first, deadline := size(), time.Now().Add(3*time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if size() > first {
			return true
		}
	}
	return false
}

// work records a check about work that outlives the parent's turn. It is judged
// only while that work is proven alive.
func (c *nativeCase) work(t *testing.T, l *nativeLaunch, check string, alive func() bool) {
	t.Helper()
	// Give the client time to say the turn is over, the thing that would be wrong.
	l.await(settleWait, func() bool { s := l.current().state; return s == "done" || s == "error" })
	now := l.current()
	switch {
	case len(l.reports()) == 0:
		c.row(t, check, observedFail, l.seen())
	case !alive():
		c.row(t, check, unavailable, "the work could not be shown alive; "+l.seen())
	default:
		c.check(t, l, check, now.working())
	}
	l.noCrash()
}

func (c *nativeCase) background(t *testing.T) {
	l := c.w.prepare(t, c.client, scriptBackground, false)
	alive := filepath.Join(l.home, "alive")
	// The command is set before the start. It is bounded, so it cannot outlive a
	// test that dies.
	l.model.command = fmt.Sprintf("i=0; while [ ! -e %s ] && [ $i -lt 600 ]; do echo . >>%s; sleep 0.2; i=$((i+1)); done",
		exectest.ShellQuote(filepath.Join(l.home, "release")), exectest.ShellQuote(alive))
	l.start(l.command(c.batch, l.model.prompt))
	l.requireRequest(1)
	l.require("the background command never started", func() bool { _, err := os.Stat(alive); return err == nil })
	l.requireRequest(2)
	l.require("the parent's turn never ended", l.replied(0))
	c.work(t, l, "background", func() bool { return heartbeat(alive) })
}

func (c *nativeCase) child(t *testing.T) {
	l := c.open(t, scriptChild, false)
	l.require("the subagent never asked the model", l.model.childStarted.raised)
	// An asynchronous subagent lets the parent finish its turn; a blocking one
	// keeps it waiting.
	l.await(settleWait, l.replied(0))
	c.work(t, l, "child", func() bool {
		_, finished := l.finished()
		return !finished && !l.model.childAborted.raised()
	})
}

func (c *nativeCase) failure(t *testing.T) {
	l := c.open(t, scriptFailure, false)
	l.await(reportWait, func() bool { return l.reported("error") })
	c.check(t, l, "failure", l.reported("error"))
	if c.batch {
		l.requireExit(func(exit int) bool { return exit == 1 }) // the refusal
	} else {
		l.noCrash()
	}
	t.Logf("model requests: %s", strings.Join(l.model.now().seen, ", "))
}

func (c *nativeCase) choice(t *testing.T) {
	l := c.open(t, scriptChoice, false)
	l.awaitScreen(choiceQuestion)
	// An asynchronous question lets the turn end while it is still unanswered.
	l.await(settleWait/2, l.replied(0))
	blocked := func() bool { r := l.current(); return r.state == "blocked" || r.blocked }
	l.await(reportWait, blocked)
	c.check(t, l, "choice", blocked())
	replies, before := l.model.now().replies, len(l.reports())
	if l.model.now().asynchronous {
		// Once the turn has ended, typing is how such a question is answered.
		l.core("send", "--force", l.address, "A")
	} else {
		l.core("keys", l.address, "enter")
	}
	l.require("the answer never reached the model", l.replied(replies))
	// Only a report made after the answer counts: an earlier one proves nothing.
	answered := func() bool { return len(l.reports()) > before }
	l.await(settleWait, func() bool { return answered() && l.current().state == "done" })
	now := l.current()
	c.check(t, l, "resume", answered() && (now.working() || now.state == "done"))
	l.noCrash()
}

// ciRepair runs the exact command line babysit's repair worker is built from.
func (c *nativeCase) ciRepair(t *testing.T) {
	l := c.w.prepare(t, c.client, scriptText, true)
	config, err := run.Load(filepath.Join(l.home, "no-config.json"))
	noErr(t, err)
	argv, err := config.BuildCommand(c.client.agent, "ci-repair", "1", "", c.w.container != "")
	noErr(t, err)
	t.Logf("command line: %q", argv)
	if c.w.container == "" {
		l.start(l.onHost(argv))
	} else {
		// `cenci open ...` becomes the attach command it would run.
		i := slices.Index(argv, "open")
		if i < 1 || argv[i-1] != "cenci" {
			t.Fatalf("the sandbox command line has no cenci open: %q", argv)
		}
		tty, inner := openAttach(t, false, argv[i+1:])
		l.start(append(slices.Clone(argv[:i-1]), l.inContainer(tty, inner)...))
	}
	l.requireRequest(1)
	l.require("the reply never started", l.model.streamed.raised)
	l.await(reportWait, func() bool { return l.reported("working") })
	l.model.release.raise()
	l.requireExit(succeeded)
	reports := l.reports()
	at := slices.IndexFunc(reports, func(r nativeReport) bool { return r.state == "working" })
	done := at >= 0 && slices.ContainsFunc(reports[at:], func(r nativeReport) bool { return r.state == "done" })
	c.check(t, l, "ci-repair", done)
}

func (w *nativeWorld) runMatrix(t *testing.T) {
	t.Helper()
	defer func() {
		fmt.Println("| Client | Mode | Placement | Check | Versions | Result |\n|---|---|---|---|---|---|")
		fmt.Println(strings.Join(w.rows, "\n"))
		for _, client := range w.in.clients {
			fmt.Printf("Model: %s, --model %s, requests named %q\n", client.label, client.model, w.asked[client.agent])
		}
	}()
	for _, client := range w.in.clients {
		for _, batch := range []bool{false, true} {
			c := &nativeCase{w: w, client: client, batch: batch}
			t.Run(client.agent+"/"+c.mode(), func(t *testing.T) {
				t.Run("turn", c.turn)
				t.Run("interrupt", c.interrupt)
				t.Run("background", c.background)
				t.Run("child", c.child)
				t.Run("failure", c.failure)
				if batch {
					t.Run("ci-repair", c.ciRepair)
				} else {
					t.Run("choice", c.choice)
				}
			})
		}
	}
}

// launcherControl runs the announcing attach command with a silent stand-in for
// the client: Core shows the launcher's idle and the recorder returns nothing.
func (w *nativeWorld) launcherControl(t *testing.T, client nativeClient) {
	t.Helper()
	l := w.prepare(t, client, scriptText, false)
	args := []string{"--agent", client.agent, "--"}
	if _, silent := openAttach(t, false, args); strings.Contains(strings.Join(silent, " "), "]7501;") {
		t.Fatalf("the command the client runs under announces a status: %q", silent)
	}
	tty, inner := openAttach(t, true, args)
	standin := filepath.Join(l.home, "standin")
	writeFile(t, standin, "#!/bin/sh\nexec sleep 60\n", 0o700)
	at := slices.Index(inner, clientsDir+"/"+client.agent)
	if at < 0 {
		t.Fatalf("the attach command does not run the client: %q", inner)
	}
	inner[at] = standin
	argv := l.onHost(inner)
	if w.container != "" {
		argv = l.inContainer(tty, inner)
	}
	l.start(argv)
	if !l.announces {
		t.Fatalf("the control command carries no launcher report: %q", inner)
	}
	// The event must be on record, or an empty history would prove nothing.
	l.require("Core never sent the launcher's idle", func() bool {
		return slices.ContainsFunc(l.w.eventsOf(l.address), func(e coreEvent) bool {
			return e.Type == "status" && e.Data.Status != nil && e.Data.Status.State == "idle"
		})
	})
	l.linger()
	if state, terminal := l.status(); state != "idle" || terminal != "live" {
		t.Fatalf("Core shows %q on a %s terminal, want the launcher's idle", state, terminal)
	}
	if got := l.history(); len(got) != 0 {
		t.Fatalf("the launcher's report was recorded as the client's: %s", l.seen())
	}
}

func TestNativeStatusHost(t *testing.T) {
	newNativeWorld(t, nativeInputs(t)).runMatrix(t)
}

func TestNativeStatusContainer(t *testing.T) {
	w := newNativeWorld(t, nativeInputs(t))
	w.startContainer(t)
	for _, client := range w.in.clients {
		t.Run(client.agent+"/launcher-idle", func(t *testing.T) { w.launcherControl(t, client) })
	}
	w.runMatrix(t)
}

// TestNativeLauncherIdleHost is the launcher control without a container: the
// production announcing wrapper, run directly in a Core terminal.
func TestNativeLauncherIdleHost(t *testing.T) {
	w := newNativeWorld(t, nativeInputs(t))
	for _, client := range w.in.clients {
		t.Run(client.agent, func(t *testing.T) { w.launcherControl(t, client) })
	}
}

// hookPlugin copies the Watch plugin with a stubbed bootstrap and wrappers that
// log to $HOOK_LOG and then exec the built cenci.
func (w *nativeWorld) hookPlugin(t *testing.T) string {
	t.Helper()
	plugin := filepath.Join(w.dir, "plugin")
	noErr(t, os.CopyFS(plugin, os.DirFS("plugin")))
	for _, dir := range []string{"hooks", "codex"} {
		notify := filepath.Join(plugin, dir, "notify.sh")
		noErr(t, os.Rename(notify, notify+".real"))
		writeFile(t, notify, "#!/bin/sh\necho wrapper >>\"$HOOK_LOG\"\nexec \"$0.real\"\n", 0o700)
		writeFile(t, filepath.Join(plugin, dir, "bootstrap.sh"), "#!/bin/sh\necho bootstrap >>\"$HOOK_LOG\"\n", 0o700)
	}
	writeFile(t, filepath.Join(plugin, "bin", "cenci"),
		"#!/bin/sh\necho notify >>\"$HOOK_LOG\"\nexec "+exectest.ShellQuote(binaryPath)+" \"$@\"\n", 0o700)
	return plugin
}

// daemonDone follows the daemon's broadcast and returns when it first showed the
// terminal done, the zero time if it has not.
func daemonDone(t *testing.T, address *string) func() time.Time {
	t.Helper()
	client, err := watch.Dial(watch.DefaultSocketPath())
	noErr(t, err)
	var mu sync.Mutex
	first := make(map[string]time.Time)
	ended, closing := make(chan struct{}), newLatch()
	go func() {
		defer close(ended)
		for {
			snapshot, err := client.ReadSnapshot()
			if err != nil {
				// Only the cleanup's own close may end the broadcast.
				if !closing.raised() {
					t.Errorf("daemon broadcast: %v", err)
				}
				return
			}
			mu.Lock()
			for _, window := range snapshot.Windows {
				if _, seen := first[window.HerdrTerminal]; !seen && window.Status == "done" {
					first[window.HerdrTerminal] = time.Now()
				}
			}
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		closing.raise()
		_ = client.Close()
		<-ended
	})
	return func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return first[*address]
	}
}

// TestNativeHookCostHost logs what the Watch status hooks cost each client, with
// the hooks off and on. The measurements are logged, never asserted on, apart
// from whether a hook ran at all.
func TestNativeHookCostHost(t *testing.T) {
	w := newNativeWorld(t, nativeInputs(t))
	plugin := w.hookPlugin(t)
	t.Setenv("CENCI_SOCKET_DIR", w.sockDir)
	// The daemon must reach no real tmux server, GitHub or container runtime.
	stubs := filepath.Join(w.dir, "stubs")
	for _, name := range []string{"tmux", "gh", "docker", "podman"} {
		writeFile(t, filepath.Join(stubs, name), "#!/bin/sh\necho 'no server running' >&2\nexit 1\n", 0o700)
	}
	startTestDaemon(t, w.dir, append(slices.Clone(w.env), "PATH="+stubs+":/usr/bin:/bin", "HC_SOCKET="+filepath.Join(w.dir, "herdr-core", "test.sock")))
	rows := []string{"| Client | Mode | Status hooks | Hook invocations | Subprocesses | Latency to done |", "|---|---|---|---|---|---|"}
	defer func() { fmt.Println(strings.Join(rows, "\n")) }()
	for _, client := range w.in.clients {
		for _, batch := range []bool{false, true} {
			for _, hooks := range []string{"off", "on"} {
				c := &nativeCase{w: w, client: client, batch: batch}
				t.Run(client.agent+"/"+c.mode()+"/hooks-"+hooks, func(t *testing.T) {
					l := w.prepare(t, client, scriptText, false)
					calls := filepath.Join(l.home, "hook-calls")
					if hooks == "on" {
						l.env = append(l.env, "HOOK_LOG="+calls, "PLUGIN_ROOT="+plugin)
					}
					argv := l.command(batch, l.model.prompt)
					if hooks == "on" {
						extra := []string{"--plugin-dir", plugin}
						if client.agent == "codex" {
							manifest, err := os.ReadFile(filepath.Join(plugin, "codex", "hooks.json"))
							noErr(t, err)
							writeFile(t, filepath.Join(l.home, ".codex", "hooks.json"), string(manifest), 0o600)
							extra = []string{"--dangerously-bypass-hook-trust"}
						}
						at := slices.Index(argv, client.agent) + 1
						if batch && client.agent == "codex" {
							at++ // after `exec`
						}
						argv = slices.Insert(argv, at, extra...)
					}
					snapshotDone := daemonDone(t, &l.address)
					l.start(argv)
					l.requireRequest(1)
					// Off, the client's own report in Core; on, the daemon's status.
					done := func() time.Time {
						if hooks == "on" {
							return snapshotDone()
						}
						for _, r := range l.reports() {
							if r.state == "done" {
								return r.at
							}
						}
						return time.Time{}
					}
					l.await(reportWait, func() bool { return !done().IsZero() })
					latency := "none: never done"
					if at := done(); !at.IsZero() {
						latency = at.Sub(l.model.now().lastByte).Round(time.Millisecond).String()
					}
					if batch {
						l.requireExit(succeeded)
					} else {
						l.awaitScreen("turn finished")
						l.exitClient()
					}
					data, err := os.ReadFile(calls)
					if err != nil && !os.IsNotExist(err) {
						t.Fatal(err)
					}
					lines, count := strings.Fields(string(data)), func(name string) int { return strings.Count(string(data), name+"\n") }
					wrappers, notifies, bootstraps := count("wrapper"), count("notify"), count("bootstrap")
					t.Logf("hook invocations: %d", wrappers)
					t.Logf("hook subprocesses: %d (wrapper %d, cenci notify %d, bootstrap %d)", len(lines), wrappers, notifies, bootstraps)
					t.Logf("status latency, model's last byte to done: %s", latency)
					if hooks == "off" && len(lines) != 0 {
						t.Errorf("hooks ran with the plugin not loaded: %q", lines)
					}
					if hooks == "on" && (wrappers == 0 || notifies == 0) {
						t.Errorf("no hook ran with the plugin loaded: %q", lines)
					}
					rows = append(rows, fmt.Sprintf("| %s | %s | %s | %d | %d | %s |", client.label, c.mode(), hooks, wrappers, len(lines), latency))
				})
			}
		}
	}
}
