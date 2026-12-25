package archcheck

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
)

func (c *typeCheckCtx) walkCallExpr(x *ast.CallExpr) {
	if tv, ok := c.info.Types[x.Fun]; ok && tv.IsType() {
		if len(x.Args) == 1 && isInterfaceSlot(tv.Type) {
			c.emitInterfaceFlowViolations(interfaceFlowCheck{
				pos:        c.fset.Position(x.Pos()),
				targetType: tv.Type,
				argTypes:   collectExprTypes(x.Args[0], c.info, c.varAssignedTypes),
				expr:       x.Args[0],
				sinkDesc:   "interface conversion",
			})
		}
		return
	}
	if cid := extractCalleeIdent(x.Fun); cid != nil {
		c.checkCallCallee(x, cid)
	}
	c.checkCallHTTPRequestArgs(x)
	c.checkCallInterfaceArgs(x)
}

func (c *typeCheckCtx) checkCallCallee(x *ast.CallExpr, cid *ast.Ident) {
	obj := c.info.Uses[cid]
	resolvedObj := resolveCalleeObj(obj, c.aliasedCallee)
	c.recordAllowedNewRequest(x, cid, obj)
	c.recordAllowedLocalIPC(x, cid, obj)
	if b, ok := resolvedObj.(*types.Builtin); ok {
		c.checkBuiltinCall(x, b.Name())
	}
	if calleeName, ok := isReflectOrDecoderObj(resolvedObj); ok {
		c.checkReflectOrDecoderCall(x, cid, calleeName)
	}
}

func (c *typeCheckCtx) recordAllowedNewRequest(x *ast.CallExpr, cid *ast.Ident, obj types.Object) {
	if c.allowNetWrite {
		return
	}
	if !isPkgScopeObj(obj, "net/http", "NewRequest") && !isPkgScopeObj(obj, "net/http", "NewRequestWithContext") {
		return
	}
	methodIdx, bodyIdx := 0, 2
	if obj.Name() == "NewRequestWithContext" {
		methodIdx, bodyIdx = 1, 3
	}
	if x.Ellipsis.IsValid() || len(x.Args) <= bodyIdx {
		return
	}
	tv, ok := c.info.Types[x.Args[methodIdx]]
	if !ok || tv.Value == nil || tv.Value.Kind() != constant.String {
		return
	}
	method := constant.StringVal(tv.Value)
	if method == "GET" && isUntypedNil(c.info, x.Args[bodyIdx]) {
		c.allowedNewReqIdents[cid] = true
		return
	}
	if c.allowReadRPCPost && method == "POST" && !isUntypedNil(c.info, x.Args[bodyIdx]) {
		c.allowedNewReqIdents[cid] = true
	}
}

func (c *typeCheckCtx) recordAllowedLocalIPC(x *ast.CallExpr, cid *ast.Ident, obj types.Object) {
	if !c.allowLocalIPC {
		return
	}
	if !isPkgScopeObj(obj, "net", "ListenUnix") &&
		!isPkgScopeObj(obj, "net", "DialUnix") &&
		!isPkgScopeObj(obj, "net", "ResolveUnixAddr") {
		return
	}
	if x.Ellipsis.IsValid() || len(x.Args) < 1 {
		return
	}
	tv, ok := c.info.Types[x.Args[0]]
	if !ok || tv.Value == nil || tv.Value.Kind() != constant.String {
		return
	}
	if constant.StringVal(tv.Value) == "unix" {
		c.allowedLocalIPCIdents[cid] = true
	}
}

func (c *typeCheckCtx) checkBuiltinCall(x *ast.CallExpr, name string) {
	switch name {
	case "new":
		c.checkBuiltinNew(x)
	case "make":
		c.checkBuiltinMake(x)
	case "clear":
		c.checkBuiltinClear(x)
	}
}

func (c *typeCheckCtx) checkBuiltinNew(x *ast.CallExpr) {
	tv, ok := c.info.Types[x]
	if !ok || tv.Type == nil {
		return
	}
	ptr, ok := types.Unalias(tv.Type).(*types.Pointer)
	if !ok {
		return
	}
	pos := c.fset.Position(x.Pos())
	elem := ptr.Elem()
	c.checkAllocatedTarget(pos, elem, "allocate")
}

func (c *typeCheckCtx) checkBuiltinMake(x *ast.CallExpr) {
	tv, ok := c.info.Types[x]
	if !ok || tv.Type == nil {
		return
	}
	pos := c.fset.Position(x.Pos())
	if c.unit.modName != "internal/timeline" && makeTypeAllocatesTarget(tv.Type, c.matchCausal) {
		c.emit(pos, "causal_sealed", "Causal values may only be constructed inside internal/timeline")
	}
	if !c.allowHoldoutRead && makeTypeAllocatesTarget(tv.Type, c.matchHoldoutTokenOrSession) {
		c.emit(pos, "cap_holdout_read", fmt.Sprintf("module %s may not allocate holdout token/session without holdout_read capability", c.unit.modName))
	}
	if !c.allowNetWrite && makeTypeAllocatesTarget(tv.Type, matchHTTPRequest) {
		c.emit(pos, "cap_live_order_submit", fmt.Sprintf("module %s may not allocate net/http.Request without live_order_submit capability", c.unit.modName))
	}
}

func (c *typeCheckCtx) checkBuiltinClear(x *ast.CallExpr) {
	if len(x.Args) != 1 {
		return
	}
	argTv, ok := c.info.Types[x.Args[0]]
	if !ok || argTv.Type == nil {
		return
	}
	sl, isSlice := types.Unalias(argTv.Type).Underlying().(*types.Slice)
	if !isSlice {
		return
	}
	pos := c.fset.Position(x.Pos())
	elem := sl.Elem()
	if c.unit.modName != "internal/timeline" && typeAllocatesTarget(elem, c.matchCausal, make(map[types.Type]bool)) {
		c.emit(pos, "causal_sealed", "Causal slice clear zeroing is forbidden outside internal/timeline")
	}
	if !c.allowHoldoutRead && typeAllocatesTarget(elem, c.matchHoldoutTokenOrSession, make(map[types.Type]bool)) {
		c.emit(pos, "cap_holdout_read", fmt.Sprintf("module %s may not clear holdout token/session slice without holdout_read capability", c.unit.modName))
	}
	if !c.allowNetWrite && typeAllocatesTarget(elem, matchHTTPRequest, make(map[types.Type]bool)) {
		c.emit(pos, "cap_live_order_submit", fmt.Sprintf("module %s may not clear net/http.Request slice without live_order_submit capability", c.unit.modName))
	}
}

func (c *typeCheckCtx) checkAllocatedTarget(pos token.Position, elem types.Type, verb string) {
	if c.unit.modName != "internal/timeline" && typeAllocatesTarget(elem, c.matchCausal, make(map[types.Type]bool)) {
		c.emit(pos, "causal_sealed", "Causal values may only be constructed inside internal/timeline")
	}
	if !c.allowHoldoutRead && typeAllocatesTarget(elem, c.matchHoldoutTokenOrSession, make(map[types.Type]bool)) {
		c.emit(pos, "cap_holdout_read", fmt.Sprintf("module %s may not %s holdout token/session without holdout_read capability", c.unit.modName, verb))
	}
	if !c.allowNetWrite && typeAllocatesTarget(elem, matchHTTPRequest, make(map[types.Type]bool)) {
		c.emit(pos, "cap_live_order_submit", fmt.Sprintf("module %s may not %s net/http.Request without live_order_submit capability", c.unit.modName, verb))
	}
}

func (c *typeCheckCtx) checkReflectOrDecoderCall(x *ast.CallExpr, cid *ast.Ident, calleeName string) {
	var inspectTypes []types.Type
	for _, arg := range x.Args {
		inspectTypes = append(inspectTypes, collectExprTypes(arg, c.info, c.varAssignedTypes)...)
	}
	if inst, ok := c.info.Instances[cid]; ok && inst.TypeArgs != nil {
		for i := 0; i < inst.TypeArgs.Len(); i++ {
			inspectTypes = append(inspectTypes, inst.TypeArgs.At(i))
		}
	}
	c.emitInterfaceFlowViolations(interfaceFlowCheck{
		pos:      c.fset.Position(x.Pos()),
		argTypes: inspectTypes,
		sinkDesc: calleeName,
	})
}

func (c *typeCheckCtx) checkCallHTTPRequestArgs(x *ast.CallExpr) {
	if c.allowNetWrite || isAllowedHTTPRequestCall(x, c.info) {
		return
	}
	pos := c.fset.Position(x.Pos())
	for _, arg := range x.Args {
		for _, argType := range collectExprTypes(arg, c.info, c.varAssignedTypes) {
			if c.containsProtected(argType, matchHTTPRequest) {
				c.emit(pos, "cap_live_order_submit", fmt.Sprintf("module %s may not pass net/http.Request as call argument without live_order_submit capability", c.unit.modName))
			}
		}
	}
}

func (c *typeCheckCtx) checkCallInterfaceArgs(x *ast.CallExpr) {
	fnTv, ok := c.info.Types[x.Fun]
	if !ok || fnTv.Type == nil {
		return
	}
	sig, isSig := types.Unalias(fnTv.Type).Underlying().(*types.Signature)
	if !isSig {
		return
	}
	if c.checkCallTupleArgs(x, sig) {
		return
	}
	for i, arg := range x.Args {
		isEllipsis := x.Ellipsis.IsValid() && i == len(x.Args)-1
		paramT := signatureParamType(sig, i, isEllipsis)
		if !paramAcceptsInterface(paramT, isEllipsis) {
			continue
		}
		targetT := unwrapVariadicTarget(paramT, isEllipsis)
		c.emitInterfaceFlowViolations(interfaceFlowCheck{
			pos:        c.fset.Position(arg.Pos()),
			targetType: targetT,
			argTypes:   collectExprTypes(arg, c.info, c.varAssignedTypes),
			expr:       arg,
			sinkDesc:   "interface parameter",
		})
	}
}

func (c *typeCheckCtx) checkCallTupleArgs(x *ast.CallExpr, sig *types.Signature) bool {
	if len(x.Args) != 1 || x.Ellipsis.IsValid() {
		return false
	}
	tup := c.exprTupleType(x.Args[0])
	if tup == nil {
		return false
	}
	pos := c.fset.Position(x.Pos())
	for i := 0; i < tup.Len(); i++ {
		if paramT := signatureParamType(sig, i, false); isInterfaceSlot(paramT) {
			c.emitInterfaceFlowViolations(interfaceFlowCheck{
				pos:        pos,
				targetType: paramT,
				argTypes:   []types.Type{tup.At(i).Type()},
				sinkDesc:   "interface parameter",
			})
		}
	}
	return true
}

func unwrapVariadicTarget(paramT types.Type, isEllipsis bool) types.Type {
	if !isEllipsis || paramT == nil {
		return paramT
	}
	if sl, ok := types.Unalias(paramT).Underlying().(*types.Slice); ok {
		return sl.Elem()
	}
	return paramT
}
