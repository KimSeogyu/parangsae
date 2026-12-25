package runtime

import (
	"maps"
	"slices"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type RuntimeState struct {
	cfg                    RunConfig
	strategy               Strategy
	interner               *observedInterner
	accounts               map[spec.Realm]*ledger.GLControl
	realms                 []spec.Realm
	instRealms             map[spec.InstrumentID]spec.Realm
	marginRules            map[spec.VenueID]spec.MarginRule
	preTradeRules          []spec.PreTradeRiskRule
	positionRiskRules      []spec.PositionRiskRule
	workingOrders          map[string]WorkingOrderView
	recentlyTerminalOrders map[string]WorkingOrderView
	appliedFillIDs         map[string]AppliedFillRecord
	appliedLedgerEventIDs  map[spec.Realm]map[string]int64
	ledgerPruneWatermarkUs map[spec.Realm]int64
	dailyBaselines         map[spec.Realm]DailyPnLBaseline
	decisionSeq            uint64
	externalOrderSeq       uint64
	lastIngestSeq          uint64
	lastAvailUs            int64
	lastFactAvailUsByInst  map[spec.InstrumentID]map[timeline.FactKind]FactWatermark
	lastCausalHorizonUs    map[spec.VenueID]int64
	lastMarks              map[spec.InstrumentID]MarkSnapshot
	markSlice              []MarkSnapshot
	lastFX                 map[string]FXSnapshot
	haltedRealms           map[spec.Realm]bool
	haltReasons            map[spec.Realm]HaltReasonMask
	haltEpoch              uint64
	rollingHash            Hash32
	bankruptRealms         map[spec.Realm]bool
	liquidationCount       int
}

func NewRuntimeState(cfg RunConfig, s Strategy) (*RuntimeState, error) {
	if err := validateRuntimeConfig(&cfg, s); err != nil {
		return nil, err
	}
	barInterval, barDur, err := parseBarIntervalDuration(cfg.BarInterval)
	if err != nil {
		return nil, err
	}
	st := &RuntimeState{
		cfg: cfg, strategy: s, interner: newObservedInterner(cfg.Interner),
		accounts: make(map[spec.Realm]*ledger.GLControl), instRealms: maps.Clone(cfg.InstrumentRealms),
		marginRules: maps.Clone(cfg.MarginRules), preTradeRules: slices.Clone(cfg.PreTradeRules),
		positionRiskRules: slices.Clone(cfg.PositionRiskRules), workingOrders: make(map[string]WorkingOrderView),
		recentlyTerminalOrders: make(map[string]WorkingOrderView), appliedFillIDs: make(map[string]AppliedFillRecord),
		appliedLedgerEventIDs: make(map[spec.Realm]map[string]int64), ledgerPruneWatermarkUs: make(map[spec.Realm]int64),
		dailyBaselines: make(map[spec.Realm]DailyPnLBaseline), lastFactAvailUsByInst: make(map[spec.InstrumentID]map[timeline.FactKind]FactWatermark),
		lastCausalHorizonUs: make(map[spec.VenueID]int64), lastMarks: make(map[spec.InstrumentID]MarkSnapshot),
		lastFX: make(map[string]FXSnapshot), haltedRealms: make(map[spec.Realm]bool),
		haltReasons: make(map[spec.Realm]HaltReasonMask), bankruptRealms: make(map[spec.Realm]bool),
	}
	if err := st.mergeAssetSpecProvider(barInterval); err != nil {
		return nil, err
	}
	if err := st.initRealmAccounts(barDur); err != nil {
		return nil, err
	}
	return st, nil
}

func (st *RuntimeState) Snapshot() (StateSnapshot, error) {
	accts := make(map[spec.Realm]ledger.GLSnapshot, len(st.accounts))
	for r, gl := range st.accounts {
		gs, err := gl.Snapshot()
		if err != nil {
			return StateSnapshot{}, err
		}
		accts[r] = gs
	}
	stratSnap, err := st.strategy.Snapshot()
	if err != nil {
		return StateSnapshot{}, err
	}
	return StateSnapshot{
		InternedInstruments: st.interner.Entries(), Accounts: accts,
		WorkingOrders: maps.Clone(st.workingOrders), RecentlyTerminalOrders: maps.Clone(st.recentlyTerminalOrders),
		AppliedFillIDs: cloneFillRecords(st.appliedFillIDs), AppliedLedgerEventIDs: cloneRealmEventMap(st.appliedLedgerEventIDs),
		LedgerPruneWatermarkUs: maps.Clone(st.ledgerPruneWatermarkUs), DailyBaselines: maps.Clone(st.dailyBaselines),
		DecisionSeq: st.decisionSeq, ExternalOrderSeq: st.externalOrderSeq, LastIngestSeq: st.lastIngestSeq, LastAvailUs: st.lastAvailUs,
		LastFactAvailUsByInstrument: cloneWatermarkMap(st.lastFactAvailUsByInst), LastCausalHorizonUs: maps.Clone(st.lastCausalHorizonUs),
		LastMarks: maps.Clone(st.lastMarks), LastFX: maps.Clone(st.lastFX), StrategySnapshot: slices.Clone(stratSnap),
		HaltedRealms: maps.Clone(st.haltedRealms), HaltReasons: maps.Clone(st.haltReasons), HaltEpoch: st.haltEpoch, RollingHash: st.rollingHash,
	}, nil
}

func (st *RuntimeState) Restore(snap StateSnapshot) error {
	for r, gs := range snap.Accounts {
		gl, ok := st.accounts[r]
		if !ok {
			glNew, err := ledger.NewGLControl(r, st.cfg.Registry, st.cfg.Interner, st.marginRules[r.VenueID])
			if err != nil {
				return err
			}
			st.accounts[r], gl = glNew, glNew
		}
		if err := gl.Restore(gs); err != nil {
			return err
		}
	}
	if err := st.strategy.Restore(snap.StrategySnapshot); err != nil {
		return err
	}
	st.workingOrders, st.recentlyTerminalOrders = cloneOrEmpty(snap.WorkingOrders), cloneOrEmpty(snap.RecentlyTerminalOrders)
	st.appliedFillIDs, st.appliedLedgerEventIDs = cloneFillRecords(snap.AppliedFillIDs), cloneRealmEventMap(snap.AppliedLedgerEventIDs)
	st.ledgerPruneWatermarkUs, st.dailyBaselines = cloneOrEmpty(snap.LedgerPruneWatermarkUs), cloneOrEmpty(snap.DailyBaselines)
	st.decisionSeq, st.externalOrderSeq = snap.DecisionSeq, snap.ExternalOrderSeq
	st.lastIngestSeq, st.lastAvailUs = snap.LastIngestSeq, snap.LastAvailUs
	st.lastFactAvailUsByInst, st.lastCausalHorizonUs = cloneWatermarkMap(snap.LastFactAvailUsByInstrument), cloneOrEmpty(snap.LastCausalHorizonUs)
	st.lastMarks, st.lastFX = cloneOrEmpty(snap.LastMarks), cloneOrEmpty(snap.LastFX)
	st.haltedRealms, st.haltReasons = cloneOrEmpty(snap.HaltedRealms), cloneOrEmpty(snap.HaltReasons)
	st.haltEpoch, st.rollingHash = snap.HaltEpoch, snap.RollingHash
	st.interner = newObservedInterner(st.cfg.Interner)
	for _, e := range snap.InternedInstruments {
		st.interner.observeKey(e.Key)
	}
	st.markSlice = nil
	for id, mq := range st.lastMarks {
		st.setMark(id, 0, mq)
	}
	return nil
}

func (st *RuntimeState) HaltEpoch() uint64                           { return st.haltEpoch }
func (st *RuntimeState) IsHalted(realm spec.Realm) bool              { return st.haltedRealms[realm] }
func (st *RuntimeState) HaltReasons(realm spec.Realm) HaltReasonMask { return st.haltReasons[realm] }
func (st *RuntimeState) DailyPnLBaseline(realm spec.Realm) DailyPnLBaseline {
	return st.dailyBaselines[realm]
}
func (st *RuntimeState) Order(clientOrderID string) (WorkingOrderView, bool) {
	wo, ok := st.workingOrders[clientOrderID]
	return wo, ok
}
func (st *RuntimeState) OrderIncludingTerminal(clientOrderID string) (WorkingOrderView, bool) {
	if wo, ok := st.workingOrders[clientOrderID]; ok {
		return wo, true
	}
	wo, ok := st.recentlyTerminalOrders[clientOrderID]
	return wo, ok
}
func (st *RuntimeState) WorkingOrders() []WorkingOrderView {
	out := make([]WorkingOrderView, 0, len(st.workingOrders))
	for _, wo := range st.workingOrders {
		out = append(out, wo)
	}
	slices.SortFunc(out, func(a, b WorkingOrderView) int { return strings.Compare(a.ClientOrderID, b.ClientOrderID) })
	return out
}
func (st *RuntimeState) HasAppliedFill(clientOrderID, venueFillID string) bool {
	return venueFillID != "" && slices.Contains(st.appliedFillIDs[clientOrderID].FillIDs, venueFillID)
}
func (st *RuntimeState) HasAppliedLedgerEvent(realm spec.Realm, venueEventID string) bool {
	_, ok := st.appliedLedgerEventIDs[realm][venueEventID]
	return venueEventID != "" && ok
}
func (st *RuntimeState) LastAvailUs() int64       { return st.lastAvailUs }
func (st *RuntimeState) DecisionSeq() uint64      { return st.decisionSeq }
func (st *RuntimeState) ExternalOrderSeq() uint64 { return st.externalOrderSeq }
func (st *RuntimeState) View() PortfolioView      { return stateView{st: st} }
func (st *RuntimeState) LastMarks() map[spec.InstrumentID]MarkSnapshot {
	return maps.Clone(st.lastMarks)
}
func (st *RuntimeState) LastFX() map[string]FXSnapshot { return maps.Clone(st.lastFX) }
func (st *RuntimeState) Account(realm spec.Realm) (*ledger.GLControl, bool) {
	gl, ok := st.accounts[realm]
	return gl, ok
}

func (st *RuntimeState) realmForInstrument(id spec.InstrumentID) (spec.Realm, bool) {
	if r, ok := st.instRealms[id]; ok {
		return r, true
	}
	if id.VenueID == st.cfg.DefaultRealm.VenueID {
		return st.cfg.DefaultRealm, true
	}
	var match spec.Realm
	count := 0
	for _, r := range st.realms {
		if r.VenueID == id.VenueID {
			match = r
			count++
		}
	}
	return match, count == 1
}

func (st *RuntimeState) markLookup(id spec.InstrumentID) (MarkSnapshot, bool) {
	if key, ok := st.cfg.Interner.KeyFor(id); ok && int(key) < len(st.markSlice) {
		if mq := st.markSlice[key]; mq.TsUtcUs != 0 || mq.BidTsUtcUs != 0 || mq.AskTsUtcUs != 0 {
			return mq, true
		}
	}
	mq, ok := st.lastMarks[id]
	return mq, ok
}

func (st *RuntimeState) fxLookup(from, to spec.AssetID) (fixed.Int128, int64, bool) {
	if from == to {
		return fixed.ScaleInt128, st.lastAvailUs, true
	}
	if snap, ok := st.lastFX[string(from)+"/"+string(to)]; ok && snap.Rate.Sign() > 0 {
		return snap.Rate, snap.TsUtcUs, true
	}
	return fixed.Int128{}, 0, false
}

func (st *RuntimeState) setMark(id spec.InstrumentID, key uint32, mq MarkSnapshot) {
	st.lastMarks[id] = mq
	if key == 0 {
		key, _ = st.cfg.Interner.KeyFor(id)
	}
	if key == 0 {
		return
	}
	if int(key) >= len(st.markSlice) {
		grown := make([]MarkSnapshot, int(key)+16)
		copy(grown, st.markSlice)
		st.markSlice = grown
	}
	st.markSlice[key] = mq
}

func (st *RuntimeState) pruneHistory(watermarks map[spec.Realm]int64) {
	for r, wm := range watermarks {
		if wm <= st.ledgerPruneWatermarkUs[r] {
			continue
		}
		st.ledgerPruneWatermarkUs[r] = wm
		for evID, ts := range st.appliedLedgerEventIDs[r] {
			if ts < wm {
				delete(st.appliedLedgerEventIDs[r], evID)
			}
		}
	}
	for cid, wo := range st.recentlyTerminalOrders {
		if wm := st.ledgerPruneWatermarkUs[wo.Realm]; wm > 0 && wo.TerminalAtUs > 0 && wo.TerminalAtUs < wm {
			delete(st.recentlyTerminalOrders, cid)
			delete(st.appliedFillIDs, cid)
		}
	}
}

func (st *RuntimeState) dedupMarketFact(id spec.InstrumentID, f timeline.Fact) bool {
	byKind := st.lastFactAvailUsByInst[id]
	if byKind == nil {
		byKind = make(map[timeline.FactKind]FactWatermark)
		st.lastFactAvailUsByInst[id] = byKind
	}
	disc, wm := timeline.FactDiscriminator(f), byKind[f.Kind]
	if f.TS.SourceAvailable < wm.LastAvailUs || (f.TS.SourceAvailable == wm.LastAvailUs && slices.Contains(wm.SeenDiscriminators, disc)) {
		return true
	}
	if f.TS.SourceAvailable > wm.LastAvailUs {
		wm.LastAvailUs, wm.SeenDiscriminators = f.TS.SourceAvailable, []string{disc}
	} else {
		wm.SeenDiscriminators = append(wm.SeenDiscriminators, disc)
	}
	byKind[f.Kind] = wm
	return false
}

func (st *RuntimeState) advanceCausalHorizon(venue spec.VenueID, availUs int64) int64 {
	if st.cfg.Mode == RunModeSimulatedBacktest {
		return availUs
	}
	if venue == "" {
		venue = st.cfg.DefaultRealm.VenueID
	}
	next := timeline.AdvanceHorizonWatermark(st.lastCausalHorizonUs[venue], availUs)
	st.lastCausalHorizonUs[venue] = next
	return next
}

func (st *RuntimeState) listingAt(id spec.InstrumentID, availUs int64) (spec.ListingSpec, error) {
	board, _ := st.cfg.Interner.BoardFor(id)
	return st.cfg.Registry.ListingAt(id, board, availUs)
}

func (st *RuntimeState) calendarFor(r spec.Realm, listing spec.ListingSpec) spec.Calendar {
	name := listing.ExecutionCalendar
	if name == "" {
		if v, err := st.cfg.Registry.Venue(r.VenueID); err == nil {
			name = v.ExecutionCalendar
		}
	}
	cal, err := spec.CalendarByName(name)
	if err != nil {
		cal, _ = spec.CalendarByName("24x7")
	}
	return cal
}

func (st *RuntimeState) tradingDate(id spec.InstrumentID, availUs int64) timeline.Date {
	r, ok := st.realmForInstrument(id)
	if !ok {
		r = st.cfg.DefaultRealm
	}
	listing, _ := st.listingAt(id, availUs)
	return st.calendarFor(r, listing).TradingDateAt(availUs)
}
