package execution

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (c *Step2Context) reconcileDowntimeLedger(ctx context.Context, bal AccountBalanceReport) error {
	nowUs := c.nowUs()
	lookback := int64(15 * 60 * 1_000_000)
	if c.Realm.VenueID == spec.VenueIDKRX {
		lookback = int64(24 * 3600 * 1_000_000)
	}
	pruneWM := c.currentPruneWatermark()
	lastRec := c.LastReconciledLedgerUs[c.Realm]
	fromUs := max(pruneWM, lastRec-lookback)
	events, err := c.Exec.QueryDowntimeLedgerEvents(ctx, fromUs, nowUs)
	if err != nil {
		return err
	}
	for _, ev := range events {
		if !isVenueDowntimeLedgerKind(ev.EventKind) {
			return c.latchManualHalt(ctx, "invalid_ledger_event", fmt.Sprintf("invalid venue ledger kind %q", ev.EventKind))
		}
		if pruneWM > 0 && ev.AvailUs > 0 && ev.AvailUs < pruneWM {
			return c.latchManualHalt(ctx, "downtime_ledger_before_prune", fmt.Sprintf("venue ledger event %s avail_us=%d < prune_watermark=%d", ev.VenueEventID, ev.AvailUs, pruneWM))
		}
		if err := c.applyDowntimeLedgerEvent(ev); err != nil {
			return err
		}
	}
	if err := c.synthesizeKISSettlementIfMatured(ctx, bal, nowUs); err != nil {
		return err
	}
	if nowUs > c.LastReconciledLedgerUs[c.Realm] {
		c.LastReconciledLedgerUs[c.Realm] = nowUs
	}
	return nil
}

func (c *Step2Context) currentPruneWatermark() int64 {
	var wm int64
	if c.State != nil {
		if snap, err := c.State.Snapshot(); err == nil {
			wm = max(wm, snap.LedgerPruneWatermarkUs[c.Realm])
		}
	}
	if c.Sleeves != nil {
		for _, sid := range c.Sleeves.SortedSleeveIDs() {
			if snap, err := c.Sleeves.Sleeves[sid].State.Snapshot(); err == nil {
				wm = max(wm, snap.LedgerPruneWatermarkUs[c.Realm])
			}
		}
	}
	if rec := c.LastReconciledLedgerUs[c.Realm]; rec > 0 {
		wm = max(wm, rec-pruneWindowUs)
	}
	return wm
}

func (c *Step2Context) applyDowntimeLedgerEvent(ev DowntimeLedgerEvent) error {
	if c.Sleeves != nil {
		return c.Sleeves.ApplyVenueLedgerEvent(c.WAL, ev)
	}
	if c.State.HasAppliedLedgerEvent(c.Realm, ev.VenueEventID) {
		return nil
	}
	f, err := downtimeEventToFact(c.Realm, c.Interner, ev)
	if err != nil {
		return err
	}
	rec, err := EncodeFactWALRecord(f, WALTransition{Kind: WALKindLedgerEvent}, c.Interner)
	if err != nil {
		return err
	}
	if _, err := c.WAL.AppendAndSync(rec); err != nil {
		return err
	}
	if _, err = runtime.Step(c.State, f); err != nil {
		return err
	}
	if c.OnLedgerFact != nil {
		c.OnLedgerFact(f)
	}
	return nil
}

func downtimeEventToFact(realm spec.Realm, interner spec.MutableInterner, ev DowntimeLedgerEvent) (timeline.Fact, error) {
	ts := timeline.Timestamps{SourceEvent: ev.AvailUs, SourceAvailable: ev.AvailUs, LocalReceived: ev.AvailUs}
	var key uint32
	if !ev.InstrumentID.IsZero() && interner != nil {
		key = interner.Intern(ev.InstrumentID, "")
	}
	sleeve := ""
	meta := timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, RealmKey: realm.String(),
		SleeveID: sleeve, VenueEventID: ev.VenueEventID, ReasonCode: ev.EventKind, RawJSON: ev.PayloadJSON,
	}
	switch ev.EventKind {
	case "funding":
		return timeline.NewSettledFundingRateFact(ts, key, ev.Amount, meta), nil
	case "corp_action":
		var ca timeline.CorpActionPayload
		if len(ev.PayloadJSON) > 0 {
			if err := json.Unmarshal(ev.PayloadJSON, &ca); err != nil {
				return timeline.Fact{}, err
			}
		}
		return timeline.NewSettledCorpActionFact(ts, key, ca, meta), nil
	case "liquidation_or_adl":
		meta.ReasonCode = ""
		return decodeControlFactForLiq(ts, key, meta, ev.PayloadJSON)
	default:
		return timeline.NewControlFact(ts, timeline.FactRiskControlEvent, key, meta), nil
	}
}

func decodeControlFactForLiq(ts timeline.Timestamps, key uint32, meta timeline.ControlMeta, raw []byte) (timeline.Fact, error) {
	var p struct {
		FeeAsset               string       `json:"fee_asset"`
		Qty                    fixed.Int128 `json:"qty"`
		Price                  fixed.Int128 `json:"price"`
		Fee                    fixed.Int128 `json:"fee"`
		InsuranceCredit        fixed.Int128 `json:"insurance_credit"`
		HasPostIsolated        bool         `json:"has_post_fill_isolated_locked"`
		PostFillIsolatedLocked fixed.Int128 `json:"post_fill_isolated_locked"`
		SleeveID               string       `json:"sleeve_id"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return timeline.Fact{}, err
		}
	}
	if p.SleeveID != "" {
		meta.SleeveID = p.SleeveID
	}
	meta.FeeAsset, meta.Qty, meta.Price, meta.Fee = p.FeeAsset, p.Qty, p.Price, p.Fee
	meta.InsuranceCredit = p.InsuranceCredit
	meta.HasPostFillIsolatedLocked, meta.PostFillIsolatedLocked = p.HasPostIsolated, p.PostFillIsolatedLocked
	return timeline.NewControlFact(ts, timeline.FactLiquidationOrADL, key, meta), nil
}

func (c *Step2Context) synthesizeKISSettlementIfMatured(ctx context.Context, bal AccountBalanceReport, nowUs int64) error {
	if c.Realm.VenueID != spec.VenueIDKRX || len(bal.ProjectedTotal) == 0 {
		return nil
	}
	gl := c.physicalGL()
	if gl == nil {
		return nil
	}
	snap, err := gl.Snapshot()
	if err != nil {
		return err
	}
	maturedByAsset := make(map[spec.AssetID]fixed.Int128)
	for _, p := range snap.PendingSettlements {
		if p.MaturityAvailUs <= nowUs {
			maturedByAsset[p.Asset], _ = maturedByAsset[p.Asset].Add(p.RemainingAmount)
		}
	}
	if len(maturedByAsset) == 0 {
		return nil
	}
	cal, err := spec.CalendarByName("KRX")
	if err != nil {
		return err
	}
	dateStr := cal.TradingDateAt(nowUs).ISO()
	for asset, amt := range maturedByAsset {
		if amt.Sign() <= 0 {
			continue
		}
		if err := c.tryApplySynthesizedSettle(ctx, bal, snap, kisSettleArgs{asset: asset, amt: amt, dateStr: dateStr, nowUs: nowUs}); err != nil {
			return err
		}
	}
	return nil
}

type kisSettleArgs struct {
	asset   spec.AssetID
	amt     fixed.Int128
	dateStr string
	nowUs   int64
}

func (c *Step2Context) tryApplySynthesizedSettle(ctx context.Context, bal AccountBalanceReport, snap ledger.GLSnapshot, a kisSettleArgs) error {
	settled, unsettled := sumLedgerCashByAsset(snap, a.asset)
	postSettled, _ := settled.Add(a.amt)
	postUnsettled, _ := unsettled.Sub(a.amt)
	postTotal, _ := postSettled.Add(postUnsettled)
	tol := c.CashTolerance[a.asset]
	projDiff, _ := bal.ProjectedTotal[a.asset].Sub(postTotal)
	absProj, _ := projDiff.Abs()
	minCash, _ := postSettled.Sub(tol)
	if absProj.Cmp(tol) > 0 || bal.Cash[a.asset].Cmp(minCash) < 0 {
		return c.latchManualHalt(ctx, "kis_settlement_mismatch", fmt.Sprintf("KIS D+2 synthesis mismatch on %s", a.asset))
	}
	payload, _ := json.Marshal(runtime.SettlementMaturedPayload{Asset: a.asset, Amount: a.amt})
	ev := DowntimeLedgerEvent{
		VenueEventID: fmt.Sprintf("kis:settle:%s:%s", a.dateStr, a.asset),
		EventKind:    "settlement_matured", Asset: a.asset, Amount: a.amt, AvailUs: a.nowUs, PayloadJSON: payload,
	}
	return c.applyDowntimeLedgerEvent(ev)
}
