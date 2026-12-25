package main

import (
	"context"
	"slices"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/event/codec"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/storage/parquet"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func wp9Px(v int64) fixed.Int128 {
	p, err := fixed.Int128FromInt(v)
	if err != nil {
		panic(err)
	}
	return p
}

func wp9Qty(v int64) fixed.Int128 {
	q, err := fixed.Int128FromInt(v)
	if err != nil {
		panic(err)
	}
	return q
}

func wp9Date(raw string) timeline.Date {
	d, err := timeline.ParseDate(raw)
	if err != nil {
		panic(err)
	}
	return d
}

func wp9KRXCal() spec.Calendar {
	cal, err := spec.CalendarByName("KRX")
	if err != nil {
		panic(err)
	}
	return cal
}

func wp9KRXRealm() spec.Realm {
	return spec.Realm{Env: spec.EnvBacktest, VenueID: spec.VenueIDKRX, AccountID: "default"}
}

func wp9Registry(t testing.TB) *spec.Registry {
	t.Helper()
	reg, err := spec.LoadRegistry("../../spec/markets")
	if err != nil {
		t.Fatalf("load registry: %v", err)
	}
	return reg
}

func wp9Sessions(first timeline.Date, n int) []timeline.Date {
	cal := wp9KRXCal()
	d := cal.NextOrSameTradingDay(first)
	out := make([]timeline.Date, 0, n)
	for len(out) < n {
		out = append(out, d)
		d = cal.AddTradingDays(d, 1)
	}
	return out
}

func wp9ISO(dates []timeline.Date) []string {
	out := make([]string, len(dates))
	for i, d := range dates {
		out[i] = d.ISO()
	}
	return out
}

type wp9Facts struct {
	interner spec.MutableInterner
	seq      uint64
	facts    []timeline.Fact
}

func newWP9Facts(t testing.TB) *wp9Facts {
	t.Helper()
	return &wp9Facts{interner: spec.NewMutableInternerFrom(nil)}
}

func (w *wp9Facts) register(sym string, board spec.Board) spec.InstrumentID {
	w.ensureInterner()
	mkt := spec.MarketEquity
	if board == spec.BoardETF {
		mkt = spec.MarketETF
	}
	id := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: mkt, NativeSymbol: sym}
	w.interner.Intern(id, board)
	return id
}

func (w *wp9Facts) ensureInterner() {
	if w.interner == nil {
		w.interner = spec.NewMutableInternerFrom(nil)
	}
}

func (w wp9Facts) clone() wp9Facts {
	cp := w
	cp.facts = slices.Clone(w.facts)
	if w.interner != nil {
		cp.interner = spec.NewMutableInternerFrom(w.interner)
	}
	return cp
}

func wp9KRXID(sym string, mkt spec.MarketType) (spec.InstrumentID, spec.Board) {
	if mkt == spec.MarketETF {
		return spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketETF, NativeSymbol: sym}, spec.BoardETF
	}
	if mkt == "" {
		mkt = spec.MarketEquity
	}
	return spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: mkt, NativeSymbol: sym}, spec.BoardKOSPI
}

func (w *wp9Facts) internKRX(sym string, mkt spec.MarketType) uint32 {
	w.ensureInterner()
	if sym == "" {
		return 0
	}
	id, board := wp9KRXID(sym, mkt)
	return w.interner.Intern(id, board)
}

func (w *wp9Facts) nextTS(eventUs, availUs int64) timeline.Timestamps {
	w.seq++
	return timeline.Timestamps{
		SourceEvent:     eventUs,
		SourceAvailable: availUs,
		LocalReceived:   availUs,
		IngestSeq:       w.seq,
	}
}

func (w *wp9Facts) bar(d timeline.Date, sym string, mkt spec.MarketType, open, closePx, prevClose int64, verified bool) {
	w.sessionBar(d, sym, mkt, 0, open, closePx, prevClose, verified)
}

func (w *wp9Facts) sessionBar(d timeline.Date, sym string, mkt spec.MarketType, extraFlags uint16, open, closePx, prevClose int64, verified bool) {
	us := int64(d.KSTMarketCloseMicros())
	key := w.internKRX(sym, mkt)
	flags := extraFlags
	if verified {
		flags |= timeline.FactFlagBarVerifiedRaw
	}
	w.facts = append(w.facts, timeline.NewBarFact(w.nextTS(us, us), key, timeline.BarPayload{
		Symbol:    sym,
		Date:      d,
		Open:      wp9Px(open),
		High:      wp9Px(max(open, closePx, prevClose)),
		Low:       wp9Px(min(open, closePx, prevClose)),
		Close:     wp9Px(closePx),
		PrevClose: wp9Px(prevClose),
		Volume:    wp9Qty(1_000_000),
		Flags:     flags,
	}))
}

func (w *wp9Facts) flatBars(dates []timeline.Date, sym string, mkt spec.MarketType, px int64) {
	for _, d := range dates {
		w.bar(d, sym, mkt, px, px, px, true)
	}
}

func (w *wp9Facts) disclosure(availUs int64, sym, rcept, supersedes string, detail event.DisclosureDetail) {
	key := w.internKRX(sym, spec.MarketEquity)
	subKind, rawJSON, err := codec.EncodeDisclosure(detail)
	if err != nil {
		panic(err)
	}
	w.facts = append(w.facts, timeline.NewDisclosureFact(
		w.nextTS(availUs, availUs),
		key,
		timeline.DisclosureMeta{RceptNo: rcept, Supersedes: supersedes, SubKind: subKind},
		rawJSON,
	))
}

func (w *wp9Facts) cashDividend(exDate timeline.Date, sym string, mkt spec.MarketType, perShare int64) {
	us := int64(exDate.KSTMarketOpenMicros())
	key := w.internKRX(sym, mkt)
	w.facts = append(w.facts, timeline.NewCorpActionFact(w.nextTS(us, us), key, timeline.CorpActionPayload{
		Kind:         timeline.CorpActionCashDividend,
		CashPerShare: wp9Px(perShare),
	}))
}

func (w *wp9Facts) split(exDate timeline.Date, sym string, mkt spec.MarketType, num, den int64) {
	us := int64(exDate.KSTMarketOpenMicros())
	key := w.internKRX(sym, mkt)
	w.facts = append(w.facts, timeline.NewCorpActionFact(w.nextTS(us, us), key, timeline.CorpActionPayload{
		Kind: timeline.CorpActionSplit,
		Num:  num,
		Den:  den,
	}))
}

func (w *wp9Facts) delist(exDate timeline.Date, sym string, mkt spec.MarketType, cashPerShare int64) {
	us := int64(exDate.KSTMarketOpenMicros())
	key := w.internKRX(sym, mkt)
	w.facts = append(w.facts, timeline.NewCorpActionFact(w.nextTS(us, us), key, timeline.CorpActionPayload{
		Kind:         timeline.CorpActionDelist,
		CashPerShare: wp9Px(cashPerShare),
	}))
}

func (w *wp9Facts) series(d timeline.Date, availUs int64, name string, unit timeline.MetricUnit, value fixed.Int128) {
	w.seriesSym(d, availUs, name, "", unit, value)
}

func (w *wp9Facts) seriesSym(d timeline.Date, availUs int64, name, sym string, unit timeline.MetricUnit, value fixed.Int128) {
	w.facts = append(w.facts, timeline.NewSeriesFact(w.nextTS(availUs, availUs), 0, timeline.SeriesPayload{
		Date:        d,
		Series:      name,
		Symbol:      sym,
		Unit:        unit,
		Value:       value,
		RevisionID:  "eod",
		AvailableTs: availUs,
	}))
}

func (w *wp9Facts) build(assetClass spec.AssetClass, split string) ([]timeline.Fact, forward.ManifestMeta) {
	w.ensureInterner()
	raw := slices.Clone(w.facts)
	barrierTimes := make(map[int64]bool)
	existingBarriers := make(map[int64]bool)
	for _, f := range raw {
		if f.Kind == timeline.FactHorizonWatermark {
			if f.Flags&timeline.FactFlagDecisionBarrier != 0 {
				existingBarriers[f.TS.SourceAvailable] = true
			}
			continue
		}
		barrierTimes[f.TS.SourceAvailable] = true
	}
	seq := w.seq
	for av := range barrierTimes {
		if existingBarriers[av] {
			continue
		}
		seq++
		ts := timeline.Timestamps{SourceEvent: av, SourceAvailable: av, LocalReceived: av, IngestSeq: seq}
		raw = append(raw, timeline.NewHorizonWatermarkFact(ts, 0, true))
	}
	st, err := timeline.NewStream(raw)
	if err != nil {
		panic(err)
	}
	var sorted []timeline.Fact
	if last, ok := st.LastAvailable(); ok {
		for _, cf := range st.CausalSlice(timeline.NewDecisionTime(last.Micros())) {
			sorted = append(sorted, cf.Value())
		}
	}
	meta := wp9SummarizeFacts(sorted, w.interner, assetClass, split)
	return sorted, meta
}

func wp9SummarizeFacts(facts []timeline.Fact, interner spec.InstrumentInterner, assetClass spec.AssetClass, split string) forward.ManifestMeta {
	kindSeen := make(map[timeline.FactKind]bool)
	seriesSeen := make(map[string]bool)
	rceptSeen := make(map[string]bool)
	discKeySeen := make(map[uint32]bool)
	tradableSeen := make(map[uint32]bool)
	var minUs, maxUs int64
	for i, f := range facts {
		if i == 0 || f.TS.SourceAvailable < minUs {
			minUs = f.TS.SourceAvailable
		}
		if i == 0 || f.TS.SourceAvailable > maxUs {
			maxUs = f.TS.SourceAvailable
		}
		kindSeen[f.Kind] = true
		switch f.Kind {
		case timeline.FactBar, timeline.FactQuoteL1, timeline.FactTradeTick, timeline.FactFundingRate:
			if f.InstrumentKey != 0 {
				tradableSeen[f.InstrumentKey] = true
			}
		case timeline.FactSeries:
			if sm, ok := f.SeriesMeta(); ok && sm.Series != "" {
				seriesSeen[sm.Series] = true
			}
		case timeline.FactDisclosure:
			if dm, ok := f.DisclosureMeta(); ok && dm.RceptNo != "" {
				rceptSeen[dm.RceptNo] = true
			}
			if f.InstrumentKey != 0 {
				discKeySeen[f.InstrumentKey] = true
			}
		}
	}
	meta := forward.ManifestMeta{
		Split:       split,
		AssetClass:  assetClass,
		BarInterval: "1d",
		Interner:    interner,
		MinAvailUs:  minUs,
		MaxAvailUs:  maxUs,
	}
	for k := range kindSeen {
		meta.PresentKinds = append(meta.PresentKinds, k)
	}
	for s := range seriesSeen {
		meta.SeriesIDs = append(meta.SeriesIDs, s)
	}
	for r := range rceptSeen {
		meta.DisclosureRceptNos = append(meta.DisclosureRceptNos, r)
	}
	for k := range discKeySeen {
		meta.DisclosureInstrumentKeys = append(meta.DisclosureInstrumentKeys, k)
	}
	for k := range tradableSeen {
		meta.TradableInstrumentKeys = append(meta.TradableInstrumentKeys, k)
	}
	slices.Sort(meta.SeriesIDs)
	slices.Sort(meta.DisclosureRceptNos)
	slices.Sort(meta.DisclosureInstrumentKeys)
	slices.Sort(meta.TradableInstrumentKeys)
	return meta
}

func (w *wp9Facts) memoryFactory() (forward.ManifestMeta, forward.FactIteratorFactory) {
	facts, meta := w.build(spec.AssetKRXEquity, "dev")
	return meta, forward.NewMemoryFactIteratorFactory(facts, meta)
}

func (w *wp9Facts) factSource() (runtime.FactSource, forward.ManifestMeta) {
	_, fac := w.memoryFactory()
	it, openMeta, err := fac.Open("dev", forward.RangeFilter{})
	if err != nil {
		panic(err)
	}
	return it, openMeta
}

func (w *wp9Facts) parquetManifest(t testing.TB, dir, manifestPath, split string, assetClass spec.AssetClass) string {
	t.Helper()
	facts, meta := w.build(assetClass, "dev")
	mem := forward.NewMemoryFactIteratorFactory(facts, meta)
	it, _, err := mem.Open("dev", forward.RangeFilter{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = it.Close() }()
	wm := parquet.WriteMeta{
		Split:       split,
		AssetClass:  assetClass,
		BarInterval: "1d",
		Interner:    w.interner,
	}
	if split == "holdout" {
		wm.HoldoutStart = "2025-01-01"
		wm.HoldoutEnd = "2026-12-31"
	}
	if _, err := parquet.WriteDatasetStream(dir, manifestPath, wm, it); err != nil {
		t.Fatalf("write parquet manifest: %v", err)
	}
	return manifestPath
}

type wp9Fill struct {
	AvailUs int64
	Date    timeline.Date
	ID      spec.InstrumentID
	Symbol  string
	Side    spec.Side
	Qty     fixed.Int128
	Fee     fixed.Int128
	Tax     fixed.Int128
}

type wp9Telemetry struct {
	Fills           []wp9Fill
	DecisionTimes   []int64
	Rejects         []string
	DividendsEarned fixed.Int128
	held            map[spec.InstrumentID]fixed.Int128
}

func newWP9Telemetry() *wp9Telemetry {
	return &wp9Telemetry{held: make(map[spec.InstrumentID]fixed.Int128)}
}

func (t *wp9Telemetry) OnStep(availUs int64, _ runtime.Hash32, isDecision, _ bool) {
	if isDecision {
		t.DecisionTimes = append(t.DecisionTimes, availUs)
	}
}

func (t *wp9Telemetry) OnJournal(entry ledger.JournalEntry) {
	if entry.Kind != "fill" {
		for _, line := range entry.Lines {
			switch line.Key.Bucket {
			case ledger.BucketDividendIncome:
				if line.Credit.Sign() > 0 {
					t.DividendsEarned, _ = t.DividendsEarned.Add(line.Credit)
				}
			case ledger.BucketPositionInventory:
				id := line.Key.InstrumentID
				if line.Debit.Sign() > 0 {
					t.held[id], _ = t.held[id].Add(line.Debit)
				} else if line.Credit.Sign() > 0 {
					t.held[id], _ = t.held[id].Sub(line.Credit)
				}
			}
		}
		return
	}
	id := entry.Correlation.InstrumentID
	fill := wp9Fill{
		AvailUs: entry.AvailUs,
		Date:    tradingDateForID(id, entry.AvailUs),
		ID:      id,
		Symbol:  id.NativeSymbol,
	}
	for _, line := range entry.Lines {
		switch line.Key.Bucket {
		case ledger.BucketPositionInventory:
			if line.Debit.Sign() > 0 {
				fill.Side = spec.SideBuy
				fill.Qty, _ = fill.Qty.Add(line.Debit)
				t.held[id], _ = t.held[id].Add(line.Debit)
			} else if line.Credit.Sign() > 0 {
				fill.Side = spec.SideSell
				fill.Qty, _ = fill.Qty.Add(line.Credit)
				t.held[id], _ = t.held[id].Sub(line.Credit)
			}
		case ledger.BucketShortInventory:
			if line.Credit.Sign() > 0 {
				fill.Side = spec.SideSell
				fill.Qty, _ = fill.Qty.Add(line.Credit)
				t.held[id], _ = t.held[id].Sub(line.Credit)
			} else if line.Debit.Sign() > 0 {
				fill.Side = spec.SideBuy
				fill.Qty, _ = fill.Qty.Add(line.Debit)
				t.held[id], _ = t.held[id].Add(line.Debit)
			}
		case ledger.BucketFeeExpense:
			fill.Fee, _ = fill.Fee.Add(line.Debit)
		case ledger.BucketTaxExpense:
			fill.Tax, _ = fill.Tax.Add(line.Debit)
		}
	}
	if !fill.Qty.IsZero() {
		t.Fills = append(t.Fills, fill)
	}
}

func (t *wp9Telemetry) OnReject(reasonCode string, _ spec.CorrelationEnvelope) {
	t.Rejects = append(t.Rejects, reasonCode)
}

func (t *wp9Telemetry) Positions() map[string]fixed.Int128 {
	out := make(map[string]fixed.Int128)
	for id, q := range t.held {
		if !q.IsZero() {
			out[id.NativeSymbol], _ = out[id.NativeSymbol].Add(q)
		}
	}
	return out
}

func wp9CourtConfig(t testing.TB, interner spec.InstrumentInterner, sink runtime.TelemetrySink) runtime.RunConfig {
	t.Helper()
	realm := wp9KRXRealm()
	cash, err := fixed.Int128FromInt(100_000_000)
	if err != nil {
		panic(err)
	}
	return runtime.RunConfig{
		Mode:                 runtime.RunModeSimulatedBacktest,
		Registry:             wp9Registry(t),
		Interner:             interner,
		DefaultRealm:         realm,
		DefaultSleeveID:      "default",
		InitialCapital:       map[spec.Realm]map[spec.AssetID]fixed.Int128{realm: {spec.AssetKRW: cash}},
		ReportingCurrency:    spec.AssetKRW,
		BarInterval:          "1d",
		EvalReturnInterval:   spec.ReturnInterval1D,
		FillDelayBars:        1,
		CostStressMultiplier: 1,
		LiquidityPolicy:      spec.LiquidityVolumeCap,
		MaxParticipationBps:  fixed.MustBps(1000),
		TelemetrySink:        sink,
	}
}

func wp9CourtRequest(t testing.TB, fac forward.FactIteratorFactory, manifestPath string, desc strategyDescriptor) court.TrialRequest {
	t.Helper()
	realm := wp9KRXRealm()
	cash, err := fixed.Int128FromInt(100_000_000)
	if err != nil {
		panic(err)
	}
	sha, _ := strategyCodeSHA256(desc.StrategyID)
	return court.TrialRequest{
		Track:               court.TrackAlpha,
		HypothesisID:        "wp9_" + desc.CLIKey,
		StrategyID:          desc.StrategyID,
		SelectsByFilings:    desc.SelectsByFilings,
		StrategyFactory:     desc.Factory,
		ValidateManifest:    desc.ValidateManifest,
		ValidateDevStream:   desc.ValidateDevStream,
		StrategyCodeSHA256:  sha,
		Registry:            wp9Registry(t),
		FactFactory:         fac,
		DevManifestPath:     manifestPath,
		AssetClass:          desc.AssetClass,
		DefaultRealm:        realm,
		InitialCapital:      map[spec.Realm]map[spec.AssetID]fixed.Int128{realm: {spec.AssetKRW: cash}},
		ReportingCurrency:   spec.AssetKRW,
		EvalReturnInterval:  spec.ReturnInterval1D,
		LiquidityPolicy:     spec.LiquidityVolumeCap,
		MaxParticipationBps: fixed.MustBps(1000),
	}
}

func wp9RunWithTelemetry(t *testing.T, w *wp9Facts, strat runtime.Strategy, lp spec.LiquidityPolicy, partBps int64) (runtime.RunResult, *wp9Telemetry, error) {
	t.Helper()
	src, meta := w.factSource()
	tel := newWP9Telemetry()
	cfg := wp9CourtConfig(t, meta.Interner, tel)
	cfg.LiquidityPolicy = lp
	cfg.MaxParticipationBps = fixed.MustBps(partBps)
	res, err := runtime.Run(context.Background(), cfg, src, strat)
	return res, tel, err
}

func wp9Run(t *testing.T, w *wp9Facts, strat runtime.Strategy) (runtime.RunResult, *wp9Telemetry) {
	t.Helper()
	res, tel, err := wp9RunWithTelemetry(t, w, strat, spec.LiquidityVolumeCap, 1000)
	if err != nil {
		t.Fatal(err)
	}
	return res, tel
}

func wp9FillDates(tel *wp9Telemetry, sym string, side spec.Side) []timeline.Date {
	var out []timeline.Date
	for _, f := range tel.Fills {
		if f.Symbol == sym && f.Side == side {
			out = append(out, f.Date)
		}
	}
	return out
}
