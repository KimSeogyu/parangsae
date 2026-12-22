package archcheck

import (
	"go/ast"
	"go/token"
	"go/types"
)

func selectionOwner(sel *types.Selection) types.Type {
	if sel == nil {
		return nil
	}
	cur := sel.Recv()
	idx := sel.Index()
	for i := 0; i < len(idx)-1; i++ {
		st, ok := derefUnalias(cur).Underlying().(*types.Struct)
		if !ok || idx[i] >= st.NumFields() {
			return nil
		}
		cur = st.Field(idx[i]).Type()
	}
	return derefUnalias(cur)
}

func isInterfaceSlot(t types.Type) bool {
	if t == nil {
		return false
	}
	_, ok := types.Unalias(t).Underlying().(*types.Interface)
	return ok
}

func signatureParamType(sig *types.Signature, argIdx int, isEllipsis bool) types.Type {
	if sig == nil || sig.Params() == nil || argIdx < 0 {
		return nil
	}
	n := sig.Params().Len()
	if n == 0 {
		return nil
	}
	if sig.Variadic() && argIdx >= n-1 {
		lastT := sig.Params().At(n - 1).Type()
		if isEllipsis {
			return lastT
		}
		if sl, ok := types.Unalias(lastT).Underlying().(*types.Slice); ok {
			return sl.Elem()
		}
		return lastT
	}
	if argIdx < n {
		return sig.Params().At(argIdx).Type()
	}
	return nil
}

func paramAcceptsInterface(paramType types.Type, isEllipsis bool) bool {
	if isInterfaceSlot(paramType) {
		return true
	}
	if isEllipsis && paramType != nil {
		if sl, ok := types.Unalias(paramType).Underlying().(*types.Slice); ok {
			return isInterfaceSlot(sl.Elem())
		}
	}
	return false
}

func isBlankExpr(expr ast.Expr) bool {
	id, ok := unwrapParens(expr).(*ast.Ident)
	return ok && id.Name == "_"
}

func lookupTypeExpr(info *types.Info, expr ast.Expr) types.Type {
	if info == nil || expr == nil {
		return nil
	}
	if tv, ok := info.Types[expr]; ok && tv.Type != nil {
		return tv.Type
	}
	if inner := unwrapParens(expr); inner != expr {
		if tv, ok := info.Types[inner]; ok && tv.Type != nil {
			return tv.Type
		}
	}
	return nil
}

func exprTargetType(expr ast.Expr, info *types.Info) types.Type {
	if expr == nil || info == nil {
		return nil
	}
	if tv, ok := info.Types[expr]; ok && tv.Type != nil {
		return tv.Type
	}
	if id, ok := unwrapParens(expr).(*ast.Ident); ok {
		if obj := lookupIdentObj(info, id); obj != nil {
			return obj.Type()
		}
	}
	return nil
}

func structFieldTypeByName(st *types.Struct, id *ast.Ident, info *types.Info) types.Type {
	if id == nil {
		return nil
	}
	if obj := lookupIdentObj(info, id); obj != nil && obj.Type() != nil {
		return obj.Type()
	}
	if st == nil {
		return nil
	}
	for i := 0; i < st.NumFields(); i++ {
		if st.Field(i).Name() == id.Name {
			return st.Field(i).Type()
		}
	}
	return nil
}

func unwrapParens(expr ast.Expr) ast.Expr {
	for {
		p, ok := expr.(*ast.ParenExpr)
		if !ok {
			return expr
		}
		expr = p.X
	}
}

func lookupIdentObj(info *types.Info, id *ast.Ident) types.Object {
	if info == nil || id == nil {
		return nil
	}
	if obj := info.Defs[id]; obj != nil {
		return obj
	}
	return info.Uses[id]
}

func resolveCalleeObj(obj types.Object, aliased map[types.Object]types.Object) types.Object {
	seen := make(map[types.Object]bool)
	for obj != nil && !seen[obj] {
		seen[obj] = true
		next, ok := aliased[obj]
		if !ok || next == nil {
			break
		}
		obj = next
	}
	return obj
}

func collectExprTypes(expr ast.Expr, info *types.Info, varAssigned map[types.Object][]types.Type) []types.Type {
	if expr == nil || info == nil {
		return nil
	}
	var out []types.Type
	for expr != nil {
		if tv, ok := info.Types[expr]; ok && tv.Type != nil {
			out = append(out, tv.Type)
		}
		next, assigned := stepCollectExpr(expr, info, varAssigned)
		out = append(out, assigned...)
		expr = next
	}
	return out
}

func stepCollectExpr(expr ast.Expr, info *types.Info, varAssigned map[types.Object][]types.Type) (ast.Expr, []types.Type) {
	switch e := expr.(type) {
	case *ast.ParenExpr:
		return e.X, nil
	case *ast.CallExpr:
		if tv, ok := info.Types[e.Fun]; ok && tv.IsType() && len(e.Args) == 1 {
			return e.Args[0], nil
		}
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return nil, assignedTypesForExpr(e.X, info, varAssigned)
		}
	case *ast.Ident:
		return nil, assignedTypesForIdent(e, info, varAssigned)
	}
	return nil, nil
}

func assignedTypesForExpr(expr ast.Expr, info *types.Info, varAssigned map[types.Object][]types.Type) []types.Type {
	if id, ok := unwrapParens(expr).(*ast.Ident); ok {
		return assignedTypesForIdent(id, info, varAssigned)
	}
	return nil
}

func assignedTypesForIdent(id *ast.Ident, info *types.Info, varAssigned map[types.Object][]types.Type) []types.Type {
	if varAssigned == nil {
		return nil
	}
	if obj := lookupIdentObj(info, id); obj != nil {
		return varAssigned[obj]
	}
	return nil
}

func extractCalleeIdent(expr ast.Expr) *ast.Ident {
	for {
		switch e := expr.(type) {
		case *ast.ParenExpr:
			expr = e.X
		case *ast.IndexExpr:
			expr = e.X
		case *ast.IndexListExpr:
			expr = e.X
		case *ast.SelectorExpr:
			return e.Sel
		case *ast.Ident:
			return e
		default:
			return nil
		}
	}
}

func isPkgScopeObj(obj types.Object, pkgPath, name string) bool {
	return obj != nil && obj.Pkg() != nil && obj.Parent() == obj.Pkg().Scope() && obj.Pkg().Path() == pkgPath && obj.Name() == name
}

func derefUnalias(t types.Type) types.Type {
	for t != nil {
		t = types.Unalias(t)
		if p, ok := t.(*types.Pointer); ok {
			t = p.Elem()
			continue
		}
		break
	}
	return t
}

func isNamedType(t types.Type, pkgPath, name string) bool {
	named, ok := t.(*types.Named)
	if !ok {
		return false
	}
	obj := named.Obj()
	return obj != nil && obj.Pkg() != nil && obj.Pkg().Path() == pkgPath && obj.Name() == name
}
