package herdr

// The Herdr Core readiness probe (#1745): one read-only verdict on whether Core on
// this host can take automated work. It never starts Core, never runs tmux, never
// contacts a socket owned by another account, and nothing herdr-core or Core
// prints reaches its result but a numeric version.

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// TestedCoreVersion is the herdr-core release cenci is tested against. An older
// one holds automated work; a newer one is allowed with a warning.
const TestedCoreVersion = "0.1.23"

// CoreState is the closed set of readiness states. The zero value is
// CoreUnavailable, so a result nothing set fails closed.
type CoreState int

const (
	// CoreUnavailable: no usable Core: not installed, not running, not answering
	// or owned by another account.
	CoreUnavailable CoreState = iota
	// CoreUnverified: Core answers, but not at the tested version.
	CoreUnverified
	// CoreReady: Core answers at the tested version.
	CoreReady
)

// String returns the fixed state name; any value outside the set reads as
// "unavailable".
func (s CoreState) String() string {
	switch s {
	case CoreUnverified:
		return "unverified"
	case CoreReady:
		return "ready"
	}
	return "unavailable"
}

// CoreReadiness is what CheckCore established. The zero value is unavailable and
// holds.
type CoreReadiness struct {
	State CoreState
	// Allows is false while the finding holds automated work. True grants nothing
	// by itself: it only means Core is not what holds.
	Allows bool
	// Reason is fixed, path-free text plus at most a numeric version.
	Reason string
	// Next is the fixed action the operator takes.
	Next string
}

const (
	nextInstallCore = "install Herdr Core"
	nextServerStart = "herdr-core server start"
	nextServerState = "herdr-core server status"
	nextOwnAccount  = "run cenci as the account that owns Herdr Core"
	nextUpdateCore  = "herdr-core update --version " + TestedCoreVersion
	nextNothing     = "no action needed"
)

var (
	// versionLine is the first line of `herdr-core --version`: one program name and
	// three dot-separated numbers, nothing else.
	versionLine = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._-]* ([0-9]{1,9}\.[0-9]{1,9}\.[0-9]{1,9})$`)
	// bareVersion is the `version` of a hello reply.
	bareVersion = regexp.MustCompile(`^[0-9]{1,9}\.[0-9]{1,9}\.[0-9]{1,9}$`)
)

// coreOptions is the socket to judge (empty means Endpoint) and what a test
// replaces: the account that must own the socket and the two time bounds.
type coreOptions struct {
	socket         string
	uid            uint32
	socketTimeout  time.Duration
	versionTimeout time.Duration
}

func defaultCoreOptions() coreOptions {
	return coreOptions{uid: uint32(os.Getuid()), socketTimeout: defaults().timeout, versionTimeout: ProbeTimeout}
}

// CheckCore probes the Herdr Core of this environment (Endpoint): the installed
// binary, the socket, its hello and then both versions, the older of which
// decides. The first finding wins, so an unavailable Core is reported ahead of
// its version. It is read-only: it speaks to the socket directly, because an
// ordinary herdr-core client connection starts a stopped Core.
func CheckCore(ctx context.Context) CoreReadiness { return checkCore(ctx, defaultCoreOptions()) }

// CheckCoreAt is CheckCore for the Core at socket, which is the only one it
// contacts. An empty socket means Endpoint; any other socket that is not a clean
// absolute path is unusable and nothing is contacted.
func CheckCoreAt(ctx context.Context, socket string) CoreReadiness {
	opts := defaultCoreOptions()
	opts.socket = socket
	return checkCore(ctx, opts)
}

func checkCore(ctx context.Context, opts coreOptions) CoreReadiness {
	binary, err := exec.LookPath("herdr-core")
	if err != nil {
		return unavailable("Herdr Core is not installed", nextInstallCore)
	}
	path := opts.socket
	switch {
	case path == "":
		path = Endpoint()
	case TerminalScope(path) == "":
		path = "" // classifies as unusable
	}
	switch classifySocket(path, opts.uid) {
	case socketForeign:
		return unavailable("the Herdr Core socket belongs to another account", nextOwnAccount)
	case socketMissing:
		return notRunning()
	case socketUnusable:
		return unavailable("the Herdr Core socket address or path is unusable", nextServerState)
	}
	conn, _, absent := dialHello(ctx, path, opts.socketTimeout)
	if absent {
		return notRunning()
	}
	if conn == nil {
		return unavailable("Herdr Core did not answer", nextServerState)
	}
	running := conn.version
	conn.close()
	return judgeVersions(installedVersion(ctx, binary, opts.versionTimeout), running)
}

func unavailable(reason, next string) CoreReadiness {
	return CoreReadiness{State: CoreUnavailable, Reason: reason, Next: next}
}

func notRunning() CoreReadiness {
	return unavailable("no Herdr Core is running", nextServerStart)
}

// judgeVersions compares the older of the installed version ("" when it could not
// be read) and the raw hello version with TestedCoreVersion.
func judgeVersions(installed string, rawRunning json.RawMessage) CoreReadiness {
	var running string
	if installed == "" || json.Unmarshal(rawRunning, &running) != nil || !bareVersion.MatchString(running) {
		return CoreReadiness{State: CoreUnverified, Reason: "the Herdr Core version cannot be read", Next: nextUpdateCore}
	}
	older := installed
	if compareVersions(running, older) < 0 {
		older = running
	}
	switch cmp := compareVersions(older, TestedCoreVersion); {
	case cmp < 0:
		return CoreReadiness{State: CoreUnverified, Next: nextUpdateCore,
			Reason: "Herdr Core " + older + " is older than the tested " + TestedCoreVersion}
	case cmp > 0:
		return CoreReadiness{State: CoreUnverified, Allows: true, Next: nextNothing,
			Reason: "Herdr Core " + older + " is newer than the tested " + TestedCoreVersion}
	}
	return CoreReadiness{State: CoreReady, Allows: true, Next: nextNothing,
		Reason: "Herdr Core " + older + " is the tested version"}
}

// compareVersions orders two versions that already matched bareVersion, number by
// number, so 0.1.9 is older than 0.1.23.
func compareVersions(a, b string) int {
	numbers := func(v string) []int {
		var out []int
		for _, part := range strings.Split(v, ".") {
			n, _ := strconv.Atoi(part) // at most nine digits: cannot fail
			out = append(out, n)
		}
		return out
	}
	return slices.Compare(numbers(a), numbers(b))
}

// installedVersion runs `herdr-core --version` under timeout and returns "" for
// anything but a clean, bounded, parseable reply.
func installedVersion(ctx context.Context, binary string, timeout time.Duration) string {
	out, err := runBounded(ctx, timeout, nil, binary, "--version")
	if err != nil {
		return ""
	}
	version, _ := ParseCoreVersion(out)
	return version
}

// ParseCoreVersion reads the version from `herdr-core --version` output: the
// first line must be one program name followed by three dot-separated numbers of
// at most nine digits. A pre-release, a build suffix or any other text is not a
// version.
func ParseCoreVersion(out []byte) (version string, ok bool) {
	line, _, _ := bytes.Cut(out, []byte("\n"))
	match := versionLine.FindSubmatch(line)
	if match == nil {
		return "", false
	}
	return string(match[1]), true
}
