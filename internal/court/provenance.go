package court

import (
	"cmp"
	"fmt"
	"iter"
	"maps"
	"slices"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func costMarketName(m instrument.Market) string {
	if name, err := instrument.FormatMarket(m); err == nil {
		return name
	}
	return fmt.Sprintf("MARKET_%d", m)
}

func StrategyParams(freshStrategy engine.Strategy) string {
	return fmt.Sprintf("%+v", freshStrategy)
}

func factsOf(stream *timeline.Stream) iter.Seq[timeline.Fact] {
	return func(yield func(timeline.Fact) bool) {
		if stream == nil {
			return
		}
		last, ok := stream.LastAvailable()
		if !ok {
			return
		}
		cur := stream.Cursor()
		end := timeline.NewDecisionTime(last.Micros())
		for {
			cf, more := cur.NextAt(end)
			if !more || !yield(cf.Value()) {
				return
			}
		}
	}
}

func barSymbolsOf(stream *timeline.Stream, costMarket instrument.Market) string {
	seen := make(map[string]bool)
	for f := range factsOf(stream) {
		if sym, bar, isBar := marketBarOf(f); isBar {
			seen[instrument.SymbolOfKind(sym, cmp.Or(bar.Market, costMarket))] = true
		}
	}
	return forward.CanonicalSymbols(slices.Collect(maps.Keys(seen)))
}

func trialConfigOf(cfg engine.RunConfig, freshStrategy engine.Strategy, devStream *timeline.Stream) forward.TrialConfig {
	c := forward.TrialConfig{
		StrategyParams:      StrategyParams(freshStrategy),
		BarSymbols:          barSymbolsOf(devStream, cfg.Costs.Market),
		CostMarket:          costMarketName(cfg.Costs.Market),
		BuyFeeBps:           cfg.Costs.BuyFeeBps.Int64(),
		SellFeeBps:          cfg.Costs.SellFeeBps.Int64(),
		SlippageBps:         cfg.Costs.SlippageBps.Int64(),
		NXTSlippageExtraBps: cfg.Costs.NXTSlippageExtraBps.Int64(),
		InitialCashTicks:    cfg.InitialCash.Ticks(),
		IdleCashRateBps:     cfg.IdleCashRateBps.Int64(),
		LiquidityPolicy:     instrument.FormatLiquidityPolicy(cfg.LiquidityPolicy),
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
		Config:                 trialConfigOf(req.Config, freshStrategy, devStream),
	}
}

func anchorTrialRecord(log TrialLog, seq int) (*TrialLogAnchor, error) {
	rows, err := forward.ReadTrials(log.path)
	if err != nil {
		return nil, err
	}
	if seq < 1 || seq > len(rows) {
		return nil, fmt.Errorf("%w: recorded trial_seq=%d absent from %d rows of %s", ErrReceiptTrialLog, seq, len(rows), log.path)
	}
	return &TrialLogAnchor{Seq: seq, RecordSHA256: rows[seq-1].RecordSHA256, Canonical: log.canonical}, nil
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
	m, err := forward.RecordTrial(ctx.trialLog.path, rec)
	if err != nil {
		return 0, nil, err
	}
	anchor, err := anchorTrialRecord(ctx.trialLog, m)
	if err != nil {
		return 0, nil, err
	}
	return m, anchor, nil
}
