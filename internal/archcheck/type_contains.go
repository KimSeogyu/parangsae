package archcheck

import (
	"go/ast"
	"go/constant"
	"go/types"
	"strings"
)

func typeAllocatesTarget(t types.Type, match func(types.Type) bool, visited map[types.Type]bool) bool {
	if t == nil {
		return false
	}
	t = types.Unalias(t)
	if visited[t] {
		return false
	}
	visited[t] = true
	if match(t) {
		return true
	}
	if tp, ok := t.(*types.TypeParam); ok {
		return typeParamAllocatesTarget(tp, match, visited)
	}
	return underlyingAllocatesTarget(t.Underlying(), match, visited)
}

func typeParamAllocatesTarget(tp *types.TypeParam, match func(types.Type) bool, visited map[types.Type]bool) bool {
	iface, ok := types.Unalias(tp.Constraint()).Underlying().(*types.Interface)
	if !ok {
		return false
	}
	for i := 0; i < iface.NumEmbeddeds(); i++ {
		if typeAllocatesConstraintTerm(iface.EmbeddedType(i), match, visited) {
			return true
		}
	}
	return false
}

func underlyingAllocatesTarget(u types.Type, match func(types.Type) bool, visited map[types.Type]bool) bool {
	switch x := u.(type) {
	case *types.Array:
		return x.Len() > 0 && typeAllocatesTarget(x.Elem(), match, visited)
	case *types.Struct:
		for i := 0; i < x.NumFields(); i++ {
			if typeAllocatesTarget(x.Field(i).Type(), match, visited) {
				return true
			}
		}
	}
	return false
}

func typeAllocatesConstraintTerm(t types.Type, match func(types.Type) bool, visited map[types.Type]bool) bool {
	if t == nil {
		return false
	}
	t = types.Unalias(t)
	if union, ok := t.(*types.Union); ok {
		for i := 0; i < union.Len(); i++ {
			if typeAllocatesTarget(union.Term(i).Type(), match, visited) {
				return true
			}
		}
		return false
	}
	return typeAllocatesTarget(t, match, visited)
}

func compositeLitZeroConstructsTarget(lit *ast.CompositeLit, baseType types.Type, info *types.Info, match func(types.Type) bool) bool {
	if baseType == nil {
		return false
	}
	baseType = types.Unalias(baseType)
	if match(baseType) {
		return true
	}
	switch u := baseType.Underlying().(type) {
	case *types.Struct:
		return structLitZeroConstructsTarget(lit, baseType, u, match)
	case *types.Array:
		return arrayLitZeroConstructsTarget(lit, u, info, match)
	case *types.Slice:
		return sliceLitZeroConstructsTarget(lit, u, info, match)
	}
	return false
}

func structLitZeroConstructsTarget(lit *ast.CompositeLit, baseType types.Type, st *types.Struct, match func(types.Type) bool) bool {
	if !typeAllocatesTarget(baseType, match, make(map[types.Type]bool)) {
		return false
	}
	if len(lit.Elts) == 0 {
		return true
	}
	if _, isKV := lit.Elts[0].(*ast.KeyValueExpr); !isKV {
		return false
	}
	present := keyedLitFieldNames(lit.Elts)
	for i := 0; i < st.NumFields(); i++ {
		fld := st.Field(i)
		if !present[fld.Name()] && typeAllocatesTarget(fld.Type(), match, make(map[types.Type]bool)) {
			return true
		}
	}
	return false
}

func keyedLitFieldNames(elts []ast.Expr) map[string]bool {
	present := make(map[string]bool, len(elts))
	for _, elt := range elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if id, ok := kv.Key.(*ast.Ident); ok {
			present[id.Name] = true
		}
	}
	return present
}

func arrayLitZeroConstructsTarget(lit *ast.CompositeLit, arr *types.Array, info *types.Info, match func(types.Type) bool) bool {
	if arr.Len() <= 0 || !typeAllocatesTarget(arr.Elem(), match, make(map[types.Type]bool)) {
		return false
	}
	populated, _ := compositeLitPopulatedIndices(lit, info)
	return int64(len(populated)) < arr.Len()
}

func sliceLitZeroConstructsTarget(lit *ast.CompositeLit, sl *types.Slice, info *types.Info, match func(types.Type) bool) bool {
	if !typeAllocatesTarget(sl.Elem(), match, make(map[types.Type]bool)) {
		return false
	}
	populated, maxIdx := compositeLitPopulatedIndices(lit, info)
	return int64(len(populated)) < maxIdx+1
}

func compositeLitPopulatedIndices(lit *ast.CompositeLit, info *types.Info) (map[int64]bool, int64) {
	populated := make(map[int64]bool, len(lit.Elts))
	nextIdx := int64(0)
	maxIdx := int64(-1)
	for _, elt := range lit.Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok && info != nil {
			if idx, ok := constNonNegInt64(info, kv.Key); ok {
				nextIdx = idx
			}
		}
		populated[nextIdx] = true
		if nextIdx > maxIdx {
			maxIdx = nextIdx
		}
		nextIdx++
	}
	return populated, maxIdx
}

func constNonNegInt64(info *types.Info, expr ast.Expr) (int64, bool) {
	tv, ok := info.Types[expr]
	if !ok || tv.Value == nil {
		return 0, false
	}
	idx, ok := constant.Int64Val(constant.ToInt(tv.Value))
	return idx, ok && idx >= 0
}

type containsChecker struct {
	modulePath string
	match      func(types.Type) bool
	visited    map[types.Type]bool
}

func typeTransitivelyContains(t types.Type, modulePath string, match func(types.Type) bool, visited map[types.Type]bool) bool {
	cc := containsChecker{
		modulePath: modulePath,
		match:      match,
		visited:    visited,
	}
	return cc.check(t)
}

func (cc *containsChecker) check(t types.Type) bool {
	if t == nil {
		return false
	}
	t, found, stop := cc.unwrapAlias(t)
	if found {
		return true
	}
	if stop || cc.visited[t] {
		return false
	}
	cc.visited[t] = true
	if cc.match(t) {
		return true
	}
	if tp, ok := t.(*types.TypeParam); ok {
		return cc.checkTypeParam(tp)
	}
	if named, ok := t.(*types.Named); ok && cc.checkTypeList(named.TypeArgs()) {
		return true
	}
	return cc.checkUnderlying(t.Underlying())
}

func (cc *containsChecker) unwrapAlias(t types.Type) (types.Type, bool, bool) {
	for {
		alias, ok := t.(*types.Alias)
		if !ok {
			return types.Unalias(t), false, false
		}
		if cc.visited[t] {
			return nil, false, true
		}
		cc.visited[t] = true
		if cc.checkTypeList(alias.TypeArgs()) {
			return nil, true, true
		}
		t = alias.Rhs()
		if t == nil {
			return nil, false, true
		}
	}
}

func (cc *containsChecker) checkTypeList(ta *types.TypeList) bool {
	if ta == nil {
		return false
	}
	for i := 0; i < ta.Len(); i++ {
		if cc.check(ta.At(i)) {
			return true
		}
	}
	return false
}

func (cc *containsChecker) checkTypeParam(tp *types.TypeParam) bool {
	iface, ok := types.Unalias(tp.Constraint()).Underlying().(*types.Interface)
	if !ok {
		return false
	}
	for i := 0; i < iface.NumEmbeddeds(); i++ {
		if cc.check(iface.EmbeddedType(i)) {
			return true
		}
	}
	return false
}

func (cc *containsChecker) checkUnderlying(u types.Type) bool {
	switch x := u.(type) {
	case *types.Pointer:
		return cc.check(x.Elem())
	case *types.Slice:
		return cc.check(x.Elem())
	case *types.Array:
		return cc.check(x.Elem())
	case *types.Map:
		return cc.check(x.Key()) || cc.check(x.Elem())
	case *types.Chan:
		return cc.check(x.Elem())
	case *types.Tuple:
		return cc.checkTuple(x)
	case *types.Struct:
		return cc.checkStruct(x)
	case *types.Union:
		return cc.checkUnion(x)
	}
	return false
}

func (cc *containsChecker) checkTuple(u *types.Tuple) bool {
	for i := 0; i < u.Len(); i++ {
		if cc.check(u.At(i).Type()) {
			return true
		}
	}
	return false
}

func (cc *containsChecker) checkStruct(u *types.Struct) bool {
	for i := 0; i < u.NumFields(); i++ {
		fld := u.Field(i)
		if !cc.shouldInspectField(fld) {
			continue
		}
		if cc.check(fld.Type()) {
			return true
		}
	}
	return false
}

func (cc *containsChecker) shouldInspectField(fld *types.Var) bool {
	if fld.Exported() || fld.Pkg() == nil {
		return true
	}
	p := fld.Pkg().Path()
	return p == cc.modulePath || strings.HasPrefix(p, cc.modulePath+"/")
}

func (cc *containsChecker) checkUnion(u *types.Union) bool {
	for i := 0; i < u.Len(); i++ {
		if cc.check(u.Term(i).Type()) {
			return true
		}
	}
	return false
}
