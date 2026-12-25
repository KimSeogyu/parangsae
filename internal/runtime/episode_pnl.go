package runtime

import (
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type cashFlowRecord struct {
	availUs int64
	realm   spec.Realm
	asset   spec.AssetID
	delta   fixed.Int128
}

type epWindow struct {
	realizedNet map[spec.AssetID]fixed.Int128
	fundingDiv  map[spec.AssetID]fixed.Int128
	openMTM     map[spec.AssetID]fixed.Int128
	cashFlows   []cashFlowRecord
}

func newEpWindow() *epWindow {
	return &epWindow{
		realizedNet: make(map[spec.AssetID]fixed.Int128),
		fundingDiv:  make(map[spec.AssetID]fixed.Int128),
		openMTM:     make(map[spec.AssetID]fixed.Int128),
	}
}

type pendingEpRef struct {
	code  string
	epIdx int
	rem   fixed.Int128
}

type realmInstKey struct {
	realm spec.Realm
	id    spec.InstrumentID
}

type epUnderlyingAcc struct {
	code        string
	legs        map[realmInstKey]fixed.Int128
	nonZeroLegs int
	realized    map[spec.AssetID]fixed.Int128
	fundingDiv  map[spec.AssetID]fixed.Int128
	openMTM     map[spec.AssetID]fixed.Int128
	cashFlows   []cashFlowRecord
	episodes    []*epWindow
	activeEp    int
	lastEp      int
}

func newEpisodeTracker(st *RuntimeState) episodeTracker {
	return episodeTracker{
		st:        st,
		byCode:    make(map[string]*epUnderlyingAcc),
		unsettled: make(map[realmAssetKey][]pendingEpRef),
	}
}

func (e *episodeTracker) ensureCode(code string) *epUnderlyingAcc {
	if u := e.byCode[code]; u != nil {
		return u
	}
	u := &epUnderlyingAcc{
		code:       code,
		legs:       make(map[realmInstKey]fixed.Int128),
		realized:   make(map[spec.AssetID]fixed.Int128),
		fundingDiv: make(map[spec.AssetID]fixed.Int128),
		openMTM:    make(map[spec.AssetID]fixed.Int128),
		activeEp:   -1,
		lastEp:     -1,
	}
	e.byCode[code] = u
	return u
}

func (u *epUnderlyingAcc) applyLegDelta(k realmInstKey, delta fixed.Int128) {
	if delta.IsZero() {
		return
	}
	prev := u.legs[k]
	next, _ := prev.Add(delta)
	if prev.IsZero() && !next.IsZero() {
		u.nonZeroLegs++
	} else if !prev.IsZero() && next.IsZero() {
		u.nonZeroLegs--
	}
	if next.IsZero() {
		delete(u.legs, k)
		return
	}
	u.legs[k] = next
}

func (e *episodeTracker) recordDueSettlements(r spec.Realm, ts int64, due []ledger.PendingSettlement, entries []ledger.JournalEntry) {
	for i, je := range entries {
		if i >= len(due) || due[i].SourceKind != ledger.SettlementLongSale {
			continue
		}
		amt := sumBucketNetCash(je.Lines, due[i].Asset, ledger.BucketSettledCash)
		if amt.IsZero() {
			continue
		}
		code, epIdx := e.popUnsettled(r, due[i])
		if code == "" {
			continue
		}
		u := e.ensureCode(code)
		cf := cashFlowRecord{availUs: ts, realm: r, asset: due[i].Asset, delta: amt}
		u.cashFlows = append(u.cashFlows, cf)
		if epIdx >= 0 && epIdx < len(u.episodes) {
			u.episodes[epIdx].cashFlows = append(u.episodes[epIdx].cashFlows, cf)
		}
	}
}

func (e *episodeTracker) popUnsettled(r spec.Realm, p ledger.PendingSettlement) (string, int) {
	rk := realmAssetKey{realm: r, asset: p.Asset}
	q := e.unsettled[rk]
	if len(q) > 0 {
		front := q[0]
		if front.rem.Cmp(p.RemainingAmount) <= 0 {
			e.unsettled[rk] = q[1:]
		} else {
			q[0].rem, _ = q[0].rem.Sub(p.RemainingAmount)
			e.unsettled[rk] = q
		}
		return front.code, front.epIdx
	}
	board, _ := e.st.cfg.Interner.BoardFor(p.InstrumentID)
	inst, err := e.st.cfg.Registry.Instrument(p.InstrumentID, board)
	if err != nil {
		return "", -1
	}
	return inst.UnderlyingCode, e.ensureCode(inst.UnderlyingCode).lastEp
}

func (e *episodeTracker) recordInstEntry(je ledger.JournalEntry, inst spec.InstrumentSpec) {
	u := e.ensureCode(inst.UnderlyingCode)
	w, epIdx := u.selectWindow(hasInventoryChange(je.Lines))
	stats := entryCashStats{
		settled:   make(map[spec.AssetID]fixed.Int128),
		unsettled: make(map[spec.AssetID]fixed.Int128),
		shortLiab: make(map[spec.AssetID]fixed.Int128),
		realm:     je.Correlation.Realm,
	}
	lCtx := entryLineCtx{u: u, w: w, inst: inst, stats: &stats}
	for _, ln := range je.Lines {
		if stats.realm.VenueID == "" {
			stats.realm = ln.Key.Realm
		}
		applyEntryLine(lCtx, ln)
	}
	e.appendEntryCashFlows(epCashCtx{u: u, w: w, epIdx: epIdx, ts: je.AvailUs, stats: stats})
	if u.activeEp >= 0 && u.nonZeroLegs == 0 {
		u.activeEp = -1
	}
}

func (u *epUnderlyingAcc) selectWindow(invChanged bool) (*epWindow, int) {
	if u.activeEp >= 0 {
		return u.episodes[u.activeEp], u.activeEp
	}
	if invChanged {
		w := newEpWindow()
		idx := len(u.episodes)
		u.episodes = append(u.episodes, w)
		u.activeEp, u.lastEp = idx, idx
		return w, idx
	}
	if u.lastEp >= 0 {
		return u.episodes[u.lastEp], u.lastEp
	}
	w := newEpWindow()
	idx := len(u.episodes)
	u.episodes = append(u.episodes, w)
	u.lastEp = idx
	return w, idx
}

type entryCashStats struct {
	settled   map[spec.AssetID]fixed.Int128
	unsettled map[spec.AssetID]fixed.Int128
	shortLiab map[spec.AssetID]fixed.Int128
	isShort   bool
	realm     spec.Realm
}

type entryLineCtx struct {
	u     *epUnderlyingAcc
	w     *epWindow
	inst  spec.InstrumentSpec
	stats *entryCashStats
}

func applyEntryLine(ctx entryLineCtx, ln ledger.PostingLine) {
	a := ln.Key.AssetID
	switch ln.Key.Bucket {
	case ledger.BucketPositionInventory, ledger.BucketShortInventory:
		d, _ := ln.Debit.Sub(ln.Credit)
		ctx.u.applyLegDelta(realmInstKey{realm: ln.Key.Realm, id: ln.Key.InstrumentID}, d)
	case ledger.BucketRealizedPnL, ledger.BucketTaxExpense, ledger.BucketBorrowExpense, ledger.BucketLiquidationAdjustment:
		d, _ := ln.Credit.Sub(ln.Debit)
		addAssetAmt(ctx.u.realized, a, d)
		addAssetAmt(ctx.w.realizedNet, a, d)
	case ledger.BucketFeeExpense:
		if ctx.inst.InstrumentID.MarketType == spec.MarketPerp || a != ctx.inst.BaseCurrency {
			d, _ := ln.Credit.Sub(ln.Debit)
			addAssetAmt(ctx.u.realized, a, d)
			addAssetAmt(ctx.w.realizedNet, a, d)
		}
	case ledger.BucketFundingPnL, ledger.BucketDividendIncome:
		d, _ := ln.Credit.Sub(ln.Debit)
		addAssetAmt(ctx.u.fundingDiv, a, d)
		addAssetAmt(ctx.w.fundingDiv, a, d)
	case ledger.BucketSettledCash:
		d, _ := ln.Debit.Sub(ln.Credit)
		addAssetAmt(ctx.stats.settled, a, d)
	case ledger.BucketUnsettledCash:
		d, _ := ln.Debit.Sub(ln.Credit)
		addAssetAmt(ctx.stats.unsettled, a, d)
	case ledger.BucketShortLiability:
		if ctx.inst.InstrumentID.MarketType != spec.MarketPerp {
			ctx.stats.isShort = true
		}
		d, _ := ln.Credit.Sub(ln.Debit)
		addAssetAmt(ctx.stats.shortLiab, a, d)
	}
}

type epCashCtx struct {
	u     *epUnderlyingAcc
	w     *epWindow
	epIdx int
	ts    int64
	stats entryCashStats
}

func (e *episodeTracker) appendEntryCashFlows(c epCashCtx) {
	seen := make(map[spec.AssetID]bool)
	for a := range c.stats.settled {
		seen[a] = true
	}
	for a := range c.stats.unsettled {
		seen[a] = true
	}
	for a := range c.stats.shortLiab {
		seen[a] = true
	}
	for a := range seen {
		delta := c.stats.settled[a]
		if c.stats.isShort {
			netCash, _ := c.stats.settled[a].Add(c.stats.unsettled[a])
			delta, _ = netCash.Sub(c.stats.shortLiab[a])
		} else if un := c.stats.unsettled[a]; un.Sign() > 0 {
			rk := realmAssetKey{realm: c.stats.realm, asset: a}
			e.unsettled[rk] = append(e.unsettled[rk], pendingEpRef{code: c.u.code, epIdx: c.epIdx, rem: un})
		}
		if !delta.IsZero() {
			cf := cashFlowRecord{availUs: c.ts, realm: c.stats.realm, asset: a, delta: delta}
			c.u.cashFlows = append(c.u.cashFlows, cf)
			c.w.cashFlows = append(c.w.cashFlows, cf)
		}
	}
}

func hasInventoryChange(lines []ledger.PostingLine) bool {
	for _, ln := range lines {
		if ln.Key.Bucket == ledger.BucketPositionInventory || ln.Key.Bucket == ledger.BucketShortInventory {
			return true
		}
	}
	return false
}

func resolveEntryInstrument(je ledger.JournalEntry) spec.InstrumentID {
	if !je.Correlation.InstrumentID.IsZero() {
		return je.Correlation.InstrumentID
	}
	for _, ln := range je.Lines {
		if !ln.Key.InstrumentID.IsZero() {
			return ln.Key.InstrumentID
		}
	}
	return spec.InstrumentID{}
}

func sumBucketNetCash(lines []ledger.PostingLine, asset spec.AssetID, bucket ledger.Bucket) fixed.Int128 {
	var sum fixed.Int128
	for _, ln := range lines {
		if ln.Key.AssetID == asset && ln.Key.Bucket == bucket {
			d, _ := ln.Debit.Sub(ln.Credit)
			sum, _ = sum.Add(d)
		}
	}
	return sum
}

func addAssetAmt(m map[spec.AssetID]fixed.Int128, a spec.AssetID, d fixed.Int128) {
	if !d.IsZero() {
		m[a], _ = m[a].Add(d)
	}
}
