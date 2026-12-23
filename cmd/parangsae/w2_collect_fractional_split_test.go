package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestW2CollectRejectsAFractionalSplitWithoutACashPrice(t *testing.T) {
	t.Parallel()
	m := newWP5Market(t)
	m.corpCodes["085370"] = "00123456"
	m.kisRows["085370"] = wp5FlatRows(timeline.MakeDate(2024, time.December, 2), timeline.MakeDate(2024, time.December, 10), 36_700)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/crDecsn.json" {
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "000", "message": "ok", "list": []map[string]string{{
				"rcept_no": "20241105000001", "rcept_dt": "20241105", "bfcr_tisstk_ostk": "25,871,704", "atcr_tisstk_ostk": "21,920,751",
				"cr_std": "2024년 12월 19일", "crsc_nstklstprd": "2024년 12월 20일", "cr_mth": "주식병합", "cr_rs": "결손보전", "bddd": "2024년 11월 05일",
			}}})
			return
		}
		m.serve(w, r)
	}))
	defer srv.Close()
	dir := t.TempDir()
	streamPath := filepath.Join(dir, "s.jsonl")
	err := runCollectWithEnv([]string{
		"--from=20241202",
		"--to=20241230",
		"--detail-ty=",
		"--symbols=085370:KRX_KOSDAQ",
		"--kis",
		"--out-dir=" + filepath.Join(dir, "out"),
		"--stream-out=" + streamPath,
	}, wp5Env(t, srv, wp5KST(2025, time.January, 10, 12, 0)), wp5Logger(nil))
	if !errors.Is(err, ErrSurvivorshipGap) {
		t.Fatalf("expected a fractional SPLIT with cash_per_share 0 to stop collect, got %v", err)
	}
	for _, want := range []string{"085370", "21920751/25871704", "2024-12-20"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("expected the error to name %q, got %v", want, err)
		}
	}
	if _, statErr := os.Stat(streamPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("stream must not be written: %v", statErr)
	}
}
