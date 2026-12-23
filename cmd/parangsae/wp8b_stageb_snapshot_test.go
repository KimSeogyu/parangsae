package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestWP8bStageBSnapshotRoundTripsFilingBookAndRejectsPoison(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "ledger.json")
	cash, _ := fixed.CashFromInt(10_000_000)
	st := newLiveRuntimeState()
	st.listWatermark = timeline.MakeDate(2026, time.December, 18)
	offer := opendart.ListItem{CorpCls: "Y", CorpName: "삼성전자", CorpCode: "00126380", StockCode: "005930", ReportNm: "공개매수신고서", RceptNo: "20261218000021", RceptDt: "20261218"}
	amend := opendart.ListItem{CorpCls: "Y", CorpName: "삼성전자", CorpCode: "00126380", StockCode: "005930", ReportNm: "[기재정정]공개매수신고서", RceptNo: "20261221000031", RceptDt: "20261221"}
	st.filings[offer.RceptNo] = liveFiling{item: offer, seenUs: 1, status: liveFilingDone}
	st.filings[amend.RceptNo] = liveFiling{item: amend, seenUs: 2, parent: offer.RceptNo, status: liveFilingActive}
	awaited := opendart.ListItem{CorpCls: "Y", CorpName: "삼성전자", CorpCode: "00126380", StockCode: "005930", ReportNm: "[기재정정]공개매수신고서", RceptNo: "20261221000032", RceptDt: "20261221"}
	st.filings[awaited.RceptNo] = liveFiling{item: awaited, seenUs: 3, checkedUs: 7, status: liveFilingAwaitingDocument}
	st.filledRcepts[offer.RceptNo] = true
	if err := saveLiveSnapshot(path, ledger.New(cash, ledger.AccountingFIFO), st); err != nil {
		t.Fatal(err)
	}
	_, got, err := loadLiveSnapshot(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got.listWatermark != st.listWatermark {
		t.Fatalf("list watermark lost across restart: got %s want %s", got.listWatermark.ISO(), st.listWatermark.ISO())
	}
	if len(got.filings) != 3 || got.filings[awaited.RceptNo] != st.filings[awaited.RceptNo] || got.filings[amend.RceptNo].parent != offer.RceptNo || got.filings[amend.RceptNo].status != liveFilingActive {
		t.Fatalf("filing book lost across restart: %+v", got.filings)
	}
	if !got.isConsumed(amend.RceptNo) {
		t.Fatal("an amendment whose lineage root was filled must stay consumed after a restart")
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(string) string{
		"watermark": func(s string) string {
			return strings.Replace(s, `"list_watermark": "20261218"`, `"list_watermark": "2026-13-45"`, 1)
		},
		"status": func(s string) string { return strings.Replace(s, `"status": "active"`, `"status": "queued"`, 1) },
		"forward_parent": func(s string) string {
			return strings.Replace(s, `"parent": "20261218000021"`, `"parent": "20261222000099"`, 1)
		},
		"seen_us": func(s string) string { return strings.Replace(s, `"seen_us": 2`, `"seen_us": 0`, 1) },
		"awaited_never_checked": func(s string) string {
			return strings.Replace(s, `"checked_us": 7`, `"checked_us": 2`, 1)
		},
		"active_with_check_time": func(s string) string {
			return strings.Replace(s, `"seen_us": 2`, `"seen_us": 2, "checked_us": 7`, 1)
		},
	} {
		mutated := mutate(string(raw))
		if mutated == string(raw) {
			t.Fatalf("%s: mutation did not apply to snapshot\n%s", name, raw)
		}
		p := filepath.Join(dir, name+".json")
		if err := os.WriteFile(p, []byte(mutated), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := loadLiveSnapshot(p); err == nil {
			t.Fatalf("%s: poisoned filing book must be rejected on load", name)
		}
	}
}
