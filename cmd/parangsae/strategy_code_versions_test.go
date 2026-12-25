package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

const (
	stratRepoRoot         = "../.."
	stratRegistryRel      = "cmd/parangsae/strategy_registry.go"
	stratCodeVersionsRel  = "cmd/parangsae/strategy_code_versions.go"
	stratCmdPkgPath       = "github.com/KimSeogyu/parangsae/cmd/parangsae"
	stratSignalPkgPath    = "github.com/KimSeogyu/parangsae/internal/signal"
	stratRepoImportPrefix = "github.com/KimSeogyu/parangsae/"
)

var allowedStratInternalDirs = []string{
	"cmd/parangsae",
	"internal/court",
	"internal/eval",
	"internal/event",
	"internal/fixed",
	"internal/forward",
	"internal/ledger",
	"internal/runtime",
	"internal/signal",
	"internal/spec",
	"internal/storage/parquet",
	"internal/timeline",
}

func isHex64Lower(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func TestStrategyTablesContainNoFunctionsOrNonTableGlobals(t *testing.T) {
	t.Parallel()
	tables := map[string]string{
		stratRegistryRel:     "strategyRegistryEntries",
		stratCodeVersionsRel: "strategyCodeVersions",
	}
	fset := token.NewFileSet()
	for rel, wantVar := range tables {
		af, err := parser.ParseFile(fset, filepath.Join(stratRepoRoot, rel), nil, parser.ParseComments)
		if err != nil {
			t.Fatalf("parse %s: %v", rel, err)
		}
		checkPureDataTableAST(t, rel, wantVar, af)
	}
}

func checkPureDataTableAST(t *testing.T, rel, wantVar string, af *ast.File) {
	t.Helper()
	ast.Inspect(af, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncDecl:
			t.Errorf("%s must not contain function declaration %s", rel, x.Name.Name)
		case *ast.FuncLit:
			t.Errorf("%s must not contain anonymous function literal", rel)
		}
		return true
	})
	for _, decl := range af.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok {
			t.Errorf("%s contains disallowed declaration %T", rel, decl)
			continue
		}
		checkGenDeclPureTable(t, rel, wantVar, gd)
	}
}

func checkGenDeclPureTable(t *testing.T, rel, wantVar string, gd *ast.GenDecl) {
	t.Helper()
	if gd.Tok == token.IMPORT {
		return
	}
	if gd.Tok != token.VAR {
		t.Errorf("%s must only declare var %s, found %s", rel, wantVar, gd.Tok)
		return
	}
	for _, specNode := range gd.Specs {
		vs, ok := specNode.(*ast.ValueSpec)
		if !ok || len(vs.Names) != 1 || vs.Names[0].Name != wantVar {
			t.Errorf("%s contains disallowed non-table global", rel)
		}
	}
}

func TestStrategyRegistryAndCodeVersionsBijection(t *testing.T) {
	t.Parallel()
	seenCLI := make(map[string]bool, len(strategyRegistryEntries))
	seenID := make(map[string]bool, len(strategyRegistryEntries))
	for _, entry := range strategyRegistryEntries {
		if entry.CLIKey == "" || entry.StrategyID == "" {
			t.Fatalf("empty CLIKey or StrategyID in %+v", entry)
		}
		if seenCLI[entry.CLIKey] {
			t.Fatalf("duplicate CLIKey %q", entry.CLIKey)
		}
		if seenID[entry.StrategyID] {
			t.Fatalf("duplicate StrategyID %q", entry.StrategyID)
		}
		seenCLI[entry.CLIKey] = true
		seenID[entry.StrategyID] = true
		if !entry.AssetClass.Valid() || entry.BarInterval == "" || entry.Factory == nil {
			t.Fatalf("invalid descriptor %q (%s)", entry.CLIKey, entry.StrategyID)
		}
		sha, ok := strategyCodeVersions[entry.StrategyID]
		if !ok {
			t.Errorf("missing strategyCodeVersions entry for %q", entry.StrategyID)
			continue
		}
		if dByKey, okKey := lookupStrategyByCLIKey(entry.CLIKey); !okKey || dByKey.StrategyID != entry.StrategyID {
			t.Errorf("lookupStrategyByCLIKey(%q) mismatch", entry.CLIKey)
		}
		if dByID, okID := lookupStrategyByID(entry.StrategyID); !okID || dByID.CLIKey != entry.CLIKey {
			t.Errorf("lookupStrategyByID(%q) mismatch", entry.StrategyID)
		}
		if gotSHA, okSHA := strategyCodeSHA256(entry.StrategyID); !okSHA || gotSHA != sha {
			t.Errorf("strategyCodeSHA256(%q) mismatch", entry.StrategyID)
		}
		if !isHex64Lower(sha) {
			t.Errorf("strategyCodeVersions[%q] must be 64-hex lowercase, got %q", entry.StrategyID, sha)
		}
	}
	for id := range strategyCodeVersions {
		if !seenID[id] {
			t.Errorf("extra strategyCodeVersions key %q not present in strategyRegistryEntries", id)
		}
	}
}

type stratClosureEnv struct {
	fset         *token.FileSet
	info         *types.Info
	cmdPkg       *types.Package
	signalPkg    *types.Package
	filesByRel   map[string]*ast.File
	funcDecls    map[*types.Func]*ast.FuncDecl
	varInits     map[*types.Var]ast.Expr
	regEntries   []*ast.CompositeLit
	cleanEntries []*ast.CompositeLit
	cleanFset    *token.FileSet
}

func isStratRaceBuild() bool {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return false
	}
	for _, s := range bi.Settings {
		if s.Key == "-race" && s.Value == "true" {
			return true
		}
	}
	return false
}

func loadStratExportMap(t *testing.T) map[string]string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	args := []string{"list", "-export", "-json", "-deps"}
	if isStratRaceBuild() {
		args = append(args, "-race")
	}
	args = append(args, "./cmd/parangsae")
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = stratRepoRoot
	raw, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -export -json -deps ./cmd/parangsae: %v", err)
	}
	exports := make(map[string]string)
	dec := json.NewDecoder(bytes.NewReader(raw))
	for {
		var pkg struct {
			ImportPath string
			Export     string
		}
		if err := dec.Decode(&pkg); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatal(err)
		}
		if pkg.ImportPath != "" && pkg.Export != "" {
			exports[pkg.ImportPath] = pkg.Export
		}
	}
	return exports
}

type hybridStratImporter struct {
	base   types.Importer
	loaded map[string]*types.Package
}

func (h *hybridStratImporter) Import(path string) (*types.Package, error) {
	if pkg, ok := h.loaded[path]; ok {
		return pkg, nil
	}
	return h.base.Import(path)
}

func parseDirGoFiles(t *testing.T, fset *token.FileSet, relDir string, mode parser.Mode) ([]*ast.File, map[string]*ast.File) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(stratRepoRoot, relDir))
	if err != nil {
		t.Fatal(err)
	}
	var list []*ast.File
	byRel := make(map[string]*ast.File)
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		rel := relDir + "/" + name
		af, err := parser.ParseFile(fset, filepath.Join(stratRepoRoot, rel), nil, mode)
		if err != nil {
			t.Fatal(err)
		}
		list = append(list, af)
		byRel[rel] = af
	}
	return list, byRel
}

func buildStratClosureEnv(t *testing.T) *stratClosureEnv {
	t.Helper()
	exports := loadStratExportMap(t)
	fset := token.NewFileSet()
	baseImp := importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		exp, ok := exports[path]
		if !ok {
			return nil, fmt.Errorf("missing export for %s", path)
		}
		return os.Open(exp)
	})
	info := &types.Info{
		Defs:       make(map[*ast.Ident]types.Object),
		Uses:       make(map[*ast.Ident]types.Object),
		Selections: make(map[*ast.SelectorExpr]*types.Selection),
		Types:      make(map[ast.Expr]types.TypeAndValue),
	}
	sigAST, sigFiles := parseDirGoFiles(t, fset, "internal/signal", 0)
	sigPkg, err := (&types.Config{Importer: baseImp}).Check(stratSignalPkgPath, fset, sigAST, info)
	if err != nil {
		t.Fatalf("typecheck internal/signal: %v", err)
	}
	cmdImp := &hybridStratImporter{base: baseImp, loaded: map[string]*types.Package{stratSignalPkgPath: sigPkg}}
	cmdAST, cmdFiles := parseDirGoFiles(t, fset, "cmd/parangsae", 0)
	cmdPkg, err := (&types.Config{Importer: cmdImp}).Check(stratCmdPkgPath, fset, cmdAST, info)
	if err != nil {
		t.Fatalf("typecheck cmd/parangsae: %v", err)
	}
	filesByRel := make(map[string]*ast.File, len(sigFiles)+len(cmdFiles))
	for k, v := range sigFiles {
		filesByRel[k] = v
	}
	for k, v := range cmdFiles {
		filesByRel[k] = v
	}
	env := &stratClosureEnv{
		fset:       fset,
		info:       info,
		cmdPkg:     cmdPkg,
		signalPkg:  sigPkg,
		filesByRel: filesByRel,
		funcDecls:  make(map[*types.Func]*ast.FuncDecl),
		varInits:   make(map[*types.Var]ast.Expr),
		cleanFset:  token.NewFileSet(),
	}
	env.indexDeclarations(t)
	return env
}

func (e *stratClosureEnv) indexDeclarations(t *testing.T) {
	t.Helper()
	for _, af := range e.filesByRel {
		for _, decl := range af.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if fn, ok := e.info.Defs[d.Name].(*types.Func); ok {
					e.funcDecls[fn] = d
				}
			case *ast.GenDecl:
				e.indexVarInits(d)
			}
		}
	}
	e.regEntries = extractRegistryEntryLits(t, e.filesByRel[stratRegistryRel])
	cleanAF, err := parser.ParseFile(e.cleanFset, filepath.Join(stratRepoRoot, stratRegistryRel), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	e.cleanEntries = extractRegistryEntryLits(t, cleanAF)
}

func (e *stratClosureEnv) indexVarInits(gd *ast.GenDecl) {
	if gd.Tok != token.VAR {
		return
	}
	for _, sp := range gd.Specs {
		vs, ok := sp.(*ast.ValueSpec)
		if !ok {
			continue
		}
		for i, name := range vs.Names {
			if i < len(vs.Values) {
				if v, ok := e.info.Defs[name].(*types.Var); ok {
					e.varInits[v] = vs.Values[i]
				}
			}
		}
	}
}

func extractRegistryEntryLits(t *testing.T, af *ast.File) []*ast.CompositeLit {
	t.Helper()
	for _, decl := range af.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.VAR {
			continue
		}
		for _, sp := range gd.Specs {
			vs, ok := sp.(*ast.ValueSpec)
			if !ok || len(vs.Names) != 1 || vs.Names[0].Name != "strategyRegistryEntries" || len(vs.Values) != 1 {
				continue
			}
			cl, ok := vs.Values[0].(*ast.CompositeLit)
			if !ok {
				t.Fatalf("strategyRegistryEntries initializer must be composite literal")
			}
			out := make([]*ast.CompositeLit, len(cl.Elts))
			for i, elt := range cl.Elts {
				lit, ok := elt.(*ast.CompositeLit)
				if !ok {
					t.Fatalf("entry %d is %T, want *ast.CompositeLit", i, elt)
				}
				out[i] = lit
			}
			return out
		}
	}
	t.Fatalf("strategyRegistryEntries not found in %s", stratRegistryRel)
	return nil
}

func isAllowedStratInternalImport(importPath string) bool {
	if importPath == strings.TrimSuffix(stratRepoImportPrefix, "/") {
		return false
	}
	if !strings.HasPrefix(importPath, stratRepoImportPrefix) {
		return true
	}
	for _, dir := range allowedStratInternalDirs {
		full := stratRepoImportPrefix + dir
		if importPath == full || strings.HasPrefix(importPath, full+"/") {
			return true
		}
	}
	return false
}

func (e *stratClosureEnv) relForPos(pos token.Pos) (string, bool) {
	if !pos.IsValid() {
		return "", false
	}
	abs := e.fset.Position(pos).Filename
	rel, err := filepath.Rel(stratRepoRoot, abs)
	if err != nil {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

func (e *stratClosureEnv) isTrackedPkg(pkg *types.Package) bool {
	return pkg != nil && (pkg == e.cmdPkg || pkg == e.signalPkg)
}

type closureWalkState struct {
	env      *stratClosureEnv
	t        *testing.T
	seenObj  map[types.Object]bool
	seenType map[types.Type]bool
	files    map[string]bool
	objQ     []types.Object
	typeQ    []types.Type
}

func (w *closureWalkState) enqueueObj(obj types.Object) {
	if obj == nil || w.seenObj[obj] {
		return
	}
	w.seenObj[obj] = true
	if obj.Pkg() != nil && !isAllowedStratInternalImport(obj.Pkg().Path()) {
		w.t.Errorf("strategy closure references disallowed internal package %s (%s)", obj.Pkg().Path(), obj.Name())
		return
	}
	w.objQ = append(w.objQ, obj)
}

func (w *closureWalkState) enqueueType(typ types.Type) {
	if typ == nil || w.seenType[typ] {
		return
	}
	w.seenType[typ] = true
	w.typeQ = append(w.typeQ, typ)
}

func (w *closureWalkState) enqueueAST(node ast.Node) {
	if node == nil {
		return
	}
	ast.Inspect(node, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			w.enqueueObj(w.env.info.Uses[id])
			w.enqueueObj(w.env.info.Defs[id])
		}
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if s := w.env.info.Selections[sel]; s != nil {
				w.enqueueObj(s.Obj())
			}
		}
		if expr, ok := n.(ast.Expr); ok {
			if tv, has := w.env.info.Types[expr]; has {
				w.enqueueType(tv.Type)
			}
		}
		return true
	})
}

func (w *closureWalkState) recordFileForObj(obj types.Object) {
	if !w.env.isTrackedPkg(obj.Pkg()) || obj.Parent() != obj.Pkg().Scope() && !isMethodOrField(obj) {
		return
	}
	rel, ok := w.env.relForPos(obj.Pos())
	if !ok || rel == stratRegistryRel || rel == stratCodeVersionsRel {
		return
	}
	if strings.HasPrefix(rel, "cmd/parangsae/court") {
		w.t.Errorf("strategy closure reaches court file %s via %s", rel, obj.Name())
		return
	}
	if strings.HasPrefix(rel, "cmd/parangsae/") && !strings.HasPrefix(rel, "cmd/parangsae/strategy_") {
		w.t.Errorf("strategy closure reaches non-strategy command file %s via %s", rel, obj.Name())
		return
	}
	w.files[rel] = true
}

func isMethodOrField(obj types.Object) bool {
	if fn, ok := obj.(*types.Func); ok {
		return fn.Type().(*types.Signature).Recv() != nil
	}
	v, ok := obj.(*types.Var)
	return ok && v.IsField()
}

func (w *closureWalkState) processObj(obj types.Object) {
	w.recordFileForObj(obj)
	w.enqueueType(obj.Type())
	if !w.env.isTrackedPkg(obj.Pkg()) {
		return
	}
	switch x := obj.(type) {
	case *types.Func:
		if decl := w.env.funcDecls[x]; decl != nil {
			w.enqueueAST(decl)
		}
	case *types.Var:
		if initExpr := w.env.varInits[x]; initExpr != nil {
			w.enqueueAST(initExpr)
		}
	}
}

func (w *closureWalkState) processType(typ types.Type) {
	switch t := typ.(type) {
	case *types.Pointer:
		w.enqueueType(t.Elem())
	case *types.Slice:
		w.enqueueType(t.Elem())
	case *types.Array:
		w.enqueueType(t.Elem())
	case *types.Map:
		w.enqueueType(t.Key())
		w.enqueueType(t.Elem())
	case *types.Chan:
		w.enqueueType(t.Elem())
	case *types.Struct:
		for i := 0; i < t.NumFields(); i++ {
			w.enqueueObj(t.Field(i))
		}
	case *types.Signature:
		w.enqueueTuple(t.Params())
		w.enqueueTuple(t.Results())
	case *types.Interface:
		for i := 0; i < t.NumMethods(); i++ {
			w.enqueueObj(t.Method(i))
		}
	case *types.Named:
		w.processNamedType(t)
	}
}

func (w *closureWalkState) enqueueTuple(tup *types.Tuple) {
	if tup == nil {
		return
	}
	for i := 0; i < tup.Len(); i++ {
		w.enqueueType(tup.At(i).Type())
	}
}

func (w *closureWalkState) processNamedType(t *types.Named) {
	obj := t.Obj()
	w.enqueueObj(obj)
	w.enqueueType(t.Underlying())
	if !w.env.isTrackedPkg(obj.Pkg()) {
		return
	}
	for _, ms := range []*types.MethodSet{types.NewMethodSet(t), types.NewMethodSet(types.NewPointer(t))} {
		for i := 0; i < ms.Len(); i++ {
			w.enqueueObj(ms.At(i).Obj())
		}
	}
}

func (e *stratClosureEnv) computeEntrySHA256(t *testing.T, idx int) string {
	t.Helper()
	w := &closureWalkState{
		env:      e,
		t:        t,
		seenObj:  make(map[types.Object]bool),
		seenType: make(map[types.Type]bool),
		files:    make(map[string]bool),
	}
	for _, elt := range e.regEntries[idx].Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			w.enqueueAST(kv.Value)
		} else {
			w.enqueueAST(elt)
		}
	}
	for len(w.objQ) > 0 || len(w.typeQ) > 0 {
		for len(w.objQ) > 0 {
			obj := w.objQ[0]
			w.objQ = w.objQ[1:]
			w.processObj(obj)
		}
		for len(w.typeQ) > 0 {
			typ := w.typeQ[0]
			w.typeQ = w.typeQ[1:]
			w.processType(typ)
		}
	}
	rels := make([]string, 0, len(w.files))
	for rel := range w.files {
		rels = append(rels, rel)
		if af := e.filesByRel[rel]; af != nil {
			for _, imp := range af.Imports {
				p := strings.Trim(imp.Path.Value, "\"")
				if !isAllowedStratInternalImport(p) {
					t.Errorf("%s imports disallowed internal package %s", rel, p)
				}
			}
		}
	}
	sort.Strings(rels)
	var entryBuf bytes.Buffer
	if err := format.Node(&entryBuf, e.cleanFset, e.cleanEntries[idx]); err != nil {
		t.Fatalf("format entry %d: %v", idx, err)
	}
	h := sha256.New()
	_, _ = h.Write([]byte("entry\x00"))
	_, _ = h.Write(entryBuf.Bytes())
	_, _ = h.Write([]byte{0})
	for _, rel := range rels {
		src, err := os.ReadFile(filepath.Join(stratRepoRoot, rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		_, _ = h.Write([]byte(rel))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write(src)
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func TestStrategyCodeVersionsMatchTypeAndMethodClosure(t *testing.T) {
	t.Parallel()
	env := buildStratClosureEnv(t)
	if len(env.regEntries) != len(strategyRegistryEntries) {
		t.Fatalf("AST entry count %d != runtime entry count %d", len(env.regEntries), len(strategyRegistryEntries))
	}
	var updates []string
	for i, entry := range strategyRegistryEntries {
		got := env.computeEntrySHA256(t, i)
		want := strategyCodeVersions[entry.StrategyID]
		if got != want {
			updates = append(updates, fmt.Sprintf("%q: %q,", entry.StrategyID, got))
			t.Errorf("%s: code version mismatch: got %s, want %s", entry.StrategyID, got, want)
		}
	}
	if len(updates) > 0 {
		slices.Sort(updates)
		t.Logf("update strategy_code_versions.go entries:\n%s", strings.Join(updates, "\n"))
	}
}
