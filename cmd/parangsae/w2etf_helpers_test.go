package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var w2etfMultiAsset = []string{"069500", "101280", "114260", "130680", "132030", "133690", "136340", "138230", "143850", "148070", "192090", "195930"}

var w2etfSectors = []string{"091160", "091170", "091180", "102960", "102970", "117460", "117680", "117700", "140700", "140710"}

const w2etfCash = "153130"

type w2etfStrategyCase struct {
	key    string
	assets []string
}

func w2etfCases() []w2etfStrategyCase {
	return []w2etfStrategyCase{
		{"etf_equal_weight", w2etfMultiAsset},
		{"etf_risk_parity_v2", w2etfMultiAsset},
		{"etf_tsmom_12_1", w2etfMultiAsset},
		{"etf_trend_10m", w2etfMultiAsset},
		{"etf_relative_strength", w2etfMultiAsset},
		{"etf_sector_mom_12_1", w2etfSectors},
		{"etf_sector_lowvol", w2etfSectors},
		{"etf_sector_reversal_1m", w2etfSectors},
	}
}

func (c w2etfStrategyCase) streamSymbols() []string {
	return append(append([]string(nil), c.assets...), w2etfCash)
}

type w2etfPath func(session int, d timeline.Date) int64

type w2etfStream struct {
	wp9Facts
	volume int64
}

func (w *w2etfStream) addBar(sym string, d timeline.Date, closeWon, prevWon int64) {
	w.addBarOf(spec.MarketETF, sym, d, closeWon, prevWon)
}

func (w *w2etfStream) addBarOf(mkt spec.MarketType, sym string, d timeline.Date, closeWon, prevWon int64) {
	us := int64(d.KSTMarketCloseMicros())
	key := w.internKRX(sym, mkt)
	w.facts = append(w.facts, timeline.NewBarFact(w.nextTS(us, us), key, timeline.BarPayload{
		Symbol:    sym,
		Date:      d,
		Open:      wp9Px(prevWon),
		High:      wp9Px(max(prevWon, closeWon)),
		Low:       wp9Px(min(prevWon, closeWon)),
		Close:     wp9Px(closeWon),
		PrevClose: wp9Px(prevWon),
		Volume:    wp9Qty(w.volume),
		Flags:     timeline.FactFlagBarVerifiedRaw,
	}))
}

func (w *w2etfStream) addSeries(sym string, days []timeline.Date, path w2etfPath) {
	prev := path(0, days[0])
	for i, d := range days {
		cur := path(i, d)
		w.addBar(sym, d, cur, prev)
		prev = cur
	}
}

func w2etfFlat(won int64) w2etfPath {
	return func(int, timeline.Date) int64 { return won }
}

func w2etfRegistry(t testing.TB) *spec.Registry {
	t.Helper()
	dir := t.TempDir()
	venuesRaw, err := os.ReadFile("../../spec/markets/venues.json")
	if err != nil {
		t.Fatal(err)
	}
	listingsRaw, err := os.ReadFile("../../spec/markets/listings.json")
	if err != nil {
		t.Fatal(err)
	}
	instrumentsRaw, err := os.ReadFile("../../spec/markets/instruments.json")
	if err != nil {
		t.Fatal(err)
	}
	vPatched := strings.Replace(string(venuesRaw), "\"KRW\": 300", "\"KRW\": 0", 1)
	lPatched := strings.ReplaceAll(string(listingsRaw), "2013-01-01T00:00:00Z", "2000-01-01T00:00:00Z")
	if err := os.WriteFile(filepath.Join(dir, "venues.json"), []byte(vPatched), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "listings.json"), []byte(lPatched), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "instruments.json"), instrumentsRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	reg, err := spec.LoadRegistry(dir)
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

func w2etfConfig(t testing.TB, interner spec.InstrumentInterner, partBps int64, sink runtime.TelemetrySink) runtime.RunConfig {
	t.Helper()
	cfg := wp9CourtConfig(t, interner, sink)
	cfg.Registry = w2etfRegistry(t)
	cfg.LiquidityPolicy = spec.LiquidityVolumeCap
	cfg.MaxParticipationBps = fixed.MustBps(partBps)
	return cfg
}

func w2etfStrategy(t *testing.T, key string) runtime.Strategy {
	t.Helper()
	desc, ok := lookupStrategyByCLIKey(key)
	if !ok || desc.Factory == nil {
		t.Fatalf("unknown strategy %q", key)
	}
	return desc.Factory()
}

func w2etfRun(t *testing.T, key string, w *w2etfStream, partBps int64) (runtime.RunResult, *wp9Telemetry) {
	t.Helper()
	src, meta := w.factSource()
	tel := newWP9Telemetry()
	res, err := runtime.Run(context.Background(), w2etfConfig(t, meta.Interner, partBps, tel), src, w2etfStrategy(t, key))
	if err != nil {
		t.Fatal(err)
	}
	return res, tel
}

func w2etfHoldings(tel *wp9Telemetry) map[string]int64 {
	out := make(map[string]int64)
	for sym, q := range tel.Positions() {
		w, err := q.WholeInt64()
		if err == nil && w != 0 {
			out[sym] = w
		}
	}
	return out
}

func w2etfHoldingsAfter(tel *wp9Telemetry, d timeline.Date) map[string]int64 {
	out := make(map[string]int64)
	for _, f := range tel.Fills {
		if f.Date.After(d) {
			break
		}
		w, _ := f.Qty.WholeInt64()
		if f.Side == spec.SideBuy {
			out[f.Symbol] += w
			continue
		}
		if out[f.Symbol] -= w; out[f.Symbol] == 0 {
			delete(out, f.Symbol)
		}
	}
	return out
}

type w2etfIntentDecision struct {
	AvailUs int64
	Intents []runtime.Intent
}

type w2etfCapture struct {
	inner     runtime.Strategy
	decisions []w2etfIntentDecision
}

func (c *w2etfCapture) OnFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	return c.inner.OnFact(ev, view)
}
func (c *w2etfCapture) OnWarmupFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	return c.inner.OnWarmupFact(ev, view)
}
func (c *w2etfCapture) Ready() bool           { return c.inner.Ready() }
func (c *w2etfCapture) CanonicalSpec() string { return c.inner.CanonicalSpec() }
func (c *w2etfCapture) Snapshot() ([]byte, error) {
	return c.inner.Snapshot()
}
func (c *w2etfCapture) Restore(b []byte) error { return c.inner.Restore(b) }
func (c *w2etfCapture) OnDecision(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
	intents, err := c.inner.OnDecision(availUs, view)
	if len(intents) > 0 {
		cp := make([]runtime.Intent, len(intents))
		copy(cp, intents)
		c.decisions = append(c.decisions, w2etfIntentDecision{AvailUs: availUs, Intents: cp})
	}
	return intents, err
}

func w2etfRunCap(t *testing.T, key string, w *w2etfStream, partBps int64) (runtime.RunResult, *wp9Telemetry, *w2etfCapture) {
	t.Helper()
	src, meta := w.factSource()
	tel := newWP9Telemetry()
	cap := &w2etfCapture{inner: w2etfStrategy(t, key)}
	res, err := runtime.Run(context.Background(), w2etfConfig(t, meta.Interner, partBps, tel), src, cap)
	if err != nil {
		t.Fatal(err)
	}
	return res, tel, cap
}

func w2etfCapDecisionDates(cap *w2etfCapture) []string {
	var out []string
	for _, d := range cap.decisions {
		out = append(out, timeline.DateFromKSTMicros(timeline.UtcMicros(d.AvailUs)).ISO())
	}
	return out
}
