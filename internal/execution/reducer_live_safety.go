package execution

import (
	"context"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (h *singleHost) evaluatePostFeedSafety(ctx context.Context, nowUs int64) error {
	if bad, msg := h.watchdog.CheckFeedAndFX(nowUs, h.state.LastFX()); bad {
		if err := h.triggerWatchdogHalt(ctx, "feed_or_fx_stale", msg, runtime.HaltManual); err != nil {
			return err
		}
	}
	gl, _ := h.state.Account(h.cfg.Realm)
	if dateStr, bUs, need := h.watchdog.NeedsDailyRollover(h.state, h.cfg.Realm, nowUs); need {
		_, eqNow, err := h.watchdog.EvaluateMTMBreach(h.state, gl, h.cfg.Realm, nowUs)
		if err == nil {
			rf, err := buildDailyRolloverFact(h.cfg.Realm, dateStr, bUs, eqNow)
			if err == nil {
				_ = h.commitAndStepControl(rf, WALKindLedgerEvent, spec.StateNone)
			}
		}
	}
	breach, _, err := h.watchdog.EvaluateMTMBreach(h.state, gl, h.cfg.Realm, nowUs)
	if err == nil && breach && (h.state.HaltReasons(h.cfg.Realm)&runtime.HaltDailyLoss == 0) {
		bf := buildDailyLossBreachedFact(h.cfg.Realm, nowUs)
		if err := h.commitAndStepControl(bf, WALKindHalt, spec.StateNone); err != nil {
			return err
		}
		sendAlert(ctx, h.cfg.AlertSink, AlertEvent{
			Severity: "CRITICAL", Code: "daily_loss_breached", Message: "daily MTM kill-switch triggered",
			Realm: h.cfg.Realm, AvailUs: nowUs, Correlation: spec.CorrelationEnvelope{Realm: h.cfg.Realm},
		})
	}
	return h.checkCapitalCapOnDeposit(ctx, gl, nowUs)
}

func (h *singleHost) triggerWatchdogHalt(ctx context.Context, code, msg string, mask runtime.HaltReasonMask) error {
	if h.state.HaltReasons(h.cfg.Realm)&mask != 0 {
		return nil
	}
	nowUs := h.nowUs()
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	f := timeline.NewControlFact(ts, timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceKillSwitch, ReasonCode: "halt_triggered",
		HaltReasonMask: uint16(mask), RealmKey: h.cfg.Realm.String(),
	})
	if err := h.commitAndStepControl(f, WALKindHalt, spec.StateNone); err != nil {
		return err
	}
	sendAlert(ctx, h.cfg.AlertSink, AlertEvent{
		Severity: "ERROR", Code: code, Message: msg,
		Realm: h.cfg.Realm, AvailUs: nowUs, Correlation: spec.CorrelationEnvelope{Realm: h.cfg.Realm},
	})
	return nil
}

func (h *singleHost) checkCapitalCapOnDeposit(ctx context.Context, gl *ledger.GLControl, nowUs int64) error {
	if gl == nil || h.receipt.InitialCapitalReporting == "" {
		return nil
	}
	if h.state.HaltReasons(h.cfg.Realm)&runtime.HaltCapitalCap != 0 {
		return nil
	}
	snap, err := gl.Snapshot()
	if err != nil {
		return err
	}
	paidIn := collectPaidInCapitalByAsset(snap)
	if len(paidIn) == 0 {
		return nil
	}
	fx := NewFXLookup(h.state.LastFX(), nowUs)
	if err := CheckExternalCashflowDepositCap(DepositCapReq{
		Receipt: h.receipt, VenueID: h.cfg.Realm.VenueID, Universe: h.cfg.Universe, PaidIn: paidIn, FX: fx,
	}); err != nil {
		return h.triggerWatchdogHalt(ctx, "capital_cap_exceeded", err.Error(), runtime.HaltCapitalCap)
	}
	return nil
}

func collectPaidInCapitalByAsset(snap ledger.GLSnapshot) map[spec.AssetID]fixed.Int128 {
	out := make(map[spec.AssetID]fixed.Int128)
	for k, v := range snap.Balances {
		if k.Bucket == ledger.BucketPaidInCapital && !v.IsZero() {
			out[k.AssetID], _ = out[k.AssetID].Add(v)
		}
	}
	return out
}
