package archcheck

import (
	"fmt"
	"go/ast"
	"go/types"
)

func isAllowedHTTPRequestCall(call *ast.CallExpr, info *types.Info) bool {
	if call == nil || info == nil || len(call.Args) != 1 || call.Ellipsis.IsValid() {
		return false
	}
	fn, recvBase, ok := methodCallTarget(call.Fun, info)
	if !ok || fn.Pkg() == nil || fn.Pkg().Path() != "net/http" {
		return false
	}
	if fn.Name() == "Do" && isNamedType(recvBase, "net/http", "Client") {
		return true
	}
	return fn.Name() == "RoundTrip" && (isNamedType(recvBase, "net/http", "RoundTripper") || isNamedType(recvBase, "net/http", "Transport"))
}

func methodCallTarget(fun ast.Expr, info *types.Info) (*types.Func, types.Type, bool) {
	sel, ok := unwrapParens(fun).(*ast.SelectorExpr)
	if !ok {
		return nil, nil, false
	}
	selection, ok := info.Selections[sel]
	if !ok || selection == nil || selection.Kind() != types.MethodVal {
		return nil, nil, false
	}
	fn, ok := selection.Obj().(*types.Func)
	if !ok || fn == nil {
		return nil, nil, false
	}
	return fn, derefUnalias(selection.Recv()), true
}

func makeTypeAllocatesTarget(t types.Type, match func(types.Type) bool) bool {
	if t == nil {
		return false
	}
	switch u := types.Unalias(t).Underlying().(type) {
	case *types.Slice:
		return typeAllocatesTarget(u.Elem(), match, make(map[types.Type]bool))
	case *types.Map:
		return typeAllocatesTarget(u.Key(), match, make(map[types.Type]bool)) ||
			typeAllocatesTarget(u.Elem(), match, make(map[types.Type]bool))
	case *types.Chan:
		return typeAllocatesTarget(u.Elem(), match, make(map[types.Type]bool))
	}
	return false
}

func hasHoldoutRunConfigField(t types.Type, enginePkgPath string) bool {
	if t == nil {
		return false
	}
	st, ok := t.Underlying().(*types.Struct)
	if !ok {
		return false
	}
	for i := 0; i < st.NumFields(); i++ {
		if _, banned := isHoldoutProtectedObj(st.Field(i), enginePkgPath); banned {
			return true
		}
	}
	return false
}

func isHoldoutProtectedObj(obj types.Object, enginePkgPath string) (string, bool) {
	if obj == nil || obj.Pkg() == nil || obj.Pkg().Path() != enginePkgPath {
		return "", false
	}
	if obj.Parent() == obj.Pkg().Scope() && holdoutEngineSymbols[obj.Name()] {
		return fmt.Sprintf("%s.%s", enginePkgPath, obj.Name()), true
	}
	if isHoldoutRunConfigFieldObj(obj, enginePkgPath) {
		return fmt.Sprintf("%s.RunConfig.%s", enginePkgPath, obj.Name()), true
	}
	if isHoldoutRunConfigMethodObj(obj, enginePkgPath) {
		return fmt.Sprintf("%s.RunConfig.%s", enginePkgPath, obj.Name()), true
	}
	return "", false
}

func isHoldoutRunConfigFieldObj(obj types.Object, enginePkgPath string) bool {
	v, ok := obj.(*types.Var)
	return ok && v.IsField() && holdoutRunConfigFields[v.Name()] && isStructFieldOf(v, enginePkgPath, "RunConfig")
}

func isHoldoutRunConfigMethodObj(obj types.Object, enginePkgPath string) bool {
	fn, ok := obj.(*types.Func)
	if !ok || !holdoutRunConfigMethods[fn.Name()] {
		return false
	}
	sig, ok := fn.Type().(*types.Signature)
	if !ok || sig.Recv() == nil {
		return false
	}
	return isTargetNamedOrDefinedStruct(derefUnalias(sig.Recv().Type()), enginePkgPath, "RunConfig")
}

func isStructFieldOf(field *types.Var, pkgPath, typeName string) bool {
	if field == nil || field.Pkg() == nil || field.Pkg().Path() != pkgPath {
		return false
	}
	tn, ok := field.Pkg().Scope().Lookup(typeName).(*types.TypeName)
	if !ok || tn == nil {
		return false
	}
	st, ok := tn.Type().Underlying().(*types.Struct)
	if !ok {
		return false
	}
	orig := field.Origin()
	for i := 0; i < st.NumFields(); i++ {
		if st.Field(i).Origin() == orig {
			return true
		}
	}
	return false
}

func isTargetNamedOrDefinedStruct(t types.Type, pkgPath, typeName string) bool {
	if t == nil {
		return false
	}
	t = types.Unalias(t)
	if isNamedType(t, pkgPath, typeName) {
		return true
	}
	st, ok := t.Underlying().(*types.Struct)
	if !ok || st.NumFields() == 0 {
		return false
	}
	return isStructFieldOf(st.Field(0), pkgPath, typeName)
}

func isUntypedNil(info *types.Info, expr ast.Expr) bool {
	if info == nil || expr == nil {
		return false
	}
	tv, ok := info.Types[expr]
	if !ok || !tv.IsNil() {
		return false
	}
	b, ok := tv.Type.(*types.Basic)
	return ok && b.Kind() == types.UntypedNil
}

func isReflectOrDecoderObj(obj types.Object) (string, bool) {
	if obj == nil || obj.Pkg() == nil {
		return "", false
	}
	if obj.Pkg().Path() == "reflect" {
		return "reflect." + obj.Name(), true
	}
	if isPkgScopeObj(obj, "encoding/json", "Unmarshal") {
		return "json.Unmarshal", true
	}
	if isPkgScopeObj(obj, "encoding/xml", "Unmarshal") {
		return "xml.Unmarshal", true
	}
	return decoderMethodName(obj)
}

func decoderMethodName(obj types.Object) (string, bool) {
	fn, ok := obj.(*types.Func)
	if !ok {
		return "", false
	}
	sig, ok := fn.Type().(*types.Signature)
	if !ok || sig.Recv() == nil {
		return "", false
	}
	recvType := derefUnalias(sig.Recv().Type())
	if isNamedType(recvType, "encoding/json", "Decoder") && fn.Name() == "Decode" {
		return "(*json.Decoder).Decode", true
	}
	if isNamedType(recvType, "encoding/xml", "Decoder") && (fn.Name() == "Decode" || fn.Name() == "DecodeElement") {
		return "(*xml.Decoder)." + fn.Name(), true
	}
	if isNamedType(recvType, "encoding/gob", "Decoder") && fn.Name() == "Decode" {
		return "(*gob.Decoder).Decode", true
	}
	return "", false
}

func httpRequestFieldName(expr ast.Expr, info *types.Info) (string, bool) {
	sel, ok := unwrapParens(expr).(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	if selection, ok := info.Selections[sel]; ok && selection.Kind() == types.FieldVal {
		if v, ok := selection.Obj().(*types.Var); ok && v.IsField() && isStructFieldOf(v, "net/http", "Request") {
			return v.Name(), true
		}
	}
	if v, ok := info.Uses[sel.Sel].(*types.Var); ok && v.IsField() && isStructFieldOf(v, "net/http", "Request") {
		return v.Name(), true
	}
	return "", false
}
