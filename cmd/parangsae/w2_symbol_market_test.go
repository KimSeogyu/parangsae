package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type w2MarketRun struct {
	market *wp5Market
	args   []string
	stream string
}

func newW2MarketRun(t *testing.T) *w2MarketRun {
	t.Helper()
	m := newWP5Market(t)
	m.kisRows["086520"] = wp5FlatRows(timeline.MakeDate(2024, time.December, 16), timeline.MakeDate(2024, time.December, 20), 50_000)
	m.corpCodes["086520"] = "00999999"
	dir := t.TempDir()
	run := &w2MarketRun{market: m, stream: filepath.Join(dir, "s.jsonl")}
	run.args = []string{
		"--from=20241216",
		"--to=20241220",
		"--kis",
		"--out-dir=" + filepath.Join(dir, "out"),
		"--stream-out=" + run.stream,
	}
	return run
}

func (run *w2MarketRun) listFiling(corpCls string) {
	run.market.filings = []opendart.ListItem{{
		CorpCls: corpCls, CorpName: "상폐대상코스닥", CorpCode: "00999999", StockCode: "086520",
		ReportNm: "공개매수신고서", RceptNo: "20241217000001", RceptDt: "20241217",
	}}
	run.args = append(run.args, "--detail-ty=D004")
}

func (run *w2MarketRun) collect(t *testing.T, extra ...string) error {
	t.Helper()
	srv := run.market.start()
	return runCollectWithEnv(append(run.args, extra...), wp5Env(t, srv, wp5KST(2025, time.January, 10, 12, 0)), wp5Logger(nil))
}

func w2MarketMap(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "market_map.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return "--market-map=" + path
}

func TestW2UnlistedClassSymbolNeedsAnExplicitMarket(t *testing.T) {
	t.Parallel()
	for _, meta := range []wp5KISMeta{{market: "KOSPI", status: "58"}, {market: "KOSDAQ", status: "58"}, {market: "KOSPI", status: "51"}} {
		t.Run(meta.market+"_"+meta.status, func(t *testing.T) {
			run := newW2MarketRun(t)
			run.listFiling("E")
			run.market.kisMeta["086520"] = meta
			err := run.collect(t)
			if !errors.Is(err, ErrSymbolMarketNotEstablished) || !strings.Contains(err.Error(), "086520") || !strings.Contains(err.Error(), "--market-map") {
				t.Fatalf("expected a corp_cls E symbol to need an explicit market whatever KIS answers, got %v", err)
			}
			if _, statErr := os.Stat(run.stream); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("stream must not be written with a guessed market: %v", statErr)
			}
		})
	}
}

func TestW2UnlistedClassSymbolUsesTheExplicitMarket(t *testing.T) {
	t.Parallel()
	run := newW2MarketRun(t)
	run.listFiling("E")
	run.market.kisMeta["086520"] = wp5KISMeta{market: "KOSPI", status: "58"}
	if err := run.collect(t, w2MarketMap(t, `{"086520":"KRX_KOSDAQ"}`)); err != nil {
		t.Fatal(err)
	}
	for _, r := range wp5ReadStream(t, run.stream) {
		if r.Market != "KRX_KOSDAQ" {
			t.Fatalf("expected every record on the explicit KRX_KOSDAQ market, got %+v", r)
		}
	}
}

func TestW2KISMarketOfADelistedSymbolIsNotEvidence(t *testing.T) {
	t.Parallel()
	cases := []struct {
		status  string
		wantErr error
	}{{"58", ErrSymbolMarketNotEstablished}, {"51", nil}}
	for _, tc := range cases {
		t.Run("status_"+tc.status, func(t *testing.T) {
			run := newW2MarketRun(t)
			run.market.kisMeta["086520"] = wp5KISMeta{market: "KOSPI", status: tc.status}
			if err := run.collect(t, "--detail-ty=", "--symbols=086520"); !errors.Is(err, tc.wantErr) {
				t.Fatalf("status %s: expected %v, got %v", tc.status, tc.wantErr, err)
			}
		})
	}
}

func w2OffKOSPIGridBars(t *testing.T, market instrument.Market, day timeline.Date, volume int64) []kis.DualDailyBar {
	return []kis.DualDailyBar{wp5Dual(t, "048260", market, day, 138_200, 139_000, 137_500, 138_500, volume, 1_385_000)}
}

func TestW2PreUnificationTickGridExposesAWrongMarket(t *testing.T) {
	t.Parallel()
	lastLegacy := timeline.MakeDate(2023, time.January, 20)
	unified := timeline.MakeDate(2023, time.January, 25)
	kospi, kosdaq := instrument.MarketKRXKOSPI, instrument.MarketKRXKOSDAQ
	cases := []struct {
		name    string
		market  instrument.Market
		day     timeline.Date
		volume  int64
		wantErr error
	}{
		{"kosdaq_prices_labelled_kospi", kospi, lastLegacy, 1_000, ErrMarketTickGridMismatch},
		{"kosdaq_prices_labelled_kosdaq", kosdaq, lastLegacy, 1_000, nil},
		{"halted_row_is_not_traded_evidence", kospi, lastLegacy, 0, nil},
		{"grids_are_shared_since_unification", kospi, unified, 1_000, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dual := w2OffKOSPIGridBars(t, tc.market, tc.day, tc.volume)
			_, _, err := ReconcileSymbolTimeline(reconcileRequest{symbol: "048260", market: tc.market, fromDate: tc.day, toDate: tc.day, kisDualBars: dual})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("kis tier: expected %v, got %v", tc.wantErr, err)
			}
			if tc.wantErr != nil && (!strings.Contains(err.Error(), "048260 2023-01-20") || !strings.Contains(err.Error(), "KRX_KOSDAQ")) {
				t.Fatalf("expected the error to name the symbol, date and fitting market, got %v", err)
			}
			if _, _, err := ReconcileSymbolTimeline(reconcileRequest{symbol: "048260", market: tc.market, fromDate: tc.day, toDate: tc.day, krxRawBars: []pit.MarketBar{dual[0].Bar}}); !errors.Is(err, tc.wantErr) {
				t.Fatalf("krx raw tier: expected %v, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestW2EverySymbolWithoutAMarketIsReportedAtOnce(t *testing.T) {
	t.Parallel()
	run := newW2MarketRun(t)
	run.listFiling("E")
	run.market.filings = append(run.market.filings, opendart.ListItem{
		CorpCls: "E", CorpName: "상폐대상둘", CorpCode: "00999998", StockCode: "048260",
		ReportNm: "공개매수신고서", RceptNo: "20241217000002", RceptDt: "20241217",
	})
	err := run.collect(t)
	if !errors.Is(err, ErrSymbolMarketNotEstablished) || !strings.Contains(err.Error(), "086520") || !strings.Contains(err.Error(), "048260") {
		t.Fatalf("expected both delisted symbols in one error, got %v", err)
	}
}
