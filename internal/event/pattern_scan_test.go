package event

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"regexp/syntax"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

var overlappingRepeatExprs = []string{
	`a[^\n]*b`,
	`a[^\n]{2,}b`,
	`a.*b`,
	`a(?s:.)*b`,
	`ab(?:ab)+c`,
	`a(?:b|(?i:A))+c`,
	`(?:a|b)x?(?:[a-c]+)d`,
	`(?:a|c)[^\n]*b`,
	`(?:a|c)[^\n]{2,}b`,
	`(?:a|c).*b`,
	`(?:a|c)(?s:.)*b`,
	`(?:ab|cb)(?:ab)+c`,
	`(?:a|c)(?:b|(?i:A))+d`,
}

var scanEdgeExprs = append([]string{
	`a`, `ab|ac`, `a|ab`, `(a|b)?c`, `a?b?c`, `(?i)a`, `a$`, `(?m)a$`, `\ba`, `a\b`, `(?m)^a`,
	`a?`, `(?:a|)b`, `[a-c]b`, `[^a]b`, `a{2,3}b`, `a{0}b`, `a+?b`, `$a`, `\x{FFFD}a`, `[\x{FFFC}-\x{FFFD}]`,
	`(?:a|b)$`, `(?m)(?:a|b)$`, `(?:a|c)\b`, `(?:a|b){2,3}c`, `(?:a|b)+?c`, `(?:a|b)c?`, `a\s|b`, `\x{FFFD}a|b`,
	`공\s*개\s*매\s*수|공개`, `주(?:식|주)\s*(?:수|총)`,
}, overlappingRepeatExprs...)

func parserTestStrings(t testing.TB, dir string) []string {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, name := range names {
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if s, err := strconv.Unquote(lit.Value); err == nil {
					out = append(out, s)
				}
			}
			return true
		})
	}
	return out
}

func disclosureTexts(t testing.TB) []string {
	t.Helper()
	var out []string
	for _, dir := range parserPackageDirs(t) {
		literals := parserTestStrings(t, dir)
		if len(literals) == 0 {
			t.Fatalf("%s has no test text to compare patterns on", dir)
		}
		out = append(out, strings.Join(literals, "\n"))
	}
	filings, err := filepath.Glob(filepath.Join("tender", "testdata", "filings", "*.txt"))
	if err != nil || len(filings) == 0 {
		t.Fatalf("no filing fixtures: %v", err)
	}
	for _, name := range filings {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, string(raw))
	}
	return out
}

func shortestExample(re *syntax.Regexp) string {
	switch re.Op {
	case syntax.OpLiteral:
		return string(re.Rune)
	case syntax.OpCharClass:
		return string(re.Rune[0])
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return "x"
	case syntax.OpCapture, syntax.OpPlus, syntax.OpAlternate:
		return shortestExample(re.Sub[0])
	case syntax.OpRepeat:
		return strings.Repeat(shortestExample(re.Sub[0]), re.Min)
	case syntax.OpConcat:
		var sb strings.Builder
		for _, sub := range re.Sub {
			sb.WriteString(shortestExample(sub))
		}
		return sb.String()
	}
	return ""
}

func exampleOf(t testing.TB, expr string) []rune {
	t.Helper()
	re, err := syntax.Parse(expr, syntax.Perl)
	if err != nil {
		t.Fatal(err)
	}
	return []rune(shortestExample(re))
}

func requireSameAsRegexp(t testing.TB, p *Pattern, text string) {
	t.Helper()
	re := regexp.MustCompile(p.expr)
	want := re.FindAllStringIndex(text, -1)
	if got := p.FindAllStringIndex(text, -1); !reflect.DeepEqual(got, want) {
		t.Fatalf("%q on %.200q: FindAllStringIndex = %v, regexp %v", p.expr, text, got, want)
	}
	if got := p.MatchString(text); got != (len(want) > 0) {
		t.Fatalf("%q on %.200q: MatchString = %v, regexp matches %v", p.expr, text, got, want)
	}
	var first []int
	if len(want) > 0 {
		first = want[0]
	}
	if got := p.FindStringIndex(text); !reflect.DeepEqual(got, first) {
		t.Fatalf("%q on %.200q: FindStringIndex = %v, regexp %v", p.expr, text, got, first)
	}
	if got, want := p.ReplaceAllString(text, " "), re.ReplaceAllString(text, " "); got != want {
		t.Fatalf("%q on %.200q: ReplaceAllString = %.200q, regexp %.200q", p.expr, text, got, want)
	}
}

func requireSameLimitsAndExpansions(t testing.TB, p *Pattern, text string) {
	t.Helper()
	re := regexp.MustCompile(p.expr)
	for _, n := range []int{0, 1, 2} {
		if got, want := p.FindAllStringIndex(text, n), re.FindAllStringIndex(text, n); !reflect.DeepEqual(got, want) {
			t.Fatalf("%q on %.200q: FindAllStringIndex(%d) = %v, regexp %v", p.expr, text, n, got, want)
		}
	}
	if got, want := p.ReplaceAllString(text, "<$0>"), re.ReplaceAllString(text, "<$0>"); got != want {
		t.Fatalf("%q on %.200q: expanded ReplaceAllString = %.200q, regexp %.200q", p.expr, text, got, want)
	}
}

func TestDeclaredPatternsMatchLikeRegexpOnDisclosureTexts(t *testing.T) {
	texts := disclosureTexts(t)
	for _, d := range declaredPatterns(t) {
		t.Run(d.at.String(), func(t *testing.T) {
			t.Parallel()
			p := LazyPattern(d.expr)
			example := string(exampleOf(t, d.expr))
			spread := "가 " + example + example + "\xea\xb3" + example + "\n" + example
			requireSameAsRegexp(t, p, example)
			requireSameAsRegexp(t, p, spread)
			requireSameLimitsAndExpansions(t, p, spread)
			for _, text := range texts {
				requireSameAsRegexp(t, p, text)
			}
		})
	}
}

func searchTime(find func(string, int) [][]int, text string) time.Duration {
	start := time.Now()
	find(text, -1)
	return time.Since(start)
}

func requireNoSlowerThanRegexpByFactor(t *testing.T, expr, text string, factor time.Duration) {
	t.Helper()
	const attempts = 5
	p, re := LazyPattern(expr), regexp.MustCompile(expr)
	p.MatchString("")
	var got, want time.Duration
	for range attempts {
		got, want = searchTime(p.FindAllStringIndex, text), searchTime(re.FindAllStringIndex, text)
		if got <= factor*want {
			return
		}
	}
	t.Errorf("%q took %v on %d bytes of repeated %.30q, regexp takes %v", expr, got, len(text), text, want)
}

func TestRepeatedPatternStartsStayAsCheapAsRegexp(t *testing.T) {
	const size = 8 << 10
	exprs := append([]string(nil), overlappingRepeatExprs...)
	for _, d := range declaredPatterns(t) {
		if scannableLeads(regexp.MustCompile(d.expr)) != nil {
			exprs = append(exprs, d.expr)
		}
	}
	if scanned := len(exprs) - len(overlappingRepeatExprs); scanned < 40 {
		t.Fatalf("only %d declared patterns are scanned by their first letters", scanned)
	}
	for _, expr := range exprs {
		example := exampleOf(t, expr)
		if len(example) == 0 {
			continue
		}
		for _, unit := range []string{string(example[:1]), string(example[:max(1, len(example)-1)])} {
			requireNoSlowerThanRegexpByFactor(t, expr, strings.Repeat(unit, size/len(unit)), 30)
		}
	}
}

func TestPatternWithALiteralPrefixSearchesAsFastAsRegexp(t *testing.T) {
	const size = 200 << 10
	checked := 0
	for _, d := range declaredPatterns(t) {
		prefix, _ := regexp.MustCompile(d.expr).LiteralPrefix()
		if len(prefix) < 2 || prefix[0] >= utf8.RuneSelf {
			continue
		}
		checked++
		unit := prefix[:1] + " "
		requireNoSlowerThanRegexpByFactor(t, d.expr, strings.Repeat(unit, size/len(unit)), 5)
	}
	if checked == 0 {
		t.Fatal("no declared pattern starts with a literal of two or more letters")
	}
}

func TestTextWithoutAPatternsFirstLettersIsSkippedNotMatched(t *testing.T) {
	const expr = `공\s*개\s*매\s*수\s*가\s*격|매\s*수\s*가\s*격`
	text := strings.Repeat("보통주 1,000주를 취득하는 이사회 결의 ", 20_000)
	p, re := LazyPattern(expr), regexp.MustCompile(expr)
	p.MatchString("")
	var got, want time.Duration
	for range 5 {
		got, want = searchTime(p.FindAllStringIndex, text), searchTime(re.FindAllStringIndex, text)
		if got*5 < want {
			return
		}
	}
	t.Fatalf("a text without the first letters of %q took %v, regexp takes %v", expr, got, want)
}

func FuzzPatternMatchesLikeRegexp(f *testing.F) {
	for _, expr := range scanEdgeExprs {
		f.Add(expr, "aab ac\nabc aabbc 공 개매수 주식 수\xea\xb3\uFFFDa cab")
	}
	for _, d := range declaredPatterns(f) {
		f.Add(d.expr, "가 "+strings.Repeat(string(exampleOf(f, d.expr)), 2))
	}
	f.Fuzz(func(t *testing.T, expr, text string) {
		if len(expr) > 1<<10 || strings.Contains(expr, `\Q`) {
			return
		}
		if _, err := regexp.Compile(expr); err != nil {
			return
		}
		p := LazyPattern(expr)
		requireSameAsRegexp(t, p, text)
		requireSameLimitsAndExpansions(t, p, text)
	})
}
