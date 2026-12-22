package archcheck

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
)

func ifaceRisksFSWrite(target types.Type, methods map[string]bool) bool {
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

func (c *typeCheckCtx) emitFSWriteInterfaceViolations(pos token.Position, targetType types.Type, exprTypes []types.Type, sinkDesc string) {
	if c.allowFSW {
		return
	}
	risksFile := ifaceRisksFSWrite(targetType, osFileFSWriteMethods)
	risksRoot := ifaceRisksFSWrite(targetType, osRootFSWriteMethods)
	if !risksFile && !risksRoot {
		return
	}
	for _, argType := range exprTypes {
		if risksFile && c.containsProtected(argType, matchOSFile) {
			c.emit(pos, "effect_fs_write", fmt.Sprintf("module %s is not allowed fs_write effect (*os.File to %s)", c.unit.modName, sinkDesc))
		}
		if risksRoot && c.containsProtected(argType, matchOSRoot) {
			c.emit(pos, "effect_fs_write", fmt.Sprintf("module %s is not allowed fs_write effect (*os.Root to %s)", c.unit.modName, sinkDesc))
		}
	}
}

func (c *typeCheckCtx) emitInterfaceFlowViolations(pos token.Position, targetType types.Type, exprTypes []types.Type, sinkDesc string) {
	c.emitFSWriteInterfaceViolations(pos, targetType, exprTypes, sinkDesc)
	for _, argType := range exprTypes {
		c.emitSingleInterfaceFlow(pos, argType, sinkDesc)
	}
}

func (c *typeCheckCtx) emitSingleInterfaceFlow(pos token.Position, argType types.Type, sinkDesc string) {
	if !c.allowLiveSubmit && c.containsProtected(argType, matchHTTPRequest) {
		c.emit(pos, "cap_live_order_submit", fmt.Sprintf("module %s may not pass or assign net/http.Request to %s without live_order_submit capability", c.unit.modName, sinkDesc))
	}
	if !c.allowLiveSubmit && c.containsProtected(argType, matchRawDialer) {
		c.emit(pos, "cap_live_order_submit", fmt.Sprintf("module %s may not pass or assign raw dialer to %s without live_order_submit capability", c.unit.modName, sinkDesc))
	}
	if c.unit.modName != "internal/timeline" && c.containsProtected(argType, c.matchCausal) {
		c.emit(pos, "causal_sealed", fmt.Sprintf("module %s may not pass or assign timeline.Causal to %s outside internal/timeline", c.unit.modName, sinkDesc))
	}
	if !c.allowHoldoutRead && c.containsProtected(argType, c.matchHoldout) {
		c.emit(pos, "cap_holdout_read", fmt.Sprintf("module %s may not pass or assign holdout-protected engine type to %s without holdout_read capability", c.unit.modName, sinkDesc))
	}
}

func (c *typeCheckCtx) emitTypeAssertionViolations(pos token.Position, assertedType types.Type, actionDesc string) {
	if assertedType == nil {
		return
	}
	if c.unit.modName != "internal/timeline" && c.containsProtected(assertedType, c.matchCausal) {
		c.emit(pos, "causal_sealed", fmt.Sprintf("module %s may not %s timeline.Causal outside internal/timeline", c.unit.modName, actionDesc))
	}
	if !c.allowLiveSubmit && c.containsProtected(assertedType, matchHTTPRequest) {
		c.emit(pos, "cap_live_order_submit", fmt.Sprintf("module %s may not %s net/http.Request without live_order_submit capability", c.unit.modName, actionDesc))
	}
	if !c.allowHoldoutRead && c.containsProtected(assertedType, c.matchHoldout) {
		c.emit(pos, "cap_holdout_read", fmt.Sprintf("module %s may not %s holdout-protected engine type without holdout_read capability", c.unit.modName, actionDesc))
	}
	c.emitTypeAssertionFSWrite(pos, assertedType, actionDesc)
}

func (c *typeCheckCtx) emitTypeAssertionFSWrite(pos token.Position, assertedType types.Type, actionDesc string) {
	if c.allowFSW {
		return
	}
	if c.containsProtected(assertedType, matchOSFile) || c.containsProtected(assertedType, matchOSRoot) {
		c.emit(pos, "effect_fs_write", fmt.Sprintf("module %s is not allowed fs_write effect (%s *os.File/*os.Root)", c.unit.modName, actionDesc))
		return
	}
	iface, ok := types.Unalias(assertedType).Underlying().(*types.Interface)
	if !ok || iface.NumMethods() == 0 {
		return
	}
	if ifaceRisksFSWrite(assertedType, osFileFSWriteMethods) || ifaceRisksFSWrite(assertedType, osRootFSWriteMethods) {
		c.emit(pos, "effect_fs_write", fmt.Sprintf("module %s is not allowed fs_write effect (%s mutating file interface)", c.unit.modName, actionDesc))
	}
}

func (c *typeCheckCtx) checkSendStmt(x *ast.SendStmt) {
	chTv, ok := c.info.Types[x.Chan]
	if !ok || chTv.Type == nil {
		return
	}
	chU, ok := types.Unalias(chTv.Type).Underlying().(*types.Chan)
	if !ok || !isInterfaceSlot(chU.Elem()) {
		return
	}
	c.emitInterfaceFlowViolations(c.fset.Position(x.Value.Pos()), chU.Elem(), collectExprTypes(x.Value, c.info, c.varAssignedTypes), "interface channel")
}

func (c *typeCheckCtx) checkReturnStmt(x *ast.ReturnStmt, curSig *types.Signature) {
	if curSig == nil || curSig.Results() == nil {
		return
	}
	results := curSig.Results()
	if len(x.Results) == results.Len() {
		for i, resExpr := range x.Results {
			if resT := results.At(i).Type(); isInterfaceSlot(resT) {
				c.emitInterfaceFlowViolations(c.fset.Position(resExpr.Pos()), resT, collectExprTypes(resExpr, c.info, c.varAssignedTypes), "interface return")
			}
		}
		return
	}
	if len(x.Results) != 1 || results.Len() <= 1 {
		return
	}
	tup := c.exprTupleType(x.Results[0])
	if tup == nil {
		return
	}
	pos := c.fset.Position(x.Results[0].Pos())
	for i := 0; i < tup.Len() && i < results.Len(); i++ {
		if resT := results.At(i).Type(); isInterfaceSlot(resT) {
			c.emitInterfaceFlowViolations(pos, resT, []types.Type{tup.At(i).Type()}, "interface return")
		}
	}
}

func (c *typeCheckCtx) exprTupleType(expr ast.Expr) *types.Tuple {
	tv, ok := c.info.Types[expr]
	if !ok || tv.Type == nil {
		return nil
	}
	tup, _ := tv.Type.(*types.Tuple)
	return tup
}

func (c *typeCheckCtx) checkTypeAssert(x *ast.TypeAssertExpr) {
	if x.Type == nil {
		return
	}
	assertedT := lookupTypeExpr(c.info, x.Type)
	if assertedT == nil {
		return
	}
	pos := c.fset.Position(x.Pos())
	c.emitTypeAssertionViolations(pos, assertedT, "type-assert")
	c.emitFSWriteInterfaceViolations(pos, assertedT, collectExprTypes(x.X, c.info, c.varAssignedTypes), "type-assert")
}

func (c *typeCheckCtx) checkTypeSwitch(x *ast.TypeSwitchStmt) {
	if x.Body == nil {
		return
	}
	switchTypes := c.typeSwitchSourceTypes(x.Assign)
	for _, stmt := range x.Body.List {
		cc, ok := stmt.(*ast.CaseClause)
		if !ok {
			continue
		}
		c.checkTypeSwitchCase(cc, switchTypes)
	}
}

func (c *typeCheckCtx) typeSwitchSourceTypes(assign ast.Stmt) []types.Type {
	var switchSrc ast.Expr
	switch a := assign.(type) {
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
	if switchSrc == nil {
		return nil
	}
	return collectExprTypes(switchSrc, c.info, c.varAssignedTypes)
}

func (c *typeCheckCtx) checkTypeSwitchCase(cc *ast.CaseClause, switchTypes []types.Type) {
	for _, typeExpr := range cc.List {
		assertedT := lookupTypeExpr(c.info, typeExpr)
		if assertedT == nil {
			continue
		}
		pos := c.fset.Position(typeExpr.Pos())
		c.emitTypeAssertionViolations(pos, assertedT, "type-switch on")
		c.emitFSWriteInterfaceViolations(pos, assertedT, switchTypes, "type-switch on")
	}
}
