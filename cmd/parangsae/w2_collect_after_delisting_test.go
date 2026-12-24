package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/streamjsonl"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func w2CollectWithPaidReductionFiledOn(t *testing.T, filedOn string) ([]streamjsonl.Record, error) {
	t.Helper()
	m := newWP5Market(t)
	m.corpCodes["085370"] = "00123456"
	m.kisRows["085370"] = wp5FlatRows(timeline.MakeDate(2024, time.December, 2), timeline.MakeDate(2024, time.December, 10), 36_700)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/crDecsn.json" && r.URL.Query().Get("end_de") >= filedOn {
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "000", "message": "ok", "list": []map[string]string{{
				"rcept_no": filedOn + "000345", "rcept_dt": filedOn, "bfcr_tisstk_ostk": "25,871,704", "atcr_tisstk_ostk": "21,920,751",
				"cr_std": "2024년 12월 27일", "cr_mth": "유상소각(소각대금지급액 1주당 36,700원 상환)", "cr_rs": "자본금 규모의 적정화",
			}}})
			return
		}
		m.serve(w, r)
	}))
	defer srv.Close()
	dir := t.TempDir()
	mapPath := filepath.Join(dir, "map.json")
	entry := `{"085370":{"market":"KRX_KOSDAQ","is_delisted":true,"delist_date":"2024-12-11","cash_per_share":"36700"}}`
	if err := os.WriteFile(mapPath, []byte(entry), 0o600); err != nil {
		t.Fatal(err)
	}
	streamPath := filepath.Join(dir, "s.jsonl")
	err := runCollectWithEnv([]string{
		"--from=20241202",
		"--to=20241230",
		"--detail-ty=",
		"--symbols=085370:KRX_KOSDAQ",
		"--market-map=" + mapPath,
		"--kis",
		"--corp-actions",
		"--out-dir=" + filepath.Join(dir, "out"),
		"--stream-out=" + streamPath,
	}, wp5Env(t, srv, wp5KST(2025, time.January, 10, 12, 0)), wp5Logger(nil))
	if err != nil {
		return nil, err
	}
	return wp5ReadStream(t, streamPath), nil
}

func TestW2CollectIgnoresCorporateActionsFiledAfterTheMappedDelisting(t *testing.T) {
	t.Parallel()
	recs, err := w2CollectWithPaidReductionFiledOn(t, "20241216")
	if err != nil {
		t.Fatalf("a reduction filed after the delisting cannot touch a holder of the listed share: %v", err)
	}
	if got := wp5CorpRecords(recs, "DELIST"); len(got) != 1 || got[0].Date.ISO() != "2024-12-11" {
		t.Fatalf("expected one DELIST on 2024-12-11, got %+v", got)
	}
	if got := wp5CorpRecords(recs, "SPLIT"); len(got) != 0 {
		t.Fatalf("expected no SPLIT, got %+v", got)
	}
}

func TestW2CollectStillRefusesAPaidReductionFiledBeforeTheMappedDelisting(t *testing.T) {
	t.Parallel()
	if _, err := w2CollectWithPaidReductionFiledOn(t, "20241205"); !errors.Is(err, opendart.ErrUnsupportedCapitalReduction) {
		t.Fatalf("expected ErrUnsupportedCapitalReduction, got %v", err)
	}
}
