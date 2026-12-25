package main

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/report"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/storage/parquet"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestCourtFailsABetaAuditThatNeverTrades(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var shortW wp9Facts
	for _, d := range wp9Sessions(timeline.MakeDate(2024, time.January, 2), 5) {
		shortW.bar(d, "069500", spec.MarketETF, 20_000, 20_000, 20_000, true)
	}
	noTradeManifest := shortW.parquetManifest(t, filepath.Join(dir, "short"), filepath.Join(dir, "short", "manifest.json"), "dev", spec.AssetKRXEquity)
	etfManifest := buildWave1CETFManifest(t, filepath.Join(dir, "etf"))

	for name, args := range map[string][]string{
		"too_short_lookback":        {"--strategy=etf_cta", "--dev-manifest=" + noTradeManifest},
		"strategy_without_its_data": {"--strategy=tender", "--dev-manifest=" + etfManifest},
	} {
		t.Run(name, func(t *testing.T) {
			receipt := filepath.Join(dir, name+".json")
			fullArgs := append([]string{
				"court", "--track=beta_audit", "--asset-class=KRX_EQUITY",
				"--spec-dir=../../spec/markets",
				"--initial-capital=KRW:100000000", "--reporting-currency=KRW",
				"--liquidity-policy=etf_lp", "--receipt-out=" + receipt,
			}, args...)
			if rc := run(fullArgs); rc != 1 {
				t.Errorf("exit = %d, want 1", rc)
			}
			raw, err := os.ReadFile(receipt)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(raw), `"verdict_status": "AUDIT_FAIL"`) || !strings.Contains(string(raw), "zero fills executed") {
				t.Errorf("receipt must be AUDIT_FAIL for zero fills, got %s", raw)
			}
		})
	}
}

func TestCompareMarksOnlyTheStrategyThatNeverTradesAsFailed(t *testing.T) {
	t.Parallel()
	manifest := buildWave1CETFManifest(t, t.TempDir())
	cf, err := parseCompareFlags([]string{
		"--strategies=etf_cta,tender",
		"--dev-manifest=" + manifest,
		"--asset-class=KRX_EQUITY",
		"--spec-dir=../../spec/markets",
		"--initial-capital=KRW:100000000",
		"--reporting-currency=KRW",
		"--liquidity-policy=etf_lp",
	})
	if err != nil {
		t.Fatal(err)
	}
	fac := parquet.NewFactIteratorFactory()
	defer func() { _ = fac.Close() }()
	req, code := buildCompareRequest(cf, []string{"etf_cta", "tender"}, fac, slog.New(slog.DiscardHandler))
	if code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	rep, err := report.RunCompare(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"kr_etf_cta_v1":         court.StatusAuditPass,
		"kr_tender_exchange_v1": court.StatusAuditFail,
	}
	for _, row := range rep.Rows {
		if row.VerdictStatus != want[row.StrategyID] {
			t.Errorf("%s = %s, want %s", row.StrategyID, row.VerdictStatus, want[row.StrategyID])
		}
	}
}
