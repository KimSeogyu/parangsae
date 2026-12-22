package archcheck

import (
	"fmt"
	"go/ast"
	"go/token"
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

func checkProdBoundaries(fset *token.FileSet, u *pkgUnit, modulePath string, policy *Policy) []Violation {
	bc := boundaryChecker{
		fset:       fset,
		unit:       u,
		modulePath: modulePath,
		policy:     policy,
	}
	for idx, f := range u.files {
		filePath := u.filePaths[idx]
		bc.checkFileImports(f, filePath)
		bc.checkFileAST(f, filePath)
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
	if isNetImport(impPath) && !bc.policy.AllowedEff[mod]["net"] {
		bc.emit(filePath, line, "effect_net", fmt.Sprintf("module %s is not allowed net effect (%s)", mod, impPath))
	}
	if isRPCOrSMTPImport(impPath) && !bc.policy.AllowedCaps[mod]["live_order_submit"] {
		bc.emit(filePath, line, "cap_live_order_submit", fmt.Sprintf("module %s may not import %s without live_order_submit capability", mod, impPath))
	}
	if isProcessImport(impPath) && !bc.policy.AllowedEff[mod]["process"] {
		bc.emit(filePath, line, "effect_process", fmt.Sprintf("module %s is not allowed process effect (%s)", mod, impPath))
	}
	if isEnvImport(impPath) && !bc.policy.AllowedEff[mod]["env"] {
		bc.emit(filePath, line, "effect_env", fmt.Sprintf("module %s is not allowed env effect (%s)", mod, impPath))
	}
}

func (bc *boundaryChecker) checkInternalDep(filePath string, line int, impPath string) {
	if !strings.HasPrefix(impPath, bc.modulePath+"/") {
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
		switch x := n.(type) {
		case *ast.FuncDecl:
			if strings.HasPrefix(x.Name.Name, "ForTest") {
				bc.emit(filePath, bc.fset.Position(x.Pos()).Line, "prod_no_fortest", fmt.Sprintf("test hook %s is forbidden in production code", x.Name.Name))
			}
		case *ast.CompositeLit:
			if bc.unit.modName != "internal/timeline" && isCausalTypeExpr(x.Type) {
				bc.emit(filePath, bc.fset.Position(x.Pos()).Line, "causal_sealed", "Causal values may only be constructed inside internal/timeline")
			}
		}
		return true
	})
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
