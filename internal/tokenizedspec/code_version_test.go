package tokenizedspec_test

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/tokenizedspec"
)

type stubContributor struct {
	pkg  string
	hash string
}

func (stubContributor) MarginRules() map[spec.VenueID]spec.MarginRule { return nil }
func (stubContributor) PreTradeRiskRules() []spec.PreTradeRiskRule    { return nil }
func (stubContributor) PositionRiskRules() []spec.PositionRiskRule    { return nil }
func (stubContributor) ValidateRunConfig(_ string, _ int) error       { return nil }
func (s stubContributor) AssetSpecCodeSHA256() string                 { return s.hash }
func (s stubContributor) AssetSpecCodeEntries() map[string]string {
	return map[string]string{s.pkg: s.hash}
}

func TestCodeVersionMatchesSourceDigestAndCombines(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	pkgDir := filepath.Join(repoRoot, "internal", "tokenizedspec")
	var rels []string
	err := filepath.WalkDir(pkgDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || name == "code_version.go" {
			return nil
		}
		rel, err := filepath.Rel(repoRoot, p)
		if err != nil {
			return err
		}
		rels = append(rels, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(rels)
	h := sha256.New()
	for _, rel := range rels {
		raw, err := os.ReadFile(filepath.Join(repoRoot, rel))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = h.Write([]byte(rel))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write(raw)
		_, _ = h.Write([]byte{0})
	}
	want := hex.EncodeToString(h.Sum(nil))
	if tokenizedspec.CodeVersion != want {
		t.Fatalf("tokenizedspec.CodeVersion = %s, want %s", tokenizedspec.CodeVersion, want)
	}

	p, err := tokenizedspec.NewProvider(tokenizedspec.Config{
		MaxOracleDivergenceBps: fixed.MustBps(100),
	})
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	contrib, ok := p.(spec.AssetSpecPackageContributor)
	if !ok {
		t.Fatalf("tokenizedspec provider must implement AssetSpecPackageContributor")
	}
	entries := contrib.AssetSpecCodeEntries()
	if len(entries) != 1 || entries["internal/tokenizedspec"] != tokenizedspec.CodeVersion {
		t.Fatalf("AssetSpecCodeEntries = %+v", entries)
	}
	wantSingle := sha256.Sum256([]byte("internal/tokenizedspec " + tokenizedspec.CodeVersion + "\n"))
	if got := p.AssetSpecCodeSHA256(); got != hex.EncodeToString(wantSingle[:]) {
		t.Fatalf("AssetSpecCodeSHA256 = %s, want %s", got, hex.EncodeToString(wantSingle[:]))
	}

	combined, err := spec.CombineAssetSpecProviders(stubContributor{pkg: "internal/hlmargin", hash: strings.Repeat("a", 64)}, p)
	if err != nil {
		t.Fatalf("CombineAssetSpecProviders: %v", err)
	}
	if digest := combined.AssetSpecCodeSHA256(); len(digest) != 64 {
		t.Fatalf("expected 64-hex combined digest, got %q", digest)
	}
}
