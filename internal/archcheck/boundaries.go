package archcheck

import (
	"fmt"
	"go/ast"
	"go/token"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

type boundaryChecker struct {
	fset       *token.FileSet
	unit       *pkgUnit
	modulePath string
	policy     *Policy
	out        []Violation
}

var (
	boundaryLocalIPCUnixSymbols = map[string]bool{
		"GetsockoptXucred": true,
		"Xucred":           true,
		"SOL_LOCAL":        true,
		"LOCAL_PEERCRED":   true,
	}
	boundaryFloatTypeNames = map[string]bool{
		"float32":    true,
		"float64":    true,
		"complex64":  true,
		"complex128": true,
	}
	boundaryTimeClockNames = map[string]bool{
		"Now":   true,
		"Since": true,
		"Until": true,
	}
)

func checkProdBoundaries(fset *token.FileSet, u *pkgUnit, modulePath string, policy *Policy) []Violation {
	bc := boundaryChecker{
		fset:       fset,
		unit:       u,
		modulePath: modulePath,
		policy:     policy,
	}
	buildSet := make(map[*ast.File]bool, len(u.files))
	for _, f := range u.files {
		buildSet[f] = true
	}
	for idx, f := range u.allFiles {
		filePath := u.allPaths[idx]
		bc.checkFileImports(f, filePath)
		bc.checkFileAST(f, filePath)
		if !buildSet[f] {
			bc.checkNonBuildAST(f, filePath)
		}
	}
	return bc.out
}

func (bc *boundaryChecker) emit(file string, line int, rule, msg string) {
	bc.out = append(bc.out, Violation{File: file, Line: line, Rule: rule, Msg: msg})
}

func (bc *boundaryChecker) checkFileImports(f *ast.File, filePath string) {
	for _, impSpec := range f.Imports {
		impPath, err := strconv.Unquote(impSpec.Path.Value)
		if err != nil {
			continue
		}
		line := bc.fset.Position(impSpec.Pos()).Line
		bc.checkForbiddenImport(filePath, line, impPath)
		bc.checkEffectImport(filePath, line, impPath)
		bc.checkInternalDep(filePath, line, impPath)
	}
}

func (bc *boundaryChecker) checkForbiddenImport(filePath string, line int, impPath string) {
	if impPath == "unsafe" {
		bc.emit(filePath, line, "forbid_unsafe", "unsafe package is forbidden")
	}
	if impPath == "reflect" || strings.HasPrefix(impPath, "reflect/") {
		bc.emit(filePath, line, "forbid_reflect", "reflect package is forbidden in production code")
	}
	if impPath == "testing" || strings.HasPrefix(impPath, "testing/") {
		bc.emit(filePath, line, "prod_no_testing", "production code must not import testing")
	}
}

func (bc *boundaryChecker) checkEffectImport(filePath string, line int, impPath string) {
	mod := bc.unit.modName
	hasNetRead := hasNetReadEff(bc.policy, mod)
	isLocalIPC := bc.policy.AllowedCaps[mod]["local_ipc"]
	if isNetImport(impPath) && (!isLocalIPC || impPath != "net") && !hasNetRead {
		bc.emit(filePath, line, "effect_net", fmt.Sprintf("module %s is not allowed net effect (%s)", mod, impPath))
	}
	hasNetWrite := bc.policy.AllowedCaps[mod]["live_order_submit"] || bc.policy.AllowedEff[mod]["exec_net"]
	if isRPCOrSMTPImport(impPath) && !hasNetWrite {
		bc.emit(filePath, line, "cap_live_order_submit", fmt.Sprintf("module %s may not import %s without live_order_submit capability", mod, impPath))
	}
	if isProcessImport(impPath) && !bc.policy.AllowedEff[mod]["process"] {
		bc.emit(filePath, line, "effect_process", fmt.Sprintf("module %s is not allowed process effect (%s)", mod, impPath))
	}
	if isEnvImport(impPath) && !bc.policy.AllowedEff[mod]["env"] {
		bc.emit(filePath, line, "effect_env", fmt.Sprintf("module %s is not allowed env effect (%s)", mod, impPath))
	}
	if isTxSignBoundaryImport(impPath) && !bc.policy.AllowedCaps[mod]["tx_sign"] {
		bc.emit(filePath, line, "cap_tx_sign", fmt.Sprintf("module %s may not import %s without tx_sign capability", mod, impPath))
	}
}

func isTxSignBoundaryImport(impPath string) bool {
	return impPath == "crypto/ecdsa" ||
		impPath == "crypto/elliptic" ||
		impPath == "github.com/decred/dcrd/dcrec/secp256k1/v4" ||
		strings.HasPrefix(impPath, "github.com/decred/dcrd/dcrec/secp256k1/v4/") ||
		impPath == "golang.org/x/crypto/sha3" ||
		strings.HasPrefix(impPath, "golang.org/x/crypto/sha3/")
}

func (bc *boundaryChecker) checkInternalDep(filePath string, line int, impPath string) {
	if impPath != bc.modulePath && !strings.HasPrefix(impPath, bc.modulePath+"/") {
		return
	}
	depMod, ok := bc.policy.ModuleForPackage(bc.modulePath, impPath)
	if !ok {
		bc.emit(filePath, line, "unknown_dep", fmt.Sprintf("unknown internal dependency %s", impPath))
		return
	}
	if depMod != bc.unit.modName && !bc.policy.AllowedDeps[bc.unit.modName][depMod] {
		bc.emit(filePath, line, "disallowed_dep", fmt.Sprintf("%s may not depend on %s", bc.unit.modName, depMod))
	}
}

func (bc *boundaryChecker) checkFileAST(f *ast.File, filePath string) {
	ast.Inspect(f, func(n ast.Node) bool {
		if x, ok := n.(*ast.FuncDecl); ok && strings.HasPrefix(x.Name.Name, "ForTest") {
			bc.emit(filePath, bc.fset.Position(x.Pos()).Line, "prod_no_fortest", fmt.Sprintf("test hook %s is forbidden in production code", x.Name.Name))
		}
		return true
	})
}

type nonBuildAliases struct {
	unix map[string]bool
	time map[string]bool
	rand map[string]bool
}

func (bc *boundaryChecker) checkNonBuildAST(f *ast.File, filePath string) {
	mod := bc.unit.modName
	aliases := collectNonBuildAliases(f)
	if !bc.policy.FloatAllowed[mod] {
		bc.checkNonBuildFloatAST(f, filePath)
	}
	if bc.policy.AllowedCaps[mod]["local_ipc"] && len(aliases.unix) > 0 {
		bc.checkNonBuildLocalIPCAST(f, filePath, aliases.unix)
	}
	isStrat := bc.unit.importPath == bc.modulePath+"/cmd/parangsae" && isStrategyFilePath(filePath)
	if bc.policy.NoClockWallModules[mod] || isStrat {
		bc.checkNonBuildClockWallAST(f, filePath, aliases, isStrat)
	}
}

func collectNonBuildAliases(f *ast.File) nonBuildAliases {
	out := nonBuildAliases{
		unix: make(map[string]bool),
		time: make(map[string]bool),
		rand: make(map[string]bool),
	}
	for _, impSpec := range f.Imports {
		impPath, err := strconv.Unquote(impSpec.Path.Value)
		if err != nil {
			continue
		}
		alias := path.Base(impPath)
		if impSpec.Name != nil {
			alias = impSpec.Name.Name
		}
		if alias == "_" || alias == "." {
			continue
		}
		recordNonBuildAlias(impPath, alias, &out)
	}
	return out
}

func recordNonBuildAlias(impPath, alias string, out *nonBuildAliases) {
	switch impPath {
	case "golang.org/x/sys/unix":
		out.unix[alias] = true
	case "time":
		out.time[alias] = true
	case "math/rand", "math/rand/v2", "crypto/rand":
		out.rand[alias] = true
	}
}

func (bc *boundaryChecker) checkNonBuildFloatAST(f *ast.File, filePath string) {
	mod := bc.unit.modName
	selFields := make(map[*ast.Ident]bool)
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			if x.Sel != nil {
				selFields[x.Sel] = true
			}
		case *ast.BasicLit:
			if x.Kind == token.FLOAT {
				bc.emit(filePath, bc.fset.Position(x.Pos()).Line, "no_float", fmt.Sprintf("floating-point literal %s is forbidden in module %s", x.Value, mod))
			}
		case *ast.Ident:
			if !selFields[x] && boundaryFloatTypeNames[x.Name] {
				bc.emit(filePath, bc.fset.Position(x.Pos()).Line, "no_float", fmt.Sprintf("floating-point type %s is forbidden in module %s", x.Name, mod))
			}
		}
		return true
	})
}

func (bc *boundaryChecker) checkNonBuildLocalIPCAST(f *ast.File, filePath string, unixAliases map[string]bool) {
	mod := bc.unit.modName
	ast.Inspect(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok || sel.Sel == nil {
			return true
		}
		id, ok := sel.X.(*ast.Ident)
		if ok && unixAliases[id.Name] && !boundaryLocalIPCUnixSymbols[sel.Sel.Name] {
			bc.emit(filePath, bc.fset.Position(sel.Pos()).Line, "cap_local_ipc", fmt.Sprintf("module %s may not reference unix.%s under local_ipc", mod, sel.Sel.Name))
		}
		return true
	})
}

func (bc *boundaryChecker) checkNonBuildClockWallAST(f *ast.File, filePath string, aliases nonBuildAliases, isStrat bool) {
	bc.checkNonBuildClockWallImports(f, filePath, isStrat)
	if isStrat {
		bc.checkNonBuildStrategyInit(f, filePath)
	}
	ast.Inspect(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok || sel.Sel == nil {
			return true
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok {
			return true
		}
		if aliases.time[id.Name] && boundaryTimeClockNames[sel.Sel.Name] {
			bc.emit(filePath, bc.fset.Position(sel.Pos()).Line, "no_clock_wall", fmt.Sprintf("wall-clock call time.%s is forbidden", sel.Sel.Name))
		}
		if aliases.rand[id.Name] {
			bc.emit(filePath, bc.fset.Position(sel.Pos()).Line, "no_clock_wall", fmt.Sprintf("non-deterministic rand reference %s.%s is forbidden", id.Name, sel.Sel.Name))
		}
		return true
	})
}

func (bc *boundaryChecker) checkNonBuildClockWallImports(f *ast.File, filePath string, isStrat bool) {
	for _, impSpec := range f.Imports {
		impPath, err := strconv.Unquote(impSpec.Path.Value)
		if err != nil {
			continue
		}
		line := bc.fset.Position(impSpec.Pos()).Line
		if isForbiddenRandImport(impPath) || (isStrat && isForbiddenStrategyImport(impPath)) {
			bc.emit(filePath, line, "no_clock_wall", fmt.Sprintf("forbidden deterministic-guard import %s", impPath))
		}
	}
}

func (bc *boundaryChecker) checkNonBuildStrategyInit(f *ast.File, filePath string) {
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if ok && fd.Recv == nil && fd.Name != nil && fd.Name.Name == "init" {
			bc.emit(filePath, bc.fset.Position(fd.Pos()).Line, "no_clock_wall", "init() is forbidden in strategy_*.go")
		}
	}
}

func isStrategyFilePath(filePath string) bool {
	base := filepath.Base(filePath)
	return strings.HasPrefix(base, "strategy_") && strings.HasSuffix(base, ".go") && !strings.HasSuffix(base, "_test.go")
}

func isForbiddenRandImport(impPath string) bool {
	return impPath == "math/rand" || impPath == "math/rand/v2" || impPath == "crypto/rand"
}

func isForbiddenStrategyImport(impPath string) bool {
	return impPath == "os" || impPath == "net" || impPath == "net/http" || strings.HasPrefix(impPath, "net/http/")
}
