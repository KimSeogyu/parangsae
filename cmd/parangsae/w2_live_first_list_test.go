package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/event/rights"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestW2LiveFirstStartBooksRightsFilingsStillAheadOfTheirExRightsDate(t *testing.T) {
	wp8bSetSessionWindows(t, wp8bProductionSessionWindows)
	const sym = "247540"
	v, f := wp8bSetupLive(t, 50_000_000)
	v.setSpot(sym, 50_000)
	item := v.addFiling(t, wp8bFiling{sym: sym, corpCode: "01133217", corpName: "에코프로비엠", filed: instrument.AddKRXTradingDays(w2Mon, -10), seq: 10, reportNm: "주요사항보고서(유상증자결정)", xml: wp8bRightsXML(w2Mon)})
	v.setDartByRange([]opendart.ListItem{item})
	c := newWP8bStrategyRunner(t, v, f, "kr_rights_exrights_v1", rights.Parser{}, []string{"B001"})
	start := instrument.AddKRXTradingDays(w2Mon, -3)
	for _, d := range []timeline.Date{start, instrument.AddKRXTradingDays(w2Mon, -1)} {
		if err := c.poll(wp8bKST(d, 10, 0, 0)); err != nil {
			t.Fatal(err)
		}
		if got := len(v.buyPosts()); got != 0 {
			t.Fatalf("%s: entered before the ex-rights date, buys=%d", d.ISO(), got)
		}
	}
	if err := c.poll(wp8bKST(w2Mon, 10, 0, 0)); err != nil {
		t.Fatal(err)
	}
	if got := len(v.buyPosts()); got != 1 {
		t.Fatalf("a runner first started three sessions before the ex-rights date must enter the active filing, buys=%d", got)
	}
	queries := v.listQueries()
	if len(queries) != 3 || queries[0].bgn != start.AddDays(-88).Compact() || queries[0].end != start.Compact() || queries[1].bgn != start.Compact() {
		t.Fatalf("the first list must look back 88 days in one chunk and later lists resume from the watermark, got %+v", queries)
	}
}

func TestW2LiveFirstStartBooksOpenTenderOffersButNotWithdrawnOnes(t *testing.T) {
	for _, tc := range []struct {
		name      string
		withdrawn bool
		wantBuys  int
	}{
		{"open_offer", false, 1},
		{"withdrawn_offer", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wp8bSetSessionWindows(t, wp8bProductionSessionWindows)
			v, f := wp8bSetupLive(t, 50_000_000)
			offer := w2TenderFiling(t, v, w2OfferDay, 21, "공개매수신고서", "갑홀딩스", wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(15), ""))
			items := []opendart.ListItem{offer}
			if tc.withdrawn {
				items = append(items, w2TenderFiling(t, v, w2SessionsAfterOffer(1), 22, "공개매수철회신고서", "갑홀딩스", w2WithdrawalXML(offer.RceptNo)))
			}
			v.setDartByRange(items)
			c := newWP8bClockedRunner(t, v, f)
			var logs bytes.Buffer
			c.runner.logger = slog.New(slog.NewJSONHandler(&logs, nil))
			start := w2SessionsAfterOffer(5)
			for i := range 2 {
				if err := c.poll(wp8bKST(start, 10, i, 0)); err != nil {
					t.Fatal(err)
				}
			}
			if got := len(v.buyPosts()); got != tc.wantBuys {
				t.Fatalf("first start five sessions after the filing: buys=%d, want %d", got, tc.wantBuys)
			}
			if !strings.Contains(logs.String(), "no list watermark") || !strings.Contains(logs.String(), start.AddDays(-88).ISO()) {
				t.Fatalf("the first list must log where it starts\n%s", logs.String())
			}
		})
	}
}

func TestW2LiveFirstStartListCutAtThePageCapKeepsWhatItCoveredAndMovesOn(t *testing.T) {
	for _, tc := range []struct {
		name        string
		pagesPerDay int
		advances    bool
	}{
		{"cap_reaches_past_today", 2, true},
		{"cap_ends_inside_today", 60, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wp8bSetSessionWindows(t, wp8bClosedMarket)
			v, f := wp8bSetupLive(t, 50_000_000)
			var firstDays []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				page, _ := strconv.Atoi(r.URL.Query().Get("page_no"))
				if page == 1 {
					firstDays = append(firstDays, r.URL.Query().Get("bgn_de"))
				}
				day := w2Tue.AddDays(-(page - 1) / tc.pagesPerDay)
				late := w2Tue.AddDays(-80)
				_ = json.NewEncoder(w).Encode(opendart.ListResp{Status: "000", PageNo: page, PageCount: 100, TotalCount: 8000, TotalPage: 80, List: []opendart.ListItem{
					{CorpCls: "E", CorpCode: "00999999", ReportNm: "[첨부추가]기타공시", RceptNo: late.Compact() + "000001", RceptDt: late.Compact()},
					{CorpCls: "E", CorpCode: "00999999", ReportNm: "기타공시", RceptNo: day.Compact() + "000002", RceptDt: day.Compact()},
				}})
			}))
			defer srv.Close()
			c := newWP8bClockedRunner(t, v, f)
			c.runner.dart = opendart.New("w2-dart", srv.URL)
			var logs bytes.Buffer
			c.runner.logger = slog.New(slog.NewJSONHandler(&logs, nil))
			for i := range 2 {
				if err := c.poll(wp8bKST(w2Tue, 20, i, 0)); err != nil {
					t.Fatal(err)
				}
			}
			lookback := w2Tue.AddDays(-88).Compact()
			wantSecond, wantMark := lookback, timeline.Date{}
			if tc.advances {
				wantSecond, wantMark = w2Tue.Compact(), w2Tue
			}
			if len(firstDays) != 2 || firstDays[0] != lookback || firstDays[1] != wantSecond {
				t.Fatalf("lists started at %v, want %s then %s", firstDays, lookback, wantSecond)
			}
			if got := c.runner.state.listWatermark; got != wantMark {
				t.Fatalf("watermark %q, want %q", got.ISO(), wantMark.ISO())
			}
			covered := w2Tue.AddDays(-23).ISO()
			if tc.advances != strings.Contains(logs.String(), covered) {
				t.Fatalf("the log must name %s as the first fully listed day only when the lookback was cut\n%s", covered, logs.String())
			}
		})
	}
}
