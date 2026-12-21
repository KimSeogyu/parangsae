package archcheck

import (
	"fmt"
	"go/ast"
	"go/constant"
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
		violations = append(violations, checkDotImports(fset, u.files, u.filePaths)...)
		violations = append(violations, checkDotImports(fset, u.testFiles, u.testPaths)...)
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
	return dedupAndSortViolations(violations), nil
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

func checkDotImports(fset *token.FileSet, files []*ast.File, paths []string) []Violation {
	var out []Violation
	for idx, f := range files {
		for _, impSpec := range f.Imports {
			if impSpec.Name != nil && impSpec.Name.Name == "." {
				impPath, _ := strconv.Unquote(impSpec.Path.Value)
				pos := fset.Position(impSpec.Pos())
				out = append(out, Violation{
					File: paths[idx],
					Line: pos.Line,
					Rule: "forbid_dot_import",
					Msg:  fmt.Sprintf("dot import %q is forbidden", impPath),
				})
			}
		}
	}
	return out
}

func isNetImport(impPath string) bool {
	return impPath == "net" ||
		impPath == "crypto/tls" ||
		impPath == "net/http" ||
		strings.HasPrefix(impPath, "net/http/") ||
		impPath == "net/rpc" ||
		strings.HasPrefix(impPath, "net/rpc/") ||
		impPath == "net/smtp"
}

func isProcessImport(impPath string) bool {
	return impPath == "os/exec" ||
		strings.HasPrefix(impPath, "os/exec/") ||
		impPath == "plugin"
}

var (
	syscallNetCalls = map[string]bool{
		"Socket":        true,
		"Socketpair":    true,
		"Connect":       true,
		"Bind":          true,
		"Listen":        true,
		"Accept":        true,
		"Accept4":       true,
		"Sendto":        true,
		"SendtoInet4":   true,
		"SendtoInet6":   true,
		"Sendmsg":       true,
		"SendmsgN":      true,
		"Recvfrom":      true,
		"RecvfromInet4": true,
		"RecvfromInet6": true,
		"Recvmsg":       true,
	}
	osProcessCalls = map[string]bool{
		"StartProcess": true,
		"FindProcess":  true,
	}
	syscallProcessCalls = map[string]bool{
		"ForkExec":     true,
		"Exec":         true,
		"StartProcess": true,
		"Syscall":      true,
		"Syscall6":     true,
		"RawSyscall":   true,
		"RawSyscall6":  true,
	}
	osEnvCalls = map[string]bool{
		"Getenv":        true,
		"LookupEnv":     true,
		"Environ":       true,
		"Setenv":        true,
		"Unsetenv":      true,
		"Clearenv":      true,
		"ExpandEnv":     true,
		"UserHomeDir":   true,
		"UserConfigDir": true,
		"UserCacheDir":  true,
	}
	syscallEnvCalls = map[string]bool{
		"Getenv":   true,
		"Setenv":   true,
		"Unsetenv": true,
		"Clearenv": true,
		"Environ":  true,
	}
	osFSWriteCalls = map[string]bool{
		"WriteFile":  true,
		"Create":     true,
		"CreateTemp": true,
		"OpenFile":   true,
		"Mkdir":      true,
		"MkdirAll":   true,
		"MkdirTemp":  true,
		"Remove":     true,
		"RemoveAll":  true,
		"Rename":     true,
		"Truncate":   true,
		"Symlink":    true,
		"Link":       true,
		"Chmod":      true,
		"Chown":      true,
		"Lchown":     true,
		"Chtimes":    true,
		"OpenRoot":   true,
	}
	syscallFSWriteCalls = map[string]bool{
		"Open":      true,
		"Creat":     true,
		"Unlink":    true,
		"Unlinkat":  true,
		"Rename":    true,
		"Renameat":  true,
		"Mkdir":     true,
		"Mkdirat":   true,
		"Rmdir":     true,
		"Truncate":  true,
		"Ftruncate": true,
		"Chmod":     true,
		"Fchmod":    true,
		"Chown":     true,
		"Fchown":    true,
		"Lchown":    true,
		"Link":      true,
		"Symlink":   true,
		"Flock":     true,
		"Write":     true,
		"Pwrite":    true,
	}
	netDialCalls = map[string]bool{
		"Dial":        true,
		"DialTimeout": true,
		"DialIP":      true,
		"DialTCP":     true,
		"DialUDP":     true,
		"DialUnix":    true,
	}
	tlsDialCalls = map[string]bool{
		"Dial":           true,
		"DialWithDialer": true,
	}
	syscallDialSendCalls = map[string]bool{
		"Connect":     true,
		"Sendto":      true,
		"SendtoInet4": true,
		"SendtoInet6": true,
		"Sendmsg":     true,
		"SendmsgN":    true,
	}
	holdoutEngineSymbols = map[string]bool{
		"HoldoutUnlockToken":    true,
		"HoldoutSession":        true,
		"NewHoldoutUnlockToken": true,
	}
	holdoutRunConfigFields = map[string]bool{
		"AllowHoldout":   true,
		"UnlockToken":    true,
		"HoldoutSession": true,
	}
)

func checkProdBoundaries(fset *token.FileSet, u *pkgUnit, modulePath string, policy *Policy) []Violation {
	var out []Violation
	for idx, f := range u.files {
		filePath := u.filePaths[idx]
		for _, impSpec := range f.Imports {
			impPath, err := strconv.Unquote(impSpec.Path.Value)
			if err != nil {
				continue
			}
			line := fset.Position(impSpec.Pos()).Line
			if impPath == "unsafe" {
				out = append(out, Violation{File: filePath, Line: line, Rule: "forbid_unsafe", Msg: "unsafe package is forbidden"})
			}
			if impPath == "testing" || strings.HasPrefix(impPath, "testing/") {
				out = append(out, Violation{File: filePath, Line: line, Rule: "prod_no_testing", Msg: "production code must not import testing"})
			}
			if isNetImport(impPath) && !policy.AllowedEff[u.modName]["net"] {
				out = append(out, Violation{File: filePath, Line: line, Rule: "effect_net", Msg: fmt.Sprintf("module %s is not allowed net effect (%s)", u.modName, impPath)})
			}
			if isProcessImport(impPath) && !policy.AllowedEff[u.modName]["process"] {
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
	case *ast.IndexListExpr:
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
		Types:      make(map[ast.Expr]types.TypeAndValue),
		Defs:       make(map[*ast.Ident]types.Object),
		Uses:       make(map[*ast.Ident]types.Object),
		Selections: make(map[*ast.SelectorExpr]*types.Selection),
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
		info := imp.infos[u.importPath]
		if !policy.FloatAllowed[u.modName] {
			out = append(out, checkNoFloat(fset, u, info, modulePath, policy)...)
		}
		out = append(out, checkTypeEffectsAndCapabilities(fset, u, info, modulePath, policy)...)
	}
	return out, nil
}

func checkNoFloat(fset *token.FileSet, u *pkgUnit, info *types.Info, modulePath string, policy *Policy) []Violation {
	var out []Violation
	for expr, tv := range info.Types {
		if tv.Type != nil && containsFloat(tv.Type, modulePath, policy, make(map[types.Type]bool)) {
			pos := fset.Position(expr.Pos())
			out = append(out, Violation{
				File: pos.Filename,
				Line: pos.Line,
				Rule: "no_float",
				Msg:  fmt.Sprintf("floating-point type %s is forbidden in module %s", tv.Type.String(), u.modName),
			})
		}
	}
	for ident, obj := range info.Defs {
		if obj == nil || obj.Type() == nil {
			continue
		}
		if containsFloat(obj.Type(), modulePath, policy, make(map[types.Type]bool)) {
			pos := fset.Position(ident.Pos())
			out = append(out, Violation{
				File: pos.Filename,
				Line: pos.Line,
				Rule: "no_float",
				Msg:  fmt.Sprintf("floating-point definition %s (%s) is forbidden in module %s", ident.Name, obj.Type().String(), u.modName),
			})
		}
	}
	for ident, obj := range info.Uses {
		if obj == nil || obj.Type() == nil {
			continue
		}
		if _, isPkg := obj.(*types.PkgName); isPkg {
			continue
		}
		if containsFloat(obj.Type(), modulePath, policy, make(map[types.Type]bool)) {
			pos := fset.Position(ident.Pos())
			out = append(out, Violation{
				File: pos.Filename,
				Line: pos.Line,
				Rule: "no_float",
				Msg:  fmt.Sprintf("floating-point reference %s (%s) is forbidden in module %s", ident.Name, obj.Type().String(), u.modName),
			})
		}
	}
	for selExpr, sel := range info.Selections {
		if sel == nil || sel.Type() == nil {
			continue
		}
		if containsFloat(sel.Type(), modulePath, policy, make(map[types.Type]bool)) {
			pos := fset.Position(selExpr.Pos())
			out = append(out, Violation{
				File: pos.Filename,
				Line: pos.Line,
				Rule: "no_float",
				Msg:  fmt.Sprintf("floating-point selection %s (%s) is forbidden in module %s", selExpr.Sel.Name, sel.Type().String(), u.modName),
			})
		}
	}
	return out
}

func containsFloat(t types.Type, modulePath string, policy *Policy, visited map[types.Type]bool) bool {
	if t == nil {
		return false
	}
	for {
		alias, ok := t.(*types.Alias)
		if !ok {
			break
		}
		if visited[t] {
			return false
		}
		visited[t] = true
		if ta := alias.TypeArgs(); ta != nil {
			for i := 0; i < ta.Len(); i++ {
				if containsFloat(ta.At(i), modulePath, policy, visited) {
					return true
				}
			}
		}
		t = alias.Rhs()
		if t == nil {
			return false
		}
	}
	t = types.Unalias(t)
	if visited[t] {
		return false
	}
	visited[t] = true

	if tp, ok := t.(*types.TypeParam); ok {
		return containsFloat(tp.Constraint(), modulePath, policy, visited)
	}

	if named, ok := t.(*types.Named); ok {
		if ta := named.TypeArgs(); ta != nil {
			for i := 0; i < ta.Len(); i++ {
				if containsFloat(ta.At(i), modulePath, policy, visited) {
					return true
				}
			}
		}
		if _, isStruct := named.Underlying().(*types.Struct); isStruct {
			if obj := named.Obj(); obj != nil && obj.Pkg() != nil {
				if mod, ok := policy.ModuleForPackage(modulePath, obj.Pkg().Path()); ok && policy.FloatAllowed[mod] {
					return false
				}
			}
		}
	}

	switch u := t.Underlying().(type) {
	case *types.Basic:
		k := u.Kind()
		return k == types.Float32 || k == types.Float64 || k == types.UntypedFloat || k == types.Complex64 || k == types.Complex128 || k == types.UntypedComplex
	case *types.Slice:
		return containsFloat(u.Elem(), modulePath, policy, visited)
	case *types.Array:
		return containsFloat(u.Elem(), modulePath, policy, visited)
	case *types.Pointer:
		return containsFloat(u.Elem(), modulePath, policy, visited)
	case *types.Chan:
		return containsFloat(u.Elem(), modulePath, policy, visited)
	case *types.Map:
		return containsFloat(u.Key(), modulePath, policy, visited) || containsFloat(u.Elem(), modulePath, policy, visited)
	case *types.Tuple:
		for i := 0; i < u.Len(); i++ {
			if containsFloat(u.At(i).Type(), modulePath, policy, visited) {
				return true
			}
		}
	case *types.Signature:
		if u.Recv() != nil && containsFloat(u.Recv().Type(), modulePath, policy, visited) {
			return true
		}
		if containsFloat(u.Params(), modulePath, policy, visited) || containsFloat(u.Results(), modulePath, policy, visited) {
			return true
		}
		if tps := u.TypeParams(); tps != nil {
			for i := 0; i < tps.Len(); i++ {
				if containsFloat(tps.At(i), modulePath, policy, visited) {
					return true
				}
			}
		}
	case *types.Struct:
		for i := 0; i < u.NumFields(); i++ {
			fld := u.Field(i)
			if fld.Exported() || fld.Pkg() == nil || fld.Pkg().Path() == modulePath || strings.HasPrefix(fld.Pkg().Path(), modulePath+"/") {
				if containsFloat(fld.Type(), modulePath, policy, visited) {
					return true
				}
			}
		}
	case *types.Interface:
		for i := 0; i < u.NumMethods(); i++ {
			if containsFloat(u.Method(i).Type(), modulePath, policy, visited) {
				return true
			}
		}
		for i := 0; i < u.NumEmbeddeds(); i++ {
			if containsFloat(u.EmbeddedType(i), modulePath, policy, visited) {
				return true
			}
		}
	case *types.Union:
		for i := 0; i < u.Len(); i++ {
			if containsFloat(u.Term(i).Type(), modulePath, policy, visited) {
				return true
			}
		}
	}
	return false
}

func checkTypeEffectsAndCapabilities(fset *token.FileSet, u *pkgUnit, info *types.Info, modulePath string, policy *Policy) []Violation {
	var out []Violation
	allowNet := policy.AllowedEff[u.modName]["net"]
	allowProc := policy.AllowedEff[u.modName]["process"]
	allowEnv := policy.AllowedEff[u.modName]["env"]
	allowFSW := policy.AllowedEff[u.modName]["fs_write"]
	allowLiveSubmit := policy.AllowedCaps[u.modName]["live_order_submit"]
	allowHoldoutRead := policy.AllowedCaps[u.modName]["holdout_read"]
	enginePkgPath := modulePath + "/internal/engine"

	allowedNewReqIdents := make(map[*ast.Ident]bool)
	for _, f := range u.files {
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.CallExpr:
				if !allowLiveSubmit {
					if cid := extractCalleeIdent(x.Fun); cid != nil {
						obj := info.Uses[cid]
						if isPkgScopeObj(obj, "net/http", "NewRequest") || isPkgScopeObj(obj, "net/http", "NewRequestWithContext") {
							methodIdx := 0
							if obj.Name() == "NewRequestWithContext" {
								methodIdx = 1
							}
							if !x.Ellipsis.IsValid() && len(x.Args) > methodIdx {
								if tv, ok := info.Types[x.Args[methodIdx]]; ok && tv.Value != nil && tv.Value.Kind() == constant.String && constant.StringVal(tv.Value) == "GET" {
									allowedNewReqIdents[cid] = true
								}
							}
						}
					}
				}
			case *ast.CompositeLit:
				if tv, ok := info.Types[x]; ok && tv.Type != nil {
					baseType := derefUnalias(tv.Type)
					if u.modName != "internal/timeline" && isNamedType(baseType, modulePath+"/internal/timeline", "Causal") {
						pos := fset.Position(x.Pos())
						out = append(out, Violation{
							File: pos.Filename,
							Line: pos.Line,
							Rule: "causal_sealed",
							Msg:  "Causal values may only be constructed inside internal/timeline",
						})
					}
					if !allowLiveSubmit && isNamedType(baseType, "net/http", "Request") {
						pos := fset.Position(x.Pos())
						out = append(out, Violation{
							File: pos.Filename,
							Line: pos.Line,
							Rule: "cap_live_order_submit",
							Msg:  fmt.Sprintf("module %s may not construct net/http.Request literal without live_order_submit capability", u.modName),
						})
					}
					if !allowHoldoutRead && hasHoldoutRunConfigField(baseType, enginePkgPath) && len(x.Elts) > 0 {
						if _, isKV := x.Elts[0].(*ast.KeyValueExpr); !isKV {
							pos := fset.Position(x.Pos())
							out = append(out, Violation{
								File: pos.Filename,
								Line: pos.Line,
								Rule: "cap_holdout_read",
								Msg:  fmt.Sprintf("module %s may not construct positional %s.RunConfig literal without holdout_read capability", u.modName, enginePkgPath),
							})
						}
					}
				}
			case *ast.AssignStmt:
				if !allowLiveSubmit {
					for _, lhs := range x.Lhs {
						if isHTTPRequestMethodField(lhs, info) {
							pos := fset.Position(lhs.Pos())
							out = append(out, Violation{
								File: pos.Filename,
								Line: pos.Line,
								Rule: "cap_live_order_submit",
								Msg:  fmt.Sprintf("module %s may not mutate net/http.Request.Method without live_order_submit capability", u.modName),
							})
						}
					}
				}
			case *ast.UnaryExpr:
				if !allowLiveSubmit && x.Op == token.AND && isHTTPRequestMethodField(x.X, info) {
					pos := fset.Position(x.Pos())
					out = append(out, Violation{
						File: pos.Filename,
						Line: pos.Line,
						Rule: "cap_live_order_submit",
						Msg:  fmt.Sprintf("module %s may not take address of net/http.Request.Method without live_order_submit capability", u.modName),
					})
				}
			}
			return true
		})
	}

	for ident, obj := range info.Uses {
		if obj == nil {
			continue
		}
		if _, isPkg := obj.(*types.PkgName); isPkg {
			continue
		}
		pos := fset.Position(ident.Pos())
		if obj.Pkg() != nil && obj.Parent() == obj.Pkg().Scope() {
			pkgPath := obj.Pkg().Path()
			name := obj.Name()
			if !allowNet && pkgPath == "syscall" && syscallNetCalls[name] {
				out = append(out, Violation{File: pos.Filename, Line: pos.Line, Rule: "effect_net", Msg: fmt.Sprintf("module %s is not allowed net effect (syscall.%s)", u.modName, name)})
			}
			if !allowProc && ((pkgPath == "os" && osProcessCalls[name]) || (pkgPath == "syscall" && syscallProcessCalls[name])) {
				out = append(out, Violation{File: pos.Filename, Line: pos.Line, Rule: "effect_process", Msg: fmt.Sprintf("module %s is not allowed process effect (%s.%s)", u.modName, pkgPath, name)})
			}
			if !allowEnv && ((pkgPath == "os" && osEnvCalls[name]) || (pkgPath == "syscall" && syscallEnvCalls[name])) {
				out = append(out, Violation{File: pos.Filename, Line: pos.Line, Rule: "effect_env", Msg: fmt.Sprintf("module %s is not allowed env effect (%s.%s)", u.modName, pkgPath, name)})
			}
			if !allowFSW && ((pkgPath == "os" && osFSWriteCalls[name]) || (pkgPath == "syscall" && syscallFSWriteCalls[name])) {
				out = append(out, Violation{File: pos.Filename, Line: pos.Line, Rule: "effect_fs_write", Msg: fmt.Sprintf("module %s is not allowed fs_write effect (%s.%s)", u.modName, pkgPath, name)})
			}
			if !allowLiveSubmit {
				if pkgPath == "net/http" && (name == "Post" || name == "PostForm" || name == "ReadRequest") {
					out = append(out, Violation{File: pos.Filename, Line: pos.Line, Rule: "cap_live_order_submit", Msg: fmt.Sprintf("module %s may not call http.%s without live_order_submit capability", u.modName, name)})
				}
				if pkgPath == "net/http" && (name == "NewRequest" || name == "NewRequestWithContext") && !allowedNewReqIdents[ident] {
					out = append(out, Violation{File: pos.Filename, Line: pos.Line, Rule: "cap_live_order_submit", Msg: fmt.Sprintf("module %s may only call http.%s with compile-time constant GET method", u.modName, name)})
				}
				if (pkgPath == "net" && netDialCalls[name]) || (pkgPath == "crypto/tls" && tlsDialCalls[name]) || (pkgPath == "syscall" && syscallDialSendCalls[name]) {
					out = append(out, Violation{File: pos.Filename, Line: pos.Line, Rule: "cap_live_order_submit", Msg: fmt.Sprintf("module %s may not use raw dialer %s.%s without live_order_submit capability", u.modName, pkgPath, name)})
				}
			}
		}
		if !allowLiveSubmit {
			if fn, ok := obj.(*types.Func); ok {
				if sig, ok := fn.Type().(*types.Signature); ok && sig.Recv() != nil {
					recvType := derefUnalias(sig.Recv().Type())
					if isNamedType(recvType, "net/http", "Client") && (fn.Name() == "Post" || fn.Name() == "PostForm") {
						out = append(out, Violation{File: pos.Filename, Line: pos.Line, Rule: "cap_live_order_submit", Msg: fmt.Sprintf("module %s may not call (*http.Client).%s without live_order_submit capability", u.modName, fn.Name())})
					}
					if (isNamedType(recvType, "net", "Dialer") || isNamedType(recvType, "crypto/tls", "Dialer")) && (fn.Name() == "Dial" || fn.Name() == "DialContext") {
						out = append(out, Violation{File: pos.Filename, Line: pos.Line, Rule: "cap_live_order_submit", Msg: fmt.Sprintf("module %s may not call Dialer.%s without live_order_submit capability", u.modName, fn.Name())})
					}
				}
			}
		}
		if !allowHoldoutRead {
			if sym, banned := isHoldoutProtectedObj(obj, enginePkgPath); banned {
				out = append(out, Violation{
					File: pos.Filename,
					Line: pos.Line,
					Rule: "cap_holdout_read",
					Msg:  fmt.Sprintf("module %s may not reference %s without holdout_read capability", u.modName, sym),
				})
			}
		}
	}
	if !allowHoldoutRead {
		for selExpr, sel := range info.Selections {
			if sel == nil {
				continue
			}
			pos := fset.Position(selExpr.Pos())
			if sym, banned := isHoldoutProtectedObj(sel.Obj(), enginePkgPath); banned {
				out = append(out, Violation{
					File: pos.Filename,
					Line: pos.Line,
					Rule: "cap_holdout_read",
					Msg:  fmt.Sprintf("module %s may not select %s without holdout_read capability", u.modName, sym),
				})
				continue
			}
			recvBase := derefUnalias(sel.Recv())
			if isNamedType(recvBase, enginePkgPath, "HoldoutUnlockToken") || isNamedType(recvBase, enginePkgPath, "HoldoutSession") {
				out = append(out, Violation{
					File: pos.Filename,
					Line: pos.Line,
					Rule: "cap_holdout_read",
					Msg:  fmt.Sprintf("module %s may not select on %s without holdout_read capability", u.modName, recvBase.String()),
				})
			}
		}
	}
	return out
}

func hasHoldoutRunConfigField(t types.Type, enginePkgPath string) bool {
	if t == nil {
		return false
	}
	st, ok := t.Underlying().(*types.Struct)
	if !ok {
		return false
	}
	for i := 0; i < st.NumFields(); i++ {
		if _, banned := isHoldoutProtectedObj(st.Field(i), enginePkgPath); banned {
			return true
		}
	}
	return false
}

func isHoldoutProtectedObj(obj types.Object, enginePkgPath string) (string, bool) {
	if obj == nil || obj.Pkg() == nil || obj.Pkg().Path() != enginePkgPath {
		return "", false
	}
	if obj.Parent() == obj.Pkg().Scope() && holdoutEngineSymbols[obj.Name()] {
		return fmt.Sprintf("%s.%s", enginePkgPath, obj.Name()), true
	}
	if v, ok := obj.(*types.Var); ok && v.IsField() && holdoutRunConfigFields[v.Name()] {
		if isStructFieldOf(v, enginePkgPath, "RunConfig") {
			return fmt.Sprintf("%s.RunConfig.%s", enginePkgPath, v.Name()), true
		}
	}
	return "", false
}

func isStructFieldOf(field *types.Var, pkgPath, typeName string) bool {
	if field == nil || field.Pkg() == nil || field.Pkg().Path() != pkgPath {
		return false
	}
	tn, ok := field.Pkg().Scope().Lookup(typeName).(*types.TypeName)
	if !ok || tn == nil {
		return false
	}
	st, ok := tn.Type().Underlying().(*types.Struct)
	if !ok {
		return false
	}
	for i := 0; i < st.NumFields(); i++ {
		if st.Field(i) == field {
			return true
		}
	}
	return false
}

func extractCalleeIdent(expr ast.Expr) *ast.Ident {
	for {
		p, ok := expr.(*ast.ParenExpr)
		if !ok {
			break
		}
		expr = p.X
	}
	switch x := expr.(type) {
	case *ast.SelectorExpr:
		return x.Sel
	case *ast.Ident:
		return x
	}
	return nil
}

func isHTTPRequestMethodField(expr ast.Expr, info *types.Info) bool {
	for {
		p, ok := expr.(*ast.ParenExpr)
		if !ok {
			break
		}
		expr = p.X
	}
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	if selection, ok := info.Selections[sel]; ok && selection.Kind() == types.FieldVal {
		if v, ok := selection.Obj().(*types.Var); ok && v.IsField() && v.Name() == "Method" && v.Pkg() != nil && v.Pkg().Path() == "net/http" {
			return true
		}
	}
	if v, ok := info.Uses[sel.Sel].(*types.Var); ok && v.IsField() && v.Name() == "Method" && v.Pkg() != nil && v.Pkg().Path() == "net/http" {
		return true
	}
	return false
}

func isPkgScopeObj(obj types.Object, pkgPath, name string) bool {
	return obj != nil && obj.Pkg() != nil && obj.Parent() == obj.Pkg().Scope() && obj.Pkg().Path() == pkgPath && obj.Name() == name
}

func derefUnalias(t types.Type) types.Type {
	for t != nil {
		t = types.Unalias(t)
		if p, ok := t.(*types.Pointer); ok {
			t = p.Elem()
			continue
		}
		break
	}
	return t
}

func isNamedType(t types.Type, pkgPath, name string) bool {
	named, ok := t.(*types.Named)
	if !ok {
		return false
	}
	obj := named.Obj()
	return obj != nil && obj.Pkg() != nil && obj.Pkg().Path() == pkgPath && obj.Name() == name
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
