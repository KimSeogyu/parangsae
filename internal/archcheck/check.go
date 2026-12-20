package archcheck

import (
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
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
	testFiles  []*ast.File
	testPaths  []string
}

func CheckRepo(repoRoot, modulePath, policyPath string) ([]Violation, error) {
	policy, err := ParsePolicyFile(policyPath)
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	units, err := discoverPackages(repoRoot, modulePath, policy, fset)
	if err != nil {
		return nil, err
	}
	if len(units) == 0 {
		return nil, fmt.Errorf("no Go packages discovered under %s", repoRoot)
	}
	var violations []Violation
	for _, u := range units {
		violations = append(violations, checkComments(fset, u.files, u.filePaths)...)
		violations = append(violations, checkComments(fset, u.testFiles, u.testPaths)...)
		if u.modName == "" {
			violations = append(violations, Violation{
				File: u.dir,
				Line: 1,
				Rule: "unknown_module",
				Msg:  fmt.Sprintf("package %s is not registered in ArchitecturePolicy.tla Modules", u.importPath),
			})
			continue
		}
		if u.modName == "internal/archcheck" {
			continue
		}
		violations = append(violations, checkProdBoundaries(fset, u, modulePath, policy)...)
	}
	typeViolations, err := checkTypes(fset, units, modulePath, policy)
	if err != nil {
		return nil, err
	}
	violations = append(violations, typeViolations...)
	sort.Slice(violations, func(i, j int) bool {
		if violations[i].File != violations[j].File {
			return violations[i].File < violations[j].File
		}
		if violations[i].Line != violations[j].Line {
			return violations[i].Line < violations[j].Line
		}
		return violations[i].Rule < violations[j].Rule
	})
	return violations, nil
}

func discoverPackages(repoRoot, modulePath string, policy *Policy, fset *token.FileSet) ([]*pkgUnit, error) {
	byDir := make(map[string]*pkgUnit)
	err := filepath.WalkDir(repoRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "data" || name == "target" || name == "vendor" || name == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		dir := filepath.Dir(path)
		relDir, err := filepath.Rel(repoRoot, dir)
		if err != nil {
			return err
		}
		relDir = filepath.ToSlash(relDir)
		imp := modulePath
		if relDir != "." {
			imp = modulePath + "/" + relDir
		}
		unit := byDir[dir]
		if unit == nil {
			modName, ok := policy.ModuleForPackage(modulePath, imp)
			if !ok {
				modName = ""
			}
			unit = &pkgUnit{
				importPath: imp,
				dir:        dir,
				modName:    modName,
			}
			byDir[dir] = unit
		}
		f, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
		if strings.HasSuffix(d.Name(), "_test.go") {
			unit.testFiles = append(unit.testFiles, f)
			unit.testPaths = append(unit.testPaths, path)
		} else {
			unit.files = append(unit.files, f)
			unit.filePaths = append(unit.filePaths, path)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	var out []*pkgUnit
	for _, u := range byDir {
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].importPath < out[j].importPath
	})
	return out, nil
}

func checkComments(fset *token.FileSet, files []*ast.File, paths []string) []Violation {
	var out []Violation
	for idx, f := range files {
		for _, cg := range f.Comments {
			for _, c := range cg.List {
				if strings.HasPrefix(c.Text, "//go:") {
					continue
				}
				pos := fset.Position(c.Pos())
				out = append(out, Violation{
					File: paths[idx],
					Line: pos.Line,
					Rule: "zero_comments",
					Msg:  fmt.Sprintf("disallowed comment: %s", c.Text),
				})
			}
		}
	}
	return out
}

var (
	netImports = map[string]bool{
		"net":      true,
		"net/http": true,
		"net/rpc":  true,
		"net/smtp": true,
	}
	processImports = map[string]bool{
		"os/exec": true,
	}
	envCalls = map[string]bool{
		"Getenv":    true,
		"LookupEnv": true,
		"Environ":   true,
		"Setenv":    true,
	}
	fsWriteCalls = map[string]bool{
		"WriteFile":  true,
		"Create":     true,
		"CreateTemp": true,
		"OpenFile":   true,
		"Mkdir":      true,
		"MkdirAll":   true,
		"Remove":     true,
		"RemoveAll":  true,
		"Rename":     true,
		"Truncate":   true,
		"Symlink":    true,
	}
	processOsCalls = map[string]bool{
		"StartProcess": true,
	}
)

func checkProdBoundaries(fset *token.FileSet, u *pkgUnit, modulePath string, policy *Policy) []Violation {
	var out []Violation
	for idx, f := range u.files {
		filePath := u.filePaths[idx]
		pkgAliases := make(map[string]string)
		for _, impSpec := range f.Imports {
			impPath, err := strconv.Unquote(impSpec.Path.Value)
			if err != nil {
				continue
			}
			alias := filepath.Base(impPath)
			if impSpec.Name != nil && impSpec.Name.Name != "" && impSpec.Name.Name != "_" && impSpec.Name.Name != "." {
				alias = impSpec.Name.Name
			}
			pkgAliases[alias] = impPath
			line := fset.Position(impSpec.Pos()).Line
			if impPath == "unsafe" {
				out = append(out, Violation{File: filePath, Line: line, Rule: "forbid_unsafe", Msg: "unsafe package is forbidden"})
			}
			if impPath == "testing" {
				out = append(out, Violation{File: filePath, Line: line, Rule: "prod_no_testing", Msg: "production code must not import testing"})
			}
			if netImports[impPath] && !policy.AllowedEff[u.modName]["net"] {
				out = append(out, Violation{File: filePath, Line: line, Rule: "effect_net", Msg: fmt.Sprintf("module %s is not allowed net effect (%s)", u.modName, impPath)})
			}
			if processImports[impPath] && !policy.AllowedEff[u.modName]["process"] {
				out = append(out, Violation{File: filePath, Line: line, Rule: "effect_process", Msg: fmt.Sprintf("module %s is not allowed process effect (%s)", u.modName, impPath)})
			}
			if strings.HasPrefix(impPath, modulePath+"/") {
				depMod, ok := policy.ModuleForPackage(modulePath, impPath)
				if !ok {
					out = append(out, Violation{File: filePath, Line: line, Rule: "unknown_dep", Msg: fmt.Sprintf("unknown internal dependency %s", impPath)})
				} else if depMod != u.modName && !policy.AllowedDeps[u.modName][depMod] {
					out = append(out, Violation{File: filePath, Line: line, Rule: "disallowed_dep", Msg: fmt.Sprintf("%s may not depend on %s", u.modName, depMod)})
				}
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.FuncDecl:
				if strings.HasPrefix(x.Name.Name, "ForTest") {
					out = append(out, Violation{File: filePath, Line: fset.Position(x.Pos()).Line, Rule: "prod_no_fortest", Msg: fmt.Sprintf("test hook %s is forbidden in production code", x.Name.Name)})
				}
			case *ast.SelectorExpr:
				if id, ok := x.X.(*ast.Ident); ok {
					imp := pkgAliases[id.Name]
					line := fset.Position(x.Pos()).Line
					if imp == "os" {
						if envCalls[x.Sel.Name] && !policy.AllowedEff[u.modName]["env"] {
							out = append(out, Violation{File: filePath, Line: line, Rule: "effect_env", Msg: fmt.Sprintf("module %s is not allowed env effect (os.%s)", u.modName, x.Sel.Name)})
						}
						if fsWriteCalls[x.Sel.Name] && !policy.AllowedEff[u.modName]["fs_write"] {
							out = append(out, Violation{File: filePath, Line: line, Rule: "effect_fs_write", Msg: fmt.Sprintf("module %s is not allowed fs_write effect (os.%s)", u.modName, x.Sel.Name)})
						}
						if processOsCalls[x.Sel.Name] && !policy.AllowedEff[u.modName]["process"] {
							out = append(out, Violation{File: filePath, Line: line, Rule: "effect_process", Msg: fmt.Sprintf("module %s is not allowed process effect (os.%s)", u.modName, x.Sel.Name)})
						}
					}
					if imp == "net/http" && x.Sel.Name == "Post" && !policy.AllowedCaps[u.modName]["live_order_submit"] {
						out = append(out, Violation{File: filePath, Line: line, Rule: "cap_live_order_submit", Msg: fmt.Sprintf("module %s may not call http.Post without live_order_submit capability", u.modName)})
					}
				}
			case *ast.CompositeLit:
				if u.modName != "internal/timeline" && isCausalTypeExpr(x.Type) {
					out = append(out, Violation{File: filePath, Line: fset.Position(x.Pos()).Line, Rule: "causal_sealed", Msg: "Causal values may only be constructed inside internal/timeline"})
				}
			}
			return true
		})
	}
	return out
}

func isCausalTypeExpr(expr ast.Expr) bool {
	switch t := expr.(type) {
	case *ast.IndexExpr:
		return isCausalTypeExpr(t.X)
	case *ast.SelectorExpr:
		return t.Sel.Name == "Causal"
	case *ast.Ident:
		return t.Name == "Causal"
	}
	return false
}

type localImporter struct {
	modulePath string
	fset       *token.FileSet
	unitsByImp map[string]*pkgUnit
	cache      map[string]*types.Package
	infos      map[string]*types.Info
	fallback   types.Importer
}

func (li *localImporter) Import(path string) (*types.Package, error) {
	if pkg, ok := li.cache[path]; ok {
		return pkg, nil
	}
	if u, ok := li.unitsByImp[path]; ok {
		return li.typeCheckUnit(u)
	}
	return li.fallback.Import(path)
}

func (li *localImporter) typeCheckUnit(u *pkgUnit) (*types.Package, error) {
	if pkg, ok := li.cache[u.importPath]; ok {
		return pkg, nil
	}
	info := &types.Info{
		Types: make(map[ast.Expr]types.TypeAndValue),
		Defs:  make(map[*ast.Ident]types.Object),
		Uses:  make(map[*ast.Ident]types.Object),
	}
	cfg := types.Config{Importer: li}
	pkg, err := cfg.Check(u.importPath, li.fset, u.files, info)
	if err != nil {
		return nil, fmt.Errorf("typecheck %s: %w", u.importPath, err)
	}
	li.cache[u.importPath] = pkg
	li.infos[u.importPath] = info
	return pkg, nil
}

func checkTypes(fset *token.FileSet, units []*pkgUnit, modulePath string, policy *Policy) ([]Violation, error) {
	byImp := make(map[string]*pkgUnit, len(units))
	for _, u := range units {
		if len(u.files) > 0 {
			byImp[u.importPath] = u
		}
	}
	imp := &localImporter{
		modulePath: modulePath,
		fset:       fset,
		unitsByImp: byImp,
		cache:      make(map[string]*types.Package),
		infos:      make(map[string]*types.Info),
		fallback:   importer.Default(),
	}
	var out []Violation
	for _, u := range units {
		if len(u.files) == 0 || u.modName == "" || u.modName == "internal/archcheck" {
			continue
		}
		if _, err := imp.typeCheckUnit(u); err != nil {
			return nil, err
		}
		if policy.FloatAllowed[u.modName] {
			continue
		}
		info := imp.infos[u.importPath]
		seen := make(map[string]bool)
		for expr, tv := range info.Types {
			if containsFloat(tv.Type) {
				pos := fset.Position(expr.Pos())
				key := fmt.Sprintf("%s:%d", pos.Filename, pos.Line)
				if !seen[key] {
					seen[key] = true
					out = append(out, Violation{
						File: pos.Filename,
						Line: pos.Line,
						Rule: "no_float",
						Msg:  fmt.Sprintf("floating-point type %s is forbidden in module %s", tv.Type.String(), u.modName),
					})
				}
			}
		}
		for ident, obj := range info.Defs {
			if obj == nil || obj.Type() == nil {
				continue
			}
			if containsFloat(obj.Type()) {
				pos := fset.Position(ident.Pos())
				key := fmt.Sprintf("%s:%d", pos.Filename, pos.Line)
				if !seen[key] {
					seen[key] = true
					out = append(out, Violation{
						File: pos.Filename,
						Line: pos.Line,
						Rule: "no_float",
						Msg:  fmt.Sprintf("floating-point definition %s (%s) is forbidden in module %s", ident.Name, obj.Type().String(), u.modName),
					})
				}
			}
		}
	}
	return out, nil
}

func containsFloat(t types.Type) bool {
	if t == nil {
		return false
	}
	switch u := t.Underlying().(type) {
	case *types.Basic:
		k := u.Kind()
		return k == types.Float32 || k == types.Float64 || k == types.UntypedFloat || k == types.Complex64 || k == types.Complex128 || k == types.UntypedComplex
	case *types.Slice:
		return containsFloat(u.Elem())
	case *types.Array:
		return containsFloat(u.Elem())
	case *types.Pointer:
		return containsFloat(u.Elem())
	case *types.Map:
		return containsFloat(u.Key()) || containsFloat(u.Elem())
	case *types.Chan:
		return containsFloat(u.Elem())
	}
	return false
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
