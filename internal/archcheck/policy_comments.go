package archcheck

import (
	"fmt"
	"go/ast"
	"go/token"
	"strings"
)

var scopeBModules = map[string]bool{
	"fixed":      true,
	"timeline":   true,
	"instrument": true,
	"strategy":   true,
	"data":       true,
	"engine":     true,
	"court":      true,
	"report":     true,
	"broker":     true,
	"examples":   true,
	"benchmarks": true,
}

func checkUnitComments(fset *token.FileSet, u *pkgUnit) []Violation {
	var out []Violation
	out = append(out, checkZeroComments(fset, u.testFiles, u.testPaths)...)
	if scopeBModules[u.modName] {
		out = append(out, checkDocOnlyComments(fset, u.files, u.filePaths)...)
		return out
	}
	out = append(out, checkZeroComments(fset, u.files, u.filePaths)...)
	return out
}

func checkZeroComments(fset *token.FileSet, files []*ast.File, paths []string) []Violation {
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

func checkDocOnlyComments(fset *token.FileSet, files []*ast.File, paths []string) []Violation {
	var out []Violation
	for idx, f := range files {
		allowed := collectAllowedDocComments(f)
		for _, cg := range f.Comments {
			for _, c := range cg.List {
				if strings.HasPrefix(c.Text, "//go:") || allowed[c] {
					continue
				}
				pos := fset.Position(c.Pos())
				out = append(out, Violation{
					File: paths[idx],
					Line: pos.Line,
					Rule: "doc_comments_only",
					Msg:  fmt.Sprintf("disallowed non-doc comment: %s", c.Text),
				})
			}
		}
	}
	return out
}

func collectAllowedDocComments(f *ast.File) map[*ast.Comment]bool {
	allowed := make(map[*ast.Comment]bool)
	addCommentGroup(allowed, f.Doc)
	for _, decl := range f.Decls {
		collectDeclDocComments(allowed, decl)
	}
	return allowed
}

func collectDeclDocComments(allowed map[*ast.Comment]bool, decl ast.Decl) {
	switch d := decl.(type) {
	case *ast.FuncDecl:
		if isExportedFuncDecl(d) {
			addCommentGroup(allowed, d.Doc)
		}
	case *ast.GenDecl:
		if d.Tok != token.TYPE && d.Tok != token.CONST && d.Tok != token.VAR {
			return
		}
		if collectGenDeclSpecs(allowed, d.Specs) {
			addCommentGroup(allowed, d.Doc)
		}
	}
}

func collectGenDeclSpecs(allowed map[*ast.Comment]bool, specs []ast.Spec) bool {
	hasExported := false
	for _, spec := range specs {
		switch s := spec.(type) {
		case *ast.TypeSpec:
			if ast.IsExported(s.Name.Name) {
				hasExported = true
				addCommentGroup(allowed, s.Doc)
			}
			addExportedFieldDocs(allowed, s.Type)
		case *ast.ValueSpec:
			if hasExportedIdent(s.Names) {
				hasExported = true
				addCommentGroup(allowed, s.Doc)
			}
			addExportedFieldDocs(allowed, s.Type)
		}
	}
	return hasExported
}

func isExportedFuncDecl(d *ast.FuncDecl) bool {
	if d.Name == nil || !ast.IsExported(d.Name.Name) {
		return false
	}
	if d.Recv == nil || len(d.Recv.List) == 0 {
		return true
	}
	return isExportedTypeExpr(d.Recv.List[0].Type)
}

func hasExportedIdent(names []*ast.Ident) bool {
	for _, id := range names {
		if id != nil && ast.IsExported(id.Name) {
			return true
		}
	}
	return false
}

func isExportedTypeExpr(expr ast.Expr) bool {
	for expr != nil {
		switch t := expr.(type) {
		case *ast.ParenExpr:
			expr = t.X
		case *ast.StarExpr:
			expr = t.X
		case *ast.IndexExpr:
			expr = t.X
		case *ast.IndexListExpr:
			expr = t.X
		case *ast.Ident:
			return ast.IsExported(t.Name)
		case *ast.SelectorExpr:
			return t.Sel != nil && ast.IsExported(t.Sel.Name)
		default:
			return false
		}
	}
	return false
}

func addExportedFieldDocs(allowed map[*ast.Comment]bool, expr ast.Expr) {
	if expr == nil {
		return
	}
	switch t := expr.(type) {
	case *ast.StructType:
		if t.Fields != nil {
			addFieldListDocs(allowed, t.Fields.List, true)
		}
	case *ast.InterfaceType:
		if t.Methods != nil {
			addFieldListDocs(allowed, t.Methods.List, false)
		}
	case *ast.ArrayType:
		addExportedFieldDocs(allowed, t.Elt)
	case *ast.StarExpr:
		addExportedFieldDocs(allowed, t.X)
	case *ast.MapType:
		addExportedFieldDocs(allowed, t.Value)
	}
}

func addFieldListDocs(allowed map[*ast.Comment]bool, list []*ast.Field, recurseType bool) {
	for _, fld := range list {
		if len(fld.Names) > 0 {
			if hasExportedIdent(fld.Names) {
				addCommentGroup(allowed, fld.Doc)
			}
		} else if isExportedTypeExpr(fld.Type) {
			addCommentGroup(allowed, fld.Doc)
		}
		if recurseType {
			addExportedFieldDocs(allowed, fld.Type)
		}
	}
}

func addCommentGroup(allowed map[*ast.Comment]bool, cg *ast.CommentGroup) {
	if cg == nil {
		return
	}
	for _, c := range cg.List {
		allowed[c] = true
	}
}

type tlaCommentStripper struct {
	src   string
	sb    strings.Builder
	i     int
	depth int
	inStr bool
}

func stripTLAComments(src string) (string, error) {
	s := tlaCommentStripper{src: src}
	s.sb.Grow(len(src))
	for s.i = 0; s.i < len(src); s.i++ {
		if err := s.step(); err != nil {
			return "", err
		}
	}
	if s.depth != 0 {
		return "", fmt.Errorf("unclosed TLA+ block comment (*")
	}
	return s.sb.String(), nil
}

func (s *tlaCommentStripper) hasNext(ch byte) bool {
	return s.i+1 < len(s.src) && s.src[s.i+1] == ch
}

func (s *tlaCommentStripper) step() error {
	ch := s.src[s.i]
	if s.inStr {
		s.stepString(ch)
		return nil
	}
	if s.depth > 0 {
		s.stepBlockComment(ch)
		return nil
	}
	return s.stepCode(ch)
}

func (s *tlaCommentStripper) stepString(ch byte) {
	s.sb.WriteByte(ch)
	if ch == '\\' && s.i+1 < len(s.src) {
		s.i++
		s.sb.WriteByte(s.src[s.i])
		return
	}
	if ch == '"' {
		s.inStr = false
	}
}

func (s *tlaCommentStripper) stepBlockComment(ch byte) {
	if ch == '(' && s.hasNext('*') {
		s.depth++
		s.sb.WriteString("  ")
		s.i++
		return
	}
	if ch == '*' && s.hasNext(')') {
		s.depth--
		s.sb.WriteString("  ")
		s.i++
		return
	}
	if ch == '\n' {
		s.sb.WriteByte('\n')
		return
	}
	s.sb.WriteByte(' ')
}

func (s *tlaCommentStripper) stepCode(ch byte) error {
	if ch == '"' {
		s.inStr = true
		s.sb.WriteByte(ch)
		return nil
	}
	if ch == '\\' && s.hasNext('*') {
		s.skipLineComment()
		return nil
	}
	if ch == '(' && s.hasNext('*') {
		s.depth++
		s.sb.WriteString("  ")
		s.i++
		return nil
	}
	if ch == '*' && s.hasNext(')') {
		return fmt.Errorf("unmatched TLA+ block comment close *)")
	}
	s.sb.WriteByte(ch)
	return nil
}

func (s *tlaCommentStripper) skipLineComment() {
	s.sb.WriteString("  ")
	s.i++
	for s.i+1 < len(s.src) && s.src[s.i+1] != '\n' {
		s.i++
		s.sb.WriteByte(' ')
	}
}
