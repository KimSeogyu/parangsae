package archcheck

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"sort"
)

type Violation struct {
	File string
	Line int
	Rule string
	Msg  string
}

func (v Violation) String() string {
	return fmt.Sprintf("%s:%d [%s] %s", v.File, v.Line, v.Rule, v.Msg)
}

type pkgUnit struct {
	importPath string
	dir        string
	modName    string
	files      []*ast.File
	filePaths  []string
	allFiles   []*ast.File
	allPaths   []string
	testFiles  []*ast.File
	testPaths  []string
}

func CheckRepo(repoRoot, modulePath, policyPath string) ([]Violation, error) {
	policy, err := ParsePolicyFile(policyPath)
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	units, asmViolations, err := discoverPackages(repoRoot, modulePath, policy, fset)
	if err != nil {
		return nil, err
	}
	if len(units) == 0 {
		return nil, fmt.Errorf("no Go packages discovered under %s", repoRoot)
	}
	violations := append([]Violation(nil), asmViolations...)
	extViolations, modInfo, err := checkExtDeps(extDepsInput{
		repoRoot:   repoRoot,
		modulePath: modulePath,
		fset:       fset,
		units:      units,
		policy:     policy,
	})
	if err != nil {
		return nil, err
	}
	violations = append(violations, extViolations...)
	violations = append(violations, checkUnitSyntaxAndBoundaries(fset, units, modulePath, policy)...)
	typeViolations, err := checkTypes(checkTypesInput{
		repoRoot:    repoRoot,
		fset:        fset,
		units:       units,
		modulePath:  modulePath,
		policy:      policy,
		modRequires: modInfo.requires,
	})
	if err != nil {
		return nil, err
	}
	violations = append(violations, typeViolations...)
	return dedupAndSortViolations(violations), nil
}

func checkUnitSyntaxAndBoundaries(fset *token.FileSet, units []*pkgUnit, modulePath string, policy *Policy) []Violation {
	var violations []Violation
	for _, u := range units {
		violations = append(violations, checkUnitComments(fset, u)...)
		violations = append(violations, checkDotImports(fset, u.allFiles, u.allPaths)...)
		violations = append(violations, checkDotImports(fset, u.testFiles, u.testPaths)...)
		if u.modName == "" {
			violations = append(violations, Violation{
				File: u.dir,
				Line: 1,
				Rule: "unknown_module",
				Msg:  fmt.Sprintf("package %s is not registered in spec/arch/policy.json modules", u.importPath),
			})
			continue
		}
		if u.modName == "internal/archcheck" {
			continue
		}
		violations = append(violations, checkProdBoundaries(fset, u, modulePath, policy)...)
	}
	return violations
}

func dedupAndSortViolations(in []Violation) []Violation {
	if len(in) == 0 {
		return nil
	}
	sort.Slice(in, func(i, j int) bool {
		if in[i].File != in[j].File {
			return in[i].File < in[j].File
		}
		if in[i].Line != in[j].Line {
			return in[i].Line < in[j].Line
		}
		if in[i].Rule != in[j].Rule {
			return in[i].Rule < in[j].Rule
		}
		return in[i].Msg < in[j].Msg
	})
	out := make([]Violation, 0, len(in))
	for _, v := range in {
		if len(out) > 0 {
			prev := out[len(out)-1]
			if prev.File == v.File && prev.Line == v.Line && prev.Rule == v.Rule {
				continue
			}
		}
		out = append(out, v)
	}
	return out
}

func FindRepoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("go.mod not found")
		}
		dir = parent
	}
}

func rootExprIdent(expr ast.Expr) *ast.Ident {
	for expr != nil {
		switch e := expr.(type) {
		case *ast.ParenExpr:
			expr = e.X
		case *ast.SelectorExpr:
			expr = e.X
		case *ast.IndexExpr:
			expr = e.X
		case *ast.SliceExpr:
			expr = e.X
		case *ast.StarExpr:
			expr = e.X
		case *ast.Ident:
			return e
		default:
			return nil
		}
	}
	return nil
}

func anyBareIdentObj(info *types.Info, exprs []ast.Expr, target types.Object) bool {
	for _, e := range exprs {
		if id, ok := unwrapParens(e).(*ast.Ident); ok && info.Uses[id] == target {
			return true
		}
	}
	return false
}

func isPtrReceiverMethod(fn *types.Func) bool {
	sig, ok := fn.Type().(*types.Signature)
	if !ok || sig.Recv() == nil {
		return false
	}
	_, isPtr := types.Unalias(sig.Recv().Type()).(*types.Pointer)
	return isPtr
}

func collectPkgFuncDecls(info *types.Info, files []*ast.File) map[*types.Func]*ast.FuncDecl {
	out := make(map[*types.Func]*ast.FuncDecl)
	for _, f := range files {
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Name == nil {
				continue
			}
			if fn, ok := info.Defs[fd.Name].(*types.Func); ok {
				out[fn] = fd
			}
		}
	}
	return out
}

func funcDeclRecvObj(info *types.Info, decl *ast.FuncDecl) types.Object {
	if decl.Recv == nil || len(decl.Recv.List) == 0 || len(decl.Recv.List[0].Names) == 0 {
		return nil
	}
	id := decl.Recv.List[0].Names[0]
	if id == nil || id.Name == "_" {
		return nil
	}
	return info.Defs[id]
}

func isStructFieldIdent(info *types.Info, expr ast.Expr) bool {
	id, ok := unwrapParens(expr).(*ast.Ident)
	if !ok {
		return false
	}
	v, ok := info.Uses[id].(*types.Var)
	return ok && v.IsField()
}

func mutatingBuiltinTarget(info *types.Info, call *ast.CallExpr) (string, ast.Expr, bool) {
	if len(call.Args) == 0 {
		return "", nil, false
	}
	id, ok := unwrapParens(call.Fun).(*ast.Ident)
	if !ok {
		return "", nil, false
	}
	b, ok := info.Uses[id].(*types.Builtin)
	if !ok || b.Pkg() != nil {
		return "", nil, false
	}
	switch b.Name() {
	case "delete", "clear", "copy":
		return b.Name(), call.Args[0], true
	}
	return "", nil, false
}
