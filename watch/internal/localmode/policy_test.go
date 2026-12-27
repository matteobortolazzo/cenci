package localmode

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/config"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/setupdefaults"
)

func writeFleet(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

// Content the dispatch loader tolerates and that says nothing about the repo
// being asked about must read as legacy, exactly as a clean config does.
func TestLoadToleratesContentThatDoesNotConcernTheRepo(t *testing.T) {
	for name, body := range map[string]string{
		"top-level null":         `null`,
		"no dispatch block":      `{"automerge":{"enabled":true}}`,
		"dispatch null":          `{"dispatch":null}`,
		"repos missing":          `{"dispatch":{}}`,
		"repos null":             `{"dispatch":{"repos":null}}`,
		"repos empty":            `{"dispatch":{"repos":[]}}`,
		"null entry":             `{"dispatch":{"repos":[null]}}`,
		"blank repo entry":       `{"dispatch":{"repos":[{"repo":"","dir":"/x"},{"repo":"o/other","mode":"pr-only"}]}}`,
		"whitespace repo entry":  `{"dispatch":{"repos":[{"repo":"  ","mode":"off"}]}}`,
		"bad entry for another":  `{"dispatch":{"repos":[{"repo":"o/other","mode":"bogus"}]}}`,
		"duplicate for another":  `{"dispatch":{"repos":[{"repo":"o/other"},{"repo":"O/Other"}]}}`,
		"entry without repo key": `{"dispatch":{"repos":[{"dir":"/x"}]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			index, err := Load(writeFleet(t, body))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if got := index.For("o/r"); got != (Policy{Mode: Legacy}) {
				t.Fatalf("o/r = %+v, want legacy", got)
			}
			if got := Read(writeFleet(t, body), "o/r"); got.WorkHold() != "" || got.MergeHold() != "" {
				t.Fatalf("Read o/r = %+v, held %q", got, got.MergeHold())
			}
		})
	}
}

// Narrowing must not drop an explicit entry: the blank entries around it are
// skipped, the repo's own mode and every other repo's entry still apply.
func TestLoadKeepsExplicitEntriesBesideBlankOnes(t *testing.T) {
	path := writeFleet(t, `{"dispatch":{"repos":[{"repo":"","dir":"/x"},{"repo":"o/r","mode":"pr-only"},null,{"repo":"o/other","mode":"bogus"},{"repo":"o/off","mode":"off"}]}}`)
	index, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := index.For("O/R"); got.Mode != PROnly || got.MergeHold() != "local mode: pr-only" {
		t.Errorf("o/r = %+v", got)
	}
	if got := index.For("o/off"); got.WorkHold() != "local mode off" {
		t.Errorf("o/off = %+v", got)
	}
	if got := index.For("o/other"); !strings.Contains(got.WorkHold(), `invalid local mode "bogus"`) {
		t.Errorf("o/other = %+v", got)
	}
}

// A bad entry for the repo itself still holds it.
func TestLoadHoldsTheRepoWithAnInvalidOwnEntry(t *testing.T) {
	index, err := Load(writeFleet(t, `{"dispatch":{"repos":[{"repo":"o/r","mode":"bogus"}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := index.For("o/r"); !strings.Contains(got.WorkHold(), `invalid local mode "bogus"`) {
		t.Fatalf("o/r = %+v", got)
	}
}

// A file whose structure cannot be attributed (the dispatch loader refuses it
// too) leaves this repo's mode unknowable: Read fails closed and names the
// specific cause, one distinct marker per failure class.
func TestReadFailsClosedWithASpecificReasonWhenTheFileCannotBeRead(t *testing.T) {
	oversize := writeFleet(t, `{"pad":"`+strings.Repeat("x", config.MaxFleetBytes)+`"}`)
	dir := t.TempDir()
	for name, tc := range map[string]struct{ path, cause string }{
		"missing path":    {"", "unresolved fleet config path"},
		"invalid JSON":    {writeFleet(t, `{`), "not valid JSON"},
		"top-level array": {writeFleet(t, `[]`), "not valid JSON"},
		"oversize":        {oversize, "over the size bound"},
		"directory":       {dir, "not a regular file"},
		"dispatch string": {writeFleet(t, `{"dispatch":"x"}`), "dispatch is not an object"},
		"repos string":    {writeFleet(t, `{"dispatch":{"repos":"x"}}`), "dispatch.repos is not an array"},
		"entry string":    {writeFleet(t, `{"dispatch":{"repos":["x"]}}`), "dispatch.repos is not an array"},
		"repo not string": {writeFleet(t, `{"dispatch":{"repos":[{"repo":5}]}}`), "dispatch.repos is not an array"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(tc.path); err == nil {
				t.Fatal("Load accepted an unreadable config")
			}
			got := Read(tc.path, "o/r")
			if got.Mode != Off || !strings.HasPrefix(got.Invalid, "local mode config unreadable: ") || !strings.Contains(got.Invalid, tc.cause) {
				t.Fatalf("Read = %+v, want an unreadable reason containing %q", got, tc.cause)
			}
			if got.WorkHold() == "" || got.MergeHold() == "" {
				t.Fatalf("an unreadable config must hold work and merge: %+v", got)
			}
		})
	}
}

// No config file at all is the supported legacy profile.
func TestReadMissingConfigIsLegacy(t *testing.T) {
	got := Read(filepath.Join(t.TempDir(), "absent.json"), "o/r")
	if got != (Policy{Mode: Legacy}) {
		t.Fatalf("Read = %+v", got)
	}
}

// ReadSession (#1711) is the lenient read of repos[].session the detached
// supervisor uses to find the enrolled tmux session. Anything it cannot say for
// certain is "", which means "no enrolled session", never a guess.
func TestReadSession(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		repo string
		want string
	}{
		"present":                    {`{"dispatch":{"repos":[{"repo":"o/r","session":"main"}]}}`, "o/r", "main"},
		"trimmed":                    {`{"dispatch":{"repos":[{"repo":"o/r","session":"  main \t"}]}}`, "o/r", "main"},
		"repo matched ignoring case": {`{"dispatch":{"repos":[{"repo":"O/R","session":"main"}]}}`, "o/r", "main"},
		"beside other repos":         {`{"dispatch":{"repos":[{"repo":"o/other","session":"x"},{"repo":"o/r","session":"main"},{"repo":"","session":"y"},null]}}`, "o/r", "main"},
		"absent field":               {`{"dispatch":{"repos":[{"repo":"o/r","mode":"pr-only"}]}}`, "o/r", ""},
		"blank session":              {`{"dispatch":{"repos":[{"repo":"o/r","session":"   "}]}}`, "o/r", ""},
		"repo not listed":            {`{"dispatch":{"repos":[{"repo":"o/other","session":"x"}]}}`, "o/r", ""},
		"duplicate entry":            {`{"dispatch":{"repos":[{"repo":"o/r","session":"a"},{"repo":"O/R","session":"b"}]}}`, "o/r", ""},
		"duplicate with one blank":   {`{"dispatch":{"repos":[{"repo":"o/r","session":"a"},{"repo":"o/r"}]}}`, "o/r", ""},
		"session null":               {`{"dispatch":{"repos":[{"repo":"o/r","session":null}]}}`, "o/r", ""},
		"session number":             {`{"dispatch":{"repos":[{"repo":"o/r","session":5}]}}`, "o/r", ""},
		"session object":             {`{"dispatch":{"repos":[{"repo":"o/r","session":{"a":1}}]}}`, "o/r", ""},
		"no dispatch block":          {`{"automerge":{"enabled":true}}`, "o/r", ""},
		"repos null":                 {`{"dispatch":{"repos":null}}`, "o/r", ""},
		"repos not an array":         {`{"dispatch":{"repos":"x"}}`, "o/r", ""},
		"invalid JSON":               {`{`, "o/r", ""},
		"top-level null":             {`null`, "o/r", ""},
	} {
		t.Run(name, func(t *testing.T) {
			if got := ReadSession(writeFleet(t, tc.body), tc.repo); got != tc.want {
				t.Fatalf("ReadSession = %q, want %q", got, tc.want)
			}
		})
	}
}

// An unresolved, missing or unreadable file names no enrolled session either.
func TestReadSessionUnreadableFileIsEmpty(t *testing.T) {
	for name, path := range map[string]string{
		"unresolved path": "",
		"missing file":    filepath.Join(t.TempDir(), "absent.json"),
		"directory":       t.TempDir(),
	} {
		t.Run(name, func(t *testing.T) {
			if got := ReadSession(path, "o/r"); got != "" {
				t.Fatalf("ReadSession = %q, want empty", got)
			}
		})
	}
}

// ReadDir (#1938) is the lenient read of repos[].dir the babysit recovery scan uses
// to find the enrolled checkout. It shares ReadSession's one-entry rule: anything it
// cannot say for certain is "", and only an absolute path counts.
func TestReadDir(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		repo string
		want string
	}{
		"present absolute":           {`{"dispatch":{"repos":[{"repo":"o/r","dir":"/work/o-r"}]}}`, "o/r", "/work/o-r"},
		"trimmed":                    {`{"dispatch":{"repos":[{"repo":"o/r","dir":"  /work/o-r \t"}]}}`, "o/r", "/work/o-r"},
		"repo matched ignoring case": {`{"dispatch":{"repos":[{"repo":"O/R","dir":"/work/o-r"}]}}`, "o/r", "/work/o-r"},
		"beside other repos":         {`{"dispatch":{"repos":[{"repo":"o/other","dir":"/work/x"},{"repo":"o/r","dir":"/work/o-r"},{"repo":"","dir":"/work/y"},null]}}`, "o/r", "/work/o-r"},
		"relative dir":               {`{"dispatch":{"repos":[{"repo":"o/r","dir":"work/o-r"}]}}`, "o/r", ""},
		"absent field":               {`{"dispatch":{"repos":[{"repo":"o/r","mode":"pr-only"}]}}`, "o/r", ""},
		"blank dir":                  {`{"dispatch":{"repos":[{"repo":"o/r","dir":"   "}]}}`, "o/r", ""},
		"repo not listed":            {`{"dispatch":{"repos":[{"repo":"o/other","dir":"/work/x"}]}}`, "o/r", ""},
		"duplicate entry":            {`{"dispatch":{"repos":[{"repo":"o/r","dir":"/work/a"},{"repo":"O/R","dir":"/work/b"}]}}`, "o/r", ""},
		"duplicate with one blank":   {`{"dispatch":{"repos":[{"repo":"o/r","dir":"/work/a"},{"repo":"o/r"}]}}`, "o/r", ""},
		"dir null":                   {`{"dispatch":{"repos":[{"repo":"o/r","dir":null}]}}`, "o/r", ""},
		"dir number":                 {`{"dispatch":{"repos":[{"repo":"o/r","dir":5}]}}`, "o/r", ""},
		"dir object":                 {`{"dispatch":{"repos":[{"repo":"o/r","dir":{"a":1}}]}}`, "o/r", ""},
		"no dispatch block":          {`{"automerge":{"enabled":true}}`, "o/r", ""},
		"repos null":                 {`{"dispatch":{"repos":null}}`, "o/r", ""},
		"repos not an array":         {`{"dispatch":{"repos":"x"}}`, "o/r", ""},
		"invalid JSON":               {`{`, "o/r", ""},
		"top-level null":             {`null`, "o/r", ""},
	} {
		t.Run(name, func(t *testing.T) {
			if got := ReadDir(writeFleet(t, tc.body), tc.repo); got != tc.want {
				t.Fatalf("ReadDir = %q, want %q", got, tc.want)
			}
		})
	}
}

// An unresolved, missing or unreadable file names no enrolled directory either.
func TestReadDirUnreadableFileIsEmpty(t *testing.T) {
	for name, path := range map[string]string{
		"unresolved path": "",
		"missing file":    filepath.Join(t.TempDir(), "absent.json"),
		"directory":       t.TempDir(),
	} {
		t.Run(name, func(t *testing.T) {
			if got := ReadDir(path, "o/r"); got != "" {
				t.Fatalf("ReadDir = %q, want empty", got)
			}
		})
	}
}

// placeTree builds real directories under one symlink-free root.
func placeTree(t *testing.T, names ...string) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if err := os.MkdirAll(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func link(t *testing.T, target, name string) {
	t.Helper()
	if err := os.Symlink(target, name); err != nil {
		t.Fatal(err)
	}
}

// enrolled writes a fleet config enrolling each "repo", "dir" pair.
func enrolled(t *testing.T, repoDirs ...string) string {
	t.Helper()
	var repos []map[string]string
	for i := 0; i+1 < len(repoDirs); i += 2 {
		repos = append(repos, map[string]string{"repo": repoDirs[i], "dir": repoDirs[i+1]})
	}
	body, err := json.Marshal(map[string]any{"dispatch": map[string]any{"repos": repos}})
	if err != nil {
		t.Fatal(err)
	}
	return writeFleet(t, string(body))
}

func place(t *testing.T, config, checkout string) Placement {
	t.Helper()
	p, err := PlaceCheckout(config, checkout)
	if err != nil {
		t.Fatalf("PlaceCheckout(%s): %v", checkout, err)
	}
	return p
}

// #2112: the deepest enrolled directory holding a checkout names its repository.
func TestPlaceCheckoutByDirectory(t *testing.T) {
	root := placeTree(t, "app/.worktrees/x", "app/inner/deep", "app-old", "other", "second")
	at := func(name string) string { return filepath.Join(root, name) }
	config := enrolled(t, "o/a", at("app"), "o/b", at("app/inner"), "o/two", at("other"), "o/two", at("second"))
	for name, tc := range map[string]struct{ checkout, want string }{
		"the enrolled directory":           {"app", "o/a"},
		"a linked worktree under it":       {"app/.worktrees/x", "o/a"},
		"the inner enrollment wins":        {"app/inner", "o/b"},
		"below the inner enrollment":       {"app/inner/deep", "o/b"},
		"a shared name prefix is not it":   {"app-old", ""},
		"the parent of an enrolled one":    {".", ""},
		"one repo from its first checkout": {"other", "o/two"},
		"one repo from its second":         {"second", "o/two"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := place(t, config, at(tc.checkout)).Repo; got != tc.want {
				t.Fatalf("Repo = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPlaceCheckoutDirsOf(t *testing.T) {
	root := placeTree(t, "app", "one", "two")
	at := func(name string) string { return filepath.Join(root, name) }
	p := place(t, enrolled(t, "o/a", at("app"), "O/Two", at("one"), "o/two", at("two")+"/"), at("app"))
	if got := p.DirsOf("o/TWO"); !slices.Equal(got, []string{at("one"), at("two")}) {
		t.Errorf("DirsOf(o/TWO) = %v, want both enrolled directories", got)
	}
	if got := p.DirsOf("O/A"); !slices.Equal(got, []string{at("app")}) {
		t.Errorf("DirsOf(O/A) = %v, want the one directory, ignoring case", got)
	}
	if got := p.DirsOf("o/none"); len(got) != 0 {
		t.Errorf("DirsOf(o/none) = %v, want none", got)
	}
}

func TestPlaceCheckoutOneRepositoryEnrolledTwiceAtOneDirectoryIsNotAmbiguous(t *testing.T) {
	root := placeTree(t, "app")
	app := filepath.Join(root, "app")
	if got := place(t, enrolled(t, "o/a", app, "O/A", app), app).Repo; !strings.EqualFold(got, "o/a") {
		t.Fatalf("Repo = %q, want o/a", got)
	}
}

func TestPlaceCheckoutTwoRepositoriesAtOneDirectoryIsAnErrorNamingBoth(t *testing.T) {
	root := placeTree(t, "app/sub")
	app := filepath.Join(root, "app")
	_, err := PlaceCheckout(enrolled(t, "o/a", app, "o/b", app), filepath.Join(app, "sub"))
	if err == nil || !strings.Contains(err.Error(), "o/a") || !strings.Contains(err.Error(), "o/b") {
		t.Fatalf("err = %v, want an ambiguity naming o/a and o/b", err)
	}
}

// Both the cleaned and the resolved form of a path are matched, so a symlink
// neither hides an enrollment nor lets a checkout leave it.
func TestPlaceCheckoutSymlinks(t *testing.T) {
	root := placeTree(t, "a/.worktrees", "b/x", "elsewhere")
	at := func(name string) string { return filepath.Join(root, name) }
	link(t, at("a"), at("a-link"))
	link(t, at("elsewhere"), at("a/.worktrees/out"))
	link(t, at("b/x"), at("a/.worktrees/into-b"))
	link(t, at("b"), at("elsewhere/to-b"))

	for name, tc := range map[string]struct {
		config, checkout, want string
	}{
		"enrolled through a symlink, checkout by real path": {enrolled(t, "o/a", at("a-link")), "a", "o/a"},
		"enrolled by real path, checkout through a symlink": {enrolled(t, "o/a", at("a")), "a-link", "o/a"},
		"inside a directory but resolving nowhere enrolled": {enrolled(t, "o/a", at("a"), "o/b", at("b")), "a/.worktrees/out", "o/a"},
		"unenrolled path resolving into one":                {enrolled(t, "o/b", at("b")), "elsewhere/to-b", "o/b"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := place(t, tc.config, at(tc.checkout)).Repo; got != tc.want {
				t.Fatalf("Repo = %q, want %q", got, tc.want)
			}
		})
	}

	t.Run("inside o/a but resolving into o/b is ambiguous", func(t *testing.T) {
		p, err := PlaceCheckout(enrolled(t, "o/a", at("a"), "o/b", at("b")), at("a/.worktrees/into-b"))
		if err == nil || !strings.Contains(err.Error(), "o/a") || !strings.Contains(err.Error(), "o/b") {
			t.Fatalf("PlaceCheckout = %+v, %v; want an ambiguity naming o/a and o/b", p, err)
		}
	})
}

// A sandbox mounted at an enrolled directory can swap a directory enrolled inside
// it for a link to anywhere. That link must not capture other checkouts (#2112).
func TestPlaceCheckoutSwappedNestedDirectory(t *testing.T) {
	for name, tc := range map[string]struct {
		dirs     []string          // real directories to build
		links    map[string]string // link -> target; "." is the tree root
		enrolled []string          // repo, dir pairs
		checkout string
		want     string   // "" is not enrolled
		wantAmb  []string // the two repositories of an expected ambiguity error
	}{
		"onto the outer's worktrees": {
			dirs: []string{"a/.worktrees/x"}, links: map[string]string{"a/inner": "a/.worktrees"},
			enrolled: []string{"o/a", "a", "o/b", "a/inner"}, checkout: "a/.worktrees/x", want: "o/a"},
		"onto the tree root, from an unenrolled sibling": {
			dirs: []string{"a", "sibling"}, links: map[string]string{"a/inner": "."},
			enrolled: []string{"o/a", "a", "o/b", "a/inner"}, checkout: "sibling"},
		"onto another enrolled directory": {
			dirs: []string{"a", "z"}, links: map[string]string{"a/inner": "z"},
			enrolled: []string{"o/a", "a", "o/b", "a/inner", "o/z", "z"}, checkout: "z", want: "o/z"},
		"onto the outer directory itself": {
			dirs: []string{"a"}, links: map[string]string{"a/inner": "a"},
			enrolled: []string{"o/a", "a", "o/b", "a/inner"}, checkout: "a", want: "o/a"},
		"checkout through the swapped link is ambiguous": {
			dirs: []string{"a/.worktrees"}, links: map[string]string{"a/inner": "a/.worktrees"},
			enrolled: []string{"o/a", "a", "o/b", "a/inner"}, checkout: "a/inner", wantAmb: []string{"o/a", "o/b"}},
		"a parent of the inner directory swapped": {
			dirs: []string{"a/other/inner"}, links: map[string]string{"a/pkg": "a/other"},
			enrolled: []string{"o/a", "a", "o/b", "a/pkg/inner"}, checkout: "a/other/inner", want: "o/a"},
		"a chain whose middle directory is swapped": {
			dirs: []string{"a/tree/c"}, links: map[string]string{"a/b": "a/tree"},
			enrolled: []string{"o/a", "a", "o/b", "a/b", "o/c", "a/b/c"}, checkout: "a/tree/c", want: "o/a"},
		"outer enrolled through an alias, inner onto the tree root": {
			dirs: []string{"a/.worktrees/x"}, links: map[string]string{"a-link": "a", "a/inner": "."},
			enrolled: []string{"o/a", "a-link", "o/b", "a/inner"}, checkout: "a/.worktrees/x", want: "o/a"},
		"outer enrolled through an alias, inner elsewhere": {
			dirs: []string{"a/.worktrees/x", "elsewhere"}, links: map[string]string{"a-link": "a", "a/inner": "elsewhere"},
			enrolled: []string{"o/a", "a-link", "o/b", "a/inner"}, checkout: "a/.worktrees/x", want: "o/a"},
		"inner of an aliased outer no longer captures a sibling": {
			dirs: []string{"a", "sibling"}, links: map[string]string{"a-link": "a", "a/inner": "."},
			enrolled: []string{"o/a", "a-link", "o/b", "a/inner"}, checkout: "sibling"},
		"both enrolled through a symlinked root": {
			dirs: []string{"real/a/inner"}, links: map[string]string{"root-link": "real"},
			enrolled: []string{"o/a", "root-link/a", "o/b", "root-link/a/inner"}, checkout: "real/a/inner", want: "o/b"},
		"one repository's own nested directory onto another's": {
			dirs: []string{"b", "z"}, links: map[string]string{"b/x": "z"},
			enrolled: []string{"o/b", "b", "o/b", "b/x", "o/z", "z"}, checkout: "z", want: "o/z"},
		"one repository's own nested directory onto an unenrolled one": {
			dirs: []string{"b", "z"}, links: map[string]string{"b/x": "z"},
			enrolled: []string{"o/b", "b", "o/b", "b/x"}, checkout: "z"},
		"an alias enrollment survives a swap onto the tree root": {
			dirs: []string{"a", "z"}, links: map[string]string{"z-link": "z", "a/inner": "."},
			enrolled: []string{"o/a", "a", "o/b", "a/inner", "o/z", "z-link"}, checkout: "z", want: "o/z"},
		"enrolled below the checkout, linking back to it": {
			dirs: []string{"c"}, links: map[string]string{"c/inner": "c"},
			enrolled: []string{"o/b", "c/inner"}, checkout: "c"},
		"enrolled below the aliased checkout, linking to its real path": {
			dirs: []string{"c"}, links: map[string]string{"c-link": "c", "c/inner": "c"},
			enrolled: []string{"o/b", "c-link/inner"}, checkout: "c-link"},
		"a worktree swapped for the tree root stays enrolled": {
			dirs: []string{"a/.worktrees"}, links: map[string]string{"a/.worktrees/x": "."},
			enrolled: []string{"o/a", "a"}, checkout: "a/.worktrees/x", want: "o/a"},
		"a worktree swapped for the tree root stays in an alias enrollment": {
			dirs: []string{"a/.worktrees"}, links: map[string]string{"a-link": "a", "a/.worktrees/x": "."},
			enrolled: []string{"o/a", "a-link"}, checkout: "a/.worktrees/x", want: "o/a"},
		"a swapped link reached through an alias cannot take a recorded directory's checkout": {
			dirs: []string{"a/.worktrees/x"}, links: map[string]string{"alias": "a", "a/inner": "a/.worktrees/x"},
			enrolled: []string{"o/a", "a", "o/b", "alias/inner"}, checkout: "a/.worktrees/x", wantAmb: []string{"o/a", "o/b"}},
		"a swapped link under an unenrolled parent cannot take a recorded directory's checkout": {
			dirs: []string{"a/.worktrees/x", "u"}, links: map[string]string{"u/inner": "a/.worktrees/x"},
			enrolled: []string{"o/a", "a", "o/b", "u/inner"}, checkout: "a/.worktrees/x", wantAmb: []string{"o/a", "o/b"}},
		"one repository's own link into its recorded directory is not ambiguous": {
			dirs: []string{"a/.worktrees/x", "u"}, links: map[string]string{"u/inner": "a/.worktrees/x"},
			enrolled: []string{"o/a", "a", "O/A", "u/inner"}, checkout: "a/.worktrees/x", want: "o/a"},
	} {
		t.Run(name, func(t *testing.T) {
			root := placeTree(t, tc.dirs...)
			at := func(name string) string { return filepath.Join(root, name) }
			for from, to := range tc.links {
				link(t, at(to), at(from))
			}
			pairs := slices.Clone(tc.enrolled)
			for i := 1; i < len(pairs); i += 2 {
				pairs[i] = at(pairs[i])
			}

			p, err := PlaceCheckout(enrolled(t, pairs...), at(tc.checkout))

			if tc.wantAmb != nil {
				if err == nil || !strings.Contains(err.Error(), tc.wantAmb[0]) || !strings.Contains(err.Error(), tc.wantAmb[1]) {
					t.Fatalf("PlaceCheckout = %+v, %v; want an ambiguity naming %v", p, err, tc.wantAmb)
				}
				return
			}
			if err != nil {
				t.Fatalf("PlaceCheckout: %v", err)
			}
			if !strings.EqualFold(p.Repo, tc.want) {
				t.Fatalf("Repo = %q, want %q", p.Repo, tc.want)
			}
			// A dropped link changes what a directory holds, never where a repository
			// is enrolled.
			for i := 0; i < len(pairs); i += 2 {
				if !slices.Contains(p.DirsOf(pairs[i]), pairs[i+1]) {
					t.Errorf("DirsOf(%s) = %v, want it to keep %s", pairs[i], p.DirsOf(pairs[i]), pairs[i+1])
				}
			}
		})
	}
}

// PathEnrolled says the checkout path itself is in an enrolled directory, not
// merely what it links to.
func TestPlaceCheckoutPathEnrolled(t *testing.T) {
	root := placeTree(t, "a/.worktrees", "b", "elsewhere")
	at := func(name string) string { return filepath.Join(root, name) }
	link(t, at("a"), at("a-link"))
	link(t, at("b"), at("elsewhere/to-b"))
	link(t, at("elsewhere"), at("a/.worktrees/out"))
	for name, tc := range map[string]struct {
		dir, checkout string
		want          bool
	}{
		"the enrolled directory":                          {"a", "a", true},
		"below it":                                        {"a", "a/.worktrees", true},
		"the real path of an alias enrollment":            {"a-link", "a", true},
		"an enrolled path that links out of it":           {"a", "a/.worktrees/out", true},
		"an unenrolled link into an enrolled directory":   {"b", "elsewhere/to-b", false},
		"an alias enrollment by its own path":             {"a-link", "a-link", true},
		"an unenrolled directory":                         {"a", "b", false},
		"an alias of a real-path enrollment is not named": {"a", "a-link", false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := place(t, enrolled(t, "o/a", at(tc.dir)), at(tc.checkout)).PathEnrolled; got != tc.want {
				t.Fatalf("PathEnrolled = %v, want %v", got, tc.want)
			}
		})
	}
}

// The host-side error names the checkout and keeps the cause.
func TestPlaceCheckoutUnresolvableCheckoutNamesThePathAndCause(t *testing.T) {
	root := placeTree(t, "app")
	gone := filepath.Join(root, "app", "gone")
	_, err := PlaceCheckout(enrolled(t, "o/a", filepath.Join(root, "app")), gone)
	if !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), gone) {
		t.Fatalf("err = %v, want the checkout path and a wrapped not-exist cause", err)
	}
}

// A directory that cannot be resolved still counts as enrolled, by its cleaned path.
func TestPlaceCheckoutKeepsAMissingEnrolledDirectory(t *testing.T) {
	root := placeTree(t, "app")
	gone := filepath.Join(root, "gone")
	p := place(t, enrolled(t, "o/gone", gone), filepath.Join(root, "app"))
	if p.Repo != "" || !slices.Equal(p.DirsOf("o/gone"), []string{gone}) {
		t.Fatalf("Repo = %q, DirsOf = %v; want unenrolled here and enrolled at %s", p.Repo, p.DirsOf("o/gone"), gone)
	}
}

// Entries that place nothing: a repository with no usable dir is not enrolled.
func TestPlaceCheckoutEntriesWithoutADirectory(t *testing.T) {
	for name, entry := range map[string]string{
		"null entry":                  `null`,
		"blank repo with a bad dir":   `{"repo":"  ","dir":5}`,
		"no repo key, relative dir":   `{"dir":"relative"}`,
		"dir absent":                  `{"repo":"o/a"}`,
		"dir null":                    `{"repo":"o/a","dir":null}`,
		"dir empty":                   `{"repo":"o/a","dir":""}`,
		"dir blank":                   `{"repo":"o/a","dir":"  \t"}`,
		"dir absent with a bad field": `{"repo":"o/a","mode":5}`,
	} {
		t.Run(name, func(t *testing.T) {
			// The checkout does not exist: with no enrolled directory it is never touched.
			p := place(t, writeFleet(t, `{"dispatch":{"repos":[`+entry+`]}}`), "/definitely/not/here")
			if p.Repo != "" || len(p.DirsOf("o/a")) != 0 {
				t.Fatalf("Repo = %q, DirsOf = %v; want not enrolled", p.Repo, p.DirsOf("o/a"))
			}
		})
	}
}

func TestPlaceCheckoutMissingConfigEnrollsNothing(t *testing.T) {
	p := place(t, filepath.Join(t.TempDir(), "absent.json"), "/definitely/not/here")
	if p.Repo != "" || len(p.DirsOf("o/a")) != 0 {
		t.Fatalf("Placement = %+v, want nothing enrolled", p)
	}
}

func TestPlaceCheckoutUnreadableConfigIsAnError(t *testing.T) {
	root := placeTree(t, "app")
	for name, path := range map[string]string{
		"unresolved path":    "",
		"invalid JSON":       writeFleet(t, `{`),
		"directory":          root,
		"dispatch string":    writeFleet(t, `{"dispatch":"x"}`),
		"repos string":       writeFleet(t, `{"dispatch":{"repos":"x"}}`),
		"repo not string":    writeFleet(t, `{"dispatch":{"repos":[{"repo":5}]}}`),
		"dir number":         writeFleet(t, `{"dispatch":{"repos":[{"repo":"o/a","dir":5}]}}`),
		"dir object":         writeFleet(t, `{"dispatch":{"repos":[{"repo":"o/a","dir":{}}]}}`),
		"dir array":          writeFleet(t, `{"dispatch":{"repos":[{"repo":"o/a","dir":[]}]}}`),
		"dir boolean":        writeFleet(t, `{"dispatch":{"repos":[{"repo":"o/a","dir":true}]}}`),
		"dir relative":       writeFleet(t, `{"dispatch":{"repos":[{"repo":"o/a","dir":"work/app"}]}}`),
		"dir home shorthand": writeFleet(t, `{"dispatch":{"repos":[{"repo":"o/a","dir":"~/app"}]}}`),
	} {
		t.Run(name, func(t *testing.T) {
			if p, err := PlaceCheckout(path, filepath.Join(root, "app")); err == nil {
				t.Fatalf("PlaceCheckout = %+v, want an error", p)
			}
		})
	}
}

// With an enrolled directory to compare, a checkout that cannot be resolved
// cannot be placed.
func TestPlaceCheckoutUnresolvableCheckoutFailsClosed(t *testing.T) {
	root := placeTree(t, "app")
	config := enrolled(t, "o/a", filepath.Join(root, "app"))
	for name, checkout := range map[string]string{
		"missing":  filepath.Join(root, "app", "gone"),
		"relative": "app",
		"empty":    "",
	} {
		t.Run(name, func(t *testing.T) {
			if p, err := PlaceCheckout(config, checkout); err == nil {
				t.Fatalf("PlaceCheckout = %+v, want an error", p)
			}
		})
	}
}

// The decisions the shared defaults give localmode (#1809): an omitted value, an
// explicit denial, a legacy alias and a value setup would accept but localmode
// holds.
func TestParseSetupDefaultDecisions(t *testing.T) {
	raw := func(s string) json.RawMessage { return json.RawMessage(s) }
	for name, tc := range map[string]struct {
		mode, agent, plan json.RawMessage
		wantMode          string
		wantAgent         string
		wantHold          string
	}{
		"omitted agent takes the default": {raw(`"pr-only"`), nil, nil, setupdefaults.ModePROnly, setupdefaults.DefaultAgent, ""},
		"explicit off denies":             {raw(`"off"`), nil, nil, setupdefaults.ModeOff, setupdefaults.DefaultAgent, "local mode off"},
		"legacy entry with no mode":       {nil, nil, nil, setupdefaults.UnsetEnrollmentMode, "", ""},
		"inherit is not a local agent":    {raw(`"pr-only"`), raw(`"inherit"`), nil, setupdefaults.ModeOff, "", `invalid local agent "inherit"`},
		"inherit is not a stage agent":    {raw(`"pr-only"`), nil, raw(`"inherit"`), setupdefaults.ModeOff, setupdefaults.DefaultAgent, "invalid local planning agent (expected claude or codex)"},
	} {
		t.Run(name, func(t *testing.T) {
			p := Parse(tc.mode, tc.agent, tc.plan)
			if p.Mode != tc.wantMode || p.Agent != tc.wantAgent || p.WorkHold() != tc.wantHold {
				t.Fatalf("Parse = %+v (hold %q), want mode %q agent %q hold %q", p, p.WorkHold(), tc.wantMode, tc.wantAgent, tc.wantHold)
			}
		})
	}
	if got := (Index{}).For("o/unknown"); got != (Policy{Mode: setupdefaults.UnsetEnrollmentMode}) {
		t.Fatalf("an unknown repo = %+v, want the unset-enrollment mode", got)
	}
}

func TestStageSelectionDoesNotOverrideLocalMergeMode(t *testing.T) {
	path := writeFleet(t, `{"dispatch":{"repos":[
		{"repo":"o/eligible","mode":"eligible-automerge","planAgent":"codex","implementAgent":"claude"},
		{"repo":"o/pr","mode":"pr-only","planAgent":"codex","implementAgent":"claude"},
		{"repo":"o/off","mode":"off","planAgent":"codex","implementAgent":"claude"},
		{"repo":"o/legacy","mode":"eligible-automerge","agent":"codex"},
		{"repo":"o/bad","mode":"eligible-automerge","planAgent":null}
	]}}`)
	index, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ repo, mergeHold string }{
		{"eligible", ""},
		{"pr", "local mode: pr-only"},
		{"off", "local mode off"},
		{"legacy", "codex unattended handoff unverified"},
		{"bad", "invalid local planning agent (expected claude or codex)"},
	} {
		t.Run(tc.repo, func(t *testing.T) {
			p := index.For("o/" + tc.repo)
			if got := p.MergeHold(); got != tc.mergeHold {
				t.Fatalf("merge hold = %q, want %q", got, tc.mergeHold)
			}
		})
	}
}
