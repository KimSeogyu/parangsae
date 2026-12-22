package court

import (
	"fmt"
	"strings"

	"parangsae/internal/engine"
	"parangsae/internal/event"
	"parangsae/internal/execution"
	"parangsae/internal/forward"
	"parangsae/internal/instrument"
	"parangsae/internal/timeline"
)

func costMarketName(m instrument.Market) string {
	switch m {
	case instrument.MarketKRXKOSPI:
		return "KRX_KOSPI"
	case instrument.MarketKRXKOSDAQ:
		return "KRX_KOSDAQ"
	case instrument.MarketKRXETF:
		return "KRX_ETF"
	case instrument.MarketUS:
		return "US"
	default:
		return fmt.Sprintf("MARKET_%d", m)
	}
}

func trialConfigOf(cfg engine.RunConfig, freshStrategy engine.Strategy) forward.TrialConfig {
	c := forward.TrialConfig{
		StrategyParams:      fmt.Sprintf("%+v", freshStrategy),
		CostMarket:          costMarketName(cfg.Costs.Market),
		BuyFeeBps:           cfg.Costs.BuyFeeBps.Int64(),
		SellFeeBps:          cfg.Costs.SellFeeBps.Int64(),
		SlippageBps:         cfg.Costs.SlippageBps.Int64(),
		NXTSlippageExtraBps: cfg.Costs.NXTSlippageExtraBps.Int64(),
		InitialCashTicks:    cfg.InitialCash.Ticks(),
		IdleCashRateBps:     cfg.IdleCashRateBps.Int64(),
		MaxParticipationBps: cfg.MaxParticipationBps.Int64(),
		FillDelayBars:       cfg.FillDelayBars,
		AllowShort:          cfg.AllowShort,
		ShortCollateralBps:  cfg.ShortCollateralBps.Int64(),
		DefaultBorrowFeeBps: cfg.DefaultBorrowFeeBps.Int64(),
		ShortMaturityDays:   cfg.ShortMaturityDays,
		LotAccounting:       int(cfg.Accounting),
		HoldoutStart:        cfg.HoldoutStart.ISO(),
	}
	if cfg.Costs.SellTaxOverride != nil {
		c.HasSellTaxOverride = true
		c.SellTaxOverrideBps = cfg.Costs.SellTaxOverride.Int64()
	}
	return c
}

func newProvenance(req TrialRequest, devStream *timeline.Stream, freshStrategy engine.Strategy) Provenance {
	return Provenance{
		CodeVersion:            execution.CourtCodeVersion,
		DataSHA256:             strings.ToLower(strings.TrimSpace(req.DataSHA256)),
		StreamSHA256:           canonicalStreamSHA256(devStream),
		QuarantinedDisclosures: len(event.QuarantinedIn(devStream)),
		Config:                 trialConfigOf(req.Config, freshStrategy),
	}
}

func anchorTrialRecord(path string, seq int, canonical bool) (*TrialLogAnchor, error) {
	rows, err := forward.ReadTrials(path)
	if err != nil {
		return nil, err
	}
	if seq < 1 || seq > len(rows) {
		return nil, fmt.Errorf("%w: recorded trial_seq=%d absent from %d rows of %s", ErrReceiptTrialLog, seq, len(rows), path)
	}
	return &TrialLogAnchor{Seq: seq, RecordSHA256: rows[seq-1].RecordSHA256, Canonical: canonical}, nil
}

func recordJudgeTrial(ctx judgeContext, rec forward.TrialRecord) (int, *TrialLogAnchor, error) {
	rec.HypothesisID = ctx.hyp
	rec.StrategyName = ctx.strategyName
	rec.PreregSHA256 = ctx.prereg
	rec.DataSHA256 = ctx.prov.DataSHA256
	rec.StreamSHA256 = ctx.prov.StreamSHA256
	rec.CodeVersion = ctx.prov.CodeVersion
	cfg := ctx.prov.Config
	rec.Config = &cfg
	rec.Date = ctx.trialDate
	m, err := forward.RecordTrial(ctx.trialLogPath, rec)
	if err != nil {
		return 0, nil, err
	}
	anchor, err := anchorTrialRecord(ctx.trialLogPath, m, ctx.trialLogCanonical)
	if err != nil {
		return 0, nil, err
	}
	return m, anchor, nil
}
