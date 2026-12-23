package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type wp8bPricePath struct {
	member  liveUniverseMember
	baseWon int64
	stepBps func(i int) int64
}

func wp8bSessionsEndingAt(last timeline.Date, n int) []timeline.Date {
	out := make([]timeline.Date, n)
	d := instrument.PrevOrSameKRXTradingDay(last)
	for i := n - 1; i >= 0; i-- {
		out[i] = d
		d = instrument.AddKRXTradingDays(d, -1)
	}
	return out
}

func wp8bSnapTick(won int64, mkt instrument.Market, d timeline.Date) fixed.Price {
	for w := won; w > 0; w-- {
		px, err := fixed.PriceFromInt(w)
		if err == nil && instrument.IsOnKRXTickGrid(px, mkt, d) {
			return px
		}
	}
	panic(fmt.Sprintf("no KRX tick at or below %d", won))
}

func wp8bBuyLimitWon(spotWon int64, mkt instrument.Market, d timeline.Date) int64 {
	return wp8bSnapTick(spotWon*101/100, mkt, d).Ticks() / fixed.Scale
}

func wp8bSynthBars(paths []wp8bPricePath, days []timeline.Date) map[string][]pit.MarketBar {
	vol, _ := fixed.QtyFromInt(10_000_000)
	out := make(map[string][]pit.MarketBar, len(paths))
	for _, p := range paths {
		closeWon := p.baseWon
		var prev fixed.Price
		for i, d := range days {
			if i > 0 {
				closeWon = closeWon * (10_000 + p.stepBps(i)) / 10_000
			}
			cl := wp8bSnapTick(closeWon, p.member.market, d)
			op := cl
			if !prev.IsZero() {
				op = wp8bSnapTick(prev.Ticks()/fixed.Scale, p.member.market, d)
			}
			hiWon := max(op.Ticks(), cl.Ticks()) / fixed.Scale
			loWon := min(op.Ticks(), cl.Ticks()) / fixed.Scale
			hi := wp8bSnapTick(hiWon*101/100, p.member.market, d)
			if hi.Ticks() < max(op.Ticks(), cl.Ticks()) {
				hi = wp8bSnapTick(hiWon, p.member.market, d)
			}
			lo := wp8bSnapTick(loWon*99/100, p.member.market, d)
			out[p.member.symbol] = append(out[p.member.symbol], pit.MarketBar{
				Date: d, Symbol: p.member.symbol, Market: p.member.market,
				RawOpen: op, RawHigh: hi, RawLow: lo, RawClose: cl, PrevClose: prev,
				Volume: vol, VerifiedRaw: true,
			})
			prev = cl
		}
	}
	return out
}

func wp8bETFUniverse() []liveUniverseMember {
	return []liveUniverseMember{
		{symbol: "069500", market: instrument.MarketKRXETF},
		{symbol: "114800", market: instrument.MarketKRXETF},
		{symbol: "132030", market: instrument.MarketKRXETF},
		{symbol: "148070", market: instrument.MarketKRXETF},
		{symbol: "360750", market: instrument.MarketKRXETF},
	}
}

func wp8bStockUniverse() []liveUniverseMember {
	return []liveUniverseMember{
		{symbol: "000660", market: instrument.MarketKRXKOSPI},
		{symbol: "005380", market: instrument.MarketKRXKOSPI},
		{symbol: "005930", market: instrument.MarketKRXKOSPI},
		{symbol: "035420", market: instrument.MarketKRXKOSPI},
		{symbol: "051910", market: instrument.MarketKRXKOSPI},
	}
}

func wp8bUniverseFlag(u []liveUniverseMember) string {
	parts := make([]string, len(u))
	for i, m := range u {
		mkt, err := FormatMarket(m.market)
		if err != nil {
			panic(err)
		}
		parts[i] = m.symbol + ":" + mkt
	}
	return strings.Join(parts, ",")
}

func wp8bWiggle(i int) int64 { return int64(i%3-1) * 45 }

func wp8bRegimePaths(u []liveUniverseMember) []wp8bPricePath {
	return []wp8bPricePath{
		{member: u[0], baseWon: 30_000, stepBps: func(i int) int64 {
			switch {
			case i == 40:
				return -950
			case i < 40:
				return 70 + wp8bWiggle(i)
			default:
				return 90 + wp8bWiggle(i)
			}
		}},
		{member: u[1], baseWon: 4_000, stepBps: func(i int) int64 {
			if i%2 == 0 {
				return 130
			}
			return -140
		}},
		{member: u[2], baseWon: 12_000, stepBps: func(i int) int64 { return 35 + wp8bWiggle(i) }},
		{member: u[3], baseWon: 110_000, stepBps: func(i int) int64 { return -25 + wp8bWiggle(i) }},
		{member: u[4], baseWon: 15_000, stepBps: func(i int) int64 {
			switch {
			case i == 33:
				return -1100
			case i < 28:
				return 110 + wp8bWiggle(i)
			case i < 44:
				return -95 + wp8bWiggle(i)
			default:
				return 55 + wp8bWiggle(i)
			}
		}},
	}
}

func wp8bTrendPaths(u []liveUniverseMember) []wp8bPricePath {
	out := make([]wp8bPricePath, len(u))
	for k, m := range u {
		drift := int64(15 + 20*k)
		out[k] = wp8bPricePath{member: m, baseWon: int64(20_000 + 9_000*k), stepBps: func(i int) int64 { return drift + wp8bWiggle(i+k) }}
	}
	return out
}

type wp8bBarFeed struct {
	mu    sync.Mutex
	bars  map[string][]pit.MarketBar
	calls int
}

func (f *wp8bBarFeed) FetchDailyDualOHLCV(_ context.Context, req kis.DualOHLCVRequest) ([]kis.DualDailyBar, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	var out []kis.DualDailyBar
	for _, b := range f.bars[req.Symbol] {
		if b.Market != req.Market {
			return nil, fmt.Errorf("wp8b bar feed: %s requested as market %d, stored as %d", req.Symbol, req.Market, b.Market)
		}
		if b.Date.Before(req.FromDate) || b.Date.After(req.ToDate) {
			continue
		}
		out = append(out, kis.DualDailyBar{Bar: b, AdjClose: b.RawClose})
	}
	return out, nil
}

func wp8bCourtFacts(bars map[string][]pit.MarketBar) []timeline.Fact {
	syms := make([]string, 0, len(bars))
	for sym := range bars {
		syms = append(syms, sym)
	}
	sort.Strings(syms)
	var facts []timeline.Fact
	var seq uint64
	for _, sym := range syms {
		for _, b := range bars[sym] {
			us := b.Date.KSTMarketCloseMicros()
			seq++
			facts = append(facts, timeline.Fact{
				TS:  timeline.Timestamps{Event: timeline.NewEventTs(us), Available: timeline.NewAvailableTs(us), Received: timeline.NewReceivedTs(us)},
				Seq: seq, Symbol: sym, Kind: timeline.FactBar, Payload: b,
			})
		}
	}
	return facts
}

func wp8bCourtRun(t *testing.T, key string, bars map[string][]pit.MarketBar, initCash fixed.Cash, costMkt instrument.Market) (*engine.RunResult, *wp8bCourtRecorder) {
	t.Helper()
	stream, err := timeline.NewStream(wp8bCourtFacts(bars))
	if err != nil {
		t.Fatal(err)
	}
	factory, err := resolveStrategyFactory(key)
	if err != nil {
		t.Fatal(err)
	}
	rec := &wp8bCourtRecorder{inner: factory()}
	res, err := engine.Run(stream, rec, engine.RunConfig{
		Mode:          execution.ModeBacktest,
		InitialCash:   initCash,
		Costs:         instrument.DefaultKRXSchedule(costMkt),
		FillDelayBars: 1,
		Accounting:    ledger.AccountingFIFO,
	})
	if err != nil {
		t.Fatal(err)
	}
	return res, rec
}

func wp8bCourtLedgerAt(t *testing.T, res *engine.RunResult, initCash fixed.Cash, days []timeline.Date, upTo timeline.Date) *ledger.Ledger {
	t.Helper()
	led := ledger.New(initCash, ledger.AccountingFIFO)
	fi := 0
	for _, d := range days {
		if d.After(upTo) {
			break
		}
		if err := led.SettlePending(d); err != nil {
			t.Fatal(err)
		}
		us := d.KSTMarketCloseMicros()
		for fi < len(res.Fills) && res.FillDecisionTimes[fi].Micros() <= us {
			if err := led.ApplyFill(res.Fills[fi]); err != nil {
				t.Fatal(err)
			}
			fi++
		}
	}
	return led
}

func wp8bOrderKey(sym string, side ledger.Side, qty fixed.Qty, tif execution.TimeInForce, reduceOnly bool) string {
	return fmt.Sprintf("%s/side=%d/qty=%d/tif=%d/reduce=%v", sym, side, qty.WholeInt(), tif, reduceOnly)
}

func wp8bCourtOrdersOn(rec *wp8bCourtRecorder, d timeline.Date) []string {
	var out []string
	for _, o := range rec.orders {
		if o.date == d {
			out = append(out, wp8bOrderKey(o.req.Symbol, o.req.Side, o.req.Qty, o.req.TIF, o.req.ReduceOnly))
		}
	}
	sort.Strings(out)
	return out
}

func wp8bBookOrders(st *liveAdapterState) []string {
	if st == nil {
		return nil
	}
	var out []string
	for _, o := range st.book {
		out = append(out, wp8bOrderKey(o.symbol, o.side, o.qty, o.tif, o.reduceOnly))
	}
	sort.Strings(out)
	return out
}

func newWP8bAdapterRunner(t *testing.T, v *wp8bVenue, f wp8bLiveFiles, key string, universe []liveUniverseMember, bars liveBarProvider, kisURL string) *wp8bClockedRunner {
	t.Helper()
	c := newWP8bClockedRunner(t, v, f)
	name, factory, err := resolveLiveAdapterStrategy(key)
	if err != nil {
		t.Fatal(err)
	}
	if kisURL != "" {
		kc, kErr := kis.NewClient(kis.Config{AppKey: "wp8b-key", AppSecret: "wp8b-secret", AccountNo: "50123456-01", Mode: execution.ModePaper, BaseURL: kisURL, TokenCachePath: f.tokPath})
		if kErr != nil {
			t.Fatal(kErr)
		}
		g, gErr := execution.NewGuardedExecutor(kc, execution.LiveSafetyFlags{Mode: execution.ModePaper, MaxOrderKRW: c.runner.maxOrderKRW}, c.wal)
		if gErr != nil {
			t.Fatal(gErr)
		}
		g.SetClock(func() timeline.UtcMicros { return c.nowUs })
		c.guard = g
		c.runner.guard = g
		c.runner.quotes = kc
		if bars == nil {
			bars = kc
		}
	}
	c.runner.strategyName = name
	c.runner.parser = nil
	c.runner.detailTypes = nil
	c.runner.dart = nil
	c.runner.adapter = &liveAdapterConfig{factory: factory, universe: universe, bars: bars}
	return c
}

type wp8bChartVenue struct {
	v          *wp8bVenue
	srv        *httptest.Server
	mu         sync.Mutex
	bars       map[string][]pit.MarketBar
	rejectNext int
	rejected   []map[string]string
	chartCalls int
	onOrder    func()
}

func newWP8bChartVenue(t *testing.T, v *wp8bVenue, bars map[string][]pit.MarketBar) *wp8bChartVenue {
	t.Helper()
	c := &wp8bChartVenue{v: v, bars: bars}
	c.srv = httptest.NewServer(http.HandlerFunc(c.serve))
	t.Cleanup(c.srv.Close)
	return c
}

func (c *wp8bChartVenue) serve(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/uapi/domestic-stock/v1/quotations/inquire-daily-itemchartprice":
		q := r.URL.Query()
		from, fErr := timeline.ParseDate(q.Get("FID_INPUT_DATE_1"))
		to, tErr := timeline.ParseDate(q.Get("FID_INPUT_DATE_2"))
		if fErr != nil || tErr != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		c.mu.Lock()
		c.chartCalls++
		src := c.bars[q.Get("FID_INPUT_ISCD")]
		c.mu.Unlock()
		var rows []map[string]string
		for i := len(src) - 1; i >= 0 && len(rows) < 100; i-- {
			b := src[i]
			if b.Date.Before(from) || b.Date.After(to) {
				continue
			}
			rows = append(rows, map[string]string{
				"stck_bsop_date": b.Date.Compact(),
				"stck_oprc":      fmt.Sprintf("%d", b.RawOpen.Ticks()/fixed.Scale),
				"stck_hgpr":      fmt.Sprintf("%d", b.RawHigh.Ticks()/fixed.Scale),
				"stck_lwpr":      fmt.Sprintf("%d", b.RawLow.Ticks()/fixed.Scale),
				"stck_clpr":      fmt.Sprintf("%d", b.RawClose.Ticks()/fixed.Scale),
				"acml_vol":       fmt.Sprintf("%d", b.Volume.WholeInt()),
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"rt_cd": "0", "msg1": "OK", "output2": rows})
	case "/uapi/domestic-stock/v1/trading/order-cash":
		c.mu.Lock()
		reject := c.rejectNext > 0
		if reject {
			c.rejectNext--
		}
		hook := c.onOrder
		c.mu.Unlock()
		if hook != nil {
			hook()
		}
		if !reject {
			c.v.serve(w, r)
			return
		}
		var payload map[string]string
		_ = json.NewDecoder(r.Body).Decode(&payload)
		c.mu.Lock()
		c.rejected = append(c.rejected, payload)
		c.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"rt_cd": "1", "msg_cd": "APBK0919", "msg1": "synthetic definitive order reject"})
	default:
		c.v.serve(w, r)
	}
}

func (c *wp8bChartVenue) setRejectNext(n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rejectNext = n
}

func (c *wp8bChartVenue) rejectedCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.rejected)
}

func (v *wp8bVenue) posts() []map[string]string {
	v.mu.Lock()
	defer v.mu.Unlock()
	out := make([]map[string]string, len(v.orderPosts))
	copy(out, v.orderPosts)
	return out
}

func wp8bRunAt(t *testing.T, at time.Time, args []string) (int, string) {
	t.Helper()
	return wp8bRunWithClock(t, func() time.Time { return at }, args)
}

func wp8bRunWithClock(t *testing.T, now func() time.Time, args []string) (int, string) {
	t.Helper()
	if len(args) == 0 || args[0] != "live" {
		t.Fatalf("wp8bRunAt drives the live subcommand, got %v", args)
	}
	f, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = f
	rc := runLiveWithClock(args[1:], now)
	os.Stdout = old
	_ = f.Close()
	b, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return rc, string(b)
}

func (f wp8bLiveFiles) adapterArgs(kisURL, strategy string, universe []liveUniverseMember, extra ...string) []string {
	out := []string{
		"live",
		"--mode=paper",
		"--strategy=" + strategy,
		"--universe=" + wp8bUniverseFlag(universe),
		"--wal=" + f.wal,
		"--ledger-state=" + f.ledger,
		"--cache-dir=" + f.cache,
		"--kis-base-url=" + kisURL,
		"--once",
	}
	return append(out, extra...)
}

func wp8bPreSubmitIntents(t *testing.T, walPath string) []string {
	t.Helper()
	w, err := execution.OpenWAL(walPath)
	if err != nil {
		t.Fatalf("reopen WAL %s: %v", walPath, err)
	}
	defer func() { _ = w.Close() }()
	return wp8bPreSubmitIntentsOf(w)
}

func wp8bPreSubmitIntentsOf(w *execution.WAL) []string {
	var out []string
	for _, rec := range w.Records() {
		if rec.Kind == "PRE_SUBMIT" {
			out = append(out, rec.IntentID)
		}
	}
	return out
}

type wp8bBudgetFeed struct {
	inner     *wp8bBarFeed
	mu        sync.Mutex
	budget    int
	perSymbol map[string]int
}

func (f *wp8bBudgetFeed) setBudget(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.budget = n
}

func (f *wp8bBudgetFeed) FetchDailyDualOHLCV(ctx context.Context, req kis.DualOHLCVRequest) ([]kis.DualDailyBar, error) {
	f.mu.Lock()
	if f.budget <= 0 {
		f.mu.Unlock()
		return nil, context.DeadlineExceeded
	}
	f.budget--
	if f.perSymbol == nil {
		f.perSymbol = make(map[string]int)
	}
	f.perSymbol[req.Symbol]++
	f.mu.Unlock()
	return f.inner.FetchDailyDualOHLCV(ctx, req)
}

func (v *wp8bVenue) fillAllOpenAt(closeWon map[string]int64) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, row := range v.ccldRows {
		if row["cncl_yn"] != "N" || row["rmn_qty"] == "0" {
			continue
		}
		var qty int64
		_, _ = fmt.Sscanf(row["ord_qty"], "%d", &qty)
		px := closeWon[row["pdno"]]
		row["tot_ccld_qty"] = fmt.Sprintf("%d", qty)
		row["tot_ccld_amt"] = fmt.Sprintf("%d", qty*px)
		row["rmn_qty"] = "0"
		row["avg_prvs"] = fmt.Sprintf("%d", px)
	}
}
