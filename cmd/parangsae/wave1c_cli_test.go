package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/streamjsonl"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func buildWave1CETFStreamFile(t *testing.T, dir string) string {
	t.Helper()
	symbols := multiAssetETFUniverse.symbols()
	var records []streamjsonl.Record
	d := timeline.MakeDate(2023, time.January, 2)
	sessions := 0
	for sessions < 280 {
		if instrument.IsKRXTradingDay(d) {
			for idx, sym := range symbols {
				px := int64(10_000 + sessions*20 + idx*100)
				if sym == "130680" {
					px = int64(10_000 - sessions*5)
				}
				pOpen, _ := fixed.PriceFromInt(px)
				pHigh, _ := fixed.PriceFromInt(px + 50)
				pLow, _ := fixed.PriceFromInt(px - 50)
				pClose, _ := fixed.PriceFromInt(px)
				vol, _ := fixed.QtyFromInt(100_000)
				records = append(records, streamjsonl.Record{
					Kind:   "bar",
					Date:   d,
					Symbol: sym,
					Market: "KRX_ETF",
					Bar: &streamjsonl.Bar{
						RawOpen: pOpen, RawHigh: pHigh, RawLow: pLow, RawClose: pClose,
						PrevClose: pClose, Volume: vol, VerifiedRaw: true,
					},
				})
			}
			sessions++
		}
		d = d.AddDays(1)
	}
	p := filepath.Join(dir, "etf_stream.jsonl")
	if err := WriteStreamJSONL(p, records); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestWave1CImportAllFormatsRoundTrip(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	csvIn := filepath.Join(dir, "us.csv")
	csvOut := filepath.Join(dir, "us.jsonl")
	csvBody := "date,open,high,low,close,volume\n2024-01-02,100,102,99,101,50000\n2024-01-03,101,103,100,102,60000\n"
	if err := os.WriteFile(csvIn, []byte(csvBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if rc := run([]string{"import", "--format=csv", "--input=" + csvIn, "--output=" + csvOut, "--symbol=SPY", "--market=US"}); rc != 0 {
		t.Fatalf("import csv exit=%d", rc)
	}
	if s, _, err := LoadStreamJSONL(csvOut); err != nil || s.Len() != 2 {
		t.Fatalf("LoadStreamJSONL(csvOut) len=%d err=%v", s.Len(), err)
	}

	yIn := filepath.Join(dir, "yahoo.csv")
	yOut := filepath.Join(dir, "yahoo.jsonl")
	yBody := "Date,Open,High,Low,Close,Adj Close,Volume\n2024-01-02,100,102,99,101,95,50000\n2024-01-03,null,null,null,null,null,null\n2024-01-04,101,104,100,103,97,70000\n"
	if err := os.WriteFile(yIn, []byte(yBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if rc := run([]string{"import", "--format=yahoo-csv", "--input=" + yIn, "--output=" + yOut, "--symbol=AAPL", "--market=US"}); rc != 0 {
		t.Fatalf("import yahoo-csv exit=%d", rc)
	}
	if s, _, err := LoadStreamJSONL(yOut); err != nil || s.Len() != 2 {
		t.Fatalf("LoadStreamJSONL(yOut) len=%d err=%v", s.Len(), err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"chart":{"result":[{"timestamp":[1704207600,1704294000],"indicators":{"quote":[{"open":[470,472],"high":[475,476],"low":[469,471],"close":[474,475],"volume":[100000,120000]}]}}],"error":null}}`)
	}))
	defer srv.Close()
	yfOut := filepath.Join(dir, "yahoo_fetch.jsonl")
	if rc := run([]string{"import", "--format=yahoo-fetch", "--output=" + yfOut, "--symbol=SPY", "--market=US", "--from=2024-01-01", "--to=2024-01-10", "--yahoo-base-url=" + srv.URL}); rc != 0 {
		t.Fatalf("import yahoo-fetch exit=%d", rc)
	}
	if s, _, err := LoadStreamJSONL(yfOut); err != nil || s.Len() != 2 {
		t.Fatalf("LoadStreamJSONL(yfOut) len=%d err=%v", s.Len(), err)
	}

	bkIn := filepath.Join(dir, "binance_kline.csv")
	bkOut := filepath.Join(dir, "binance_kline.jsonl")
	bkBody := "1704067200000,42000,43000,41500,42500,1000,1704153599999,42500000,100,500,21250000,0\n" +
		"1704153600000000,42500,44000,42000,43500,1200,1704239999999999,52000000,120,600,26000000,0\n"
	if err := os.WriteFile(bkIn, []byte(bkBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if rc := run([]string{"import", "--format=binance-kline", "--input=" + bkIn, "--output=" + bkOut, "--symbol=BTCUSDT", "--market=CRYPTO_SPOT"}); rc != 0 {
		t.Fatalf("import binance-kline exit=%d", rc)
	}
	if s, _, err := LoadStreamJSONL(bkOut); err != nil || s.Len() != 2 {
		t.Fatalf("LoadStreamJSONL(bkOut) len=%d err=%v", s.Len(), err)
	}

	bfIn := filepath.Join(dir, "binance_funding.csv")
	bfOut := filepath.Join(dir, "binance_funding.jsonl")
	bfBody := "calc_time,funding_interval_hours,last_funding_rate\n1704067200000,8,0.0001\n1704096000000000,8,-0.0002\n"
	if err := os.WriteFile(bfIn, []byte(bfBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if rc := run([]string{"import", "--format=binance-funding", "--input=" + bfIn, "--output=" + bfOut, "--symbol=BTCUSDT", "--market=CRYPTO_PERP"}); rc != 0 {
		t.Fatalf("import binance-funding exit=%d", rc)
	}
	if s, _, err := LoadStreamJSONL(bfOut); err != nil || s.Len() != 2 {
		t.Fatalf("LoadStreamJSONL(bfOut) len=%d err=%v", s.Len(), err)
	}
}

func TestWave1CCourtBetaAuditReportHTMLAndCompare(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	streamPath := buildWave1CETFStreamFile(t, dir)
	reportHTML := filepath.Join(dir, "court_tearsheet.html")
	receiptOut := filepath.Join(dir, "receipt.json")

	if rc := run([]string{
		"court",
		"--strategy=etf_equal_weight",
		"--market=KRX_ETF",
		"--track=beta_audit",
		"--liquidity-policy=auto",
		"--benchmark=069500",
		"--stream=" + streamPath,
		"--receipt-out=" + receiptOut,
		"--report-html=" + reportHTML,
	}); rc != 0 {
		t.Fatalf("court beta_audit with --report-html exit=%d, want 0", rc)
	}
	htmlRaw, err := os.ReadFile(reportHTML)
	if err != nil {
		t.Fatal(err)
	}
	html := string(htmlRaw)
	if strings.Contains(html, "http://") || strings.Contains(html, "https://") {
		t.Fatal("court --report-html must be offline with zero external links")
	}
	if !strings.Contains(html, "AUDIT_PASS") || !strings.Contains(html, "<svg") {
		t.Fatalf("court --report-html missing expected audit status or SVG")
	}

	if rc := run([]string{
		"court",
		"--strategy=etf_equal_weight",
		"--market=KRX_ETF",
		"--track=beta_audit",
		"--unlock-holdout",
		"--stream=" + streamPath,
	}); rc != 2 {
		t.Fatalf("beta_audit with --unlock-holdout exit=%d, want 2", rc)
	}

	compareHTML := filepath.Join(dir, "compare.html")
	if rc := run([]string{
		"compare",
		"--strategies=etf_equal_weight,etf_tsmom_12_1",
		"--market=KRX_ETF",
		"--stream=" + streamPath,
		"--benchmark=069500",
		"--report-html=" + compareHTML,
	}); rc != 0 {
		t.Fatalf("compare exit=%d, want 0", rc)
	}
	compRaw, err := os.ReadFile(compareHTML)
	if err != nil {
		t.Fatal(err)
	}
	compHTML := string(compRaw)
	if !strings.Contains(compHTML, "etf_equal_weight") || !strings.Contains(compHTML, "etf_tsmom_12_1") || !strings.Contains(compHTML, "<svg") {
		t.Fatalf("compare HTML missing strategy rows or SVG")
	}
}

func importBinanceSpotDays(t *testing.T, dir, symbol string, dailyGain int) []byte {
	t.Helper()
	bkIn := filepath.Join(dir, symbol+".csv")
	bkOut := filepath.Join(dir, symbol+".jsonl")
	var lines []string
	dayStartMs := int64(1704067200000)
	for i := 0; i < 26; i++ {
		openMs := dayStartMs + int64(i)*86400_000
		closeMs := openMs + 86399_999
		px := 40000 + i*dailyGain
		lines = append(lines, fmt.Sprintf("%d,%d,%d,%d,%d,1000,%d,44000000,100,500,22000000,0",
			openMs, px, px+500, px-200, px+200, closeMs))
	}
	if err := os.WriteFile(bkIn, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if rc := run([]string{
		"import", "--format=binance-kline", "--input=" + bkIn, "--output=" + bkOut,
		"--symbol=" + symbol, "--market=CRYPTO_SPOT",
	}); rc != 0 {
		t.Fatalf("import binance-kline CRYPTO_SPOT exit=%d", rc)
	}
	facts, err := os.ReadFile(bkOut)
	if err != nil {
		t.Fatal(err)
	}
	return facts
}

func TestWave1CBinanceKlineCryptoSpotRoundTripIntoCourtBetaAudit(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	stream := filepath.Join(dir, "crypto_spot.jsonl")
	receiptOut := filepath.Join(dir, "crypto_receipt.json")
	facts := importBinanceSpotDays(t, dir, "BTCUSDT", 300)
	facts = append(facts, importBinanceSpotDays(t, dir, "ETHUSDT", 100)...)
	if err := os.WriteFile(stream, facts, 0o600); err != nil {
		t.Fatal(err)
	}
	if rc := run([]string{
		"court",
		"--strategy=residual_mom",
		"--market=CRYPTO_SPOT",
		"--track=beta_audit",
		"--benchmark=BTCUSDT",
		"--stream=" + stream,
		"--receipt-out=" + receiptOut,
	}); rc != 0 {
		t.Fatalf("court CRYPTO_SPOT beta_audit exit=%d, want 0", rc)
	}
	recRaw, err := os.ReadFile(receiptOut)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(recRaw), `"cost_market": "CRYPTO_SPOT"`) || !strings.Contains(string(recRaw), `"status": "AUDIT_PASS"`) {
		t.Fatalf("expected CRYPTO_SPOT and AUDIT_PASS in receipt, got %s", string(recRaw))
	}
}
