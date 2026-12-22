package archcheck

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"strings"
)

func (c *typeCheckCtx) checkUses() {
	for ident, obj := range c.info.Uses {
		if obj == nil {
			continue
		}
		if _, isPkg := obj.(*types.PkgName); isPkg {
			continue
		}
		c.checkUseObj(ident, obj)
	}
}

func (c *typeCheckCtx) checkUseObj(ident *ast.Ident, obj types.Object) {
	pos := c.fset.Position(ident.Pos())
	if obj.Pkg() != nil && (obj.Pkg().Path() == "reflect" || strings.HasPrefix(obj.Pkg().Path(), "reflect/")) {
		c.emit(pos, "forbid_reflect", fmt.Sprintf("reflect reference %s.%s is forbidden in production code", obj.Pkg().Path(), obj.Name()))
	}
	if obj.Pkg() != nil && obj.Parent() == obj.Pkg().Scope() {
		c.checkUsePkgScope(pos, ident, obj)
	}
	if !c.allowLiveSubmit {
		c.checkUseLiveSubmitMethod(pos, obj)
	}
	if !c.allowHoldoutRead {
		if sym, banned := isHoldoutProtectedObj(obj, c.enginePkgPath); banned {
			c.emit(pos, "cap_holdout_read", fmt.Sprintf("module %s may not reference %s without holdout_read capability", c.unit.modName, sym))
		}
	}
}

func (c *typeCheckCtx) checkUsePkgScope(pos token.Position, ident *ast.Ident, obj types.Object) {
	pkgPath := obj.Pkg().Path()
	name := obj.Name()
	if !c.allowNet && pkgPath == "syscall" && syscallNetCalls[name] {
		c.emit(pos, "effect_net", fmt.Sprintf("module %s is not allowed net effect (syscall.%s)", c.unit.modName, name))
	}
	if !c.allowProc && isDisallowedProcessCall(pkgPath, name) {
		c.emit(pos, "effect_process", fmt.Sprintf("module %s is not allowed process effect (%s.%s)", c.unit.modName, pkgPath, name))
	}
	if !c.allowEnv && isDisallowedEnvCall(pkgPath, name) {
		c.emit(pos, "effect_env", fmt.Sprintf("module %s is not allowed env effect (%s.%s)", c.unit.modName, pkgPath, name))
	}
	if !c.allowFSW && isDisallowedFSWriteCall(pkgPath, name) {
		c.emit(pos, "effect_fs_write", fmt.Sprintf("module %s is not allowed fs_write effect (%s.%s)", c.unit.modName, pkgPath, name))
	}
	if !c.allowLiveSubmit {
		c.checkUseLiveSubmitPkg(pos, ident, obj)
	}
}

func isDisallowedProcessCall(pkgPath, name string) bool {
	return (pkgPath == "os" && osProcessCalls[name]) || (pkgPath == "syscall" && syscallProcessCalls[name])
}

func isDisallowedEnvCall(pkgPath, name string) bool {
	return (pkgPath == "os" && osEnvCalls[name]) ||
		(pkgPath == "syscall" && syscallEnvCalls[name]) ||
		pkgPath == "os/user" ||
		strings.HasPrefix(pkgPath, "os/user/") ||
		(pkgPath == "net/http" && name == "ProxyFromEnvironment")
}

func isDisallowedFSWriteCall(pkgPath, name string) bool {
	return (pkgPath == "os" && osFSWriteCalls[name]) || (pkgPath == "syscall" && syscallFSWriteCalls[name])
}

func (c *typeCheckCtx) checkUseLiveSubmitPkg(pos token.Position, ident *ast.Ident, obj types.Object) {
	pkgPath := obj.Pkg().Path()
	name := obj.Name()
	if isRPCOrSMTPImport(pkgPath) {
		c.emit(pos, "cap_live_order_submit", fmt.Sprintf("module %s may not use %s.%s without live_order_submit capability", c.unit.modName, pkgPath, name))
	}
	if pkgPath == "net/http" && (name == "Post" || name == "PostForm" || name == "ReadRequest") {
		c.emit(pos, "cap_live_order_submit", fmt.Sprintf("module %s may not call http.%s without live_order_submit capability", c.unit.modName, name))
	}
	if pkgPath == "net/http" && (name == "NewRequest" || name == "NewRequestWithContext") && !c.allowedNewReqIdents[ident] {
		c.emit(pos, "cap_live_order_submit", fmt.Sprintf("module %s may only call http.%s with compile-time constant GET method and untyped nil body", c.unit.modName, name))
	}
	if isRawDialCall(pkgPath, name) {
		c.emit(pos, "cap_live_order_submit", fmt.Sprintf("module %s may not use raw dialer %s.%s without live_order_submit capability", c.unit.modName, pkgPath, name))
	}
	if (pkgPath == "net" || pkgPath == "crypto/tls") && name == "Dialer" {
		c.emit(pos, "cap_live_order_submit", fmt.Sprintf("module %s may not reference %s.%s without live_order_submit capability", c.unit.modName, pkgPath, name))
	}
}

func isRawDialCall(pkgPath, name string) bool {
	return (pkgPath == "net" && netDialCalls[name]) ||
		(pkgPath == "crypto/tls" && tlsDialCalls[name]) ||
		(pkgPath == "syscall" && syscallDialSendCalls[name])
}

func (c *typeCheckCtx) checkUseLiveSubmitMethod(pos token.Position, obj types.Object) {
	fn, ok := obj.(*types.Func)
	if !ok {
		return
	}
	sig, ok := fn.Type().(*types.Signature)
	if !ok || sig.Recv() == nil {
		return
	}
	recvType := derefUnalias(sig.Recv().Type())
	if isNamedType(recvType, "net/http", "Client") && (fn.Name() == "Post" || fn.Name() == "PostForm") {
		c.emit(pos, "cap_live_order_submit", fmt.Sprintf("module %s may not call (*http.Client).%s without live_order_submit capability", c.unit.modName, fn.Name()))
	}
	if isDialerNamedType(recvType) && (fn.Name() == "Dial" || fn.Name() == "DialContext") {
		c.emit(pos, "cap_live_order_submit", fmt.Sprintf("module %s may not call Dialer.%s without live_order_submit capability", c.unit.modName, fn.Name()))
	}
}

func isDialerNamedType(t types.Type) bool {
	return isNamedType(t, "net", "Dialer") || isNamedType(t, "crypto/tls", "Dialer")
}

func (c *typeCheckCtx) checkSelections() {
	for selExpr, sel := range c.info.Selections {
		if sel == nil || sel.Obj() == nil {
			continue
		}
		pos := c.fset.Position(selExpr.Pos())
		c.checkSelectionReflect(pos, sel)
		c.checkSelectionFSWrite(pos, sel)
		c.checkSelectionLiveSubmit(pos, sel)
		c.checkSelectionHoldout(pos, sel)
	}
}

func (c *typeCheckCtx) checkSelectionReflect(pos token.Position, sel *types.Selection) {
	pkg := sel.Obj().Pkg()
	if pkg == nil {
		return
	}
	if pkg.Path() == "reflect" || strings.HasPrefix(pkg.Path(), "reflect/") {
		c.emit(pos, "forbid_reflect", fmt.Sprintf("reflect selection %s.%s is forbidden in production code", pkg.Path(), sel.Obj().Name()))
	}
}

func (c *typeCheckCtx) checkSelectionFSWrite(pos token.Position, sel *types.Selection) {
	if c.allowFSW {
		return
	}
	owner := selectionOwner(sel)
	name := sel.Obj().Name()
	if isNamedType(owner, "os", "File") && osFileFSWriteMethods[name] {
		c.emit(pos, "effect_fs_write", fmt.Sprintf("module %s is not allowed fs_write effect ((*os.File).%s)", c.unit.modName, name))
	}
	if isNamedType(owner, "os", "Root") && osRootFSWriteMethods[name] {
		c.emit(pos, "effect_fs_write", fmt.Sprintf("module %s is not allowed fs_write effect ((*os.Root).%s)", c.unit.modName, name))
	}
}

func (c *typeCheckCtx) checkSelectionLiveSubmit(pos token.Position, sel *types.Selection) {
	if c.allowLiveSubmit {
		return
	}
	owner := selectionOwner(sel)
	name := sel.Obj().Name()
	isHTTPTransport := isNamedType(owner, "net/http", "Transport")
	if v, ok := sel.Obj().(*types.Var); ok && v.IsField() && isStructFieldOf(v, "net/http", "Transport") {
		isHTTPTransport = true
	}
	if isHTTPTransport && httpTransportDialFields[name] {
		c.emit(pos, "cap_live_order_submit", fmt.Sprintf("module %s may not access net/http.Transport.%s without live_order_submit capability", c.unit.modName, name))
	}
	if matchRawDialer(owner) && (name == "Dial" || name == "DialContext") {
		c.emit(pos, "cap_live_order_submit", fmt.Sprintf("module %s may not access Dialer.%s without live_order_submit capability", c.unit.modName, name))
	}
}

func (c *typeCheckCtx) checkSelectionHoldout(pos token.Position, sel *types.Selection) {
	if c.allowHoldoutRead {
		return
	}
	if sym, banned := isHoldoutProtectedObj(sel.Obj(), c.enginePkgPath); banned {
		c.emit(pos, "cap_holdout_read", fmt.Sprintf("module %s may not select %s without holdout_read capability", c.unit.modName, sym))
		return
	}
	recvBase := derefUnalias(sel.Recv())
	if isNamedType(recvBase, c.enginePkgPath, "HoldoutUnlockToken") || isNamedType(recvBase, c.enginePkgPath, "HoldoutSession") {
		c.emit(pos, "cap_holdout_read", fmt.Sprintf("module %s may not select on %s without holdout_read capability", c.unit.modName, recvBase.String()))
	}
}
