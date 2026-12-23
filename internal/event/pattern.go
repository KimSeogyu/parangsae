package event

import (
	"regexp"
	"sync"
)

type Pattern struct {
	expr     string
	once     sync.Once
	compiled *regexp.Regexp
}

func LazyPattern(expr string) *Pattern {
	return &Pattern{expr: expr}
}

func (p *Pattern) regexp() *regexp.Regexp {
	p.once.Do(func() { p.compiled = regexp.MustCompile(p.expr) })
	return p.compiled
}

func (p *Pattern) MatchString(s string) bool {
	return p.regexp().MatchString(s)
}

func (p *Pattern) FindString(s string) string {
	return p.regexp().FindString(s)
}

func (p *Pattern) FindStringIndex(s string) []int {
	return p.regexp().FindStringIndex(s)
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
	return p.regexp().FindAllStringIndex(s, n)
}

func (p *Pattern) FindAllStringSubmatch(s string, n int) [][]string {
	return p.regexp().FindAllStringSubmatch(s, n)
}

func (p *Pattern) FindAllStringSubmatchIndex(s string, n int) [][]int {
	return p.regexp().FindAllStringSubmatchIndex(s, n)
}

func (p *Pattern) ReplaceAllString(src, repl string) string {
	return p.regexp().ReplaceAllString(src, repl)
}

func (p *Pattern) ReplaceAllStringFunc(src string, repl func(string) string) string {
	return p.regexp().ReplaceAllStringFunc(src, repl)
}

func (p *Pattern) Split(s string, n int) []string {
	return p.regexp().Split(s, n)
}
