package execution

import (
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func CheckSleeveGuard(host *MultiSleeveHost, intent runtime.BoundIntent) (bool, string) {
	if host == nil || len(host.Sleeves) == 0 || intent.Intent.Action != runtime.IntentSubmit {
		return true, ""
	}
	if intent.Intent.Side == spec.SideBuy {
		return checkBuySleeveGuard(host, intent.Intent.SleeveID, intent.Intent.InstrumentID)
	}
	return checkSellSleeveGuard(host, intent)
}

func checkBuySleeveGuard(host *MultiSleeveHost, sid string, id spec.InstrumentID) (bool, string) {
	for _, other := range host.SortedSleeveIDs() {
		if other == sid {
			continue
		}
		shortQ := glInstrumentBucketSum(host.PhysicalGL, ledger.CoAKey{Realm: host.Realm, SleeveID: other, Bucket: ledger.BucketShortInventory, InstrumentID: id})
		_, openSell := sumSleeveOpenOrders(host.Sleeves[other].State, id)
		if shortQ.Sign() > 0 || openSell.Sign() > 0 {
			return false, "sleeve_guard_reject"
		}
	}
	return true, ""
}

func checkSellSleeveGuard(host *MultiSleeveHost, intent runtime.BoundIntent) (bool, string) {
	sid := intent.Intent.SleeveID
	id := intent.Intent.InstrumentID
	ownLong := glInstrumentBucketSum(host.PhysicalGL, ledger.CoAKey{Realm: host.Realm, SleeveID: sid, Bucket: ledger.BucketPositionInventory, InstrumentID: id})
	_, ownOpenSell := sumSleeveOpenOrders(host.Sleeves[sid].State, id)
	availOwn, _ := ownLong.Sub(ownOpenSell)
	exceedsOwn := intent.Intent.Qty.Cmp(availOwn) > 0
	for _, other := range host.SortedSleeveIDs() {
		if other == sid {
			continue
		}
		openBuy, _ := sumSleeveOpenOrders(host.Sleeves[other].State, id)
		if openBuy.Sign() > 0 {
			return false, "sleeve_guard_reject"
		}
		otherLong := glInstrumentBucketSum(host.PhysicalGL, ledger.CoAKey{Realm: host.Realm, SleeveID: other, Bucket: ledger.BucketPositionInventory, InstrumentID: id})
		if exceedsOwn && otherLong.Sign() > 0 {
			return false, "sleeve_guard_reject"
		}
	}
	return true, ""
}

func sumSleeveOpenOrders(st *runtime.RuntimeState, id spec.InstrumentID) (fixed.Int128, fixed.Int128) {
	var buyQty, sellQty fixed.Int128
	if st == nil {
		return buyQty, sellQty
	}
	for _, wo := range st.WorkingOrders() {
		if wo.InstrumentID != id || isTerminalState(wo.State) {
			continue
		}
		rem, _ := wo.Qty.Sub(wo.FilledQty)
		if rem.Sign() <= 0 {
			continue
		}
		switch wo.Side {
		case spec.SideBuy:
			buyQty, _ = buyQty.Add(rem)
		case spec.SideSell:
			sellQty, _ = sellQty.Add(rem)
		}
	}
	return buyQty, sellQty
}

func (h *MultiSleeveHost) EmitSleeveGuardReject(wal *FramedLog, intent runtime.BoundIntent, nowUs int64, reason string) error {
	sl, ok := h.Sleeves[intent.Intent.SleeveID]
	if !ok {
		return UsageError("unknown sleeve on SleeveGuard reject")
	}
	key := h.Interner.Intern(intent.Intent.InstrumentID, "")
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	rejFact := timeline.NewControlFact(ts, timeline.FactOrderReject, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceSleeveGuard,
		ReasonCode:    reason,
		RealmKey:      h.Realm.String(),
		SleeveID:      sl.SleeveID,
		IntentID:      intent.Intent.IntentID,
		ClientOrderID: intent.ClientOrderID,
	})
	if err := h.CommitAndStepControl(wal, rejFact, WALKindEvent, spec.StateRejected); err != nil {
		return err
	}
	riskFact := timeline.NewControlFact(ts, timeline.FactRiskControlEvent, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceSleeveGuard,
		ReasonCode:    reason,
		RealmKey:      h.Realm.String(),
		SleeveID:      sl.SleeveID,
		IntentID:      intent.Intent.IntentID,
		ClientOrderID: intent.ClientOrderID,
	})
	return h.CommitAndStepControl(wal, riskFact, WALKindEvent, spec.StateNone)
}

func CheckSleeveDispatchFunds(host *MultiSleeveHost, sl *SleeveHost, intent runtime.BoundIntent, nowUs int64) (bool, string) {
	if intent.Intent.Action != runtime.IntentSubmit || host == nil || sl == nil {
		return true, ""
	}
	id := intent.Intent.InstrumentID
	listing, err := host.Registry.ListingAt(id, sl.Boards[id], nowUs)
	if err != nil {
		return false, "missing_listing"
	}
	if intent.Intent.Side == spec.SideSell {
		return checkSleeveSellInventory(host, sl, intent)
	}
	return checkSleeveBuyCash(host, sl, intent, sleeveBuyCtx{listing: listing, nowUs: nowUs})
}

type sleeveBuyCtx struct {
	listing spec.ListingSpec
	nowUs   int64
}

func checkSleeveSellInventory(host *MultiSleeveHost, sl *SleeveHost, intent runtime.BoundIntent) (bool, string) {
	id := intent.Intent.InstrumentID
	inv := glInstrumentBucketSum(host.PhysicalGL, ledger.CoAKey{Realm: host.Realm, SleeveID: sl.SleeveID, Bucket: ledger.BucketPositionInventory, InstrumentID: id})
	locked := glInstrumentBucketSum(host.PhysicalGL, ledger.CoAKey{Realm: host.Realm, SleeveID: sl.SleeveID, Bucket: ledger.BucketLockedCollateral, InstrumentID: id})
	_, openSell := sumSleeveOpenOrders(sl.State, id)
	avail, _ := inv.Sub(locked)
	avail, _ = avail.Sub(openSell)
	if avail.Sign() < 0 {
		avail = fixed.Int128{}
	}
	if avail.Cmp(intent.Intent.Qty) < 0 && intent.Intent.LocateID == "" {
		return false, "insufficient_inventory"
	}
	return true, ""
}

func checkSleeveBuyCash(host *MultiSleeveHost, sl *SleeveHost, intent runtime.BoundIntent, bctx sleeveBuyCtx) (bool, string) {
	listing := bctx.listing
	id := intent.Intent.InstrumentID
	refPx := intent.Intent.LimitPrice
	if refPx.Sign() <= 0 {
		refPx = sl.State.LastMarks()[id].Price
	}
	if refPx.Sign() <= 0 {
		return false, "missing_mark_price"
	}
	notional, err := intent.Intent.Qty.MulDivCeil(refPx, fixed.ScaleInt128)
	if err != nil {
		return false, "notional_overflow"
	}
	venue, err := host.Registry.Venue(host.Realm.VenueID)
	if err != nil {
		return false, "missing_venue"
	}
	needed := notional
	if intent.Intent.OrderType == spec.OrderMarket && venue.MarketOrderReserveBufferBps.Int64() > 0 {
		buf, _ := notional.FeeCeil(venue.MarketOrderReserveBufferBps)
		needed, _ = needed.Add(buf)
	}
	feeRes, _ := notional.FeeCeil(listing.TakerFeeBps)
	needed, _ = needed.Add(feeRes)

	settled := host.PhysicalGL.Balance(ledger.CoAKey{
		Realm: host.Realm, SleeveID: sl.SleeveID, Bucket: ledger.BucketSettledCash, AssetID: listing.QuoteAsset,
	})
	shortLiab := host.PhysicalGL.Balance(ledger.CoAKey{
		Realm: host.Realm, SleeveID: sl.SleeveID, Bucket: ledger.BucketShortLiability, AssetID: listing.QuoteAsset,
	})
	reserved := computeSleeveReservedBuyCash(host, sl, listing.QuoteAsset)
	avail, _ := settled.Sub(shortLiab)
	avail, _ = avail.Sub(reserved)
	if avail.Cmp(needed) < 0 {
		return false, "insufficient_settled_cash"
	}
	return checkSleeveShortFreeMargin(host, sl, listing.QuoteAsset, marginArgs{reserved: reserved, needed: needed, nowUs: bctx.nowUs})
}

type marginArgs struct {
	reserved fixed.Int128
	needed   fixed.Int128
	nowUs    int64
}

func checkSleeveShortFreeMargin(host *MultiSleeveHost, sl *SleeveHost, quote spec.AssetID, ma marginArgs) (bool, string) {
	if !hasAnySleeveShort(host.PhysicalGL, host.Realm, sl.SleeveID) {
		return true, ""
	}
	acc, ok := sl.State.Account(host.Realm)
	if !ok || acc == nil {
		return true, ""
	}
	marks := sl.State.LastMarks()
	free, err := acc.FreeMargin(ledger.MarginQuery{
		NowUs: ma.nowUs, Asset: quote, ReservedCash: ma.reserved, Marks: markLookupFromMap(marks), FX: NewFXLookup(sl.State.LastFX(), ma.nowUs),
	})
	if err != nil || free.Cmp(ma.needed) < 0 {
		return false, "insufficient_free_margin"
	}
	return true, ""
}

func markLookupFromMap(marks map[spec.InstrumentID]runtime.MarkSnapshot) ledger.MarkLookup {
	return func(id spec.InstrumentID) (ledger.MarkQuote, bool) {
		m, ok := marks[id]
		return m, ok
	}
}

func hasAnySleeveShort(gl *ledger.GLControl, realm spec.Realm, sleeveID string) bool {
	if gl == nil {
		return false
	}
	snap, err := gl.Snapshot()
	if err != nil {
		return false
	}
	for k, v := range snap.Balances {
		if k.Realm == realm && k.SleeveID == sleeveID && k.Bucket == ledger.BucketShortInventory && v.Sign() > 0 {
			return true
		}
	}
	return false
}

func computeSleeveReservedBuyCash(host *MultiSleeveHost, sl *SleeveHost, quote spec.AssetID) fixed.Int128 {
	var total fixed.Int128
	marks := sl.State.LastMarks()
	for _, wo := range sl.State.WorkingOrders() {
		if wo.Side != spec.SideBuy || isTerminalState(wo.State) {
			continue
		}
		l, err := host.Registry.ListingAt(wo.InstrumentID, sl.Boards[wo.InstrumentID], wo.SubmittedAtUs)
		if err != nil || l.QuoteAsset != quote {
			continue
		}
		rem, _ := wo.Qty.Sub(wo.FilledQty)
		if rem.Sign() <= 0 {
			continue
		}
		px := wo.LimitPrice
		if px.Sign() <= 0 {
			px = marks[wo.InstrumentID].Price
		}
		if px.Sign() > 0 {
			n, _ := rem.MulDivCeil(px, fixed.ScaleInt128)
			total, _ = total.Add(n)
		}
	}
	return total
}
