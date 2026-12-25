package yahoo

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/csv"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/internal/venue/venuehttp"
)

func loadMarkets(t *testing.T) *spec.Registry {
	t.Helper()
	reg, err := spec.LoadRegistry(filepath.Join("..", "..", "..", "spec", "markets"))
	if err != nil {
		t.Fatalf("LoadRegistry: %v", err)
	}
	return reg
}

func TestLoadCSVAndFetchDailyUnverifiedAdjusted(t *testing.T) {
	reg := loadMarkets(t)
	interner := spec.NewMutableInternerFrom(nil)

	csvBody := "Date,Open,High,Low,Close,Adj Close,Volume\n" +
		"2024-01-02,187.15,188.44,183.89,185.64,184.90,82488700\n" +
		"2024-01-03,null,null,null,null,null,null\n" +
		"2024-01-04,182.15,183.09,180.88,181.91,181.18,71983600\n"
	csvFacts, iv, err := LoadCSV(strings.NewReader(csvBody), csv.BarLoadRequest{
		Venue: spec.VenueIDUS, Market: spec.MarketEquity, Board: spec.BoardUS,
		DefaultSymbol: "AAPL", Registry: reg, Interner: interner,
	})
	if err != nil || iv != "1d" || len(csvFacts) != 2 {
		t.Fatalf("LoadCSV failed: iv=%q len=%d err=%v", iv, len(csvFacts), err)
	}
	for _, f := range csvFacts {
		b, ok := f.Bar()
		if !ok || b.Flags&timeline.FactFlagBarVerifiedRaw != 0 {
			t.Fatalf("yahoo LoadCSV must leave FactFlagBarVerifiedRaw unset: %+v", b)
		}
	}

	ts1 := time.Date(2024, 1, 2, 14, 30, 0, 0, time.UTC).Unix()
	ts2 := time.Date(2024, 1, 3, 14, 30, 0, 0, time.UTC).Unix()
	ts3 := time.Date(2024, 1, 4, 14, 30, 0, 0, time.UTC).Unix()
	payload := `{"chart":{"result":[{"timestamp":[` +
		strings.Join([]string{
			"1704205800",
			"1704292200",
			"1704378600",
		}, ",") +
		`],"indicators":{"quote":[{"open":[187.15,null,182.15],"high":[188.44,null,183.09],"low":[183.89,null,180.88],"close":[185.64,null,181.91],"volume":[82488700,null,71983600]}]}}],"error":null}}`
	_ = ts1
	_ = ts2
	_ = ts3

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v8/finance/chart/AAPL" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(payload))
	}))
	defer srv.Close()

	facts, err := FetchDaily(context.Background(), FetchConfig{
		Venue: spec.VenueIDUS, Market: spec.MarketEquity, Board: spec.BoardUS,
		Symbol: "AAPL", From: timeline.MakeDate(2024, time.January, 2), To: timeline.MakeDate(2024, time.January, 4),
		BaseURL: srv.URL, Registry: reg, Interner: interner,
	})
	if err != nil {
		t.Fatalf("FetchDaily: %v", err)
	}
	if len(facts) != 2 {
		t.Fatalf("expected 2 facts, got %d", len(facts))
	}
	b0, _ := facts[0].Bar()
	b1, _ := facts[1].Bar()
	wantClose0, _ := fixed.ParseInt128("185.64")
	if b0.Close != wantClose0 || b1.PrevClose != wantClose0 {
		t.Fatalf("unexpected bars or PrevClose: b0=%+v b1=%+v", b0, b1)
	}
	if b0.Flags&timeline.FactFlagBarVerifiedRaw != 0 || b1.Flags&timeline.FactFlagBarVerifiedRaw != 0 {
		t.Fatalf("FetchDaily must leave FactFlagBarVerifiedRaw unset")
	}

	if _, err := FetchDaily(context.Background(), FetchConfig{
		Venue: spec.VenueIDUS, Market: spec.MarketEquity, Board: spec.BoardUS,
		Symbol: "AAPL", BaseURL: "http://query1.finance.yahoo.com", Registry: reg, Interner: interner,
	}); !errors.Is(err, venuehttp.ErrInsecureScheme) {
		t.Fatalf("expected ErrInsecureScheme for non-loopback http, got %v", err)
	}

	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://example.com", http.StatusFound)
	}))
	defer redirSrv.Close()
	if _, err := FetchDaily(context.Background(), FetchConfig{
		Venue: spec.VenueIDUS, Market: spec.MarketEquity, Board: spec.BoardUS,
		Symbol: "AAPL", BaseURL: redirSrv.URL, Client: redirSrv.Client(), Registry: reg, Interner: interner,
	}); !errors.Is(err, ErrFetchFailed) {
		t.Fatalf("expected redirect refusal error, got %v", err)
	}
}
