package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestOSSBarterRS300WinRateSanityViaCourt(t *testing.T) {
	t.Parallel()
	start := timeline.MakeDate(2026, time.January, 2)
	var facts []timeline.Fact
	d := start
	bars := [][2]int64{
		{10_000, 10_000},
		{10_000, 11_000},
		{11_000, 11_000},
		{10_000, 11_000},
		{11_000, 11_000},
		{10_000, 11_000},
		{11_000, 11_000},
		{10_000, 9_500},
		{9_500, 9_500},
	}
	for i, b := range bars {
		if i > 0 {
			d = instrument.AddKRXTradingDays(d, 1)
		}
		av := d.KSTMarketCloseMicros()
		facts = append(facts, timeline.Fact{
			Kind: timeline.FactBar, Symbol: "005930",
			TS: timeline.Timestamps{Event: timeline.NewEventTs(av), Available: timeline.NewAvailableTs(av), Received: timeline.NewReceivedTs(av)},
			Payload: pit.MarketBar{
				Date: d, Symbol: "005930", Market: instrument.MarketKRXKOSPI,
				RawOpen: bbPrice(b[0]), RawHigh: bbPrice(max(b[0], b[1])), RawLow: bbPrice(min(b[0], b[1])), RawClose: bbPrice(b[1]), PrevClose: bbPrice(b[0]),
				Volume: bbQty(100_000), VerifiedRaw: true,
			},
		})
	}
	stream, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	initCash, _ := fixed.CashFromInt(1_000_000)
	costs := instrument.CostSchedule{Explicit: true, Market: instrument.MarketKRXKOSPI, BuyFeeBps: fixed.NewBps(1), SellFeeBps: fixed.NewBps(1), SlippageBps: fixed.NewBps(0)}
	factory := func() engine.Strategy {
		return &funcStrategy{
			name: "barter_300",
			fn: func(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
				dt := ctx.Date()
				for i := 0; i < 8; i++ {
					target := instrument.AddKRXTradingDays(start, i)
					if dt != target {
						continue
					}
					if i%2 == 0 {
						return []execution.OrderRequest{{ClientOrderID: "b" + strconv.Itoa(i), Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: bbQty(10)}}, nil
					}
					return []execution.OrderRequest{{ClientOrderID: "s" + strconv.Itoa(i), Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: bbQty(10), ReduceOnly: true}}, nil
				}
				return nil, nil
			},
		}
	}
	v, err := court.Judge(court.TrialRequest{
		HypothesisID: "oss-barter-300", PreregSHA256: strings.Repeat("a", 64),
		CumulativeTrialsM: 1, Stream: stream, StrategyFactory: factory,
		Config: engine.RunConfig{Mode: execution.ModeBacktest, InitialCash: initCash, Costs: costs, FillDelayBars: 1, HoldoutStart: timeline.MakeDate(2026, time.June, 1)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if v.Appendix.TotalTrades != 4 || v.Appendix.WinningTrades != 3 {
		t.Fatalf("barter #300 expected 3/4 wins, got %d/%d", v.Appendix.WinningTrades, v.Appendix.TotalTrades)
	}
	raw, err := court.MarshalVerdictJSON(v)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"win_rate": 0.75`) {
		t.Fatalf("expected win_rate 0.75 (never inverted loss rate 0.25), got json=%s", string(raw))
	}
}

type funcStrategy struct {
	name string
	fn   func(ctx *engine.CausalContext) ([]execution.OrderRequest, error)
}

func (s *funcStrategy) Name() string { return s.name }
func (s *funcStrategy) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	return s.fn(ctx)
}

func TestOSSOpenDartReader7And11And50AndCP949(t *testing.T) {
	t.Parallel()
	av1 := timeline.NewAvailableTs(timeline.MakeDate(2025, time.March, 1).KSTMarketCloseMicros())
	av2 := timeline.NewAvailableTs(timeline.MakeDate(2025, time.March, 10).KSTMarketCloseMicros())

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/fnlttSinglAcntAll.json" && r.URL.Query().Get("fs_div") == "CFS" {
			_, _ = w.Write([]byte(`{"status":"013","message":"조회된 데이타가 없습니다."}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	dc := opendart.New("testkey", srv.URL)
	recsCFS, err := dc.FetchFinancials(context.Background(), opendart.FinancialsRequest{
		CorpCode:    "00126380",
		Symbol:      "036620",
		BsnsYear:    "2024",
		ReprtCode:   "11011",
		FsDiv:       "CFS",
		RceptNo:     "20250301000001",
		AvailableTs: av1,
	})
	if err != nil || len(recsCFS) != 0 {
		t.Fatalf("OpenDartReader #11/#50 expected empty CFS (no silent OFS fallback), got recs=%+v err=%v", recsCFS, err)
	}

	rows := []opendart.FinancialRow{
		{RceptNo: "20250301000001", ReprtCode: "11011", BsnsYear: "2024", CorpCode: "00126380", SjDiv: "IS", AccountID: "-표준계정코드 미사용-", AccountNm: "매출액", ThstrmAmount: "1,234,567", Currency: "KRW", FsDiv: "OFS"},
		{RceptNo: "20250301000001", ReprtCode: "11011", BsnsYear: "2024", CorpCode: "00126380", SjDiv: "IS", AccountID: "-표준계정코드 미사용-", AccountNm: "영업이익(손실)", ThstrmAmount: "(1,234)", Currency: "KRW", FsDiv: "OFS"},
		{RceptNo: "20250301000001", ReprtCode: "11011", BsnsYear: "2024", CorpCode: "00126380", SjDiv: "IS", AccountID: "-표준계정코드 미사용-", AccountNm: "당기순이익(손실)", ThstrmAmount: "△500", Currency: "KRW", FsDiv: "OFS"},
		{RceptNo: "20250301000001", ReprtCode: "11011", BsnsYear: "2024", CorpCode: "00126380", SjDiv: "BS", AccountID: "ifrs-full_Assets", AccountNm: "자산총계", ThstrmAmount: "-", Currency: "KRW", FsDiv: "OFS"},
	}
	parsed, err := opendart.ParseFinancialRows(opendart.ParseFinancialRowsRequest{
		Symbol:      "036620",
		FsDiv:       "OFS",
		Rows:        rows,
		RceptNo:     "20250301000001",
		AvailableTs: av1,
	})
	if err != nil {
		t.Fatal(err)
	}
	gotMetrics := make(map[string]int64)
	for _, rec := range parsed {
		gotMetrics[rec.Metric] = rec.Value
	}
	if gotMetrics["REVENUE_OFS"] != 1_234_567 || gotMetrics["OP_INCOME_OFS"] != -1_234 || gotMetrics["NET_INCOME_OFS"] != -500 {
		t.Fatalf("unexpected non-standard/signed OpenDART metrics: %+v", gotMetrics)
	}
	if _, hasDash := gotMetrics["TOTAL_ASSETS_OFS"]; hasDash {
		t.Fatalf("expected '-' amount skipped, got %+v", gotMetrics)
	}

	rawDiv, err := opendart.ParseDividendRows(opendart.ParseDividendRowsRequest{
		Symbol:      "005930",
		IsPreferred: false,
		ReprtCode:   "11011",
		Rows: []opendart.DividendRow{
			{RceptNo: "20250301000001", Se: "주당 현금배당금(원)", StockKnd: "보통주", Thstrm: "-", StlmDt: "2024-12-31"},
			{RceptNo: "20250301000001", Se: "주당 현금배당금(원)", StockKnd: "보통주", Thstrm: "1,444", StlmDt: "2024-12-31"},
		},
		RceptNo:     "20250301000001",
		AvailableTs: av1,
	})
	if err != nil || len(rawDiv) != 1 || rawDiv[0].Value != 1_444 {
		t.Fatalf("unexpected alotMatter dividend parse: %+v err=%v", rawDiv, err)
	}

	cp949Sample := append([]byte(`<?xml version="1.0" encoding="euc-kr"?><doc>`), 0xb4, 0xdc, 0xc0, 0xa7, ':', ' ', 0xb9, 0xe9, 0xb8, 0xb8, 0xbf, 0xf8)
	cp949Sample = append(cp949Sample, []byte(`</doc>`)...)
	decoded := opendart.DecodeKoreanXML(cp949Sample)
	if !strings.Contains(decoded, "단위: 백만원") {
		t.Fatalf("CP949 decoding failed: %q", decoded)
	}

	linked, err := opendart.LinkAmendmentChains([]opendart.RawDisclosure{
		{Item: opendart.ListItem{RceptNo: "20250301000010", RceptDt: "20250301", CorpCode: "00126380", StockCode: "005930", ReportNm: "유상증자결정"}, AvailableTs: av1},
		{Item: opendart.ListItem{RceptNo: "20250310000020", RceptDt: "20250310", CorpCode: "00126380", StockCode: "005930", ReportNm: "[기재정정]유상증자결정"}, PlainText: "정정신고서 관련 20250301000010", AvailableTs: av2},
	})
	if err != nil {
		t.Fatal(err)
	}
	if linked[1].Supersedes != "20250301000010" {
		t.Fatalf("expected amendment chain link, got %+v", linked)
	}
	recs := []pit.DisclosureRecord{
		{RceptNo: linked[0].Item.RceptNo, StockCode: "005930", ReportName: linked[0].Item.ReportNm, EventTs: linked[0].EventTs, AvailableTs: av1},
		{RceptNo: linked[1].Item.RceptNo, Supersedes: linked[1].Supersedes, StockCode: "005930", ReportName: linked[1].Item.ReportNm, EventTs: linked[1].EventTs, AvailableTs: av2},
	}
	at1, err := pit.ResolveDisclosuresAt(recs, timeline.NewDecisionTime(av1.Micros()))
	if err != nil || len(at1) != 1 || at1[0].RceptNo != "20250301000010" {
		t.Fatalf("OpenDartReader #7 lookahead leak at av1: %+v err=%v", at1, err)
	}
	at2, err := pit.ResolveDisclosuresAt(recs, timeline.NewDecisionTime(av2.Micros()))
	if err != nil || len(at2) != 1 || at2[0].RceptNo != "20250310000020" {
		t.Fatalf("expected amendment to supersede initial at av2: %+v err=%v", at2, err)
	}
}

func TestOSSKISAdjFlagPolarityAPBKCodesPaginationAndT2Cash(t *testing.T) {
	t.Parallel()
	var rawCalls atomic.Int32
	var adjCalls atomic.Int32
	var tokenCalls atomic.Int32
	var rateLimitedOnce atomic.Bool
	var tokenExpiredOnce atomic.Bool
	var lastOrderBody map[string]string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			n := tokenCalls.Add(1)
			_, _ = w.Write([]byte(`{"access_token":"tok-` + strconv.Itoa(int(n)) + `","expires_in":86400}`))
		case "/uapi/domestic-stock/v1/quotations/inquire-daily-itemchartprice":
			adj := r.URL.Query().Get("FID_ORG_ADJ_PRC")
			switch adj {
			case "1":
				if !rateLimitedOnce.Swap(true) {
					_, _ = w.Write([]byte(`{"rt_cd":"1","msg_cd":"EGW00201","msg1":"초당 거래건수를 초과하였습니다."}`))
					return
				}
				if !tokenExpiredOnce.Swap(true) {
					_, _ = w.Write([]byte(`{"rt_cd":"1","msg_cd":"EGW00123","msg1":"기간이 만료된 token 입니다."}`))
					return
				}
				rawCalls.Add(1)
			case "0":
				adjCalls.Add(1)
			default:
				http.Error(w, "bad adj flag", http.StatusBadRequest)
				return
			}
			endDt, _ := timeline.ParseDate(r.URL.Query().Get("FID_INPUT_DATE_2"))
			type row struct {
				StckBsopDate string `json:"stck_bsop_date"`
				StckOprc     string `json:"stck_oprc"`
				StckHgpr     string `json:"stck_hgpr"`
				StckLwpr     string `json:"stck_lwpr"`
				StckClpr     string `json:"stck_clpr"`
				AcmlVol      string `json:"acml_vol"`
			}
			var out []row
			px := "50000"
			if adj == "0" {
				px = "25000"
			}
			if endDt.Compact() >= "20260401" {
				for i := 0; i < 100; i++ {
					dt := timeline.MakeDate(2026, time.April, 1).AddDays(-i)
					out = append(out, row{StckBsopDate: dt.Compact(), StckOprc: px, StckHgpr: px, StckLwpr: px, StckClpr: px, AcmlVol: "1000"})
				}
			} else {
				for _, day := range []string{endDt.Compact(), "20251220"} {
					out = append(out, row{StckBsopDate: day, StckOprc: px, StckHgpr: px, StckLwpr: px, StckClpr: px, AcmlVol: "1000"})
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"rt_cd": "0", "output2": out})
		case "/uapi/domestic-stock/v1/trading/order-cash":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			lastOrderBody = body
			switch body["ORD_QTY"] {
			case "1":
				_, _ = w.Write([]byte(`{"rt_cd":"0","msg_cd":"APBK0013","msg1":"주문 전송 완료 되었습니다.","output":{"KRX_FWDG_ORD_ORGNO":"00950","ODNO":"000001"}}`))
			case "2":
				_, _ = w.Write([]byte(`{"rt_cd":"1","msg_cd":"APBK0952","msg1":"주문가능금액을 초과 했습니다."}`))
			case "3":
				_, _ = w.Write([]byte(`{"rt_cd":"1","msg_cd":"APBK0656","msg1":"해당종목정보가 없습니다."}`))
			default:
				_, _ = w.Write([]byte(`{"rt_cd":"1","msg_cd":"APBK1744","msg1":"조회기간 초과"}`))
			}
		case "/uapi/domestic-stock/v1/trading/inquire-balance":
			_, _ = w.Write([]byte(`{"rt_cd":"0","output1":[{"pdno":"005930","hldg_qty":"10"}],"output2":[{"dnca_tot_amt":"5000000","prvs_rcdl_excc_amt":"2000000"}]}`))
		case "/uapi/domestic-stock/v1/trading/inquire-daily-ccld":
			if r.URL.Query().Get("CCLD_DVSN") == "02" {
				_, _ = w.Write([]byte(`{"rt_cd":"0","output1":[]}`))
				return
			}
			_, _ = w.Write([]byte(`{"rt_cd":"0","output1":[{"ord_gno_brno":"00950","odno":"000001","pdno":"005930","sll_buy_dvsn_cd":"02","ord_qty":"100","tot_ccld_qty":"40","ccld_qty":"40","ccld_unpr":"50000","rmn_qty":"0","cncl_yn":"Y"}]}`))
		case "/uapi/domestic-stock/v1/trading/order-rvsecncl":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["QTY_ALL_ORD_YN"] != "Y" || body["RVSE_CNCL_DVSN_CD"] != "02" {
				http.Error(w, "bad cancel payload", http.StatusBadRequest)
				return
			}
			if body["ORGN_ODNO"] == "BAD" {
				_, _ = w.Write([]byte(`{"rt_cd":"1","msg_cd":"APBK0656","msg1":"해당종목정보가 없습니다."}`))
				return
			}
			_, _ = w.Write([]byte(`{"rt_cd":"0","msg_cd":"APBK0013","msg1":"취소 완료","output":{"KRX_FWDG_ORD_ORGNO":"00950","ODNO":"000002"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client, err := kis.NewClient(kis.Config{
		Mode: execution.ModePaper, BaseURL: srv.URL,
		AppKey: "ak", AppSecret: "as", AccountNo: "12345678", ProdCode: "01",
	})
	if err != nil {
		t.Fatal(err)
	}

	bars, err := client.FetchDailyDualOHLCV(context.Background(), kis.DualOHLCVRequest{Symbol: "005930", Market: instrument.MarketKRXKOSPI, FromDate: timeline.MakeDate(2025, time.December, 15), ToDate: timeline.MakeDate(2026, time.April, 1)})
	if err != nil {
		t.Fatal(err)
	}
	if rawCalls.Load() < 2 || adjCalls.Load() < 2 || tokenCalls.Load() < 2 {
		t.Fatalf("expected 100-bar pagination + EGW00123 refresh: raw=%d adj=%d tok=%d", rawCalls.Load(), adjCalls.Load(), tokenCalls.Load())
	}
	if len(bars) != 101 || bars[0].Bar.RawClose != bbPrice(50_000) || bars[0].AdjClose != bbPrice(25_000) {
		t.Fatalf("FID_ORG_ADJ_PRC polarity mismatch: len=%d raw=%d adj=%d", len(bars), bars[0].Bar.RawClose.Ticks(), bars[0].AdjClose.Ticks())
	}

	ack, err := client.SubmitOrder(context.Background(), execution.OrderRequest{
		ClientOrderID: "ok-1", Symbol: "005930", Market: instrument.MarketKRXKOSPI,
		Side: ledger.SideBuy, Type: execution.OrderLimit, Qty: bbQty(1), LimitPrice: bbPrice(50_000), Date: timeline.MakeDate(2026, time.April, 1),
	})
	if err != nil || ack.State != execution.StateAcked || lastOrderBody["ORD_DVSN"] != "00" {
		t.Fatalf("APBK0013 must be accepted as StateAcked with ORD_DVSN=00: ack=%+v err=%v body=%+v", ack, err, lastOrderBody)
	}
	for _, tc := range []struct {
		qty  int64
		code string
	}{
		{2, "APBK0952"},
		{3, "APBK0656"},
		{4, "APBK1744"},
	} {
		rep, err := client.SubmitOrder(context.Background(), execution.OrderRequest{
			ClientOrderID: "rej-" + tc.code, Symbol: "005930", Market: instrument.MarketKRXKOSPI,
			Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: bbQty(tc.qty),
		})
		if !errors.Is(err, execution.ErrOrderRejected) || !strings.Contains(rep.RejectReason, tc.code) || lastOrderBody["ORD_DVSN"] != "01" {
			t.Fatalf("expected reject code %s with ORD_DVSN=01, got rep=%+v err=%v body=%+v", tc.code, rep, err, lastOrderBody)
		}
	}

	acct, err := client.FetchAccountState(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if acct.Cash.Ticks() != 5_000_000*fixed.Scale || acct.SettledT2Cash.Ticks() != 2_000_000*fixed.Scale || !acct.HasSettledT2Cash {
		t.Fatalf("expected separate T+2 settled cash (2M) vs total cash (5M), got %+v", acct)
	}

	cRep, err := client.CancelOrder(context.Background(), execution.CancelRequest{
		ClientOrderID: "ok-1", BrokerOrgNo: "00950", BrokerOrderID: "000001", Date: timeline.MakeDate(2026, time.April, 1),
	})
	if err != nil || cRep.State != execution.StateCanceled || cRep.FilledQty != bbQty(40) {
		t.Fatalf("expected reconciled partial-fill cancel (40/100), got %+v err=%v", cRep, err)
	}
	if _, err := client.CancelOrder(context.Background(), execution.CancelRequest{
		ClientOrderID: "bad-1", BrokerOrgNo: "00950", BrokerOrderID: "BAD", Date: timeline.MakeDate(2026, time.April, 1),
	}); !errors.Is(err, execution.ErrCancelDenied) {
		t.Fatalf("expected ErrCancelDenied on APBK0656, got %v", err)
	}

	for _, bad := range []execution.OrderRequest{
		{Symbol: "005930", Type: execution.OrderStop},
		{Symbol: "005930", Type: execution.OrderStopLimit},
		{Symbol: "005930", Type: execution.OrderLimit, TIF: execution.TIFGTC},
		{Symbol: "005930", Type: execution.OrderMarket, LocateID: "NSDS-1"},
	} {
		if err := isKISSupportedOrder(bad); !errors.Is(err, execution.ErrInvalidOrder) {
			t.Fatalf("expected live KIS guard rejection for %+v, got %v", bad, err)
		}
	}
}
