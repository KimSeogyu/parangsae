package court

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/execution"
)

const (
	courtRepoRoot        = "../.."
	courtCodeVersionFile = "internal/execution/receipt_code_version.go"
	courtCommandDir      = "cmd/parangsae"
)

var (
	courtSourceDirs = []string{
		"internal/court", "internal/engine", "internal/eval", "internal/event", "internal/execution", "internal/fixed",
		"internal/forward", "internal/instrument", "internal/ledger", "internal/pit", "internal/timeline",
	}
	courtCommandPrefixes = []string{"court", "strategy_", "stream_"}
	courtInputValidators = map[string]bool{
		"github.com/KimSeogyu/parangsae/internal/ingest/opendart": true,
		"barOHLC":                     true,
		"isBarOHLCValid":              true,
		"derivedCorpActionProvenance": true,
	}
)

func isCourtCommandFile(name string) bool {
	for _, p := range courtCommandPrefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

func isProductionGoFile(rel string) bool {
	return strings.HasSuffix(rel, ".go") && !strings.HasSuffix(rel, "_test.go")
}

func courtSourceFiles(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, dir := range append([]string{courtCommandDir}, courtSourceDirs...) {
		err := filepath.WalkDir(filepath.Join(courtRepoRoot, dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, err := filepath.Rel(courtRepoRoot, p)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if !isProductionGoFile(rel) || rel == courtCodeVersionFile || (dir == courtCommandDir && !isCourtCommandFile(d.Name())) {
				return nil
			}
			out = append(out, rel)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	sort.Strings(out)
	return out
}

func courtSourceVersion(t *testing.T) string {
	t.Helper()
	h := sha256.New()
	for _, rel := range courtSourceFiles(t) {
		src, err := os.ReadFile(filepath.Join(courtRepoRoot, rel))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fmt.Fprintf(h, "%s %x\n", rel, sha256.Sum256(src))
	}
	return "parangsae-court/sha256:" + hex.EncodeToString(h.Sum(nil))
}

func TestCourtCodeVersionIsTheDigestOfTheJudgingSource(t *testing.T) {
	if want := courtSourceVersion(t); execution.CourtCodeVersion != want {
		t.Fatalf("source that decides court verdicts changed, so receipts of the previous source must stop verifying: set CourtCodeVersion in %s to\n%s", courtCodeVersionFile, want)
	}
}

func parseCourtFile(t *testing.T, rel string) *ast.File {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(courtRepoRoot, rel), nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func packageLevelNames(f *ast.File) []string {
	var out []string
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil {
				out = append(out, d.Name.Name)
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					out = append(out, s.Name.Name)
				case *ast.ValueSpec:
					for _, n := range s.Names {
						out = append(out, n.Name)
					}
				}
			}
		}
	}
	return out
}

func TestCourtCodeVersionCoversEverySourceTheVerdictDependsOn(t *testing.T) {
	covered := func(importPath string) bool {
		for _, dir := range courtSourceDirs {
			if importPath == "github.com/KimSeogyu/parangsae/"+dir || strings.HasPrefix(importPath, "github.com/KimSeogyu/parangsae/"+dir+"/") {
				return true
			}
		}
		return courtInputValidators[importPath]
	}
	elsewhere := make(map[string]string)
	entries, err := os.ReadDir(filepath.Join(courtRepoRoot, courtCommandDir))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !isProductionGoFile(e.Name()) || isCourtCommandFile(e.Name()) {
			continue
		}
		for _, name := range packageLevelNames(parseCourtFile(t, courtCommandDir+"/"+e.Name())) {
			elsewhere[name] = e.Name()
		}
	}
	for _, rel := range courtSourceFiles(t) {
		f := parseCourtFile(t, rel)
		for _, imp := range f.Imports {
			path := strings.Trim(imp.Path.Value, "\"")
			if strings.HasPrefix(path, "github.com/KimSeogyu/parangsae/") && !covered(path) {
				t.Errorf("%s imports %s, which CourtCodeVersion does not cover", rel, path)
			}
		}
		if !strings.HasPrefix(rel, courtCommandDir+"/") {
			continue
		}
		for _, decl := range f.Decls {
			ast.Inspect(decl, func(n ast.Node) bool {
				id, ok := n.(*ast.Ident)
				if ok && elsewhere[id.Name] != "" && !courtInputValidators[id.Name] {
					t.Errorf("%s uses %s from %s, which CourtCodeVersion does not cover", rel, id.Name, elsewhere[id.Name])
				}
				return true
			})
		}
	}
}

func TestReceiptsOfTheHandWrittenCodeVersionAreRejected(t *testing.T) {
	raw, _ := wp6ProvenReceipt(t)
	old := wp6MutateReceipt(t, raw, func(prov map[string]any) { prov["code_version"] = "parangsae-court/2026-12-22" })
	if _, err := execution.VerifyProvenReceiptBytes(old, "multi_trade_event"); !errors.Is(err, execution.ErrInvalidReceipt) || !strings.Contains(err.Error(), "code_version") {
		t.Fatalf("a receipt judged before the version was bound to the source must be rejected, got %v", err)
	}
}
