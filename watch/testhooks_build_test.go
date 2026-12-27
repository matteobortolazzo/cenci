package main

import (
	"errors"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// testHooksTag is the build tag that gates the cross-package *ForTest hooks
// (#1935). Only test runs pass it; production and release builds never do.
const testHooksTag = "cenci_testhooks"

// testHooksFile is the file name of the gated hook files in each package.
const testHooksFile = "testhooks.go"

// minProductionPackages is the floor on the packages the walk must visit. The
// tree holds about 45; a skipDir or WalkDir regression that shrinks the walk
// below this would make the production-set subtest pass vacuously.
const minProductionPackages = 20

// hookPackages are the packages whose testhooks.go the build tag gates.
var hookPackages = []string{
	filepath.Join("internal", "babysit"),
	filepath.Join("internal", "ipc"),
	filepath.Join("internal", "run"),
}

// platform is one GOOS/GOARCH pair cenci ships.
type platform struct{ goos, goarch string }

func (p platform) String() string { return p.goos + "/" + p.goarch }

// productionPlatforms match watch/Makefile PLATFORMS and the goos/goarch matrix
// of watch/.goreleaser.yml; the guard checks the production file set of each, so
// a platform-specific file cannot slip a hook in.
var productionPlatforms = []platform{
	{"linux", "amd64"},
	{"linux", "arm64"},
	{"darwin", "amd64"},
	{"darwin", "arm64"},
}

// TestTestHooksStayOutOfTheProductionBuild guards the exported *ForTest hooks
// (which can replace the supervision liveness probe and the recovery host)
// against leaking into the production build: with no build tags, no package's
// production file set (GoFiles) holds a testhooks.go or declares a top-level
// exported identifier ending in ForTest.
//
// Detection is name-based: it keys on the testhooks.go file name and the
// ForTest suffix, so a hook that does not follow the naming convention is not
// caught here. The real enforcement is the compiler and CI's untagged
// `go build ./...`; this test only flags the two conventions being broken.
//
// The platforms are the shipped GOOS/GOARCH pairs with cgo off, as
// watch/.goreleaser.yml builds them. With cgo off, files that import "C" land in
// IgnoredGoFiles, so CgoFiles is always empty here (watch has no import "C"
// anyway) and only GoFiles is scanned.
//
// The positive control keeps the guard honest: the tagged build of each
// hookPackages entry does include testhooks.go and each declares at least one
// hook, and the untagged build lists that file as ignored. Without it the guard
// would pass just as well if the hooks were deleted or renamed.
func TestTestHooksStayOutOfTheProductionBuild(t *testing.T) {
	root, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}

	t.Run("production file set declares no hook", func(t *testing.T) {
		seen := map[string]bool{}
		var failures []string
		visited := map[string]bool{}
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() {
				return nil
			}
			if path != root && (skipDir(d.Name()) || (d.Name() == "vendor" && filepath.Dir(path) == root)) {
				return filepath.SkipDir
			}
			for _, p := range productionPlatforms {
				pkg, ok := importPackage(t, path, p, nil)
				if !ok {
					continue
				}
				visited[relPath(t, root, path)] = true
				for _, name := range pkg.GoFiles {
					rel := relPath(t, root, filepath.Join(path, name))
					if name == testHooksFile {
						failures = appendOnce(failures, seen, rel+" is in the production file set ("+p.String()+"); it must sit behind //go:build "+testHooksTag)
					}
					for _, ident := range hookIdentifiers(t, filepath.Join(path, name)) {
						failures = appendOnce(failures, seen, rel+" declares "+ident+" in the production file set ("+p.String()+")")
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
		for _, pkgDir := range hookPackages {
			if !visited[filepath.ToSlash(pkgDir)] {
				t.Errorf("walk never visited %s: the guard did not check it", pkgDir)
			}
		}
		t.Logf("checked %d packages on %d platforms", len(visited), len(productionPlatforms))
		if len(visited) < minProductionPackages {
			t.Errorf("walk visited %d packages under %s, want at least %d: the guard checked too little", len(visited), root, minProductionPackages)
		}
		slices.Sort(failures)
		for _, failure := range failures {
			t.Error(failure)
		}
	})

	for _, pkgDir := range hookPackages {
		t.Run(pkgDir+" hooks need the tag", func(t *testing.T) {
			dir := filepath.Join(root, pkgDir)
			for _, p := range productionPlatforms {
				tagged, ok := importPackage(t, dir, p, []string{testHooksTag})
				if !ok {
					t.Fatalf("%s (%s) has no Go files with tag %s", pkgDir, p, testHooksTag)
				}
				if !slices.Contains(tagged.GoFiles, testHooksFile) {
					t.Errorf("%s (%s): tag %s does not include %s; GoFiles=%v", pkgDir, p, testHooksTag, testHooksFile, tagged.GoFiles)
				} else if hooks := hookIdentifiers(t, filepath.Join(dir, testHooksFile)); len(hooks) == 0 {
					t.Errorf("%s declares no *ForTest hook; the guard has nothing to protect", filepath.Join(pkgDir, testHooksFile))
				}

				untagged, ok := importPackage(t, dir, p, nil)
				if !ok {
					t.Fatalf("%s (%s) has no Go files without tags", pkgDir, p)
				}
				if !slices.Contains(untagged.IgnoredGoFiles, testHooksFile) {
					t.Errorf("%s (%s): %s is not ignored without tag %s; IgnoredGoFiles=%v", pkgDir, p, testHooksFile, testHooksTag, untagged.IgnoredGoFiles)
				}
			}
		})
	}
}

// importPackage loads dir the way `go build` would for the platform with cgo off
// (as .goreleaser.yml builds) and exactly the given tags (nil means none). The
// copy of build.Default keeps the process-wide context untouched. A directory
// with no buildable Go files reports ok=false.
func importPackage(t *testing.T, dir string, p platform, tags []string) (*build.Package, bool) {
	t.Helper()
	ctx := build.Default
	ctx.GOOS = p.goos
	ctx.GOARCH = p.goarch
	ctx.CgoEnabled = false
	ctx.BuildTags = tags
	pkg, err := ctx.ImportDir(dir, 0)
	if _, isNoGo := errors.AsType[*build.NoGoError](err); isNoGo {
		return pkg, false
	}
	if err != nil {
		t.Fatalf("import %s (%s): %v", dir, p, err)
	}
	return pkg, true
}

// skipDir reports whether the go tool would not treat the directory as a package.
// A vendor directory is skipped separately, only at the module root.
func skipDir(name string) bool {
	return name == "testdata" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")
}

// hookIdentifiers returns the top-level exported identifiers of the file whose
// name ends in ForTest: functions, methods, types, variables and constants.
func hookIdentifiers(t *testing.T, path string) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	var found []string
	add := func(id *ast.Ident) {
		if id.IsExported() && strings.HasSuffix(id.Name, "ForTest") {
			found = append(found, id.Name)
		}
	}
	for _, decl := range f.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			add(decl.Name)
		case *ast.GenDecl:
			for _, spec := range decl.Specs {
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					add(spec.Name)
				case *ast.ValueSpec:
					for _, name := range spec.Names {
						add(name)
					}
				}
			}
		}
	}
	return found
}

func relPath(t *testing.T, root, path string) string {
	t.Helper()
	rel, err := filepath.Rel(root, path)
	if err != nil {
		t.Fatalf("relative path of %s: %v", path, err)
	}
	return filepath.ToSlash(rel)
}

// appendOnce adds msg to list unless the identical message was already reported.
func appendOnce(list []string, seen map[string]bool, msg string) []string {
	if seen[msg] {
		return list
	}
	seen[msg] = true
	return append(list, msg)
}
