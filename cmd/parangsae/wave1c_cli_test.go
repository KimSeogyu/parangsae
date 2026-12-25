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
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func buildWave1CETFManifest(t *testing.T, dir string) string {
	t.Helper()
	symbols := multiAssetETFUniverse.symbols()
	cal, _ := spec.CalendarByName("KRX")
	interner := spec.NewMutableInternerFrom(nil)
	var facts []timeline.Fact
	d := timeline.MakeDate(2023, time.January, 2)
	sessions := 0
	for sessions < 280 {
		if cal.IsTradingDay(d) {
			evUs, avUs := int64(d.KSTMarketOpenMicros()), int64(d.KSTMarketCloseMicros())
			ts := timeline.Timestamps{SourceEvent: evUs, SourceAvailable: avUs, LocalReceived: avUs}
			for idx, sym := range symbols {
				px := int64(10_000 + sessions*20 + idx*100)
				if sym == "130680" {
					px = int64(10_000 - sessions*5)
				}
				id := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketETF, NativeSymbol: sym}
				key := interner.Intern(id, spec.BoardETF)
				pOpen, _ := fixed.Int128FromInt(px)
				pHigh, _ := fixed.Int128FromInt(px + 50)
				pLow, _ := fixed.Int128FromInt(px - 50)
				pClose, _ := fixed.Int128FromInt(px)
				vol, _ := fixed.Int128FromInt(100_000)
				facts = append(facts, timeline.NewBarFact(ts, key, timeline.BarPayload{
					Symbol: sym, Date: d, Open: pOpen, High: pHigh, Low: pLow,
					Close: pClose, PrevClose: pClose, Volume: vol, Flags: timeline.FactFlagBarVerifiedRaw,
				}))
			}
			sessions++
		}
		d = d.AddDays(1)
	}
	return wp5WriteParquetManifest(t, dir, "dev", spec.AssetKRXEquity, "1d", "", "", interner, facts)
}

func TestWave1CImportAllFormatsRoundTrip(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	csvIn := filepath.Join(dir, "us.csv")
	csvOutDir := filepath.Join(dir, "us_ds")
	csvBody := "date,open,high,low,close,volume\n2024-01-02,100,102,99,101,50000\n2024-01-03,101,103,100,102,60000\n"
	if err := os.WriteFile(csvIn, []byte(csvBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if rc := run([]string{"import", "--source=csv", "--asset-class=US_EQUITY", "--venue=US", "--market-type=equity", "--board=US", "--input=" + csvIn, "--out-dir=" + csvOutDir, "--symbol=SPY"}); rc != 0 {
		t.Fatalf("import csv exit=%d", rc)
	}
	if facts, _ := wp5ReadManifestFacts(t, filepath.Join(csvOutDir, "manifest.json")); len(facts) != 2 {
		t.Fatalf("us_ds len=%d, want 2", len(facts))
	}

	yIn := filepath.Join(dir, "yahoo.csv")
	yOutDir := filepath.Join(dir, "yahoo_ds")
	yBody := "Date,Open,High,Low,Close,Adj Close,Volume\n2024-01-02,100,102,99,101,95,50000\n2024-01-03,null,null,null,null,null,null\n2024-01-04,101,104,100,103,97,70000\n"
	if err := os.WriteFile(yIn, []byte(yBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if rc := run([]string{"import", "--source=yahoo-csv", "--asset-class=US_EQUITY", "--venue=US", "--market-type=equity", "--board=US", "--input=" + yIn, "--out-dir=" + yOutDir, "--symbol=AAPL"}); rc != 0 {
		t.Fatalf("import yahoo-csv exit=%d", rc)
	}
	if facts, _ := wp5ReadManifestFacts(t, filepath.Join(yOutDir, "manifest.json")); len(facts) != 2 {
		t.Fatalf("yahoo_ds len=%d, want 2", len(facts))
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"chart":{"result":[{"timestamp":[1704207600,1704294000],"indicators":{"quote":[{"open":[470,472],"high":[475,476],"low":[469,471],"close":[474,475],"volume":[100000,120000]}]}}],"error":null}}`)
	}))
	defer srv.Close()
	yfOutDir := filepath.Join(dir, "yahoo_fetch_ds")
	if rc := run([]string{"import", "--source=yahoo-fetch", "--asset-class=US_EQUITY", "--venue=US", "--market-type=equity", "--board=US", "--out-dir=" + yfOutDir, "--symbol=SPY", "--from=2024-01-01", "--to=2024-01-10", "--yahoo-base-url=" + srv.URL}); rc != 0 {
		t.Fatalf("import yahoo-fetch exit=%d", rc)
	}
	if facts, _ := wp5ReadManifestFacts(t, filepath.Join(yfOutDir, "manifest.json")); len(facts) != 2 {
		t.Fatalf("yahoo_fetch_ds len=%d, want 2", len(facts))
	}

	bkIn := filepath.Join(dir, "binance_kline.csv")
	bkOutDir := filepath.Join(dir, "binance_kline_ds")
	bkBody := "1704067200000,42000,43000,41500,42500,1000,1704153599999,42500000,100,500,21250000,0\n" +
		"1704153600000000,42500,44000,42000,43500,1200,1704239999999999,52000000,120,600,26000000,0\n"
	if err := os.WriteFile(bkIn, []byte(bkBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if rc := run([]string{"import", "--source=binance-kline", "--asset-class=CRYPTO_SPOT_PERP", "--venue=BINANCE", "--market-type=spot", "--board=SPOT", "--input=" + bkIn, "--out-dir=" + bkOutDir, "--symbol=BTCUSDT"}); rc != 0 {
		t.Fatalf("import binance-kline exit=%d", rc)
	}
	if facts, _ := wp5ReadManifestFacts(t, filepath.Join(bkOutDir, "manifest.json")); len(facts) != 2 {
		t.Fatalf("binance_kline_ds len=%d, want 2", len(facts))
	}

	bfIn := filepath.Join(dir, "binance_funding.csv")
	bfOutDir := filepath.Join(dir, "binance_funding_ds")
	bfBody := "calc_time,funding_interval_hours,last_funding_rate\n1704067200000,8,0.0001\n1704096000000000,8,-0.0002\n"
	if err := os.WriteFile(bfIn, []byte(bfBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if rc := run([]string{"import", "--source=binance-funding", "--asset-class=CRYPTO_SPOT_PERP", "--venue=BINANCE", "--market-type=perp", "--board=PERP", "--input=" + bfIn, "--out-dir=" + bfOutDir, "--symbol=BTCUSDT"}); rc != 0 {
		t.Fatalf("import binance-funding exit=%d", rc)
	}
	if facts, _ := wp5ReadManifestFacts(t, filepath.Join(bfOutDir, "manifest.json")); len(facts) != 2 {
		t.Fatalf("binance_funding_ds len=%d, want 2", len(facts))
	}
}

func TestWave1CCourtBetaAuditReportHTMLAndCompare(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	manifestPath := buildWave1CETFManifest(t, filepath.Join(dir, "etf_ds"))
	reportHTML := filepath.Join(dir, "court_tearsheet.html")
	receiptOut := filepath.Join(dir, "receipt.json")

	if rc := run([]string{
		"court",
		"--strategy=etf_equal_weight",
		"--asset-class=KRX_EQUITY",
		"--track=beta_audit",
		"--liquidity-policy=auto",
		"--benchmark=KRX:etf:069500",
		"--dev-manifest=" + manifestPath,
		"--initial-capital=KRW:100000000",
		"--reporting-currency=KRW",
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
		"--asset-class=KRX_EQUITY",
		"--track=beta_audit",
		"--unlock-holdout",
		"--dev-manifest=" + manifestPath,
		"--initial-capital=KRW:100000000",
		"--reporting-currency=KRW",
	}); rc != 2 {
		t.Fatalf("beta_audit with --unlock-holdout exit=%d, want 2", rc)
	}

	compareHTML := filepath.Join(dir, "compare.html")
	if rc := run([]string{
		"compare",
		"--strategies=etf_equal_weight,etf_tsmom_12_1",
		"--asset-class=KRX_EQUITY",
		"--dev-manifest=" + manifestPath,
		"--initial-capital=KRW:100000000",
		"--reporting-currency=KRW",
		"--benchmark=KRX:etf:069500",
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

func writeCrypto1hKlineCSV(t *testing.T, dir, name string, basePx int64, hours int) string {
	t.Helper()
	p := filepath.Join(dir, name+".csv")
	var lines []string
	startMs := int64(1704067200000)
	for i := 0; i < hours; i++ {
		openMs := startMs + int64(i)*3600_000
		closeMs := openMs + 3599_999
		lines = append(lines, fmt.Sprintf("%d,%d,%d,%d,%d,1000,%d,44000000,100,500,22000000,0",
			openMs, basePx, basePx+50, basePx-50, basePx, closeMs))
	}
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func writeCryptoFundingCSV(t *testing.T, dir, sym string, hours int) string {
	t.Helper()
	p := filepath.Join(dir, sym+"_funding.csv")
	lines := []string{"calc_time,funding_interval_hours,last_funding_rate"}
	startMs := int64(1704067200000)
	for i := 0; i < hours; i++ {
		rate := "0.0002"
		if i == hours-1 {
			rate = "-0.0002"
		}
		lines = append(lines, fmt.Sprintf("%d,1,%s", startMs+int64(i)*3600_000, rate))
	}
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestWave1CBinanceKlineCryptoSpotRoundTripIntoCourtBetaAudit(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	spotCSV := writeCrypto1hKlineCSV(t, dir, "BTCUSDT_spot", 50_000, 24)
	perpCSV := writeCrypto1hKlineCSV(t, dir, "BTCUSDT_perp", 50_000, 24)
	indexCSV := writeCrypto1hKlineCSV(t, dir, "BTCUSDT_index", 50_000, 24)
	fundCSV := writeCryptoFundingCSV(t, dir, "BTCUSDT", 24)
	dsDir := filepath.Join(dir, "crypto_spot_ds")
	receiptOut := filepath.Join(dir, "crypto_receipt.json")
	for _, imp := range [][]string{
		{"import", "--source=binance-kline", "--asset-class=CRYPTO_SPOT_PERP", "--venue=BINANCE", "--market-type=spot", "--board=SPOT", "--input=" + spotCSV, "--out-dir=" + dsDir, "--symbol=BTCUSDT", "--interval=1h"},
		{"import", "--source=binance-mark-index", "--asset-class=CRYPTO_SPOT_PERP", "--venue=BINANCE", "--market-type=perp", "--board=PERP", "--input=" + perpCSV, "--index-input=" + indexCSV, "--out-dir=" + dsDir, "--symbol=BTCUSDT", "--interval=1h"},
		{"import", "--source=binance-funding", "--asset-class=CRYPTO_SPOT_PERP", "--venue=BINANCE", "--market-type=perp", "--board=PERP", "--input=" + fundCSV, "--out-dir=" + dsDir, "--symbol=BTCUSDT"},
	} {
		if rc := run(imp); rc != 0 {
			t.Fatalf("import %v exit=%d", imp, rc)
		}
	}
	if rc := run([]string{
		"court",
		"--strategy=crypto_funding_carry",
		"--asset-class=CRYPTO_SPOT_PERP",
		"--track=beta_audit",
		"--benchmark=BINANCE:spot:BTCUSDT",
		"--dev-manifest=" + filepath.Join(dsDir, "manifest.json"),
		"--initial-capital=BINANCE:spot:USDT:100000",
		"--initial-capital=BINANCE:perp:USDT:100000",
		"--realm-map=BINANCE:spot:BTCUSDT=BINANCE:spot",
		"--realm-map=BINANCE:perp:BTCUSDT=BINANCE:perp",
		"--reporting-currency=USDT",
		"--eval-return-interval=1h",
		"--receipt-out=" + receiptOut,
	}); rc != 0 {
		t.Fatalf("court CRYPTO_SPOT beta_audit exit=%d, want 0", rc)
	}
	recRaw, err := os.ReadFile(receiptOut)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(recRaw), `"asset_class": "CRYPTO_SPOT_PERP"`) || !strings.Contains(string(recRaw), `"verdict_status": "AUDIT_PASS"`) {
		t.Fatalf("expected CRYPTO_SPOT_PERP and AUDIT_PASS in receipt, got %s", string(recRaw))
	}
}
