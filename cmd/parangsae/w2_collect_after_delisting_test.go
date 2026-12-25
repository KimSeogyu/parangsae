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
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func w2CollectWithPaidReductionFiledOn(t *testing.T, filedOn string) ([]timeline.Fact, error) {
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
	dsDir := filepath.Join(dir, "ds")
	manifestPath := filepath.Join(dsDir, "manifest.json")
	err := runCollectWithEnv([]string{
		"--from=20241202",
		"--to=20241230",
		"--detail-ty=",
		"--symbols=085370:KOSDAQ",
		"--market-map=" + mapPath,
		"--kis",
		"--corp-actions",
		"--cache-dir=" + filepath.Join(dir, "cache"),
		"--out-dir=" + dsDir,
		"--manifest-out=" + manifestPath,
	}, wp5Env(t, srv, wp5KST(2025, time.January, 10, 12, 0)), wp5Logger(nil))
	if err != nil {
		return nil, err
	}
	facts, _ := wp5ReadManifestFacts(t, manifestPath)
	return facts, nil
}

func TestW2CollectIgnoresCorporateActionsFiledAfterTheMappedDelisting(t *testing.T) {
	t.Parallel()
	facts, err := w2CollectWithPaidReductionFiledOn(t, "20241216")
	if err != nil {
		t.Fatalf("a reduction filed after the delisting cannot touch a holder of the listed share: %v", err)
	}
	delists := wp5CorpActionFacts(facts, timeline.CorpActionDelist)
	if len(delists) != 1 || timeline.DateFromKSTMicros(timeline.UtcMicros(delists[0].TS.SourceEvent)).ISO() != "2024-12-11" {
		t.Fatalf("expected one DELIST on 2024-12-11, got %+v", delists)
	}
	if got := wp5CorpActionFacts(facts, timeline.CorpActionSplit); len(got) != 0 {
		t.Fatalf("expected no SPLIT, got %+v", got)
	}
}

func TestW2CollectStillRefusesAPaidReductionFiledBeforeTheMappedDelisting(t *testing.T) {
	t.Parallel()
	if _, err := w2CollectWithPaidReductionFiledOn(t, "20241205"); !errors.Is(err, opendart.ErrUnsupportedCapitalReduction) {
		t.Fatalf("expected ErrUnsupportedCapitalReduction, got %v", err)
	}
}
