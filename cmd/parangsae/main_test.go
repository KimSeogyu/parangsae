package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/event/codec"
	"github.com/KimSeogyu/parangsae/internal/event/tender"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/secrets"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/storage/parquet"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/internal/venue/kis"
)

func TestRunDispatchRejectsUnknownSubcommand(t *testing.T) {
	t.Parallel()
	if rc := run(nil); rc != 2 {
		t.Fatalf("empty args: got %d want 2", rc)
	}
	if rc := run([]string{"unknown"}); rc != 2 {
		t.Fatalf("unknown cmd: got %d want 2", rc)
	}
	if rc := run([]string{"help"}); rc != 0 {
		t.Fatalf("help cmd: got %d want 0", rc)
	}
}

func TestRunLiveStubReturnsExitTwo(t *testing.T) {
	t.Parallel()
	if rc := run([]string{"live"}); rc != 2 {
		t.Fatalf("expected live stub execution to exit 2, got %d", rc)
	}
	if rc := run([]string{"live", "--help"}); rc != 0 {
		t.Fatalf("expected live --help to exit 0, got %d", rc)
	}
}

func TestBuildCredReportRedactsSecretsAndWarnsOnWideMode(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	widePath := filepath.Join(dir, "wide.env")
	strictPath := filepath.Join(dir, "secrets.env")
	if err := os.WriteFile(widePath, []byte("KIS_LIVE_APP_KEY=wide-ignored-secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(widePath, 0o644); err != nil {
		t.Fatal(err)
	}
	content := strings.Join([]string{
		"DART_API_KEY=dart-super-secret",
		"KIS_PAPER_APP_KEY=kis-paper-secret",
	}, "\n")
	if err := os.WriteFile(strictPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(strictPath, 0o600); err != nil {
		t.Fatal(err)
	}
	store := secrets.LoadFrom([]string{widePath, strictPath}, func(string) string { return "" })
	report := buildCredReport(store)

	if len(report.LoadedFiles) != 1 || report.LoadedFiles[0] != strictPath {
		t.Fatalf("unexpected LoadedFiles: %v", report.LoadedFiles)
	}
	if len(report.PermissionWarnings) != 1 || !strings.Contains(report.PermissionWarnings[0], "0644") {
		t.Fatalf("unexpected PermissionWarnings: %v", report.PermissionWarnings)
	}
	if len(report.OpenDART) != 1 || !report.OpenDART[0].Present || report.OpenDART[0].MatchedName != "DART_API_KEY" {
		t.Fatalf("unexpected OpenDART status: %+v", report.OpenDART)
	}
	if len(report.KISPaper) != 4 || !report.KISPaper[0].Present || report.KISPaper[1].Present || report.KISPaper[2].Present || report.KISPaper[3].Present {
		t.Fatalf("unexpected KISPaper status: %+v", report.KISPaper)
	}
	if len(report.KISLive) != 4 || report.KISLive[0].Present || report.KISLive[1].Present || report.KISLive[2].Present || report.KISLive[3].Present {
		t.Fatalf("unexpected KISLive status (0644 file must not load): %+v", report.KISLive)
	}

	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	encoded := string(raw)
	if strings.Contains(encoded, "dart-super-secret") || strings.Contains(encoded, "kis-paper-secret") || strings.Contains(encoded, "wide-ignored-secret") {
		t.Fatalf("cred report leaked secret value: %s", encoded)
	}
}

func TestReconcileSymbolTimelineThreeTiersAndDelist(t *testing.T) {
	t.Parallel()
	d1 := timeline.MakeDate(2022, time.May, 2)
	d2 := timeline.MakeDate(2022, time.May, 3)
	d3 := timeline.MakeDate(2022, time.May, 4)

	t.Run("tier2_krx_raw_csv_korean_and_english_headers_and_tick_grid", func(t *testing.T) {
		dir := t.TempDir()
		korCSV := filepath.Join(dir, "247540.csv")
		korData := strings.Join([]string{
			"일자,시가,고가,저가,종가,거래량",
			`"2022/05/03","120,200","120,400","120,100","120,300","55,000"`,
			`"2022/05/02","120,100","120,200","120,000","120,100","40,000"`,
		}, "\n")
		if err := os.WriteFile(korCSV, []byte(korData), 0o600); err != nil {
			t.Fatal(err)
		}
		kosdaqBars, err := LoadKRXRawCSV(krxCSVRequest{path: korCSV, symbol: "247540", board: spec.BoardKOSDAQ, fromDate: d1, toDate: d3})
		if err != nil {
			t.Fatal(err)
		}
		if len(kosdaqBars) != 2 || !isBarVerifiedRaw(kosdaqBars[0]) || !isBarVerifiedRaw(kosdaqBars[1]) {
			t.Fatalf("expected 120,100 KRW pre-2023 KOSDAQ bars to be VerifiedRaw=true, got %+v", kosdaqBars)
		}
		kospiBars, err := LoadKRXRawCSV(krxCSVRequest{path: korCSV, symbol: "247540", board: spec.BoardKOSPI, fromDate: d1, toDate: d3})
		if err != nil {
			t.Fatal(err)
		}
		if isBarVerifiedRaw(kospiBars[0]) || isBarVerifiedRaw(kospiBars[1]) {
			t.Fatalf("expected 120,100 KRW pre-2023 under KOSPI 500-KRW tick grid to have VerifiedRaw=false, got %+v", kospiBars)
		}

		engCSV := filepath.Join(dir, "005930.csv")
		engData := strings.Join([]string{
			"date,open,high,low,close,volume",
			"2022-05-02,67000,67500,66800,67300,120000",
			"2022-05-03,67400,67800,67100,67500,115000",
		}, "\n")
		if err := os.WriteFile(engCSV, []byte(engData), 0o600); err != nil {
			t.Fatal(err)
		}
		engBars, err := LoadKRXRawCSV(krxCSVRequest{path: engCSV, symbol: "005930", board: spec.BoardKOSPI, fromDate: d1, toDate: d3})
		if err != nil {
			t.Fatal(err)
		}
		if len(engBars) != 2 || !isBarVerifiedRaw(engBars[0]) || !isBarVerifiedRaw(engBars[1]) {
			t.Fatalf("expected English header KRX CSV bars to be VerifiedRaw=true, got %+v", engBars)
		}
		if engBars[1].PrevClose.Cmp(engBars[0].Close) != 0 {
			t.Fatalf("expected PrevClose=%v want %v", engBars[1].PrevClose, engBars[0].Close)
		}
	})

	t.Run("tier3_fchart_reverse_split_reconstruction_honesty_gate", func(t *testing.T) {
		mkFChartBar := func(d timeline.Date, won int64) timeline.BarPayload {
			px := wp5Price(t, won)
			return timeline.BarPayload{
				Date: d, Symbol: "005930", Open: px, High: px, Low: px, Close: px, Volume: wp5Qty(t, 10_000),
			}
		}
		fcBars := []timeline.BarPayload{
			mkFChartBar(d1, 10_000),
			mkFChartBar(d2, 10_000),
			mkFChartBar(d3, 10_200),
		}
		splits := []opendart.CorpActionEvent{
			{
				RceptNo:       "20220415000001",
				RceptDate:     timeline.MakeDate(2022, time.April, 15),
				CorpCode:      "00126380",
				StockCode:     "005930",
				Kind:          opendart.ActionSplit,
				EffectiveDate: d3,
				Num:           50,
				Den:           1,
			},
		}

		barsOK, recsOK, err := ReconcileSymbolTimeline(reconcileRequest{symbol: "005930", board: spec.BoardKOSPI, fromDate: d1, toDate: d3, fchartBars: fcBars, fchartCollectedOn: d3, dartActions: splits})
		if err != nil {
			t.Fatal(err)
		}
		want500k := wp5Price(t, 500_000)
		want10200 := wp5Price(t, 10_200)
		if len(barsOK) != 3 || barsOK[0].Close.Cmp(want500k) != 0 || barsOK[1].Close.Cmp(want500k) != 0 || barsOK[2].Close.Cmp(want10200) != 0 {
			t.Fatalf("unexpected Tier 3 reconstructed prices: %+v", barsOK)
		}
		for _, b := range barsOK {
			if isBarVerifiedRaw(b) {
				t.Fatalf("expected Tier 3 fchart VerifiedRaw=false, got true on: %+v", b)
			}
		}
		if len(recsOK) != 1 || recsOK[0].Payload.Kind != timeline.CorpActionSplit {
			t.Fatalf("expected 1 SPLIT reconciled action, got %+v", recsOK)
		}

		distorted := []timeline.BarPayload{
			mkFChartBar(d1, 10_003),
			mkFChartBar(d2, 10_000),
			mkFChartBar(d3, 10_200),
		}
		barsOffGrid, _, err := ReconcileSymbolTimeline(reconcileRequest{symbol: "005930", board: spec.BoardKOSPI, fromDate: d1, toDate: d3, fchartBars: distorted, fchartCollectedOn: d3, dartActions: splits})
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range barsOffGrid {
			if isBarVerifiedRaw(b) {
				t.Fatalf("expected 100%% VerifiedRaw=false when any reconstructed bar misses tick grid: %+v", b)
			}
		}
	})
}

func buildCLITenderFacts(t *testing.T, interner spec.MutableInterner, startYear, numCycles int) []timeline.Fact {
	t.Helper()
	cal, err := spec.CalendarByName("KRX")
	if err != nil {
		t.Fatal(err)
	}
	cur := timeline.MakeDate(startYear, time.March, 4)
	cyclePrices := []int64{10_000, 10_000, 10_000, 11_800, 11_800, 11_800, 11_800}
	var dates []timeline.Date
	for len(dates) < numCycles*len(cyclePrices) {
		if cal.IsTradingDay(cur) {
			dates = append(dates, cur)
		}
		cur = cur.AddDays(1)
	}
	vol := wp5Qty(t, 50_000)
	var facts []timeline.Fact
	var seq uint64
	for c := 0; c < numCycles; c++ {
		sym := fmt.Sprintf("00%02d10", c+10)
		key := interner.Intern(spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: sym}, spec.BoardKOSPI)
		startIdx := c * len(cyclePrices)
		startDt := dates[startIdx]
		endDt := cal.AddTradingDays(startDt, 6)
		for k, px := range cyclePrices {
			d := dates[startIdx+k]
			prev := px
			if k > 0 {
				prev = cyclePrices[k-1]
			}
			pCur := wp5Price(t, px)
			pPrev := wp5Price(t, prev)
			closeUs := cal.SessionCloseMicros(d)
			seq++
			facts = append(facts, timeline.NewBarFact(
				timeline.Timestamps{SourceEvent: closeUs, SourceAvailable: closeUs, LocalReceived: closeUs, IngestSeq: seq},
				key,
				timeline.BarPayload{
					Date: d, Symbol: sym, Open: pCur, High: pCur, Low: pCur, Close: pCur, PrevClose: pPrev, Volume: vol, Flags: timeline.FactFlagBarVerifiedRaw,
				},
			))
			if k == 0 {
				parsed, err := codec.ParseDisclosure(event.DisclosureInput{
					RceptNo:    fmt.Sprintf("%s%06d", d.Compact(), c+1),
					RceptDt:    d.Compact(),
					StockCode:  sym,
					ReportName: "공개매수신고서",
					PlainText: fmt.Sprintf("현금 공개매수가격 12,500원 공개매수예정수량 50,000주 응모주식수 전부를 매수 공개매수기간 %s ~ %s",
						startDt.ISO(), endDt.ISO()),
				})
				if err != nil {
					t.Fatal(err)
				}
				seq++
				df, err := codec.ToDisclosureFact(parsed, key, cal, seq)
				if err != nil {
					t.Fatal(err)
				}
				facts = append(facts, df)
			}
		}
	}
	return facts
}

func buildCLITenderManifest(t *testing.T, dir, split, hStart, hEnd string, startYear, numCycles int) string {
	t.Helper()
	interner := spec.NewMutableInternerFrom(nil)
	facts := buildCLITenderFacts(t, interner, startYear, numCycles)
	return wp5WriteParquetManifest(t, dir, split, spec.AssetKRXEquity, "1d", hStart, hEnd, interner, facts)
}

func TestRunCourtCLISingleShotUnlockHoldout(t *testing.T) {
	t.Parallel()
	dir := courtTestRepo(t, "github.com/KimSeogyu/parangsae")
	preregPath := filepath.Join(dir, "research", "prereg", "prereg.md")
	devManifest := buildCLITenderManifest(t, filepath.Join(dir, "dev_ds"), "dev", "", "", 2024, 5)
	holdManifest := buildCLITenderManifest(t, filepath.Join(dir, "hold_ds"), "holdout", "2025-01-01", "2025-12-31", 2025, 3)
	trialLogPath := filepath.Join(dir, "research", "prereg", "trials.jsonl")
	devReceiptPath := filepath.Join(dir, "dev_receipt.json")
	holdReceiptPath := filepath.Join(dir, "holdout_receipt.json")

	if err := os.WriteFile(preregPath, []byte("# Frozen Tender Preregistration v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	signer, kr := wp6TestKeyringAndSigner(t)
	env := courtEnv{checkpoint: wp6ZeroCheckpoint(), keyring: kr, signer: signer}

	if rc := runCourtCLIWithEnv([]string{
		"--strategy=tender",
		"--asset-class=KRX_EQUITY",
		"--hypothesis=H_CLI_TENDER",
		"--prereg=" + preregPath,
		"--dev-manifest=" + devManifest,
		"--initial-capital=KRW:100000000",
		"--reporting-currency=KRW",
		"--unlock-holdout",
	}, env); rc != 2 {
		t.Fatalf("expected exit 2 when --unlock-holdout lacks --holdout-manifest, got %d", rc)
	}

	if rc := runCourtCLIWithEnv([]string{
		"--strategy=tender",
		"--asset-class=KRX_EQUITY",
		"--hypothesis=H_CLI_TENDER",
		"--prereg=" + preregPath,
		"--dev-manifest=" + devManifest,
		"--initial-capital=KRW:100000000",
		"--reporting-currency=KRW",
		"--receipt-out=" + devReceiptPath,
	}, env); rc != 3 {
		t.Fatalf("expected dev-only court run to exit 3 (DEV_PASS, holdout sealed), got %d", rc)
	}
	tlog1, err := forward.ReadTrialLog(trialLogPath)
	if err != nil || len(tlog1.TrialsV2) != 1 || tlog1.TrialsV2[0].TrialSeq != 1 || tlog1.TrialsV2[0].HoldoutUnlocked {
		t.Fatalf("expected exactly 1 dev trial record (M=1), got %+v err=%v", tlog1.TrialsV2, err)
	}

	if rc := runCourtCLIWithEnv([]string{
		"--strategy=tender",
		"--asset-class=KRX_EQUITY",
		"--hypothesis=H_CLI_TENDER",
		"--prereg=" + preregPath,
		"--dev-manifest=" + devManifest,
		"--holdout-manifest=" + holdManifest,
		"--holdout-start=2025-01-01",
		"--holdout-end=2025-12-31",
		"--initial-capital=KRW:100000000",
		"--reporting-currency=KRW",
		"--unlock-holdout",
		"--receipt-out=" + holdReceiptPath,
	}, env); rc != 0 {
		t.Fatalf("expected single-shot holdout unlock to exit 0 (PROVEN_VALID), got %d", rc)
	}
	tlog2, err := forward.ReadTrialLog(trialLogPath)
	if err != nil || len(tlog2.TrialsV2) != 2 || tlog2.TrialsV2[1].TrialSeq != 2 || !tlog2.TrialsV2[1].HoldoutUnlocked {
		t.Fatalf("expected M to increment by 1 to 2 with HoldoutUnlocked=true, got %+v err=%v", tlog2.TrialsV2, err)
	}

	receiptRaw, err := os.ReadFile(holdReceiptPath)
	if err != nil {
		t.Fatal(err)
	}
	var receipt forward.SignedReceiptV2
	if err := json.Unmarshal(receiptRaw, &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.Payload.VerdictStatus != court.StatusProvenValid || receipt.Payload.StrategyID != "kr_tender_exchange_v1" || receipt.Payload.CumulativeTrialsM != 2 || receipt.Payload.HoldoutMetrics == nil {
		t.Fatalf("unexpected holdout receipt: %+v", receipt)
	}

	if rc := runCourtCLIWithEnv([]string{
		"--strategy=tender",
		"--asset-class=KRX_EQUITY",
		"--hypothesis=H_CLI_TENDER",
		"--prereg=" + preregPath,
		"--dev-manifest=" + devManifest,
		"--holdout-manifest=" + holdManifest,
		"--holdout-start=2025-01-01",
		"--holdout-end=2025-12-31",
		"--initial-capital=KRW:100000000",
		"--reporting-currency=KRW",
		"--unlock-holdout",
		"--receipt-out=" + holdReceiptPath,
	}, env); rc != 2 {
		t.Fatalf("expected second --unlock-holdout CLI call to fail with exit 2, got %d", rc)
	}
	tlog3, err := forward.ReadTrialLog(trialLogPath)
	if err != nil || len(tlog3.TrialsV2) != 2 {
		t.Fatalf("rejected second holdout attempt must not append a 3rd trial: %+v err=%v", tlog3.TrialsV2, err)
	}
}

func makeMockZipXML(t *testing.T, xmlContent string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("document.xml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(xmlContent)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func wp8aCaptureStdout(t *testing.T, fn func() int) (int, string) {
	t.Helper()
	orig := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	defer func() { os.Stdout = orig }()
	var buf bytes.Buffer
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(&buf, r)
		close(done)
	}()
	rc := fn()
	_ = w.Close()
	<-done
	_ = r.Close()
	return rc, buf.String()
}

func TestCollectToCourtEndToEndPipelineSurvivorshipAndCacheSafety(t *testing.T) {
	cal, err := spec.CalendarByName("KRX")
	if err != nil {
		t.Fatal(err)
	}
	var dates2022 []timeline.Date
	cur := timeline.MakeDate(2022, time.May, 2)
	for len(dates2022) < 35 {
		if cal.IsTradingDay(cur) {
			dates2022 = append(dates2022, cur)
		}
		cur = cur.AddDays(1)
	}
	from2022 := dates2022[0]
	to2022 := dates2022[len(dates2022)-1]

	var dates2025 []timeline.Date
	cur25 := timeline.MakeDate(2025, time.March, 4)
	for len(dates2025) < 21 {
		if cal.IsTradingDay(cur25) {
			dates2025 = append(dates2025, cur25)
		}
		cur25 = cur25.AddDays(1)
	}
	from2025 := dates2025[0]
	to2025 := dates2025[len(dates2025)-1]

	type mockDoc struct {
		item opendart.ListItem
		xml  string
	}
	mkTenderXML := func(offerWon int64, startDt, endDt timeline.Date) string {
		return fmt.Sprintf("<DOCUMENT><P>현금 공개매수가격 %d원 공개매수예정수량 100,000주 응모주식수 전부를 매수 공개매수기간 %s ~ %s</P></DOCUMENT>",
			offerWon, startDt.ISO(), endDt.ISO())
	}

	docs2022 := []mockDoc{
		{
			item: opendart.ListItem{
				CorpCls: "Y", CorpName: "삼성전자", CorpCode: "00126380", StockCode: "005930",
				ReportNm: "공개매수신고서", RceptNo: fmt.Sprintf("%s000001", dates2022[0].Compact()), RceptDt: dates2022[0].Compact(),
			},
			xml: mkTenderXML(9_500, dates2022[0], dates2022[6]),
		},
		{
			item: opendart.ListItem{
				CorpCls: "Y", CorpName: "삼성전자", CorpCode: "00126380", StockCode: "005930",
				ReportNm: "[기재정정]공개매수신고서", RceptNo: fmt.Sprintf("%s000002", dates2022[0].Compact()), RceptDt: dates2022[0].Compact(),
			},
			xml: mkTenderXML(12_500, dates2022[0], dates2022[6]),
		},
		{
			item: opendart.ListItem{
				CorpCls: "K", CorpName: "에코프로비엠", CorpCode: "01133217", StockCode: "247540",
				ReportNm: "공개매수신고서", RceptNo: fmt.Sprintf("%s000003", dates2022[7].Compact()), RceptDt: dates2022[7].Compact(),
			},
			xml: mkTenderXML(150_000, dates2022[7], dates2022[13]),
		},
		{
			item: opendart.ListItem{
				CorpCls: "Y", CorpName: "NAVER", CorpCode: "00266961", StockCode: "035420",
				ReportNm: "공개매수신고서", RceptNo: fmt.Sprintf("%s000004", dates2022[14].Compact()), RceptDt: dates2022[14].Compact(),
			},
			xml: mkTenderXML(25_000, dates2022[14], dates2022[20]),
		},
		{
			item: opendart.ListItem{
				CorpCls: "E", CorpName: "상폐대상코스닥", CorpCode: "00999999", StockCode: "086520",
				ReportNm: "공개매수신고서", RceptNo: fmt.Sprintf("%s000005", dates2022[21].Compact()), RceptDt: dates2022[21].Compact(),
			},
			xml: mkTenderXML(13_000, dates2022[21], dates2022[28]),
		},
		{
			item: opendart.ListItem{
				CorpCls: "Y", CorpName: "SK하이닉스", CorpCode: "00164779", StockCode: "000660",
				ReportNm: "공개매수신고서", RceptNo: fmt.Sprintf("%s000006", dates2022[28].Compact()), RceptDt: dates2022[28].Compact(),
			},
			xml: mkTenderXML(12_500, dates2022[28], dates2022[34]),
		},
	}

	docs2025 := []mockDoc{
		{
			item: opendart.ListItem{
				CorpCls: "Y", CorpName: "삼성전자", CorpCode: "00126380", StockCode: "005930",
				ReportNm: "공개매수신고서", RceptNo: fmt.Sprintf("%s000011", dates2025[0].Compact()), RceptDt: dates2025[0].Compact(),
			},
			xml: mkTenderXML(12_500, dates2025[0], dates2025[6]),
		},
		{
			item: opendart.ListItem{
				CorpCls: "K", CorpName: "에코프로비엠", CorpCode: "01133217", StockCode: "247540",
				ReportNm: "공개매수신고서", RceptNo: fmt.Sprintf("%s000012", dates2025[7].Compact()), RceptDt: dates2025[7].Compact(),
			},
			xml: mkTenderXML(150_000, dates2025[7], dates2025[13]),
		},
		{
			item: opendart.ListItem{
				CorpCls: "Y", CorpName: "SK하이닉스", CorpCode: "00164779", StockCode: "000660",
				ReportNm: "공개매수신고서", RceptNo: fmt.Sprintf("%s000013", dates2025[14].Compact()), RceptDt: dates2025[14].Compact(),
			},
			xml: mkTenderXML(12_500, dates2025[14], dates2025[20]),
		},
	}

	docZipByRcept := make(map[string][]byte)
	for _, d := range append(append([]mockDoc(nil), docs2022...), docs2025...) {
		docZipByRcept[d.item.RceptNo] = makeMockZipXML(t, d.xml)
	}

	splitEffDate := dates2022[16]
	splitRecordDate := cal.AddTradingDays(splitEffDate, 1)

	kisPriceAt := func(sym string, dt timeline.Date, adj bool) (int64, bool) {
		if sym == "086520" {
			return 0, false
		}
		if dt.Year() == 2025 {
			switch sym {
			case "005930":
				if !dt.Before(dates2025[3]) {
					return 11_800, true
				}
				return 10_000, true
			case "247540":
				if !dt.Before(dates2025[10]) {
					return 138_100, true
				}
				return 120_100, true
			case "000660":
				if !dt.Before(dates2025[17]) {
					return 11_800, true
				}
				return 10_000, true
			}
			return 10_000, true
		}
		switch sym {
		case "005930":
			if !dt.Before(dates2022[3]) {
				return 11_800, true
			}
			return 10_000, true
		case "247540":
			if !dt.Before(dates2022[10]) {
				return 138_100, true
			}
			return 120_100, true
		case "035420":
			if dt.Before(splitEffDate) {
				if adj {
					return 10_000, true
				}
				return 20_000, true
			}
			if !dt.Before(dates2022[17]) {
				return 11_800, true
			}
			return 10_000, true
		case "000660":
			if !dt.Before(dates2022[31]) {
				return 11_800, true
			}
			return 10_000, true
		}
		return 10_000, true
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/list.json":
			bgnDe := r.URL.Query().Get("bgn_de")
			endDe := r.URL.Query().Get("end_de")
			detailTy := r.URL.Query().Get("pblntf_detail_ty")
			if detailTy != "D004" {
				_ = json.NewEncoder(w).Encode(opendart.ListResp{Status: "013", Message: "no data"})
				return
			}
			var list []opendart.ListItem
			for _, d := range append(append([]mockDoc(nil), docs2022...), docs2025...) {
				if d.item.RceptDt >= bgnDe && d.item.RceptDt <= endDe {
					list = append(list, d.item)
				}
			}
			if len(list) == 0 {
				_ = json.NewEncoder(w).Encode(opendart.ListResp{Status: "013", Message: "no data"})
				return
			}
			_ = json.NewEncoder(w).Encode(opendart.ListResp{
				Status: "000", PageNo: 1, PageCount: 100, TotalCount: len(list), TotalPage: 1, List: list,
			})

		case "/api/document.xml":
			rcept := r.URL.Query().Get("rcept_no")
			zb, ok := docZipByRcept[rcept]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/zip")
			_, _ = w.Write(zb)

		case "/api/fricDecsn.json":
			corpCode := r.URL.Query().Get("corp_code")
			bgnDe := r.URL.Query().Get("bgn_de")
			if corpCode == "00266961" && strings.HasPrefix(bgnDe, "2022") {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"status": "000",
					"list": []map[string]string{
						{
							"rcept_no":         fmt.Sprintf("%s000099", dates2022[14].Compact()),
							"rcept_dt":         dates2022[14].Compact(),
							"bfic_tisstk_ostk": "1,000,000",
							"nstk_ostk_cnt":    "1,000,000",
							"nstk_asstd":       splitRecordDate.ISO(),
							"bddd":             dates2022[14].ISO(),
						},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "013", "message": "no data"})

		case "/api/crDecsn.json", "/api/piicDecsn.json":
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "013", "message": "no data"})

		case "/oauth2/tokenP":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "mock-kis-token",
				"expires_in":   3600,
			})

		case "/uapi/domestic-stock/v1/quotations/inquire-price":
			sym := r.URL.Query().Get("FID_INPUT_ISCD")
			mktName := "KOSPI"
			statCode := "51"
			switch sym {
			case "247540":
				mktName = "KOSDAQ"
			case "086520":
				mktName = "KOSDAQ"
				statCode = "58"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"rt_cd": "0",
				"output": map[string]string{
					"rprs_mrkt_kor_name": mktName,
					"iscd_stat_cls_code": statCode,
					"stck_prpr":          "10000",
				},
			})

		case "/uapi/domestic-stock/v1/quotations/inquire-daily-itemchartprice":
			sym := r.URL.Query().Get("FID_INPUT_ISCD")
			d1Str := r.URL.Query().Get("FID_INPUT_DATE_1")
			d2Str := r.URL.Query().Get("FID_INPUT_DATE_2")
			isAdj := r.URL.Query().Get("FID_ORG_ADJ_PRC") == "0"
			qFrom, _ := timeline.ParseDate(d1Str)
			qTo, _ := timeline.ParseDate(d2Str)
			var outRows []map[string]string
			for d := qTo; !d.Before(qFrom); d = d.AddDays(-1) {
				if !cal.IsTradingDay(d) {
					continue
				}
				px, ok := kisPriceAt(sym, d, isAdj)
				if !ok {
					continue
				}
				pxStr := fmt.Sprintf("%d", px)
				outRows = append(outRows, map[string]string{
					"stck_bsop_date": d.Compact(),
					"stck_oprc":      pxStr,
					"stck_hgpr":      pxStr,
					"stck_lwpr":      pxStr,
					"stck_clpr":      pxStr,
					"acml_vol":       "80000",
				})
				if len(outRows) >= 100 {
					break
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"rt_cd":   "0",
				"output2": outRows,
			})

		case "/sise.nhn":
			w.Header().Set("Content-Type", "text/xml")
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><protocol><chartdata symbol="086520"></chartdata></protocol>`))

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	t.Setenv("OPENDART_API_KEY", "test-dart-key")
	t.Setenv("OPENDART_BASE_URL", srv.URL)
	t.Setenv("KIS_LIVE_APP_KEY", "test-kis-key")
	t.Setenv("KIS_LIVE_APP_SECRET", "test-kis-secret")
	t.Setenv("KIS_LIVE_BASE_URL", srv.URL)
	t.Setenv("KIS_PAPER_APP_KEY", "test-kis-key")
	t.Setenv("KIS_PAPER_APP_SECRET", "test-kis-secret")
	t.Setenv("KIS_PAPER_ACCOUNT_NO", "50123456-01")
	t.Setenv("KIS_PAPER_BASE_URL", srv.URL)
	t.Setenv("FCHART_BASE_URL", srv.URL)
	t.Setenv("PARANGSAE_CACHE_DIR", t.TempDir())

	workDir := t.TempDir()
	cacheDir := filepath.Join(workDir, "cache")
	krxRawDir := filepath.Join(workDir, "krx_raw")
	if err := os.MkdirAll(krxRawDir, 0o755); err != nil {
		t.Fatal(err)
	}

	kisCacheGuardPath := filepath.Join(cacheDir, "kis_dual", "086520.json")
	fchartCacheGuardPath := filepath.Join(cacheDir, "fchart", "086520.json")
	sentinelBytes := []byte("[]\n")
	if err := forward.WriteFileAtomic(kisCacheGuardPath, sentinelBytes, 0o600, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := forward.WriteFileAtomic(fchartCacheGuardPath, sentinelBytes, 0o600, 0o755); err != nil {
		t.Fatal(err)
	}
	cEnv := collectEnv{
		store:             secrets.Load(),
		dartBaseURL:       srv.URL,
		kisBaseURL:        srv.URL,
		fchartBaseURL:     srv.URL,
		kisTokenCachePath: filepath.Join(workDir, "kis_tok.json"),
		now:               func() time.Time { return wp5KST(2026, time.January, 10, 12, 0) },
	}
	silentLog := slog.New(slog.NewJSONHandler(io.Discard, nil))

	if err := runCollectWithEnv([]string{
		"--from=" + from2022.Compact(),
		"--to=" + to2022.Compact(),
		"--detail-ty=D004",
		"--symbols=086520:KOSDAQ",
		"--kis",
		"--fchart",
		"--cache-dir=" + cacheDir,
	}, cEnv, silentLog); err != nil {
		t.Fatalf("expected collect with --detail-ty + --symbols to exit nil, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(cacheDir, fmt.Sprintf("dart_d004_%s_%s.json", from2022.Compact(), to2022.Compact()))); err != nil {
		t.Fatalf("expected OpenDART list to be saved even when --symbols is set: %v", err)
	}
	if got, err := os.ReadFile(kisCacheGuardPath); err != nil || !bytes.Equal(got, sentinelBytes) {
		t.Fatalf("kis cache was overwritten on 0-bar response: got=%q err=%v", string(got), err)
	}
	if got, err := os.ReadFile(fchartCacheGuardPath); err != nil || !bytes.Equal(got, sentinelBytes) {
		t.Fatalf("fchart cache was overwritten on 0-bar response: got=%q err=%v", string(got), err)
	}
	_ = os.Remove(kisCacheGuardPath)
	_ = os.Remove(fchartCacheGuardPath)

	gapDir := filepath.Join(workDir, "gap_ds")
	gapArgs := []string{
		"--from=" + from2022.Compact(),
		"--to=" + to2022.Compact(),
		"--detail-ty=D004,B001",
		"--kis",
		"--krx-raw-dir=" + krxRawDir,
		"--cache-dir=" + cacheDir,
		"--out-dir=" + gapDir,
	}
	if guessErr := runCollectWithEnv(gapArgs, cEnv, nil); !errors.Is(guessErr, ErrSymbolMarketNotEstablished) {
		t.Fatalf("expected the KIS status-58 KOSDAQ answer for corp_cls E 086520 not to count as its market, got %v", guessErr)
	}
	marketOnlyMapPath := filepath.Join(workDir, "market_only_map.json")
	if err := os.WriteFile(marketOnlyMapPath, []byte(`{"086520":"KRX_KOSDAQ"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	gapErr := runCollectWithEnv(append(gapArgs, "--market-map="+marketOnlyMapPath), cEnv, nil)
	if !errors.Is(gapErr, ErrSurvivorshipGap) {
		t.Fatalf("expected ErrSurvivorshipGap when delisted 086520 CSV is omitted, got %v", gapErr)
	}

	var csvLines []string
	csvLines = append(csvLines, "일자,시가,고가,저가,종가,거래량")
	for i := 0; i <= 24; i++ {
		d := dates2022[i]
		csvLines = append(csvLines, fmt.Sprintf(`"%s","10,000","10,100","9,900","10,000","60,000"`, d.ISO()))
	}
	delistCSVPath := filepath.Join(krxRawDir, "086520.csv")
	if err := os.WriteFile(delistCSVPath, []byte(strings.Join(csvLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	writeoffMktMapPath := filepath.Join(workDir, "writeoff_market_map.json")
	writeoffMktMapJSON := fmt.Sprintf(`{"086520":{"market":"KRX_KOSDAQ","is_delisted":true,"delist_date":%q,"cash_per_share":"0"}}`,
		dates2022[25].ISO())
	if err := os.WriteFile(writeoffMktMapPath, []byte(writeoffMktMapJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	woDir := filepath.Join(workDir, "wo_ds")
	woManifest := filepath.Join(woDir, "manifest.json")
	if err := runCollectWithEnv([]string{
		"--from=" + from2022.Compact(),
		"--to=" + to2022.Compact(),
		"--detail-ty=D004,B001",
		"--kis",
		"--krx-raw-dir=" + krxRawDir,
		"--market-map=" + writeoffMktMapPath,
		"--cache-dir=" + cacheDir,
		"--out-dir=" + woDir,
		"--manifest-out=" + woManifest,
	}, cEnv, silentLog); err != nil {
		t.Fatalf("expected collect with delisted CSV to succeed, got %v", err)
	}
	_, woMeta := wp5ReadManifestFacts(t, woManifest)
	woFac := parquet.NewFactIteratorFactory()
	defer func() { _ = woFac.Close() }()
	woSrc, _, err := woFac.Open(woManifest, forward.RangeFilter{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = woSrc.Close() }()
	sink := newWP9Telemetry()
	cfg := wp9CourtConfig(t, woMeta.Interner, sink)
	woRes, err := runtime.Run(context.Background(), cfg, woSrc, &tenderExchangeStrat{minDiscountBps: 100})
	if err != nil {
		t.Fatalf("runtime.Run on writeoff dataset failed: %v", err)
	}
	if woRes.RejectedCount != 0 {
		t.Fatalf("expected 0 tick-grid or order rejections across KOSPI + pre-2023 120,100 KRW KOSDAQ + split + delist, got %d (%+v)", woRes.RejectedCount, sink.Rejects)
	}
	if len(woRes.TerminalOpenPositions) != 0 {
		t.Fatalf("expected CorpDelist write-off to leave 0 open positions, got %+v", woRes.TerminalOpenPositions)
	}
	var splitBuyQty, splitSellQty fixed.Int128
	var sawDelistedBuy, sawAmendedSamsungBuy bool
	for _, f := range sink.Fills {
		if f.Symbol == "005930" && f.Side == spec.SideBuy {
			sawAmendedSamsungBuy = true
		}
		if f.Symbol == "035420" && f.Side == spec.SideBuy {
			splitBuyQty, _ = splitBuyQty.Add(f.Qty)
		}
		if f.Symbol == "035420" && f.Side == spec.SideSell {
			splitSellQty, _ = splitSellQty.Add(f.Qty)
		}
		if f.Symbol == "086520" && f.Side == spec.SideBuy {
			sawDelistedBuy = true
		}
	}
	if !sawAmendedSamsungBuy {
		t.Fatal("expected Supersedes-linked amendment on 005930 (9500 -> 12500) to trigger buy fill")
	}
	wantSellQty, _ := splitBuyQty.Add(splitBuyQty)
	if splitBuyQty.Sign() <= 0 || splitSellQty.Cmp(wantSellQty) != 0 {
		t.Fatalf("expected 2:1 CorpSplit on 035420 to double shares (%s -> %s)", fixed.FormatInt128(splitBuyQty), fixed.FormatInt128(splitSellQty))
	}
	if !sawDelistedBuy {
		t.Fatal("expected buy fill on 086520 before CorpDelist write-off")
	}

	mktMapPath := filepath.Join(workDir, "market_map.json")
	mktMapJSON := fmt.Sprintf(`{"086520":{"market":"KRX_KOSDAQ","is_delisted":true,"delist_date":%q,"cash_per_share":"12500"}}`,
		dates2022[25].ISO())
	if err := os.WriteFile(mktMapPath, []byte(mktMapJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	devDir := filepath.Join(workDir, "dev_ds")
	devManifest := filepath.Join(devDir, "manifest.json")
	if err := runCollectWithEnv([]string{
		"--from=" + from2022.Compact(),
		"--to=" + to2022.Compact(),
		"--detail-ty=D004,B001",
		"--kis",
		"--krx-raw-dir=" + krxRawDir,
		"--market-map=" + mktMapPath,
		"--cache-dir=" + cacheDir,
		"--out-dir=" + devDir,
		"--manifest-out=" + devManifest,
	}, cEnv, silentLog); err != nil {
		t.Fatalf("expected collect dev_buyout dataset to succeed, got %v", err)
	}

	holdDir := filepath.Join(workDir, "holdout_ds")
	holdManifest := filepath.Join(holdDir, "manifest.json")
	if err := runCollectWithEnv([]string{
		"--from=" + from2025.Compact(),
		"--to=" + to2025.Compact(),
		"--split=holdout",
		"--holdout-start=2025-01-01",
		"--holdout-end=2025-12-31",
		"--detail-ty=D004",
		"--kis",
		"--cache-dir=" + filepath.Join(workDir, "cache_holdout"),
		"--out-dir=" + holdDir,
		"--manifest-out=" + holdManifest,
	}, cEnv, silentLog); err != nil {
		t.Fatalf("expected collect holdout dataset to succeed, got %v", err)
	}

	preregPath := filepath.Join(courtTestRepo(t, "github.com/KimSeogyu/parangsae"), "research", "prereg", "prereg.md")
	if err := os.WriteFile(preregPath, []byte("# Frozen Wave3 End-to-End Tender Preregistration\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	receiptPath := filepath.Join(workDir, "verdict.json")
	signer, kr := wp6TestKeyringAndSigner(t)
	if rc := runCourtCLIWithEnv([]string{
		"--strategy=tender",
		"--asset-class=KRX_EQUITY",
		"--hypothesis=H_W3_E2E_TENDER",
		"--prereg=" + preregPath,
		"--dev-manifest=" + devManifest,
		"--holdout-manifest=" + holdManifest,
		"--holdout-start=2025-01-01",
		"--holdout-end=2025-12-31",
		"--initial-capital=KRW:100000000",
		"--reporting-currency=KRW",
		"--unlock-holdout",
		"--receipt-out=" + receiptPath,
	}, courtEnv{checkpoint: wp6ZeroCheckpoint(), keyring: kr, signer: signer}); rc != 0 {
		t.Fatalf("expected end-to-end collect -> court pipeline to exit 0 (PROVEN_VALID), got %d", rc)
	}
	receiptBytes, err := os.ReadFile(receiptPath)
	if err != nil {
		t.Fatal(err)
	}
	var receipt forward.SignedReceiptV2
	if err := json.Unmarshal(receiptBytes, &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.Payload.VerdictStatus != court.StatusProvenValid {
		t.Fatalf("expected PROVEN_VALID verdict, got %+v", receipt)
	}
}

func TestCollectSkipsAttachmentAmendmentsAndStatus014Filings(t *testing.T) {
	t.Parallel()
	day := timeline.MakeDate(2024, time.June, 21)
	endDt := timeline.MakeDate(2024, time.July, 22)
	rceptCash := "20240621000001"
	rceptAttach := "20240621000002"
	rcept014 := "20240621000003"
	rceptRightsAttach := "20240621000004"

	realFSSCashXML := `<DOCUMENT><P>
I. 공개매수자에 관한 사항
회사의 연혁 : (2023.03.24) - 현물출자 유상증자로 인한 타법인 주식 취득
II. 공개매수 조건
가. 공개매수가격 : 기명식 보통주식 1주당 12,500원 (현금 지급)
나. 공개매수가격 또는 교환비율의 산정근거
공개매수예정수량 : 500,000주
공개매수기간 2024년 06월 21일부터 - 2024년 07월 22일까지(결제일 : 2024년 07월 24일)
공개매수 응모율에 관계없이 공개매수에 응모한 주식의 전부를 매수할 예정입니다.
</P></DOCUMENT>`

	var docMu sync.Mutex
	var docRequests []string

	cal, _ := spec.CalendarByName("KRX")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/list.json":
			list := []opendart.ListItem{
				{
					CorpCls: "Y", CorpName: "신성통상", CorpCode: "00136271", StockCode: "005390",
					ReportNm: "공개매수신고서", RceptNo: rceptCash, RceptDt: day.Compact(), Rm: "유",
				},
				{
					CorpCls: "Y", CorpName: "신성통상", CorpCode: "00136271", StockCode: "005390",
					ReportNm: "[첨부정정]공개매수신고서", RceptNo: rceptAttach, RceptDt: day.Compact(), Rm: "유",
				},
				{
					CorpCls: "Y", CorpName: "신성통상", CorpCode: "00136271", StockCode: "005390",
					ReportNm: "[기재정정]공개매수신고서", RceptNo: rcept014, RceptDt: day.Compact(), Rm: "유",
				},
				{
					CorpCls: "Y", CorpName: "신성통상", CorpCode: "00136271", StockCode: "005390",
					ReportNm: "[첨부정정]주요사항보고서(유상증자결정)", RceptNo: rceptRightsAttach, RceptDt: day.Compact(), Rm: "유",
				},
			}
			_ = json.NewEncoder(w).Encode(opendart.ListResp{
				Status: "000", PageNo: 1, PageCount: 100, TotalCount: len(list), TotalPage: 1, List: list,
			})
		case "/api/document.xml":
			rc := r.URL.Query().Get("rcept_no")
			docMu.Lock()
			docRequests = append(docRequests, rc)
			docMu.Unlock()
			if rc == rceptCash {
				w.Header().Set("Content-Type", "application/zip")
				_, _ = w.Write(makeMockZipXML(t, realFSSCashXML))
				return
			}
			if rc == rcept014 {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><result><status>014</status><message>파일이 존재하지 않습니다.</message></result>`))
				return
			}
			http.NotFound(w, r)
		case "/api/fricDecsn.json", "/api/crDecsn.json", "/api/piicDecsn.json":
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "013", "message": "no data"})
		case "/oauth2/tokenP":
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "mock-token", "expires_in": 3600})
		case "/uapi/domestic-stock/v1/quotations/inquire-daily-itemchartprice":
			var rows []map[string]string
			for d := endDt; !d.Before(day); d = d.AddDays(-1) {
				if !cal.IsTradingDay(d) {
					continue
				}
				rows = append(rows, map[string]string{
					"stck_bsop_date": d.Compact(),
					"stck_oprc":      "10000",
					"stck_hgpr":      "10100",
					"stck_lwpr":      "9900",
					"stck_clpr":      "10000",
					"acml_vol":       "50000",
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"rt_cd": "0", "output2": rows})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	envFile := filepath.Join(dir, "secrets.env")
	envBody := strings.Join([]string{
		"OPENDART_API_KEY=test-dart-014-key",
		"KIS_LIVE_APP_KEY=test-kis-key",
		"KIS_LIVE_APP_SECRET=test-kis-secret",
	}, "\n") + "\n"
	if err := os.WriteFile(envFile, []byte(envBody), 0o600); err != nil {
		t.Fatal(err)
	}
	store := secrets.LoadFrom([]string{envFile}, func(string) string { return "" })

	var collectLog bytes.Buffer
	collectLogger := slog.New(slog.NewJSONHandler(&collectLog, nil))
	dsDir := filepath.Join(dir, "ds")
	manifestPath := filepath.Join(dsDir, "manifest.json")
	err := runCollectWithEnv([]string{
		"--from=" + day.Compact(),
		"--to=" + endDt.Compact(),
		"--detail-ty=D004",
		"--kis",
		"--fetch-docs",
		"--cache-dir=" + filepath.Join(dir, "cache"),
		"--out-dir=" + dsDir,
		"--manifest-out=" + manifestPath,
	}, collectEnv{
		store:             store,
		dartBaseURL:       srv.URL,
		kisBaseURL:        srv.URL,
		kisTokenCachePath: filepath.Join(dir, "kis_token.json"),
		now:               func() time.Time { return wp5KST(2025, time.January, 10, 12, 0) },
	}, collectLogger)
	if err != nil {
		t.Fatalf("runCollectWithEnv failed when status 014 / [첨부정정] present: %v", err)
	}
	if !strings.Contains(collectLog.String(), "skipping opendart filing without xml document") || !strings.Contains(collectLog.String(), rcept014) {
		t.Fatalf("expected collect log to record skipping status 014 rcept %s, got: %s", rcept014, collectLog.String())
	}

	docMu.Lock()
	for _, reqRcept := range docRequests {
		if reqRcept == rceptAttach || reqRcept == rceptRightsAttach {
			docMu.Unlock()
			t.Fatalf("[첨부정정] filing %s must not request document.xml", reqRcept)
		}
	}
	docMu.Unlock()

	facts, _ := wp5ReadManifestFacts(t, manifestPath)
	sawCashOffer := false
	for _, f := range facts {
		if f.Kind != timeline.FactDisclosure {
			continue
		}
		meta, _ := f.DisclosureMeta()
		if meta.RceptNo == rceptAttach || meta.RceptNo == rcept014 {
			t.Fatalf("skipped filing %s must not appear in dataset", meta.RceptNo)
		}
		if meta.RceptNo == rceptCash {
			rawJSON, _ := f.DisclosureJSON()
			detail, err := codec.DecodeDisclosure(meta, rawJSON)
			if err != nil {
				t.Fatalf("DecodeDisclosure %s: %v", meta.RceptNo, err)
			}
			od, ok := detail.(tender.OfferDoc)
			if !ok || !od.IsCash || od.IsShareSwap || od.Condition != tender.ConditionUnconditionalFull {
				t.Fatalf("unexpected parsed real FSS OfferDoc in dataset: %+v", detail)
			}
			sawCashOffer = true
		}
	}
	if !sawCashOffer {
		t.Fatalf("expected dataset to include valid cash tender disclosure %s", rceptCash)
	}
}

func TestAstraReconcileTier3NeverVerifiedRawDuplicateDatesSplitSynthesisAndTERP(t *testing.T) {
	t.Parallel()
	d1 := timeline.MakeDate(2022, time.May, 2)
	d2 := timeline.MakeDate(2022, time.May, 3)
	d3 := timeline.MakeDate(2022, time.May, 4)
	postWindowSplitDt := timeline.MakeDate(2022, time.August, 1)
	vol := wp5Qty(t, 50_000)

	mkBar := func(dt timeline.Date, won int64) timeline.BarPayload {
		px := wp5Price(t, won)
		return timeline.BarPayload{
			Date: dt, Symbol: "005930", Open: px, High: px, Low: px, Close: px, Volume: vol, Flags: timeline.FactFlagBarVerifiedRaw,
		}
	}

	if _, _, err := ReconcileSymbolTimeline(reconcileRequest{
		symbol: "005930", board: spec.BoardKOSPI, fromDate: d1, toDate: d2,
		kisDualBars: []kis.DualDailyBar{
			{Bar: mkBar(d1, 10_000), AdjClose: mkBar(d1, 10_000).Close},
			{Bar: mkBar(d1, 12_000), AdjClose: mkBar(d1, 12_000).Close},
		},
	}); err == nil {
		t.Fatal("expected conflicting duplicate KIS bar date to fail")
	}
	if _, _, err := ReconcileSymbolTimeline(reconcileRequest{
		symbol: "005930", board: spec.BoardKOSPI, fromDate: d1, toDate: d2,
		krxRawBars: []timeline.BarPayload{mkBar(d1, 10_000), mkBar(d1, 12_000)},
	}); err == nil {
		t.Fatal("expected conflicting duplicate KRX raw bar date to fail")
	}
	if _, _, err := ReconcileSymbolTimeline(reconcileRequest{
		symbol: "005930", board: spec.BoardKOSPI, fromDate: d1, toDate: d2,
		fchartBars: []timeline.BarPayload{mkBar(d1, 10_000), mkBar(d1, 12_000)}, fchartCollectedOn: d2,
	}); err == nil {
		t.Fatal("expected conflicting duplicate fchart bar date to fail")
	}
	dedupBars, _, err := ReconcileSymbolTimeline(reconcileRequest{
		symbol: "005930", board: spec.BoardKOSPI, fromDate: d1, toDate: d2,
		krxRawBars: []timeline.BarPayload{mkBar(d1, 10_000), mkBar(d1, 10_000), mkBar(d2, 10_500)},
	})
	if err != nil || len(dedupBars) != 2 {
		t.Fatalf("expected identical duplicate date to deduplicate cleanly to 2 bars, got len=%d err=%v", len(dedupBars), err)
	}

	px6k := wp5Price(t, 6_000)
	fcActions := []opendart.CorpActionEvent{
		{
			RceptNo:       "20220501000001",
			StockCode:     "005930",
			Kind:          opendart.ActionRightsIssue,
			EffectiveDate: d2,
			Num:           1,
			Den:           1,
			CashPerShare:  px6k,
		},
		{
			RceptNo:       "20220715000001",
			StockCode:     "005930",
			Kind:          opendart.ActionSplit,
			EffectiveDate: postWindowSplitDt,
			Num:           2,
			Den:           1,
		},
	}
	fcBars, fcCorpRecs, err := ReconcileSymbolTimeline(reconcileRequest{
		symbol: "005930", board: spec.BoardKOSPI, fromDate: d1, toDate: d3,
		fchartBars: []timeline.BarPayload{mkBar(d1, 1_137), mkBar(d2, 1_143), mkBar(d3, 1_150)}, fchartCollectedOn: postWindowSplitDt, dartActions: fcActions,
	})
	if err != nil {
		t.Fatal(err)
	}
	wantD1Reconstructed := wp5Price(t, 2_274)
	if len(fcBars) != 3 || fcBars[0].Close.Cmp(wantD1Reconstructed) != 0 {
		t.Fatalf("expected post-toDate 2:1 split reversed on Tier 3 fchart (1137 -> 2274), got %+v", fcBars)
	}
	for _, b := range fcBars {
		if isBarVerifiedRaw(b) {
			t.Fatalf("Tier 3 fchart must never set VerifiedRaw=true, got %+v", b)
		}
	}
	if len(fcCorpRecs) != 0 {
		t.Fatalf("expected Tier 3 fchart to suppress RIGHTS_ENTITLEMENT and post-toDate SPLIT corp_actions, got %+v", fcCorpRecs)
	}

	px8k := wp5Price(t, 8_000)
	terpBars1, _, err := ReconcileSymbolTimeline(reconcileRequest{
		symbol: "005930", board: spec.BoardKOSPI, fromDate: d1, toDate: d2,
		krxRawBars: []timeline.BarPayload{mkBar(d1, 20_000), mkBar(d2, 18_200)},
		dartActions: []opendart.CorpActionEvent{{
			RceptNo:       "20220420000001",
			StockCode:     "005930",
			Kind:          opendart.ActionRightsIssue,
			EffectiveDate: d2,
			Num:           1,
			Den:           1,
			CashPerShare:  px8k,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	wantTerp14k := wp5Price(t, 14_000)
	if terpBars1[1].PrevClose.Cmp(wantTerp14k) != 0 {
		t.Fatalf("expected 1:1 rights TERP PrevClose=14000, got %s", fixed.FormatInt128(terpBars1[1].PrevClose))
	}
	if hyg := spec.CheckKRXBarHygiene(terpBars1[1], spec.BoardKOSPI, true); hyg != spec.HygieneLimitLock {
		t.Fatalf("expected +30%% bar at 18200 over TERP 14000 to trigger HygieneLimitLock, got %v", hyg)
	}

	px10k := wp5Price(t, 10_000)
	terpBars2, _, err := ReconcileSymbolTimeline(reconcileRequest{
		symbol: "005930", board: spec.BoardKOSPI, fromDate: d1, toDate: d2,
		krxRawBars: []timeline.BarPayload{mkBar(d1, 20_000), mkBar(d2, 13_350)},
		dartActions: []opendart.CorpActionEvent{{
			RceptNo:       "20220420000002",
			StockCode:     "005930",
			Kind:          opendart.ActionRightsIssue,
			EffectiveDate: d2,
			Num:           2,
			Den:           1,
			CashPerShare:  px10k,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	wantTerp13350 := wp5Price(t, 13_350)
	if terpBars2[1].PrevClose.Cmp(wantTerp13350) != 0 {
		t.Fatalf("expected 2:1 rights TERP PrevClose=13350, got %s", fixed.FormatInt128(terpBars2[1].PrevClose))
	}
	if hyg := spec.CheckKRXBarHygiene(terpBars2[1], spec.BoardKOSPI, false); hyg != spec.HygieneOK {
		t.Fatalf("expected flat 0%% bar at TERP 13350 to pass HygieneOK on sell, got %v", hyg)
	}

	adj53k := wp5Price(t, 53_000)
	kisParSplitBars, parSplitRecs, err := ReconcileSymbolTimeline(reconcileRequest{
		symbol: "005930", board: spec.BoardKOSPI, fromDate: d1, toDate: d2,
		kisDualBars: []kis.DualDailyBar{
			{Bar: mkBar(d1, 2_650_000), AdjClose: adj53k},
			{Bar: mkBar(d2, 53_000), AdjClose: adj53k},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(parSplitRecs) != 1 || parSplitRecs[0].Payload.Kind != timeline.CorpActionSplit ||
		parSplitRecs[0].Payload.Num != 50 || parSplitRecs[0].Payload.Den != 1 {
		t.Fatalf("expected synthesized 50:1 SPLIT record from KIS dual bars, got %+v", parSplitRecs)
	}
	if kisParSplitBars[1].PrevClose.Cmp(adj53k) != 0 {
		t.Fatalf("expected synthesized 50:1 split PrevClose=53000, got %s", fixed.FormatInt128(kisParSplitBars[1].PrevClose))
	}
}

func TestAstraCollectSurvivorshipPostFilingBarsAliveNoFakeDelistAndBoundaryDelist(t *testing.T) {
	t.Parallel()
	fri := timeline.MakeDate(2024, time.May, 3)
	thu := timeline.MakeDate(2024, time.May, 2)
	endDt := timeline.MakeDate(2024, time.May, 10)
	tenderXML := "<DOCUMENT><P>현금 공개매수가격 12,500원 공개매수예정수량 50,000주 응모주식수 전부를 매수 공개매수기간 2024.05.03 ~ 2024.05.24</P></DOCUMENT>"
	zipBytes := makeMockZipXML(t, tenderXML)

	var filings []opendart.ListItem
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/list.json":
			_ = json.NewEncoder(w).Encode(opendart.ListResp{
				Status: "000", PageNo: 1, PageCount: 100, TotalCount: len(filings), TotalPage: 1, List: filings,
			})
		case "/api/document.xml":
			w.Header().Set("Content-Type", "application/zip")
			_, _ = w.Write(zipBytes)
		case "/api/fricDecsn.json", "/api/crDecsn.json", "/api/piicDecsn.json":
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "013", "message": "no data"})
		case "/oauth2/tokenP":
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-surv", "expires_in": 3600})
		case "/uapi/domestic-stock/v1/quotations/inquire-price":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"rt_cd": "0",
				"output": map[string]string{
					"rprs_mrkt_kor_name": "KOSPI",
					"iscd_stat_cls_code": "51",
					"stck_prpr":          "10000",
				},
			})
		case "/uapi/domestic-stock/v1/quotations/inquire-daily-itemchartprice":
			_ = json.NewEncoder(w).Encode(map[string]any{"rt_cd": "0", "output2": []map[string]string{}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	envFile := filepath.Join(dir, "secrets.env")
	envBody := strings.Join([]string{
		"OPENDART_API_KEY=test-dart-surv",
		"KIS_LIVE_APP_KEY=test-kis-surv",
		"KIS_LIVE_APP_SECRET=test-kis-secret",
	}, "\n") + "\n"
	if err := os.WriteFile(envFile, []byte(envBody), 0o600); err != nil {
		t.Fatal(err)
	}
	store := secrets.LoadFrom([]string{envFile}, func(string) string { return "" })
	cEnv := collectEnv{
		store:             store,
		dartBaseURL:       srv.URL,
		kisBaseURL:        srv.URL,
		kisTokenCachePath: filepath.Join(dir, "tok.json"),
		now:               func() time.Time { return wp5KST(2025, time.January, 10, 12, 0) },
	}
	silentLog := slog.New(slog.NewJSONHandler(io.Discard, nil))

	krxDir := filepath.Join(dir, "krx_fri_only")
	if err := os.MkdirAll(krxDir, 0o755); err != nil {
		t.Fatal(err)
	}
	friCSV := strings.Join([]string{
		"date,open,high,low,close,volume",
		"2024-05-02,10000,10100,9900,10000,50000",
		"2024-05-03,10000,10100,9900,10000,50000",
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(krxDir, "005930.csv"), []byte(friCSV), 0o600); err != nil {
		t.Fatal(err)
	}

	filings = []opendart.ListItem{{
		CorpCls: "Y", CorpName: "삼성전자", CorpCode: "00126380", StockCode: "005930",
		ReportNm: "공개매수신고서", RceptNo: "20240503000001", RceptDt: fri.Compact(),
	}}
	err := runCollectWithEnv([]string{
		"--from=" + thu.Compact(),
		"--to=" + endDt.Compact(),
		"--detail-ty=D004",
		"--kis",
		"--krx-raw-dir=" + krxDir,
		"--cache-dir=" + filepath.Join(dir, "cache1"),
		"--out-dir=" + filepath.Join(dir, "ds1"),
	}, cEnv, silentLog)
	if !errors.Is(err, ErrSurvivorshipGap) {
		t.Fatalf("expected Friday 18:00 KST filing with 0 post-filing bars to fail with ErrSurvivorshipGap, got %v", err)
	}

	krxAliveDir := filepath.Join(dir, "krx_alive")
	if err := os.MkdirAll(krxAliveDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stoppedCSV := strings.Join([]string{
		"date,open,high,low,close,volume",
		"2024-05-02,10000,10100,9900,10000,50000",
		"2024-05-03,10000,10100,9900,10000,50000",
		"2024-05-07,10000,10100,9900,10000,50000",
	}, "\n") + "\n"
	krxStoppedDir := filepath.Join(dir, "krx_stopped")
	if err := os.MkdirAll(krxStoppedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(krxStoppedDir, "005930.csv"), []byte(stoppedCSV), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runCollectWithEnv([]string{
		"--from=" + thu.Compact(),
		"--to=" + endDt.Compact(),
		"--detail-ty=D004",
		"--kis",
		"--krx-raw-dir=" + krxStoppedDir,
		"--cache-dir=" + filepath.Join(dir, "cache_stopped"),
		"--out-dir=" + filepath.Join(dir, "ds_stopped"),
	}, cEnv, silentLog); !errors.Is(err, ErrBarsEndMidWindow) {
		t.Fatalf("expected bars stopping 2024-05-07 in a window through 2024-05-10 to be an error for a covered filing, got %v", err)
	}
	aliveCSV := stoppedCSV + strings.Join([]string{
		"2024-05-08,10000,10100,9900,10000,50000",
		"2024-05-09,10000,10100,9900,10000,50000",
		"2024-05-10,10000,10100,9900,10000,50000",
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(krxAliveDir, "005930.csv"), []byte(aliveCSV), 0o600); err != nil {
		t.Fatal(err)
	}
	aliveDir := filepath.Join(dir, "ds_alive")
	if err := runCollectWithEnv([]string{
		"--from=" + thu.Compact(),
		"--to=" + endDt.Compact(),
		"--detail-ty=D004",
		"--kis",
		"--krx-raw-dir=" + krxAliveDir,
		"--cache-dir=" + filepath.Join(dir, "cache2"),
		"--out-dir=" + aliveDir,
	}, cEnv, silentLog); err != nil {
		t.Fatalf("expected alive status=51 symbol with post-filing bar to succeed, got %v", err)
	}
	aliveFacts, _ := wp5ReadManifestFacts(t, filepath.Join(aliveDir, "manifest.json"))
	if delists := wp5CorpActionFacts(aliveFacts, timeline.CorpActionDelist); len(delists) != 0 {
		t.Fatalf("alive status=51 symbol must never receive fabricated DELIST, got %+v", delists)
	}

	filings = []opendart.ListItem{
		{
			CorpCls: "Y", CorpName: "삼성전자", CorpCode: "00126380", StockCode: "005930",
			ReportNm: "공개매수신고서", RceptNo: "20240502000001", RceptDt: thu.Compact(),
		},
		{
			CorpCls: "Y", CorpName: "삼성전자", CorpCode: "00126380", StockCode: "005930",
			ReportNm: "공개매수신고서", RceptNo: "20240509000001", RceptDt: "20240509",
		},
	}
	err = runCollectWithEnv([]string{
		"--from=" + thu.Compact(),
		"--to=" + endDt.Compact(),
		"--detail-ty=D004",
		"--kis",
		"--krx-raw-dir=" + krxStoppedDir,
		"--cache-dir=" + filepath.Join(dir, "cache_multi"),
		"--out-dir=" + filepath.Join(dir, "ds_multi"),
	}, cEnv, silentLog)
	if !errors.Is(err, ErrSurvivorshipGap) {
		t.Fatalf("expected early covered filing + later uncovered filing to fail with ErrSurvivorshipGap, got %v", err)
	}

	vol := wp5Qty(t, 50_000)
	px10k := wp5Price(t, 10_000)
	bBars, bRecs, err := ReconcileSymbolTimeline(reconcileRequest{
		symbol:   "086520",
		board:    spec.BoardKOSDAQ,
		fromDate: thu,
		toDate:   fri,
		krxRawBars: []timeline.BarPayload{
			{Date: thu, Symbol: "086520", Open: px10k, High: px10k, Low: px10k, Close: px10k, Volume: vol, Flags: timeline.FactFlagBarVerifiedRaw},
			{Date: fri, Symbol: "086520", Open: px10k, High: px10k, Low: px10k, Close: px10k, Volume: vol, Flags: timeline.FactFlagBarVerifiedRaw},
		},
		delist: DelistInfo{IsDelisted: true, DelistDate: fri},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !isBarDelisted(bBars[1]) || isBarVerifiedRaw(bBars[1]) {
		t.Fatalf("expected bar on explicit DelistDate=%s to be marked IsDelisted=true VerifiedRaw=false, got %+v", fri.ISO(), bBars[1])
	}
	if len(bRecs) != 1 || bRecs[0].Date != fri || bRecs[0].Payload.Kind != timeline.CorpActionDelist {
		t.Fatalf("expected DELIST emitted on explicit DelistDate=%s (not shifted past toDate), got %+v", fri.ISO(), bRecs)
	}
}

func TestAstraR203CourtCLIRejectsEmptyScratchTrialLog(t *testing.T) {
	t.Parallel()
	dir := courtTestRepo(t, "github.com/KimSeogyu/parangsae")
	preregPath := filepath.Join(dir, "research", "prereg", "prereg.md")
	devManifest := buildCLITenderManifest(t, filepath.Join(dir, "ds"), "dev", "", "", 2024, 3)
	if err := os.WriteFile(preregPath, []byte("# Frozen Prereg\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, blank := range []string{"", "   "} {
		rc := run([]string{
			"court",
			"--strategy=tender",
			"--asset-class=KRX_EQUITY",
			"--hypothesis=H_UNLOGGED_DEV",
			"--prereg=" + preregPath,
			"--dev-manifest=" + devManifest,
			"--initial-capital=KRW:100000000",
			"--reporting-currency=KRW",
			"--scratch-trial-log=" + blank,
		})
		if rc != 2 {
			t.Fatalf("ASTRA-R2-03: expected --scratch-trial-log=%q to fail with exit code 2, got %d", blank, rc)
		}
	}
	wp6AssertAbsent(t, filepath.Join(filepath.Dir(preregPath), "trials.jsonl"))
}

func TestAstra2ReconcileHaltBeforeParSplitSynthesizesSplit(t *testing.T) {
	t.Parallel()
	d1 := timeline.MakeDate(2024, time.April, 29)
	d2 := timeline.MakeDate(2024, time.April, 30)
	d3 := timeline.MakeDate(2024, time.May, 2)
	p2500k := wp5Price(t, 2_500_000)
	p50k := wp5Price(t, 50_000)
	vol := wp5Qty(t, 1000)

	dual := []kis.DualDailyBar{
		{
			Bar:      timeline.BarPayload{Date: d1, Symbol: "005930", Open: p2500k, High: p2500k, Low: p2500k, Close: p2500k, Volume: vol, Flags: timeline.FactFlagBarVerifiedRaw},
			AdjClose: p50k,
		},
		{
			Bar:      timeline.BarPayload{Date: d2, Symbol: "005930", Close: p2500k, Flags: timeline.FactFlagBarHalted},
			AdjClose: p50k,
		},
		{
			Bar:      timeline.BarPayload{Date: d3, Symbol: "005930", Open: p50k, High: p50k, Low: p50k, Close: p50k, Volume: vol, Flags: timeline.FactFlagBarVerifiedRaw},
			AdjClose: p50k,
		},
	}
	bars, recs, err := ReconcileSymbolTimeline(reconcileRequest{symbol: "005930", board: spec.BoardKOSPI, fromDate: d1, toDate: d3, kisDualBars: dual})
	if err != nil {
		t.Fatal(err)
	}
	var foundSplit bool
	for _, r := range recs {
		if r.Payload.Kind == timeline.CorpActionSplit && r.Payload.Num == 50 && r.Payload.Den == 1 && r.Date == d3 {
			foundSplit = true
		}
	}
	if !foundSplit {
		t.Fatalf("expected synthesized SPLIT 50/1 on %s across trading halt, got %+v", d3.ISO(), recs)
	}
	if bars[2].PrevClose.Cmp(p50k) != 0 {
		t.Fatalf("expected resumed PrevClose=%s, got %s", fixed.FormatInt128(p50k), fixed.FormatInt128(bars[2].PrevClose))
	}
}

func TestAstra2ReconcileSameDayDualSplitsFoldSequentially(t *testing.T) {
	t.Parallel()
	d1 := timeline.MakeDate(2024, time.May, 2)
	d2 := timeline.MakeDate(2024, time.May, 3)
	p100k := wp5Price(t, 100_000)
	p10k := wp5Price(t, 10_000)
	vol := wp5Qty(t, 1000)

	rawBars := []timeline.BarPayload{
		{Date: d1, Symbol: "005930", Open: p100k, High: p100k, Low: p100k, Close: p100k, Volume: vol, Flags: timeline.FactFlagBarVerifiedRaw},
		{Date: d2, Symbol: "005930", Open: p10k, High: p10k, Low: p10k, Close: p10k, Volume: vol, Flags: timeline.FactFlagBarVerifiedRaw},
	}
	actions := []opendart.CorpActionEvent{
		{StockCode: "005930", Kind: opendart.ActionSplit, EffectiveDate: d2, Num: 5, Den: 1, RceptNo: "20240401000001"},
		{StockCode: "005930", Kind: opendart.ActionSplit, EffectiveDate: d2, Num: 2, Den: 1, RceptNo: "20240401000002"},
	}
	bars, _, err := ReconcileSymbolTimeline(reconcileRequest{symbol: "005930", board: spec.BoardKOSPI, fromDate: d1, toDate: d2, krxRawBars: rawBars, dartActions: actions})
	if err != nil {
		t.Fatal(err)
	}
	if bars[1].PrevClose.Cmp(p10k) != 0 {
		t.Fatalf("expected same-day 5:1 + 2:1 splits to yield PrevClose=10,000, got %s", fixed.FormatInt128(bars[1].PrevClose))
	}
}

func TestAstra2CollectHistoricalWindowNoFutureStatus58Delist(t *testing.T) {
	fromD := timeline.MakeDate(2022, time.May, 2)
	toD := timeline.MakeDate(2022, time.May, 10)
	barD := timeline.MakeDate(2022, time.May, 2)
	barD2 := timeline.MakeDate(2022, time.May, 3)

	zipBytes := makeMockZipXML(t, "<DOCUMENT><P>현금 공개매수가격 13,000원 공개매수예정수량 100,000주 응모주식수 전부를 매수 공개매수기간 2022-05-02 ~ 2022-05-20</P></DOCUMENT>")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/list.json":
			_ = json.NewEncoder(w).Encode(opendart.ListResp{
				Status: "000", PageNo: 1, PageCount: 100, TotalCount: 1, TotalPage: 1,
				List: []opendart.ListItem{{
					CorpCls: "K", CorpCode: "00123456", CorpName: "테스트", StockCode: "086520",
					ReportNm: "공개매수신고서", RceptNo: "20220502000001", RceptDt: "20220502",
				}},
			})
		case "/api/document.xml":
			w.Header().Set("Content-Type", "application/zip")
			_, _ = w.Write(zipBytes)
		case "/api/fricDecsn.json", "/api/crDecsn.json", "/api/piicDecsn.json":
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "013", "message": "no data"})
		case "/oauth2/tokenP":
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok", "expires_in": 3600})
		case "/uapi/domestic-stock/v1/quotations/inquire-price":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"rt_cd":  "0",
				"output": map[string]string{"rprs_mrkt_kor_name": "KOSDAQ", "iscd_stat_cls_code": "58", "stck_prpr": "10000"},
			})
		case "/uapi/domestic-stock/v1/quotations/inquire-daily-itemchartprice":
			outRows := []map[string]string{
				{"stck_bsop_date": barD2.Compact(), "stck_oprc": "10000", "stck_hgpr": "10000", "stck_lwpr": "10000", "stck_clpr": "10000", "acml_vol": "1000"},
				{"stck_bsop_date": barD.Compact(), "stck_oprc": "10000", "stck_hgpr": "10000", "stck_lwpr": "10000", "stck_clpr": "10000", "acml_vol": "1000"},
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"rt_cd": "0", "output2": outRows})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	t.Setenv("OPENDART_API_KEY", "test-dart-key")
	t.Setenv("OPENDART_BASE_URL", srv.URL)
	t.Setenv("KIS_LIVE_APP_KEY", "test-kis-key")
	t.Setenv("KIS_LIVE_APP_SECRET", "test-kis-secret")
	t.Setenv("KIS_LIVE_BASE_URL", srv.URL)
	t.Setenv("PARANGSAE_CACHE_DIR", t.TempDir())

	workDir := t.TempDir()
	dsDir := filepath.Join(workDir, "ds")
	manifestPath := filepath.Join(dsDir, "manifest.json")
	args := []string{
		"--from=" + fromD.Compact(),
		"--to=" + toD.Compact(),
		"--detail-ty=D004",
		"--kis",
		"--cache-dir=" + filepath.Join(workDir, "cache"),
		"--out-dir=" + dsDir,
		"--manifest-out=" + manifestPath,
	}
	silentLog := slog.New(slog.NewJSONHandler(io.Discard, nil))
	env := collectEnv{store: secrets.Load(), dartBaseURL: srv.URL, kisBaseURL: srv.URL, kisTokenCachePath: filepath.Join(workDir, "kis_tok.json"), now: func() time.Time { return wp5KST(2025, time.January, 10, 12, 0) }}
	if err := runCollectWithEnv(args, env, silentLog); !errors.Is(err, ErrBarsEndMidWindow) {
		t.Fatalf("expected today's KIS status=58 not to explain bars that stop 2022-05-03 in a 2022 window, got %v", err)
	}
	marketMapPath := filepath.Join(workDir, "delisted_later.json")
	if err := os.WriteFile(marketMapPath, []byte(`{"086520":{"market":"KRX_KOSDAQ","delist_date":"2022-06-30","cash_per_share":"0"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runCollectWithEnv(append(args, "--market-map="+marketMapPath), env, silentLog); err != nil {
		t.Fatal(err)
	}
	facts, _ := wp5ReadManifestFacts(t, manifestPath)
	if delists := wp5CorpActionFacts(facts, timeline.CorpActionDelist); len(delists) != 0 {
		t.Fatalf("historical collect leaked future KIS status=58 as DELIST: %+v", delists)
	}
}
