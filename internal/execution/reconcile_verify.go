package execution

import (
	"context"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (c *Step2Context) verifyBalancesAndPositions(ctx context.Context, bal AccountBalanceReport, positions []VenuePositionReport) error {
	gl := c.physicalGL()
	if gl == nil {
		return nil
	}
	snap, err := gl.Snapshot()
	if err != nil {
		return err
	}
	if err := c.verifyZeroTolerancePositions(ctx, snap, positions); err != nil {
		return err
	}
	return c.verifyCashAndCollateral(ctx, snap, bal, positions)
}

func (c *Step2Context) verifyZeroTolerancePositions(ctx context.Context, snap ledger.GLSnapshot, reports []VenuePositionReport) error {
	ledgerPos := make(map[spec.InstrumentID]fixed.Int128)
	for k, v := range snap.Balances {
		if k.InstrumentID.IsZero() {
			continue
		}
		switch k.Bucket {
		case ledger.BucketPositionInventory:
			ledgerPos[k.InstrumentID], _ = ledgerPos[k.InstrumentID].Add(v)
		case ledger.BucketShortInventory:
			ledgerPos[k.InstrumentID], _ = ledgerPos[k.InstrumentID].Sub(v)
		}
	}
	repPos := make(map[spec.InstrumentID]fixed.Int128, len(reports))
	for _, r := range reports {
		repPos[r.InstrumentID] = r.SignedQty
	}
	for id, lq := range ledgerPos {
		if lq.Cmp(repPos[id]) != 0 {
			return c.latchManualHalt(ctx, "position_mismatch", fmt.Sprintf("position mismatch for %s: ledger=%s broker=%s", id, lq, repPos[id]))
		}
	}
	for id, rq := range repPos {
		if rq.Cmp(ledgerPos[id]) != 0 {
			return c.latchManualHalt(ctx, "position_mismatch", fmt.Sprintf("position mismatch for %s: ledger=%s broker=%s", id, ledgerPos[id], rq))
		}
	}
	return nil
}

func (c *Step2Context) verifyCashAndCollateral(ctx context.Context, snap ledger.GLSnapshot, bal AccountBalanceReport, positions []VenuePositionReport) error {
	venue, err := c.Registry.Venue(c.Realm.VenueID)
	if err != nil {
		return err
	}
	if len(bal.ProjectedTotal) > 0 {
		return c.verifyKIST2Balances(ctx, snap, bal)
	}
	if err := c.verifyFlatOrCrossCash(ctx, snap, bal, venue); err != nil {
		return err
	}
	return c.verifyIsolatedLocked(ctx, snap, positions)
}

func (c *Step2Context) verifyKIST2Balances(ctx context.Context, snap ledger.GLSnapshot, bal AccountBalanceReport) error {
	assets := collectUnionAssets(snap, bal)
	for _, a := range assets {
		settled, unsettled := sumLedgerCashByAsset(snap, a)
		total, _ := settled.Add(unsettled)
		tol := c.CashTolerance[a]
		diff, _ := bal.ProjectedTotal[a].Sub(total)
		absDiff, _ := diff.Abs()
		minCash, _ := settled.Sub(tol)
		if absDiff.Cmp(tol) > 0 || bal.Cash[a].Cmp(minCash) < 0 {
			return c.latchManualHalt(ctx, "cash_mismatch", fmt.Sprintf("KIS cash mismatch on %s", a))
		}
	}
	return nil
}

func (c *Step2Context) verifyFlatOrCrossCash(ctx context.Context, snap ledger.GLSnapshot, bal AccountBalanceReport, _ spec.VenueSpec) error {
	crossLocked := make(map[spec.AssetID]fixed.Int128)
	for k, v := range snap.Balances {
		if k.Bucket == ledger.BucketLockedCollateral && k.InstrumentID.MarketType == spec.MarketPerp {
			if l, err := c.Registry.ListingAt(k.InstrumentID, "", c.nowUs()); err == nil && l.MarginMode == spec.MarginCross {
				crossLocked[k.AssetID], _ = crossLocked[k.AssetID].Add(v)
			}
		}
	}
	for _, a := range collectUnionAssets(snap, bal) {
		settled, unsettled := sumLedgerCashByAsset(snap, a)
		wantCash, _ := settled.Add(crossLocked[a])
		tol := c.CashTolerance[a]
		if withinTolerance(bal.Cash[a], wantCash, tol) && (len(bal.Unsettled) == 0 || withinTolerance(bal.Unsettled[a], unsettled, tol)) {
			continue
		}
		return c.latchManualHalt(ctx, "cash_mismatch", fmt.Sprintf("cash mismatch on %s: broker=%s want=%s", a, bal.Cash[a], wantCash))
	}
	return nil
}

func (c *Step2Context) verifyIsolatedLocked(ctx context.Context, snap ledger.GLSnapshot, positions []VenuePositionReport) error {
	for _, p := range positions {
		if p.MarginMode != spec.MarginIsolated {
			continue
		}
		var ledLocked fixed.Int128
		for k, v := range snap.Balances {
			if k.InstrumentID == p.InstrumentID && k.Bucket == ledger.BucketLockedCollateral {
				ledLocked, _ = ledLocked.Add(v)
			}
		}
		tol := c.CashTolerance[spec.AssetUSDC]
		if !withinTolerance(p.IsolatedLocked, ledLocked, tol) {
			return c.latchManualHalt(ctx, "isolated_margin_mismatch", fmt.Sprintf("isolated locked mismatch on %s", p.InstrumentID))
		}
	}
	return nil
}

func (c *Step2Context) physicalGL() *ledger.GLControl {
	if c.Sleeves != nil {
		return c.Sleeves.PhysicalGL
	}
	gl, _ := c.State.Account(c.Realm)
	return gl
}

func sumLedgerCashByAsset(snap ledger.GLSnapshot, asset spec.AssetID) (fixed.Int128, fixed.Int128) {
	var settled, unsettled fixed.Int128
	for k, v := range snap.Balances {
		if k.AssetID != asset {
			continue
		}
		switch k.Bucket {
		case ledger.BucketSettledCash:
			settled, _ = settled.Add(v)
		case ledger.BucketUnsettledCash:
			unsettled, _ = unsettled.Add(v)
		}
	}
	return settled, unsettled
}

func collectUnionAssets(snap ledger.GLSnapshot, bal AccountBalanceReport) []spec.AssetID {
	seen := make(map[spec.AssetID]bool)
	for k, v := range snap.Balances {
		if (k.Bucket == ledger.BucketSettledCash || k.Bucket == ledger.BucketUnsettledCash) && !v.IsZero() {
			seen[k.AssetID] = true
		}
	}
	for a, v := range bal.Cash {
		if !v.IsZero() {
			seen[a] = true
		}
	}
	for a, v := range bal.ProjectedTotal {
		if !v.IsZero() {
			seen[a] = true
		}
	}
	out := make([]spec.AssetID, 0, len(seen))
	for a := range seen {
		out = append(out, a)
	}
	return out
}

func withinTolerance(a, b, tol fixed.Int128) bool {
	diff, err := a.Sub(b)
	if err != nil {
		return false
	}
	absDiff, err := diff.Abs()
	if err != nil {
		return false
	}
	return absDiff.Cmp(tol) <= 0
}

func (c *Step2Context) evaluatePositionRiskRules(ctx context.Context, bal AccountBalanceReport, positions []VenuePositionReport) error {
	if len(c.PositionRules) == 0 || len(positions) == 0 {
		return nil
	}
	venue, err := c.Registry.Venue(c.Realm.VenueID)
	if err != nil {
		return err
	}
	nowUs := c.nowUs()
	eq := c.computeStep2AccountEquity(venue, bal, nowUs)
	for _, pos := range positions {
		if err := c.trimPositionReq(ctx, posTrimArgs{venue: venue, pos: pos, eq: eq, nowUs: nowUs}); err != nil {
			return err
		}
	}
	return nil
}

func (c *Step2Context) computeStep2AccountEquity(venue spec.VenueSpec, bal AccountBalanceReport, nowUs int64) fixed.Int128 {
	gl := c.physicalGL()
	if gl == nil {
		return fixed.Int128{}
	}
	fxMap := make(map[string]runtime.FXSnapshot, len(bal.FX))
	for k, v := range bal.FX {
		fxMap[k] = runtime.FXSnapshot{Rate: v.Rate, TsUtcUs: v.TsUtcUs}
	}
	marks := func(id spec.InstrumentID) (ledger.MarkQuote, bool) {
		m, ok := bal.Marks[id]
		return ledger.MarkQuote{Price: m.Price, TsUtcUs: m.TsUtcUs}, ok
	}
	eq, err := gl.AccountEquity(nowUs, venue.AccountBaseCurrency, marks, NewFXLookup(fxMap, nowUs))
	if err != nil {
		return fixed.Int128{}
	}
	return eq
}

type posTrimArgs struct {
	venue spec.VenueSpec
	pos   VenuePositionReport
	eq    fixed.Int128
	nowUs int64
}

func (c *Step2Context) trimPositionReq(ctx context.Context, a posTrimArgs) error {
	if a.pos.SignedQty.IsZero() {
		return nil
	}
	inst, err := c.Registry.Instrument(a.pos.InstrumentID, "")
	if err != nil {
		return nil
	}
	l, err := c.Registry.ListingAt(a.pos.InstrumentID, "", a.nowUs)
	if err != nil {
		return nil
	}
	mark := a.pos.MarkPrice
	pctx := spec.PositionRiskContext{
		Realm: c.Realm, Instrument: inst, Venue: a.venue, Listing: l,
		AvailUs: a.nowUs, MarkPrice: mark, AccountEquity: a.eq, CurrentPositionQty: a.pos.SignedQty,
	}
	capQty := minRuleCap(c.PositionRules, pctx)
	if capQty == nil {
		return nil
	}
	absQ, _ := a.pos.SignedQty.Abs()
	if absQ.Cmp(*capQty) <= 0 {
		return nil
	}
	trimQty, _ := absQ.Sub(*capQty)
	side := spec.SideSell
	if a.pos.SignedQty.Sign() < 0 {
		side = spec.SideBuy
	}
	return c.submitRuleTrimOrder(ctx, a, side, trimQty)
}

func minRuleCap(rules []spec.PositionRiskRule, pctx spec.PositionRiskContext) *fixed.Int128 {
	var best *fixed.Int128
	for _, r := range rules {
		lim, err := r.MaxPositionAbsQty(pctx)
		if err != nil || lim == nil {
			continue
		}
		if best == nil || lim.Cmp(*best) < 0 {
			cp := *lim
			best = &cp
		}
	}
	return best
}

func (c *Step2Context) submitRuleTrimOrder(ctx context.Context, a posTrimArgs, side spec.Side, trimQty fixed.Int128) error {
	px := resolveFlattenLimitPx(flattenPxReq{
		reg: c.Registry, id: a.pos.InstrumentID, side: side,
		mark: a.pos.MarkPrice, slippage: fixed.MustBps(500), nowUs: a.nowUs,
	})
	sid := "DEFAULT"
	var seq uint64 = 1
	if c.State != nil {
		seq = c.State.ExternalOrderSeq() + 1
	} else if c.Sleeves != nil && len(c.Sleeves.SortedSleeveIDs()) > 0 {
		sid = c.Sleeves.SortedSleeveIDs()[0]
		seq = c.Sleeves.Sleeves[sid].State.ExternalOrderSeq() + 1
	}
	cid := runtime.DeriveExternalClientOrderID(c.Realm, sid, seq)
	key := c.Interner.Intern(a.pos.InstrumentID, "")
	ts := timeline.Timestamps{SourceEvent: a.nowUs, SourceAvailable: a.nowUs, LocalReceived: a.nowUs}
	f := timeline.NewControlFact(ts, timeline.FactExternalOrderSubmitted, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, OrderAction: timeline.OrderActionSubmit,
		RealmKey: c.Realm.String(), SleeveID: sid, ClientOrderID: cid,
		Side: encodeSideUint8(side), OrderType: encodeOrderTypeUint8(spec.OrderLimit), TIF: encodeTIFUint8(spec.TIFIOC),
		ReduceOnly: true, Qty: trimQty, LimitPrice: px, SubmittedAtUs: a.nowUs,
	})
	if err := c.commitAndStepControl(f, WALKindPreSubmit, spec.StateDispatching); err != nil {
		return err
	}
	_, err := c.Exec.SubmitOrder(ctx, SubmitOrderReq{
		Realm: c.Realm, InstrumentID: a.pos.InstrumentID, ClientOrderID: cid,
		Side: side, OrderType: spec.OrderLimit, TIF: spec.TIFIOC, Qty: trimQty, LimitPrice: px,
		MarkPrice: a.pos.MarkPrice, MaxSlippageBps: fixed.MustBps(500), ReduceOnly: true,
	})
	return err
}
