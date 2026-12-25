package archcheck

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
)

func (c *typeCheckCtx) walkValueSpec(x *ast.ValueSpec) {
	if len(x.Values) == 0 {
		c.checkValueSpecZero(x)
	} else {
		c.checkValueSpecInitHTTP(x)
	}
	c.checkValueSpecInterfaceFlow(x)
}

func (c *typeCheckCtx) valueSpecAllocates(x *ast.ValueSpec, match func(types.Type) bool) bool {
	if x.Type != nil {
		if tv, ok := c.info.Types[x.Type]; ok && tv.Type != nil && typeAllocatesTarget(tv.Type, match, make(map[types.Type]bool)) {
			return true
		}
	}
	for _, ident := range x.Names {
		if obj := c.info.Defs[ident]; obj != nil && obj.Type() != nil && typeAllocatesTarget(obj.Type(), match, make(map[types.Type]bool)) {
			return true
		}
	}
	return false
}

func (c *typeCheckCtx) checkValueSpecZero(x *ast.ValueSpec) {
	pos := c.fset.Position(x.Pos())
	if c.unit.modName != "internal/timeline" && c.valueSpecAllocates(x, c.matchCausal) {
		c.emit(pos, "causal_sealed", "Causal zero-value declaration is forbidden outside internal/timeline")
	}
	if !c.allowNetWrite && c.valueSpecAllocates(x, matchHTTPRequest) {
		c.emit(pos, "cap_live_order_submit", fmt.Sprintf("module %s may not declare zero-value net/http.Request without live_order_submit capability", c.unit.modName))
	}
	if !c.allowHoldoutRead && c.valueSpecAllocates(x, c.matchHoldoutTokenOrSession) {
		c.emit(pos, "cap_holdout_read", fmt.Sprintf("module %s may not declare zero-value holdout token/session without holdout_read capability", c.unit.modName))
	}
}

func (c *typeCheckCtx) checkValueSpecInitHTTP(x *ast.ValueSpec) {
	if c.allowNetWrite {
		return
	}
	for _, id := range x.Names {
		if id == nil || id.Name == "_" {
			continue
		}
		obj := c.info.Defs[id]
		if obj != nil && obj.Type() != nil && typeAllocatesTarget(obj.Type(), matchHTTPRequest, make(map[types.Type]bool)) {
			c.emit(c.fset.Position(id.Pos()), "cap_live_order_submit", fmt.Sprintf("module %s may not initialize net/http.Request value without live_order_submit capability", c.unit.modName))
		}
	}
}

func (c *typeCheckCtx) checkValueSpecInterfaceFlow(x *ast.ValueSpec) {
	if len(x.Values) == len(x.Names) {
		for i, id := range x.Names {
			c.checkValueSpecSingleFlow(id, x.Values[i])
		}
		return
	}
	if len(x.Values) != 1 || len(x.Names) <= 1 {
		return
	}
	tup := c.exprTupleType(x.Values[0])
	if tup == nil {
		return
	}
	pos := c.fset.Position(x.Values[0].Pos())
	for i, id := range x.Names {
		if id == nil || id.Name == "_" || i >= tup.Len() {
			continue
		}
		if obj := c.info.Defs[id]; obj != nil && isInterfaceSlot(obj.Type()) {
			c.emitInterfaceFlowViolations(interfaceFlowCheck{
				pos:        pos,
				targetType: obj.Type(),
				argTypes:   []types.Type{tup.At(i).Type()},
				sinkDesc:   "interface variable",
			})
		}
	}
}

func (c *typeCheckCtx) checkValueSpecSingleFlow(id *ast.Ident, val ast.Expr) {
	if id == nil || id.Name == "_" {
		return
	}
	obj := c.info.Defs[id]
	if obj == nil || !isInterfaceSlot(obj.Type()) {
		return
	}
	c.emitInterfaceFlowViolations(interfaceFlowCheck{
		pos:        c.fset.Position(val.Pos()),
		targetType: obj.Type(),
		argTypes:   collectExprTypes(val, c.info, c.varAssignedTypes),
		expr:       val,
		sinkDesc:   "interface variable",
	})
}

func (c *typeCheckCtx) walkFuncType(x *ast.FuncType) {
	if x.Results == nil {
		return
	}
	for _, fld := range x.Results.List {
		if len(fld.Names) == 0 || fld.Type == nil {
			continue
		}
		tv, ok := c.info.Types[fld.Type]
		if !ok || tv.Type == nil {
			continue
		}
		c.checkNamedReturnAlloc(c.fset.Position(fld.Pos()), tv.Type)
	}
}

func (c *typeCheckCtx) checkNamedReturnAlloc(pos token.Position, retType types.Type) {
	if c.unit.modName != "internal/timeline" && typeAllocatesTarget(retType, c.matchCausal, make(map[types.Type]bool)) {
		c.emit(pos, "causal_sealed", "Causal named return zero-value allocation is forbidden outside internal/timeline")
	}
	if !c.allowNetWrite && typeAllocatesTarget(retType, matchHTTPRequest, make(map[types.Type]bool)) {
		c.emit(pos, "cap_live_order_submit", fmt.Sprintf("module %s may not allocate named return net/http.Request without live_order_submit capability", c.unit.modName))
	}
	if !c.allowHoldoutRead && typeAllocatesTarget(retType, c.matchHoldoutTokenOrSession, make(map[types.Type]bool)) {
		c.emit(pos, "cap_holdout_read", fmt.Sprintf("module %s may not allocate named return holdout token/session without holdout_read capability", c.unit.modName))
	}
}

func (c *typeCheckCtx) walkAssignStmt(x *ast.AssignStmt) {
	c.checkAssignHTTPMutation(x)
	c.checkAssignInterfaceFlow(x)
}

func (c *typeCheckCtx) checkAssignHTTPMutation(x *ast.AssignStmt) {
	if c.allowNetWrite {
		return
	}
	for _, lhs := range x.Lhs {
		pos := c.fset.Position(lhs.Pos())
		if fieldName, ok := httpRequestFieldName(lhs, c.info); ok {
			c.emit(pos, "cap_live_order_submit", fmt.Sprintf("module %s may not mutate net/http.Request.%s without live_order_submit capability", c.unit.modName, fieldName))
			continue
		}
		if lhsType := exprTargetType(lhs, c.info); lhsType != nil && typeAllocatesTarget(lhsType, matchHTTPRequest, make(map[types.Type]bool)) {
			c.emit(pos, "cap_live_order_submit", fmt.Sprintf("module %s may not overwrite net/http.Request without live_order_submit capability", c.unit.modName))
		}
	}
}

func (c *typeCheckCtx) checkAssignInterfaceFlow(x *ast.AssignStmt) {
	if len(x.Lhs) == len(x.Rhs) {
		for i, lhs := range x.Lhs {
			c.checkAssignSingleFlow(lhs, x.Rhs[i])
		}
		return
	}
	if len(x.Rhs) != 1 || len(x.Lhs) <= 1 {
		return
	}
	tup := c.exprTupleType(x.Rhs[0])
	if tup == nil {
		return
	}
	pos := c.fset.Position(x.Rhs[0].Pos())
	for i, lhs := range x.Lhs {
		c.checkAssignTupleFlow(pos, lhs, tup, i)
	}
}

func (c *typeCheckCtx) checkAssignSingleFlow(lhs, rhs ast.Expr) {
	if isBlankExpr(lhs) {
		return
	}
	if lhsT := exprTargetType(lhs, c.info); isInterfaceSlot(lhsT) {
		c.emitInterfaceFlowViolations(interfaceFlowCheck{
			pos:        c.fset.Position(rhs.Pos()),
			targetType: lhsT,
			argTypes:   collectExprTypes(rhs, c.info, c.varAssignedTypes),
			expr:       rhs,
			sinkDesc:   "interface assignment",
		})
	}
}

func (c *typeCheckCtx) checkAssignTupleFlow(pos token.Position, lhs ast.Expr, tup *types.Tuple, idx int) {
	if isBlankExpr(lhs) || idx >= tup.Len() {
		return
	}
	if lhsT := exprTargetType(lhs, c.info); isInterfaceSlot(lhsT) {
		c.emitInterfaceFlowViolations(interfaceFlowCheck{
			pos:        pos,
			targetType: lhsT,
			argTypes:   []types.Type{tup.At(idx).Type()},
			sinkDesc:   "interface assignment",
		})
	}
}

func (c *typeCheckCtx) walkIndexExpr(x *ast.IndexExpr) {
	xTv, ok := c.info.Types[x.X]
	if !ok || xTv.Type == nil {
		return
	}
	mapU, isMap := types.Unalias(xTv.Type).Underlying().(*types.Map)
	if !isMap {
		return
	}
	pos := c.fset.Position(x.Pos())
	elem := mapU.Elem()
	if c.unit.modName != "internal/timeline" && typeAllocatesTarget(elem, c.matchCausal, make(map[types.Type]bool)) {
		c.emit(pos, "causal_sealed", "Causal map zero-value lookup is forbidden outside internal/timeline")
	}
	if !c.allowNetWrite && typeAllocatesTarget(elem, matchHTTPRequest, make(map[types.Type]bool)) {
		c.emit(pos, "cap_live_order_submit", fmt.Sprintf("module %s may not perform map zero-value lookup of net/http.Request without live_order_submit capability", c.unit.modName))
	}
	if !c.allowHoldoutRead && typeAllocatesTarget(elem, c.matchHoldoutTokenOrSession, make(map[types.Type]bool)) {
		c.emit(pos, "cap_holdout_read", fmt.Sprintf("module %s may not perform map zero-value lookup of holdout token/session without holdout_read capability", c.unit.modName))
	}
}

func (c *typeCheckCtx) walkIncDecStmt(x *ast.IncDecStmt) {
	if c.allowNetWrite {
		return
	}
	if fieldName, ok := httpRequestFieldName(x.X, c.info); ok {
		c.emit(c.fset.Position(x.Pos()), "cap_live_order_submit", fmt.Sprintf("module %s may not mutate net/http.Request.%s without live_order_submit capability", c.unit.modName, fieldName))
	}
}

func (c *typeCheckCtx) walkUnaryExpr(x *ast.UnaryExpr) {
	if !c.allowNetWrite && x.Op == token.AND {
		if fieldName, ok := httpRequestFieldName(x.X, c.info); ok {
			c.emit(c.fset.Position(x.Pos()), "cap_live_order_submit", fmt.Sprintf("module %s may not take address of net/http.Request.%s without live_order_submit capability", c.unit.modName, fieldName))
		}
		return
	}
	if x.Op != token.ARROW {
		return
	}
	xTv, ok := c.info.Types[x.X]
	if !ok || xTv.Type == nil {
		return
	}
	chU, isCh := types.Unalias(xTv.Type).Underlying().(*types.Chan)
	if !isCh {
		return
	}
	pos := c.fset.Position(x.Pos())
	elem := chU.Elem()
	if c.unit.modName != "internal/timeline" && typeAllocatesTarget(elem, c.matchCausal, make(map[types.Type]bool)) {
		c.emit(pos, "causal_sealed", "Causal channel receive zero-value allocation is forbidden outside internal/timeline")
	}
	if !c.allowNetWrite && typeAllocatesTarget(elem, matchHTTPRequest, make(map[types.Type]bool)) {
		c.emit(pos, "cap_live_order_submit", fmt.Sprintf("module %s may not receive net/http.Request from channel without live_order_submit capability", c.unit.modName))
	}
	if !c.allowHoldoutRead && typeAllocatesTarget(elem, c.matchHoldoutTokenOrSession, make(map[types.Type]bool)) {
		c.emit(pos, "cap_holdout_read", fmt.Sprintf("module %s may not receive holdout token/session from channel without holdout_read capability", c.unit.modName))
	}
}
