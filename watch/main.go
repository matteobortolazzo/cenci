package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
)

// version is stamped at build time via -ldflags "-X main.version=<ver>".
// It defaults to "dev" for local/test builds.
var version = "dev"

func main() {
	herdr.ClearInheritedTmux()
	// argv[0] alias: a binary invoked (directly or via a symlink/copy) as
	// "cn" defaults to `cenci open <args>`, with an explicit "remote"
	// exception for native host remote control.
	if filepath.Base(os.Args[0]) == "cn" {
		if len(os.Args) > 1 && os.Args[1] == "remote" {
			runRemote(os.Args[2:])
		} else {
			runOpen(os.Args[1:])
		}
		return
	}

	// Tombstone argv[0] alias: the cenci-sand bash launcher was folded into
	// this binary, and install.sh repoints a stale ~/.local/bin/cenci-sand
	// symlink here. Old flags and new verbs don't map 1:1, so instead of
	// guessing we fail loudly with the migration map — stale references in
	// user scripts and repo docs get guidance instead of a dangling command.
	if filepath.Base(os.Args[0]) == "cenci-sand" {
		fmt.Fprint(os.Stderr, `cenci-sand has been folded into the cenci binary.
  cenci-sand [shortcut] [flags] [-- args]  ->  cenci open ...   (or: cn ...)
  cenci-sand --build | --build-base | --prune | --update-plugins | --reap-orphans | --reseed-creds  ->  cenci sandbox <verb>
Details: docs/migrating-to-cenci.md in the cenci repo.
`)
		os.Exit(2)
	}

	// BREAKING: bare `cenci` (and any unrecognized top-level subcommand
	// or flag) used to fall through to running the daemon in the foreground.
	// It now always prints usage and exits 2 — the daemon only starts via the
	// explicit `daemon` subcommand group below. This makes `cenci` with
	// a typo'd or missing subcommand fail loudly instead of silently
	// launching a long-running foreground process.
	if len(os.Args) < 2 {
		printUsage(os.Stderr)
		os.Exit(2)
	}
	switch os.Args[1] {
	case "daemon":
		runDaemonGroup(os.Args[2:])
	case "status":
		runStatus(os.Args[2:])
	case "widget-json", "waybar": // "waybar" is a hidden alias kept for existing consumers
		runWidgetJSON(os.Args[2:])
	case "notify":
		runNotify(os.Args[2:])
	case "bind":
		runBind(os.Args[2:])
	case "format-stream":
		runFormatStream(os.Args[2:])
	case "run":
		runRun(os.Args[2:])
	case "up":
		runUp(os.Args[2:])
	case "babysit":
		runBabysit(os.Args[2:])
	case "dispatch":
		runDispatch(os.Args[2:])
	case "fleet":
		os.Exit(runFleet(os.Args[2:]))
	case "incident":
		runIncident(os.Args[2:])
	case "autonomy":
		os.Exit(runAutonomy(os.Args[2:]))
	case "automerge":
		runAutomerge(os.Args[2:])
	case "planning":
		runPlanning(os.Args[2:])
	case "close":
		runClose(os.Args[2:])
	case "pipeline":
		runPipeline(os.Args[2:])
	case "sandbox":
		runSandboxGroup(os.Args[2:])
	case "worktrees":
		runWorktrees(os.Args[2:])
	case "runs":
		runRuns(os.Args[2:])
	case "open":
		runOpen(os.Args[2:])
	case "remote":
		runRemote(os.Args[2:])
	case "diagnose":
		runDiagnose(os.Args[2:])
	case "audit":
		runAudit(os.Args[2:])
	case "security":
		runSecurityGroup(os.Args[2:])
	case "support-bundle":
		runSupportBundle(os.Args[2:])
	case "doctor":
		runDoctor(os.Args[2:])
	case "update":
		runUpdate(os.Args[2:])
	case "uninstall":
		runUninstall(os.Args[2:])
	case "version", "--version", "-version":
		runVersion()
	case "socket-dir":
		runSocketDir()
	case "help", "-h", "--help":
		printUsage(os.Stdout)
	default:
		fmt.Fprintf(os.Stderr, "cenci: unknown subcommand %q\n", os.Args[1])
		os.Exit(2)
	}
}

// printUsage writes the top-level command overview to w. It is what bare
// `cenci`, `cenci help`/`-h`/`--help`, and any unrecognized
// subcommand or flag print.
func printUsage(w io.Writer) {
	_, _ = fmt.Fprint(w, `cenci — attention layer for Claude Code / Codex tmux sessions

Usage:
  cenci <command> [flags]

Commands:
  daemon start|stop|restart|status|hook-health|install-service|uninstall-service|service-status
                                     manage the background daemon (bare "daemon" acts as "start")
  status [--json]                    human-readable session/daemon/dispatch overview; --json prints sessions, owned runs and Herdr
  widget-json                        machine-readable status for bar widgets (Waybar custom module protocol); "waybar" is a hidden alias
  notify                             deliver a hook event to the daemon (used by installed hooks)
  bind <session-id>                  pin a Codex session to the tmux pane this runs in (after the daemon checks the pane, socket and server pid)
  up                                 start or enter the cenci tmux server and session (tmux -L cenci) and make sure the daemon is running
  run                                launch a workflow in tmux or Herdr Core
  format-stream [--sandbox] [--agent claude|codex] -- <command> [args...]
                                     render a Claude print-mode or codex exec worker's event stream as text and stop it after its result so its tmux window closes (cenci run wraps the finite workers in it)
  babysit                            supervise an open PR until it merges or closes
  dispatch                           fleet auto-dispatch (enroll/unenroll/status/loop/plan-refined)
  fleet                              place and monitor sandboxed workflows on Herdr machines
  incident run|verify|status|cancel|setup
                                     opt-in local Azure incident worker, identity verification, durable status and cancellation, identity setup (read-only preview, or --apply to create role assignments and write the config's auth)
  incident verify --config PATH [--propagation-wait D]
                                     authenticate as the configured worker identity and run read-only probes (telemetry query, broker peek); D is 30s-15m, retries only authorization-denied
  incident setup --config PATH [--identity new|existing|managed] [--tenant UUID] [--subscription UUID] [--client-id UUID] [--principal-object-id UUID] [--display-name NAME] [--certificate-path PATH] [--service-bus-namespace-id ID] [--workspace-resource-id UUID=ID]... [--apply [--yes]] [--replace-auth]
                                     preview the worker identity and least-privilege az role commands (changes nothing); --apply creates the missing role assignments and writes only the config's auth section after confirmation, then verifies
  autonomy setup|status|core         configure or inspect this machine’s repository automation
  automerge on|off|status            toggle or inspect the fleet-wide automerge kill switch (automerge.enabled)
  planning attended on|off|status    toggle or inspect the fleet-wide planning.attended narrowing switch (suppresses unattended lean-planning pickups on this machine)
  planning sensitive-exemptions [--dir PATH] --json
                                     print the repo's security.sensitivePathExemptions as committed at the remote-confirmed default-branch tip (status ok|absent|malformed|unconfirmed|unreadable; only ok carries exemptions)
  planning generated-paths [--dir PATH] --json
                                     print the repo's sizing.generatedPaths as committed at the remote-confirmed default-branch tip (status ok|absent|malformed|unconfirmed|unreadable; only ok carries globs)
  planning eligibility <id> --authorization KIND --plan-file .plans/NAME --json
                                     print the read-only eligibility verdict for one saved plan or resume candidate (decision, reasons, summary); writes nothing
  close                              close a finished/idle agent window or Herdr run
  pipeline                           drive the implement pipeline's stage state machine (prepare|plan|await-input|execute|review|finalize) plus mechanics verbs (label|worktree|worktree-cleanup|artifact|plan-check|followup)
  sandbox                            manage the sandbox container (build|build-base|prune|update-agent|update-plugins|reseed-creds|reap-orphans|ls|stop)
  worktrees ls                       list this repo's .worktrees/* worktrees with verdict, reason and size, changing nothing
  worktrees prune [--dry-run] [--keep-other-environment]
                                     remove this repo's finished and stale worktrees, or with --dry-run print what would go; --keep-other-environment keeps those registered in the other environment (host or sandbox)
  runs ls [--json]                   list the refine runs this host tracks with state, reason and handle, changing nothing
  runs inspect <handle> [--json]     show one tracked run's record fields and attach hint
  runs probe <handle> [--json]       re-check one tracked run: active, starting, exited or unknown (exit 1 when unknown)
  runs stop <handle> [--json]        stop one verified Herdr run: stopped, refused or unknown (exit 1 unless stopped)
  open [shortcut]                    launch or attach an interactive sandbox session (aliased by the "cn" binary name)
  remote claude|codex                native host remote control (also: cn remote); Codex start|pair|stop
  diagnose [flags]                   read-only report on a sandbox session's container/daemon/version health
  audit [flags]                      read-only report on the effective sandbox security posture the launcher would apply (mounts, env names, network, dind, credential sources, boundary weakenings)
  security explain [flags]           plain-language "why this is/isn't safe" narrative over the same posture cenci audit reports
  support-bundle [--output PATH]     collect a sanitized diagnostic archive (versions, env var names, daemon/container health, logs)
  doctor                             check prerequisites and installed stack components, change nothing (delegates to the installed cenci-installer wrapper)
  update                             update installed plugins and restart the daemon (delegates to the installed cenci-installer wrapper)
  uninstall                          remove installed plugins, PATH links, daemon, and config (delegates to the installed cenci-installer wrapper)
  version                            print the binary version
  socket-dir                         print the resolved socket directory

Run 'cenci <command> -h' for command-specific flags where supported.
`)
}

// runVersion prints the binary's stamped version and exits 0. It performs no
// side effects (no daemon start, no config load, no dispatch pass), so it is
// safe to use as a capability/version probe.
func runVersion() {
	fmt.Printf("cenci %s\n", version)
}

// runSocketDir prints the resolved cenci socket directory to stdout and
// exits 0, so shell consumers (widget scripts, tests) don't reimplement
// the three-tier $CENCI_SOCKET_DIR -> $XDG_STATE_HOME/cenci/run ->
// /tmp/cenci-<uid>/cenci resolution chain themselves and risk drift. Exits 1
// on error.
func runSocketDir() {
	dir, err := ipc.DefaultSocketDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "cenci socket-dir: %v\n", err)
		os.Exit(1)
	}
	fmt.Println(dir)
}

// -- doctor / update / uninstall ------------------------------------------

// wrapperBinaryName is the marketplace-backed front door installed on user
// machines (see the repo-root `cenci` script), which routes
// "doctor"/"update"/"uninstall" into install.sh's MODE handling. `cenci
// doctor`/`update`/`uninstall` shell out to it rather than reimplementing
// installer logic in Go, so there is exactly one implementation of each mode.
// It is installed at ~/.local/bin/cenci-installer (not "cenci") to avoid
// colliding with the "cenci" launcher symlink that points at this very
// daemon binary.
const wrapperBinaryName = "cenci-installer"

// runDoctor implements `cenci doctor`: shells out to the installed
// `cenci doctor` wrapper.
func runDoctor(args []string) {
	fs := flag.NewFlagSet("doctor", flag.ExitOnError)
	_ = fs.Parse(args)
	rejectExtra("cenci doctor", fs.Args())
	runWrapperMode("doctor", nil)
}

// runUpdate implements `cenci update`: shells out to the installed
// `cenci update` wrapper.
func runUpdate(args []string) {
	fs := flag.NewFlagSet("update", flag.ExitOnError)
	yes := fs.Bool("yes", false, "accept defaults without prompting")
	shortYes := fs.Bool("y", false, "accept defaults without prompting")
	build := fs.Bool("build", false, "build the sandbox image")
	noBuild := fs.Bool("no-build", false, "skip the sandbox image build")
	lazyboards := fs.Bool("lazyboards", false, "install or reconcile lazyboards")
	noLazyboards := fs.Bool("no-lazyboards", false, "skip lazyboards reconciliation")
	hostCcline := fs.Bool("host-ccline", false, "set up ccline for host Claude Code")
	noHostCcline := fs.Bool("no-host-ccline", false, "skip host ccline setup")
	hostPermissions := fs.Bool("host-permissions", false, "allow gh commands in host clients")
	noHostPermissions := fs.Bool("no-host-permissions", false, "skip host command permissions")
	_ = fs.Parse(args)
	rejectExtra("cenci update", fs.Args())
	if *build && *noBuild {
		fmt.Fprintln(os.Stderr, "cenci update: --build and --no-build conflict")
		os.Exit(2)
	}
	if *lazyboards && *noLazyboards {
		fmt.Fprintln(os.Stderr, "cenci update: --lazyboards and --no-lazyboards conflict")
		os.Exit(2)
	}
	forward := make([]string, 0, 3)
	if (*hostCcline && *noHostCcline) || (*hostPermissions && *noHostPermissions) {
		fmt.Fprintln(os.Stderr, "cenci update: conflicting host setup flags")
		os.Exit(2)
	}
	if *yes || *shortYes {
		forward = append(forward, "--yes")
	}
	if *build {
		forward = append(forward, "--build")
	} else if *noBuild {
		forward = append(forward, "--no-build")
	}
	if *lazyboards {
		forward = append(forward, "--lazyboards")
	} else if *noLazyboards {
		forward = append(forward, "--no-lazyboards")
	}
	if *hostCcline {
		forward = append(forward, "--host-ccline")
	} else if *noHostCcline {
		forward = append(forward, "--no-host-ccline")
	}
	if *hostPermissions {
		forward = append(forward, "--host-permissions")
	} else if *noHostPermissions {
		forward = append(forward, "--no-host-permissions")
	}
	runWrapperMode("update", forward)
}

// runUninstall implements `cenci uninstall`: shells out to the installed
// `cenci uninstall` wrapper.
func runUninstall(args []string) {
	fs := flag.NewFlagSet("uninstall", flag.ExitOnError)
	_ = fs.Parse(args)
	rejectExtra("cenci uninstall", fs.Args())
	runWrapperMode("uninstall", nil)
}

// runWrapperMode is the shared implementation behind
// runDoctor/runUpdate/runUninstall: it resolves the installer from the
// managed user path rather than accepting a same-named PATH shadow, then
// runs it with inherited stdio and propagates its exit code.
func runWrapperMode(mode string, args []string) {
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "cenci %s: resolve home directory: %v\n", mode, err)
		os.Exit(1)
	}
	path := filepath.Join(home, ".local", "bin", wrapperBinaryName)
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		fmt.Fprintf(os.Stderr, "cenci %s: managed installer %s is missing or not executable — re-run the cenci installer\n", mode, path)
		os.Exit(1)
	}

	cmdArgs := append([]string{mode}, args...)
	cmd := exec.Command(path, cmdArgs...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			os.Exit(exitErr.ExitCode())
		}
		fmt.Fprintf(os.Stderr, "cenci %s: %v\n", mode, err)
		os.Exit(1)
	}
}
