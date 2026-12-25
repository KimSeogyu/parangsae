package archcheck

import (
	"fmt"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

type goModReplace struct {
	line    int
	oldPath string
	newPath string
}

type goModInfo struct {
	requires map[string]string
	replaces []goModReplace
}

var disallowedExtModules = []string{
	"github.com/mattn/go-sqlite3",
	"github.com/mattn/go-cgo",
	"github.com/shirou/gopsutil",
	"github.com/go-cmd/cmd",
	"github.com/codeskyblue/go-sh",
	"bitbucket.org/creachadair/shell",
	"mvdan.cc/sh",
	"github.com/creack/pty",
	"github.com/kr/pty",
	"golang.org/x/sys/execabs",
}

func parseGoModFile(path string) (goModInfo, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return goModInfo{requires: make(map[string]string)}, nil
	}
	if err != nil {
		return goModInfo{}, fmt.Errorf("read go.mod %s: %w", path, err)
	}
	return parseGoMod(string(raw)), nil
}

func parseGoMod(src string) goModInfo {
	info := goModInfo{requires: make(map[string]string)}
	block := ""
	lines := strings.Split(src, "\n")
	for idx, rawLine := range lines {
		line := strings.TrimSpace(stripGoModComment(rawLine))
		if line == "" {
			continue
		}
		if block != "" {
			if line == ")" {
				block = ""
				continue
			}
			parseGoModBlockLine(block, idx+1, line, &info)
			continue
		}
		block = parseGoModTopLine(idx+1, line, &info)
	}
	return info
}

func stripGoModComment(line string) string {
	inQuote := false
	for i := 0; i < len(line); i++ {
		if line[i] == '"' && (i == 0 || line[i-1] != '\\') {
			inQuote = !inQuote
		}
		if !inQuote && line[i] == '/' && i+1 < len(line) && line[i+1] == '/' {
			return line[:i]
		}
	}
	return line
}

func parseGoModTopLine(lineNo int, line string, info *goModInfo) string {
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return ""
	}
	switch fields[0] {
	case "require":
		if fields[1] == "(" {
			return "require"
		}
		if len(fields) >= 3 {
			info.requires[unquoteModToken(fields[1])] = fields[2]
		}
	case "replace":
		if fields[1] == "(" {
			return "replace"
		}
		if rep, ok := parseGoModReplaceFields(lineNo, fields[1:]); ok {
			info.replaces = append(info.replaces, rep)
		}
	}
	return ""
}

func parseGoModBlockLine(block string, lineNo int, line string, info *goModInfo) {
	fields := strings.Fields(line)
	if block == "require" && len(fields) >= 2 {
		info.requires[unquoteModToken(fields[0])] = fields[1]
		return
	}
	if block == "replace" {
		if rep, ok := parseGoModReplaceFields(lineNo, fields); ok {
			info.replaces = append(info.replaces, rep)
		}
	}
}

func parseGoModReplaceFields(lineNo int, fields []string) (goModReplace, bool) {
	arrowIdx := -1
	for i, f := range fields {
		if f == "=>" {
			arrowIdx = i
			break
		}
	}
	if arrowIdx <= 0 || arrowIdx+1 >= len(fields) {
		return goModReplace{}, false
	}
	return goModReplace{
		line:    lineNo,
		oldPath: unquoteModToken(fields[0]),
		newPath: unquoteModToken(fields[arrowIdx+1]),
	}, true
}

func unquoteModToken(s string) string {
	if strings.HasPrefix(s, `"`) {
		if u, err := strconv.Unquote(s); err == nil {
			return u
		}
	}
	return s
}

type extDepsInput struct {
	repoRoot   string
	modulePath string
	fset       *token.FileSet
	units      []*pkgUnit
	policy     *Policy
}

func checkExtDeps(in extDepsInput) ([]Violation, goModInfo, error) {
	goModPath := filepath.Join(in.repoRoot, "go.mod")
	modInfo, err := parseGoModFile(goModPath)
	if err != nil {
		return nil, goModInfo{}, err
	}
	var out []Violation
	for _, rep := range modInfo.replaces {
		if isLocalReplacePath(rep.newPath) {
			out = append(out, Violation{
				File: goModPath,
				Line: rep.line,
				Rule: "forbid_local_replace",
				Msg:  fmt.Sprintf("local replace target %q for %s is forbidden", rep.newPath, rep.oldPath),
			})
		}
	}
	out = append(out, checkRequiredExtModules(goModPath, modInfo.requires, in.policy)...)
	for _, u := range in.units {
		if u.modName == "" || u.modName == "internal/archcheck" {
			continue
		}
		out = append(out, checkUnitExtImports(in, u)...)
	}
	return out, modInfo, nil
}

func checkRequiredExtModules(goModPath string, requires map[string]string, policy *Policy) []Violation {
	mods := make([]string, 0, len(requires))
	for m := range requires {
		mods = append(mods, m)
	}
	sort.Strings(mods)
	var out []Violation
	for _, m := range mods {
		if isDisallowedExtModule(m) {
			out = append(out, Violation{
				File: goModPath,
				Line: 1,
				Rule: "forbid_ext_dep",
				Msg:  fmt.Sprintf("external module %s is forbidden by process/CGO policy", m),
			})
			continue
		}
		if policy != nil && !policy.AllowedExtModules[m] {
			out = append(out, Violation{
				File: goModPath,
				Line: 1,
				Rule: "forbid_ext_dep",
				Msg:  fmt.Sprintf("external module %s is not in allowed_ext_modules", m),
			})
		}
	}
	return out
}

func checkUnitExtImports(in extDepsInput, u *pkgUnit) []Violation {
	var out []Violation
	for idx, f := range u.allFiles {
		filePath := u.allPaths[idx]
		for _, impSpec := range f.Imports {
			impPath, err := strconv.Unquote(impSpec.Path.Value)
			if err != nil {
				continue
			}
			if isStdlibImport(impPath) || impPath == in.modulePath || strings.HasPrefix(impPath, in.modulePath+"/") {
				continue
			}
			line := in.fset.Position(impSpec.Pos()).Line
			if rule, msg, bad := checkExtImportViolation(impPath, u.modName, in.policy); bad {
				out = append(out, Violation{File: filePath, Line: line, Rule: rule, Msg: msg})
			}
		}
	}
	return out
}

func checkExtImportViolation(impPath, modName string, policy *Policy) (string, string, bool) {
	if impPath == "C" {
		return "forbid_cgo", "CGO import \"C\" is forbidden", true
	}
	if isDisallowedExtModule(impPath) {
		return "forbid_ext_dep", fmt.Sprintf("external import %s is forbidden by process/CGO policy", impPath), true
	}
	if policy == nil {
		return "", "", false
	}
	if !matchesExtPrefixMap(impPath, policy.AllowedExtModules) {
		return "forbid_ext_dep", fmt.Sprintf("external import %s is not in allowed_ext_modules", impPath), true
	}
	if !matchesExtPrefixSlice(impPath, policy.AllowedExtImporters[modName]) {
		return "forbid_ext_dep", fmt.Sprintf("module %s is not allowed to import external dependency %s", modName, impPath), true
	}
	return "", "", false
}

func matchesExtPrefixMap(pkgPath string, allowed map[string]bool) bool {
	for mod, ok := range allowed {
		if ok && (pkgPath == mod || strings.HasPrefix(pkgPath, mod+"/")) {
			return true
		}
	}
	return false
}

func matchesExtPrefixSlice(pkgPath string, allowed []string) bool {
	for _, pref := range allowed {
		if pkgPath == pref || strings.HasPrefix(pkgPath, pref+"/") {
			return true
		}
	}
	return false
}

func isLocalReplacePath(target string) bool {
	if target == "" {
		return false
	}
	if strings.HasPrefix(target, ".") || strings.HasPrefix(target, "/") || strings.HasPrefix(target, "\\") {
		return true
	}
	if filepath.IsAbs(target) || filepath.VolumeName(target) != "" {
		return true
	}
	firstSeg, _, _ := strings.Cut(target, "/")
	return !strings.Contains(firstSeg, ".")
}

func isDisallowedExtModule(pkgPath string) bool {
	for _, prefix := range disallowedExtModules {
		if pkgPath == prefix || strings.HasPrefix(pkgPath, prefix+"/") {
			return true
		}
	}
	return false
}
