package archcheck

import (
	"fmt"
	"go/ast"
	"go/build"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

type pkgDiscoverer struct {
	repoRoot   string
	modulePath string
	policy     *Policy
	fset       *token.FileSet
	byDir      map[string]*pkgUnit
	violations []Violation
}

func discoverPackages(repoRoot, modulePath string, policy *Policy, fset *token.FileSet) ([]*pkgUnit, []Violation, error) {
	d := pkgDiscoverer{
		repoRoot:   repoRoot,
		modulePath: modulePath,
		policy:     policy,
		fset:       fset,
		byDir:      make(map[string]*pkgUnit),
	}
	if err := filepath.WalkDir(repoRoot, d.walk); err != nil {
		return nil, nil, err
	}
	out := make([]*pkgUnit, 0, len(d.byDir))
	for _, u := range d.byDir {
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].importPath < out[j].importPath
	})
	return out, d.violations, nil
}

func shouldSkipDir(name string) bool {
	return (len(name) > 1 && strings.HasPrefix(name, ".")) || name == "vendor" || name == "testdata"
}

func (d *pkgDiscoverer) isRootOutputDir(path string) bool {
	return path == filepath.Join(d.repoRoot, "target") || filepath.Dir(path) == filepath.Join(d.repoRoot, "data")
}

func (d *pkgDiscoverer) walk(path string, entry fs.DirEntry, err error) error {
	if err != nil {
		return err
	}
	if entry.IsDir() {
		if path != d.repoRoot && (shouldSkipDir(entry.Name()) || path == filepath.Join(d.repoRoot, "target")) {
			return filepath.SkipDir
		}
		return nil
	}
	if strings.HasSuffix(entry.Name(), ".s") {
		d.violations = append(d.violations, Violation{
			File: path,
			Line: 1,
			Rule: "forbid_asm",
			Msg:  "first-party assembly (.s) file is forbidden",
		})
		return nil
	}
	if !strings.HasSuffix(entry.Name(), ".go") {
		return nil
	}
	return d.addGoFile(path, entry.Name())
}

func (d *pkgDiscoverer) addGoFile(path, name string) error {
	unit, err := d.unitForFile(path)
	if err != nil {
		return err
	}
	f, err := parser.ParseFile(d.fset, path, nil, parser.ParseComments)
	if err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	if strings.HasSuffix(name, "_test.go") {
		unit.testFiles = append(unit.testFiles, f)
		unit.testPaths = append(unit.testPaths, path)
		return nil
	}
	unit.allFiles = append(unit.allFiles, f)
	unit.allPaths = append(unit.allPaths, path)
	ctxt := build.Default
	ctxt.CgoEnabled = false
	if matched, matchErr := ctxt.MatchFile(filepath.Dir(path), name); matchErr == nil && matched {
		unit.files = append(unit.files, f)
		unit.filePaths = append(unit.filePaths, path)
	}
	return nil
}

func (d *pkgDiscoverer) unitForFile(path string) (*pkgUnit, error) {
	dir := filepath.Dir(path)
	if unit := d.byDir[dir]; unit != nil {
		return unit, nil
	}
	relDir, err := filepath.Rel(d.repoRoot, dir)
	if err != nil {
		return nil, err
	}
	relDir = filepath.ToSlash(relDir)
	imp := d.modulePath
	if relDir != "." {
		imp = d.modulePath + "/" + relDir
	}
	modName, ok := d.policy.ModuleForPackage(d.modulePath, imp)
	if !ok {
		modName = ""
	}
	unit := &pkgUnit{
		importPath: imp,
		dir:        dir,
		modName:    modName,
	}
	d.byDir[dir] = unit
	return unit, nil
}

func checkDotImports(fset *token.FileSet, files []*ast.File, paths []string) []Violation {
	var out []Violation
	for idx, f := range files {
		for _, impSpec := range f.Imports {
			if impSpec.Name == nil || impSpec.Name.Name != "." {
				continue
			}
			impPath, _ := strconv.Unquote(impSpec.Path.Value)
			pos := fset.Position(impSpec.Pos())
			out = append(out, Violation{
				File: paths[idx],
				Line: pos.Line,
				Rule: "forbid_dot_import",
				Msg:  fmt.Sprintf("dot import %q is forbidden", impPath),
			})
		}
	}
	return out
}

type localImporter struct {
	repoRoot      string
	modulePath    string
	fset          *token.FileSet
	unitsByImp    map[string]*pkgUnit
	modRequires   map[string]string
	policy        *Policy
	cache         map[string]*types.Package
	infos         map[string]*types.Info
	extUsesNet    map[string]bool
	extViolations []Violation
	fallback      types.Importer
}

func (li *localImporter) Import(path string) (*types.Package, error) {
	if pkg, ok := li.cache[path]; ok {
		return pkg, nil
	}
	if u, ok := li.unitsByImp[path]; ok {
		return li.typeCheckUnit(u)
	}
	if !isStdlibImport(path) {
		if pkg, ok, err := li.importExternal(path); ok || err != nil {
			return pkg, err
		}
	}
	return li.fallback.Import(path)
}

func (li *localImporter) importExternal(path string) (*types.Package, bool, error) {
	pkgDir, modRoot, found := findExternalPkgDir(li.repoRoot, li.modRequires, path)
	if !found {
		return nil, false, nil
	}
	mergeExternalGoModRequires(modRoot, li.modRequires)
	files, violations, err := parseExternalPkgFiles(li.fset, pkgDir, li.policy)
	if err != nil {
		return nil, true, err
	}
	li.extViolations = append(li.extViolations, violations...)
	if len(files) == 0 {
		return nil, true, fmt.Errorf("external package %s has no buildable Go files in %s", path, pkgDir)
	}
	cfg := types.Config{Importer: li}
	pkg, err := cfg.Check(path, li.fset, files, nil)
	if err != nil {
		return nil, true, fmt.Errorf("typecheck external %s: %w", path, err)
	}
	analyzeExternalPkgNet(path, files, li.extUsesNet)
	li.cache[path] = pkg
	return pkg, true, nil
}

func (li *localImporter) typeCheckUnit(u *pkgUnit) (*types.Package, error) {
	if pkg, ok := li.cache[u.importPath]; ok {
		return pkg, nil
	}
	info := &types.Info{
		Types:      make(map[ast.Expr]types.TypeAndValue),
		Instances:  make(map[*ast.Ident]types.Instance),
		Defs:       make(map[*ast.Ident]types.Object),
		Uses:       make(map[*ast.Ident]types.Object),
		Selections: make(map[*ast.SelectorExpr]*types.Selection),
	}
	cfg := types.Config{Importer: li}
	pkg, err := cfg.Check(u.importPath, li.fset, u.files, info)
	if err != nil {
		return nil, fmt.Errorf("typecheck %s: %w", u.importPath, err)
	}
	li.cache[u.importPath] = pkg
	li.infos[u.importPath] = info
	return pkg, nil
}

type checkTypesInput struct {
	repoRoot    string
	fset        *token.FileSet
	units       []*pkgUnit
	modulePath  string
	policy      *Policy
	modRequires map[string]string
}

func checkTypes(in checkTypesInput) ([]Violation, error) {
	byImp := make(map[string]*pkgUnit, len(in.units))
	for _, u := range in.units {
		if len(u.files) > 0 {
			byImp[u.importPath] = u
		}
	}
	reqs := make(map[string]string, len(in.modRequires))
	for k, v := range in.modRequires {
		reqs[k] = v
	}
	imp := &localImporter{
		repoRoot:    in.repoRoot,
		modulePath:  in.modulePath,
		fset:        in.fset,
		unitsByImp:  byImp,
		modRequires: reqs,
		policy:      in.policy,
		cache:       make(map[string]*types.Package),
		infos:       make(map[string]*types.Info),
		extUsesNet:  make(map[string]bool),
		fallback:    importer.Default(),
	}
	var out []Violation
	for _, u := range in.units {
		if len(u.files) == 0 || u.modName == "" || u.modName == "internal/archcheck" {
			continue
		}
		if _, err := imp.typeCheckUnit(u); err != nil {
			return nil, err
		}
		ctx := newTypeCheckCtx(typeCheckInput{
			fset:       in.fset,
			info:       imp.infos[u.importPath],
			unit:       u,
			modulePath: in.modulePath,
			policy:     in.policy,
			extUsesNet: imp.extUsesNet,
		})
		if !in.policy.FloatAllowed[u.modName] {
			out = append(out, checkNoFloat(ctx)...)
		}
		out = append(out, ctx.run()...)
		out = append(out, checkClockWall(ctx)...)
		out = append(out, checkUnitBlankExtNetImports(in.fset, u, in.policy, imp.extUsesNet)...)
	}
	out = append(out, imp.extViolations...)
	return out, nil
}
