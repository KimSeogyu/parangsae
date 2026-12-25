package archcheck

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"strings"
)

type typeCheckInput struct {
	fset       *token.FileSet
	info       *types.Info
	unit       *pkgUnit
	modulePath string
	policy     *Policy
	extUsesNet map[string]bool
}

type typeCheckCtx struct {
	fset                  *token.FileSet
	info                  *types.Info
	unit                  *pkgUnit
	modulePath            string
	policy                *Policy
	facadePkgPath         string
	forwardPkgPath        string
	parquetPkgPath        string
	secretsPkgPath        string
	timelinePkgPath       string
	allowNetRead          bool
	allowNetWrite         bool
	allowReadRPCPost      bool
	allowLocalIPC         bool
	allowTxSign           bool
	allowFactSeal         bool
	allowCausalCombinator bool
	allowProc             bool
	allowEnv              bool
	allowFSW              bool
	allowHoldoutMint      bool
	allowHoldoutRead      bool
	allowedNewReqIdents   map[*ast.Ident]bool
	allowedLocalIPCIdents map[*ast.Ident]bool
	allowedCausalZeroLits map[*ast.CompositeLit]bool
	extUsesNet            map[string]bool
	nonNilErrSentinels    map[types.Object]bool
	mutatedVars           map[types.Object]bool
	aliasedCallee         map[types.Object]types.Object
	varAssignedTypes      map[types.Object][]types.Type
	violations            []Violation
}

func newTypeCheckCtx(in typeCheckInput) *typeCheckCtx {
	mod := in.unit.modName
	eff := in.policy.AllowedEff[mod]
	caps := in.policy.AllowedCaps[mod]
	return &typeCheckCtx{
		fset:                  in.fset,
		info:                  in.info,
		unit:                  in.unit,
		modulePath:            in.modulePath,
		policy:                in.policy,
		facadePkgPath:         in.modulePath,
		forwardPkgPath:        in.modulePath + "/internal/forward",
		parquetPkgPath:        in.modulePath + "/internal/storage/parquet",
		secretsPkgPath:        in.modulePath + "/internal/secrets",
		timelinePkgPath:       in.modulePath + "/internal/timeline",
		allowNetRead:          eff["market_net"] || eff["exec_net"],
		allowNetWrite:         eff["exec_net"],
		allowReadRPCPost:      caps["read_rpc_post"],
		allowLocalIPC:         caps["local_ipc"],
		allowTxSign:           caps["tx_sign"],
		allowFactSeal:         caps["fact_seal"],
		allowCausalCombinator: caps["causal_combinator"],
		allowProc:             eff["process"],
		allowEnv:              eff["env"],
		allowFSW:              eff["fs_write"],
		allowHoldoutMint:      caps["holdout_mint"],
		allowHoldoutRead:      caps["holdout_read"],
		allowedNewReqIdents:   make(map[*ast.Ident]bool),
		allowedLocalIPCIdents: make(map[*ast.Ident]bool),
		allowedCausalZeroLits: make(map[*ast.CompositeLit]bool),
		extUsesNet:            in.extUsesNet,
		nonNilErrSentinels:    make(map[types.Object]bool),
		mutatedVars:           make(map[types.Object]bool),
		aliasedCallee:         make(map[types.Object]types.Object),
		varAssignedTypes:      make(map[types.Object][]types.Type),
	}
}

func (c *typeCheckCtx) run() []Violation {
	c.recordAssignments()
	for _, f := range c.unit.files {
		c.walkNode(f, nil)
	}
	c.checkGenericInstances()
	c.checkUses()
	c.checkSelections()
	return c.violations
}

func (c *typeCheckCtx) emit(pos token.Position, rule, msg string) {
	c.violations = append(c.violations, Violation{
		File: pos.Filename,
		Line: pos.Line,
		Rule: rule,
		Msg:  msg,
	})
}

func (c *typeCheckCtx) recordAssignments() {
	for _, f := range c.unit.files {
		ast.Inspect(f, c.recordAssignNode)
	}
}

func (c *typeCheckCtx) recordAssignNode(n ast.Node) bool {
	switch x := n.(type) {
	case *ast.ValueSpec:
		c.recordAssignValueSpec(x)
	case *ast.AssignStmt:
		c.recordAssignStmt(x)
	}
	return true
}

func (c *typeCheckCtx) recordAssignValueSpec(x *ast.ValueSpec) {
	for i, id := range x.Names {
		if i < len(x.Values) {
			c.recordAssign(id, x.Values[i])
			c.recordErrSentinel(id, x.Values[i])
		}
	}
}

func (c *typeCheckCtx) recordAssignStmt(x *ast.AssignStmt) {
	for _, lhs := range x.Lhs {
		if id, ok := unwrapParens(lhs).(*ast.Ident); ok {
			if obj := c.info.Uses[id]; obj != nil {
				c.mutatedVars[obj] = true
			}
		}
	}
	if len(x.Lhs) != len(x.Rhs) {
		return
	}
	for i, lhs := range x.Lhs {
		if id, ok := unwrapParens(lhs).(*ast.Ident); ok {
			c.recordAssign(id, x.Rhs[i])
		}
	}
}

func (c *typeCheckCtx) recordErrSentinel(lhsIdent *ast.Ident, rhs ast.Expr) {
	if lhsIdent == nil || rhs == nil || !strings.HasPrefix(lhsIdent.Name, "Err") {
		return
	}
	obj := c.info.Defs[lhsIdent]
	if obj == nil || obj.Pkg() == nil || obj.Parent() != obj.Pkg().Scope() {
		return
	}
	if isErrNewOrErrorfCall(c.info, unwrapParens(rhs)) {
		c.nonNilErrSentinels[obj] = true
	}
}

func (c *typeCheckCtx) recordAssign(lhsIdent *ast.Ident, rhs ast.Expr) {
	if lhsIdent == nil || lhsIdent.Name == "_" || rhs == nil {
		return
	}
	lhsObj := lookupIdentObj(c.info, lhsIdent)
	if lhsObj == nil {
		return
	}
	c.recordCalleeAlias(lhsObj, rhs)
	c.varAssignedTypes[lhsObj] = append(c.varAssignedTypes[lhsObj], collectExprTypes(rhs, c.info, nil)...)
}

func (c *typeCheckCtx) recordCalleeAlias(lhsObj types.Object, rhs ast.Expr) {
	rhsCid := extractCalleeIdent(rhs)
	if rhsCid == nil {
		return
	}
	if _, isCall := unwrapParens(rhs).(*ast.CallExpr); isCall {
		return
	}
	if rhsObj := c.info.Uses[rhsCid]; rhsObj != nil {
		c.aliasedCallee[lhsObj] = rhsObj
	}
}

func (c *typeCheckCtx) walkNode(n ast.Node, curSig *types.Signature) {
	if n == nil {
		return
	}
	switch x := n.(type) {
	case *ast.FuncDecl:
		c.walkFuncDecl(x, curSig)
		return
	case *ast.FuncLit:
		c.walkFuncLit(x, curSig)
		return
	default:
		c.visitNode(n, curSig)
	}
	ast.Inspect(n, func(child ast.Node) bool {
		if child == nil || child == n {
			return true
		}
		c.walkNode(child, curSig)
		return false
	})
}

func (c *typeCheckCtx) visitNode(n ast.Node, curSig *types.Signature) {
	switch x := n.(type) {
	case *ast.CallExpr:
		c.walkCallExpr(x)
	case *ast.ValueSpec:
		c.walkValueSpec(x)
	case *ast.FuncType:
		c.walkFuncType(x)
	case *ast.CompositeLit:
		c.walkCompositeLit(x)
	case *ast.AssignStmt:
		c.walkAssignStmt(x)
	case *ast.SendStmt:
		c.checkSendStmt(x)
	case *ast.ReturnStmt:
		c.checkReturnStmt(x, curSig)
	case *ast.TypeAssertExpr:
		c.checkTypeAssert(x)
	case *ast.TypeSwitchStmt:
		c.checkTypeSwitch(x)
	case *ast.IndexExpr:
		c.walkIndexExpr(x)
	case *ast.IncDecStmt:
		c.walkIncDecStmt(x)
	case *ast.UnaryExpr:
		c.walkUnaryExpr(x)
	}
}

func (c *typeCheckCtx) walkFuncDecl(x *ast.FuncDecl, curSig *types.Signature) {
	if x.Recv != nil {
		c.walkNode(x.Recv, curSig)
	}
	if x.Type != nil {
		c.walkNode(x.Type, curSig)
	}
	nextSig := c.funcDeclSignature(x, curSig)
	if x.Body != nil {
		c.walkNode(x.Body, nextSig)
	}
}

func (c *typeCheckCtx) funcDeclSignature(x *ast.FuncDecl, fallback *types.Signature) *types.Signature {
	if x.Name == nil {
		return fallback
	}
	obj := c.info.Defs[x.Name]
	if obj == nil || obj.Type() == nil {
		return fallback
	}
	if sig, ok := types.Unalias(obj.Type()).Underlying().(*types.Signature); ok {
		return sig
	}
	return fallback
}

func (c *typeCheckCtx) walkFuncLit(x *ast.FuncLit, curSig *types.Signature) {
	if x.Type != nil {
		c.walkNode(x.Type, curSig)
	}
	nextSig := curSig
	if tv, ok := c.info.Types[x]; ok && tv.Type != nil {
		if sig, ok := types.Unalias(tv.Type).Underlying().(*types.Signature); ok {
			nextSig = sig
		}
	}
	if x.Body != nil {
		c.walkNode(x.Body, nextSig)
	}
}

func (c *typeCheckCtx) checkGenericInstances() {
	for ident, inst := range c.info.Instances {
		if inst.TypeArgs == nil {
			continue
		}
		pos := c.fset.Position(ident.Pos())
		for i := 0; i < inst.TypeArgs.Len(); i++ {
			c.checkGenericTypeArg(pos, inst.TypeArgs.At(i))
		}
	}
}

func (c *typeCheckCtx) checkGenericTypeArg(pos token.Position, ta types.Type) {
	if !c.allowNetWrite && c.containsProtected(ta, matchHTTPRequest) {
		c.emit(pos, "effect_exec_net", fmt.Sprintf("module %s may not instantiate generic with net/http.Request without exec_net effect", c.unit.modName))
	}
	if c.unit.modName != "internal/timeline" && c.containsProtected(ta, c.matchCausal) {
		c.emit(pos, "causal_sealed", fmt.Sprintf("module %s may not instantiate generic with timeline.Causal outside internal/timeline", c.unit.modName))
	}
	if !c.allowHoldoutRead && c.containsProtected(ta, c.matchHoldout) {
		c.emit(pos, "cap_holdout_read", fmt.Sprintf("module %s may not instantiate generic with holdout-protected type without holdout_read capability", c.unit.modName))
	}
}
