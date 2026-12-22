package archcheck

import (
	"fmt"
	"strings"
)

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
