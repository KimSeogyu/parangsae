package event

import (
	"go/ast"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func parserPackageDirs(t *testing.T) []string {
	t.Helper()
	dirs := []string{"."}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() && e.Name() != "testdata" {
			dirs = append(dirs, e.Name())
		}
	}
	return dirs
}

func typeCheckedPackage(t *testing.T, imp types.Importer, fset *token.FileSet, dir string) ([]*ast.File, *types.Info) {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var files []*ast.File
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	info := &types.Info{Types: make(map[ast.Expr]types.TypeAndValue), Uses: make(map[*ast.Ident]types.Object)}
	path := strings.TrimSuffix("github.com/KimSeogyu/parangsae/internal/event/"+filepath.ToSlash(dir), "/.")
	if _, err := (&types.Config{Importer: imp}).Check(path, fset, files, info); err != nil {
		t.Fatal(err)
	}
	return files, info
}

func calledFunc(info *types.Info, call *ast.CallExpr) string {
	id, ok := call.Fun.(*ast.Ident)
	if sel, isSel := call.Fun.(*ast.SelectorExpr); isSel {
		id, ok = sel.Sel, true
	}
	if !ok || info.Uses[id] == nil || info.Uses[id].Pkg() == nil {
		return ""
	}
	return info.Uses[id].Pkg().Name() + "." + id.Name
}

func TestEveryLazyPatternIsAConstantThatCompiles(t *testing.T) {
	fset := token.NewFileSet()
	imp := importer.ForCompiler(fset, "source", nil)
	patterns, labels := 0, 0
	for _, dir := range parserPackageDirs(t) {
		files, info := typeCheckedPackage(t, imp, fset, dir)
		constArg := func(e ast.Expr) (string, bool) {
			v := info.Types[e].Value
			if v == nil || v.Kind() != constant.String {
				return "", false
			}
			return constant.StringVal(v), true
		}
		inspectCall := func(call *ast.CallExpr) {
			at := fset.Position(call.Pos())
			switch calledFunc(info, call) {
			case "event.LazyPattern":
				expr, ok := constArg(call.Args[0])
				if !ok {
					t.Errorf("%s: a lazy pattern must be a constant so that this test can compile it", at)
					return
				}
				if _, err := regexp.Compile(expr); err != nil {
					t.Errorf("%s: %v", at, err)
				}
				patterns++
			case "event.NewFormLabel":
				names := make([]string, len(call.Args))
				for i, a := range call.Args {
					name, ok := constArg(a)
					if !ok {
						t.Errorf("%s: a form label must be a constant so that this test can compile it", at)
						return
					}
					names[i] = name
				}
				for _, p := range NewFormLabel(names...) {
					p.regexp()
				}
				labels++
			}
		}
		for _, f := range files {
			for _, decl := range f.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "NewFormLabel" {
					continue
				}
				ast.Inspect(decl, func(n ast.Node) bool {
					if call, ok := n.(*ast.CallExpr); ok {
						inspectCall(call)
					}
					return true
				})
			}
		}
	}
	if patterns < 150 || labels < 10 {
		t.Fatalf("checked only %d patterns and %d form labels, the source scan is broken", patterns, labels)
	}
}

func TestPackageLoadCompilesNoPattern(t *testing.T) {
	for _, p := range []*Pattern{reYMD, reWonSuffix, reFormNumber} {
		fresh := LazyPattern(p.expr)
		if fresh.compiled != nil {
			t.Fatalf("pattern %q compiled before its first use", p.expr)
		}
		if got, want := fresh.MatchString("2024년 5월 2일 1,000원"), regexp.MustCompile(p.expr).MatchString("2024년 5월 2일 1,000원"); got != want || fresh.compiled == nil {
			t.Fatalf("pattern %q matched %v, regexp matches %v", p.expr, got, want)
		}
	}
}
