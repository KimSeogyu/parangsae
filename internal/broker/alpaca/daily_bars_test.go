package alpaca

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func fetchElevenYearsOfBars(t *testing.T, tokenJSON string) (int, string, error) {
	t.Helper()
	limits := make(chan string, 1)
	srv := newStubAlpacaServer(t, func(w http.ResponseWriter, r *http.Request) {
		limits <- r.URL.Query().Get("limit")
		_, _ = w.Write([]byte(`{"bars":[{"t":"2015-01-02T05:00:00Z","o":1,"h":1,"l":1,"c":1,"v":1}],"next_page_token":` + tokenJSON + `}`))
	})
	qc, err := NewQuoteClient(QuoteConfig{DataURL: srv.srv.URL, APIKey: "k", APISecret: "s", RootCAs: srv.rootCAs()})
	if err != nil {
		t.Fatal(err)
	}
	bars, err := qc.FetchDailyBars(context.Background(), "AAPL", timeline.MakeDate(2015, time.January, 1), timeline.MakeDate(2026, time.January, 1))
	return len(bars), <-limits, err
}

func TestDailyBarsRequestTheLargestPage(t *testing.T) {
	n, limit, err := fetchElevenYearsOfBars(t, "null")
	if err != nil || n != 1 || limit != "10000" {
		t.Fatalf("bars=%d limit=%q err=%v, want 1 bar with limit 10000", n, limit, err)
	}
}

func TestDailyBarsWithMorePagesFailInsteadOfTruncating(t *testing.T) {
	n, _, err := fetchElevenYearsOfBars(t, `"MORE"`)
	if !errors.Is(err, ErrResponseTooLarge) || n != 0 {
		t.Fatalf("bars=%d err=%v, want no bars and ErrResponseTooLarge", n, err)
	}
}
