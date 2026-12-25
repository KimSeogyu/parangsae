// Package benchmarks measures v2 runtime, double-entry ledger, book matching, and causality performance.
package benchmarks

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

// BenchmarkConfig configures synthetic multi-symbol bar, L2 book, and causality streams.
type BenchmarkConfig struct {
	Symbols        int
	Days           int
	BookLevels     int
	InitialCapital int64
}

// BenchSummary summarizes throughput, fill count, conservation, and verdict outcomes.
type BenchSummary struct {
	Facts          int
	Fills          int
	Trades         int
	Rejected       int
	ConservationOK bool
	Elapsed        time.Duration
	FactsPerSec    float64
	VerdictStatus  string
}

// BenchUniverse bundles an in-memory benchmark registry, interner, and universe IDs.
type BenchUniverse struct {
	Registry *spec.Registry
	Interner spec.InstrumentInterner
	IDs      []spec.InstrumentID
}

// NewBenchRegistry constructs an in-memory KRX ETF universe for benchmarks.
func NewBenchRegistry(symbols int) (BenchUniverse, error) {
	if symbols <= 0 {
		symbols = 10
	}
	reg, err := spec.NewRegistry(benchVenues(), benchInstruments(), benchListings())
	if err != nil {
		return BenchUniverse{}, err
	}
	interner := spec.NewMutableInternerFrom(nil)
	ids := make([]spec.InstrumentID, symbols)
	for i := range symbols {
		id := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketETF, NativeSymbol: fmt.Sprintf("%06d", 69500+i)}
		interner.Intern(id, spec.BoardETF)
		ids[i] = id
	}
	return BenchUniverse{Registry: reg, Interner: interner, IDs: ids}, nil
}

// BuildBarStream generates verified KRX ETF daily bars across cfg.Days open sessions.
func BuildBarStream(cfg BenchmarkConfig, interner spec.InstrumentInterner, ids []spec.InstrumentID) ([]timeline.Fact, forward.ManifestMeta, error) {
	days := max(2, cfg.Days)
	dates, cal, err := openKRXDates(days)
	if err != nil {
		return nil, forward.ManifestMeta{}, err
	}
	facts := make([]timeline.Fact, 0, len(dates)*len(ids))
	keys := make([]uint32, 0, len(ids))
	var seq uint64
	for dIdx, dt := range dates {
		availUs := cal.SessionCloseMicros(dt)
		for sIdx, id := range ids {
			key, _ := interner.KeyFor(id)
			if dIdx == 0 {
				keys = append(keys, key)
			}
			seq++
			facts = append(facts, makeBenchBarFact(barFactInput{availUs, seq, key, id.NativeSymbol, dIdx, sIdx}))
		}
	}
	meta := buildBenchMeta(benchMetaReq{interner, keys, facts, []timeline.FactKind{timeline.FactBar}, "1d"})
	return facts, meta, nil
}

// BuildL2Stream generates verified L2 book snapshots, deltas, and initial reference bars.
func BuildL2Stream(cfg BenchmarkConfig, interner spec.InstrumentInterner, ids []spec.InstrumentID) ([]timeline.Fact, forward.ManifestMeta, error) {
	ticks := max(4, cfg.Days)
	levels := max(1, cfg.BookLevels)
	baseUs := time.Date(2025, 1, 2, 0, 1, 0, 0, time.UTC).UnixMicro()
	facts := make([]timeline.Fact, 0, ticks*len(ids)+len(ids))
	keys := make([]uint32, 0, len(ids))
	var seq uint64
	for sIdx, id := range ids {
		key, _ := interner.KeyFor(id)
		keys = append(keys, key)
		seq++
		facts = append(facts, makeBenchBarFact(barFactInput{baseUs, seq, key, id.NativeSymbol, 0, sIdx}))
	}
	for t := 1; t <= ticks; t++ {
		availUs := baseUs + int64(t)*int64(time.Second/time.Microsecond)
		for _, key := range keys {
			seq++
			facts = append(facts, makeL2Fact(availUs, seq, key, [2]int{t, levels}))
		}
	}
	kinds := []timeline.FactKind{timeline.FactBar, timeline.FactBookL2Snapshot, timeline.FactBookL2Delta}
	meta := buildBenchMeta(benchMetaReq{interner, keys, facts, kinds, "1m"})
	return facts, meta, nil
}

type barFactInput struct {
	availUs int64
	seq     uint64
	key     uint32
	sym     string
	dayIdx  int
	symIdx  int
}

func makeBenchBarFact(in barFactInput) timeline.Fact {
	pxRaw := (10000 + int64((in.dayIdx+in.symIdx)%25)*50) * fixed.Scale
	prevRaw := (10000 + int64((max(0, in.dayIdx-1)+in.symIdx)%25)*50) * fixed.Scale
	p := timeline.BarPayload{
		Symbol: in.sym, Open: fixed.Int128FromRaw(pxRaw), High: fixed.Int128FromRaw(pxRaw + 100*fixed.Scale),
		Low: fixed.Int128FromRaw(pxRaw - 100*fixed.Scale), Close: fixed.Int128FromRaw(pxRaw),
		Volume: fixed.Int128FromRaw(1_000_000 * fixed.Scale), PrevClose: fixed.Int128FromRaw(prevRaw),
		Flags: timeline.FactFlagBarVerifiedRaw,
	}
	ts := timeline.Timestamps{SourceEvent: in.availUs, SourceAvailable: in.availUs, LocalReceived: in.availUs, IngestSeq: in.seq}
	return timeline.NewBarFact(ts, in.key, p)
}

func makeL2Fact(availUs int64, seq uint64, key uint32, tickLevels [2]int) timeline.Fact {
	tick, levels := tickLevels[0], tickLevels[1]
	mid := int64(10000 + (tick%10)*5)
	bids := make([]timeline.BookLevel, levels)
	asks := make([]timeline.BookLevel, levels)
	for i := range levels {
		bids[i] = timeline.BookLevel{Price: fixed.Int128FromRaw((mid - int64(i)*5) * fixed.Scale), Qty: fixed.Int128FromRaw(500 * fixed.Scale)}
		asks[i] = timeline.BookLevel{Price: fixed.Int128FromRaw((mid + 5 + int64(i)*5) * fixed.Scale), Qty: fixed.Int128FromRaw(500 * fixed.Scale)}
	}
	ts := timeline.Timestamps{SourceEvent: availUs, SourceAvailable: availUs, LocalReceived: availUs, IngestSeq: seq}
	if tick%10 == 1 {
		return timeline.NewBookL2SnapshotFact(ts, key, uint64(tick), timeline.BookL2Payload{Bids: bids, Asks: asks})
	}
	return timeline.NewBookL2DeltaFact(ts, key, uint64(tick), timeline.BookL2Payload{Bids: bids[:1], Asks: asks[:1]})
}

func openKRXDates(count int) ([]timeline.Date, spec.Calendar, error) {
	cal, err := spec.CalendarByName("KRX")
	if err != nil {
		return nil, nil, err
	}
	out := make([]timeline.Date, 0, count)
	for d := timeline.MakeDate(2024, 1, 2); len(out) < count; d = d.AddDays(1) {
		if cal.IsTradingDay(d) {
			out = append(out, d)
		}
	}
	return out, cal, nil
}

type benchMetaReq struct {
	interner spec.InstrumentInterner
	keys     []uint32
	facts    []timeline.Fact
	kinds    []timeline.FactKind
	barInt   string
}

func buildBenchMeta(r benchMetaReq) forward.ManifestMeta {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d-%d-%s", len(r.keys), len(r.facts), r.barInt)))
	return forward.ManifestMeta{
		ManifestSHA256: hex.EncodeToString(sum[:]), Split: "dev", AssetClass: spec.AssetKRXEquity,
		BarInterval: r.barInt, Interner: r.interner, PresentKinds: r.kinds, TradableInstrumentKeys: r.keys,
		MinAvailUs: r.facts[0].TS.SourceAvailable, MaxAvailUs: r.facts[len(r.facts)-1].TS.SourceAvailable,
	}
}

func benchVenues() []spec.VenueSpec {
	return []spec.VenueSpec{{
		VenueID: spec.VenueIDKRX, ProtocolClass: spec.OrderBookProtocol, SettlementCycle: spec.SettlementT2,
		DefaultFeeAsset: spec.AssetKRW, AccountBaseCurrency: spec.AssetKRW,
		MarginCollateralHaircutBps:  map[spec.AssetID]fixed.Bps{spec.AssetKRW: fixed.BpsZero},
		MarketOrderReserveBufferBps: fixed.MustBps(3000), MaxFXStalenessSessions: 2, MaxFeedSilence: "30s",
		MaxMarkJumpBps: fixed.MustBps(1500), ExecutionCalendar: "KRX",
		RolloverRule:              spec.RolloverRule{Timezone: "Asia/Seoul"},
		AllowedTIFs:               []spec.TimeInForce{spec.TIFDay, spec.TIFIOC, spec.TIFFOK, spec.TIFMOO, spec.TIFMOC},
		RiskFreeRateBpsByCurrency: map[spec.AssetID]fixed.Bps{spec.AssetKRW: fixed.MustBps(300)},
	}}
}

func benchInstruments() []spec.InstrumentSpec {
	return []spec.InstrumentSpec{{
		InstrumentID: spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketETF, NativeSymbol: "*"},
		Board:        spec.BoardETF, AssetClass: spec.AssetKRXEquity, UnderlyingCode: "*", BaseCurrency: "*",
	}}
}

func benchListings() []spec.ListingSpec {
	return []spec.ListingSpec{{
		InstrumentID: spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketETF, NativeSymbol: "*"},
		Board:        spec.BoardETF, EffectiveFrom: "2013-01-01T00:00:00Z",
		TickTable: []spec.TickBand{{MinPrice: fixed.Int128{}, TickSize: fixed.Int128FromRaw(5 * fixed.Scale)}},
		LotStep:   fixed.ScaleInt128, QuoteAsset: spec.AssetKRW, MarginAsset: spec.AssetKRW, MarginMode: spec.MarginCashOnly,
		MakerFeeBps: fixed.MustBps(2), TakerFeeBps: fixed.MustBps(2), SlippageBps: fixed.BpsZero,
		SellTaxSchedule: "none", MarkOracleSource: "exchange_last",
		MaxMarkStalenessSessions: 5, UnderlyingReferenceCalendar: "KRX",
	}}
}
