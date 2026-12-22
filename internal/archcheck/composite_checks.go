package archcheck

import (
	"fmt"
	"go/ast"
	"go/types"
)

func (c *typeCheckCtx) walkCompositeLit(x *ast.CompositeLit) {
	tv, ok := c.info.Types[x]
	if !ok || tv.Type == nil {
		return
	}
	baseType := derefUnalias(tv.Type)
	pos := c.fset.Position(x.Pos())
	if c.unit.modName != "internal/timeline" && compositeLitZeroConstructsTarget(x, baseType, c.info, c.matchCausal) {
		c.emit(pos, "causal_sealed", "Causal values may only be constructed inside internal/timeline")
	}
	c.checkTransportLiteral(x, baseType)
	if !c.allowLiveSubmit && typeAllocatesTarget(baseType, matchHTTPRequest, make(map[types.Type]bool)) {
		c.emit(pos, "cap_live_order_submit", fmt.Sprintf("module %s may not construct net/http.Request literal without live_order_submit capability", c.unit.modName))
	}
	c.checkRunConfigPositional(x, baseType)
	c.checkCompositeLitInterfaceFlow(x, baseType)
}

func (c *typeCheckCtx) checkTransportLiteral(x *ast.CompositeLit, baseType types.Type) {
	if c.allowLiveSubmit || !isTargetNamedOrDefinedStruct(baseType, "net/http", "Transport") {
		return
	}
	for _, elt := range x.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if keyIdent, ok := kv.Key.(*ast.Ident); ok && httpTransportDialFields[keyIdent.Name] {
			c.emit(c.fset.Position(kv.Pos()), "cap_live_order_submit", fmt.Sprintf("module %s may not configure net/http.Transport.%s without live_order_submit capability", c.unit.modName, keyIdent.Name))
		}
	}
}

func (c *typeCheckCtx) checkRunConfigPositional(x *ast.CompositeLit, baseType types.Type) {
	if c.allowHoldoutRead || len(x.Elts) == 0 {
		return
	}
	if !isTargetNamedOrDefinedStruct(baseType, c.enginePkgPath, "RunConfig") && !hasHoldoutRunConfigField(baseType, c.enginePkgPath) {
		return
	}
	if _, isKV := x.Elts[0].(*ast.KeyValueExpr); !isKV {
		c.emit(c.fset.Position(x.Pos()), "cap_holdout_read", fmt.Sprintf("module %s may not construct positional %s.RunConfig literal without holdout_read capability", c.unit.modName, c.enginePkgPath))
	}
}

func (c *typeCheckCtx) checkCompositeLitInterfaceFlow(x *ast.CompositeLit, baseType types.Type) {
	switch litU := baseType.Underlying().(type) {
	case *types.Slice:
		c.checkSeqLitInterfaceFlow(x.Elts, litU.Elem(), "interface slice element")
	case *types.Array:
		c.checkSeqLitInterfaceFlow(x.Elts, litU.Elem(), "interface array element")
	case *types.Map:
		c.checkMapLitInterfaceFlow(x.Elts, litU)
	case *types.Struct:
		c.checkStructLitInterfaceFlow(x.Elts, litU)
	}
}

func (c *typeCheckCtx) checkSeqLitInterfaceFlow(elts []ast.Expr, elem types.Type, sink string) {
	if !isInterfaceSlot(elem) {
		return
	}
	for _, elt := range elts {
		valExpr := elt
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			valExpr = kv.Value
		}
		c.emitInterfaceFlowViolations(c.fset.Position(valExpr.Pos()), elem, collectExprTypes(valExpr, c.info, c.varAssignedTypes), sink)
	}
}

func (c *typeCheckCtx) checkMapLitInterfaceFlow(elts []ast.Expr, mapT *types.Map) {
	keyIface := isInterfaceSlot(mapT.Key())
	valIface := isInterfaceSlot(mapT.Elem())
	if !keyIface && !valIface {
		return
	}
	for _, elt := range elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if keyIface {
			c.emitInterfaceFlowViolations(c.fset.Position(kv.Key.Pos()), mapT.Key(), collectExprTypes(kv.Key, c.info, c.varAssignedTypes), "interface map key")
		}
		if valIface {
			c.emitInterfaceFlowViolations(c.fset.Position(kv.Value.Pos()), mapT.Elem(), collectExprTypes(kv.Value, c.info, c.varAssignedTypes), "interface map value")
		}
	}
}

func (c *typeCheckCtx) checkStructLitInterfaceFlow(elts []ast.Expr, st *types.Struct) {
	if len(elts) == 0 {
		return
	}
	if _, isKV := elts[0].(*ast.KeyValueExpr); !isKV {
		for i, elt := range elts {
			if i < st.NumFields() && isInterfaceSlot(st.Field(i).Type()) {
				c.emitInterfaceFlowViolations(c.fset.Position(elt.Pos()), st.Field(i).Type(), collectExprTypes(elt, c.info, c.varAssignedTypes), "interface struct field")
			}
		}
		return
	}
	for _, elt := range elts {
		c.checkStructKVInterfaceFlow(elt, st)
	}
}

func (c *typeCheckCtx) checkStructKVInterfaceFlow(elt ast.Expr, st *types.Struct) {
	kv, ok := elt.(*ast.KeyValueExpr)
	if !ok {
		return
	}
	id, ok := kv.Key.(*ast.Ident)
	if !ok {
		return
	}
	fldT := structFieldTypeByName(st, id, c.info)
	if isInterfaceSlot(fldT) {
		c.emitInterfaceFlowViolations(c.fset.Position(kv.Value.Pos()), fldT, collectExprTypes(kv.Value, c.info, c.varAssignedTypes), "interface struct field")
	}
}
