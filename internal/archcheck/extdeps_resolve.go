package archcheck

import (
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func isStdlibImport(pkgPath string) bool {
	if pkgPath == "C" {
		return false
	}
	firstSeg, _, _ := strings.Cut(pkgPath, "/")
	return !strings.Contains(firstSeg, ".")
}

func defaultModCacheDirs() []string {
	var dirs []string
	if mc := os.Getenv("GOMODCACHE"); mc != "" {
		dirs = append(dirs, mc)
	}
	gp := os.Getenv("GOPATH")
	if gp == "" {
		gp = build.Default.GOPATH
	}
	for _, entry := range filepath.SplitList(gp) {
		if entry != "" {
			dirs = append(dirs, filepath.Join(entry, "pkg", "mod"))
		}
	}
	return dirs
}

func escapeModulePath(mod string) string {
	var sb strings.Builder
	sb.Grow(len(mod))
	for i := 0; i < len(mod); i++ {
		c := mod[i]
		if c >= 'A' && c <= 'Z' {
			sb.WriteByte('!')
			sb.WriteByte(c + ('a' - 'A'))
			continue
		}
		sb.WriteByte(c)
	}
	return sb.String()
}

func findExternalPkgDir(repoRoot string, requires map[string]string, pkgPath string) (string, string, bool) {
	vendorDir := filepath.Join(repoRoot, "vendor", filepath.FromSlash(pkgPath))
	if dirHasGoFiles(vendorDir) {
		return vendorDir, "", true
	}
	bestMod := ""
	for mod := range requires {
		if (pkgPath == mod || strings.HasPrefix(pkgPath, mod+"/")) && len(mod) > len(bestMod) {
			bestMod = mod
		}
	}
	if bestMod == "" {
		return "", "", false
	}
	ver := requires[bestMod]
	sub := strings.TrimPrefix(strings.TrimPrefix(pkgPath, bestMod), "/")
	escaped := filepath.FromSlash(escapeModulePath(bestMod)) + "@" + ver
	for _, cacheDir := range defaultModCacheDirs() {
		modRoot := filepath.Join(cacheDir, escaped)
		pkgDir := modRoot
		if sub != "" {
			pkgDir = filepath.Join(modRoot, filepath.FromSlash(sub))
		}
		if dirHasGoFiles(pkgDir) {
			return pkgDir, modRoot, true
		}
	}
	return "", "", false
}

func dirHasGoFiles(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".go") && !strings.HasSuffix(e.Name(), "_test.go") {
			return true
		}
	}
	return false
}

func mergeExternalGoModRequires(modRoot string, requires map[string]string) {
	if modRoot == "" {
		return
	}
	info, err := parseGoModFile(filepath.Join(modRoot, "go.mod"))
	if err != nil {
		return
	}
	for mod, ver := range info.requires {
		if requires[mod] == "" {
			requires[mod] = ver
		}
	}
}

func parseExternalPkgFiles(fset *token.FileSet, pkgDir string, policy *Policy) ([]*ast.File, []Violation, error) {
	entries, err := os.ReadDir(pkgDir)
	if err != nil {
		return nil, nil, err
	}
	ctxt := build.Default
	ctxt.CgoEnabled = false
	ctxt.UseAllFiles = false
	var files []*ast.File
	var violations []Violation
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		matched, matchErr := ctxt.MatchFile(pkgDir, name)
		if matchErr != nil || !matched {
			continue
		}
		fullPath := filepath.Join(pkgDir, name)
		f, parseErr := parser.ParseFile(fset, fullPath, nil, 0)
		if parseErr != nil {
			return nil, nil, fmt.Errorf("parse external %s: %w", fullPath, parseErr)
		}
		violations = append(violations, checkExternalFileImports(fset, f, fullPath, policy)...)
		files = append(files, f)
	}
	return files, violations, nil
}

func checkExternalFileImports(fset *token.FileSet, f *ast.File, filePath string, policy *Policy) []Violation {
	var out []Violation
	for _, impSpec := range f.Imports {
		impPath, err := strconv.Unquote(impSpec.Path.Value)
		if err != nil {
			continue
		}
		line := fset.Position(impSpec.Pos()).Line
		if impPath == "C" {
			out = append(out, Violation{File: filePath, Line: line, Rule: "forbid_cgo", Msg: "external package uses CGO import \"C\""})
			continue
		}
		if isProcessImport(impPath) || isDisallowedExtModule(impPath) {
			out = append(out, Violation{File: filePath, Line: line, Rule: "forbid_ext_dep", Msg: fmt.Sprintf("external package imports forbidden dependency %s", impPath)})
			continue
		}
		if !isStdlibImport(impPath) && policy != nil && !matchesExtPrefixMap(impPath, policy.AllowedExtModules) {
			out = append(out, Violation{File: filePath, Line: line, Rule: "forbid_ext_dep", Msg: fmt.Sprintf("external package imports unallowed dependency %s", impPath)})
		}
	}
	return out
}
