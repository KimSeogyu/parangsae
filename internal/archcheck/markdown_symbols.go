package archcheck

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

func (c *markdownChecker) declares(path, symbol string) (bool, error) {
	if filepath.Ext(path) != ".go" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return false, err
		}
		word := regexp.MustCompile(`(^|\W)` + regexp.QuoteMeta(symbol) + `(\W|$)`)
		return word.Match(raw), nil
	}
	if c.symbols[path] == nil {
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return false, err
		}
		c.symbols[path] = goFileSymbols(file)
	}
	return c.symbols[path][symbol], nil
}

func goFileSymbols(file *ast.File) map[string]bool {
	names := make(map[string]bool)
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			addFuncSymbols(names, d)
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				addSpecSymbols(names, spec)
			}
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			addFlagSymbol(names, call)
		}
		return true
	})
	return names
}

func addFlagSymbol(names map[string]bool, call *ast.CallExpr) {
	fn, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || len(call.Args) < 3 {
		return
	}
	nameArg := 0
	switch fn.Sel.Name {
	case "Bool", "Int", "Int64", "String", "Duration":
	case "Var", "BoolVar", "IntVar", "Int64Var", "StringVar", "DurationVar", "TextVar":
		nameArg = 1
	default:
		return
	}
	lit, ok := call.Args[nameArg].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return
	}
	if name, err := strconv.Unquote(lit.Value); err == nil {
		names["--"+name] = true
	}
}

func addFuncSymbols(names map[string]bool, fn *ast.FuncDecl) {
	if fn.Recv == nil {
		names[fn.Name.Name] = true
		return
	}
	recv := fn.Recv.List[0].Type
	star, isPointer := recv.(*ast.StarExpr)
	if isPointer {
		recv = star.X
	}
	if generic, ok := recv.(*ast.IndexExpr); ok {
		recv = generic.X
	}
	ident, ok := recv.(*ast.Ident)
	if !ok {
		return
	}
	names[ident.Name+"."+fn.Name.Name] = true
	if isPointer {
		names["(*"+ident.Name+")."+fn.Name.Name] = true
	}
}

func addSpecSymbols(names map[string]bool, spec ast.Spec) {
	switch s := spec.(type) {
	case *ast.ValueSpec:
		for _, name := range s.Names {
			names[name.Name] = true
		}
	case *ast.TypeSpec:
		names[s.Name.Name] = true
		addMemberSymbols(names, s)
	}
}

func addMemberSymbols(names map[string]bool, s *ast.TypeSpec) {
	var members *ast.FieldList
	switch t := s.Type.(type) {
	case *ast.StructType:
		members = t.Fields
	case *ast.InterfaceType:
		members = t.Methods
	default:
		return
	}
	for _, member := range members.List {
		for _, name := range member.Names {
			names[s.Name.Name+"."+name.Name] = true
		}
	}
}

func (c *markdownChecker) headingsOf(path string) (map[string]bool, error) {
	if c.headings[path] != nil {
		return c.headings[path], nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	slugs := make(map[string]bool)
	for _, line := range markdownProseLines(string(raw)) {
		title := strings.TrimLeft(line, "#")
		if title == line || !strings.HasPrefix(title, " ") {
			continue
		}
		base := headingSlug(title)
		slug := base
		for n := 1; slugs[slug]; n++ {
			slug = fmt.Sprintf("%s-%d", base, n)
		}
		slugs[slug] = true
	}
	c.headings[path] = slugs
	return slugs, nil
}

func headingSlug(title string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == ' ':
			return '-'
		case r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r):
			return unicode.ToLower(r)
		default:
			return -1
		}
	}, strings.TrimSpace(title))
}
