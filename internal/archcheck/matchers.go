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

func isHoldoutProtectedObj(obj types.Object, forwardPkgPath, parquetPkgPath string) (string, bool) {
	if obj == nil || obj.Pkg() == nil {
		return "", false
	}
	pkgPath := obj.Pkg().Path()
	if pkgPath == forwardPkgPath {
		if obj.Parent() == obj.Pkg().Scope() && obj.Name() == "HoldoutUnlockToken" {
			return fmt.Sprintf("%s.HoldoutUnlockToken", forwardPkgPath), true
		}
		if v, ok := obj.(*types.Var); ok && v.IsField() && isStructFieldOf(v, forwardPkgPath, "HoldoutUnlockToken") {
			return fmt.Sprintf("%s.HoldoutUnlockToken.%s", forwardPkgPath, obj.Name()), true
		}
		return isHoldoutForwardFuncObj(obj, forwardPkgPath)
	}
	if pkgPath == parquetPkgPath {
		if fn, ok := obj.(*types.Func); ok && fn.Name() == "OpenHoldout" {
			return fmt.Sprintf("%s.OpenHoldout", parquetPkgPath), true
		}
	}
	return "", false
}

func isHoldoutForwardFuncObj(obj types.Object, forwardPkgPath string) (string, bool) {
	fn, ok := obj.(*types.Func)
	if !ok {
		return "", false
	}
	sig, ok := fn.Type().(*types.Signature)
	if !ok || sig.Recv() == nil {
		return "", false
	}
	recvBase := derefUnalias(sig.Recv().Type())
	if isNamedType(recvBase, forwardPkgPath, "HoldoutUnlockToken") {
		return fmt.Sprintf("%s.HoldoutUnlockToken.%s", forwardPkgPath, fn.Name()), true
	}
	if fn.Name() == "OpenHoldout" && isNamedType(recvBase, forwardPkgPath, "FactIteratorFactory") {
		return fmt.Sprintf("%s.FactIteratorFactory.OpenHoldout", forwardPkgPath), true
	}
	return "", false
}

func isHoldoutFactoryReceiver(t types.Type, forwardPkgPath, parquetPkgPath string) bool {
	if isNamedType(t, forwardPkgPath, "FactIteratorFactory") {
		return true
	}
	named, ok := t.(*types.Named)
	if !ok {
		return false
	}
	obj := named.Obj()
	return obj != nil && obj.Pkg() != nil && obj.Pkg().Path() == parquetPkgPath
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
