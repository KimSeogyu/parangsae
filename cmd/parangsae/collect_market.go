package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/instrument"
)

const unlistedCorpCls = "E"

var ErrSymbolMarketNotEstablished = errors.New("collect: symbol market is not established by --symbols, --market-map, or an OpenDART listing class")

func (cs *collectState) rejectSymbolMarket(sym, reason string) (instrument.Market, error) {
	err := fmt.Errorf("%w: %s %s; pass --symbols=%s:<market> or a --market-map entry", ErrSymbolMarketNotEstablished, sym, reason, sym)
	cs.logger.Error("resolve symbol market failed", "symbol", sym, "err", err)
	return 0, collectExitError{code: 1, err: err}
}

func (cs *collectState) lookupSymbolMarket(ctx context.Context, sym string) (instrument.Market, error) {
	if m, ok := cs.explicitMkts[sym]; ok && m != 0 {
		return m, nil
	}
	if entry, ok := cs.fileMarketMap[sym]; ok && entry.Market != 0 {
		return entry.Market, nil
	}
	if m, ok := cs.filingMktBySym[sym]; ok && m != 0 {
		return m, nil
	}
	if cs.unlistedFilers[sym] {
		return cs.rejectSymbolMarket(sym, "has OpenDART corp_cls E (not listed any more), so the KIS market answer is not evidence")
	}
	kc, err := cs.getKISClient()
	if err != nil {
		err = fmt.Errorf("unresolved market for symbol %s (no --symbols suffix, --market-map, OpenDART corp_cls, or KIS credentials): %w", sym, err)
		cs.logger.Error("resolve symbol market failed", "symbol", sym, "err", err)
		return 0, collectExitError{code: 1, err: err}
	}
	meta, err := kc.FetchSymbolMeta(ctx, sym)
	if err != nil {
		err = fmt.Errorf("unresolved market for symbol %s: %w", sym, err)
		cs.logger.Error("resolve symbol market via kis failed", "symbol", sym, "err", err)
		return 0, collectExitError{code: 1, err: err}
	}
	cs.kisMetaBySym[sym] = meta
	if meta.IsDelisted {
		return cs.rejectSymbolMarket(sym, "is delisted at KIS (status "+meta.StatusCode+"), so the KIS market answer is not evidence")
	}
	return meta.Market, nil
}

func (cs *collectState) resolveSymbolMarkets(ctx context.Context) error {
	cs.resolvedMarket = make(map[string]instrument.Market, len(cs.targetSyms))
	cs.kisMetaBySym = make(map[string]kis.SymbolMeta)
	needSymbolWork := cs.opt.useKIS || cs.opt.useFChart || strings.TrimSpace(cs.opt.krxRawDir) != "" || cs.wantCorpActions || cs.wantStream
	if !needSymbolWork || len(cs.targetSyms) == 0 {
		return nil
	}
	var rejected []error
	for _, sym := range cs.targetSyms {
		mkt, err := cs.lookupSymbolMarket(ctx, sym)
		if errors.Is(err, ErrSymbolMarketNotEstablished) {
			rejected = append(rejected, err)
			continue
		}
		if err != nil {
			return err
		}
		if !instrument.IsKRXExchangeMarket(mkt) {
			err := fmt.Errorf("unresolved KRX market for symbol %s", sym)
			cs.logger.Error("unresolved KRX market", "symbol", sym)
			return collectExitError{code: 1, err: err}
		}
		cs.resolvedMarket[sym] = mkt
	}
	if len(rejected) > 0 {
		return collectExitError{code: 1, err: errors.Join(rejected...)}
	}
	return nil
}
