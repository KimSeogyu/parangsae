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

func isRPCOrSMTPImport(impPath string) bool {
	return impPath == "net/rpc" ||
		strings.HasPrefix(impPath, "net/rpc/") ||
		impPath == "net/smtp"
}

func isNetImport(impPath string) bool {
	return impPath == "net" ||
		impPath == "crypto/tls" ||
		impPath == "net/http" ||
		strings.HasPrefix(impPath, "net/http/") ||
		isRPCOrSMTPImport(impPath)
}

func isProcessImport(impPath string) bool {
	return impPath == "os/exec" ||
		strings.HasPrefix(impPath, "os/exec/") ||
		impPath == "plugin"
}

func isEnvImport(impPath string) bool {
	return impPath == "os/user" ||
		strings.HasPrefix(impPath, "os/user/")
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
		"TempDir":       true,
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
		"CopyFS":     true,
		"Create":     true,
		"CreateTemp": true,
		"OpenFile":   true,
		"NewFile":    true,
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
		"Mkfifo":    true,
		"Mknod":     true,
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
	osFileFSWriteMethods = map[string]bool{
		"Chmod":       true,
		"Chown":       true,
		"ReadFrom":    true,
		"Truncate":    true,
		"Write":       true,
		"WriteAt":     true,
		"WriteString": true,
		"Sync":        true,
	}
	osRootFSWriteMethods = map[string]bool{
		"Chmod":     true,
		"Chown":     true,
		"Chtimes":   true,
		"Create":    true,
		"Lchown":    true,
		"Link":      true,
		"Mkdir":     true,
		"MkdirAll":  true,
		"OpenFile":  true,
		"OpenRoot":  true,
		"Remove":    true,
		"RemoveAll": true,
		"Rename":    true,
		"Symlink":   true,
		"WriteFile": true,
	}
	httpTransportDialFields = map[string]bool{
		"Dial":           true,
		"DialContext":    true,
		"DialTLS":        true,
		"DialTLSContext": true,
	}
	tlsDialCalls = map[string]bool{
		"Dial":           true,
		"DialWithDialer": true,
		"Client":         true,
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
		"AuthorizeHoldout":      true,
	}
	holdoutRunConfigFields = map[string]bool{
		"AllowHoldout":   true,
		"UnlockToken":    true,
		"HoldoutSession": true,
	}
	holdoutRunConfigMethods = map[string]bool{
		"AuthorizeHoldout": true,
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
			if impPath == "reflect" || strings.HasPrefix(impPath, "reflect/") {
				out = append(out, Violation{File: filePath, Line: line, Rule: "forbid_reflect", Msg: "reflect package is forbidden in production code"})
			}
			if impPath == "testing" || strings.HasPrefix(impPath, "testing/") {
				out = append(out, Violation{File: filePath, Line: line, Rule: "prod_no_testing", Msg: "production code must not import testing"})
			}
			if isNetImport(impPath) && !policy.AllowedEff[u.modName]["net"] {
				out = append(out, Violation{File: filePath, Line: line, Rule: "effect_net", Msg: fmt.Sprintf("module %s is not allowed net effect (%s)", u.modName, impPath)})
			}
			if isRPCOrSMTPImport(impPath) && !policy.AllowedCaps[u.modName]["live_order_submit"] {
				out = append(out, Violation{File: filePath, Line: line, Rule: "cap_live_order_submit", Msg: fmt.Sprintf("module %s may not import %s without live_order_submit capability", u.modName, impPath)})
			}
			if isProcessImport(impPath) && !policy.AllowedEff[u.modName]["process"] {
				out = append(out, Violation{File: filePath, Line: line, Rule: "effect_process", Msg: fmt.Sprintf("module %s is not allowed process effect (%s)", u.modName, impPath)})
			}
			if isEnvImport(impPath) && !policy.AllowedEff[u.modName]["env"] {
				out = append(out, Violation{File: filePath, Line: line, Rule: "effect_env", Msg: fmt.Sprintf("module %s is not allowed env effect (%s)", u.modName, impPath)})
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
		Instances:  make(map[*ast.Ident]types.Instance),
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
	timelinePkgPath := modulePath + "/internal/timeline"

	matchHTTPRequest := func(t types.Type) bool {
		return isTargetNamedOrDefinedStruct(t, "net/http", "Request")
	}
	matchRawDialer := func(t types.Type) bool {
		return isTargetNamedOrDefinedStruct(t, "net", "Dialer") ||
			isTargetNamedOrDefinedStruct(t, "crypto/tls", "Dialer")
	}
	matchOSFile := func(t types.Type) bool {
		return isTargetNamedOrDefinedStruct(t, "os", "File")
	}
	matchOSRoot := func(t types.Type) bool {
		return isTargetNamedOrDefinedStruct(t, "os", "Root")
	}
	ifaceRisksFSWrite := func(target types.Type, methods map[string]bool) bool {
		if target == nil {
			return true
		}
		iface, ok := types.Unalias(target).Underlying().(*types.Interface)
		if !ok {
			return false
		}
		if iface.NumMethods() == 0 {
			return true
		}
		for i := 0; i < iface.NumMethods(); i++ {
			if methods[iface.Method(i).Name()] {
				return true
			}
		}
		return false
	}
	containsProtected := func(t types.Type, match func(types.Type) bool) bool {
		return typeTransitivelyContains(t, modulePath, match, make(map[types.Type]bool))
	}
	matchCausal := func(t types.Type) bool {
		return isTargetNamedOrDefinedStruct(t, timelinePkgPath, "Causal")
	}
	matchHoldoutTokenOrSession := func(t types.Type) bool {
		return isTargetNamedOrDefinedStruct(t, enginePkgPath, "HoldoutUnlockToken") ||
			isTargetNamedOrDefinedStruct(t, enginePkgPath, "HoldoutSession")
	}
	matchHoldout := func(t types.Type) bool {
		return isTargetNamedOrDefinedStruct(t, enginePkgPath, "RunConfig") ||
			matchHoldoutTokenOrSession(t) ||
			hasHoldoutRunConfigField(t, enginePkgPath)
	}

	allowedNewReqIdents := make(map[*ast.Ident]bool)
	aliasedCallee := make(map[types.Object]types.Object)
	varAssignedTypes := make(map[types.Object][]types.Type)
	recordAssign := func(lhsIdent *ast.Ident, rhs ast.Expr) {
		if lhsIdent == nil || lhsIdent.Name == "_" || rhs == nil {
			return
		}
		lhsObj := lookupIdentObj(info, lhsIdent)
		if lhsObj == nil {
			return
		}
		if rhsCid := extractCalleeIdent(rhs); rhsCid != nil {
			if _, isCall := unwrapParens(rhs).(*ast.CallExpr); !isCall {
				if rhsObj := info.Uses[rhsCid]; rhsObj != nil {
					aliasedCallee[lhsObj] = rhsObj
				}
			}
		}
		varAssignedTypes[lhsObj] = append(varAssignedTypes[lhsObj], collectExprTypes(rhs, info, nil)...)
	}
	for _, f := range u.files {
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.ValueSpec:
				for i, id := range x.Names {
					if i < len(x.Values) {
						recordAssign(id, x.Values[i])
					}
				}
			case *ast.AssignStmt:
				if len(x.Lhs) == len(x.Rhs) {
					for i, lhs := range x.Lhs {
						if id, ok := unwrapParens(lhs).(*ast.Ident); ok {
							recordAssign(id, x.Rhs[i])
						}
					}
				}
			}
			return true
		})
	}

	emitFSWriteInterfaceViolations := func(pos token.Position, targetType types.Type, exprTypes []types.Type, sinkDesc string) {
		if allowFSW {
			return
		}
		risksFile := ifaceRisksFSWrite(targetType, osFileFSWriteMethods)
		risksRoot := ifaceRisksFSWrite(targetType, osRootFSWriteMethods)
		if !risksFile && !risksRoot {
			return
		}
		for _, argType := range exprTypes {
			if risksFile && containsProtected(argType, matchOSFile) {
				out = append(out, Violation{
					File: pos.Filename,
					Line: pos.Line,
					Rule: "effect_fs_write",
					Msg:  fmt.Sprintf("module %s is not allowed fs_write effect (*os.File to %s)", u.modName, sinkDesc),
				})
			}
			if risksRoot && containsProtected(argType, matchOSRoot) {
				out = append(out, Violation{
					File: pos.Filename,
					Line: pos.Line,
					Rule: "effect_fs_write",
					Msg:  fmt.Sprintf("module %s is not allowed fs_write effect (*os.Root to %s)", u.modName, sinkDesc),
				})
			}
		}
	}

	emitInterfaceFlowViolations := func(pos token.Position, targetType types.Type, exprTypes []types.Type, sinkDesc string) {
		emitFSWriteInterfaceViolations(pos, targetType, exprTypes, sinkDesc)
		for _, argType := range exprTypes {
			if !allowLiveSubmit && containsProtected(argType, matchHTTPRequest) {
				out = append(out, Violation{
					File: pos.Filename,
					Line: pos.Line,
					Rule: "cap_live_order_submit",
					Msg:  fmt.Sprintf("module %s may not pass or assign net/http.Request to %s without live_order_submit capability", u.modName, sinkDesc),
				})
			}
			if !allowLiveSubmit && containsProtected(argType, matchRawDialer) {
				out = append(out, Violation{
					File: pos.Filename,
					Line: pos.Line,
					Rule: "cap_live_order_submit",
					Msg:  fmt.Sprintf("module %s may not pass or assign raw dialer to %s without live_order_submit capability", u.modName, sinkDesc),
				})
			}
			if u.modName != "internal/timeline" && containsProtected(argType, matchCausal) {
				out = append(out, Violation{
					File: pos.Filename,
					Line: pos.Line,
					Rule: "causal_sealed",
					Msg:  fmt.Sprintf("module %s may not pass or assign timeline.Causal to %s outside internal/timeline", u.modName, sinkDesc),
				})
			}
			if !allowHoldoutRead && containsProtected(argType, matchHoldout) {
				out = append(out, Violation{
					File: pos.Filename,
					Line: pos.Line,
					Rule: "cap_holdout_read",
					Msg:  fmt.Sprintf("module %s may not pass or assign holdout-protected engine type to %s without holdout_read capability", u.modName, sinkDesc),
				})
			}
		}
	}

	emitTypeAssertionViolations := func(pos token.Position, assertedType types.Type, actionDesc string) {
		if assertedType == nil {
			return
		}
		if u.modName != "internal/timeline" && containsProtected(assertedType, matchCausal) {
			out = append(out, Violation{
				File: pos.Filename,
				Line: pos.Line,
				Rule: "causal_sealed",
				Msg:  fmt.Sprintf("module %s may not %s timeline.Causal outside internal/timeline", u.modName, actionDesc),
			})
		}
		if !allowLiveSubmit && containsProtected(assertedType, matchHTTPRequest) {
			out = append(out, Violation{
				File: pos.Filename,
				Line: pos.Line,
				Rule: "cap_live_order_submit",
				Msg:  fmt.Sprintf("module %s may not %s net/http.Request without live_order_submit capability", u.modName, actionDesc),
			})
		}
		if !allowHoldoutRead && containsProtected(assertedType, matchHoldout) {
			out = append(out, Violation{
				File: pos.Filename,
				Line: pos.Line,
				Rule: "cap_holdout_read",
				Msg:  fmt.Sprintf("module %s may not %s holdout-protected engine type without holdout_read capability", u.modName, actionDesc),
			})
		}
		if !allowFSW {
			if containsProtected(assertedType, matchOSFile) || containsProtected(assertedType, matchOSRoot) {
				out = append(out, Violation{
					File: pos.Filename,
					Line: pos.Line,
					Rule: "effect_fs_write",
					Msg:  fmt.Sprintf("module %s is not allowed fs_write effect (%s *os.File/*os.Root)", u.modName, actionDesc),
				})
			} else if iface, ok := types.Unalias(assertedType).Underlying().(*types.Interface); ok && iface.NumMethods() > 0 {
				if ifaceRisksFSWrite(assertedType, osFileFSWriteMethods) || ifaceRisksFSWrite(assertedType, osRootFSWriteMethods) {
					out = append(out, Violation{
						File: pos.Filename,
						Line: pos.Line,
						Rule: "effect_fs_write",
						Msg:  fmt.Sprintf("module %s is not allowed fs_write effect (%s mutating file interface)", u.modName, actionDesc),
					})
				}
			}
		}
	}

	var walkNode func(n ast.Node, curSig *types.Signature)
	walkNode = func(n ast.Node, curSig *types.Signature) {
		if n == nil {
			return
		}
		switch x := n.(type) {
		case *ast.FuncDecl:
			if x.Recv != nil {
				walkNode(x.Recv, curSig)
			}
			if x.Type != nil {
				walkNode(x.Type, curSig)
			}
			nextSig := curSig
			if x.Name != nil {
				if obj := info.Defs[x.Name]; obj != nil && obj.Type() != nil {
					if sig, ok := types.Unalias(obj.Type()).Underlying().(*types.Signature); ok {
						nextSig = sig
					}
				}
			}
			if x.Body != nil {
				walkNode(x.Body, nextSig)
			}
			return
		case *ast.FuncLit:
			if x.Type != nil {
				walkNode(x.Type, curSig)
			}
			nextSig := curSig
			if tv, ok := info.Types[x]; ok && tv.Type != nil {
				if sig, ok := types.Unalias(tv.Type).Underlying().(*types.Signature); ok {
					nextSig = sig
				}
			}
			if x.Body != nil {
				walkNode(x.Body, nextSig)
			}
			return
		case *ast.CallExpr:
			isTypeConv := false
			if tv, ok := info.Types[x.Fun]; ok && tv.IsType() {
				isTypeConv = true
				if len(x.Args) == 1 && isInterfaceSlot(tv.Type) {
					emitInterfaceFlowViolations(fset.Position(x.Pos()), tv.Type, collectExprTypes(x.Args[0], info, varAssignedTypes), "interface conversion")
				}
			}
			if cid := extractCalleeIdent(x.Fun); cid != nil && !isTypeConv {
				obj := info.Uses[cid]
				resolvedObj := resolveCalleeObj(obj, aliasedCallee)
				if !allowLiveSubmit {
					if isPkgScopeObj(obj, "net/http", "NewRequest") || isPkgScopeObj(obj, "net/http", "NewRequestWithContext") {
						methodIdx := 0
						bodyIdx := 2
						if obj.Name() == "NewRequestWithContext" {
							methodIdx = 1
							bodyIdx = 3
						}
						if !x.Ellipsis.IsValid() && len(x.Args) > bodyIdx {
							if tv, ok := info.Types[x.Args[methodIdx]]; ok && tv.Value != nil && tv.Value.Kind() == constant.String && constant.StringVal(tv.Value) == "GET" && isUntypedNil(info, x.Args[bodyIdx]) {
								allowedNewReqIdents[cid] = true
							}
						}
					}
				}
				if b, ok := resolvedObj.(*types.Builtin); ok && b.Name() == "new" {
					if tv, ok := info.Types[x]; ok && tv.Type != nil {
						if ptr, ok := types.Unalias(tv.Type).(*types.Pointer); ok {
							if u.modName != "internal/timeline" && typeAllocatesTarget(ptr.Elem(), matchCausal, make(map[types.Type]bool)) {
								pos := fset.Position(x.Pos())
								out = append(out, Violation{
									File: pos.Filename,
									Line: pos.Line,
									Rule: "causal_sealed",
									Msg:  "Causal values may only be constructed inside internal/timeline",
								})
							}
							if !allowHoldoutRead && typeAllocatesTarget(ptr.Elem(), matchHoldoutTokenOrSession, make(map[types.Type]bool)) {
								pos := fset.Position(x.Pos())
								out = append(out, Violation{
									File: pos.Filename,
									Line: pos.Line,
									Rule: "cap_holdout_read",
									Msg:  fmt.Sprintf("module %s may not allocate holdout token/session without holdout_read capability", u.modName),
								})
							}
							if !allowLiveSubmit && typeAllocatesTarget(ptr.Elem(), matchHTTPRequest, make(map[types.Type]bool)) {
								pos := fset.Position(x.Pos())
								out = append(out, Violation{
									File: pos.Filename,
									Line: pos.Line,
									Rule: "cap_live_order_submit",
									Msg:  fmt.Sprintf("module %s may not allocate net/http.Request without live_order_submit capability", u.modName),
								})
							}
						}
					}
				}
				if b, ok := resolvedObj.(*types.Builtin); ok && b.Name() == "make" {
					if tv, ok := info.Types[x]; ok && tv.Type != nil {
						if u.modName != "internal/timeline" && makeTypeAllocatesTarget(tv.Type, matchCausal) {
							pos := fset.Position(x.Pos())
							out = append(out, Violation{
								File: pos.Filename,
								Line: pos.Line,
								Rule: "causal_sealed",
								Msg:  "Causal values may only be constructed inside internal/timeline",
							})
						}
						if !allowHoldoutRead && makeTypeAllocatesTarget(tv.Type, matchHoldoutTokenOrSession) {
							pos := fset.Position(x.Pos())
							out = append(out, Violation{
								File: pos.Filename,
								Line: pos.Line,
								Rule: "cap_holdout_read",
								Msg:  fmt.Sprintf("module %s may not allocate holdout token/session without holdout_read capability", u.modName),
							})
						}
						if !allowLiveSubmit && makeTypeAllocatesTarget(tv.Type, matchHTTPRequest) {
							pos := fset.Position(x.Pos())
							out = append(out, Violation{
								File: pos.Filename,
								Line: pos.Line,
								Rule: "cap_live_order_submit",
								Msg:  fmt.Sprintf("module %s may not allocate net/http.Request without live_order_submit capability", u.modName),
							})
						}
					}
				}
				if b, ok := resolvedObj.(*types.Builtin); ok && b.Name() == "clear" && len(x.Args) == 1 {
					if argTv, ok := info.Types[x.Args[0]]; ok && argTv.Type != nil {
						if sl, isSlice := types.Unalias(argTv.Type).Underlying().(*types.Slice); isSlice {
							if u.modName != "internal/timeline" && typeAllocatesTarget(sl.Elem(), matchCausal, make(map[types.Type]bool)) {
								pos := fset.Position(x.Pos())
								out = append(out, Violation{
									File: pos.Filename,
									Line: pos.Line,
									Rule: "causal_sealed",
									Msg:  "Causal slice clear zeroing is forbidden outside internal/timeline",
								})
							}
							if !allowHoldoutRead && typeAllocatesTarget(sl.Elem(), matchHoldoutTokenOrSession, make(map[types.Type]bool)) {
								pos := fset.Position(x.Pos())
								out = append(out, Violation{
									File: pos.Filename,
									Line: pos.Line,
									Rule: "cap_holdout_read",
									Msg:  fmt.Sprintf("module %s may not clear holdout token/session slice without holdout_read capability", u.modName),
								})
							}
							if !allowLiveSubmit && typeAllocatesTarget(sl.Elem(), matchHTTPRequest, make(map[types.Type]bool)) {
								pos := fset.Position(x.Pos())
								out = append(out, Violation{
									File: pos.Filename,
									Line: pos.Line,
									Rule: "cap_live_order_submit",
									Msg:  fmt.Sprintf("module %s may not clear net/http.Request slice without live_order_submit capability", u.modName),
								})
							}
						}
					}
				}
				if calleeName, ok := isReflectOrDecoderObj(resolvedObj); ok {
					var inspectTypes []types.Type
					for _, arg := range x.Args {
						inspectTypes = append(inspectTypes, collectExprTypes(arg, info, varAssignedTypes)...)
					}
					if inst, ok := info.Instances[cid]; ok && inst.TypeArgs != nil {
						for i := 0; i < inst.TypeArgs.Len(); i++ {
							inspectTypes = append(inspectTypes, inst.TypeArgs.At(i))
						}
					}
					emitInterfaceFlowViolations(fset.Position(x.Pos()), nil, inspectTypes, calleeName)
				}
			}
			if !isTypeConv {
				if !allowLiveSubmit && !isAllowedHTTPRequestCall(x, info) {
					pos := fset.Position(x.Pos())
					for _, arg := range x.Args {
						for _, argType := range collectExprTypes(arg, info, varAssignedTypes) {
							if containsProtected(argType, matchHTTPRequest) {
								out = append(out, Violation{
									File: pos.Filename,
									Line: pos.Line,
									Rule: "cap_live_order_submit",
									Msg:  fmt.Sprintf("module %s may not pass net/http.Request as call argument without live_order_submit capability", u.modName),
								})
							}
						}
					}
				}
				if fnTv, ok := info.Types[x.Fun]; ok && fnTv.Type != nil {
					if sig, isSig := types.Unalias(fnTv.Type).Underlying().(*types.Signature); isSig {
						handledTuple := false
						if len(x.Args) == 1 && !x.Ellipsis.IsValid() {
							if argTv, ok := info.Types[x.Args[0]]; ok && argTv.Type != nil {
								if tup, isTup := argTv.Type.(*types.Tuple); isTup {
									handledTuple = true
									for i := 0; i < tup.Len(); i++ {
										if paramT := signatureParamType(sig, i, false); isInterfaceSlot(paramT) {
											emitInterfaceFlowViolations(fset.Position(x.Pos()), paramT, []types.Type{tup.At(i).Type()}, "interface parameter")
										}
									}
								}
							}
						}
						if !handledTuple {
							for i, arg := range x.Args {
								isEllipsis := x.Ellipsis.IsValid() && i == len(x.Args)-1
								if paramT := signatureParamType(sig, i, isEllipsis); paramAcceptsInterface(paramT, isEllipsis) {
									targetT := paramT
									if isEllipsis && targetT != nil {
										if sl, ok := types.Unalias(targetT).Underlying().(*types.Slice); ok {
											targetT = sl.Elem()
										}
									}
									emitInterfaceFlowViolations(fset.Position(arg.Pos()), targetT, collectExprTypes(arg, info, varAssignedTypes), "interface parameter")
								}
							}
						}
					}
				}
			}
		case *ast.ValueSpec:
			if len(x.Values) == 0 {
				valueSpecAllocates := func(match func(types.Type) bool) bool {
					if x.Type != nil {
						if tv, ok := info.Types[x.Type]; ok && tv.Type != nil && typeAllocatesTarget(tv.Type, match, make(map[types.Type]bool)) {
							return true
						}
					}
					for _, ident := range x.Names {
						if obj := info.Defs[ident]; obj != nil && obj.Type() != nil && typeAllocatesTarget(obj.Type(), match, make(map[types.Type]bool)) {
							return true
						}
					}
					return false
				}
				if u.modName != "internal/timeline" && valueSpecAllocates(matchCausal) {
					pos := fset.Position(x.Pos())
					out = append(out, Violation{
						File: pos.Filename,
						Line: pos.Line,
						Rule: "causal_sealed",
						Msg:  "Causal zero-value declaration is forbidden outside internal/timeline",
					})
				}
				if !allowLiveSubmit && valueSpecAllocates(matchHTTPRequest) {
					pos := fset.Position(x.Pos())
					out = append(out, Violation{
						File: pos.Filename,
						Line: pos.Line,
						Rule: "cap_live_order_submit",
						Msg:  fmt.Sprintf("module %s may not declare zero-value net/http.Request without live_order_submit capability", u.modName),
					})
				}
				if !allowHoldoutRead && valueSpecAllocates(matchHoldoutTokenOrSession) {
					pos := fset.Position(x.Pos())
					out = append(out, Violation{
						File: pos.Filename,
						Line: pos.Line,
						Rule: "cap_holdout_read",
						Msg:  fmt.Sprintf("module %s may not declare zero-value holdout token/session without holdout_read capability", u.modName),
					})
				}
			} else if !allowLiveSubmit {
				for _, id := range x.Names {
					if id == nil || id.Name == "_" {
						continue
					}
					if obj := info.Defs[id]; obj != nil && obj.Type() != nil && typeAllocatesTarget(obj.Type(), matchHTTPRequest, make(map[types.Type]bool)) {
						pos := fset.Position(id.Pos())
						out = append(out, Violation{
							File: pos.Filename,
							Line: pos.Line,
							Rule: "cap_live_order_submit",
							Msg:  fmt.Sprintf("module %s may not initialize net/http.Request value without live_order_submit capability", u.modName),
						})
					}
				}
			}
			if len(x.Values) == len(x.Names) {
				for i, id := range x.Names {
					if id == nil || id.Name == "_" {
						continue
					}
					var lhsT types.Type
					if obj := info.Defs[id]; obj != nil {
						lhsT = obj.Type()
					}
					if isInterfaceSlot(lhsT) {
						emitInterfaceFlowViolations(fset.Position(x.Values[i].Pos()), lhsT, collectExprTypes(x.Values[i], info, varAssignedTypes), "interface variable")
					}
				}
			} else if len(x.Values) == 1 && len(x.Names) > 1 {
				if rhsTv, ok := info.Types[x.Values[0]]; ok && rhsTv.Type != nil {
					if tup, isTup := rhsTv.Type.(*types.Tuple); isTup {
						for i, id := range x.Names {
							if id == nil || id.Name == "_" || i >= tup.Len() {
								continue
							}
							if obj := info.Defs[id]; obj != nil && isInterfaceSlot(obj.Type()) {
								emitInterfaceFlowViolations(fset.Position(x.Values[0].Pos()), obj.Type(), []types.Type{tup.At(i).Type()}, "interface variable")
							}
						}
					}
				}
			}
		case *ast.FuncType:
			if x.Results != nil {
				for _, fld := range x.Results.List {
					if len(fld.Names) == 0 || fld.Type == nil {
						continue
					}
					tv, ok := info.Types[fld.Type]
					if !ok || tv.Type == nil {
						continue
					}
					if u.modName != "internal/timeline" && typeAllocatesTarget(tv.Type, matchCausal, make(map[types.Type]bool)) {
						pos := fset.Position(fld.Pos())
						out = append(out, Violation{
							File: pos.Filename,
							Line: pos.Line,
							Rule: "causal_sealed",
							Msg:  "Causal named return zero-value allocation is forbidden outside internal/timeline",
						})
					}
					if !allowLiveSubmit && typeAllocatesTarget(tv.Type, matchHTTPRequest, make(map[types.Type]bool)) {
						pos := fset.Position(fld.Pos())
						out = append(out, Violation{
							File: pos.Filename,
							Line: pos.Line,
							Rule: "cap_live_order_submit",
							Msg:  fmt.Sprintf("module %s may not allocate named return net/http.Request without live_order_submit capability", u.modName),
						})
					}
					if !allowHoldoutRead && typeAllocatesTarget(tv.Type, matchHoldoutTokenOrSession, make(map[types.Type]bool)) {
						pos := fset.Position(fld.Pos())
						out = append(out, Violation{
							File: pos.Filename,
							Line: pos.Line,
							Rule: "cap_holdout_read",
							Msg:  fmt.Sprintf("module %s may not allocate named return holdout token/session without holdout_read capability", u.modName),
						})
					}
				}
			}
		case *ast.CompositeLit:
			if tv, ok := info.Types[x]; ok && tv.Type != nil {
				baseType := derefUnalias(tv.Type)
				if u.modName != "internal/timeline" && compositeLitZeroConstructsTarget(x, baseType, info, matchCausal) {
					pos := fset.Position(x.Pos())
					out = append(out, Violation{
						File: pos.Filename,
						Line: pos.Line,
						Rule: "causal_sealed",
						Msg:  "Causal values may only be constructed inside internal/timeline",
					})
				}
				if !allowLiveSubmit && isTargetNamedOrDefinedStruct(baseType, "net/http", "Transport") {
					for _, elt := range x.Elts {
						kv, ok := elt.(*ast.KeyValueExpr)
						if !ok {
							continue
						}
						if keyIdent, ok := kv.Key.(*ast.Ident); ok && httpTransportDialFields[keyIdent.Name] {
							pos := fset.Position(kv.Pos())
							out = append(out, Violation{
								File: pos.Filename,
								Line: pos.Line,
								Rule: "cap_live_order_submit",
								Msg:  fmt.Sprintf("module %s may not configure net/http.Transport.%s without live_order_submit capability", u.modName, keyIdent.Name),
							})
						}
					}
				}
				if !allowLiveSubmit && typeAllocatesTarget(baseType, matchHTTPRequest, make(map[types.Type]bool)) {
					pos := fset.Position(x.Pos())
					out = append(out, Violation{
						File: pos.Filename,
						Line: pos.Line,
						Rule: "cap_live_order_submit",
						Msg:  fmt.Sprintf("module %s may not construct net/http.Request literal without live_order_submit capability", u.modName),
					})
				}
				if !allowHoldoutRead && (isTargetNamedOrDefinedStruct(baseType, enginePkgPath, "RunConfig") || hasHoldoutRunConfigField(baseType, enginePkgPath)) && len(x.Elts) > 0 {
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
				switch litU := baseType.Underlying().(type) {
				case *types.Slice:
					if isInterfaceSlot(litU.Elem()) {
						for _, elt := range x.Elts {
							valExpr := elt
							if kv, ok := elt.(*ast.KeyValueExpr); ok {
								valExpr = kv.Value
							}
							emitInterfaceFlowViolations(fset.Position(valExpr.Pos()), litU.Elem(), collectExprTypes(valExpr, info, varAssignedTypes), "interface slice element")
						}
					}
				case *types.Array:
					if isInterfaceSlot(litU.Elem()) {
						for _, elt := range x.Elts {
							valExpr := elt
							if kv, ok := elt.(*ast.KeyValueExpr); ok {
								valExpr = kv.Value
							}
							emitInterfaceFlowViolations(fset.Position(valExpr.Pos()), litU.Elem(), collectExprTypes(valExpr, info, varAssignedTypes), "interface array element")
						}
					}
				case *types.Map:
					keyIface := isInterfaceSlot(litU.Key())
					valIface := isInterfaceSlot(litU.Elem())
					if keyIface || valIface {
						for _, elt := range x.Elts {
							if kv, ok := elt.(*ast.KeyValueExpr); ok {
								if keyIface {
									emitInterfaceFlowViolations(fset.Position(kv.Key.Pos()), litU.Key(), collectExprTypes(kv.Key, info, varAssignedTypes), "interface map key")
								}
								if valIface {
									emitInterfaceFlowViolations(fset.Position(kv.Value.Pos()), litU.Elem(), collectExprTypes(kv.Value, info, varAssignedTypes), "interface map value")
								}
							}
						}
					}
				case *types.Struct:
					if len(x.Elts) > 0 {
						if _, isKV := x.Elts[0].(*ast.KeyValueExpr); isKV {
							for _, elt := range x.Elts {
								if kv, ok := elt.(*ast.KeyValueExpr); ok {
									if id, ok := kv.Key.(*ast.Ident); ok {
										fldT := structFieldTypeByName(litU, id, info)
										if isInterfaceSlot(fldT) {
											emitInterfaceFlowViolations(fset.Position(kv.Value.Pos()), fldT, collectExprTypes(kv.Value, info, varAssignedTypes), "interface struct field")
										}
									}
								}
							}
						} else {
							for i, elt := range x.Elts {
								if i < litU.NumFields() && isInterfaceSlot(litU.Field(i).Type()) {
									emitInterfaceFlowViolations(fset.Position(elt.Pos()), litU.Field(i).Type(), collectExprTypes(elt, info, varAssignedTypes), "interface struct field")
								}
							}
						}
					}
				}
			}
		case *ast.AssignStmt:
			if !allowLiveSubmit {
				for _, lhs := range x.Lhs {
					if fieldName, ok := httpRequestFieldName(lhs, info); ok {
						pos := fset.Position(lhs.Pos())
						out = append(out, Violation{
							File: pos.Filename,
							Line: pos.Line,
							Rule: "cap_live_order_submit",
							Msg:  fmt.Sprintf("module %s may not mutate net/http.Request.%s without live_order_submit capability", u.modName, fieldName),
						})
					} else if lhsType := exprTargetType(lhs, info); lhsType != nil && typeAllocatesTarget(lhsType, matchHTTPRequest, make(map[types.Type]bool)) {
						pos := fset.Position(lhs.Pos())
						out = append(out, Violation{
							File: pos.Filename,
							Line: pos.Line,
							Rule: "cap_live_order_submit",
							Msg:  fmt.Sprintf("module %s may not overwrite net/http.Request without live_order_submit capability", u.modName),
						})
					}
				}
			}
			if len(x.Lhs) == len(x.Rhs) {
				for i, lhs := range x.Lhs {
					if !isBlankExpr(lhs) {
						if lhsT := exprTargetType(lhs, info); isInterfaceSlot(lhsT) {
							emitInterfaceFlowViolations(fset.Position(x.Rhs[i].Pos()), lhsT, collectExprTypes(x.Rhs[i], info, varAssignedTypes), "interface assignment")
						}
					}
				}
			} else if len(x.Rhs) == 1 && len(x.Lhs) > 1 {
				if rhsTv, ok := info.Types[x.Rhs[0]]; ok && rhsTv.Type != nil {
					if tup, isTup := rhsTv.Type.(*types.Tuple); isTup {
						for i, lhs := range x.Lhs {
							if !isBlankExpr(lhs) && i < tup.Len() {
								if lhsT := exprTargetType(lhs, info); isInterfaceSlot(lhsT) {
									emitInterfaceFlowViolations(fset.Position(x.Rhs[0].Pos()), lhsT, []types.Type{tup.At(i).Type()}, "interface assignment")
								}
							}
						}
					}
				}
			}
		case *ast.SendStmt:
			if chTv, ok := info.Types[x.Chan]; ok && chTv.Type != nil {
				if chU, ok := types.Unalias(chTv.Type).Underlying().(*types.Chan); ok && isInterfaceSlot(chU.Elem()) {
					emitInterfaceFlowViolations(fset.Position(x.Value.Pos()), chU.Elem(), collectExprTypes(x.Value, info, varAssignedTypes), "interface channel")
				}
			}
		case *ast.ReturnStmt:
			if curSig != nil && curSig.Results() != nil {
				if len(x.Results) == curSig.Results().Len() {
					for i, resExpr := range x.Results {
						if resT := curSig.Results().At(i).Type(); isInterfaceSlot(resT) {
							emitInterfaceFlowViolations(fset.Position(resExpr.Pos()), resT, collectExprTypes(resExpr, info, varAssignedTypes), "interface return")
						}
					}
				} else if len(x.Results) == 1 && curSig.Results().Len() > 1 {
					if resTv, ok := info.Types[x.Results[0]]; ok && resTv.Type != nil {
						if tup, isTup := resTv.Type.(*types.Tuple); isTup {
							for i := 0; i < tup.Len() && i < curSig.Results().Len(); i++ {
								if resT := curSig.Results().At(i).Type(); isInterfaceSlot(resT) {
									emitInterfaceFlowViolations(fset.Position(x.Results[0].Pos()), resT, []types.Type{tup.At(i).Type()}, "interface return")
								}
							}
						}
					}
				}
			}
		case *ast.TypeAssertExpr:
			if x.Type != nil {
				if assertedT := lookupTypeExpr(info, x.Type); assertedT != nil {
					emitTypeAssertionViolations(fset.Position(x.Pos()), assertedT, "type-assert")
					emitFSWriteInterfaceViolations(fset.Position(x.Pos()), assertedT, collectExprTypes(x.X, info, varAssignedTypes), "type-assert")
				}
			}
		case *ast.TypeSwitchStmt:
			if x.Body != nil {
				var switchSrc ast.Expr
				switch a := x.Assign.(type) {
				case *ast.AssignStmt:
					if len(a.Rhs) == 1 {
						if ta, ok := a.Rhs[0].(*ast.TypeAssertExpr); ok {
							switchSrc = ta.X
						}
					}
				case *ast.ExprStmt:
					if ta, ok := a.X.(*ast.TypeAssertExpr); ok {
						switchSrc = ta.X
					}
				}
				var switchTypes []types.Type
				if switchSrc != nil {
					switchTypes = collectExprTypes(switchSrc, info, varAssignedTypes)
				}
				for _, stmt := range x.Body.List {
					cc, ok := stmt.(*ast.CaseClause)
					if !ok {
						continue
					}
					for _, typeExpr := range cc.List {
						if assertedT := lookupTypeExpr(info, typeExpr); assertedT != nil {
							emitTypeAssertionViolations(fset.Position(typeExpr.Pos()), assertedT, "type-switch on")
							emitFSWriteInterfaceViolations(fset.Position(typeExpr.Pos()), assertedT, switchTypes, "type-switch on")
						}
					}
				}
			}
		case *ast.IndexExpr:
			if xTv, ok := info.Types[x.X]; ok && xTv.Type != nil {
				if mapU, isMap := types.Unalias(xTv.Type).Underlying().(*types.Map); isMap {
					if u.modName != "internal/timeline" && typeAllocatesTarget(mapU.Elem(), matchCausal, make(map[types.Type]bool)) {
						pos := fset.Position(x.Pos())
						out = append(out, Violation{
							File: pos.Filename,
							Line: pos.Line,
							Rule: "causal_sealed",
							Msg:  "Causal map zero-value lookup is forbidden outside internal/timeline",
						})
					}
					if !allowLiveSubmit && typeAllocatesTarget(mapU.Elem(), matchHTTPRequest, make(map[types.Type]bool)) {
						pos := fset.Position(x.Pos())
						out = append(out, Violation{
							File: pos.Filename,
							Line: pos.Line,
							Rule: "cap_live_order_submit",
							Msg:  fmt.Sprintf("module %s may not perform map zero-value lookup of net/http.Request without live_order_submit capability", u.modName),
						})
					}
					if !allowHoldoutRead && typeAllocatesTarget(mapU.Elem(), matchHoldoutTokenOrSession, make(map[types.Type]bool)) {
						pos := fset.Position(x.Pos())
						out = append(out, Violation{
							File: pos.Filename,
							Line: pos.Line,
							Rule: "cap_holdout_read",
							Msg:  fmt.Sprintf("module %s may not perform map zero-value lookup of holdout token/session without holdout_read capability", u.modName),
						})
					}
				}
			}
		case *ast.IncDecStmt:
			if !allowLiveSubmit {
				if fieldName, ok := httpRequestFieldName(x.X, info); ok {
					pos := fset.Position(x.Pos())
					out = append(out, Violation{
						File: pos.Filename,
						Line: pos.Line,
						Rule: "cap_live_order_submit",
						Msg:  fmt.Sprintf("module %s may not mutate net/http.Request.%s without live_order_submit capability", u.modName, fieldName),
					})
				}
			}
		case *ast.UnaryExpr:
			if !allowLiveSubmit && x.Op == token.AND {
				if fieldName, ok := httpRequestFieldName(x.X, info); ok {
					pos := fset.Position(x.Pos())
					out = append(out, Violation{
						File: pos.Filename,
						Line: pos.Line,
						Rule: "cap_live_order_submit",
						Msg:  fmt.Sprintf("module %s may not take address of net/http.Request.%s without live_order_submit capability", u.modName, fieldName),
					})
				}
			}
			if x.Op == token.ARROW {
				if xTv, ok := info.Types[x.X]; ok && xTv.Type != nil {
					if chU, isCh := types.Unalias(xTv.Type).Underlying().(*types.Chan); isCh {
						if u.modName != "internal/timeline" && typeAllocatesTarget(chU.Elem(), matchCausal, make(map[types.Type]bool)) {
							pos := fset.Position(x.Pos())
							out = append(out, Violation{
								File: pos.Filename,
								Line: pos.Line,
								Rule: "causal_sealed",
								Msg:  "Causal channel receive zero-value allocation is forbidden outside internal/timeline",
							})
						}
						if !allowLiveSubmit && typeAllocatesTarget(chU.Elem(), matchHTTPRequest, make(map[types.Type]bool)) {
							pos := fset.Position(x.Pos())
							out = append(out, Violation{
								File: pos.Filename,
								Line: pos.Line,
								Rule: "cap_live_order_submit",
								Msg:  fmt.Sprintf("module %s may not receive net/http.Request from channel without live_order_submit capability", u.modName),
							})
						}
						if !allowHoldoutRead && typeAllocatesTarget(chU.Elem(), matchHoldoutTokenOrSession, make(map[types.Type]bool)) {
							pos := fset.Position(x.Pos())
							out = append(out, Violation{
								File: pos.Filename,
								Line: pos.Line,
								Rule: "cap_holdout_read",
								Msg:  fmt.Sprintf("module %s may not receive holdout token/session from channel without holdout_read capability", u.modName),
							})
						}
					}
				}
			}
		}
		ast.Inspect(n, func(child ast.Node) bool {
			if child == nil || child == n {
				return true
			}
			walkNode(child, curSig)
			return false
		})
	}
	for _, f := range u.files {
		walkNode(f, nil)
	}

	for ident, inst := range info.Instances {
		if inst.TypeArgs == nil {
			continue
		}
		pos := fset.Position(ident.Pos())
		for i := 0; i < inst.TypeArgs.Len(); i++ {
			ta := inst.TypeArgs.At(i)
			if !allowLiveSubmit && containsProtected(ta, matchHTTPRequest) {
				out = append(out, Violation{
					File: pos.Filename,
					Line: pos.Line,
					Rule: "cap_live_order_submit",
					Msg:  fmt.Sprintf("module %s may not instantiate generic with net/http.Request without live_order_submit capability", u.modName),
				})
			}
			if u.modName != "internal/timeline" && containsProtected(ta, matchCausal) {
				out = append(out, Violation{
					File: pos.Filename,
					Line: pos.Line,
					Rule: "causal_sealed",
					Msg:  fmt.Sprintf("module %s may not instantiate generic with timeline.Causal outside internal/timeline", u.modName),
				})
			}
			if !allowHoldoutRead && containsProtected(ta, matchHoldout) {
				out = append(out, Violation{
					File: pos.Filename,
					Line: pos.Line,
					Rule: "cap_holdout_read",
					Msg:  fmt.Sprintf("module %s may not instantiate generic with holdout-protected engine type without holdout_read capability", u.modName),
				})
			}
		}
	}

	for ident, obj := range info.Uses {
		if obj == nil {
			continue
		}
		if _, isPkg := obj.(*types.PkgName); isPkg {
			continue
		}
		pos := fset.Position(ident.Pos())
		if obj.Pkg() != nil && (obj.Pkg().Path() == "reflect" || strings.HasPrefix(obj.Pkg().Path(), "reflect/")) {
			out = append(out, Violation{
				File: pos.Filename,
				Line: pos.Line,
				Rule: "forbid_reflect",
				Msg:  fmt.Sprintf("reflect reference %s.%s is forbidden in production code", obj.Pkg().Path(), obj.Name()),
			})
		}
		if obj.Pkg() != nil && obj.Parent() == obj.Pkg().Scope() {
			pkgPath := obj.Pkg().Path()
			name := obj.Name()
			if !allowNet && pkgPath == "syscall" && syscallNetCalls[name] {
				out = append(out, Violation{File: pos.Filename, Line: pos.Line, Rule: "effect_net", Msg: fmt.Sprintf("module %s is not allowed net effect (syscall.%s)", u.modName, name)})
			}
			if !allowProc && ((pkgPath == "os" && osProcessCalls[name]) || (pkgPath == "syscall" && syscallProcessCalls[name])) {
				out = append(out, Violation{File: pos.Filename, Line: pos.Line, Rule: "effect_process", Msg: fmt.Sprintf("module %s is not allowed process effect (%s.%s)", u.modName, pkgPath, name)})
			}
			if !allowEnv && ((pkgPath == "os" && osEnvCalls[name]) || (pkgPath == "syscall" && syscallEnvCalls[name]) || pkgPath == "os/user" || strings.HasPrefix(pkgPath, "os/user/") || (pkgPath == "net/http" && name == "ProxyFromEnvironment")) {
				out = append(out, Violation{File: pos.Filename, Line: pos.Line, Rule: "effect_env", Msg: fmt.Sprintf("module %s is not allowed env effect (%s.%s)", u.modName, pkgPath, name)})
			}
			if !allowFSW && ((pkgPath == "os" && osFSWriteCalls[name]) || (pkgPath == "syscall" && syscallFSWriteCalls[name])) {
				out = append(out, Violation{File: pos.Filename, Line: pos.Line, Rule: "effect_fs_write", Msg: fmt.Sprintf("module %s is not allowed fs_write effect (%s.%s)", u.modName, pkgPath, name)})
			}
			if !allowLiveSubmit {
				if isRPCOrSMTPImport(pkgPath) {
					out = append(out, Violation{File: pos.Filename, Line: pos.Line, Rule: "cap_live_order_submit", Msg: fmt.Sprintf("module %s may not use %s.%s without live_order_submit capability", u.modName, pkgPath, name)})
				}
				if pkgPath == "net/http" && (name == "Post" || name == "PostForm" || name == "ReadRequest") {
					out = append(out, Violation{File: pos.Filename, Line: pos.Line, Rule: "cap_live_order_submit", Msg: fmt.Sprintf("module %s may not call http.%s without live_order_submit capability", u.modName, name)})
				}
				if pkgPath == "net/http" && (name == "NewRequest" || name == "NewRequestWithContext") && !allowedNewReqIdents[ident] {
					out = append(out, Violation{File: pos.Filename, Line: pos.Line, Rule: "cap_live_order_submit", Msg: fmt.Sprintf("module %s may only call http.%s with compile-time constant GET method and untyped nil body", u.modName, name)})
				}
				if (pkgPath == "net" && netDialCalls[name]) || (pkgPath == "crypto/tls" && tlsDialCalls[name]) || (pkgPath == "syscall" && syscallDialSendCalls[name]) {
					out = append(out, Violation{File: pos.Filename, Line: pos.Line, Rule: "cap_live_order_submit", Msg: fmt.Sprintf("module %s may not use raw dialer %s.%s without live_order_submit capability", u.modName, pkgPath, name)})
				}
				if (pkgPath == "net" || pkgPath == "crypto/tls") && name == "Dialer" {
					out = append(out, Violation{File: pos.Filename, Line: pos.Line, Rule: "cap_live_order_submit", Msg: fmt.Sprintf("module %s may not reference %s.%s without live_order_submit capability", u.modName, pkgPath, name)})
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
	for selExpr, sel := range info.Selections {
		if sel == nil {
			continue
		}
		pos := fset.Position(selExpr.Pos())
		if sel.Obj() != nil && sel.Obj().Pkg() != nil && (sel.Obj().Pkg().Path() == "reflect" || strings.HasPrefix(sel.Obj().Pkg().Path(), "reflect/")) {
			out = append(out, Violation{
				File: pos.Filename,
				Line: pos.Line,
				Rule: "forbid_reflect",
				Msg:  fmt.Sprintf("reflect selection %s.%s is forbidden in production code", sel.Obj().Pkg().Path(), sel.Obj().Name()),
			})
		}
		if !allowFSW && sel.Obj() != nil {
			owner := selectionOwner(sel)
			if isNamedType(owner, "os", "File") && osFileFSWriteMethods[sel.Obj().Name()] {
				out = append(out, Violation{
					File: pos.Filename,
					Line: pos.Line,
					Rule: "effect_fs_write",
					Msg:  fmt.Sprintf("module %s is not allowed fs_write effect ((*os.File).%s)", u.modName, sel.Obj().Name()),
				})
			}
			if isNamedType(owner, "os", "Root") && osRootFSWriteMethods[sel.Obj().Name()] {
				out = append(out, Violation{
					File: pos.Filename,
					Line: pos.Line,
					Rule: "effect_fs_write",
					Msg:  fmt.Sprintf("module %s is not allowed fs_write effect ((*os.Root).%s)", u.modName, sel.Obj().Name()),
				})
			}
		}
		if !allowLiveSubmit && sel.Obj() != nil {
			owner := selectionOwner(sel)
			isHTTPTransport := isNamedType(owner, "net/http", "Transport")
			if v, ok := sel.Obj().(*types.Var); ok && v.IsField() && isStructFieldOf(v, "net/http", "Transport") {
				isHTTPTransport = true
			}
			if isHTTPTransport && httpTransportDialFields[sel.Obj().Name()] {
				out = append(out, Violation{
					File: pos.Filename,
					Line: pos.Line,
					Rule: "cap_live_order_submit",
					Msg:  fmt.Sprintf("module %s may not access net/http.Transport.%s without live_order_submit capability", u.modName, sel.Obj().Name()),
				})
			}
			if (isTargetNamedOrDefinedStruct(owner, "net", "Dialer") || isTargetNamedOrDefinedStruct(owner, "crypto/tls", "Dialer")) && (sel.Obj().Name() == "Dial" || sel.Obj().Name() == "DialContext") {
				out = append(out, Violation{
					File: pos.Filename,
					Line: pos.Line,
					Rule: "cap_live_order_submit",
					Msg:  fmt.Sprintf("module %s may not access Dialer.%s without live_order_submit capability", u.modName, sel.Obj().Name()),
				})
			}
		}
		if !allowHoldoutRead {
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

func selectionOwner(sel *types.Selection) types.Type {
	if sel == nil {
		return nil
	}
	cur := sel.Recv()
	idx := sel.Index()
	for i := 0; i < len(idx)-1; i++ {
		st, ok := derefUnalias(cur).Underlying().(*types.Struct)
		if !ok || idx[i] >= st.NumFields() {
			return nil
		}
		cur = st.Field(idx[i]).Type()
	}
	return derefUnalias(cur)
}

func isInterfaceSlot(t types.Type) bool {
	if t == nil {
		return false
	}
	_, ok := types.Unalias(t).Underlying().(*types.Interface)
	return ok
}

func signatureParamType(sig *types.Signature, argIdx int, isEllipsis bool) types.Type {
	if sig == nil || sig.Params() == nil || argIdx < 0 {
		return nil
	}
	n := sig.Params().Len()
	if n == 0 {
		return nil
	}
	if sig.Variadic() && argIdx >= n-1 {
		lastT := sig.Params().At(n - 1).Type()
		if isEllipsis {
			return lastT
		}
		if sl, ok := types.Unalias(lastT).Underlying().(*types.Slice); ok {
			return sl.Elem()
		}
		return lastT
	}
	if argIdx < n {
		return sig.Params().At(argIdx).Type()
	}
	return nil
}

func paramAcceptsInterface(paramType types.Type, isEllipsis bool) bool {
	if isInterfaceSlot(paramType) {
		return true
	}
	if isEllipsis && paramType != nil {
		if sl, ok := types.Unalias(paramType).Underlying().(*types.Slice); ok {
			return isInterfaceSlot(sl.Elem())
		}
	}
	return false
}

func isBlankExpr(expr ast.Expr) bool {
	id, ok := unwrapParens(expr).(*ast.Ident)
	return ok && id.Name == "_"
}

func lookupTypeExpr(info *types.Info, expr ast.Expr) types.Type {
	if info == nil || expr == nil {
		return nil
	}
	if tv, ok := info.Types[expr]; ok && tv.Type != nil {
		return tv.Type
	}
	if inner := unwrapParens(expr); inner != expr {
		if tv, ok := info.Types[inner]; ok && tv.Type != nil {
			return tv.Type
		}
	}
	return nil
}

func exprTargetType(expr ast.Expr, info *types.Info) types.Type {
	if expr == nil || info == nil {
		return nil
	}
	if tv, ok := info.Types[expr]; ok && tv.Type != nil {
		return tv.Type
	}
	if id, ok := unwrapParens(expr).(*ast.Ident); ok {
		if obj := lookupIdentObj(info, id); obj != nil {
			return obj.Type()
		}
	}
	return nil
}

func structFieldTypeByName(st *types.Struct, id *ast.Ident, info *types.Info) types.Type {
	if id == nil {
		return nil
	}
	if obj := lookupIdentObj(info, id); obj != nil && obj.Type() != nil {
		return obj.Type()
	}
	if st == nil {
		return nil
	}
	for i := 0; i < st.NumFields(); i++ {
		if st.Field(i).Name() == id.Name {
			return st.Field(i).Type()
		}
	}
	return nil
}

func isAllowedHTTPRequestCall(call *ast.CallExpr, info *types.Info) bool {
	if call == nil || info == nil || len(call.Args) != 1 || call.Ellipsis.IsValid() {
		return false
	}
	sel, ok := unwrapParens(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	selection, ok := info.Selections[sel]
	if !ok || selection == nil || selection.Kind() != types.MethodVal {
		return false
	}
	fn, ok := selection.Obj().(*types.Func)
	if !ok || fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != "net/http" {
		return false
	}
	recvBase := derefUnalias(selection.Recv())
	if fn.Name() == "Do" && isNamedType(recvBase, "net/http", "Client") {
		return true
	}
	if fn.Name() == "RoundTrip" && (isNamedType(recvBase, "net/http", "RoundTripper") || isNamedType(recvBase, "net/http", "Transport")) {
		return true
	}
	return false
}

func makeTypeAllocatesTarget(t types.Type, match func(types.Type) bool) bool {
	if t == nil {
		return false
	}
	switch u := types.Unalias(t).Underlying().(type) {
	case *types.Slice:
		return typeAllocatesTarget(u.Elem(), match, make(map[types.Type]bool))
	case *types.Map:
		return typeAllocatesTarget(u.Key(), match, make(map[types.Type]bool)) ||
			typeAllocatesTarget(u.Elem(), match, make(map[types.Type]bool))
	case *types.Chan:
		return typeAllocatesTarget(u.Elem(), match, make(map[types.Type]bool))
	}
	return false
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
	if fn, ok := obj.(*types.Func); ok && holdoutRunConfigMethods[fn.Name()] {
		if sig, ok := fn.Type().(*types.Signature); ok && sig.Recv() != nil {
			if isTargetNamedOrDefinedStruct(derefUnalias(sig.Recv().Type()), enginePkgPath, "RunConfig") {
				return fmt.Sprintf("%s.RunConfig.%s", enginePkgPath, fn.Name()), true
			}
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
	orig := field.Origin()
	for i := 0; i < st.NumFields(); i++ {
		if st.Field(i).Origin() == orig {
			return true
		}
	}
	return false
}

func isTargetNamedOrDefinedStruct(t types.Type, pkgPath, typeName string) bool {
	if t == nil {
		return false
	}
	t = types.Unalias(t)
	if isNamedType(t, pkgPath, typeName) {
		return true
	}
	st, ok := t.Underlying().(*types.Struct)
	if !ok || st.NumFields() == 0 {
		return false
	}
	return isStructFieldOf(st.Field(0), pkgPath, typeName)
}

func isUntypedNil(info *types.Info, expr ast.Expr) bool {
	if info == nil || expr == nil {
		return false
	}
	tv, ok := info.Types[expr]
	if !ok || !tv.IsNil() {
		return false
	}
	b, ok := tv.Type.(*types.Basic)
	return ok && b.Kind() == types.UntypedNil
}

func isReflectOrDecoderObj(obj types.Object) (string, bool) {
	if obj == nil || obj.Pkg() == nil {
		return "", false
	}
	if obj.Pkg().Path() == "reflect" {
		return "reflect." + obj.Name(), true
	}
	if isPkgScopeObj(obj, "encoding/json", "Unmarshal") {
		return "json.Unmarshal", true
	}
	if isPkgScopeObj(obj, "encoding/xml", "Unmarshal") {
		return "xml.Unmarshal", true
	}
	if fn, ok := obj.(*types.Func); ok {
		if sig, ok := fn.Type().(*types.Signature); ok && sig.Recv() != nil {
			recvType := derefUnalias(sig.Recv().Type())
			if isNamedType(recvType, "encoding/json", "Decoder") && fn.Name() == "Decode" {
				return "(*json.Decoder).Decode", true
			}
			if isNamedType(recvType, "encoding/xml", "Decoder") && (fn.Name() == "Decode" || fn.Name() == "DecodeElement") {
				return "(*xml.Decoder)." + fn.Name(), true
			}
			if isNamedType(recvType, "encoding/gob", "Decoder") && fn.Name() == "Decode" {
				return "(*gob.Decoder).Decode", true
			}
		}
	}
	return "", false
}

func typeAllocatesTarget(t types.Type, match func(types.Type) bool, visited map[types.Type]bool) bool {
	if t == nil {
		return false
	}
	t = types.Unalias(t)
	if visited[t] {
		return false
	}
	visited[t] = true
	if match(t) {
		return true
	}
	if tp, ok := t.(*types.TypeParam); ok {
		if iface, ok := types.Unalias(tp.Constraint()).Underlying().(*types.Interface); ok {
			for i := 0; i < iface.NumEmbeddeds(); i++ {
				if typeAllocatesConstraintTerm(iface.EmbeddedType(i), match, visited) {
					return true
				}
			}
		}
		return false
	}
	switch u := t.Underlying().(type) {
	case *types.Array:
		return u.Len() > 0 && typeAllocatesTarget(u.Elem(), match, visited)
	case *types.Struct:
		for i := 0; i < u.NumFields(); i++ {
			if typeAllocatesTarget(u.Field(i).Type(), match, visited) {
				return true
			}
		}
	}
	return false
}

func typeAllocatesConstraintTerm(t types.Type, match func(types.Type) bool, visited map[types.Type]bool) bool {
	if t == nil {
		return false
	}
	t = types.Unalias(t)
	if union, ok := t.(*types.Union); ok {
		for i := 0; i < union.Len(); i++ {
			if typeAllocatesTarget(union.Term(i).Type(), match, visited) {
				return true
			}
		}
		return false
	}
	return typeAllocatesTarget(t, match, visited)
}

func compositeLitZeroConstructsTarget(lit *ast.CompositeLit, baseType types.Type, info *types.Info, match func(types.Type) bool) bool {
	if baseType == nil {
		return false
	}
	baseType = types.Unalias(baseType)
	if match(baseType) {
		return true
	}
	switch u := baseType.Underlying().(type) {
	case *types.Struct:
		if !typeAllocatesTarget(baseType, match, make(map[types.Type]bool)) {
			return false
		}
		if len(lit.Elts) == 0 {
			return true
		}
		if _, isKV := lit.Elts[0].(*ast.KeyValueExpr); isKV {
			present := make(map[string]bool, len(lit.Elts))
			for _, elt := range lit.Elts {
				if kv, ok := elt.(*ast.KeyValueExpr); ok {
					if id, ok := kv.Key.(*ast.Ident); ok {
						present[id.Name] = true
					}
				}
			}
			for i := 0; i < u.NumFields(); i++ {
				fld := u.Field(i)
				if !present[fld.Name()] && typeAllocatesTarget(fld.Type(), match, make(map[types.Type]bool)) {
					return true
				}
			}
		}
		return false
	case *types.Array:
		if u.Len() <= 0 || !typeAllocatesTarget(u.Elem(), match, make(map[types.Type]bool)) {
			return false
		}
		populated, _ := compositeLitPopulatedIndices(lit, info)
		return int64(len(populated)) < u.Len()
	case *types.Slice:
		if !typeAllocatesTarget(u.Elem(), match, make(map[types.Type]bool)) {
			return false
		}
		populated, maxIdx := compositeLitPopulatedIndices(lit, info)
		return int64(len(populated)) < maxIdx+1
	}
	return false
}

func compositeLitPopulatedIndices(lit *ast.CompositeLit, info *types.Info) (map[int64]bool, int64) {
	populated := make(map[int64]bool, len(lit.Elts))
	nextIdx := int64(0)
	maxIdx := int64(-1)
	for _, elt := range lit.Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok && info != nil {
			if tv, ok := info.Types[kv.Key]; ok && tv.Value != nil {
				if idx, ok := constant.Int64Val(constant.ToInt(tv.Value)); ok && idx >= 0 {
					nextIdx = idx
				}
			}
		}
		populated[nextIdx] = true
		if nextIdx > maxIdx {
			maxIdx = nextIdx
		}
		nextIdx++
	}
	return populated, maxIdx
}

func typeTransitivelyContains(t types.Type, modulePath string, match func(types.Type) bool, visited map[types.Type]bool) bool {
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
				if typeTransitivelyContains(ta.At(i), modulePath, match, visited) {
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
	if match(t) {
		return true
	}
	if tp, ok := t.(*types.TypeParam); ok {
		if iface, ok := types.Unalias(tp.Constraint()).Underlying().(*types.Interface); ok {
			for i := 0; i < iface.NumEmbeddeds(); i++ {
				if typeTransitivelyContains(iface.EmbeddedType(i), modulePath, match, visited) {
					return true
				}
			}
		}
		return false
	}
	if named, ok := t.(*types.Named); ok {
		if ta := named.TypeArgs(); ta != nil {
			for i := 0; i < ta.Len(); i++ {
				if typeTransitivelyContains(ta.At(i), modulePath, match, visited) {
					return true
				}
			}
		}
	}
	switch u := t.Underlying().(type) {
	case *types.Pointer:
		return typeTransitivelyContains(u.Elem(), modulePath, match, visited)
	case *types.Slice:
		return typeTransitivelyContains(u.Elem(), modulePath, match, visited)
	case *types.Array:
		return typeTransitivelyContains(u.Elem(), modulePath, match, visited)
	case *types.Map:
		return typeTransitivelyContains(u.Key(), modulePath, match, visited) || typeTransitivelyContains(u.Elem(), modulePath, match, visited)
	case *types.Chan:
		return typeTransitivelyContains(u.Elem(), modulePath, match, visited)
	case *types.Tuple:
		for i := 0; i < u.Len(); i++ {
			if typeTransitivelyContains(u.At(i).Type(), modulePath, match, visited) {
				return true
			}
		}
	case *types.Struct:
		for i := 0; i < u.NumFields(); i++ {
			fld := u.Field(i)
			if fld.Exported() || fld.Pkg() == nil || fld.Pkg().Path() == modulePath || strings.HasPrefix(fld.Pkg().Path(), modulePath+"/") {
				if typeTransitivelyContains(fld.Type(), modulePath, match, visited) {
					return true
				}
			}
		}
	case *types.Union:
		for i := 0; i < u.Len(); i++ {
			if typeTransitivelyContains(u.Term(i).Type(), modulePath, match, visited) {
				return true
			}
		}
	}
	return false
}

func unwrapParens(expr ast.Expr) ast.Expr {
	for {
		p, ok := expr.(*ast.ParenExpr)
		if !ok {
			return expr
		}
		expr = p.X
	}
}

func lookupIdentObj(info *types.Info, id *ast.Ident) types.Object {
	if info == nil || id == nil {
		return nil
	}
	if obj := info.Defs[id]; obj != nil {
		return obj
	}
	return info.Uses[id]
}

func resolveCalleeObj(obj types.Object, aliased map[types.Object]types.Object) types.Object {
	seen := make(map[types.Object]bool)
	for obj != nil && !seen[obj] {
		seen[obj] = true
		next, ok := aliased[obj]
		if !ok || next == nil {
			break
		}
		obj = next
	}
	return obj
}

func collectExprTypes(expr ast.Expr, info *types.Info, varAssigned map[types.Object][]types.Type) []types.Type {
	if expr == nil || info == nil {
		return nil
	}
	var out []types.Type
	for expr != nil {
		if tv, ok := info.Types[expr]; ok && tv.Type != nil {
			out = append(out, tv.Type)
		}
		switch e := expr.(type) {
		case *ast.ParenExpr:
			expr = e.X
			continue
		case *ast.CallExpr:
			if tv, ok := info.Types[e.Fun]; ok && tv.IsType() && len(e.Args) == 1 {
				expr = e.Args[0]
				continue
			}
		case *ast.UnaryExpr:
			if e.Op == token.AND && varAssigned != nil {
				if id, ok := unwrapParens(e.X).(*ast.Ident); ok {
					if obj := lookupIdentObj(info, id); obj != nil {
						out = append(out, varAssigned[obj]...)
					}
				}
			}
		case *ast.Ident:
			if varAssigned != nil {
				if obj := lookupIdentObj(info, e); obj != nil {
					out = append(out, varAssigned[obj]...)
				}
			}
		}
		break
	}
	return out
}

func extractCalleeIdent(expr ast.Expr) *ast.Ident {
	for {
		switch e := expr.(type) {
		case *ast.ParenExpr:
			expr = e.X
		case *ast.IndexExpr:
			expr = e.X
		case *ast.IndexListExpr:
			expr = e.X
		default:
			switch x := expr.(type) {
			case *ast.SelectorExpr:
				return x.Sel
			case *ast.Ident:
				return x
			}
			return nil
		}
	}
}

func httpRequestFieldName(expr ast.Expr, info *types.Info) (string, bool) {
	for {
		p, ok := expr.(*ast.ParenExpr)
		if !ok {
			break
		}
		expr = p.X
	}
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	if selection, ok := info.Selections[sel]; ok && selection.Kind() == types.FieldVal {
		if v, ok := selection.Obj().(*types.Var); ok && v.IsField() && isStructFieldOf(v, "net/http", "Request") {
			return v.Name(), true
		}
	}
	if v, ok := info.Uses[sel.Sel].(*types.Var); ok && v.IsField() && isStructFieldOf(v, "net/http", "Request") {
		return v.Name(), true
	}
	return "", false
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
