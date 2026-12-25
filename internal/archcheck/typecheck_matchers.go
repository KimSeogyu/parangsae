package archcheck

import (
	"go/ast"
	"go/types"
	"strings"
)

func matchHTTPRequest(t types.Type) bool {
	return isTargetNamedOrDefinedStruct(t, "net/http", "Request")
}

func matchRawDialer(t types.Type) bool {
	return isTargetNamedOrDefinedStruct(t, "net", "Dialer") ||
		isTargetNamedOrDefinedStruct(t, "crypto/tls", "Dialer")
}

func matchOSFile(t types.Type) bool {
	return isTargetNamedOrDefinedStruct(t, "os", "File")
}

func matchOSRoot(t types.Type) bool {
	return isTargetNamedOrDefinedStruct(t, "os", "Root")
}

func (c *typeCheckCtx) matchCausal(t types.Type) bool {
	return isTargetNamedOrDefinedStruct(t, c.timelinePkgPath, "Causal")
}

func (c *typeCheckCtx) matchHoldoutToken(t types.Type) bool {
	return isTargetNamedOrDefinedStruct(t, c.forwardPkgPath, "HoldoutUnlockToken")
}

func (c *typeCheckCtx) matchHoldout(t types.Type) bool {
	return c.matchHoldoutToken(t)
}

func (c *typeCheckCtx) containsProtected(t types.Type, match func(types.Type) bool) bool {
	return typeTransitivelyContains(t, c.modulePath, match, make(map[types.Type]bool))
}

func isStdStreamExpr(info *types.Info, expr ast.Expr) bool {
	if info == nil || expr == nil {
		return false
	}
	sel, ok := unwrapParens(expr).(*ast.SelectorExpr)
	if !ok || sel.Sel == nil {
		return false
	}
	xIdent, ok := unwrapParens(sel.X).(*ast.Ident)
	if !ok {
		return false
	}
	pkgName, ok := lookupIdentObj(info, xIdent).(*types.PkgName)
	if !ok || pkgName.Imported() == nil || pkgName.Imported().Path() != "os" {
		return false
	}
	obj := lookupIdentObj(info, sel.Sel)
	return isPkgScopeObj(obj, "os", "Stdout") || isPkgScopeObj(obj, "os", "Stderr")
}

func isFacadeCausalSlot(targetType types.Type, facadePkgPath string) bool {
	if targetType == nil || facadePkgPath == "" {
		return false
	}
	named, ok := types.Unalias(targetType).(*types.Named)
	if !ok {
		return false
	}
	if _, isIface := named.Underlying().(*types.Interface); !isIface {
		return false
	}
	obj := named.Origin().Obj()
	if obj == nil || obj.Pkg() == nil || obj.Pkg().Path() != facadePkgPath {
		return false
	}
	return obj.Name() == "Causal" || obj.Name() == "CausalFact"
}

func isErrNewOrErrorfCall(info *types.Info, expr ast.Expr) bool {
	if info == nil || expr == nil {
		return false
	}
	call, ok := unwrapParens(expr).(*ast.CallExpr)
	if !ok {
		return false
	}
	cid := extractCalleeIdent(call.Fun)
	if cid == nil {
		return false
	}
	obj := info.Uses[cid]
	return isPkgScopeObj(obj, "errors", "New") || isPkgScopeObj(obj, "fmt", "Errorf")
}

func isGuaranteedNonNilErrExpr(info *types.Info, expr ast.Expr, sentinels, mutated map[types.Object]bool) bool {
	if info == nil || expr == nil {
		return false
	}
	inner := unwrapParens(expr)
	if isErrNewOrErrorfCall(info, inner) {
		return true
	}
	id, ok := inner.(*ast.Ident)
	if !ok {
		return false
	}
	obj := lookupIdentObj(info, id)
	return obj != nil && sentinels[obj] && !mutated[obj]
}

func isZeroCausalLit(lit *ast.CompositeLit, info *types.Info, matchCausal func(types.Type) bool) bool {
	if lit == nil || info == nil || len(lit.Elts) != 0 {
		return false
	}
	tv, ok := info.Types[lit]
	if !ok || tv.Type == nil {
		return false
	}
	return matchCausal(derefUnalias(tv.Type))
}

func isLocalIPCRecv(t types.Type) bool {
	if t == nil {
		return false
	}
	for _, name := range []string{"UnixConn", "UnixListener", "UnixAddr", "Conn", "Listener", "Addr", "OpError", "Error"} {
		if isNamedType(t, "net", name) {
			return true
		}
	}
	return false
}

func isAllowedLocalIPCSelection(sel *types.Selection) bool {
	if sel == nil || sel.Obj() == nil || sel.Obj().Pkg() == nil {
		return true
	}
	pkgPath := sel.Obj().Pkg().Path()
	owner := selectionOwner(sel)
	recvBase := derefUnalias(sel.Recv())
	name := sel.Obj().Name()
	if pkgPath == "net" {
		if isNamedType(owner, "net", "UnixConn") && name == "SyscallConn" {
			return true
		}
		return isLocalIPCRecv(recvBase) || isLocalIPCRecv(owner)
	}
	if pkgPath == "golang.org/x/sys/unix" {
		return localIPCAllowedUnixSymbols[name] ||
			isNamedType(owner, "golang.org/x/sys/unix", "Xucred") ||
			isNamedType(recvBase, "golang.org/x/sys/unix", "Xucred")
	}
	return true
}

func isFloatBasicKind(k types.BasicKind) bool {
	return k == types.Float32 || k == types.Float64 || k == types.UntypedFloat ||
		k == types.Complex64 || k == types.Complex128 || k == types.UntypedComplex
}

func isAllowedClockWallInitCall(fn *types.Func, mod, importPath string) bool {
	if isPkgScopeObj(fn, "errors", "New") || isPkgScopeObj(fn, "time", "FixedZone") || isPkgScopeObj(fn, mod+"/internal/timeline", "MakeDate") || isPkgScopeObj(fn, mod+"/internal/fixed", "MustBps") || isPkgScopeObj(fn, mod+"/internal/event", "NewFormLabel") {
		return true
	}
	sig, ok := fn.Type().(*types.Signature)
	return ok && sig.Recv() == nil && fn.Pkg() != nil && fn.Pkg().Path() == importPath && strings.HasPrefix(fn.Name(), "build")
}

func isLazyPatternType(t types.Type, lazyPkg string) bool {
	if t == nil {
		return false
	}
	t = types.Unalias(t)
	if ptr, ok := t.(*types.Pointer); ok {
		t = types.Unalias(ptr.Elem())
	}
	return isNamedType(t, lazyPkg, "Pattern")
}

func isLazyPatternArg(info *types.Info, obj types.Object, expr ast.Expr, lazyPkg string) (ast.Expr, bool) {
	if obj == nil || !isLazyPatternType(obj.Type(), lazyPkg) {
		return nil, false
	}
	return isLazyPatternCall(info, expr, lazyPkg)
}

func isLazyPatternCall(info *types.Info, expr ast.Expr, lazyPkg string) (ast.Expr, bool) {
	call, ok := unwrapParens(expr).(*ast.CallExpr)
	if !ok || call.Ellipsis.IsValid() || len(call.Args) != 1 {
		return nil, false
	}
	cid := extractCalleeIdent(call.Fun)
	if cid == nil {
		return nil, false
	}
	fn, ok := info.Uses[cid].(*types.Func)
	if !ok || !isPkgScopeObj(fn, lazyPkg, "LazyPattern") {
		return nil, false
	}
	return call.Args[0], true
}
