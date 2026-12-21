package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"parangsae/internal/court"
	"parangsae/internal/engine"
	"parangsae/internal/event/rights"
	"parangsae/internal/event/tender"
	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/forward"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
	"parangsae/internal/pit"
	"parangsae/internal/secrets"
	"parangsae/internal/timeline"
)

func TestRunDispatchRejectsUnknownSubcommand(t *testing.T) {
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

func TestRunLiveRejectsModeLiveFailClosed(t *testing.T) {
	rc := run([]string{
		"live",
		"--mode=live",
		"--confirm-live",
		"--max-order-krw=5000000",
		"--max-daily-loss-krw=500000",
		"--allow-unverified",
	})
	if rc != 2 {
		t.Fatalf("expected ModeLive to fail closed with exit code 2, got %d", rc)
	}
}

func TestBuildCredReportRedactsSecretsAndWarnsOnWideMode(t *testing.T) {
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
	if len(report.KISPaper) != 3 || !report.KISPaper[0].Present || report.KISPaper[1].Present || report.KISPaper[2].Present {
		t.Fatalf("unexpected KISPaper status: %+v", report.KISPaper)
	}
	if len(report.KISLive) != 3 || report.KISLive[0].Present || report.KISLive[1].Present || report.KISLive[2].Present {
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

func mkCLIBarFact(seq uint64, dt timeline.Date, sym string, mkt instrument.Market, o, h, l, c, prev int64) timeline.Fact {
	po, _ := fixed.PriceFromInt(o)
	ph, _ := fixed.PriceFromInt(h)
	pl, _ := fixed.PriceFromInt(l)
	pc, _ := fixed.PriceFromInt(c)
	pp, _ := fixed.PriceFromInt(prev)
	vol, _ := fixed.QtyFromInt(100_000)
	ts := timeline.Timestamps{
		Event:     timeline.NewEventTs(dt.KSTMarketCloseMicros()),
		Available: timeline.NewAvailableTs(dt.KSTMarketCloseMicros()),
	}
	return timeline.Fact{
		TS: ts, Seq: seq, Symbol: sym, Kind: timeline.FactBar,
		Payload: pit.MarketBar{
			Date: dt, Symbol: sym, Market: mkt,
			RawOpen: po, RawHigh: ph, RawLow: pl, RawClose: pc, PrevClose: pp, AdjClose: pc,
			Volume: vol, VerifiedRaw: true,
		},
	}
}

func snapshotRunResult(t *testing.T, res *engine.RunResult) []byte {
	t.Helper()
	type snap struct {
		CashTicks int64
		Decisions []engine.DecisionRecord
		Fills     []ledger.FillEvent
		Curve     []engine.EquityPoint
		Rejected  []engine.RejectedOrder
	}
	b, err := json.Marshal(snap{
		CashTicks: res.FinalLedger.Cash.Ticks(),
		Decisions: res.Decisions,
		Fills:     res.Fills,
		Curve:     res.EquityCurve,
		Rejected:  res.RejectedOrders,
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestBuiltInStrategiesMultiSymbol20IterationDeterminism(t *testing.T) {
	type symSpec struct {
		code string
		mkt  instrument.Market
	}
	syms := []symSpec{
		{code: "005930", mkt: instrument.MarketKRXKOSPI},
		{code: "000660", mkt: instrument.MarketKRXKOSPI},
		{code: "035420", mkt: instrument.MarketKRXKOSPI},
		{code: "247540", mkt: instrument.MarketKRXKOSDAQ},
		{code: "086520", mkt: instrument.MarketKRXKOSDAQ},
		{code: "068270", mkt: instrument.MarketKRXKOSPI},
		{code: "091990", mkt: instrument.MarketKRXKOSDAQ},
	}
	mktBySym := make(map[string]instrument.Market, len(syms))
	for _, s := range syms {
		mktBySym[s.code] = s.mkt
	}

	var dates []timeline.Date
	cur := timeline.MakeDate(2024, time.May, 2)
	for len(dates) < 10 {
		if instrument.IsKRXTradingDay(cur) {
			dates = append(dates, cur)
		}
		cur = cur.AddDays(1)
	}

	var tenderFacts []timeline.Fact
	var rightsFacts []timeline.Fact
	seqT := uint64(1)
	seqR := uint64(1)
	for dayIdx, dt := range dates {
		px := int64(10_000)
		if dayIdx >= 3 {
			px = 11_500
		}
		for _, s := range syms {
			tenderFacts = append(tenderFacts, mkCLIBarFact(seqT, dt, s.code, s.mkt, px, px, px, px, 10_000))
			seqT++
			rightsFacts = append(rightsFacts, mkCLIBarFact(seqR, dt, s.code, s.mkt, px, px, px, px, 10_000))
			seqR++
		}
		if dayIdx == 0 {
			ts := timeline.Timestamps{
				Event:     timeline.NewEventTs(dt.KSTMarketCloseMicros()),
				Available: timeline.NewAvailableTs(dt.KSTMarketCloseMicros()),
			}
			offerPx, _ := fixed.PriceFromInt(12_500)
			for idx, s := range syms {
				rceptT := fmt.Sprintf("TENDER-MULTI-%02d", idx)
				tenderFacts = append(tenderFacts, timeline.Fact{
					TS: ts, Seq: seqT, Symbol: s.code, Kind: timeline.FactDisclosure,
					Payload: pit.DisclosureRecord{
						RceptNo: rceptT, StockCode: s.code, EventTs: ts.Event, AvailableTs: ts.Available,
						Payload: tender.OfferDoc{
							RceptNo:    rceptT,
							RceptDate:  dt,
							StockCode:  s.code,
							IsCash:     true,
							OfferPrice: offerPx,
							Condition:  tender.ConditionUnconditionalFull,
							StartDate:  dt,
							EndDate:    dates[8],
						},
					},
				})
				seqT++

				rceptR := fmt.Sprintf("RIGHTS-MULTI-%02d", idx)
				rightsFacts = append(rightsFacts, timeline.Fact{
					TS: ts, Seq: seqR, Symbol: s.code, Kind: timeline.FactDisclosure,
					Payload: pit.DisclosureRecord{
						RceptNo: rceptR, StockCode: s.code, EventTs: ts.Event, AvailableTs: ts.Available,
						Payload: rights.RightsOfferingDoc{
							RceptNo:      rceptR,
							RceptDate:    dt,
							StockCode:    s.code,
							Method:       rights.MethodShareholderAllotment,
							ExRightsDate: dt,
						},
					},
				})
				seqR++
			}
		}
	}

	tenderStream, err := timeline.NewStream(tenderFacts)
	if err != nil {
		t.Fatal(err)
	}
	rightsStream, err := timeline.NewStream(rightsFacts)
	if err != nil {
		t.Fatal(err)
	}

	initCash, _ := fixed.CashFromInt(50_000_000)
	cfg := engine.RunConfig{
		Mode:            execution.ModeBacktest,
		InitialCash:     initCash,
		Costs:           instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
		IdleCashRateBps: fixed.NewBps(300),
		FillDelayBars:   1,
		HoldoutStart:    timeline.MakeDate(2025, time.January, 1),
	}

	checkDeterminism := func(label string, stream *timeline.Stream, factory func() engine.Strategy) {
		t.Helper()
		var baseline []byte
		for iter := 0; iter < 20; iter++ {
			res, err := engine.Run(stream, factory(), cfg)
			if err != nil {
				t.Fatalf("%s iter %d failed: %v", label, iter, err)
			}
			if len(res.RejectedOrders) != 0 {
				t.Fatalf("%s iter %d had unexpected rejected orders (cash oversubscription): %+v", label, iter, res.RejectedOrders)
			}
			if len(res.Fills) != 2*len(syms) {
				t.Fatalf("%s iter %d expected %d fills, got %d", label, iter, 2*len(syms), len(res.Fills))
			}
			if len(res.FinalLedger.Positions) != 0 {
				t.Fatalf("%s iter %d left open positions: %+v", label, iter, res.FinalLedger.Positions)
			}
			for _, dec := range res.Decisions {
				for _, ord := range dec.Orders {
					if wantMkt := mktBySym[ord.Symbol]; ord.Market != wantMkt {
						t.Fatalf("%s iter %d symbol %s order market=%v want %v", label, iter, ord.Symbol, ord.Market, wantMkt)
					}
				}
			}
			curSnap := snapshotRunResult(t, res)
			if iter == 0 {
				baseline = curSnap
			} else if !bytes.Equal(baseline, curSnap) {
				t.Fatalf("%s iter %d diverged from iteration 0", label, iter)
			}
		}
	}

	checkDeterminism("tenderExchangeStrat", tenderStream, func() engine.Strategy {
		return &tenderExchangeStrat{minDiscountBps: 100}
	})
	checkDeterminism("rightsExchangeStrat", rightsStream, func() engine.Strategy {
		return &rightsExchangeStrat{}
	})
}

func TestBuiltInStrategiesLimitLockRejectionRecovery(t *testing.T) {
	initCash, _ := fixed.CashFromInt(20_000_000)
	cfg := engine.RunConfig{
		Mode:            execution.ModeBacktest,
		InitialCash:     initCash,
		Costs:           instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
		IdleCashRateBps: fixed.NewBps(300),
		FillDelayBars:   1,
		HoldoutStart:    timeline.MakeDate(2025, time.January, 1),
	}

	t.Run("tender_recovers_from_entry_limit_up_and_exit_limit_down", func(t *testing.T) {
		var dates []timeline.Date
		cur := timeline.MakeDate(2024, time.June, 3)
		for len(dates) < 10 {
			if instrument.IsKRXTradingDay(cur) {
				dates = append(dates, cur)
			}
			cur = cur.AddDays(1)
		}

		var facts []timeline.Fact
		seq := uint64(1)
		bars := []struct {
			px   int64
			prev int64
		}{
			{10_000, 10_000},
			{13_000, 10_000},
			{13_000, 13_000},
			{15_000, 13_000},
			{18_000, 15_000},
			{18_000, 18_000},
			{12_600, 18_000},
			{14_000, 12_600},
			{14_000, 14_000},
			{14_000, 14_000},
		}
		for i, b := range bars {
			facts = append(facts, mkCLIBarFact(seq, dates[i], "247540", instrument.MarketKRXKOSDAQ, b.px, b.px, b.px, b.px, b.prev))
			seq++
		}
		ts0 := timeline.Timestamps{
			Event:     timeline.NewEventTs(dates[0].KSTMarketCloseMicros()),
			Available: timeline.NewAvailableTs(dates[0].KSTMarketCloseMicros()),
		}
		offerPx, _ := fixed.PriceFromInt(20_000)
		facts = append(facts, timeline.Fact{
			TS: ts0, Seq: seq, Symbol: "247540", Kind: timeline.FactDisclosure,
			Payload: pit.DisclosureRecord{
				RceptNo: "TENDER-LOCK-1", StockCode: "247540", EventTs: ts0.Event, AvailableTs: ts0.Available,
				Payload: tender.OfferDoc{
					RceptNo:    "TENDER-LOCK-1",
					RceptDate:  dates[0],
					StockCode:  "247540",
					IsCash:     true,
					OfferPrice: offerPx,
					Condition:  tender.ConditionUnconditionalFull,
					StartDate:  dates[0],
					EndDate:    dates[8],
				},
			},
		})
		stream, err := timeline.NewStream(facts)
		if err != nil {
			t.Fatal(err)
		}
		res, err := engine.Run(stream, &tenderExchangeStrat{minDiscountBps: 100}, cfg)
		if err != nil {
			t.Fatal(err)
		}
		sawLimitUp := false
		sawLimitDown := false
		for _, r := range res.RejectedOrders {
			if r.Reason == "limit_up_lock" {
				sawLimitUp = true
			}
			if r.Reason == "limit_down_lock" {
				sawLimitDown = true
			}
		}
		if !sawLimitUp || !sawLimitDown {
			t.Fatalf("expected both limit_up_lock and limit_down_lock rejections, got %+v", res.RejectedOrders)
		}
		if len(res.Fills) != 2 {
			t.Fatalf("expected 2 fills (retried entry + retried exit), got %d: %+v", len(res.Fills), res.Fills)
		}
		if len(res.FinalLedger.Positions) != 0 {
			t.Fatalf("expected 0 zombie positions after limit-down exit retry, got %+v", res.FinalLedger.Positions)
		}
	})

	t.Run("rights_rejected_buy_does_not_blacklist_and_exit_limit_down_recovers", func(t *testing.T) {
		var dates []timeline.Date
		cur := timeline.MakeDate(2024, time.July, 1)
		for len(dates) < 13 {
			if instrument.IsKRXTradingDay(cur) {
				dates = append(dates, cur)
			}
			cur = cur.AddDays(1)
		}

		var facts []timeline.Fact
		seq := uint64(1)
		bars := []struct {
			px   int64
			prev int64
		}{
			{10_000, 10_000},
			{13_000, 10_000},
			{13_000, 13_000},
			{13_000, 13_000},
			{13_000, 13_000},
			{14_000, 13_000},
			{15_000, 14_000},
			{15_000, 15_000},
			{15_000, 15_000},
			{15_000, 15_000},
			{10_500, 15_000},
			{12_000, 10_500},
			{12_000, 12_000},
		}
		for i, b := range bars {
			facts = append(facts, mkCLIBarFact(seq, dates[i], "005930", instrument.MarketKRXKOSPI, b.px, b.px, b.px, b.px, b.prev))
			seq++
		}
		mkRights := func(d timeline.Date, rcept string) {
			ts := timeline.Timestamps{
				Event:     timeline.NewEventTs(d.KSTMarketCloseMicros()),
				Available: timeline.NewAvailableTs(d.KSTMarketCloseMicros()),
			}
			facts = append(facts, timeline.Fact{
				TS: ts, Seq: seq, Symbol: "005930", Kind: timeline.FactDisclosure,
				Payload: pit.DisclosureRecord{
					RceptNo: rcept, StockCode: "005930", EventTs: ts.Event, AvailableTs: ts.Available,
					Payload: rights.RightsOfferingDoc{
						RceptNo:      rcept,
						RceptDate:    d,
						StockCode:    "005930",
						Method:       rights.MethodShareholderAllotment,
						ExRightsDate: d,
					},
				},
			})
			seq++
		}
		mkRights(dates[0], "RIGHTS-REJECTED-1")
		mkRights(dates[4], "RIGHTS-SUCCESS-2")

		stream, err := timeline.NewStream(facts)
		if err != nil {
			t.Fatal(err)
		}
		res, err := engine.Run(stream, &rightsExchangeStrat{}, cfg)
		if err != nil {
			t.Fatal(err)
		}
		sawLimitUp := false
		sawLimitDown := false
		for _, r := range res.RejectedOrders {
			if r.Reason == "limit_up_lock" {
				sawLimitUp = true
			}
			if r.Reason == "limit_down_lock" {
				sawLimitDown = true
			}
		}
		if !sawLimitUp || !sawLimitDown {
			t.Fatalf("expected both limit_up_lock and limit_down_lock rejections, got %+v", res.RejectedOrders)
		}
		if len(res.Fills) != 2 {
			t.Fatalf("expected 2 fills on second rights event after first rejected buy, got %d", len(res.Fills))
		}
		if len(res.FinalLedger.Positions) != 0 {
			t.Fatalf("expected 0 zombie positions after limit-down exit retry, got %+v", res.FinalLedger.Positions)
		}
	})
}

func buildCLITenderRows(startYear, numCycles int) []streamInputRow {
	var rows []streamInputRow
	cur := timeline.MakeDate(startYear, time.March, 4)
	cyclePrices := []int64{10_000, 10_000, 10_000, 11_800, 11_800, 11_800, 11_800}
	var dates []timeline.Date
	for len(dates) < numCycles*len(cyclePrices) {
		if instrument.IsKRXTradingDay(cur) {
			dates = append(dates, cur)
		}
		cur = cur.AddDays(1)
	}
	for c := 0; c < numCycles; c++ {
		sym := fmt.Sprintf("0059%02d", c+10)
		startIdx := c * len(cyclePrices)
		startDt := dates[startIdx]
		endDt := instrument.AddKRXTradingDays(startDt, 6)
		for k, px := range cyclePrices {
			d := dates[startIdx+k]
			prev := px
			if k > 0 {
				prev = cyclePrices[k-1]
			}
			rows = append(rows, streamInputRow{
				Date:         d.ISO(),
				Symbol:       sym,
				Kind:         "bar",
				RawOpenWon:   px,
				RawHighWon:   px,
				RawLowWon:    px,
				RawCloseWon:  px,
				PrevCloseWon: prev,
				AdjCloseWon:  px,
				Volume:       50_000,
				VerifiedRaw:  true,
			})
			if k == 0 {
				rows = append(rows, streamInputRow{
					Date:       d.ISO(),
					Symbol:     sym,
					Kind:       "tender",
					RceptNo:    fmt.Sprintf("CLI-TENDER-%d-%02d", startYear, c),
					ReportName: "공개매수신고서",
					PlainText: fmt.Sprintf("현금 매수가격 12,500원 응모주식수 전부를 매수 %04d.%02d.%02d ~ %04d.%02d.%02d",
						startDt.Year(), int(startDt.Month()), startDt.Day(),
						endDt.Year(), int(endDt.Month()), endDt.Day()),
				})
			}
		}
	}
	return rows
}

func TestRunCourtCLISingleShotUnlockHoldout(t *testing.T) {
	dir := t.TempDir()
	preregPath := filepath.Join(dir, "prereg.md")
	devPath := filepath.Join(dir, "dev_stream.json")
	holdPath := filepath.Join(dir, "holdout_stream.json")
	trialLogPath := filepath.Join(dir, "trials.jsonl")
	devReceiptPath := filepath.Join(dir, "dev_receipt.json")
	holdReceiptPath := filepath.Join(dir, "holdout_receipt.json")

	if err := os.WriteFile(preregPath, []byte("# Frozen Tender Preregistration v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	devBytes, err := json.Marshal(buildCLITenderRows(2024, 5))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(devPath, devBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	holdBytes, err := json.Marshal(buildCLITenderRows(2025, 3))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(holdPath, holdBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	if rc := run([]string{
		"court",
		"--strategy=tender",
		"--hypothesis=H_CLI_TENDER",
		"--prereg=" + preregPath,
		"--stream=" + devPath,
		"--unlock-holdout",
		"--trial-log=" + trialLogPath,
	}); rc != 2 {
		t.Fatalf("expected exit 2 when --unlock-holdout lacks --holdout-stream, got %d", rc)
	}

	if rc := run([]string{
		"court",
		"--strategy=tender",
		"--hypothesis=H_CLI_TENDER",
		"--prereg=" + preregPath,
		"--stream=" + devPath,
		"--trial-log=" + trialLogPath,
		"--receipt-out=" + devReceiptPath,
	}); rc != 1 {
		t.Fatalf("expected dev-only court run to exit 1 (holdout sealed), got %d", rc)
	}
	trials1, err := forward.ReadTrials(trialLogPath)
	if err != nil || len(trials1) != 1 || trials1[0].TrialSeq != 1 || trials1[0].HoldoutUnlocked {
		t.Fatalf("expected exactly 1 dev trial record (M=1), got %+v err=%v", trials1, err)
	}

	if rc := run([]string{
		"court",
		"--strategy=tender",
		"--hypothesis=H_CLI_TENDER",
		"--prereg=" + preregPath,
		"--stream=" + devPath,
		"--holdout-stream=" + holdPath,
		"--unlock-holdout",
		"--trial-log=" + trialLogPath,
		"--receipt-out=" + holdReceiptPath,
	}); rc != 0 {
		t.Fatalf("expected single-shot holdout unlock to exit 0 (PROVEN_VALID), got %d", rc)
	}
	trials2, err := forward.ReadTrials(trialLogPath)
	if err != nil || len(trials2) != 2 || trials2[1].TrialSeq != 2 || !trials2[1].HoldoutUnlocked {
		t.Fatalf("expected M to increment by 1 to 2 with HoldoutUnlocked=true, got %+v err=%v", trials2, err)
	}

	receiptRaw, err := os.ReadFile(holdReceiptPath)
	if err != nil {
		t.Fatal(err)
	}
	var receipt court.Verdict
	if err := json.Unmarshal(receiptRaw, &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.Status != court.StatusProvenValid || receipt.StrategyName != "kr_tender_exchange_v1" || receipt.CumulativeTrialsM != 2 || receipt.Holdout == nil || !receipt.Holdout.Evaluated {
		t.Fatalf("unexpected holdout receipt: %+v", receipt)
	}

	if rc := run([]string{
		"court",
		"--strategy=tender",
		"--hypothesis=H_CLI_TENDER",
		"--prereg=" + preregPath,
		"--stream=" + devPath,
		"--holdout-stream=" + holdPath,
		"--unlock-holdout",
		"--trial-log=" + trialLogPath,
	}); rc != 1 {
		t.Fatalf("expected second --unlock-holdout CLI call to fail with exit 1, got %d", rc)
	}
	trials3, err := forward.ReadTrials(trialLogPath)
	if err != nil || len(trials3) != 2 {
		t.Fatalf("rejected second holdout attempt must not append a 3rd trial: %+v err=%v", trials3, err)
	}
}
