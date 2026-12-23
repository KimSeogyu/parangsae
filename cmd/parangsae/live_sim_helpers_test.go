package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const simTestQuotationsPrefix = "GET /uapi/domestic-stock/v1/quotations/"

type simQuoteServer struct {
	srv        *httptest.Server
	mu         sync.Mutex
	now        time.Time
	dual       map[string][]kis.DualDailyBar
	lateFactor map[string]time.Time
	onChart    func(query url.Values)
	requests   []string
}

func newSimQuoteServer(t *testing.T, dual map[string][]kis.DualDailyBar) *simQuoteServer {
	t.Helper()
	q := &simQuoteServer{dual: dual}
	q.srv = httptest.NewServer(http.HandlerFunc(q.serve))
	t.Cleanup(q.srv.Close)
	return q
}

func (q *simQuoteServer) serve(w http.ResponseWriter, r *http.Request) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.requests = append(q.requests, r.Method+" "+r.URL.Path)
	switch r.URL.Path {
	case "/oauth2/tokenP":
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "sim-token", "expires_in": 3600})
	case "/uapi/domestic-stock/v1/quotations/inquire-price":
		q.serveSpot(w, r.URL.Query().Get("FID_INPUT_ISCD"))
	case "/uapi/domestic-stock/v1/quotations/inquire-daily-itemchartprice":
		q.serveChart(w, r)
	default:
		w.WriteHeader(http.StatusTeapot)
	}
}

func (q *simQuoteServer) visible(symbol string) []kis.DualDailyBar {
	today := timeline.DateFromKSTMicros(timeline.UtcMicros(q.now.UnixMicro()))
	opened := !q.now.Before(wp8bKST(today, 9, 0, 0))
	closed := !q.now.Before(wp8bKST(today, 15, 30, 0))
	var out []kis.DualDailyBar
	for _, db := range q.dual[symbol] {
		if db.Bar.Date.After(today) || (db.Bar.Date == today && !opened) {
			continue
		}
		if q.now.Before(q.lateFactor[symbol]) {
			db.AdjClose = db.Bar.RawClose
		}
		if db.Bar.Date == today && !closed && !db.Bar.Volume.IsZero() {
			adj, err := fixed.MulDivTrunc(db.AdjClose.Ticks(), db.Bar.RawOpen.Ticks(), db.Bar.RawClose.Ticks())
			if err != nil {
				panic(err)
			}
			db.AdjClose, db.Bar.RawClose = wp9Px(adj/fixed.Scale), db.Bar.RawOpen
		}
		out = append(out, db)
	}
	return out
}

func (q *simQuoteServer) serveSpot(w http.ResponseWriter, symbol string) {
	rows := q.visible(symbol)
	if len(rows) == 0 {
		_ = json.NewEncoder(w).Encode(map[string]any{"rt_cd": "1", "msg1": "no such symbol"})
		return
	}
	last := rows[len(rows)-1]
	won := last.Bar.RawClose.Ticks() / fixed.Scale
	_ = json.NewEncoder(w).Encode(map[string]any{"rt_cd": "0", "output": map[string]string{
		"rprs_mrkt_kor_name": "ETF", "iscd_stat_cls_code": "55", "stck_prpr": fmt.Sprint(won), "stck_mxpr": fmt.Sprint(won * 13 / 10),
		"stck_llam": fmt.Sprint(won * 7 / 10), "acml_vol": fmt.Sprint(last.Bar.Volume.WholeInt()),
	}})
}

func (q *simQuoteServer) serveChart(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	if q.onChart != nil {
		q.onChart(query)
	}
	rows := q.visible(query.Get("FID_INPUT_ISCD"))
	slices.Reverse(rows)
	out := make([]map[string]string, 0, 100)
	for _, db := range rows {
		day := db.Bar.Date.Compact()
		if day < query.Get("FID_INPUT_DATE_1") || day > query.Get("FID_INPUT_DATE_2") || len(out) == 100 {
			continue
		}
		open, high, low, closing := db.Bar.RawOpen, db.Bar.RawHigh, db.Bar.RawLow, db.Bar.RawClose
		if query.Get("FID_ORG_ADJ_PRC") == "0" {
			open, high, low, closing = db.AdjClose, db.AdjClose, db.AdjClose, db.AdjClose
		}
		text := func(p fixed.Price) string { return fmt.Sprint(p.Ticks() / fixed.Scale) }
		out = append(out, map[string]string{
			"stck_bsop_date": day, "stck_oprc": text(open), "stck_hgpr": text(high), "stck_lwpr": text(low), "stck_clpr": text(closing),
			"acml_vol": fmt.Sprint(db.Bar.Volume.WholeInt()),
		})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"rt_cd": "0", "output2": out})
}

func (q *simQuoteServer) requireQuotesOnly(t *testing.T) {
	t.Helper()
	q.mu.Lock()
	defer q.mu.Unlock()
	quotes := 0
	for _, line := range q.requests {
		if strings.Contains(line, "/trading/") {
			t.Fatalf("simulated mode reached the trading API: %s", line)
		}
		if strings.HasPrefix(line, simTestQuotationsPrefix) {
			quotes++
		} else if line != "POST /oauth2/tokenP" {
			t.Fatalf("simulated mode sent an unexpected request: %s", line)
		}
	}
	if quotes == 0 {
		t.Fatal("no quotation request was recorded, so the check proves nothing")
	}
}

type simRun struct {
	*liveTestHost
	t        *testing.T
	quotes   *simQuoteServer
	dir      string
	strategy string
	universe []liveUniverseMember
}

func newSimRun(t *testing.T, strategy string, dual map[string][]kis.DualDailyBar) *simRun {
	t.Helper()
	host := newLiveTestHost(wp8bProductionSessionWindows)
	for _, paperOnly := range []string{"KIS_PAPER_APP_KEY", "KIS_PAPER_APP_SECRET", "KIS_PAPER_ACCOUNT_NO"} {
		delete(host.creds, paperOnly)
	}
	return &simRun{
		liveTestHost: host, t: t, quotes: newSimQuoteServer(t, dual), dir: t.TempDir(), strategy: strategy,
		universe: w2etfUniverseMembers(w2etfStrategyCase{strategy, w2etfMultiAsset}),
	}
}

func (r *simRun) path(name string) string { return filepath.Join(r.dir, name) }

func (r *simRun) args(extra ...string) []string {
	return append([]string{
		"live", "--mode=sim", "--strategy=" + r.strategy, "--universe=" + wp8bUniverseFlag(r.universe),
		"--sim-account=" + r.path("account.json"), "--wal=" + r.path("orders.wal.jsonl"), "--ledger-state=" + r.path("ledger.json"),
		"--cache-dir=" + r.path("docs"), "--kis-base-url=" + r.quotes.srv.URL, "--poll-timeout=2m", "--cash-tolerance-krw=0", "--once",
	}, extra...)
}

func (r *simRun) at(d timeline.Date, hh, mm int, extra ...string) (int, string) {
	r.t.Helper()
	now := wp8bKST(d, hh, mm, 0)
	r.quotes.mu.Lock()
	r.quotes.now = now
	r.quotes.mu.Unlock()
	return r.runAt(r.t, now, r.args(extra...))
}

func (r *simRun) mustAt(d timeline.Date, hh, mm int, extra ...string) string {
	r.t.Helper()
	rc, out := r.at(d, hh, mm, extra...)
	if rc != 0 {
		r.t.Fatalf("run at %s %02d:%02d rc=%d\n%s", d.ISO(), hh, mm, rc, out)
	}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if !strings.Contains(line, "\"simulated\":true") {
			r.t.Fatalf("a log line does not say that the run is simulated: %s", line)
		}
	}
	if !strings.Contains(out, "\"msg\":\"startup reconciliation passed\",\"simulated\":true,\"mode\":\"sim\"") {
		r.t.Fatalf("run at %s %02d:%02d did not reconcile\n%s", d.ISO(), hh, mm, out)
	}
	return out
}

type simAccountOrder struct {
	ClientOrderID string        `json:"client_order_id"`
	Symbol        string        `json:"symbol"`
	Side          int           `json:"side"`
	Session       timeline.Date `json:"session"`
	QtyTicks      int64         `json:"qty_ticks"`
	LimitTicks    int64         `json:"limit_price_ticks"`
	State         string        `json:"state"`
	EndReason     string        `json:"end_reason"`
	Fill          struct {
		QtyTicks   int64 `json:"qty_ticks"`
		PriceTicks int64 `json:"price_ticks"`
		FeeTicks   int64 `json:"fee_ticks"`
		TaxTicks   int64 `json:"tax_ticks"`
	} `json:"fill"`
}

type simAccountFile struct {
	CashTicks int64 `json:"cash_ticks"`
	Holdings  map[string]struct {
		QtyTicks int64 `json:"qty_ticks"`
	} `json:"holdings"`
	Orders []simAccountOrder `json:"orders"`
}

func (r *simRun) account() simAccountFile {
	r.t.Helper()
	raw, err := os.ReadFile(r.path("account.json"))
	if err != nil {
		r.t.Fatal(err)
	}
	var out simAccountFile
	if err := json.Unmarshal(raw, &out); err != nil {
		r.t.Fatal(err)
	}
	return out
}

func (r *simRun) ordersOf(session timeline.Date) []simAccountOrder {
	r.t.Helper()
	var out []simAccountOrder
	for _, o := range r.account().Orders {
		if o.Session == session {
			out = append(out, o)
		}
	}
	return out
}

func simTestDual(strategy string, last timeline.Date, sessions int, adjustments ...w2etfAdjustment) map[string][]kis.DualDailyBar {
	return w2etfDualBars(w2etfStrategyCase{strategy, w2etfMultiAsset}, wp8bSessionsEndingAt(last, sessions), adjustments)
}

func nextKRXSession(d timeline.Date) timeline.Date { return instrument.AddKRXTradingDays(d, 1) }
