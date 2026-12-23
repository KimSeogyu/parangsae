package event

import (
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"
	"unicode/utf8"
)

const maxPatternLeads = 8

type patternScan struct {
	p    *Pattern
	s    string
	from int
	at   [maxPatternLeads]int
}

func (p *Pattern) scan(s string) *patternScan {
	sc := &patternScan{p: p, s: s}
	for i := range p.leads {
		sc.at[i] = -1
	}
	return sc
}

func (sc *patternScan) nextLead() int {
	best := len(sc.s)
	for i, lead := range sc.p.leads {
		if sc.at[i] < sc.from {
			sc.at[i] = len(sc.s)
			if rel := strings.Index(sc.s[sc.from:], lead); rel >= 0 {
				sc.at[i] = sc.from + rel
			}
		}
		best = min(best, sc.at[i])
	}
	return best
}

func (sc *patternScan) next() (int, int, bool) {
	for {
		start := sc.nextLead()
		if start >= len(sc.s) {
			return 0, 0, false
		}
		if loc := sc.p.anchored.FindStringIndex(sc.s[start:]); loc != nil {
			sc.from = start + loc[1]
			return start, sc.from, true
		}
		sc.from = start + 1
	}
}

func scannableLeads(compiled *regexp.Regexp) []string {
	if prefix, _ := compiled.LiteralPrefix(); prefix != "" {
		return nil
	}
	re, err := syntax.Parse(compiled.String(), syntax.Perl)
	if err != nil || looksBehind(re) {
		return nil
	}
	leads, optional := leadRunes(re)
	if optional || len(leads) == 0 || len(leads) > maxPatternLeads {
		return nil
	}
	if slices.Contains(leads, utf8.RuneError) || repeatsOverAny(re, leads) {
		return nil
	}
	out := make([]string, len(leads))
	for i, r := range leads {
		out[i] = string(r)
	}
	return out
}

func looksBehind(re *syntax.Regexp) bool {
	switch re.Op {
	case syntax.OpBeginLine, syntax.OpBeginText, syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		return true
	}
	return slices.ContainsFunc(re.Sub, looksBehind)
}

func repeatsOverAny(re *syntax.Regexp, leads []rune) bool {
	unbounded := re.Op == syntax.OpStar || re.Op == syntax.OpPlus || (re.Op == syntax.OpRepeat && re.Max < 0)
	if unbounded && consumesAny(re.Sub[0], leads) {
		return true
	}
	return slices.ContainsFunc(re.Sub, func(sub *syntax.Regexp) bool { return repeatsOverAny(sub, leads) })
}

func consumesAny(re *syntax.Regexp, leads []rune) bool {
	switch re.Op {
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return true
	case syntax.OpLiteral:
		return re.Flags&syntax.FoldCase != 0 || slices.ContainsFunc(re.Rune, func(r rune) bool { return slices.Contains(leads, r) })
	case syntax.OpCharClass:
		return slices.ContainsFunc(leads, func(r rune) bool { return classContains(re.Rune, r) })
	}
	return slices.ContainsFunc(re.Sub, func(sub *syntax.Regexp) bool { return consumesAny(sub, leads) })
}

func classContains(ranges []rune, r rune) bool {
	for i := 0; i < len(ranges); i += 2 {
		if ranges[i] <= r && r <= ranges[i+1] {
			return true
		}
	}
	return false
}

func leadRunes(re *syntax.Regexp) ([]rune, bool) {
	switch re.Op {
	case syntax.OpLiteral:
		if re.Flags&syntax.FoldCase == 0 {
			return re.Rune[:1], false
		}
	case syntax.OpCharClass:
		return classRunes(re.Rune), false
	case syntax.OpCapture, syntax.OpPlus:
		return leadRunes(re.Sub[0])
	case syntax.OpStar, syntax.OpQuest:
		leads, _ := leadRunes(re.Sub[0])
		return leads, true
	case syntax.OpRepeat:
		leads, optional := leadRunes(re.Sub[0])
		return leads, optional || re.Min == 0
	case syntax.OpConcat, syntax.OpAlternate:
		return leadRunesOfAll(re)
	}
	return nil, true
}

func classRunes(ranges []rune) []rune {
	var leads []rune
	for i := 0; i < len(ranges); i += 2 {
		if ranges[i+1]-ranges[i] >= maxPatternLeads {
			return nil
		}
		for r := ranges[i]; r <= ranges[i+1]; r++ {
			leads = append(leads, r)
		}
	}
	return leads
}

func leadRunesOfAll(re *syntax.Regexp) ([]rune, bool) {
	var union []rune
	optional := false
	for _, sub := range re.Sub {
		leads, subOptional := leadRunes(sub)
		if len(leads) == 0 {
			return nil, true
		}
		for _, r := range leads {
			if !slices.Contains(union, r) {
				union = append(union, r)
			}
		}
		if re.Op == syntax.OpConcat && !subOptional {
			return union, false
		}
		optional = optional || subOptional
	}
	return union, optional
}
