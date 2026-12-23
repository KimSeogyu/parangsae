package kis

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type pagedChart struct {
	days     []timeline.Date
	adjusted func(day int, page int) int64
	omitEnd  bool
	pages    map[string]int
}

func (p *pagedChart) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/oauth2/tokenP" {
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "t", "expires_in": 3600})
		return
	}
	q := r.URL.Query()
	series, from, to := q.Get("FID_ORG_ADJ_PRC"), q.Get("FID_INPUT_DATE_1"), q.Get("FID_INPUT_DATE_2")
	page := p.pages[series]
	p.pages[series]++
	rows := make([]map[string]string, 0, 100)
	for i := len(p.days) - 1; i >= 0 && len(rows) < 100; i-- {
		day := p.days[i].Compact()
		if day < from || day > to || (p.omitEnd && page > 0 && day == to) {
			continue
		}
		price := int64(10_000)
		if series == "0" {
			price = p.adjusted(i, page)
		}
		won := strconv.FormatInt(price, 10)
		rows = append(rows, map[string]string{"stck_bsop_date": day, "stck_oprc": won, "stck_hgpr": won, "stck_lwpr": won, "stck_clpr": won, "acml_vol": "1000"})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"rt_cd": "0", "output2": rows})
}

func fetchPaged(t *testing.T, chart *pagedChart) ([]DualDailyBar, error) {
	t.Helper()
	const sessions = 230
	last := timeline.MakeDate(2024, time.June, 28)
	chart.pages = map[string]int{}
	for i := range sessions {
		chart.days = append(chart.days, instrument.AddKRXTradingDays(last, i-sessions+1))
	}
	srv := httptest.NewServer(http.HandlerFunc(chart.serve))
	defer srv.Close()
	quotes, err := NewQuoteClient(QuoteConfig{BaseURL: srv.URL, AppKey: "k", AppSecret: "s"})
	if err != nil {
		t.Fatal(err)
	}
	return quotes.FetchDailyDualOHLCV(context.Background(), DualOHLCVRequest{Symbol: "069500", Market: instrument.MarketKRXETF, FromDate: chart.days[5], ToDate: last})
}

func TestASeriesWhoseFactorMovesBetweenTwoPagesIsRefused(t *testing.T) {
	const exDate = 200
	for name, movedFrom := range map[string]int{"before the second page": 1, "before the third page": 2} {
		t.Run(name, func(t *testing.T) {
			bars, err := fetchPaged(t, &pagedChart{adjusted: func(day, page int) int64 {
				if day < exDate && page >= movedFrom {
					return 9_700
				}
				return 10_000
			}})
			if err == nil || !strings.Contains(err.Error(), "conflicting duplicate") {
				t.Fatalf("pages from before and after the factor moved were joined into %d bars, err=%v", len(bars), err)
			}
		})
	}
}

func TestASeriesFromOneFactorIsJoinedWithoutAGap(t *testing.T) {
	const exDate = 200
	chart := &pagedChart{adjusted: func(day, _ int) int64 {
		if day < exDate {
			return 9_700
		}
		return 10_000
	}}
	bars, err := fetchPaged(t, chart)
	if err != nil {
		t.Fatal(err)
	}
	if len(bars) != 225 || chart.pages["0"] != 3 || chart.pages["1"] != 3 {
		t.Fatalf("got %d bars from %v pages, want 225 bars from 3 pages of each series", len(bars), chart.pages)
	}
	for i, b := range bars {
		if b.Bar.Date != chart.days[i+5] {
			t.Fatalf("bar %d is dated %s, want %s", i, b.Bar.Date.ISO(), chart.days[i+5].ISO())
		}
		if i > 0 && (ClassifyAdjFactorStep(bars[i-1], b) != AdjFactorFlat) != (i+5 == exDate) {
			t.Fatalf("wrong factor step on %s", b.Bar.Date.ISO())
		}
	}
}

func TestAPageThatDoesNotRepeatTheLastRowOfThePageBeforeIsRefused(t *testing.T) {
	_, err := fetchPaged(t, &pagedChart{omitEnd: true, adjusted: func(int, int) int64 { return 10_000 }})
	if err == nil || !strings.Contains(err.Error(), "does not repeat") {
		t.Fatalf("two pages without a common row cannot be known to belong together, got %v", err)
	}
}
