package opendart

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestFetchFinancialsAndDividendsPIT(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/fnlttSinglAcntAll.json":
			_, _ = w.Write([]byte(`{"status":"000","list":[
				{"reprt_code":"11011","bsns_year":"2025","sj_div":"IS","account_id":"ifrs-full_Revenue","account_nm":"매출액","thstrm_amount":"300,000,000,000,000","currency":"KRW","fs_div":"CFS"},
				{"reprt_code":"11011","bsns_year":"2025","sj_div":"CF","account_id":"ifrs-full_CashFlowsFromUsedInOperatingActivities","account_nm":"영업활동현금흐름","thstrm_amount":"50,000,000,000,000","currency":"KRW","fs_div":"CFS"},
				{"reprt_code":"11011","bsns_year":"2025","sj_div":"CF","account_id":"ifrs-full_PurchaseOfPropertyPlantAndEquipment","account_nm":"유형자산의 취득","thstrm_amount":"(20,000,000,000,000)","currency":"KRW","fs_div":"CFS"},
				{"reprt_code":"11011","bsns_year":"2025","sj_div":"IS","account_id":"ifrs-full_ProfitLoss","account_nm":"당기순이익","thstrm_amount":"△1,500,000,000","currency":"KRW","fs_div":"CFS"},
				{"reprt_code":"11011","bsns_year":"2025","sj_div":"IS","account_id":"ifrs-full_Revenue","account_nm":"매출액","thstrm_amount":"999","currency":"USD","fs_div":"CFS"}
			]}`))
		case "/api/alotMatter.json":
			_, _ = w.Write([]byte(`{"status":"000","list":[
				{"se":"주당 현금배당금(원)","stock_knd":"보통주","thstrm":"1,444","stlm_dt":"2025-12-31"},
				{"se":"주당 현금배당금(원)","stock_knd":"우선주","thstrm":"1,445","stlm_dt":"2025-12-31"},
				{"se":"현금배당수익률(%)","stock_knd":"보통주","thstrm":"2.5","stlm_dt":"2025-12-31"}
			]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := New("test-key", srv.URL)
	av := timeline.NewAvailableTs(timeline.MakeDate(2026, time.March, 12).KSTMarketCloseMicros())
	recs, err := c.FetchFinancials(context.Background(), FinancialsRequest{
		CorpCode: "00126380", Symbol: "005930", BsnsYear: "2025", ReprtCode: "11011",
		FsDiv: "CFS", RceptNo: "20260312000001", AvailableTs: av,
	})
	if err != nil {
		t.Fatal(err)
	}
	byMetric := make(map[string]int64)
	for _, r := range recs {
		byMetric[r.Metric] = r.Value
	}
	if byMetric["REVENUE_CFS"] != 300_000_000_000_000 || byMetric["OCF_CFS"] != 50_000_000_000_000 || byMetric["FCF_CFS"] != 30_000_000_000_000 || byMetric["NET_INCOME_CFS"] != -1_500_000_000 {
		t.Fatalf("unexpected financial metrics: %+v", byMetric)
	}
	divs, err := c.FetchDividends(context.Background(), DividendsRequest{
		CorpCode: "00126380", Symbol: "005930", IsPreferred: false, BsnsYear: "2025",
		ReprtCode: "11011", RceptNo: "20260312000001", AvailableTs: av,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(divs) != 1 || divs[0].Value != 1444 || divs[0].Metric != "DPS_KRW" {
		t.Fatalf("unexpected common DPS records: %+v", divs)
	}
	if _, err := ParseFinancialRows(ParseFinancialRowsRequest{Symbol: "005930", FsDiv: "CFS", RceptNo: "bad", AvailableTs: av}); err == nil {
		t.Fatalf("expected invalid rcept_no rejection")
	}
	if got, err := ParseFinancialRows(ParseFinancialRowsRequest{
		Symbol: "005930", FsDiv: "CFS",
		Rows: []FinancialRow{
			{ReprtCode: "11011", BsnsYear: "2025", SjDiv: "CF", AccountID: "ifrs-full_PurchaseOfPropertyPlantAndEquipment", ThstrmAmount: "-9223372036854775808", Currency: "KRW", FsDiv: "CFS"},
		},
		RceptNo: "20260312000002", AvailableTs: av,
	}); err != nil || len(got) != 0 {
		t.Fatalf("expected MinInt64 CAPEX rejected/skipped without wrap, got recs=%+v err=%v", got, err)
	}
	if _, err := ParseFinancialRows(ParseFinancialRowsRequest{
		Symbol: "005930", FsDiv: "CFS",
		Rows: []FinancialRow{
			{ReprtCode: "11011", BsnsYear: "2025", SjDiv: "CF", AccountID: "ifrs-full_CashFlowsFromUsedInOperatingActivities", ThstrmAmount: "-9000000000000000000", Currency: "KRW", FsDiv: "CFS"},
			{ReprtCode: "11011", BsnsYear: "2025", SjDiv: "CF", AccountID: "ifrs-full_PurchaseOfPropertyPlantAndEquipment", ThstrmAmount: "9000000000000000000", Currency: "KRW", FsDiv: "CFS"},
		},
		RceptNo: "20260312000003", AvailableTs: av,
	}); !errors.Is(err, fixed.ErrOverflow) {
		t.Fatalf("expected ErrOverflow for FCF CheckedSub, got %v", err)
	}
}
