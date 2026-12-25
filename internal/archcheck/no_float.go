package archcheck

import (
	"fmt"
	"go/token"
	"go/types"
	"strings"
)

func checkNoFloat(ctx *typeCheckCtx) []Violation {
	var out []Violation
	out = append(out, checkNoFloatTypes(ctx)...)
	out = append(out, checkNoFloatDefs(ctx)...)
	out = append(out, checkNoFloatUses(ctx)...)
	out = append(out, checkNoFloatSelections(ctx)...)
	return out
}

func appendNoFloat(out *[]Violation, pos token.Position, msg string) {
	*out = append(*out, Violation{File: pos.Filename, Line: pos.Line, Rule: "no_float", Msg: msg})
}

func checkNoFloatTypes(ctx *typeCheckCtx) []Violation {
	var out []Violation
	for expr, tv := range ctx.info.Types {
		if tv.Type != nil && ctx.hasFloat(tv.Type) {
			appendNoFloat(&out, ctx.fset.Position(expr.Pos()), fmt.Sprintf("floating-point type %s is forbidden in module %s", tv.Type.String(), ctx.unit.modName))
		}
	}
	return out
}

func checkNoFloatDefs(ctx *typeCheckCtx) []Violation {
	var out []Violation
	for ident, obj := range ctx.info.Defs {
		if obj != nil && obj.Type() != nil && ctx.hasFloat(obj.Type()) {
			appendNoFloat(&out, ctx.fset.Position(ident.Pos()), fmt.Sprintf("floating-point definition %s (%s) is forbidden in module %s", ident.Name, obj.Type().String(), ctx.unit.modName))
		}
	}
	return out
}

func checkNoFloatUses(ctx *typeCheckCtx) []Violation {
	var out []Violation
	for ident, obj := range ctx.info.Uses {
		if obj == nil || obj.Type() == nil {
			continue
		}
		if _, isPkg := obj.(*types.PkgName); isPkg {
			continue
		}
		targetType := obj.Type()
		var typeArgs *types.TypeList
		if inst, ok := ctx.info.Instances[ident]; ok && inst.Type != nil {
			targetType, typeArgs = inst.Type, inst.TypeArgs
		}
		if ctx.hasFloat(targetType) || ctx.hasFloatTypeList(typeArgs) {
			appendNoFloat(&out, ctx.fset.Position(ident.Pos()), fmt.Sprintf("floating-point reference %s (%s) is forbidden in module %s", ident.Name, targetType.String(), ctx.unit.modName))
		}
	}
	return out
}

func checkNoFloatSelections(ctx *typeCheckCtx) []Violation {
	var out []Violation
	for selExpr, sel := range ctx.info.Selections {
		if sel != nil && sel.Type() != nil && ctx.hasFloat(sel.Type()) {
			appendNoFloat(&out, ctx.fset.Position(selExpr.Pos()), fmt.Sprintf("floating-point selection %s (%s) is forbidden in module %s", selExpr.Sel.Name, sel.Type().String(), ctx.unit.modName))
		}
	}
	return out
}

func (c *typeCheckCtx) newFloatChecker() floatChecker {
	return floatChecker{modulePath: c.modulePath, policy: c.policy, parquetIO: c.policy.AllowedCaps[c.unit.modName]["parquet_io"], visited: make(map[types.Type]bool)}
}

func (c *typeCheckCtx) hasFloat(t types.Type) bool {
	fc := c.newFloatChecker()
	return fc.check(t)
}

func (c *typeCheckCtx) hasFloatTypeList(ta *types.TypeList) bool {
	fc := c.newFloatChecker()
	return fc.typeArgsContainFloat(ta)
}

type floatChecker struct {
	modulePath string
	policy     *Policy
	parquetIO  bool
	visited    map[types.Type]bool
}

func (fc *floatChecker) check(t types.Type) bool {
	if t == nil {
		return false
	}
	t, found, stop := fc.unwrapAlias(t)
	if found {
		return true
	}
	if stop || fc.visited[t] {
		return false
	}
	fc.visited[t] = true
	if tp, ok := t.(*types.TypeParam); ok {
		return fc.check(tp.Constraint())
	}
	if named, ok := t.(*types.Named); ok {
		if fc.typeArgsContainFloat(named.TypeArgs()) {
			return true
		}
		if fc.isFloatAllowedStruct(named) {
			return false
		}
	}
	return fc.checkUnderlying(t.Underlying())
}

func (fc *floatChecker) checkConstraintTerm(t types.Type) bool {
	if t == nil {
		return false
	}
	t = types.Unalias(t)
	if union, ok := t.(*types.Union); ok {
		for i := 0; i < union.Len(); i++ {
			if !fc.checkConstraintTerm(union.Term(i).Type()) {
				return false
			}
		}
		return union.Len() > 0
	}
	return fc.check(t)
}

func (fc *floatChecker) unwrapAlias(t types.Type) (types.Type, bool, bool) {
	for {
		alias, ok := t.(*types.Alias)
		if !ok {
			return types.Unalias(t), false, false
		}
		if fc.visited[t] {
			return nil, false, true
		}
		fc.visited[t] = true
		if fc.typeArgsContainFloat(alias.TypeArgs()) {
			return nil, true, true
		}
		t = alias.Rhs()
		if t == nil {
			return nil, false, true
		}
	}
}

func (fc *floatChecker) typeArgsContainFloat(ta *types.TypeList) bool {
	if ta == nil {
		return false
	}
	for i := 0; i < ta.Len(); i++ {
		if fc.check(ta.At(i)) {
			return true
		}
	}
	return false
}

func (fc *floatChecker) isFloatAllowedStruct(named *types.Named) bool {
	if _, isStruct := named.Underlying().(*types.Struct); !isStruct {
		return false
	}
	obj := named.Obj()
	if obj == nil || obj.Pkg() == nil {
		return false
	}
	mod, ok := fc.policy.ModuleForPackage(fc.modulePath, obj.Pkg().Path())
	return ok && fc.policy.FloatAllowed[mod]
}

func (fc *floatChecker) checkUnderlying(u types.Type) bool {
	switch x := u.(type) {
	case *types.Basic:
		return isFloatBasicKind(x.Kind())
	case *types.Slice, *types.Array, *types.Pointer, *types.Chan:
		return fc.check(u.(interface{ Elem() types.Type }).Elem())
	case *types.Map:
		return fc.check(x.Key()) || fc.check(x.Elem())
	case *types.Tuple:
		return fc.checkTuple(x)
	case *types.Signature:
		return fc.checkSignature(x)
	case *types.Struct:
		return fc.checkStruct(x)
	case *types.Interface:
		return fc.checkInterface(x)
	case *types.Union:
		return fc.checkUnion(x)
	}
	return false
}

func (fc *floatChecker) checkTuple(u *types.Tuple) bool {
	for i := 0; i < u.Len(); i++ {
		if fc.check(u.At(i).Type()) {
			return true
		}
	}
	return false
}

func (fc *floatChecker) checkSignature(u *types.Signature) bool {
	if u.Recv() != nil && fc.check(u.Recv().Type()) {
		return true
	}
	if fc.check(u.Params()) || fc.check(u.Results()) {
		return true
	}
	tps := u.TypeParams()
	if tps == nil {
		return false
	}
	for i := 0; i < tps.Len(); i++ {
		if fc.check(tps.At(i)) {
			return true
		}
	}
	return false
}

func (fc *floatChecker) checkStruct(u *types.Struct) bool {
	for i := 0; i < u.NumFields(); i++ {
		fld := u.Field(i)
		if !fc.shouldInspectField(fld) {
			continue
		}
		if fc.check(fld.Type()) {
			return true
		}
	}
	return false
}

func (fc *floatChecker) isFirstPartyPkg(pkgPath string) bool {
	return pkgPath == fc.modulePath || strings.HasPrefix(pkgPath, fc.modulePath+"/")
}

func (fc *floatChecker) shouldInspectField(fld *types.Var) bool {
	if fld.Pkg() == nil || fc.isFirstPartyPkg(fld.Pkg().Path()) {
		return true
	}
	if fc.parquetIO {
		return false
	}
	return fld.Exported()
}

func (fc *floatChecker) checkInterface(u *types.Interface) bool {
	for i := 0; i < u.NumMethods(); i++ {
		m := u.Method(i)
		if fc.parquetIO && m.Pkg() != nil && !fc.isFirstPartyPkg(m.Pkg().Path()) {
			continue
		}
		if fc.check(m.Type()) {
			return true
		}
	}
	for i := 0; i < u.NumEmbeddeds(); i++ {
		if fc.checkConstraintTerm(u.EmbeddedType(i)) {
			return true
		}
	}
	return false
}

func (fc *floatChecker) checkUnion(u *types.Union) bool {
	for i := 0; i < u.Len(); i++ {
		if fc.check(u.Term(i).Type()) {
			return true
		}
	}
	return false
}
