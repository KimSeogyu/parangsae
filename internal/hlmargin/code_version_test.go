package hlmargin_test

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
	"github.com/KimSeogyu/parangsae/internal/hlmargin"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/tokenizedspec"
)

func TestCodeVersionMatchesSourceDigestAndCombinesWithTokenizedSpec(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	pkgDir := filepath.Join(repoRoot, "internal", "hlmargin")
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
	if hlmargin.CodeVersion != want {
		t.Fatalf("hlmargin.CodeVersion = %s, want %s", hlmargin.CodeVersion, want)
	}

	p := hlmargin.NewProvider()
	contrib, ok := p.(spec.AssetSpecPackageContributor)
	if !ok {
		t.Fatalf("hlmargin provider must implement AssetSpecPackageContributor")
	}
	entries := contrib.AssetSpecCodeEntries()
	if len(entries) != 1 || entries["internal/hlmargin"] != hlmargin.CodeVersion {
		t.Fatalf("AssetSpecCodeEntries = %+v", entries)
	}
	wantSingle := sha256.Sum256([]byte("internal/hlmargin " + hlmargin.CodeVersion + "\n"))
	if got := p.AssetSpecCodeSHA256(); got != hex.EncodeToString(wantSingle[:]) {
		t.Fatalf("AssetSpecCodeSHA256 = %s, want %s", got, hex.EncodeToString(wantSingle[:]))
	}

	tok, err := tokenizedspec.NewProvider(tokenizedspec.Config{
		MaxOracleDivergenceBps: fixed.MustBps(200),
		PreCloseRampSteps: []tokenizedspec.RampStep{
			{MinutesBeforeClose: 30, MaxLeverageBps: fixed.NewSignedBps(20000), MaxGrossNotionalBps: fixed.NewSignedBps(10000)},
			{MinutesBeforeClose: 5, MaxLeverageBps: fixed.NewSignedBps(0), MaxGrossNotionalBps: fixed.NewSignedBps(0)},
		},
	})
	if err != nil {
		t.Fatalf("tokenizedspec.NewProvider: %v", err)
	}
	combined, err := spec.CombineAssetSpecProviders(p, tok)
	if err != nil {
		t.Fatalf("CombineAssetSpecProviders: %v", err)
	}
	if digest := combined.AssetSpecCodeSHA256(); len(digest) != 64 {
		t.Fatalf("expected 64-hex combined digest, got %q", digest)
	}
	if err := combined.ValidateRunConfig("1m", 1); err != nil {
		t.Fatalf("combined.ValidateRunConfig: %v", err)
	}
	if len(combined.MarginRules()) != 1 || len(combined.PreTradeRiskRules()) != 1 || len(combined.PositionRiskRules()) != 1 {
		t.Fatalf("unexpected combined rule counts: margin=%d pre=%d pos=%d", len(combined.MarginRules()), len(combined.PreTradeRiskRules()), len(combined.PositionRiskRules()))
	}
}
