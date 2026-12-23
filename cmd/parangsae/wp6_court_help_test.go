package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
)

func wp6ResolvableStrategyKeys(t *testing.T) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "strategy_common.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	ast.Inspect(f, func(n ast.Node) bool {
		fn, ok := n.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "resolveStrategyFactory" {
			return true
		}
		ast.Inspect(fn.Body, func(m ast.Node) bool {
			cc, ok := m.(*ast.CaseClause)
			if !ok {
				return true
			}
			for _, e := range cc.List {
				lit, ok := e.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				k, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatal(err)
				}
				keys = append(keys, k)
			}
			return true
		})
		return false
	})
	if len(keys) == 0 {
		t.Fatal("found no resolveStrategyFactory case keys")
	}
	return keys
}

func wp6CourtUsage(t *testing.T) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stderr
	os.Stderr = w
	rc := run([]string{"court", "-h"})
	os.Stderr = orig
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if rc != 0 {
		t.Fatalf("court -h exit=%d, want 0", rc)
	}
	return string(out)
}

func TestWP6CourtHelpListsEveryStrategyWithOnHoldStatus(t *testing.T) {
	usage := wp6CourtUsage(t)
	onHold := map[string]bool{"long_short_pair": true, "nxt_post_disclosure": true, "flow_smart_money": true}
	for _, key := range wp6ResolvableStrategyKeys(t) {
		if _, err := resolveStrategyFactory(key); err != nil {
			t.Fatalf("parsed key %q does not resolve: %v", key, err)
		}
		if !strings.Contains(usage, key) {
			t.Fatalf("court help omits resolvable strategy %q:\n%s", key, usage)
		}
		marked := strings.Contains(usage, key+" (on hold)")
		if marked != onHold[key] {
			t.Fatalf("court help on-hold marker for %q = %v, want %v:\n%s", key, marked, onHold[key], usage)
		}
	}
	idx := strings.Index(usage, "strategy: ")
	if idx < 0 {
		t.Fatalf("court help lacks the strategy list:\n%s", usage)
	}
	line := usage[idx+len("strategy: "):]
	if end := strings.Index(line, " (default"); end >= 0 {
		line = line[:end]
	}
	if end := strings.IndexByte(line, '\n'); end >= 0 {
		line = line[:end]
	}
	for _, name := range strings.Split(line, " | ") {
		key := strings.TrimSuffix(strings.TrimSpace(name), " (on hold)")
		if _, err := resolveStrategyFactory(key); err != nil {
			t.Fatalf("court help lists %q which does not resolve: %v", key, err)
		}
	}
}
