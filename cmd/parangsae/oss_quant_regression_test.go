package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/event/codec"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/internal/venue/kis"
)

func TestOSSBarterRS300WinRateSanityViaCourt(t *testing.T) {
	t.Parallel()
	dates := wp9Sessions(timeline.MakeDate(2026, time.January, 2), 9)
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
	var w wp9Facts
	for i, b := range bars {
		w.bar(dates[i], "005930", spec.MarketEquity, b[0], b[1], b[0], true)
	}
	_, fac := w.memoryFactory()
	req := wp9CourtRequest(t, fac, "dev", strategyDescriptor{
		StrategyID:  "barter_300",
		AssetClass:  spec.AssetKRXEquity,
		BarInterval: "1d",
		Factory: func() runtime.Strategy {
			return &funcStrategy{
				name: "barter_300",
				fn: func(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
					dt := timeline.DateFromKSTMicros(timeline.UtcMicros(availUs))
					id := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005930"}
					realm := realmForInstrument(view, id)
					for i := 0; i < 8; i++ {
						if dt != dates[i] {
							continue
						}
						if i%2 == 0 {
							return []runtime.Intent{buildIntent(intentBuildReq{
								id: id, realm: realm, side: spec.SideBuy, orderType: spec.OrderMarket,
								tif: spec.TIFDay, qty: wp9Qty(10), intentID: "b" + strconv.Itoa(i),
							})}, nil
						}
						return []runtime.Intent{buildIntent(intentBuildReq{
							id: id, realm: realm, side: spec.SideSell, orderType: spec.OrderMarket,
							tif: spec.TIFDay, qty: wp9Qty(10), reduce: true, intentID: "s" + strconv.Itoa(i),
						})}, nil
					}
					return nil, nil
				},
			}
		},
	})
	req.HypothesisID = "oss-barter-300"
	req.PreregSHA256 = strings.Repeat("a", 64)
	v, err := court.Judge(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if v.Metrics.TradeCount != 4 {
		t.Fatalf("barter #300 expected 4 trades, got %d (%+v)", v.Metrics.TradeCount, v.Metrics)
	}
	wr, err := fixed.ParseInt128(v.Metrics.WinRate)
	wantWR, _ := fixed.ParseInt128("0.75")
	if err != nil || wr.Cmp(wantWR) != 0 {
		t.Fatalf("expected win_rate 0.75 (never inverted loss rate 0.25), got %q (err=%v)", v.Metrics.WinRate, err)
	}
}

type funcStrategy struct {
	name string
	fn   func(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error)
}

func (s *funcStrategy) CanonicalSpec() string { return s.name }
func (s *funcStrategy) Ready() bool           { return true }
func (s *funcStrategy) OnFact(timeline.Causal[timeline.Fact], runtime.PortfolioView) error {
	return nil
}
func (s *funcStrategy) OnWarmupFact(timeline.Causal[timeline.Fact], runtime.PortfolioView) error {
	return nil
}
func (s *funcStrategy) Snapshot() ([]byte, error) { return nil, nil }
func (s *funcStrategy) Restore([]byte) error      { return nil }
func (s *funcStrategy) OnDecision(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
	return s.fn(availUs, view)
}

func TestOSSOpenDartReader7AndCP949(t *testing.T) {
	t.Parallel()
	av1 := int64(timeline.MakeDate(2025, time.March, 1).KSTMarketCloseMicros())
	av2 := int64(timeline.MakeDate(2025, time.March, 10).KSTMarketCloseMicros())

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
	parsed := []event.ParsedDisclosure{
		{Family: event.FamilyRights, RceptNo: linked[0].Item.RceptNo, StockCode: "005930", ReportName: linked[0].Item.ReportNm, EventDate: timeline.MakeDate(2025, time.March, 1), AvailableTs: av1},
		{Family: event.FamilyRights, RceptNo: linked[1].Item.RceptNo, Supersedes: linked[1].Supersedes, StockCode: "005930", ReportName: linked[1].Item.ReportNm, EventDate: timeline.MakeDate(2025, time.March, 10), AvailableTs: av2},
	}
	if err := codec.ValidateSupersedesChain(parsed); err != nil {
		t.Fatalf("ValidateSupersedesChain failed: %v", err)
	}
}

func ossTestKRXRegistry(t *testing.T, rawURL string) *spec.Registry {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	venues := []spec.VenueSpec{{
		VenueID: spec.VenueIDKRX, ProtocolClass: spec.OrderBookProtocol, SettlementCycle: spec.SettlementT2,
		DefaultFeeAsset: spec.AssetKRW, AccountBaseCurrency: spec.AssetKRW,
		MarginCollateralHaircutBps:  map[spec.AssetID]fixed.Bps{spec.AssetKRW: fixed.BpsZero},
		MarketOrderReserveBufferBps: fixed.MustBps(3000), MaxFXStalenessSessions: 2,
		MaxFeedSilence: "30s", MaxMarkJumpBps: fixed.MustBps(1500),
		ExecutionCalendar: "KRX", RolloverRule: spec.RolloverRule{Timezone: "Asia/Seoul", Hour: 0, Minute: 0},
		AllowedTIFs:                  []spec.TimeInForce{spec.TIFDay, spec.TIFIOC, spec.TIFFOK},
		RiskFreeRateBpsByCurrency:    map[spec.AssetID]fixed.Bps{spec.AssetKRW: fixed.MustBps(300)},
		AllowedEndpointsByEnv:        map[spec.Env][]spec.EndpointSpec{spec.EnvLive: {{Scheme: u.Scheme, Host: u.Host, Path: "/"}}},
		ReadOrAuthPostEndpointsByEnv: map[spec.Env][]spec.EndpointSpec{spec.EnvLive: {{Scheme: u.Scheme, Host: u.Host, Path: "/oauth2/tokenP"}}},
	}}
	reg, err := spec.NewRegistry(venues, nil, nil)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	return reg
}

func TestOSSKISAdjFlagPolarityPaginationAndRefresh(t *testing.T) {
	t.Parallel()
	var rawCalls atomic.Int32
	var adjCalls atomic.Int32
	var tokenCalls atomic.Int32
	var rateLimitedOnce atomic.Bool
	var tokenExpiredOnce atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			n := tokenCalls.Add(1)
			_, _ = fmt.Fprintf(w, `{"access_token":"tok-%d","expires_in":86400}`, n)
		case "/uapi/domestic-stock/v1/quotations/inquire-daily-itemchartprice":
			adj := r.URL.Query().Get("FID_ORG_ADJ_PRC")
			switch adj {
			case "1":
				if !rateLimitedOnce.Swap(true) {
					_, _ = w.Write([]byte(`{"rt_cd":"1","msg_cd":"EGW00201","msg1":"rate limit"}`))
					return
				}
				if !tokenExpiredOnce.Swap(true) {
					_, _ = w.Write([]byte(`{"rt_cd":"1","msg_cd":"EGW00123","msg1":"expired"}`))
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
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client, err := kis.NewQuoteClient(kis.QuoteConfig{
		Registry:  ossTestKRXRegistry(t, srv.URL),
		BaseURL:   srv.URL,
		AppKey:    "ak",
		AppSecret: "as",
	})
	if err != nil {
		t.Fatal(err)
	}

	bars, err := client.FetchDailyDualOHLCV(context.Background(), kis.DualOHLCVRequest{
		Symbol: "005930", Board: spec.BoardKOSPI,
		FromDate: timeline.MakeDate(2025, time.December, 15), ToDate: timeline.MakeDate(2026, time.April, 1),
	})
	if err != nil {
		t.Fatal(err)
	}
	if rawCalls.Load() < 2 || adjCalls.Load() < 2 || tokenCalls.Load() < 2 {
		t.Fatalf("expected 100-bar pagination + EGW00123 refresh: raw=%d adj=%d tok=%d", rawCalls.Load(), adjCalls.Load(), tokenCalls.Load())
	}
	if len(bars) != 101 || bars[0].Bar.Close != wp9Px(50_000) || bars[0].AdjClose != wp9Px(25_000) {
		t.Fatalf("FID_ORG_ADJ_PRC polarity mismatch: len=%d raw=%s adj=%s", len(bars), bars[0].Bar.Close.String(), bars[0].AdjClose.String())
	}
}
