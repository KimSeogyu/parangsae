package archcheck

import (
	"fmt"
	"go/ast"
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
}

func discoverPackages(repoRoot, modulePath string, policy *Policy, fset *token.FileSet) ([]*pkgUnit, error) {
	d := pkgDiscoverer{
		repoRoot:   repoRoot,
		modulePath: modulePath,
		policy:     policy,
		fset:       fset,
		byDir:      make(map[string]*pkgUnit),
	}
	if err := filepath.WalkDir(repoRoot, d.walk); err != nil {
		return nil, err
	}
	out := make([]*pkgUnit, 0, len(d.byDir))
	for _, u := range d.byDir {
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].importPath < out[j].importPath
	})
	return out, nil
}

func shouldSkipDir(name string) bool {
	return name == ".git" || name == "data" || name == "target" || name == "vendor" || name == "testdata"
}

func (d *pkgDiscoverer) walk(path string, entry fs.DirEntry, err error) error {
	if err != nil {
		return err
	}
	if entry.IsDir() {
		if shouldSkipDir(entry.Name()) {
			return filepath.SkipDir
		}
		return nil
	}
	if !strings.HasSuffix(entry.Name(), ".go") {
		return nil
	}
	unit, err := d.unitForFile(path)
	if err != nil {
		return err
	}
	f, err := parser.ParseFile(d.fset, path, nil, parser.ParseComments)
	if err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	if strings.HasSuffix(entry.Name(), "_test.go") {
		unit.testFiles = append(unit.testFiles, f)
		unit.testPaths = append(unit.testPaths, path)
		return nil
	}
	unit.files = append(unit.files, f)
	unit.filePaths = append(unit.filePaths, path)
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

func checkComments(fset *token.FileSet, files []*ast.File, paths []string) []Violation {
	var out []Violation
	for idx, f := range files {
		for _, cg := range f.Comments {
			for _, c := range cg.List {
				if strings.HasPrefix(c.Text, "//go:") {
					continue
				}
				pos := fset.Position(c.Pos())
				out = append(out, Violation{
					File: paths[idx],
					Line: pos.Line,
					Rule: "zero_comments",
					Msg:  fmt.Sprintf("disallowed comment: %s", c.Text),
				})
			}
		}
	}
	return out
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
	modulePath string
	fset       *token.FileSet
	unitsByImp map[string]*pkgUnit
	cache      map[string]*types.Package
	infos      map[string]*types.Info
	fallback   types.Importer
}

func (li *localImporter) Import(path string) (*types.Package, error) {
	if pkg, ok := li.cache[path]; ok {
		return pkg, nil
	}
	if u, ok := li.unitsByImp[path]; ok {
		return li.typeCheckUnit(u)
	}
	return li.fallback.Import(path)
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

func checkTypes(fset *token.FileSet, units []*pkgUnit, modulePath string, policy *Policy) ([]Violation, error) {
	byImp := make(map[string]*pkgUnit, len(units))
	for _, u := range units {
		if len(u.files) > 0 {
			byImp[u.importPath] = u
		}
	}
	imp := &localImporter{
		modulePath: modulePath,
		fset:       fset,
		unitsByImp: byImp,
		cache:      make(map[string]*types.Package),
		infos:      make(map[string]*types.Info),
		fallback:   importer.Default(),
	}
	var out []Violation
	for _, u := range units {
		if len(u.files) == 0 || u.modName == "" || u.modName == "internal/archcheck" {
			continue
		}
		if _, err := imp.typeCheckUnit(u); err != nil {
			return nil, err
		}
		ctx := newTypeCheckCtx(typeCheckInput{
			fset:       fset,
			info:       imp.infos[u.importPath],
			unit:       u,
			modulePath: modulePath,
			policy:     policy,
		})
		if !policy.FloatAllowed[u.modName] {
			out = append(out, checkNoFloat(ctx)...)
		}
		out = append(out, ctx.run()...)
	}
	return out, nil
}
