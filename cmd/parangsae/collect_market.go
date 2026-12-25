package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/internal/venue/kis"
)

const unlistedCorpCls = "E"

var ErrSymbolMarketNotEstablished = errors.New("collect: symbol market is not established by --symbols, --market-map, or an OpenDART listing class")

func (cs *collectState) rejectSymbolMarket(sym, reason string) (spec.Board, error) {
	err := fmt.Errorf("%w: %s %s; pass --symbols=%s:<board> or a --market-map entry", ErrSymbolMarketNotEstablished, sym, reason, sym)
	cs.logger.Error("resolve symbol market failed", "symbol", sym, "err", err)
	return "", collectExitError{code: 1, err: err}
}

func (cs *collectState) lookupSymbolMarket(ctx context.Context, sym string) (spec.Board, error) {
	if b, ok := cs.explicitBoards[sym]; ok && b != "" {
		return b, nil
	}
	if entry, ok := cs.fileMarketMap[sym]; ok && entry.Board != "" {
		return entry.Board, nil
	}
	if b, ok := cs.filingBoardBySym[sym]; ok && b != "" {
		return b, nil
	}
	if cs.unlistedFilers[sym] {
		return cs.rejectSymbolMarket(sym, "has OpenDART corp_cls E (not listed any more), so the KIS market answer is not evidence")
	}
	kc, err := cs.getKISClient()
	if err != nil {
		err = fmt.Errorf("unresolved market for symbol %s (no --symbols suffix, --market-map, OpenDART corp_cls, or KIS credentials): %w", sym, err)
		cs.logger.Error("resolve symbol market failed", "symbol", sym, "err", err)
		return "", collectExitError{code: 1, err: err}
	}
	meta, err := kc.FetchSymbolMeta(ctx, sym)
	if err != nil {
		err = fmt.Errorf("unresolved market for symbol %s: %w", sym, err)
		cs.logger.Error("resolve symbol market via kis failed", "symbol", sym, "err", err)
		return "", collectExitError{code: 1, err: err}
	}
	cs.kisMetaBySym[sym] = meta
	if meta.IsDelisted {
		return cs.rejectSymbolMarket(sym, "is delisted at KIS (status "+meta.StatusCode+"), so the KIS market answer is not evidence")
	}
	return meta.Board, nil
}

func (cs *collectState) resolveSymbolMarkets(ctx context.Context) error {
	cs.resolvedBoard = make(map[string]spec.Board, len(cs.targetSyms))
	cs.kisMetaBySym = make(map[string]kis.SymbolMeta)
	needSymbolWork := cs.opt.useKIS || cs.opt.useFChart || strings.TrimSpace(cs.opt.krxRawDir) != "" || cs.wantCorpActions || cs.wantDataset
	if !needSymbolWork || len(cs.targetSyms) == 0 {
		return nil
	}
	var rejected []error
	for _, sym := range cs.targetSyms {
		board, err := cs.lookupSymbolMarket(ctx, sym)
		if errors.Is(err, ErrSymbolMarketNotEstablished) {
			rejected = append(rejected, err)
			continue
		}
		if err != nil {
			return err
		}
		if !isKRXBoard(board) {
			err := fmt.Errorf("unresolved KRX board for symbol %s", sym)
			cs.logger.Error("unresolved KRX board", "symbol", sym)
			return collectExitError{code: 1, err: err}
		}
		cs.resolvedBoard[sym] = board
	}
	if len(rejected) > 0 {
		return collectExitError{code: 1, err: errors.Join(rejected...)}
	}
	return nil
}

func validateCollectTargetFlags(opt *collectOptions, logger *slog.Logger) (timeline.Date, timeline.Date, error) {
	if opt.venue != string(spec.VenueIDKRX) || opt.interval != string(spec.ReturnInterval1D) {
		err := fmt.Errorf("collect supports only --venue=KRX and --interval=1d (got venue=%q interval=%q); use parangsae import for other venues or intervals", opt.venue, opt.interval)
		logger.Error("unsupported collect target", "err", err)
		return timeline.Date{}, timeline.Date{}, collectExitError{code: 2, err: err}
	}
	if opt.assetClass != string(spec.AssetKRXEquity) {
		err := fmt.Errorf("invalid --asset-class %q for KRX collect", opt.assetClass)
		logger.Error("invalid --asset-class", "err", err)
		return timeline.Date{}, timeline.Date{}, collectExitError{code: 2, err: err}
	}
	if opt.marketType != "" && opt.marketType != string(spec.MarketEquity) && opt.marketType != string(spec.MarketETF) {
		err := fmt.Errorf("invalid --market-type %q: want equity or etf", opt.marketType)
		logger.Error("invalid --market-type", "err", err)
		return timeline.Date{}, timeline.Date{}, collectExitError{code: 2, err: err}
	}
	if opt.split != "dev" && opt.split != "holdout" {
		err := fmt.Errorf("invalid --split %q: want dev or holdout", opt.split)
		logger.Error("invalid --split", "err", err)
		return timeline.Date{}, timeline.Date{}, collectExitError{code: 2, err: err}
	}
	return validateCollectHoldoutFlags(opt, logger)
}

func validateCollectHoldoutFlags(opt *collectOptions, logger *slog.Logger) (timeline.Date, timeline.Date, error) {
	if opt.split == "dev" {
		if strings.TrimSpace(opt.holdoutStart) != "" || strings.TrimSpace(opt.holdoutEnd) != "" {
			err := errors.New("--holdout-start and --holdout-end require --split=holdout")
			logger.Error("invalid holdout flags on dev split", "err", err)
			return timeline.Date{}, timeline.Date{}, collectExitError{code: 2, err: err}
		}
		return timeline.Date{}, timeline.Date{}, nil
	}
	hStart, err1 := timeline.ParseDate(opt.holdoutStart)
	hEnd, err2 := timeline.ParseDate(opt.holdoutEnd)
	if err1 != nil || err2 != nil || hEnd.Before(hStart) {
		err := fmt.Errorf("invalid holdout bounds --holdout-start=%q --holdout-end=%q", opt.holdoutStart, opt.holdoutEnd)
		logger.Error("invalid holdout bounds", "err", err)
		return timeline.Date{}, timeline.Date{}, collectExitError{code: 2, err: err}
	}
	return hStart, hEnd, nil
}

func validateCollectOutputFlags(opt *collectOptions, logger *slog.Logger) error {
	outTrimmed := strings.TrimSpace(opt.outDir)
	manTrimmed := strings.TrimSpace(opt.manifestOut)
	if outTrimmed == "" && manTrimmed != "" {
		err := errors.New("--manifest-out requires --out-dir")
		logger.Error("invalid --manifest-out usage", "err", err)
		return collectExitError{code: 2, err: err}
	}
	if outTrimmed != "" && (!opt.fromSet || !opt.toSet) {
		err := errors.New("--from and --to are required when --out-dir is set")
		logger.Error("missing date flags", "err", err)
		return collectExitError{code: 2, err: err}
	}
	if outTrimmed != "" && manTrimmed == "" {
		opt.manifestOut = filepath.Join(outTrimmed, "manifest.json")
	}
	if outTrimmed != "" {
		for _, fp := range []court.FlagPath{{Flag: "--out-dir", Path: outTrimmed}, {Flag: "--manifest-out", Path: opt.manifestOut}} {
			if err := court.VerifyOutputPaths(court.TrialLog{}, []court.FlagPath{fp}, nil); err != nil {
				logger.Error("invalid collect output path", "flag", fp.Flag, "err", err)
				return collectExitError{code: 2, err: err}
			}
		}
	}
	return nil
}

func parseCollectDateRange(opt collectOptions, hStart, hEnd timeline.Date, logger *slog.Logger) (timeline.Date, timeline.Date, error) {
	if opt.timeout <= 0 {
		err := fmt.Errorf("invalid --timeout %s: must be > 0", opt.timeout)
		logger.Error("invalid --timeout", "err", err)
		return timeline.Date{}, timeline.Date{}, collectExitError{code: 2, err: err}
	}
	bgnDate, err := timeline.ParseDate(opt.bgn)
	if err != nil {
		logger.Error("invalid --from date", "err", err)
		return timeline.Date{}, timeline.Date{}, collectExitError{code: 2, err: err}
	}
	endDate, err := timeline.ParseDate(opt.end)
	if err != nil {
		logger.Error("invalid --to date", "err", err)
		return timeline.Date{}, timeline.Date{}, collectExitError{code: 2, err: err}
	}
	if bgnDate.After(endDate) {
		err := fmt.Errorf("--from %s is after --to %s", bgnDate.ISO(), endDate.ISO())
		logger.Error("invalid date range", "err", err)
		return timeline.Date{}, timeline.Date{}, collectExitError{code: 2, err: err}
	}
	if opt.split == "holdout" && (bgnDate.Before(hStart) || endDate.After(hEnd)) {
		err := fmt.Errorf("holdout window [%s..%s] must enclose [%s..%s]", hStart.ISO(), hEnd.ISO(), bgnDate.ISO(), endDate.ISO())
		logger.Error("date range outside holdout bounds", "err", err)
		return timeline.Date{}, timeline.Date{}, collectExitError{code: 2, err: err}
	}
	return bgnDate, endDate, nil
}
