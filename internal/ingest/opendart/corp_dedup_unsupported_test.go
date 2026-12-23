package opendart

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const reductionReport = "주요사항보고서(감자결정)"

func paidReduction(rceptNo string) crRow {
	return crRow{RceptNo: rceptNo, BfcrTisstkOstk: "10,000,000", AtcrTisstkOstk: "9,000,000", CrStd: "2024-08-30", CrMth: "강제 유상소각", CrRs: "주주환원", Bddd: "2024년 05월 22일"}
}

func consolidation(rceptNo string) crRow {
	return crRow{RceptNo: rceptNo, BfcrTisstkOstk: "10,000,000", AtcrTisstkOstk: "1,000,000", CrStd: "2024-08-30", CrMth: "보통주 10주를 1주로 병합", CrRs: "결손금 보전", Bddd: "2024년 05월 22일"}
}

func withdrawnReduction(rceptNo string) crRow {
	return crRow{RceptNo: rceptNo, BfcrTisstkOstk: "-", AtcrTisstkOstk: "-", BfcrTisstkEstk: "-", AtcrTisstkEstk: "-", CrStd: "-", CrMth: "-", CrRs: "감자 철회", Bddd: "2024년 05월 22일"}
}

func fetchReductionFilings(t *testing.T, amendments []string, rows ...crRow) ([]CorpActionEvent, error) {
	t.Helper()
	list := ListResp{Status: "000", PageNo: 1, TotalPage: 1}
	amended := make(map[string]bool, len(amendments))
	for _, no := range amendments {
		amended[no] = true
	}
	for _, r := range rows {
		nm := reductionReport
		if amended[r.RceptNo] {
			nm = "[기재정정]" + nm
		}
		list.List = append(list.List, ListItem{CorpCode: "00585608", StockCode: "119860", ReportNm: nm, RceptNo: r.RceptNo, RceptDt: r.RceptNo[:8]})
	}
	reply := func(w http.ResponseWriter, body any) {
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Error(err)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/crDecsn.json":
			reply(w, map[string]any{"status": "000", "list": rows})
		case "/api/list.json":
			reply(w, list)
		default:
			reply(w, map[string]any{"status": "013"})
		}
	}))
	defer srv.Close()
	return New("CAPITAL_REDUCTION_KEY", srv.URL).FetchCorpActions(context.Background(), CorpActionsRequest{
		CorpCode: "00585608", StockCode: "119860",
		FromDate: timeline.MakeDate(2024, time.January, 1), ToDate: timeline.MakeDate(2024, time.December, 31),
	})
}

func TestWithdrawnPaidReductionLeavesNoHolderEvent(t *testing.T) {
	for name, amendments := range map[string][]string{
		"withdrawal filed as an amendment": {"20240531000900"},
		"withdrawal filed on its own":      nil,
	} {
		evs, err := fetchReductionFilings(t, amendments, paidReduction("20240522000452"), withdrawnReduction("20240531000900"))
		if err != nil || len(evs) != 0 {
			t.Errorf("%s: a withdrawn paid reduction must not stop the fetch, got events=%+v err=%v", name, evs, err)
		}
	}
}

func TestUnreadableReductionMethodResolvedByItsAmendment(t *testing.T) {
	original := consolidation("20240522000452")
	original.CrMth = "무상감자"
	evs, err := fetchReductionFilings(t, []string{"20240531000831"}, original, consolidation("20240531000831"))
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].RceptNo != "20240531000831" || evs[0].Num != 1_000_000 || evs[0].Den != 10_000_000 {
		t.Fatalf("the amendment states a 10:1 consolidation, got %+v", evs)
	}
}

func TestSurvivingPaidReductionIsNeverMaskedByAnotherRow(t *testing.T) {
	paid := paidReduction("20240522000463")
	parValue := consolidation("20240531000831")
	parValue.CrMth, parValue.AtcrTisstkOstk = "액면가 감액", parValue.BfcrTisstkOstk
	secondStep := consolidation("20240531000831")
	secondStep.BfcrTisstkOstk, secondStep.AtcrTisstkOstk = "9,000,000", "900,000"
	preferredOnly := withdrawnReduction("20240531000831")
	preferredOnly.CrMth, preferredOnly.BfcrTisstkEstk, preferredOnly.AtcrTisstkEstk = "우선주 병합", "1,000,000", "100,000"
	paidWithoutRecordDate := paid
	paidWithoutRecordDate.CrStd = "-"
	const later = "20240531000831"
	for _, tc := range []struct {
		name       string
		amendments []string
		rows       []crRow
	}{
		{"same-day consolidation filed after it", nil, []crRow{paid, consolidation("20240522000470")}},
		{"same-day consolidation filed before it", nil, []crRow{consolidation("20240522000452"), paid}},
		{"par value cut on the same board date", nil, []crRow{paid, parValue}},
		{"preferred-only reduction on the same board date", nil, []crRow{paid, preferredOnly}},
		{"amendment of the sibling consolidation", []string{later}, []crRow{consolidation("20240522000452"), paid, consolidation(later)}},
		{"amendment restating another pre-reduction share count", []string{later}, []crRow{paid, secondStep}},
		{"withdrawal that could belong to either sibling", []string{later}, []crRow{consolidation("20240522000452"), paid, withdrawnReduction(later)}},
		{"amendment that turns a consolidation into a paid reduction", []string{paid.RceptNo}, []crRow{consolidation("20240522000452"), paid}},
		{"no record date", nil, []crRow{paidWithoutRecordDate}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			evs, err := fetchReductionFilings(t, tc.amendments, tc.rows...)
			if !errors.Is(err, ErrUnsupportedCapitalReduction) {
				t.Fatalf("paid reduction was masked: events=%+v err=%v", evs, err)
			}
			if !strings.Contains(err.Error(), paid.RceptNo) || !strings.Contains(err.Error(), "119860") {
				t.Fatalf("error must name the filing and the symbol: %v", err)
			}
		})
	}
}

func TestUnsupportedReductionErrorStatesTheEffectiveDate(t *testing.T) {
	undated := paidReduction("20240522000463")
	undated.CrStd = "-"
	for _, tc := range []struct {
		row  crRow
		want string
	}{
		{paidReduction("20240522000463"), "effective 2024-08-30"},
		{undated, "effective date missing"},
	} {
		_, err := fetchReductionFilings(t, nil, tc.row)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("error %v must contain %q", err, tc.want)
		}
	}
}
