// Package configure detects a checkout's projects, stacks, commands and gates
// and validates its existing configuration, without running an agent (#1752,
// part of #1750).
//
// Detection is read-only and never executes anything: it opens the checkout
// with os.OpenRoot, walks it without following symlinks and reads a fixed set of
// manifests through a bounded, non-blocking, regular-file-only reader. It never
// fails open. Every place it could not look (a symlink, a FIFO, an unreadable
// or oversize file, a hostile name, a walk cap) becomes a Flag, so a result with
// no flags means nothing was skipped except the excluded directories
// (node_modules, vendor, dist, build, target, bin, obj, .worktrees, .git and
// every dot directory), which are deliberately skipped without a flag. Files are
// read by their actual names. Unrecognized casing of known manifests and
// unsupported project types are flagged without guessing a command. Manifest
// content never reaches the result: commands are fixed runner invocations
// (`pnpm test`, `make test`) or table defaults, and every other value is a fixed
// token or a checked path.
//
// The package imports only the standard library, and from syscall only
// O_NONBLOCK; TestConfigureSourcesDoNotExecute enforces both.
package configure

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"
)

// FlagKind is the closed set of reasons a detection is not a plain answer. Every
// switch over it needs an explicit default (go-gotchas rule 11).
type FlagKind string

const (
	// FlagUnresolved: the answer cannot be decided (a package.json with no
	// lockfile beside it or above it).
	FlagUnresolved FlagKind = "unresolved"
	// FlagConflict: two sources disagree (two lockfiles, two declared commands,
	// two stacks with no declared entry point).
	FlagConflict FlagKind = "conflict"
	// FlagUnsupported: a stack manifest cenci has no commands for.
	FlagUnsupported FlagKind = "unsupported"
	// FlagMalformed: a manifest that could not be parsed.
	FlagMalformed FlagKind = "malformed"
	// FlagTruncated: a read or the walk hit its cap, and the content past it was
	// discarded rather than parsed as a prefix.
	FlagTruncated FlagKind = "truncated"
	// FlagUnreadable: something was skipped, never read as "nothing there".
	FlagUnreadable FlagKind = "unreadable"
)

// Finding is one detected value with the path of the file that decided it. Value
// is a fixed token, a table command or a runner invocation, never manifest
// content.
type Finding struct {
	Value  string `json:"value"`
	Source string `json:"source"`
}

// Flag names where detection could not give a plain answer. Source is a
// relative, charset-checked path, "." for a whole directory, or the literal
// "<unprintable>" in place of a name that is not safe to print. It never carries
// a value or a raw name.
type Flag struct {
	Kind   FlagKind `json:"kind"`
	Source string   `json:"source"`
}

// Project is one directory that holds a stack manifest. Path is "." or a
// slash-separated relative path whose segments match segmentRE: the charset
// [A-Za-z0-9._-] with no leading dash.
type Project struct {
	Path      string    `json:"path"`
	Manifests []Finding `json:"manifests"`
	Stacks    []Finding `json:"stacks"`
	Signals   []Finding `json:"signals"`
	// PackageManager is set only when the lockfiles agree.
	PackageManager *Finding `json:"packageManager,omitempty"`
	Build          *Finding `json:"build,omitempty"`
	Test           *Finding `json:"test,omitempty"`
	Lint           *Finding `json:"lint,omitempty"`
	// Gate is the project's test command, with the same source.
	Gate *Finding `json:"gate,omitempty"`
	// Flags repeats the entries of Detection.Flags that concern this project.
	Flags []Flag `json:"flags"`
}

// Detection is the read-only result. Flags is the complete list of everything
// detection could not decide or look at; Project.Flags repeats the subset
// attributed to one project.
type Detection struct {
	Monorepo bool `json:"monorepo"`
	// Boundaries are workspace signals (pnpm-workspace.yaml, package.json
	// workspaces, go.work), recorded by presence and never parsed.
	Boundaries []Finding `json:"boundaries"`
	Projects   []Project `json:"projects"`
	Flags      []Flag    `json:"flags"`
}

// Gates returns the health gates to hand to setupdefaults: the root project's
// test command only, because setupdefaults reads top-level gate keys. Per-project
// gates stay on Project.Gate. The slice is never nil.
func (d Detection) Gates() []string {
	gates := make([]string, 0, 1)
	for _, p := range d.Projects {
		if p.Path == "." && p.Gate != nil {
			gates = append(gates, p.Gate.Value)
		}
	}
	return gates
}

// DindTrigger reports whether any project carries a Testcontainers or Docker SDK
// dependency. It is informational: it never enables nested Docker or any grant.
func (d Detection) DindTrigger() bool {
	for _, p := range d.Projects {
		for _, s := range p.Signals {
			if s.Value == signalTestcontainers || s.Value == signalDockerSDK {
				return true
			}
		}
	}
	return false
}

const (
	// maxManifestBytes caps every manifest read. A real manifest is a few KiB; the
	// cap only bounds a hostile or runaway file.
	maxManifestBytes = 1 << 20

	unprintable = "<unprintable>"

	signalTestcontainers = "testcontainers"
	signalDockerSDK      = "docker-sdk"

	boundaryPnpmWorkspace = "pnpm-workspace"
	boundaryWorkspaces    = "workspaces"
	boundaryGoWork        = "go-work"

	stackNode = "node"
)

// The walk is bounded: a deeper directory or a larger tree flags truncated
// instead of scanning without limit. They are variables only so a test can lower
// the entry cap; production code never assigns them.
var (
	maxWalkDepth   = 8
	maxWalkEntries = 20000
)

// segmentRE is the charset of every recorded entry name: letters, digits, dot,
// underscore and dash, with no leading dash (a name such as `-rf` reads as an
// option when a consumer passes the path as an argument).
var segmentRE = regexp.MustCompile(`^[A-Za-z0-9._][A-Za-z0-9._-]*$`)

// excludedDirs are dependency and build output directories. Excluding them is a
// decision, not a skip, so they are never flagged. Dot directories are excluded
// too.
var excludedDirs = map[string]bool{
	"node_modules": true, "vendor": true, "dist": true, "build": true,
	"target": true, "bin": true, "obj": true,
}

// lockfiles maps a lockfile name to its package manager.
var lockfiles = map[string]string{
	"pnpm-lock.yaml":    "pnpm",
	"yarn.lock":         "yarn",
	"package-lock.json": "npm",
}

// unsupportedManifests are stack manifests cenci recognizes but has no commands
// for; they are flagged, never guessed at.
var unsupportedManifests = []string{"build.gradle", "build.gradle.kts", "Gemfile", "pom.xml"}

var makefiles = []string{"Makefile", "makefile", "GNUmakefile"}

var otherManifests = []string{
	"Cargo.toml", "go.mod", "go.work", "package.json",
	"pnpm-workspace.yaml", "pyproject.toml", "requirements.txt",
}

// commandSet is one row of the Stack-to-CI table in
// flow/skills/configure/phases/runtime-ci-sandbox-questions.md. An empty string
// means the stack has no such command (Python has no build).
type commandSet struct{ lint, build, test string }

// stackDefaults is copied exactly from that table. The `node` stack has no row.
var stackDefaults = map[string]commandSet{
	"dotnet": {
		lint:  "dotnet format --verify-no-changes",
		build: "dotnet build --no-restore",
		test:  `dotnet test --no-build --collect:"XPlat Code Coverage"`,
	},
	"go": {
		lint:  "golangci-lint run ./...",
		build: "go build ./...",
		test:  "go test ./... -coverprofile=coverage.out",
	},
	"python": {
		lint: "ruff check .",
		test: "pytest --cov=. --cov-report=xml",
	},
	"rust": {
		lint:  "cargo clippy -- -D warnings",
		build: "cargo build",
		test:  "cargo test",
	},
	"angular": {
		lint:  "ng lint",
		build: "ng build --configuration production",
		test:  "ng test --watch=false --code-coverage",
	},
	"react": {
		lint:  "npx eslint .",
		build: "npm run build",
		test:  "npm test -- --coverage --watchAll=false",
	},
	"next": {
		lint:  "npx eslint .",
		build: "npm run build",
		test:  "npm test -- --coverage --watchAll=false",
	},
	"vue": {
		lint:  "npx eslint .",
		build: "npm run build",
		test:  "npm run test:unit -- --coverage",
	},
}

var (
	makeTargetRE = regexp.MustCompile(`^(build|test|lint)[ \t]*:([^=]|$)`)
	csprojRefRE  = regexp.MustCompile(`(?i)<PackageReference[^>]*\bInclude\s*=\s*"([^"]*)"`)
	// pyTestcontainersRE matches a `testcontainers` requirement line or quoted
	// dependency, and not a name that merely ends with it.
	pyTestcontainersRE = regexp.MustCompile(`(?im)(?:^|["'])testcontainers(?:\[|[<>=~! ;"'(]|\r?$)`)
)

// Detect inspects the checkout at dir. It returns an error only when the root
// itself cannot be opened; everything it could not look at is a Flag.
func Detect(dir string) (Detection, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return Detection{}, fmt.Errorf("configure: opening checkout: %w", err)
	}
	defer func() { _ = root.Close() }() // read-only: a close error cannot lose data

	w := &walker{root: root, dirs: map[string]map[string]bool{".": {}}}
	w.walk()
	return w.analyze(), nil
}

// walker holds one Detect run: the confined root, the regular files of every
// directory the walk entered, and the flags raised so far.
type walker struct {
	root    *os.Root
	dirs    map[string]map[string]bool
	flags   []Flag
	entries int
}

func (w *walker) flag(kind FlagKind, source string) {
	w.flags = append(w.flags, Flag{Kind: kind, Source: source})
}

func (w *walker) walk() {
	if err := fs.WalkDir(w.root.FS(), ".", w.visit); err != nil {
		// visit never returns an error; this only guards a changed contract.
		w.flag(FlagUnreadable, ".")
	}
}

// visit handles one entry. Every skip other than an excluded or dot directory is
// flagged. A path passed to flag has already passed the name checks, because the
// walk only enters directories whose names did.
func (w *walker) visit(p string, d fs.DirEntry, err error) error {
	if err != nil {
		w.flag(FlagUnreadable, p) // a directory whose ReadDir failed (or the root)
		return nil
	}
	if p == "." {
		return nil
	}
	w.entries++
	if w.entries > maxWalkEntries {
		w.flag(FlagTruncated, ".")
		return fs.SkipAll
	}

	name, parent, typ := d.Name(), path.Dir(p), d.Type()
	isDir, isLink := d.IsDir(), typ&fs.ModeSymlink != 0

	if (isDir || isLink) && (strings.HasPrefix(name, ".") || excludedDirs[name]) {
		if isDir {
			return fs.SkipDir
		}
		return nil
	}
	if !printableName(name) {
		w.flag(FlagUnreadable, joinSource(parent, unprintable))
		if isDir {
			return fs.SkipDir
		}
		return nil
	}

	switch {
	case isLink:
		// Never followed: it could point outside the checkout or at a directory.
		w.flag(FlagUnreadable, sourceFor(parent, name))
	case isDir:
		return w.enterDir(p, parent, name)
	case typ.IsRegular():
		if isManifestName(name) && !safeSegment(name) {
			// A file detection would consume, named outside the charset or like an
			// option (a project file such as `x$(id).csproj` or `-rf.csproj`): its
			// name would reach Manifest, Stack, command and Flag sources, so it is
			// withheld and never recorded.
			w.flag(FlagUnreadable, joinSource(parent, unprintable))
			return nil
		}
		if files := w.dirs[parent]; files != nil {
			files[name] = true
		} else {
			// Unreachable: the walk records a directory before it lists it. Flagged
			// rather than dropped so a changed walk order can never skip silently.
			w.flag(FlagUnreadable, sourceFor(parent, name))
		}
	default:
		// A FIFO, socket or device. Only one named like a file we read matters.
		if isManifestName(name) {
			w.flag(FlagUnreadable, sourceFor(parent, name))
		}
	}
	return nil
}

func (w *walker) enterDir(p, parent, name string) error {
	if !safeSegment(name) {
		w.flag(FlagUnreadable, joinSource(parent, unprintable))
		return fs.SkipDir
	}
	if strings.Count(p, "/")+1 > maxWalkDepth {
		w.flag(FlagTruncated, p)
		return fs.SkipDir
	}
	if isManifestName(name) {
		w.flag(FlagUnreadable, p) // a directory where a manifest should be a file
	}
	w.dirs[p] = map[string]bool{}
	return nil
}

func printableName(name string) bool {
	if !utf8.ValidString(name) {
		return false
	}
	for _, r := range name {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// safeSegment reports whether a directory, file or other entry name may be printed
// and recorded: the segmentRE charset, never "." or "..", and no leading dash, so a
// consumer that passes a recorded path as an argument never sees an option.
func safeSegment(name string) bool {
	return name != "." && name != ".." && segmentRE.MatchString(name)
}

func joinSource(parent, name string) string {
	if parent == "." {
		return name
	}
	return parent + "/" + name
}

// sourceFor names an entry in a flag: its real path when the name is charset-safe,
// else the parent with the name withheld.
func sourceFor(parent, name string) string {
	if safeSegment(name) {
		return joinSource(parent, name)
	}
	return joinSource(parent, unprintable)
}

func isManifestName(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".csproj", ".fsproj", ".vbproj":
		return true
	}
	for lock := range lockfiles {
		if strings.EqualFold(name, lock) {
			return true
		}
	}
	for _, names := range [][]string{makefiles, otherManifests, unsupportedManifests} {
		for _, known := range names {
			if strings.EqualFold(name, known) {
				return true
			}
		}
	}
	return false
}

// analyze turns the walked directories into projects, boundaries and flags.
func (w *walker) analyze() Detection {
	det := Detection{
		Boundaries: make([]Finding, 0),
		Projects:   make([]Project, 0),
	}
	paths := make([]string, 0, len(w.dirs))
	for p := range w.dirs {
		paths = append(paths, p)
	}
	slices.SortFunc(paths, func(a, b string) int {
		switch {
		case a == b:
			return 0
		case a == ".":
			return -1
		case b == ".":
			return 1
		default:
			return strings.Compare(a, b)
		}
	})
	for _, p := range paths {
		w.analyzeDir(&det, p)
	}
	det.Flags = normalizeFlags(w.flags)
	det.Monorepo = len(det.Projects) > 1 || len(det.Boundaries) > 0
	return det
}

// dirScan is the in-progress analysis of one directory.
type dirScan struct {
	w       *walker
	dir     string
	flags   []Flag
	project Project
	// stacks lists the distinct stack tokens in discovery order.
	stacks     []string
	pkg        *packageInfo
	pkgSource  string
	makeTarget map[string]bool
	makeSource string
}

func (s *dirScan) flag(kind FlagKind, source string) {
	s.flags = append(s.flags, Flag{Kind: kind, Source: source})
}

func (s *dirScan) file(name string) string { return joinSource(s.dir, name) }

// read reads one manifest through the bounded reader, flagging a failure.
func (s *dirScan) read(name string) ([]byte, bool) {
	data, status := readBounded(s.w.root, s.file(name), maxManifestBytes)
	if status == readOK {
		return data, true
	}
	s.flag(status.flagKind(), s.file(name))
	return nil, false
}

func (s *dirScan) addStack(token, source string) {
	if !slices.Contains(s.stacks, token) {
		s.stacks = append(s.stacks, token)
		s.project.Stacks = append(s.project.Stacks, Finding{Value: token, Source: source})
	}
}

func (s *dirScan) addSignal(value, source string) {
	f := Finding{Value: value, Source: source}
	if !slices.Contains(s.project.Signals, f) {
		s.project.Signals = append(s.project.Signals, f)
	}
}

func (s *dirScan) addManifest(name string) {
	s.project.Manifests = append(s.project.Manifests, Finding{Value: name, Source: s.file(name)})
}

func (w *walker) analyzeDir(det *Detection, dir string) {
	files := w.dirs[dir]
	s := &dirScan{
		w: w, dir: dir,
		project: Project{
			Path:      dir,
			Manifests: make([]Finding, 0),
			Stacks:    make([]Finding, 0),
			Signals:   make([]Finding, 0),
		},
	}

	if files["pnpm-workspace.yaml"] {
		det.Boundaries = append(det.Boundaries, Finding{Value: boundaryPnpmWorkspace, Source: s.file("pnpm-workspace.yaml")})
	}
	if files["go.work"] {
		det.Boundaries = append(det.Boundaries, Finding{Value: boundaryGoWork, Source: s.file("go.work")})
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	var makeNames []string
	for _, name := range names {
		switch {
		case name == "go.mod":
			s.scanGoMod()
		case name == "package.json":
			s.scanPackageJSON(det)
		case name == "Cargo.toml":
			s.addManifest(name)
			s.addStack("rust", s.file(name))
		case name == "pyproject.toml" || name == "requirements.txt":
			s.scanPython(name)
		case strings.HasSuffix(name, ".csproj"):
			s.scanCsproj(name)
		case slices.Contains(makefiles, name):
			makeNames = append(makeNames, name)
		case isManifestName(name) && lockfiles[name] == "" && !slices.Contains(otherManifests, name):
			// A differently cased file may not be usable by the tool on another
			// filesystem. Report its spelling without inferring a stack from it.
			s.flag(FlagUnsupported, s.file(name))
		}
	}

	if len(s.stacks) == 0 {
		w.flags = append(w.flags, s.flags...)
		return
	}
	s.resolveCommands(makeNames)

	s.project.Flags = normalizeFlags(s.flags)
	det.Projects = append(det.Projects, s.project)
	w.flags = append(w.flags, s.flags...)
}

func (s *dirScan) scanGoMod() {
	data, ok := s.read("go.mod")
	if !ok {
		return
	}
	s.addManifest("go.mod")
	s.addStack("go", s.file("go.mod"))
	if strings.Contains(string(data), "github.com/testcontainers/testcontainers-go") {
		s.addSignal(signalTestcontainers, s.file("go.mod"))
	}
}

func (s *dirScan) scanPython(name string) {
	data, ok := s.read(name)
	if !ok {
		return
	}
	s.addManifest(name)
	s.addStack("python", s.file(name))
	if pyTestcontainersRE.Match(data) {
		s.addSignal(signalTestcontainers, s.file(name))
	}
}

func (s *dirScan) scanCsproj(name string) {
	data, ok := s.read(name)
	if !ok {
		return
	}
	s.addManifest(name)
	s.addStack("dotnet", s.file(name))
	for _, m := range csprojRefRE.FindAllSubmatch(data, -1) {
		switch ref := string(m[1]); {
		case strings.HasPrefix(ref, "Testcontainers"):
			s.addSignal(signalTestcontainers, s.file(name))
		case ref == "Docker.DotNet":
			s.addSignal(signalDockerSDK, s.file(name))
		default:
		}
	}
}

// packageInfo is the part of a package.json detection reads: dependency names,
// the names of scripts (each a non-empty string) and whether workspaces is
// present. Script bodies are never kept.
type packageInfo struct {
	deps       map[string]bool
	devDeps    map[string]bool
	scripts    map[string]bool
	workspaces bool
}

// parsePackageJSON decodes one JSON object through map[string]json.RawMessage so
// keys match exactly (go-gotchas rule 15). ok is false for anything that is not a
// single JSON object, whose dependency or script blocks are not objects, or whose
// scripts include an entry that is not a non-empty string.
func parsePackageJSON(data []byte) (packageInfo, bool) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil || top == nil {
		return packageInfo{}, false
	}
	object := func(key string) (map[string]json.RawMessage, bool) {
		raw, present := top[key]
		if !present {
			return nil, true
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, false
		}
		return m, true
	}
	keys := func(m map[string]json.RawMessage) map[string]bool {
		out := make(map[string]bool, len(m))
		for k := range m {
			out[k] = true
		}
		return out
	}
	deps, ok := object("dependencies")
	if !ok {
		return packageInfo{}, false
	}
	devDeps, ok := object("devDependencies")
	if !ok {
		return packageInfo{}, false
	}
	scripts, ok := object("scripts")
	if !ok {
		return packageInfo{}, false
	}
	info := packageInfo{deps: keys(deps), devDeps: keys(devDeps), scripts: map[string]bool{}}
	for name, raw := range scripts {
		var body string
		if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &body) != nil || body == "" {
			// A script that is not a non-empty string is a malformed manifest, never
			// a silently absent entry point.
			return packageInfo{}, false
		}
		info.scripts[name] = true
	}
	if raw, present := top["workspaces"]; present && strings.TrimSpace(string(raw)) != "null" {
		info.workspaces = true
	}
	return info, true
}

func (i packageInfo) hasDep(name string) bool { return i.deps[name] || i.devDeps[name] }

func (s *dirScan) scanPackageJSON(det *Detection) {
	data, ok := s.read("package.json")
	if !ok {
		return
	}
	info, ok := parsePackageJSON(data)
	if !ok {
		s.flag(FlagMalformed, s.file("package.json"))
		return
	}
	src := s.file("package.json")
	s.pkg, s.pkgSource = &info, src
	s.addManifest("package.json")

	framework := stackNode
	for _, f := range []struct{ dep, stack string }{
		{"@angular/core", "angular"}, {"next", "next"}, {"react", "react"}, {"vue", "vue"},
	} {
		if info.hasDep(f.dep) {
			framework = f.stack
			break
		}
	}
	s.addStack(framework, src)

	if info.hasDep("typescript") {
		s.addSignal("typescript", src)
	}
	if info.devDeps["@playwright/test"] {
		s.addSignal("@playwright/test", src)
	}
	for _, deps := range []map[string]bool{info.deps, info.devDeps} {
		for name := range deps {
			if name == "testcontainers" || strings.HasPrefix(name, "@testcontainers/") {
				s.addSignal(signalTestcontainers, src)
			}
			if name == "dockerode" {
				s.addSignal(signalDockerSDK, src)
			}
		}
	}
	if info.workspaces {
		det.Boundaries = append(det.Boundaries, Finding{Value: boundaryWorkspaces, Source: src})
	}
}

func (s *dirScan) scanMakefile(name string) {
	data, ok := s.read(name)
	if !ok {
		return
	}
	s.makeTarget, s.makeSource = map[string]bool{}, s.file(name)
	for line := range strings.SplitSeq(string(data), "\n") {
		if m := makeTargetRE.FindStringSubmatch(strings.TrimSuffix(line, "\r")); m != nil {
			s.makeTarget[m[1]] = true
		}
	}
}

// resolveCommands picks the package manager and each of build, test and lint.
// A declared entry point (a package.json script or a Makefile target) beats the
// stack default; two declared sources, or two stacks with nothing declared, are a
// conflict and propose nothing.
func (s *dirScan) resolveCommands(makeNames []string) {
	nodeAllowed := s.pkg != nil
	pm := ""
	if s.pkg != nil {
		pm, nodeAllowed = s.resolvePackageManager()
	}

	if len(makeNames) > 1 {
		// The make implementation determines which file wins. Do not propose
		// a gate from a file that may not be used.
		s.flag(FlagConflict, s.dir)
		return
	}
	if len(makeNames) == 1 {
		s.scanMakefile(makeNames[0])
	}

	conflict := false
	pick := func(command string) *Finding {
		var declared []Finding
		if nodeAllowed && s.pkg.scripts[command] {
			declared = append(declared, Finding{Value: nodeCommand(pm, command), Source: s.pkgSource})
		}
		if s.makeTarget[command] {
			declared = append(declared, Finding{Value: "make " + command, Source: s.makeSource})
		}
		switch {
		case len(declared) > 1:
			conflict = true
			return nil
		case len(declared) == 1:
			return &declared[0]
		case len(s.stacks) > 1:
			conflict = true
			return nil
		case s.pkg != nil && !nodeAllowed:
			return nil
		default:
			def := stackDefaults[s.stacks[0]]
			value := map[string]string{"build": def.build, "test": def.test, "lint": def.lint}[command]
			if value == "" {
				return nil
			}
			return &Finding{Value: value, Source: s.project.Stacks[0].Source}
		}
	}
	s.project.Build = pick("build")
	s.project.Test = pick("test")
	s.project.Lint = pick("lint")
	if conflict {
		s.flag(FlagConflict, s.dir)
	}
	if s.project.Test != nil {
		gate := *s.project.Test
		s.project.Gate = &gate
	}
}

func nodeCommand(pm, command string) string {
	if command == "test" {
		return pm + " test"
	}
	return pm + " run " + command
}

// resolvePackageManager finds the nearest lockfile in the project directory or an
// ancestor. ok is false, with a flag raised, when none exists or the nearest
// directory holds lockfiles of two managers.
func (s *dirScan) resolvePackageManager() (string, bool) {
	for cur := s.dir; ; cur = path.Dir(cur) {
		var found []string
		for name := range lockfiles {
			if s.w.dirs[cur][name] {
				found = append(found, name)
			}
		}
		slices.Sort(found)
		switch len(found) {
		case 0:
		case 1:
			pm := lockfiles[found[0]]
			src := joinSource(cur, found[0])
			s.project.PackageManager = &Finding{Value: pm, Source: src}
			s.addSignal(pm, src)
			return pm, true
		default:
			s.flag(FlagConflict, cur)
			return "", false
		}
		if cur == "." {
			s.flag(FlagUnresolved, s.pkgSource)
			return "", false
		}
	}
}

// normalizeFlags returns a sorted, de-duplicated, non-nil copy.
func normalizeFlags(in []Flag) []Flag {
	out := make([]Flag, 0, len(in))
	out = append(out, in...)
	slices.SortFunc(out, func(a, b Flag) int {
		if c := strings.Compare(a.Source, b.Source); c != 0 {
			return c
		}
		return strings.Compare(string(a.Kind), string(b.Kind))
	})
	return slices.Compact(out)
}

// readStatus classifies one bounded read. The zero value is the failure, so a
// forgotten assignment can never read as success.
type readStatus int

const (
	// readUnreadable is any failure that is not one of the cases below: a symlink,
	// a non-regular file, a permission error, a read error.
	readUnreadable readStatus = iota
	// readOK: the data is a complete regular file of at most the limit.
	readOK
	// readAbsent: Lstat reported ENOENT for the path or one of its parents, and
	// nothing exists there. It is the only "not there" answer: a dangling symlink
	// is readUnreadable.
	readAbsent
	// readTooLarge: more than the limit; the content is discarded, not parsed as
	// a prefix.
	readTooLarge
)

// flagKind maps a failed read to its flag. Anything that is not an oversize
// read, including a file that vanished after it was listed, is unreadable.
func (s readStatus) flagKind() FlagKind {
	switch s {
	case readTooLarge:
		return FlagTruncated
	default:
		return FlagUnreadable
	}
}

// readBounded reads rel, a slash-separated path relative to root, only when it is
// a regular file of at most limit bytes, and is the package's one file reader:
// config.go reuses it. It never follows a symlink: every parent directory and
// the file itself must be Lstat-confirmed non-symlinks (os.Root confines an
// escape but follows a symlink that stays inside the root, go-gotchas #1306). The
// open is non-blocking so a FIFO cannot hang it, the type is re-checked on the
// open handle and matched to the Lstat result (no stat/open race), and the read
// is capped at limit+1 bytes. The data is returned only with readOK, and no
// error text or path is returned, so a caller cannot leak either into a result.
func readBounded(root *os.Root, rel string, limit int64) ([]byte, readStatus) {
	if rel == "." || !fs.ValidPath(rel) {
		return nil, readUnreadable
	}
	parts := strings.Split(rel, "/")
	for i := 1; i < len(parts); i++ {
		info, err := root.Lstat(strings.Join(parts[:i], "/"))
		if err != nil {
			return nil, lstatStatus(err)
		}
		if !info.IsDir() {
			return nil, readUnreadable
		}
	}
	lstat, err := root.Lstat(rel)
	if err != nil {
		return nil, lstatStatus(err)
	}
	if !lstat.Mode().IsRegular() {
		return nil, readUnreadable
	}
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, readUnreadable
	}
	defer func() { _ = f.Close() }() // read-only handle: a close error cannot lose data

	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(lstat, info) {
		return nil, readUnreadable
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, readUnreadable
	}
	if int64(len(data)) > limit {
		return nil, readTooLarge
	}
	return data, readOK
}

func lstatStatus(err error) readStatus {
	if errors.Is(err, fs.ErrNotExist) {
		return readAbsent
	}
	return readUnreadable
}
