package sources

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

var (
	sourceVarName = regexp.MustCompile(`^(GOVC|VBR|HYPERV|OCPV|CLASSIC)_[A-Z_]*[A-Z]$`)
	configReaders = map[string]bool{"vbr": true, "hyperv": true, "ocpv": true, "classic": true}
)

// sourceVarReads finds, in the non-test Go files of internal and cmd outside this package, every string that is exactly
// the name of a source variable (or begins a per-source login variable) and every call of a kind's ConfigFromEnv, by
// file and enclosing function. Names in a help message's arguments are text, not reads. The kinds' own ConfigFromEnv
// functions read the getenv they are given, which is how a view reaches them, so they are not reads of the environment.
func sourceVarReads(t *testing.T) map[string][]string {
	t.Helper()
	found := map[string][]string{}
	fset := token.NewFileSet()
	files := 0
	for _, root := range []string{"../../internal", "../../cmd"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				switch filepath.Base(path) {
				case "sources", "settings", "help", "testdata", "node_modules":
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			files++
			rel := strings.TrimPrefix(filepath.ToSlash(path), "../../")
			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			pkg := file.Name.Name
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				name := "(top level)"
				var node ast.Node = decl
				if ok {
					name = fn.Name.Name
					if name == "ConfigFromEnv" && configReaders[pkg] && fn.Recv == nil {
						continue
					}
				}
				key := rel + ":" + name
				ast.Inspect(node, func(n ast.Node) bool {
					switch x := n.(type) {
					case *ast.CallExpr:
						if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
							if id, ok := sel.X.(*ast.Ident); ok {
								if id.Name == "help" {
									return false // a message's text
								}
								if configReaders[id.Name] && sel.Sel.Name == "ConfigFromEnv" {
									found[key] = append(found[key], fset.Position(x.Pos()).String()+" "+id.Name+".ConfigFromEnv")
								}
							}
						}
					case *ast.BasicLit:
						if x.Kind != token.STRING {
							return true
						}
						s, _ := strconv.Unquote(x.Value)
						if sourceVarName.MatchString(s) || strings.HasPrefix(s, loginPrefix) {
							found[key] = append(found[key], fset.Position(x.Pos()).String()+" "+s)
						}
					}
					return true
				})
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if files < 50 {
		t.Fatalf("the scan read only %d files, so it checks nothing", files)
	}
	return found
}

// TestNoCodeOutsideThisPackageReadsASourceVariable: every connection to a source reads its settings through a view of
// that source (Set.Env) and the readers of this package. A read outside would fall back to the legacy source with no
// error, so any one fails the test.
func TestNoCodeOutsideThisPackageReadsASourceVariable(t *testing.T) {
	found := sourceVarReads(t)
	var keys []string
	for k := range found {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		t.Errorf("%s reads a source's variables directly; read them through sources.Set.Env and this package's readers instead:\n  %s", k, strings.Join(found[k], "\n  "))
	}
}
