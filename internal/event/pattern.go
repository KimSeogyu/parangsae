package event

import (
	"regexp"
	"strings"
	"sync"
)

type Pattern struct {
	expr     string
	once     sync.Once
	compiled *regexp.Regexp
	leads    []string
	anchored *regexp.Regexp
}

func LazyPattern(expr string) *Pattern {
	return &Pattern{expr: expr}
}

func (p *Pattern) regexp() *regexp.Regexp {
	p.once.Do(func() {
		p.compiled = regexp.MustCompile(p.expr)
		if p.leads = scannableLeads(p.compiled); p.leads != nil {
			p.anchored = regexp.MustCompile(`\A(?:` + p.expr + `)`)
		}
	})
	return p.compiled
}

func (p *Pattern) MatchString(s string) bool {
	re := p.regexp()
	if p.leads == nil {
		return re.MatchString(s)
	}
	_, _, ok := p.scan(s).next()
	return ok
}

func (p *Pattern) FindString(s string) string {
	return p.regexp().FindString(s)
}

func (p *Pattern) FindStringIndex(s string) []int {
	re := p.regexp()
	if p.leads == nil {
		return re.FindStringIndex(s)
	}
	if start, end, ok := p.scan(s).next(); ok {
		return []int{start, end}
	}
	return nil
}

func (p *Pattern) FindStringSubmatch(s string) []string {
	return p.regexp().FindStringSubmatch(s)
}

func (p *Pattern) FindStringSubmatchIndex(s string) []int {
	return p.regexp().FindStringSubmatchIndex(s)
}

func (p *Pattern) FindAllString(s string, n int) []string {
	return p.regexp().FindAllString(s, n)
}

func (p *Pattern) FindAllStringIndex(s string, n int) [][]int {
	re := p.regexp()
	if p.leads == nil || n >= 0 {
		return re.FindAllStringIndex(s, n)
	}
	var out [][]int
	for sc := p.scan(s); ; {
		start, end, ok := sc.next()
		if !ok {
			return out
		}
		out = append(out, []int{start, end})
	}
}

func (p *Pattern) FindAllStringSubmatch(s string, n int) [][]string {
	return p.regexp().FindAllStringSubmatch(s, n)
}

func (p *Pattern) FindAllStringSubmatchIndex(s string, n int) [][]int {
	return p.regexp().FindAllStringSubmatchIndex(s, n)
}

func (p *Pattern) ReplaceAllString(src, repl string) string {
	re := p.regexp()
	if p.leads == nil || strings.Contains(repl, "$") {
		return re.ReplaceAllString(src, repl)
	}
	var out strings.Builder
	copied := 0
	for sc := p.scan(src); ; {
		start, end, ok := sc.next()
		if !ok {
			break
		}
		out.WriteString(src[copied:start])
		out.WriteString(repl)
		copied = end
	}
	if copied == 0 {
		return src
	}
	out.WriteString(src[copied:])
	return out.String()
}

func (p *Pattern) ReplaceAllStringFunc(src string, repl func(string) string) string {
	return p.regexp().ReplaceAllStringFunc(src, repl)
}

func (p *Pattern) Split(s string, n int) []string {
	return p.regexp().Split(s, n)
}
