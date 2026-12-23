package archcheck

import (
	"fmt"
	"go/ast"
	"go/token"
	"os"
	"path/filepath"
	"sort"
)

type Violation struct {
	File string
	Line int
	Rule string
	Msg  string
}

func (v Violation) String() string {
	return fmt.Sprintf("%s:%d [%s] %s", v.File, v.Line, v.Rule, v.Msg)
}

type pkgUnit struct {
	importPath string
	dir        string
	modName    string
	files      []*ast.File
	filePaths  []string
	testFiles  []*ast.File
	testPaths  []string
}

func CheckRepo(repoRoot, modulePath, policyPath string) ([]Violation, error) {
	policy, err := ParsePolicyFile(policyPath)
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	units, err := discoverPackages(repoRoot, modulePath, policy, fset)
	if err != nil {
		return nil, err
	}
	if len(units) == 0 {
		return nil, fmt.Errorf("no Go packages discovered under %s", repoRoot)
	}
	violations, modInfo, err := checkExtDeps(repoRoot, fset, units)
	if err != nil {
		return nil, err
	}
	violations = append(violations, checkUnitSyntaxAndBoundaries(fset, units, modulePath, policy)...)
	typeViolations, err := checkTypes(checkTypesInput{
		repoRoot:    repoRoot,
		fset:        fset,
		units:       units,
		modulePath:  modulePath,
		policy:      policy,
		modRequires: modInfo.requires,
	})
	if err != nil {
		return nil, err
	}
	violations = append(violations, typeViolations...)
	return dedupAndSortViolations(violations), nil
}

func checkUnitSyntaxAndBoundaries(fset *token.FileSet, units []*pkgUnit, modulePath string, policy *Policy) []Violation {
	var violations []Violation
	for _, u := range units {
		violations = append(violations, checkUnitComments(fset, u)...)
		violations = append(violations, checkDotImports(fset, u.files, u.filePaths)...)
		violations = append(violations, checkDotImports(fset, u.testFiles, u.testPaths)...)
		if u.modName == "" {
			violations = append(violations, Violation{
				File: u.dir,
				Line: 1,
				Rule: "unknown_module",
				Msg:  fmt.Sprintf("package %s is not registered in ArchitecturePolicy.tla Modules", u.importPath),
			})
			continue
		}
		if u.modName == "internal/archcheck" {
			continue
		}
		violations = append(violations, checkProdBoundaries(fset, u, modulePath, policy)...)
	}
	return violations
}

func dedupAndSortViolations(in []Violation) []Violation {
	if len(in) == 0 {
		return nil
	}
	sort.Slice(in, func(i, j int) bool {
		if in[i].File != in[j].File {
			return in[i].File < in[j].File
		}
		if in[i].Line != in[j].Line {
			return in[i].Line < in[j].Line
		}
		if in[i].Rule != in[j].Rule {
			return in[i].Rule < in[j].Rule
		}
		return in[i].Msg < in[j].Msg
	})
	out := make([]Violation, 0, len(in))
	for _, v := range in {
		if len(out) > 0 {
			prev := out[len(out)-1]
			if prev.File == v.File && prev.Line == v.Line && prev.Rule == v.Rule {
				continue
			}
		}
		out = append(out, v)
	}
	return out
}

func FindRepoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("go.mod not found")
		}
		dir = parent
	}
}
