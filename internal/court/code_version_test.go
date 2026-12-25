package court

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/forward"
)

const (
	courtRepoRoot        = "../.."
	courtCodeVersionFile = "internal/forward/court_code_version.go"
	courtCommandDir      = "cmd/parangsae"
)

var (
	courtSourceDirs = []string{
		"internal/court",
		"internal/eval",
		"internal/event",
		"internal/fixed",
		"internal/forward",
		"internal/ledger",
		"internal/runtime",
		"internal/spec",
		"internal/storage/parquet",
		"internal/timeline",
	}
	courtCommandPrefixes = []string{"court"}
	courtInputValidators = map[string]bool{
		"github.com/KimSeogyu/parangsae/internal/secrets": true,
	}
	courtStrategyDispatchSymbols = map[string]bool{
		"strategyRegistryEntries": true,
		"strategyCodeVersions":    true,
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
	return hex.EncodeToString(h.Sum(nil))
}

func TestCourtCodeVersionIsTheDigestOfTheJudgingSource(t *testing.T) {
	if want := courtSourceVersion(t); forward.CourtCodeVersion != want {
		t.Fatalf("source that decides court verdicts changed, so receipts of the previous source must stop verifying: set CourtCodeVersion in %s to\n%s", courtCodeVersionFile, want)
	}
}

func isRaceBuild() bool {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return false
	}
	for _, s := range bi.Settings {
		if s.Key == "-race" && s.Value == "true" {
			return true
		}
	}
	return false
}

func loadExportMapForCmd(t *testing.T) map[string]string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	args := []string{"list", "-export", "-json", "-deps"}
	if isRaceBuild() {
		args = append(args, "-race")
	}
	args = append(args, "./cmd/parangsae")
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = courtRepoRoot
	raw, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -export -json -deps ./cmd/parangsae: %v", err)
	}
	exports := make(map[string]string)
	dec := json.NewDecoder(bytes.NewReader(raw))
	for {
		var pkg struct {
			ImportPath string
			Export     string
		}
		if err := dec.Decode(&pkg); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatal(err)
		}
		if pkg.ImportPath != "" && pkg.Export != "" {
			exports[pkg.ImportPath] = pkg.Export
		}
	}
	return exports
}

func typeCheckCmdPackage(t *testing.T, exports map[string]string) (*token.FileSet, *types.Package, *types.Info, map[string]*ast.File) {
	t.Helper()
	fset := token.NewFileSet()
	cmdDir := filepath.Join(courtRepoRoot, courtCommandDir)
	entries, err := os.ReadDir(cmdDir)
	if err != nil {
		t.Fatal(err)
	}
	var astFiles []*ast.File
	byRel := make(map[string]*ast.File)
	for _, e := range entries {
		if !isProductionGoFile(e.Name()) {
			continue
		}
		rel := courtCommandDir + "/" + e.Name()
		af, err := parser.ParseFile(fset, filepath.Join(courtRepoRoot, rel), nil, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		astFiles = append(astFiles, af)
		byRel[rel] = af
	}
	imp := importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		exp, ok := exports[path]
		if !ok {
			return nil, fmt.Errorf("missing export for %s", path)
		}
		return os.Open(exp)
	})
	info := &types.Info{
		Defs: make(map[*ast.Ident]types.Object),
		Uses: make(map[*ast.Ident]types.Object),
	}
	cfg := types.Config{Importer: imp}
	pkg, err := cfg.Check("github.com/KimSeogyu/parangsae/"+courtCommandDir, fset, astFiles, info)
	if err != nil {
		t.Fatalf("typecheck cmd/parangsae: %v", err)
	}
	return fset, pkg, info, byRel
}

func TestCourtCodeVersionCoversEverySourceTheVerdictDependsOn(t *testing.T) {
	covered := func(rel, importPath string) bool {
		for _, dir := range courtSourceDirs {
			if importPath == "github.com/KimSeogyu/parangsae/"+dir || strings.HasPrefix(importPath, "github.com/KimSeogyu/parangsae/"+dir+"/") {
				return true
			}
		}
		if courtInputValidators[importPath] {
			return true
		}
		if rel == "cmd/parangsae/court_streams.go" && importPath == "github.com/KimSeogyu/parangsae" {
			return true
		}
		return rel == "cmd/parangsae/court_output.go" && importPath == "github.com/KimSeogyu/parangsae/internal/report"
	}

	exports := loadExportMapForCmd(t)
	fset, cmdPkg, info, cmdFiles := typeCheckCmdPackage(t, exports)

	for _, rel := range courtSourceFiles(t) {
		af := cmdFiles[rel]
		if af == nil {
			var err error
			af, err = parser.ParseFile(fset, filepath.Join(courtRepoRoot, rel), nil, 0)
			if err != nil {
				t.Fatal(err)
			}
		}
		for _, imp := range af.Imports {
			p := strings.Trim(imp.Path.Value, "\"")
			if (p == "github.com/KimSeogyu/parangsae" || strings.HasPrefix(p, "github.com/KimSeogyu/parangsae/")) && !covered(rel, p) {
				t.Errorf("%s imports %s, which CourtCodeVersion does not cover", rel, p)
			}
		}
		if !strings.HasPrefix(rel, courtCommandDir+"/") {
			continue
		}
		for _, decl := range af.Decls {
			ast.Inspect(decl, func(n ast.Node) bool {
				id, ok := n.(*ast.Ident)
				if !ok {
					return true
				}
				obj := info.Uses[id]
				if obj == nil || obj.Pkg() != cmdPkg || obj.Parent() != cmdPkg.Scope() {
					return true
				}
				defPos := fset.Position(obj.Pos())
				defBase := filepath.Base(defPos.Filename)
				if isCourtCommandFile(defBase) {
					return true
				}
				if rel == "cmd/parangsae/court_strategy_dispatch.go" && courtStrategyDispatchSymbols[obj.Name()] {
					return true
				}
				t.Errorf("%s uses %s from %s, which CourtCodeVersion does not cover", rel, obj.Name(), defBase)
				return true
			})
		}
	}
}

func TestReceiptsOfTheHandWrittenCodeVersionAreRejected(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signer := &testEd25519Signer{keyID: "k1", pub: pub, priv: priv}
	kr := forward.Keyring{
		SchemaVersion: 2,
		Keys: []forward.KeyringEntry{{
			KeyID:        "k1",
			PubKeyBase64: base64.StdEncoding.EncodeToString(pub),
			CreatedAt:    "2026-12-01T00:00:00Z",
		}},
	}
	raw, trialLog := wp6ProvenReceiptWithSigner(t, signer, kr)
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	payload := m["payload"].(map[string]any)
	payload["court_code_version"] = "parangsae-court/2026-12-22"
	canon, ok := forward.CanonicalJSONBytes(mustMarshalJSON(t, payload))
	if !ok {
		t.Fatal("canonicalization failed")
	}
	sig, err := signer.Sign(append([]byte(receiptSignatureDomain), canon...))
	if err != nil {
		t.Fatal(err)
	}
	m["signature_base64"] = base64.StdEncoding.EncodeToString(sig)
	old := mustMarshalIndentJSON(t, m)

	v, err := forward.NewReceiptVerifier(kr, *zeroPrefixCheckpoint())
	if err != nil {
		t.Fatal(err)
	}
	expected := forward.ExpectedCodeVersions{
		Court:    forward.CourtCodeVersion,
		Strategy: payload["strategy_code_sha256"].(string),
	}
	if _, err := v.Verify(old, expected, trialLog.path); !errors.Is(err, forward.ErrCodeVersionMismatch) {
		t.Fatalf("a receipt judged before the version was bound to the source must be rejected with ErrCodeVersionMismatch, got %v", err)
	}
}
