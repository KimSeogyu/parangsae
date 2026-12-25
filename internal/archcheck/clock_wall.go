package archcheck

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"strconv"
	"strings"
)

type clockVarEntry struct {
	obj   types.Object
	name  string
	expr  ast.Expr
	pos   token.Position
	state uint8
}

type clockWallChecker struct {
	ctx       *typeCheckCtx
	wholeUnit bool
	pkgVars   map[types.Object]*clockVarEntry
	allVars   []*clockVarEntry
	funcDecls map[*types.Func]*ast.FuncDecl
	roCache   map[*types.Func]bool
	out       []Violation
}

func checkClockWall(ctx *typeCheckCtx) []Violation {
	wholeUnit := ctx.policy.NoClockWallModules[ctx.unit.modName]
	if !wholeUnit && ctx.unit.importPath != ctx.modulePath+"/cmd/parangsae" {
		return nil
	}
	cw := &clockWallChecker{
		ctx: ctx, wholeUnit: wholeUnit,
		pkgVars: make(map[types.Object]*clockVarEntry),
		roCache: make(map[*types.Func]bool),
	}
	for idx, f := range ctx.unit.files {
		if wholeUnit || isStrategyFilePath(ctx.unit.filePaths[idx]) {
			cw.scanTargetFile(f)
		}
	}
	for _, entry := range cw.allVars {
		cw.validateVar(entry)
	}
	if len(cw.pkgVars) == 0 {
		return cw.out
	}
	cw.funcDecls = collectPkgFuncDecls(cw.ctx.info, ctx.unit.files)
	for _, f := range ctx.unit.files {
		ast.Inspect(f, func(n ast.Node) bool {
			cw.checkMutateNode(n, nil, make(map[*types.Func]bool))
			return true
		})
	}
	return cw.out
}

func (cw *clockWallChecker) emit(pos token.Position, msg string) {
	cw.out = append(cw.out, Violation{File: pos.Filename, Line: pos.Line, Rule: "no_clock_wall", Msg: msg})
}

func (cw *clockWallChecker) scanTargetFile(f *ast.File) {
	for _, impSpec := range f.Imports {
		if impPath, err := strconv.Unquote(impSpec.Path.Value); err == nil && (isForbiddenRandImport(impPath) || (!cw.wholeUnit && isForbiddenStrategyImport(impPath))) {
			cw.emit(cw.ctx.fset.Position(impSpec.Pos()), fmt.Sprintf("forbidden deterministic-guard import %s", impPath))
		}
	}
	for _, decl := range f.Decls {
		cw.scanTargetDecl(decl)
	}
	ast.Inspect(f, cw.inspectClockIdent)
}

func (cw *clockWallChecker) scanTargetDecl(decl ast.Decl) {
	if fd, ok := decl.(*ast.FuncDecl); ok && !cw.wholeUnit && fd.Recv == nil && fd.Name != nil && fd.Name.Name == "init" {
		cw.emit(cw.ctx.fset.Position(fd.Pos()), "init() is forbidden in strategy_*.go")
		return
	}
	if gd, ok := decl.(*ast.GenDecl); ok && gd.Tok == token.VAR {
		for _, spec := range gd.Specs {
			if vs, ok := spec.(*ast.ValueSpec); ok {
				cw.collectValueSpec(vs)
			}
		}
	}
}

func (cw *clockWallChecker) inspectClockIdent(n ast.Node) bool {
	id, ok := n.(*ast.Ident)
	if !ok {
		return true
	}
	obj := cw.ctx.info.Uses[id]
	if obj == nil || obj.Pkg() == nil {
		return true
	}
	pkgPath := obj.Pkg().Path()
	if pkgPath == "time" && boundaryTimeClockNames[obj.Name()] && obj.Parent() == obj.Pkg().Scope() {
		cw.emit(cw.ctx.fset.Position(id.Pos()), fmt.Sprintf("wall-clock reference time.%s is forbidden", obj.Name()))
	}
	if isForbiddenRandImport(pkgPath) {
		cw.emit(cw.ctx.fset.Position(id.Pos()), fmt.Sprintf("non-deterministic rand reference %s.%s is forbidden", pkgPath, obj.Name()))
	}
	return true
}

func (cw *clockWallChecker) collectValueSpec(vs *ast.ValueSpec) {
	lazyPkg := cw.ctx.modulePath + "/internal/event"
	if len(vs.Values) == 0 {
		if t := lookupTypeExpr(cw.ctx.info, vs.Type); t != nil && isNamedType(types.Unalias(t), lazyPkg, "LazyPattern") {
			return
		}
		for _, id := range vs.Names {
			cw.emit(cw.ctx.fset.Position(id.Pos()), fmt.Sprintf("uninitialized package-level var %s is forbidden", id.Name))
		}
		return
	}
	if len(vs.Values) != len(vs.Names) {
		cw.emit(cw.ctx.fset.Position(vs.Pos()), "multi-value package-level var initialization is forbidden")
		return
	}
	for i, id := range vs.Names {
		obj := cw.ctx.info.Defs[id]
		entry := &clockVarEntry{obj: obj, name: id.Name, expr: vs.Values[i], pos: cw.ctx.fset.Position(id.Pos())}
		cw.allVars = append(cw.allVars, entry)
		if id.Name != "_" && obj != nil && !isNamedType(types.Unalias(obj.Type()), lazyPkg, "LazyPattern") {
			cw.pkgVars[obj] = entry
		}
	}
}

func (cw *clockWallChecker) validateVar(entry *clockVarEntry) bool {
	if entry.state != 0 {
		return entry.state == 2
	}
	entry.state = 1
	if cw.isPureInitExpr(entry.expr) {
		entry.state = 2
		return true
	}
	entry.state = 3
	cw.emit(entry.pos, fmt.Sprintf("package-level var %s must have a pure read-only initializer", entry.name))
	return false
}

func (cw *clockWallChecker) isPureInitExpr(expr ast.Expr) bool {
	switch x := unwrapParens(expr).(type) {
	case *ast.BasicLit:
		return true
	case *ast.Ident:
		return cw.isPureIdent(x)
	case *ast.SelectorExpr:
		obj := cw.ctx.info.Uses[x.Sel]
		_, isConst := obj.(*types.Const)
		v, isVar := obj.(*types.Var)
		return isConst || (isVar && v.IsField() && cw.isPureInitExpr(x.X))
	case *ast.UnaryExpr:
		return x.Op != token.AND && x.Op != token.ARROW && cw.isPureInitExpr(x.X)
	case *ast.BinaryExpr:
		return cw.isPureInitExpr(x.X) && cw.isPureInitExpr(x.Y)
	case *ast.CompositeLit:
		return cw.isPureCompositeLit(x)
	case *ast.CallExpr:
		return cw.isPureCallExpr(x)
	}
	return false
}

func (cw *clockWallChecker) isPureIdent(id *ast.Ident) bool {
	switch o := cw.ctx.info.Uses[id].(type) {
	case *types.Const, *types.Nil:
		return true
	case *types.Func:
		sig, ok := o.Type().(*types.Signature)
		return ok && sig.Recv() == nil && o.Pkg() != nil && o.Pkg().Path() == cw.ctx.unit.importPath
	case *types.Var:
		entry := cw.pkgVars[o]
		return entry != nil && cw.validateVar(entry)
	}
	return false
}

func (cw *clockWallChecker) isPureCompositeLit(lit *ast.CompositeLit) bool {
	for _, elt := range lit.Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			if (!isStructFieldIdent(cw.ctx.info, kv.Key) && !cw.isPureInitExpr(kv.Key)) || !cw.isPureInitExpr(kv.Value) {
				return false
			}
		} else if !cw.isPureInitExpr(elt) {
			return false
		}
	}
	return true
}

func (cw *clockWallChecker) isPureCallExpr(call *ast.CallExpr) bool {
	if tv, ok := cw.ctx.info.Types[call.Fun]; ok && tv.IsType() {
		return len(call.Args) == 1 && cw.isPureInitExpr(call.Args[0])
	}
	cid := extractCalleeIdent(call.Fun)
	fn, ok := cw.ctx.info.Uses[cid].(*types.Func)
	if cid == nil || !ok || !cw.isAllowedInitCall(fn) {
		return false
	}
	for _, arg := range call.Args {
		if !cw.isPureInitExpr(arg) {
			return false
		}
	}
	return true
}

func (cw *clockWallChecker) isAllowedInitCall(fn *types.Func) bool {
	mod := cw.ctx.modulePath
	if isPkgScopeObj(fn, "errors", "New") || isPkgScopeObj(fn, "time", "FixedZone") || isPkgScopeObj(fn, mod+"/internal/timeline", "MakeDate") || isPkgScopeObj(fn, mod+"/internal/fixed", "MustBps") || isPkgScopeObj(fn, mod+"/internal/event", "NewFormLabel") {
		return true
	}
	sig, ok := fn.Type().(*types.Signature)
	return ok && sig.Recv() == nil && fn.Pkg() != nil && fn.Pkg().Path() == cw.ctx.unit.importPath && strings.HasPrefix(fn.Name(), "build")
}

func (cw *clockWallChecker) reportMutate(target types.Object, pos token.Pos, msg string) bool {
	if target == nil {
		cw.emit(cw.ctx.fset.Position(pos), msg)
	}
	return true
}

func (cw *clockWallChecker) checkMutateNode(n ast.Node, target types.Object, visiting map[*types.Func]bool) bool {
	switch x := n.(type) {
	case *ast.AssignStmt:
		return cw.checkAssignMutate(x.Lhs, x.Rhs, target)
	case *ast.RangeStmt:
		return x.Tok == token.ASSIGN && cw.checkAssignMutate([]ast.Expr{x.Key, x.Value}, nil, target)
	case *ast.IncDecStmt:
		if obj := cw.matchingRootObj(x.X, target); obj != nil {
			return cw.reportMutate(target, x.Pos(), fmt.Sprintf("mutation of read-only package-level var %s is forbidden", obj.Name()))
		}
	case *ast.UnaryExpr:
		if obj := cw.matchingRootObj(x.X, target); x.Op == token.AND && obj != nil {
			return cw.reportMutate(target, x.Pos(), fmt.Sprintf("address-of read-only package-level var %s is forbidden", obj.Name()))
		}
	case *ast.CallExpr:
		return cw.checkCallMutate(x, target)
	case *ast.ReturnStmt:
		return target != nil && anyBareIdentObj(cw.ctx.info, x.Results, target)
	case *ast.SelectorExpr:
		return cw.checkPtrMethodMutate(x, target, visiting)
	}
	return false
}

func (cw *clockWallChecker) checkAssignMutate(lhsList, rhsList []ast.Expr, target types.Object) bool {
	for _, lhs := range lhsList {
		if obj := cw.matchingRootObj(lhs, target); obj != nil {
			return cw.reportMutate(target, lhs.Pos(), fmt.Sprintf("mutation of read-only package-level var %s is forbidden", obj.Name()))
		}
	}
	return target != nil && anyBareIdentObj(cw.ctx.info, rhsList, target)
}

func (cw *clockWallChecker) checkCallMutate(x *ast.CallExpr, target types.Object) bool {
	if name, arg0, ok := mutatingBuiltinTarget(cw.ctx.info, x); ok {
		if obj := cw.matchingRootObj(arg0, target); obj != nil {
			return cw.reportMutate(target, x.Pos(), fmt.Sprintf("builtin %s mutation of read-only package-level var %s is forbidden", name, obj.Name()))
		}
	}
	return target != nil && anyBareIdentObj(cw.ctx.info, x.Args, target)
}

func (cw *clockWallChecker) checkPtrMethodMutate(selExpr *ast.SelectorExpr, target types.Object, visiting map[*types.Func]bool) bool {
	sel := cw.ctx.info.Selections[selExpr]
	if sel == nil || sel.Kind() != types.MethodVal {
		return false
	}
	obj := cw.matchingRootObj(selExpr.X, target)
	fn, ok := sel.Obj().(*types.Func)
	if obj == nil || !ok || !isPtrReceiverMethod(fn) || cw.isReadOnlyPtrMethod(fn, visiting) {
		return false
	}
	return cw.reportMutate(target, selExpr.Pos(), fmt.Sprintf("mutating method call (%s).%s on read-only package-level var is forbidden", obj.Name(), fn.Name()))
}

func (cw *clockWallChecker) matchingRootObj(expr ast.Expr, target types.Object) types.Object {
	if id := rootExprIdent(expr); id != nil {
		obj := cw.ctx.info.Uses[id]
		if (target != nil && obj == target) || (target == nil && cw.pkgVars[obj] != nil) {
			return obj
		}
	}
	return nil
}

func (cw *clockWallChecker) isReadOnlyPtrMethod(fn *types.Func, visiting map[*types.Func]bool) bool {
	if cached, ok := cw.roCache[fn]; ok || visiting[fn] {
		return !ok || cached
	}
	decl := cw.funcDecls[fn]
	if decl == nil || decl.Body == nil {
		return false
	}
	recvObj := funcDeclRecvObj(cw.ctx.info, decl)
	if recvObj == nil {
		cw.roCache[fn] = true
		return true
	}
	visiting[fn] = true
	ro := true
	ast.Inspect(decl.Body, func(n ast.Node) bool {
		if ro && cw.checkMutateNode(n, recvObj, visiting) {
			ro = false
		}
		return ro
	})
	delete(visiting, fn)
	cw.roCache[fn] = ro
	return ro
}
