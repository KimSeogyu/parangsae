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
	"sync"
	"testing"
)

func parserPackageDirs(t testing.TB) []string {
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

func typeCheckedPackage(t testing.TB, imp types.Importer, fset *token.FileSet, dir string) ([]*ast.File, *types.Info) {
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

type declaredPattern struct {
	at      token.Position
	expr    string
	isLabel bool
}

func constantStrings(info *types.Info, args []ast.Expr) ([]string, bool) {
	out := make([]string, len(args))
	for i, a := range args {
		v := info.Types[a].Value
		if v == nil || v.Kind() != constant.String {
			return nil, false
		}
		out[i] = constant.StringVal(v)
	}
	return out, true
}

func patternsOfCall(t testing.TB, info *types.Info, call *ast.CallExpr, at token.Position) []declaredPattern {
	t.Helper()
	name := calledFunc(info, call)
	if name != "event.LazyPattern" && name != "event.NewFormLabel" {
		return nil
	}
	args, ok := constantStrings(info, call.Args)
	if !ok {
		t.Errorf("%s: the arguments of %s must be constants so that this test can compile them", at, name)
		return nil
	}
	if name == "event.LazyPattern" {
		return []declaredPattern{{at: at, expr: args[0]}}
	}
	var out []declaredPattern
	for _, p := range NewFormLabel(args...) {
		out = append(out, declaredPattern{at: at, expr: p.expr, isLabel: true})
	}
	return out
}

var (
	declaredOnce sync.Once
	declared     []declaredPattern
)

func declaredPatterns(t testing.TB) []declaredPattern {
	t.Helper()
	declaredOnce.Do(func() { declared = readDeclaredPatterns(t) })
	return declared
}

func readDeclaredPatterns(t testing.TB) []declaredPattern {
	t.Helper()
	fset := token.NewFileSet()
	imp := importer.ForCompiler(fset, "source", nil)
	var out []declaredPattern
	for _, dir := range parserPackageDirs(t) {
		files, info := typeCheckedPackage(t, imp, fset, dir)
		for _, f := range files {
			for _, decl := range f.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "NewFormLabel" {
					continue
				}
				ast.Inspect(decl, func(n ast.Node) bool {
					if call, ok := n.(*ast.CallExpr); ok {
						out = append(out, patternsOfCall(t, info, call, fset.Position(call.Pos()))...)
					}
					return true
				})
			}
		}
	}
	return out
}

func TestEveryLazyPatternIsAConstantThatCompiles(t *testing.T) {
	patterns, labelPatterns := 0, 0
	for _, d := range declaredPatterns(t) {
		if _, err := regexp.Compile(d.expr); err != nil {
			t.Errorf("%s: %v", d.at, err)
		}
		if d.isLabel {
			labelPatterns++
		} else {
			patterns++
		}
	}
	if patterns < 150 || labelPatterns < 20 {
		t.Fatalf("checked only %d patterns and %d form label patterns, the source scan is broken", patterns, labelPatterns)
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
