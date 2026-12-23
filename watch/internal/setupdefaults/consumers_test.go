package setupdefaults_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"testing"
)

// consumerFiles are the files #1809 wires to setupdefaults, relative to this
// package. template.go is checked only for builtinConfig's DefaultAgent (below).
var consumerFiles = []string{
	"../../autonomy_cmd.go",
	"../localmode/policy.go",
	"../dispatch/config.go",
	"../readiness/report.go",
	"../readiness/runtime.go",
	"../run/run.go",
}

// defaultLiterals are the values setupdefaults owns: the clients, the stage
// client, the modes and the setup-prompt mode. A consumer spells them through
// the setupdefaults constants, so a changed default has one definition.
var defaultLiterals = map[string]bool{
	"claude": true, "codex": true, "inherit": true,
	"legacy": true, "pr-only": true, "eligible-automerge": true, "off": true,
}

// TestConsumersDeclareNoDefaultLiterals is the evidence that the consumers
// "declare no default of their own": no exact string literal of a setupdefaults
// value remains in them. The exceptions are exact named sites whose "off" means
// something else, never a per-file waiver:
//   - dailyQuotaOff (dispatch/config.go): the spelling of dispatch.dailyQuota.
//   - remoteSourceOff (run/run.go): the spelling of the remote-control source.
//   - the tmux window option `automatic-rename off` (run/run.go).
func TestConsumersDeclareNoDefaultLiterals(t *testing.T) {
	exemptConst := map[string]bool{"dailyQuotaOff": true, "remoteSourceOff": true}
	for _, path := range consumerFiles {
		t.Run(path, func(t *testing.T) {
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				t.Fatalf("parse %s: %v", path, err)
			}
			if !importsSetupdefaults(f) {
				t.Errorf("%s does not import setupdefaults", path)
			}
			skipped := map[ast.Node]bool{}
			ast.Inspect(f, func(n ast.Node) bool {
				if skipped[n] {
					return false
				}
				switch n := n.(type) {
				case *ast.ValueSpec:
					for _, name := range n.Names {
						if exemptConst[name.Name] {
							return false
						}
					}
				case *ast.CallExpr:
					if nodes, ok := isAutomaticRenameOff(n); ok {
						skipped[nodes[0]] = true
						skipped[nodes[1]] = true
					}
				case *ast.BasicLit:
					if n.Kind != token.STRING {
						return true
					}
					value, err := strconv.Unquote(n.Value)
					if err != nil {
						t.Errorf("%s: cannot unquote string literal %s: %v", fset.Position(n.Pos()), n.Value, err)
						return true
					}
					if defaultLiterals[value] {
						t.Errorf("%s declares the default literal %s; use the setupdefaults constant", fset.Position(n.Pos()), n.Value)
					}
				}
				return true
			})
		})
	}
}

// TestRunBuiltinConfigTakesItsDefaultAgentFromSetupdefaults covers run's real
// agent default. builtinConfig's other "claude" and "codex" literals are agent
// names and commands, not defaults, so only its DefaultAgent field is checked.
func TestRunBuiltinConfigTakesItsDefaultAgentFromSetupdefaults(t *testing.T) {
	const path = "../run/template.go"
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	if !importsSetupdefaults(f) {
		t.Errorf("%s does not import setupdefaults", path)
	}
	found := false
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "builtinConfig" {
			continue
		}
		ast.Inspect(fn, func(n ast.Node) bool {
			kv, ok := n.(*ast.KeyValueExpr)
			if !ok {
				return true
			}
			if key, ok := kv.Key.(*ast.Ident); !ok || key.Name != "DefaultAgent" {
				return true
			}
			found = true
			sel, ok := kv.Value.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "DefaultAgent" {
				t.Errorf("builtinConfig sets DefaultAgent to something other than setupdefaults.DefaultAgent")
			}
			return false
		})
	}
	if !found {
		t.Error("builtinConfig has no DefaultAgent field")
	}
}

func importsSetupdefaults(f *ast.File) bool {
	for _, imp := range f.Imports {
		if path, err := strconv.Unquote(imp.Path.Value); err == nil &&
			path == "github.com/matteobortolazzo/cenci/watch/v2/internal/setupdefaults" {
			return true
		}
	}
	return false
}

// isAutomaticRenameOff matches `X.SetWindowOption(socket, target,
// "automatic-rename", "off")`, the tmux window option that is not a default.
// It returns the two literal argument nodes to skip (the option name and its
// "off" value); the call's Fun, socket and target are still inspected.
func isAutomaticRenameOff(call *ast.CallExpr) (skip [2]ast.Node, ok bool) {
	sel, isSel := call.Fun.(*ast.SelectorExpr)
	if !isSel || sel.Sel.Name != "SetWindowOption" || len(call.Args) != 4 {
		return skip, false
	}
	if !isStringLit(call.Args[2], "automatic-rename") || !isStringLit(call.Args[3], "off") {
		return skip, false
	}
	return [2]ast.Node{call.Args[2], call.Args[3]}, true
}

func isStringLit(e ast.Expr, want string) bool {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return false
	}
	value, err := strconv.Unquote(lit.Value)
	return err == nil && value == want
}
