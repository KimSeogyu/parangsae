package archcheck

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"strconv"
	"strings"
)

func (c *typeCheckCtx) checkUses() {
	if !c.allowNetRead {
		c.checkExtNetImports()
	}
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

func (c *typeCheckCtx) isBlockedExtNetPkg(pkgPath string) bool {
	if c.allowNetRead || !c.extUsesNet[pkgPath] {
		return false
	}
	return !c.allowLocalIPC || pkgPath != "golang.org/x/sys/unix"
}

func (c *typeCheckCtx) checkExtNetImports() {
	for _, f := range c.unit.files {
		for _, impSpec := range f.Imports {
			impPath, err := strconv.Unquote(impSpec.Path.Value)
			if err != nil {
				continue
			}
			if c.isBlockedExtNetPkg(impPath) {
				c.emit(c.fset.Position(impSpec.Pos()), "effect_market_net", fmt.Sprintf("module %s is not allowed market_net effect (external package %s)", c.unit.modName, impPath))
			}
		}
	}
}

func (c *typeCheckCtx) checkUseObj(ident *ast.Ident, obj types.Object) {
	pos := c.fset.Position(ident.Pos())
	if pkg := obj.Pkg(); pkg != nil {
		c.checkUsePkgAccess(pos, ident, obj, pkg)
	}
	if !c.allowNetWrite {
		c.checkUseLiveSubmitMethod(pos, obj)
	}
	if !c.allowHoldoutMint && isPkgScopeObj(obj, c.forwardPkgPath, "NewHoldoutUnlockToken") {
		c.emit(pos, "cap_holdout_mint", fmt.Sprintf("module %s may not reference %s.NewHoldoutUnlockToken without holdout_mint capability", c.unit.modName, c.forwardPkgPath))
	}
	if !c.allowHoldoutRead {
		if sym, banned := isHoldoutProtectedObj(obj, c.forwardPkgPath, c.parquetPkgPath); banned {
			c.emit(pos, "cap_holdout_read", fmt.Sprintf("module %s may not reference %s without holdout_read capability", c.unit.modName, sym))
		}
	}
}

func (c *typeCheckCtx) checkUsePkgAccess(pos token.Position, ident *ast.Ident, obj types.Object, pkg *types.Package) {
	pkgPath := pkg.Path()
	if pkgPath == "reflect" || strings.HasPrefix(pkgPath, "reflect/") {
		c.emit(pos, "forbid_reflect", fmt.Sprintf("reflect reference %s.%s is forbidden in production code", pkgPath, obj.Name()))
	}
	if c.isBlockedExtNetPkg(pkgPath) {
		c.emit(pos, "effect_market_net", fmt.Sprintf("module %s is not allowed market_net effect (%s.%s)", c.unit.modName, pkgPath, obj.Name()))
	}
	if !c.allowTxSign && isTxSignImport(pkgPath) {
		c.emit(pos, "cap_tx_sign", fmt.Sprintf("module %s may not reference %s.%s without tx_sign capability", c.unit.modName, pkgPath, obj.Name()))
	}
	if obj.Parent() == pkg.Scope() {
		c.checkUsePkgScope(pos, ident, obj)
	}
}

func (c *typeCheckCtx) checkUsePkgScope(pos token.Position, ident *ast.Ident, obj types.Object) {
	pkgPath := obj.Pkg().Path()
	name := obj.Name()
	if !c.allowNetRead && pkgPath == "syscall" && syscallNetCalls[name] {
		c.emit(pos, "effect_market_net", fmt.Sprintf("module %s is not allowed market_net effect (syscall.%s)", c.unit.modName, name))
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
	c.checkUseFSWriteBypass(pos, pkgPath, name)
	c.checkUseTimelineCaps(pos, obj)
	if c.allowLocalIPC && !c.allowNetRead {
		c.checkUseLocalIPCPkg(pos, ident, pkgPath, name)
	}
	if !c.allowNetWrite {
		c.checkUseLiveSubmitPkg(pos, ident, obj)
	}
}

func (c *typeCheckCtx) checkUseFSWriteBypass(pos token.Position, pkgPath, name string) {
	if !c.allowFSW && pkgPath == c.forwardPkgPath && forwardFSWriteCalls[name] {
		c.emit(pos, "effect_fs_write", fmt.Sprintf("module %s is not allowed fs_write effect (%s.%s)", c.unit.modName, pkgPath, name))
	}
	if pkgPath == c.secretsPkgPath && name == "WriteTokenCacheFile" && c.unit.modName != "internal/venue/kis" {
		c.emit(pos, "effect_fs_write", fmt.Sprintf("module %s may not call %s.WriteTokenCacheFile (restricted to internal/venue/kis)", c.unit.modName, pkgPath))
	}
}

func (c *typeCheckCtx) checkUseTimelineCaps(pos token.Position, obj types.Object) {
	if c.unit.modName == "internal/timeline" {
		return
	}
	if !c.allowFactSeal && isPkgScopeObj(obj, c.timelinePkgPath, "SealFact") {
		c.emit(pos, "cap_fact_seal", fmt.Sprintf("module %s may not call %s.SealFact without fact_seal capability", c.unit.modName, c.timelinePkgPath))
	}
	if !c.allowCausalCombinator && isPkgScopeObj(obj, c.timelinePkgPath, "SealDerived") {
		c.emit(pos, "cap_causal_combinator", fmt.Sprintf("module %s may not call %s.SealDerived without causal_combinator capability", c.unit.modName, c.timelinePkgPath))
	}
}

func (c *typeCheckCtx) checkUseLocalIPCPkg(pos token.Position, ident *ast.Ident, pkgPath, name string) {
	if pkgPath == "net" {
		if !localIPCAllowedNetSymbols[name] {
			c.emit(pos, "cap_local_ipc", fmt.Sprintf("module %s may not use net.%s under local_ipc capability", c.unit.modName, name))
			return
		}
		if (name == "ListenUnix" || name == "DialUnix" || name == "ResolveUnixAddr") && !c.allowedLocalIPCIdents[ident] {
			c.emit(pos, "cap_local_ipc", fmt.Sprintf("module %s may only call net.%s with compile-time constant \"unix\" network", c.unit.modName, name))
		}
	}
	if pkgPath == "golang.org/x/sys/unix" && !localIPCAllowedUnixSymbols[name] {
		c.emit(pos, "cap_local_ipc", fmt.Sprintf("module %s may not use unix.%s under local_ipc capability", c.unit.modName, name))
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
		c.emit(pos, "effect_exec_net", fmt.Sprintf("module %s may not use %s.%s without exec_net effect", c.unit.modName, pkgPath, name))
	}
	c.checkUseLiveSubmitHTTP(pos, ident, pkgPath, name)
	c.checkUseLiveSubmitDial(pos, ident, pkgPath, name)
}

func (c *typeCheckCtx) checkUseLiveSubmitHTTP(pos token.Position, ident *ast.Ident, pkgPath, name string) {
	if pkgPath != "net/http" {
		return
	}
	if name == "Post" || name == "PostForm" || name == "ReadRequest" {
		c.emit(pos, "effect_exec_net", fmt.Sprintf("module %s may not call http.%s without exec_net effect", c.unit.modName, name))
	}
	if (name == "NewRequest" || name == "NewRequestWithContext") && !c.allowedNewReqIdents[ident] {
		c.emit(pos, "effect_exec_net", fmt.Sprintf("module %s may only call http.%s with compile-time constant GET method and untyped nil body", c.unit.modName, name))
	}
}

func (c *typeCheckCtx) checkUseLiveSubmitDial(pos token.Position, ident *ast.Ident, pkgPath, name string) {
	isLocalDialUnix := pkgPath == "net" && name == "DialUnix" && c.allowLocalIPC && c.allowedLocalIPCIdents[ident]
	if isRawDialCall(pkgPath, name) && !isLocalDialUnix {
		c.emit(pos, "effect_exec_net", fmt.Sprintf("module %s may not use raw dialer %s.%s without exec_net effect", c.unit.modName, pkgPath, name))
	}
	if (pkgPath == "net" || pkgPath == "crypto/tls") && name == "Dialer" {
		c.emit(pos, "effect_exec_net", fmt.Sprintf("module %s may not reference %s.%s without exec_net effect", c.unit.modName, pkgPath, name))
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
		c.emit(pos, "effect_exec_net", fmt.Sprintf("module %s may not call (*http.Client).%s without exec_net effect", c.unit.modName, fn.Name()))
	}
	if isDialerNamedType(recvType) && (fn.Name() == "Dial" || fn.Name() == "DialContext") {
		c.emit(pos, "effect_exec_net", fmt.Sprintf("module %s may not call Dialer.%s without exec_net effect", c.unit.modName, fn.Name()))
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
		c.checkSelectionExtNetAndTxSign(pos, sel)
		c.checkSelectionLocalIPC(pos, sel)
		c.checkSelectionFSWrite(pos, selExpr, sel)
		c.checkSelectionLiveSubmit(pos, sel)
		c.checkSelectionHoldout(pos, sel)
	}
}

func (c *typeCheckCtx) checkSelectionExtNetAndTxSign(pos token.Position, sel *types.Selection) {
	pkg := sel.Obj().Pkg()
	if pkg == nil {
		return
	}
	pkgPath := pkg.Path()
	if c.isBlockedExtNetPkg(pkgPath) {
		c.emit(pos, "effect_market_net", fmt.Sprintf("module %s is not allowed market_net effect (%s.%s)", c.unit.modName, pkgPath, sel.Obj().Name()))
	}
	if !c.allowTxSign && isTxSignImport(pkgPath) {
		c.emit(pos, "cap_tx_sign", fmt.Sprintf("module %s may not select %s.%s without tx_sign capability", c.unit.modName, pkgPath, sel.Obj().Name()))
	}
}

func (c *typeCheckCtx) checkSelectionLocalIPC(pos token.Position, sel *types.Selection) {
	if !c.allowLocalIPC || c.allowNetRead {
		return
	}
	if !isAllowedLocalIPCSelection(sel) {
		c.emit(pos, "cap_local_ipc", fmt.Sprintf("module %s may not select %s.%s under local_ipc capability", c.unit.modName, sel.Obj().Pkg().Path(), sel.Obj().Name()))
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

func (c *typeCheckCtx) checkSelectionFSWrite(pos token.Position, selExpr *ast.SelectorExpr, sel *types.Selection) {
	if c.allowFSW {
		return
	}
	owner := selectionOwner(sel)
	name := sel.Obj().Name()
	if isNamedType(owner, "os", "File") && osFileFSWriteMethods[name] {
		if isStdStreamExpr(c.info, selExpr.X) {
			return
		}
		c.emit(pos, "effect_fs_write", fmt.Sprintf("module %s is not allowed fs_write effect ((*os.File).%s)", c.unit.modName, name))
	}
	if isNamedType(owner, "os", "Root") && osRootFSWriteMethods[name] {
		c.emit(pos, "effect_fs_write", fmt.Sprintf("module %s is not allowed fs_write effect ((*os.Root).%s)", c.unit.modName, name))
	}
}

func (c *typeCheckCtx) checkSelectionLiveSubmit(pos token.Position, sel *types.Selection) {
	if c.allowNetWrite {
		return
	}
	owner := selectionOwner(sel)
	name := sel.Obj().Name()
	isHTTPTransport := isNamedType(owner, "net/http", "Transport")
	if v, ok := sel.Obj().(*types.Var); ok && v.IsField() && isStructFieldOf(v, "net/http", "Transport") {
		isHTTPTransport = true
	}
	if isHTTPTransport && httpTransportDialFields[name] {
		c.emit(pos, "effect_exec_net", fmt.Sprintf("module %s may not access net/http.Transport.%s without exec_net effect", c.unit.modName, name))
	}
	if matchRawDialer(owner) && (name == "Dial" || name == "DialContext") {
		c.emit(pos, "effect_exec_net", fmt.Sprintf("module %s may not access Dialer.%s without exec_net effect", c.unit.modName, name))
	}
}

func (c *typeCheckCtx) checkSelectionHoldout(pos token.Position, sel *types.Selection) {
	if c.allowHoldoutRead {
		return
	}
	if sym, banned := isHoldoutProtectedObj(sel.Obj(), c.forwardPkgPath, c.parquetPkgPath); banned {
		c.emit(pos, "cap_holdout_read", fmt.Sprintf("module %s may not select %s without holdout_read capability", c.unit.modName, sym))
		return
	}
	recvBase := derefUnalias(sel.Recv())
	if isNamedType(recvBase, c.forwardPkgPath, "HoldoutUnlockToken") {
		c.emit(pos, "cap_holdout_read", fmt.Sprintf("module %s may not select on %s without holdout_read capability", c.unit.modName, recvBase.String()))
		return
	}
	if sel.Obj().Name() == "OpenHoldout" && isHoldoutFactoryReceiver(recvBase, c.forwardPkgPath, c.parquetPkgPath) {
		c.emit(pos, "cap_holdout_read", fmt.Sprintf("module %s may not select OpenHoldout on %s without holdout_read capability", c.unit.modName, recvBase.String()))
	}
}
