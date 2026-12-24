package data

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/instrument"
	intpit "github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/streamjsonl"
	"github.com/KimSeogyu/parangsae/timeline"
)

func TestLoadAndImportOHLCVCSV(t *testing.T) {
	csvText := strings.Join([]string{
		"\uFEFFdate,open,high,low,close,volume",
		"2024-01-02,100.50,102.00,99.75,101.25,1500000",
		"2024-01-03,101.50,104.00,101.00,103.50,1800000",
	}, "\n")
	stream, err := LoadOHLCVCSV(strings.NewReader(csvText), "AAPL", instrument.MarketUS)
	if err != nil {
		t.Fatalf("LoadOHLCVCSV: %v", err)
	}
	if stream.Len() != 2 {
		t.Fatalf("Len = %d, want 2", stream.Len())
	}
	lastAv, _ := stream.LastAvailable()
	facts := stream.CausalSlice(timeline.NewDecisionTime(lastAv.Micros()))
	b0 := facts[0].Value().Payload.(intpit.MarketBar)
	b1 := facts[1].Value().Payload.(intpit.MarketBar)
	if !b0.VerifiedRaw || b0.RawClose.Ticks() != 101_25000000 {
		t.Fatalf("unexpected bar 0: %+v", b0)
	}
	if b1.PrevClose != b0.RawClose {
		t.Fatalf("PrevClose = %v, want %v", b1.PrevClose, b0.RawClose)
	}

	dir := t.TempDir()
	inPath := filepath.Join(dir, "aapl.csv")
	outPath := filepath.Join(dir, "aapl.jsonl")
	if err := os.WriteFile(inPath, []byte(csvText), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ImportOHLCVCSV(inPath, outPath, "AAPL", instrument.MarketUS); err != nil {
		t.Fatalf("ImportOHLCVCSV: %v", err)
	}
	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 {
		t.Fatalf("jsonl lines = %d, want 2", len(lines))
	}
	var rec streamjsonl.Record
	if err := json.Unmarshal([]byte(lines[1]), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Kind != "bar" || rec.Symbol != "AAPL" || rec.Market != "US" || rec.Bar == nil || !rec.Bar.VerifiedRaw {
		t.Fatalf("unexpected jsonl record: %+v", rec)
	}
}

func TestLoadOHLCVCSVRejectsInvalidOHLC(t *testing.T) {
	bad := "date,open,high,low,close,volume\n2024-01-02,100,99,98,99,1000\n"
	if _, err := LoadOHLCVCSV(strings.NewReader(bad), "AAPL", instrument.MarketUS); err == nil {
		t.Fatal("expected error for low/high inversion")
	}
}

func TestYahooCSVAndFetchYahooDaily(t *testing.T) {
	csvText := strings.Join([]string{
		"Date,Open,High,Low,Close,Adj Close,Volume",
		"2024-01-02,187.15,188.44,183.89,185.64,184.90,82488700",
		"2024-01-03,null,null,null,null,null,null",
		"2024-01-04,182.15,183.09,180.88,181.91,181.20,71983600",
	}, "\n")
	dir := t.TempDir()
	inPath := filepath.Join(dir, "yahoo.csv")
	outPath := filepath.Join(dir, "yahoo.jsonl")
	if err := os.WriteFile(inPath, []byte(csvText), 0o600); err != nil {
		t.Fatal(err)
	}
	stream, err := ImportYahooCSV(inPath, outPath, "AAPL", instrument.MarketUS)
	if err != nil {
		t.Fatalf("ImportYahooCSV: %v", err)
	}
	if stream.Len() != 2 {
		t.Fatalf("YahooCSV Len = %d, want 2 (skipping null row)", stream.Len())
	}
	lastAv, _ := stream.LastAvailable()
	b0 := stream.CausalSlice(timeline.NewDecisionTime(lastAv.Micros()))[0].Value().Payload.(intpit.MarketBar)
	if b0.RawClose.Ticks() != 185_64000000 {
		t.Fatalf("must use unadjusted Close 185.64, got %d", b0.RawClose.Ticks())
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Fatalf("expected GET, got %s", r.Method)
		}
		if !strings.HasPrefix(r.URL.Path, "/v8/finance/chart/SPY") {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{
			"chart": {
				"result": [{
					"timestamp": [1704207600, 1704294000, 1704380400],
					"indicators": {
						"quote": [{
							"open": [472.16, null, 468.30],
							"high": [473.67, null, 470.96],
							"low": [470.49, null, 467.05],
							"close": [472.65, null, 468.79],
							"volume": [1.2e+06, null, 950000]
						}]
					}
				}],
				"error": null
			}
		}`))
	}))
	defer srv.Close()

	fetched, err := FetchYahooDaily(context.Background(), YahooFetchConfig{
		Symbol:  "SPY",
		Market:  instrument.MarketUS,
		From:    timeline.MakeDate(2024, time.January, 2),
		To:      timeline.MakeDate(2024, time.January, 5),
		BaseURL: srv.URL,
		Client:  srv.Client(),
	})
	if err != nil {
		t.Fatalf("FetchYahooDaily: %v", err)
	}
	if fetched.Len() != 2 {
		t.Fatalf("fetched Len = %d, want 2", fetched.Len())
	}
}

func TestBinanceVisionKlinesAndFunding(t *testing.T) {
	klineCSV := strings.Join([]string{
		"1704067200000,42283.58,44184.10,42180.77,44179.55,37174.5062,1704153599999,1606027598.12,123456,19000.1,820000000,0",
		"1704153600000000,44179.55,45879.63,44169.81,44946.91,65114.23,1704239999999999,2940000000.0,234567,33000.0,1500000000,0",
	}, "\n")
	dir := t.TempDir()
	kPath := filepath.Join(dir, "btc_klines.csv")
	kOut := filepath.Join(dir, "btc_klines.jsonl")
	if err := os.WriteFile(kPath, []byte(klineCSV), 0o600); err != nil {
		t.Fatal(err)
	}
	kStream, err := ImportBinanceVisionCSV(BinanceImportConfig{
		InputPath:  kPath,
		OutputPath: kOut,
		Symbol:     "BTCUSDT",
		Market:     instrument.MarketCryptoSpot,
		Kind:       BinanceKlines,
	})
	if err != nil {
		t.Fatalf("ImportBinanceVisionCSV klines: %v", err)
	}
	if kStream.Len() != 2 {
		t.Fatalf("kline Len = %d, want 2", kStream.Len())
	}
	kRaw, err := os.ReadFile(kOut)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(kRaw), `"market":"CRYPTO_SPOT"`) {
		t.Fatalf("expected CRYPTO_SPOT in JSONL output, got %s", string(kRaw))
	}
	if _, err := LoadBinanceVisionKlines(strings.NewReader(klineCSV), "BTCUSDT", instrument.MarketCryptoPerp); err != nil {
		t.Fatalf("LoadBinanceVisionKlines MarketCryptoPerp: %v", err)
	}

	fundingCSV := strings.Join([]string{
		"calc_time,funding_interval_hours,last_funding_rate",
		"1704067200000,8,0.00010000",
		"1704096000000000,8,-0.00025",
	}, "\n")
	fPath := filepath.Join(dir, "btc_funding.csv")
	fOut := filepath.Join(dir, "btc_funding.jsonl")
	if err := os.WriteFile(fPath, []byte(fundingCSV), 0o600); err != nil {
		t.Fatal(err)
	}
	fStream, err := ImportBinanceVisionCSV(BinanceImportConfig{
		InputPath:  fPath,
		OutputPath: fOut,
		Symbol:     "BTCUSDT",
		Market:     instrument.MarketCryptoPerp,
		Kind:       BinanceFunding,
	})
	if err != nil {
		t.Fatalf("ImportBinanceVisionCSV funding: %v", err)
	}
	if fStream.Len() != 2 {
		t.Fatalf("funding Len = %d, want 2", fStream.Len())
	}
	lastAv, _ := fStream.LastAvailable()
	facts := fStream.CausalSlice(timeline.NewDecisionTime(lastAv.Micros()))
	s0 := facts[0].Value().Payload.(intpit.SeriesRecord)
	s1 := facts[1].Value().Payload.(intpit.SeriesRecord)
	if s0.Series != "funding_rate" || s0.Unit != intpit.UnitRatio || s0.Value != 1 || s0.ScaleExp != -4 {
		t.Fatalf("unexpected funding s0: %+v", s0)
	}
	if s1.Value != -25 || s1.ScaleExp != -5 {
		t.Fatalf("unexpected funding s1: %+v", s1)
	}
}
